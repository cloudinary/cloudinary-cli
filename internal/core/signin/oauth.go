package signin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// The authorization server.
const (
	// DefaultIssuer is the authorization server of the default region.
	DefaultIssuer = "https://oauth.cloudinary.com"
	// Scopes are the scopes cld asks for.
	Scopes = "openid offline_access asset_management upload"
	// ClientIDEnv overrides the client cld signs in with (DefaultClientID).
	ClientIDEnv = "CLOUDINARY_OAUTH_CLIENT_ID"
	// HostEnv points the sign-in at another authorization server: only a loopback stand-in
	// (http://127.0.0.1:<port>) or an https://*.cloudinary.com host is accepted.
	HostEnv = "CLOUDINARY_OAUTH_HOST"
	// PortEnv overrides the loopback redirect's port; 0 is any free port.
	PortEnv = "CLOUDINARY_OAUTH_REDIRECT_PORT"
	// DefaultPort is the loopback redirect's port, as the old CLI uses and the client allows.
	DefaultPort = 49421
	// RequestTimeout limits one call to the authorization server.
	RequestTimeout = 30 * time.Second
	// maxBody is the most of an authorization server's answer read.
	maxBody = 1 << 20
)

// OfficialClientID is Cloudinary's official OAuth client for cld: a
// public client (token authentication "None", so no secret), with the scopes in Scopes and the
// loopback redirects http://127.0.0.1:49421/callback and http://127.0.0.1/callback. Its ID is
// public, not a secret.
const OfficialClientID = "0a58d3df-8fd6-4742-9a80-066dd1e437d9"

// DefaultClientID is the client cld signs in with when CLOUDINARY_OAUTH_CLIENT_ID is unset.
const DefaultClientID = OfficialClientID

// ClientID returns the client for this run: CLOUDINARY_OAUTH_CLIENT_ID when set, else
// DefaultClientID.
func ClientID(getenv func(string) string) string {
	if getenv != nil {
		if v := strings.TrimSpace(getenv(ClientIDEnv)); v != "" {
			return v
		}
	}
	return DefaultClientID
}

// Issuer returns the authorization server for this run: CLOUDINARY_OAUTH_HOST when set, else
// DefaultIssuer. A value that is not an https:// address on cloudinary.com or one of its
// subdomains, nor an http:// or https:// loopback address (the test seam), is USAGE.
func Issuer(getenv func(string) string) (string, error) {
	raw := ""
	if getenv != nil {
		raw = strings.TrimSpace(getenv(HostEnv))
	}
	if raw == "" {
		return DefaultIssuer, nil
	}
	if !AllowedIssuer(raw) {
		e := clierr.New(clierr.Usage, HostEnv+" is not an authorization server cld signs in with.")
		e.Fix = "Unset " + HostEnv + " to sign in at " + DefaultIssuer + "; it accepts only https://oauth.cloudinary.com, https://oauth-<region>.cloudinary.com or a loopback test server such as http://127.0.0.1:8080."
		return "", e
	}
	return strings.TrimRight(raw, "/"), nil
}

// AllowedIssuer reports whether raw may be an authorization server (config.AllowedIssuer):
// https://oauth.cloudinary.com or https://oauth-<letters>.cloudinary.com on the default port,
// or a loopback address (tests).
func AllowedIssuer(raw string) bool { return config.AllowedIssuer(raw) }

// IsLoopback reports whether host (no port) is localhost or a loopback IP address.
func IsLoopback(host string) bool {
	host = strings.Trim(strings.ToLower(host), "[]")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Client talks to the authorization server for one OAuth client.
type Client struct {
	// Issuer is the authorization server's base address (Issuer).
	Issuer string
	// ClientID is the public client; there is no secret.
	ClientID string
	// UserAgent is sent on every call: cld's own, never a library's default (the token
	// endpoint's bot filter refuses those).
	UserAgent string
	// HTTP sends the calls; redirects must not be followed.
	HTTP transport.Doer
	// Declare receives every token the server returns, before anything else sees it.
	Declare func(string)
	// Timeout limits each call; 0 is RequestTimeout.
	Timeout time.Duration
}

// Grant is the token endpoint's answer.
type Grant struct {
	Access    string
	Refresh   string
	ID        string
	Scope     string
	ExpiresIn int64
}

// AuthURL is the address a person opens to sign in: the authorization endpoint with the
// client, the redirect, the scopes, state and the S256 challenge. It is shown, never logged.
func (c *Client) AuthURL(redirect, state, challenge string) string {
	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", c.ClientID)
	q.Set("redirect_uri", redirect)
	q.Set("scope", Scopes)
	q.Set("state", state)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	return c.Issuer + "/oauth2/auth?" + q.Encode()
}

// Exchange trades an authorization code for tokens.
func (c *Client) Exchange(ctx context.Context, code, verifier, redirect string) (Grant, error) {
	return c.token(ctx, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"code_verifier": {verifier},
		"redirect_uri":  {redirect},
		"client_id":     {c.ClientID},
	}, false)
}

// Refresh trades a refresh token for new tokens. The refresh token is single use: the answer
// carries the next one.
func (c *Client) Refresh(ctx context.Context, refresh string) (Grant, error) {
	return c.token(ctx, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refresh},
		"client_id":     {c.ClientID},
	}, true)
}

// Revoke revokes token at the server (RFC 7009).
func (c *Client) Revoke(ctx context.Context, token string) error {
	status, header, body, err := c.post(ctx, "/oauth2/revoke", url.Values{
		"token":           {token},
		"token_type_hint": {"refresh_token"},
		"client_id":       {c.ClientID},
	})
	if err != nil {
		return err
	}
	if status >= 200 && status <= 299 {
		return nil
	}
	return c.answerError(status, header, body, false)
}

// token calls the token endpoint and reads the grant.
func (c *Client) token(ctx context.Context, form url.Values, refreshing bool) (Grant, error) {
	status, header, body, err := c.post(ctx, "/oauth2/token", form)
	if err != nil {
		return Grant{}, err
	}
	var doc struct {
		Access    string          `json:"access_token"`
		Refresh   string          `json:"refresh_token"`
		ID        string          `json:"id_token"`
		Scope     string          `json:"scope"`
		ExpiresIn json.Number     `json:"expires_in"`
		TokenType string          `json:"token_type"`
		Error     json.RawMessage `json:"error"`
	}
	_ = json.Unmarshal(body, &doc)
	// Declared before anything can show them, also from an answer that is then refused.
	for _, t := range []string{doc.Access, doc.Refresh, doc.ID} {
		c.declare(t)
	}
	if status < 200 || status > 299 {
		return Grant{}, c.answerError(status, header, body, refreshing)
	}
	if doc.Access == "" {
		e := clierr.New(clierr.API, "The sign-in service answered without an access token.")
		e.Fix = "Run the same command again; if it keeps happening, sign in again with cld login."
		return Grant{}, e
	}
	g := Grant{Access: doc.Access, Refresh: doc.Refresh, ID: doc.ID, Scope: doc.Scope}
	if n, err := doc.ExpiresIn.Int64(); err == nil {
		g.ExpiresIn = n
	}
	return g, nil
}

func (c *Client) declare(s string) {
	if s != "" && c.Declare != nil {
		c.Declare(s)
	}
}

// post sends one form to the authorization server and returns the status, header and body.
func (c *Client) post(ctx context.Context, path string, form url.Values) (int, http.Header, []byte, error) {
	if c.HTTP == nil {
		return 0, nil, nil, clierr.New(clierr.Internal, "the sign-in client has no HTTP sender")
	}
	if !AllowedIssuer(c.Issuer) {
		// Checked again where a token is sent, whatever the caller checked: a stored issuer
		// may have been edited.
		e := clierr.New(clierr.AuthMissing, "The authorization server of this sign-in is not one cld signs in with; nothing was sent.")
		e.Fix = "Sign in again with cld login."
		return 0, nil, nil, e
	}
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = RequestTimeout
	}
	actx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(actx, http.MethodPost, c.Issuer+path, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, nil, nil, clierr.New(clierr.Internal, "could not build the request to the sign-in service")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.UserAgent)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return 0, nil, nil, c.sendError(ctx, actx, err, timeout)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return 0, nil, nil, c.sendError(ctx, actx, err, timeout)
	}
	return resp.StatusCode, resp.Header, body, nil
}

// sendError maps a failure to reach the server, from the contexts and the error's type only.
func (c *Client) sendError(parent, attempt context.Context, err error, timeout time.Duration) error {
	if perr := parent.Err(); perr != nil {
		return fmt.Errorf("sign-in stopped: %w", perr)
	}
	var ne net.Error
	if errors.Is(attempt.Err(), context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		e := clierr.New(clierr.Timeout, fmt.Sprintf("The sign-in service %s did not answer within %d seconds.", c.Issuer, int(timeout/time.Second)))
		e.Fix = "Run the same command again."
		return e
	}
	e := clierr.New(clierr.Network, "Could not reach the sign-in service "+c.Issuer+".")
	e.Fix = "Check the network connection and any HTTPS_PROXY setting, then run the same command."
	return e
}

// IsBotFilter reports whether a 403 body is the bot filter's refusal in front of the token
// endpoint (JSON with "cloudflare_error": true), not the authorization server's.
func IsBotFilter(status int, body []byte) bool {
	if status != http.StatusForbidden {
		return false
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(body, &doc) != nil {
		return false
	}
	return bytes.Equal(bytes.TrimSpace(doc["cloudflare_error"]), []byte("true"))
}

// Error codes of the authorization server's answers that mean the sign-in itself is no longer
// usable: sign in again.
var deadGrant = map[string]bool{"invalid_grant": true, "invalid_token": true, "unauthorized_client": true, "invalid_client": true}

// ErrDeadGrant marks an error for a refresh token the server no longer accepts (revoked,
// expired or already used): the sign-in is over.
var ErrDeadGrant = errors.New("signin: the refresh token is no longer accepted")

// answerError is the error for a refusal from the authorization server. Only its OAuth error
// code is used, never its description, which may echo what was sent. The request ID in header
// (X-Request-Id, in the accepted form) is kept on the error.
func (c *Client) answerError(status int, header http.Header, body []byte, refreshing bool) error {
	e := c.refusal(status, body, refreshing)
	var ce *clierr.Error
	if errors.As(e, &ce) {
		ce.RequestID = clierr.RequestIDFrom(header)
	}
	return e
}

// refusal is answerError without the request ID.
func (c *Client) refusal(status int, body []byte, refreshing bool) error {
	if IsBotFilter(status, body) {
		e := clierr.New(clierr.Network, fmt.Sprintf("A bot filter in front of the sign-in service %s refused the request (HTTP 403); the sign-in service itself did not answer.", c.Issuer))
		e.Fix = "Run the same command again later; if it keeps happening, check for a proxy or VPN that changes requests, or use an API key: cld init, or cld config -n <name> <address>."
		e.HTTPStatus = status
		return e
	}
	var doc struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &doc)
	code := ""
	if isWord(doc.Error) {
		code = doc.Error
	}
	switch {
	case deadGrant[code] || (refreshing && (status == http.StatusBadRequest || status == http.StatusUnauthorized)):
		what := "refused the sign-in"
		if refreshing {
			what = "no longer accepts this sign-in"
		}
		msg := fmt.Sprintf("The sign-in service %s (HTTP %d", what, status)
		if code != "" {
			msg += ", " + code
		}
		e := clierr.New(clierr.AuthInvalid, msg+").")
		e.Fix = "Sign in again with cld login."
		e.HTTPStatus = status
		return &deadGrantError{e}
	case status >= 500:
		e := clierr.New(clierr.API, fmt.Sprintf("The sign-in service failed (HTTP %d).", status))
		e.Fix = "Run the same command again later."
		e.HTTPStatus = status
		return e
	}
	msg := fmt.Sprintf("The sign-in service refused the request (HTTP %d", status)
	if code != "" {
		msg += ", " + code
	}
	e := clierr.New(clierr.API, msg+").")
	e.Fix = "Run cld login again; if it keeps happening, use an API key: cld init, or cld config -n <name> <address>."
	e.HTTPStatus = status
	return e
}

// deadGrantError is an AUTH_INVALID error that is ErrDeadGrant.
type deadGrantError struct{ e *clierr.Error }

func (d *deadGrantError) Error() string   { return d.e.Error() }
func (d *deadGrantError) Unwrap() []error { return []error{d.e, ErrDeadGrant} }

// isWord reports whether s is a short OAuth error code: lowercase letters and underscores.
func isWord(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && r != '_' {
			return false
		}
	}
	return true
}
