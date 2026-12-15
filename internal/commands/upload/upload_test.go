package upload

import (
	"bytes"
	"context"
	"crypto/md5"  //nolint:gosec // the service's etag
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
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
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
	fields   map[string]string
	order    []string
	fileName string
	file     []byte
	header   http.Header
}

// fakeAPI parses each multipart upload and answers with reply. A GET (the metadata read before
// a large upload) is recorded too and answered by get, or 404 in the service's shape.
type fakeAPI struct {
	mu    sync.Mutex
	reqs  []sent
	reply func(n int, s sent) (int, string)
	get   func(path string) (int, string)
	// stallGet makes a GET wait until its request is given up (a stand-in that never answers).
	stallGet bool
	// getHeader are the headers of a GET's answer (Retry-After).
	getHeader http.Header
}

func (f *fakeAPI) Do(req *http.Request) (*http.Response, error) {
	s := sent{method: req.Method, path: req.URL.Path, fields: map[string]string{}, header: req.Header}
	if req.Method == http.MethodGet {
		f.mu.Lock()
		f.reqs = append(f.reqs, s)
		f.mu.Unlock()
		if f.stallGet {
			<-req.Context().Done()
			return nil, req.Context().Err()
		}
		status, body := 404, `{"error":{"message":"Resource not found"}}`
		if f.get != nil {
			status, body = f.get(req.URL.Path)
		}
		h := http.Header{}
		for k, v := range f.getHeader {
			h[k] = v
		}
		return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body))}, nil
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
		s.order = append(s.order, p.FormName())
	}
	f.mu.Lock()
	f.reqs = append(f.reqs, s)
	n := len(f.reqs)
	f.mu.Unlock()
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	status, body := f.reply(n, s)
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

// okReply answers like the service: public ID from folder and file name.
func okReply(existing bool) func(int, sent) (int, string) {
	return func(_ int, s sent) (int, string) {
		name := s.fields["public_id"]
		if name == "" {
			base := s.fileName
			if base == "" {
				base = filepath.Base(s.fields["file"])
			}
			name = strings.TrimSuffix(base, filepath.Ext(base))
		}
		if f := s.fields["folder"]; f != "" {
			name = f + "/" + name
		}
		return 200, fmt.Sprintf(`{"public_id":%q,"resource_type":"image","type":"upload","format":"png",`+
			`"bytes":%d,"width":64,"height":64,"created_at":"2026-11-18T10:00:00Z","asset_folder":%q,`+
			`"secure_url":"https://res.cloudinary.com/demo/image/upload/v1/%s.png","existing":%v,"api_key":"123456789012345"}`,
			name, len(s.file), s.fields["folder"], name, existing)
	}
}

func setup(t *testing.T, reply func(int, sent) (int, string)) (*runctx.Context, *fakeAPI, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	rc, stdout, stderr := runctx.NewTest("", map[string]string{"CLOUDINARY_URL": testURL})
	api := &fakeAPI{reply: reply}
	rc.HTTP = api
	return rc, api, stdout, stderr
}

func parsed(t *testing.T, flags ...string) *Options {
	t.Helper()
	o := &Options{}
	fs := pflag.NewFlagSet("upload", pflag.ContinueOnError)
	BindFlags(fs, o)
	if err := fs.Parse(flags); err != nil {
		t.Fatal(err)
	}
	o.StateDir = filepath.Join(t.TempDir(), "state")
	return o
}

func write(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// signatureOK checks the request's signature over every sent field but file, api_key,
// signature and resource_type, as the Upload API does.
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

// plainFields are the fields of a record of a run without --wait: every declared field but
// those --wait adds.
func plainFields() []string {
	want := slices.DeleteFunc(Fields(), func(f string) bool { return slices.Contains(WaitFields(), f) })
	if !slices.Equal(want, RecordFields()) {
		panic("RecordFields is not Fields without WaitFields")
	}
	return want
}

func errCode(err error) clierr.Code {
	var e *clierr.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

func TestSingleFile(t *testing.T) {
	dir := t.TempDir()
	f := write(t, dir, "photo.png", "PNGDATA")
	rc, api, stdout, stderr := setup(t, okReply(false))
	res, err := parsed(t).Run(rc, []string{f})
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != output.KindList || len(res.Records) != 1 {
		t.Fatalf("result %+v", res)
	}
	rec := res.Records[0]
	if !slices.Equal(rec.Names(), plainFields()) || rec.ID() != "photo" {
		t.Errorf("record %v ID %q", rec.Names(), rec.ID())
	}
	if v, _ := rec.Get("file"); v != f {
		t.Errorf("file %v", v)
	}
	if v, _ := rec.Get("existing"); v != false {
		t.Errorf("existing %v", v)
	}
	if res.Outcome != "Uploaded 1 file to demo." || res.DryRun {
		t.Errorf("outcome %q", res.Outcome)
	}
	if len(res.NextActions) != 1 || res.NextActions[0].Command != "cld url photo" || res.NextActions[0].Kind != output.ActionRun {
		t.Errorf("next %+v", res.NextActions)
	}
	s := api.reqs[0]
	if s.path != "/v1_1/demo/auto/upload" || s.fileName != "photo.png" || string(s.file) != "PNGDATA" {
		t.Errorf("request %s %s %q", s.path, s.fileName, s.file)
	}
	for k, v := range map[string]string{"use_filename": "1", "unique_filename": "0", "overwrite": "0"} {
		if s.fields[k] != v {
			t.Errorf("%s = %q, want %q", k, s.fields[k], v)
		}
	}
	for _, k := range []string{"folder", "public_id", "tags", "upload_preset", "type"} {
		if _, ok := s.fields[k]; ok {
			t.Errorf("%s sent without its flag", k)
		}
	}
	if !signatureOK(s) {
		t.Error("signature does not verify")
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout %q", stdout)
	}
	if got := stderr.String(); !strings.Contains(got, "upload.part: file="+f) || !strings.Contains(got, "upload.done: file="+f+" public_id=photo existing=false") {
		t.Errorf("progress %q", got)
	}
}

func TestFlagsReachRequest(t *testing.T) {
	dir := t.TempDir()
	f := write(t, dir, "a.png", "A")
	rc, api, _, _ := setup(t, okReply(false))
	o := parsed(t, "--folder", "/shop/", "-t", "sale, summer", "--tag", "x", "--preset", "p1",
		"--type", "private", "--resource-type", "image", "--public-id", "hero",
		"--param", "context=alt=Red shoe", "--param", "unique_filename=true", "--param", "eager=w_10,h_10")
	res, err := o.Run(rc, []string{f})
	if err != nil {
		t.Fatal(err)
	}
	s := api.reqs[0]
	want := map[string]string{
		"folder": "shop", "tags": "sale,summer,x", "upload_preset": "p1", "type": "private",
		"public_id": "hero", "context": "alt=Red shoe", "unique_filename": "true",
		"eager": "w_10,h_10", "use_filename": "1", "overwrite": "0",
	}
	for k, v := range want {
		if s.fields[k] != v {
			t.Errorf("%s = %q, want %q", k, s.fields[k], v)
		}
	}
	if s.path != "/v1_1/demo/image/upload" {
		t.Errorf("path %s", s.path)
	}
	if !signatureOK(s) {
		t.Error("signature does not cover every field")
	}
	if res.Outcome != "Uploaded 1 file to shop in demo." {
		t.Errorf("outcome %q", res.Outcome)
	}
}

func TestFolderWalk(t *testing.T) {
	root := t.TempDir()
	write(t, root, "b.png", "B")
	write(t, root, "a.png", "A")
	write(t, root, "sub/deep/c d.png", "C")
	write(t, root, "sub/ünï.png", "U")
	write(t, root, ".hidden.png", "H")
	write(t, root, ".git/x.png", "X")
	write(t, root, "sub/.secret/y.png", "Y")
	if err := os.Symlink(filepath.Join(root, "a.png"), filepath.Join(root, "link.png")); err != nil {
		t.Fatal(err)
	}

	rc, api, _, _ := setup(t, okReply(false))
	res, err := parsed(t, "--folder", "products").Run(rc, []string{root})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range res.Records {
		got = append(got, r.ID())
	}
	want := []string{"products/a", "products/b", "products/sub/deep/c d", "products/sub/ünï"}
	if !slices.Equal(got, want) {
		t.Errorf("IDs %q, want %q", got, want)
	}
	if api.reqs[2].fields["folder"] != "products/sub/deep" || api.reqs[2].fileName != "c d.png" {
		t.Errorf("third request %v %q", api.reqs[2].fields["folder"], api.reqs[2].fileName)
	}
	if res.Outcome != "Uploaded 4 files to products in demo." {
		t.Errorf("outcome %q", res.Outcome)
	}

	// --include-hidden adds the hidden ones; no --folder keeps subfolders relative to the root.
	rc, _, _, _ = setup(t, okReply(false))
	res, err = parsed(t, "--include-hidden").Run(rc, []string{root})
	if err != nil {
		t.Fatal(err)
	}
	got = nil
	for _, r := range res.Records {
		got = append(got, r.ID())
	}
	want = []string{".git/x", ".hidden", "a", "b", "sub/.secret/y", "sub/deep/c d", "sub/ünï"}
	if !slices.Equal(got, want) {
		t.Errorf("with hidden: %q, want %q", got, want)
	}
}

func TestExistingIsUnchanged(t *testing.T) {
	dir := t.TempDir()
	a := write(t, dir, "a.png", "A")
	b := write(t, dir, "b.png", "B")
	rc, _, _, _ := setup(t, func(n int, s sent) (int, string) { return okReply(n == 1)(n, s) })
	res, err := parsed(t, "--folder", "f").Run(rc, []string{a, b, a})
	if err != nil {
		t.Fatal(err)
	}
	// One new file and one already there: the count is of the new ones.
	if len(res.Records) != 2 || res.Outcome != "Uploaded 1 file to f in demo; 1 more was already there, unchanged." {
		t.Errorf("records %d, outcome %q", len(res.Records), res.Outcome)
	}
	if v, _ := res.Records[0].Get("existing"); v != true {
		t.Errorf("existing %v", v)
	}

	// Every file already there: nothing new.
	for _, c := range []struct {
		folder string
		files  []string
		want   string
	}{
		{"f", []string{a}, "Nothing new to upload: 1 file is already in f in demo, unchanged."},
		{"", []string{a, b}, "Nothing new to upload: 2 files are already in demo, unchanged."},
	} {
		rc, _, _, _ := setup(t, func(n int, s sent) (int, string) { return okReply(true)(n, s) })
		var flags []string
		if c.folder != "" {
			flags = []string{"--folder", c.folder}
		}
		res, err := parsed(t, flags...).Run(rc, c.files)
		if err != nil || res.Outcome != c.want {
			t.Errorf("%v: %v, outcome %q, want %q", c.files, err, res.Outcome, c.want)
		}
	}
	// Two new files and two already there.
	c := write(t, dir, "c.png", "C")
	d := write(t, dir, "d.png", "D")
	rc, _, _, _ = setup(t, func(n int, s sent) (int, string) { return okReply(n <= 2)(n, s) })
	res, err = parsed(t).Run(rc, []string{a, b, c, d})
	if err != nil || res.Outcome != "Uploaded 2 files to demo; 2 more were already there, unchanged." {
		t.Errorf("%v, outcome %q", err, res.Outcome)
	}
}

func TestPartialFailure(t *testing.T) {
	dir := t.TempDir()
	files := []string{write(t, dir, "1.png", "1"), write(t, dir, "2.png", "2"), write(t, dir, "3.png", "3")}
	rc, api, _, _ := setup(t, func(n int, s sent) (int, string) {
		if n == 2 {
			return 400, `{"error":{"message":"Invalid image file"}}`
		}
		return okReply(false)(n, s)
	})
	res, err := parsed(t).Run(rc, files)
	if err != nil {
		t.Fatal(err)
	}
	if len(api.reqs) != 3 || res.Kind != output.KindBatch || len(res.Items) != 3 {
		t.Fatalf("requests %d, result %+v", len(api.reqs), res)
	}
	for i, it := range res.Items {
		if it.ID != files[i] || it.OK != (i != 1) {
			t.Errorf("item %d: %+v", i, it)
		}
	}
	e := res.Items[1].Error
	if e == nil || e.Code != "API" || e.Message != "The API rejected the request (HTTP 400): Invalid image file." {
		t.Errorf("error %+v", e)
	}
	recs := output.BatchRecords(res.Items)
	wantNames := append([]string{"id", "ok", "error"}, plainFields()...)
	for i, r := range recs {
		if !slices.Equal(r.Names(), wantNames) {
			t.Errorf("record %d names %v", i, r.Names())
		}
	}
	if v, _ := recs[0].Get("public_id"); v != "1" {
		t.Errorf("first public_id %v", v)
	}
	if v, _ := recs[1].Get("public_id"); v != nil {
		t.Errorf("failed public_id %v", v)
	}
	// --fields with a declared name works on the batch shape.
	sel, err := output.SelectFields(output.List(recs...), []string{"public_id", "file"})
	if err != nil || len(sel.Records) != 3 {
		t.Errorf("--fields on batch: %v", err)
	}
	// A 400 fails again the same way: no retry tip (the summary carries the item's own fix).
	if res.Outcome != "Uploaded 2 of 3 files to demo; 1 failed." || len(res.Tips) != 0 {
		t.Errorf("outcome %q tips %q", res.Outcome, res.Tips)
	}
}

func TestStopsOnRateLimitAndAuth(t *testing.T) {
	dir := t.TempDir()
	files := []string{write(t, dir, "1.png", "1"), write(t, dir, "2.png", "2"), write(t, dir, "3.png", "3")}
	for status, code := range map[int]clierr.Code{429: clierr.RateLimited, 401: clierr.AuthInvalid} {
		rc, api, _, stderr := setup(t, func(n int, s sent) (int, string) {
			if n == 2 {
				return status, `{"error":{"message":"no"}}`
			}
			return okReply(false)(n, s)
		})
		// The run stops: every file's outcome so far, the rest not attempted, and Stop set to
		// the error the run fails with (not PARTIAL).
		res, err := parsed(t).Run(rc, files)
		if err != nil || res.Stop == nil || res.Stop.Code != code || len(api.reqs) != 2 || len(res.Items) != 3 {
			t.Fatalf("%d: %v, stop %+v, %d items after %d requests", status, err, res.Stop, len(res.Items), len(api.reqs))
		}
		if it := res.Items; !it[0].OK || it[1].OK || it[1].Error.Code != string(code) ||
			it[2].OK || it[2].ID != files[2] || it[2].Error.Code != string(code) || it[2].Error.Message != "Not attempted." ||
			!it[2].Error.NotAttempted || it[1].Error.NotAttempted {
			t.Errorf("%d: items %+v %+v %+v", status, it[0], it[1].Error, it[2].Error)
		}
		if !strings.Contains(stderr.String(), "upload.done: file="+files[0]) {
			t.Errorf("%d: the uploaded file was not reported: %q", status, stderr)
		}
	}
}

func TestOverwrite(t *testing.T) {
	dir := t.TempDir()
	f := write(t, dir, "a.png", "A")
	// Non-interactive without --yes: USAGE naming --yes, nothing sent.
	rc, api, _, _ := setup(t, okReply(false))
	rc.Options.NoInput = true
	_, err := parsed(t, "--overwrite").Run(rc, []string{f})
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.Usage || !strings.Contains(e.Fix, "--yes") || len(api.reqs) != 0 {
		t.Errorf("no --yes: %v, %d requests", err, len(api.reqs))
	}
	// With --yes: overwrite=1 sent.
	rc, api, _, _ = setup(t, okReply(false))
	rc.Options.Yes = true
	if _, err := parsed(t, "--overwrite").Run(rc, []string{f}); err != nil || api.reqs[0].fields["overwrite"] != "1" {
		t.Errorf("--yes: %v %v", err, api.reqs)
	}
	// Interactive and declined: nothing sent, not an error.
	rc, api, _, stderr := setup(t, okReply(false))
	rc.StdinIsTerminal = true
	rc.Stdin = strings.NewReader("n\n")
	res, err := parsed(t, "--overwrite").Run(rc, []string{f})
	if err != nil || len(api.reqs) != 0 || res.Outcome != "Nothing uploaded." || res.Kind != output.KindList {
		t.Errorf("declined: %v %d %q", err, len(api.reqs), res.Outcome)
	}
	if !strings.Contains(stderr.String(), "the 1 file to upload? [y/N]") {
		t.Errorf("prompt %q", stderr)
	}
}

func TestDryRun(t *testing.T) {
	dir := t.TempDir()
	a := write(t, dir, "a.png", "A")
	b := write(t, dir, "notes.txt", "B")
	rc, api, _, _ := setup(t, okReply(false))
	rc.Options.DryRun = true
	rc.Options.NoInput = true
	res, err := parsed(t, "--folder", "products", "--overwrite").Run(rc, []string{a, b, "https://example.com/x/logo.jpg?v=1", "data:image/png;base64,AAAA"})
	if err != nil {
		t.Fatal(err)
	}
	if len(api.reqs) != 0 {
		t.Fatalf("%d requests in a dry run", len(api.reqs))
	}
	if !res.DryRun || res.Outcome != "Would upload 4 files to products." || len(res.NextActions) != 0 {
		t.Errorf("dry run %v %q", res.DryRun, res.Outcome)
	}
	wantIDs := []string{"products/a", "products/notes.txt", "products/logo", ""}
	for i, r := range res.Records {
		if !slices.Equal(r.Names(), plainFields()) || r.ID() != wantIDs[i] {
			t.Errorf("record %d: %v %q", i, r.Names(), r.ID())
		}
		if v, _ := r.Get("bytes"); v != nil {
			t.Errorf("record %d bytes %v, want empty", i, v)
		}
	}
	// The planned ID follows the service's naming: unsafe characters become _,
	// and the extension goes for an image or video and stays for raw.
	odd := write(t, dir, "x y&z+w#v%u(1)ü,a=b;c'd.png", "O")
	for _, c := range []struct {
		rt, file, want string
	}{
		{"auto", odd, "x_y_z_w_v_u_1_ü_a_b_c_d"},
		{"raw", odd, "x_y_z_w_v_u_1_ü_a_b_c_d.png"},
		{"image", b, "notes"},
		{"raw", b, "notes.txt"},
	} {
		rc, _, _, _ = setup(t, okReply(false))
		rc.Options.DryRun = true
		res, err = parsed(t, "--resource-type", c.rt).Run(rc, []string{c.file})
		if err != nil || res.Records[0].ID() != c.want || res.Outcome != "Would upload 1 file to demo." {
			t.Errorf("%s %s dry run: %v %q %q", c.rt, c.file, err, res.Records[0].ID(), res.Outcome)
		}
	}
	// --public-id is the plan as given, under the folder.
	rc, _, _, _ = setup(t, okReply(false))
	rc.Options.DryRun = true
	res, err = parsed(t, "--folder", "f", "--public-id", "hero shot").Run(rc, []string{a})
	if err != nil || res.Records[0].ID() != "f/hero shot" {
		t.Errorf("public-id dry run: %v %q", err, res.Records[0].ID())
	}
}

func TestInParts(t *testing.T) {
	dir := t.TempDir()
	size := int(engine.MinPartSize) + 1000
	f := write(t, dir, "big.bin", strings.Repeat("x", size))
	rc, api, _, _ := setup(t, func(n int, s sent) (int, string) {
		if n == 2 { // request 1 is the metadata read, answered 404
			return 200, fmt.Sprintf(`{"done":false,"bytes":%d,"public_id":"big"}`, engine.MinPartSize)
		}
		return 200, fmt.Sprintf(`{"done":true,"public_id":"big","resource_type":"raw","type":"upload","bytes":%d,"existing":false}`, size)
	})
	o := parsed(t, "--part-size", fmt.Sprint(engine.MinPartSize))
	o.threshold = 1 << 20
	res, err := o.Run(rc, []string{f})
	if err != nil {
		t.Fatal(err)
	}
	// One metadata read (the public ID big.bin is known; nothing is stored there), then 2 parts.
	if len(api.reqs) != 3 || api.reqs[0].method != http.MethodGet || api.reqs[0].path != "/v1_1/demo/resources/raw/upload/big.bin" {
		t.Fatalf("%d requests, want a read and 2 parts", len(api.reqs))
	}
	parts := api.reqs[1:]
	id1, id2 := parts[0].header.Get("X-Unique-Upload-Id"), parts[1].header.Get("X-Unique-Upload-Id")
	if id1 == "" || id1 != id2 || parts[1].header.Get("Content-Range") != fmt.Sprintf("bytes %d-%d/%d", engine.MinPartSize, size-1, size) {
		t.Errorf("part headers %v / %v", parts[0].header, parts[1].header)
	}
	if res.Records[0].ID() != "big" || res.NextActions[0].Command != "cld url big --resource-type raw" {
		t.Errorf("record %q next %+v", res.Records[0].ID(), res.NextActions)
	}
}

func TestCancellation(t *testing.T) {
	dir := t.TempDir()
	files := []string{write(t, dir, "1.png", "1"), write(t, dir, "2.png", "2"), write(t, dir, "3.png", "3")}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rc, api, _, stderr := setup(t, func(n int, s sent) (int, string) {
		if n == 2 {
			cancel() // Ctrl-C while the second file is in flight
		}
		return okReply(false)(n, s)
	})
	rc.Ctx = ctx
	_, err := parsed(t).Run(rc, files)
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.Cancelled || e.Message != "Interrupted after 2 of 3." {
		t.Fatalf("error %v, want CANCELLED after 2 of 3", err)
	}
	if len(api.reqs) != 2 {
		t.Errorf("%d requests, want 2", len(api.reqs))
	}
	if got := stderr.String(); !strings.Contains(got, "upload.done: file="+files[0]) || strings.Contains(got, "upload.done: file="+files[2]) ||
		!strings.HasSuffix(got, "upload.cancelled: done=2 total=3\n") {
		t.Errorf("progress %q", got)
	}
}

func TestRemoteSource(t *testing.T) {
	rc, api, _, _ := setup(t, okReply(false))
	res, err := parsed(t, "-t", "web").Run(rc, []string{"https://example.com/img/logo.png"})
	if err != nil {
		t.Fatal(err)
	}
	s := api.reqs[0]
	if s.fields["file"] != "https://example.com/img/logo.png" || s.fileName != "" || s.fields["tags"] != "web" {
		t.Errorf("remote request %v", s.fields)
	}
	if !signatureOK(s) || res.Records[0].ID() != "logo" {
		t.Errorf("signature or ID %q", res.Records[0].ID())
	}
	if v, _ := res.Records[0].Get("file"); v != "https://example.com/img/logo.png" {
		t.Errorf("file %v", v)
	}
}

func TestSpacedAndNonASCIINames(t *testing.T) {
	dir := t.TempDir()
	f := write(t, dir, "my phötö (1).png", "P")
	rc, api, _, _ := setup(t, okReply(false))
	rc.GOOS = "linux" // the next action is written for a POSIX shell; on Windows the space leaves it out
	res, err := parsed(t).Run(rc, []string{f})
	if err != nil {
		t.Fatal(err)
	}
	if api.reqs[0].fileName != "my phötö (1).png" || res.Records[0].ID() != "my phötö (1)" {
		t.Errorf("name %q, ID %q", api.reqs[0].fileName, res.Records[0].ID())
	}
	if res.NextActions[0].Command != "cld url 'my phötö (1)'" {
		t.Errorf("next %q", res.NextActions[0].Command)
	}
	// On Windows the public ID with a space cannot be written for every shell there: no next
	// action, the upload otherwise the same.
	rc, _, _, _ = setup(t, okReply(false))
	rc.GOOS = "windows"
	if res, err := parsed(t).Run(rc, []string{f}); err != nil || len(res.NextActions) != 0 || res.Records[0].ID() != "my phötö (1)" {
		t.Errorf("windows: %v, next actions %+v", err, res.NextActions)
	}
}

func TestUnclaimedWarning(t *testing.T) {
	dir := t.TempDir()
	f := write(t, dir, "a.png", "A")
	rc, stdout, stderr := runctx.NewTest("", map[string]string{"CLOUDINARY_URL": testURL + "?claim_url=https://example.test/claim"})
	rc.HTTP = &fakeAPI{reply: okReply(false)}
	res, err := parsed(t).Run(rc, []string{f})
	want := "This cloud was created unclaimed, and cld cannot tell whether it has been claimed since. If it has not, media is delivered only to the addresses it was created for (elsewhere a delivery URL answers 401 with x-cld-error: ACL deny) and the cloud is removed; cld init shows the claim link. If it has, add the query option claimed=true to its address (?claimed=true, or &claimed=true after other options) to record that and stop this warning."
	if err != nil || !slices.Equal(res.Warnings, []string{want}) {
		t.Errorf("%v %q", err, res.Warnings)
	}
	_, _ = stdout, stderr
}

func TestUsageAndIOErrors(t *testing.T) {
	dir := t.TempDir()
	a := write(t, dir, "a.png", "A")
	b := write(t, dir, "b.png", "B")
	empty := filepath.Join(dir, "emptydir")
	_ = os.Mkdir(empty, 0o700)
	write(t, dir, "onlyhidden/.x.png", "X")
	cases := []struct {
		flags []string
		args  []string
		code  clierr.Code
	}{
		{nil, nil, clierr.Usage},
		{nil, []string{filepath.Join(dir, "missing.png")}, clierr.IO},
		{nil, []string{empty}, clierr.Usage},
		{nil, []string{filepath.Join(dir, "onlyhidden")}, clierr.Usage},
		{[]string{"--public-id", "x"}, []string{a, b}, clierr.Usage},
		{[]string{"--resource-type", "pdf"}, []string{a}, clierr.Usage},
		{[]string{"--type", "public"}, []string{a}, clierr.Usage},
		{[]string{"--part-size", "1000"}, []string{a}, clierr.Usage},
		{[]string{"--folder", "/"}, []string{a}, clierr.Usage},
		{[]string{"--param", "novalue"}, []string{a}, clierr.Usage},
		{[]string{"--param", "=x"}, []string{a}, clierr.Usage},
		{[]string{"--param", "folder=x"}, []string{a}, clierr.Usage},
		{[]string{"--param", "overwrite=true"}, []string{a}, clierr.Usage},
		{[]string{"--param", "signature=x"}, []string{a}, clierr.Usage},
	}
	for _, c := range cases {
		rc, api, _, _ := setup(t, okReply(false))
		rc.Options.NoInput = true
		_, err := parsed(t, c.flags...).Run(rc, c.args)
		var e *clierr.Error
		if !errors.As(err, &e) || e.Code != c.code || e.Fix == "" || len(api.reqs) != 0 {
			t.Errorf("%v %v: %v, want %s; %d requests", c.flags, c.args, err, c.code, len(api.reqs))
		}
	}
	// The old `cld upload <file> key=value` form: USAGE with its own message and fix, before
	// any request. A path or remote source that holds "=" is still uploaded.
	rc, api, _, _ := setup(t, okReply(false))
	_, err := parsed(t).Run(rc, []string{a, "tags=x"})
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.Usage || e.Message != OldParamsMessage ||
		e.Fix != "Pass --param key=value, or use: cld uploader upload <file> key=value" || len(api.reqs) != 0 {
		t.Errorf("old k=v: %v, %d requests", err, len(api.reqs))
	}
	eq := write(t, dir, "a=b.png", "E")
	rc, api, _, _ = setup(t, okReply(false))
	if _, err := parsed(t).Run(rc, []string{a, eq, "https://example.com/x.png?w=1"}); err != nil || len(api.reqs) != 3 {
		t.Errorf("paths with =: %v, %d requests", err, len(api.reqs))
	}
	// No credentials: AUTH_MISSING before any request.
	rc, _, _ = runctx.NewTest("", nil)
	if _, err := parsed(t).Run(rc, []string{a}); errCode(err) != clierr.AuthMissing {
		t.Errorf("no credentials: %v", err)
	}
}

func TestEmptyFileIsItemFailure(t *testing.T) {
	dir := t.TempDir()
	a := write(t, dir, "a.png", "A")
	z := write(t, dir, "z.png", "")
	rc, api, _, _ := setup(t, okReply(false))
	res, err := parsed(t).Run(rc, []string{a, z})
	if err != nil || res.Kind != output.KindBatch || len(api.reqs) != 1 {
		t.Fatalf("%v %+v", err, res)
	}
	if res.Items[1].OK || res.Items[1].Error.Code != "USAGE" {
		t.Errorf("empty file item %+v", res.Items[1])
	}
}

func TestTimeoutDefault(t *testing.T) {
	dir := t.TempDir()
	a := write(t, dir, "a.png", "A")
	rc, _, _, _ := setup(t, okReply(false))
	if _, err := parsed(t).Run(rc, []string{a}); err != nil {
		t.Fatal(err)
	}
	cl, _ := rc.Client()
	if cl.DefaultTimeout != 0 {
		t.Errorf("upload timeout %v, want none", cl.DefaultTimeout)
	}
	rc, _, _, _ = setup(t, okReply(false))
	rc.Options.Timeout, rc.Options.TimeoutSet = 5e9, true
	if _, err := parsed(t).Run(rc, []string{a}); err != nil {
		t.Fatal(err)
	}
	if cl, _ := rc.Client(); cl.DefaultTimeout != 5e9 {
		t.Errorf("--timeout not kept: %v", cl.DefaultTimeout)
	}
}

func TestStateDir(t *testing.T) {
	o := &Options{}
	// Each platform's cache variable (runctx.UserCacheDir), so there is a cache directory on any.
	rc, _, _ := runctx.NewTest("", map[string]string{"XDG_CACHE_HOME": "/cache", "HOME": "/home/u", "LocalAppData": `C:\cache`})
	got := o.stateDir(rc)
	if got == "" || !strings.HasSuffix(got, filepath.Join("cld", "uploads")) {
		t.Errorf("stateDir %q", got)
	}
	rc, _, _ = runctx.NewTest("", nil)
	if got := o.stateDir(rc); got != "" {
		t.Errorf("no environment: %q, want none", got)
	}
	o.StateDir = "/x"
	if o.stateDir(rc) != "/x" {
		t.Error("StateDir not used")
	}
	// Each platform's cache directory, from the run's environment: never Linux's rule on
	// macOS or Windows.
	o.StateDir = ""
	env := map[string]string{"XDG_CACHE_HOME": "/xdg", "HOME": "/home/u", "LocalAppData": `C:\Users\u\AppData\Local`}
	for goos, want := range map[string]string{
		"linux":   filepath.Join("/xdg", "cld", "uploads"),
		"darwin":  filepath.Join("/home/u", "Library", "Caches", "cld", "uploads"),
		"windows": filepath.Join(`C:\Users\u\AppData\Local`, "cld", "uploads"),
	} {
		rc, _, _ := runctx.NewTest("", env)
		rc.GOOS = goos
		if got := o.stateDir(rc); got != want {
			t.Errorf("%s: stateDir %q, want %q", goos, got, want)
		}
		if got := DefaultStateDir(rc); got != want {
			t.Errorf("%s: DefaultStateDir %q, want %q", goos, got, want)
		}
	}
}

// TestFinalAnswerMustNameTheAsset: a 2xx whose body is not a JSON object (a proxy's page) or
// has no public_id is not an upload: that file fails with API, for a single request and for the
// last part of a file sent in parts.
func TestFinalAnswerMustNameTheAsset(t *testing.T) {
	dir := t.TempDir()
	files := []string{write(t, dir, "1.png", "1"), write(t, dir, "2.png", "2"), write(t, dir, "3.png", "3")}
	rc, _, _, _ := setup(t, func(n int, s sent) (int, string) {
		switch n {
		case 1:
			return 200, "<html>Proxy</html>"
		case 2:
			return 200, `{"resource_type":"image"}`
		}
		return okReply(false)(n, s)
	})
	res, err := parsed(t).Run(rc, files)
	if err != nil || res.Kind != output.KindBatch || len(res.Items) != 3 || res.Stop != nil {
		t.Fatalf("%v, %+v", err, res)
	}
	for i, it := range res.Items {
		if it.OK != (i == 2) || (i < 2 && it.Error.Code != "API") {
			t.Errorf("item %d: %+v %+v", i, it, it.Error)
		}
	}
	if res.Items[1].Error.Message != "The service's answer to the upload has no public_id." {
		t.Errorf("message %q", res.Items[1].Error.Message)
	}

	size := int(engine.MinPartSize) + 1000
	big := write(t, dir, "big.bin", strings.Repeat("x", size))
	rc, _, _, _ = setup(t, func(n int, s sent) (int, string) {
		if n == 1 {
			return 200, fmt.Sprintf(`{"done":false,"bytes":%d,"public_id":"big"}`, engine.MinPartSize)
		}
		return 200, "<html>Proxy</html>"
	})
	o := parsed(t, "--part-size", fmt.Sprint(engine.MinPartSize))
	o.threshold = 1 << 20
	res, err = o.Run(rc, []string{big})
	if err != nil || len(res.Items) != 1 || res.Items[0].OK || res.Items[0].Error.Code != "API" {
		t.Errorf("parts: %v, %+v", err, res.Items)
	}
}

// The planned ID uses the shared list of extensions resource type auto stores as image or video
// (assets.MediaType): a camera raw file or a WMV loses its extension, an HLS playlist (raw only)
// keeps it.
func TestDryRunPlannedIDFromSharedList(t *testing.T) {
	dir := t.TempDir()
	var paths []string
	for _, n := range []string{"IMG_1.CR2", "clip.wmv", "list.m3u8"} {
		paths = append(paths, write(t, dir, n, "X"))
	}
	rc, _, _, _ := setup(t, okReply(false))
	rc.Options.DryRun = true
	rc.Options.NoInput = true
	res, err := parsed(t, "--folder", "p").Run(rc, paths)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"p/IMG_1", "p/clip", "p/list.m3u8"}
	for i, r := range res.Records {
		if r.ID() != want[i] {
			t.Errorf("record %d: %q, want %q", i, r.ID(), want[i])
		}
	}
}

// Two files that the upload would name with one public ID (a.png and a.pdf are both images by
// the published tables) are CONFLICT before any request, dry run included, as upload_dir and
// sync --push refuse them.
func TestNameCollisions(t *testing.T) {
	dir := t.TempDir()
	png := write(t, dir, "src/Angular SDK blog/Angular2_Blog_Image_v1.png", "A")
	pdf := write(t, dir, "src/Angular SDK blog/Angular2_Blog_Image_v1.pdf", "B")
	txt := write(t, dir, "src/notes.txt", "C")
	src := filepath.Join(dir, "src")
	for _, c := range []struct {
		name  string
		flags []string
		args  []string
		dry   bool
	}{
		{"a folder", []string{"--folder", "gdrive-migration"}, []string{src}, false},
		{"a folder, dry run", []string{"--folder", "gdrive-migration"}, []string{src}, true},
		{"two file arguments", nil, []string{png, pdf}, false},
		{"--resource-type image: notes.txt joins nothing", []string{"--resource-type", "image"}, []string{png, pdf, txt}, true},
		{"a remote source and a file", nil, []string{"https://example.com/x/Angular2_Blog_Image_v1.jpg", png}, false},
		{"--param use_filename=true restates the default", []string{"--param", "use_filename=true"}, []string{png, pdf}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			rc, api, _, _ := setup(t, okReply(false))
			rc.Options.DryRun = c.dry
			_, err := parsed(t, c.flags...).Run(rc, c.args)
			var e *clierr.Error
			if !errors.As(err, &e) || e.Code != clierr.Conflict {
				t.Fatalf("err %v, want CONFLICT", err)
			}
			if !strings.Contains(e.Message, "Angular2_Blog_Image_v1 (image)") || !strings.HasPrefix(e.Message, UploadCollisionLead) ||
				!strings.Contains(e.Message, "Nothing was uploaded.") || e.Fix != UploadCollisionFix ||
				strings.Contains(e.Message, "local file") || strings.Contains(e.Message, "replaces") {
				t.Errorf("message %q fix %q", e.Message, e.Fix)
			}
			if len(api.reqs) != 0 {
				t.Errorf("%d requests, want none", len(api.reqs))
			}
		})
	}
	// The files are named as given, "/"-separated; the message says what is true at upload's
	// overwrite=false (only one would be stored), and the fix covers remote sources.
	rc, _, _, _ := setup(t, okReply(false))
	_, err := parsed(t).Run(rc, []string{png, pdf})
	want := "These files would get the same public ID, so only one of each would be stored: " +
		"Angular2_Blog_Image_v1 (image): the files " + fmt.Sprintf("%q, %q", filepath.ToSlash(pdf), filepath.ToSlash(png)) +
		". Nothing was uploaded."
	var ce *clierr.Error
	if !errors.As(err, &ce) || ce.Message != want ||
		ce.Fix != "Rename or move the local files so each gets its own public ID, or upload such files one at a time with --public-id, then run the command again." {
		t.Errorf("got %v, want %q", err, want)
	}
	// Where the public ID cannot be known locally, or differs, nothing changes.
	for _, c := range []struct {
		name  string
		flags []string
		args  []string
	}{
		{"a preset", []string{"--preset", "p"}, []string{png, pdf}},
		{"--param unique_filename=true", []string{"--param", "unique_filename=true"}, []string{png, pdf}},
		{"--param public_id_prefix", []string{"--param", "public_id_prefix=x"}, []string{png, pdf}},
		{"raw keeps the extension", []string{"--resource-type", "raw"}, []string{png, pdf}},
		{"one file with --public-id", []string{"--public-id", "x"}, []string{png}},
		{"data: sources have no name", nil, []string{"data:image/png;base64,AAAA", "data:image/png;base64,BBBB"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			rc, api, _, _ := setup(t, okReply(false))
			_, err := parsed(t, c.flags...).Run(rc, c.args)
			if err != nil {
				t.Fatalf("err %v", err)
			}
			if len(api.reqs) != len(c.args) {
				t.Errorf("%d requests, want %d", len(api.reqs), len(c.args))
			}
		})
	}
	// --public-id with more than one file is USAGE before anything is sent.
	rc, api, _, _ := setup(t, okReply(false))
	_, err = parsed(t, "--public-id", "x").Run(rc, []string{png, txt})
	if errCode(err) != clierr.Usage || len(api.reqs) != 0 {
		t.Errorf("--public-id with two files: %v, %d requests", err, len(api.reqs))
	}
}

// A large file whose public ID is known in advance is looked up first, once: when the stored
// asset's etag is the file's MD5, nothing is uploaded and it is reported unchanged. A small file,
// --overwrite, a preset or a changed file are not skipped.
func TestLargeUnchangedFileIsNotSentAgain(t *testing.T) {
	dir := t.TempDir()
	content := strings.Repeat("v", int(engine.MinPartSize)+1000)
	big := write(t, dir, "big.mp4", content)
	sum := md5.Sum([]byte(content)) //nolint:gosec // the service's etag
	etag := hex.EncodeToString(sum[:])
	stored := func(id, tag string) func(string) (int, string) {
		return func(p string) (int, string) {
			return 200, fmt.Sprintf(`{"public_id":%q,"resource_type":"video","type":"upload","format":"mp4","bytes":%d,"etag":%q,"x_new":1}`,
				id, len(content), tag)
		}
	}
	parts := func(n int, s sent) (int, string) {
		if s.header.Get("Content-Range") != "" && !strings.HasSuffix(s.header.Get("Content-Range"), fmt.Sprintf("-%d/%d", len(content)-1, len(content))) {
			return 200, `{"done":false}`
		}
		return 200, `{"public_id":"recovery/big","resource_type":"video","type":"upload","existing":false}`
	}
	run := func(get func(string) (int, string), flags ...string) (output.Result, *fakeAPI, error) {
		rc, api, _, _ := setup(t, parts)
		rc.Options.Yes = true
		api.get = get
		o := parsed(t, append([]string{"--part-size", fmt.Sprint(engine.MinPartSize)}, flags...)...)
		o.threshold = 1 << 20
		res, err := o.Run(rc, []string{big})
		return res, api, err
	}
	methods := func(api *fakeAPI) string {
		var m []string
		for _, s := range api.reqs {
			m = append(m, s.method)
		}
		return strings.Join(m, " ")
	}

	// --public-id: one read, nothing sent, unchanged.
	res, api, err := run(stored("recovery/big", etag), "--public-id", "recovery/big")
	if err != nil {
		t.Fatal(err)
	}
	if methods(api) != "GET" || api.reqs[0].path != "/v1_1/demo/resources/video/upload/recovery/big" {
		t.Errorf("requests %q %v, want one read", methods(api), api.reqs)
	}
	if v, _ := res.Records[0].Get(FieldExisting); v != true || res.Records[0].ID() != "recovery/big" ||
		res.Outcome != "Nothing new to upload: 1 file is already in demo, unchanged." {
		t.Errorf("record %v outcome %q", res.Records[0], res.Outcome)
	}
	// The file's name, under --folder, with the defaults: one read too.
	_, api, err = run(stored("f/big", etag), "--folder", "f")
	if err != nil || methods(api) != "GET" || api.reqs[0].path != "/v1_1/demo/resources/video/upload/f/big" {
		t.Errorf("%v: requests %q", err, methods(api))
	}
	// A different etag with overwrite off: the service would keep the stored asset and answer
	// "existing" after every part, so nothing is sent. The item stays ok (as the service's
	// "existing" answer is), but it is not called unchanged, the warning says only what the etag
	// shows, and no next action builds its URL.
	res, api, err = run(stored("recovery/big", "0123"), "--public-id", "recovery/big")
	if err != nil || methods(api) != "GET" {
		t.Errorf("changed file: %v requests %q", err, methods(api))
	}
	if v, _ := res.Records[0].Get(FieldExisting); v != true || !slices.Equal(res.Warnings, []string{
		big + " was not uploaded: the asset stored as recovery/big has an etag that is not this file's MD5, so its content " +
			"may differ; with overwrite off it was kept. Pass --overwrite to replace it."}) {
		t.Errorf("changed file: existing %v warnings %q", v, res.Warnings)
	}
	if res.Outcome != "Nothing uploaded to demo: 1 file was not uploaded because its public ID already holds an asset that may differ." ||
		len(res.NextActions) != 0 || strings.Contains(res.Outcome, "unchanged") {
		t.Errorf("changed file: outcome %q next %+v", res.Outcome, res.NextActions)
	}
	// An empty etag says nothing: the parts are sent.
	_, api, err = run(stored("recovery/big", ""), "--public-id", "recovery/big")
	if err != nil || methods(api) != "GET POST POST" {
		t.Errorf("no etag: %v requests %q", err, methods(api))
	}
	// Nothing stored (404): the read, then the parts.
	_, api, err = run(nil, "--public-id", "recovery/big")
	if err != nil || methods(api) != "GET POST POST" {
		t.Errorf("not stored: %v requests %q", err, methods(api))
	}
	// --overwrite (replace regardless), a preset (the ID is the preset's) and a unique name: no
	// read.
	for _, flags := range [][]string{{"--public-id", "recovery/big", "--overwrite"}, {"--preset", "p"}, {"--param", "unique_filename=true"}} {
		_, api, err = run(stored("recovery/big", etag), flags...)
		if err != nil || methods(api) != "POST POST" {
			t.Errorf("%v: %v requests %q", flags, err, methods(api))
		}
	}
	// A small file goes in one request, with no read first.
	small := write(t, dir, "small.mp4", "s")
	rc, api, _, _ := setup(t, okReply(true))
	api.get = stored("small", "x")
	if _, err := parsed(t).Run(rc, []string{small}); err != nil || methods(api) != "POST" {
		t.Errorf("small: %v requests %q", err, methods(api))
	}
}

// The read before a large upload is advisory: sent once, bounded, never waiting out a rate
// limit, and any failure (a read that never answers, a 420) uploads the file with no warning.
func TestLargeUploadReadIsAdvisory(t *testing.T) {
	dir := t.TempDir()
	content := strings.Repeat("v", int(engine.MinPartSize)+1000)
	big := write(t, dir, "big.mp4", content)
	parts := func(n int, s sent) (int, string) {
		if !strings.HasSuffix(s.header.Get("Content-Range"), fmt.Sprintf("-%d/%d", len(content)-1, len(content))) {
			return 200, `{"done":false}`
		}
		return 200, `{"public_id":"big","resource_type":"video","type":"upload","existing":false}`
	}
	for _, c := range []struct {
		name  string
		setup func(*fakeAPI)
	}{
		{"a read that never answers", func(a *fakeAPI) { a.stallGet = true }},
		{"a 420 with Retry-After", func(a *fakeAPI) {
			a.get = func(string) (int, string) { return 420, `{"error":{"message":"Rate Limit Exceeded"}}` }
			a.getHeader = http.Header{"Retry-After": {"1"}}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			rc, api, _, _ := setup(t, parts)
			c.setup(api)
			o := parsed(t, "--part-size", fmt.Sprint(engine.MinPartSize))
			o.threshold = 1 << 20
			o.advisoryTimeout = 50 * time.Millisecond
			res, err := o.Run(rc, []string{big})
			if err != nil {
				t.Fatal(err)
			}
			var m []string
			for _, s := range api.reqs {
				m = append(m, s.method)
			}
			if strings.Join(m, " ") != "GET POST POST" {
				t.Errorf("requests %v, want one read then the parts", m)
			}
			if len(res.Warnings) != 0 || len(rc.Warnings()) != 0 {
				t.Errorf("warnings %q %q", res.Warnings, rc.Warnings())
			}
		})
	}
}

// One file named two ways (relative and absolute, or through a link) is not a collision: as
// before the collision check, each is sent and the service answers the second "existing".
func TestSameFileTwiceIsNotACollision(t *testing.T) {
	dir := t.TempDir()
	a := write(t, dir, "a.jpg", "A")
	link := filepath.Join(dir, "link.jpg")
	if err := os.Symlink(a, link); err != nil {
		t.Fatal(err)
	}
	// The relative name is from the file's own folder: the package's folder can be on another
	// volume than the temporary directory (D: and C: on a Windows runner), with no relative
	// path between them.
	t.Chdir(dir)
	rel := "a.jpg"
	for _, args := range [][]string{{rel, a}, {a, link}} {
		rc, api, _, _ := setup(t, okReply(false))
		res, err := parsed(t).Run(rc, args)
		if err != nil || len(api.reqs) != len(args) || len(res.Records) != len(args) {
			t.Errorf("%v: %v, %d requests", args, err, len(api.reqs))
		}
	}
	// A link named a.jpg to the same file in another folder, uploaded into one folder: the same
	// file, so not a collision either.
	other := filepath.Join(t.TempDir(), "a.jpg")
	if err := os.Symlink(a, other); err != nil {
		t.Fatal(err)
	}
	rc, api, _, _ := setup(t, okReply(false))
	if _, err := parsed(t).Run(rc, []string{a, other}); err != nil || len(api.reqs) != 2 {
		t.Errorf("link: %v, %d requests", err, len(api.reqs))
	}
}

// --param filename_override gives every file one name: with more than one file that would be
// one public ID for all, so it is USAGE before anything is sent, as --public-id is. With
// unique_filename on, or a preset, the IDs are not known to collide and nothing changes.
func TestFilenameOverrideWithSeveralFiles(t *testing.T) {
	dir := t.TempDir()
	a, b := write(t, dir, "a.png", "A"), write(t, dir, "b.png", "B")
	rc, api, _, _ := setup(t, okReply(false))
	rc.Options.DryRun = true
	_, err := parsed(t, "--param", "filename_override=x.png").Run(rc, []string{a, b})
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.Usage || len(api.reqs) != 0 ||
		e.Message != "--param filename_override names every file x.png, but there are 2 files to upload." {
		t.Errorf("%v, %d requests", err, len(api.reqs))
	}
	for _, flags := range [][]string{
		{"--param", "filename_override=x.png", "--param", "unique_filename=true"},
		{"--param", "filename_override=x.png", "--preset", "p"},
	} {
		rc, api, _, _ := setup(t, okReply(false))
		if _, err := parsed(t, flags...).Run(rc, []string{a, b}); err != nil || len(api.reqs) != 2 {
			t.Errorf("%v: %v, %d requests", flags, err, len(api.reqs))
		}
	}
	rc, api, _, _ = setup(t, okReply(false))
	if _, err := parsed(t, "--param", "filename_override=x.png").Run(rc, []string{a}); err != nil || len(api.reqs) != 1 {
		t.Errorf("one file: %v", err)
	}
}

// The same file under two names counts once only when both names plan the same public ID; a
// link whose own name plans an ID another file also plans is a collision like any other.
func TestSameFileDedupKeepsRealCollisions(t *testing.T) {
	dir := t.TempDir()
	a := write(t, dir, "hl/a.jpg", "A")
	sub := write(t, dir, "hl/sub/b.jpg", "B")
	sym := filepath.Join(dir, "hl", "b.jpg")
	if err := os.Symlink(a, sym); err != nil {
		t.Fatal(err)
	}
	hard := filepath.Join(dir, "hl", "c.jpg")
	if err := os.Link(a, hard); err != nil {
		t.Fatal(err)
	}
	subc := write(t, dir, "hl/sub/c.jpg", "C")
	otherA := filepath.Join(t.TempDir(), "a.jpg")
	if err := os.Link(a, otherA); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		args []string
		want string // the colliding public ID, "" for none
	}{
		{"symlink b.jpg to a.jpg, and another b.jpg", []string{a, sym, sub}, "b (image)"},
		{"hard link c.jpg to a.jpg, and another c.jpg", []string{a, hard, subc}, "c (image)"},
		{"hard link with the same name elsewhere", []string{a, otherA}, ""},
	} {
		rc, api, _, _ := setup(t, okReply(false))
		rc.Options.DryRun = true
		_, err := parsed(t).Run(rc, c.args)
		var e *clierr.Error
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.want != "" && (!errors.As(err, &e) || e.Code != clierr.Conflict || !strings.Contains(e.Message, ": "+c.want+": ")):
			t.Errorf("%s: %v, want CONFLICT on %s", c.name, err, c.want)
		}
		if len(api.reqs) != 0 {
			t.Errorf("%s: %d requests", c.name, len(api.reqs))
		}
	}
}

// A changed large file beside files that are uploaded or unchanged: each counted for what it is,
// and the next action is an uploaded file's URL, never the kept one's.
func TestChangedLargeFileBesideOthers(t *testing.T) {
	dir := t.TempDir()
	content := strings.Repeat("v", int(engine.MinPartSize)+1000)
	big := write(t, dir, "big.mp4", content)
	small := write(t, dir, "s.png", "S")
	same := write(t, dir, "t.png", "T")
	rc, api, _, _ := setup(t, func(n int, s sent) (int, string) {
		return okReply(s.fileName == "t.png")(n, s)
	})
	api.get = func(string) (int, string) {
		return 200, `{"public_id":"big","resource_type":"video","type":"upload","etag":"0123"}`
	}
	o := parsed(t, "--part-size", fmt.Sprint(engine.MinPartSize))
	o.threshold = 1 << 20
	res, err := o.Run(rc, []string{big, small, same})
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != "Uploaded 1 file to demo; 1 more was already there, unchanged; 1 file was not uploaded because its public ID already holds an asset that may differ." {
		t.Errorf("outcome %q", res.Outcome)
	}
	if len(res.NextActions) != 1 || res.NextActions[0].Command != "cld url s" {
		t.Errorf("next %+v", res.NextActions)
	}
	if len(res.Records) != 3 {
		t.Errorf("%d records", len(res.Records))
	}
}

func TestKeptOutcome(t *testing.T) {
	for _, c := range []struct {
		up, same, kept int
		want           string
	}{
		{0, 0, 2, "Nothing uploaded to demo: 2 files were not uploaded because their public IDs already hold assets that may differ."},
		{0, 1, 1, "Nothing uploaded to demo: 1 file was already there, unchanged; 1 file was not uploaded because its public ID already holds an asset that may differ."},
		{2, 0, 1, "Uploaded 2 files to demo; 1 file was not uploaded because its public ID already holds an asset that may differ."},
	} {
		if got := keptOutcome(c.up, c.same, c.kept, " to demo"); got != c.want {
			t.Errorf("%+v: %q", c, got)
		}
	}
}

// A server failure (5xx) may pass on a retry: the retry tip is given, and the item keeps its
// status and fix for the summary.
func TestServerFailureGetsRetryTip(t *testing.T) {
	dir := t.TempDir()
	files := []string{write(t, dir, "1.png", "1"), write(t, dir, "2.png", "2")}
	rc, _, _, _ := setup(t, func(n int, s sent) (int, string) {
		if n == 2 {
			return 503, `{"error":{"message":"Service unavailable"}}`
		}
		return okReply(false)(n, s)
	})
	res, err := parsed(t).Run(rc, files)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tips) != 1 || !strings.Contains(res.Tips[0], "retry") {
		t.Errorf("tips %q", res.Tips)
	}
	if e := res.Items[1].Error; e == nil || e.HTTPStatus != 503 || !e.Retryable() || e.Fix == "" {
		t.Errorf("item error %+v", e)
	}
}
