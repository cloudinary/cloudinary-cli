package notifications_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications/notifytest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// cld notifications receive --follow: one JSON object per line as
// each message arrives, whatever the output mode, until --timeout (exit 0) or an interrupt (exit
// 130). The stand-in's clock moves as reads wait; nothing sleeps.

// Each message is written as it arrives: the first line is on stdout before the read that brings
// the second.
func TestFollowLinesAsTheyArrive(t *testing.T) {
	t.Parallel()
	for _, mode := range [][]string{{"--json"}, {}, {"--ndjson"}, {"-q"}} {
		s := newSetup()
		s.f.Publish("b1", notifytest.Notification("upload", "", `"public_id":"a"`))
		s.f.PublishAt(notifytest.Start.Add(30*time.Second), "b1", notifytest.Notification("eager", "", `"public_id":"a"`))
		var stdout interface{ String() string }
		s.before = func(rc *runctx.Context) { stdout = rc.Stdout.(interface{ String() string }) }
		var atSecond string
		s.f.OnCall = func(n int, c notifytest.Call) {
			if n == 2 {
				atSecond = stdout.String()
			}
		}
		got := s.run(t, append([]string{"notifications", "receive", "--batch-id", "b1", "--follow", "--timeout", "100"}, mode...)...)
		lines := got.lines(t)
		if got.code != 0 || len(lines) != 2 || str(t, lines[0], "type") != "upload" || str(t, lines[1], "type") != "eager" {
			t.Fatalf("%q: exit %d, stdout %q, stderr %s", mode, got.code, got.stdout, got.stderr)
		}
		if strings.Count(atSecond, "\n") != 1 || !strings.Contains(atSecond, `"type":"upload"`) {
			t.Errorf("%q: stdout at the second read %q", mode, atSecond)
		}
		if string(lines[0]["notification"]) != `{"notification_type":"upload","public_id":"a"}` {
			t.Errorf("%q: notification %s", mode, lines[0]["notification"])
		}
	}
}

// --timeout ends --follow with exit 0; the default --wait-seconds is 60, and a read is shortened
// to fit in the time left.
func TestFollowStopsAtTimeout(t *testing.T) {
	t.Parallel()
	s := newSetup()
	got := s.run(t, "notifications", "receive", "--batch-id", "b1", "--follow", "--timeout", "100", "--json")
	calls := s.f.Calls()
	if got.code != 0 || got.stdout != "" || got.summary(t)["ok"] != true || len(calls) < 2 {
		t.Fatalf("exit %d, %d calls, stdout %q, stderr %s", got.code, len(calls), got.stdout, got.stderr)
	}
	if w := calls[0].Query.Get("wait_seconds"); w != "60" {
		t.Errorf("first read waits %s, want 60", w)
	}
	end := notifytest.Start.Add(100 * time.Second)
	for i, c := range calls {
		var ws int
		_ = json.Unmarshal([]byte(c.Query.Get("wait_seconds")), &ws)
		if c.At.Add(time.Duration(ws) * time.Second).After(end) {
			t.Errorf("read %d at %s waits %d s, past the limit", i+1, c.At.Sub(notifytest.Start), ws)
		}
	}
	if now := s.f.Clock.Now(); now.Before(end) || now.After(end.Add(time.Second)) {
		t.Errorf("stopped at %s, want 100 s", now.Sub(notifytest.Start))
	}
	// --wait-seconds is kept when given.
	s = newSetup()
	s.run(t, "notifications", "receive", "--channel", "c", "--follow", "--wait-seconds", "5", "--timeout", "20")
	if w := s.f.Calls()[0].Query.Get("wait_seconds"); w != "5" {
		t.Errorf("--wait-seconds 5: first read waits %s", w)
	}
	// Without --timeout, --follow stops after 120 seconds.
	s = newSetup()
	if got := s.run(t, "notifications", "receive", "--batch-id", "b1", "--follow"); got.code != 0 ||
		s.f.Clock.Now().Sub(notifytest.Start) < 120*time.Second || s.f.Clock.Now().Sub(notifytest.Start) > 121*time.Second {
		t.Errorf("default limit: exit %d, stopped at %s", got.code, s.f.Clock.Now().Sub(notifytest.Start))
	}
}

// An interrupt ends --follow with CANCELLED (exit 130); the lines already written stay, the fix
// is the resume command, and nothing was acknowledged without --ack.
func TestFollowInterrupt(t *testing.T) {
	t.Parallel()
	s := newSetup()
	s.f.Publish("b1", notifytest.Notification("upload", "", ""))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.ctx = ctx
	s.f.OnCall = func(n int, _ notifytest.Call) {
		if n == 2 {
			cancel()
		}
	}
	got := s.run(t, "notifications", "receive", "--batch-id", "b1", "--follow", "--timeout", "600", "--json")
	if got.code != 130 || got.errorCode(t) != "CANCELLED" || len(got.lines(t)) != 1 || s.f.Pending() != 1 {
		t.Fatalf("exit %d, stdout %q, stderr %s", got.code, got.stdout, got.stderr)
	}
}

// A message delivered again (its visibility ran out) is printed once.
func TestFollowDuplicatePrintedOnce(t *testing.T) {
	t.Parallel()
	s := newSetup()
	s.f.Publish("b1", notifytest.Notification("upload", "", `"public_id":"a"`))
	got := s.run(t, "notifications", "receive", "--batch-id", "b1", "--follow", "--visibility", "5", "--timeout", "30", "--ndjson")
	if got.code != 0 || len(got.lines(t)) != 1 || reads(s.f) < 3 {
		t.Errorf("exit %d, %d reads, stdout %q", got.code, reads(s.f), got.stdout)
	}
	// With --ack, each delivery's handle is acknowledged; the message is printed once.
	s = newSetup()
	s.f.Publish("b1", notifytest.Notification("upload", "", `"public_id":"a"`))
	s.f.AckUnavailable(4) // the first delivery's acknowledgement fails; it is read again
	got = s.run(t, "notifications", "receive", "--batch-id", "b1", "--follow", "--ack", "--visibility", "5", "--timeout", "30", "--ndjson")
	if lines := got.lines(t); len(lines) != 1 || s.f.Pending() != 0 {
		t.Errorf("--ack: exit %d, %d pending, stdout %q, stderr %s", got.code, s.f.Pending(), got.stdout, got.stderr)
	}
}

// --follow --ack acknowledges each message before its line; a message that fails its check is a
// failed line with API and is never acknowledged, and the run ends PARTIAL.
func TestFollowAckAndFailure(t *testing.T) {
	t.Parallel()
	s := newSetup()
	s.f.Publish("b1", notifytest.Notification("upload", "", ""))
	s.f.PublishAt(notifytest.Start.Add(10*time.Second), "b1", notifytest.Notification("eager", "", ""), notifytest.BadSignature())
	got := s.run(t, "notifications", "receive", "--batch-id", "b1", "--follow", "--ack", "--timeout", "30", "--json")
	lines := got.lines(t)
	if got.code != 11 || got.errorCode(t) != "PARTIAL" || len(lines) != 2 || s.f.Pending() != 1 {
		t.Fatalf("exit %d, pending %d, stdout %q, stderr %s", got.code, s.f.Pending(), got.stdout, got.stderr)
	}
	if str(t, lines[0], "ack") != "acked" || lines[0]["error"] != nil {
		t.Errorf("first line %v", lines[0])
	}
	var e struct{ Code string }
	_ = json.Unmarshal(lines[1]["error"], &e)
	if str(t, lines[1], "id") != str(t, lines[1], "handle") || e.Code != "API" || str(t, lines[1], "ack") != "not sent" {
		t.Errorf("failed line %v", lines[1])
	}
}

// --jq applies to one document: with --follow it is USAGE before any request.
func TestFollowRefusesJQ(t *testing.T) {
	t.Parallel()
	s := newSetup()
	got := s.run(t, "notifications", "receive", "--batch-id", "b1", "--follow", "--jq", ".", "--json")
	if got.code != 2 || got.errorCode(t) != "USAGE" || len(s.f.Calls()) != 0 {
		t.Errorf("exit %d, stderr %s", got.code, got.stderr)
	}
}

// A 5xx or a dropped connection is read again inside the limit; a rate limit whose stated wait
// does not fit in the time left ends the run with RATE_LIMITED.
func TestFollowRetries(t *testing.T) {
	t.Parallel()
	s := newSetup()
	s.f.Publish("b1", notifytest.Notification("upload", "", ""))
	s.f.Fail(notifytest.Unavailable(), notifytest.Dropped())
	got := s.run(t, "notifications", "receive", "--batch-id", "b1", "--follow", "--timeout", "30", "--json")
	if got.code != 0 || len(got.lines(t)) != 1 {
		t.Errorf("503: exit %d, stdout %q, stderr %s", got.code, got.stdout, got.stderr)
	}
	s = newSetup()
	s.f.Fail(notifytest.RateLimited(1000))
	got = s.run(t, "notifications", "receive", "--batch-id", "b1", "--follow", "--timeout", "30", "--json")
	if got.code != 8 || got.errorCode(t) != "RATE_LIMITED" || reads(s.f) != 1 {
		t.Errorf("429: exit %d, %d reads, stderr %s", got.code, reads(s.f), got.stderr)
	}
}
