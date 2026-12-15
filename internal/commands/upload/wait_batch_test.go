package upload

import (
	"bytes"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
)

// Scenario 7: each file gets <id>.<n>; every file is sent before the first read; each file's
// wait reads only its own batch ID.
func TestWaitSeveralFilesBatchIDs(t *testing.T) {
	r := newWaitRig(t, eagerReply)
	dir := t.TempDir()
	files := []string{write(t, dir, "a.png", "A"), write(t, dir, "b.png", "B"), write(t, dir, "c.png", "C")}
	o := parsed(t, "--wait", "--param", "eager=w_10|w_20")
	o.batchRand = bytes.NewReader(make([]byte, 16))
	res, err := o.Run(r.rc, files)
	if err != nil {
		t.Fatal(err)
	}
	base := "cld-AAAAAAAAAAAAAAAAAAAAAA"
	for i, req := range r.api.reqs {
		if want := fmt.Sprintf("%s.%d", base, i+1); req.fields["batch_id"] != want {
			t.Errorf("file %d sent batch_id %q, want %q", i+1, req.fields["batch_id"], want)
		}
	}
	if seq := r.route.sequence(); !strings.HasPrefix(seq, "uuur") || strings.Contains(strings.TrimPrefix(seq, "uuu"), "u") {
		t.Errorf("requests %q: every file must be sent before the first read", seq)
	}
	if res.Kind != output.KindList || len(res.Records) != 3 {
		t.Fatalf("result %+v", res)
	}
	for i, rec := range res.Records {
		if fieldOf(t, rec, FieldBatchID) != fmt.Sprintf("%s.%d", base, i+1) || fieldOf(t, rec, FieldWait) != "complete" {
			t.Errorf("record %d %s", i, asJSON(t, rec))
		}
	}
	r.after(res)
	if r.fake.Pending() != 0 {
		t.Errorf("%d left", r.fake.Pending())
	}
}

// At most 8 batch IDs are read at once.
func TestWaitAtMostEightReads(t *testing.T) {
	r := newWaitRig(t, eagerReply)
	var mu sync.Mutex
	cond := sync.NewCond(&mu)
	inFlight, most, started := 0, 0, 0
	const n = 10
	r.route.onRead = func() {
		mu.Lock()
		started++
		inFlight++
		most = max(most, inFlight)
		cond.Broadcast()
		// Hold each read until 8 are in flight, or every file has started one.
		for inFlight < maxWaits && started < n {
			cond.Wait()
		}
		inFlight--
		mu.Unlock()
	}
	dir := t.TempDir()
	var files []string
	for i := range n {
		files = append(files, write(t, dir, fmt.Sprintf("f%d.png", i), "X"))
	}
	res, err := parsed(t, "--wait", "--param", "eager=w_10|w_20").Run(r.rc, files)
	if err != nil {
		t.Fatal(err)
	}
	if most != maxWaits {
		t.Errorf("at most %d reads at once, want %d", most, maxWaits)
	}
	if len(res.Records) != n {
		t.Errorf("result %+v", res)
	}
}

// One time limit for the run; mixed outcomes: one complete, one failed eager, one never
// reported. The run stops with TIMEOUT (the incomplete file), and every file has its state.
func TestWaitSeveralFilesMixed(t *testing.T) {
	r := newWaitRig(t, func(r *waitRig, n int, s sent) (int, string) {
		id := strings.TrimSuffix(s.fileName, ".png")
		b := s.fields["batch_id"]
		// The finished files' notifications are there at once: only the slow file's reads wait,
		// so only they move the stand-in's clock, and the other files are read in time.
		switch id {
		case "ok":
			r.fake.Publish(b, uploadNote(id, processing("w_10")))
			r.fake.Publish(b, eagerNote(id, finished(id, "w_10")))
			return 200, asset(id, processing("w_10"))
		case "bad":
			r.fake.Publish(b, uploadNote(id, processing("e_bogus")))
			r.fake.Publish(b, eagerNote(id, `[{"status":"failed","reason":"Invalid transformation","transformation":"e_bogus"}]`))
			return 200, asset(id, processing("e_bogus"))
		}
		r.fake.PublishAt(r.clock.Now().Add(2*time.Second), b, uploadNote(id, processing("w_10")))
		return 200, asset(id, processing("w_10"))
	})
	dir := t.TempDir()
	files := []string{write(t, dir, "ok.png", "1"), write(t, dir, "bad.png", "2"), write(t, dir, "slow.png", "3")}
	r.rc.Options.Timeout, r.rc.Options.TimeoutSet = 30*time.Second, true
	res, err := parsed(t, "--wait", "--param", "eager=w_10").Run(r.rc, files)
	if err != nil {
		t.Fatal(err)
	}
	// The stand-in's clock is shared by the concurrent reads and jumps when one waits, so the
	// limit is checked through what the run reports rather than through the clock.
	if it := res.Items[2]; it.Error == nil || !strings.HasSuffix(it.Error.Message, "within 30 seconds.") {
		t.Errorf("slow file %+v", it.Error)
	}
	if res.Kind != output.KindBatch || len(res.Items) != 3 {
		t.Fatalf("result %+v", res)
	}
	want := []struct {
		ok   bool
		code clierr.Code
		wait string
	}{{true, "", "complete"}, {false, clierr.API, "failed"}, {false, clierr.Timeout, "incomplete"}}
	for i, w := range want {
		it := res.Items[i]
		rec := output.Record{Fields: it.Fields}
		if it.OK != w.ok || (it.Error != nil) == w.ok || (it.Error != nil && it.Error.Code != string(w.code)) || fieldOf(t, rec, FieldWait) != w.wait {
			t.Errorf("item %d: %+v %+v %s", i, it, it.Error, asJSON(t, rec))
		}
	}
	if res.Stop == nil || res.Stop.Code != clierr.Timeout || !strings.Contains(res.Stop.Fix, "--batch-id "+r.api.reqs[2].fields["batch_id"]) {
		t.Errorf("stop %+v", res.Stop)
	}
}

// Mixed outcomes without a timeout: PARTIAL (a failed item, no Stop).
func TestWaitSeveralFilesPartial(t *testing.T) {
	r := newWaitRig(t, func(r *waitRig, n int, s sent) (int, string) {
		id := strings.TrimSuffix(s.fileName, ".png")
		if id == "bad" {
			b := s.fields["batch_id"]
			r.fake.PublishAt(r.clock.Now().Add(2*time.Second), b, uploadNote(id, processing("e_bogus")))
			r.fake.PublishAt(r.clock.Now().Add(3*time.Second), b, eagerNote(id, `[{"status":"failed","reason":"Invalid transformation","transformation":"e_bogus"}]`))
			return 200, asset(id, processing("e_bogus"))
		}
		return eagerReply(r, n, s)
	})
	dir := t.TempDir()
	files := []string{write(t, dir, "ok.png", "1"), write(t, dir, "bad.png", "2")}
	res, err := parsed(t, "--wait", "--param", "eager=w_10").Run(r.rc, files)
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != output.KindBatch || res.Stop != nil || !res.Items[0].OK || res.Items[1].OK {
		t.Errorf("result %+v", res)
	}
	for _, tip := range res.Tips {
		if strings.Contains(tip, "Run the same command again") {
			t.Errorf("tip %q: a failed wait is not retried by uploading again", tip)
		}
	}
}

// A user's batch ID with several files is USAGE before any request.
func TestWaitUserBatchIDSeveralFiles(t *testing.T) {
	r := newWaitRig(t, eagerReply)
	dir := t.TempDir()
	files := []string{write(t, dir, "a.png", "A"), write(t, dir, "b.png", "B")}
	_, err := parsed(t, "--wait", "--param", "batch_id=mine").Run(r.rc, files)
	if errCode(err) != clierr.Usage || r.route.sequence() != "" {
		t.Errorf("err %v requests %q", err, r.route.sequence())
	}
	// Without --wait the parameter is passed on, as any other.
	r = newWaitRig(t, func(*waitRig, int, sent) (int, string) { return 200, asset("x", "") })
	if _, err := parsed(t, "--param", "batch_id=mine").Run(r.rc, files); err != nil {
		t.Errorf("without --wait: %v", err)
	}
}
