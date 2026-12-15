package apicmd

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/spf13/cobra"

	"github.com/cloudinary/cloudinary-cli/v2/internal/api/ops"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications/wait"
)

// Layered help: `cld api` lists the groups, one line each;
// `cld api <group>` lists its operations, one line each; an operation's help shows its required
// parameters, then up to shownParams more in table order and a count of the rest, which
// --help --all shows and --help <word> searches.

// shownParams is how many parameters besides the required ones an operation's help shows.
const shownParams = 12

// Budgets, in lines, that the help tests hold the text to.
const (
	// APIHelpBudget is the most lines `cld api --help` may have.
	APIHelpBudget = 45
	// GroupHelpExtra is how many lines `cld api <group> --help` may have besides one per
	// operation.
	GroupHelpExtra = 8
)

// HelpRequest is what a help request for an operation asks for: --all, and a search word
// given as an argument (`--help <word>`).
type HelpRequest struct {
	All  bool
	Word string
}

const helpIndent = "  "

// operationOf returns the operation of a command built by newOperation.
func operationOf(cmd *cobra.Command) (*ops.Operation, bool) {
	if cmd.Annotations[annoKind] != kindOp {
		return nil, false
	}
	group, name, _ := strings.Cut(cmd.Annotations[annoOp], "/")
	return ops.Find(group, name)
}

// IsOperation reports whether cmd is an operation's command.
func IsOperation(cmd *cobra.Command) bool {
	_, ok := operationOf(cmd)
	return ok
}

// HelpText returns the text help of `cld api`, a group or an operation, and false for any
// other command.
func HelpText(cmd *cobra.Command, req HelpRequest) (string, bool) {
	switch cmd.Annotations[annoKind] {
	case kindRoot:
		return apiHelp(cmd), true
	case kindGroup:
		return groupHelp(cmd), true
	case kindOp:
		if op, ok := operationOf(cmd); ok {
			return opHelp(cmd, op, req), true
		}
	}
	return "", false
}

// HelpFlags returns, for an operation's command, which of its flags help shows for req, and
// the description JSON help gives each parameter flag: the whole description with every
// allowed value, as --help --all shows it ("" false for a flag that is not a parameter). ok is
// false for any other command. JSON help lists the same flags as text help.
func HelpFlags(cmd *cobra.Command, req HelpRequest) (keep func(flagName string) bool, describe func(flagName string) (string, bool), ok bool) {
	op, ok := operationOf(cmd)
	if !ok {
		return nil, nil, false
	}
	shown, _ := selectParams(op, req)
	names := map[string]bool{}
	for _, p := range shown {
		names[p.flag] = true
	}
	for _, n := range localFlags(op) {
		names[n] = true
	}
	full := map[string]string{}
	for _, p := range paramFlags(op) {
		full[p.flag] = flagUsage(p.Param, true)
	}
	keep = func(name string) bool { return names[strings.TrimPrefix(name, "--")] }
	describe = func(name string) (string, bool) {
		d, ok := full[strings.TrimPrefix(name, "--")]
		return d, ok
	}
	return keep, describe, true
}

// JSONSummary is the summary JSON help gives an operation's command: its summary, then its note
// (the help schema has no field of its own for one), and false for any other command.
func JSONSummary(cmd *cobra.Command) (string, bool) {
	op, ok := operationOf(cmd)
	if !ok {
		return "", false
	}
	summary := cmd.Short
	if op.Note != "" {
		summary = strings.TrimSuffix(summary, ".") + ". " + op.Note
	}
	if w, ok := wait.Supported(op.ID); ok {
		// What finishes --wait (contract, --wait on cld api): the schema has no field for it.
		summary = clierr.Sentence(strings.TrimSuffix(summary, ".")) + " " + w.Help
	}
	return summary, true
}

// RawRule says what `cld api` asks before: it is raw, so a parameter that replaces data
// (overwrite, a public ID that exists) is sent as given without a question. The one exception
// to "what it is given" is an update that replaces its whole object (ops.Operation.Replaces,
// merge.go), which it names. A read sends nothing under --dry-run, so the rule says so.
// One line: the help is held to APIHelpBudget lines.
const RawRule = "Sends what it is given (but update-upload-preset merges into the current preset); asks only before [destructive] operations, " +
	"never for --overwrite or --public-id; on a write, --dry-run shows the request; a read sends nothing."

// apiHelp is `cld api --help`: one line per group with its operation count and summary.
func apiHelp(cmd *cobra.Command) string {
	var b strings.Builder
	b.WriteString("Usage:\n" + helpIndent + "cld api <command> [flags]\n")
	b.WriteString(Short() + "\n" + RawRule + "\n\nCommands:\n")
	groups := ops.Groups()
	width := 0
	for _, g := range groups {
		width = max(width, len(g.Name))
	}
	for _, g := range groups {
		fmt.Fprintf(&b, "%s%-*s %3d  %s\n", helpIndent, width, g.Name, g.Count, g.Summary)
	}
	writeExamples(&b, cmd)
	b.WriteString("Run `cld api <command> --help` for details; `cld --help` for the global flags.\n")
	return b.String()
}

// groupHelp is `cld api <group> --help`: one line per operation, writes marked.
func groupHelp(cmd *cobra.Command) string {
	group := cmd.Name()
	var b strings.Builder
	b.WriteString("Usage:\n" + helpIndent + "cld api " + group + " <command> [flags]\n")
	b.WriteString(cmd.Short + "\n\nCommands:\n")
	list := ops.InGroup(group)
	width := 0
	for _, op := range list {
		width = max(width, len(op.Name))
	}
	for _, op := range list {
		mark := ""
		switch {
		case op.Destructive:
			mark = " [destructive]"
		case op.Write:
			mark = " [write]"
		}
		fmt.Fprintf(&b, "%s%-*s  %s%s\n", helpIndent, width, op.Name, op.Summary, mark)
	}
	writeExamples(&b, cmd)
	b.WriteString("Run `cld api " + group + " <command> --help` for details; `cld --help` for the global flags.\n")
	return b.String()
}

// writeExamples writes the Examples section, with no blank line before it.
func writeExamples(b *strings.Builder, cmd *cobra.Command) {
	if cmd.Example == "" {
		return
	}
	b.WriteString("Examples:\n")
	for _, e := range strings.Split(cmd.Example, "\n") {
		b.WriteString(helpIndent + e + "\n")
	}
}

// selectParams returns the parameters help shows for req and how many it leaves out: with a
// word, those whose flag, name or description contains it (ignoring case); with --all, every
// one; otherwise the required ones and then up to shownParams more, in table order.
func selectParams(op *ops.Operation, req HelpRequest) (shown []paramFlag, left int) {
	params := paramFlags(op)
	if w := strings.ToLower(strings.TrimSpace(req.Word)); w != "" {
		for _, p := range params {
			if strings.Contains(p.flag, w) || strings.Contains(strings.ToLower(p.Name), w) ||
				strings.Contains(strings.ToLower(p.Help), w) {
				shown = append(shown, p)
			}
		}
		return shown, 0
	}
	if req.All {
		return params, 0
	}
	optional := 0
	for _, p := range params {
		switch {
		case p.Required:
			shown = append(shown, p)
		case optional < shownParams:
			shown = append(shown, p)
			optional++
		default:
			left++
		}
	}
	return shown, left
}

// opHelp is an operation's help.
func opHelp(cmd *cobra.Command, op *ops.Operation, req HelpRequest) string {
	path := "cld api " + op.Group + " " + op.Name
	var b strings.Builder
	b.WriteString("Usage:\n" + helpIndent + path + " [flags]\n")
	b.WriteString(cmd.Short + "\n")
	kind := "read"
	switch {
	case op.Destructive:
		kind = "destructive: asks to confirm; --yes off a terminal; --dry-run sends nothing"
	case op.Replaces != nil:
		kind = "write; reads the " + op.Replaces.Noun + " first, also with --dry-run, which sends no write"
	case op.Write:
		kind = "write; --dry-run sends nothing"
	}
	fmt.Fprintf(&b, "HTTP: %s %s (%s)\n", op.Method, op.Path, kind)
	if op.Note != "" {
		b.WriteString("Note: " + op.Note + "\n")
	}
	if len(op.Aliases) > 0 {
		b.WriteString("Also: " + strings.Join(op.Aliases, ", ") + "\n")
	}
	if w, ok := wait.Supported(op.ID); ok {
		b.WriteString(w.Help + "\n")
	}

	shown, left := selectParams(op, req)
	word := strings.TrimSpace(req.Word)
	switch {
	case word != "" && len(shown) == 0:
		fmt.Fprintf(&b, "\nNo parameter matches %q. Run `%s --help --all` to see them all.\n", word, path)
	case word != "":
		fmt.Fprintf(&b, "\nParameters matching %q:\n", word)
	case len(shown) > 0:
		b.WriteString("\nParameters:\n")
	}
	var rows [][2]string
	for _, p := range shown {
		left := flagLeft(p.flag, placeholder(p.Param))
		if takesFalse(p.Param) {
			left += "[=false]"
		}
		rows = append(rows, [2]string{left, flagUsage(p.Param, req.All)})
	}
	b.WriteString(columns(rows))
	if left > 0 {
		fmt.Fprintf(&b, "%sand %d more: add --all, or a word to search (%s --help <word>).\n", helpIndent, left, path)
	}
	if op.BodyIsArray {
		b.WriteString(helpIndent + "The body is a JSON array: pass it with --body.\n")
	}

	b.WriteString("\nFlags:\n")
	var local [][2]string
	if hasBody(op) {
		local = append(local, [2]string{flagLeft(flagBody, "json"), "The whole request body: a JSON value, @file, or - for stdin"})
	}
	local = append(local, [][2]string{
		{flagLeft(flagAllowUnknown, ""), "Send parameters this version does not know, and enum values it does not list"},
		{flagLeft(flagStrictParams, ""), "Reject any parameter this version does not know"},
		{flagLeft(flagAll, ""), "With --help, show every parameter"},
	}...)
	if op.Binary {
		local = append(local, [2]string{flagLeft(flagTo, "path"), "Save the response to this path (required)"})
	}
	if op.Replaces != nil {
		local = append(local, [2]string{flagLeft(flagReplace, ""), replaceUsage(op)})
	}
	if waitOffered(op) {
		local = append(local, [][2]string{
			{flagLeft(flagWait, ""), waitUsage(op)},
			{flagLeft(flagNoVerify, ""), noVerifyUsage},
		}...)
	}
	b.WriteString(columns(local))
	writeExamples(&b, cmd)
	b.WriteString("Run `cld --help` to see the global flags.\n")
	return b.String()
}

// triState matches a description that gives a boolean three meanings: "named (`true`) or
// unnamed (`false`)", leaving it out being the third (all).
var triState = regexp.MustCompile("[(`]true[`)]+ or [^.]*[(`]false[`)]")

// takesFalse reports whether help shows a switch as --name[=false]: false says something,
// because the switch defaults to true or the API reads true, false and leaving it out as three
// different requests (a filter such as --named).
func takesFalse(p ops.Param) bool {
	if p.Type != ops.TypeBoolean {
		return false
	}
	return p.Default == "true" || (p.In == ops.InQuery && p.Default == "" && triState.MatchString(p.Help))
}

// flagLeft is a flag's left column: --name and its value's name.
func flagLeft(name, value string) string {
	if value == "" {
		return "--" + name
	}
	return "--" + name + " " + value
}

// columns writes rows as two aligned columns, indented.
func columns(rows [][2]string) string {
	width := 0
	for _, r := range rows {
		width = max(width, len(r[0]))
	}
	var b strings.Builder
	for _, r := range rows {
		fmt.Fprintf(&b, "%s%-*s  %s\n", helpIndent, width, r[0], r[1])
	}
	return b.String()
}
