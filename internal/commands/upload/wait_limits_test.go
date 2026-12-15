package upload

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	nt "github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications/notifytest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
)

// Time limits and acknowledgements of cld upload --wait.

// An asynchronous upload whose upload notification arrived and whose eager notification did
// not. The item is described by the upload notification and its message names the eager work
// as what is missing. The upload notification's content is in the item, so it is acknowledged
// once the result is written: the resume command, run at once, has only to read what
// was never read, which is visible at once (otherwise the upload notification would stay
// hidden and the resume command run at once would return nothing).
func TestWaitTimeoutAcknowledgesWhatIsInTheItem(t *testing.T) {
	r := newWaitRig(t, func(r *waitRig, _ int, s sent) (int, string) {
		b := s.fields["batch_id"]
		r.fake.PublishAt(r.clock.Now().Add(time.Second), b, uploadNote("shoe", processing("w_10")))
		return 200, fmt.Sprintf(`{"status":"pending","public_id":"shoe","batch_id":%q}`, b)
	})
	r.rc.Options.Timeout, r.rc.Options.TimeoutSet = 4*time.Second, true
	f := write(t, t.TempDir(), "shoe.png", "PNG")
	res, err := parsed(t, "--wait", "--param", "async=true", "--param", "eager=w_10").Run(r.rc, []string{f})
	if err != nil {
		t.Fatal(err)
	}
	if res.Stop == nil || res.Stop.Code != clierr.Timeout || len(res.Items) != 1 {
		t.Fatalf("result %+v", res)
	}
	it := res.Items[0]
	if it.Error == nil || it.Error.Message != "The eager transformations of "+f+" were not reported within 4 seconds." {
		t.Errorf("item error %+v", it.Error)
	}
	rec := output.Record{Fields: it.Fields}
	if fmt.Sprint(fieldOf(t, rec, "width")) != "64" || fieldOf(t, rec, "secure_url") == nil {
		t.Errorf("what arrived is not in the item: %s", asJSON(t, rec))
	}
	if w := r.after(res); len(w) != 0 {
		t.Errorf("warnings %v", w)
	}
	if len(r.fake.Acked()) != 1 || r.fake.Pending() != 0 {
		t.Errorf("acknowledged %q, %d pending", r.fake.Acked(), r.fake.Pending())
	}
}

// deadlineDoer records the real time left on each upload request's context, and, when hang is
// set for the n-th upload, holds that upload until its context ends (a service that does not
// answer).
type deadlineDoer struct {
	next interface {
		Do(*http.Request) (*http.Response, error)
	}
	mu      sync.Mutex
	uploads int
	left    []time.Duration
	hang    int
}

func (d *deadlineDoer) Do(req *http.Request) (*http.Response, error) {
	if !strings.HasPrefix(req.URL.Path, "/v2/notifications/") && req.Method == http.MethodPost {
		d.mu.Lock()
		d.uploads++
		n := d.uploads
		left := time.Duration(-1)
		if dl, ok := req.Context().Deadline(); ok {
			left = time.Until(dl)
		}
		d.left = append(d.left, left)
		d.mu.Unlock()
		if n == d.hang {
			<-req.Context().Done()
			return nil, req.Context().Err()
		}
	}
	return d.next.Do(req)
}

// Under --wait, --timeout bounds the uploads too. Each upload takes 2.5
// seconds of the clock and the limit is 3: the second is sent with the half second left as its
// limit, and the third is not sent; the run is TIMEOUT and the third file is not attempted.
func TestWaitTimeoutBoundsTheUploads(t *testing.T) {
	r := newWaitRig(t, func(r *waitRig, _ int, s sent) (int, string) {
		r.clock.Advance(2500 * time.Millisecond)
		return 200, asset(strings.TrimSuffix(s.fileName, ".png"), processing("w_10"))
	})
	d := &deadlineDoer{next: r.route}
	r.rc.HTTP = d
	r.rc.Options.Timeout, r.rc.Options.TimeoutSet = 3*time.Second, true
	dir := t.TempDir()
	files := []string{write(t, dir, "a.png", "A"), write(t, dir, "b.png", "B"), write(t, dir, "c.png", "C")}
	res, err := parsed(t, "--wait", "--param", "eager=w_10").Run(r.rc, files)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.api.reqs) != 2 {
		t.Fatalf("%d uploads sent, want 2", len(r.api.reqs))
	}
	if len(d.left) != 2 || d.left[0] > 3*time.Second || d.left[1] > time.Second || d.left[1] < 0 {
		t.Errorf("upload request limits %v, want 3 s then the half second left", d.left)
	}
	if res.Stop == nil || res.Stop.Code != clierr.Timeout || !strings.Contains(res.Stop.Message, "1 of 3 files not sent") {
		t.Errorf("stop %+v", res.Stop)
	}
	if c := res.Items[2]; c.OK || c.Error == nil || !c.Error.NotAttempted || c.Error.Code != string(clierr.Timeout) ||
		!strings.Contains(c.Error.Message, "passed before it was sent") {
		t.Errorf("third file %+v %+v", c, c.Error)
	}
	if strings.Contains(r.stderr.String(), "up to 0 s") {
		t.Errorf("a wait with no time left was announced: %s", r.stderr.String())
	}
}

// An upload request that runs out of the time left is reported as possibly
// accepted, with its batch ID and the resume command; the run is TIMEOUT. The stand-in holds
// the request until its 50-millisecond limit ends: the only real time the test spends.
func TestWaitTimeoutUploadNotAnswered(t *testing.T) {
	r := newWaitRig(t, func(r *waitRig, _ int, s sent) (int, string) {
		r.clock.Advance(2950 * time.Millisecond)
		return 200, asset(strings.TrimSuffix(s.fileName, ".png"), "")
	})
	d := &deadlineDoer{next: r.route, hang: 2}
	r.rc.HTTP = d
	r.rc.Options.Timeout, r.rc.Options.TimeoutSet = 3*time.Second, true
	dir := t.TempDir()
	files := []string{write(t, dir, "a.png", "A"), write(t, dir, "b.png", "B")}
	o := parsed(t, "--wait")
	o.batchRand = bytes.NewReader(make([]byte, 16))
	res, err := o.Run(r.rc, files)
	if err != nil {
		t.Fatal(err)
	}
	id := "cld-AAAAAAAAAAAAAAAAAAAAAA.2"
	b := res.Items[1]
	if b.OK || b.Error == nil || b.Error.Code != string(clierr.Timeout) || !strings.Contains(b.Error.Message, "may have been accepted under batch "+id) ||
		!strings.Contains(b.Error.Fix, "cld notifications receive --batch-id "+id+" --ack") {
		t.Errorf("second file %+v %+v", b, b.Error)
	}
	if fieldOf(t, output.Record{Fields: b.Fields}, FieldBatchID) != id {
		t.Errorf("fields %s", asJSON(t, output.Record{Fields: b.Fields}))
	}
	if res.Stop == nil || res.Stop.Code != clierr.Timeout {
		t.Errorf("stop %+v", res.Stop)
	}
	if len(res.NextActions) != 1 || !strings.Contains(res.NextActions[0].Command, id) {
		t.Errorf("next actions %+v", res.NextActions)
	}
}

// --fields naming a field only --wait adds is refused without --wait, before any request, as
// any field the command does not declare is.
func TestWaitFieldsNeedWait(t *testing.T) {
	r := newWaitRig(t, eagerReply)
	r.rc.Options.Fields, r.rc.Options.FieldsSet = []string{"public_id", "batch_id"}, true
	f := write(t, t.TempDir(), "shoe.png", "PNG")
	_, err := parsed(t).Run(r.rc, []string{f})
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.Usage || !strings.Contains(e.Message, "--wait") {
		t.Fatalf("err %v", err)
	}
	if r.route.sequence() != "" {
		t.Errorf("requests %q", r.route.sequence())
	}
}

// readGate holds every read of one batch ID until the first read of another has been
// answered, so the order of concurrent waits on the shared clock is fixed.
type readGate struct {
	next interface {
		Do(*http.Request) (*http.Response, error)
	}
	first, then string
	done        chan struct{}
	once        sync.Once
}

func (g *readGate) Do(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/v2/notifications/") {
		switch req.URL.Query().Get("batch_id") {
		case g.then:
			<-g.done
		case g.first:
			resp, err := g.next.Do(req)
			g.once.Do(func() { close(g.done) })
			return resp, err
		}
	}
	return g.next.Do(req)
}

// With several files, what a file's wait used is acknowledged once every wait is
// over. Its reads hide its messages until the limit plus the margin, so the handles read at
// 1 second are still current when the acknowledgement is sent at 100 seconds.
func TestWaitSeveralFilesHandlesStillCurrent(t *testing.T) {
	r := newWaitRig(t, func(r *waitRig, _ int, s sent) (int, string) {
		id := strings.TrimSuffix(s.fileName, ".png")
		b := s.fields["batch_id"]
		r.fake.PublishAt(nt.Start.Add(time.Second), b, uploadNote(id, processing("w_10")))
		late := time.Second
		if id == "slow" {
			late = 100 * time.Second
		}
		r.fake.PublishAt(nt.Start.Add(late), b, eagerNote(id, finished(id, "w_10")))
		return 200, asset(id, processing("w_10"))
	})
	base := "cld-AAAAAAAAAAAAAAAAAAAAAA"
	r.rc.HTTP = &readGate{next: r.route, first: base + ".1", then: base + ".2", done: make(chan struct{})}
	dir := t.TempDir()
	o := parsed(t, "--wait", "--param", "eager=w_10")
	o.batchRand = bytes.NewReader(make([]byte, 16))
	res, err := o.Run(r.rc, []string{write(t, dir, "fast.png", "1"), write(t, dir, "slow.png", "2")})
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != output.KindList {
		t.Fatalf("result %+v", res)
	}
	if got := r.clock.Now().Sub(nt.Start); got < 100*time.Second {
		t.Fatalf("the slow file finished at %v", got)
	}
	if w := r.after(res); len(w) != 0 {
		t.Errorf("warnings %v", w)
	}
	if r.fake.Pending() != 0 {
		t.Errorf("%d not acknowledged", r.fake.Pending())
	}
	acks := 0
	for _, c := range r.fake.Calls() {
		if c.Method == http.MethodPost {
			acks++
		}
	}
	if acks != 1 {
		t.Errorf("%d acknowledgements, want one for every file", acks)
	}
}

// roundGate holds a batch ID's second and later reads until every batch ID has been read once.
// The stand-in answers at once and moves the shared clock, so without it a wait whose goroutine
// is scheduled late can find the limit gone; on a real service a read takes its time. When
// every read slot is held (waits that never give up their slot), the holds end, so a run that is
// not fair fails the test rather than hanging it; a request whose context ends (the test's
// bound, testBound) is let through too.
//
// held counts the reads held now, and only while some batch ID is still unread: once every one
// has been read, a woken reader has not yet taken itself off the count when the next arrives, so
// counting then would see slots held that are not (the cause of the earlier flakiness).
type roundGate struct {
	next interface {
		Do(*http.Request) (*http.Response, error)
	}
	batches int
	mu      sync.Mutex
	cond    *sync.Cond
	read    map[string]bool
	held    int
	open    bool
}

func (g *roundGate) Do(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/v2/notifications/") {
		id := req.URL.Query().Get("batch_id")
		ctx := req.Context()
		stop := context.AfterFunc(ctx, func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.cond.Broadcast()
		})
		defer stop()
		g.mu.Lock()
		if g.read[id] && len(g.read) < g.batches {
			g.held++
			if g.held >= maxWaits {
				g.open = true
			}
			g.cond.Broadcast()
			for !g.open && len(g.read) < g.batches && ctx.Err() == nil {
				g.cond.Wait()
			}
			g.held--
		}
		g.read[id] = true
		g.cond.Broadcast()
		g.mu.Unlock()
	}
	return g.next.Do(req)
}

// testBound is the real time a test of the turns may take before it fails rather than hangs:
// far beyond what it needs (milliseconds), and never waited out when the code is right.
const testBound = 30 * time.Second

// Fairness: with more files than are read at once, every file's batch ID is read before the
// limit, rather than the last ones only once the first eight have used it all.
func TestWaitEveryFileRead(t *testing.T) {
	r := newWaitRig(t, func(r *waitRig, _ int, s sent) (int, string) {
		return 200, asset(strings.TrimSuffix(s.fileName, ".png"), processing("w_10"))
	})
	const n = 10
	g := &roundGate{next: r.route, batches: n, read: map[string]bool{}}
	g.cond = sync.NewCond(&g.mu)
	r.rc.HTTP = g
	// A turn that is never handed on ends the run with CANCELLED at this bound, not a hang.
	ctx, cancel := context.WithTimeout(context.Background(), testBound)
	defer cancel()
	r.rc.Ctx = ctx
	dir := t.TempDir()
	var files []string
	for i := range n {
		files = append(files, write(t, dir, fmt.Sprintf("f%d.png", i), "X"))
	}
	res, err := parsed(t, "--wait", "--param", "eager=w_10").Run(r.rc, files)
	if err != nil {
		t.Fatal(err)
	}
	if res.Stop == nil || res.Stop.Code != clierr.Timeout {
		t.Fatalf("stop %+v", res.Stop)
	}
	read := map[string]int{}
	for _, c := range r.fake.Calls() {
		if c.Method == http.MethodGet {
			read[c.Query.Get("batch_id")]++
			if ws, _ := strconv.Atoi(c.Query.Get("wait_seconds")); ws > sharedReadWait {
				t.Errorf("a shared read waited %d seconds", ws)
			}
		}
	}
	for _, req := range r.api.reqs {
		if read[req.fields["batch_id"]] == 0 {
			t.Errorf("%s (%s) was never read", req.fileName, req.fields["batch_id"])
		}
	}
	if g.open {
		t.Error("every read slot was held by waits that had already read")
	}
}

// Turns go in the order they were asked for, and a cancelled request gives up its place. Every
// wait is bounded by testBound, so a turn never handed on fails the test rather than hanging it.
func TestTurnsInOrder(t *testing.T) {
	bound, stop := context.WithTimeout(context.Background(), testBound)
	defer stop()
	tu := &turns{free: 1}
	release, err := tu.take(bound)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var order []int
	var wg sync.WaitGroup
	ctx, cancel := context.WithCancel(bound)
	queued := func(n int) {
		for {
			tu.mu.Lock()
			l := len(tu.queue)
			tu.mu.Unlock()
			if l == n {
				return
			}
			if bound.Err() != nil {
				t.Fatalf("the queue holds %d turns, want %d", l, n)
			}
			runtime.Gosched()
		}
	}
	for i := range 3 {
		c := bound
		if i == 1 {
			c = ctx
		}
		wg.Add(1)
		go func(i int, c context.Context) {
			defer wg.Done()
			rel, err := tu.take(c)
			if err != nil {
				return
			}
			mu.Lock()
			order = append(order, i)
			mu.Unlock()
			rel()
		}(i, c)
		queued(i + 1)
	}
	cancel()
	queued(2)
	release()
	wg.Wait()
	if fmt.Sprint(order) != "[0 2]" || tu.free != 1 {
		t.Errorf("order %v, free %d", order, tu.free)
	}
}

// A rate limit while waiting stops the run with the wait's fix, the resume command alone:
// running the same command again would upload again.
func TestWaitRateLimitedFix(t *testing.T) {
	r := newWaitRig(t, eagerReply)
	r.fake.Fail(nt.RateLimited(300))
	f := write(t, t.TempDir(), "shoe.png", "PNG")
	res, err := parsed(t, "--wait", "--param", "eager=w_10|w_20").Run(r.rc, []string{f})
	if err != nil {
		t.Fatal(err)
	}
	id := r.api.reqs[0].fields["batch_id"]
	// The fix is the command alone; when to run it is in the message.
	if res.Stop == nil || res.Stop.Code != clierr.RateLimited ||
		res.Stop.Fix != "cld notifications receive --batch-id "+id+" --ack" ||
		!strings.Contains(res.Stop.Message, "Wait 300 seconds, then run the command in the fix.") {
		t.Errorf("stop %+v", res.Stop)
	}
}

// Every file's first turn is reserved before any wait starts. The run is forced into the
// interleaving that broke it: if a wait has started by the time the ninth file's first turn is
// reserved, that reservation is held until the eight files already reading have each read
// again (the gate opens), so the ninth would queue behind those re-reads. Reserving every first
// turn before starting a wait never reaches that point.
func TestWaitFirstTurnsReservedBeforeStart(t *testing.T) {
	r := newWaitRig(t, func(r *waitRig, _ int, s sent) (int, string) {
		return 200, asset(strings.TrimSuffix(s.fileName, ".png"), processing("w_10"))
	})
	const n = 10
	g := &roundGate{next: r.route, batches: n, read: map[string]bool{}}
	g.cond = sync.NewCond(&g.mu)
	r.rc.HTTP = g
	ctx, cancel := context.WithTimeout(context.Background(), testBound)
	defer cancel()
	r.rc.Ctx = ctx
	stop := context.AfterFunc(ctx, func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.cond.Broadcast()
	})
	defer stop()
	dir := t.TempDir()
	var files []string
	for i := range n {
		files = append(files, write(t, dir, fmt.Sprintf("f%d.png", i), "X"))
	}
	o := parsed(t, "--wait", "--param", "eager=w_10")
	var startedBefore []int
	o.firstTurn = func(file, started int) {
		startedBefore = append(startedBefore, started)
		if file == maxWaits && started > 0 {
			g.mu.Lock()
			for !g.open && ctx.Err() == nil {
				g.cond.Wait()
			}
			g.mu.Unlock()
		}
	}
	if _, err := o.Run(r.rc, files); err != nil {
		t.Fatal(err)
	}
	for i, s := range startedBefore {
		if s != 0 {
			t.Errorf("the first turn of file %d was reserved after %d waits had started", i, s)
		}
	}
	if g.open {
		t.Error("every read slot was held by waits that had already read")
	}
}
