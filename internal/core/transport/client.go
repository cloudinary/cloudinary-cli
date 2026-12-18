// Package transport is the one way cld talks to Cloudinary.
//
// A command builds a Request and calls Client.Do. The client picks the host from the
// credentials, honours the proxy settings, authenticates with basic auth or a signature, encodes
// the body, sends User-Agent and the agent attribution header, maps every failure to a typed
// error (clierr), waits out rate limits within MaxWait, retries a read once after a transport
// failure, and answers a write itself in a dry run.
//
// The package uses only the standard library and other internal/core packages, reads no
// environment variable itself (callers pass getenv), and writes to no stream.
package transport

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
)

// Defaults set by New.
const (
	// DefaultTimeout limits one request unless the request or the caller says otherwise.
	DefaultTimeout = 60 * time.Second
	// DefaultMaxWait is the longest rate-limit wait before RATE_LIMITED.
	DefaultMaxWait = 60 * time.Second
	// maxRateLimitWaits is how many rate-limit waits one call makes at most.
	maxRateLimitWaits = 3
	// MaxResponseBytes is the most of a response body Do reads; a longer one is API.
	MaxResponseBytes = 64 << 20
)

// Doer sends one HTTP request; *http.Client is one.
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// Client sends requests with one set of credentials.
type Client struct {
	// Creds are the credentials; APIHost is the base of every URL.
	Creds config.Credentials
	// HTTP sends the requests.
	HTTP Doer
	// UserAgent is sent on every request (see UserAgent).
	UserAgent string
	// Referral is the X-Cld-Agent-Referral value; empty sends no header (see Referral).
	Referral string
	// MaxWait is the longest rate-limit wait; a longer stated wait is RATE_LIMITED at once.
	MaxWait time.Duration
	// DefaultTimeout limits a request whose Timeout is 0; 0 here means no limit.
	DefaultTimeout time.Duration
	// Deadline, when set, is when every attempt must end, on the client's clock (Now): each
	// attempt, a resend included, is limited to the time left, and none is made once it has
	// passed (TIMEOUT). A rate-limit wait that would outlast it is not waited out. It serves a
	// caller whose time limit bounds several requests, such as the parts of one file.
	Deadline time.Time
	// DryRun answers every write with a description of it, sending nothing.
	DryRun bool
	// Sleep waits d or until ctx is done; nil uses a timer.
	Sleep func(ctx context.Context, d time.Duration) error
	// Now is the clock for timestamps and HTTP dates; nil uses time.Now.
	Now func() time.Time
	// Warn, when set, receives a one-line warning (a rate-limit wait).
	Warn func(string)
	// Progress, when set, receives progress events with key and value pairs.
	Progress func(event string, kv ...any)
	// DeclareSecret, when set, receives the text of every value marked Pair.Secret in a
	// request's query, headers and body before Do sends or describes it, so the run's masking
	// writer hides it wherever it appears.
	DeclareSecret func(string)
	// Mask, when set, returns a text with the run's secrets masked. A server message is
	// masked with it before it is shortened for an error's text, so a cut can never leave
	// part of a secret unrecognised.
	Mask func(string) string
	// Bearer, when set, authenticates every request that is not AuthNone with a sign-in's
	// access token instead of the key pair: Authorization: Bearer <token>, and no signature
	// (bearer.go).
	Bearer Bearer

	// boundary fixes the multipart boundary; tests set it, "" picks a random one.
	boundary string
	// maxBody overrides MaxResponseBytes when positive; tests set it.
	maxBody int64
}

// New returns a client for creds with a default HTTP client: proxy from api_proxy, else from
// HTTPS_PROXY, HTTP_PROXY and NO_PROXY read through getenv; redirects not followed. UserAgent is
// UserAgent("dev") and Referral is read from getenv with no flag; callers usually set both.
// An api_proxy that is not a valid address is USAGE.
func New(creds config.Credentials, getenv func(string) string) (*Client, error) {
	hc, err := NewHTTPClient(getenv, creds.APIProxy)
	if err != nil {
		return nil, err
	}
	return &Client{
		Creds:          creds,
		HTTP:           hc,
		UserAgent:      UserAgent(""),
		Referral:       Referral(getenv, ""),
		MaxWait:        DefaultMaxWait,
		DefaultTimeout: DefaultTimeout,
	}, nil
}

// IdleConnsPerHost is how many idle connections to one host the client keeps for reuse. Go's
// default transport keeps 2, so a run with more requests in flight at once than that (upload_dir,
// sync, clone and regen run 30 workers by default, -w sets more) closed every connection above 2
// as each request ended and opened a new one for the next: on Linux 30 workers opened 76
// connections for 200 small uploads, each a new TCP and TLS handshake, and on Windows, where a
// new connection costs far more, 30 workers took seven times as long as 1. Keeping as many idle
// connections as the default transport keeps in all (100) lets every worker reuse its connection
// up to -w 100. Idle connections still close after the transport's idle timeout, and there is
// no cap on connections in use (MaxConnsPerHost stays 0): -w is the cap.
const IdleConnsPerHost = 100

// NewHTTPClient returns the HTTP client New uses: proxy from apiProxy, else from HTTPS_PROXY,
// HTTP_PROXY and NO_PROXY read through getenv (ProxyFunc); redirects never followed, so a
// request's headers (its credentials) never go to the host a redirect names; and up to
// IdleConnsPerHost idle connections kept per host. An apiProxy that is not a valid address is
// USAGE.
func NewHTTPClient(getenv func(string) string, apiProxy string) (*http.Client, error) {
	proxy, err := ProxyFunc(getenv, apiProxy)
	if err != nil {
		return nil, err
	}
	base, _ := http.DefaultTransport.(*http.Transport)
	var rt *http.Transport
	if base != nil {
		rt = base.Clone()
	} else {
		rt = &http.Transport{}
	}
	rt.Proxy = proxy
	rt.MaxIdleConnsPerHost = IdleConnsPerHost
	if rt.MaxIdleConns != 0 && rt.MaxIdleConns < IdleConnsPerHost {
		rt.MaxIdleConns = IdleConnsPerHost
	}
	return &http.Client{
		Transport: rt,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

// Do sends req and returns the response for a 2xx status, or a typed error. A write in a dry
// run is not sent: the response describes it instead. A cancelled ctx returns an error wrapping
// ctx.Err(), which the runner reports as CANCELLED.
func (c *Client) Do(ctx context.Context, req Request) (Response, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if c.DeclareSecret != nil {
		for _, pairs := range [][]Pair{req.Query, req.Headers, req.Body} {
			for _, s := range secretTexts(pairs) {
				c.DeclareSecret(s)
			}
		}
	}
	p, err := c.prepare(req)
	if err != nil {
		return Response{}, err
	}
	if c.DryRun && req.Write {
		return Response{DryRun: true, Body: p.describe()}, nil
	}
	if c.HTTP == nil {
		return Response{}, clierr.New(clierr.Internal, "transport client has no HTTP sender")
	}
	waits, resent, reauthed := 0, false, false
	token := ""
	if p.bearer {
		if token, err = c.bearerToken(ctx, ""); err != nil {
			return Response{}, err
		}
	}
	for {
		if p.bearer {
			p.header.Set("Authorization", "Bearer "+token)
		}
		resp, err := c.send(ctx, p, req.Timeout, req.OnSend)
		if err != nil {
			if isNetwork(err) && req.Idempotent && !req.Write && !resent && p.rewindable {
				resent = true
				continue
			}
			return Response{}, err
		}
		if resp.Status >= 200 && resp.Status <= 299 {
			return resp, nil
		}
		if p.bearer && resp.Status == http.StatusUnauthorized {
			if CloudMismatch(resp.Header, resp.Body) {
				refused(req, resp)
				return Response{}, c.mismatchError(resp.Status, resp.Header, resp.Body)
			}
			if !reauthed && p.rewindable {
				reauthed = true
				next, err := c.bearerToken(ctx, token)
				switch {
				case errors.Is(err, ErrNoRefresh):
					refused(req, resp)
					return Response{}, c.bearerError(resp.Status, resp.Header, resp.Body)
				case errors.Is(err, ErrTokenFresh):
					refused(req, resp)
					return Response{}, c.freshRefused(resp.Status, resp.Header, resp.Body)
				case err != nil:
					refused(req, resp)
					return Response{}, err
				}
				token = next
				continue
			}
			// Refused again with a token just refreshed: the API's refusal, not an expiry.
			refused(req, resp)
			return Response{}, c.freshRefused(resp.Status, resp.Header, resp.Body)
		}
		if resp.Status != 420 && resp.Status != 429 {
			refused(req, resp)
			return Response{}, c.errorFromResponse(resp.Status, resp.Header, resp.Body, nil)
		}
		wait, known := retryWait(resp.Header, c.now())
		// retryWait caps a wait at maxRetryAfter, so the product cannot overflow; a capped wait
		// is longer than any MaxWait.
		if known && !req.Once && waits < maxRateLimitWaits && p.rewindable && wait < maxRetryAfter &&
			time.Duration(wait)*time.Second <= c.MaxWait && c.fits(time.Duration(wait)*time.Second) {
			waits++
			c.notifyWait(wait)
			if err := c.sleep(ctx, time.Duration(wait)*time.Second); err != nil {
				return Response{}, cancelled(ctx, err)
			}
			continue
		}
		var ra *int
		if known {
			ra = &wait
		}
		refused(req, resp)
		return Response{}, c.errorFromResponse(resp.Status, resp.Header, resp.Body, ra)
	}
}

// refused passes resp, the final non-2xx answer to req, to req.OnRefusal when it is set, as
// copies, so nothing the hook does reaches the error Do builds from resp.
func refused(req Request, resp Response) {
	if req.OnRefusal != nil {
		req.OnRefusal(resp.Status, resp.Header.Clone(), bytes.Clone(resp.Body))
	}
}

// send makes one attempt, bounded by the request's timeout; onSend is called just before it.
func (c *Client) send(ctx context.Context, p *prepared, timeout time.Duration, onSend func()) (Response, error) {
	if err := ctx.Err(); err != nil {
		return Response{}, cancelled(ctx, err)
	}
	if timeout == 0 {
		timeout = c.DefaultTimeout
	}
	if !c.Deadline.IsZero() {
		left := c.Deadline.Sub(c.now())
		if left <= 0 {
			e := clierr.New(clierr.Timeout, "The time limit passed before the request was sent.")
			e.Fix = timeoutFix
			return Response{}, e
		}
		if timeout <= 0 || left < timeout {
			timeout = left
		}
	}
	actx, cancel := ctx, context.CancelFunc(func() {})
	if timeout > 0 {
		actx, cancel = context.WithTimeout(ctx, timeout)
	}
	defer cancel()

	body, length, err := p.body()
	if err != nil {
		return Response{}, err
	}
	if body == nil {
		body = http.NoBody
	}
	hreq, err := http.NewRequestWithContext(actx, p.method, p.url, body)
	if err != nil {
		return Response{}, clierr.New(clierr.Internal, "could not build the request for "+p.method+" "+redactURL(p.url))
	}
	if body != http.NoBody {
		hreq.ContentLength = length
	}
	hreq.Header = p.header.Clone()
	if onSend != nil {
		onSend()
	}
	hresp, err := c.HTTP.Do(hreq)
	if err != nil {
		if ctx.Err() == nil && p.fileRead != nil && p.fileRead.err != nil {
			return Response{}, fileReadError(p.file.Name)
		}
		return Response{}, c.transportError(ctx, actx, err, timeout)
	}
	defer func() { _ = hresp.Body.Close() }()
	limit := int64(MaxResponseBytes)
	if c.maxBody > 0 {
		limit = c.maxBody
	}
	data, err := io.ReadAll(io.LimitReader(hresp.Body, limit+1))
	if err != nil {
		return Response{}, c.transportError(ctx, actx, err, timeout)
	}
	if int64(len(data)) > limit {
		e := clierr.New(clierr.API, fmt.Sprintf("The response from %s was larger than %d MiB.", c.host(), limit>>20))
		if limit < 1<<20 {
			e.Message = fmt.Sprintf("The response from %s was larger than %d bytes.", c.host(), limit)
		}
		e.Fix = "The response was too large: narrow the request, for example with a smaller --max-results, then run it again."
		return Response{}, e
	}
	return Response{Status: hresp.StatusCode, Header: hresp.Header, Body: data}, nil
}

// redactURL drops the query and any user information from u for a message.
func redactURL(u string) string {
	if _, err := url.Parse(u); err != nil {
		return "the API"
	}
	return DisplayHost(u)
}

// DisplayHost returns an API host or URL for display, without user information, query or
// fragment. An address with no scheme ("user:pass@host") is cleaned as text, since it does not
// parse as a URL with a host.
func DisplayHost(s string) string {
	if u, err := url.Parse(s); err == nil && u.Host != "" {
		u.User, u.RawQuery, u.Fragment, u.ForceQuery = nil, "", "", false
		return u.String()
	}
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	prefix, rest := "", s
	if i := strings.Index(s, "://"); i >= 0 {
		prefix, rest = s[:i+3], s[i+3:]
	}
	authority := rest
	if i := strings.Index(rest, "/"); i >= 0 {
		authority = rest[:i]
	}
	if at := strings.LastIndex(authority, "@"); at >= 0 {
		rest = rest[at+1:]
	}
	return prefix + rest
}

// host names the API host in messages, without any user information or query.
func (c *Client) host() string {
	if c.Creds.APIHost == "" {
		return config.DefaultAPIHost
	}
	return redactURL(c.Creds.APIHost)
}

// fits reports whether a wait of d ends before Deadline; always true without one.
func (c *Client) fits(d time.Duration) bool {
	return c.Deadline.IsZero() || c.now().Add(d).Before(c.Deadline)
}

// Expired reports whether Deadline is set and has passed: no attempt is made after it.
func (c *Client) Expired() bool {
	return !c.Deadline.IsZero() && !c.now().Before(c.Deadline)
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Client) sleep(ctx context.Context, d time.Duration) error {
	if c.Sleep != nil {
		return c.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *Client) notifyWait(seconds int) {
	if c.Warn != nil {
		unit := "seconds"
		if seconds == 1 {
			unit = "second"
		}
		c.Warn(fmt.Sprintf("Rate limited; waiting %d %s before trying again.", seconds, unit))
	}
	if c.Progress != nil {
		c.Progress("rate_limited", "wait_seconds", seconds)
	}
}

// basicAuth is the credential part of a basic Authorization header.
func basicAuth(key, secret string) string {
	return base64.StdEncoding.EncodeToString([]byte(key + ":" + secret))
}

// isNetwork reports whether err is a NETWORK error, the only kind a read is retried after.
func isNetwork(err error) bool {
	var e *clierr.Error
	return errors.As(err, &e) && e.Code == clierr.Network
}
