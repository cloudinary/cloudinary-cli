package cli

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/download"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/get"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/ls"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/mv"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/notifications"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/rm"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/search"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/tag"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/upload"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/urlcmd"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// The task commands: each is built here from its
// package's Use, Short, Long, Examples, Fields, BindFlags and argument bounds, with a fresh set
// of options for this root.

// noMax is the maximum of a command that takes any number of positional arguments.
const noMax = -1

// taskSpec is what a task command package provides.
type taskSpec struct {
	use, short, long string
	examples, fields []string
	minArgs, maxArgs int
	run              RunFunc
	bind             func(*pflag.FlagSet)
}

// newTask builds one task command from spec.
func newTask(s taskSpec) *cobra.Command {
	cmd := withFields(command(s.use, s.short, s.run), s.fields...)
	cmd.Long = s.long
	cmd.Args = argsBetween(s.minArgs, s.maxArgs)
	setExamples(cmd, s.examples...)
	s.bind(cmd.Flags())
	return cmd
}

// taskCommands builds the nine task commands, in the order root help lists them, then the
// hidden `notifications` group (newNotifications).
func taskCommands() []*cobra.Command {
	up, list, show, link := &upload.Options{}, &ls.Options{}, &get.Options{}, &urlcmd.Options{}
	find, tags, move, remove, save := &search.Options{}, &tag.Options{}, &mv.Options{}, &rm.Options{}, &download.Options{}
	cmds := []*cobra.Command{
		withDefaultFields(newTask(taskSpec{upload.Use, upload.Short, upload.Long, upload.Examples(), upload.Fields(), upload.MinArgs, noMax,
			up.Run, func(fs *pflag.FlagSet) { upload.BindFlags(fs, up) }}), upload.DefaultFields()...),
		// --fields takes tags too, but help's field list is the records' fields, which
		// --fields all shows; ls's help says tags must be named.
		withRecordFields(withDefaultFields(newTask(taskSpec{ls.Use, ls.Short, ls.Long, ls.Examples(), ls.SelectableFields(), ls.MinArgs, ls.MaxArgs,
			list.Run, func(fs *pflag.FlagSet) { ls.BindFlags(fs, list) }}), ls.DefaultFields()...), ls.Fields()),
		withResultDefaults(newTask(taskSpec{get.Use, get.Short, "", get.Examples(), get.Fields(), get.MinArgs, get.MaxArgs,
			show.Run, func(fs *pflag.FlagSet) { get.BindFlags(fs, show) }}), show.Run, func(res output.Result) []string {
			if res.Kind != output.KindObject {
				return nil
			}
			return get.DefaultFields(res.Object)
		}),
		withIDDefault(newTask(taskSpec{urlcmd.Use, urlcmd.Short, urlcmd.Long, urlcmd.Examples(), urlcmd.Fields(),
			urlcmd.MinArgs, urlcmd.MaxArgs, link.Run, func(fs *pflag.FlagSet) { urlcmd.BindFlags(fs, link) }})),
		withSearchFields(withDefaultFields(newTask(taskSpec{search.Use, search.Short, search.Long, search.Examples(), search.Fields(), search.MinArgs, noMax,
			find.Run, func(fs *pflag.FlagSet) { search.BindFlags(fs, find) }}), search.DefaultFields()...),
			find, find.Run, search.Fields),
		newTask(taskSpec{tag.Use, tag.Short, tag.Long, tag.Examples(), tag.Fields(), tag.MinArgs, noMax,
			tags.Run, func(fs *pflag.FlagSet) { tag.BindFlags(fs, tags) }}),
		newTask(taskSpec{mv.Use, mv.Short, mv.Long, mv.Examples(), mv.Fields(), mv.MinArgs, noMax,
			move.Run, func(fs *pflag.FlagSet) { mv.BindFlags(fs, move) }}),
		newTask(taskSpec{rm.Use, rm.Short, rm.Long, rm.Examples(), rm.Fields(), rm.MinArgs, noMax,
			remove.Run, func(fs *pflag.FlagSet) { rm.BindFlags(fs, remove) }}),
		newTask(taskSpec{download.Use, download.Short, "", download.Examples(), download.Fields(),
			download.MinArgs, download.MaxArgs, save.Run, func(fs *pflag.FlagSet) { download.BindFlags(fs, save) }}),
	}
	// mv takes exactly two IDs to rename, or one or more with --folder.
	for _, c := range cmds {
		if c.Name() == "mv" {
			c.Args = mvArgs(move)
		}
	}
	return append(cmds, newNotifications())
}

// newNotifications builds the `cld notifications` group with `receive` and `ack`, with a fresh set
// of options for this root. `cld notifications` alone shows the group's help.
//
// The group is hidden from root help: root help is at its limit of under 40 lines
// (TestRootHelp) and has no room for one more line until it is decided how it is condensed,
// as for `utils`, `provisioning` and `collections`. Its help, `cld notifications --help`, and
// the fixes that name it (the resume command after a --wait that timed out) are how it is
// found.
func newNotifications() *cobra.Command {
	group := &cobra.Command{
		Use:    notifications.GroupUse,
		Short:  notifications.GroupShort,
		Long:   notifications.GroupLong,
		Hidden: true,
		Args:   rootArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			stateOf(cmd).helpFor = cmd
			return nil
		},
	}
	setExamples(group, notifications.GroupExamples()...)

	ro := &notifications.ReceiveOptions{}
	receive := withDefaultFields(withFields(&cobra.Command{Use: notifications.ReceiveUse, Short: notifications.ReceiveShort},
		notifications.ReceiveFields()...), notifications.ReceiveDefaultFields()...)
	receive.Long = notifications.ReceiveLong
	receive.Args = noArgs
	setExamples(receive, notifications.ReceiveExamples()...)
	notifications.BindReceiveFlags(receive.Flags(), ro)
	receive.RunE = func(cmd *cobra.Command, args []string) error {
		st := stateOf(cmd)
		st.defaults = defaultFields(cmd)
		run := func(rc *runctx.Context, args []string) (output.Result, error) {
			// --follow prints one JSON object per line as each message arrives, whatever the
			// output mode: the runner then writes each
			// read as it comes, as it does for --ndjson.
			if ro.Follow {
				st.mode = modeNDJSON
			}
			return ro.Run(rc, args)
		}
		return st.call(run, args, declaredFields(cmd), false)
	}
	ao := &notifications.AckOptions{}
	ack := withFields(command(notifications.AckUse, notifications.AckShort, ao.Run), notifications.AckFields()...)
	ack.Long = notifications.AckLong
	ackArgs := argsBetween(notifications.AckMinArgs, noMax)
	ack.Args = func(cmd *cobra.Command, args []string) error {
		// The old CLI read a channel named ack with `cld notifications ack`: name that route.
		err := ackArgs(cmd, args)
		var e *clierr.Error
		if len(args) == 0 && errors.As(err, &e) {
			e.Fix += " " + notifications.OldChannelRoute(runtime.GOOS, "ack") // a word that reads the same everywhere
		}
		return err
	}
	setExamples(ack, notifications.AckExamples()...)
	group.AddCommand(receive, ack)
	return group
}

// withResultDefaults makes cmd's default table show the columns defaultsFor returns for the
// run's result, chosen once the command has run: for a record whose fields worth a line depend
// on what the service sent (cld get shows tags, context and metadata only when the asset has
// them). The columns depend on the data only, never on who runs the command. It returns cmd.
func withResultDefaults(cmd *cobra.Command, run RunFunc, defaultsFor func(output.Result) []string) *cobra.Command {
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		st := stateOf(cmd)
		st.idDefault = idDefault(cmd)
		st.defaults = defaultFields(cmd)
		err := st.call(run, args, declaredFields(cmd), lenientFields(cmd))
		st.defaults = defaultsFor(st.result)
		return err
	}
	return cmd
}

// withSearchFields makes a search command (search, search_folders) check --fields against its
// records' fields plus the fields its -f and --filter_fields asked the service for, and show
// each -f field in its default table: a field the search asked for reaches
// the output. fieldsFor gives the records' fields once the flags are parsed. It returns cmd.
func withSearchFields(cmd *cobra.Command, o *search.Options, run RunFunc, fieldsFor func() []string) *cobra.Command {
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		st := stateOf(cmd)
		st.idDefault = idDefault(cmd)
		base := fieldsFor()
		// --fields tags (or another attribute the service returns only when asked) asks for it,
		// as -f tags would, instead of refusing a field the search could have returned.
		if st.rc.Options.FieldsSet {
			o.RequestSelected(st.rc.Options.Fields, base)
		}
		st.defaults = o.RunDefaults(defaultFields(cmd))
		return st.call(run, args, o.RunFields(base), false)
	}
	if cmd.Annotations[recordFieldsAnnotation] == "" {
		cmd.Annotations[recordFieldsAnnotation] = strings.Join(fieldsFor(), ",")
	}
	return cmd
}

// withRecordFields records the fields cmd's records have when --fields takes more names than
// that (fields asked for only when named): help lists these. It returns cmd.
func withRecordFields(cmd *cobra.Command, fields []string) *cobra.Command {
	cmd.Annotations[recordFieldsAnnotation] = strings.Join(fields, ",")
	return cmd
}

// mvArgs is mv's argument check: exactly two positional arguments (the public ID and the new
// one) without --folder, one or more with it.
func mvArgs(o *mv.Options) cobra.PositionalArgs {
	withFolder := argsBetween(1, noMax)
	return func(cmd *cobra.Command, args []string) error {
		if o.FolderSet || o.Folder != "" {
			return withFolder(cmd, args)
		}
		stateOf(cmd).parsed = true
		if len(args) == 2 {
			return nil
		}
		e := clierr.New(clierr.Usage, fmt.Sprintf("cld mv takes the public ID and the new public ID, or IDs with --folder; got %s.",
			argCount(len(args))))
		e.Fix = "Pass two public IDs, for example: cld mv old/banner new/banner; or move assets with: cld mv <public_id>... --folder <folder>"
		return e
	}
}

// argsBetween is the argument check of a command that takes from min to max positional
// arguments (noMax for no limit). Too few is USAGE naming what is missing, from the command's
// usage line; too many is USAGE saying how many it takes. Each fix shows the usage line.
func argsBetween(min, max int) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		stateOf(cmd).parsed = true
		usage := "Usage: " + cmd.UseLine() + ". Run `" + cmd.CommandPath() + " --help` for examples."
		switch {
		case len(args) < min:
			missing := argPlaceholders(cmd.Use)
			if len(missing) > min {
				missing = missing[:min]
			}
			if len(args) < len(missing) {
				missing = missing[len(args):]
			}
			for i, m := range missing {
				missing[i] = strings.TrimSuffix(m, "...")
			}
			e := clierr.New(clierr.Usage, fmt.Sprintf("%s is missing %s.", cmd.CommandPath(), strings.Join(missing, " ")))
			e.Fix = usage
			return e
		case max != noMax && len(args) > max:
			e := clierr.New(clierr.Usage, fmt.Sprintf("%s takes at most %s; got %d.", cmd.CommandPath(), argCount(max), len(args)))
			e.Fix = usage
			return e
		}
		return nil
	}
}

// argPlaceholders returns the argument words of a usage line, after the command name and up to
// the first alternative ("|") or optional one ("["): "tag add|rm <tag> <public_id>... | -" gives
// add|rm, <tag> and <public_id>....
func argPlaceholders(use string) []string {
	words := strings.Fields(use)
	var out []string
	for _, w := range words[1:] {
		if w == "|" || strings.HasPrefix(w, "[") || strings.HasPrefix(w, "-") {
			break
		}
		out = append(out, w)
	}
	return out
}

// argCount is "no arguments", "1 argument" or "<n> arguments".
func argCount(n int) string {
	switch n {
	case 0:
		return "no arguments"
	case 1:
		return "1 argument"
	}
	return strconv.Itoa(n) + " arguments"
}

// idDefaultAnnotation marks a command whose default output, with no machine flag and no
// --fields, is its records' IDs, one per line, exactly as -q prints them.
const idDefaultAnnotation = "cld:id-default"

// withIDDefault makes cmd print its IDs by default, as -q does, and returns cmd. It is for a
// command whose old version printed only one value, such as `cld url`, which old scripts read
// with URL=$(cld url <id>). The default is fixed per command: it never depends on who runs it.
func withIDDefault(cmd *cobra.Command) *cobra.Command {
	if cmd.Annotations == nil {
		cmd.Annotations = make(map[string]string)
	}
	cmd.Annotations[idDefaultAnnotation] = "true"
	return cmd
}

// idDefault reports whether cmd was declared with withIDDefault.
func idDefault(cmd *cobra.Command) bool {
	return cmd.Annotations[idDefaultAnnotation] == "true"
}

// orderAnnotation holds a root command's place in root help; commands without one follow, by
// name.
const orderAnnotation = "cld:order"

// setOrder numbers cmds in the order given, for root help.
func setOrder(cmds ...*cobra.Command) {
	for i, c := range cmds {
		if c.Annotations == nil {
			c.Annotations = make(map[string]string)
		}
		c.Annotations[orderAnnotation] = strconv.Itoa(i)
	}
}

// sortByOrder sorts cmds by their order annotation, those without one last, by name (cobra's
// order), keeping the order of equals.
func sortByOrder(cmds []*cobra.Command) {
	rank := func(c *cobra.Command) int {
		if n, err := strconv.Atoi(c.Annotations[orderAnnotation]); err == nil {
			return n
		}
		return math.MaxInt
	}
	slices.SortStableFunc(cmds, func(a, b *cobra.Command) int { return cmp.Compare(rank(a), rank(b)) })
}

// commandValueFlags returns the spellings (--name and -x) of the own flags of root's command
// name that take their value as the next token, for the pre-pass; nil when root has no such
// command. Like rootValueFlags, a flag with a value when given bare (a bool) is left out.
func commandValueFlags(root *cobra.Command, name string) map[string]bool {
	for _, c := range root.Commands() {
		if c.Name() != name {
			continue
		}
		out := map[string]bool{}
		c.LocalNonPersistentFlags().VisitAll(func(f *pflag.Flag) {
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
	return nil
}
