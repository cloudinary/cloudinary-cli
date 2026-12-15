package notifications_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications/notifytest"
)

// The signature check through `cld notifications receive --ack`: each message's verified and
// verification; a failed message is an item error API, never acknowledged; another signing key
// is used with one warning naming only its last four digits; --no-verify makes no check. (A
// sign-in with no secret: internal/cli/notifications_signin_test.go, which needs the sign-in
// stand-in.)
func TestReceiveVerificationStates(t *testing.T) {
	t.Parallel()
	s := newSetup()
	s.f.Publish("b1", notifytest.Notification("upload", notifytest.HeldKey, `"public_id":"sha1"`))
	s.f.Publish("b1", notifytest.Notification("upload", notifytest.HeldKey, `"public_id":"sha256"`), notifytest.SHA256())
	s.f.Publish("b1", notifytest.Notification("eager", notifytest.OtherKey, `"public_id":"other1"`))
	s.f.Publish("b1", notifytest.Notification("eager", notifytest.OtherKey, `"public_id":"other2"`))
	s.f.Publish("b1", notifytest.Notification("eager", notifytest.HeldKey, `"public_id":"bad"`), notifytest.BadSignature())
	got := s.run(t, "notifications", "receive", "--batch-id", "b1", "--ack", "--json")
	if got.code != 11 || got.errorCode(t) != "PARTIAL" {
		t.Fatalf("exit %d, stderr %s", got.code, got.stderr)
	}
	want := map[string]struct{ verified, verification, ack, code string }{
		"sha1":   {"true", "verified", "acked", ""},
		"sha256": {"true", "verified", "acked", ""},
		"other1": {"false", "signed with another key", "acked", ""},
		"other2": {"false", "signed with another key", "acked", ""},
		"bad":    {"false", "failed", "not sent", "API"},
	}
	recs := got.records(t)
	if len(recs) != len(want) {
		t.Fatalf("%d records: %s", len(recs), got.stdout)
	}
	for _, rec := range recs {
		var n struct {
			PublicID string `json:"public_id"`
		}
		_ = json.Unmarshal(rec["notification"], &n)
		w, ok := want[n.PublicID]
		if !ok {
			t.Errorf("unexpected record %v", rec)
			continue
		}
		var e struct{ Code string }
		_ = json.Unmarshal(rec["error"], &e)
		if string(rec["verified"]) != w.verified || str(t, rec, "verification") != w.verification ||
			str(t, rec, "ack") != w.ack || e.Code != w.code {
			t.Errorf("%s: verified %s verification %s ack %s code %q", n.PublicID, rec["verified"],
				str(t, rec, "verification"), str(t, rec, "ack"), e.Code)
		}
	}
	if s.f.Pending() != 1 {
		t.Errorf("%d pending, want the failed one only", s.f.Pending())
	}
	var other []string
	for _, w := range got.strs(t, "warnings") {
		if strings.Contains(w, "another API key") {
			other = append(other, w)
		}
	}
	if len(other) != 1 || !strings.Contains(other[0], "ending 8765") || strings.Contains(got.stderr, notifytest.OtherKey) {
		t.Errorf("warnings for another key %q", other)
	}

	// --no-verify: every message not checked, the failed one included, and all acknowledged.
	s = newSetup()
	s.f.Publish("b1", notifytest.Notification("eager", notifytest.HeldKey, `"public_id":"bad"`), notifytest.BadSignature())
	s.f.Publish("b1", notifytest.Notification("eager", notifytest.OtherKey, `"public_id":"other"`))
	got = s.run(t, "notifications", "receive", "--batch-id", "b1", "--ack", "--no-verify", "--json")
	if got.code != 0 || s.f.Pending() != 0 {
		t.Fatalf("--no-verify: exit %d pending %d stderr %s", got.code, s.f.Pending(), got.stderr)
	}
	for _, rec := range got.records(t) {
		if str(t, rec, "verification") != "not checked" || string(rec["verified"]) != "false" {
			t.Errorf("--no-verify record %v", rec)
		}
	}
	if w := got.strs(t, "warnings"); len(w) != 0 {
		t.Errorf("--no-verify warnings %q", w)
	}
}
