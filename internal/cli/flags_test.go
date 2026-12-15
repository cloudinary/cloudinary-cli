package cli

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spf13/cobra"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

func TestResolveMode(t *testing.T) {
	t.Parallel()
	fields := []string{"id", "size"}
	cases := []struct {
		name string
		opts runctx.Options
		want outputMode
	}{
		{"no flags", runctx.Options{}, modeTable},
		{"--json", runctx.Options{JSON: true}, modeJSON},
		{"--ndjson", runctx.Options{NDJSON: true}, modeNDJSON},
		{"-q", runctx.Options{IDs: true}, modeIDs},
		{"-0", runctx.Options{Null: true}, modeNull},
		{"-q -0", runctx.Options{IDs: true, Null: true}, modeNull},
		{"--jq", runctx.Options{JQ: ".id", JQSet: true}, modeJSON},
		{"--jq --json", runctx.Options{JSON: true, JQ: ".id", JQSet: true}, modeJSON},
		{"--fields", runctx.Options{Fields: fields, FieldsSet: true}, modeTable},
		{"--fields --json", runctx.Options{Fields: fields, FieldsSet: true, JSON: true}, modeJSON},
		{"--fields --ndjson", runctx.Options{Fields: fields, FieldsSet: true, NDJSON: true}, modeNDJSON},
		{"--fields --jq", runctx.Options{Fields: fields, FieldsSet: true, JQ: ".", JQSet: true}, modeJSON},
		{"other flags", runctx.Options{Quiet: true, NoInput: true, Yes: true, DryRun: true}, modeTable},
	}
	for _, c := range cases {
		got, err := resolveMode(c.opts)
		if err != nil || got != c.want {
			t.Errorf("%s: got mode %d, err %v; want mode %d", c.name, got, err, c.want)
		}
	}
}

func TestResolveModeRejects(t *testing.T) {
	t.Parallel()
	const (
		oneFix    = "Pass only one of --json, --ndjson and -q."
		jqFix     = "Use --jq on its own; it implies --json."
		fieldsFix = "Drop --fields, or use --json with --fields."
	)
	info, ok := clierr.Lookup(clierr.Usage)
	if !ok {
		t.Fatal("USAGE is not in the registry")
	}
	fields := []string{"id"}
	cases := []struct {
		name    string
		opts    runctx.Options
		message string
		fix     string
	}{
		{"--json --ndjson", runctx.Options{JSON: true, NDJSON: true}, "--json and --ndjson cannot be used together.", oneFix},
		{"--json -q", runctx.Options{JSON: true, IDs: true}, "--json and -q cannot be used together.", oneFix},
		{"--json -0", runctx.Options{JSON: true, Null: true}, "--json and -0 cannot be used together.", oneFix},
		{"--json -q -0", runctx.Options{JSON: true, IDs: true, Null: true}, "--json and -q cannot be used together.", oneFix},
		{"--ndjson -q", runctx.Options{NDJSON: true, IDs: true}, "--ndjson and -q cannot be used together.", oneFix},
		{"--ndjson -0", runctx.Options{NDJSON: true, Null: true}, "--ndjson and -0 cannot be used together.", oneFix},
		{"--jq --ndjson", runctx.Options{JQ: ".", JQSet: true, NDJSON: true}, "--jq and --ndjson cannot be used together.", jqFix},
		{"--jq -q", runctx.Options{JQ: ".", JQSet: true, IDs: true}, "--jq and -q cannot be used together.", jqFix},
		{"--jq -0", runctx.Options{JQ: ".", JQSet: true, Null: true}, "--jq and -0 cannot be used together.", jqFix},
		{"--jq --json --ndjson", runctx.Options{JQ: ".", JQSet: true, JSON: true, NDJSON: true}, "--jq and --ndjson cannot be used together.", jqFix},
		{"--fields -q", runctx.Options{Fields: fields, FieldsSet: true, IDs: true}, "--fields and -q cannot be used together.", fieldsFix},
		{"--fields -0", runctx.Options{Fields: fields, FieldsSet: true, Null: true}, "--fields and -0 cannot be used together.", fieldsFix},
		{"--json --ndjson -q", runctx.Options{JSON: true, NDJSON: true, IDs: true}, "--json, --ndjson and -q cannot be used together.", oneFix},
		{"--jq --ndjson -0", runctx.Options{JQ: ".", JQSet: true, NDJSON: true, Null: true}, "--jq, --ndjson and -0 cannot be used together.", jqFix},
		// The one-of-three conflict is checked before --fields.
		{"--fields --json -q", runctx.Options{Fields: fields, FieldsSet: true, JSON: true, IDs: true}, "--json and -q cannot be used together.", oneFix},
	}
	for _, c := range cases {
		mode, err := resolveMode(c.opts)
		var e *clierr.Error
		if !errors.As(err, &e) {
			t.Errorf("%s: got mode %d, err %v; want a *clierr.Error", c.name, mode, err)
			continue
		}
		if e.Code != clierr.Usage || e.Message != c.message || e.Fix != c.fix {
			t.Errorf("%s: got %s %q fix %q; want USAGE %q fix %q", c.name, e.Code, e.Message, e.Fix, c.message, c.fix)
		}
		if e.Fix == "" || e.Fix == info.Fix {
			t.Errorf("%s: fix %q is empty or the registry's generic fix", c.name, e.Fix)
		}
	}
}

// mustNotRun is a test command that counts its calls; the conflict tests expect none.
func mustNotRun(use string, calls *atomic.Int32) *cobra.Command {
	return command(use, "Must not run.", func(*runctx.Context, []string) (output.Result, error) {
		calls.Add(1)
		return sampleObject(), nil
	})
}

func TestConflictsFailBeforeTheCommandRuns(t *testing.T) {
	t.Parallel()
	const (
		jsonNDJSON = `{"ok":false,"error":{"code":"USAGE","exit_code":2,"message":"--json and --ndjson cannot be used together.","fix":"Pass only one of --json, --ndjson and -q."}}` + "\n"
		ndjsonQ    = "--ndjson and -q cannot be used together.\nCode: USAGE\nFix: Pass only one of --json, --ndjson and -q.\n"
	)
	cases := []struct {
		args []string
		want result
	}{
		{[]string{"x", "--json", "--ndjson"}, result{stderr: jsonNDJSON, code: 2}},
		{[]string{"--json", "--ndjson", "x"}, result{stderr: jsonNDJSON, code: 2}},
		{[]string{"--json", "x", "--ndjson"}, result{stderr: jsonNDJSON, code: 2}},
		{[]string{"x", "--ndjson", "-q"}, result{stderr: ndjsonQ, code: 2}},
		{[]string{"--ndjson", "-q", "x"}, result{stderr: ndjsonQ, code: 2}},
		{[]string{"x", "--fields", "id", "-0"}, result{
			stderr: "--fields and -0 cannot be used together.\nCode: USAGE\nFix: Drop --fields, or use --json with --fields.\n", code: 2,
		}},
	}
	for _, c := range cases {
		var calls atomic.Int32
		check(t, strings.Join(c.args, " "), runArgs(c.args, mustNotRun("x", &calls)), c.want)
		if n := calls.Load(); n != 0 {
			t.Errorf("%q: the command ran %d times", c.args, n)
		}
	}
}

func TestInvalidJQFailsBeforeTheCommandRuns(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"x", "--jq", ".["}, {"--jq", ".[", "x"}} {
		var calls atomic.Int32
		got := runArgs(args, mustNotRun("x", &calls))
		if n := calls.Load(); n != 0 {
			t.Errorf("%q: the command ran %d times", args, n)
		}
		if got.code != 2 || got.stdout != "" {
			t.Errorf("%q: exit %d, stdout %q; want exit 2 and empty stdout", args, got.code, got.stdout)
		}
		// --jq implies --json, so stderr is exactly one summary line.
		if !strings.HasPrefix(got.stderr, `{"ok":false,"error":{"code":"USAGE","exit_code":2,`) ||
			strings.Count(got.stderr, "\n") != 1 || !strings.HasSuffix(got.stderr, "}\n") {
			t.Errorf("%q: stderr %q; want one USAGE summary line", args, got.stderr)
		}
	}
}

func TestValidModesStillRun(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"x"}, {"x", "--json"}, {"x", "--jq", "."}, {"x", "--json", "--jq", "."}, {"x", "--fields", "id"}} {
		var calls atomic.Int32
		runArgs(args, mustNotRun("x", &calls))
		if n := calls.Load(); n != 1 {
			t.Errorf("%q: the command ran %d times, want 1", args, n)
		}
	}
	// --jq turns the summary line on even without --json.
	got := runArgs([]string{"x", "--jq", "."}, returning("x", sampleObject(), nil))
	if got.code != 0 || got.stderr != `{"ok":true}`+"\n" {
		t.Errorf("--jq: exit %d, stderr %q; want exit 0 and the summary line", got.code, got.stderr)
	}
}

// An explicitly empty --jq or --fields is USAGE, never read as the flag being absent, and the
// command does not run; on the help path too.
func TestEmptyJQAndFieldsRejected(t *testing.T) {
	t.Parallel()
	const (
		jqMessage     = "--jq needs an expression."
		jqFix         = "Pass an expression, for example --jq '.[0]'."
		fieldsMessage = "--fields needs at least one field."
	)
	fieldsFix := func(declared string) string {
		return "Pass one or more field names, comma-separated. Valid fields: " + declared + "."
	}
	commands := []struct {
		name     string
		args     []string
		declared string
	}{
		{"errors", []string{"errors"}, "code, exit_code, meaning, fix"},
		{"version", []string{"--version"}, "version, commit, date"},
		{"debug contract", []string{"debug", "contract"}, "id, name, size, note"},
		{"help", []string{"--help"}, "version, commit, date"},
		{"command help", []string{"errors", "--help"}, "code, exit_code, meaning, fix"},
	}
	empties := []struct {
		name    string
		args    []string
		message string
		isJQ    bool
	}{
		{"--jq ''", []string{"--jq", ""}, jqMessage, true},
		{"--jq=", []string{"--jq="}, jqMessage, true},
		{"--jq ' '", []string{"--jq", " "}, jqMessage, true},
		{"--fields=", []string{"--fields="}, fieldsMessage, false},
		{"--fields ''", []string{"--fields", ""}, fieldsMessage, false},
	}
	for _, c := range commands {
		for _, e := range empties {
			for _, jsonOn := range []bool{false, true} {
				args := append(append([]string{}, c.args...), e.args...)
				if jsonOn {
					args = append(args, "--json")
				}
				name := strings.Join(args, " ")
				fix := jqFix
				if !e.isJQ {
					fix = fieldsFix(c.declared)
				}
				var want result
				if jsonOn || e.isJQ { // --jq implies --json
					want = result{stderr: `{"ok":false,"error":{"code":"USAGE","exit_code":2,"message":"` + e.message +
						`","fix":"` + fix + `"}}` + "\n", code: 2}
				} else {
					want = result{stderr: e.message + "\nCode: USAGE\nFix: " + fix + "\n", code: 2}
				}
				got := runArgs(args)
				check(t, name, got, want)
				if jsonOn || e.isJQ {
					if err := checkSummaryLine(strings.TrimSuffix(got.stderr, "\n")); err != nil {
						t.Errorf("%s: summary line: %v", name, err)
					}
				}
			}
		}
	}

	// The command function is not called.
	for _, e := range empties {
		for _, extra := range [][]string{nil, {"--json"}} {
			args := append(append([]string{"x"}, e.args...), extra...)
			var calls atomic.Int32
			got := runArgs(args, mustNotRun("x", &calls))
			if n := calls.Load(); n != 0 {
				t.Errorf("%q: the command ran %d times", args, n)
			}
			if got.code != 2 || got.stdout != "" || !strings.Contains(got.stderr, e.message) {
				t.Errorf("%q: exit %d, stdout %q, stderr %q; want 2, empty, %q", args, got.code, got.stdout, got.stderr, e.message)
			}
		}
	}

	// --fields with only a comma names an empty field: still "Unknown field".
	check(t, "--fields ,", runArgs([]string{"errors", "--fields", ","}), result{
		stderr: "Unknown field \"\".\nCode: USAGE\nFix: Valid fields: code, exit_code, meaning, fix.\n", code: 2})
}
