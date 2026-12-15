// Package signintest is a stand-in for the authorization server and the API that cld signs in
// to, for tests only: one HTTP server on the loopback address with the authorization, token and
// revocation endpoints (authorization code with PKCE, single-use rotating refresh tokens) and an
// API that checks the bearer token and answers "account cloud mismatch" for a cloud outside the
// account. It never contacts the real service. Every token it issues is a dummy JWT.
package signintest

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// Defaults of a new Server.
const (
	ClientID  = "cld-test-client"
	AccountID = "acct-1234abcd"
	UserID    = "user-5678"
	TTL       = 300 * time.Second
)

// APIRequest is one request the stand-in API received.
type APIRequest struct {
	Method, Path, Authorization string
}

// Server is the stand-in. Set its fields before the first request; read the counters with its
// methods.
type Server struct {
	*httptest.Server

	mu sync.Mutex
	// Account, User and ClientID are what tokens are issued for, and the client accepted.
	Account, User, ClientIDWant string
	// Clouds are the clouds of the account; any other is "account cloud mismatch".
	Clouds map[string]bool
	// TTL is the access token's lifetime.
	TTL time.Duration
	// Now is the server's clock; nil is time.Now.
	Now func() time.Time
	// BotFilter answers the token endpoint 403 with the bot filter's JSON.
	BotFilter bool
	// EchoOnRefresh answers a refresh 400 with the refresh token echoed in the description.
	EchoOnRefresh bool
	// DenyAuth makes the authorization endpoint redirect with error=access_denied.
	DenyAuth bool
	// FailRevoke answers revocation 503.
	FailRevoke bool
	// BigAccess pads access tokens past 2,048 bytes.
	BigAccess bool
	// Gate, when set, is waited on by the token endpoint before it answers a refresh.
	Gate chan struct{}
	// ExchangeGate, when set, is waited on before it answers a code exchange.
	ExchangeGate chan struct{}
	// OnToken, when set, is called with the grant type as each token request arrives, before
	// any gate: a test learns that a request was sent.
	OnToken func(grantType string)
	// IssuedAgo backdates the iat claim of the tokens issued from now on.
	IssuedAgo time.Duration

	seq        int
	codes      map[string]codeGrant
	live       map[string]bool // refresh tokens not yet used
	spent      map[string]bool
	access     map[string]time.Time
	refreshes  int
	reused     int
	revoked    []string
	userAgents []string
	api        []APIRequest
}

type codeGrant struct{ challenge, redirect string }

// New starts a stand-in on 127.0.0.1, closed when the test ends.
func New(t testing.TB) *Server {
	s := &Server{Account: AccountID, User: UserID, ClientIDWant: ClientID, Clouds: map[string]bool{"demo": true},
		TTL: TTL, codes: map[string]codeGrant{}, live: map[string]bool{}, spent: map[string]bool{}, access: map[string]time.Time{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth2/auth", s.auth)
	mux.HandleFunc("/oauth2/token", s.token)
	mux.HandleFunc("/oauth2/revoke", s.revoke)
	mux.HandleFunc("/v1_1/", s.apiCall)
	s.Server = httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func b64(v any) string {
	b, _ := json.Marshal(v)
	return base64.RawURLEncoding.EncodeToString(b)
}

// jwt is a dummy access token for the account, expiring at exp.
func (s *Server) jwt(exp time.Time) string {
	s.seq++
	claims := map[string]any{
		"iss": s.URL, "aud": []string{s.ClientIDWant}, "exp": exp.Unix(), "iat": s.now().Add(-s.IssuedAgo).Unix(),
		"jti": fmt.Sprintf("jti-%06d-%s", s.seq, strings.Repeat("x", 32)),
		"scp": []string{"openid", "offline_access", "asset_management", "upload"},
		"ext": map[string]any{"account_id": s.Account, "user_id": s.User},
		"sub": s.User, "client_id": s.ClientIDWant,
	}
	if s.BigAccess {
		claims["pad"] = strings.Repeat("p", 2100)
	}
	return b64(map[string]string{"alg": "RS256", "typ": "JWT", "kid": "test"}) + "." + b64(claims) + "." +
		base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat("s", 256)))
}

// issue makes a new token pair; called with mu held.
func (s *Server) issue() map[string]any {
	exp := s.now().Add(s.TTL)
	access := s.jwt(exp)
	s.access[access] = exp
	s.seq++
	refresh := fmt.Sprintf("ory_rt_%06d_%s", s.seq, strings.Repeat("r", 80))
	s.live[refresh] = true
	return map[string]any{"access_token": access, "refresh_token": refresh, "id_token": s.jwt(exp.Add(time.Hour)),
		"expires_in": int(s.TTL / time.Second), "scope": "openid offline_access asset_management upload", "token_type": "bearer"}
}

// Issue returns a fresh pair as if from a sign-in: for tests that seed a stored sign-in.
func (s *Server) Issue() (access, refresh string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g := s.issue()
	return g["access_token"].(string), g["refresh_token"].(string)
}

// IssueExpired returns a pair whose access token has already expired.
func (s *Server) IssueExpired() (access, refresh string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	exp := s.now().Add(-time.Minute)
	access = s.jwt(exp)
	s.access[access] = exp
	s.seq++
	refresh = fmt.Sprintf("ory_rt_%06d_%s", s.seq, strings.Repeat("r", 80))
	s.live[refresh] = true
	return access, refresh
}

// Expire makes the access token tok expired at the server (it then answers 401), whatever its
// claims say.
func (s *Server) Expire(tok string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.access[tok] = s.now().Add(-time.Second)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) auth(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	s.mu.Lock()
	defer s.mu.Unlock()
	redirect := q.Get("redirect_uri")
	u, err := url.Parse(redirect)
	if err != nil || q.Get("client_id") != s.ClientIDWant || q.Get("code_challenge_method") != "S256" ||
		q.Get("response_type") != "code" || q.Get("code_challenge") == "" || u.Hostname() != "127.0.0.1" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	back := url.Values{"state": {q.Get("state")}}
	if s.DenyAuth {
		back.Set("error", "access_denied")
	} else {
		s.seq++
		code := fmt.Sprintf("ory_ac_%06d_%s", s.seq, strings.Repeat("c", 40))
		s.codes[code] = codeGrant{challenge: q.Get("code_challenge"), redirect: redirect}
		back.Set("code", code)
	}
	http.Redirect(w, r, redirect+"?"+back.Encode(), http.StatusFound)
}

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	s.mu.Lock()
	s.userAgents = append(s.userAgents, r.UserAgent())
	bot := s.BotFilter || r.UserAgent() == "" || strings.HasPrefix(r.UserAgent(), "Go-http-client") || strings.HasPrefix(r.UserAgent(), "python")
	gate, xgate, hook := s.Gate, s.ExchangeGate, s.OnToken
	s.mu.Unlock()
	if hook != nil {
		hook(r.Form.Get("grant_type"))
	}
	if bot {
		writeJSON(w, http.StatusForbidden, map[string]any{"cloudflare_error": true, "title": "Access denied", "status": 403})
		return
	}
	if r.Form.Get("grant_type") == "refresh_token" && gate != nil {
		<-gate
	}
	if r.Form.Get("grant_type") == "authorization_code" && xgate != nil {
		<-xgate
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.Form.Get("client_id") != s.ClientIDWant {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client"})
		return
	}
	switch r.Form.Get("grant_type") {
	case "authorization_code":
		code := r.Form.Get("code")
		g, ok := s.codes[code]
		delete(s.codes, code)
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		if !ok || g.redirect != r.Form.Get("redirect_uri") || base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
			return
		}
		writeJSON(w, http.StatusOK, s.issue())
	case "refresh_token":
		rt := r.Form.Get("refresh_token")
		if s.EchoOnRefresh {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request", "error_description": "bad refresh token " + rt})
			return
		}
		if s.spent[rt] {
			s.reused++
		}
		if !s.live[rt] {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": "The refresh token is not valid: " + rt})
			return
		}
		delete(s.live, rt)
		s.spent[rt] = true
		s.refreshes++
		writeJSON(w, http.StatusOK, s.issue())
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported_grant_type"})
	}
}

func (s *Server) revoke(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.FailRevoke {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "temporarily_unavailable"})
		return
	}
	if r.Form.Get("client_id") != s.ClientIDWant {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client"})
		return
	}
	tok := r.Form.Get("token")
	s.revoked = append(s.revoked, tok)
	delete(s.live, tok)
	w.WriteHeader(http.StatusOK)
}

// apiCall is the stand-in API: /v1_1/<cloud>/... with a bearer token.
func (s *Server) apiCall(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	authz := r.Header.Get("Authorization")
	s.api = append(s.api, APIRequest{Method: r.Method, Path: r.URL.Path, Authorization: authz})
	tok, ok := strings.CutPrefix(authz, "Bearer ")
	exp, known := s.access[tok]
	if !ok || !known || !s.now().Before(exp) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": map[string]string{"message": "Invalid token"}})
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/v1_1/"), "/")
	if !s.Clouds[parts[0]] {
		w.Header().Set("X-Cld-Error", "account cloud mismatch")
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": map[string]string{"message": "account cloud mismatch"}})
		return
	}
	switch {
	case strings.HasSuffix(r.URL.Path, "/ping"):
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	case strings.HasSuffix(r.URL.Path, "/usage"):
		writeJSON(w, http.StatusOK, map[string]any{"plan": "Free", "requests": 1})
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/upload"):
		writeJSON(w, http.StatusOK, map[string]any{"public_id": "sample", "version": 1, "resource_type": "image", "type": "upload"})
	default:
		writeJSON(w, http.StatusOK, map[string]any{"resources": []any{}})
	}
}

// Refreshes is how many refreshes succeeded.
func (s *Server) Refreshes() int { s.mu.Lock(); defer s.mu.Unlock(); return s.refreshes }

// Reused is how many refreshes presented a refresh token already spent.
func (s *Server) Reused() int { s.mu.Lock(); defer s.mu.Unlock(); return s.reused }

// Revoked returns the tokens revoked, in order.
func (s *Server) Revoked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.revoked...)
}

// UserAgents returns the User-Agent of each token endpoint call.
func (s *Server) UserAgents() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.userAgents...)
}

// APIRequests returns the API requests received.
func (s *Server) APIRequests() []APIRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]APIRequest(nil), s.api...)
}

// Live reports whether refresh is a refresh token the server still accepts.
func (s *Server) Live(refresh string) bool { s.mu.Lock(); defer s.mu.Unlock(); return s.live[refresh] }

// Browser returns a function that acts as a person approving in a browser: it opens the
// sign-in address, follows the redirect to the loopback callback and reads the page.
func Browser() func(string) error {
	return func(addr string) error {
		c := &http.Client{Transport: LoopbackOnly{}} // a test's browser: loopback only, fails closed
		resp, err := c.Get(addr)                     //nolint:noctx // a test's browser
		if err != nil {
			return err
		}
		return resp.Body.Close()
	}
}
