package migrate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// Dummy credentials; none is real.
const testURL = "cloudinary://123456789012345:abcdefghijklmnopqrstuvwxyz1@demo"

const template = "https://legacy.example.com/media/"

type sent struct {
	method, host, path string
	rawQuery           string
	header             http.Header
}

// fakeAPI answers the mapping lookup with mapping (404 when "404") and each HEAD with head(path).
type fakeAPI struct {
	mu      sync.Mutex
	reqs    []sent
	mapping string
	head    func(path string) (int, http.Header)
}

func (f *fakeAPI) Do(req *http.Request) (*http.Response, error) {
	f.mu.Lock()
	f.reqs = append(f.reqs, sent{req.Method, req.URL.Host, req.URL.EscapedPath(), req.URL.RawQuery, req.Header})
	head := f.head
	f.mu.Unlock()
	if req.Method == http.MethodHead {
		if err := req.Context().Err(); err != nil {
			return nil, err
		}
		status, h := 200, http.Header{}
		if head != nil {
			status, h = head(req.URL.EscapedPath())
		}
		return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(""))}, nil
	}
	status, body := 200, f.mapping
	if body == "404" {
		status, body = 404, `{"error":{"message":"Mapping not found"}}`
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func (f *fakeAPI) heads() []sent {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []sent
	for _, r := range f.reqs {
		if r.method == http.MethodHead {
			out = append(out, r)
		}
	}
	return out
}

const legacyMapping = `{"folder":"legacy","template":"` + template + `"}`

func setup(t *testing.T, content string) (*runctx.Context, *fakeAPI, string, func() string) {
	t.Helper()
	rc, _, stderr := runctx.NewTest("", map[string]string{"CLOUDINARY_URL": testURL})
	api := &fakeAPI{mapping: legacyMapping}
	rc.HTTP = api
	file := filepath.Join(t.TempDir(), "urls.txt")
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return rc, api, file, stderr.String
}

func parsed(t *testing.T, flags ...string) *Options {
	t.Helper()
	o := &Options{}
	fs := pflag.NewFlagSet("migrate", pflag.ContinueOnError)
	BindFlags(fs, o)
	if err := fs.Parse(flags); err != nil {
		t.Fatal(err)
	}
	return o
}

func field(it output.ItemOutcome, name string) any {
	for _, f := range it.Fields {
		if f.Name == name {
			return f.Value
		}
	}
	return "absent"
}

func itemIDs(items []output.ItemOutcome) []string {
	var out []string
	for _, it := range items {
		out = append(out, it.ID)
	}
	return out
}

// TestMigrate: each mapped URL is requested through its delivery URL; others are skipped.
func TestMigrate(t *testing.T) {
	content := template + "a.jpg\n\n  " + template + "dir/b c.png  \r\nhttps://other.example.com/x.jpg\n"
	rc, api, file, stderr := setup(t, content)
	res, err := parsed(t).Run(rc, []string{"legacy", file})
	if err != nil {
		t.Fatal(err)
	}
	if len(api.reqs) != 3 {
		t.Fatalf("%d requests", len(api.reqs))
	}
	lk := api.reqs[0]
	if lk.method != http.MethodGet || lk.host != "api.cloudinary.com" || lk.path != "/v1_1/demo/upload_mappings" || lk.rawQuery != "folder=legacy" ||
		!strings.HasPrefix(lk.header.Get("Authorization"), "Basic ") {
		t.Errorf("lookup %+v", lk)
	}
	var paths []string
	for _, h := range api.heads() {
		paths = append(paths, h.host+h.path)
		if h.header.Get("Authorization") != "" || h.header.Get("User-Agent") == "" {
			t.Errorf("HEAD headers %v", h.header)
		}
	}
	slices.Sort(paths)
	if !slices.Equal(paths, []string{"res.cloudinary.com/demo/image/upload/v1/legacy/a.jpg", "res.cloudinary.com/demo/image/upload/v1/legacy/dir/b%20c.png"}) {
		t.Errorf("HEADs %v", paths)
	}
	wantIDs := []string{template + "a.jpg", template + "dir/b c.png", "https://other.example.com/x.jpg"}
	if !slices.Equal(itemIDs(res.Items), wantIDs) {
		t.Errorf("ids %v", itemIDs(res.Items))
	}
	if it := res.Items[0]; !it.OK || field(it, FieldAction) != ActionFetched || field(it, FieldStatus) != 200 {
		t.Errorf("item %+v", it)
	}
	if it := res.Items[2]; it.OK || it.Error.Code != string(clierr.Usage) || field(it, FieldAction) != ActionSkipped ||
		it.Error.Message != "This URL does not start with the mapping's template "+template+"." {
		t.Errorf("skipped %+v %+v", it, it.Error)
	}
	// The skipped URL is a usage problem a retry does not fix: no retry tip.
	if res.Outcome != "Fetched 2 of 3 URLs through legacy; 1 skipped." || res.Stop != nil || len(res.Tips) != 0 {
		t.Errorf("outcome %q", res.Outcome)
	}
	if names := output.BatchRecords(res.Items)[0].Names(); !slices.Equal(names, Fields()) {
		t.Errorf("fields %v", names)
	}
	if !strings.Contains(stderr(), "migrate.item: done=2 total=2") || strings.Contains(stderr(), "url=") {
		t.Errorf("progress %q", stderr())
	}
}

// TestMigrateVerbose: -v names each URL and its status in the progress events.
func TestMigrateVerbose(t *testing.T) {
	rc, _, file, stderr := setup(t, template+"a.jpg")
	if _, err := parsed(t, "-v").Run(rc, []string{"legacy", file}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderr(), "migrate.item: done=1 total=1 url="+template+"a.jpg status=200") {
		t.Errorf("progress %q", stderr())
	}
	o := parsed(t, "--verbose")
	if !o.Verbose {
		t.Error("--verbose")
	}
}

// TestMigrateDelimiters: -d splits the file; the escapes are read as characters.
func TestMigrateDelimiters(t *testing.T) {
	cases := []struct {
		flag, content string
	}{
		{",", template + "1.jpg, " + template + "2.jpg,,"},
		{`\t`, template + "1.jpg\t" + template + "2.jpg"},
		{`\r\n`, template + "1.jpg\r\n" + template + "2.jpg\r\n"},
		{`\n`, template + "1.jpg\n" + template + "2.jpg"},
		{"", template + "1.jpg\n" + template + "2.jpg\n"}, // the default
	}
	for _, c := range cases {
		rc, _, file, _ := setup(t, c.content)
		flags := []string{}
		if c.flag != "" {
			flags = []string{"-d", c.flag}
		}
		res, err := parsed(t, flags...).Run(rc, []string{"legacy", file})
		if err != nil || !slices.Equal(itemIDs(res.Items), []string{template + "1.jpg", template + "2.jpg"}) {
			t.Errorf("%q: %v %v", c.flag, err, itemIDs(res.Items))
		}
	}
	// -d '' is USAGE before anything is read or sent.
	rc, api, file, _ := setup(t, "x")
	var e *clierr.Error
	if _, err := parsed(t, "--delimiter", "").Run(rc, []string{"legacy", file}); !errors.As(err, &e) || e.Code != clierr.Usage || len(api.reqs) != 0 {
		t.Errorf("empty -d: %v", err)
	}
}

// TestMigrateFailures: a failed HEAD fails its item with the status; a rate limit stops the run.
func TestMigrateFailures(t *testing.T) {
	rc, api, file, _ := setup(t, template+"ok.jpg\n"+template+"missing.jpg\n")
	api.head = func(path string) (int, http.Header) {
		if strings.Contains(path, "missing") {
			return 404, http.Header{"X-Cld-Error": {"Resource not found - legacy/missing"}}
		}
		return 200, http.Header{}
	}
	res, err := parsed(t).Run(rc, []string{"legacy", file})
	if err != nil || res.Stop != nil || res.Outcome != "Fetched 1 of 2 URLs through legacy; 1 failed." {
		t.Fatalf("%v %+v", err, res)
	}
	if it := res.Items[1]; it.OK || it.Error.Code != string(clierr.NotFound) || field(it, FieldStatus) != 404 || field(it, FieldAction) != nil ||
		!strings.Contains(it.Error.Message, "Resource not found - legacy/missing") {
		t.Errorf("failed item %+v %+v", it, it.Error)
	}
	// A 429 stops the run: the URLs not sent are not attempted.
	var urls []string
	for _, n := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l"} {
		urls = append(urls, template+n+".jpg")
	}
	rc, api, file, _ = setup(t, strings.Join(urls, "\n"))
	api.head = func(string) (int, http.Header) { return 429, http.Header{} }
	res, err = parsed(t).Run(rc, []string{"legacy", file})
	if err != nil || res.Stop == nil || res.Stop.Code != clierr.RateLimited || len(res.Items) != 12 {
		t.Fatalf("429: %v %+v", err, res.Stop)
	}
	notAttempted := 0
	for _, it := range res.Items {
		if it.OK || it.Error.Code != string(clierr.RateLimited) {
			t.Errorf("item %+v", it)
		}
		if it.Error.Message == "Not attempted." {
			notAttempted++
		}
	}
	if notAttempted == 0 || len(api.heads()) > Workers {
		t.Errorf("not attempted %d, HEADs %d", notAttempted, len(api.heads()))
	}
	// A 401 from a delivery URL fails that item only (the HEAD carries no credentials).
	rc, api, file, _ = setup(t, template+"a.jpg\n"+template+"b.jpg")
	api.head = func(p string) (int, http.Header) {
		if strings.Contains(p, "a.jpg") {
			return 401, http.Header{}
		}
		return 200, http.Header{}
	}
	if res, _ := parsed(t).Run(rc, []string{"legacy", file}); res.Stop != nil || !res.Items[1].OK || field(res.Items[0], FieldStatus) != 401 {
		t.Errorf("401: %+v", res)
	}
}

// TestMigrateMappingAndFile: an unknown mapping is NOT_FOUND; a missing file is IO; an empty file
// is nothing to do.
func TestMigrateMappingAndFile(t *testing.T) {
	var e *clierr.Error
	rc, api, file, _ := setup(t, template+"a.jpg")
	api.mapping = "404"
	if _, err := parsed(t).Run(rc, []string{"nope", file}); !errors.As(err, &e) || e.Code != clierr.NotFound ||
		!strings.Contains(e.Fix, "cld api upload-mappings list-upload-mappings") || len(api.heads()) != 0 {
		t.Errorf("unknown: %v", err)
	}
	// An answer without a template (a listing that lacks it) is NOT_FOUND too; one with it is used.
	rc, api, file, _ = setup(t, template+"a.jpg")
	api.mapping = `{"mappings":[{"folder":"other","template":"https://x/"}]}`
	if _, err := parsed(t).Run(rc, []string{"legacy", file}); !errors.As(err, &e) || e.Code != clierr.NotFound {
		t.Errorf("listing without it: %v", err)
	}
	rc, api, file, _ = setup(t, template+"a.jpg")
	api.mapping = `{"mappings":[{"folder":"legacy","template":"` + template + `"}]}`
	if res, err := parsed(t).Run(rc, []string{"legacy", file}); err != nil || !res.Items[0].OK {
		t.Errorf("listing with it: %v %+v", err, res)
	}
	// A missing file: IO, nothing sent.
	rc, api, _, _ = setup(t, "")
	if _, err := parsed(t).Run(rc, []string{"legacy", filepath.Join(t.TempDir(), "none.txt")}); !errors.As(err, &e) || e.Code != clierr.IO ||
		!strings.Contains(e.Message, "does not exist") || len(api.reqs) != 0 {
		t.Errorf("missing: %v", err)
	}
	// An empty file (or only separators): nothing to do, a success.
	rc, api, file, _ = setup(t, "\n \n")
	res, err := parsed(t).Run(rc, []string{"legacy", file})
	if err != nil || len(res.Items) != 0 || !strings.HasPrefix(res.Outcome, "No URLs in ") || len(api.heads()) != 0 {
		t.Errorf("empty: %v %+v", err, res)
	}
	// Wrong arguments: USAGE.
	rc, api, _, _ = setup(t, "")
	if _, err := parsed(t).Run(rc, []string{"legacy"}); !errors.As(err, &e) || e.Code != clierr.Usage || len(api.reqs) != 0 {
		t.Errorf("args: %v", err)
	}
	// No credentials: AUTH_MISSING.
	rc2, _, _ := runctx.NewTest("", nil)
	if _, err := parsed(t).Run(rc2, []string{"legacy", file}); !errors.As(err, &e) || e.Code != clierr.AuthMissing {
		t.Errorf("no credentials: %v", err)
	}
}

// TestMigrateDryRun: the mapping is looked up; no delivery URL is requested.
func TestMigrateDryRun(t *testing.T) {
	rc, api, file, _ := setup(t, template+"a.jpg\nhttps://other/x\n")
	rc.Options.DryRun = true
	res, err := parsed(t).Run(rc, []string{"legacy", file})
	if err != nil || len(api.reqs) != 1 || !res.DryRun || field(res.Items[0], FieldAction) != ActionWouldFetch ||
		field(res.Items[1], FieldAction) != ActionSkipped || res.Outcome != "Would fetch 1 of 2 URLs through legacy; 1 skipped." {
		t.Errorf("%v %d %+v", err, len(api.reqs), res)
	}
}

// TestMigrateCancel: Ctrl-C partway ends the run as CANCELLED.
func TestMigrateCancel(t *testing.T) {
	var urls []string
	for _, n := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l"} {
		urls = append(urls, template+n+".jpg")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rc, api, file, _ := setup(t, strings.Join(urls, "\n"))
	rc.Ctx = ctx
	api.head = func(string) (int, http.Header) { cancel(); return 200, http.Header{} }
	_, err := parsed(t).Run(rc, []string{"legacy", file})
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.Cancelled || len(api.heads()) > Workers {
		t.Errorf("%v %d", err, len(api.heads()))
	}
}

func TestMigrateFlags(t *testing.T) {
	fs := pflag.NewFlagSet("m", pflag.ContinueOnError)
	o := &Options{}
	BindFlags(fs, o)
	if o.Delimiter != "\n" || fs.ShorthandLookup("d").Name != "delimiter" || fs.ShorthandLookup("v").Name != "verbose" || fs.Lookup("concurrent-workers") != nil {
		t.Error("flags")
	}
	// A zero Options (not bound) splits on newlines.
	rc, _, file, _ := setup(t, template+"a.jpg\n"+template+"b.jpg")
	if res, err := (&Options{}).Run(rc, []string{"legacy", file}); err != nil || len(res.Items) != 2 {
		t.Errorf("zero options: %v", err)
	}
	if len(OldShortFlags()) != 0 || len(OldTwoValueFlags()) != 0 {
		t.Error("old flag maps")
	}
}

// rowsOf is "id ok action CODE" per item.
func rowsOf(items []output.ItemOutcome) []string {
	out := make([]string, len(items))
	for i, it := range items {
		s := fmt.Sprintf("%s %v %v", it.ID, it.OK, it.Fields[0].Value)
		if it.Error != nil {
			s += " " + it.Error.Code
		}
		out[i] = s
	}
	return out
}

// Matching on a path-segment boundary, no "." or ".." segment, and no query
// string or fragment silently dropped or joined into a public ID.
func TestMigrateMapsOnSegments(t *testing.T) {
	lines := []string{
		template + "a/b.jpg",              // fetched
		template + "../escape.jpg",        // USAGE
		template + "a/./b.jpg",            // USAGE
		template + "a//b.jpg",             // USAGE
		template + "q.jpg?width=100",      // USAGE: query string
		template + "q.jpg#frag",           // USAGE: fragment
		template,                          // USAGE: no file
		"https://other.example.com/x.jpg", // skipped
	}
	rc, api, _, _ := setup(t, strings.Join(lines, "\n")+"\n")
	file := filepath.Join(t.TempDir(), "urls.txt")
	if err := os.WriteFile(file, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := parsed(t).Run(rc, []string{"legacy", file})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		lines[0] + " true fetched",
		lines[1] + " false <nil> USAGE", lines[2] + " false <nil> USAGE", lines[3] + " false <nil> USAGE",
		lines[4] + " false <nil> USAGE", lines[5] + " false <nil> USAGE", lines[6] + " false <nil> USAGE",
		lines[7] + " false skipped USAGE",
	}
	if got := rowsOf(res.Items); !slices.Equal(got, want) {
		t.Errorf("rows\n%q\nwant\n%q", got, want)
	}
	if h := api.heads(); len(h) != 1 || !strings.HasSuffix(h[0].path, "/legacy/a/b.jpg") {
		t.Errorf("heads %+v", h)
	}
	if msg := res.Items[4].Error.Message; !strings.Contains(msg, "query string") {
		t.Errorf("query message %q", msg)
	}
	// Percent-encoded dot segments are dot segments once decoded: refused, never fetched.
	for _, rest := range []string{"%2e%2e/escape.jpg", "%2E%2E/escape.jpg", ".%2e/escape.jpg", "a/%2e/b.jpg",
		"a/%2E/b.jpg", "a%2F..%2Fb.jpg", "%2e./x.jpg"} {
		problemID, problem, ok := mapURL(mapping{folder: "legacy", template: template}, template+rest)
		if !ok || problemID != "" || !strings.Contains(problem, `".."`) {
			t.Errorf("%s: id %q, problem %q, ok %v; want the dot-segment refusal", rest, problemID, problem, ok)
		}
	}
	if id, problem, _ := mapURL(mapping{folder: "legacy", template: template}, template+"a%20b/c%2ed.jpg"); problem != "" || id != "legacy/a%20b/c%2ed.jpg" {
		t.Errorf("an encoded name that is not a dot segment: id %q, problem %q", id, problem)
	}
	if msg := res.Items[4].Error.Message; !strings.Contains(msg, "query string") {
		t.Errorf("query message %q", msg)
	}

	// A template without a trailing slash matches only on a segment boundary.
	rc, api, _, _ = setup(t, "")
	api.mapping = `{"folder":"legacy","template":"https://h.example.com/img"}`
	two := filepath.Join(t.TempDir(), "two.txt")
	_ = os.WriteFile(two, []byte("https://h.example.com/imgX/q.jpg\nhttps://h.example.com/img/q.jpg\n"), 0o644)
	res, err = parsed(t).Run(rc, []string{"legacy", two})
	if err != nil {
		t.Fatal(err)
	}
	if got := rowsOf(res.Items); !slices.Equal(got, []string{"https://h.example.com/imgX/q.jpg false skipped USAGE", "https://h.example.com/img/q.jpg true fetched"}) {
		t.Errorf("rows %q", got)
	}
	if h := api.heads(); len(h) != 1 || !strings.HasSuffix(h[0].path, "/legacy/q.jpg") {
		t.Errorf("heads %+v", h)
	}
}

// The default newline delimiter streams the file; another delimiter reads it whole, capped.
func TestMigrateReadsLargeFiles(t *testing.T) {
	dir := t.TempDir()
	big := filepath.Join(dir, "big.txt")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	// Just over the cap, newline-separated: read line by line.
	line := strings.Repeat("x", 1023) + "\n"
	for n := 0; n <= MaxFileSize/len(line); n++ {
		_, _ = f.WriteString(line)
	}
	_ = f.Close()
	urls, err := readURLs(big, "\n")
	if err != nil || len(urls) != MaxFileSize/len(line)+1 {
		t.Fatalf("%d URLs, %v", len(urls), err)
	}
	// With -d , the same file is too large to read at once: IO with a fix.
	_, err = readURLs(big, ",")
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.IO || e.Fix == "" {
		t.Errorf("-d ,: %v", err)
	}
	small := filepath.Join(dir, "small.txt")
	_ = os.WriteFile(small, []byte("a, b,,c\r\n"), 0o644)
	if got, err := readURLs(small, ","); err != nil || !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Errorf("-d ,: %q %v", got, err)
	}
	crlf := filepath.Join(dir, "crlf.txt")
	_ = os.WriteFile(crlf, []byte("a\r\n\r\nb"), 0o644)
	if got, err := readURLs(crlf, "\n"); err != nil || !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("crlf: %q %v", got, err)
	}
}
