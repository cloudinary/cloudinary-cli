package notifications_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/cli"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/notifications"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications/notifytest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// cld notifications receive.

// Exactly one of --batch-id and --channel, each within its limits: anything else is USAGE
// before any request, and before credentials are needed.
func TestReceiveAddressIsChecked(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{},
		{"--batch-id", "b1", "--channel", "c1"},
		{"--channel", ""},
		{"--channel", "  "},
		{"--batch-id", ""},
		{"--batch-id", "has space"},
		{"--batch-id", strings.Repeat("a", 129)},
	} {
		s := newSetup()
		s.env = map[string]string{} // no credentials: USAGE comes first
		got := s.run(t, append([]string{"notifications", "receive", "--json"}, args...)...)
		if got.code != 2 || got.errorCode(t) != "USAGE" || got.stdout != "" || len(s.f.Calls()) != 0 {
			t.Errorf("%q: exit %d, stdout %q, stderr %s, %d calls", args, got.code, got.stdout, got.stderr, len(s.f.Calls()))
		}
	}
}

// Every limit of the contract: the edges are sent as given, one past is USAGE with no request.
func TestReceiveLimits(t *testing.T) {
	t.Parallel()
	for _, bad := range [][]string{
		{"--wait-seconds", "-1"}, {"--wait-seconds", "61"},
		{"--max", "0"}, {"--max", "101"},
		{"--visibility", "0"}, {"--visibility", "601"},
	} {
		s := newSetup()
		got := s.run(t, append([]string{"notifications", "receive", "--batch-id", "b1", "--json"}, bad...)...)
		if got.code != 2 || got.errorCode(t) != "USAGE" || len(s.f.Calls()) != 0 {
			t.Errorf("%q: exit %d, stderr %s", bad, got.code, got.stderr)
		}
		if fix := got.summary(t)["error"].(map[string]any)["fix"].(string); !strings.Contains(fix, bad[0]) {
			t.Errorf("%q: fix %q does not name the flag", bad, fix)
		}
	}
	for _, c := range []struct {
		args               []string
		wait, max, visible string
	}{
		{nil, "20", "10", "30"},
		{[]string{"--wait-seconds", "0", "--max", "1", "--visibility", "1"}, "0", "1", "1"},
		{[]string{"--wait-seconds", "60", "--max", "100", "--visibility", "600"}, "60", "100", "600"},
	} {
		s := newSetup()
		got := s.run(t, append([]string{"notifications", "receive", "--batch-id", "b1", "--json"}, c.args...)...)
		calls := s.f.Calls()
		if got.code != 0 || len(calls) != 1 {
			t.Fatalf("%q: exit %d, %d calls, stderr %s", c.args, got.code, len(calls), got.stderr)
		}
		q := calls[0].Query
		if q.Get("batch_id") != "b1" || q.Get("wait_seconds") != c.wait || q.Get("max_messages") != c.max ||
			q.Get("visibility_timeout") != c.visible || q.Has("channel") {
			t.Errorf("%q: query %v", c.args, q)
		}
	}
}

// A read with no messages is a success with an empty list.
func TestReceiveEmptyIsSuccess(t *testing.T) {
	t.Parallel()
	s := newSetup()
	got := s.run(t, "notifications", "receive", "--batch-id", "b1", "--json")
	if got.code != 0 || got.stdout != "[]\n" || got.summary(t)["ok"] != true {
		t.Errorf("exit %d, stdout %q, stderr %s", got.code, got.stdout, got.stderr)
	}
	// The recorded empty answer, {} with no messages member, too.
	s = newSetup()
	body := recording(t, "read-empty.json")["body"]
	s.http = &fixed{body: body}
	got = s.run(t, "notifications", "receive", "--channel", "c1", "--json")
	if got.code != 0 || got.stdout != "[]\n" {
		t.Errorf("recorded {}: exit %d, stdout %q, stderr %s", got.code, got.stdout, got.stderr)
	}
}

// Each field of the contract, in order; the notification is the signed bytes as sent, with fields
// cld does not know left in place.
func TestReceiveFields(t *testing.T) {
	t.Parallel()
	s := newSetup()
	n := notifytest.Notification("eager", "", `"public_id":"cld-cli-test/a","unknown_field":{"kept":[1,"<b>"]},"eager":[{"transformation":"w_10"}]`)
	s.f.Publish("b1", n)
	got := s.run(t, "notifications", "receive", "--batch-id", "b1", "--json")
	if got.code != 0 {
		t.Fatalf("exit %d, stderr %s", got.code, got.stderr)
	}
	want := `[{"handle":"h-1","batch_id":"b1","channel":"","type":"eager","timestamp":"1796299000","verified":true,` +
		`"verification":"verified","ack":"","notification":` + string(n) + `}]` + "\n"
	if got.stdout != want {
		t.Errorf("stdout\n%s\nwant\n%s", got.stdout, want)
	}
	if acks(s.f) != 0 || s.f.Pending() != 1 {
		t.Errorf("without --ack nothing is acknowledged: %d acks, %d pending", acks(s.f), s.f.Pending())
	}
	// The default table: type, verification, ack and handle; the runner puts the ID first.
	s = newSetup()
	s.f.Publish("b1", n)
	got = s.run(t, "notifications", "receive", "--batch-id", "b1")
	if got.code != 0 || !strings.Contains(got.stdout, "eager") ||
		!strings.Contains(got.stdout, "h-1") || strings.Contains(got.stdout, "public_id") {
		t.Errorf("table: exit %d, stdout %q", got.code, got.stdout)
	}
	header := strings.Fields(strings.SplitN(got.stdout, "\n", 2)[0])
	if strings.Join(header, " ") != "HANDLE TYPE VERIFICATION ACK" {
		t.Errorf("table header %q", header)
	}
}

// A recorded read: the notification is the decoded signed_payload, byte for byte; the message
// names another signing key, so it is used unverified with one warning naming the key's last
// four digits only.
func TestReceiveRecordedMessage(t *testing.T) {
	t.Parallel()
	var reads []json.RawMessage
	if err := json.Unmarshal(recording(t, "row-d.json")["reads"], &reads); err != nil {
		t.Fatal(err)
	}
	var env struct {
		Messages []struct {
			Handle        string `json:"receipt_handle"`
			SignedPayload string `json:"signed_payload"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(reads[0], &env); err != nil || len(env.Messages) != 1 {
		t.Fatalf("recording: %v", err)
	}
	signed, err := base64.RawURLEncoding.DecodeString(env.Messages[0].SignedPayload)
	if err != nil {
		t.Fatal(err)
	}
	s := newSetup()
	s.http = &fixed{body: reads[0]}
	got := s.run(t, "notifications", "receive", "--batch-id", "cld-rec01-d_explicit", "--json")
	recs := got.records(t)
	if got.code != 0 || len(recs) != 1 {
		t.Fatalf("exit %d, stdout %s, stderr %s", got.code, got.stdout, got.stderr)
	}
	if string(recs[0]["notification"]) != string(signed) {
		t.Errorf("notification\n%s\nwant the signed bytes\n%s", recs[0]["notification"], signed)
	}
	if str(t, recs[0], "handle") != env.Messages[0].Handle || str(t, recs[0], "verification") != "signed with another key" ||
		string(recs[0]["verified"]) != "false" || str(t, recs[0], "type") != "eager" {
		t.Errorf("record %s", got.stdout)
	}
	if strings.Contains(got.stdout, `"signature"`) {
		t.Errorf("the message's own signature is printed: %s", got.stdout)
	}
	w := got.strs(t, "warnings")
	if len(w) != 1 || !strings.Contains(w[0], "ending 8765") || strings.Contains(w[0], notifytest.OtherKey) {
		t.Errorf("warnings %q", w)
	}
}

// --signed-payload adds the base64url text as sent.
func TestReceiveSignedPayload(t *testing.T) {
	t.Parallel()
	s := newSetup()
	n := notifytest.Notification("upload", "", `"public_id":"x"`)
	s.f.Publish("b1", n)
	got := s.run(t, "notifications", "receive", "--batch-id", "b1", "--signed-payload", "--json")
	recs := got.records(t)
	if got.code != 0 || len(recs) != 1 || str(t, recs[0], "signed_payload") != base64.RawURLEncoding.EncodeToString(n) {
		t.Errorf("exit %d, stdout %s", got.code, got.stdout)
	}
	s = newSetup()
	s.f.Publish("b1", n)
	if recs := s.run(t, "notifications", "receive", "--batch-id", "b1", "--json").records(t); len(recs) != 1 || recs[0]["signed_payload"] != nil {
		t.Errorf("without --signed-payload: %v", recs)
	}
}

// --ack acknowledges each message that passed its check, before printing, and the result has
// each acknowledgement state.
func TestReceiveAck(t *testing.T) {
	t.Parallel()
	s := newSetup()
	s.f.Publish("b1", notifytest.Notification("upload", "", `"public_id":"a"`))
	s.f.Publish("b1", notifytest.Notification("eager", "", `"public_id":"a"`))
	var stdout interface{ Len() int }
	s.before = func(rc *runctx.Context) { stdout = rc.Stdout.(interface{ Len() int }) }
	s.f.OnCall = func(_ int, c notifytest.Call) {
		if c.Method == "POST" && stdout.Len() != 0 {
			t.Errorf("acknowledged after printing")
		}
	}
	got := s.run(t, "notifications", "receive", "--batch-id", "b1", "--ack", "--json")
	recs := got.records(t)
	if got.code != 0 || len(recs) != 2 || s.f.Pending() != 0 || acks(s.f) != 1 {
		t.Fatalf("exit %d, %d pending, stdout %s, stderr %s", got.code, s.f.Pending(), got.stdout, got.stderr)
	}
	for _, r := range recs {
		if str(t, r, "ack") != "acked" {
			t.Errorf("record %v", r)
		}
	}
}

// --ack states other than acked: each is reported, the result is the batch shape with an item
// error per message, and the run is PARTIAL.
func TestReceiveAckStates(t *testing.T) {
	t.Parallel()
	for status, code := range map[string]string{
		"expired": "CONFLICT", "stale": "CONFLICT", "malformed": "USAGE", "forbidden": "FORBIDDEN",
	} {
		s := newSetup()
		s.f.Publish("b1", notifytest.Notification("upload", "", `"public_id":"a"`))
		s.f.Publish("b1", notifytest.Notification("upload", "", `"public_id":"b"`))
		s.http = &ackAnswer{f: s.f, answer: func(h string) (string, bool) { return status, h == "h-2" }}
		got := s.run(t, "notifications", "receive", "--batch-id", "b1", "--ack", "--json")
		recs := got.records(t)
		if got.code != 11 || got.errorCode(t) != "PARTIAL" || len(recs) != 2 {
			t.Fatalf("%s: exit %d, stdout %s, stderr %s", status, got.code, got.stdout, got.stderr)
		}
		if str(t, recs[0], "id") != "h-1" || string(recs[0]["ok"]) != "true" || str(t, recs[0], "ack") != "acked" ||
			str(t, recs[0], "handle") != "h-1" {
			t.Errorf("%s: first %v", status, recs[0])
		}
		var e struct{ Code string }
		_ = json.Unmarshal(recs[1]["error"], &e)
		if str(t, recs[1], "id") != "h-2" || string(recs[1]["ok"]) != "false" || e.Code != code || str(t, recs[1], "ack") != status {
			t.Errorf("%s: second %v", status, recs[1])
		}
	}
	// unavailable is sent again up to 3 times, then reported as API.
	s := newSetup()
	s.f.Publish("b1", notifytest.Notification("upload", "", `"public_id":"a"`))
	s.f.AckUnavailable(4)
	got := s.run(t, "notifications", "receive", "--batch-id", "b1", "--ack", "--json")
	recs := got.records(t)
	var e struct{ Code string }
	if len(recs) == 1 {
		_ = json.Unmarshal(recs[0]["error"], &e)
	}
	if got.code != 11 || len(recs) != 1 || str(t, recs[0], "ack") != "unavailable" || e.Code != "API" || acks(s.f) != 4 {
		t.Errorf("unavailable: exit %d, %d acks, stdout %s", got.code, acks(s.f), got.stdout)
	}
}

// A message that fails its signature check is never acknowledged; it is reported with API and
// the run is PARTIAL.
func TestReceiveBadSignature(t *testing.T) {
	t.Parallel()
	s := newSetup()
	s.f.Publish("b1", notifytest.Notification("upload", "", `"public_id":"a"`))
	s.f.Publish("b1", notifytest.Notification("upload", "", `"public_id":"b"`), notifytest.BadSignature())
	got := s.run(t, "notifications", "receive", "--batch-id", "b1", "--ack", "--json")
	recs := got.records(t)
	if got.code != 11 || got.errorCode(t) != "PARTIAL" || len(recs) != 2 || s.f.Pending() != 1 {
		t.Fatalf("exit %d, pending %d, stdout %s, stderr %s", got.code, s.f.Pending(), got.stdout, got.stderr)
	}
	var e struct{ Code, Message string }
	_ = json.Unmarshal(recs[1]["error"], &e)
	if str(t, recs[1], "verification") != "failed" || string(recs[1]["verified"]) != "false" ||
		str(t, recs[1], "ack") != "not sent" || e.Code != "API" {
		t.Errorf("failed message %v", recs[1])
	}
	if w := strings.Join(got.strs(t, "warnings"), "\n"); !strings.Contains(w, "--no-verify") {
		t.Errorf("warnings do not carry the fix: %q", w)
	}
	// Without --ack too: PARTIAL, ack empty.
	s = newSetup()
	s.f.Publish("b1", notifytest.Notification("upload", "", ""), notifytest.BadSignature())
	got = s.run(t, "notifications", "receive", "--batch-id", "b1", "--json")
	if recs := got.records(t); got.code != 11 || len(recs) != 1 || str(t, recs[0], "ack") != "" {
		t.Errorf("without --ack: exit %d, stdout %s", got.code, got.stdout)
	}
	// --no-verify: no check, "not checked", used.
	s = newSetup()
	s.f.Publish("b1", notifytest.Notification("upload", "", ""), notifytest.BadSignature())
	got = s.run(t, "notifications", "receive", "--batch-id", "b1", "--no-verify", "--ack", "--json")
	if recs := got.records(t); got.code != 0 || len(recs) != 1 || str(t, recs[0], "verification") != "not checked" ||
		str(t, recs[0], "ack") != "acked" {
		t.Errorf("--no-verify: exit %d, stdout %s", got.code, got.stdout)
	}
}

// noRequests fails the test on any request: a dry run of a read that hides what it reads must
// send nothing.
type noRequests struct {
	t     *testing.T
	calls int
}

func (n *noRequests) Do(r *http.Request) (*http.Response, error) {
	n.calls++
	n.t.Errorf("a dry run sent %s %s", r.Method, r.URL)
	return nil, errors.New("no request may be sent")
}

// --ack --dry-run sends nothing, not even the read (a read hides what it returns for the
// visibility time): it prints the read it would send, as other dry runs print the request, and
// says that what is read would be acknowledged. With --follow too.
func TestReceiveAckDryRun(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, where string
		args        []string
	}{
		{"batch", "under batch b1", []string{"--batch-id", "b1"}},
		{"channel", "in channel orders", []string{"--channel", "orders"}},
		{"follow", "under batch b1", []string{"--batch-id", "b1", "--follow"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newSetup()
			none := &noRequests{t: t}
			s.http = none
			rc, stdout, stderr := runctx.NewTest("", s.env)
			rc.HTTP = s.http
			rc.Now, rc.Sleep = s.f.Clock.Now, s.f.Clock.Sleep
			args := append([]string{"notifications", "receive"}, c.args...)
			code := cli.Execute(context.Background(), rc, append(args, "--ack", "--dry-run", "--json"))
			got := ran{code: code, stdout: stdout.String(), stderr: stderr.String()}
			if strings.Contains(got.stdout+got.stderr, notifytest.Secret) {
				t.Errorf("the API secret reached a stream:\nstdout %s\nstderr %s", got.stdout, got.stderr)
			}
			if got.code != 0 || none.calls != 0 {
				t.Fatalf("exit %d, %d requests, stdout %s, stderr %s", got.code, none.calls, got.stdout, got.stderr)
			}
			var plan struct {
				Method  string            `json:"method"`
				URL     string            `json:"url"`
				Headers map[string]string `json:"headers"`
			}
			if err := json.Unmarshal([]byte(got.stdout), &plan); err != nil {
				t.Fatalf("stdout is not the planned request: %v\n%s", err, got.stdout)
			}
			q := strings.Join(c.args[:2], "=")
			q = strings.ReplaceAll(strings.TrimPrefix(q, "--"), "-", "_")
			if plan.Method != http.MethodGet || !strings.Contains(plan.URL, "/messages?") || !strings.Contains(plan.URL, q) ||
				plan.Headers["Authorization"] != "Basic ****" {
				t.Errorf("plan %+v, want the read with %s, its key pair masked", plan, q)
			}
			sum, warned := got.summary(t), got.strs(t, "warnings")
			if sum["dry_run"] != true || len(warned) != 1 || warned[0] != notifications.AckDryRunWarning {
				t.Errorf("summary %v, want dry_run and the warning %q", sum, notifications.AckDryRunWarning)
			}
			// For people, the outcome says the plan in one sentence.
			rc, _, stderr = runctx.NewTest("", s.env)
			rc.HTTP = s.http
			rc.Now, rc.Sleep = s.f.Clock.Now, s.f.Clock.Sleep
			if code := cli.Execute(context.Background(), rc, append(args, "--ack", "--dry-run")); code != 0 || none.calls != 0 {
				t.Fatalf("text run: exit %d, %d requests, stderr %s", code, none.calls, stderr)
			}
			want := "Nothing sent; would read the notifications " + c.where + " and acknowledge each one that passes its check."
			if !strings.Contains(stderr.String(), want) {
				t.Errorf("stderr %q, want the outcome %q", stderr, want)
			}
		})
	}
}

// A channel: the query names it, the record carries it, and the tip says readers compete.
func TestReceiveChannelTip(t *testing.T) {
	t.Parallel()
	s := newSetup()
	s.f.PublishChannel("orders", notifytest.Notification("upload", "", ""))
	got := s.run(t, "notifications", "receive", "--channel", "orders", "--json")
	recs := got.records(t)
	if got.code != 0 || len(recs) != 1 || str(t, recs[0], "channel") != "orders" || str(t, recs[0], "batch_id") != "" {
		t.Fatalf("exit %d, stdout %s, stderr %s", got.code, got.stdout, got.stderr)
	}
	if q := s.f.Calls()[0].Query; q.Get("channel") != "orders" || q.Has("batch_id") {
		t.Errorf("query %v", q)
	}
	tips := got.strs(t, "tips")
	if len(tips) == 0 || tips[0] != "Readers of one channel compete: each message goes to one of them." {
		t.Errorf("tips %q", tips)
	}
	// No tip for a batch ID.
	s = newSetup()
	if tips := s.run(t, "notifications", "receive", "--batch-id", "b1", "--json").strs(t, "tips"); len(tips) != 0 {
		t.Errorf("batch tips %q", tips)
	}
}

// The service's refusals map to their codes (the core maps them; the command passes them on),
// and stdout stays empty.
func TestReceiveRefused(t *testing.T) {
	t.Parallel()
	for fault, code := range map[string]struct {
		f    notifytest.Fault
		code string
		exit int
	}{
		"401": {notifytest.Unauthorized("Invalid api_key"), "AUTH_INVALID", 3},
		"403": {notifytest.Forbidden("no access"), "FORBIDDEN", 3},
	} {
		s := newSetup()
		s.f.Fail(code.f)
		got := s.run(t, "notifications", "receive", "--batch-id", "b1", "--json")
		if got.code != code.exit || got.errorCode(t) != code.code || got.stdout != "" {
			t.Errorf("%s: exit %d, stdout %q, stderr %s", fault, got.code, got.stdout, got.stderr)
		}
	}
}

// A run that is not interactive never prompts: there is nothing to confirm, with stdin a
// terminal or not.
func TestReceiveNonInteractive(t *testing.T) {
	t.Parallel()
	s := newSetup()
	s.f.Publish("b1", notifytest.Notification("upload", "", ""))
	s.before = func(rc *runctx.Context) { rc.StdinIsTerminal = false }
	got := s.run(t, "notifications", "receive", "--batch-id", "b1", "--ack", "--no-input", "--json")
	if got.code != 0 || s.f.Pending() != 0 {
		t.Errorf("exit %d, stderr %s", got.code, got.stderr)
	}
}
