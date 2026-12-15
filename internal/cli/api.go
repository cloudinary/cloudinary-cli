package cli

import (
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/apicmd"
)

// `cld api` is built lazily: the root registers apicmd.Stub, one command, and a
// run whose first command word is `api` replaces it with the groups and the operations of the
// group asked for (expandAPI), so no other run pays for 180 commands.

// apiBinder connects the commands apicmd builds to this runner.
func apiBinder() apicmd.Binder {
	return apicmd.Binder{
		Run: func(cmd *cobra.Command, fn apicmd.RunFunc) error {
			st := stateOf(cmd)
			st.defaults = defaultFields(cmd)
			return st.call(RunFunc(fn), nil, declaredFields(cmd), lenientFields(cmd))
		},
		Fields: func(cmd *cobra.Command, lenient bool, names ...string) {
			if lenient {
				withLenientFields(cmd, names...)
				return
			}
			withFields(cmd, names...)
		},
		DefaultFields: func(cmd *cobra.Command, names ...string) { withDefaultFields(cmd, names...) },
		Examples:      func(cmd *cobra.Command, lines ...string) { setExamples(cmd, lines...) },
		GroupArgs:     rootArgs,
		NoArgs:        noArgs,
		StrayBoolean:  strayBoolean,
		ShowHelp:      func(cmd *cobra.Command) { stateOf(cmd).helpFor = cmd },
		Unknown:       func(cmd *cobra.Command) []apicmd.Unknown { return stateOf(cmd).pre.unknown },
		GOOS:          func(cmd *cobra.Command) string { return stateOf(cmd).rc.GOOSName() },
	}
}

// expandAPI replaces root's `api` command with one that has every group and the operations
// of group ("" builds none); all is true to build every operation (help walkers and tests).
// The new command keeps the stub's place in root help.
func expandAPI(root *cobra.Command, group string, all bool) {
	order := ""
	for _, c := range root.Commands() {
		if c.Name() == apicmd.Use {
			order = c.Annotations[orderAnnotation]
			root.RemoveCommand(c)
		}
	}
	var api *cobra.Command
	if all {
		api = apicmd.BuildAll(apiBinder())
	} else {
		api = apicmd.Build(apiBinder(), group)
	}
	if order != "" {
		if api.Annotations == nil {
			api.Annotations = make(map[string]string)
		}
		api.Annotations[orderAnnotation] = order
	}
	root.AddCommand(api)
}

// apiHelpRequest is what a help request on cmd asks of an operation's help: --all, and the
// words given with --help. It is zero for any other command.
func apiHelpRequest(cmd *cobra.Command) apicmd.HelpRequest {
	if !apicmd.IsOperation(cmd) {
		return apicmd.HelpRequest{}
	}
	var req apicmd.HelpRequest
	if f := cmd.Flags().Lookup("all"); f != nil && f.Changed {
		req.All = f.Value.String() == "true"
	}
	req.Word = strings.Join(cmd.Flags().Args(), " ")
	return req
}

// apiPrepass is the pre-pass rule for `cld api <group> <operation> ...`: every
// --name or --name=value after the operation whose name, normalised as the operation's flags
// are (apicmd.NormalizeFlag), is neither a flag of the operation nor a global flag is taken
// out of the command line and returned as an unknown parameter. Its value is the = part, else
// the next argument unless there is none or it starts with "-" (a negative number such as -5
// is a value), else "true". Everything from
// "--" on is left as it is. args is returned unchanged when the operation does not exist (the
// command then fails as an unknown command).
func apiPrepass(args []string, opAt int, group, name string, globals map[string]bool) ([]string, []apicmd.Unknown) {
	known, ok := apicmd.OperationFlags(group, name)
	if !ok || opAt >= len(args) {
		return args, nil
	}
	out := append(make([]string, 0, len(args)), args[:opAt+1]...)
	var unknown []apicmd.Unknown
	for i := opAt + 1; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			out = append(out, args[i:]...)
			break
		}
		if !strings.HasPrefix(a, "--") {
			out = append(out, a)
			continue
		}
		raw, val, hasEq := strings.Cut(a[2:], "=")
		norm := apicmd.NormalizeFlag(raw)
		takes, isKnown := known[norm]
		if !isKnown {
			takes, isKnown = globals[norm]
		}
		if isKnown || norm == "" {
			out = append(out, a)
			if takes && !hasEq && i+1 < len(args) {
				out = append(out, args[i+1])
				i++
			}
			continue
		}
		if !hasEq {
			val = "true"
			if i+1 < len(args) && (!strings.HasPrefix(args[i+1], "-") || negativeNumber(args[i+1])) {
				val = args[i+1]
				i++
			}
		}
		unknown = append(unknown, apicmd.Unknown{Name: raw, Value: val})
	}
	return out, unknown
}

// rootFlagKinds returns the long names of root's global flags, each with whether it takes a
// value as the next argument.
func rootFlagKinds(root *cobra.Command) map[string]bool {
	out := map[string]bool{}
	root.PersistentFlags().VisitAll(func(f *pflag.Flag) { out[f.Name] = f.NoOptDefVal == "" })
	return out
}

// commandWords returns up to max command words of args, and where each is: the arguments
// that are neither flags nor the values of root's value flags, up to "--".
func commandWords(args []string, valueFlags map[string]bool, max int) (words []string, at []int) {
	for i := 0; i < len(args) && len(words) < max; i++ {
		a := args[i]
		switch {
		case a == "--":
			return words, at
		case strings.HasPrefix(a, "-") && a != "-":
			if valueFlags[a] {
				i++
			}
		default:
			words, at = append(words, a), append(at, i)
		}
	}
	return words, at
}

// negativeNumber reports whether s starts with "-" and a digit (-5, -1.5): a value, not a flag.
func negativeNumber(s string) bool {
	return len(s) > 1 && s[0] == '-' && s[1] >= '0' && s[1] <= '9'
}
