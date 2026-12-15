// Package rm is the `cld rm <public_id>... | -` command: it removes assets by public ID with
// DELETE /v1_1/<cloud>/resources/<resource_type>/<type>, 100 IDs per request.
//
// It asks once before anything is removed, naming the count and the cloud; off a terminal it
// needs --yes. IDs read from stdin (-) always need --yes (or --dry-run): the confirmation cannot
// be read from the stdin that carries the IDs.
//
// Each ID gets an outcome, in input order. The service's "deleted" map says, per ID, "deleted"
// (removed) or "not_found" (already gone, which is a success: re-running is safe); anything else
// fails that item. Observed: the JSON body {"public_ids": [...]} is accepted
// on DELETE, and the answer is {"deleted": {"<id>": "deleted" | "not_found"}, "deleted_counts":
// {...}, "partial": false}. A failed request fails the IDs it carried and the run goes on with the
// next batch, except a rate limit or rejected credentials, which stop the run: the IDs not sent are
// listed as failed with that code and "Not attempted.", so re-running with the failed IDs
// continues where it stopped. Ctrl-C ends the run as CANCELLED (exit 130), after a progress event
// saying how many IDs were done; re-running is safe, as IDs already gone are successes.
//
// Arguments: one or more public IDs, or - alone (min 1, no max).
package rm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/interact"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// Use is the command's usage line.
const Use = "rm <public_id>... | -"

// Short is the command's one-line summary.
const Short = "Remove assets by public ID; asks first (--yes off a terminal)."

// MinArgs is the fewest positional arguments: one public ID, or -. There is no maximum.
const MinArgs = 1

// Defaults and limits.
const (
	DefaultResourceType = "image"
	DefaultType         = "upload"
	// BatchSize is how many public IDs one request removes (the API's limit).
	BatchSize = 100
)

// The values of the result field.
const (
	ResultRemoved     = "removed"
	ResultAlreadyGone = "already gone"
	ResultWouldRemove = "would remove"
)

// Progress events: EventBatch after each request, EventCancelled when Ctrl-C ends the run;
// each with done and total.
const (
	EventBatch     = "rm.batch"
	EventCancelled = "rm.cancelled"
)

// FieldResult is the field each item adds to the batch outcome.
const FieldResult = "result"

// Examples returns example command lines for help, as a new slice.
func Examples() []string {
	return []string{
		"cld rm old/banner --yes",
		"cld rm a b c --dry-run",
		"cld rm intro --resource-type video --invalidate --yes",
	}
}

// Long is the command's help text: reading IDs from stdin, which an example cannot show.
const Long = "With - the IDs are read from stdin, one per line or NUL-separated, for example from\n" +
	"cld ls --prefix tmp/ -q | cld rm - --yes\n" +
	"Reading stdin always needs --yes (or --dry-run): the question cannot be answered there.\n" +
	"An ID already gone is reported as a success, so running the same command again is safe."

// Fields returns the declared field names of each item, in order: id, ok, error, result.
func Fields() []string { return append(output.BatchFields(), FieldResult) }

// Options are the command's own flags.
type Options struct {
	// ResourceType is --resource-type: image (the default), video or raw.
	ResourceType string
	// ResourceTypeSet reports whether --resource-type was given. When it was not, IDs not found
	// as images are looked up under the other resource types before they count as already gone.
	ResourceTypeSet bool
	// Type is --type: the delivery type, upload by default.
	Type string
	// TypeSet reports whether --type was given. When it was not, IDs still not found are looked
	// up under the other delivery types too.
	TypeSet bool
	// Invalidate is --invalidate: also invalidate the CDN copies.
	Invalidate bool
}

// BindFlags adds the command's flags to fs, bound to o.
func BindFlags(fs *pflag.FlagSet, o *Options) {
	fs.StringVar(&o.ResourceType, "resource-type", DefaultResourceType, "The assets' `type`: image, video or raw")
	assets.NoteGiven(fs, "resource-type", &o.ResourceTypeSet)
	fs.StringVar(&o.Type, "type", DefaultType, "The delivery `type`: upload, private, authenticated...")
	assets.NoteGiven(fs, "type", &o.TypeSet)
	fs.BoolVar(&o.Invalidate, "invalidate", false, "Also invalidate the CDN copies of the assets")
}

// Run removes the assets named by args (or read from stdin with -) and returns one outcome per
// ID. It never writes to a stream: progress goes through rc.Progress. --dry-run removes
// nothing: with --resource-type and --type given it sends nothing and lists every ID as "would
// remove"; otherwise it reads what exists (dryRun).
func (o *Options) Run(rc *runctx.Context, args []string) (output.Result, error) {
	rt, typ := o.ResourceType, o.Type
	if rt == "" {
		rt = DefaultResourceType
	}
	if typ == "" {
		typ = DefaultType
	}
	if err := assets.CheckChoice("--resource-type", rt, ResourceTypes...); err != nil {
		return output.Result{}, err
	}
	if err := assets.CheckType("--type", typ); err != nil {
		return output.Result{}, err // it goes into the address
	}
	fromStdin := len(args) == 1 && args[0] == "-"
	if fromStdin && !rc.Options.Yes && !rc.Options.DryRun {
		return output.Result{}, assets.UsageError(
			"cld rm - reads the IDs from stdin, so it cannot ask for confirmation there.",
			"Pass --yes to confirm the removal, or --dry-run to see what would be removed.")
	}
	ids, none, err := assets.ReadIDsOrNone(rc, args)
	if err != nil {
		return output.Result{}, err
	}
	if none {
		return assets.NothingToDo(), nil // an empty pipe: nothing to do, nothing asked
	}
	creds, err := rc.Credentials()
	if err != nil {
		return output.Result{}, err
	}
	// The types go into the address: refused before the question, in a dry run too.
	path, err := assets.Path(creds.CloudName, "resources", rt, typ)
	if err != nil {
		return output.Result{}, err
	}
	ok, err := interact.Confirm(rc, fmt.Sprintf("Remove %s from %s?", assets.Plural(len(ids), "asset", "assets"), creds.CloudName))
	if err != nil {
		return output.Result{}, err
	}
	if !ok {
		res := output.Batch()
		res.Outcome = "Nothing removed."
		return res, nil
	}
	lookups := !o.ResourceTypeSet || !o.TypeSet
	if rc.Options.DryRun && !lookups {
		return plan(ids), nil
	}
	cl, err := rc.Client()
	if err != nil {
		return output.Result{}, err
	}

	ctx := rc.Context()
	loc := assets.Locator{Client: cl, Cloud: creds.CloudName, At: assets.Place{ResourceType: rt, Type: typ},
		ResourceTypeSet: o.ResourceTypeSet, TypeSet: o.TypeSet, GOOS: rc.GOOSName()}
	if rc.Options.DryRun {
		return o.dryRun(rc, loc, ids)
	}
	items := make([]output.ItemOutcome, 0, len(ids))
	batches := assets.Batches(ids, BatchSize)
	var stop *clierr.Error
	for _, batch := range batches {
		if ctx.Err() != nil {
			return output.Result{}, assets.Cancelled(rc, EventCancelled, len(items), len(ids))
		}
		body := []transport.Pair{{Key: "public_ids", Value: batch}}
		if o.Invalidate {
			body = append(body, transport.Pair{Key: "invalidate", Value: true})
		}
		resp, err := cl.Do(ctx, transport.Request{
			Method:   http.MethodDelete,
			Path:     path,
			Body:     body,
			Encoding: transport.EncodingJSON,
			Auth:     transport.AuthBasic,
			Write:    true,
		})
		if err == nil {
			var statuses map[string]string
			statuses, err = decodeDeleted(resp.Body)
			if err == nil {
				items = append(items, outcomes(batch, statuses)...)
				rc.Progress(EventBatch, output.Field{Name: "done", Value: len(items)}, output.Field{Name: "total", Value: len(ids)})
				continue
			}
		}
		if assets.Interrupted(ctx, err) {
			return output.Result{}, assets.Cancelled(rc, EventCancelled, len(items), len(ids))
		}
		ie := assets.ItemError(err)
		for _, id := range batch {
			items = append(items, output.ItemOutcome{ID: id, Error: ie, Fields: result(nil)})
		}
		// A rate limit or rejected credentials stop the run: the IDs not sent are listed as not
		// attempted, and the run fails with that error (Result.Stop).
		if e, ok := assets.Stop(err); ok {
			stop = e
			items = append(items, notAttempted(ids[len(items):], e.Code)...)
			break
		}
	}
	lk := assets.Lookup{}
	if lookups {
		// Every ID was sent: an interruption here still reports what the deletes did.
		if lk, err = settle(ctx, loc, items, stop); err != nil {
			return output.Result{}, assets.Cancelled(rc, EventCancelled, len(items), len(ids))
		}
		if stop == nil && lk.Stop != nil {
			stop = lk.Stop // a rate limit or rejected credentials on the lookup stops the run too
		}
	}
	res := output.Batch(items...)
	res.Stop = stop
	res.Outcome = outcome(items, creds.CloudName)
	if lk.AnyRetryable(items) {
		res.Tips = []string{"Run the same command with the failed IDs to retry them; IDs already removed are reported as already gone."}
	}
	res.Tips = append(res.Tips, assets.ElsewhereTips(loc.At, lk.Found)...)
	return res, nil
}

// plan is a dry run's result that checked nothing: every ID "would remove".
func plan(ids []string) output.Result {
	items := make([]output.ItemOutcome, len(ids))
	for i, id := range ids {
		items[i] = output.ItemOutcome{ID: id, OK: true, Fields: result(ResultWouldRemove)}
	}
	res := output.Batch(items...)
	res.DryRun = true
	res.Outcome = fmt.Sprintf("Would remove %s.", assets.Plural(len(ids), "asset", "assets"))
	return res
}

// dryRun is --dry-run with a lookup to make (--resource-type or --type not given): it reads
// which IDs exist where the removal would look (the listing by public IDs), then looks the
// others up elsewhere as a real run would, and reports what a real run would: "would remove",
// "already gone", or a failed item. Nothing is removed. Rejected credentials or a rate limit
// fail it as they would a real run; an unreachable network does not: the plan then lists every
// ID as "would remove", as a dry run that reads nothing does, with a warning.
func (o *Options) dryRun(rc *runctx.Context, loc assets.Locator, ids []string) (output.Result, error) {
	ctx := rc.Context()
	unreachable := func(e *clierr.Error) output.Result {
		res := plan(ids)
		res.Warnings = []string{assets.UnreachableWarning(e)}
		return res
	}
	there, err := loc.AtPlace(ctx, ids)
	if err != nil {
		return output.Result{}, assets.Cancelled(rc, EventCancelled, 0, len(ids))
	}
	if there.Stop != nil {
		return output.Result{}, there.Stop
	}
	if e := assets.NetworkFailure(there); e != nil {
		return unreachable(e), nil
	}
	items := make([]output.ItemOutcome, len(ids))
	for i, id := range ids {
		switch _, ok := there.Found[id]; {
		case ok:
			items[i] = output.ItemOutcome{ID: id, OK: true, Fields: result(ResultWouldRemove)}
		case there.Failed[id] != nil:
			items[i] = output.ItemOutcome{ID: id, Fields: result(nil), Error: assets.ItemError(there.Failed[id])}
		default:
			items[i] = output.ItemOutcome{ID: id, OK: true, Fields: result(ResultAlreadyGone)}
		}
	}
	lk, err := settle(ctx, loc, items, nil)
	if err != nil {
		return output.Result{}, assets.Cancelled(rc, EventCancelled, 0, len(ids))
	}
	if lk.Stop != nil {
		return output.Result{}, lk.Stop
	}
	if e := assets.NetworkFailure(lk); e != nil {
		return unreachable(e), nil
	}
	res := output.Batch(items...)
	res.DryRun = true
	res.Outcome = dryOutcome(items)
	res.Tips = assets.ElsewhereTips(loc.At, lk.Found)
	return res, nil
}

// settle looks the items reported already gone (not found where the removal looked) up
// elsewhere (Locator.Elsewhere) and changes them in place: an ID found elsewhere fails with
// NOT_FOUND naming where it is and the flags (it was not removed, and it is not gone); an ID
// whose lookup did not complete (a failed listing, a rate limit or rejected credentials, or past
// the delivery-type cap) fails too: an ID is never reported gone unchecked. When stop is set (the
// run already stopped) nothing is sent and they fail with stop's code. The error is returned
// only when the run was interrupted; items keep what was settled before.
func settle(ctx context.Context, loc assets.Locator, items []output.ItemOutcome, stop *clierr.Error) (assets.Lookup, error) {
	var gone []string
	for _, it := range items {
		if gone1(it) {
			gone = append(gone, it.ID)
		}
	}
	if len(gone) == 0 {
		return assets.Lookup{}, nil
	}
	var lk assets.Lookup
	if stop != nil {
		lk = assets.Lookup{Failed: map[string]*clierr.Error{}}
		for _, id := range gone {
			lk.Failed[id] = stop
		}
	} else {
		var err error
		if lk, err = loc.Elsewhere(ctx, gone); err != nil {
			return assets.Lookup{}, err
		}
	}
	for i, it := range items {
		if !gone1(it) {
			continue
		}
		if p, ok := lk.Found[it.ID]; ok {
			items[i] = output.ItemOutcome{ID: it.ID, Fields: result(nil), Error: &output.ItemError{
				Code: string(clierr.NotFound), Message: assets.ElsewhereMessage(it.ID, loc.At, p)}}
		} else if !lk.Resolved(it.ID) {
			items[i] = output.ItemOutcome{ID: it.ID, Fields: result(nil), Error: lk.NotResolvedItem(it.ID, loc.At)}
		}
	}
	return lk, nil
}

// gone1 reports whether it is a success reported as already gone.
func gone1(it output.ItemOutcome) bool {
	return it.OK && len(it.Fields) == 1 && it.Fields[0].Value == ResultAlreadyGone
}

// result is the item's extra fields: result set to v (nil for a failed item).
func result(v any) []output.Field {
	return []output.Field{{Name: FieldResult, Value: v}}
}

func notAttempted(ids []string, code clierr.Code) []output.ItemOutcome {
	return assets.NotAttempted(ids, code, func(string) []output.Field { return result(nil) })
}

// decodeDeleted reads the "deleted" map of a delete answer: public ID to status. Other keys
// (deleted_counts, partial, rate limit fields) are ignored.
func decodeDeleted(body []byte) (map[string]string, error) {
	m, err := assets.Decode(body)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	if d, ok := m["deleted"].(map[string]any); ok {
		for k, v := range d {
			if s, ok := v.(string); ok {
				out[k] = s
			} else if v != nil {
				b, _ := json.Marshal(v)
				out[k] = string(b)
			}
		}
	}
	return out, nil
}

// outcomes turns one batch's statuses into outcomes, in the batch's order.
func outcomes(batch []string, statuses map[string]string) []output.ItemOutcome {
	out := make([]output.ItemOutcome, len(batch))
	for i, id := range batch {
		st, known := statuses[id]
		switch {
		case st == "deleted":
			out[i] = output.ItemOutcome{ID: id, OK: true, Fields: result(ResultRemoved)}
		case st == "not_found":
			out[i] = output.ItemOutcome{ID: id, OK: true, Fields: result(ResultAlreadyGone)}
		case !known:
			out[i] = output.ItemOutcome{ID: id, Fields: result(nil), Error: &output.ItemError{
				Code: string(clierr.API), Message: "The service did not report on this ID."}}
		default:
			out[i] = output.ItemOutcome{ID: id, Fields: result(nil), Error: &output.ItemError{
				Code: string(clierr.API), Message: "The service answered " + st + " for this ID."}}
		}
	}
	return out
}

func failed(items []output.ItemOutcome) int {
	n := 0
	for _, it := range items {
		if !it.OK {
			n++
		}
	}
	return n
}

// dryOutcome is the sentence of a dry run that checked what exists: "Would remove 2 assets
// (1 already gone)." and, when any failed, "Would remove 2 of 5 assets (1 already gone); 3
// failed."
func dryOutcome(items []output.ItemOutcome) string {
	return sentence(items, "Would remove", "")
}

// outcome is the sentence for people: "Removed 2 assets from <cloud> (1 already gone)." and,
// when any failed, "Removed 2 of 5 assets from <cloud> (1 already gone); 3 failed." Items that
// failed are counted as failed only, never as removed or gone.
func outcome(items []output.ItemOutcome, cloud string) string {
	return sentence(items, "Removed", " from "+cloud)
}

// sentence is outcome's sentence with its verb and where ("" or " from <cloud>").
func sentence(items []output.ItemOutcome, verb, where string) string {
	gone, nFailed := 0, failed(items)
	for _, it := range items {
		if it.OK && len(it.Fields) == 1 && it.Fields[0].Value == ResultAlreadyGone {
			gone++
		}
	}
	ok := len(items) - nFailed
	var s string
	if nFailed == 0 {
		s = fmt.Sprintf("%s %s%s", verb, assets.Plural(ok, "asset", "assets"), where)
	} else {
		s = fmt.Sprintf("%s %d of %s%s", verb, ok, assets.Plural(len(items), "asset", "assets"), where)
	}
	if gone > 0 {
		s += fmt.Sprintf(" (%d already gone)", gone)
	}
	if nFailed > 0 {
		s += fmt.Sprintf("; %d failed", nFailed)
	}
	return s + "."
}

// ResourceTypes are the values --resource-type takes.
var ResourceTypes = []string{"image", "video", "raw"}
