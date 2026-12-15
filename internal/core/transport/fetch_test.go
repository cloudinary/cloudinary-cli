package transport

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
)

// fetchDoer answers with do and records the request.
type fetchDoer struct {
	req *http.Request
	do  func(*http.Request) (*http.Response, error)
}

func (f *fetchDoer) Do(r *http.Request) (*http.Response, error) {
	f.req = r
	return f.do(r)
}

// brokenBody returns data, then err.
type brokenBody struct {
	data []byte
	err  error
}

func (b *brokenBody) Read(p []byte) (int, error) {
	if len(b.data) == 0 {
		return 0, b.err
	}
	n := copy(p, b.data)
	b.data = b.data[n:]
	return n, nil
}

func (b *brokenBody) Close() error { return nil }

func fetchClient(do func(*http.Request) (*http.Response, error)) (*Client, *fetchDoer) {
	d := &fetchDoer{do: do}
	return &Client{
		Creds:     config.Credentials{CloudName: "demo", APIKey: "123456789012345", APISecret: "abcdefghijklmnopqrstuvwxyz1"},
		HTTP:      d,
		UserAgent: "cld/test",
		Referral:  "agent-x",
	}, d
}

func respond(status int, header http.Header, body io.ReadCloser) func(*http.Request) (*http.Response, error) {
	return func(*http.Request) (*http.Response, error) {
		if header == nil {
			header = http.Header{}
		}
		return &http.Response{StatusCode: status, Header: header, Body: body}, nil
	}
}

func TestFetchStreams(t *testing.T) {
	c, d := fetchClient(respond(200, http.Header{"Content-Type": {"image/png"}}, io.NopCloser(strings.NewReader("PNGDATA"))))
	c.DryRun = true // a read: sent anyway
	var buf bytes.Buffer
	got, err := c.Fetch(context.Background(), "https://res.cloudinary.com/demo/image/upload/v1/a%20b.png", &buf)
	if err != nil {
		t.Fatal(err)
	}
	if buf.String() != "PNGDATA" || got.Bytes != 7 || got.Status != 200 || got.Header.Get("Content-Type") != "image/png" {
		t.Errorf("got %+v, body %q", got, buf.String())
	}
	if d.req.Method != http.MethodGet || d.req.URL.EscapedPath() != "/demo/image/upload/v1/a%20b.png" {
		t.Errorf("request %s %s", d.req.Method, d.req.URL)
	}
	if d.req.Header.Get("User-Agent") != "cld/test" || d.req.Header.Get("Authorization") != "" ||
		d.req.Header.Get(ReferralHeader) != "" || len(d.req.Header) != 1 {
		t.Errorf("headers %v", d.req.Header)
	}
}

func TestFetchStatus(t *testing.T) {
	for _, c := range []struct {
		status int
		code   clierr.Code
	}{{404, clierr.NotFound}, {401, clierr.AuthInvalid}, {500, clierr.API}, {302, clierr.API}} {
		cl, _ := fetchClient(respond(c.status, http.Header{"X-Cld-Error": {" Resource not found "}}, io.NopCloser(strings.NewReader("<html>"))))
		var buf bytes.Buffer
		_, err := cl.Fetch(context.Background(), "https://res.cloudinary.com/demo/x", &buf)
		var e *clierr.Error
		if !errors.As(err, &e) || e.Code != c.code || e.HTTPStatus != c.status || e.APIMessage != "Resource not found" {
			t.Errorf("%d: %v", c.status, err)
		}
		if buf.Len() != 0 {
			t.Errorf("%d: body written", c.status)
		}
	}
}

func TestFetchFailures(t *testing.T) {
	var e *clierr.Error
	// The body breaks off: NETWORK naming the delivery host.
	cl, _ := fetchClient(respond(200, nil, &brokenBody{data: []byte("abc"), err: io.ErrUnexpectedEOF}))
	var buf bytes.Buffer
	_, err := cl.Fetch(context.Background(), "https://res.cloudinary.com/demo/x", &buf)
	if !errors.As(err, &e) || e.Code != clierr.Network || !strings.Contains(e.Message, "res.cloudinary.com") {
		t.Errorf("broken body: %v", err)
	}
	// Sending fails: NETWORK.
	cl, _ = fetchClient(func(*http.Request) (*http.Response, error) { return nil, errors.New("dial failed") })
	if _, err := cl.Fetch(context.Background(), "https://res.cloudinary.com/demo/x", &buf); !errors.As(err, &e) || e.Code != clierr.Network {
		t.Errorf("send: %v", err)
	}
	// The caller's context ends: the error wraps context.Canceled.
	ctx, cancel := context.WithCancel(context.Background())
	cl, _ = fetchClient(func(r *http.Request) (*http.Response, error) {
		cancel()
		return nil, r.Context().Err()
	})
	if _, err := cl.Fetch(ctx, "https://res.cloudinary.com/demo/x", &buf); !errors.Is(err, context.Canceled) {
		t.Errorf("cancel: %v", err)
	}
	// Already cancelled: nothing is sent.
	called := false
	cl, _ = fetchClient(func(*http.Request) (*http.Response, error) { called = true; return nil, nil })
	if _, err := cl.Fetch(ctx, "https://res.cloudinary.com/demo/x", &buf); !errors.Is(err, context.Canceled) || called {
		t.Errorf("cancelled before: %v, sent %v", err, called)
	}
	// The client's time limit passes: TIMEOUT.
	cl, _ = fetchClient(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	cl.DefaultTimeout = time.Millisecond
	if _, err := cl.Fetch(context.Background(), "https://res.cloudinary.com/demo/x", &buf); !errors.As(err, &e) || e.Code != clierr.Timeout {
		t.Errorf("timeout: %v", err)
	}
	// The writer fails: IO.
	cl, _ = fetchClient(respond(200, nil, io.NopCloser(strings.NewReader("data"))))
	if _, err := cl.Fetch(context.Background(), "https://res.cloudinary.com/demo/x", failWriter{}); !errors.As(err, &e) || e.Code != clierr.IO {
		t.Errorf("write: %v", err)
	}
	// Not an http address, or no sender: INTERNAL.
	for _, u := range []string{"ftp://x/y", "/relative", "https://"} {
		if _, err := cl.Fetch(context.Background(), u, &buf); !errors.As(err, &e) || e.Code != clierr.Internal {
			t.Errorf("%s: %v", u, err)
		}
	}
	cl.HTTP = nil
	if _, err := cl.Fetch(context.Background(), "https://x/y", &buf); !errors.As(err, &e) || e.Code != clierr.Internal {
		t.Errorf("no sender: %v", err)
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

// trackedBody records whether it was read.
type trackedBody struct {
	io.Reader
	read bool
}

func (b *trackedBody) Read(p []byte) (int, error) { b.read = true; return b.Reader.Read(p) }
func (b *trackedBody) Close() error               { return nil }

func TestHead(t *testing.T) {
	body := &trackedBody{Reader: strings.NewReader("ignored")}
	c, d := fetchClient(respond(200, http.Header{"Content-Length": {"42"}}, body))
	got, err := c.Head(context.Background(), "https://res.cloudinary.com/demo/image/upload/v1/m/a.jpg")
	if err != nil || got.Status != 200 || got.Bytes != 0 || got.Header.Get("Content-Length") != "42" || body.read {
		t.Fatalf("%+v %v read=%v", got, err, body.read)
	}
	if d.req.Method != http.MethodHead || d.req.Header.Get("User-Agent") != "cld/test" || d.req.Header.Get("Authorization") != "" ||
		d.req.Header.Get(ReferralHeader) != "" || len(d.req.Header) != 1 {
		t.Errorf("request %s %v", d.req.Method, d.req.Header)
	}
	// A 404 is NOT_FOUND with the status and X-Cld-Error as the server's message.
	c, _ = fetchClient(respond(404, http.Header{"X-Cld-Error": {"Resource not found - m/a"}}, io.NopCloser(strings.NewReader(""))))
	_, err = c.Head(context.Background(), "https://res.cloudinary.com/demo/image/upload/m/a.jpg")
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.NotFound || e.HTTPStatus != 404 || e.APIMessage != "Resource not found - m/a" {
		t.Errorf("404: %#v", err)
	}
	// Not http(s): INTERNAL; a cancelled context: the context's error.
	if _, err := c.Head(context.Background(), "ftp://x/y"); !errors.As(err, &e) || e.Code != clierr.Internal {
		t.Errorf("scheme: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Head(ctx, "https://x/y"); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
}
