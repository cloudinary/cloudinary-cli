package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// The bulk commands through cli.Execute with dummy credentials and the fake API.

// A dummy second product environment, clone's target. None of it is real; the secret is long
// enough to be masked.
const (
	testTargetKey    = "555566667777888"
	testTargetSecret = "targetSECRETtargetSECRET0001"
	testTargetCloud  = "staging-cloud"
	testTargetURL    = "cloudinary://" + testTargetKey + ":" + testTargetSecret + "@" + testTargetCloud
	// testTargetName is the saved configuration the examples name as clone's target.
	testTargetName = "staging"
)

// withExampleHome returns env (nil is empty) plus CLOUDINARY_HOME set to a fresh directory whose
// config.json saves testTargetName as testTargetURL, so the examples of cld clone find their
// target. The file is the old CLI's, which cld reads and never writes.
func withExampleHome(t *testing.T, env map[string]string) map[string]string {
	t.Helper()
	home := t.TempDir()
	data := `{"` + testTargetName + `": "` + testTargetURL + `"}`
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	out := maps.Clone(env)
	if out == nil {
		out = map[string]string{}
	}
	out["CLOUDINARY_HOME"] = home
	return out
}

// bulkCmds are the bulk commands, for the checks the task commands share (tasks_test.go).
// clone's target is an address on the command line, so every run also checks it is masked.
// sync and upload_dir run on one worker here: their progress lines name each file, and with
// several workers their order on stderr follows timing (the order on stdout never does;
// TestBulkPartial and TestBulkOldFlags run them on several). sync pushes with -K: the fake
// Cloudinary folder holds one asset that is not local (fakeSyncAsset).
func bulkCmds() []taskCmd {
	return []taskCmd{
		{name: "sync", ok: func(d string) []string {
			return []string{"sync", filepath.Join(d, "images"), "products", "--push", "-K", "-w", "1"}
		},
			fail: func(d string) []string {
				return []string{"sync", filepath.Join(d, "images"), "products", "--push", "-K"}
			},
			failWith: failingWith(401, taskSecretMessage), failCode: clierr.AuthInvalid},
		{name: "upload_dir", ok: func(d string) []string {
			return []string{"upload_dir", filepath.Join(d, "images"), "-f", "products", "-w", "1"}
		},
			fail:     func(d string) []string { return []string{"upload_dir", filepath.Join(d, "images")} },
			failWith: failingWith(401, taskSecretMessage), failCode: clierr.AuthInvalid},
		{name: "clone", ok: func(string) []string { return []string{"clone", testTargetURL, "-F"} },
			fail:     func(string) []string { return []string{"clone", testTargetURL, "-F"} },
			failWith: failingWith(401, taskSecretMessage+" "+testTargetSecret), failCode: clierr.AuthInvalid},
		{name: "regen_derived", ok: func(string) []string { return []string{"regen_derived", "t_thumb", "-F"} },
			fail:     func(string) []string { return []string{"regen_derived", "t_nope", "-F"} },
			failWith: failingWith(404, "Transformation t_nope not found "+testAPISecret), failCode: clierr.NotFound},
		{name: "migrate", ok: func(d string) []string { return []string{"migrate", "legacy", filepath.Join(d, "urls.txt")} },
			fail:     func(d string) []string { return []string{"migrate", "nope", filepath.Join(d, "urls.txt")} },
			failWith: failingWith(404, "Not found "+testAPISecret), failCode: clierr.NotFound},
		{name: "search_folders", ok: func(string) []string { return []string{"search_folders", "name:x"} },
			fail:     func(string) []string { return []string{"search_folders", "name:x"} },
			failWith: failingWith(401, taskSecretMessage), failCode: clierr.AuthInvalid},
	}
}

// noTargetLeak fails the test if clone's dummy target address or its secret, in any escaped
// form, is on either stream.
func noTargetLeak(t *testing.T, where string, got result) {
	t.Helper()
	for _, v := range []string{testTargetURL, testTargetSecret} {
		for _, form := range secretForms(v) {
			if strings.Contains(got.stdout, form) || strings.Contains(got.stderr, form) {
				t.Errorf("%s: %q reached a stream: stdout %q, stderr %q", where, form, got.stdout, got.stderr)
			}
		}
	}
}

// bulkRun is taskRun that also checks clone's target secret is on neither stream.
func bulkRun(t *testing.T, env map[string]string, terminals int, stdin io.Reader,
	respond func(*http.Request) (*http.Response, error), args ...string) (result, *fakeAPI) {
	t.Helper()
	got, api := taskRun(t, env, terminals, stdin, respond, args...)
	noTargetLeak(t, fmt.Sprintf("%q", args), got)
	return got, api
}

// isWrite reports whether req changes something: an upload, an explicit call, a deletion, or
// a delivery request (migrate's HEAD has Cloudinary fetch and store the asset).
func isWrite(req *http.Request) bool {
	p := req.URL.Path
	switch req.Method {
	case http.MethodDelete, http.MethodHead:
		return true
	case http.MethodPost:
		return strings.HasSuffix(p, "/upload") || strings.HasSuffix(p, "/explicit")
	}
	return false
}

// writes counts the requests api saw that change something.
func writes(api *fakeAPI) int {
	n := 0
	for _, r := range api.requests() {
		if isWrite(r) {
			n++
		}
	}
	return n
}

// items parses a batch's item outcomes from stdout (--json).
func items(t *testing.T, stdout string) []map[string]any {
	t.Helper()
	var out []map[string]any
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("stdout is not a JSON array: %v: %q", err, stdout)
	}
	return out
}

// oks is the ok field of each item.
func oks(list []map[string]any) []bool {
	out := make([]bool, len(list))
	for i, it := range list {
		out[i], _ = it["ok"].(bool)
	}
	return out
}

func TestBulkCommandsSucceedAndFail(t *testing.T) {
	t.Parallel()
	checkSucceedAndFail(t, bulkCmds(), exampleDir(t))
}

func TestBulkCommandsStdoutIdentity(t *testing.T) {
	t.Parallel()
	checkStdoutIdentity(t, bulkCmds(), exampleDir(t))
}

func TestBulkCommandsNonInteractive(t *testing.T) {
	t.Parallel()
	checkNonInteractive(t, bulkCmds(), exampleDir(t))
}

func TestBulkCommandsCheckFieldsFirst(t *testing.T) {
	t.Parallel()
	checkFieldsFirst(t, bulkCmds(), exampleDir(t))
}

// TestBulkFieldsOfDoc: -d of upload_dir and search_folders returns an object with url, so
// --fields url works with -d (and --fields nope does not), before any request.
func TestBulkFieldsOfDoc(t *testing.T) {
	t.Parallel()
	for _, cmd := range []string{"upload_dir", "search_folders"} {
		got, _ := bulkRun(t, nil, 0, nil, noRequest(t), cmd, "-d", "--fields", "url", "--json")
		if got.code != 0 || !strings.HasPrefix(got.stdout, `{"url":"https://cloudinary.com/documentation/`) {
			t.Errorf("%s -d --fields url: exit %d, stdout %q, stderr %q", cmd, got.code, got.stdout, got.stderr)
		}
		got, _ = bulkRun(t, nil, 0, nil, noRequest(t), cmd, "-d", "--fields", "path")
		if got.code != 2 || got.stdout != "" {
			t.Errorf("%s -d --fields path: exit %d, stdout %q", cmd, got.code, got.stdout)
		}
	}
	// Without -d, url is not one of the records' fields: rejected before any request.
	dir := exampleDir(t)
	for _, args := range [][]string{{"upload_dir", filepath.Join(dir, "images"), "--fields", "url"}, {"search_folders", "x", "--fields", "url"}} {
		got, api := bulkRun(t, nil, 0, nil, nil, args...)
		if got.code != 2 || len(api.requests()) != 0 {
			t.Errorf("%q: exit %d, %d requests", args, got.code, len(api.requests()))
		}
	}
}

// TestBulkDryRunWritesNothing: --dry-run sends no write and asks nothing, with the same shape of
// result. search_folders only reads: its dry run sends nothing at all (readonly_dryrun_test.go).
func TestBulkDryRunWritesNothing(t *testing.T) {
	t.Parallel()
	dir := exampleDir(t)
	for _, args := range [][]string{
		{"sync", filepath.Join(dir, "images"), "products", "--push"},
		{"sync", filepath.Join(dir, "pulled"), "products", "--pull"},
		{"upload_dir", filepath.Join(dir, "images"), "-f", "products"},
		{"clone", testTargetURL},
		{"regen_derived", "t_thumb"},
		{"migrate", "legacy", filepath.Join(dir, "urls.txt")},
	} {
		got, api := bulkRun(t, nil, 0, nil, nil, append(args, "--dry-run", "--json")...)
		where := fmt.Sprintf("%q --dry-run", args)
		if got.code != 0 || !json.Valid([]byte(got.stdout)) || got.stdout == "[]\n" {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", where, got.code, got.stdout, got.stderr)
		}
		if n := writes(api); n != 0 {
			t.Errorf("%s: %d writes, want none", where, n)
		}
		if !strings.Contains(lastLine(got.stderr), `"dry_run":true`) {
			t.Errorf("%s: summary %q is not marked as a dry run", where, lastLine(got.stderr))
		}
	}
	// A dry pull does not even create the local folder.
	if _, err := os.Stat(filepath.Join(dir, "pulled")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("sync --pull --dry-run created the local folder: %v", err)
	}
}

// TestBulkSyncConfirmation: confirmation for sync. Off a terminal, files that
// exist only on the receiving side and none of --force, --keep-unique and --yes is USAGE naming
// --force and --keep-unique, with nothing written; -F and --yes delete them, -K keeps them; on a
// terminal it asks yes, keep or cancel.
func TestBulkSyncConfirmation(t *testing.T) {
	t.Parallel()
	dir := exampleDir(t)
	push := []string{"sync", filepath.Join(dir, "images"), "products", "--push"}
	deletes := func(api *fakeAPI) int {
		n := 0
		for _, r := range api.requests() {
			if r.Method == http.MethodDelete {
				n++
			}
		}
		return n
	}
	for _, cond := range nonInteractiveConditions() {
		terminals := 0
		if cond.terminal {
			terminals = 7
		}
		args := append(slices.Clone(push), append(cond.flags, "--json")...)
		got, api := bulkRun(t, cond.env, terminals, nil, nil, args...)
		where := fmt.Sprintf("%s, %q", cond.name, args)
		s, err := lastSummary(got.stderr, true)
		if got.code != 2 || err != nil || s.Error.Code != "USAGE" || !strings.Contains(s.Error.Fix, "--force") ||
			!strings.Contains(s.Error.Fix, "--keep-unique") {
			t.Errorf("%s: exit %d, stderr %q; want USAGE naming --force and --keep-unique", where, got.code, got.stderr)
		}
		if n := writes(api); n != 0 {
			t.Errorf("%s: %d writes, want none", where, n)
		}
	}
	for _, c := range []struct {
		flag            string
		uploads, delete int
	}{{"-F", 2, 1}, {"--force", 2, 1}, {"--yes", 2, 1}, {"-K", 2, 0}, {"--keep-unique", 2, 0}} {
		args := append(slices.Clone(push), c.flag, "--no-input", "--json")
		got, api := bulkRun(t, nil, 0, nil, nil, args...)
		if got.code != 0 || writes(api)-deletes(api) != c.uploads || deletes(api) != c.delete {
			t.Errorf("%q: exit %d, %d writes, %d deletes, stderr %q", args, got.code, writes(api), deletes(api), got.stderr)
		}
	}
	for _, c := range []struct {
		answer          string
		uploads, delete int
	}{{"cancel\n", 0, 0}, {"keep\n", 2, 0}, {"yes\n", 2, 1}} {
		got, api := bulkRun(t, nil, 7, strings.NewReader(c.answer), nil, push...)
		if got.code != 0 || writes(api)-deletes(api) != c.uploads || deletes(api) != c.delete ||
			!strings.Contains(got.stderr, "[yes/keep/cancel]") {
			t.Errorf("answer %q: exit %d, %d writes, %d deletes, stderr %q", c.answer, got.code, writes(api), deletes(api), got.stderr)
		}
	}
	// --force with --keep-unique is USAGE before anything is read.
	got, api := bulkRun(t, nil, 0, nil, nil, append(slices.Clone(push), "-F", "-K")...)
	if got.code != 2 || len(api.requests()) != 0 {
		t.Errorf("-F -K: exit %d, %d requests", got.code, len(api.requests()))
	}
}

// TestBulkSyncPull: a pull saves the remote asset's stored original, fetched from the signed
// download endpoint and checked against its etag, inside the local folder only.
func TestBulkSyncPull(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	local := filepath.Join(parent, "pulled")
	got, api := bulkRun(t, nil, 0, nil, nil, "sync", local, "products", "--pull", "--json")
	list := items(t, got.stdout)
	if got.code != 0 || len(list) != 1 || list[0]["action"] != "downloaded" {
		t.Fatalf("exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
	data, err := os.ReadFile(filepath.Join(local, "remote.jpg"))
	if err != nil || string(data) != fakeStored {
		t.Errorf("remote.jpg: %q (%v), want the stored bytes", data, err)
	}
	var download *http.Request
	for _, r := range api.requests() {
		if strings.HasSuffix(r.URL.Path, "/image/download") {
			download = r
		}
	}
	if download == nil || download.URL.Query().Get("signature") == "" || download.URL.Query().Get("public_id") != "rnd-remote" {
		t.Errorf("no signed download request: %v", api.requests())
	}
	if strings.Contains(got.stdout+got.stderr, "signature=") {
		t.Errorf("the signed download URL reached a stream: %q %q", got.stdout, got.stderr)
	}
	entries, _ := os.ReadDir(parent)
	if len(entries) != 1 || entries[0].Name() != "pulled" {
		t.Errorf("the parent folder holds %v, want only the local folder", entries)
	}
	// Bytes that do not match the etag: that item fails with API and no file is left.
	corrupt := func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "/image/download") {
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"image/jpeg"}},
				Body: io.NopCloser(strings.NewReader("changed on the way")), Request: req}, nil
		}
		return fakeCloudinary(req)
	}
	other := filepath.Join(parent, "other")
	got, _ = bulkRun(t, nil, 0, nil, corrupt, "sync", other, "products", "--pull", "--json")
	list = items(t, got.stdout)
	if e, _ := list[0]["error"].(map[string]any); got.code != 11 || len(list) != 1 || e["code"] != "API" {
		t.Errorf("corrupt download: exit %d, stdout %q", got.code, got.stdout)
	}
	if _, err := os.Stat(filepath.Join(other, "remote.jpg")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a corrupt download was left in place: %v", err)
	}
}

// TestBulkConfirmation: confirmation. Off a terminal, clone with more than
// one page, regen_derived and search_folders -A fail with USAGE naming -F and --yes and write
// nothing; with -F or --yes they run; on a terminal they ask, and "n" writes nothing.
func TestBulkConfirmation(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		args   []string
		writes int // writes when confirmed
	}{
		{[]string{"clone", testTargetURL}, 3}, // two pages of matches: 2 + 1
		{[]string{"regen_derived", "t_thumb"}, 2},
		{[]string{"search_folders", "-A"}, 0},
	} {
		for _, cond := range nonInteractiveConditions() {
			terminals := 0
			if cond.terminal {
				terminals = 7
			}
			args := append(slices.Clone(c.args), cond.flags...)
			got, api := bulkRun(t, cond.env, terminals, nil, nil, append(args, "--json")...)
			where := fmt.Sprintf("%s, %q", cond.name, args)
			s, err := lastSummary(got.stderr, true)
			if got.code != 2 || err != nil || s.Error.Code != "USAGE" || !strings.Contains(s.Error.Fix, "-F") ||
				!strings.Contains(s.Error.Fix, "--yes") {
				t.Errorf("%s: exit %d, stderr %q; want USAGE naming -F and --yes", where, got.code, got.stderr)
			}
			if n := writes(api); n != 0 {
				t.Errorf("%s: %d writes, want none", where, n)
			}
		}
		for _, flag := range []string{"-F", "--yes"} {
			args := append(slices.Clone(c.args), flag, "--no-input", "--json")
			got, api := bulkRun(t, nil, 0, nil, nil, args...)
			if got.code != 0 || writes(api) != c.writes {
				t.Errorf("%q: exit %d, %d writes (want %d), stderr %q", args, got.code, writes(api), c.writes, got.stderr)
			}
			if c.args[0] == "search_folders" && len(items(t, got.stdout)) != 3 {
				t.Errorf("%q: stdout %q, want every page", args, got.stdout)
			}
		}
		// On a terminal it asks through interact: "n" writes nothing; "y" runs.
		got, api := bulkRun(t, nil, 7, strings.NewReader("n\n"), nil, c.args...)
		if got.code != 0 || writes(api) != 0 || !strings.Contains(got.stderr, "[y/N]") {
			t.Errorf("%q on a terminal, n: exit %d, %d writes, stderr %q", c.args, got.code, writes(api), got.stderr)
		}
		got, api = bulkRun(t, nil, 7, strings.NewReader("y\n"), nil, c.args...)
		if got.code != 0 || writes(api) != c.writes || got.stdout == "" {
			t.Errorf("%q on a terminal, y: exit %d, %d writes, stdout %q", c.args, got.code, writes(api), got.stdout)
		}
	}
}

// TestBulkPartial: a batch where one item fails exits PARTIAL (11) with every item's outcome
// on stdout, in order.
func TestBulkPartial(t *testing.T) {
	t.Parallel()
	dir := exampleDir(t)
	rejectWhen := func(match func(req *http.Request, params map[string][]string, file string) bool) func(*http.Request) (*http.Response, error) {
		return func(req *http.Request) (*http.Response, error) {
			params, file := fakeParams(req)
			if match(req, params, file) {
				return jsonResponse(req, 400, `{"error":{"message":"Rejected `+testAPISecret+`"}}`), nil
			}
			return fakeCloudinary(req)
		}
	}
	idIs := func(id string) func(*http.Request, map[string][]string, string) bool {
		return func(req *http.Request, p map[string][]string, _ string) bool {
			return isWrite(req) && slices.Contains(p["public_id"], id)
		}
	}
	for _, c := range []struct {
		args    []string
		respond func(*http.Request) (*http.Response, error)
		want    []bool
	}{
		{[]string{"sync", filepath.Join(dir, "images"), "products", "--push", "-K"},
			rejectWhen(func(_ *http.Request, _ map[string][]string, file string) bool { return file == "b.jpg" }),
			[]bool{true, true, false}}, // the kept remote asset first, then a.jpg, b.jpg
		{[]string{"upload_dir", filepath.Join(dir, "images")},
			rejectWhen(func(_ *http.Request, _ map[string][]string, file string) bool { return file == "b.jpg" }), []bool{true, false}},
		{[]string{"clone", testTargetURL, "-F"}, rejectWhen(idIs("shoe")), []bool{true, false, true}},
		{[]string{"regen_derived", "t_thumb", "-F"}, rejectWhen(idIs("shoe")), []bool{true, false}},
		{[]string{"migrate", "legacy", filepath.Join(dir, "urls.txt")}, func(req *http.Request) (*http.Response, error) {
			if req.Method == http.MethodHead && strings.Contains(req.URL.Path, "/legacy/b") {
				return jsonResponse(req, 404, `{}`), nil
			}
			return fakeCloudinary(req)
		}, []bool{true, false}},
	} {
		got, _ := bulkRun(t, nil, 0, nil, c.respond, append(c.args, "--json")...)
		list := items(t, got.stdout)
		s, err := lastSummary(got.stderr, false)
		if got.code != 11 || !slices.Equal(oks(list), c.want) || err != nil || s.Error.Code != "PARTIAL" ||
			s.Items == nil || s.Items.Failed != 1 || s.Items.Total != len(c.want) {
			t.Errorf("%q: exit %d, oks %v (want %v), stderr %q", c.args, got.code, oks(list), c.want, got.stderr)
		}
	}
}

// TestBulkRateLimited: a 429 whose wait is over --max-wait, partway, stops the run as
// RATE_LIMITED (exit 8), with the outcomes so far on stdout.
func TestBulkRateLimited(t *testing.T) {
	t.Parallel()
	dir := exampleDir(t)
	limitWhen := func(match func(req *http.Request) bool) func(*http.Request) (*http.Response, error) {
		return func(req *http.Request) (*http.Response, error) {
			if match(req) {
				r := jsonResponse(req, 429, `{"error":{"message":"Rate limited"}}`)
				r.Header.Set("Retry-After", "100")
				return r, nil
			}
			return fakeCloudinary(req)
		}
	}
	idIs := func(id string) func(*http.Request) bool {
		return func(req *http.Request) bool {
			p, file := fakeParams(req)
			return isWrite(req) && (slices.Contains(p["public_id"], id) || file == id+".jpg")
		}
	}
	for _, c := range []struct {
		args []string
		when func(*http.Request) bool
		want []bool // the items' ok, in order
	}{
		{[]string{"sync", filepath.Join(dir, "images"), "products", "--push", "-K", "-w", "1"}, idIs("b"), []bool{true, true, false}},
		{[]string{"upload_dir", filepath.Join(dir, "images"), "-w", "1"}, idIs("b"), []bool{true, false}},
		{[]string{"clone", testTargetURL, "-F", "-w", "1"}, idIs("shoe"), []bool{true, false, false}},
		{[]string{"regen_derived", "t_thumb", "-F", "-w", "1"}, idIs("shoe"), []bool{true, false}},
		{[]string{"migrate", "legacy", filepath.Join(dir, "urls.txt")},
			func(req *http.Request) bool {
				return req.Method == http.MethodHead && strings.Contains(req.URL.Path, "/legacy/b")
			},
			[]bool{true, false}},
	} {
		args := append(c.args, "--max-wait", "1", "--json")
		got, _ := bulkRun(t, nil, 0, nil, limitWhen(c.when), args...)
		list := items(t, got.stdout)
		s, err := lastSummary(got.stderr, false)
		if got.code != 8 || !slices.Equal(oks(list), c.want) || err != nil || s.Error.Code != "RATE_LIMITED" {
			t.Errorf("%q: exit %d, oks %v (want %v), stderr %q", args, got.code, oks(list), c.want, got.stderr)
		}
	}
	// search_folders is a list: with -q the first page is on stdout, and the second page's 429
	// stops the run.
	second := func(req *http.Request) bool {
		p, _ := fakeParams(req)
		return strings.HasSuffix(req.URL.Path, "/folders/search") && slices.Contains(p["next_cursor"], fakeCursor)
	}
	got, _ := bulkRun(t, nil, 0, nil, limitWhen(second), "search_folders", "-q", "--max-wait", "1")
	if got.code != 8 || got.stdout != "products/archive\nproducts/hats\n" || !strings.Contains(got.stderr, "Code: RATE_LIMITED") {
		t.Errorf("search_folders -q: exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
}

// TestBulkMasking: clone's target address and its secret, and the dummy credentials, reach
// neither stream in any mode, on success and on every failure path: a parse error, a wrong
// number of arguments, a target that rejects its credentials (with a server message that quotes
// the secret), the same cloud as the source, a malformed address, and a saved target.
func TestBulkMasking(t *testing.T) {
	t.Parallel()
	quoting := failingWith(401, "Invalid credentials "+testTargetSecret+" "+testTargetURL)
	failing500 := failingWith(500, "Server error "+testTargetSecret)
	sameCloud := "cloudinary://" + testTargetKey + ":" + testTargetSecret + "@" + testCloud
	malformed := "cloudinary://" + testTargetKey + ":" + testTargetSecret + "@"
	home := withExampleHome(t, nil)
	for _, c := range []struct {
		env     map[string]string
		respond func(*http.Request) (*http.Response, error)
		args    []string
		code    int
	}{
		{nil, nil, []string{"clone", testTargetURL, "-F"}, 0},
		{nil, nil, []string{"clone", testTargetURL, "-F", "--dry-run"}, 0},
		{nil, noRequest(t), []string{"clone", testTargetURL, "--bogus"}, 2},
		{nil, noRequest(t), []string{"clone", "--bogus", testTargetURL}, 2},
		{nil, noRequest(t), []string{"clone", testTargetURL, "extra"}, 2},
		{nil, noRequest(t), []string{"clone", testTargetURL, "-w", "0"}, 2},
		{nil, noRequest(t), []string{"clone", testTargetURL, "--fields", "nope"}, 2},
		{nil, quoting, []string{"clone", testTargetURL, "-F"}, 3},
		{nil, failing500, []string{"clone", testTargetURL, "-F"}, clierr.ExitCode(clierr.API)},
		{nil, noRequest(t), []string{"clone", sameCloud}, 2},
		{nil, noRequest(t), []string{"clone", malformed}, 2},
		{nil, nil, []string{"clone", testTargetURL}, 2}, // two pages, no -F: USAGE
		{home, quoting, []string{"clone", testTargetName, "-F"}, 3},
		{home, nil, []string{"clone", testTargetName, "-F"}, 0},
	} {
		for _, mode := range [][]string{nil, {"--json"}, {"--quiet"}, {"-q"}, {"--ndjson"}, {"--json", "--quiet"}, {"--jq", "."}} {
			args := append(slices.Clone(c.args), mode...)
			got, _ := bulkRun(t, c.env, 0, nil, c.respond, args...)
			if got.code != c.code {
				t.Errorf("%q: exit %d, want %d; stderr %q", args, got.code, c.code, got.stderr)
			}
		}
	}
}

// TestBulkOldFlags: the old multi-letter and two-value flags through the real pre-pass reach
// each command with their old meaning.
func TestBulkOldFlags(t *testing.T) {
	t.Parallel()
	dir := exampleDir(t)

	t.Run("clone", func(t *testing.T) {
		t.Parallel()
		// One page of matches, a public asset and a private one; -ow asks, so --yes confirms.
		respond := func(req *http.Request) (*http.Response, error) {
			if strings.HasSuffix(req.URL.Path, "/resources/search") {
				pub := fakeAsset("sample", "image", "")
				pub["tags"] = []any{"a", "b"}
				priv := fakeAsset("secret-doc", "image", "")
				priv["type"] = "private"
				return jsonResponse(req, 200, fakeJSON(map[string]any{"total_count": 2, "resources": []any{pub, priv}})), nil
			}
			return fakeCloudinary(req)
		}
		start := time.Now().Unix()
		got, api := bulkRun(t, withExampleHome(t, nil), 0, nil, respond,
			"clone", testTargetName, "-se", "tags=x", "-fi", "tags", "-ow", "-ue", "600", "--json", "--yes")
		if got.code != 0 {
			t.Fatalf("exit %d, stderr %q", got.code, got.stderr)
		}
		var search, uploads []*http.Request
		for _, r := range api.requests() {
			switch {
			case strings.HasSuffix(r.URL.Path, "/resources/search"):
				search = append(search, r)
			case isWrite(r):
				uploads = append(uploads, r)
			}
		}
		if len(search) != 1 || !strings.HasPrefix(search[0].URL.Path, "/v1_1/"+testCloud+"/") ||
			paramsOf(search[0])["expression"][0] != "tags=x AND (type:upload OR type:private OR type:authenticated)" {
			t.Fatalf("search %v", search)
		}
		if len(uploads) != 2 {
			t.Fatalf("%d uploads, want 2", len(uploads))
		}
		// The uploads run on several workers: put them in search order.
		slices.SortFunc(uploads, func(a, b *http.Request) int {
			return strings.Compare(paramsOf(a)["public_id"][0], paramsOf(b)["public_id"][0]) // sample, secret-doc
		})
		for _, u := range uploads {
			p := paramsOf(u)
			if u.URL.Path != "/v1_1/"+testTargetCloud+"/image/upload" || p["overwrite"][0] != "1" || p["api_key"][0] != testTargetKey {
				t.Errorf("upload %s %v", u.URL.Path, p)
			}
		}
		if p := paramsOf(uploads[0]); fmt.Sprint(p["tags"]) != "[a,b]" {
			t.Errorf("-fi tags: tags %v", p["tags"])
		}
		// The private asset is fetched through a private download URL that expires after -ue.
		file, err := url.Parse(paramsOf(uploads[1])["file"][0])
		if err != nil {
			t.Fatal(err)
		}
		exp, _ := strconv.ParseInt(file.Query().Get("expires_at"), 10, 64)
		if exp < start+600 || exp > time.Now().Unix()+600 {
			t.Errorf("-ue 600: expires_at %d, started at %d", exp, start)
		}
	})

	t.Run("sync", func(t *testing.T) {
		t.Parallel()
		got, api := bulkRun(t, nil, 0, nil, nil, "sync", filepath.Join(dir, "images"), "products", "--push", "-K",
			"-o", "tags", "a,b", "-O", "overwrite", "true", "-fm", "dynamic", "-st", "active", "--json")
		if got.code != 0 {
			t.Fatalf("exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
		}
		uploads := 0
		for _, r := range api.requests() {
			p := paramsOf(r)
			switch {
			case strings.HasSuffix(r.URL.Path, "/config"):
				t.Error("-fm: the folder mode was asked for")
			case strings.HasSuffix(r.URL.Path, "/resources/search"):
				if p["expression"][0] != `asset_folder:"products/*" AND status:active` {
					t.Errorf("-st active: expression %q", p["expression"])
				}
			case isWrite(r):
				uploads++
				if p["tags"][0] != "a,b" || p["overwrite"][0] != "1" || p["asset_folder"][0] != "products" {
					t.Errorf("upload %v", p)
				}
			}
		}
		if uploads != 2 {
			t.Errorf("%d uploads, want 2", uploads)
		}
	})

	t.Run("upload_dir", func(t *testing.T) {
		t.Parallel()
		got, api := bulkRun(t, nil, 0, nil, nil, "upload_dir", filepath.Join(dir, "images"), "-f", "products",
			"-o", "tags", "a,b", "-O", "overwrite", "true", "-fm", "dynamic", "-e", "--json")
		if got.code != 0 || len(items(t, got.stdout)) != 2 {
			t.Fatalf("exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
		}
		// -fm: the folder mode is not asked for; dynamic folder mode makes one search for
		// assets already there (duplicates), then the 2 uploads.
		var reqs []*http.Request
		searches := 0
		for _, r := range api.requests() {
			if strings.HasSuffix(r.URL.Path, "/resources/search") {
				searches++
				continue
			}
			reqs = append(reqs, r)
		}
		if len(reqs) != 2 || searches != 1 {
			t.Fatalf("%d requests and %d searches, want the 2 uploads and 1 search", len(reqs), searches)
		}
		for _, r := range reqs {
			p := paramsOf(r)
			if r.URL.Path != "/v1_1/demo/auto/upload" || p["tags"][0] != "a,b" || p["overwrite"][0] != "1" ||
				p["asset_folder"][0] != "products" || p["use_filename_as_display_name"][0] != "1" {
				t.Errorf("upload %s %v", r.URL.Path, p)
			}
		}
	})

	t.Run("regen_derived", func(t *testing.T) {
		t.Parallel()
		got, api := bulkRun(t, nil, 0, nil, nil, "regen_derived", "t_thumb", "-ea", "-enu", "https://example.com/h", "-A", "-F", "--json")
		if got.code != 0 || len(items(t, got.stdout)) != 3 {
			t.Fatalf("exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
		}
		n := 0
		for _, r := range api.requests() {
			if !isWrite(r) {
				continue
			}
			n++
			p := paramsOf(r)
			if p["eager_async"][0] != "1" || p["eager_notification_url"][0] != "https://example.com/h" || p["eager"][0] != "t_thumb" {
				t.Errorf("explicit %v", p)
			}
		}
		if n != 3 { // -A: both pages
			t.Errorf("%d explicit calls, want 3", n)
		}
	})

	t.Run("search_folders", func(t *testing.T) {
		t.Parallel()
		got, api := bulkRun(t, nil, 0, nil, nil, "search_folders", "name:x", "-fi", "name", "-s", "created_at", "desc", "-n", "5", "--json")
		if got.code != 0 || len(api.requests()) != 1 {
			t.Fatalf("exit %d, stderr %q", got.code, got.stderr)
		}
		body, _ := io.ReadAll(api.requests()[0].Body)
		var doc map[string]any
		if err := json.Unmarshal(body, &doc); err != nil {
			t.Fatal(err)
		}
		if doc["expression"] != "name:x" || fmt.Sprint(doc["fields"]) != "[name]" ||
			fmt.Sprint(doc["sort_by"]) != "[map[created_at:desc]]" || fmt.Sprint(doc["max_results"]) != "5" {
			t.Errorf("request body %s", body)
		}
	})

	// A missing value of -o is USAGE naming the flag and its form, before anything is read. (The
	// two tokens after -o are its KEY and VALUE whatever they look like, so --json goes first.)
	got, api := bulkRun(t, nil, 0, nil, nil, "--json", "upload_dir", filepath.Join(dir, "images"), "-o", "tags")
	if s, err := lastSummary(got.stderr, true); got.code != 2 || err != nil || s.Error.Message != "-o needs a KEY and a VALUE." ||
		!strings.Contains(s.Error.Fix, "-o KEY VALUE") || len(api.requests()) != 0 {
		t.Errorf("-o KEY: exit %d, stderr %q", got.code, got.stderr)
	}
}

// TestPrepassBulkRules: the bulk commands' pre-pass rules, each only under its command, never on
// a token that is another flag's value, with global flags mixed in.
func TestPrepassBulkRules(t *testing.T) {
	t.Parallel()
	var opts runctx.Options
	root := newRoot(&opts)
	valueFlags := rootValueFlags(root)
	pair := assets.JoinOldPair
	cases := []struct {
		name       string
		args, want []string
		declared   []string
		errMsg     string
		errFix     string
	}{
		{"upload_dir -fm", []string{"upload_dir", "d", "-fm", "dynamic"}, []string{"upload_dir", "d", "--folder-mode", "dynamic"}, nil, "", ""},
		{"upload_dir -fm=", []string{"upload_dir", "-fm=fixed", "d"}, []string{"upload_dir", "--folder-mode=fixed", "d"}, nil, "", ""},
		{"upload_dir -o", []string{"upload_dir", "d", "-o", "tags", "a,b"}, []string{"upload_dir", "d", "--optional_parameter", pair("tags", "a,b")}, nil, "", ""},
		{"upload_dir -O", []string{"upload_dir", "-O", "overwrite", "true", "d"},
			[]string{"upload_dir", "--optional_parameter_parsed", pair("overwrite", "true"), "d"}, nil, "", ""},
		{"upload_dir long spellings", []string{"upload_dir", "--optional-parameter", "k", "v", "--optional_parameter_parsed", "k2", "1"},
			[]string{"upload_dir", "--optional_parameter", pair("k", "v"), "--optional_parameter_parsed", pair("k2", "1")}, nil, "", ""},
		{"-o values that look like flags", []string{"upload_dir", "-o", "-fm", "-e", "d"},
			[]string{"upload_dir", "--optional_parameter", pair("-fm", "-e"), "d"}, nil, "", ""},
		{"-o and -O repeated with globals", []string{"--json", "upload_dir", "-q", "-o", "tags", "a", "--fields", "-o", "-O", "x", "y"},
			[]string{"--json", "upload_dir", "-q", "--optional_parameter", pair("tags", "a"), "--fields", "-o", "--optional_parameter_parsed", pair("x", "y")}, nil, "", ""},
		{"-o as another flag's value", []string{"upload_dir", "-f", "-o", "tags", "a"}, []string{"upload_dir", "-f", "-o", "tags", "a"}, nil, "", ""},
		{"-fm as another flag's value", []string{"upload_dir", "-p", "-fm", "x"}, []string{"upload_dir", "-p", "-fm", "x"}, nil, "", ""},
		{"-o missing VALUE", []string{"upload_dir", "d", "-o", "tags"}, nil, nil, "-o needs a KEY and a VALUE.",
			"Pass two values: -o KEY VALUE, for example -o tags a,b."},
		{"-O missing both", []string{"upload_dir", "-O"}, nil, nil, "-O needs a KEY and a VALUE.",
			"Pass two values: -O KEY VALUE, for example -O tags a,b."},
		{"-o before --", []string{"upload_dir", "-o", "tags", "--", "x"}, nil, nil, "-o needs a KEY and a VALUE.",
			"Pass two values: -o KEY VALUE, for example -o tags a,b."},
		{"-o under another command", []string{"url", "x", "-o", "a", "b"}, []string{"url", "x", "-o", "a", "b"}, nil, "", ""},
		{"-o before the command word", []string{"-o", "a", "b", "upload_dir"}, []string{"-o", "a", "b", "upload_dir"}, nil, "", ""},
		{"clone old shorts", []string{"clone", "t", "-ow", "-fi", "tags", "-se", "tags=x", "-nu", "https://h", "-ue", "600"},
			[]string{"clone", "t", "--overwrite", "--copy-field", "tags", "--search_exp", "tags=x", "--notification_url", "https://h", "--url_expiry", "600"}, nil, "", ""},
		{"clone -se value that looks like a flag", []string{"clone", "t", "-se", "-ow"}, []string{"clone", "t", "--search_exp", "-ow"}, nil, "", ""},
		{"clone -fi=", []string{"clone", "t", "-fi=context"}, []string{"clone", "t", "--copy-field=context"}, nil, "", ""},
		{"clone address declared", []string{"--json", "clone", testTargetURL, "-F"}, []string{"--json", "clone", testTargetURL, "-F"},
			[]string{testTargetURL}, "", ""},
		{"clone name not declared", []string{"clone", "staging"}, []string{"clone", "staging"}, nil, "", ""},
		{"-ow under another command", []string{"search", "-ow"}, []string{"search", "-ow"}, nil, "", ""},
		{"regen_derived old shorts", []string{"regen_derived", "t", "-ea", "-enu", "https://h"},
			[]string{"regen_derived", "t", "--eager_async", "--eager_notification_url", "https://h"}, nil, "", ""},
		{"regen_derived -enu value that looks like a flag", []string{"regen_derived", "t", "-enu", "-ea"},
			[]string{"regen_derived", "t", "--eager_notification_url", "-ea"}, nil, "", ""},
		{"search_folders -fi -ff and the sort", []string{"search_folders", "name:x", "-fi", "name", "-ff", "path", "-s", "created_at", "desc", "-q"},
			[]string{"search_folders", "name:x", "--return-field", "name", "--filter_fields", "path", "--sort_by", "created_at:desc", "-q"}, nil, "", ""},
		{"search_folders --sort_by", []string{"search_folders", "--sort_by", "name", "ASC"}, []string{"search_folders", "--sort_by", "name:ASC"}, nil, "", ""},
		{"search_folders -s then a flag", []string{"search_folders", "-s", "-q", "asc"}, []string{"search_folders", "-s", "-q", "asc"}, nil, "", ""},
		{"search_folders -c value", []string{"search_folders", "-c", "-fi", "x"}, []string{"search_folders", "-c", "-fi", "x"}, nil, "", ""},
		{"search_folders sort after a global value flag", []string{"search_folders", "--jq", "-s", "-s", "a", "desc"},
			[]string{"search_folders", "--jq", "-s", "--sort_by", "a:desc"}, nil, "", ""},
		{"sync old shorts", []string{"sync", "a", "b", "--push", "-fm", "fixed", "-st", "all"},
			[]string{"sync", "a", "b", "--push", "--folder-mode", "fixed", "--status", "all"}, nil, "", ""},
		{"sync -o and -O", []string{"sync", "a", "b", "-o", "tags", "x", "-O", "-st", "1"},
			[]string{"sync", "a", "b", "--optional_parameter", pair("tags", "x"), "--optional_parameter_parsed", pair("-st", "1")}, nil, "", ""},
		{"sync -st as -w's value", []string{"sync", "-w", "-st", "x"}, []string{"sync", "-w", "-st", "x"}, nil, "", ""},
		{"sync -O missing", []string{"sync", "a", "b", "-O", "k"}, nil, nil, "-O needs a KEY and a VALUE.",
			"Pass two values: -O KEY VALUE, for example -O tags a,b."},
		{"-st under upload_dir", []string{"upload_dir", "-st", "x"}, []string{"upload_dir", "-st", "x"}, nil, "", ""},
		{"-o VALUE is a safety flag", []string{"sync", "a", "b", "--push", "--yes", "-o", "tags", "--dry-run"}, nil, nil,
			"-o takes a KEY and a VALUE, and --dry-run is a flag of cld.", "Put --dry-run before -o, or give -o both its values: -o KEY VALUE."},
		{"-o KEY is a safety flag", []string{"sync", "a", "b", "--push", "-o", "--dry-run", "tags"}, nil, nil,
			"-o takes a KEY and a VALUE, and --dry-run is a flag of cld.", "Put --dry-run before -o, or give -o both its values: -o KEY VALUE."},
		{"-O VALUE is --yes", []string{"upload_dir", "d", "-O", "overwrite", "--yes"}, nil, nil,
			"-O takes a KEY and a VALUE, and --yes is a flag of cld.", "Put --yes before -O, or give -O both its values: -O KEY VALUE."},
		{"-fi under upload_dir", []string{"upload_dir", "-fi", "x"}, []string{"upload_dir", "-fi", "x"}, nil, "", ""},
		// A flag of cld with "=" and a value is that flag too.
		{"-o VALUE is --dry-run=true", []string{"sync", "a", "b", "--push", "-o", "tags", "--dry-run=true"}, nil, nil,
			"-o takes a KEY and a VALUE, and --dry-run=true is a flag of cld.",
			"Put --dry-run=true before -o, or give -o both its values: -o KEY VALUE."},
		{"-O VALUE is --yes=true", []string{"upload_dir", "d", "-O", "overwrite", "--yes=true"}, nil, nil,
			"-O takes a KEY and a VALUE, and --yes=true is a flag of cld.",
			"Put --yes=true before -O, or give -O both its values: -O KEY VALUE."},
		{"-o KEY is --force=false", []string{"sync", "a", "b", "--push", "-o", "--force=false", "x"}, nil, nil,
			"-o takes a KEY and a VALUE, and --force=false is a flag of cld.",
			"Put --force=false before -o, or give -o both its values: -o KEY VALUE."},
	}
	for _, c := range cases {
		var declared []string
		env := prepassEnv{
			declare:           func(s string) { declared = append(declared, s) },
			commandValueFlags: func(name string) map[string]bool { return commandValueFlags(root, name) },
		}
		got, _, err := prepass(c.args, valueFlags, env)
		if c.errMsg != "" {
			var e *clierr.Error
			if !errors.As(err, &e) || e.Code != clierr.Usage || e.Message != c.errMsg || e.Fix != c.errFix {
				t.Errorf("%s: error %v, want USAGE %q with fix %q", c.name, err, c.errMsg, c.errFix)
			}
			continue
		}
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: %q (%v), want %q", c.name, got, err, c.want)
		}
		if !slices.Equal(declared, c.declared) {
			t.Errorf("%s: declared %q, want %q", c.name, declared, c.declared)
		}
	}
}

// TestStreamedOutcomeCountsEveryPage: with -q, -0 and --ndjson the runner follows every page,
// and the outcome it reports (the last page's) counts the items of every page, not the last
// page's alone.
func TestStreamedOutcomeCountsEveryPage(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		args    []string
		outcome string
	}{
		{[]string{"ls"}, "Listed 3 assets."},
		{[]string{"search", "cat"}, "Showing 3 assets."},
		{[]string{"search_folders"}, "Found 3 folders; showing 3."},
		{[]string{"api", "assets", "list-images"}, "GET /v1_1/demo/resources/image: HTTP 200; 3 items in 2 pages."},
	} {
		for _, mode := range []string{"-q", "-0", "--ndjson"} {
			args := append(slices.Clone(c.args), mode)
			got, api := bulkRun(t, nil, 0, nil, nil, args...)
			if got.code != 0 || len(api.requests()) != 2 || strings.TrimSuffix(lastLine(got.stderr), "\n") != c.outcome {
				t.Errorf("%q: exit %d, %d requests, stderr %q; want the outcome %q", args, got.code, len(api.requests()), got.stderr, c.outcome)
			}
		}
	}
}

// TestFlagLinesQuoteControlDefault: a default with a control character (migrate -d, a newline)
// is shown quoted, so the flag's help stays on one line.
func TestFlagLinesQuoteControlDefault(t *testing.T) {
	t.Parallel()
	got := flagLines([]helpFlag{{Name: "--delimiter", Short: "-d", Default: "\n", Description: "The separator", placeholder: "separator"}})
	if want := "  -d, --delimiter separator  The separator (default \"\\n\")\n"; got != want {
		t.Errorf("flagLines = %q, want %q", got, want)
	}
	help := runArgs([]string{"migrate", "--help"})
	if !strings.Contains(help.stdout, `(default "\n")`+"\n") {
		t.Errorf("migrate --help: %q", help.stdout)
	}
}

// upload_dir rows carry asset_folder, dry run or not, so --fields may name it in both; a dry
// run's table shows it, a real run's table keeps its columns.
func TestUploadDirDryRunAssetFolder(t *testing.T) {
	t.Parallel()
	dir := exampleDir(t)
	got, _ := bulkRun(t, nil, 0, nil, nil, "upload_dir", filepath.Join(dir, "images"), "-f", "products",
		"-fm", "dynamic", "--dry-run", "--fields", "id,asset_folder", "--json")
	if got.code != 0 {
		t.Fatalf("exit %d, stderr %q", got.code, got.stderr)
	}
	for _, it := range items(t, got.stdout) {
		if len(it) != 2 || it["asset_folder"] != "products/images" {
			t.Errorf("row %v", it)
		}
	}
	got, _ = bulkRun(t, nil, 0, nil, nil, "upload_dir", filepath.Join(dir, "images"), "-f", "products",
		"-fm", "dynamic", "--fields", "id,asset_folder", "--json")
	if got.code != 0 {
		t.Fatalf("real run: exit %d, stderr %q", got.code, got.stderr)
	}
	for _, it := range items(t, got.stdout) {
		if len(it) != 2 || it["asset_folder"] != "products/images" {
			t.Errorf("real row %v", it)
		}
	}
	dry, _ := bulkRun(t, nil, 0, nil, nil, "upload_dir", filepath.Join(dir, "images"), "-f", "products", "-fm", "dynamic", "--dry-run")
	real, _ := bulkRun(t, nil, 0, nil, nil, "upload_dir", filepath.Join(dir, "images"), "-f", "products", "-fm", "dynamic")
	if !strings.HasPrefix(dry.stdout, "ID ") || !strings.Contains(strings.SplitN(dry.stdout, "\n", 2)[0], "ASSET_FOLDER") ||
		strings.Contains(real.stdout, "ASSET_FOLDER") || !strings.Contains(strings.SplitN(real.stdout, "\n", 2)[0], "BYTES") {
		t.Errorf("tables:\n%s\n%s", dry.stdout, real.stdout)
	}
}
