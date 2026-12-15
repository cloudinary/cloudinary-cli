package notifications_test

import (
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications/notifytest"
)

// cld notifications receive --follow --count <n>: --follow stops, with exit 0, once n distinct
// messages have been written, rather than at --timeout. The stand-in delivers the messages at
// different times on its clock; the run's end on that clock shows where it stopped.

// elapsed is how far the stand-in's clock moved during the run.
func elapsed(s *setup) time.Duration { return s.f.Clock.Now().Sub(notifytest.Start) }

// The run ends at the nth message, not at the timeout; with --ack every message written is
// acknowledged before it stops.
func TestFollowCountStopsAtN(t *testing.T) {
	t.Parallel()
	s := newSetup()
	s.f.Publish("b1", notifytest.Notification("upload", "", `"public_id":"a"`))
	s.f.PublishAt(notifytest.Start.Add(30*time.Second), "b1", notifytest.Notification("eager", "", `"public_id":"a"`))
	s.f.PublishAt(notifytest.Start.Add(50*time.Second), "b1", notifytest.Notification("eager", "", `"public_id":"b"`))
	got := s.run(t, "notifications", "receive", "--batch-id", "b1", "--follow", "--count", "2", "--ack", "--timeout", "100", "--json")
	lines := got.lines(t)
	if got.code != 0 || len(lines) != 2 || got.summary(t)["ok"] != true {
		t.Fatalf("exit %d, stdout %q, stderr %s", got.code, got.stdout, got.stderr)
	}
	if took := elapsed(s); took != 30*time.Second {
		t.Errorf("stopped at %s, want at the second message (30 s)", took)
	}
	if s.f.Pending() != 1 || len(s.f.Acked()) != 2 {
		t.Errorf("%d pending, %d acknowledged, want the two written acknowledged", s.f.Pending(), len(s.f.Acked()))
	}
	if w := got.strs(t, "warnings"); len(w) != 0 {
		t.Errorf("warnings %q", w)
	}
	// For people, the outcome says why it stopped.
	s = newSetup()
	s.f.Publish("b1", notifytest.Notification("upload", "", ""))
	got = s.run(t, "notifications", "receive", "--batch-id", "b1", "--follow", "--count", "1", "--timeout", "100")
	if got.code != 0 || !strings.Contains(got.stderr, "Read 1 notification under batch b1; stopped at --count 1.") {
		t.Errorf("exit %d, stderr %q", got.code, got.stderr)
	}
}

// A message delivered again does not count: --count 3 waits for a third distinct message. The
// first message is delivered again every 5 seconds (its visibility) before the second arrives,
// so a count that took those deliveries would stop at the second message, with two lines.
func TestFollowCountIgnoresDuplicates(t *testing.T) {
	t.Parallel()
	s := newSetup()
	s.f.Publish("b1", notifytest.Notification("upload", "", `"public_id":"a"`))
	s.f.PublishAt(notifytest.Start.Add(40*time.Second), "b1", notifytest.Notification("eager", "", `"public_id":"a"`))
	s.f.PublishAt(notifytest.Start.Add(70*time.Second), "b1", notifytest.Notification("eager", "", `"public_id":"b"`))
	got := s.run(t, "notifications", "receive", "--batch-id", "b1", "--follow", "--count", "3", "--visibility", "5", "--timeout", "100", "--ndjson")
	lines := got.lines(t)
	if got.code != 0 || len(lines) != 3 || str(t, lines[1], "type") != "eager" || str(t, lines[2], "type") != "eager" {
		t.Fatalf("exit %d, stdout %q, stderr %s", got.code, got.stdout, got.stderr)
	}
	if reads(s.f) < 4 {
		t.Errorf("%d reads: the duplicate was not delivered, so the test proves nothing", reads(s.f))
	}
	if took := elapsed(s); took != 70*time.Second {
		t.Errorf("stopped at %s, want at the third distinct message (70 s)", took)
	}
}

// A message that fails its signature check does not count, and keeps its treatment: a failed
// line, never acknowledged, and the run ends PARTIAL.
func TestFollowCountIgnoresFailedSignature(t *testing.T) {
	t.Parallel()
	s := newSetup()
	s.f.Publish("b1", notifytest.Notification("upload", "", ""))
	s.f.PublishAt(notifytest.Start.Add(10*time.Second), "b1", notifytest.Notification("eager", "", `"public_id":"bad"`), notifytest.BadSignature())
	s.f.PublishAt(notifytest.Start.Add(20*time.Second), "b1", notifytest.Notification("eager", "", `"public_id":"a"`))
	got := s.run(t, "notifications", "receive", "--batch-id", "b1", "--follow", "--count", "2", "--ack", "--timeout", "100", "--json")
	if lines := got.lines(t); got.code != 11 || got.errorCode(t) != "PARTIAL" || len(lines) != 3 {
		t.Fatalf("exit %d, stdout %q, stderr %s", got.code, got.stdout, got.stderr)
	}
	if took := elapsed(s); took != 20*time.Second {
		t.Errorf("stopped at %s, want at the second message that passed its check (20 s)", took)
	}
	if s.f.Pending() != 1 || len(s.f.Acked()) != 2 {
		t.Errorf("%d pending, %d acknowledged", s.f.Pending(), len(s.f.Acked()))
	}
}

// --count without --follow, and a count below 1, are USAGE before any request.
func TestFollowCountUsage(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--count", "2"}, "--count only applies with --follow"},
		{[]string{"--count", "2", "--ack"}, "--count only applies with --follow"},
		{[]string{"--follow", "--count", "0"}, "--count must be at least 1"},
		{[]string{"--follow", "--count", "-1"}, "--count must be at least 1"},
		{[]string{"--follow", "--count", "two"}, "--count"},
	} {
		s := newSetup()
		got := s.run(t, append([]string{"notifications", "receive", "--batch-id", "b1", "--json"}, c.args...)...)
		if got.code != 2 || got.errorCode(t) != "USAGE" || len(s.f.Calls()) != 0 {
			t.Errorf("%q: exit %d, %d calls, stderr %s", c.args, got.code, len(s.f.Calls()), got.stderr)
		}
		if !strings.Contains(got.stderr, c.want) || strings.Contains(got.stderr, "unknown flag") {
			t.Errorf("%q: the error does not say %q: %s", c.args, c.want, got.stderr)
		}
	}
}

// When --timeout passes first, the run ends as without --count (exit 0 with what arrived), and
// a warning says that fewer than n arrived.
func TestFollowCountTimeoutFirst(t *testing.T) {
	t.Parallel()
	s := newSetup()
	s.f.Publish("b1", notifytest.Notification("upload", "", ""))
	got := s.run(t, "notifications", "receive", "--batch-id", "b1", "--follow", "--count", "3", "--timeout", "30", "--json")
	if got.code != 0 || len(got.lines(t)) != 1 || got.summary(t)["ok"] != true {
		t.Fatalf("exit %d, stdout %q, stderr %s", got.code, got.stdout, got.stderr)
	}
	if took := elapsed(s); took < 30*time.Second {
		t.Errorf("stopped at %s, want at the timeout", took)
	}
	w := got.strs(t, "warnings")
	if len(w) != 1 || w[0] != "Only 1 of the 3 notifications asked for with --count arrived under batch b1 before --timeout (30s)." {
		t.Errorf("warnings %q", w)
	}
}
