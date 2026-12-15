package notifications_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/cli"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications/notifytest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// The commands are run through cli.Execute, as the binary runs them, against the stand-in
// service (notifytest) on its clock: no network, no sleep.

// heldURL is the configuration of every run: the stand-in's made-up key pair.
const heldURL = "cloudinary://" + notifytest.HeldKey + ":" + notifytest.Secret + "@" + notifytest.Cloud

// ran is one run's outcome.
type ran struct {
	code           int
	stdout, stderr string
}

// summary is the last stderr line of a --json run, decoded.
func (r ran) summary(t *testing.T) map[string]any {
	t.Helper()
	lines := strings.Split(strings.TrimRight(r.stderr, "\n"), "\n")
	var m map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &m); err != nil {
		t.Fatalf("last stderr line is not JSON: %v\nstderr: %s", err, r.stderr)
	}
	return m
}

// errorCode is the summary's error code ("" when ok).
func (r ran) errorCode(t *testing.T) string {
	t.Helper()
	e, _ := r.summary(t)["error"].(map[string]any)
	if e == nil {
		return ""
	}
	s, _ := e["code"].(string)
	return s
}

// strs returns the summary's list member name as strings.
func (r ran) strs(t *testing.T, name string) []string {
	t.Helper()
	var out []string
	list, _ := r.summary(t)[name].([]any)
	for _, v := range list {
		s, _ := v.(string)
		out = append(out, s)
	}
	return out
}

// records decodes stdout as one JSON array of objects.
func (r ran) records(t *testing.T) []map[string]json.RawMessage {
	t.Helper()
	var out []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(r.stdout), &out); err != nil {
		t.Fatalf("stdout is not a JSON array: %v\nstdout: %q\nstderr: %s", err, r.stdout, r.stderr)
	}
	return out
}

// lines decodes stdout as one JSON object per line.
func (r ran) lines(t *testing.T) []map[string]json.RawMessage {
	t.Helper()
	var out []map[string]json.RawMessage
	for _, l := range strings.Split(strings.TrimRight(r.stdout, "\n"), "\n") {
		if l == "" {
			continue
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("stdout line is not a JSON object: %v: %q", err, l)
		}
		out = append(out, m)
	}
	return out
}

// str is a record's string member.
func str(t *testing.T, rec map[string]json.RawMessage, name string) string {
	t.Helper()
	var s string
	if err := json.Unmarshal(rec[name], &s); err != nil {
		t.Fatalf("%s is not a string: %s", name, rec[name])
	}
	return s
}

// setup is the run's context around the stand-in's HTTP sender http (f itself, or a wrapper).
type setup struct {
	f     *notifytest.Fake
	http  transport.Doer
	env   map[string]string
	stdin string
	ctx   context.Context
	// before, when set, changes the run context before the run.
	before func(rc *runctx.Context)
}

func newSetup() *setup {
	f := notifytest.New(notifytest.NewClock(notifytest.Start))
	return &setup{f: f, http: f, env: map[string]string{"CLOUDINARY_URL": heldURL}, ctx: context.Background()}
}

// run runs cld with args and checks that the API secret reached neither stream.
func (s *setup) run(t *testing.T, args ...string) ran {
	t.Helper()
	rc, stdout, stderr := runctx.NewTest(s.stdin, s.env)
	rc.HTTP = s.http
	rc.Now = s.f.Clock.Now
	rc.Sleep = s.f.Clock.Sleep
	if s.before != nil {
		s.before(rc)
	}
	code := cli.Execute(s.ctx, rc, args)
	got := ran{code: code, stdout: stdout.String(), stderr: stderr.String()}
	for _, leak := range []string{notifytest.Secret, "Authorization", "Basic "} {
		if strings.Contains(got.stdout+got.stderr, leak) {
			t.Errorf("%q reached a stream:\nstdout %s\nstderr %s", leak, got.stdout, got.stderr)
		}
	}
	return got
}

// reads counts the stand-in's reads; acks its acknowledgements.
func reads(f *notifytest.Fake) int { return countCalls(f, http.MethodGet) }
func acks(f *notifytest.Fake) int  { return countCalls(f, http.MethodPost) }

func countCalls(f *notifytest.Fake, method string) int {
	n := 0
	for _, c := range f.Calls() {
		if c.Method == method {
			n++
		}
	}
	return n
}

// ackAnswer wraps the stand-in: an acknowledgement is answered by answer (status per handle)
// instead of the stand-in when answer returns ok.
type ackAnswer struct {
	f      *notifytest.Fake
	answer func(handle string) (status string, ok bool)
	posts  [][]string
}

func (a *ackAnswer) Do(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodPost {
		return a.f.Do(r)
	}
	body, _ := io.ReadAll(r.Body)
	var req struct {
		Handles []string `json:"receipt_handles"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, err
	}
	a.posts = append(a.posts, req.Handles)
	var results []string
	for _, h := range req.Handles {
		st, ok := a.answer(h)
		if !ok {
			st = "acked"
		}
		hj, _ := json.Marshal(h)
		results = append(results, `{"receipt_handle":`+string(hj)+`,"status":"`+st+`"}`)
	}
	answer := `{"results":[` + strings.Join(results, ",") + `]}`
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(answer))}, nil
}

// fixed answers every request with one recorded body.
type fixed struct {
	body  []byte
	calls int
}

func (d *fixed) Do(*http.Request) (*http.Response, error) {
	d.calls++
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(bytes.NewReader(d.body))}, nil
}

// recording reads a recording of testdata/recordings/notifications.
func recording(t *testing.T, name string) map[string]json.RawMessage {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "recordings", "notifications", name))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	return m
}
