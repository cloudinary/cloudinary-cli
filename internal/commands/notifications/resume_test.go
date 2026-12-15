package notifications_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications/notifytest"
)

// TestResumeCommandRuns: the resume command that cld upload --wait and cld api --wait print
// (notifications.ResumeCommand) is a command line receive accepts as printed, for a batch ID
// made by cld, a per-file one, and one a user gave with every character the service allows: it
// reads the late message and acknowledges it.
func TestResumeCommandRuns(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"cld-Zk3v0pQ7mX1cR8tYb2NwEA", notifications.FileBatchID("cld-Zk3v0pQ7mX1cR8tYb2NwEA", 2), "my/batch:1.x_-Y"} {
		s := newSetup()
		s.f.Publish(id, notifytest.Notification("eager", notifytest.HeldKey, `"public_id":"a"`))
		words := strings.Fields(notifications.ResumeCommand(id))
		if words[0] != "cld" {
			t.Fatalf("%q", words)
		}
		got := s.run(t, append(words[1:], "--json")...)
		if got.code != 0 {
			t.Errorf("%s: exit %d stderr %s", id, got.code, got.stderr)
			continue
		}
		recs := got.records(t)
		if len(recs) != 1 || str(t, recs[0], "ack") != "acked" || str(t, recs[0], "batch_id") != id || s.f.Pending() != 0 {
			t.Errorf("%s: stdout %s pending %d", id, got.stdout, s.f.Pending())
		}
	}
}

// TestResumeFollowCommandRuns: the follow form of the resume command
// (notifications.ResumeFollowCommand), as printed, is a command line receive accepts. With a
// count it stops once that many messages have arrived; without one (the count was not known) it
// reads until its --timeout.
func TestResumeFollowCommandRuns(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"cld-Zk3v0pQ7mX1cR8tYb2NwEA", notifications.FileBatchID("cld-Zk3v0pQ7mX1cR8tYb2NwEA", 2), "my/batch:1.x_-Y"} {
		for _, c := range []struct {
			count int
			ends  time.Duration
		}{{2, 30 * time.Second}, {0, 70 * time.Second}} {
			s := newSetup()
			s.f.Publish(id, notifytest.Notification("upload", notifytest.HeldKey, `"public_id":"a"`))
			s.f.PublishAt(notifytest.Start.Add(30*time.Second), id, notifytest.Notification("eager", notifytest.HeldKey, `"public_id":"a"`))
			printed := notifications.ResumeFollowCommand(id, 60, c.count)
			if strings.Contains(printed, "--count") != (c.count > 0) {
				t.Errorf("%q", printed)
			}
			words := strings.Fields(printed)
			got := s.run(t, append(words[1:], "--json")...)
			lines := got.lines(t)
			if got.code != 0 || len(lines) != 2 || s.f.Pending() != 0 {
				t.Errorf("%s: exit %d, stdout %q, stderr %s", printed, got.code, got.stdout, got.stderr)
				continue
			}
			if took := s.f.Clock.Now().Sub(notifytest.Start); took < c.ends || took > c.ends+time.Second {
				t.Errorf("%s: stopped at %s, want %s", printed, took, c.ends)
			}
		}
	}
}

// hosts records the host of every request before the stand-in answers it.
type hosts struct {
	f    *notifytest.Fake
	seen []string
}

func (h *hosts) Do(r *http.Request) (*http.Response, error) {
	h.seen = append(h.seen, r.URL.Scheme+"://"+r.URL.Host)
	return h.f.Do(r)
}

// TestBaseFollowsUploadPrefix: the notifications client sends to the configuration's
// upload_prefix, as every API call does, so a run pinned to a loopback stand-in never reaches
// the real API host; without the pin it goes to the default host.
func TestBaseFollowsUploadPrefix(t *testing.T) {
	t.Parallel()
	for prefix, want := range map[string]string{
		"?upload_prefix=" + url.QueryEscape("http://127.0.0.1:9"): "http://127.0.0.1:9",
		"": "https://api.cloudinary.com",
	} {
		s := newSetup()
		h := &hosts{f: s.f}
		s.http = h
		s.env["CLOUDINARY_URL"] = heldURL + prefix
		s.f.Publish("b1", notifytest.Notification("eager", notifytest.HeldKey, `"public_id":"a"`))
		got := s.run(t, "notifications", "receive", "--batch-id", "b1", "--ack", "--json")
		if got.code != 0 || len(h.seen) != 2 {
			t.Fatalf("%q: exit %d, %d requests, stderr %s", prefix, got.code, len(h.seen), got.stderr)
		}
		for _, host := range h.seen {
			if host != want {
				t.Errorf("%q: sent to %s, want %s", prefix, host, want)
			}
		}
	}
}
