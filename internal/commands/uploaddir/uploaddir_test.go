package uploaddir

import (
	"context"
	"crypto/sha1" //nolint:gosec // the Upload API's default signature algorithm
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/compat"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/shellword"
	engine "github.com/cloudinary/cloudinary-cli/v2/internal/core/upload"
)

// A dummy key pair; none is real.
const (
	testURL    = "cloudinary://123456789012345:abcdefghijklmnopqrstuvwxyz1@demo"
	testSecret = "abcdefghijklmnopqrstuvwxyz1"
)

// sent is one request the fake received.
type sent struct {
	method   string
	path     string
	query    string
	fields   map[string]string
	fileName string
	file     []byte
	header   http.Header
}

// fakeAPI answers GET config with mode, and parses each multipart upload, answering with reply.
// before, when set, runs before the reply (outside the lock) so a test can hold a request.
type fakeAPI struct {
	mu     sync.Mutex
	mode   string
	reqs   []sent
	reply  func(n int, s sent) (int, string)
	before func(s sent)
	// search answers POST resources/search (the duplicate check of dynamic folder mode); nil
	// answers an empty page. Its body is kept in fields["body"].
	search func(body string) (int, string)
	// stallSearch makes the search wait until it is given up; searchHeader are its answer's
	// headers (Retry-After).
	stallSearch  bool
	searchHeader http.Header
}

func (f *fakeAPI) Do(req *http.Request) (*http.Response, error) {
	s := sent{method: req.Method, path: req.URL.Path, query: req.URL.RawQuery, fields: map[string]string{}, header: req.Header}
	if strings.HasSuffix(req.URL.Path, "/resources/search") {
		data, _ := io.ReadAll(req.Body)
		s.fields["body"] = string(data)
		f.mu.Lock()
		f.reqs = append(f.reqs, s)
		f.mu.Unlock()
		if f.stallSearch {
			<-req.Context().Done()
			return nil, req.Context().Err()
		}
		status, body := 200, `{"total_count":0,"resources":[]}`
		if f.search != nil {
			status, body = f.search(string(data))
		}
		h := http.Header{}
		for k, v := range f.searchHeader {
			h[k] = v
		}
		return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	if req.Method == http.MethodGet {
		f.mu.Lock()
		f.reqs = append(f.reqs, s)
		f.mu.Unlock()
		body := fmt.Sprintf(`{"settings":{"folder_mode":%q}}`, f.mode)
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	_, mp, err := mime.ParseMediaType(req.Header.Get("Content-Type"))
	if err != nil {
		return nil, err
	}
	r := multipart.NewReader(req.Body, mp["boundary"])
	for {
		p, err := r.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		data, _ := io.ReadAll(p)
		if p.FileName() != "" {
			s.fileName, s.file = p.FileName(), data
			continue
		}
		s.fields[p.FormName()] = string(data)
	}
	if f.before != nil {
		f.before(s)
	}
	f.mu.Lock()
	f.reqs = append(f.reqs, s)
	n := len(f.reqs)
	f.mu.Unlock()
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	status, body := f.reply(n, s)
	h := http.Header{}
	if status == 429 {
		h.Set("Retry-After", "3600")
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body))}, nil
}

// uploads returns the upload requests (not the config read), sorted by file name so tests do
// not depend on the order the workers sent them in.
func (f *fakeAPI) uploads() []sent {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []sent
	for _, s := range f.reqs {
		if s.method == http.MethodPost && !strings.HasSuffix(s.path, "/resources/search") {
			out = append(out, s)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].fileName < out[j].fileName })
	return out
}

func (f *fakeAPI) configReads() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, s := range f.reqs {
		if s.method == http.MethodGet {
			n++
		}
	}
	return n
}

// okReply answers like a fixed-folder service: public ID from folder and file name.
func okReply(_ int, s sent) (int, string) {
	name := strings.TrimSuffix(s.fileName, filepath.Ext(s.fileName))
	if f := s.fields["folder"]; f != "" {
		name = f + "/" + name
	}
	return 200, fmt.Sprintf(`{"public_id":%q,"resource_type":"image","type":"upload","bytes":%d,"asset_folder":%q}`,
		name, len(s.file), s.fields["asset_folder"])
}

func setup(t *testing.T, mode string, reply func(int, sent) (int, string)) (*runctx.Context, *fakeAPI) {
	t.Helper()
	rc, _, _ := runctx.NewTest("", map[string]string{"CLOUDINARY_URL": testURL})
	api := &fakeAPI{mode: mode, reply: reply}
	rc.HTTP = api
	// The fixed folder mode's defaults can replace assets, so the run asks; these tests are
	// about the uploads, so they confirm. TestAsksBeforeReplacing covers the question.
	rc.Options.Yes = true
	return rc, api
}

func parsed(t *testing.T, flags ...string) *Options {
	t.Helper()
	o := &Options{}
	fs := pflag.NewFlagSet("upload_dir", pflag.ContinueOnError)
	BindFlags(fs, o)
	if err := fs.Parse(flags); err != nil {
		t.Fatal(err)
	}
	o.StateDir = filepath.Join(t.TempDir(), "state")
	return o
}

func write(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// tree makes <tmp>/shoes with files in two sub-folders, at the top, and hidden ones.
func tree(t *testing.T) (root, shoes string) {
	t.Helper()
	root = t.TempDir()
	shoes = filepath.Join(root, "shoes")
	for _, n := range []string{"top.png", "boots/b1.png", "boots/b2.jpg", "sandals/s1.png", "sandals/deep/s2.png",
		".hidden.png", ".git/config.png", "boots/.cache/x.png", "notes.txt"} {
		write(t, shoes, n, "data:"+n)
	}
	return root, shoes
}

func signatureOK(s sent) bool {
	var keys []string
	for k := range s.fields {
		switch k {
		case "file", "api_key", "signature", "resource_type", "cloud_name":
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + "=" + s.fields[k]
	}
	sum := sha1.Sum([]byte(strings.Join(parts, "&") + testSecret)) //nolint:gosec // see import
	return hex.EncodeToString(sum[:]) == s.fields["signature"]
}

func errCode(err error) clierr.Code {
	var e *clierr.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

func ids(items []output.ItemOutcome) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.ID
	}
	return out
}

func field(it output.ItemOutcome, name string) any {
	for _, f := range it.Fields {
		if f.Name == name {
			return f.Value
		}
	}
	return "<missing>"
}

// Acceptance 1 and 3: the structure is kept under <folder>/<dir name>; hidden files, hidden
// folders and .git are left out; every file has an outcome in sorted order.
func TestUploadsTreeFixed(t *testing.T) {
	_, shoes := tree(t)
	rc, api := setup(t, "fixed", okReply)
	res, err := parsed(t, "-f", "products").Run(rc, []string{shoes})
	if err != nil {
		t.Fatal(err)
	}
	wantRel := []string{"boots/b1.png", "boots/b2.jpg", "notes.txt", "sandals/deep/s2.png", "sandals/s1.png", "top.png"}
	var want []string
	for _, r := range wantRel {
		want = append(want, filepath.Join(shoes, filepath.FromSlash(r)))
	}
	if res.Kind != output.KindBatch || !slices.Equal(ids(res.Items), want) {
		t.Fatalf("items %q, want %q", ids(res.Items), want)
	}
	if api.configReads() != 1 {
		t.Errorf("%d config reads, want 1", api.configReads())
	}
	folders := map[string]string{}
	for _, s := range api.uploads() {
		folders[s.fileName] = s.fields["folder"]
		if s.path != "/v1_1/demo/auto/upload" || !signatureOK(s) {
			t.Errorf("%s: path %s, signature ok %v", s.fileName, s.path, signatureOK(s))
		}
		for k, v := range map[string]string{"use_filename": "1", "unique_filename": "0", "invalidate": "1"} {
			if s.fields[k] != v {
				t.Errorf("%s: %s=%q, want %q", s.fileName, k, s.fields[k], v)
			}
		}
		for _, k := range []string{"asset_folder", "use_filename_as_display_name", "upload_preset", "raw_transformation", "transformation", "overwrite"} {
			if _, ok := s.fields[k]; ok {
				t.Errorf("%s: %s sent", s.fileName, k)
			}
		}
	}
	wantFolders := map[string]string{"b1.png": "products/shoes/boots", "b2.jpg": "products/shoes/boots",
		"notes.txt": "products/shoes", "s2.png": "products/shoes/sandals/deep", "s1.png": "products/shoes/sandals",
		"top.png": "products/shoes"}
	if fmt.Sprint(folders) != fmt.Sprint(wantFolders) {
		t.Errorf("folders %v, want %v", folders, wantFolders)
	}
	for _, it := range res.Items {
		if !it.OK || field(it, "action") != "uploaded" || field(it, "public_id") == nil || field(it, "bytes") == nil {
			t.Errorf("item %+v", it)
		}
	}
	if v := field(res.Items[0], "public_id"); v != "products/shoes/boots/b1" {
		t.Errorf("public_id %v", v)
	}
	if res.Outcome != "Uploaded 6 files from "+shoes+" to products/shoes in demo." || res.Stop != nil || len(res.Tips) != 0 {
		t.Errorf("outcome %q", res.Outcome)
	}
	// Every item record has the declared fields, in order.
	for _, r := range output.BatchRecords(res.Items) {
		if !slices.Equal(r.Names(), Fields()) {
			t.Errorf("record names %v", r.Names())
		}
	}
}

func TestIncludeHidden(t *testing.T) {
	_, shoes := tree(t)
	rc, api := setup(t, "fixed", okReply)
	res, err := parsed(t, "-H").Run(rc, []string{shoes})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 9 || len(api.uploads()) != 9 {
		t.Fatalf("%d items, %d uploads, want 9", len(res.Items), len(api.uploads()))
	}
	got := map[string]string{}
	for _, s := range api.uploads() {
		got[s.fileName] = s.fields["folder"]
	}
	if got[".hidden.png"] != "shoes" || got["config.png"] != "shoes/.git" || got["x.png"] != "shoes/boots/.cache" {
		t.Errorf("hidden folders %v", got)
	}
}

// The destination rule, ported from get_destination_folder.
func TestDestination(t *testing.T) {
	for _, c := range []struct {
		folder, dir, rel, want string
	}{
		{"products", "shoes", "a.png", "products/shoes"},
		{"products", "shoes", "x/y/a.png", "products/shoes/x/y"},
		{"", "shoes", "a.png", "shoes"},
		{"", "shoes", "x/a.png", "shoes/x"},
		{"products", "", "a.png", "products"},
		{"products", "", "x/a.png", "products/x"},
		{"", "", "a.png", ""},
		{"", "", "x/a.png", "x"},
		{"/a/b/", "shoes", "a.png", "a/b//shoes"}, // as the old join then strip did
		{"products", "shoes", "", "products/shoes"},
		{"p", "my shöes", "sub dir/a.png", "p/my shöes/sub dir"},
	} {
		if got := destination(c.folder, c.dir, c.rel); got != c.want {
			t.Errorf("destination(%q, %q, %q) = %q, want %q", c.folder, c.dir, c.rel, got, c.want)
		}
	}
}

func TestExcludeDirNameAndEmptyFolder(t *testing.T) {
	_, shoes := tree(t)
	rc, api := setup(t, "fixed", okReply)
	res, err := parsed(t, "-e").Run(rc, []string{shoes})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, s := range api.uploads() {
		f, ok := s.fields["folder"]
		if !ok {
			f = "<none>"
		}
		got[s.fileName] = f
	}
	// The top level has an empty destination, which the old SDK dropped: no folder at all.
	if got["top.png"] != "<none>" || got["b1.png"] != "boots" || got["s2.png"] != "sandals/deep" {
		t.Errorf("folders %v", got)
	}
	if res.Outcome != "Uploaded 6 files from "+shoes+" to demo." {
		t.Errorf("outcome %q", res.Outcome)
	}
}

// The directory "." is named by its real name, and the IDs are relative to the working
// directory as given.
func TestDotDirectory(t *testing.T) {
	_, shoes := tree(t)
	t.Chdir(shoes)
	rc, api := setup(t, "fixed", okReply)
	res, err := parsed(t, "-f", "p").Run(rc, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Items[0].ID != filepath.Join("boots", "b1.png") {
		t.Errorf("first ID %q", res.Items[0].ID)
	}
	for _, s := range api.uploads() {
		if !strings.HasPrefix(s.fields["folder"], "p/shoes") {
			t.Errorf("%s folder %q", s.fileName, s.fields["folder"])
		}
	}
	if res.Outcome != "Uploaded 6 files from . to p/shoes in demo." {
		t.Errorf("outcome %q", res.Outcome)
	}
	// "./" and a trailing slash name the same directory.
	rc, api = setup(t, "fixed", okReply)
	if _, err := parsed(t).Run(rc, []string{"./"}); err != nil || api.uploads()[0].fields["folder"] != "shoes/boots" {
		t.Errorf("./: %v", err)
	}
}

func TestGlobMatcher(t *testing.T) {
	files := []string{"a.jpg", "a.png", ".h.jpg", "sub/b.jpg", "sub/c.png", "sub/deep/d.jpg", "other/e.jpg"}
	for _, c := range []struct {
		pattern string
		want    []string
	}{
		{"**/*", files},
		{"*", []string{"a.jpg", "a.png", ".h.jpg"}},
		{"*.jpg", []string{"a.jpg", ".h.jpg"}},
		{"**/*.png", []string{"a.png", "sub/c.png"}},
		{"sub/*", []string{"sub/b.jpg", "sub/c.png"}},
		{"sub/**/*.jpg", []string{"sub/b.jpg", "sub/deep/d.jpg"}},
		{"./sub/*.png", []string{"sub/c.png"}},
		{"**", files},
		{"**/**/*.jpg", []string{"a.jpg", ".h.jpg", "sub/b.jpg", "sub/deep/d.jpg", "other/e.jpg"}},
		{"?.png", []string{"a.png"}},
		{"[ab].*", []string{"a.jpg", "a.png"}},
		{"*/d.jpg", nil},
		{"A.JPG", nil},
	} {
		g, ok := parseGlob(c.pattern)
		if !ok {
			t.Errorf("%q not accepted", c.pattern)
			continue
		}
		var got []string
		for _, f := range files {
			if g.match(f) {
				got = append(got, f)
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%q matched %q, want %q", c.pattern, got, c.want)
		}
	}
	for _, bad := range []string{"", " ", "/abs/*", "../*", "a/../b", "[a", "."} {
		if _, ok := parseGlob(bad); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}

// Acceptance 2: -g selects the files.
func TestGlobFlag(t *testing.T) {
	_, shoes := tree(t)
	rc, _ := setup(t, "fixed", okReply)
	res, err := parsed(t, "-g", "**/*.png").Run(rc, []string{shoes})
	if err != nil {
		t.Fatal(err)
	}
	var rels []string
	for _, id := range ids(res.Items) {
		r, _ := filepath.Rel(shoes, id)
		rels = append(rels, filepath.ToSlash(r))
	}
	if !slices.Equal(rels, []string{"boots/b1.png", "sandals/deep/s2.png", "sandals/s1.png", "top.png"}) {
		t.Errorf("files %q", rels)
	}
	// Hidden folders stay out even when the pattern names them.
	rc, _ = setup(t, "fixed", okReply)
	res, err = parsed(t, "--glob_pattern", ".git/*").Run(rc, []string{shoes})
	if err != nil || len(res.Items) != 0 || res.Outcome != "No files to upload in "+shoes+"." {
		t.Errorf(".git without -H: %v %d %q", err, len(res.Items), res.Outcome)
	}
}

// Acceptance 4: -o, -O, -t and -p reach the request and win over the defaults, but not over
// the destination; the signature covers them. -t is raw_transformation, which the old SDK's
// build_upload_params sends as transformation.
func TestOptionsReachRequest(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "d/a.png", "A")
	rc, api := setup(t, "fixed", okReply)
	o := parsed(t, "-t", "w_100,c_fill", "-p", "pre1", "-f", "f",
		"--optional_parameter", assets.JoinOldPair("tags", "a,b"),
		"-o", assets.JoinOldPair("unique_filename", "true"),
		"-o", assets.JoinOldPair("folder", "elsewhere"),
		"--optional-parameter-parsed", assets.JoinOldPair("context", `{"alt":"red shoe"}`),
		"-O", assets.JoinOldPair("use_filename", "false"),
		"-O", assets.JoinOldPair("tags", "c"))
	if _, err := o.Run(rc, []string{filepath.Join(dir, "d")}); err != nil {
		t.Fatal(err)
	}
	s := api.uploads()[0]
	want := map[string]string{
		"transformation": "w_100,c_fill", "upload_preset": "pre1", "tags": "a,b,c", "unique_filename": "true",
		"use_filename": "0", "context": "alt=red shoe", "folder": "f/d", "invalidate": "1",
	}
	for k, v := range want {
		if s.fields[k] != v {
			t.Errorf("%s = %q, want %q", k, s.fields[k], v)
		}
	}
	if !signatureOK(s) {
		t.Error("signature does not verify")
	}
	// -o resource_type changes the endpoint.
	rc, api = setup(t, "fixed", okReply)
	if _, err := parsed(t, "-o", assets.JoinOldPair("resource_type", "raw")).Run(rc, []string{filepath.Join(dir, "d")}); err != nil {
		t.Fatal(err)
	}
	if p := api.uploads()[0].path; p != "/v1_1/demo/raw/upload" {
		t.Errorf("path %s", p)
	}
}

// For the same options, the body is what `cld uploader upload FILE key=value` sends.
func TestSameAsUploaderUpload(t *testing.T) {
	dir := t.TempDir()
	f := write(t, dir, "d/a.png", "A")
	for _, c := range []struct {
		mode  string
		flags []string
		args  []string
	}{
		{"fixed", []string{"-o", assets.JoinOldPair("tags", "x,y")},
			[]string{"use_filename=true", "unique_filename=false", "invalidate=true", "tags=x,y", "folder=d"}},
		{"dynamic", []string{"-t", "e_grayscale", "-O", assets.JoinOldPair("overwrite", "false"), "-f", "top"},
			[]string{"use_filename_as_display_name=true", "raw_transformation=e_grayscale", "overwrite=false", "asset_folder=top/d"}},
	} {
		rc, api := setup(t, c.mode, okReply)
		if _, err := parsed(t, c.flags...).Run(rc, []string{filepath.Join(dir, "d")}); err != nil {
			t.Fatal(err)
		}
		inv, _, err := compat.ParseArgv(compat.Uploader, append([]string{"upload", f}, c.args...))
		if err != nil {
			t.Fatal(err)
		}
		plan, err := compat.Build(inv, compat.BuildOptions{CloudName: "demo"})
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]string{}
		for _, p := range plan.Requests[0].Body {
			if p.Key != "timestamp" && p.Key != "file" {
				want[p.Key] = fmt.Sprint(p.Value)
			}
		}
		_ = plan.Close()
		got := map[string]string{}
		for k, v := range api.uploads()[0].fields {
			switch k {
			case "timestamp", "signature", "api_key":
				continue
			}
			got[k] = v
		}
		// The wire form of a bool in compat is a Go bool; the multipart body sends 1 or 0.
		for k, v := range want {
			switch v {
			case "true":
				want[k] = "1"
			case "false":
				want[k] = "0"
			}
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s: upload_dir sent %v, uploader upload sends %v", c.mode, got, want)
		}
	}
}

func TestDynamicDefaults(t *testing.T) {
	_, shoes := tree(t)
	rc, api := setup(t, "dynamic", okReply)
	res, err := parsed(t, "-f", "products").Run(rc, []string{shoes})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range api.uploads() {
		if s.fields["use_filename_as_display_name"] != "1" || !strings.HasPrefix(s.fields["asset_folder"], "products/shoes") {
			t.Errorf("%s: %v", s.fileName, s.fields)
		}
		for _, k := range []string{"folder", "use_filename", "unique_filename", "invalidate"} {
			if _, ok := s.fields[k]; ok {
				t.Errorf("%s: %s sent in dynamic mode", s.fileName, k)
			}
		}
	}
	if len(res.Items) != 6 {
		t.Errorf("%d items", len(res.Items))
	}
}

// -fm sets the folder mode without the config request, in any letter case.
func TestFolderModeFlagSkipsConfig(t *testing.T) {
	_, shoes := tree(t)
	rc, api := setup(t, "fixed", okReply)
	if _, err := parsed(t, "--folder-mode", "Dynamic").Run(rc, []string{shoes}); err != nil {
		t.Fatal(err)
	}
	if api.configReads() != 0 || api.uploads()[0].fields["asset_folder"] == "" {
		t.Errorf("config reads %d, fields %v", api.configReads(), api.uploads()[0].fields)
	}
}

// Acceptance 6: a failing file fails its item; the run goes on and ends PARTIAL (a batch with a
// failure and no Stop).
func TestFailingFile(t *testing.T) {
	_, shoes := tree(t)
	write(t, shoes, "zz-empty.png", "")
	rc, api := setup(t, "fixed", func(n int, s sent) (int, string) {
		if s.fileName == "b2.jpg" {
			return 400, `{"error":{"message":"Invalid image file"}}`
		}
		return okReply(n, s)
	})
	res, err := parsed(t, "-w", "2").Run(rc, []string{shoes})
	if err != nil {
		t.Fatal(err)
	}
	if res.Stop != nil || len(res.Items) != 7 || len(api.uploads()) != 6 {
		t.Fatalf("stop %v, %d items, %d uploads", res.Stop, len(res.Items), len(api.uploads()))
	}
	b2, empty := res.Items[1], res.Items[6]
	if b2.OK || b2.Error.Code != "API" || !strings.Contains(b2.Error.Message, "Invalid image file") ||
		field(b2, "action") != nil || field(b2, "public_id") != nil {
		t.Errorf("b2 %+v %+v", b2, b2.Error)
	}
	if empty.OK || empty.Error.Code != "USAGE" {
		t.Errorf("empty file %+v", empty)
	}
	// A 400 and an empty file fail again the same way: no retry tip.
	if res.Outcome != "Uploaded 5 of 7 files from "+shoes+" to shoes in demo; 2 failed." || len(res.Tips) != 0 {
		t.Errorf("outcome %q tips %q", res.Outcome, res.Tips)
	}
}

// A rate limit over the wait cap stops the run: the files after it are not attempted and Stop
// is RATE_LIMITED. With one worker the order is fixed.
func TestRateLimitStops(t *testing.T) {
	_, shoes := tree(t)
	for status, code := range map[int]clierr.Code{429: clierr.RateLimited, 401: clierr.AuthInvalid} {
		rc, api := setup(t, "fixed", func(n int, s sent) (int, string) {
			if s.fileName == "notes.txt" {
				return status, `{"error":{"message":"slow down"}}`
			}
			return okReply(n, s)
		})
		res, err := parsed(t, "-w", "1").Run(rc, []string{shoes})
		if err != nil {
			t.Fatal(err)
		}
		if res.Stop == nil || res.Stop.Code != code || len(api.uploads()) != 3 || len(res.Items) != 6 {
			t.Fatalf("%d: stop %+v, %d uploads, %d items", status, res.Stop, len(api.uploads()), len(res.Items))
		}
		it := res.Items
		if !it[0].OK || !it[1].OK || it[2].OK || it[2].Error.Code != string(code) {
			t.Errorf("%d: first items %+v %+v %+v", status, it[0], it[1], it[2])
		}
		for _, x := range it[3:] {
			if x.OK || *x.Error != (output.ItemError{Code: string(code), Message: "Not attempted.", NotAttempted: true}) {
				t.Errorf("%d: later item %+v %+v", status, x, x.Error)
			}
		}
		if res.Outcome != "Uploaded 2 of 6 files from "+shoes+" to shoes in demo; 4 failed." {
			t.Errorf("outcome %q", res.Outcome)
		}
	}
}

// The worker limit holds, and the outcome order does not depend on the order uploads finish
// in: each request waits on a latch that the test opens in reverse order.
func TestWorkersAndOrder(t *testing.T) {
	dir := t.TempDir()
	for i := range 6 {
		write(t, dir, fmt.Sprintf("d/f%d.png", i), "x")
	}
	var (
		mu      sync.Mutex
		running int
		peak    int
	)
	arrived := make(chan string, 6)
	gates := map[string]chan struct{}{}
	for i := range 6 {
		gates[fmt.Sprintf("f%d.png", i)] = make(chan struct{})
	}
	rc, api := setup(t, "fixed", okReply)
	api.before = func(s sent) {
		mu.Lock()
		running++
		peak = max(peak, running)
		mu.Unlock()
		arrived <- s.fileName
		<-gates[s.fileName]
		mu.Lock()
		running--
		mu.Unlock()
	}
	o := parsed(t, "-w", "3")
	type ran struct {
		res output.Result
		err error
	}
	out := make(chan ran, 1)
	go func() {
		res, err := o.Run(rc, []string{filepath.Join(dir, "d")})
		out <- ran{res, err}
	}()
	// Three arrive (the limit); release them last-first, then the next ones as they arrive.
	var first []string
	for range 3 {
		first = append(first, <-arrived)
	}
	for i := len(first) - 1; i >= 0; i-- {
		close(gates[first[i]])
	}
	for range 3 {
		close(gates[<-arrived])
	}
	r := <-out
	if r.err != nil {
		t.Fatal(r.err)
	}
	if peak > 3 {
		t.Errorf("peak %d workers, limit 3", peak)
	}
	for i, it := range r.res.Items {
		if want := filepath.Join(dir, "d", fmt.Sprintf("f%d.png", i)); it.ID != want || !it.OK {
			t.Errorf("item %d: %+v", i, it)
		}
	}
}

func TestCancellation(t *testing.T) {
	_, shoes := tree(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rc, _, stderr := runctx.NewTest("", map[string]string{"CLOUDINARY_URL": testURL})
	api := &fakeAPI{mode: "fixed", reply: func(n int, s sent) (int, string) {
		if s.fileName == "b2.jpg" {
			cancel() // Ctrl-C while the second file is in flight
		}
		return okReply(n, s)
	}}
	rc.HTTP = api
	rc.Ctx = ctx
	rc.Options.Yes = true // fixed mode asks before it can replace (TestAsksBeforeReplacing)
	_, err := parsed(t, "-w", "1").Run(rc, []string{shoes})
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.Cancelled || e.Message != "Interrupted after 2 of 6." {
		t.Fatalf("error %v", err)
	}
	if len(api.uploads()) != 2 {
		t.Errorf("%d uploads, want 2", len(api.uploads()))
	}
	if !strings.HasSuffix(stderr.String(), "upload_dir.cancelled: done=2 total=6\n") {
		t.Errorf("progress %q", stderr)
	}
}

func TestUsageErrors(t *testing.T) {
	dir := t.TempDir()
	f := write(t, dir, "a.png", "A")
	for _, c := range []struct {
		flags []string
		args  []string
	}{
		{[]string{"-w", "0"}, []string{dir}},
		{[]string{"-w", "-3"}, []string{dir}},
		{nil, []string{filepath.Join(dir, "missing")}},
		{nil, []string{f}},
		{nil, []string{dir, dir}},
		{[]string{"-g", "../*"}, []string{dir}},
		{[]string{"-g", "[a"}, []string{dir}},
		{[]string{"--folder-mode", "flat"}, []string{dir}},
		{[]string{"-o", assets.JoinOldPair("api_secret", "x")}, []string{dir}},
		{[]string{"-o", assets.JoinOldPair("resource_type", "x/y")}, []string{dir}},
	} {
		rc, api := setup(t, "fixed", okReply)
		rc.Options.NoInput = true
		_, err := parsed(t, c.flags...).Run(rc, c.args)
		var e *clierr.Error
		if !errors.As(err, &e) || e.Code != clierr.Usage || e.Fix == "" || len(api.reqs) != 0 {
			t.Errorf("%v %v: %v; %d requests", c.flags, c.args, err, len(api.reqs))
		}
	}
	// No credentials: AUTH_MISSING before any request.
	rc, _, _ := runctx.NewTest("", nil)
	if _, err := parsed(t).Run(rc, []string{dir}); errCode(err) != clierr.AuthMissing {
		t.Errorf("no credentials: %v", err)
	}
	// Non-interactive and nothing asked: a run with prompts off just uploads.
	rc, api := setup(t, "fixed", okReply)
	rc.Options.NoInput = true
	if _, err := parsed(t).Run(rc, []string{dir}); err != nil || len(api.uploads()) != 1 {
		t.Errorf("non-interactive: %v", err)
	}
}

func TestNoFiles(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, ".only-hidden.png", "x")
	rc, api := setup(t, "fixed", okReply)
	res, err := parsed(t).Run(rc, []string{dir})
	if err != nil || res.Kind != output.KindBatch || len(res.Items) != 0 || len(api.reqs) != 0 ||
		res.Outcome != "No files to upload in "+dir+"." {
		t.Errorf("%v %+v", err, res)
	}
}

// A file over the threshold goes in parts through the engine.
func TestInParts(t *testing.T) {
	dir := t.TempDir()
	size := int(engine.MinPartSize) + 1000
	write(t, dir, "d/big.bin", strings.Repeat("x", size))
	rc, api := setup(t, "fixed", func(n int, s sent) (int, string) {
		if s.header.Get("Content-Range") == fmt.Sprintf("bytes 0-%d/%d", engine.MinPartSize-1, size) {
			return 200, fmt.Sprintf(`{"done":false,"bytes":%d,"public_id":"d/big.bin"}`, engine.MinPartSize)
		}
		return 200, fmt.Sprintf(`{"done":true,"public_id":"d/big.bin","resource_type":"raw","bytes":%d}`, size)
	})
	o := parsed(t)
	o.threshold, o.partSize = 1<<20, engine.MinPartSize
	res, err := o.Run(rc, []string{filepath.Join(dir, "d")})
	if err != nil {
		t.Fatal(err)
	}
	up := api.uploads()
	if len(up) != 2 || up[0].header.Get("X-Unique-Upload-Id") == "" ||
		up[0].header.Get("X-Unique-Upload-Id") != up[1].header.Get("X-Unique-Upload-Id") {
		t.Fatalf("%d parts", len(up))
	}
	if !res.Items[0].OK || fmt.Sprint(field(res.Items[0], "bytes")) != fmt.Sprint(size) {
		t.Errorf("item %+v", res.Items[0])
	}
}

// Acceptance 5: a dry run sends no write; with -fm, no request at all.
func TestDryRun(t *testing.T) {
	_, shoes := tree(t)
	rc, api := setup(t, "fixed", okReply)
	rc.Options.DryRun = true
	res, err := parsed(t, "-f", "products").Run(rc, []string{shoes})
	if err != nil {
		t.Fatal(err)
	}
	if len(api.uploads()) != 0 || api.configReads() != 1 {
		t.Fatalf("%d uploads, %d config reads", len(api.uploads()), api.configReads())
	}
	if !res.DryRun || res.Outcome != "Would upload 6 files from "+shoes+" to products/shoes in demo." {
		t.Errorf("dry run %v %q", res.DryRun, res.Outcome)
	}
	wantIDs := []any{"products/shoes/boots/b1", "products/shoes/boots/b2", "products/shoes/notes.txt",
		"products/shoes/sandals/deep/s2", "products/shoes/sandals/s1", "products/shoes/top"}
	for i, it := range res.Items {
		if !it.OK || field(it, "action") != "would upload" || field(it, "public_id") != wantIDs[i] || field(it, "bytes") != nil {
			t.Errorf("item %d: %+v", i, it)
		}
	}
	// -fm: no config request; in dynamic mode the public ID is the service's to choose, and the
	// one request is the search for assets already there (a read). Each row says where the file
	// lands (asset_folder), in a dry run only.
	rc, api = setup(t, "fixed", okReply)
	rc.Options.DryRun = true
	res, err = parsed(t, "--folder-mode", "dynamic").Run(rc, []string{shoes})
	if err != nil || len(api.reqs) != 1 || !strings.HasSuffix(api.reqs[0].path, "/resources/search") {
		t.Fatalf("%v, %d requests", err, len(api.reqs))
	}
	if field(res.Items[0], "public_id") != nil || field(res.Items[0], "action") != "would upload" ||
		field(res.Items[0], FieldAssetFolder) != "shoes/boots" || field(res.Items[5], FieldAssetFolder) != "shoes" {
		t.Errorf("dynamic item %+v", res.Items[0])
	}
	// An option that names the asset makes the plan unknowable.
	rc, _ = setup(t, "fixed", okReply)
	rc.Options.DryRun = true
	res, err = parsed(t, "--folder-mode", "fixed", "-o", assets.JoinOldPair("public_id_prefix", "x")).Run(rc, []string{shoes})
	if err != nil || field(res.Items[0], "public_id") != nil {
		t.Errorf("prefix: %v %+v", err, res.Items[0])
	}
}

func TestDoc(t *testing.T) {
	rc, api := setup(t, "fixed", okReply)
	res, err := parsed(t, "-d").Run(rc, []string{"/does/not/exist"})
	if err != nil || res.Kind != output.KindObject || res.Object.ID() != DocURL || !res.IDDefault || len(api.reqs) != 0 {
		t.Errorf("%v %+v", err, res)
	}
}

func TestNonASCIIAndSpacedNames(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "my shöes/sub dir/phötö (1).png", "P")
	rc, api := setup(t, "fixed", okReply)
	rc.Options.DryRun = false
	res, err := parsed(t, "-f", "ünï").Run(rc, []string{filepath.Join(dir, "my shöes")})
	if err != nil {
		t.Fatal(err)
	}
	s := api.uploads()[0]
	if s.fileName != "phötö (1).png" || s.fields["folder"] != "ünï/my shöes/sub dir" || !signatureOK(s) {
		t.Errorf("request %q %v", s.fileName, s.fields)
	}
	if res.Items[0].ID != filepath.Join(dir, "my shöes", "sub dir", "phötö (1).png") {
		t.Errorf("ID %q", res.Items[0].ID)
	}
	// The dry-run plan turns unsafe characters into _, as the service does.
	rc, _ = setup(t, "fixed", okReply)
	rc.Options.DryRun = true
	res, _ = parsed(t, "--folder-mode", "fixed").Run(rc, []string{filepath.Join(dir, "my shöes")})
	if v := field(res.Items[0], "public_id"); v != "my shöes/sub dir/phötö__1_" {
		t.Errorf("planned %v", v)
	}
}

func TestSymlinks(t *testing.T) {
	dir := t.TempDir()
	d := filepath.Join(dir, "d")
	write(t, d, "a.png", "A")
	write(t, dir, "outside/o.png", "O")
	if err := os.Symlink(filepath.Join(d, "a.png"), filepath.Join(d, "link.png")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "missing.png"), filepath.Join(d, "broken.png")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "outside"), filepath.Join(d, "linkdir")); err != nil {
		t.Fatal(err)
	}
	rc, api := setup(t, "fixed", okReply)
	res, err := parsed(t).Run(rc, []string{d})
	if err != nil {
		t.Fatal(err)
	}
	// a.png, broken.png (fails with IO), link.png; the linked folder is not followed.
	if len(res.Items) != 3 || len(api.uploads()) != 2 {
		t.Fatalf("%d items, %d uploads", len(res.Items), len(api.uploads()))
	}
	if b := res.Items[1]; b.OK || b.Error.Code != "IO" {
		t.Errorf("broken link %+v %+v", b, b.Error)
	}
}

func TestProgressAndUnclaimed(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "d/a.png", "A")
	write(t, dir, "d/b.png", "B")
	rc, _, stderr := runctx.NewTest("", map[string]string{"CLOUDINARY_URL": testURL + "?claim_url=https://example.test/claim"})
	rc.HTTP = &fakeAPI{mode: "fixed", reply: okReply}
	rc.Options.Yes = true // fixed mode asks before it can replace (TestAsksBeforeReplacing)
	res, err := parsed(t).Run(rc, []string{filepath.Join(dir, "d")})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderr.String(), "upload_dir.item: done=1 total=2") || !strings.Contains(stderr.String(), "upload_dir.item: done=2 total=2") {
		t.Errorf("progress %q", stderr)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "This cloud was created unclaimed") || strings.Contains(res.Warnings[0], "https://") {
		t.Errorf("warnings %q", res.Warnings)
	}
	// No request time limit unless --timeout.
	if cl, _ := rc.Client(); cl.DefaultTimeout != 0 {
		t.Errorf("timeout %v", cl.DefaultTimeout)
	}
}

func TestOldFlagsExported(t *testing.T) {
	fs := pflag.NewFlagSet("x", pflag.ContinueOnError)
	BindFlags(fs, &Options{})
	for _, m := range []map[string]string{OldShortFlags(), OldTwoValueFlags()} {
		for _, long := range m {
			if fs.Lookup(strings.TrimPrefix(long, "--")) == nil {
				t.Errorf("%s is not a flag", long)
			}
		}
	}
	for _, short := range []string{"g", "H", "o", "O", "t", "f", "p", "e", "w", "d"} {
		if fs.ShorthandLookup(short) == nil {
			t.Errorf("-%s missing", short)
		}
	}
	for _, both := range []string{"concurrent_workers", "concurrent-workers", "glob_pattern", "glob-pattern", "exclude_dir_name", "include_hidden", "folder_mode", "folder-mode"} {
		if fs.Lookup(both) == nil {
			t.Errorf("--%s missing", both)
		}
	}
}

func TestHelpTexts(t *testing.T) {
	if Use != "upload_dir [directory]" || Short == "" || Long == "" {
		t.Errorf("use %q", Use)
	}
	ex := Examples()
	if len(ex) == 0 {
		t.Fatal("no examples")
	}
	for _, e := range ex {
		if !strings.HasPrefix(e, "cld upload_dir ") {
			t.Errorf("example %q", e)
		}
	}
}

// A directory named through a symbolic link was read as empty ("No files to
// upload"). It is walked as the folder it points to; its name in the destination is the one
// typed (the link's), as the old CLI's Path.glob on the joined path gave it.
func TestDirectoryThroughSymlink(t *testing.T) {
	root, shoes := tree(t)
	link := filepath.Join(root, "kicks")
	if err := os.Symlink(shoes, link); err != nil {
		t.Skip("symbolic links are not available here:", err)
	}
	rc, api := setup(t, "fixed", okReply)
	res, err := parsed(t, "-f", "p").Run(rc, []string{link})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 6 || res.Items[0].ID != filepath.Join(link, "boots", "b1.png") {
		t.Fatalf("items %d, first %q", len(res.Items), res.Items[0].ID)
	}
	for _, s := range api.uploads() {
		if !strings.HasPrefix(s.fields["folder"], "p/kicks") {
			t.Errorf("%s folder %q", s.fileName, s.fields["folder"])
		}
	}
	// A link to nothing and a link to a file are USAGE with a fix, and nothing is sent.
	dangling, toFile := filepath.Join(root, "dangling"), filepath.Join(root, "tofile")
	_ = os.Symlink(filepath.Join(root, "nowhere"), dangling)
	_ = os.Symlink(filepath.Join(shoes, "top.png"), toFile)
	for dir, want := range map[string]string{dangling: "points at nothing", toFile: "is not a directory"} {
		rc, api := setup(t, "fixed", okReply)
		_, err := parsed(t).Run(rc, []string{dir})
		var e *clierr.Error
		if !errors.As(err, &e) || e.Code != clierr.Usage || !strings.Contains(e.Message, want) || e.Fix == "" || len(api.reqs) != 0 {
			t.Errorf("%s: %v", dir, err)
		}
	}
}

// -o public_id names one asset; with more than one file every upload would
// land on it. USAGE, before anything is sent; with one file it is allowed.
func TestPublicIDOptionWithManyFiles(t *testing.T) {
	_, shoes := tree(t)
	for _, flags := range [][]string{{"--optional_parameter", assets.JoinOldPair("public_id", "x")},
		{"--optional_parameter_parsed", assets.JoinOldPair("public_id", `"x"`)}} {
		rc, api := setup(t, "fixed", okReply)
		_, err := parsed(t, flags...).Run(rc, []string{shoes})
		var e *clierr.Error
		if !errors.As(err, &e) || e.Code != clierr.Usage || !strings.Contains(e.Message, "public_id names one asset") || len(api.reqs) != 0 {
			t.Errorf("%v: %v, %d requests", flags, err, len(api.reqs))
		}
	}
	one := t.TempDir()
	write(t, one, "only.png", "x")
	rc, api := setup(t, "fixed", okReply)
	if _, err := parsed(t, "--optional_parameter", assets.JoinOldPair("public_id", "x")).Run(rc, []string{one}); err != nil {
		t.Fatal(err)
	}
	if u := api.uploads(); len(u) != 1 || u[0].fields["public_id"] != "x" {
		t.Errorf("uploads %+v", u)
	}
}

// At the package level: a KEY or VALUE that is one of cld's safety flags.
func TestOldPairSafetyFlagRefused(t *testing.T) {
	_, shoes := tree(t)
	rc, api := setup(t, "fixed", okReply)
	_, err := parsed(t, "--optional_parameter", assets.JoinOldPair("tags", "--dry-run")).Run(rc, []string{shoes})
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.Usage || e.Message != "-o takes a KEY and a VALUE, and --dry-run is a flag of cld." || len(api.reqs) != 0 {
		t.Errorf("%v", err)
	}
}

// An upload whose parameters can replace an existing asset asks first: on a terminal it asks
// and a "no" uploads nothing; off a terminal it is USAGE naming --yes, before any upload; --yes
// and --dry-run do not ask. Uploads that cannot replace (overwrite off, unique or random public
// IDs) never ask.
func TestAsksBeforeReplacing(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "d/a.png", "A")
	write(t, dir, "d/b.png", "B")
	d := filepath.Join(dir, "d")
	newRC := func(mode string) (*runctx.Context, *fakeAPI) {
		rc, api := setup(t, mode, okReply)
		rc.Options.Yes = false
		return rc, api
	}

	asks := []struct {
		name  string
		mode  string
		flags []string
	}{
		{"fixed defaults", "fixed", nil},
		{"fixed, overwrite on", "fixed", []string{"-O", assets.JoinOldPair("overwrite", "true")}},
		{"dynamic with a file-name ID", "dynamic", []string{"-O", assets.JoinOldPair("use_filename", "true"), "-O", assets.JoinOldPair("unique_filename", "false")}},
		{"dynamic with a preset", "dynamic", []string{"-p", "pre"}},
	}
	for _, c := range asks {
		rc, api := newRC(c.mode)
		_, err := parsed(t, c.flags...).Run(rc, []string{d})
		var e *clierr.Error
		if !errors.As(err, &e) || e.Code != clierr.Usage {
			t.Fatalf("%s: error %v, want USAGE", c.name, err)
		}
		want := "Confirmation needed: Upload 2 files from " + d + " to d in demo, replacing any asset in demo with the same public ID."
		if e.Message != want || e.Fix != ReplaceFix || !strings.Contains(e.Fix, "--yes") {
			t.Errorf("%s: %q / %q", c.name, e.Message, e.Fix)
		}
		if n := len(api.uploads()); n != 0 {
			t.Errorf("%s: %d uploads before confirming", c.name, n)
		}
	}

	// A single file with -o public_id names the asset: it asks too.
	oneDir := t.TempDir()
	write(t, oneDir, "o/a.png", "A")
	rc, api := newRC("dynamic")
	if _, err := parsed(t, "-o", assets.JoinOldPair("public_id", "x")).Run(rc, []string{filepath.Join(oneDir, "o")}); errCode(err) != clierr.Usage || len(api.uploads()) != 0 {
		t.Errorf("public_id: error %v, %d uploads", err, len(api.uploads()))
	}

	never := []struct {
		name  string
		mode  string
		flags []string
	}{
		{"fixed, overwrite off", "fixed", []string{"-O", assets.JoinOldPair("overwrite", "false")}},
		{"fixed, overwrite off as a string", "fixed", []string{"-o", assets.JoinOldPair("overwrite", "false")}},
		{"fixed, unique file names", "fixed", []string{"-O", assets.JoinOldPair("unique_filename", "true")}},
		{"dynamic defaults: random IDs", "dynamic", nil},
		{"dynamic, a preset with overwrite off", "dynamic", []string{"-p", "pre", "-O", assets.JoinOldPair("overwrite", "false")}},
	}
	for _, c := range never {
		rc, api := newRC(c.mode)
		res, err := parsed(t, c.flags...).Run(rc, []string{d})
		if err != nil || len(api.uploads()) != 2 || len(res.Items) != 2 {
			t.Errorf("%s: error %v, %d uploads", c.name, err, len(api.uploads()))
		}
	}

	// --yes and --dry-run do not ask; a person at a terminal is asked, and "no" sends nothing.
	rc, api = newRC("fixed")
	rc.Options.Yes = true
	if _, err := parsed(t).Run(rc, []string{d}); err != nil || len(api.uploads()) != 2 {
		t.Errorf("--yes: error %v, %d uploads", err, len(api.uploads()))
	}
	rc, api = newRC("fixed")
	rc.Options.DryRun = true
	if res, err := parsed(t).Run(rc, []string{d}); err != nil || len(api.uploads()) != 0 || !res.DryRun {
		t.Errorf("--dry-run: error %v, %d uploads", err, len(api.uploads()))
	}
	for _, answer := range []string{"n\n", "y\n"} {
		rc, _, stderr := runctx.NewTest(answer, map[string]string{"CLOUDINARY_URL": testURL})
		api := &fakeAPI{mode: "fixed", reply: okReply}
		rc.HTTP = api
		rc.StdinIsTerminal = true
		res, err := parsed(t).Run(rc, []string{d})
		if err != nil {
			t.Fatalf("answer %q: %v", answer, err)
		}
		q := "Upload 2 files from " + d + " to d in demo, replacing any asset in demo with the same public ID? [y/N] "
		if !strings.Contains(stderr.String(), q) {
			t.Errorf("answer %q: prompt %q", answer, stderr)
		}
		if answer == "n\n" && (len(api.uploads()) != 0 || res.Outcome != "Nothing uploaded.") {
			t.Errorf("declined: %d uploads, outcome %q", len(api.uploads()), res.Outcome)
		}
		if answer == "y\n" && len(api.uploads()) != 2 {
			t.Errorf("confirmed: %d uploads", len(api.uploads()))
		}
	}
}

// The question counts only the files that will be uploaded: a file that could not be listed
// (an unreadable folder) is a failed item and is neither counted nor read for replacing.
func TestAsksCountsOnlyUploads(t *testing.T) {
	rc, _ := setup(t, "fixed", okReply)
	rc.Options.Yes = false
	o := parsed(t)
	replacing := plan{params: engine.Params{{Key: "use_filename", Value: true}, {Key: "unique_filename", Value: false}}}
	random := plan{params: engine.Params{{Key: "use_filename_as_display_name", Value: true}}}
	listErr := clierr.New(clierr.IO, "Could not read the folder d/x.")
	files := []file{{path: "d/a.png", rel: "a.png"}, {path: "d/x", rel: "x", err: listErr}, {path: "d/b.png", rel: "b.png"}}
	_, err := o.confirmReplace(rc, files, []plan{replacing, replacing, replacing}, "d", "d", "demo")
	var e *clierr.Error
	if !errors.As(err, &e) || !strings.Contains(e.Message, "Upload 2 files from d") {
		t.Errorf("error %v, want a question about 2 files", err)
	}
	// Only the failed item could replace: nothing to ask.
	if ok, err := o.confirmReplace(rc, files, []plan{random, replacing, random}, "d", "d", "demo"); !ok || err != nil {
		t.Errorf("asked about a file that is not uploaded: %v %v", ok, err)
	}
}

// In dynamic folder mode one search (first page only) finds assets already in the destination
// whose display names match files about to be uploaded: a warning counts them and a tip names
// cld sync ("at least": the answer has a cursor). Nothing is asked or blocked; the dry run
// shows the same; a failed search is silent.
func TestDynamicRerunWarnsOfDuplicates(t *testing.T) {
	_, shoes := tree(t)
	there := `{"total_count":3,"resources":[` +
		`{"public_id":"r1","asset_folder":"products/shoes/boots","display_name":"b1"},` +
		`{"public_id":"r2","asset_folder":"products/shoes","display_name":"top"},` +
		`{"public_id":"r3","asset_folder":"products/shoes","display_name":"b1","x_new":true}],"next_cursor":"c2"}`
	wantWarning := "At least 2 files are already in products/shoes (same display name) and would be uploaded again as new assets: " +
		"in dynamic folder mode upload_dir always uploads, so a rerun makes duplicates."
	// The folder is quoted as every command line in a tip is (a Windows path, with its
	// backslashes, is quoted; a temporary folder on Linux or macOS needs no quotes).
	quotedShoes, ok := shellword.Quote(runtime.GOOS, shoes)
	if !ok {
		t.Fatalf("the test folder %q cannot be written in a command", shoes)
	}
	wantTip := "To upload only new and changed files, use cld sync, which compares content first: cld sync " +
		quotedShoes + " products/shoes --push --dry-run"
	for _, dry := range []bool{false, true} {
		rc, api := setup(t, "dynamic", okReply)
		rc.Options.DryRun = dry
		api.search = func(string) (int, string) { return 200, there }
		res, err := parsed(t, "-f", "products").Run(rc, []string{shoes})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(res.Warnings, wantWarning) || !slices.Contains(res.Tips, wantTip) {
			t.Errorf("dry %v: warnings %q tips %q", dry, res.Warnings, res.Tips)
		}
		// Requests: the config read, one search (never a second page), then the uploads.
		searches := 0
		for _, s := range api.reqs {
			if strings.HasSuffix(s.path, "/resources/search") {
				searches++
				if s.fields["body"] != `{"expression":"asset_folder:\"products/shoes/*\"","max_results":500}` {
					t.Errorf("search body %s", s.fields["body"])
				}
			}
		}
		wantUploads := 6
		if dry {
			wantUploads = 0
		}
		if searches != 1 || api.configReads() != 1 || len(api.uploads()) != wantUploads || len(api.reqs) != 2+wantUploads {
			t.Errorf("dry %v: %d searches, %d config reads, %d uploads, %d requests", dry, searches, api.configReads(), len(api.uploads()), len(api.reqs))
		}
	}
	// Nothing matching, a failed search, or an answer cld cannot read: no warning, all uploaded.
	for _, answer := range []func(string) (int, string){
		nil,
		func(string) (int, string) { return 500, `{"error":{"message":"boom"}}` },
		func(string) (int, string) { return 200, `{"resources":"no"}` },
	} {
		rc, api := setup(t, "dynamic", okReply)
		api.search = answer
		res, err := parsed(t, "-f", "products").Run(rc, []string{shoes})
		if err != nil || len(api.uploads()) != 6 {
			t.Fatalf("%v, %d uploads", err, len(api.uploads()))
		}
		for _, w := range res.Warnings {
			if strings.Contains(w, "uploaded again") {
				t.Errorf("warning %q", w)
			}
		}
	}
	// Fixed folder mode makes no search.
	rc, api := setup(t, "fixed", okReply)
	if _, err := parsed(t, "-f", "products").Run(rc, []string{shoes}); err != nil {
		t.Fatal(err)
	}
	for _, s := range api.reqs {
		if strings.HasSuffix(s.path, "/resources/search") {
			t.Errorf("a search in fixed folder mode")
		}
	}
}

// The duplicate search is advisory: sent once, bounded, never waiting out a rate limit; a search
// that never answers or a 420 gives no warning (no rate-limit notice either), and the run goes on.
func TestDuplicateSearchIsAdvisory(t *testing.T) {
	_, shoes := tree(t)
	for _, c := range []struct {
		name  string
		setup func(*fakeAPI)
	}{
		{"a search that never answers", func(a *fakeAPI) { a.stallSearch = true }},
		{"a 420 with Retry-After", func(a *fakeAPI) {
			a.search = func(string) (int, string) { return 420, `{"error":{"message":"Rate Limit Exceeded"}}` }
			a.searchHeader = http.Header{"Retry-After": {"1"}}
		}},
	} {
		for _, dry := range []bool{true, false} {
			rc, api := setup(t, "dynamic", okReply)
			rc.Options.DryRun = dry
			c.setup(api)
			o := parsed(t, "-f", "products")
			o.advisoryTimeout = 50 * time.Millisecond
			res, err := o.Run(rc, []string{shoes})
			if err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			searches := 0
			for _, s := range api.reqs {
				if strings.HasSuffix(s.path, "/resources/search") {
					searches++
				}
			}
			if searches != 1 || len(res.Warnings) != 0 || len(rc.Warnings()) != 0 {
				t.Errorf("%s dry %v: %d searches, warnings %q %q", c.name, dry, searches, res.Warnings, rc.Warnings())
			}
		}
	}
}

// Every row, dry run or not, carries asset_folder: the service's answer when it gives one, else
// the planned destination; a failed row has none. It is a declared field.
func TestRowsCarryAssetFolder(t *testing.T) {
	_, shoes := tree(t)
	if !slices.Equal(Fields(), []string{"id", "ok", "error", "action", "public_id", "bytes", "asset_folder"}) {
		t.Errorf("fields %v", Fields())
	}
	// Fixed mode: the answer's asset_folder is empty (okReply echoes the sent one), so the plan.
	rc, _ := setup(t, "fixed", okReply)
	res, err := parsed(t, "-f", "products").Run(rc, []string{shoes})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range res.Items {
		if field(it, FieldAssetFolder) == nil || !strings.HasPrefix(field(it, FieldAssetFolder).(string), "products/shoes") {
			t.Errorf("fixed row %+v", it)
		}
	}
	// Dynamic: the answer's own value wins.
	rc, _ = setup(t, "dynamic", func(n int, s sent) (int, string) {
		return 200, `{"public_id":"r","asset_folder":"from/service","bytes":1}`
	})
	res, err = parsed(t, "-f", "products").Run(rc, []string{shoes})
	if err != nil {
		t.Fatal(err)
	}
	if field(res.Items[0], FieldAssetFolder) != "from/service" {
		t.Errorf("dynamic row %+v", res.Items[0])
	}
	// A failed row has none.
	rc, _ = setup(t, "fixed", func(int, sent) (int, string) { return 400, `{"error":{"message":"bad"}}` })
	res, _ = parsed(t, "-f", "products").Run(rc, []string{shoes})
	if it := res.Items[0]; it.OK || field(it, FieldAssetFolder) != nil {
		t.Errorf("failed row %+v", it)
	}
	for _, it := range res.Items {
		if !slices.Equal(names(it), Fields()[3:]) {
			t.Errorf("failed row fields %v", names(it))
		}
	}
}

func names(it output.ItemOutcome) []string {
	var out []string
	for _, f := range it.Fields {
		out = append(out, f.Name)
	}
	return out
}

// The duplicate check says only what it knows: no search of the whole cloud (-e with no
// folder), "at least" over a full page or a cursor, no "uploaded again" when the options give
// fixed IDs (they replace, which the replace question covers), and a folder name cannot change
// what is searched.
func TestDuplicateWarningIsHonest(t *testing.T) {
	_, shoes := tree(t)
	one := `{"resources":[{"public_id":"r1","asset_folder":"products/shoes","display_name":"top"}]}`
	run := func(answer string, flags ...string) (output.Result, *fakeAPI) {
		rc, api := setup(t, "dynamic", okReply)
		rc.Options.DryRun = true
		api.search = func(string) (int, string) { return 200, answer }
		res, err := parsed(t, flags...).Run(rc, []string{shoes})
		if err != nil {
			t.Fatal(err)
		}
		return res, api
	}
	searches := func(api *fakeAPI) []string {
		var out []string
		for _, s := range api.reqs {
			if strings.HasSuffix(s.path, "/resources/search") {
				out = append(out, s.fields["body"])
			}
		}
		return out
	}
	// (a) -e and no folder: the destination is the root, so no search and no warning.
	res, api := run(`{"resources":[{"public_id":"r","asset_folder":"","display_name":"top"}]}`, "-e")
	if len(searches(api)) != 0 || len(res.Warnings) != 0 {
		t.Errorf("-e: searches %q warnings %q", searches(api), res.Warnings)
	}
	// (b) a cursor: "at least".
	res, _ = run(strings.TrimSuffix(one, "}")+`,"next_cursor":"c2"}`, "-f", "products")
	if len(res.Warnings) != 1 || !strings.HasPrefix(res.Warnings[0], "At least 1 file is already in products/shoes") {
		t.Errorf("cursor: %q", res.Warnings)
	}
	res, _ = run(one, "-f", "products")
	if len(res.Warnings) != 1 || !strings.HasPrefix(res.Warnings[0], "1 file is already in products/shoes") {
		t.Errorf("one page: %q", res.Warnings)
	}
	// (c) fixed IDs: no duplicate warning.
	res, _ = run(one, "-f", "products", "-O", assets.JoinOldPair("use_filename", "true"), "-O", assets.JoinOldPair("unique_filename", "false"))
	if len(res.Warnings) != 0 {
		t.Errorf("fixed IDs: %q", res.Warnings)
	}
	// (d) quotes and backslashes in the folder are escaped.
	_, api = run(one, "-f", `a"b\c`)
	if got := searches(api); len(got) != 1 || got[0] != `{"expression":"asset_folder:\"a\\\"b\\\\c/shoes/*\"","max_results":500}` {
		t.Errorf("escaped: %q", got)
	}
}

// A dry run with a preset (-p, or -o upload_preset) does not read it: a warning says the rows
// do not reflect its settings. A run without one, and a run that uploads, have no such warning.
func TestDryRunPresetWarning(t *testing.T) {
	_, shoes := tree(t)
	has := func(res output.Result, name string) bool {
		return slices.ContainsFunc(res.Warnings, func(w string) bool {
			return strings.Contains(w, "upload preset "+name) && strings.Contains(w, "not reflected in this dry run")
		})
	}
	for _, flags := range [][]string{{"-p", "web"}, {"--preset", "web"}, {"-o", assets.JoinOldPair("upload_preset", "web")}} {
		rc, api := setup(t, "fixed", okReply)
		rc.Options.DryRun = true
		res, err := parsed(t, append(flags, "--folder-mode", "fixed")...).Run(rc, []string{shoes})
		if err != nil || !has(res, "web") || len(api.uploads()) != 0 {
			t.Errorf("%v: %v %q", flags, err, res.Warnings)
		}
	}
	rc, _ := setup(t, "fixed", okReply)
	rc.Options.DryRun = true
	res, err := parsed(t, "--folder-mode", "fixed").Run(rc, []string{shoes})
	if err != nil || slices.ContainsFunc(res.Warnings, func(w string) bool { return strings.Contains(w, "preset") }) {
		t.Errorf("no preset: %v %q", err, res.Warnings)
	}
	rc, _ = setup(t, "fixed", okReply)
	rc.Options.NoInput, rc.Options.Yes = true, true
	res, err = parsed(t, "-p", "web", "--folder-mode", "fixed").Run(rc, []string{shoes})
	if err != nil || has(res, "web") {
		t.Errorf("real run: %v %q", err, res.Warnings)
	}
}

// On Windows the duplicates tip's cld sync command needs a folder every shell there can take
// (shellword): a folder with a space gets the step in words, with no command and no path in it;
// on Linux the folder is quoted as before.
func TestDynamicRerunTipOnWindows(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "my shoes")
	write(t, dir, "top.png", "data:top")
	there := `{"total_count":1,"resources":[{"public_id":"r2","asset_folder":"products/my shoes","display_name":"top"}]}`
	for goos, want := range map[string]string{
		"windows": "To upload only new and changed files, use cld sync, which compares content first: cld sync with the folder and " +
			"products/my shoes, --push and --dry-run (" + shellword.NotShown + ")",
		"linux": "To upload only new and changed files, use cld sync, which compares content first: cld sync '" + dir +
			"' 'products/my shoes' --push --dry-run",
	} {
		rc, api := setup(t, "dynamic", okReply)
		rc.GOOS = goos
		rc.Options.DryRun = true
		api.search = func(string) (int, string) { return 200, there }
		res, err := parsed(t, "-f", "products").Run(rc, []string{dir})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(res.Tips, want) {
			t.Errorf("%s: tips %q, want %q", goos, res.Tips, want)
		}
		if goos == "windows" && strings.Contains(strings.Join(res.Tips, "\n"), dir) {
			t.Errorf("windows: the folder is in a tip: %q", res.Tips)
		}
	}
}
