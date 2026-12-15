package transport

import (
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// A Retry-After too large for a time.Duration is capped, never waited out, and reported as
// RATE_LIMITED with the capped retry_after, whatever MaxWait is.
func TestRateLimitHugeRetryAfter(t *testing.T) {
	t.Parallel()
	for _, v := range []string{"9999999999999", "99999999999999999999999999", "2147483648", "2147483647"} {
		d := &fakeDoer{t: t, replies: []reply{{status: 429, header: map[string]string{"Retry-After": v}}}}
		c, sl := newTestClient(d)
		c.MaxWait = math.MaxInt64
		_, err := c.Do(context.Background(), Request{Method: "GET", Path: "/x"})
		e := asCLIError(t, err, clierr.RateLimited)
		if e.RetryAfter == nil || *e.RetryAfter != math.MaxInt32 {
			t.Errorf("Retry-After %s: retry_after %v", v, e.RetryAfter)
		}
		if len(sl.waits) != 0 || len(d.calls) != 1 {
			t.Errorf("Retry-After %s: waited %v, %d calls", v, sl.waits, len(d.calls))
		}
	}
	got, ok := retryWait(http.Header{"Retry-After": {"-99999999999999999999999"}}, fixedNow)
	if ok || got != 0 {
		t.Errorf("a huge negative wait = %d, %v", got, ok)
	}
}

// A response body over the limit is API with a fix saying to narrow the request; one at the
// limit is returned whole.
func TestResponseBodyLimit(t *testing.T) {
	t.Parallel()
	const limit = 16
	d := &fakeDoer{t: t, replies: []reply{ok(strings.Repeat("x", limit)), ok(strings.Repeat("x", limit+1)),
		{status: 500, body: strings.Repeat("x", limit+1)}}}
	c, _ := newTestClient(d)
	c.maxBody = limit
	resp, err := c.Do(context.Background(), Request{Method: "GET", Path: "/x"})
	if err != nil || len(resp.Body) != limit {
		t.Fatalf("at the limit: %d bytes, %v", len(resp.Body), err)
	}
	for range 2 {
		_, err = c.Do(context.Background(), Request{Method: "GET", Path: "/x"})
		e := asCLIError(t, err, clierr.API)
		if !strings.Contains(e.Message, "larger than 16 bytes") || !strings.Contains(e.Fix, "too large") ||
			!strings.Contains(e.Fix, "--max-results") {
			t.Errorf("error %+v", e)
		}
	}
	if MaxResponseBytes != 64<<20 {
		t.Errorf("MaxResponseBytes = %d", MaxResponseBytes)
	}
}

// failingReader returns some bytes, then fails, like a file on a disk that went away.
type failingReader struct{ sent bool }

func (f *failingReader) Read(b []byte) (int, error) {
	if !f.sent {
		f.sent = true
		return copy(b, "DA"), nil
	}
	return 0, errors.New("read failed")
}

// readingDoer reads the whole body as net/http does and fails when the body cannot be read.
type readingDoer struct{ calls int }

func (r *readingDoer) Do(req *http.Request) (*http.Response, error) {
	r.calls++
	if _, err := io.ReadAll(req.Body); err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
}

// A file part that cannot be read while sending is IO naming the file, not a network failure.
func TestMultipartFileReadError(t *testing.T) {
	t.Parallel()
	d := &readingDoer{}
	c, _ := newTestClient(d)
	_, err := c.Do(context.Background(), Request{
		Method: "POST", Path: "/u", Encoding: EncodingMultipart, Write: true,
		File: &FilePart{Name: "cat.jpg", Reader: &failingReader{}, Size: 4},
	})
	e := asCLIError(t, err, clierr.IO)
	if !strings.Contains(e.Message, "cat.jpg") || !strings.Contains(e.Fix, "cat.jpg") {
		t.Errorf("error %+v", e)
	}
	if d.calls != 1 {
		t.Errorf("%d calls", d.calls)
	}

	// A readable file is sent, and a failure of the sender itself stays NETWORK.
	c, _ = newTestClient(&fakeDoer{t: t, replies: []reply{{err: errors.New("connection reset")}}})
	_, err = c.Do(context.Background(), Request{
		Method: "POST", Path: "/u", Encoding: EncodingMultipart, Write: true,
		File: &FilePart{Name: "cat.jpg", Reader: strings.NewReader("DATA"), Size: 4},
	})
	_ = asCLIError(t, err, clierr.Network)
}

// multipartError is INTERNAL with a fix.
func TestMultipartErrorIsInternal(t *testing.T) {
	t.Parallel()
	_ = asCLIError(t, multipartError(errors.New("boom")), clierr.Internal)
	_ = asCLIError(t, fileReadError("a.jpg"), clierr.IO)
}
