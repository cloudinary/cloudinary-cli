package debugcmd

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// parse binds a fresh Options to a flag set and parses args, as the runner does.
func parse(t *testing.T, args ...string) *Options {
	t.Helper()
	o := &Options{}
	fs := pflag.NewFlagSet("contract", pflag.ContinueOnError)
	BindFlags(fs, o)
	if err := fs.Parse(args); err != nil {
		t.Fatalf("parse %q: %v", args, err)
	}
	return o
}

// run parses args and runs the command with a test context, checking it wrote nothing.
func run(t *testing.T, args ...string) (output.Result, error) {
	t.Helper()
	rc, stdout, stderr := runctx.NewTest("", nil)
	res, err := parse(t, args...).Run(rc, nil)
	if stdout.Len() != 0 || stderr.Len() != 0 {
		t.Errorf("%q wrote to a stream: stdout %q, stderr %q", args, stdout, stderr)
	}
	return res, err
}

// typed returns err as a *clierr.Error, failing the test when it is not one.
func typed(t *testing.T, name string, err error) *clierr.Error {
	t.Helper()
	var e *clierr.Error
	if !errors.As(err, &e) {
		t.Fatalf("%s: error %v is not a *clierr.Error", name, err)
	}
	return e
}

func TestSummariesAreDiagnostic(t *testing.T) {
	t.Parallel()
	for _, s := range []string{GroupShort, ContractShort} {
		if !strings.Contains(s, "Diagnostic") || !strings.Contains(s, "Not a") {
			t.Errorf("summary %q is not marked as diagnostic", s)
		}
	}
}

func TestDefaultRecords(t *testing.T) {
	t.Parallel()
	res, err := run(t)
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != output.KindList || len(res.Records) != 3 || res.Outcome != "3 records." {
		t.Fatalf("kind %v, %d records, outcome %q; want a list of 3, \"3 records.\"", res.Kind, len(res.Records), res.Outcome)
	}
	data, err := output.JSON(res)
	if err != nil {
		t.Fatal(err)
	}
	const want = `[{"id":"rec-1","name":"alpha","size":42,"note":"plain"},` +
		`{"id":"rec-2","name":"beta","size":7,"note":"<&> tag"},` +
		`{"id":"rec-3","name":"gamma","size":1234,"note":"café"}]` + "\n"
	if string(data) != want {
		t.Errorf("JSON:\n got %s\nwant %s", data, want)
	}
	for i, r := range res.Records {
		if !slices.Equal(r.Names(), Fields()) {
			t.Errorf("record %d names %v, want Fields() %v", i, r.Names(), Fields())
		}
		if r.IDField != "id" {
			t.Errorf("record %d ID field %q, want id", i, r.IDField)
		}
		if v, _ := r.Get("size"); reflect.TypeOf(v).Kind() != reflect.Int {
			t.Errorf("record %d size is %T, want int", i, v)
		}
	}
	if len(res.Warnings)+len(res.Tips)+len(res.NextActions) != 0 {
		t.Errorf("hints without --emit-extras: %+v", res)
	}
	f := Fields()
	f[0] = "changed"
	if Fields()[0] != "id" {
		t.Error("Fields returned a shared slice")
	}
}

func TestResultFields(t *testing.T) {
	t.Parallel()
	if got := parse(t).ResultFields(); !slices.Equal(got, Fields()) {
		t.Errorf("default: %v, want %v", got, Fields())
	}
	if got := parse(t, "--batch", "2").ResultFields(); !slices.Equal(got, output.BatchFields()) {
		t.Errorf("--batch: %v, want %v", got, output.BatchFields())
	}
}

func TestFailEveryCode(t *testing.T) {
	t.Parallel()
	for _, info := range clierr.All() {
		code := string(info.Code)
		res, err := run(t, "--fail", code)
		e := typed(t, code, err)
		if e.Code != info.Code {
			t.Errorf("--fail %s: code %s", code, e.Code)
		}
		if e.Message != "Simulated "+code+" failure." {
			t.Errorf("--fail %s: message %q", code, e.Message)
		}
		if strings.TrimSpace(e.Fix) == "" || strings.Contains(e.Fix, "Shown per case") || !strings.HasSuffix(e.Fix, ".") {
			t.Errorf("--fail %s: fix %q is empty, a placeholder or not a sentence", code, e.Fix)
		}
		if e.HTTPStatus != 0 || e.APIMessage != "" {
			t.Errorf("--fail %s: HTTP details without --http-status: %+v", code, e)
		}
		if !reflect.DeepEqual(res, output.Result{}) {
			t.Errorf("--fail %s: returned data %+v", code, res)
		}
	}
}

func TestFailWithHTTPStatus(t *testing.T) {
	t.Parallel()
	_, err := run(t, "--fail", "NOT_FOUND", "--http-status", "404")
	e := typed(t, "404", err)
	if e.Code != clierr.NotFound || e.HTTPStatus != 404 || e.APIMessage != "Simulated server message." ||
		e.Message == "" || e.Fix == "" {
		t.Errorf("--fail NOT_FOUND --http-status 404: %+v", e)
	}

	_, err = run(t, "--fail", "API", "--http-status", "503")
	if e := typed(t, "503", err); e.Code != clierr.API || e.HTTPStatus != 503 {
		t.Errorf("--fail API --http-status 503: %+v", e)
	}
}

func TestUsageErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		args         []string
		message, fix string
	}{
		{[]string{"--fail", "NOPE"}, `Unknown error code "NOPE".`, "Run `cld errors -q` to list the codes."},
		{[]string{"--fail", "not_found"}, `Unknown error code "not_found".`, "Did you mean NOT_FOUND? Run `cld errors -q` to list the codes."},
		{[]string{"--fail", ""}, `Unknown error code "".`, "Run `cld errors -q` to list the codes."},
		{[]string{"--fail", "API", "--http-status", "404"}, "HTTP 404 maps to NOT_FOUND, not API.", "Pass --fail NOT_FOUND with --http-status 404."},
		{[]string{"--fail", "NOT_FOUND", "--http-status", "500"}, "HTTP 500 maps to API, not NOT_FOUND.", "Pass --fail API with --http-status 500."},
		{[]string{"--fail", "API", "--http-status", "200"}, "--http-status 200 is not an HTTP error status.", "Pass a status from 400 to 599, for example --http-status 404."},
		{[]string{"--http-status", "404"}, "--http-status needs --fail.", "Add --fail <CODE>, for example --fail NOT_FOUND --http-status 404."},
		{[]string{"--batch", "0"}, "--batch 0 is too small; a batch needs at least 1 item.", "Pass --batch 1 or more."},
		{[]string{"--batch", "3", "--fail-items", "-1"}, "--fail-items -1 is negative.", "Pass --fail-items 0 or more."},
		{[]string{"--batch", "3", "--fail-items", "4"}, "--fail-items 4 is more than --batch 3.", "Pass --fail-items from 0 to 3."},
		{[]string{"--fail-items", "0"}, "--fail-items needs --batch.", "Add --batch <n>, for example --batch 5 --fail-items 2."},
		{[]string{"--batch", "2", "--fail", "API"}, "--batch and --fail cannot be used together.", "Pass only one of --batch and --fail."},
	}
	for _, c := range cases {
		name := strings.Join(c.args, " ")
		_, err := run(t, c.args...)
		e := typed(t, name, err)
		if e.Code != clierr.Usage || e.Message != c.message || e.Fix != c.fix {
			t.Errorf("%s:\n got %s %q / %q\nwant USAGE %q / %q", name, e.Code, e.Message, e.Fix, c.message, c.fix)
		}
	}

	rc, _, _ := runctx.NewTest("", nil)
	_, err := (&Options{}).Run(rc, []string{"extra"})
	if e := typed(t, "args", err); e.Code != clierr.Usage || e.Fix == "" {
		t.Errorf("positional argument: %+v", e)
	}
}

func TestBatch(t *testing.T) {
	t.Parallel()
	res, err := run(t, "--batch", "5", "--fail-items", "2")
	if err != nil {
		t.Fatal(err)
	}
	want := []output.ItemOutcome{
		{ID: "item-1", OK: true}, {ID: "item-2", OK: true}, {ID: "item-3", OK: true},
		{ID: "item-4", Error: &output.ItemError{Code: "NOT_FOUND", Message: "Simulated item failure."}},
		{ID: "item-5", Error: &output.ItemError{Code: "NOT_FOUND", Message: "Simulated item failure."}},
	}
	if res.Kind != output.KindBatch || !reflect.DeepEqual(res.Items, want) || res.Outcome != "Processed 5 items." {
		t.Errorf("--batch 5 --fail-items 2: %+v", res)
	}

	res, err = run(t, "--batch", "1")
	if err != nil || len(res.Items) != 1 || !res.Items[0].OK || res.Outcome != "Processed 1 item." {
		t.Errorf("--batch 1: %+v, %v", res, err)
	}
	res, err = run(t, "--batch", "2", "--fail-items", "2")
	if err != nil || res.Items[0].OK || res.Items[1].OK {
		t.Errorf("--batch 2 --fail-items 2: %+v, %v", res, err)
	}
}

func TestEmitExtras(t *testing.T) {
	t.Parallel()
	wantActions := []output.NextAction{
		{Command: "cld errors", Kind: output.ActionRun, Description: "List the error codes."},
		{Command: "cld debug contract --fail <CODE>", Kind: output.ActionTemplate, Description: "Simulate a failure with a code of your choice."},
		{Command: "Open the Cloudinary console and check the asset.", Kind: output.ActionHuman, Description: "A step for a person; there is nothing to run."},
	}
	for _, args := range [][]string{{}, {"--batch", "5", "--fail-items", "2"}} {
		plain, err := run(t, args...)
		if err != nil {
			t.Fatal(err)
		}
		extra, err := run(t, append(args, "--emit-extras")...)
		if err != nil {
			t.Fatal(err)
		}
		name := strings.Join(args, " ")
		if len(extra.Warnings) != 1 || len(extra.Tips) != 1 || !reflect.DeepEqual(extra.NextActions, wantActions) {
			t.Errorf("%s --emit-extras: warnings %q, tips %q, actions %+v", name, extra.Warnings, extra.Tips, extra.NextActions)
		}
		// The data is the same with and without the extras.
		extra.Warnings, extra.Tips, extra.NextActions = nil, nil, nil
		if !reflect.DeepEqual(plain, extra) {
			t.Errorf("%s: --emit-extras changed the data:\n%+v\n%+v", name, plain, extra)
		}
	}
}

func TestOptionalFlagValue(t *testing.T) {
	t.Parallel()
	fs := pflag.NewFlagSet("contract", pflag.ContinueOnError)
	BindFlags(fs, &Options{})
	for _, name := range []string{"fail", "http-status", "batch", "fail-items", "name"} {
		if f := fs.Lookup(name); f == nil {
			t.Errorf("--%s is not registered", name)
		} else if f.DefValue != "" {
			t.Errorf("--%s has a default %q, want none", name, f.DefValue)
		}
	}
	if err := fs.Parse([]string{"--batch", "x"}); err == nil {
		t.Error("--batch x parsed")
	}
	o := parse(t, "--fail", "API", "--http-status", "500")
	if fs.Lookup("fail").Value.String() != "" || *o.Fail != "API" || *o.HTTPStatus != 500 {
		t.Errorf("parsed options %+v", o)
	}
}

// neverRead is a stdin that fails the test if anything reads it.
type neverRead struct{ t *testing.T }

func (r neverRead) Read([]byte) (int, error) {
	r.t.Helper()
	r.t.Error("stdin was read in a run that must not read it")
	return 0, io.EOF
}

// askRecord is the JSON of the --ask record for name.
func askRecord(name string) string {
	return `{"name":"` + name + `","greeting":"Hello, ` + name + `."}` + "\n"
}

// checkGreeting checks res is the --ask object for name.
func checkGreeting(t *testing.T, label string, res output.Result, name string) {
	t.Helper()
	if res.Kind != output.KindObject || res.Outcome != "Greeted "+name+"." {
		t.Fatalf("%s: kind %v, outcome %q; want an object, \"Greeted %s.\"", label, res.Kind, res.Outcome, name)
	}
	if !slices.Equal(res.Object.Names(), []string{"name", "greeting"}) {
		t.Errorf("%s: field names %v", label, res.Object.Names())
	}
	if res.Object.ID() != name {
		t.Errorf("%s: ID %q, want %q", label, res.Object.ID(), name)
	}
	data, err := output.JSON(res)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != askRecord(name) {
		t.Errorf("%s: JSON %s, want %s", label, data, askRecord(name))
	}
}

// askContexts are the runs --ask is tried in: interactive and each non-interactive condition.
// Every stdin fails the test if read; the interactive one is set by the caller when needed.
func askContexts(t *testing.T) map[string]*runctx.Context {
	mk := func(terminal, noInput bool, env map[string]string) *runctx.Context {
		rc, _, _ := runctx.NewTest("", env)
		rc.Stdin = neverRead{t}
		rc.StdinIsTerminal = terminal
		rc.StdoutIsTerminal, rc.StderrIsTerminal = true, true
		rc.Options.NoInput = noInput
		return rc
	}
	return map[string]*runctx.Context{
		"interactive":          mk(true, false, nil),
		"stdin not a terminal": mk(false, false, nil),
		"no-input":             mk(true, true, nil),
		"CI=true":              mk(true, false, map[string]string{"CI": "true"}),
		"CI=1":                 mk(true, false, map[string]string{"CI": "1"}),
	}
}

func TestAskWithName(t *testing.T) {
	t.Parallel()
	for label, rc := range askContexts(t) {
		stdout, stderr := rc.Stdout.(fmt.Stringer), rc.Stderr.(fmt.Stringer)
		res, err := parse(t, "--ask", "--name", "alice").Run(rc, nil)
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		checkGreeting(t, label, res, "alice")
		if stdout.String() != "" || stderr.String() != "" {
			t.Errorf("%s: wrote to a stream: stdout %q, stderr %q", label, stdout, stderr)
		}
	}
}

func TestAskInteractive(t *testing.T) {
	t.Parallel()
	rc, stdout, stderr := runctx.NewTest("alice\nleft over", nil)
	rc.StdinIsTerminal = true
	rc.StderrIsTerminal = true // the terminal echoes the typed newline; nothing more is written
	res, err := parse(t, "--ask").Run(rc, nil)
	if err != nil {
		t.Fatal(err)
	}
	checkGreeting(t, "interactive", res, "alice")
	if stderr.String() != "Name: " || stdout.Len() != 0 {
		t.Errorf("stdout %q, stderr %q; want only the prompt \"Name: \" on stderr", stdout, stderr)
	}
	if rest, _ := io.ReadAll(rc.Stdin); string(rest) != "left over" {
		t.Errorf("stdin left %q, want only the answer line read", rest)
	}

	// No answer is USAGE naming --name.
	rc, _, _ = runctx.NewTest("\n", nil)
	rc.StdinIsTerminal = true
	_, err = parse(t, "--ask").Run(rc, nil)
	if e := typed(t, "no answer", err); e.Code != clierr.Usage || e.Fix != "Pass --name <value>." {
		t.Errorf("no answer: %s %q / %q", e.Code, e.Message, e.Fix)
	}
}

func TestAskNonInteractive(t *testing.T) {
	t.Parallel()
	for label, rc := range askContexts(t) {
		if label == "interactive" {
			continue
		}
		stdout, stderr := rc.Stdout.(fmt.Stringer), rc.Stderr.(fmt.Stringer)
		res, err := parse(t, "--ask").Run(rc, nil)
		e := typed(t, label, err)
		if e.Code != clierr.Usage || e.Message != "Input needed: Name." || e.Fix != "Pass --name <value>." {
			t.Errorf("%s: %s %q / %q; want USAGE \"Input needed: Name.\" / \"Pass --name <value>.\"", label, e.Code, e.Message, e.Fix)
		}
		if clierr.ExitCode(e.Code) != 2 {
			t.Errorf("%s: exit code %d, want 2", label, clierr.ExitCode(e.Code))
		}
		if !reflect.DeepEqual(res, output.Result{}) {
			t.Errorf("%s: returned data %+v", label, res)
		}
		if stdout.String() != "" || stderr.String() != "" {
			t.Errorf("%s: wrote to a stream: stdout %q, stderr %q", label, stdout, stderr)
		}
	}
}

func TestAskUsageErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		args         []string
		message, fix string
	}{
		{[]string{"--name", "alice"}, "--name needs --ask.", "Add --ask, for example --ask --name alice."},
		{[]string{"--ask", "--fail", "API"}, "--ask and --fail cannot be used together.", "Pass only one of --ask and --fail."},
		{[]string{"--ask", "--name", "a", "--fail", "API"}, "--ask and --fail cannot be used together.", "Pass only one of --ask and --fail."},
		{[]string{"--ask", "--batch", "2"}, "--ask and --batch cannot be used together.", "Pass only one of --ask and --batch."},
		{[]string{"--ask", "--name", ""}, "--name is empty.", "Pass a name, for example --name alice."},
		{[]string{"--ask", "--name", "  "}, "--name is empty.", "Pass a name, for example --name alice."},
	}
	for _, c := range cases {
		name := strings.Join(c.args, " ")
		rc, stdout, stderr := runctx.NewTest("", nil)
		rc.Stdin = neverRead{t}
		rc.StdinIsTerminal = true // would prompt if validation did not come first
		_, err := parse(t, c.args...).Run(rc, nil)
		e := typed(t, name, err)
		if e.Code != clierr.Usage || e.Message != c.message || e.Fix != c.fix {
			t.Errorf("%s:\n got %s %q / %q\nwant USAGE %q / %q", name, e.Code, e.Message, e.Fix, c.message, c.fix)
		}
		if stdout.Len() != 0 || stderr.Len() != 0 {
			t.Errorf("%s: wrote to a stream: stdout %q, stderr %q", name, stdout, stderr)
		}
	}
}

func TestAskResultFields(t *testing.T) {
	t.Parallel()
	want := []string{"name", "greeting"}
	for _, args := range [][]string{{"--ask"}, {"--ask", "--name", "x"}} {
		if got := parse(t, args...).ResultFields(); !slices.Equal(got, want) {
			t.Errorf("%q: %v, want %v", args, got, want)
		}
	}
	a, b := parse(t, "--ask").ResultFields(), parse(t, "--ask").ResultFields()
	a[0] = "changed"
	if b[0] != "name" {
		t.Error("ResultFields returned a shared slice")
	}
}

// stateDir is a fresh directory holding one file, as the end-to-end checks prepare it.
func stateDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "existing.txt"), []byte("present before the run\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// snapshot is the name and bytes of every entry under dir, so "nothing changed" can be checked
// byte for byte.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	snap := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		if d.IsDir() {
			snap[rel+"/"] = ""
			return nil
		}
		b, err := os.ReadFile(path)
		snap[rel] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

// destroyRecord checks res is the --destroy object for dir with this action and done, and
// returns its field names.
func destroyRecord(t *testing.T, label string, res output.Result, dir, action string, done bool) []string {
	t.Helper()
	if res.Kind != output.KindObject {
		t.Fatalf("%s: kind %v, want an object", label, res.Kind)
	}
	file := filepath.Join(dir, "cld-debug-contract.state")
	want := `{"file":` + strconv.Quote(file) + `,"action":"` + action + `","done":` + strconv.FormatBool(done) + "}\n"
	data, err := output.JSON(res)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != want {
		t.Errorf("%s: JSON %s, want %s", label, data, want)
	}
	if res.Object.ID() != file {
		t.Errorf("%s: ID %q, want %q", label, res.Object.ID(), file)
	}
	return res.Object.Names()
}

// destroyRC is a run with the given terminal state and stdin; a nil stdin must not be read.
func destroyRC(t *testing.T, terminal bool, stdin io.Reader) (*runctx.Context, fmt.Stringer, fmt.Stringer) {
	rc, stdout, stderr := runctx.NewTest("", nil)
	rc.Stdin = neverRead{t}
	if stdin != nil {
		rc.Stdin = stdin
	}
	rc.StdinIsTerminal = terminal
	return rc, stdout, stderr
}

func TestDestroyConfirmOnTerminal(t *testing.T) {
	t.Parallel()
	for _, answer := range []string{"y\n", "Yes\n"} {
		dir := stateDir(t)
		rc, stdout, stderr := destroyRC(t, true, strings.NewReader(answer))
		rc.StderrIsTerminal = true // the terminal echoes the typed newline; nothing more is written
		res, err := parse(t, "--destroy", "--state-dir", dir).Run(rc, nil)
		if err != nil {
			t.Fatalf("answer %q: %v", answer, err)
		}
		destroyRecord(t, "answer "+answer, res, dir, "create", true)
		if res.DryRun || res.Outcome != "Destroyed the state in "+dir+"." {
			t.Errorf("answer %q: dry run %v, outcome %q", answer, res.DryRun, res.Outcome)
		}
		if want := "Destroy the state in " + dir + "? [y/N] "; stderr.String() != want || stdout.String() != "" {
			t.Errorf("answer %q: stdout %q, stderr %q; want only the prompt %q", answer, stdout, stderr, want)
		}
		if b, err := os.ReadFile(filepath.Join(dir, "cld-debug-contract.state")); err != nil || string(b) != "destroyed by cld debug contract\n" {
			t.Errorf("answer %q: state file %q, %v", answer, b, err)
		}
	}

	// Anything but yes declines: not an error, nothing changed, the same shape.
	for _, answer := range []string{"n\n", "\n", "", "maybe\n"} {
		dir := stateDir(t)
		before := snapshot(t, dir)
		rc, _, stderr := destroyRC(t, true, strings.NewReader(answer))
		res, err := parse(t, "--destroy", "--state-dir", dir).Run(rc, nil)
		if err != nil {
			t.Fatalf("answer %q: %v", answer, err)
		}
		destroyRecord(t, "declined "+answer, res, dir, "create", false)
		if res.DryRun || res.Outcome != "Nothing destroyed." {
			t.Errorf("answer %q: dry run %v, outcome %q; want \"Nothing destroyed.\"", answer, res.DryRun, res.Outcome)
		}
		if !strings.HasPrefix(stderr.String(), "Destroy the state in ") {
			t.Errorf("answer %q: no prompt on stderr: %q", answer, stderr)
		}
		if after := snapshot(t, dir); !reflect.DeepEqual(after, before) {
			t.Errorf("answer %q: the directory changed: %v -> %v", answer, before, after)
		}
	}
}

func TestDestroyNonInteractiveNeedsYes(t *testing.T) {
	t.Parallel()
	for label, rc := range askContexts(t) {
		if label == "interactive" {
			continue
		}
		dir := stateDir(t)
		before := snapshot(t, dir)
		stdout, stderr := rc.Stdout.(fmt.Stringer), rc.Stderr.(fmt.Stringer)
		res, err := parse(t, "--destroy", "--state-dir", dir).Run(rc, nil)
		e := typed(t, label, err)
		if e.Code != clierr.Usage || !strings.Contains(e.Fix, "--yes") {
			t.Errorf("%s: %s %q / %q; want USAGE with a fix naming --yes", label, e.Code, e.Message, e.Fix)
		}
		if !reflect.DeepEqual(res, output.Result{}) {
			t.Errorf("%s: returned data %+v", label, res)
		}
		if stdout.String() != "" || stderr.String() != "" {
			t.Errorf("%s: wrote to a stream: stdout %q, stderr %q", label, stdout, stderr)
		}
		if after := snapshot(t, dir); !reflect.DeepEqual(after, before) {
			t.Errorf("%s: the directory changed: %v -> %v", label, before, after)
		}
	}
}

func TestDestroyYesAndDryRun(t *testing.T) {
	t.Parallel()
	// --yes proceeds without a prompt, interactive or not, and overwrites an existing file.
	var realNames []string
	for _, terminal := range []bool{false, true} {
		dir := stateDir(t)
		file := filepath.Join(dir, "cld-debug-contract.state")
		if err := os.WriteFile(file, []byte("old state\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		rc, stdout, stderr := destroyRC(t, terminal, nil)
		rc.Options.Yes = true
		res, err := parse(t, "--destroy", "--state-dir", dir).Run(rc, nil)
		if err != nil {
			t.Fatalf("--yes, terminal %v: %v", terminal, err)
		}
		realNames = destroyRecord(t, "--yes", res, dir, "overwrite", true)
		if stdout.String() != "" || stderr.String() != "" {
			t.Errorf("--yes: wrote to a stream: stdout %q, stderr %q", stdout, stderr)
		}
		if b, _ := os.ReadFile(file); string(b) != "destroyed by cld debug contract\n" {
			t.Errorf("--yes: state file %q", b)
		}
		if b, _ := os.ReadFile(filepath.Join(dir, "existing.txt")); string(b) != "present before the run\n" {
			t.Errorf("--yes: another file changed: %q", b)
		}
	}

	// --dry-run, with or without --yes, interactive or not: the same shape, nothing changed.
	for _, terminal := range []bool{false, true} {
		for _, yes := range []bool{false, true} {
			label := fmt.Sprintf("--dry-run, terminal %v, --yes %v", terminal, yes)
			dir := stateDir(t)
			before := snapshot(t, dir)
			rc, stdout, stderr := destroyRC(t, terminal, nil)
			rc.Options.DryRun, rc.Options.Yes = true, yes
			rc.Options.NoInput = !terminal
			res, err := parse(t, "--destroy", "--state-dir", dir).Run(rc, nil)
			if err != nil {
				t.Fatalf("%s: %v", label, err)
			}
			names := destroyRecord(t, label, res, dir, "create", false)
			if !slices.Equal(names, realNames) {
				t.Errorf("%s: field names %v, want those of a real run %v", label, names, realNames)
			}
			want := "Would create " + filepath.Join(dir, "cld-debug-contract.state") + "."
			if !res.DryRun || res.Outcome != want {
				t.Errorf("%s: dry run %v, outcome %q; want true, %q", label, res.DryRun, res.Outcome, want)
			}
			if stdout.String() != "" || stderr.String() != "" {
				t.Errorf("%s: wrote to a stream: stdout %q, stderr %q", label, stdout, stderr)
			}
			if after := snapshot(t, dir); !reflect.DeepEqual(after, before) {
				t.Errorf("%s: the directory changed: %v -> %v", label, before, after)
			}
		}
	}
	if !slices.Equal(realNames, parse(t, "--destroy").ResultFields()) {
		t.Errorf("ResultFields %v, want %v", parse(t, "--destroy").ResultFields(), realNames)
	}
}

func TestDestroyErrors(t *testing.T) {
	t.Parallel()
	usage := []struct {
		args         []string
		message, fix string
	}{
		{[]string{"--destroy"}, "--destroy needs --state-dir.", "Add --state-dir <dir>, for example --destroy --state-dir ./state."},
		{[]string{"--state-dir", "x"}, "--state-dir needs --destroy.", "Add --destroy, for example --destroy --state-dir ./state."},
		{[]string{"--destroy", "--state-dir", " "}, "--state-dir is empty.", "Pass a directory, for example --state-dir ./state."},
		{[]string{"--destroy", "--state-dir", "x", "--fail", "API"}, "--destroy and --fail cannot be used together.", "Pass only one of --destroy and --fail."},
		{[]string{"--destroy", "--state-dir", "x", "--batch", "2"}, "--destroy and --batch cannot be used together.", "Pass only one of --destroy and --batch."},
		{[]string{"--destroy", "--state-dir", "x", "--ask"}, "--destroy and --ask cannot be used together.", "Pass only one of --destroy and --ask."},
	}
	for _, c := range usage {
		name := strings.Join(c.args, " ")
		rc, _, _ := destroyRC(t, true, nil)
		_, err := parse(t, c.args...).Run(rc, nil)
		if e := typed(t, name, err); e.Code != clierr.Usage || e.Message != c.message || e.Fix != c.fix {
			t.Errorf("%s:\n got %s %q / %q\nwant USAGE %q / %q", name, e.Code, e.Message, e.Fix, c.message, c.fix)
		}
	}

	// A missing directory, or a file in its place, is IO with a fix, dry run or not, and
	// nothing is created.
	parent := t.TempDir()
	notDir := filepath.Join(parent, "file")
	if err := os.WriteFile(notDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Join(parent, "missing"), notDir} {
		for _, dry := range []bool{false, true} {
			rc, _, _ := destroyRC(t, false, nil)
			rc.Options.Yes, rc.Options.DryRun = true, dry
			_, err := parse(t, "--destroy", "--state-dir", dir).Run(rc, nil)
			if e := typed(t, dir, err); e.Code != clierr.IO || e.Fix == "" || !strings.Contains(e.Message, dir) {
				t.Errorf("%s, dry run %v: %+v; want IO naming the directory, with a fix", dir, dry, e)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(parent, "missing")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the missing directory was created: %v", err)
	}

	// A write that fails is IO with a fix. A directory in the state file's place makes the
	// write fail for any user, root included, where permission bits would not.
	blocked := stateDir(t)
	if err := os.Mkdir(filepath.Join(blocked, "cld-debug-contract.state"), 0o700); err != nil {
		t.Fatal(err)
	}
	rc, _, _ := destroyRC(t, false, nil)
	rc.Options.Yes = true
	_, err := parse(t, "--destroy", "--state-dir", blocked).Run(rc, nil)
	if e := typed(t, "write fails", err); e.Code != clierr.IO || e.Fix != "Check that the --state-dir directory is writable." {
		t.Errorf("failed write: %+v", e)
	}
}

// Fake values for the --emit-secret tests; none is a real credential.
const (
	fakeEnvURL       = "cloudinary://111111111111111:fakeENVurlSECRET0007@democloud"
	fakeEnvURLSecret = "fakeENVurlSECRET0007"
	fakeAPISecret    = "fakeAPIsecretVALUE0008"
)

// secretRC is a run with CLOUDINARY_URL and CLOUDINARY_API_SECRET set to fake values, whose
// declared secrets are collected in *declared.
func secretRC(declared *[]string) *runctx.Context {
	rc, _, _ := runctx.NewTest("", map[string]string{"CLOUDINARY_URL": fakeEnvURL, "CLOUDINARY_API_SECRET": fakeAPISecret})
	rc.SecretSink = func(s string) { *declared = append(*declared, s) }
	return rc
}

// planted are the values --emit-secret must place, given secretRC's environment.
var planted = []string{PlantedSecret, PlantedURL, fakeEnvURL, fakeEnvURLSecret, fakeAPISecret}

// holdsAll reports which planted value s lacks, or "" when it holds them all.
func holdsAll(s string) string {
	for _, v := range planted {
		if !strings.Contains(s, v) {
			return v
		}
	}
	return ""
}

func TestEmitSecret(t *testing.T) {
	t.Parallel()
	var declared []string
	rc := secretRC(&declared)
	res, err := parse(t, "--emit-secret").Run(rc, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(declared, []string{PlantedSecret}) {
		t.Errorf("declared %q, want only the planted secret", declared)
	}
	if len(PlantedSecret) < 16 || !strings.Contains(PlantedSecret, "notREAL") {
		t.Errorf("planted secret %q is not an obviously fake value of 16 or more characters", PlantedSecret)
	}
	if len(res.Records) != 4 || res.Outcome == "" || len(res.Warnings) != 1 || len(res.Tips) != 1 || len(res.NextActions) != 1 {
		t.Fatalf("result %+v; want 4 records, an outcome, a warning, a tip and a next action", res)
	}
	rec := res.Records[3]
	if !slices.Equal(rec.Names(), Fields()) || !strings.Contains(rec.ID(), PlantedSecret) {
		t.Errorf("planted record names %v, ID %q", rec.Names(), rec.ID())
	}
	note, _ := rec.Get(fieldNote)
	for where, s := range map[string]string{
		"record note": note.(string), "warning": res.Warnings[0], "tip": res.Tips[0],
		"next action": res.NextActions[0].Command, "outcome": res.Outcome,
	} {
		if missing := holdsAll(s); missing != "" {
			t.Errorf("%s %q lacks %q", where, s, missing)
		}
	}
	if !strings.HasPrefix(res.Outcome, "4 records;") {
		t.Errorf("outcome %q does not count the 4 records", res.Outcome)
	}
	// The first three records are the default ones, unchanged.
	plain, _ := run(t)
	if !reflect.DeepEqual(res.Records[:3], plain.Records) {
		t.Error("--emit-secret changed the default records")
	}

	// Without --emit-secret nothing is declared.
	declared = nil
	if _, err := parse(t).Run(secretRC(&declared), nil); err != nil || declared != nil {
		t.Errorf("plain run declared %q, %v", declared, err)
	}
}

func TestEmitSecretFailAndBatch(t *testing.T) {
	t.Parallel()
	for _, info := range clierr.All() {
		var declared []string
		_, err := parse(t, "--emit-secret", "--fail", string(info.Code)).Run(secretRC(&declared), nil)
		e := typed(t, string(info.Code), err)
		if e.Code != info.Code {
			t.Errorf("--fail %s --emit-secret: code %s", info.Code, e.Code)
		}
		if m, f := holdsAll(e.Message), holdsAll(e.Fix); m != "" || f != "" {
			t.Errorf("--fail %s --emit-secret: message %q lacks %q, fix %q lacks %q", info.Code, e.Message, m, e.Fix, f)
		}
		if !slices.Equal(declared, []string{PlantedSecret}) {
			t.Errorf("--fail %s: declared %q", info.Code, declared)
		}
	}
	var declared []string
	_, err := parse(t, "--emit-secret", "--fail", "NOT_FOUND", "--http-status", "404").Run(secretRC(&declared), nil)
	if e := typed(t, "http", err); holdsAll(e.APIMessage) != "" || e.HTTPStatus != 404 {
		t.Errorf("--http-status 404 --emit-secret: %+v", e)
	}

	res, err := parse(t, "--emit-secret", "--batch", "3", "--fail-items", "1").Run(secretRC(&declared), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Items[0].Error != nil || res.Items[2].Error == nil || holdsAll(res.Items[2].Error.Message) != "" {
		t.Errorf("--batch --emit-secret items %+v", res.Items)
	}
	if res.Items[2].Error.Code != itemFailCode || holdsAll(res.Outcome) != "" || !strings.HasPrefix(res.Outcome, "Processed 3 items") {
		t.Errorf("--batch --emit-secret: item %+v, outcome %q", res.Items[2].Error, res.Outcome)
	}

	for _, args := range [][]string{{"--emit-secret", "--ask", "--name", "x"}, {"--emit-secret", "--destroy", "--state-dir", "x"}} {
		_, err := parse(t, args...).Run(secretRC(&declared), nil)
		if e := typed(t, strings.Join(args, " "), err); e.Code != clierr.Usage ||
			e.Fix != "Drop --ask and --destroy, or drop --emit-secret." {
			t.Errorf("%q: %+v", args, e)
		}
	}
}

func TestPlantedTextWithoutEnvironment(t *testing.T) {
	t.Parallel()
	rc, _, _ := runctx.NewTest("", nil)
	if got, want := plantedText(rc), "secret "+PlantedSecret+", URL "+PlantedURL; got != want {
		t.Errorf("plantedText = %q, want %q", got, want)
	}
}

func TestStreamUsageErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		args         []string
		message, fix string
	}{
		{[]string{"--raw-list-key", "a"}, "--raw-list-key needs --raw.", `Add --raw <json>, for example --raw '{"items":[]}' --raw-list-key items.`},
		{[]string{"--raw-id-field", "id"}, "--raw-id-field needs --raw.", `Add --raw <json>, for example --raw '[{"id":"a"}]' --raw-id-field id.`},
		{[]string{"--raw", "{}", "--fail", "API"}, "--raw and --fail cannot be used together.", "Pass only one of --raw and --fail."},
		{[]string{"--raw", "{}", "--batch", "1"}, "--raw and --batch cannot be used together.", "Pass only one of --raw and --batch."},
		{[]string{"--pages", "2", "--ask"}, "--pages and --ask cannot be used together.", "Pass only one of --pages and --ask."},
		{[]string{"--pages", "0"}, "--pages 0 is too small; there is at least 1 page.", "Pass --pages 1 or more."},
		{[]string{"--progress", "-2"}, "--progress -2 is negative.", "Pass --progress 0 or more."},
	}
	for _, c := range cases {
		name := strings.Join(c.args, " ")
		_, err := run(t, c.args...)
		e := typed(t, name, err)
		if e.Code != clierr.Usage || e.Message != c.message || e.Fix != c.fix {
			t.Errorf("%s:\n got %s %q / %q\nwant USAGE %q / %q", name, e.Code, e.Message, e.Fix, c.message, c.fix)
		}
	}
}

func TestRaw(t *testing.T) {
	t.Parallel()
	res, err := run(t, "--raw", ` {"a": [1]} `, "--raw-list-key", "a", "--raw-id-field", "id")
	if err != nil || res.Kind != output.KindRaw || string(res.Raw) != ` {"a": [1]} ` || res.ListKey != "a" || res.IDField != "id" || res.Next != nil {
		t.Errorf("--raw: %+v, %v", res, err)
	}
	if res, err := run(t, "--raw", ""); err != nil || !res.IsEmptyRaw() {
		t.Errorf("--raw '': %+v, %v", res, err)
	}
	o := parse(t, "--raw", "{}")
	if o.ResultFields() != nil || !o.LenientFields() {
		t.Errorf("--raw: ResultFields %q, LenientFields %v", o.ResultFields(), o.LenientFields())
	}
	if o := parse(t); o.LenientFields() {
		t.Error("default records are lenient")
	}
}

func TestPages(t *testing.T) {
	t.Parallel()
	res, err := run(t, "--pages", "3")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for k := 1; ; k++ {
		if want := fmt.Sprintf("Page %d of 3: 3 records.", k); res.Outcome != want {
			t.Errorf("page %d outcome %q, want %q", k, res.Outcome, want)
		}
		for _, r := range res.Records {
			ids = append(ids, r.ID())
		}
		if res.Next == nil {
			if k != 3 || res.NextActions != nil {
				t.Errorf("ended at page %d with next actions %v", k, res.NextActions)
			}
			break
		}
		if len(res.NextActions) != 1 {
			t.Errorf("page %d next actions %v", k, res.NextActions)
		}
		if res, err = res.Next(); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Join(ids, ",") != "rec-1,rec-2,rec-3,rec-4,rec-5,rec-6,rec-7,rec-8,rec-9" {
		t.Errorf("IDs %q", ids)
	}
	// Page 1 is the built-in records, unchanged.
	if res, _ := run(t, "--pages", "1"); res.Next != nil || !reflect.DeepEqual(res.Records, records().Records) {
		t.Errorf("--pages 1: %+v", res)
	}
	res, err = run(t, "--pages", "2", "--raw", "[1]")
	if err != nil || res.Kind != output.KindRaw || res.Next == nil || res.Outcome != "Page 1 of 2." {
		t.Fatalf("--raw --pages: %+v, %v", res, err)
	}
	if next, err := res.Next(); err != nil || string(next.Raw) != "[1]" || next.Next != nil || next.Outcome != "Page 2 of 2." {
		t.Errorf("--raw --pages page 2: %+v, %v", next, err)
	}
}

func TestProgressEvents(t *testing.T) {
	t.Parallel()
	o := parse(t, "--progress", "2")
	rc, stdout, stderr := runctx.NewTest("", nil)
	if _, err := o.Run(rc, nil); err != nil {
		t.Fatal(err)
	}
	if stdout.Len() != 0 || stderr.String() != "debug.step: step=1 of=2\ndebug.step: step=2 of=2\n" {
		t.Errorf("stdout %q stderr %q", stdout, stderr)
	}
}

// The new scenario flags are hidden: the contract command's help is unchanged.
func TestStreamFlagsHidden(t *testing.T) {
	t.Parallel()
	fs := pflag.NewFlagSet("contract", pflag.ContinueOnError)
	BindFlags(fs, &Options{})
	for _, name := range []string{"raw", "raw-list-key", "raw-id-field", "pages", "progress"} {
		if f := fs.Lookup(name); f == nil || !f.Hidden {
			t.Errorf("--%s is missing or not hidden", name)
		}
	}
}
