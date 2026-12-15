package cli

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	nt "github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications/notifytest"
)

// notifyRoute sends the notification service's paths to the stand-in, recording their
// Authorization, and everything else to next.
type notifyRoute struct {
	fake  *nt.Fake
	next  http.RoundTripper
	authz []string
}

func (n *notifyRoute) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasPrefix(r.URL.Path, "/v2/notifications/") {
		n.authz = append(n.authz, r.Header.Get("Authorization"))
		return n.fake.Do(r)
	}
	return n.next.RoundTrip(r)
}

// TestNotificationsSignedInNoSecret: a sign-in holds no API
// secret, so messages are marked "no secret", one warning says why, and the run proceeds and
// acknowledges them. The requests carry the sign-in's token, never Basic.
func TestNotificationsSignedInNoSecret(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	access, refresh := r.srv.Issue()
	r.seed(t, access, refresh, "demo")
	route := &notifyRoute{fake: nt.New(nt.NewClock(nt.Start))}
	route.fake.Publish("b1", nt.Notification("upload", nt.HeldKey, `"public_id":"a"`))
	route.fake.Publish("b1", nt.Notification("eager", nt.HeldKey, `"public_id":"a"`))
	rc, stderr := r.rc(runOpts{})
	route.next = rc.HTTP.(*http.Client).Transport
	rc.HTTP.(*http.Client).Transport = route
	rc.Now, rc.Sleep = route.fake.Clock.Now, route.fake.Clock.Sleep
	res := runWith(t.Context(), rc, []string{"notifications", "receive", "--batch-id", "b1", "--ack", "--json"})
	res.stderr = stderr.String()
	if res.code != 0 {
		t.Fatalf("exit %d stderr %s", res.code, res.stderr)
	}
	var recs []map[string]any
	if err := json.Unmarshal([]byte(res.stdout), &recs); err != nil || len(recs) != 2 {
		t.Fatalf("stdout %q", res.stdout)
	}
	for _, rec := range recs {
		if rec["verification"] != "no secret" || rec["verified"] != false || rec["ack"] != "acked" {
			t.Errorf("record %v", rec)
		}
	}
	lines := strings.Split(strings.TrimSpace(res.stderr), "\n")
	var sum struct{ Warnings []string }
	_ = json.Unmarshal([]byte(lines[len(lines)-1]), &sum)
	n := 0
	for _, w := range sum.Warnings {
		if w == "Notifications were not verified: this configuration has no API secret." {
			n++
		}
	}
	if n != 1 || route.fake.Pending() != 0 {
		t.Errorf("warnings %q, pending %d", sum.Warnings, route.fake.Pending())
	}
	for _, a := range route.authz {
		if a != "Bearer "+access {
			t.Errorf("Authorization %q, want the sign-in's token", a)
		}
	}
	if strings.Contains(res.stdout+res.stderr, access) {
		t.Error("the token reached a stream")
	}
}
