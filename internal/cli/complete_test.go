package cli

import (
	"bytes"
	"context"
	"errors"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/api/ops"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/compat"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/completion"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/upload"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/urlcmd"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// The directives a completion answer ends with, checked against cobra's own constants below.
const (
	dirDefault = 0  // the shell's own file completion
	dirNoFile  = 4  // nothing more, no file completion
	dirDirs    = 16 // directories only
)

// The dummy address of the completion tests; its secret must never reach a stream.
const (
	compSecret = "COMPLETIONsecretVALUE01"
	compURL    = "cloudinary://123456789012345:" + compSecret + "@democloud"
)

// failingSender fails the test if a completion request sends anything.
type failingSender struct {
	t     *testing.T
	calls *atomic.Int64
}

func (s failingSender) Do(req *http.Request) (*http.Response, error) {
	s.calls.Add(1)
	s.t.Errorf("a completion request sent %s %s", req.Method, req.URL)
	return nil, errors.New("no network in completion")
}

// noStdin fails the test if a completion request reads stdin.
type noStdin struct{ t *testing.T }

func (r noStdin) Read([]byte) (int, error) {
	r.t.Error("a completion request read stdin")
	return 0, errors.New("no stdin in completion")
}

// compAnswer is one completion request's answer.
type compAnswer struct {
	names     []string          // the candidates, in order
	desc      map[string]string // each candidate's description, if any
	directive int
	raw       string
}

// completeWith runs `cld <request> words...` in process with env and home (empty: a home with no
// config), a sender that fails the test, and a stdin that fails the test when read. It checks
// what every completion request must do: exit 0, empty stderr, the protocol on stdout, and the
// dummy secret nowhere.
func completeWith(t *testing.T, request string, env map[string]string, home string, words ...string) compAnswer {
	t.Helper()
	if env == nil {
		env = map[string]string{"CLOUDINARY_URL": compURL}
	}
	rc, _, _ := runctx.NewTest("", env)
	var calls atomic.Int64
	rc.HTTP = failingSender{t: t, calls: &calls}
	rc.Stdin = noStdin{t: t}
	if home != "" {
		rc.HomeDir = home
	}
	got := runWith(context.Background(), rc, append([]string{request}, words...))
	name := request + " " + strings.Join(quoteAll(words), " ")
	if got.code != 0 || got.stderr != "" {
		t.Errorf("%s: exit %d, stderr %q; want exit 0 and nothing on stderr", name, got.code, got.stderr)
	}
	// Descriptions read as help shows them: pflag's back quotes are removed.
	if strings.Contains(got.stdout, "`") {
		t.Errorf("%s: a back quote in %q", name, got.stdout)
	}
	if strings.Contains(got.stdout, compSecret) {
		t.Errorf("%s: the secret reached stdout", name)
	}
	if calls.Load() != 0 {
		t.Errorf("%s: %d requests sent", name, calls.Load())
	}
	return parseAnswer(t, name, got.stdout)
}

// completeArgs is completeWith with __complete, the dummy address and an empty home.
func completeArgs(t *testing.T, words ...string) compAnswer {
	t.Helper()
	return completeWith(t, cobra.ShellCompRequestCmd, nil, "", words...)
}

func quoteAll(words []string) []string {
	out := make([]string, len(words))
	for i, w := range words {
		out[i] = strconv.Quote(w)
	}
	return out
}

// parseAnswer reads cobra's protocol: candidate lines, each optionally with a tab and a
// description, then the :<directive> line, and nothing after it.
func parseAnswer(t *testing.T, name, out string) compAnswer {
	t.Helper()
	a := compAnswer{desc: map[string]string{}, raw: out}
	if !strings.HasSuffix(out, "\n") {
		t.Fatalf("%s: stdout %q does not end with a newline", name, out)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	last := lines[len(lines)-1]
	d, err := strconv.Atoi(strings.TrimPrefix(last, ":"))
	if !strings.HasPrefix(last, ":") || err != nil {
		t.Fatalf("%s: last line %q is not a directive; stdout %q", name, last, out)
	}
	a.directive = d
	for _, l := range lines[:len(lines)-1] {
		if strings.HasPrefix(l, ":") || l == "" {
			t.Errorf("%s: stray line %q", name, l)
		}
		n, desc, _ := strings.Cut(l, "\t")
		a.names = append(a.names, n)
		a.desc[n] = desc
	}
	return a
}

func (a compAnswer) has(name string) bool { return slices.Contains(a.names, name) }

// The directive numbers this file uses are cobra's.
func TestCompletionDirectiveConstants(t *testing.T) {
	t.Parallel()
	if cobra.ShellCompDirectiveDefault != dirDefault || cobra.ShellCompDirectiveNoFileComp != dirNoFile ||
		cobra.ShellCompDirectiveFilterDirs != dirDirs {
		t.Errorf("cobra's directives are %d, %d, %d", cobra.ShellCompDirectiveDefault,
			cobra.ShellCompDirectiveNoFileComp, cobra.ShellCompDirectiveFilterDirs)
	}
}

// hiddenWords are the words of hidden commands and internals, never offered anywhere.
var hiddenWords = []string{"debug", noHelpName, "help", cobra.ShellCompRequestCmd, cobra.ShellCompNoDescRequestCmd}

// checkNoHidden fails if a has a hidden command or one of cmd's hidden flags.
func checkNoHidden(t *testing.T, name string, a compAnswer, cmd *cobra.Command) {
	t.Helper()
	for _, w := range hiddenWords {
		if a.has(w) {
			t.Errorf("%s: offers the hidden %q", name, w)
		}
	}
	if cmd == nil {
		return
	}
	cmd.Flags().VisitAll(func(f *pflag.Flag) {
		if f.Hidden && a.has("--"+f.Name) {
			t.Errorf("%s: offers the hidden flag --%s", name, f.Name)
		}
	})
	cmd.InheritedFlags().VisitAll(func(f *pflag.Flag) {
		if f.Hidden && a.has("--"+f.Name) {
			t.Errorf("%s: offers the hidden flag --%s", name, f.Name)
		}
	})
}

// prefixOf is the first two letters of name (all of it if shorter).
func prefixOf(name string) string { return name[:min(2, len(name))] }

// For every visible command, its first letters offer it with its summary; the hidden
// ones are never offered.
func TestCompleteCommandNames(t *testing.T) {
	t.Parallel()
	root := commandTree()
	visible := 0
	for _, c := range root.Commands() {
		if c.Hidden {
			continue
		}
		visible++
		a := completeArgs(t, prefixOf(c.Name()))
		if !a.has(c.Name()) || a.desc[c.Name()] != c.Short || a.directive != dirNoFile {
			t.Errorf("%s: %q", prefixOf(c.Name()), a.raw)
		}
		checkNoHidden(t, prefixOf(c.Name()), a, nil)
	}
	all := completeArgs(t, "")
	if len(all.names) != visible {
		t.Errorf("`cld <TAB>` offers %d commands, want the %d visible ones: %q", len(all.names), visible, all.names)
	}
	checkNoHidden(t, "<TAB>", all, nil)
	for _, w := range []string{"d", "de", "deb", "debug", "n", "no", "no-help", "_", "__", "__complete", "he", "help"} {
		checkNoHidden(t, w, completeArgs(t, w), nil)
	}
	// The API groups by their first letters, with their summaries.
	for _, g := range ops.Groups() {
		a := completeArgs(t, "api", prefixOf(g.Name))
		if !a.has(g.Name) || a.desc[g.Name] == "" {
			t.Errorf("api %s: %q", prefixOf(g.Name), a.raw)
		}
	}
}

// flagWords lists what `-` offers for cmd: every visible flag of cmd and the global flags, long
// and short, and none of the hidden ones.
func flagWords(cmd *cobra.Command) []string {
	var out []string
	add := func(f *pflag.Flag) {
		if f.Hidden {
			return
		}
		out = append(out, "--"+f.Name)
		if f.Shorthand != "" {
			out = append(out, "-"+f.Shorthand)
		}
	}
	cmd.InheritedFlags().VisitAll(add)
	cmd.NonInheritedFlags().VisitAll(add)
	// admin and uploader also take their old options, which are not flags of the tree.
	if isCompat(cmd.Name()) && cmd.Parent() == cmd.Root() {
		for _, o := range compat.DocumentedOptions(compat.Family(cmd.Name())) {
			out = append(out, o.Name)
		}
	}
	slices.Sort(out)
	return out
}

// checkFlags asks for `-` and for each visible long flag's first letters after cmd's words, and
// checks the flag is offered, with its description, and no hidden flag is.
func checkFlags(t *testing.T, cmd *cobra.Command, eachFlag bool) {
	t.Helper()
	words := pathArgs(cmd)
	all := completeArgs(t, append(slices.Clone(words), "-")...)
	got := slices.Sorted(slices.Values(all.names))
	if want := flagWords(cmd); !slices.Equal(got, want) {
		t.Errorf("%s -: %q, want %q", cmd.CommandPath(), got, want)
	}
	checkNoHidden(t, cmd.CommandPath()+" -", all, cmd)
	if !eachFlag {
		return
	}
	visit := func(f *pflag.Flag) {
		if f.Hidden {
			return
		}
		p := "--" + f.Name[:min(3, len(f.Name))]
		a := completeArgs(t, append(slices.Clone(words), p)...)
		// The description reads as help shows it: the value name without its back quotes.
		if _, usage := pflag.UnquoteUsage(f); !a.has("--"+f.Name) || a.desc["--"+f.Name] != usage {
			t.Errorf("%s %s: %q lacks --%s", cmd.CommandPath(), p, a.names, f.Name)
		}
		checkNoHidden(t, cmd.CommandPath()+" "+p, a, cmd)
	}
	cmd.InheritedFlags().VisitAll(visit)
	cmd.NonInheritedFlags().VisitAll(visit)
}

// Every visible flag of every command outside `api` is offered for its first letters, and the
// flags of a sample of 10 `api` operations; every operation's are checked by
// TestCompleteEveryAPIOperationFlag.
func TestCompleteFlags(t *testing.T) {
	t.Parallel()
	root := commandTree()
	checkFlags(t, root, true)
	var opsList []*cobra.Command
	for _, c := range root.Commands() {
		if c.Hidden {
			continue
		}
		if c.Name() == "api" {
			for _, g := range c.Commands() {
				opsList = append(opsList, g.Commands()...)
			}
			continue
		}
		checkFlags(t, c, true)
	}
	if len(opsList) != len(ops.Operations) {
		t.Fatalf("%d operation commands, want %d", len(opsList), len(ops.Operations))
	}
	seed := uint64(time.Now().UnixNano())
	t.Logf("sample seed %d", seed)
	r := rand.New(rand.NewPCG(seed, seed))
	r.Shuffle(len(opsList), func(i, j int) { opsList[i], opsList[j] = opsList[j], opsList[i] })
	for _, op := range opsList[:10] {
		checkFlags(t, op, true)
	}
}

// Every `api` operation offers all its visible flags and no hidden one. It runs one request per
// operation, so it is skipped under -short.
func TestCompleteEveryAPIOperationFlag(t *testing.T) {
	if testing.Short() {
		t.Skip("walks all 177 operations; skipped under -short")
	}
	t.Parallel()
	n := 0
	for _, g := range commandTree().Commands() {
		if g.Name() != "api" {
			continue
		}
		for _, grp := range g.Commands() {
			for _, op := range grp.Commands() {
				checkFlags(t, op, false)
				n++
			}
		}
	}
	if n != len(ops.Operations) {
		t.Errorf("walked %d operations, want %d", n, len(ops.Operations))
	}
}

// What each position offers.
func TestCompletePositions(t *testing.T) {
	t.Parallel()
	mapped := func(f compat.Family) []string {
		var out []string
		for _, m := range compat.Methods(f) {
			if m.Mapped {
				out = append(out, m.Name)
			}
		}
		return out
	}
	cases := []struct {
		words     []string
		want      []string // exactly these, in this order; nil: see some
		some      []string // at least these
		not       []string
		directive int
	}{
		{words: []string{"up"}, want: []string{"upload", "upload_dir", "uploader"}, directive: dirNoFile},
		{words: []string{"api", ""}, some: []string{"assets", "usage"}, directive: dirNoFile},
		{words: []string{"api", "ass"}, want: []string{"asset-metadata", "asset-relations", "assets"}, directive: dirNoFile},
		{words: []string{"api", "assets", "list-"}, some: []string{"list-images", "list-raw-files"}, directive: dirNoFile},
		{words: []string{"api", "assets", "list-images", "--dir"}, want: []string{"--direction"}, directive: dirNoFile},
		{words: []string{"api", "assets", "list-images", "--direction", ""}, want: []string{"asc", "desc"}, directive: dirNoFile},
		{words: []string{"api", "assets", "list-images", "--direction="}, want: []string{"asc", "desc"}, directive: dirNoFile},
		{words: []string{"api", "assets", "list-images", "--prefix", ""}, directive: dirNoFile},
		{words: []string{"api", "nope", ""}, directive: dirNoFile},
		{words: []string{"admin", ""}, want: mapped(compat.Admin), directive: dirNoFile},
		{words: []string{"uploader", ""}, want: mapped(compat.Uploader), directive: dirNoFile},
		{words: []string{"admin", "ping", ""}, directive: dirNoFile},
		{words: []string{"uploader", "upload", ""}, directive: dirDefault},
		{words: []string{"tag", ""}, want: []string{"add", "rm"}, directive: dirNoFile},
		{words: []string{"tag", "a"}, want: []string{"add"}, directive: dirNoFile},
		{words: []string{"tag", "add", ""}, directive: dirNoFile},
		{words: []string{"tag", "add", "sale", ""}, directive: dirNoFile},
		{words: []string{"completion", ""}, want: completion.Shells(), directive: dirNoFile},
		{words: []string{"completion", "f"}, want: []string{"fish"}, directive: dirNoFile},
		{words: []string{"completion", "bash", ""}, directive: dirNoFile},
		// Fixed value sets, each command's own.
		{words: []string{"upload", "--resource-type", ""}, want: upload.ResourceTypes, directive: dirNoFile},
		{words: []string{"upload", "--resource-type", "v"}, want: []string{"video"}, directive: dirNoFile},
		{words: []string{"upload", "--resource-type=i"}, want: []string{"image"}, directive: dirNoFile},
		{words: []string{"upload", "--type", ""}, want: upload.Types, directive: dirNoFile},
		{words: []string{"ls", "--resource-type", ""}, want: []string{"image", "video", "raw"}, directive: dirNoFile},
		{words: []string{"get", "x", "--type", ""}, want: urlcmd.Types, directive: dirNoFile},
		{words: []string{"rm", "--resource-type", ""}, want: []string{"image", "video", "raw"}, directive: dirNoFile},
		{words: []string{"mv", "a", "b", "--to-type", "pri"}, want: []string{"private"}, directive: dirNoFile},
		{words: []string{"url", "x", "--resource-type", ""}, want: urlcmd.ResourceTypes, directive: dirNoFile},
		{words: []string{"url", "x", "--resource_type", ""}, want: urlcmd.ResourceTypes, directive: dirNoFile},
		{words: []string{"url", "x", "-t", "up"}, want: []string{"upload"}, directive: dirNoFile},
		{words: []string{"download", "x", "--resource-type", ""}, want: []string{"image", "video", "raw"}, directive: dirNoFile},
		{words: []string{"sync", "a", "b", "--status", ""}, want: []string{"all", "active", "pending"}, directive: dirNoFile},
		{words: []string{"sync", "a", "b", "-st", ""}, want: []string{"all", "active", "pending"}, directive: dirNoFile},
		{words: []string{"sync", "a", "b", "-fm", ""}, want: []string{"fixed", "dynamic"}, directive: dirNoFile},
		{words: []string{"sync", "a", "b", "--folder-mode", "d"}, want: []string{"dynamic"}, directive: dirNoFile},
		{words: []string{"upload_dir", "--folder-mode", ""}, want: []string{"fixed", "dynamic"}, directive: dirNoFile},
		{words: []string{"clone", "t", "--copy-field", ""}, want: []string{"tags", "context"}, directive: dirNoFile},
		{words: []string{"clone", "t", "-fi", ""}, want: []string{"tags", "context"}, directive: dirNoFile},
		{words: []string{"config", "--lock-timeout", ""}, directive: dirNoFile},
		{words: []string{"--fields", ""}, directive: dirNoFile},
		{words: []string{"--timeout", ""}, directive: dirNoFile},
		// Local paths: the shell's own completion.
		{words: []string{"upload", ""}, directive: dirDefault},
		{words: []string{"upload", "a.jpg", ""}, directive: dirDefault},
		{words: []string{"upload_dir", ""}, directive: dirDirs},
		{words: []string{"upload_dir", "images", ""}, directive: dirNoFile},
		{words: []string{"sync", ""}, directive: dirDirs},
		{words: []string{"sync", "images", ""}, directive: dirNoFile},
		{words: []string{"download", "x", "--to", ""}, directive: dirDefault},
		{words: []string{"search", "--save", ""}, directive: dirDefault},
		{words: []string{"search", "--csv", ""}, directive: dirDefault},
		{words: []string{"search_folders", "--csv", ""}, directive: dirDefault},
		{words: []string{"migrate", ""}, directive: dirNoFile},
		{words: []string{"migrate", "legacy", ""}, directive: dirDefault},
		{words: []string{"migrate", "legacy", "urls.txt", ""}, directive: dirNoFile},
		// Names in the cloud: nothing, and no request.
		{words: []string{"rm", ""}, directive: dirNoFile},
		{words: []string{"get", ""}, directive: dirNoFile},
		{words: []string{"ls", ""}, directive: dirNoFile},
		{words: []string{"ls", "--tag", ""}, directive: dirNoFile},
		{words: []string{"ls", "--prefix", ""}, directive: dirNoFile},
		{words: []string{"url", ""}, directive: dirNoFile},
		{words: []string{"url", "sample", ""}, directive: dirNoFile},
		{words: []string{"mv", "a", ""}, directive: dirNoFile},
		{words: []string{"mv", "a", "--folder", ""}, directive: dirNoFile},
		{words: []string{"upload", "--folder", ""}, directive: dirNoFile},
		{words: []string{"upload", "--public-id", ""}, directive: dirNoFile},
		{words: []string{"upload", "--tag", ""}, directive: dirNoFile},
		{words: []string{"regen_derived", ""}, directive: dirNoFile},
		{words: []string{"search", ""}, directive: dirNoFile},
		{words: []string{"upload_dir", "-t", ""}, directive: dirNoFile},
		{words: []string{"config", "-url", ""}, directive: dirNoFile},
		{words: []string{"config", "--from-url", ""}, directive: dirNoFile},
		{words: []string{"-c", ""}, directive: dirNoFile},
		{words: []string{"--config", ""}, directive: dirNoFile},
		{words: []string{"--config="}, directive: dirNoFile},
		// The words as typed under a command with old flags.
		{words: []string{"config", "-"}, some: []string{"--ls", "--show", "-s", "--rm", "--default", "-d", "--from-url"},
			not: []string{"--from_url"}, directive: dirNoFile},
		{words: []string{"sync", "a", "b", "--"}, some: []string{"--push", "--pull", "--status", "--keep-unique"},
			not: []string{"--folder-mode", "--folder_mode", "--keep_unique", "--include_hidden"}, directive: dirNoFile},
		{words: []string{"upload_dir", "-"}, some: []string{"--folder", "-f", "--glob-pattern", "-o"},
			not: []string{"--folder-mode", "--glob_pattern", "--optional_parameter"}, directive: dirNoFile},
		{words: []string{"sync", "a", "b", "-o", "k", "v", "--pu"}, want: []string{"--pull", "--push"}, directive: dirNoFile},
		{words: []string{"url", "x", "-rt", ""}, want: urlcmd.ResourceTypes, directive: dirNoFile},
		{words: []string{"search", "--max"}, want: []string{"--max-wait", "--max-results"}, directive: dirNoFile},
		// Hidden commands and flags.
		{words: []string{"--al"}, directive: dirNoFile},
		{words: []string{"debug", ""}, directive: dirNoFile},
		{words: []string{"debug", "contract", "--"}, directive: dirNoFile},
	}
	for _, c := range cases {
		name := strings.Join(quoteAll(c.words), " ")
		a := completeArgs(t, c.words...)
		switch {
		case c.want != nil && !slices.Equal(a.names, c.want):
			t.Errorf("%s: %q, want %q", name, a.names, c.want)
		case c.want == nil && c.some == nil && len(a.names) > 0:
			t.Errorf("%s: %q, want nothing", name, a.names)
		}
		for _, s := range c.some {
			if !a.has(s) {
				t.Errorf("%s: %q lacks %q", name, a.names, s)
			}
		}
		for _, s := range c.not {
			if a.has(s) {
				t.Errorf("%s: offers %q", name, s)
			}
		}
		if a.directive != c.directive {
			t.Errorf("%s: directive %d, want %d", name, a.directive, c.directive)
		}
		checkNoHidden(t, name, a, nil)
	}
}

// A command line the CLI would reject gets no candidates, exit 0 and an empty stderr, as cobra
// would otherwise write its error to the process's stderr.
func TestCompleteRejectedLines(t *testing.T) {
	t.Parallel()
	for _, words := range [][]string{
		{"nope", ""}, {"upload", "--nope", "x", ""}, {"upload", "--nope", ""},
		{"upload", "--nope="}, {"--timeout", "abc", "up"}, {"errors", "-x", ""}, {"errors", "extra", ""},
		{"debug", "contract", ""}, {noHelpName, ""}, {noHelpName, "--x", ""}, {cobra.ShellCompRequestCmd, ""},
		{"sync", "a", "b", "-o", "k"}, {"-C"}, {"api", "assets", "list-images", "--nope", "x", ""},
		{"--json=maybe", "up"}, {"\x00", ""}, {"", ""}, {"--", "up"}, {"nope", "--"},
		// Words a run rejects outright: nothing fits after them.
		{"--", ""}, {"--version", ""}, {"--version", "up"}, {"api", "uploads", "upload", "--"},
		{"api", "nope", "--"}, {"api", "assets", "nope", "-"}, {"debug", "nope", "--"},
	} {
		a := completeArgs(t, words...)
		name := strings.Join(quoteAll(words), " ")
		checkNoHidden(t, name, a, nil)
		if words[0] == "--json=maybe" {
			continue // only that nothing leaks; cobra may offer what it likes
		}
		if len(a.names) != 0 {
			t.Errorf("%s: %q, want nothing", name, a.names)
		}
	}
}

// --json, --quiet, --dry-run, --no-input and the rest among the words change nothing: no
// summary line, the same candidates; and CI=true changes nothing either.
func TestCompleteIgnoresRunFlags(t *testing.T) {
	t.Parallel()
	want := completeArgs(t, "upload", "--resource-type", "").raw
	for _, flags := range [][]string{{"--json"}, {"--quiet"}, {"--dry-run"}, {"--no-input"}, {"--yes"},
		{"--jq", "."}, {"--fields", "a"}, {"-q"}, {"--ndjson"}, {"--json", "--no-input", "--dry-run", "--quiet"}} {
		before := completeArgs(t, append(slices.Clone(flags), "upload", "--resource-type", "")...)
		after := completeArgs(t, append([]string{"upload"}, append(slices.Clone(flags), "--resource-type", "")...)...)
		if before.raw != want || after.raw != want {
			t.Errorf("%q: %q and %q, want %q", flags, before.raw, after.raw, want)
		}
	}
	ci := completeWith(t, cobra.ShellCompRequestCmd, map[string]string{"CI": "true", "CLOUDINARY_URL": compURL}, "", "upload", "--resource-type", "")
	if ci.raw != want {
		t.Errorf("CI=true: %q", ci.raw)
	}
	// The secret given with -c is masked and never offered.
	c := completeArgs(t, "-c", compURL, "up")
	if !c.has("upload") {
		t.Errorf("-c <address> up: %q", c.raw)
	}
}

// __completeNoDesc gives the same candidates without descriptions.
func TestCompleteNoDescriptions(t *testing.T) {
	t.Parallel()
	for _, words := range [][]string{{"up"}, {""}, {"api", ""}, {"upload", "--"}, {"api", "assets", "list-images", "--"}} {
		with := completeArgs(t, words...)
		without := completeWith(t, cobra.ShellCompNoDescRequestCmd, nil, "", words...)
		if strings.Contains(without.raw, "\t") || !slices.Equal(with.names, without.names) || with.directive != without.directive {
			t.Errorf("%q: %q, with descriptions %q", words, without.raw, with.raw)
		}
	}
}

// writeConfig writes the old config file and its lock file into a new home and returns the home.
func writeConfig(t *testing.T, content string) string {
	t.Helper()
	home := t.TempDir()
	dir := filepath.Join(home, ".cloudinary-cli")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []struct{ name, data string }{{"config.json", content}, {"config.json.lock", ""}} {
		p := filepath.Join(dir, f.name)
		if err := os.WriteFile(p, []byte(f.data), 0o600); err != nil {
			t.Fatal(err)
		}
		old := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

// snapshot lists every file under home with its bytes and modification time.
func snapshot(t *testing.T, home string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(home, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// Lstat, not d.Info(): on Windows a listing reports an entry's times as its parent's
		// index holds them, which NTFS brings up to date lazily, so the same untouched
		// directory can list two different times.
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		data := ""
		if !d.IsDir() {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			data = string(b)
		}
		out[p] = info.ModTime().UTC().Format(time.RFC3339Nano) + " " + info.Mode().String() + " " + data
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// The saved configuration names: real names only (not __default__ or another reserved key, not
// an entry whose value is not a string, never an address or a token), read without changing the
// file or its lock file.
func TestCompleteSavedNames(t *testing.T) {
	t.Parallel()
	const oauth = "cloudinary://@browsercloud?oauth_token=OAUTHtokenVALUE12345&refresh_token=REFRESHtokenVALUE123"
	home := writeConfig(t, `{"prod": "`+compURL+`", "browser": "`+oauth+`", "__default__": "prod", "__x__": "cloudinary://1:RESERVEDsecret@r", "num": 5}`)
	before := snapshot(t, home)
	env := map[string]string{"CLOUDINARY_URL": compURL}
	names := []string{"browser", "prod"}
	for _, c := range []struct {
		words []string
		want  []string
	}{
		{[]string{"--profile", ""}, names},
		{[]string{"--profile", "p"}, []string{"prod"}},
		{[]string{"--profile=b"}, []string{"browser"}},
		{[]string{"-C", ""}, names},
		{[]string{"--json", "-C", ""}, names},
		{[]string{"--config_saved", ""}, names},
		{[]string{"--config_saved=p"}, []string{"prod"}},
		{[]string{"config", "-s", ""}, names},
		{[]string{"config", "--show", "b"}, []string{"browser"}},
		{[]string{"config", "-rm", ""}, names},
		{[]string{"config", "--rm", ""}, names},
		{[]string{"config", "-d", ""}, names},
		{[]string{"clone", ""}, names},
		{[]string{"clone", "staging", ""}, nil},
		{[]string{"ls", "--profile", ""}, names},
		{[]string{"-C", "prod", "up"}, []string{"upload", "upload_dir", "uploader"}},
		{[]string{"-C", "prod", "--profile", ""}, names},
	} {
		for range 2 { // twice: nothing is cached or written between requests
			a := completeWith(t, cobra.ShellCompRequestCmd, env, home, c.words...)
			if !slices.Equal(a.names, c.want) || a.directive != dirNoFile {
				t.Errorf("%q: %q, want %q", c.words, a.raw, c.want)
			}
			for _, leak := range []string{"://", "OAUTH", "REFRESH", "RESERVED", "__", "num", "democloud"} {
				if strings.Contains(a.raw, leak) {
					t.Errorf("%q: %q has %q", c.words, a.raw, leak)
				}
			}
		}
	}
	if after := snapshot(t, home); !mapsEqual(before, after) {
		t.Errorf("the home changed:\nbefore %v\nafter  %v", before, after)
	}
	// A missing, malformed or unreadable file gives no names and no error.
	for _, content := range []string{"", "{", "[1,2]", `{"a": `, "null"} {
		h := writeConfig(t, content)
		a := completeWith(t, cobra.ShellCompRequestCmd, env, h, "--profile", "")
		if len(a.names) != 0 || a.directive != dirNoFile {
			t.Errorf("config %q: %q", content, a.raw)
		}
	}
	if a := completeWith(t, cobra.ShellCompRequestCmd, env, filepath.Join(t.TempDir(), "absent"), "-C", ""); len(a.names) != 0 {
		t.Errorf("no config: %q", a.raw)
	}
	unreadable := writeConfig(t, `{"prod": "x"}`)
	p := filepath.Join(unreadable, ".cloudinary-cli", "config.json")
	if err := os.Chmod(p, 0); err == nil {
		defer func() { _ = os.Chmod(p, 0o600) }()
		if _, err := os.ReadFile(p); err != nil { // not as root, which reads anyway
			if a := completeWith(t, cobra.ShellCompRequestCmd, env, unreadable, "--profile", ""); len(a.names) != 0 {
				t.Errorf("unreadable config: %q", a.raw)
			}
		}
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// A batch of completion requests reaches no credentials and no network (the sender fails the
// test if called), reads no stdin, and leaves the config file and its lock file as they were.
func TestCompleteNeverReachesCredentialsOrNetwork(t *testing.T) {
	t.Parallel()
	home := writeConfig(t, `{"prod": "`+compURL+`", "__default__": "prod"}`)
	before := snapshot(t, home)
	env := map[string]string{"CLOUDINARY_URL": compURL, "CLOUDINARY_API_SECRET": compSecret,
		"CLOUDINARY_ACCOUNT_URL": "account://key:" + compSecret + "@acct"}
	batch := [][]string{
		{""}, {"up"}, {"whoami", ""}, {"whoami", "--"}, {"ls", ""}, {"ls", "--json", ""}, {"rm", "x", "--yes", ""},
		{"upload", "a.jpg", "--resource-type", ""}, {"api", ""}, {"api", "assets", ""},
		{"api", "assets", "list-images", "--"}, {"api", "usage", "get-usage", "--json", ""},
		{"admin", ""}, {"admin", "ping", ""}, {"uploader", "upload", ""}, {"config", "-ls", ""},
		{"config", "-s", ""}, {"config", "-n", "x", compURL, ""}, {"clone", ""}, {"--profile", ""},
		{"-C", "prod", "whoami", ""}, {"-c", compURL, "ls", ""}, {"sync", "a", "b", "--push", ""},
		{"search", "-A", ""}, {"learn", ""}, {"errors", ""}, {"completion", ""}, {"--version", ""},
		{"--help", ""}, {"migrate", "m", ""},
	}
	for _, words := range batch {
		completeWith(t, cobra.ShellCompRequestCmd, env, home, words...)
		completeWith(t, cobra.ShellCompNoDescRequestCmd, env, home, words...)
	}
	if after := snapshot(t, home); !mapsEqual(before, after) {
		t.Errorf("the home changed:\nbefore %v\nafter  %v", before, after)
	}
}

// The context a completion request's tree runs in is sealed: its credentials and client fail at
// once (runctx.Seal), so nothing on the path can reach them.
func TestCompletionContextIsSealed(t *testing.T) {
	t.Parallel()
	rc := &runctx.Context{}
	rc.Seal(errCompletionSealed)
	if _, err := rc.Credentials(); !errors.Is(err, errCompletionSealed) {
		t.Errorf("Credentials: %v", err)
	}
	if _, err := rc.Client(); !errors.Is(err, errCompletionSealed) {
		t.Errorf("Client: %v", err)
	}
}

// __complete is a request only as the first argument: as a command's argument it is that
// argument, and after a global flag it is an unknown command (run_test.go). Normal runs are
// unchanged: the goldens and contract tests check every command's output.
func TestCompleteWordAsAnArgument(t *testing.T) {
	t.Parallel()
	rc, _, _ := runctx.NewTest("", map[string]string{"CLOUDINARY_URL": compURL})
	got := runWith(context.Background(), rc, []string{"url", cobra.ShellCompRequestCmd})
	if got.code != 0 || got.stdout != "https://res.cloudinary.com/democloud/image/upload/__complete\n" {
		t.Errorf("url __complete: %+v", got)
	}
	rc, _, _ = runctx.NewTest("", nil)
	got = runWith(context.Background(), rc, []string{"ls", cobra.ShellCompRequestCmd, "--json"})
	if got.code == 0 || strings.Contains(got.stderr, "unknown command") || !strings.Contains(got.stderr, `"code":"AUTH_MISSING"`) {
		t.Errorf("ls __complete: %+v", got)
	}
}

// `cld completion <shell>` prints the script cobra generates from the real root, naming cld and
// no path, as text and as {shell, script}; no shell or another is USAGE naming the four.
func TestCompletionCommand(t *testing.T) {
	t.Parallel()
	markers := map[string]string{
		"bash": "# bash completion V2 for cld", "zsh": "#compdef cld",
		"fish": "# fish completion for cld", "powershell": "Register-ArgumentCompleter -CommandName 'cld'",
	}
	for _, shell := range completion.Shells() {
		got := runArgs([]string{"completion", shell})
		if got.code != 0 || got.stderr != "" || !strings.Contains(got.stdout, markers[shell]) ||
			!strings.Contains(got.stdout, "__complete") {
			t.Errorf("completion %s: exit %d, stderr %q, %d bytes", shell, got.code, got.stderr, len(got.stdout))
		}
		if wd, err := os.Getwd(); err == nil && strings.Contains(got.stdout, wd) {
			t.Errorf("completion %s embeds a path", shell)
		}
		j := runArgs([]string{"completion", shell, "--json"})
		if j.code != 0 || !strings.HasPrefix(j.stdout, `{"shell":"`+shell+`","script":"`) || j.stderr != okLine {
			t.Errorf("completion %s --json: %.80q, %q", shell, j.stdout, j.stderr)
		}
	}
	for _, args := range [][]string{{"completion"}, {"completion", "tcsh"}, {"completion", "bash", "zsh"}} {
		got := runArgs(append(args, "--json"))
		if got.code != 2 || got.stdout != "" || !strings.Contains(got.stderr, `"code":"USAGE"`) ||
			!strings.Contains(got.stderr, "bash, zsh, fish, powershell") {
			t.Errorf("%q: %+v", args, got)
		}
	}
	// The scripts are the same on every run: generated from the tree, not the environment.
	if a, b := runArgs([]string{"completion", "bash"}), runArgs([]string{"completion", "bash"}); !bytes.Equal([]byte(a.stdout), []byte(b.stdout)) {
		t.Error("two runs gave different scripts")
	}
}

// The value tables name real flags of real commands, so none goes stale.
func TestCompletionTablesNameRealFlags(t *testing.T) {
	t.Parallel()
	root := commandTree()
	find := func(name string) *cobra.Command {
		for _, c := range root.Commands() {
			if c.Name() == name {
				return c
			}
		}
		t.Fatalf("no command %q", name)
		return nil
	}
	for cmd, flags := range fixedValues() {
		for flag, values := range flags {
			if find(cmd).Flags().Lookup(flag) == nil || len(values) == 0 {
				t.Errorf("fixedValues: %s --%s", cmd, flag)
			}
		}
	}
	for cmd, flags := range pathFlags() {
		for flag := range flags {
			if find(cmd).Flags().Lookup(flag) == nil {
				t.Errorf("pathFlags: %s --%s", cmd, flag)
			}
		}
	}
	for _, flag := range savedNameFlags {
		if find(configName).Flags().Lookup(flag) == nil {
			t.Errorf("savedNameFlags: --%s", flag)
		}
	}
}

// admin and uploader: their old options are offered for "-" with the global flags, --save
// completes a file, the other old options' values nothing, and the method name first.
func TestCompleteCompatOldOptions(t *testing.T) {
	t.Parallel()
	cases := []struct {
		words     []string
		want      []string
		directive int
	}{
		{[]string{"admin", "--s"}, []string{"--save"}, dirNoFile},
		{[]string{"uploader", "--s"}, []string{"--save"}, dirNoFile},
		{[]string{"admin", "resources", "--save", ""}, nil, dirDefault},
		{[]string{"uploader", "upload", "a.jpg", "--save", ""}, nil, dirDefault},
		{[]string{"admin", "resources", "--save=out"}, nil, dirDefault},
		{[]string{"admin", "resources", "-o", ""}, nil, dirNoFile},
		{[]string{"admin", "resources", "-o", "type", ""}, nil, dirNoFile},
		{[]string{"admin", "resources", "-o", "type", "upload", ""}, nil, dirNoFile},
		{[]string{"admin", "-A", "-ff", ""}, nil, dirNoFile},
		{[]string{"admin", "-A", "-ff", "public_id", "ping"}, []string{"ping"}, dirNoFile},
		{[]string{"admin", "--profile=pr"}, nil, dirNoFile},
		{[]string{"admin", "-l"}, []string{"-ls"}, dirNoFile},
		{[]string{"uploader", "-A"}, nil, dirNoFile}, // -A is admin's only
		{[]string{"admin", "--", "-"}, nil, dirNoFile},
		{[]string{"admin", "ping", ""}, nil, dirNoFile},
		{[]string{"uploader", "upload", ""}, nil, dirDefault},
		{[]string{"admin", "--json", "-q", "--res"}, nil, dirNoFile},
		{[]string{"admin", "--profile", "x", "-d"}, []string{"-d"}, dirNoFile},
		{[]string{"admin", "--timeout", ""}, nil, dirNoFile},
	}
	for _, c := range cases {
		a := completeArgs(t, c.words...)
		if !slices.Equal(a.names, c.want) || a.directive != c.directive {
			t.Errorf("%q: %q, want %q and :%d", c.words, a.raw, c.want, c.directive)
		}
	}
	// The old options carry their help descriptions; __completeNoDesc drops them.
	a := completeArgs(t, "admin", "-")
	for _, o := range compat.DocumentedOptions(compat.Admin) {
		if a.desc[o.Name] != o.Usage {
			t.Errorf("admin -: %s has %q, want %q", o.Name, a.desc[o.Name], o.Usage)
		}
	}
	if a.desc["--json"] == "" || !a.has("-q") {
		t.Errorf("admin -: no global flags: %q", a.names)
	}
	if nd := completeWith(t, cobra.ShellCompNoDescRequestCmd, nil, "", "admin", "--s"); nd.raw != "--save\n:4\n" {
		t.Errorf("__completeNoDesc admin --s: %q", nd.raw)
	}
	// --profile after admin offers the saved names.
	home := writeConfig(t, `{"prod": "`+compURL+`"}`)
	if p := completeWith(t, cobra.ShellCompRequestCmd, map[string]string{}, home, "admin", "--profile", ""); !slices.Equal(p.names, []string{"prod"}) {
		t.Errorf("admin --profile: %q", p.raw)
	}
}

// A saved name is offered only when it is one plain line and not address-shaped: no control
// character of any kind, no leading ":", no scheme and no key:secret@cloud.
func TestCompleteSavedNamesAreNamesOnly(t *testing.T) {
	t.Parallel()
	home := writeConfig(t, `{"ok": "x", "a:b": "x", "x@y": "x", "tab\tname": "x", "bell\u0007": "x",
		"del\u007f": "x", "nel\u0085x": "x", "esc\u001b[31m": "x", ":4": "x", "key:secret@cloud": "x",
		"cloudinary://k:s@c": "x", " ": "x", "ls\u2028sep": "x"}`)
	a := completeWith(t, cobra.ShellCompRequestCmd, map[string]string{}, home, "--profile", "")
	if want := []string{"a:b", "ls\u2028sep", "ok", "x@y"}; !slices.Equal(a.names, want) {
		t.Errorf("names %q, want %q", a.names, want)
	}
	for _, n := range []string{"ok", "a:b", "x@y", "ls\u2028sep"} {
		if !offerableName(n) {
			t.Errorf("%q is refused", n)
		}
	}
	for _, n := range []string{"", " ", "\t", "a\x00", "a\x1f", "a\x7f", "a\u0085", "a\u009b", ":", ":x",
		"k:s@c", "key:secret@cloud.example", "cloudinary://k:s@c", "x://y"} {
		if offerableName(n) {
			t.Errorf("%q is offered", n)
		}
	}
}

// Every flag description reads as help shows it, without pflag's back quotes.
func TestCompleteDescriptionsUnquoted(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		words      []string
		name, desc string
	}{
		{[]string{"ls", "--fi"}, "--fields", "Show only these fields, comma-separated, in this order; all for every field"},
		{[]string{"--jq"}, "--jq", "Apply the jq expression to the JSON data; implies --json"},
		{[]string{"upload", "--res"}, "--resource-type", "Asset type: auto, image, video or raw"},
		{[]string{"search", "--sort"}, "--sort-by", "Sort by field:asc or field:desc (desc when no direction); repeatable"},
	} {
		if a := completeArgs(t, c.words...); a.desc[c.name] != c.desc {
			t.Errorf("%q: %s is %q, want %q", c.words, c.name, a.desc[c.name], c.desc)
		}
	}
	if got := string(unquoteDescriptions([]byte("a\tone `x` two `y`\nb\tlone ` quote\nc\n:4\n"))); got != "a\tone x two `y`\nb\tlone ` quote\nc\n:4\n" {
		t.Errorf("unquoteDescriptions: %q", got)
	}
}
