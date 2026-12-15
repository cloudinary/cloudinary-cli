package runctx

import "github.com/cloudinary/cloudinary-cli/v2/internal/core/output"

// ReadOnlyDryRunWarning is the one sentence a command that only reads gives for --dry-run: it
// sends nothing and prints no data.
const ReadOnlyDryRunWarning = "This command only reads, so there is nothing to preview; run it without --dry-run."

// ReadOnlyDryRun reports whether this run is a dry run. A command that only reads calls it
// once its flags and arguments are checked and before it resolves credentials or sends
// anything; when it reports true, res is the command's whole result: no data (nothing on
// stdout in any output mode), marked as a dry run, with the outcome "Nothing sent." (as a dry
// run of cld api gives it) and ReadOnlyDryRunWarning. A command that
// also writes (a file, an acknowledgement, a change) does not call it: its dry run plans the
// write.
func (c *Context) ReadOnlyDryRun() (res output.Result, ok bool) {
	if c == nil || !c.Options.DryRun {
		return output.Result{}, false
	}
	return output.Result{Kind: output.KindRaw, DryRun: true, Outcome: "Nothing sent.", Warnings: []string{ReadOnlyDryRunWarning}}, true
}
