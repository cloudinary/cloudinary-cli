package output

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// A KindRaw result carries a JSON document that is printed unchanged with no machine flag and
// with --json. The other modes work on its items:
//
//   - the array under ListKey, when ListKey is set and the document is an object that has it
//     (null there means no items); a dotted ListKey ("data.principals") names an array inside
//     nested objects;
//   - the document's elements, when ListKey is "" and the document is an array;
//   - otherwise the document itself, as the one item.
//
// Items keep the server's bytes: --ndjson prints each one compacted, with its key order,
// unknown keys and string escapes as they were. Nothing is decoded into a map that would
// reorder keys.

// IsEmptyRaw reports whether r is a KindRaw result with no data: a body that is empty or only
// white space, such as the body of an HTTP 204. Every mode prints nothing for it.
func (r Result) IsEmptyRaw() bool {
	return r.Kind == KindRaw && len(bytes.TrimSpace(r.Raw)) == 0
}

// rawDocument returns the bytes printed for a KindRaw result with no machine flag and with
// --json: Raw unchanged, plus one newline when it does not already end with one. An empty
// result returns nil.
func rawDocument(res Result) []byte {
	if res.IsEmptyRaw() {
		return nil
	}
	if bytes.HasSuffix(res.Raw, []byte("\n")) {
		return bytes.Clone(res.Raw)
	}
	out := make([]byte, 0, len(res.Raw)+1)
	out = append(out, res.Raw...)
	return append(out, '\n')
}

// errRawNotJSON is returned when a mode needs the items of a raw result whose body is not
// valid JSON. The command that built the result promised JSON, so this is a bug (INTERNAL).
var errRawNotJSON = errors.New("output: the raw result is not valid JSON")

// rawItems returns the items of a KindRaw result, as described above, and whether they came
// from an array (fromList) rather than being the document itself. An empty result has no
// items and fromList false.
func rawItems(res Result) (items []json.RawMessage, fromList bool, err error) {
	body := bytes.TrimSpace(res.Raw)
	if len(body) == 0 {
		return nil, false, nil
	}
	if !json.Valid(body) {
		return nil, false, errRawNotJSON
	}
	switch {
	case body[0] == '{' && res.ListKey != "":
		v, ok, err := rawLookup(body, res.ListKey)
		if err != nil {
			return nil, false, err
		}
		switch {
		case !ok:
		case string(v) == "null":
			return nil, true, nil
		case len(v) > 0 && v[0] == '[':
			if err := json.Unmarshal(v, &items); err != nil {
				return nil, false, fmt.Errorf("output: raw result: %w", err)
			}
			return items, true, nil
		}
	case body[0] == '[' && res.ListKey == "":
		if err := json.Unmarshal(body, &items); err != nil {
			return nil, false, fmt.Errorf("output: raw result: %w", err)
		}
		return items, true, nil
	}
	return []json.RawMessage{json.RawMessage(body)}, false, nil
}

// rawLookup returns the value at the dotted path key ("data.principals") in the JSON object
// doc, trimmed, and whether every step of the path is there: each step but the last must be an
// object holding the next key.
func rawLookup(doc []byte, key string) (json.RawMessage, bool, error) {
	cur := json.RawMessage(doc)
	for _, step := range strings.Split(key, ".") {
		cur = bytes.TrimSpace(cur)
		if len(cur) == 0 || cur[0] != '{' {
			return nil, false, nil
		}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(cur, &obj); err != nil {
			return nil, false, fmt.Errorf("output: raw result: %w", err)
		}
		v, ok := obj[step]
		if !ok {
			return nil, false, nil
		}
		cur = v
	}
	return bytes.TrimSpace(cur), true, nil
}

// rawNDJSON returns the --ndjson lines of a KindRaw result: each item compacted on its own
// line. No items returns zero bytes.
func rawNDJSON(res Result) ([]byte, error) {
	items, _, err := rawItems(res)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	for _, it := range items {
		if err := json.Compact(&buf, it); err != nil {
			return nil, fmt.Errorf("output: raw item: %w", err)
		}
		buf.WriteByte('\n')
	}
	return buf.Bytes(), nil
}

// rawIDs returns the -q (term '\n') or -0 (term NUL) rendering of a KindRaw result: each
// item's IDField value followed by term. A string is printed as is and a number as the
// server wrote it. A result with no IDField, or an item that is not an object or whose ID is
// missing, empty or of another type, fails the whole rendering with a USAGE error and no data.
func rawIDs(res Result, term byte) ([]byte, error) {
	items, _, err := rawItems(res)
	if err != nil {
		return nil, err
	}
	if len(items) > 0 && res.IDField == "" {
		return nil, rawNoIDError("This command's data has no ID field, so -q and -0 cannot be used.")
	}
	var buf bytes.Buffer
	for i, it := range items {
		id, ok := rawID(it, res.IDField)
		if !ok {
			return nil, rawNoIDError(fmt.Sprintf("Item %d has no %q to print with -q or -0.", i+1, res.IDField))
		}
		buf.WriteString(id)
		buf.WriteByte(term)
	}
	return buf.Bytes(), nil
}

// rawID returns the text of item's field named key when item is an object and the field is
// a non-empty string or a number.
func rawID(item json.RawMessage, key string) (string, bool) {
	var obj map[string]json.RawMessage
	if json.Unmarshal(item, &obj) != nil {
		return "", false // not an object
	}
	v := bytes.TrimSpace(obj[key])
	if len(v) == 0 {
		return "", false
	}
	var s string
	if json.Unmarshal(v, &s) == nil {
		return s, s != ""
	}
	var n json.Number
	if json.Unmarshal(v, &n) == nil {
		return n.String(), true
	}
	return "", false
}

// NoIDError is the USAGE error for -q or -0 on a command whose data has no ID field. A command
// that writes and knows before it sends anything that its data will have none returns it then,
// so a run reported as a usage failure has changed nothing.
func NoIDError() *clierr.Error {
	return rawNoIDError("This command's data has no ID field, so -q and -0 cannot be used.")
}

// rawNoIDError is the USAGE error for raw data with no ID to print.
func rawNoIDError(msg string) *clierr.Error {
	e := clierr.New(clierr.Usage, msg)
	e.Fix = "Use --json or --jq instead."
	return e
}

// rawSelectFields is SelectFields for a KindRaw result. Each item keeps only the named
// top-level keys, in the order named; a key an item lacks is left out, because responses
// carry optional and undeclared fields, and an item that is not an object keeps none. The
// result is a new KindRaw result whose document is an array of the reduced items when they
// came from an array, or the one reduced object otherwise, so every renderer then works on
// it unchanged. An empty or duplicated name is a USAGE error; an unknown one is not.
func rawSelectFields(res Result, names []string) (Result, error) {
	if res.IsEmptyRaw() {
		return res, nil
	}
	wanted := fieldsTrim(names)
	if err := fieldsCheckListed(wanted); err != nil {
		return Result{}, err
	}
	items, fromList, err := rawItems(res)
	if err != nil {
		return Result{}, err
	}
	var buf bytes.Buffer
	if fromList {
		buf.WriteByte('[')
	}
	for i, it := range items {
		if i > 0 {
			buf.WriteByte(',')
		}
		if err := rawProject(&buf, it, wanted); err != nil {
			return Result{}, err
		}
	}
	if fromList {
		buf.WriteByte(']')
	}
	buf.WriteByte('\n')
	out := res
	out.Raw = buf.Bytes()
	out.ListKey = ""
	return out, nil
}

// rawProject appends to buf the compact object holding item's keys named in wanted, in that
// order, skipping those it lacks. The values keep the server's bytes, compacted.
func rawProject(buf *bytes.Buffer, item json.RawMessage, wanted []string) error {
	var obj map[string]json.RawMessage
	if json.Unmarshal(item, &obj) != nil {
		obj = nil // not an object: it has no fields
	}
	buf.WriteByte('{')
	n := 0
	for _, w := range wanted {
		v, ok := obj[w]
		if !ok {
			continue
		}
		if n > 0 {
			buf.WriteByte(',')
		}
		n++
		if err := encodeCompact(buf, w); err != nil {
			return err
		}
		buf.WriteByte(':')
		if err := json.Compact(buf, v); err != nil {
			return fmt.Errorf("output: raw field %q: %w", w, err)
		}
	}
	buf.WriteByte('}')
	return nil
}

// fieldsCheckListed rejects an empty name and a name listed more than once, with the USAGE
// errors SelectFields uses, for data that has no list of valid names.
func fieldsCheckListed(wanted []string) *clierr.Error {
	listed := make(map[string]bool, len(wanted))
	for _, w := range wanted {
		if w == "" {
			e := clierr.New(clierr.Usage, "--fields has an empty field name.")
			e.Fix = "Remove the extra comma from --fields, for example --fields public_id,bytes."
			return e
		}
		if listed[w] {
			return fieldsDuplicateError(w)
		}
		listed[w] = true
	}
	return nil
}
