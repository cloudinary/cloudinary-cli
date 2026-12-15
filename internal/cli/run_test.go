package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/style"
)

// result is the outcome of one in-process run.
type result struct {
	stdout, stderr string
	code           int
}

// runWith runs args on rc with the given test-only commands.
func runWith(ctx context.Context, rc *runctx.Context, args []string, extra ...*cobra.Command) result {
	out, errOut := rc.Stdout.(fmt.Stringer), rc.Stderr.(fmt.Stringer)
	code := execute(ctx, rc, args, extra...)
	return result{out.String(), errOut.String(), code}
}

// unstyled is r with the style escape sequences removed from both streams. Styling only adds
// escape sequences, so a run on a terminal, unstyled, is byte for byte the same run off one
// (TestStyle* check where the escapes appear).
func unstyled(r result) result {
	return result{style.Strip(r.stdout), style.Strip(r.stderr), r.code}
}

// runArgs runs args in a fresh test context with no environment.
func runArgs(args []string, extra ...*cobra.Command) result {
	rc, _, _ := runctx.NewTest("", nil)
	return runWith(context.Background(), rc, args, extra...)
}

// returning is a test command that returns res and err.
func returning(use string, res output.Result, err error) *cobra.Command {
	return command(use, "Test command "+use+".", func(*runctx.Context, []string) (output.Result, error) {
		return res, err
	})
}

func sampleObject() output.Result {
	res := output.Object(output.NewRecord("id",
		output.Field{Name: "id", Value: "a1"},
		output.Field{Name: "size", Value: 42},
		output.Field{Name: "tags", Value: []string{"x", "<y>"}},
	))
	res.Outcome = "Shown."
	return res
}

func check(t *testing.T, name string, got, want result) {
	t.Helper()
	if got != want {
		t.Errorf("%s:\n got stdout %q\n     stderr %q\n     exit %d\nwant stdout %q\n     stderr %q\n     exit %d",
			name, got.stdout, got.stderr, got.code, want.stdout, want.stderr, want.code)
	}
}

func TestSuccessObject(t *testing.T) {
	t.Parallel()
	check(t, "default", runArgs([]string{"show"}, returning("show", sampleObject(), nil)), result{
		stdout: "id: a1\nsize: 42\ntags: [\"x\",\"<y>\"]\n",
		stderr: "Shown.\n",
	})
	check(t, "json", runArgs([]string{"show", "--json"}, returning("show", sampleObject(), nil)), result{
		stdout: `{"id":"a1","size":42,"tags":["x","<y>"]}` + "\n",
		stderr: `{"ok":true}` + "\n",
	})

	extras := sampleObject()
	extras.Warnings = []string{"Slow."}
	extras.Tips = []string{"Use -q."}
	extras.NextActions = []output.NextAction{{Command: "cld errors", Kind: output.ActionRun}}
	check(t, "extras", runArgs([]string{"show"}, returning("show", extras, nil)), result{
		stdout: "id: a1\nsize: 42\ntags: [\"x\",\"<y>\"]\n",
		stderr: "Shown.\nWarning: Slow.\nTip: Use -q.\nNext: cld errors\n",
	})
	check(t, "extras json", runArgs([]string{"--json", "show"}, returning("show", extras, nil)), result{
		stdout: `{"id":"a1","size":42,"tags":["x","<y>"]}` + "\n",
		stderr: `{"ok":true,"warnings":["Slow."],"tips":["Use -q."],"next_actions":[{"command":"cld errors","kind":"run"}]}` + "\n",
	})
}

func TestTypedErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		err      *clierr.Error
		text     string
		jsonLine string
		code     int
	}{
		{
			&clierr.Error{Code: clierr.Usage, Message: "Input needed: name.", Fix: "Pass --name <value>."},
			"Input needed: name.\nCode: USAGE\nFix: Pass --name <value>.\n",
			`{"ok":false,"error":{"code":"USAGE","exit_code":2,"message":"Input needed: name.","fix":"Pass --name <value>."}}`,
			2,
		},
		{
			&clierr.Error{Code: clierr.NotFound, Message: "Asset not found.", Fix: "Check the name; list what exists.", HTTPStatus: 404, APIMessage: "Resource not found - shoes"},
			"Asset not found.\nCode: NOT_FOUND\nFix: Check the name; list what exists.\n",
			`{"ok":false,"error":{"code":"NOT_FOUND","exit_code":4,"message":"Asset not found.","fix":"Check the name; list what exists.","http_status":404,"api_message":"Resource not found - shoes"}}`,
			4,
		},
		{
			clierr.New(clierr.AuthMissing, "No credentials found."),
			"No credentials found.\nCode: AUTH_MISSING\nFix: Sign in or set credentials.\n",
			`{"ok":false,"error":{"code":"AUTH_MISSING","exit_code":3,"message":"No credentials found.","fix":"Sign in or set credentials."}}`,
			3,
		},
	}
	for _, c := range cases {
		name := string(c.err.Code)
		check(t, name, runArgs([]string{"fail"}, returning("fail", sampleObject(), c.err)),
			result{stderr: c.text, code: c.code})
		check(t, name+" json", runArgs([]string{"fail", "--json"}, returning("fail", sampleObject(), c.err)),
			result{stderr: c.jsonLine + "\n", code: c.code})
		wrapped := fmt.Errorf("loading: %w", c.err)
		check(t, name+" wrapped", runArgs([]string{"fail"}, returning("fail", output.Result{}, wrapped)),
			result{stderr: c.text, code: c.code})
	}
}

func TestUntypedErrorIsInternal(t *testing.T) {
	t.Parallel()
	cmd := func() *cobra.Command { return returning("fail", output.Result{}, errors.New("boom")) }
	check(t, "text", runArgs([]string{"fail"}, cmd()), result{
		stderr: "boom\nCode: INTERNAL\nFix: Report it at " + clierr.IssuesURL + " with the command that was run.\n", code: 1,
	})
	check(t, "json", runArgs([]string{"fail", "--json"}, cmd()), result{
		stderr: `{"ok":false,"error":{"code":"INTERNAL","exit_code":1,"message":"boom","fix":"Report it at ` + clierr.IssuesURL + ` with the command that was run."}}` + "\n", code: 1,
	})
}

func TestPanicIsInternal(t *testing.T) {
	t.Parallel()
	cmd := func() *cobra.Command {
		return command("explode", "Panics.", func(*runctx.Context, []string) (output.Result, error) {
			panic("kaboom")
		})
	}
	got := runArgs([]string{"explode"}, cmd())
	check(t, "text", got, result{
		stderr: "panic: kaboom\nCode: INTERNAL\nFix: Report it at " + clierr.IssuesURL + " with the command that was run.\n", code: 1,
	})
	got = runArgs([]string{"explode", "--json"}, cmd())
	check(t, "json", got, result{
		stderr: `{"ok":false,"error":{"code":"INTERNAL","exit_code":1,"message":"panic: kaboom","fix":"Report it at ` + clierr.IssuesURL + ` with the command that was run."}}` + "\n", code: 1,
	})
	if strings.Contains(got.stdout+got.stderr, "goroutine") {
		t.Error("a stack trace reached a stream")
	}
}

func TestCancellation(t *testing.T) {
	t.Parallel()
	const line = `{"ok":false,"error":{"code":"CANCELLED","exit_code":130,"message":"Interrupted by the user.","fix":"Run the command again."}}` + "\n"
	const text = "Interrupted by the user.\nCode: CANCELLED\nFix: Run the command again.\n"

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	rc, _, _ := runctx.NewTest("", nil)
	check(t, "pre-cancelled", runWith(cancelled, rc, []string{"show", "--json"}, returning("show", sampleObject(), nil)),
		result{stderr: line, code: 130})
	rc, _, _ = runctx.NewTest("", nil)
	check(t, "pre-cancelled text", runWith(cancelled, rc, []string{"show"}, returning("show", sampleObject(), nil)),
		result{stderr: text, code: 130})

	cancelling := func(cancel context.CancelFunc) *cobra.Command {
		return command("wait", "Cancels.", func(rc *runctx.Context, _ []string) (output.Result, error) {
			cancel()
			return output.Result{}, rc.Context().Err()
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rc, _, _ = runctx.NewTest("", nil)
	check(t, "returns ctx.Err()", runWith(ctx, rc, []string{"wait", "--json"}, cancelling(cancel)),
		result{stderr: line, code: 130})

	check(t, "wrapped context.Canceled", runArgs([]string{"wait"},
		returning("wait", output.Result{}, fmt.Errorf("upload: %w", context.Canceled))),
		result{stderr: text, code: 130})

	// Ctrl-C while the command runs: the command's own outcome decides.
	cancelThen := func(cancel context.CancelFunc, res output.Result, err error) *cobra.Command {
		return command("late", "Cancels, then returns.", func(*runctx.Context, []string) (output.Result, error) {
			cancel()
			return res, err
		})
	}
	during := []struct {
		name string
		res  output.Result
		err  error
		want result
	}{
		{"success is still success", sampleObject(), nil, result{
			stdout: `{"id":"a1","size":42,"tags":["x","<y>"]}` + "\n", stderr: `{"ok":true}` + "\n"}},
		{"untyped error becomes CANCELLED", output.Result{}, errors.New("read: interrupted"), result{stderr: line, code: 130}},
		{"typed error keeps its code", output.Result{}, clierr.New(clierr.NotFound, "Gone."), result{
			stderr: `{"ok":false,"error":{"code":"NOT_FOUND","exit_code":4,"message":"Gone.","fix":"Check the name; list what exists."}}` + "\n", code: 4}},
	}
	for _, c := range during {
		ctx, cancel := context.WithCancel(context.Background())
		rc, _, _ = runctx.NewTest("", nil)
		check(t, c.name, runWith(ctx, rc, []string{"late", "--json"}, cancelThen(cancel, c.res, c.err)), c.want)
		cancel()
	}

	ran := false
	never := command("never", "Must not run.", func(*runctx.Context, []string) (output.Result, error) {
		ran = true
		return sampleObject(), nil
	})
	rc, _, _ = runctx.NewTest("", nil)
	check(t, "pre-cancelled does not run", runWith(cancelled, rc, []string{"never"}, never), result{stderr: text, code: 130})
	if ran {
		t.Error("the command ran although the context was cancelled before it started")
	}
}

func TestUsageErrors(t *testing.T) {
	t.Parallel()
	const flagFix = "Run `cld --help` to see the flags."
	const cmdFix = "Run `cld --help` to see the commands."
	const shellsFix = "Pass one of: bash, zsh, fish, powershell; for example: cld completion bash"
	cases := []struct {
		args    []string
		message string
		fix     string
		json    bool
	}{
		{[]string{"--nope"}, "unknown flag: --nope", flagFix, false},
		{[]string{"--nope", "--json"}, "unknown flag: --nope", flagFix, true},
		{[]string{"--json", "show", "-x"}, "unknown shorthand flag: 'x' in -x", "Run `cld show --help` to see the flags.", true},
		{[]string{"--json=false", "--nope"}, "unknown flag: --nope", flagFix, false},
		{[]string{"--nope", "--", "--json"}, "unknown flag: --nope", flagFix, false},
		{[]string{"nope"}, `unknown command "nope" for "cld"`, cmdFix, false},
		{[]string{"nope", "--json"}, `unknown command "nope" for "cld"`, cmdFix, true},
		{[]string{"help"}, `unknown command "help" for "cld"`, cmdFix, false},
		{[]string{"nope", "--help"}, `unknown command "nope" for "cld"`, cmdFix, false},
		{[]string{"nodebug", "contract", "-h", "--json"}, `unknown command "nodebug" for "cld"`, cmdFix, true},
		{[]string{"debug", "nope"}, `unknown command "nope" for "cld debug"`, "Run `cld debug --help` to see the commands.", false},
		{[]string{"debug", "nope", "--help"}, `unknown command "nope" for "cld debug"`, "Run `cld debug --help` to see the commands.", false},
		{[]string{"completion"}, "cld completion needs the name of a shell.", shellsFix, false},
		{[]string{"completion", "tcsh"}, `"tcsh" is not a shell for completion.`, shellsFix, false},
		{[]string{noHelpName}, `unknown command "no-help" for "cld"`, cmdFix, false},
		// A completion request is __complete or __completeNoDesc first (complete_test.go); after
		// a global flag, either is an unknown command.
		{[]string{"--json", "__complete", "x"}, `unknown command "__complete" for "cld"`, cmdFix, true},
		{[]string{"--jq", ".", "--fields", "a", "__completeNoDesc"}, `unknown command "__completeNoDesc" for "cld"`, cmdFix, true},
		{[]string{"--no-input", "__complete"}, `unknown command "__complete" for "cld"`, cmdFix, false},
	}
	for _, c := range cases {
		want := result{stderr: c.message + "\nCode: USAGE\nFix: " + c.fix + "\n", code: 2}
		if c.json {
			want.stderr = fmt.Sprintf(`{"ok":false,"error":{"code":"USAGE","exit_code":2,"message":%q,"fix":%q}}`+"\n", c.message, c.fix)
		}
		check(t, strings.Join(c.args, " "), runArgs(c.args, returning("show", sampleObject(), nil)), want)
	}

	// As an argument of a real command, __complete is just an argument.
	var gotArgs []string
	show := command("show", "Shows.", func(_ *runctx.Context, args []string) (output.Result, error) {
		gotArgs = args
		return sampleObject(), nil
	})
	if got := runArgs([]string{"show", "__complete"}, show); got.code != 0 || len(gotArgs) != 1 || gotArgs[0] != "__complete" {
		t.Errorf("show __complete: exit %d, args %q, stderr %q", got.code, gotArgs, got.stderr)
	}
}

func TestMasking(t *testing.T) {
	t.Parallel()
	const url = "cloudinary://123456789012345:PLANTEDsecret@democloud"
	data := output.Object(output.NewRecord("", output.Field{Name: "url", Value: url}))
	data.Warnings = []string{"Saw " + url}
	failure := clierr.New(clierr.API, "Rejected "+url+".")

	for _, args := range [][]string{{"leak"}, {"leak", "--json"}} {
		for _, cmd := range []func() *cobra.Command{
			func() *cobra.Command { return returning("leak", data, nil) },
			func() *cobra.Command { return returning("leak", output.Result{}, failure) },
		} {
			got := runArgs(args, cmd())
			if strings.Contains(got.stdout+got.stderr, "PLANTEDsecret") {
				t.Errorf("%q: secret reached a stream: stdout %q stderr %q", args, got.stdout, got.stderr)
			}
			if !strings.Contains(got.stdout+got.stderr, "cloudinary://****@democloud") {
				t.Errorf("%q: masked URL missing: stdout %q stderr %q", args, got.stdout, got.stderr)
			}
		}
	}
	check(t, "stdout", runArgs([]string{"leak"}, returning("leak", data, nil)), result{
		stdout: "url: cloudinary://****@democloud\n",
		stderr: "Warning: Saw cloudinary://****@democloud\n",
	})
	check(t, "stderr", runArgs([]string{"leak"}, returning("leak", output.Result{}, failure)), result{
		stderr: "Rejected cloudinary://****@democloud.\nCode: API\nFix: Read the server message; retry on a server failure.\n",
		code:   6,
	})
}

func TestCallerContextIsNotMutated(t *testing.T) {
	t.Parallel()
	rc, stdout, stderr := runctx.NewTest("", nil)
	origCtx := rc.Ctx
	var seen *runctx.Context
	spy := command("spy", "Records its context.", func(got *runctx.Context, _ []string) (output.Result, error) {
		seen = got
		return sampleObject(), nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if code := execute(ctx, rc, []string{"spy", "--json", "--yes"}, spy); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if rc.Ctx != origCtx || rc.Stdout != stdout || rc.Stderr != stderr || rc.Options.JSON || rc.Options.Yes {
		t.Errorf("caller's run context was changed: %+v", rc)
	}
	if seen == nil || seen == rc || seen.Ctx != ctx || !seen.Options.JSON || !seen.Options.Yes {
		t.Errorf("command saw %+v, want a copy with the run's ctx and parsed options", seen)
	}
	if seen != nil && (seen.Stdout == rc.Stdout || seen.Stderr == rc.Stderr) {
		t.Error("command was given the unmasked streams")
	}
}

func TestStdoutIdenticalEverywhere(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"show"}, {"show", "--json"}, {"--help"}, {"--version"}, {"--version", "--json"}} {
		var first string
		for i, env := range []map[string]string{nil, {"CI": "true"}} {
			for mask := 0; mask < 8; mask++ {
				rc, _, _ := runctx.NewTest("", env)
				rc.StdinIsTerminal, rc.StdoutIsTerminal, rc.StderrIsTerminal = mask&1 != 0, mask&2 != 0, mask&4 != 0
				got := runWith(context.Background(), rc, args, returning("show", sampleObject(), nil))
				if got.code != 0 || got.stdout == "" {
					t.Fatalf("%q: exit %d, stdout %q, stderr %q", args, got.code, got.stdout, got.stderr)
				}
				if i == 0 && mask == 0 {
					first = got.stdout
					continue
				}
				// Exact wherever the promise is; with escapes removed only where styling is
				// allowed.
				where := fmt.Sprintf("%q with env %v, terminals %03b", args, env, mask)
				checkExactOrStyled(t, where, "stdout", got.stdout, first, styleAllowed(env, rc.StdoutIsTerminal), machineMode(args))
			}
		}
	}
}

// sampleList is a list of three records with an ID, an HTML-like value and a non-ASCII one.
func sampleList() output.Result {
	rec := func(id string, size int, note string) output.Record {
		return output.NewRecord("id",
			output.Field{Name: "id", Value: id},
			output.Field{Name: "size", Value: size},
			output.Field{Name: "note", Value: note},
		)
	}
	res := output.List(rec("a1", 42, "plain"), rec("b2", 7, "<&> tag"), rec("c3", 1234, "café"))
	res.Outcome = "Listed 3."
	return res
}

func TestRenderingModes(t *testing.T) {
	t.Parallel()
	const okLine = `{"ok":true}` + "\n"
	const listJSON = `[{"id":"a1","size":42,"note":"plain"},{"id":"b2","size":7,"note":"<&> tag"},{"id":"c3","size":1234,"note":"café"}]` + "\n"
	emptyWithOutcome := output.List()
	emptyWithOutcome.Outcome = "Listed 0."
	emptySaid := emptyWithOutcome
	emptySaid.OutcomeSaysEmpty = true
	emptyBatchSaid := output.Batch()
	emptyBatchSaid.Outcome, emptyBatchSaid.OutcomeSaysEmpty = "In sync.", true
	cases := []struct {
		name string
		args []string
		res  output.Result
		want result
	}{
		// A list in every mode.
		{"table", nil, sampleList(), result{
			stdout: "ID  SIZE  NOTE\na1  42    plain\nb2  7     <&> tag\nc3  1234  café\n", stderr: "Listed 3.\n"}},
		{"json", []string{"--json"}, sampleList(), result{stdout: listJSON, stderr: okLine}},
		{"ndjson", []string{"--ndjson"}, sampleList(), result{
			stdout: `{"id":"a1","size":42,"note":"plain"}` + "\n" + `{"id":"b2","size":7,"note":"<&> tag"}` + "\n" +
				`{"id":"c3","size":1234,"note":"café"}` + "\n",
			stderr: "Listed 3.\n"}},
		{"ids", []string{"-q"}, sampleList(), result{stdout: "a1\nb2\nc3\n", stderr: "Listed 3.\n"}},
		{"ids long", []string{"--ids"}, sampleList(), result{stdout: "a1\nb2\nc3\n", stderr: "Listed 3.\n"}},
		{"null", []string{"-0"}, sampleList(), result{stdout: "a1\x00b2\x00c3\x00", stderr: "Listed 3.\n"}},
		{"null with -q", []string{"-q", "-0"}, sampleList(), result{stdout: "a1\x00b2\x00c3\x00", stderr: "Listed 3.\n"}},
		{"fields table", []string{"--fields", "size,id"}, sampleList(), result{
			stdout: "SIZE  ID\n42    a1\n7     b2\n1234  c3\n", stderr: "Listed 3.\n"}},
		{"fields json", []string{"--fields", "size,id", "--json"}, sampleList(), result{
			stdout: `[{"size":42,"id":"a1"},{"size":7,"id":"b2"},{"size":1234,"id":"c3"}]` + "\n", stderr: okLine}},
		{"jq one value", []string{"--jq", ".[0].id"}, sampleList(), result{stdout: `"a1"` + "\n", stderr: okLine}},
		{"jq stream", []string{"--jq", ".[] | .size"}, sampleList(), result{stdout: "42\n7\n1234\n", stderr: okLine}},
		{"jq with --json", []string{"--json", "--jq", ".[2].note"}, sampleList(), result{stdout: `"café"` + "\n", stderr: okLine}},
		{"jq no output", []string{"--jq", "empty"}, sampleList(), result{stderr: okLine}},
		{"fields before jq", []string{"--fields", "id", "--jq", ".[0]"}, sampleList(), result{stdout: `{"id":"a1"}` + "\n", stderr: okLine}},
		{"jq on object", []string{"--jq", ".tags"}, sampleObject(), result{stdout: `["x","<y>"]` + "\n", stderr: okLine}},

		// An empty list.
		{"empty table", nil, output.List(), result{stderr: "No results.\n"}},
		{"empty table notice before outcome", nil, emptyWithOutcome, result{stderr: "No results.\nListed 0.\n"}},
		{"empty table, the outcome says it", nil, emptySaid, result{stderr: "Listed 0.\n"}},
		{"empty batch, the outcome says it", nil, emptyBatchSaid, result{stderr: "In sync.\n"}},
		{"empty json, the outcome says it", []string{"--json"}, emptySaid, result{stdout: "[]\n", stderr: okLine}},
		{"empty json", []string{"--json"}, output.List(), result{stdout: "[]\n", stderr: okLine}},
		{"empty jq", []string{"--jq", "length"}, output.List(), result{stdout: "0\n", stderr: okLine}},
		{"empty ndjson", []string{"--ndjson"}, emptyWithOutcome, result{stderr: "Listed 0.\n"}},
		{"empty ids", []string{"-q"}, emptyWithOutcome, result{stderr: "Listed 0.\n"}},
		{"empty null", []string{"-0"}, emptyWithOutcome, result{stderr: "Listed 0.\n"}},
		{"empty fields", []string{"--fields", "anything"}, output.List(), result{stderr: "No results.\n"}},

		// A single object.
		{"object ndjson", []string{"--ndjson"}, sampleObject(), result{
			stdout: `{"id":"a1","size":42,"tags":["x","<y>"]}` + "\n", stderr: "Shown.\n"}},
		{"object ids", []string{"-q"}, sampleObject(), result{stdout: "a1\n", stderr: "Shown.\n"}},
		{"object null", []string{"-0"}, sampleObject(), result{stdout: "a1\x00", stderr: "Shown.\n"}},
		{"object fields", []string{"--fields", "tags,id"}, sampleObject(), result{
			stdout: "tags: [\"x\",\"<y>\"]\nid: a1\n", stderr: "Shown.\n"}},
	}
	for _, c := range cases {
		args := append([]string{"x"}, c.args...)
		check(t, c.name, runArgs(args, returning("x", c.res, nil)), c.want)
	}
}

func TestRenderingFailures(t *testing.T) {
	t.Parallel()
	noIDs := output.List(output.NewRecord("", output.Field{Name: "name", Value: "n1"}))
	cases := []struct {
		name string
		args []string
		res  output.Result
		want result
	}{
		// Each fails after the command ran, so the report says it completed (completedText).
		{"unknown field", []string{"--fields", "nope"}, sampleList(), result{
			stderr: completedText("Listed 3.", "Unknown field \"nope\".", "Did you mean note? Valid fields: id, size, note."), code: 2}},
		{"unknown field, nothing close", []string{"--fields", "id,zzzzzz"}, sampleList(), result{
			stderr: completedText("Listed 3.", "Unknown field \"zzzzzz\".", "Valid fields: id, size, note."), code: 2}},
		{"unknown field json", []string{"--fields", "nope", "--json"}, sampleList(), result{
			stderr: `{"ok":false,"completed":true,"outcome":"Listed 3.","error":{"code":"USAGE","exit_code":2,` +
				`"message":"The command completed, but its output failed: Unknown field \"nope\".",` +
				`"fix":"The command's action is done; do not run it again to retry. Did you mean note? Valid fields: id, size, note. ` +
				`To see the data, run a command that only reads it."}}` + "\n", code: 2}},
		{"ids without an ID", []string{"-q"}, noIDs, result{
			stderr: completedText("", "This command's data has no ID field, so -q and -0 cannot be used.", "Use --json or --fields instead."), code: 2}},
		{"null without an ID", []string{"-0"}, noIDs, result{
			stderr: completedText("", "This command's data has no ID field, so -q and -0 cannot be used.", "Use --json or --fields instead."), code: 2}},
	}
	for _, c := range cases {
		args := append([]string{"x"}, c.args...)
		check(t, c.name, runArgs(args, returning("x", c.res, nil)), c.want)
	}

	// A jq runtime error is USAGE, with nothing on stdout; the command had completed.
	got := runArgs([]string{"x", "--jq", ".[0].id.x"}, returning("x", sampleList(), nil))
	if got.code != 2 || got.stdout != "" || !strings.HasPrefix(got.stderr, `{"ok":false,"completed":true,"outcome":"Listed 3.",`+
		`"error":{"code":"USAGE","exit_code":2,"message":"The command completed, but its output failed: --jq failed: `) ||
		strings.Count(got.stderr, "\n") != 1 {
		t.Errorf("jq runtime error: exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
}

func TestJQCancellation(t *testing.T) {
	t.Parallel()
	const line = `{"ok":false,"error":{"code":"CANCELLED","exit_code":130,"message":"Interrupted by the user.","fix":"Run the command again."}}` + "\n"
	// Cancelled after the command returned: the command's work is done, so the line says so
	// and its fix does not say to run the command again.
	const completedLine = `{"ok":false,"completed":true,"outcome":"Listed 3.","error":{"code":"CANCELLED","exit_code":130,` +
		`"message":"The command completed, but its output failed: Interrupted by the user.",` +
		`"fix":"The command's action is done; do not run it again to retry. To see the data, run a command that only reads it."}}` + "\n"

	// A query that never ends is stopped by the run's context. The cancellation is armed by
	// the command itself, so it cannot fire before the flags are parsed however slow the
	// machine is; whether it lands before or during the query, the run is CANCELLED, and
	// the command had completed.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	arming := command("x", "Arms a cancellation, then succeeds.", func(*runctx.Context, []string) (output.Result, error) {
		time.AfterFunc(5*time.Millisecond, cancel)
		return sampleList(), nil
	})
	rc, _, _ := runctx.NewTest("", nil)
	check(t, "cancelled during the query", runWith(ctx, rc, []string{"x", "--jq", "repeat(.)"}, arming),
		result{stderr: completedLine, code: 130})

	// Cancelled before the flags were parsed: --jq implies --json, so the summary line is
	// still written.
	pre, cancelPre := context.WithCancel(context.Background())
	cancelPre()
	for _, args := range [][]string{{"x", "--jq", "."}, {"x", "--jq=."}} {
		rc, _, _ = runctx.NewTest("", nil)
		check(t, "pre-cancelled with --jq", runWith(pre, rc, args, returning("x", sampleList(), nil)),
			result{stderr: line, code: 130})
	}

	// Cancelled after the command returned and before the query ran: the query is not run to
	// completion, so the run is CANCELLED, not a success, and the command had completed.
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	cancelling := command("x", "Cancels, then succeeds.", func(*runctx.Context, []string) (output.Result, error) {
		cancel()
		return sampleList(), nil
	})
	rc, _, _ = runctx.NewTest("", nil)
	check(t, "cancelled before the query", runWith(ctx, rc, []string{"x", "--jq", "repeat(.)"}, cancelling),
		result{stderr: completedLine, code: 130})
}

// brokenStdout is a stdout whose every write fails with err. It counts the writes.
type brokenStdout struct {
	err    error
	writes int
}

func (w *brokenStdout) Write([]byte) (int, error) {
	w.writes++
	return 0, w.err
}

// String is what reached the stream: nothing.
func (w *brokenStdout) String() string { return "" }

func TestStdoutClosedByReader(t *testing.T) {
	t.Parallel()
	for _, pipeErr := range []error{syscall.EPIPE, &os.PathError{Op: "write", Path: "/dev/stdout", Err: syscall.EPIPE}, io.ErrClosedPipe, os.ErrClosed} {
		cases := []struct {
			args   []string
			res    output.Result
			stderr string
		}{
			{[]string{"x"}, sampleList(), "Listed 3.\n"},
			{[]string{"x", "--json"}, sampleList(), `{"ok":true}` + "\n"},
			{[]string{"x", "--jq", ".[0]"}, sampleList(), `{"ok":true}` + "\n"},
			{[]string{"x", "-0"}, sampleList(), "Listed 3.\n"}, // the bytes only reach the stream at Flush
		}
		for _, c := range cases {
			rc, _, _ := runctx.NewTest("", nil)
			out := &brokenStdout{err: pipeErr}
			rc.Stdout = out
			name := fmt.Sprintf("%v %q", pipeErr, c.args)
			check(t, name, runWith(context.Background(), rc, c.args, returning("x", c.res, nil)),
				result{stderr: c.stderr})
			if out.writes != 1 {
				t.Errorf("%s: %d writes to stdout, want 1 (nothing more after the failure)", name, out.writes)
			}
		}
	}
}

func TestStdoutWriteError(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"x"}, {"x", "-0"}, {"x", "--json"}} {
		rc, _, _ := runctx.NewTest("", nil)
		out := &brokenStdout{err: errors.New("disk full")}
		rc.Stdout = out
		got := runWith(context.Background(), rc, args, returning("x", sampleList(), nil))
		want := result{stderr: "Could not write to stdout: disk full\nCode: IO\nFix: Check that the output destination is writable and has space.\n", code: 10}
		if len(args) > 1 && args[1] == "--json" {
			want.stderr = `{"ok":false,"error":{"code":"IO","exit_code":10,"message":"Could not write to stdout: disk full","fix":"Check that the output destination is writable and has space."}}` + "\n"
		}
		check(t, fmt.Sprintf("%q", args), got, want)
		if out.writes != 1 {
			t.Errorf("%q: %d writes to stdout, want 1", args, out.writes)
		}
	}
}

func TestIsClosedPipe(t *testing.T) {
	t.Parallel()
	onWindows := runtime.GOOS == "windows"
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"EPIPE", syscall.EPIPE, true},
		{"wrapped EPIPE", &os.PathError{Op: "write", Path: "/dev/stdout", Err: syscall.EPIPE}, true},
		{"io.ErrClosedPipe", io.ErrClosedPipe, true},
		{"os.ErrClosed", os.ErrClosed, true},
		{"wrapped os.ErrClosed", fmt.Errorf("write: %w", os.ErrClosed), true},
		{"other error", errors.New("disk full"), false},
		{"short write", io.ErrShortWrite, false},
		{"ENOSPC", syscall.ENOSPC, false},
		{"Windows ERROR_BROKEN_PIPE", syscall.Errno(109), onWindows},
		{"Windows ERROR_NO_DATA", &os.PathError{Op: "write", Path: "stdout", Err: syscall.Errno(232)}, onWindows},
	}
	for _, c := range cases {
		if got := isClosedPipe(c.err); got != c.want {
			t.Errorf("%s: isClosedPipe(%v) = %v, want %v", c.name, c.err, got, c.want)
		}
	}
}

func TestBoolFlagInArgsJSON(t *testing.T) {
	cases := map[string]bool{
		"":                     false,
		"--json":               true,
		"--nope --json":        true,
		"--json=true":          true,
		"--json=1":             true,
		"--json --json=false":  false,
		"--json=bogus":         false,
		"-- --json":            false,
		"--jsonx":              false,
		"show --fields a,b -q": false,
	}
	for line, want := range cases {
		if got := boolFlagInArgs(strings.Fields(line), "--json"); got != want {
			t.Errorf("boolFlagInArgs(%q, --json) = %v, want %v", line, got, want)
		}
	}
}

// sampleBatch is a batch of n items, item-1 to item-n, whose last failed items fail with
// NOT_FOUND.
func sampleBatch(n, failed int) output.Result {
	items := make([]output.ItemOutcome, n)
	for i := range items {
		items[i] = output.ItemOutcome{ID: fmt.Sprintf("item-%d", i+1), OK: true}
		if i >= n-failed {
			items[i] = output.ItemOutcome{ID: items[i].ID, Error: &output.ItemError{Code: "NOT_FOUND", Message: "Gone <x>."}}
		}
	}
	res := output.Batch(items...)
	res.Outcome = fmt.Sprintf("Processed %d.", n)
	return res
}

func TestBatch(t *testing.T) {
	t.Parallel()
	const (
		okJSON  = `{"id":"item-1","ok":true,"error":null},{"id":"item-2","ok":true,"error":null},{"id":"item-3","ok":true,"error":null}`
		badJSON = `{"id":"item-4","ok":false,"error":{"code":"NOT_FOUND","message":"Gone <x>."}},{"id":"item-5","ok":false,"error":{"code":"NOT_FOUND","message":"Gone <x>."}}`
		table   = "ID      OK     ERROR\nitem-1  true\nitem-2  true\nitem-3  true\n" +
			"item-4  false  NOT_FOUND: Gone <x>.\nitem-5  false  NOT_FOUND: Gone <x>.\n"
		// NOT_FOUND items fail again the same way: the fix says so instead of "retry", and each
		// failed item's code and message reach stderr whatever stdout shows.
		partialFix  = "Running the same command again is likely to fail the same way. Fix each failed item as its error says (listed in the warnings), then run the command for those items."
		partialHead = "2 of 5 items failed.\nCode: PARTIAL\nFix: " + partialFix + "\n"
		partialText = partialHead + "Warning: Failed: 2 items (item-4, item-5): NOT_FOUND: Gone <x>.\n"
		partialLine = `{"ok":false,"error":{"code":"PARTIAL","exit_code":11,"message":"2 of 5 items failed.","fix":"` + partialFix + `"},"items":{"total":5,"succeeded":3,"failed":2},"warnings":["Failed: 2 items (item-4, item-5): NOT_FOUND: Gone <x>."]}` + "\n"
		allOKLine   = `{"ok":true,"items":{"total":3,"succeeded":3,"failed":0}}` + "\n"
	)
	partial := sampleBatch(5, 2)
	cases := []struct {
		name string
		args []string
		res  output.Result
		env  map[string]string
		want result
	}{
		// Every item succeeded.
		{"success table", nil, sampleBatch(3, 0), nil, result{
			stdout: "ID      OK    ERROR\nitem-1  true\nitem-2  true\nitem-3  true\n", stderr: "Processed 3.\n"}},
		{"success json", []string{"--json"}, sampleBatch(3, 0), nil, result{stdout: "[" + okJSON + "]\n", stderr: allOKLine}},
		{"success ids", []string{"-q"}, sampleBatch(3, 0), nil, result{stdout: "item-1\nitem-2\nitem-3\n", stderr: "Processed 3.\n"}},

		// Some items failed: the outcomes are still on stdout and the run is PARTIAL.
		{"partial table", nil, partial, nil, result{stdout: table, stderr: partialText, code: 11}},
		{"partial json", []string{"--json"}, partial, nil, result{
			stdout: "[" + okJSON + "," + badJSON + "]\n", stderr: partialLine, code: 11}},
		{"partial ndjson", []string{"--ndjson"}, partial, nil, result{
			stdout: strings.ReplaceAll(okJSON+","+badJSON, "},{", "}\n{") + "\n", stderr: partialText, code: 11}},
		{"partial ids", []string{"-q"}, partial, nil, result{
			stdout: "item-1\nitem-2\nitem-3\nitem-4\nitem-5\n", stderr: partialText, code: 11}},
		{"partial null", []string{"-0"}, partial, nil, result{
			stdout: "item-1\x00item-2\x00item-3\x00item-4\x00item-5\x00", stderr: partialText, code: 11}},
		{"partial fields", []string{"--fields", "id,ok"}, partial, nil, result{
			stdout: "ID      OK\nitem-1  true\nitem-2  true\nitem-3  true\nitem-4  false\nitem-5  false\n", stderr: partialText, code: 11}},
		{"partial fields json", []string{"--fields", "id,ok", "--json"}, partial, nil, result{
			stdout: `[{"id":"item-1","ok":true},{"id":"item-2","ok":true},{"id":"item-3","ok":true},{"id":"item-4","ok":false},{"id":"item-5","ok":false}]` + "\n",
			stderr: partialLine, code: 11}},
		{"partial jq", []string{"--jq", `[.[] | select(.ok | not) | .id]`}, partial, nil, result{
			stdout: `["item-4","item-5"]` + "\n", stderr: partialLine, code: 11}},
		{"partial quiet", []string{"--quiet"}, partial, nil, result{stdout: table, stderr: partialHead, code: 11}},
		{"partial json quiet", []string{"--json", "--quiet"}, partial, nil, result{
			stdout: "[" + okJSON + "," + badJSON + "]\n", code: 11}},
		{"partial json no summary", []string{"--json"}, partial, map[string]string{"CLD_NO_SUMMARY": "1"}, result{
			stdout: "[" + okJSON + "," + badJSON + "]\n", stderr: partialText, code: 11}},

		// Every item failed: still PARTIAL.
		{"all failed json", []string{"--json"}, sampleBatch(2, 2), nil, result{
			stdout: `[{"id":"item-1","ok":false,"error":{"code":"NOT_FOUND","message":"Gone <x>."}},{"id":"item-2","ok":false,"error":{"code":"NOT_FOUND","message":"Gone <x>."}}]` + "\n",
			stderr: `{"ok":false,"error":{"code":"PARTIAL","exit_code":11,"message":"2 of 2 items failed.","fix":"` + partialFix + `"},"items":{"total":2,"succeeded":0,"failed":2},"warnings":["Failed: 2 items (item-1, item-2): NOT_FOUND: Gone <x>."]}` + "\n",
			code:   11}},

		// No items.
		{"empty json", []string{"--json"}, output.Batch(), nil, result{
			stdout: "[]\n", stderr: `{"ok":true,"items":{"total":0,"succeeded":0,"failed":0}}` + "\n"}},
		{"empty table", nil, output.Batch(), nil, result{stderr: "No results.\n"}},
		{"empty ids", []string{"-q"}, output.Batch(), nil, result{}},

		// --fields is checked against the item fields. Items failed, so the batch did not
		// complete: it stays PARTIAL and the output failure is a warning.
		{"unknown field", []string{"--fields", "nope"}, partial, nil, result{
			stderr: partialText + "Warning: The output could not be produced: Unknown field \"nope\".\n", code: 11}},
	}
	for _, c := range cases {
		rc, _, _ := runctx.NewTest("", c.env)
		args := append([]string{"x"}, c.args...)
		check(t, c.name, runWith(context.Background(), rc, args, returning("x", c.res, nil)), c.want)
	}
}

// A PARTIAL batch whose reader closed stdout early is still PARTIAL; any other stdout write
// error is IO, and the item counts go with the PARTIAL error only.
func TestBatchStdoutErrors(t *testing.T) {
	t.Parallel()
	rc, _, stderr := runctx.NewTest("", nil)
	rc.Stdout = &brokenStdout{err: syscall.EPIPE}
	code := execute(context.Background(), rc, []string{"x", "--json"}, returning("x", sampleBatch(5, 2), nil))
	if code != 11 || !strings.Contains(stderr.String(), `"code":"PARTIAL"`) {
		t.Errorf("closed stdout: exit %d, stderr %q; want PARTIAL, exit 11", code, stderr.String())
	}

	rc, _, stderr = runctx.NewTest("", nil)
	rc.Stdout = &brokenStdout{err: errors.New("disk full")}
	code = execute(context.Background(), rc, []string{"x", "--json"}, returning("x", sampleBatch(5, 2), nil))
	if code != 10 || !strings.Contains(stderr.String(), `"code":"IO"`) || strings.Contains(stderr.String(), `"items"`) {
		t.Errorf("broken stdout: exit %d, stderr %q; want IO, exit 10, no items", code, stderr.String())
	}
}

// TestDryRunMarked requires a dry run to be marked on both kinds of stderr: "dry_run":true in
// the summary line and a "Dry run: " prefix on the outcome sentence.
func TestDryRunMarked(t *testing.T) {
	t.Parallel()
	dry := sampleObject()
	dry.DryRun = true
	dry.Outcome = "Would show a1."
	check(t, "text", runArgs([]string{"plan"}, returning("plan", dry, nil)), result{
		stdout: "id: a1\nsize: 42\ntags: [\"x\",\"<y>\"]\n",
		stderr: "Dry run: Would show a1.\n",
	})
	check(t, "json", runArgs([]string{"plan", "--json"}, returning("plan", dry, nil)), result{
		stdout: `{"id":"a1","size":42,"tags":["x","<y>"]}` + "\n",
		stderr: `{"ok":true,"dry_run":true}` + "\n",
	})
	check(t, "quiet", runArgs([]string{"plan", "--quiet"}, returning("plan", dry, nil)), result{
		stdout: "id: a1\nsize: 42\ntags: [\"x\",\"<y>\"]\n",
	})

	// With no outcome a dry run still says so; the contract's dry-run summary line exactly.
	bare := output.Object(output.NewRecord("id", output.Field{Name: "id", Value: "a1"}))
	bare.DryRun = true
	bare.NextActions = []output.NextAction{{Command: "cld errors", Kind: output.ActionRun}}
	check(t, "text, no outcome", runArgs([]string{"plan"}, returning("plan", bare, nil)), result{
		stdout: "id: a1\n",
		stderr: "Dry run: nothing was changed.\nNext: cld errors\n",
	})
	const contractLine = `{"ok":true,"dry_run":true,"next_actions":[{"command":"cld errors","kind":"run"}]}`
	got := runArgs([]string{"plan", "--json"}, returning("plan", bare, nil))
	check(t, "json, contract example", got, result{stdout: `{"id":"a1"}` + "\n", stderr: contractLine + "\n"})
	if err := checkSummaryLine(contractLine); err != nil {
		t.Error(err)
	}

	// The --destroy scenario's dry run, through the runner.
	dir := destroyDir(t)
	file := filepath.Join(dir, "cld-debug-contract.state")
	check(t, "destroy --dry-run", askRun(t, false, nil, "--destroy", "--state-dir", dir, "--dry-run"), result{
		stdout: "file: " + file + "\naction: create\ndone: false\n",
		stderr: "Dry run: Would create " + file + ".\n",
	})
}
