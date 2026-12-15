package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/apicmd"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/sign"
)

// Tests of `cld api` through the runner: the acceptance scenarios with
// recorded responses (testdata/recordings/api) and the fake sender, so nothing reaches the
// network.

// recording returns the recorded response body name.
func recording(t *testing.T, name string) string {
	t.Helper()
	return readGolden(t, "recordings/api/"+name)
}

// apiFixedNow is the clock of these runs, so signed requests have a known timestamp.
var apiFixedNow = time.Unix(1700000000, 0)

// apiCtx is offlineTest(env) answering with respond (nil keeps fakeCloudinary) and a fixed clock.
func apiCtx(env map[string]string, respond func(*http.Request) (*http.Response, error)) (*runctx.Context, *fakeAPI) {
	rc, api := offlineTest(env)
	if respond != nil {
		api.respond = respond
	}
	rc.Now = func() time.Time { return apiFixedNow }
	return rc, api
}

// apiRun runs args with apiCtx.
func apiRun(env map[string]string, respond func(*http.Request) (*http.Response, error), args ...string) (result, *fakeAPI) {
	rc, api := apiCtx(env, respond)
	return runWith(context.Background(), rc, args), api
}

// noRequest is a respond function that fails the test if anything is sent.
func noRequest(t *testing.T) func(*http.Request) (*http.Response, error) {
	return func(req *http.Request) (*http.Response, error) {
		t.Errorf("a request was sent: %s %s", req.Method, req.URL)
		return jsonResponse(req, 500, `{}`), nil
	}
}

// listPages answers list-images with the first recorded page, and with the second when the
// query carries next_cursor.
func listPages(t *testing.T) func(*http.Request) (*http.Response, error) {
	first, second := recording(t, "list-images-1.json"), recording(t, "list-images-2.json")
	return func(req *http.Request) (*http.Response, error) {
		if req.URL.Query().Get("next_cursor") == "8c5f2b1e7d4a0f3c" {
			return jsonResponse(req, 200, second), nil
		}
		return jsonResponse(req, 200, first), nil
	}
}

// summaryOfRun parses the last stderr line of a --json run.
func summaryOfRun(t *testing.T, stderr string) map[string]any {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(stderr, "\n"), "\n")
	var m map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &m); err != nil {
		t.Fatalf("last stderr line is not JSON: %q", stderr)
	}
	return m
}

// errorOf returns the error object of a failed --json run's summary.
func errorOf(t *testing.T, stderr string) map[string]any {
	t.Helper()
	m := summaryOfRun(t, stderr)
	e, _ := m["error"].(map[string]any)
	if m["ok"] != false || e == nil {
		t.Fatalf("summary is not a failure: %q", stderr)
	}
	return e
}

// wantUsage checks a run failed with USAGE before sending anything, with stdout empty, and
// returns its error object.
func wantUsage(t *testing.T, where string, got result, api *fakeAPI) map[string]any {
	t.Helper()
	if got.code != 2 || got.stdout != "" {
		t.Fatalf("%s: exit %d, stdout %q, stderr %q; want USAGE", where, got.code, got.stdout, got.stderr)
	}
	if api != nil && len(api.requests()) != 0 {
		t.Errorf("%s: %d requests sent before USAGE", where, len(api.requests()))
	}
	e := errorOf(t, got.stderr)
	if e["code"] != "USAGE" || e["fix"] == "" {
		t.Errorf("%s: error %v", where, e)
	}
	return e
}

func TestAPIHelpGolden(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		golden string
		args   [][]string
	}{
		{"help/api.golden", [][]string{{"api"}, {"api", "--help"}, {"--help", "api"}}},
		{"help/api-assets.golden", [][]string{{"api", "assets"}, {"api", "assets", "-h"}}},
		{"help/api-assets-list-images.golden", [][]string{{"api", "assets", "list-images", "--help"}, {"--help", "api", "assets", "list-images"}}},
	} {
		want := readGolden(t, c.golden)
		for _, args := range c.args {
			check(t, strings.Join(args, " "), runArgs(args), result{stdout: want})
		}
	}
	// Budgets: `cld api` within 45 lines, a group within its operations + 8.
	if n := strings.Count(runArgs([]string{"api"}).stdout, "\n"); n > apicmd.APIHelpBudget {
		t.Errorf("cld api help is %d lines", n)
	}
	if n := strings.Count(runArgs([]string{"api", "assets"}).stdout, "\n"); n > 29+apicmd.GroupHelpExtra {
		t.Errorf("cld api assets help is %d lines", n)
	}
}

func TestAPIHelpSearchAndAll(t *testing.T) {
	t.Parallel()
	got := runArgs([]string{"api", "upload", "upload", "--help", "eager"})
	if got.code != 0 || !strings.Contains(got.stdout, `Parameters matching "eager":`) || !strings.Contains(got.stdout, "\n  --eager ") ||
		strings.Contains(got.stdout, "\n  --file ") {
		t.Errorf("--help eager: exit %d\n%s", got.code, got.stdout)
	}
	all := runArgs([]string{"api", "upload", "upload", "--help", "--all"})
	short := runArgs([]string{"api", "upload", "upload", "--help"})
	if strings.Count(all.stdout, "\n  --") <= strings.Count(short.stdout, "\n  --") || strings.Contains(all.stdout, "more: add --all") ||
		!strings.Contains(short.stdout, "more: add --all, or a word to search") {
		t.Errorf("--all does not show more:\n%s", all.stdout)
	}
	// JSON help lists the same flags as text help, and every one with --all.
	flagsOf := func(args ...string) int {
		var doc helpDoc
		res := runArgs(args)
		if err := json.Unmarshal([]byte(res.stdout), &doc); err != nil {
			t.Fatalf("%q: %v %q", args, err, res.stdout)
		}
		return len(doc.Flags)
	}
	n, nAll := flagsOf("api", "upload", "upload", "--help", "--json"), flagsOf("api", "upload", "upload", "--help", "--all", "--json")
	if n != strings.Count(short.stdout, "\n  --") || nAll != strings.Count(all.stdout, "\n  --") {
		t.Errorf("JSON help has %d and %d flags; text help %d and %d", n, nAll,
			strings.Count(short.stdout, "\n  --"), strings.Count(all.stdout, "\n  --"))
	}
	// --all without --help is USAGE.
	res, api := apiRun(nil, nil, "api", "usage", "get-usage", "--all", "--json")
	wantUsage(t, "--all alone", res, api)
}

// Scenario 2: stdout is the server's JSON, byte for byte, undeclared fields included, with no
// machine flag and with --json; the summary says how to get the next page.
func TestAPIStdoutIsTheBody(t *testing.T) {
	t.Parallel()
	body := recording(t, "list-images-1.json")
	for _, mode := range [][]string{nil, {"--json"}} {
		args := append([]string{"api", "assets", "list-images", "--max-results", "2"}, mode...)
		got, api := apiRun(nil, listPages(t), args...)
		if got.code != 0 || got.stdout != body {
			t.Fatalf("%q: exit %d, stdout %q, stderr %q", args, got.code, got.stdout, got.stderr)
		}
		if len(api.requests()) != 1 {
			t.Errorf("%q: %d requests, want 1 (one page)", args, len(api.requests()))
		}
		if mode == nil {
			want := "GET /v1_1/demo/resources/image: HTTP 200. More results: run again with --next-cursor 8c5f2b1e7d4a0f3c.\n"
			if !strings.HasPrefix(got.stderr, want) {
				t.Errorf("outcome %q, want %q", got.stderr, want)
			}
			continue
		}
		sum := summaryOfRun(t, got.stderr)
		next, _ := sum["next_actions"].([]any)
		if sum["ok"] != true || len(next) != 1 {
			t.Fatalf("summary %q", got.stderr)
		}
		action := next[0].(map[string]any)
		want := "cld api assets list-images --max-results 2 --json --next-cursor 8c5f2b1e7d4a0f3c"
		if action["command"] != want || action["kind"] != "run" {
			t.Errorf("next action %v, want %q", action, want)
		}
	}
	// A body with no newline gets one; nothing else changes.
	usage := strings.TrimSuffix(recording(t, "get-usage.json"), "\n")
	got, api := apiRun(nil, answering(200, usage), "api", "usage", "get-usage", "--json")
	if got.code != 0 || got.stdout != usage+"\n" || lastSummaryLine(got.stderr) != `{"ok":true}` {
		t.Errorf("get-usage: exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
	r := api.requests()[0]
	if r.Method != http.MethodGet || r.URL.Path != "/v1_1/demo/usage" ||
		r.Header.Get("Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte(testAPIKey+":"+testAPISecret)) {
		t.Errorf("request %s %s, auth %q", r.Method, r.URL, r.Header.Get("Authorization"))
	}
}

func lastSummaryLine(stderr string) string {
	lines := strings.Split(strings.TrimSuffix(stderr, "\n"), "\n")
	return lines[len(lines)-1]
}

// Scenario 8: every output mode on a list with two pages. -q, -0 and --ndjson stream both
// pages; the others print one.
func TestAPIOutputModes(t *testing.T) {
	t.Parallel()
	base := []string{"api", "assets", "list-images", "--max-results", "2"}
	cases := []struct {
		mode   []string
		stdout string
		pages  int
	}{
		{[]string{"-q"}, "samples/dog\nsamples/café é\nsamples/cat\n", 2},
		{[]string{"-0"}, "samples/dog\x00samples/café é\x00samples/cat\x00", 2},
		{[]string{"--ndjson"}, `{"asset_id":"0a1b2c3d4e5f60718293a4b5c6d7e8f9","public_id":"samples/dog","format":"jpg","version":1700000001,"resource_type":"image","type":"upload","bytes":120253,"width":800,"height":600,"x_undeclared":{"nested":[1,2.50,"café"]}}` + "\n" +
			`{"public_id":"samples/café é","format":"png","bytes":7,"url":"http://res.cloudinary.com/demo/image/upload/v1/samples/caf%C3%A9%20%C3%A9.png"}` + "\n" +
			`{"public_id":"samples/cat","format":"jpg","bytes":42}` + "\n", 2},
		{[]string{"--fields", "public_id,format"}, `[{"public_id":"samples/dog","format":"jpg"},{"public_id":"samples/café é","format":"png"}]` + "\n", 1},
		{[]string{"--json", "--fields", "public_id,x_undeclared"}, `[{"public_id":"samples/dog","x_undeclared":{"nested":[1,2.50,"café"]}},{"public_id":"samples/café é"}]` + "\n", 1},
		{[]string{"--jq", ".resources[1].public_id"}, `"samples/café é"` + "\n", 1},
	}
	for _, c := range cases {
		args := append(slices.Clone(base), c.mode...)
		args = append(args, "--json")
		if slices.Contains(c.mode, "-q") || slices.Contains(c.mode, "-0") || slices.Contains(c.mode, "--ndjson") || slices.Contains(c.mode, "--jq") {
			args = args[:len(args)-1] // these modes conflict with --json or imply it
		}
		got, api := apiRun(nil, listPages(t), args...)
		if got.code != 0 || got.stdout != c.stdout {
			t.Errorf("%q: exit %d\n got %q\nwant %q\nstderr %q", c.mode, got.code, got.stdout, c.stdout, got.stderr)
		}
		if n := len(api.requests()); n != c.pages {
			t.Errorf("%q: %d requests, want %d", c.mode, n, c.pages)
		}
		if c.pages == 2 {
			second := api.requests()[1].URL.Query()
			if second.Get("next_cursor") != "8c5f2b1e7d4a0f3c" || second.Get("max_results") != "2" {
				t.Errorf("%q: second page query %v", c.mode, second)
			}
		}
		warned := strings.Contains(got.stderr, "Field x_undeclared is not in the API description; it is kept if the response has it.")
		if warned != slices.Contains(c.mode, "public_id,x_undeclared") {
			t.Errorf("%q: undeclared-field warning %v; stderr %q", c.mode, warned, got.stderr)
		}
	}
	// After streaming every page the summary suggests no further page.
	got, _ := apiRun(nil, listPages(t), append(slices.Clone(base), "--ndjson", "--json")...)
	if got.code != 2 {
		t.Errorf("--ndjson --json: exit %d, want USAGE", got.code)
	}
	rc, _ := apiCtx(nil, listPages(t))
	rc.Options = runctx.Options{}
	res := runWith(context.Background(), rc, append(slices.Clone(base), "-q", "--quiet"))
	if res.code != 0 || res.stderr != "" {
		t.Errorf("-q --quiet: exit %d, stderr %q", res.code, res.stderr)
	}
}

// The request for each body encoding: a GET with a query list, a JSON body with typed values,
// a signed form whose signature checks, and a multipart upload with a file.
func TestAPIRequestEncodings(t *testing.T) {
	t.Parallel()
	t.Run("query", func(t *testing.T) {
		got, api := apiRun(nil, listPages(t), "api", "assets", "list-images", "--public-ids", "a,b", "--public_ids", "c",
			"--tags", "--type", "upload", "--fields-param", "tags", "--fields", "public_id")
		if got.code != 0 {
			t.Fatalf("exit %d, stderr %q", got.code, got.stderr)
		}
		q := api.requests()[0].URL.RawQuery
		want := "type=upload&tags=true&public_ids%5B%5D=a&public_ids%5B%5D=b&public_ids%5B%5D=c&fields=tags"
		if q != want {
			t.Errorf("query %q, want %q", q, want)
		}
	})
	t.Run("json", func(t *testing.T) {
		got, api := apiRun(nil, answering(200, `{"public_id":"x"}`), "api", "assets", "update-resource-by-public-id",
			"--resource-type", "image", "--type", "upload", "--public-id", "x", "--display-name", "Ünïcode <b>", "--unique-display-name",
			"--auto-tagging", "0.5", "--access-control", `[{"access_type":"token"}]`, "--access-control", `{"access_type":"anonymous"}`,
			"--clear-invalid=false")
		if got.code != 0 {
			t.Fatalf("exit %d, stderr %q", got.code, got.stderr)
		}
		r := api.requests()[0]
		body, _ := io.ReadAll(r.Body)
		want := `{"display_name":"Ünïcode <b>","unique_display_name":true,"clear_invalid":false,"auto_tagging":0.5,"access_control":[{"access_type":"token"},{"access_type":"anonymous"}]}`
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" || string(body) != want {
			t.Errorf("%s %s %s\n got %s\nwant %s", r.Method, r.URL.Path, r.Header.Get("Content-Type"), body, want)
		}
	})
	t.Run("signed form", func(t *testing.T) {
		got, api := apiRun(nil, answering(200, recording(t, "destroy-asset.json")), "api", "upload", "destroy-asset",
			"--resource-type", "image", "--public-id", "folder/x y", "--invalidate", "--yes", "--notify_me", "later")
		if got.code != 0 || got.stdout != recording(t, "destroy-asset.json") {
			t.Fatalf("exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
		}
		r := api.requests()[0]
		if r.URL.Path != "/v1_1/demo/image/destroy" || r.Header.Get("Authorization") != "" {
			t.Errorf("%s, auth %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		if err := r.ParseForm(); err != nil {
			t.Fatal(err)
		}
		checkSignature(t, r.PostForm, map[string]string{"public_id": "folder/x y", "notify_me": "later"})
		if !strings.Contains(got.stderr, "Parameter notify_me is not in this version's API description; it was sent as given.") {
			t.Errorf("no warning for the unknown parameter: %q", got.stderr)
		}
	})
	t.Run("multipart", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "photo.jpg")
		if err := os.WriteFile(path, []byte("\xff\xd8jpeg-bytes"), 0o600); err != nil {
			t.Fatal(err)
		}
		// The body is read while the request is sent: the file is closed after.
		var r *http.Request
		got, _ := apiRun(nil, func(req *http.Request) (*http.Response, error) {
			data, err := io.ReadAll(req.Body)
			if err != nil {
				t.Errorf("reading the body: %v", err)
			}
			r = req.Clone(context.Background())
			r.Body = io.NopCloser(bytes.NewReader(data))
			return jsonResponse(req, 200, `{"public_id":"up"}`), nil
		}, "api", "upload", "upload", "--resource-type", "image", "--file", path, "--public-id", "up", "--tags", "a,b")
		if got.code != 0 || r == nil {
			t.Fatalf("exit %d, stderr %q", got.code, got.stderr)
		}
		mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if mt != "multipart/form-data" || r.ParseMultipartForm(1<<20) != nil {
			t.Fatalf("content type %q", r.Header.Get("Content-Type"))
		}
		f, h, err := r.FormFile("file")
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(f)
		if h.Filename != "photo.jpg" || string(data) != "\xff\xd8jpeg-bytes" {
			t.Errorf("file part %q: %q", h.Filename, data)
		}
		checkSignature(t, r.MultipartForm.Value, map[string]string{"public_id": "up"})
	})
}

// checkSignature recomputes the signature of a signed body from the values sent and compares
// it with the one sent; want are values the body must carry.
func checkSignature(t *testing.T, form url.Values, want map[string]string) {
	t.Helper()
	for k, v := range want {
		if form.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, form.Get(k), v)
		}
	}
	if form.Get("api_key") != testAPIKey || form.Get("timestamp") != "1700000000" || form.Get("signature") == "" {
		t.Fatalf("signed fields: %v", form)
	}
	var params []sign.Param
	keys := make([]string, 0, len(form))
	for k := range form {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		switch k {
		case "signature", "api_key", "file", "resource_type", "cloud_name":
			continue
		}
		params = append(params, sign.Param{Key: strings.TrimSuffix(k, "[]"), Value: strings.Join(form[k], ",")})
	}
	alg, _ := sign.ParseAlgorithm("")
	if got := sign.Sign(params, testAPISecret, alg, sign.DefaultVersion); got != form.Get("signature") {
		t.Errorf("signature %q does not match the values sent (%q)", form.Get("signature"), got)
	}
}

func TestAPIPathEscaping(t *testing.T) {
	t.Parallel()
	got, api := apiRun(nil, answering(200, `{}`), "api", "assets", "get-resource-by-public-id",
		"--resource-type", "image", "--type", "upload", "--public-id", "folder/café ü?#%")
	if got.code != 0 {
		t.Fatalf("exit %d, stderr %q", got.code, got.stderr)
	}
	if p := api.requests()[0].URL.EscapedPath(); p != "/v1_1/demo/resources/image/upload/folder/caf%C3%A9%20%C3%BC%3F%23%25" {
		t.Errorf("path %q", p)
	}
	_, api = apiRun(nil, answering(200, `{}`), "api", "streaming-profiles", "get-streaming-profile", "--name", "a/b")
	if p := api.requests()[0].URL.EscapedPath(); p != "/v1_1/demo/streaming_profiles/a%2Fb" {
		t.Errorf("a name keeps no slash: %q", p)
	}
}

// Scenario 4: a write with --dry-run sends nothing and prints the request, secrets masked; a
// read with --dry-run is sent, with a warning.
func TestAPIDryRun(t *testing.T) {
	t.Parallel()
	got, _ := apiRun(nil, noRequest(t), "api", "upload", "destroy-asset", "--resource-type", "image",
		"--public-id", "cld-nothing-here", "--dry-run", "--json")
	if got.code != 0 {
		t.Fatalf("exit %d, stderr %q", got.code, got.stderr)
	}
	var desc struct {
		Method, URL string
		Body        map[string]any
	}
	if err := json.Unmarshal([]byte(got.stdout), &desc); err != nil || desc.Method != "POST" ||
		desc.URL != "https://api.cloudinary.com/v1_1/demo/image/destroy" || desc.Body["signature"] != "****" ||
		desc.Body["public_id"] != "cld-nothing-here" {
		t.Errorf("dry run stdout %q (%v)", got.stdout, err)
	}
	if lastSummaryLine(got.stderr) != `{"ok":true,"dry_run":true}` {
		t.Errorf("summary %q", got.stderr)
	}
	if text, _ := apiRun(nil, noRequest(t), "api", "upload", "destroy-asset", "--resource-type", "image",
		"--public-id", "x", "--dry-run"); text.stderr != "Dry run: Nothing sent.\n" {
		t.Errorf("text outcome %q", text.stderr)
	}
	if strings.Contains(got.stdout+got.stderr, testAPISecret) {
		t.Error("the secret reached a stream")
	}
	// An unknown parameter in a dry run is in the description, and the warning says it would be
	// sent as given: nothing was sent.
	got, _ = apiRun(nil, noRequest(t), "api", "upload", "destroy-asset", "--resource-type", "image",
		"--public-id", "x", "--notify_me", "later", "--dry-run", "--json")
	if got.code != 0 || !strings.Contains(got.stdout, `"notify_me":"later"`) ||
		!strings.Contains(got.stderr, "Parameter notify_me is not in this version's API description; it would be sent as given.") ||
		strings.Contains(got.stderr, "it was sent") {
		t.Errorf("unknown parameter dry run: exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
	// An account operation's dry run shows neither secret.
	got, _ = apiRun(nil, noRequest(t), "api", "users", "create-user", "--name", "N", "--email", "n@example.com", "--dry-run")
	if got.code != 0 || !strings.Contains(got.stdout, `"Authorization":"Basic ****"`) ||
		!strings.Contains(got.stdout, "/v1_1/provisioning/accounts/"+testAccountID+"/users") ||
		strings.Contains(got.stdout+got.stderr, testAccountSecret) {
		t.Errorf("account dry run: exit %d, stdout %q", got.code, got.stdout)
	}
	// A read sends nothing and says it only reads.
	got, api := apiRun(nil, noRequest(t), "api", "usage", "get-usage", "--dry-run", "--json")
	if got.code != 0 || len(api.requests()) != 0 || got.stdout != "" || lastSummaryLine(got.stderr) != readOnlyDryRunSummary {
		t.Errorf("read dry run: exit %d, %d requests, stdout %q, stderr %q", got.code, len(api.requests()), got.stdout, got.stderr)
	}
}

func TestAPIDestructiveNeedsYes(t *testing.T) {
	t.Parallel()
	args := []string{"api", "upload", "destroy-asset", "--resource-type", "image", "--public-id", "x", "--json"}
	got, api := apiRun(nil, noRequest(t), args...)
	e := wantUsage(t, "no --yes", got, api)
	if !strings.Contains(e["fix"].(string), "--yes") || !strings.Contains(e["message"].(string), "cloud demo") {
		t.Errorf("error %v", e)
	}
	// On a terminal it asks; yes sends, anything else stops.
	for answer, sends := range map[string]bool{"y\n": true, "n\n": false} {
		rc, api := apiCtx(nil, answering(200, `{"result":"ok"}`))
		rc.Stdin, rc.StdinIsTerminal = strings.NewReader(answer), true
		got := runWith(context.Background(), rc, args)
		if (len(api.requests()) == 1) != sends || (got.code == 0) != sends {
			t.Errorf("answer %q: exit %d, %d requests, stderr %q", answer, got.code, len(api.requests()), got.stderr)
		}
		if !strings.HasPrefix(got.stderr, "Run cld api upload destroy-asset on cloud demo (it deletes or replaces data)? [y/N] ") {
			t.Errorf("answer %q: prompt %q", answer, got.stderr)
		}
	}
}

// Scenario 6: each error shape gives its code and exit code, the server's message, and empty
// stdout.
func TestAPIErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		status int
		body   string
		code   clierr.Code
		msg    string
	}{
		{404, `{"error":{"message":"Resource not found - cld-nothing-here"}}`, clierr.NotFound, "Resource not found - cld-nothing-here"},
		{401, `{"error":"Invalid credentials"}`, clierr.AuthInvalid, "Invalid credentials"},
		{400, `{"message":"Bad things"}`, clierr.FromHTTP(400, "", nil).Code, "Bad things"},
		{409, `{"error":{"message":"Already exists"}}`, clierr.Conflict, "Already exists"},
		{502, `<html>bad gateway</html>`, clierr.FromHTTP(502, "", nil).Code, ""},
	}
	for _, c := range cases {
		got, _ := apiRun(nil, answering(c.status, c.body), "api", "assets", "get-resource-by-public-id",
			"--resource-type", "image", "--type", "upload", "--public-id", "cld-nothing-here", "--json")
		if got.code != clierr.ExitCode(c.code) || got.stdout != "" {
			t.Errorf("%d: exit %d, stdout %q", c.status, got.code, got.stdout)
			continue
		}
		e := errorOf(t, got.stderr)
		if e["code"] != string(c.code) || e["http_status"] != float64(c.status) {
			t.Errorf("%d: error %v", c.status, e)
		}
		if msg, _ := e["api_message"].(string); msg != c.msg {
			t.Errorf("%d: api_message %q, want %q", c.status, msg, c.msg)
		}
	}
}

// Scenario 7: a short rate-limit wait is waited out; a long one stops with RATE_LIMITED.
func TestAPIRateLimit(t *testing.T) {
	t.Parallel()
	limited := func(after string) func(*http.Request) (*http.Response, error) {
		n := 0
		return func(req *http.Request) (*http.Response, error) {
			n++
			if n == 1 {
				r := jsonResponse(req, 429, `{"error":{"message":"Rate Limit Exceeded"}}`)
				r.Header.Set("Retry-After", after)
				return r, nil
			}
			return jsonResponse(req, 200, `{"plan":"Free"}`), nil
		}
	}
	rc, api := apiCtx(nil, limited("2"))
	var slept []time.Duration
	rc.Sleep = func(_ context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	got := runWith(context.Background(), rc, []string{"api", "usage", "get-usage", "--json"})
	if got.code != 0 || got.stdout != `{"plan":"Free"}`+"\n" || len(api.requests()) != 2 || !slices.Equal(slept, []time.Duration{2 * time.Second}) ||
		!strings.Contains(got.stderr, "Rate limited; waiting 2 seconds before trying again.") {
		t.Errorf("wait: exit %d, stdout %q, slept %v, stderr %q", got.code, got.stdout, slept, got.stderr)
	}
	rc, _ = apiCtx(nil, limited("600"))
	rc.Sleep = func(context.Context, time.Duration) error { t.Error("slept past --max-wait"); return nil }
	got = runWith(context.Background(), rc, []string{"api", "usage", "get-usage", "--json"})
	e := errorOf(t, got.stderr)
	if got.code != clierr.ExitCode(clierr.RateLimited) || got.stdout != "" || e["code"] != "RATE_LIMITED" || e["retry_after"] != float64(600) {
		t.Errorf("stop: exit %d, error %v", got.code, e)
	}
}

func TestAPIDownload(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	to := filepath.Join(dir, "x.jpg")
	base := []string{"api", "assets", "download-asset", "--resource-type", "image", "--public-id", "sample"}
	got, api := apiRun(nil, nil, append(slices.Clone(base), "--json")...)
	if e := wantUsage(t, "no --to", got, api); !strings.Contains(e["fix"].(string), "--to") {
		t.Errorf("fix %v", e["fix"])
	}
	got, _ = apiRun(nil, nil, append(slices.Clone(base), "--to", to, "--json")...)
	data, _ := os.ReadFile(to)
	// jsonEscaped: a Windows path's backslashes are escaped in JSON.
	if got.code != 0 || got.stdout != `{"path":"`+jsonEscaped(to)+`","bytes":6}`+"\n" || string(data) != "\xff\xd8fake" {
		t.Errorf("download: exit %d, stdout %q, file %q, stderr %q", got.code, got.stdout, data, got.stderr)
	}
	// An existing file needs --yes off a terminal; --dry-run writes nothing.
	got, _ = apiRun(nil, nil, append(slices.Clone(base), "--to", to, "--json")...)
	if e := wantUsage(t, "overwrite", got, nil); !strings.Contains(e["fix"].(string), "--yes") {
		t.Errorf("fix %v", e["fix"])
	}
	other := filepath.Join(dir, "y.jpg")
	got, api = apiRun(nil, nil, append(slices.Clone(base), "--to", other, "--dry-run", "--json")...)
	if _, err := os.Stat(other); got.code != 0 || err == nil || len(api.requests()) != 1 || !strings.Contains(got.stderr, `"dry_run":true`) {
		t.Errorf("dry run: exit %d, stat %v, stderr %q", got.code, err, got.stderr)
	}
	if err := os.WriteFile(to, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, _ = apiRun(nil, nil, append(slices.Clone(base), "--to", to, "--yes")...)
	if data, _ := os.ReadFile(to); got.code != 0 || string(data) != "\xff\xd8fake" {
		t.Errorf("--yes: exit %d, file %q", got.code, data)
	}
	got, _ = apiRun(nil, nil, append(slices.Clone(base), "--to", dir, "--yes")...)
	if got.code != 2 {
		t.Errorf("--to a directory: exit %d", got.code)
	}
}

func TestAPIEmptyResponse(t *testing.T) {
	t.Parallel()
	noContent := func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 204, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
	}
	args := []string{"api", "transformations", "delete-transformation", "--transformation", "t_old", "--yes"}
	got, _ := apiRun(nil, noContent, append(slices.Clone(args), "--json")...)
	if got.code != 0 || got.stdout != "" || got.stderr != `{"ok":true}`+"\n" {
		t.Errorf("--json: exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
	got, _ = apiRun(nil, noContent, args...)
	if got.code != 0 || got.stdout != "" || got.stderr != "Done (HTTP 204).\n" {
		t.Errorf("text: exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
}

// Provisioning operations authenticate with CLOUDINARY_ACCOUNT_URL and page by number or by a
// cursor under a dotted list key.
func TestAPIAccountOperations(t *testing.T) {
	t.Parallel()
	pages := func(param, first, second string) func(*http.Request) (*http.Response, error) {
		return func(req *http.Request) (*http.Response, error) {
			if v := req.URL.Query().Get(param); v != "" && v != "1" {
				return jsonResponse(req, 200, second), nil
			}
			return jsonResponse(req, 200, first), nil
		}
	}
	got, api := apiRun(nil, pages("page", recording(t, "get-users-1.json"), recording(t, "get-users-2.json")),
		"api", "users", "get-users", "--page-size", "2", "-q")
	reqs := api.requests()
	if got.code != 0 || got.stdout != "u-1\nu-2\nu-3\n" || len(reqs) != 2 || reqs[1].URL.Query().Get("page") != "2" {
		t.Fatalf("get-users -q: exit %d, stdout %q, %d requests, stderr %q", got.code, got.stdout, len(reqs), got.stderr)
	}
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(testAccountKey+":"+testAccountSecret))
	if reqs[0].URL.Path != "/v1_1/provisioning/accounts/"+testAccountID+"/users" || reqs[0].Header.Get("Authorization") != wantAuth {
		t.Errorf("request %s, auth %q", reqs[0].URL.Path, reqs[0].Header.Get("Authorization"))
	}
	got, api = apiRun(nil, pages("cursor", recording(t, "inspect-1.json"), recording(t, "inspect-2.json")),
		"api", "principals", "inspect", "--scope-type", "account", "--ndjson")
	if got.code != 0 || strings.Count(got.stdout, "\n") != 3 || !strings.Contains(got.stdout, `"id":"k-1"`) ||
		api.requests()[1].URL.Query().Get("cursor") != "inspect-c2" {
		t.Errorf("inspect --ndjson: exit %d, stdout %q", got.code, got.stdout)
	}
	got, _ = apiRun(nil, pages("cursor", recording(t, "inspect-1.json"), ""), "api", "principals", "inspect", "--scope-type", "account", "--json")
	if !strings.Contains(got.stderr, "principals inspect --scope-type account --json --cursor inspect-c2") {
		t.Errorf("inspect next action: %q", got.stderr)
	}
	// Without the account address: AUTH_MISSING naming it, nothing sent.
	got, api = apiRun(map[string]string{"CLOUDINARY_ACCOUNT_URL": ""}, nil, "api", "users", "get-users", "--json")
	e := errorOf(t, got.stderr)
	if got.code != 3 || e["code"] != "AUTH_MISSING" || !strings.Contains(e["fix"].(string), "CLOUDINARY_ACCOUNT_URL") || len(api.requests()) != 0 {
		t.Errorf("no account: exit %d, error %v", got.code, e)
	}
}

// The unknown-parameter matrix.
func TestAPIUnknownParameters(t *testing.T) {
	t.Parallel()
	base := []string{"api", "assets", "list-images", "--json"}
	// A likely typo off a terminal: USAGE with did-you-mean, nothing sent.
	got, api := apiRun(nil, listPages(t), append(slices.Clone(base), "--max-result", "2")...)
	e := wantUsage(t, "typo", got, api)
	if e["message"] != "Unknown parameter --max-result." || e["fix"] != "Did you mean --max-results? To send it as is, pass --allow-unknown." {
		t.Errorf("typo error %v", e)
	}
	// A typo of a global flag is named too, and never sent.
	got, api = apiRun(nil, listPages(t), append(slices.Clone(base), "--dry-rn")...)
	if e := wantUsage(t, "global typo", got, api); !strings.Contains(e["fix"].(string), "--dry-run") {
		t.Errorf("global typo fix %v", e["fix"])
	}
	// Unlike any known name: sent, with a warning.
	got, api = apiRun(nil, listPages(t), append(slices.Clone(base), "--colour", "blue", "--flagonly")...)
	if got.code != 0 || api.requests()[0].URL.Query().Get("colour") != "blue" || api.requests()[0].URL.Query().Get("flagonly") != "true" ||
		!strings.Contains(got.stderr, "Parameter colour is not in this version's API description; it was sent as given.") {
		t.Errorf("novel: exit %d, query %q, stderr %q", got.code, api.requests()[0].URL.RawQuery, got.stderr)
	}
	// --allow-unknown sends a typo as is.
	got, api = apiRun(nil, listPages(t), append(slices.Clone(base), "--allow-unknown", "--max-result=2")...)
	if got.code != 0 || api.requests()[0].URL.Query().Get("max_result") != "2" || strings.Contains(got.stderr, "warnings") {
		t.Errorf("allow-unknown: exit %d, query %q, stderr %q", got.code, api.requests()[0].URL.RawQuery, got.stderr)
	}
	// --strict-params rejects anything unknown; with --allow-unknown it is USAGE.
	got, api = apiRun(nil, listPages(t), append(slices.Clone(base), "--strict-params", "--colour", "blue")...)
	wantUsage(t, "strict", got, api)
	got, api = apiRun(nil, listPages(t), append(slices.Clone(base), "--strict-params", "--allow-unknown")...)
	wantUsage(t, "both", got, api)
	// On a terminal a typo offers fix, send or cancel.
	for answer, query := range map[string]string{"fix\n": "max_results=2", "send\n": "max_result=2", "cancel\n": ""} {
		rc, api := apiCtx(nil, listPages(t))
		rc.Stdin, rc.StdinIsTerminal = strings.NewReader(answer), true
		got := runWith(context.Background(), rc, append(slices.Clone(base), "--max-result", "2"))
		switch {
		case query == "" && (got.code != clierr.ExitCode(clierr.Cancelled) || len(api.requests()) != 0):
			t.Errorf("cancel: exit %d, %d requests", got.code, len(api.requests()))
		case query != "" && (got.code != 0 || api.requests()[0].URL.RawQuery != query):
			t.Errorf("%q: exit %d, stderr %q", answer, got.code, got.stderr)
		}
	}
	// In a JSON body an unknown parameter is typed; with --body it is USAGE.
	got, api = apiRun(nil, answering(200, `{}`), "api", "search", "search-assets", "--expression", "x", "--new_limit", "5", "--new-flag")
	body, _ := io.ReadAll(api.requests()[0].Body)
	if got.code != 0 || string(body) != `{"expression":"x","new_limit":5,"new_flag":true}` {
		t.Errorf("JSON unknown: exit %d, body %s", got.code, body)
	}
	got, api = apiRun(nil, nil, "api", "search", "search-assets", "--body", `{"expression":"x"}`, "--new_limit", "5", "--json")
	wantUsage(t, "--body with unknown", got, api)
}

func TestAPIValuesChecked(t *testing.T) {
	t.Parallel()
	got, api := apiRun(nil, nil, "api", "upload", "destroy-asset", "--resource-type", "img", "--public-id", "x", "--yes", "--json")
	if e := wantUsage(t, "enum", got, api); !strings.Contains(e["fix"].(string), "image, video, raw") {
		t.Errorf("enum fix %v", e["fix"])
	}
	got, api = apiRun(nil, answering(200, `{}`), "api", "upload", "destroy-asset", "--resource-type", "img", "--public-id", "x", "--yes", "--allow-unknown")
	if got.code != 0 || api.requests()[0].URL.Path != "/v1_1/demo/img/destroy" {
		t.Errorf("enum with --allow-unknown: exit %d, stderr %q", got.code, got.stderr)
	}
	got, api = apiRun(nil, nil, "api", "upload", "destroy-asset", "--resource-type", "image", "--yes", "--json")
	if e := wantUsage(t, "required", got, api); !strings.Contains(e["message"].(string), "--public-id") {
		t.Errorf("required: %v", e)
	}
	got, api = apiRun(nil, nil, "api", "assets", "list-images", "--max-results", "two", "--json")
	wantUsage(t, "integer", got, api)
	// Unknown group and operation: did-you-mean.
	got, _ = apiRun(nil, nil, "api", "asets", "list-images", "--json")
	if e := wantUsage(t, "group", got, nil); !strings.Contains(e["fix"].(string), "`cld api assets`") {
		t.Errorf("group fix %v", e["fix"])
	}
	got, _ = apiRun(nil, nil, "api", "assets", "list-imagez", "--json")
	if e := wantUsage(t, "operation", got, nil); !strings.Contains(e["fix"].(string), "`cld api assets list-images`") {
		t.Errorf("operation fix %v", e["fix"])
	}
	got, _ = apiRun(nil, nil, "apo", "--json")
	if e := wantUsage(t, "root", got, nil); !strings.Contains(e["fix"].(string), "`cld api`") {
		t.Errorf("root fix %v", e["fix"])
	}
	// Positional arguments are not taken; flags with _ are.
	got, _ = apiRun(nil, nil, "api", "usage", "get-usage", "extra", "--json")
	wantUsage(t, "positional", got, nil)
	got, api = apiRun(nil, nil, "api", "upload", "destroy-asset", "--resource_type", "image", "--public_id", "x", "--dry_run")
	if got.code != 0 || len(api.requests()) != 0 {
		t.Errorf("underscore flags: exit %d, stderr %q", got.code, got.stderr)
	}
	// An alias reaches the operation.
	got, api = apiRun(nil, nil, "api", "upload", "upload-asset", "--resource-type", "image", "--file", "https://example.com/a.jpg", "--dry-run")
	if got.code != 0 || len(api.requests()) != 0 || !strings.Contains(got.stdout, `"file":"https://example.com/a.jpg"`) {
		t.Errorf("alias: exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
	// An unreadable file is IO.
	got, _ = apiRun(nil, nil, "api", "upload", "upload", "--resource-type", "image", "--file", filepath.Join(t.TempDir(), "none.jpg"), "--json")
	if e := errorOf(t, got.stderr); got.code != clierr.ExitCode(clierr.IO) || e["code"] != "IO" {
		t.Errorf("missing file: exit %d, %v", got.code, e)
	}
}

func TestAPIBody(t *testing.T) {
	t.Parallel()
	got, api := apiRun(nil, answering(200, `{}`), "api", "search", "search-assets", "--body", ` {"expression": "tags=x", "max_results": 1} `)
	body, _ := io.ReadAll(api.requests()[0].Body)
	if got.code != 0 || string(body) != `{"expression": "tags=x", "max_results": 1}` {
		t.Errorf("--body: exit %d, body %q", got.code, body)
	}
	got, api = apiRun(nil, nil, "api", "search", "search-assets", "--body", `{}`, "--expression", "x", "--json")
	wantUsage(t, "--body with a body flag", got, api)
	got, api = apiRun(nil, nil, "api", "collections", "add-collection-assets", "--collection-id", "c1", "--json")
	wantUsage(t, "array body missing", got, api)
	got, api = apiRun(nil, answering(200, `{}`), "api", "collections", "add-collection-assets", "--collection-id", "c1", "--body", `[{"asset_id":"a"}]`)
	body, _ = io.ReadAll(api.requests()[0].Body)
	if got.code != 0 || string(body) != `[{"asset_id":"a"}]` {
		t.Errorf("array body: exit %d, body %q", got.code, body)
	}
	got, api = apiRun(nil, nil, "api", "usage", "get-usage", "--body", "{}", "--json")
	wantUsage(t, "--body on a GET", got, api)
	got, api = apiRun(nil, nil, "api", "search", "search-assets", "--body", "[1]", "--json")
	wantUsage(t, "--body not an object", got, api)
	// From a file, and a signed form operation's body from JSON.
	path := filepath.Join(t.TempDir(), "body.json")
	if err := os.WriteFile(path, []byte(`{"public_id":"p","invalidate":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, api = apiRun(nil, answering(200, `{}`), "api", "upload", "destroy-asset", "--resource-type", "image", "--body", "@"+path, "--yes")
	r := api.requests()[0]
	if err := r.ParseForm(); got.code != 0 || err != nil {
		t.Fatalf("form body: exit %d, %v, stderr %q", got.code, err, got.stderr)
	}
	checkSignature(t, r.PostForm, map[string]string{"public_id": "p"})
	// From stdin.
	rc, api := apiCtx(nil, answering(200, `{}`))
	rc.Stdin = strings.NewReader(`{"expression":"from stdin"}`)
	got = runWith(context.Background(), rc, []string{"api", "search", "search-assets", "--body", "-"})
	body, _ = io.ReadAll(api.requests()[0].Body)
	if got.code != 0 || string(body) != `{"expression":"from stdin"}` {
		t.Errorf("stdin body: exit %d, %q", got.code, body)
	}
	// The next page of a body-cursor operation is asked for in the body.
	n := 0
	got, api = apiRun(nil, func(req *http.Request) (*http.Response, error) {
		n++
		if n == 1 {
			return jsonResponse(req, 200, `{"resources":[{"public_id":"a"}],"next_cursor":"nc"}`), nil
		}
		return jsonResponse(req, 200, `{"resources":[{"public_id":"b"}]}`), nil
	}, "api", "search", "search-assets", "--body", `{"expression":"x"}`, "-q")
	body, _ = io.ReadAll(api.requests()[1].Body)
	if got.code != 0 || got.stdout != "a\nb\n" || string(body) != `{"expression":"x","next_cursor":"nc"}` {
		t.Errorf("body cursor: exit %d, stdout %q, second body %s", got.code, got.stdout, body)
	}
}

// Operations with paging but no list key never follow pages.
func TestAPINoListKeyNoPaging(t *testing.T) {
	t.Parallel()
	got, api := apiRun(nil, answering(200, `{"public_id":"a","derived":[],"derived_next_cursor":"d1"}`),
		"api", "assets", "get-resource-by-public-id", "--resource-type", "image", "--type", "upload", "--public-id", "a", "--ndjson")
	if got.code != 0 || len(api.requests()) != 1 || got.stdout != `{"public_id":"a","derived":[],"derived_next_cursor":"d1"}`+"\n" {
		t.Errorf("exit %d, %d requests, stdout %q", got.code, len(api.requests()), got.stdout)
	}
}

// The pre-pass takes unknown parameters out only after `api <group> <operation>`.
func TestAPIPrepass(t *testing.T) {
	t.Parallel()
	root := newRoot(&runctx.Options{})
	words, at := commandWords([]string{"--fields", "x", "--json", "api", "assets", "-q", "list-images", "--max", "1"}, rootValueFlags(root), 3)
	if !slices.Equal(words, []string{"api", "assets", "list-images"}) || !slices.Equal(at, []int{3, 4, 6}) {
		t.Errorf("commandWords = %q %v", words, at)
	}
	args := []string{"api", "assets", "list-images", "--max-results", "2", "--colour=red", "--flag", "--fields", "a",
		"--Next_Cursor", "c", "--other", "-q", "--help", "word", "--", "--after"}
	out, unknown := apiPrepass(args, 2, "assets", "list-images", rootFlagKinds(root))
	wantOut := []string{"api", "assets", "list-images", "--max-results", "2", "--fields", "a", "--Next_Cursor", "c", "-q", "--help", "word", "--", "--after"}
	wantUnknown := []apicmd.Unknown{{Name: "colour", Value: "red"}, {Name: "flag", Value: "true"}, {Name: "other", Value: "true"}}
	if !slices.Equal(out, wantOut) || !slices.Equal(unknown, wantUnknown) {
		t.Errorf("apiPrepass:\n out %q\nwant %q\nunknown %v", out, wantOut, unknown)
	}
	if out, unknown := apiPrepass(args, 2, "assets", "nope", rootFlagKinds(root)); !slices.Equal(out, args) || unknown != nil {
		t.Errorf("unknown operation: %q %v", out, unknown)
	}
}

// The list of global flags apicmd keeps a parameter flag away from is the root's.
func TestAPIGlobalFlagsInSync(t *testing.T) {
	t.Parallel()
	var names []string
	newRoot(&runctx.Options{}).PersistentFlags().VisitAll(func(f *pflag.Flag) { names = append(names, f.Name) })
	if got := apicmd.GlobalFlagNames(); !slices.Equal(got, names) {
		t.Errorf("apicmd's global flags %q, root's %q", got, names)
	}
}

// Only a run that asks for `cld api` builds it: the root has a stub with nothing under it.
func TestAPIBuiltOnlyWhenAsked(t *testing.T) {
	t.Parallel()
	root := newRoot(&runctx.Options{})
	for _, c := range root.Commands() {
		if c.Name() == apicmd.Use && c.HasSubCommands() {
			t.Error("the root builds the api tree at start")
		}
	}
	expandAPI(root, "usage", false)
	api, _, _ := root.Find([]string{"api"})
	for _, g := range api.Commands() {
		if g.HasSubCommands() != (g.Name() == "usage") {
			t.Errorf("group %s built: %v", g.Name(), g.HasSubCommands())
		}
	}
}

// Credentials of either kind never reach a stream, in any mode, even in an error.
func TestAPINoSecretOnStreams(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"api", "users", "create-user", "--name", "n", "--email", "e@example.com", "--dry-run", "--json"},
		{"api", "users", "get-users", "--prefix", testAccountSecret, "--json"},
		{"api", "upload", "destroy-asset", "--resource-type", "image", "--public-id", testAPISecret, "--dry-run"},
		{"api", "usage", "get-usage", "--" + testAPISecret, "x", "--json"},
	} {
		got, _ := apiRun(nil, answering(404, `{"error":{"message":"no `+testAccountSecret+`"}}`), args...)
		basic := base64.StdEncoding.EncodeToString([]byte(testAccountKey + ":" + testAccountSecret))
		for _, s := range []string{testAPISecret, testAccountSecret, basic} {
			if strings.Contains(got.stdout+got.stderr, s) {
				t.Errorf("%q: a secret reached a stream: %q %q", args, got.stdout, got.stderr)
			}
		}
		if !bytes.Contains([]byte(got.stdout+got.stderr), []byte("****")) && got.code == 0 {
			t.Errorf("%q: nothing masked: %q %q", args, got.stdout, got.stderr)
		}
	}
}

// A parameter the table marks secret (download-asset's signature) is sent, and the run masks
// its value on both streams, even when the server echoes it back.
func TestAPISecretParameterMasked(t *testing.T) {
	t.Parallel()
	const sig = "sigSECRETvalue0123456789"
	to := filepath.Join(t.TempDir(), "x.jpg")
	for _, respond := range []func(*http.Request) (*http.Response, error){
		nil,
		answering(400, `{"error":{"message":"Bad signature `+sig+`"}}`),
	} {
		got, api := apiRun(nil, respond, "api", "assets", "download-asset", "--resource-type", "image",
			"--public-id", "s", "--signature", sig, "--to", to, "--dry-run", "--json")
		if len(api.requests()) != 1 || api.requests()[0].URL.Query().Get("signature") != sig {
			t.Fatalf("the signature was not sent: %d requests", len(api.requests()))
		}
		if strings.Contains(got.stdout+got.stderr, sig) {
			t.Errorf("the secret parameter reached a stream: stdout %q, stderr %q", got.stdout, got.stderr)
		}
	}
}

// test-trigger is a write: --dry-run sends nothing.
func TestAPITestTriggerIsAWrite(t *testing.T) {
	t.Parallel()
	got, _ := apiRun(nil, noRequest(t), "api", "triggers", "test-trigger", "--id", "t1", "--dry-run")
	if got.code != 0 || !strings.Contains(got.stdout, `"method":"POST"`) || got.stderr != "Dry run: Nothing sent.\n" {
		t.Errorf("exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
}

// A mistyped flag of cld itself is never sent to the API, whatever
// --allow-unknown says; nor are the signing names or (without --allow-unknown) very short
// names. A genuinely new long parameter is still warned about and sent.
func TestAPIFlagTyposNeverSent(t *testing.T) {
	t.Parallel()
	destructive := []string{"api", "assets", "delete-backup-versions", "--asset-id", "x", "--yes"}
	read := []string{"api", "usage", "get-usage"}
	signed := []string{"api", "upload", "destroy-asset", "--resource-type", "image", "--public-id", "p", "--yes"}
	cases := []struct {
		base  []string
		extra []string
		msg   string // the start of the error message
	}{
		{destructive, []string{"--dry"}, "Unknown flag --dry."},
		{destructive, []string{"--dr"}, "Unknown flag --dr."},
		{destructive, []string{"--dry-run-only"}, "Unknown flag --dry-run-only."},
		{destructive, []string{"--ye"}, "Unknown flag --ye."},
		{destructive, []string{"--n"}, "Unknown flag --n."},
		{destructive, []string{"--allow-unknown", "--dry-rn"}, "Unknown flag --dry-rn."},
		{read, []string{"--quite"}, "Unknown flag --quite."},
		{read, []string{"--josn"}, "Unknown flag --josn."},
		{read, []string{"--body", "{}"}, "--body does not apply to cld api usage get-usage."},
		{signed, []string{"--timestamp", "1"}, "--timestamp cannot be given: cld signs requests itself."},
		{signed, []string{"--allow-unknown", "--signature=abc"}, "--signature cannot be given"},
		{signed, []string{"--api_key", "k"}, "--api_key cannot be given"},
		{read, []string{"--api-secret", "s"}, "--api-secret cannot be given"},
		{read, []string{"--zz", "1"}, "Unknown parameter --zz."},
	}
	for _, c := range cases {
		args := append(append(slices.Clone(c.base), c.extra...), "--json")
		got, api := apiRun(nil, noRequest(t), args...)
		e := wantUsage(t, strings.Join(c.extra, " "), got, api)
		if msg, _ := e["message"].(string); !strings.HasPrefix(msg, c.msg) {
			t.Errorf("%q: message %q, want %q", c.extra, msg, c.msg)
		}
	}
	got, _ := apiRun(nil, noRequest(t), append(slices.Clone(destructive), "--dry", "--json")...)
	if e := errorOf(t, got.stderr); e["fix"] != "Did you mean --dry-run? Flags of cld itself are never sent to the API." {
		t.Errorf("fix %v", e["fix"])
	}
	// On a terminal too.
	rc, api := apiCtx(nil, noRequest(t))
	rc.Stdin, rc.StdinIsTerminal = strings.NewReader("send\n"), true
	if got := runWith(context.Background(), rc, append(slices.Clone(destructive), "--dry")); got.code != 2 || len(api.requests()) != 0 {
		t.Errorf("terminal: exit %d", got.code)
	}
	// A short name is sent with --allow-unknown.
	got, api = apiRun(nil, nil, append(slices.Clone(read), "--allow-unknown", "--zz", "1")...)
	if got.code != 0 || api.requests()[0].URL.Query().Get("zz") != "1" {
		t.Errorf("--zz with --allow-unknown: exit %d, stderr %q", got.code, got.stderr)
	}
	// A new long parameter is sent with a warning, and signed on a signed operation.
	got, api = apiRun(nil, nil, append(slices.Clone(read), "--brand-new-thing", "value", "--json")...)
	if got.code != 0 || api.requests()[0].URL.Query().Get("brand_new_thing") != "value" ||
		!strings.Contains(got.stderr, "Parameter brand_new_thing is not in this version's API description") {
		t.Errorf("new parameter: exit %d, stderr %q", got.code, got.stderr)
	}
	got, api = apiRun(nil, answering(200, `{}`), append(slices.Clone(signed), "--brand-new-thing", "value")...)
	r := api.requests()[0]
	if err := r.ParseForm(); got.code != 0 || err != nil {
		t.Fatalf("signed new parameter: exit %d, %v", got.code, err)
	}
	checkSignature(t, r.PostForm, map[string]string{"brand_new_thing": "value"})
}

// Path values that would address another resource are USAGE; what is kept is
// escaped.
func TestAPIPathValuesChecked(t *testing.T) {
	t.Parallel()
	bad := [][]string{
		{"folders", "delete-folder", "--yes", "--folder", ""},
		{"folders", "delete-folder", "--yes", "--folder", "  "},
		{"transformations", "delete-transformation", "--yes", "--transformation", ""},
		{"users", "delete-user", "--yes", "--user-id", ""},
		{"assets", "get-resource-by-public-id", "--resource-type", "image", "--type", "upload", "--public-id", ""},
		{"assets", "get-resource-by-public-id", "--resource-type", "image", "--type", "upload", "--public-id", "a/../b"},
		{"assets", "get-resource-by-public-id", "--resource-type", "image", "--type", "upload", "--public-id", "."},
		{"assets", "get-resource-by-public-id", "--resource-type", "image", "--type", "upload", "--public-id", "/a"},
		{"assets", "get-resource-by-public-id", "--resource-type", "image", "--type", "upload", "--public-id", "a/"},
		{"assets", "get-resource-by-public-id", "--resource-type", "image", "--type", "upload", "--public-id", "a//b"},
		{"streaming-profiles", "get-streaming-profile", "--name", ".."},
		{"upload", "destroy-asset", "--yes", "--resource-type", "image", "--public-id", ""},
		{"collections", "list-collection-assets", "--collection-id", "c", "--max-results", ""},
	}
	for _, args := range bad {
		got, api := apiRun(nil, noRequest(t), append(append([]string{"api"}, args...), "--json")...)
		if args[len(args)-2] == "--max-results" {
			wantUsage(t, strings.Join(args, " "), got, api) // an empty integer is not a number
			continue
		}
		e := wantUsage(t, strings.Join(args, " "), got, api)
		if !strings.Contains(e["message"].(string), args[len(args)-2]) {
			t.Errorf("%q: message %v does not name the flag", args, e["message"])
		}
	}
	got, _ := apiRun(nil, noRequest(t), "api", "folders", "delete-folder", "--yes", "--folder", "", "--json")
	if e := errorOf(t, got.stderr); e["fix"] != "Pass a value for --folder; an empty value would address the whole collection." {
		t.Errorf("fix %v", e["fix"])
	}
	for _, c := range []struct {
		args []string
		path string
	}{
		{[]string{"streaming-profiles", "get-streaming-profile", "--name", "a/b?c#d%e"}, "/v1_1/demo/streaming_profiles/a%2Fb%3Fc%23d%25e"},
		{[]string{"assets", "get-resource-by-public-id", "--resource-type", "image", "--type", "upload", "--public-id", "f/a?b#c%d"},
			"/v1_1/demo/resources/image/upload/f/a%3Fb%23c%25d"},
	} {
		got, api := apiRun(nil, answering(200, `{}`), append([]string{"api"}, c.args...)...)
		if got.code != 0 || api.requests()[0].URL.EscapedPath() != c.path {
			t.Errorf("%q: exit %d, path %q, want %q", c.args, got.code, api.requests()[0].URL.EscapedPath(), c.path)
		}
	}
}

// Integers and numbers are normalised, exactly.
func TestAPINumbersNormalised(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"+5": "5", "007": "7", "9007199254740993": "9007199254740993", " -3 ": "-3"} {
		got, api := apiRun(nil, answering(200, `{}`), "api", "search", "search-assets", "--max-results", in)
		body, _ := io.ReadAll(api.requests()[0].Body)
		if got.code != 0 || string(body) != `{"max_results":`+want+`}` {
			t.Errorf("--max-results %q: exit %d, body %s, stderr %q", in, got.code, body, got.stderr)
		}
	}
	for in, want := range map[string]string{"+1.50": "1.5", "1e2": "100", "0.000001": "1e-06"} {
		got, api := apiRun(nil, answering(200, `{}`), "api", "assets", "update-resource-by-public-id",
			"--resource-type", "image", "--type", "upload", "--public-id", "x", "--auto-tagging", in)
		body, _ := io.ReadAll(api.requests()[0].Body)
		if got.code != 0 || string(body) != `{"auto_tagging":`+want+`}` {
			t.Errorf("--auto-tagging %q: exit %d, body %s", in, got.code, body)
		}
	}
	for _, in := range []string{"NaN", "Inf", "-Inf", "1x"} {
		got, api := apiRun(nil, noRequest(t), "api", "assets", "update-resource-by-public-id",
			"--resource-type", "image", "--type", "upload", "--public-id", "x", "--auto-tagging", in, "--json")
		wantUsage(t, in, got, api)
	}
	got, api := apiRun(nil, noRequest(t), "api", "search", "search-assets", "--max-results", "99999999999999999999", "--json")
	wantUsage(t, "too big", got, api)
}

// Following pages stops when the service repeats a cursor or keeps sending
// empty pages with a cursor.
func TestAPIRepeatedCursorStops(t *testing.T) {
	t.Parallel()
	for name, respond := range map[string]func(*http.Request) (*http.Response, error){
		"same cursor": answering(200, `{"resources":[{"public_id":"a"}],"next_cursor":"same"}`),
		"empty pages": func(req *http.Request) (*http.Response, error) {
			return jsonResponse(req, 200, `{"resources":[],"next_cursor":"c`+req.URL.Query().Get("next_cursor")+`x"}`), nil
		},
	} {
		got, api := apiRun(nil, respond, "api", "assets", "list-images", "-q", "--quiet")
		if n := len(api.requests()); n > 2 || got.code != clierr.ExitCode(clierr.API) {
			t.Errorf("%s: %d requests, exit %d, stderr %q", name, n, got.code, got.stderr)
		}
		got, _ = apiRun(nil, respond, "api", "assets", "list-images", "--ndjson")
		if !strings.Contains(got.stderr, "The same page was returned twice.") || !strings.Contains(got.stderr, "--json to fetch one page") {
			t.Errorf("%s: stderr %q", name, got.stderr)
		}
	}
}

// After a terminal "fix", the next action has the corrected flag only.
func TestAPINextActionAfterFix(t *testing.T) {
	t.Parallel()
	rc, _ := apiCtx(nil, listPages(t))
	rc.Stdin, rc.StdinIsTerminal = strings.NewReader("fix\n"), true
	got := runWith(context.Background(), rc, []string{"api", "assets", "list-images", "--max-result", "5", "--json"})
	if got.code != 0 || !strings.Contains(got.stderr, `"command":"cld api assets list-images --max-results 5 --json --next-cursor 8c5f2b1e7d4a0f3c"`) ||
		strings.Contains(got.stderr, "max-result=") {
		t.Errorf("exit %d, stderr %q", got.code, got.stderr)
	}
}

// --body cannot carry the file of an upload.
func TestAPIBodyCannotCarryAFile(t *testing.T) {
	t.Parallel()
	got, api := apiRun(nil, noRequest(t), "api", "upload", "upload", "--resource-type", "image", "--body", `{"file":"/etc/passwd"}`, "--json")
	if e := wantUsage(t, "file in body", got, api); !strings.Contains(e["fix"].(string), "--file") {
		t.Errorf("fix %v", e["fix"])
	}
	got, _ = apiRun(nil, noRequest(t), "api", "upload", "upload", "--resource-type", "image", "--body", `{"public_id":"p"}`,
		"--file", "https://example.com/a.jpg", "--dry-run")
	if got.code != 0 || !strings.Contains(got.stdout, `"public_id":"p"`) || !strings.Contains(got.stdout, `"file":"https://example.com/a.jpg"`) {
		t.Errorf("--body with --file: exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
}

// A negative number after an unknown parameter is its value.
func TestAPIUnknownNegativeValue(t *testing.T) {
	t.Parallel()
	got, api := apiRun(nil, nil, "api", "usage", "get-usage", "--zzzzzz", "-5")
	if got.code != 0 || api.requests()[0].URL.Query().Get("zzzzzz") != "-5" {
		t.Errorf("exit %d, stderr %q", got.code, got.stderr)
	}
}

// A server echoing the signed body cannot put the signature on a stream.
func TestAPISignatureMasked(t *testing.T) {
	t.Parallel()
	var sig string
	got, _ := apiRun(nil, func(req *http.Request) (*http.Response, error) {
		_ = req.ParseForm()
		sig = req.PostForm.Get("signature")
		return jsonResponse(req, 200, `{"echo":"`+sig+`"}`), nil
	}, "api", "upload", "destroy-asset", "--resource-type", "image", "--public-id", "p", "--yes", "--json")
	if got.code != 0 || len(sig) < 40 || strings.Contains(got.stdout+got.stderr, sig) || !strings.Contains(got.stdout, "****") {
		t.Errorf("exit %d, stdout %q", got.code, got.stdout)
	}
}

// --body exists only on operations that send a body.
func TestAPIBodyFlagOnlyWithABody(t *testing.T) {
	t.Parallel()
	for args, want := range map[string]bool{"api usage get-usage --help": false, "api search search-assets --help": true} {
		got := runArgs(strings.Fields(args))
		if strings.Contains(got.stdout, "\n  --body ") != want {
			t.Errorf("%s: --body shown %v, want %v", args, !want, want)
		}
	}
}

// The public operations never get a product environment's credentials.
func TestAPIPublicOperationsAuth(t *testing.T) {
	t.Parallel()
	_, api := apiRun(map[string]string{"CLOUDINARY_ACCOUNT_URL": ""}, answering(200, `{}`), "api", "public", "get-cedar-schema")
	if r := api.requests()[0]; r.Header.Get("Authorization") != "" || r.URL.Path != "/v2/accounts/permissions/public/schema" {
		t.Errorf("no account: %s, auth %q", r.URL.Path, r.Header.Get("Authorization"))
	}
	_, api = apiRun(nil, answering(200, `{}`), "api", "public", "get-cedar-schema")
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte(testAccountKey+":"+testAccountSecret))
	if got := api.requests()[0].Header.Get("Authorization"); got != want {
		t.Errorf("with an account: auth %q", got)
	}
}

// Text mode shows the server's own message.
func TestAPIServerMessageInText(t *testing.T) {
	t.Parallel()
	got, _ := apiRun(nil, answering(400, `{"error":{"message":"Invalid value for max_results"}}`), "api", "usage", "get-usage")
	if got.code != clierr.ExitCode(clierr.API) || !strings.HasPrefix(got.stderr, "The API rejected the request (HTTP 400): Invalid value for max_results.\n") {
		t.Errorf("exit %d, stderr %q", got.code, got.stderr)
	}
}

// A positional argument to an operation that takes its values as flags: USAGE before any
// request, the fix naming the one required flag with the value given.
func TestAPIPositionalArgumentFix(t *testing.T) {
	t.Parallel()
	rc, api := offlineTest(nil)
	got := runWith(context.Background(), rc, []string{"api", "upload-presets", "get-upload-preset", "web-uploads", "--json"})
	s := wantError(t, "positional", got, clierr.Usage)
	if s.Error.Fix != "Pass the value as a flag: cld api upload-presets get-upload-preset --name web-uploads" {
		t.Errorf("fix %q", s.Error.Fix)
	}
	if n := len(api.requests()); n != 0 {
		t.Errorf("%d requests", n)
	}
}

// A global option of the old CLI after an old-grammar command: the fix moves it before.
func TestOldGrammarGlobalAfterCommandFix(t *testing.T) {
	t.Parallel()
	rc, api := offlineTest(nil)
	got := runWith(context.Background(), rc, []string{"admin", "ping", "-C", "mvbtmkjr", "--json"})
	s := wantError(t, "-C after admin ping", got, clierr.Usage)
	if s.Error.Fix != "Move it before the command: cld -C mvbtmkjr admin ping" {
		t.Errorf("fix %q", s.Error.Fix)
	}
	if n := len(api.requests()); n != 0 {
		t.Errorf("%d requests", n)
	}
	// A secret on the line reaches neither stream, in text mode and with --json.
	for _, mode := range [][]string{nil, {"--json"}} {
		rc, _ := offlineTest(nil)
		got := runWith(context.Background(), rc, append([]string{"uploader", "upload", "one.jpg", "api_secret=SUPERSECRETVALUE2", "-C", "prod"}, mode...))
		if got.code != 2 || strings.Contains(got.stdout+got.stderr, "SUPERSECRETVALUE2") ||
			!strings.Contains(got.stderr, "cld -C prod uploader upload one.jpg api_secret=<api_secret>") {
			t.Errorf("%v: exit %d, stderr %q", mode, got.code, got.stderr)
		}
	}
}
