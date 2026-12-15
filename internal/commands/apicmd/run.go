package apicmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/api/ops"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/interact"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications/wait"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/shellword"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// maxPages is the most pages a numbered-page list is followed for (the API's own limit).
const maxPages = 100

// run is the operation's command. In order: the flags are checked (unknown parameters,
// values, --body, required parameters), the credentials resolved, a destructive operation or
// an existing --to file confirmed, then the request sent. The result is the response body
// unchanged, with the list key and ID field of the operation; a write in a dry run returns
// the description of the request instead, and a download returns {path, bytes}.
func (o *opCmd) run(rc *runctx.Context, _ []string) (output.Result, error) {
	// Under --wait, --timeout bounds the whole command: the clock starts here.
	start := now(rc)
	if o.all {
		return output.Result{}, usage("--"+flagAll+" only works with --help.",
			fmt.Sprintf("Run `%s --help --%s` to see every parameter.", o.path(), flagAll))
	}
	if o.allowUnknown && o.strictParams {
		return output.Result{}, usage(fmt.Sprintf("--%s and --%s cannot be used together.", flagAllowUnknown, flagStrictParams),
			fmt.Sprintf("Pass --%s to send unknown parameters, or --%s to reject them, not both.", flagAllowUnknown, flagStrictParams))
	}
	// A write whose response has no ID field cannot be printed with -q or -0: refuse before
	// anything is sent, not after the write.
	if (rc.Options.IDs || rc.Options.Null) && o.op.Write && o.op.IDField == "" {
		return output.Result{}, output.NoIDError()
	}
	var unknown []Unknown
	if o.binder.Unknown != nil {
		unknown = o.binder.Unknown(o.cmd)
	}
	for _, u := range unknown {
		if NormalizeFlag(u.Name) == flagReplace {
			// --replace belongs to updates that replace their whole object; elsewhere it would be
			// sent to the service as a parameter, which is never what was meant.
			return output.Result{}, usage(fmt.Sprintf("--%s only applies to an update that replaces its whole object, and %s does not.", flagReplace, o.path()),
				fmt.Sprintf("Drop --%s: this operation sends only what it is given. It applies to: %s.", flagReplace, strings.Join(mergingOperations(), ", ")))
		}
	}
	if err := o.checkWaitFlags(unknown); err != nil {
		return output.Result{}, err
	}
	send, warnings, err := o.resolveUnknown(rc, unknown)
	if err != nil {
		return output.Result{}, err
	}
	o.sent = send
	batchID := ""
	if o.wait {
		if batchID, err = o.prepareWait(send); err != nil {
			return output.Result{}, err
		}
	}
	in, err := o.collect(rc, send)
	if err != nil {
		return output.Result{}, err
	}
	if !o.op.Write && !o.op.Binary && !o.wait {
		// An operation that only reads (a GET, or a POST the description or the overlay marks
		// as a read), with no file to save: a dry run sends nothing.
		if res, ok := rc.ReadOnlyDryRun(); ok {
			return res, nil
		}
	}
	cl, cloud, account, where, err := o.client(rc)
	if err != nil {
		return output.Result{}, err
	}
	if o.op.Destructive {
		ok, err := interact.Confirm(rc, fmt.Sprintf("Run %s on %s (it deletes or replaces data)?", o.path(), where))
		if err != nil {
			return output.Result{}, err
		}
		if !ok {
			return output.Result{}, clierr.New(clierr.Cancelled, "Not confirmed; nothing was sent.")
		}
	}
	if o.op.Binary {
		if err := o.checkTarget(rc); err != nil {
			return output.Result{}, err
		}
	}
	req, done, err := o.request(in, cloud, account)
	if err != nil {
		return output.Result{}, err
	}
	if o.op.Replaces != nil && o.replace {
		// --replace with nothing given would clear every setting of the object.
		if given, err := givenPairs(req); err == nil && len(given) == 0 {
			done()
			return output.Result{}, usage(fmt.Sprintf("--%s with no setting given would clear every setting of the %s; nothing was sent.", flagReplace, o.op.Replaces.Noun),
				fmt.Sprintf("Pass the settings the %s should have, or drop --%s to change only the ones given.", o.op.Replaces.Noun, flagReplace))
		}
	}
	var merge *merged
	if o.op.Replaces != nil && !o.replace {
		// The one exception to sending what is given: the service replaces the whole object,
		// so its current settings are read and sent with the given ones (merge.go).
		r, m, err := o.mergeCurrent(rc, cl, req, o.objectName(in))
		m.dryRun = rc.Options.DryRun
		if err != nil {
			done()
			return output.Result{}, err
		}
		req, merge = r, &m
	}
	for _, v := range transport.SecretValues(req.JSONBody) {
		rc.DeclareSecret(v)
	}
	if merge != nil {
		// The merged body is pairs, given and read: their secret-named values are masked too.
		for _, v := range merge.secrets {
			rc.DeclareSecret(v)
		}
	}
	if o.wait && rc.Options.TimeoutSet {
		// --timeout bounds the whole command: the first request ends by its deadline.
		boundRequest(rc, cl, &req, wait.Deadline(start, time.Time{}, rc.Options.Timeout, true))
	}
	resp, err := cl.Do(rc.Context(), req)
	done()
	if err != nil && o.wait && rc.Options.TimeoutSet {
		err = unanswered(rc, batchID, err)
	}
	if err != nil {
		var e *clierr.Error
		if merge != nil && errors.As(err, &e) && e.Code == clierr.API && e.HTTPStatus >= 400 && e.HTTPStatus < 500 {
			e.Fix = merge.rejectedFix(o.op.Replaces.Noun, e.Fix)
		}
		return output.Result{}, err
	}
	warnings = append(warnings, o.fieldWarnings(rc)...)
	if resp.DryRun {
		res := output.RawJSON(resp.Body, "", "")
		res.DryRun, res.Outcome, res.Warnings = true, "Nothing sent.", warnings
		if merge != nil {
			res.Outcome = merge.outcome(o.op.Replaces.Noun, o.objectName(in), true)
			merge.addNote(&res, o.op.Replaces.Noun)
		}
		if o.wait {
			res.Outcome = fmt.Sprintf("Nothing sent; --%s would read batch %s, sent to %s.", flagWait, batchID, notifications.PollTarget)
		}
		return res, nil
	}
	if o.wait {
		// Without --timeout the default limit counts from the first response.
		deadline := wait.Deadline(start, now(rc), rc.Options.Timeout, rc.Options.TimeoutSet)
		return o.waitFor(rc, cl, batchID, deadline, resp, warnings)
	}
	if o.op.Binary {
		return o.save(rc, resp, warnings)
	}
	res, err := o.page(rc, cl, req, resp, pageState{number: o.startPage(in)})
	if err != nil {
		return output.Result{}, err
	}
	if merge != nil {
		res.Outcome = merge.outcome(o.op.Replaces.Noun, o.objectName(in), false)
		merge.addNote(&res, o.op.Replaces.Noun)
	}
	res.Warnings = append(warnings, res.Warnings...)
	return res, nil
}

// client returns the API client for the operation's scope and the identifiers that fill its
// path: the product environment's cloud name, or the account ID for an account operation, and
// a phrase naming it for the confirmation question. An operation of neither scope (the public
// permissions utilities) uses the account when CLOUDINARY_ACCOUNT_URL is set; otherwise it is
// sent with no credentials at all (o.noAuth), as a product environment's key pair must never
// go to an account-level endpoint, and the product environment's client only supplies the
// host and proxy.
func (o *opCmd) client(rc *runctx.Context) (cl *transport.Client, cloud, account, where string, err error) {
	o.noAuth = o.op.Scope == ops.ScopePublic && strings.TrimSpace(rc.Getenv(config.AccountEnv)) == ""
	useAccount := o.op.Scope == ops.ScopeAccount ||
		(o.op.Scope == ops.ScopePublic && strings.TrimSpace(rc.Getenv(config.AccountEnv)) != "")
	if useAccount {
		creds, err := rc.AccountCredentials()
		if err != nil {
			return nil, "", "", "", err
		}
		cl, err := rc.AccountClient()
		if err != nil {
			return nil, "", "", "", err
		}
		return cl, "", creds.CloudName, "account " + creds.CloudName, nil
	}
	creds, err := rc.Credentials()
	if err != nil {
		return nil, "", "", "", err
	}
	cl, err = rc.Client()
	if err != nil {
		return nil, "", "", "", err
	}
	return cl, creds.CloudName, "", "cloud " + creds.CloudName, nil
}

// fieldWarnings warns about each --fields name the description does not declare: it is kept
// when the response has it.
func (o *opCmd) fieldWarnings(rc *runctx.Context) []string {
	if o.op.Binary || !rc.Options.FieldsSet {
		return nil
	}
	known := declared(o.op)
	if o.wait {
		known = waitFields
	}
	var out []string
	for _, f := range rc.Options.Fields {
		if f = strings.TrimSpace(f); f != "" && !slices.Contains(known, f) {
			out = append(out, "Field "+f+" is not in the API description; it is kept if the response has it.")
		}
	}
	return out
}

// startPage is the page a numbered-page list starts at: --page when given, else 1.
func (o *opCmd) startPage(in input) int {
	if o.op.Paging != ops.PagingPage {
		return 0
	}
	for _, v := range in.values {
		if v.p.Name == o.op.CursorParam && v.isSet {
			if n, err := strconv.Atoi(v.one.text); err == nil {
				return n
			}
		}
	}
	return 1
}

// pageSize is the page_size given, or 0.
func (o *opCmd) pageSize(req transport.Request) int {
	for _, p := range req.Query {
		if p.Key == "page_size" {
			if n, err := strconv.Atoi(fmt.Sprint(p.Value)); err == nil {
				return n
			}
		}
	}
	return 0
}

// pageState is where a list is in its pages: the page number (numbered pages), the cursor
// that fetched this page ("" for the first), how many pages in a row came back empty yet
// with a cursor, and, for a page reached by following Next, how many pages and list items
// came before it in this run.
type pageState struct {
	number int
	used   string
	empty  int
	before struct{ pages, items int }
}

// errRepeatedCursor stops following pages that would never end.
func errRepeatedCursor() *clierr.Error {
	e := clierr.New(clierr.API, "The same page was returned twice.")
	e.Fix = "Run the command with --json to fetch one page. " + clierr.ReportFix
	return e
}

// page turns one response into a result: the body unchanged, or nothing for an empty body.
// When the operation pages, has a list key, and the response says there is more, the result's
// Next fetches the next page (the runner follows it for -q, -0 and --ndjson), and its outcome
// and next action say how to get it by hand. Following stops with errRepeatedCursor when a
// page gives back the cursor that fetched it, or when two pages in a row are empty but still
// have a cursor.
func (o *opCmd) page(rc *runctx.Context, cl *transport.Client, req transport.Request, resp transport.Response, st pageState) (output.Result, error) {
	if len(bytes.TrimSpace(resp.Body)) == 0 {
		res := output.RawJSON(nil, "", "")
		res.Outcome = fmt.Sprintf("Done (HTTP %d).", resp.Status)
		return res, nil
	}
	if err := transport.CheckJSON(resp.Status, resp.Body); err != nil {
		return output.Result{}, err
	}
	res := output.RawJSON(resp.Body, o.op.ListKey, o.op.IDField)
	res.Outcome = fmt.Sprintf("%s %s: HTTP %d.", req.Method, req.Path, resp.Status)
	n, parsed := 0, false
	if o.op.ListKey != "" {
		var doc map[string]json.RawMessage
		if parsed = json.Unmarshal(resp.Body, &doc) == nil; parsed {
			n = listLen(doc, o.op.ListKey)
		}
	}
	if st.before.pages > 0 {
		// A page reached by following Next: the run's outcome is the last page's, so it counts
		// every page written, not this one alone.
		res.Outcome = fmt.Sprintf("%s %s: HTTP %d; %s in %d pages.", req.Method, req.Path, resp.Status,
			plural(st.before.items+n, "item", "items"), st.before.pages+1)
	}
	value, more := o.nextValue(req, resp.Body, st.number)
	if !more {
		return res, nil
	}
	if st.used != "" && value == st.used {
		return output.Result{}, errRepeatedCursor()
	}
	next := pageState{number: st.number + 1, used: value}
	next.before.pages, next.before.items = st.before.pages+1, st.before.items+n
	if parsed && n == 0 {
		next.empty = st.empty + 1
		if next.empty >= 2 {
			return output.Result{}, errRepeatedCursor()
		}
	}
	loc, flag := ops.InQuery, NormalizeFlag(o.op.CursorParam)
	for _, p := range o.params {
		if p.Name == o.op.CursorParam {
			loc, flag = p.In, p.flag
		}
	}
	// The cursor and the command are written for the run's platform (shellword); with a value
	// that cannot be written safely there, the outcome names the flag only and there is no next
	// action.
	if q, ok := shellword.Quote(rc.GOOSName(), value); ok {
		res.Outcome += fmt.Sprintf(" More results: run again with --%s %s.", flag, q)
	} else {
		res.Outcome += fmt.Sprintf(" More results: run again with --%s and the cursor in the response (%s).", flag, shellword.NotShown)
	}
	if line, ok := o.commandLine(rc.GOOSName(), flag, value); ok {
		res.NextActions = []output.NextAction{{
			Command:     line,
			Kind:        output.ActionRun,
			Description: "Get the next page.",
		}}
	}
	res.Next = func() (output.Result, error) {
		nreq, err := withParam(req, loc, o.op.CursorParam, value)
		if err != nil {
			return output.Result{}, err
		}
		r, err := cl.Do(rc.Context(), nreq)
		if err != nil {
			return output.Result{}, err
		}
		return o.page(rc, cl, nreq, r, next)
	}
	return res, nil
}

// nextValue returns the cursor (or page number) of the next page, and whether there is one:
// a non-empty top-level next_cursor for the cursor shapes; for numbered pages, a list that is
// not empty and not shorter than page_size, up to maxPages.
func (o *opCmd) nextValue(req transport.Request, body []byte, pageNo int) (string, bool) {
	if o.op.Paging == ops.PagingNone || o.op.ListKey == "" || o.op.CursorParam == "" {
		return "", false
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(body, &doc) != nil {
		return "", false
	}
	if o.op.Paging == ops.PagingPage {
		n := listLen(doc, o.op.ListKey)
		size := o.pageSize(req)
		if n == 0 || (size > 0 && n < size) || pageNo >= maxPages {
			return "", false
		}
		return strconv.Itoa(pageNo + 1), true
	}
	var cursor string
	if json.Unmarshal(doc["next_cursor"], &cursor) != nil || cursor == "" {
		return "", false
	}
	return cursor, true
}

// listLen is the length of the array at the dotted key in doc, or 0.
func listLen(doc map[string]json.RawMessage, key string) int {
	steps := strings.Split(key, ".")
	for _, s := range steps[:len(steps)-1] {
		var inner map[string]json.RawMessage
		if json.Unmarshal(doc[s], &inner) != nil {
			return 0
		}
		doc = inner
	}
	var items []json.RawMessage
	if json.Unmarshal(doc[steps[len(steps)-1]], &items) != nil {
		return 0
	}
	return len(items)
}

// checkTarget checks --to before a download is sent: a directory is USAGE, an existing file
// needs confirmation (--yes off a terminal).
func (o *opCmd) checkTarget(rc *runctx.Context) error {
	st, err := os.Stat(o.to)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		e := clierr.New(clierr.IO, "Could not check "+o.to+".")
		e.Fix = "Check that the directory exists and is readable, or pass another --" + flagTo + "."
		return e
	case st.IsDir():
		return usage("--"+flagTo+" names a directory: "+o.to+".", "Pass the path of the file to write, for example --"+flagTo+" "+o.to+"/download.bin.")
	}
	ok, err := interact.Confirm(rc, "Replace "+o.to+"?")
	if err != nil {
		return err
	}
	if !ok {
		return clierr.New(clierr.Cancelled, "Not confirmed; "+o.to+" was left as it was.")
	}
	return nil
}

// save writes a download to --to and returns {path, bytes}. With --dry-run the request was
// sent (it only reads) but nothing is written.
func (o *opCmd) save(rc *runctx.Context, resp transport.Response, warnings []string) (output.Result, error) {
	rec := output.NewRecord(fieldPath,
		output.Field{Name: fieldPath, Value: o.to},
		output.Field{Name: fieldBytes, Value: len(resp.Body)},
	)
	res := output.Object(rec)
	res.Warnings = warnings
	if rc.Options.DryRun {
		res.DryRun = true
		res.Outcome = fmt.Sprintf("Would save %d bytes to %s; nothing written.", len(resp.Body), o.to)
		res.Warnings = append(res.Warnings, "--dry-run: the request was sent, but "+o.to+" was not written.")
		return res, nil
	}
	if err := os.WriteFile(o.to, resp.Body, 0o644); err != nil {
		e := clierr.New(clierr.IO, "Could not write "+o.to+".")
		e.Fix = "Check that the directory exists and is writable, or pass another --" + flagTo + "."
		return output.Result{}, e
	}
	res.Outcome = fmt.Sprintf("Saved %d bytes to %s.", len(resp.Body), o.to)
	return res, nil
}

// plural is "1 <one>" or "<n> <many>".
func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
