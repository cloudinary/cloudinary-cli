// Package synccmd is the `cld sync <local_folder> <cloudinary_folder> --push|--pull` command:
// it keeps a local folder
// and a Cloudinary folder in step, with the old CLI's flags (cloudinary_cli 1.18,
// modules/sync.py) and the matching rules of internal/core/syncplan.
//
// Steps:
//
//  1. The flags and both arguments are checked before anything is read or sent: exactly one of
//     --push and --pull, -F and -K not together, -w at least 1, -D from 1 to 100, -fm and -st
//     among their choices, -o and -O valid upload options that do not swallow a flag of cld.
//     Push needs the local folder; pull creates it when missing (not in a dry run). A local
//     folder named through a symbolic link is used as the folder it points to.
//  2. The folder mode (-fm, else GET config?settings=true), the local walk, the `.cld-sync` name
//     map, the sync record (under the user cache directory, cld/sync/), and the remote listing:
//     the Search API, every page, with the request the old CLI sent (an answer without a
//     resources list is API, never an empty folder). The record only bridges the search index
//     delay: assets its recent entries name (syncplan.RecordWindow) that search does not list
//     yet, or lists with content this machine's uploads replaced (the index has not caught up
//     with a replacement), are fetched with GET resources/by_asset_ids, 100 per call, and count
//     only where this sync put them and, for a listed one, at the version its upload made;
//     otherwise a listed asset's etag decides. Then the plan (syncplan.Build). A pull from a
//     folder that lists nothing asks the folders search whether the folder exists; when it does
//     not, there is nothing to do and nothing local is touched.
//     In fixed folder mode, an upload whose public ID something else keeps through the run (another
//     upload: a.jpg and a.png, "a b.jpg" and a_b.jpg; an asset in sync, in conflict, or kept by -K
//     or by keep at the prompt) stops the run with CONFLICT before anything is written, dry run
//     included. In dynamic folder mode the same check runs when -o, -O or the upload preset
//     (read once) name new uploads after their files (use_filename on with unique_filename off,
//     or a public_id): their public IDs are planned as observed (dynamic.go), and an option
//     sync cannot plan with stops the run with USAGE. Such uploads are sent with overwrite off,
//     so an asset sync does not list that has the public ID is kept and the file fails with
//     CONFLICT. A changed file's replacement leaves off the options that would send it to
//     another asset (folder, the prefix options); what cannot be left off is USAGE.
//     An upload over an asset whose deletion failed is not sent.
//  3. A sync.plan progress event gives the counts.
//  4. Files only on the receiving side: kept with -K, deleted with -F or --yes, asked about on a
//     terminal (yes, keep or cancel), and otherwise USAGE before anything is changed. Remote
//     assets are deleted in chunks of -D per resource type and type, with invalidate; local
//     files are removed, then the folders this run emptied (never the local folder itself, and
//     never a folder that was empty before). When the sending side is empty the warning says
//     everything on the receiving side goes.
//     Deletions come before transfers, as in the old CLI.
//  5. Uploads (push) or downloads (pull) run on -w workers. An upload goes through the upload
//     engine (parts above 20 MB, resumable) with the old upload options, -o and -O merged in
//     and the folder option last (-o public_id with more than one file is USAGE). In dynamic
//     folder mode a changed file replaces the asset it matched when that asset is still in the
//     folder the file maps to (public_id, overwrite, and invalidate unless -o or -O set it), so
//     no second asset is made and the CDN drops the old copy. An empty (0-byte) local file is
//     never sent, dry run included: it is a failed item (USAGE) saying so. Without -H,
//     an asset whose local path would be hidden is skipped on both sides. A download fetches the
//     stored original through the signed Admin download address (cldurl.PrivateDownloadURL,
//     declared secret before the request),
//     checks its MD5 against the asset's etag, and renames a temporary file into place inside
//     the local folder.
//  6. One outcome per item acted on, failed or in conflict, deletions first, then the rest by
//     name; files already in sync are counted, not listed.
//
// --dry-run reads (folder mode, search, by_asset_ids) but uploads, deletes, downloads and
// writes nothing, locally or remotely, and asks nothing.
//
// Arguments: the local folder and the Cloudinary folder (exactly two).
package synccmd

import (
	"bytes"
	"context"
	"crypto/md5" //nolint:gosec // MD5 is the service's etag, not a security use
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/compat"
	uploadcmd "github.com/cloudinary/cloudinary-cli/v2/internal/commands/upload"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/cldurl"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/interact"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/sign"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/syncplan"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
	engine "github.com/cloudinary/cloudinary-cli/v2/internal/core/upload"
)

// Use is the command's usage line.
const Use = "sync <local_folder> <cloudinary_folder>"

// Short is the command's one-line summary.
const Short = "Keep a local folder and a Cloudinary folder in step (--push or --pull)."

// Long is the command's help text.
const Long = "Push uploads new and changed files; pull downloads them. A file is in sync when its MD5\n" +
	"equals the asset's etag. Files only on the receiving side are deleted with -F or --yes,\n" +
	"kept with -K, and asked about on a terminal. A changed file that replaces an existing asset\n" +
	"is sent with invalidate, so the CDN stops serving the old copy; that can take a few minutes.\n" +
	"-O invalidate false skips it. An empty (0-byte) file is never uploaded: it is a failed item.\n" +
	"\n" +
	"Matching: the folder mode is the product environment's setting, which sync asks the service\n" +
	"for at the start of a run. In fixed folder mode an upload's public ID is the Cloudinary folder\n" +
	"plus the file's path in the local folder, without its extension (raw files keep it) and\n" +
	"cleaned up by the service (my pic.jpg becomes my_pic); a file matches the asset with that\n" +
	"public ID and format. In dynamic folder mode the service gives each upload a random public ID,\n" +
	"and a file matches by asset folder and display name (the file name), never by public ID.\n" +
	"Delivery URLs carry that random ID: take it from the public_id column of the sync output, or\n" +
	"from cld ls or cld search. Options that name uploads after their files (-o use_filename true\n" +
	"-o unique_filename false) give fixed public IDs instead: sync then checks them for collisions\n" +
	"before uploading, as in fixed folder mode."

// MinArgs and MaxArgs bound the positional arguments: the local folder and the Cloudinary folder.
const (
	MinArgs = 2
	MaxArgs = 2
)

// Defaults and limits.
const (
	DefaultWorkers           = 30
	DefaultDeletionBatchSize = 30
	MaxDeletionBatchSize     = 100
	// ConfirmBatchSize is how many asset IDs one resources/by_asset_ids call checks.
	ConfirmBatchSize = 100
	// recordSaveEvery is how many uploads go by between saves of the sync record.
	recordSaveEvery = 20
)

// The fields each item adds to the batch outcome.
const (
	FieldAction   = "action"
	FieldPublicID = "public_id"
	FieldBytes    = "bytes"
)

// The values of the action field.
const (
	ActionUploaded      = "uploaded"
	ActionDownloaded    = "downloaded"
	ActionDeleted       = "deleted"
	ActionKept          = "kept"
	ActionConflict      = "conflict"
	ActionSkipped       = "skipped"
	ActionWouldUpload   = "would upload"
	ActionWouldDownload = "would download"
	ActionWouldDelete   = "would delete"
)

// Progress events: EventPlan once the plan is made (upload, download, delete, in_sync,
// conflict, kept), EventItem after each deletion chunk or transfer (done, total), EventCancelled
// when Ctrl-C ends the run (done, total). The upload engine adds its own.
const (
	EventPlan      = "sync.plan"
	EventItem      = "sync.item"
	EventCancelled = "sync.cancelled"
)

// Examples returns example command lines for help, as a new slice.
func Examples() []string {
	return []string{
		"cld sync images products --push -K",
		"cld sync images products --push --dry-run",
		"cld sync backup products --pull -K",
		"cld sync images web --push -F -w 10 -o tags synced",
	}
}

// Fields returns the declared field names of each item, in order: id, ok, error, action,
// public_id, bytes.
func Fields() []string {
	return append(output.BatchFields(), FieldAction, FieldPublicID, FieldBytes)
}

// OldShortFlags maps the old CLI's multi-letter short flags, which pflag cannot declare, to the
// long flags the integration layer rewrites them to before parsing.
func OldShortFlags() map[string]string {
	return map[string]string{"-fm": "--folder-mode", "-st": "--status"}
}

// OldTwoValueFlags maps the flags that took two values in the old CLI (-o KEY VALUE and
// -O KEY VALUE) to the long flag they become. The integration pre-pass rewrites
// "<flag> KEY VALUE" to "<long flag> KEY<assets.OldPairSep>VALUE" (assets.JoinOldPair).
func OldTwoValueFlags() map[string]string {
	return map[string]string{
		"-o": "--optional_parameter", "--optional_parameter": "--optional_parameter",
		"--optional-parameter": "--optional_parameter",
		"-O":                   "--optional_parameter_parsed", "--optional_parameter_parsed": "--optional_parameter_parsed",
		"--optional-parameter-parsed": "--optional_parameter_parsed",
	}
}

// Options are the command's own flags.
type Options struct {
	// Push is --push: upload what is new or changed.
	Push bool
	// Pull is --pull: download what is new or changed.
	Pull bool
	// IncludeHidden is -H, --include-hidden: also sync hidden files and folders.
	IncludeHidden bool
	// Workers is -w, --concurrent_workers: transfers at once (default 30, at least 1).
	Workers int
	// Force is -F, --force: delete what exists only on the receiving side without asking.
	Force bool
	// KeepUnique is -K, --keep-unique: keep what exists only on the receiving side.
	KeepUnique bool
	// DeletionBatchSize is -D, --deletion-batch-size: assets per delete request (1 to 100).
	DeletionBatchSize int
	// FolderMode is -fm, --folder-mode: fixed or dynamic; "" asks the service.
	FolderMode string
	// Status is -st, --status: all, active or pending; "" sends none (the service's default).
	Status string
	// Optional is -o, --optional_parameter KEY VALUE: an upload option, as a string.
	Optional assets.OldPairs
	// OptionalParsed is -O, --optional_parameter_parsed KEY VALUE: an upload option, typed.
	OptionalParsed assets.OldPairs

	// beforePlace, when set (tests), runs in place between the read-only check and the hard
	// link that puts a new file in place: what another program could do in that window.
	beforePlace func(dest string)

	// CacheDir is the user cache directory the sync record lives under (cld/sync/) and the
	// upload engine keeps its sessions under (cld/uploads/); not a flag. "" finds it from the
	// run's environment as cld upload does; when there is none, no record is kept.
	CacheDir string

	// threshold and partSize replace the upload engine's; tests use them.
	threshold, partSize int64
}

// BindFlags adds the command's flags to fs, bound to o. Each long flag has a "-" spelling
// (shown in help) and, where the old CLI spelt it with "_" or the other way, that spelling too
// (hidden).
func BindFlags(fs *pflag.FlagSet, o *Options) {
	spell := func(name string) (shown, alt string) {
		shown = strings.ReplaceAll(name, "_", "-")
		if alt = strings.ReplaceAll(name, "-", "_"); alt == shown {
			alt = ""
		}
		return shown, alt
	}
	boolean := func(p *bool, name, short, usage string) {
		shown, alt := spell(name)
		fs.BoolVarP(p, shown, short, false, usage)
		if alt != "" {
			fs.BoolVar(p, alt, false, usage)
			_ = fs.MarkHidden(alt)
		}
	}
	value := func(v pflag.Value, name, short, usage string) {
		shown, alt := spell(name)
		fs.VarP(v, shown, short, usage)
		if alt != "" {
			fs.Var(v, alt, usage)
			_ = fs.MarkHidden(alt)
		}
	}
	str := func(p *string, name, usage string, hidden bool) {
		shown, alt := spell(name)
		fs.StringVar(p, shown, "", usage)
		if hidden {
			_ = fs.MarkHidden(shown)
		}
		if alt != "" {
			fs.StringVar(p, alt, "", usage)
			_ = fs.MarkHidden(alt)
		}
	}
	boolean(&o.Push, "push", "", "Upload new and changed files from the local folder")
	boolean(&o.Pull, "pull", "", "Download new and changed files from the Cloudinary folder")
	boolean(&o.IncludeHidden, "include-hidden", "H", "Also sync hidden files and folders")
	o.Workers = DefaultWorkers
	value(&assets.SetInt{P: &o.Workers}, "concurrent_workers", "w", "Transfers at once (at least 1)")
	boolean(&o.Force, "force", "F", "Delete files that exist only on the receiving side without asking")
	boolean(&o.KeepUnique, "keep-unique", "K", "Keep files that exist only on the receiving side")
	o.DeletionBatchSize = DefaultDeletionBatchSize
	value(&assets.SetInt{P: &o.DeletionBatchSize}, "deletion-batch-size", "D", "Remote assets per delete request, 1 to 100")
	str(&o.FolderMode, "folder-mode", "Folder `mode`, fixed or dynamic, instead of the product environment's (old -fm)", true)
	str(&o.Status, "status", "Only assets with this `status`: all, active or pending (old -st)", false)
	value(&o.Optional, "optional_parameter", "o", "Send an upload option `KEY VALUE` as a string; repeatable")
	value(&o.OptionalParsed, "optional_parameter_parsed", "O", "Send an upload option `KEY VALUE`, its value read as JSON or a boolean; repeatable")
}

// Run syncs args[0] (the local folder) and args[1] (the Cloudinary folder) and returns one
// outcome per item acted on, failed or in conflict. It never writes to a stream: progress goes
// through rc.Progress and the one question through interact.
func (o *Options) Run(rc *runctx.Context, args []string) (output.Result, error) {
	if err := o.check(args); err != nil {
		return output.Result{}, err
	}
	r := &run{o: o, rc: rc, ctx: rc.Context(), local: args[0], remote: strings.Trim(args[1], "/"),
		dryRun: rc.Options.DryRun, push: o.Push}
	return r.do()
}

// check validates the flags and arguments before anything is read or sent.
func (o *Options) check(args []string) error {
	if len(args) != 2 {
		return assets.UsageError("Sync needs a local folder and a Cloudinary folder.",
			"Pass both, the local folder first, for example ./shoes products/shoes --push.")
	}
	if o.Push == o.Pull {
		return assets.UsageError("Pass exactly one of --push and --pull.",
			"Add --push to upload local changes, or --pull to download remote ones.")
	}
	if o.Force && o.KeepUnique {
		return assets.UsageError("--force and --keep-unique cannot be used together.",
			"Pass --force to delete files that exist only on the receiving side, or --keep-unique to keep them.")
	}
	if o.Workers < 1 {
		return assets.UsageError(fmt.Sprintf("-w %d is not a number of workers.", o.Workers),
			"Pass -w with 1 or more, for example -w 10.")
	}
	if o.DeletionBatchSize < 1 || o.DeletionBatchSize > MaxDeletionBatchSize {
		return assets.UsageError(fmt.Sprintf("-D %d is not a deletion batch size from 1 to %d.", o.DeletionBatchSize, MaxDeletionBatchSize),
			fmt.Sprintf("Pass -D with a number from 1 to %d.", MaxDeletionBatchSize))
	}
	if o.FolderMode != "" {
		o.FolderMode = strings.ToLower(o.FolderMode)
		if err := assets.CheckChoice(assets.FolderModeFlag, o.FolderMode, assets.FolderModes()...); err != nil {
			return err
		}
	}
	if o.Status != "" {
		o.Status = strings.ToLower(o.Status)
		if err := assets.CheckChoice("-st", o.Status, Statuses...); err != nil {
			return err
		}
	}
	if err := assets.CheckOldPairs(o.Optional, o.OptionalParsed); err != nil {
		return err
	}
	if len(o.Optional) > 0 || len(o.OptionalParsed) > 0 {
		if _, _, err := compat.OldUploadOptions(nil, o.Optional, o.OptionalParsed); err != nil {
			return err
		}
	}
	if args[0] == "" {
		return assets.UsageError("The local folder is empty.", "Pass a local folder, for example ./shoes.")
	}
	if lst, lerr := os.Lstat(args[0]); lerr == nil && lst.Mode()&fs.ModeSymlink != 0 {
		if _, serr := os.Stat(args[0]); serr != nil {
			return assets.UsageError("The local folder "+args[0]+" is a symbolic link that points at nothing.",
				"Point the link at an existing folder, or pass the folder itself.")
		}
	}
	st, err := os.Stat(args[0])
	switch {
	case err == nil && !st.IsDir():
		return assets.UsageError(args[0]+" is not a folder.", "Pass the local folder to sync, not a file.")
	case err != nil && errors.Is(err, fs.ErrNotExist) && o.Push:
		return assets.UsageError("The local folder "+args[0]+" does not exist.",
			"Check the path; push needs an existing folder to upload from.")
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		e := clierr.New(clierr.IO, "Could not read the local folder "+args[0]+".")
		e.Fix = "Check the folder's path and permissions, then run the same command."
		return e
	}
	return nil
}

// run is the state of one sync.
type run struct {
	o       *Options
	rc      *runctx.Context
	ctx     context.Context
	local   string
	remote  string
	rootAbs string
	dryRun  bool
	push    bool

	creds config.Credentials
	cl    *transport.Client
	mode  syncplan.Mode

	files    []syncplan.LocalFile
	problems map[string]string // key → the problem file's relative path

	// dirMu is held for reading from creating a download's folders to putting its temporary
	// file in them, and for writing while a failed download removes the folders it created.
	dirMu sync.RWMutex

	recMu sync.Mutex
	// newMu makes a download's check that nothing answers to a new file's name, and its
	// rename into place, one step among the workers (download).
	newMu   sync.Mutex
	rec     *syncplan.Record
	recPath string
	recNew  int // record entries put since the last save

	warnings []string
	// preset is what a dynamic-folder-mode run read of -o upload_preset; nil when none.
	preset *dynPreset
	// names is the name map as the plan used it, and loadedNames the .cld-sync map as read
	// (keys and values as written): see mappedName.
	names, loadedNames syncplan.NameMap
}

// row is one item's outcome while the result is built.
type row struct {
	id       string
	err      *output.ItemError
	action   any
	publicID any
	bytes    any
	// invalidated is set on an upload that replaces an existing asset and invalidates its
	// cached copies (or, in a dry run, would): counted in the outcome, not an item field.
	invalidated bool
	// inSync is set on an upload that found the file already stored: counted, not listed.
	inSync bool
}

func (w row) outcome() output.ItemOutcome {
	return output.ItemOutcome{ID: w.id, OK: w.err == nil, Error: w.err, Fields: []output.Field{
		{Name: FieldAction, Value: w.action}, {Name: FieldPublicID, Value: w.publicID}, {Name: FieldBytes, Value: w.bytes},
	}}
}

func (r *run) do() (output.Result, error) {
	var err error
	if r.creds, err = r.rc.Credentials(); err != nil {
		return output.Result{}, err
	}
	if r.o.Pull && r.creds.SignIn != "" {
		// Pull fetches each original through a private download address signed with the secret.
		return output.Result{}, config.NeedsSecret(r.creds, "Pulling with cld sync", "use --push")
	}
	if r.cl, err = r.rc.Client(); err != nil {
		return output.Result{}, err
	}
	fm, err := assets.ResolveFolderMode(r.ctx, r.cl, r.creds.CloudName, r.o.FolderMode)
	if err != nil {
		return output.Result{}, err
	}
	r.mode = syncplan.Mode(fm)
	// The local folder with every link resolved, the folder itself included: the walk, the
	// record's key and every path written or deleted use this one root.
	if r.rootAbs, err = syncplan.ResolveRoot(r.local); errors.Is(err, syncplan.ErrNoRoot) && !r.push {
		r.rootAbs, err = filepath.Abs(r.local) // pull creates it
	}
	if err != nil {
		var ce *clierr.Error
		if errors.As(err, &ce) {
			return output.Result{}, ce
		}
		e := clierr.New(clierr.IO, "Could not resolve the local folder "+r.local+".")
		e.Fix = "Check the folder's path, then run the same command."
		return output.Result{}, e
	}

	files, dirs, problems, err := syncplan.WalkAll(r.local, r.o.IncludeHidden)
	if err != nil && (!errors.Is(err, syncplan.ErrNoRoot) || r.push) {
		return output.Result{}, err
	}
	r.files = files
	r.problems = map[string]string{}
	for _, p := range problems {
		r.problems[syncplan.Key(p.Rel)] = p.Rel
	}
	nameMap, nmWarning := syncplan.LoadNameMap(r.local)
	if nmWarning != "" {
		r.warnings = append(r.warnings, nmWarning)
	}
	if cache := r.o.cacheDir(r.rc); cache != "" {
		r.recPath = syncplan.RecordPath(cache, r.creds.CloudName, r.remote, r.rootAbs)
		r.rec = syncplan.LoadRecord(r.recPath, r.creds.CloudName, r.remote, r.rootAbs)
	}

	listing, err := r.list()
	if err != nil {
		return output.Result{}, err
	}
	if !r.push && len(listing) == 0 && r.remote != "" {
		exists, err := r.folderExists()
		if err != nil {
			return output.Result{}, err
		}
		if !exists {
			res := output.Batch()
			res.DryRun = r.dryRun
			res.Warnings = r.warnings
			res.OutcomeSaysEmpty = true
			res.Outcome = fmt.Sprintf("The Cloudinary folder %s does not exist in %s; nothing to pull.", r.remote, r.creds.CloudName)
			return res, nil
		}
	}
	confirmed, err := r.confirm(listing)
	if err != nil {
		return output.Result{}, err
	}
	dir := syncplan.Pull
	if r.push {
		dir = syncplan.Push
	}
	in := syncplan.Input{
		Direction: dir, Mode: r.mode, RemoteFolder: r.remote, Local: files, LocalDirs: dirs, Problems: problems,
		Remote: listing, NameMap: nameMap, Record: r.rec, Confirmed: confirmed, Now: r.now(),
		IncludeHidden: r.o.IncludeHidden, GOOS: r.rc.GOOSName(),
	}
	// Where the local folder's file system keeps names that differ only in Unicode
	// normalisation as one file (macOS), such names are grouped like letter case. The answer
	// comes from reading only (fsname): planning and dry runs write nothing.
	in.FoldUnicode = r.rc.FileNames().Folding(r.rootAbs).Unicode
	plan, err := syncplan.Build(in)
	if err != nil {
		return output.Result{}, err
	}
	r.names, r.loadedNames = plan.NameMap, nameMap
	if n := len(plan.DuplicateNames); n > 0 {
		r.warnings = append(r.warnings, fmt.Sprintf("The Cloudinary folder %s contains %s.",
			r.remoteName(), assets.Plural(n, "duplicate asset name", "duplicate asset names")))
	}

	var dels, rest []syncplan.Item
	inSync := 0
	for _, it := range plan.Items {
		switch it.Action {
		case syncplan.DeleteRemote, syncplan.DeleteLocal:
			dels = append(dels, it)
		case syncplan.InSync:
			inSync++
		default:
			rest = append(rest, it)
		}
	}

	// -o public_id names one asset: with more than one file to upload, every file would land on
	// it, each replacing the last.
	// Only files that are sent count: an empty file never is.
	if counts := plan.Counts[syncplan.Upload] - emptyUploads(rest); counts > 1 {
		if flag := assets.PublicIDOption(r.o.Optional, r.o.OptionalParsed); flag != "" {
			return output.Result{}, assets.UsageError(
				fmt.Sprintf("%s public_id names one asset, but sync would upload %d files.", flag, counts),
				"Drop "+flag+" public_id; each file gets its own public ID.")
		}
	}
	// Dynamic folder mode: the preset is read once; options that name uploads in a way sync
	// cannot plan, or that would send a changed file's replacement to another asset, stop the
	// run.
	r.readPreset(plan)
	if e := r.dynamicNamingRefusal(plan); e != nil {
		return output.Result{}, e
	}
	// Collisions with the assets a run keeps: with -K checked now, with the prompt's answer again
	// below, in both cases before anything is written.
	if e := r.publicIDCollisions(plan, r.o.KeepUnique); e != nil {
		return output.Result{}, e
	}
	if n := plan.Counts[syncplan.Skip]; n > 0 {
		was := assets.Plural(n, "asset was", "assets were")
		if r.dryRun {
			was = assets.Plural(n, "asset would be", "assets would be")
		}
		r.warnings = append(r.warnings, fmt.Sprintf("%s skipped: the local path would be hidden. Pass -H to sync hidden files.", was))
	}

	// Deletions: keep, delete or stop, decided before anything changes.
	keep := r.o.KeepUnique
	// Everything on the receiving side would go: say so plainly, in the question and the result.
	var wipe string
	if len(dels) > 0 && !keep {
		removes := "this removes"
		if r.dryRun {
			removes = "a real run would remove"
		}
		switch {
		case r.push && len(files) == 0 && len(problems) == 0:
			wipe = fmt.Sprintf("The local folder has no files: %s all %s in %s.",
				removes, assets.Plural(len(dels), "asset", "assets"), r.remoteName())
		case !r.push && len(listing) == 0:
			wipe = fmt.Sprintf("The Cloudinary folder %s lists no assets: %s all %s in %s.",
				r.remoteName(), removes, assets.Plural(len(dels), "file", "files"), r.local)
		}
		if wipe != "" {
			r.warnings = append(r.warnings, wipe)
		}
	}
	if len(dels) > 0 && !keep && !r.dryRun && !r.o.Force && !r.rc.Options.Yes {
		side := "remote"
		if !r.push {
			side = "local"
		}
		what := fmt.Sprintf("Sync would delete %s that exist only on the %s side", assets.Plural(len(dels), "file", "files"), side)
		if len(dels) == 1 {
			what = "Sync would delete 1 file that exists only on the " + side + " side"
		}
		if !interact.Interactive(r.rc) {
			return output.Result{}, assets.UsageError(what+".", "Pass --force to delete them, or --keep-unique to keep them.")
		}
		question := what + ". Delete them?"
		if wipe != "" {
			question = wipe + " " + question
		}
		choice, err := interact.Choose(r.rc, question, []string{"yes", "keep", "cancel"}, "--force or --keep-unique")
		if err != nil {
			return output.Result{}, err
		}
		switch choice {
		case "keep":
			keep = true
			if e := r.publicIDCollisions(plan, true); e != nil {
				return output.Result{}, e
			}
		case "cancel":
			res := output.Batch()
			res.Warnings = r.warnings
			res.OutcomeSaysEmpty = true
			res.Outcome = "Nothing changed."
			return res, nil
		}
	}

	counts := plan.Counts
	nDel, nKept := len(dels), 0
	if keep {
		nDel, nKept = 0, len(dels)
	}
	r.rc.Progress(EventPlan,
		output.Field{Name: "upload", Value: counts[syncplan.Upload] - emptyUploads(rest)},
		output.Field{Name: "download", Value: counts[syncplan.Download]},
		output.Field{Name: "delete", Value: nDel},
		output.Field{Name: "in_sync", Value: inSync},
		output.Field{Name: "conflict", Value: counts[syncplan.Conflict]},
		output.Field{Name: "kept", Value: nKept},
	)

	if r.dryRun {
		return r.dryResult(dels, rest, keep, inSync), nil
	}

	if !r.rc.Options.TimeoutSet {
		r.cl.DefaultTimeout = 0 // a transfer can take as long as it needs
	}
	if !r.push {
		// Pull creates the local folder when it is missing.
		if err := os.MkdirAll(r.rootAbs, 0o755); err != nil {
			e := clierr.New(clierr.IO, "Could not create the local folder "+r.local+".")
			e.Fix = "Check the path and the permissions of its parent folder, then run the same command."
			return output.Result{}, e
		}
	}
	total := len(dels)
	for _, it := range rest {
		if (it.Action == syncplan.Upload || it.Action == syncplan.Download) && !emptyUpload(it) {
			total++
		}
	}

	// Deletions first, as the old CLI did.
	var rows []row
	var stop *clierr.Error
	switch {
	case keep:
		for _, it := range dels {
			rows = append(rows, r.keptRow(it))
		}
	case r.push:
		var interrupted bool
		rows, stop, interrupted = r.deleteRemote(dels)
		if interrupted {
			return output.Result{}, r.cancelled(len(rows), total)
		}
		// Not interrupted: one row per deletion, in order. An asset that is still there must not
		// be replaced by an upload planned on the assumption it was gone.
		var failed []*syncplan.RemoteAsset
		for i, w := range rows {
			if w.err != nil {
				failed = append(failed, dels[i].Remote)
			}
		}
		r.blockedUploads(rest, failed)
	default:
		rows = r.deleteLocal(dels)
		if r.ctx.Err() != nil {
			return output.Result{}, r.cancelled(len(rows), total)
		}
	}

	// Then transfers.
	var transfers []syncplan.Item
	for _, it := range rest {
		if (it.Action == syncplan.Upload || it.Action == syncplan.Download) && !emptyUpload(it) {
			transfers = append(transfers, it)
		}
	}
	total = len(dels) + len(transfers) // uploads blocked by a failed deletion are not sent
	results := make(map[int]row, len(transfers))
	uploaded := map[string]string{}
	if stop == nil {
		var interrupted bool
		var done int
		stop, interrupted, done = r.transfer(transfers, results, uploaded, len(rows), total)
		if interrupted {
			r.saveRecord()
			return output.Result{}, r.cancelled(len(rows)+done, total)
		}
	}
	idx := 0
	for _, it := range rest {
		switch it.Action {
		case syncplan.Conflict:
			rows = append(rows, r.conflictRow(it))
			continue
		case syncplan.Skip:
			rows = append(rows, r.skippedRow(it))
			continue
		}
		if emptyUpload(it) {
			rows = append(rows, r.emptyRow(it))
			continue
		}
		w, ok := results[idx]
		if !ok {
			w = notSentRow(it, stop)
		}
		idx++
		if w.inSync {
			inSync++
			continue
		}
		rows = append(rows, w)
	}

	if r.push {
		if !r.recordAll(plan) {
			r.saveRecord()
		}
		if counts[syncplan.Upload] > 0 {
			if next, write := syncplan.NextNameMap(plan.NameMap, r.files, uploaded); write {
				if err := syncplan.SaveNameMap(r.local, next); err != nil {
					r.warnings = append(r.warnings, "The name map "+syncplan.MetaFile+" was not updated: "+errMessage(err))
				}
			}
		}
	}
	return r.result(rows, stop, inSync), nil
}

// publicIDCollisions is CONFLICT when an upload would get a public ID (in its resource type and
// delivery type) that something else has when the run ends: another upload (use_filename keeps
// only the name without an image's or video's extension, cleaned up by the service: a.jpg and
// a.png, "a b.jpg" and a_b.jpg), an asset in sync with a local file, an asset left alone as a
// conflict, or, when keep is true, an asset only on the remote side that the run keeps (-K, or
// keep at the prompt). An asset that is deleted first is not counted: deleting then uploading is
// what a push does. It runs before anything is deleted or uploaded, dry run included. In dynamic
// folder mode see dynamicCollisions.
func (r *run) publicIDCollisions(plan syncplan.Plan, keep bool) *clierr.Error {
	if r.mode != syncplan.ModeFixed {
		return r.dynamicCollisions(plan, keep)
	}
	var planned []assets.PlannedUpload
	for _, it := range plan.Items {
		switch {
		case it.Action == syncplan.Upload:
			if u, ok := r.plannedUpload(it); ok {
				planned = append(planned, u)
			}
		case it.Remote == nil:
		case it.Action == syncplan.InSync && it.Local != nil:
			planned = append(planned, existing(it.Remote, fmt.Sprintf("in sync with %q", it.Local.Rel)))
		case it.Action == syncplan.Conflict:
			planned = append(planned, existing(it.Remote, "left alone as a conflict"))
		case it.Action == syncplan.DeleteRemote && keep:
			planned = append(planned, existing(it.Remote, "only in Cloudinary; this run keeps it"))
		}
	}
	return assets.PublicIDCollisions(planned)
}

// plannedUpload is where the upload of it lands: ok is false when that cannot be known. In
// fixed folder mode, from the parameters (assets.PlanFromParams: options that name the asset
// make it unknown); in dynamic folder mode see dynPlan (a replacement is not counted here).
func (r *run) plannedUpload(it syncplan.Item) (assets.PlannedUpload, bool) {
	if it.Action != syncplan.Upload || it.Local == nil || emptyUpload(it) {
		return assets.PlannedUpload{}, false
	}
	if r.mode != syncplan.ModeFixed {
		if r.mode != syncplan.ModeDynamic || replaces(it) {
			return assets.PlannedUpload{}, false
		}
		p := r.dynPlan(it)
		return p.upload, p.upload.PublicID != ""
	}
	params, rt, err := r.uploadParams(it)
	if err != nil {
		return assets.PlannedUpload{}, false // the upload fails on its own
	}
	id, typ, delivery := assets.PlanFromParams(filepath.Base(it.Local.Abs), rt, params)
	if id == "" {
		return assets.PlannedUpload{}, false
	}
	return assets.PlannedUpload{File: it.Local.Rel, ResourceType: typ, DeliveryType: delivery, PublicID: id}, true
}

// existing is an asset that keeps its public ID through the run, for publicIDCollisions.
func existing(a *syncplan.RemoteAsset, note string) assets.PlannedUpload {
	return assets.PlannedUpload{Existing: true, Note: strings.TrimSuffix(note, "."), ResourceType: a.ResourceType,
		DeliveryType: a.Type, PublicID: a.PublicID}
}

// blockedUploads turns into conflicts the uploads that would land on an asset whose deletion
// failed: the asset is still there, and the upload would replace it. failed are the assets
// deletion did not remove.
func (r *run) blockedUploads(rest []syncplan.Item, failed []*syncplan.RemoteAsset) {
	if len(failed) == 0 {
		return
	}
	type key struct{ rt, typ, id string }
	left := map[key]string{}
	for _, a := range failed {
		typ := a.Type
		if typ == "" {
			typ = "upload"
		}
		left[key{a.ResourceType, typ, a.PublicID}] = a.PublicID
	}
	for i, it := range rest {
		u, ok := r.plannedUpload(it)
		if !ok {
			continue
		}
		typ := u.DeliveryType
		if typ == "" {
			typ = "upload"
		}
		if id, hit := left[key{u.ResourceType, typ, u.PublicID}]; hit {
			rest[i].Action = syncplan.Conflict
			rest[i].Reason = fmt.Sprintf("the asset %s was not deleted, and uploading this file would replace it", id)
		}
	}
}

// cacheDir is the user cache directory: Options.CacheDir, else the run's
// (runctx.Context.CacheDir, as cld upload and the welcome screen use), or "" when there is none.
func (o *Options) cacheDir(rc *runctx.Context) string {
	if o.CacheDir != "" {
		return o.CacheDir
	}
	return rc.CacheDir()
}

// stateDir is where the upload engine keeps sessions for resuming.
func (o *Options) stateDir(rc *runctx.Context) string {
	if o.CacheDir != "" {
		return filepath.Join(o.CacheDir, "cld", "uploads")
	}
	return uploadcmd.DefaultStateDir(rc)
}

func (r *run) remoteName() string {
	if r.remote == "" {
		return "/"
	}
	return r.remote
}

// list is the remote listing: every page of the Search API request the old CLI sent.
func (r *run) list() ([]syncplan.RemoteAsset, error) {
	req := syncplan.NewSearchRequest(r.remote, r.mode, r.o.Status)
	var all []syncplan.RemoteAsset
	for {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(req); err != nil {
			return nil, clierr.New(clierr.Internal, "Could not encode the search request.")
		}
		path, err := assets.Path(r.creds.CloudName, "resources", "search")
		if err != nil {
			return nil, err
		}
		resp, err := r.cl.Do(r.ctx, transport.Request{
			Method:     http.MethodPost,
			Path:       path,
			JSONBody:   bytes.TrimSuffix(buf.Bytes(), []byte("\n")),
			Encoding:   transport.EncodingJSON,
			Auth:       transport.AuthBasic,
			Idempotent: true,
		})
		if err != nil {
			return nil, err
		}
		page, next, err := syncplan.ParseSearchPage(resp.Body)
		if err != nil {
			return nil, err
		}
		all = append(all, page...)
		if next == "" {
			return all, nil
		}
		if next == req.NextCursor {
			return nil, assets.RepeatedCursor()
		}
		req.NextCursor = next
	}
}

// folderExists asks the folders search whether the remote folder exists, as the old
// cld_folder_exists did.
func (r *run) folderExists() (bool, error) {
	body, _ := json.Marshal(map[string]string{"expression": syncplan.FolderExistsExpression(r.remote)})
	path, err := assets.Path(r.creds.CloudName, "folders", "search")
	if err != nil {
		return false, err
	}
	resp, err := r.cl.Do(r.ctx, transport.Request{
		Method:     http.MethodPost,
		Path:       path,
		JSONBody:   body,
		Encoding:   transport.EncodingJSON,
		Auth:       transport.AuthBasic,
		Idempotent: true,
	})
	if err != nil {
		return false, err
	}
	m, err := assets.Decode(resp.Body)
	if err != nil {
		return false, err
	}
	switch n := m["total_count"].(type) {
	case json.Number:
		v, _ := n.Int64()
		return v > 0, nil
	}
	list, err := assets.ListField(m, "folders")
	if err != nil {
		return false, err // an answer that does not say is not "the folder does not exist"
	}
	return len(list) > 0, nil
}

// confirm fetches by ID the assets the record's recent entries name that the listing lacks, or
// lists with content this machine's uploads replaced (Record.ConfirmIDs), for Build to check
// where they are and what they hold: the record only bridges the search index delay. Without a
// record it sends nothing. The two kinds go in separate calls. A failed read of the unlisted
// ones fails the run, as before: without them a push would upload a second asset. A failed
// read of the lagging ones (not interrupted) leaves them unconfirmed, with a warning: the
// listing decides for them, as without a record, and nothing is called in sync.
func (r *run) confirm(listing []syncplan.RemoteAsset) (map[string]syncplan.RemoteAsset, error) {
	if r.rec == nil {
		return nil, nil
	}
	unlisted, lagging := r.rec.ConfirmIDs(r.files, listing, r.now())
	found := map[string]syncplan.RemoteAsset{}
	if len(unlisted) > 0 {
		m, err := r.byAssetIDs(unlisted)
		if err != nil {
			return nil, err
		}
		maps.Copy(found, m)
	}
	if len(lagging) > 0 {
		m, err := r.byAssetIDs(lagging)
		switch {
		case err != nil && assets.Interrupted(r.ctx, err):
			return nil, err
		case err != nil:
			then := map[[2]bool]string{
				{true, false}: "their files are uploaded again", {false, false}: "their files are downloaded again",
				{true, true}: "a real run uploads their files again", {false, true}: "a real run downloads their files again",
			}[[2]bool{r.push, r.dryRun}]
			r.warnings = append(r.warnings, fmt.Sprintf("Could not check %s this machine replaced in the last %d minutes "+
				"with the service (%s), so the search listing decides for them: it may still show their earlier content, "+
				"and then %s.", assets.Plural(len(lagging), "asset", "assets"), int(syncplan.RecordWindow.Minutes()),
				errMessage(err), then))
		default:
			maps.Copy(found, m)
		}
	}
	return found, nil
}

// byAssetIDs fetches the assets with these IDs, ConfirmBatchSize per call; missing ones are
// absent from the result.
func (r *run) byAssetIDs(ids []string) (map[string]syncplan.RemoteAsset, error) {
	found := map[string]syncplan.RemoteAsset{}
	for _, batch := range assets.Batches(ids, ConfirmBatchSize) {
		path, err := assets.Path(r.creds.CloudName, "resources", "by_asset_ids")
		if err != nil {
			return nil, err
		}
		resp, err := r.cl.Do(r.ctx, transport.Request{
			Method:     http.MethodGet,
			Path:       path,
			Query:      []transport.Pair{{Key: "asset_ids", Value: batch}},
			Auth:       transport.AuthBasic,
			Idempotent: true,
		})
		if err != nil {
			return nil, err
		}
		list, _, err := syncplan.ParseSearchPage(resp.Body)
		if err != nil {
			return nil, err
		}
		for _, a := range list {
			if a.AssetID != "" {
				found[a.AssetID] = a
			}
		}
	}
	return found, nil
}

// itemID is the outcome's ID: the local file's relative path, else the planner's key.
func itemID(it syncplan.Item) string {
	if it.Local != nil {
		return it.Local.Rel
	}
	return it.Key
}

func publicID(a *syncplan.RemoteAsset) any {
	if a == nil {
		return nil
	}
	return a.PublicID
}

func remoteBytes(a *syncplan.RemoteAsset) any {
	if a == nil {
		return nil
	}
	return a.Bytes
}

func (r *run) keptRow(it syncplan.Item) row {
	w := row{id: itemID(it), action: ActionKept, publicID: publicID(it.Remote), bytes: remoteBytes(it.Remote)}
	if it.Local != nil {
		w.bytes = it.Local.Size
	}
	return w
}

// conflictRow is a failed item for a conflict: IO for a file or folder that could not be read,
// for every asset under such a folder (the planner's LocalUnreadable: one code and reason for
// them all, whatever the path), and for a remote name that cannot be written locally; CONFLICT
// otherwise; the planner's reason.
func (r *run) conflictRow(it syncplan.Item) row {
	code := clierr.Conflict
	id := itemID(it)
	if rel, bad := r.problems[it.Key]; bad && it.Local == nil && it.Remote == nil {
		code, id = clierr.IO, rel
	}
	if it.LocalUnreadable {
		code = clierr.IO
	} else if !r.push && it.Local == nil && it.Remote != nil {
		if _, err := syncplan.SafeLocalPath(r.rootAbs, it.Key); err != nil {
			code = clierr.IO
		}
	}
	w := row{id: id, action: ActionConflict, publicID: publicID(it.Remote), bytes: remoteBytes(it.Remote),
		err: &output.ItemError{Code: string(code), Message: clierr.Sentence(upperFirst(it.Reason))}}
	if it.Local != nil {
		w.bytes = it.Local.Size
	}
	return w
}

// notSentRow is the row of a transfer with no result: not attempted, with the stop's code, when
// stop ended the run before it; otherwise a failure of cld itself (INTERNAL), which the summary
// lists rather than counting it as not attempted.
func notSentRow(it syncplan.Item, stop *clierr.Error) row {
	if stop != nil {
		return row{id: itemID(it), err: &output.ItemError{Code: string(stop.Code), Message: assets.NotAttemptedMessage, NotAttempted: true}}
	}
	return row{id: itemID(it), err: &output.ItemError{Code: string(clierr.Internal), Message: "The transfer gave no result."}}
}

// emptyUpload reports whether it uploads an empty (0-byte) local file, which the service never
// accepts: it is not sent, in a dry run or a real one, and fails as emptyRow says.
func emptyUpload(it syncplan.Item) bool {
	return it.Action == syncplan.Upload && it.Local != nil && it.Local.Size == 0
}

// emptyUploads counts the items of items that emptyUpload reports.
func emptyUploads(items []syncplan.Item) int {
	n := 0
	for _, it := range items {
		if emptyUpload(it) {
			n++
		}
	}
	return n
}

// emptyRow is the failed item of an empty local file: the upload engine's own error for it (the
// one a file emptied after the plan gets, and cld upload reports), so both read the same, and
// both name the file as the row does (cld upload: the path as given; sync: its path in the
// local folder); a retry fails the same way, so no retry tip follows.
func (r *run) emptyRow(it syncplan.Item) row {
	return row{id: itemID(it), publicID: publicID(it.Remote), err: assets.ItemError(engine.EmptyFileError(it.Local.Rel))}
}

// skippedRow is an asset left alone because its local path would be hidden (no -H): a success.
func (r *run) skippedRow(it syncplan.Item) row {
	return row{id: itemID(it), action: ActionSkipped, publicID: publicID(it.Remote), bytes: remoteBytes(it.Remote)}
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// dryResult lists what the run would do.
func (r *run) dryResult(dels, rest []syncplan.Item, keep bool, inSync int) output.Result {
	var rows []row
	for _, it := range dels {
		if keep {
			rows = append(rows, r.keptRow(it))
			continue
		}
		w := r.keptRow(it)
		w.action = ActionWouldDelete
		rows = append(rows, w)
	}
	for _, it := range rest {
		switch it.Action {
		case syncplan.Upload:
			if emptyUpload(it) {
				rows = append(rows, r.emptyRow(it))
				continue
			}
			pid := publicID(it.Remote)
			if it.Replace != nil {
				pid = it.Replace.PublicID
			}
			rows = append(rows, row{id: itemID(it), action: ActionWouldUpload, publicID: pid, bytes: it.Local.Size,
				invalidated: r.invalidates(it)})
		case syncplan.Download:
			rows = append(rows, row{id: itemID(it), action: ActionWouldDownload, publicID: publicID(it.Remote), bytes: remoteBytes(it.Remote)})
		case syncplan.Skip:
			rows = append(rows, r.skippedRow(it))
		default:
			rows = append(rows, r.conflictRow(it))
		}
	}
	res := r.result(rows, nil, inSync)
	res.DryRun = true
	if r.namedNew(rest) {
		res.Tips = append(res.Tips, "A real run sends the new uploads that may be named after their files with "+
			"overwrite=0: an asset outside "+r.remoteName()+" that already has one of their public IDs is kept, and its "+
			"file is reported as a conflict. A dry run cannot see such assets.")
	}
	return res
}

// deleteRemote deletes the remote-only assets in chunks of -D per (resource type, type),
// groups in order of first appearance. A failed chunk fails its items and the run goes on; a
// stop fails the rest as not attempted.
func (r *run) deleteRemote(dels []syncplan.Item) (rows []row, stop *clierr.Error, interrupted bool) {
	type group struct {
		rt, typ string
		items   []syncplan.Item
	}
	var groups []*group
	byKey := map[[2]string]*group{}
	for _, it := range dels {
		k := [2]string{it.Remote.ResourceType, it.Remote.Type}
		g := byKey[k]
		if g == nil {
			g = &group{rt: k[0], typ: k[1]}
			byKey[k] = g
			groups = append(groups, g)
		}
		g.items = append(g.items, it)
	}
	// The outcomes keep the plan's order, whatever order the chunks are sent in.
	byItem := map[*syncplan.RemoteAsset]row{}
	total, done := len(dels), 0
	for _, g := range groups {
		for start := 0; start < len(g.items); start += r.o.DeletionBatchSize {
			chunk := g.items[start:min(start+r.o.DeletionBatchSize, len(g.items))]
			if stop != nil {
				for _, it := range chunk {
					byItem[it.Remote] = row{id: itemID(it), publicID: it.Remote.PublicID,
						err: &output.ItemError{Code: string(stop.Code), Message: assets.NotAttemptedMessage, NotAttempted: true}}
				}
				continue
			}
			if r.ctx.Err() != nil {
				return rowsInOrder(dels, byItem), nil, true
			}
			ids := make([]string, len(chunk))
			for i, it := range chunk {
				ids[i] = it.Remote.PublicID
			}
			path, err := assets.Path(r.creds.CloudName, "resources", g.rt, g.typ)
			var resp transport.Response
			if err == nil {
				resp, err = r.cl.Do(r.ctx, transport.Request{
					Method:   http.MethodDelete,
					Path:     path,
					Body:     []transport.Pair{{Key: "public_ids", Value: ids}, {Key: "invalidate", Value: true}},
					Encoding: transport.EncodingJSON,
					Auth:     transport.AuthBasic,
					Write:    true,
				})
			}
			var statuses map[string]string
			if err == nil {
				statuses, err = decodeDeleted(resp.Body)
			}
			if err != nil {
				if assets.Interrupted(r.ctx, err) {
					return rowsInOrder(dels, byItem), nil, true
				}
				ie := assets.ItemError(err)
				for _, it := range chunk {
					byItem[it.Remote] = row{id: itemID(it), publicID: it.Remote.PublicID, err: ie}
				}
				if e, ok := assets.Stop(err); ok {
					stop = e
				}
			} else {
				for _, it := range chunk {
					w := row{id: itemID(it), publicID: it.Remote.PublicID, bytes: it.Remote.Bytes}
					switch st := statuses[it.Remote.PublicID]; st {
					case "deleted", "not_found":
						w.action = ActionDeleted
					case "":
						w.err = &output.ItemError{Code: string(clierr.API), Message: "The service did not report on this asset."}
					default:
						w.err = &output.ItemError{Code: string(clierr.API), Message: "The service answered " + st + " for this asset."}
					}
					byItem[it.Remote] = w
				}
			}
			done += len(chunk)
			r.rc.Progress(EventItem, output.Field{Name: "done", Value: done}, output.Field{Name: "total", Value: total})
		}
	}
	return rowsInOrder(dels, byItem), stop, false
}

func rowsInOrder(dels []syncplan.Item, byItem map[*syncplan.RemoteAsset]row) []row {
	out := make([]row, 0, len(byItem))
	for _, it := range dels {
		if w, ok := byItem[it.Remote]; ok {
			out = append(out, w)
		}
	}
	return out
}

// decodeDeleted reads the "deleted" map of a delete answer: public ID to status.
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

// deleteLocal removes the local-only files the walk found, then the folders left empty (never
// the local folder itself). A cancelled context stops before the next file.
func (r *run) deleteLocal(dels []syncplan.Item) []row {
	rows := make([]row, 0, len(dels))
	var emptied []string // the folders of the files this run deleted
	defer func() { r.removeEmptied(emptied) }()
	for i, it := range dels {
		if r.ctx.Err() != nil {
			return rows
		}
		w := row{id: itemID(it), bytes: it.Local.Size}
		p, err := syncplan.SafeLocalPath(r.rootAbs, it.Local.Rel)
		switch {
		case err != nil:
			w.err = assets.ItemError(err)
		case filepath.Clean(p) != filepath.Clean(it.Local.Abs):
			w.err = &output.ItemError{Code: string(clierr.IO), Message: "The file is not where the walk found it; it was left in place."}
		default:
			if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
				w.err = &output.ItemError{Code: string(clierr.IO), Message: "Could not delete the file: " + errMessage(err) + "."}
			} else {
				w.action = ActionDeleted
				emptied = append(emptied, filepath.Dir(p))
			}
		}
		rows = append(rows, w)
		r.rc.Progress(EventItem, output.Field{Name: "done", Value: i + 1}, output.Field{Name: "total", Value: len(dels)})
	}
	return rows
}

// removeEmptied removes the folders this run emptied by deleting files in them, and then each
// parent that is left empty, up to but never the local folder itself. A folder that still holds
// anything stays (os.Remove refuses it), and so does every folder this run did not touch. Each
// folder is checked to be inside the local folder and not a symbolic link.
func (r *run) removeEmptied(dirs []string) {
	sort.Slice(dirs, func(i, j int) bool { return len(dirs[i]) > len(dirs[j]) })
	for _, d := range dirs {
		for d != r.rootAbs {
			rel, err := filepath.Rel(r.rootAbs, d)
			if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
				break
			}
			if st, err := os.Lstat(d); err != nil || !st.IsDir() {
				break
			}
			if os.Remove(d) != nil {
				break // not empty: neither are its parents
			}
			d = filepath.Dir(d)
		}
	}
}

// transferResult is one finished upload or download.
type transferResult struct {
	publicID string
	bytes    int64
	key      string
	remote   string // the uploaded asset's remote name, for the name map
	// inSync is set when the upload found the file already stored (an asset the listing had
	// not caught up with): not uploaded, counted as in sync. invalidated is set when it
	// replaced that asset instead, with invalidate.
	inSync, invalidated bool
}

// transfer runs the uploads or downloads on -w workers and fills results by index.
func (r *run) transfer(items []syncplan.Item, results map[int]row, uploaded map[string]string, before, total int) (stop *clierr.Error, interrupted bool, done int) {
	if len(items) == 0 {
		return nil, false, 0
	}
	eopt := engine.Options{
		PartSize:  r.o.partSize,
		Threshold: r.o.threshold,
		StateDir:  r.o.stateDir(r.rc),
		Progress:  assets.Progress(r.rc),
	}
	work, started, stopErr := assets.RunPool(r.ctx, r.o.Workers, items,
		func(ctx context.Context, _ int, it syncplan.Item) (transferResult, error) {
			if it.Action == syncplan.Upload {
				return r.upload(ctx, it, eopt)
			}
			return r.download(ctx, it)
		},
		func(err error) bool { _, ok := assets.Stop(err); return ok },
		assets.PoolOptions{OnDone: func(d, _ int) {
			r.rc.Progress(EventItem, output.Field{Name: "done", Value: before + d}, output.Field{Name: "total", Value: total})
		}},
	)
	for i, it := range items {
		if !started[i] {
			continue
		}
		if work[i].Err != nil {
			if assets.Interrupted(r.ctx, work[i].Err) {
				interrupted = true
			}
			w := row{id: itemID(it), publicID: publicID(it.Remote), err: assets.ItemError(work[i].Err)}
			var nt nameTaken
			if errors.As(work[i].Err, &nt) {
				w.action = ActionConflict
			}
			results[i] = w
			continue
		}
		done++
		v := work[i].Value
		action := ActionDownloaded
		if it.Action == syncplan.Upload {
			action = ActionUploaded
			uploaded[v.key] = v.remote
		}
		results[i] = row{id: itemID(it), action: action, publicID: v.publicID, bytes: v.bytes,
			invalidated: it.Action == syncplan.Upload && (r.invalidates(it) || v.invalidated), inSync: v.inSync}
	}
	if interrupted || assets.Interrupted(r.ctx, stopErr) {
		return nil, true, done
	}
	if e, ok := assets.Stop(stopErr); ok {
		stop = e
	}
	return stop, false, done
}

// uploadParams are the upload parameters for it and the resource type: the old defaults, then
// -o and -O, then the folder parameter, which wins; in dynamic folder mode a changed file names
// the asset it replaces.
func (r *run) uploadParams(it syncplan.Item) ([]transport.Pair, string, error) {
	params, rt, err := r.baseParams(it)
	if err != nil {
		return nil, "", err
	}
	// Dynamic folder mode, a new upload named after its file (or by a public_id): overwrite
	// off, unless -o, -O or the preset set it, so an asset sync does not list that already has
	// the public ID is kept and answered existing , never replaced.
	if r.guarded(it, params) {
		params = setPair(params, "overwrite", "0")
	}
	return params, rt, nil
}

// baseParams are uploadParams without the overwrite cld adds to a named new upload in dynamic
// folder mode.
func (r *run) baseParams(it syncplan.Item) ([]transport.Pair, string, error) {
	folderKey := "folder"
	if r.mode == syncplan.ModeDynamic {
		folderKey = "asset_folder"
	}
	var defaults []transport.Pair
	for _, p := range it.Params {
		if p.Key == folderKey {
			continue
		}
		var v any = p.Value
		switch p.Value {
		case "1":
			v = true
		case "0":
			v = false
		}
		defaults = append(defaults, transport.Pair{Key: p.Key, Value: v})
	}
	params, rt, err := compat.OldUploadOptions(defaults, r.o.Optional, r.o.OptionalParsed)
	if err != nil {
		return nil, "", err
	}
	out := make([]transport.Pair, 0, len(params)+3)
	for _, p := range params {
		if p.Key != folderKey {
			out = append(out, p)
		}
	}
	if it.Target != "" {
		out = append(out, transport.Pair{Key: folderKey, Value: it.Target})
	}
	// The plan names an asset to replace only when it is still where this file maps to.
	if target := it.Replace; r.mode == syncplan.ModeDynamic && target != nil && target.PublicID != "" {
		out = setPair(out, "public_id", target.PublicID)
		out = setPair(out, "overwrite", "1")
		if target.Type == "private" || target.Type == "authenticated" {
			out = setPair(out, "type", target.Type)
		}
		// A replaced asset would keep serving its old bytes from the CDN cache: invalidate it,
		// unless -o or -O set invalidate (their value wins, false included). A new upload
		// replaces nothing, so it gets none.
		if !r.userSets("invalidate") && !hasPair(out, "invalidate") {
			out = append(out, transport.Pair{Key: "invalidate", Value: "1"})
		}
		// Options that would land the replacement on another asset are left off this request:
		// a folder (public_id r4na with folder=r4nf made a new asset
		// r4nf/r4na), public_id_prefix and use_asset_folder_as_public_id_prefix (the preset
		// probes: both prefix an explicit public_id). Without them it replaced r4p/r4qa in place
		// (same asset_id).
		out = dropPairs(out, "folder", "public_id_prefix", "use_asset_folder_as_public_id_prefix")
		out = rawReplaceFormat(out, it)
	}
	return out, rt, nil
}

// dropPairs is ps without keys.
func dropPairs(ps []transport.Pair, keys ...string) []transport.Pair {
	out := ps[:0:0]
	for _, p := range ps {
		if !slices.Contains(keys, p.Key) {
			out = append(out, p)
		}
	}
	return out
}

// userSets reports whether -o or -O names key, whatever its value (an empty one included).
func (r *run) userSets(key string) bool {
	for _, kv := range append(append(assets.OldPairs(nil), r.o.Optional...), r.o.OptionalParsed...) {
		if kv[0] == key {
			return true
		}
	}
	return false
}

// hasPair reports whether ps sets key.
func hasPair(ps []transport.Pair, key string) bool {
	for _, p := range ps {
		if p.Key == key {
			return true
		}
	}
	return false
}

// invalidates reports whether the upload of it replaces an existing asset and asks the CDN to
// drop its cached copies: in dynamic folder mode an upload that names the asset it replaces; in
// fixed folder mode an upload over the asset the listing has under the file's name, when it
// lands on that asset's resource type, delivery type and public ID (the old options overwrite
// it, with invalidate). In both, -o or -O invalidate false (or empty) turns it off.
//
// Fixed folder mode counts only listed assets: an asset known only through the sync record
// (search not caught up yet) is replaced and invalidated all the same, but not counted.
func (r *run) invalidates(it syncplan.Item) bool {
	if it.Action != syncplan.Upload || it.Local == nil {
		return false
	}
	switch r.mode {
	case syncplan.ModeDynamic:
		if it.Replace == nil || it.Replace.PublicID == "" {
			return false
		}
	default:
		if it.Remote == nil || !r.landsOn(it, it.Remote) {
			return false
		}
	}
	params, _, err := r.uploadParams(it)
	if err != nil {
		return false
	}
	for _, p := range params {
		if p.Key == "overwrite" && !truthy(p.Value) {
			return false // -O overwrite false: the asset is kept, nothing is replaced
		}
	}
	for _, p := range params {
		if p.Key == "invalidate" {
			return truthy(p.Value)
		}
	}
	return false
}

// landsOn reports whether the fixed-folder-mode upload of it lands on asset a: the same resource
// type, delivery type and public ID. When the public ID cannot be known (options that name the
// asset), only the delivery type is compared.
func (r *run) landsOn(it syncplan.Item, a *syncplan.RemoteAsset) bool {
	typ := a.Type
	if typ == "" {
		typ = "upload"
	}
	if u, ok := r.plannedUpload(it); ok {
		delivery := u.DeliveryType
		if delivery == "" {
			delivery = "upload"
		}
		return delivery == typ && u.PublicID == a.PublicID && (u.ResourceType == "" || u.ResourceType == a.ResourceType)
	}
	params, _, err := r.uploadParams(it)
	if err != nil {
		return false
	}
	delivery := "upload"
	for _, p := range params {
		if p.Key == "type" {
			if s := fmt.Sprint(p.Value); s != "" {
				delivery = s
			}
		}
	}
	return delivery == typ
}

// truthy reads an upload option's value as the service would a boolean: true, "1" or "true".
func truthy(v any) bool {
	switch v := v.(type) {
	case bool:
		return v
	case nil:
		return false
	}
	s := fmt.Sprint(v)
	return s == "1" || strings.EqualFold(s, "true")
}

// setPair sets key to value in place, or appends it.
func setPair(ps []transport.Pair, key, value string) []transport.Pair {
	for i := range ps {
		if ps[i].Key == key {
			ps[i].Value = value
			return ps
		}
	}
	return append(ps, transport.Pair{Key: key, Value: value})
}

// upload sends one local file and records it.
func (r *run) upload(ctx context.Context, it syncplan.Item, eopt engine.Options) (transferResult, error) {
	params, rt, err := r.uploadParams(it)
	if err != nil {
		return transferResult{}, err
	}
	eopt.ResourceType = rt
	// Progress and messages name the file as its row does: by its path in the local folder.
	eopt.Name = it.Local.Rel
	res, err := engine.File(ctx, r.cl, it.Local.Abs, params, eopt)
	if err != nil {
		return transferResult{}, err
	}
	list, _, err := syncplan.ParseSearchPage(append(append([]byte(`{"resources":[`), res.Body...), "]}"...))
	if err != nil || len(list) != 1 || list[0].PublicID == "" {
		e := clierr.New(clierr.API, "The service's answer to the upload has no public_id.")
		e.Fix = "Check the folder with: cld ls, then run the same command again."
		return transferResult{}, e
	}
	a := list[0]
	if r.mode == syncplan.ModeDynamic && !replaces(it) {
		// A new upload sent with overwrite off answered existing: the service kept an asset
		// that already had the public ID and stored nothing (see existingAnswer).
		if on, ok := assets.WireBool(pairValue(params, "overwrite")); ok && !on {
			if m, err := assets.Decode(res.Body); err == nil {
				if ex, _ := m["existing"].(bool); ex {
					return r.existingAnswer(ctx, it, a, m, eopt)
				}
			}
		}
	}
	return r.uploaded(it, a), nil
}

// uploaded records the upload of it, answered with asset a, and is its result. The record
// keeps what was sent, the version the answer gives, and the etag of the content the upload
// replaced on that asset (it.Replace's, else the listed asset's), so that a search index that
// still lists that content right after is not read as a change (syncplan.Entry).
func (r *run) uploaded(it syncplan.Item, a syncplan.RemoteAsset) transferResult {
	md5sum := a.ETag
	if md5sum == "" {
		md5sum = it.Local.MD5
	}
	replaced := ""
	switch {
	case it.Replace != nil && it.Replace.AssetID != "" && it.Replace.AssetID == a.AssetID:
		replaced = it.Replace.ETag
	case it.Remote != nil && it.Remote.AssetID != "" && it.Remote.AssetID == a.AssetID:
		replaced = it.Remote.ETag
	}
	r.put(it.Key, syncplan.Entry{MD5: md5sum, Size: it.Local.Size, AssetID: a.AssetID, PublicID: a.PublicID,
		ResourceType: a.ResourceType, Type: a.Type, UploadedAt: r.now().UTC().Format(time.RFC3339),
		Sent: it.Local.MD5, Version: a.Version}, replaced)
	n := a.Bytes
	if n == 0 {
		n = it.Local.Size
	}
	return transferResult{publicID: a.PublicID, bytes: n, key: it.Key, remote: syncplan.RemoteKey(a, r.remote, r.mode)}
}

func (r *run) now() time.Time {
	if r.rc.Now != nil {
		return r.rc.Now()
	}
	return time.Now()
}

// put records one upload, which replaced content with etag replaced on the same asset ("" for
// none), and saves the record every recordSaveEvery uploads.
func (r *run) put(k string, e syncplan.Entry, replaced string) {
	if r.rec == nil {
		return
	}
	r.recMu.Lock()
	defer r.recMu.Unlock()
	r.rec.PutUpload(k, e, replaced, r.now())
	r.recNew++
	if r.recNew >= recordSaveEvery {
		r.saveLocked()
	}
}

// saveRecord writes the record; a failure is a warning, never an error.
func (r *run) saveRecord() {
	r.recMu.Lock()
	defer r.recMu.Unlock()
	r.saveLocked()
}

func (r *run) saveLocked() {
	if r.rec == nil || r.recPath == "" {
		return
	}
	r.recNew = 0
	if err := r.rec.Save(r.recPath); err != nil {
		r.warnings = append(r.warnings, "The sync record was not saved: "+errMessage(err))
	}
}

// recordAll tidies the record after a push: entries for files gone locally and entries older
// than syncplan.RecordWindow are forgotten (the record only bridges the search index delay; the
// listing decides once it has caught up). It saves the record and returns true when it did.
func (r *run) recordAll(syncplan.Plan) bool {
	if r.rec == nil {
		return false
	}
	r.recMu.Lock()
	defer r.recMu.Unlock()
	keys := make([]string, 0, len(r.files))
	for _, f := range r.files {
		keys = append(keys, syncplan.Key(f.Rel))
	}
	r.rec.Prune(keys)
	r.rec.PruneStale(r.now())
	r.saveLocked()
	return true
}

// nameTaken is place's refusal: a CONFLICT whose row has action conflict.
type nameTaken struct{ e *clierr.Error }

func (n nameTaken) Error() string { return n.e.Error() }
func (n nameTaken) Unwrap() error { return n.e }

// place puts the downloaded file tmp at dest. A file the plan matched to this asset (it.Local,
// the same spelling) is replaced, as a changed file is. For a new file nothing on disk may
// already answer to the name: a file the disk keeps as the same name (another letter case,
// another Unicode normalisation, one written moments ago by another worker or another
// program). Then nothing is written, and the item fails with CONFLICT naming both, action
// conflict. This is the guarantee behind the plan's rules, made by the disk itself:
//
//   - The check is read-only (fsname OnDisk) and runs under newMu, so this run's workers never
//     race each other.
//   - The file is then placed with a hard link, which fails when anything answers to dest, in
//     one step: atomic against other programs too, on Linux, macOS and Windows (NTFS). The
//     temporary name is removed after.
//   - On a file system with no hard links (FAT, exFAT, some network shares) it falls back to a
//     rename after the check: another program that creates the name between the two would
//     have its file replaced. That window is the one limit left.
func (r *run) place(it syncplan.Item, tmp, dest string) error {
	if it.Local != nil {
		return os.Rename(tmp, dest)
	}
	r.newMu.Lock()
	defer r.newMu.Unlock()
	if other := r.rc.FileNames().OnDisk(dest); other != "" {
		return r.taken(it, other)
	}
	if r.o.beforePlace != nil {
		r.o.beforePlace(dest) // tests: another program acts between the check and the link
	}
	err := os.Link(tmp, dest)
	switch {
	case err == nil:
		_ = os.Remove(tmp)
		return nil
	case errors.Is(err, fs.ErrExist):
		other := r.rc.FileNames().OnDisk(dest)
		if other == "" {
			other = filepath.Base(dest)
		}
		return r.taken(it, other)
	}
	return os.Rename(tmp, dest)
}

// taken is place's CONFLICT for it, whose name the disk holds already as other.
func (r *run) taken(it syncplan.Item, other string) error {
	shown := other
	if d := path.Dir(it.Target); d != "." {
		shown = d + "/" + other
	}
	e := clierr.New(clierr.Conflict, fmt.Sprintf(
		"Did not write %q: the local folder already has %q, which this file system keeps as the same file; nothing was written for it.",
		it.Target, shown))
	e.Fix = "Rename one of them so the names differ in more than letter case or accents, then run the same command."
	if shown == it.Target {
		e = clierr.New(clierr.Conflict, fmt.Sprintf(
			"Did not write %q: a file of that name appeared in the local folder while sync ran; it was not replaced.", it.Target))
		e.Fix = "Check that file, then run the same command."
	}
	return nameTaken{e}
}

// download saves one asset's stored original under the local folder, through a temporary
// file renamed into place, after checking its MD5 against the etag.
func (r *run) download(ctx context.Context, it syncplan.Item) (transferResult, error) {
	a := it.Remote
	dest, err := syncplan.SafeLocalPath(r.rootAbs, it.Target)
	if err != nil {
		return transferResult{}, err
	}
	dir := filepath.Dir(dest)
	// The folders this download creates are removed again if it fails and they are still
	// empty; a folder that was there before is never removed. dirMu keeps another worker from
	// removing a folder between this one's creating (or finding) it and putting its temporary
	// file there, after which the folder is not empty.
	ok := false
	r.dirMu.RLock()
	created, err := mkdirAllCreated(dir, 0o755)
	defer func() {
		if !ok {
			r.removeCreated(created)
		}
	}()
	if err != nil {
		r.dirMu.RUnlock()
		e := clierr.New(clierr.IO, "Could not create the folder for "+it.Target+".")
		e.Fix = "Check the local folder's permissions and free space, then run the same command."
		return transferResult{}, e
	}
	// The folders now exist: check again that none of them is a link out of the local folder.
	if dest, err = syncplan.SafeLocalPath(r.rootAbs, it.Target); err != nil {
		r.dirMu.RUnlock()
		return transferResult{}, err
	}
	format := a.Format
	if a.ResourceType == "raw" {
		format = ""
	}
	alg, _ := sign.ParseAlgorithm(r.creds.Options["signature_algorithm"]) // anything else is SHA-1
	u := cldurl.PrivateDownloadURL(cldurl.Download{
		CloudName: r.creds.CloudName, APIKey: r.creds.APIKey, APISecret: r.creds.APISecret, APIHost: r.creds.APIHost,
		PublicID: a.PublicID, Format: format, ResourceType: a.ResourceType, Type: a.Type,
		Timestamp: r.now().Unix(), Algorithm: alg,
	})
	// The address carries a signature: secret before anything can print it (a server that
	// echoes it in an error, a progress line), as cld download declares it.
	assets.DeclareSignedURL(r.rc.DeclareSecret, u)
	tmp, err := os.CreateTemp(dir, ".cld-sync-*.tmp")
	r.dirMu.RUnlock()
	if err != nil {
		e := clierr.New(clierr.IO, "Could not create a temporary file for "+it.Target+".")
		e.Fix = "Check that the local folder is writable, then run the same command."
		return transferResult{}, e
	}
	tmpName := tmp.Name()
	defer func() {
		if !ok {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	h := md5.New() //nolint:gosec // the service's etag
	got, err := r.cl.Fetch(ctx, u, io.MultiWriter(tmp, h))
	if err != nil {
		var e *clierr.Error
		if errors.As(err, &e) && e.HTTPStatus != 0 {
			e.Message = fmt.Sprintf("The download of %s answered HTTP %d.", a.PublicID, e.HTTPStatus)
			e.Fix = "Check the asset with: " + assets.GetHint(r.rc.GOOSName(), a.PublicID) + ", then run the same command."
		}
		return transferResult{}, err
	}
	if sum := hex.EncodeToString(h.Sum(nil)); a.ETag != "" && sum != a.ETag {
		e := clierr.New(clierr.API, fmt.Sprintf("The delivered bytes of %s differ from the stored original (MD5 %s, etag %s); nothing was saved. An asset replaced moments ago can still be delivered from cache: running the command again shortly usually succeeds.", a.PublicID, sum, a.ETag))
		e.Fix = clierr.RetryThenReport("Run the same command again")
		return transferResult{}, e
	}
	err = tmp.Sync()
	if err == nil {
		err = tmp.Close()
	}
	if err == nil {
		err = os.Chmod(tmpName, 0o644)
	}
	if err == nil {
		err = r.place(it, tmpName, dest)
	}
	var nt nameTaken
	if errors.As(err, &nt) {
		return transferResult{}, nt
	}
	if err != nil {
		e := clierr.New(clierr.IO, "Could not write "+it.Target+".")
		e.Fix = "Check the free space and the permissions of the local folder, then run the same command."
		return transferResult{}, e
	}
	ok = true
	return transferResult{publicID: a.PublicID, bytes: got.Bytes, key: it.Key}, nil
}

// mkdirAllCreated creates dir and its missing parents, as os.MkdirAll does, and returns the
// folders it created itself, outermost first: one that exists, or that another process or
// worker creates first, is not among them.
func mkdirAllCreated(dir string, perm fs.FileMode) ([]string, error) {
	var missing []string
	for d := dir; ; {
		if _, err := os.Lstat(d); !errors.Is(err, fs.ErrNotExist) {
			break
		}
		missing = append(missing, d)
		parent := filepath.Dir(d)
		if parent == d {
			break
		}
		d = parent
	}
	var created []string
	for i := len(missing) - 1; i >= 0; i-- {
		err := os.Mkdir(missing[i], perm)
		switch {
		case err == nil:
			created = append(created, missing[i])
		case errors.Is(err, fs.ErrExist):
		default:
			return created, err
		}
	}
	// What MkdirAll would still report (a file where a folder should be).
	return created, os.MkdirAll(dir, perm)
}

// removeCreated removes the folders a failed download created, innermost first, each only if
// it is still empty (os.Remove refuses a folder that is not).
func (r *run) removeCreated(created []string) {
	if len(created) == 0 {
		return
	}
	r.dirMu.Lock()
	defer r.dirMu.Unlock()
	for i := len(created) - 1; i >= 0; i-- {
		if os.Remove(created[i]) != nil {
			return // not empty: its parents are not either
		}
	}
}

// cancelled ends an interrupted run.
func (r *run) cancelled(done, total int) error {
	return assets.Cancelled(r.rc, EventCancelled, done, total)
}

// result builds the batch and its outcome sentence.
func (r *run) result(rows []row, stop *clierr.Error, inSync int) output.Result {
	items := make([]output.ItemOutcome, len(rows))
	n := map[any]int{}
	failed, conflicts, invalidated := 0, 0, 0
	for i, w := range rows {
		items[i] = w.outcome()
		if w.err != nil {
			failed++
			if w.action == ActionConflict {
				conflicts++
			}
			continue
		}
		n[w.action]++
		if w.invalidated {
			invalidated++
		}
	}
	res := output.Batch(items...)
	res.Stop = stop
	res.Warnings = append(res.Warnings, r.warnings...)
	res.OutcomeSaysEmpty = len(items) == 0 // the plan summary says it: no "No results." too

	files := len(r.files)
	switch {
	case r.dryRun:
		var parts []string
		if r.push {
			up := fmt.Sprintf("Would upload %d", n[ActionWouldUpload])
			if invalidated > 0 {
				what := "existing assets"
				if invalidated == 1 {
					what = "an existing asset"
				}
				up += fmt.Sprintf(" (%d replacing %s, with CDN invalidation)", invalidated, what)
			}
			parts = append(parts, up)
			if n[ActionWouldDelete] > 0 {
				parts = append(parts, fmt.Sprintf("delete %d", n[ActionWouldDelete]))
			}
		} else {
			parts = append(parts, fmt.Sprintf("Would download %d", n[ActionWouldDownload]))
			if n[ActionWouldDelete] > 0 {
				parts = append(parts, fmt.Sprintf("delete %d locally", n[ActionWouldDelete]))
			}
		}
		if n[ActionKept] > 0 {
			parts = append(parts, fmt.Sprintf("keep %d", n[ActionKept]))
		}
		if n[ActionSkipped] > 0 {
			parts = append(parts, fmt.Sprintf("skip %d", n[ActionSkipped]))
		}
		s := strings.Join(parts, ", ") + fmt.Sprintf("; %d already in sync", inSync)
		if conflicts > 0 {
			s += fmt.Sprintf("; %d in conflict", conflicts)
		}
		if failed > conflicts {
			s += fmt.Sprintf("; %d would fail", failed-conflicts)
		}
		res.Outcome = s + "."
	case len(rows) == 0:
		res.Outcome = fmt.Sprintf("%s and %s are in sync (%s).", r.local, r.remoteName(), assets.Plural(files, "file", "files"))
	default:
		var s string
		if r.push {
			s = fmt.Sprintf("Pushed %s to %s in %s: %d uploaded", r.local, r.remoteName(), r.creds.CloudName, n[ActionUploaded])
			if invalidated > 0 {
				s += fmt.Sprintf(" (%d replaced, CDN invalidation requested; it can take a few minutes)", invalidated)
			}
			if n[ActionDeleted] > 0 {
				s += fmt.Sprintf(", %d deleted", n[ActionDeleted])
			}
		} else {
			s = fmt.Sprintf("Pulled %s in %s to %s: %d downloaded", r.remoteName(), r.creds.CloudName, r.local, n[ActionDownloaded])
			if n[ActionDeleted] > 0 {
				s += fmt.Sprintf(", %d deleted locally", n[ActionDeleted])
			}
		}
		if n[ActionKept] > 0 {
			s += fmt.Sprintf(", %d kept", n[ActionKept])
		}
		if n[ActionSkipped] > 0 {
			s += fmt.Sprintf(", %d skipped", n[ActionSkipped])
		}
		s += fmt.Sprintf(", %d already in sync", inSync)
		if failed > 0 {
			s += fmt.Sprintf("; %d failed", failed)
			if output.AnyRetryable(items) {
				res.Tips = []string{"Run the same command again to retry what failed; files already in sync are skipped."}
			}
		}
		res.Outcome = s + "."
	}
	// The outcome sentence is not in the --json summary: a tip says it there too.
	if invalidated > 0 {
		what := assets.Plural(invalidated, "replaced asset", "replaced assets")
		if r.dryRun {
			res.Tips = append(res.Tips, "A real run asks the CDN to drop the cached copies of "+what+
				" (invalidate); that can take a few minutes. -O invalidate false skips it.")
		} else {
			res.Tips = append(res.Tips, "The CDN was asked to drop the cached copies of "+what+
				" (invalidate); until that finishes, in a few minutes, the old version can still be delivered.")
		}
	}
	return res
}

// errMessage is an error's message without a trailing period.
func errMessage(err error) string {
	var e *clierr.Error
	if errors.As(err, &e) {
		return strings.TrimSuffix(e.Message, ".")
	}
	return strings.TrimSuffix(err.Error(), ".")
}

// Statuses are the values --status (old -st) takes.
var Statuses = []string{"all", "active", "pending"}
