package wait

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications"
	nt "github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications/notifytest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// What a wait acknowledges, how long it reads,
// and how long its reads hide what they return.

// deadlines records the deadline of each request's context, then sends it to the stand-in.
type deadlines struct {
	fake *nt.Fake
	mu   sync.Mutex
	left []time.Duration // the real time left on each request's context when it was sent
}

func (d *deadlines) Do(req *http.Request) (*http.Response, error) {
	if dl, ok := req.Context().Deadline(); ok {
		d.mu.Lock()
		d.left = append(d.left, time.Until(dl))
		d.mu.Unlock()
	}
	return d.fake.Do(req)
}

// TestWaitReadBoundedByTimeLeft: a read's own request limit is the time left when that is less
// than the read's wait plus its margin, so a read that hangs cannot outlast the limit.
func TestWaitReadBoundedByTimeLeft(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	d := &deadlines{fake: r.fake}
	r.client.Transport.(*transport.Client).HTTP = d
	r.fake.Publish(batch, nt.Notification("explode", nt.HeldKey, ""))
	if _, err := r.wait(context.Background(), Rule{Kind: KindExplode, Operation: "explodeResource"}, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	// The read waits 1 second; uncapped its request limit would be 16 seconds.
	if len(d.left) != 1 || d.left[0] > 3*time.Second {
		t.Errorf("request limits %v, want at most the 2 seconds left", d.left)
	}
}

// TestWaitRetriesUntilTheLimit: 5xx answers are read again until the limit, a long pause being
// shortened to leave a last read, rather than giving up when the next pause does not fit.
func TestWaitRetriesUntilTheLimit(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.fake.Publish(batch, nt.Notification("explode", nt.HeldKey, ""))
	r.fake.Fail(nt.Unavailable(), nt.Unavailable(), nt.Unavailable())
	// Reads at 0, 1 and 3 seconds fail; the 4-second pause does not fit in the 3 left, so the
	// last read is at 5 seconds, and it finds the notification.
	out, err := r.wait(context.Background(), Rule{Kind: KindExplode, Operation: "explodeResource"}, 6*time.Second)
	if err != nil || out.State != Complete {
		t.Fatalf("state %s, err %v after %v", out.State, err, r.clock.Now().Sub(nt.Start))
	}
	if got := r.clock.Now().Sub(nt.Start); got != 5*time.Second {
		t.Errorf("last read at %v, want 5 s", got)
	}
}

// TestWaitRejectedDuplicateNeverAcknowledged: a copy of an accepted message that
// fails its signature check is rejected, and its handle is never sent with the accepted copy's.
func TestWaitRejectedDuplicateNeverAcknowledged(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.fake.Publish(batch, upload(""))
	r.fake.Publish(batch, upload(""), nt.BadSignature())
	out, _ := r.wait(context.Background(), Rule{Kind: KindUploadAsync, Operation: "upload"}, 30*time.Second)
	if out.State != Failed || len(out.Rejected) != 1 {
		t.Fatalf("state %s, rejected %d", out.State, len(out.Rejected))
	}
	for _, hs := range out.handles {
		for _, h := range hs {
			if h == out.Rejected[0].Handle {
				t.Errorf("the rejected copy's handle %s is kept for acknowledging", h)
			}
		}
	}
}

// TestOnlyWrittenAcknowledged: a wait that timed out acknowledges only what
// its caller marked as written; what it read and the caller did not write is left for the
// resume command, which returns it once it reappears.
func TestOnlyWrittenAcknowledged(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.fake.Publish(batch, upload(`,"eager":[{"status":"processing"}]`))
	out, err := r.wait(context.Background(), Rule{Kind: KindUploadAsync, Operation: "upload"}, 4*time.Second)
	e := asTimeout(t, err)
	if out.Status.Upload == nil {
		t.Fatal("the upload notification was not read")
	}
	// The upload arrived: what is missing is the eager work.
	if e.Message != "The eager transformations under batch "+batch+" were not reported in time." {
		t.Errorf("message %q", e.Message)
	}
	if h := out.Handles(); len(h) != 0 {
		t.Errorf("handles to acknowledge %v", h)
	}
	if w := Acknowledge(context.Background(), r.client, &out); len(w) != 0 || len(r.fake.Acked()) != 0 {
		t.Errorf("acknowledged %d, warnings %v", len(r.fake.Acked()), w)
	}
	if out.LeftHidden() != 1 || out.Reappear() != ReappearSentence(60) {
		t.Errorf("left hidden %d, %q", out.LeftHidden(), out.Reappear())
	}
	r.clock.Advance(61 * time.Second)
	again, err := r.fake.Client(nt.HeldKey).Receive(context.Background(), notifications.Address{BatchID: batch},
		notifications.ReceiveOptions{MaxMessages: 10, Visibility: 30})
	if err != nil || len(again) != 1 {
		t.Errorf("the resume read got %d, %v", len(again), err)
	}

	// Written, it is acknowledged though the wait did not finish.
	r = newRig(t)
	r.fake.Publish(batch, upload(`,"eager":[{"status":"processing"}]`))
	out, err = r.wait(context.Background(), Rule{Kind: KindUploadAsync, Operation: "upload"}, 4*time.Second)
	_ = asTimeout(t, err)
	out.MarkWritten(*out.Status.Upload)
	if w := Acknowledge(context.Background(), r.client, &out); len(w) != 0 || len(r.fake.Acked()) != 1 || r.fake.Pending() != 0 {
		t.Errorf("acknowledged %d, warnings %v", len(r.fake.Acked()), w)
	}
	if out.LeftHidden() != 0 || out.Reappear() != "" {
		t.Errorf("left hidden %d, %q", out.LeftHidden(), out.Reappear())
	}
}

// TestWaitVisibilityCoversAckBy: with AckBy, each read hides its messages until then, within
// 60 and 600 seconds, so a caller that acknowledges after its other waits still holds current
// handles; Hidden is the longest.
func TestWaitVisibilityCoversAckBy(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		ackBy time.Duration
		want  string
	}{{150 * time.Second, "150"}, {10 * time.Second, "60"}, {2000 * time.Second, "600"}} {
		r := newRig(t)
		r.fake.Publish(batch, nt.Notification("explode", nt.HeldKey, ""))
		opts := r.options(120 * time.Second)
		opts.AckBy = nt.Start.Add(c.ackBy)
		out, err := Wait(context.Background(), r.client, batch, Rule{Kind: KindExplode, Operation: "explodeResource"}, opts)
		if err != nil {
			t.Fatal(err)
		}
		if got := r.fake.Calls()[0].Query.Get("visibility_timeout"); got != c.want {
			t.Errorf("AckBy +%v: visibility %s, want %s", c.ackBy, got, c.want)
		}
		if strconv.Itoa(out.Hidden) != c.want {
			t.Errorf("Hidden %d, want %s", out.Hidden, c.want)
		}
	}
}

// TestWaitTurns: with Turn, every read takes a turn and ends it once answered; ReadWait keeps
// each read short.
func TestWaitTurns(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.fake.PublishAt(nt.Start.Add(25*time.Second), batch, nt.Notification("explode", nt.HeldKey, ""))
	taken, held := 0, 0
	opts := r.options(120 * time.Second)
	opts.ReadWait = 10
	opts.Turn = func(context.Context) (func(), error) {
		taken++
		held++
		if held != 1 {
			t.Errorf("%d turns held at once", held)
		}
		return func() { held-- }, nil
	}
	if _, err := Wait(context.Background(), r.client, batch, Rule{Kind: KindExplode, Operation: "explodeResource"}, opts); err != nil {
		t.Fatal(err)
	}
	calls := r.fake.Calls()
	if taken != len(calls) || held != 0 || len(calls) != 3 {
		t.Errorf("%d turns for %d reads, %d still held", taken, len(calls), held)
	}
	for _, c := range calls {
		if c.Query.Get("wait_seconds") != "10" {
			t.Errorf("read waited %s", c.Query.Get("wait_seconds"))
		}
	}
}

// TestAcknowledgeAllOnce: the outcomes of several waits are acknowledged in one request, and
// only what the caller wrote.
func TestAcknowledgeAllOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	rule := Rule{Kind: KindExplode, Operation: "explodeResource"}
	var outs []*Outcome
	for _, id := range []string{"b-1", "b-2", "b-3"} {
		if id != "b-3" {
			r.fake.Publish(id, nt.Notification("explode", nt.HeldKey, `"public_id":"`+id+`"`))
		}
		out, _ := Wait(context.Background(), r.client, id, rule, r.options(2*time.Second))
		out.MarkWritten(out.Status.Used...)
		outs = append(outs, &out)
	}
	r.waitDone.Store(true)
	before := len(r.fake.Calls())
	if w := AcknowledgeAll(context.Background(), r.client, outs); len(w) != 0 {
		t.Errorf("warnings %v", w)
	}
	if n := len(r.fake.Calls()) - before; n != 1 || len(r.fake.Acked()) != 2 {
		t.Errorf("%d acknowledgements, %d acknowledged", n, len(r.fake.Acked()))
	}
}

// TestAckContext: the acknowledgement is bounded by the time left to the deadline and nothing
// more (the limit bounds the whole command); once the deadline has passed it is over at once.
// A floor of 5 seconds would let it overrun the limit.
func TestAckContext(t *testing.T) {
	t.Parallel()
	now := time.Unix(1000, 0)
	clock := func() time.Time { return now }
	for _, c := range []struct {
		deadline time.Duration
		want     time.Duration
	}{{30 * time.Second, 30 * time.Second}, {time.Second, time.Second}} {
		ctx, cancel := AckContext(context.Background(), now.Add(c.deadline), clock)
		dl, ok := ctx.Deadline()
		cancel()
		if left := time.Until(dl); !ok || left > c.want || left < c.want-2*time.Second {
			t.Errorf("deadline +%v: %v left, want %v", c.deadline, left, c.want)
		}
	}
	ctx, cancel := AckContext(context.Background(), now.Add(-time.Second), clock)
	defer cancel()
	if ctx.Err() == nil {
		t.Error("an acknowledgement after the deadline may still be sent")
	}
}

// TestAckReserve: a tenth of the limit is kept for the acknowledgement, at most 2 seconds; the
// reads stop that much before the deadline.
func TestAckReserve(t *testing.T) {
	t.Parallel()
	for limit, want := range map[time.Duration]time.Duration{
		120 * time.Second: 2 * time.Second, 20 * time.Second: 2 * time.Second,
		4 * time.Second: 400 * time.Millisecond, time.Second: 100 * time.Millisecond,
	} {
		if got := AckReserve(limit); got != want {
			t.Errorf("AckReserve(%v) = %v, want %v", limit, got, want)
		}
	}
	d := time.Unix(1000, 0)
	if got := ReadDeadline(d, 4*time.Second); !got.Equal(d.Add(-400 * time.Millisecond)) {
		t.Errorf("ReadDeadline = %v", got)
	}
}
