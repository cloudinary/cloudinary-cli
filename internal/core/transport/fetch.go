package transport

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// Fetched describes a completed Fetch.
type Fetched struct {
	// Status is the HTTP status (2xx).
	Status int
	// Header is the response's header.
	Header http.Header
	// Bytes is how many body bytes were written.
	Bytes int64
}

// Fetch sends a plain GET for rawURL (an http or https address on any host, such as a delivery
// URL) through the client's HTTP sender, so the proxy settings apply, and streams a 2xx body to
// w. It sends the CLI's User-Agent and nothing else: no Authorization, no attribution header,
// no credentials. It is a read: a dry run sends it too.
//
// The client's DefaultTimeout limits the whole request, body included (0 means no limit). A
// non-2xx answer is the error clierr.FromHTTP maps its status to, with the X-Cld-Error header as
// the server's message (delivery answers carry their reason there, not in a JSON body) and
// X-Request-Id, when the answer has one in the accepted form, as its RequestID; the body is not
// read as data. A failure to send or to read the body is CANCELLED (the caller's
// context ended: the error wraps ctx.Err()), TIMEOUT or NETWORK, as for Do, the NETWORK message
// naming rawURL's host. A failed write to w is IO. Nothing is retried; on any error part of the
// body may already have been written to w.
func (c *Client) Fetch(ctx context.Context, rawURL string, w io.Writer) (Fetched, error) {
	return c.plain(ctx, http.MethodGet, rawURL, w)
}

// Head sends a plain HEAD for rawURL, as Fetch sends its GET: through the client's HTTP sender,
// with the CLI's User-Agent and no credentials or attribution header, limited by DefaultTimeout,
// with the same error mapping (a non-2xx status is the error clierr.FromHTTP maps it to, with
// X-Cld-Error as the server's message and the status in HTTPStatus). No body is read; Bytes is
// 0. Nothing is retried. Like Fetch it is not a dry-run write: a caller that must not send it in
// a dry run does not call it.
func (c *Client) Head(ctx context.Context, rawURL string) (Fetched, error) {
	return c.plain(ctx, http.MethodHead, rawURL, nil)
}

// plain sends one plain request for Fetch (GET, body streamed to w) and Head (w nil, no body
// read).
func (c *Client) plain(ctx context.Context, method, rawURL string, w io.Writer) (Fetched, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return Fetched{}, clierr.New(clierr.Internal, "Fetch and Head need an http or https address")
	}
	if c.HTTP == nil {
		return Fetched{}, clierr.New(clierr.Internal, "transport client has no HTTP sender")
	}
	if err := ctx.Err(); err != nil {
		return Fetched{}, cancelled(ctx, err)
	}
	actx, cancel := ctx, context.CancelFunc(func() {})
	if c.DefaultTimeout > 0 {
		actx, cancel = context.WithTimeout(ctx, c.DefaultTimeout)
	}
	defer cancel()
	req, err := http.NewRequestWithContext(actx, method, u.String(), http.NoBody)
	if err != nil {
		return Fetched{}, clierr.New(clierr.Internal, "could not build the request for "+redactURL(rawURL))
	}
	req.Header.Set("User-Agent", c.UserAgent)
	host := u.Host
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return Fetched{}, transportErrorFor(host, ctx, actx, err, c.DefaultTimeout)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		e := clierr.FromHTTP(resp.StatusCode, strings.TrimSpace(resp.Header.Get("X-Cld-Error")), nil)
		e.RequestID = clierr.RequestIDFrom(resp.Header)
		return Fetched{}, e
	}
	if w == nil {
		return Fetched{Status: resp.StatusCode, Header: resp.Header}, nil
	}
	cw := &countingWriter{w: w}
	_, err = io.Copy(cw, resp.Body)
	if err != nil {
		if cw.err != nil && errors.Is(err, cw.err) {
			e := clierr.New(clierr.IO, "Could not write the downloaded data.")
			e.Fix = "Check the free space and permissions where the file is saved, then run the same command."
			return Fetched{}, e
		}
		return Fetched{}, transportErrorFor(host, ctx, actx, err, c.DefaultTimeout)
	}
	return Fetched{Status: resp.StatusCode, Header: resp.Header, Bytes: cw.n}, nil
}

// countingWriter counts what reaches w and keeps w's error, so a failed write is told apart
// from a failed read.
type countingWriter struct {
	w   io.Writer
	n   int64
	err error
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	if err != nil {
		c.err = err
	}
	return n, err
}
