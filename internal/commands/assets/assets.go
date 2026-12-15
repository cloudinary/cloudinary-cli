// Package assets holds what the task commands (upload, ls, get, url and the ones that follow)
// share: the asset record and its declared fields, reading asset IDs from arguments or stdin,
// batching, shell quoting for next actions, API paths and the unclaimed-cloud warning.
//
// Nothing here writes to a stream.
package assets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/shellword"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// The asset record's field names, in declared order. public_id is the ID.
const (
	FieldPublicID     = "public_id"
	FieldResourceType = "resource_type"
	FieldType         = "type"
	FieldFormat       = "format"
	FieldBytes        = "bytes"
	FieldWidth        = "width"
	FieldHeight       = "height"
	FieldCreatedAt    = "created_at"
	FieldAssetFolder  = "asset_folder"
	FieldSecureURL    = "secure_url"
	// FieldDisplayName is the asset's name for people: in dynamic folder mode the public ID can
	// be random, and display_name is the file's real name.
	FieldDisplayName = "display_name"
	// FieldAssetID is the asset's immutable ID.
	FieldAssetID = "asset_id"
)

// IDField is the name of the asset record's ID field.
const IDField = FieldPublicID

// Fields returns the asset record's field names in declared order, as a new slice.
func Fields() []string {
	return []string{
		FieldPublicID, FieldResourceType, FieldType, FieldFormat, FieldBytes, FieldWidth,
		FieldHeight, FieldCreatedAt, FieldAssetFolder, FieldSecureURL, FieldDisplayName, FieldAssetID,
	}
}

// Record builds the asset record from one decoded API object (see Decode). A field the object
// lacks is nil, which renders as empty in a table and null in JSON: no value is invented.
// Numbers stay json.Number, so they print exactly as the server wrote them. A nil m gives a
// record of nil values.
func Record(m map[string]any) output.Record {
	names := Fields()
	fields := make([]output.Field, len(names))
	for i, n := range names {
		fields[i] = output.Field{Name: n, Value: m[n]}
	}
	return output.NewRecord(IDField, fields...)
}

// Decode reads one JSON object, keeping numbers exact (json.Number). A body that is not a JSON
// object is an API error: a 2xx answer the CLI cannot read.
func Decode(body []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil || m == nil {
		return nil, notJSONError()
	}
	return m, nil
}

// Page is one page of a list response.
type Page struct {
	// Resources are the items under "resources", each decoded with numbers kept exact.
	Resources []map[string]any
	// NextCursor is next_cursor, "" when there is no next page.
	NextCursor string
}

// DecodePage reads a list response: {"resources": [...], "next_cursor": "..."}. Every other key
// is ignored; a resources that is missing, null or not a list is API (ListField): an answer
// that does not say what is there is never read as an empty page. An item that is not an object
// is kept as an empty object, so its record is all nil rather than the page failing.
func DecodePage(body []byte) (Page, error) {
	m, err := Decode(body)
	if err != nil {
		return Page{}, err
	}
	var p Page
	if s, ok := m["next_cursor"].(string); ok {
		p.NextCursor = s
	}
	list, err := ListField(m, "resources")
	if err != nil {
		return Page{}, err
	}
	p.Resources = make([]map[string]any, 0, len(list))
	for _, it := range list {
		obj, _ := it.(map[string]any)
		p.Resources = append(p.Resources, obj)
	}
	return p, nil
}

// Records returns one asset record per resource of p, in order.
func (p Page) Records() []output.Record {
	if len(p.Resources) == 0 {
		return nil
	}
	out := make([]output.Record, len(p.Resources))
	for i, r := range p.Resources {
		out[i] = Record(r)
	}
	return out
}

// ListField returns the list under key in a decoded answer. A key that is missing, null or not a
// list is API with a fix: a 2xx answer without its list says nothing about what is there, and
// reading it as empty would report success on nothing, or plan deletions of everything on the
// other side.
func ListField(m map[string]any, key string) ([]any, error) {
	list, ok := m[key].([]any)
	if !ok {
		e := clierr.New(clierr.API, fmt.Sprintf("The service's answer has no %s list.", key))
		e.Fix = clierr.RetryThenReport("Run the same command again")
		return nil, e
	}
	return list, nil
}

func notJSONError() *clierr.Error {
	e := clierr.New(clierr.API, "The service answered with something that is not a JSON object.")
	e.Fix = "Run the same command again; if it keeps failing, check any proxy between you and the API."
	return e
}

// ReadIDs returns the asset IDs to work on: args as given, or, when the only argument is "-",
// the IDs read from rc.Stdin. Stdin is NUL-separated when it contains a NUL byte, else one ID
// per line; a trailing carriage return is removed from each line, and empty entries are
// skipped. IDs may contain spaces, slashes and any other character but the separator. Reading
// "-" from a terminal is allowed (the user types the IDs and ends with Ctrl-D). Duplicates are
// dropped, keeping the first. No IDs at all, or "-" mixed with other arguments, is USAGE.
func ReadIDs(rc *runctx.Context, args []string) ([]string, error) {
	var raw []string
	switch {
	case len(args) == 1 && args[0] == "-":
		if rc == nil || rc.Stdin == nil {
			break
		}
		data, err := io.ReadAll(rc.Stdin)
		if err != nil {
			if ctxErr := rc.Context().Err(); ctxErr != nil {
				return nil, ctxErr
			}
			e := clierr.New(clierr.IO, "Could not read IDs from stdin.")
			e.Fix = "Pipe the IDs in, one per line or NUL-separated, then run the same command."
			return nil, e
		}
		raw = SplitIDs(data)
	default:
		for _, a := range args {
			if a == "-" {
				return nil, UsageError("- reads IDs from stdin and cannot be mixed with IDs given as arguments.",
					"Pass the IDs as arguments, or pipe them all in and pass only -.")
			}
		}
		raw = args
	}
	ids := Dedupe(raw)
	if len(ids) == 0 {
		return nil, UsageError("No asset IDs given.",
			"Pass one or more public IDs, or - to read them from stdin, one per line.")
	}
	return ids, nil
}

// NoIDsOnStdin is the outcome of a batch command given - with nothing on stdin.
const NoIDsOnStdin = "No IDs on stdin; nothing to do."

// ReadIDsOrNone is ReadIDs, except that - with no IDs on stdin (an empty pipe, such as
// `cld ls F -q | cld rm - --yes` when F is empty) is not an error: none is true, and the
// command returns NothingToDo. IDs given as arguments are read as ReadIDs reads them.
func ReadIDsOrNone(rc *runctx.Context, args []string) (ids []string, none bool, err error) {
	ids, err = ReadIDs(rc, args)
	var e *clierr.Error
	if err != nil && len(args) == 1 && args[0] == "-" && errors.As(err, &e) && e.Code == clierr.Usage {
		return nil, true, nil
	}
	return ids, false, err
}

// NothingToDo is the result of a batch command with no IDs on stdin: an empty batch, a success.
func NothingToDo() output.Result {
	res := output.Batch()
	res.Outcome = NoIDsOnStdin
	return res
}

// SplitIDs splits stdin data into IDs: on NUL when data contains one, else on newlines with a
// trailing carriage return removed. Empty entries are skipped; nothing else is trimmed.
func SplitIDs(data []byte) []string {
	var parts []string
	if bytes.IndexByte(data, 0) >= 0 {
		parts = strings.Split(string(data), "\x00")
	} else {
		parts = strings.Split(string(data), "\n")
		for i, p := range parts {
			parts[i] = strings.TrimSuffix(p, "\r")
		}
	}
	out := parts[:0]
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Dedupe returns ids without empty strings and repeats, keeping the first of each, as a new
// slice.
func Dedupe(ids []string) []string {
	seen := make(map[string]bool, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// Batches splits ids into consecutive slices of at most n, in order. n below 1 is one batch
// holding every ID. No IDs is no batches.
func Batches(ids []string, n int) [][]string {
	if len(ids) == 0 {
		return nil
	}
	if n < 1 {
		n = len(ids)
	}
	out := make([][]string, 0, (len(ids)+n-1)/n)
	for start := 0; start < len(ids); start += n {
		end := min(start+n, len(ids))
		out = append(out, ids[start:end:end])
	}
	return out
}

// Path returns the API path /v1_1/<cloud>/<segment>/..., each segment escaped whole (a "/" in
// one is escaped too). An empty cloud or segment, or one with a "." or ".." part, is USAGE
// (transport.PathSegment): a free-text --type of ".." must not reach another endpoint.
func Path(cloud string, segments ...string) (string, error) {
	var b strings.Builder
	b.WriteString("/v1_1")
	for i, s := range append([]string{cloud}, segments...) {
		what := "A value"
		if i == 0 {
			what = "The cloud name"
		}
		seg, err := transport.PathSegmentFor(what, s, false)
		if err != nil {
			return "", err
		}
		b.WriteString("/" + seg)
	}
	return b.String(), nil
}

// ResourcePath returns /v1_1/<cloud>/resources/<resourceType>/<deliveryType>/<publicID>, the
// public ID escaped piece by piece with its slashes kept (a public ID in a folder). A public ID
// with a "." or ".." part is refused as cld admin refuses it.
func ResourcePath(cloud, resourceType, deliveryType, publicID string) (string, error) {
	p, err := Path(cloud, "resources", resourceType, deliveryType)
	if err != nil {
		return "", err
	}
	id, err := transport.PathSegmentFor("The public ID", publicID, true)
	if err != nil {
		return "", err
	}
	return p + "/" + id, nil
}

// UnclaimedWarning is the warning of a command that hands out delivery URLs (url, upload,
// upload_dir, get) when creds are those of a claimable cloud cld last saw unclaimed
// (config.Credentials.Claimable), else "": UnclaimedText at the run's clock (rc.Now, else the
// time now). It never carries the claim link (whoever opens it can take the cloud, and warnings
// land in logs), so it never reads the keychain. Each command adds it once per run.
func UnclaimedWarning(rc *runctx.Context, creds config.Credentials) string {
	if !creds.Unclaimed() {
		return ""
	}
	now := time.Now()
	if rc != nil && rc.Now != nil {
		now = rc.Now()
	}
	return UnclaimedText(rc.GOOSName(), creds, now)
}

// UnclaimedText is the warning for creds, a claimable cloud not known to be claimed, at now;
// "" for any other credentials. After its
// expiry: for a saved configuration, that cld init checks it (it then records a claim, sets up a
// replacement, or says what it found); for credentials from the environment or -c, which cld
// never changes, only the date. Before: that cld cannot tell whether it has been claimed, where
// its media is delivered and when it is removed if it has not, pointing to cld init for the
// claim link, and how to record a claim so the warning stops (RecordClaimHint). A part cld does
// not know (no delivery_ips, no expires_at) is left out.
//
// cld cannot ask the service whether a cloud was claimed (there is no status call), so the text
// leads with that uncertainty and never says the cloud IS
// unclaimed or WILL be removed: an agent reading it must not tell a person their cloud is going
// away when they may have claimed it. A delivery URL opened from an address not in the list
// answers 401 with x-cld-error "ACL deny" (the service's guidance), which the text names, since
// that is what a person sees first.
//
// goos is the platform a command in it is printed for (RecordClaimHint).
func UnclaimedText(goos string, creds config.Credentials, now time.Time) string {
	if !creds.Unclaimed() {
		return ""
	}
	if creds.Expired(now) {
		text := "This cloud was created unclaimed; unless it was claimed, it expired on " + creds.ExpiresAt + "."
		if _, saved := config.SavedName(creds.Source); saved {
			text += " Run cld init to check it."
		}
		return text + " If it was claimed, " + RecordClaimHint(goos, creds) + " to record that and stop this warning."
	}
	to := "the addresses it was created for"
	if len(creds.DeliveryIPs) > 0 {
		to = strings.Join(creds.DeliveryIPs, ", ")
	}
	removed := "the cloud is removed"
	if creds.ExpiresAt != "" {
		removed += " on " + creds.ExpiresAt
	}
	return "This cloud was created unclaimed, and cld cannot tell whether it has been claimed since. If it has not, media is delivered only to " + to +
		` (elsewhere a delivery URL answers 401 with x-cld-error: ACL deny) and ` + removed + "; cld init shows the claim link. " +
		"If it has, " + RecordClaimHint(goos, creds) + " to record that and stop this warning."
}

// RecordClaimHint says how a person records that the claimable cloud of creds was claimed, as
// the middle of a sentence: for a saved configuration, "run cld init --mark-claimed" (with
// --profile <name> when it was named that way rather than being the default); for credentials from
// the environment or -c, which cld never changes, to add the claimed=true query option to the
// address.
//
// goos is the platform the command is printed for (shellword): when the name cannot be written
// safely there, the hint names the flag and the configuration in prose instead.
func RecordClaimHint(goos string, creds config.Credentials) string {
	name, saved := config.SavedName(creds.Source)
	switch {
	case !saved:
		return "add the query option " + config.ClaimedOption + "=true to its address (?" + config.ClaimedOption + "=true, or &" +
			config.ClaimedOption + "=true after other options)"
	case creds.Source == config.DefaultSource(name):
		return "run cld init --mark-claimed"
	}
	if q, ok := shellword.Quote(goos, name); ok {
		return "run cld init --mark-claimed --profile " + q
	}
	return "run cld init --mark-claimed with --profile and the configuration's name, " + name + " (" + shellword.NotShown + ")"
}

// RecordedClaimGoneFix is the fix of the service's own 401 (AUTH_INVALID, with its JSON
// message) for creds that are a saved configuration of a claimable cloud with a claim recorded
// (claimed=true) and past its expiry: the claim was only recorded locally, which the service
// never confirmed, so the cloud was most likely not claimed and has been removed. It names the
// way out. ok is false for any other credentials, or before the expiry.
func RecordedClaimGoneFix(goos string, creds config.Credentials, now time.Time) (fix string, ok bool) {
	name, saved := config.SavedName(creds.Source)
	t, known := creds.Expiry()
	if !saved || !creds.Claimable() || !creds.Claimed() || !known || now.Before(t) {
		return "", false
	}
	var remove string
	if q, ok := shellword.Quote(goos, name); ok {
		remove = "Remove the configuration with cld config -rm " + q + " --yes"
	} else {
		remove = "Remove the configuration (" + name + ") with cld config -rm and --yes (" + shellword.NotShown + ")"
	}
	return "The claim of " + creds.CloudName + " was only recorded locally (" + config.ClaimedOption + "=true in " + name +
		"), on a person's word with cld init --mark-claimed or by cld init's own check; the service never confirmed it, and past the expiry (" + creds.ExpiresAt +
		") it rejects these credentials, so the cloud was most likely not claimed and has been removed. " +
		remove + ", then run cld init --claimable for a new claimable cloud " +
		"(it uses other credentials instead when they are set up as the default or in the environment); " +
		"if it really was claimed, save its current credentials from the Cloudinary console with cld config -n.", true
}

// WithRecordedClaimGoneFix returns err with RecordedClaimGoneFix as its fix when err is the
// service's own 401 (service401, as whoami.PingService reports it, and AUTH_INVALID) and the fix
// applies to creds at now; otherwise err unchanged.
func WithRecordedClaimGoneFix(goos string, err error, service401 bool, creds config.Credentials, now time.Time) error {
	var e *clierr.Error
	if !service401 || !errors.As(err, &e) || e.Code != clierr.AuthInvalid {
		return err
	}
	fix, ok := RecordedClaimGoneFix(goos, creds, now)
	if !ok {
		return err
	}
	c := *e
	c.Fix = fix
	return &c
}

// ClaimReadWarning says that a claim link could not be read from the keychain, and why, from
// the keychain's sentinel errors only.
func ClaimReadWarning(err error) string {
	why := "it refused or failed"
	switch {
	case errors.Is(err, keychain.ErrUnavailable):
		why = "no keychain is available here"
	case errors.Is(err, keychain.ErrNotFound):
		why = "it has no entry for it"
	case errors.Is(err, keychain.ErrTimeout), errors.Is(err, context.DeadlineExceeded):
		why = "it did not answer"
	}
	return "The claim link could not be read from the keychain: " + why + "."
}

// TimeLeft writes a time left as people read it at a glance: "23h", "45m", or "less than a
// minute"; a negative one is "0m".
func TimeLeft(d time.Duration) string {
	switch {
	case d >= time.Hour:
		return strconv.Itoa(int(d/time.Hour)) + "h"
	case d >= time.Minute:
		return strconv.Itoa(int(d/time.Minute)) + "m"
	case d > 0:
		return "less than a minute"
	}
	return "0m"
}

// UsageError is a USAGE error with its own fix.
func UsageError(msg, fix string) *clierr.Error {
	e := clierr.New(clierr.Usage, msg)
	e.Fix = fix
	return e
}

// CheckChoice returns a USAGE error naming flag when value is not one of choices.
func CheckChoice(flag, value string, choices ...string) error {
	for _, c := range choices {
		if value == c {
			return nil
		}
	}
	return UsageError(fmt.Sprintf("%s %q is not one of %s.", flag, value, strings.Join(choices, ", ")),
		fmt.Sprintf("Pass %s with one of: %s.", flag, strings.Join(choices, ", ")))
}

// ItemError turns a failed item's error into its batch outcome error: the code, and the message
// followed by the server's own message when there is one.
func ItemError(err error) *output.ItemError {
	var e *clierr.Error
	if !errors.As(err, &e) || e == nil {
		e = clierr.New(clierr.Internal, err.Error())
	}
	msg := e.Message
	// The request runtime already puts the server's message in Message, flattened to one line and
	// cut when long; append it only when a caller built the error without it.
	if e.APIMessage != "" && !strings.Contains(msg, messageHead(e.APIMessage)) {
		msg = strings.TrimSuffix(msg, ".") + ": " + e.APIMessage
	}
	return &output.ItemError{Code: string(e.Code), Message: msg, Fix: e.Fix, HTTPStatus: e.HTTPStatus}
}

// messageHead returns the start of a server message as the request runtime writes it into an
// error's message: white space runs as single spaces, and at most the first 200 runes.
func messageHead(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 200 {
		s = string(r[:200])
	}
	return s
}

// Progress returns a progress function for internal/core packages (event, key, value, key,
// value...) that reports through rc.Progress.
func Progress(rc *runctx.Context) func(event string, kv ...any) {
	return func(event string, kv ...any) {
		fields := make([]output.Field, 0, (len(kv)+1)/2)
		for i := 0; i < len(kv); i += 2 {
			var v any
			if i+1 < len(kv) {
				v = kv[i+1]
			}
			fields = append(fields, output.Field{Name: fmt.Sprint(kv[i]), Value: v})
		}
		rc.Progress(event, fields...)
	}
}

// SetInt is a pflag value for an int that records whether the flag was given, so a command can
// tell a default from an explicit value. Bind it with fs.VarP(&assets.SetInt{P: &n, Given: &set}).
type SetInt struct {
	P     *int
	Given *bool
}

var _ pflag.Value = (*SetInt)(nil)

// String returns the current value.
func (v *SetInt) String() string {
	if v == nil || v.P == nil {
		return "0"
	}
	return strconv.Itoa(*v.P)
}

// Set parses s as a whole number and records that the flag was given.
func (v *SetInt) Set(s string) error {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return fmt.Errorf("%q is not a whole number", s)
	}
	*v.P = n
	if v.Given != nil {
		*v.Given = true
	}
	return nil
}

// Type is the value's type name in help.
func (v *SetInt) Type() string { return "int" }

// NoteGiven makes the flag named name in fs record in *set whether it was given, keeping its
// value, type and help. It panics when fs has no such flag (a programming error).
func NoteGiven(fs *pflag.FlagSet, name string, set *bool) {
	fl := fs.Lookup(name)
	if fl == nil {
		panic("assets.NoteGiven: no flag " + name)
	}
	fl.Value = &givenValue{Value: fl.Value, set: set}
}

// givenValue records that a flag was given, then sets it as the wrapped value does.
type givenValue struct {
	pflag.Value
	set *bool
}

// Set records that the flag was given and parses s.
func (g *givenValue) Set(s string) error {
	*g.set = true
	return g.Value.Set(s)
}

// CheckType checks a free-text delivery type (--type) before anything is asked or sent: a "."
// or ".." part is USAGE naming flag. An empty one is the command's default, not checked here.
func CheckType(flag, value string) error {
	if value == "" {
		return nil
	}
	return transport.CheckPathValueFor(flag, value)
}

// GetHint is how a fix names `cld get <id>` for goos: that command (shellword), or, when the
// public ID cannot be written safely in one there, the command and the ID in prose.
func GetHint(goos, id string) string {
	if line, ok := shellword.Line(goos, "cld", "get", id); ok {
		return line
	}
	return "cld get and the asset's public ID (" + shellword.NotShown + ")"
}
