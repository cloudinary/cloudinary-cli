// Package ls is the `cld ls [folder]` command: one page of assets.
//
//   - With no argument: GET /v1_1/<cloud>/resources/<resource_type>[/<type>], with --prefix
//     (which needs a delivery type in the path, upload unless --type says otherwise), or
//     GET /v1_1/<cloud>/resources/<resource_type>/tags/<tag> with --tag.
//   - With a folder: GET /v1_1/<cloud>/resources/by_asset_folder?asset_folder=<folder>, every
//     resource type, the folder's own assets only (not its subfolders). A 404 (no such folder)
//     is an empty list. A 400 is passed on, with a fix pointing at --prefix <folder>/ for a
//     cloud in fixed folder mode. There is no automatic fallback to a prefix listing: the
//     fixed-folder answer could not be told apart from other errors without matching its text
//     (an earlier version fell back on any 400 or 404, which misled on dynamic-folder clouds).
//
// Observed against a dynamic-folder cloud (GET /config?settings=true answered
// settings.folder_mode "dynamic"): by_asset_folder answered {"resources", "total_count",
// "next_cursor"} with every resource type of the folder and next_cursor null; resources/image
// answered {"resources"} with next_cursor only when there is more; resources/image/tags/<tag>
// exists and answered {"resources": []} for an unused tag. The fixed-folder answer to
// by_asset_folder could not be checked (no such cloud at hand).
//
// One page by default (-n, 50). With -q, -0 or --ndjson every page is followed through
// Result.Next, 500 per page unless -n was given.
//
// Arguments: at most one, the folder (min 0, max 1).
package ls

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/shellword"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// Use is the command's usage line.
const Use = "ls [folder]"

// Short is the command's one-line summary.
const Short = "List assets: one page, or every page of IDs with -q."

// Long is the command's help text.
const Long = "Without a folder it lists images. List videos and audio with --resource-type video, and\n" +
	"other files (documents, CSV, ZIP...) with --resource-type raw: cld ls --resource-type raw\n" +
	"With a folder, lists that asset folder's own assets of every type; a folder that does not\n" +
	"exist lists none. On a cloud with fixed folders, list by public ID prefix instead:\n" +
	"cld ls --prefix <folder>/\n" +
	"Name tags in --fields to get each asset's tags too, for example --fields public_id,tags;\n" +
	"--fields all does not include them."

// MinArgs and MaxArgs bound the positional arguments: an optional folder.
const (
	MinArgs = 0
	MaxArgs = 1
)

// Limits and defaults.
const (
	DefaultMaxResults   = 50
	MaxMaxResults       = 500
	StreamPageSize      = 500
	DefaultResourceType = "image"
)

// Examples returns example command lines for help, as a new slice.
func Examples() []string {
	return []string{
		"cld ls",
		"cld ls products",
		"cld ls --resource-type video -n 10",
		"cld ls --resource-type raw --prefix docs/",
		"cld ls --fields public_id,tags",
		"cld ls --prefix products/ -q",
		"cld ls -t sale --json",
	}
}

// FieldTags is each asset's tags: asked for (tags=true) and added to the records only when
// --fields names it, so the default listing and --json are unchanged.
const FieldTags = "tags"

// Fields returns the asset record's field names, in order: every record's fields.
func Fields() []string { return assets.Fields() }

// SelectableFields returns the names --fields takes: the records' fields, then tags.
func SelectableFields() []string { return append(Fields(), FieldTags) }

// DefaultFields returns the columns of the default table, in order: the declared fields a
// listing is read by, narrow enough for a terminal. --fields shows the others, --json all.
func DefaultFields() []string {
	return []string{assets.FieldPublicID, assets.FieldFormat, assets.FieldBytes, assets.FieldCreatedAt, assets.FieldAssetFolder}
}

// Options are the command's own flags.
type Options struct {
	// ResourceType is --resource-type: image (the default), video or raw.
	ResourceType string
	// ResourceTypeSet reports whether --resource-type was given.
	ResourceTypeSet bool
	// Type is --type: the delivery type; "" lists every type.
	Type string
	// Prefix is --prefix: only public IDs that start with it.
	Prefix string
	// Tag is -t, --tag: only assets with this tag.
	Tag string
	// MaxResults is -n, --max-results: the page size, 1 to 500; 0 is the default (50).
	MaxResults int
	// MaxResultsSet reports whether -n was given.
	MaxResultsSet bool
	// NextCursor is --next-cursor: the page to start from.
	NextCursor string

	// fields is the run's --fields when it names tags: the next-page command repeats it, so
	// the next page has them too.
	fields []string
}

// BindFlags adds the command's flags to fs, bound to o.
func BindFlags(fs *pflag.FlagSet, o *Options) {
	fs.StringVar(&o.ResourceType, "resource-type", DefaultResourceType, "List assets of this `type`: image, video or raw")
	assets.NoteGiven(fs, "resource-type", &o.ResourceTypeSet)
	fs.StringVar(&o.Type, "type", "", "Only this delivery `type`: upload, private, authenticated...")
	fs.StringVar(&o.Prefix, "prefix", "", "Only public IDs that start with this `text`")
	fs.StringVarP(&o.Tag, "tag", "t", "", "Only assets with this `tag`")
	o.MaxResults = DefaultMaxResults
	fs.VarP(&assets.SetInt{P: &o.MaxResults, Given: &o.MaxResultsSet}, "max-results", "n",
		"Assets per page, 1 to 500")
	fs.StringVar(&o.NextCursor, "next-cursor", "", "Start at this page, from a previous listing's next action")
}

// query is one listing request, repeatable page after page.
type query struct {
	cloud    string
	path     string
	params   []transport.Pair // without max_results and next_cursor
	pageSize int
	folder   string // the folder argument
	tags     bool   // ask for each asset's tags (--fields tags)
}

// Run lists one page of assets as asset records. It only reads: with --dry-run it sends
// nothing (runctx.ReadOnlyDryRun). It never writes to a stream.
func (o *Options) Run(rc *runctx.Context, args []string) (output.Result, error) {
	if err := o.check(rc.GOOSName(), args); err != nil {
		return output.Result{}, err
	}
	if res, ok := rc.ReadOnlyDryRun(); ok {
		return res, nil
	}
	tags := rc.Options.FieldsSet && slices.ContainsFunc(rc.Options.Fields, func(f string) bool { return strings.TrimSpace(f) == FieldTags })
	o.fields = nil
	if tags {
		for _, f := range rc.Options.Fields {
			o.fields = append(o.fields, strings.TrimSpace(f))
		}
	}
	creds, err := rc.Credentials()
	if err != nil {
		return output.Result{}, err
	}
	cl, err := rc.Client()
	if err != nil {
		return output.Result{}, err
	}
	streaming := rc.Options.IDs || rc.Options.Null || rc.Options.NDJSON
	q, err := o.query(creds.CloudName, args, streaming && (rc.Options.IDs || rc.Options.Null))
	if err != nil {
		return output.Result{}, err
	}
	if tags {
		// Listed for listImages, listVideos and listRawFiles in the vendored spec; the folder
		// listing (by_asset_folder) and the tag listing (resources/<type>/tags/<tag>) returned
		// tags with it too.
		q.tags = true
		q.params = append(q.params, transport.Pair{Key: "tags", Value: true})
	}
	page, err := q.fetch(rc, cl, o.NextCursor)
	if q.folder != "" {
		page, err = folderAnswer(rc.GOOSName(), q.folder, page, err)
	}
	if err != nil {
		return output.Result{}, err
	}
	res := o.result(rc, cl, q, args, page, streaming, 0)
	return res, nil
}

// check validates the arguments and flags before any request.
func (o *Options) check(goos string, args []string) error {
	if len(args) > MaxArgs {
		return assets.UsageError("cld ls takes at most one folder.",
			"Pass one folder, or none to list by resource type; quote a folder name with spaces.")
	}
	if o.MaxResults == 0 && !o.MaxResultsSet {
		o.MaxResults = DefaultMaxResults
	}
	if o.MaxResults < 1 || o.MaxResults > MaxMaxResults {
		return assets.UsageError(fmt.Sprintf("-n %d is out of range.", o.MaxResults), "Pass -n from 1 to 500.")
	}
	rt := o.resourceType()
	if err := assets.CheckChoice("--resource-type", rt, ResourceTypes...); err != nil {
		return err
	}
	for _, f := range [][2]string{{"--type", o.Type}, {"--tag", o.Tag}} {
		if err := assets.CheckType(f[0], f[1]); err != nil {
			return err // it goes into the address
		}
	}
	if len(args) == 1 {
		folder := strings.Trim(args[0], "/")
		switch {
		case folder == "":
			return assets.UsageError("The folder name is empty.", "Pass a folder name, or none to list by resource type.")
		case o.Prefix != "" || o.Tag != "" || o.Type != "" || o.ResourceTypeSet:
			fix := "Pass either a folder or those flags, for example --prefix with the folder (" + shellword.NotShown + ")."
			if q, ok := shellword.Quote(goos, folder+"/"); ok {
				fix = "Pass either a folder or those flags, for example: cld ls --prefix " + q
			}
			return assets.UsageError(
				"A folder cannot be combined with --prefix, --tag, --type or --resource-type: it lists every asset in the folder.", fix)
		}
	}
	if o.Tag != "" && (o.Prefix != "" || o.Type != "") {
		return assets.UsageError("--tag cannot be combined with --prefix or --type.",
			"Pass --tag alone, or --prefix and --type without --tag.")
	}
	return nil
}

func (o *Options) resourceType() string {
	if o.ResourceType == "" {
		return DefaultResourceType
	}
	return o.ResourceType
}

// query builds the request for args and the flags. idsOnly selects the bigger page when every
// page of IDs is followed and -n was not given.
func (o *Options) query(cloud string, args []string, idsOnly bool) (query, error) {
	size := o.MaxResults
	if idsOnly && !o.MaxResultsSet {
		size = StreamPageSize
	}
	q := query{cloud: cloud, pageSize: size}
	rt := o.resourceType()
	var err error
	switch {
	case len(args) == 1:
		q.folder = strings.Trim(args[0], "/")
		q.path, err = assets.Path(cloud, "resources", "by_asset_folder")
		q.params = []transport.Pair{{Key: "asset_folder", Value: q.folder}}
	case o.Tag != "":
		q.path, err = assets.Path(cloud, "resources", rt, "tags", o.Tag)
	default:
		typ := o.Type
		if typ == "" && o.Prefix != "" {
			typ = "upload" // the API filters by prefix only within a delivery type
		}
		if typ != "" {
			q.path, err = assets.Path(cloud, "resources", rt, typ)
		} else {
			q.path, err = assets.Path(cloud, "resources", rt)
		}
		if o.Prefix != "" {
			q.params = []transport.Pair{{Key: "prefix", Value: o.Prefix}}
		}
	}
	return q, err
}

// folderAnswer reads by_asset_folder's answer for folder: a 404 (no such folder) is an empty
// page; a 400 is returned as it is, with a fix pointing at a prefix listing, which is how a
// cloud in fixed folder mode lists a folder. Anything else is returned unchanged.
func folderAnswer(goos, folder string, page assets.Page, err error) (assets.Page, error) {
	var e *clierr.Error
	if !errors.As(err, &e) {
		return page, err
	}
	switch e.HTTPStatus {
	case http.StatusNotFound:
		return assets.Page{}, nil
	case http.StatusBadRequest:
		withFix := *e
		withFix.Fix = "If this cloud uses fixed folders, list by prefix instead: cld ls with --prefix and the folder (" +
			shellword.NotShown + ")."
		if q, ok := shellword.Quote(goos, folder+"/"); ok {
			withFix.Fix = "If this cloud uses fixed folders, list by prefix instead: cld ls --prefix " + q
		}
		return assets.Page{}, &withFix
	}
	return page, err
}

// fetch gets the page at cursor ("" for the first).
func (q query) fetch(rc *runctx.Context, cl *transport.Client, cursor string) (assets.Page, error) {
	params := append([]transport.Pair{}, q.params...)
	params = append(params, transport.Pair{Key: "max_results", Value: q.pageSize})
	if cursor != "" {
		params = append(params, transport.Pair{Key: "next_cursor", Value: cursor})
	}
	resp, err := cl.Do(rc.Context(), transport.Request{
		Method:     http.MethodGet,
		Path:       q.path,
		Query:      params,
		Auth:       transport.AuthBasic,
		Idempotent: true,
	})
	if err != nil {
		return assets.Page{}, err
	}
	return assets.DecodePage(resp.Body)
}

// result turns page into the command's result: the records, the outcome, and, when there is
// more, a next action and (in the streaming modes) Next. before is how many assets the pages
// before this one listed in this run: the runner reports the last page's outcome after
// following Next, so the count is the run's total, not this page's.
func (o *Options) result(rc *runctx.Context, cl *transport.Client, q query, args []string, page assets.Page, streaming bool, before int) output.Result {
	records := page.Records()
	if q.tags {
		for i := range records {
			records[i].Fields = append(records[i].Fields, output.Field{Name: FieldTags, Value: page.Resources[i][FieldTags]})
		}
	}
	res := output.List(records...)
	n := before + len(page.Resources)
	switch {
	case n == 0 && page.NextCursor == "":
		// No outcome: the runner's "No results." says it, once.
	case page.NextCursor == "":
		res.Outcome = fmt.Sprintf("Listed %s.", count(n))
	default:
		res.Outcome = fmt.Sprintf("Listed %s; more are available.", count(n))
		// No next action when a word of the command cannot be written safely (shellword).
		if next, ok := o.nextCommand(rc.GOOSName(), args, page.NextCursor); ok {
			res.NextActions = []output.NextAction{{
				Command:     next,
				Kind:        output.ActionRun,
				Description: "Get the next page; -q lists every page of IDs.",
			}}
		}
		if streaming {
			cursor := page.NextCursor
			res.Next = func() (output.Result, error) {
				next, err := q.fetch(rc, cl, cursor)
				if err != nil {
					return output.Result{}, err
				}
				if next.NextCursor == cursor {
					return output.Result{}, assets.RepeatedCursor()
				}
				return o.result(rc, cl, q, args, next, streaming, n), nil
			}
		}
	}
	return res
}

// count is "1 asset" or "<n> assets".
func count(n int) string {
	return assets.Plural(n, "asset", "assets")
}

// nextCommand repeats the command with --next-cursor cursor, every word shell-quoted for goos;
// false when a word cannot be written safely there (shellword).
func (o *Options) nextCommand(goos string, args []string, cursor string) (string, bool) {
	words := []string{"cld", "ls"}
	if len(args) == 1 {
		words = append(words, args[0])
	}
	if o.ResourceTypeSet {
		words = append(words, "--resource-type", o.ResourceType)
	}
	if o.Type != "" {
		words = append(words, "--type", o.Type)
	}
	if o.Prefix != "" {
		words = append(words, "--prefix", o.Prefix)
	}
	if o.Tag != "" {
		words = append(words, "--tag", o.Tag)
	}
	if o.MaxResultsSet {
		words = append(words, "-n", strconv.Itoa(o.MaxResults))
	}
	if len(o.fields) > 0 {
		words = append(words, "--fields", strings.Join(o.fields, ","))
	}
	return shellword.Line(goos, append(words, "--next-cursor", cursor)...)
}

// ResourceTypes are the values --resource-type takes.
var ResourceTypes = []string{"image", "video", "raw"}
