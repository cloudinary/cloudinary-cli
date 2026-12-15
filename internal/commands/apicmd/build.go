// Package apicmd is `cld api`: one command for every operation in the generated table
// (internal/api/ops), grouped as `cld api <group> <operation>`, with flags and help generated
// from each operation's parameters. A command sends its request through the run's API client
// and returns the server's JSON unchanged.
//
// The tree is built lazily: the root registers Stub, a single command, and the
// runner builds the groups, and the operations of the group asked for, only when the first
// command word is `api`. BuildAll builds everything, for tests and help walkers.
//
// Commands return data or a typed error and never write to a stream; the runner in
// internal/cli renders the result. The runner's hooks reach this package through Binder.
package apicmd

import (
	"errors"
	"fmt"
	"runtime"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/api/ops"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/shellword"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// Use is the name of the `api` command.
const Use = "api"

// RunFunc is a command: it returns data or a typed error and never writes to a stream.
type RunFunc func(rc *runctx.Context, args []string) (output.Result, error)

// Binder is how the commands built here reach the runner in internal/cli.
type Binder struct {
	// Run runs fn as cmd's command through the runner (flag checks, output mode, --fields and
	// --jq), keeping its result.
	Run func(cmd *cobra.Command, fn RunFunc) error
	// Fields declares the field names of cmd's data; lenient ones are not checked before the
	// command runs (a server's response carries undeclared fields).
	Fields func(cmd *cobra.Command, lenient bool, names ...string)
	// DefaultFields declares the columns of cmd's default table (`cld api find`).
	DefaultFields func(cmd *cobra.Command, names ...string)
	// Examples stores cmd's example command lines.
	Examples func(cmd *cobra.Command, lines ...string)
	// GroupArgs rejects positional arguments on a command group (an unknown command), and
	// NoArgs on an operation.
	GroupArgs, NoArgs cobra.PositionalArgs
	// StrayBoolean is the error for an argument true or false written after a switch
	// (`--named true`), or nil; it comes before the fix that names required flags.
	StrayBoolean cobra.PositionalArgs
	// ShowHelp makes the run show cmd's help (bare `cld api` and `cld api <group>`).
	ShowHelp func(cmd *cobra.Command)
	// Unknown returns the unknown parameters the argument pre-pass took out of the command line.
	Unknown func(cmd *cobra.Command) []Unknown
	// GOOS returns the platform the commands of cmd's run are printed for (shellword), as
	// runctx.Context.GOOSName gives it; nil is this machine's.
	GOOS func(cmd *cobra.Command) string
}

// goos is the platform the commands printed for cmd are written for.
func (b Binder) goos(cmd *cobra.Command) string {
	if b.GOOS != nil {
		return b.GOOS(cmd)
	}
	return runtime.GOOS
}

// Annotations that mark the commands built here, read by help.
const (
	annoKind  = "cld:api"
	kindRoot  = "root"
	kindGroup = "group"
	kindOp    = "op"
	annoOp    = "cld:api-op" // "<group>/<name>"
)

// Short is the summary of `cld api`, with the counts taken from the table.
func Short() string {
	return fmt.Sprintf("Call any Cloudinary API operation (%d operations in %d groups).", len(ops.Operations), len(ops.Groups()))
}

// Examples of `cld api`. The first is a help listing, so it runs anywhere; the second finds
// operations offline. The help is held to APIHelpBudget lines, so there are three.
func apiExamples() []string {
	return []string{"cld api", "cld api find rename asset", "cld api usage get-usage --json"}
}

// HelpOnlyAnnotation marks `cld api` and its groups: run bare they show their help and return
// no data, so they declare no fields.
const HelpOnlyAnnotation = "cld:help-only"

// showHelp is the run function of `cld api` and its groups.
func showHelp(b Binder) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, _ []string) error {
		b.ShowHelp(cmd)
		return nil
	}
}

// Stub returns `cld api` with no groups under it: what the root registers for every run whose
// first command word is not `api`, so root help and suggestions list it at no cost.
func Stub(b Binder) *cobra.Command {
	cmd := &cobra.Command{
		Use:         Use,
		Short:       Short(),
		Args:        b.GroupArgs,
		Annotations: map[string]string{annoKind: kindRoot, HelpOnlyAnnotation: "true"},
		RunE:        showHelp(b),
	}
	b.Examples(cmd, apiExamples()...)
	return cmd
}

// Build returns `cld api` with every group and `cld api find`, and the operations of group
// only ("" or an unknown name builds none).
func Build(b Binder, group string) *cobra.Command {
	return build(b, func(g string) bool { return g == group })
}

// BuildAll returns `cld api` with every group and every operation.
func BuildAll(b Binder) *cobra.Command {
	return build(b, func(string) bool { return true })
}

func build(b Binder, full func(group string) bool) *cobra.Command {
	root := Stub(b)
	for _, g := range ops.Groups() {
		gc := &cobra.Command{
			Use:         g.Name,
			Short:       g.Summary,
			Args:        b.GroupArgs,
			Annotations: map[string]string{annoKind: kindGroup, HelpOnlyAnnotation: "true"},
			RunE:        showHelp(b),
		}
		if inGroup := ops.InGroup(g.Name); len(inGroup) > 0 {
			b.Examples(gc, "cld api "+g.Name+" "+inGroup[0].Name+" --help")
		}
		if full(g.Name) {
			for i := range ops.InGroup(g.Name) {
				gc.AddCommand(newOperation(b, &ops.InGroup(g.Name)[i]))
			}
		}
		root.AddCommand(gc)
	}
	root.AddCommand(newFind(b))
	return root
}

// opCmd is one operation's command and the values of its flags for one run.
type opCmd struct {
	op     *ops.Operation
	cmd    *cobra.Command
	binder Binder
	params []paramFlag
	values []*paramValue

	body                       string
	allowUnknown, strictParams bool
	all                        bool
	to                         string
	// replace sends only the given parameters to an update that replaces its whole object
	// (merge.go).
	replace bool

	// sent are the unknown parameters this run sends, after any fixed on a terminal.
	sent []Unknown
	// noAuth sends the request with no credentials (a public operation with no account).
	noAuth bool
	// wait and noVerify are --wait and --no-verify, bound only where --wait is offered (wait.go).
	wait, noVerify bool
}

// newOperation builds the command for op.
func newOperation(b Binder, op *ops.Operation) *cobra.Command {
	return newOpCmd(b, op).cmd
}

// newOpCmd builds the command for op and returns it with the values its flags fill.
func newOpCmd(b Binder, op *ops.Operation) *opCmd {
	o := &opCmd{op: op, binder: b, params: paramFlags(op)}
	short := op.Summary
	if strings.TrimSpace(short) == "" {
		short = op.Method + " " + op.Path
	}
	cmd := &cobra.Command{
		Use:     op.Name,
		Aliases: op.Aliases,
		Short:   short,
		Args:    o.noArgs,
		Annotations: map[string]string{
			annoKind: kindOp,
			annoOp:   op.Group + "/" + op.Name,
		},
	}
	o.cmd = cmd
	cmd.RunE = func(cmd *cobra.Command, _ []string) error { return b.Run(cmd, o.run) }

	f := cmd.Flags()
	f.SortFlags = false
	for _, p := range o.params {
		v := &paramValue{typ: p.Type, item: p.ItemType}
		o.values = append(o.values, v)
		fl := f.VarPF(v, p.flag, "", flagUsage(p.Param, false))
		if p.Type == ops.TypeBoolean {
			fl.NoOptDefVal = "true"
		}
	}
	if hasBody(op) {
		f.StringVar(&o.body, flagBody, "", "The whole request body as `json`: a JSON value, @file, or - for stdin")
	}
	f.BoolVar(&o.allowUnknown, flagAllowUnknown, false, "Send parameters this version does not know, and enum values it does not list")
	f.BoolVar(&o.strictParams, flagStrictParams, false, "Reject any parameter this version does not know")
	f.BoolVar(&o.all, flagAll, false, "With --help, show every parameter")
	if op.Binary {
		f.StringVar(&o.to, flagTo, "", "Save the response to this `path` (required)")
	}
	if op.Replaces != nil {
		f.BoolVar(&o.replace, flagReplace, false, replaceUsage(op))
	}
	if waitOffered(op) {
		f.BoolVar(&o.wait, flagWait, false, waitUsage(op))
		f.BoolVar(&o.noVerify, flagNoVerify, false, noVerifyUsage)
	}
	f.SetNormalizeFunc(func(_ *pflag.FlagSet, name string) pflag.NormalizedName {
		return pflag.NormalizedName(NormalizeFlag(name))
	})

	if op.Binary {
		b.Fields(cmd, false, binaryFields()...)
	} else {
		b.Fields(cmd, true, declared(op)...)
	}
	b.Examples(cmd, example(op, o.params))
	return o
}

// noArgs is the binder's NoArgs, whose USAGE error for a positional argument gets a fix that
// names the operation's required flags: the value given when there is exactly one, so `cld api
// upload-presets get-upload-preset web-uploads` suggests --name web-uploads.
func (o *opCmd) noArgs(cmd *cobra.Command, args []string) error {
	if o.binder.StrayBoolean != nil {
		// `--named true`: the fix is how to write the switch, not where the value goes.
		if err := o.binder.StrayBoolean(cmd, args); err != nil {
			return err
		}
	}
	err := o.binder.NoArgs(cmd, args)
	if err == nil || len(args) == 0 {
		return err
	}
	var e *clierr.Error
	if !errors.As(err, &e) {
		return err
	}
	if fix := positionalFix(o.binder.goos(cmd), o.op, o.params, args); fix != "" {
		e.Fix = fix
	}
	return err
}

// positionalFix is the fix for positional args given to op, which takes its values as flags:
// with one required parameter and one argument, the same line with --<flag> <argument>; with
// several required parameters, their flags; "" when op requires none.
//
// The argument is written for goos (shellword); when it cannot be written safely there, the fix
// names the flag only, as with several required parameters.
func positionalFix(goos string, op *ops.Operation, params []paramFlag, args []string) string {
	var required []paramFlag
	for _, p := range params {
		if p.Required {
			required = append(required, p)
		}
	}
	path := "cld " + Use + " " + op.Group + " " + op.Name
	switch {
	case len(required) == 0:
		return ""
	case len(required) == 1 && len(args) == 1 && placeholder(required[0].Param) != "" && !required[0].Secret && !transport.SecretName(required[0].Name):
		// A value that looks like a secret is never echoed into the fix.
		if q, ok := shellword.Quote(goos, args[0]); ok {
			return "Pass the value as a flag: " + path + " --" + required[0].flag + " " + q
		}
		return "Pass the value as a flag: " + path + " " + flagHint(required[0])
	case len(required) == 1:
		return "Pass the value as a flag: " + path + " " + flagHint(required[0])
	}
	words := make([]string, 0, len(required))
	for _, p := range required {
		words = append(words, flagHint(p))
	}
	return "This operation takes its values as flags; the required ones are: " + path + " " + strings.Join(words, " ")
}

// flagHint is p's flag with its value's placeholder ("--name <string>"), or the flag alone for a
// boolean.
func flagHint(p paramFlag) string {
	if ph := placeholder(p.Param); ph != "" {
		return "--" + p.flag + " <" + ph + ">"
	}
	return "--" + p.flag
}

// flagUsage is a parameter's help line: its description, then required, deprecated and the
// allowed values. With all (the --help --all view and JSON help) the description is the whole
// one and every allowed value is listed; else the first sentence and enumList's short form.
// Back quotes are replaced, as help reads a back-quoted word as the value's name. A parameter
// with no description is named, with where it goes.
func flagUsage(p ops.Param, all bool) string {
	text := p.Help
	if all && p.Doc != "" {
		text = p.Doc
	}
	help := strings.ReplaceAll(text, "`", "'")
	if strings.TrimSpace(help) == "" {
		help = "The " + p.Name + " " + p.In.String() + " parameter."
	}
	parts := []string{help}
	if p.Required {
		parts = append(parts, "(required)")
	}
	if p.Deprecated {
		parts = append(parts, "(deprecated)")
	}
	if p.Type == ops.TypeArray && p.ItemType == ops.TypeObject && all {
		parts = append(parts, "Takes JSON: an array of objects, or one object per flag.")
	}
	switch {
	case len(p.Enum) > 0 && all:
		parts = append(parts, "One of: "+strings.Join(p.Enum, ", ")+".")
	case len(p.Enum) > 0:
		parts = append(parts, "One of: "+enumList(p.Enum)+".")
	}
	return strings.TrimSpace(strings.Join(parts, " "))
}

// enumList lists up to eight allowed values, then how many more there are and where they are
// all listed.
func enumList(enum []string) string {
	const shown = 8
	if len(enum) <= shown {
		return strings.Join(enum, ", ")
	}
	return strings.Join(enum[:shown], ", ") + fmt.Sprintf(" and %d more (--help --all lists them)", len(enum)-shown)
}

// placeholderField is the field declared for an operation whose description declares none.
const placeholderField = "result"

// declared returns the field names declared for op's data: the description's response fields,
// else its ID field, else placeholderField.
func declared(op *ops.Operation) []string {
	if len(op.ResponseFields) > 0 {
		return op.ResponseFields
	}
	if op.IDField != "" {
		return []string{op.IDField}
	}
	return []string{placeholderField}
}

// Fields of the object a binary operation returns.
const (
	fieldPath  = "path"
	fieldBytes = "bytes"
)

func binaryFields() []string { return []string{fieldPath, fieldBytes} }

// example is one runnable command line for op: its required flags with sample values, a page
// size for a list, --dry-run for a write (so it sends nothing), and --to for a download.
func example(op *ops.Operation, params []paramFlag) string {
	parts := []string{"cld", Use, op.Group, op.Name}
	for _, p := range params {
		switch {
		case p.Required:
		case p.Name == "max_results" && p.In != ops.InPath:
			parts = append(parts, "--"+p.flag, "10")
			continue
		default:
			continue
		}
		if p.Type == ops.TypeBoolean {
			parts = append(parts, "--"+p.flag)
			continue
		}
		parts = append(parts, "--"+p.flag, sampleValue(p.Param))
	}
	if op.BodyIsArray {
		parts = append(parts, "--"+flagBody, "[]")
	}
	if op.Replaces != nil {
		// A merge needs a setting to change: the first optional text parameter of the body.
		for _, p := range params {
			if !p.Required && p.In == ops.InBody && p.Type == ops.TypeString && len(p.Enum) == 0 && !p.Deprecated {
				parts = append(parts, "--"+p.flag, sampleValue(p.Param))
				break
			}
		}
	}
	if op.Binary {
		parts = append(parts, "--"+flagTo, "sample.jpg", "--dry-run")
	} else if op.Write {
		parts = append(parts, "--dry-run")
	}
	return strings.Join(parts, " ")
}

// sampleValue is an example value for p with no shell quoting.
func sampleValue(p ops.Param) string {
	if len(p.Enum) > 0 {
		return p.Enum[0]
	}
	typ := p.Type
	if typ == ops.TypeArray {
		typ = p.ItemType
	}
	switch typ {
	case ops.TypeInteger, ops.TypeNumber:
		return "1"
	case ops.TypeObject:
		return "{}"
	case ops.TypeFile:
		return "https://res.cloudinary.com/demo/image/upload/sample.jpg"
	}
	switch p.Name {
	case "public_id", "public_ids":
		return "sample"
	case "folder":
		return "samples"
	case "transformation":
		return "c_fill,w_100"
	}
	return "example"
}
