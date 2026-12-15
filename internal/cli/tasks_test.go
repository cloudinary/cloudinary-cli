package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// sampleJPEG returns the path of testdata/assets/sample.jpg, a real 32x32 JPEG of 685 bytes,
// the file the examples and the task command tests upload. It is found from this file's
// location, as tests change the working directory.
func sampleJPEG(t *testing.T) string {
	t.Helper()
	_, here, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the test source")
	}
	return filepath.Join(filepath.Dir(here), "..", "..", "testdata", "assets", "sample.jpg")
}

// exampleDir returns a fresh directory holding the files the examples name: photo.jpg,
// video.mp4, and images/ with two JPEGs, each a copy of sampleJPEG, and urls.txt and urls.csv,
// two URLs under the template fakeBulkAnswer gives the upload mapping legacy (one per line, and
// comma-separated). Examples run with it as the working directory, so what they read is there
// and what they write is removed with it.
func exampleDir(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(sampleJPEG(t))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, name := range []string{"photo.jpg", "video.mp4", "images/a.jpg", "images/b.jpg"} {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const a, b = "https://example.com/legacy/a.jpg", "https://example.com/legacy/b.jpg"
	for name, text := range map[string]string{"urls.txt": a + "\n" + b + "\n", "urls.csv": a + "," + b} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// The task commands' contract and acceptance tests: each command through cli.Execute with
// dummy credentials and the fake API.

// taskSecretMessage is a server message that quotes the dummy secret, so every failure run also
// checks that what the server says is masked.
const taskSecretMessage = "Invalid signature; the secret " + testAPISecret + " was rejected"

// failingWith answers every API request with status and a JSON error carrying msg, and anything
// else (the delivery host) as fakeCloudinary does.
func failingWith(status int, msg string) func(*http.Request) (*http.Response, error) {
	return func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == fakeDeliveryHost {
			return fakeCloudinary(req)
		}
		return jsonResponse(req, status, fakeJSON(map[string]any{"error": map[string]any{"message": msg}})), nil
	}
}

// taskCmd is one task command in the shared checks: a successful command line, a failing one
// with the responder that makes it fail, and the code it fails with. dir is an example
// directory (exampleDir) the command lines may name files in.
type taskCmd struct {
	name     string
	ok       func(dir string) []string
	fail     func(dir string) []string
	failWith func(*http.Request) (*http.Response, error) // nil: fakeCloudinary
	failCode clierr.Code
	failData bool // the failure is a batch whose item outcomes are on stdout (PARTIAL or stopped)
	noAPI    bool // the command never sends a request
}

// taskCmds are the nine task commands.
func taskCmds(t *testing.T) []taskCmd {
	same := func(args ...string) func(string) []string { return func(string) []string { return args } }
	return []taskCmd{
		{name: "upload", ok: func(d string) []string { return []string{"upload", filepath.Join(d, "photo.jpg"), "--folder", "f"} },
			fail:     func(d string) []string { return []string{"upload", filepath.Join(d, "photo.jpg")} },
			failWith: failingWith(401, taskSecretMessage), failCode: clierr.AuthInvalid, failData: true},
		{name: "ls", ok: same("ls"), fail: same("ls"), failWith: failingWith(401, taskSecretMessage), failCode: clierr.AuthInvalid},
		{name: "get", ok: same("get", "sample"), fail: same("get", "nope"),
			failWith: failingWith(404, "Resource not found - nope "+testAPISecret), failCode: clierr.NotFound},
		{name: "url", ok: same("url", "sample", "c_fill,w_100"), fail: same("url", "sample", "--resource-type", "pdf"),
			failWith: noRequest(t), failCode: clierr.Usage, noAPI: true},
		{name: "search", ok: same("search", "cat"), fail: same("search", "cat"), failWith: failingWith(401, taskSecretMessage),
			failCode: clierr.AuthInvalid},
		{name: "tag", ok: same("tag", "add", "sale", "a", "b"), fail: same("tag", "add", "sale", "a", "b"),
			failWith: failingWith(500, taskSecretMessage), failCode: clierr.Partial, failData: true},
		{name: "mv", ok: same("mv", "a", "b"), fail: same("mv", "nope", "b"),
			failWith: failingWith(404, "Resource not found "+testAPISecret), failCode: clierr.NotFound},
		{name: "rm", ok: same("rm", "a", "b", "--yes"), fail: same("rm", "a", "b", "--yes"),
			failWith: failingWith(500, taskSecretMessage), failCode: clierr.Partial, failData: true},
		{name: "download", ok: func(d string) []string {
			return []string{"download", "sample", "--to", filepath.Join(d, "out.jpg"), "--yes"}
		},
			fail:     func(d string) []string { return []string{"download", "nope", "--to", filepath.Join(d, "missing.jpg")} },
			failWith: failingWith(404, "Resource not found "+testAPISecret), failCode: clierr.NotFound},
	}
}

// taskRun runs args offline: dummy credentials plus env, the given terminal states (stdin,
// stdout, stderr as bits 0, 1, 2), stdin (nil: a reader that fails the test if read), and
// respond (nil: fakeCloudinary). It fails the test if a dummy secret reaches either stream.
func taskRun(t *testing.T, env map[string]string, terminals int, stdin io.Reader,
	respond func(*http.Request) (*http.Response, error), args ...string) (result, *fakeAPI) {
	t.Helper()
	rc, api := offlineTest(env)
	if respond != nil {
		api.respond = respond
	}
	rc.Stdin = stdin
	if stdin == nil {
		rc.Stdin = unreadStdin{t}
	}
	rc.StdinIsTerminal, rc.StdoutIsTerminal, rc.StderrIsTerminal = terminals&1 != 0, terminals&2 != 0, terminals&4 != 0
	got := runWith(context.Background(), rc, args)
	noTaskLeak(t, fmt.Sprintf("%q", args), got)
	return got, api
}

// noTaskLeak fails the test if a dummy credential, in any escaped form, is on either stream.
func noTaskLeak(t *testing.T, where string, got result) {
	t.Helper()
	for _, v := range []string{testAPISecret, testCloudURL, testAccountSecret, testAccountURL} {
		for _, form := range secretForms(v) {
			if strings.Contains(got.stdout, form) || strings.Contains(got.stderr, form) {
				t.Errorf("%s: %q reached a stream: stdout %q, stderr %q", where, form, got.stdout, got.stderr)
			}
		}
	}
}

// TestTaskCommandsSucceedAndFail: each command succeeds in table and --json mode with a valid
// summary line, and fails with its code and exit code in text and --json mode, with stdout empty
// except for a PARTIAL batch's outcomes, and no secret on either stream.
func TestTaskCommandsSucceedAndFail(t *testing.T) {
	t.Parallel()
	checkSucceedAndFail(t, taskCmds(t), exampleDir(t))
}

// checkSucceedAndFail is TestTaskCommandsSucceedAndFail for cmds, whose command lines may name
// files in dir.
func checkSucceedAndFail(t *testing.T, cmds []taskCmd, dir string) {
	t.Helper()
	for _, c := range cmds {
		var respond func(*http.Request) (*http.Response, error)
		if c.noAPI {
			respond = noRequest(t)
		}
		got, _ := taskRun(t, nil, 0, nil, respond, c.ok(dir)...)
		if got.code != 0 || got.stdout == "" || got.stderr == "" || strings.HasPrefix(got.stderr, "{") {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want data and an outcome", c.name, got.code, got.stdout, got.stderr)
		}
		got, _ = taskRun(t, nil, 0, nil, respond, append(c.ok(dir), "--json")...)
		if got.code != 0 || !json.Valid([]byte(got.stdout)) || checkSummaryLine(strings.TrimSuffix(lastLine(got.stderr), "\n")) != nil ||
			!strings.HasPrefix(lastLine(got.stderr), `{"ok":true`) {
			t.Errorf("%s --json: exit %d, stdout %q, stderr %q", c.name, got.code, got.stdout, got.stderr)
		}

		exit := clierr.ExitCode(c.failCode)
		for _, mode := range [][]string{nil, {"--json"}, {"--quiet"}, {"--json", "--quiet"}} {
			args := append(c.fail(dir), mode...)
			got, _ := taskRun(t, nil, 0, nil, c.failWith, args...)
			where := fmt.Sprintf("%s %q", c.name, args)
			if got.code != exit {
				t.Errorf("%s: exit %d, want %d (%s); stderr %q", where, got.code, exit, c.failCode, got.stderr)
			}
			if !c.failData && got.stdout != "" {
				t.Errorf("%s: stdout %q, want empty", where, got.stdout)
			}
			if c.failData && got.stdout == "" {
				t.Errorf("%s: no item outcomes on stdout", where)
			}
			switch {
			case slices.Equal(mode, []string{"--json"}):
				s, err := lastSummary(got.stderr, !c.failData)
				if err != nil || s.Error.Code != string(c.failCode) || s.Error.ExitCode != exit || s.Error.Fix == "" {
					t.Errorf("%s: summary %+v (%v)", where, s.Error, err)
				}
			case mode == nil:
				if !strings.Contains(got.stderr, "\nCode: "+string(c.failCode)+"\nFix: ") {
					t.Errorf("%s: stderr %q lacks the code and a fix", where, got.stderr)
				}
			}
		}
	}
}

// TestTaskCommandsStdoutIdentity: each command's stdout is byte-identical in every terminal
// state and environment, and its stderr does not change with the terminal state, in each
// output mode. `cld url` prints only the URL by default, as -q does.
func TestTaskCommandsStdoutIdentity(t *testing.T) {
	t.Parallel()
	checkStdoutIdentity(t, taskCmds(t), exampleDir(t))
	// `cld url` keeps the old CLI's output: the URL alone, exactly what -q prints.
	const want = "https://res.cloudinary.com/demo/image/upload/c_fill,w_100/sample\n"
	for _, mode := range [][]string{nil, {"-q"}, {"--quiet"}} {
		got, _ := taskRun(t, nil, 0, nil, noRequest(t), append([]string{"url", "sample", "c_fill,w_100"}, mode...)...)
		if got.code != 0 || got.stdout != want {
			t.Errorf("url %q: exit %d, stdout %q, want %q", mode, got.code, got.stdout, want)
		}
	}
	got, _ := taskRun(t, nil, 0, nil, noRequest(t), "url", "sample", "c_fill,w_100", "--json")
	check(t, "url --json", got, result{stdout: `{"public_id":"sample","url":"` + strings.TrimSuffix(want, "\n") + `"}` + "\n",
		stderr: `{"ok":true}` + "\n"})
	got, _ = taskRun(t, nil, 0, nil, noRequest(t), "url", "sample", "--fields", "public_id")
	check(t, "url --fields", got, result{stdout: "public_id: sample\n",
		stderr: "Built the URL for sample; no request was made, so the asset was not checked.\n"})
}

// checkStdoutIdentity is the shared part of TestTaskCommandsStdoutIdentity for cmds, whose
// command lines may name files in dir.
func checkStdoutIdentity(t *testing.T, cmds []taskCmd, dir string) {
	t.Helper()
	for _, c := range cmds {
		for _, mode := range [][]string{nil, {"--json"}, {"--ndjson"}, {"-q"}, {"-0"}, {"--jq", "."}} {
			args := append(c.ok(dir), mode...)
			var want string
			for _, e := range contractEnvs {
				var stderrRef string
				for terminals := 0; terminals < 8; terminals++ {
					styled, _ := taskRun(t, e.env, terminals, nil, nil, args...)
					where := fmt.Sprintf("%q, env %s, terminals %03b", args, e.name, terminals)
					if styled.code != 0 || styled.stdout == "" {
						t.Errorf("%s: exit %d, stdout %q, stderr %q", where, styled.code, styled.stdout, styled.stderr)
						continue
					}
					// Stdout is the first run's byte for byte wherever the promise is exact (not a
					// terminal, CI, NO_COLOR, TERM=dumb, a machine mode); on a terminal where
					// styling is allowed (decided from the environment here) only the escapes may
					// differ: tests read no terminal width, so nothing is shortened.
					if want == "" {
						want = styled.stdout
					} else {
						checkExactOrStyled(t, where, "stdout", styled.stdout, want, styleAllowed(e.env, terminals&2 != 0), machineMode(mode))
					}
					// Stderr is the piped run's byte for byte, except on a stderr terminal where
					// styling is allowed and the run is not --json: there the live progress line
					// replaces the progress lines and leaves nothing behind (live_test.go).
					jsonOn := slices.Contains(mode, "--json") || slices.Contains(mode, "--jq")
					switch {
					case terminals == 0:
						stderrRef = styled.stderr
					case !styleAllowed(e.env, terminals&4 != 0) || jsonOn:
						if styled.stderr != stderrRef {
							t.Errorf("%s: stderr is not exact\n got %q\nwant %q", where, styled.stderr, stderrRef)
						}
					case asPiped(t, styled).stderr != withoutProgress(stderrRef):
						t.Errorf("%s: stderr on a terminal leaves other text than piped\n got %q\nwant %q", where, styled.stderr, stderrRef)
					}
				}
			}
		}
	}
}

// TestTaskCommandsNonInteractive: in every non-interactive condition each command runs to the
// end without reading stdin or prompting.
func TestTaskCommandsNonInteractive(t *testing.T) {
	t.Parallel()
	checkNonInteractive(t, taskCmds(t), exampleDir(t))
}

// checkNonInteractive is TestTaskCommandsNonInteractive for cmds, whose command lines may name
// files in dir.
func checkNonInteractive(t *testing.T, cmds []taskCmd, dir string) {
	t.Helper()
	for _, c := range cmds {
		for _, cond := range nonInteractiveConditions() {
			terminals := 0
			if cond.terminal {
				terminals = 7
			}
			args := append(c.ok(dir), cond.flags...)
			got, _ := taskRun(t, cond.env, terminals, nil, nil, args...)
			if got.code != 0 || got.stdout == "" {
				t.Errorf("%s, %q: exit %d, stdout %q, stderr %q", cond.name, args, got.code, got.stdout, got.stderr)
			}
		}
	}
}

// TestTaskCommandsCheckFieldsFirst: --fields with a name a command does not declare is USAGE
// before any request.
func TestTaskCommandsCheckFieldsFirst(t *testing.T) {
	t.Parallel()
	checkFieldsFirst(t, taskCmds(t), exampleDir(t))
}

// checkFieldsFirst is TestTaskCommandsCheckFieldsFirst for cmds, whose command lines may name
// files in dir.
func checkFieldsFirst(t *testing.T, cmds []taskCmd, dir string) {
	t.Helper()
	for _, c := range cmds {
		for _, extra := range [][]string{{"--fields", "nope"}, {"--fields", "nope", "--json"}} {
			args := append(c.ok(dir), extra...)
			got, api := taskRun(t, nil, 0, nil, nil, args...)
			if got.code != 2 || got.stdout != "" || !strings.Contains(got.stderr, `Unknown field \"nope\"`) &&
				!strings.Contains(got.stderr, `Unknown field "nope"`) {
				t.Errorf("%q: exit %d, stdout %q, stderr %q", args, got.code, got.stdout, got.stderr)
			}
			if n := len(api.requests()); n != 0 {
				t.Errorf("%q: %d requests, want none", args, n)
			}
		}
	}
}

// TestTaskCommandsNeedYes: what removes or replaces something needs --yes off a terminal: each
// non-interactive run without it is USAGE naming --yes, and sends nothing but download's read of
// the asset's details.
func TestTaskCommandsNeedYes(t *testing.T) {
	t.Parallel()
	dir := exampleDir(t)
	existing := filepath.Join(dir, "existing.jpg")
	if err := os.WriteFile(existing, []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"rm", "a"},
		{"rm", "a", "b", "--resource-type", "video"},
		{"mv", "a", "b", "--overwrite"},
		{"upload", filepath.Join(dir, "photo.jpg"), "--overwrite"},
		{"download", "sample", "--to", existing},
	} {
		for _, cond := range nonInteractiveConditions() {
			for _, jsonOn := range []bool{false, true} {
				terminals := 0
				if cond.terminal {
					terminals = 7
				}
				run := append(slices.Clone(args), cond.flags...)
				if jsonOn {
					run = append(run, "--json")
				}
				got, api := taskRun(t, cond.env, terminals, nil, nil, run...)
				where := fmt.Sprintf("%s, %q", cond.name, run)
				if got.code != 2 || got.stdout != "" || !strings.Contains(got.stderr, "--yes") {
					t.Errorf("%s: exit %d, stdout %q, stderr %q; want USAGE naming --yes", where, got.code, got.stdout, got.stderr)
				}
				if jsonOn {
					if s, err := lastSummary(got.stderr, true); err != nil || s.Error.Code != "USAGE" || !strings.Contains(s.Error.Fix, "--yes") {
						t.Errorf("%s: summary %v", where, err)
					}
				}
				reqs := api.requests()
				if args[0] == "download" && len(reqs) == 1 && reqs[0].Method == http.MethodGet &&
					strings.HasPrefix(reqs[0].URL.Path, "/v1_1/demo/resources/image/upload/") {
					// download reads the asset's details first: a file that already holds the
					// asset's bytes (same MD5 as its etag) is not replaced, so nothing is asked.
					continue
				}
				if n := len(reqs); n != 0 {
					t.Errorf("%s: %d requests, want none", where, n)
				}
			}
		}
	}
	if data, _ := os.ReadFile(existing); string(data) != "keep me" {
		t.Errorf("the existing file was changed: %q", data)
	}
	// IDs on stdin need --yes even on a terminal: the answer cannot come from that stdin.
	got, api := taskRun(t, nil, 7, strings.NewReader("a\n"), nil, "rm", "-")
	if got.code != 2 || !strings.Contains(got.stderr, "--yes") || len(api.requests()) != 0 {
		t.Errorf("rm - on a terminal: exit %d, stderr %q, %d requests", got.code, got.stderr, len(api.requests()))
	}
}

// TestTaskCommandsArgs: a missing or extra positional argument is USAGE with its own fix that
// shows the usage line, before any request.
func TestTaskCommandsArgs(t *testing.T) {
	t.Parallel()
	cases := []struct {
		args       []string
		msg, usage string
	}{
		{[]string{"upload"}, "cld upload is missing <path>.", "cld upload <path>... [flags]"},
		{[]string{"get"}, "cld get is missing <public_id>.", "cld get <public_id> [flags]"},
		{[]string{"get", "a", "b"}, "cld get takes at most 1 argument; got 2.", "cld get <public_id> [flags]"},
		{[]string{"ls", "a", "b"}, "cld ls takes at most 1 argument; got 2.", "cld ls [folder] [flags]"},
		{[]string{"url"}, "cld url is missing <public_id>.", "cld url <public_id> [transformation] [flags]"},
		{[]string{"url", "a", "b", "c"}, "cld url takes at most 2 arguments; got 3.", "cld url <public_id> [transformation] [flags]"},
		{[]string{"tag", "add"}, "cld tag is missing <tag> <public_id>.", "cld tag add|rm <tag> <public_id>... | - [flags]"},
		{[]string{"tag"}, "cld tag is missing add|rm <tag> <public_id>.", "cld tag add|rm <tag> <public_id>... | - [flags]"},
		{[]string{"rm"}, "cld rm is missing <public_id>.", "cld rm <public_id>... | - [flags]"},
		{[]string{"download"}, "cld download is missing <public_id>.", "cld download <public_id> [flags]"},
		{[]string{"mv", "--folder", "f"}, "cld mv is missing <public_id>.", ""},
	}
	for _, c := range cases {
		got, api := taskRun(t, nil, 0, nil, nil, append(c.args, "--json")...)
		s, err := lastSummary(got.stderr, true)
		if err != nil || got.code != 2 || s.Error.Code != "USAGE" || s.Error.Message != c.msg ||
			!strings.Contains(s.Error.Fix, "Usage: "+c.usage) || len(api.requests()) != 0 {
			t.Errorf("%q: exit %d, stderr %q (%v)", c.args, got.code, got.stderr, err)
		}
	}
	// mv without --folder takes exactly two.
	for _, args := range [][]string{{"mv", "a"}, {"mv", "a", "b", "c"}} {
		got, api := taskRun(t, nil, 0, nil, nil, args...)
		if got.code != 2 || !strings.Contains(got.stderr, "\nFix: Pass two public IDs") || len(api.requests()) != 0 {
			t.Errorf("%q: exit %d, stderr %q", args, got.code, got.stderr)
		}
	}
	// The old `cld upload <file> key=value` runs as `cld uploader upload` (compat_test.go). An
	// argument with "=" that is not an old parameter name (9x=1) is still USAGE from cld upload,
	// pointing at --param and cld uploader.
	dir := exampleDir(t)
	got, api := taskRun(t, nil, 0, nil, nil, "upload", filepath.Join(dir, "photo.jpg"), "9x=1")
	check(t, "upload k=v", got, result{code: 2, stderr: "Old-style key=value parameters are not supported by cld upload yet.\n" +
		"Code: USAGE\nFix: Pass --param key=value, or use: cld uploader upload <file> key=value\n"})
	if len(api.requests()) != 0 {
		t.Errorf("upload k=v: %d requests", len(api.requests()))
	}
}

// paramsOf returns the parameters the fake API saw in req (query and body).
func paramsOf(req *http.Request) map[string][]string {
	p, _ := fakeParams(req)
	return p
}

// TestUS3Upload: each file is uploaded and listed as a record, and the outcome says how many
// went where (acceptance scenario 1); a batch with a failed file lists every file's outcome
// and is PARTIAL, exit 11 (scenario 3).
func TestUS3Upload(t *testing.T) {
	t.Parallel()
	dir := exampleDir(t)
	photo, a := filepath.Join(dir, "photo.jpg"), filepath.Join(dir, "images", "a.jpg")
	got, api := taskRun(t, nil, 0, nil, nil, "upload", photo, a, "--folder", "f", "-t", "x", "--json")
	var recs []map[string]any
	if err := json.Unmarshal([]byte(got.stdout), &recs); err != nil || got.code != 0 || len(recs) != 2 ||
		recs[0]["public_id"] != "f/photo" || recs[1]["public_id"] != "f/a" || recs[0]["existing"] != false || recs[0]["file"] != photo {
		t.Fatalf("exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
	reqs := api.requests()
	if len(reqs) != 2 || reqs[0].Method != http.MethodPost || reqs[0].URL.Path != "/v1_1/demo/auto/upload" {
		t.Fatalf("requests %v", reqs)
	}
	p := paramsOf(reqs[0])
	for k, want := range map[string]string{"folder": "f", "tags": "x", "use_filename": "1", "unique_filename": "0", "overwrite": "0"} {
		if v := p[k]; len(v) != 1 || v[0] != want {
			t.Errorf("upload parameter %s = %q, want %q", k, v, want)
		}
	}
	got, _ = taskRun(t, nil, 0, nil, nil, "upload", photo, a, "--folder", "f", "-q")
	if got.code != 0 || got.stdout != "f/photo\nf/a\n" || !strings.Contains(got.stderr, "\nUploaded 2 files to f in demo.\nNext: cld url f/photo") {
		t.Errorf("upload -q: exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}

	failA := func(req *http.Request) (*http.Response, error) {
		if _, file := fakeParams(req); file == "a.jpg" {
			return jsonResponse(req, 400, `{"error":{"message":"Invalid image file"}}`), nil
		}
		return fakeCloudinary(req)
	}
	got, _ = taskRun(t, nil, 0, nil, failA, "upload", photo, a, "--json")
	var items []map[string]any
	_ = json.Unmarshal([]byte(got.stdout), &items)
	if got.code != 11 || len(items) != 2 || items[0]["ok"] != true || items[1]["ok"] != false {
		t.Fatalf("partial: exit %d, stdout %q", got.code, got.stdout)
	}
	if e, _ := items[1]["error"].(map[string]any); e["code"] != "API" || e["message"] != "The API rejected the request (HTTP 400): Invalid image file." {
		t.Errorf("failed item error %v", items[1]["error"])
	}
	if s, err := lastSummary(got.stderr, false); err != nil || s.Error.Code != "PARTIAL" || s.Items == nil || s.Items.Failed != 1 {
		t.Errorf("partial summary %v", err)
	}
}

// TestUS3List: one page with a next action saying how to get more (scenario 4); with -q every
// page of IDs streams.
func TestUS3List(t *testing.T) {
	t.Parallel()
	got, api := taskRun(t, nil, 0, nil, nil, "ls", "--json")
	s := summaryOfRun(t, got.stderr)
	actions := fmt.Sprint(s["next_actions"])
	if got.code != 0 || len(api.requests()) != 1 || !strings.Contains(actions, "cld ls --next-cursor "+fakeCursor) {
		t.Errorf("ls --json: exit %d, %d requests, next actions %s", got.code, len(api.requests()), actions)
	}
	got, _ = taskRun(t, nil, 0, nil, nil, "ls")
	if !strings.Contains(got.stdout, "sample") || strings.Contains(got.stdout, "banner") || !strings.Contains(got.stderr, "--next-cursor") {
		t.Errorf("ls: stdout %q, stderr %q", got.stdout, got.stderr)
	}
	got, api = taskRun(t, nil, 0, nil, nil, "ls", "-q")
	if got.code != 0 || got.stdout != "sample\nshoe\nbanner\n" || len(api.requests()) != 2 {
		t.Errorf("ls -q: exit %d, stdout %q, %d requests", got.code, got.stdout, len(api.requests()))
	}
	got, api = taskRun(t, nil, 0, nil, nil, "ls", "f", "-0")
	if got.code != 0 || got.stdout != "f/sample\x00f/shoe\x00f/banner\x00" || paramsOf(api.requests()[0])["asset_folder"][0] != "f" {
		t.Errorf("ls f -0: exit %d, stdout %q", got.code, got.stdout)
	}
}

// TestUS3GetAndURL: get shows an asset, an unknown one is NOT_FOUND (exit 4) with a fix that
// suggests cld ls (scenario 5); url prints the URL with no request (scenario 6).
func TestUS3GetAndURL(t *testing.T) {
	t.Parallel()
	got, _ := taskRun(t, nil, 0, nil, nil, "get", "folder/sample", "--fields", "public_id,format", "--json")
	check(t, "get", got, result{stdout: `{"public_id":"folder/sample","format":"jpg"}` + "\n",
		stderr: `{"ok":true,"next_actions":[{"command":"cld url folder/sample","kind":"run","description":"Build the asset's delivery URL."}]}` + "\n"})
	got, _ = taskRun(t, nil, 0, nil, failingWith(404, "Resource not found - nope"), "get", "nope", "--json")
	s, err := lastSummary(got.stderr, true)
	if err != nil || got.code != 4 || s.Error.Code != "NOT_FOUND" || !strings.Contains(s.Error.Fix, "cld ls") ||
		s.Error.APIMessage == nil || *s.Error.APIMessage != "Resource not found - nope" {
		t.Errorf("get unknown: exit %d, stderr %q (%v)", got.code, got.stderr, err)
	}
	got, _ = taskRun(t, nil, 0, nil, noRequest(t), "url", "f/sample", "c_fill,w_100", "--sign")
	if got.code != 0 || !strings.HasPrefix(got.stdout, "https://res.cloudinary.com/demo/image/upload/s--") ||
		!strings.HasSuffix(got.stdout, "--/c_fill,w_100/v1/f/sample\n") {
		t.Errorf("url --sign: exit %d, stdout %q", got.code, got.stdout)
	}
}

// TestUS3SearchOldFlags: the flags the old cld search accepted still work (scenario 7):
// -fi, -ff, the two-value -s, -n and -c.
func TestUS3SearchOldFlags(t *testing.T) {
	t.Parallel()
	got, api := taskRun(t, nil, 0, nil, nil, "search", "cat", "-fi", "tags", "-ff", "public_id", "-s", "public_id", "asc",
		"-n", "5", "-c", "CUR", "--json")
	if got.code != 0 || len(api.requests()) != 1 {
		t.Fatalf("exit %d, stderr %q", got.code, got.stderr)
	}
	body, _ := io.ReadAll(api.requests()[0].Body)
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["expression"] != "cat" || fmt.Sprint(doc["fields"]) != "[tags]" || fmt.Sprint(doc["sort_by"]) != "[map[public_id:asc]]" ||
		fmt.Sprint(doc["max_results"]) != "5" || doc["next_cursor"] != "CUR" {
		t.Errorf("request body %s", body)
	}
	var recs []map[string]any
	if err := json.Unmarshal([]byte(got.stdout), &recs); err != nil || len(recs) != 2 || len(recs[0]) != 1 || recs[0]["public_id"] != "sample" {
		t.Errorf("-ff public_id: stdout %q", got.stdout)
	}
}

// TestUS3Stdin: rm -, tag add t - and mv - --folder f read IDs from stdin, one per line or
// NUL-separated, and list each one's outcome (scenario 8); rm --dry-run lists and removes
// nothing (scenario 9).
func TestUS3Stdin(t *testing.T) {
	t.Parallel()
	for _, in := range []string{"a\nb c\n", "a\x00b c\x00"} {
		got, api := taskRun(t, nil, 0, strings.NewReader(in), nil, "rm", "-", "--yes", "--json")
		reqs := api.requests()
		if got.code != 0 || len(reqs) != 1 || reqs[0].Method != http.MethodDelete ||
			!slices.Equal(paramsOf(reqs[0])["public_ids"], []string{"a", "b c"}) {
			t.Errorf("rm - %q: exit %d, stderr %q", in, got.code, got.stderr)
		}
		if !strings.Contains(got.stdout, `{"id":"a","ok":true,"error":null,"result":"removed"}`) ||
			!strings.Contains(got.stdout, `{"id":"b c","ok":true,"error":null,"result":"removed"}`) {
			t.Errorf("rm - %q: stdout %q", in, got.stdout)
		}

		got, api = taskRun(t, nil, 0, strings.NewReader(in), nil, "tag", "add", "t", "-", "--json")
		reqs = api.requests()
		if got.code != 0 || len(reqs) != 1 || reqs[0].URL.Path != "/v1_1/demo/image/tags" ||
			!slices.Equal(paramsOf(reqs[0])["public_ids"], []string{"a", "b c"}) || paramsOf(reqs[0])["tag"][0] != "t" ||
			strings.Count(got.stdout, `"result":"added"`) != 2 {
			t.Errorf("tag add t - %q: exit %d, stdout %q", in, got.code, got.stdout)
		}

		got, api = taskRun(t, nil, 0, strings.NewReader(in), nil, "mv", "-", "--folder", "f", "--json")
		reqs = api.requests()
		if got.code != 0 || len(reqs) != 2 || reqs[1].URL.EscapedPath() != "/v1_1/demo/resources/image/upload/b%20c" ||
			paramsOf(reqs[1])["asset_folder"][0] != "f" || strings.Count(got.stdout, `"result":"moved","to":"f"`) != 2 {
			t.Errorf("mv - --folder f %q: exit %d, stdout %q", in, got.code, got.stdout)
		}
	}
	// A dry run writes nothing. Without --resource-type and --type it reads which IDs exist: the
	// listing by public IDs where the removal looks, then elsewhere for the IDs not found there,
	// each with max_results; with both given it sends nothing.
	got, api := taskRun(t, nil, 0, nil, nil, "rm", "a", "nothing-b", "--dry-run")
	var places []string
	for i, r := range api.requests() {
		q := r.URL.Query()
		want := []string{"nothing-b"}
		if i == 0 {
			want = []string{"a", "nothing-b"}
		}
		if r.Method != http.MethodGet || !slices.Equal(q["public_ids[]"], want) || q.Get("max_results") != strconv.Itoa(len(want)) {
			t.Errorf("rm --dry-run sent %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
		}
		places = append(places, strings.TrimPrefix(r.URL.Path, "/v1_1/demo/resources/")+"?type="+q.Get("type"))
	}
	// Where the removal looks (image, upload), then each resource type with every delivery
	// type, the other resource types first.
	want := []string{"image?type=upload", "video?type=", "raw?type=", "image?type="}
	if !slices.Equal(places, want) {
		t.Errorf("rm --dry-run read %q, want %q", places, want)
	}
	if got.code != 0 || !strings.Contains(got.stdout, "a          true         would remove") ||
		!strings.Contains(got.stdout, "nothing-b  true         already gone") {
		t.Errorf("rm --dry-run: exit %d, %d requests, stdout %q", got.code, len(api.requests()), got.stdout)
	}
	got, api = taskRun(t, nil, 0, nil, nil, "rm", "a", "b", "--dry-run", "--resource-type", "image", "--type", "upload")
	if got.code != 0 || len(api.requests()) != 0 || strings.Count(got.stdout, "would remove") != 2 {
		t.Errorf("rm --dry-run --resource-type image --type upload: exit %d, %d requests, stdout %q", got.code, len(api.requests()), got.stdout)
	}
}

// TestUS3Download: the file is saved and the outcome names the path; an existing file is not
// replaced without --yes (scenario 10).
func TestUS3Download(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	got, api := taskRun(t, nil, 0, nil, nil, "download", "sample", "--to", dir)
	dest := filepath.Join(dir, "sample.jpg")
	data, err := os.ReadFile(dest)
	if got.code != 0 || err != nil || string(data) != fakeStored || len(api.requests()) != 2 ||
		!strings.Contains(got.stderr, "Saved sample to "+dest) {
		t.Fatalf("exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
	// The stored original comes from the signed download endpoint; the signature is never shown.
	q := api.requests()[1].URL.Query()
	if p := api.requests()[1].URL.Path; p != "/v1_1/demo/image/download" || q.Get("public_id") != "sample" ||
		q.Get("format") != "jpg" || q.Get("type") != "upload" || q.Get("signature") == "" {
		t.Errorf("download request %s", api.requests()[1].URL)
	}
	sig := q.Get("signature")
	for _, args := range [][]string{{"--dry-run"}, {"--json"}, {"--quiet"}} {
		failing := func(req *http.Request) (*http.Response, error) {
			if strings.HasSuffix(req.URL.Path, "/download") {
				return jsonResponse(req, 500, `{"error":{"message":"failed at `+req.URL.String()+`"}}`), nil
			}
			return fakeCloudinary(req)
		}
		run := append([]string{"download", "sample", "--to", filepath.Join(t.TempDir(), "x.jpg")}, args...)
		got, _ := taskRun(t, nil, 0, nil, failing, run...)
		if strings.Contains(got.stdout+got.stderr, sig) || strings.Contains(got.stdout+got.stderr, "signature=") {
			t.Errorf("%q: the signed address reached a stream: stdout %q, stderr %q", run, got.stdout, got.stderr)
		}
	}
	got, api = taskRun(t, nil, 0, nil, nil, "download", "sample", "--to", dir, "--json")
	if got.code != 2 || !strings.Contains(got.stderr, "--yes") || len(api.requests()) != 1 {
		t.Errorf("replace without --yes: exit %d, stderr %q, %d requests", got.code, got.stderr, len(api.requests()))
	}
}

// TestUS3ReachableFromHelp: starting from root help, the commands needed to upload a
// file and get its delivery URL are listed, and each one's help shows an example of it.
func TestUS3ReachableFromHelp(t *testing.T) {
	t.Parallel()
	root := runArgs(nil)
	names := helpNames(root.stdout)
	for _, name := range []string{"upload", "url"} {
		if !slices.Contains(names, name) {
			t.Errorf("root help does not list %s: %q", name, names)
			continue
		}
		help := runArgs([]string{name, "--help"})
		examples := helpSection(help.stdout, "Examples")
		if help.code != 0 || len(examples) == 0 || !strings.HasPrefix(examples[0], "cld "+name+" ") {
			t.Errorf("cld %s --help: exit %d, examples %q", name, help.code, examples)
		}
	}
}

// TestSearchURLPrintsBare: `cld search ... -u` and `-d` print only the URL by default, as -q
// does and as the old CLI did, the same in every terminal state and environment; --json and
// --fields are as usual (Result.IDDefault).
func TestSearchURLPrintsBare(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"search", "tags:x", "-u"}, {"search", "-d"}} {
		q, _ := taskRun(t, nil, 0, nil, noRequest(t), append(args, "-q")...)
		if q.code != 0 || !strings.HasPrefix(q.stdout, "http") || strings.Count(q.stdout, "\n") != 1 {
			t.Fatalf("%q -q: exit %d, stdout %q", args, q.code, q.stdout)
		}
		for _, e := range contractEnvs {
			for terminals := 0; terminals < 8; terminals++ {
				got, _ := taskRun(t, e.env, terminals, nil, noRequest(t), args...)
				if got.code != 0 || got.stdout != q.stdout {
					t.Errorf("%q, env %s, terminals %03b: exit %d, stdout %q, want %q", args, e.name, terminals, got.code, got.stdout, q.stdout)
				}
			}
		}
		url := strings.TrimSuffix(q.stdout, "\n")
		got, _ := taskRun(t, nil, 0, nil, noRequest(t), append(args, "--json")...)
		if got.stdout != `{"url":"`+url+`"}`+"\n" {
			t.Errorf("%q --json: stdout %q", args, got.stdout)
		}
		got, _ = taskRun(t, nil, 0, nil, noRequest(t), append(args, "--fields", "url")...)
		if got.stdout != "url: "+url+"\n" {
			t.Errorf("%q --fields url: stdout %q", args, got.stdout)
		}
	}
	// A search that returns assets still prints its table by default.
	got, _ := taskRun(t, nil, 0, nil, nil, "search", "cat")
	if !strings.HasPrefix(got.stdout, "PUBLIC_ID") {
		t.Errorf("search table: %q", got.stdout)
	}
}

// TestTaskCommandsEmptyPipe: - with nothing on stdin is a successful no-op for rm, tag and
// mv --folder (an empty listing piped in), with no request and no question; IDs given as
// arguments must still be there.
func TestTaskCommandsEmptyPipe(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"rm", "-", "--yes"}, {"tag", "add", "t", "-"}, {"mv", "-", "--folder", "f"}} {
		for _, in := range []string{"", "\n"} {
			got, api := taskRun(t, nil, 0, strings.NewReader(in), nil, args...)
			if got.code != 0 || got.stdout != "" || !strings.Contains(got.stderr, "No IDs on stdin; nothing to do.") || len(api.requests()) != 0 {
				t.Errorf("%q, stdin %q: exit %d, stdout %q, stderr %q, %d requests", args, in, got.code, got.stdout, got.stderr, len(api.requests()))
			}
			got, _ = taskRun(t, nil, 0, strings.NewReader(in), nil, append(args, "--json")...)
			if got.code != 0 || got.stdout != "[]\n" || !strings.HasPrefix(got.stderr, `{"ok":true,"items":{"total":0,"succeeded":0,"failed":0}`) {
				t.Errorf("%q --json, stdin %q: exit %d, stdout %q, stderr %q", args, in, got.code, got.stdout, got.stderr)
			}
		}
	}
	for _, args := range [][]string{{"rm", "", "--yes"}, {"tag", "add", "t", ""}, {"mv", "", "--folder", "f"}} {
		if got, api := taskRun(t, nil, 0, nil, nil, args...); got.code != 2 || len(api.requests()) != 0 {
			t.Errorf("%q: exit %d, stderr %q", args, got.code, got.stderr)
		}
	}
}
