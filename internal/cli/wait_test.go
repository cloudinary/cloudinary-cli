package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	nt "github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications/notifytest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// waitService is the upload endpoint and the notification stand-in on one clock, for cld upload
// --wait through the runner.
type waitService struct {
	t     *testing.T
	clock *nt.Clock
	fake  *nt.Fake
	// eagerAfter is when the eager notification is filed after the upload; 0 never.
	eagerAfter time.Duration
	// noUpload leaves the upload notification unfiled.
	noUpload bool
	// onRead runs before each read is answered.
	onRead func(n int)

	mu      sync.Mutex
	reads   int
	batchID string
}

func (s *waitService) Do(req *http.Request) (*http.Response, error) {
	if strings.HasPrefix(req.URL.Path, "/v2/notifications/") {
		if req.Method == http.MethodGet {
			s.mu.Lock()
			s.reads++
			n := s.reads
			s.mu.Unlock()
			if s.onRead != nil {
				s.onRead(n)
			}
		}
		return s.fake.Do(req)
	}
	if err := req.ParseMultipartForm(1 << 20); err != nil {
		return nil, err
	}
	b := req.FormValue("batch_id")
	s.mu.Lock()
	s.batchID = b
	s.mu.Unlock()
	eager := `[{"status":"processing","batch_id":"service-token","transformation":"w_10"}]`
	if !s.noUpload {
		s.fake.PublishAt(s.clock.Now().Add(2*time.Second), b, nt.Notification("upload", nt.HeldKey, `"public_id":"shoe","eager":`+eager))
	}
	if s.eagerAfter > 0 {
		s.fake.PublishAt(s.clock.Now().Add(s.eagerAfter), b, nt.Notification("eager", nt.HeldKey,
			`"public_id":"shoe","eager":[{"transformation":"w_10","secure_url":"https://res.cloudinary.com/demo/image/upload/w_10/v1/shoe.png","width":10}]`))
	}
	body := `{"public_id":"shoe","resource_type":"image","type":"upload","format":"png","bytes":3,"width":64,"height":64,"existing":false,"eager":` + eager + `}`
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func (s *waitService) batch() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.batchID
}

// waitTest is a run context on the service, and a file to upload. Every acknowledgement is
// checked to come after stdout holds the result.
func waitTest(t *testing.T, eagerAfter time.Duration) (*runctx.Context, *waitService, string) {
	t.Helper()
	clock := nt.NewClock(nt.Start)
	svc := &waitService{t: t, clock: clock, fake: nt.New(clock), eagerAfter: eagerAfter}
	rc, out, _ := runctx.NewTest("", map[string]string{
		"CLOUDINARY_URL": "cloudinary://" + nt.HeldKey + ":" + nt.Secret + "@" + nt.Cloud,
	})
	rc.HTTP = svc
	rc.Now, rc.Sleep = clock.Now, clock.Sleep
	svc.fake.OnCall = func(_ int, call nt.Call) {
		if call.Method == http.MethodPost && out.Len() == 0 {
			t.Errorf("acknowledged before stdout was written: %s", call.Body)
		}
	}
	f := filepath.Join(t.TempDir(), "shoe.png")
	if err := os.WriteFile(f, []byte("PNG"), 0o600); err != nil {
		t.Fatal(err)
	}
	return rc, svc, f
}

// eventAt is the index of the first stderr line that is the JSON event named event with
// batch_id batch; -1 when there is none.
func eventAt(lines []string, event, batch string) int {
	for i, l := range lines {
		var m map[string]any
		if json.Unmarshal([]byte(l), &m) == nil && m["event"] == event && m["batch_id"] == batch {
			return i
		}
	}
	return -1
}

func stderrLines(s string) []string {
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}

// --wait --json: one record with the finished eager results on stdout; the batch ID event on
// stderr before the reads; the summary last, valid; both notifications acknowledged after
// stdout.
func TestUploadWaitJSON(t *testing.T) {
	rc, svc, f := waitTest(t, 5*time.Second)
	got := runWith(context.Background(), rc, []string{"upload", f, "--param", "eager=w_10", "--param", "eager_async=true", "--wait", "--json"})
	if got.code != 0 {
		t.Fatalf("exit %d stderr %q", got.code, got.stderr)
	}
	var recs []map[string]any
	if err := json.Unmarshal([]byte(got.stdout), &recs); err != nil || len(recs) != 1 {
		t.Fatalf("stdout %q", got.stdout)
	}
	if recs[0]["wait"] != "complete" || recs[0]["batch_id"] != svc.batch() || !strings.Contains(fmt.Sprint(recs[0]["eager"]), "w_10/v1/shoe.png") {
		t.Errorf("record %v", recs[0])
	}
	lines := stderrLines(got.stderr)
	if w, r := eventAt(lines, "upload.waiting", svc.batch()), eventAt(lines, "notifications_read", svc.batch()); w < 0 || r < 0 || w > r {
		t.Errorf("the batch ID event (line %d) must come before the first read (line %d): %q", w, r, got.stderr)
	}
	if err := checkSummaryLine(lines[len(lines)-1]); err != nil {
		t.Errorf("summary %q: %v", lines[len(lines)-1], err)
	}
	if svc.fake.Pending() != 0 || len(svc.fake.Acked()) != 2 {
		t.Errorf("pending %d acked %d", svc.fake.Pending(), len(svc.fake.Acked()))
	}
}

// The time runs out: exit 9, stdout the batch shape with wait incomplete and what arrived; the
// summary's fix and next action are the resume command; nothing is acknowledged, so the resume
// command returns what arrived as well as what did not.
func TestUploadWaitTimeout(t *testing.T) {
	rc, svc, f := waitTest(t, 0)
	got := runWith(context.Background(), rc, []string{"upload", f, "--param", "eager=w_10", "--wait", "--timeout", "5", "--json"})
	if got.code != 9 {
		t.Fatalf("exit %d stderr %q", got.code, got.stderr)
	}
	var items []map[string]any
	if err := json.Unmarshal([]byte(got.stdout), &items); err != nil || len(items) != 1 {
		t.Fatalf("stdout %q", got.stdout)
	}
	if items[0]["ok"] != false || items[0]["wait"] != "incomplete" || items[0]["public_id"] != "shoe" || items[0]["batch_id"] != svc.batch() {
		t.Errorf("item %v", items[0])
	}
	lines := stderrLines(got.stderr)
	last := lines[len(lines)-1]
	if err := checkSummaryLine(last); err != nil {
		t.Errorf("summary %q: %v", last, err)
	}
	var sum struct {
		Error struct {
			Code, Fix string
		}
		NextActions []struct{ Command, Kind string } `json:"next_actions"`
	}
	_ = json.Unmarshal([]byte(last), &sum)
	resume := "cld notifications receive --batch-id " + svc.batch() + " --ack"
	if sum.Error.Code != "TIMEOUT" || !strings.Contains(sum.Error.Fix, resume) || len(sum.NextActions) != 1 || sum.NextActions[0].Command != resume {
		t.Errorf("summary %s", last)
	}
	if len(svc.fake.Acked()) != 1 || svc.fake.Pending() != 0 {
		// The eager notification was never filed; the upload notification is in the item, so
		// it is acknowledged once stdout is written.
		t.Errorf("acked %d pending %d", len(svc.fake.Acked()), svc.fake.Pending())
	}
}

// Without --timeout the limit is 120 seconds; the wait stops the 2-second acknowledgement
// reserve before it.
func TestUploadWaitDefaultLimit(t *testing.T) {
	rc, svc, f := waitTest(t, 0)
	got := runWith(context.Background(), rc, []string{"upload", f, "--param", "eager=w_10", "--wait"})
	if got.code != 9 || !strings.Contains(got.stderr, "up to 120 s") {
		t.Fatalf("exit %d stderr %q", got.code, got.stderr)
	}
	if took := svc.clock.Now().Sub(nt.Start); took < 116*time.Second || took > 118*time.Second {
		t.Errorf("waited %v", took)
	}
}

// An interrupt while waiting: exit 130, nothing on stdout, nothing acknowledged, and the batch ID
// was on stderr already. What the wait read stays hidden 60 seconds, so the fix leads with the
// follow form of the resume command, which returns it when run at once.
func TestUploadWaitInterrupted(t *testing.T) {
	rc, svc, f := waitTest(t, 0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.onRead = func(n int) {
		if n == 2 {
			cancel()
		}
	}
	got := runWith(ctx, rc, []string{"upload", f, "--param", "eager=w_10", "--wait", "--json"})
	if got.code != 130 || got.stdout != "" {
		t.Fatalf("exit %d stdout %q stderr %q", got.code, got.stdout, got.stderr)
	}
	if len(svc.fake.Acked()) != 0 {
		t.Error("acknowledged after an interrupt")
	}
	lines := stderrLines(got.stderr)
	last := lines[len(lines)-1]
	if err := checkSummaryLine(last); err != nil || !strings.Contains(last, `"CANCELLED"`) ||
		!strings.Contains(last, "cld notifications receive --batch-id "+svc.batch()) || eventAt(lines, "upload.waiting", svc.batch()) < 0 {
		t.Errorf("stderr %q (%v)", got.stderr, err)
	}
	// The fix leads with the follow form of the resume command, which is the summary's next
	// action too (runctx.FailAction): a failure with no result still names what to run next.
	var sum struct {
		Error       struct{ Fix string }
		NextActions []struct{ Command, Kind string } `json:"next_actions"`
	}
	_ = json.Unmarshal([]byte(last), &sum)
	resume := "cld notifications receive --batch-id " + svc.batch() + " --ack --follow --count 2 --timeout 70"
	if sum.Error.Fix != resume || len(sum.NextActions) != 1 || sum.NextActions[0].Command != resume || sum.NextActions[0].Kind != "run" {
		t.Errorf("summary %s", last)
	}
}

// --wait --dry-run sends nothing and shows the batch ID and the target.
func TestUploadWaitDryRun(t *testing.T) {
	rc, svc, f := waitTest(t, 0)
	got := runWith(context.Background(), rc, []string{"upload", f, "--param", "eager=w_10", "--wait", "--dry-run", "--json"})
	if got.code != 0 || svc.batch() != "" || len(svc.fake.Calls()) != 0 {
		t.Fatalf("exit %d stderr %q", got.code, got.stderr)
	}
	for _, want := range []string{`"wait":"would wait"`, `"batch_id":"cld-`, `"notification_url":"poll://*"`, `"eager_notification_url":"poll://*"`} {
		if !strings.Contains(got.stdout, want) {
			t.Errorf("stdout %q lacks %s", got.stdout, want)
		}
	}
}

// fixLine is the fix a failed run printed: the summary's error.fix with --json, else the text
// after "Fix:" on stderr.
func fixLine(t *testing.T, got result, jsonOn bool) string {
	t.Helper()
	lines := stderrLines(got.stderr)
	if jsonOn {
		var sum struct{ Error struct{ Fix string } }
		if err := json.Unmarshal([]byte(lines[len(lines)-1]), &sum); err != nil {
			t.Fatalf("summary %q: %v", lines[len(lines)-1], err)
		}
		return sum.Error.Fix
	}
	for _, l := range lines {
		if f, ok := strings.CutPrefix(strings.TrimSpace(l), "Fix:"); ok {
			return strings.TrimSpace(f)
		}
	}
	t.Fatalf("no Fix: line in %q", got.stderr)
	return ""
}

// A wait that ran out acknowledges what its item holds only when stdout carries the whole item
// (--json or --ndjson, no --fields, no --jq): in any other mode some of it may be missing from
// stdout, so nothing is acknowledged and the fix is the resume command that returns it all when
// run at once. The eager notification arrives, the upload notification
// never does: the table has no eager column, -q and --fields public_id leave it out, and so does
// the --jq expression. The fix, taken verbatim, is a cld notifications receive command line that
// runs and returns the eager notification.
func TestUploadWaitAckByOutputMode(t *testing.T) {
	for _, c := range []struct {
		name  string
		flags []string
		whole bool
	}{
		{"table", nil, false},
		{"quiet", []string{"--quiet"}, false},
		{"ids", []string{"--ids"}, false},
		{"fields", []string{"--fields", "public_id"}, false},
		{"jq", []string{"--jq", ".[].public_id"}, false},
		{"json fields", []string{"--json", "--fields", "public_id"}, false},
		{"json", []string{"--json"}, true},
		{"ndjson", []string{"--ndjson"}, true},
		{"json fields all", []string{"--json", "--fields", "all"}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			rc, svc, f := waitTest(t, time.Second)
			svc.noUpload = true
			args := append([]string{"upload", f, "--param", "eager=w_10", "--param", "eager_async=true", "--wait", "--timeout", "5"}, c.flags...)
			got := runWith(context.Background(), rc, args)
			if got.code != 9 || got.stdout == "" {
				t.Fatalf("exit %d stdout %q stderr %q", got.code, got.stdout, got.stderr)
			}
			showsEager := strings.Contains(got.stdout, "w_10/v1/shoe.png")
			if c.whole != showsEager {
				t.Errorf("stdout shows the eager result: %v, want %v: %q", showsEager, c.whole, got.stdout)
			}
			acked := len(svc.fake.Acked())
			jsonOn := slices.Contains(c.flags, "--json") || slices.Contains(c.flags, "--jq")
			if c.whole {
				if acked != 1 || svc.fake.Pending() != 0 {
					t.Errorf("acked %d pending %d, want the eager notification acknowledged", acked, svc.fake.Pending())
				}
				return
			}
			if acked != 0 || svc.fake.Pending() != 1 {
				t.Fatalf("acked %d pending %d, want nothing acknowledged", acked, svc.fake.Pending())
			}
			fix := fixLine(t, got, jsonOn)
			want := "cld notifications receive --batch-id " + svc.batch() + " --ack --follow --count 2 --timeout 70"
			if fix != want {
				t.Fatalf("fix %q, want %q", fix, want)
			}
			// Run at once, verbatim: the eager notification comes back and is acknowledged.
			words := strings.Fields(fix)
			if words[0] != "cld" {
				t.Fatalf("fix %q is not a cld command", fix)
			}
			rc2, _, _ := runctx.NewTest("", map[string]string{
				"CLOUDINARY_URL": "cloudinary://" + nt.HeldKey + ":" + nt.Secret + "@" + nt.Cloud,
			})
			rc2.HTTP, rc2.Now, rc2.Sleep = svc, svc.clock.Now, svc.clock.Sleep
			again := runWith(context.Background(), rc2, words[1:])
			if again.code != 0 || !strings.Contains(again.stdout, "w_10/v1/shoe.png") || len(svc.fake.Acked()) != 1 || svc.fake.Pending() != 0 {
				t.Errorf("resume: exit %d, acked %d, pending %d, stdout %q, stderr %q",
					again.code, len(svc.fake.Acked()), svc.fake.Pending(), again.stdout, again.stderr)
			}
		})
	}
}
