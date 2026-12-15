package wait

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications"
	nt "github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications/notifytest"
)

const batch = "cld-Zk3v0pQ7mX1cR8tYb2NwEA"

// rig is a stand-in service, a client of it, and a guard that fails the test when anything is
// acknowledged before Wait has returned.
type rig struct {
	t        *testing.T
	clock    *nt.Clock
	fake     *nt.Fake
	client   *notifications.Client
	waitDone atomic.Bool
}

func newRig(t *testing.T) *rig {
	t.Helper()
	clock := nt.NewClock(nt.Start)
	r := &rig{t: t, clock: clock, fake: nt.New(clock)}
	r.client = r.fake.Client(nt.HeldKey)
	r.fake.OnCall = r.guard
	return r
}

func (r *rig) guard(_ int, call nt.Call) {
	if call.Method == "POST" && !r.waitDone.Load() {
		r.t.Errorf("an acknowledgement was sent while Wait was running: %s", call.Body)
	}
}

func (r *rig) options(limit time.Duration) Options {
	return Options{Deadline: r.clock.Now().Add(limit), Now: r.clock.Now, Sleep: r.clock.Sleep}
}

// wait runs Wait with a limit and marks it done.
func (r *rig) wait(ctx context.Context, rule Rule, limit time.Duration) (Outcome, error) {
	r.waitDone.Store(false)
	out, err := Wait(ctx, r.client, batch, rule, r.options(limit))
	r.waitDone.Store(true)
	return out, err
}

func upload(extra string) []byte {
	return nt.Notification("upload", nt.HeldKey, `"public_id":"a"`+extra)
}

func eager(n int) []byte {
	entries := make([]string, n)
	for i := range entries {
		entries[i] = `{"transformation":"w_` + string(rune('1'+i)) + `","secure_url":"https://res.cloudinary.com/demo/image/upload/w_1/a.png"}`
	}
	return nt.Notification("eager", nt.HeldKey, `"public_id":"a","eager":[`+strings.Join(entries, ",")+`]`)
}

var uploadEager = Rule{Kind: KindEager, Operation: "upload", Eager: 2, NeedUpload: true}

// TestWaitFinishesOnTheRule: eager before upload, in two reads; the outcome holds both; nothing
// is acknowledged until Acknowledge, which acknowledges both once the caller has written them.
func TestWaitFinishesOnTheRule(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.fake.PublishAt(nt.Start.Add(3*time.Second), batch, eager(2))
	r.fake.PublishAt(nt.Start.Add(7*time.Second), batch, upload(""))
	out, err := r.wait(context.Background(), uploadEager, 120*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if out.State != Complete || out.Wait() != "complete" || out.Status.Upload == nil || out.Status.Eager == nil || len(out.Status.Used) != 2 {
		t.Fatalf("outcome %+v", out)
	}
	if r.fake.Pending() != 2 || len(r.fake.Acked()) != 0 {
		t.Fatalf("acknowledged during the wait: pending %d", r.fake.Pending())
	}
	if w := Acknowledge(context.Background(), r.client, &out); len(w) != 0 || r.fake.Pending() != 2 {
		t.Errorf("acknowledged what was not written: warnings %v, pending %d", w, r.fake.Pending())
	}
	out.MarkWritten(out.Status.Used...)
	if w := Acknowledge(context.Background(), r.client, &out); len(w) != 0 {
		t.Errorf("warnings %v", w)
	}
	if r.fake.Pending() != 0 {
		t.Errorf("pending after Acknowledge: %d", r.fake.Pending())
	}
	if len(out.Warnings) != 0 {
		t.Errorf("wait warnings %v", out.Warnings)
	}
}

// TestWaitReadLimits: each read waits min(60, time left less a second), at most 10 messages,
// 60 seconds of visibility, for the batch.
func TestWaitReadLimits(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.fake.PublishAt(nt.Start.Add(100*time.Second), batch, upload(""))
	if _, err := r.wait(context.Background(), Rule{Kind: KindUploadAsync, Operation: "upload"}, 120*time.Second); err != nil {
		t.Fatal(err)
	}
	calls := r.fake.Calls()
	if len(calls) != 2 {
		t.Fatalf("%d reads", len(calls))
	}
	for i, want := range []string{"60", "59"} {
		q := calls[i].Query
		if q.Get("batch_id") != batch || q.Get("wait_seconds") != want || q.Get("max_messages") != "10" || q.Get("visibility_timeout") != "60" {
			t.Errorf("read %d: %v", i, q)
		}
	}
}

// TestWaitDuplicates: a notification delivered twice, and one delivered again after its
// visibility ran out, each count once; Acknowledge sends every handle, latest first, and an
// expired older handle is not a warning.
func TestWaitDuplicates(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.fake.Publish(batch, upload(""))
	r.fake.Publish(batch, upload("")) // the same bytes twice
	r.fake.PublishAt(nt.Start.Add(70*time.Second), batch, eager(2))
	out, err := r.wait(context.Background(), uploadEager, 120*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if out.State != Complete || len(out.Status.Used) != 2 || len(out.Status.Unrecognised) != 0 {
		t.Fatalf("outcome %s, used %d, unrecognised %d", out.State, len(out.Status.Used), len(out.Status.Unrecognised))
	}
	// The upload came twice in the first read and twice more at 60 s: four handles.
	out.MarkWritten(out.Status.Used...)
	if got := out.Handles(); len(got) != 5 {
		t.Errorf("handles %v", got)
	}
	if w := Acknowledge(context.Background(), r.client, &out); len(w) != 0 {
		t.Errorf("warnings %v", w)
	}
	if r.fake.Pending() != 0 {
		t.Errorf("pending %d", r.fake.Pending())
	}
	acks := r.fake.Calls()[len(r.fake.Calls())-1]
	if acks.Body != `{"receipt_handles":["h-4","h-3","h-2","h-1","h-5"]}` {
		t.Errorf("handles not latest first: %s", acks.Body)
	}
}

// TestWaitVerificationStates: every state of the check, as the waiter treats it.
func TestWaitVerificationStates(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		setup   func(r *rig)
		signer  string
		state   State
		warning string
	}{
		{"verified", func(*rig) {}, nt.HeldKey, Complete, ""},
		{"another key", func(*rig) {}, nt.OtherKey, Complete, "Notifications were signed with another API key (ending 8765), so they were not verified."},
		{"no secret", func(r *rig) { r.client.Secret = "" }, nt.HeldKey, Complete, "Notifications were not verified: this configuration has no API secret."},
		{"not checked", func(r *rig) { r.client.NoVerify = true }, nt.HeldKey, Complete, ""},
	}
	for _, tc := range cases {
		r := newRig(t)
		tc.setup(r)
		r.fake.Publish(batch, nt.Notification("generate_archive", tc.signer, ""))
		r.fake.Publish(batch, nt.Notification("generate_archive", tc.signer, ""))
		out, err := r.wait(context.Background(), Rule{Kind: KindArchive, Operation: "generateArchive"}, 60*time.Second)
		if err != nil || out.State != tc.state {
			t.Fatalf("%s: %s %v", tc.name, out.State, err)
		}
		if tc.warning == "" && len(out.Warnings) != 0 || tc.warning != "" && (len(out.Warnings) != 1 || out.Warnings[0] != tc.warning) {
			t.Errorf("%s: warnings %q", tc.name, out.Warnings)
		}
	}
}

// TestWaitFailedCheckNeverUsed: a message that fails its check stops the wait as failed; it is
// never used, and Acknowledge never sends it.
func TestWaitFailedCheckNeverUsed(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.fake.Publish(batch, eager(2))
	r.fake.Publish(batch, upload(""), nt.BadSignature())
	out, err := r.wait(context.Background(), uploadEager, 120*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if out.State != Failed || out.Wait() != "failed" || len(out.Rejected) != 1 || out.Rejected[0].Type() != "upload" {
		t.Fatalf("outcome %+v", out)
	}
	for _, m := range out.Status.Used {
		if m.Type() == "upload" {
			t.Errorf("the failed message was used")
		}
	}
	e := out.Error()
	if e == nil || e.Code != clierr.API || !strings.Contains(e.Fix, "--no-verify") {
		t.Errorf("error %+v", e)
	}
	// Nothing written, nothing acknowledged; the message that failed its check never is.
	Acknowledge(context.Background(), r.client, &out)
	if acked := r.fake.Acked(); len(acked) != 0 {
		t.Errorf("acknowledged %q", acked)
	}
}

// TestWaitShortLimit: a limit shorter than one read shortens the read; with less than a second
// left, one read that does not wait, then TIMEOUT with what arrived and the resume command.
func TestWaitShortLimit(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.fake.Publish(batch, upload(`,"eager":[{"status":"processing"}]`))
	out, err := r.wait(context.Background(), Rule{Kind: KindUploadAsync, Operation: "upload"}, 5*time.Second)
	e := asTimeout(t, err)
	calls := r.fake.Calls()
	if len(calls) < 2 || calls[0].Query.Get("wait_seconds") != "4" || calls[len(calls)-1].Query.Get("wait_seconds") != "0" {
		t.Errorf("reads %d: first %v, last %v", len(calls), calls[0].Query, calls[len(calls)-1].Query)
	}
	if r.clock.Now().After(nt.Start.Add(5 * time.Second)) {
		t.Errorf("waited past the limit: %v", r.clock.Now().Sub(nt.Start))
	}
	if out.State != Pending || out.Wait() != "incomplete" || out.Status.Upload == nil || len(out.Status.Used) != 1 {
		t.Errorf("what arrived: %+v", out)
	}
	if e.Fix != "cld notifications receive --batch-id "+batch+" --ack" {
		t.Errorf("fix %q", e.Fix)
	}

	r = newRig(t)
	_, err = r.wait(context.Background(), Rule{Kind: KindArchive, Operation: "generateArchive"}, 500*time.Millisecond)
	_ = asTimeout(t, err)
	if calls := r.fake.Calls(); len(calls) != 1 || calls[0].Query.Get("wait_seconds") != "0" {
		t.Errorf("reads with half a second: %d", len(calls))
	}

	r = newRig(t)
	_, err = r.wait(context.Background(), Rule{Kind: KindArchive, Operation: "generateArchive"}, 0)
	_ = asTimeout(t, err)
	if len(r.fake.Calls()) != 0 {
		t.Errorf("read with no time left")
	}
}

func asTimeout(t *testing.T, err error) *clierr.Error {
	t.Helper()
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.Timeout {
		t.Fatalf("error %v, want TIMEOUT", err)
	}
	return e
}

// TestWaitRetries: 503 and dropped connections are read again after pauses, inside the limit.
func TestWaitRetries(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.fake.Publish(batch, nt.Notification("explode", nt.HeldKey, ""))
	r.fake.Fail(nt.Unavailable(), nt.Dropped(), nt.Dropped(), nt.Unavailable())
	out, err := r.wait(context.Background(), Rule{Kind: KindExplode, Operation: "explodeResource"}, 60*time.Second)
	if err != nil || out.State != Complete {
		t.Fatalf("%s %v", out.State, err)
	}
	// Pauses of 1, 2 and 4 seconds.
	if got := r.clock.Now().Sub(nt.Start); got != 7*time.Second {
		t.Errorf("clock moved %v", got)
	}

	// Failing until the time runs out: TIMEOUT, not API.
	r = newRig(t)
	for range 20 {
		r.fake.Fail(nt.Unavailable())
	}
	_, err = r.wait(context.Background(), Rule{Kind: KindExplode, Operation: "explodeResource"}, 12*time.Second)
	_ = asTimeout(t, err)
	if r.clock.Now().After(nt.Start.Add(12 * time.Second)) {
		t.Errorf("paused past the limit: %v", r.clock.Now().Sub(nt.Start))
	}
}

// TestWaitRateLimit: a stated wait that fits is waited out; one that does not is RATE_LIMITED
// with the wait and the resume command.
func TestWaitRateLimit(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.fake.Publish(batch, nt.Notification("explode", nt.HeldKey, ""))
	r.fake.Fail(nt.RateLimited(5))
	out, err := r.wait(context.Background(), Rule{Kind: KindExplode, Operation: "explodeResource"}, 60*time.Second)
	if err != nil || out.State != Complete || r.clock.Now().Sub(nt.Start) != 5*time.Second {
		t.Fatalf("%s %v after %v", out.State, err, r.clock.Now().Sub(nt.Start))
	}

	r = newRig(t)
	r.fake.Fail(nt.RateLimited(30))
	out, err = r.wait(context.Background(), Rule{Kind: KindExplode, Operation: "explodeResource"}, 10*time.Second)
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.RateLimited || e.RetryAfter == nil || *e.RetryAfter != 30 {
		t.Fatalf("error %v", err)
	}
	// The fix is the command alone; when to run it is in the message.
	if e.Fix != "cld notifications receive --batch-id "+batch+" --ack" || !strings.HasSuffix(e.Message, " Wait 30 seconds, then run the command in the fix.") {
		t.Errorf("message %q fix %q", e.Message, e.Fix)
	}
	if out.State != Pending || r.clock.Now() != nt.Start {
		t.Errorf("outcome %s, clock %v", out.State, r.clock.Now().Sub(nt.Start))
	}
}

// TestWaitRefusal: a refusal ends the wait at once with its own code.
func TestWaitRefusal(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.fake.Fail(nt.Forbidden("token has no user"))
	_, err := r.wait(context.Background(), Rule{Kind: KindExplode, Operation: "explodeResource"}, 60*time.Second)
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.Forbidden || len(r.fake.Calls()) != 1 {
		t.Errorf("error %v after %d calls", err, len(r.fake.Calls()))
	}
}

// TestWaitCancelled: a cancelled wait returns at once, with nothing acknowledged.
func TestWaitCancelled(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	r.fake.Publish(batch, upload(""))
	r.fake.OnCall = func(n int, call nt.Call) { r.guard(n, call); cancel() }
	out, err := r.wait(ctx, uploadEager, 120*time.Second)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error %v", err)
	}
	if out.State != Pending || len(r.fake.Acked()) != 0 || len(r.fake.Calls()) != 1 {
		t.Errorf("outcome %s, acked %d, calls %d", out.State, len(r.fake.Acked()), len(r.fake.Calls()))
	}
}

// TestWaitNotNeeded: nothing in the background: no read, and a warning for the upload
// notification left behind.
func TestWaitNotNeeded(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	out, err := r.wait(context.Background(), Rule{Kind: KindNone, Operation: "upload"}, 60*time.Second)
	if err != nil || out.State != Complete || out.Wait() != "not needed" || len(r.fake.Calls()) != 0 {
		t.Fatalf("%+v %v", out, err)
	}
	if len(out.Warnings) != 1 || out.Warnings[0] != notifications.NotNeededWarning(batch) {
		t.Errorf("warnings %v", out.Warnings)
	}
	out, _ = r.wait(context.Background(), Rule{Kind: KindNone, Operation: "generateArchive"}, 60*time.Second)
	if len(out.Warnings) != 0 {
		t.Errorf("archive warnings %v", out.Warnings)
	}
	if w := Acknowledge(context.Background(), r.client, &out); len(w) != 0 || len(r.fake.Calls()) != 0 {
		t.Errorf("acknowledged %v", w)
	}
}

// TestWaitUnrecognised: a message the rule does not expect is listed, left unacknowledged, and
// warned about.
func TestWaitUnrecognised(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.fake.Publish(batch, nt.Notification("multi", nt.HeldKey, ""))
	r.fake.Publish(batch, nt.Notification("explode", nt.HeldKey, ""))
	out, err := r.wait(context.Background(), Rule{Kind: KindExplode, Operation: "explodeResource"}, 60*time.Second)
	if err != nil || out.State != Complete || len(out.Status.Unrecognised) != 1 {
		t.Fatalf("%+v %v", out, err)
	}
	if len(out.Warnings) != 1 || out.Warnings[0] != notifications.UnrecognisedWarning(1, batch) {
		t.Errorf("warnings %v", out.Warnings)
	}
	out.MarkWritten(out.Status.Used...)
	Acknowledge(context.Background(), r.client, &out)
	if r.fake.Pending() != 1 {
		t.Errorf("pending %d", r.fake.Pending())
	}
}

// TestAcknowledgeWarns: messages none of whose handles was acked become one warning per
// status; the result stays complete.
func TestAcknowledgeWarns(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.fake.Publish(batch, nt.Notification("explode", nt.HeldKey, ""))
	out, err := r.wait(context.Background(), Rule{Kind: KindExplode, Operation: "explodeResource"}, 60*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	r.clock.Advance(61 * time.Second) // the handle's visibility runs out
	out.MarkWritten(out.Status.Used...)
	w := Acknowledge(context.Background(), r.client, &out)
	if len(w) != 1 || w[0] != notifications.ExpiredWarning(1, batch) || out.State != Complete {
		t.Errorf("warnings %v", w)
	}

	r = newRig(t)
	r.fake.Publish(batch, nt.Notification("explode", nt.HeldKey, ""))
	out, _ = r.wait(context.Background(), Rule{Kind: KindExplode, Operation: "explodeResource"}, 60*time.Second)
	out.MarkWritten(out.Status.Used...)
	r.fake.Fail(nt.Unauthorized("Invalid api_key"))
	if w := Acknowledge(context.Background(), r.client, &out); len(w) != 1 || !strings.Contains(w[0], "(AUTH_INVALID)") {
		t.Errorf("failed acknowledgement: %v", w)
	}
}

// TestStoppedAtEveryStep: the run is stopped after each call to the service in turn.
// Nothing is acknowledged before Wait returns; afterwards every notification not acknowledged
// is still in the service and is read again once its visibility runs out: none is lost.
func TestStoppedAtEveryStep(t *testing.T) {
	t.Parallel()
	setup := func(r *rig) {
		r.fake.Fail(nt.Unavailable())
		r.fake.Publish(batch, upload(""))
		r.fake.PublishAt(nt.Start.Add(3*time.Second), batch, eager(2))
		r.fake.PublishAt(nt.Start.Add(3*time.Second), batch, eager(2)) // a duplicate delivery
	}
	// The calls of a run that is not stopped: a 503, two reads, one acknowledgement.
	full := newRig(t)
	setup(full)
	out, err := full.wait(context.Background(), uploadEager, 120*time.Second)
	if err != nil || out.State != Complete {
		t.Fatalf("full run: %s %v", out.State, err)
	}
	out.MarkWritten(out.Status.Used...)
	Acknowledge(context.Background(), full.client, &out)
	total := len(full.fake.Calls())
	if total != 4 || full.fake.Pending() != 0 {
		t.Fatalf("full run: %d calls, %d pending", total, full.fake.Pending())
	}
	for stop := 1; stop <= total; stop++ {
		r := newRig(t)
		setup(r)
		ctx, cancel := context.WithCancel(context.Background())
		r.fake.OnCall = func(n int, call nt.Call) {
			r.guard(n, call)
			if n == stop {
				cancel()
			}
		}
		out, err := r.wait(ctx, uploadEager, 120*time.Second)
		if err == nil && ctx.Err() == nil {
			// The runner acknowledges after writing stdout, and not once cancelled.
			out.MarkWritten(out.Status.Used...)
			Acknowledge(ctx, r.client, &out)
		}
		cancel()
		acked := len(r.fake.Acked())
		if stop < total && acked != 0 {
			t.Errorf("stopped after call %d: %d acknowledged", stop, acked)
		}
		// Every notification not acknowledged is read again after its visibility.
		r.clock.Advance(61 * time.Second)
		reader := r.fake.Client(nt.HeldKey)
		again, err := reader.Receive(context.Background(), notifications.Address{BatchID: batch},
			notifications.ReceiveOptions{WaitSeconds: 0, MaxMessages: 100, Visibility: 30})
		if err != nil {
			t.Fatal(err)
		}
		if len(again)+acked != 3 {
			t.Errorf("stopped after call %d: %d read again, %d acknowledged, of 3", stop, len(again), acked)
		}
	}
}

// TestWaitFractionalLimit: with a limit that is not a whole number of seconds, the read waits
// the whole seconds that fit, so a message arriving before the limit is read; truncating the
// time left would end the wait up to two seconds early on a real clock.
func TestWaitFractionalLimit(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.fake.PublishAt(nt.Start.Add(1500*time.Millisecond), batch, upload(""))
	out, err := r.wait(context.Background(), Rule{Kind: KindUploadAsync, Operation: "upload"}, 2999*time.Millisecond)
	if err != nil || out.State != Complete {
		t.Fatalf("state %v, err %v, reads %d", out.State, err, len(r.fake.Calls()))
	}
	if q := r.fake.Calls()[0].Query; q.Get("wait_seconds") != "2" {
		t.Errorf("first read %v", q)
	}
}
