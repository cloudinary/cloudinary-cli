package apicmd

import (
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications"
	nt "github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications/notifytest"
)

// The signature check under `cld api --wait`: a message that fails its check stops the wait with
// API and the contract's fix pointing at the resume command, nothing on stdout and nothing
// acknowledged; a verified one is marked verified in the envelope.
func TestWaitVerification(t *testing.T) {
	t.Parallel()
	for name, opts := range map[string][]nt.Option{"bad": {nt.BadSignature()}, "verified": nil} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newWaitRig(t, "assets", "generate-archive")
			r.respond = func(c apiCall) (int, []byte) {
				return 200, []byte(`{"status":"processing","batch_id":"` + c.Params.Get("batch_id") + `"}`)
			}
			r.publish = func(id string) {
				r.fake.PublishAt(nt.Start.Add(time.Second), id, nt.Notification("generate_archive", nt.HeldKey, `"public_id":"x.zip"`), opts...)
			}
			r.set("resource-type", "image", "public-ids", "a", "async", "true", "wait", "true")
			res, err := r.run()
			if name == "verified" {
				if err != nil {
					t.Fatal(err)
				}
				env := envelopeOf(t, res)
				if len(env.Notifications) != 1 || !env.Notifications[0].Verified || env.Notifications[0].Verification != "verified" {
					t.Errorf("notifications %+v", env.Notifications)
				}
				return
			}
			if !isCode(err, clierr.API) {
				t.Fatalf("err %v, want API", err)
			}
			e := err.(*clierr.Error)
			// One route: inspect the message unverified; the resume command, which verifies and
			// acknowledges, would refuse it again.
			if !strings.HasPrefix(e.Fix, notifications.SignatureError().Fix) || !strings.HasSuffix(e.Fix, " --no-verify") ||
				strings.Contains(e.Fix, "--ack") {
				t.Errorf("fix %q", e.Fix)
			}
			if len(r.fake.Acked()) != 0 || r.fake.Pending() != 1 {
				t.Errorf("acked %d pending %d", len(r.fake.Acked()), r.fake.Pending())
			}
		})
	}
}
