package apicmd

import (
	"errors"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	nt "github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications/notifytest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
)

// TestWaitFirstRequestNotAnsweredNextAction: a first request not answered within --timeout may
// have been accepted; the fix is the resume command alone and next_actions holds the same
// command.
func TestWaitFirstRequestNotAnsweredNextAction(t *testing.T) {
	t.Parallel()
	r := newWaitRig(t, "explode", "explode-resource")
	r.rc.Now = laterClock(nt.Start, 1950*time.Millisecond)
	r.hang = true
	r.rc.Options.Timeout, r.rc.Options.TimeoutSet = 2*time.Second, true
	r.set("resource-type", "image", "public-id", "a", "transformation", "pg_all", "wait", "true", "batch-id", "my-batch")
	_, err := r.run()
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.Timeout {
		t.Fatalf("err %+v", err)
	}
	if a := r.rc.FailActions(); len(a) != 1 || a[0].Command != e.Fix || a[0].Kind != output.ActionRun {
		t.Errorf("next actions %+v, want one: %q", a, e.Fix)
	}
}
