package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// stopper is a test command returning res, a batch, with fields id, ok, error.
func stopper(res output.Result) func() *cobra.Command {
	return func() *cobra.Command {
		return withFields(command("stopper", "Test command stopper.", func(*runctx.Context, []string) (output.Result, error) {
			return res, nil
		}), output.BatchFields()...)
	}
}

// TestRunnerStoppedBatch: a batch with Result.Stop is rendered like a failed batch (its item
// outcomes on stdout, the item counts in the summary), but the run fails with Stop itself: its
// code, exit code, fix, HTTP status, server message and retry time, masked, never PARTIAL.
func TestRunnerStoppedBatch(t *testing.T) {
	t.Parallel()
	wait := 9999
	stop := clierr.FromHTTP(429, "Rate Limit Exceeded for "+testAPISecret, &wait)
	res := output.Batch(
		output.ItemOutcome{ID: "a", OK: true},
		output.ItemOutcome{ID: "b", Error: &output.ItemError{Code: "RATE_LIMITED", Message: "Rate limited."}},
		output.ItemOutcome{ID: "c", Error: &output.ItemError{Code: "RATE_LIMITED", Message: "Not attempted."}},
	)
	res.Stop = stop
	res.Outcome = "Did 1 of 3; 2 failed."
	cmd := stopper(res)
	run := func(args ...string) result {
		rc, _, _ := runctx.NewTest("", map[string]string{"CLOUDINARY_URL": testCloudURL})
		got := runWith(context.Background(), rc, args, cmd())
		noTaskLeak(t, fmt.Sprintf("%q", args), got)
		return got
	}

	got := run("stopper", "-q")
	if got.code != 8 || got.stdout != "a\nb\nc\n" || !strings.HasSuffix(got.stderr,
		"Code: RATE_LIMITED\nFix: Wait 9999 seconds, then run the same command.\n"+
			"Warning: Failed: b: RATE_LIMITED: Rate limited.\nWarning: Failed: c: RATE_LIMITED: Not attempted.\n") {
		t.Errorf("text: exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
	got = run("stopper", "--json")
	var items []map[string]any
	if err := json.Unmarshal([]byte(got.stdout), &items); err != nil || len(items) != 3 || got.code != 8 {
		t.Fatalf("json: exit %d, stdout %q", got.code, got.stdout)
	}
	line := strings.TrimSuffix(lastLine(got.stderr), "\n")
	if err := checkSummaryLine(line); err != nil {
		t.Errorf("summary line %q: %v", line, err)
	}
	want := `{"ok":false,"error":{"code":"RATE_LIMITED","exit_code":8,"message":"The rate limit was hit.",` +
		`"fix":"Wait 9999 seconds, then run the same command.","http_status":429,"api_message":"Rate Limit Exceeded for ****","retry_after":9999},` +
		`"items":{"total":3,"succeeded":1,"failed":2},` +
		`"warnings":["Failed: b: RATE_LIMITED: Rate limited.","Failed: c: RATE_LIMITED: Not attempted."]}`
	if line != want {
		t.Errorf("summary\n got %s\nwant %s", line, want)
	}

	// Stop is the error even when no item failed; it is ignored on a result that is not a batch.
	ok := output.Batch(output.ItemOutcome{ID: "a", OK: true})
	ok.Stop = clierr.New(clierr.AuthInvalid, "Credentials rejected.")
	if got := runArgs([]string{"stopper", "--json"}, stopper(ok)()); got.code != 3 || got.stdout == "" ||
		!strings.Contains(got.stderr, `"code":"AUTH_INVALID"`) {
		t.Errorf("stop with no failed item: exit %d, stderr %q", got.code, got.stderr)
	}
	obj := sampleObject()
	obj.Stop = clierr.New(clierr.AuthInvalid, "x")
	if got := runArgs([]string{"show"}, returning("show", obj, nil)); got.code != 0 {
		t.Errorf("object with stop: exit %d, stderr %q", got.code, got.stderr)
	}
}

// TestRunnerCancelledSaysHowFar: a typed CANCELLED from a command keeps its message (how far the
// run got) and exit 130.
func TestRunnerCancelledSaysHowFar(t *testing.T) {
	t.Parallel()
	e := clierr.New(clierr.Cancelled, "Interrupted after 1 of 2.")
	e.Fix = "Run it again."
	got := runArgs([]string{"x", "--json"}, returning("x", output.Result{}, e))
	if got.code != 130 || got.stdout != "" ||
		got.stderr != `{"ok":false,"error":{"code":"CANCELLED","exit_code":130,"message":"Interrupted after 1 of 2.","fix":"Run it again."}}`+"\n" {
		t.Errorf("exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
}

// rateLimitOn answers request n with 429 and Retry-After: 9999, others as fakeCloudinary.
func rateLimitOn(n int) func(*http.Request) (*http.Response, error) {
	count := 0
	return func(req *http.Request) (*http.Response, error) {
		count++
		if count == n {
			return &http.Response{StatusCode: 429, Header: http.Header{"Content-Type": {"application/json"}, "Retry-After": {"9999"}},
				Body: io.NopCloser(strings.NewReader(`{"error":{"message":"Rate Limit Exceeded"}}`)), Request: req}, nil
		}
		return fakeCloudinary(req)
	}
}

// TestTaskCommandsStop: rm, tag, mv --folder and upload stopped by rejected credentials or a
// rate limit fail with that error (its code and exit code, retry_after, the fix), list every
// item's outcome on stdout, and never PARTIAL.
func TestTaskCommandsStop(t *testing.T) {
	t.Parallel()
	// 401 on the only request: AUTH_INVALID, exit 3, the ID listed as failed.
	got, api := taskRun(t, nil, 0, nil, failingWith(401, "Invalid api_key"), "rm", "a", "--yes", "--json")
	s, err := lastSummary(got.stderr, true)
	if err != nil || got.code != 3 || s.Error.Code != "AUTH_INVALID" || !strings.Contains(s.Error.Fix, "cld whoami") || len(api.requests()) != 1 ||
		!strings.Contains(got.stdout, `{"id":"a","ok":false,"error":{"code":"AUTH_INVALID",`) || s.Items == nil || s.Items.Failed != 1 {
		t.Errorf("rm 401: exit %d, stdout %q, stderr %q (%v)", got.code, got.stdout, got.stderr, err)
	}

	// 429 with a long Retry-After on batch 2 of 3: RATE_LIMITED, exit 8, retry_after, 100
	// removed and the rest not attempted.
	ids := make([]string, 250)
	for i := range ids {
		ids[i] = fmt.Sprintf("id%03d", i)
	}
	got, api = taskRun(t, nil, 0, nil, rateLimitOn(2), append([]string{"rm", "--yes", "--json", "--max-wait", "1"}, ids...)...)
	line := strings.TrimSuffix(lastLine(got.stderr), "\n")
	var sum map[string]any
	_ = json.Unmarshal([]byte(line), &sum)
	e, _ := sum["error"].(map[string]any)
	if got.code != 8 || len(api.requests()) != 2 || e["code"] != "RATE_LIMITED" || e["retry_after"] != float64(9999) ||
		!strings.Contains(fmt.Sprint(e["fix"]), "Wait 9999 seconds") || !strings.Contains(fmt.Sprint(e["fix"]), "continues") ||
		fmt.Sprint(sum["items"]) != "map[failed:150 succeeded:100 total:250]" {
		t.Errorf("rm 429: exit %d, %d requests, summary %s", got.code, len(api.requests()), line)
	}
	if strings.Count(got.stdout, `"result":"removed"`) != 100 || strings.Count(got.stdout, `"message":"Not attempted."`) != 50 {
		t.Errorf("rm 429: stdout counts removed %d, not attempted %d", strings.Count(got.stdout, `"result":"removed"`),
			strings.Count(got.stdout, `"message":"Not attempted."`))
	}

	for _, args := range [][]string{
		{"tag", "add", "t", "a", "b"},
		{"mv", "a", "b", "--folder", "f"},
	} {
		got, api := taskRun(t, nil, 0, nil, failingWith(403, "Forbidden"), append(args, "--json")...)
		s, err := lastSummary(got.stderr, true)
		if err != nil || got.code != clierr.ExitCode(clierr.Forbidden) || s.Error.Code != "FORBIDDEN" || len(api.requests()) != 1 ||
			s.Items == nil || s.Items.Total != 2 || s.Items.Failed != 2 {
			t.Errorf("%q 403: exit %d, stdout %q, stderr %q (%v)", args, got.code, got.stdout, got.stderr, err)
		}
	}

	// upload: the files already uploaded are listed with the stop, not only in progress events.
	dir := exampleDir(t)
	got, _ = taskRun(t, nil, 0, nil, rateLimitOn(2), "upload", filepath.Join(dir, "photo.jpg"),
		filepath.Join(dir, "video.mp4"), filepath.Join(dir, "images"), "--json", "--max-wait", "1")
	var recs []map[string]any
	_ = json.Unmarshal([]byte(got.stdout), &recs)
	if got.code != 8 || len(recs) != 4 || recs[0]["ok"] != true || recs[1]["ok"] != false || recs[3]["error"] == nil ||
		fmt.Sprint(recs[3]["error"]) != "map[code:RATE_LIMITED message:Not attempted.]" {
		t.Errorf("upload 429: exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}

	// mv --folder against a 200 HTML page: the item fails with API, the run is PARTIAL.
	html := func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/html"}},
			Body: io.NopCloser(strings.NewReader("<html>proxy</html>")), Request: req}, nil
	}
	got, _ = taskRun(t, nil, 0, nil, html, "mv", "a", "--folder", "f", "--json")
	if got.code != 11 || !strings.Contains(got.stdout, `{"id":"a","ok":false,"error":{"code":"API",`) {
		t.Errorf("mv HTML: exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
}

// TestTaskCommandsRepeatedCursor: ls -q, search -q and search -A stop with API when the service
// answers a page with the cursor that asked for it, after at most two requests.
func TestTaskCommandsRepeatedCursor(t *testing.T) {
	t.Parallel()
	same := func(req *http.Request) (*http.Response, error) {
		return jsonResponse(req, 200, `{"resources":[{"public_id":"a"}],"next_cursor":"same"}`), nil
	}
	for _, args := range [][]string{{"ls", "-q"}, {"search", "x", "-q"}, {"search", "x", "-A", "-F", "--json"}} {
		got, api := taskRun(t, nil, 0, nil, same, args...)
		if got.code != clierr.ExitCode(clierr.API) || len(api.requests()) > 2 ||
			!strings.Contains(got.stderr, "The same page was returned twice.") ||
			!strings.Contains(got.stderr, "Run the command with --json to fetch one page. Report it at "+clierr.IssuesURL+" with the command that was run.") {
			t.Errorf("%q: exit %d, %d requests, stderr %q", args, got.code, len(api.requests()), got.stderr)
		}
	}
}
