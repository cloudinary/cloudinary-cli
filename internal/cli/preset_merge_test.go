package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

// The upload preset merge: read forms, masking, the summary and refusals. The read forms are
// the service's own, recorded (testdata/recordings/api/upload-preset-forms.json): each entry
// has the read and the PUT body that sent it back unchanged (read again after the PUT, it was
// equal).

// presetForms returns the recorded read forms and their proven PUT bodies.
func presetForms(t *testing.T) map[string]struct {
	Read json.RawMessage `json:"read"`
	Put  map[string]any  `json:"put"`
} {
	t.Helper()
	var forms map[string]struct {
		Read json.RawMessage `json:"read"`
		Put  map[string]any  `json:"put"`
	} // entries with "sent" (fauto_*, fwebp_*) document a stored value and its read
	if err := json.Unmarshal([]byte(recording(t, "upload-preset-forms.json")), &forms); err != nil {
		t.Fatal(err)
	}
	return forms
}

// readAnswers answers the preset read with read (status 200) and the update with put's status
// and body; it records every PUT body.
func readAnswers(read string, putStatus int, putBody string) func(*http.Request) (*http.Response, error) {
	return func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodGet {
			return jsonResponse(req, 200, read), nil
		}
		return jsonResponse(req, putStatus, putBody), nil
	}
}

// rawPutBody returns the bytes of the run's PUT, or "".
func rawPutBody(api *fakeAPI) string {
	for _, r := range api.requests() {
		if r.Method == http.MethodPut {
			data, _ := io.ReadAll(r.Body)
			return string(data)
		}
	}
	return ""
}

var presetUpdate = []string{"api", "upload-presets", "update-upload-preset", "--name", "web-uploads"}

func presetArgs(extra ...string) []string {
	return append(append([]string(nil), presetUpdate...), extra...)
}

// Every recorded read goes back as the body the service read back unchanged. A transformation
// or eager setting is never sent in its read form: a read does not include f_auto in those
// (f_auto,q_auto reads as q_auto), so their text comes from the listing, here
// answered with the stored text (the PUT's, or "sent" for the f_auto entries).
func TestPresetMergeRecordedForms(t *testing.T) {
	t.Parallel()
	var sent map[string]struct {
		Sent string `json:"sent"`
	}
	if err := json.Unmarshal([]byte(recording(t, "upload-preset-forms.json")), &sent); err != nil {
		t.Fatal(err)
	}
	for name, f := range presetForms(t) {
		var read struct {
			Settings map[string]json.RawMessage `json:"settings"`
		}
		if err := json.Unmarshal(f.Read, &read); err != nil {
			t.Fatal(err)
		}
		want := f.Put
		listed := map[string]string{}
		for _, k := range []string{"transformation", "eager"} {
			if _, ok := read.Settings[k]; !ok {
				continue
			}
			text, _ := f.Put[k].(string)
			if f.Put == nil {
				text = sent[name].Sent
			}
			listed[k] = text
		}
		if f.Put == nil {
			want = map[string]any{"unsigned": false, "moderation": "manual"}
			for k, v := range listed {
				want[k] = v
			}
		}
		entry, _ := json.Marshal(map[string]any{"name": "web-uploads", "settings": listed})
		got, api := apiRun(nil, listAnswers(string(f.Read), 200, onePage(string(entry))), presetArgs("--moderation", "manual", "--json")...)
		calls := "GET PUT"
		if len(listed) > 0 {
			calls = "GET GET PUT"
		}
		if got.code != 0 || methods(api) != calls {
			t.Errorf("%s: exit %d requests %q stderr %q", name, got.code, methods(api), got.stderr)
			continue
		}
		if body := putBody(t, api); !reflect.DeepEqual(body, want) {
			t.Errorf("%s: PUT body\n got %v\nwant %v", name, body, want)
		}
	}
}

// The whole recorded preset keeps its transformation and eager as the listing's text, and the
// rest as before; a given one is sent as given and only the other is taken from the listing.
func TestPresetMergeFullRecordingListed(t *testing.T) {
	t.Parallel()
	full := recording(t, "get-upload-preset.json")
	entry := onePage(`{"name":"web-uploads","settings":{"transformation":"c_limit,f_auto,w_1000","eager":"c_fill,h_100,w_100|c_scale,w_200/e_grayscale"}}`)
	for _, c := range []struct {
		given     []string
		tx, eager string
	}{
		{[]string{"--metadata", "release_status=draft"}, "c_limit,f_auto,w_1000", "c_fill,h_100,w_100|c_scale,w_200/e_grayscale"},
		{[]string{"--transformation", "c_limit,w_500"}, "c_limit,w_500", "c_fill,h_100,w_100|c_scale,w_200/e_grayscale"},
		{[]string{"--eager", "w_10"}, "c_limit,f_auto,w_1000", "w_10"},
	} {
		got, api := apiRun(nil, listAnswers(full, 200, entry), presetArgs(c.given...)...)
		if got.code != 0 || methods(api) != "GET GET PUT" {
			t.Errorf("%q: exit %d requests %q stderr %q", c.given, got.code, methods(api), got.stderr)
			continue
		}
		body := putBody(t, api)
		if body["transformation"] != c.tx || body["eager"] != c.eager || body["tags"] != "r2a,r2b" {
			t.Errorf("%q: PUT %v", c.given, body)
		}
	}
}

// I1 and the nits: a setting in a form not proven to go back unchanged is refused before any
// write, naming the setting and the two ways out; passing the setting yourself goes ahead.
// (Transformation and eager never go back in their read form: TestPresetMergeListRefusals.)
func TestPresetMergeRefusesUnproven(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, settings, setting string }{
		{"metadata as an object", `{"metadata":{"sku":"x"}}`, "metadata"},
		{"unknown list setting", `{"brand_new_list":["a","b"]}`, "brand_new_list"},
		{"unknown object setting", `{"brand_new_object":{"a":1}}`, "brand_new_object"},
		{"context with an object value", `{"context":{"a":{"b":1}}}`, "context"},
	} {
		read := `{"name":"web-uploads","unsigned":false,"settings":` + c.settings + `}`
		got, api := apiRun(nil, readAnswers(read, 200, `{}`), presetArgs("--tags", "x", "--json")...)
		if got.code != 2 || methods(api) != "GET" || got.stdout != "" {
			t.Errorf("%s: exit %d requests %q stderr %q", c.name, got.code, methods(api), got.stderr)
			continue
		}
		e := errorOf(t, got.stderr)
		flag := "--" + strings.ReplaceAll(c.setting, "_", "-")
		if !strings.Contains(e["message"].(string), c.setting) || !strings.Contains(e["fix"].(string), flag) ||
			!strings.Contains(e["fix"].(string), "--replace") || !strings.Contains(e["fix"].(string), "Nothing was sent") {
			t.Errorf("%s: error %v", c.name, e)
		}
		// Given, the setting is not written back: the run goes ahead.
		if c.setting == "brand_new_list" || c.setting == "brand_new_object" {
			continue
		}
		got, _ = apiRun(nil, readAnswers(read, 200, `{}`), presetArgs("--tags", "x", "--"+strings.ReplaceAll(c.setting, "_", "-"), "y")...)
		if got.code != 0 {
			t.Errorf("%s given: exit %d stderr %q", c.name, got.code, got.stderr)
		}
	}
	// An unknown setting read as text, a number or a boolean is kept as read; a null header value
	// is left out, never written as "null".
	read := `{"settings":{"brand_new_flag":true,"brand_new_text":"t","brand_new_number":1.50,"headers":{"a":"b","c":null}}}`
	got, api := apiRun(nil, readAnswers(read, 200, `{}`), presetArgs("--tags", "x")...)
	if raw := rawPutBody(api); got.code != 0 || raw != `{"brand_new_flag":true,"brand_new_text":"t","brand_new_number":1.50,"headers":"a: b","tags":"x"}` {
		t.Errorf("unknown scalars: exit %d PUT %s stderr %q", got.code, raw, got.stderr)
	}
}

// I3: a read with no settings object is an API error and nothing is written: merging nothing
// would clear the preset.
func TestPresetMergeNeedsSettings(t *testing.T) {
	t.Parallel()
	for _, read := range []string{`{}`, `{"settings":null}`, `{"name":"web-uploads","Settings":{"tags":["a"]}}`,
		`{"settings":"tags=a"}`, `{"settings":["a"]}`, `{"error":{"message":"oops"}}`, `[]`, `"x"`} {
		got, api := apiRun(nil, readAnswers(read, 200, `{}`), presetArgs("--tags", "x", "--json")...)
		if got.code != 6 || methods(api) != "GET" {
			t.Errorf("%s: exit %d requests %q stderr %q", read, got.code, methods(api), got.stderr)
			continue
		}
		if e := errorOf(t, got.stderr); e["code"] != "API" || !strings.Contains(e["message"].(string), "nothing was sent") ||
			!strings.Contains(e["fix"].(string), "get-upload-preset") {
			t.Errorf("%s: error %v", read, e)
		}
	}
	// An empty settings object is a preset with no settings: the merge goes ahead and warns that
	// nothing was kept.
	got, api := apiRun(nil, readAnswers(`{"settings":{}}`, 200, `{"message":"updated"}`), presetArgs("--tags", "x", "--json")...)
	if got.code != 0 || methods(api) != "GET PUT" {
		t.Fatalf("empty settings: exit %d requests %q", got.code, methods(api))
	}
	s := summaryOfRun(t, got.stderr)
	if w, _ := s["warnings"].([]any); len(w) != 1 || !strings.Contains(w[0].(string), "no current settings to keep") || s["tips"] != nil {
		t.Errorf("summary %v", s)
	}
}

// A secret-named setting, given in --body or read from the preset, is masked when the
// service rejects the merged update and echoes it; the fix says the request carried the current
// settings and points to --dry-run.
func TestPresetMergeMasksSecrets(t *testing.T) {
	t.Parallel()
	const given, kept = "givenSECRETvalue12345", "readSECRETvalue678901"
	read := `{"settings":{"tags":["a"],"auth_token":"` + kept + `"}}`
	reject := `{"error":{"message":"Invalid settings: my_token=` + given + ` auth_token=` + kept + `"}}`
	for _, mode := range [][]string{{"--json"}, nil} {
		got, api := apiRun(nil, readAnswers(read, 400, reject), presetArgs(append([]string{"--body", `{"my_token":"` + given + `"}`}, mode...)...)...)
		if got.code != 6 || methods(api) != "GET PUT" {
			t.Fatalf("%q: exit %d requests %q stderr %q", mode, got.code, methods(api), got.stderr)
		}
		if out := got.stdout + got.stderr; strings.Contains(out, given) || strings.Contains(out, kept) {
			t.Errorf("%q: a secret reached a stream: %q", mode, out)
		}
		if !strings.Contains(got.stderr, "--dry-run to see them") || !strings.Contains(got.stderr, "current settings") {
			t.Errorf("%q: fix %q", mode, got.stderr)
		}
	}
}

// With --json the summary says the preset was read and how many settings went back.
func TestPresetMergeJSONTip(t *testing.T) {
	t.Parallel()
	got, _ := apiRun(nil, presetAPI(t, 200), presetArgs("--tags", "x", "--json")...)
	s := summaryOfRun(t, got.stderr)
	tips, _ := s["tips"].([]any)
	if got.code != 0 || len(tips) != 1 || tips[0] != "The upload preset was read first and its 15 current settings were sent back with the given ones; --replace sends only what is given." {
		t.Errorf("exit %d summary %v", got.code, s)
	}
}

// A member read both at the top and in settings, or read and given, is sent once, the
// given value winning; a key given twice (--body and a flag) is sent once, the flag winning.
func TestPresetMergeOneValuePerKey(t *testing.T) {
	t.Parallel()
	read := `{"unsigned":true,"settings":{"unsigned":false,"tags":["a"]}}`
	got, api := apiRun(nil, readAnswers(read, 200, `{}`), presetArgs("--unsigned=false")...)
	if raw := rawPutBody(api); got.code != 0 || raw != `{"tags":"a","unsigned":false}` {
		t.Errorf("given: exit %d PUT %s stderr %q", got.code, raw, got.stderr)
	}
	// Read twice, the top-level value is the preset's own (unsigned is not a setting there).
	_, api = apiRun(nil, readAnswers(read, 200, `{}`), presetArgs("--moderation", "manual")...)
	if raw := rawPutBody(api); strings.Count(raw, `"unsigned"`) != 1 || !strings.Contains(raw, `"unsigned":true`) {
		t.Errorf("read twice: PUT %s", raw)
	}
}

// Nothing to change, a settings member or a name in --body is USAGE before any request.
func TestPresetMergeUsage(t *testing.T) {
	t.Parallel()
	for _, extra := range [][]string{nil, {"--dry-run"}, {"--body", `{"settings":{"tags":"a"}}`}, {"--body", `{"name":"other","tags":"a"}`}} {
		got, api := apiRun(nil, noRequest(t), presetArgs(append(extra, "--json")...)...)
		e := wantUsage(t, strings.Join(extra, " "), got, api)
		switch {
		case extra == nil && !strings.Contains(e["message"].(string), "no setting to change"):
			t.Errorf("nothing given: %v", e)
		case len(extra) == 2 && !strings.Contains(e["message"].(string), "--body"):
			t.Errorf("%q: %v", extra, e)
		}
	}
}

// Metadata is read as its own text and goes back as that text; a given --metadata replaces the
// whole value (keys it leaves out are dropped, as the help says).
func TestPresetMergeMetadata(t *testing.T) {
	t.Parallel()
	read := `{"settings":{"metadata":"sku=hello|colors=[\"a\",\"b\"]","tags":["a"]}}`
	_, api := apiRun(nil, readAnswers(read, 200, `{}`), presetArgs("--moderation", "manual")...)
	if raw := rawPutBody(api); raw != `{"metadata":"sku=hello|colors=[\"a\",\"b\"]","tags":"a","moderation":"manual"}` {
		t.Errorf("kept metadata: PUT %s", raw)
	}
	_, api = apiRun(nil, readAnswers(read, 200, `{}`), presetArgs("--metadata", "release_status=draft")...)
	if raw := rawPutBody(api); raw != `{"tags":"a","metadata":"release_status=draft"}` {
		t.Errorf("given metadata: PUT %s", raw)
	}
	help := runArgs(presetArgs("--help"))
	for _, w := range []string{"To clear one setting, pass it empty", "--metadata and --context replace the whole value",
		"overwritten", "reads the upload preset first, also with --dry-run"} {
		if !strings.Contains(help.stdout, w) {
			t.Errorf("help lacks %q:\n%s", w, help.stdout)
		}
	}
}

// JSON help carries the note in the summary, and an array of objects is a JSON string.
func TestPresetJSONHelp(t *testing.T) {
	t.Parallel()
	res := runArgs(presetArgs("--help", "--all", "--json"))
	var doc helpDoc
	if err := json.Unmarshal([]byte(res.stdout), &doc); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(doc.Summary, "replaces the whole preset") {
		t.Errorf("summary %q", doc.Summary)
	}
	for _, f := range doc.Flags {
		if f.Name == "--access-control" && (f.Type != "string" || !strings.Contains(f.Description, "Takes JSON")) {
			t.Errorf("--access-control in JSON help: %+v", f)
		}
	}
}

// A switch named by its short form is named as typed: `cld learn -q` (-q is --ids).
func TestStrayBooleanShortFlag(t *testing.T) {
	t.Parallel()
	got, api := apiRun(nil, noRequest(t), "learn", "-q", "true", "--json")
	e := wantUsage(t, "-q true", got, api)
	if e["message"] != `-q is a switch and takes no value, so "true" was read as an argument.` ||
		e["fix"] != "Write -q on its own for true, or --ids=false." {
		t.Errorf("error %v", e)
	}
}

// Settings other than transformations whose read form would not come back unchanged are refused:
// a tag or format with a comma, empty or null; a header that is not one line of text; context or
// headers that are not text.
func TestPresetMergeRefusesUnsafeLists(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, settings, reason string }{
		{"comma in a tag", `{"tags":["a,b","c"]}`, "holds"},
		{"empty tag", `{"tags":["","c"]}`, "empty"},
		{"null tag", `{"tags":[null,"c"]}`, "null"},
		{"null format", `{"allowed_formats":["jpg",null]}`, "null"},
		{"newline in a header", `{"headers":{"x-a":"b\nx-c: d"}}`, "one line"},
		{"number in context", `{"context":{"n":5}}`, "not text"},
		{"number in a header", `{"headers":{"x-n":5}}`, "one line"},
	} {
		got, api := apiRun(nil, readAnswers(`{"settings":`+c.settings+`}`, 200, `{}`), presetArgs("--moderation", "manual", "--json")...)
		if got.code != 2 || methods(api) != "GET" || !strings.Contains(errorOf(t, got.stderr)["message"].(string), c.reason) {
			t.Errorf("%s: exit %d requests %q stderr %q", c.name, got.code, methods(api), got.stderr)
		}
	}
}

// --replace with nothing given would clear the whole preset: USAGE, nothing sent.
func TestPresetReplaceNeedsASetting(t *testing.T) {
	t.Parallel()
	for _, extra := range [][]string{{"--replace"}, {"--replace", "--body", "{}"}} {
		got, api := apiRun(nil, noRequest(t), presetArgs(append(extra, "--json")...)...)
		if e := wantUsage(t, strings.Join(extra, " "), got, api); !strings.Contains(e["message"].(string), "clear") {
			t.Errorf("%q: %v", extra, e)
		}
	}
}

// Empty lists are left out and not counted as kept; the note says what happened truthfully: a
// dry run "would be sent", and a preset whose every setting was given is not "no settings".
func TestPresetMergeNotes(t *testing.T) {
	t.Parallel()
	read := `{"settings":{"tags":[],"eager":[],"moderation":"manual"}}` // empty lists: nothing to keep
	got, api := apiRun(nil, readAnswers(read, 200, `{}`), presetArgs("--moderation", "webpurify", "--json")...)
	if raw := rawPutBody(api); raw != `{"moderation":"webpurify"}` {
		t.Errorf("PUT %s", raw)
	}
	s := summaryOfRun(t, got.stderr)
	if tips, _ := s["tips"].([]any); s["warnings"] != nil || len(tips) != 1 || strings.Contains(tips[0].(string), "no current settings") ||
		!strings.Contains(tips[0].(string), "every current setting was given") {
		t.Errorf("all overridden: summary %v", s)
	}
	got, _ = apiRun(nil, readAnswers(`{"settings":{"tags":["a"]}}`, 200, `{}`), presetArgs("--moderation", "manual", "--dry-run", "--json")...)
	if s := summaryOfRun(t, got.stderr); !strings.Contains(fmtAny(s["tips"]), "would be sent back") || strings.Contains(fmtAny(s["tips"]), "were sent") {
		t.Errorf("dry run: summary %v", s)
	}
	got, _ = apiRun(nil, readAnswers(`{"settings":{"tags":["a"]}}`, 200, `{}`), presetArgs("--body", `{"name":"x","tags":"b"}`, "--json")...)
	if e := errorOf(t, got.stderr); strings.Contains(e["fix"].(string), "a upload") || !strings.Contains(e["fix"].(string), "an upload preset") {
		t.Errorf("article: %v", e)
	}
}

func fmtAny(v any) string { b, _ := json.Marshal(v); return string(b) }

// One kept setting is "was sent back", not "were".
func TestPresetMergeNoteSingular(t *testing.T) {
	t.Parallel()
	got, _ := apiRun(nil, readAnswers(`{"settings":{"tags":["a"]}}`, 200, `{}`), presetArgs("--moderation", "manual", "--json")...)
	if tips := fmtAny(summaryOfRun(t, got.stderr)["tips"]); !strings.Contains(tips, "its 1 current setting was sent back") {
		t.Errorf("tips %s", tips)
	}
}
