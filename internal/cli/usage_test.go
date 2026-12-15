package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// usageText is the plain stderr of a USAGE error.
func usageText(message, fix string) string {
	return message + "\nCode: USAGE\nFix: " + fix + "\n"
}

// usageLine is the --json summary line of a USAGE error.
func usageLine(message, fix string) string {
	return fmt.Sprintf(`{"ok":false,"error":{"code":"USAGE","exit_code":2,"message":%q,"fix":%q}}`+"\n", message, fix)
}

// suggestCommands are test-only commands for the suggestion cases: two near names and a hidden
// one, four names one edit apart, a visible group with a visible and a hidden subcommand, and
// a command with two near flags and a hidden one.
func suggestCommands() []*cobra.Command {
	hidden := returning("lest", sampleObject(), nil)
	hidden.Hidden = true
	group := &cobra.Command{Use: "assets", Short: "Assets.", Args: rootArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		stateOf(cmd).helpFor = cmd
		return nil
	}}
	hiddenChild := returning("lost", sampleObject(), nil)
	hiddenChild.Hidden = true
	group.AddCommand(returning("list", sampleObject(), nil), hiddenChild)
	modes := returning("modes", sampleObject(), nil)
	modes.Flags().String("mode", "", "A mode")
	modes.Flags().String("made", "", "Made")
	modes.Flags().String("mide", "", "Hidden")
	_ = modes.Flags().MarkHidden("mide")
	cmds := []*cobra.Command{returning("list", sampleObject(), nil), returning("lost", sampleObject(), nil), hidden, group, modes}
	for _, n := range []string{"tap", "tag", "tan", "tab"} {
		cmds = append(cmds, returning(n, sampleObject(), nil))
	}
	return cmds
}

func TestUnknownCommandSuggestions(t *testing.T) {
	t.Parallel()
	const rootHelp = "Run `cld --help` to see the commands."
	const debugHelp = "Run `cld debug --help` to see the commands."
	errrors := `unknown command "errrors" for "cld"`
	cases := []struct {
		args   []string
		stderr string
	}{
		{[]string{"errrors"}, usageText(errrors, "Did you mean `cld errors`? "+rootHelp)},
		{[]string{"errrors", "--json"}, usageLine(errrors, "Did you mean `cld errors`? "+rootHelp)},
		{[]string{"errrors", "--help"}, usageText(errrors, "Did you mean `cld errors`? "+rootHelp)},
		{[]string{"errror"}, usageText(`unknown command "errror" for "cld"`, "Did you mean `cld errors`? "+rootHelp)},
		// 4 runes allow one edit; "eror" is two from "errors".
		{[]string{"eror"}, usageText(`unknown command "eror" for "cld"`, rootHelp)},
		{[]string{"nope"}, usageText(`unknown command "nope" for "cld"`, rootHelp)},
		// The hidden `debug` is never suggested, and nothing under it either.
		{[]string{"debg", "contract"}, usageText(`unknown command "debg" for "cld"`, rootHelp)},
		{[]string{"debug", "contarct"}, usageText(`unknown command "contarct" for "cld debug"`, debugHelp)},
		{[]string{"debug", "contarct", "--help"}, usageText(`unknown command "contarct" for "cld debug"`, debugHelp)},
		// There is no help command, and cobra's completion entry points get no suggestion.
		{[]string{"help"}, usageText(`unknown command "help" for "cld"`, rootHelp)},
		{[]string{noHelpName}, usageText(`unknown command "no-help" for "cld"`, rootHelp)},
		// (A completion request, __complete first, is answered instead: complete_test.go.)
		{[]string{"--quiet", "__complete", "errors"}, usageText(`unknown command "__complete" for "cld"`, rootHelp)},
		{[]string{"--no-input", "__completeNoDesc", "errrors"}, usageText(`unknown command "__completeNoDesc" for "cld"`, rootHelp)},
		{[]string{""}, usageText(`unknown command "" for "cld"`, rootHelp)},
	}
	for _, c := range cases {
		check(t, fmt.Sprintf("%q", c.args), runArgs(c.args), result{stderr: c.stderr, code: 2})
	}
}

func TestUnknownCommandSeveralSuggestions(t *testing.T) {
	t.Parallel()
	const rootHelp = "Run `cld --help` to see the commands."
	const assetsHelp = "Run `cld assets --help` to see the commands."
	cases := []struct {
		args   []string
		stderr string
	}{
		// Two near visible commands; the hidden `lest` is as near but never named.
		{[]string{"lust"}, usageText(`unknown command "lust" for "cld"`, "Did you mean `cld list` or `cld lost`? "+rootHelp)},
		// Four are one edit from "tax": the first three, in name order.
		{[]string{"tax"}, usageText(`unknown command "tax" for "cld"`, "Did you mean `cld tab`, `cld tag` or `cld tan`? "+rootHelp)},
		// Under a visible group: the full command line, and the group's help.
		{[]string{"assets", "lst"}, usageText(`unknown command "lst" for "cld assets"`, "Did you mean `cld assets list`? "+assetsHelp)},
		{[]string{"assets", "lst", "--help"}, usageText(`unknown command "lst" for "cld assets"`, "Did you mean `cld assets list`? "+assetsHelp)},
		// The group's hidden `lost` is never named.
		{[]string{"assets", "lust"}, usageText(`unknown command "lust" for "cld assets"`, "Did you mean `cld assets list`? "+assetsHelp)},
	}
	for _, c := range cases {
		check(t, fmt.Sprintf("%q", c.args), runArgs(c.args, suggestCommands()...), result{stderr: c.stderr, code: 2})
	}
}

func TestDidYouMean(t *testing.T) {
	t.Parallel()
	cases := []struct {
		names []string
		want  string
	}{
		{nil, ""},
		{[]string{"`cld a`"}, "Did you mean `cld a`? "},
		{[]string{"`cld a`", "`cld b`"}, "Did you mean `cld a` or `cld b`? "},
		{[]string{"`cld a`", "`cld b`", "`cld c`"}, "Did you mean `cld a`, `cld b` or `cld c`? "},
	}
	for _, c := range cases {
		if got := didYouMean(c.names); got != c.want {
			t.Errorf("didYouMean(%q) = %q, want %q", c.names, got, c.want)
		}
	}
}

func TestUnknownFlagSuggestions(t *testing.T) {
	t.Parallel()
	const errorsHelp = "Run `cld errors --help` to see the flags."
	const rootHelp = "Run `cld --help` to see the flags."
	cases := []struct {
		args   []string
		stderr string
	}{
		{[]string{"errors", "--jsn"}, usageText("unknown flag: --jsn", "Did you mean --json? "+errorsHelp)},
		{[]string{"errors", "--jsn", "--json"}, usageLine("unknown flag: --jsn", "Did you mean --json? "+errorsHelp)},
		{[]string{"errors", "--jsn=true"}, usageText("unknown flag: --jsn", "Did you mean --json? "+errorsHelp)},
		{[]string{"errors", "--feilds", "x"}, usageText("unknown flag: --feilds", "Did you mean --fields? "+errorsHelp)},
		{[]string{"errors", "--no-inputt"}, usageText("unknown flag: --no-inputt", "Did you mean --no-input? "+errorsHelp)},
		{[]string{"--verison"}, usageText("unknown flag: --verison", "Did you mean --version? "+rootHelp)},
		{[]string{"--nope"}, usageText("unknown flag: --nope", rootHelp)},
		// cobra takes the word after an unknown flag as its value, so it finds no command and
		// the root's flags and help are offered; after a known flag the command is found.
		{[]string{"--jsn", "errors"}, usageText("unknown flag: --jsn", "Did you mean --json? "+rootHelp)},
		{[]string{"--json", "errors", "--jsn"}, usageLine("unknown flag: --jsn", "Did you mean --json? "+errorsHelp)},
		// An unknown shorthand gets no suggestion, alone or in a group.
		{[]string{"errors", "-x"}, usageText("unknown shorthand flag: 'x' in -x", errorsHelp)},
		{[]string{"errors", "-qx"}, usageText("unknown shorthand flag: 'x' in -x", errorsHelp)},
		{[]string{"---json"}, usageText("bad flag syntax: ---json", rootHelp)},
		// 4 runes allow one edit; "fial" is two from "fail".
		{[]string{"debug", "contract", "--fial", "x"}, usageText("unknown flag: --fial", "Run `cld debug contract --help` to see the flags.")},
		{[]string{"debug", "contract", "--fails", "x"}, usageText("unknown flag: --fails", "Did you mean --fail? Run `cld debug contract --help` to see the flags.")},
	}
	for _, c := range cases {
		check(t, fmt.Sprintf("%q", c.args), runArgs(c.args), result{stderr: c.stderr, code: 2})
	}

	// Several near flags, in name order; the hidden --mide is as near but never named.
	check(t, "modes --mde", runArgs([]string{"modes", "--mde", "x"}, suggestCommands()...), result{
		stderr: usageText("unknown flag: --mde", "Did you mean --made or --mode? Run `cld modes --help` to see the flags."), code: 2})
	check(t, "modes --mid", runArgs([]string{"modes", "--mid", "x"}, suggestCommands()...), result{
		stderr: usageText("unknown flag: --mid", "Run `cld modes --help` to see the flags."), code: 2})
}

func TestOtherFlagErrors(t *testing.T) {
	t.Parallel()
	const errorsHelp = "Run `cld errors --help` to see the flags."
	cases := []struct {
		args   []string
		stderr string
	}{
		{[]string{"errors", "--fields"}, usageText("flag needs an argument: --fields", "Pass a value: --fields <value>. "+errorsHelp)},
		{[]string{"--json", "errors", "--fields"}, usageLine("flag needs an argument: --fields", "Pass a value: --fields <value>. "+errorsHelp)},
		{[]string{"errors", "--json=maybe"}, usageText(
			`invalid argument "maybe" for "--json" flag: strconv.ParseBool: parsing "maybe": invalid syntax`,
			"--json takes true or false. "+errorsHelp)},
		{[]string{"errors", `--fields="a`}, usageText(
			`invalid argument "\"a" for "--fields" flag: parse error on line 1, column 3: extraneous or missing " in quoted-field`,
			"--fields takes a comma-separated list. "+errorsHelp)},
		{[]string{"debug", "contract", "--http-status", "x"}, usageText(
			`invalid argument "x" for "--http-status" flag: strconv.Atoi: parsing "x": invalid syntax`,
			"--http-status takes a whole number. Run `cld debug contract --help` to see the flags.")},
	}
	for _, c := range cases {
		check(t, fmt.Sprintf("%q", c.args), runArgs(c.args), result{stderr: c.stderr, code: 2})
	}
}

// TestFlagFixReadsTypedErrors feeds flagFix the errors a real pflag parse returns, one per
// error type it relies on, so a pflag change that drops a type breaks this test rather than
// silently losing the fix.
func TestFlagFixReadsTypedErrors(t *testing.T) {
	t.Parallel()
	cmd := &cobra.Command{Use: "cld"}
	cmd.Flags().Bool("json", false, "")
	cmd.Flags().String("fields", "", "")
	cmd.Flags().Int("count", 0, "")
	cmd.Flags().StringSlice("cols", nil, "")
	cmd.Flags().BoolP("ids", "q", false, "")
	const help = "Run `cld --help` to see the flags."
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"--jsn"}, "Did you mean --json? " + help},
		{[]string{"--zzzzzz"}, help},
		{[]string{"-x"}, help},
		{[]string{"-qx"}, help},
		{[]string{"--fields"}, "Pass a value: --fields <value>. " + help},
		{[]string{"--json=maybe"}, "--json takes true or false. " + help},
		{[]string{"--count=x"}, "--count takes a whole number. " + help},
		{[]string{`--cols="a`}, "--cols takes a comma-separated list. " + help},
		{[]string{"---x"}, help},
	}
	for _, c := range cases {
		fs := pflag.NewFlagSet("t", pflag.ContinueOnError)
		fs.SetOutput(&bytes.Buffer{})
		fs.AddFlagSet(cmd.Flags())
		err := fs.Parse(c.args)
		if err == nil {
			t.Fatalf("%q: parse succeeded", c.args)
		}
		if got := flagFix(cmd, err); got != c.want {
			t.Errorf("%q (%v): fix %q, want %q", c.args, err, got, c.want)
		}
	}
	if got := flagFix(cmd, errors.New("something else")); got != help {
		t.Errorf("untyped error: fix %q, want %q", got, help)
	}
}

// usageSummary is the --json summary line of a USAGE error; decoding rejects any other key.
type usageSummary struct {
	OK    *bool `json:"ok"`
	Error *struct {
		Code     string `json:"code"`
		ExitCode int    `json:"exit_code"`
		Message  string `json:"message"`
		Fix      string `json:"fix"`
	} `json:"error"`
}

// TestMalformedCommandLinesAreUsage checks that no malformed command line lets a cobra or
// pflag error through untyped (which would be INTERNAL): each is exit 2, USAGE, a real fix
// and empty stdout, in text and with --json.
func TestMalformedCommandLinesAreUsage(t *testing.T) {
	t.Parallel()
	lines := [][]string{
		{"errrors"}, {"nope"}, {"debug", "nope"}, {"debug", "contarct"}, {"errrors", "--help"},
		{"--nope", "errors"}, {"errors", "--nope"}, {"errors", "-x"}, {"errors", "-qx"}, {"---json"},
		{"errors", "--fields"}, {"errors", "--json=maybe"}, {"debug", "contract", "--http-status", "x"},
		{"debug", "contract", "--fail"}, {"errors", "extra"}, {"debug", "contract", "extra"},
		{"--version", "extra"}, {"errors", "--", "x"}, {"--", "errors"}, {""}, {"errors", ""},
		{"-"}, {"errors", "-"}, {"help"}, {noHelpName}, {"--no-input", "__complete"}, {"--no-input", "__complete", "x"},
	}
	for _, args := range lines {
		name := fmt.Sprintf("%q", args)
		got := runArgs(args)
		if got.code != 2 || got.stdout != "" {
			t.Errorf("%s: exit %d, stdout %q, want exit 2 and no stdout (stderr %q)", name, got.code, got.stdout, got.stderr)
		}
		text := strings.Split(strings.TrimSuffix(got.stderr, "\n"), "\n")
		if len(text) != 3 || text[1] != "Code: USAGE" || !strings.HasPrefix(text[2], "Fix: ") {
			t.Errorf("%s: stderr is not a USAGE error: %q", name, got.stderr)
		} else if fix := strings.TrimPrefix(text[2], "Fix: "); strings.TrimSpace(fix) == "" || strings.Contains(fix, "Shown per case") {
			t.Errorf("%s: fix %q is empty or the registry placeholder", name, fix)
		}

		// --json goes first, so a `--` in args cannot make it an argument.
		got = runArgs(append([]string{"--json"}, args...))
		if got.code != 2 || got.stdout != "" {
			t.Errorf("%s --json: exit %d, stdout %q", name, got.code, got.stdout)
		}
		stderrLines := strings.Split(strings.TrimSuffix(got.stderr, "\n"), "\n")
		last := stderrLines[len(stderrLines)-1]
		var sum usageSummary
		dec := json.NewDecoder(strings.NewReader(last))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&sum); err != nil || sum.OK == nil || *sum.OK || sum.Error == nil {
			t.Errorf("%s --json: last stderr line is not an ok:false summary (%v): %q", name, err, last)
			continue
		}
		if e := sum.Error; e.Code != "USAGE" || e.ExitCode != 2 || e.Message == "" ||
			strings.TrimSpace(e.Fix) == "" || strings.Contains(e.Fix, "Shown per case") {
			t.Errorf("%s --json: summary error %+v", name, *e)
		}
	}
}

// TestHelpShorthandStillShowsHelp checks that -h is still a help request, not an unknown
// shorthand.
func TestHelpShorthandStillShowsHelp(t *testing.T) {
	t.Parallel()
	got := runArgs([]string{"errors", "-h"})
	if got.code != 0 || got.stderr != "" || !strings.HasPrefix(got.stdout, "Usage:\n  cld errors") {
		t.Errorf("errors -h: exit %d, stderr %q, stdout:\n%s", got.code, got.stderr, got.stdout)
	}
	// A run that only shows help never calls the command.
	called := false
	show := command("show", "Shows.", func(*runctx.Context, []string) (output.Result, error) {
		called = true
		return sampleObject(), nil
	})
	if got := runArgs([]string{"show", "-h"}, show); got.code != 0 || called {
		t.Errorf("show -h: exit %d, called %v", got.code, called)
	}
}

// TestOldCredentialFlagAfterCommand: -C, --config_saved, -c and --config are accepted only
// before the command; after it they are USAGE with a fix that shows where they go.
func TestOldCredentialFlagAfterCommand(t *testing.T) {
	t.Parallel()
	const fixC = "Put -C <name> before the command (cld -C <name> whoami), or use --profile <name>."
	const fixc = "Put -c <url> before the command (cld -c <url> whoami), or set CLOUDINARY_URL."
	for args, want := range map[string]string{
		"whoami -C prod --json":                     fixC,
		"whoami -Cprod --json":                      fixC,
		"whoami --config_saved prod --json":         fixC,
		"whoami -c cloudinary://k:s@c --json":       fixc,
		"whoami --config cloudinary://k:s@c --json": fixc,
	} {
		got := runOffline(nil, strings.Fields(args))
		s := wantError(t, args, got, clierr.Usage)
		if s.Error.Fix != want {
			t.Errorf("%s: fix %q, want %q", args, s.Error.Fix, want)
		}
	}
}
