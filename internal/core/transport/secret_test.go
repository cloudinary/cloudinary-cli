package transport

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// A made-up secret body value, such as a webhook signing key a command sends.
const bodySecret = "BoDySeCrEt-xyz_789"

// A signed request with a JSON body is a programming error: the signature would cover booleans
// as 1 and 0 while JSON sends true and false.
func TestSignedJSONRejected(t *testing.T) {
	t.Parallel()
	c, _ := newTestClient(failDoer{t})
	for _, dry := range []bool{false, true} {
		c.DryRun = dry
		resp, err := c.Do(context.Background(), Request{
			Method: "POST", Path: "/x", Encoding: EncodingJSON, Auth: AuthSigned, Write: true,
			Body: []Pair{{Key: "overwrite", Value: true}},
		})
		_ = asCLIError(t, err, clierr.Internal)
		if resp.Body != nil {
			t.Errorf("dry run %v: described %s", dry, resp.Body)
		}
	}
}

// Secret values are shown as **** in every part of a dry-run description and declared to the
// masking writer, but sent unchanged.
func TestSecretPairs(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		req  Request
		want string // the description from "url" on
	}{
		{
			name: "query",
			req: Request{Method: "POST", Path: "/x", Write: true,
				Query: []Pair{{Key: "a", Value: "1"}, {Key: "token", Value: bodySecret, Secret: true}}},
			want: `"url":"` + testHost + `/x?a=1&token=****",` +
				`"headers":{"User-Agent":"` + testUA + `","X-Cld-Agent-Referral":"surface=\"claude-code\"","Authorization":"Basic ****"},` +
				`"query":{"a":"1","token":"****"},"body":null}`,
		},
		{
			name: "form",
			req: Request{Method: "POST", Path: "/x", Write: true, Encoding: EncodingForm,
				Body: []Pair{{Key: "name", Value: "n"}, {Key: "key", Value: bodySecret, Secret: true}}},
			want: `"body":{"name":"n","key":"****"}}`,
		},
		{
			name: "signed multipart",
			req: Request{Method: "POST", Path: "/x", Write: true, Encoding: EncodingMultipart, Auth: AuthSigned,
				Body: []Pair{{Key: "keys", Value: []string{bodySecret, "other"}, Secret: true}}},
			want: `"body":{"keys":"****","timestamp":"1700000000","signature":"****","api_key":"` + testKey + `"}}`,
		},
		{
			name: "JSON from pairs",
			req: Request{Method: "POST", Path: "/x", Write: true, Encoding: EncodingJSON,
				Body: []Pair{{Key: "name", Value: "n"}, {Key: "key", Value: bodySecret, Secret: true}, {Key: "none", Value: nil, Secret: true}}},
			want: `"body":{"name":"n","key":"****","none":null}}`,
		},
		{
			name: "header",
			req: Request{Method: "POST", Path: "/x", Write: true,
				Headers: []Pair{{Key: "X-Token", Value: bodySecret, Secret: true}}},
			want: `"X-Token":"****"},"query":{},"body":null}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			// Dry run: masked, and declared before the description is made.
			c, _ := newTestClient(failDoer{t})
			c.DryRun = true
			var declared []string
			c.DeclareSecret = func(s string) { declared = append(declared, s) }
			resp, err := c.Do(context.Background(), tt.req)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasSuffix(string(resp.Body), tt.want) {
				t.Errorf("dry run\n got %s\nwant suffix %s", resp.Body, tt.want)
			}
			if strings.Contains(string(resp.Body), bodySecret) {
				t.Errorf("secret in the dry run: %s", resp.Body)
			}
			if len(declared) == 0 || declared[0] != bodySecret {
				t.Errorf("declared %q", declared)
			}
			assertNoSecret(t, string(resp.Body))

			// Sent: the value goes out unchanged.
			d := &fakeDoer{t: t, replies: []reply{ok(`{}`)}}
			c, _ = newTestClient(d)
			if _, err := c.Do(context.Background(), tt.req); err != nil {
				t.Fatal(err)
			}
			sent := d.calls[0].url + string(d.calls[0].body) + d.calls[0].header.Get("X-Token")
			if !strings.Contains(sent, bodySecret) {
				t.Errorf("secret not sent: %s", sent)
			}
		})
	}
}

// A list marked Secret declares each item; empty values are not declared.
func TestSecretTexts(t *testing.T) {
	t.Parallel()
	got := secretTexts([]Pair{
		{Key: "a", Value: "plain"},
		{Key: "b", Value: []string{"x1", "", "x2"}, Secret: true},
		{Key: "c", Value: "", Secret: true},
		{Key: "d", Value: nil, Secret: true},
		{Key: "e", Value: 42, Secret: true},
	})
	if strings.Join(got, ",") != "x1,x2,42" {
		t.Errorf("secretTexts = %q", got)
	}
}

// DisplayHost and the transport's own messages drop user information, also from an address
// with no scheme.
func TestDisplayHost(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"https://api.cloudinary.com":             "https://api.cloudinary.com",
		"https://user:pass@api.example.test/v?q": "https://api.example.test/v",
		"user:pass@api.example.test":             "api.example.test",
		"user:pass@api.example.test/path?x=1#f":  "api.example.test/path",
		"user@host:8080":                         "host:8080",
		"api.example.test":                       "api.example.test",
		"api.example.test/a@b":                   "api.example.test/a@b",
		"weird://u:p@h":                          "weird://h",
		"":                                       "",
	} {
		if got := DisplayHost(in); got != want {
			t.Errorf("DisplayHost(%q) = %q, want %q", in, got, want)
		}
	}
	c, _ := newTestClient(nil)
	c.Creds.APIHost = "user:" + testSecret + "@api.example.test"
	if got := c.host(); strings.Contains(got, testSecret) || strings.Contains(got, "user") {
		t.Errorf("host() = %q", got)
	}
}

// The signature of a signed request is declared secret, in a dry run and when sent, and it is
// the value sent.
func TestSignatureDeclaredSecret(t *testing.T) {
	t.Parallel()
	for _, dry := range []bool{true, false} {
		var sent string
		c, _ := newTestClient(doerFunc(func(r *http.Request) (*http.Response, error) {
			_ = r.ParseForm()
			sent = r.PostForm.Get("signature")
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
		}))
		var declared []string
		c.DeclareSecret = func(s string) { declared = append(declared, s) }
		c.DryRun = dry
		_, err := c.Do(context.Background(), Request{Method: "POST", Path: "/x", Write: true, Encoding: EncodingForm,
			Auth: AuthSigned, Body: []Pair{{Key: "public_id", Value: "p"}}})
		if err != nil {
			t.Fatal(err)
		}
		if len(declared) != 1 || len(declared[0]) < 40 || (!dry && declared[0] != sent) {
			t.Errorf("dry run %v: declared %q, sent %q", dry, declared, sent)
		}
	}
}

type doerFunc func(*http.Request) (*http.Response, error)

func (f doerFunc) Do(r *http.Request) (*http.Response, error) { return f(r) }

// The server's message is flattened to one line and cut when it is long; APIMessage keeps it.
func TestServerMessageInErrorMessage(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 400)
	for body, want := range map[string]string{
		`{"error":{"message":"Line one\n  line\ttwo"}}`: "The API rejected the request (HTTP 400): Line one line two.",
		`{"error":{"message":"Ends with a stop."}}`:     "The API rejected the request (HTTP 400): Ends with a stop.",
		`{"error":{"message":"` + long + `"}}`:          "The API rejected the request (HTTP 400): " + long[:300] + "...",
		`{"error":{"message":"   "}}`:                   "The API rejected the request (HTTP 400).",
	} {
		e := (*Client)(nil).errorFromResponse(400, nil, []byte(body), nil)
		if e.Message != want {
			t.Errorf("%.40s: message %q, want %q", body, e.Message, want)
		}
	}
	if e := (*Client)(nil).errorFromResponse(400, nil, []byte(`{"error":{"message":"`+long+`"}}`), nil); e.APIMessage != long {
		t.Error("APIMessage was cut")
	}
}
