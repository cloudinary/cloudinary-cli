package transport

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
)

// Bearer supplies the access token of a sign-in.
type Bearer interface {
	// Token returns a token fresh enough to send, refreshing it first when it is about to
	// expire. It is called once per request, only when the request is about to be sent.
	Token(ctx context.Context) (string, error)
	// Refresh returns a new token after rejected was refused as unauthorised.
	Refresh(ctx context.Context, rejected string) (string, error)
}

// ErrNoRefresh is what a Bearer's Refresh returns when it cannot refresh at all: the refusal
// is then reported as it is.
var ErrNoRefresh = errors.New("transport: this token cannot be refreshed")

// ErrTokenFresh is what a Bearer's Refresh returns for a token issued moments ago: its
// refusal is the API's, and refreshing would not help.
var ErrTokenFresh = errors.New("transport: the refused token was issued moments ago")

// bearerToken asks the client's Bearer for a token: a fresh one, or after rejected was refused,
// a new one. The token is declared secret before it is used.
func (c *Client) bearerToken(ctx context.Context, rejected string) (string, error) {
	var tok string
	var err error
	if rejected == "" {
		tok, err = c.Bearer.Token(ctx)
	} else {
		tok, err = c.Bearer.Refresh(ctx, rejected)
	}
	if err != nil {
		return "", err
	}
	if c.DeclareSecret != nil {
		c.DeclareSecret(tok)
	}
	return tok, nil
}

// BearerHostAllowed returns nil when a sign-in's token may be sent to the API host host: the
// default API host (https://api.cloudinary.com), or a loopback address over http or https (the
// test seam). Anything else, such as an upload_prefix pointing elsewhere, is USAGE before
// anything is sent: the token is never sent there.
func BearerHostAllowed(host string) error {
	h := strings.TrimRight(strings.TrimSpace(host), "/")
	if strings.EqualFold(h, config.DefaultAPIHost) {
		return nil
	}
	if u, err := url.Parse(h); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.User == nil &&
		(u.Path == "" || u.Path == "/") && loopbackHost(u.Hostname()) {
		return nil
	}
	e := clierr.New(clierr.Usage, "A signed-in configuration sends its token only to "+config.DefaultAPIHost+
		", and the API host in use is "+DisplayHost(h)+"; nothing was sent.")
	e.Fix = "Remove upload_prefix from the configuration and unset CLOUDINARY_UPLOAD_PREFIX, or use an API key for that host."
	return e
}

// loopbackHost reports whether host is localhost or a loopback IP address.
func loopbackHost(host string) bool {
	host = strings.ToLower(host)
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// MismatchText is how the API says that a token's account does not hold the cloud named in the
// path: in the X-Cld-Error header or the error message.
const MismatchText = "account cloud mismatch"

// CloudMismatch reports whether a 401 says the token is for another account than the cloud's.
// That is not a reason to refresh.
func CloudMismatch(h http.Header, body []byte) bool {
	if strings.Contains(strings.ToLower(h.Get("X-Cld-Error")), MismatchText) {
		return true
	}
	return strings.Contains(strings.ToLower(serverMessage(body)), MismatchText)
}

// mismatchError is FORBIDDEN naming the cloud: the token is valid, for another account.
func (c *Client) mismatchError(status int, header http.Header, body []byte) error {
	cloud := c.Creds.CloudName
	e := clierr.New(clierr.Forbidden, fmt.Sprintf("The cloud %s is not in the account this sign-in is for (the API answered %q).", cloud, MismatchText))
	e.Fix = "Sign in to the account that holds " + cloud + " with cld login --cloud " + cloud + ", or use another configuration (cld config -ls)."
	e.HTTPStatus = status
	e.RequestID = clierr.RequestIDFrom(header)
	if msg := serverMessage(body); msg != "" {
		e.APIMessage = msg
	}
	return e
}

// bearerError is the error of a request refused as unauthorised after the token was refreshed
// (or could not be): AUTH_INVALID with a fix naming cld login.
func (c *Client) bearerError(status int, header http.Header, body []byte) error {
	e := c.errorFromResponse(status, header, body, nil)
	if e.Code == clierr.AuthInvalid {
		e.Fix = "Sign in again with cld login --cloud " + c.Creds.CloudName + "."
	}
	return e
}

// freshRefused is the error of a 401 to a token issued moments ago: the API refused this
// request with a sign-in, and signing in again would not help.
func (c *Client) freshRefused(status int, header http.Header, body []byte) error {
	e := c.errorFromResponse(status, header, body, nil)
	if e.Code == clierr.AuthInvalid {
		e.Fix = "The API refused a token issued moments ago, so signing in again would not help: this request may not accept a sign-in. Use an API key for it (cld config -n <name> <address>, or -c <address>)."
	}
	return e
}

// unsigned returns body without what a signature adds (signature, api_key): a request
// authenticated with a token is not signed.
func unsigned(body []Pair) []Pair {
	out := make([]Pair, 0, len(body))
	for _, p := range body {
		if p.Key == "signature" || p.Key == "api_key" {
			continue
		}
		out = append(out, p)
	}
	return out
}
