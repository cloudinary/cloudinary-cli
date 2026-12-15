package cli

import (
	"reflect"
	"slices"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/completion"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

func TestRootSwitchesOffMousetrap(t *testing.T) {
	var opts runctx.Options
	newRoot(&opts)
	if cobra.MousetrapHelpText != "" {
		t.Errorf("cobra.MousetrapHelpText = %q, want empty", cobra.MousetrapHelpText)
	}
}

func TestRootHasNoCompletionOrHelpCommand(t *testing.T) {
	var opts runctx.Options
	root := newRoot(&opts)
	if !root.CompletionOptions.DisableDefaultCmd {
		t.Error("CompletionOptions.DisableDefaultCmd is false")
	}
	if !root.SilenceErrors || !root.SilenceUsage {
		t.Error("SilenceErrors and SilenceUsage must both be on")
	}
	root.AddCommand(&cobra.Command{Use: "throwaway", Run: func(*cobra.Command, []string) {}})
	root.SetArgs([]string{"throwaway"})
	if err := root.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	// The one `completion` command is the CLI's own, never cobra's, which has a
	// sub-command per shell.
	for _, c := range root.Commands() {
		if c.Name() == "completion" && (c.HasSubCommands() || c.Use != completion.Use) || c.Name() == "help" {
			t.Errorf("root has cobra's %q command", c.Name())
		}
	}
}

func TestGlobalFlags(t *testing.T) {
	var opts runctx.Options
	root := newRoot(&opts)
	cases := []struct{ name, short, typ string }{
		{"json", "", "bool"},
		{"ndjson", "", "bool"},
		{"ids", "q", "bool"},
		{"null", "0", "bool"},
		{"fields", "", "stringSlice"},
		{"jq", "", "string"},
		{"quiet", "", "bool"},
		{"no-input", "", "bool"},
		{"non-interactive", "", "bool"},
		{"yes", "", "bool"},
		{"dry-run", "", "bool"},
		{"help", "", "bool"},
		{"version", "", "bool"},
		// The configuration, time limit and attribution flags; the set is pinned here so any other
		// change is still caught.
		{"profile", "", "string"},
		{"timeout", "", "secs"},
		{"max-wait", "", "secs"},
		{"referral", "", "string"},
	}
	pf := root.PersistentFlags()
	n := 0
	pf.VisitAll(func(*pflag.Flag) { n++ })
	if n != len(cases) {
		t.Errorf("%d global flags, want exactly the %d listed", n, len(cases))
	}
	for _, c := range cases {
		f := pf.Lookup(c.name)
		if f == nil {
			t.Errorf("--%s is not a persistent flag", c.name)
			continue
		}
		if f.Shorthand != c.short {
			t.Errorf("--%s short form = %q, want %q", c.name, f.Shorthand, c.short)
		}
		if f.Value.Type() != c.typ {
			t.Errorf("--%s type = %s, want %s", c.name, f.Value.Type(), c.typ)
		}
		if f.Usage == "" {
			t.Errorf("--%s has no usage string", c.name)
		}
	}
	if f := pf.ShorthandLookup("q"); f == nil || f.Name != "ids" {
		t.Errorf("-q is %v, want --ids", f)
	}
	if f := pf.ShorthandLookup("h"); f != nil {
		t.Errorf("-h is defined as --%s; the contract has no -h", f.Name)
	}
	if root.Version != "" {
		t.Errorf("root.Version = %q; --version is our own flag", root.Version)
	}
}

func TestNoInputAliases(t *testing.T) {
	for _, flag := range []string{"--no-input", "--non-interactive"} {
		var opts runctx.Options
		root := newRoot(&opts)
		if err := root.ParseFlags([]string{flag}); err != nil {
			t.Fatalf("%s: %v", flag, err)
		}
		if !opts.NoInput {
			t.Errorf("%s did not set NoInput", flag)
		}
	}
}

func TestParseFillsOptions(t *testing.T) {
	var opts runctx.Options
	root := newRoot(&opts)
	argv := []string{"--json", "--ndjson", "-q", "-0", "--fields", "code,fix", "--jq", ".[0]",
		"--quiet", "--non-interactive", "--yes", "--dry-run", "--help", "--version"}
	if err := root.ParseFlags(argv); err != nil {
		t.Fatal(err)
	}
	want := runctx.Options{JSON: true, NDJSON: true, IDs: true, Null: true, Fields: []string{"code", "fix"},
		FieldsSet: true, JQ: ".[0]", JQSet: true, Quiet: true, NoInput: true, Yes: true, DryRun: true, Help: true, Version: true}
	if !slices.Equal(opts.Fields, want.Fields) {
		t.Errorf("Fields = %q, want %q", opts.Fields, want.Fields)
	}
	opts.Fields, want.Fields = nil, nil
	if !reflect.DeepEqual(opts, want) {
		t.Errorf("Options = %+v, want %+v", opts, want)
	}

	var quiet runctx.Options
	if err := newRoot(&quiet).ParseFlags([]string{"-q"}); err != nil {
		t.Fatal(err)
	}
	if !quiet.IDs || quiet.Quiet {
		t.Errorf("-q set IDs=%v Quiet=%v, want IDs only", quiet.IDs, quiet.Quiet)
	}
}
