package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spf13/cobra"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// completedText is the plain stderr of a run whose command completed but whose output failed
// with a USAGE error carrying message and fix: the outcome line (none when outcome is
// empty), then the message, code and fix the runner builds around the output error.
func completedText(outcome, message, fix string) string {
	if outcome != "" {
		outcome += "\n"
	}
	return outcome + "The command completed, but its output failed: " + message + "\nCode: USAGE\n" +
		"Fix: The command's action is done; do not run it again to retry. " + fix +
		" To see the data, run a command that only reads it.\n"
}

// writing is a test command that writes a line to the file at path, unless the run is a dry
// run, and counts its calls. Its result has an outcome, a warning, a tip and a next action;
// extra is appended to the outcome (a secret, for the masking test).
func writing(path string, calls *atomic.Int32, extra string) *cobra.Command {
	return command("write", "Writes a file.", func(rc *runctx.Context, _ []string) (output.Result, error) {
		calls.Add(1)
		res := output.Object(output.NewRecord("id",
			output.Field{Name: "id", Value: "w1"},
			output.Field{Name: "note", Value: strings.Repeat("n", 1<<20)},
		))
		res.Warnings = []string{"Slow disk."}
		res.Tips = []string{"Use -q."}
		res.NextActions = []output.NextAction{{Command: "cld errors", Kind: output.ActionRun}}
		if rc.Options.DryRun {
			res.DryRun, res.Outcome = true, "Would write w1."+extra
			return res, nil
		}
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return output.Result{}, err
		}
		_, err = f.WriteString("written\n")
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return output.Result{}, err
		}
		res.Outcome = "Wrote w1." + extra
		return res, nil
	})
}

// completedRun runs `write args...` with env, the command's outcome ending in extra, and
// returns the result, the number of times the command ran and the number of lines it wrote.
func completedRun(t *testing.T, env map[string]string, extra string, args ...string) (result, int32, int) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "out")
	var calls atomic.Int32
	rc, _, _ := runctx.NewTest("", env)
	got := runWith(context.Background(), rc, append([]string{"write"}, args...), writing(path, &calls, extra))
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return got, calls.Load(), strings.Count(string(b), "written\n")
}

// completedSummaryLine parses the last stderr line as the summary line and checks it against the
// summary-line schema checker.
func completedSummaryLine(t *testing.T, name, stderr string) map[string]any {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(stderr, "\n"), "\n")
	last := lines[len(lines)-1]
	if err := checkSummaryLine(last); err != nil {
		t.Errorf("%s: summary line %s: %v", name, last, err)
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(last), &obj); err != nil {
		t.Fatalf("%s: summary line %q: %v", name, last, err)
	}
	return obj
}

// A --jq expression that fails on the data, after a writing command completed: the write
// happened once, the run fails with USAGE (exit 2) and empty stdout, and the summary line
// says the command completed, with its outcome, dry run and warnings, so a caller does not
// run the write again.
func TestOutputFailureAfterTheCommandCompleted(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, jq, detail, fix string
	}{
		{"jq error", `error("x")`, "--jq failed: error: x.", "Check the expression against the --json data."},
		{"halt_error", `"stop" | halt_error`, "The --jq expression halted. stop", "Remove halt_error from the --jq expression."},
		// The 1 MiB note makes the document large enough that repeat(.) passes the 64 MiB cap
		// after about 64 results.
		{"output limit", `repeat(.)`, "The --jq expression produced more than 64 MiB of output.",
			"Limit the results, for example with `first(...)` or `limit(n; ...)`."},
	}
	for _, c := range cases {
		for _, dry := range []bool{false, true} {
			args := []string{"--jq", c.jq, "--json"}
			name := c.name
			if dry {
				args, name = append(args, "--dry-run"), name+", dry run"
			}
			got, calls, written := completedRun(t, nil, "", args...)
			wantWritten := 1
			if dry {
				wantWritten = 0
			}
			if calls != 1 || written != wantWritten {
				t.Errorf("%s: the command ran %d times and wrote %d lines, want 1 and %d", name, calls, written, wantWritten)
			}
			if got.code != 2 || got.stdout != "" {
				t.Errorf("%s: exit %d, stdout %d bytes; want exit 2 and empty stdout", name, got.code, len(got.stdout))
			}
			if strings.Count(got.stderr, "\n") != 1 {
				t.Errorf("%s: stderr is not one summary line: %q", name, got.stderr)
			}
			s := completedSummaryLine(t, name, got.stderr)
			e, _ := s["error"].(map[string]any)
			wantMsg := "The command completed, but its output failed: " + c.detail
			wantFix := "The command's action is done; do not run it again to retry. " + c.fix +
				" To see the data, run a command that only reads it."
			wantOutcome := "Wrote w1."
			if dry {
				wantMsg = "The dry run completed, but its output failed: " + c.detail
				wantFix = "The dry run completed and nothing was changed. " + c.fix
				wantOutcome = "Would write w1."
			}
			if s["ok"] != false || s["completed"] != true || s["outcome"] != wantOutcome {
				t.Errorf("%s: summary %v; want ok false, completed true, outcome %q", name, s, wantOutcome)
			}
			if (s["dry_run"] == true) != dry {
				t.Errorf("%s: dry_run %v, want %v", name, s["dry_run"], dry)
			}
			if e["code"] != "USAGE" || e["message"] != wantMsg || e["fix"] != wantFix {
				t.Errorf("%s: error %v\nwant message %q\n     fix %q", name, e, wantMsg, wantFix)
			}
			if w, _ := s["warnings"].([]any); len(w) != 1 || w[0] != "Slow disk." {
				t.Errorf("%s: warnings %v, want the command's", name, s["warnings"])
			}
			if _, has := s["tips"]; has {
				t.Errorf("%s: tips %v; want none", name, s["tips"])
			}
			if _, has := s["next_actions"]; has {
				t.Errorf("%s: next actions %v; want none", name, s["next_actions"])
			}
		}
	}
}

// Without --json (--jq implies it, so a --fields failure stands in), the outcome sentence a
// success would print comes first on stderr, then the error; --quiet leaves it out.
func TestOutputFailureAfterTheCommandCompletedText(t *testing.T) {
	t.Parallel()
	const fieldFix = "Valid fields: id, note."
	got, calls, written := completedRun(t, nil, "", "--fields", "zzzzzz")
	check(t, "text", got, result{
		stderr: completedText("Wrote w1.", `Unknown field "zzzzzz".`, fieldFix) +
			"Warning: Slow disk.\n",
		code: 2,
	})
	if calls != 1 || written != 1 {
		t.Errorf("text: the command ran %d times and wrote %d lines, want 1 and 1", calls, written)
	}

	got, _, written = completedRun(t, nil, "", "--fields", "zzzzzz", "--dry-run")
	check(t, "text, dry run", got, result{
		stderr: "Dry run: Would write w1.\nThe dry run completed, but its output failed: Unknown field \"zzzzzz\".\n" +
			"Code: USAGE\nFix: The dry run completed and nothing was changed. " + fieldFix + "\nWarning: Slow disk.\n",
		code: 2,
	})
	if written != 0 {
		t.Errorf("text, dry run: wrote %d lines, want 0", written)
	}

	got, _, _ = completedRun(t, nil, "", "--fields", "zzzzzz", "--quiet")
	check(t, "quiet", got, result{stderr: completedText("", `Unknown field "zzzzzz".`, fieldFix), code: 2})
}

// An invalid --jq expression fails before the command runs: plain USAGE, nothing run, and no
// "completed" in the summary line.
func TestInvalidJQRunsNothing(t *testing.T) {
	t.Parallel()
	got, calls, written := completedRun(t, nil, "", "--jq", ".[", "--json")
	if calls != 0 || written != 0 {
		t.Errorf("the command ran %d times and wrote %d lines, want 0 and 0", calls, written)
	}
	check(t, "invalid jq", got, result{
		stderr: `{"ok":false,"error":{"code":"USAGE","exit_code":2,"message":"Invalid --jq expression: unexpected EOF.",` +
			`"fix":"Check the jq syntax; the expression runs on the --json data."}}` + "\n",
		code: 2,
	})
	completedSummaryLine(t, "invalid jq", got.stderr)
}

// A secret in the --jq failure message, or in the command's outcome, is masked in the summary
// line like everywhere else.
func TestOutputFailureAfterTheCommandCompletedMasked(t *testing.T) {
	t.Parallel()
	const secret = "PLANTEDjqSecret123"
	env := map[string]string{"CLOUDINARY_API_SECRET": secret}
	got, calls, _ := completedRun(t, env, " Key "+secret+".", "--jq", `error("`+secret+`")`, "--json")
	if calls != 1 || got.code != 2 {
		t.Fatalf("ran %d times, exit %d; want 1 and 2", calls, got.code)
	}
	if strings.Contains(got.stdout+got.stderr, secret) {
		t.Errorf("secret reached a stream: %q", got.stderr)
	}
	s := completedSummaryLine(t, "masked", got.stderr)
	e, _ := s["error"].(map[string]any)
	if msg, _ := e["message"].(string); !strings.Contains(msg, "error: ****") {
		t.Errorf("message %q does not carry the masked jq message", msg)
	}
	if s["outcome"] != "Wrote w1. Key ****." {
		t.Errorf("outcome %v, want the masked outcome", s["outcome"])
	}
}

// A batch with a failed item, or stopped early, did not complete: when its output then fails,
// the run keeps the error it would have had (PARTIAL, or the Stop error), with its item counts
// and hints and empty stdout, and the output failure is a warning. It is never "completed".
func TestIncompleteBatchOutputFailure(t *testing.T) {
	t.Parallel()
	const secret = "PLANTEDbatchSecret99"
	jqWarn := "The output could not be produced: --jq failed: error: x."
	partial := sampleBatch(5, 2)
	partial.Tips = []string{"Retry with --from-file."}
	stopped := sampleBatch(3, 0)
	stopped.Stop = clierr.New(clierr.RateLimited, "Rate limited.")
	stopped.Stop.Fix = "Wait, then retry the rest."

	// The failed items (NOT_FOUND, not fixed by a retry) are listed before the output failure.
	partialFix := "Running the same command again is likely to fail the same way. Fix each failed item as its error says (listed in the warnings), then run the command for those items."
	partialLine := `{"ok":false,"error":{"code":"PARTIAL","exit_code":11,"message":"2 of 5 items failed.","fix":"` + partialFix + `"},` +
		`"items":{"total":5,"succeeded":3,"failed":2},"warnings":["Failed: 2 items (item-4, item-5): NOT_FOUND: Gone <x>.","` +
		jqWarn + `"],"tips":["Retry with --from-file."]}` + "\n"
	stoppedLine := `{"ok":false,"error":{"code":"RATE_LIMITED","exit_code":8,"message":"Rate limited.","fix":"Wait, then retry the rest."},` +
		`"items":{"total":3,"succeeded":3,"failed":0},"warnings":["` + jqWarn + `"]}` + "\n"
	cases := []struct {
		name string
		args []string
		res  output.Result
		want result
	}{
		// --jq implies --json, so both forms end in the summary line.
		{"failed item, jq", []string{"--jq", `error("x")`}, partial, result{stderr: partialLine, code: 11}},
		{"failed item, jq json", []string{"--jq", `error("x")`, "--json"}, partial, result{stderr: partialLine, code: 11}},
		{"stopped, jq", []string{"--jq", `error("x")`}, stopped, result{stderr: stoppedLine, code: 8}},
		{"stopped, jq json", []string{"--jq", `error("x")`, "--json"}, stopped, result{stderr: stoppedLine, code: 8}},
		// Plain text: a --fields failure stands in for the output failure.
		{"failed item, plain", []string{"--fields", "nope"}, partial, result{
			stderr: "2 of 5 items failed.\nCode: PARTIAL\nFix: " + partialFix + "\n" +
				"Warning: Failed: 2 items (item-4, item-5): NOT_FOUND: Gone <x>.\n" +
				"Warning: The output could not be produced: Unknown field \"nope\".\nTip: Retry with --from-file.\n", code: 11}},
		{"stopped, plain", []string{"--fields", "nope"}, stopped, result{
			stderr: "Rate limited.\nCode: RATE_LIMITED\nFix: Wait, then retry the rest.\n" +
				"Warning: The output could not be produced: Unknown field \"nope\".\n", code: 8}},
	}
	for _, c := range cases {
		got := runArgs(append([]string{"x"}, c.args...), returning("x", c.res, nil))
		check(t, c.name, got, c.want)
		if strings.Contains(got.stderr, "completed") {
			t.Errorf("%s: stderr says completed: %q", c.name, got.stderr)
		}
		if strings.HasPrefix(got.stderr, "{") {
			completedSummaryLine(t, c.name, got.stderr)
		}
	}

	// The warning is masked like any other.
	rc, _, _ := runctx.NewTest("", map[string]string{"CLOUDINARY_API_SECRET": secret})
	got := runWith(context.Background(), rc, []string{"x", "--jq", `error("` + secret + `")`}, returning("x", partial, nil))
	if got.code != 11 || strings.Contains(got.stderr, secret) || !strings.Contains(got.stderr, "--jq failed: error: ****.") {
		t.Errorf("masked warning: exit %d, stderr %q", got.code, got.stderr)
	}
}
