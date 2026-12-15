package cli

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// readOnlyDryRunSummary is the summary line of a read-only command run with --dry-run --json;
// readOnlyDryRunText is its stderr without --json.
const (
	readOnlyDryRunSummary = `{"ok":true,"dry_run":true,"warnings":["` + runctx.ReadOnlyDryRunWarning + `"]}`
	readOnlyDryRunText    = "Dry run: Nothing sent.\nWarning: " + runctx.ReadOnlyDryRunWarning + "\n"
)

// A command that only reads, given --dry-run, sends nothing (noRequest fails the test on any
// request), exits 0, prints nothing on stdout in any output mode, and says in one warning that
// there is nothing to preview.
func TestReadOnlyDryRunSendsNothing(t *testing.T) {
	t.Parallel()
	commands := [][]string{
		{"ls"},
		{"ls", "products"},
		{"get", "sample"},
		{"search", "tags=shoe"},
		{"search", "-A", "-F", "tags=shoe"},
		{"search_folders", "name=x"},
		{"whoami"},
		{"notifications", "receive", "--batch-id", "cld-Zk3v0pQ7mX1cR8tYb2NwEA"},
		{"notifications", "receive", "--channel", "orders", "--follow", "--timeout", "1"},
		{"api", "usage", "get-usage"},
		{"api", "assets", "list-images", "--max-results", "2"},
		{"api", "search", "search-assets", "--expression", "tags=shoe"}, // a POST the description marks as a read
		{"admin", "ping"},
		{"admin", "resources", "max_results=2"},
		{"admin", "visual_search", "text=shoe"}, // a POST the method table marks as a read
	}
	for _, args := range commands {
		follow := slices.Contains(args, "--follow")
		for _, mode := range [][]string{{"--json"}, {"--ndjson"}, {"-q"}, {"--jq", "."}, {"-0"}, {}} {
			if follow && len(mode) > 0 && mode[0] == "--jq" {
				continue // --follow refuses --jq before anything else
			}
			got, api := apiRun(nil, noRequest(t), append(append(append([]string{}, args...), "--dry-run"), mode...)...)
			if got.code != 0 || got.stdout != "" || len(api.requests()) != 0 {
				t.Errorf("%q %q: exit %d, %d requests, stdout %q, stderr %q", args, mode, got.code, len(api.requests()), got.stdout, got.stderr)
				continue
			}
			want := readOnlyDryRunText
			if len(mode) > 0 && (mode[0] == "--json" || mode[0] == "--jq") {
				want = readOnlyDryRunSummary + "\n"
			}
			if got.stderr != want {
				t.Errorf("%q %q: stderr %q, want %q", args, mode, got.stderr, want)
			}
		}
	}
}

// With no credentials at all, a read-only dry run still succeeds: nothing would be sent.
func TestReadOnlyDryRunNeedsNoCredentials(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"ls"}, {"get", "sample"}, {"search", "x"}, {"whoami"}, {"api", "usage", "get-usage"}} {
		rc, _, _ := runctx.NewTest("", nil)
		api := &fakeAPI{respond: noRequest(t)}
		rc.HTTP = api
		got := runWith(context.Background(), rc, append(append([]string{}, args...), "--dry-run", "--json"))
		if got.code != 0 || got.stdout != "" || len(api.requests()) != 0 || lastSummaryLine(got.stderr) != readOnlyDryRunSummary {
			t.Errorf("%q: exit %d, %d requests, stdout %q, stderr %q", args, got.code, len(api.requests()), got.stdout, got.stderr)
		}
	}
}

// A read-only command still checks its flags first: a usage error is reported, not hidden by
// the dry run.
func TestReadOnlyDryRunChecksFlagsFirst(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"ls", "a", "b"},
		{"get", "sample", "--resource-type", "nope"},
		{"api", "assets", "list-images", "--max-results", "nope"},
	} {
		got, api := apiRun(nil, noRequest(t), append(append([]string{}, args...), "--dry-run", "--json")...)
		if got.code != 2 || len(api.requests()) != 0 {
			t.Errorf("%q: exit %d, %d requests, stderr %q", args, got.code, len(api.requests()), got.stderr)
		}
	}
}

// What does not only read keeps its dry run: a write prints the request it would send, and a
// command that reads and writes (search --save, notifications receive --ack, cld api's
// download to a file) keeps its own behaviour, not the read-only answer.
func TestDryRunOfWritesUnchanged(t *testing.T) {
	t.Parallel()
	got, api := apiRun(nil, noRequest(t), "api", "upload", "destroy-asset", "--resource-type", "image", "--public-id", "x", "--dry-run", "--json")
	if got.code != 0 || len(api.requests()) != 0 || !strings.Contains(got.stdout, `"method":"POST"`) || strings.Contains(got.stderr, runctx.ReadOnlyDryRunWarning) {
		t.Errorf("write: exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
	got, _ = apiRun(nil, nil, "search", "tags=shoe", "--save", t.TempDir()+"/out.json", "--dry-run", "--json")
	if strings.Contains(got.stderr, runctx.ReadOnlyDryRunWarning) {
		t.Errorf("search --save: the read-only answer, stderr %q", got.stderr)
	}
}
