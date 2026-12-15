package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// TestHelpGolden compares help with the golden files byte for byte: text help of the root,
// a command and a hidden command, and the root's JSON help.
func TestHelpGolden(t *testing.T) {
	t.Parallel()
	root := readGolden(t, "help/root.golden")
	for _, args := range [][]string{nil, {"--help"}, {"-h"}, {"--help", "--version"}, {"--no-input", "--help"}} {
		check(t, fmt.Sprintf("%q", args), runArgs(args), result{stdout: root})
	}
	// The long form describes each global flag on its own line; JSON help is the same with it.
	rootAll := readGolden(t, "help/root-all.golden")
	for _, args := range [][]string{{"--help", "--all"}, {"--all", "--help"}, {"--all"}, {"--no-input", "--help", "--all"}} {
		check(t, fmt.Sprintf("%q", args), runArgs(args), result{stdout: rootAll})
	}
	errorsHelp := readGolden(t, "help/errors.golden")
	for _, args := range [][]string{{"errors", "--help"}, {"errors", "-h"}, {"--help", "errors"}} {
		check(t, fmt.Sprintf("%q", args), runArgs(args), result{stdout: errorsHelp})
	}
	check(t, "debug contract --help", runArgs([]string{"debug", "contract", "--help"}),
		result{stdout: readGolden(t, "help/debug-contract.golden")})
	whoamiHelp := readGolden(t, "help/whoami.golden")
	for _, args := range [][]string{{"whoami", "--help"}, {"whoami", "-h"}, {"--help", "whoami"}} {
		check(t, fmt.Sprintf("%q", args), runArgs(args), result{stdout: whoamiHelp})
	}
	// The task commands, the bulk commands, config
	// and completion: one golden each.
	for _, name := range []string{"upload", "ls", "get", "url", "search", "tag", "mv", "rm", "download",
		"sync", "upload_dir", "clone", "regen_derived", "migrate", "search_folders", "config", "completion", "init"} {
		want := readGolden(t, "help/"+name+".golden")
		for _, args := range [][]string{{name, "--help"}, {name, "-h"}, {"--help", name}} {
			check(t, fmt.Sprintf("%q", args), runArgs(args), result{stdout: want})
		}
	}
	rootJSON := readGolden(t, "help/root.json.golden")
	for _, args := range [][]string{{"--help", "--json"}, {"--json", "--help"}, {"-h", "--json"}, {"--json", "-h"}, {"--json"}} {
		check(t, fmt.Sprintf("%q", args), runArgs(args), result{stdout: rootJSON, stderr: okLine})
	}
}

// TestRootHelp checks the shape of root help: under 40 lines with the real tree, one line per
// visible command, no hidden command, every global flag by group, and the pointers to `cld
// errors`, command help and `cld --help --all`.
func TestRootHelp(t *testing.T) {
	t.Parallel()
	// The line budget is the real tree's; the run below adds a test command.
	full := runArgs(nil)
	if n := strings.Count(full.stdout, "\n"); full.code != 0 || n >= 40 {
		t.Errorf("root help is %d lines (exit %d), want under 40:\n%s", n, full.code, full.stdout)
	}
	// The contract's limit is under 40. Listing the global flags by group keeps the real tree
	// (26 commands today, init, login and logout included) at 39
	// lines; this number tracks today's help. There is no room left: the next command needs
	// root help condensed first.
	if n := strings.Count(full.stdout, "\n"); n > 39 {
		t.Errorf("root help is %d lines, want at most 39:\n%s", n, full.stdout)
	}
	// Every global flag is in root text help: its long name, and its short form beside it.
	var opts runctx.Options
	newRoot(&opts).PersistentFlags().VisitAll(func(f *pflag.Flag) {
		want := "--" + f.Name
		if f.Shorthand != "" {
			want = "-" + f.Shorthand + "/" + want
		}
		if !strings.Contains(full.stdout, want+" ") && !strings.Contains(full.stdout, want+")") && !strings.Contains(full.stdout, want+"\n") {
			t.Errorf("root help does not list the global flag %s", want)
		}
	})
	// Command summaries fit in 100 columns.
	for _, line := range strings.Split(full.stdout, "\n") {
		if strings.HasPrefix(line, helpIndent) && len(line) > 100 {
			t.Errorf("root help line is %d columns, want at most 100: %q", len(line), line)
		}
	}
	hidden := returning("secretcmd", sampleObject(), nil)
	hidden.Hidden = true
	got := runArgs(nil, returning("show", sampleObject(), nil), hidden)
	if got.code != 0 || got.stderr != "" {
		t.Fatalf("exit %d, stderr %q", got.code, got.stderr)
	}
	lines := strings.Split(strings.TrimSuffix(got.stdout, "\n"), "\n")
	if len(lines) != strings.Count(full.stdout, "\n")+1 {
		t.Errorf("root help with one more command is %d lines, want one more than the real tree's", len(lines))
	}
	for _, want := range []string{
		"Usage:\n  cld <command> [flags]\n",
		// The task commands first, then the bulk commands, then api, admin, uploader, learn,
		// config, whoami and errors; others (show) after, by name.
		"\nCommands:\n" +
			"  upload          Upload files, folders or remote files; re-running skips what is already there.\n" +
			"  ls              List assets: one page, or every page of IDs with -q.\n" +
			"  get             Show one asset's details.\n" +
			"  url             Build an asset's delivery URL with no network call (the asset need not exist).\n" +
			"  search          Search assets with a search expression; one page, or every page with -A.\n" +
			"  tag             Add a tag to assets, or remove it; re-running is safe.\n" +
			"  mv              Rename an asset, or move assets into an asset folder.\n" +
			"  rm              Remove assets by public ID; asks first (--yes off a terminal).\n" +
			"  download        Save an asset's original to a local file; asks before replacing one.\n" +
			"  sync            Keep a local folder and a Cloudinary folder in step (--push or --pull).\n" +
			"  upload_dir      Upload a folder of assets, keeping its folder structure.\n" +
			"  clone           Copy assets found by a search to another product environment.\n" +
			"  regen_derived   Regenerate the derived assets of a transformation; asks first (-F or --yes).\n" +
			"  migrate         Have Cloudinary fetch a file of URLs through an auto-upload mapping.\n" +
			"  search_folders  Search folders with a search expression; one page, or every page with -A.\n" +
			"  api             Call any Cloudinary API operation (177 operations in 34 groups).\n" +
			"  admin           Run an Admin API method in the old CLI's grammar.\n" +
			"  uploader        Run an Upload API method in the old CLI's grammar.\n" +
			"  learn           Print a guide for agents: rules, commands, workflows, errors, transformations.\n" +
			"  init            Set up credentials: connect an account, or get a temporary claimable cloud.\n" +
			"  login           Sign in with a browser and save clouds of the account as configurations.\n" +
			"  logout          End a sign-in: revoke it, delete its tokens and remove its configurations.\n" +
			"  config          Show, list and save configurations, and choose the default.\n" +
			"  whoami          Show which credentials cld would use, and check them.\n" +
			"  errors          List the error codes, their exit codes and how to fix them.\n" +
			"  completion      Print a shell completion script for bash, zsh, fish or PowerShell.\n" +
			"  show            Test command show.\n\n",
		// The global flags by group, one line each (room for every command); the two
		// spellings of --no-input together.
		"\nGlobal flags:\n" +
			"  Output:  --json  --ndjson  -q/--ids  -0/--null  --fields <fields>  --jq <expression>  --quiet\n" +
			"  Safety:  --no-input (--non-interactive)  --yes  --dry-run\n" +
			"  Run:     --profile <name>  --timeout <secs>  --max-wait <secs>  --referral <value>\n" +
			"  Help:    --help  --version\n\n",
		"Run `cld <command> --help` for details, `cld errors` for error codes and fixes, `cld --version` for the version.\n" +
			"Run `cld --help --all` to see what each global flag does.\n",
	} {
		if !strings.Contains(got.stdout, want) {
			t.Errorf("root help lacks %q:\n%s", want, got.stdout)
		}
	}
	for _, line := range lines {
		if f := strings.Fields(line); len(f) > 0 && slices.Contains([]string{"debug", noHelpName, "secretcmd"}, f[0]) {
			t.Errorf("root help lists a hidden command: %q", line)
		}
	}
	for _, boilerplate := range []string{"Available Commands", "Use \"", "help for", "autocompletion"} {
		if strings.Contains(got.stdout, boilerplate) {
			t.Errorf("root help has cobra boilerplate %q", boilerplate)
		}
	}
}

// TestFlagGroups checks the grouped form of the global flags: groups in their fixed order
// whatever the declaration order, short forms and value names, an alias in brackets after its
// flag, a flag with no group or an unlisted one on the "Other" line, and no line for an empty
// group.
func TestFlagGroups(t *testing.T) {
	t.Parallel()
	flags := []helpFlag{
		{Name: "--help", group: helpGroupHelp},
		{Name: "--ids", Short: "-q", group: helpGroupOutput},
		{Name: "--loose"},
		{Name: "--stray", group: "Unlisted"},
		{Name: "--jq", placeholder: "expression", group: helpGroupOutput},
		{Name: "--no-input", group: helpGroupSafety},
		{Name: "--non-interactive", aliasOf: "--no-input", group: helpGroupSafety},
	}
	want := "" +
		"  Output:  -q/--ids  --jq <expression>\n" +
		"  Safety:  --no-input (--non-interactive)\n" +
		"  Help:    --help\n" +
		"  Other:   --loose  --stray\n"
	if got := flagGroups(flags); got != want {
		t.Errorf("flagGroups:\n%s\nwant:\n%s", got, want)
	}
}

// TestCommandHelp checks command and group help: usage, summary, flags, examples, and a
// pointer to the global flags; hidden commands still have help when asked for directly.
func TestCommandHelp(t *testing.T) {
	t.Parallel()
	got := runArgs([]string{"show", "--help"}, returning("show", sampleObject(), nil))
	check(t, "show --help", got, result{stdout: "Usage:\n  cld show [flags]\n\nTest command show.\n\n" +
		"Run `cld --help` to see the global flags.\n"})

	got = runArgs([]string{"debug"})
	want := "Usage:\n  cld debug <command> [flags]\n\nDiagnostic commands. Not a stable surface.\n\n" +
		"Commands:\n  contract  Diagnostic: exercise the output contract. Not a product command.\n\n" +
		"Run `cld debug <command> --help` for details.\nRun `cld --help` to see the global flags.\n"
	check(t, "debug", got, result{stdout: want})
	check(t, "debug --help", runArgs([]string{"debug", "--help"}), result{stdout: want})

	// The stand-in for cobra's help command is not a command and has no help.
	for _, args := range [][]string{{noHelpName, "--help"}, {noHelpName, "-h", "--json"}} {
		got := runArgs(args)
		if got.code != 2 || got.stdout != "" || !strings.Contains(got.stderr, "USAGE") {
			t.Errorf("%q: exit %d, stdout %q, stderr %q; want USAGE", args, got.code, got.stdout, got.stderr)
		}
	}

	// A root with no visible commands shows its use line and no command list.
	var opts runctx.Options
	root := newRoot(&opts)
	root.RemoveCommand(root.Commands()...)
	root.LocalFlags() // merges the persistent flags into Flags(), as parsing does in a run
	if bare := helpText(root); strings.Contains(bare, "Commands:") || !strings.HasPrefix(bare, "Usage:\n  cld [flags]\n") ||
		strings.Contains(bare, "<command> --help") {
		t.Errorf("help with no commands:\n%s", bare)
	}
}

// flagsCommand is a test command with one flag of each kind: a default, a short form, a
// named value, a list, an int and a hidden flag.
func flagsCommand() *cobra.Command {
	cmd := returning("flags", sampleObject(), nil)
	setExamples(cmd, "cld flags --mode slow")
	f := cmd.Flags()
	f.String("mode", "fast", "Run in this `MODE`")
	f.IntP("count", "n", 0, "How many")
	f.StringSlice("tags", nil, "Tags to add")
	f.Bool("force", false, "Do it anyway")
	f.Bool("on", true, "Stay on")
	f.String("secret", "", "Hidden")
	_ = f.MarkHidden("secret")
	return cmd
}

func TestFlagHelp(t *testing.T) {
	t.Parallel()
	got := runArgs([]string{"flags", "--help"}, flagsCommand())
	check(t, "text", got, result{stdout: "Usage:\n  cld flags [flags]\n\nTest command flags.\n\n" +
		"Flags:\n" +
		"  -n, --count int     How many\n" +
		"      --force         Do it anyway\n" +
		"      --mode MODE     Run in this MODE (default fast)\n" +
		"      --on            Stay on (default true)\n" +
		"      --tags strings  Tags to add\n" +
		"\nExamples:\n  cld flags --mode slow\n\nRun `cld --help` to see the global flags.\n"})

	got = runArgs([]string{"flags", "--help", "--json"}, flagsCommand())
	check(t, "json", got, result{stdout: `{"name":"cld flags","summary":"Test command flags.","usage":"cld flags [flags]","flags":[` +
		`{"name":"--count","short":"-n","type":"int","description":"How many"},` +
		`{"name":"--force","type":"bool","description":"Do it anyway"},` +
		`{"name":"--mode","type":"string","default":"fast","description":"Run in this MODE"},` +
		`{"name":"--on","type":"bool","default":"true","description":"Stay on"},` +
		`{"name":"--tags","type":"list","description":"Tags to add"}],` +
		`"examples":["cld flags --mode slow"]}` + "\n", stderr: okLine})
}

// TestHelpSameEverywhere checks that help on stdout does not depend on the terminal state or
// the environment (bare `cld` for a person at a terminal, the welcome screen, excepted), and
// that stderr is empty without --json.
func TestHelpSameEverywhere(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{nil, {"--help"}, {"errors", "--help"}, {"debug", "contract", "-h"}, {"--help", "--json"}, {"errors", "-h", "--json"}} {
		jsonOn := slices.Contains(args, "--json")
		var first string
		for i, env := range []map[string]string{nil, {"CI": "true"}, {"NO_COLOR": "1", "COLUMNS": "20", "TERM": "xterm-256color"}} {
			for mask := 0; mask < 8; mask++ {
				rc, _, _ := runctx.NewTest("", env)
				rc.GOOS = "linux" // the Unix rules for styling, on every machine (Windows': style.Detect's tests)
				rc.StdinIsTerminal, rc.StdoutIsTerminal, rc.StderrIsTerminal = mask&1 != 0, mask&2 != 0, mask&4 != 0
				styled := runWith(context.Background(), rc, args)
				got := unstyled(styled)
				// Text help on a stdout that takes colour is styled; JSON help, and help anywhere
				// else, is not (TestStyleHelp*).
				if wantStyled := mask&2 != 0 && i == 0 && !jsonOn; strings.Contains(styled.stdout, "\x1b") != wantStyled {
					t.Errorf("%q env %v terminals %03b: styled %v, want %v", args, env, mask, !wantStyled, wantStyled)
				}
				// The one exception: bare `cld` with stdin and stdout on
				// a terminal, not CI, shows the welcome screen (TestWelcomeGate). In the third
				// environment COLUMNS=20 is too narrow for it, so that one is help too.
				if args == nil && mask&3 == 3 && i == 0 {
					if !strings.Contains(got.stdout, "Cloudinary CLI") || got.stderr != "" || got.code != 0 {
						t.Errorf("bare cld on a terminal: exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
					}
					continue
				}
				wantErr := ""
				if jsonOn {
					wantErr = okLine
				}
				if got.code != 0 || got.stdout == "" || got.stderr != wantErr {
					t.Errorf("%q env %v terminals %03b: exit %d, stdout %q, stderr %q", args, env, mask, got.code, got.stdout, got.stderr)
				}
				if i == 0 && mask == 0 {
					first = got.stdout
				} else if got.stdout != first {
					t.Errorf("%q env %v terminals %03b: stdout differs:\n%s\nwant:\n%s", args, env, mask, got.stdout, first)
				}
			}
		}
	}
}

// TestHelpJSON checks JSON help: the summary line, --quiet and CLD_NO_SUMMARY, root-only keys,
// child commands by full path and summary only, --jq, and unknown commands.
func TestHelpJSON(t *testing.T) {
	t.Parallel()
	hidden := func() *cobra.Command {
		c := returning("secretcmd", sampleObject(), nil)
		c.Hidden = true
		return c
	}
	got := runArgs([]string{"--help", "--json"}, returning("show", sampleObject(), nil), hidden())
	var doc helpDoc
	if err := json.Unmarshal([]byte(got.stdout), &doc); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, got.stdout)
	}
	wantCmds := []helpCommand{
		{"cld upload", "Upload files, folders or remote files; re-running skips what is already there."},
		{"cld ls", "List assets: one page, or every page of IDs with -q."},
		{"cld get", "Show one asset's details."},
		{"cld url", "Build an asset's delivery URL with no network call (the asset need not exist)."},
		{"cld search", "Search assets with a search expression; one page, or every page with -A."},
		{"cld tag", "Add a tag to assets, or remove it; re-running is safe."},
		{"cld mv", "Rename an asset, or move assets into an asset folder."},
		{"cld rm", "Remove assets by public ID; asks first (--yes off a terminal)."},
		{"cld download", "Save an asset's original to a local file; asks before replacing one."},
		{"cld sync", "Keep a local folder and a Cloudinary folder in step (--push or --pull)."},
		{"cld upload_dir", "Upload a folder of assets, keeping its folder structure."},
		{"cld clone", "Copy assets found by a search to another product environment."},
		{"cld regen_derived", "Regenerate the derived assets of a transformation; asks first (-F or --yes)."},
		{"cld migrate", "Have Cloudinary fetch a file of URLs through an auto-upload mapping."},
		{"cld search_folders", "Search folders with a search expression; one page, or every page with -A."},
		{"cld api", "Call any Cloudinary API operation (177 operations in 34 groups)."},
		{"cld admin", "Run an Admin API method in the old CLI's grammar."},
		{"cld uploader", "Run an Upload API method in the old CLI's grammar."},
		{"cld learn", "Print a guide for agents: rules, commands, workflows, errors, transformations."},
		{"cld init", "Set up credentials: connect an account, or get a temporary claimable cloud."},
		{"cld login", "Sign in with a browser and save clouds of the account as configurations."},
		{"cld logout", "End a sign-in: revoke it, delete its tokens and remove its configurations."},
		{"cld config", "Show, list and save configurations, and choose the default."},
		{"cld whoami", "Show which credentials cld would use, and check them."},
		{"cld errors", "List the error codes, their exit codes and how to fix them."},
		{"cld completion", "Print a shell completion script for bash, zsh, fish or PowerShell."},
		{"cld show", "Test command show."},
	}
	if !slices.Equal(doc.Commands, wantCmds) {
		t.Errorf("commands = %+v, want %+v", doc.Commands, wantCmds)
	}
	if doc.Version == "" || len(doc.GlobalFlags) == 0 || len(doc.Flags) != 0 {
		t.Errorf("root: version %q, %d global flags, %d flags; want a version, global flags and no own flags",
			doc.Version, len(doc.GlobalFlags), len(doc.Flags))
	}

	// version and global_flags are at the root only.
	got = runArgs([]string{"errors", "--help", "--json"})
	if strings.Contains(got.stdout, `"version"`) || strings.Contains(got.stdout, `"global_flags"`) ||
		!strings.HasPrefix(got.stdout, `{"name":"cld errors","summary":`) || !strings.HasSuffix(got.stdout, "}\n") ||
		strings.Count(got.stdout, "\n") != 1 {
		t.Errorf("errors --help --json: %q", got.stdout)
	}

	// The summary line follows the usual rules.
	rootJSON := runArgs([]string{"--help", "--json"}).stdout
	check(t, "quiet", runArgs([]string{"--help", "--json", "--quiet"}), result{stdout: rootJSON})
	rc, _, _ := runctx.NewTest("", map[string]string{noSummaryEnv: "1"})
	check(t, "CLD_NO_SUMMARY", runWith(context.Background(), rc, []string{"--help", "--json"}), result{stdout: rootJSON})

	// --jq implies --json and applies to the help document.
	var names string
	for _, n := range []string{"upload", "ls", "get", "url", "search", "tag", "mv", "rm", "download",
		"sync", "upload_dir", "clone", "regen_derived", "migrate", "search_folders", "api", "admin", "uploader",
		"learn", "init", "login", "logout", "config", "whoami", "errors", "completion"} {
		names += `"cld ` + n + `"` + "\n"
	}
	check(t, "jq", runArgs([]string{"--help", "--jq", ".commands[].name"}), result{stdout: names, stderr: okLine})
	got = runArgs([]string{"--help", "--jq", ".["})
	if got.code != 2 || got.stdout != "" || !strings.Contains(got.stderr, `"code":"USAGE"`) {
		t.Errorf("invalid --jq with --help: exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}

	// An unknown command is USAGE with empty stdout, also with --help --json.
	for _, args := range [][]string{{"nope", "--help", "--json"}, {"nope", "-h", "--json"}, {"debug", "nope", "--help", "--json"}} {
		got := runArgs(args)
		if got.code != 2 || got.stdout != "" || !strings.HasPrefix(got.stderr, `{"ok":false,"error":{"code":"USAGE"`) ||
			strings.Count(got.stderr, "\n") != 1 {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", args, got.code, got.stdout, got.stderr)
		}
	}
}

// walkCommands calls fn on cmd and every command under it, hidden ones included, except the
// `no-help` stand-in, which is not a command.
func walkCommands(cmd *cobra.Command, fn func(*cobra.Command)) {
	if cmd.Name() == noHelpName && cmd.HasParent() {
		return
	}
	fn(cmd)
	for _, c := range cmd.Commands() {
		walkCommands(c, fn)
	}
}

// commandTree builds a fresh root, with cobra's help stand-in in place and every API
// operation built (a run builds `cld api` only when asked for it), for walking.
func commandTree() *cobra.Command {
	var opts runctx.Options
	root := newRoot(&opts)
	expandAPI(root, "", true)
	root.InitDefaultHelpCmd()
	return root
}

// pathArgs is the command line that reaches cmd: its path without `cld`.
func pathArgs(cmd *cobra.Command) []string {
	return strings.Fields(cmd.CommandPath())[1:]
}

// TestHelpJSONEveryCommand runs the schema checker on the JSON help of every command in the
// tree, hidden ones included, and checks the text help of each exits 0.
func TestHelpJSONEveryCommand(t *testing.T) {
	t.Parallel()
	n := 0
	walkCommands(commandTree(), func(cmd *cobra.Command) {
		n++
		args := append(pathArgs(cmd), "--help", "--json")
		got := runArgs(args)
		if got.code != 0 || got.stderr != okLine {
			t.Errorf("%q: exit %d, stderr %q", args, got.code, got.stderr)
		}
		if errs := helpSchemaErrors([]byte(got.stdout)); errs != nil {
			t.Errorf("%q breaks help.schema.json: %q\n%s", args, errs, got.stdout)
		}
		if !strings.HasPrefix(got.stdout, fmt.Sprintf(`{"name":%q,`, cmd.CommandPath())) || !strings.HasSuffix(got.stdout, "}\n") {
			t.Errorf("%q: stdout %q", args, got.stdout)
		}
		text := runArgs(append(pathArgs(cmd), "--help"))
		if text.code != 0 || text.stderr != "" || !strings.HasPrefix(text.stdout, "Usage:\n  "+cmd.CommandPath()) {
			t.Errorf("%q --help: exit %d, stderr %q, stdout %q", pathArgs(cmd), text.code, text.stderr, text.stdout)
		}
	})
	if n < 4 { // cld, errors, debug, debug contract
		t.Errorf("walked %d commands, want at least 4", n)
	}
}

// TestEveryCommandHasSummaryAndExamples fails if a command lacks a summary, or a runnable
// command lacks an example. A group (a command with subcommands) needs only a summary; the
// root is a group that also runs `cld --version`, so it needs examples too.
func TestEveryCommandHasSummaryAndExamples(t *testing.T) {
	t.Parallel()
	walkCommands(commandTree(), func(cmd *cobra.Command) {
		if strings.TrimSpace(cmd.Short) == "" {
			t.Errorf("%q has no summary", cmd.CommandPath())
		}
		runnable := cmd.Runnable() && (!cmd.HasSubCommands() || !cmd.HasParent())
		if runnable && len(examplesOf(cmd)) == 0 {
			t.Errorf("%q has no example", cmd.CommandPath())
		}
		for _, e := range examplesOf(cmd) {
			if !strings.HasPrefix(e, cmd.CommandPath()+" ") && e != cmd.CommandPath() {
				t.Errorf("%q: example %q does not start with the command", cmd.CommandPath(), e)
			}
		}
	})
}

// TestExamplesRun runs every example in the tree through the runner. An example must not be a
// USAGE error; one that demonstrates a failure must exit with that failure's code. Each runs in
// a fresh example directory (exampleDir), so an example may name the files there and may write
// files without leaving any behind; it changes the working directory, so it is not parallel.
func TestExamplesRun(t *testing.T) {
	failing := map[string]clierr.Code{
		"cld debug contract --fail NOT_FOUND --json":         clierr.NotFound,
		"cld debug contract --batch 3 --fail-items 1 --json": clierr.Partial,
		// Ending a sign-in that does not exist is NOT_FOUND. (cld login's examples are dry runs:
		// none may reach the real authorization server.)
		"cld logout my-cloud --yes": clierr.NotFound,
	}
	seen := 0
	walkCommands(commandTree(), func(cmd *cobra.Command) {
		for _, e := range examplesOf(cmd) {
			seen++
			if strings.ContainsAny(e, `"'\$`+"`") {
				t.Errorf("example %q has shell quoting", e)
			}
			args := strings.Split(e, " ")[1:]
			// Commands that call the API (cld whoami) need credentials and an answer: the
			// run has dummy credentials and a fake API, so no example reaches the network.
			var got result
			t.Run(e, func(t *testing.T) {
				t.Chdir(exampleDir(t))
				got = runOffline(withExampleHome(t, nil), args)
			})
			want := 0
			if code, ok := failing[e]; ok {
				want = clierr.ExitCode(code)
			}
			if got.code != want || got.code == clierr.ExitCode(clierr.Usage) {
				t.Errorf("example %q: exit %d, want %d; stderr %q", e, got.code, want, got.stderr)
			}
		}
	})
	if seen == 0 {
		t.Error("no examples found")
	}
}
