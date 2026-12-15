// Package output holds the result types that commands return: records with
// ordered fields, and results of kind list, object, batch or raw. It never
// writes to a stream; the renderers build on these types.
package output

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// Field is one named value of a record.
type Field struct {
	// Name is the field's key.
	Name string
	// Value is the field's value; it must be JSON-serialisable.
	Value any
}

// Record is one item of a command's data: ordered named fields, one of which
// is the ID.
type Record struct {
	// Fields are the record's fields in declared order.
	Fields []Field
	// IDField is the name of the field that is the ID; "" means the record
	// has no ID.
	IDField string
}

// NewRecord returns a record whose ID is the field named idField ("" for no
// ID) and whose fields are fields, in the order given.
func NewRecord(idField string, fields ...Field) Record {
	return Record{Fields: fields, IDField: idField}
}

// Names returns the field names in declared order.
func (r Record) Names() []string {
	names := make([]string, len(r.Fields))
	for i, f := range r.Fields {
		names[i] = f.Name
	}
	return names
}

// Get returns the value of the first field named name, and whether there is
// one. Duplicate names are not validated.
func (r Record) Get(name string) (any, bool) {
	for _, f := range r.Fields {
		if f.Name == name {
			return f.Value, true
		}
	}
	return nil, false
}

// ID returns the ID field's value as text: a string as is, any other value
// through fmt.Sprint. It returns "" when the record has no ID field or the
// field is missing.
func (r Record) ID() string {
	if r.IDField == "" {
		return ""
	}
	v, ok := r.Get(r.IDField)
	if !ok {
		return ""
	}
	if s, isString := v.(string); isString {
		return s
	}
	return fmt.Sprint(v)
}

// MarshalJSON encodes the record as one compact JSON object with keys in
// declared field order and values not HTML-escaped. A value that cannot be
// marshalled returns the error.
func (r Record) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, f := range r.Fields {
		if i > 0 {
			buf.WriteByte(',')
		}
		if err := encodeCompact(&buf, f.Name); err != nil {
			return nil, err
		}
		buf.WriteByte(':')
		if err := encodeCompact(&buf, f.Value); err != nil {
			return nil, fmt.Errorf("field %q: %w", f.Name, err)
		}
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// encodeCompact appends v to buf as compact JSON without HTML escaping and
// without the encoder's trailing newline.
func encodeCompact(buf *bytes.Buffer, v any) error {
	var tmp bytes.Buffer
	enc := json.NewEncoder(&tmp)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return err
	}
	buf.Write(bytes.TrimSuffix(tmp.Bytes(), []byte("\n")))
	return nil
}

// Kind is the shape of a result's data.
type Kind int

const (
	// KindList is zero or more records.
	KindList Kind = iota
	// KindObject is a single record.
	KindObject
	// KindBatch is a list of item outcomes.
	KindBatch
	// KindRaw is a JSON document, such as a server's response body, printed
	// unchanged (see RawJSON).
	KindRaw
)

// String returns "list", "object", "batch" or "raw", or "Kind(n)" for an
// unknown value.
func (k Kind) String() string {
	switch k {
	case KindList:
		return "list"
	case KindObject:
		return "object"
	case KindBatch:
		return "batch"
	case KindRaw:
		return "raw"
	default:
		return fmt.Sprintf("Kind(%d)", int(k))
	}
}

// NextAction is a suggested follow-up command.
type NextAction struct {
	// Command is the command line.
	Command string
	// Kind is ActionRun, ActionTemplate or ActionHuman.
	Kind string
	// Description is an optional one-sentence description.
	Description string
}

// Next action kinds.
const (
	// ActionRun is a command runnable as is.
	ActionRun = "run"
	// ActionTemplate is a command with placeholders to fill in.
	ActionTemplate = "template"
	// ActionHuman is a step for a person.
	ActionHuman = "human"
)

// ItemError is a failed batch item's error. Only Code and Message are item data (the error
// field on stdout); Fix and HTTPStatus feed the run summary and are never rendered on stdout.
type ItemError struct {
	// Code is a stable error code.
	Code string
	// Message says what went wrong, in one sentence.
	Message string
	// Fix says what to do about this item; "" when the builder had none.
	Fix string
	// HTTPStatus is the service's HTTP status for this item, 0 when there was none.
	HTTPStatus int
	// NotAttempted marks an item a stopped batch never sent: the summary counts these instead
	// of listing each one.
	NotAttempted bool
}

// Retryable reports whether running the same command again may succeed for this item as it is:
// a network failure, a timeout, a rate limit, an interruption, an API failure that is not a
// 4xx (a 5xx, or no HTTP status), or a 4xx expected to clear (transientStatus). Any other 4xx
// (validation, not found, refused), a conflict, a usage or local file problem is likely to fail
// again the same way.
func (e *ItemError) Retryable() bool {
	if e == nil {
		return false
	}
	if transientStatus[e.HTTPStatus] {
		return true
	}
	switch clierr.Code(e.Code) {
	case clierr.Network, clierr.Timeout, clierr.RateLimited, clierr.Cancelled:
		return true
	case clierr.API:
		return e.HTTPStatus == 0 || e.HTTPStatus >= 500
	}
	return false
}

// transientStatus are the 4xx statuses a retry may clear: 408 Request Timeout, 423 Locked,
// 425 Too Early and 499 (a client or proxy closed the request).
var transientStatus = map[int]bool{408: true, 423: true, 425: true, 499: true}

// AnyRetryable reports whether any failed item of items is Retryable: a "run it again" tip is
// given only then.
func AnyRetryable(items []ItemOutcome) bool {
	for _, it := range items {
		if !it.OK && it.Error.Retryable() {
			return true
		}
	}
	return false
}

// ItemOutcome is one item of a batch result.
type ItemOutcome struct {
	// ID identifies the item.
	ID string
	// OK reports whether the item succeeded.
	OK bool
	// Error is set for failed items.
	Error *ItemError
	// Fields are extra fields of the item's record, appended after id, ok and error in this
	// order (see BatchRecords). nil adds none, so the batch renders exactly as before.
	Fields []Field
}

// Result is what a command returns on success.
type Result struct {
	// Kind says which payload field holds the data.
	Kind Kind
	// Records is the data of a KindList result.
	Records []Record
	// Object is the data of a KindObject result.
	Object Record
	// Items is the data of a KindBatch result.
	Items []ItemOutcome
	// Raw is the data of a KindRaw result: a JSON document, kept byte for
	// byte. Empty means no data (an HTTP 204, for example).
	Raw []byte
	// ListKey, for a KindRaw result, is the key of the top-level object whose
	// array holds the items for --ndjson, -q, -0 and --fields, or a dotted path
	// to an array in nested objects ("data.principals"); "" means the
	// document's own elements when it is an array, else the document itself.
	ListKey string
	// IDField, for a KindRaw result, is the key of each item that -q and -0
	// print; "" means the items have no ID.
	IDField string
	// Next returns the next page of a KindList or KindRaw result; nil means
	// there are no more. The runner follows it only in the -q, -0 and
	// --ndjson modes, writing each page as it arrives; in every other mode it
	// is never called, and only this page is rendered.
	Next func() (Result, error)
	// Outcome is the outcome sentence for people; it may be empty.
	Outcome string
	// Warnings are non-fatal problems to report.
	Warnings []string
	// Tips are hints for the user.
	Tips []string
	// NextActions are suggested follow-up commands.
	NextActions []NextAction
	// DryRun reports whether the run was a dry run.
	DryRun bool
	// Text, when not nil, is the default (table) rendering of the result, prepared by the
	// command: Table returns these bytes instead of rendering the data. It is for a result
	// whose data is one document meant to be read as text, such as `cld learn`'s guide. The
	// machine modes (--json, --ndjson, -q, -0, --jq) ignore it and render the data, and
	// --fields drops it (see SelectFields), so it never stands for a selection of the data.
	// It must not depend on the terminal or the environment.
	Text []byte
	// Stop, on a KindBatch result, is the error that stopped the batch early (a rate limit,
	// rejected credentials): Items are the outcomes so far, the items not sent among them. The
	// runner renders the items as for any batch with a failed item, and the run fails with Stop
	// itself (its code, exit code, fix, HTTP status, server message and retry time) instead of
	// PARTIAL. It is ignored on other kinds.
	Stop *clierr.Error
	// TextDefaultOnly says Text only stands in for the default table (a command whose default
	// view is its sentence): --fields, --fields all included, then shows the records. Without
	// it Text is the data itself (a guide, a script), and --fields all keeps it.
	TextDefaultOnly bool
	// OutcomeSaysEmpty, on an empty list or batch, says the outcome sentence already tells what
	// the empty result means (sync's "a and b are in sync"), so the table mode's NoResults
	// notice is left out and stderr says it once. Stdout is the same either way.
	OutcomeSaysEmpty bool
	// IDDefault makes the runner print this result as -q prints it (its IDs, one per line) when
	// no machine flag and no --fields is given: for a result that is one value an old command
	// printed bare, such as the search URL of `cld search -u`. It is fixed by the result, never
	// by who runs the command.
	IDDefault bool
	// FieldTips are tips whose wording depends on whether this run's stdout shows some fields:
	// the runner adds each one's wording to Tips, after them, once the output mode is known.
	FieldTips []FieldTip
	// AfterData, when set, is run by the runner once the result is on stdout and before the
	// summary is written; the warnings it returns are added to the summary's. It is for work
	// that must happen only after the result is safely written, such as acknowledging the
	// notifications it reports. It is also run after a
	// batch's item outcomes when the run fails with them on stdout (Stop, PARTIAL). It is not
	// run when nothing was written, when writing stdout failed (a closed pipe included), or
	// when the run was cancelled.
	AfterData func() []string
}

// FieldTip is a tip about some fields of the data, worded for what the output shows: a tip
// that says "these rows show X" is true only when X is on stdout. The runner gives Shown when
// every one of Fields is on stdout in this run (always when Fields is empty). Otherwise it gives
// Lead, then where to see them, then Rest: which of Fields this output leaves out and how to
// show them (--fields with Keep first, or --json, as fits the run's flags), or with --jq that
// the command's full output (--json) shows them.
type FieldTip struct {
	Fields, Keep      []string
	Shown, Lead, Rest string
}

// List returns a KindList result holding records. With no records, Records is
// nil.
func List(records ...Record) Result {
	return Result{Kind: KindList, Records: records}
}

// Object returns a KindObject result holding record.
func Object(record Record) Result {
	return Result{Kind: KindObject, Object: record}
}

// Batch returns a KindBatch result holding items. With no items, Items is
// nil.
func Batch(items ...ItemOutcome) Result {
	return Result{Kind: KindBatch, Items: items}
}

// RawJSON returns a KindRaw result holding body, a JSON document printed
// unchanged with no machine flag and with --json. listKey and idField say
// where --ndjson, -q, -0 and --fields find the items and their IDs; see
// Result.ListKey and Result.IDField. body is not copied or validated here:
// the renderers that need the items report a body that is not JSON.
func RawJSON(body []byte, listKey, idField string) Result {
	return Result{Kind: KindRaw, Raw: body, ListKey: listKey, IDField: idField}
}
