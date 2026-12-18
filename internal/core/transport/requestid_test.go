package transport

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

const (
	reqID1 = "0123456789abcdef0123456789abcdef"
	reqID2 = "fedcba9876543210fedcba9876543210"
)

// A refusal keeps the service's X-Request-Id, whatever the status or the name's case; with no
// header, or a value not in the accepted form, there is none.
func TestErrorKeepsRequestID(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		status int
		header map[string]string
		want   string
	}{
		{"500", 500, map[string]string{"X-Request-Id": reqID1}, reqID1},
		{"401 lower-case name", 401, map[string]string{"x-request-id": reqID1}, reqID1},
		{"404 upper-case name", 404, map[string]string{"X-REQUEST-ID": reqID1}, reqID1},
		{"403", 403, map[string]string{"X-Request-Id": reqID1}, reqID1},
		{"409", 409, map[string]string{"X-Request-Id": reqID1}, reqID1},
		{"400", 400, map[string]string{"X-Request-Id": reqID1}, reqID1},
		{"429 not waited", 429, map[string]string{"X-Request-Id": reqID1, "Retry-After": "999"}, reqID1},
		{"no header", 500, nil, ""},
		{"escape sequence", 500, map[string]string{"X-Request-Id": "abc\x1b[31m"}, ""},
		{"too long", 500, map[string]string{"X-Request-Id": strings.Repeat("a", 129)}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := &fakeDoer{t: t, replies: []reply{{status: tt.status, header: tt.header, body: `{"error":{"message":"no"}}`}}}
			c, _ := newTestClient(d)
			_, err := c.Do(context.Background(), Request{Method: "GET", Path: "/x"})
			var e *clierr.Error
			if !errors.As(err, &e) {
				t.Fatalf("error %v", err)
			}
			if e.RequestID != tt.want {
				t.Errorf("RequestID %q, want %q", e.RequestID, tt.want)
			}
			if strings.Contains(e.Message+e.Fix, reqID1) {
				t.Errorf("the request ID went into the message or fix: %q / %q", e.Message, e.Fix)
			}
		})
	}
}

// A request retried after a rate limit, and finally refused, reports the last attempt's ID.
func TestRequestIDIsTheLastAttempts(t *testing.T) {
	t.Parallel()
	d := &fakeDoer{t: t, replies: []reply{
		{status: 429, header: map[string]string{"Retry-After": "1", "X-Request-Id": reqID1}},
		{status: 503, header: map[string]string{"X-Request-Id": reqID2}, body: `{"error":{"message":"down"}}`},
	}}
	c, sl := newTestClient(d)
	_, err := c.Do(context.Background(), Request{Method: "GET", Path: "/x"})
	e := asCLIError(t, err, clierr.API)
	if e.RequestID != reqID2 || len(d.calls) != 2 || len(sl.waits) != 1 {
		t.Errorf("RequestID %q after %d calls, want %q after 2", e.RequestID, len(d.calls), reqID2)
	}

	// The last attempt names no request: there is none, not the earlier one's.
	d = &fakeDoer{t: t, replies: []reply{
		{status: 429, header: map[string]string{"Retry-After": "1", "X-Request-Id": reqID1}},
		{status: 500},
	}}
	c, _ = newTestClient(d)
	_, err = c.Do(context.Background(), Request{Method: "GET", Path: "/x"})
	if e := asCLIError(t, err, clierr.API); e.RequestID != "" {
		t.Errorf("RequestID %q from an earlier attempt", e.RequestID)
	}
}

// A read resent after a network failure reports the ID of the answer it got.
func TestRequestIDAfterResend(t *testing.T) {
	t.Parallel()
	d := &fakeDoer{t: t, replies: []reply{
		{err: errors.New("connection reset")},
		{status: 502, header: map[string]string{"X-Request-Id": reqID2}},
	}}
	c, _ := newTestClient(d)
	_, err := c.Do(context.Background(), Request{Method: "GET", Path: "/x", Idempotent: true})
	if e := asCLIError(t, err, clierr.API); e.RequestID != reqID2 {
		t.Errorf("RequestID %q, want %q", e.RequestID, reqID2)
	}
}

// The sign-in paths of Do keep the ID too: a refused token refreshed and refused again, and a
// token for another account.
func TestBearerRefusalKeepsRequestID(t *testing.T) {
	c, _, _ := bearerClient(t,
		reply{status: 401, header: map[string]string{"X-Request-Id": reqID1}},
		reply{status: 401, header: map[string]string{"X-Request-Id": reqID2}})
	_, err := c.Do(context.Background(), Request{Method: "GET", Path: "/x", Auth: AuthBasic})
	if e := asCLIError(t, err, clierr.AuthInvalid); e.RequestID != reqID2 {
		t.Errorf("refused twice: RequestID %q, want %q", e.RequestID, reqID2)
	}
	c, _, _ = bearerClient(t, reply{status: 401, header: map[string]string{"X-Request-Id": reqID1, "X-Cld-Error": MismatchText}})
	_, err = c.Do(context.Background(), Request{Method: "GET", Path: "/x", Auth: AuthBasic})
	if e := asCLIError(t, err, clierr.Forbidden); e.RequestID != reqID1 {
		t.Errorf("mismatch: RequestID %q, want %q", e.RequestID, reqID1)
	}
}

// Fetch and Head keep the X-Request-Id of a refusal from the delivery host.
func TestFetchKeepsRequestID(t *testing.T) {
	h := http.Header{}
	h.Set("x-request-id", reqID1)
	c, _ := fetchClient(respond(404, h, io.NopCloser(strings.NewReader("nope"))))
	c.DefaultTimeout = time.Minute
	_, err := c.Fetch(context.Background(), "https://res.cloudinary.com/demo/image/upload/x.jpg", io.Discard)
	if e := asCLIError(t, err, clierr.NotFound); e.RequestID != reqID1 {
		t.Errorf("Fetch: RequestID %q, want %q", e.RequestID, reqID1)
	}
	c, _ = fetchClient(respond(500, nil, http.NoBody))
	_, err = c.Head(context.Background(), "https://res.cloudinary.com/demo/image/upload/x.jpg")
	if e := asCLIError(t, err, clierr.API); e.RequestID != "" {
		t.Errorf("Head without the header: RequestID %q", e.RequestID)
	}
}
