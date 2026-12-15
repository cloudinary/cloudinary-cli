package upload

import (
	"fmt"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	nt "github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications/notifytest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
)

// A background upload that failed, in an output that does not carry every field (the table,
// --fields, --jq): its error notification is left unacknowledged, and the next action reads it
// with the follow form, with --count 1: exactly one message is outstanding, so it stops once
// that message has reappeared rather than reading until its --timeout.
func TestWaitFailedUnacknowledgedCount(t *testing.T) {
	r := newWaitRig(t, func(r *waitRig, _ int, s sent) (int, string) {
		b := s.fields["batch_id"]
		r.fake.PublishAt(r.clock.Now().Add(2*time.Second), b, nt.Notification("", "",
			fmt.Sprintf(`"error":{"message":"Resource not found - https://example.com/missing.png","status":404,"batch_id":%q}`, b)))
		return 200, fmt.Sprintf(`{"status":"pending","public_id":"missing","batch_id":%q}`, b)
	})
	r.rc.OutputWhole = false
	res, err := parsed(t, "--wait", "--param", "async=true").Run(r.rc, []string{"https://example.com/missing.png"})
	if err != nil {
		t.Fatal(err)
	}
	id := r.api.reqs[0].fields["batch_id"]
	want := "cld notifications receive --batch-id " + id + " --ack --follow --count 1 --timeout 70"
	if len(res.NextActions) != 1 || res.NextActions[0].Command != want || res.NextActions[0].Kind != output.ActionRun {
		t.Errorf("next actions %+v, want %q", res.NextActions, want)
	}
	r.after(res)
	if len(r.fake.Acked()) != 0 {
		t.Errorf("%d acknowledged: the output does not carry the whole item", len(r.fake.Acked()))
	}
}

// A rate limit while waiting: the fix is the resume command alone, and next_actions holds the
// same command, in both output modes.
func TestWaitRateLimitedNextAction(t *testing.T) {
	for _, whole := range []bool{true, false} {
		r := newWaitRig(t, eagerReply)
		r.rc.OutputWhole = whole
		r.fake.Fail(nt.RateLimited(300))
		f := write(t, t.TempDir(), "shoe.png", "PNG")
		res, err := parsed(t, "--wait", "--param", "eager=w_10|w_20").Run(r.rc, []string{f})
		if err != nil {
			t.Fatal(err)
		}
		if res.Stop == nil || res.Stop.Code != clierr.RateLimited {
			t.Fatalf("whole %t: stop %+v", whole, res.Stop)
		}
		if len(res.NextActions) != 1 || res.NextActions[0].Command != res.Stop.Fix || res.NextActions[0].Kind != output.ActionRun {
			t.Errorf("whole %t: next actions %+v, want one: %q", whole, res.NextActions, res.Stop.Fix)
		}
	}
}
