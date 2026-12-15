// Package debugcmd is the hidden diagnostic command `cld debug contract`. It exercises the
// output contract without network access, credentials or configuration: built-in records by
// default, or a scenario chosen with a flag (a failure with any registry code, a batch with
// failed items, a question that needs an answer, a destructive write that needs confirmation,
// planted secrets, warnings, tips and next actions, a raw JSON document, several pages,
// progress events). It is not a product command and its flags are not a stable
// surface.
package debugcmd

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/interact"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/mask"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/suggest"
)

// GroupUse is the name of the hidden `debug` group.
const GroupUse = "debug"

// GroupShort is the group's one-line summary.
const GroupShort = "Diagnostic commands. Not a stable surface."

// ContractUse is the name of the `contract` command under `debug`.
const ContractUse = "contract"

// ContractShort is the contract command's one-line summary.
const ContractShort = "Diagnostic: exercise the output contract. Not a product command."

// ContractExamples returns example command lines for the contract command's help, as a new
// slice. Each one runs as written and has no shell quoting; the --fail and --fail-items ones
// end in the failure they simulate.
func ContractExamples() []string {
	return []string{
		"cld debug contract --json",
		"cld debug contract --fail NOT_FOUND --json",
		"cld debug contract --batch 3 --fail-items 1 --json",
		"cld debug contract --ask --name alice --json",
	}
}

// The default record's field names, in declared order. id is the ID.
const (
	fieldID   = "id"
	fieldName = "name"
	fieldSize = "size"
	fieldNote = "note"
)

// Fields returns the field names of the default records, in order, as a new slice, so the
// runner can check --fields before the command runs.
func Fields() []string {
	return []string{fieldID, fieldName, fieldSize, fieldNote}
}

// fieldGreeting is the --ask record's second field; its first is name, the ID.
const fieldGreeting = "greeting"

// askFields returns the field names of the --ask record, in order, as a new slice.
func askFields() []string {
	return []string{fieldName, fieldGreeting}
}

// The --ask question and the flag that answers it.
const (
	askQuestion = "Name:"
	askFlag     = "--name"
)

// The --destroy record's fields, in order; file, the path of the state file, is the ID.
const (
	fieldFile   = "file"
	fieldAction = "action"
	fieldDone   = "done"
)

// destroyFields returns the field names of the --destroy record, in order, as a new slice.
func destroyFields() []string {
	return []string{fieldFile, fieldAction, fieldDone}
}

// The --destroy state file, its content after a real run, and the actions it reports.
const (
	stateFileName  = "cld-debug-contract.state"
	destroyedState = "destroyed by cld debug contract\n"
	actionCreate   = "create"
	actionReplace  = "overwrite"
)

// The --emit-secret values. Both are fake. PlantedSecret is declared secret to the runner;
// PlantedURL's credential part is masked by the cloudinary:// rule alone.
const (
	PlantedSecret = "PLANTEDdebugSECRETnotREAL0042"
	PlantedURL    = "cloudinary://000000000000000:PLANTEDurlSECRETnotREAL99@democloud"
	secretRecord  = "secret-" + PlantedSecret
)

// Values used by the scenarios.
const (
	httpAPIMessage  = "Simulated server message."
	itemFailCode    = string(clierr.NotFound)
	itemFailMessage = "Simulated item failure."
	listCodesFix    = "Run `cld errors -q` to list the codes."
)

// Options are the scenario flags of one `cld debug contract` run. A nil pointer means the flag
// was not given. Build one per root, bind it with BindFlags and call Run.
type Options struct {
	// Fail is --fail <CODE>: fail with that registry code.
	Fail *string
	// HTTPStatus is --http-status <n>: with Fail, build the error through the HTTP mapping.
	HTTPStatus *int
	// Batch is --batch <n>: return a batch of n items.
	Batch *int
	// FailItems is --fail-items <k>: with Batch, the last k items fail.
	FailItems *int
	// Ask is --ask: the run needs an answer (a name), from --name or a prompt.
	Ask bool
	// Name is --name <value>: with Ask, the answer, so nothing is prompted or read.
	Name *string
	// EmitExtras is --emit-extras: add a warning, a tip and one next action of each kind.
	EmitExtras bool
	// Destroy is --destroy: overwrite the state file in StateDir, after confirmation.
	Destroy bool
	// StateDir is --state-dir <dir>: with Destroy, the directory that holds the state file.
	StateDir *string
	// EmitSecret is --emit-secret: declare PlantedSecret secret and put it, PlantedURL and the
	// CLOUDINARY_URL and CLOUDINARY_API_SECRET values in the data, the hints, the outcome and
	// any error message and fix.
	EmitSecret bool
	// Raw is --raw <json>: return this text as a raw result (output.RawJSON), printed
	// unchanged. Hidden.
	Raw *string
	// RawListKey is --raw-list-key <key>: with Raw, the key whose array holds the items.
	RawListKey *string
	// RawIDField is --raw-id-field <field>: with Raw, the items' ID field.
	RawIDField *string
	// Pages is --pages <n>: return n pages, each with Next to the one after, of the built-in
	// records (record IDs continue from page to page), or of the --raw document. Hidden.
	Pages *int
	// Progress is --progress <n>: report n progress events before returning. Hidden.
	Progress *int
}

// BindFlags registers the scenario flags on fs, bound to o.
func BindFlags(fs *pflag.FlagSet, o *Options) {
	fs.Var(&optional[string]{p: &o.Fail, parse: parseString, typ: "string"}, "fail",
		"Fail with this error `CODE` (see cld errors)")
	fs.Var(&optional[int]{p: &o.HTTPStatus, parse: strconv.Atoi, typ: "int"}, "http-status",
		"With --fail, build the error from this HTTP `status` (400 to 599)")
	fs.Var(&optional[int]{p: &o.Batch, parse: strconv.Atoi, typ: "int"}, "batch",
		"Return a batch of `n` items")
	fs.Var(&optional[int]{p: &o.FailItems, parse: strconv.Atoi, typ: "int"}, "fail-items",
		"With --batch, make the last `k` items fail")
	fs.BoolVar(&o.Ask, "ask", false, "Need an answer (a name); --name supplies it, else prompt in a terminal")
	fs.Var(&optional[string]{p: &o.Name, parse: parseString, typ: "string"}, "name",
		"With --ask, answer with this `value` instead of a prompt")
	fs.BoolVar(&o.EmitExtras, "emit-extras", false, "Add a warning, a tip and one next action of each kind")
	fs.BoolVar(&o.EmitSecret, "emit-secret", false,
		"Put a registered secret and a cloudinary:// URL in the data, hints and errors (all masked)")
	fs.BoolVar(&o.Destroy, "destroy", false,
		"Overwrite the state file in --state-dir; asks first in a terminal, else needs --yes; honours --dry-run")
	fs.Var(&optional[string]{p: &o.StateDir, parse: parseString, typ: "string"}, "state-dir",
		"With --destroy, the `dir` whose state file is overwritten")
	// The flags below exercise the core for later commands (raw results, paging, progress);
	// they are hidden, so the contract command's help is unchanged.
	hidden := []string{"raw", "raw-list-key", "raw-id-field", "pages", "progress"}
	fs.Var(&optional[string]{p: &o.Raw, parse: parseString, typ: "string"}, "raw",
		"Return this `json` text as a raw result, printed unchanged")
	fs.Var(&optional[string]{p: &o.RawListKey, parse: parseString, typ: "string"}, "raw-list-key",
		"With --raw, the `key` whose array holds the items")
	fs.Var(&optional[string]{p: &o.RawIDField, parse: parseString, typ: "string"}, "raw-id-field",
		"With --raw, the items' ID `field`")
	fs.Var(&optional[int]{p: &o.Pages, parse: strconv.Atoi, typ: "int"}, "pages",
		"Return `n` pages; -q, -0 and --ndjson follow them all")
	fs.Var(&optional[int]{p: &o.Progress, parse: strconv.Atoi, typ: "int"}, "progress",
		"Report `n` progress events on stderr before returning")
	for _, name := range hidden {
		_ = fs.MarkHidden(name) // the names are registered just above
	}
}

// ResultFields returns the field names of the records this run returns: the batch item
// fields with --batch, the greeting's fields with --ask, the state file's fields with
// --destroy, else the default records' fields.
func (o *Options) ResultFields() []string {
	if o.Raw != nil {
		return nil // whatever the document holds
	}
	if o.Destroy {
		return destroyFields()
	}
	if o.Ask {
		return askFields()
	}
	if o.Batch != nil {
		return output.BatchFields()
	}
	return Fields()
}

// LenientFields reports whether --fields must not reject names this run's data lacks: true
// with --raw, whose items are whatever the document holds.
func (o *Options) LenientFields() bool {
	return o.Raw != nil
}

// Run runs the chosen scenario. It returns data or a typed error and never writes to a
// stream itself; the --ask prompt goes through interact.Ask. A flag combination it cannot
// honour is a USAGE error with its own fix.
func (o *Options) Run(rc *runctx.Context, args []string) (output.Result, error) {
	if len(args) > 0 {
		return output.Result{}, usageError(fmt.Sprintf("%q takes no arguments.", "cld debug contract"),
			"Run `cld debug contract` with no arguments.")
	}
	if o.HTTPStatus != nil && o.Fail == nil {
		return output.Result{}, usageError("--http-status needs --fail.",
			"Add --fail <CODE>, for example --fail NOT_FOUND --http-status 404.")
	}
	if o.FailItems != nil && o.Batch == nil {
		return output.Result{}, usageError("--fail-items needs --batch.",
			"Add --batch <n>, for example --batch 5 --fail-items 2.")
	}
	if o.Batch != nil && o.Fail != nil {
		return output.Result{}, usageError("--batch and --fail cannot be used together.",
			"Pass only one of --batch and --fail.")
	}
	if err := o.checkAsk(); err != nil {
		return output.Result{}, err
	}
	if err := o.checkDestroy(); err != nil {
		return output.Result{}, err
	}
	if err := o.checkStreams(); err != nil {
		return output.Result{}, err
	}
	if o.Progress != nil {
		for i := 1; i <= *o.Progress; i++ {
			rc.Progress(progressEvent, output.Field{Name: "step", Value: i}, output.Field{Name: "of", Value: *o.Progress})
		}
	}
	var secrets string // the planted text, with --emit-secret
	if o.EmitSecret {
		if o.Ask || o.Destroy {
			return output.Result{}, usageError("--emit-secret works only with the default records, --fail or --batch.",
				"Drop --ask and --destroy, or drop --emit-secret.")
		}
		rc.DeclareSecret(PlantedSecret)
		secrets = plantedText(rc)
	}

	var res output.Result
	switch {
	case o.Destroy:
		var err error
		if res, err = o.destroy(rc); err != nil {
			return output.Result{}, err
		}
	case o.Ask:
		var err error
		if res, err = o.ask(rc); err != nil {
			return output.Result{}, err
		}
	case o.Fail != nil:
		err := o.failure()
		var e *clierr.Error
		if o.EmitSecret && errors.As(err, &e) {
			plantError(e, secrets)
		}
		return output.Result{}, err
	case o.Batch != nil:
		var err error
		if res, err = o.batch(); err != nil {
			return output.Result{}, err
		}
	case o.Raw != nil:
		res = o.raw(1)
	case o.Pages != nil:
		res = page(1, *o.Pages)
	default:
		res = records()
	}
	if o.EmitExtras {
		addExtras(&res)
	}
	if o.EmitSecret {
		plantResult(&res, secrets)
	}
	return res, nil
}

// plantedText is the text --emit-secret places everywhere: the planted secret, the planted
// URL, and the values of CLOUDINARY_URL (and its secret part on its own) and
// CLOUDINARY_API_SECRET when they are set. The runner registers the variables' values; this
// command declares only PlantedSecret.
func plantedText(rc *runctx.Context) string {
	text := "secret " + PlantedSecret + ", URL " + PlantedURL
	if v := rc.Getenv("CLOUDINARY_URL"); v != "" {
		text += ", CLOUDINARY_URL " + v
		if secret, ok := mask.URLSecret(v); ok {
			text += ", its secret " + secret
		}
	}
	if v := rc.Getenv("CLOUDINARY_API_SECRET"); v != "" {
		text += ", CLOUDINARY_API_SECRET " + v
	}
	return text
}

// plantResult puts text in res: a record whose ID holds the planted secret (default records),
// every failed item's error message (--batch), a warning, a tip, a next action's command and
// the outcome sentence.
func plantResult(res *output.Result, text string) {
	switch res.Kind {
	case output.KindBatch:
		for i := range res.Items {
			if e := res.Items[i].Error; e != nil {
				res.Items[i].Error = &output.ItemError{Code: e.Code, Message: strings.TrimSuffix(e.Message, ".") + ": " + text + "."}
			}
		}
	case output.KindList:
		res.Records = append(res.Records, output.NewRecord(fieldID,
			output.Field{Name: fieldID, Value: secretRecord},
			output.Field{Name: fieldName, Value: PlantedURL},
			output.Field{Name: fieldSize, Value: 0},
			output.Field{Name: fieldNote, Value: text},
		))
		res.Outcome = fmt.Sprintf("%d records.", len(res.Records))
	}
	res.Warnings = append(res.Warnings, "Planted for masking: "+text+".")
	res.Tips = append(res.Tips, "Every planted value shows as ****: "+text+".")
	res.NextActions = append(res.NextActions, output.NextAction{
		Command:     "cld debug contract --emit-secret # " + text,
		Kind:        output.ActionRun,
		Description: "Run it again; " + PlantedSecret + " stays masked.",
	})
	res.Outcome = strings.TrimSuffix(res.Outcome, ".") + "; planted " + text + "."
}

// plantError puts text in the error's message and fix, and in the server's message when there
// is one; the code, and so the exit code, is unchanged.
func plantError(e *clierr.Error, text string) {
	e.Message = strings.TrimSuffix(e.Message, ".") + " (" + text + ")."
	e.Fix = strings.TrimSuffix(e.Fix, ".") + " (" + text + ")."
	if e.APIMessage != "" {
		e.APIMessage += " (" + text + ")"
	}
}

// progressEvent is the event name of the --progress events.
const progressEvent = "debug.step"

// checkStreams rejects --raw-list-key and --raw-id-field without --raw, --raw and --pages
// with another scenario, a --pages under 1 and a negative --progress.
func (o *Options) checkStreams() error {
	other := func() string {
		switch {
		case o.Fail != nil:
			return "--fail"
		case o.Batch != nil:
			return "--batch"
		case o.Ask:
			return "--ask"
		case o.Destroy:
			return "--destroy"
		}
		return ""
	}()
	switch {
	case o.RawListKey != nil && o.Raw == nil:
		return usageError("--raw-list-key needs --raw.", `Add --raw <json>, for example --raw '{"items":[]}' --raw-list-key items.`)
	case o.RawIDField != nil && o.Raw == nil:
		return usageError("--raw-id-field needs --raw.", `Add --raw <json>, for example --raw '[{"id":"a"}]' --raw-id-field id.`)
	case o.Raw != nil && other != "":
		return usageError("--raw and "+other+" cannot be used together.", "Pass only one of --raw and "+other+".")
	case o.Pages != nil && other != "":
		return usageError("--pages and "+other+" cannot be used together.", "Pass only one of --pages and "+other+".")
	case o.Pages != nil && *o.Pages < 1:
		return usageError(fmt.Sprintf("--pages %d is too small; there is at least 1 page.", *o.Pages), "Pass --pages 1 or more.")
	case o.Progress != nil && *o.Progress < 0:
		return usageError(fmt.Sprintf("--progress %d is negative.", *o.Progress), "Pass --progress 0 or more.")
	}
	return nil
}

// raw is the --raw scenario: the --raw text as a raw result, page k of --pages (1 without
// it); every page holds the same document.
func (o *Options) raw(k int) output.Result {
	var listKey, idField string
	if o.RawListKey != nil {
		listKey = *o.RawListKey
	}
	if o.RawIDField != nil {
		idField = *o.RawIDField
	}
	res := output.RawJSON([]byte(*o.Raw), listKey, idField)
	if o.Pages != nil {
		n := *o.Pages
		res.Outcome = fmt.Sprintf("Page %d of %d.", k, n)
		if k < n {
			res.NextActions = []output.NextAction{nextPageAction(n)}
			res.Next = func() (output.Result, error) { return o.raw(k + 1), nil }
		}
	}
	return res
}

// page is page k of the --pages n scenario: the three built-in records, with IDs that
// continue from page to page (rec-1 to rec-3, then rec-4 to rec-6), and Next to page k+1
// until page n. Every page but the last suggests following the pages.
func page(k, n int) output.Result {
	res := records()
	for i := range res.Records {
		res.Records[i].Fields[0].Value = fmt.Sprintf("rec-%d", 3*(k-1)+i+1)
	}
	res.Outcome = fmt.Sprintf("Page %d of %d: 3 records.", k, n)
	if k < n {
		res.NextActions = []output.NextAction{nextPageAction(n)}
		res.Next = func() (output.Result, error) { return page(k+1, n), nil }
	}
	return res
}

// nextPageAction is the next action on a page that is not the last.
func nextPageAction(n int) output.NextAction {
	return output.NextAction{
		Command:     fmt.Sprintf("cld debug contract --pages %d --ndjson", n),
		Kind:        output.ActionRun,
		Description: "Get every page; -q, -0 and --ndjson follow them.",
	}
}

// records is the default scenario: three built-in records, one with HTML-like text and one
// with non-ASCII text.
func records() output.Result {
	rec := func(id, name string, size int, note string) output.Record {
		return output.NewRecord(fieldID,
			output.Field{Name: fieldID, Value: id},
			output.Field{Name: fieldName, Value: name},
			output.Field{Name: fieldSize, Value: size},
			output.Field{Name: fieldNote, Value: note},
		)
	}
	res := output.List(
		rec("rec-1", "alpha", 42, "plain"),
		rec("rec-2", "beta", 7, "<&> tag"),
		rec("rec-3", "gamma", 1234, "café"),
	)
	res.Outcome = "3 records."
	return res
}

// checkAsk rejects --name without --ask, --ask with another scenario and an empty --name.
func (o *Options) checkAsk() error {
	switch {
	case o.Name != nil && !o.Ask:
		return usageError("--name needs --ask.", "Add --ask, for example --ask --name alice.")
	case o.Ask && o.Fail != nil:
		return usageError("--ask and --fail cannot be used together.", "Pass only one of --ask and --fail.")
	case o.Ask && o.Batch != nil:
		return usageError("--ask and --batch cannot be used together.", "Pass only one of --ask and --batch.")
	case o.Name != nil && strings.TrimSpace(*o.Name) == "":
		return usageError("--name is empty.", "Pass a name, for example --name alice.")
	}
	return nil
}

// ask is the --ask scenario: a greeting for a name taken from --name, or asked for with
// interact.Ask, which fails with USAGE naming --name in a run that cannot prompt.
func (o *Options) ask(rc *runctx.Context) (output.Result, error) {
	var name string
	if o.Name != nil {
		name = *o.Name
	} else {
		var err error
		if name, err = interact.Ask(rc, askQuestion, askFlag); err != nil {
			return output.Result{}, err
		}
	}
	res := output.Object(output.NewRecord(fieldName,
		output.Field{Name: fieldName, Value: name},
		output.Field{Name: fieldGreeting, Value: "Hello, " + name + "."},
	))
	res.Outcome = "Greeted " + name + "."
	return res, nil
}

// checkDestroy rejects --state-dir without --destroy, --destroy without a --state-dir and
// --destroy with another scenario.
func (o *Options) checkDestroy() error {
	switch {
	case o.StateDir != nil && !o.Destroy:
		return usageError("--state-dir needs --destroy.", "Add --destroy, for example --destroy --state-dir ./state.")
	case !o.Destroy:
		return nil
	case o.Fail != nil:
		return usageError("--destroy and --fail cannot be used together.", "Pass only one of --destroy and --fail.")
	case o.Batch != nil:
		return usageError("--destroy and --batch cannot be used together.", "Pass only one of --destroy and --batch.")
	case o.Ask:
		return usageError("--destroy and --ask cannot be used together.", "Pass only one of --destroy and --ask.")
	case o.StateDir == nil:
		return usageError("--destroy needs --state-dir.", "Add --state-dir <dir>, for example --destroy --state-dir ./state.")
	case strings.TrimSpace(*o.StateDir) == "":
		return usageError("--state-dir is empty.", "Pass a directory, for example --state-dir ./state.")
	}
	return nil
}

// destroy is the --destroy scenario: it overwrites (or creates) the state file in the
// --state-dir directory, the path used as given. The directory must exist; the question goes
// through interact.Confirm, which needs --yes in a run that cannot prompt and passes at once
// with --yes or --dry-run.
//
// Every outcome returns the same shape, one record of file, action and done:
//   - a real run writes the file and reports done true;
//   - a dry run writes nothing and reports the planned action with done false and DryRun set;
//   - a declined confirmation writes nothing and reports done false: declining is not an error.
func (o *Options) destroy(rc *runctx.Context) (output.Result, error) {
	dir := *o.StateDir
	file := filepath.Join(dir, stateFileName)
	if err := checkStateDir(dir); err != nil {
		return output.Result{}, err
	}
	action := actionReplace
	if _, err := os.Lstat(file); errors.Is(err, fs.ErrNotExist) {
		action = actionCreate
	}
	ok, err := interact.Confirm(rc, "Destroy the state in "+dir+"?")
	if err != nil {
		return output.Result{}, err
	}
	rec := func(done bool) output.Record {
		return output.NewRecord(fieldFile,
			output.Field{Name: fieldFile, Value: file},
			output.Field{Name: fieldAction, Value: action},
			output.Field{Name: fieldDone, Value: done},
		)
	}
	switch {
	case !ok:
		res := output.Object(rec(false))
		res.Outcome = "Nothing destroyed."
		return res, nil
	case rc.Options.DryRun:
		res := output.Object(rec(false))
		res.DryRun = true
		res.Outcome = fmt.Sprintf("Would %s %s.", action, file)
		return res, nil
	}
	// Nothing destructive runs after Ctrl-C, even when the answer was yes.
	if err := rc.Context().Err(); err != nil {
		return output.Result{}, err
	}
	if err := os.WriteFile(file, []byte(destroyedState), 0o600); err != nil {
		e := clierr.New(clierr.IO, fmt.Sprintf("Could not write %s: %v.", file, err))
		e.Fix = "Check that the --state-dir directory is writable."
		return output.Result{}, e
	}
	res := output.Object(rec(true))
	res.Outcome = "Destroyed the state in " + dir + "."
	return res, nil
}

// checkStateDir is an IO error, with a fix, when dir does not exist or is not a directory.
func checkStateDir(dir string) error {
	info, err := os.Stat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		e := clierr.New(clierr.IO, fmt.Sprintf("The state directory %s does not exist.", dir))
		e.Fix = "Create the directory first, or pass an existing one to --state-dir."
		return e
	case err != nil:
		e := clierr.New(clierr.IO, fmt.Sprintf("Could not read the state directory %s: %v.", dir, err))
		e.Fix = "Check the --state-dir path and its permissions."
		return e
	case !info.IsDir():
		e := clierr.New(clierr.IO, fmt.Sprintf("The state directory %s is not a directory.", dir))
		e.Fix = "Pass a directory to --state-dir."
		return e
	}
	return nil
}

// failure is the --fail scenario: the error for the chosen code, built directly or, with
// --http-status, through the HTTP mapping.
func (o *Options) failure() error {
	code := clierr.Code(*o.Fail)
	if _, ok := clierr.Lookup(code); !ok {
		return unknownCode(*o.Fail)
	}
	if o.HTTPStatus != nil {
		n := *o.HTTPStatus
		if n < 400 || n > 599 {
			return usageError(fmt.Sprintf("--http-status %d is not an HTTP error status.", n),
				"Pass a status from 400 to 599, for example --http-status 404.")
		}
		e := clierr.FromHTTP(n, httpAPIMessage, nil)
		if e.Code != code {
			return usageError(fmt.Sprintf("HTTP %d maps to %s, not %s.", n, e.Code, code),
				fmt.Sprintf("Pass --fail %s with --http-status %d.", e.Code, n))
		}
		return e
	}
	e := clierr.New(code, fmt.Sprintf("Simulated %s failure.", code)) // its fix is a sentence
	if code == clierr.Usage || code == clierr.Conflict {
		// Their registry fixes are placeholders ("Shown per case").
		e.Fix = "Run `cld debug contract` without --fail."
	}
	return e
}

// unknownCode is the USAGE error for a --fail value that is not a registry code.
func unknownCode(name string) error {
	var codes []string
	for _, info := range clierr.All() {
		codes = append(codes, string(info.Code))
	}
	fix := listCodesFix
	if near := suggest.Closest(name, codes); len(near) > 0 {
		fix = fmt.Sprintf("Did you mean %s? %s", strings.Join(near, ", "), fix)
	}
	return usageError(fmt.Sprintf("Unknown error code %q.", name), fix)
}

// batch is the --batch scenario: n items with IDs item-1 to item-n, the last k failing.
func (o *Options) batch() (output.Result, error) {
	n, k := *o.Batch, 0
	if o.FailItems != nil {
		k = *o.FailItems
	}
	switch {
	case n < 1:
		return output.Result{}, usageError(fmt.Sprintf("--batch %d is too small; a batch needs at least 1 item.", n),
			"Pass --batch 1 or more.")
	case k < 0:
		return output.Result{}, usageError(fmt.Sprintf("--fail-items %d is negative.", k),
			"Pass --fail-items 0 or more.")
	case k > n:
		return output.Result{}, usageError(fmt.Sprintf("--fail-items %d is more than --batch %d.", k, n),
			fmt.Sprintf("Pass --fail-items from 0 to %d.", n))
	}
	items := make([]output.ItemOutcome, n)
	for i := range items {
		items[i] = output.ItemOutcome{ID: fmt.Sprintf("item-%d", i+1), OK: true}
		if i >= n-k {
			items[i].OK = false
			items[i].Error = &output.ItemError{Code: itemFailCode, Message: itemFailMessage}
		}
	}
	res := output.Batch(items...)
	if n == 1 {
		res.Outcome = "Processed 1 item."
	} else {
		res.Outcome = fmt.Sprintf("Processed %d items.", n)
	}
	return res, nil
}

// addExtras adds one warning, one tip and one next action of each kind to res.
func addExtras(res *output.Result) {
	res.Warnings = append(res.Warnings, "This is a simulated warning; nothing is wrong.")
	res.Tips = append(res.Tips, "Pass --json to get these hints in the summary line.")
	res.NextActions = append(res.NextActions,
		output.NextAction{Command: "cld errors", Kind: output.ActionRun,
			Description: "List the error codes."},
		output.NextAction{Command: "cld debug contract --fail <CODE>", Kind: output.ActionTemplate,
			Description: "Simulate a failure with a code of your choice."},
		output.NextAction{Command: "Open the Cloudinary console and check the asset.", Kind: output.ActionHuman,
			Description: "A step for a person; there is nothing to run."},
	)
}

// usageError is a USAGE error with its own fix; the registry's USAGE fix is a placeholder.
func usageError(msg, fix string) *clierr.Error {
	e := clierr.New(clierr.Usage, msg)
	e.Fix = fix
	return e
}

// optional is a flag value that records whether the flag was given: *p stays nil until Set.
type optional[T any] struct {
	p     **T
	parse func(string) (T, error)
	typ   string
}

func parseString(s string) (string, error) { return s, nil }

// String returns the value as text, or "" when the flag was not given.
func (v *optional[T]) String() string {
	if v == nil || v.p == nil || *v.p == nil {
		return ""
	}
	return fmt.Sprint(**v.p)
}

// Set parses s and stores it.
func (v *optional[T]) Set(s string) error {
	x, err := v.parse(s)
	if err != nil {
		return err
	}
	*v.p = &x
	return nil
}

// Type is the value's type name for help.
func (v *optional[T]) Type() string {
	if v == nil {
		return ""
	}
	return v.typ
}
