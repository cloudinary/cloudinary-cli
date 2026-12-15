package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/learn"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// Tests of `cld learn` through the runner with the real command tree.

// learnRun runs args with no credentials, a home directory that does not exist and an API
// that fails the test if anything is sent.
func learnRun(t *testing.T, terminals int, args ...string) result {
	t.Helper()
	rc, _, _ := runctx.NewTest("", map[string]string{"HOME": "/nonexistent/home", "CLOUDINARY_HOME": "/nonexistent/home"})
	rc.HTTP = &fakeAPI{respond: noRequest(t)}
	rc.StdinIsTerminal, rc.StdoutIsTerminal, rc.StderrIsTerminal = terminals&1 != 0, terminals&2 != 0, terminals&4 != 0
	return runWith(context.Background(), rc, args)
}

// The guide needs no credentials, no home and no network, and keeps to its budget with the
// real tree: at most 160 lines, 8,000 bytes and 100 characters a line.
func TestLearnBudgetWithTheRealTree(t *testing.T) {
	t.Parallel()
	got := learnRun(t, 0, "learn")
	if got.code != 0 || got.stdout == "" {
		t.Fatalf("exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
	lines := strings.Split(strings.TrimSuffix(got.stdout, "\n"), "\n")
	if len(lines) > 160 || len(got.stdout) > 8000 {
		t.Errorf("guide is %d lines and %d bytes, want at most 160 and 8000", len(lines), len(got.stdout))
	}
	for i, l := range lines {
		if len(l) > 100 {
			t.Errorf("line %d is %d characters: %q", i+1, len(l), l)
		}
	}
	for _, c := range []string{"admin", "uploader", "api", "learn", "upload"} {
		// A COMMANDS line: the command, padding, then its summary.
		if n := len(regexp.MustCompile(`(?m)^  cld `+c+`  +[A-Z]`).FindAllString(got.stdout, -1)); n != 1 {
			t.Errorf("COMMANDS lists cld %s %d times, want once", c, n)
		}
	}
	t.Logf("guide with the real tree: %d lines, %d bytes", len(lines), len(got.stdout))
}

// --json is one object with the documented keys, in order.
func TestLearnJSON(t *testing.T) {
	t.Parallel()
	got := learnRun(t, 0, "learn", "--json")
	if got.code != 0 || strings.Count(got.stdout, "\n") != 1 || got.stderr != okLine {
		t.Fatalf("exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
	dec := json.NewDecoder(strings.NewReader(got.stdout))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		t.Fatalf("not an object: %q", got.stdout)
	}
	var keys []string
	for dec.More() {
		tok, _ := dec.Token()
		keys = append(keys, tok.(string))
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(keys, learn.Fields()) {
		t.Errorf("keys %q, want %q", keys, learn.Fields())
	}
	var doc struct {
		Commands []struct {
			Command string `json:"command"`
		} `json:"commands"`
		API struct {
			Operations, Groups int
		} `json:"api"`
	}
	if err := json.Unmarshal([]byte(got.stdout), &doc); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range doc.Commands {
		names = append(names, c.Command)
	}
	if !slices.Contains(names, "cld api") || slices.Contains(names, "cld debug") || doc.API.Operations == 0 || doc.API.Groups == 0 {
		t.Errorf("commands %q, api %+v", names, doc.API)
	}
}

// Every `cld <word>` the guide names, in its rules, command lines, examples, workflows and API
// pointers (the summaries are prose), is a command of the tree.
func TestLearnNamesOnlyRealCommands(t *testing.T) {
	t.Parallel()
	root := commandTree()
	got := learnRun(t, 0, "learn", "--json")
	var doc struct {
		Rules    []string `json:"rules"`
		Commands []struct {
			Command, Example string
		} `json:"commands"`
		Workflows []struct {
			Steps []string `json:"steps"`
		} `json:"workflows"`
		API struct {
			Discover []string `json:"discover"`
		} `json:"api"`
	}
	if err := json.Unmarshal([]byte(got.stdout), &doc); err != nil {
		t.Fatal(err)
	}
	text := slices.Concat(doc.Rules, doc.API.Discover)
	for _, c := range doc.Commands {
		text = append(text, c.Command, c.Example)
	}
	for _, w := range doc.Workflows {
		text = append(text, w.Steps...)
	}
	named := regexp.MustCompile(`\bcld ([a-z][a-z_-]*)`).FindAllStringSubmatch(strings.Join(text, "\n"), -1)
	if len(named) < 20 {
		t.Fatalf("only %d commands named", len(named))
	}
	for _, m := range named {
		if c, _, err := root.Find([]string{m[1]}); err != nil || c == root || c.Hidden {
			t.Errorf("the guide names cld %s, which is not a command", m[1])
		}
	}
}

// A command added to the tree appears in the guide, and is gone when it is not added.
func TestLearnFollowsTheTree(t *testing.T) {
	t.Parallel()
	added := returning("frobnicate", sampleObject(), nil)
	setExamples(added, "cld frobnicate")
	rc, _, _ := runctx.NewTest("", nil)
	with := runWith(context.Background(), rc, []string{"learn"}, added)
	without := runArgs([]string{"learn"})
	if with.code != 0 || !strings.Contains(with.stdout, "cld frobnicate      Test command frobnicate.  (cld frobnicate)") {
		t.Errorf("added command missing: %q", with.stdout)
	}
	if strings.Contains(without.stdout, "frobnicate") {
		t.Errorf("command not added, but in the guide")
	}
	if !strings.Contains(with.stderr, "Guide: 27 commands") || !strings.Contains(without.stderr, "Guide: 26 commands") {
		t.Errorf("outcomes %q, %q", with.stderr, without.stderr)
	}
}

// Stdout and stderr are the same in every terminal state.
func TestLearnSameOnEveryTerminal(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"learn"}, {"learn", "--json"}} {
		ref := learnRun(t, 0, args...)
		for mask := 1; mask < 8; mask++ {
			check(t, fmt.Sprintf("%q terminals %03b", args, mask), learnRun(t, mask, args...), ref)
		}
	}
}

// -q has no IDs to print: USAGE with a fix; so is an argument.
func TestLearnFailures(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"learn", "-q", "--json"}, {"learn", "extra", "--json"}} {
		got := learnRun(t, 0, args...)
		if got.code != 2 || got.stdout != "" {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", args, got.code, got.stdout, got.stderr)
			continue
		}
		if e := errorOf(t, got.stderr); e["code"] != "USAGE" || e["fix"] == "" {
			t.Errorf("%q: error %v", args, e)
		}
	}
}

func TestLearnHelpGolden(t *testing.T) {
	t.Parallel()
	want := readGolden(t, "help/learn.golden")
	for _, args := range [][]string{{"learn", "--help"}, {"learn", "-h"}, {"--help", "learn"}} {
		check(t, fmt.Sprintf("%q", args), runArgs(args), result{stdout: want})
	}
}
