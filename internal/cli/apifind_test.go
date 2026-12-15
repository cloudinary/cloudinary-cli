package cli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// `cld api find` runs with no credentials and no configuration, sends nothing, and prints its
// matches as records in every output mode.
func TestAPIFind(t *testing.T) {
	t.Parallel()
	// No credentials at all.
	table := runArgs([]string{"api", "find", "delete", "a", "folder", "-n", "3"})
	lines := strings.Split(strings.TrimSuffix(table.stdout, "\n"), "\n")
	if table.code != 0 || len(lines) != 4 || !strings.HasPrefix(lines[0], "COMMAND") ||
		!strings.Contains(lines[0], "MARKER") || !strings.Contains(lines[0], "SUMMARY") || strings.Contains(lines[0], "SCORE") ||
		!strings.HasPrefix(lines[1], "cld api folders destroy-folder ") || !strings.Contains(lines[1], "[destructive]") {
		t.Fatalf("table: %+v", table)
	}
	if !strings.Contains(table.stderr, `operations for "delete a folder"; showing 3.`) ||
		!strings.Contains(table.stderr, "cld api folders destroy-folder --help") {
		t.Errorf("table stderr: %q", table.stderr)
	}

	js := runArgs([]string{"api", "find", "rename an asset", "--json"})
	var recs []map[string]any
	if js.code != 0 || json.Unmarshal([]byte(js.stdout), &recs) != nil || len(recs) == 0 || len(recs) > 10 {
		t.Fatalf("json: %+v", js)
	}
	top := recs[0]
	for _, k := range []string{"group", "operation", "command", "summary", "destructive", "score", "marker"} {
		if _, ok := top[k]; !ok {
			t.Errorf("json record lacks %s: %v", k, top)
		}
	}
	if top["command"] != "cld api assets rename-asset" || top["destructive"] != false {
		t.Errorf("json top: %v", top)
	}
	summary := lastLine(js.stderr)
	if !strings.Contains(summary, `"ok":true`) ||
		!strings.Contains(summary, `"next_actions":[{"command":"cld api assets rename-asset --help","kind":"run"`) {
		t.Errorf("summary %q", summary)
	}

	ids := runArgs([]string{"api", "find", "upload", "preset", "-q", "-n", "2"})
	if ids.code != 0 || ids.stdout != "cld api upload-presets create-upload-preset\ncld api upload-presets delete-upload-preset\n" {
		t.Errorf("-q: %+v", ids)
	}
	nd := runArgs([]string{"api", "find", "usage", "--ndjson", "--fields", "command,score"})
	if nd.code != 0 || !strings.HasPrefix(nd.stdout, `{"command":"cld api usage get-usage","score":`) {
		t.Errorf("--ndjson --fields: %+v", nd)
	}
	jq := runArgs([]string{"api", "find", "usage", "--jq", ".[0].operation"})
	if jq.code != 0 || jq.stdout != "\"get-usage\"\n" {
		t.Errorf("--jq: %+v", jq)
	}

	// Credentials set: still no request.
	rc, api := offlineTest(nil)
	got := runWith(context.Background(), rc, []string{"api", "find", "usage", "--json"})
	if got.code != 0 || len(api.reqs) != 0 {
		t.Errorf("with credentials: exit %d, %d requests", got.code, len(api.reqs))
	}
	// --dry-run changes nothing: the same data.
	if dry := runArgs([]string{"api", "find", "usage", "--json", "--dry-run"}); dry.code != 0 ||
		dry.stdout != runArgs([]string{"api", "find", "usage", "--json"}).stdout {
		t.Errorf("--dry-run: %+v", dry)
	}
}

func TestAPIFindNoMatch(t *testing.T) {
	t.Parallel()
	table := runArgs([]string{"api", "find", "zzqx"})
	if table.code != 0 || table.stdout != "" || table.stderr != "No results.\nTip: Run cld api to list the groups, then cld api <group> for their operations.\n" ||
		!strings.Contains(table.stderr, "Run cld api to list the groups") {
		t.Errorf("table: %+v", table)
	}
	js := runArgs([]string{"api", "find", "zzqx", "--json"})
	if js.code != 0 || js.stdout != "[]\n" || !strings.Contains(lastLine(js.stderr), `"tips":["Run cld api to list the groups`) {
		t.Errorf("json: %+v", js)
	}
}

// No words, or -n out of range, is USAGE with a fix, also off a terminal and with --no-input.
func TestAPIFindUsage(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"api", "find"},
		{"api", "find", "--json", "--no-input"},
		{"api", "find", "the", "?", "--json"},
		{"api", "find", "usage", "-n", "0"},
		{"api", "find", "usage", "-n", "51"},
	} {
		got := runArgs(args)
		if got.code != clierr.ExitCode(clierr.Usage) || got.stdout != "" || !strings.Contains(got.stderr, "Pass") &&
			!strings.Contains(got.stderr, "cld api find rename asset") {
			t.Errorf("%q: %+v", args, got)
		}
	}
}

// `cld api find --help` shows its columns and examples; completion offers find under `cld api`.
func TestAPIFindHelpAndCompletion(t *testing.T) {
	t.Parallel()
	help := runArgs([]string{"api", "find", "--help"})
	for _, want := range []string{"Usage:\n  cld api find <words>... [flags]\n", "Columns: command, marker, summary\n",
		"-n, --max-results", "cld api find rename asset\n"} {
		if help.code != 0 || !strings.Contains(help.stdout, want) {
			t.Errorf("help lacks %q:\n%s", want, help.stdout)
		}
	}
	if a := completeArgs(t, "api", "fi"); !a.has("find") || a.desc["find"] == "" {
		t.Errorf("api fi: %q", a.raw)
	}
	if a := completeArgs(t, "api", "find", "--max"); !a.has("--max-results") {
		t.Errorf("api find --max: %q", a.raw)
	}
}
