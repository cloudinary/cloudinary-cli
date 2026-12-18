package notifications

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// TestRefusals: one case per refusal of the service, through Receive: the code, the exit
// code, the fix, the service's reason shown, and no retry where none is due.
func TestRefusals(t *testing.T) {
	t.Parallel()
	envelope := func(code, msg, reason string) string {
		d := `{}`
		if reason != "" {
			d = `{"reason":"` + reason + `"}`
		}
		return `{"error":{"category":"x","code":"` + code + `","message":"` + msg + `","details":` + d + `,"request_id":"r1"}}`
	}
	cases := []struct {
		name     string
		ans      answer
		code     clierr.Code
		exit     int
		inText   []string // in the message or fix
		inFix    []string
		requests int
	}{
		{"400 both or neither", loadAnswer(t, "error-400-envelope.json"), clierr.API, 6,
			[]string{"exactly one of channel or batch_id must be supplied"}, []string{"--batch-id", "--channel", BatchIDRule}, 1},
		{"400 bare string", loadAnswer(t, "error-400-string.json"), clierr.API, 6,
			[]string{"visibility_timeout: provided parameter is not respecting minimum value constraint"}, []string{"--visibility", "1 to 600"}, 1},
		{"400 bare string wait", answer{status: 400, body: `"wait_seconds: too big"`}, clierr.API, 6,
			[]string{"wait_seconds: too big"}, []string{"--wait-seconds", "0 to 60"}, 1},
		{"400 bare string max", answer{status: 400, body: `"max_messages: too big"`}, clierr.API, 6,
			[]string{"max_messages: too big"}, []string{"--max", "1 to 100"}, 1},
		{"400 NT_00003", answer{status: 400, body: envelope("NT_00003", "too many receipt handles", "")}, clierr.API, 6,
			[]string{"too many receipt handles"}, []string{"Report"}, 1},
		{"400 NT_00004", answer{status: 400, body: envelope("NT_00004", "bad receipt handles", "")}, clierr.API, 6,
			[]string{"bad receipt handles"}, []string{"Report"}, 1},
		{"413 NT_00005", answer{status: 413, body: envelope("NT_00005", "request too large", "")}, clierr.API, 6,
			[]string{"request too large"}, []string{"Report"}, 1},
		{"401 NT_00101", loadAnswer(t, "error-401-envelope.json"), clierr.AuthInvalid, 3,
			[]string{"Invalid api_key"}, []string{"refused these credentials (Invalid api_key)", "key tied to one user is refused", "cld whoami"}, 1},
		{"401 reason only in header", answer{status: 401, header: map[string]string{"X-Cld-Error": "Key is for one user"}, body: `{}`},
			clierr.AuthInvalid, 3, []string{"Key is for one user"}, []string{"(Key is for one user)"}, 1},
		{"403 NT_00103", answer{status: 403, body: envelope("NT_00103", "access denied", "token has no user")}, clierr.Forbidden, 3,
			[]string{"token has no user"}, []string{"refused access (token has no user)", "read access to triggers", "region", "Use an API key of the product environment"}, 1},
		{"429 NT_00201", answer{status: 429, header: map[string]string{"Retry-After": "7"}, body: envelope("NT_00201", "rate limited", "")}, clierr.RateLimited, 8,
			[]string{"rate"}, []string{"7 seconds"}, 1},
		{"503 NT_00301", answer{status: 503, body: envelope("NT_00301", "service unavailable", "")}, clierr.API, 6,
			[]string{"HTTP 503", "service unavailable"}, []string{"again in a moment"}, 1},
		{"500 not JSON", answer{status: 500, body: `<html>oops</html>`}, clierr.API, 6,
			[]string{"HTTP 500"}, []string{"again in a moment"}, 1},
		{"501 NT_00302", answer{status: 501, body: envelope("NT_00302", "not implemented", "")}, clierr.API, 6,
			[]string{"not implemented"}, []string{"Report"}, 1},
	}
	for _, tc := range cases {
		s := &script{t: t, answers: []answer{tc.ans}}
		c, _ := newTestClient(s)
		opts := DefaultReceiveOptions()
		opts.Once = true
		_, err := c.Receive(context.Background(), Address{BatchID: "b"}, opts)
		e := asCode(t, err, tc.code)
		if got := clierr.ExitCode(e.Code); got != tc.exit {
			t.Errorf("%s: exit %d, want %d", tc.name, got, tc.exit)
		}
		for _, w := range tc.inText {
			if !strings.Contains(e.Message+" "+e.Fix, w) {
				t.Errorf("%s: %q not in message %q or fix %q", tc.name, w, e.Message, e.Fix)
			}
		}
		for _, w := range tc.inFix {
			if !strings.Contains(e.Fix, w) {
				t.Errorf("%s: %q not in fix %q", tc.name, w, e.Fix)
			}
		}
		if e.HTTPStatus != tc.ans.status {
			t.Errorf("%s: HTTP status %d", tc.name, e.HTTPStatus)
		}
		if len(s.calls) != tc.requests {
			t.Errorf("%s: %d requests", tc.name, len(s.calls))
		}
	}
}

// TestRefusalRequestID: a refusal keeps the service's request ID: the envelope's request_id,
// which the recordings show equal to the X-Request-Id header; the header when the body names
// none (a bare string, a page that is not JSON); neither when the value is not in the accepted
// form. It ends in the same field as the API's header does.
func TestRefusalRequestID(t *testing.T) {
	t.Parallel()
	const recorded = "122056e9e97e03ae033958da6f10b44a"
	body := func(id string) string {
		return `{"error":{"code":"NT_00301","message":"down","details":{},"request_id":"` + id + `"}}`
	}
	hdr := func(id string) map[string]string { return map[string]string{"X-Request-Id": id} }
	cases := []struct {
		name string
		ans  answer
		want string
	}{
		{"recorded 401", loadAnswer(t, "error-401-envelope.json"), recorded},
		{"recorded 400 bare string, header only", loadAnswer(t, "error-400-string.json"), "c9e9f7cea25d8918dfdd253695d80ef8"},
		{"body only", answer{status: 503, body: body("body-id")}, "body-id"},
		{"body preferred to header", answer{status: 503, header: hdr("header-id"), body: body("body-id")}, "body-id"},
		{"header when the body has none", answer{status: 500, header: hdr("header-id"), body: `<html>oops</html>`}, "header-id"},
		{"bad body value, header used", answer{status: 503, header: hdr("header-id"), body: body(`bad\u001b[31m`)}, "header-id"},
		{"bad values everywhere", answer{status: 503, header: hdr("a b"), body: body(strings.Repeat("x", 129))}, ""},
		{"none", answer{status: 503, body: `{}`}, ""},
	}
	for _, tc := range cases {
		s := &script{t: t, answers: []answer{tc.ans}}
		c, _ := newTestClient(s)
		opts := DefaultReceiveOptions()
		opts.Once = true
		_, err := c.Receive(context.Background(), Address{BatchID: "b"}, opts)
		var e *clierr.Error
		if !errors.As(err, &e) {
			t.Fatalf("%s: error %v", tc.name, err)
		}
		if e.RequestID != tc.want {
			t.Errorf("%s: RequestID %q, want %q", tc.name, e.RequestID, tc.want)
		}
	}
}

// TestRefusalRateLimitKeepsWait: a 429 keeps the stated wait, for a waiter to honour.
func TestRefusalRateLimitKeepsWait(t *testing.T) {
	t.Parallel()
	s := &script{t: t, answers: []answer{{status: 429, header: map[string]string{"Retry-After": "7"}, body: `{}`}}}
	c, _ := newTestClient(s)
	opts := DefaultReceiveOptions()
	opts.Once = true
	_, err := c.Receive(context.Background(), Address{BatchID: "b"}, opts)
	e := asCode(t, err, clierr.RateLimited)
	if e.RetryAfter == nil || *e.RetryAfter != 7 {
		t.Errorf("retry after %v", e.RetryAfter)
	}
}

// TestRefusalAck: an acknowledgement's refusal maps the same way.
func TestRefusalAck(t *testing.T) {
	t.Parallel()
	s := &script{t: t, answers: []answer{{status: 403, body: `{"error":{"code":"NT_00103","message":"denied","details":{"reason":"client credentials"}}}`}}}
	c, _ := newTestClient(s)
	_, err := c.Ack(context.Background(), []string{"h"})
	e := asCode(t, err, clierr.Forbidden)
	if !strings.Contains(e.Fix, "(client credentials)") {
		t.Errorf("fix %q", e.Fix)
	}
}

// TestTransportFailuresPassThrough: with no answer (a dropped connection) the transport's
// error stands: NETWORK, after its one resend of a read.
func TestTransportFailuresPassThrough(t *testing.T) {
	t.Parallel()
	drop := answer{err: errors.New("connection reset by peer")}
	s := &script{t: t, answers: []answer{drop, drop}}
	c, _ := newTestClient(s)
	_, err := c.Receive(context.Background(), Address{BatchID: "b"}, DefaultReceiveOptions())
	_ = asCode(t, err, clierr.Network)
}

// TestRetryable: what a wait reads again after: a 5xx other than 501, a dropped connection, a
// request that ran out of time. Not a refusal, a rate limit or a cancellation.
func TestRetryable(t *testing.T) {
	t.Parallel()
	yes := []error{
		clierr.FromHTTP(503, "", nil), clierr.FromHTTP(500, "", nil), clierr.FromHTTP(502, "", nil),
		clierr.New(clierr.Network, "x"), clierr.New(clierr.Timeout, "x"),
	}
	no := []error{
		clierr.FromHTTP(501, "", nil), clierr.FromHTTP(400, "", nil), clierr.FromHTTP(401, "", nil),
		clierr.FromHTTP(403, "", nil), clierr.FromHTTP(429, "", nil), clierr.New(clierr.API, "not JSON"),
		context.Canceled, errors.New("other"),
	}
	for _, err := range yes {
		if !Retryable(err) {
			t.Errorf("Retryable(%v) = false", err)
		}
	}
	for _, err := range no {
		if Retryable(err) {
			t.Errorf("Retryable(%v) = true", err)
		}
	}
}

// TestSignatureError: the item error of a message that failed its check.
func TestSignatureError(t *testing.T) {
	t.Parallel()
	e := SignatureError()
	if e.Code != clierr.API || e.Fix != "Check which API key signs notifications for this product environment, or read the message with --no-verify to inspect it." {
		t.Errorf("%+v", e)
	}
}
