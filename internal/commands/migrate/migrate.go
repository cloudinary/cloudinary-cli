// Package migrate is the `cld migrate <upload_mapping> <file>` command: it has Cloudinary fetch
// and store a list of external files through an auto-upload mapping.
//
// The command exists in the old Python CLI (cloudinary_cli/modules/migrate.py), so its flags keep
// their old meanings: -d/--delimiter (the separator between URLs, a newline by default; the
// two-character escapes \n, \t and \r\n are read as the characters) and -v/--verbose (the old CLI
// logged each URL; here each URL's progress event also names the URL and its status).
//
// It does what the old command was written to do; the old code fails as written (it passes the
// tuple cloudinary_url returns to requests.head):
//
//  1. GET /v1_1/<cloud>/upload_mappings?folder=<upload_mapping> (the operation
//     list-upload-mappings, which with folder returns that one mapping) gives the mapping's
//     folder and template. An unknown mapping is NOT_FOUND naming the listing command.
//  2. The file is read and split on the delimiter; each item is trimmed and empty ones dropped.
//     With the default newline the file is read line by line; another delimiter reads it whole,
//     up to MaxFileSize.
//  3. Each URL that starts with the template on a path-segment boundary (mapURL) becomes the
//     delivery URL cldurl builds for the public ID <folder>/<the rest of the URL after the
//     template>. A matching URL whose rest has a query string or fragment, a "." or ".." or empty
//     segment, or nothing at all is a failed item (USAGE) and is not requested (image, upload, as the old
//     code's cloudinary_url with no options), requested with a plain HEAD and no credentials. A
//     2xx means Cloudinary fetched and stored the asset. The requests run on 10 workers (the old
//     CLI ran them one by one and had no -w); outcomes keep the file's order.
//
// Each URL's outcome: id (the URL as listed), ok, error, action (fetched; skipped for a URL that
// does not start with the template, a failed item with code USAGE, as the old CLI also made the
// run fail; would fetch in a dry run) and status (the HTTP status of the HEAD, also on a failed
// one). A failed item makes the run PARTIAL; a rate limit stops it (Result.Stop), listing the
// URLs not sent; Ctrl-C ends it as CANCELLED. A dry run looks the mapping up and sends no
// delivery request. A missing or unreadable file is IO.
//
// Arguments: the upload mapping's folder and the file of URLs (exactly 2).
package migrate

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/cldurl"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// Use is the command's usage line.
const Use = "migrate <upload_mapping> <file>"

// Short is the command's one-line summary.
const Short = "Have Cloudinary fetch a file of URLs through an auto-upload mapping."

// Long is the command's help text.
const Long = "Each URL in the file that starts with the mapping's template is requested through its\n" +
	"delivery URL, so Cloudinary fetches and stores it in the mapping's folder. URLs that do not\n" +
	"start with the template are reported as skipped."

// MinArgs and MaxArgs: the mapping and the file.
const (
	MinArgs = 2
	MaxArgs = 2
)

// Defaults.
const (
	DefaultDelimiter = "\n"
	// Workers is how many URLs are requested at once.
	Workers = 10
)

// The values of the action field, the item fields and the progress events.
const (
	ActionFetched    = "fetched"
	ActionSkipped    = "skipped"
	ActionWouldFetch = "would fetch"
	FieldAction      = "action"
	FieldStatus      = "status"
	EventItem        = "migrate.item"
	EventCancelled   = "migrate.cancelled"
)

// Fields returns the declared field names of each item, in order: id, ok, error, action, status.
func Fields() []string { return append(output.BatchFields(), FieldAction, FieldStatus) }

// Examples returns example command lines for help, as a new slice.
func Examples() []string {
	return []string{
		"cld migrate legacy urls.txt",
		"cld migrate legacy urls.csv -d ,",
		"cld migrate legacy urls.txt --dry-run",
	}
}

// OldShortFlags maps the old CLI's multi-letter short flags to long flags: migrate has none.
func OldShortFlags() map[string]string { return map[string]string{} }

// OldTwoValueFlags maps the old CLI's two-value flags to their long flag: migrate has none.
func OldTwoValueFlags() map[string]string { return map[string]string{} }

// Options are the command's own flags.
type Options struct {
	// Delimiter is -d, --delimiter: the separator between URLs (a newline by default).
	Delimiter string
	// DelimiterSet reports whether -d was given; an empty -d not given is the default newline.
	DelimiterSet bool
	// Verbose is -v, --verbose: each URL's progress event names the URL and its status.
	Verbose bool
}

// BindFlags adds the command's flags to fs, bound to o.
func BindFlags(fs *pflag.FlagSet, o *Options) {
	fs.StringVarP(&o.Delimiter, "delimiter", "d", DefaultDelimiter, "The `separator` between URLs; \\n, \\t and \\r\\n are read as those characters")
	assets.NoteGiven(fs, "delimiter", &o.DelimiterSet)
	fs.BoolVarP(&o.Verbose, "verbose", "v", false, "Name each URL and its status in the progress events")
}

// mapping is an upload mapping: its folder and template.
type mapping struct {
	folder, template string
}

// entry is one URL of the file.
type entry struct {
	source   string // as listed
	delivery string // the delivery URL; "" when skipped
	problem  string // why a URL that matches the template cannot be mapped (a failed item)
}

// Run migrates the URLs in args[1] through the mapping args[0] and returns one outcome per URL.
// It never writes to a stream: progress goes through rc.Progress.
func (o *Options) Run(rc *runctx.Context, args []string) (output.Result, error) {
	if len(args) != 2 || strings.TrimSpace(args[0]) == "" || args[1] == "" {
		return output.Result{}, assets.UsageError("migrate needs an upload mapping and a file of URLs.",
			"Pass the mapping's folder and the file, for example: cld migrate legacy urls.txt")
	}
	d := o.Delimiter
	if d == "" && !o.DelimiterSet {
		d = DefaultDelimiter
	}
	delim, err := delimiter(d)
	if err != nil {
		return output.Result{}, err
	}
	urls, err := readURLs(args[1], delim)
	if err != nil {
		return output.Result{}, err
	}
	creds, err := rc.Credentials()
	if err != nil {
		return output.Result{}, err
	}
	cl, err := rc.Client()
	if err != nil {
		return output.Result{}, err
	}
	m, err := lookup(rc, cl, creds.CloudName, args[0])
	if err != nil {
		return output.Result{}, err
	}
	if len(urls) == 0 {
		res := output.Batch()
		res.Outcome = "No URLs in " + args[1] + "; nothing to migrate."
		return res, nil
	}
	cfg := assets.DeliveryConfig(creds)
	entries := make([]entry, len(urls))
	var todo []int // indexes of the URLs to request
	for i, u := range urls {
		entries[i].source = u
		pid, problem, ok := mapURL(m, u)
		if !ok {
			continue
		}
		if problem != "" {
			entries[i].problem = problem
			continue
		}
		d, err := cldurl.BuildSimple(cfg, pid, cldurl.Simple{})
		if err != nil {
			return output.Result{}, err
		}
		entries[i].delivery = d
		todo = append(todo, i)
	}

	results := make(map[int]assets.Work[int], len(todo))
	started := make(map[int]bool, len(todo))
	var stopErr error
	if !rc.Options.DryRun && len(todo) > 0 {
		ctx := rc.Context()
		var mu sync.Mutex
		done := 0
		work, st, serr := assets.RunPool(ctx, Workers, todo, func(ctx context.Context, _ int, i int) (int, error) {
			f, err := cl.Head(ctx, entries[i].delivery)
			status := f.Status
			var e *clierr.Error
			if errors.As(err, &e) && e.HTTPStatus > 0 {
				status = e.HTTPStatus
			}
			mu.Lock()
			done++
			fields := []output.Field{{Name: "done", Value: done}, {Name: "total", Value: len(todo)}}
			if o.Verbose {
				fields = append(fields, output.Field{Name: "url", Value: entries[i].source}, output.Field{Name: "status", Value: status})
			}
			rc.Progress(EventItem, fields...)
			mu.Unlock()
			return f.Status, err
		}, rateLimited)
		if assets.Interrupted(ctx, serr) {
			n := 0
			for k, s := range st {
				if s && work[k].Err == nil {
					n++
				}
			}
			return output.Result{}, assets.Cancelled(rc, EventCancelled, n, len(todo))
		}
		for k, i := range todo {
			results[i], started[i] = work[k], st[k]
		}
		stopErr = serr
	}

	items := make([]output.ItemOutcome, len(entries))
	for i, e := range entries {
		items[i] = o.item(rc, e, results[i], started[i], stopErr, m.template)
	}
	res := output.Batch(items...)
	res.DryRun = rc.Options.DryRun
	if e, ok := assets.Stop(stopErr); ok {
		res.Stop = e
	}
	res.Outcome = outcome(items, args[0], rc.Options.DryRun)
	if !rc.Options.DryRun && output.AnyRetryable(items) {
		res.Tips = []string{"Run the same command again to retry; a URL already fetched is fetched again only if it changed."}
	}
	return res, nil
}

// item is one URL's outcome.
func (o *Options) item(rc *runctx.Context, e entry, w assets.Work[int], started bool, stopErr error, template string) output.ItemOutcome {
	switch {
	case e.problem != "":
		return output.ItemOutcome{ID: e.source, Fields: fields(nil, nil), Error: &output.ItemError{
			Code: string(clierr.Usage), Message: e.problem}}
	case e.delivery == "":
		return output.ItemOutcome{ID: e.source, Fields: fields(ActionSkipped, nil), Error: &output.ItemError{
			Code: string(clierr.Usage), Message: "This URL does not start with the mapping's template " + template + "."}}
	case rc.Options.DryRun:
		return output.ItemOutcome{ID: e.source, OK: true, Fields: fields(ActionWouldFetch, nil)}
	}
	out := assets.Outcomes([]string{e.source}, []assets.Work[int]{w}, []bool{started}, stopErr,
		func(_ int, status int) output.ItemOutcome {
			return output.ItemOutcome{OK: true, Fields: fields(ActionFetched, status)}
		}, func(int) []output.Field {
			var ce *clierr.Error
			if errors.As(w.Err, &ce) && ce.HTTPStatus > 0 {
				return fields(nil, ce.HTTPStatus)
			}
			return fields(nil, nil)
		})
	return out[0]
}

// rateLimited stops the run on a rate limit only: a 401 or 403 from a delivery URL is about the
// asset, not about the credentials, which the HEAD does not carry.
func rateLimited(err error) bool {
	var e *clierr.Error
	return errors.As(err, &e) && e.Code == clierr.RateLimited
}

// delimiter reads -d: \n, \t and \r\n written as two or four characters are those characters.
func delimiter(d string) (string, error) {
	switch d {
	case `\n`:
		return "\n", nil
	case `\t`:
		return "\t", nil
	case `\r\n`:
		return "\r\n", nil
	case "":
		return "", assets.UsageError("-d is empty.", `Pass a separator, such as -d , or -d '\t'; the default is a newline.`)
	}
	return d, nil
}

// MaxFileSize is the most readURLs reads at once for a delimiter other than a newline (64 MiB);
// a newline-separated file is read line by line, whatever its size.
const MaxFileSize = 64 << 20

// maxLine is the longest line a newline-separated file may have.
const maxLine = 1 << 20

// readURLs reads path and splits it on delim, each item trimmed, empty ones dropped. With the
// default newline it streams the file line by line ("\r\n" endings included); with another
// delimiter it reads the whole file, up to MaxFileSize, which is IO above that.
func readURLs(path, delim string) ([]string, error) {
	readErr := func(err error) error {
		e := clierr.New(clierr.IO, "Could not read "+path+".")
		if errors.Is(err, os.ErrNotExist) {
			e.Message = "The file " + path + " does not exist."
		}
		e.Fix = "Pass a readable file of URLs, one per line (or separated by -d)."
		return e
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, readErr(err)
	}
	defer func() { _ = f.Close() }()
	var out []string
	add := func(s string) {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	if delim == "\n" {
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64<<10), maxLine)
		for sc.Scan() {
			add(sc.Text())
		}
		if err := sc.Err(); err != nil {
			if errors.Is(err, bufio.ErrTooLong) {
				e := clierr.New(clierr.IO, fmt.Sprintf("%s has a line longer than %d bytes.", path, maxLine))
				e.Fix = "Pass a file of URLs, one per line."
				return nil, e
			}
			return nil, readErr(err)
		}
		return out, nil
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxFileSize+1))
	if err != nil {
		return nil, readErr(err)
	}
	if len(data) > MaxFileSize {
		e := clierr.New(clierr.IO, fmt.Sprintf("%s is larger than %d MiB, the most read at once with -d.", path, MaxFileSize>>20))
		e.Fix = "Split the file, or put one URL per line (the default -d), which is read line by line."
		return nil, e
	}
	for _, s := range strings.Split(string(data), delim) {
		add(s)
	}
	return out, nil
}

// mapURL maps one URL onto the mapping: ok is false when it does not start with the template
// on a path-segment boundary (a template without a trailing slash matches only when a "/" or
// the end follows it, so ".../img" does not take ".../imgX/q.jpg"). The public ID is the
// mapping's folder, then the rest of the URL after the template. problem, when set, says why a
// matching URL cannot be mapped: a query string or fragment (which a public ID cannot hold;
// the old CLI joined it into the ID as is), no file after the template, or a "." or ".." or
// empty segment in the rest.
func mapURL(m mapping, u string) (publicID, problem string, ok bool) {
	rest, ok := strings.CutPrefix(u, m.template)
	if !ok {
		return "", "", false
	}
	if !strings.HasSuffix(m.template, "/") {
		if rest != "" && !strings.HasPrefix(rest, "/") {
			return "", "", false // a longer path segment, not this one
		}
		rest = strings.TrimPrefix(rest, "/")
	}
	if strings.ContainsAny(rest, "?#") {
		return "", "This URL has a query string or fragment, which cannot be mapped to a public ID.", true
	}
	if rest == "" {
		return "", "This URL names no file after the mapping's template.", true
	}
	for _, seg := range strings.Split(rest, "/") {
		if seg == "" {
			return "", "This URL has an empty path segment (a doubled or trailing /) after the mapping's template.", true
		}
		if dotSegment(seg) {
			return "", "This URL has a \".\" or \"..\" segment after the mapping's template.", true
		}
	}
	return strings.TrimSuffix(m.folder, "/") + "/" + rest, "", true
}

// dotSegment reports whether seg is "." or "..", as given or once percent-decoded (%2e%2e,
// .%2E), or holds one between encoded slashes (a%2F..%2Fb): a server that decodes the path
// would read it as a step up.
func dotSegment(seg string) bool {
	parts := []string{seg}
	if decoded, err := url.PathUnescape(seg); err == nil {
		parts = append(parts, strings.Split(decoded, "/")...)
	}
	for _, p := range parts {
		if p == "." || p == ".." {
			return true
		}
	}
	return false
}

// lookup reads the upload mapping named folder.
func lookup(rc *runctx.Context, cl *transport.Client, cloud, folder string) (mapping, error) {
	path, err := assets.Path(cloud, "upload_mappings")
	if err != nil {
		return mapping{}, err
	}
	resp, err := cl.Do(rc.Context(), transport.Request{
		Method:     http.MethodGet,
		Path:       path,
		Query:      []transport.Pair{{Key: "folder", Value: folder}},
		Auth:       transport.AuthBasic,
		Idempotent: true,
	})
	var e *clierr.Error
	if errors.As(err, &e) && e.Code == clierr.NotFound {
		return mapping{}, unknownMapping(folder)
	}
	if err != nil {
		return mapping{}, err
	}
	m, err := assets.Decode(resp.Body)
	if err != nil {
		return mapping{}, err
	}
	found := mapping{folder: str(m["folder"]), template: str(m["template"])}
	if found.template == "" { // a listing rather than one mapping: find it there
		list, _ := m["mappings"].([]any)
		for _, it := range list {
			if mm, ok := it.(map[string]any); ok && str(mm["folder"]) == folder {
				found = mapping{folder: folder, template: str(mm["template"])}
			}
		}
	}
	if found.template == "" {
		return mapping{}, unknownMapping(folder)
	}
	if found.folder == "" {
		found.folder = folder
	}
	return found, nil
}

func unknownMapping(folder string) *clierr.Error {
	e := clierr.New(clierr.NotFound, "There is no upload mapping for the folder "+folder+".")
	e.Fix = "List the upload mappings with: cld api upload-mappings list-upload-mappings"
	return e
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

// fields is an item's extra fields: action and status (nil when there is none).
func fields(action, status any) []output.Field {
	return []output.Field{{Name: FieldAction, Value: action}, {Name: FieldStatus, Value: status}}
}

// outcome is the sentence for people: "Fetched 3 URLs through <mapping>." and, when any failed
// or were skipped, "Fetched 2 of 5 URLs through <mapping>; 1 skipped, 2 failed."
func outcome(items []output.ItemOutcome, name string, dryRun bool) string {
	skipped, nFailed := 0, 0
	for _, it := range items {
		switch {
		case it.OK:
		case len(it.Fields) > 0 && it.Fields[0].Value == ActionSkipped:
			skipped++
		default:
			nFailed++
		}
	}
	ok := len(items) - skipped - nFailed
	verb := "Fetched"
	if dryRun {
		verb = "Would fetch"
	}
	var s string
	if ok == len(items) {
		s = verb + " " + assets.Plural(ok, "URL", "URLs") + " through " + name
	} else {
		s = verb + " " + strconv.Itoa(ok) + " of " + assets.Plural(len(items), "URL", "URLs") + " through " + name
	}
	var tail []string
	if skipped > 0 {
		tail = append(tail, fmt.Sprintf("%d skipped", skipped))
	}
	if nFailed > 0 {
		tail = append(tail, fmt.Sprintf("%d failed", nFailed))
	}
	if len(tail) > 0 {
		s += "; " + strings.Join(tail, ", ")
	}
	return s + "."
}
