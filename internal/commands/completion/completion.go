// Package completion is the `cld completion <shell>` command: it prints the completion script for bash, zsh, fish or PowerShell. The
// script is generated from the command tree by the command framework, so it cannot drift from
// the tree; it asks the binary for candidates on each TAB (`cld __complete ...`), which the
// runner in internal/cli answers.
//
// The generator is passed in by the runner, which owns the root command: this package never
// sees the tree. Run needs no credentials, makes no network call and reads no configuration.
package completion

import (
	"bytes"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// Name is the command's name.
const Name = "completion"

// Use is the command's usage line.
const Use = Name + " <bash|zsh|fish|powershell>"

// Short is the command's one-line summary.
const Short = "Print a shell completion script for bash, zsh, fish or PowerShell."

// The shells a script can be printed for, in the order help lists them.
const (
	Bash       = "bash"
	Zsh        = "zsh"
	Fish       = "fish"
	PowerShell = "powershell"
)

// Shells returns the shell names the command takes, as a new slice.
func Shells() []string {
	return []string{Bash, Zsh, Fish, PowerShell}
}

// MinArgs and MaxArgs bound the positional arguments: the shell.
const (
	MinArgs = 1
	MaxArgs = 1
)

// Long is the text help shown after the summary: how to install the script in each shell.
const Long = `The script asks the binary for candidates on each TAB: commands, flags, fixed values and the
names of saved configurations. It never makes a network call.

Install it:
  bash        Needs the bash-completion package. Load it in each new shell:
                cld completion bash > ~/.local/share/bash-completion/completions/cld
              Or for this shell only: source <(cld completion bash)
  zsh         Write it as _cld in a directory on $fpath, then start a new shell:
                mkdir -p ~/.zfunc && cld completion zsh > ~/.zfunc/_cld
              with fpath=(~/.zfunc $fpath) and autoload -U compinit && compinit in ~/.zshrc.
  fish        cld completion fish > ~/.config/fish/completions/cld.fish
  powershell  For this session: cld completion powershell | Out-String | Invoke-Expression
              To keep it, add that line to your $PROFILE.`

// Examples returns example command lines for help, as a new slice. Each one runs as written,
// with no credentials, and has no shell quoting.
func Examples() []string {
	return []string{"cld completion bash", "cld completion zsh", "cld completion fish --json"}
}

// The object's field names, in declared order. The object has no ID.
const (
	fieldShell  = "shell"
	fieldScript = "script"
)

// Fields returns the field names of the object Run returns, in order, as a new slice, so the
// runner can check --fields before the command runs.
func Fields() []string {
	return []string{fieldShell, fieldScript}
}

// Generator writes the completion script for shell, one of Shells, to w. The runner supplies it,
// generating the script from the root command.
type Generator func(shell string, w io.Writer) error

// Run returns the command for gen. The run returns one object, shell and script, and, for the
// default output, the script itself as text (output.Result.Text). No shell, an unknown one or
// more than one argument is USAGE naming the four shells. It never writes to a stream.
func Run(gen Generator) func(rc *runctx.Context, args []string) (output.Result, error) {
	return func(_ *runctx.Context, args []string) (output.Result, error) {
		if len(args) != 1 {
			if len(args) == 0 {
				return output.Result{}, usage("cld completion needs the name of a shell.")
			}
			return output.Result{}, usage(fmt.Sprintf("cld completion takes one shell; got %d arguments.", len(args)))
		}
		shell := args[0]
		if !slices.Contains(Shells(), shell) {
			return output.Result{}, usage(fmt.Sprintf("%q is not a shell for completion.", shell))
		}
		var script bytes.Buffer
		if err := gen(shell, &script); err != nil {
			return output.Result{}, clierr.New(clierr.Internal, "Could not generate the "+shell+" completion script: "+err.Error())
		}
		res := output.Object(output.NewRecord("",
			output.Field{Name: fieldShell, Value: shell},
			output.Field{Name: fieldScript, Value: script.String()},
		))
		// No outcome sentence: `source <(cld completion bash)` in a shell's start-up file would
		// print it on every start.
		res.Text = script.Bytes()
		return res, nil
	}
}

// usage is the USAGE error with msg; its fix names the four shells.
func usage(msg string) *clierr.Error {
	e := clierr.New(clierr.Usage, msg)
	e.Fix = "Pass one of: " + strings.Join(Shells(), ", ") + "; for example: cld completion bash"
	return e
}
