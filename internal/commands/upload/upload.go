// Package upload is the `cld upload <path>...` command: it uploads local files, the files in
// local folders, and remote sources, one signed upload each, through internal/core/upload.
//
// Defaults make a re-run safe: use_filename=true, unique_filename=false and overwrite=false
// (overwrite=true with --overwrite, which asks first). The service then answers a file already
// there with "existing": true, reported as unchanged.
//
// What the service does was observed against a product environment in dynamic
// folder mode (GET /config?settings=true: settings.folder_mode "dynamic"):
//
//   - folder=F alone gives public_id "F/<name>" and asset_folder "F" (and display_name
//     "<name>"), for images and raw files alike; folder=F/sub gives "F/sub/<name>" and
//     asset_folder "F/sub". On a fixed-folder cloud folder=F is the classic parameter that
//     prefixes the public ID and places the asset in F, so --folder sends folder=F alone: the
//     simplest set that does the same on both modes (asset_folder and
//     use_asset_folder_as_public_id_prefix exist only in dynamic mode).
//   - Uploading the same file again with these defaults answered 200 with "existing": true and
//     the first upload's public ID, for an image and a raw file; the first upload answered
//     "existing": false. A raw file keeps its extension in the public ID ("note.txt").
//
// Arguments: one or more paths or remote sources (min 1, no max).
package upload

import (
	"context"
	"crypto/md5" //nolint:gosec // MD5 is the service's etag, not a security use
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/interact"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications/wait"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/shellword"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
	engine "github.com/cloudinary/cloudinary-cli/v2/internal/core/upload"
)

// Use is the command's usage line.
const Use = "upload <path>..."

// Short is the command's one-line summary.
const Short = "Upload files, folders or remote files; re-running skips what is already there."

// Long is the command's help text.
const Long = "A word after the first of the form key=value is the old CLI's form: the line runs as\n" +
	"cld uploader upload. To upload a file whose name looks like key=value, write it as ./name.\n" +
	"Eager (pre-generated) transformations: --param 'eager=<tx1>|<tx2>'; a delivery URL uses one\n" +
	"only when its transformation is exactly one of them.\n" +
	WaitHelp

// WaitHelp is the part of the help on --wait, shared with cld learn.
const WaitHelp = "--wait returns the finished result of eager or async work. On TIMEOUT the fix is the resume\n" +
	"command, cld notifications receive --batch-id <id> --ack, or its --follow form when what was\n" +
	"read is still hidden; notifications are kept 24 hours.\n" +
	"--wait reads its own batch ID, never a named channel (readers of one channel compete).\n" +
	"Only what is in the result is acknowledged, once written; the resume command reads the rest.\n" +
	"A wait that did not finish or failed acknowledges only with --json or --ndjson and no --fields\n" +
	"or --jq, which print all of it; in any other output it acknowledges nothing.\n" +
	"With --wait, --timeout bounds the whole command: files not sent by then are not sent."

// MinArgs is the fewest positional arguments: one path or remote source. There is no maximum.
const MinArgs = 1

// The USAGE error for the old CLI's `cld upload <file> key=value` form: a positional argument
// after the first that holds "=" and is not an existing path or a remote source.
const (
	OldParamsMessage = "Old-style key=value parameters are not supported by cld upload yet."
	OldParamsFix     = "Pass --param key=value, or use: cld uploader upload <file> key=value"
)

// Defaults.
const (
	DefaultResourceType       = "auto"
	DefaultPartSize     int64 = engine.DefaultPartSize
)

// Event names this command reports through rc.Progress, besides the engine's (upload.part,
// upload.retry, upload.resumed, upload.restart, upload.warning).
const (
	// EventFileDone follows each file the service accepted: file, public_id, existing.
	EventFileDone = "upload.done"
	// EventCancelled is reported when Ctrl-C ends the run: done and total files.
	EventCancelled = "upload.cancelled"
)

// Examples returns example command lines for help, as a new slice.
func Examples() []string {
	return []string{
		"cld upload photo.jpg",
		"cld upload ./images --folder products -t sale -t summer",
		"cld upload https://example.com/logo.png --public-id brand/logo",
		"cld upload video.mp4 --resource-type video --dry-run",
		"cld upload photo.jpg --param context=alt=shoe",
		"cld upload photo.jpg --param eager=c_fill,w_400 --param eager_async=true --wait --dry-run",
	}
}

// The fields upload adds to the asset record.
const (
	// FieldAccessControl is the service's access_control of the asset (null when it has none).
	FieldAccessControl = "access_control"
	FieldExisting      = "existing"
	FieldFile          = "file"
)

// Fields returns the declared field names, in order: the asset record's, then access_control,
// existing and file, then the fields --wait adds (WaitFields). Both result shapes carry every
// one of them but the --wait fields, which only a run with --wait has: the list of records when
// every file succeeded, and the batch outcomes (id, ok, error, then these) when any failed, so
// --fields with any declared name works whatever the outcome. id, ok and error are not
// declared, since a run where everything succeeded has no such fields.
func Fields() []string {
	return append(RecordFields(), WaitFields()...)
}

// RecordFields are the fields of every record, with or without --wait: Fields without the
// fields --wait adds.
func RecordFields() []string {
	return append(assets.Fields(), FieldAccessControl, FieldExisting, FieldFile)
}

// DefaultFields returns the columns of the default table, in order; batch outcomes keep id, ok
// and error before them. --fields shows the others, --json all.
func DefaultFields() []string {
	return []string{assets.FieldPublicID, assets.FieldFormat, assets.FieldBytes, assets.FieldWidth, assets.FieldHeight, FieldExisting}
}

// Options are the command's own flags.
type Options struct {
	// Folder is --folder: upload into this folder; public IDs start with "<folder>/".
	Folder string
	// Tags is -t, --tag: tags to add, repeatable and comma-separated.
	Tags []string
	// PublicID is --public-id: the public ID, for exactly one file.
	PublicID string
	// Overwrite is --overwrite: replace an asset with the same public ID (asks first).
	Overwrite bool
	// Preset is --preset: the upload preset.
	Preset string
	// ResourceType is --resource-type: auto (the default), image, video or raw.
	ResourceType string
	// Type is --type: the delivery type, upload, private or authenticated.
	Type string
	// Params is --param key=value, repeatable: any other upload parameter, sent as given.
	Params []string
	// PartSize is --part-size: bytes per part for a file sent in parts; at least 5242880.
	PartSize int64
	// IncludeHidden is --include-hidden: also upload hidden files and folders inside folders.
	IncludeHidden bool
	// Wait is --wait: wait for the work the upload leaves running in the background, by
	// reading its polling notifications.
	Wait bool
	// NoVerify is --no-verify: do not check the notifications' signatures; needs --wait.
	NoVerify bool

	// StateDir is where interrupted uploads are saved for resuming; not a flag. "" uses
	// <user cache directory>/cld/uploads (runctx.Context.CacheDir); when there is none, nothing
	// is saved.
	StateDir string

	// threshold replaces the size above which a file goes in parts; tests use it.
	threshold int64
	// advisoryTimeout replaces AdvisoryTimeout; tests use it.
	advisoryTimeout time.Duration
	// preset is what a dry run read of --preset found; nil when there was no read.
	preset *presetInfo
	// batchRand replaces crypto/rand for the batch IDs --wait makes; tests use it.
	batchRand io.Reader
	// firstTurn, set by tests only, is called just before the first turn of the file at index file
	// is reserved for shared reads, with the number of waits started by then (waitAll).
	firstTurn func(file, started int)
	// sendBy, when set, is the deadline of --wait with --timeout, which bounds the whole command:
	// every request of the uploads ends by it. now is the run's clock.
	sendBy time.Time
	now    func() time.Time
}

// AdvisoryTimeout bounds the metadata read before a large upload: it only saves sending bytes
// the service already has, so it never waits long.
const AdvisoryTimeout = 15 * time.Second

// readTimeout is the advisory read's limit. Under --wait with --timeout the client's deadline
// (sendBy) also ends it, as every request of the uploads.
func (o *Options) readTimeout() time.Duration {
	if o.advisoryTimeout > 0 {
		return o.advisoryTimeout
	}
	return AdvisoryTimeout
}

// timeLeft is the time left before sendBy, and whether there is such a deadline.
func (o *Options) timeLeft() (time.Duration, bool) {
	if o.sendBy.IsZero() || o.now == nil {
		return 0, false
	}
	return o.sendBy.Sub(o.now()), true
}

// BindFlags adds the command's flags to fs, bound to o.
func BindFlags(fs *pflag.FlagSet, o *Options) {
	fs.StringVar(&o.Folder, "folder", "", "Upload into this `folder`; public IDs start with folder/")
	fs.StringSliceVarP(&o.Tags, "tag", "t", nil, "Add this `tag`; repeat or separate with commas")
	fs.StringVar(&o.PublicID, "public-id", "", "Use this public `ID` (one file only)")
	fs.BoolVar(&o.Overwrite, "overwrite", false, "Replace assets that have the same public ID (asks first; --yes off a terminal)")
	fs.StringVar(&o.Preset, "preset", "", "Use this upload `preset`")
	fs.StringVar(&o.ResourceType, "resource-type", DefaultResourceType, "Asset `type`: auto, image, video or raw")
	fs.StringVar(&o.Type, "type", "", "Delivery `type`: upload, private or authenticated")
	fs.StringArrayVar(&o.Params, "param", nil, "Send another upload parameter as `key=value`; repeatable")
	fs.Int64Var(&o.PartSize, "part-size", DefaultPartSize, "`Bytes` per part for files over 20 MB; at least 5242880")
	fs.BoolVar(&o.IncludeHidden, "include-hidden", false, "Also upload hidden files and folders found in folders")
	fs.BoolVar(&o.Wait, "wait", false, "Wait for background work (eager, async) and return the finished result")
	fs.BoolVar(&o.NoVerify, "no-verify", false, "With --wait: do not check the notifications' signatures")
}

// item is one thing to upload.
type item struct {
	source string // the local path or remote address
	remote bool
	folder string // the folder to send; "" sends none
	// batchID is the batch ID sent with --wait; "" without --wait.
	batchID string
}

// param is one --param.
type param struct{ key, value string }

// Parameters --param may not set: cld sets them itself, or a flag sets them.
var (
	reservedParams = map[string]string{
		"file": "", "api_key": "", "signature": "", "timestamp": "", "resource_type": "--resource-type",
		"folder": "--folder", "tags": "--tag", "public_id": "--public-id", "upload_preset": "--preset",
		"type": "--type", "overwrite": "--overwrite",
	}
	remotePrefixes = []string{"http://", "https://", "s3://", "gs://", "ftp://", "data:"}
)

// Run uploads every file named by args and returns one asset record per file, or, when any
// file failed, every file's outcome (exit PARTIAL). A rate limit, rejected credentials or a
// failure of cld itself stop the run: every file's outcome so far, the rest "Not attempted.",
// and Result.Stop set to that error, which the run then fails with. It never writes to a stream:
// progress goes through rc.Progress. A cancelled run stops before the next file or part, reports
// upload.cancelled and returns CANCELLED saying how far it got; the interrupted file's session is
// kept so running the same command continues it. --dry-run sends no write and returns the
// planned records; with --preset it reads the preset (and, when the preset names the asset, the
// folder mode) to plan them.
func (o *Options) Run(rc *runctx.Context, args []string) (output.Result, error) {
	params, err := o.check(args)
	if err != nil {
		return output.Result{}, err
	}
	if err := o.checkWaitFields(rc); err != nil {
		return output.Result{}, err
	}
	items, err := o.collect(args)
	if err != nil {
		return output.Result{}, err
	}
	if o.PublicID != "" && len(items) != 1 {
		return output.Result{}, assets.UsageError(
			fmt.Sprintf("--public-id names one asset, but there are %d files to upload.", len(items)),
			"Upload one file with --public-id, or drop --public-id to name each asset after its file.")
	}
	// Two files planned to one public ID would each land on the same asset: the later one
	// replaces the earlier (or, with overwrite off, is reported unchanged and never stored).
	// Refused before anything is asked, read or sent, dry run included, with the error sync
	// --push and upload_dir give.
	if e := o.collisions(items, params); e != nil {
		return output.Result{}, e
	}
	if o.Wait {
		if err := o.assignBatchIDs(items, params); err != nil {
			return output.Result{}, err
		}
	}
	if o.Overwrite {
		ok, err := interact.Confirm(rc, fmt.Sprintf(
			"Replace existing assets that have the same public IDs as the %s to upload?", files(len(items))))
		if err != nil {
			return output.Result{}, err
		}
		if !ok {
			res := output.List()
			res.Outcome = "Nothing uploaded."
			return res, nil
		}
	}
	creds, err := rc.Credentials()
	if err != nil {
		return output.Result{}, err
	}
	// The cloud name goes into every upload's address: refused once, before any item.
	if err := transport.CheckPathValueFor("The cloud name", creds.CloudName); err != nil {
		return output.Result{}, err
	}
	cl, err := rc.Client()
	if err != nil {
		return output.Result{}, err
	}
	if !rc.Options.TimeoutSet {
		cl.DefaultTimeout = 0 // an upload can take as long as it needs
	}
	eopt := engine.Options{
		ResourceType: o.resourceType(),
		PartSize:     o.PartSize,
		Threshold:    o.threshold,
		StateDir:     o.stateDir(rc),
		Progress:     assets.Progress(rc),
	}

	ctx := rc.Context()
	now, _ := clock(rc)
	start := now()
	var firstResponse time.Time
	o.sendBy, o.now = time.Time{}, now
	if o.Wait && rc.Options.TimeoutSet && !rc.Options.DryRun {
		// --timeout bounds the whole command, the uploads included.
		o.sendBy = wait.Deadline(start, time.Time{}, rc.Options.Timeout, true)
	}
	o.preset = nil
	if rc.Options.DryRun && o.Preset != "" {
		limit := o.readTimeout()
		if rc.Options.TimeoutSet && rc.Options.Timeout > 0 && rc.Options.Timeout < limit {
			limit = rc.Options.Timeout
		}
		o.preset = o.readPreset(ctx, cl, creds.CloudName, limit)
	}
	outcomes := make([]outcome, 0, len(items))
	var stop *clierr.Error
	unsent := 0
	// Every request of the uploads (each part of a file sent in parts, and each resend) ends by
	// the deadline, the time left to it as its limit; none is sent once it has passed.
	cl.Deadline = o.sendBy
	for i, it := range items {
		if ctx.Err() != nil {
			return output.Result{}, assets.Cancelled(rc, EventCancelled, i, len(items))
		}
		if left, ok := o.timeLeft(); ok {
			if left <= 0 {
				// The time limit passed before these files were sent: they are not sent.
				for _, rest := range items[i:] {
					outcomes = append(outcomes, notSent(o.record(nil, rest), rest, rc.Options.Timeout))
				}
				unsent = len(items) - i
				break
			}
		}
		oc := o.uploadOne(ctx, cl, creds.CloudName, it, params, eopt, rc.Options.DryRun)
		if oc.err != nil && o.Wait && !o.sendBy.IsZero() && isCode(oc.err, clierr.Timeout) {
			unanswered(&oc, rc.Options.Timeout)
		}
		if oc.err != nil {
			if assets.Interrupted(ctx, oc.err) {
				return output.Result{}, assets.Cancelled(rc, EventCancelled, i, len(items))
			}
			// A rate limit, rejected credentials or a failure of cld itself stop the run: the
			// files not sent are listed as not attempted, and the run fails with that error.
			if e, ok := stopError(oc.err); ok {
				stop = e
				outcomes = append(outcomes, oc)
				for _, rest := range items[i+1:] {
					outcomes = append(outcomes, outcome{item: rest, record: o.record(nil, rest),
						err: clierr.New(e.Code, assets.NotAttemptedMessage), notAttempted: true})
				}
				break
			}
		} else if !oc.dryRun {
			if firstResponse.IsZero() {
				firstResponse = now()
			}
			rc.Progress(EventFileDone,
				output.Field{Name: "file", Value: it.source},
				output.Field{Name: "public_id", Value: oc.record.ID()},
				output.Field{Name: "existing", Value: oc.existing})
		}
		outcomes = append(outcomes, oc)
	}
	cl.Deadline = time.Time{}
	var waited *waitRun
	switch {
	case !o.Wait || rc.Options.DryRun:
	case stop != nil:
		stoppedWait(outcomes)
	default:
		// The time limit counts from the start of the command when --timeout is given (it
		// bounds the whole command), else from the first response.
		deadline := wait.Deadline(start, firstResponse, rc.Options.Timeout, rc.Options.TimeoutSet)
		nc := &notifications.Client{Transport: cl, Cloud: creds.CloudName, APIKey: creds.APIKey,
			Secret: creds.APISecret, NoVerify: o.NoVerify, Sleep: rc.Sleep}
		if waited, err = o.waitAll(rc, nc, outcomes, deadline); err != nil {
			return output.Result{}, err
		}
	}
	res := o.result(rc.GOOSName(), creds.CloudName, outcomes, rc.Options.DryRun)
	if waited != nil {
		waited.finish(rc, &res)
	}
	if n := countUnanswered(outcomes); (unsent > 0 || n > 0) && stop == nil {
		firstID, firstFile := "", ""
		for _, oc := range outcomes {
			if oc.unanswered {
				firstID, firstFile = oc.item.batchID, oc.item.source
				break
			}
		}
		res.Stop = sendStop(res.Stop, unsent, n, len(items), rc.Options.Timeout, firstID, firstFile)
		for _, oc := range outcomes {
			if oc.unanswered {
				res.NextActions = append(res.NextActions, wait.ResumeAction(oc.item.batchID,
					"If the upload of "+oc.item.source+" was accepted, read and acknowledge its notifications."))
			}
		}
	}
	var plans []presetPlan
	for _, oc := range outcomes {
		if oc.warning != "" {
			res.Warnings = append(res.Warnings, oc.warning)
		}
		for _, n := range oc.notes {
			if !slices.Contains(res.Warnings, n) {
				res.Warnings = append(res.Warnings, n)
			}
		}
		if oc.preset != nil {
			plans = append(plans, *oc.preset)
		}
	}
	if p := o.preset; p != nil {
		switch {
		case p.warning != "":
			res.Warnings = append(res.Warnings, p.warning)
		case p.settings != nil:
			res.Warnings = append(res.Warnings, o.presetWarnings(p, outcomes)...)
			res.FieldTips = append(res.FieldTips, presetTip(p, plans, o.Folder != "" || paramGiven(params, "asset_folder") || paramGiven(params, "folder")))
		}
	}
	var noFolder []string
	for _, oc := range outcomes {
		if oc.noFolder != "" {
			noFolder = append(noFolder, oc.noFolder)
		}
	}
	if len(noFolder) > 0 {
		dir := path.Dir(strings.Trim(noFolder[0], "/"))
		how := "To put an upload in one, set its asset_folder parameter to " + dir + " with --param (it keeps the public ID; " +
			shellword.NotShown + ")."
		if q, ok := shellword.Quote(rc.GOOSName(), dir); ok {
			how = "To put an upload in one, add --param asset_folder=" + q + " (it keeps the public ID)."
		}
		res.Tips = append(res.Tips, assets.NoAssetFolderTip(noFolder, how))
	}
	if stop != nil {
		res.Stop = stop
	}
	if w := assets.UnclaimedWarning(rc, creds); w != "" {
		res.Warnings = append(res.Warnings, w)
	}
	return res, nil
}

// outcome is one file's result.
type outcome struct {
	item     item
	record   output.Record // the asset record with existing and file; planned in a dry run
	existing bool
	dryRun   bool
	err      error
	// notAttempted is set on a file a stopped run never sent.
	notAttempted bool
	// warning is said of the file on the run's summary (a large file not sent because the
	// stored asset's etag is not its MD5 and overwrite is off).
	warning string
	// kept is set for such a file: not uploaded, its public ID holding an asset that may
	// differ. The item stays ok, as the service's "existing" answer to it would be (overwrite
	// off asks to keep what is there), but it is never called unchanged.
	kept bool
	// preset is a dry run's plan with the preset read applied; nil otherwise.
	preset *presetPlan
	// notes are a dry run's warnings on what its row does not reflect; the run says each once.
	notes []string
	// noFolder is the public ID of an upload the answer shows in no asset folder although the
	// ID has a path (assets.NoAssetFolder); "" otherwise.
	noFolder string
	// body is the service's final answer, unchanged; nil when nothing was sent.
	body []byte
	// waitFailed is set when the upload succeeded but its --wait did not finish or failed.
	waitFailed bool
	// unanswered is set when the upload request ran out of the time limit of --timeout under
	// --wait: it may have been accepted (unanswered in wait.go).
	unanswered bool
}

// uploadOne uploads it and builds its record. A local file large enough to go in parts, whose
// public ID is known in advance, is first looked up (storedSame): when the stored asset already
// holds these bytes, nothing is sent and it is reported unchanged, as the service would after
// every part.
func (o *Options) uploadOne(ctx context.Context, cl *transport.Client, cloud string, it item, base []param, eopt engine.Options, dryRun bool) outcome {
	oc := outcome{item: it}
	p := o.params(it, base)
	if it.batchID != "" {
		p = withWait(p, it.batchID)
	}
	var (
		r   engine.Result
		err error
	)
	if !dryRun {
		if m, same := o.storedSame(ctx, cl, cloud, it, p, eopt.Threshold); m != nil {
			// The service keeps a stored asset when overwrite is off and answers "existing",
			// whatever the bytes: reported the same way, without sending them.
			m[FieldExisting] = true
			oc.existing = true
			oc.record = o.record(m, it)
			if !same {
				// The etag is taken to be the MD5 of the stored bytes, which is not confirmed
				// for a file stored in parts: say only that they may differ. Either way nothing
				// is sent: with overwrite off the service would answer "existing".
				oc.kept = true
				oc.warning = it.source + " was not uploaded: the asset stored as " + oc.record.ID() +
					" has an etag that is not this file's MD5, so its content may differ; with overwrite off it was kept. " +
					"Pass --overwrite to replace it."
			}
			return oc
		}
	}
	if dryRun && o.preset != nil && o.preset.missing != nil {
		// The preset does not exist: a real upload of this file would be refused.
		e := *o.preset.missing
		oc.err = &e
		oc.record = o.record(nil, it)
		return oc
	}
	if it.remote {
		r, err = engine.Remote(ctx, cl, it.source, p, eopt)
	} else {
		r, err = engine.File(ctx, cl, it.source, p, eopt)
	}
	if err != nil {
		oc.err = err
		oc.record = o.record(nil, it)
		return oc
	}
	if r.DryRun {
		oc.dryRun = true
		id, note := o.plannedID(it, p)
		random, unmodelled := o.namingParams(it, p)
		if random != "" {
			// The service makes the ID random: the row shows none, as for a source without a name.
			id, note = "", random
		} else if len(unmodelled) > 0 {
			oc.notes = append(oc.notes, UnmodelledParamsNote(unmodelled))
		}
		m := map[string]any{assets.FieldPublicID: id}
		if o.preset != nil && o.preset.settings != nil {
			plan := o.applyPreset(it, p, o.preset)
			oc.preset = &plan
			if plan.idSet {
				m[assets.FieldPublicID] = plan.publicID
			}
			m[assets.FieldAssetFolder] = plan.assetFolder
			m[assets.FieldType] = plan.typ
			m[FieldAccessControl] = plan.accessControl
			m[assets.FieldDisplayName] = plan.displayName
			oc.notes = append(oc.notes, plan.warnings...)
		}
		if note != "" {
			oc.notes = append(oc.notes, note)
		}
		oc.record = o.record(m, it)
		if it.batchID != "" {
			dryRunWait(&oc, p)
		}
		return oc
	}
	m, err := assets.Decode(r.Body)
	if err == nil {
		// The final answer must name the asset: a 2xx without a public ID is not an upload.
		if id, _ := m[assets.FieldPublicID].(string); id == "" {
			e := clierr.New(clierr.API, "The service's answer to the upload has no public_id.")
			e.Fix = "Check the asset with: cld ls, then run the same command again."
			err = e
		}
	}
	if err != nil {
		oc.err = err
		oc.record = o.record(nil, it)
		return oc
	}
	oc.existing, _ = m[FieldExisting].(bool)
	oc.record = o.record(m, it)
	oc.body = r.Body
	if id, ok := assets.NoAssetFolder(m, slices.ContainsFunc(p, func(x transport.Pair) bool { return x.Key == "asset_folder" })); ok {
		oc.noFolder = id
	}
	return oc
}

// storedSame makes one metadata read before a large upload and returns the stored asset under
// the file's public ID, with same true when it already holds the local file's bytes (its etag
// equals the file's MD5, the comparison cld sync makes) and false when its etag differs: with
// overwrite off the service would keep it and answer "existing" after every part. nil (upload
// as usual) when nothing is stored there, the asset has no etag, or the read fails. It reads
// only when all of these hold:
//
//   - a local file larger than threshold (sent in parts): a small file goes in one request, and a
//     read first would double its requests;
//   - overwrite is off (no --overwrite): with --overwrite the user asked to replace whatever is
//     there, so the upload is sent regardless;
//   - the public ID is known in advance: --public-id, or the file's name with use_filename on and
//     unique_filename off (the defaults) and no preset or --param that names the asset
//     (assets.PlanNamed), and no --param whose effect on it the dry run does not know
//     (namingParams).
//
// The read is advisory: any failure (not found, refused, the network) uploads the file.
func (o *Options) storedSame(ctx context.Context, cl *transport.Client, cloud string, it item, p engine.Params, threshold int64) (stored map[string]any, same bool) {
	if it.remote || o.Overwrite {
		return nil, false
	}
	if threshold <= 0 {
		threshold = engine.DefaultThreshold
	}
	info, err := os.Stat(it.source)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= threshold {
		return nil, false
	}
	// Only an ID a dry run would show: none when the service makes it random, or when a --param
	// changes it in a way not checked against the service.
	if random, unmodelled := o.namingParams(it, p); random != "" || len(unmodelled) > 0 {
		return nil, false
	}
	name := filepath.Base(it.source)
	id, rt, typ := assets.PlanNamed(name, o.resourceType(), p)
	if o.PublicID != "" && o.Preset == "" {
		id, _ = o.plannedID(it, p)
		rt, typ = assets.PlannedResourceType(name, o.resourceType()), o.Type
		if typ == "" {
			typ = "upload"
		}
	}
	if id == "" {
		return nil, false
	}
	sum, err := fileMD5(it.source)
	if err != nil {
		return nil, false
	}
	pth, err := assets.ResourcePath(cloud, rt, typ, id)
	if err != nil {
		return nil, false
	}
	// Advisory: sent once (never resent, a rate limit never waited out) and bounded, so it can
	// neither hold up nor fail the upload; any failure uploads the file.
	resp, err := cl.Do(ctx, transport.Request{Method: http.MethodGet, Path: pth, Auth: transport.AuthBasic,
		Once: true, Timeout: o.readTimeout()})
	if err != nil || resp.DryRun {
		return nil, false
	}
	m, err := assets.Decode(resp.Body)
	if err != nil {
		return nil, false
	}
	etag, _ := m["etag"].(string)
	if storedID, _ := m[assets.FieldPublicID].(string); etag == "" || storedID != id {
		return nil, false
	}
	return m, etag == sum
}

// fileMD5 is the lower-case hex MD5 of the file at p: the value the service gives as an etag.
func fileMD5(p string) (string, error) {
	f, err := os.Open(p) //nolint:gosec // the caller names the file to upload
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := md5.New() //nolint:gosec // the service's etag, not a security use
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// record is the asset record for m (nil for none) plus existing and file. existing is the
// server's value as sent, nil when it sent none.
func (o *Options) record(m map[string]any, it item) output.Record {
	rec := assets.Record(m)
	rec.Fields = append(rec.Fields,
		output.Field{Name: FieldAccessControl, Value: m[FieldAccessControl]},
		output.Field{Name: FieldExisting, Value: m[FieldExisting]},
		output.Field{Name: FieldFile, Value: it.source},
	)
	return rec
}

// stopError reports whether err ends the whole run rather than just its file, and the error the
// run then fails with (Result.Stop): the credentials are missing, rejected or not allowed, the
// rate limit was hit (re-running continues where it stopped), or cld itself failed (INTERNAL,
// also any error without a code).
func stopError(err error) (*clierr.Error, bool) {
	var e *clierr.Error
	if !errors.As(err, &e) || e == nil {
		e = clierr.New(clierr.Internal, err.Error())
	}
	return assets.Stop(e, clierr.Internal)
}

// result builds the command's result from every file's outcome.
func (o *Options) result(goos, cloud string, outcomes []outcome, dryRun bool) output.Result {
	failed, unchanged, kept := 0, 0, 0
	for _, oc := range outcomes {
		switch {
		case oc.err != nil:
			failed++
		case oc.kept:
			kept++
		case oc.existing:
			unchanged++
		}
	}
	n := len(outcomes)
	where := " to " + cloud
	if o.Folder != "" {
		where = " to " + o.Folder + " in " + cloud
	}

	if failed > 0 {
		items := make([]output.ItemOutcome, n)
		for i, oc := range outcomes {
			items[i] = output.ItemOutcome{ID: oc.item.source, OK: oc.err == nil, Fields: oc.record.Fields}
			if oc.err != nil {
				items[i].Error = assets.ItemError(oc.err)
				items[i].Error.NotAttempted = oc.notAttempted
			}
		}
		res := output.Batch(items...)
		verb := "Uploaded"
		if dryRun {
			verb = "Would upload"
		}
		res.Outcome = fmt.Sprintf("%s %d of %s%s; %d failed.", verb, n-failed, files(n), where, failed)
		res.DryRun = dryRun
		// A file whose wait did not finish is resumed by reading, not by uploading again.
		var retry []output.ItemOutcome
		for i, oc := range outcomes {
			if !oc.waitFailed {
				retry = append(retry, items[i])
			}
		}
		if !dryRun && output.AnyRetryable(retry) {
			res.Tips = []string{"Run the same command again to retry the failed files; files already uploaded are reported as unchanged."}
		}
		return res
	}

	records := make([]output.Record, n)
	for i, oc := range outcomes {
		records[i] = oc.record
	}
	res := output.List(records...)
	if dryRun {
		dest := " to " + cloud
		if o.Folder != "" {
			dest = " to " + o.Folder
		}
		res.Outcome = fmt.Sprintf("Would upload %s%s.", files(n), dest)
		res.DryRun = true
		return res
	}
	switch {
	case kept > 0:
		res.Outcome = keptOutcome(n-unchanged-kept, unchanged, kept, where)
	case unchanged > 0 && unchanged == n:
		verb := "are"
		if n == 1 {
			verb = "is"
		}
		res.Outcome = fmt.Sprintf("Nothing new to upload: %s %s already in%s, unchanged.", files(n), verb, strings.TrimPrefix(where, " to"))
	case unchanged > 0:
		more := fmt.Sprintf("%d more were", unchanged)
		if unchanged == 1 {
			more = "1 more was"
		}
		res.Outcome = fmt.Sprintf("Uploaded %s%s; %s already there, unchanged.", files(n-unchanged), where, more)
	default:
		res.Outcome = fmt.Sprintf("Uploaded %s%s.", files(n), where)
	}
	// The first file stored (uploaded or already there), never one kept for other content.
	for _, oc := range outcomes {
		if !oc.kept {
			if next, ok := nextURL(goos, oc.record); ok {
				res.NextActions = []output.NextAction{next}
			}
			break
		}
	}
	return res
}

// keptOutcome is the outcome sentence of a run where kept files were not uploaded because
// their public IDs hold assets that may differ, beside uploaded and unchanged ones.
func keptOutcome(uploaded, unchanged, kept int, where string) string {
	var parts []string
	if uploaded > 0 {
		parts = append(parts, "Uploaded "+files(uploaded)+where)
	}
	if unchanged > 0 {
		more := fmt.Sprintf("%d more were", unchanged)
		switch {
		case uploaded == 0 && unchanged == 1:
			more = "1 file was"
		case uploaded == 0:
			more = files(unchanged) + " were"
		case unchanged == 1:
			more = "1 more was"
		}
		parts = append(parts, more+" already there, unchanged")
	}
	verb, whose := "was", "its public ID already holds an asset"
	if kept > 1 {
		verb, whose = "were", "their public IDs already hold assets"
	}
	parts = append(parts, fmt.Sprintf("%s %s not uploaded because %s that may differ", files(kept), verb, whose))
	out := strings.Join(parts, "; ") + "."
	if uploaded == 0 {
		out = "Nothing uploaded" + where + ": " + out
	}
	return out
}

// nextURL is the next action building the first asset's delivery URL, for goos; false when the
// public ID cannot be written safely in a command there (shellword): there is then none.
func nextURL(goos string, rec output.Record) (output.NextAction, bool) {
	words := []string{"cld", "url", rec.ID()}
	if rt, _ := rec.Get(assets.FieldResourceType); rt != nil && rt != "image" {
		words = append(words, "--resource-type", fmt.Sprint(rt))
	}
	if typ, _ := rec.Get(assets.FieldType); typ != nil && typ != "upload" {
		words = append(words, "--type", fmt.Sprint(typ))
	}
	line, ok := shellword.Line(goos, words...)
	return output.NextAction{Command: line, Kind: output.ActionRun,
		Description: "Build the delivery URL of the first asset."}, ok
}

// files is "1 file" or "<n> files".
func files(n int) string {
	return assets.Plural(n, "file", "files")
}

// check validates the flags and parses --param, before anything is read or sent.
func (o *Options) check(args []string) ([]param, error) {
	if len(args) < MinArgs {
		return nil, assets.UsageError("Nothing to upload.",
			"Name one or more files or folders, for example: cld upload photo.jpg")
	}
	// The old CLI's `cld upload <file> key=value...` is not this command's grammar. The runner
	// sends that form to `cld uploader upload` when the key is a parameter name; any other
	// argument with "=" that is not a path (9x=1) is reported here rather than as a missing file.
	for _, a := range args[1:] {
		if strings.Contains(a, "=") && !isRemote(a) {
			if _, err := os.Stat(a); err != nil {
				return nil, assets.UsageError(OldParamsMessage, OldParamsFix)
			}
		}
	}
	if err := assets.CheckChoice("--resource-type", o.resourceType(), ResourceTypes...); err != nil {
		return nil, err
	}
	if o.Type != "" {
		if err := assets.CheckChoice("--type", o.Type, Types...); err != nil {
			return nil, err
		}
	}
	if o.PartSize == 0 {
		o.PartSize = DefaultPartSize
	}
	if o.PartSize < engine.MinPartSize {
		return nil, assets.UsageError(fmt.Sprintf("--part-size %d is below the service's minimum of 5 MiB.", o.PartSize),
			"Pass --part-size 5242880 or more.")
	}
	if strings.Trim(o.Folder, "/") == "" && o.Folder != "" {
		return nil, assets.UsageError("--folder is empty.", "Pass a folder name, for example --folder products.")
	}
	o.Folder = strings.Trim(o.Folder, "/")
	params := make([]param, 0, len(o.Params))
	for _, kv := range o.Params {
		key, value, ok := strings.Cut(kv, "=")
		key = strings.TrimSpace(key)
		if !ok || key == "" {
			return nil, assets.UsageError(fmt.Sprintf("--param %q is not key=value.", kv),
				"Pass --param key=value, for example --param context=alt=Shoe.")
		}
		if flag, reserved := reservedParams[key]; reserved {
			if flag == "" {
				return nil, assets.UsageError(fmt.Sprintf("--param cannot set %s: cld sets it.", key),
					"Remove --param "+key+"=...; cld sends it itself.")
			}
			return nil, assets.UsageError(fmt.Sprintf("--param cannot set %s: use %s.", key, flag),
				"Pass "+flag+" instead of --param "+key+"=....")
		}
		params = append(params, param{key, value})
	}
	if err := o.checkWait(params); err != nil {
		return nil, err
	}
	return params, nil
}

func (o *Options) resourceType() string {
	if o.ResourceType == "" {
		return DefaultResourceType
	}
	return o.ResourceType
}

// collect turns args into the items to upload, in order: each remote source as is, each file,
// and each folder's regular files in sorted order, walked recursively. Hidden files and folders
// inside a folder are skipped unless --include-hidden; a file named directly is always
// uploaded. A path named twice is uploaded once. A missing path is IO; no file at all is USAGE.
func (o *Options) collect(args []string) ([]item, error) {
	var items []item
	seen := map[string]bool{}
	add := func(it item) {
		key := it.source
		if !it.remote {
			key = filepath.Clean(key)
		}
		if !seen[key] {
			seen[key] = true
			items = append(items, it)
		}
	}
	for _, a := range args {
		if isRemote(a) {
			add(item{source: a, remote: true, folder: o.Folder})
			continue
		}
		info, err := os.Stat(a)
		if err != nil {
			return nil, pathError(a, err)
		}
		if !info.IsDir() {
			add(item{source: a, folder: o.Folder})
			continue
		}
		if err := o.walk(a, add); err != nil {
			return nil, err
		}
	}
	if len(items) == 0 {
		hint := "Name a folder that has files in it"
		if !o.IncludeHidden {
			hint += ", or add --include-hidden to upload hidden files"
		}
		return nil, assets.UsageError("No files to upload in "+strings.Join(args, ", ")+".", hint+".")
	}
	return items, nil
}

// walk adds root's regular files, keeping each file's subfolder under --folder.
func (o *Options) walk(root string, add func(item)) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return pathError(p, err)
		}
		if p != root && !o.IncludeHidden && strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(root, filepath.Dir(p))
		if err != nil {
			return pathError(p, err)
		}
		folder := o.Folder
		if rel != "." {
			folder = path.Join(o.Folder, filepath.ToSlash(rel))
		}
		add(item{source: p, folder: folder})
		return nil
	})
}

// isRemote reports whether s is a remote source the service fetches itself.
func isRemote(s string) bool {
	lower := strings.ToLower(s)
	for _, p := range remotePrefixes {
		if strings.HasPrefix(lower, p) {
			return true
		}
	}
	return false
}

// pathError is the IO error for a path that cannot be read.
func pathError(p string, err error) error {
	e := clierr.New(clierr.IO, "Could not read "+p+".")
	switch {
	case errors.Is(err, fs.ErrNotExist):
		e.Message = p + " does not exist."
		e.Fix = "Check the path " + p + ", then run the same command."
	case errors.Is(err, fs.ErrPermission):
		e.Message = "No permission to read " + p + "."
		e.Fix = "Allow reading " + p + ", or upload a copy you can read."
	default:
		e.Fix = "Check that " + p + " is a readable file or folder, then run the same command."
	}
	return e
}

// params are the upload parameters for it: the safe defaults, the flags, then --param, which
// replaces a default with the same key.
func (o *Options) params(it item, extra []param) engine.Params {
	p := engine.Params{
		{Key: "use_filename", Value: true},
		{Key: "unique_filename", Value: false},
		{Key: "overwrite", Value: o.Overwrite},
	}
	if it.folder != "" {
		p = append(p, transport.Pair{Key: "folder", Value: it.folder})
	}
	if o.PublicID != "" {
		p = append(p, transport.Pair{Key: "public_id", Value: o.PublicID})
	}
	if tags := o.tags(); tags != "" {
		p = append(p, transport.Pair{Key: "tags", Value: tags})
	}
	if o.Preset != "" {
		p = append(p, transport.Pair{Key: "upload_preset", Value: o.Preset})
	}
	if o.Type != "" {
		p = append(p, transport.Pair{Key: "type", Value: o.Type})
	}
	for _, x := range extra {
		replaced := false
		for i := range p {
			if p[i].Key == x.key {
				p[i].Value, p[i].Secret, replaced = x.value, transport.SecretName(x.key), true
			}
		}
		if !replaced {
			p = append(p, transport.Pair{Key: x.key, Value: x.value, Secret: transport.SecretName(x.key)})
		}
	}
	return p
}

// paramGiven reports whether --param set key.
func paramGiven(params []param, key string) bool {
	return slices.ContainsFunc(params, func(x param) bool { return x.key == key })
}

// tags is the tags, trimmed, without empty ones, comma-joined.
func (o *Options) tags() string {
	var out []string
	for _, t := range o.Tags {
		if t = strings.TrimSpace(t); t != "" {
			out = append(out, t)
		}
	}
	return strings.Join(out, ",")
}

// collisions is the CONFLICT error when two of items would get the same (resource type,
// delivery type, public ID), read from the parameters each upload sends as upload_dir reads
// them (assets.PlanFromParams): a preset, --public-id or a --param that names the asset makes
// the ID unknowable locally, and such an item is never part of a collision. nil with one item.
func (o *Options) collisions(items []item, extra []param) *clierr.Error {
	if len(items) < 2 {
		return nil
	}
	// filename_override names every file alike: when the ID would otherwise be known (no
	// preset, unique_filename off), all the files would share one, which is refused as
	// --public-id with several files is.
	for _, x := range extra {
		if x.key != "filename_override" {
			continue
		}
		var rest []param
		for _, y := range extra {
			if y.key != "filename_override" {
				rest = append(rest, y)
			}
		}
		if id, _, _ := assets.PlanFromParams(x.value, o.resourceType(), o.params(items[0], rest)); id != "" {
			return assets.UsageError(
				fmt.Sprintf("--param filename_override names every file %s, but there are %d files to upload.", x.value, len(items)),
				"Upload one file with --param filename_override, or drop it to name each asset after its file.")
		}
	}
	planned := make([]assets.PlannedUpload, 0, len(items))
	// One file named two ways (relative and absolute, through a link) under names that plan the
	// same public ID is uploaded twice as before, the second answered "existing": not a
	// collision, so it counts once. A name that plans another ID takes part under that ID.
	type counted struct {
		info        os.FileInfo
		id, rt, typ string
	}
	var seen []counted
	for _, it := range items {
		id, rt, typ := "", "", ""
		if name := sourceName(it); name != "" {
			id, rt, typ = assets.PlanNamed(name, o.resourceType(), o.params(it, extra))
		}
		if !it.remote {
			if info, err := os.Stat(it.source); err == nil {
				if slices.ContainsFunc(seen, func(c counted) bool {
					return os.SameFile(c.info, info) && c.id == id && c.rt == rt && c.typ == typ
				}) {
					continue
				}
				seen = append(seen, counted{info, id, rt, typ})
			}
		}
		file := it.source
		if !it.remote {
			file = filepath.ToSlash(file)
		}
		planned = append(planned, assets.PlannedUpload{File: file, ResourceType: rt, DeliveryType: typ, PublicID: id})
	}
	return assets.PublicIDCollisionsWith(planned, assets.CollisionWording{
		Lead: UploadCollisionLead, One: "the file ", Many: "the files ", Fix: UploadCollisionFix,
	})
}

// The collision error's wording for cld upload: with overwrite off (the default) the service
// keeps the first file and answers the others "existing", so only one is stored; the sources
// may be remote, which cannot be renamed.
const (
	UploadCollisionLead = "These files would get the same public ID, so only one of each would be stored: "
	UploadCollisionFix  = "Rename or move the local files so each gets its own public ID, or upload such files one at a time with --public-id, then run the command again."
)

// sourceName is the file name the service names an upload of it after: a local file's base
// name, or the last part of a remote address's path; "" when there is none (a data: source).
func sourceName(it item) string {
	if !it.remote {
		return filepath.Base(it.source)
	}
	u, err := url.Parse(it.source)
	if err != nil || u.Scheme == "data" {
		return ""
	}
	base := path.Base(u.Path)
	if base == "/" || base == "." {
		return ""
	}
	return base
}

// plannedID is the public ID a dry run expects for it sending p, and a warning when part of it
// cannot be known here: --public-id (assets.PlannedExplicitID: a raw file's gets its extension,
// observed), else the file's name (plannedName) under the item's folder. The service
// decides, so it is a plan, not a promise. A data: source has no name: "".
func (o *Options) plannedID(it item, p engine.Params) (id, warning string) {
	name := sourceName(it)
	format, _ := paramValue(p, "format").(string)
	src := it.source
	if strings.HasPrefix(strings.ToLower(src), "data:") {
		src = "a data: source" // its whole content: too long to repeat
	}
	if o.PublicID != "" {
		planned, sure := assets.PlannedExplicitID(o.PublicID, name, o.resourceType(), format)
		ext := assets.RawExtension(name, format)
		switch {
		case o.rawExtensionUnseen(it):
			planned = o.PublicID
			warning = "The public ID of " + src + " is shown as given: a raw file keeps its extension in the public ID " +
				"(" + o.PublicID + " would become " + o.PublicID + ".<extension>), and this dry run cannot see the extension " +
				"the service gives a file it fetches."
		case !sure && ext == ".":
			warning = "The public ID of " + src + " is shown as given: what the service adds for a file name ending in a dot was not checked."
		case !sure && o.resourceType() == DefaultResourceType:
			warning = "The public ID of " + src + " is shown as given: with resource type auto the service decides from the " +
				"content whether it is an image, a video or a raw file, and a raw file's public ID gets its extension (" +
				o.PublicID + ext + "). Pass --resource-type to know."
		case !sure:
			warning = "The public ID of " + src + " is shown as given: whether the service adds " + ext +
				" (format=" + format + ") to a public ID that already ends with it was not checked."
		}
		id = planned
	} else {
		id = o.plannedName(name, map[string]any{"format": format})
		if o.resourceType() == DefaultResourceType && name != "" && path.Ext(name) != "" && assets.MediaType(path.Ext(name)) == "" {
			warning = AutoRawNote
		}
	}
	if id == "" {
		return "", warning
	}
	if it.folder != "" {
		return it.folder + "/" + id, warning
	}
	return id, warning
}

// AutoRawNote is a dry run's warning when, with resource type auto, a file named after itself
// has an extension outside the published image and video tables: it is planned as raw.
const AutoRawNote = "Files whose extensions are not in Cloudinary's image and video tables are planned as raw files, " +
	"keeping the extension in the public ID; with resource type auto the service decides from the content " +
	"(a JPEG named .jfif is stored as an image, without the extension). Pass --resource-type to know."

// plannedName is the public ID the service gives a file named name with use_filename on and
// unique_filename off, before any folder: each character but letters, digits, "_", "-" and "."
// turned into "_" as the service does (live: "pic two.png" became "pic_two", and
// "x y&z+w#v%u(1)ü,a=b;c'd.png" became "x_y_z_w_v_u_1_ü_a_b_c_d"). The extension is dropped for
// an image or video and kept for a raw file (live: "readme.txt" stayed "readme.txt"), replaced
// by a sent format's for a raw file (live: b3.csv with format=txt became b3.txt); with
// --resource-type auto the kind is guessed from the extension, as before (a file planned as raw
// takes a format's extension too, as assets.PlanNamed plans it for the collision check).
func (o *Options) plannedName(name string, sent map[string]any) string {
	base := name
	ext := path.Ext(base)
	switch rt := o.resourceType(); {
	case rt == "image" || rt == "video",
		rt == DefaultResourceType && assets.MediaType(ext) != "":
		base = strings.TrimSuffix(base, ext)
	default: // raw, or auto planned as raw
		if f, _ := sent["format"].(string); f != "" {
			base = assets.PlannedRawName(base, f)
		}
	}
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '.' {
			return r
		}
		return '_'
	}, base)
}

// namingParams reads the --param options that change how the public ID of it is formed. random
// is the dry run's warning when the service gives a random public ID or suffix (use_filename
// off, or unique_filename on with use_filename on, without --public-id): the ID cannot be known
// before the upload. unmodelled are the --param keys whose effect on the ID was not checked
// against the service: public_id_prefix, use_asset_folder_as_public_id_prefix (unless off),
// filename_override without --public-id, a use_filename or unique_filename value the service is
// not sure to read, and format on a file planned as a video. Observed
// (dynamic folder mode) to leave the ID alone, so neither: format on an image (r4nc.png with
// format=jpg stayed r4nc), discard_original_filename (r4nd.png stayed r4nd), and beside
// --public-id unique_filename=true (r4nx stayed r4nx), use_filename=false (r4qu stayed r4qu) and
// filename_override (r4ny stayed r4ny). A format on a raw file is planned (plannedName).
func (o *Options) namingParams(it item, p engine.Params) (random string, unmodelled []string) {
	given := func(k string) (string, bool) {
		if !o.userSet(k) {
			return "", false
		}
		v, _ := paramValue(p, k).(string)
		return v, true
	}
	useFilename := true
	if v, ok := given("use_filename"); ok {
		on, read := assets.WireBool(v)
		switch {
		case !read:
			unmodelled = append(unmodelled, "use_filename")
		case !on && o.PublicID == "":
			return "With --param use_filename=" + v + " the service assigns a random public ID, so the dry run " +
				"shows none: it is known only after the upload.", nil
		}
		useFilename = on || !read
	}
	if v, ok := given("unique_filename"); ok {
		on, read := assets.WireBool(v)
		switch {
		case !read:
			unmodelled = append(unmodelled, "unique_filename")
		case on && o.PublicID == "" && useFilename:
			return "With --param unique_filename=" + v + " the service adds a random suffix to the public ID, so the " +
				"dry run shows none: it is known only after the upload.", nil
		}
	}
	if v, ok := given("public_id_prefix"); ok && v != "" {
		unmodelled = append(unmodelled, "public_id_prefix")
	}
	if v, ok := given("use_asset_folder_as_public_id_prefix"); ok {
		if on, read := assets.WireBool(v); on || !read {
			unmodelled = append(unmodelled, "use_asset_folder_as_public_id_prefix")
		}
	}
	if v, ok := given("filename_override"); ok && v != "" && o.PublicID == "" {
		unmodelled = append(unmodelled, "filename_override")
	}
	if v, ok := given("format"); ok && v != "" && assets.PlannedResourceType(sourceName(it), o.resourceType()) == "video" {
		unmodelled = append(unmodelled, "format")
	}
	return "", unmodelled
}

// UnmodelledParamsNote is a dry run's warning naming the --param options (keys) whose effect on
// the public ID was not checked against the service: the rows show the ID as without them.
func UnmodelledParamsNote(keys []string) string {
	named := make([]string, len(keys))
	for i, k := range keys {
		named[i] = "--param " + k
	}
	return "The public IDs shown do not account for " + joinWords(named) + ": " + itsEffect(len(keys)) +
		" on the public ID was not checked against the service, so a real upload may store another ID."
}

// paramValue is the value p sends for key, nil when none.
func paramValue(p engine.Params, key string) any {
	for _, x := range p {
		if x.Key == key {
			return x.Value
		}
	}
	return nil
}

// DefaultStateDir is where cld upload saves interrupted uploads when no state directory is
// set: the user cache directory's cld/uploads, or "" when there is none. `cld uploader
// upload_large` uses it too, so its parts resume the same way.
func DefaultStateDir(rc *runctx.Context) string {
	return (&Options{}).stateDir(rc)
}

// stateDir is where interrupted uploads are saved: Options.StateDir, else the run's user cache
// directory's cld/uploads (runctx.Context.CacheDir, the one rule every cld cache follows); ""
// (nothing saved) when there is none.
func (o *Options) stateDir(rc *runctx.Context) string {
	if o.StateDir != "" {
		return o.StateDir
	}
	dir := rc.CacheDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "cld", "uploads")
}

// ResourceTypes are the values --resource-type takes, and Types those --type takes.
var (
	ResourceTypes = []string{"auto", "image", "video", "raw"}
	Types         = []string{"upload", "private", "authenticated"}
)
