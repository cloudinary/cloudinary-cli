package upload

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
)

// lateEager answers with eager work whose upload notification arrives after 2 seconds and
// whose eager notification arrives only after late.
func lateEager(late time.Duration) func(r *waitRig, n int, s sent) (int, string) {
	return func(r *waitRig, _ int, s sent) (int, string) {
		id := strings.TrimSuffix(s.fileName, ".png")
		b := s.fields["batch_id"]
		r.fake.PublishAt(r.clock.Now().Add(2*time.Second), b, uploadNote(id, processing("w_10")))
		r.fake.PublishAt(r.clock.Now().Add(late), b, eagerNote(id, finished(id, "w_10")))
		return 200, asset(id, processing("w_10"))
	}
}

// With no --timeout the wait gives up 120 seconds after the first response: TIMEOUT, the batch
// shape with wait incomplete and what arrived, the resume command as fix and next action.
// The upload notification that arrived reports the asset the item carries: it is acknowledged
// once the result is written, and the resume command returns only the late eager notification,
// which was never read. The wait stops wait.AckReserve (2 s) before the limit.
func TestWaitDefaultLimit(t *testing.T) {
	r := newWaitRig(t, lateEager(10*time.Minute))
	f := write(t, t.TempDir(), "shoe.png", "PNG")
	start := r.clock.Now()
	res, err := parsed(t, "--wait", "--param", "eager=w_10").Run(r.rc, []string{f})
	if err != nil {
		t.Fatal(err)
	}
	if took := r.clock.Now().Sub(start); took < 116*time.Second || took > 118*time.Second {
		t.Errorf("waited %v, want 120 s less the 2 s reserve", took)
	}
	id := r.api.reqs[0].fields["batch_id"]
	resume := "cld notifications receive --batch-id " + id + " --ack"
	if res.Kind != output.KindBatch || res.Stop == nil || res.Stop.Code != clierr.Timeout || res.Stop.Fix != resume {
		t.Fatalf("result %+v stop %+v", res, res.Stop)
	}
	if len(res.NextActions) != 1 || res.NextActions[0].Command != resume || res.NextActions[0].Kind != output.ActionRun {
		t.Errorf("next actions %+v", res.NextActions)
	}
	it := res.Items[0]
	rec := output.Record{Fields: it.Fields}
	if it.OK || it.Error.Code != string(clierr.Timeout) ||
		it.Error.Message != "The eager transformations of "+f+" were not reported within 120 seconds." {
		t.Errorf("item %+v", it.Error)
	}
	if rec.ID() != "" || fieldOf(t, rec, "public_id") != "shoe" || fieldOf(t, rec, FieldWait) != "incomplete" ||
		fieldOf(t, rec, FieldBatchID) != id || !strings.Contains(asJSON(t, fieldOf(t, rec, FieldEager)), `"status":"processing"`) {
		t.Errorf("fields %s", asJSON(t, rec))
	}
	for _, tip := range res.Tips {
		if strings.Contains(tip, "Run the same command again") {
			t.Errorf("tip %q", tip)
		}
	}
	if len(r.fake.Acked()) != 0 {
		t.Fatal("acknowledged before the result was written")
	}
	r.after(res)
	if acked := r.fake.Acked(); len(acked) != 1 || !strings.Contains(string(acked[0]), `"notification_type":"upload"`) || r.fake.Pending() != 1 {
		t.Errorf("acked %q, pending %d", acked, r.fake.Pending())
	}
}

// --timeout replaces the default and bounds the whole command.
func TestWaitTimeoutFlag(t *testing.T) {
	r := newWaitRig(t, lateEager(10*time.Minute))
	r.rc.Options.Timeout, r.rc.Options.TimeoutSet = 5*time.Second, true
	f := write(t, t.TempDir(), "shoe.png", "PNG")
	start := r.clock.Now()
	res, err := parsed(t, "--wait", "--param", "eager=w_10").Run(r.rc, []string{f})
	if err != nil {
		t.Fatal(err)
	}
	if took := r.clock.Now().Sub(start); took > 5*time.Second {
		t.Errorf("the command took %v of the clock, past --timeout 5", took)
	}
	if res.Stop == nil || res.Stop.Code != clierr.Timeout || !strings.Contains(res.Items[0].Error.Message, "within 5 seconds") {
		t.Errorf("stop %+v item %+v", res.Stop, res.Items[0].Error)
	}
	if !strings.Contains(r.stderr.String(), "up to 5 s") {
		t.Errorf("stderr %q", r.stderr.String())
	}
}

// The batch ID is on stderr before the first read.
func TestWaitBatchIDShownBeforeFirstRead(t *testing.T) {
	r := newWaitRig(t, eagerReply)
	var once sync.Once
	var before string
	r.route.onRead = func() { once.Do(func() { before = r.stderr.String() }) }
	f := write(t, t.TempDir(), "shoe.png", "PNG")
	if _, err := parsed(t, "--wait", "--param", "eager=w_10|w_20").Run(r.rc, []string{f}); err != nil {
		t.Fatal(err)
	}
	id := r.api.reqs[0].fields["batch_id"]
	if !strings.Contains(before, "Waiting for the eager transformations of "+f+" (batch "+id+", up to 120 s). To read it yourself: cld notifications receive --batch-id "+id) {
		t.Errorf("stderr before the first read %q", before)
	}
}

// An interrupt while waiting: CANCELLED, no result, nothing acknowledged. The upload
// notification was read, so it stays hidden 60 seconds: the fix and the next action are the
// follow form of the resume command, which returns it when run at once.
func TestWaitInterrupted(t *testing.T) {
	r := newWaitRig(t, lateEager(10*time.Minute))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.rc.Ctx = ctx
	reads := 0
	r.route.onRead = func() {
		if reads++; reads == 2 {
			cancel()
		}
	}
	f := write(t, t.TempDir(), "shoe.png", "PNG")
	res, err := parsed(t, "--wait", "--param", "eager=w_10").Run(r.rc, []string{f})
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.Cancelled {
		t.Fatalf("err %v result %+v", err, res)
	}
	id := r.api.reqs[0].fields["batch_id"]
	follow := "cld notifications receive --batch-id " + id + " --ack --follow --count 2 --timeout 70"
	if e.Fix != follow || !strings.Contains(e.Message, "reappear within 60 seconds") {
		t.Errorf("error %+v", e)
	}
	if a := r.rc.FailActions(); len(a) != 1 || a[0].Command != follow {
		t.Errorf("next actions %+v", a)
	}
	if strings.Contains(r.route.sequence(), "a") || len(r.fake.Acked()) != 0 {
		t.Errorf("requests %q", r.route.sequence())
	}
}

// A failed first request is reported as without --wait, and nothing is read.
func TestWaitFirstRequestFails(t *testing.T) {
	r := newWaitRig(t, func(*waitRig, int, sent) (int, string) {
		return 400, `{"error":{"message":"Invalid transformation"}}`
	})
	f := write(t, t.TempDir(), "shoe.png", "PNG")
	res, err := parsed(t, "--wait", "--param", "eager=bogus").Run(r.rc, []string{f})
	if err != nil {
		t.Fatal(err)
	}
	if r.route.sequence() != "u" {
		t.Errorf("requests %q", r.route.sequence())
	}
	if res.Kind != output.KindBatch || res.Items[0].OK || res.Items[0].Error.Code == string(clierr.Timeout) || res.Stop != nil {
		t.Errorf("result %+v", res)
	}
	if _, ok := (output.Record{Fields: res.Items[0].Fields}).Get(FieldWait); ok {
		t.Error("a file that was not accepted has no wait")
	}
	if strings.Contains(r.stderr.String(), "Waiting for") {
		t.Errorf("stderr %q", r.stderr.String())
	}
}
