package signin_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/signin"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/signin/signintest"
)

// RFC 7636, appendix B.
func TestChallenge(t *testing.T) {
	t.Parallel()
	if got := signin.Challenge("dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"); got != "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM" {
		t.Errorf("challenge %q", got)
	}
	v1, _ := signin.NewVerifier()
	v2, _ := signin.NewVerifier()
	s, _ := signin.NewState()
	if len(v1) != 43 || v1 == v2 || len(s) < 32 || strings.ContainsAny(v1+s, "+/=") {
		t.Errorf("verifier %d, state %d", len(v1), len(s))
	}
}

func jwt(payload string) string {
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"RS256"}`)) + "." + enc([]byte(payload)) + "." + enc([]byte("sig"))
}

func TestReadClaims(t *testing.T) {
	t.Parallel()
	c, ok := signin.ReadClaims(jwt(`{"exp":1800000000,"iat":1799999700,"scp":["openid","upload"],"ext":{"account_id":"acct-1","user_id":42}}`))
	if !ok || c.Expires.Unix() != 1800000000 || c.IssuedAt.Unix() != 1799999700 || c.AccountID != "acct-1" || c.UserID != "42" || c.Scopes != "openid upload" {
		t.Errorf("claims %+v %v", c, ok)
	}
	c, ok = signin.ReadClaims(jwt(`{"scp":"a b"}`))
	if !ok || c.Scopes != "a b" || !c.Expires.IsZero() || c.AccountID != "" {
		t.Errorf("claims %+v", c)
	}
	for _, bad := range []string{"", "opaque-token", "a.b", "a.!!!.c", jwt(`not json`)} {
		if _, ok := signin.ReadClaims(bad); ok {
			t.Errorf("%q read as a JWT", bad)
		}
	}
}

func TestIssuer(t *testing.T) {
	t.Parallel()
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == signin.HostEnv {
				return v
			}
			return ""
		}
	}
	for v, want := range map[string]string{
		"":                                 signin.DefaultIssuer,
		"https://oauth-eu.cloudinary.com/": "https://oauth-eu.cloudinary.com",
		"http://127.0.0.1:8080":            "http://127.0.0.1:8080",
		"http://localhost:1":               "http://localhost:1",
		"http://[::1]:9":                   "http://[::1]:9",
	} {
		if got, err := signin.Issuer(env(v)); err != nil || got != want {
			t.Errorf("%q: %q %v", v, got, err)
		}
	}
	for _, v := range []string{"http://oauth.cloudinary.com", "https://evil.example", "https://cloudinary.com.evil.example",
		"https://res.cloudinary.com", "https://api.cloudinary.com", "https://cloudinary.com", "https://oauth.cloudinary.com:8443",
		"https://oauth-e1.cloudinary.com", "https://oauth-.cloudinary.com", "https://x.oauth.cloudinary.com",
		"https://user:pw@oauth.cloudinary.com", "https://oauth.cloudinary.com/x", "https://oauth.cloudinary.com?a=b", "file:///x", "http://10.0.0.1"} {
		if _, err := signin.Issuer(env(v)); err == nil {
			t.Errorf("%q accepted", v)
		}
	}
}

// The built-in client is Cloudinary's official one; CLOUDINARY_OAUTH_CLIENT_ID overrides it
// with any client.
func TestClientID(t *testing.T) {
	t.Parallel()
	if signin.OfficialClientID != "0a58d3df-8fd6-4742-9a80-066dd1e437d9" || signin.DefaultClientID != signin.OfficialClientID {
		t.Errorf("official %q, default %q", signin.OfficialClientID, signin.DefaultClientID)
	}
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == signin.ClientIDEnv {
				return v
			}
			return ""
		}
	}
	for v, want := range map[string]string{
		"": signin.OfficialClientID, "  ": signin.OfficialClientID,
		"11111111-2222-4333-8444-555555555555": "11111111-2222-4333-8444-555555555555", " other ": "other",
	} {
		if got := signin.ClientID(env(v)); got != want {
			t.Errorf("%q: %q, want %q", v, got, want)
		}
	}
	if got := signin.ClientID(nil); got != signin.OfficialClientID {
		t.Errorf("nil getenv: %q", got)
	}
}

func TestPort(t *testing.T) {
	t.Parallel()
	get := func(v string) func(string) string { return func(string) string { return v } }
	if p, err := signin.Port(get("")); err != nil || p != signin.DefaultPort {
		t.Errorf("default %d %v", p, err)
	}
	if p, err := signin.Port(get("0")); err != nil || p != 0 {
		t.Errorf("0: %d %v", p, err)
	}
	for _, bad := range []string{"x", "-1", "70000"} {
		if _, err := signin.Port(get(bad)); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// The listener: 127.0.0.1 only, one callback, other paths 404, the sign-in page's error and a
// wrong state are typed errors, and no answer is TIMEOUT.
func TestListener(t *testing.T) {
	t.Parallel()
	wait := func(state string, d time.Duration, visit func(redirect string)) (string, error) {
		ln, err := signin.Listen(0)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(ln.Redirect(), "http://127.0.0.1:") || !strings.HasSuffix(ln.Redirect(), "/callback") {
			t.Errorf("redirect %q", ln.Redirect())
		}
		if visit != nil {
			go visit(ln.Redirect())
		}
		var declared []string
		code, err := ln.Wait(context.Background(), state, d, func(s string) { declared = append(declared, s) })
		if code != "" && (len(declared) != 1 || declared[0] != code) {
			t.Errorf("code not declared: %v", declared)
		}
		return code, err
	}
	get := func(u string) int {
		resp, err := sealed.Get(u) //nolint:noctx // loopback test
		if err != nil {
			return 0
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	code, err := wait("s-123", time.Minute, func(r string) {
		base := strings.TrimSuffix(r, "/callback")
		if got := get(base + "/favicon.ico"); got != http.StatusNotFound {
			t.Errorf("other path answered %d", got)
		}
		get(r + "?code=the-code-12345&state=s-123")
	})
	if err != nil || code != "the-code-12345" {
		t.Errorf("good callback: %q %v", code, err)
	}
	_, err = wait("s-123", time.Minute, func(r string) { get(r + "?state=s-123&error=access_denied") })
	wantCode(t, err, clierr.AuthInvalid, "access_denied")
	_, err = wait("s-123", time.Minute, func(r string) { get(r + "?code=c&state=other") })
	wantCode(t, err, clierr.AuthInvalid, "state")
	// A forged callback with an error and another state is refused for its state.
	_, err = wait("s-123", time.Minute, func(r string) { get(r + "?state=other&error=access_denied") })
	wantCode(t, err, clierr.AuthInvalid, "state")
	_, err = wait("s-123", 10*time.Millisecond, nil)
	wantCode(t, err, clierr.Timeout, "--wait")
}

func TestListenPortTaken(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	_, err = signin.Listen(ln.Addr().(*net.TCPAddr).Port)
	wantCode(t, err, clierr.Conflict, strconv.Itoa(ln.Addr().(*net.TCPAddr).Port))
}

func wantCode(t *testing.T, err error, code clierr.Code, in string) {
	t.Helper()
	var ce *clierr.Error
	if !errors.As(err, &ce) || ce.Code != code || !strings.Contains(ce.Message+ce.Fix, in) {
		t.Errorf("error %v, want %s mentioning %q", err, code, in)
	}
}

// The OAuth calls against the stand-in: cld's User-Agent, the bot filter's 403 as its own
// NETWORK error, a dead refresh token as AUTH_INVALID that is ErrDeadGrant, and every token
// declared before it is returned.
func TestClient(t *testing.T) {
	t.Parallel()
	srv := signintest.New(t)
	var declared []string
	c := &signin.Client{Issuer: srv.URL, ClientID: signintest.ClientID, UserAgent: "CloudinaryCLI/test", HTTP: sealed,
		Declare: func(s string) { declared = append(declared, s) }}
	_, refresh := srv.Issue()
	g, err := c.Refresh(context.Background(), refresh)
	if err != nil || g.Access == "" || g.Refresh == "" || g.Refresh == refresh || g.ExpiresIn != 300 {
		t.Fatalf("refresh: %+v %v", g, err)
	}
	if len(declared) < 2 {
		t.Errorf("tokens not declared: %d", len(declared))
	}
	_, err = c.Refresh(context.Background(), refresh)
	wantCode(t, err, clierr.AuthInvalid, "cld login")
	if !errors.Is(err, signin.ErrDeadGrant) || srv.Reused() != 1 {
		t.Errorf("reuse: %v, reused %d", err, srv.Reused())
	}
	if err := c.Revoke(context.Background(), g.Refresh); err != nil || srv.Live(g.Refresh) {
		t.Errorf("revoke: %v", err)
	}
	srv.BotFilter = true
	_, err = c.Refresh(context.Background(), refresh)
	wantCode(t, err, clierr.Network, "bot filter")
	srv.BotFilter = false
	c.UserAgent = "Go-http-client/1.1"
	_, err = c.Refresh(context.Background(), refresh)
	wantCode(t, err, clierr.Network, "bot filter")
	for _, ua := range srv.UserAgents()[:2] {
		if ua != "CloudinaryCLI/test" {
			t.Errorf("User-Agent %q", ua)
		}
	}
	if signin.IsBotFilter(403, []byte(`{"error":"forbidden"}`)) || !signin.IsBotFilter(403, []byte(`{"cloudflare_error": true}`)) {
		t.Error("IsBotFilter")
	}
	// Unreachable: NETWORK naming the server, never the token.
	c = &signin.Client{Issuer: "http://127.0.0.1:1", ClientID: "x", UserAgent: "u", HTTP: sealed}
	_, err = c.Refresh(context.Background(), "secret-refresh-token-1")
	wantCode(t, err, clierr.Network, "127.0.0.1:1")
	if strings.Contains(err.Error(), "secret-refresh-token-1") {
		t.Error("the token is in the error")
	}
	addr := (&signin.Client{Issuer: "https://oauth.cloudinary.com", ClientID: "cid"}).AuthURL("http://127.0.0.1:49421/callback", "st", "ch")
	for _, want := range []string{"https://oauth.cloudinary.com/oauth2/auth?", "client_id=cid", "code_challenge=ch", "code_challenge_method=S256",
		"redirect_uri=http%3A%2F%2F127.0.0.1%3A49421%2Fcallback", "response_type=code", "scope=openid+offline_access+asset_management+upload", "state=st"} {
		if !strings.Contains(addr, want) {
			t.Errorf("address %q lacks %q", addr, want)
		}
	}
}

// The keychain entry holds both tokens when they fit, and only the refresh token when not.
func TestKeychainValue(t *testing.T) {
	t.Parallel()
	refresh := "ory_rt_" + strings.Repeat("r", 87) // about 94 characters, as the real one
	for _, n := range []int{800, 2000} {
		v, kept := signin.KeychainValue(config.TokenPair{Access: strings.Repeat("a", n), Refresh: refresh})
		var pair config.TokenPair
		_ = json.Unmarshal([]byte(v), &pair)
		if want := n == 800; kept != want || (pair.Access != "") != want || pair.Refresh != refresh || len(v) > keychain.MaxSecretBytes {
			t.Errorf("access %d bytes: kept %v, entry %d bytes", n, kept, len(v))
		}
	}
}

func TestAllowedGateway(t *testing.T) {
	t.Parallel()
	for _, h := range []string{signin.DefaultGateway, signin.DefaultGateway + "/", "https://api-gateway-production.cloudinary.app:443", "http://127.0.0.1:9", "https://localhost:1"} {
		if !signin.AllowedGateway(h) {
			t.Errorf("%q refused", h)
		}
	}
	for _, h := range []string{"http://api-gateway-production.cloudinary.app", "https://api-gateway-other.cloudinary.app", "https://evil.example",
		"https://api-gateway-production.cloudinary.app/x", "https://u:p@api-gateway-production.cloudinary.app", "https://api.cloudinary.com", "http://10.0.0.1"} {
		if signin.AllowedGateway(h) {
			t.Errorf("%q allowed", h)
		}
	}
}

// The lister: undeclared and missing fields are fine; with a hint, a 400 asking for a cloud is
// retried once with it in the header; a host outside the allow-list is never sent anything.
func TestGatewayLister(t *testing.T) {
	t.Parallel()
	srv := signintest.New(t)
	gw := signintest.NewGateway(t, srv)
	gw.Customers = []map[string]any{{"cloud_name": "demo", "unknown": []int{1}}, signintest.Customer("two", "Two", "active")}
	access, _ := srv.Issue()
	l := &signin.GatewayLister{Host: gw.URL, HTTP: sealed, UserAgent: "CloudinaryCLI/test"}
	got, err := l.List(context.Background(), access, "")
	if err != nil || len(got.Environments) != 2 || got.Environments[0].CloudName != "demo" || got.Environments[1].AccountID != signintest.AccountID || got.Incomplete {
		t.Fatalf("list: %+v %v", got, err)
	}
	gw.Mode = "needs-cloud"
	if _, err := l.List(context.Background(), access, ""); err == nil {
		t.Error("needs-cloud with no hint succeeded")
	}
	got, err = l.List(context.Background(), access, "demo")
	reqs := gw.Requests()
	if err != nil || len(got.Environments) != 2 || reqs[len(reqs)-1].CloudHeader != "demo" || reqs[len(reqs)-2].CloudHeader != "" {
		t.Errorf("hint retry: %v %+v", err, reqs)
	}
	before := len(gw.Requests())
	c := &countingDoer{}
	bad := &signin.GatewayLister{Host: "https://evil.example", HTTP: c, UserAgent: "u"}
	if _, err := bad.List(context.Background(), access, ""); err == nil || c.n.Load() != 0 || len(gw.Requests()) != before {
		t.Errorf("sent to a disallowed gateway: %v", err)
	}
	gw.Mode = "500"
	l.Mask = func(s string) string { return strings.ReplaceAll(s, access, "****") }
	_, err = l.List(context.Background(), access, "")
	if err == nil || strings.Contains(err.Error(), access[:20]) {
		t.Errorf("500: %v", err)
	}
}

// One element of data that is not an object is left out and counted; the rest is read.
func TestGatewayListerSkipsNonObjects(t *testing.T) {
	t.Parallel()
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"cloud_name":"demo"},"junk",7,null,{"cloud_name":"two"}],"meta":{"current_page":1,"next_page":null}}`))
	}))
	defer gw.Close()
	l := &signin.GatewayLister{Host: gw.URL, HTTP: &http.Client{Transport: signintest.LoopbackOnly{}}, UserAgent: "CloudinaryCLI/test"}
	got, err := l.List(context.Background(), "token-0000000000", "")
	if err != nil || len(got.Environments) != 2 || got.Skipped != 3 {
		t.Errorf("%+v %v", got, err)
	}
}

// sealed is these tests' HTTP client: loopback only, failing closed.
var sealed = &http.Client{Transport: signintest.LoopbackOnly{}}

// A refusal from the authorization server or the gateway keeps the X-Request-Id it carries, and
// only in the accepted form; a refused refresh keeps it through ErrDeadGrant.
func TestRefusalsKeepRequestID(t *testing.T) {
	t.Parallel()
	const id = "0123456789abcdef0123456789abcdef"
	serve := func(status int, reqID, body string) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if reqID != "" {
				w.Header().Set("x-request-id", reqID)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	requestID := func(err error) string {
		t.Helper()
		var e *clierr.Error
		if !errors.As(err, &e) {
			t.Fatalf("error %v", err)
		}
		return e.RequestID
	}
	for _, tc := range []struct {
		name, reqID, body, want string
		status                  int
	}{
		{"oauth 500", id, `{}`, id, 500},
		{"oauth dead grant", id, `{"error":"invalid_grant"}`, id, 400},
		{"oauth 403 other", id, `{"error":"access_denied"}`, id, 403},
		{"oauth no header", "", `{}`, "", 500},
		{"oauth bad value", "a b", `{}`, "", 500},
	} {
		srv := serve(tc.status, tc.reqID, tc.body)
		c := &signin.Client{Issuer: srv.URL, ClientID: "x", UserAgent: "CloudinaryCLI/test", HTTP: sealed}
		_, err := c.Refresh(context.Background(), "refresh-token-0000")
		if got := requestID(err); got != tc.want {
			t.Errorf("%s: RequestID %q, want %q", tc.name, got, tc.want)
		}
	}
	for _, tc := range []struct {
		name, reqID, want string
		status            int
	}{
		{"gateway 500", id, id, 500},
		{"gateway 401", id, id, 401},
		{"gateway escape", "id\x1b[0m", "", 500},
	} {
		srv := serve(tc.status, tc.reqID, `{"error":{"message":"no"}}`)
		l := &signin.GatewayLister{Host: srv.URL, HTTP: sealed, UserAgent: "CloudinaryCLI/test"}
		_, err := l.List(context.Background(), "token-0000000000", "")
		if got := requestID(err); got != tc.want {
			t.Errorf("%s: RequestID %q, want %q", tc.name, got, tc.want)
		}
	}
}
