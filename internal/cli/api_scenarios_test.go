package cli

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// Tests of `cld api` that follow tasks a user gives an agent: the full description in --help
// --all and JSON help, arrays of objects taken as JSON, updating an upload preset by merging
// with its current settings (--replace, --dry-run and a read that fails included), a stray
// value after a switch, and the help of the public-page operations.

// helpFlagDescription returns the description JSON help gives the flag name (with dashes) of the
// operation args name, and whether the flag is listed.
func helpFlagDescription(t *testing.T, flag string, args ...string) (string, bool) {
	t.Helper()
	res := runArgs(args)
	var doc helpDoc
	if err := json.Unmarshal([]byte(res.stdout), &doc); err != nil {
		t.Fatalf("%q: %v %q", args, err, res.stdout)
	}
	for _, f := range doc.Flags {
		if f.Name == flag {
			return f.Description, true
		}
	}
	return "", false
}

// The short help keeps the first sentence; --help --all and --help --json show the
// whole description, which for download_transformations is where the item shape is.
func TestAPIHelpFullDescription(t *testing.T) {
	t.Parallel()
	op := []string{"api", "collections", "update-collection-public-page"}
	const tail = "At most 200 entries."
	short := runArgs(append(op, "--help"))
	if short.code != 0 || !strings.Contains(short.stdout, "--download-transformations json") || strings.Contains(short.stdout, tail) {
		t.Errorf("short help:\n%s", short.stdout)
	}
	all := runArgs(append(op, "--help", "--all"))
	if all.code != 0 || !strings.Contains(all.stdout, tail) {
		t.Errorf("--help --all does not show the whole description:\n%s", all.stdout)
	}
	for _, args := range [][]string{append(op, "--help", "--json"), append(op, "--help", "--all", "--json")} {
		d, ok := helpFlagDescription(t, "--download-transformations", args...)
		if !ok || !strings.Contains(d, tail) || strings.Contains(d, "...") {
			t.Errorf("%q: description %q", args, d)
		}
	}
	// The second sentence shows in JSON help too; a flag that is not a parameter keeps its own.
	if d, _ := helpFlagDescription(t, "--name", append(op, "--help", "--json")...); d != "New display name for the public page. Omit to leave the current value unchanged." {
		t.Errorf("--name description %q", d)
	}
	if d, _ := helpFlagDescription(t, "--body", append(op, "--help", "--json")...); !strings.HasPrefix(d, "The whole request body") {
		t.Errorf("--body description %q", d)
	}
}

// An array of objects takes JSON, so help names its value json, not list; a value
// that is not JSON is USAGE naming the flag, with nothing sent.
func TestAPIArrayOfObjectsIsJSON(t *testing.T) {
	t.Parallel()
	all := runArgs([]string{"api", "upload-presets", "update-upload-preset", "--help", "--all"})
	if !strings.Contains(all.stdout, "--access-control json") || strings.Contains(all.stdout, "--access-control list") {
		t.Errorf("--access-control is not labelled json:\n%s", all.stdout)
	}
	got, api := apiRun(nil, noRequest(t), "api", "collections", "update-collection-public-page", "--collection-id", "c",
		"--public-page-id", "p", "--download-transformations", "a,b", "--json")
	e := wantUsage(t, "a,b", got, api)
	if !strings.Contains(e["message"].(string), "--download-transformations") {
		t.Errorf("error %v", e)
	}
}

// presetAPI answers GET upload_presets/web-uploads with the recording less its transformation
// and eager settings (status 200), or with readStatus, and PUT with "updated". Anything else
// fails the test. The two are left out because a merge takes them from list-upload-presets, which
// this fake does not answer (TestPresetMergeFullRecordingListed has the whole recording).
func presetAPI(t *testing.T, readStatus int) func(*http.Request) (*http.Response, error) {
	t.Helper()
	body := withoutTransformations(t, recording(t, "get-upload-preset.json"))
	return func(req *http.Request) (*http.Response, error) {
		switch {
		case req.URL.Path != "/v1_1/demo/upload_presets/web-uploads":
		case req.Method == http.MethodGet && readStatus != 200:
			return jsonResponse(req, readStatus, `{"error":{"message":"Can't find upload preset named web-uploads"}}`), nil
		case req.Method == http.MethodGet:
			return jsonResponse(req, 200, body), nil
		case req.Method == http.MethodPut:
			return jsonResponse(req, 200, `{"message":"updated","external_id":"4d92a1bc-25c8-4f5a-a763-1b7dc169fd5a"}`), nil
		}
		t.Errorf("unexpected request %s %s", req.Method, req.URL)
		return jsonResponse(req, 500, `{}`), nil
	}
}

// keptPreset is the recorded preset (less transformation and eager) as the PUT takes it: every
// list and object written back in the string form the API reads (tags and formats
// comma-separated, context k=v|k=v, coordinates a,b,c,d|..., headers "Name: value" lines), and
// the values the read returns as JSON text kept as that text.
var keptPreset = map[string]any{
	"unsigned": false, "overwrite": true, "use_filename": true, "unique_filename": false,
	"type": "authenticated", "moderation": "manual", "tags": "r2a,r2b",
	"headers": "x-robots-tag: noindex", "notification_url": "https://example.com/hook",
	"allowed_formats": "jpg,png", "face_coordinates": "10,20,150,130|1,2,3,4",
	"custom_coordinates": "5,6,7,8", "context": "alt=Hello|caption=A b",
	"responsive_breakpoints": `[{"create_derived": true, "max_width": 1000, "max_images": 3}]`,
	"access_control":         `[{"access_type": "anonymous", "start": "2024-03-15T09:00:00Z"}]`,
	"asset_folder":           "r2test",
}

// putBody returns the JSON body of the run's PUT, or fails.
func putBody(t *testing.T, api *fakeAPI) map[string]any {
	t.Helper()
	for _, r := range api.requests() {
		if r.Method != http.MethodPut {
			continue
		}
		data, _ := io.ReadAll(r.Body)
		var m map[string]any
		if err := json.Unmarshal(data, &m); err != nil {
			t.Fatalf("PUT body %q: %v", data, err)
		}
		return m
	}
	t.Fatal("no PUT was sent")
	return nil
}

// methods lists the methods of the run's requests, in order.
func methods(api *fakeAPI) string {
	var out []string
	for _, r := range api.requests() {
		out = append(out, r.Method)
	}
	return strings.Join(out, " ")
}

// Updating an upload preset with one setting reads the preset and sends every
// current setting with the given one over it, since the service replaces the whole preset.
// Stdout is still the PUT's response, unchanged; the outcome says what was kept.
func TestPresetUpdateMerges(t *testing.T) {
	t.Parallel()
	base := []string{"api", "upload-presets", "update-upload-preset", "--name", "web-uploads"}
	got, api := apiRun(nil, presetAPI(t, 200), append(base, "--metadata", "release_status=draft", "--json")...)
	if got.code != 0 || got.stdout != `{"message":"updated","external_id":"4d92a1bc-25c8-4f5a-a763-1b7dc169fd5a"}`+"\n" {
		t.Fatalf("exit %d stdout %q stderr %q", got.code, got.stdout, got.stderr)
	}
	if m := methods(api); m != "GET PUT" {
		t.Errorf("requests %q, want GET then PUT", m)
	}
	want := maps.Clone(keptPreset)
	want["metadata"] = "release_status=draft"
	if body := putBody(t, api); !reflect.DeepEqual(body, want) {
		t.Errorf("PUT body\n got %v\nwant %v", body, want)
	}
	if s := summaryOfRun(t, got.stderr); s["ok"] != true {
		t.Errorf("summary %v", s)
	}
	// The outcome (text mode; a --json summary carries it only with "completed").
	if text, _ := apiRun(nil, presetAPI(t, 200), append(slices.Clone(base), "--metadata", "release_status=draft")...); text.stderr != "Updated upload preset web-uploads: 1 setting changed, 16 kept.\n"+"Tip: The upload preset was read first and its 16 current settings were sent back with the given ones; --replace sends only what is given.\n" {
		t.Errorf("outcome %q", text.stderr)
	}

	// A given value wins over the current one; --body is merged the same way.
	for _, args := range [][]string{{"--tags", "a,b", "--context", "alt=New"}, {"--body", `{"tags":"a,b","context":"alt=New"}`}} {
		got, api = apiRun(nil, presetAPI(t, 200), append(slices.Clone(base), args...)...)
		want = maps.Clone(keptPreset)
		want["tags"], want["context"] = "a,b", "alt=New"
		if body := putBody(t, api); got.code != 0 || !reflect.DeepEqual(body, want) {
			t.Errorf("%q: exit %d, PUT body %v", args, got.code, body)
		}
		if got.stderr != "Updated upload preset web-uploads: 2 settings changed, 14 kept.\n"+"Tip: The upload preset was read first and its 14 current settings were sent back with the given ones; --replace sends only what is given.\n" {
			t.Errorf("%q: outcome %q", args, got.stderr)
		}
	}
}

// --replace sends only what is given (the service then clears every other setting); its help
// says so. The operation's help says the service replaces the whole preset.
func TestPresetUpdateReplace(t *testing.T) {
	t.Parallel()
	got, api := apiRun(nil, presetAPI(t, 200), "api", "upload-presets", "update-upload-preset", "--name", "web-uploads",
		"--metadata", "release_status=draft", "--replace", "--json")
	if got.code != 0 || methods(api) != "PUT" {
		t.Fatalf("exit %d requests %q stderr %q", got.code, methods(api), got.stderr)
	}
	if body := putBody(t, api); !reflect.DeepEqual(body, map[string]any{"metadata": "release_status=draft"}) {
		t.Errorf("PUT body %v", body)
	}
	help := runArgs([]string{"api", "upload-presets", "update-upload-preset", "--help"})
	for _, w := range []string{"--replace", "clears every other setting", "replaces the whole preset"} {
		if !strings.Contains(help.stdout, w) {
			t.Errorf("help lacks %q:\n%s", w, help.stdout)
		}
	}
	// Only an operation that replaces its whole object has --replace.
	if h := runArgs([]string{"api", "upload-mappings", "update-upload-mapping", "--help", "--all"}); strings.Contains(h.stdout, "--replace") {
		t.Errorf("update-upload-mapping offers --replace:\n%s", h.stdout)
	}
	// --replace on any other operation is USAGE, never a parameter sent to the service.
	other, api := apiRun(nil, noRequest(t), "api", "upload-mappings", "update-upload-mapping", "--folder", "f",
		"--template", "https://example.com/", "--replace", "--json")
	if e := wantUsage(t, "--replace elsewhere", other, api); !strings.Contains(e["fix"].(string), "update-upload-preset") {
		t.Errorf("error %v", e)
	}
}

// --dry-run reads the preset to show the merged request it would send, and sends no write.
func TestPresetUpdateDryRun(t *testing.T) {
	t.Parallel()
	got, api := apiRun(nil, presetAPI(t, 200), "api", "upload-presets", "update-upload-preset", "--name", "web-uploads",
		"--metadata", "release_status=draft", "--dry-run", "--json")
	if got.code != 0 || methods(api) != "GET" {
		t.Fatalf("exit %d requests %q stderr %q", got.code, methods(api), got.stderr)
	}
	var desc struct {
		Method string         `json:"method"`
		Body   map[string]any `json:"body"`
	}
	if err := json.Unmarshal([]byte(got.stdout), &desc); err != nil {
		t.Fatalf("stdout %q: %v", got.stdout, err)
	}
	want := maps.Clone(keptPreset)
	want["metadata"] = "release_status=draft"
	if desc.Method != "PUT" || !reflect.DeepEqual(desc.Body, want) {
		t.Errorf("dry run request %+v", desc)
	}
	if s := summaryOfRun(t, got.stderr); s["dry_run"] != true {
		t.Errorf("summary %v", s)
	}
	text, _ := apiRun(nil, presetAPI(t, 200), "api", "upload-presets", "update-upload-preset", "--name", "web-uploads",
		"--metadata", "release_status=draft", "--dry-run")
	if text.stderr != "Dry run: Nothing sent. Would update upload preset web-uploads: 1 setting changed, 16 kept (read to merge them).\n"+"Tip: The upload preset was read first and its 16 current settings would be sent back with the given ones; --replace sends only what is given.\n" {
		t.Errorf("outcome %q", text.stderr)
	}
	// With --replace a dry run reads nothing.
	got, api = apiRun(nil, noRequest(t), "api", "upload-presets", "update-upload-preset", "--name", "web-uploads",
		"--tags", "x", "--replace", "--dry-run")
	if got.code != 0 || len(api.requests()) != 0 || !strings.Contains(got.stdout, `"body":{"tags":"x"}`) {
		t.Errorf("--replace --dry-run: exit %d stdout %q", got.code, got.stdout)
	}
}

// A failed read fails the run with the read's error, and nothing is written.
func TestPresetUpdateReadFails(t *testing.T) {
	t.Parallel()
	got, api := apiRun(nil, presetAPI(t, 404), "api", "upload-presets", "update-upload-preset", "--name", "web-uploads",
		"--tags", "x", "--json")
	if got.code != 4 || got.stdout != "" || methods(api) != "GET" {
		t.Fatalf("exit %d requests %q stdout %q", got.code, methods(api), got.stdout)
	}
	if e := errorOf(t, got.stderr); e["code"] != "NOT_FOUND" || !strings.Contains(e["message"].(string), "Can't find upload preset") {
		t.Errorf("error %v", e)
	}
}

// `--named true` makes true a stray argument, since --named is a switch. The error
// names the flag and the word, and the fix says how to write the switch; for any other stray
// argument the error is as before. It applies to global switches too, and wins over the fix
// that names an operation's required flags.
func TestStrayBooleanValue(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		args     []string
		msg, fix string
	}{
		{[]string{"api", "transformations", "list-transformations", "--named", "true"},
			`--named is a switch and takes no value, so "true" was read as an argument.`, "Write --named on its own for true, or --named=false."},
		{[]string{"api", "transformations", "list-transformations", "--named", "FALSE"},
			`--named is a switch and takes no value, so "FALSE" was read as an argument.`, "Write --named on its own for true, or --named=false."},
		{[]string{"api", "upload-presets", "get-upload-preset", "--name", "p", "--json", "true"},
			`--json is a switch and takes no value, so "true" was read as an argument.`, "Write --json on its own for true, or --json=false."},
		{[]string{"errors", "--json", "true"},
			`--json is a switch and takes no value, so "true" was read as an argument.`, "Write --json on its own for true, or --json=false."},
	} {
		got, api := apiRun(nil, noRequest(t), append(c.args, "--json")...)
		e := wantUsage(t, strings.Join(c.args, " "), got, api)
		if e["message"] != c.msg || e["fix"] != c.fix {
			t.Errorf("%q: error %v", c.args, e)
		}
	}
	// Any other stray word keeps the generic error.
	got, api := apiRun(nil, noRequest(t), "api", "transformations", "list-transformations", "--named", "yes", "--json")
	if e := wantUsage(t, "yes", got, api); !strings.Contains(e["message"].(string), "takes no arguments") {
		t.Errorf("error %v", e)
	}
	// So does true after a flag that takes a value, or with no flag before it.
	got, api = apiRun(nil, noRequest(t), "errors", "true", "--json")
	if e := wantUsage(t, "bare true", got, api); !strings.Contains(e["message"].(string), "takes no arguments") {
		t.Errorf("error %v", e)
	}
}

// The public-page help says that hiding the download option does not
// protect originals, and that a new page is open to anyone with its link until protection is
// set (create takes no protection), in text and JSON help.
func TestPublicPageHelp(t *testing.T) {
	t.Parallel()
	create := runArgs([]string{"api", "collections", "create-collection-public-page", "--help"})
	for _, want := range []string{"Note: The new page is open to anyone with its link", "--protection-mode email_otp",
		"off only hides that item"} {
		if !strings.Contains(create.stdout, want) {
			t.Errorf("create help lacks %q:\n%s", want, create.stdout)
		}
	}
	for _, op := range []string{"create-collection-public-page", "update-collection-public-page"} {
		d, ok := helpFlagDescription(t, "--show-download-original-option", "api", "collections", op, "--help", "--json")
		if !ok || !strings.Contains(d, "The originals stay reachable at their delivery URLs") || strings.Contains(d, "Whether viewers can download") {
			t.Errorf("%s: --show-download-original-option %q", op, d)
		}
	}
}

// withoutTransformations is a preset read with its transformation and eager settings left out.
func withoutTransformations(t *testing.T, read string) string {
	t.Helper()
	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(read), &doc); err != nil {
		t.Fatal(err)
	}
	var settings map[string]json.RawMessage
	if err := json.Unmarshal(doc["settings"], &settings); err != nil {
		t.Fatal(err)
	}
	delete(settings, "transformation")
	delete(settings, "eager")
	doc["settings"], _ = json.Marshal(settings)
	out, _ := json.Marshal(doc)
	return string(out)
}
