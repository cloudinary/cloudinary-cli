package apicmd

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/cloudinary/cloudinary-cli/v2/internal/api/ops"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications"
	nt "github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications/notifytest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications/wait"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// The tests of `cld api <operation> --wait`: the operation's
// request goes to a stand-in of the API, the reads and acknowledgements to the notifications
// stand-in (notifytest), both on one injected clock, so no test sleeps.

var waitRecordings = filepath.Join("..", "..", "..", "testdata", "recordings", "notifications")

// waitRow is one recording: the request's parameters, the service's response
// (its bytes as recorded) and the reads that returned the notifications.
type waitRow struct {
	Response json.RawMessage `json:"response"`
	Reads    []struct {
		Messages []struct {
			SignedPayload string `json:"signed_payload"`
		} `json:"messages"`
	} `json:"reads"`
	Request struct {
		Params map[string]any `json:"params"`
	} `json:"request"`
}

func loadWaitRow(t *testing.T, name string) waitRow {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(waitRecordings, "row-"+name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var r waitRow
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

// notifications returns the row's notifications: the decoded signed bytes, as recorded.
func (r waitRow) notifications(t *testing.T) [][]byte {
	t.Helper()
	var out [][]byte
	for _, read := range r.Reads {
		for _, m := range read.Messages {
			b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(m.SignedPayload, "="))
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, b)
		}
	}
	return out
}

// apiCall is one request the API stand-in received, with its parameters.
type apiCall struct {
	Method, Path string
	Params       url.Values
}

// waitRig is the two stand-ins behind one transport, a run context that sends to them, and the
// operation's command.
type waitRig struct {
	t       *testing.T
	clock   *nt.Clock
	fake    *nt.Fake
	rc      *runctx.Context
	stderr  *bytes.Buffer
	o       *opCmd
	unknown []Unknown

	mu    sync.Mutex
	calls []apiCall
	// respond answers the operation's request; publish, when set, files notifications under
	// the batch ID the request carried, as the service would.
	respond func(c apiCall) (int, []byte)
	publish func(batchID string)
	// readStderr is stderr as it was when the first read was sent.
	readStderr string
	reads      int
	// hang holds the operation's request until its context ends; left records the real time
	// left on that context when it was sent.
	hang bool
	left []time.Duration
}

func newWaitRig(t *testing.T, group, name string) *waitRig {
	t.Helper()
	clock := nt.NewClock(nt.Start)
	r := &waitRig{t: t, clock: clock, fake: nt.New(clock)}
	r.fake.OnCall = func(_ int, c nt.Call) {
		if c.Method == http.MethodGet {
			r.mu.Lock()
			if r.reads == 0 {
				r.readStderr = r.stderr.String()
			}
			r.reads++
			r.mu.Unlock()
		}
	}
	rc, _, stderr := runctx.NewTest("", map[string]string{
		"CLOUDINARY_URL": "cloudinary://" + nt.HeldKey + ":" + nt.Secret + "@" + nt.Cloud + "?upload_prefix=" + url.QueryEscape(nt.Host),
	})
	rc.HTTP = r
	rc.Now = clock.Now
	rc.Sleep = clock.Sleep
	r.rc, r.stderr = rc, stderr
	op, ok := ops.Find(group, name)
	if !ok {
		t.Fatalf("no operation %s %s", group, name)
	}
	b := testBinder()
	b.Unknown = func(*cobra.Command) []Unknown { return r.unknown }
	r.o = newOpCmd(b, op)
	return r
}

// Do sends a notifications request to the notifications stand-in and any other to the API
// stand-in.
func (r *waitRig) Do(req *http.Request) (*http.Response, error) {
	if strings.HasPrefix(req.URL.Path, "/v2/notifications/") {
		return r.fake.Do(req)
	}
	if dl, ok := req.Context().Deadline(); ok {
		r.mu.Lock()
		r.left = append(r.left, time.Until(dl))
		r.mu.Unlock()
	}
	if r.hang {
		<-req.Context().Done()
		return nil, req.Context().Err()
	}
	params := url.Values{}
	ct, _, _ := mime.ParseMediaType(req.Header.Get("Content-Type"))
	switch ct {
	case "multipart/form-data":
		if err := req.ParseMultipartForm(1 << 20); err != nil {
			r.t.Fatal(err)
		}
		params = req.MultipartForm.Value
	case "application/json":
		var m map[string]any
		_ = json.NewDecoder(req.Body).Decode(&m)
		for k, v := range m {
			params.Set(k, fmt.Sprint(v))
		}
	default:
		b, _ := io.ReadAll(req.Body)
		params, _ = url.ParseQuery(string(b))
	}
	c := apiCall{Method: req.Method, Path: req.URL.Path, Params: params}
	r.mu.Lock()
	r.calls = append(r.calls, c)
	r.mu.Unlock()
	status, body := 200, []byte(`{}`)
	if r.respond != nil {
		status, body = r.respond(c)
	}
	if r.publish != nil {
		r.publish(params.Get("batch_id"))
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(body))}, nil
}

// set sets the command's flags, failing the test when one does not exist.
func (r *waitRig) set(kv ...string) {
	r.t.Helper()
	for i := 0; i+1 < len(kv); i += 2 {
		if err := r.o.cmd.Flags().Set(kv[i], kv[i+1]); err != nil {
			r.t.Fatalf("--%s %s: %v", kv[i], kv[i+1], err)
		}
	}
}

func (r *waitRig) run() (output.Result, error) {
	return r.o.run(r.rc, nil)
}

func (r *waitRig) apiCalls() []apiCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

// noRequest fails the test when either stand-in received anything.
func (r *waitRig) noRequest() {
	r.t.Helper()
	if n := len(r.apiCalls()) + len(r.fake.Calls()); n != 0 {
		r.t.Errorf("%d requests were sent, want none", n)
	}
}

// waitEnvelope is stdout of a finished --wait.
type waitEnvelope struct {
	Response      json.RawMessage `json:"response"`
	Notifications []struct {
		Handle       string          `json:"handle"`
		BatchID      string          `json:"batch_id"`
		Type         string          `json:"type"`
		Verified     bool            `json:"verified"`
		Verification string          `json:"verification"`
		Notification json.RawMessage `json:"notification"`
	} `json:"notifications"`
	Wait struct {
		State        string            `json:"state"`
		Kind         string            `json:"kind"`
		BatchID      string            `json:"batch_id"`
		Unrecognised []json.RawMessage `json:"unrecognised"`
	} `json:"wait"`
}

func envelopeOf(t *testing.T, res output.Result) waitEnvelope {
	t.Helper()
	if res.Kind != output.KindRaw {
		t.Fatalf("result kind %v, want raw", res.Kind)
	}
	var env waitEnvelope
	dec := json.NewDecoder(bytes.NewReader(res.Raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&env); err != nil {
		t.Fatalf("stdout is not {response, notifications, wait}: %v\n%s", err, res.Raw)
	}
	return env
}

// TestWaitTable: every operation the rules table offers --wait on is an operation of the
// bundled API description, with batch_id and notification_url parameters.
func TestWaitTable(t *testing.T) {
	t.Parallel()
	if len(wait.Operations) != 5 {
		t.Errorf("the rules table has %d operations, the contract lists 5", len(wait.Operations))
	}
	for _, w := range wait.Operations {
		var found *ops.Operation
		for i := range ops.Operations {
			if ops.Operations[i].ID == w.ID {
				found = &ops.Operations[i]
			}
		}
		if found == nil {
			t.Errorf("%s is in the rules table but not in ops.Operations", w.ID)
			continue
		}
		names := map[string]bool{}
		for _, p := range found.Params {
			names[p.Name] = true
		}
		if !names["batch_id"] || !names["notification_url"] {
			t.Errorf("%s has no batch_id or notification_url parameter", w.ID)
		}
	}
}

// TestWaitBoundExactly: --wait and --no-verify are flags of exactly the operations in the
// rules table, on the built command and in OperationFlags (which the argument pre-pass reads).
func TestWaitBoundExactly(t *testing.T) {
	t.Parallel()
	offered := 0
	for i := range ops.Operations {
		op := &ops.Operations[i]
		_, want := wait.Supported(op.ID)
		cmd := newOperation(testBinder(), op)
		flags, _ := OperationFlags(op.Group, op.Name)
		for _, f := range []string{"wait", "no-verify"} {
			got := cmd.Flags().Lookup(f) != nil
			_, inPrepass := flags[f]
			if got != want || inPrepass != want {
				t.Errorf("%s: --%s bound %v, in the pre-pass %v, want %v", op.ID, f, got, inPrepass, want)
			}
			if takes := flags[f]; takes {
				t.Errorf("%s: --%s takes a value; it is a switch", op.ID, f)
			}
		}
		if want {
			offered++
		}
	}
	if offered != len(wait.Operations) {
		t.Errorf("--wait is bound on %d operations, want %d", offered, len(wait.Operations))
	}
}

// TestWaitNotOffered: --wait on any other operation is USAGE before any request, naming the
// manual route; so is --no-verify there, and --no-verify without --wait.
func TestWaitNotOffered(t *testing.T) {
	t.Parallel()
	t.Run("wait", func(t *testing.T) {
		t.Parallel()
		r := newWaitRig(t, "assets", "rename-asset")
		r.set("resource-type", "image", "from-public-id", "a", "to-public-id", "b")
		r.unknown = []Unknown{{Name: "wait", Value: "true"}}
		_, err := r.run()
		e := usageCode(t, "--wait on rename-asset", err)
		if !strings.Contains(e.Message, "--wait is not offered for") || !strings.Contains(e.Fix, "cld notifications receive") {
			t.Errorf("error %q, fix %q", e.Message, e.Fix)
		}
		r.noRequest()
	})
	t.Run("no-verify", func(t *testing.T) {
		t.Parallel()
		r := newWaitRig(t, "assets", "rename-asset")
		r.set("resource-type", "image", "from-public-id", "a", "to-public-id", "b")
		r.unknown = []Unknown{{Name: "no_verify", Value: "true"}}
		_, err := r.run()
		e := usageCode(t, "--no-verify on rename-asset", err)
		if !strings.Contains(e.Fix, "cld notifications receive") {
			t.Errorf("fix %q", e.Fix)
		}
		r.noRequest()
	})
	t.Run("no-verify without wait", func(t *testing.T) {
		t.Parallel()
		r := newWaitRig(t, "explode", "explode-resource")
		r.set("resource-type", "image", "public-id", "a", "transformation", "pg_all", "no-verify", "true")
		_, err := r.run()
		e := usageCode(t, "--no-verify without --wait", err)
		if !strings.Contains(e.Message, "--wait") {
			t.Errorf("error %q does not name --wait", e.Message)
		}
		r.noRequest()
	})
}

// TestWaitArchive: rule archive with the user's batch ID, used as given. Stdout is one
// envelope whose response is the recorded bytes unchanged; the notification is the signed
// bytes; nothing is acknowledged until the result is written (AfterData).
func TestWaitArchive(t *testing.T) {
	t.Parallel()
	row := loadWaitRow(t, "e")
	batchID := row.Request.Params["batch_id"].(string)
	r := newWaitRig(t, "assets", "generate-archive")
	r.respond = func(apiCall) (int, []byte) { return 200, row.Response }
	notes := row.notifications(t)
	r.publish = func(id string) {
		for _, n := range notes {
			r.fake.PublishAt(nt.Start.Add(5*time.Second), id, n)
		}
	}
	r.set("resource-type", "image", "public-ids", "cld-cli-test/rec01-a", "async", "true",
		"mode", "create", "batch-id", batchID, "wait", "true")
	res, err := r.run()
	if err != nil {
		t.Fatal(err)
	}
	calls := r.apiCalls()
	if len(calls) != 1 || calls[0].Params.Get("batch_id") != batchID || calls[0].Params.Get("notification_url") != notifications.PollTarget {
		t.Fatalf("requests %+v, want one carrying batch_id %s and notification_url poll://*", calls, batchID)
	}
	env := envelopeOf(t, res)
	if !bytes.Equal(env.Response, bytes.TrimSpace(row.Response)) {
		t.Errorf("response changed:\n got %s\nwant %s", env.Response, row.Response)
	}
	if len(env.Notifications) != 1 || env.Notifications[0].Type != "generate_archive" ||
		!bytes.Equal(env.Notifications[0].Notification, notes[0]) || env.Notifications[0].BatchID != batchID ||
		env.Notifications[0].Handle == "" || env.Notifications[0].Verification != string(notifications.OtherKey) {
		t.Errorf("notifications %+v", env.Notifications)
	}
	if env.Wait.State != "complete" || env.Wait.Kind != "archive" || env.Wait.BatchID != batchID || env.Wait.Unrecognised == nil {
		t.Errorf("wait %+v", env.Wait)
	}
	if !strings.Contains(r.readStderr, batchID) {
		t.Errorf("stderr before the first read does not show the batch ID: %q", r.readStderr)
	}
	if len(r.fake.Acked()) != 0 {
		t.Fatal("acknowledged before the result was written")
	}
	if res.AfterData == nil {
		t.Fatal("no AfterData: nothing would be acknowledged")
	}
	if w := res.AfterData(); len(w) != 0 {
		t.Errorf("acknowledgement warnings %q", w)
	}
	if acked := r.fake.Acked(); len(acked) != 1 || !bytes.Equal(acked[0], notes[0]) {
		t.Errorf("acknowledged %q", acked)
	}
	if !slices.ContainsFunc(res.Warnings, func(w string) bool { return strings.Contains(w, "another API key") }) {
		t.Errorf("no warning for the message signed with another key: %q", res.Warnings)
	}
}

// TestWaitExplode: rule explode with a batch ID made by cld: the request carries it and the
// polling target, and the envelope names it.
func TestWaitExplode(t *testing.T) {
	t.Parallel()
	row := loadWaitRow(t, "f")
	r := newWaitRig(t, "explode", "explode-resource")
	r.respond = func(c apiCall) (int, []byte) {
		return 200, []byte(`{"status":"processing","batch_id":"` + c.Params.Get("batch_id") + `"}`)
	}
	notes := row.notifications(t)
	r.publish = func(id string) { r.fake.PublishAt(nt.Start.Add(4*time.Second), id, notes[0]) }
	r.set("resource-type", "image", "public-id", "cld-cli-test/rec01-f", "transformation", "pg_all", "wait", "true")
	res, err := r.run()
	if err != nil {
		t.Fatal(err)
	}
	calls := r.apiCalls()
	if len(calls) != 1 {
		t.Fatalf("%d requests", len(calls))
	}
	id := calls[0].Params.Get("batch_id")
	if !regexp.MustCompile(`^cld-[A-Za-z0-9_-]{22}$`).MatchString(id) || calls[0].Params.Get("notification_url") != notifications.PollTarget {
		t.Errorf("batch_id %q, notification_url %q", id, calls[0].Params.Get("notification_url"))
	}
	env := envelopeOf(t, res)
	if env.Wait.State != "complete" || env.Wait.Kind != "explode" || env.Wait.BatchID != id ||
		len(env.Notifications) != 1 || env.Notifications[0].Type != "explode" {
		t.Errorf("envelope %+v", env)
	}
}

// TestWaitExplicitEager: rule eager for explicit: the eager notification address is the
// polling target too, and one eager notification covering the transformation finishes it.
func TestWaitExplicitEager(t *testing.T) {
	t.Parallel()
	row := loadWaitRow(t, "d")
	r := newWaitRig(t, "assets", "explicit-asset")
	r.respond = func(apiCall) (int, []byte) { return 200, row.Response }
	notes := row.notifications(t)
	r.publish = func(id string) { r.fake.PublishAt(nt.Start.Add(6*time.Second), id, notes[0]) }
	r.set("resource-type", "image", "public-id", "cld-cli-test/rec01-a", "type", "upload",
		"eager", "w_30", "eager-async", "true", "wait", "true")
	res, err := r.run()
	if err != nil {
		t.Fatal(err)
	}
	c := r.apiCalls()[0]
	if c.Params.Get("eager_notification_url") != notifications.PollTarget || c.Params.Get("notification_url") != notifications.PollTarget {
		t.Errorf("request %v", c.Params)
	}
	env := envelopeOf(t, res)
	if env.Wait.State != "complete" || env.Wait.Kind != "eager" || len(env.Notifications) != 1 || env.Notifications[0].Type != "eager" {
		t.Errorf("envelope %+v", env)
	}
	if !bytes.Equal(env.Response, bytes.TrimSpace(row.Response)) {
		t.Error("response changed")
	}
}

// TestWaitNotNeeded: a response with nothing in the background finishes at once, reads
// nothing and says so.
func TestWaitNotNeeded(t *testing.T) {
	t.Parallel()
	r := newWaitRig(t, "assets", "generate-archive")
	r.respond = func(apiCall) (int, []byte) { return 200, []byte(`{"url":"https://example.test/a.zip"}`) }
	r.set("resource-type", "image", "public-ids", "a", "wait", "true")
	res, err := r.run()
	if err != nil {
		t.Fatal(err)
	}
	env := envelopeOf(t, res)
	if env.Wait.State != "not needed" || env.Wait.Kind != "none" || len(env.Notifications) != 0 {
		t.Errorf("envelope %+v", env)
	}
	if n := len(r.fake.Calls()); n != 0 {
		t.Errorf("%d reads, want none", n)
	}
}

// TestWaitTimeout: the wait runs out within --timeout, counted for the whole command. Stdout
// is empty (cld api's result is one document): the run fails with TIMEOUT, whose message names
// the batch ID; nothing is acknowledged. A message was read, so it stays hidden for 60 seconds:
// the fix leads with the follow form of the resume command, which returns it when run at once.
func TestWaitTimeout(t *testing.T) {
	t.Parallel()
	r := newWaitRig(t, "explode", "explode-resource")
	r.respond = func(c apiCall) (int, []byte) {
		return 200, []byte(`{"status":"processing","batch_id":"` + c.Params.Get("batch_id") + `"}`)
	}
	// Something unexpected arrives; the explode notification never does.
	r.publish = func(id string) {
		r.fake.PublishAt(nt.Start.Add(time.Second), id, nt.Notification("upload", nt.HeldKey, `"public_id":"x"`))
	}
	r.rc.Options.Timeout, r.rc.Options.TimeoutSet = 3*time.Second, true
	r.set("resource-type", "image", "public-id", "a", "transformation", "pg_all", "wait", "true")
	_, err := r.run()
	id := r.apiCalls()[0].Params.Get("batch_id")
	resume := "cld notifications receive --batch-id " + id + " --ack --follow --count 2 --timeout 70"
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.Timeout || e.Fix != resume || !strings.Contains(e.Message, id) ||
		!strings.Contains(e.Message, "can be read again within 60 seconds") {
		t.Fatalf("err %+v, want TIMEOUT naming the batch with the resume command as fix", err)
	}
	if len(r.fake.Acked()) != 0 || r.fake.Pending() != 1 {
		t.Error("something was acknowledged")
	}
	if a := r.rc.FailActions(); len(a) != 1 || a[0].Command != resume {
		t.Errorf("next actions %+v", a)
	}
	if took := r.clock.Now().Sub(nt.Start); took > 3*time.Second {
		t.Errorf("the run took %v on the clock, more than --timeout 3s", took)
	}
}

// TestWaitFailed: an error notification fails the run with the service's message and the code
// of its status; stdout is empty and nothing is acknowledged. The fix says one thing: correct
// what the message names and run the command again (not also the resume command).
func TestWaitFailed(t *testing.T) {
	t.Parallel()
	r := newWaitRig(t, "assets", "generate-archive")
	r.respond = func(c apiCall) (int, []byte) {
		return 200, []byte(`{"status":"processing","batch_id":"` + c.Params.Get("batch_id") + `"}`)
	}
	r.publish = func(id string) {
		r.fake.PublishAt(nt.Start.Add(time.Second), id, nt.Notification("", nt.HeldKey, `"error":{"message":"Resource not found","status":404}`))
	}
	r.set("resource-type", "image", "public-ids", "a", "async", "true", "wait", "true")
	_, err := r.run()
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.NotFound || !strings.Contains(e.Message, "Resource not found") ||
		e.Fix != "The service reported that the background work failed; correct what its message names, then run the same command again." {
		t.Fatalf("err %+v", err)
	}
	if len(r.fake.Acked()) != 0 {
		t.Error("acknowledged")
	}
}

// TestWaitDryRun: --wait --dry-run sends nothing and the described request shows the batch ID
// and the polling target.
func TestWaitDryRun(t *testing.T) {
	t.Parallel()
	r := newWaitRig(t, "assets", "generate-archive")
	r.rc.Options.DryRun = true
	r.set("resource-type", "image", "public-ids", "a", "async", "true", "wait", "true")
	res, err := r.run()
	if err != nil {
		t.Fatal(err)
	}
	r.noRequest()
	m := regexp.MustCompile(`"batch_id":"(cld-[A-Za-z0-9_-]{22})"`).FindSubmatch(res.Raw)
	if !res.DryRun || m == nil || !bytes.Contains(res.Raw, []byte(`"notification_url":"poll://*"`)) {
		t.Fatalf("dry run %s", res.Raw)
	}
	if !strings.Contains(res.Outcome, string(m[1])) {
		t.Errorf("outcome %q does not name the batch ID", res.Outcome)
	}
}

// TestWaitUserAddresses: a notification address that is not the polling target, a batch ID the
// service would refuse, and --body (which would carry the addresses unchecked) are USAGE
// before any request.
func TestWaitUserAddresses(t *testing.T) {
	t.Parallel()
	for name, kv := range map[string][]string{
		"webhook":       {"notification-url", "https://example.test/hook"},
		"channel":       {"notification-url", "poll://mine"},
		"eager webhook": {"eager", "w_30", "eager-notification-url", "https://example.test/hook"},
		"bad batch":     {"batch-id", "has space!"},
		"body":          {"body", `{"public_id":"a"}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newWaitRig(t, "assets", "explicit-asset")
			r.set("resource-type", "image", "public-id", "a", "wait", "true")
			r.set(kv...)
			_, err := r.run()
			_ = usageCode(t, name, err)
			r.noRequest()
		})
	}
	t.Run("poll target given", func(t *testing.T) {
		t.Parallel()
		r := newWaitRig(t, "explode", "explode-resource")
		r.rc.Options.DryRun = true
		r.set("resource-type", "image", "public-id", "a", "transformation", "pg_all", "wait", "true", "notification-url", "poll://*")
		if _, err := r.run(); err != nil {
			t.Fatal(err)
		}
	})
}

// TestWaitFirstRequestFails: a failed first request fails as without --wait and nothing is read.
func TestWaitFirstRequestFails(t *testing.T) {
	t.Parallel()
	r := newWaitRig(t, "explode", "explode-resource")
	r.respond = func(apiCall) (int, []byte) {
		return 404, []byte(`{"error":{"message":"Resource not found - a"}}`)
	}
	r.set("resource-type", "image", "public-id", "a", "transformation", "pg_all", "wait", "true")
	_, err := r.run()
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.NotFound {
		t.Fatalf("err %v, want NOT_FOUND", err)
	}
	if n := len(r.fake.Calls()); n != 0 {
		t.Errorf("%d reads after a failed request", n)
	}
}

// TestWaitCancelled: an interrupt during the wait stops it with CANCELLED, whose fix is the
// resume command; nothing is acknowledged, and stdout stays empty.
func TestWaitCancelled(t *testing.T) {
	t.Parallel()
	r := newWaitRig(t, "explode", "explode-resource")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.rc.Ctx = ctx
	r.respond = func(c apiCall) (int, []byte) {
		return 200, []byte(`{"status":"processing","batch_id":"` + c.Params.Get("batch_id") + `"}`)
	}
	r.publish = func(string) { cancel() }
	r.set("resource-type", "image", "public-id", "a", "transformation", "pg_all", "wait", "true")
	_, err := r.run()
	id := r.apiCalls()[0].Params.Get("batch_id")
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.Cancelled || e.Fix != "cld notifications receive --batch-id "+id+" --ack" {
		t.Fatalf("err %+v, want CANCELLED with the resume command", err)
	}
	if len(r.fake.Acked()) != 0 {
		t.Error("acknowledged")
	}
}
