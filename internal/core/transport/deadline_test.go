package transport

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// deadlineRecorder records the real time left on each request's context.
type deadlineRecorder struct {
	next Doer
	left []time.Duration
}

func (d *deadlineRecorder) Do(r *http.Request) (*http.Response, error) {
	left := time.Duration(-1)
	if dl, ok := r.Context().Deadline(); ok {
		left = time.Until(dl)
	}
	d.left = append(d.left, left)
	return d.next.Do(r)
}

// Deadline limits each attempt to the time left on the client's clock, below DefaultTimeout
// and with no limit of its own (a negative Timeout) alike.
func TestDeadlineLimitsEachAttempt(t *testing.T) {
	t.Parallel()
	rec := &deadlineRecorder{next: &fakeDoer{t: t, replies: []reply{ok("{}"), ok("{}")}}}
	c, _ := newTestClient(rec)
	c.Deadline = fixedNow.Add(2 * time.Second)
	for _, timeout := range []time.Duration{0, -1} {
		if _, err := c.Do(context.Background(), Request{Method: "GET", Path: "/x", Timeout: timeout}); err != nil {
			t.Fatal(err)
		}
	}
	for _, l := range rec.left {
		if l <= 0 || l > 2*time.Second {
			t.Errorf("attempt limits %v, want the 2 seconds left", rec.left)
		}
	}
}

// Once Deadline has passed nothing is sent: TIMEOUT.
func TestDeadlinePassedSendsNothing(t *testing.T) {
	t.Parallel()
	c, _ := newTestClient(failDoer{t: t})
	c.Deadline = fixedNow
	_, err := c.Do(context.Background(), Request{Method: "POST", Path: "/x", Write: true})
	_ = asCLIError(t, err, clierr.Timeout)
}

// A rate-limit wait that would outlast Deadline is not waited out: RATE_LIMITED at once.
func TestDeadlineRateLimitNotWaitedPast(t *testing.T) {
	t.Parallel()
	d := &fakeDoer{t: t, replies: []reply{{status: 429, header: map[string]string{"Retry-After": "5"}}}}
	c, sl := newTestClient(d)
	c.Deadline = fixedNow.Add(3 * time.Second)
	_, err := c.Do(context.Background(), Request{Method: "GET", Path: "/x"})
	_ = asCLIError(t, err, clierr.RateLimited)
	if len(sl.waits) != 0 || len(d.calls) != 1 {
		t.Errorf("waited %v, %d calls", sl.waits, len(d.calls))
	}
}

// Expired is true once Deadline is set and has passed on the client's clock: exactly when Do
// sends nothing.
func TestDeadlineExpired(t *testing.T) {
	t.Parallel()
	c, _ := newTestClient(failDoer{t: t})
	if c.Expired() {
		t.Error("expired without a deadline")
	}
	c.Deadline = fixedNow.Add(time.Second)
	if c.Expired() {
		t.Error("expired a second early")
	}
	c.Deadline = fixedNow
	if !c.Expired() {
		t.Error("not expired at the deadline")
	}
}

// OnSend is called for an attempt that is sent, and not when Deadline has passed.
func TestOnSendOnlyForAttemptsMade(t *testing.T) {
	t.Parallel()
	calls := 0
	c, _ := newTestClient(&fakeDoer{t: t, replies: []reply{ok("{}")}})
	c.Deadline = fixedNow.Add(time.Second)
	if _, err := c.Do(context.Background(), Request{Method: "GET", Path: "/x", OnSend: func() { calls++ }}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Errorf("OnSend called %d times for one attempt", calls)
	}
	c, _ = newTestClient(failDoer{t: t})
	c.Deadline = fixedNow
	_, err := c.Do(context.Background(), Request{Method: "POST", Path: "/x", Write: true, OnSend: func() { calls++ }})
	_ = asCLIError(t, err, clierr.Timeout)
	if calls != 1 {
		t.Error("OnSend called for an attempt not made")
	}
}
