package transport

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// bearerStub is a sign-in's token source: tok-0, then tok-1 after a refresh. refreshErr, when
// set, is what Refresh returns.
type bearerStub struct {
	n, tokens  int
	refreshed  []string
	refreshErr error
}

func (b *bearerStub) Token(context.Context) (string, error) {
	b.tokens++
	return "tok-" + string(rune('0'+b.n)), nil
}

func (b *bearerStub) Refresh(_ context.Context, rejected string) (string, error) {
	b.refreshed = append(b.refreshed, rejected)
	if b.refreshErr != nil {
		return "", b.refreshErr
	}
	b.n++
	return "tok-" + string(rune('0'+b.n)), nil
}

func bearerClient(t *testing.T, replies ...reply) (*Client, *fakeDoer, *bearerStub) {
	d := &fakeDoer{t: t, replies: replies}
	c, _ := newTestClient(d)
	c.Creds.APIKey, c.Creds.APISecret, c.Creds.APIHost = "", "", "http://127.0.0.1:9"
	b := &bearerStub{}
	c.Bearer = b
	return c, d, b
}

// A signed request with a token carries Authorization: Bearer and no signature, api_key or
// timestamp; an Admin request carries no basic auth.
func TestBearerReplacesKeyAndSignature(t *testing.T) {
	c, d, _ := bearerClient(t, ok(`{}`), ok(`{}`))
	if _, err := c.Do(context.Background(), Request{Method: "POST", Path: "/v1_1/demo/image/upload", Auth: AuthSigned,
		Encoding: EncodingForm, Body: []Pair{{Key: "public_id", Value: "x"}}, Write: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Do(context.Background(), Request{Method: "GET", Path: "/v1_1/demo/ping", Auth: AuthBasic}); err != nil {
		t.Fatal(err)
	}
	for _, call := range d.calls {
		if got := call.header.Get("Authorization"); got != "Bearer tok-0" {
			t.Errorf("Authorization %q", got)
		}
	}
	if body := string(d.calls[0].body); body != "public_id=x" {
		t.Errorf("signed body with a token: %q", body)
	}
}

// AuthNone sends no token.
func TestBearerNotOnUnauthenticated(t *testing.T) {
	c, d, b := bearerClient(t, ok(`{}`))
	if _, err := c.Do(context.Background(), Request{Method: "POST", Path: "/v1_1/demo/image/upload", Auth: AuthNone, Encoding: EncodingForm, Write: true}); err != nil {
		t.Fatal(err)
	}
	if d.calls[0].header.Get("Authorization") != "" || b.tokens != 0 {
		t.Error("a token went with an unauthenticated request")
	}
}

func TestBearerHostAllowed(t *testing.T) {
	for _, h := range []string{"https://api.cloudinary.com", "https://api.cloudinary.com/", "http://127.0.0.1:8080", "https://localhost:1", "http://[::1]:2"} {
		if err := BearerHostAllowed(h); err != nil {
			t.Errorf("%q refused: %v", h, err)
		}
	}
	for _, h := range []string{"https://api-eu.cloudinary.com", "https://evil.example", "http://api.cloudinary.com", "https://api.cloudinary.com.evil.example",
		"http://user:pw@127.0.0.1:1", "http://127.0.0.1:1/x", "http://10.0.0.1"} {
		if err := BearerHostAllowed(h); err == nil {
			t.Errorf("%q allowed", h)
		}
	}
	c, _, b := bearerClient(t)
	c.Creds.APIHost = "https://upload.example.com"
	_, err := c.Do(context.Background(), Request{Method: "GET", Path: "/v1_1/demo/ping", Auth: AuthBasic})
	var ce *clierr.Error
	if !errors.As(err, &ce) || ce.Code != clierr.Usage || b.tokens != 0 {
		t.Errorf("error %v, tokens %d", err, b.tokens)
	}
}

// A 401 refreshes once and sends once more; a second 401 is reported with a fix naming cld
// login; account cloud mismatch never refreshes.
func TestBearer401(t *testing.T) {
	c, d, b := bearerClient(t, reply{status: 401, body: `{"error":{"message":"expired"}}`}, ok(`{"status":"ok"}`))
	if _, err := c.Do(context.Background(), Request{Method: "GET", Path: "/v1_1/demo/ping", Auth: AuthBasic}); err != nil {
		t.Fatal(err)
	}
	if len(b.refreshed) != 1 || b.refreshed[0] != "tok-0" || d.calls[1].header.Get("Authorization") != "Bearer tok-1" {
		t.Errorf("refreshed %v", b.refreshed)
	}

	c, _, b = bearerClient(t, reply{status: 401, body: `{}`}, reply{status: 401, body: `{}`})
	_, err := c.Do(context.Background(), Request{Method: "GET", Path: "/v1_1/demo/ping", Auth: AuthBasic})
	var ce *clierr.Error
	if !errors.As(err, &ce) || ce.Code != clierr.AuthInvalid || !strings.Contains(ce.Fix, "may not accept a sign-in") || len(b.refreshed) != 1 {
		t.Errorf("second 401: %v, refreshed %d", err, len(b.refreshed))
	}

	c, _, b = bearerClient(t, reply{status: 401, header: map[string]string{"X-Cld-Error": "account cloud mismatch"}, body: `{}`})
	_, err = c.Do(context.Background(), Request{Method: "GET", Path: "/v1_1/demo/ping", Auth: AuthBasic})
	if !errors.As(err, &ce) || ce.Code != clierr.Forbidden || !strings.Contains(ce.Message, "democloud") || len(b.refreshed) != 0 {
		t.Errorf("mismatch: %v, refreshed %d", err, len(b.refreshed))
	}

	c, _, b = bearerClient(t, reply{status: 401, body: `{}`})
	b.refreshErr = ErrNoRefresh
	_, err = c.Do(context.Background(), Request{Method: "GET", Path: "/v1_1/demo/ping", Auth: AuthBasic})
	if !errors.As(err, &ce) || ce.Code != clierr.AuthInvalid {
		t.Errorf("no refresh: %v", err)
	}
}

// A dry-run write asks for no token and describes the header as Bearer ****.
func TestBearerDryRun(t *testing.T) {
	c, _, b := bearerClient(t)
	c.HTTP = failDoer{t}
	c.DryRun = true
	resp, err := c.Do(context.Background(), Request{Method: "POST", Path: "/v1_1/demo/image/upload", Auth: AuthSigned, Encoding: EncodingForm, Write: true})
	if err != nil || !strings.Contains(string(resp.Body), `"Authorization":"Bearer ****"`) || b.tokens != 0 {
		t.Errorf("dry run: %s %v, tokens %d", resp.Body, err, b.tokens)
	}
}

// A token the source says was issued moments ago is not refreshed on a 401: the API's refusal
// is reported, not "sign in again".
func TestBearerFreshTokenRefused(t *testing.T) {
	c, d, b := bearerClient(t, reply{status: 401, body: `{"error":{"message":"Not allowed with this token"}}`})
	b.refreshErr = ErrTokenFresh
	_, err := c.Do(context.Background(), Request{Method: "GET", Path: "/v1_1/demo/ping", Auth: AuthBasic})
	var ce *clierr.Error
	if !errors.As(err, &ce) || ce.Code != clierr.AuthInvalid || !strings.Contains(ce.Message, "Not allowed with this token") ||
		strings.Contains(ce.Fix, "cld login") || len(d.calls) != 1 {
		t.Errorf("fresh refusal: %v (fix %q), %d calls", err, ce.Fix, len(d.calls))
	}
}

// A server message is masked before it is shortened, so a cut never leaves part of a secret.
func TestServerMessageMaskedBeforeCut(t *testing.T) {
	token := "eyJhbGciOiJSUzI1NiJ9." + strings.Repeat("Q", 400) + ".sig"
	msg := strings.Repeat("a", 280) + " Bearer " + token
	c, _, _ := bearerClient(t, reply{status: 400, body: `{"error":{"message":"` + msg + `"}}`})
	c.Mask = func(s string) string { return strings.ReplaceAll(s, token, "****") }
	_, err := c.Do(context.Background(), Request{Method: "GET", Path: "/v1_1/demo/ping", Auth: AuthBasic})
	var ce *clierr.Error
	if !errors.As(err, &ce) || strings.Contains(ce.Message, "eyJhbGci") || !strings.Contains(ce.Message, "Bearer ****") {
		t.Errorf("message %q", ce.Message)
	}
}

// api_proxy is used for every request but one to a loopback address.
func TestAPIProxyNotForLoopback(t *testing.T) {
	f, err := ProxyFunc(nil, "http://proxy.example:3128")
	if err != nil {
		t.Fatal(err)
	}
	for host, want := range map[string]bool{"http://127.0.0.1:9/x": false, "https://localhost/x": false, "https://api.cloudinary.com/x": true} {
		req, _ := http.NewRequest("GET", host, nil)
		u, _ := f(req)
		if (u != nil) != want {
			t.Errorf("%s: proxied %v, want %v", host, u != nil, want)
		}
	}
}
