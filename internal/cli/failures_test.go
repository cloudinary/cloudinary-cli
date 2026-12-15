package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
)

// summaryOf decodes the summary line, the last line on stderr.
func failSummary(t *testing.T, stderr string) (s struct {
	OK             bool
	Error          struct{ Code, Message, Fix string }
	Items          *struct{ Total, Succeeded, Failed int }
	Warnings, Tips []string
}) {
	t.Helper()
	if err := json.Unmarshal([]byte(lastLine(stderr)), &s); err != nil {
		t.Fatalf("summary %q: %v", lastLine(stderr), err)
	}
	return s
}

// failedBatch is a batch of n items that all failed with err.
func failedBatch(n int, err output.ItemError) output.Result {
	items := make([]output.ItemOutcome, n)
	for i := range items {
		e := err
		items[i] = output.ItemOutcome{ID: fmt.Sprintf("f%d.jpg", i+1), Error: &e}
	}
	res := output.Batch(items...)
	res.Outcome = fmt.Sprintf("Uploaded 0 of %d files; %d failed.", n, n)
	return res
}

// distinctBatch is a batch of n items that all failed with a 400, each with its own message, so
// none share a warning line.
func distinctBatch(n int) output.Result {
	res := failedBatch(n, output.ItemError{})
	for i := range res.Items {
		res.Items[i].Error = &output.ItemError{Code: "API", HTTPStatus: 400,
			Message: fmt.Sprintf("The API rejected the request (HTTP 400): Invalid image file %d.", i+1),
			Fix:     "Read the server message and correct the request."}
	}
	return res
}

// A failed batch says why in the summary whatever --fields keeps on stdout: each failed item's
// code, message and fix as a warning, the first maxListedFailures lines, then a count of the
// rest. When no failure is one a retry fixes (a 400), the fix says so and gives the items' own
// fix instead of "retry"; stdout is what --fields selects, unchanged.
func TestFailedItemsReachTheSummary(t *testing.T) {
	t.Parallel()
	res := distinctBatch(12)
	got := runArgs([]string{"x", "--fields", "id,ok", "--json"}, returning("x", res, nil))
	if got.code != 11 {
		t.Fatalf("exit %d, stderr %q", got.code, got.stderr)
	}
	if strings.Contains(got.stdout, "error") || !strings.HasPrefix(got.stdout, `[{"id":"f1.jpg","ok":false}`) {
		t.Errorf("stdout %q", got.stdout)
	}
	s := failSummary(t, got.stderr)
	if s.Error.Code != "PARTIAL" || s.Error.Message != "12 of 12 items failed." {
		t.Errorf("error %+v", s.Error)
	}
	if want := "Running the same command again is likely to fail the same way. Read the server message and correct the request."; s.Error.Fix != want {
		t.Errorf("fix %q, want %q", s.Error.Fix, want)
	}
	if len(s.Warnings) != maxListedFailures+1 {
		t.Fatalf("%d warnings: %q", len(s.Warnings), s.Warnings)
	}
	if want := "Failed: f1.jpg: API: The API rejected the request (HTTP 400): Invalid image file 1. Fix: Read the server message and correct the request."; s.Warnings[0] != want {
		t.Errorf("warning %q, want %q", s.Warnings[0], want)
	}
	// --fields id,ok left the error field off stdout, and error is a field --fields may name.
	if want := "2 more failed items are not listed here; this output leaves out each item's error field: " +
		"run with --json, or with error in --fields, to see them all."; s.Warnings[maxListedFailures] != want {
		t.Errorf("last warning %q", s.Warnings[maxListedFailures])
	}
	const shown = "2 more failed items are not listed here; each item's error field on stdout has its reason."
	for _, args := range [][]string{{"x"}, {"x", "--ndjson"}, {"x", "--fields", "id,error"}, {"x", "--fields", "all"}, {"x", "--json"}} {
		if got := runArgs(args, returning("x", res, nil)); !strings.Contains(got.stderr, shown) {
			t.Errorf("%q: stderr %q", args, got.stderr)
		}
	}
	for _, args := range [][]string{{"x", "-q"}, {"x", "--fields", "id"}} {
		if got := runArgs(args, returning("x", res, nil)); !strings.Contains(got.stderr, "this output leaves out each item's error field") {
			t.Errorf("%q: stderr %q", args, got.stderr)
		}
	}
	// --jq: what it keeps cannot be known, so it says where the reasons are.
	const full = "2 more failed items are not listed here; each item's error field in the command's full output (--json) has its reason."
	for _, args := range [][]string{{"x", "--jq", ".[].id"}, {"x", "--jq", "."}, {"x", "--fields", "error", "--jq", "."}} {
		if got := runArgs(args, returning("x", res, nil)); !strings.Contains(got.stderr, full) {
			t.Errorf("%q: stderr %q", args, got.stderr)
		}
	}
	// The same on a terminal-less human run: the reasons are on stderr.
	got = runArgs([]string{"x", "--fields", "id"}, returning("x", res, nil))
	if !strings.Contains(got.stderr, "Failed: f1.jpg: API: The API rejected the request (HTTP 400): Invalid image file 1.") ||
		strings.Contains(got.stderr, "Retry only") {
		t.Errorf("stderr %q", got.stderr)
	}
}

// cld upload does not declare the batch fields (id, ok, error), and its default table shows the
// error column: the overflow warning must say what is true for each output, and never advise
// --fields error, which upload refuses.
func TestUploadOverflowWarningIsTrue(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var files []string
	for i := range 12 {
		p := filepath.Join(dir, fmt.Sprintf("f%02d.jpg", i))
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		files = append(files, p)
	}
	var mu sync.Mutex
	n := 0
	respond := func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		n++
		k := n
		mu.Unlock()
		return jsonResponse(req, 400, fmt.Sprintf(`{"error":{"message":"Invalid image file %d"}}`, k)), nil
	}
	const (
		shown  = "2 more failed items are not listed here; each item's error field on stdout has its reason."
		hidden = "2 more failed items are not listed here; this output leaves out each item's error field: run with --json to see them all."
		full   = "2 more failed items are not listed here; each item's error field in the command's full output (--json) has its reason."
	)
	for _, c := range []struct {
		args []string
		want string
	}{
		{nil, shown},
		{[]string{"--json"}, shown},
		{[]string{"-q"}, hidden},
		{[]string{"--fields", "public_id"}, hidden},
		{[]string{"--jq", "."}, full},
	} {
		args := append(append([]string{"upload"}, files...), c.args...)
		got, _ := apiRun(map[string]string{"CLOUDINARY_URL": testCloudURL}, respond, args...)
		if got.code != 11 || !strings.Contains(got.stderr, c.want) {
			t.Errorf("%q: exit %d, stderr %q", c.args, got.code, got.stderr)
		}
		if c.args == nil && !strings.Contains(got.stdout, "ERROR") {
			t.Errorf("default table has no ERROR column: %q", got.stdout)
		}
	}
	// The advice holds: upload refuses --fields error.
	got, _ := apiRun(map[string]string{"CLOUDINARY_URL": testCloudURL}, respond, append(append([]string{"upload"}, files...), "--fields", "error")...)
	if got.code != 2 {
		t.Errorf("--fields error: exit %d", got.code)
	}
}

// Failures that share a code, message and fix are one line naming how many and the first IDs, so
// one failed chunk does not fill the list; the cap counts lines.
func TestFailureWarningsGrouped(t *testing.T) {
	t.Parallel()
	same := output.ItemError{Code: "RATE_LIMITED", Message: "The rate limit was hit.", Fix: "Wait 30 seconds, then run the same command.", HTTPStatus: 429}
	var items []output.ItemOutcome
	for i := range 100 {
		e := same
		items = append(items, output.ItemOutcome{ID: fmt.Sprintf("id%03d", i), Error: &e})
	}
	items = append(items, output.ItemOutcome{ID: "odd", Error: &output.ItemError{Code: "API", Message: "Bad."}})
	got := failureWarnings(items, overflowShown)
	want := []string{
		"Failed: 100 items (id000, id001, id002, ...): RATE_LIMITED: The rate limit was hit. Fix: Wait 30 seconds, then run the same command.",
		"Failed: odd: API: Bad.",
	}
	if !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	two := failureWarnings(items[:2], overflowShown)
	if !slices.Equal(two, []string{"Failed: 2 items (id000, id001): RATE_LIMITED: The rate limit was hit. Fix: Wait 30 seconds, then run the same command."}) {
		t.Errorf("%q", two)
	}
	// Twelve groups of two: ten lines, then the four items of the last two groups.
	items = nil
	for g := range 12 {
		for k := range 2 {
			items = append(items, output.ItemOutcome{ID: fmt.Sprintf("g%d-%d", g, k), Error: &output.ItemError{Code: "API", Message: fmt.Sprintf("Bad %d.", g)}})
		}
	}
	got = failureWarnings(items, overflowShown)
	if len(got) != maxListedFailures+1 || !strings.HasPrefix(got[maxListedFailures], "4 more failed items are not listed here; ") {
		t.Errorf("%q", got)
	}
}

// One retryable failure (a 5xx, a rate limit, the network) keeps the registry's retry fix.
func TestFailedItemsRetryableFix(t *testing.T) {
	t.Parallel()
	res := failedBatch(2, output.ItemError{Code: "API", Message: "Invalid.", Fix: "Correct it.", HTTPStatus: 400})
	res.Items[1].Error = &output.ItemError{Code: "API", Message: "The API failed (HTTP 502).", Fix: "Retry in a moment; the server failed.", HTTPStatus: 502}
	got := runArgs([]string{"x", "--json"}, returning("x", res, nil))
	s := failSummary(t, got.stderr)
	if s.Error.Fix != "Retry only the failed items listed." || len(s.Warnings) != 2 {
		t.Errorf("summary %+v", s)
	}
	// Different fixes and none retryable: the fix points at the warnings.
	res = failedBatch(2, output.ItemError{Code: "API", Message: "Invalid.", Fix: "Correct it.", HTTPStatus: 400})
	res.Items[1].Error = &output.ItemError{Code: "USAGE", Message: "f2.jpg is empty.", Fix: "Choose a file with content."}
	s = failSummary(t, runArgs([]string{"x", "--json"}, returning("x", res, nil)).stderr)
	if !strings.HasPrefix(s.Error.Fix, "Running the same command again is likely to fail the same way. Fix each failed item") {
		t.Errorf("fix %q", s.Error.Fix)
	}
}

// Timeouts and conditions expected to clear (408, 423, 425, 499) are retryable.
func TestFailedItemsTransientStatuses(t *testing.T) {
	t.Parallel()
	for _, status := range []int{408, 423, 425, 499} {
		res := failedBatch(1, output.ItemError{Code: "API", Message: "x.", Fix: "y.", HTTPStatus: status})
		if s := failSummary(t, runArgs([]string{"x", "--json"}, returning("x", res, nil)).stderr); s.Error.Fix != "Retry only the failed items listed." {
			t.Errorf("HTTP %d: fix %q", status, s.Error.Fix)
		}
	}
}

// A dry run says what a real run would do, never to retry.
func TestFailedItemsDryRunFix(t *testing.T) {
	t.Parallel()
	retry := failedBatch(1, output.ItemError{Code: "API", Message: "The API failed (HTTP 502).", Fix: "Retry in a moment; the server failed.", HTTPStatus: 502})
	retry.DryRun = true
	s := failSummary(t, runArgs([]string{"x", "--json"}, returning("x", retry, nil)).stderr)
	if want := "A real run would try every item; the failures listed in the warnings may be temporary."; s.Error.Fix != want {
		t.Errorf("retryable dry run: fix %q, want %q", s.Error.Fix, want)
	}
	bad := failedBatch(2, output.ItemError{Code: "USAGE", Message: "f.jpg is empty.", Fix: "Choose a file with content."})
	bad.DryRun = true
	s = failSummary(t, runArgs([]string{"x", "--json"}, returning("x", bad, nil)).stderr)
	if want := "A real run is likely to fail on these items the same way. Choose a file with content."; s.Error.Fix != want {
		t.Errorf("dry run: fix %q, want %q", s.Error.Fix, want)
	}
}

// A stopped batch lists the items that failed, and counts the items never sent in one warning,
// so a real failure is never pushed out of the listed ones.
func TestFailedItemsNotAttemptedCollapsed(t *testing.T) {
	t.Parallel()
	items := []output.ItemOutcome{{ID: "a", OK: true},
		{ID: "b", Error: &output.ItemError{Code: "RATE_LIMITED", Message: "Rate limited.", HTTPStatus: 429}}}
	for i := range 15 {
		items = append(items, output.ItemOutcome{ID: fmt.Sprintf("n%d", i),
			Error: &output.ItemError{Code: "RATE_LIMITED", Message: "Not attempted.", NotAttempted: true}})
	}
	items = append(items, output.ItemOutcome{ID: "z", Error: &output.ItemError{Code: "API", Message: "Bad.", HTTPStatus: 400}})
	res := output.Batch(items...)
	res.Stop = clierr.New(clierr.RateLimited, "Rate limited.")
	s := failSummary(t, runArgs([]string{"x", "--json"}, returning("x", res, nil)).stderr)
	want := []string{"Failed: b: RATE_LIMITED: Rate limited.", "Failed: z: API: Bad.", "15 items were not attempted: the run stopped first."}
	if !slices.Equal(s.Warnings, want) {
		t.Errorf("warnings %q, want %q", s.Warnings, want)
	}
}

// failureWarnings leaves out a fix the message already holds and lists only failed items.
func TestFailureWarnings(t *testing.T) {
	t.Parallel()
	items := []output.ItemOutcome{
		{ID: "ok", OK: true},
		{ID: "a", Error: &output.ItemError{Code: "NOT_FOUND", Message: "Gone. Check the name."}},
		{ID: "b", Error: &output.ItemError{Code: "API", Message: "Bad. Fix it now.", Fix: "Fix it now."}},
	}
	want := []string{"Failed: a: NOT_FOUND: Gone. Check the name.", "Failed: b: API: Bad. Fix it now."}
	if got := failureWarnings(items, overflowShown); !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	if got := failureWarnings(items[:1], overflowShown); got != nil {
		t.Errorf("no failures: %q", got)
	}
}

// cld upload of an empty file and a file the service rejects: --fields file leaves the error off
// stdout, but the summary names both reasons, gives no retry, and the item's own fix is kept.
func TestUploadFailureReasonsWithFields(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	empty, bad := filepath.Join(dir, "empty.jpg"), filepath.Join(dir, "bad.jpg")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bad, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, _ := apiRun(map[string]string{"CLOUDINARY_URL": testCloudURL}, func(req *http.Request) (*http.Response, error) {
		return jsonResponse(req, 400, `{"error":{"message":"Invalid image file"}}`), nil
	}, "upload", empty, bad, "--fields", "file", "--json")
	if got.code != 11 || strings.Contains(got.stdout, "error") {
		t.Fatalf("exit %d stdout %q stderr %q", got.code, got.stdout, got.stderr)
	}
	s := failSummary(t, got.stderr)
	if len(s.Tips) != 0 {
		t.Errorf("tips %q", s.Tips)
	}
	joined := strings.Join(s.Warnings, "\n")
	if !strings.Contains(joined, "USAGE: "+empty+" is empty.") || !strings.Contains(joined, "empty file") ||
		!strings.Contains(joined, "API: ") || !strings.Contains(joined, "Invalid image file") {
		t.Errorf("warnings %q", s.Warnings)
	}
	if strings.Contains(s.Error.Fix, "Retry") {
		t.Errorf("fix %q", s.Error.Fix)
	}
}

// search --fields tags asks for tags (with_field) and shows them; folder is offered asset_folder.
func TestSearchFieldsTags(t *testing.T) {
	t.Parallel()
	page := `{"total_count":1,"resources":[{"public_id":"a","asset_folder":"x","tags":["sale"]}]}`
	got, api := apiRun(map[string]string{"CLOUDINARY_URL": testCloudURL}, answering(200, page),
		"search", "cat", "--fields", "public_id,tags", "--json")
	if got.code != 0 || got.stdout != `[{"public_id":"a","tags":["sale"]}]`+"\n" {
		t.Fatalf("exit %d stdout %q stderr %q", got.code, got.stdout, got.stderr)
	}
	reqs := api.requests()
	if len(reqs) != 1 {
		t.Fatalf("%d requests", len(reqs))
	}
	body, _ := reqs[0].GetBody()
	var q map[string]any
	if err := json.NewDecoder(body).Decode(&q); err != nil {
		t.Fatal(err)
	}
	if wf, _ := q["with_field"].([]any); len(wf) != 1 || wf[0] != "tags" {
		t.Errorf("with_field %v", q["with_field"])
	}

	got, api = apiRun(map[string]string{"CLOUDINARY_URL": testCloudURL}, answering(200, page),
		"search", "cat", "--fields", "public_id,folder", "--json")
	s := failSummary(t, got.stderr)
	if got.code != 2 || len(api.requests()) != 0 || !strings.HasPrefix(s.Error.Fix, "Did you mean asset_folder?") {
		t.Errorf("exit %d, %d requests, fix %q", got.code, len(api.requests()), s.Error.Fix)
	}
}

// search --return-field context --fields public_id,context prints null when no asset has
// context, in every mode: the field --fields names is always on the records.
func TestSearchReturnFieldNamedByFields(t *testing.T) {
	t.Parallel()
	page := `{"total_count":1,"resources":[{"public_id":"a"}]}`
	for _, c := range []struct {
		mode []string
		want string
	}{
		{nil, "PUBLIC_ID  CONTEXT\na\n"},
		{[]string{"--json"}, `[{"public_id":"a","context":null}]` + "\n"},
		{[]string{"--ndjson"}, `{"public_id":"a","context":null}` + "\n"},
	} {
		args := append([]string{"search", "x", "--return-field", "context", "--fields", "public_id,context"}, c.mode...)
		got, _ := apiRun(map[string]string{"CLOUDINARY_URL": testCloudURL}, answering(200, page), args...)
		if got.code != 0 || got.stdout != c.want {
			t.Errorf("%q: exit %d stdout %q stderr %q", c.mode, got.code, got.stdout, got.stderr)
		}
	}
	// Not named by --fields and on no record: no key.
	got, _ := apiRun(map[string]string{"CLOUDINARY_URL": testCloudURL}, answering(200, page), "search", "x", "--return-field", "nosuch", "--json")
	if got.code != 0 || strings.Contains(got.stdout, "nosuch") {
		t.Errorf("nosuch: exit %d stdout %q", got.code, got.stdout)
	}
}
