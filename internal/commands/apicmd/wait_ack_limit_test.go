package apicmd

import (
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	nt "github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications/notifytest"
)

// Time limits of cld api --wait: the acknowledgement is bounded by --timeout.

// hungAck holds every acknowledgement until its context ends (a service that does not answer),
// recording the real time that context allowed; one with no limit at all is refused at once, so
// a run that does not bound it fails the test rather than hanging it.
type hungAck struct {
	doer interface {
		Do(*http.Request) (*http.Response, error)
	}
	mu      sync.Mutex
	left    []time.Duration
	nolimit int
}

func (h *hungAck) Do(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodPost || !strings.HasPrefix(req.URL.Path, "/v2/notifications/") {
		return h.doer.Do(req)
	}
	dl, ok := req.Context().Deadline()
	h.mu.Lock()
	if !ok {
		h.nolimit++
		h.mu.Unlock()
		return nil, errors.New("an acknowledgement with no time limit")
	}
	h.left = append(h.left, time.Until(dl))
	h.mu.Unlock()
	<-req.Context().Done()
	return nil, req.Context().Err()
}

// --timeout bounds the acknowledgement of cld api --wait, with no
// floor beyond it. The first response takes 3.55 seconds of a 4-second limit; the wait reads
// until 0.4 seconds before the limit and finishes; the acknowledgement that does not answer
// gets the 0.45 seconds left, then becomes a warning. Before the fix it got at least 5 seconds;
// one sent without the bounded context has no limit.
func TestWaitHungAcknowledgementBounded(t *testing.T) {
	t.Parallel()
	r := newWaitRig(t, "explode", "explode-resource")
	r.respond = func(c apiCall) (int, []byte) {
		r.clock.Advance(3550 * time.Millisecond)
		return 200, []byte(`{"status":"processing","batch_id":"` + c.Params.Get("batch_id") + `"}`)
	}
	r.publish = func(id string) {
		r.fake.Publish(id, nt.Notification("explode", nt.HeldKey, `"public_id":"a"`))
	}
	h := &hungAck{doer: r}
	r.rc.HTTP = h
	r.rc.Options.Timeout, r.rc.Options.TimeoutSet = 4*time.Second, true
	r.set("resource-type", "image", "public-id", "a", "transformation", "pg_all", "wait", "true")
	res, err := r.run()
	if err != nil {
		t.Fatal(err)
	}
	if res.AfterData == nil {
		t.Fatal("no AfterData")
	}
	start := time.Now()
	w := res.AfterData()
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
