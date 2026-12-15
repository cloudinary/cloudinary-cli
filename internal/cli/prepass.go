package cli

import (
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/apicmd"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/search"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/searchfolders"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/urlcmd"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
)

// The argument pre-pass rewrites the command line before cobra parses it, for what the flag
// library cannot express: the old CLI's root-position -C and -c
// options, and the old multi-letter and two-value flags of `cld url` and `cld search`. Unknown API
// parameters are taken out by apiPrepass. It is an ordered list of rules; the first rule that
// matches a token decides what replaces it.

// prepassed is what the pre-pass took out of the command line.
type prepassed struct {
	// profile is the saved configuration named with -C or --config_saved, and profileFlag the
	// spelling used.
	profile, profileFlag string
	// url is the cloudinary:// address given with -c or --config. It is secret: the pre-pass
	// declares it the moment it is read.
	url string
	// unknown are the parameters of `cld api <group> <operation>` that the operation does
	// not declare, taken out by apiPrepass.
	unknown []apicmd.Unknown
	// verbosity is the old -v/--verbosity LEVEL, as given ("" when not given). It changes
	// nothing; the run warns once that it was accepted for compatibility.
	verbosity string
}

// prepassEnv is what a rule may use besides the tokens: the run's secret registration.
type prepassEnv struct {
	declare func(secret string) // registers a secret for masking
	// commandValueFlags returns the spellings of a command's own flags that take their value as
	// the next token (commandValueFlags in tasks.go); nil, or a nil result, means none.
	commandValueFlags func(command string) map[string]bool
}

// rewriteRule is one pre-pass rule. apply looks at args[i]: when it does not match it returns
// n == 0; when it does, n is how many tokens it consumed (from args[i]) and repl the tokens put
// in their place (nil removes them). rootOnly rules are tried only before the first command
// word, so a later token of the same spelling is left for the command's own flags. A rule with a
// command is tried only after the first command word, and only when that word is command: an old
// flag is rewritten only under the command that had it.
type rewriteRule struct {
	name     string
	rootOnly bool
	command  string
	apply    func(p *prepassed, env prepassEnv, args []string, i int) (n int, repl []string, err error)
}

// prepassRules are the rules, in the order they are tried. The bulk commands' rules come from
// bulkOldFlags (bulk.go), and those of `cld config` from configRules (config.go).
var prepassRules = append([]rewriteRule{
	{name: "old root-position config options", rootOnly: true, apply: oldConfigOption},
	{name: "old root-position verbosity", rootOnly: true, apply: oldVerbosity},
	{name: "old url short flags", command: "url", apply: oldShortFlags(urlcmd.OldShortFlags())},
	{name: "old search short flags", command: "search", apply: oldShortFlags(search.OldShortFlags())},
	{name: "old search two-value sort", command: "search", apply: oldSortFlag(search.OldTwoValueFlags())},
	{name: "old search --json FILE", command: "search", apply: oldJSONFile},
	{name: "old search_folders --json FILE", command: useName(searchfolders.Use), apply: oldJSONFile},
}, append(oldFlagRules(bulkOldFlags), configRules()...)...)

// prepass applies prepassRules to args and returns the rewritten arguments and what was taken
// out. valueFlags are the root flags that take their value as the next token (--fields x), so
// that value is never read as the first command word or matched by a rule. Everything from
// "--" on is passed through unchanged.
func prepass(args []string, valueFlags map[string]bool, env prepassEnv) ([]string, prepassed, error) {
	var p prepassed
	out := make([]string, 0, len(args))
	inRoot := true
	command := "" // the first command word
	var commandFlags map[string]bool
	// takesValue reports whether t is a flag whose value is the next token: a global flag
	// anywhere, or one of the command's own after the command word. That value is passed
	// through unchanged: `cld url x -t -rt` gives -t the value -rt.
	takesValue := func(t string) bool { return valueFlags[t] || !inRoot && commandFlags[t] }
	for i := 0; i < len(args); {
		a := args[i]
		if a == "--" {
			out = append(out, args[i:]...)
			break
		}
		n, repl, err := applyRules(&p, env, args, i, inRoot, command)
		if err != nil {
			return nil, p, err
		}
		if n > 0 {
			out = append(out, repl...)
			i += n
			if len(repl) > 0 && takesValue(repl[len(repl)-1]) && i < len(args) {
				out = append(out, args[i]) // the rewritten flag's value
				i++
			}
			continue
		}
		out = append(out, a)
		i++
		if takesValue(a) && i < len(args) {
			out = append(out, args[i]) // the flag's value
			i++
			continue
		}
		if !inRoot {
			continue
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			inRoot, command = false, a // the first command word
			if env.commandValueFlags != nil {
				commandFlags = env.commandValueFlags(a)
			}
		}
	}
	return out, p, nil
}

// applyRules tries each rule at args[i] in order and returns the first match. command is the
// first command word, "" while still in the root's flags.
func applyRules(p *prepassed, env prepassEnv, args []string, i int, inRoot bool, command string) (int, []string, error) {
	for _, r := range prepassRules {
		if r.rootOnly && !inRoot {
			continue
		}
		if r.command != "" && (inRoot || r.command != command) {
			continue
		}
		n, repl, err := r.apply(p, env, args, i)
		if err != nil || n > 0 {
			return n, repl, err
		}
	}
	return 0, nil, nil
}

// conflictFix is the fix when two options choose the credentials.
const conflictFix = "Pass only one of --profile and -c."

// oldConfigOption reads the old CLI's root-position options: -C <name> and --config_saved
// <name> (or --config_saved=<name>) name a saved configuration; -c <url> and --config <url>
// (or --config=<url>) give a cloudinary:// address, which is declared secret at once. They are
// removed from the command line. A missing value is USAGE naming the option; both kinds
// together is USAGE.
func oldConfigOption(p *prepassed, env prepassEnv, args []string, i int) (int, []string, error) {
	a := args[i]
	name, value, inline := a, "", false
	if k, v, ok := strings.Cut(a, "="); ok && strings.HasPrefix(a, "--") {
		name, value, inline = k, v, true
	}
	isURL := false
	switch name {
	case "-C", "--config_saved":
		if inline && name == "-C" {
			return 0, nil, nil
		}
	case "-c", "--config":
		if inline && name == "-c" {
			return 0, nil, nil
		}
		isURL = true
	default:
		return 0, nil, nil
	}
	n := 1
	if !inline && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
		value, n = args[i+1], 2
	}
	if isURL && value != "" {
		env.declare(value)
	}
	if strings.TrimSpace(value) == "" {
		if isURL {
			return 0, nil, usageError(name+" needs a cloudinary:// address.",
				"Pass a value: "+name+" "+config.URLShape+".")
		}
		return 0, nil, usageError(name+" needs the name of a saved configuration.", "Pass a value: "+name+" <name>.")
	}
	if isURL {
		if p.profile != "" {
			return 0, nil, usageError(p.profileFlag+" and "+name+" both choose the credentials.", conflictFix)
		}
		p.url = value
	} else {
		if p.url != "" {
			return 0, nil, usageError(name+" and -c both choose the credentials.", conflictFix)
		}
		p.profile, p.profileFlag = value, name
	}
	return n, nil, nil
}

// oldShortFlags is the rule for a command's old multi-letter short flags, which pflag cannot
// declare (-rt, -fi, -ff): each spelling in long (old to new) is replaced by its long flag, and
// -fi=value by --return-field=value. A one-letter cluster such as -q0 is not in long and is left
// to pflag.
func oldShortFlags(long map[string]string) func(*prepassed, prepassEnv, []string, int) (int, []string, error) {
	return func(_ *prepassed, _ prepassEnv, args []string, i int) (int, []string, error) {
		name, value, inline := strings.Cut(args[i], "=")
		to, ok := long[name]
		if !ok {
			return 0, nil, nil
		}
		if inline {
			return 1, []string{to + "=" + value}, nil
		}
		return 1, []string{to}, nil
	}
}

// oldSortFlag is the rule for the old two-value sort flag (-s FIELD DIR, --sort_by FIELD DIR):
// a spelling in flags followed by FIELD and DIR, where DIR is asc or desc in any case and FIELD
// has no ":" and does not start with "-", becomes the flag's long form with FIELD:DIR. Anything
// else is left as it is, for the flag's one value.
func oldSortFlag(flags map[string]string) func(*prepassed, prepassEnv, []string, int) (int, []string, error) {
	return func(_ *prepassed, _ prepassEnv, args []string, i int) (int, []string, error) {
		to, ok := flags[args[i]]
		if !ok || i+2 >= len(args) {
			return 0, nil, nil
		}
		field, dir := args[i+1], args[i+2]
		if field == "" || strings.Contains(field, ":") || strings.HasPrefix(field, "-") {
			return 0, nil, nil
		}
		if d := strings.ToLower(dir); d != "asc" && d != "desc" {
			return 0, nil, nil
		}
		return 3, []string{to, field + ":" + dir}, nil
	}
}

// oldJSONFile is the rule for the old `--json FILE` of search and search_folders, which saved
// the results to FILE. Here --json is the global output flag and takes no value, so FILE would
// silently join the search expression and nothing would be saved. --json followed by a word
// ending in .json (any case) is USAGE, before any request, with the replacement in the fix.
// Only that exact shape: --json before any other word is a normal search, and --json=true or the
// expression first get past a false alarm. It never rewrites anything.
func oldJSONFile(_ *prepassed, _ prepassEnv, args []string, i int) (int, []string, error) {
	if args[i] != "--json" || i+1 >= len(args) {
		return 0, nil, nil
	}
	file := args[i+1]
	if !strings.HasSuffix(strings.ToLower(file), ".json") {
		return 0, nil, nil
	}
	return 0, nil, usageError("--json no longer takes a file: it is the flag for JSON on stdout, so "+file+
		" would be searched for as part of the expression.",
		"To save the results to "+file+", pass --save "+file+" (add --json as well for JSON on stdout). "+
			"If "+file+" is part of the expression, put the expression first or write --json=true.")
}

// oldPairFlag is the rule for the old two-value options -o KEY VALUE and -O KEY VALUE (and their
// long spellings in flags): the spelling and the next two tokens, taken as they are even when
// they look like flags (the old CLI's click options with two values did the same), become the
// long flag and one token, assets.JoinOldPair(KEY, VALUE), which the flag's value splits again.
// Fewer than two tokens before the end or a "--" is USAGE naming the flag and the form, and so is
// a KEY or VALUE that is exactly one of cld's safety or mode flags (assets.CheckOldPair).
func oldPairFlag(flags map[string]string) func(*prepassed, prepassEnv, []string, int) (int, []string, error) {
	return func(_ *prepassed, _ prepassEnv, args []string, i int) (int, []string, error) {
		name := args[i]
		to, ok := flags[name]
		if !ok {
			return 0, nil, nil
		}
		if i+2 >= len(args) || args[i+1] == "--" || args[i+2] == "--" {
			return 0, nil, usageError(name+" needs a KEY and a VALUE.",
				"Pass two values: "+name+" KEY VALUE, for example "+name+" tags a,b.")
		}
		// A KEY or VALUE that is one of cld's own safety flags was meant as that flag: taken as
		// a value, `-o tags --dry-run` would run for real.
		if err := assets.CheckOldPair(name, args[i+1], args[i+2]); err != nil {
			return 0, nil, err
		}
		return 3, []string{to, assets.JoinOldPair(args[i+1], args[i+2])}, nil
	}
}

// targetAddress is the rule for a command whose positional argument may be a cloudinary://
// address (cld clone <target>): such an argument is declared secret the moment it is read, as
// -c's value is, so no later failure, a parse error included, can print it. It never rewrites
// anything. A flag's value never reaches it: the pre-pass passes values through with their flag.
func targetAddress(_ *prepassed, env prepassEnv, args []string, i int) (int, []string, error) {
	if a := args[i]; !strings.HasPrefix(a, "-") && strings.Contains(a, "://") && env.declare != nil {
		env.declare(a)
	}
	return 0, nil, nil
}

// rootValueFlags returns the spellings (--name and -x) of root's persistent flags that take
// their value as the next token: every flag but booleans and flags with a default when given
// bare.
func rootValueFlags(root *cobra.Command) map[string]bool {
	out := map[string]bool{}
	root.PersistentFlags().VisitAll(func(f *pflag.Flag) {
		if f.NoOptDefVal != "" {
			return
		}
		out["--"+f.Name] = true
		if f.Shorthand != "" {
			out["-"+f.Shorthand] = true
		}
	})
	return out
}

// applyCredentialOptions merges what the pre-pass read with the parsed --profile, once flags
// are parsed and before the command runs: an empty --profile is USAGE; -C (or --config_saved)
// with --profile, or a profile with -c, is USAGE with conflictFix. -C sets Options.Profile.
func (st *runState) applyCredentialOptions() error {
	o := &st.rc.Options
	if o.ProfileSet && strings.TrimSpace(o.Profile) == "" {
		return usageError("--profile needs the name of a saved configuration.", "Pass a value: --profile <name>.")
	}
	if st.pre.profile != "" {
		if o.ProfileSet {
			return usageError(st.pre.profileFlag+" and --profile both name a saved configuration.", conflictFix)
		}
		o.Profile = st.pre.profile
	}
	if st.pre.url != "" && o.Profile != "" {
		return usageError("--profile and -c both choose the credentials.", conflictFix)
	}
	st.rc.CredentialsURL = st.pre.url
	return nil
}

// verbosityLevels are the levels the old -v/--verbosity accepted (click-log's
// simple_verbosity_option: any name of the logging module's levels, in any case).
var verbosityLevels = []string{"CRITICAL", "FATAL", "ERROR", "WARNING", "WARN", "INFO", "DEBUG", "NOTSET"}

// VerbosityWarning is the warning a run with the old -v/--verbosity gives.
const VerbosityWarning = "-v/--verbosity is accepted for compatibility with the old CLI and has no effect (there is no log); --quiet drops progress and hints."

// oldVerbosity reads the old CLI's root-position -v LEVEL, -vLEVEL (a known level only), -v=LEVEL,
// --verbosity LEVEL and --verbosity=LEVEL (click-log), which only the root had: after the command
// word -v is the command's own (migrate -v/--verbose), as it was. It is removed from the command
// line and recorded; a missing or unknown level is USAGE, as click-log refused it.
func oldVerbosity(p *prepassed, _ prepassEnv, args []string, i int) (int, []string, error) {
	a := args[i]
	n, value, given := 1, "", false
	switch {
	case a == "-v" || a == "--verbosity":
		if i+1 < len(args) && args[i+1] != "--" {
			value, n, given = args[i+1], 2, true
		}
	case strings.HasPrefix(a, "--verbosity="):
		value, given = strings.TrimPrefix(a, "--verbosity="), true
	case strings.HasPrefix(a, "-v="):
		value, given = strings.TrimPrefix(a, "-v="), true
	case len(a) > 2 && strings.Trim(a[1:], "v") == "":
		// -vv, -vvv: a stacked verbosity, which the old option never was.
		return 0, nil, usageError(a+" is not an option: the old -v takes a level.",
			"Pass a level, such as -v INFO, or leave the option out: it has no effect in cld.")
	case strings.HasPrefix(a, "-v") && !strings.HasPrefix(a, "--") && slices.Contains(verbosityLevels, strings.ToUpper(a[2:])):
		// -vDEBUG; any other word (-version) is left to the flag parser, which names it.
		value, given = a[2:], true
	default:
		return 0, nil, nil
	}
	if !given {
		return 0, nil, usageError(a+" needs a level.", "Pass a level, such as -v INFO, or leave the option out: it has no effect in cld.")
	}
	if !slices.Contains(verbosityLevels, strings.ToUpper(value)) {
		return 0, nil, usageError(fmt.Sprintf("Invalid value for '--verbosity' / '-v': Must be CRITICAL, ERROR, WARNING, INFO or DEBUG, not %q.", value),
			"Pass one of CRITICAL, ERROR, WARNING, INFO or DEBUG, or leave the option out: it has no effect in cld.")
	}
	p.verbosity = value
	return n, nil, nil
}
