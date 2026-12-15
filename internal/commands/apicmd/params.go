package apicmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/cloudinary/cloudinary-cli/v2/internal/api/ops"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// globalFlags are the long names of the root's global flags (internal/cli/root.go). A
// generated parameter flag never takes one of these names; a test in internal/cli keeps this
// list equal to the root's flags.
var globalFlags = []string{
	"json", "ndjson", "ids", "null", "fields", "jq", "quiet", "no-input", "non-interactive",
	"yes", "dry-run", "help", "version", "profile", "timeout", "max-wait", "referral",
}

// GlobalFlagNames returns the global flag names a parameter flag must not take, as a new slice.
func GlobalFlagNames() []string { return append([]string(nil), globalFlags...) }

// Names of the flags every operation command has besides its parameters, and of the one that
// operations with a binary response have.
const (
	flagBody         = "body"
	flagAllowUnknown = "allow-unknown"
	flagStrictParams = "strict-params"
	flagAll          = "all"
	flagTo           = "to"
	// paramSuffix is added to a parameter's flag name when it would take a reserved name.
	paramSuffix = "-param"
)

// localFlags returns the names of op's command flags that are not parameters.
func localFlags(op *ops.Operation) []string {
	var names []string
	if hasBody(op) {
		names = append(names, flagBody)
	}
	names = append(names, flagAllowUnknown, flagStrictParams, flagAll)
	if op.Binary {
		names = append(names, flagTo)
	}
	if op.Replaces != nil {
		names = append(names, flagReplace)
	}
	if waitOffered(op) {
		names = append(names, flagWait, flagNoVerify)
	}
	return names
}

// hasBody reports whether op sends a request body, so takes --body.
func hasBody(op *ops.Operation) bool {
	return op.Encoding != ops.EncNone || op.BodyIsArray
}

// NormalizeFlag returns the canonical spelling of a flag name typed for an operation command:
// lower case, words separated by "-", whether they were written with "_", "-" or camelCase
// (max_results, max-results and maxResults are all max-results). Leading dashes are kept out:
// pass the name without them.
func NormalizeFlag(name string) string {
	var b strings.Builder
	rs := []rune(name)
	dash := func() {
		if b.Len() > 0 && !strings.HasSuffix(b.String(), "-") {
			b.WriteByte('-')
		}
	}
	for i, r := range rs {
		switch {
		case r == '_' || r == '-' || r == ' ':
			dash()
		case unicode.IsUpper(r):
			if i > 0 && (unicode.IsLower(rs[i-1]) || unicode.IsDigit(rs[i-1])) {
				dash()
			}
			b.WriteRune(unicode.ToLower(r))
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSuffix(b.String(), "-")
}

// paramFlag is one parameter of an operation with its command-line name.
type paramFlag struct {
	ops.Param
	flag string
}

// paramFlags returns op's parameters with their flag names: Param.Flag when set, else the
// name normalised (NormalizeFlag). A name that a global flag or one of the operation's own
// flags already has gets the suffix -param (fields becomes --fields-param).
func paramFlags(op *ops.Operation) []paramFlag {
	reserved := map[string]bool{}
	for _, n := range globalFlags {
		reserved[n] = true
	}
	for _, n := range localFlags(op) {
		reserved[n] = true
	}
	out := make([]paramFlag, 0, len(op.Params))
	for _, p := range op.Params {
		name := p.Flag
		if name == "" {
			name = p.Name
		}
		name = NormalizeFlag(name)
		if reserved[name] {
			name += paramSuffix
		}
		out = append(out, paramFlag{Param: p, flag: name})
	}
	return out
}

// OperationFlags returns the long flag names of the command for the operation called name (or
// with that alias) in group, each with whether it takes a value, and whether there is such an
// operation. Global flags are not included. It builds no command.
func OperationFlags(group, name string) (map[string]bool, bool) {
	op, ok := ops.Find(group, name)
	if !ok {
		return nil, false
	}
	out := map[string]bool{}
	for _, p := range paramFlags(op) {
		out[p.flag] = p.Type != ops.TypeBoolean
	}
	for _, n := range localFlags(op) {
		out[n] = n == flagBody || n == flagTo
	}
	return out, true
}

// paramValue is a parameter flag's value: every string given, in order. It is parsed and
// checked when the command runs, so the checks can depend on --allow-unknown and give fixes
// of their own.
type paramValue struct {
	typ  ops.Type
	item ops.Type // the item type of a list
	raw  []string
}

// Set records s.
func (v *paramValue) Set(s string) error {
	v.raw = append(v.raw, s)
	return nil
}

// String is the last value given, or all of them comma-separated for a list.
func (v *paramValue) String() string {
	if v.typ == ops.TypeArray {
		return strings.Join(v.raw, ",")
	}
	if len(v.raw) == 0 {
		return ""
	}
	return v.raw[len(v.raw)-1]
}

// Type names the value's kind for help: bool, int, stringArray (a list) or string.
func (v *paramValue) Type() string {
	switch v.typ {
	case ops.TypeBoolean:
		return "bool"
	case ops.TypeInteger:
		return "int"
	case ops.TypeArray:
		if v.item == ops.TypeObject {
			return "string" // JSON text, as help labels it, not a comma list
		}
		return "stringArray"
	}
	return "string"
}

// placeholder is the name of a parameter's value in help.
func placeholder(p ops.Param) string {
	switch p.Type {
	case ops.TypeBoolean:
		return ""
	case ops.TypeInteger:
		return "int"
	case ops.TypeNumber:
		return "number"
	case ops.TypeArray:
		if p.ItemType == ops.TypeObject {
			return "json" // a JSON array, or one JSON object per flag: never a, b
		}
		return "list"
	case ops.TypeObject:
		return "json"
	case ops.TypeFile:
		return "path"
	}
	if len(p.Enum) > 0 && len(p.Enum) <= 4 {
		return strings.Join(p.Enum, "|")
	}
	return "string"
}

// item is one parsed value: its JSON form and its text form (as sent in a query, form, header
// or path).
type item struct {
	json json.RawMessage
	text string
}

// value is a parsed parameter: one item, or a list for an array parameter.
type value struct {
	p     paramFlag
	one   item
	list  []item
	isSet bool
}

// usage is a USAGE error with its own fix.
func usage(msg, fix string) *clierr.Error {
	e := clierr.New(clierr.Usage, msg)
	e.Fix = fix
	return e
}

// parse checks and parses every value given to p. lenientEnum accepts a value outside the
// enum (--allow-unknown).
func parse(p paramFlag, raw []string, lenientEnum bool) (value, error) {
	v := value{p: p, isSet: len(raw) > 0}
	if !v.isSet {
		return v, nil
	}
	if p.Type == ops.TypeArray {
		for _, r := range raw {
			items, err := splitList(p, r)
			if err != nil {
				return v, err
			}
			for _, s := range items {
				it, err := parseOne(p, p.ItemType, s, lenientEnum)
				if err != nil {
					return v, err
				}
				v.list = append(v.list, it)
			}
		}
		return v, nil
	}
	it, err := parseOne(p, p.Type, raw[len(raw)-1], lenientEnum)
	v.one = it
	return v, err
}

// splitList splits one value of a list parameter into its items: a JSON array gives its
// elements; for a list of objects the value is one JSON value; otherwise items are separated
// by commas, with surrounding spaces and empty items dropped.
func splitList(p paramFlag, s string) ([]string, error) {
	t := strings.TrimSpace(s)
	if strings.HasPrefix(t, "[") {
		var elems []json.RawMessage
		if err := json.Unmarshal([]byte(t), &elems); err != nil {
			return nil, usage(fmt.Sprintf("--%s has a value that starts with [ but is not a JSON array.", p.flag),
				fmt.Sprintf("Pass a JSON array, or the items separated by commas, to --%s.", p.flag))
		}
		out := make([]string, 0, len(elems))
		for _, e := range elems {
			var str string
			if p.ItemType != ops.TypeObject && json.Unmarshal(e, &str) == nil {
				out = append(out, str)
				continue
			}
			out = append(out, string(e))
		}
		return out, nil
	}
	if p.ItemType == ops.TypeObject {
		return []string{t}, nil
	}
	var out []string
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out, nil
}

// parseOne parses one value of type typ for p.
func parseOne(p paramFlag, typ ops.Type, s string, lenientEnum bool) (item, error) {
	switch typ {
	case ops.TypeInteger:
		// Normalised, so "+5" and "007" are sent as 5 and 7, and exact to 64 bits.
		n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
		if err != nil {
			return item{}, usage(fmt.Sprintf("--%s takes a whole number, not %q.", p.flag, s),
				fmt.Sprintf("Pass a whole number, for example --%s 10.", p.flag))
		}
		t := strconv.FormatInt(n, 10)
		return item{json: json.RawMessage(t), text: t}, nil
	case ops.TypeNumber:
		f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return item{}, usage(fmt.Sprintf("--%s takes a number, not %q.", p.flag, s),
				fmt.Sprintf("Pass a number, for example --%s 1.5.", p.flag))
		}
		t := strconv.FormatFloat(f, 'g', -1, 64)
		return item{json: json.RawMessage(t), text: t}, nil
	case ops.TypeBoolean:
		b, err := strconv.ParseBool(strings.TrimSpace(s))
		if err != nil {
			return item{}, usage(fmt.Sprintf("--%s takes true or false, not %q.", p.flag, s),
				fmt.Sprintf("Pass --%s on its own for true, or --%s=false.", p.flag, p.flag))
		}
		return item{json: json.RawMessage(strconv.FormatBool(b)), text: strconv.FormatBool(b)}, nil
	case ops.TypeObject:
		var buf bytes.Buffer
		if err := json.Compact(&buf, []byte(s)); err != nil {
			return item{}, usage(fmt.Sprintf("--%s takes a JSON value, and the value given is not valid JSON.", p.flag),
				fmt.Sprintf("Pass JSON, for example --%s '{\"key\":\"value\"}'.", p.flag))
		}
		return item{json: buf.Bytes(), text: buf.String()}, nil
	}
	// string and file
	if len(p.Enum) > 0 && !lenientEnum && !slices.Contains(p.Enum, s) {
		return item{}, usage(fmt.Sprintf("--%s does not take %q.", p.flag, s),
			fmt.Sprintf("Pass one of: %s. To send another value anyway, add --%s.", strings.Join(p.Enum, ", "), flagAllowUnknown))
	}
	js, _ := marshal(s)
	return item{json: js, text: s}, nil
}

// jsonValue is v as JSON: the item, or an array of the items.
func (v value) jsonValue() json.RawMessage {
	if v.p.Type != ops.TypeArray {
		return v.one.json
	}
	var b bytes.Buffer
	b.WriteByte('[')
	for i, it := range v.list {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(it.json)
	}
	b.WriteByte(']')
	return b.Bytes()
}

// texts is v's items as text, for a query, form or multipart list.
func (v value) texts() []string {
	out := make([]string, len(v.list))
	for i, it := range v.list {
		out[i] = it.text
	}
	return out
}

// marshal encodes v as compact JSON without HTML escaping.
func marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}
