package apicmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/api/ops"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// An update that replaces its whole object (ops.Operation.Replaces, today only the upload
// preset update) is the one exception to `cld api` sending what it is given: the service clears
// every setting the request leaves out, so a one-setting update would wipe the rest. Unless
// --replace is given, the run reads the object first (Replaces.Read, a GET of the same path)
// and sends its current settings with the given parameters over them. A dry run makes the read
// too, so the request it shows is the one that would be sent.
//
// A merge never changes a setting silently. Each current setting is written back in the form
// the update takes, and only in forms proven against the service (the read forms are
// in testdata/recordings/api/upload-preset-forms.json): text, numbers and booleans as read;
// tags and allowed formats as comma lists; context as escaped k=v pairs; headers as lines;
// coordinates as a,b,c,d|.... A transformation or eager transformation is never taken from the
// read: a read does not include f_auto in them (lossyRead), so when the read shows one that
// is not given, its stored text is taken from the listing (listtext.go) or the run is refused.
// A setting in any other form is refused before anything is written, naming the setting and the
// two ways out.

// flagReplace sends only the parameters given to an update that replaces its whole object.
const flagReplace = "replace"

// replaceUsage is the help line of --replace.
func replaceUsage(op *ops.Operation) string {
	return "Send only the parameters given: the service clears every other setting of the " + op.Replaces.Noun
}

// merged is what a merge did: how many settings the run gives and how many it keeps, and the
// values of the secret-named settings it sends (to be masked).
type merged struct {
	given, kept int
	// read is how many settings the read had, before the given ones replaced any.
	read int
	// listed are the settings whose text was taken from the listing, in order.
	listed  []string
	dryRun  bool
	secrets []string
}

// outcome is the run's outcome sentence for the object named name.
func (m merged) outcome(noun, name string, dryRun bool) string {
	counts := fmt.Sprintf("%s %s: %s changed, %d kept", noun, name, plural(m.given, "setting", "settings"), m.kept)
	if dryRun {
		return "Nothing sent. Would update " + counts + " (read to merge them)."
	}
	return "Updated " + counts + "."
}

// note is the tip (or, when the read had no settings, the warning) that a --json summary
// carries, since its summary line has no outcome: the run read the object and sent its settings
// back.
func (m merged) note(noun string) (text string, warn bool) {
	were, was := "were sent back", "was sent back"
	if m.dryRun {
		were, was = "would be sent back", "would be sent back"
	}
	switch {
	case m.read == 0:
		only := "so only the given ones were sent"
		if m.dryRun {
			only = "so only the given ones would be sent"
		}
		return fmt.Sprintf("The %s was read first and had no current settings to keep, %s.", noun, only), true
	case m.kept == 0:
		return fmt.Sprintf("The %s was read first; every current setting was given, so none %s.", noun, was), false
	}
	if m.kept == 1 {
		were = was
	}
	return fmt.Sprintf("The %s was read first and its %s %s with the given ones; --%s sends only what is given.",
		noun, plural(m.kept, "current setting", "current settings"), were, flagReplace), false
}

// rejectedFix is the fix for the update rejected after a merge: the request carried the object's
// current settings too.
func (m merged) rejectedFix(noun, fix string) string {
	fix = strings.TrimSpace(fix + fmt.Sprintf(" The request included the %s's %s as read; run the same command with --dry-run to see them, or pass --%s to send only what is given.",
		noun, plural(m.kept, "current setting", "current settings"), flagReplace))
	if len(m.listed) == 0 {
		return fix
	}
	// Listed text is sent as stored, so it can be stale (a t_name whose named transformation
	// was deleted since): say where it came from and how to pass a corrected value.
	flags := make([]string, len(m.listed))
	for i, k := range m.listed {
		flags[i] = "--" + NormalizeFlag(k)
	}
	return fix + fmt.Sprintf(" The %s text came from list-upload-presets as stored; if it is no longer valid, pass %s with a corrected value.",
		joinAnd(m.listed), joinAnd(flags))
}

// mergeCurrent reads the object req updates and returns req with a JSON body of its current
// settings, written back in the form the update takes (wireSetting), and the given parameters
// over them. Before the read: nothing given, or a --body member that cannot be merged, is
// USAGE. A failed read, or a read with no settings object, is the run's error, and nothing is
// written.
func (o *opCmd) mergeCurrent(rc *runctx.Context, cl *transport.Client, req transport.Request, name string) (transport.Request, merged, error) {
	var m merged
	given, err := givenPairs(req)
	if err != nil {
		return req, m, err
	}
	if err := o.checkGiven(given); err != nil {
		return req, m, err
	}
	read := transport.Request{Method: "GET", Path: req.Path, Auth: req.Auth, Encoding: transport.EncodingNone, Idempotent: true}
	resp, err := cl.Do(rc.Context(), read)
	if err != nil {
		return req, m, err
	}
	if err := transport.CheckJSON(resp.Status, resp.Body); err != nil {
		return req, m, err
	}
	current, err := o.currentSettings(resp.Body)
	if err != nil {
		return req, m, err
	}
	if err := o.checkReadName(resp.Body, name); err != nil {
		return req, m, err
	}
	isGiven := map[string]bool{}
	for _, p := range given {
		isGiven[p.Key] = true
	}
	// A lossy setting the read shows, not given, is taken from the listing: the extra calls are
	// made only then.
	var listed map[string]json.RawMessage
	for _, p := range current {
		if lossyRead[p.Key] && !isGiven[p.Key] && !blankLossy(p.Value.(json.RawMessage)) && listed == nil {
			if listed, err = o.listedText(rc, cl, req, name, current, isGiven); err != nil {
				return req, m, err
			}
		}
	}
	var body []transport.Pair
	for _, p := range current {
		if isGiven[p.Key] {
			continue
		}
		if lossyRead[p.Key] {
			// Never the read's form: the listing's text, or nothing when the read shows none.
			if v, ok := listed[p.Key]; ok {
				body = append(body, transport.Pair{Key: p.Key, Value: v, Secret: transport.SecretName(p.Key)})
				m.listed = append(m.listed, p.Key)
			}
			continue
		}
		v, err := wireSetting(p.Key, p.Value.(json.RawMessage))
		if errors.Is(err, errNull) {
			continue
		}
		if err != nil {
			e := clierr.New(clierr.Usage, fmt.Sprintf("The %s's current %s cannot be sent back exactly as it was read (%s), so a merge could change it.",
				o.op.Replaces.Noun, p.Key, strings.TrimSuffix(err.Error(), ".")))
			e.Fix = fmt.Sprintf("Nothing was sent. Pass --%s with the value to keep, or --%s to send only what is given (every other setting is cleared).",
				NormalizeFlag(p.Key), flagReplace)
			return req, m, e
		}
		body = append(body, transport.Pair{Key: p.Key, Value: v, Secret: transport.SecretName(p.Key)})
	}
	m.kept, m.given, m.read = len(body), len(given), len(current)
	req.Body, req.JSONBody = append(body, given...), nil
	for _, p := range req.Body {
		if p.Secret {
			if s := pairText(p.Value); s != "" {
				m.secrets = append(m.secrets, s)
			}
		}
	}
	return req, m, nil
}

// checkGiven rejects, before the read, a merge with nothing to change and --body members that
// cannot be merged: the settings object itself, and a name (the service does not rename a
// preset with it).
func (o *opCmd) checkGiven(given []transport.Pair) error {
	if len(given) == 0 {
		return usage(fmt.Sprintf("%s was given no setting to change.", o.path()),
			fmt.Sprintf("Pass the settings to change, for example --tags a,b; run `%s --help` to see them.", o.path()))
	}
	for _, p := range given {
		switch p.Key {
		case o.op.Replaces.Settings:
			return usage(fmt.Sprintf("--%s has a %q member; settings are given one by one.", flagBody, p.Key),
				fmt.Sprintf("Put each setting at the top of --%s, for example {\"tags\":\"a,b\"}.", flagBody))
		case "name":
			return usage(fmt.Sprintf("--%s has a \"name\" member, and the service does not rename %s with it.", flagBody, withArticle(o.op.Replaces.Noun)),
				fmt.Sprintf("Leave name out of --%s. To rename, create %s with the new name and delete the old one.", flagBody, withArticle(o.op.Replaces.Noun)))
		}
	}
	return nil
}

// pairText is a pair's value as text: a JSON string unquoted, any other value as written.
func pairText(v any) string {
	switch t := v.(type) {
	case json.RawMessage:
		var s string
		if json.Unmarshal(t, &s) == nil {
			return s
		}
		return string(t)
	case string:
		return t
	}
	return fmt.Sprint(v)
}

// givenPairs are the body parameters of req, from flags or --body, each as JSON, one per key
// (the last one given wins).
func givenPairs(req transport.Request) ([]transport.Pair, error) {
	pairs := req.Body
	if req.JSONBody != nil {
		fromBody, err := objectPairs(req.JSONBody)
		if err != nil {
			return nil, err
		}
		for i := range fromBody {
			fromBody[i].Secret = transport.SecretName(fromBody[i].Key)
		}
		pairs = append(fromBody, req.Body...)
	}
	return lastPerKey(pairs), nil
}

// lastPerKey keeps one pair per key, the last, in the order of first appearance.
func lastPerKey(pairs []transport.Pair) []transport.Pair {
	at := map[string]int{}
	var out []transport.Pair
	for _, p := range pairs {
		if i, ok := at[p.Key]; ok {
			out[i] = p
			continue
		}
		at[p.Key] = len(out)
		out = append(out, p)
	}
	return out
}

// currentSettings are the settings in a read's response, in order: the members of the
// Replaces.Settings object, then the response's other members that the update takes as body
// parameters (an upload preset's unsigned), one per key. A setting the update does not declare
// is kept all the same: leaving it out would clear it. A read with no settings object (missing,
// null, another type, or the member named in another case) is an API error: merging nothing
// would clear every setting.
func (o *opCmd) currentSettings(body []byte) ([]transport.Pair, error) {
	noun, key := o.op.Replaces.Noun, o.op.Replaces.Settings
	unreadable := func() error {
		e := clierr.New(clierr.API, fmt.Sprintf("The %s read has no %q object, so its current settings are unknown; nothing was sent.", noun, key))
		e.Fix = fmt.Sprintf("Run `cld api %s %s` with the same name to see what the service returns, or pass --%s to send only what is given (every other setting is cleared).",
			o.op.Group, readName(o.op), flagReplace)
		return e
	}
	top, err := objectPairs(body)
	if err != nil {
		return nil, unreadable()
	}
	inBody := map[string]bool{}
	for _, p := range o.op.Params {
		if p.In == ops.InBody {
			inBody[p.Name] = true
		}
	}
	var settings, others []transport.Pair
	found := false
	for _, p := range top {
		raw := bytes.TrimSpace(p.Value.(json.RawMessage))
		switch {
		case p.Key == key:
			if len(raw) == 0 || raw[0] != '{' {
				return nil, unreadable()
			}
			inner, err := objectPairs(raw)
			if err != nil {
				return nil, unreadable()
			}
			found = true
			settings = append(settings, inner...)
		case inBody[p.Key]:
			others = append(others, p)
		}
	}
	if !found {
		return nil, unreadable()
	}
	// One value per key. A top-level member is the object's own value (unsigned is a property
	// of the preset, not a setting), so it wins over a copy inside settings.
	topKeys := map[string]bool{}
	for _, p := range others {
		topKeys[p.Key] = true
	}
	seen := map[string]bool{}
	var out []transport.Pair
	add := func(p transport.Pair) {
		if !seen[p.Key] {
			seen[p.Key] = true
			out = append(out, p)
		}
	}
	for _, p := range settings {
		if !topKeys[p.Key] {
			add(p)
		}
	}
	for _, p := range others {
		add(p)
	}
	return out, nil
}

// readName is the command name of the read an update merges with.
func readName(op *ops.Operation) string {
	if r, ok := ops.ByID(op.Replaces.Read); ok {
		return r.Name
	}
	return op.Replaces.Read
}

// errNull is wireSetting's answer for a null or an empty list: the setting is left out (an
// empty list is how the read shows a setting with nothing in it).
var errNull = errors.New("null")

// wireSetting writes back one setting as the read returned it, in the form the update takes.
// Text, numbers and booleans are kept as they are. A list or object is written in the form
// proven for its setting (settingText); any other list or object is refused.
func wireSetting(key string, raw json.RawMessage) (json.RawMessage, error) {
	raw = bytes.TrimSpace(raw)
	if string(raw) == "null" {
		return nil, errNull
	}
	if len(raw) == 0 || (raw[0] != '[' && raw[0] != '{') {
		return raw, nil
	}
	if items, err := listItems(raw); err == nil && len(items) == 0 {
		return nil, errNull
	}
	text, err := settingText(key, raw)
	if err != nil {
		return nil, err
	}
	return marshal(text)
}

// settingText is the string form of a setting read as a list or object.
func settingText(key string, raw json.RawMessage) (string, error) {
	switch key {
	case "tags", "allowed_formats":
		return joinTexts(raw, ",")
	case "context":
		return contextPairs(raw)
	case "headers":
		return headerLines(raw)
	case "face_coordinates", "custom_coordinates":
		return coordinates(raw)
	}
	if raw[0] == '[' {
		return "", errors.New("it was read as a list, a form not proven to go back unchanged")
	}
	return "", errors.New("it was read as an object, a form not proven to go back unchanged")
}

// listItems returns the items of a JSON array, each as raw JSON, in order.
func listItems(raw json.RawMessage) ([]json.RawMessage, error) {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, errors.New("it is not a list")
	}
	return items, nil
}

// textOf is a JSON string's text; false for any other value.
func textOf(raw json.RawMessage) (string, bool) {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

// numberOf is a JSON number exactly as written ("2.0" stays "2.0"); false for any other value.
func numberOf(raw json.RawMessage) (string, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || (raw[0] != '-' && (raw[0] < '0' || raw[0] > '9')) {
		return "", false
	}
	var n json.Number
	if json.Unmarshal(raw, &n) != nil {
		return "", false
	}
	return string(raw), true
}

// joinTexts joins a list of texts with sep; an item that is not text, is empty or holds sep is
// refused, as it would read back as other items.
func joinTexts(raw json.RawMessage, sep string) (string, error) {
	items, err := listItems(raw)
	if err != nil {
		return "", err
	}
	parts := make([]string, len(items))
	for i, it := range items {
		t, ok := textOf(it)
		switch {
		case string(bytes.TrimSpace(it)) == "null":
			return "", errors.New("an item is null")
		case !ok:
			return "", errors.New("an item is not text")
		case t == "" || strings.Contains(t, sep):
			return "", fmt.Errorf("an item is empty or holds %q, so it would read back as other items", sep)
		}
		parts[i] = t
	}
	return strings.Join(parts, sep), nil
}

// contextEscape escapes a context key or value as the API reads it: a backslash, | and = each
// with a backslash. A double quote is left as it is: the service keeps a backslash before one,
// so the read value already carries it.
var contextEscape = strings.NewReplacer(`\`, `\\`, `|`, `\|`, `=`, `\=`)

// contextPairs writes context as key=value pairs joined by |, in the order read; a null value is
// left out. Only text is proven: any other value is refused.
func contextPairs(raw json.RawMessage) (string, error) {
	pairs, err := objectPairs(raw)
	if err != nil {
		return "", errors.New("it is not an object")
	}
	var parts []string
	for _, p := range pairs {
		v := bytes.TrimSpace(p.Value.(json.RawMessage))
		if string(v) == "null" {
			continue
		}
		t, ok := textOf(v)
		if !ok {
			return "", fmt.Errorf("its value for %s is not text", p.Key)
		}
		parts = append(parts, contextEscape.Replace(p.Key)+"="+contextEscape.Replace(t))
	}
	return strings.Join(parts, "|"), nil
}

// headerLines writes headers, read as an object, as "name: value" lines in the order read; a
// null value is left out. Only text is proven, and a line break would make another header: any
// other value is refused.
func headerLines(raw json.RawMessage) (string, error) {
	pairs, err := objectPairs(raw)
	if err != nil {
		return "", errors.New("it is not an object")
	}
	var lines []string
	for _, p := range pairs {
		v := bytes.TrimSpace(p.Value.(json.RawMessage))
		if string(v) == "null" {
			continue
		}
		t, ok := textOf(v)
		if !ok || strings.ContainsAny(t+p.Key, "\r\n") {
			return "", fmt.Errorf("its %s header is not one line of text", p.Key)
		}
		lines = append(lines, p.Key+": "+t)
	}
	return strings.Join(lines, "\n"), nil
}

// coordinates writes rectangles, lists of numbers, as x,y,w,h joined by |.
func coordinates(raw json.RawMessage) (string, error) {
	rows, err := listItems(raw)
	if err != nil {
		return "", err
	}
	out := make([]string, len(rows))
	for i, r := range rows {
		nums, err := listItems(r)
		if err != nil || len(nums) == 0 {
			return "", errors.New("a rectangle is not a list of numbers")
		}
		parts := make([]string, len(nums))
		for j, n := range nums {
			t, ok := numberOf(n)
			if !ok {
				return "", errors.New("a rectangle is not a list of numbers")
			}
			parts[j] = t
		}
		out[i] = strings.Join(parts, ",")
	}
	return strings.Join(out, "|"), nil
}

// objectName is the value of the path parameter that names the object (the last one in the
// path), as given.
func (o *opCmd) objectName(in input) string {
	name := ""
	for _, v := range in.values {
		if v.isSet && v.p.In == ops.InPath {
			name = v.one.text
		}
	}
	return name
}

// addNote adds the merge's tip, or its warning when nothing was kept, to res, and a tip naming
// the settings whose text was taken from the listing.
func (m merged) addNote(res *output.Result, noun string) {
	text, warn := m.note(noun)
	if warn {
		res.Warnings = append(res.Warnings, text)
	} else {
		res.Tips = append(res.Tips, text)
	}
	if len(m.listed) > 0 {
		res.Tips = append(res.Tips, m.listedNote(noun))
	}
}

// listedNote says which settings were taken as stored text from the listing, and why.
func (m merged) listedNote(noun string) string {
	verb := "was"
	if m.dryRun {
		verb = "would be"
	}
	return fmt.Sprintf("The %s text %s taken from the %s listing (list-upload-presets), not from its read, which does not include f_auto.",
		joinAnd(m.listed), verb, noun)
}

// mergingOperations are the command paths of the updates that replace their whole object.
func mergingOperations() []string {
	var out []string
	for _, op := range ops.Operations {
		if op.Replaces != nil {
			out = append(out, "cld "+Use+" "+op.Group+" "+op.Name)
		}
	}
	return out
}

// withArticle is noun with "a" or "an" before it.
func withArticle(noun string) string {
	if noun != "" && strings.ContainsRune("aeiouAEIOU", rune(noun[0])) {
		return "an " + noun
	}
	return "a " + noun
}

// lossyRead are the settings whose read does not show everything they hold: the service's read of
// a preset leaves f_auto out of a transformation and an eager transformation without a trace
// (f_auto,q_auto reads as [{"quality":"auto"}], a lone f_auto as [{}]). The
// read's form is never sent back; the stored text comes from the listing (listtext.go).
var lossyRead = map[string]bool{"transformation": true, "eager": true}

// checkReadName refuses a read whose name differs from the one given: the service's read matches
// a name whatever its case and a trailing space, but the listing is
// matched and the write sent by the exact name given. A read with no name as text is not
// compared.
func (o *opCmd) checkReadName(body []byte, given string) error {
	top, err := objectPairs(body)
	if err != nil {
		return nil
	}
	for _, p := range top {
		if p.Key != "name" {
			continue
		}
		read, ok := textOf(p.Value.(json.RawMessage))
		if !ok || read == given {
			return nil
		}
		noun := o.op.Replaces.Noun
		return usage(fmt.Sprintf("The service read the %s %q for the name %q given; a merge writes only the exact name it read, so nothing was written.", noun, read, given),
			fmt.Sprintf("Pass --name %q, the %s's exact name.", read, noun))
	}
	return nil
}
