package output

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// jqTestDoc is a --json document like the one the error list command renders.
const jqTestDoc = `[{"code":"INTERNAL","exit_code":1},{"code":"USAGE","exit_code":2}]` + "\n"

// jqMustCompile compiles expr or fails the test.
func jqMustCompile(t *testing.T, expr string) *Query {
	t.Helper()
	q, err := CompileJQ(expr)
	if err != nil {
		t.Fatalf("CompileJQ(%q) error: %v", expr, err)
	}
	return q
}

// jqWantUsage asserts err is a USAGE *clierr.Error with the given fix and
// a message starting with prefix, and returns it.
func jqWantUsage(t *testing.T, err error, prefix, fix string) *clierr.Error {
	t.Helper()
	var ce *clierr.Error
	if !errors.As(err, &ce) {
		t.Fatalf("error = %v (%T), want *clierr.Error", err, err)
	}
	if ce.Code != clierr.Usage {
		t.Errorf("code = %s, want USAGE", ce.Code)
	}
	if !strings.HasPrefix(ce.Message, prefix) {
		t.Errorf("message = %q, want prefix %q", ce.Message, prefix)
	}
	if strings.HasSuffix(ce.Message, "..") {
		t.Errorf("message = %q ends with a doubled full stop", ce.Message)
	}
	if ce.Fix != fix {
		t.Errorf("fix = %q, want %q", ce.Fix, fix)
	}
	return ce
}

func TestJQRun(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		expr string
		doc  string
		want string
	}{
		{"string result keeps quotes", ".[0].code", `[{"code":"INTERNAL","exit_code":1}]`, "\"INTERNAL\"\n"},
		{"one number per line", ".[] | .exit_code", jqTestDoc, "1\n2\n"},
		{"identity on object, keys sorted", ".", `{"b":1,"a":"x"}` + "\n", `{"a":"x","b":1}` + "\n"},
		{"identity on list is compact", ".", jqTestDoc, `[{"code":"INTERNAL","exit_code":1},{"code":"USAGE","exit_code":2}]` + "\n"},
		{"empty gives zero bytes", "empty", jqTestDoc, ""},
		{"length", "length", jqTestDoc, "2\n"},
		{"several values", ".[] | .code", jqTestDoc, "\"INTERNAL\"\n\"USAGE\"\n"},
		{"large integer exact", ".", `{"n":12345678901234567890}`, `{"n":12345678901234567890}` + "\n"},
		{"large negative integer exact", ".[0]", `[-98765432109876543210123]`, "-98765432109876543210123\n"},
		{"large integer arithmetic", ".n + 1", `{"n":12345678901234567890}`, "12345678901234567891\n"},
		{"float exact", ".", `{"f":1.5}`, `{"f":1.5}` + "\n"},
		{"int stays int", ".i", `{"i":42}`, "42\n"},
		{"no HTML escaping", ".", `{"s":"<a&b>"}`, `{"s":"<a&b>"}` + "\n"},
		{"no HTML escaping in string", ".s", `{"s":"<a&b>"}`, "\"<a&b>\"\n"},
		{"null", ".missing", `{}`, "null\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			q := jqMustCompile(t, c.expr)
			got, err := q.Run(context.Background(), []byte(c.doc))
			if err != nil {
				t.Fatalf("Run error: %v", err)
			}
			if string(got) != c.want {
				t.Errorf("Run(%q) = %q, want %q", c.expr, got, c.want)
			}
			if c.want == "" && len(got) != 0 {
				t.Errorf("Run(%q) = %d bytes, want 0", c.expr, len(got))
			}
		})
	}
}

func TestJQRunNilContext(t *testing.T) {
	t.Parallel()
	q := jqMustCompile(t, ".[0].exit_code")
	//nolint:staticcheck // SA1012: a nil ctx is part of Run's contract.
	got, err := q.Run(nil, []byte(jqTestDoc))
	if err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if string(got) != "1\n" {
		t.Errorf("Run = %q, want %q", got, "1\n")
	}
}

func TestJQCompileInvalid(t *testing.T) {
	t.Parallel()
	const fix = "Check the jq syntax; the expression runs on the --json data."
	generic, ok := clierr.Lookup(clierr.Usage)
	if !ok {
		t.Fatal("USAGE missing from the registry")
	}
	cases := []struct {
		name string
		expr string
	}{
		{"parse error", ".["},
		{"undefined function", "nope"},
		{"undefined variable", "$nope"},
		{"wrong arity", "length(1)"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			q, err := CompileJQ(c.expr)
			if q != nil {
				t.Errorf("CompileJQ(%q) returned a query", c.expr)
			}
			ce := jqWantUsage(t, err, "Invalid --jq expression: ", fix)
			if ce.Fix == "" || ce.Fix == generic.Fix {
				t.Errorf("fix = %q, want a specific fix", ce.Fix)
			}
			if !strings.HasSuffix(ce.Message, ".") {
				t.Errorf("message = %q, want a full stop at the end", ce.Message)
			}
		})
	}
}

func TestJQRunErrors(t *testing.T) {
	t.Parallel()
	const (
		haltFix = "Remove halt_error from the --jq expression."
		runFix  = "Check the expression against the --json data."
	)
	cases := []struct {
		name   string
		expr   string
		prefix string
		fix    string
		exact  string // the whole message when not empty
	}{
		{"halt_error with string", `"stop here" | halt_error`, "The --jq expression halted.", haltFix, "The --jq expression halted. stop here"},
		{"halt_error with input", ".[0] | halt_error", "The --jq expression halted.", haltFix, `The --jq expression halted. {"code":"INTERNAL","exit_code":1}`},
		{"halt_error with code", `"x" | halt_error(5)`, "The --jq expression halted.", haltFix, "The --jq expression halted. x"},
		{"halt_error short string", `"m" | halt_error`, "The --jq expression halted.", haltFix, "The --jq expression halted. m"},
		{"halt_error with null", "null | halt_error", "The --jq expression halted.", haltFix, "The --jq expression halted."},
		{"halt_error with zero code and value", `"x" | halt_error(0)`, "The --jq expression halted.", haltFix, "The --jq expression halted. x"},
		{"halt_error after output", `.[0].code, ("x" | halt_error)`, "The --jq expression halted.", haltFix, "The --jq expression halted. x"},
		{"index into string", ".[0].code.x", "--jq failed: ", runFix, ""},
		{"error builtin", `error("boom")`, "--jq failed: ", runFix, ""},
		{"error after output", `.[0].code, error("boom")`, "--jq failed: ", runFix, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			q := jqMustCompile(t, c.expr)
			got, err := q.Run(context.Background(), []byte(jqTestDoc))
			if got != nil {
				t.Errorf("Run(%q) data = %q, want nil", c.expr, got)
			}
			ce := jqWantUsage(t, err, c.prefix, c.fix)
			if c.exact != "" && ce.Message != c.exact {
				t.Errorf("message = %q, want %q", ce.Message, c.exact)
			}
		})
	}
}

func TestJQRunInvalidDoc(t *testing.T) {
	t.Parallel()
	q := jqMustCompile(t, ".")
	for _, doc := range []string{"", "{", "nope", `{"a":1} {"b":2}`} {
		got, err := q.Run(context.Background(), []byte(doc))
		if err == nil {
			t.Errorf("Run(doc %q) error = nil, want one", doc)
			continue
		}
		if got != nil {
			t.Errorf("Run(doc %q) data = %q, want nil", doc, got)
		}
		var ce *clierr.Error
		if errors.As(err, &ce) {
			t.Errorf("Run(doc %q) error is a *clierr.Error (%s), want a plain error", doc, ce.Code)
		}
	}
}

// TestJQSandbox checks that with no compiler options the expression sees
// neither the environment, nor other input, nor modules, and writes nothing.
// It sets an environment variable and swaps os.Stdout and os.Stderr, so it
// is not parallel.
func TestJQSandbox(t *testing.T) {
	t.Setenv("CLD_JQ_PROBE", "visible")

	stdoutR, stdoutW := jqPipe(t)
	stderrR, stderrW := jqPipe(t)
	origOut, origErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = stdoutW, stderrW
	restored := false
	restore := func() {
		if !restored {
			os.Stdout, os.Stderr = origOut, origErr
			restored = true
		}
	}
	t.Cleanup(restore)

	runs := []struct {
		expr string
		want string
	}{
		{"env | length", "0\n"},
		{"$ENV | length", "0\n"},
		{"env.CLD_JQ_PROBE", "null\n"},
		{"$ENV.CLD_JQ_PROBE", "null\n"},
		{"env", "{}\n"},
	}
	// Each of these fails at CompileJQ in gojq library mode, with this
	// message: input and inputs need an input iterator, import and include a
	// module loader, and debug, stderr, input_filename and $__loc__ are CLI
	// features gojq's library does not define.
	compileFails := []struct {
		expr string
		msg  string
	}{
		{"input", "Invalid --jq expression: input(s)/0 is not allowed."},
		{"inputs", "Invalid --jq expression: input(s)/0 is not allowed."},
		{"[inputs]", "Invalid --jq expression: input(s)/0 is not allowed."},
		{`import "x" as x; .`, `Invalid --jq expression: cannot load module: "x".`},
		{`include "x"; .`, `Invalid --jq expression: cannot load module: "x".`},
		{`import "x" as $x; .`, `Invalid --jq expression: cannot load module: "x".`},
		{"debug", "Invalid --jq expression: function not defined: debug/0."},
		{`debug("msg")`, "Invalid --jq expression: function not defined: debug/1."},
		{"stderr", "Invalid --jq expression: function not defined: stderr/0."},
		{"input_filename", "Invalid --jq expression: function not defined: input_filename/0."},
		{"$__loc__", "Invalid --jq expression: variable not defined: $__loc__."},
	}

	type result struct {
		expr string
		got  []byte
		err  error
	}
	var results []result
	for _, r := range runs {
		q, err := CompileJQ(r.expr)
		if err != nil {
			results = append(results, result{r.expr, nil, err})
			continue
		}
		got, err := q.Run(context.Background(), []byte(jqTestDoc))
		results = append(results, result{r.expr, got, err})
	}
	var compileErrs []error
	for _, c := range compileFails {
		q, err := CompileJQ(c.expr)
		if q != nil {
			// Should not happen; run it so anything it writes is caught below.
			_, _ = q.Run(context.Background(), []byte(jqTestDoc))
		}
		compileErrs = append(compileErrs, err)
	}

	restore()
	if err := stdoutW.Close(); err != nil {
		t.Fatal(err)
	}
	if err := stderrW.Close(); err != nil {
		t.Fatal(err)
	}
	if out := jqReadAll(t, stdoutR); out != "" {
		t.Errorf("stdout got %q, want nothing", out)
	}
	if out := jqReadAll(t, stderrR); out != "" {
		t.Errorf("stderr got %q, want nothing", out)
	}

	for i, r := range runs {
		res := results[i]
		if res.err != nil {
			t.Errorf("%q error: %v", r.expr, res.err)
			continue
		}
		if string(res.got) != r.want {
			t.Errorf("%q = %q, want %q", r.expr, res.got, r.want)
		}
	}
	for i, c := range compileFails {
		ce := jqWantUsage(t, compileErrs[i], "Invalid --jq expression: ",
			"Check the jq syntax; the expression runs on the --json data.")
		if ce != nil && ce.Message != c.msg {
			t.Errorf("%q message = %q, want %q", c.expr, ce.Message, c.msg)
		}
	}
}

// jqPipe returns an os.Pipe whose ends are closed when the test ends.
func jqPipe(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = r.Close()
		_ = w.Close()
	})
	return r, w
}

// jqReadAll reads r to the end.
func jqReadAll(t *testing.T, r io.Reader) string {
	t.Helper()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestJQCancelledBeforeRun(t *testing.T) {
	t.Parallel()
	q := jqMustCompile(t, "repeat(.)")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got, err := q.Run(ctx, []byte(jqTestDoc))
	if got != nil {
		t.Errorf("data = %d bytes, want nil", len(got))
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v (%T), want context.Canceled", err, err)
	}
	var ce *clierr.Error
	if errors.As(err, &ce) {
		t.Errorf("error is a *clierr.Error (%s), want ctx.Err() itself", ce.Code)
	}
}

func TestJQDeadlineStopsEndlessQuery(t *testing.T) {
	t.Parallel()
	// repeat(.) never ends on its own, so only the deadline can stop it.
	q := jqMustCompile(t, "repeat(.)")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
	defer cancel()
	got, err := q.Run(ctx, []byte(`{"a":1}`))
	if got != nil {
		t.Errorf("data = %d bytes, want nil", len(got))
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v (%T), want context.DeadlineExceeded", err, err)
	}
	if err != ctx.Err() { //nolint:errorlint // Run must return ctx.Err() itself, unwrapped.
		t.Errorf("error = %v, want ctx.Err() itself", err)
	}
}

// TestJQHalt checks that a bare halt ends the output with success, as jq
// does: the results before it are kept and the rest are not produced.
func TestJQHalt(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		expr string
		doc  string
		want string
	}{
		{"halt between results", ".[0], halt, .[1]", "[1,2,3]", "1\n"},
		{"halt alone", "halt", "[1,2,3]", ""},
		{"halt after results", ".[]?, halt", "[1,2,3]", "1\n2\n3\n"},
		{"halt inside iteration", ".[] | if . == 2 then halt else . end", "[1,2,3]", "1\n"},
		{"halt stops a generator", "range(10) | if . == 3 then halt else . end", "null", "0\n1\n2\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			q := jqMustCompile(t, c.expr)
			got, err := q.Run(context.Background(), []byte(c.doc))
			if err != nil {
				t.Fatalf("Run(%q) error: %v", c.expr, err)
			}
			if string(got) != c.want {
				t.Errorf("Run(%q) = %q, want %q", c.expr, got, c.want)
			}
		})
	}
}

func TestJQOutputLimitFormula(t *testing.T) {
	t.Parallel()
	if jqMinOutputLimit != 64<<20 || jqOutputFactor != 8 {
		t.Fatalf("min = %d, factor = %d, want 64 MiB and 8", jqMinOutputLimit, jqOutputFactor)
	}
	cases := []struct {
		docLen, minLimit, want int
	}{
		{0, jqMinOutputLimit, jqMinOutputLimit},
		{1 << 20, jqMinOutputLimit, jqMinOutputLimit},
		{8 << 20, jqMinOutputLimit, jqMinOutputLimit},
		{8<<20 + 1, jqMinOutputLimit, 64<<20 + 8},
		{100 << 20, jqMinOutputLimit, 800 << 20},
		{10, 64, 80},
		{3, 64, 64},
	}
	for _, c := range cases {
		if got := jqOutputLimit(c.docLen, c.minLimit); got != c.want {
			t.Errorf("jqOutputLimit(%d, %d) = %d, want %d", c.docLen, c.minLimit, got, c.want)
		}
	}
}

// TestJQOutputCapStopsEndlessQuery runs repeat(.) with no deadline: only the
// output cap can end it.
func TestJQOutputCapStopsEndlessQuery(t *testing.T) {
	t.Parallel()
	q := jqMustCompile(t, "repeat(.)")
	got, err := q.run(context.Background(), []byte(`{"a":1}`), 4096)
	if got != nil {
		t.Errorf("data = %d bytes, want nil", len(got))
	}
	ce := jqWantUsage(t, err, "The --jq expression produced more than ",
		"Limit the results, for example with `first(...)` or `limit(n; ...)`.")
	if want := "The --jq expression produced more than 4096 bytes of output."; ce.Message != want {
		t.Errorf("message = %q, want %q", ce.Message, want)
	}
}

// TestJQOutputCapEdge checks the cap at its edge: each result of
// ".[]" on [1,2,3,4] is two bytes ("1\n"), so the whole output is 8 bytes.
func TestJQOutputCapEdge(t *testing.T) {
	t.Parallel()
	const doc = "[1,2,3,4]"
	q := jqMustCompile(t, ".[]")
	for _, limit := range []int{8, 9} {
		got, err := q.run(context.Background(), []byte(doc), limit)
		if err != nil {
			t.Fatalf("limit %d: error %v", limit, err)
		}
		if string(got) != "1\n2\n3\n4\n" {
			t.Errorf("limit %d: got %q", limit, got)
		}
	}
	for _, limit := range []int{0, 1, 7} {
		got, err := q.run(context.Background(), []byte(doc), limit)
		if got != nil {
			t.Errorf("limit %d: data = %q, want nil", limit, got)
		}
		_ = jqWantUsage(t, err, "The --jq expression produced more than ",
			"Limit the results, for example with `first(...)` or `limit(n; ...)`.")
	}
}

func TestJQTooMuchOutputMessage(t *testing.T) {
	t.Parallel()
	cases := []struct {
		limit int
		want  string
	}{
		{7, "The --jq expression produced more than 7 bytes of output."},
		{1<<20 - 1, "The --jq expression produced more than 1048575 bytes of output."},
		{1 << 20, "The --jq expression produced more than 1 MiB of output."},
		{jqMinOutputLimit, "The --jq expression produced more than 64 MiB of output."},
		{64<<20 + 8, "The --jq expression produced more than 64 MiB of output."},
		{800 << 20, "The --jq expression produced more than 800 MiB of output."},
	}
	for _, c := range cases {
		e := jqTooMuchOutputError(c.limit)
		if e.Code != clierr.Usage || e.Message != c.want {
			t.Errorf("limit %d: %s %q, want USAGE %q", c.limit, e.Code, e.Message, c.want)
		}
	}
}
