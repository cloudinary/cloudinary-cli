package notifications

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// AckUse is the usage line of `cld notifications ack`.
const AckUse = "ack <handle>... | -"

// AckShort is its one-line summary.
const AckShort = "Acknowledge notifications by handle, so they are not read again."

// AckLong is its help text.
const AckLong = "With - the handles are read from stdin: one per line, or one JSON object per line with a\n" +
	"handle member, so the --ndjson output of cld notifications receive pipes in as it is.\n" +
	"Handles go in groups of 100; a handle the service could not process is sent again up to 3\n" +
	"times. A handle that is no longer current (expired, stale) is reported, and the run is PARTIAL."

// AckExamples returns example command lines for help, as a new slice.
func AckExamples() []string {
	return []string{
		"cld notifications ack h-1 --dry-run",
	}
}

// The fields of an acknowledgement record.
const FieldStatus = "status"

// AckFields returns the declared fields of an acknowledgement record, in order.
func AckFields() []string { return []string{FieldHandle, FieldStatus} }

// AckMinArgs is the fewest positional arguments: one handle, or -.
const AckMinArgs = 1

// AckOptions are the flags of `cld notifications ack`: it has none of its own.
type AckOptions struct{}

// Run acknowledges the handles and returns one record per handle, in the order given: a list when
// every one was acknowledged (or would be, in a dry run), else the batch shape, which the runner
// reports as PARTIAL. A request refused outright fails the run with its code; with some groups
// already answered, those are kept and the rest are listed as not attempted (Result.Stop).
func (o *AckOptions) Run(rc *runctx.Context, args []string) (output.Result, error) {
	handles, err := readHandles(rc, args)
	if err != nil {
		return output.Result{}, err
	}
	c, err := client(rc, false)
	if err != nil {
		return output.Result{}, err
	}
	ctx := rc.Context()
	results, err := c.Ack(ctx, handles)
	if err != nil && interrupted(ctx, err) {
		e := clierr.New(clierr.Cancelled, fmt.Sprintf("Interrupted after %d of %d handles were answered.", len(results), len(handles)))
		e.Fix = "Run the same command again: acknowledging a handle twice is safe (the second answer is expired)."
		return output.Result{}, e
	}
	var stop *clierr.Error
	if err != nil {
		if len(results) == 0 || !errors.As(err, &stop) {
			return output.Result{}, err
		}
	}
	items := make([]output.ItemOutcome, 0, len(handles))
	failed, done := false, 0
	for _, r := range results {
		it := output.ItemOutcome{ID: r.Handle, OK: ackOK(r.Status), Error: ackItemError(r.Status),
			Fields: []output.Field{{Name: FieldHandle, Value: r.Handle}, {Name: FieldStatus, Value: string(r.Status)}}}
		if it.OK {
			done++
		}
		failed = failed || !it.OK
		items = append(items, it)
	}
	if stop != nil {
		items = append(items, assets.NotAttempted(handles[len(results):], stop.Code, func(h string) []output.Field {
			return []output.Field{{Name: FieldHandle, Value: h}, {Name: FieldStatus, Value: nil}}
		})...)
		failed = true
	}
	var res output.Result
	if failed {
		res = output.Batch(items...)
		res.Stop = stop
	} else {
		records := make([]output.Record, len(items))
		for i, it := range items {
			records[i] = output.NewRecord(FieldHandle, it.Fields...)
		}
		res = output.List(records...)
	}
	res.DryRun = rc.Options.DryRun
	if res.DryRun {
		res.Outcome = fmt.Sprintf("Would acknowledge %s.", plural(len(handles)))
	} else {
		res.Outcome = fmt.Sprintf("Acknowledged %d of %s.", done, plural(len(handles)))
	}
	return res, nil
}

// readHandles returns the handles of the arguments, or of stdin with - alone: one per line (or
// NUL-separated), or one JSON object per line with a string handle member. Blank lines are
// skipped and repeats dropped. No handle at all, a JSON line with no handle, or - with other
// arguments is USAGE.
func readHandles(rc *runctx.Context, args []string) ([]string, error) {
	var raw []string
	switch {
	case len(args) == 1 && args[0] == "-":
		if rc.Stdin != nil {
			data, err := io.ReadAll(rc.Stdin)
			if err != nil {
				if ctxErr := rc.Context().Err(); ctxErr != nil {
					return nil, ctxErr
				}
				e := clierr.New(clierr.IO, "Could not read handles from stdin.")
				e.Fix = "Pipe the handles in, one per line, then run the same command."
				return nil, e
			}
			for i, line := range assets.SplitIDs(data) {
				h, err := handleOf(strings.TrimSpace(line), i+1)
				if err != nil {
					return nil, err
				}
				if h != "" {
					raw = append(raw, h)
				}
			}
		}
	default:
		for _, a := range args {
			if a == "-" {
				return nil, assets.UsageError("- reads handles from stdin and cannot be mixed with handles given as arguments.",
					"Pass the handles as arguments, or pipe them all in and pass only -.")
			}
		}
		raw = args
	}
	handles := assets.Dedupe(raw)
	if len(handles) == 0 {
		return nil, assets.UsageError("No handles given.",
			"Pass one or more handles, or - to read them from stdin, for example: cld notifications receive --batch-id <id> --ndjson | cld notifications ack -. "+OldChannelRoute(rc.GOOSName(), "ack"))
	}
	return handles, nil
}

// handleOf is the handle on stdin line n: the line itself, or a JSON object's handle member.
func handleOf(line string, n int) (string, error) {
	if !strings.HasPrefix(line, "{") {
		return line, nil
	}
	var obj map[string]json.RawMessage
	var h string
	if json.Unmarshal([]byte(line), &obj) != nil || json.Unmarshal(obj[FieldHandle], &h) != nil || h == "" {
		return "", assets.UsageError(fmt.Sprintf("Line %d of stdin is a JSON object with no handle.", n),
			"Pipe the --ndjson output of cld notifications receive, or one handle per line. Nothing was sent.")
	}
	return h, nil
}
