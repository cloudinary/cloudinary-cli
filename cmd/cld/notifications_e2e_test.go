package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	nt "github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications/notifytest"
)

// waitServer is the Upload API and the notification stand-in (notifytest) behind one loopback
// server: an upload files its upload notification at once; the eager notification is filed only
// when the test says (late).
//
// While hold is set, a read that asks to wait (wait_seconds above 0) and finds nothing is held
// open, as the service holds a long poll, until the CLI gives up on it (its request ends at the
// run's own time limit): the stand-in's clock does not move, and the CLI makes one such read
// rather than one per loop. It is event-driven, not a sleep: the handler waits for the request's
// context. Off hold, such a read moves the stand-in's clock to the next notification instead
// (notifytest), which the follow command relies on.
type waitServer struct {
	fake *nt.Fake

	mu      sync.Mutex
	batchID string
	sent    url.Values
	hold    bool
}

// holding sets hold.
func (s *waitServer) holding(on bool) {
	s.mu.Lock()
	s.hold = on
	s.mu.Unlock()
}

func (s *waitServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	hold := s.hold
	s.mu.Unlock()
	if q := r.URL.Query(); hold && r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v2/notifications/") &&
		q.Get("wait_seconds") != "" && q.Get("wait_seconds") != "0" {
		// What a read that does not wait would return: if anything, that is the answer.
		q.Set("wait_seconds", "0")
		now := r.Clone(r.Context())
		now.URL.RawQuery = q.Encode()
		resp, err := s.fake.Do(now)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != "{}" {
			for k, v := range resp.Header {
				w.Header()[k] = v
			}
			w.WriteHeader(resp.StatusCode)
			_, _ = w.Write(body)
			return
		}
		<-r.Context().Done() // nothing yet: held until the CLI ends the read
		return
	}
	if strings.HasPrefix(r.URL.Path, "/v2/notifications/") {
		resp, err := s.fake.Do(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer func() { _ = resp.Body.Close() }()
		for k, v := range resp.Header {
			w.Header()[k] = v
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
		return
	}
	if r.Method != http.MethodPost || r.URL.Path != "/v1_1/demo/auto/upload" || r.ParseMultipartForm(1<<20) != nil {
		http.NotFound(w, r)
		return
	}
	id := r.FormValue("batch_id")
	s.mu.Lock()
	s.batchID, s.sent = id, r.MultipartForm.Value
	s.mu.Unlock()
	eager := `[{"status":"processing","batch_id":"service-token","transformation":"w_10"}]`
	s.fake.Publish(id, nt.Notification("upload", nt.HeldKey, `"public_id":"shoe","eager":`+eager))
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"public_id":"shoe","resource_type":"image","type":"upload","format":"png","bytes":3,"width":64,"height":64,"existing":false,"eager":`+eager+`}`)
}

// TestNotificationsResumeAfterTimeout: a built `cld upload --wait` that runs out exits 9
// with the resume command as its fix and next action. The upload notification it read is in
// the item, so it is acknowledged once the result is written; the resume command, run
// as printed at once (no time passes on the stand-in), returns the eager notification that
// arrived late and acknowledges it, leaving nothing behind.
//
// The wait's time limit is real time in the built binary: --timeout 4 leaves room for a slow
// machine to start cld, upload and read the upload notification, and the read that then waits
// for the eager notification is held by the stand-in until the limit ends it (waitServer.hold):
// about 4 seconds of real time, and one read rather than a loop of them.
func TestNotificationsResumeAfterTimeout(t *testing.T) {
	if testing.Short() {
		t.Skip("built-binary test runs `go build`; skipped under -short")
	}
	ctx, cancel := context.WithTimeout(context.Background(), e2eTimeout)
	defer cancel()
	bin := buildCLD(ctx, t)
	api, env, file := newWaitStandIn(t)

	api.holding(true)
	r := runCLD(ctx, t, bin, env, "upload", file, "--param", "eager=w_10", "--param", "eager_async=true",
		"--wait", "--timeout", "4", "--json")
	api.holding(false)
	if r.code != 9 {
		t.Fatalf("upload --wait: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	id := api.sentBatch(t)
	sum := summaryOf(t, r.stderr)
	resume := sum.Error.Fix
	if sum.Error.Code != "TIMEOUT" || resume != "cld notifications receive --batch-id "+id+" --ack" ||
		len(sum.NextActions) != 1 || sum.NextActions[0].Command != resume {
		t.Fatalf("summary %s", lastLine(r.stderr))
	}
	var items []map[string]any
	if err := json.Unmarshal([]byte(r.stdout), &items); err != nil || len(items) != 1 || items[0]["wait"] != "incomplete" {
		t.Fatalf("stdout %q", r.stdout)
	}
	if acked := api.fake.Acked(); len(acked) != 1 || !strings.Contains(string(acked[0]), `"notification_type":"upload"`) {
		t.Fatalf("acknowledged after the result was written: %q", acked)
	}

	// The eager notification arrives late; the resume command, run as printed at once,
	// returns it: it was never read, so it is visible.
	api.lateEager(id)
	words := strings.Fields(resume)
	r = runCLD(ctx, t, bin, env, append(words[1:], "--json")...)
	if r.code != 0 {
		t.Fatalf("%s: exit %d, stdout %q, stderr %q", resume, r.code, r.stdout, r.stderr)
	}
	var msgs []map[string]any
	if err := json.Unmarshal([]byte(r.stdout), &msgs); err != nil || len(msgs) != 1 {
		t.Fatalf("%s: stdout %q", resume, r.stdout)
	}
	if m := msgs[0]; m["type"] != "eager" || m["ack"] != "acked" || m["verification"] != "verified" || m["batch_id"] != id {
		t.Errorf("message %v", m)
	}
	if api.fake.Pending() != 0 {
		t.Errorf("%d left in the stand-in", api.fake.Pending())
	}
	noNotifySecret(t, r)
}

// TestNotificationsAPIResumeAfterTimeout: a built `cld api upload upload --wait` that runs out
// prints nothing and acknowledges nothing; what it read stays hidden for 60 seconds, so its fix
// and next action are the follow form of the resume command, with --count 2: the upload
// notification it read and the eager notification it still expects. Run as printed at once,
// that command returns the eager notification that arrived late and, once it reappears, the
// upload notification the wait read, acknowledges both, and exits as soon as the second has
// arrived rather than at its --timeout of 70 s: on the stand-in's clock the run ends when the
// upload notification reappears (60 s), after two reads.
func TestNotificationsAPIResumeAfterTimeout(t *testing.T) {
	if testing.Short() {
		t.Skip("built-binary test runs `go build`; skipped under -short")
	}
	ctx, cancel := context.WithTimeout(context.Background(), e2eTimeout)
	defer cancel()
	bin := buildCLD(ctx, t)
	api, env, file := newWaitStandIn(t)

	api.holding(true) // as in TestNotificationsResumeAfterTimeout
	r := runCLD(ctx, t, bin, env, "api", "upload", "upload", "--resource-type", "auto", "--file", file,
		"--eager", "w_10", "--eager-async", "--wait", "--timeout", "4", "--json")
	api.holding(false)
	if r.code != 9 || r.stdout != "" {
		t.Fatalf("api --wait: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	id := api.sentBatch(t)
	sum := summaryOf(t, r.stderr)
	follow := "cld notifications receive --batch-id " + id + " --ack --follow --count 2 --timeout 70"
	if sum.Error.Code != "TIMEOUT" || sum.Error.Fix != follow ||
		len(sum.NextActions) != 1 || sum.NextActions[0].Command != follow {
		t.Fatalf("summary %s", lastLine(r.stderr))
	}
	if len(api.fake.Acked()) != 0 {
		t.Fatalf("acknowledged %q with nothing on stdout", api.fake.Acked())
	}

	api.lateEager(id)
	before := len(api.fake.Calls())
	start := api.fake.Clock.Now()
	// error.fix, verbatim: it is the command and nothing else.
	words := strings.Fields(sum.Error.Fix)
	r = runCLD(ctx, t, bin, env, append(words[1:], "--json")...)
	if r.code != 0 {
		t.Fatalf("%s: exit %d, stdout %q, stderr %q", follow, r.code, r.stdout, r.stderr)
	}
	types := map[any]bool{}
	for _, l := range strings.Split(strings.TrimRight(r.stdout, "\n"), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("line %q: %v", l, err)
		}
		if m["ack"] != "acked" || m["batch_id"] != id {
			t.Errorf("message %v", m)
		}
		types[m["type"]] = true
	}
	if len(types) != 2 || !types["eager"] || !types["upload"] || api.fake.Pending() != 0 {
		t.Errorf("returned %v, %d left in the stand-in; stdout %q", types, api.fake.Pending(), r.stdout)
	}
	reads := 0
	for _, c := range api.fake.Calls()[before:] {
		if c.Method == http.MethodGet {
			reads++
		}
	}
	if took := api.fake.Clock.Now().Sub(start); reads != 2 || took > 61*time.Second {
		t.Errorf("%d reads, %s on the stand-in's clock: the run did not stop once both had arrived", reads, took)
	}
	if strings.Contains(r.stderr, nt.Secret) {
		t.Error("the secret reached a stream")
	}
}

// newWaitStandIn starts the stand-in and returns it, a clean environment that names it, and a
// small file to upload.
func newWaitStandIn(t *testing.T) (*waitServer, []string, string) {
	t.Helper()
	api := &waitServer{fake: nt.New(nt.NewClock(nt.Start))}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	// The stand-in's made-up key pair, so its signatures verify.
	cfg := "cloudinary://" + nt.HeldKey + ":" + nt.Secret + "@demo?upload_prefix=" + url.QueryEscape(srv.URL)
	env := e2eEnv(t, cfg, "HTTPS_PROXY=http://127.0.0.1:1", "DBUS_SESSION_BUS_ADDRESS=tcp:host=127.0.0.1,port=1")
	file := filepath.Join(t.TempDir(), "shoe.png")
	if err := os.WriteFile(file, []byte("PNG"), 0o600); err != nil {
		t.Fatal(err)
	}
	return api, env, file
}

// sentBatch is the batch ID the upload carried; it fails the test unless the upload named the
// polling target for both notifications.
func (s *waitServer) sentBatch(t *testing.T) string {
	t.Helper()
	s.mu.Lock()
	id, sent := s.batchID, s.sent
	s.mu.Unlock()
	if sent.Get("notification_url") != "poll://*" || sent.Get("eager_notification_url") != "poll://*" || id == "" {
		t.Fatalf("upload sent %v", sent)
	}
	return id
}

// lateEager files the eager notification under id.
func (s *waitServer) lateEager(id string) {
	s.fake.Publish(id, nt.Notification("eager", nt.HeldKey,
		`"public_id":"shoe","eager":[{"transformation":"w_10","secure_url":"https://res.cloudinary.com/demo/image/upload/w_10/v1/shoe.png"}]`))
}

type e2eSummary struct {
	Error struct {
		Code, Fix string
	}
	NextActions []struct{ Command string } `json:"next_actions"`
}

func summaryOf(t *testing.T, stderr string) e2eSummary {
	t.Helper()
	var sum e2eSummary
	if err := json.Unmarshal([]byte(lastLine(stderr)), &sum); err != nil {
		t.Fatalf("summary %q: %v", lastLine(stderr), err)
	}
	return sum
}

func noNotifySecret(t *testing.T, r e2eRun) {
	t.Helper()
	for _, out := range []string{r.stdout, r.stderr} {
		if strings.Contains(out, nt.Secret) {
			t.Error("the secret reached a stream")
		}
	}
}
