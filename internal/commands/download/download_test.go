package download

import (
	"context"
	"crypto/md5" //nolint:gosec // the service's etag
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets/assetstest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/cldurl"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/fsname"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// A dummy key pair; none is real.
const testURL = "cloudinary://123456789012345:abcdefghijklmnopqrstuvwxyz1@demo"

const content = "\x89PNG fake image bytes"

// fakeHosts answers the signed download endpoint (<rt>/download) with deliver and every other
// API request (the metadata GET) with meta.
// route, when set, answers the requests it accepts before meta does.
type fakeHosts struct {
	reqs    []*http.Request
	meta    func() (int, string)
	deliver func(r *http.Request) (*http.Response, error)
	route   func(r *http.Request) (int, string, bool)
}

func (f *fakeHosts) Do(r *http.Request) (*http.Response, error) {
	f.reqs = append(f.reqs, r)
	if strings.HasSuffix(r.URL.Path, "/download") {
		return f.deliver(r)
	}
	if f.route != nil {
		if status, body, ok := f.route(r); ok {
			return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
		if err := r.Context().Err(); err != nil {
			return nil, err // as a real client does once the run is cancelled
		}
	}
	status, body := f.meta()
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

// testNow is the signing time of every run, so the download addresses are known.
var testNow = time.Unix(1700000000, 0)

// wantURL is the signed download address the dummy credentials give at testNow.
func wantURL(d cldurl.Download) string {
	d.CloudName, d.APIKey, d.APISecret, d.Timestamp = "demo", "123456789012345", "abcdefghijklmnopqrstuvwxyz1", testNow.Unix()
	return cldurl.PrivateDownloadURL(d)
}

func metaOK(format string) func() (int, string) {
	return func() (int, string) {
		return 200, `{"public_id":"x","format":"` + format + `","bytes":21,"version":1700000001,"secure_url":"https://unused"}`
	}
}

func deliverOK(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(content))}, nil
}

func setup(t *testing.T, f *fakeHosts) *runctx.Context {
	t.Helper()
	rc, stdout, _ := runctx.NewTest("", map[string]string{"CLOUDINARY_URL": testURL})
	rc.HTTP = f
	rc.Now = func() time.Time { return testNow }
	t.Cleanup(func() {
		if stdout.Len() != 0 {
			t.Error("wrote to stdout")
		}
	})
	return rc
}

func parsed(t *testing.T, flags ...string) *Options {
	t.Helper()
	o := &Options{}
	fs := pflag.NewFlagSet("download", pflag.ContinueOnError)
	BindFlags(fs, o)
	if err := fs.Parse(flags); err != nil {
		t.Fatal(err)
	}
	return o
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// entries lists the names in dir.
func entries(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

func TestDownloadDefaultName(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	f := &fakeHosts{meta: metaOK("png"), deliver: deliverOK}
	rc := setup(t, f)
	res, err := parsed(t).Run(rc, []string{"folder/ünï sample"})
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, filepath.Join(dir, "ünï sample.png")); got != content {
		t.Errorf("content %q", got)
	}
	if res.Kind != output.KindObject || res.Object.ID() != "ünï sample.png" || !slices.Equal(res.Object.Names(), Fields()) {
		t.Errorf("result %+v", res.Object)
	}
	if b, _ := res.Object.Get("bytes"); b != int64(21) || res.Outcome != "Saved folder/ünï sample to ünï sample.png (21 bytes)." {
		t.Errorf("bytes %v, outcome %q", b, res.Outcome)
	}
	if len(f.reqs) != 2 {
		t.Fatalf("%d requests", len(f.reqs))
	}
	if got := f.reqs[0].URL.EscapedPath(); got != "/v1_1/demo/resources/image/upload/folder/%C3%BCn%C3%AF%20sample" {
		t.Errorf("metadata path %s", got)
	}
	d := f.reqs[1]
	want := wantURL(cldurl.Download{PublicID: "folder/ünï sample", Format: "png", ResourceType: "image", Type: "upload"})
	if d.URL.String() != want || d.Header.Get("Authorization") != "" || !strings.HasPrefix(d.Header.Get("User-Agent"), "CloudinaryCLI/") {
		t.Errorf("download %s %v, want %s", d.URL, d.Header, want)
	}
	if len(res.Warnings) != 0 || !slices.Equal(entries(t, dir), []string{"ünï sample.png"}) {
		t.Errorf("warnings %v, files %v", res.Warnings, entries(t, dir))
	}
}

func TestDownloadTo(t *testing.T) {
	dir := t.TempDir()
	// An existing directory: saved into it.
	f := &fakeHosts{meta: metaOK("pdf"), deliver: deliverOK}
	res, err := parsed(t, "--to", dir).Run(setup(t, f), []string{"docs/report"})
	if err != nil || read(t, filepath.Join(dir, "report.pdf")) != content {
		t.Fatalf("%v", err)
	}
	if p, _ := res.Object.Get("path"); p != filepath.Join(dir, "report.pdf") {
		t.Errorf("path %v", p)
	}
	// A file path.
	target := filepath.Join(dir, "mine.bin")
	if _, err := parsed(t, "--to", target).Run(setup(t, &fakeHosts{meta: metaOK("png"), deliver: deliverOK}), []string{"x"}); err != nil ||
		read(t, target) != content {
		t.Fatalf("%v", err)
	}
	// A raw file keeps its extension once; a missing parent directory is IO before any request.
	f = &fakeHosts{meta: metaOK("txt"), deliver: deliverOK}
	if _, err := parsed(t, "--resource-type", "raw", "--to", dir).Run(setup(t, f), []string{"notes.txt"}); err != nil {
		t.Fatal(err)
	}
	if f.reqs[1].URL.String() != wantURL(cldurl.Download{PublicID: "notes.txt", ResourceType: "raw", Type: "upload"}) ||
		read(t, filepath.Join(dir, "notes.txt")) != content {
		t.Errorf("raw: %s", f.reqs[1].URL)
	}
	f = &fakeHosts{meta: metaOK("png"), deliver: deliverOK}
	_, err = parsed(t, "--to", filepath.Join(dir, "nope", "x.png")).Run(setup(t, f), []string{"x"})
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.IO || len(f.reqs) != 0 {
		t.Errorf("missing dir: %v", err)
	}
}

// Every delivery type, private included, is fetched from the signed download endpoint, and the
// address and its signature are declared secret before the request.
func TestDownloadEveryTypeIsSigned(t *testing.T) {
	for _, typ := range []string{"upload", "authenticated", "private"} {
		dir := t.TempDir()
		f := &fakeHosts{meta: metaOK("jpg"), deliver: deliverOK}
		rc := setup(t, f)
		var secrets []string
		rc.SecretSink = func(s string) { secrets = append(secrets, s) }
		if _, err := parsed(t, "--type", typ, "--to", dir).Run(rc, []string{"secret/pic"}); err != nil {
			t.Fatalf("%s: %v", typ, err)
		}
		want := wantURL(cldurl.Download{PublicID: "secret/pic", Format: "jpg", ResourceType: "image", Type: typ})
		if f.reqs[0].URL.Path != "/v1_1/demo/resources/image/"+typ+"/secret/pic" || f.reqs[1].URL.String() != want {
			t.Errorf("%s: urls %s %s", typ, f.reqs[0].URL, f.reqs[1].URL)
		}
		sig := f.reqs[1].URL.Query().Get("signature")
		if !slices.Contains(secrets, want) || sig == "" || !slices.Contains(secrets, sig) {
			t.Errorf("%s: the address and its signature were not declared secret: %q", typ, secrets)
		}
		if read(t, filepath.Join(dir, "pic.jpg")) != content {
			t.Errorf("%s: content", typ)
		}
	}
}

func TestDownloadExistingFile(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "x.png")
	if err := os.WriteFile(target, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	var e *clierr.Error
	// Non-interactive without --yes, --to a file: USAGE naming --yes after the metadata read
	// (which says whether the file already holds the asset's bytes), before any download.
	f := &fakeHosts{meta: metaOK("png"), deliver: deliverOK}
	rc := setup(t, f)
	_, err := parsed(t, "--to", target).Run(rc, []string{"x"})
	if !errors.As(err, &e) || e.Code != clierr.Usage || !strings.Contains(e.Fix, "--yes") || len(f.reqs) != 1 || read(t, target) != "old" {
		t.Errorf("--to file: %v, %d requests", err, len(f.reqs))
	}
	// --to a directory: the name is known after the metadata request; still USAGE, file untouched.
	f = &fakeHosts{meta: metaOK("png"), deliver: deliverOK}
	_, err = parsed(t, "--to", dir).Run(setup(t, f), []string{"x"})
	if !errors.As(err, &e) || e.Code != clierr.Usage || len(f.reqs) != 1 || read(t, target) != "old" {
		t.Errorf("--to dir: %v", err)
	}
	// On a terminal, declining leaves it; --yes replaces it.
	rc, _, stderr := runctx.NewTest("n\n", map[string]string{"CLOUDINARY_URL": testURL})
	f = &fakeHosts{meta: metaOK("png"), deliver: deliverOK}
	rc.HTTP, rc.StdinIsTerminal = f, true
	res, err := parsed(t, "--to", target).Run(rc, []string{"x"})
	if err != nil || len(f.reqs) != 1 || read(t, target) != "old" || !strings.Contains(stderr.String(), "Replace "+target+"? [y/N]") ||
		!strings.HasPrefix(res.Outcome, "Nothing saved") {
		t.Errorf("declined: %v %q", err, stderr.String())
	}
	rc = setup(t, &fakeHosts{meta: metaOK("png"), deliver: deliverOK})
	rc.Options.Yes = true
	if _, err := parsed(t, "--to", target).Run(rc, []string{"x"}); err != nil || read(t, target) != content {
		t.Errorf("--yes: %v", err)
	}
}

// failingBody returns some bytes, then an error, or cancels first.
type failingBody struct {
	sent   bool
	cancel func()
}

func (b *failingBody) Read(p []byte) (int, error) {
	if !b.sent {
		b.sent = true
		return copy(p, "partial"), nil
	}
	if b.cancel != nil {
		b.cancel()
		return 0, context.Canceled
	}
	return 0, io.ErrUnexpectedEOF
}

func (b *failingBody) Close() error { return nil }

func TestDownloadInterrupted(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "x.png")
	// The body breaks off: NETWORK, no file under the final name, no temporary file left.
	f := &fakeHosts{meta: metaOK("png"), deliver: func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: &failingBody{}}, nil
	}}
	_, err := parsed(t, "--to", target).Run(setup(t, f), []string{"x"})
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.Network {
		t.Errorf("broken: %v", err)
	}
	if got := entries(t, dir); len(got) != 0 {
		t.Errorf("files left: %v", got)
	}
	// Cancelled mid-body: the error wraps context.Canceled; nothing left.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f = &fakeHosts{meta: metaOK("png"), deliver: func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: &failingBody{cancel: cancel}}, nil
	}}
	rc := setup(t, f)
	rc.Ctx = ctx
	_, err = parsed(t, "--to", target).Run(rc, []string{"x"})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("cancel: %v", err)
	}
	if got := entries(t, dir); len(got) != 0 {
		t.Errorf("files left: %v", got)
	}
	// The delivery host refuses: the code its status maps to, with a delivery fix.
	f = &fakeHosts{meta: metaOK("png"), deliver: func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 401, Header: http.Header{"X-Cld-Error": {"denied"}}, Body: io.NopCloser(strings.NewReader(""))}, nil
	}}
	_, err = parsed(t, "--to", target).Run(setup(t, f), []string{"x"})
	if !errors.As(err, &e) || e.Code != clierr.AuthInvalid || e.APIMessage != "denied" || e.Message != "The download of x answered HTTP 401." ||
		!strings.Contains(e.Fix, "cld get x") || strings.Contains(e.Message+e.Fix, "signature") {
		t.Errorf("401: %v", err)
	}
	if got := entries(t, dir); len(got) != 0 {
		t.Errorf("files left: %v", got)
	}
}

func TestDownloadNotFound(t *testing.T) {
	f := &fakeHosts{meta: func() (int, string) { return 404, `{"error":{"message":"Resource not found - x"}}` }, deliver: deliverOK}
	_, err := parsed(t).Run(setup(t, f), []string{"x"})
	var e *clierr.Error
	// The metadata read, then the lookups as video, raw and image, each with every delivery type
	// (404 here: found nowhere); the fix says so.
	if !errors.As(err, &e) || e.Code != clierr.NotFound || len(f.reqs) != 4 ||
		!strings.HasPrefix(e.Fix, "It was looked for under every resource type and delivery type and not found") {
		t.Errorf("%v, %d requests", err, len(f.reqs))
	}
	// With --resource-type given, nothing is looked up.
	f = &fakeHosts{meta: func() (int, string) { return 404, `{"error":{"message":"Resource not found - x"}}` }, deliver: deliverOK}
	_, err = parsed(t, "--resource-type", "image", "--type", "upload").Run(setup(t, f), []string{"x"})
	if !errors.As(err, &e) || e.Code != clierr.NotFound || len(f.reqs) != 1 {
		t.Errorf("explicit: %v, %d requests", err, len(f.reqs))
	}
}

// TestDownloadOtherResourceType: an ID that exists as raw is not downloaded as raw silently: the
// error names the type and gives the command with the flag.
func TestDownloadOtherResourceType(t *testing.T) {
	f := &fakeHosts{meta: func() (int, string) { return 404, `{"error":{"message":"Resource not found"}}` }, deliver: deliverOK}
	f.route = func(r *http.Request) (int, string, bool) {
		if r.URL.Path == "/v1_1/demo/resources/raw" {
			return 200, `{"resources":[{"public_id":"doc.pdf"}]}`, true
		}
		return 0, "", false
	}
	_, err := parsed(t, "--to", "out.pdf").Run(setup(t, f), []string{"doc.pdf"})
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.NotFound || e.Message != "doc.pdf is not an image; it exists as raw." ||
		e.Fix != "Pass --resource-type raw: cld download --to out.pdf --resource-type raw doc.pdf" {
		t.Errorf("%+v", err)
	}
}

// TestDownloadIdenticalFile: a file whose MD5 is the asset's etag is reported unchanged: nothing
// is asked (not even off a terminal without --yes), downloaded or written.
func TestDownloadIdenticalFile(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "x.png")
	if err := os.WriteFile(target, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := md5.Sum([]byte(content)) //nolint:gosec // the service's etag
	meta := func() (int, string) {
		return 200, `{"public_id":"x","format":"png","bytes":21,"etag":"` + hex.EncodeToString(sum[:]) + `"}`
	}
	for _, to := range []string{target, dir} {
		f := &fakeHosts{meta: meta, deliver: deliverOK}
		rc := setup(t, f)
		rc.Options.NoInput = true
		res, err := parsed(t, "--to", to).Run(rc, []string{"x"})
		if err != nil || len(f.reqs) != 1 || res.Outcome != target+" already holds x (same MD5); nothing to do." {
			t.Errorf("--to %s: %v, %d requests, %q", to, err, len(f.reqs), res.Outcome)
		}
		if p, _ := res.Object.Get("path"); p != target {
			t.Errorf("path %v", p)
		}
	}
	// A different file is still asked about.
	if err := os.WriteFile(target, []byte("other"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fakeHosts{meta: meta, deliver: deliverOK}
	_, err := parsed(t, "--to", target).Run(setup(t, f), []string{"x"})
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.Usage || read(t, target) != "other" {
		t.Errorf("different: %v", err)
	}
}

func TestDownloadDryRun(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "x.png")
	if err := os.WriteFile(target, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fakeHosts{meta: metaOK("png"), deliver: deliverOK}
	rc := setup(t, f)
	rc.Options.DryRun, rc.Options.NoInput = true, true
	res, err := parsed(t, "--to", dir).Run(rc, []string{"x"})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.reqs) != 1 || !res.DryRun || read(t, target) != "old" || res.Outcome != "Would save x to "+target+" (21 bytes)." {
		t.Errorf("%d requests, %+v", len(f.reqs), res)
	}
	if got := entries(t, dir); !slices.Equal(got, []string{"x.png"}) {
		t.Errorf("files %v", got)
	}
}

func TestDownloadUsage(t *testing.T) {
	for _, c := range []struct {
		flags, args []string
	}{
		{nil, nil},
		{nil, []string{"a", "b"}},
		{nil, []string{""}},
		{[]string{"--resource-type", "auto"}, []string{"a"}},
	} {
		f := &fakeHosts{meta: metaOK("png"), deliver: deliverOK}
		_, err := parsed(t, c.flags...).Run(setup(t, f), c.args)
		var e *clierr.Error
		if !errors.As(err, &e) || e.Code != clierr.Usage || e.Fix == "" || len(f.reqs) != 0 {
			t.Errorf("%v %v: %v", c.flags, c.args, err)
		}
	}
	if _, err := fileName("..", "png"); err == nil {
		t.Error("fileName ..")
	}
	if n, _ := fileName("a/b.txt", "txt"); n != "b.txt" {
		t.Errorf("fileName %q", n)
	}
}

// The MD5 of the bytes must equal the etag the metadata gave: a match saves the file with no
// warning; a mismatch is API and leaves no file, nor changes an existing one.
func TestDownloadChecksEtag(t *testing.T) {
	sum := md5.Sum([]byte(content))
	good := hex.EncodeToString(sum[:])
	meta := func(etag string) func() (int, string) {
		return func() (int, string) { return 200, `{"format":"png","bytes":100,"etag":"` + etag + `"}` }
	}
	dir := t.TempDir()
	res, err := parsed(t, "--to", dir).Run(setup(t, &fakeHosts{meta: meta(good), deliver: deliverOK}), []string{"x"})
	if err != nil || len(res.Warnings) != 0 || read(t, filepath.Join(dir, "x.png")) != content {
		t.Errorf("matching etag: %v %v", err, res.Warnings)
	}
	if b, _ := res.Object.Get("bytes"); b != int64(len(content)) {
		t.Errorf("bytes %v", b)
	}
	// A mismatch: no file under the name, the existing one unchanged, no temporary file left.
	rc := setup(t, &fakeHosts{meta: meta("0123456789abcdef0123456789abcdef"), deliver: deliverOK})
	rc.Options.Yes = true
	_, err = parsed(t, "--to", dir).Run(rc, []string{"x"})
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.API || !strings.Contains(e.Message, "etag") || e.Fix == "" {
		t.Errorf("mismatch: %v", err)
	}
	if read(t, filepath.Join(dir, "x.png")) != content || !slices.Equal(entries(t, dir), []string{"x.png"}) {
		t.Errorf("mismatch changed the folder: %v", entries(t, dir))
	}
	other := t.TempDir()
	_, err = parsed(t, "--to", other).Run(setup(t, &fakeHosts{meta: meta("0123456789abcdef0123456789abcdef"), deliver: deliverOK}), []string{"x"})
	if !errors.As(err, &e) || e.Code != clierr.API || len(entries(t, other)) != 0 {
		t.Errorf("mismatch into an empty folder: %v, files %v", err, entries(t, other))
	}
	// A public ID in folders is saved under its last segment: cld download creates no folder,
	// so a failed download leaves none behind.
	t.Chdir(other)
	_, err = parsed(t).Run(setup(t, &fakeHosts{meta: meta("0123456789abcdef0123456789abcdef"), deliver: deliverOK}), []string{"deep/er/x"})
	if !errors.As(err, &e) || e.Code != clierr.API || len(entries(t, other)) != 0 {
		t.Errorf("mismatch of deep/er/x: %v, entries %v", err, entries(t, other))
	}
}

// TestDownloadFormatCannotEscape: a format that is not a plain extension (one with path
// segments, from a hostile or broken answer) is left out of the file name and the URL with a
// warning, and nothing is written outside the chosen directory.
func TestDownloadFormatCannotEscape(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, format := range []string{"x/../../../pwn", "..", `x\..\pwn`, "averylongformat", "jp g"} {
		for _, d := range entries(t, dir) {
			_ = os.Remove(filepath.Join(dir, d))
		}
		f := &fakeHosts{meta: metaOK(strings.ReplaceAll(format, `\`, `\\`)), deliver: deliverOK}
		res, err := parsed(t, "--to", dir).Run(setup(t, f), []string{"sample"})
		if err != nil {
			t.Fatalf("%q: %v", format, err)
		}
		if got := entries(t, dir); !slices.Equal(got, []string{"sample"}) {
			t.Errorf("%q: files in dir %v", format, got)
		}
		if got := entries(t, root); !slices.Equal(got, []string{"a"}) {
			t.Errorf("%q: files outside dir %v", format, got)
		}
		if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "not a plain file extension") ||
			f.reqs[1].URL.String() != wantURL(cldurl.Download{PublicID: "sample", ResourceType: "image", Type: "upload"}) {
			t.Errorf("%q: warnings %v, delivery %s", format, res.Warnings, f.reqs[1].URL)
		}
	}
	for _, ok := range []string{"jpg", "PNG", "mp4", "a1b2c3d4e5"} {
		if !plainFormat(ok) {
			t.Errorf("%q rejected", ok)
		}
	}
}

func TestInside(t *testing.T) {
	dir := t.TempDir()
	if p, err := inside(dir, "x.jpg"); err != nil || p != filepath.Join(dir, "x.jpg") {
		t.Errorf("plain: %q %v", p, err)
	}
	if p, err := inside("", "x.jpg"); err != nil || p != "x.jpg" {
		t.Errorf("current directory: %q %v", p, err)
	}
	for _, name := range []string{"../x", "a/b", "..", "."} {
		_, err := inside(dir, name)
		var e *clierr.Error
		if !errors.As(err, &e) || e.Code != clierr.IO || e.Fix == "" {
			t.Errorf("%q: %v, want IO", name, err)
		}
	}
}

// TestDownloadPrivatePaged: the lookup pages (pages of 1) and names --type private; an
// interruption during it is CANCELLED.
func TestDownloadPrivatePaged(t *testing.T) {
	l := &assetstest.Listing{Exists: map[string]assets.Place{"p": {ResourceType: "image", Type: "private"}}, PageSize: 1}
	f := &fakeHosts{meta: func() (int, string) { return 404, `{"error":{"message":"Resource not found"}}` }, deliver: deliverOK}
	f.route = func(r *http.Request) (int, string, bool) {
		if !assetstest.Is(r) {
			return 0, "", false
		}
		resp, _ := l.Answer(r)
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), true
	}
	_, err := parsed(t).Run(setup(t, f), []string{"p"})
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.NotFound || e.Fix != "Pass --type private: cld download --type private p" {
		t.Errorf("%+v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f = &fakeHosts{meta: func() (int, string) { return 404, `{"error":{"message":"Resource not found"}}` }, deliver: deliverOK}
	rc := setup(t, f)
	rc.Ctx = ctx
	f.route = func(r *http.Request) (int, string, bool) {
		if assetstest.Is(r) {
			cancel()
		}
		return 0, "", false
	}
	_, err = parsed(t).Run(rc, []string{"p"})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("cancel: %v", err)
	}
}

// Where the file system keeps another spelling of the name as the same file (here simulated
// case-insensitive, as macOS and Windows are), the question, the write and the result name
// the file that is really there: X.png, not x.png. Nothing is written under a second name.
func TestDownloadExistingFileOtherSpelling(t *testing.T) {
	dir := t.TempDir()
	there := filepath.Join(dir, "X.png")
	if err := os.WriteFile(there, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	folding := fsname.Simulated(fsname.Folding{Case: true, Unicode: true})
	for _, to := range []string{dir, filepath.Join(dir, "x.png")} {
		// Non-interactive: USAGE naming --yes; the file is untouched.
		f := &fakeHosts{meta: metaOK("png"), deliver: deliverOK}
		rc := setup(t, f)
		rc.Names = folding
		var e *clierr.Error
		if _, err := parsed(t, "--to", to).Run(rc, []string{"x"}); !errors.As(err, &e) || e.Code != clierr.Usage || read(t, there) != "old" {
			t.Errorf("--to %s: %v", to, err)
		}
		// On a terminal the question names X.png.
		rc, _, stderr := runctx.NewTest("n\n", map[string]string{"CLOUDINARY_URL": testURL})
		rc.HTTP, rc.StdinIsTerminal, rc.Names = &fakeHosts{meta: metaOK("png"), deliver: deliverOK}, true, folding
		if _, err := parsed(t, "--to", to).Run(rc, []string{"x"}); err != nil || !strings.Contains(stderr.String(), "Replace "+there+"? [y/N]") {
			t.Errorf("--to %s: %v, %q", to, err, stderr.String())
		}
	}
	// --yes replaces X.png, under that name.
	rc := setup(t, &fakeHosts{meta: metaOK("png"), deliver: deliverOK})
	rc.Names, rc.Options.Yes = folding, true
	res, err := parsed(t, "--to", dir).Run(rc, []string{"x"})
	if err != nil || read(t, there) != content || !strings.Contains(res.Outcome, there) {
		t.Errorf("--yes: %v %q", err, res.Outcome)
	}
	if got := entries(t, dir); len(got) != 1 || got[0] != "X.png" {
		t.Errorf("entries %v", got)
	}
}

// On Windows (simulated: the run names the system) a name taken from the public ID that Windows
// would not keep as a file is refused with USAGE naming --to, before the download; elsewhere it
// is a plain name. --to with a plain name downloads it.
func TestDownloadNamesWindowsCannotWrite(t *testing.T) {
	for _, c := range []struct{ id, format string }{{"nul", "jpg"}, {"folder/CON", "jpg"}, {"aux", "png"}, {"name.", ""}, {"a b ", ""}} {
		id := c.id
		dir := t.TempDir()
		f := &fakeHosts{meta: metaOK(c.format), deliver: deliverOK}
		rc := setup(t, f)
		rc.GOOS = "windows"
		var e *clierr.Error
		_, err := parsed(t, "--to", dir).Run(rc, []string{id})
		if !errors.As(err, &e) || e.Code != clierr.Usage || !strings.Contains(e.Fix, "--to") {
			t.Errorf("%s: %v", id, err)
		}
		if got := entries(t, dir); len(got) != 0 {
			t.Errorf("%s: wrote %v", id, got)
		}
		for _, r := range f.reqs {
			if strings.HasSuffix(r.URL.Path, "/download") {
				t.Errorf("%s: downloaded", id)
			}
		}
		rc = setup(t, &fakeHosts{meta: metaOK("jpg"), deliver: deliverOK})
		rc.GOOS = "windows"
		if _, err := parsed(t, "--to", filepath.Join(dir, "plain.jpg")).Run(rc, []string{id}); err != nil {
			t.Errorf("%s --to plain.jpg: %v", id, err)
		}
	}
	dir := t.TempDir()
	rc := setup(t, &fakeHosts{meta: metaOK("jpg"), deliver: deliverOK})
	rc.GOOS = "linux"
	if _, err := parsed(t, "--to", dir).Run(rc, []string{"nul"}); err != nil || read(t, filepath.Join(dir, "nul.jpg")) != content {
		t.Errorf("linux: %v", err)
	}
}

// A file that appears at the destination while the download runs (another program's) is never
// replaced: the download fails with CONFLICT, the file keeps its bytes, and no temporary file is
// left. With the hard link this holds in one step, against other programs too.
func TestDownloadNeverReplacesAFileThatAppeared(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "x.png")
	f := &fakeHosts{meta: metaOK("png"), deliver: func(r *http.Request) (*http.Response, error) {
		if err := os.WriteFile(target, []byte("theirs"), 0o600); err != nil {
			t.Fatal(err)
		}
		return deliverOK(r)
	}}
	rc := setup(t, f)
	var e *clierr.Error
	if _, err := parsed(t, "--to", dir).Run(rc, []string{"x"}); !errors.As(err, &e) || e.Code != clierr.Conflict {
		t.Fatalf("error %v, want CONFLICT", err)
	}
	if read(t, target) != "theirs" {
		t.Error("the file that appeared was replaced")
	}
	if got := entries(t, dir); len(got) != 1 {
		t.Errorf("entries %v", got)
	}
}
