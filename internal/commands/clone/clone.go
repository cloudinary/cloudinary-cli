// Package clone is the `cld clone <target>` command: it copies assets found by a search on the
// current product environment (the source) to another one (the target), named by a saved
// configuration or a cloudinary:// address. It ports the old CLI's
// cloudinary_cli/modules/clone.py.
//
// The target is checked first: a saved name is read from the old CLI's config file (never
// changed), an address is declared secret before anything else, a browser sign-in is
// AUTH_MISSING, the same cloud as the source is USAGE, and GET /v1_1/<target>/ping with the
// target's credentials must succeed (401 is AUTH_INVALID naming the target). Then the source
// is searched (POST /v1_1/<source>/resources/search, 500 per page, every page): with more than
// one page, or with -ow (which can replace assets at the target), the command asks before
// copying anything, unless -F or --yes (USAGE naming both off a terminal). Each asset is then
// uploaded to the target by address, on -w workers: the target fetches the asset from a source
// URL it can read. A public asset's URL is its secure_url; an asset restricted by an access
// control token, or of type private or authenticated, gets a signed, time-limited URL (-ue
// seconds): a token URL when the source credentials have an auth_token, else the Admin API's
// private download URL. A signed URL is secret: it is never shown.
//
// Without -ow an asset already at the target is kept (overwrite=false) and reported as already
// there. Outcomes are listed in search order; a failed asset makes the run PARTIAL; a rate
// limit or rejected credentials stop the run (Result.Stop) with the assets not sent listed as
// not attempted; Ctrl-C is CANCELLED. --dry-run searches and checks the target (reads) and
// uploads nothing.
//
// Flags keep the old names: -F/--force, -ow/--overwrite, -w/--concurrent_workers,
// -fi (old --fields, here --copy-field: --fields is the global output-field selection),
// -se/--search_exp, --async, -nu/--notification_url and -ue/--url_expiry. Every long flag is
// accepted with "_" and with "-". The multi-letter short flags are rewritten by the
// integration pre-pass (OldShortFlags).
//
// Arguments: the target (exactly one).
package clone

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/cldurl"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/interact"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/mask"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/sign"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/suggest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/upload"
)

// Use is the command's usage line.
const Use = "clone <target>"

// Short is the command's one-line summary.
const Short = "Copy assets found by a search to another product environment."

// MinArgs and MaxArgs bound the positional arguments: exactly one target.
const (
	MinArgs = 1
	MaxArgs = 1
)

// Defaults and limits, as in the old CLI.
const (
	DefaultWorkers   = 30
	DefaultURLExpiry = 3600
	// PageSize is the search's page size.
	PageSize = 500
	// MaxPages bounds the search.
	MaxPages = 10000
)

// Long is the command's help text.
const Long = "The target is the name of a saved configuration (the old CLI's config file), or a\n" +
	"cloudinary://<api_key>:<api_secret>@<cloud_name> address. Prefer a saved name: an address\n" +
	"typed on the command line stays in the shell history. The source is the current\n" +
	"credentials. Assets are found with -se (default: every upload, private and authenticated\n" +
	"asset) and copied with the same public ID, type, resource type, display name, asset folder\n" +
	"and access control, plus the fields named by -fi (tags, context). An asset already at the\n" +
	"target is kept unless -ow is given. Restricted assets are fetched by the target through a\n" +
	"signed URL that expires after -ue seconds. More than one page of matches (500), and -ow,\n" +
	"ask first (-F or --yes off a terminal)."

// The values of the action field.
const (
	ActionCopied       = "copied"
	ActionAlreadyThere = "already there"
	ActionWouldCopy    = "would copy"
)

// Item field names, after id, ok and error.
const (
	FieldAction       = "action"
	FieldResourceType = "resource_type"
	FieldType         = "type"
)

// Progress events, each with done and total.
const (
	EventItem      = "clone.item"
	EventCancelled = "clone.cancelled"
)

// The fields -fi may copy, as in the old CLI's help.
var copyFieldChoices = []string{"tags", "context"}

// CopyFields returns the fields --copy-field (old -fi) may name, as a new slice.
func CopyFields() []string { return slices.Clone(copyFieldChoices) }

// allowedTypes are the delivery types clone copies, in the old CLI's order.
var allowedTypes = []string{"upload", "private", "authenticated"}

// searchFields are the fields the old CLI asks the search to return.
var searchFields = []string{"tags", "context", "access_control", "secure_url", "display_name", "format"}

// Examples returns example command lines for help, as a new slice.
func Examples() []string {
	return []string{
		"cld clone staging -fi tags,context -F",
		"cld clone staging -se tags:hero -w 10 --yes",
		"cld clone staging -se folder:products -ow -F",
		"cld clone staging --dry-run",
	}
}

// Fields returns the declared field names of each item, in order: id, ok, error, action,
// resource_type, type.
func Fields() []string {
	return append(output.BatchFields(), FieldAction, FieldResourceType, FieldType)
}

// OldShortFlags maps the old CLI's multi-letter short flags, which pflag cannot declare, to the
// long flags the integration layer rewrites them to before parsing. -fi becomes --copy-field,
// since --fields is the global output-field selection.
func OldShortFlags() map[string]string {
	return map[string]string{
		"-ow": "--overwrite",
		"-fi": "--copy-field",
		"-se": "--search_exp",
		"-nu": "--notification_url",
		"-ue": "--url_expiry",
	}
}

// Options are the command's own flags.
type Options struct {
	// Force is -F, --force: copy every page of matches without asking.
	Force bool
	// Overwrite is -ow, --overwrite: replace assets already at the target.
	Overwrite bool
	// Workers is -w, --concurrent_workers: uploads at once (default 30, at least 1).
	Workers int
	// CopyFields is --copy-field (old -fi, --fields): tags and/or context; repeatable,
	// comma-separated.
	CopyFields []string
	// SearchExp is -se, --search_exp: the search expression (default: everything).
	SearchExp string
	// Async is --async: the target copies in the background.
	Async bool
	// NotificationURL is -nu, --notification_url: the target's webhook for each upload.
	NotificationURL string
	// URLExpiry is -ue, --url_expiry: seconds a signed source URL stays valid (default 3600).
	URLExpiry int
}

// listValue is a repeatable string flag shared by its two spellings: each use appends.
type listValue struct{ p *[]string }

func (v listValue) String() string     { return strings.Join(*v.p, ",") }
func (v listValue) Set(s string) error { *v.p = append(*v.p, s); return nil }
func (v listValue) Type() string       { return "strings" }

// BindFlags adds the command's flags to fs, bound to o. Each long flag with "_" or "-" has a
// "-" spelling (shown in help) and an "_" spelling (hidden), the old CLI's.
func BindFlags(fs *pflag.FlagSet, o *Options) {
	spell := func(name string) (shown, alt string) {
		shown = strings.ReplaceAll(name, "_", "-")
		if alt = strings.ReplaceAll(name, "-", "_"); alt == shown {
			alt = ""
		}
		return shown, alt
	}
	hidden := func(alt string, add func(string)) {
		if alt != "" {
			add(alt)
			_ = fs.MarkHidden(alt)
		}
	}
	boolean := func(p *bool, name, short, usage string) {
		shown, alt := spell(name)
		fs.BoolVarP(p, shown, short, false, usage)
		hidden(alt, func(n string) { fs.BoolVar(p, n, false, usage) })
	}
	str := func(p *string, name, short, usage string) {
		shown, alt := spell(name)
		fs.StringVarP(p, shown, short, "", usage)
		hidden(alt, func(n string) { fs.StringVar(p, n, "", usage) })
	}
	integer := func(p *int, name, short string, def int, usage string) {
		shown, alt := spell(name)
		fs.IntVarP(p, shown, short, def, usage)
		hidden(alt, func(n string) { fs.IntVar(p, n, def, usage) })
	}
	boolean(&o.Force, "force", "F", "Copy without asking, for more than one page of matches or -ow (as --yes)")
	boolean(&o.Overwrite, "overwrite", "", "Replace assets already at the target; asks first unless -F or --yes (old -ow)")
	integer(&o.Workers, "concurrent_workers", "w", DefaultWorkers, "Uploads at once, 1 or more")
	v := listValue{&o.CopyFields}
	fs.Var(v, "copy-field", "Also copy this `field`: tags or context; repeat or separate with commas (old -fi, --fields)")
	fs.Var(v, "copy_field", "Also copy this field")
	_ = fs.MarkHidden("copy_field")
	str(&o.SearchExp, "search_exp", "", "Copy the assets matching this search `expression` (old -se; default: all)")
	fs.BoolVar(&o.Async, "async", false, "Let the target copy in the background")
	str(&o.NotificationURL, "notification_url", "", "The target calls this `url` for each copy (old -nu)")
	integer(&o.URLExpiry, "url_expiry", "", DefaultURLExpiry, "Seconds a signed source URL stays valid (old -ue)")
}

// Run copies the assets and returns one outcome per asset, in search order. It never writes to
// a stream: progress goes through rc.Progress, the question through interact.
func (o *Options) Run(rc *runctx.Context, args []string) (output.Result, error) {
	if len(args) != 1 {
		return output.Result{}, assets.UsageError("clone takes exactly one target.",
			"Pass the name of a saved configuration, or a cloudinary:// address, as the only argument.")
	}
	target := args[0]
	// An address is a secret: declared before anything can print it.
	isAddress := strings.Contains(target, "://")
	if isAddress {
		rc.DeclareSecret(target)
		if s, ok := mask.URLSecret(target); ok {
			rc.DeclareSecret(s)
		}
	}
	if err := o.check(); err != nil {
		return output.Result{}, err
	}
	expr, err := Expression(o.SearchExp)
	if err != nil {
		return output.Result{}, err
	}
	src, err := rc.Credentials()
	if err != nil {
		return output.Result{}, err
	}
	if src.SignIn != "" {
		// Each asset is copied from a private download address signed with the source's secret.
		return output.Result{}, config.NeedsSecret(src, "Cloning from a cloud", "")
	}
	dst, label, err := resolveTarget(rc, target, isAddress)
	if err != nil {
		return output.Result{}, err
	}
	if strings.EqualFold(dst.CloudName, src.CloudName) {
		return output.Result{}, assets.UsageError("The target is the same cloud as the source.",
			"Pass a target for another product environment: a saved configuration name or a cloudinary:// address; nothing was sent.")
	}
	token, err := sourceToken(rc, src)
	if err != nil {
		return output.Result{}, err
	}
	tcl, err := rc.ClientFor(dst)
	if err != nil {
		return output.Result{}, err
	}
	if err := ping(rc, tcl, dst.CloudName, label); err != nil {
		return output.Result{}, err
	}
	scl, err := rc.Client()
	if err != nil {
		return output.Result{}, err
	}
	found, declined, err := o.search(rc, scl, src.CloudName, dst.CloudName, expr)
	if err != nil {
		return output.Result{}, err
	}
	if declined {
		res := output.Batch()
		res.Outcome = "Nothing copied."
		return res, nil
	}
	if len(found) == 0 {
		res := output.Batch()
		res.DryRun = rc.Options.DryRun
		res.Outcome = fmt.Sprintf("No assets in %s match the search; nothing copied.", src.CloudName)
		return res, nil
	}
	return o.copyAll(rc, tcl, src, dst, label, token, found)
}

// check validates the flags before anything is read or sent.
func (o *Options) check() error {
	if o.Workers < 1 {
		return assets.UsageError(fmt.Sprintf("-w %d is not a number of workers.", o.Workers),
			fmt.Sprintf("Pass -w 1 or more (default %d).", DefaultWorkers))
	}
	if o.URLExpiry < 1 {
		return assets.UsageError(fmt.Sprintf("-ue %d is not a positive number of seconds.", o.URLExpiry),
			fmt.Sprintf("Pass -ue %d or another number of seconds.", DefaultURLExpiry))
	}
	for _, f := range o.copyFields() {
		if err := assets.CheckChoice("-fi", f, copyFieldChoices...); err != nil {
			return err
		}
	}
	return nil
}

// copyFields is -fi split on commas, trimmed, without empty entries or repeats.
func (o *Options) copyFields() []string {
	var out []string
	for _, v := range o.CopyFields {
		for _, f := range strings.Split(v, ",") {
			if f = strings.TrimSpace(f); f != "" && !slices.Contains(out, f) {
				out = append(out, f)
			}
		}
	}
	return out
}

// typeFilter finds the type filters of an expression, as the old CLI's regular expression does.
var typeFilter = regexp.MustCompile(`\btype\s*[:=]\s*(\w+)`)

// Expression returns the search expression clone runs for exp, as the old CLI's
// _normalize_search_expression: empty is every allowed type; an expression with no type filter
// gets " AND (type:upload OR type:private OR type:authenticated)" appended; one whose type filters
// are all allowed is kept as it is; any other type is USAGE.
func Expression(exp string) (string, error) {
	parts := make([]string, len(allowedTypes))
	for i, t := range allowedTypes {
		parts[i] = "type:" + t
	}
	defaults := strings.Join(parts, " OR ")
	if exp == "" {
		return defaults, nil
	}
	found := typeFilter.FindAllStringSubmatch(exp, -1)
	if len(found) == 0 {
		return exp + " AND (" + defaults + ")", nil
	}
	var bad []string
	for _, m := range found {
		if t := "type:" + m[1]; !slices.Contains(allowedTypes, m[1]) && !slices.Contains(bad, t) {
			bad = append(bad, t)
		}
	}
	if len(bad) > 0 {
		slices.Sort(bad)
		return "", assets.UsageError(
			fmt.Sprintf("The search expression has types clone cannot copy: %s.", strings.Join(bad, ", ")),
			"Search for type:upload, type:private or type:authenticated only, or leave the type out to copy all three.")
	}
	return exp, nil
}

// resolveTarget returns the target's credentials and a label naming it in messages: a
// cloudinary:// address (already declared secret) or a saved configuration name.
func resolveTarget(rc *runctx.Context, target string, isAddress bool) (config.Credentials, string, error) {
	if strings.TrimSpace(target) == "" {
		return config.Credentials{}, "", assets.UsageError("The target is empty.",
			"Pass the name of a saved configuration, or a cloudinary:// address.")
	}
	if isAddress {
		const label = "the target address"
		if !strings.HasPrefix(strings.ToLower(target), config.Scheme+"://") {
			return config.Credentials{}, "", assets.UsageError("The target is not a cloudinary:// address.",
				"Pass a saved configuration name, or an address of the form "+config.URLShape+".")
		}
		creds, err := config.ParseURL(target, "")
		if err != nil {
			return config.Credentials{}, "", targetParseError(err, "The target address")
		}
		return creds, label, nil
	}
	f, err := config.Load(config.Path(rc.Getenv, rc.HomeDir))
	if err != nil {
		return config.Credentials{}, "", err
	}
	raw, ok := f.Lookup(target)
	if !ok && f.NotAddress(target) {
		e := clierr.New(clierr.IO, "The saved configuration "+target+" in "+f.Path+" is not a cloudinary:// address.")
		e.Fix = "Save it as a " + config.URLShape + " string, or pass another target; cld did not change the file."
		return config.Credentials{}, "", e
	}
	if !ok {
		return config.Credentials{}, "", unknownTarget(target, f)
	}
	rc.DeclareSecret(raw)
	if s, ok := mask.URLSecret(raw); ok {
		rc.DeclareSecret(s)
	}
	creds, err := config.ParseURL(raw, config.ProfileSource(target))
	if err != nil {
		return config.Credentials{}, "", targetParseError(err, "The saved configuration "+target)
	}
	return creds, "the saved configuration " + target, nil
}

// targetParseError rewrites a parse error of the target to name it, keeping its code. A browser
// sign-in is AUTH_MISSING, as for any command.
func targetParseError(err error, label string) error {
	var e *clierr.Error
	if !errors.As(err, &e) {
		return err
	}
	out := *e
	switch e.Code {
	case clierr.AuthMissing:
		out.Message = label + " is a sign-in of the old CLI, which cld cannot use."
		out.Fix = "Save the target with an API key, as " + config.URLShape + ", and pass its name."
	default:
		out.Message = label + " is not a valid cloudinary:// address."
		out.Fix = "Use the form " + config.URLShape + ", saved under a name you pass as the target."
	}
	return &out
}

// unknownTarget is the USAGE error for a target that is no saved name.
func unknownTarget(name string, f *config.File) *clierr.Error {
	e := clierr.New(clierr.Usage, "No saved configuration named "+name+".")
	names := f.Names()
	switch near := suggest.Closest(name, names); {
	case len(names) == 0:
		e.Fix = "No configurations are saved in " + f.Path + "; pass a saved configuration name or a cloudinary:// address as the target."
	case len(near) > 0:
		e.Fix = "Did you mean " + strings.Join(near, " or ") + "? Pass a saved configuration name as the target."
	case len(names) <= 5:
		e.Fix = "Pass a saved configuration name as the target: " + strings.Join(names, ", ") + "."
	default:
		e.Fix = "Pass a saved configuration name as the target, such as " + strings.Join(names[:5], ", ") + "."
	}
	return e
}

// ping checks the target with its own credentials before anything is copied. Rejected
// credentials are AUTH_INVALID naming the target.
func ping(rc *runctx.Context, cl *transport.Client, cloud, label string) error {
	path, err := assets.Path(cloud, "ping")
	if err != nil {
		return err
	}
	_, err = cl.Do(rc.Context(), transport.Request{
		Method:     http.MethodGet,
		Path:       path,
		Auth:       transport.AuthBasic,
		Idempotent: true,
	})
	if err == nil {
		return nil
	}
	var e *clierr.Error
	if !errors.As(err, &e) {
		return err
	}
	out := *e
	switch e.Code {
	case clierr.AuthInvalid:
		out.Message = "The target " + cloud + " rejected the credentials of " + label + "."
		out.Fix = "Check the API key and secret of " + label + "; nothing was copied."
	case clierr.Cancelled:
		return err
	default:
		out.Message = "Could not check the target " + cloud + ": " + e.Message
	}
	return &out
}

// sourceToken returns the source's auth_token settings (auth_token[key]=... options), or nil.
// The key is declared secret. Settings that cannot make a token are USAGE before anything is
// sent, as the old CLI checked them first.
func sourceToken(rc *runctx.Context, src config.Credentials) (map[string]any, error) {
	var tok map[string]any
	for k, v := range src.Options {
		name, ok := strings.CutPrefix(k, "auth_token[")
		if !ok || !strings.HasSuffix(name, "]") {
			continue
		}
		if tok == nil {
			tok = map[string]any{}
		}
		tok[strings.TrimSuffix(name, "]")] = v
	}
	if tok == nil {
		return nil, nil
	}
	if key, ok := tok["key"].(string); ok {
		rc.DeclareSecret(key)
	}
	cfg := assets.DeliveryConfig(src)
	cfg.AuthToken = tok
	if _, err := cldurl.Build(cfg, "sample.jpg", cldurl.Options{
		"sign_url": true, "auth_token": map[string]any{"expiration": int64(1)},
	}); err != nil {
		var e *clierr.Error
		msg := err.Error()
		if errors.As(err, &e) {
			msg = e.Message
		}
		ue := clierr.New(clierr.Usage, "The source's auth_token settings cannot make a token: "+strings.TrimSuffix(msg, ".")+".")
		ue.Fix = "Fix the auth_token options of the source credentials, or remove them to use private download URLs."
		return nil, ue
	}
	return tok, nil
}

// searchBody is the search request, in the old CLI's key order.
type searchBody struct {
	Expression string   `json:"expression"`
	Fields     []string `json:"fields"`
	MaxResults int      `json:"max_results"`
	NextCursor string   `json:"next_cursor,omitempty"`
}

// searchPage is one search answer.
type searchPage struct {
	list   []map[string]any
	cursor string
	total  any
}

// fetch gets one page of the search on the source.
func fetch(rc *runctx.Context, cl *transport.Client, path, expr, cursor string) (searchPage, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(searchBody{Expression: expr, Fields: searchFields, MaxResults: PageSize, NextCursor: cursor}); err != nil {
		return searchPage{}, clierr.New(clierr.Internal, "could not encode the search")
	}
	resp, err := cl.Do(rc.Context(), transport.Request{
		Method:     http.MethodPost,
		Path:       path,
		JSONBody:   bytes.TrimSpace(b.Bytes()),
		Encoding:   transport.EncodingJSON,
		Auth:       transport.AuthBasic,
		Idempotent: true,
	})
	if err != nil {
		return searchPage{}, err
	}
	m, err := assets.Decode(resp.Body)
	if err != nil {
		return searchPage{}, err
	}
	p := searchPage{total: m["total_count"]}
	p.cursor, _ = m["next_cursor"].(string)
	list, err := assets.ListField(m, "resources")
	if err != nil {
		return searchPage{}, err
	}
	for _, it := range list {
		obj, _ := it.(map[string]any)
		if obj == nil {
			obj = map[string]any{}
		}
		p.list = append(p.list, obj)
	}
	return p, nil
}

// search returns every asset matching expr on the source, asking first unless -F, --yes or
// --dry-run: before copying more than one page, and with -ow before copying anything, since -ow
// can replace assets at the target. With more than one page and -ow, the one question says
// both. declined is true when the user said no.
func (o *Options) search(rc *runctx.Context, cl *transport.Client, srcCloud, dstCloud, expr string) ([]map[string]any, bool, error) {
	path, err := assets.Path(srcCloud, "resources", "search")
	if err != nil {
		return nil, false, err
	}
	first, err := fetch(rc, cl, path, expr, "")
	if err != nil {
		return nil, false, err
	}
	replacing := ""
	if o.Overwrite {
		replacing = ", replacing any asset in " + dstCloud + " with the same public ID"
	}
	if first.cursor == "" {
		if o.Overwrite && len(first.list) > 0 {
			ok, err := o.confirm(rc, fmt.Sprintf("Copy %s from %s to %s%s?",
				assets.Plural(len(first.list), "asset", "assets"), srcCloud, dstCloud, replacing), OverwriteFix)
			if err != nil || !ok {
				return nil, !ok && err == nil, err
			}
		}
		return first.list, false, nil
	}
	count := "More than " + strconv.Itoa(len(first.list))
	if first.total != nil {
		count = fmt.Sprint(first.total)
	}
	fix := PagesFix
	if o.Overwrite {
		fix = OverwriteFix
	}
	ok, err := o.confirm(rc, fmt.Sprintf("%s assets match in %s; copy them all to %s%s?", count, srcCloud, dstCloud, replacing), fix)
	if err != nil || !ok {
		return nil, !ok && err == nil, err
	}
	all := slices.Clone(first.list)
	cursor := first.cursor
	for pages := 1; cursor != ""; pages++ {
		if pages >= MaxPages {
			e := clierr.New(clierr.Usage, fmt.Sprintf("The search matches more than %d pages of assets.", MaxPages))
			e.Fix = "Narrow the search with -se and run clone once per part; nothing was copied."
			return nil, false, e
		}
		next, err := fetch(rc, cl, path, expr, cursor)
		if err != nil {
			return nil, false, err
		}
		if next.cursor == cursor {
			return nil, false, assets.RepeatedCursor()
		}
		all = append(all, next.list...)
		cursor = next.cursor
	}
	return all, false, nil
}

// The fixes when clone must be confirmed and cannot ask: for more than one page of matches,
// and for -ow.
const (
	PagesFix     = "Pass -F (or --yes) to copy every match, or narrow the search with -se; nothing was copied."
	OverwriteFix = "Pass -F (or --yes) to copy and replace, or drop -ow to keep the assets already at the target; nothing was copied."
)

// confirm asks question unless -F; off a terminal its USAGE error carries fix, which names -F
// as well as --yes.
func (o *Options) confirm(rc *runctx.Context, question, fix string) (bool, error) {
	if o.Force {
		return true, nil
	}
	ok, err := interact.Confirm(rc, question)
	var e *clierr.Error
	if errors.As(err, &e) && e.Code == clierr.Usage {
		e.Fix = fix
		return false, e
	}
	return ok, err
}

// copied is one asset's result from a worker.
type copied struct {
	action string
}

// copyAll uploads every asset to the target on the worker pool and builds the result.
func (o *Options) copyAll(rc *runctx.Context, tcl *transport.Client, src, dst config.Credentials, label string, token map[string]any, found []map[string]any) (output.Result, error) {
	now := time.Now
	if rc.Now != nil {
		now = rc.Now
	}
	ids := make([]string, len(found))
	for i, r := range found {
		ids[i] = str(r["public_id"])
	}
	stop := func(err error) bool { _, ok := assets.Stop(err); return ok }
	done := 0
	ctx := rc.Context()
	results, started, stopErr := assets.RunPool(ctx, o.Workers, found, func(ctx context.Context, _ int, r map[string]any) (copied, error) {
		return o.copyOne(ctx, tcl, src, token, r, now())
	}, stop, assets.PoolOptions{OnDone: func(d, total int) {
		done = d
		rc.Progress(EventItem, output.Field{Name: "done", Value: d}, output.Field{Name: "total", Value: total})
	}})
	if assets.Interrupted(ctx, stopErr) {
		return output.Result{}, assets.Cancelled(rc, EventCancelled, done, len(found))
	}
	extra := func(i int) []output.Field { return fields(nil, found[i]) }
	items := assets.Outcomes(ids, results, started, stopErr, func(i int, c copied) output.ItemOutcome {
		return output.ItemOutcome{ID: ids[i], OK: true, Fields: fields(c.action, found[i])}
	}, extra)
	res := output.Batch(items...)
	res.DryRun = rc.Options.DryRun
	if e, ok := assets.Stop(stopErr); ok {
		if e.Code == clierr.AuthInvalid || e.Code == clierr.Forbidden {
			e.Fix = "Check the API key and secret of " + label + "; " + assets.ContinueNote
		}
		res.Stop = e
	}
	res.Outcome = outcome(items, src.CloudName, dst.CloudName, rc.Options.DryRun)
	if !rc.Options.DryRun && output.AnyRetryable(items) {
		res.Tips = []string{"Run the same command again to retry the failed assets; assets already copied are reported as already there (unless -ow)."}
	}
	return res, nil
}

// copyOne uploads one asset to the target by address.
func (o *Options) copyOne(ctx context.Context, tcl *transport.Client, src config.Credentials, token map[string]any, r map[string]any, now time.Time) (copied, error) {
	source, secret, err := SourceURL(src, token, r, o.URLExpiry, now)
	if err != nil {
		return copied{}, err
	}
	if secret {
		// The whole address and what signs it, before any request: a dry run, an error that
		// echoes the address and progress all go through the run's masking.
		assets.DeclareSignedURL(tcl.DeclareSecret, source)
	}
	resp, err := upload.Remote(ctx, tcl, source, o.Params(r), upload.Options{
		ResourceType: str(r["resource_type"]),
		SecretURL:    secret,
	})
	if err != nil {
		return copied{}, err
	}
	if resp.DryRun {
		return copied{action: ActionWouldCopy}, nil
	}
	m, err := assets.Decode(resp.Body)
	if err != nil {
		return copied{}, err
	}
	if existing, _ := m["existing"].(bool); existing {
		return copied{action: ActionAlreadyThere}, nil
	}
	return copied{action: ActionCopied}, nil
}

// fields is an item's extra fields: action, resource_type and type.
func fields(action any, r map[string]any) []output.Field {
	return []output.Field{
		{Name: FieldAction, Value: action},
		{Name: FieldResourceType, Value: r["resource_type"]},
		{Name: FieldType, Value: r["type"]},
	}
}

// Params are the upload parameters for asset r, as the old CLI's _build_cloned_options builds
// them: public_id, type, access_control (JSON), the -fi fields (tags joined with commas, context
// as key=value pairs joined with |), display_name, asset_folder (from folder, else asset_folder),
// overwrite (false without -ow, so an asset at the target is kept), async and notification_url
// when given. Empty values are left out. resource_type is the upload's path, not a parameter.
func (o *Options) Params(r map[string]any) upload.Params {
	var p upload.Params
	add := func(key string, v any) {
		if s, ok := v.(string); ok && s == "" {
			return
		}
		if v != nil {
			p = append(p, transport.Pair{Key: key, Value: v})
		}
	}
	add("public_id", str(r["public_id"]))
	add("type", str(r["type"]))
	if ac := r["access_control"]; truthy(ac) {
		add("access_control", jsonText(ac))
	}
	for _, f := range o.copyFields() {
		switch f {
		case "tags":
			add("tags", encodeList(r["tags"]))
		case "context":
			add("context", encodeContext(r["context"]))
		}
	}
	add("display_name", str(r["display_name"]))
	if folder := str(r["folder"]); folder != "" {
		add("asset_folder", folder)
	} else {
		add("asset_folder", str(r["asset_folder"]))
	}
	add("overwrite", o.Overwrite)
	if o.Async {
		add("async", true)
	}
	add("notification_url", o.NotificationURL)
	return p
}

// SourceURL returns the address the target fetches asset r from, and whether it is secret
// (signed). A public asset's is its secure_url. An asset whose first access control entry is
// token-based, or of type private or authenticated, gets a URL valid for expiry seconds from now:
// with a source auth token, the delivery URL with a token (what the old CLI meant to build; it
// passed cloudinary_url's (url, options) tuple as the address); otherwise the Admin API's private
// download URL, signed with the source's secret.
func SourceURL(src config.Credentials, token map[string]any, r map[string]any, expiry int, now time.Time) (string, bool, error) {
	typ, rt := str(r["type"]), str(r["resource_type"])
	restricted := tokenRestricted(r["access_control"])
	if !restricted && typ != "private" && typ != "authenticated" {
		u := str(r["secure_url"])
		if u == "" {
			e := clierr.New(clierr.API, "The search gave no secure_url for this asset.")
			e.Fix = "Run the same command again; if it keeps failing, copy this asset with cld upload."
			return "", false, e
		}
		return u, false, nil
	}
	pid, format := str(r["public_id"]), str(r["format"])
	expires := now.Unix() + int64(expiry)
	if restricted && token != nil {
		source := pid
		if rt != "raw" && format != "" {
			source += "." + format
		}
		opt := map[string]any{"expiration": expires}
		if token["expiration"] != nil || token["start_time"] != nil {
			opt = map[string]any{"duration": int64(expiry)}
		}
		cfg := assets.DeliveryConfig(src)
		cfg.AuthToken = token
		u, err := cldurl.Build(cfg, source, cldurl.Options{
			"type": typ, "resource_type": rt, "secure": true, "sign_url": true, "auth_token": opt,
		})
		if err != nil {
			return "", false, err
		}
		return u, true, nil
	}
	alg, _ := sign.ParseAlgorithm(src.Options["signature_algorithm"])
	return cldurl.PrivateDownloadURL(cldurl.Download{
		APIHost: src.APIHost, CloudName: src.CloudName, APIKey: src.APIKey, APISecret: src.APISecret,
		Algorithm: alg, PublicID: pid, Format: format, ResourceType: rt, Type: typ,
		ExpiresAt: expires, Timestamp: now.Unix(),
	}), true, nil
}

// tokenRestricted is the old CLI's test: access_control is a non-empty list whose first entry
// is an object with access_type "token".
func tokenRestricted(ac any) bool {
	list, ok := ac.([]any)
	if !ok || len(list) == 0 {
		return false
	}
	first, ok := list[0].(map[string]any)
	return ok && first["access_type"] == "token"
}

// str is v when it is a string, json.Number's text, else "".
func str(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return string(x)
	}
	return ""
}

// truthy is Python's truth of a decoded JSON value.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case json.Number:
		f, err := x.Float64()
		return err != nil || f != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}

// jsonText is v as compact JSON, not HTML-escaped (the SDK's json_encode); a string as it is.
func jsonText(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if enc.Encode(v) != nil {
		return fmt.Sprint(v)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// encodeList is the SDK's encode_list for tags: a list joined with commas, a string as it is,
// an empty list left out.
func encodeList(v any) any {
	switch x := v.(type) {
	case string:
		return x
	case []any:
		parts := make([]string, 0, len(x))
		for _, it := range x {
			if s, ok := it.(string); ok {
				parts = append(parts, s)
			} else {
				parts = append(parts, jsonText(it))
			}
		}
		if len(parts) == 0 {
			return nil
		}
		return strings.Join(parts, ",")
	}
	return nil
}

// contextEscaper is the SDK's normalize_context_value escaping.
var contextEscaper = strings.NewReplacer("=", `\=`, "|", `\|`)

// encodeContext is the SDK's encode_context: key=value pairs joined with "|", "=" and "|" in a
// value escaped, a list value as JSON. Keys are sorted (the service keeps no order); a string is
// sent as it is; an empty object is left out.
func encodeContext(v any) any {
	switch x := v.(type) {
	case string:
		return x
	case map[string]any:
		if len(x) == 0 {
			return nil
		}
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		pairs := make([]string, len(keys))
		for i, k := range keys {
			var val string
			switch y := x[k].(type) {
			case string:
				val = y
			case json.Number:
				val = string(y)
			default:
				val = jsonText(y)
			}
			pairs[i] = k + "=" + contextEscaper.Replace(val)
		}
		return strings.Join(pairs, "|")
	}
	return nil
}

func failed(items []output.ItemOutcome) int {
	n := 0
	for _, it := range items {
		if !it.OK {
			n++
		}
	}
	return n
}

// outcome is the sentence for people: "Copied 40 assets from a to b (3 already there).", and,
// when any failed, "Copied 37 of 40 assets from a to b (3 already there); 3 failed."
func outcome(items []output.ItemOutcome, src, dst string, dryRun bool) string {
	nFailed := failed(items)
	there := 0
	for _, it := range items {
		if it.OK && len(it.Fields) > 0 && it.Fields[0].Value == ActionAlreadyThere {
			there++
		}
	}
	ok := len(items) - nFailed
	verb := "Copied"
	if dryRun {
		verb = "Would copy"
	}
	var s string
	if nFailed == 0 {
		s = fmt.Sprintf("%s %s from %s to %s", verb, assets.Plural(ok, "asset", "assets"), src, dst)
	} else {
		s = fmt.Sprintf("%s %d of %s from %s to %s", verb, ok, assets.Plural(len(items), "asset", "assets"), src, dst)
	}
	if there > 0 {
		s += fmt.Sprintf(" (%d already there)", there)
	}
	if nFailed > 0 {
		s += fmt.Sprintf("; %d failed", nFailed)
	}
	return s + "."
}
