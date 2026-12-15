// Package cli is the command layer: the root command, its global flags and the runner that
// runs one command line. It is the only package besides internal/commands that imports cobra.
package cli

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/api/ops"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/apicmd"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/compat"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/debugcmd"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/errorscmd"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/initcmd"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/learn"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/version"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/whoami"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// mousetrapOnce switches off cobra's Windows "started from Explorer" pause exactly once, so
// building roots concurrently does not race on the package variable.
var mousetrapOnce sync.Once

// noHelpName is the name of the hidden stand-in that stops cobra adding a `help` command.
const noHelpName = "no-help"

// newRoot builds the root command with every global flag bound to opts.
// cobra never writes: its output goes to io.Discard and errors and usage are silenced.
func newRoot(opts *runctx.Options) *cobra.Command {
	mousetrapOnce.Do(func() { cobra.MousetrapHelpText = "" }) // never block on Windows

	root := &cobra.Command{
		Use:               "cld",
		Short:             "Work with Cloudinary from the command line.",
		SilenceErrors:     true,
		SilenceUsage:      true,
		CompletionOptions: cobra.CompletionOptions{DisableDefaultCmd: true}, // cld completion is ours
		Args:              rootArgs,
		RunE:              rootRun,
	}
	withFields(root, version.Fields()...) // the fields of `cld --version`
	setExamples(root, version.Examples()...)
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	root.SetFlagErrorFunc(flagError)
	root.SetHelpFunc(func(cmd *cobra.Command, _ []string) {
		st := stateOf(cmd)
		st.parsed = !st.flagFailed // -h stops pflag before the flags after it
		// cobra handles --help before a group's Args, so `cld nope --help` and
		// `cld debug nope --help` land here.
		if cmd.HasSubCommands() && cmd.Flags().NArg() > 0 {
			st.helpErr = unknownCommand(cmd, cmd.Flags().Arg(0))
			return
		}
		// The stand-in for cobra's help command is not a command: it has no help either.
		if cmd.Name() == noHelpName && cmd.Parent() == cmd.Root() {
			st.helpErr = unknownCommand(cmd.Root(), noHelpName)
			return
		}
		st.helpFor = cmd
	})
	// The contract has no `cld help`. cobra adds its help command whenever the root has
	// subcommands; a hidden stand-in that fails like an unknown command takes its place.
	root.SetHelpCommand(&cobra.Command{
		Use:    noHelpName,
		Hidden: true,
		Args:   cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			stateOf(cmd).parsed = true
			return unknownCommand(cmd.Root(), noHelpName)
		},
	})

	f := root.PersistentFlags()
	f.SortFlags = false // help lists the global flags in the order they are defined
	f.BoolVar(&opts.JSON, "json", false, "Print data as one JSON document and end stderr with a summary line")
	f.BoolVar(&opts.NDJSON, "ndjson", false, "Print one JSON object per line")
	f.BoolVarP(&opts.IDs, "ids", "q", false, "Print one ID per line; ambiguous if an ID has spaces or newlines (use -0)")
	f.BoolVarP(&opts.Null, "null", "0", false, "Print IDs separated by NUL; implies --ids")
	f.StringSliceVar(&opts.Fields, "fields", nil, "Show only these `fields`, comma-separated, in this order; all for every field")
	f.StringVar(&opts.JQ, "jq", "", "Apply the jq `expression` to the JSON data; implies --json")
	// Presence is decided by whether the flag was given, not by its value, so an empty
	// --jq '' or --fields= is rejected rather than read as absent.
	noteSet(f.Lookup("fields"), &opts.FieldsSet)
	noteSet(f.Lookup("jq"), &opts.JQSet)
	f.BoolVar(&opts.Quiet, "quiet", false, "No progress, hints or summary line")
	f.BoolVar(&opts.NoInput, "no-input", false, "Never prompt")
	f.BoolVar(&opts.NoInput, "non-interactive", false, "Never prompt (same as --no-input)")
	// Text help shows the two spellings together, so root help stays under 40 lines.
	setAnnotation(f.Lookup("non-interactive"), aliasAnnotation, "no-input")
	f.BoolVar(&opts.Yes, "yes", false, "Confirm destructive actions")
	f.BoolVar(&opts.DryRun, "dry-run", false, "Report the plan; change nothing")
	f.BoolVar(&opts.Help, "help", false, "Show help; as JSON with --json")
	f.BoolVar(&opts.Version, "version", false, "Show the version; as JSON with --json")
	// The configuration, time limits and attribution.
	f.StringVar(&opts.Profile, "profile", "", "Use the saved configuration with this `name`")
	f.Var(&secondsValue{d: &opts.Timeout, set: &opts.TimeoutSet}, "timeout", "Limit for one request, in seconds (default 60)")
	f.Var(&secondsValue{d: &opts.MaxWait, set: &opts.MaxWaitSet, zeroOK: true}, "max-wait", "Longest rate-limit wait, in seconds (default 60)")
	f.StringVar(&opts.Referral, "referral", "", "Agent attribution `value`: 'model=..., source=...'; overrides CLD_AGENT_REFERRAL")
	noteSet(f.Lookup("profile"), &opts.ProfileSet)
	// Root help lists the global flags by group, one line per group, so it has room for more
	// commands; `cld --help --all` describes each on a line of its own.
	for group, names := range map[string][]string{
		helpGroupOutput: {"json", "ndjson", "ids", "null", "fields", "jq", "quiet"},
		helpGroupSafety: {"no-input", "non-interactive", "yes", "dry-run"},
		helpGroupRun:    {"profile", "timeout", "max-wait", "referral"},
		helpGroupHelp:   {"help", "version"},
	} {
		for _, name := range names {
			setAnnotation(f.Lookup(name), groupAnnotation, group)
		}
	}
	// --all, with --help, asks for the long form of root help. It is not a global flag: the
	// root's pointer line names it, and JSON help, which lists every global flag, is unchanged.
	root.Flags().Bool(allFlag, false, "With --help, describe each global flag on a line of its own")
	_ = root.Flags().MarkHidden(allFlag)

	errorsCmd := withFields(command(errorscmd.Use, errorscmd.Short, errorscmd.Run), errorscmd.Fields()...)
	errorsCmd.Args = noArgs
	setExamples(errorsCmd, errorscmd.Examples()...)
	// Root help lists the task commands first, then the bulk commands, then `api`, the old
	// grammar's `admin` and `uploader`, `learn`, `init`,
	// `login` and `logout`, `config` and `whoami`, all about
	// credentials, `errors`, and
	// `completion`.
	listed := slices.Concat(taskCommands(), bulkCommands(), []*cobra.Command{apicmd.Stub(apiBinder()),
		newCompat(compat.Admin), newCompat(compat.Uploader), newLearn(), newInit(), newLogin(), newLogout(), newConfig(), newWhoami(), errorsCmd, newCompletion()})
	setOrder(listed...)
	root.AddCommand(listed...)
	// The other old-grammar commands run but are not in root help: root help has no room for a
	// line each (under 40 lines, one line per visible command), so they are hidden until it is
	// decided how root help lists them.
	for _, f := range []compat.Family{compat.Utils, compat.Provisioning, compat.Collections} {
		c := newCompat(f)
		c.Hidden = true
		root.AddCommand(c)
	}
	root.AddCommand(newDebug())
	return root
}

// newWhoami builds `cld whoami` with a fresh set of options for this root.
func newWhoami() *cobra.Command {
	opts := &whoami.Options{}
	cmd := withFields(command(whoami.Use, whoami.Short, opts.Run), whoami.Fields()...)
	cmd.Long = whoami.Long
	cmd.Args = noArgs
	setExamples(cmd, whoami.Examples()...)
	whoami.BindFlags(cmd.Flags(), opts)
	return cmd
}

// newInit builds `cld init` with a fresh set of options for this root. Its default table leaves
// out guidance, the service's long text (initcmd.DefaultFields).
func newInit() *cobra.Command {
	opts := &initcmd.Options{}
	cmd := withDefaultFields(withFields(command(initcmd.Use, initcmd.Short, opts.Run), initcmd.Fields()...), initcmd.DefaultFields()...)
	cmd.Long = initcmd.Long
	cmd.Args = noArgs
	setExamples(cmd, initcmd.Examples()...)
	initcmd.BindFlags(cmd.Flags(), opts)
	return cmd
}

// newLearn builds `cld learn`. The guide is built when it runs, from the command tree it runs
// in (every command under the root, `api` as one entry however much of it was built), the
// error registry and the API table's counts: no network and no credentials.
func newLearn() *cobra.Command {
	cmd := withFields(&cobra.Command{Use: learn.Use, Short: learn.Short, Args: noArgs}, learn.Fields()...)
	setExamples(cmd, learn.Examples()...)
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		guide := func(rc *runctx.Context, args []string) (output.Result, error) {
			return learn.Run(learn.Input{
				Commands:      learn.FromCobra(cmd.Root()),
				Hidden:        learn.HiddenFromCobra(cmd.Root()),
				Errors:        clierr.All(),
				APIGroups:     len(ops.Groups()),
				APIOperations: len(ops.Operations),
			})(rc, args)
		}
		return stateOf(cmd).call(guide, args, declaredFields(cmd), lenientFields(cmd))
	}
	return cmd
}

// setNoter is a flag value that records in *set that the flag was given, then parses the
// value as the wrapped one does. Type and String are the wrapped value's, so help is unchanged.
type setNoter struct {
	pflag.Value
	set *bool
}

// Set records that the flag was given and parses s.
func (v *setNoter) Set(s string) error {
	*v.set = true
	return v.Value.Set(s)
}

// noteSet makes fl record in *set whether it was given.
func noteSet(fl *pflag.Flag, set *bool) {
	fl.Value = &setNoter{Value: fl.Value, set: set}
}

// newDebug builds the hidden `cld debug` group and its `contract` command, with a fresh set of
// scenario options for this root. `cld debug` alone shows the group's help.
func newDebug() *cobra.Command {
	group := &cobra.Command{
		Use:    debugcmd.GroupUse,
		Short:  debugcmd.GroupShort,
		Hidden: true, // not in root help
		Args:   rootArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			stateOf(cmd).helpFor = cmd
			return nil
		},
	}
	opts := &debugcmd.Options{}
	contract := withFields(command(debugcmd.ContractUse, debugcmd.ContractShort, opts.Run), debugcmd.Fields()...)
	contract.Args = noArgs
	setExamples(contract, debugcmd.ContractExamples()...)
	// The records depend on the scenario (--batch returns item outcomes), so --fields is
	// checked against the fields of the scenario chosen.
	contract.RunE = func(cmd *cobra.Command, args []string) error {
		return stateOf(cmd).call(opts.Run, args, opts.ResultFields(), opts.LenientFields())
	}
	debugcmd.BindFlags(contract.Flags(), opts)
	group.AddCommand(contract)
	return group
}

// rootRun runs bare `cld` (help) and `cld --version`. The root's declared fields are those of
// `cld --version`.
func rootRun(cmd *cobra.Command, args []string) error {
	st := stateOf(cmd)
	if st.rc.Options.Version {
		return st.call(version.Run, args, declaredFields(cmd), lenientFields(cmd))
	}
	st.helpFor = cmd
	return nil
}

// rootArgs rejects positional arguments on the root or a command group: they name an unknown
// command.
func rootArgs(cmd *cobra.Command, args []string) error {
	stateOf(cmd).parsed = true
	if len(args) > 0 {
		return unknownCommand(cmd, args[0])
	}
	return nil
}

// noArgs rejects positional arguments on a command that takes none, as a USAGE error with a
// fix naming the command. cobra's own NoArgs error is untyped and would become INTERNAL.
func noArgs(cmd *cobra.Command, args []string) error {
	stateOf(cmd).parsed = true
	if err := strayBoolean(cmd, args); err != nil {
		return err
	}
	if len(args) > 0 {
		e := clierr.New(clierr.Usage, fmt.Sprintf("%q takes no arguments.", cmd.CommandPath()))
		e.Fix = fmt.Sprintf("Run `%s` with no arguments.", cmd.CommandPath())
		return e
	}
	return nil
}

// strayBoolean is the USAGE error for an argument true or false (any case) written right after
// a switch, such as `--named true`: a switch takes no value, so the word became an argument.
// The error names the switch and the word, and the fix how to write it. nil when no argument
// is such a word.
func strayBoolean(cmd *cobra.Command, args []string) error {
	argv := stateOf(cmd).argv
	for _, a := range args {
		if !strings.EqualFold(a, "true") && !strings.EqualFold(a, "false") {
			continue
		}
		for i := 1; i < len(argv); i++ {
			if argv[i] == "--" {
				break
			}
			if argv[i] != a {
				continue
			}
			f := switchFlag(cmd, argv[i-1])
			if f == nil {
				continue
			}
			typed := argv[i-1] // the switch as written: --named, or -q
			e := clierr.New(clierr.Usage, fmt.Sprintf("%s is a switch and takes no value, so %q was read as an argument.", typed, a))
			e.Fix = fmt.Sprintf("Write %s on its own for true, or --%s=false.", typed, f.Name)
			return e
		}
	}
	return nil
}

// switchFlag returns cmd's boolean flag that the word w names (--name or -n, with no =value),
// or nil.
func switchFlag(cmd *cobra.Command, w string) *pflag.Flag {
	if strings.Contains(w, "=") || w == "--" || !strings.HasPrefix(w, "-") {
		return nil
	}
	var f *pflag.Flag
	if strings.HasPrefix(w, "--") {
		f = cmd.Flags().Lookup(strings.TrimPrefix(w, "--"))
	} else if len(w) == 2 {
		f = cmd.Flags().ShorthandLookup(w[1:])
	}
	if f == nil || f.Value.Type() != "bool" {
		return nil
	}
	return f
}

// unknownCommand is the USAGE error for a command name that parent (the root or a group)
// does not have. The fix names parent's closest visible commands, if any are close.
func unknownCommand(parent *cobra.Command, name string) error {
	return unknownCommandWith(parent, name, commandSuggestions(parent, name))
}

// unknownCommandWith is unknownCommand with the suggestions given; nil gives none.
func unknownCommandWith(parent *cobra.Command, name string, near []string) error {
	e := clierr.New(clierr.Usage, fmt.Sprintf("unknown command %q for %q", name, parent.CommandPath()))
	e.Fix = didYouMean(near) + fmt.Sprintf("Run `%s --help` to see the commands.", parent.CommandPath())
	return e
}

// flagError turns a flag parse error on cmd into USAGE, with a fix from flagFix. The original
// error stays in the chain, so cobra still sees pflag's help sentinel (an undefined -h) and
// shows help instead.
func flagError(cmd *cobra.Command, err error) error {
	stateOf(cmd).flagFailed = true
	e := clierr.New(clierr.Usage, err.Error())
	e.Fix = flagFix(cmd, err)
	return errors.Join(e, err)
}
