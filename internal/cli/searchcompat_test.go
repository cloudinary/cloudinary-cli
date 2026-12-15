package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/apicmd"
)

// searchPage is one page of search results, with no cursor.
const searchPage = `{"total_count":1,"time":3,"resources":[{"public_id":"a","resource_type":"image","type":"upload","format":"jpg","bytes":10}]}`

// The old `--json FILE` saved the results; here --json is the global flag, so FILE would join
// the expression. For search and search_folders, --json followed by a word ending in .json (any
// case) is USAGE before any request, naming --save; any other word after --json is a normal
// search, and --json=true or the expression first get past a false alarm.
func TestSearchOldJSONFile(t *testing.T) {
	t.Parallel()
	for _, cmd := range []string{"search", "search_folders"} {
		for _, file := range []string{"out.json", "Results.JSON"} {
			got, api := apiRun(nil, noRequest(t), cmd, "tags:x", "--json", file)
			if got.code != 2 || got.stdout != "" || len(api.requests()) != 0 {
				t.Fatalf("%s --json %s: exit %d, %d requests, stdout %q", cmd, file, got.code, len(api.requests()), got.stdout)
			}
			sum := lastLine(got.stderr)
			var s struct {
				OK    bool `json:"ok"`
				Error struct{ Code, Message, Fix string }
			}
			if err := json.Unmarshal([]byte(sum), &s); err != nil || s.OK || s.Error.Code != "USAGE" ||
				!strings.Contains(s.Error.Message, "--json no longer takes a file") ||
				!strings.Contains(s.Error.Fix, "--save "+file) || !strings.Contains(s.Error.Fix, "--json=true") {
				t.Errorf("%s --json %s: summary %s", cmd, file, sum)
			}
			// Without --json being parsed as the output flag the message still prints as text.
			if !strings.Contains(got.stderr, "--save "+file) {
				t.Errorf("stderr %q", got.stderr)
			}
		}
		// Not a file name: a normal search with JSON on stdout.
		body := searchPage
		if cmd == "search_folders" {
			body = `{"total_count":1,"time":3,"folders":[{"path":"p","name":"p","created_at":"x","external_id":"e"}]}`
		}
		for _, args := range [][]string{
			{cmd, "--json", "tags:x"},
			{cmd, "--json=true", "x.json"},
			{cmd, "x.json", "--json"},
		} {
			got, api := apiRun(nil, answering(200, body), args...)
			if got.code != 0 || len(api.requests()) != 1 || !strings.HasPrefix(got.stdout, "[") {
				t.Errorf("%v: exit %d, %d requests, stdout %q, stderr %q", args, got.code, len(api.requests()), got.stdout, got.stderr)
			}
		}
	}
}

// --csv FILE still saves the results to a file, as in the old CLI.
func TestSearchCSVFileStillWorks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	out := filepath.Join(dir, "r.csv")
	got, _ := apiRun(nil, answering(200, searchPage), "search", "tags:x", "--csv", out)
	data, err := os.ReadFile(out)
	if got.code != 0 || err != nil || !strings.Contains(string(data), "public_id") || !strings.Contains(string(data), "a") {
		t.Errorf("exit %d, %v, file %q, stderr %q", got.code, err, data, got.stderr)
	}
}

// -sq is the old hidden --search-query: it prints the query and sends nothing. It is no longer
// read as -s q (which sent sort_by q). Both long spellings work, on search and search_folders,
// and none of them is in help.
func TestSearchQueryOldFlag(t *testing.T) {
	t.Parallel()
	for _, cmd := range []string{"search", "search_folders"} {
		for _, flag := range []string{"-sq", "--search-query", "--search_query"} {
			got, api := apiRun(nil, noRequest(t), cmd, "tags:x", flag, "-n", "5")
			if got.code != 0 || got.stdout != `{"expression":"tags:x","max_results":5}`+"\n" || len(api.requests()) != 0 {
				t.Errorf("%s %s: exit %d, stdout %q, stderr %q", cmd, flag, got.code, got.stdout, got.stderr)
			}
		}
		field := "public_id"
		if cmd == "search_folders" {
			field = "path"
		}
		for _, mode := range [][]string{{"-q"}, {"-0"}, {"--fields", field}} {
			got, api := apiRun(nil, noRequest(t), append([]string{cmd, "tags:x", "-sq"}, mode...)...)
			if got.code != 2 || got.stdout != "" || len(api.requests()) != 0 ||
				!strings.Contains(got.stderr, "-q, -0 and --fields have nothing to select") || strings.Contains(got.stderr, "completed") {
				t.Errorf("%s -sq %v: exit %d, stderr %q", cmd, mode, got.code, got.stderr)
			}
		}
		help := runArgs([]string{cmd, "--help"})
		if strings.Contains(help.stdout, "search-query") || strings.Contains(help.stdout, "-sq") {
			t.Errorf("%s help shows -sq:\n%s", cmd, help.stdout)
		}
	}
}

// The flag spellings that `cld api --help` and `cld learn` name in the cld api rule are real:
// each appears in an example command line here, and each example parses and runs (as a dry run,
// sending nothing). A spelling that does not parse, such as "--overwrite true" for a boolean
// flag, fails this test.
func TestAPIRuleSpellingsParse(t *testing.T) {
	t.Parallel()
	examples := [][]string{
		{"api", "upload", "upload", "--resource-type", "auto", "--file", "https://example.com/a.jpg", "--public-id", "X", "--overwrite", "--dry-run"},
		{"api", "assets", "rename-asset", "--resource-type", "image", "--from-public-id", "a", "--to-public-id", "b", "--overwrite", "--dry-run"},
		{"api", "upload-presets", "update-upload-preset", "--name", "p", "--overwrite", "--replace", "--dry-run"},
	}
	for _, args := range examples {
		got, api := apiRun(nil, noRequest(t), args...)
		if got.code != 0 || len(api.requests()) != 0 || !strings.Contains(got.stdout, `"overwrite"`) {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", args, got.code, got.stdout, got.stderr)
		}
	}
	var texts []string
	texts = append(texts, apicmd.RawRule)
	learned := runArgs([]string{"learn", "--json"})
	var guide struct {
		Rules []string `json:"rules"`
	}
	if err := json.Unmarshal([]byte(learned.stdout), &guide); err != nil {
		t.Fatal(err)
	}
	for _, r := range guide.Rules {
		if strings.HasPrefix(r, "cld api ") {
			texts = append(texts, r)
		}
	}
	if len(texts) < 3 {
		t.Fatalf("the cld api rules are missing: %q", texts)
	}
	// A flag spelling is the flag and, when the next word is a value (true, false or a
	// capitalised placeholder), that value.
	spelling := regexp.MustCompile(`--[a-z][a-z-]*(?: (?:true|false|[A-Z]+)\b)?`)
	all := make([]string, len(examples))
	for i, e := range examples {
		all[i] = strings.Join(e, " ")
	}
	joined := strings.Join(all, "\n")
	for _, text := range texts {
		for _, s := range spelling.FindAllString(text, -1) {
			if !strings.Contains(joined, s) {
				t.Errorf("%q names %q, which no example that parses uses", text, s)
			}
		}
	}
}
