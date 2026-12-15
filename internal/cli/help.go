package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/apicmd"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/errorscmd"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	buildinfo "github.com/cloudinary/cloudinary-cli/v2/internal/version"
)

// Help is built from the command tree, never from cobra's templates, so it has no boilerplate
// and its text is the same whatever the terminal or environment: no width detection. On a
// terminal that takes colour, text help is
// styled (styleHelp), which only adds escape sequences; JSON help never is. Text help and JSON
// help describe the same commands, flags and examples.

// helpIndent indents every entry under a section heading.
const helpIndent = "  "

// help returns the stdout bytes of a help request for cmd: text, or with --json (or --jq,
// which implies it) one JSON document per contracts/help.schema.json. --jq is applied to that
// document like to any other JSON data. An empty --jq or --fields is USAGE here too.
func (st *runState) help(ctx context.Context, cmd *cobra.Command, args []string) ([]byte, error) {
	if st.parsed {
		if err := checkEmpty(st.rc.Options, declaredFields(cmd)); err != nil {
			return nil, err
		}
	}
	req := apiHelpRequest(cmd)
	if !st.jsonOn(args) {
		text, ok := apicmd.HelpText(cmd, req)
		if !ok {
			text = helpText(cmd)
		}
		return []byte(styleHelp(text, stdoutStyle(st.rc))), nil
	}
	data, err := helpJSONFor(cmd, req)
	if err != nil {
		return nil, err
	}
	if st.parsed && st.rc.Options.JQSet {
		q, err := output.CompileJQ(st.rc.Options.JQ)
		if err != nil {
			return nil, err
		}
		return q.Run(ctx, data)
	}
	return data, nil
}

// setExamples stores example command lines on cmd, one per line in cobra's Example field. Each
// is a complete command line with no shell quoting.
func setExamples(cmd *cobra.Command, lines ...string) *cobra.Command {
	cmd.Example = strings.Join(lines, "\n")
	return cmd
}

// examplesOf returns cmd's example command lines, or nil.
func examplesOf(cmd *cobra.Command) []string {
	if cmd.Example == "" {
		return nil
	}
	return strings.Split(cmd.Example, "\n")
}

// helpUsage is cmd's usage line: `cld <command> [flags]` for a command with visible commands,
// else cobra's use line (`cld errors [flags]`).
func helpUsage(cmd *cobra.Command) string {
	if cmd.HasAvailableSubCommands() {
		return cmd.CommandPath() + " <command> [flags]"
	}
	return cmd.UseLine()
}

// visibleCommands returns cmd's visible child commands: those given a place with setOrder
// first, in that order, then the others in cobra's (name) order. Hidden ones, such as `debug`
// and the `no-help` stand-in, are left out.
func visibleCommands(cmd *cobra.Command) []*cobra.Command {
	var out []*cobra.Command
	for _, c := range cmd.Commands() {
		if c.IsAvailableCommand() {
			out = append(out, c)
		}
	}
	sortByOrder(out)
	return out
}

// helpFlag describes one flag, for text and JSON help alike. The fields are in the order of
// contracts/help.schema.json.
type helpFlag struct {
	Name        string `json:"name"`
	Short       string `json:"short,omitempty"`
	Type        string `json:"type"`
	Default     string `json:"default,omitempty"`
	Description string `json:"description"`
	placeholder string // the value's name in text help, "" for a bool
	aliasOf     string // the flag this one is another spelling of, shown on its line in text help
	group       string // the global flag's group in root help (groupAnnotation), "" for none
}

// aliasAnnotation, on a flag, names (without --) the flag it is another spelling of: text help
// shows both on that flag's line ("--no-input, --non-interactive") and no line of its own. JSON
// help lists both flags as usual.
const aliasAnnotation = "cld:alias-of"

// groupAnnotation, on a global flag, names its group: root help lists the global flags one
// line per group, in helpGroupOrder, and a flag with no group on an "Other" line. JSON help
// lists every flag on its own, as usual.
const groupAnnotation = "cld:help-group"

// The groups of the global flags, in the order root help lists them.
const (
	helpGroupOutput = "Output"
	helpGroupSafety = "Safety"
	helpGroupRun    = "Run"
	helpGroupHelp   = "Help"
	helpGroupOther  = "Other"
)

var helpGroupOrder = []string{helpGroupOutput, helpGroupSafety, helpGroupRun, helpGroupHelp, helpGroupOther}

// allFlag is the root's hidden --all: with --help, root help describes each global flag on a
// line of its own instead of by group.
const allFlag = "all"

// setAnnotation sets f's annotation key to the single value v, keeping its other annotations.
func setAnnotation(f *pflag.Flag, key, v string) {
	if f.Annotations == nil {
		f.Annotations = map[string][]string{}
	}
	f.Annotations[key] = []string{v}
}

// describeFlag describes f. A back-quoted word in the usage names the value (`CODE`);
// otherwise the type does. Default is set only for a meaningful non-zero default.
func describeFlag(f *pflag.Flag) helpFlag {
	placeholder, usage := pflag.UnquoteUsage(f)
	h := helpFlag{Name: "--" + f.Name, Type: flagType(f.Value.Type()), Description: usage}
	if f.Shorthand != "" {
		h.Short = "-" + f.Shorthand
	}
	if a := f.Annotations[aliasAnnotation]; len(a) == 1 {
		h.aliasOf = "--" + a[0]
	}
	if g := f.Annotations[groupAnnotation]; len(g) == 1 {
		h.group = g[0]
	}
	if h.Type != "bool" {
		h.placeholder = placeholder
	}
	switch f.DefValue {
	case "", "false", "0", "[]":
	default:
		h.Default = f.DefValue
	}
	return h
}

// flagType maps a pflag value type to the schema's flag types: bool, int, list or string.
func flagType(t string) string {
	switch {
	case t == "bool":
		return "bool"
	case t == "count" || strings.HasPrefix(t, "int") || strings.HasPrefix(t, "uint"):
		if strings.HasSuffix(t, "Slice") {
			return "list"
		}
		return "int"
	case strings.HasSuffix(t, "Slice") || strings.HasSuffix(t, "Array"):
		return "list"
	default:
		return "string"
	}
}

// describeFlags describes the visible flags of fs, in fs's order.
func describeFlags(fs *pflag.FlagSet) []helpFlag {
	var out []helpFlag
	fs.VisitAll(func(f *pflag.Flag) {
		if !f.Hidden {
			out = append(out, describeFlag(f))
		}
	})
	return out
}

// localFlags describes cmd's own flags (not the global ones), sorted by name.
func localFlags(cmd *cobra.Command) []helpFlag {
	return describeFlags(cmd.LocalNonPersistentFlags())
}

// globalFlags describes the global flags, in the order they are declared on the root.
func globalFlags(cmd *cobra.Command) []helpFlag {
	return describeFlags(cmd.Root().PersistentFlags())
}

// helpText is the text help for cmd. The root lists its commands and the global flags, by
// group on one line each, then points to per-command help, `cld errors`, `cld --version` and
// `cld --help --all`: to stay under 40 lines with every command it leaves out
// its summary, its examples and what each global flag does, which JSON help still has. With
// --all (`cld --help --all`), it describes each global flag on a line of its own instead. A
// command shows its usage, summary, its long text (cobra's Long, as written) when it has one,
// its own commands and flags and its examples, and points to the root help for the global flags.
// JSON help has no place for the long text (contracts/help.schema.json), so it is text help only.
func helpText(cmd *cobra.Command) string {
	var b strings.Builder
	isRoot := !cmd.HasParent()
	b.WriteString("Usage:\n" + helpIndent + helpUsage(cmd) + "\n")
	if cmd.Short != "" && !isRoot {
		b.WriteString("\n" + cmd.Short + "\n")
	}
	if long := strings.TrimSpace(cmd.Long); long != "" {
		b.WriteString("\n" + long + "\n")
	}
	if cols := columnsHelp(cmd); cols != "" {
		b.WriteString("\n" + cols)
	}
	cmds := visibleCommands(cmd)
	if len(cmds) > 0 {
		width := 0
		for _, c := range cmds {
			width = max(width, len(c.Name()))
		}
		b.WriteString("\nCommands:\n")
		for _, c := range cmds {
			fmt.Fprintf(&b, "%s%-*s  %s\n", helpIndent, width, c.Name(), c.Short)
		}
	}
	if flags := localFlags(cmd); len(flags) > 0 {
		b.WriteString("\nFlags:\n" + flagLines(flags))
	}
	allFlags := isRoot && rootAll(cmd)
	switch {
	case allFlags:
		b.WriteString("\nGlobal flags:\n" + flagLines(globalFlags(cmd)))
	case isRoot:
		b.WriteString("\nGlobal flags:\n" + flagGroups(globalFlags(cmd)))
	}
	if ex := examplesOf(cmd); len(ex) > 0 && !isRoot {
		b.WriteString("\nExamples:\n")
		for _, e := range ex {
			b.WriteString(helpIndent + e + "\n")
		}
	}
	b.WriteString("\n")
	rootPath := cmd.Root().CommandPath()
	switch {
	case isRoot && len(cmds) > 0:
		fmt.Fprintf(&b, "Run `%s <command> --help` for details, `%s %s` for error codes and fixes, `%s --version` for the version.\n",
			rootPath, rootPath, errorscmd.Use, rootPath)
		if !allFlags {
			fmt.Fprintf(&b, "Run `%s --help --%s` to see what each global flag does.\n", rootPath, allFlag)
		}
	case isRoot:
		fmt.Fprintf(&b, "Run `%s %s` for error codes and fixes, `%s --version` for the version.\n", rootPath, errorscmd.Use, rootPath)
	case len(cmds) > 0:
		fmt.Fprintf(&b, "Run `%s <command> --help` for details.\n", cmd.CommandPath())
	}
	if !isRoot {
		fmt.Fprintf(&b, "Run `%s --help` to see the global flags.\n", rootPath)
	}
	return b.String()
}

// helpProseWidth is the widest line of help prose that columnsHelp writes, the width the
// commands' own descriptions are wrapped at.
const helpProseWidth = 95

// columnsHelp is the help paragraph of a command with default columns (withDefaultFields):
// the columns its table shows, then the other fields of its records and --fields all. It is ""
// for any other command. Each line is wrapped at helpProseWidth.
func columnsHelp(cmd *cobra.Command) string {
	defaults := defaultFields(cmd)
	if len(defaults) == 0 {
		return ""
	}
	var more []string
	for _, f := range recordFields(cmd) {
		if !slices.Contains(defaults, f) {
			more = append(more, f)
		}
	}
	text := wrapWords(strings.Fields("Columns: "+strings.Join(defaults, ", ")), helpProseWidth)
	if len(more) > 0 {
		words := append(strings.Fields("More with --fields: "+strings.Join(more, ", ")), "(or --fields all)")
		text += wrapWords(words, helpProseWidth)
	}
	return text
}

// wrapWords joins words with spaces into lines of at most width bytes (a longer word gets a
// line of its own), each ending in a newline. A word may hold spaces; it is never broken.
func wrapWords(words []string, width int) string {
	var b strings.Builder
	line := ""
	for _, w := range words {
		if line != "" && len(line)+1+len(w) > width {
			b.WriteString(line + "\n")
			line = ""
		}
		if line != "" {
			line += " "
		}
		line += w
	}
	if line != "" {
		b.WriteString(line + "\n")
	}
	return b.String()
}

// rootAll reports whether root's hidden --all was given.
func rootAll(root *cobra.Command) bool {
	f := root.Flags().Lookup(allFlag)
	return f != nil && f.Changed && f.Value.String() == "true"
}

// flagGroups formats flags by group (helpFlag.group), one line per group in helpGroupOrder:
// the group's name, then each flag's spellings (-q/--ids) and value name (--jq <expression>),
// with another spelling (aliasOf) in brackets after the flag it stands for. A flag with no
// group, or a group not in helpGroupOrder, is on the "Other" line. Groups with no flag have no
// line.
func flagGroups(flags []helpFlag) string {
	byGroup := map[string][]string{}
	for _, f := range flags {
		if f.aliasOf != "" {
			continue
		}
		s := f.Name
		if f.Short != "" {
			s = f.Short + "/" + f.Name
		}
		if f.placeholder != "" {
			s += " <" + f.placeholder + ">"
		}
		for _, alias := range flags {
			if alias.aliasOf == f.Name {
				s += " (" + alias.Name + ")"
			}
		}
		g := f.group
		if !slices.Contains(helpGroupOrder, g) {
			g = helpGroupOther // no group, or one root help does not list: never drop a flag
		}
		byGroup[g] = append(byGroup[g], s)
	}
	width := 0
	for _, g := range helpGroupOrder {
		if len(byGroup[g]) > 0 {
			width = max(width, len(g)+1)
		}
	}
	var b strings.Builder
	for _, g := range helpGroupOrder {
		if items := byGroup[g]; len(items) > 0 {
			fmt.Fprintf(&b, "%s%-*s  %s\n", helpIndent, width, g+":", strings.Join(items, "  "))
		}
	}
	return b.String()
}

// flagLines formats flags one per line: the short form if any, the long name, the value's
// name, then the description, aligned in two columns. The alignment depends only on the flags.
// A flag that is another spelling of one listed (aliasOf) is shown on that flag's line, after
// its name; that longer line does not widen the column.
func flagLines(flags []helpFlag) string {
	left := make([]string, len(flags))
	merged := make([]bool, len(flags))
	for i, f := range flags {
		s := "    " + f.Name
		if f.Short != "" {
			s = f.Short + ", " + f.Name
		}
		if f.placeholder != "" {
			s += " " + f.placeholder
		}
		left[i] = s
	}
	skip := make([]bool, len(flags))
	for i, f := range flags {
		for j, target := range flags {
			if f.aliasOf != "" && target.Name == f.aliasOf && target.placeholder == "" {
				left[j] += ", " + f.Name
				merged[j], skip[i] = true, true
			}
		}
	}
	width := 0
	for i := range flags {
		if !merged[i] && !skip[i] {
			width = max(width, len(left[i]))
		}
	}
	var b strings.Builder
	for i, f := range flags {
		if skip[i] {
			continue
		}
		desc := f.Description
		if f.Default != "" {
			def := f.Default
			if strings.ContainsFunc(def, unicode.IsControl) {
				def = strconv.Quote(def) // a newline default (migrate -d) stays on its line
			}
			desc += " (default " + def + ")"
		}
		fmt.Fprintf(&b, "%s%-*s  %s\n", helpIndent, width, left[i], desc)
	}
	return b.String()
}

// helpDoc is help as JSON (contracts/help.schema.json), with the fields in the schema's order.
// version and global_flags are set at the root only; commands lists the visible child commands
// by full path and summary, without expanding them.
type helpDoc struct {
	Name        string        `json:"name"`
	Summary     string        `json:"summary"`
	Usage       string        `json:"usage"`
	Version     string        `json:"version,omitempty"`
	Flags       []helpFlag    `json:"flags,omitempty"`
	GlobalFlags []helpFlag    `json:"global_flags,omitempty"`
	Examples    []string      `json:"examples,omitempty"`
	Commands    []helpCommand `json:"commands,omitempty"`
}

// helpCommand is a child command in helpDoc: its full path (`cld errors`) and summary.
type helpCommand struct {
	Name    string `json:"name"`
	Summary string `json:"summary"`
}

// describe builds the JSON help document for cmd.
func describe(cmd *cobra.Command) helpDoc {
	doc := helpDoc{
		Name:     cmd.CommandPath(),
		Summary:  cmd.Short,
		Usage:    helpUsage(cmd),
		Flags:    localFlags(cmd),
		Examples: examplesOf(cmd),
	}
	if !cmd.HasParent() {
		doc.Version = buildinfo.Version
		doc.GlobalFlags = globalFlags(cmd)
	}
	for _, c := range visibleCommands(cmd) {
		doc.Commands = append(doc.Commands, helpCommand{Name: c.CommandPath(), Summary: c.Short})
	}
	return doc
}

// helpJSONFor is the JSON help for cmd: one compact document, not HTML-escaped, with one
// trailing newline. An API operation's flags are limited as its text help limits them for req,
// and each parameter has its whole description (apicmd.HelpFlags).
func helpJSONFor(cmd *cobra.Command, req apicmd.HelpRequest) ([]byte, error) {
	doc := describe(cmd)
	if summary, ok := apicmd.JSONSummary(cmd); ok {
		doc.Summary = summary
	}
	if keep, describe, ok := apicmd.HelpFlags(cmd, req); ok {
		var flags []helpFlag
		for _, f := range doc.Flags {
			if keep(f.Name) {
				if d, ok := describe(f.Name); ok {
					f.Description = d
				}
				flags = append(flags, f)
			}
		}
		doc.Flags = flags
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
