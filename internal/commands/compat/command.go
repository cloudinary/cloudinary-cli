package compat

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/api/ops"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/upload"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/interact"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/shellword"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
	engine "github.com/cloudinary/cloudinary-cli/v2/internal/core/upload"
)

// This file is the `cld admin` and `cld uploader` commands: an old command line, parsed and
// built by the rest of the package, sent through the run's API client. Stdout is the server's
// JSON unchanged; the hint naming the new command goes in the result's tips (stderr).

// Summaries of the commands.
const (
	AdminShort        = "Run an Admin API method in the old CLI's grammar."
	UploaderShort     = "Run an Upload API method in the old CLI's grammar."
	UtilsShort        = "Build a signed URL or signature with an SDK utility, in the old CLI's grammar."
	ProvisioningShort = "Run an account Provisioning API method in the old CLI's grammar."
	CollectionsShort  = "Run a Collections API method in the old CLI's grammar."
)

// Short returns family f's summary.
func Short(f Family) string {
	switch f {
	case Admin:
		return AdminShort
	case Utils:
		return UtilsShort
	case Provisioning:
		return ProvisioningShort
	case Collections:
		return CollectionsShort
	}
	return UploaderShort
}

// Use returns family f's usage line (the command name first).
func Use(f Family) string {
	return string(f) + " <method> [args]... [key=value]... [old options]"
}

// DocumentedOption is one old option as help lists it: its spelling, the names of its values
// ("" for a flag) and what it does.
type DocumentedOption struct {
	Name, Values, Usage string
}

// documentedOptions are the old options help lists, in order, each with the old option it
// documents (whose families are the ones that have it).
var documentedOptions = []struct {
	DocumentedOption
	name string
}{
	{DocumentedOption{"-o", "KEY VALUE", "A parameter kept as a string; repeat a key for a list"}, "-o"},
	{DocumentedOption{"-O", "KEY VALUE", "A parameter typed as above"}, "-O"},
	{DocumentedOption{"-A", "", "Follow the cursor and merge every page (asks unless -F)"}, "-A"},
	{DocumentedOption{"-ff", "FIELD", "With -A, keep only this field of each item; repeatable"}, "-ff"},
	{DocumentedOption{"-F", "", "Skip the confirmations, as --yes does"}, "-F"},
	{DocumentedOption{"-ls", "", "List the methods (also with no method)"}, "-ls"},
	{DocumentedOption{"--save", "FILE", "Also write the output to FILE"}, "--save"},
	{DocumentedOption{"-d", "", "Print the API reference address"}, "-d"},
}

// DocumentedOptions returns family f's old options as help lists them, in order, as a new
// slice: what shell completion offers after `cld <family>`.
func DocumentedOptions(f Family) []DocumentedOption {
	var out []DocumentedOption
	for _, o := range documentedOptions {
		if _, ok := lookupOption(f, o.name, !strings.HasPrefix(o.name, "--") && len(o.name) == 2); ok {
			out = append(out, o.DocumentedOption)
		}
	}
	return out
}

// Long returns family f's help text: the old options, which are not flags of the command tree.
func Long(f Family) string {
	lines := []string{
		"The words after the method are its arguments, then key=value parameters, as in the old",
		"CLI 1.18.0. Values: true and false are booleans, then JSON, else a string.",
		"",
		"Old options (anywhere after " + string(f) + "; after -- every word goes to the method):",
	}
	for _, o := range DocumentedOptions(f) {
		lines = append(lines, fmt.Sprintf("  %-12s  %s", strings.TrimSpace(o.Name+" "+o.Values), o.Usage))
	}
	switch f {
	case Utils:
		lines = append(lines,
			"",
			"Sends nothing: prints the URL, signature or verification the SDK method returned. Signing",
			"uses the configuration's API secret (a sign-in has none). A failed verification is",
			"AUTH_INVALID. -ls lists the methods.")
	case Provisioning:
		lines = append(lines,
			"",
			"Authenticates with the account's provisioning key: CLOUDINARY_ACCOUNT_URL=",
			"account://<provisioning_key>:<provisioning_secret>@<account_id>; -c, -C and --profile do",
			"not change it. Deletes ask first: off a terminal pass -F or --yes.",
			"Stdout is the server's JSON, unchanged. A tip on stderr shows the new command.")
	case Collections:
		lines = append(lines,
			"",
			"Deletes ask first: off a terminal pass -F or --yes.",
			"Stdout is the server's JSON, unchanged. A tip on stderr shows the new command.")
	default:
		lines = append(lines,
			"",
			"Deletes, and writes with overwrite=true, ask first: off a terminal pass -F or --yes.",
			"Stdout is the server's JSON, unchanged. A tip on stderr shows the new command.")
	}
	if f == Admin || f == Uploader {
		lines = append(lines, "The same grammar: cld utils, cld provisioning and cld collections, each with -ls.")
	}
	return strings.Join(lines, "\n")
}

// Examples returns family f's example command lines. Each runs as written and has no shell
// quoting.
func Examples(f Family) []string {
	switch f {
	case Utils:
		return []string{
			"cld utils -ls",
			"cld utils cloudinary_url sample width=100 crop=fill",
			"cld utils private_download_url sample jpg attachment=true",
		}
	case Provisioning:
		return []string{
			"cld provisioning -ls",
			"cld provisioning sub_accounts",
			"cld provisioning create_user Name a@example.com admin --dry-run",
		}
	case Collections:
		return []string{
			"cld collections -ls",
			"cld collections collections max_results=10",
			"cld collections create_collection Summer -o description Campaign --dry-run",
		}
	}
	if f == Admin {
		return []string{
			"cld admin -ls",
			"cld admin ping",
			"cld admin resources max_results=10 prefix=samples/",
			"cld admin resources max_results=10 -A -F -ff public_id",
		}
	}
	return []string{
		"cld uploader -ls",
		"cld uploader upload photo.jpg tags=a,b public_id=shoe --dry-run",
		"cld uploader rename shoe boot -o to_type private --dry-run",
	}
}

// Field names of the records the commands return: -ls returns method, params and mapped; -d
// returns url; a method returns the server's JSON, whose fields are not known in advance
// (result stands for them, as for `cld api` operations with unknown responses).
const (
	fieldMethod = "method"
	fieldParams = "params"
	fieldMapped = "mapped"
	fieldURL    = "url"
	fieldResult = "result"
)

// Fields returns the field names the commands' data can have, as a new slice. The runner
// declares them leniently: the server's JSON carries fields not listed here.
func Fields() []string {
	return []string{fieldMethod, fieldParams, fieldMapped, fieldURL, fieldResult}
}

// ErrHelp is returned when the old command line asks for help (--help after --): the runner
// shows the command's help instead.
var ErrHelp = errors.New("compat: help requested")

// docURLs are the API references -d opened.
var docURLs = map[Family]string{
	Admin:        "https://cloudinary.com/documentation/admin_api",
	Uploader:     "https://cloudinary.com/documentation/image_upload_api_reference",
	Collections:  "https://cloudinary.com/documentation/collections_api",
	Provisioning: "https://cloudinary.com/documentation/provisioning_api",
}

// taskCommands are the task commands to suggest instead of `cld api ...` for the methods that
// have one.
var taskCommands = map[string]string{
	"admin resources":        "cld ls",
	"admin resource":         "cld get",
	"admin delete_resources": "cld rm",
	"uploader upload":        "cld upload",
	"uploader upload_large":  "cld upload",
	"uploader destroy":       "cld rm",
	"uploader rename":        "cld mv",
	"uploader add_tag":       "cld tag add",
	"uploader remove_tag":    "cld tag rm",
	// Polling notifications.
	"admin notifications":     "cld notifications receive",
	"admin ack_notifications": "cld notifications ack",
}

// TaskCommands returns, as a new map, the task command suggested for each method that has one,
// keyed by "<family> <method>".
func TaskCommands() map[string]string {
	out := make(map[string]string, len(taskCommands))
	for k, v := range taskCommands {
		out[k] = v
	}
	return out
}

// NewForm is the hint naming the new command for method of family f; apiCommand is the plan's
// NewCommand.
func NewForm(f Family, method, apiCommand string) string {
	cmd := taskCommands[string(f)+" "+method]
	if cmd == "" {
		cmd = apiCommand
	}
	if cmd == "" {
		return fmt.Sprintf("New form: none yet for cld %s %s; cld api lists every API operation.", f, method)
	}
	return fmt.Sprintf("New form: %s (%s --help shows its flags).", cmd, cmd)
}

// Limits of -A.
const (
	// maxAutoPages is the most pages -A fetches after the first.
	maxAutoPages = 10000
	// readDryRun is the warning for --dry-run on a call that only reads but also saves a file
	// (--save): the read is sent, and the file is not written.
	readDryRun = "--dry-run has no effect on a read; the request was sent."
	// confirmFix is the fix for a confirmation that a non-interactive run cannot ask.
	confirmFix = "Pass -F or --yes to confirm."
)

// Command returns family f's command: it returns data or a typed error and never writes to a
// stream.
func Command(f Family) func(rc *runctx.Context, args []string) (output.Result, error) {
	return func(rc *runctx.Context, args []string) (output.Result, error) {
		return run(rc, f, args)
	}
}

func run(rc *runctx.Context, f Family, args []string) (output.Result, error) {
	// Declared before parsing, as a parse error may echo the command line.
	for _, s := range RawSecrets(args) {
		rc.DeclareSecret(s)
	}
	inv, fl, err := ParseArgvFor(rc.GOOSName(), f, args)
	if err != nil {
		return output.Result{}, err
	}
	declareSecretArgs(rc, inv)
	switch {
	case fl.Help:
		return output.Result{}, ErrHelp
	case fl.Doc:
		return docResult(f), nil
	case fl.List:
		return listResult(f), nil
	}
	if m, ok := Lookup(f, inv.Method); !ok || !m.Mapped {
		_, err := Build(inv, BuildOptions{}) // the unknown or unmapped method's USAGE error
		return output.Result{}, err
	}
	if err := checkFlagKeys(inv); err != nil {
		return output.Result{}, err
	}
	if f == Utils {
		return runUtils(rc, inv)
	}
	force := fl.Force || rc.Options.Yes || rc.Options.DryRun
	if fl.AutoPaginate && !force && !interact.Interactive(rc) {
		return output.Result{}, usageErr("-A asks before it fetches more pages, and prompts are off.",
			"Pass -F (or --yes) to fetch every page, or run without -A.")
	}
	if err := checkSave(rc, fl.Save, force); err != nil {
		return output.Result{}, err
	}
	// Provisioning works on the account (CLOUDINARY_ACCOUNT_URL): CloudName holds its ID.
	credentials, client, where := rc.Credentials, rc.Client, "cloud"
	if f == Provisioning {
		credentials, client, where = rc.AccountCredentials, rc.AccountClient, "account"
		// --profile, -C and -c do not choose the account, but one that names nothing usable
		// fails here as it does for every other command, rather than being ignored silently.
		if rc.Options.Profile != "" || rc.CredentialsURL != "" {
			if _, err := rc.CredentialsWithoutSecret(); err != nil {
				return output.Result{}, err
			}
		}
	}
	creds, err := credentials()
	if err != nil {
		return output.Result{}, err
	}
	opts := BuildOptions{CloudName: creds.CloudName, Now: rc.Now, ReadFile: readFile}
	plan, err := Build(inv, opts)
	if err != nil {
		return output.Result{}, err
	}
	defer func() { _ = plan.Close() }()
	for _, s := range plan.Secrets {
		rc.DeclareSecret(s)
	}
	if len(plan.Requests) == 0 {
		return output.Result{}, clierr.New(clierr.Internal, fmt.Sprintf("cld %s %s built no request.", f, inv.Method))
	}
	// A write whose response has no ID field cannot be printed with -q or -0: refuse before
	// anything is sent, not after the write.
	if (rc.Options.IDs || rc.Options.Null) && planWrites(plan) && resultIDField(plan) == "" {
		return output.Result{}, output.NoIDError()
	}
	if planOnlyReads(plan) && fl.Save == "" {
		// A call that only reads, with no file to save: a dry run sends nothing.
		if res, ok := rc.ReadOnlyDryRun(); ok {
			return res, nil
		}
	}
	target := creds.CloudName
	if f == Provisioning {
		target = planAccount(plan, target) // account_id= sends it elsewhere: name where it goes
	}
	if err := confirmDestructive(rc, inv, plan, where+" "+target, fl.Force); err != nil {
		return output.Result{}, err
	}
	cl, err := client()
	if err != nil {
		return output.Result{}, err
	}
	var warnings []string
	if len(fl.FilterFields) > 0 && !fl.AutoPaginate {
		warnings = append(warnings, "-ff has no effect without -A.")
	}
	for _, r := range plan.Requests {
		if r.File != nil && !rc.Options.TimeoutSet {
			cl.DefaultTimeout = 0 // an upload can take as long as it needs, as in cld upload
		}
	}

	var (
		body   []byte
		status int
		dryRun bool
	)
	if plan.Large {
		body, dryRun, err = sendLarge(rc, cl, plan)
		status = 200
	} else {
		var resp transport.Response
		resp, err = send(rc, cl, plan.Requests)
		body, status, dryRun = resp.Body, resp.Status, resp.DryRun
		if err == nil && !dryRun && !binaryOp(plan.Operation) {
			err = transport.CheckJSON(status, body)
		}
		if err == nil && !dryRun && fl.AutoPaginate {
			body, warnings, err = autoPaginate(rc, cl, inv, opts, plan.CursorField, resp, fl, warnings)
		}
	}
	if err != nil {
		return output.Result{}, err
	}
	if dryRun {
		res := output.RawJSON(body, "", "")
		res.DryRun, res.Outcome, res.Warnings = true, "Nothing sent.", warnings
		if fl.Save != "" {
			res.Warnings = append(res.Warnings, "--dry-run: "+fl.Save+" was not written.")
		}
		res.Tips = []string{NewForm(f, inv.Method, plan.NewCommand)}
		return res, nil
	}
	if rc.Options.DryRun {
		warnings = append(warnings, readDryRun)
	}
	listKey, idField := "", resultIDField(plan)
	if op, ok := ops.ByID(plan.Operation); ok && !plan.Large {
		listKey = op.ListKey
	}
	res := output.RawJSON(body, listKey, idField)
	res.Outcome = fmt.Sprintf("cld %s %s: HTTP %d.", f, inv.Method, status)
	if fl.Save != "" {
		if rc.Options.DryRun {
			warnings = append(warnings, "--dry-run: "+fl.Save+" was not written.")
		} else if err := writeSave(fl.Save, body); err != nil {
			return output.Result{}, err
		} else {
			res.Outcome += " Saved to " + fl.Save + "."
		}
	}
	res.Warnings = warnings
	res.Tips = []string{NewForm(f, inv.Method, plan.NewCommand)}
	if tip := noAssetFolderTip(rc.GOOSName(), inv, plan, body); tip != "" {
		res.Tips = append(res.Tips, tip)
	}
	return res, nil
}

// noAssetFolderTip is, after an upload in this grammar (uploader upload, upload_large,
// unsigned_upload) that sent no asset_folder, the tip saying the asset is in no asset folder
// when the answer shows that and its public ID has a path (assets.NoAssetFolder: dynamic folder
// mode only); "" otherwise. The request stays what the old CLI sent.
//
// Its commands are written for goos (shellword): a file name that cannot be written safely there
// is shown as FILE, and a folder that cannot is named in prose with no command.
func noAssetFolderTip(goos string, inv Invocation, plan Plan, body []byte) string {
	if inv.Family != Uploader || (inv.Method != "upload" && inv.Method != "upload_large" && inv.Method != "unsigned_upload") {
		return ""
	}
	sent := false
	for _, r := range plan.Requests {
		sent = sent || slices.ContainsFunc(r.Body, func(p transport.Pair) bool { return p.Key == "asset_folder" })
	}
	m, err := assets.Decode(body)
	if err != nil {
		return ""
	}
	id, ok := assets.NoAssetFolder(m, sent)
	if !ok {
		return ""
	}
	dir := path.Dir(strings.Trim(id, "/"))
	file := "FILE"
	if len(inv.Args) > 0 && len(inv.Args[0]) <= 200 && !strings.HasPrefix(inv.Args[0], "data:") &&
		!strings.Contains(inv.Args[0], "://") {
		if q, ok := shellword.Quote(goos, inv.Args[0]); ok {
			file = q
		}
	}
	qdir, ok := shellword.Quote(goos, dir)
	if !ok {
		return assets.NoAssetFolderTip([]string{id}, "To put it in one, set asset_folder to the folder "+dir+" in this command, "+
			"or upload with cld upload and --folder set to that folder, which names the asset after its file in it ("+
			shellword.NotShown+").")
	}
	return assets.NoAssetFolderTip([]string{id}, fmt.Sprintf("To put it in one, add asset_folder=%s to this command, "+
		"or upload with cld upload %s --folder %s, which names the asset after its file in that folder.",
		qdir, file, qdir))
}

// resultIDField is the ID field of the result plan's response gives: its operation's, or ""
// for an unknown operation or a large upload.
func resultIDField(plan Plan) string {
	if op, ok := ops.ByID(plan.Operation); ok && !plan.Large {
		return op.IDField
	}
	return ""
}

// planWrites reports whether plan changes something: a destructive call or a request that is
// not a GET.
// planOnlyReads reports whether every request of plan only reads (a GET, or a POST the method
// table marks as a read, such as visual_search): no write, nothing destructive, no upload.
func planOnlyReads(plan Plan) bool {
	if plan.Destructive || plan.Large || plan.LocalOnly || len(plan.Requests) == 0 {
		return false
	}
	for _, r := range plan.Requests {
		if r.Write {
			return false
		}
	}
	return true
}

func planWrites(plan Plan) bool {
	if plan.Destructive {
		return true
	}
	for _, r := range plan.Requests {
		if r.Method != http.MethodGet {
			return true
		}
	}
	return false
}

// flagKeys are keys a script may write as key=value meaning a cld flag. Sent as parameters they
// would be dropped or ignored while the call goes out, so they are refused, naming the flag.
var flagKeys = map[string]string{
	"dry_run": "--dry-run", "dry-run": "--dry-run", "dryrun": "--dry-run",
	"yes": "--yes (or -F)", "force": "-F (or --yes)",
	"no_input": "--no-input", "no-input": "--no-input", "non_interactive": "--no-input", "non-interactive": "--no-input",
	"json": "--json", "quiet": "--quiet",
}

// checkFlagKeys refuses a flagKeys key given as key=value (after the method's required
// positional words) or with -o or -O.
func checkFlagKeys(inv Invocation) error {
	var keys []string
	skip := 0
	if m, ok := Lookup(inv.Family, inv.Method); ok {
		skip = min(m.Required, len(inv.Args))
	}
	for _, a := range inv.Args[skip:] {
		if k, _, ok := strings.Cut(a, "="); ok {
			keys = append(keys, k)
		}
	}
	for _, kv := range append(slices.Clone(inv.Raw), inv.Parsed...) {
		keys = append(keys, kv.Key)
	}
	for _, k := range keys {
		if flag, ok := flagKeys[strings.ToLower(k)]; ok {
			return usageErr(fmt.Sprintf("%s is a cld flag, not a parameter of cld %s %s; nothing was sent.", k, inv.Family, inv.Method),
				fmt.Sprintf("Remove %s and pass %s", k, flag))
		}
	}
	return nil
}

// binaryOp reports whether the API operation's successful answer is not JSON (a download).
func binaryOp(id string) bool {
	op, ok := ops.ByID(id)
	return ok && op.Binary
}

// send sends each request in order and returns the last response.
func send(rc *runctx.Context, cl *transport.Client, reqs []transport.Request) (transport.Response, error) {
	var resp transport.Response
	for _, r := range reqs {
		var err error
		if resp, err = cl.Do(rc.Context(), r); err != nil {
			return transport.Response{}, err
		}
	}
	return resp, nil
}

// sendLarge hands upload_large's file to the upload engine in parts of the plan's chunk size,
// so parts are retried and resumed as in cld upload.
func sendLarge(rc *runctx.Context, cl *transport.Client, plan Plan) ([]byte, bool, error) {
	req := plan.Requests[0]
	if req.Auth != transport.AuthSigned {
		return nil, false, usageErr("cld uploader upload_large with unsigned=true is not supported yet.",
			"Use cld uploader unsigned_upload FILE PRESET, or leave unsigned out.")
	}
	segs := strings.Split(req.Path, "/") // "", v1_1, <cloud>, <resource type>, upload
	rt := ""
	if len(segs) == 5 {
		rt = segs[3]
	}
	r, err := engine.File(rc.Context(), cl, plan.File, engine.Params(req.Body), engine.Options{
		ResourceType: rt,
		PartSize:     plan.ChunkSize,
		Threshold:    plan.ChunkSize,
		StateDir:     upload.DefaultStateDir(rc),
		Progress:     assets.Progress(rc),
	})
	if err != nil {
		var ce *clierr.Error
		if errors.As(err, &ce) && ce.Code == clierr.Usage && plan.ChunkSize < engine.MinPartSize {
			ce.Fix = "Give chunk_size of at least 5242880 bytes (5 MiB), or leave it out for 20000000."
		}
		return nil, false, err
	}
	return r.Body, r.DryRun, nil
}

// destroyByPost are the methods that delete data with a POST: an asset, or all of its tags or
// its contextual metadata.
var destroyByPost = map[string]bool{
	"uploader destroy":            true,
	"uploader remove_all_tags":    true,
	"uploader remove_all_context": true,
}

// reversibleWrites are the tag, context and metadata writes that never ask, though their API
// operation is marked destructive: cld tag does not ask either, and scripts run them unattended.
var reversibleWrites = map[string]bool{
	"uploader add_tag":         true,
	"uploader remove_tag":      true,
	"uploader replace_tag":     true,
	"uploader add_context":     true,
	"uploader update_metadata": true,
}

// ConfirmReason says why plan, built for inv, must be confirmed, or "" when it need not. It is
// decided by what the requests do:
//
//   - any request is a DELETE;
//   - the method deletes data with a POST (destroyByPost);
//   - an Upload API call sends a true overwrite (it replaces an existing asset);
//   - the plan is one of the old bulk deletes, or its API operation is marked destructive,
//     except the reversible tag, context and metadata writes.
//
// The overwrite of an upload preset (admin) is a preset setting, not a replacement, and does
// not ask; neither does invalidate.
func ConfirmReason(inv Invocation, plan Plan) string {
	key := string(inv.Family) + " " + inv.Method
	switch {
	case plan.Destructive:
		return "it deletes up to 1000 matching assets"
	case destroyByPost[key]:
		return "it deletes data"
	}
	for _, r := range plan.Requests {
		if r.Method == "DELETE" {
			return "it deletes data"
		}
	}
	if inv.Family == Uploader {
		for _, r := range plan.Requests {
			for _, p := range r.Body {
				if v, ok := p.Value.(string); ok && p.Key == "overwrite" && (v == "1" || v == "true" || v == "True") {
					return "overwrite replaces an existing asset"
				}
			}
		}
	}
	if op, ok := ops.ByID(plan.Operation); ok && op.Destructive && !reversibleWrites[key] {
		return "it deletes or replaces data"
	}
	return ""
}

// confirmDestructive asks before a plan ConfirmReason names, unless -F or --yes is given (or
// --dry-run, which sends no write). cloud names where it runs: "cloud <name>" or "account <id>".
func confirmDestructive(rc *runctx.Context, inv Invocation, plan Plan, cloud string, force bool) error {
	reason := ConfirmReason(inv, plan)
	if reason == "" || force {
		return nil
	}
	ok, err := confirm(rc, fmt.Sprintf("Run cld %s %s on %s (%s)?", inv.Family, inv.Method, cloud, reason))
	if err != nil {
		return err
	}
	if !ok {
		return clierr.New(clierr.Cancelled, "Not confirmed; nothing was sent.")
	}
	return nil
}

// confirm is interact.Confirm with the fix naming -F as well as --yes.
func confirm(rc *runctx.Context, question string) (bool, error) {
	ok, err := interact.Confirm(rc, question)
	var ce *clierr.Error
	if errors.As(err, &ce) && ce.Code == clierr.Usage {
		ce.Fix = confirmFix
	}
	return ok, err
}

// checkSave checks the --save file before anything is sent: its folder must exist (IO
// otherwise), a folder is USAGE, an existing file is replaced only when confirmed (-F or --yes
// off a terminal). The file is written only after the call succeeds.
func checkSave(rc *runctx.Context, path string, force bool) error {
	if path == "" {
		return nil
	}
	dir := filepath.Dir(path)
	if ds, err := os.Stat(dir); err != nil || !ds.IsDir() {
		e := clierr.New(clierr.IO, "Cannot write "+path+": "+dir+" is not a folder that exists.")
		e.Fix = "Create the folder first, or give --save a file in a folder that exists; nothing was sent."
		return e
	}
	st, err := os.Stat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		e := clierr.New(clierr.IO, "Could not check "+path+".")
		e.Fix = "Check that its folder exists and can be read, or give --save another file."
		return e
	case st.IsDir():
		return usageErr("--save names a folder: "+path+".", "Give --save the path of a file, for example --save "+path+"/out.json.")
	case force:
		return nil
	}
	ok, err := confirm(rc, "Replace "+path+"?")
	if err != nil {
		return err
	}
	if !ok {
		return clierr.New(clierr.Cancelled, "Not confirmed; nothing was sent and "+path+" was left as it was.")
	}
	return nil
}

// writeSave writes the output to path, ending it with a newline.
func writeSave(path string, body []byte) error {
	data := body
	if len(data) > 0 && data[len(data)-1] != '\n' {
		data = append(append([]byte(nil), body...), '\n')
	}
	if err := os.WriteFile(path, data, 0o644); err != nil { //nolint:gosec // the user names the file
		e := clierr.New(clierr.IO, "Could not write "+path+".")
		e.Fix = "Check that its folder exists and is writable, or give --save another file."
		return e
	}
	return nil
}

// readFile is the ReadFileFunc of a run: the path as given is the name sent, as the SDK sent
// it; a file that cannot be opened is IO before anything is sent.
func readFile(path string) (string, int64, func() (io.ReadCloser, error), error) {
	name, size, open, err := readLocalFile(path)
	if err != nil {
		return "", 0, nil, err
	}
	f, err := open()
	if err != nil {
		e := clierr.New(clierr.IO, fmt.Sprintf("Could not read %s.", path))
		e.Fix = "Check that the file can be read, then run the same command."
		return "", 0, nil, e
	}
	_ = f.Close()
	return name, size, open, nil
}

// docResult is -d: the API reference address, opened nowhere.
func docResult(f Family) output.Result {
	res := output.Object(output.NewRecord(fieldURL, output.Field{Name: fieldURL, Value: docURLs[f]}))
	res.Outcome = "The " + string(f) + " API reference."
	res.Tips = []string{"cld opens nothing; open the address in a browser."}
	return res
}

// listResult is -ls: family f's methods, in the old order.
func listResult(f Family) output.Result {
	var recs []output.Record
	mapped := 0
	for _, mi := range Methods(f) {
		if mi.Mapped {
			mapped++
		}
		recs = append(recs, output.NewRecord(fieldMethod,
			output.Field{Name: fieldMethod, Value: mi.Name},
			output.Field{Name: fieldParams, Value: mi.Params},
			output.Field{Name: fieldMapped, Value: mi.Mapped},
		))
	}
	res := output.List(recs...)
	res.Outcome = fmt.Sprintf("%d %s methods; %d supported, %d not supported yet.", len(recs), f, mapped, len(recs)-mapped)
	return res
}

// autoPaginate is -A: when the first response has the method's cursor field, it asks (unless
// -F or --yes), then fetches each next page and merges them as the old CLI did
// (handle_auto_pagination and merge_responses in cloudinary-cli 1.18.0).
func autoPaginate(rc *runctx.Context, cl *transport.Client, inv Invocation, opts BuildOptions, cursorField string,
	first transport.Response, fl Flags, warnings []string) ([]byte, []string, error) {
	keep := normalizeFields(fl.FilterFields)
	all, ok := parseObject(first.Body)
	if !ok {
		return first.Body, append(warnings, "-A: the response is not a JSON object, so there is nothing to follow."), nil
	}
	if _, has := all.vals[cursorField]; !has {
		// One page: keep the requested fields of the lists that have one of them.
		changed := false
		for _, k := range all.keys {
			if filtered, did := whitelistIfMatching(all.vals[k], keep); did {
				all.vals[k], changed = filtered, true
			}
		}
		if !changed {
			return first.Body, warnings, nil
		}
		return all.encode(), warnings, nil
	}
	if !fl.Force {
		question := "-A follows every page with more API calls."
		if left := first.Header.Get("X-FeatureRateLimit-Remaining"); left != "" {
			question += " " + left + " Admin API calls remain this hour."
		}
		yes, err := confirm(rc, question+" Continue?")
		if err != nil {
			return nil, nil, err
		}
		if !yes {
			return first.Body, append(warnings, "-A was not confirmed: this is the first page only."), nil
		}
	}
	listField := ""
	seen := map[string]bool{}
	cur := all
	for pages := 0; ; pages++ {
		cursor := cursorOf(cur.vals[cursorField])
		if cursor == "" {
			break
		}
		if seen[cursor] {
			return nil, nil, apiErr("The same page was returned twice.")
		}
		if pages >= maxAutoPages {
			return nil, nil, apiErr(fmt.Sprintf("The listing still had more pages after %d; the run stopped there.", maxAutoPages))
		}
		seen[cursor] = true
		o := opts
		o.Cursor = cursor
		plan, err := Build(inv, o)
		if err != nil {
			return nil, nil, err
		}
		resp, err := send(rc, cl, plan.Requests)
		_ = plan.Close()
		if err != nil {
			return nil, nil, err
		}
		next, ok := parseObject(resp.Body)
		if !ok {
			return nil, nil, apiErr("A page of the response is not a JSON object.")
		}
		if listField == "" {
			// merge_responses: the last list that differs between the first two pages.
			for _, k := range all.keys {
				if isArray(all.vals[k]) && !jsonEqual(all.vals[k], next.get(k, []byte("0"))) {
					listField = k
				}
			}
			if listField == "" {
				return nil, nil, apiErr("Could not tell which list of the pages to merge.")
			}
			all.vals[listField] = whitelist(all.vals[listField], keep)
		}
		merged, err := concatArrays(all.vals[listField], whitelist(next.get(listField, []byte("[]")), keep))
		if err != nil {
			return nil, nil, err
		}
		all.vals[listField] = merged
		cur = next
	}
	all.remove(cursorField)
	return all.encode(), warnings, nil
}

// apiErr is an API error from following pages.
func apiErr(message string) error {
	e := clierr.New(clierr.API, message)
	e.Fix = "Run the command again without -A to fetch one page. " + clierr.ReportFix
	return e
}

// normalizeFields is normalize_list_params over the -ff values: each split on commas.
func normalizeFields(ff []string) []string {
	var out []string
	for _, f := range ff {
		out = append(out, strings.Split(f, ",")...)
	}
	return out
}

// object is a JSON object that keeps its keys' order and its values' bytes.
type object struct {
	keys []string
	vals map[string]json.RawMessage
}

// parseObject reads data as a JSON object; ok is false when it is not one.
func parseObject(data []byte) (*object, bool) {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if d, isDelim := tok.(json.Delim); err != nil || !isDelim || d != '{' {
		return nil, false
	}
	o := &object{vals: map[string]json.RawMessage{}}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, false
		}
		k, _ := tok.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, false
		}
		if _, dup := o.vals[k]; !dup {
			o.keys = append(o.keys, k)
		}
		o.vals[k] = v
	}
	if _, err := dec.Token(); err != nil {
		return nil, false
	}
	return o, true
}

func (o *object) get(k string, def json.RawMessage) json.RawMessage {
	if v, ok := o.vals[k]; ok {
		return v
	}
	return def
}

func (o *object) remove(k string) {
	if _, ok := o.vals[k]; !ok {
		return
	}
	delete(o.vals, k)
	for i, key := range o.keys {
		if key == k {
			o.keys = append(o.keys[:i:i], o.keys[i+1:]...)
			break
		}
	}
}

// encode writes the object compactly, its values' bytes as they came.
func (o *object) encode() []byte {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, k := range o.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		name, _ := json.Marshal(k)
		b.Write(name)
		b.WriteByte(':')
		b.Write(o.vals[k])
	}
	b.WriteByte('}')
	return b.Bytes()
}

// cursorOf is the cursor in v when it is a non-empty string, else "" (no next page).
func cursorOf(v json.RawMessage) string {
	var s string
	if json.Unmarshal(v, &s) != nil {
		return ""
	}
	return s
}

func isArray(v json.RawMessage) bool {
	v = bytes.TrimSpace(v)
	return len(v) > 0 && v[0] == '['
}

func jsonEqual(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

// items reads a JSON array's elements; ok is false when v is not an array.
func items(v json.RawMessage) ([]json.RawMessage, bool) {
	var out []json.RawMessage
	if !isArray(v) || json.Unmarshal(v, &out) != nil {
		return nil, false
	}
	return out, true
}

// concatArrays appends array b's elements to array a's.
func concatArrays(a, b json.RawMessage) (json.RawMessage, error) {
	x, okA := items(a)
	y, okB := items(b)
	if !okA || !okB {
		return nil, apiErr("A page's list is not a JSON array.")
	}
	return encodeArray(append(x, y...)), nil
}

func encodeArray(elems []json.RawMessage) json.RawMessage {
	var b bytes.Buffer
	b.WriteByte('[')
	for i, e := range elems {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(e)
	}
	b.WriteByte(']')
	return b.Bytes()
}

// whitelist is whitelist_keys: with fields to keep and a list of objects only, each object
// keeps those fields it has, in the order given; anything else is unchanged.
func whitelist(v json.RawMessage, keep []string) json.RawMessage {
	if len(keep) == 0 {
		return v
	}
	elems, ok := items(v)
	if !ok {
		return v
	}
	objs := make([]*object, len(elems))
	for i, e := range elems {
		o, isObj := parseObject(e)
		if !isObj {
			return v
		}
		objs[i] = o
	}
	out := make([]json.RawMessage, len(objs))
	for i, o := range objs {
		kept := &object{vals: map[string]json.RawMessage{}}
		for _, k := range keep {
			if val, has := o.vals[k]; has {
				if _, dup := kept.vals[k]; !dup {
					kept.keys = append(kept.keys, k)
				}
				kept.vals[k] = val
			}
		}
		out[i] = kept.encode()
	}
	return encodeArray(out)
}

// whitelistIfMatching filters v as whitelist does when it is a list in which some object has
// one of the fields to keep (the single-page case of -A -ff).
func whitelistIfMatching(v json.RawMessage, keep []string) (json.RawMessage, bool) {
	if len(keep) == 0 {
		return v, false
	}
	elems, ok := items(v)
	if !ok {
		return v, false
	}
	for _, e := range elems {
		if o, isObj := parseObject(e); isObj {
			for _, k := range keep {
				if _, has := o.vals[k]; has {
					return whitelist(v, keep), true
				}
			}
		}
	}
	return v, false
}

// declareSecretArgs declares to the masker, before anything is checked, every value of the
// command line that may be a secret: the values of keys that name one (api_secret=..., -o
// api_secret ...), and for utils api_sign_request every positional value after the parameters,
// as its api_secret is a positional that may be typed in another slot. Values too short to be a
// secret are dropped by the runner.
func declareSecretArgs(rc *runctx.Context, inv Invocation) {
	if inv.Family == Utils && inv.Method == "api_sign_request" {
		for i, a := range inv.Args {
			if i > 0 {
				rc.DeclareSecret(a)
			}
		}
	}
	for _, a := range inv.Args {
		if k, v, ok := strings.Cut(a, "="); ok && transport.SecretName(k) {
			rc.DeclareSecret(v)
		}
	}
	for _, kv := range append(slices.Clone(inv.Raw), inv.Parsed...) {
		if transport.SecretName(kv.Key) {
			rc.DeclareSecret(kv.Value)
		}
	}
}

// planAccount is the account a provisioning plan's request goes to: the path segment after
// /accounts/, unescaped (it differs from the configured one with account_id=), else def.
func planAccount(plan Plan, def string) string {
	if len(plan.Requests) == 0 {
		return def
	}
	_, rest, ok := strings.Cut(plan.Requests[0].Path, "/provisioning/accounts/")
	if !ok {
		return def
	}
	seg, _, _ := strings.Cut(rest, "/")
	if u, err := url.PathUnescape(seg); err == nil && u != "" {
		return u
	}
	return def
}
