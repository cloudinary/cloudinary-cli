package wait

import (
	"context"
	"testing"
	"time"

	nt "github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications/notifytest"
)

// TestRemaining: after a wait that did not finish, Remaining is how many distinct messages the
// resume command will return: those the rule still expects plus those read and not
// acknowledged (unrecognised ones included). It is 0, unknown, when the rule cannot say how many
// it expects: an asynchronous upload whose upload notification has not arrived.
func TestRemaining(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		rule    Rule
		publish [][]byte
		written bool // the caller wrote the messages used into its result
		want    int
	}{
		{"explode, nothing read", Rule{Kind: KindExplode, Operation: "explodeResource"}, nil, false, 1},
		{"explode, one unrecognised read", Rule{Kind: KindExplode, Operation: "explodeResource"}, [][]byte{upload("")}, false, 2},
		{"archive", Rule{Kind: KindArchive, Operation: "generateArchive"}, nil, false, 1},
		{"explicit eager", Rule{Kind: KindEager, Operation: "explicitAsset", Eager: 1}, nil, false, 1},
		{"upload eager, upload read", Rule{Kind: KindEager, Operation: "upload", Eager: 1, NeedUpload: true}, [][]byte{upload("")}, false, 2},
		{"upload eager, upload written", Rule{Kind: KindEager, Operation: "upload", Eager: 1, NeedUpload: true}, [][]byte{upload("")}, true, 1},
		{"upload eager, nothing read", Rule{Kind: KindEager, Operation: "upload", Eager: 1, NeedUpload: true}, nil, false, 2},
		{"async upload, nothing read", Rule{Kind: KindUploadAsync, Operation: "upload"}, nil, false, 0},
		{"async upload with eager, upload read", Rule{Kind: KindUploadAsync, Operation: "upload"},
			[][]byte{upload(`,"eager":[{"status":"processing"}]`)}, false, 2},
	} {
		r := newRig(t)
		for _, p := range c.publish {
			r.fake.Publish(batch, p)
		}
		out, err := r.wait(context.Background(), c.rule, 4*time.Second)
		_ = asTimeout(t, err)
		if c.written {
			out.MarkWritten(out.Status.Used...)
		}
		if got := out.Remaining(); got != c.want {
			t.Errorf("%s: Remaining %d, want %d", c.name, got, c.want)
		}
	}
	// A duplicate delivery counts once.
	r := newRig(t)
	r.fake.Publish(batch, nt.Notification("upload", nt.HeldKey, `"public_id":"x"`))
	opts := r.options(200 * time.Second)
	out, err := Wait(context.Background(), r.client, batch, Rule{Kind: KindExplode, Operation: "explodeResource"}, opts)
	_ = asTimeout(t, err)
	if reads := len(r.fake.Calls()); reads < 3 {
		t.Fatalf("%d reads: the message was not delivered again", reads)
	}
	if got := out.Remaining(); got != 2 {
		t.Errorf("after a redelivery: Remaining %d, want 2", got)
	}
}

// TestRemainingAfterFailure: once the service reported a failure, nothing more is expected:
// Remaining is the messages read and not in the caller's result, unrecognised ones included,
// so the follow form of the resume command stops once they have reappeared. An asynchronous
// upload that failed before its upload notification arrived still knows its count.
func TestRemainingAfterFailure(t *testing.T) {
	t.Parallel()
	failure := nt.Notification("", nt.HeldKey, `"error":{"message":"Resource not found","status":404}`)
	for _, c := range []struct {
		name    string
		rule    Rule
		publish [][]byte
		written bool
		want    int
	}{
		{"async upload, error read", Rule{Kind: KindUploadAsync, Operation: "upload"}, [][]byte{failure}, false, 1},
		{"async upload, error written", Rule{Kind: KindUploadAsync, Operation: "upload"}, [][]byte{failure}, true, 0},
		{"upload eager, upload and error read", Rule{Kind: KindEager, Operation: "upload", Eager: 1, NeedUpload: true},
			[][]byte{upload(""), failure}, false, 2},
	} {
		r := newRig(t)
		for _, p := range c.publish {
			r.fake.Publish(batch, p)
		}
		out, err := r.wait(context.Background(), c.rule, 4*time.Second)
		if err != nil || out.State != Failed {
			t.Fatalf("%s: state %s, err %v", c.name, out.State, err)
		}
		if c.written {
			out.MarkWritten(out.Status.Used...)
		}
		if got := out.Remaining(); got != c.want {
			t.Errorf("%s: Remaining %d, want %d", c.name, got, c.want)
		}
	}
}
