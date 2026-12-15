package upload

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications"
	nt "github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications/notifytest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications/wait"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	engine "github.com/cloudinary/cloudinary-cli/v2/internal/core/upload"
)

// Deadlines of cld upload --wait: parts, lapsed handles and uploads that may have been accepted.

// --timeout bounds a file sent in parts as one deadline. Each part takes 2
// seconds of the clock and the limit is 3: the first part is sent with the 3 seconds as its
// limit, the second with the 1 second left, and no part, nor a retry of one, is sent once the
// limit has passed. Before the fix each part (and each retry) had the 3 seconds again.
func TestWaitTimeoutBoundsEveryPart(t *testing.T) {
	size := 3*int(engine.MinPartSize) + 1000
	r := newWaitRig(t, func(r *waitRig, _ int, s sent) (int, string) {
		r.clock.Advance(2 * time.Second)
		if strings.HasSuffix(s.header.Get("Content-Range"), fmt.Sprintf("-%d/%d", size-1, size)) {
			return 200, asset("big", processing("w_10"))
		}
		return 200, fmt.Sprintf(`{"done":false,"bytes":%d,"public_id":"big"}`, engine.MinPartSize)
	})
	d := &deadlineDoer{next: r.route}
	r.rc.HTTP = d
	r.rc.Options.Timeout, r.rc.Options.TimeoutSet = 3*time.Second, true
	f := write(t, t.TempDir(), "big.bin", strings.Repeat("x", size))
	o := parsed(t, "--wait", "--param", "eager=w_10", "--part-size", fmt.Sprint(engine.MinPartSize))
	o.threshold = 1 << 20
	res, err := o.Run(r.rc, []string{f})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.left) != 2 || d.left[0] > 3*time.Second || d.left[1] > time.Second || d.left[1] <= 0 {
		t.Errorf("part request limits %v, want 3 s, then the 1 s left, then nothing sent", d.left)
	}
	if res.Stop == nil || res.Stop.Code != clierr.Timeout || len(res.Items) != 1 || res.Items[0].OK {
		t.Fatalf("result %+v", res)
	}
	if got := r.clock.Now().Sub(nt.Start); got > 4*time.Second {
		t.Errorf("the run took %v of the clock with a limit of 3 seconds", got)
	}
}

// hungAck holds every acknowledgement until its context ends (a service that does not answer),
// recording the real time that context allowed. An acknowledgement with no limit at all is
// refused at once, so a run that does not bound it fails the test rather than hanging it.
type hungAck struct {
	next interface {
		Do(*http.Request) (*http.Response, error)
	}
	mu      sync.Mutex
	left    []time.Duration
	nolimit int
}

func (h *hungAck) Do(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodPost || !strings.HasPrefix(req.URL.Path, "/v2/notifications/") {
		return h.next.Do(req)
	}
	dl, ok := req.Context().Deadline()
	h.mu.Lock()
	defer h.mu.Unlock()
	if !ok {
		h.nolimit++
		return nil, errors.New("an acknowledgement with no time limit")
	}
	h.left = append(h.left, time.Until(dl))
	h.mu.Unlock()
	<-req.Context().Done()
	h.mu.Lock()
	return nil, req.Context().Err()
}

// --timeout bounds the acknowledgement too, with no floor beyond
// it. The first response takes 3.55 seconds of a 4-second limit; the wait reads until 0.4
// seconds before the limit (wait.AckReserve) and finishes; the acknowledgement that does not
// answer is given the 0.45 seconds left, then becomes a warning, and the result stays complete.
// Before the fix it was given at least 5 seconds; an acknowledgement sent without the bounded
// context has no limit at all.
func TestWaitHungAcknowledgementBounded(t *testing.T) {
	r := newWaitRig(t, func(r *waitRig, _ int, s sent) (int, string) {
		r.clock.Advance(3550 * time.Millisecond)
		id := strings.TrimSuffix(s.fileName, ".png")
		b := s.fields["batch_id"]
		r.fake.Publish(b, uploadNote(id, processing("w_10")))
		r.fake.Publish(b, eagerNote(id, finished(id, "w_10")))
		return 200, asset(id, processing("w_10"))
	})
	h := &hungAck{next: r.route}
	r.rc.HTTP = h
	r.rc.Options.Timeout, r.rc.Options.TimeoutSet = 4*time.Second, true
	f := write(t, t.TempDir(), "shoe.png", "PNG")
	res, err := parsed(t, "--wait", "--param", "eager=w_10").Run(r.rc, []string{f})
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != output.KindList || res.Stop != nil {
		t.Fatalf("result %+v", res)
	}
	start := time.Now()
	w := r.after(res)
	took := time.Since(start)
	if h.nolimit != 0 || len(h.left) != 1 || h.left[0] > 450*time.Millisecond {
		t.Errorf("acknowledgement limits %v (%d with none), want the 0.45 s left", h.left, h.nolimit)
	}
	if took > 3*time.Second {
		t.Errorf("the acknowledgement took %v", took)
	}
	if len(w) != 1 || !strings.Contains(w[0], "(TIMEOUT)") {
		t.Errorf("warnings %v", w)
	}
}

// With a limit above wait.MaxCurrentLimit (595 s), a file that finished early can
// find its handles lapsed when every wait is over (the service hides a message 600 seconds at
// most). The run still succeeds; the warning says the messages stay under that file's batch
// ID, which nothing else reads, and lapse after 24 hours.
func TestWaitLongLimitExpiredHandles(t *testing.T) {
	if wait.MaxCurrentLimit != 595*time.Second {
		t.Errorf("MaxCurrentLimit %v, the guide says 595 seconds", wait.MaxCurrentLimit)
	}
	r := newWaitRig(t, func(r *waitRig, _ int, s sent) (int, string) {
		id := strings.TrimSuffix(s.fileName, ".png")
		b := s.fields["batch_id"]
		late := time.Second
		if id == "slow" {
			late = 650 * time.Second
		}
		r.fake.PublishAt(nt.Start.Add(time.Second), b, uploadNote(id, processing("w_10")))
		r.fake.PublishAt(nt.Start.Add(late), b, eagerNote(id, finished(id, "w_10")))
		return 200, asset(id, processing("w_10"))
	})
	base := "cld-AAAAAAAAAAAAAAAAAAAAAA"
	r.rc.HTTP = &readGate{next: r.route, first: base + ".1", then: base + ".2", done: make(chan struct{})}
	r.rc.Options.Timeout, r.rc.Options.TimeoutSet = 700*time.Second, true
	dir := t.TempDir()
	o := parsed(t, "--wait", "--param", "eager=w_10")
	o.batchRand = bytes.NewReader(make([]byte, 16))
	res, err := o.Run(r.rc, []string{write(t, dir, "fast.png", "1"), write(t, dir, "slow.png", "2")})
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != output.KindList || res.Stop != nil {
		t.Fatalf("result %+v", res)
	}
	w := r.after(res)
	want := notifications.ExpiredWarning(2, base+".1")
	if len(w) != 1 || w[0] != want {
		t.Errorf("warnings %q, want %q", w, want)
	}
	if !strings.Contains(want, "which nothing else reads") || !strings.Contains(want, "lapse after 24 hours") {
		t.Errorf("warning %q", want)
	}
}

// An upload sent and not answered within the limit may have been accepted; running
// the same command again would upload it twice, so the run's fix is its resume command.
func TestWaitUnansweredFixLeadsWithResume(t *testing.T) {
	r := newWaitRig(t, func(r *waitRig, _ int, s sent) (int, string) {
		r.clock.Advance(2950 * time.Millisecond)
		return 200, asset(strings.TrimSuffix(s.fileName, ".png"), "")
	})
	r.rc.HTTP = &deadlineDoer{next: r.route, hang: 2}
	r.rc.Options.Timeout, r.rc.Options.TimeoutSet = 3*time.Second, true
	dir := t.TempDir()
	o := parsed(t, "--wait")
	o.batchRand = bytes.NewReader(make([]byte, 16))
	files := []string{write(t, dir, "a.png", "A"), write(t, dir, "b.png", "B")}
	res, err := o.Run(r.rc, files)
	if err != nil {
		t.Fatal(err)
	}
	resume := "cld notifications receive --batch-id cld-AAAAAAAAAAAAAAAAAAAAAA.2 --ack"
	if res.Stop == nil || res.Stop.Fix != resume || !strings.Contains(res.Stop.Message, "Run the command in the fix first") ||
		strings.Contains(res.Stop.Message, "files not sent") {
		t.Errorf("stop %+v", res.Stop)
	}
}

// Mutant 7b: with several files each read hides its messages until the deadline plus
// wait.AckMargin (5 s): with --timeout 100 and the first read at once, 105 seconds.
func TestWaitSeveralFilesVisibility(t *testing.T) {
	r := newWaitRig(t, func(r *waitRig, _ int, s sent) (int, string) {
		id := strings.TrimSuffix(s.fileName, ".png")
		r.fake.Publish(s.fields["batch_id"], uploadNote(id, processing("w_10")))
		r.fake.Publish(s.fields["batch_id"], eagerNote(id, finished(id, "w_10")))
		return 200, asset(id, processing("w_10"))
	})
	r.rc.Options.Timeout, r.rc.Options.TimeoutSet = 100*time.Second, true
	dir := t.TempDir()
	res, err := parsed(t, "--wait", "--param", "eager=w_10").Run(r.rc, []string{write(t, dir, "a.png", "1"), write(t, dir, "b.png", "2")})
	if err != nil || res.Stop != nil {
		t.Fatalf("%v %+v", err, res.Stop)
	}
	for _, c := range r.fake.Calls() {
		if c.Method == http.MethodGet && c.Query.Get("visibility_timeout") != "105" {
			t.Errorf("read hid its messages %s seconds, want 105", c.Query.Get("visibility_timeout"))
		}
	}
}

// metadataDoer records the real time left on each metadata read (a GET of a resource).
type metadataDoer struct {
	next interface {
		Do(*http.Request) (*http.Response, error)
	}
	left []time.Duration
}

func (d *metadataDoer) Do(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodGet && strings.Contains(req.URL.Path, "/resources/") {
		left := time.Duration(-1)
		if dl, ok := req.Context().Deadline(); ok {
			left = time.Until(dl)
		}
		d.left = append(d.left, left)
	}
	return d.next.Do(req)
}

// Mutant 7c: under --wait with --timeout, the metadata read before a large file ends by the
// deadline too. The first file's upload takes 2.5 seconds of a 3-second limit, so the read for
// the second (large) file gets the half second left, not its usual 15 seconds.
func TestWaitAdvisoryReadBounded(t *testing.T) {
	size := int(engine.MinPartSize) + 1000
	r := newWaitRig(t, func(r *waitRig, _ int, s sent) (int, string) {
		r.clock.Advance(2500 * time.Millisecond)
		return 200, asset(strings.TrimSuffix(s.fileName, ".png"), "")
	})
	d := &metadataDoer{next: r.route}
	r.rc.HTTP = d
	r.rc.Options.Timeout, r.rc.Options.TimeoutSet = 3*time.Second, true
	dir := t.TempDir()
	o := parsed(t, "--wait", "--part-size", fmt.Sprint(engine.MinPartSize))
	o.threshold = 1 << 20
	if _, err := o.Run(r.rc, []string{write(t, dir, "a.png", "A"), write(t, dir, "big.bin", strings.Repeat("x", size))}); err != nil {
		t.Fatal(err)
	}
	if len(d.left) != 1 || d.left[0] <= 0 || d.left[0] > 500*time.Millisecond {
		t.Errorf("metadata read limits %v, want the half second left", d.left)
	}
}
