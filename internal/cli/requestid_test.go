package cli

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

const cliRequestID = "0123456789abcdef0123456789abcdef"

// failingWithID answers every request with status, the service's JSON error and, when id is
// not empty, an X-Request-Id header.
func failingWithID(status int, id string) func(*http.Request) (*http.Response, error) {
	return func(req *http.Request) (*http.Response, error) {
		h := http.Header{"Content-Type": {"application/json"}}
		if id != "" {
			h.Set("x-request-id", id)
		}
		return &http.Response{StatusCode: status, Header: h, Request: req,
			Body: io.NopCloser(strings.NewReader(`{"error":{"message":"General Error"}}`))}, nil
	}
}

// A failed call shows the service's request ID: a Request ID: line after Fix: without --json,
// error.request_id in the summary line with it. Stdout stays empty either way, and with no ID
// (or one not in the accepted form) neither the line nor the field appears.
func TestRequestIDInTheErrorOutput(t *testing.T) {
	t.Parallel()
	run := func(id string, args ...string) result {
		rc, api := offlineTest(nil)
		api.respond = failingWithID(500, id)
		return runWith(context.Background(), rc, args)
	}

	got := run(cliRequestID, "ls")
	want := "The API failed (HTTP 500): General Error.\nCode: API\nFix: Retry in a moment; the server failed.\nRequest ID: " + cliRequestID + "\n"
	if got.code != 6 || got.stdout != "" || !strings.HasPrefix(got.stderr, want) {
		t.Errorf("text: exit %d, stdout %q, stderr %q, want it to start %q", got.code, got.stdout, got.stderr, want)
	}

	got = run(cliRequestID, "ls", "--json")
	lines := strings.Split(strings.TrimSuffix(got.stderr, "\n"), "\n")
	last := lines[len(lines)-1]
	if err := checkSummaryLine(last); err != nil {
		t.Errorf("summary %s: %v", last, err)
	}
	var sum struct {
		Error map[string]any `json:"error"`
	}
	if err := json.Unmarshal([]byte(last), &sum); err != nil || sum.Error["request_id"] != cliRequestID {
		t.Errorf("summary %s: request_id %v, %v", last, sum.Error["request_id"], err)
	}
	if got.code != 6 || got.stdout != "" {
		t.Errorf("json: exit %d, stdout %q", got.code, got.stdout)
	}

	for _, id := range []string{"", "bad id", strings.Repeat("a", 129)} {
		got = run(id, "ls")
		if strings.Contains(got.stderr, "Request ID") {
			t.Errorf("id %q: a Request ID line: %q", id, got.stderr)
		}
		got = run(id, "ls", "--json")
		if strings.Contains(got.stderr, "request_id") {
			t.Errorf("id %q: a request_id field: %q", id, got.stderr)
		}
	}
}

// maskError drops a request ID that masking would change, so a declared secret is never shown
// in one, masked or not; every other ID is kept as it is.
func TestMaskErrorRequestID(t *testing.T) {
	t.Parallel()
	mask := func(s string) string { return strings.ReplaceAll(s, "s3cr3t", "****") }
	e := &clierr.Error{Code: clierr.API, Message: "m", Fix: "f", RequestID: "abc-s3cr3t-def"}
	if got := maskError(e, mask); got.RequestID != "" || e.RequestID != "abc-s3cr3t-def" {
		t.Errorf("masked ID %q (original %q), want it dropped and the original unchanged", got.RequestID, e.RequestID)
	}
	e.RequestID = cliRequestID
	if got := maskError(e, mask); got.RequestID != cliRequestID {
		t.Errorf("ID %q, want %q kept", got.RequestID, cliRequestID)
	}
}

// A request ID that holds a declared secret is not shown: the secret never reaches stderr.
func TestRequestIDHoldingASecretIsDropped(t *testing.T) {
	t.Parallel()
	rc, api := offlineTest(nil)
	api.respond = failingWithID(500, "x-"+testAPISecret)
	got := runWith(context.Background(), rc, []string{"ls", "--json"})
	if strings.Contains(got.stderr, testAPISecret) || strings.Contains(got.stderr, "request_id") ||
		strings.Contains(got.stderr, "Request ID") {
		t.Errorf("stderr %q", got.stderr)
	}
}
