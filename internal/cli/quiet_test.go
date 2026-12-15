package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

func TestResolveStderr(t *testing.T) {
	t.Parallel()
	cases := []struct {
		jsonOn, quiet bool
		env           string
		want          stderrMode
	}{
		{false, false, "", stderrText},
		{false, false, "1", stderrText},
		{false, true, "", stderrErrorsOnly},
		{false, true, "1", stderrErrorsOnly},
		{true, false, "", stderrSummary},
		{true, false, "1", stderrText},
		{true, true, "", stderrNothing},
		{true, true, "1", stderrNothing},
	}
	for _, c := range cases {
		if got := resolveStderr(c.jsonOn, c.quiet, c.env); got != c.want {
			t.Errorf("resolveStderr(json=%v, quiet=%v, env=%q) = %d, want %d", c.jsonOn, c.quiet, c.env, got, c.want)
		}
	}
}

func TestBoolFlagInArgsQuiet(t *testing.T) {
	t.Parallel()
	cases := map[string]bool{
		"":                      false,
		"--quiet":               true,
		"--nope --quiet":        true,
		"--quiet=true":          true,
		"--quiet --quiet=false": false,
		"--quiet=bogus":         false,
		"-- --quiet":            false,
		"--quietly":             false,
		"--json":                false,
	}
	for line, want := range cases {
		if got := boolFlagInArgs(strings.Fields(line), "--quiet"); got != want {
			t.Errorf("boolFlagInArgs(%q, --quiet) = %v, want %v", line, got, want)
		}
	}
}

// TestQuietAndNoSummary runs a success with hints, an empty list and a typed failure under
// every combination of output trigger (table, --json, --jq), --quiet (absent, before the
// command name, after it) and CLD_NO_SUMMARY (unset, "1", empty), and checks the exact streams
// and exit code. Stdout and the exit code never depend on --quiet or the environment.
func TestQuietAndNoSummary(t *testing.T) {
	t.Parallel()
	extras := sampleObject()
	extras.Warnings = []string{"Slow."}
	extras.Tips = []string{"Use -q."}
	extras.NextActions = []output.NextAction{{Command: "cld errors", Kind: output.ActionRun}}
	notFound := clierr.New(clierr.NotFound, "Gone.")

	type scenario struct {
		name     string
		res      output.Result
		err      error
		jq       string            // the --jq expression used for this scenario
		stdout   map[string]string // by trigger
		text     map[string]string // the plain stderr text, by trigger (the notice is table-only)
		line     string            // the summary line
		failure  bool
		exitCode int
	}
	const objJSON = `{"id":"a1","size":42,"tags":["x","<y>"]}` + "\n"
	const extrasText = "Shown.\nWarning: Slow.\nTip: Use -q.\nNext: cld errors\n"
	const failText = "Gone.\nCode: NOT_FOUND\nFix: Check the name; list what exists.\n"
	scenarios := []scenario{
		{
			name: "success with hints", res: extras, jq: ".id",
			stdout: map[string]string{"table": "id: a1\nsize: 42\ntags: [\"x\",\"<y>\"]\n", "json": objJSON, "jq": `"a1"` + "\n"},
			text:   map[string]string{"table": extrasText, "json": extrasText, "jq": extrasText},
			line:   `{"ok":true,"warnings":["Slow."],"tips":["Use -q."],"next_actions":[{"command":"cld errors","kind":"run"}]}`,
		},
		{
			name: "empty list", res: output.List(), jq: "length",
			stdout: map[string]string{"table": "", "json": "[]\n", "jq": "0\n"},
			text:   map[string]string{"table": "No results.\n", "json": "", "jq": ""},
			line:   `{"ok":true}`,
		},
		{
			name: "NOT_FOUND", err: notFound, jq: ".",
			stdout:  map[string]string{"table": "", "json": "", "jq": ""},
			text:    map[string]string{"table": failText, "json": failText, "jq": failText},
			line:    `{"ok":false,"error":{"code":"NOT_FOUND","exit_code":4,"message":"Gone.","fix":"Check the name; list what exists."}}`,
			failure: true, exitCode: 4,
		},
	}
	envs := []struct {
		name string
		env  map[string]string
		off  bool // the summary line is turned off
	}{
		{"no env", nil, false},
		{"CLD_NO_SUMMARY=1", map[string]string{"CLD_NO_SUMMARY": "1"}, true},
		{"CLD_NO_SUMMARY=", map[string]string{"CLD_NO_SUMMARY": ""}, false},
	}
	for _, s := range scenarios {
		triggers := map[string][]string{"table": nil, "json": {"--json"}, "jq": {"--jq", s.jq}}
		for _, trig := range []string{"table", "json", "jq"} {
			for _, quiet := range []string{"", "before", "after"} {
				for _, e := range envs {
					args := append([]string{"x"}, triggers[trig]...)
					switch quiet {
					case "before":
						args = append([]string{"--quiet"}, args...)
					case "after":
						args = append(args, "--quiet")
					}
					jsonOn := trig != "table"
					var wantErr string
					switch {
					case quiet != "" && jsonOn:
						wantErr = ""
					case quiet != "":
						if s.failure {
							wantErr = s.text[trig]
						}
					case jsonOn && !e.off:
						wantErr = s.line + "\n"
					default:
						wantErr = s.text[trig]
					}
					rc, _, _ := runctx.NewTest("", e.env)
					got := runWith(context.Background(), rc, args, returning("x", s.res, s.err))
					name := fmt.Sprintf("%s: %q, %s", s.name, args, e.name)
					check(t, name, got, result{stdout: s.stdout[trig], stderr: wantErr, code: s.exitCode})
				}
			}
		}
	}
}

func TestQuietUsageErrors(t *testing.T) {
	t.Parallel()
	const text = "unknown flag: --nope\nCode: USAGE\nFix: Run `cld x --help` to see the flags.\n"
	const line = `{"ok":false,"error":{"code":"USAGE","exit_code":2,"message":"unknown flag: --nope","fix":"Run ` + "`cld x --help`" + ` to see the flags."}}` + "\n"
	const conflict = "--json, --ndjson"
	cases := []struct {
		name   string
		args   []string
		env    map[string]string
		stderr string
	}{
		// Flag parsing failed, so --json and --quiet are found by scanning the arguments.
		{"unknown flag, quiet json", []string{"x", "--nope", "--json", "--quiet"}, nil, ""},
		{"unknown flag, quiet first", []string{"--quiet", "--json", "--nope"}, nil, ""},
		{"unknown flag, quiet only", []string{"x", "--nope", "--quiet"}, nil, text},
		{"unknown flag, quiet=false", []string{"x", "--nope", "--quiet=false", "--json"}, nil, line},
		{"unknown flag, quiet after --", []string{"x", "--nope", "--json", "--", "--quiet"}, nil, line},
		{"unknown flag, no summary env", []string{"x", "--nope", "--json"}, map[string]string{"CLD_NO_SUMMARY": "1"}, text},
		{"unknown flag, no summary env, quiet", []string{"x", "--nope", "--json", "--quiet"}, map[string]string{"CLD_NO_SUMMARY": "1"}, ""},
		// A rejected flag combination is found after parsing.
		{"conflict, quiet", []string{"x", "--json", "--ndjson", "--quiet"}, nil, ""},
	}
	for _, c := range cases {
		rc, _, _ := runctx.NewTest("", c.env)
		got := runWith(context.Background(), rc, c.args, returning("x", sampleObject(), nil))
		check(t, c.name, got, result{stderr: c.stderr, code: 2})
	}

	// Without --quiet the conflict is explained, so the quiet case above is not empty by accident.
	got := runArgs([]string{"x", "--json", "--ndjson"}, returning("x", sampleObject(), nil))
	if got.code != 2 || !strings.Contains(got.stderr, `"code":"USAGE"`) || !strings.Contains(got.stderr, conflict) {
		t.Errorf("conflict without --quiet: exit %d, stderr %q", got.code, got.stderr)
	}
	got = runArgs([]string{"x", "--json", "--ndjson", "--quiet=false", "--quiet"}, returning("x", sampleObject(), nil))
	if got.code != 2 || got.stderr != "" {
		t.Errorf("conflict, --quiet last: exit %d, stderr %q", got.code, got.stderr)
	}
}

func TestQuietOtherPaths(t *testing.T) {
	t.Parallel()
	cmd := func() *cobra.Command { return returning("x", sampleList(), nil) }

	// A failed stdout write: the IO error follows the same rules as any failure.
	const ioText = "Could not write to stdout: disk full\nCode: IO\nFix: Check that the output destination is writable and has space.\n"
	for _, c := range []struct {
		args   []string
		env    map[string]string
		stderr string
	}{
		{[]string{"x", "--quiet"}, nil, ioText},
		{[]string{"x", "--json", "--quiet"}, nil, ""},
		{[]string{"x", "--json"}, map[string]string{"CLD_NO_SUMMARY": "1"}, ioText},
	} {
		rc, _, _ := runctx.NewTest("", c.env)
		rc.Stdout = &brokenStdout{err: errors.New("disk full")}
		check(t, fmt.Sprintf("stdout error %q %v", c.args, c.env),
			runWith(context.Background(), rc, c.args, cmd()), result{stderr: c.stderr, code: 10})
	}

	// Help: stdout is the help either way (as JSON with --json); --quiet leaves stderr empty,
	// also with --json.
	plain := runArgs([]string{"--help"}, cmd())
	asJSON := runArgs([]string{"--json", "--help"}, cmd())
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--help", "--quiet"}, plain.stdout},
		{[]string{"--quiet", "--json", "--help"}, asJSON.stdout},
		{[]string{"--json", "-h", "--nope", "--quiet"}, asJSON.stdout},
	} {
		got := runArgs(c.args, cmd())
		check(t, fmt.Sprintf("help %q", c.args), got, result{stdout: c.want})
	}
	if !strings.HasPrefix(asJSON.stdout, `{"name":"cld",`) {
		t.Errorf("--json --help: stdout %q, want JSON help", asJSON.stdout)
	}
}
