package search

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/sign"
)

// kv is one key and value of an ordered JSON object.
type kv struct {
	key   string
	value any
}

// object is a JSON object that keeps its keys in insertion order (Python's dict).
type object []kv

// pyJSON writes v as Python's json.dumps(v, separators=(",", ":"), sort_keys=sortKeys) does with
// the default ensure_ascii=True: no spaces, every character outside printable ASCII escaped as
// \uXXXX (surrogate pairs above U+FFFF), "/" and HTML characters left as they are. Values are
// nil, bool, string, int, int64, float64 (Python's repr), json.Number (as written), []string,
// []any, map[string]any (keys always sorted) and object (sorted when sortKeys).
func pyJSON(v any, sortKeys bool) string {
	var b strings.Builder
	writePy(&b, v, sortKeys)
	return b.String()
}

func writePy(b *strings.Builder, v any, sortKeys bool) {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if x {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case string:
		writePyString(b, x)
	case int:
		b.WriteString(strconv.Itoa(x))
	case int64:
		b.WriteString(strconv.FormatInt(x, 10))
	case float64:
		switch {
		case math.IsNaN(x):
			b.WriteString("NaN")
		case math.IsInf(x, 1):
			b.WriteString("Infinity")
		case math.IsInf(x, -1):
			b.WriteString("-Infinity")
		default:
			b.WriteString(sign.PythonFloat(x))
		}
	case json.Number:
		b.WriteString(string(x))
	case []string:
		b.WriteByte('[')
		for i, s := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			writePyString(b, s)
		}
		b.WriteByte(']')
	case []any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			writePy(b, e, sortKeys)
		}
		b.WriteByte(']')
	case map[string]any:
		obj := make(object, 0, len(x))
		for k, e := range x {
			obj = append(obj, kv{k, e})
		}
		writePyObject(b, obj, true)
	case object:
		writePyObject(b, x, sortKeys)
	default:
		writePyString(b, fmt.Sprint(x))
	}
}

func writePyObject(b *strings.Builder, obj object, sortKeys bool) {
	if sortKeys {
		obj = slices.Clone(obj)
		slices.SortStableFunc(obj, func(a, c kv) int { return strings.Compare(a.key, c.key) })
	}
	b.WriteByte('{')
	for i, e := range obj {
		if i > 0 {
			b.WriteByte(',')
		}
		writePyString(b, e.key)
		b.WriteByte(':')
		writePy(b, e.value, sortKeys)
	}
	b.WriteByte('}')
}

// writePyString writes s as Python's json module does with ensure_ascii=True. Invalid UTF-8 is
// written as U+FFFD.
func writePyString(b *strings.Builder, s string) {
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			switch {
			case r >= 0x20 && r <= 0x7e:
				b.WriteRune(r)
			case r > 0xffff:
				r1, r2 := utf16.EncodeRune(r)
				fmt.Fprintf(b, `\u%04x\u%04x`, r1, r2)
			case r == utf8.RuneError:
				b.WriteString(`�`)
			default:
				fmt.Fprintf(b, `\u%04x`, r)
			}
		}
	}
	b.WriteByte('"')
}
