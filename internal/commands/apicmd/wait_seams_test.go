package apicmd

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications"
	nt "github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications/notifytest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications/wait"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
)

// What cld api --wait shares with cld upload --wait (internal/core/notifications/wait,
// shared.go): the limit, its start, the notice, the resume next action, and the warnings.

// TestWaitDefaultLimitFromFirstResponse: without --timeout the 120 seconds count from the first
// response, as for cld upload; the notice names the batch ID before the first read, also with
// --quiet; on TIMEOUT the resume command is the run's next action, and the warnings of the wait
// reach the run though no result does.
func TestWaitDefaultLimitFromFirstResponse(t *testing.T) {
	t.Parallel()
	r := newWaitRig(t, "explode", "explode-resource")
	r.rc.Options.Quiet = true
	r.respond = func(c apiCall) (int, []byte) {
		r.clock.Advance(30 * time.Second) // a slow first response
		return 200, []byte(`{"status":"processing","batch_id":"` + c.Params.Get("batch_id") + `"}`)
	}
	// A message signed by another key arrives; the explode notification never does.
	r.publish = func(id string) {
		r.fake.PublishAt(r.clock.Now().Add(time.Second), id, nt.Notification("upload", nt.OtherKey, `"public_id":"x"`))
	}
	r.set("resource-type", "image", "public-id", "a", "transformation", "pg_all", "wait", "true")
	_, err := r.run()
	id := r.apiCalls()[0].Params.Get("batch_id")
	// What was read stays hidden 60 seconds: the follow form of the resume command.
	resume := notifications.ResumeFollowCommand(id, 60, 2)
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.Timeout || e.Fix != notifications.ResumeFollowCommand(id, 60, 2) ||
		e.Message != "The derived pages under batch "+id+" were not reported in time. "+wait.ReappearSentence(60) {
		t.Fatalf("err %+v", err)
	}
	// The wait stops wait.AckReserve (2 s) before the limit, leaving the acknowledgement its time.
	if took := r.clock.Now().Sub(nt.Start); took < 146*time.Second || took > 148*time.Second {
		t.Errorf("the run took %v on the clock, want 30 s to the first response and 120 s of wait less the reserve", took)
	}
	want := "Waiting for the derived pages of explodeResource (batch " + id + ", up to 120 s). To read it yourself: cld notifications receive --batch-id " + id
	if !strings.Contains(r.readStderr, want) {
		t.Errorf("stderr before the first read %q, want %q", r.readStderr, want)
	}
	if a := r.rc.FailActions(); len(a) != 1 || a[0].Command != resume || a[0].Kind != output.ActionRun {
		t.Errorf("next actions %+v", a)
	}
	if w := r.rc.Warnings(); len(w) != 2 || w[0] != notifications.OtherKeyWarning(nt.OtherKey) ||
		w[1] != notifications.UnrecognisedWarning(1, id) {
		t.Errorf("warnings %q", w)
	}
}

// TestWaitTimeoutCountsFromStart: with --timeout the limit bounds the whole command, the first
// request included.
func TestWaitTimeoutCountsFromStart(t *testing.T) {
	t.Parallel()
	r := newWaitRig(t, "explode", "explode-resource")
	r.respond = func(c apiCall) (int, []byte) {
		r.clock.Advance(2 * time.Second)
		return 200, []byte(`{"status":"processing","batch_id":"` + c.Params.Get("batch_id") + `"}`)
	}
	r.rc.Options.Timeout, r.rc.Options.TimeoutSet = 5*time.Second, true
	r.set("resource-type", "image", "public-id", "a", "transformation", "pg_all", "wait", "true")
	if _, err := r.run(); !isCode(err, clierr.Timeout) {
		t.Fatalf("err %v", err)
	}
	if took := r.clock.Now().Sub(nt.Start); took > 5*time.Second {
		t.Errorf("the run took %v on the clock, more than --timeout 5", took)
	}
	if !strings.Contains(r.readStderr, "up to 3 s") {
		t.Errorf("notice %q, want the 3 seconds left", r.readStderr)
	}
}

func isCode(err error, code clierr.Code) bool {
	var e *clierr.Error
	return errors.As(err, &e) && e.Code == code
}

// laterClock returns a clock that reads at the first call, then later on: time spent between
// the start of the command and its first request.
func laterClock(at time.Time, later time.Duration) func() time.Time {
	var mu sync.Mutex
	calls := 0
	return func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls == 1 {
			return at
		}
		return at.Add(later)
	}
}

// TestWaitFirstRequestBounded: with --timeout the first request ends by the deadline counted
// from the start of the command, not --timeout after it is sent.
func TestWaitFirstRequestBounded(t *testing.T) {
	t.Parallel()
	r := newWaitRig(t, "explode", "explode-resource")
	r.rc.Now = laterClock(nt.Start, 1500*time.Millisecond)
	r.respond = func(c apiCall) (int, []byte) {
		return 200, []byte(`{"status":"processing","batch_id":"` + c.Params.Get("batch_id") + `"}`)
	}
	r.publish = func(id string) { r.fake.Publish(id, nt.Notification("explode", nt.HeldKey, "")) }
	r.rc.Options.Timeout, r.rc.Options.TimeoutSet = 2*time.Second, true
	r.set("resource-type", "image", "public-id", "a", "transformation", "pg_all", "wait", "true")
	if _, err := r.run(); err != nil {
		t.Fatal(err)
	}
	if len(r.left) != 1 || r.left[0] > time.Second {
		t.Errorf("the first request's limit %v, want the half second left of --timeout 2", r.left)
	}
}

// TestWaitFirstRequestNotAnswered: a first request that runs out of the time limit names the
// limit given and the batch ID it was sent under and says what to do either way; the fix is the
// resume command alone. The
// stand-in holds it until its 50-millisecond limit ends: the only real time the test spends.
func TestWaitFirstRequestNotAnswered(t *testing.T) {
	t.Parallel()
	r := newWaitRig(t, "explode", "explode-resource")
	r.rc.Now = laterClock(nt.Start, 1950*time.Millisecond)
	r.hang = true
	r.rc.Options.Timeout, r.rc.Options.TimeoutSet = 2*time.Second, true
	r.set("resource-type", "image", "public-id", "a", "transformation", "pg_all", "wait", "true", "batch-id", "my-batch")
	_, err := r.run()
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.Timeout ||
		e.Message != "The request was not answered within the time limit of 2 seconds (--timeout); it may have been accepted under batch my-batch. "+
			"If it was, the command in the fix reads its notifications; if not, run the same command again with a longer --timeout." ||
		e.Fix != "cld notifications receive --batch-id my-batch --ack" {
		t.Fatalf("err %+v", err)
	}
	if len(r.fake.Calls()) != 0 {
		t.Error("read after the first request failed")
	}
}
