// Package uploaddir is the `cld upload_dir [directory]` command: it uploads a folder tree,
// keeping its structure, with the old CLI's flags and defaults.
//
// The old command (cloudinary_cli/modules/upload_dir.py, 1.18.0) is followed closely:
//
//   - The files are those the -g pattern (default **/*) selects under the directory (see
//     glob.go for what is supported), files only, in sorted order.
//   - Each file's destination folder is get_destination_folder's: the -f folder, the
//     directory's own name unless -e, then the file's sub-folders, joined with "/" and trimmed
//     of "/" at both ends.
//   - The upload options are the old ones, in the old order of precedence: the folder mode's
//     defaults (fixed: use_filename, unique_filename=false, invalidate; dynamic:
//     use_filename_as_display_name) with resource_type auto, then raw_transformation (-t) and
//     upload_preset (-p), then -o and -O (compat.OldUploadOptions types and builds them), and
//     last the destination (folder in fixed mode, asset_folder in dynamic mode), which -o and -O
//     cannot replace: the old code merged it over them.
//   - Every file goes through the upload engine of `cld upload`: parts above 20,000,000 bytes,
//     resume from the state directory, no request time limit unless --timeout.
//
// What is new is the core contract: one outcome per file, PARTIAL when any failed, a stop on a
// rate limit or rejected credentials with the rest "Not attempted.", --dry-run that sends no
// write, and hidden folders left out with everything inside them. When the upload parameters
// can replace an existing asset (assets.MayReplace: the fixed folder mode's defaults, a
// public_id or a preset, unless overwrite is off) the run asks first, as other commands that
// replace data do: --yes off a terminal, never with --dry-run.
//
// Arguments: at most one directory, "." when none is given.
package uploaddir

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/compat"
	uploadcmd "github.com/cloudinary/cloudinary-cli/v2/internal/commands/upload"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/interact"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/shellword"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/syncplan"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
	engine "github.com/cloudinary/cloudinary-cli/v2/internal/core/upload"
)

// Name is the command's name.
const Name = "upload_dir"

// Use is the command's usage line.
const Use = Name + " [directory]"

// Short is the command's one-line summary.
const Short = "Upload a folder of assets, keeping its folder structure."

// Long is the command's help text.
const Long = "Each file goes to <folder>/<directory name>/<sub-folders>; -e leaves out the directory's\n" +
	"own name. Hidden files and everything in hidden folders are left out unless -H.\n" +
	"-o KEY VALUE sends an upload option as a string, -O KEY VALUE parses VALUE as JSON or a\n" +
	"boolean; both are repeatable and win over the defaults, but not over the destination folder.\n" +
	"When an upload can replace an asset with the same public ID (the fixed folder mode's\n" +
	"defaults, -o public_id, a preset), it asks first; --yes off a terminal; -O overwrite false\n" +
	"keeps existing assets and does not ask.\n" +
	"upload_dir always uploads every file. In dynamic folder mode each upload is a new asset,\n" +
	"so running it again stores every file a second time (it warns when files with the same\n" +
	"names are already there). To mirror a folder safely on reruns, use\n" +
	"cld sync <directory> <folder> --push, which compares content first."

// MinArgs and MaxArgs bound the positional arguments: an optional directory.
const (
	MinArgs = 0
	MaxArgs = 1
)

// Defaults.
const (
	// DefaultDirectory is the directory uploaded when none is given.
	DefaultDirectory = "."
	// DefaultGlob is -g's default: every file below the directory.
	DefaultGlob = "**/*"
	// DefaultWorkers is -w's default.
	DefaultWorkers = 30
	// DocURL is what -d returns: the old command's documentation page.
	DocURL = "https://cloudinary.com/documentation/cloudinary_cli#upload_dir"
)

// Progress events: EventItem after each file, EventCancelled when Ctrl-C ends the run; each
// with done and total. The upload engine reports its own events too (upload.part, ...).
const (
	EventItem      = "upload_dir.item"
	EventCancelled = "upload_dir.cancelled"
)

// The fields each item adds to the batch outcome, after id, ok and error.
const (
	FieldAction   = "action"
	FieldPublicID = "public_id"
	FieldBytes    = "bytes"
	// FieldURL is the field of the object -d returns.
	FieldURL = "url"
	// FieldAssetFolder is the folder each file went to: the service's answer when it gives one,
	// else the planned destination; in a dry run the planned destination (what a migration's
	// dry run must answer). A failed item has none.
	FieldAssetFolder = "asset_folder"
)

// The values of the action field.
const (
	ActionUploaded    = "uploaded"
	ActionWouldUpload = "would upload"
)

// Fields returns the declared field names of each item, in order: id, ok, error, action,
// public_id, bytes, asset_folder.
func Fields() []string {
	return append(output.BatchFields(), FieldAction, FieldPublicID, FieldBytes, FieldAssetFolder)
}

// DefaultFields returns the columns of a run's default table: every field but asset_folder,
// which a dry run adds (see DryRunDefaultFields) and --fields shows.
func DefaultFields() []string {
	return append(output.BatchFields(), FieldAction, FieldPublicID, FieldBytes)
}

// DryRunDefaultFields returns the columns of a dry run's default table: every field, as a
// migration's dry run must say where each file lands.
func DryRunDefaultFields() []string { return Fields() }

// Examples returns example command lines for help, as a new slice.
func Examples() []string {
	return []string{
		"cld upload_dir images -f products",
		"cld upload_dir images -e -f gallery -w 10",
		"cld upload_dir . -o tags summer -O overwrite false -w 10",
		"cld upload_dir images -f products --dry-run",
	}
}

// OldShortFlags maps the old CLI's multi-letter short flags, which pflag cannot declare, to the
// long flags the integration pre-pass rewrites them to before parsing.
func OldShortFlags() map[string]string {
	return map[string]string{"-fm": "--folder-mode"}
}

// OldTwoValueFlags maps the flags that took two values in the old CLI (-o KEY VALUE and
// -O KEY VALUE) to the long flag they become. The integration pre-pass rewrites
// "<flag> KEY VALUE" to "<long flag> " + assets.JoinOldPair(KEY, VALUE).
func OldTwoValueFlags() map[string]string {
	return map[string]string{
		"-o":                          "--optional_parameter",
		"--optional_parameter":        "--optional_parameter",
		"--optional-parameter":        "--optional_parameter",
		"-O":                          "--optional_parameter_parsed",
		"--optional_parameter_parsed": "--optional_parameter_parsed",
		"--optional-parameter-parsed": "--optional_parameter_parsed",
	}
}

// Options are the command's own flags.
type Options struct {
	// GlobPattern is -g, --glob-pattern: which files under the directory (default **/*).
	GlobPattern string
	// IncludeHidden is -H, --include-hidden: also upload hidden files and hidden folders.
	IncludeHidden bool
	// Raw is -o, --optional_parameter KEY VALUE: an upload option sent as a string.
	Raw assets.OldPairs
	// Parsed is -O, --optional_parameter_parsed KEY VALUE: an upload option parsed as JSON or a
	// boolean.
	Parsed assets.OldPairs
	// Transformation is -t, --transformation: sent as raw_transformation.
	Transformation string
	// Folder is -f, --folder: the folder to upload into ("" for the root).
	Folder string
	// FolderMode is --folder-mode (old -fm): fixed or dynamic; "" asks the service.
	FolderMode string
	// Preset is -p, --preset: the upload preset.
	Preset string
	// ExcludeDirName is -e, --exclude-dir-name: leave the directory's own name out of the
	// destination.
	ExcludeDirName bool
	// Workers is -w, --concurrent_workers: uploads at once (default 30, at least 1).
	Workers int
	// Doc is -d, --doc: return the documentation address instead of uploading.
	Doc bool

	// StateDir is where interrupted uploads are saved for resuming; not a flag. "" uses the
	// same directory as cld upload (upload.DefaultStateDir).
	StateDir string

	// threshold and partSize replace the engine's defaults; tests use them.
	threshold, partSize int64
	// advisoryTimeout replaces AdvisoryTimeout; tests use it.
	advisoryTimeout time.Duration
}

// AdvisoryTimeout bounds the search for assets already in the destination (dynamic folder
// mode): it only feeds a warning, so it never waits long.
const AdvisoryTimeout = 15 * time.Second

// searchTimeout is the advisory search's limit.
func (o *Options) searchTimeout() time.Duration {
	if o.advisoryTimeout > 0 {
		return o.advisoryTimeout
	}
	return AdvisoryTimeout
}

// BindFlags adds the command's flags to fs, bound to o. Each long flag with "_" or "-" in it has
// both spellings: the "-" one is shown in help, the "_" one (the old CLI's, where it differs)
// is hidden.
func BindFlags(fs *pflag.FlagSet, o *Options) {
	spell := func(name string) (shown, alt string) {
		shown = strings.ReplaceAll(name, "_", "-")
		if alt = strings.ReplaceAll(name, "-", "_"); alt == shown {
			alt = ""
		}
		return shown, alt
	}
	hiddenAlt := func(alt string, add func(string)) {
		if alt != "" {
			add(alt)
			_ = fs.MarkHidden(alt)
		}
	}
	str := func(p *string, name, short, def, usage string) {
		shown, alt := spell(name)
		fs.StringVarP(p, shown, short, def, usage)
		hiddenAlt(alt, func(n string) { fs.StringVar(p, n, def, usage) })
	}
	boolean := func(p *bool, name, short, usage string) {
		shown, alt := spell(name)
		fs.BoolVarP(p, shown, short, false, usage)
		hiddenAlt(alt, func(n string) { fs.BoolVar(p, n, false, usage) })
	}
	pairs := func(p *assets.OldPairs, name, short, usage string) {
		shown, alt := spell(name)
		fs.VarP(p, shown, short, usage)
		hiddenAlt(alt, func(n string) { fs.Var(p, n, usage) })
	}
	str(&o.GlobPattern, "glob-pattern", "g", DefaultGlob, "Upload only the files matching this glob `pattern`, such as '**/*.jpg'")
	boolean(&o.IncludeHidden, "include-hidden", "H", "Also upload hidden files and the files in hidden folders")
	pairs(&o.Raw, "optional_parameter", "o", "Send the upload option KEY with VALUE as a string, for example -o tags a,b; repeatable")
	pairs(&o.Parsed, "optional_parameter_parsed", "O", "Send the upload option KEY with VALUE parsed as JSON or a boolean; repeatable")
	str(&o.Transformation, "transformation", "t", "", "Apply this `transformation` to every upload")
	str(&o.Folder, "folder", "f", "", "Upload into this `folder`, for example path1/path2")
	str(&o.FolderMode, "folder-mode", "", "", "The folder `mode`, fixed or dynamic, instead of asking the service (old -fm)")
	_ = fs.MarkHidden("folder-mode") // hidden in the old CLI too
	str(&o.Preset, "preset", "p", "", "Use this upload `preset`")
	boolean(&o.ExcludeDirName, "exclude-dir-name", "e", "Upload the directory's contents without the directory's own name")
	o.Workers = DefaultWorkers
	shown, alt := spell("concurrent_workers")
	fs.IntVarP(&o.Workers, shown, "w", DefaultWorkers, "Upload this many `files` at once")
	hiddenAlt(alt, func(n string) { fs.IntVar(&o.Workers, n, DefaultWorkers, "Upload this many files at once") })
	boolean(&o.Doc, "doc", "d", "Return the upload_dir documentation address instead of uploading")
}

// file is one file to upload.
type file struct {
	path string // the path as given: the directory joined with rel
	rel  string // relative to the directory, "/"-separated
	err  error  // set when the file could not be listed (an unreadable folder)
}

// plan is one file's upload.
type plan struct {
	params       engine.Params
	resourceType string
	dest         string
	plannedID    string // "" when not knowable
	plannedType  string // the resource type plannedID is in
	// plannedDelivery is the delivery type plannedID is in ("upload" unless -o type says).
	plannedDelivery string
}

// done is a finished upload.
type done struct {
	dryRun      bool
	publicID    any
	bytes       any
	assetFolder string
}

// Run uploads the directory's files and returns one outcome per file, in sorted order. It never
// writes to a stream: progress goes through rc.Progress. A failed file fails only its item (the
// run ends PARTIAL); a rate limit or rejected credentials stop the run, with the files not sent
// "Not attempted." and Result.Stop set. Ctrl-C ends it as CANCELLED, saying how many files were
// done. --dry-run sends no write: with --folder-mode fixed no request at all, and in dynamic
// folder mode only the search for assets already there (duplicates).
func (o *Options) Run(rc *runctx.Context, args []string) (output.Result, error) {
	if o.Doc {
		return doc(), nil
	}
	glob, err := o.check(args)
	if err != nil {
		return output.Result{}, err
	}
	dir := DefaultDirectory
	if len(args) == 1 {
		dir = args[0]
	}
	abs, err := checkDir(rc.GOOSName(), dir)
	if err != nil {
		return output.Result{}, err
	}
	// A directory named through a symbolic link is walked as the folder it points to (WalkDir
	// does not enter a root that is a link); its name in the destination stays the one typed,
	// as the old CLI's Path.glob on the joined path gave it.
	root, err := filepath.EvalSymlinks(abs)
	if err != nil {
		e := clierr.New(clierr.IO, "Could not resolve "+dir+".")
		e.Fix = "Check that " + dir + " is a folder you can read, then run the same command."
		return output.Result{}, e
	}
	files, err := o.collect(root, glob)
	if err != nil {
		return output.Result{}, err
	}
	for i := range files { // name each file as the user named the directory
		files[i].path = filepath.Join(dir, filepath.FromSlash(files[i].rel))
	}
	if flag := assets.PublicIDOption(o.Raw, o.Parsed); flag != "" && len(files) > 1 {
		return output.Result{}, assets.UsageError(
			fmt.Sprintf("%s public_id names one asset, but there are %d files to upload.", flag, len(files)),
			"Drop "+flag+" public_id; each file gets its own public ID. To name one file's asset, use: cld upload FILE --public-id ID")
	}
	dirName := ""
	if !o.ExcludeDirName {
		dirName = baseName(abs)
	}
	if len(files) == 0 {
		res := output.Batch()
		res.Outcome = "No files to upload in " + dir + "."
		res.DryRun = rc.Options.DryRun
		return res, nil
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
	ctx := rc.Context()
	mode, err := assets.ResolveFolderMode(ctx, cl, creds.CloudName, o.FolderMode)
	if err != nil {
		if assets.Interrupted(ctx, err) {
			return output.Result{}, assets.Cancelled(rc, EventCancelled, 0, len(files))
		}
		return output.Result{}, err
	}
	if !rc.Options.TimeoutSet {
		cl.DefaultTimeout = 0 // an upload can take as long as it needs
	}

	plans := make([]plan, len(files))
	for i, f := range files {
		if f.err != nil {
			continue
		}
		p, err := o.plan(mode, destination(o.Folder, dirName, f.rel), f.rel)
		if err != nil {
			return output.Result{}, err
		}
		plans[i] = p
	}
	// Two files planned to one public ID would each replace the one before: stop before any
	// upload, dry run included.
	planned := make([]assets.PlannedUpload, 0, len(files))
	for i, f := range files {
		planned = append(planned, assets.PlannedUpload{File: filepath.ToSlash(f.path), ResourceType: plans[i].plannedType,
			DeliveryType: plans[i].plannedDelivery, PublicID: plans[i].plannedID})
	}
	if e := assets.PublicIDCollisions(planned); e != nil {
		return output.Result{}, e
	}
	// An upload whose parameters can replace an existing asset asks first, as every other
	// command that replaces data does (--yes off a terminal; --dry-run never asks).
	// In dynamic folder mode every upload gets a new random public ID, so a file already
	// uploaded is stored again: one bounded search says whether that is about to happen.
	var dupWarnings, dupTips []string
	if mode == assets.FolderDynamic {
		dupWarnings, dupTips = o.duplicates(rc, cl, creds.CloudName, files, plans, dir, destination(o.Folder, dirName, ""))
	}
	ok, err := o.confirmReplace(rc, files, plans, dir, destination(o.Folder, dirName, ""), creds.CloudName)
	if err != nil {
		return output.Result{}, err
	}
	if !ok {
		res := output.Batch()
		res.Outcome = "Nothing uploaded."
		return res, nil
	}

	// Progress comes from every worker; one lock keeps each line whole whatever the stream.
	var mu sync.Mutex
	progress := func(event string, kv ...any) {
		mu.Lock()
		defer mu.Unlock()
		assets.Progress(rc)(event, kv...)
	}
	if cl.Progress != nil {
		inner := cl.Progress
		cl.Progress = func(event string, kv ...any) {
			mu.Lock()
			defer mu.Unlock()
			inner(event, kv...)
		}
	}
	stateDir := o.StateDir
	if stateDir == "" {
		stateDir = uploadcmd.DefaultStateDir(rc)
	}
	eopt := engine.Options{
		PartSize:  o.partSize,
		Threshold: o.threshold,
		StateDir:  stateDir,
		Progress:  progress,
	}

	work := func(ctx context.Context, i int, f file) (done, error) {
		if f.err != nil {
			return done{}, f.err
		}
		opt := eopt
		opt.ResourceType = plans[i].resourceType
		r, err := engine.File(ctx, cl, f.path, plans[i].params, opt)
		if err != nil {
			return done{}, err
		}
		if r.DryRun {
			return done{dryRun: true}, nil
		}
		m, err := assets.Decode(r.Body)
		if err != nil {
			return done{}, err
		}
		id, _ := m[assets.FieldPublicID].(string)
		if id == "" {
			if _, async := m["batch_id"]; !async {
				e := clierr.New(clierr.API, "The service's answer to the upload has no public_id.")
				e.Fix = "Check the asset with: cld ls, then run the same command again."
				return done{}, e
			}
		}
		d := done{bytes: m[assets.FieldBytes], assetFolder: plans[i].dest}
		if af, ok := m[assets.FieldAssetFolder].(string); ok && af != "" {
			d.assetFolder = af
		}
		if id != "" {
			d.publicID = id
		}
		return d, nil
	}
	stop := func(err error) bool {
		_, ok := assets.Stop(err)
		return ok
	}
	onDone := func(n, total int) {
		progress(EventItem, "done", n, "total", total)
	}
	results, started, stopErr := assets.RunPool(ctx, o.Workers, files, work, stop, assets.PoolOptions{OnDone: onDone})

	if assets.Interrupted(ctx, stopErr) {
		finished := 0
		for i, s := range started {
			if s && !assets.Interrupted(context.Background(), results[i].Err) {
				finished++
			}
		}
		mu.Lock()
		defer mu.Unlock()
		return output.Result{}, assets.Cancelled(rc, EventCancelled, finished, len(files))
	}

	ids := make([]string, len(files))
	for i, f := range files {
		ids[i] = f.path
	}
	items := assets.Outcomes(ids, results, started, stopErr,
		func(i int, d done) output.ItemOutcome {
			if d.dryRun {
				var id any
				if plans[i].plannedID != "" {
					id = plans[i].plannedID
				}
				return output.ItemOutcome{OK: true, Fields: fields(ActionWouldUpload, id, nil, plans[i].dest)}
			}
			return output.ItemOutcome{OK: true, Fields: fields(ActionUploaded, d.publicID, d.bytes, d.assetFolder)}
		},
		func(int) []output.Field { return fields(nil, nil, nil, nil) })

	res := output.Batch(items...)
	res.DryRun = rc.Options.DryRun
	if e, ok := assets.Stop(stopErr); ok {
		res.Stop = e
	}
	res.Outcome = outcome(items, dir, destination(o.Folder, dirName, ""), creds.CloudName, rc.Options.DryRun)
	if !rc.Options.DryRun && output.AnyRetryable(items) {
		res.Tips = []string{retryTip(mode)}
	}
	res.Warnings = append(res.Warnings, dupWarnings...)
	if rc.Options.DryRun {
		if name := presetOf(plans); name != "" {
			res.Warnings = append(res.Warnings, PresetNotReflected(name))
		}
	}
	res.Tips = append(res.Tips, dupTips...)
	if w := assets.UnclaimedWarning(rc, creds); w != "" {
		res.Warnings = append(res.Warnings, w)
	}
	return res, nil
}

// DuplicateSearchMax is how many assets the one search before a dynamic-folder-mode upload
// reads: the first page only.
const DuplicateSearchMax = 500

// duplicates is the warning and tip of a dynamic-folder-mode run over files already uploaded
// (each upload gets a new random public ID, so they would be stored a second time). It makes
// one search request, the first page only (bounded: it says whether anything is there, it does
// not list a large folder): assets under the destination folder, matched to the files by
// asset folder and display name (the file's name without its extension, as
// use_filename_as_display_name gives it). The check is advisory: a failed search, or a page
// cld cannot read, gives no warning and the run goes on. It never asks and never blocks.
func (o *Options) duplicates(rc *runctx.Context, cl *transport.Client, cloud string, files []file, plans []plan, dir, dest string) (warnings, tips []string) {
	if strings.Trim(dest, "/") == "" {
		// The root folder: a search would read the first page of the whole cloud, which says
		// nothing about these files. No check, no warning.
		return nil, nil
	}
	for i, f := range files {
		if f.err == nil && fixedIDs(path.Base(f.rel), plans[i]) {
			// The options give fixed public IDs: an upload replaces (the replace question's
			// job), it does not add a second asset.
			return nil, nil
		}
	}
	body, err := json.Marshal(struct {
		Expression string `json:"expression"`
		MaxResults int    `json:"max_results"`
	}{`asset_folder:"` + searchEscape(strings.Trim(dest, "/")) + `/*"`, DuplicateSearchMax})
	if err != nil {
		return nil, nil
	}
	p, err := assets.Path(cloud, "resources", "search")
	if err != nil {
		return nil, nil
	}
	// Advisory: sent once (never resent, a rate limit never waited out) and bounded, so it can
	// neither hold up nor fail the run; any failure means no warning.
	resp, err := cl.Do(rc.Context(), transport.Request{Method: http.MethodPost, Path: p, JSONBody: body,
		Encoding: transport.EncodingJSON, Auth: transport.AuthBasic, Once: true, Timeout: o.searchTimeout()})
	if err != nil || resp.DryRun {
		return nil, nil
	}
	found, next, err := syncplan.ParseSearchPage(resp.Body)
	if err != nil {
		return nil, nil
	}
	there := map[[2]string]bool{}
	for _, a := range found {
		if a.HasDisplayName && a.HasAssetFolder {
			there[[2]string{strings.Trim(a.AssetFolder, "/"), a.DisplayName}] = true
		}
	}
	n := 0
	for i, f := range files {
		if f.err != nil {
			continue
		}
		name := path.Base(f.rel)
		if there[[2]string{plans[i].dest, strings.TrimSuffix(name, path.Ext(name))}] {
			n++
		}
	}
	if n == 0 {
		return nil, nil
	}
	where := dest
	if where == "" {
		where = "the root folder"
	}
	verb := "would be uploaded again as a new asset"
	if n > 1 {
		verb = "would be uploaded again as new assets"
	}
	count := assets.Plural(n, "file is", "files are")
	if next != "" || len(found) >= DuplicateSearchMax {
		// Only the first page was read: there may be more.
		count = "At least " + count
	}
	warnings = []string{fmt.Sprintf("%s already in %s (same display name) and %s: in dynamic folder mode upload_dir always uploads, so a rerun makes duplicates.",
		count, where, verb)}
	remote := dest
	if remote == "" {
		remote = "/"
	}
	sync, ok := shellword.Line(rc.GOOSName(), "cld", "sync", dir, remote, "--push", "--dry-run")
	if !ok {
		sync = "cld sync with the folder and " + remote + ", --push and --dry-run (" + shellword.NotShown + ")"
	}
	tips = []string{"To upload only new and changed files, use cld sync, which compares content first: " + sync}
	return warnings, tips
}

// fixedIDs reports whether p, an upload of the file named name, gets a public ID known in
// advance (a public_id, or use_filename on with unique_filename off), so that it replaces an
// asset rather than adding one.
func fixedIDs(name string, p plan) bool {
	for _, x := range p.params {
		if x.Key == "public_id" && x.Value != nil {
			return true
		}
	}
	id, _, _ := assets.PlanFromParams(name, p.resourceType, p.params)
	return id != ""
}

// searchEscape escapes a value for a quoted Search API expression: backslashes and double
// quotes get a backslash, so a folder name cannot end the quotes or change what is searched.
func searchEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s)
}

// ReplaceFix is the fix when the run must be confirmed and cannot ask.
const ReplaceFix = "Pass --yes to upload and replace them, or -O overwrite false to keep the assets already there; nothing was uploaded."

// confirmReplace asks before uploading when any upload's parameters can replace an asset that
// already has its public ID (assets.MayReplace): the fixed folder mode's defaults
// (use_filename on, unique_filename off), a public_id or a preset, unless overwrite is off. It
// returns true at once when none can, and with --yes or --dry-run. Off a terminal it is USAGE
// naming --yes, before any upload.
func (o *Options) confirmReplace(rc *runctx.Context, files []file, plans []plan, dir, dest, cloud string) (bool, error) {
	n, may := 0, false
	for i, f := range files {
		if f.err != nil {
			continue // could not be listed: a failed item, never uploaded
		}
		n++
		may = may || assets.MayReplace(plans[i].params)
	}
	if !may {
		return true, nil
	}
	where := " to " + cloud
	if dest != "" {
		where = " to " + dest + " in " + cloud
	}
	ok, err := interact.Confirm(rc, fmt.Sprintf("Upload %s from %s%s, replacing any asset in %s with the same public ID?",
		assets.Plural(n, "file", "files"), dir, where, cloud))
	var e *clierr.Error
	if errors.As(err, &e) && e.Code == clierr.Usage {
		e.Fix = ReplaceFix
		return false, e
	}
	return ok, err
}

// fields is an item's extra fields.
func fields(action, publicID, bytes, assetFolder any) []output.Field {
	return []output.Field{
		{Name: FieldAction, Value: action},
		{Name: FieldPublicID, Value: publicID},
		{Name: FieldBytes, Value: bytes},
		{Name: FieldAssetFolder, Value: assetFolder},
	}
}

// doc is -d: the documentation address. Nothing is opened.
func doc() output.Result {
	res := output.Object(output.NewRecord(FieldURL, output.Field{Name: FieldURL, Value: DocURL}))
	res.IDDefault = true
	res.Outcome = "The upload_dir documentation is at " + DocURL + "."
	return res
}

// check validates the flags before anything is read or sent, and parses -g.
func (o *Options) check(args []string) (globPattern, error) {
	if len(args) > MaxArgs {
		return globPattern{}, assets.UsageError(
			fmt.Sprintf("upload_dir takes one directory, but %d arguments were given.", len(args)),
			"Pass one directory, or none to upload the current one, for example: cld upload_dir ./shoes")
	}
	if o.Workers < 1 {
		return globPattern{}, assets.UsageError(
			fmt.Sprintf("-w %d is not a number of workers.", o.Workers),
			"Pass -w with 1 or more, for example: cld upload_dir ./shoes -w 10")
	}
	pattern := o.GlobPattern
	if pattern == "" {
		pattern = DefaultGlob
	}
	g, ok := parseGlob(pattern)
	if !ok {
		return globPattern{}, assets.UsageError(
			fmt.Sprintf("-g %q is not a glob pattern this command accepts.", o.GlobPattern),
			"Pass a pattern relative to the directory, such as '**/*' or '**/*.jpg', without .. or a leading /.")
	}
	if o.FolderMode != "" {
		// A given folder mode is checked without a request.
		if _, err := assets.ResolveFolderMode(context.Background(), nil, "", o.FolderMode); err != nil {
			return globPattern{}, err
		}
	}
	// -o and -O are checked once here, so a bad one fails before any request.
	if err := assets.CheckOldPairs(o.Raw, o.Parsed); err != nil {
		return globPattern{}, err
	}
	if _, _, err := compat.OldUploadOptions(o.defaults(assets.FolderFixed, "x"), o.Raw, o.Parsed); err != nil {
		return globPattern{}, err
	}
	return g, nil
}

// checkDir returns the absolute, cleaned form of dir, which must be an existing directory.
func checkDir(goos, dir string) (string, error) {
	if lst, lerr := os.Lstat(dir); lerr == nil && lst.Mode()&fs.ModeSymlink != 0 {
		if _, serr := os.Stat(dir); serr != nil {
			return "", assets.UsageError("Directory "+dir+" is a symbolic link that points at nothing.",
				"Point the link at an existing folder, or pass the folder itself.")
		}
	}
	info, err := os.Stat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", assets.UsageError("Directory "+dir+" does not exist.",
			"Check the path "+dir+", or pass the directory to upload, for example ./shoes.")
	case err != nil:
		e := clierr.New(clierr.IO, "Could not read "+dir+".")
		e.Fix = "Check that " + dir + " is a folder you can read, then run the same command."
		return "", e
	case !info.IsDir():
		fix := "Pass a directory; to upload one file, use cld upload with it (" + shellword.NotShown + ")."
		if q, ok := shellword.Quote(goos, dir); ok {
			fix = "Pass a directory; to upload one file, use: cld upload " + q
		}
		return "", assets.UsageError(dir+" is not a directory.", fix)
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		e := clierr.New(clierr.IO, "Could not find the full path of "+dir+".")
		e.Fix = "Run the command from a folder that still exists."
		return "", e
	}
	return abs, nil
}

// baseName is the directory's own name, as the old CLI's dirname split gave it: "" for a root.
func baseName(abs string) string {
	if filepath.Dir(abs) == abs {
		return ""
	}
	return filepath.Base(abs)
}

// collect lists the files under dir that the pattern selects, sorted by their relative path.
// Hidden files and hidden folders (a name starting with ".") are skipped unless -H. A
// symbolic link to a file counts as a file, as Path.is_file did; a link to a folder is not
// followed; a broken link is kept, so its upload fails with IO. A sub-folder that cannot be
// read becomes a failed item rather than being dropped.
func (o *Options) collect(dir string, g globPattern) ([]file, error) {
	var files []file
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if p == dir {
			if err != nil {
				e := clierr.New(clierr.IO, "Could not read "+dir+".")
				e.Fix = "Check that " + dir + " is a folder you can read, then run the same command."
				return e
			}
			return nil
		}
		rel, rerr := filepath.Rel(dir, p)
		if rerr != nil {
			return rerr
		}
		rel = filepath.ToSlash(rel)
		if !o.IncludeHidden && strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if err != nil {
			// An unreadable folder: its files cannot be listed, so it is reported.
			e := clierr.New(clierr.IO, "Could not read the folder "+p+".")
			e.Fix = "Allow reading " + p + ", then run the same command."
			files = append(files, file{path: p, rel: rel, err: e})
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		switch t := d.Type(); {
		case t.IsDir():
			return nil
		case t&fs.ModeSymlink != 0:
			if info, serr := os.Stat(p); serr == nil && !info.Mode().IsRegular() {
				return nil // a link to a folder or a device: not a file
			}
		case !t.IsRegular():
			return nil
		}
		if g.match(rel) {
			files = append(files, file{path: p, rel: rel})
		}
		return nil
	})
	if err != nil {
		var e *clierr.Error
		if errors.As(err, &e) {
			return nil, e
		}
		e = clierr.New(clierr.IO, "Could not list "+dir+".")
		e.Fix = "Check that " + dir + " is a folder you can read, then run the same command."
		return nil, e
	}
	sort.Slice(files, func(i, j int) bool { return files[i].rel < files[j].rel })
	return files, nil
}

// destination is get_destination_folder: folder, then the directory's own name (dirName, ""
// with -e), then the folders of rel, joined with "/" and trimmed of "/" at both ends. rel ""
// gives the destination of the directory's top level.
func destination(folder, dirName, rel string) string {
	parts := []string{folder}
	if dirName != "" {
		parts = append(parts, dirName)
	}
	if sub := path.Dir(rel); rel != "" && sub != "." {
		parts = append(parts, strings.Split(sub, "/")...)
	}
	return strings.Trim(strings.Join(parts, "/"), "/")
}

// defaults are the old upload options before -o and -O: the folder mode's defaults with
// resource_type auto, then raw_transformation and upload_preset (None when not given), then the
// destination, which the caller keeps -o and -O from replacing.
func (o *Options) defaults(mode assets.FolderMode, dest string) []transport.Pair {
	d := []transport.Pair{{Key: "resource_type", Value: "auto"}}
	if mode == assets.FolderDynamic {
		d = append(d, transport.Pair{Key: "use_filename_as_display_name", Value: true})
	} else {
		d = append(d,
			transport.Pair{Key: "use_filename", Value: true},
			transport.Pair{Key: "unique_filename", Value: false},
			transport.Pair{Key: "invalidate", Value: true})
	}
	d = append(d,
		transport.Pair{Key: "raw_transformation", Value: noneIfEmpty(o.Transformation)},
		transport.Pair{Key: "upload_preset", Value: noneIfEmpty(o.Preset)},
		transport.Pair{Key: folderKey(mode), Value: dest})
	return d
}

// PresetNotReflected is a dry run's warning when the uploads name a preset: upload_dir does not
// read it (cld upload --dry-run does), so the rows show the plan without its settings.
func PresetNotReflected(name string) string {
	return "The upload preset " + name + " is not read, so its settings are not reflected in this dry run " +
		"(public IDs, folders, overwrite); a real upload applies them."
}

// presetOf is the preset the uploads name (-p, or -o upload_preset), "" when none.
func presetOf(plans []plan) string {
	for _, p := range plans {
		for _, x := range p.params {
			if x.Key == "upload_preset" {
				if s, ok := x.Value.(string); ok && s != "" {
					return s
				}
			}
		}
	}
	return ""
}

// folderKey is the destination's option: folder in fixed mode, asset_folder in dynamic mode.
func folderKey(mode assets.FolderMode) string {
	if mode == assets.FolderDynamic {
		return "asset_folder"
	}
	return "folder"
}

func noneIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// plan builds one file's upload parameters. The old code merged the destination over -o and -O
// ({**options, **folder_options}), so a -o or -O for the destination's own key is dropped.
func (o *Options) plan(mode assets.FolderMode, dest, rel string) (plan, error) {
	key := folderKey(mode)
	without := func(pairs assets.OldPairs) [][2]string {
		out := make([][2]string, 0, len(pairs))
		for _, kv := range pairs {
			if kv[0] != key {
				out = append(out, kv)
			}
		}
		return out
	}
	params, rt, err := compat.OldUploadOptions(o.defaults(mode, dest), without(o.Raw), without(o.Parsed))
	if err != nil {
		return plan{}, err
	}
	p := plan{params: params, resourceType: rt, dest: dest}
	if mode == assets.FolderFixed {
		// Read from what the upload sends: -o and -O that only restate a default (use_filename
		// true, the folder) keep the ID known; ones that name it (a preset, public_id_prefix, ...)
		// make it unknowable.
		p.plannedID, p.plannedType, p.plannedDelivery = assets.PlanFromParams(path.Base(rel), rt, params)
	}
	return p, nil
}

// failedCount is how many items failed.
func failedCount(items []output.ItemOutcome) int {
	n := 0
	for _, it := range items {
		if !it.OK {
			n++
		}
	}
	return n
}

// outcome is the run's sentence: "Uploaded 12 files from ./shoes to products/shoes in cloud.",
// "Uploaded 10 of 12 files ...; 2 failed.", or "Would upload ..." in a dry run.
func outcome(items []output.ItemOutcome, dir, dest, cloud string, dryRun bool) string {
	n := len(items)
	failed := failedCount(items)
	verb := "Uploaded"
	if dryRun {
		verb = "Would upload"
	}
	where := " to " + cloud
	if dest != "" {
		where = " to " + dest + " in " + cloud
	}
	if failed == 0 {
		return fmt.Sprintf("%s %s from %s%s.", verb, assets.Plural(n, "file", "files"), dir, where)
	}
	return fmt.Sprintf("%s %d of %s from %s%s; %d failed.", verb, n-failed, assets.Plural(n, "file", "files"), dir, where, failed)
}

// retryTip says what running again does, which depends on the folder mode.
func retryTip(mode assets.FolderMode) string {
	if mode == assets.FolderDynamic {
		// Observed (dynamic folder mode): each upload gets a random public ID and
		// display_name = the file name without its extension, so a second run made a second asset
		// of every file.
		return "Running the same command again uploads every file again: in dynamic folder mode, files already uploaded get a second asset."
	}
	return "Run the same command again to retry the failed files; files already uploaded are replaced under the same public IDs."
}
