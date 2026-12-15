package cli

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/compat"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/notifications"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/suggest"
)

// `cld admin` and `cld uploader` run the old CLI's grammar,
// and so do `cld utils`, `cld provisioning` and `cld collections`.
// Their words are not cobra flags: before cobra parses the command line, compatSplit keeps the
// global flags (with their values) in front of a "--" and passes every other word after it, as
// positional arguments, to compat.ParseArgv. Two old forms are routed here too: `cld <method>`
// when <method> is not a command of the tree (routeCompat), `cld upload <file> key=value`
// (oldUploadForm), and `cld notifications <channel>` (oldNotificationsForm).

// newCompat builds the old-grammar command of family f.
func newCompat(f compat.Family) *cobra.Command {
	cmd := &cobra.Command{
		Use:   compat.Use(f),
		Short: compat.Short(f),
		Long:  compat.Long(f),
		Args:  cobra.ArbitraryArgs,
	}
	// The server's JSON has no fixed fields, so --fields is not checked before the run.
	withLenientFields(cmd, compat.Fields()...)
	setExamples(cmd, compat.Examples(f)...)
	run := compat.Command(f)
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		st := stateOf(cmd)
		withTips := func(rc *runctx.Context, args []string) (output.Result, error) {
			res, err := run(rc, args)
			if err == nil && len(st.compatTips) > 0 {
				res.Tips = append(slices.Clone(st.compatTips), res.Tips...)
			}
			return res, err
		}
		err := st.call(withTips, args, declaredFields(cmd), lenientFields(cmd))
		if errors.Is(err, compat.ErrHelp) {
			st.result, st.helpFor = output.Result{}, cmd
			return nil
		}
		return err
	}
	return cmd
}

// isCompat reports whether name is an old-grammar command: `admin`, `uploader`, `utils`,
// `provisioning` or `collections`.
func isCompat(name string) bool {
	return slices.Contains(compat.Families(), compat.Family(name))
}

// oldNotificationsForm reports whether `cld notifications ...` at args[at] is the old CLI's root
// shortcut for `cld admin notifications` (the word now names the new group): its first
// positional word is there and is not one of the group's subcommands (a channel name, or
// key=value). It returns that word. It is decided by the words only.
func oldNotificationsForm(root *cobra.Command, args []string, at int) (string, bool) {
	valueFlags := rootValueFlags(root)
	group := rootCommand(root, args[at])
	for i := at + 1; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			if i+1 < len(args) {
				return args[i+1], !isSubcommand(group, args[i+1])
			}
			return "", false
		case strings.HasPrefix(a, "-") && a != "-":
			if !strings.Contains(a, "=") && valueFlags[a] {
				i++
			}
		default:
			return a, !isSubcommand(group, a)
		}
	}
	return "", false
}

// rootCommand returns root's command named name, or nil.
func rootCommand(root *cobra.Command, name string) *cobra.Command {
	for _, c := range root.Commands() {
		if c.Name() == name {
			return c
		}
	}
	return nil
}

// subcommandNames returns the names of group's subcommands.
func subcommandNames(group *cobra.Command) []string {
	var out []string
	for _, c := range group.Commands() {
		out = append(out, c.Name())
	}
	return out
}

// isSubcommand reports whether name names a subcommand of group.
func isSubcommand(group *cobra.Command, name string) bool {
	return group != nil && slices.Contains(subcommandNames(group), name)
}

// routeCompat rewrites args for the old grammar when the first command word, at args[at], asks
// for it: `admin` and `uploader` themselves; `upload` with an old key=value argument (run as
// `uploader upload`); and an old method name that is not a command of the tree (run as `admin
// <method>`, or `uploader <method>`, as the old CLI routed it). It returns the arguments to
// parse and the tips the run adds. Other command lines are returned unchanged. A global flag
// with no value is USAGE naming it.
func routeCompat(goos string, root *cobra.Command, args []string, at int) ([]string, []string, error) {
	word := args[at]
	var tips []string
	switch {
	case isCompat(word):
	case word == "upload" && oldUploadForm(root, args, at):
		args = slices.Concat(args[:at], []string{string(compat.Uploader)}, args[at:])
		tips = append(tips, "Old form detected: ran as cld uploader upload. New form: cld upload <file> --param key=value")
	case word == notifications.GroupUse && isRootCommand(root, word):
		sub, ok := oldNotificationsForm(root, args, at)
		if !ok {
			return args, nil, nil
		}
		if group := rootCommand(root, word); group != nil {
			if near := suggest.Closest(sub, subcommandNames(group)); len(near) > 0 {
				// A typo of receive or ack, not a channel: nothing is sent. The old route to a
				// channel of that name is named.
				err := unknownCommandWith(group, sub, near)
				var e *clierr.Error
				if errors.As(err, &e) {
					e.Fix += " " + notifications.OldChannelRoute(goos, sub)
				}
				return nil, nil, err
			}
		}
		args = slices.Concat(args[:at], []string{string(compat.Admin)}, args[at:])
		tips = append(tips, "Old form: ran as cld admin notifications.")
	case !isRootCommand(root, word):
		f, ok := compat.RootShortcut(word)
		if !ok {
			return args, nil, nil
		}
		args = slices.Concat(args[:at], []string{string(f)}, args[at:])
		tips = append(tips, fmt.Sprintf("Old form: ran as cld %s %s.", f, word))
	default:
		return args, nil, nil
	}
	out, err := compatSplit(root, compat.Family(args[at]), args, at)
	return out, tips, err
}

// isRootCommand reports whether name names a command under root, hidden ones included.
func isRootCommand(root *cobra.Command, name string) bool {
	for _, c := range root.Commands() {
		if c.Name() == name || c.HasAlias(name) {
			return true
		}
	}
	return false
}

// compatSplit separates the words after args[at] (`admin` or `uploader`): the global flags,
// with their values, stay in front, and every other word follows a "--", in order, for
// compat.ParseArgv. A global flag is --name or --name=value for a flag of root, -h, or a
// cluster of root's one-letter flags (-q, -0, -q0). The values of an old option (-o KEY VALUE,
// -ff FIELD, --save FILE) go with it even when they look like flags, and everything from a "--"
// typed by the user goes to the old grammar, that "--" included.
func compatSplit(root *cobra.Command, f compat.Family, args []string, at int) ([]string, error) {
	long := rootFlagKinds(root)
	short := map[byte]bool{} // shorthand -> takes a value
	root.PersistentFlags().VisitAll(func(fl *pflag.Flag) {
		if fl.Shorthand != "" {
			short[fl.Shorthand[0]] = fl.NoOptDefVal == ""
		}
	})
	var globals, old []string
	for i := at + 1; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			old = append(old, args[i:]...)
			i = len(args)
		case strings.HasPrefix(a, "--"):
			name, _, inline := strings.Cut(a[2:], "=")
			if takes, ok := long[name]; ok {
				globals = append(globals, a)
				if takes && !inline {
					if i+1 >= len(args) {
						return nil, usageError("--"+name+" needs a value.", "Pass a value: --"+name+" <value>.")
					}
					globals = append(globals, args[i+1])
					i++
				}
				continue
			}
			n := min(compat.OptionValues(f, a), len(args)-i-1)
			old = append(old, args[i:i+1+n]...)
			i += n
		case a == "-h" || shortCluster(a, short):
			globals = append(globals, a)
			if last := a[len(a)-1]; len(a) > 1 && short[last] {
				if i+1 >= len(args) {
					return nil, usageError(a+" needs a value.", "Pass a value: "+a+" <value>.")
				}
				globals = append(globals, args[i+1])
				i++
			}
		default:
			n := min(compat.OptionValues(f, a), len(args)-i-1)
			old = append(old, args[i:i+1+n]...)
			i += n
		}
	}
	out := slices.Concat(args[:at+1], globals)
	if len(old) > 0 {
		out = append(append(out, "--"), old...)
	}
	return out, nil
}

// shortCluster reports whether a is "-" followed only by root's one-letter flags (-q, -0, -q0).
func shortCluster(a string, short map[byte]bool) bool {
	if len(a) < 2 || a[0] != '-' || a[1] == '-' {
		return false
	}
	for i := 1; i < len(a); i++ {
		if _, ok := short[a[i]]; !ok {
			return false
		}
	}
	return true
}

// oldParamRE matches an old key=value parameter.
var oldParamRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// oldUploadForm reports whether `cld upload ...` at args[at] is the old CLI's form: a positional
// argument after the first has the shape key=value (oldParamRE). It is decided by shape only,
// never by the file system, so the same line always runs the same command; a file whose name
// looks like key=value is uploaded by writing it as ./name.
func oldUploadForm(root *cobra.Command, args []string, at int) bool {
	valueFlags := rootValueFlags(root)
	for _, c := range root.Commands() {
		if c.Name() == args[at] {
			c.Flags().VisitAll(func(fl *pflag.Flag) {
				if fl.NoOptDefVal == "" {
					valueFlags["--"+fl.Name] = true
					if fl.Shorthand != "" {
						valueFlags["-"+fl.Shorthand] = true
					}
				}
			})
		}
	}
	var positional []string
	for i := at + 1; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			if !strings.Contains(a, "=") && valueFlags[a] {
				i++
			}
			continue
		}
		positional = append(positional, a)
	}
	for i, p := range positional {
		if i > 0 && oldParamRE.MatchString(p) {
			return true
		}
	}
	return false
}

// oldAgent is the error for the old CLI's `cld agent ...` (signup, cloud create, cloud claim),
// which cld does not have: cld init creates a claimable cloud. It is also the error for the old
// `cld make`, dropped for good. words are the command words from
// `agent` on. The fix names the equivalent of the subcommand given, or says there is none.
func oldAgent(words []string) error {
	sub := strings.Join(words[1:min(len(words), 3)], " ")
	var msg, fix string
	switch {
	case words[0] == "make":
		return usageError("The old make command is not provided: it printed widget template code.",
			"Use the Cloudinary documentation's code samples for the widget instead.")
	case sub == "cloud create":
		msg = "The old agent commands are not provided: cld init creates a claimable cloud."
		fix = "Run cld init --claimable (--email for EMAIL, --ip, --name, --goal for --agent-goal); it saves the cloud and returns its claim_url."
	case sub == "cloud claim":
		msg = "The old agent commands are not provided: cld whoami shows the claim link of a saved claimable cloud."
		fix = "Run cld whoami --profile <name> --fields claim_url, and open the link in a browser."
	case len(words) > 1 && words[1] == "signup":
		msg = "The old agent signup is not provided: no command creates a Cloudinary account."
		fix = "Sign up at https://cloudinary.com/users/register_free and save the account with cld config -n <name> <address>, or get a temporary cloud with cld init --claimable."
	default:
		msg = "The old agent commands are not provided."
		fix = "Use cld init --claimable to create a claimable cloud, and cld whoami --fields claim_url for its claim link."
	}
	return usageError(msg, fix)
}
