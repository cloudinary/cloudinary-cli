package live

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif" // decoders for delivered images
	"image/jpeg"
	"image/png"
	"io"
	mrand "math/rand"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/cli"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// skipReason is why the live pass does not run by default.
const skipReason = "set CLD_LIVE=1 and CLOUDINARY_URL to run the live pass"

// maxAdminCalls is the live pass's Admin API budget.
const maxAdminCalls = 100

// bigSize is the multi-part upload's file size: three parts of the default 20,000,000 bytes.
const bigSize = 45_000_000

// creds are the parts of CLOUDINARY_URL the test needs to keep them off its own logs. They are
// never printed.
type creds struct {
	url, key, secret, cloud string
}

// liveCreds skips the test unless CLD_LIVE=1, and fails it when CLD_LIVE=1 but CLOUDINARY_URL
// is missing or unreadable.
//
// Tests must not call the live service by default, so the
// whole pass is opt-in.
func liveCreds(t *testing.T) creds {
	t.Helper()
	if os.Getenv("CLD_LIVE") != "1" {
		t.Skip(skipReason) // the live pass is opt-in
	}
	raw := os.Getenv("CLOUDINARY_URL")
	if raw == "" {
		t.Fatal("CLD_LIVE=1 but CLOUDINARY_URL is not set: " + skipReason)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "cloudinary" || u.User == nil {
		// The error text could quote the address; it is not printed.
		t.Fatal("CLOUDINARY_URL is not a cloudinary://key:secret@cloud address")
	}
	secret, _ := u.User.Password()
	c := creds{url: raw, key: u.User.Username(), secret: secret, cloud: u.Host}
	if c.key == "" || c.secret == "" || c.cloud == "" {
		t.Fatal("CLOUDINARY_URL lacks a key, a secret or a cloud name")
	}
	return c
}

// scrub hides the key, the secret and the whole address in s, for anything the test logs. The
// runner already masks the secret; the key is not secret to the runner (whoami prints it), but
// the live pass never logs it.
func (c creds) scrub(s string) string {
	for _, v := range []string{c.url, c.secret, c.key} {
		if v != "" {
			s = strings.ReplaceAll(s, v, "****")
		}
	}
	return s
}

// recorder is the HTTP sender of every run: it counts requests by kind, records the
// Content-Range of each part sent, can refuse a request before it is sent, and can copy one
// response body. It never logs or keeps request headers or bodies.
type recorder struct {
	inner *http.Client

	mu        sync.Mutex
	admin     int
	uploadAPI int
	delivery  int
	ranges    []string
	block     func(*http.Request) error
	teeWhen   func(*http.Request) bool
	teed      *bytes.Buffer
	rateLimit http.Header
}

func newRecorder() *recorder {
	rt := http.DefaultTransport.(*http.Transport).Clone()
	rt.Proxy = http.ProxyFromEnvironment
	return &recorder{inner: &http.Client{
		Transport: rt,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

// uploadActions are the Upload API's last path segments: /v1_1/<cloud>/<resource_type>/<action>.
var uploadActions = map[string]bool{"upload": true, "destroy": true, "rename": true, "tags": true, "explicit": true}

// kindOf classifies a request: "delivery" (not under /v1_1/), "upload" (the Upload API) or
// "admin" (everything else).
func kindOf(u *url.URL) string {
	if !strings.HasPrefix(u.Path, "/v1_1/") {
		return "delivery"
	}
	segs := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(segs) == 4 && uploadActions[path.Base(u.Path)] {
		return "upload"
	}
	return "admin"
}

// Do counts req, sends it unless block refuses it, and copies the body when teeWhen asks.
func (r *recorder) Do(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	block, tee := r.block, r.teeWhen
	r.mu.Unlock()
	if block != nil {
		if err := block(req); err != nil {
			return nil, err
		}
	}
	kind := kindOf(req.URL)
	r.mu.Lock()
	switch kind {
	case "admin":
		r.admin++
	case "upload":
		r.uploadAPI++
	default:
		r.delivery++
	}
	if cr := req.Header.Get("Content-Range"); cr != "" {
		r.ranges = append(r.ranges, cr)
	}
	r.mu.Unlock()
	resp, err := r.inner.Do(req)
	if err != nil {
		return nil, err
	}
	if kind == "admin" && resp.Header.Get("X-FeatureRateLimit-Limit") != "" {
		h := http.Header{}
		for _, k := range []string{"X-FeatureRateLimit-Limit", "X-FeatureRateLimit-Remaining", "X-FeatureRateLimit-Reset"} {
			h.Set(k, resp.Header.Get(k))
		}
		r.mu.Lock()
		r.rateLimit = h
		r.mu.Unlock()
	}
	if tee != nil && tee(req) {
		buf := new(bytes.Buffer)
		r.mu.Lock()
		r.teed = buf
		r.mu.Unlock()
		resp.Body = teeBody{io.TeeReader(resp.Body, buf), resp.Body}
	}
	return resp, nil
}

// teeBody reads through a TeeReader and closes the original body.
type teeBody struct {
	io.Reader
	c io.Closer
}

func (b teeBody) Close() error { return b.c.Close() }

// counts returns the Admin, Upload API and delivery counts so far.
func (r *recorder) counts() (admin, uploadAPI, delivery int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.admin, r.uploadAPI, r.delivery
}

// set replaces the hooks under the lock.
func (r *recorder) set(block func(*http.Request) error, teeWhen func(*http.Request) bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.block, r.teeWhen, r.teed = block, teeWhen, nil
}

// takeRanges returns the Content-Range values seen since the last call, and forgets them.
func (r *recorder) takeRanges() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.ranges
	r.ranges = nil
	return out
}

// pass is the state the scenarios share.
type pass struct {
	c        creds
	rec      *recorder
	prefix   string
	home     string            // a home directory that does not exist: no saved configurations
	override map[string]string // environment values that replace the process's ("" removes)

	mu      sync.Mutex
	created []created // assets the bulk scenarios made, removed by cleanup (bulk_live_test.go)
}

// lookupEnv is the run's environment: the process's, with p.override applied.
func (p *pass) lookupEnv(key string) (string, bool) {
	if v, ok := p.override[key]; ok {
		return v, v != ""
	}
	return os.LookupEnv(key)
}

// result is one run of cld.
type result struct {
	args           []string
	stdout, stderr string
	code           int
	summary        map[string]any
}

// errCode is the summary's error code, or "".
func (r result) errCode() string {
	e, _ := r.summary["error"].(map[string]any)
	s, _ := e["code"].(string)
	return s
}

// run runs cld in-process through cli.Execute with stdin (not a terminal) and ctx.
func (p *pass) runCtx(ctx context.Context, stdin string, args ...string) result {
	var stdout, stderr bytes.Buffer
	rc := &runctx.Context{
		Stdin:     strings.NewReader(stdin),
		Stdout:    &stdout,
		Stderr:    &stderr,
		LookupEnv: p.lookupEnv,
		HomeDir:   p.home,
		HTTP:      p.rec,
	}
	code := cli.Execute(ctx, rc, args)
	r := result{args: args, stdout: stdout.String(), stderr: stderr.String(), code: code}
	lines := strings.Split(strings.TrimRight(r.stderr, "\n"), "\n")
	if last := lines[len(lines)-1]; strings.HasPrefix(last, "{") {
		_ = json.Unmarshal([]byte(last), &r.summary)
	}
	return r
}

func (p *pass) run(stdin string, args ...string) result {
	return p.runCtx(context.Background(), stdin, args...)
}

// show is a run's command line, exit code and streams, scrubbed of credentials.
func (p *pass) show(r result) string {
	return p.c.scrub(fmt.Sprintf("cld %s\nexit %d\n--- stdout\n%s--- stderr\n%s", strings.Join(r.args, " "), r.code, r.stdout, r.stderr))
}

// want fails t unless r exited with code.
func (p *pass) want(t *testing.T, r result, code int) {
	t.Helper()
	if r.code != code {
		t.Fatalf("want exit %d\n%s", code, p.show(r))
	}
}

// records decodes a --json list.
func (p *pass) records(t *testing.T, r result) []map[string]any {
	t.Helper()
	var out []map[string]any
	dec := json.NewDecoder(strings.NewReader(r.stdout))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		t.Fatalf("stdout is not a JSON list: %v\n%s", err, p.show(r))
	}
	return out
}

// object decodes a --json object.
func (p *pass) object(t *testing.T, r result) map[string]any {
	t.Helper()
	var out map[string]any
	dec := json.NewDecoder(strings.NewReader(r.stdout))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		t.Fatalf("stdout is not a JSON object: %v\n%s", err, p.show(r))
	}
	return out
}

// ids splits -q output into IDs.
func ids(stdout string) []string {
	var out []string
	for _, l := range strings.Split(stdout, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

func TestLive(t *testing.T) {
	c := liveCreds(t)
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	p := &pass{
		c:      c,
		rec:    newRecorder(),
		prefix: "cld-live-" + hex.EncodeToString(b[:]),
		home:   filepath.Join(t.TempDir(), "absent-home"),
	}
	cache := t.TempDir()
	// Credentials come only from CLOUDINARY_URL: no saved configuration can be found, and no
	// summary or cache setting from the developer's shell applies.
	p.override = map[string]string{
		"CLOUDINARY_HOME": p.home,
		"HOME":            p.home,
		"XDG_CACHE_HOME":  cache,
		"CLD_NO_SUMMARY":  "",
	}
	t.Logf("cloud %s, prefix %s", c.cloud, p.prefix)

	// Cleanups run last first: the budget check is registered first so it runs after cleaning.
	t.Cleanup(func() {
		admin, up, del := p.rec.counts()
		t.Logf("requests: %d Admin API, %d Upload API, %d delivery", admin, up, del)
		if admin >= maxAdminCalls {
			t.Errorf("%d Admin API calls; the budget is under %d", admin, maxAdminCalls)
		}
	})
	t.Cleanup(func() { p.cleanup(t) })

	t.Run("whoami", p.whoami)
	t.Run("tasks", p.tasks)
	t.Run("api", p.api)
	t.Run("upload_resume", func(t *testing.T) { p.uploadResume(t, cache) })
	t.Run("rate_limit", p.rateLimit)
	// The bulk commands (bulk_live_test.go).
	t.Run("sync", p.syncPass)
	t.Run("upload_dir", p.uploadDirPass)
	t.Run("regen_derived", p.regenPass)
	t.Run("search_folders", p.searchFoldersPass)
	t.Run("download", p.downloadPass)
}

// whoami: scenario 1.
func (p *pass) whoami(t *testing.T) {
	r := p.run("", "whoami", "--json")
	p.want(t, r, 0)
	if strings.Contains(r.stdout, p.c.secret) || strings.Contains(r.stderr, p.c.secret) {
		t.Fatal("the API secret from CLOUDINARY_URL appears on stdout or stderr")
	}
	o := p.object(t, r)
	if o["status"] != "ok" || o["api_secret"] != "****" || o["cloud_name"] != p.c.cloud {
		t.Fatalf("status %v, api_secret %v, cloud_name %v\n%s", o["status"], o["api_secret"], o["cloud_name"], p.show(r))
	}
	if r.summary["ok"] != true {
		t.Fatalf("summary not ok\n%s", p.show(r))
	}
}

// writeImages writes a PNG and a JPEG into a new directory.
func writeImages(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	img := image.NewRGBA(image.Rect(0, 0, 64, 48))
	for y := 0; y < 48; y++ {
		for x := 0; x < 64; x++ {
			img.Set(x, y, color.RGBA{uint8(x * 4), uint8(y * 5), 128, 255})
		}
	}
	for name, enc := range map[string]func(io.Writer) error{
		"live-a.png": func(w io.Writer) error { return png.Encode(w, img) },
		"live-b.jpg": func(w io.Writer) error { return jpeg.Encode(w, img, nil) },
	} {
		f, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := enc(f); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// fetchImage GETs u with a plain client and decodes the image.
func fetchImage(t *testing.T, u string) image.Config {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := (&http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment}}).Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", u, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status %d (X-Cld-Error %q)", u, resp.StatusCode, resp.Header.Get("X-Cld-Error"))
	}
	cfg, format, err := image.DecodeConfig(resp.Body)
	if err != nil {
		t.Fatalf("GET %s: body is not an image: %v", u, err)
	}
	t.Logf("fetched %s: %s %dx%d", u, format, cfg.Width, cfg.Height)
	return cfg
}

// tags reads an asset's tags from the server's own answer (cld get shows declared fields
// only, and tags is not one).
func (p *pass) tags(t *testing.T, id string) []any {
	t.Helper()
	r := p.run("", "api", "assets", "get-resource-by-public-id", "--resource-type", "image", "--type", "upload", "--public-id", id, "--json")
	p.want(t, r, 0)
	got, _ := p.object(t, r)["tags"].([]any)
	return got
}

// tasks: upload, ls, get, url, download, mv and tag, in sequence.
func (p *pass) tasks(t *testing.T) {
	dir := writeImages(t)
	r := p.run("", "upload", dir, "--folder", p.prefix, "-t", "live", "--json")
	p.want(t, r, 0)
	recs := p.records(t, r)
	if len(recs) != 2 {
		t.Fatalf("upload: %d records, want 2\n%s", len(recs), p.show(r))
	}
	var uploaded []string
	for _, rec := range recs {
		id, _ := rec["public_id"].(string)
		if !strings.HasPrefix(id, p.prefix+"/") || rec["existing"] == true {
			t.Fatalf("upload record %v\n%s", rec, p.show(r))
		}
		uploaded = append(uploaded, id)
	}
	pngID, jpgID := p.prefix+"/live-a", p.prefix+"/live-b"
	for _, want := range []string{pngID, jpgID} {
		if !strings.Contains(strings.Join(uploaded, " "), want) {
			t.Fatalf("upload: no record for %s in %v", want, uploaded)
		}
	}

	r = p.run("", "upload", dir, "--folder", p.prefix, "-t", "live", "--json")
	p.want(t, r, 0)
	for _, rec := range p.records(t, r) {
		if rec["existing"] != true {
			t.Fatalf("second upload: record %v is not existing: true\n%s", rec, p.show(r))
		}
	}

	r = p.run("", "ls", p.prefix, "--json")
	p.want(t, r, 0)
	if n := len(p.records(t, r)); n != 2 {
		t.Fatalf("ls: %d records, want 2\n%s", n, p.show(r))
	}
	r = p.run("", "ls", p.prefix, "-q")
	p.want(t, r, 0)
	listed := ids(r.stdout)
	if len(listed) != 2 || !strings.Contains(r.stdout, pngID+"\n") || !strings.Contains(r.stdout, jpgID+"\n") {
		t.Fatalf("ls -q: %v, want %s and %s", listed, pngID, jpgID)
	}

	r = p.run("", "get", pngID, "--json")
	p.want(t, r, 0)
	if o := p.object(t, r); o["public_id"] != pngID || o["format"] != "png" {
		t.Fatalf("get: %v\n%s", o, p.show(r))
	}

	r = p.run("", "url", pngID, "c_fill,w_40,h_40")
	p.want(t, r, 0)
	if cfg := fetchImage(t, strings.TrimSpace(r.stdout)); cfg.Width != 40 || cfg.Height != 40 {
		t.Fatalf("url: delivered %dx%d, want 40x40", cfg.Width, cfg.Height)
	}
	r = p.run("", "url", pngID, "c_fill,w_40,h_40", "-s")
	p.want(t, r, 0)
	if !strings.Contains(r.stdout, "/s--") {
		t.Fatalf("url -s: no signature component\n%s", p.show(r))
	}
	fetchImage(t, strings.TrimSpace(r.stdout))

	r = p.run("", "tag", "add", "checked", pngID, jpgID)
	p.want(t, r, 0)
	if got := fmt.Sprint(p.tags(t, pngID)); !strings.Contains(got, "checked") {
		t.Fatalf("tags of %s after tag add: %s", pngID, got)
	}

	renamed := p.prefix + "/renamed"
	r = p.run("", "mv", pngID, renamed)
	p.want(t, r, 0)
	r = p.run("", "get", renamed, "--json")
	p.want(t, r, 0)
	if o := p.object(t, r); o["public_id"] != renamed {
		t.Fatalf("get after mv: %v", o)
	}

	moved := p.prefix + "/moved"
	r = p.run("", "mv", jpgID, "--folder", moved)
	p.want(t, r, 0)
	r = p.run("", "get", jpgID, "--json")
	p.want(t, r, 0)
	if o := p.object(t, r); o["asset_folder"] != moved {
		t.Fatalf("get after mv --folder: asset_folder %v, want %s", o["asset_folder"], moved)
	}

	dl := filepath.Join(t.TempDir(), "renamed.png")
	r = p.run("", "download", renamed, "--to", dl)
	p.want(t, r, 0)
	before, err := os.ReadFile(dl)
	if err != nil {
		t.Fatalf("download: %v\n%s", err, p.show(r))
	}
	if _, _, err := image.DecodeConfig(bytes.NewReader(before)); err != nil {
		t.Fatalf("download: the file is not an image: %v", err)
	}
	r = p.run("", "download", renamed, "--to", dl)
	p.want(t, r, 2)
	if after, _ := os.ReadFile(dl); !bytes.Equal(before, after) {
		t.Fatal("download without --yes changed the existing file")
	}

	// ls -q | rm -: the IDs go through stdin. The listing is by prefix, so it also finds the
	// asset moved into the subfolder (ls <folder> lists that folder's own assets only).
	list := func() []string {
		t.Helper()
		r := p.run("", "ls", "--prefix", p.prefix+"/", "-q")
		p.want(t, r, 0)
		return ids(r.stdout)
	}
	all := list()
	if len(all) != 2 {
		t.Fatalf("ls --prefix: %v, want 2 IDs", all)
	}
	stdin := strings.Join(all, "\n") + "\n"
	admin0, _, _ := p.rec.counts()
	r = p.run(stdin, "rm", "-", "--dry-run")
	p.want(t, r, 0)
	if admin1, _, _ := p.rec.counts(); admin1 != admin0 {
		t.Fatalf("rm --dry-run sent %d Admin requests", admin1-admin0)
	}
	if got := list(); len(got) != 2 {
		t.Fatalf("after rm --dry-run: %v, want both still there", got)
	}
	r = p.run(stdin, "rm", "-", "--yes", "--json")
	p.want(t, r, 0)
	if got := list(); len(got) != 0 {
		t.Fatalf("after rm --yes: %v still listed", got)
	}
	r = p.run(stdin, "rm", "-", "--yes", "--json")
	p.want(t, r, 0)
	if n := strings.Count(r.stdout, "already gone"); n != len(all) {
		t.Fatalf("rm again: %d IDs reported already gone, want %d\n%s", n, len(all), p.show(r))
	}
}

// hexRun finds a run of 40 or more hex digits: an unmasked SHA-1 or SHA-256 signature.
var hexRun = regexp.MustCompile(`[0-9a-fA-F]{40,}`)

// api: scenario 3.
func (p *pass) api(t *testing.T) {
	t.Run("usage_body", func(t *testing.T) {
		p.rec.set(nil, func(req *http.Request) bool { return strings.HasSuffix(req.URL.Path, "/usage") })
		defer p.rec.set(nil, nil)
		r := p.run("", "api", "usage", "get-usage", "--json")
		p.want(t, r, 0)
		p.rec.mu.Lock()
		teed := p.rec.teed
		p.rec.mu.Unlock()
		if teed == nil {
			t.Fatal("no /usage response was seen")
		}
		body := teed.String()
		// The runner adds one newline to a document that does not end with one (output.JSON).
		want := body
		if !strings.HasSuffix(want, "\n") {
			want += "\n"
		}
		if r.stdout != want {
			t.Fatalf("stdout (%d bytes) differs from the response body (%d bytes)", len(r.stdout), len(body))
		}
		t.Logf("usage: stdout is the %d-byte response body plus %d newline", len(body), len(want)-len(body))
	})
	t.Run("list_images", func(t *testing.T) {
		r := p.run("", "api", "assets", "list-images", "--max-results", "2", "--fields", "public_id")
		p.want(t, r, 0)
	})
	t.Run("did_you_mean", func(t *testing.T) {
		admin0, _, _ := p.rec.counts()
		r := p.run("", "api", "assets", "list-images", "--max-result", "2")
		p.want(t, r, 2)
		if !strings.Contains(r.stderr, "--max-results") {
			t.Fatalf("no did-you-mean --max-results\n%s", p.show(r))
		}
		if admin1, _, _ := p.rec.counts(); admin1 != admin0 {
			t.Fatal("a rejected command sent a request")
		}
	})
	t.Run("dry_run", func(t *testing.T) {
		a0, u0, d0 := p.rec.counts()
		r := p.run("", "api", "upload", "destroy-asset", "--resource-type", "image", "--public-id", p.prefix+"/none", "--dry-run")
		p.want(t, r, 0)
		if a1, u1, d1 := p.rec.counts(); a1+u1+d1 != a0+u0+d0 {
			t.Fatalf("--dry-run sent %d requests", a1+u1+d1-a0-u0-d0)
		}
		out := r.stdout + r.stderr
		if strings.Contains(out, p.c.secret) || hexRun.MatchString(out) {
			t.Fatalf("dry-run output carries a secret or a signature value\n%s", p.show(r))
		}
		if !strings.Contains(r.stdout, `"signature":"****"`) {
			t.Fatalf("dry-run output does not show the signature as ****\n%s", p.show(r))
		}
	})
	t.Run("not_found", func(t *testing.T) {
		r := p.run("", "api", "assets", "get-resource-by-public-id", "--resource-type", "image", "--type", "upload", "--public-id", p.prefix+"/none", "--json")
		p.want(t, r, 4)
		if r.errCode() != "NOT_FOUND" {
			t.Fatalf("code %q, want NOT_FOUND\n%s", r.errCode(), p.show(r))
		}
	})
}

// writeBig writes bigSize seeded pseudo-random bytes, in chunks.
func writeBig(t *testing.T) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "live-big.txt")
	f, err := os.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	rnd := mrand.New(mrand.NewSource(20261118))
	chunk := make([]byte, 1<<20)
	for left := bigSize; left > 0; left -= len(chunk) {
		if left < len(chunk) {
			chunk = chunk[:left]
		}
		rnd.Read(chunk)
		if _, err := f.Write(chunk); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return name
}

// sessions lists the saved upload sessions under the cache directory.
func sessions(t *testing.T, cache string) []string {
	t.Helper()
	var out []string
	root := filepath.Join(cache, "cld", "uploads")
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			out = append(out, p)
		}
		return nil
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return out
}

// uploadResume: an upload in parts stopped and resumed, in a reduced form.
func (p *pass) uploadResume(t *testing.T, cache string) {
	file := writeBig(t)
	args := []string{"upload", file, "--folder", p.prefix, "--resource-type", "raw", "--json"}
	const part2 = "bytes 20000000-39999999/45000000"
	const part3 = "bytes 40000000-44999999/45000000"

	// First run: cancelled from inside the sender when part 2 is about to go.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p.rec.set(func(req *http.Request) error {
		if strings.HasPrefix(req.Header.Get("Content-Range"), "bytes 20000000-") {
			cancel()
			return context.Canceled
		}
		return nil
	}, nil)
	p.rec.takeRanges()
	start := time.Now()
	r := p.runCtx(ctx, "", args...)
	p.rec.set(nil, nil)
	first := p.rec.takeRanges()
	t.Logf("first run: %s, parts sent %v", time.Since(start).Round(time.Millisecond), first)
	p.want(t, r, 130)
	if r.errCode() != "CANCELLED" {
		t.Fatalf("code %q, want CANCELLED\n%s", r.errCode(), p.show(r))
	}
	if len(first) != 1 || !strings.HasPrefix(first[0], "bytes 0-19999999/") {
		t.Fatalf("first run sent %v, want part 1 only", first)
	}
	if s := sessions(t, cache); len(s) != 1 {
		t.Fatalf("after the cancelled run: %d session files, want 1", len(s))
	}

	// Second run: continues from part 2.
	start = time.Now()
	r = p.run("", args...)
	second := p.rec.takeRanges()
	took := time.Since(start).Round(time.Millisecond)
	p.want(t, r, 0)
	t.Logf("second run: %s, parts sent %v", took, second)
	if !strings.Contains(r.stderr, `"event":"upload.resumed"`) {
		t.Fatalf("no upload.resumed event\n%s", p.show(r))
	}
	if len(second) != 2 || second[0] != part2 || second[1] != part3 {
		t.Fatalf("second run sent %v, want [%s %s]", second, part2, part3)
	}
	recs := p.records(t, r)
	if len(recs) != 1 || fmt.Sprint(recs[0]["bytes"]) != fmt.Sprint(bigSize) {
		t.Fatalf("upload result %v, want bytes %d\n%s", recs, bigSize, p.show(r))
	}
	id, _ := recs[0]["public_id"].(string)
	if s := sessions(t, cache); len(s) != 0 {
		t.Fatalf("after the finished run: session files %v remain", s)
	}

	r = p.run("", "get", id, "--resource-type", "raw", "--json")
	p.want(t, r, 0)
	if b := fmt.Sprint(p.object(t, r)["bytes"]); b != fmt.Sprint(bigSize) {
		t.Fatalf("get: bytes %s, want %d", b, bigSize)
	}
	r = p.run("", "rm", id, "--resource-type", "raw", "--yes")
	p.want(t, r, 0)
}

// rateLimit: scenario 5. Logged, not asserted.
func (p *pass) rateLimit(t *testing.T) {
	r := p.run("", "api", "assets", "list-images", "--max-results", "1", "--prefix", p.prefix+"/", "--type", "upload", "--json")
	p.want(t, r, 0)
	p.rec.mu.Lock()
	h := p.rec.rateLimit
	p.rec.mu.Unlock()
	if h == nil {
		t.Log("no X-FeatureRateLimit headers seen on any Admin API response")
		return
	}
	t.Logf("X-FeatureRateLimit-Limit %s, -Remaining %s, -Reset %s",
		h.Get("X-FeatureRateLimit-Limit"), h.Get("X-FeatureRateLimit-Remaining"), h.Get("X-FeatureRateLimit-Reset"))
}

// cleanup deletes everything under the prefix and checks nothing is left. It runs whether the
// scenarios passed or not.
func (p *pass) cleanup(t *testing.T) {
	p.rec.set(nil, nil)
	p.cleanupCreated(t)
	for _, rt := range []string{"image", "raw"} {
		r := p.run("", "api", "assets", "delete-resources-by-public-id", "--resource-type", rt, "--type", "upload", "--prefix", p.prefix+"/", "--yes", "--json")
		if r.code != 0 {
			t.Errorf("cleanup: delete %s by prefix failed\n%s", rt, p.show(r))
		}
	}
	for _, f := range []string{p.prefix + "/moved", p.prefix + "/sync/shoes", p.prefix + "/sync/hats", p.prefix + "/sync",
		p.prefix + "/ud/top/sub", p.prefix + "/ud/top", p.prefix + "/ud", p.prefix} {
		r := p.run("", "api", "folders", "destroy-folder", "--folder", f, "--yes", "--json")
		// NOT_FOUND (exit 4) is fine: a scenario may have failed before creating the folder.
		if r.code != 0 && r.code != 4 {
			t.Errorf("cleanup: delete folder %s failed\n%s", f, p.show(r))
		}
	}
	for _, op := range []string{"list-images", "list-raw-files"} {
		r := p.run("", "api", "assets", op, "--prefix", p.prefix+"/", "--type", "upload", "--json")
		if r.code != 0 {
			t.Errorf("cleanup: %s failed\n%s", op, p.show(r))
			continue
		}
		var body struct {
			Resources []json.RawMessage `json:"resources"`
		}
		if err := json.Unmarshal([]byte(r.stdout), &body); err != nil || len(body.Resources) != 0 {
			t.Errorf("cleanup: %s by prefix is not empty (%v)\n%s", op, err, p.show(r))
		}
	}
}
