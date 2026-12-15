// Package search is the `cld search <expression>...` command: the Search API,
// POST /v1_1/<cloud>/resources/search.
//
// The command exists in the old Python CLI (cloudinary_cli/core/search.py), so its flags keep
// their old meanings and short forms: -f/--with_field, -fi (now --return-field), -s/--sort_by,
// -a/--aggregate, -n/--max_results (default 10), -c/--next_cursor, -A/--auto_paginate,
// -F/--force, -ff/--filter_fields, -t/--ttl, -u/--url, -d/--doc and --csv. Every long flag is
// accepted with "_" and with "-". Three differences, each forced by a new global flag:
//
//   - The old -fi/--fields (fields the service returns) is --return-field here: --fields is the
//     global output-field selection, which has nearly the same visible effect. -fi is rewritten to
//     --return-field before parsing (OldShortFlags), as is -ff to --filter_fields.
//   - The old --json FILE (save the results) is --save FILE: --json is the global output flag.
//   - The old -s/--sort_by took two values (FIELD DIR). pflag takes one: --sort_by FIELD:DIR, or
//     FIELD (descending). The integration pre-pass joins the old two-token form (OldTwoValueFlags).
//
// The old hidden -sq/--search-query (print the query, do not search) is kept, hidden: it returns
// the request body the search would send as the data and sends nothing. -sq is rewritten before
// parsing (OldShortFlags), so it is not read as -s q. A --json followed by a FILE.json is refused
// by the integration pre-pass: --json takes no file here.
//
// Without -A one page is returned: a list of asset records, with url and any -f fields
// added; the outcome says how many matched, and a next action repeats the command with
// --next_cursor when there is more. With -q, -0 or --ndjson every page is followed through
// Result.Next. -A fetches every page into one list, as the old CLI did, asking first (the
// question gives the count) unless -F or --yes; off a terminal without either it is USAGE naming
// --yes. With -a the result is the service's JSON document (resources and aggregations), since
// aggregation counts are not asset records.
//
// -u returns {url}: the signed search URL, built as the Python SDK's Search.to_url() builds it,
// with no network call. -d returns {url}: the Search API documentation, opened in a browser only
// in an interactive run.
//
// --csv and --save also write the results to files; replacing an existing file asks first
// (--yes off a terminal); --dry-run writes nothing.
//
// The same engine searches folders for `cld search_folders` (internal/commands/searchfolders):
// BindFlagsFor with a Target naming the endpoint, the answer's list key and the record.
//
// Arguments: the expression words, joined with spaces (min 0, no max); none searches everything.
package search

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/cldurl"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/interact"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/shellword"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// Use is the command's usage line.
const Use = "search [expression]..."

// Short is the command's one-line summary.
const Short = "Search assets with a search expression; one page, or every page with -A."

// Long is the command's help text: the search index lag.
const Long = "The Search API reads an index: search results can take a few seconds to include recent changes.\n" +
	"A new or changed asset shows in the results late, and a deleted one keeps showing for a while.\n" +
	"cld get and cld ls read the Admin API, not the search index: use them to check your own\n" +
	"writes. cld clone and upload_dir's duplicate check also search. sync bridges the delay\n" +
	"only for files it uploaded from the same machine in the last 15 minutes, through its record\n" +
	"in the user cache directory."

// MinArgs is the fewest positional arguments: none (an empty expression matches everything).
const MinArgs = 0

// Defaults and limits, as in the old CLI.
const (
	DefaultMaxResults = 10
	MaxMaxResults     = 500
	// AutoPageSize is the page size of -A, and of -q when -n is not given.
	AutoPageSize = 500
	// MaxPages bounds -A.
	MaxPages   = 10000
	DefaultTTL = 300
	// DocURL is what -d returns.
	DocURL = "https://cloudinary.com/documentation/search_api"
)

// EventPage is the progress event after each page fetched by -A: pages, assets.
const EventPage = "search.page"

// FieldURL is the field -u and -d return, also added to each asset record (the search result's
// http delivery URL).
const FieldURL = "url"

// Examples returns example command lines for help, as a new slice.
func Examples() []string {
	return []string{
		"cld search tags:sale AND format:jpg",
		"cld search cat -s created_at desc -f tags -n 50",
		"cld search asset_folder=products -q",
		"cld search resource_type:image -A -F --csv results.csv",
		"cld search tags:hero -u -t 600",
	}
}

// Fields returns the declared field names, in order: the asset record's, then url. The list of
// records has all of them (plus any -f field); -u and -d return an object with url only.
func Fields() []string { return append(assets.Fields(), FieldURL) }

// DefaultFields returns the columns of the default table, in order; any -f field follows
// them. --fields shows the others, --json all.
func DefaultFields() []string {
	return []string{assets.FieldPublicID, assets.FieldResourceType, assets.FieldFormat, assets.FieldBytes, assets.FieldCreatedAt}
}

// OldShortFlags maps the old CLI's multi-letter short flags, which pflag cannot declare, to the
// long flags the integration layer rewrites them to before parsing.
func OldShortFlags() map[string]string {
	return map[string]string{"-fi": "--return-field", "-ff": "--filter_fields", "-sq": "--search-query"}
}

// OldTwoValueFlags maps the flags that took two values in the old CLI (-s/--sort_by FIELD DIR) to
// the long flag they become. The integration pre-pass rewrites "<flag> FIELD DIR", where DIR is
// asc or desc in any case, to "--sort_by FIELD:DIR". When the token after FIELD is not a
// direction, or FIELD already holds ":", the flag is left with its one value.
func OldTwoValueFlags() map[string]string {
	return map[string]string{"-s": "--sort_by", "--sort_by": "--sort_by", "--sort-by": "--sort_by"}
}

// Target is what a search runs against and how its results become records. The zero Options
// searches assets (POST resources/search); `cld search_folders` (internal/commands/searchfolders)
// runs the same engine against folders/search with its own Target, so both share one behaviour.
type Target struct {
	// Command is the command's name in next actions: "search".
	Command string
	// Segments are the API path after /v1_1/<cloud>: resources, search.
	Segments []string
	// ListKey is the answer's key holding the results: resources.
	ListKey string
	// IDField is each result's ID: public_id.
	IDField string
	// One and Many name a result in outcomes and progress: asset, assets.
	One, Many string
	// Event is the progress event after each page of -A: search.page.
	Event string
	// DocURL is what -d returns, and DocName names it in help and the outcome.
	DocURL, DocName string
	// SearchURL adds -u and -t (the signed search URL); only assets have one.
	SearchURL bool
	// DeliveryURLs reports that the records carry delivery URLs, so an unclaimed cloud is warned
	// about.
	DeliveryURLs bool
	// Record builds one result's record when --filter_fields is not given; withFields are the -f
	// names, split and trimmed.
	Record func(item map[string]any, withFields []string) output.Record
}

// assetsTarget is cld search's own target.
var assetsTarget = Target{
	Command: "search", Segments: []string{"resources", "search"}, ListKey: "resources",
	IDField: assets.IDField, One: "asset", Many: "assets", Event: EventPage,
	DocURL: DocURL, DocName: "Search API", SearchURL: true, DeliveryURLs: true,
	Record: assetRecord,
}

// target is o's Target: its own, or assets'.
func (o *Options) target() *Target {
	if o.Target != nil {
		return o.Target
	}
	return &assetsTarget
}

// Options are the command's own flags.
type Options struct {
	// Target, when set, is what the search runs against (search_folders); nil searches assets.
	Target *Target

	// WithField is -f, --with_field: more attributes to return; repeatable, comma-separated.
	WithField []string
	// ReturnField is --return-field (old -fi, --fields): only these attributes are returned.
	ReturnField []string
	// SortBy is -s, --sort_by: FIELD:asc, FIELD:desc or FIELD (descending); repeatable.
	SortBy []string
	// Aggregate is -a, --aggregate: attributes to count; repeatable.
	Aggregate []string
	// MaxResults is -n, --max_results: results per page, 1 to 500 (default 10).
	MaxResults int
	// MaxResultsSet reports whether -n was given.
	MaxResultsSet bool
	// NextCursor is -c, --next_cursor: continue a search from this cursor.
	NextCursor string
	// AutoPaginate is -A, --auto_paginate: fetch every page.
	AutoPaginate bool
	// Force is -F, --force: do not ask before -A fetches every page.
	Force bool
	// FilterFields is --filter_fields (old -ff): keep only these attributes (and -f's).
	FilterFields []string
	// TTL is -t, --ttl: the search URL's time to live in seconds (default 300).
	TTL int
	// URL is -u, --url: return the signed search URL instead of searching.
	URL bool
	// Doc is -d, --doc: return (and, on a terminal, open) the Search API documentation.
	Doc bool
	// CSV is --csv: also save the results to this CSV file (".csv" is added when missing).
	CSV string
	// Save is --save: also save the results to this JSON file.
	Save string
	// SearchQuery is the hidden --search-query (old -sq): return the request body the search
	// would send instead of searching.
	SearchQuery bool
}

// listValue is a repeatable string flag shared by its two spellings: each use appends.
type listValue struct{ p *[]string }

func (v listValue) String() string     { return strings.Join(*v.p, ",") }
func (v listValue) Set(s string) error { *v.p = append(*v.p, s); return nil }
func (v listValue) Type() string       { return "strings" }

// BindFlags adds the command's flags to fs, bound to o. Each long flag has a "-" spelling
// (shown in help, whose schema allows only "-") and an "_" spelling (hidden), the old CLI's.
func BindFlags(fs *pflag.FlagSet, o *Options) {
	BindFlagsFor(fs, o, nil)
}

// BindFlagsFor is BindFlags for the search of t (nil for assets), and sets o.Target to t: -t and
// -u are added only when t.SearchURL, and -d's help names t.DocName.
func BindFlagsFor(fs *pflag.FlagSet, o *Options, t *Target) {
	o.Target = t
	tg := o.target()
	// shown is the help spelling of name, alt the other one ("" when name has neither).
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
	list := func(p *[]string, name, short, usage string) {
		v := listValue{p}
		shown, alt := spell(name)
		fs.VarP(v, shown, short, usage)
		hiddenAlt(alt, func(n string) { fs.Var(v, n, usage) })
	}
	str := func(p *string, name, short, usage string) {
		shown, alt := spell(name)
		fs.StringVarP(p, shown, short, "", usage)
		hiddenAlt(alt, func(n string) { fs.StringVar(p, n, "", usage) })
	}
	boolean := func(p *bool, name, short, usage string) {
		shown, alt := spell(name)
		fs.BoolVarP(p, shown, short, false, usage)
		hiddenAlt(alt, func(n string) { fs.BoolVar(p, n, false, usage) })
	}
	integer := func(v *assets.SetInt, name, short, usage string) {
		shown, alt := spell(name)
		fs.VarP(v, shown, short, usage)
		hiddenAlt(alt, func(n string) { fs.Var(v, n, usage) })
	}
	list(&o.WithField, "with_field", "f", "Also return this `attribute`, such as tags or context; repeat or separate with commas")
	list(&o.ReturnField, "return-field", "", "Return only this `attribute` (with a few defaults); repeatable (old -fi, --fields)")
	list(&o.SortBy, "sort_by", "s", "Sort by `field:asc` or field:desc (desc when no direction); repeatable")
	list(&o.Aggregate, "aggregate", "a", "Count results by this `attribute` (format, bytes:small_-500000...); repeatable")
	o.MaxResults = DefaultMaxResults
	integer(&assets.SetInt{P: &o.MaxResults, Given: &o.MaxResultsSet}, "max_results", "n", "Results per page, 1 to 500")
	str(&o.NextCursor, "next_cursor", "c", "Continue a search from this `cursor`")
	boolean(&o.AutoPaginate, "auto_paginate", "A", "Fetch every page (asks first unless -F or --yes)")
	boolean(&o.Force, "force", "F", "With -A, fetch every page without asking")
	list(&o.FilterFields, "filter_fields", "", "Keep only this `attribute` in each result (and -f's); repeatable (old -ff)")
	o.TTL = DefaultTTL
	if tg.SearchURL {
		integer(&assets.SetInt{P: &o.TTL}, "ttl", "t", "With -u, the URL's time to live in seconds")
		boolean(&o.URL, "url", "u", "Return the signed search URL instead of searching (no request)")
	}
	boolean(&o.Doc, "doc", "d", "Return the "+tg.DocName+" documentation address (opened on a terminal)")
	fs.StringVar(&o.CSV, "csv", "", "Also save the results to this CSV `file`")
	fs.StringVar(&o.Save, "save", "", "Also save the results to this JSON `file` (the old --json FILE)")
	// Hidden, as in the old CLI (-sq, --search-query); -sq is rewritten to it before parsing.
	for _, name := range []string{"search-query", "search_query"} {
		fs.BoolVar(&o.SearchQuery, name, false, "Return the search request's query instead of searching (old -sq)")
		_ = fs.MarkHidden(name)
	}
}

// Run searches and returns the results. It never writes to a stream; --csv and --save write
// files only. A search only reads: with --dry-run it sends nothing (runctx.ReadOnlyDryRun),
// unless --csv or --save would write a file, when the dry run searches and skips the files.
func (o *Options) Run(rc *runctx.Context, args []string) (output.Result, error) {
	if err := o.check(); err != nil {
		return output.Result{}, err
	}
	if o.SearchQuery && (rc.Options.IDs || rc.Options.Null || rc.Options.FieldsSet) {
		// The query is one JSON document with no IDs or records to pick from.
		return output.Result{}, assets.UsageError("--search-query (-sq) prints the query as one JSON document, so -q, -0 and --fields have nothing to select.",
			"Drop -q, -0 and --fields, or add --jq to pick part of the query.")
	}
	if o.Doc {
		return o.doc(rc), nil
	}
	q, err := o.query(args, rc)
	if err != nil {
		return output.Result{}, err
	}
	if o.SearchQuery {
		// The old CLI printed search.as_dict() and stopped: the query is the data.
		res := output.RawJSON([]byte(pyJSON(q, false)), "", "")
		res.Outcome = "The search query; nothing was sent."
		return res, nil
	}
	if !o.URL && o.CSV == "" && o.Save == "" {
		// Only a search, no file to write: a dry run has nothing to preview.
		if res, ok := rc.ReadOnlyDryRun(); ok {
			return res, nil
		}
	}
	creds, err := rc.Credentials()
	if err != nil {
		return output.Result{}, err
	}
	if o.URL {
		return o.searchURL(creds, q)
	}
	files, declined, err := o.files(rc)
	if err != nil {
		return output.Result{}, err
	}
	if declined != "" {
		res := output.List()
		res.Outcome = "Nothing searched; " + declined + " was left as it was."
		return res, nil
	}
	cl, err := rc.Client()
	if err != nil {
		return output.Result{}, err
	}
	t := o.target()
	path, err := assets.Path(creds.CloudName, t.Segments...)
	if err != nil {
		return output.Result{}, err
	}
	s := &searcher{rc: rc, cl: cl, path: path, q: q, o: o, t: t, args: args}
	first, err := s.fetch(o.NextCursor)
	if err != nil {
		return output.Result{}, err
	}
	var warnings []string
	all := first
	if o.AutoPaginate && first.cursor != "" {
		if all, warnings, err = s.every(first); err != nil {
			return output.Result{}, err
		}
	}
	res, err := s.result(all, !o.AutoPaginate, 0)
	if err != nil {
		return output.Result{}, err
	}
	res.Warnings = append(warnings, res.Warnings...)
	if rc.Options.JQSet {
		if w := o.jqUnaskedWarning(rc.Options.JQ); w != "" {
			res.Warnings = append(res.Warnings, w)
		}
	}
	if err := files.write(rc, all.resources(o.keep())); err != nil {
		return output.Result{}, err
	}
	res.Outcome += files.note(rc.Options.DryRun)
	return res, nil
}

// check validates the flags before anything is read or sent.
func (o *Options) check() error {
	if o.MaxResults == 0 && !o.MaxResultsSet {
		o.MaxResults = DefaultMaxResults
	}
	if o.MaxResults < 1 || o.MaxResults > MaxMaxResults {
		return assets.UsageError(fmt.Sprintf("-n %d is out of range.", o.MaxResults), "Pass -n from 1 to 500.")
	}
	if o.target().SearchURL && o.TTL < 1 {
		return assets.UsageError(fmt.Sprintf("--ttl %d is not a positive number of seconds.", o.TTL), "Pass --ttl 300 or another number of seconds.")
	}
	switch {
	case o.URL && o.Doc:
		return assets.UsageError("-u and -d cannot be combined.", "Pass -u for the search URL or -d for the documentation.")
	case o.SearchQuery && (o.URL || o.Doc):
		return assets.UsageError("--search-query (-sq) cannot be combined with -u or -d.", "Pass one of -sq, -u and -d.")
	case o.SearchQuery && (o.CSV != "" || o.Save != ""):
		return assets.UsageError("--search-query (-sq) makes no search, so --csv and --save have nothing to write.",
			"Drop --csv and --save, or drop -sq to search.")
	case (o.URL || o.Doc) && (o.AutoPaginate || o.CSV != "" || o.Save != ""):
		return assets.UsageError("-u and -d make no search, so -A, --csv and --save do nothing with them.",
			"Drop -A, --csv and --save, or drop -u and -d to search.")
	case o.CSV != "" && o.Save != "" && csvName(o.CSV) == o.Save:
		return assets.UsageError("--csv and --save name the same file.", "Pass a different file to each.")
	}
	for _, s := range o.SortBy {
		if field, _ := sortPair(s); strings.TrimSpace(field) == "" {
			return assets.UsageError(fmt.Sprintf("--sort-by %q names no field.", s), "Pass --sort-by field:asc or field:desc, for example -s created_at:desc.")
		}
	}
	return nil
}

// sortPair splits "field:dir" when dir is asc or desc (any case), else the value is the field
// and the direction is desc, as the SDK's sort_by does without one.
func sortPair(s string) (string, string) {
	if i := strings.LastIndexByte(s, ':'); i >= 0 {
		switch strings.ToLower(s[i+1:]) {
		case "asc", "desc":
			return s[:i], s[i+1:]
		}
	}
	return s, "desc"
}

// splitList is normalize_list_params: each value split on commas.
func splitList(values []string) []string {
	var out []string
	for _, v := range values {
		out = append(out, strings.Split(v, ",")...)
	}
	return out
}

// unique is the SDK's unique(collection, key): one element per key, at the place of its first
// occurrence, holding the value of its last.
func unique(items []any, key func(any) string) []any {
	pos := map[string]int{}
	var out []any
	for _, it := range items {
		k := key(it)
		if i, ok := pos[k]; ok {
			out[i] = it
			continue
		}
		pos[k] = len(out)
		out = append(out, it)
	}
	return out
}

// query builds the search query as the old CLI does: expression, then with_field, fields,
// sort_by, aggregate, next_cursor and max_results, each list made unique as the SDK's as_dict
// does. -A and (with -q, -0 or --ndjson and no -n) streaming use 500 results per page.
func (o *Options) query(args []string, rc *runctx.Context) (object, error) {
	q := object{{"expression", strings.Join(args, " ")}}
	strKey := func(v any) string { return fmt.Sprint(v) }
	if len(o.WithField) > 0 {
		q = append(q, kv{"with_field", unique(anyList(splitList(o.WithField)), strKey)})
	}
	if len(o.ReturnField) > 0 {
		q = append(q, kv{"fields", unique(anyList(splitList(o.ReturnField)), strKey)})
	}
	if len(o.SortBy) > 0 {
		var sorts []any
		for _, s := range o.SortBy {
			f, d := sortPair(s)
			sorts = append(sorts, object{{f, d}})
		}
		q = append(q, kv{"sort_by", unique(sorts, func(v any) string { return v.(object)[0].key })})
	}
	if len(o.Aggregate) > 0 {
		var aggs []any
		for _, a := range o.Aggregate {
			v, err := parseAggregate(a)
			if err != nil {
				return nil, err
			}
			aggs = append(aggs, v)
		}
		q = append(q, kv{"aggregate", unique(aggs, aggregateKey)})
	}
	if o.NextCursor != "" {
		q = append(q, kv{"next_cursor", o.NextCursor})
	}
	size := o.MaxResults
	streaming := rc.Options.IDs || rc.Options.Null || rc.Options.NDJSON
	if o.AutoPaginate || (streaming && !o.MaxResultsSet && !o.URL) {
		size = AutoPageSize
	}
	return append(q, kv{"max_results", size}), nil
}

// aggregateKey is the SDK's unique key for an aggregate: its type when it is an object with one.
func aggregateKey(v any) string {
	switch x := v.(type) {
	case object:
		for _, e := range x {
			if e.key == "type" {
				return "\x00" + fmt.Sprint(e.value)
			}
		}
	case map[string]any:
		if t, ok := x["type"]; ok {
			return "\x00" + fmt.Sprint(t)
		}
	}
	return fmt.Sprint(v)
}

func anyList(s []string) []any {
	out := make([]any, len(s))
	for i, v := range s {
		out[i] = v
	}
	return out
}

// without returns q without key.
func (q object) without(key string) object {
	out := make(object, 0, len(q))
	for _, e := range q {
		if e.key != key {
			out = append(out, e)
		}
	}
	return out
}

// with returns q with key set to value (replaced in place, or added last).
func (q object) with(key string, value any) object {
	out := slices.Clone(q)
	for i := range out {
		if out[i].key == key {
			out[i].value = value
			return out
		}
	}
	return append(out, kv{key, value})
}

// searchURL is the SDK's Search.to_url(): the query without next_cursor as sorted compact JSON
// (ensure_ascii), base64url-encoded with padding, signed with SHA-256 over ttl + query + secret,
// under the distribution prefix the SDK's configuration gives. Like the SDK, it is http:// unless
// the credentials set secure. No request is made.
func (o *Options) searchURL(creds config.Credentials, q object) (output.Result, error) {
	if creds.SignIn != "" {
		return output.Result{}, config.NeedsSecret(creds, "Signing a search URL", "drop -u")
	}
	if creds.APISecret == "" {
		e := clierr.New(clierr.AuthMissing, "Signing a search URL needs the API secret, and the credentials have none.")
		e.Fix = "Set CLOUDINARY_URL to cloudinary://<key>:<secret>@<cloud>, or drop -u."
		return output.Result{}, e
	}
	cfg := assets.DeliveryConfig(creds)
	if _, ok := creds.Options["secure"]; !ok {
		cfg.Secure = nil // the SDK's default: unset, so http
	}
	prefix, err := cldurl.DistributionPrefix(cfg)
	if err != nil {
		return output.Result{}, err
	}
	u := BuildURL(prefix, creds.APISecret, o.TTL, q)
	res := output.Object(output.NewRecord(FieldURL, output.Field{Name: FieldURL, Value: u}))
	res.IDDefault = true // the old CLI printed the bare URL: URL=$(cld search ... -u)
	res.Outcome = fmt.Sprintf("Built the search URL; it is valid for %d seconds after first use. No request was made.", o.TTL)
	return res, nil
}

// BuildURL is the search URL for query q under prefix: Search.to_url(ttl) of the Python SDK.
func BuildURL(prefix, secret string, ttl int, q object) string {
	var cursor string
	for _, e := range q {
		if e.key == "next_cursor" {
			cursor, _ = e.value.(string)
		}
	}
	b64 := base64.URLEncoding.EncodeToString([]byte(pyJSON(q.without("next_cursor"), true)))
	sum := sha256.Sum256([]byte(strconv.Itoa(ttl) + b64 + secret))
	u := fmt.Sprintf("%s/search/%s/%d/%s", prefix, hex.EncodeToString(sum[:]), ttl, b64)
	if cursor != "" {
		u += "/" + cursor
	}
	return u
}

// doc is -d: the documentation address, opened in a browser on a terminal. The browser is
// opened only through rc.OpenURL, which main sets; with none (every test) nothing is opened.
func (o *Options) doc(rc *runctx.Context) output.Result {
	t := o.target()
	res := output.Object(output.NewRecord(FieldURL, output.Field{Name: FieldURL, Value: t.DocURL}))
	res.IDDefault = true // printed bare, like -u
	res.Outcome = "The " + t.DocName + " documentation is at " + t.DocURL + "."
	if interact.Interactive(rc) && rc.OpenURL != nil {
		if err := rc.OpenURL(t.DocURL); err != nil {
			res.Warnings = append(res.Warnings, "Could not open a browser: "+err.Error())
		}
	}
	return res
}

// keep is the old CLI's fields_to_keep: --filter_fields and -f, when --filter_fields is given.
func (o *Options) keep() []string {
	if len(o.FilterFields) == 0 {
		return nil
	}
	var out []string
	for _, f := range append(splitList(o.FilterFields), splitList(o.WithField)...) {
		if f = strings.TrimSpace(f); f != "" && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

// page is one search answer.
type page struct {
	doc    map[string]any // the whole answer, numbers kept exact
	list   []map[string]any
	cursor string
	total  any // total_count, nil when absent
}

// resources returns the page's items, each limited to keep when it is not empty (whitelist_keys).
func (p page) resources(keep []string) []map[string]any {
	if len(keep) == 0 {
		return p.list
	}
	out := make([]map[string]any, len(p.list))
	for i, r := range p.list {
		m := map[string]any{}
		for _, k := range keep {
			if v, ok := r[k]; ok {
				m[k] = v
			}
		}
		out[i] = m
	}
	return out
}

// searcher runs one search, page after page.
type searcher struct {
	rc   *runctx.Context
	cl   *transport.Client
	path string
	q    object
	o    *Options
	t    *Target
	args []string
}

// fetch gets the page at cursor ("" for the first, or the query's own).
func (s *searcher) fetch(cursor string) (page, error) {
	q := s.q
	if cursor != "" {
		q = q.with("next_cursor", cursor)
	}
	resp, err := s.cl.Do(s.rc.Context(), transport.Request{
		Method:     http.MethodPost,
		Path:       s.path,
		JSONBody:   []byte(pyJSON(q, false)),
		Encoding:   transport.EncodingJSON,
		Auth:       transport.AuthBasic,
		Idempotent: true,
	})
	if err != nil {
		return page{}, err
	}
	m, err := assets.Decode(resp.Body)
	if err != nil {
		return page{}, err
	}
	p := page{doc: m, total: m["total_count"]}
	p.cursor, _ = m["next_cursor"].(string)
	list, err := assets.ListField(m, s.t.ListKey)
	if err != nil {
		return page{}, err
	}
	p.list = make([]map[string]any, 0, len(list))
	for _, it := range list {
		obj, _ := it.(map[string]any)
		if obj == nil {
			obj = map[string]any{}
		}
		p.list = append(p.list, obj)
	}
	return p, nil
}

// every follows first's cursor to the last page (-A), after asking unless -F or --yes, and
// returns one page holding every result. Declining keeps the first page, with a warning.
func (s *searcher) every(first page) (page, []string, error) {
	if !s.o.Force {
		calls := "more"
		if n, err := strconv.Atoi(fmt.Sprint(first.total)); err == nil {
			calls = fmt.Sprintf("about %d more", max(1, (n-len(first.list)+AutoPageSize-1)/AutoPageSize))
		}
		ok, err := interact.Confirm(s.rc, fmt.Sprintf("%v results in all; fetching every page takes %s Admin API calls. Continue?",
			orUnknown(first.total), calls))
		var e *clierr.Error
		if errors.As(err, &e) && e.Code == clierr.Usage {
			e.Fix = "Pass --yes (or -F) to fetch every page, or drop -A to get one page."
			return page{}, nil, e
		}
		if err != nil {
			return page{}, nil, err
		}
		if !ok {
			return first, []string{"Stopped after the first page, as asked; continue with the next action, or run again with -F."}, nil
		}
	}
	all := first
	all.list = slices.Clone(first.list)
	t := s.t
	cursor := first.cursor
	for pages := 1; cursor != ""; pages++ {
		if pages >= MaxPages {
			all.cursor = cursor
			return all, []string{fmt.Sprintf("Stopped after %d pages; continue with the next action.", MaxPages)}, nil
		}
		next, err := s.fetch(cursor)
		if err != nil {
			return page{}, nil, err
		}
		if next.cursor == cursor {
			return page{}, nil, assets.RepeatedCursor()
		}
		all.list = append(all.list, next.list...)
		cursor = next.cursor
		s.rc.Progress(t.Event, output.Field{Name: "pages", Value: pages + 1}, output.Field{Name: t.Many, Value: len(all.list)})
	}
	all.cursor = ""
	return all, nil, nil
}

func orUnknown(v any) any {
	if v == nil {
		return "Unknown"
	}
	return v
}

// result turns p into the command's result. follow sets Result.Next in the streaming modes.
// before is how many results the pages before p showed in this run: the runner reports the
// last page's outcome after following Next, so the count shown is the run's total.
func (s *searcher) result(p page, follow bool, before int) (output.Result, error) {
	keep := s.o.keep()
	var res output.Result
	if len(s.o.Aggregate) > 0 {
		doc := make(map[string]any, len(p.doc))
		for k, v := range p.doc {
			doc[k] = v
		}
		list := p.resources(keep)
		items := make([]any, len(list))
		for i, r := range list {
			items[i] = r
		}
		doc[s.t.ListKey] = items
		if p.cursor == "" {
			delete(doc, "next_cursor")
		} else {
			doc["next_cursor"] = p.cursor
		}
		body, err := json.Marshal(doc)
		if err != nil {
			return output.Result{}, clierr.New(clierr.Internal, "could not encode the search answer")
		}
		res = output.RawJSON(body, s.t.ListKey, s.t.IDField)
	} else {
		records := make([]output.Record, len(p.list))
		with := s.o.recordFields(p.list, s.rc.Options.Fields)
		for i, r := range p.resources(keep) {
			records[i] = s.record(r, keep, with)
		}
		res = output.List(records...)
	}
	n := before + len(p.list)
	if p.total != nil {
		total := fmt.Sprint(p.total)
		found := total + " " + s.t.Many
		if total == "1" {
			found = "1 " + s.t.One
		}
		res.Outcome = fmt.Sprintf("Found %s; showing %d.", found, n)
	} else {
		res.Outcome = fmt.Sprintf("Showing %s.", assets.Plural(n, s.t.One, s.t.Many))
	}
	if p.cursor != "" {
		// No next action when a word of the command cannot be written safely (shellword).
		if next, ok := s.nextCommand(p.cursor); ok {
			res.NextActions = []output.NextAction{{
				Command: next, Kind: output.ActionRun,
				Description: "Get the next page; -q lists every page of IDs, -A fetches every page.",
			}}
		}
		streaming := s.rc.Options.IDs || s.rc.Options.Null || s.rc.Options.NDJSON
		if follow && streaming {
			cursor := p.cursor
			res.Next = func() (output.Result, error) {
				next, err := s.fetch(cursor)
				if err != nil {
					return output.Result{}, err
				}
				if next.cursor == cursor {
					return output.Result{}, assets.RepeatedCursor()
				}
				return s.result(next, true, n)
			}
		}
	}
	return res, nil
}

// record is one result as the target's record (for assets: the asset record with url and the
// -f fields), or, with --filter_fields, with exactly the kept fields.
func (s *searcher) record(r map[string]any, keep, with []string) output.Record {
	if len(keep) > 0 {
		fields := make([]output.Field, len(keep))
		for i, k := range keep {
			fields[i] = output.Field{Name: k, Value: r[k]}
		}
		return output.NewRecord(s.t.IDField, fields...)
	}
	return s.t.Record(r, with)
}

// withFieldNames are the asset attributes the Search API returns only when the search asks for
// them with with_field (-f); without it they are absent from every result.
var withFieldNames = []string{"tags", "context", "metadata", "image_metadata", "image_analysis",
	"quality_analysis", "accessibility_analysis"}

// WithFieldNames returns the attributes the Search API returns only when asked with -f, as a new
// slice.
func WithFieldNames() []string { return slices.Clone(withFieldNames) }

// searchesAssets reports whether this run searches assets and returns their records: not
// search_folders, -u, -d or --search-query.
func (o *Options) searchesAssets() bool {
	return o.Target == nil && !o.URL && !o.Doc && !o.SearchQuery
}

// RequestSelected adds to -f each name of selected (the --fields names) that is an attribute the
// Search API returns only when asked (WithFieldNames) and that the search does not already ask
// for, so --fields tags returns tags instead of being refused. It changes nothing for
// search_folders, -u, -d and --search-query, or for a name base (the records' fields) has.
func (o *Options) RequestSelected(selected, base []string) {
	if !o.searchesAssets() {
		return
	}
	asked := o.askedFields()
	for _, f := range selected {
		f = strings.TrimSpace(f)
		if slices.Contains(withFieldNames, f) && !slices.Contains(base, f) && !slices.Contains(asked, f) {
			o.WithField = append(o.WithField, f)
			asked = append(asked, f)
		}
	}
}

// askedFields is every -f and --return-field name, split and trimmed: the attributes the
// search asks the service for by name.
func (o *Options) askedFields() []string {
	var out []string
	for _, f := range append(splitList(o.WithField), splitList(o.ReturnField)...) {
		if f = strings.TrimSpace(f); f != "" && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

// recordFields are the names each record of a page (list) adds after the target's own fields,
// the same for every record (null where a record lacks the value): each -f name, then each
// --return-field name that selected (the --fields names) names or that at least one record of
// the page has. A --return-field name no record has and --fields does not name adds no key: it
// may be one the service does not know. Pages are decided one at a time (a page streamed with
// -q, -0 or --ndjson cannot see the next one); a name --fields names is on every page.
func (o *Options) recordFields(list []map[string]any, selected []string) []string {
	var out []string
	for _, f := range splitList(o.WithField) {
		if f = strings.TrimSpace(f); f != "" && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	for _, f := range splitList(o.ReturnField) {
		if f = strings.TrimSpace(f); f != "" && !slices.Contains(out, f) {
			has := slices.Contains(selected, f) || slices.ContainsFunc(list, func(r map[string]any) bool {
				_, ok := r[f]
				return ok
			})
			if has {
				out = append(out, f)
			}
		}
	}
	return out
}

// jqUnaskedWarning is the warning for a --jq expression that reads an attribute the search did
// not ask for (WithFieldNames, not in -f or --return-field): the service leaves it out, so it
// reads null. The check is textual (jqReadKeys); "" when there is none.
func (o *Options) jqUnaskedWarning(expr string) string {
	if !o.searchesAssets() || strings.TrimSpace(expr) == "" {
		return ""
	}
	asked := o.askedFields()
	reads := jqReadKeys(expr)
	var missing []string
	for _, f := range withFieldNames {
		if !slices.Contains(asked, f) && reads[f] {
			missing = append(missing, f)
		}
	}
	if len(missing) == 0 {
		return ""
	}
	flags := make([]string, len(missing))
	for i, f := range missing {
		flags[i] = "-f " + f
	}
	return fmt.Sprintf("--jq reads %s, which the search returns only when asked, so it is null here: add %s.",
		strings.Join(missing, ", "), strings.Join(flags, " "))
}

// jqReadKeys returns the object keys expr reads, as far as its text shows, preferring to miss a
// read over reporting one that is not there:
//
//   - .name, the "." not after a letter, digit, _ or $ (so .image_metadata is not .metadata and
//     .a.name is a nested key, not counted) and the name not going on;
//   - ."name", and ["name"] right after ".", "]" or ")" (.["name"], .[]["name"]), not an array
//     literal;
//   - nothing in a comment (# to the end of the line) or inside a string literal (regexes are
//     strings), interpolations included;
//   - nothing inside del(...), and not a key being assigned (.name = , |= , += and the like):
//     deleting or writing a key does not read it.
//
// It is one pass over expr, and allocates only for the result and the nesting of parentheses.
func jqReadKeys(expr string) map[string]bool {
	out := map[string]bool{}
	var parens []bool // for each open parenthesis: whether it opened del(
	delDepth := 0
	var last, beforeBracket byte // the last code byte that is not a space; the one before the last "["
	for i := 0; i < len(expr); {
		c := expr[i]
		switch {
		case c == '#':
			for i < len(expr) && expr[i] != '\n' {
				i++
			}
			continue
		case c == '"':
			end, plain, content := jqStringEnd(expr, i)
			next := jqSkipSpace(expr, end)
			isKey := last == '.' || (last == '[' && next < len(expr) && expr[next] == ']' &&
				(beforeBracket == '.' || beforeBracket == ']' || beforeBracket == ')'))
			after := next
			if last == '[' && next < len(expr) {
				after = jqSkipSpace(expr, next+1) // past the "]"
			}
			if plain && isKey && delDepth == 0 && !jqAssigns(expr, after) {
				out[content] = true
			}
			last, i = '"', end
			continue
		case c == '(':
			k := i // "del" may be followed by spaces before "("
			for k > 0 && (expr[k-1] == ' ' || expr[k-1] == '\t' || expr[k-1] == '\n' || expr[k-1] == '\r') {
				k--
			}
			isDel := k >= 3 && expr[k-3:k] == "del" && (k == 3 || !jqIdent(expr[k-4]))
			parens = append(parens, isDel)
			if isDel {
				delDepth++
			}
		case c == ')':
			if n := len(parens); n > 0 {
				if parens[n-1] {
					delDepth--
				}
				parens = parens[:n-1]
			}
		case c == '.' && (i == 0 || !jqIdent(expr[i-1])) && delDepth == 0:
			j := i + 1
			for j < len(expr) && jqIdent(expr[j]) && expr[j] != '$' {
				j++
			}
			if j > i+1 && !jqAssigns(expr, jqSkipSpace(expr, j)) {
				out[expr[i+1:j]] = true
			}
		case c == '[':
			beforeBracket = last
		}
		if c != ' ' && c != '\t' && c != '\n' && c != '\r' {
			last = c
		}
		i++
	}
	return out
}

// jqIdent reports whether b can be part of a jq name or variable.
func jqIdent(b byte) bool {
	return b == '_' || b == '$' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// jqSkipSpace returns the index of the first byte at or after i that is not white space.
func jqSkipSpace(expr string, i int) int {
	for i < len(expr) && (expr[i] == ' ' || expr[i] == '\t' || expr[i] == '\n' || expr[i] == '\r') {
		i++
	}
	return i
}

// jqAssigns reports whether an assignment operator starts at expr[i]: =, |=, +=, -=, *=, /=,
// %= or //=, but not == (a comparison).
func jqAssigns(expr string, i int) bool {
	rest := expr[i:]
	switch {
	case strings.HasPrefix(rest, "=="):
		return false
	case strings.HasPrefix(rest, "="), strings.HasPrefix(rest, "//="):
		return true
	case len(rest) >= 2 && rest[1] == '=' && strings.IndexByte("|+-*/%", rest[0]) >= 0:
		return true
	}
	return false
}

// jqStringEnd returns the index just past the string literal that starts at expr[start] (a
// '"'), whether it is plain (no escape or interpolation, so content is its text), and content.
// An interpolation \(...) is skipped as code, its own strings included; an unterminated string
// runs to the end.
func jqStringEnd(expr string, start int) (end int, plain bool, content string) {
	plain = true
	i := start + 1
	for i < len(expr) {
		switch expr[i] {
		case '"':
			if plain {
				content = expr[start+1 : i]
			}
			return i + 1, plain, content
		case '\\':
			plain = false
			if i+1 < len(expr) && expr[i+1] == '(' {
				depth := 0
				for i++; i < len(expr); i++ {
					switch expr[i] {
					case '(':
						depth++
					case ')':
						depth--
					case '"':
						i, _, _ = jqStringEnd(expr, i)
						i--
					}
					if depth == 0 {
						break
					}
				}
				i++ // past the interpolation's ")"
				continue
			}
			i += 2 // past an escape such as \" or \\
			continue
		}
		i++
	}
	return len(expr), false, ""
}

// RunFields returns the field names --fields may name in this run: base (the command's
// declared fields), then each -f, --return-field and --filter_fields name not among them, in
// order. A field the search was asked to return reaches the output, so --fields can select it.
func (o *Options) RunFields(base []string) []string {
	out := slices.Clone(base)
	for _, f := range append(o.askedFields(), splitList(o.FilterFields)...) {
		if f = strings.TrimSpace(f); f != "" && !strings.Contains(f, ",") && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

// RunDefaults returns the columns of this run's default table: defaults, then each -f name not
// among them, so a field asked for with -f shows, whether the record declares it (display_name,
// asset_id) or not (tags, context, metadata).
func (o *Options) RunDefaults(defaults []string) []string {
	out := slices.Clone(defaults)
	for _, f := range splitList(o.WithField) {
		if f = strings.TrimSpace(f); f != "" && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

// assetRecord is one asset result: the asset record, url, then the -f fields not already there.
func assetRecord(r map[string]any, withFields []string) output.Record {
	rec := assets.Record(r)
	rec.Fields = append(rec.Fields, output.Field{Name: FieldURL, Value: r[FieldURL]})
	return AddWithFields(rec, r, withFields)
}

// AddWithFields appends to rec each of withFields that rec does not already have, with its value
// in r (nil when absent), in order: the -f fields a search record carries.
func AddWithFields(rec output.Record, r map[string]any, withFields []string) output.Record {
	for _, f := range withFields {
		if _, ok := rec.Get(f); !ok {
			rec.Fields = append(rec.Fields, output.Field{Name: f, Value: r[f]})
		}
	}
	return rec
}

// nextCommand repeats the search with --next-cursor cursor, in the spellings help shows, every word
// shell-quoted.
//
// It is written for the run's platform; false when a word cannot be written safely there
// (shellword).
func (s *searcher) nextCommand(cursor string) (string, bool) {
	words := append([]string{"cld", s.t.Command}, s.args...)
	o := s.o
	for _, v := range o.WithField {
		words = append(words, "--with-field", v)
	}
	for _, v := range o.ReturnField {
		words = append(words, "--return-field", v)
	}
	for _, v := range o.SortBy {
		words = append(words, "--sort-by", v)
	}
	for _, v := range o.Aggregate {
		words = append(words, "--aggregate", v)
	}
	for _, v := range o.FilterFields {
		words = append(words, "--filter-fields", v)
	}
	if o.MaxResultsSet {
		words = append(words, "--max-results", strconv.Itoa(o.MaxResults))
	}
	return shellword.Line(s.rc.GOOSName(), append(words, "--next-cursor", cursor)...)
}

// outFiles are the --csv and --save files, resolved and confirmed before the search.
type outFiles struct {
	csv, save string
	keep      []string
}

// files resolves --csv (adding ".csv" when missing, as the old CLI did) and --save, and asks
// before replacing an existing file. declined names a file the user chose not to replace.
func (o *Options) files(rc *runctx.Context) (f outFiles, declined string, err error) {
	f = outFiles{keep: o.keep()}
	if o.CSV != "" {
		f.csv = csvName(o.CSV)
	}
	f.save = o.Save
	for _, p := range []string{f.csv, f.save} {
		if p == "" {
			continue
		}
		info, err := os.Stat(p)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case err == nil && info.IsDir():
			return f, "", assets.UsageError(p+" is a directory.", "Pass a file name.")
		}
		ok, err := interact.Confirm(rc, "Replace "+p+"?")
		if err != nil {
			return f, "", err
		}
		if !ok {
			return f, p, nil
		}
	}
	return f, "", nil
}

func csvName(name string) string {
	if !strings.HasSuffix(strings.ToLower(name), ".csv") {
		return name + ".csv"
	}
	return name
}

// write saves list to the files; in a dry run it writes nothing.
func (f outFiles) write(rc *runctx.Context, list []map[string]any) error {
	if rc.Options.DryRun {
		return nil
	}
	if f.save != "" {
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		items := list
		if items == nil {
			items = []map[string]any{}
		}
		if err := enc.Encode(items); err != nil {
			return clierr.New(clierr.Internal, "could not encode the results")
		}
		if err := writeFile(f.save, b.Bytes()); err != nil {
			return err
		}
	}
	if f.csv != "" {
		data, err := csvData(list, f.keep)
		if err != nil {
			return err
		}
		if err := writeFile(f.csv, data); err != nil {
			return err
		}
	}
	return nil
}

// note is the outcome's addition naming the files.
func (f outFiles) note(dryRun bool) string {
	var names []string
	for _, p := range []string{f.save, f.csv} {
		if p != "" {
			names = append(names, p)
		}
	}
	if len(names) == 0 {
		return ""
	}
	if dryRun {
		return " Would save to " + strings.Join(names, " and ") + "."
	}
	return " Saved to " + strings.Join(names, " and ") + "."
}

// csvData is the old CLI's write_json_list_to_csv: a header of keep, or of every key in the
// order first seen, then one row per result. A string is written as is, a number as the service
// wrote it, true and false as Python writes them (True, False), null as empty, and a list or
// object as compact JSON. Lines end with CRLF, as Python's csv module writes them.
func csvData(list []map[string]any, keep []string) ([]byte, error) {
	cols := keep
	if len(cols) == 0 {
		seen := map[string]bool{}
		for _, r := range list {
			keys := make([]string, 0, len(r))
			for k := range r {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			for _, k := range keys {
				if !seen[k] {
					seen[k] = true
					cols = append(cols, k)
				}
			}
		}
	}
	var b bytes.Buffer
	w := csv.NewWriter(&b)
	w.UseCRLF = true
	if err := w.Write(cols); err != nil {
		return nil, err
	}
	for _, r := range list {
		row := make([]string, len(cols))
		for i, c := range cols {
			row[i] = csvValue(r[c])
		}
		if err := w.Write(row); err != nil {
			return nil, err
		}
	}
	w.Flush()
	return b.Bytes(), w.Error()
}

func csvValue(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return string(x)
	case bool:
		if x {
			return "True"
		}
		return "False"
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if enc.Encode(v) != nil {
		return fmt.Sprint(v)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// writeFile writes data to a temporary file next to p and renames it into place.
func writeFile(p string, data []byte) error {
	dir := filepath.Dir(p)
	fail := func() error {
		e := clierr.New(clierr.IO, "Could not write "+p+".")
		e.Fix = "Check that " + dir + " exists and is writable, then run the same command."
		return e
	}
	tmp, err := os.CreateTemp(dir, ".cld-search-*")
	if err != nil {
		return fail()
	}
	name := tmp.Name()
	_, err = tmp.Write(data)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(name, 0o644)
	}
	if err == nil {
		err = os.Rename(name, p)
	}
	if err != nil {
		_ = os.Remove(name)
		return fail()
	}
	return nil
}
