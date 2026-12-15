package upload

import (
	"bytes"
	"crypto/sha1" //nolint:gosec // the Upload API's default signature algorithm
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications"
	nt "github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications/notifytest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	engine "github.com/cloudinary/cloudinary-cli/v2/internal/core/upload"
)

// The stand-in's key pair as a configuration: messages it signs verify with it. Made up.
var waitURL = "cloudinary://" + nt.HeldKey + ":" + nt.Secret + "@" + nt.Cloud

var madeBatchID = regexp.MustCompile(`^cld-[A-Za-z0-9_-]{22}$`)

// router sends the notification service's paths to the stand-in and everything else to the
// upload fake, and records the order of every request (u: upload, r: read, a: acknowledgement).
type router struct {
	api   *fakeAPI
	fake  *nt.Fake
	mu    sync.Mutex
	order []string
	// onRead, when set, runs before each read is answered.
	onRead func()
}

func (r *router) Do(req *http.Request) (*http.Response, error) {
	if strings.HasPrefix(req.URL.Path, "/v2/notifications/") {
		kind := "r"
		if req.Method == http.MethodPost {
			kind = "a"
		}
		r.mu.Lock()
		r.order = append(r.order, kind)
		hook := r.onRead
		r.mu.Unlock()
		if kind == "r" && hook != nil {
			hook()
		}
		return r.fake.Do(req)
	}
	r.mu.Lock()
	r.order = append(r.order, "u")
	r.mu.Unlock()
	return r.api.Do(req)
}

func (r *router) sequence() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.order, "")
}

// waitRig is an upload fake and a notification stand-in on one clock.
type waitRig struct {
	t              *testing.T
	clock          *nt.Clock
	fake           *nt.Fake
	api            *fakeAPI
	route          *router
	rc             *runctx.Context
	stdout, stderr *bytes.Buffer
	// resultWritten is set by after(), standing for the runner writing stdout.
	mu            sync.Mutex
	resultWritten bool
}

func newWaitRig(t *testing.T, reply func(r *waitRig, n int, s sent) (int, string)) *waitRig {
	t.Helper()
	clock := nt.NewClock(nt.Start)
	r := &waitRig{t: t, clock: clock, fake: nt.New(clock)}
	r.api = &fakeAPI{reply: func(n int, s sent) (int, string) { return reply(r, n, s) }}
	r.route = &router{api: r.api, fake: r.fake}
	r.rc, r.stdout, r.stderr = runctx.NewTest("", map[string]string{"CLOUDINARY_URL": waitURL})
	r.rc.HTTP = r.route
	r.rc.Now, r.rc.Sleep = clock.Now, clock.Sleep
	// As the runner sets it for --json: stdout carries every field. The output modes that do
	// not are run through the runner (internal/cli, TestUploadWaitAckByOutputMode).
	r.rc.OutputWhole = true
	r.fake.OnCall = func(_ int, call nt.Call) {
		r.mu.Lock()
		written := r.resultWritten
		r.mu.Unlock()
		if call.Method == http.MethodPost && !written {
			t.Errorf("acknowledged before the result was written: %s", call.Body)
		}
	}
	return r
}

// after stands for the runner: the result is written, then AfterData runs.
func (r *waitRig) after(res output.Result) []string {
	r.mu.Lock()
	r.resultWritten = true
	r.mu.Unlock()
	if res.AfterData == nil {
		return nil
	}
	return res.AfterData()
}

// asset is an upload answer for public ID id with eager entries (JSON text, may be empty).
func asset(id, eager string) string {
	s := fmt.Sprintf(`{"public_id":%q,"resource_type":"image","type":"upload","format":"png","bytes":7,"width":64,"height":64,`+
		`"secure_url":"https://res.cloudinary.com/demo/image/upload/v1/%s.png","existing":false`, id, id)
	if eager != "" {
		s += `,"eager":` + eager
	}
	return s + "}"
}

func processing(ts ...string) string {
	parts := make([]string, len(ts))
	for i, tr := range ts {
		parts[i] = fmt.Sprintf(`{"status":"processing","batch_id":"service-token-%d","transformation":%q}`, i, tr)
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func finished(id string, ts ...string) string {
	parts := make([]string, len(ts))
	for i, tr := range ts {
		parts[i] = fmt.Sprintf(`{"transformation":%q,"secure_url":"https://res.cloudinary.com/demo/image/upload/%s/v1/%s.png","bytes":9,"format":"png","width":10,"height":10}`, tr, tr, id)
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func uploadNote(id, eager string) []byte {
	extra := strings.TrimSuffix(strings.TrimPrefix(asset(id, eager), "{"), "}")
	return nt.Notification("upload", nt.HeldKey, extra)
}

func eagerNote(id, eager string) []byte {
	return nt.Notification("eager", nt.HeldKey, fmt.Sprintf(`"public_id":%q,"batch_id":"service-token","eager":%s`, id, eager))
}

// eagerReply answers each upload with two eager transformations processing and files the
// upload notification 3 seconds later and the eager one 6 seconds later.
func eagerReply(r *waitRig, _ int, s sent) (int, string) {
	id := strings.TrimSuffix(s.fileName, ".png")
	b := s.fields["batch_id"]
	r.fake.PublishAt(r.clock.Now().Add(3*time.Second), b, uploadNote(id, processing("w_10", "w_20")))
	r.fake.PublishAt(r.clock.Now().Add(6*time.Second), b, eagerNote(id, finished(id, "w_10", "w_20")))
	return 200, asset(id, processing("w_10", "w_20"))
}

func fieldOf(t *testing.T, rec output.Record, name string) any {
	t.Helper()
	v, ok := rec.Get(name)
	if !ok {
		t.Fatalf("record has no %s: %v", name, rec.Names())
	}
	return v
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Scenarios 1 and 2: the request carries a batch ID made by cld and the polling target for both
// addresses; the result is the usual record with the finished eager results; both
// notifications are acknowledged, only after the result is written.
func TestWaitEagerComplete(t *testing.T) {
	r := newWaitRig(t, eagerReply)
	f := write(t, t.TempDir(), "shoe.png", "PNG")
	res, err := parsed(t, "--wait", "--param", "eager=w_10|w_20", "--param", "eager_async=true").Run(r.rc, []string{f})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.api.reqs) != 1 {
		t.Fatalf("%d uploads", len(r.api.reqs))
	}
	sentFields := r.api.reqs[0].fields
	id := sentFields["batch_id"]
	if !madeBatchID.MatchString(id) || sentFields["notification_url"] != notifications.PollTarget ||
		sentFields["eager_notification_url"] != notifications.PollTarget {
		t.Errorf("sent batch_id %q notification_url %q eager_notification_url %q", id, sentFields["notification_url"], sentFields["eager_notification_url"])
	}
	if !signedWith(r.api.reqs[0], nt.Secret) {
		// The signature covers the added parameters, as every other.
		var keys []string
		for k := range sentFields {
			keys = append(keys, k)
		}
		t.Errorf("signature does not cover %v", keys)
	}
	if res.Kind != output.KindList || len(res.Records) != 1 {
		t.Fatalf("result %+v", res)
	}
	rec := res.Records[0]
	if rec.ID() != "shoe" || fieldOf(t, rec, FieldWait) != "complete" || fieldOf(t, rec, FieldBatchID) != id {
		t.Errorf("record %s", asJSON(t, rec))
	}
	if got := asJSON(t, fieldOf(t, rec, FieldEager)); !strings.Contains(got, `"secure_url":"https://res.cloudinary.com/demo/image/upload/w_20/v1/shoe.png"`) || strings.Contains(got, "processing") {
		t.Errorf("eager %s", got)
	}
	if got := asJSON(t, fieldOf(t, rec, FieldUnrecognised)); got != "[]" {
		t.Errorf("unrecognised %s", got)
	}
	if !strings.Contains(r.stderr.String(), "batch "+id) || !strings.Contains(r.stderr.String(), "cld notifications receive --batch-id "+id) {
		t.Errorf("stderr does not name the batch: %q", r.stderr.String())
	}
	if len(r.fake.Acked()) != 0 {
		t.Fatal("acknowledged before AfterData")
	}
	if w := r.after(res); len(w) != 0 {
		t.Errorf("ack warnings %q", w)
	}
	if len(r.fake.Acked()) != 2 || r.fake.Pending() != 0 {
		t.Errorf("acked %d, pending %d", len(r.fake.Acked()), r.fake.Pending())
	}
}

// Scenario 3: the user's own batch ID is used and reported.
func TestWaitUserBatchID(t *testing.T) {
	r := newWaitRig(t, eagerReply)
	f := write(t, t.TempDir(), "shoe.png", "PNG")
	res, err := parsed(t, "--wait", "--param", "eager=w_10|w_20", "--param", "batch_id=my-batch.1").Run(r.rc, []string{f})
	if err != nil {
		t.Fatal(err)
	}
	if got := r.api.reqs[0].fields["batch_id"]; got != "my-batch.1" {
		t.Errorf("sent batch_id %q", got)
	}
	if fieldOf(t, res.Records[0], FieldBatchID) != "my-batch.1" || fieldOf(t, res.Records[0], FieldWait) != "complete" {
		t.Errorf("record %s", asJSON(t, res.Records[0]))
	}
	for _, q := range r.fake.Calls() {
		if q.Method == http.MethodGet && q.Query.Get("batch_id") != "my-batch.1" {
			t.Errorf("read %v", q.Query)
		}
	}
}

// A batch ID the service would refuse is USAGE before any request.
func TestWaitUserBatchIDInvalid(t *testing.T) {
	r := newWaitRig(t, eagerReply)
	f := write(t, t.TempDir(), "shoe.png", "PNG")
	_, err := parsed(t, "--wait", "--param", "batch_id=has space").Run(r.rc, []string{f})
	if errCode(err) != clierr.Usage || r.route.sequence() != "" {
		t.Errorf("err %v, requests %q", err, r.route.sequence())
	}
}

// Scenario 4: a notification address that is not the anonymous polling target is USAGE before
// any request, saying why; poll://* itself is accepted.
func TestWaitRefusesOtherNotificationAddress(t *testing.T) {
	for _, p := range []string{"notification_url=https://example.com/hook", "eager_notification_url=https://example.com/hook",
		"notification_url=poll://my-channel", "notification_url="} {
		r := newWaitRig(t, eagerReply)
		f := write(t, t.TempDir(), "shoe.png", "PNG")
		_, err := parsed(t, "--wait", "--param", p).Run(r.rc, []string{f})
		var e *clierr.Error
		if errCode(err) != clierr.Usage || r.route.sequence() != "" {
			t.Errorf("%s: err %v, requests %q", p, err, r.route.sequence())
			continue
		}
		_ = errors.As(err, &e)
		if !strings.Contains(e.Message+e.Fix, "poll://*") {
			t.Errorf("%s: %q / %q", p, e.Message, e.Fix)
		}
	}
	r := newWaitRig(t, eagerReply)
	f := write(t, t.TempDir(), "shoe.png", "PNG")
	if _, err := parsed(t, "--wait", "--param", "notification_url=poll://*", "--param", "eager=w_10|w_20").Run(r.rc, []string{f}); err != nil {
		t.Errorf("poll://*: %v", err)
	}
	// Without --wait a notification address is the user's business, as before.
	r = newWaitRig(t, func(*waitRig, int, sent) (int, string) { return 200, asset("shoe", "") })
	if _, err := parsed(t, "--param", "notification_url=https://example.com/hook").Run(r.rc, []string{f}); err != nil {
		t.Errorf("without --wait: %v", err)
	}
}

// Scenario 5: --dry-run sends nothing and shows wait, the batch ID and the target.
func TestWaitDryRun(t *testing.T) {
	r := newWaitRig(t, eagerReply)
	r.rc.Options.DryRun = true
	f := write(t, t.TempDir(), "shoe.png", "PNG")
	res, err := parsed(t, "--wait", "--param", "eager=w_10").Run(r.rc, []string{f})
	if err != nil {
		t.Fatal(err)
	}
	if r.route.sequence() != "" {
		t.Errorf("requests %q", r.route.sequence())
	}
	rec := res.Records[0]
	if fieldOf(t, rec, FieldWait) != "would wait" || !madeBatchID.MatchString(fmt.Sprint(fieldOf(t, rec, FieldBatchID))) ||
		fieldOf(t, rec, "notification_url") != "poll://*" || fieldOf(t, rec, "eager_notification_url") != "poll://*" {
		t.Errorf("dry run record %s", asJSON(t, rec))
	}
	if res.AfterData != nil {
		t.Error("a dry run acknowledges nothing")
	}
	// Without eager, no eager target.
	res, err = parsed(t, "--wait").Run(r.rc, []string{f})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := res.Records[0].Get("eager_notification_url"); ok {
		t.Errorf("record %s", asJSON(t, res.Records[0]))
	}
}

// Scenario 6: a notification delivered twice counts once, and both deliveries are acknowledged.
func TestWaitDuplicateCountsOnce(t *testing.T) {
	r := newWaitRig(t, func(r *waitRig, n int, s sent) (int, string) {
		code, body := eagerReply(r, n, s)
		r.fake.PublishAt(r.clock.Now().Add(6*time.Second), s.fields["batch_id"], eagerNote("shoe", finished("shoe", "w_10", "w_20")))
		return code, body
	})
	f := write(t, t.TempDir(), "shoe.png", "PNG")
	res, err := parsed(t, "--wait", "--param", "eager=w_10|w_20").Run(r.rc, []string{f})
	if err != nil {
		t.Fatal(err)
	}
	rec := res.Records[0]
	var eager []any
	_ = json.Unmarshal([]byte(asJSON(t, fieldOf(t, rec, FieldEager))), &eager)
	if len(eager) != 2 || asJSON(t, fieldOf(t, rec, FieldUnrecognised)) != "[]" {
		t.Errorf("record %s", asJSON(t, rec))
	}
	r.after(res)
	if r.fake.Pending() != 0 {
		t.Errorf("%d left unacknowledged", r.fake.Pending())
	}
}

// Kind none: the answer is final; nothing is read, and a warning says one upload notification
// stays under the batch ID.
func TestWaitNotNeeded(t *testing.T) {
	r := newWaitRig(t, func(r *waitRig, _ int, s sent) (int, string) {
		r.fake.PublishAt(r.clock.Now().Add(8*time.Second), s.fields["batch_id"], uploadNote("shoe", ""))
		return 200, asset("shoe", "")
	})
	f := write(t, t.TempDir(), "shoe.png", "PNG")
	res, err := parsed(t, "--wait").Run(r.rc, []string{f})
	if err != nil {
		t.Fatal(err)
	}
	if r.route.sequence() != "u" {
		t.Errorf("requests %q", r.route.sequence())
	}
	if _, ok := r.api.reqs[0].fields["eager_notification_url"]; ok {
		t.Error("eager target sent without eager")
	}
	if fieldOf(t, res.Records[0], FieldWait) != "not needed" || !strings.Contains(strings.Join(res.Warnings, " "), "Nothing ran in the background") {
		t.Errorf("record %s warnings %q", asJSON(t, res.Records[0]), res.Warnings)
	}
	if strings.Contains(r.stderr.String(), "Waiting for") {
		t.Errorf("stderr %q", r.stderr.String())
	}
	r.after(res)
	if r.route.sequence() != "u" {
		t.Errorf("requests after %q", r.route.sequence())
	}
}

// Kind upload-async: the asset fields come from the upload notification.
func TestWaitUploadAsync(t *testing.T) {
	r := newWaitRig(t, func(r *waitRig, _ int, s sent) (int, string) {
		b := s.fields["batch_id"]
		r.fake.PublishAt(r.clock.Now().Add(5*time.Second), b, uploadNote("remote-shoe", ""))
		return 200, fmt.Sprintf(`{"status":"pending","public_id":"remote-shoe","batch_id":%q}`, b)
	})
	res, err := parsed(t, "--wait", "--param", "async=true").Run(r.rc, []string{"https://example.com/shoe.png"})
	if err != nil {
		t.Fatal(err)
	}
	rec := res.Records[0]
	if rec.ID() != "remote-shoe" || fieldOf(t, rec, "width") == nil || fmt.Sprint(fieldOf(t, rec, "width")) != "64" ||
		fieldOf(t, rec, FieldWait) != "complete" || fieldOf(t, rec, FieldFile) != "https://example.com/shoe.png" {
		t.Errorf("record %s", asJSON(t, rec))
	}
	r.after(res)
	if len(r.fake.Acked()) != 1 {
		t.Errorf("acked %d", len(r.fake.Acked()))
	}
}

// A failed eager entry makes the file fail with API and the service's reason; eager shows every
// entry; the run is PARTIAL (a batch with a failed item and no Stop).
func TestWaitEagerFailed(t *testing.T) {
	r := newWaitRig(t, func(r *waitRig, _ int, s sent) (int, string) {
		b := s.fields["batch_id"]
		r.fake.PublishAt(r.clock.Now().Add(3*time.Second), b, uploadNote("shoe", processing("w_10", "e_bogus")))
		r.fake.PublishAt(r.clock.Now().Add(4*time.Second), b, eagerNote("shoe",
			`[{"transformation":"w_10","secure_url":"https://res.cloudinary.com/demo/image/upload/w_10/v1/shoe.png"},{"status":"failed","reason":"Invalid transformation e_bogus","transformation":"e_bogus"}]`))
		return 200, asset("shoe", processing("w_10", "e_bogus"))
	})
	f := write(t, t.TempDir(), "shoe.png", "PNG")
	res, err := parsed(t, "--wait", "--param", "eager=w_10|e_bogus").Run(r.rc, []string{f})
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != output.KindBatch || res.Stop != nil || len(res.Items) != 1 {
		t.Fatalf("result %+v", res)
	}
	it := res.Items[0]
	if it.OK || it.Error.Code != string(clierr.API) || !strings.Contains(it.Error.Message, "Invalid transformation e_bogus") {
		t.Errorf("item %+v %+v", it, it.Error)
	}
	rec := output.Record{Fields: it.Fields}
	if fieldOf(t, rec, FieldWait) != "failed" || !strings.Contains(asJSON(t, fieldOf(t, rec, FieldEager)), `"status":"failed"`) ||
		!strings.Contains(asJSON(t, fieldOf(t, rec, FieldEager)), `w_10/v1/shoe.png`) {
		t.Errorf("fields %s", asJSON(t, rec))
	}
	// Both messages are in the item (the asset, and eager with every entry): they are
	// acknowledged once it is written.
	r.after(res)
	if r.fake.Pending() != 0 || len(r.fake.Acked()) != 2 {
		t.Errorf("%d left, %d acknowledged", r.fake.Pending(), len(r.fake.Acked()))
	}
}

// A background upload that failed: the code of error.status (404 is NOT_FOUND) and the
// service's message.
func TestWaitUploadAsyncFailed(t *testing.T) {
	r := newWaitRig(t, func(r *waitRig, _ int, s sent) (int, string) {
		b := s.fields["batch_id"]
		r.fake.PublishAt(r.clock.Now().Add(2*time.Second), b, nt.Notification("", "",
			fmt.Sprintf(`"error":{"message":"Resource not found - https://example.com/missing.png","status":404,"batch_id":%q}`, b)))
		return 200, fmt.Sprintf(`{"status":"pending","public_id":"missing","batch_id":%q}`, b)
	})
	res, err := parsed(t, "--wait", "--param", "async=true").Run(r.rc, []string{"https://example.com/missing.png"})
	if err != nil {
		t.Fatal(err)
	}
	it := res.Items[0]
	if it.OK || it.Error.Code != string(clierr.NotFound) || !strings.Contains(it.Error.Message, "Resource not found") {
		t.Errorf("item %+v", it.Error)
	}
	// The error notification's message and status are the item's error: it is acknowledged
	// once the result is written.
	if w := r.after(res); len(w) != 0 || len(r.fake.Acked()) != 1 || r.fake.Pending() != 0 {
		t.Errorf("warnings %v, %d acknowledged, %d pending", w, len(r.fake.Acked()), r.fake.Pending())
	}
}

// An error notification read with a message that failed its signature check: the item's error
// is the check's (API), not the error notification's, so the error notification is not in the
// item and is not acknowledged, even with stdout carrying the whole item; nor is the rejected
// message.
func TestWaitErrorNotificationWithRejectedNotAcknowledged(t *testing.T) {
	r := newWaitRig(t, func(r *waitRig, _ int, s sent) (int, string) {
		b := s.fields["batch_id"]
		at := r.clock.Now().Add(2 * time.Second)
		r.fake.PublishAt(at, b, nt.Notification("", "",
			fmt.Sprintf(`"error":{"message":"Resource not found - https://example.com/missing.png","status":404,"batch_id":%q}`, b)))
		r.fake.PublishAt(at, b, uploadNote("missing", ""), nt.BadSignature())
		return 200, fmt.Sprintf(`{"status":"pending","public_id":"missing","batch_id":%q}`, b)
	})
	res, err := parsed(t, "--wait", "--param", "async=true").Run(r.rc, []string{"https://example.com/missing.png"})
	if err != nil {
		t.Fatal(err)
	}
	it := res.Items[0]
	if it.OK || it.Error.Code != string(clierr.API) || strings.Contains(it.Error.Message, "Resource not found") {
		t.Fatalf("item %+v", it.Error)
	}
	r.after(res)
	if len(r.fake.Acked()) != 0 || r.fake.Pending() != 2 {
		t.Errorf("%d acknowledged, %d pending: only what the item carries is acknowledged", len(r.fake.Acked()), r.fake.Pending())
	}
}

// --no-verify without --wait is USAGE before any request.
func TestNoVerifyNeedsWait(t *testing.T) {
	r := newWaitRig(t, eagerReply)
	f := write(t, t.TempDir(), "shoe.png", "PNG")
	_, err := parsed(t, "--no-verify").Run(r.rc, []string{f})
	if errCode(err) != clierr.Usage || r.route.sequence() != "" {
		t.Errorf("err %v requests %q", err, r.route.sequence())
	}
}

// --no-verify makes no check: a message with a bad signature is used.
func TestWaitNoVerify(t *testing.T) {
	r := newWaitRig(t, func(r *waitRig, _ int, s sent) (int, string) {
		b := s.fields["batch_id"]
		r.fake.PublishAt(r.clock.Now().Add(2*time.Second), b, uploadNote("shoe", ""), nt.BadSignature())
		return 200, fmt.Sprintf(`{"status":"pending","public_id":"shoe","batch_id":%q}`, b)
	})
	res, err := parsed(t, "--wait", "--no-verify", "--param", "async=true").Run(r.rc, []string{"https://example.com/shoe.png"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != output.KindList || fieldOf(t, res.Records[0], FieldWait) != "complete" {
		t.Errorf("result %+v", res)
	}
}

// A file sent in parts: the batch ID and the polling target are on the request that
// completes the upload, and the wait starts from its answer.
func TestWaitInParts(t *testing.T) {
	size := int(engine.MinPartSize) + 1000
	r := newWaitRig(t, func(r *waitRig, n int, s sent) (int, string) {
		if n == 2 { // request 1 is the metadata read
			return 200, fmt.Sprintf(`{"done":false,"bytes":%d,"public_id":"big"}`, engine.MinPartSize)
		}
		b := s.fields["batch_id"]
		r.fake.PublishAt(r.clock.Now().Add(3*time.Second), b, uploadNote("big", processing("w_10")))
		r.fake.PublishAt(r.clock.Now().Add(4*time.Second), b, eagerNote("big", finished("big", "w_10")))
		return 200, `{"done":true,"public_id":"big","resource_type":"raw","type":"upload","existing":false,"eager":` + processing("w_10") + `}`
	})
	f := write(t, t.TempDir(), "big.bin", strings.Repeat("x", size))
	o := parsed(t, "--wait", "--param", "eager=w_10", "--part-size", fmt.Sprint(engine.MinPartSize))
	o.threshold = 1 << 20
	res, err := o.Run(r.rc, []string{f})
	if err != nil {
		t.Fatal(err)
	}
	last := r.api.reqs[len(r.api.reqs)-1]
	if !madeBatchID.MatchString(last.fields["batch_id"]) || last.fields["notification_url"] != "poll://*" || last.fields["eager_notification_url"] != "poll://*" {
		t.Errorf("last part fields %v", last.fields)
	}
	if fieldOf(t, res.Records[0], FieldWait) != "complete" || !strings.Contains(asJSON(t, fieldOf(t, res.Records[0], FieldEager)), "w_10/v1/big.png") {
		t.Errorf("record %s", asJSON(t, res.Records[0]))
	}
	if seq := r.route.sequence(); !strings.HasPrefix(seq, "uuur") {
		t.Errorf("requests %q", seq)
	}
}

// signedWith checks the request's signature as signatureOK does, with secret.
func signedWith(s sent, secret string) bool {
	var keys []string
	for k := range s.fields {
		switch k {
		case "file", "api_key", "signature", "resource_type", "cloud_name":
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + "=" + s.fields[k]
	}
	sum := sha1.Sum([]byte(strings.Join(parts, "&") + secret)) //nolint:gosec // the Upload API's default
	return hex.EncodeToString(sum[:]) == s.fields["signature"]
}
