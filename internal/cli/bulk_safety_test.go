package cli

import (
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Regression tests of the bulk commands at the level of the whole command line: safety flags
// taken as values, and the signed download address masked.

// TestOldPairFlagRefusesSafetyFlags: -o and -O take two values as they come, so a safety flag
// in either place was swallowed (`-o tags --dry-run` ran for real with tags=--dry-run). Now the
// line is USAGE and nothing is sent.
func TestOldPairFlagRefusesSafetyFlags(t *testing.T) {
	t.Parallel()
	dir := exampleDir(t)
	images := filepath.Join(dir, "images")
	for _, c := range []struct {
		args       []string
		flag, what string
	}{
		{[]string{"sync", images, "products", "--push", "--yes", "-o", "tags", "--dry-run"}, "-o", "--dry-run"},
		{[]string{"sync", images, "products", "--push", "--yes", "-o", "--dry-run", "tags"}, "-o", "--dry-run"},
		{[]string{"sync", images, "products", "--push", "-O", "context", "--yes"}, "-O", "--yes"},
		{[]string{"sync", images, "products", "--push", "-K", "--optional_parameter", "--force", "x"}, "--optional_parameter", "--force"},
		{[]string{"upload_dir", images, "-o", "tags", "--dry-run"}, "-o", "--dry-run"},
		{[]string{"upload_dir", images, "-O", "-F", "1"}, "-O", "-F"},
		// The "=" forms are the flag too; taken as a value the run was real.
		{[]string{"sync", images, "products", "--push", "--yes", "-o", "tags", "--dry-run=true"}, "-o", "--dry-run=true"},
		{[]string{"upload_dir", images, "-o", "tags", "--dry-run=true"}, "-o", "--dry-run=true"},
		{[]string{"upload_dir", images, "-O", "overwrite", "--yes=true"}, "-O", "--yes=true"},
		{[]string{"sync", images, "products", "--push", "-K", "-o", "--force=false", "x"}, "-o", "--force=false"},
	} {
		got, api := bulkRun(t, nil, 0, nil, nil, append(c.args, "--json")...)
		s, err := lastSummary(got.stderr, true)
		wantMsg := c.flag + " takes a KEY and a VALUE, and " + c.what + " is a flag of cld."
		wantFix := "Put " + c.what + " before " + c.flag + ", or give " + c.flag + " both its values: " + c.flag + " KEY VALUE."
		if got.code != 2 || err != nil || s.Error.Code != "USAGE" || s.Error.Message != wantMsg || s.Error.Fix != wantFix {
			t.Errorf("%q: exit %d, stderr %q", c.args, got.code, got.stderr)
		}
		if n := len(api.requests()); n != 0 {
			t.Errorf("%q: %d requests, want none", c.args, n)
		}
	}
}

// TestSyncPullMasksTheSignedDownloadURL: the signed download address is declared secret before
// the request, so a server that echoes it in an error (X-Cld-Error and the body) shows it masked
// in table, --json and progress output.
func TestSyncPullMasksTheSignedDownloadURL(t *testing.T) {
	t.Parallel()
	for _, mode := range [][]string{nil, {"--json"}, {"--ndjson"}} {
		var mu sync.Mutex
		var seen []string
		echo := func(req *http.Request) (*http.Response, error) {
			if strings.HasSuffix(req.URL.Path, "/image/download") {
				u := req.URL.String()
				mu.Lock()
				seen = append(seen, u, req.URL.Query().Get("signature"))
				mu.Unlock()
				h := http.Header{"Content-Type": {"text/plain"}, "X-Cld-Error": {"bad request for " + u}}
				return &http.Response{StatusCode: 500, Header: h, Body: io.NopCloser(strings.NewReader("echo " + u)), Request: req}, nil
			}
			return fakeCloudinary(req)
		}
		args := append([]string{"sync", filepath.Join(t.TempDir(), "pulled"), "products", "--pull"}, mode...)
		got, _ := bulkRun(t, nil, 0, nil, echo, args...)
		if got.code != 11 || !strings.Contains(got.stdout+got.stderr, "****") {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", args, got.code, got.stdout, got.stderr)
		}
		mu.Lock()
		if len(seen) == 0 {
			t.Fatalf("%q: no download request", args)
		}
		for _, v := range seen {
			for _, form := range secretForms(v) {
				if strings.Contains(got.stdout, form) || strings.Contains(got.stderr, form) {
					t.Errorf("%q: %q reached a stream: stdout %q, stderr %q", args, form, got.stdout, got.stderr)
				}
			}
		}
		mu.Unlock()
	}
}

// TestListAnswerWithoutListIsAnError: a 2xx answer without its list (resources, folders,
// derived) is API, never "nothing there": not an empty listing, not a success on nothing, and
// nothing is written.
func TestListAnswerWithoutListIsAnError(t *testing.T) {
	t.Parallel()
	dir := exampleDir(t)
	for _, c := range []struct {
		args []string
		list func(*http.Request) bool
	}{
		{[]string{"ls"}, func(r *http.Request) bool {
			return r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/resources")
		}},
		{[]string{"search", "cat"}, func(r *http.Request) bool { return strings.HasSuffix(r.URL.Path, "/resources/search") }},
		{[]string{"search_folders", "name:x"}, func(r *http.Request) bool { return strings.HasSuffix(r.URL.Path, "/folders/search") }},
		{[]string{"clone", testTargetURL, "-F"}, func(r *http.Request) bool { return strings.HasSuffix(r.URL.Path, "/resources/search") }},
		{[]string{"regen_derived", "t_thumb", "-F"}, func(r *http.Request) bool { return strings.Contains(r.URL.Path, "/transformations") }},
		{[]string{"sync", filepath.Join(dir, "images"), "products", "--pull", "-F"}, func(r *http.Request) bool {
			return strings.HasSuffix(r.URL.Path, "/resources/search")
		}},
	} {
		for _, body := range []string{`{}`, `{"total_count":0}`, `{"resources":null,"folders":null,"derived":null}`} {
			respond := func(req *http.Request) (*http.Response, error) {
				if c.list(req) {
					return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
						Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
				}
				return fakeCloudinary(req)
			}
			got, api := bulkRun(t, withExampleHome(t, nil), 0, nil, respond, append(c.args, "--json")...)
			s, err := lastSummary(got.stderr, true)
			if got.code != 6 || err != nil || s.Error.Code != "API" || s.Error.Fix == "" {
				t.Errorf("%q with %s: exit %d, stdout %q, stderr %q", c.args, body, got.code, got.stdout, got.stderr)
			}
			if n := writes(api); n != 0 {
				t.Errorf("%q with %s: %d writes", c.args, body, n)
			}
		}
	}
}

// TestCloneMasksSignedSourceURLs: a private asset's source address carries a signature; a
// target that echoes the address, or only its signature, in an error shows it masked in every
// output mode.
func TestCloneMasksSignedSourceURLs(t *testing.T) {
	t.Parallel()
	private := `{"total_count":1,"resources":[{"public_id":"secret/pic","resource_type":"image","type":"private",` +
		`"format":"jpg","secure_url":"https://res.cloudinary.com/x/image/private/v1/secret/pic.jpg"}]}`
	for _, mode := range [][]string{nil, {"--json"}, {"--ndjson"}} {
		var mu sync.Mutex
		var seen []string
		respond := func(req *http.Request) (*http.Response, error) {
			p := req.URL.Path
			switch {
			case req.Method == http.MethodPost && strings.HasSuffix(p, "/resources/search") && !strings.Contains(p, testTargetCloud):
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
					Body: io.NopCloser(strings.NewReader(private)), Request: req}, nil
			case req.Method == http.MethodPost && strings.Contains(p, testTargetCloud) && strings.HasSuffix(p, "/upload"):
				_ = req.ParseMultipartForm(1 << 20)
				src := req.FormValue("file")
				u, _ := url.Parse(src)
				sig := u.Query().Get("signature")
				mu.Lock()
				seen = append(seen, src, sig)
				mu.Unlock()
				h := http.Header{"Content-Type": {"application/json"}, "X-Cld-Error": {"cannot fetch " + src + " sig " + sig}}
				body := `{"error":{"message":"cannot fetch ` + src + ` (signature ` + sig + `)"}}`
				return &http.Response{StatusCode: 500, Header: h, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
			}
			return fakeCloudinary(req)
		}
		args := append([]string{"clone", testTargetURL, "-F"}, mode...)
		got, _ := bulkRun(t, nil, 0, nil, respond, args...)
		mu.Lock()
		if len(seen) < 2 || seen[1] == "" {
			t.Fatalf("%q: no signed source address seen (exit %d, stderr %q)", args, got.code, got.stderr)
		}
		for _, v := range seen {
			for _, form := range secretForms(v) {
				if strings.Contains(got.stdout, form) || strings.Contains(got.stderr, form) {
					t.Errorf("%q: %q reached a stream: stdout %q, stderr %q", args, form, got.stdout, got.stderr)
				}
			}
		}
		mu.Unlock()
	}
}
