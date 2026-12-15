package runctx

import (
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
)

// A dry run of a command that only reads: no data, the dry-run mark, "Nothing sent." and one
// warning sentence.
// Without --dry-run the command runs.
func TestReadOnlyDryRun(t *testing.T) {
	c := &Context{}
	if _, ok := c.ReadOnlyDryRun(); ok {
		t.Fatal("not a dry run, but ReadOnlyDryRun says it is")
	}
	c.Options.DryRun = true
	res, ok := c.ReadOnlyDryRun()
	if !ok {
		t.Fatal("a dry run, but ReadOnlyDryRun says it is not")
	}
	if res.Kind != output.KindRaw || len(res.Raw) != 0 || !res.IsEmptyRaw() || !res.DryRun {
		t.Errorf("result %+v, want an empty raw result marked as a dry run", res)
	}
	if len(res.Warnings) != 1 || res.Warnings[0] != ReadOnlyDryRunWarning || res.Outcome != "Nothing sent." || len(res.Tips) != 0 {
		t.Errorf("warnings %q, outcome %q, tips %q", res.Warnings, res.Outcome, res.Tips)
	}
	var nilCtx *Context
	if _, ok := nilCtx.ReadOnlyDryRun(); ok {
		t.Error("a nil context is not a dry run")
	}
}
