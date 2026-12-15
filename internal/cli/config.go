package cli

import (
	"strings"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/configcmd"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
)

// `cld config`: built from its package's Use, Short, Long,
// Examples, Fields and BindFlags, with a fresh set of options for this root. Root help lists it
// just before `whoami`, the other command about credentials.
//
// Its old flags that pflag cannot declare are rewritten by the pre-pass under `config` only
// (configRules): the multi-letter shorts (-ls, -rm, -url, -ud, -ra, -j) and the two values of
// -n NAME ADDRESS. Every address on its command line, given to -n, -url or as a positional
// argument, is declared secret by the pre-pass the moment it is read, before cobra parses the
// flags, so no failure, a flag parse error included, can print it.

// configName is the command's name: the first word of its usage line.
var configName = useName(configcmd.Use)

// newConfig builds `cld config`. Its data depends on the action the flags choose (a detail view,
// list rows or a write result), so --fields is checked against that action's fields
// (Options.ResultFields), and not before the run for the detail view, whose options depend on
// the address (Options.LenientFields): the result's own fields are checked then.
func newConfig() *cobra.Command {
	opts := &configcmd.Options{}
	cmd := withFields(command(configcmd.Use, configcmd.Short, opts.Run), configcmd.Fields()...)
	cmd.Long = configcmd.Long
	cmd.Args = argsBetween(configcmd.MinArgs, configcmd.MaxArgs)
	setExamples(cmd, configcmd.Examples()...)
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return stateOf(cmd).call(opts.Run, args, opts.ResultFields(), opts.LenientFields())
	}
	configcmd.BindFlags(cmd.Flags(), opts)
	return cmd
}

// configAddressFlags are the spellings of config's flag whose value is an address to save, and
// the long flag each becomes.
var configAddressFlags = map[string]string{"-url": "--from-url", "--from-url": "--from-url", "--from_url": "--from_url"}

// configOwnFlags are config's own flags that a NAME or ADDRESS of -n must not be: taken as a
// value, `-n prod --no-check <address>` would save "--no-check" as the address (refused later,
// but with a less clear message) and `-n prod <address>` followed by nothing would be missed.
var configOwnFlags = []string{"--set-default", "--no-check", "--lock-timeout"}

// configRules are the pre-pass rules of `cld config`, tried in this order after the command
// word: the address flag -url (and its long spellings), any positional address, the two values
// of -n, then the multi-letter shorts.
func configRules() []rewriteRule {
	return []rewriteRule{
		{name: "config address flag", command: configName, apply: configAddressFlag},
		{name: "config positional address", command: configName, apply: targetAddress},
		{name: "config -n NAME ADDRESS", command: configName, apply: configNewPair(configcmd.OldTwoValueFlags())},
		{name: "config short flags", command: configName, apply: oldShortFlags(configcmd.OldShortFlags())},
	}
}

// configAddressFlag is the rule for -url ADDRESS, --from-url ADDRESS, --from_url ADDRESS and
// their "=" forms: the address is declared secret as it is read, and -url becomes --from-url.
// The value itself is left for the flag (the pre-pass passes the next token through with it); a
// missing value is pflag's error, which names only the flag.
func configAddressFlag(_ *prepassed, env prepassEnv, args []string, i int) (int, []string, error) {
	name, value, inline := strings.Cut(args[i], "=")
	to, ok := configAddressFlags[name]
	if !ok {
		return 0, nil, nil
	}
	declare := func(v string) {
		if env.declare != nil && strings.TrimSpace(v) != "" {
			env.declare(v)
		}
	}
	if inline {
		declare(value)
		return 1, []string{to + "=" + value}, nil
	}
	if i+1 < len(args) && args[i+1] != "--" {
		declare(args[i+1])
	}
	return 1, []string{to}, nil
}

// configNewPair is the rule for the old two-value -n NAME ADDRESS (and --new NAME ADDRESS): the
// spelling and the next two tokens, taken as they are, become --new and one token,
// assets.JoinOldPair(NAME, ADDRESS), which the command splits again. The ADDRESS, and a NAME that
// looks like an address, is declared secret first, before any error. Fewer than two tokens before
// the end or a "--" is USAGE; so is a NAME or ADDRESS that is a flag of cld, alone or with "="
// (assets.IsPairSafetyFlag with config's own flags), which the user surely meant as a flag.
func configNewPair(flags map[string]string) func(*prepassed, prepassEnv, []string, int) (int, []string, error) {
	return func(_ *prepassed, env prepassEnv, args []string, i int) (int, []string, error) {
		name := args[i]
		to, ok := flags[name]
		if !ok {
			return 0, nil, nil
		}
		var values []string
		for _, v := range args[i+1 : min(i+3, len(args))] {
			if v == "--" {
				break
			}
			values = append(values, v)
		}
		// An address never starts with "-": a flag in its place is not declared, so the error
		// below can name it.
		for k, v := range values {
			if env.declare != nil && strings.TrimSpace(v) != "" &&
				(strings.Contains(v, "://") || k == 1 && !strings.HasPrefix(v, "-")) {
				env.declare(v)
			}
		}
		if len(values) < 2 {
			return 0, nil, usageError(name+" needs a NAME and an ADDRESS.",
				"Pass both: cld config "+name+" <name> "+config.URLShape+".")
		}
		// A NAME with a control character, the joining separator among them, would be split
		// at it later and refused with the address's message: refuse it here as a name.
		if strings.IndexFunc(values[0], unicode.IsControl) >= 0 {
			return 0, nil, config.ValidName(values[0])
		}
		for _, v := range values {
			if assets.IsPairSafetyFlag(v, configOwnFlags...) {
				return 0, nil, usageError(name+" takes a NAME and an ADDRESS, and "+v+" is a flag of cld.",
					"Put "+v+" before "+name+", or give "+name+" both its values: "+name+" <name> <address>.")
			}
		}
		return 3, []string{to, assets.JoinOldPair(values[0], values[1])}, nil
	}
}
