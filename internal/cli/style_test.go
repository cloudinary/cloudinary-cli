package cli

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/mask"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/style"
)

// truecolor is an environment in which a terminal stream is styled with 24-bit colour.
var truecolor = map[string]string{"COLORTERM": "truecolor"}

// streamRun runs args with stdout and stderr each a terminal or not (stdin never is, so bare
// `cld` is help and nothing prompts), in env.
func streamRun(t *testing.T, args []string, stdoutTTY, stderrTTY bool, env map[string]string, extra ...*cobra.Command) result {
	t.Helper()
	if runtime.GOOS == "windows" { // styled only in Windows Terminal (style.Detect)
		env = maps.Clone(env)
		if env == nil {
			env = map[string]string{}
		}
		env["WT_SESSION"] = "test"
	}
	rc, _, _ := runctx.NewTest("", env)
	rc.StdoutIsTerminal, rc.StderrIsTerminal = stdoutTTY, stderrTTY
	probe := func(stream string) func() bool {
		return func() bool {
			if runtime.GOOS != "windows" {
				t.Errorf("%q: %s's virtual terminal asked for off Windows", args, stream)
			}
			return true
		}
	}
	rc.EnableVirtualTerminal, rc.EnableStderrVirtualTerminal = probe("stdout"), probe("stderr")
	got := runWith(context.Background(), rc, args, extra...)
	checkStyledProperties(t, fmt.Sprintf("%q stdout", args), got.stdout)
	checkStyledProperties(t, fmt.Sprintf("%q stderr", args), got.stderr)
	return got
}

// styledRun runs args with both streams terminals that take 24-bit colour.
func styledRun(t *testing.T, args []string, extra ...*cobra.Command) result {
	t.Helper()
	return streamRun(t, args, true, true, truecolor, extra...)
}

// checkStyledProperties checks what holds of all styled output: every escape is an SGR
// sequence; no line leaves a style open (the last sequence on a line with one is a reset); no
// background is set; a JSON line has no escape at all.
func checkStyledProperties(t *testing.T, where, s string) {
	t.Helper()
	for i, line := range strings.Split(s, "\n") {
		if !strings.Contains(line, "\x1b") {
			continue
		}
		if strings.Count(style.Strip(line), "\x1b") != 0 {
			t.Errorf("%s: line %d has an escape that is not SGR: %q", where, i, line)
		}
		if at := strings.LastIndex(line, "\x1b["); !strings.HasPrefix(line[at:], "\x1b[0m") {
			t.Errorf("%s: line %d leaves a style open: %q", where, i, line)
		}
		if setsBackground(line) {
			t.Errorf("%s: line %d sets a background: %q", where, i, line)
		}
		if strings.HasPrefix(line, "{") || strings.HasPrefix(line, "[") {
			t.Errorf("%s: line %d is JSON with an escape: %q", where, i, line)
		}
	}
}

// setsBackground reports whether an SGR sequence in s sets a background (40 to 49, 100 to
// 107), skipping the values after 38 (38;5;n and 38;2;r;g;b).
func setsBackground(s string) bool {
	for {
		i := strings.Index(s, "\x1b[")
		if i < 0 {
			return false
		}
		s = s[i+2:]
		j := strings.IndexByte(s, 'm')
		if j < 0 {
			return false
		}
		params := strings.Split(s[:j], ";")
		s = s[j+1:]
		for k := 0; k < len(params); k++ {
			switch p := params[k]; {
			case p == "38" && k+1 < len(params) && params[k+1] == "5":
				k += 2
			case p == "38" && k+1 < len(params) && params[k+1] == "2":
				k += 4
			case len(p) == 2 && p[0] == '4', len(p) == 3 && strings.HasPrefix(p, "10"):
				return true
			}
		}
	}
}

// helpGoldenArgs is the command line of each text help golden under testdata/help: the file
// name is the command path joined by "-", or one of these.
var helpGoldenArgs = map[string][]string{
	"root":                   {"--help"},
	"root-all":               {"--help", "--all"},
	"debug-contract":         {"debug", "contract", "--help"},
	"api-assets":             {"api", "assets", "--help"},
	"api-assets-list-images": {"api", "assets", "list-images", "--help"},
}

// TestStyleHelpGoldens: every text help golden, rendered on a terminal that takes colour, is
// styled and is the golden once the escapes are removed; off a terminal it is the golden byte
// for byte. A new golden is covered by being in testdata/help.
func TestStyleHelpGoldens(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("../../testdata/help/*.golden")
	if err != nil || len(files) < 20 {
		t.Fatalf("help goldens: %v, %v", files, err)
	}
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".golden")
		if strings.HasSuffix(name, ".json") {
			continue
		}
		args, ok := helpGoldenArgs[name]
		if !ok {
			args = []string{name, "--help"}
		}
		want := readGolden(t, "help/"+name+".golden")
		for _, mode := range []style.Mode{style.TrueColor, style.Color256} {
			env := map[string]string{}
			if mode == style.TrueColor {
				env = truecolor
			}
			got := streamRun(t, args, true, true, env)
			if !strings.Contains(got.stdout, "\x1b[") || got.stderr != "" || got.code != 0 {
				t.Errorf("%s %q, mode %d: not styled, or exit %d, stderr %q", name, args, mode, got.code, got.stderr)
			}
			if style.Strip(got.stdout) != want {
				t.Errorf("%s %q, mode %d: stripped help differs from the golden:\n%s\nwant:\n%s", name, args, mode, style.Strip(got.stdout), want)
			}
		}
		if got := streamRun(t, args, false, false, truecolor); got.stdout != want {
			t.Errorf("%s %q off a terminal differs from the golden:\n%s", name, args, got.stdout)
		}
	}
}

// TestStyleHelpEveryCommand: the text help of every command in the tree, the API's groups
// and operations included, is styled on a terminal and is the unstyled help once the escapes
// are removed. JSON help is never styled.
func TestStyleHelpEveryCommand(t *testing.T) {
	t.Parallel()
	n := 0
	walkCommands(commandTree(), func(cmd *cobra.Command) {
		n++
		args := append(pathArgs(cmd), "--help")
		plain := streamRun(t, args, false, false, truecolor)
		got := styledRun(t, args)
		if got.code != 0 || plain.code != 0 || !strings.Contains(got.stdout, "\x1b[1mUsage:\x1b[0m\n") {
			t.Errorf("%q: exit %d, styled stdout %q", args, got.code, got.stdout)
		}
		if style.Strip(got.stdout) != plain.stdout || got.stderr != plain.stderr {
			t.Errorf("%q: stripped help differs:\n%s\nwant:\n%s", args, style.Strip(got.stdout), plain.stdout)
		}
		if j := styledRun(t, append(args, "--json")); strings.Contains(j.stdout+j.stderr, "\x1b") {
			t.Errorf("%q --json is styled: %q %q", args, j.stdout, j.stderr)
		}
	})
	if n < 200 {
		t.Errorf("walked %d commands", n)
	}
}

// TestStyleHelpChoices pins what is styled in help: headings bold, command names in the
// accent colour, flag names bold, write markers amber, the trailing hints faint, and the
// usage and example lines not at all.
func TestStyleHelpChoices(t *testing.T) {
	t.Parallel()
	const (
		accent = "\x1b[38;2;63;95;255m"
		amber  = "\x1b[38;2;217;130;43m"
		reset  = "\x1b[0m"
	)
	root := styledRun(t, []string{"--help"}).stdout
	upload := styledRun(t, []string{"upload", "--help"}).stdout
	group := styledRun(t, []string{"api", "assets", "--help"}).stdout
	for _, tt := range []struct{ text, want string }{
		{root, "\x1b[1mCommands:" + reset + "\n"},
		{root, "\x1b[1mGlobal flags:" + reset + "\n"},
		{root, "\n  " + accent + "upload" + reset + "          Upload files"},
		{root, "  Output:  \x1b[1m--json" + reset + "  "},
		{root, "\x1b[1m-q" + reset + "/\x1b[1m--ids" + reset},
		{root, "\x1b[1m--no-input" + reset + " (\x1b[1m--non-interactive" + reset + ")"},
		{root, "\x1b[1m--jq" + reset + " <expression>"},
		{root, "\x1b[2mRun `cld --help --all` to see what each global flag does." + reset + "\n"},
		{root, "\x1b[1mUsage:" + reset + "\n  cld <command> [flags]\n"},
		{upload, "  \x1b[1m-t" + reset + ", \x1b[1m--tag" + reset + " tag             Add this tag"},
		{upload, "      \x1b[1m--folder" + reset + " folder       Upload into this folder"},
		{upload, "\x1b[1mExamples:" + reset + "\n  cld upload photo.jpg\n"},
		{group, "Delete backed up versions " + amber + "[destructive]" + reset + "\n"},
		{group, "Update asset by public ID " + amber + "[write]" + reset + "\n"},
	} {
		if !strings.Contains(tt.text, tt.want) {
			t.Errorf("no %q in\n%q", tt.want, tt.text)
		}
	}
}

// styleGolden compares got with the golden testdata/style/name.golden.
func styleGolden(t *testing.T, name, got string) {
	t.Helper()
	if want := readGolden(t, "style/"+name+".golden"); got != want {
		t.Errorf("%s differs from testdata/style/%s.golden:\n%q\nwant:\n%q", name, name, got, want)
	}
}

// hinted is a test command that succeeds with an outcome, a warning, a tip and a next action.
func hinted() *cobra.Command {
	res := sampleObject()
	res.Outcome = "Tagged 3 assets."
	res.Warnings = []string{"2 assets were already tagged."}
	res.Tips = []string{"Add -q to print only the IDs."}
	res.NextActions = []output.NextAction{{Command: "cld ls --tag sale", Kind: output.ActionRun}}
	return returning("hinted", res, nil)
}

// TestStyleGoldens keeps a few styled renderings, in 24-bit colour, as goldens a reviewer can
// read: root help, a command's help, an error with a fix and a success with a warning and a
// tip. Each is the unstyled output once the escapes are removed.
func TestStyleGoldens(t *testing.T) {
	t.Parallel()
	root := styledRun(t, []string{"--help"})
	styleGolden(t, "root-help", root.stdout)
	upload := styledRun(t, []string{"upload", "--help"})
	styleGolden(t, "upload-help", upload.stdout)
	failed := styledRun(t, []string{"nosuch"})
	styleGolden(t, "error-fix", failed.stderr)
	hint := styledRun(t, []string{"hinted"}, hinted())
	styleGolden(t, "success-warning-tip", hint.stderr)
	if style.Strip(root.stdout) != readGolden(t, "help/root.golden") ||
		style.Strip(upload.stdout) != readGolden(t, "help/upload.golden") ||
		style.Strip(failed.stderr) != runArgs([]string{"nosuch"}).stderr ||
		style.Strip(hint.stderr) != runArgs([]string{"hinted"}, hinted()).stderr {
		t.Error("a styled golden is not the unstyled output once stripped")
	}
}

// TestStyleErrorsEveryCode: the failure of every error code, and a batch with a failed item
// and its hints, is styled on a terminal's stderr and is the unstyled text once stripped. With
// --json the summary line is never styled.
func TestStyleErrorsEveryCode(t *testing.T) {
	t.Parallel()
	runs := [][]string{debugArgs("--batch", "3", "--fail-items", "1"), {"nosuch"}, {"--nosuch"}, {"upload"}}
	for _, info := range clierr.All() {
		runs = append(runs, debugArgs("--fail", string(info.Code)))
	}
	for _, args := range runs {
		plain := streamRun(t, args, false, false, truecolor)
		got := styledRun(t, args)
		if !strings.Contains(got.stderr, "\x1b[1mCode:\x1b[0m ") || unstyled(got) != plain {
			t.Errorf("%q: styled %q, stripped %+v, want %+v", args, got.stderr, unstyled(got), plain)
		}
		for _, extra := range [][]string{{"--json"}, {"--jq", "."}, {"--json", "--quiet"}} {
			if j := styledRun(t, append(slices.Clone(args), extra...)); strings.Contains(j.stdout+j.stderr, "\x1b") {
				t.Errorf("%q %q is styled: %q", args, extra, j.stderr)
			}
		}
		// --quiet keeps the error text, styled the same, and drops the hints.
		q := styledRun(t, append(slices.Clone(args), "--quiet"))
		if !strings.Contains(q.stderr, "\x1b[1mCode:") || style.Strip(q.stderr) != streamRun(t, append(slices.Clone(args), "--quiet"), false, false, nil).stderr {
			t.Errorf("%q --quiet: %q", args, q.stderr)
		}
	}
}

// TestStyleOff: with NO_COLOR, TERM=dumb, CI=true or CI=1, or a stream that is not a
// terminal, nothing is styled: not one escape byte on either stream.
func TestStyleOff(t *testing.T) {
	t.Parallel()
	runs := [][]string{nil, {"--help"}, {"upload", "--help"}, {"api", "assets", "--help"}, {"nosuch"}, {"hinted"},
		debugArgs("--fail", "NOT_FOUND"), debugArgs("--batch", "3", "--fail-items", "1"), {"hinted", "--dry-run"}}
	envs := []map[string]string{
		{"COLORTERM": "truecolor", "NO_COLOR": "1"},
		{"COLORTERM": "truecolor", "TERM": "dumb"},
		{"COLORTERM": "truecolor", "CI": "true"},
		{"COLORTERM": "truecolor", "CI": "1"},
	}
	for _, args := range runs {
		for _, env := range envs {
			if got := streamRun(t, args, true, true, env, hinted()); strings.Contains(got.stdout+got.stderr, "\x1b") {
				t.Errorf("%q env %v: styled: %q %q", args, env, got.stdout, got.stderr)
			}
		}
		if got := streamRun(t, args, false, false, truecolor, hinted()); strings.Contains(got.stdout+got.stderr, "\x1b") {
			t.Errorf("%q off a terminal: styled: %q %q", args, got.stdout, got.stderr)
		}
	}
}

// TestStylePerStream: stdout and stderr are decided apart. With stdout a terminal and stderr
// piped, help and a record's names are styled and errors and hints are not; the other way
// round, errors and hints are and help and data are not.
func TestStylePerStream(t *testing.T) {
	t.Parallel()
	esc := func(s string) bool { return strings.Contains(s, "\x1b") }
	if h := streamRun(t, []string{"--help"}, true, false, truecolor); !esc(h.stdout) {
		t.Errorf("help with stdout a terminal is not styled: %q", h.stdout)
	}
	if e := streamRun(t, []string{"nosuch"}, true, false, truecolor); esc(e.stderr) {
		t.Errorf("an error with stderr piped is styled: %q", e.stderr)
	}
	// With stdout a terminal a record's names are bold (TestStyleDoesNotTouchData); the hints on
	// the piped stderr are not styled.
	if s := streamRun(t, []string{"hinted"}, true, false, truecolor, hinted()); !esc(s.stdout) || esc(s.stderr) {
		t.Errorf("data not styled, or hints styled with stderr piped: %q %q", s.stdout, s.stderr)
	}
	if s := streamRun(t, []string{"hinted"}, false, true, truecolor, hinted()); esc(s.stdout) || !esc(s.stderr) {
		t.Errorf("data styled with stdout piped, or hints not: %q %q", s.stdout, s.stderr)
	}
	if h := streamRun(t, []string{"--help"}, false, true, truecolor); esc(h.stdout) {
		t.Errorf("help with stdout piped is styled: %q", h.stdout)
	}
	if e := streamRun(t, []string{"nosuch"}, false, true, truecolor); !esc(e.stderr) {
		t.Errorf("an error with stderr a terminal is not styled: %q", e.stderr)
	}
	if s := streamRun(t, []string{"hinted"}, true, true, truecolor, hinted()); !esc(s.stderr) {
		t.Errorf("hints not styled: %q", s.stderr)
	}
}

// TestStyleMasksSecrets: a secret inside styled text is still masked, on both streams: in an
// error message and a warning on stderr, and in help on stdout. The masking writer also masks
// a secret that reaches it already styled.
func TestStyleMasksSecrets(t *testing.T) {
	t.Parallel()
	const secret = "styleSECRETvalue-0042"
	env := map[string]string{"COLORTERM": "truecolor", "CLOUDINARY_API_SECRET": secret}
	warned := sampleObject()
	warned.Warnings = []string{"the secret " + secret + " was seen"}
	leaky := &cobra.Command{Use: "leaky", Short: "Shows " + secret + " in its help.",
		RunE: func(*cobra.Command, []string) error { return nil }}
	setExamples(leaky, "cld leaky")
	for _, tt := range []struct {
		args  []string
		extra *cobra.Command
		in    func(result) string
	}{
		{[]string{"failing"}, returning("failing", output.Result{}, clierr.New(clierr.NotFound, "No asset "+secret+".")),
			func(r result) string { return r.stderr }},
		{[]string{"warned"}, returning("warned", warned, nil), func(r result) string { return r.stderr }},
		{[]string{"--help"}, leaky, func(r result) string { return r.stdout }},
	} {
		for _, terminals := range [][2]bool{{true, true}, {true, false}, {false, true}} {
			got := streamRun(t, tt.args, terminals[0], terminals[1], env, tt.extra)
			if strings.Contains(got.stdout+got.stderr, secret) || strings.Contains(style.Strip(got.stdout+got.stderr), secret) {
				t.Errorf("%q terminals %v: the secret reached a stream: %q %q", tt.args, terminals, got.stdout, got.stderr)
			}
			if !strings.Contains(tt.in(got), mask.Replacement) {
				t.Errorf("%q terminals %v: no mask in %q", tt.args, terminals, tt.in(got))
			}
		}
		if got := styledRun(t, tt.args, tt.extra); !strings.Contains(tt.in(got), "\x1b[") {
			t.Errorf("%q: not styled: %q", tt.args, tt.in(got))
		}
	}
	// Styled text written straight to the masking writer, the secret inside one styled run and
	// cut across two writes.
	reg := mask.NewRegistry()
	reg.Add(secret)
	p := style.Profile{Mode: style.TrueColor}
	var buf bytes.Buffer
	w := mask.NewWriter(&buf, reg)
	text := p.Paint("No asset "+secret+".", style.Bold, p.Fg(style.Error)) + "\n" + p.Color("Warning: "+secret, style.Warning) + "\n"
	half := strings.Index(text, secret) + len(secret)/2
	if _, err := w.Write([]byte(text[:half])); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(text[half:])); err != nil {
		t.Fatal(err)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), secret) || strings.Count(buf.String(), mask.Replacement) != 2 {
		t.Errorf("the writer let a styled secret through: %q", buf.String())
	}
}

// TestStyleDoesNotTouchData: data on stdout is the same on a terminal as off one, in every
// machine output mode, and never has an escape there. In the default mode on a terminal a
// record's `name:` is bold and the values are untouched (output.TableForTerminal).
func TestStyleDoesNotTouchData(t *testing.T) {
	t.Parallel()
	for _, mode := range [][]string{nil, {"--json"}, {"--ndjson"}, {"-q"}, {"--jq", ".id"}} {
		args := append([]string{"hinted"}, mode...)
		on := streamRun(t, args, true, true, truecolor, hinted())
		off := streamRun(t, args, false, false, nil, hinted())
		want := off.stdout
		if mode == nil {
			want = keysBold(off.stdout)
		}
		if on.stdout != want || strings.Contains(off.stdout, "\x1b") {
			t.Errorf("%q: stdout on a terminal %q, off one %q", args, on.stdout, off.stdout)
		}
	}
}

// TestStyleProbeOnlyOnWindows: off Windows, a run on terminals never asks the console to turn
// escape sequences on, even in Windows Terminal (streamRun fails the test if it did).
func TestStyleProbeOnlyOnWindows(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the probe is meant to run on Windows") // the rule under test is for other platforms
	}
	streamRun(t, []string{"--help"}, true, true, map[string]string{"WT_SESSION": "x"})
	streamRun(t, []string{"nosuch"}, true, true, map[string]string{"WT_SESSION": "x"})
}

// The styling of both streams follows the platform the run follows (rc.GOOS), not the machine
// the test runs on: a terminal with a UTF-8 locale and colour allowed is styled under the Unix
// rules, and plain under the Windows rules outside Windows Terminal (no WT_SESSION) whatever the
// escape-sequence probe would answer.
func TestStyleFollowsTheRunsPlatform(t *testing.T) {
	t.Parallel()
	env := map[string]string{"LANG": "en_US.UTF-8", "COLORTERM": "truecolor"}
	for _, c := range []struct {
		goos   string
		styled bool
	}{{"linux", true}, {"darwin", true}, {"windows", false}} {
		rc, _, _ := runctx.NewTest("", env)
		rc.GOOS = c.goos
		rc.StdoutIsTerminal, rc.StderrIsTerminal = true, true
		rc.EnableVirtualTerminal = func() bool { return true }
		rc.EnableStderrVirtualTerminal = func() bool { return true }
		if got := stdoutStyle(rc).Enabled(); got != c.styled {
			t.Errorf("%s: stdout styled %v, want %v", c.goos, got, c.styled)
		}
		if got := stderrStyle(rc).Enabled(); got != c.styled {
			t.Errorf("%s: stderr styled %v, want %v", c.goos, got, c.styled)
		}
		got := runWith(context.Background(), rc, []string{"--help"})
		if strings.Contains(got.stdout, "\x1b") != c.styled {
			t.Errorf("%s: help styled %v, want %v", c.goos, !c.styled, c.styled)
		}
	}
	// And Windows Terminal on Windows rules is styled again.
	rc, _, _ := runctx.NewTest("", map[string]string{"WT_SESSION": "x"})
	rc.GOOS = "windows"
	rc.StdoutIsTerminal = true
	rc.EnableVirtualTerminal = func() bool { return true }
	if !stdoutStyle(rc).Enabled() {
		t.Error("windows, Windows Terminal: stdout not styled")
	}
}
