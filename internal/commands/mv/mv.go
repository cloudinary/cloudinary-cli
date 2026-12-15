// Package mv is the `cld mv` command, in two forms:
//
//   - `cld mv <public_id> <new_public_id>` renames one asset with the Upload API's rename method,
//     POST /v1_1/<cloud>/<resource_type>/rename, signed: from_public_id, to_public_id, type, and
//     to_type, overwrite and invalidate when asked. --overwrite replaces an asset already at the
//     destination and asks first. Without it the service refuses a destination that exists:
//     observed, HTTP 400 (so code API) with the message "to_public_id <dest>
//     already exists"; an unknown source is HTTP 404. The error is returned with a fix naming
//     --overwrite (a 409, should the service send one, is CONFLICT with the same fix). A failure
//     of the single rename is the command's error (with its own code and fix), not a batch item.
//   - `cld mv <public_id>... | - --folder <folder>` moves assets into an asset folder without
//     changing their public IDs: POST /v1_1/<cloud>/resources/<resource_type>/<type>/<public_id>
//     with {"asset_folder": "<folder>"} (the Admin API's update; observed on a
//     dynamic-folder cloud: 200, and a GET then shows the new asset_folder with the public ID
//     unchanged; an unknown ID is 404), one request per ID. Each ID gets
//     an outcome; a rate limit or rejected credentials stop the run, and Ctrl-C ends it as
//     CANCELLED, as in `cld rm`. On a cloud in fixed folder mode the service rejects asset_folder: that error is
//     each item's.
//
// Both forms return batch outcomes (id, ok, error, result, to) and honour --dry-run.
//
// Arguments: exactly two without --folder; one or more IDs, or - alone, with it (min 1).
package mv

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/interact"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/shellword"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// Use is the command's usage line.
const Use = "mv <public_id> <new_public_id> | <public_id>... --folder <folder>"

// Short is the command's one-line summary.
const Short = "Rename an asset, or move assets into an asset folder."

// MinArgs is the fewest positional arguments: one ID with --folder. Without --folder exactly two
// are needed, which Run checks.
const MinArgs = 1

// Defaults.
const (
	DefaultResourceType = "image"
	DefaultType         = "upload"
)

// The values of the result field.
const (
	ResultRenamed     = "renamed"
	ResultMoved       = "moved"
	ResultWouldRename = "would rename"
	ResultWouldMove   = "would move"
)

// The fields each item adds to the batch outcome.
const (
	FieldResult = "result"
	FieldTo     = "to"
)

// Progress events: EventMoved after each asset moved to a folder, EventCancelled when Ctrl-C
// ends the run; each with done and total.
const (
	EventMoved     = "mv.moved"
	EventCancelled = "mv.cancelled"
)

// Examples returns example command lines for help, as a new slice.
func Examples() []string {
	return []string{
		"cld mv old/banner new/banner",
		"cld mv draft final --overwrite --yes",
		"cld mv shoe-1 shoe-2 --folder products/shoes",
	}
}

// Long is the command's help text: the two forms, and reading IDs from stdin, which an example
// cannot show.
const Long = "With two public IDs, renames the first to the second; --overwrite replaces an asset already\n" +
	"there (asks first; --yes off a terminal). With --folder, moves every ID given into that asset\n" +
	"folder, keeping its public ID. With - and --folder the IDs are read from stdin, one per line\n" +
	"or NUL-separated, for example from\n" +
	"cld ls --prefix tmp/ -q | cld mv - --folder archive"

// Fields returns the declared field names of each item, in order: id, ok, error, result, to.
func Fields() []string { return append(output.BatchFields(), FieldResult, FieldTo) }

// Options are the command's own flags.
type Options struct {
	// ResourceType is --resource-type: image (the default), video or raw.
	ResourceType string
	// ResourceTypeSet reports whether --resource-type was given. When it was not, an ID not found
	// as an image is looked up under the other resource types, so its error names the type.
	ResourceTypeSet bool
	// Type is --type: the delivery type, upload by default.
	Type string
	// TypeSet reports whether --type was given. When it was not, an ID still not found is looked
	// up under the other delivery types too.
	TypeSet bool
	// ToType is --to-type: the delivery type after a rename.
	ToType string
	// Overwrite is --overwrite: replace an asset at the destination (asks first).
	Overwrite bool
	// Folder is --folder: move the assets into this asset folder.
	Folder string
	// FolderSet reports whether --folder was given.
	FolderSet bool
	// Invalidate is --invalidate: invalidate the CDN copies of a renamed asset.
	Invalidate bool
}

// BindFlags adds the command's flags to fs, bound to o.
func BindFlags(fs *pflag.FlagSet, o *Options) {
	fs.StringVar(&o.ResourceType, "resource-type", DefaultResourceType, "The assets' `type`: image, video or raw")
	assets.NoteGiven(fs, "resource-type", &o.ResourceTypeSet)
	fs.StringVar(&o.Type, "type", DefaultType, "The delivery `type`: upload, private, authenticated...")
	assets.NoteGiven(fs, "type", &o.TypeSet)
	fs.StringVar(&o.ToType, "to-type", "", "Change the delivery `type` when renaming")
	fs.BoolVar(&o.Overwrite, "overwrite", false, "Replace an asset already at the new public ID (asks first; --yes off a terminal)")
	fs.StringVar(&o.Folder, "folder", "", "Move the assets into this asset `folder`, keeping their public IDs")
	assets.NoteGiven(fs, "folder", &o.FolderSet)
	fs.BoolVar(&o.Invalidate, "invalidate", false, "Invalidate the CDN copies of the renamed asset")
}

// Run renames one asset, or moves assets into a folder, and returns one outcome per asset. It
// never writes to a stream. --dry-run sends nothing.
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
	if o.FolderSet || o.Folder != "" {
		return o.toFolder(rc, args, rt, typ)
	}
	return o.rename(rc, args, rt, typ)
}

// rename is the two-argument form.
func (o *Options) rename(rc *runctx.Context, args []string, rt, typ string) (output.Result, error) {
	if len(args) != 2 || args[0] == "" || args[1] == "" || args[0] == "-" || args[1] == "-" {
		return output.Result{}, assets.UsageError("cld mv needs the public ID and the new public ID, or --folder.",
			"Pass two public IDs, for example: cld mv old/banner new/banner; or move assets with --folder <folder>.")
	}
	from, to := args[0], args[1]
	if from == to && (o.ToType == "" || o.ToType == typ) {
		return output.Result{}, assets.UsageError("The new public ID is the same as the old one.",
			"Pass a different new public ID, or --folder <folder> to move the asset without renaming it.")
	}
	creds, err := rc.Credentials()
	if err != nil {
		return output.Result{}, err
	}
	if o.Overwrite {
		ok, err := interact.Confirm(rc, fmt.Sprintf("Replace %s with %s if it exists?", to, from))
		if err != nil {
			return output.Result{}, err
		}
		if !ok {
			res := output.Batch()
			res.Outcome = "Nothing renamed."
			return res, nil
		}
	}
	lookups := !o.ResourceTypeSet || !o.TypeSet
	if rc.Options.DryRun && lookups {
		// A dry run reads where the asset is, as the rename would find it.
		cl, err := rc.Client()
		if err != nil {
			return output.Result{}, err
		}
		if res, done, err := o.dryRename(rc, o.locator(rc.GOOSName(), cl, creds.CloudName, rt, typ), from, to); done || err != nil {
			return res, err
		}
	}
	if rc.Options.DryRun {
		res := output.Batch(item(from, true, ResultWouldRename, to))
		res.DryRun = true
		res.Outcome = fmt.Sprintf("Would rename %s to %s.", from, to)
		return res, nil
	}
	cl, err := rc.Client()
	if err != nil {
		return output.Result{}, err
	}
	body := []transport.Pair{
		{Key: "from_public_id", Value: from},
		{Key: "to_public_id", Value: to},
		{Key: "type", Value: typ},
	}
	if o.ToType != "" {
		body = append(body, transport.Pair{Key: "to_type", Value: o.ToType})
	}
	if o.Overwrite {
		body = append(body, transport.Pair{Key: "overwrite", Value: true})
	}
	if o.Invalidate {
		body = append(body, transport.Pair{Key: "invalidate", Value: true})
	}
	path, err := assets.Path(creds.CloudName, rt, "rename")
	if err != nil {
		return output.Result{}, err
	}
	resp, err := cl.Do(rc.Context(), transport.Request{
		Method:   http.MethodPost,
		Path:     path,
		Body:     body,
		Encoding: transport.EncodingForm,
		Auth:     transport.AuthSigned,
		Write:    true,
	})
	if err != nil {
		var e *clierr.Error
		if errors.As(err, &e) && e.Code == clierr.NotFound && lookups {
			return output.Result{}, o.locator(rc.GOOSName(), cl, creds.CloudName, rt, typ).One(rc.Context(), rc.Warn, from,
				renameError(err, from, to, rt, typ, o.Overwrite), []string{"cld", "mv"}, o.renameFlags(), []string{from, to})
		}
		return output.Result{}, renameError(err, from, to, rt, typ, o.Overwrite)
	}
	m, err := assets.Decode(resp.Body)
	if err != nil {
		return output.Result{}, err
	}
	newID := to
	if s, ok := m[assets.FieldPublicID].(string); ok && s != "" {
		newID = s
	}
	res := output.Batch(item(from, true, ResultRenamed, newID))
	res.Outcome = fmt.Sprintf("Renamed %s to %s.", from, newID)
	words := []string{"cld", "get", newID}
	if rt != DefaultResourceType {
		words = append(words, "--resource-type", rt)
	}
	if t := o.ToType; t != "" && t != DefaultType {
		words = append(words, "--type", t)
	} else if t == "" && typ != DefaultType {
		words = append(words, "--type", typ)
	}
	// No next action when the public ID cannot be written safely in a command (shellword).
	if line, ok := shellword.Line(rc.GOOSName(), words...); ok {
		res.NextActions = []output.NextAction{{Command: line, Kind: output.ActionRun,
			Description: "Show the renamed asset."}}
	}
	return res, nil
}

// locator is the lookup elsewhere for this run, whose commands are printed for goos.
func (o *Options) locator(goos string, cl *transport.Client, cloud, rt, typ string) assets.Locator {
	return assets.Locator{Client: cl, Cloud: cloud, At: assets.Place{ResourceType: rt, Type: typ},
		ResourceTypeSet: o.ResourceTypeSet, TypeSet: o.TypeSet, GOOS: goos}
}

// renameFlags are the rename's flags other than --resource-type and --type, for a fix that
// repeats the command.
func (o *Options) renameFlags() []string {
	var words []string
	if o.ToType != "" {
		words = append(words, "--to-type", o.ToType)
	}
	if o.Overwrite {
		words = append(words, "--overwrite")
	}
	if o.Invalidate {
		words = append(words, "--invalidate")
	}
	return words
}

// dryRename reads, for a dry run, whether from exists where the rename looks, and else where it
// exists: it returns an error the rename would give, the plan with a warning when the service
// cannot be reached (a zero result and no error when from is there: the caller reports the plan).
func (o *Options) dryRename(rc *runctx.Context, loc assets.Locator, from, to string) (output.Result, bool, error) {
	ctx := rc.Context()
	unreachable := func(e *clierr.Error) output.Result {
		res := output.Batch(item(from, true, ResultWouldRename, to))
		res.DryRun = true
		res.Outcome = fmt.Sprintf("Would rename %s to %s.", from, to)
		res.Warnings = []string{assets.UnreachableWarning(e)}
		return res
	}
	there, err := loc.AtPlace(ctx, []string{from})
	switch {
	case err != nil:
		return output.Result{}, true, err
	case there.Stop != nil:
		return output.Result{}, true, there.Stop
	case assets.NetworkFailure(there) != nil:
		return unreachable(assets.NetworkFailure(there)), true, nil
	case there.Failed[from] != nil:
		return output.Result{}, true, there.Failed[from]
	}
	if _, ok := there.Found[from]; ok {
		return output.Result{}, false, nil
	}
	lk, err := loc.Elsewhere(ctx, []string{from})
	switch {
	case err != nil:
		return output.Result{}, true, err
	case lk.Stop != nil:
		return output.Result{}, true, lk.Stop
	case assets.NetworkFailure(lk) != nil:
		return unreachable(assets.NetworkFailure(lk)), true, nil
	}
	notFound := renameError(clierr.New(clierr.NotFound, ""), from, to, loc.At.ResourceType, loc.At.Type, o.Overwrite)
	if p, ok := lk.Found[from]; ok {
		return output.Result{}, true, assets.ElsewhereError(loc.GOOS, from, loc.At, p, []string{"cld", "mv"}, o.renameFlags(), []string{from, to})
	}
	if e := lk.Failed[from]; e != nil {
		rc.Warn(assets.LookupWarning(from, e))
	} else if e, ok := notFound.(*clierr.Error); ok {
		e.Fix = loc.SearchedFix() // looked for everywhere the flags leave open
	}
	return output.Result{}, true, notFound
}

// renameError gives a refused rename its message and fix; the code stays what the status maps
// to. A destination that exists is HTTP 400 (live), which cannot be told apart from another 400
// without reading the server's text, so a 400's fix names --overwrite conditionally and the
// server's message is kept; a 409 is CONFLICT with the plain fix; a 404 is the source missing.
func renameError(err error, from, to, rt, typ string, overwrite bool) error {
	var e *clierr.Error
	if !errors.As(err, &e) {
		return err
	}
	switch {
	case e.Code == clierr.Conflict && !overwrite:
		e.Message = withServerMessage(fmt.Sprintf("An asset %s already exists.", to), e.APIMessage)
		e.Fix = fmt.Sprintf("Pass --overwrite to replace %s, or choose another public ID.", to)
	case e.HTTPStatus == http.StatusBadRequest && !overwrite:
		e.Message = withServerMessage(fmt.Sprintf("The service refused to rename %s to %s (HTTP 400).", from, to), e.APIMessage)
		e.Fix = fmt.Sprintf("If %s already exists, pass --overwrite to replace it, or choose another public ID; otherwise correct what the server message names.", to)
	case e.Code == clierr.NotFound:
		e.Message = fmt.Sprintf("No %s asset %s with delivery type %s.", rt, from, typ)
		e.Fix = "Check the public ID, resource type and delivery type; list what exists with: cld ls"
	}
	return e
}

// withServerMessage is msg followed by the server's message, flattened to one line, as the
// request runtime formats an error's message ("...: <server message>."); msg alone when there is
// none.
func withServerMessage(msg, server string) string {
	server = strings.Join(strings.Fields(server), " ")
	if server == "" {
		return msg
	}
	return clierr.Sentence(strings.TrimSuffix(msg, ".") + ": " + server)
}

// toFolder is the --folder form.
func (o *Options) toFolder(rc *runctx.Context, args []string, rt, typ string) (output.Result, error) {
	folder := strings.Trim(o.Folder, "/")
	switch {
	case o.Folder == "":
		return output.Result{}, assets.UsageError("--folder is empty.",
			"Pass a folder name, for example --folder products, or --folder / for the root folder.")
	case o.Overwrite || o.ToType != "" || o.Invalidate:
		return output.Result{}, assets.UsageError("--overwrite, --to-type and --invalidate apply to a rename, not to --folder.",
			"Drop them, or rename one asset with: cld mv <public_id> <new_public_id>")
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
	// The resource and delivery types go into each address: refused before anything, in a dry
	// run too (a public ID with a "." or ".." part fails its own item).
	if err := assets.CheckType("--type", typ); err != nil {
		return output.Result{}, err
	}
	if _, err := assets.Path(creds.CloudName, "resources", rt, typ); err != nil {
		return output.Result{}, err
	}
	where := folder
	if where == "" {
		where = "the root folder"
	}
	if rc.Options.DryRun {
		items := make([]output.ItemOutcome, len(ids))
		var valid []string
		for i, id := range ids {
			items[i] = item(id, true, ResultWouldMove, folder)
			if _, err := assets.ResourcePath(creds.CloudName, rt, typ, id); err != nil {
				items[i] = item(id, false, nil, folder)
				items[i].Error = assets.ItemError(err)
			} else {
				valid = append(valid, id)
			}
		}
		plan := slices.Clone(items) // the plan before any lookup
		lk := assets.Lookup{}
		if (!o.ResourceTypeSet || !o.TypeSet) && len(valid) > 0 {
			// A dry run reads which assets exist, as the moves would find them.
			cl, err := rc.Client()
			if err != nil {
				return output.Result{}, err
			}
			ctx := rc.Context()
			loc := o.locator(rc.GOOSName(), cl, creds.CloudName, rt, typ)
			unreachable := func(e *clierr.Error) output.Result {
				res := o.folderResult(plan, where, folder, assets.Place{}, assets.Lookup{}, true)
				res.Warnings = []string{assets.UnreachableWarning(e)}
				return res
			}
			there, err := loc.AtPlace(ctx, valid)
			if err != nil {
				return output.Result{}, assets.Cancelled(rc, EventCancelled, 0, len(ids))
			}
			if there.Stop != nil {
				return output.Result{}, there.Stop
			}
			if e := assets.NetworkFailure(there); e != nil {
				return unreachable(e), nil
			}
			var missing []string
			for i, it := range items {
				if _, ok := there.Found[it.ID]; !it.OK || ok {
					continue
				}
				items[i] = item(it.ID, false, nil, folder)
				if e := there.Failed[it.ID]; e != nil {
					items[i].Error = assets.ItemError(e)
					continue
				}
				items[i].Error = notFoundItem(rt, typ)
				missing = append(missing, it.ID)
			}
			if lk, err = settle(ctx, loc, items, missing); err != nil {
				return output.Result{}, assets.Cancelled(rc, EventCancelled, 0, len(ids))
			}
			if lk.Stop != nil {
				return output.Result{}, lk.Stop
			}
			if e := assets.NetworkFailure(lk); e != nil {
				return unreachable(e), nil
			}
		}
		res := o.folderResult(items, where, folder, assets.Place{ResourceType: rt, Type: typ}, lk, true)
		return res, nil
	}
	cl, err := rc.Client()
	if err != nil {
		return output.Result{}, err
	}
	ctx := rc.Context()
	items := make([]output.ItemOutcome, 0, len(ids))
	var missing []string // IDs the service answered 404 for: no such asset of type rt
	var stop *clierr.Error
	for i, id := range ids {
		if ctx.Err() != nil {
			return output.Result{}, assets.Cancelled(rc, EventCancelled, i, len(ids))
		}
		path, err := assets.ResourcePath(creds.CloudName, rt, typ, id)
		var resp transport.Response
		if err == nil {
			resp, err = cl.Do(ctx, transport.Request{
				Method:   http.MethodPost,
				Path:     path,
				Body:     []transport.Pair{{Key: "asset_folder", Value: folder}},
				Encoding: transport.EncodingJSON,
				Auth:     transport.AuthBasic,
				Write:    true,
			})
		}
		if err == nil {
			err = checkMoved(resp.Body, folder)
		}
		if err == nil {
			items = append(items, item(id, true, ResultMoved, folder))
			rc.Progress(EventMoved, output.Field{Name: "done", Value: len(items)}, output.Field{Name: "total", Value: len(ids)})
			continue
		}
		if assets.Interrupted(ctx, err) {
			return output.Result{}, assets.Cancelled(rc, EventCancelled, i, len(ids))
		}
		failed := item(id, false, nil, folder)
		failed.Error = assets.ItemError(err)
		if e := (*clierr.Error)(nil); errors.As(err, &e) && e.HTTPStatus == http.StatusNotFound {
			failed.Error = notFoundItem(rt, typ) // worded as a dry run words it
			missing = append(missing, id)
		}
		items = append(items, failed)
		// A rate limit or rejected credentials stop the run: the IDs not sent are listed as not
		// attempted, and the run fails with that error (Result.Stop).
		if e, ok := assets.Stop(err); ok {
			stop = e
			items = append(items, notAttempted(ids[i+1:], e.Code, folder)...)
			break
		}
	}
	lk := assets.Lookup{}
	if (!o.ResourceTypeSet || !o.TypeSet) && stop == nil {
		if lk, err = settle(ctx, o.locator(rc.GOOSName(), cl, creds.CloudName, rt, typ), items, missing); err != nil {
			return output.Result{}, assets.Cancelled(rc, EventCancelled, len(items), len(ids))
		}
		stop = lk.Stop // a rate limit or rejected credentials on the lookup stops the run too
	}
	res := o.folderResult(items, where, folder, assets.Place{ResourceType: rt, Type: typ}, lk, false)
	res.Stop = stop
	return res, nil
}

// notFoundItem is the error of an ID with no rt asset of delivery type typ, in a real run (after
// a 404) and in a dry run alike.
func notFoundItem(rt, typ string) *output.ItemError {
	return &output.ItemError{Code: string(clierr.NotFound),
		Message: fmt.Sprintf("No %s asset with delivery type %s has this public ID.", rt, typ)}
}

// folderResult is the result of the --folder form: the outcome sentence ("Moved ..." or, for a
// dry run, "Would move ..."), the retry tip, a tip per resource type some IDs exist as
// (lk.Found, relative to at), the warning about IDs not checked, and the path-prefix tip
// (prefixTip).
func (o *Options) folderResult(items []output.ItemOutcome, where, folder string, at assets.Place, lk assets.Lookup, dry bool) output.Result {
	res := output.Batch(items...)
	res.DryRun = dry
	verb := "Moved"
	if dry {
		verb = "Would move"
	}
	nFailed := 0
	var moved []string
	for _, it := range items {
		if !it.OK {
			nFailed++
			continue
		}
		moved = append(moved, it.ID)
	}
	if nFailed == 0 {
		res.Outcome = fmt.Sprintf("%s %s to %s.", verb, assets.Plural(len(items), "asset", "assets"), where)
	} else {
		res.Outcome = fmt.Sprintf("%s %d of %s to %s; %d failed.", verb, len(items)-nFailed,
			assets.Plural(len(items), "asset", "assets"), where, nFailed)
		if !dry && lk.AnyRetryable(items) {
			res.Tips = []string{"Run the same command with the failed IDs to retry them; moving an asset again is safe."}
		}
	}
	res.Tips = append(res.Tips, assets.ElsewhereTips(at, lk.Found)...)
	if tip := prefixTip(moved, folder, dry); tip != "" {
		res.Tips = append(res.Tips, tip)
	}
	return res
}

// prefixTip says, once, that moving changed only the asset folder when a moved public ID has a
// folder-like prefix (the part before its last "/") that differs from the new asset folder:
// "" when none has. In a dry run (dry) it says what the move would do, never that it is done.
func prefixTip(moved []string, folder string, dry bool) string {
	for _, id := range moved {
		i := strings.LastIndexByte(id, '/')
		if i <= 0 || id[:i] == folder {
			continue
		}
		is, still := "is now", "still starts"
		if dry {
			is, still = "would be", "would still start"
		}
		return fmt.Sprintf("Public IDs keep their path: %s %s in asset folder %s, but its public ID %s with %s/. "+
			"To change a public ID, rename it: cld mv <public_id> <new_public_id>", id, is, orRoot(folder), still, id[:i])
	}
	return ""
}

// orRoot is folder, or "/" for the root folder.
func orRoot(folder string) string {
	if folder == "" {
		return "/"
	}
	return folder
}

// settle looks missing (IDs not found where the move looked, each a failed item of items) up
// elsewhere (Locator.Elsewhere) and changes their items in place: an ID found elsewhere fails
// with NOT_FOUND naming where it is and the flags; an ID whose lookup did not complete fails
// with the failed listing's code, or NOT_FOUND saying it was not checked. The error is returned
// only when the run was interrupted; items keep what was settled before.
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

// checkMoved reads the answer to an asset folder update: it must be a JSON object (a proxy's
// HTML page answered with 200 is not a move), and when it names the asset folder, that must be
// folder. Either failure is an API error for the item.
func checkMoved(body []byte, folder string) error {
	m, err := assets.Decode(body)
	if err != nil {
		return err
	}
	if v, ok := m["asset_folder"]; ok {
		if got, _ := v.(string); strings.Trim(got, "/") != folder {
			e := clierr.New(clierr.API, fmt.Sprintf("The service answered with asset folder %q, not %q.", fmt.Sprint(v), folder))
			e.Fix = "Check the asset with: cld get <public_id>, then run the same command again."
			return e
		}
	}
	return nil
}

// item is one outcome with result and to.
func item(id string, ok bool, result any, to string) output.ItemOutcome {
	return output.ItemOutcome{ID: id, OK: ok, Fields: []output.Field{
		{Name: FieldResult, Value: result}, {Name: FieldTo, Value: to},
	}}
}

func notAttempted(ids []string, code clierr.Code, folder string) []output.ItemOutcome {
	return assets.NotAttempted(ids, code, func(string) []output.Field {
		return []output.Field{{Name: FieldResult, Value: nil}, {Name: FieldTo, Value: folder}}
	})
}

// ResourceTypes are the values --resource-type takes.
var ResourceTypes = []string{"image", "video", "raw"}
