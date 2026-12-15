package wait

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

var recordingsDir = filepath.Join("..", "..", "..", "..", "testdata", "recordings", "notifications")

type recordedRow struct {
	Operation string            `json:"operation"`
	Response  json.RawMessage   `json:"response"`
	Reads     []json.RawMessage `json:"reads"`
	Request   struct {
		Params map[string]any `json:"params"`
	} `json:"request"`
}

func loadRow(t *testing.T, name string) recordedRow {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(recordingsDir, "row-"+name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var r recordedRow
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

// bodySender answers every request with one read body.
type bodySender struct{ body []byte }

func (b bodySender) Do(context.Context, transport.Request) (transport.Response, error) {
	return transport.Response{Status: 200, Body: b.body}, nil
}

// messages parses a recorded read through the client, unchecked.
func messages(t *testing.T, read json.RawMessage) []notifications.Message {
	t.Helper()
	c := &notifications.Client{Transport: bodySender{read}, Cloud: "demo", NoVerify: true}
	msgs, err := c.Receive(context.Background(), notifications.Address{BatchID: "x"}, notifications.DefaultReceiveOptions())
	if err != nil {
		t.Fatal(err)
	}
	return msgs
}

// batchOf is the batch ID a row's request sent.
func batchOf(r recordedRow) string {
	s, _ := r.Request.Params["batch_id"].(string)
	return s
}

func TestRuleForRecordings(t *testing.T) {
	t.Parallel()
	cases := []struct {
		row   string
		kind  Kind
		eager int
		final State
		// afterFirst is the state after the first read alone, for rows with two reads.
		afterFirst State
		failure    string
	}{
		{"a", KindNone, 0, Complete, "", ""},
		{"b", KindUploadAsync, 0, Complete, "", ""},
		{"c", KindEager, 2, Complete, Pending, ""},
		{"c2", KindEager, 2, Failed, "", "Unknown or invalid referenced image"},
		{"d", KindEager, 1, Complete, "", ""},
		{"e", KindArchive, 0, Complete, "", ""},
		{"f", KindExplode, 0, Complete, "", ""},
		{"h", KindUploadAsync, 0, Failed, "", "Resource not found"},
		{"i", KindUploadAsync, 0, Complete, Pending, ""},
	}
	for _, tc := range cases {
		r := loadRow(t, tc.row)
		rule, err := RuleFor(r.Operation, r.Response)
		if err != nil {
			t.Fatalf("row %s: %v", tc.row, err)
		}
		if rule.Kind != tc.kind || rule.Eager != tc.eager {
			t.Errorf("row %s: rule %+v, want kind %s with %d eager", tc.row, rule, tc.kind, tc.eager)
		}
		batch := batchOf(r)
		if got := rule.Evaluate(batch, nil); (tc.kind == KindNone) != (got.State == Complete) || (tc.kind != KindNone && got.State != Pending) {
			t.Errorf("row %s with nothing read: %s", tc.row, got.State)
		}
		var all []notifications.Message
		for i, read := range r.Reads {
			all = append(all, messages(t, read)...)
			got := rule.Evaluate(batch, all)
			if i == 0 && tc.afterFirst != "" && got.State != tc.afterFirst {
				t.Errorf("row %s after the first read: %s", tc.row, got.State)
			}
		}
		got := rule.Evaluate(batch, all)
		if got.State != tc.final {
			t.Errorf("row %s: %s, want %s (%+v)", tc.row, got.State, tc.final, got)
		}
		if tc.kind != KindNone && got.State != Pending && len(got.Used) != len(all) {
			t.Errorf("row %s: used %d of %d", tc.row, len(got.Used), len(all))
		}
		if len(got.Unrecognised) != 0 && tc.kind != KindNone {
			t.Errorf("row %s: unrecognised %d", tc.row, len(got.Unrecognised))
		}
		if !strings.Contains(got.Failure, tc.failure) || (tc.failure == "") != (got.Failure == "") {
			t.Errorf("row %s: failure %q", tc.row, got.Failure)
		}
	}
}

// TestRuleRoles: what each role holds once complete.
func TestRuleRoles(t *testing.T) {
	t.Parallel()
	r := loadRow(t, "c")
	rule, _ := RuleFor(r.Operation, r.Response)
	all := append(messages(t, r.Reads[0]), messages(t, r.Reads[1])...)
	got := rule.Evaluate(batchOf(r), all)
	if got.Upload == nil || got.Upload.Type() != "upload" || got.Eager == nil || got.Eager.Type() != "eager" || got.Result != nil {
		t.Errorf("roles %+v", got)
	}
	h := loadRow(t, "h")
	rule, _ = RuleFor(h.Operation, h.Response)
	got = rule.Evaluate(batchOf(h), messages(t, h.Reads[0]))
	if got.FailStatus != 404 || got.Failure != "Resource not found - https://example.com/cld-cli-does-not-exist-rec01.png" {
		t.Errorf("failure %d %q", got.FailStatus, got.Failure)
	}
	e := loadRow(t, "e")
	rule, _ = RuleFor(e.Operation, e.Response)
	if got = rule.Evaluate(batchOf(e), messages(t, e.Reads[0])); got.Result == nil || got.Result.Type() != "generate_archive" {
		t.Errorf("archive result %+v", got)
	}
}

// msg is a message filed under batch with the notification text.
func msg(batch, handle, notification string) notifications.Message {
	return notifications.Message{Handle: handle, BatchID: batch, Notification: json.RawMessage(notification)}
}

// TestRuleMatchesTheEnvelope: messages are matched by the envelope's batch ID, never by a
// batch_id inside the notification.
func TestRuleMatchesTheEnvelope(t *testing.T) {
	t.Parallel()
	rule := Rule{Kind: KindArchive, Operation: "generateArchive"}
	inside := msg("someone-else", "h1", `{"notification_type":"generate_archive","batch_id":"mine"}`)
	got := rule.Evaluate("mine", []notifications.Message{inside})
	if got.State != Pending || len(got.Unrecognised) != 1 {
		t.Errorf("payload batch_id matched: %+v", got)
	}
	outside := msg("mine", "h2", `{"notification_type":"generate_archive","batch_id":"service-token"}`)
	if got := rule.Evaluate("mine", []notifications.Message{outside}); got.State != Complete {
		t.Errorf("envelope batch_id not matched: %+v", got)
	}
}

// TestRuleUnrecognised: a type the rule does not expect, and a second message for a role
// already filled, are unrecognised and never used.
func TestRuleUnrecognised(t *testing.T) {
	t.Parallel()
	b := "mine"
	cases := []struct {
		rule Rule
		msgs []notifications.Message
		want State
	}{
		{Rule{Kind: KindArchive}, []notifications.Message{msg(b, "1", `{"notification_type":"explode"}`)}, Pending},
		{Rule{Kind: KindExplode}, []notifications.Message{msg(b, "1", `{"notification_type":"multi"}`), msg(b, "2", `{"notification_type":"explode"}`)}, Complete},
		{Rule{Kind: KindEager, Eager: 1}, []notifications.Message{msg(b, "1", `{"notification_type":"upload"}`), msg(b, "2", `{"notification_type":"eager","eager":[{"transformation":"w_1"}]}`)}, Complete},
		{Rule{Kind: KindUploadAsync}, []notifications.Message{msg(b, "1", `{"notification_type":"upload"}`), msg(b, "2", `{"notification_type":"upload","other":1}`)}, Complete},
		{Rule{Kind: KindUploadAsync}, []notifications.Message{msg(b, "1", `{"public_id":"no type"}`)}, Pending},
	}
	for i, tc := range cases {
		got := tc.rule.Evaluate(b, tc.msgs)
		if got.State != tc.want || len(got.Unrecognised) != 1 || len(got.Used)+len(got.Unrecognised) != len(tc.msgs) {
			t.Errorf("case %d: %s, used %d, unrecognised %d", i, got.State, len(got.Used), len(got.Unrecognised))
		}
	}
}

// TestRuleEagerCount: an eager notification must cover every transformation asked for; the
// upload notification of an asynchronous upload says how many when the response could not.
func TestRuleEagerCount(t *testing.T) {
	t.Parallel()
	b := "mine"
	one := msg(b, "e", `{"notification_type":"eager","eager":[{"transformation":"w_1","secure_url":"x"}]}`)
	two := msg(b, "e2", `{"notification_type":"eager","eager":[{"transformation":"w_1"},{"transformation":"w_2"}]}`)
	up := msg(b, "u", `{"notification_type":"upload","eager":[{"status":"processing"},{"status":"processing"}]}`)
	upDone := msg(b, "u", `{"notification_type":"upload"}`)
	explicit := Rule{Kind: KindEager, Eager: 2}
	if got := explicit.Evaluate(b, []notifications.Message{one}); got.State != Pending {
		t.Errorf("one of two eager: %s", got.State)
	}
	if got := explicit.Evaluate(b, []notifications.Message{two}); got.State != Complete {
		t.Errorf("two of two eager: %s", got.State)
	}
	async := Rule{Kind: KindUploadAsync}
	if got := async.Evaluate(b, []notifications.Message{up}); got.State != Pending {
		t.Errorf("upload with eager processing alone: %s", got.State)
	}
	if got := async.Evaluate(b, []notifications.Message{one, up}); got.State != Pending {
		t.Errorf("upload with two processing and one eager: %s", got.State)
	}
	if got := async.Evaluate(b, []notifications.Message{two, up}); got.State != Complete {
		t.Errorf("eager before upload: %s", got.State)
	}
	if got := async.Evaluate(b, []notifications.Message{upDone}); got.State != Complete {
		t.Errorf("upload with nothing in the background: %s", got.State)
	}
	withUpload := Rule{Kind: KindEager, Eager: 1, NeedUpload: true}
	if got := withUpload.Evaluate(b, []notifications.Message{one}); got.State != Pending {
		t.Errorf("eager without the upload: %s", got.State)
	}
}

// TestRuleErrorNotification: a notification with error and no type fails every kind that
// reads, with the service's message and status.
func TestRuleErrorNotification(t *testing.T) {
	t.Parallel()
	failed := msg("b", "1", `{"error":{"message":"Archive failed","status":400}}`)
	for _, k := range []Kind{KindUploadAsync, KindEager, KindArchive, KindExplode} {
		got := Rule{Kind: k, Eager: 1}.Evaluate("b", []notifications.Message{failed})
		if got.State != Failed || got.Failure != "Archive failed" || got.FailStatus != 400 || len(got.Used) != 1 {
			t.Errorf("%s: %+v", k, got)
		}
	}
}

func TestRuleForResponses(t *testing.T) {
	t.Parallel()
	cases := []struct {
		op, response string
		kind         Kind
		eager        int
		upload       bool
	}{
		{"upload", `{"public_id":"a"}`, KindNone, 0, false},
		{"uploadNoResourceType", `{"status":"pending"}`, KindUploadAsync, 0, false},
		{"upload", `{"eager":[{"status":"processing"},{"status":"processing"}]}`, KindEager, 2, true},
		{"upload", `{"eager":[{"transformation":"w_1","secure_url":"x"}]}`, KindNone, 0, false},
		{"explicitAsset", `{"eager":[{"status":"processing"}]}`, KindEager, 1, false},
		{"explicitAsset", `{"public_id":"a"}`, KindNone, 0, false},
		{"generateArchive", `{"status":"processing","batch_id":"x"}`, KindArchive, 0, false},
		{"generateArchive", `{"public_id":"a.zip","secure_url":"x"}`, KindNone, 0, false},
		{"explodeResource", `{"status":"processing"}`, KindExplode, 0, false},
		{"explodeResource", `{"status":"done"}`, KindNone, 0, false},
	}
	for _, tc := range cases {
		rule, err := RuleFor(tc.op, []byte(tc.response))
		if err != nil {
			t.Fatalf("%s %s: %v", tc.op, tc.response, err)
		}
		if rule.Kind != tc.kind || rule.Eager != tc.eager || rule.NeedUpload != tc.upload || rule.Operation != tc.op {
			t.Errorf("%s %s: %+v", tc.op, tc.response, rule)
		}
	}
	if _, err := RuleFor("upload", []byte(`<html>`)); err == nil {
		t.Error("a response that is not JSON gave a rule")
	}
}

// TestOperations: exactly the five operations of the contract, each with its help line; any
// other is USAGE naming the manual route.
func TestOperations(t *testing.T) {
	t.Parallel()
	want := map[string]string{
		"upload":               "--wait: waits for the upload and eager notifications",
		"uploadNoResourceType": "--wait: waits for the upload and eager notifications",
		"explicitAsset":        "--wait: waits for the eager notification (with --eager-async)",
		"generateArchive":      "--wait: waits for the archive (with --async)",
		"explodeResource":      "--wait: waits for the derived pages",
	}
	if len(Operations) != len(want) {
		t.Errorf("%d operations", len(Operations))
	}
	for _, op := range Operations {
		if want[op.ID] != op.Help {
			t.Errorf("%s: help %q", op.ID, op.Help)
		}
		if got, ok := Supported(op.ID); !ok || got != op {
			t.Errorf("Supported(%s) = %v, %v", op.ID, got, ok)
		}
	}
	for _, id := range []string{"multi", "sprite", "uploadChunk", "destroyAsset", "Upload", ""} {
		if _, ok := Supported(id); ok {
			t.Errorf("%q is supported", id)
		}
		_, err := RuleFor(id, []byte(`{"status":"processing"}`))
		var e *clierr.Error
		if !errors.As(err, &e) || e.Code != clierr.Usage {
			t.Fatalf("%q: %v", id, err)
		}
		wantMsg := "--wait is not offered for " + id + ". Send it with --notification-url 'poll://*' --batch-id <id>, then run cld notifications receive --batch-id <id>."
		if e.Message+" "+e.Fix != wantMsg && e.Message != wantMsg {
			t.Errorf("%q: message %q fix %q", id, e.Message, e.Fix)
		}
		if !strings.Contains(e.Message+e.Fix, "cld notifications receive") {
			t.Errorf("%q does not name the manual route", id)
		}
	}
}
