package notifytest

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications"
)

func client(t *testing.T, f *Fake) *notifications.Client {
	t.Helper()
	return f.Client(HeldKey)
}

func read(t *testing.T, c *notifications.Client, addr notifications.Address, wait, vt int) []notifications.Message {
	t.Helper()
	msgs, err := c.Receive(context.Background(), addr, notifications.ReceiveOptions{WaitSeconds: wait, MaxMessages: 10, Visibility: vt})
	if err != nil {
		t.Fatalf("Receive: %v", err)
	}
	return msgs
}

func ack(t *testing.T, c *notifications.Client, handles ...string) []string {
	t.Helper()
	rs, err := c.Ack(context.Background(), handles)
	if err != nil {
		t.Fatalf("Ack: %v", err)
	}
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = string(r.Status)
	}
	return out
}

func TestFakeBatchesAndChannels(t *testing.T) {
	t.Parallel()
	f := New(NewClock(Start))
	up := Notification("upload", HeldKey, `"public_id":"a"`)
	f.Publish("b1", up)
	f.PublishChannel("orders", Notification("eager", HeldKey, `"public_id":"c"`))
	c := client(t, f)
	got := read(t, c, notifications.Address{BatchID: "b1"}, 0, 30)
	if len(got) != 1 || got[0].BatchID != "b1" || got[0].Channel != "" || string(got[0].Notification) != string(up) {
		t.Fatalf("batch read %+v", got)
	}
	if got[0].Verification != notifications.Verified {
		t.Errorf("verification %q", got[0].Verification)
	}
	if got := read(t, c, notifications.Address{BatchID: "b2"}, 0, 30); len(got) != 0 {
		t.Errorf("another batch read %d", len(got))
	}
	ch := read(t, c, notifications.Address{Channel: "orders"}, 0, 30)
	if len(ch) != 1 || ch[0].Channel != "orders" || ch[0].BatchID != "" || ch[0].Type() != "eager" {
		t.Errorf("channel read %+v", ch)
	}
	if f.Pending() != 2 {
		t.Errorf("pending %d", f.Pending())
	}
}

// TestFakeVisibility follows the service: hidden after a read, back after the visibility time
// with a new handle and the same bytes; the old handle is expired, the current one acked, then
// expired; text that is not a handle is malformed.
func TestFakeVisibility(t *testing.T) {
	t.Parallel()
	clock := NewClock(Start)
	f := New(clock)
	f.Publish("b", Notification("upload", HeldKey, `"public_id":"a"`))
	c := client(t, f)
	first := read(t, c, notifications.Address{BatchID: "b"}, 0, 5)
	if len(first) != 1 {
		t.Fatalf("first read %d", len(first))
	}
	if again := read(t, c, notifications.Address{BatchID: "b"}, 0, 5); len(again) != 0 {
		t.Fatalf("read while hidden: %d", len(again))
	}
	clock.Advance(6 * time.Second)
	second := read(t, c, notifications.Address{BatchID: "b"}, 0, 5)
	if len(second) != 1 || second[0].Handle == first[0].Handle || second[0].Key() != first[0].Key() {
		t.Fatalf("redelivery %+v", second)
	}
	if got := ack(t, c, first[0].Handle, second[0].Handle); strings.Join(got, ",") != "expired,acked" {
		t.Errorf("ack %v", got)
	}
	if got := ack(t, c, second[0].Handle, "not-a-handle!", first[0].Handle); strings.Join(got, ",") != "expired,malformed,expired" {
		t.Errorf("ack again %v", got)
	}
	if f.Pending() != 0 || len(f.Acked()) != 1 || string(f.Acked()[0]) != string(first[0].Notification) {
		t.Errorf("pending %d, acked %d", f.Pending(), len(f.Acked()))
	}
	// A handle whose visibility ran out is expired, even if nothing read the message since.
	f.Publish("b", Notification("eager", HeldKey, `"public_id":"a"`))
	m := read(t, c, notifications.Address{BatchID: "b"}, 0, 5)
	clock.Advance(5 * time.Second)
	if got := ack(t, c, m[0].Handle); got[0] != "expired" {
		t.Errorf("lapsed handle %v", got)
	}
}

// TestFakeLongPoll: a read waits on the clock: empty after its wait ({}), or as soon as a
// message arrives within it.
func TestFakeLongPoll(t *testing.T) {
	t.Parallel()
	clock := NewClock(Start)
	f := New(clock)
	c := client(t, f)
	if got := read(t, c, notifications.Address{BatchID: "b"}, 20, 30); len(got) != 0 || clock.Now() != Start.Add(20*time.Second) {
		t.Fatalf("empty read: %d messages, clock %v", len(got), clock.Now().Sub(Start))
	}
	if body := f.Calls()[0].Answer; body != "{}" {
		t.Errorf("empty answer %q", body)
	}
	f.PublishAt(Start.Add(27*time.Second), "b", Notification("upload", HeldKey, ""))
	late := read(t, c, notifications.Address{BatchID: "b"}, 20, 30)
	if len(late) != 1 || clock.Now() != Start.Add(27*time.Second) {
		t.Fatalf("late message: %d messages, clock %v", len(late), clock.Now().Sub(Start))
	}
	ack(t, c, late[0].Handle)
	// Never delivered: every read is empty.
	f.PublishAt(Start.Add(time.Hour), "b", Notification("eager", HeldKey, ""))
	if got := read(t, c, notifications.Address{BatchID: "b"}, 60, 30); len(got) != 0 {
		t.Errorf("message before its time: %d", len(got))
	}
}

// TestFakeDuplicate: the same notification delivered twice reads as two messages with the
// same key.
func TestFakeDuplicate(t *testing.T) {
	t.Parallel()
	f := New(NewClock(Start))
	n := Notification("upload", HeldKey, "")
	f.Publish("b", n)
	f.Publish("b", n)
	got := read(t, client(t, f), notifications.Address{BatchID: "b"}, 0, 30)
	if len(got) != 2 || got[0].Key() != got[1].Key() || got[0].Handle == got[1].Handle {
		t.Errorf("duplicate %+v", got)
	}
}

// TestFakeSignatures: a bad signature fails the check; another key is not checked; SHA-256.
func TestFakeSignatures(t *testing.T) {
	t.Parallel()
	f := New(NewClock(Start))
	f.Publish("b", Notification("upload", HeldKey, ""), BadSignature())
	f.Publish("b", Notification("eager", OtherKey, ""))
	f.Publish("b", Notification("explode", HeldKey, ""), SHA256())
	got := read(t, client(t, f), notifications.Address{BatchID: "b"}, 0, 30)
	want := []notifications.Verification{notifications.Failed, notifications.OtherKey, notifications.Verified}
	for i, m := range got {
		if m.Verification != want[i] {
			t.Errorf("message %d (%s): %q, want %q", i, m.Type(), m.Verification, want[i])
		}
	}
}

// TestFakeFaults: each fault answers one request in turn, then the service answers normally.
func TestFakeFaults(t *testing.T) {
	t.Parallel()
	f := New(NewClock(Start))
	f.Publish("b", Notification("upload", HeldKey, ""))
	// A read is sent again once after a dropped connection, so two drops are one failure.
	f.Fail(RateLimited(7), Unavailable(), Dropped(), Dropped(), Unauthorized("Invalid api_key"), Forbidden("token has no user"))
	c := client(t, f)
	opts := notifications.ReceiveOptions{WaitSeconds: 0, MaxMessages: 10, Visibility: 30, Once: true}
	try := func() error {
		_, err := c.Receive(context.Background(), notifications.Address{BatchID: "b"}, opts)
		return err
	}
	codes := []clierr.Code{clierr.RateLimited, clierr.API, clierr.Network, clierr.AuthInvalid, clierr.Forbidden}
	for i, want := range codes {
		err := try()
		var e *clierr.Error
		if !errors.As(err, &e) || e.Code != want {
			t.Fatalf("fault %d: %v, want %s", i, err, want)
		}
		if want == clierr.RateLimited && (e.RetryAfter == nil || *e.RetryAfter != 7) {
			t.Errorf("retry after %v", e.RetryAfter)
		}
		if want == clierr.Forbidden && !strings.Contains(e.Fix, "token has no user") {
			t.Errorf("403 fix %q", e.Fix)
		}
	}
	if got := read(t, c, notifications.Address{BatchID: "b"}, 0, 30); len(got) != 1 {
		t.Errorf("after the faults: %d", len(got))
	}
}

// TestFakeDroppedOnce: a dropped connection the transport sends again after is one fault.
func TestFakeDroppedOnce(t *testing.T) {
	t.Parallel()
	f := New(NewClock(Start))
	f.Publish("b", Notification("upload", HeldKey, ""))
	f.Fail(Dropped())
	if got := read(t, client(t, f), notifications.Address{BatchID: "b"}, 0, 30); len(got) != 1 || len(f.Calls()) != 2 {
		t.Errorf("%d messages, %d calls", len(got), len(f.Calls()))
	}
}

// TestFakeAckUnavailable: the first n acknowledgement statuses are unavailable.
func TestFakeAckUnavailable(t *testing.T) {
	t.Parallel()
	f := New(NewClock(Start))
	f.Publish("b", Notification("upload", HeldKey, ""))
	c := client(t, f)
	m := read(t, c, notifications.Address{BatchID: "b"}, 0, 30)
	f.AckUnavailable(2)
	if got := ack(t, c, m[0].Handle); got[0] != "acked" || len(f.Calls()) != 4 {
		t.Errorf("ack %v after %d calls", got, len(f.Calls()))
	}
}

// TestFakeRefusesWhatTheServiceRefuses: both or neither address, a limit out of range, no
// credentials, a wrong cloud.
func TestFakeRefusesWhatTheServiceRefuses(t *testing.T) {
	t.Parallel()
	f := New(NewClock(Start))
	for _, c := range []struct {
		query  string
		status int
		body   string
	}{
		{"batch_id=a&channel=b&wait_seconds=0&max_messages=1&visibility_timeout=1", 400, "NT_00001"},
		{"wait_seconds=0&max_messages=1&visibility_timeout=1", 400, "NT_00001"},
		{"batch_id=a&wait_seconds=0&max_messages=1&visibility_timeout=0", 400, `"visibility_timeout: provided parameter`},
	} {
		status, body := f.Serve("GET", "/v2/notifications/demo/messages?"+c.query, "Basic x", "")
		if status != c.status || !strings.Contains(body, c.body) {
			t.Errorf("%s: %d %s", c.query, status, body)
		}
	}
	if status, body := f.Serve("GET", "/v2/notifications/demo/messages?batch_id=a", "", ""); status != 401 || !strings.Contains(body, "NT_00101") {
		t.Errorf("no credentials: %d %s", status, body)
	}
	if status, _ := f.Serve("GET", "/v2/notifications/other/messages?batch_id=a", "Basic x", ""); status != 404 {
		t.Errorf("other cloud: %d", status)
	}
}

// TestFakeOnCall: the hook sees every request in turn, numbered from 1.
func TestFakeOnCall(t *testing.T) {
	t.Parallel()
	f := New(NewClock(Start))
	var seen []string
	f.OnCall = func(n int, call Call) { seen = append(seen, call.Method+" "+call.Path) }
	c := client(t, f)
	read(t, c, notifications.Address{BatchID: "b"}, 0, 30)
	ack(t, c, "h-unknown")
	if strings.Join(seen, "|") != "GET /v2/notifications/demo/messages|POST /v2/notifications/demo/messages/ack" {
		t.Errorf("calls %v", seen)
	}
}
