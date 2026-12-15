package notifications_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications/notifytest"
)

// cld notifications ack.

// readHandles reads what is under batch b1 and returns the handles, leaving the messages hidden.
func readHandles(t *testing.T, s *setup, n int) []string {
	t.Helper()
	for i := 0; i < n; i++ {
		s.f.Publish("b1", notifytest.Notification("upload", "", fmt.Sprintf(`"public_id":"p%d"`, i)))
	}
	var hs []string
	for len(hs) < n {
		got := s.run(t, "notifications", "receive", "--batch-id", "b1", "--max", "100", "--visibility", "600", "--json")
		recs := got.records(t)
		if got.code != 0 || len(recs) == 0 {
			t.Fatalf("read: exit %d, stderr %s", got.code, got.stderr)
		}
		for _, r := range recs {
			hs = append(hs, str(t, r, "handle"))
		}
	}
	return hs
}

// Handles as arguments: one record per handle, in order, each acked.
func TestAckArguments(t *testing.T) {
	t.Parallel()
	s := newSetup()
	hs := readHandles(t, s, 2)
	got := s.run(t, append([]string{"notifications", "ack", "--json"}, hs...)...)
	want := fmt.Sprintf(`[{"handle":%q,"status":"acked"},{"handle":%q,"status":"acked"}]`+"\n", hs[0], hs[1])
	if got.code != 0 || got.stdout != want || s.f.Pending() != 0 || acks(s.f) != 1 {
		t.Errorf("exit %d, stdout %q, stderr %s", got.code, got.stdout, got.stderr)
	}
}

// With -, stdin lines are handles, or JSON objects with a handle member: the --ndjson output of
// receive pipes into ack.
func TestAckStdin(t *testing.T) {
	t.Parallel()
	s := newSetup()
	s.f.Publish("b1", notifytest.Notification("upload", "", ""))
	s.f.Publish("b1", notifytest.Notification("eager", "", ""))
	read := s.run(t, "notifications", "receive", "--batch-id", "b1", "--visibility", "600", "--ndjson")
	if read.code != 0 || strings.Count(read.stdout, "\n") != 2 {
		t.Fatalf("read: exit %d, stdout %q", read.code, read.stdout)
	}
	s.stdin = read.stdout
	got := s.run(t, "notifications", "ack", "-", "--json")
	if recs := got.records(t); got.code != 0 || len(recs) != 2 || s.f.Pending() != 0 {
		t.Errorf("ndjson: exit %d, stdout %q, stderr %s", got.code, got.stdout, got.stderr)
	}
	// Plain lines, a CRLF and a blank line.
	s = newSetup()
	hs := readHandles(t, s, 2)
	s.stdin = hs[0] + "\r\n\n" + hs[1] + "\n"
	if got := s.run(t, "notifications", "ack", "-", "--json"); got.code != 0 || len(got.records(t)) != 2 || s.f.Pending() != 0 {
		t.Errorf("lines: exit %d, stdout %q, stderr %s", got.code, got.stdout, got.stderr)
	}
}

// No handle at all, a JSON line with no handle, or - mixed with handles: USAGE, nothing sent.
func TestAckUsage(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		stdin string
		args  []string
	}{
		{"", nil},
		{"", []string{"-"}},
		{"\n\n", []string{"-"}},
		{`{"id":"x"}` + "\n", []string{"-"}},
		{`{"handle":3}` + "\n", []string{"-"}},
		{"", []string{"h-1", "-"}},
	} {
		s := newSetup()
		s.env = map[string]string{} // no credentials: USAGE comes first
		s.stdin = c.stdin
		got := s.run(t, append([]string{"notifications", "ack", "--json"}, c.args...)...)
		if got.code != 2 || got.errorCode(t) != "USAGE" || got.stdout != "" || len(s.f.Calls()) != 0 {
			t.Errorf("%q %q: exit %d, stdout %q, stderr %s", c.stdin, c.args, got.code, got.stdout, got.stderr)
		}
	}
}

// 250 handles go in three requests, in order.
func TestAckGroups(t *testing.T) {
	t.Parallel()
	s := newSetup()
	a := &ackAnswer{f: s.f, answer: func(string) (string, bool) { return "", false }}
	s.http = a
	var hs []string
	for i := 0; i < 250; i++ {
		hs = append(hs, fmt.Sprintf("x-%03d", i))
	}
	s.stdin = strings.Join(hs, "\n")
	got := s.run(t, "notifications", "ack", "-", "--json")
	recs := got.records(t)
	if got.code != 0 || len(recs) != 250 || len(a.posts) != 3 || len(a.posts[0]) != 100 || len(a.posts[2]) != 50 ||
		a.posts[1][0] != "x-100" || str(t, recs[249], "handle") != "x-249" {
		t.Errorf("exit %d, %d records, posts %d", got.code, len(recs), len(a.posts))
	}
}

// Each refused status is reported per handle with its item code, the result is the batch shape,
// and the run is PARTIAL; unavailable is sent again up to 3 times.
func TestAckStatuses(t *testing.T) {
	t.Parallel()
	codes := map[string]string{"expired": "CONFLICT", "stale": "CONFLICT", "malformed": "USAGE", "forbidden": "FORBIDDEN", "unavailable": "API"}
	s := newSetup()
	a := &ackAnswer{f: s.f, answer: func(h string) (string, bool) {
		if h == "ok" {
			return "acked", true
		}
		return h, true
	}}
	s.http = a
	got := s.run(t, "notifications", "ack", "ok", "expired", "stale", "malformed", "forbidden", "unavailable", "--json")
	recs := got.records(t)
	if got.code != 11 || got.errorCode(t) != "PARTIAL" || len(recs) != 6 {
		t.Fatalf("exit %d, stdout %s, stderr %s", got.code, got.stdout, got.stderr)
	}
	if str(t, recs[0], "id") != "ok" || string(recs[0]["ok"]) != "true" || str(t, recs[0], "status") != "acked" {
		t.Errorf("acked item %v", recs[0])
	}
	for _, r := range recs[1:] {
		h := str(t, r, "handle")
		var e struct{ Code string }
		_ = json.Unmarshal(r["error"], &e)
		if str(t, r, "id") != h || str(t, r, "status") != h || e.Code != codes[h] {
			t.Errorf("%s: %v", h, r)
		}
	}
	// One request, then unavailable alone three more times.
	if len(a.posts) != 4 || len(a.posts[1]) != 1 || a.posts[3][0] != "unavailable" {
		t.Errorf("posts %q", a.posts)
	}
	// The stand-in: a handle not current is expired, text that is not one malformed.
	s = newSetup()
	hs := readHandles(t, s, 1)
	got = s.run(t, "notifications", "ack", hs[0], "h-999", "garbage", "--json")
	if recs := got.records(t); got.code != 11 || len(recs) != 3 || str(t, recs[0], "status") != "acked" ||
		str(t, recs[1], "status") != "expired" || str(t, recs[2], "status") != "malformed" {
		t.Errorf("stand-in: exit %d, stdout %s", got.code, got.stdout)
	}
}

// --dry-run sends nothing: every status is would acknowledge.
func TestAckDryRun(t *testing.T) {
	t.Parallel()
	s := newSetup()
	got := s.run(t, "notifications", "ack", "h-1", "h-2", "--dry-run", "--json")
	recs := got.records(t)
	if got.code != 0 || len(recs) != 2 || str(t, recs[0], "status") != "would acknowledge" || len(s.f.Calls()) != 0 ||
		got.summary(t)["dry_run"] != true {
		t.Errorf("exit %d, stdout %s, stderr %s", got.code, got.stdout, got.stderr)
	}
}

// A refusal of the whole request (401) fails the run with its code and nothing on stdout.
func TestAckRefused(t *testing.T) {
	t.Parallel()
	s := newSetup()
	s.f.Fail(notifytest.Unauthorized("Invalid api_key"))
	got := s.run(t, "notifications", "ack", "h-1", "--json")
	if got.code != 3 || got.errorCode(t) != "AUTH_INVALID" {
		t.Errorf("exit %d, stdout %q, stderr %s", got.code, got.stdout, got.stderr)
	}
}

// A refusal after a group was answered keeps that group's states; the handles not sent are
// listed as not attempted, and the run fails with the refusal's code.
func TestAckStoppedAfterAGroup(t *testing.T) {
	t.Parallel()
	s := newSetup()
	s.f.OnCall = func(n int, _ notifytest.Call) {
		if n == 1 {
			s.f.Fail(notifytest.Forbidden("no access"))
		}
	}
	var hs []string
	for i := 0; i < 150; i++ {
		hs = append(hs, fmt.Sprintf("h-%d", 1000+i))
	}
	s.stdin = strings.Join(hs, "\n")
	got := s.run(t, "notifications", "ack", "-", "--json")
	recs := got.records(t)
	if got.code != 3 || got.errorCode(t) != "FORBIDDEN" || len(recs) != 150 ||
		str(t, recs[0], "status") != "expired" || recs[100]["status"] == nil || string(recs[100]["status"]) != "null" {
		t.Errorf("exit %d, %d records, stderr %s", got.code, len(recs), got.stderr)
	}
}

// receive --ack, with and without --follow: acknowledgements the service keeps failing are not
// sent again past --timeout. Each message not acknowledged in time is reported as its failure
// state (ack unavailable, an item error), not dropped, and the run ends PARTIAL within the limit.
func TestReceiveAckBoundedByTimeout(t *testing.T) {
	t.Parallel()
	for _, follow := range []bool{false, true} {
		s := newSetup()
		s.f.Publish("b1", notifytest.Notification("upload", "", `"public_id":"a"`))
		a := &ackAnswer{f: s.f, answer: func(string) (string, bool) { return "unavailable", true }}
		s.http = a
		args := []string{"notifications", "receive", "--batch-id", "b1", "--ack", "--timeout", "5", "--json"}
		if follow {
			args = append(args, "--follow")
		}
		got := s.run(t, args...)
		if took := elapsed(s); took > 5*time.Second {
			t.Errorf("follow %v: ran %s, past --timeout 5", follow, took)
		}
		if got.code != 11 || got.errorCode(t) != "PARTIAL" {
			t.Fatalf("follow %v: exit %d, stdout %q, stderr %s", follow, got.code, got.stdout, got.stderr)
		}
		var recs []map[string]json.RawMessage
		if follow {
			recs = got.lines(t)
		} else {
			recs = got.records(t)
		}
		if len(recs) != 1 || str(t, recs[0], "ack") != "unavailable" || recs[0]["error"] == nil {
			t.Errorf("follow %v: records %q", follow, got.stdout)
		}
		if len(a.posts) < 2 {
			t.Errorf("follow %v: %d acknowledgements sent, want the resends that fit", follow, len(a.posts))
		}
	}
}
