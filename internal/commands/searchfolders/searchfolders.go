// Package searchfolders is the `cld search_folders <expression>...` command: the folder search,
// POST /v1_1/<cloud>/folders/search (the operation search-folders-post; the Python SDK's
// SearchFolders, which is Search with the endpoint "folders"), with the old CLI's flags
// (cloudinary_cli/core/search.py, search_folders) and the behaviour and output rules of
// `cld search`.
//
// It runs internal/commands/search's engine with its own Target: the flags are search's except
// -t and -u (the old search_folders had neither), so -f/--with_field, --return-field (old -fi),
// -s/--sort_by, -a/--aggregate, -n/--max_results (default 10), -c/--next_cursor,
// -A/--auto_paginate, -F/--force, --filter_fields (old -ff), --csv, --save (old --json FILE) and
// -d/--doc, each long flag with "_" and "-". One page by default with a next action; -q, -0 and
// --ndjson follow every page; -A asks first unless -F or --yes (USAGE naming --yes off a
// terminal); a repeated cursor stops; --csv and --save ask before replacing a file.
//
// Each result is a folder record: path (the ID), name, created_at, external_id, then any -f
// field.
//
// Arguments: the expression words, joined with spaces (min 0, no max); none lists every folder.
package searchfolders

import (
	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/search"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// Use is the command's usage line.
const Use = "search_folders [expression]..."

// Short is the command's one-line summary.
const Short = "Search folders with a search expression; one page, or every page with -A."

// MinArgs is the fewest positional arguments: none (an empty expression matches every folder).
const MinArgs = 0

// DocURL is what -d returns, the old CLI's documentation address for this command.
const DocURL = "https://cloudinary.com/documentation/admin_api#search_folders"

// EventPage is the progress event after each page fetched by -A: pages, folders.
const EventPage = "search_folders.page"

// The folder record's field names, in declared order. path is the ID.
const (
	FieldPath       = "path"
	FieldName       = "name"
	FieldCreatedAt  = "created_at"
	FieldExternalID = "external_id"
)

// Fields returns the declared field names, in order: path, name, created_at, external_id.
func Fields() []string { return []string{FieldPath, FieldName, FieldCreatedAt, FieldExternalID} }

// DefaultFields returns the columns of the default table, in order; any -f field follows
// them. --fields shows the others, --json all.
func DefaultFields() []string { return []string{FieldPath, FieldCreatedAt} }

// Examples returns example command lines for help, as a new slice.
func Examples() []string {
	return []string{
		"cld search_folders name:archive",
		"cld search_folders path:products -s created_at desc -n 50",
		"cld search_folders -A -F --csv folders.csv",
	}
}

// OldShortFlags maps the old CLI's multi-letter short flags to the long flags the integration
// layer rewrites them to before parsing (the same as search's).
func OldShortFlags() map[string]string { return search.OldShortFlags() }

// OldTwoValueFlags maps the old two-value flags (-s/--sort_by FIELD DIR) to the long flag they
// become (the same as search's).
func OldTwoValueFlags() map[string]string { return search.OldTwoValueFlags() }

// Target is the folder search for search's engine.
var Target = search.Target{
	Command:  "search_folders",
	Segments: []string{"folders", "search"},
	ListKey:  "folders",
	IDField:  FieldPath,
	One:      "folder",
	Many:     "folders",
	Event:    EventPage,
	DocURL:   DocURL,
	DocName:  "Search Folders API",
	Record:   Record,
}

// Record is one folder result: the declared fields, nil when absent, then the -f fields.
func Record(m map[string]any, withFields []string) output.Record {
	names := Fields()
	fields := make([]output.Field, len(names))
	for i, n := range names {
		fields[i] = output.Field{Name: n, Value: m[n]}
	}
	return search.AddWithFields(output.NewRecord(FieldPath, fields...), m, withFields)
}

// Options are the command's own flags: search's, run against folders.
type Options struct {
	search.Options
}

// BindFlags adds the command's flags to fs, bound to o.
func BindFlags(fs *pflag.FlagSet, o *Options) {
	t := Target
	search.BindFlagsFor(fs, &o.Options, &t)
}

// Run searches folders and returns the results. It never writes to a stream; --csv and --save
// write files only. --dry-run is as for cld search (search.Options.Run).
func (o *Options) Run(rc *runctx.Context, args []string) (output.Result, error) {
	if o.Target == nil {
		t := Target
		o.Target = &t
	}
	return o.Options.Run(rc, args)
}
