package cli

import (
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spf13/cobra"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/apicmd"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// declaring is a test command that declares the fields id, size and note, counts its calls
// and returns res.
func declaring(use string, res output.Result, calls *atomic.Int32) *cobra.Command {
	return withFields(command(use, "Declares its fields.", func(*runctx.Context, []string) (output.Result, error) {
		calls.Add(1)
		return res, nil
	}), "id", "size", "note")
}

func TestDeclaredFieldsCheckedBeforeTheCommandRuns(t *testing.T) {
	t.Parallel()
	const unknownNope = "Unknown field \"nope\".\nCode: USAGE\nFix: Did you mean note? Valid fields: id, size, note.\n"
	cases := []struct {
		name string
		args []string
		res  output.Result
		want result
	}{
		{"unknown field", []string{"x", "--fields", "nope"}, sampleList(), result{stderr: unknownNope, code: 2}},
		// Before, an empty list had nothing to validate against and any name was accepted.
		{"unknown field, empty result", []string{"x", "--fields", "nope"}, output.List(), result{stderr: unknownNope, code: 2}},
		{"unknown field json", []string{"x", "--fields", "zzzzzz", "--json"}, sampleList(), result{
			stderr: `{"ok":false,"error":{"code":"USAGE","exit_code":2,"message":"Unknown field \"zzzzzz\".","fix":"Valid fields: id, size, note."}}` + "\n",
			code:   2}},
		{"duplicate field", []string{"x", "--fields", "id, id"}, sampleList(), result{
			stderr: "Field \"id\" is listed more than once.\nCode: USAGE\nFix: List each field once in --fields.\n", code: 2}},
		{"fields checked before jq", []string{"x", "--fields", "nope", "--jq", ".["}, sampleList(), result{
			stderr: `{"ok":false,"error":{"code":"USAGE","exit_code":2,"message":"Unknown field \"nope\".","fix":"Did you mean note? Valid fields: id, size, note."}}` + "\n",
			code:   2}},
		{"conflict checked before fields", []string{"x", "--fields", "nope", "-q"}, sampleList(), result{
			stderr: "--fields and -q cannot be used together.\nCode: USAGE\nFix: Drop --fields, or use --json with --fields.\n", code: 2}},
	}
	for _, c := range cases {
		var calls atomic.Int32
		check(t, c.name, runArgs(c.args, declaring("x", c.res, &calls)), c.want)
		if n := calls.Load(); n != 0 {
			t.Errorf("%s: the command ran %d times, want 0", c.name, n)
		}
	}
}

func TestDeclaredFieldsValidStillRuns(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		args []string
		res  output.Result
		want result
	}{
		{"fields", []string{"x", "--fields", "size,id"}, sampleList(), result{
			stdout: "SIZE  ID\n42    a1\n7     b2\n1234  c3\n", stderr: "Listed 3.\n"}},
		{"fields trimmed", []string{"x", "--fields", " note ", "--json"}, sampleList(), result{
			stdout: `[{"note":"plain"},{"note":"<&> tag"},{"note":"café"}]` + "\n", stderr: `{"ok":true}` + "\n"}},
		{"fields, empty result", []string{"x", "--fields", "note"}, output.List(), result{stderr: "No results.\n"}},
		{"no fields", []string{"x", "-q"}, sampleList(), result{stdout: "a1\nb2\nc3\n", stderr: "Listed 3.\n"}},
	}
	for _, c := range cases {
		var calls atomic.Int32
		check(t, c.name, runArgs(c.args, declaring("x", c.res, &calls)), c.want)
		if n := calls.Load(); n != 1 {
			t.Errorf("%s: the command ran %d times, want 1", c.name, n)
		}
	}
}

// A command that declares no fields keeps the old behaviour: --fields is checked against its
// result after it runs.
func TestUndeclaredFieldsCheckedAfterTheCommandRuns(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	check(t, "unknown field", runArgs([]string{"x", "--fields", "nope"}, mustNotRun("x", &calls)), result{
		stderr: completedText("Shown.", "Unknown field \"nope\".", "Valid fields: id, size, tags."), code: 2})
	if n := calls.Load(); n != 1 {
		t.Errorf("the command ran %d times, want 1", n)
	}
}

func TestBuiltInFieldsCheckedBeforeRunning(t *testing.T) {
	t.Parallel()
	cases := []struct {
		args []string
		want result
	}{
		{[]string{"errors", "--fields", "nope"}, result{
			stderr: "Unknown field \"nope\".\nCode: USAGE\nFix: Valid fields: code, exit_code, meaning, fix.\n", code: 2}},
		{[]string{"errors", "--fields", "cod", "--json"}, result{
			stderr: `{"ok":false,"error":{"code":"USAGE","exit_code":2,"message":"Unknown field \"cod\".","fix":"Did you mean code? Valid fields: code, exit_code, meaning, fix."}}` + "\n",
			code:   2}},
		{[]string{"--version", "--fields", "nope"}, result{
			stderr: "Unknown field \"nope\".\nCode: USAGE\nFix: Valid fields: version, commit, date.\n", code: 2}},
		{[]string{"--version", "--fields", "commits"}, result{
			stderr: "Unknown field \"commits\".\nCode: USAGE\nFix: Did you mean commit? Valid fields: version, commit, date.\n", code: 2}},
		{[]string{"errors", "--fields", "nope", "-q"}, result{
			stderr: "--fields and -q cannot be used together.\nCode: USAGE\nFix: Drop --fields, or use --json with --fields.\n", code: 2}},
	}
	for _, c := range cases {
		check(t, strings.Join(c.args, " "), runArgs(c.args), c.want)
	}
}

// Every command the root runs declares its fields, so --fields is always checked before a
// command runs. The hidden stand-in for cobra's help command returns no data and is exempt.
func TestEveryCommandDeclaresItsFields(t *testing.T) {
	t.Parallel()
	root := newRoot(&runctx.Options{})
	expandAPI(root, "", true) // every API operation, as a run that asks for it builds it
	if got := declaredFields(root); len(got) == 0 {
		t.Errorf("the root (cld --version) declares no fields")
	}
	var walk func(*cobra.Command)
	walk = func(cmd *cobra.Command) {
		for _, c := range cmd.Commands() {
			walk(c)
			if c.Hidden || !c.Runnable() || c.Name() == noHelpName || apiHelpOnly(c) {
				continue
			}
			if len(declaredFields(c)) == 0 {
				t.Errorf("%q declares no fields; register it with withFields", c.CommandPath())
			}
		}
	}
	walk(root)
}

func TestWithFields(t *testing.T) {
	t.Parallel()
	cmd := withFields(&cobra.Command{Use: "x"}, "a", "b_c", "d")
	if got := declaredFields(cmd); strings.Join(got, "|") != "a|b_c|d" {
		t.Errorf("declaredFields = %q, want [a b_c d]", got)
	}
	if got := declaredFields(&cobra.Command{Use: "y"}); got != nil {
		t.Errorf("undeclared: declaredFields = %q, want nil", got)
	}
	for _, bad := range []string{"", "a,b"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("withFields(%q) did not panic", bad)
				}
			}()
			withFields(&cobra.Command{Use: "z"}, "ok", bad)
		}()
	}
}

// apiHelpOnly reports whether c is `cld api` or one of its groups, which only show help
// (apicmd.HelpOnlyAnnotation): the annotation alone is not enough, c must be `api` under the
// root, or a direct child of it with operations under it.
func apiHelpOnly(c *cobra.Command) bool {
	if c.Annotations[apicmd.HelpOnlyAnnotation] != "true" {
		return false
	}
	p := c.Parent()
	switch {
	case c.Name() == apicmd.Use && p != nil && !p.HasParent():
		return true
	case p != nil && p.Name() == apicmd.Use && p.Parent() != nil && !p.Parent().HasParent():
		return c.HasSubCommands()
	}
	return false
}
