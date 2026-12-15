package output

import (
	"fmt"
	"slices"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/suggest"
)

// SelectFields returns res with every record limited to the named fields, in
// the order given. With no names it returns res unchanged.
//
// Each name is trimmed of surrounding spaces. The valid names are the
// object's field names for a KindObject result, and the union of every
// record's field names, in first-seen order, for a KindList result. A
// KindList result with no records has nothing to validate against and is
// returned unchanged, as is a result of any other kind.
//
// An unknown or empty name, or a name listed more than once, returns a USAGE
// error that names the valid fields; unknown names are reported first. A
// record that lacks a requested field gets it with a nil value, so every
// record has exactly the requested keys. IDField and every other member of
// res are kept; res itself is not modified.
//
// A KindRaw result is the exception: an unknown name is not an error there, because a
// server's response carries optional and undeclared fields. Each item keeps the named keys
// it has, in the order given, and the result's document becomes an array of the reduced
// items, or one reduced object when the document itself was the item. An empty name or a
// name listed more than once is still a USAGE error.
//
// With names, the result's Text is dropped (set to nil): it renders all of the data, not the
// fields selected, so the table renderer falls back to rendering the selected fields.
func SelectFields(res Result, names []string) (Result, error) {
	if len(names) == 0 {
		return res, nil
	}
	res.Text = nil
	if res.Kind == KindRaw {
		return rawSelectFields(res, names)
	}
	var records []Record
	switch res.Kind {
	case KindList:
		if len(res.Records) == 0 {
			return res, nil
		}
		records = res.Records
	case KindObject:
		records = []Record{res.Object}
	default:
		return res, nil
	}

	wanted := fieldsTrim(names)
	if err := fieldsValidate(wanted, fieldsUnion(records)); err != nil {
		return Result{}, err
	}

	out := res
	switch res.Kind {
	case KindList:
		out.Records = make([]Record, len(res.Records))
		for i, r := range res.Records {
			out.Records[i] = fieldsProject(r, wanted)
		}
	case KindObject:
		out.Object = fieldsProject(res.Object, wanted)
	}
	return out, nil
}

// CheckFields validates the --fields names against the valid field names:
// unknown or empty names, then names listed more than once, are USAGE errors.
//
// Each name is trimmed of surrounding spaces, as SelectFields does, and the
// errors are the ones SelectFields returns. With no names it returns nil. A
// command that declares its fields calls it before it runs, so a bad name is
// reported before any work is done and even when the result would be empty.
func CheckFields(names, valid []string) error {
	if len(names) == 0 {
		return nil
	}
	if err := fieldsValidate(fieldsTrim(names), valid); err != nil {
		return err
	}
	return nil
}

// DefaultColumns returns res as a command's default table shows it: every record without the
// declared fields that are not among defaults. The fields kept stay in the record's order, so
// a record built in declared order shows defaults in that order, after any field that is not
// declared (a batch outcome's id, ok and error first; a field a flag added, such as search's
// -f, after them). IDField is kept.
//
// res is returned unchanged unless it is a list or an object, without Text, whose every record
// has every name in defaults: a result of another shape (an object with only a url, say) is
// not the record the defaults were chosen for. With no defaults it is returned unchanged too.
// res itself is not modified.
func DefaultColumns(res Result, defaults, declared []string) Result {
	if len(defaults) == 0 || res.Text != nil {
		return res
	}
	var records []Record
	switch res.Kind {
	case KindList:
		records = res.Records
	case KindObject:
		records = []Record{res.Object}
	default:
		return res
	}
	for _, r := range records {
		for _, d := range defaults {
			if _, ok := r.Get(d); !ok {
				return res
			}
		}
	}
	hidden := make(map[string]bool, len(declared))
	for _, n := range declared {
		hidden[n] = true
	}
	for _, d := range defaults {
		delete(hidden, d)
	}
	trim := func(r Record) Record {
		fields := make([]Field, 0, len(r.Fields))
		for _, f := range r.Fields {
			if !hidden[f.Name] {
				fields = append(fields, f)
			}
		}
		return Record{Fields: fields, IDField: r.IDField}
	}
	out := res
	if res.Kind == KindObject {
		out.Object = trim(res.Object)
		return out
	}
	out.Records = make([]Record, len(records))
	for i, r := range records {
		out.Records[i] = trim(r)
	}
	return out
}

// fieldsTrim returns names with surrounding spaces trimmed, as a new slice.
func fieldsTrim(names []string) []string {
	wanted := make([]string, len(names))
	for i, n := range names {
		wanted[i] = strings.TrimSpace(n)
	}
	return wanted
}

// fieldsUnion returns every field name across records, de-duplicated, in
// first-seen order.
func fieldsUnion(records []Record) []string {
	seen := make(map[string]bool)
	var names []string
	for _, r := range records {
		for _, f := range r.Fields {
			if !seen[f.Name] {
				seen[f.Name] = true
				names = append(names, f.Name)
			}
		}
	}
	return names
}

// fieldsValidate checks wanted against valid: unknown names first, then
// names listed more than once.
func fieldsValidate(wanted, valid []string) *clierr.Error {
	known := make(map[string]bool, len(valid))
	for _, v := range valid {
		known[v] = true
	}
	var unknown []string
	reported := make(map[string]bool)
	for _, w := range wanted {
		if !known[w] && !reported[w] {
			reported[w] = true
			unknown = append(unknown, w)
		}
	}
	if len(unknown) > 0 {
		return fieldsUnknownError(unknown, valid)
	}
	listed := make(map[string]bool, len(wanted))
	for _, w := range wanted {
		if listed[w] {
			return fieldsDuplicateError(w)
		}
		listed[w] = true
	}
	return nil
}

// fieldsDuplicateError is the USAGE error for a field name listed more than once.
func fieldsDuplicateError(name string) *clierr.Error {
	e := clierr.New(clierr.Usage, fmt.Sprintf("Field %q is listed more than once.", name))
	e.Fix = "List each field once in --fields."
	return e
}

// fieldAliases maps a well-known name that is not a field, lower case, to the field people mean
// by it: offered as "did you mean" when that field is valid, though the spelling is not close.
var fieldAliases = map[string]string{
	"folder": "asset_folder",
	"size":   "bytes",
}

// fieldsUnknownError is the USAGE error for unknown field names, with a
// "did you mean" hint when any name is close to a valid one or is a well-known alias of one
// (fieldAliases).
func fieldsUnknownError(unknown, valid []string) *clierr.Error {
	quoted := make([]string, len(unknown))
	for i, u := range unknown {
		quoted[i] = fmt.Sprintf("%q", u)
	}
	var msg string
	if len(unknown) == 1 {
		msg = fmt.Sprintf("Unknown field %s.", quoted[0])
	} else {
		msg = fmt.Sprintf("Unknown fields %s.", strings.Join(quoted, ", "))
	}

	var suggestions []string
	seen := make(map[string]bool)
	for _, u := range unknown {
		if a, ok := fieldAliases[strings.ToLower(u)]; ok && slices.Contains(valid, a) && !seen[a] {
			seen[a] = true
			suggestions = append(suggestions, a)
		}
		for _, s := range suggest.Closest(u, valid) {
			if !seen[s] {
				seen[s] = true
				suggestions = append(suggestions, s)
			}
		}
	}
	fix := fmt.Sprintf("Valid fields: %s.", strings.Join(valid, ", "))
	if len(suggestions) > 0 {
		fix = fmt.Sprintf("Did you mean %s? %s", strings.Join(suggestions, ", "), fix)
	}

	e := clierr.New(clierr.Usage, msg)
	e.Fix = fix
	return e
}

// fieldsProject returns a new record holding exactly the wanted fields, in
// order, with nil for any the record lacks. IDField is kept.
func fieldsProject(r Record, wanted []string) Record {
	fields := make([]Field, len(wanted))
	for i, w := range wanted {
		v, _ := r.Get(w)
		fields[i] = Field{Name: w, Value: v}
	}
	return Record{Fields: fields, IDField: r.IDField}
}
