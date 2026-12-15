package transport

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
)

// Made-up credentials; no test may let any part of the secret out.
const (
	testKey    = "KEY987654321"
	testSecret = "SeCrEtVaLuE-abc_123"
	testHost   = "https://api.example.test"
	testUA     = "CloudinaryCLI/test (Go; os/arch)"
)

var fixedNow = time.Unix(1700000000, 0)

// recorded is one request the fake sender received.
type recorded struct {
	method string
	url    string
	header http.Header
	body   []byte
	length int64
}

// fakeDoer answers with the given replies in turn and records each request. A reply is either a
// response or an error. Calling it more times than it has replies fails the test.
type fakeDoer struct {
	t       *testing.T
	mu      sync.Mutex
	replies []reply
	calls   []recorded
}

type reply struct {
	status int
	header map[string]string
	body   string
	err    error
}

func (f *fakeDoer) Do(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
	}
	f.calls = append(f.calls, recorded{r.Method, r.URL.String(), r.Header.Clone(), body, r.ContentLength})
	if len(f.calls) > len(f.replies) {
		f.t.Errorf("unexpected request %d: %s %s", len(f.calls), r.Method, r.URL)
		return nil, errors.New("unexpected request")
	}
	rp := f.replies[len(f.calls)-1]
	if rp.err != nil {
		return nil, rp.err
	}
	h := http.Header{}
	for k, v := range rp.header {
		h.Set(k, v)
	}
	return &http.Response{StatusCode: rp.status, Header: h, Body: io.NopCloser(strings.NewReader(rp.body))}, nil
}

// failDoer fails the test when called.
type failDoer struct{ t *testing.T }

func (f failDoer) Do(r *http.Request) (*http.Response, error) {
	f.t.Errorf("request sent in a dry run: %s %s", r.Method, r.URL)
	return nil, errors.New("must not send")
}

func testCreds() config.Credentials {
	return config.Credentials{
		CloudName: "democloud", APIKey: testKey, APISecret: testSecret, APIHost: testHost,
		Options: map[string]string{},
	}
}

type sleepLog struct {
	mu    sync.Mutex
	waits []time.Duration
}

func (s *sleepLog) sleep(_ context.Context, d time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.waits = append(s.waits, d)
	return nil
}

func newTestClient(doer Doer) (*Client, *sleepLog) {
	sl := &sleepLog{}
	return &Client{
		Creds:          testCreds(),
		HTTP:           doer,
		UserAgent:      testUA,
		Referral:       `surface="claude-code"`,
		MaxWait:        DefaultMaxWait,
		DefaultTimeout: DefaultTimeout,
		Sleep:          sl.sleep,
		Now:            func() time.Time { return fixedNow },
		boundary:       "testboundary",
	}, sl
}

func ok(body string) reply { return reply{status: 200, body: body} }

// assertNoSecret checks text holds no part of the secret and no basic-auth credential.
func assertNoSecret(t *testing.T, text string) {
	t.Helper()
	for _, s := range []string{testSecret, testSecret[:8], basicAuth(testKey, testSecret)} {
		if strings.Contains(text, s) {
			t.Errorf("text contains a secret %q: %s", s, text)
		}
	}
}

func asCLIError(t *testing.T, err error, code clierr.Code) *clierr.Error {
	t.Helper()
	var e *clierr.Error
	if !errors.As(err, &e) {
		t.Fatalf("error = %v (%T), want %s", err, err, code)
	}
	if e.Code != code {
		t.Fatalf("code = %s (%q), want %s", e.Code, e.Message, code)
	}
	if e.Fix == "" {
		t.Errorf("%s has no fix", code)
	}
	assertNoSecret(t, e.Message+e.Fix+e.APIMessage)
	return e
}

func TestBasicAuthAndHeaders(t *testing.T) {
	t.Parallel()
	d := &fakeDoer{t: t, replies: []reply{ok(`{}`)}}
	c, _ := newTestClient(d)
	_, err := c.Do(context.Background(), Request{
		Method: "GET", Path: "/v1_1/democloud/ping",
		Headers: []Pair{{Key: "X-Unique-Upload-Id", Value: "abc"}, {Key: "Content-Range", Value: "bytes 0-9/20"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := d.calls[0]
	if got.url != testHost+"/v1_1/democloud/ping" || got.method != "GET" {
		t.Errorf("request %s %s", got.method, got.url)
	}
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte(testKey+":"+testSecret))
	if got.header.Get("Authorization") != want {
		t.Errorf("Authorization = %q", got.header.Get("Authorization"))
	}
	if got.header.Get("User-Agent") != testUA || got.header.Get("X-Cld-Agent-Referral") != `surface="claude-code"` {
		t.Errorf("headers %v", got.header)
	}
	if got.header.Get("X-Unique-Upload-Id") != "abc" || got.header.Get("Content-Range") != "bytes 0-9/20" {
		t.Errorf("extra headers %v", got.header)
	}
	if len(got.body) != 0 || got.header.Get("Content-Type") != "" {
		t.Errorf("GET sent a body %q", got.body)
	}
}

func TestNoReferralHeaderWhenEmpty(t *testing.T) {
	t.Parallel()
	d := &fakeDoer{t: t, replies: []reply{ok(`{}`)}}
	c, _ := newTestClient(d)
	c.Referral = ""
	if _, err := c.Do(context.Background(), Request{Method: "GET", Path: "/x", Auth: AuthNone}); err != nil {
		t.Fatal(err)
	}
	if _, ok := d.calls[0].header["X-Cld-Agent-Referral"]; ok {
		t.Error("referral header sent")
	}
	if _, ok := d.calls[0].header["Authorization"]; ok {
		t.Error("AuthNone sent Authorization")
	}
}

func TestQueryEncoding(t *testing.T) {
	t.Parallel()
	d := &fakeDoer{t: t, replies: []reply{ok(`{}`)}}
	c, _ := newTestClient(d)
	_, err := c.Do(context.Background(), Request{
		Method: "GET", Path: "/v1_1/democloud/resources/image",
		Query: []Pair{{Key: "max_results", Value: 10}, {Key: "tags", Value: []string{"a b", "c&d"}}, {Key: "flag", Value: false}, {Key: "skip", Value: nil},
			{Key: "next_cursor", Value: "x/y=z"}, {Key: "ratio", Value: 1.5}},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := testHost + "/v1_1/democloud/resources/image?max_results=10&tags%5B%5D=a+b&tags%5B%5D=c%26d&flag=false&next_cursor=x%2Fy%3Dz&ratio=1.5"
	if d.calls[0].url != want {
		t.Errorf("url\n got %s\nwant %s", d.calls[0].url, want)
	}
}

func TestJSONEncoding(t *testing.T) {
	t.Parallel()
	d := &fakeDoer{t: t, replies: []reply{ok(`{}`), ok(`{}`)}}
	c, _ := newTestClient(d)
	_, err := c.Do(context.Background(), Request{
		Method: "POST", Path: "/v1_1/democloud/metadata_fields", Encoding: EncodingJSON, Write: true,
		Body: []Pair{{Key: "b", Value: 1}, {Key: "a", Value: "x<y&z"}, {Key: "list", Value: []string{"p", "q"}}, {Key: "t", Value: true},
			{Key: "raw", Value: json.RawMessage(`{"k":[1,2]}`)}, {Key: "n", Value: nil}, {Key: "f", Value: 2.5}},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"b":1,"a":"x<y&z","list":["p","q"],"t":true,"raw":{"k":[1,2]},"n":null,"f":2.5}`
	if string(d.calls[0].body) != want || d.calls[0].length != int64(len(want)) {
		t.Errorf("body\n got %s (%d)\nwant %s", d.calls[0].body, d.calls[0].length, want)
	}
	if d.calls[0].header.Get("Content-Type") != "application/json" {
		t.Errorf("Content-Type %q", d.calls[0].header.Get("Content-Type"))
	}
	raw := []byte(`{ "kept" : "as is" }`)
	if _, err := c.Do(context.Background(), Request{Method: "PUT", Path: "/x", Encoding: EncodingJSON, JSONBody: raw, Body: []Pair{{Key: "ignored", Value: 1}}}); err != nil {
		t.Fatal(err)
	}
	if string(d.calls[1].body) != string(raw) {
		t.Errorf("raw JSON body %q", d.calls[1].body)
	}
}

func TestFormEncoding(t *testing.T) {
	t.Parallel()
	d := &fakeDoer{t: t, replies: []reply{ok(`{}`)}}
	c, _ := newTestClient(d)
	_, err := c.Do(context.Background(), Request{
		Method: "POST", Path: "/v1_1/democloud/image/tags", Encoding: EncodingForm, Write: true,
		Body: []Pair{{Key: "tag", Value: "a b"}, {Key: "public_ids", Value: []string{"x/1", "y&2"}}, {Key: "overwrite", Value: true}, {Key: "n", Value: 0}, {Key: "skip", Value: nil}, {Key: "e", Value: ""}},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := "tag=a+b&public_ids%5B%5D=x%2F1&public_ids%5B%5D=y%262&overwrite=true&n=0&e="
	if got := string(d.calls[0].body); got != want {
		t.Errorf("body\n got %s\nwant %s", got, want)
	}
	if d.calls[0].header.Get("Content-Type") != "application/x-www-form-urlencoded" {
		t.Errorf("Content-Type %q", d.calls[0].header.Get("Content-Type"))
	}
}

func TestMultipartEncoding(t *testing.T) {
	t.Parallel()
	d := &fakeDoer{t: t, replies: []reply{ok(`{}`), ok(`{}`)}}
	c, _ := newTestClient(d)
	_, err := c.Do(context.Background(), Request{
		Method: "POST", Path: "/v1_1/democloud/image/upload", Encoding: EncodingMultipart, Auth: AuthNone, Write: true,
		Body: []Pair{{Key: "public_id", Value: "sample"}, {Key: "tags", Value: []string{"a", "b"}}},
		File: &FilePart{Name: "a.jpg", Reader: strings.NewReader("DATA"), Size: 4},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := "--testboundary\r\nContent-Disposition: form-data; name=\"public_id\"\r\n\r\nsample\r\n" +
		"--testboundary\r\nContent-Disposition: form-data; name=\"tags[]\"\r\n\r\na\r\n" +
		"--testboundary\r\nContent-Disposition: form-data; name=\"tags[]\"\r\n\r\nb\r\n" +
		"--testboundary\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.jpg\"\r\n" +
		"Content-Type: application/octet-stream\r\n\r\nDATA\r\n--testboundary--\r\n"
	got := d.calls[0]
	if string(got.body) != want {
		t.Errorf("body\n got %q\nwant %q", got.body, want)
	}
	if got.length != int64(len(want)) {
		t.Errorf("Content-Length %d, want %d", got.length, len(want))
	}
	if got.header.Get("Content-Type") != "multipart/form-data; boundary=testboundary" {
		t.Errorf("Content-Type %q", got.header.Get("Content-Type"))
	}

	// A file of unknown size is streamed with no Content-Length.
	pr, pw := io.Pipe()
	go func() {
		_, _ = pw.Write([]byte("DATA"))
		_ = pw.Close()
	}()
	_, err = c.Do(context.Background(), Request{
		Method: "POST", Path: "/u", Encoding: EncodingMultipart, Auth: AuthNone, Write: true,
		Body: []Pair{{Key: "public_id", Value: "sample"}, {Key: "tags", Value: []string{"a", "b"}}},
		File: &FilePart{Name: "a.jpg", Reader: pr, Size: -1},
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(d.calls[1].body) != want || d.calls[1].length != -1 {
		t.Errorf("streamed body %q, length %d", d.calls[1].body, d.calls[1].length)
	}
}

// formValues parses a recorded form or multipart body.
func formValues(t *testing.T, rec recorded) url.Values {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, "http://x/", strings.NewReader(string(rec.body)))
	req.Header = rec.header
	if err := req.ParseMultipartForm(1 << 20); err != nil && !errors.Is(err, http.ErrNotMultipart) {
		t.Fatal(err)
	}
	if req.MultipartForm != nil {
		return req.MultipartForm.Value
	}
	return req.PostForm
}

func TestSignedRequest(t *testing.T) {
	t.Parallel()
	d := &fakeDoer{t: t, replies: []reply{ok(`{}`)}}
	c, _ := newTestClient(d)
	_, err := c.Do(context.Background(), Request{
		Method: "POST", Path: "/v1_1/democloud/image/upload", Encoding: EncodingMultipart, Auth: AuthSigned, Write: true,
		Body: []Pair{
			{Key: "public_id", Value: "a&b"}, {Key: "tags", Value: []string{"x", "y"}}, {Key: "overwrite", Value: true}, {Key: "invalidate", Value: false},
			{Key: "my_unknown_param", Value: "v=1"}, {Key: "quality", Value: 0}, {Key: "folder", Value: ""}, {Key: "resource_type", Value: "image"},
			{Key: "file", Value: "https://example.com/a.jpg"}, {Key: "api_key", Value: "spoofed"}, {Key: "signature", Value: "spoofed"}, {Key: "ratio", Value: 2.0},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	v := formValues(t, d.calls[0])
	// The string to sign, written out by hand: sorted, & escaped as %26, file, resource_type,
	// api_key and signature left out, zero and empty values neither sent nor signed.
	toSign := "invalidate=0&my_unknown_param=v=1&overwrite=1&public_id=a%26b&ratio=2.0&tags=x,y&timestamp=1700000000"
	sum := sha1.Sum([]byte(toSign + testSecret))
	if got, want := v.Get("signature"), hex.EncodeToString(sum[:]); got != want {
		t.Errorf("signature %s, want %s", got, want)
	}
	if v.Get("api_key") != testKey || len(v["api_key"]) != 1 || len(v["signature"]) != 1 {
		t.Errorf("api_key %v signature %v", v["api_key"], v["signature"])
	}
	if v.Get("timestamp") != "1700000000" || v.Get("overwrite") != "1" || v.Get("invalidate") != "0" || v.Get("ratio") != "2.0" {
		t.Errorf("values %v", v)
	}
	if _, ok := v["quality"]; ok {
		t.Error("zero value sent")
	}
	if _, ok := v["folder"]; ok {
		t.Error("empty value sent")
	}
	if fmt.Sprint(v["tags[]"]) != "[x y]" || v.Get("file") != "https://example.com/a.jpg" || v.Get("resource_type") != "image" {
		t.Errorf("values %v", v)
	}
	if d.calls[0].header.Get("Authorization") != "" {
		t.Error("signed request sent basic auth")
	}
	assertNoSecret(t, string(d.calls[0].body))
}

func TestSignedRequestSHA256AndGivenTimestamp(t *testing.T) {
	t.Parallel()
	d := &fakeDoer{t: t, replies: []reply{ok(`{}`)}}
	c, _ := newTestClient(d)
	c.Creds.Options["signature_algorithm"] = "sha256"
	_, err := c.Do(context.Background(), Request{
		Method: "POST", Path: "/v1_1/democloud/image/destroy", Encoding: EncodingForm, Auth: AuthSigned, Write: true,
		Body: []Pair{{Key: "public_id", Value: "s"}, {Key: "timestamp", Value: int64(1234)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	v := formValues(t, d.calls[0])
	sum := sha256.Sum256([]byte("public_id=s&timestamp=1234" + testSecret))
	if got := v.Get("signature"); got != hex.EncodeToString(sum[:]) {
		t.Errorf("signature %s", got)
	}
	if fmt.Sprint(v["timestamp"]) != "[1234]" {
		t.Errorf("timestamp %v", v["timestamp"])
	}
}

func TestSignedBadAlgorithm(t *testing.T) {
	t.Parallel()
	c, _ := newTestClient(failDoer{t})
	c.Creds.Options["signature_algorithm"] = "md5"
	_, err := c.Do(context.Background(), Request{Method: "POST", Path: "/x", Encoding: EncodingForm, Auth: AuthSigned})
	_ = asCLIError(t, err, clierr.Usage)
}

func TestRequestBuildErrors(t *testing.T) {
	t.Parallel()
	c, _ := newTestClient(failDoer{t})
	for name, req := range map[string]Request{
		"unsupported value":   {Method: "POST", Path: "/x", Encoding: EncodingForm, Body: []Pair{{Key: "m", Value: map[string]int{}}}},
		"unsupported signed":  {Method: "POST", Path: "/x", Encoding: EncodingForm, Auth: AuthSigned, Body: []Pair{{Key: "m", Value: struct{}{}}}},
		"unsupported query":   {Method: "GET", Path: "/x", Query: []Pair{{Key: "m", Value: []int{1}}}},
		"file without multi":  {Method: "POST", Path: "/x", Encoding: EncodingForm, File: &FilePart{Name: "a", Reader: strings.NewReader("")}},
		"signed raw JSON":     {Method: "POST", Path: "/x", Encoding: EncodingJSON, Auth: AuthSigned, JSONBody: []byte(`{}`)},
		"unknown encoding":    {Method: "POST", Path: "/x", Encoding: Encoding(9)},
		"invalid raw in JSON": {Method: "POST", Path: "/x", Encoding: EncodingJSON, Body: []Pair{{Key: "r", Value: json.RawMessage(`{`)}}},
		"unsupported in JSON": {Method: "POST", Path: "/x", Encoding: EncodingJSON, Body: []Pair{{Key: "c", Value: make(chan int)}}},
		"unsupported header":  {Method: "GET", Path: "/x", Headers: []Pair{{Key: "X", Value: []string{"a"}}}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := c.Do(context.Background(), req)
			_ = asCLIError(t, err, clierr.Internal)
		})
	}
}

func TestErrorShapes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, body, wantAPI string
		status              int
		code                clierr.Code
	}{
		{"error.message", `{"error":{"message":"Resource not found - x"}}`, "Resource not found - x", 404, clierr.NotFound},
		{"message", `{"message":"Invalid credentials"}`, "Invalid credentials", 401, clierr.AuthInvalid},
		{"error category code message", `{"error":{"category":"auth","code":"forbidden","message":"No access"}}`, "No access", 403, clierr.Forbidden},
		{"request_id and error", `{"request_id":"r1","error":{"code":"x","message":"Already exists"}}`, "Already exists", 409, clierr.Conflict},
		{"error string", `{"error":"Bad thing"}`, "Bad thing", 400, clierr.API},
		{"html", `<html><body>Bad gateway {"error":{"message":"x"}}</body></html>`, "", 502, clierr.API},
		{"empty", ``, "", 500, clierr.API},
		{"json without message", `{"foo":1}`, "", 400, clierr.API},
		{"json array", `[1,2]`, "", 400, clierr.API},
		{"rate limited 420", `{"error":{"message":"Rate Limit Exceeded"}}`, "Rate Limit Exceeded", 420, clierr.RateLimited},
		{"rate limited 429", `{"error":{"message":"slow down"}}`, "slow down", 429, clierr.RateLimited},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := &fakeDoer{t: t, replies: []reply{{status: tt.status, body: tt.body}}}
			c, _ := newTestClient(d)
			_, err := c.Do(context.Background(), Request{Method: "GET", Path: "/x"})
			e := asCLIError(t, err, tt.code)
			if e.APIMessage != tt.wantAPI || e.HTTPStatus != tt.status {
				t.Errorf("APIMessage %q status %d, want %q %d", e.APIMessage, e.HTTPStatus, tt.wantAPI, tt.status)
			}
			// The code's own sentence, then the server's message when there is one.
			want := clierr.FromHTTP(tt.status, "", nil).Message
			if tt.wantAPI != "" {
				want = strings.TrimSuffix(want, ".") + ": " + clierr.Sentence(tt.wantAPI)
			}
			if e.Message != want {
				t.Errorf("message %q, want %q", e.Message, want)
			}
			if len(d.calls) != 1 {
				t.Errorf("%d calls", len(d.calls))
			}
		})
	}
}

// TestAuthFixes: a 401 and a 403 get fixes that name what exists (cld whoami), not the
// registry's generic "Sign in again", as cld has no sign-in.
func TestAuthFixes(t *testing.T) {
	t.Parallel()
	for status, want := range map[int]string{401: AuthInvalidFix, 403: ForbiddenFix} {
		d := &fakeDoer{t: t, replies: []reply{{status: status, body: `{"error":{"message":"no"}}`}}}
		c, _ := newTestClient(d)
		_, err := c.Do(context.Background(), Request{Method: "GET", Path: "/x"})
		var e *clierr.Error
		if !errors.As(err, &e) || e.Fix != want {
			t.Errorf("HTTP %d: %v, want fix %q", status, err, want)
		}
	}
}

// A 403 whose message says the plan lacks the feature gets a fix that says so, not
// one that blames the key; every other 403 keeps ForbiddenFix. The code stays FORBIDDEN. The
// messages are the service's, as the vendored descriptions record them.
func TestForbiddenPlanFix(t *testing.T) {
	t.Parallel()
	for msg, plan := range map[string]bool{
		"People Search is not enabled for this customer":                                    true,
		"Folder decoupling is not enabled for the product environment.":                     true,
		"Account does not have an active subscription for image generation. Subscribe at x": true,
		"Secured sharing is a feature not included in your plan":                            true,
		"This feature is not allowed for this account":                                      false,
		"You are not allowed to use this feature with this API key":                         false,
		"API access is not enabled for this API key":                                        false,
		"This feature needs an explanation of the request":                                  false,
		"Image upscaling is not enabled for this account":                                   true,
		"This feature requires a higher plan":                                               true,
		"Video analytics is not enabled for this customer's API key":                        false,
		"Token-based authentication is not enabled for this account":                        true,
		"The Advanced Permissions feature is not included in your plan":                     true,
		"This token is not authorized to use this feature":                                  false,
		"The role assigned to this key lacks this feature, not available":                   false,
		"Asset relations are not enabled for the role assigned to this key":                 false,
		"Your subscription plan does not include image upscaling":                           true,
		"Image upscaling is not enabled on your current plan":                               true,
		"Image upscaling is not enabled for cloud demo":                                     true,
		"Not allowed":              false,
		"not allowed":              false,
		"Insufficient permissions": false,
		"This token is unauthorized to perform the requested action": false,
		"Update operation not authorized for account":                false,
		"Forbidden.": false,
	} {
		body, _ := json.Marshal(map[string]any{"error": map[string]string{"message": msg}})
		d := &fakeDoer{t: t, replies: []reply{{status: 403, body: string(body)}}}
		c, _ := newTestClient(d)
		_, err := c.Do(context.Background(), Request{Method: "GET", Path: "/x"})
		var e *clierr.Error
		if !errors.As(err, &e) || e.Code != clierr.Forbidden {
			t.Fatalf("%q: %v", msg, err)
		}
		if want := map[bool]string{true: ForbiddenPlanFix, false: ForbiddenFix}[plan]; e.Fix != want {
			t.Errorf("%q: fix %q, want %q", msg, e.Fix, want)
		}
	}
	// Only a 403: the same words on a 400 keep the 400's fix.
	d := &fakeDoer{t: t, replies: []reply{{status: 400, body: `{"error":{"message":"People Search is not enabled for this customer"}}`}}}
	c, _ := newTestClient(d)
	_, err := c.Do(context.Background(), Request{Method: "GET", Path: "/x"})
	var e *clierr.Error
	if !errors.As(err, &e) || e.Fix == ForbiddenPlanFix {
		t.Errorf("400: %v", err)
	}
}

// TestCheckJSON: a non-empty successful body must be valid JSON; an empty one is fine.
func TestCheckJSON(t *testing.T) {
	t.Parallel()
	for body, ok := range map[string]bool{"": true, " \n": true, `{"a":1}`: true, `[]`: true,
		"<html>proxy login</html>": false, `{"a":`: false} {
		err := CheckJSON(200, []byte(body))
		if (err == nil) != ok {
			t.Errorf("%q: %v", body, err)
		}
		var e *clierr.Error
		if err != nil && (!errors.As(err, &e) || e.Code != clierr.API ||
			e.Message != "The service answered HTTP 200 with something that is not JSON." || e.Fix == "") {
			t.Errorf("%q: %+v", body, e)
		}
	}
}

func TestNonJSONSuccessReturnedAsIs(t *testing.T) {
	t.Parallel()
	body := "\x89PNG\r\n\x1a\nbinary"
	d := &fakeDoer{t: t, replies: []reply{{status: 200, body: body, header: map[string]string{"Content-Type": "image/png"}}}}
	c, _ := newTestClient(d)
	resp, err := c.Do(context.Background(), Request{Method: "GET", Path: "/download"})
	if err != nil || string(resp.Body) != body || resp.Status != 200 || resp.Header.Get("Content-Type") != "image/png" || resp.DryRun {
		t.Errorf("resp %+v, %v", resp, err)
	}
}

func TestRateLimitWaitThenSuccess(t *testing.T) {
	t.Parallel()
	d := &fakeDoer{t: t, replies: []reply{
		{status: 429, header: map[string]string{"Retry-After": "2"}, body: `{"error":{"message":"slow"}}`},
		{status: 420, header: map[string]string{"X-FeatureRateLimit-Reset": fixedNow.Add(1500 * time.Millisecond).UTC().Format(http.TimeFormat)}},
		ok(`{"ok":true}`),
	}}
	c, sl := newTestClient(d)
	var warnings []string
	var events []string
	c.Warn = func(s string) { warnings = append(warnings, s) }
	c.Progress = func(ev string, kv ...any) { events = append(events, fmt.Sprintf("%s %v", ev, kv)) }
	resp, err := c.Do(context.Background(), Request{Method: "POST", Path: "/x", Encoding: EncodingForm, Write: true, Body: []Pair{{Key: "a", Value: "b"}}})
	if err != nil || string(resp.Body) != `{"ok":true}` {
		t.Fatalf("resp %s, %v", resp.Body, err)
	}
	// The HTTP date has whole seconds, so 1.5 s after fixedNow is written as 1 s after it.
	if fmt.Sprint(sl.waits) != "[2s 1s]" {
		t.Errorf("waits %v", sl.waits)
	}
	if fmt.Sprint(warnings) != "[Rate limited; waiting 2 seconds before trying again. Rate limited; waiting 1 second before trying again.]" {
		t.Errorf("warnings %q", warnings)
	}
	if fmt.Sprint(events) != "[rate_limited [wait_seconds 2] rate_limited [wait_seconds 1]]" {
		t.Errorf("events %q", events)
	}
	if len(d.calls) != 3 || string(d.calls[2].body) != "a=b" {
		t.Errorf("calls %d", len(d.calls))
	}
}

func TestRateLimitOverCap(t *testing.T) {
	t.Parallel()
	d := &fakeDoer{t: t, replies: []reply{{status: 429, header: map[string]string{"Retry-After": "120"}}}}
	c, sl := newTestClient(d)
	_, err := c.Do(context.Background(), Request{Method: "GET", Path: "/x"})
	e := asCLIError(t, err, clierr.RateLimited)
	if e.RetryAfter == nil || *e.RetryAfter != 120 || e.Fix != "Wait 120 seconds, then run the same command." {
		t.Errorf("error %+v", e)
	}
	if len(sl.waits) != 0 || len(d.calls) != 1 {
		t.Errorf("waited %v, %d calls", sl.waits, len(d.calls))
	}
}

func TestRateLimitNoHeader(t *testing.T) {
	t.Parallel()
	d := &fakeDoer{t: t, replies: []reply{{status: 420}}}
	c, sl := newTestClient(d)
	_, err := c.Do(context.Background(), Request{Method: "GET", Path: "/x"})
	e := asCLIError(t, err, clierr.RateLimited)
	if e.RetryAfter != nil || len(sl.waits) != 0 || len(d.calls) != 1 {
		t.Errorf("error %+v, waits %v", e, sl.waits)
	}
}

func TestRateLimitAtMostThreeWaits(t *testing.T) {
	t.Parallel()
	r := reply{status: 429, header: map[string]string{"Retry-After": "1"}}
	d := &fakeDoer{t: t, replies: []reply{r, r, r, r}}
	c, sl := newTestClient(d)
	_, err := c.Do(context.Background(), Request{Method: "GET", Path: "/x"})
	e := asCLIError(t, err, clierr.RateLimited)
	if e.RetryAfter == nil || *e.RetryAfter != 1 || len(sl.waits) != 3 || len(d.calls) != 4 {
		t.Errorf("waits %v, calls %d", sl.waits, len(d.calls))
	}
}

func TestRateLimitUnseekableFileNotResent(t *testing.T) {
	t.Parallel()
	d := &fakeDoer{t: t, replies: []reply{{status: 429, header: map[string]string{"Retry-After": "1"}}}}
	c, _ := newTestClient(d)
	_, err := c.Do(context.Background(), Request{
		Method: "POST", Path: "/u", Encoding: EncodingMultipart, Write: true,
		File: &FilePart{Name: "a", Reader: io.MultiReader(strings.NewReader("x")), Size: 1},
	})
	_ = asCLIError(t, err, clierr.RateLimited)
}

func TestRateLimitSeekableFileResentWhole(t *testing.T) {
	t.Parallel()
	d := &fakeDoer{t: t, replies: []reply{{status: 429, header: map[string]string{"Retry-After": "0"}}, ok(`{}`)}}
	c, _ := newTestClient(d)
	f := strings.NewReader("..DATA")
	_, _ = f.Seek(2, io.SeekStart)
	_, err := c.Do(context.Background(), Request{
		Method: "POST", Path: "/u", Encoding: EncodingMultipart, Auth: AuthNone, Write: true,
		File: &FilePart{Name: "a", Reader: f, Size: 4},
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(d.calls[0].body) != string(d.calls[1].body) || !strings.Contains(string(d.calls[1].body), "\r\n\r\nDATA\r\n") {
		t.Errorf("bodies differ:\n%q\n%q", d.calls[0].body, d.calls[1].body)
	}
}

func TestRateLimitSleepCancelled(t *testing.T) {
	t.Parallel()
	d := &fakeDoer{t: t, replies: []reply{{status: 429, header: map[string]string{"Retry-After": "5"}}}}
	c, _ := newTestClient(d)
	ctx, cancel := context.WithCancel(context.Background())
	c.Sleep = func(ctx context.Context, _ time.Duration) error {
		cancel()
		return ctx.Err()
	}
	_, err := c.Do(ctx, Request{Method: "GET", Path: "/x"})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
	var e *clierr.Error
	if errors.As(err, &e) {
		t.Errorf("cancellation returned as %s", e.Code)
	}
}

func TestRetryWait(t *testing.T) {
	t.Parallel()
	date := func(d time.Duration) string { return fixedNow.Add(d).UTC().Format(http.TimeFormat) }
	tests := []struct {
		header map[string]string
		want   int
		ok     bool
	}{
		{map[string]string{"Retry-After": "30"}, 30, true},
		{map[string]string{"Retry-After": " 0 "}, 0, true},
		{map[string]string{"Retry-After": date(90 * time.Second)}, 90, true},
		{map[string]string{"Retry-After": date(-time.Hour)}, 0, true},
		{map[string]string{"Retry-After": "-3"}, 0, false},
		{map[string]string{"Retry-After": "soon"}, 0, false},
		{map[string]string{"X-FeatureRateLimit-Reset": date(45 * time.Second)}, 45, true},
		{map[string]string{"Retry-After": "5", "X-FeatureRateLimit-Reset": date(45 * time.Second)}, 5, true},
		{map[string]string{"Retry-After": "junk", "X-FeatureRateLimit-Reset": date(45 * time.Second)}, 45, true},
		{map[string]string{"X-FeatureRateLimit-Reset": "12345"}, 0, false},
		{nil, 0, false},
	}
	for _, tt := range tests {
		h := http.Header{}
		for k, v := range tt.header {
			h.Set(k, v)
		}
		got, ok := retryWait(h, fixedNow)
		if got != tt.want || ok != tt.ok {
			t.Errorf("retryWait(%v) = %d, %v; want %d, %v", tt.header, got, ok, tt.want, tt.ok)
		}
	}
}

func TestTransportFailureRetry(t *testing.T) {
	t.Parallel()
	boom := errors.New("connection refused")
	tests := []struct {
		name      string
		req       Request
		replies   []reply
		wantCalls int
		wantErr   bool
	}{
		{"read retried once", Request{Method: "GET", Path: "/x", Idempotent: true}, []reply{{err: boom}, ok(`{}`)}, 2, false},
		{"read fails twice", Request{Method: "GET", Path: "/x", Idempotent: true}, []reply{{err: boom}, {err: boom}}, 2, true},
		{"not idempotent", Request{Method: "GET", Path: "/x"}, []reply{{err: boom}}, 1, true},
		{"write never retried", Request{Method: "POST", Path: "/x", Write: true, Idempotent: true}, []reply{{err: boom}}, 1, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := &fakeDoer{t: t, replies: tt.replies}
			c, _ := newTestClient(d)
			_, err := c.Do(context.Background(), tt.req)
			if len(d.calls) != tt.wantCalls {
				t.Errorf("%d calls, want %d", len(d.calls), tt.wantCalls)
			}
			if tt.wantErr {
				e := asCLIError(t, err, clierr.Network)
				if e.Fix != "Check the network connection and any HTTPS_PROXY setting, then run the same command." ||
					e.Message != "Could not reach "+testHost+"." {
					t.Errorf("error %q / %q", e.Message, e.Fix)
				}
			} else if err != nil {
				t.Error(err)
			}
		})
	}
}

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

func TestNetTimeoutIsTimeout(t *testing.T) {
	t.Parallel()
	d := &fakeDoer{t: t, replies: []reply{{err: &url.Error{Op: "Get", URL: "x", Err: timeoutErr{}}}}}
	c, _ := newTestClient(d)
	_, err := c.Do(context.Background(), Request{Method: "GET", Path: "/x", Idempotent: true})
	e := asCLIError(t, err, clierr.Timeout)
	if !strings.Contains(e.Fix, "--timeout <seconds>") || e.Message != "The request did not finish within 60 seconds." {
		t.Errorf("error %q / %q", e.Message, e.Fix)
	}
	if len(d.calls) != 1 {
		t.Errorf("timeout retried: %d calls", len(d.calls))
	}
}

func TestDryRun(t *testing.T) {
	t.Parallel()
	c, _ := newTestClient(failDoer{t})
	c.DryRun = true
	resp, err := c.Do(context.Background(), Request{
		Method: "POST", Path: "/v1_1/democloud/image/upload", Encoding: EncodingMultipart, Auth: AuthSigned, Write: true,
		Query: []Pair{{Key: "q", Value: "1"}},
		Body:  []Pair{{Key: "public_id", Value: "sample"}, {Key: "tags", Value: []string{"a", "b"}}, {Key: "overwrite", Value: false}},
		File:  &FilePart{Name: "cat.jpg", Reader: strings.NewReader("DATA"), Size: 4},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"method":"POST","url":"` + testHost + `/v1_1/democloud/image/upload?q=1",` +
		`"headers":{"User-Agent":"` + testUA + `","X-Cld-Agent-Referral":"surface=\"claude-code\"","Content-Type":"multipart/form-data"},` +
		`"query":{"q":"1"},` +
		`"body":{"public_id":"sample","tags":["a","b"],"overwrite":"0","timestamp":"1700000000","signature":"****","api_key":"` + testKey + `","file":"cat.jpg (4 bytes)"}}`
	if !resp.DryRun || string(resp.Body) != want {
		t.Errorf("dry run\n got %s\nwant %s", resp.Body, want)
	}
	assertNoSecret(t, string(resp.Body))
}

func TestDryRunBasicAndJSON(t *testing.T) {
	t.Parallel()
	c, _ := newTestClient(failDoer{t})
	c.DryRun = true
	c.Referral = ""
	resp, err := c.Do(context.Background(), Request{
		Method: "delete", Path: "/v1_1/democloud/resources/image/upload", Encoding: EncodingJSON, Write: true,
		Body: []Pair{{Key: "public_ids", Value: []string{"a"}}}, Headers: []Pair{{Key: "X-Extra", Value: "1"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"method":"DELETE","url":"` + testHost + `/v1_1/democloud/resources/image/upload",` +
		`"headers":{"User-Agent":"` + testUA + `","Content-Type":"application/json","Authorization":"Basic ****","X-Extra":"1"},` +
		`"query":{},"body":{"public_ids":["a"]}}`
	if string(resp.Body) != want {
		t.Errorf("dry run\n got %s\nwant %s", resp.Body, want)
	}
	assertNoSecret(t, string(resp.Body))

	resp, err = c.Do(context.Background(), Request{Method: "POST", Path: "/x", Write: true})
	if err != nil || !strings.HasSuffix(string(resp.Body), `"query":{},"body":null}`) {
		t.Errorf("no body: %s, %v", resp.Body, err)
	}
}

func TestDryRunReadIsSent(t *testing.T) {
	t.Parallel()
	d := &fakeDoer{t: t, replies: []reply{ok(`{"x":1}`)}}
	c, _ := newTestClient(d)
	c.DryRun = true
	resp, err := c.Do(context.Background(), Request{Method: "GET", Path: "/x"})
	if err != nil || resp.DryRun || string(resp.Body) != `{"x":1}` || len(d.calls) != 1 {
		t.Errorf("resp %+v, %v", resp, err)
	}
}

func TestPathEscape(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in   string
		keep bool
		want string
	}{
		{"folder/my image", true, "folder/my%20image"},
		{"folder/my image", false, "folder%2Fmy%20image"},
		{"a?b#c%", true, "a%3Fb%23c%25"},
		{"café", false, "caf%C3%A9"},
		{"", true, ""},
	}
	for _, tt := range tests {
		if got := PathEscape(tt.in, tt.keep); got != tt.want {
			t.Errorf("PathEscape(%q, %v) = %q, want %q", tt.in, tt.keep, got, tt.want)
		}
	}
}

func TestNoSender(t *testing.T) {
	t.Parallel()
	c, _ := newTestClient(nil)
	c.HTTP = nil
	_, err := c.Do(context.Background(), Request{Method: "GET", Path: "/x"})
	_ = asCLIError(t, err, clierr.Internal)
}

func TestEmptyHostUsesDefault(t *testing.T) {
	t.Parallel()
	d := &fakeDoer{t: t, replies: []reply{ok(`{}`)}}
	c, _ := newTestClient(d)
	c.Creds.APIHost = ""
	if _, err := c.Do(context.Background(), Request{Method: "GET", Path: "v1_1/democloud/ping"}); err != nil {
		t.Fatal(err)
	}
	if d.calls[0].url != config.DefaultAPIHost+"/v1_1/democloud/ping" {
		t.Errorf("url %s", d.calls[0].url)
	}
}

// A request marked Once is sent once: a rate-limit answer is RATE_LIMITED at once, whatever
// Retry-After and MaxWait allow, and a transport failure is not followed by a resend.
func TestOnceIsSentOnce(t *testing.T) {
	t.Parallel()
	for _, r := range []reply{
		{status: 429, header: map[string]string{"Retry-After": "0"}},
		{status: 420, header: map[string]string{"Retry-After": "1"}},
	} {
		d := &fakeDoer{t: t, replies: []reply{r}}
		c, sl := newTestClient(d)
		_, err := c.Do(context.Background(), Request{Method: "POST", Path: "/x", Encoding: EncodingJSON, Auth: AuthNone, Write: true, Once: true})
		_ = asCLIError(t, err, clierr.RateLimited)
		if len(sl.waits) != 0 || len(d.calls) != 1 {
			t.Errorf("waits %v, %d calls", sl.waits, len(d.calls))
		}
	}
	d := &fakeDoer{t: t, replies: []reply{{err: errors.New("reset")}}}
	c, _ := newTestClient(d)
	_, err := c.Do(context.Background(), Request{Method: "POST", Path: "/x", Encoding: EncodingJSON, Auth: AuthNone, Write: true, Idempotent: true, Once: true})
	_ = asCLIError(t, err, clierr.Network)
	if len(d.calls) != 1 || d.calls[0].header.Get("Authorization") != "" {
		t.Errorf("%d calls, Authorization %q", len(d.calls), d.calls[0].header.Get("Authorization"))
	}
}
