package cli

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/compat"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/suggest"
)

// didYouMean returns "Did you mean A? ", "Did you mean A or B? " or "Did you mean A, B or C? "
// for names, or "" when there are none. It ends with a space, ready to go before a help pointer.
func didYouMean(names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return "Did you mean " + names[0] + "? "
	}
	last := len(names) - 1
	return "Did you mean " + strings.Join(names[:last], ", ") + " or " + names[last] + "? "
}

// underHidden reports whether cmd or any command above it is hidden. Nothing under a hidden
// command is offered as a suggestion, so a typo never reveals a hidden command.
func underHidden(cmd *cobra.Command) bool {
	for c := cmd; c != nil; c = c.Parent() {
		if c.Hidden {
			return true
		}
	}
	return false
}

// commandSuggestions returns the visible subcommands of parent closest to name, as full command
// lines in backticks (`cld errors`). Hidden and deprecated commands, cobra's help command and
// every command under a hidden group are never offered, except the old-grammar commands hidden
// from root help (utils, provisioning, collections), which are offered at the root.
func commandSuggestions(parent *cobra.Command, name string) []string {
	if underHidden(parent) {
		return nil
	}
	var names []string
	for _, c := range parent.Commands() {
		if c.IsAvailableCommand() {
			names = append(names, c.Name())
		}
	}
	if !parent.HasParent() {
		// The old-grammar commands hidden from root help are still suggested for a typo.
		for _, f := range compat.Families() {
			if !slices.Contains(names, string(f)) {
				names = append(names, string(f))
			}
		}
		// `cld <method>` runs an old method (routeCompat), so the old names are candidates too.
		for _, f := range []compat.Family{compat.Admin, compat.Uploader} {
			for _, m := range compat.Methods(f) {
				if fam, ok := compat.RootShortcut(m.Name); ok && fam == f && !slices.Contains(names, m.Name) {
					names = append(names, m.Name)
				}
			}
		}
	}
	near := suggest.Closest(name, names)
	if !parent.HasParent() && len(near) == 0 && len(name) >= 4 {
		// A shortened old-grammar command (provision for provisioning) is suggested too.
		for _, f := range compat.Families() {
			if strings.HasPrefix(string(f), strings.ToLower(name)) {
				near = append(near, string(f))
			}
		}
	}
	for i, n := range near {
		near[i] = "`" + parent.CommandPath() + " " + n + "`"
	}
	return near
}

// flagSuggestions returns the visible flags of cmd (its own and the global ones) closest to
// name, as --name. Hidden and deprecated flags are never offered.
func flagSuggestions(cmd *cobra.Command, name string) []string {
	var names []string
	cmd.Flags().VisitAll(func(f *pflag.Flag) {
		if !f.Hidden && f.Deprecated == "" {
			names = append(names, f.Name)
		}
	})
	near := suggest.Closest(name, names)
	for i, n := range near {
		near[i] = "--" + n
	}
	return near
}

// flagFix is the fix for a flag parse error on cmd. It reads pflag's typed errors, never their
// text: an unknown long flag gets the closest flags of cmd, a missing value names the
// flag, an invalid value says what the flag takes. Every fix ends with a pointer to cmd's help.
func flagFix(cmd *cobra.Command, err error) string {
	help := fmt.Sprintf("Run `%s --help` to see the flags.", cmd.CommandPath())
	var (
		notExist   *pflag.NotExistError
		needsValue *pflag.ValueRequiredError
		invalid    *pflag.InvalidValueError
	)
	switch {
	case errors.As(err, &notExist):
		if fix := oldCredentialFlagFix(cmd, notExist); fix != "" {
			return fix
		}
		// An unknown shorthand is one letter: nothing is close enough to suggest.
		if notExist.GetSpecifiedShortnames() != "" {
			return help
		}
		return didYouMean(flagSuggestions(cmd, notExist.GetSpecifiedName())) + help
	case errors.As(err, &needsValue):
		if f := needsValue.GetFlag(); f != nil {
			return fmt.Sprintf("Pass a value: --%s <value>. %s", f.Name, help)
		}
	case errors.As(err, &invalid):
		if f := invalid.GetFlag(); f != nil {
			return valueFix(f) + " " + help
		}
	}
	return help
}

// oldCredentialFlagFix is the fix when one of the old CLI's credential flags (-C, --config_saved,
// -c, --config), which cld accepts only before the command name, is given after it: it shows
// where it goes, and the flag or variable that works anywhere. It is "" for any other flag.
func oldCredentialFlagFix(cmd *cobra.Command, e *pflag.NotExistError) string {
	path := strings.TrimPrefix(cmd.CommandPath(), cmd.Root().Name()+" ")
	name := e.GetSpecifiedName()
	if e.GetSpecifiedShortnames() != "" && name != "" {
		name = name[:1] // the unknown letter of a shorthand group
	}
	switch name {
	case "C", "config_saved":
		return fmt.Sprintf("Put -C <name> before the command (cld -C <name> %s), or use --profile <name>.", path)
	case "c", "config":
		return fmt.Sprintf("Put -c <url> before the command (cld -c <url> %s), or set CLOUDINARY_URL.", path)
	}
	return ""
}

// valueFix says what kind of value flag f takes.
func valueFix(f *pflag.Flag) string {
	switch f.Value.Type() {
	case "bool":
		return fmt.Sprintf("--%s takes true or false.", f.Name)
	case "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64", "count":
		return fmt.Sprintf("--%s takes a whole number.", f.Name)
	case "stringSlice":
		return fmt.Sprintf("--%s takes a comma-separated list.", f.Name)
	case "secs":
		if sv, ok := f.Value.(*secondsValue); ok && sv.zeroOK {
			return fmt.Sprintf("--%s takes a number of seconds, 0 or more, such as 30 or 2.5.", f.Name)
		}
		return fmt.Sprintf("--%s takes a number of seconds greater than 0, such as 30 or 2.5.", f.Name)
	}
	return fmt.Sprintf("Check the value given to --%s.", f.Name)
}
