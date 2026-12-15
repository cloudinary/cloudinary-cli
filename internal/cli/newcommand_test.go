package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spf13/cobra"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/style"
)

// The shared-rules test. gadgets, between the two marker lines below, is all
// a command author writes: it returns records and declares their fields. It has no output
// code, no flag handling, no error formatting and no masking. The tests after it check that it
// still gets every output mode, the summary line, flag checks, --quiet, error mapping, masking,
// the same stdout everywhere and help, all from the runner.

// newcommand:begin
// gadgets lists three gadgets. hook, when not nil, runs first: the tests use it to count calls
// and to fail in each way a command can.
func gadgets(hook func() error) *cobra.Command {
	return withFields(command("gadgets", "List the gadgets.", func(*runctx.Context, []string) (output.Result, error) {
		if hook != nil {
			if err := hook(); err != nil {
				return output.Result{}, err
			}
		}
		gadget := func(id, name string, size int, note string) output.Record {
			return output.NewRecord("id", output.Field{Name: "id", Value: id}, output.Field{Name: "name", Value: name},
				output.Field{Name: "size", Value: size}, output.Field{Name: "note", Value: note})
		}
		res := output.List(
			gadget("g-1", "alpha", 42, "plain"),
			gadget("g-2", "beta", 7, "via cloudinary://111111111111111:NEWCMDurlSECRET01@democloud"),
			gadget("g-3", "gamma", 1234, "cloudinary://222222222222222:NEWCMDenvSECRET02@envcloud"),
		)
		res.Outcome = "3 gadgets."
		return res, nil
	}), "id", "name", "size", "note")
}

// newcommand:end

// Fake credentials in gadgets' records. None is real.
const (
	gadgetURLSecret = "NEWCMDurlSECRET01"
	gadgetEnvSecret = "NEWCMDenvSECRET02"
	// gadgetEnvURL is CLOUDINARY_URL in every gadgets run, and g-3's note.
	gadgetEnvURL = "cloudinary://222222222222222:" + gadgetEnvSecret + "@envcloud"
)

// gadgetLeaks are the values no stream may carry in a gadgets run.
var gadgetLeaks = []string{gadgetURLSecret, gadgetEnvSecret, gadgetEnvURL, "111111111111111", "222222222222222"}

// gadgetEnv is the environment of every gadgets run, plus extra.
func gadgetEnv(extra map[string]string) map[string]string {
	env := map[string]string{"CLOUDINARY_URL": gadgetEnvURL}
	for k, v := range extra {
		env[k] = v
	}
	return env
}

// runGadgets runs args with gadgets(hook) in env (plus CLOUDINARY_URL) and the given
// terminal states, and fails the test if a planted credential reaches either stream.
func runGadgets(t *testing.T, args []string, hook func() error, env map[string]string, terminals int) result {
	t.Helper()
	rc, _, _ := runctx.NewTest("", gadgetEnv(env))
	rc.StdinIsTerminal, rc.StdoutIsTerminal, rc.StderrIsTerminal = terminals&1 != 0, terminals&2 != 0, terminals&4 != 0
	got := runWith(context.Background(), rc, args, gadgets(hook))
	for _, v := range gadgetLeaks {
		if strings.Contains(got.stdout, v) || strings.Contains(got.stderr, v) {
			t.Errorf("%q: %q reached a stream: stdout %q, stderr %q", args, v, got.stdout, got.stderr)
		}
	}
	return got
}

// TestNewCommandIsUnder30Lines keeps gadgets honest: the lines between the markers, comments
// and blank lines included, stay under 30.
func TestNewCommandIsUnder30Lines(t *testing.T) {
	t.Parallel()
	f, err := os.Open("newcommand_test.go")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	const begin, end = "// newcommand:" + "begin", "// newcommand:" + "end"
	var begins, ends, lines int
	scan := bufio.NewScanner(f)
	for scan.Scan() {
		switch strings.TrimSpace(scan.Text()) {
		case begin:
			begins++
		case end:
			ends++
		default:
			if begins == 1 && ends == 0 {
				lines++
			}
		}
	}
	if err := scan.Err(); err != nil {
		t.Fatal(err)
	}
	if begins != 1 || ends != 1 {
		t.Fatalf("found %d begin and %d end markers, want one of each", begins, ends)
	}
	if lines >= 30 {
		t.Errorf("the command between the markers is %d lines, want under 30", lines)
	}
}

// The exact stdout of gadgets in each mode; the URL rule and the CLOUDINARY_URL value mask
// the notes.
const (
	gadgetsTable = "ID   NAME   SIZE  NOTE\n" +
		"g-1  alpha  42    plain\n" +
		"g-2  beta   7     via cloudinary://****@democloud\n" +
		"g-3  gamma  1234  ****\n"
	gadget1JSON = `{"id":"g-1","name":"alpha","size":42,"note":"plain"}`
	gadget2JSON = `{"id":"g-2","name":"beta","size":7,"note":"via cloudinary://****@democloud"}`
	gadget3JSON = `{"id":"g-3","name":"gamma","size":1234,"note":"****"}`
	gadgetsJSON = "[" + gadget1JSON + "," + gadget2JSON + "," + gadget3JSON + "]\n"
)

// gadgetModes are the output modes with their exact stdout, and whether --json is on.
var gadgetModes = []struct {
	args   []string
	stdout string
	json   bool
}{
	{nil, gadgetsTable, false},
	{[]string{"--json"}, gadgetsJSON, true},
	{[]string{"--ndjson"}, gadget1JSON + "\n" + gadget2JSON + "\n" + gadget3JSON + "\n", false},
	{[]string{"-q"}, "g-1\ng-2\ng-3\n", false},
	{[]string{"-0"}, "g-1\x00g-2\x00g-3\x00", false},
	{[]string{"--fields", "note,id"}, "NOTE                             ID\nplain                            g-1\n" +
		"via cloudinary://****@democloud  g-2\n****                             g-3\n", false},
	{[]string{"--fields", "size", "--json"}, `[{"size":42},{"size":7},{"size":1234}]` + "\n", true},
	{[]string{"--jq", ".[] | .note"}, "\"plain\"\n\"via cloudinary://****@democloud\"\n\"****\"\n", true},
	{[]string{"--fields", "name", "--jq", ".[1]"}, `{"name":"beta"}` + "\n", true},
}

// TestNewCommandOutputModes: every mode with its exact stdout; the summary line with --json,
// the outcome sentence without; --quiet and CLD_NO_SUMMARY; the same streams in every terminal
// state, with and without CI=true.
func TestNewCommandOutputModes(t *testing.T) {
	t.Parallel()
	for _, m := range gadgetModes {
		args := append([]string{"gadgets"}, m.args...)
		for _, env := range []map[string]string{nil, {"CI": "true"}} {
			for terminals := 0; terminals < 8; terminals++ {
				where := fmt.Sprintf("%q, env %v, terminals %03b", args, env, terminals)
				got := runGadgets(t, args, nil, env, terminals)
				// A table on a styled terminal has a bold header row, and only that (no terminal
				// width in tests, so nothing is shortened).
				if styled := style.Strip(got.stdout); styled != got.stdout {
					if m.json || terminals&2 == 0 || env != nil || got.stdout != tableHeaderBold(m.stdout) {
						t.Errorf("%s: stdout styled: %q", where, got.stdout)
					}
					got.stdout = styled
				}
				want := result{stdout: m.stdout, stderr: "3 gadgets.\n"}
				if m.json {
					want.stderr = `{"ok":true}` + "\n"
					if err := checkSummaryLine(strings.TrimSuffix(got.stderr, "\n")); err != nil {
						t.Errorf("%s: invalid summary line %q: %v", where, got.stderr, err)
					}
				}
				check(t, where, got, want)
				if strings.Contains(got.stdout, "3 gadgets.") || strings.Contains(got.stdout, `{"ok":`) {
					t.Errorf("%s: the outcome or summary reached stdout: %q", where, got.stdout)
				}
			}
		}

		// --quiet drops the outcome and the summary line; CLD_NO_SUMMARY drops only the line.
		check(t, fmt.Sprintf("%q --quiet", args), runGadgets(t, append(args, "--quiet"), nil, nil, 0),
			result{stdout: m.stdout})
		check(t, fmt.Sprintf("%q CLD_NO_SUMMARY=1", args), runGadgets(t, args, nil, map[string]string{"CLD_NO_SUMMARY": "1"}, 0),
			result{stdout: m.stdout, stderr: "3 gadgets.\n"})
	}
}

// TestNewCommandRejectsBeforeRunning: flag conflicts, unknown fields and an invalid --jq are
// USAGE before gadgets runs.
func TestNewCommandRejectsBeforeRunning(t *testing.T) {
	t.Parallel()
	rejected := [][]string{
		{"--json", "--ndjson"}, {"--json", "-q"}, {"--ndjson", "-q"}, {"--ndjson", "-0"},
		{"--fields", "id", "-q"}, {"--fields", "id", "-0"}, {"--jq", ".", "--ndjson"}, {"--jq", ".", "-q"},
		{"--fields", "nope"}, {"--fields", "nam"}, {"--fields", "id,id"}, {"--jq", ".["},
	}
	for _, flags := range rejected {
		for _, jsonOn := range []bool{false, true} {
			args := append([]string{"gadgets"}, flags...)
			if jsonOn {
				args = append(args, "--json")
			}
			var calls atomic.Int32
			got := runGadgets(t, args, func() error { calls.Add(1); return nil }, nil, 0)
			if n := calls.Load(); n != 0 {
				t.Errorf("%q: gadgets ran %d times, want 0", args, n)
			}
			if got.code != 2 || got.stdout != "" {
				t.Errorf("%q: exit %d, stdout %q; want exit 2 and no stdout", args, got.code, got.stdout)
			}
			jsonLine := jsonOn || flags[0] == "--json" || flags[0] == "--jq"
			if jsonLine {
				if err := checkSummaryLine(strings.TrimSuffix(got.stderr, "\n")); err != nil || !strings.Contains(got.stderr, `"code":"USAGE"`) {
					t.Errorf("%q: stderr %q is not a USAGE summary line (%v)", args, got.stderr, err)
				}
			} else if !strings.Contains(got.stderr, "\nCode: USAGE\nFix: ") {
				t.Errorf("%q: stderr %q is not USAGE text", args, got.stderr)
			}
		}
	}

	// A valid run calls it once.
	var calls atomic.Int32
	runGadgets(t, []string{"gadgets", "--fields", "id", "--json"}, func() error { calls.Add(1); return nil }, nil, 0)
	if n := calls.Load(); n != 1 {
		t.Errorf("valid run: gadgets ran %d times, want 1", n)
	}
}

// TestNewCommandErrors: a typed error, an untyped error and a panic from gadgets get the
// registry's exit code, the Code:/Fix: text, a valid summary line and an empty stdout, in
// every terminal state.
func TestNewCommandErrors(t *testing.T) {
	t.Parallel()
	notFound := clierr.New(clierr.NotFound, "No gadget at "+gadgetEnvURL+".")
	cases := []struct {
		name    string
		hook    func() error
		code    clierr.Code
		message string // after masking
	}{
		{"typed", func() error { return notFound }, clierr.NotFound, "No gadget at ****."},
		{"wrapped typed", func() error { return fmt.Errorf("listing: %w", notFound) }, clierr.NotFound, "No gadget at ****."},
		{"untyped", func() error { return errors.New("disk on fire") }, clierr.Internal, "disk on fire"},
		{"panic", func() error { panic("gadget exploded") }, clierr.Internal, "panic: gadget exploded"},
	}
	for _, c := range cases {
		info, _ := clierr.Lookup(c.code)
		exit := clierr.ExitCode(c.code)
		fix := clierr.Sentence(info.Fix) // the registry's fix, as a sentence
		if c.code == clierr.Internal {
			fix = clierr.ReportFix // with the address to report it at
		}
		text := c.message + "\nCode: " + string(c.code) + "\nFix: " + fix + "\n"
		line := fmt.Sprintf(`{"ok":false,"error":{"code":%q,"exit_code":%d,"message":%q,"fix":%q}}`+"\n",
			c.code, exit, c.message, fix)
		for terminals := 0; terminals < 8; terminals++ {
			where := fmt.Sprintf("%s, terminals %03b", c.name, terminals)
			check(t, where, unstyled(runGadgets(t, []string{"gadgets"}, c.hook, nil, terminals)), result{stderr: text, code: exit})
			got := runGadgets(t, []string{"gadgets", "--json"}, c.hook, map[string]string{"CI": "true"}, terminals)
			check(t, where+" --json", got, result{stderr: line, code: exit})
			if err := checkSummaryLine(strings.TrimSuffix(got.stderr, "\n")); err != nil {
				t.Errorf("%s --json: invalid summary line %q: %v", where, got.stderr, err)
			}
		}
		if got := runGadgets(t, []string{"gadgets", "--json"}, c.hook, nil, 0); strings.Contains(got.stderr, "goroutine") {
			t.Errorf("%s: a stack trace reached stderr: %q", c.name, got.stderr)
		}
	}
}

// TestNewCommandHelp: --help works for gadgets, and the root lists it.
func TestNewCommandHelp(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"gadgets", "--help"}, {"gadgets", "-h"}, {"--help"}} {
		got := runGadgets(t, args, func() error { return errors.New("gadgets ran") }, nil, 0)
		if got.code != 0 || got.stderr != "" || !strings.Contains(got.stdout, "List the gadgets.") ||
			!strings.Contains(got.stdout, "gadgets") {
			t.Errorf("%q: exit %d, stderr %q, stdout:\n%s", args, got.code, got.stderr, got.stdout)
		}
	}
	got := runGadgets(t, []string{"gadgets", "--help", "--json"}, nil, nil, 0)
	if err := checkSummaryLine(strings.TrimSuffix(got.stderr, "\n")); got.code != 0 || err != nil {
		t.Errorf("--help --json: exit %d, stderr %q (%v)", got.code, got.stderr, err)
	}
}
