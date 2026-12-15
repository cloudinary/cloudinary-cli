package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// A hand-written checker for the help schema (testdata/contracts/help.schema.json). It parses the
// document keeping key order, so it can also check that keys follow the schema's property
// order and that no key appears twice. No schema library is linked (no new module).

// jsonValue is a parsed JSON value. Objects keep their keys in document order.
type jsonValue struct {
	kind   string // object, array, string, number, bool or null
	keys   []string
	fields map[string]*jsonValue
	items  []*jsonValue
	str    string
}

// parseOrdered parses exactly one JSON document from data. Anything after it but white space
// is an error.
func parseOrdered(data []byte) (*jsonValue, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := parseValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("more than one JSON value")
	}
	return v, nil
}

func parseValue(dec *json.Decoder) (*jsonValue, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			v := &jsonValue{kind: "object", fields: map[string]*jsonValue{}}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				k := kt.(string)
				if _, dup := v.fields[k]; dup {
					return nil, fmt.Errorf("duplicate key %q", k)
				}
				child, err := parseValue(dec)
				if err != nil {
					return nil, err
				}
				v.keys = append(v.keys, k)
				v.fields[k] = child
			}
			_, err := dec.Token() // '}'
			return v, err
		case '[':
			v := &jsonValue{kind: "array"}
			for dec.More() {
				child, err := parseValue(dec)
				if err != nil {
					return nil, err
				}
				v.items = append(v.items, child)
			}
			_, err := dec.Token() // ']'
			return v, err
		}
	case string:
		return &jsonValue{kind: "string", str: t}, nil
	case json.Number:
		return &jsonValue{kind: "number"}, nil
	case bool:
		return &jsonValue{kind: "bool"}, nil
	case nil:
		return &jsonValue{kind: "null"}, nil
	}
	return nil, fmt.Errorf("unexpected token %v", tok)
}

// The schema, by hand: each object's properties in order, its required keys, and the rules
// on the flag object's values.
var (
	helpDocProps     = []string{"name", "summary", "usage", "version", "flags", "global_flags", "examples", "commands"}
	helpDocRequired  = []string{"name", "summary", "usage"}
	helpCmdProps     = []string{"name", "summary"}
	helpFlagProps    = []string{"name", "short", "type", "default", "description"}
	helpFlagRequired = []string{"name", "type", "description"}
	helpFlagTypes    = []string{"bool", "string", "int", "list"}
	flagNamePattern  = regexp.MustCompile(`^--[a-z0-9][a-z0-9-]*$`)
	flagShortPattern = regexp.MustCompile(`^-[a-zA-Z0-9]$`)
)

// helpSchemaErrors returns every way data breaks help.schema.json (and the property order),
// or nil when it conforms.
func helpSchemaErrors(data []byte) []string {
	doc, err := parseOrdered(data)
	if err != nil {
		return []string{"not one JSON document: " + err.Error()}
	}
	var errs []string
	if !checkObject(doc, "$", helpDocProps, helpDocRequired, &errs) {
		return errs
	}
	for _, k := range []string{"name", "version"} {
		checkString(doc.fields[k], "$."+k, 0, &errs)
	}
	for _, k := range []string{"summary", "usage"} {
		checkString(doc.fields[k], "$."+k, 1, &errs)
	}
	for _, k := range []string{"flags", "global_flags"} {
		forItems(doc.fields[k], "$."+k, &errs, func(f *jsonValue, where string) {
			checkFlag(f, where, &errs)
		})
	}
	forItems(doc.fields["examples"], "$.examples", &errs, func(e *jsonValue, where string) {
		checkString(e, where, 0, &errs)
	})
	forItems(doc.fields["commands"], "$.commands", &errs, func(c *jsonValue, where string) {
		if checkObject(c, where, helpCmdProps, helpCmdProps, &errs) {
			checkString(c.fields["name"], where+".name", 0, &errs)
			checkString(c.fields["summary"], where+".summary", 0, &errs)
		}
	})
	return errs
}

// checkObject checks that v is an object with the required keys, no other keys than props and
// its keys in props' order. It reports whether v is an object.
func checkObject(v *jsonValue, where string, props, required []string, errs *[]string) bool {
	if v.kind != "object" {
		*errs = append(*errs, where+": not an object")
		return false
	}
	for _, k := range required {
		if _, ok := v.fields[k]; !ok {
			*errs = append(*errs, fmt.Sprintf("%s: missing %q", where, k))
		}
	}
	last := -1
	for _, k := range v.keys {
		i := slices.Index(props, k)
		switch {
		case i < 0:
			*errs = append(*errs, fmt.Sprintf("%s: unexpected key %q", where, k))
		case i < last:
			*errs = append(*errs, fmt.Sprintf("%s: key %q out of the schema's order", where, k))
		default:
			last = i
		}
	}
	return true
}

// checkString checks that v, if present, is a string of at least minLen characters.
func checkString(v *jsonValue, where string, minLen int, errs *[]string) {
	if v == nil {
		return
	}
	if v.kind != "string" {
		*errs = append(*errs, where+": not a string")
	} else if len(v.str) < minLen {
		*errs = append(*errs, where+": empty")
	}
}

// forItems checks that v, if present, is an array and calls fn on each item.
func forItems(v *jsonValue, where string, errs *[]string, fn func(*jsonValue, string)) {
	if v == nil {
		return
	}
	if v.kind != "array" {
		*errs = append(*errs, where+": not an array")
		return
	}
	for i, item := range v.items {
		fn(item, fmt.Sprintf("%s[%d]", where, i))
	}
}

// checkFlag checks a flag object against $defs.flag.
func checkFlag(f *jsonValue, where string, errs *[]string) {
	if !checkObject(f, where, helpFlagProps, helpFlagRequired, errs) {
		return
	}
	match := func(key string, re *regexp.Regexp) {
		if v := f.fields[key]; v != nil {
			checkString(v, where+"."+key, 0, errs)
			if v.kind == "string" && !re.MatchString(v.str) {
				*errs = append(*errs, fmt.Sprintf("%s.%s: %q does not match %s", where, key, v.str, re))
			}
		}
	}
	match("name", flagNamePattern)
	match("short", flagShortPattern)
	if v := f.fields["type"]; v != nil {
		if v.kind != "string" || !slices.Contains(helpFlagTypes, v.str) {
			*errs = append(*errs, where+".type: not one of "+strings.Join(helpFlagTypes, ", "))
		}
	}
	checkString(f.fields["default"], where+".default", 0, errs)
	checkString(f.fields["description"], where+".description", 1, errs)
}

// TestHelpSchemaChecker proves the checker accepts valid documents and rejects each kind of
// invalid one, so a passing check on real help means something.
func TestHelpSchemaChecker(t *testing.T) {
	t.Parallel()
	valid := []string{
		`{"name":"cld","summary":"S.","usage":"cld <command> [flags]"}`,
		`{"name":"cld","summary":"S.","usage":"u","version":"dev","flags":[],"global_flags":[{"name":"--ids","short":"-q","type":"bool","default":"x","description":"D"}],"examples":["cld x"],"commands":[{"name":"cld x","summary":""}]}`,
		` {"name":"cld x","summary":"S.","usage":"u","flags":[{"name":"--a-1","type":"list","description":"D"}]}` + "\n",
	}
	for _, doc := range valid {
		if errs := helpSchemaErrors([]byte(doc)); errs != nil {
			t.Errorf("valid %s: %q", doc, errs)
		}
	}

	const flag = `{"name":"--x","type":"bool","description":"D"}`
	invalid := map[string]string{
		"not JSON":               `{"name":`,
		"two documents":          `{"name":"a","summary":"s","usage":"u"} {}`,
		"an array":               `[]`,
		"missing name":           `{"summary":"s","usage":"u"}`,
		"missing summary":        `{"name":"a","usage":"u"}`,
		"missing usage":          `{"name":"a","summary":"s"}`,
		"empty summary":          `{"name":"a","summary":"","usage":"u"}`,
		"empty usage":            `{"name":"a","summary":"s","usage":""}`,
		"name not a string":      `{"name":1,"summary":"s","usage":"u"}`,
		"version not a string":   `{"name":"a","summary":"s","usage":"u","version":2}`,
		"extra key":              `{"name":"a","summary":"s","usage":"u","hidden":true}`,
		"duplicate key":          `{"name":"a","name":"b","summary":"s","usage":"u"}`,
		"keys out of order":      `{"summary":"s","name":"a","usage":"u"}`,
		"flags not an array":     `{"name":"a","summary":"s","usage":"u","flags":{}}`,
		"flag not an object":     `{"name":"a","summary":"s","usage":"u","flags":["--x"]}`,
		"flag missing type":      `{"name":"a","summary":"s","usage":"u","flags":[{"name":"--x","description":"D"}]}`,
		"flag missing desc":      `{"name":"a","summary":"s","usage":"u","flags":[{"name":"--x","type":"bool"}]}`,
		"flag empty desc":        `{"name":"a","summary":"s","usage":"u","flags":[{"name":"--x","type":"bool","description":""}]}`,
		"flag name no dashes":    `{"name":"a","summary":"s","usage":"u","flags":[{"name":"x","type":"bool","description":"D"}]}`,
		"flag name upper":        `{"name":"a","summary":"s","usage":"u","flags":[{"name":"--X","type":"bool","description":"D"}]}`,
		"flag short long":        `{"name":"a","summary":"s","usage":"u","flags":[{"name":"--x","short":"-xy","type":"bool","description":"D"}]}`,
		"flag short no dash":     `{"name":"a","summary":"s","usage":"u","flags":[{"name":"--x","short":"x","type":"bool","description":"D"}]}`,
		"flag bad type":          `{"name":"a","summary":"s","usage":"u","flags":[{"name":"--x","type":"float","description":"D"}]}`,
		"flag default bool":      `{"name":"a","summary":"s","usage":"u","flags":[{"name":"--x","type":"bool","default":false,"description":"D"}]}`,
		"flag extra key":         `{"name":"a","summary":"s","usage":"u","flags":[{"name":"--x","type":"bool","description":"D","hidden":true}]}`,
		"flag keys out of order": `{"name":"a","summary":"s","usage":"u","flags":[{"type":"bool","name":"--x","description":"D"}]}`,
		"bad global flag":        `{"name":"a","summary":"s","usage":"u","global_flags":[` + flag + `,{"name":"--y"}]}`,
		"example not a string":   `{"name":"a","summary":"s","usage":"u","examples":[1]}`,
		"command extra key":      `{"name":"a","summary":"s","usage":"u","commands":[{"name":"b","summary":"s","flags":[]}]}`,
		"command missing name":   `{"name":"a","summary":"s","usage":"u","commands":[{"summary":"s"}]}`,
		"command name number":    `{"name":"a","summary":"s","usage":"u","commands":[{"name":1,"summary":"s"}]}`,
	}
	for name, doc := range invalid {
		if errs := helpSchemaErrors([]byte(doc)); len(errs) == 0 {
			t.Errorf("%s: %s passed the checker", name, doc)
		}
	}
}
