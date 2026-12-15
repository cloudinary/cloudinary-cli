package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/debugcmd"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/style"
)

// contractEnvs are the environments every contract run is repeated in. Each
// name is what a failure message shows.
var contractEnvs = []struct {
	name string
	env  map[string]string
}{
	{"none", nil},
	{"CI=true", map[string]string{"CI": "true"}},
	{"CI=1", map[string]string{"CI": "1"}},
	{"NO_COLOR=1", map[string]string{"NO_COLOR": "1"}},
	{"CLD_NO_SUMMARY=1", map[string]string{"CLD_NO_SUMMARY": "1"}},
	{"TERM=dumb", map[string]string{"TERM": "dumb"}},
	{"CI=true NO_COLOR=1", map[string]string{"CI": "true", "NO_COLOR": "1"}},
}

// registryCodes returns the error codes of the registry, in order.
func registryCodes() []string {
	var codes []string
	for _, info := range clierr.All() {
		codes = append(codes, string(info.Code))
	}
	return codes
}

// jsonObjects reports whether data is a JSON array of n objects that each have
// exactly the given keys, in order, followed by exactly one newline.
func jsonObjects(data string, n int, keys []string) error {
	body, ok := strings.CutSuffix(data, "\n")
	if !ok || strings.HasSuffix(body, "\n") {
		return fmt.Errorf("does not end in exactly one newline")
	}
	var raw []json.RawMessage
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		return fmt.Errorf("not one JSON array: %v", err)
	}
	if len(raw) != n {
		return fmt.Errorf("%d elements, want %d", len(raw), n)
	}
	for i, elem := range raw {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(elem, &obj); err != nil {
			return fmt.Errorf("element %d is not a JSON object: %v", i, err)
		}
		if len(obj) != len(keys) {
			return fmt.Errorf("element %d has %d keys, want %v", i, len(obj), keys)
		}
		for _, k := range keys {
			if _, ok := obj[k]; !ok {
				return fmt.Errorf("element %d lacks key %q", i, k)
			}
		}
	}
	return nil
}

// tableLines reports whether data is a table of a header starting with CODE
// and one row per registry code.
func tableLines(data string) error {
	lines := strings.Split(strings.TrimSuffix(data, "\n"), "\n")
	if len(lines) != len(clierr.All())+1 {
		return fmt.Errorf("%d lines, want %d", len(lines), len(clierr.All())+1)
	}
	if !strings.HasPrefix(lines[0], "CODE") {
		return fmt.Errorf("first line %q does not start with CODE", lines[0])
	}
	return nil
}

// TestContractStdoutIdentity runs `cld errors` in every output mode, in every
// combination of terminal states and in several environments, and requires
// stdout to be byte-identical and to carry nothing but data.
func TestContractStdoutIdentity(t *testing.T) {
	t.Parallel()
	const okLine = `{"ok":true}`
	codes := registryCodes()
	allKeys := []string{"code", "exit_code", "meaning", "fix"}
	modes := []struct {
		name    string
		args    []string
		golden  string // empty: the reference is the first run
		summary bool   // --json mode: the summary line goes to stderr
		shape   func(string) error
	}{
		{"table", []string{"errors"}, "table.golden", false, tableLines},
		{"json", []string{"errors", "--json"}, "json.golden", true, func(s string) error {
			return jsonObjects(s, len(codes), allKeys)
		}},
		{"ndjson", []string{"errors", "--ndjson"}, "ndjson.golden", false, func(s string) error {
			lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
			if len(lines) != len(codes) {
				return fmt.Errorf("%d lines, want %d", len(lines), len(codes))
			}
			for i, line := range lines {
				var obj map[string]json.RawMessage
				if err := json.Unmarshal([]byte(line), &obj); err != nil {
					return fmt.Errorf("line %d is not a JSON object: %v", i, err)
				}
			}
			return nil
		}},
		{"ids", []string{"errors", "-q"}, "ids.golden", false, func(s string) error {
			if got := strings.Split(strings.TrimSuffix(s, "\n"), "\n"); !slices.Equal(got, codes) {
				return fmt.Errorf("IDs %q, want %q", got, codes)
			}
			return nil
		}},
		{"null", []string{"errors", "-0"}, "null.golden", false, func(s string) error {
			if strings.Contains(s, "\n") {
				return fmt.Errorf("contains a newline")
			}
			body, ok := strings.CutSuffix(s, "\x00")
			if !ok {
				return fmt.Errorf("does not end in NUL")
			}
			if got := strings.Split(body, "\x00"); !slices.Equal(got, codes) {
				return fmt.Errorf("IDs %q, want %q", got, codes)
			}
			return nil
		}},
		{"fields", []string{"errors", "--fields", "code,exit_code"}, "fields.golden", false, tableLines},
		{"jq", []string{"errors", "--jq", ".[0].code"}, "jq.golden", true, func(s string) error {
			if s != `"INTERNAL"`+"\n" {
				return fmt.Errorf("got %q, want %q", s, `"INTERNAL"`+"\n")
			}
			return nil
		}},
		{"fields json", []string{"errors", "--fields", "code,exit_code", "--json"}, "", true, func(s string) error {
			return jsonObjects(s, len(codes), []string{"code", "exit_code"})
		}},
	}
	for _, m := range modes {
		t.Run(m.name, func(t *testing.T) {
			t.Parallel()
			var want string
			if m.golden != "" {
				want = readGolden(t, "errors/"+m.golden)
			}
			for _, e := range contractEnvs {
				var stderrRef string
				for mask := 0; mask < 8; mask++ {
					where := fmt.Sprintf("%q, env %s, terminals %03b (stdin|stdout<<1|stderr<<2)", m.args, e.name, mask)
					rc, _, _ := runctx.NewTest("", e.env)
					rc.StdinIsTerminal, rc.StdoutIsTerminal, rc.StderrIsTerminal = mask&1 != 0, mask&2 != 0, mask&4 != 0
					got := runWith(context.Background(), rc, m.args)
					// A table on a terminal where styling is allowed (decided here from the
					// environment, not by the code under test) is the golden with its header row
					// bold: tests read no terminal width, so nothing is shortened. Everywhere else
					// stdout is the golden byte for byte.
					if (m.name == "table" || m.name == "fields") && styleAllowed(e.env, rc.StdoutIsTerminal) {
						if got.stdout != tableHeaderBold(want) {
							t.Errorf("%s: stdout is not the golden with a bold header\n got: %q\nwant: %q", where, got.stdout, tableHeaderBold(want))
						}
						got.stdout = style.Strip(got.stdout)
					}

					if got.code != 0 {
						t.Errorf("%s: exit %d, want 0; stderr %q", where, got.code, got.stderr)
						continue
					}
					if got.stdout == "" {
						t.Errorf("%s: empty stdout; stderr %q", where, got.stderr)
						continue
					}
					if want == "" {
						want = got.stdout
					} else if got.stdout != want {
						t.Errorf("%s: stdout differs from the reference\n got: %q\nwant: %q", where, got.stdout, want)
					}

					// Nothing but data on stdout.
					for _, bad := range []string{"14 error codes.", "No results.", "\x1b", "\r"} {
						if strings.Contains(got.stdout, bad) {
							t.Errorf("%s: stdout contains %q: %q", where, bad, got.stdout)
						}
					}
					if err := m.shape(got.stdout); err != nil {
						t.Errorf("%s: stdout is not what the mode promises: %v\n%q", where, err, got.stdout)
					}
					if m.summary && strings.Contains(got.stdout, okLine) {
						t.Errorf("%s: summary line on stdout: %q", where, got.stdout)
					}

					// CLD_NO_SUMMARY turns the summary line off, even with --json.
					if e.env["CLD_NO_SUMMARY"] != "" {
						if strings.Contains(got.stderr, `{"ok":`) {
							t.Errorf("%s: summary line on stderr: %q", where, got.stderr)
						}
					} else if m.summary && !strings.Contains(got.stderr, okLine) {
						t.Errorf("%s: summary line %s not on stderr: %q", where, okLine, got.stderr)
					}
					if mask == 0 {
						stderrRef = got.stderr
					} else if got.stderr != stderrRef {
						t.Errorf("%s: stderr differs across terminal states\n got: %q\nwant: %q", where, got.stderr, stderrRef)
					}
				}
			}
		})
	}
}

// contractTerminals are the terminal and CI states every error variant is repeated in; stdout,
// stderr and the exit code must not change across them.
var contractTerminals = []struct {
	name     string
	terminal bool
	ci       bool
}{
	{"no terminal", false, false},
	{"all terminals", true, false},
	{"CI=true", false, true},
	{"all terminals CI=true", true, true},
}

// errorVariant is one way of running a failing command: extra flags and environment, and what
// stderr must then hold for the code.
type errorVariant struct {
	name  string
	flags []string
	env   map[string]string
	check func(stderr, code string, exit int) error
}

// summaryOf parses a summary line that already passed checkSummaryLine.
type summaryOf struct {
	OK    bool `json:"ok"`
	Error *struct {
		Code       string  `json:"code"`
		ExitCode   int     `json:"exit_code"`
		Message    string  `json:"message"`
		Fix        string  `json:"fix"`
		HTTPStatus int     `json:"http_status"`
		APIMessage *string `json:"api_message"`
	} `json:"error"`
	Items *struct {
		Total, Succeeded, Failed int
	} `json:"items"`
}

// lastSummary checks that stderr ends with a valid summary line with ok false and returns it.
// With only, the summary line must be the whole of stderr.
func lastSummary(stderr string, only bool) (summaryOf, error) {
	var s summaryOf
	body, ok := strings.CutSuffix(stderr, "\n")
	if !ok {
		return s, fmt.Errorf("stderr does not end in a newline: %q", stderr)
	}
	lines := strings.Split(body, "\n")
	if only && len(lines) != 1 {
		return s, fmt.Errorf("stderr has %d lines, want only the summary line: %q", len(lines), stderr)
	}
	last := lines[len(lines)-1]
	if err := checkSummaryLine(last); err != nil {
		return s, fmt.Errorf("last stderr line %q breaks the schema: %v", last, err)
	}
	if err := json.Unmarshal([]byte(last), &s); err != nil {
		return s, fmt.Errorf("last stderr line %q: %v", last, err)
	}
	if s.OK || s.Error == nil {
		return s, fmt.Errorf("last stderr line %q is not a failure", last)
	}
	return s, nil
}

// noSummaryLine reports a stderr line that parses as a JSON object with an "ok" key.
func noSummaryLine(stderr string) error {
	for _, line := range strings.Split(stderr, "\n") {
		var obj map[string]json.RawMessage
		if json.Unmarshal([]byte(line), &obj) == nil {
			if _, has := obj["ok"]; has {
				return fmt.Errorf("summary line on stderr: %q", line)
			}
		}
	}
	return nil
}

// errorText checks stderr is the plain failure text: the message, a Code: line and a Fix: line
// with a real fix, and no summary line.
func errorText(stderr, code string) error {
	if err := noSummaryLine(stderr); err != nil {
		return err
	}
	body, ok := strings.CutSuffix(stderr, "\n")
	if !ok {
		return fmt.Errorf("stderr does not end in a newline: %q", stderr)
	}
	lines := strings.Split(body, "\n")
	if len(lines) != 3 {
		return fmt.Errorf("stderr has %d lines, want message, Code: and Fix: %q", len(lines), stderr)
	}
	if strings.TrimSpace(lines[0]) == "" {
		return fmt.Errorf("empty message line: %q", stderr)
	}
	if lines[1] != "Code: "+code {
		return fmt.Errorf("second line %q, want %q", lines[1], "Code: "+code)
	}
	fix, ok := strings.CutPrefix(lines[2], "Fix: ")
	if !ok || strings.TrimSpace(fix) == "" || strings.Contains(fix, "Shown per case") {
		return fmt.Errorf("third line %q is not a real fix", lines[2])
	}
	return nil
}

// errorVariants are the five ways TestContractErrors runs each code.
var errorVariants = []errorVariant{
	{"text", nil, nil, func(stderr, code string, _ int) error { return errorText(stderr, code) }},
	{"--json", []string{"--json"}, nil, func(stderr, code string, exit int) error {
		s, err := lastSummary(stderr, true)
		if err != nil {
			return err
		}
		if s.Error.Code != code || s.Error.ExitCode != exit || strings.TrimSpace(s.Error.Fix) == "" ||
			strings.Contains(s.Error.Fix, "Shown per case") {
			return fmt.Errorf("summary error %+v, want code %s, exit_code %d and a real fix", *s.Error, code, exit)
		}
		return nil
	}},
	{"--quiet", []string{"--quiet"}, nil, func(stderr, code string, _ int) error { return errorText(stderr, code) }},
	{"--json --quiet", []string{"--json", "--quiet"}, nil, func(stderr, _ string, _ int) error {
		if stderr != "" {
			return fmt.Errorf("stderr not empty: %q", stderr)
		}
		return nil
	}},
	{"--json CLD_NO_SUMMARY=1", []string{"--json"}, map[string]string{"CLD_NO_SUMMARY": "1"},
		func(stderr, code string, _ int) error { return errorText(stderr, code) }},
}

// TestContractErrors produces every registry code with `cld debug contract --fail` in every
// output variant, terminal state and CI setting, and requires empty stdout, the registry's exit
// code everywhere, the failure text without --json, exactly the summary line with --json and
// nothing with --json --quiet.
func TestContractErrors(t *testing.T) {
	t.Parallel()
	for _, info := range clierr.All() {
		code := string(info.Code)
		t.Run(code, func(t *testing.T) {
			t.Parallel()
			for _, v := range errorVariants {
				args := append([]string{"debug", "contract", "--fail", code}, v.flags...)
				var stderrRef string
				for i, term := range contractTerminals {
					env := map[string]string{}
					for k, val := range v.env {
						env[k] = val
					}
					if term.ci {
						env["CI"] = "true"
					}
					where := fmt.Sprintf("code %s, variant %s, %s (%q)", code, v.name, term.name, args)
					rc, _, _ := runctx.NewTest("", env)
					rc.StdinIsTerminal, rc.StdoutIsTerminal, rc.StderrIsTerminal = term.terminal, term.terminal, term.terminal
					styled := runWith(context.Background(), rc, args)
					// Stderr is exact wherever the promise is (no terminal, CI, NO_COLOR,
					// TERM=dumb,
					// --json); only an error on a stderr that may be styled is compared unstyled.
					got := styled
					if styleAllowed(env, term.terminal) && !machineMode(args) {
						got = unstyled(styled)
						if strings.Contains(got.stderr, "\x1b") {
							t.Errorf("%s: an escape that is not SGR: %q", where, styled.stderr)
						}
					}

					if got.stdout != "" {
						t.Errorf("%s: stdout not empty: %q", where, got.stdout)
					}
					// The registry's exit code, whatever the variant.
					if got.code != info.ExitCode {
						t.Errorf("%s: exit %d, want %d; stderr %q", where, got.code, info.ExitCode, got.stderr)
					}
					if err := v.check(got.stderr, code, info.ExitCode); err != nil {
						t.Errorf("%s: %v", where, err)
					}
					if i == 0 {
						stderrRef = got.stderr
					} else if got.stderr != stderrRef {
						t.Errorf("%s: stderr differs from %s\n got: %q\nwant: %q", where, contractTerminals[0].name, got.stderr, stderrRef)
					}
				}
			}
		})
	}
}

// TestContractErrorsHTTP builds each row of the HTTP status mapping and requires the summary
// line to carry the status and the server's message.
func TestContractErrorsHTTP(t *testing.T) {
	t.Parallel()
	rows := []struct {
		status int
		code   clierr.Code
	}{
		{401, clierr.AuthInvalid}, {403, clierr.Forbidden}, {404, clierr.NotFound}, {409, clierr.Conflict},
		{420, clierr.RateLimited}, {429, clierr.RateLimited}, {400, clierr.API}, {422, clierr.API},
		{500, clierr.API}, {503, clierr.API},
	}
	for _, r := range rows {
		args := []string{"debug", "contract", "--fail", string(r.code), "--http-status", fmt.Sprint(r.status), "--json"}
		where := fmt.Sprintf("code %s, HTTP %d, variant --json, env none (%q)", r.code, r.status, args)
		got := runArgs(args)
		if got.stdout != "" {
			t.Errorf("%s: stdout not empty: %q", where, got.stdout)
		}
		if want := clierr.ExitCode(r.code); got.code != want {
			t.Errorf("%s: exit %d, want %d; stderr %q", where, got.code, want, got.stderr)
		}
		s, err := lastSummary(got.stderr, true)
		if err != nil {
			t.Errorf("%s: %v", where, err)
			continue
		}
		if s.Error.Code != string(r.code) || s.Error.ExitCode != clierr.ExitCode(r.code) ||
			s.Error.HTTPStatus != r.status || s.Error.APIMessage == nil {
			t.Errorf("%s: summary error %+v, want code %s, http_status %d and an api_message", where, *s.Error, r.code, r.status)
		}
	}
}

// TestContractPartial runs a batch with failed items: the item outcomes go to stdout, the
// PARTIAL error to stderr, and the exit code is 11 in every variant.
func TestContractPartial(t *testing.T) {
	t.Parallel()
	base := []string{"debug", "contract", "--batch", "5", "--fail-items", "2"}
	const exit = 11
	run := func(variant string, flags ...string) result {
		args := append(slices.Clone(base), flags...)
		got := runArgs(args)
		if got.code != exit {
			t.Errorf("code PARTIAL, variant %s, env none (%q): exit %d, want %d; stderr %q", variant, args, got.code, exit, got.stderr)
		}
		return got
	}

	js := run("--json", "--json")
	if err := jsonObjects(js.stdout, 5, []string{"id", "ok", "error"}); err != nil {
		t.Errorf("code PARTIAL, variant --json: stdout is not the 5 outcomes: %v\n%q", err, js.stdout)
	}
	s, err := lastSummary(js.stderr, true)
	switch {
	case err != nil:
		t.Errorf("code PARTIAL, variant --json: %v", err)
	case s.Error.Code != "PARTIAL" || s.Error.ExitCode != exit || s.Items == nil ||
		s.Items.Total != 5 || s.Items.Succeeded != 3 || s.Items.Failed != 2:
		t.Errorf("code PARTIAL, variant --json: summary %+v, items %+v; want PARTIAL, 11, 5/3/2", *s.Error, s.Items)
	}

	text := run("text")
	if lines := strings.Split(strings.TrimSuffix(text.stdout, "\n"), "\n"); len(lines) != 6 {
		t.Errorf("code PARTIAL, variant text: stdout is not a header and 5 rows: %q", text.stdout)
	}
	// The message, Code: and Fix: lines, then one warning per failed item: the reason for each
	// failure reaches stderr whatever stdout shows.
	head, failures, _ := strings.Cut(text.stderr, "Warning: Failed: ")
	if err := errorText(head, "PARTIAL"); err != nil {
		t.Errorf("code PARTIAL, variant text: %v", err)
	}
	// The two share a code and message: one line.
	if want := "2 items (item-4, item-5): NOT_FOUND: Simulated item failure.\n"; failures != want {
		t.Errorf("code PARTIAL, variant text: failed items %q, want %q", failures, want)
	}

	quiet := run("--json --quiet", "--json", "--quiet")
	if quiet.stdout != js.stdout {
		t.Errorf("code PARTIAL, variant --json --quiet: stdout %q, want the --json stdout %q", quiet.stdout, js.stdout)
	}
	if quiet.stderr != "" {
		t.Errorf("code PARTIAL, variant --json --quiet: stderr not empty: %q", quiet.stderr)
	}
}

// TestContractFailuresOutsideCommands requires a valid failure summary line as the last stderr
// line for failures that happen before or around a command, with --json.
func TestContractFailuresOutsideCommands(t *testing.T) {
	t.Parallel()
	explode := func() *cobra.Command {
		return command("explode", "Panics.", func(*runctx.Context, []string) (output.Result, error) {
			panic("kaboom")
		})
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	cases := []struct {
		name  string
		ctx   context.Context
		args  []string
		extra func() *cobra.Command
		code  clierr.Code
	}{
		{"unknown command", context.Background(), []string{"nope", "--json"}, nil, clierr.Usage},
		{"unknown flag", context.Background(), []string{"errors", "--nope", "--json"}, nil, clierr.Usage},
		{"flag conflict", context.Background(), []string{"errors", "--json", "-q"}, nil, clierr.Usage},
		{"invalid --jq", context.Background(), []string{"errors", "--jq", ".["}, nil, clierr.Usage},
		{"panic", context.Background(), []string{"explode", "--json"}, explode, clierr.Internal},
		{"cancelled context", cancelled, []string{"errors", "--json"}, nil, clierr.Cancelled},
	}
	for _, c := range cases {
		where := fmt.Sprintf("%s, variant --json, env none (%q)", c.name, c.args)
		rc, _, _ := runctx.NewTest("", nil)
		var extra []*cobra.Command
		if c.extra != nil {
			extra = append(extra, c.extra())
		}
		got := runWith(c.ctx, rc, c.args, extra...)
		if got.stdout != "" {
			t.Errorf("%s: stdout not empty: %q", where, got.stdout)
		}
		if want := clierr.ExitCode(c.code); got.code != want {
			t.Errorf("%s: exit %d, want %d; stderr %q", where, got.code, want, got.stderr)
		}
		s, err := lastSummary(got.stderr, false)
		if err != nil {
			t.Errorf("%s: %v", where, err)
			continue
		}
		if s.Error.Code != string(c.code) || s.Error.ExitCode != got.code {
			t.Errorf("%s: summary error %+v, want code %s and exit_code %d", where, *s.Error, c.code, got.code)
		}
	}
}

// nonInteractiveConditions are the conditions in which a run must never prompt: stdin
// not a terminal, --no-input, --non-interactive, CI=true and CI=1. Each but the first is tried
// with no terminal and with every stream a terminal, so only the opt-out makes it non-interactive.
func nonInteractiveConditions() []struct {
	name     string
	terminal bool
	env      map[string]string
	flags    []string
} {
	type cond = struct {
		name     string
		terminal bool
		env      map[string]string
		flags    []string
	}
	conds := []cond{{"stdin not a terminal", false, nil, nil}}
	for _, terminal := range []bool{false, true} {
		suffix := ", no terminal"
		if terminal {
			suffix = ", all terminals"
		}
		conds = append(conds,
			cond{"--no-input" + suffix, terminal, nil, []string{"--no-input"}},
			cond{"--non-interactive" + suffix, terminal, nil, []string{"--non-interactive"}},
			cond{"CI=true" + suffix, terminal, map[string]string{"CI": "true"}, nil},
			cond{"CI=1" + suffix, terminal, map[string]string{"CI": "1"}, nil},
		)
	}
	return conds
}

// TestContractNonInteractive runs `cld debug contract --ask` in every non-interactive condition,
// with and without --json, and requires USAGE (exit 2), empty stdout and a fix naming --name;
// with --name it must succeed in each of them, and in an interactive run it must prompt on
// stderr and take the answer.
//
// Such a run must return within 1 second and never read stdin. The stdin here
// fails the test if it is read at all, which is the stronger property: a run that never reads
// stdin cannot wait on it, so no timer is used. The end-to-end checks time the real binary.
func TestContractNonInteractive(t *testing.T) {
	t.Parallel()
	for _, c := range nonInteractiveConditions() {
		for _, jsonOn := range []bool{false, true} {
			args := append([]string{"debug", "contract", "--ask"}, c.flags...)
			if jsonOn {
				args = append(args, "--json")
			}
			where := fmt.Sprintf("%s (%q)", c.name, args)
			got := askRun(t, c.terminal, c.env, args[2:]...)

			if got.code != 2 {
				t.Errorf("%s: exit %d, want 2; stderr %q", where, got.code, got.stderr)
			}
			if got.stdout != "" {
				t.Errorf("%s: stdout not empty: %q", where, got.stdout)
			}
			if jsonOn {
				s, err := lastSummary(got.stderr, true)
				if err != nil {
					t.Errorf("%s: %v", where, err)
					continue
				}
				if s.Error.Code != "USAGE" || s.Error.ExitCode != 2 || !strings.Contains(s.Error.Fix, "--name") {
					t.Errorf("%s: summary error %+v, want USAGE, exit_code 2 and a fix naming --name", where, *s.Error)
				}
				continue
			}
			if err := errorText(got.stderr, "USAGE"); err != nil {
				t.Errorf("%s: %v", where, err)
			} else if fix := strings.Split(strings.TrimSuffix(got.stderr, "\n"), "\n")[2]; !strings.Contains(fix, "--name") {
				t.Errorf("%s: fix %q does not name --name", where, fix)
			}
		}

		// The flag that supplies the answer: proceeds without reading stdin.
		for _, extra := range [][]string{nil, {"--json"}} {
			args := append(append([]string{"--ask", "--name", "x"}, c.flags...), extra...)
			where := fmt.Sprintf("%s, --name given (%q)", c.name, args)
			got := askRun(t, c.terminal, c.env, args...)
			if got.code != 0 {
				t.Errorf("%s: exit %d, want 0; stderr %q", where, got.code, got.stderr)
			}
			if got.stdout == "" {
				t.Errorf("%s: no data on stdout; stderr %q", where, got.stderr)
			}
		}
	}

	// Interactive: stdin is a terminal and nothing opts out, so the question is asked on stderr
	// and the typed answer is used.
	for _, extra := range [][]string{nil, {"--json"}} {
		args := debugArgs(append([]string{"--ask"}, extra...)...)
		rc, _, _ := runctx.NewTest("x\n", nil)
		rc.StdinIsTerminal, rc.StdoutIsTerminal, rc.StderrIsTerminal = true, true, true
		got := runWith(context.Background(), rc, args)
		where := fmt.Sprintf("interactive (%q)", args)
		if got.code != 0 {
			t.Errorf("%s: exit %d, want 0; stderr %q", where, got.code, got.stderr)
		}
		if !strings.HasPrefix(got.stderr, "Name: ") {
			t.Errorf("%s: stderr %q does not start with the prompt \"Name: \"", where, got.stderr)
		}
		if !strings.Contains(got.stdout, "Hello, x.") {
			t.Errorf("%s: stdout %q does not greet the typed name", where, got.stdout)
		}
	}
}

// contractMaskURL is the CLOUDINARY_URL of the masking contract runs; it is fake.
const contractMaskURL = "cloudinary://333333333333333:fakeCONTRACTurlSECRET0013@democloud"

// contractMaskAPISecret is the CLOUDINARY_API_SECRET of the masking contract runs; it is fake,
// and has a quote, a backslash and a control character, which JSON escapes.
const contractMaskAPISecret = "fakeCONTRACT\"api\\SECRET\x01ctl"

// TestContractMasking runs `cld debug contract --emit-secret` in every output mode, with --fail
// for every registry code and with a failing batch, in every terminal state, with
// CLOUDINARY_URL set to a fake URL and CLOUDINARY_API_SECRET to a fake value that JSON escapes.
// None of the planted values (the secret the command registers, the URL it builds and that
// URL's secret part, the CLOUDINARY_URL value and its secret part, the CLOUDINARY_API_SECRET
// value), as is or in any escaped form, may appear on either stream, and --emit-secret must
// not change the exit code.
func TestContractMasking(t *testing.T) {
	t.Parallel()
	urlSecret, _ := strings.CutPrefix(contractMaskURL, "cloudinary://333333333333333:")
	urlSecret, _, _ = strings.Cut(urlSecret, "@")
	planted := []string{
		debugcmd.PlantedSecret, debugcmd.PlantedURL, "PLANTEDurlSECRETnotREAL99",
		contractMaskURL, urlSecret,
	}
	for _, v := range append(slices.Clone(planted), contractMaskAPISecret) {
		planted = append(planted, secretForms(v)...)
	}
	type run struct {
		name string
		args []string
	}
	var runs []run
	for _, m := range [][]string{
		nil, {"--json"}, {"--ndjson"}, {"-q"}, {"-0"}, {"--jq", "."}, {"--jq", ".[3].note"},
		{"--fields", "note,name"}, {"--fields", "id", "--json"}, {"--quiet"}, {"--json", "--quiet"},
	} {
		runs = append(runs, run{"mode " + strings.Join(m, " "), m})
	}
	for _, code := range registryCodes() {
		for _, v := range [][]string{nil, {"--json"}, {"--quiet"}, {"--json", "--quiet"}} {
			runs = append(runs, run{"--fail " + code + " " + strings.Join(v, " "), append([]string{"--fail", code}, v...)})
		}
	}
	for _, v := range [][]string{nil, {"--json"}, {"--ndjson"}, {"-q"}} {
		runs = append(runs, run{"batch " + strings.Join(v, " "), append([]string{"--batch", "3", "--fail-items", "2"}, v...)})
	}

	for _, r := range runs {
		for _, term := range contractTerminals {
			env := map[string]string{"CLOUDINARY_URL": contractMaskURL, "CLOUDINARY_API_SECRET": contractMaskAPISecret}
			if term.ci {
				env["CI"] = "true"
			}
			mk := func() *runctx.Context {
				rc, _, _ := runctx.NewTest("", env)
				rc.StdinIsTerminal, rc.StdoutIsTerminal, rc.StderrIsTerminal = term.terminal, term.terminal, term.terminal
				return rc
			}
			args := debugArgs(append([]string{"--emit-secret"}, r.args...)...)
			where := fmt.Sprintf("%s, %s (%q)", r.name, term.name, args)
			got := runWith(context.Background(), mk(), args)
			plain := runWith(context.Background(), mk(), debugArgs(r.args...))

			for _, v := range planted {
				if strings.Contains(got.stdout, v) {
					t.Errorf("%s: %q on stdout: %q", where, v, got.stdout)
				}
				if strings.Contains(got.stderr, v) {
					t.Errorf("%s: %q on stderr: %q", where, v, got.stderr)
				}
			}
			if got.code != plain.code {
				t.Errorf("%s: exit %d, but %d without --emit-secret; stderr %q", where, got.code, plain.code, got.stderr)
			}
			// The values were there to mask: something was replaced, unless the run prints
			// nothing that carries them (--json --quiet on failure has an empty stderr).
			if got.stdout+got.stderr != "" && !strings.Contains(got.stdout+got.stderr, "****") {
				t.Errorf("%s: nothing masked, so nothing was planted: stdout %q, stderr %q", where, got.stdout, got.stderr)
			}
			if slices.Contains(r.args, "--json") && !slices.Contains(r.args, "--quiet") {
				lines := strings.Split(strings.TrimSuffix(got.stderr, "\n"), "\n")
				if err := checkSummaryLine(lines[len(lines)-1]); err != nil {
					t.Errorf("%s: last stderr line breaks the schema after masking: %v", where, err)
				}
			}
		}
	}
}

// discoveryMax is the most commands allowed to reach a target, counting the first.
const discoveryMax = 3

// discovered is one command line run during a discovery walk: the step it was first reached
// at (1 is the starting command) and its result.
type discovered struct {
	step int
	res  result
}

// discover runs start in env, then, breadth first, every command line next derives from the
// output of a command already run, up to discoveryMax steps. It returns every line run, each
// with the step it was first reached at. Every line it runs comes from start or from next.
func discover(t *testing.T, env map[string]string, start string, next func(line string, res result) []string) map[string]discovered {
	t.Helper()
	found := map[string]discovered{}
	frontier := []string{start}
	for step := 1; step <= discoveryMax && len(frontier) > 0; step++ {
		var after []string
		for _, line := range frontier {
			if _, ok := found[line]; ok {
				continue
			}
			words := strings.Fields(line)
			if len(words) == 0 || words[0] != "cld" {
				t.Errorf("step %d: %q is not a cld command line", step, line)
				continue
			}
			// Dummy credentials and a fake API on top of env, so an example that calls the
			// API (cld whoami) runs offline; nothing else reads them.
			rc, _ := offlineTest(env)
			res := runWith(context.Background(), rc, words[1:])
			found[line] = discovered{step, res}
			after = append(after, next(line, res)...)
		}
		frontier = after
	}
	return found
}

// helpSection returns the entries under heading in text help: the indented lines after the
// line `heading:`, up to the first blank line, with the indent removed.
func helpSection(text, heading string) []string {
	var out []string
	in := false
	for _, l := range strings.Split(text, "\n") {
		switch {
		case l == heading+":":
			in = true
		case in && strings.HasPrefix(l, "  "):
			out = append(out, strings.TrimSpace(l))
		case in:
			return out
		}
	}
	return out
}

// helpNames returns the command names text help lists: the first word of each entry under
// Commands.
func helpNames(text string) []string {
	var names []string
	for _, l := range helpSection(text, "Commands") {
		names = append(names, strings.Fields(l)[0])
	}
	return names
}

// helpPointers returns the command lines text help points to in backticks (`cld errors`,
// `cld <command> --help`), with <command> replaced by each name the same help lists. A line
// left with a placeholder is dropped. perCommand are the lines made from a <command> pointer.
func helpPointers(text string) (all, perCommand []string) {
	parts := strings.Split(text, "`")
	for i := 1; i < len(parts); i += 2 {
		p := parts[i]
		switch {
		case !strings.HasPrefix(p, "cld"):
		case strings.Contains(p, "<command>"):
			for _, n := range helpNames(text) {
				perCommand = append(perCommand, strings.ReplaceAll(p, "<command>", n))
			}
		default:
			all = append(all, p)
		}
	}
	drop := func(s string) bool { return strings.Contains(s, "<") }
	all = slices.DeleteFunc(append(all, perCommand...), drop)
	return all, slices.DeleteFunc(perCommand, drop)
}

// textNext is what a reader of text help would run next: each listed command (from the
// usage line, `cld <command> [flags]`), each pointer and each example.
func textNext(_ string, res result) []string {
	if !strings.HasPrefix(res.stdout, "Usage:\n") {
		return nil
	}
	var out []string
	if usage := helpSection(res.stdout, "Usage"); len(usage) > 0 && strings.Contains(usage[0], "<command>") {
		tmpl := strings.TrimSpace(strings.TrimSuffix(usage[0], "[flags]"))
		for _, n := range helpNames(res.stdout) {
			out = append(out, strings.ReplaceAll(tmpl, "<command>", n))
		}
	}
	pointers, _ := helpPointers(res.stdout)
	out = append(out, pointers...)
	return append(out, helpSection(res.stdout, "Examples")...)
}

// jsonHelp parses stdout as a JSON help document; ok is false if it is not one.
func jsonHelp(stdout string) (doc helpDoc, ok bool) {
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil || doc.Name == "" || doc.Usage == "" {
		return helpDoc{}, false
	}
	return doc, true
}

// jsonNext is what a reader of JSON help would run next: each example, and the same help
// request (the line without the document's name, ` --help --json`) on each listed command.
func jsonNext(line string, res result) []string {
	doc, ok := jsonHelp(res.stdout)
	if !ok {
		return nil
	}
	request, ok := strings.CutPrefix(line, doc.Name+" ")
	if !ok {
		return slices.Clone(doc.Examples)
	}
	var out []string
	for _, c := range doc.Commands {
		out = append(out, c.Name+" "+request)
	}
	return append(out, doc.Examples...)
}

// checkReached requires target among found within discoveryMax steps, with exit 0 and data
// on stdout.
func checkReached(t *testing.T, where string, found map[string]discovered, target string) {
	t.Helper()
	d, ok := found[target]
	switch {
	case !ok:
		lines := slices.Sorted(maps.Keys(found))
		t.Errorf("%s: %q not reached in %d commands; ran %q", where, target, discoveryMax, lines)
	case d.res.code != 0 || d.res.stdout == "":
		t.Errorf("%s: %q (step %d): exit %d, stdout %q, stderr %q", where, target, d.step, d.res.code, d.res.stdout, d.res.stderr)
	}
}

// checkHiddenDebug fails if the walk ran or listed the hidden `debug` command.
func checkHiddenDebug(t *testing.T, where string, found map[string]discovered) {
	t.Helper()
	for line := range found {
		if w := strings.Fields(line); len(w) > 1 && w[1] == "debug" {
			t.Errorf("%s: hidden command reached: %q", where, line)
		}
	}
}

// TestContractDiscovery starts from `cld` with no prior knowledge and follows only what help
// prints: the commands it lists, the commands it points to and its examples. A successful
// `cld errors` and `cld --version` must each be reached in three commands or fewer, counting
// the first, through text help and through JSON help; every listed command must have help with
// an example whose first one works; the hidden `debug` command must not be found this way. Only the
// two targets are named here: every command run comes from help. Each walk runs in a fresh example
// directory (exampleDir), as examples name files there and may write some; it changes the working
// directory, so it is not parallel.
func TestContractDiscovery(t *testing.T) {
	targets := []string{"cld errors", "cld --version"}
	if root := commandTree(); !slices.ContainsFunc(root.Commands(), func(c *cobra.Command) bool { return c.Name() == "debug" && c.Hidden }) {
		t.Fatal("no hidden debug command: the hidden-command check below proves nothing")
	}

	for _, e := range contractEnvs {
		t.Run(e.name, func(t *testing.T) {
			t.Chdir(exampleDir(t))
			discoverIn(t, withExampleHome(t, e.env), e.name, targets)
		})
	}
}

// discoverIn is one environment of TestContractDiscovery.
func discoverIn(t *testing.T, env map[string]string, name string, targets []string) {
	t.Helper()
	// Text help.
	where := "text, env " + name
	found := discover(t, env, "cld", textNext)
	root := found["cld"].res
	if root.code != 0 || !strings.HasPrefix(root.stdout, "Usage:\n") {
		t.Fatalf("%s: `cld`: exit %d, stdout %q, stderr %q", where, root.code, root.stdout, root.stderr)
	}
	names := helpNames(root.stdout)
	if len(names) == 0 || slices.Contains(names, "debug") {
		t.Errorf("%s: root help lists %q; want commands, and not debug", where, names)
	}
	if !slices.ContainsFunc(helpSection(root.stdout, "Global flags"), func(l string) bool {
		return slices.Contains(strings.Fields(l), "--version")
	}) {
		t.Errorf("%s: --version is not among the global flags of root help", where)
	}
	// Each listed command's help, reached through the root's pointer, shows an example
	// that works.
	_, helpLines := helpPointers(root.stdout)
	if len(helpLines) != len(names) {
		t.Errorf("%s: root help points to help for %q, want one per listed command %q", where, helpLines, names)
	}
	for _, h := range helpLines {
		d := found[h]
		examples := helpSection(d.res.stdout, "Examples")
		if d.step != 2 || d.res.code != 0 || len(examples) == 0 {
			t.Errorf("%s: %q (step %d): exit %d, examples %q; want help with an example at step 2",
				where, h, d.step, d.res.code, examples)
			continue
		}
		if ex := found[examples[0]]; ex.res.code != 0 || ex.res.stdout == "" {
			t.Errorf("%s: first example %q of %q: exit %d, stdout %q, stderr %q",
				where, examples[0], h, ex.res.code, ex.res.stdout, ex.res.stderr)
		}
	}
	for _, target := range targets {
		checkReached(t, where, found, target)
	}
	checkHiddenDebug(t, where, found)

	// JSON help, in a fresh example directory: the text walk's examples wrote files.
	t.Chdir(exampleDir(t))
	where = "json, env " + name
	found = discover(t, env, "cld --help --json", jsonNext)
	doc, ok := jsonHelp(found["cld --help --json"].res.stdout)
	if !ok || len(doc.Commands) == 0 {
		t.Fatalf("%s: root JSON help lists no commands: %q", where, found["cld --help --json"].res.stdout)
	}
	for _, c := range doc.Commands {
		d := found[c.Name+" --help --json"]
		sub, ok := jsonHelp(d.res.stdout)
		if d.step != 2 || d.res.code != 0 || !ok || len(sub.Examples) == 0 {
			t.Errorf("%s: %q: step %d, exit %d, stdout %q; want JSON help with an example at step 2",
				where, c.Name, d.step, d.res.code, d.res.stdout)
			continue
		}
		if ex := found[sub.Examples[0]]; ex.res.code != 0 || ex.res.stdout == "" {
			t.Errorf("%s: first example %q of %q: exit %d, stdout %q, stderr %q",
				where, sub.Examples[0], c.Name, ex.res.code, ex.res.stdout, ex.res.stderr)
		}
	}
	for _, target := range targets {
		checkReached(t, where, found, target)
	}
	checkHiddenDebug(t, where, found)
}
