// Package tag is the `cld tag add|rm <tag> <public_id>... | -` command: it adds a tag to assets,
// or removes it, with the Upload API's tags method, POST /v1_1/<cloud>/<resource_type>/tags,
// signed, 1,000 IDs per request.
//
// The request is the Python SDK's uploader.add_tag / remove_tag: form fields tag, public_ids[],
// command (add or remove) and type, signed over all of them. The service answers
// {"public_ids": [...]}. Observed (dynamic folder mode): that list holds every
// asset that exists with the resource and delivery type given, whether or not it already had the
// tag (add) or had it at all (rm); only an ID with no such asset is left out. So an ID in the
// list is "added" or "removed" (the tag is, or is no longer, on the asset: a re-run reports the
// same, which is safe), and an ID left out is a failed item with NOT_FOUND. Whether the
// tag was already present cannot be told from the answer without one more call per asset.
//
// Neither action asks for confirmation: adding is not destructive, and removing a tag is undone
// by adding it again. Both honour --dry-run. A rate limit or rejected credentials stop the run,
// and Ctrl-C ends it as CANCELLED, as in `cld rm`.
//
// Arguments: the action, the tag, then one or more public IDs or - alone (min 3, no max).
package tag

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// Use is the command's usage line.
const Use = "tag add|rm <tag> <public_id>... | -"

// Short is the command's one-line summary.
const Short = "Add a tag to assets, or remove it; re-running is safe."

// MinArgs is the fewest positional arguments: the action, the tag and one ID (or -).
const MinArgs = 3

// Defaults and limits.
const (
	DefaultResourceType = "image"
	DefaultType         = "upload"
	// BatchSize is how many public IDs one request carries (the API's limit).
	BatchSize = 1000
)

// The values of the result field.
const (
	ResultAdded       = "added"
	ResultRemoved     = "removed"
	ResultWouldAdd    = "would add"
	ResultWouldRemove = "would remove"
)

// FieldResult is the field each item adds to the batch outcome.
const FieldResult = "result"

// Progress events: EventBatch after each request, EventCancelled when Ctrl-C ends the run;
// each with done and total.
const (
	EventBatch     = "tag.batch"
	EventCancelled = "tag.cancelled"
)

// Examples returns example command lines for help, as a new slice.
func Examples() []string {
	return []string{
		"cld tag add sale shoe-1 shoe-2",
		"cld tag rm sale shoe-1",
		"cld tag add hero intro --resource-type video --dry-run",
	}
}

// Long is the command's help text: reading IDs from stdin, which an example cannot show.
const Long = "With - the IDs are read from stdin, one per line or NUL-separated, for example from\n" +
	"cld ls --prefix summer/ -q | cld tag add archived -\n" +
	"Adding a tag already there, or removing one that is not, is safe to run again."

// Fields returns the declared field names of each item, in order: id, ok, error, result.
func Fields() []string { return append(output.BatchFields(), FieldResult) }

// Options are the command's own flags.
type Options struct {
	// ResourceType is --resource-type: image (the default), video or raw.
	ResourceType string
	// ResourceTypeSet reports whether --resource-type was given. When it was not, IDs not found
	// as images are looked up under the other resource types, so their error names the type.
	ResourceTypeSet bool
	// Type is --type: the delivery type, upload by default.
	Type string
	// TypeSet reports whether --type was given. When it was not, IDs still not found are looked
	// up under the other delivery types too.
	TypeSet bool
}

// BindFlags adds the command's flags to fs, bound to o.
func BindFlags(fs *pflag.FlagSet, o *Options) {
	fs.StringVar(&o.ResourceType, "resource-type", DefaultResourceType, "The assets' `type`: image, video or raw")
	assets.NoteGiven(fs, "resource-type", &o.ResourceTypeSet)
	fs.StringVar(&o.Type, "type", DefaultType, "The delivery `type`: upload, private, authenticated...")
	assets.NoteGiven(fs, "type", &o.TypeSet)
}

// action is add or remove.
type action struct {
	command, done, would, verb, prep string
}

var (
	addAction    = action{"add", ResultAdded, ResultWouldAdd, "Added", "to"}
	removeAction = action{"remove", ResultRemoved, ResultWouldRemove, "Removed", "from"}
)

// Run adds or removes the tag on the assets and returns one outcome per ID. It never writes to a
// stream: progress goes through rc.Progress. --dry-run sends nothing.
func (o *Options) Run(rc *runctx.Context, args []string) (output.Result, error) {
	if len(args) < MinArgs {
		return output.Result{}, assets.UsageError("cld tag needs an action, a tag and at least one public ID.",
			"Pass add or rm, the tag, then the IDs, for example: cld tag add sale shoe-1 shoe-2")
	}
	var act action
	switch args[0] {
	case ActionAdd:
		act = addAction
	case ActionRm, "remove":
		act = removeAction
	default:
		return output.Result{}, assets.UsageError(fmt.Sprintf("%q is not a tag action.", args[0]),
			"Pass add or rm as the first argument, for example: cld tag add sale shoe-1")
	}
	tag := args[1]
	switch {
	case strings.TrimSpace(tag) == "":
		return output.Result{}, assets.UsageError("The tag is empty.", "Pass a tag name after "+args[0]+".")
	case strings.Contains(tag, ","):
		return output.Result{}, assets.UsageError(fmt.Sprintf("The tag %q contains a comma; cld tag takes one tag per run.", tag),
			"Run cld tag once per tag, or remove the comma.")
	}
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
	ids, none, err := assets.ReadIDsOrNone(rc, args[2:])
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
	lookups := !o.ResourceTypeSet || !o.TypeSet
	if rc.Options.DryRun && !lookups {
		return plan(ids, act, tag), nil
	}
	cl, err := rc.Client()
	if err != nil {
		return output.Result{}, err
	}

	ctx := rc.Context()
	path, err := assets.Path(creds.CloudName, rt, "tags")
	if err != nil {
		return output.Result{}, err
	}
	loc := assets.Locator{Client: cl, Cloud: creds.CloudName, At: assets.Place{ResourceType: rt, Type: typ},
		ResourceTypeSet: o.ResourceTypeSet, TypeSet: o.TypeSet, GOOS: rc.GOOSName()}
	if rc.Options.DryRun {
		return o.dryRun(rc, loc, tag, act, ids)
	}
	items := make([]output.ItemOutcome, 0, len(ids))
	var missing []string // IDs the answer left out: no such asset of type rt
	batches := assets.Batches(ids, BatchSize)
	var stop *clierr.Error
	for _, batch := range batches {
		if ctx.Err() != nil {
			return output.Result{}, assets.Cancelled(rc, EventCancelled, len(items), len(ids))
		}
		resp, err := cl.Do(ctx, transport.Request{
			Method: http.MethodPost,
			Path:   path,
			Body: []transport.Pair{
				{Key: "tag", Value: tag},
				{Key: "public_ids", Value: batch},
				{Key: "command", Value: act.command},
				{Key: "type", Value: typ},
			},
			Encoding: transport.EncodingForm,
			Auth:     transport.AuthSigned,
			Write:    true,
		})
		if err == nil {
			var updated map[string]bool
			updated, err = decodeUpdated(resp.Body)
			if err == nil {
				for _, id := range batch {
					if updated[id] {
						items = append(items, output.ItemOutcome{ID: id, OK: true, Fields: result(act.done)})
						continue
					}
					items = append(items, notFound(id, rt, typ))
					missing = append(missing, id)
				}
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
	if lookups && stop == nil {
		if lk, err = settle(ctx, loc, items, missing); err != nil {
			return output.Result{}, assets.Cancelled(rc, EventCancelled, len(items), len(ids))
		}
		stop = lk.Stop // a rate limit or rejected credentials on the lookup stops the run too
	}
	res := o.result(items, act, tag, rt, lk, false)
	res.Stop = stop
	return res, nil
}

// plan is a dry run's result that checked nothing: every ID "would add" or "would remove".
func plan(ids []string, act action, tag string) output.Result {
	items := make([]output.ItemOutcome, len(ids))
	for i, id := range ids {
		items[i] = output.ItemOutcome{ID: id, OK: true, Fields: result(act.would)}
	}
	res := output.Batch(items...)
	res.DryRun = true
	res.Outcome = fmt.Sprintf("Would %s tag %s %s %s.", act.command, tag, act.prep, assets.Plural(len(ids), "asset", "assets"))
	return res
}

// dryRun is --dry-run with a lookup to make (--resource-type or --type not given): it reads
// which IDs exist where the tag call would look (the listing by public IDs) and looks the others
// up elsewhere, and reports what a real run would: "would add" or "would remove", or NOT_FOUND,
// naming where an ID exists. The tag is not changed. Rejected credentials or a rate limit fail
// it; an unreachable network does not: the plan then lists every ID, with a warning.
func (o *Options) dryRun(rc *runctx.Context, loc assets.Locator, tag string, act action, ids []string) (output.Result, error) {
	ctx := rc.Context()
	unreachable := func(e *clierr.Error) output.Result {
		res := plan(ids, act, tag)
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
	var missing []string
	for i, id := range ids {
		switch _, ok := there.Found[id]; {
		case ok:
			items[i] = output.ItemOutcome{ID: id, OK: true, Fields: result(act.would)}
		case there.Failed[id] != nil:
			items[i] = output.ItemOutcome{ID: id, Fields: result(nil), Error: assets.ItemError(there.Failed[id])}
		default:
			items[i] = notFound(id, loc.At.ResourceType, loc.At.Type)
			missing = append(missing, id)
		}
	}
	lk, err := settle(ctx, loc, items, missing)
	if err != nil {
		return output.Result{}, assets.Cancelled(rc, EventCancelled, 0, len(ids))
	}
	if lk.Stop != nil {
		return output.Result{}, lk.Stop
	}
	if e := assets.NetworkFailure(lk); e != nil {
		return unreachable(e), nil
	}
	res := o.result(items, action{act.command, act.would, act.would, "Would " + act.command, act.prep}, tag, loc.At.ResourceType, lk, true)
	res.DryRun = true
	return res, nil
}

// notFound is the failed item of an ID with no rt asset of delivery type typ.
func notFound(id, rt, typ string) output.ItemOutcome {
	return output.ItemOutcome{ID: id, Fields: result(nil), Error: &output.ItemError{
		Code:    string(clierr.NotFound),
		Message: fmt.Sprintf("No %s asset with delivery type %s has this public ID.", rt, typ),
	}}
}

// settle looks missing (the IDs not found where the tag call looked, each a failed item of
// items) up elsewhere (Locator.Elsewhere) and changes their items in place: an ID found
// elsewhere fails with NOT_FOUND naming where it is and the flags; an ID whose lookup did not
// complete fails with the failed listing's code, or NOT_FOUND saying it was not checked. The
// error is returned only when the run was interrupted; items keep what was settled before.
func settle(ctx context.Context, loc assets.Locator, items []output.ItemOutcome, missing []string) (assets.Lookup, error) {
	if len(missing) == 0 {
		return assets.Lookup{}, nil
	}
	lk, err := loc.Elsewhere(ctx, missing)
	if err != nil {
		return assets.Lookup{}, err
	}
	want := make(map[string]bool, len(missing))
	for _, id := range missing {
		want[id] = true
	}
	for i, it := range items {
		if !want[it.ID] || it.OK {
			continue
		}
		if p, ok := lk.Found[it.ID]; ok {
			items[i].Error = &output.ItemError{Code: string(clierr.NotFound), Message: assets.ElsewhereMessage(it.ID, loc.At, p)}
		} else if !lk.Resolved(it.ID) {
			items[i].Error = lk.NotResolvedItem(it.ID, loc.At)
		}
	}
	return lk, nil
}

// result builds the run's result from the items and the lookup elsewhere (lk): a tip per place
// IDs were found at, the warning about unchecked IDs, and, when --resource-type image was given
// (nothing looked up), the general tip about video and raw files. A dry run (dry) gets no retry
// tip: nothing was sent to retry.
func (o *Options) result(items []output.ItemOutcome, act action, tag, rt string, lk assets.Lookup, dry bool) output.Result {
	res := output.Batch(items...)
	failed, notFound := 0, 0
	for _, it := range items {
		if !it.OK {
			failed++
			if it.Error != nil && it.Error.Code == string(clierr.NotFound) {
				notFound++
			}
		}
	}
	ok := len(items) - failed
	if failed == 0 {
		res.Outcome = fmt.Sprintf("%s tag %s %s %s", act.verb, tag, act.prep, assets.Plural(ok, "asset", "assets"))
	} else {
		res.Outcome = fmt.Sprintf("%s tag %s %s %d of %s", act.verb, tag, act.prep, ok, assets.Plural(len(items), "asset", "assets"))
	}
	if failed > 0 {
		res.Outcome += fmt.Sprintf("; %d failed", failed)
		if !dry && lk.AnyRetryable(items) {
			res.Tips = []string{"Run the same command with the failed IDs to retry them; tagging an asset again is safe."}
		}
	}
	if notFound > len(lk.Found) && rt == DefaultResourceType && o.ResourceTypeSet {
		res.Tips = append(res.Tips, "IDs not found may be videos or raw files: pass --resource-type video or raw.")
	}
	res.Tips = append(res.Tips, assets.ElsewhereTips(assets.Place{ResourceType: rt, Type: o.typ()}, lk.Found)...)
	res.Outcome += "."
	return res
}

// typ is the delivery type in use.
func (o *Options) typ() string {
	if o.Type == "" {
		return DefaultType
	}
	return o.Type
}

// result is the item's extra fields: result set to v (nil for a failed item).
func result(v any) []output.Field {
	return []output.Field{{Name: FieldResult, Value: v}}
}

func notAttempted(ids []string, code clierr.Code) []output.ItemOutcome {
	return assets.NotAttempted(ids, code, func(string) []output.Field { return result(nil) })
}

// decodeUpdated reads the public_ids list of a tags answer.
func decodeUpdated(body []byte) (map[string]bool, error) {
	m, err := assets.Decode(body)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	list, _ := m["public_ids"].([]any)
	for _, v := range list {
		if s, ok := v.(string); ok {
			out[s] = true
		}
	}
	return out, nil
}

// ResourceTypes are the values --resource-type takes.
var ResourceTypes = []string{"image", "video", "raw"}

// The actions, the first argument: add, and rm (remove is also accepted).
const (
	ActionAdd = "add"
	ActionRm  = "rm"
)

// Actions returns the actions completion offers, as a new slice.
func Actions() []string { return []string{ActionAdd, ActionRm} }
