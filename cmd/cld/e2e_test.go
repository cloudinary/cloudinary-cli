package main

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha1"
	"debug/buildinfo"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Dummy credentials for the built-binary tests; none is real.
const (
	e2eKey    = "123456789012345"
	e2eSecret = "abcdefghijklmnopqrstuvwxyz1"
)

// e2eTimeout bounds each test, build included, so a hung child cannot hang the run.
var e2eTimeout = limitFor(3*time.Minute, 8*time.Minute)

// limitFor returns a time limit of the tests: windows on Windows, other elsewhere. The Windows
// CI runners start processes and write files several times slower than the others, and
// unevenly from one run to the next (the export tests were cut off there at 5 minutes when two
// thirds done; one completion request started 35 ms over the baseline in a run where the
// others took 6 to 10 ms). The limits there are loose enough that a slow
// runner does not fail an unchanged test; the other systems keep the tight ones, so a real
// regression still fails the checks.
func limitFor(other, windows time.Duration) time.Duration {
	if runtime.GOOS == "windows" {
		return windows
	}
	return other
}

// built is the one binary the built-binary tests of this package share: building it once,
// rather than once per test, keeps the package within go test's default timeout on slower
// runners (Windows, where each build took minutes when the tests built in parallel). The
// tests only run it; none changes it or its folder.
var built struct {
	once sync.Once
	dir  string
	bin  string
	err  error
}

// TestMain removes the shared binaries' folders (cld, and the start-time baseline) after the tests.
func TestMain(m *testing.M) {
	code := m.Run()
	for _, dir := range []string{built.dir, baseline.dir} {
		if dir != "" {
			_ = os.RemoveAll(dir)
		}
	}
	os.Exit(code)
}

// buildCLD builds the binary once for the package (buildBinary), and returns its path.
// Every caller gets the same binary, checked as buildBinary checks it; a failed build fails every
// caller.
func buildCLD(ctx context.Context, t *testing.T) string {
	t.Helper()
	built.once.Do(func() {
		dir, err := os.MkdirTemp("", "cld-e2e-")
		if err != nil {
			built.err = err
			return
		}
		built.dir = dir
		bin := filepath.Join(dir, "cld")
		if runtime.GOOS == "windows" {
			bin += ".exe"
		}
		// Not the caller's context: its deadline bounds that one test, and the build serves
		// all of them.
		bctx, cancel := context.WithTimeout(context.Background(), e2eTimeout)
		defer cancel()
		if built.err = buildBinary(bctx, bin); built.err == nil {
			built.bin = bin
		}
	})
	if built.err != nil {
		t.Fatal(built.err)
	}
	if err := ctx.Err(); err != nil {
		t.Fatal(err)
	}
	return built.bin
}

// buildBinary builds ./cmd/cld into bin as every build of cld is made: cgo off and the build
// tags of the Makefile (buildTags: no D-Bus TCP transports), and checks the binary reports the
// tags, so no test here runs a binary with the TCP transports in it. It returns what failed.
func buildBinary(ctx context.Context, bin string) error {
	build := exec.CommandContext(ctx, "go", "build", "-tags="+buildTags, "-o", bin, ".")
	build.Env = append(build.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		return fmt.Errorf("go build: %v\n%s", err, out)
	}
	info, err := buildinfo.ReadFile(bin)
	if err != nil {
		return err
	}
	for _, s := range info.Settings {
		if s.Key == "-tags" {
			if s.Value != buildTags {
				return fmt.Errorf("the test binary was built with -tags %q, want %q", s.Value, buildTags)
			}
			return nil
		}
	}
	return fmt.Errorf("the test binary reports no -tags, want %q", buildTags)
}

// e2eRun is one run of the built binary.
type e2eRun struct {
	stdout, stderr string
	code           int
}

// runCLD runs bin with args in exactly env (nothing inherited from the test's environment, so
// no real credentials, home or proxy can leak in).
func runCLD(ctx context.Context, t *testing.T, bin string, env []string, args ...string) e2eRun {
	t.Helper()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		ee, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("cld %q: %v", args, err)
		}
		code = ee.ExitCode()
	}
	return e2eRun{stdout.String(), stderr.String(), code}
}

// e2eEnv is a clean environment: an empty temp home for both HOME and CLOUDINARY_HOME, the
// given CLOUDINARY_URL, and extra.
func e2eEnv(t *testing.T, cloudinaryURL string, extra ...string) []string {
	home := t.TempDir()
	env := []string{"HOME=" + home, "USERPROFILE=" + home, "CLOUDINARY_HOME=" + home, "CLOUDINARY_URL=" + cloudinaryURL}
	if runtime.GOOS == "windows" {
		env = append(env, "SYSTEMROOT=C:\\Windows")
	}
	return append(env, extra...)
}

// cacheEnv gives the run the user cache directory dir on every platform: XDG_CACHE_HOME is read
// on Linux, LocalAppData on Windows (macOS uses $HOME/Library/Caches, under the temp home).
func cacheEnv(dir string) []string {
	return []string{"XDG_CACHE_HOME=" + dir, "LocalAppData=" + dir}
}

// dummyURL is a CLOUDINARY_URL for cloud demo with the dummy key pair and upload_prefix set.
func dummyURL(prefix string) string {
	return "cloudinary://" + e2eKey + ":" + e2eSecret + "@demo?upload_prefix=" + url.QueryEscape(prefix)
}

// lastLine is the last line of s.
func lastLine(s string) string {
	lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	return lines[len(lines)-1]
}

// recorder answers ping like the API and records the requests it saw.
type recorder struct {
	mu     sync.Mutex
	status int
	seen   []*http.Request
}

func (r *recorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	r.seen = append(r.seen, req)
	status := r.status
	r.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if status == 0 && req.Method == http.MethodGet && req.URL.Path == "/v1_1/demo/ping" {
		_, _ = w.Write([]byte(`{"status":"ok"}`))
		return
	}
	if status == 0 {
		status = http.StatusNotFound
	}
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"error":{"message":"Invalid credentials"}}`))
}

func (r *recorder) requests() []*http.Request {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]*http.Request(nil), r.seen...)
}

// noSecret fails if the dummy secret, or the basic-auth value made from it, is on a stream.
func noSecret(t *testing.T, where string, r e2eRun) {
	t.Helper()
	basic := base64.StdEncoding.EncodeToString([]byte(e2eKey + ":" + e2eSecret))
	for _, v := range []string{e2eSecret, basic} {
		if strings.Contains(r.stdout, v) || strings.Contains(r.stderr, v) {
			t.Errorf("%s: a secret reached a stream: stdout %q, stderr %q", where, r.stdout, r.stderr)
		}
	}
}

// TestE2EWhoami runs the built `cld whoami` against a local server through upload_prefix: the
// request carries basic auth, the output is right in every mode, and the secret is on neither
// stream.
func TestE2EWhoami(t *testing.T) {
	if testing.Short() {
		t.Skip("built-binary test runs `go build`; skipped under -short")
	}
	ctx, cancel := context.WithTimeout(context.Background(), e2eTimeout)
	defer cancel()
	bin := buildCLD(ctx, t)

	api := &recorder{}
	srv := httptest.NewServer(api)
	defer srv.Close()
	env := e2eEnv(t, dummyURL(srv.URL))

	r := runCLD(ctx, t, bin, env, "whoami", "--json")
	if r.code != 0 {
		t.Fatalf("whoami --json: exit %d, stderr %q", r.code, r.stderr)
	}
	var obj map[string]string
	if err := json.Unmarshal([]byte(r.stdout), &obj); err != nil {
		t.Fatalf("stdout is not a JSON object: %q", r.stdout)
	}
	want := map[string]string{
		"cloud_name": "demo", "api_key": e2eKey, "api_secret": "****", "source": "env:CLOUDINARY_URL",
		"api_host": srv.URL, "status": "ok",
	}
	for k, v := range want {
		if obj[k] != v {
			t.Errorf("%s = %q, want %q", k, obj[k], v)
		}
	}
	if !strings.HasPrefix(lastLine(r.stderr), `{"ok":true`) {
		t.Errorf("last stderr line %q, want the ok summary", lastLine(r.stderr))
	}
	reqs := api.requests()
	if len(reqs) != 1 {
		t.Fatalf("%d requests, want 1", len(reqs))
	}
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(e2eKey+":"+e2eSecret))
	if reqs[0].Header.Get("Authorization") != wantAuth {
		t.Error("the request's Authorization header is not the basic-auth value of the dummy key pair")
	}
	if ua := reqs[0].Header.Get("User-Agent"); !strings.HasPrefix(ua, "CloudinaryCLI/") {
		t.Errorf("User-Agent %q", ua)
	}
	noSecret(t, "--json", r)

	for _, mode := range [][]string{nil, {"--ndjson"}, {"-q"}} {
		r := runCLD(ctx, t, bin, env, append([]string{"whoami"}, mode...)...)
		if r.code != 0 || r.stdout == "" {
			t.Errorf("whoami %q: exit %d, stdout %q, stderr %q", mode, r.code, r.stdout, r.stderr)
		}
		noSecret(t, strings.Join(mode, " "), r)
	}
	if r := runCLD(ctx, t, bin, env, "whoami", "-q"); r.stdout != "demo\n" {
		t.Errorf("whoami -q: stdout %q, want demo", r.stdout)
	}
}

// TestE2EWhoamiThroughProxy: with HTTP_PROXY set, the request goes through the proxy. The
// target is plain HTTP, so the proxy sees the request itself and answers it.
func TestE2EWhoamiThroughProxy(t *testing.T) {
	if testing.Short() {
		t.Skip("built-binary test runs `go build`; skipped under -short")
	}
	ctx, cancel := context.WithTimeout(context.Background(), e2eTimeout)
	defer cancel()
	bin := buildCLD(ctx, t)

	proxy := &recorder{}
	srv := httptest.NewServer(proxy)
	defer srv.Close()
	env := e2eEnv(t, dummyURL("http://api.example.test"), "HTTP_PROXY="+srv.URL)

	r := runCLD(ctx, t, bin, env, "whoami", "--json")
	if r.code != 0 || !strings.Contains(r.stdout, `"status":"ok"`) {
		t.Fatalf("exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	reqs := proxy.requests()
	if len(reqs) != 1 || reqs[0].Host != "api.example.test" || reqs[0].URL.String() != "http://api.example.test/v1_1/demo/ping" {
		t.Fatalf("proxy saw %v, want one proxied request for http://api.example.test/v1_1/demo/ping", reqs)
	}
	noSecret(t, "proxy", r)
}

// TestE2EWhoamiRejected: a 401 from the server is AUTH_INVALID, exit 3.
func TestE2EWhoamiRejected(t *testing.T) {
	if testing.Short() {
		t.Skip("built-binary test runs `go build`; skipped under -short")
	}
	ctx, cancel := context.WithTimeout(context.Background(), e2eTimeout)
	defer cancel()
	bin := buildCLD(ctx, t)

	srv := httptest.NewServer(&recorder{status: http.StatusUnauthorized})
	defer srv.Close()
	r := runCLD(ctx, t, bin, e2eEnv(t, dummyURL(srv.URL)), "whoami", "--json")
	if r.code != 3 || r.stdout != "" {
		t.Errorf("exit %d, stdout %q; want 3 and no stdout", r.code, r.stdout)
	}
	if line := lastLine(r.stderr); !strings.HasPrefix(line, `{"ok":false,"error":{"code":"AUTH_INVALID"`) {
		t.Errorf("last stderr line %q, want AUTH_INVALID", line)
	}
	noSecret(t, "401", r)
}

// TestE2EAPI runs the built `cld api` against a local server through upload_prefix:
// stdout is the server's body byte for byte with the ok summary last; a 404 is NOT_FOUND, exit
// 4, with empty stdout; -q streams both pages of a list.
func TestE2EAPI(t *testing.T) {
	if testing.Short() {
		t.Skip("built-binary test runs `go build`; skipped under -short")
	}
	ctx, cancel := context.WithTimeout(context.Background(), e2eTimeout)
	defer cancel()
	bin := buildCLD(ctx, t)

	const usageBody = "{\"plan\":\"Free\",  \"x_new\": {\"k\":[1, 2.50]},\n \"note\":\"caf\\u00e9 <&>\"}"
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		seen = append(seen, req.URL.RequestURI())
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case req.URL.Path == "/v1_1/demo/usage":
			_, _ = w.Write([]byte(usageBody))
		case req.URL.Path == "/v1_1/demo/resources/image" && req.URL.Query().Get("next_cursor") == "":
			_, _ = w.Write([]byte(`{"resources":[{"public_id":"a"},{"public_id":"b"}],"next_cursor":"c2"}`))
		case req.URL.Path == "/v1_1/demo/resources/image":
			_, _ = w.Write([]byte(`{"resources":[{"public_id":"c"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"message":"Resource not found - nothing"}}`))
		}
	}))
	defer srv.Close()
	env := e2eEnv(t, dummyURL(srv.URL))

	r := runCLD(ctx, t, bin, env, "api", "usage", "get-usage", "--json")
	if r.code != 0 || r.stdout != usageBody+"\n" || lastLine(r.stderr) != `{"ok":true}` {
		t.Errorf("get-usage --json: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	noSecret(t, "get-usage", r)

	r = runCLD(ctx, t, bin, env, "api", "assets", "get-resource-by-public-id", "--resource-type", "image",
		"--type", "upload", "--public-id", "nothing", "--json")
	if r.code != 4 || r.stdout != "" || !strings.HasPrefix(lastLine(r.stderr), `{"ok":false,"error":{"code":"NOT_FOUND"`) ||
		!strings.Contains(r.stderr, "Resource not found - nothing") {
		t.Errorf("404: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}

	r = runCLD(ctx, t, bin, env, "api", "assets", "list-images", "--max-results", "2", "-q")
	if r.code != 0 || r.stdout != "a\nb\nc\n" {
		t.Errorf("list-images -q: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	mu.Lock()
	defer mu.Unlock()
	if n := len(seen); n != 4 || seen[3] != "/v1_1/demo/resources/image?max_results=2&next_cursor=c2" {
		t.Errorf("server saw %q", seen)
	}
}

// taskServer answers the task commands' requests like the API, for TestE2ETasks, and records
// each request with its parameters.
type taskServer struct {
	mu   sync.Mutex
	seen []taskRequest
}

// taskRequest is one request the server saw: method, path, and its parameters from the query
// and the body (JSON, form or multipart; lists as several values), with the uploaded file's
// name and size.
type taskRequest struct {
	method, path string
	params       map[string][]string
	file         string
	fileSize     int64
	data         []byte // the uploaded file's bytes (bulkServer only)
}

func (s *taskServer) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r := taskRequest{method: req.Method, path: req.URL.Path, params: map[string][]string{}}
	for k, v := range req.URL.Query() {
		r.params[k] = v
	}
	switch ct := req.Header.Get("Content-Type"); {
	case strings.HasPrefix(ct, "multipart/"):
		if err := req.ParseMultipartForm(1 << 20); err == nil {
			for k, v := range req.MultipartForm.Value {
				r.params[k] = v
			}
			if fh := req.MultipartForm.File["file"]; len(fh) == 1 {
				r.file, r.fileSize = fh[0].Filename, fh[0].Size
			}
		}
	case strings.HasPrefix(ct, "application/json"):
		var doc map[string]any
		_ = json.NewDecoder(req.Body).Decode(&doc)
		for k, v := range doc {
			if list, ok := v.([]any); ok {
				for _, e := range list {
					r.params[k] = append(r.params[k], fmt.Sprint(e))
				}
			} else {
				r.params[k] = []string{fmt.Sprint(v)}
			}
		}
	}
	s.mu.Lock()
	s.seen = append(s.seen, r)
	s.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	asset := func(id string) map[string]any {
		return map[string]any{"public_id": id, "resource_type": "image", "type": "upload", "format": "jpg", "bytes": 685,
			"width": 32, "height": 32, "asset_folder": "f", "version": 1700000000}
	}
	var body any
	switch {
	case r.method == http.MethodPost && r.path == "/v1_1/demo/auto/upload":
		a := asset("f/" + strings.TrimSuffix(r.file, filepath.Ext(r.file)))
		a["existing"] = false
		body = a
	case r.method == http.MethodGet && r.path == "/v1_1/demo/resources/by_asset_folder" && len(r.params["next_cursor"]) == 0:
		body = map[string]any{"resources": []any{asset("f/one"), asset("f/two")}, "next_cursor": "c2"}
	case r.method == http.MethodGet && r.path == "/v1_1/demo/resources/by_asset_folder":
		body = map[string]any{"resources": []any{asset("f/three")}}
	case r.method == http.MethodDelete && r.path == "/v1_1/demo/resources/image/upload":
		deleted := map[string]any{}
		for _, id := range r.params["public_ids"] {
			deleted[id] = "deleted"
		}
		body = map[string]any{"deleted": deleted, "partial": false}
	default:
		w.WriteHeader(http.StatusNotFound)
		body = map[string]any{"error": map[string]any{"message": "Not found"}}
	}
	_ = json.NewEncoder(w).Encode(body)
}

func (s *taskServer) requests() []taskRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]taskRequest(nil), s.seen...)
}

// TestE2ETasks runs the built task commands against a local server through upload_prefix: upload
// sends the file and its parameters and lists the record; ls -q streams both pages; `cld ls f -q |
// cld rm - --yes --json` through a real OS pipe removes what was listed; rm off a terminal without
// --yes sends nothing; url prints only the URL and sends nothing; and the dummy secret is on no
// stream.
func TestE2ETasks(t *testing.T) {
	if testing.Short() {
		t.Skip("built-binary test runs `go build`; skipped under -short")
	}
	ctx, cancel := context.WithTimeout(context.Background(), e2eTimeout)
	defer cancel()
	bin := buildCLD(ctx, t)

	api := &taskServer{}
	srv := httptest.NewServer(api)
	defer srv.Close()
	env := e2eEnv(t, dummyURL(srv.URL))

	// upload
	file := filepath.Join(t.TempDir(), "photo.jpg")
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "assets", "sample.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0o644); err != nil {
		t.Fatal(err)
	}
	r := runCLD(ctx, t, bin, env, "upload", file, "--folder", "f", "--json")
	noSecret(t, "upload", r)
	var recs []map[string]any
	if err := json.Unmarshal([]byte(r.stdout), &recs); r.code != 0 || err != nil || len(recs) != 1 ||
		recs[0]["public_id"] != "f/photo" || recs[0]["existing"] != false || recs[0]["file"] != file {
		t.Fatalf("upload: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	if !strings.HasPrefix(lastLine(r.stderr), `{"ok":true`) {
		t.Errorf("upload: last stderr line %q", lastLine(r.stderr))
	}
	reqs := api.requests()
	if len(reqs) != 1 || reqs[0].file != "photo.jpg" || reqs[0].fileSize != int64(len(data)) {
		t.Fatalf("upload: server saw %+v", reqs)
	}
	for k, want := range map[string]string{"folder": "f", "api_key": e2eKey, "use_filename": "1", "unique_filename": "0", "overwrite": "0"} {
		if v := reqs[0].params[k]; len(v) != 1 || v[0] != want {
			t.Errorf("upload field %s = %q, want %q", k, v, want)
		}
	}
	for _, k := range []string{"timestamp", "signature"} {
		if len(reqs[0].params[k]) != 1 || reqs[0].params[k][0] == "" {
			t.Errorf("upload field %s missing", k)
		}
	}

	// ls -q streams both pages.
	r = runCLD(ctx, t, bin, env, "ls", "f", "-q")
	noSecret(t, "ls -q", r)
	if r.code != 0 || r.stdout != "f/one\nf/two\nf/three\n" || len(api.requests()) != 3 {
		t.Errorf("ls f -q: exit %d, stdout %q, stderr %q, %d requests", r.code, r.stdout, r.stderr, len(api.requests()))
	}

	// cld ls f -q | cld rm - --yes --json, through a real OS pipe.
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	ls := exec.CommandContext(ctx, bin, "ls", "f", "-q")
	rm := exec.CommandContext(ctx, bin, "rm", "-", "--yes", "--json")
	ls.Env, rm.Env = env, env
	var lsErr, rmOut, rmErr bytes.Buffer
	ls.Stdout, ls.Stderr = pw, &lsErr
	rm.Stdin, rm.Stdout, rm.Stderr = pr, &rmOut, &rmErr
	if err := ls.Start(); err != nil {
		t.Fatal(err)
	}
	if err := rm.Start(); err != nil {
		t.Fatal(err)
	}
	_ = pw.Close() // the children hold their own ends
	_ = pr.Close()
	lsWait, rmWait := ls.Wait(), rm.Wait()
	if lsWait != nil || rmWait != nil {
		t.Fatalf("pipe: ls %v (%q), rm %v (%q)", lsWait, lsErr.String(), rmWait, rmErr.String())
	}
	noSecret(t, "pipe ls", e2eRun{"", lsErr.String(), 0})
	noSecret(t, "pipe rm", e2eRun{rmOut.String(), rmErr.String(), 0})
	reqs = api.requests()
	del := reqs[len(reqs)-1]
	if del.method != http.MethodDelete || del.path != "/v1_1/demo/resources/image/upload" ||
		strings.Join(del.params["public_ids"], ",") != "f/one,f/two,f/three" {
		t.Errorf("pipe: last request %+v", del)
	}
	if line := lastLine(rmErr.String()); !strings.HasPrefix(line, `{"ok":true,`) || !strings.Contains(line, `"items":{"total":3,"succeeded":3,"failed":0}`) {
		t.Errorf("pipe: rm summary line %q", line)
	}
	if strings.Count(rmOut.String(), `"result":"removed"`) != 3 {
		t.Errorf("pipe: rm stdout %q", rmOut.String())
	}

	// rm off a terminal without --yes: USAGE, exit 2, nothing sent.
	before := len(api.requests())
	r = runCLD(ctx, t, bin, env, "rm", "x", "--no-input")
	noSecret(t, "rm --no-input", r)
	if r.code != 2 || r.stdout != "" || !strings.Contains(r.stderr, "--yes") || len(api.requests()) != before {
		t.Errorf("rm x --no-input: exit %d, stdout %q, stderr %q, %d new requests", r.code, r.stdout, r.stderr, len(api.requests())-before)
	}

	// url prints only the URL and sends nothing.
	r = runCLD(ctx, t, bin, env, "url", "f/sample", "c_fill,w_100")
	noSecret(t, "url", r)
	if r.code != 0 || r.stdout != "https://res.cloudinary.com/demo/image/upload/c_fill,w_100/v1/f/sample\n" || len(api.requests()) != before {
		t.Errorf("url: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
}

// TestE2ECompat runs the old grammar in the built binary against a local server: an admin read
// prints the server's body unchanged, with the hint on stderr; an uploader upload sends the
// signed multipart request the old CLI sent.
func TestE2ECompat(t *testing.T) {
	if testing.Short() {
		t.Skip("built-binary test runs `go build`; skipped under -short")
	}
	ctx, cancel := context.WithTimeout(context.Background(), e2eTimeout)
	defer cancel()
	bin := buildCLD(ctx, t)

	const listBody = "{\"resources\":[{\"public_id\":\"a\"}],  \"rate\": 1}"
	const uploadBody = `{"public_id":"old","tags":["a","b"]}`
	var mu sync.Mutex
	var seen []string
	var uploadParams map[string][]string
	var uploadFile string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, req.Method+" "+req.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		switch {
		case req.Method == http.MethodGet && req.URL.Path == "/v1_1/demo/resources/image":
			_, _ = w.Write([]byte(listBody))
		case req.Method == http.MethodPost && req.URL.Path == "/v1_1/demo/auto/upload":
			if err := req.ParseMultipartForm(1 << 20); err == nil {
				uploadParams = req.MultipartForm.Value
				for _, fh := range req.MultipartForm.File["file"] {
					uploadFile = fmt.Sprintf("%s:%d", fh.Filename, fh.Size)
				}
			}
			_, _ = w.Write([]byte(uploadBody))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"message":"Not found"}}`))
		}
	}))
	defer srv.Close()
	env := e2eEnv(t, dummyURL(srv.URL))

	r := runCLD(ctx, t, bin, env, "admin", "resources", "max_results=2", "--json")
	if r.code != 0 || r.stdout != listBody+"\n" || !strings.Contains(lastLine(r.stderr), "New form: cld ls") {
		t.Errorf("admin resources: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	noSecret(t, "admin resources", r)

	sample, err := filepath.Abs(filepath.Join("..", "..", "testdata", "assets", "sample.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(sample)
	if err != nil {
		t.Fatal(err)
	}
	r = runCLD(ctx, t, bin, env, "uploader", "upload", sample, "public_id=old", "tags=a,b", "--json")
	if r.code != 0 || r.stdout != uploadBody+"\n" {
		t.Errorf("uploader upload: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	noSecret(t, "uploader upload", r)

	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 2 || seen[0] != "GET /v1_1/demo/resources/image?max_results=2" || seen[1] != "POST /v1_1/demo/auto/upload" {
		t.Errorf("server saw %q", seen)
	}
	if uploadFile != fmt.Sprintf("%s:%d", filepath.Base(sample), info.Size()) || uploadParams["public_id"][0] != "old" ||
		uploadParams["tags"][0] != "a,b" || uploadParams["api_key"][0] != e2eKey || len(uploadParams["signature"]) != 1 {
		t.Errorf("upload: file %q, params %v", uploadFile, uploadParams)
	}
}

// The bulk commands in the built binary.

// bulkServer stands for one product environment in the bulk tests: it records every request
// with its parameters (query, and a JSON, form or multipart body) and answers with answer, or
// 404 when answer gives nil. delay, when set, is slept before answering an upload.
type bulkServer struct {
	mu     sync.Mutex
	seen   []taskRequest
	answer func(r taskRequest) (status int, body any)
	delay  time.Duration
}

func (s *bulkServer) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r := taskRequest{method: req.Method, path: req.URL.Path, params: map[string][]string{}}
	for k, v := range req.URL.Query() {
		r.params[k] = v
	}
	switch ct := req.Header.Get("Content-Type"); {
	case strings.HasPrefix(ct, "multipart/"):
		if err := req.ParseMultipartForm(1 << 20); err == nil {
			for k, v := range req.MultipartForm.Value {
				r.params[k] = v
			}
			if fh := req.MultipartForm.File["file"]; len(fh) == 1 {
				r.file, r.fileSize = fh[0].Filename, fh[0].Size
				if f, err := fh[0].Open(); err == nil {
					r.data, _ = io.ReadAll(f)
					_ = f.Close()
				}
			}
		}
	case strings.HasPrefix(ct, "application/x-www-form-urlencoded"):
		if err := req.ParseForm(); err == nil {
			for k, v := range req.PostForm {
				r.params[k] = v
			}
		}
	case strings.HasPrefix(ct, "application/json"):
		var doc map[string]any
		_ = json.NewDecoder(req.Body).Decode(&doc)
		for k, v := range doc {
			if list, ok := v.([]any); ok {
				for _, e := range list {
					r.params[k] = append(r.params[k], fmt.Sprint(e))
				}
				continue
			}
			r.params[k] = []string{fmt.Sprint(v)}
		}
	}
	s.mu.Lock()
	s.seen = append(s.seen, r)
	s.mu.Unlock()
	if s.delay > 0 && strings.HasSuffix(r.path, "/upload") {
		time.Sleep(s.delay) // the fixed per-request delay of the workers test's local server
	}
	status, body := http.StatusNotFound, any(map[string]any{"error": map[string]any{"message": "Not found"}})
	if s.answer != nil {
		if st, b := s.answer(r); b != nil {
			status, body = st, b
		}
	}
	if raw, ok := body.(rawBody); ok {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(status)
		_, _ = w.Write(raw)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (s *bulkServer) requests() []taskRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]taskRequest(nil), s.seen...)
}

// uploads returns the upload requests s saw.
func (s *bulkServer) uploads() []taskRequest {
	var out []taskRequest
	for _, r := range s.requests() {
		if r.method == http.MethodPost && strings.HasSuffix(r.path, "/upload") {
			out = append(out, r)
		}
	}
	return out
}

// signatureOK reports whether r's signature is the Cloudinary API signature of its parameters
// with secret, computed here independently of cld's own signing code: every sent parameter but
// file, api_key, signature, resource_type and cloud_name, as key=value with & written %26,
// sorted, joined with &, then the secret appended, hashed with SHA-1 in hex.
func signatureOK(r taskRequest, secret string) bool {
	var pairs []string
	for k, v := range r.params {
		switch k {
		case "file", "api_key", "signature", "resource_type", "cloud_name":
			continue
		}
		pairs = append(pairs, strings.ReplaceAll(k+"="+strings.Join(v, ","), "&", "%26"))
	}
	slices.Sort(pairs)
	sum := sha1.Sum([]byte(strings.Join(pairs, "&") + secret))
	got := r.params["signature"]
	return len(got) == 1 && got[0] == hex.EncodeToString(sum[:])
}

// bulkTree writes files (relative paths, "/"-separated) under a fresh directory, each a copy of
// testdata/assets/sample.jpg, and returns the directory.
func bulkTree(t *testing.T, files ...string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "assets", "sample.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, f := range files {
		p := filepath.Join(dir, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// uploadAnswer answers config?settings=true with dynamic folder mode and an upload with the
// asset, or 400 for a file named reject.
func uploadAnswer(reject string) func(r taskRequest) (int, any) {
	return func(r taskRequest) (int, any) {
		switch {
		case r.method == http.MethodGet && r.path == "/v1_1/demo/config":
			return 200, map[string]any{"settings": map[string]any{"folder_mode": "dynamic"}}
		case r.method == http.MethodPost && r.path == "/v1_1/demo/auto/upload":
			if r.file == reject {
				return 400, map[string]any{"error": map[string]any{"message": "Invalid image file"}}
			}
			name := strings.TrimSuffix(r.file, filepath.Ext(r.file))
			return 200, map[string]any{"public_id": "rnd-" + name, "resource_type": "image", "type": "upload",
				"bytes": r.fileSize, "asset_folder": strings.Join(r.params["asset_folder"], ","), "existing": false}
		}
		return 0, nil
	}
}

// TestE2EUploadDir runs the built `cld upload_dir` against a local server: four files in two
// sub-folders are uploaded, each signed with its asset folder, and a hidden folder and a hidden
// file are left out; one file the server rejects makes the run PARTIAL (exit 11) with every
// outcome listed.
func TestE2EUploadDir(t *testing.T) {
	if testing.Short() {
		t.Skip("built-binary test runs `go build`; skipped under -short")
	}
	ctx, cancel := context.WithTimeout(context.Background(), e2eTimeout)
	defer cancel()
	bin := buildCLD(ctx, t)
	root := bulkTree(t, "photos/shoes/a.jpg", "photos/shoes/b.jpg", "photos/hats/c.jpg", "photos/hats/d.jpg",
		"photos/.git/hidden.jpg", "photos/hats/.secret.jpg")
	dir := filepath.Join(root, "photos")

	api := &bulkServer{answer: uploadAnswer("")}
	srv := httptest.NewServer(api)
	defer srv.Close()
	env := e2eEnv(t, dummyURL(srv.URL))

	r := runCLD(ctx, t, bin, env, "upload_dir", dir, "-f", "products", "--json")
	noSecret(t, "upload_dir", r)
	var outcomes []map[string]any
	if err := json.Unmarshal([]byte(r.stdout), &outcomes); r.code != 0 || err != nil || len(outcomes) != 4 {
		t.Fatalf("upload_dir: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	// Outcomes are in sorted path order, whatever order the workers finished in.
	wantIDs := []string{"hats/c.jpg", "hats/d.jpg", "shoes/a.jpg", "shoes/b.jpg"}
	for i, o := range outcomes {
		if o["id"] != filepath.Join(dir, filepath.FromSlash(wantIDs[i])) || o["ok"] != true || o["action"] != "uploaded" ||
			o["public_id"] != "rnd-"+strings.TrimSuffix(filepath.Base(wantIDs[i]), ".jpg") {
			t.Errorf("outcome %d: %v", i, o)
		}
	}
	if line := lastLine(r.stderr); !strings.HasPrefix(line, `{"ok":true,`) || !strings.Contains(line, `"items":{"total":4,"succeeded":4,"failed":0}`) {
		t.Errorf("summary line %q", line)
	}
	ups := api.uploads()
	if len(ups) != 4 {
		t.Fatalf("server saw %d uploads, want 4: %+v", len(ups), ups)
	}
	folders := map[string]string{}
	for _, u := range ups {
		folders[u.file] = strings.Join(u.params["asset_folder"], ",")
		for k, want := range map[string]string{"api_key": e2eKey, "use_filename_as_display_name": "1"} {
			if v := u.params[k]; len(v) != 1 || v[0] != want {
				t.Errorf("%s: field %s = %q, want %q", u.file, k, v, want)
			}
		}
		if !signatureOK(u, e2eSecret) {
			t.Errorf("%s: the signature does not verify with the secret: %v", u.file, u.params)
		}
		if u.fileSize != 685 {
			t.Errorf("%s: %d bytes sent", u.file, u.fileSize)
		}
	}
	want := map[string]string{"a.jpg": "products/photos/shoes", "b.jpg": "products/photos/shoes",
		"c.jpg": "products/photos/hats", "d.jpg": "products/photos/hats"}
	if fmt.Sprint(folders) != fmt.Sprint(want) {
		t.Errorf("asset folders %v, want %v (hidden files left out)", folders, want)
	}

	// One file rejected: PARTIAL, exit 11, every outcome on stdout.
	api2 := &bulkServer{answer: uploadAnswer("b.jpg")}
	srv2 := httptest.NewServer(api2)
	defer srv2.Close()
	r = runCLD(ctx, t, bin, e2eEnv(t, dummyURL(srv2.URL)), "upload_dir", dir, "-f", "products", "--json")
	noSecret(t, "upload_dir partial", r)
	outcomes = nil
	if err := json.Unmarshal([]byte(r.stdout), &outcomes); r.code != 11 || err != nil || len(outcomes) != 4 {
		t.Fatalf("partial: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	for i, o := range outcomes {
		if wantOK := wantIDs[i] != "shoes/b.jpg"; o["ok"] != wantOK {
			t.Errorf("partial outcome %d: %v", i, o)
		}
	}
	if line := lastLine(r.stderr); !strings.Contains(line, `"code":"PARTIAL"`) || !strings.Contains(line, `"failed":1`) {
		t.Errorf("partial summary line %q", line)
	}
}

// TestE2EClone runs the built `cld clone` with two local servers standing for the source and
// the target: the target, a saved configuration, receives signed uploads whose signatures
// verify with the target's secret (never the source's); a target address on the command line
// whose ping fails is on neither stream, nor is its secret.
func TestE2EClone(t *testing.T) {
	if testing.Short() {
		t.Skip("built-binary test runs `go build`; skipped under -short")
	}
	ctx, cancel := context.WithTimeout(context.Background(), e2eTimeout)
	defer cancel()
	bin := buildCLD(ctx, t)
	const (
		targetKey    = "999988887777666"
		targetSecret = "targetE2EsecretTARGET000001"
	)

	source := &bulkServer{answer: func(r taskRequest) (int, any) {
		if r.method == http.MethodPost && r.path == "/v1_1/demo/resources/search" {
			asset := func(id string) map[string]any {
				return map[string]any{"public_id": id, "resource_type": "image", "type": "upload", "format": "jpg",
					"secure_url": "https://res.cloudinary.com/demo/image/upload/v1/" + id + ".jpg", "tags": []any{"x"},
					"display_name": id, "asset_folder": "cat"}
			}
			return 200, map[string]any{"total_count": 2, "resources": []any{asset("one"), asset("two")}}
		}
		return 0, nil
	}}
	target := &bulkServer{answer: func(r taskRequest) (int, any) {
		switch {
		case r.method == http.MethodGet && r.path == "/v1_1/other/ping":
			return 200, map[string]any{"status": "ok"}
		case r.method == http.MethodPost && r.path == "/v1_1/other/image/upload":
			return 200, map[string]any{"public_id": strings.Join(r.params["public_id"], ""), "existing": false}
		}
		return 0, nil
	}}
	src, dst := httptest.NewServer(source), httptest.NewServer(target)
	defer src.Close()
	defer dst.Close()
	targetURL := "cloudinary://" + targetKey + ":" + targetSecret + "@other?upload_prefix=" + url.QueryEscape(dst.URL)
	env := e2eEnv(t, dummyURL(src.URL))
	home := strings.TrimPrefix(env[2], "CLOUDINARY_HOME=")
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"target": "`+targetURL+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	noTarget := func(where string, r e2eRun) {
		t.Helper()
		noSecret(t, where, r)
		for _, v := range []string{targetSecret, targetURL, base64.StdEncoding.EncodeToString([]byte(targetKey + ":" + targetSecret))} {
			if strings.Contains(r.stdout, v) || strings.Contains(r.stderr, v) {
				t.Errorf("%s: the target's secret reached a stream: stdout %q, stderr %q", where, r.stdout, r.stderr)
			}
		}
	}

	r := runCLD(ctx, t, bin, env, "clone", "target", "-se", "tags=x", "-F", "--json")
	noTarget("clone", r)
	var outcomes []map[string]any
	if err := json.Unmarshal([]byte(r.stdout), &outcomes); r.code != 0 || err != nil || len(outcomes) != 2 ||
		outcomes[0]["id"] != "one" || outcomes[0]["action"] != "copied" || outcomes[1]["id"] != "two" {
		t.Fatalf("clone: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	if s := source.requests(); len(s) != 1 || s[0].params["expression"][0] != "tags=x AND (type:upload OR type:private OR type:authenticated)" {
		t.Errorf("source saw %+v", s)
	}
	ups := target.uploads()
	if len(ups) != 2 {
		t.Fatalf("target saw %d uploads, want 2: %+v", len(ups), target.requests())
	}
	for _, u := range ups {
		if u.params["api_key"][0] != targetKey || !signatureOK(u, targetSecret) {
			t.Errorf("upload %v does not verify with the target's secret", u.params)
		}
		if signatureOK(u, e2eSecret) {
			t.Errorf("upload %v is signed with the source's secret", u.params)
		}
		for k, v := range u.params {
			if strings.Contains(strings.Join(v, ","), e2eSecret) {
				t.Errorf("upload field %s carries the source's secret", k)
			}
		}
		if u.params["overwrite"][0] != "0" || !strings.HasPrefix(u.params["file"][0], "https://res.cloudinary.com/demo/") {
			t.Errorf("upload %v", u.params)
		}
	}

	// A target address whose ping fails: AUTH_INVALID, and the address is on neither stream.
	refusing := &bulkServer{answer: func(r taskRequest) (int, any) {
		return 401, map[string]any{"error": map[string]any{"message": "Invalid api_key " + targetKey + " secret " + targetSecret}}
	}}
	bad := httptest.NewServer(refusing)
	defer bad.Close()
	badURL := "cloudinary://" + targetKey + ":" + targetSecret + "@other?upload_prefix=" + url.QueryEscape(bad.URL)
	before := len(source.requests())
	for _, mode := range [][]string{nil, {"--json"}, {"-q"}} {
		args := append([]string{"clone", badURL, "-F"}, mode...)
		r := runCLD(ctx, t, bin, env, args...)
		noTarget(fmt.Sprintf("clone <address> %q", mode), r)
		if strings.Contains(r.stdout+r.stderr, "other?upload_prefix") || r.code != 3 || r.stdout != "" {
			t.Errorf("clone <address> %q: exit %d, stdout %q, stderr %q", mode, r.code, r.stdout, r.stderr)
		}
	}
	if len(source.requests()) != before {
		t.Errorf("the source was searched although the target failed its check")
	}
}

// TestE2ERegenNeedsConfirmation: `cld regen_derived <t> --no-input` without -F or --yes exits 2
// naming them, and no explicit call is sent.
func TestE2ERegenNeedsConfirmation(t *testing.T) {
	if testing.Short() {
		t.Skip("built-binary test runs `go build`; skipped under -short")
	}
	ctx, cancel := context.WithTimeout(context.Background(), e2eTimeout)
	defer cancel()
	bin := buildCLD(ctx, t)
	api := &bulkServer{answer: func(r taskRequest) (int, any) {
		if r.method == http.MethodGet && strings.HasPrefix(r.path, "/v1_1/demo/transformations/") {
			return 200, map[string]any{"named": false, "derived": []any{
				map[string]any{"public_id": "a", "resource_type": "image", "type": "upload"}}}
		}
		return 200, map[string]any{"eager": []any{}}
	}}
	srv := httptest.NewServer(api)
	defer srv.Close()
	r := runCLD(ctx, t, bin, e2eEnv(t, dummyURL(srv.URL)), "regen_derived", "c_fill,w_10", "--no-input")
	noSecret(t, "regen_derived", r)
	if r.code != 2 || r.stdout != "" || !strings.Contains(r.stderr, "-F") || !strings.Contains(r.stderr, "--yes") {
		t.Errorf("exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	for _, req := range api.requests() {
		if strings.HasSuffix(req.path, "/explicit") {
			t.Errorf("an explicit call was sent: %+v", req)
		}
	}
}

// TestE2EUploadDirWorkers: small files against a local server that delays each upload
// by a fixed time finish with -w 30 in under a third of the time of -w 1. The delay is large
// enough that the -w 1 run is dominated by it (files x delay), so the ratio is far from the
// threshold even on a loaded machine; both times are logged.
func TestE2EUploadDirWorkers(t *testing.T) {
	if testing.Short() {
		t.Skip("built-binary test runs `go build`; skipped under -short")
	}
	ctx, cancel := context.WithTimeout(context.Background(), e2eTimeout)
	defer cancel()
	bin := buildCLD(ctx, t)
	const files, delay = 200, 30 * time.Millisecond
	names := make([]string, files)
	for i := range names {
		names[i] = fmt.Sprintf("many/f%03d.jpg", i)
	}
	dir := filepath.Join(bulkTree(t, names...), "many")
	timed := func(workers string) time.Duration {
		api := &bulkServer{answer: uploadAnswer(""), delay: delay}
		srv := httptest.NewServer(api)
		defer srv.Close()
		env := e2eEnv(t, dummyURL(srv.URL))
		start := time.Now()
		r := runCLD(ctx, t, bin, env, "upload_dir", dir, "-w", workers, "-fm", "dynamic", "--quiet")
		took := time.Since(start)
		if r.code != 0 || len(api.uploads()) != files {
			t.Fatalf("-w %s: exit %d, %d uploads, stderr %q", workers, r.code, len(api.uploads()), r.stderr)
		}
		return took
	}
	t1 := timed("1")
	t30 := timed("30")
	t.Logf("workers: %d files, %v per upload: -w 1 took %v, -w 30 took %v (%.1fx)", files, delay, t1, t30, float64(t1)/float64(t30))
	if t30*3 >= t1 {
		t.Errorf("-w 30 took %v, -w 1 took %v: want under a third", t30, t1)
	}
}

// syncCloud is a local server standing for one cloud in fixed folder mode, for the sync tests:
// it stores what is uploaded (public ID from folder and file name, as use_filename does, the
// extension kept for raw files), lists it through the Search API only once indexed is set (the
// index lags uploads), answers resources/by_asset_ids at once, deletes, and serves each stored
// original from the signed download endpoint. Every request is recorded.
type syncCloud struct {
	bulkServer
	mu2     sync.Mutex
	indexed bool
	listAll bool                  // search lists every asset, whatever the folder (hostile names)
	assets  map[string]*syncAsset // by public ID
	next    int
}

type syncAsset struct {
	id, publicID, format, resourceType, folder string
	data                                       []byte
}

func (a *syncAsset) record() map[string]any {
	sum := md5.Sum(a.data) //nolint:gosec // the service's etag
	return map[string]any{"asset_id": a.id, "public_id": a.publicID, "format": a.format, "resource_type": a.resourceType,
		"type": "upload", "folder": a.folder, "etag": hex.EncodeToString(sum[:]), "bytes": len(a.data),
		"created_at": "2026-11-18T10:00:00Z"}
}

func newSyncCloud() *syncCloud {
	c := &syncCloud{assets: map[string]*syncAsset{}}
	c.answer = c.respond
	return c
}

// add stores an asset as if uploaded earlier.
func (c *syncCloud) add(publicID, format, rt, folder string, data []byte) {
	c.mu2.Lock()
	defer c.mu2.Unlock()
	c.next++
	c.assets[publicID] = &syncAsset{id: fmt.Sprintf("a%031d", c.next), publicID: publicID, format: format,
		resourceType: rt, folder: folder, data: data}
}

// writeRequests are the requests that change something: uploads and deletions.
func (c *syncCloud) writeRequests() []taskRequest {
	var out []taskRequest
	for _, r := range c.requests() {
		if r.method == http.MethodDelete || (r.method == http.MethodPost && strings.HasSuffix(r.path, "/upload")) {
			out = append(out, r)
		}
	}
	return out
}

func (c *syncCloud) respond(r taskRequest) (int, any) {
	c.mu2.Lock()
	defer c.mu2.Unlock()
	one := func(k string) string { return strings.Join(r.params[k], ",") }
	switch {
	case r.method == http.MethodPost && r.path == "/v1_1/demo/resources/search":
		list := []any{}
		if c.indexed {
			prefix := strings.TrimSuffix(strings.TrimPrefix(one("expression"), `folder:"`), `/*"`) + "/"
			for _, a := range c.assets {
				if c.listAll || strings.HasPrefix(a.publicID, prefix) {
					list = append(list, a.record())
				}
			}
		}
		return 200, map[string]any{"total_count": len(list), "resources": list}
	case r.method == http.MethodGet && r.path == "/v1_1/demo/resources/by_asset_ids":
		list := []any{}
		for _, id := range r.params["asset_ids[]"] {
			for _, a := range c.assets {
				if a.id == id {
					list = append(list, a.record())
				}
			}
		}
		for _, id := range r.params["asset_ids"] {
			for _, a := range c.assets {
				if a.id == id {
					list = append(list, a.record())
				}
			}
		}
		return 200, map[string]any{"resources": list}
	case r.method == http.MethodPost && r.path == "/v1_1/demo/folders/search":
		return 200, map[string]any{"total_count": 1, "folders": []any{map[string]any{"path": "products"}}}
	case r.method == http.MethodPost && r.path == "/v1_1/demo/auto/upload":
		ext := strings.TrimPrefix(filepath.Ext(r.file), ".")
		stem, rt, format := strings.TrimSuffix(r.file, filepath.Ext(r.file)), "image", ext
		if ext == "txt" {
			stem, rt, format = r.file, "raw", ""
		}
		pid := stem
		if f := one("folder"); f != "" {
			pid = f + "/" + stem
		}
		c.next++
		a := &syncAsset{id: fmt.Sprintf("a%031d", c.next), publicID: pid, format: format, resourceType: rt,
			folder: one("folder"), data: r.data}
		if old, ok := c.assets[pid]; ok {
			a.id = old.id
		}
		c.assets[pid] = a
		return 200, a.record()
	case r.method == http.MethodDelete && strings.HasPrefix(r.path, "/v1_1/demo/resources/"):
		deleted := map[string]any{}
		for _, id := range r.params["public_ids"] {
			delete(c.assets, id)
			deleted[id] = "deleted"
		}
		return 200, map[string]any{"deleted": deleted, "partial": false}
	case r.method == http.MethodGet && strings.HasSuffix(r.path, "/download"):
		if a, ok := c.assets[one("public_id")]; ok {
			return 200, rawBody(a.data)
		}
		return 404, map[string]any{"error": map[string]any{"message": "Not found"}}
	}
	return 0, nil
}

// rawBody is a response body sent as it is, not as JSON.
type rawBody []byte

// syncTree writes files (relative path to content) under dir.
func syncTree(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// treeOf returns every file under dir (relative "/" path to content) and every directory.
func treeOf(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			out[rel+"/"] = ""
			return nil
		}
		data, err := os.ReadFile(p)
		out[rel] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestE2ESync runs the built `cld sync` against a local server standing for the cloud: a push of
// a small tree; an immediate repeat push that uploads nothing though search still lists nothing
// (the record and by_asset_ids); a dry run that writes nothing on either side; remote-only files
// off a terminal without --force or --keep-unique (exit 2, no write); a pull into an empty
// folder, byte for byte; and hostile remote names on pull, which fail without writing anything
// outside the local folder.
func TestE2ESync(t *testing.T) {
	if testing.Short() {
		t.Skip("built-binary test runs `go build`; skipped under -short")
	}
	ctx, cancel := context.WithTimeout(context.Background(), e2eTimeout)
	defer cancel()
	bin := buildCLD(ctx, t)
	cloud := newSyncCloud()
	srv := httptest.NewServer(cloud)
	defer srv.Close()
	env := e2eEnv(t, dummyURL(srv.URL), cacheEnv(t.TempDir())...)
	files := map[string]string{"a.jpg": "jpeg A", "shoes/b.jpg": "jpeg B", "shoes/c.png": "png C", "docs/notes.txt": "plain text"}
	local := filepath.Join(t.TempDir(), "site")
	syncTree(t, local, files)
	push := func(extra ...string) e2eRun {
		t.Helper()
		r := runCLD(ctx, t, bin, env, append([]string{"sync", local, "products", "--push", "-fm", "fixed", "--json"}, extra...)...)
		noSecret(t, fmt.Sprintf("sync --push %q", extra), r)
		return r
	}

	// Push: every file uploaded under products, in its sub-folder.
	r := push()
	var outcomes []map[string]any
	if err := json.Unmarshal([]byte(r.stdout), &outcomes); r.code != 0 || err != nil || len(outcomes) != 4 {
		t.Fatalf("push: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	ups := cloud.uploads()
	folders := map[string]string{}
	for _, u := range ups {
		folders[u.file] = strings.Join(u.params["folder"], ",")
		if !signatureOK(u, e2eSecret) {
			t.Errorf("%s: the signature does not verify", u.file)
		}
	}
	if want := map[string]string{"a.jpg": "products", "b.jpg": "products/shoes", "c.png": "products/shoes", "notes.txt": "products/docs"}; fmt.Sprint(folders) != fmt.Sprint(want) {
		t.Errorf("push: folders %v, want %v", folders, want)
	}

	// An immediate repeat push: search still lists nothing; nothing is uploaded.
	before := len(cloud.writeRequests())
	r = push()
	if r.code != 0 || len(cloud.writeRequests()) != before || !strings.Contains(lastLine(r.stderr), `"ok":true`) {
		t.Errorf("repeat push: exit %d, %d new writes, stdout %q, stderr %q", r.code, len(cloud.writeRequests())-before, r.stdout, r.stderr)
	}
	sawConfirm := false
	for _, req := range cloud.requests() {
		sawConfirm = sawConfirm || req.path == "/v1_1/demo/resources/by_asset_ids"
	}
	if !sawConfirm {
		t.Error("repeat push: the recorded assets were not checked with by_asset_ids")
	}

	// The index catches up; a remote-only asset appears; a local file changes.
	cloud.mu2.Lock()
	cloud.indexed = true
	cloud.mu2.Unlock()
	cloud.add("products/extra", "jpg", "image", "products", []byte("remote only"))
	syncTree(t, local, map[string]string{"a.jpg": "jpeg A, changed"})
	localBefore := treeOf(t, local)

	// --dry-run: no write on either side, nothing asked.
	before = len(cloud.writeRequests())
	r = push("--dry-run", "--no-input")
	if r.code != 0 || len(cloud.writeRequests()) != before || !strings.Contains(r.stdout, `"would upload"`) ||
		!strings.Contains(r.stdout, `"would delete"`) {
		t.Errorf("dry run: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	if got := treeOf(t, local); fmt.Sprint(got) != fmt.Sprint(localBefore) {
		t.Errorf("dry run changed the local folder: %v", got)
	}

	// Remote-only files off a terminal without --force or --keep-unique: exit 2, no write.
	r = push("--no-input")
	if r.code != 2 || r.stdout != "" || !strings.Contains(r.stderr, "--force") || !strings.Contains(r.stderr, "--keep-unique") ||
		len(cloud.writeRequests()) != before {
		t.Errorf("remote-only without -F: exit %d, %d writes, stderr %q", r.code, len(cloud.writeRequests())-before, r.stderr)
	}

	// With --force: the changed file uploaded, the remote-only asset deleted.
	r = push("--force")
	if r.code != 0 || len(cloud.writeRequests()) != before+2 {
		t.Errorf("push --force: exit %d, %d writes, stdout %q", r.code, len(cloud.writeRequests())-before, r.stdout)
	}

	// Pull into an empty folder: every file, byte for byte; nothing else written.
	pulled := filepath.Join(t.TempDir(), "copy")
	r = runCLD(ctx, t, bin, env, "sync", pulled, "products", "--pull", "-fm", "fixed", "--json")
	noSecret(t, "pull", r)
	want := map[string]string{"./": ""}
	for name, content := range files {
		want[name] = content
	}
	want["a.jpg"] = "jpeg A, changed"
	want["shoes/"], want["docs/"] = "", ""
	if got := treeOf(t, pulled); r.code != 0 || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("pull: exit %d, stderr %q\n got %v\nwant %v", r.code, r.stderr, got, want)
	}
	for _, req := range cloud.requests() {
		if strings.HasSuffix(req.path, "/download") && (len(req.params["signature"]) != 1 || len(req.params["api_key"]) != 1) {
			t.Errorf("an unsigned download: %+v", req.params)
		}
	}
	if strings.Contains(r.stdout+r.stderr, "signature=") {
		t.Errorf("a signed download URL reached a stream")
	}

	// Hostile remote names: each a failed item; nothing written outside the local folder.
	hostile := newSyncCloud()
	hostile.indexed, hostile.listAll = true, true
	hostile.add("products/../x", "jpg", "image", "products", []byte("escape 1"))
	hostile.add("/etc/abs", "jpg", "image", "products", []byte("escape 2"))
	hostile.add(`products/back\slash`, "jpg", "image", "products", []byte("escape 3"))
	hostile.add("products/fine", "jpg", "image", "products", []byte("fine"))
	hsrv := httptest.NewServer(hostile)
	defer hsrv.Close()
	parent := t.TempDir()
	target := filepath.Join(parent, "in")
	r = runCLD(ctx, t, bin, e2eEnv(t, dummyURL(hsrv.URL), cacheEnv(t.TempDir())...),
		"sync", target, "products", "--pull", "-fm", "fixed", "--json")
	noSecret(t, "hostile pull", r)
	outcomes = nil
	_ = json.Unmarshal([]byte(r.stdout), &outcomes)
	failed := 0
	for _, o := range outcomes {
		if o["ok"] != true {
			failed++
		}
	}
	if r.code != 11 || failed != 3 {
		t.Errorf("hostile pull: exit %d, %d failed, stdout %q, stderr %q", r.code, failed, r.stdout, r.stderr)
	}
	if got := treeOf(t, parent); fmt.Sprint(got) != fmt.Sprint(map[string]string{"./": "", "in/": "", "in/fine.jpg": "fine"}) {
		t.Errorf("hostile pull wrote %v", got)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(parent), "x.jpg")); err == nil {
		t.Error("hostile pull wrote x.jpg outside the local folder")
	}
}
