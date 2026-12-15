package upload

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications"
	nt "github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications/notifytest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
)

// The signature check under `cld upload --wait`.

// asyncReply answers an async upload and files its upload notification, signed as opts say.
func asyncReply(signingKey string, opts ...nt.Option) func(r *waitRig, _ int, s sent) (int, string) {
	return func(r *waitRig, _ int, s sent) (int, string) {
		b := s.fields["batch_id"]
		extra := strings.TrimSuffix(strings.TrimPrefix(asset("shoe", ""), "{"), "}")
		r.fake.PublishAt(r.clock.Now().Add(2*time.Second), b, nt.Notification("upload", signingKey, extra), opts...)
		return 200, fmt.Sprintf(`{"status":"pending","public_id":"shoe","batch_id":%q}`, b)
	}
}

// A message that fails its check is never used or acknowledged: the file is an item error API
// with the contract's fix, wait failed, and the run PARTIAL; the stand-in still holds it.
func TestWaitBadSignature(t *testing.T) {
	r := newWaitRig(t, asyncReply(nt.HeldKey, nt.BadSignature()))
	res, err := parsed(t, "--wait", "--param", "async=true").Run(r.rc, []string{"https://example.com/shoe.png"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != output.KindBatch || len(res.Items) != 1 || res.Stop != nil {
		t.Fatalf("result %+v", res)
	}
	it := res.Items[0]
	if it.OK || it.Error.Code != string(clierr.API) || it.Error.Fix != notifications.SignatureError().Fix {
		t.Errorf("item %+v", it.Error)
	}
	rec := output.Record{Fields: it.Fields}
	if fieldOf(t, rec, FieldWait) != "failed" {
		t.Errorf("fields %s", asJSON(t, rec))
	}
	// Nothing from the message is used: the record is the first response's, not the
	// notification's (which has the asset's format).
	if v, _ := rec.Get("format"); v != nil {
		t.Errorf("the failed message was used: %s", asJSON(t, rec))
	}
	r.after(res)
	if len(r.fake.Acked()) != 0 || r.fake.Pending() != 1 {
		t.Errorf("acked %d pending %d", len(r.fake.Acked()), r.fake.Pending())
	}
}

// Another signing key: used and acknowledged as a verified message would be, with one warning
// that names only the key's last four digits.
func TestWaitOtherKey(t *testing.T) {
	r := newWaitRig(t, asyncReply(nt.OtherKey))
	res, err := parsed(t, "--wait", "--param", "async=true").Run(r.rc, []string{"https://example.com/shoe.png"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != output.KindList || fieldOf(t, res.Records[0], FieldWait) != "complete" {
		t.Fatalf("result %+v", res)
	}
	var other []string
	for _, w := range res.Warnings {
		if strings.Contains(w, "another API key") {
			other = append(other, w)
		}
	}
	if len(other) != 1 || other[0] != notifications.OtherKeyWarning(nt.OtherKey) || strings.Contains(other[0], nt.OtherKey) {
		t.Errorf("warnings %q", res.Warnings)
	}
	r.after(res)
	if len(r.fake.Acked()) != 1 || r.fake.Pending() != 0 {
		t.Errorf("acked %d pending %d", len(r.fake.Acked()), r.fake.Pending())
	}
}

// The held key and a matching signature: used with no warning.
func TestWaitVerified(t *testing.T) {
	r := newWaitRig(t, asyncReply(nt.HeldKey, nt.SHA256()))
	res, err := parsed(t, "--wait", "--param", "async=true").Run(r.rc, []string{"https://example.com/shoe.png"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != output.KindList || fieldOf(t, res.Records[0], FieldWait) != "complete" || len(res.Warnings) != 0 {
		t.Fatalf("result %+v warnings %q", res, res.Warnings)
	}
}
