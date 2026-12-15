package transport

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"testing"
)

// refusalLog records each call of Request.OnRefusal.
type refusalLog struct {
	calls []refusalCall
}

type refusalCall struct {
	status int
	header http.Header
	body   string
}

func (l *refusalLog) hook(status int, header http.Header, body []byte) {
	l.calls = append(l.calls, refusalCall{status, header, string(body)})
}

func refusalRequest(l *refusalLog) Request {
	r := Request{Method: "GET", Path: "/v2/notifications/democloud/messages", Idempotent: true}
	if l != nil {
		r.OnRefusal = l.hook
	}
	return r
}

// TestOnRefusalFinalAnswer: the hook gets the status, headers and body of the final 4xx or 5xx
// answer, once, before Do returns its error.
func TestOnRefusalFinalAnswer(t *testing.T) {
	t.Parallel()
	for _, rp := range []reply{
		{status: 400, header: map[string]string{"X-Request-Id": "r1"}, body: `"visibility_timeout: bad"`},
		{status: 401, header: map[string]string{"X-Cld-Error": "Invalid api_key"}, body: `{"error":{"code":"NT_00101"}}`},
		{status: 403, body: `{"error":{"code":"NT_00103","details":{"reason":"no user"}}}`},
		{status: 503, body: `{"error":{"code":"NT_00301"}}`},
	} {
		d := &fakeDoer{t: t, replies: []reply{rp}}
		c, _ := newTestClient(d)
		l := &refusalLog{}
		if _, err := c.Do(context.Background(), refusalRequest(l)); err == nil {
			t.Fatalf("%d: no error", rp.status)
		}
		if len(l.calls) != 1 {
			t.Fatalf("%d: hook called %d times", rp.status, len(l.calls))
		}
		got := l.calls[0]
		if got.status != rp.status || got.body != rp.body {
			t.Errorf("hook got %d %q, want %d %q", got.status, got.body, rp.status, rp.body)
		}
		for k, v := range rp.header {
			if got.header.Get(k) != v {
				t.Errorf("%d: header %s = %q, want %q", rp.status, k, got.header.Get(k), v)
			}
		}
	}
}

// TestOnRefusalNotOnSuccess: a 2xx answer, and a 429 that is waited out before a 2xx, never
// call the hook; a transport failure has no answer and does not either.
func TestOnRefusalNotOnSuccess(t *testing.T) {
	t.Parallel()
	d := &fakeDoer{t: t, replies: []reply{ok(`{}`)}}
	c, _ := newTestClient(d)
	l := &refusalLog{}
	if _, err := c.Do(context.Background(), refusalRequest(l)); err != nil || len(l.calls) != 0 {
		t.Errorf("2xx: err %v, hook calls %d", err, len(l.calls))
	}

	d = &fakeDoer{t: t, replies: []reply{{status: 429, header: map[string]string{"Retry-After": "2"}}, ok(`{}`)}}
	c, sl := newTestClient(d)
	l = &refusalLog{}
	if _, err := c.Do(context.Background(), refusalRequest(l)); err != nil || len(l.calls) != 0 || len(sl.waits) != 1 {
		t.Errorf("429 waited out: err %v, hook calls %d, waits %v", err, len(l.calls), sl.waits)
	}

	d = &fakeDoer{t: t, replies: []reply{{err: errors.New("connection reset")}, {err: errors.New("connection reset")}}}
	c, _ = newTestClient(d)
	l = &refusalLog{}
	if _, err := c.Do(context.Background(), refusalRequest(l)); err == nil || len(l.calls) != 0 {
		t.Errorf("transport failure: err %v, hook calls %d", err, len(l.calls))
	}
}

// TestOnRefusalRateLimitNotWaited: a 429 that is not waited out (Once, or a wait longer than
// MaxWait) is the final answer.
func TestOnRefusalRateLimitNotWaited(t *testing.T) {
	t.Parallel()
	for _, once := range []bool{true, false} {
		wait := "3"
		if !once {
			wait = "3600"
		}
		d := &fakeDoer{t: t, replies: []reply{{status: 429, header: map[string]string{"Retry-After": wait}}}}
		c, _ := newTestClient(d)
		l := &refusalLog{}
		req := refusalRequest(l)
		req.Once = once
		if _, err := c.Do(context.Background(), req); err == nil {
			t.Fatal("no error")
		}
		if len(l.calls) != 1 || l.calls[0].status != 429 || l.calls[0].header.Get("Retry-After") != wait {
			t.Errorf("once=%v: hook calls %+v", once, l.calls)
		}
	}
}

// TestOnRefusalBearerRefresh: a sign-in's 401 that is refreshed and sent again is not final;
// the second 401 is, and is the only one the hook sees.
func TestOnRefusalBearerRefresh(t *testing.T) {
	t.Parallel()
	c, d, _ := bearerClient(t, reply{status: 401, body: `{"error":{"message":"first"}}`},
		reply{status: 401, body: `{"error":{"message":"second"}}`})
	l := &refusalLog{}
	if _, err := c.Do(context.Background(), refusalRequest(l)); err == nil {
		t.Fatal("no error")
	}
	if len(d.calls) != 2 || len(l.calls) != 1 || l.calls[0].body != `{"error":{"message":"second"}}` {
		t.Errorf("requests %d, hook calls %+v", len(d.calls), l.calls)
	}
}

// TestOnRefusalLeavesOtherCallersUnchanged: with or without the hook, Do returns the same
// error for every refusal, so callers that do not set it see no change.
func TestOnRefusalLeavesOtherCallersUnchanged(t *testing.T) {
	t.Parallel()
	for _, rp := range []reply{
		{status: 400, body: `{"error":{"message":"Invalid parameter"}}`},
		{status: 401, body: `{"error":{"message":"Invalid api_key"}}`},
		{status: 403, body: `{"error":{"message":"feature not enabled for this account"}}`},
		{status: 404, body: `{"error":{"message":"Resource not found"}}`},
		{status: 429, header: map[string]string{"Retry-After": "3600"}},
		{status: 500, body: `<html>oops</html>`},
		{status: 503, body: `"unavailable"`},
	} {
		var errs [2]error
		for i, l := range []*refusalLog{nil, {}} {
			d := &fakeDoer{t: t, replies: []reply{rp}}
			c, _ := newTestClient(d)
			_, errs[i] = c.Do(context.Background(), refusalRequest(l))
		}
		if !reflect.DeepEqual(errs[0], errs[1]) {
			t.Errorf("%d: without hook %#v, with hook %#v", rp.status, errs[0], errs[1])
		}
	}
}

// TestOnRefusalGetsCopies: what the hook keeps or changes does not reach the error.
func TestOnRefusalGetsCopies(t *testing.T) {
	t.Parallel()
	d := &fakeDoer{t: t, replies: []reply{{status: 400, body: `{"error":{"message":"Invalid parameter"}}`}}}
	c, _ := newTestClient(d)
	req := refusalRequest(nil)
	req.OnRefusal = func(_ int, h http.Header, body []byte) {
		for i := range body {
			body[i] = 'x'
		}
		h.Set("X-Changed", "1")
	}
	_, err := c.Do(context.Background(), req)
	e := asCLIError(t, err, "API")
	if e.APIMessage != "Invalid parameter" {
		t.Errorf("APIMessage %q", e.APIMessage)
	}
}
