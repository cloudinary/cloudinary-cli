package completion

import (
	"bytes"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// cobraGenerator generates with cobra's generators from a small tree named cld, as the runner
// does from the real root.
func cobraGenerator() Generator {
	root := &cobra.Command{Use: "cld"}
	root.AddCommand(&cobra.Command{Use: "upload", Short: "Upload.", Run: func(*cobra.Command, []string) {}})
	return func(shell string, w io.Writer) error {
		switch shell {
		case Bash:
			return root.GenBashCompletionV2(w, true)
		case Zsh:
			return root.GenZshCompletion(w)
		case Fish:
			return root.GenFishCompletion(w, true)
		case PowerShell:
			return root.GenPowerShellCompletionWithDesc(w)
		}
		return errors.New("unknown shell")
	}
}

// markers are what cobra writes into each shell's script.
var markers = map[string][]string{
	Bash:       {"# bash completion V2 for cld", "complete -o default -F __start_cld cld", "__complete"},
	Zsh:        {"#compdef cld", "compdef _cld cld", "__complete"},
	Fish:       {"# fish completion for cld", "complete -c cld", "__complete"},
	PowerShell: {"# powershell completion for cld", "Register-ArgumentCompleter -CommandName 'cld'", "__complete"},
}

func TestRunPrintsEachShellsScript(t *testing.T) {
	t.Parallel()
	gen := cobraGenerator()
	for _, shell := range Shells() {
		rc, stdout, stderr := runctx.NewTest("", nil)
		res, err := Run(gen)(rc, []string{shell})
		if err != nil {
			t.Fatalf("%s: %v", shell, err)
		}
		if stdout.Len() != 0 || stderr.Len() != 0 {
			t.Errorf("%s: Run wrote to a stream", shell)
		}
		script := string(res.Text)
		if strings.TrimSpace(script) == "" {
			t.Fatalf("%s: empty script", shell)
		}
		for _, m := range markers[shell] {
			if !strings.Contains(script, m) {
				t.Errorf("%s: script lacks %q", shell, m)
			}
		}
		if res.Kind != output.KindObject || res.Outcome != "" {
			t.Errorf("%s: kind %v, outcome %q", shell, res.Kind, res.Outcome)
		}
		data, err := output.JSON(res)
		if err != nil {
			t.Fatal(err)
		}
		want, _ := output.JSON(output.Object(output.NewRecord("",
			output.Field{Name: "shell", Value: shell}, output.Field{Name: "script", Value: script})))
		if !bytes.Equal(data, want) {
			t.Errorf("%s: JSON %.120s", shell, data)
		}
	}
}

func TestRunRejectsMissingOrUnknownShell(t *testing.T) {
	t.Parallel()
	called := false
	gen := func(string, io.Writer) error { called = true; return nil }
	for _, args := range [][]string{nil, {}, {"tcsh"}, {"Bash"}, {""}, {"bash", "zsh"}} {
		_, err := Run(gen)(&runctx.Context{}, args)
		var e *clierr.Error
		if !errors.As(err, &e) || e.Code != clierr.Usage {
			t.Fatalf("%q: %v, want USAGE", args, err)
		}
		for _, shell := range Shells() {
			if !strings.Contains(e.Fix, shell) {
				t.Errorf("%q: fix %q does not name %s", args, e.Fix, shell)
			}
		}
	}
	if called {
		t.Error("the generator ran for a rejected shell")
	}
}

func TestRunReportsAGeneratorFailure(t *testing.T) {
	t.Parallel()
	_, err := Run(func(string, io.Writer) error { return errors.New("boom") })(&runctx.Context{}, []string{Bash})
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.Internal {
		t.Errorf("%v, want INTERNAL", err)
	}
}

func TestDeclarations(t *testing.T) {
	t.Parallel()
	if !slices.Equal(Fields(), []string{"shell", "script"}) || !slices.Equal(Shells(), []string{"bash", "zsh", "fish", "powershell"}) {
		t.Errorf("fields %q, shells %q", Fields(), Shells())
	}
	for _, shell := range Shells() {
		if !strings.Contains(Use, shell) || !strings.Contains(Long, "cld completion "+shell) {
			t.Errorf("%s is not in the usage line or the install help", shell)
		}
	}
	for _, ex := range Examples() {
		if !strings.HasPrefix(ex, "cld completion ") {
			t.Errorf("example %q", ex)
		}
	}
	// Each install line names the file each shell loads.
	for _, want := range []string{"~/.local/share/bash-completion/completions/cld", "source <(cld completion bash)",
		"_cld", "fpath", "~/.config/fish/completions/cld.fish", "Out-String | Invoke-Expression"} {
		if !strings.Contains(Long, want) {
			t.Errorf("install help lacks %q", want)
		}
	}
}
