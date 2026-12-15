package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/compat"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// Tests of `cld admin` and `cld uploader` through the runner: the recorded old-CLI requests
// in testdata/compat/requests.json, run as real command
// lines against the fake API, and the acceptance scenarios.

// compatCtx is a run with dummy credentials (env may replace them), a fixed clock at
// 1700000000, stdin that must not be read, and respond answering (nil: fakeCloudinary).
func compatCtx(t *testing.T, env map[string]string, respond func(*http.Request) (*http.Response, error)) (*runctx.Context, *fakeAPI) {
	t.Helper()
	rc, api := offlineTest(env)
	if respond != nil {
		api.respond = respond
	}
	rc.Now = func() time.Time { return time.Unix(1700000000, 0) }
	rc.Stdin = unreadStdin{t}
	return rc, api
}

// compatRun runs args with compatCtx.
func compatRun(t *testing.T, env map[string]string, respond func(*http.Request) (*http.Response, error), args ...string) (result, *fakeAPI) {
	t.Helper()
	rc, api := compatCtx(t, env, respond)
	return runWith(context.Background(), rc, args), api
}

// tipsOf returns the tips of a --json run's summary line.
func tipsOf(t *testing.T, stderr string) []string {
	t.Helper()
	var tips []string
	for _, v := range asList(summaryOfRun(t, stderr)["tips"]) {
		tips = append(tips, fmt.Sprint(v))
	}
	return tips
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}

// --- The recorded requests -------------------------------------------------------------------

type compatFixture struct {
	ID        string            `json:"id"`
	Family    string            `json:"family"`
	Method    string            `json:"method"`
	Argv      []string          `json:"argv"`
	ExitCode  int               `json:"exit_code"`
	Requests  []compatFixtureRq `json:"requests"`
	Responses []json.RawMessage `json:"responses"`
}

type compatFixtureRq struct {
	Method       string          `json:"method"`
	Path         string          `json:"path"`
	Query        [][2]string     `json:"query"`
	Auth         string          `json:"auth"`
	BodyEncoding string          `json:"body_encoding"`
	Body         json.RawMessage `json:"body"`
}

func loadCompatFixtures(t *testing.T) []compatFixture {
	t.Helper()
	var f struct {
		Cases []compatFixture `json:"cases"`
	}
	if err := json.Unmarshal([]byte(readGolden(t, "compat/requests.json")), &f); err != nil {
		t.Fatal(err)
	}
	return f.Cases
}

// seenRequest is one request as it reached the fake API, in the fixture's terms.
type seenRequest struct {
	method, path, auth, encoding string
	query                        [][2]string
	jsonBody                     any
	fields                       [][2]string
}

// readSeen reads req as the fixture records requests: the path as sent, the query decoded in
// order, the authentication kind and the body (a file part as <file:NAME:SIZE>).
func readSeen(req *http.Request) (seenRequest, error) {
	s := seenRequest{method: req.Method, path: req.URL.EscapedPath(), auth: "none", encoding: "none"}
	if a := req.Header.Get("Authorization"); strings.HasPrefix(a, "Basic ") {
		s.auth = "basic"
	} else if strings.HasPrefix(a, "Bearer ") {
		s.auth = "bearer"
	}
	if req.URL.RawQuery != "" {
		for _, part := range strings.Split(req.URL.RawQuery, "&") {
			k, v, _ := strings.Cut(part, "=")
			ku, err1 := url.QueryUnescape(k)
			vu, err2 := url.QueryUnescape(v)
			if err1 != nil || err2 != nil {
				return s, fmt.Errorf("bad query %q", req.URL.RawQuery)
			}
			s.query = append(s.query, [2]string{ku, vu})
		}
	}
	var body []byte
	if req.Body != nil {
		body, _ = io.ReadAll(req.Body)
		req.Body = io.NopCloser(bytes.NewReader(body))
	}
	ct := req.Header.Get("Content-Type")
	if ct == "" {
		return s, nil
	}
	mt, params, err := mime.ParseMediaType(ct)
	if err != nil {
		return s, err
	}
	switch mt {
	case "application/json":
		s.encoding = "json"
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.UseNumber()
		err = dec.Decode(&s.jsonBody)
	case "multipart/form-data":
		s.encoding = "multipart"
		mr := multipart.NewReader(bytes.NewReader(body), params["boundary"])
		for {
			p, perr := mr.NextPart()
			if perr == io.EOF {
				break
			}
			if perr != nil {
				return s, perr
			}
			v, _ := io.ReadAll(p)
			if p.FileName() != "" {
				s.fields = append(s.fields, [2]string{p.FormName(), fmt.Sprintf("<file:%s:%d>", p.FileName(), len(v))})
				continue
			}
			s.fields = append(s.fields, [2]string{p.FormName(), string(v)})
		}
	default:
		return s, fmt.Errorf("unexpected Content-Type %s", ct)
	}
	return s, err
}

// differs says how got differs from want, "" when it does not.
func (s seenRequest) differs(want compatFixtureRq) string {
	var d []string
	if s.method != want.Method || s.path != want.Path {
		d = append(d, fmt.Sprintf("%s %s, want %s %s", s.method, s.path, want.Method, want.Path))
	}
	wq := want.Query
	if len(wq) == 0 {
		wq = nil
	}
	if !reflect.DeepEqual(s.query, wq) {
		d = append(d, fmt.Sprintf("query %v, want %v", s.query, wq))
	}
	if s.auth != want.Auth || s.encoding != want.BodyEncoding {
		d = append(d, fmt.Sprintf("auth %s encoding %s, want %s %s", s.auth, s.encoding, want.Auth, want.BodyEncoding))
	}
	switch want.BodyEncoding {
	case "json":
		dec := json.NewDecoder(bytes.NewReader(want.Body))
		dec.UseNumber()
		var w any
		if err := dec.Decode(&w); err != nil || !reflect.DeepEqual(s.jsonBody, w) {
			g, _ := json.Marshal(s.jsonBody)
			d = append(d, fmt.Sprintf("body %s, want %s", g, want.Body))
		}
	case "multipart", "form":
		var w [][2]string
		if err := json.Unmarshal(want.Body, &w); err != nil || !reflect.DeepEqual(s.fields, w) {
			d = append(d, fmt.Sprintf("body %v, want %s", s.fields, want.Body))
		}
	}
	return strings.Join(d, "; ")
}

// compatRecorder answers each request with the fixture's responses in order, else the old
// tracer's defaults, and keeps what it saw.
type compatRecorder struct {
	mu        sync.Mutex
	seen      []seenRequest
	errs      []error
	responses []json.RawMessage
	fallback  string
}

func (r *compatRecorder) respond(req *http.Request) (*http.Response, error) {
	s, err := readSeen(req)
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		r.errs = append(r.errs, err)
	}
	body := r.fallback
	if n := len(r.seen); n < len(r.responses) {
		body = string(r.responses[n])
	}
	r.seen = append(r.seen, s)
	return jsonResponse(req, 200, body), nil
}

// fixtureArgv is the command line of case c for cld, the old -v LEVEL option kept (accepted
// with a warning), and --yes added at the end, so the destructive calls cld now confirms are
// sent.
func fixtureArgv(c compatFixture) []string {
	return append(slices.Clone(c.Argv), "--yes")
}

// TestCompatRecordedRequests runs the recorded old command lines through the binary's runner,
// with the fixture's credentials and clock, and checks that the fake API receives exactly what
// the old CLI sent: method, path, query, authentication, body and signature. It proves the
// wiring (argument splitting, routing, global flags) leaves what package compat builds intact.
func TestCompatRecordedRequests(t *testing.T) {
	cases := loadCompatFixtures(t)
	dir := t.TempDir()
	// The fixture's 22-byte sample.jpg; the bytes themselves are not recorded.
	if err := os.WriteFile(filepath.Join(dir, "sample.jpg"), bytes.Repeat([]byte("x"), 22), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	// The fixture's account (provisioning) is CLOUDINARY_ACCOUNT_URL=account://pkey:psecret@acct1.
	env := map[string]string{"CLOUDINARY_URL": "cloudinary://key:secret@demo", "CLOUDINARY_ACCOUNT_URL": "account://pkey:psecret@acct1"}
	kinds := map[string]int{}
	ran := 0
	for _, c := range cases {
		argv := fixtureArgv(c)
		switch {
		case c.ExitCode != 0 || len(c.Requests) == 0:
			continue
		case c.Method == "upload_large":
			continue // sent by the upload engine, in parts of at least 5 MiB (TestCompatUploadLarge)
		case slices.Contains(argv, "-A") && !slices.Contains(argv, "-F"):
			continue // asks first; TestCompatAutoPaginate covers it
		}
		if m, ok := compat.Lookup(compat.Family(c.Family), c.Method); !ok || !m.Mapped {
			continue
		}
		ran++
		fallback := `{"resources":[]}`
		if c.Family == "uploader" {
			fallback = `{"public_id":"x"}`
		}
		rec := &compatRecorder{responses: c.Responses, fallback: fallback}
		got, _ := compatRun(t, env, rec.respond, argv...)
		if got.code != 0 {
			t.Errorf("%s: cld %q: exit %d, stderr %q", c.ID, argv, got.code, got.stderr)
			continue
		}
		if len(rec.errs) > 0 || len(rec.seen) != len(c.Requests) {
			t.Errorf("%s: %d requests (%v), the old CLI sent %d", c.ID, len(rec.seen), rec.errs, len(c.Requests))
			continue
		}
		for i, want := range c.Requests {
			if d := rec.seen[i].differs(want); d != "" {
				t.Errorf("%s: request %d: %s", c.ID, i, d)
			}
			switch {
			case want.Method == http.MethodGet:
				kinds["admin GET"]++
			case want.BodyEncoding == "json":
				kinds["admin JSON body"]++
			case want.BodyEncoding == "multipart" && c.Family == "uploader":
				kinds["uploader signed multipart"]++
			}
		}
		if slices.Contains(argv, "-o") || slices.Contains(argv, "-O") {
			kinds["-o or -O"]++
		}
		if !slices.Contains([]string{"admin", "uploader"}, c.Argv[0]) {
			kinds["root shortcut"]++
		}
		if strings.Contains(strings.Join(argv, " "), ",") {
			kinds["list values"]++
		}
	}
	if ran < 30 {
		t.Errorf("ran %d recorded cases, want at least 30", ran)
	}
	for _, k := range []string{"admin GET", "admin JSON body", "uploader signed multipart", "-o or -O", "root shortcut", "list values"} {
		if kinds[k] == 0 {
			t.Errorf("no recorded case of kind %q ran", k)
		}
	}
	t.Logf("%d recorded cases ran; kinds %v", ran, kinds)
}

// --- Acceptance scenarios ----------------------------------------------------------------------

// Scenario 1 and 4: a mapped method sends its request, stdout is the server's body byte for
// byte, and the hint naming the new command is a tip on stderr only.
func TestCompatStdoutIsTheBodyAndHint(t *testing.T) {
	t.Parallel()
	const body = `{"resources":[{"public_id":"a"},{"public_id":"b"}],"rate":  1}`
	for _, args := range [][]string{
		{"admin", "resources", "max_results=2"},
		{"admin", "resources", "max_results=2", "--json"},
	} {
		got, api := compatRun(t, nil, answering(200, body), args...)
		if got.code != 0 || got.stdout != body+"\n" || len(api.requests()) != 1 {
			t.Fatalf("%q: exit %d, stdout %q, stderr %q", args, got.code, got.stdout, got.stderr)
		}
		if !strings.Contains(got.stderr, "New form: cld ls (cld ls --help shows its flags).") {
			t.Errorf("%q: no hint on stderr: %q", args, got.stderr)
		}
	}
	got, _ := compatRun(t, nil, answering(200, body), "admin", "usage", "--json")
	if tips := tipsOf(t, got.stderr); len(tips) != 1 || !strings.HasPrefix(tips[0], "New form: cld api ") || !strings.Contains(tips[0], " get-usage") {
		t.Errorf("usage tips %q", tips)
	}
	// --quiet: no hint, the same stdout.
	got, _ = compatRun(t, nil, answering(200, body), "admin", "resources", "--quiet")
	check(t, "quiet", got, result{stdout: body + "\n"})
	// -q prints the IDs of the operation's list.
	got, _ = compatRun(t, nil, answering(200, body), "admin", "resources", "-q")
	if got.stdout != "a\nb\n" {
		t.Errorf("-q: %q", got.stdout)
	}
	// The notification methods' operations are not in the API table; the hint
	// names their task commands.
	got, _ = compatRun(t, nil, answering(200, `{}`), "admin", "ack_notifications", "r1", "--json")
	if tips := tipsOf(t, got.stderr); len(tips) != 1 || !strings.HasPrefix(tips[0], "New form: cld notifications ack ") {
		t.Errorf("ack_notifications tips %q", tips)
	}
}

// Every task command the hint names exists in the tree.
func TestCompatTaskCommandsExist(t *testing.T) {
	t.Parallel()
	root := commandTree()
	for method, cmd := range compat.TaskCommands() {
		words := strings.Fields(cmd)[1:]
		found, rest, err := root.Find(words)
		if err != nil || found == root || found.Hidden {
			t.Errorf("%s: %s is not a command (%v)", method, cmd, err)
			continue
		}
		for _, w := range rest {
			if !strings.Contains(found.Use, w) {
				t.Errorf("%s: %s: %q is not in %q", method, cmd, w, found.Use)
			}
		}
	}
}

// Scenario 5: -ls (or no method) lists the methods as data, with names for -q.
func TestCompatList(t *testing.T) {
	t.Parallel()
	for _, f := range []compat.Family{compat.Admin, compat.Uploader} {
		var names []string
		for _, m := range compat.Methods(f) {
			names = append(names, m.Name)
		}
		for _, args := range [][]string{{string(f), "-ls", "-q"}, {string(f), "-q"}, {string(f), "--ls", "-q"}} {
			got, api := compatRun(t, map[string]string{"CLOUDINARY_URL": ""}, nil, args...)
			if got.code != 0 || got.stdout != strings.Join(names, "\n")+"\n" || len(api.requests()) != 0 {
				t.Errorf("%q: exit %d, stdout %q, stderr %q", args, got.code, got.stdout, got.stderr)
			}
		}
		got, _ := compatRun(t, nil, nil, string(f), "-ls", "--json")
		var rows []map[string]any
		if err := json.Unmarshal([]byte(got.stdout), &rows); err != nil || len(rows) != len(names) {
			t.Fatalf("%s -ls --json: %v %q", f, err, got.stdout)
		}
		if keys := slices.Sorted(func(yield func(string) bool) {
			for k := range rows[0] {
				if !yield(k) {
					return
				}
			}
		}); !slices.Equal(keys, []string{"mapped", "method", "params"}) {
			t.Errorf("%s -ls fields %q", f, keys)
		}
		if got := runArgs([]string{string(f), "-ls"}); !strings.Contains(got.stderr, " supported, ") {
			t.Errorf("%s -ls outcome %q", f, got.stderr)
		}
	}
}

// Scenario 3: an unmapped method is USAGE naming it, with a fix; an unknown one suggests the
// closest names. Nothing is sent and no credentials are needed.
func TestCompatUnmappedAndUnknown(t *testing.T) {
	t.Parallel()
	got, api := compatRun(t, map[string]string{"CLOUDINARY_URL": ""}, noRequest(t), "uploader", "download_multi", "t1", "--json")
	e := wantUsage(t, "unmapped", got, api)
	if e["message"] != "The old method uploader download_multi is not supported yet." {
		t.Errorf("unmapped: %v", e)
	}
	got, api = compatRun(t, nil, noRequest(t), "admin", "resourcs", "--json")
	e = wantUsage(t, "unknown", got, api)
	if !strings.Contains(fmt.Sprint(e["fix"]), "resource, resources") {
		t.Errorf("unknown: %v", e)
	}
	// An old option that does not exist, and a missing value.
	for _, args := range [][]string{{"uploader", "upload", "x", "-A"}, {"admin", "resources", "-o", "tags"}, {"admin", "resources", "--nope"}} {
		got, api := compatRun(t, nil, noRequest(t), append([]string{"--json"}, args...)...)
		wantUsage(t, strings.Join(args, " "), got, api)
	}
}

// Destructive calls ask; off a terminal they need -F or --yes, and nothing is sent without.
func TestCompatDestructive(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"admin", "delete_all_resources"},
		{"admin", "delete_resources_by_tag", "old"},
		{"uploader", "destroy", "x"},
		{"destroy", "x"}, // the root shortcut
	} {
		got, api := compatRun(t, nil, noRequest(t), append(args, "--json")...)
		if e := wantUsage(t, strings.Join(args, " "), got, api); e["fix"] != "Pass -F or --yes to confirm." {
			t.Errorf("%q: fix %v", args, e["fix"])
		}
		for _, yes := range []string{"-F", "--yes", "--force"} {
			got, api := compatRun(t, nil, answering(200, `{"result":"ok"}`), append(args, yes)...)
			if got.code != 0 || got.stdout != `{"result":"ok"}`+"\n" || len(api.requests()) != 1 {
				t.Errorf("%q %s: exit %d, stdout %q, stderr %q", args, yes, got.code, got.stdout, got.stderr)
			}
		}
	}
	// On a terminal it asks; "y" sends, anything else sends nothing.
	for answer, sent := range map[string]int{"y\n": 1, "n\n": 0} {
		rc, api := compatCtx(t, nil, answering(200, `{"result":"ok"}`))
		rc.Stdin, rc.StdinIsTerminal = strings.NewReader(answer), true
		got := runWith(context.Background(), rc, []string{"uploader", "destroy", "x"})
		if len(api.requests()) != sent || !strings.Contains(got.stderr, "Run cld uploader destroy on cloud demo") {
			t.Errorf("answer %q: %d requests, exit %d, stderr %q", answer, len(api.requests()), got.code, got.stderr)
		}
	}
}

// --dry-run: a write sends nothing and prints the request with no secret; a read sends nothing
// and says it only reads, as cld api does.
func TestCompatDryRun(t *testing.T) {
	t.Parallel()
	got, api := compatRun(t, nil, noRequest(t), "uploader", "rename", "a", "b", "--dry-run", "--json")
	if got.code != 0 || len(api.requests()) != 0 || !strings.Contains(got.stdout, `"method":"POST"`) ||
		summaryOfRun(t, got.stderr)["dry_run"] != true {
		t.Fatalf("write: exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
	for _, s := range []string{testAPISecret, testAPIKey + ":"} {
		if strings.Contains(got.stdout+got.stderr, s) {
			t.Errorf("dry run shows a secret: %q %q", got.stdout, got.stderr)
		}
	}
	got, api = compatRun(t, nil, noRequest(t), "admin", "ping", "--dry-run", "--json")
	if got.code != 0 || len(api.requests()) != 0 || got.stdout != "" || lastSummaryLine(got.stderr) != readOnlyDryRunSummary {
		t.Errorf("read: exit %d, %d requests, stdout %q, stderr %q", got.code, len(api.requests()), got.stdout, got.stderr)
	}
	// A read that also saves a file (--save) is sent, and the file is not written.
	save := filepath.Join(t.TempDir(), "ping.json")
	got, api = compatRun(t, nil, answering(200, `{"status":"ok"}`), "admin", "ping", "--save", save, "--dry-run", "--json")
	if got.code != 0 || len(api.requests()) != 1 || !strings.Contains(got.stderr, "--dry-run has no effect on a read") {
		t.Errorf("read with --save: exit %d, %d requests, stderr %q", got.code, len(api.requests()), got.stderr)
	}
	if _, err := os.Stat(save); err == nil {
		t.Errorf("--save wrote %s in a dry run", save)
	}
	// A destructive write in a dry run needs no confirmation and sends nothing.
	got, api = compatRun(t, nil, noRequest(t), "admin", "delete_all_resources", "--dry-run")
	if got.code != 0 || len(api.requests()) != 0 {
		t.Errorf("destructive dry run: exit %d, stderr %q", got.code, got.stderr)
	}
}

// pagesBy answers a list call with pages keyed by the next_cursor query value ("" for the
// first page).
func pagesBy(pages map[string]string) func(*http.Request) (*http.Response, error) {
	return func(req *http.Request) (*http.Response, error) {
		return jsonResponse(req, 200, pages[req.URL.Query().Get("next_cursor")]), nil
	}
}

// -A follows the cursor and merges the pages as the old CLI did; -ff keeps fields.
func TestCompatAutoPaginate(t *testing.T) {
	t.Parallel()
	pages := map[string]string{
		"":   `{"resources":[{"public_id":"a","bytes":1}],"next_cursor":"c1","rate_limit_allowed":500}`,
		"c1": `{"resources":[{"public_id":"b","bytes":2}],"next_cursor":"c2","rate_limit_allowed":499}`,
		"c2": `{"resources":[{"public_id":"c","bytes":3}],"rate_limit_allowed":498}`,
	}
	got, api := compatRun(t, nil, pagesBy(pages), "admin", "resources", "max_results=1", "-A", "-F")
	want := `{"resources":[{"public_id":"a","bytes":1},{"public_id":"b","bytes":2},{"public_id":"c","bytes":3}],"rate_limit_allowed":500}` + "\n"
	if got.code != 0 || got.stdout != want {
		t.Fatalf("-A: exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
	reqs := api.requests()
	if len(reqs) != 3 || reqs[0].URL.Query().Get("max_results") != "1" ||
		reqs[1].URL.Query().Get("max_results") != "500" || reqs[2].URL.Query().Get("next_cursor") != "c2" {
		t.Errorf("-A requests: %d", len(reqs))
	}
	got, _ = compatRun(t, nil, pagesBy(pages), "admin", "resources", "-A", "--yes", "-ff", "public_id")
	if got.stdout != `{"resources":[{"public_id":"a"},{"public_id":"b"},{"public_id":"c"}],"rate_limit_allowed":500}`+"\n" {
		t.Errorf("-A -ff: %q", got.stdout)
	}
	// Without -F or --yes, off a terminal: USAGE naming -F, nothing sent.
	got, api = compatRun(t, nil, noRequest(t), "admin", "resources", "-A", "--json")
	if e := wantUsage(t, "-A", got, api); !strings.Contains(fmt.Sprint(e["fix"]), "-F") {
		t.Errorf("-A fix %v", e["fix"])
	}
	// One page: nothing to follow; -ff keeps the fields of the lists that have them.
	got, api = compatRun(t, nil, answering(200, `{"tags":["x"],"resources":[{"public_id":"a","bytes":1}]}`), "admin", "resources", "-A", "-F", "-ff", "public_id")
	if got.stdout != `{"tags":["x"],"resources":[{"public_id":"a"}]}`+"\n" || len(api.requests()) != 1 {
		t.Errorf("one page -ff: %q", got.stdout)
	}
	// -ff without -A: the old warning; the body unchanged.
	got, _ = compatRun(t, nil, pagesBy(pages), "admin", "resources", "-ff", "public_id", "--json")
	if !strings.Contains(got.stderr, "-ff has no effect without -A.") || got.stdout != pages[""]+"\n" {
		t.Errorf("-ff alone: %q %q", got.stdout, got.stderr)
	}
	// A repeated cursor stops with API.
	loop := map[string]string{"": `{"resources":[{"public_id":"a"}],"next_cursor":"c1"}`, "c1": `{"resources":[{"public_id":"b"}],"next_cursor":"c1"}`}
	got, _ = compatRun(t, nil, pagesBy(loop), "admin", "resources", "-A", "-F", "--json")
	if got.code != 6 || got.stdout != "" || errorOf(t, got.stderr)["code"] != "API" {
		t.Errorf("repeated cursor: exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
}

// --save also writes the output; an existing file is replaced only when confirmed; a dry run
// writes nothing.
func TestCompatSave(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	out := filepath.Join(dir, "out.json")
	const body = `{"status":"ok"}`
	got, _ := compatRun(t, nil, answering(200, body), "admin", "ping", "--save", out)
	if data, err := os.ReadFile(out); got.code != 0 || err != nil || string(data) != body+"\n" || got.stdout != body+"\n" {
		t.Fatalf("save: exit %d, file %q (%v), stderr %q", got.code, data, err, got.stderr)
	}
	got, api := compatRun(t, nil, noRequest(t), "admin", "ping", "--save="+out, "--json")
	if e := wantUsage(t, "existing --save", got, api); e["fix"] != "Pass -F or --yes to confirm." {
		t.Errorf("existing --save fix %v", e["fix"])
	}
	got, _ = compatRun(t, nil, answering(200, `{"status":"new"}`), "admin", "ping", "--save", out, "-F")
	if data, _ := os.ReadFile(out); got.code != 0 || string(data) != `{"status":"new"}`+"\n" {
		t.Errorf("replace with -F: %q", data)
	}
	other := filepath.Join(dir, "dry.json")
	got, _ = compatRun(t, nil, answering(200, body), "admin", "ping", "--save", other, "--dry-run")
	if _, err := os.Stat(other); got.code != 0 || err == nil {
		t.Errorf("dry run wrote %s (exit %d)", other, got.code)
	}
	got, api = compatRun(t, nil, noRequest(t), "admin", "ping", "--save", dir, "--json")
	wantUsage(t, "--save folder", got, api)
}

// -d prints the reference address as data and opens nothing.
func TestCompatDoc(t *testing.T) {
	t.Parallel()
	got, api := compatRun(t, map[string]string{"CLOUDINARY_URL": ""}, noRequest(t), "uploader", "-d", "--json")
	if got.code != 0 || got.stdout != `{"url":"https://cloudinary.com/documentation/image_upload_api_reference"}`+"\n" || len(api.requests()) != 0 {
		t.Errorf("-d: exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
	if tips := tipsOf(t, got.stderr); len(tips) != 1 || !strings.Contains(tips[0], "opens nothing") {
		t.Errorf("-d tips %q", tips)
	}
}

// `cld <method>` runs the old method when the tree has no such command; new commands win.
func TestCompatRootShortcut(t *testing.T) {
	t.Parallel()
	got, api := compatRun(t, nil, nil, "ping", "--json")
	if got.code != 0 || got.stdout != `{"status":"ok"}`+"\n" || len(api.requests()) != 1 ||
		api.requests()[0].URL.Path != "/v1_1/demo/ping" {
		t.Fatalf("ping: exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
	if tips := tipsOf(t, got.stderr); len(tips) != 2 || tips[0] != "Old form: ran as cld admin ping." {
		t.Errorf("ping tips %q", tips)
	}
	got, api = compatRun(t, nil, nil, "resources", "max_results=3")
	if got.code != 0 || len(api.requests()) != 1 || api.requests()[0].URL.Query().Get("max_results") != "3" {
		t.Errorf("resources: exit %d, stderr %q", got.code, got.stderr)
	}
	// rename is an uploader method; mv is the new command.
	got, api = compatRun(t, nil, nil, "rename", "a", "b", "--dry-run", "--json")
	if got.code != 0 || len(api.requests()) != 0 || !strings.Contains(got.stdout, "/v1_1/demo/image/rename") {
		t.Errorf("rename: exit %d, stdout %q", got.code, got.stdout)
	}
	// New commands win: ls is the new ls, not an old method.
	got, _ = compatRun(t, nil, nil, "ls", "--json")
	if got.code != 0 || !strings.HasPrefix(got.stdout, `[{"public_id":`) {
		t.Errorf("ls: exit %d, stdout %q", got.code, got.stdout)
	}
	// Neither a command nor a method: unknown command, with old names among the suggestions.
	got, api = compatRun(t, nil, noRequest(t), "resourcs", "--json")
	if e := wantUsage(t, "resourcs", got, api); !strings.Contains(fmt.Sprint(e["fix"]), "`cld resources`") {
		t.Errorf("resourcs fix %v", e["fix"])
	}
	// config was a root command of the old CLI, not a method shortcut: it is cld config, which
	// shows the configuration in use and sends nothing.
	got, api = compatRun(t, nil, noRequest(t), "config", "--json")
	if got.code != 0 || !strings.HasPrefix(got.stdout, `{"name":"(environment)"`) || len(api.requests()) != 0 {
		t.Errorf("config: exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
}

// `cld upload <file> key=value` runs as `cld uploader upload`: the old request, the server's
// JSON on stdout, and a tip naming the new form.
func TestCompatUploadOldForm(t *testing.T) {
	dir := exampleDir(t)
	t.Chdir(dir)
	const body = `{"public_id":"x","secure_url":"https://res.cloudinary.com/demo/image/upload/v1/x.jpg"}`
	got, api := compatRun(t, nil, answering(200, body), "upload", "photo.jpg", "tags=a", "public_id=x", "--json")
	if got.code != 0 || got.stdout != body+"\n" || len(api.requests()) != 1 {
		t.Fatalf("exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
	req := api.requests()[0]
	p, file := fakeParams(req)
	if req.URL.Path != "/v1_1/demo/auto/upload" || file != "photo.jpg" || p["tags"][0] != "a" || p["public_id"][0] != "x" ||
		len(p["signature"]) != 1 || p["timestamp"][0] != "1700000000" {
		t.Errorf("request %s %v %s", req.URL.Path, p, file)
	}
	tips := tipsOf(t, got.stderr)
	if len(tips) != 2 || tips[0] != "Old form detected: ran as cld uploader upload. New form: cld upload <file> --param key=value" {
		t.Errorf("tips %q", tips)
	}
	// Not the old form: --param's value, a file named as a path (./a=b.jpg), and no key=value.
	if err := os.WriteFile("a=b.jpg", []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"upload", "photo.jpg", "--param", "context=alt=x"},
		{"upload", "photo.jpg", "./a=b.jpg"},
		{"upload", "photo.jpg"},
	} {
		got, _ := compatRun(t, nil, nil, append(args, "--json")...)
		if got.code != 0 || !strings.HasPrefix(got.stdout, "[{") || strings.Contains(got.stderr, "Old form") {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", args, got.code, got.stdout, got.stderr)
		}
	}
}

// upload_large goes through the upload engine: one request for a file within a part, and a
// part size the service rejects is USAGE before anything is sent.
func TestCompatUploadLarge(t *testing.T) {
	t.Parallel()
	got, api := compatRun(t, nil, answering(200, `{"public_id":"big"}`), "uploader", "upload_large", sampleJPEG(t), "public_id=big")
	if got.code != 0 || got.stdout != `{"public_id":"big"}`+"\n" || len(api.requests()) != 1 ||
		api.requests()[0].URL.Path != "/v1_1/demo/raw/upload" {
		t.Fatalf("exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
	got, api = compatRun(t, nil, noRequest(t), "uploader", "upload_large", sampleJPEG(t), "chunk_size=10", "--json")
	if e := wantUsage(t, "chunk_size", got, api); !strings.Contains(fmt.Sprint(e["fix"]), "5242880") {
		t.Errorf("chunk_size fix %v", e["fix"])
	}
}

// Global flags work before, between and after the old words; the old words, and the values of
// old options, are passed on untouched even when they look like flags.
func TestCompatGlobalFlagsAnywhere(t *testing.T) {
	t.Parallel()
	const body = `{"resources":[{"public_id":"a"}]}`
	var ref string
	for i, args := range [][]string{
		{"--json", "admin", "resources", "max_results=2"},
		{"admin", "--json", "resources", "max_results=2"},
		{"admin", "resources", "--json", "max_results=2"},
		{"admin", "resources", "max_results=2", "--json"},
		{"admin", "resources", "--fields", "public_id", "max_results=2", "--json"},
	} {
		got, api := compatRun(t, nil, answering(200, body), args...)
		reqs := api.requests()
		if got.code != 0 || len(reqs) != 1 || reqs[0].URL.RawQuery != "max_results=2" || !strings.HasSuffix(got.stderr, "\n") ||
			!strings.HasPrefix(lastSummaryLine(got.stderr), `{"ok":true`) {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", args, got.code, got.stdout, got.stderr)
			continue
		}
		if i == 0 {
			ref = got.stdout
		} else if i < 4 && got.stdout != ref {
			t.Errorf("%q: stdout %q, want %q", args, got.stdout, ref)
		}
	}
	// Values that look like flags reach the old grammar: -o's value, a key=value starting with
	// -, and everything after --.
	got, api := compatRun(t, nil, answering(200, `{}`), "admin", "resource", "--", "-x")
	if got.code != 0 || api.requests()[0].URL.Path != "/v1_1/demo/resources/image/upload/-x" {
		t.Errorf("after --: exit %d, stderr %q", got.code, got.stderr)
	}
	got, api = compatRun(t, nil, answering(200, body), "admin", "resources", "-o", "prefix", "--json", "tags=-x")
	if got.code != 0 {
		t.Fatalf("flag-like values: exit %d, stderr %q", got.code, got.stderr)
	}
	q := api.requests()[0].URL.Query()
	if q.Get("prefix") != "--json" || q.Get("tags") != "-x" || got.stdout != body+"\n" || strings.Contains(got.stderr, `{"ok"`) {
		t.Errorf("flag-like values: query %v, stdout %q, stderr %q", q, got.stdout, got.stderr)
	}
}

// compatSplit keeps global flags in front and passes the rest after "--".
func TestCompatSplit(t *testing.T) {
	t.Parallel()
	root := newRoot(&runctx.Options{})
	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{"method only", []string{"admin", "ping"}, []string{"admin", "--", "ping"}},
		{"nothing", []string{"admin"}, []string{"admin"}},
		{"globals only", []string{"admin", "--json", "-q"}, []string{"admin", "--json", "-q"}},
		{"global before the family", []string{"--json", "admin", "ping"}, []string{"--json", "admin", "--", "ping"}},
		{"global between", []string{"admin", "resources", "--json", "max_results=5"}, []string{"admin", "--json", "--", "resources", "max_results=5"}},
		{"global value", []string{"admin", "resources", "--jq", ".resources", "--fields", "-x"}, []string{"admin", "--jq", ".resources", "--fields", "-x", "--", "resources"}},
		{"global inline value", []string{"admin", "x", "--timeout=5"}, []string{"admin", "--timeout=5", "--", "x"}},
		{"-o values look like flags", []string{"admin", "resources", "-o", "--json", "-q"}, []string{"admin", "--", "resources", "-o", "--json", "-q"}},
		{"repeated -o", []string{"admin", "r", "-o", "tags", "a", "-o", "tags", "b"}, []string{"admin", "--", "r", "-o", "tags", "a", "-o", "tags", "b"}},
		{"-O", []string{"uploader", "upload", "f", "-O", "context", "{}"}, []string{"uploader", "--", "upload", "f", "-O", "context", "{}"}},
		{"attached -o key", []string{"admin", "r", "-otags", "--yes"}, []string{"admin", "--", "r", "-otags", "--yes"}},
		{"k=v starting with -", []string{"admin", "r", "prefix=-x", "--yes"}, []string{"admin", "--yes", "--", "r", "prefix=-x"}},
		{"--save=file", []string{"admin", "r", "--save=out.json", "-q"}, []string{"admin", "-q", "--", "r", "--save=out.json"}},
		{"--save value like a flag", []string{"admin", "r", "--save", "--json"}, []string{"admin", "--", "r", "--save", "--json"}},
		{"-ls", []string{"admin", "-ls", "-q"}, []string{"admin", "-q", "--", "-ls"}},
		{"-ff value", []string{"admin", "r", "-A", "-ff", "--quiet"}, []string{"admin", "--", "r", "-A", "-ff", "--quiet"}},
		{"old single-letter flags", []string{"admin", "r", "-F", "-A", "-d"}, []string{"admin", "--", "r", "-F", "-A", "-d"}},
		{"global cluster", []string{"admin", "r", "-q0"}, []string{"admin", "-q0", "--", "r"}},
		{"mixed cluster is old", []string{"admin", "r", "-qA"}, []string{"admin", "--", "r", "-qA"}},
		{"help", []string{"admin", "r", "--help", "-h"}, []string{"admin", "--help", "-h", "--", "r"}},
		{"user --", []string{"admin", "r", "--json", "--", "--yes", "-q"}, []string{"admin", "--json", "--", "r", "--", "--yes", "-q"}},
		{"value missing at the end", []string{"admin", "r", "-o", "k"}, []string{"admin", "--", "r", "-o", "k"}},
	}
	for _, c := range cases {
		at := slices.IndexFunc(c.in, isCompat)
		got, err := compatSplit(root, compat.Family(c.in[at]), c.in, at)
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: compatSplit(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

// Masking: a secret the server echoes never reaches either stream, in any output mode.
func TestCompatMasking(t *testing.T) {
	t.Parallel()
	body := `{"resources":[{"public_id":"` + testAPISecret + `"}],"note":"key ` + testAPIKey + ` secret ` + testAPISecret + `"}`
	for _, mode := range [][]string{nil, {"--json"}, {"-q"}, {"--ndjson"}, {"--jq", ".note"}, {"--fields", "public_id"}} {
		args := append([]string{"admin", "resources"}, mode...)
		got, _ := compatRun(t, nil, answering(200, body), args...)
		if got.code != 0 || strings.Contains(got.stdout+got.stderr, testAPISecret) {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", args, got.code, got.stdout, got.stderr)
		}
	}
	// A failing call's server message is masked too.
	got, _ := compatRun(t, nil, answering(401, `{"error":{"message":"bad `+testAPISecret+`"}}`), "admin", "ping", "--json")
	if got.code == 0 || strings.Contains(got.stdout+got.stderr, testAPISecret) {
		t.Errorf("401: exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
}

// Stdout and stderr do not depend on which streams are terminals.
func TestCompatSameOnEveryTerminal(t *testing.T) {
	t.Parallel()
	const body = `{"resources":[{"public_id":"a"}]}`
	for _, args := range [][]string{{"admin", "resources", "--yes"}, {"admin", "resources", "--json", "-F"}, {"uploader", "-ls"}} {
		var ref result
		for mask := 0; mask < 8; mask++ {
			rc, _ := compatCtx(t, nil, answering(200, body))
			rc.Stdin = strings.NewReader("")
			rc.StdinIsTerminal, rc.StdoutIsTerminal, rc.StderrIsTerminal = mask&1 != 0, mask&2 != 0, mask&4 != 0
			got := runWith(context.Background(), rc, args)
			if mask == 0 {
				ref = got
				continue
			}
			// Exact wherever the promise is; escapes removed only on a stream that may be styled.
			where := fmt.Sprintf("%q terminals %03b", args, mask)
			if got.code != ref.code {
				t.Errorf("%s: exit %d, want %d", where, got.code, ref.code)
			}
			checkExactOrStyled(t, where, "stdout", got.stdout, ref.stdout, styleAllowed(nil, rc.StdoutIsTerminal), machineMode(args))
			checkExactOrStyled(t, where, "stderr", got.stderr, ref.stderr, styleAllowed(nil, rc.StderrIsTerminal), machineMode(args))
		}
	}
}

// The help of both commands, byte for byte: one usage line for the old grammar and the old
// options, within 30 lines.
func TestCompatHelpGolden(t *testing.T) {
	t.Parallel()
	for _, f := range []string{"admin", "uploader"} {
		want := readGolden(t, "help/"+f+".golden")
		if n := strings.Count(want, "\n"); n > 30 {
			t.Errorf("%s help is %d lines, want at most 30", f, n)
		}
		for _, opt := range []string{"-o KEY VALUE", "-O KEY VALUE", "-ls", "-F", "--save FILE", "-d"} {
			if !strings.Contains(want, "\n  "+opt) {
				t.Errorf("%s help lacks %s", f, opt)
			}
		}
		for _, args := range [][]string{{f, "--help"}, {f, "-h"}, {"--help", f}} {
			check(t, fmt.Sprintf("%q", args), runArgs(args), result{stdout: want})
		}
	}
	if want := readGolden(t, "help/admin.golden"); !strings.Contains(want, "\n  -A ") || !strings.Contains(want, "\n  -ff FIELD") {
		t.Error("admin help lacks -A or -ff")
	}
}

// Help: cld admin --help and --help after the old words show the command's help.
func TestCompatHelp(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"admin", "--help"}, {"admin", "resources", "--help"}, {"admin", "-h"}, {"resources", "--help"}} {
		got := runArgs(args)
		if got.code != 0 || !strings.HasPrefix(got.stdout, "Usage:\n  cld admin <method>") || !strings.Contains(got.stdout, "-o KEY VALUE") {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", args, got.code, got.stdout, got.stderr)
		}
	}
	got := runArgs([]string{"uploader", "--help"})
	if strings.Contains(got.stdout, "-ff FIELD") || !strings.Contains(got.stdout, "-F ") {
		t.Errorf("uploader --help: %q", got.stdout)
	}
}

// No credentials: a method needs them (AUTH_MISSING); -ls, -d and help do not.
func TestCompatCredentials(t *testing.T) {
	t.Parallel()
	got, api := compatRun(t, map[string]string{"CLOUDINARY_URL": "", "CLOUDINARY_ACCOUNT_URL": ""}, noRequest(t), "admin", "ping", "--json")
	if got.code != 3 || got.stdout != "" || len(api.requests()) != 0 || errorOf(t, got.stderr)["code"] != "AUTH_MISSING" {
		t.Errorf("no credentials: exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
}
