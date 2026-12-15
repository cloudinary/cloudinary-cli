package clone

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/cldurl"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/sign"
)

// Dummy key pairs; none is real. Each cloud has its own host, so the fake tells them apart.
const (
	srcKey    = "111111111111111"
	srcSecret = "SRCfakeSECRETvalue0001"
	dstKey    = "222222222222222"
	dstSecret = "DSTfakeSECRETvalue0002"
	srcHost   = "source.test"
	dstHost   = "target.test"
	srcURL    = "cloudinary://" + srcKey + ":" + srcSecret + "@src?upload_prefix=http://" + srcHost
	dstURL    = "cloudinary://" + dstKey + ":" + dstSecret + "@dst?upload_prefix=http://" + dstHost
	tokenKey  = "00112233445566778899aabbccddeeff"
)

var fixedNow = time.Unix(1700000000, 0)

// sent is one request the fake received.
type sent struct {
	host, method, path, auth string
	fields                   map[string]string // multipart fields
	body                     map[string]any    // JSON body
}

func (s sent) basic(key, secret string) bool {
	return s.auth == "Basic "+base64.StdEncoding.EncodeToString([]byte(key+":"+secret))
}

// fake answers both clouds. pages are the source's search pages, by cursor ("" first);
// upload answers each upload (nil: 200 with the public ID).
type fake struct {
	mu     sync.Mutex
	reqs   []sent
	pages  map[string]string
	ping   func() (int, string)
	upload func(s sent) (int, string)
}

func (f *fake) Do(req *http.Request) (*http.Response, error) {
	s := sent{host: req.URL.Host, method: req.Method, path: req.URL.EscapedPath(), auth: req.Header.Get("Authorization")}
	ct, mp, _ := mime.ParseMediaType(req.Header.Get("Content-Type"))
	switch ct {
	case "multipart/form-data":
		s.fields = map[string]string{}
		r := multipart.NewReader(req.Body, mp["boundary"])
		for {
			p, err := r.NextPart()
			if err != nil {
				break
			}
			b, _ := io.ReadAll(p)
			s.fields[p.FormName()] = string(b)
		}
	case "application/json":
		data, _ := io.ReadAll(req.Body)
		_ = json.Unmarshal(data, &s.body)
	}
	f.mu.Lock()
	f.reqs = append(f.reqs, s)
	f.mu.Unlock()
	status, body := f.answer(s)
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func (f *fake) answer(s sent) (int, string) {
	switch {
	case s.host == dstHost && s.path == "/v1_1/dst/ping":
		if f.ping != nil {
			return f.ping()
		}
		return 200, `{"status":"ok"}`
	case s.host == srcHost && s.path == "/v1_1/src/resources/search":
		cursor, _ := s.body["next_cursor"].(string)
		if p, ok := f.pages[cursor]; ok {
			return 200, p
		}
		return 400, `{"error":{"message":"unknown cursor"}}`
	case s.host == dstHost && strings.HasSuffix(s.path, "/upload"):
		if f.upload != nil {
			return f.upload(s)
		}
		return 200, fmt.Sprintf(`{"public_id":%q}`, s.fields["public_id"])
	}
	return 404, `{"error":{"message":"not found"}}`
}

func (f *fake) list() []sent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reqs)
}

func (f *fake) uploads() []sent {
	var out []sent
	for _, s := range f.list() {
		if strings.HasSuffix(s.path, "/upload") {
			out = append(out, s)
		}
	}
	return out
}

func (f *fake) searches() []sent {
	var out []sent
	for _, s := range f.list() {
		if strings.HasSuffix(s.path, "/resources/search") {
			out = append(out, s)
		}
	}
	return out
}

// page is a search answer holding resources and, when cursor is not "", a next cursor.
func page(total int, cursor string, resources ...map[string]any) string {
	if resources == nil {
		resources = []map[string]any{} // the service answers an empty list, never null
	}
	m := map[string]any{"total_count": total, "resources": resources}
	if cursor != "" {
		m["next_cursor"] = cursor
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func asset(id string, extra ...any) map[string]any {
	m := map[string]any{
		"public_id": id, "resource_type": "image", "type": "upload", "format": "jpg",
		"secure_url": "https://res.cloudinary.com/src/image/upload/v1/" + id + ".jpg",
	}
	for i := 0; i+1 < len(extra); i += 2 {
		m[extra[i].(string)] = extra[i+1]
	}
	return m
}

type env struct {
	rc       *runctx.Context
	api      *fake
	stdout   func() string
	stderr   func() string
	declared *[]string
}

func setup(t *testing.T, sourceURL string, pages map[string]string) env {
	t.Helper()
	rc, stdout, stderr := runctx.NewTest("", map[string]string{"CLOUDINARY_URL": sourceURL})
	api := &fake{pages: pages}
	rc.HTTP = api
	rc.Now = func() time.Time { return fixedNow }
	var declared []string
	var mu sync.Mutex
	rc.SecretSink = func(s string) { mu.Lock(); declared = append(declared, s); mu.Unlock() }
	return env{rc: rc, api: api, stdout: stdout.String, stderr: stderr.String, declared: &declared}
}

func parsed(t *testing.T, flags ...string) *Options {
	t.Helper()
	o := &Options{}
	fs := pflag.NewFlagSet("clone", pflag.ContinueOnError)
	BindFlags(fs, o)
	if err := fs.Parse(flags); err != nil {
		t.Fatal(err)
	}
	return o
}

// rows returns "id ok action resource_type type code" per item.
func rows(res output.Result) []string {
	var out []string
	for _, r := range output.BatchRecords(res.Items) {
		id, _ := r.Get("id")
		ok, _ := r.Get("ok")
		action, _ := r.Get(FieldAction)
		rt, _ := r.Get(FieldResourceType)
		typ, _ := r.Get(FieldType)
		code := ""
		if e, _ := r.Get("error"); e != nil {
			b, _ := json.Marshal(e)
			var m map[string]string
			_ = json.Unmarshal(b, &m)
			code = m["code"]
		}
		out = append(out, fmt.Sprintf("%v %v %v %v %v %s", id, ok, action, rt, typ, code))
	}
	return out
}

func codeOf(err error) clierr.Code {
	var e *clierr.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// signedWith reports whether an upload's signature is the one secret makes over its fields.
func signedWith(fields map[string]string, secret string) bool {
	var params []sign.Param
	for k, v := range fields {
		switch k {
		case "file", "api_key", "signature", "resource_type", "cloud_name":
			continue
		}
		params = append(params, sign.Param{Key: k, Value: v})
	}
	return fields["signature"] == sign.Sign(params, secret, sign.SHA1, sign.DefaultVersion)
}

func TestCopyWithEachCloudsCredentials(t *testing.T) {
	restricted := asset("tok/b", "access_control", []any{map[string]any{"access_type": "token"}}, "format", "png")
	private := map[string]any{"public_id": "doc.pdf", "resource_type": "raw", "type": "private",
		"secure_url": "https://res.cloudinary.com/src/raw/private/v1/doc.pdf"}
	public := asset("a", "tags", []any{"x", "y"}, "context", map[string]any{"alt": "a=b|c", "n": json.Number("3")},
		"display_name", "A", "folder", "fixed/f", "asset_folder", "ignored")
	e := setup(t, srcURL, map[string]string{"": page(3, "", public, restricted, private)})
	res, err := parsed(t, "--copy-field", "tags,context").Run(e.rc, []string{dstURL})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"a true copied image upload ", "tok/b true copied image upload ", "doc.pdf true copied raw private "}
	if !slices.Equal(rows(res), want) {
		t.Errorf("rows %q", rows(res))
	}
	if res.Outcome != "Copied 3 assets from src to dst." || res.Stop != nil || res.DryRun {
		t.Errorf("outcome %q", res.Outcome)
	}
	reqs := e.api.list()
	// The target is checked first, with its own credentials.
	if reqs[0].host != dstHost || reqs[0].method != "GET" || !reqs[0].basic(dstKey, dstSecret) {
		t.Errorf("first request %+v, want the target's ping", reqs[0])
	}
	// The search runs on the source, with the source's credentials and the old fields.
	s := e.api.searches()
	if len(s) != 1 || s[0].host != srcHost || !s[0].basic(srcKey, srcSecret) {
		t.Fatalf("searches %+v", s)
	}
	if s[0].body["expression"] != "type:upload OR type:private OR type:authenticated" || s[0].body["max_results"] != float64(500) {
		t.Errorf("search body %v", s[0].body)
	}
	if f, _ := json.Marshal(s[0].body["fields"]); string(f) != `["tags","context","access_control","secure_url","display_name","format"]` {
		t.Errorf("search fields %s", f)
	}
	ups := e.api.uploads()
	if len(ups) != 3 {
		t.Fatalf("%d uploads", len(ups))
	}
	byID := map[string]sent{}
	for _, u := range ups {
		if u.host != dstHost || u.auth != "" || u.fields["api_key"] != dstKey {
			t.Errorf("upload %+v not made with the target's key", u)
		}
		if !signedWith(u.fields, dstSecret) || signedWith(u.fields, srcSecret) {
			t.Errorf("upload of %s is not signed with the target's secret alone", u.fields["public_id"])
		}
		byID[u.fields["public_id"]] = u
	}
	for _, r := range reqs {
		if r.host == srcHost && (strings.Contains(r.auth, base64.StdEncoding.EncodeToString([]byte(dstKey+":"+dstSecret))) || r.fields["api_key"] == dstKey) {
			t.Errorf("a source request carries the target's credentials: %+v", r)
		}
		if r.host == dstHost && r.basic(srcKey, srcSecret) {
			t.Errorf("a target request carries the source's credentials: %+v", r)
		}
	}
	a := byID["a"]
	if a.path != "/v1_1/dst/image/upload" || a.fields["file"] != public["secure_url"] || a.fields["type"] != "upload" ||
		a.fields["tags"] != "x,y" || a.fields["context"] != `alt=a\=b\|c|n=3` || a.fields["display_name"] != "A" ||
		a.fields["asset_folder"] != "fixed/f" || a.fields["overwrite"] != "0" || a.fields["timestamp"] != "1700000000" {
		t.Errorf("public asset upload %s %v", a.path, a.fields)
	}
	if _, ok := a.fields["async"]; ok {
		t.Error("async sent without --async")
	}
	if _, ok := a.fields["access_control"]; ok {
		t.Error("access_control sent for an asset without it")
	}
	b := byID["tok/b"]
	wantB := cldurl.PrivateDownloadURL(cldurl.Download{APIHost: "http://" + srcHost, CloudName: "src", APIKey: srcKey,
		APISecret: srcSecret, PublicID: "tok/b", Format: "png", ResourceType: "image", Type: "upload",
		ExpiresAt: 1700003600, Timestamp: 1700000000})
	if b.fields["file"] != wantB || b.fields["access_control"] != `[{"access_type":"token"}]` {
		t.Errorf("restricted asset file %q access_control %q", b.fields["file"], b.fields["access_control"])
	}
	d := byID["doc.pdf"]
	if d.path != "/v1_1/dst/raw/upload" || d.fields["type"] != "private" ||
		!strings.HasPrefix(d.fields["file"], "http://"+srcHost+"/v1_1/src/raw/download?timestamp=1700000000&public_id=doc.pdf&type=private&expires_at=1700003600&signature=") {
		t.Errorf("private asset %s %v", d.path, d.fields)
	}
	// Signed source URLs, the target's address and its secret are declared for masking.
	for _, s := range []string{dstURL, dstSecret, wantB, d.fields["file"]} {
		if !slices.Contains(*e.declared, s) {
			t.Errorf("%q was not declared secret", s)
		}
	}
	if slices.Contains(*e.declared, public["secure_url"].(string)) {
		t.Error("a public secure_url was declared secret")
	}
	if e.stdout() != "" {
		t.Error("wrote to stdout")
	}
	if !strings.Contains(e.stderr(), "clone.item: done=3 total=3") {
		t.Errorf("progress %q", e.stderr())
	}
	for _, rec := range output.BatchRecords(res.Items) {
		if !slices.Equal(rec.Names(), Fields()) {
			t.Errorf("record fields %v", rec.Names())
		}
	}
	if !slices.Equal(Fields(), []string{"id", "ok", "error", "action", "resource_type", "type"}) {
		t.Errorf("Fields %v", Fields())
	}
}

// The private download URL clone builds equals the Python SDK's
// private_download_url("folder/a b&c", "jpg", resource_type="image", type="private",
// expires_at=now+3600) with CLOUDINARY_URL=cloudinary://key:secret@demo and now 1700000000.
func TestSourceURLPrivateMatchesTheSDK(t *testing.T) {
	src, err := config.ParseURL("cloudinary://key:secret@demo", "")
	if err != nil {
		t.Fatal(err)
	}
	r := map[string]any{"public_id": "folder/a b&c", "format": "jpg", "resource_type": "image", "type": "private"}
	got, secret, err := SourceURL(src, nil, r, 3600, fixedNow)
	want := "https://api.cloudinary.com/v1_1/demo/image/download?timestamp=1700000000&public_id=folder%2Fa+b%26c&format=jpg&type=private&expires_at=1700003600&signature=0b1f19a7d7a4b82c1797b8c9498850871e6cf6a7&api_key=key"
	if err != nil || !secret || got != want {
		t.Errorf("got %s %v %v\nwant %s", got, secret, err, want)
	}
	// A public asset uses its secure_url, not secret; one without it fails.
	pub := map[string]any{"public_id": "p", "type": "upload", "secure_url": "https://x/p.jpg"}
	if u, secret, err := SourceURL(src, nil, pub, 3600, fixedNow); u != "https://x/p.jpg" || secret || err != nil {
		t.Errorf("public: %s %v %v", u, secret, err)
	}
	delete(pub, "secure_url")
	if _, _, err := SourceURL(src, nil, pub, 3600, fixedNow); codeOf(err) != clierr.API {
		t.Errorf("no secure_url: %v", err)
	}
}

// A token-restricted asset with a source auth token gets the token URL the old CLI meant to
// build, equal to the SDK's cloudinary_url("folder/tok.jpg", type="authenticated",
// auth_token={"duration": 3600}, secure=True, sign_url=True) at time 1700000000.
func TestTokenURL(t *testing.T) {
	e := setup(t, srcURL+"&auth_token[key]="+tokenKey, map[string]string{"": page(1, "",
		asset("folder/tok", "type", "authenticated", "access_control", []any{map[string]any{"access_type": "token"}}))})
	src, _ := e.rc.Credentials()
	r := asset("folder/tok", "type", "authenticated", "access_control", []any{map[string]any{"access_type": "token"}})
	u, secret, err := SourceURL(src, map[string]any{"key": tokenKey}, r, 3600, fixedNow)
	want := "https://res.cloudinary.com/src/image/authenticated/v1/folder/tok.jpg?__cld_token__=exp=1700003600~hmac="
	if err != nil || !secret || !strings.HasPrefix(u, want) {
		t.Fatalf("token URL %s %v", u, err)
	}
	// With the demo cloud the HMAC equals the SDK's value.
	demo, _ := config.ParseURL("cloudinary://key:secret@demo", "")
	u, _, _ = SourceURL(demo, map[string]any{"key": tokenKey}, r, 3600, fixedNow)
	if u != "https://res.cloudinary.com/demo/image/authenticated/v1/folder/tok.jpg?__cld_token__=exp=1700003600~hmac=8015e9afc0c20262b3042d3f06091ff6ee475279acaa9c7135c2ecabc57fbef6" {
		t.Errorf("demo token URL %s", u)
	}
	res, err := parsed(t).Run(e.rc, []string{dstURL})
	if err != nil || len(res.Items) != 1 || !res.Items[0].OK {
		t.Fatalf("%v %q", err, rows(res))
	}
	ups := e.api.uploads()
	if len(ups) != 1 || !strings.HasPrefix(ups[0].fields["file"], want) {
		t.Errorf("uploads %+v", ups)
	}
	if !slices.Contains(*e.declared, tokenKey) || !slices.Contains(*e.declared, ups[0].fields["file"]) {
		t.Error("the token key or the token URL was not declared secret")
	}
	// Settings that cannot make a token are USAGE before anything is sent.
	bad := setup(t, srcURL+"&auth_token[key]=nothex", map[string]string{"": page(0, "")})
	if _, err := parsed(t).Run(bad.rc, []string{dstURL}); codeOf(err) != clierr.Usage || len(bad.api.list()) != 0 {
		t.Errorf("bad token: %v, %d requests", err, len(bad.api.list()))
	}
}

func writeConfig(t *testing.T, entries map[string]any) string {
	t.Helper()
	home := t.TempDir()
	dir := filepath.Join(home, ".cloudinary-cli")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(entries)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestTargetBySavedName(t *testing.T) {
	home := writeConfig(t, map[string]any{
		"staging": dstURL, "browser": "cloudinary://@dst?oauth_token=fakeOAUTHtokenVALUE01",
		"broken": 42, "self": srcURL,
	})
	e := setup(t, srcURL, map[string]string{"": page(1, "", asset("a"))})
	e.rc.HomeDir = home
	res, err := parsed(t).Run(e.rc, []string{"staging"})
	if err != nil || res.Outcome != "Copied 1 asset from src to dst." {
		t.Fatalf("%v %q", err, res.Outcome)
	}
	if u := e.api.uploads(); len(u) != 1 || !signedWith(u[0].fields, dstSecret) {
		t.Errorf("uploads %+v", u)
	}
	if !slices.Contains(*e.declared, dstURL) || !slices.Contains(*e.declared, dstSecret) {
		t.Error("the saved address and its secret were not declared")
	}

	for _, c := range []struct {
		target string
		code   clierr.Code
		text   string
	}{
		{"stagign", clierr.Usage, "Did you mean staging?"},
		{"browser", clierr.AuthMissing, "sign-in of the old CLI"},
		{"broken", clierr.IO, "not a cloudinary:// address"},
		{"self", clierr.Usage, "The target is the same cloud as the source."},
	} {
		t.Run(c.target, func(t *testing.T) {
			e := setup(t, srcURL, nil)
			e.rc.HomeDir = home
			_, err := parsed(t).Run(e.rc, []string{c.target})
			var ce *clierr.Error
			if !errors.As(err, &ce) || ce.Code != c.code || !strings.Contains(ce.Message+" "+ce.Fix, c.text) || ce.Fix == "" {
				t.Fatalf("err %v, want %s with %q", err, c.code, c.text)
			}
			if len(e.api.list()) != 0 {
				t.Errorf("%d requests sent", len(e.api.list()))
			}
			if strings.Contains(ce.Message+ce.Fix, "fakeOAUTH") {
				t.Error("the error shows the token")
			}
		})
	}
}

// An address on the command line is declared before anything else and never appears in an
// error, whatever fails.
func TestAddressMaskedInEveryFailure(t *testing.T) {
	sameCloud := "cloudinary://333333333333333:SAMEfakeSECRETvalue03@src"
	oauth := "cloudinary://@dst?oauth_token=fakeOAUTHtokenVALUE02"
	broken := "cloudinary://333333333333333@dst"
	other := "https://user:pass@example.com/x"
	cases := []struct {
		name, target string
		flags        []string
		ping         int
		code         clierr.Code
	}{
		{"bad workers", dstURL, []string{"-w", "0"}, 200, clierr.Usage},
		{"bad type", dstURL, []string{"--search_exp", "type:fetch"}, 200, clierr.Usage},
		{"same cloud", sameCloud, nil, 200, clierr.Usage},
		{"browser sign-in", oauth, nil, 200, clierr.AuthMissing},
		{"no secret", broken, nil, 200, clierr.Usage},
		{"not cloudinary", other, nil, 200, clierr.Usage},
		{"target rejects", dstURL, nil, 401, clierr.AuthInvalid},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := setup(t, srcURL, map[string]string{"": page(0, "")})
			e.api.ping = func() (int, string) { return c.ping, `{"error":{"message":"rejected"}}` }
			_, err := parsed(t, c.flags...).Run(e.rc, []string{c.target})
			var ce *clierr.Error
			if !errors.As(err, &ce) || ce.Code != c.code {
				t.Fatalf("err %v, want %s", err, c.code)
			}
			if (*e.declared)[0] != c.target {
				t.Errorf("first declared %q, want the address", (*e.declared)[0])
			}
			text := ce.Message + ce.Fix + ce.APIMessage + e.stderr() + e.stdout()
			for _, s := range []string{c.target, dstSecret, "SAMEfakeSECRET", "fakeOAUTH", "pass@"} {
				if strings.Contains(text, s) {
					t.Errorf("the output shows %q: %s", s, text)
				}
			}
			if len(e.api.uploads()) != 0 || len(e.api.searches()) != 0 {
				t.Errorf("searched or uploaded: %+v", e.api.list())
			}
		})
	}
}

func TestTargetRejectsItsCredentials(t *testing.T) {
	e := setup(t, srcURL, map[string]string{"": page(1, "", asset("a"))})
	e.api.ping = func() (int, string) { return 401, `{"error":{"message":"Invalid api_key"}}` }
	_, err := parsed(t).Run(e.rc, []string{dstURL})
	var ce *clierr.Error
	if !errors.As(err, &ce) || ce.Code != clierr.AuthInvalid || !strings.Contains(ce.Message, "target dst") ||
		!strings.Contains(ce.Fix, "the target address") || strings.Contains(ce.Fix, "whoami") {
		t.Fatalf("err %+v", err)
	}
	if reqs := e.api.list(); len(reqs) != 1 || !reqs[0].basic(dstKey, dstSecret) {
		t.Errorf("requests %+v", reqs)
	}
}

func TestExpression(t *testing.T) {
	const all = "type:upload OR type:private OR type:authenticated"
	for _, c := range []struct{ in, want string }{
		{"", all},
		{"tags:sale", "tags:sale AND (" + all + ")"},
		{"resource_type:video", "resource_type:video AND (" + all + ")"},
		{"type:private", "type:private"},
		{"tags:x AND (type = upload OR type:authenticated)", "tags:x AND (type = upload OR type:authenticated)"},
	} {
		got, err := Expression(c.in)
		if err != nil || got != c.want {
			t.Errorf("Expression(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
	_, err := Expression("type:fetch OR type:upload OR type=facebook OR type:fetch")
	var ce *clierr.Error
	if !errors.As(err, &ce) || ce.Code != clierr.Usage || !strings.Contains(ce.Message, "type:facebook, type:fetch.") {
		t.Errorf("rejected types: %v", err)
	}
}

func TestPassesTheExpressionToTheSearch(t *testing.T) {
	e := setup(t, srcURL, map[string]string{"": page(0, "")})
	res, err := parsed(t, "--search-exp", "tags:hero").Run(e.rc, []string{dstURL})
	if err != nil || len(res.Items) != 0 || res.Outcome != "No assets in src match the search; nothing copied." {
		t.Fatalf("%v %q", err, res.Outcome)
	}
	if s := e.api.searches(); len(s) != 1 || s[0].body["expression"] != "tags:hero AND (type:upload OR type:private OR type:authenticated)" {
		t.Errorf("searches %+v", s)
	}
}

func twoPages() map[string]string {
	return map[string]string{
		"":   page(3, "c1", asset("a"), asset("b")),
		"c1": page(3, "", asset("c")),
	}
}

func TestMoreThanOnePage(t *testing.T) {
	t.Run("non-interactive needs -F or --yes", func(t *testing.T) {
		e := setup(t, srcURL, twoPages())
		_, err := parsed(t).Run(e.rc, []string{dstURL})
		var ce *clierr.Error
		if !errors.As(err, &ce) || ce.Code != clierr.Usage || !strings.Contains(ce.Fix, "-F") || !strings.Contains(ce.Fix, "--yes") ||
			!strings.Contains(ce.Message, "3 assets match in src") {
			t.Fatalf("err %+v", err)
		}
		if len(e.api.uploads()) != 0 || len(e.api.searches()) != 1 {
			t.Errorf("uploads %d, searches %d", len(e.api.uploads()), len(e.api.searches()))
		}
	})
	for _, c := range []struct {
		name  string
		flags []string
		yes   bool
	}{{"-F", []string{"--force"}, false}, {"--yes", nil, true}} {
		t.Run(c.name, func(t *testing.T) {
			e := setup(t, srcURL, twoPages())
			e.rc.Options.Yes = c.yes
			res, err := parsed(t, c.flags...).Run(e.rc, []string{dstURL})
			if err != nil || !slices.Equal(rows(res), []string{"a true copied image upload ", "b true copied image upload ", "c true copied image upload "}) {
				t.Fatalf("%v %q", err, rows(res))
			}
			if s := e.api.searches(); len(s) != 2 || s[1].body["next_cursor"] != "c1" {
				t.Errorf("searches %+v", s)
			}
		})
	}
	for _, c := range []struct {
		answer  string
		uploads int
	}{{"y\n", 3}, {"n\n", 0}} {
		t.Run("asks "+strings.TrimSpace(c.answer), func(t *testing.T) {
			e := setup(t, srcURL, twoPages())
			e.rc.Stdin = strings.NewReader(c.answer)
			e.rc.StdinIsTerminal = true
			res, err := parsed(t).Run(e.rc, []string{dstURL})
			if err != nil || len(e.api.uploads()) != c.uploads || !strings.Contains(e.stderr(), "3 assets match in src; copy them all to dst? [y/N]") {
				t.Fatalf("%v, %d uploads, stderr %q", err, len(e.api.uploads()), e.stderr())
			}
			if c.uploads == 0 && (res.Outcome != "Nothing copied." || len(e.api.searches()) != 1) {
				t.Errorf("declined: %q", res.Outcome)
			}
		})
	}
	t.Run("one page asks nothing", func(t *testing.T) {
		e := setup(t, srcURL, map[string]string{"": page(2, "", asset("a"), asset("b"))})
		if res, err := parsed(t).Run(e.rc, []string{dstURL}); err != nil || len(res.Items) != 2 {
			t.Fatalf("%v", err)
		}
	})
}

func TestOverwriteAndExisting(t *testing.T) {
	e := setup(t, srcURL, map[string]string{"": page(2, "", asset("a"), asset("b"))})
	e.api.upload = func(s sent) (int, string) {
		return 200, fmt.Sprintf(`{"public_id":%q,"existing":%v}`, s.fields["public_id"], s.fields["public_id"] == "b")
	}
	res, err := parsed(t).Run(e.rc, []string{dstURL})
	if err != nil || !slices.Equal(rows(res), []string{"a true copied image upload ", "b true already there image upload "}) {
		t.Fatalf("%v %q", err, rows(res))
	}
	if res.Outcome != "Copied 2 assets from src to dst (1 already there)." {
		t.Errorf("outcome %q", res.Outcome)
	}
	for _, u := range e.api.uploads() {
		if u.fields["overwrite"] != "0" {
			t.Errorf("overwrite %q without -ow", u.fields["overwrite"])
		}
	}
	e = setup(t, srcURL, map[string]string{"": page(1, "", asset("a"))})
	if _, err := parsed(t, "--overwrite", "-F").Run(e.rc, []string{dstURL}); err != nil { // -ow asks: TestOverwriteAsks
		t.Fatal(err)
	}
	if u := e.api.uploads(); len(u) != 1 || u[0].fields["overwrite"] != "1" || !signedWith(u[0].fields, dstSecret) {
		t.Errorf("uploads %+v", u)
	}
}

func TestAsyncAndNotificationURL(t *testing.T) {
	e := setup(t, srcURL, map[string]string{"": page(1, "", asset("a"))})
	e.api.upload = func(sent) (int, string) { return 200, `{"status":"pending","batch_id":"b1"}` }
	res, err := parsed(t, "--async", "--notification-url", "https://hook.test/x").Run(e.rc, []string{dstURL})
	if err != nil || !slices.Equal(rows(res), []string{"a true copied image upload "}) {
		t.Fatalf("%v %q", err, rows(res))
	}
	u := e.api.uploads()[0]
	if u.fields["async"] != "1" || u.fields["notification_url"] != "https://hook.test/x" || !signedWith(u.fields, dstSecret) {
		t.Errorf("fields %v", u.fields)
	}
}

func TestFailedAssetIsPartial(t *testing.T) {
	e := setup(t, srcURL, map[string]string{"": page(3, "", asset("a"), asset("bad"), asset("c"))})
	e.api.upload = func(s sent) (int, string) {
		if s.fields["public_id"] == "bad" {
			return 400, `{"error":{"message":"Resource not found - bad"}}`
		}
		return 200, `{}`
	}
	res, err := parsed(t).Run(e.rc, []string{dstURL})
	if err != nil || res.Stop != nil {
		t.Fatalf("%v %v", err, res.Stop)
	}
	want := []string{"a true copied image upload ", "bad false <nil> image upload API", "c true copied image upload "}
	if !slices.Equal(rows(res), want) {
		t.Errorf("rows %q", rows(res))
	}
	// A 400 fails again the same way: no retry tip (the summary carries the item's own fix).
	if res.Outcome != "Copied 2 of 3 assets from src to dst; 1 failed." || len(res.Tips) != 0 {
		t.Errorf("outcome %q tips %q", res.Outcome, res.Tips)
	}
	if !strings.Contains(res.Items[1].Error.Message, "Resource not found - bad") {
		t.Errorf("item error %+v", res.Items[1].Error)
	}
}

func TestRateLimitStops(t *testing.T) {
	e := setup(t, srcURL, map[string]string{"": page(3, "", asset("a"), asset("b"), asset("c"))})
	e.api.upload = func(s sent) (int, string) {
		if s.fields["public_id"] == "b" {
			return 429, `{"error":{"message":"Rate limit exceeded"}}`
		}
		return 200, `{}`
	}
	res, err := parsed(t, "-w", "1").Run(e.rc, []string{dstURL})
	if err != nil || res.Stop == nil || res.Stop.Code != clierr.RateLimited {
		t.Fatalf("%v stop %v", err, res.Stop)
	}
	want := []string{"a true copied image upload ", "b false <nil> image upload RATE_LIMITED", "c false <nil> image upload RATE_LIMITED"}
	if !slices.Equal(rows(res), want) || len(e.api.uploads()) != 2 {
		t.Errorf("rows %q, %d uploads", rows(res), len(e.api.uploads()))
	}
	if res.Items[2].Error.Message != "Not attempted." {
		t.Errorf("item c %+v", res.Items[2].Error)
	}

	// Rejected target credentials mid-run name the target, not cld whoami.
	e = setup(t, srcURL, map[string]string{"": page(2, "", asset("a"), asset("b"))})
	e.api.upload = func(sent) (int, string) { return 401, `{"error":{"message":"Invalid Signature"}}` }
	res, err = parsed(t, "-w", "1").Run(e.rc, []string{dstURL})
	if err != nil || res.Stop == nil || res.Stop.Code != clierr.AuthInvalid || !strings.Contains(res.Stop.Fix, "the target address") {
		t.Fatalf("%v stop %+v", err, res.Stop)
	}
}

func TestCancellation(t *testing.T) {
	e := setup(t, srcURL, map[string]string{"": page(3, "", asset("a"), asset("b"), asset("c"))})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.rc.Ctx = ctx
	e.api.upload = func(s sent) (int, string) {
		if s.fields["public_id"] == "a" {
			cancel()
		}
		return 200, `{}`
	}
	_, err := parsed(t, "-w", "1").Run(e.rc, []string{dstURL})
	var ce *clierr.Error
	if !errors.As(err, &ce) || ce.Code != clierr.Cancelled || !strings.Contains(ce.Message, "of 3") {
		t.Fatalf("err %v", err)
	}
	if n := len(e.api.uploads()); n != 1 {
		t.Errorf("%d uploads after the cancellation", n)
	}
	if !strings.Contains(e.stderr(), EventCancelled) {
		t.Errorf("stderr %q", e.stderr())
	}
}

func TestFlagChecks(t *testing.T) {
	for _, flags := range [][]string{{"-w", "0"}, {"-w", "-3"}, {"--url_expiry", "0"}, {"--copy-field", "tags,metadata"}} {
		e := setup(t, srcURL, nil)
		_, err := parsed(t, flags...).Run(e.rc, []string{dstURL})
		var ce *clierr.Error
		if !errors.As(err, &ce) || ce.Code != clierr.Usage || ce.Fix == "" || len(e.api.list()) != 0 {
			t.Errorf("%v: %v, %d requests", flags, err, len(e.api.list()))
		}
	}
}

func TestFlagSpellingsAndDefaults(t *testing.T) {
	o := parsed(t)
	if o.Workers != DefaultWorkers || o.URLExpiry != DefaultURLExpiry || o.Overwrite || o.Force {
		t.Errorf("defaults %+v", o)
	}
	o = parsed(t, "-F", "--overwrite", "-w", "4", "--copy_field", "tags", "--copy-field", "context",
		"--search_exp", "a", "--async", "--notification_url", "u", "--url-expiry", "60", "--concurrent-workers", "5")
	if !o.Force || !o.Overwrite || o.Workers != 5 || !slices.Equal(o.copyFields(), []string{"tags", "context"}) ||
		o.SearchExp != "a" || !o.Async || o.NotificationURL != "u" || o.URLExpiry != 60 {
		t.Errorf("parsed %+v", o)
	}
	fs := pflag.NewFlagSet("clone", pflag.ContinueOnError)
	BindFlags(fs, &Options{})
	for short, long := range OldShortFlags() {
		if fs.Lookup(strings.TrimPrefix(long, "--")) == nil {
			t.Errorf("%s maps to %s, which is not a flag", short, long)
		}
	}
	if fs.Lookup("fields") != nil {
		t.Error("clone declares --fields, the global flag")
	}
}

func TestDryRunUploadsNothing(t *testing.T) {
	e := setup(t, srcURL, map[string]string{"": page(2, "c1", asset("a")), "c1": page(2, "", asset("p", "type", "private"))})
	e.rc.Options.DryRun = true
	res, err := parsed(t).Run(e.rc, []string{dstURL})
	if err != nil || !res.DryRun {
		t.Fatalf("%v", err)
	}
	if !slices.Equal(rows(res), []string{"a true would copy image upload ", "p true would copy image private "}) {
		t.Errorf("rows %q", rows(res))
	}
	if res.Outcome != "Would copy 2 assets from src to dst." {
		t.Errorf("outcome %q", res.Outcome)
	}
	if len(e.api.uploads()) != 0 || len(e.api.searches()) != 2 || e.api.list()[0].path != "/v1_1/dst/ping" {
		t.Errorf("requests %+v", e.api.list())
	}
	if strings.Contains(e.stderr()+e.stdout(), "signature=") {
		t.Error("a signed URL reached a stream")
	}
}

// Outcomes keep the search order when later uploads finish first: each upload waits until the
// next one has finished (latches, no sleeps).
func TestOrderWithOutOfOrderCompletion(t *testing.T) {
	ids := []string{"a", "b", "c", "d"}
	var res []map[string]any
	finished := map[string]chan struct{}{}
	for _, id := range ids {
		res = append(res, asset(id))
		finished[id] = make(chan struct{})
	}
	e := setup(t, srcURL, map[string]string{"": page(4, "", res...)})
	var mu sync.Mutex
	var order []string
	e.api.upload = func(s sent) (int, string) {
		id := s.fields["public_id"]
		if i := slices.Index(ids, id); i+1 < len(ids) {
			<-finished[ids[i+1]]
		}
		mu.Lock()
		order = append(order, id)
		mu.Unlock()
		close(finished[id])
		return 200, fmt.Sprintf(`{"existing":%v}`, id == "c")
	}
	out, err := parsed(t, "-w", "4").Run(e.rc, []string{dstURL})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(order, []string{"d", "c", "b", "a"}) {
		t.Fatalf("finish order %v", order)
	}
	want := []string{"a true copied image upload ", "b true copied image upload ", "c true already there image upload ", "d true copied image upload "}
	if !slices.Equal(rows(out), want) {
		t.Errorf("rows %q", rows(out))
	}
}

func TestSourceCredentialsMissing(t *testing.T) {
	rc, _, _ := runctx.NewTest("", nil)
	api := &fake{}
	rc.HTTP = api
	if _, err := parsed(t).Run(rc, []string{dstURL}); codeOf(err) != clierr.AuthMissing || len(api.list()) != 0 {
		t.Errorf("err %v", err)
	}
}

// -ow can replace assets at the target, so it asks first, as other commands that replace data
// do: off a terminal it is USAGE naming -F and --yes, before any upload; -F, --yes and
// --dry-run do not ask; on a terminal "no" copies nothing. With more than one page the one
// question covers both. No match asks nothing.
func TestOverwriteAsks(t *testing.T) {
	onePage := func() map[string]string { return map[string]string{"": page(2, "", asset("a"), asset("b"))} }
	t.Run("non-interactive needs -F or --yes", func(t *testing.T) {
		e := setup(t, srcURL, onePage())
		_, err := parsed(t, "--overwrite").Run(e.rc, []string{dstURL})
		var ce *clierr.Error
		if !errors.As(err, &ce) || ce.Code != clierr.Usage ||
			ce.Message != "Confirmation needed: Copy 2 assets from src to dst, replacing any asset in dst with the same public ID." ||
			!strings.Contains(ce.Fix, "-F") || !strings.Contains(ce.Fix, "--yes") {
			t.Fatalf("err %+v", err)
		}
		if len(e.api.uploads()) != 0 {
			t.Errorf("%d uploads", len(e.api.uploads()))
		}
	})
	for _, c := range []struct {
		name   string
		flags  []string
		yes    bool
		dryRun bool
		want   int
	}{
		{"-F", []string{"--overwrite", "-F"}, false, false, 2},
		{"--yes", []string{"--overwrite"}, true, false, 2},
		{"--dry-run", []string{"--overwrite"}, false, true, 0},
		{"no -ow", nil, false, false, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := setup(t, srcURL, onePage())
			e.rc.Options.Yes, e.rc.Options.DryRun = c.yes, c.dryRun
			if _, err := parsed(t, c.flags...).Run(e.rc, []string{dstURL}); err != nil || len(e.api.uploads()) != c.want {
				t.Fatalf("%v, %d uploads", err, len(e.api.uploads()))
			}
		})
	}
	for _, c := range []struct {
		answer  string
		uploads int
	}{{"y\n", 2}, {"n\n", 0}} {
		t.Run("asks "+strings.TrimSpace(c.answer), func(t *testing.T) {
			e := setup(t, srcURL, onePage())
			e.rc.Stdin = strings.NewReader(c.answer)
			e.rc.StdinIsTerminal = true
			res, err := parsed(t, "--overwrite").Run(e.rc, []string{dstURL})
			if err != nil || len(e.api.uploads()) != c.uploads ||
				!strings.Contains(e.stderr(), "Copy 2 assets from src to dst, replacing any asset in dst with the same public ID? [y/N]") {
				t.Fatalf("%v, %d uploads, stderr %q", err, len(e.api.uploads()), e.stderr())
			}
			if c.uploads == 0 && res.Outcome != "Nothing copied." {
				t.Errorf("declined: %q", res.Outcome)
			}
		})
	}
	t.Run("more than one page: one question", func(t *testing.T) {
		e := setup(t, srcURL, twoPages())
		e.rc.Stdin = strings.NewReader("y\n")
		e.rc.StdinIsTerminal = true
		if _, err := parsed(t, "--overwrite").Run(e.rc, []string{dstURL}); err != nil || len(e.api.uploads()) != 3 {
			t.Fatalf("%v, %d uploads", err, len(e.api.uploads()))
		}
		if n := strings.Count(e.stderr(), "[y/N]"); n != 1 ||
			!strings.Contains(e.stderr(), "3 assets match in src; copy them all to dst, replacing any asset in dst with the same public ID? [y/N]") {
			t.Errorf("%d questions: %q", n, e.stderr())
		}
	})
	t.Run("no match asks nothing", func(t *testing.T) {
		e := setup(t, srcURL, map[string]string{"": page(0, "")})
		if _, err := parsed(t, "--overwrite").Run(e.rc, []string{dstURL}); err != nil {
			t.Fatal(err)
		}
	})
}
