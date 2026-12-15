package compat

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/sign"
)

// The old CLI typed every value it read with Python's rules, and the Python SDK then serialised
// those values with Python's rules again. This file holds the small Python value model the rest
// of the package uses:
//
//	nil      None
//	bool     bool
//	string   str
//	pyInt    int (its canonical decimal text, so big integers stay exact)
//	float64  float
//	[]any    list
//	*Dict    dict (insertion ordered, as Python's)

// pyInt is a Python int, as its canonical decimal text.
type pyInt string

func (i pyInt) zero() bool { return i == "0" }

// Dict is an insertion-ordered mapping, as a Python dict: setting a key that is already there
// keeps its position.
type Dict struct {
	keys []string
	vals map[string]any
}

func newDict() *Dict { return &Dict{vals: map[string]any{}} }

// Len returns the number of keys.
func (d *Dict) Len() int {
	if d == nil {
		return 0
	}
	return len(d.keys)
}

// Keys returns the keys in insertion order.
func (d *Dict) Keys() []string {
	if d == nil {
		return nil
	}
	return append([]string(nil), d.keys...)
}

// Has reports whether key is set.
func (d *Dict) Has(key string) bool {
	if d == nil {
		return false
	}
	_, ok := d.vals[key]
	return ok
}

// Get returns key's value, or def when the key is not set (dict.get).
func (d *Dict) Get(key string, def any) any {
	if d == nil {
		return def
	}
	if v, ok := d.vals[key]; ok {
		return v
	}
	return def
}

// Set sets key, keeping its position when it is already there.
func (d *Dict) Set(key string, v any) {
	if _, ok := d.vals[key]; !ok {
		d.keys = append(d.keys, key)
	}
	d.vals[key] = v
}

// Pop removes key and returns its value, or def when it is not set (dict.pop).
func (d *Dict) Pop(key string, def any) any {
	v, ok := d.vals[key]
	if !ok {
		return def
	}
	delete(d.vals, key)
	for i, k := range d.keys {
		if k == key {
			d.keys = append(d.keys[:i:i], d.keys[i+1:]...)
			break
		}
	}
	return v
}

// Copy returns a shallow copy.
func (d *Dict) Copy() *Dict {
	c := newDict()
	if d == nil {
		return c
	}
	for _, k := range d.keys {
		c.Set(k, d.vals[k])
	}
	return c
}

// dictOf builds a Dict from key, value pairs in order.
func dictOf(kv ...any) *Dict {
	d := newDict()
	for i := 0; i+1 < len(kv); i += 2 {
		d.Set(kv[i].(string), kv[i+1])
	}
	return d
}

// parseJSON reads s as Python's json.loads does, keeping object key order. ok is false when s is
// not one JSON value (Python then keeps the string). NaN and Infinity, which Python accepts, are
// not accepted here (see differences in the package documentation).
func parseJSON(s string) (any, bool) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	v, err := decodeValue(dec)
	if err != nil {
		return nil, false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, false
	}
	return v, true
}

func decodeValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			d := newDict()
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				k, ok := kt.(string)
				if !ok {
					return nil, errors.New("object key is not a string")
				}
				v, err := decodeValue(dec)
				if err != nil {
					return nil, err
				}
				d.Set(k, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return d, nil
		case '[':
			list := []any{}
			for dec.More() {
				v, err := decodeValue(dec)
				if err != nil {
					return nil, err
				}
				list = append(list, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return list, nil
		}
		return nil, errors.New("unexpected delimiter")
	case json.Number:
		return numberValue(string(t))
	case string, bool, nil:
		return t, nil
	}
	return nil, errors.New("unexpected token")
}

// numberValue is Python's reading of a JSON number: an int when it has no fraction or
// exponent, else a float.
func numberValue(s string) (any, error) {
	if !strings.ContainsAny(s, ".eE") {
		neg := strings.HasPrefix(s, "-")
		digits := strings.TrimPrefix(s, "-")
		digits = strings.TrimLeft(digits, "0")
		if digits == "" {
			return pyInt("0"), nil
		}
		if neg {
			return pyInt("-" + digits), nil
		}
		return pyInt(digits), nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		var ne *strconv.NumError
		if errors.As(err, &ne) && errors.Is(ne.Err, strconv.ErrRange) {
			return f, nil // Python reads an out-of-range float as inf or 0.0, as ParseFloat does
		}
		return nil, err
	}
	return f, nil
}

// truthy is Python's bool(v).
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case pyInt:
		return !x.zero()
	case float64:
		return x != 0
	case []any:
		return len(x) > 0
	case *Dict:
		return x.Len() > 0
	}
	return true
}

// pyStr is Python's str(v) for scalar values. ok is false for a list or a dict, whose str() is
// a Python repr this package does not reproduce.
func pyStr(v any) (string, bool) {
	switch x := v.(type) {
	case nil:
		return "None", true
	case bool:
		if x {
			return "True", true
		}
		return "False", true
	case string:
		return x, true
	case pyInt:
		return string(x), true
	case float64:
		return sign.PythonFloat(x), true
	}
	return "", false
}

// typeName is Python's type(v).__name__, for messages.
func typeName(v any) string {
	switch v.(type) {
	case nil:
		return "NoneType"
	case bool:
		return "bool"
	case string:
		return "str"
	case pyInt:
		return "int"
	case float64:
		return "float"
	case []any:
		return "list"
	case *Dict:
		return "dict"
	}
	return fmt.Sprintf("%T", v)
}

// buildArray is the SDK's build_array: a list stays, None is empty, anything else is wrapped.
func buildArray(v any) []any {
	switch x := v.(type) {
	case []any:
		return x
	case nil:
		return []any{}
	}
	return []any{v}
}

// pyDumps is Python's json.dumps(v) (ensure_ascii on). compact selects separators (",", ":")
// instead of the default (", ", ": ").
func pyDumps(v any, compact bool) string {
	var b strings.Builder
	writeDumps(&b, v, compact)
	return b.String()
}

func writeDumps(b *strings.Builder, v any, compact bool) {
	item, kv := ", ", ": "
	if compact {
		item, kv = ",", ":"
	}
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
		writeJSONString(b, x)
	case pyInt:
		b.WriteString(string(x))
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
	case []any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteString(item)
			}
			writeDumps(b, e, compact)
		}
		b.WriteByte(']')
	case *Dict:
		b.WriteByte('{')
		for i, k := range x.keys {
			if i > 0 {
				b.WriteString(item)
			}
			writeJSONString(b, k)
			b.WriteString(kv)
			writeDumps(b, x.vals[k], compact)
		}
		b.WriteByte('}')
	}
}

// writeJSONString writes s as Python's json module does with ensure_ascii: every character
// outside ASCII as \uXXXX (a surrogate pair above U+FFFF).
func writeJSONString(b *strings.Builder, s string) {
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
			case r < 0x20:
				fmt.Fprintf(b, `\u%04x`, r)
			case r < 0x80:
				b.WriteRune(r)
			case r > 0xFFFF:
				r -= 0x10000
				fmt.Fprintf(b, `\u%04x\u%04x`, 0xD800+(r>>10), 0xDC00+(r&0x3FF))
			default:
				fmt.Fprintf(b, `\u%04x`, r)
			}
		}
	}
	b.WriteByte('"')
}

// pyUnquote is Python's urllib.parse.unquote: each run of %XX escapes is decoded as UTF-8, an
// invalid sequence becoming U+FFFD as Python's "replace" error handler does.
func pyUnquote(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var out strings.Builder
	var run []byte
	flush := func() {
		if len(run) > 0 {
			out.WriteString(decodeUTF8Replace(run))
			run = run[:0]
		}
	}
	for i := 0; i < len(s); {
		if s[i] == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			n, _ := strconv.ParseUint(s[i+1:i+3], 16, 8)
			run = append(run, byte(n))
			i += 3
			continue
		}
		flush()
		out.WriteByte(s[i])
		i++
	}
	flush()
	return out.String()
}

func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

// decodeUTF8Replace decodes b as Python's bytes.decode("utf-8", "replace") does: one U+FFFD for
// each maximal invalid subpart.
func decodeUTF8Replace(b []byte) string {
	var out strings.Builder
	for i := 0; i < len(b); {
		if r, n := utf8.DecodeRune(b[i:]); r != utf8.RuneError || n > 1 {
			out.WriteRune(r)
			i += n
			continue
		}
		// Invalid: skip the lead byte and any continuation bytes that could still have
		// completed it.
		lead := b[i]
		need, lo, hi := 0, byte(0x80), byte(0xBF)
		switch {
		case lead >= 0xC2 && lead <= 0xDF:
			need = 1
		case lead == 0xE0:
			need, lo = 2, 0xA0
		case lead >= 0xE1 && lead <= 0xEC, lead == 0xEE, lead == 0xEF:
			need = 2
		case lead == 0xED:
			need, hi = 2, 0x9F
		case lead == 0xF0:
			need, lo = 3, 0x90
		case lead >= 0xF1 && lead <= 0xF3:
			need = 3
		case lead == 0xF4:
			need, hi = 3, 0x8F
		}
		j := i + 1
		for k := 0; k < need && j < len(b); k++ {
			c := b[j]
			if k > 0 {
				lo, hi = 0x80, 0xBF
			}
			if c < lo || c > hi {
				break
			}
			j++
		}
		out.WriteRune(utf8.RuneError)
		i = j
	}
	return out.String()
}

// smartEscape is the SDK's smart_escape: every byte outside [a-zA-Z0-9_.-/:] as %XX.
func smartEscape(s string) string {
	var b bytes.Buffer
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			c == '_' || c == '.' || c == '-' || c == '/' || c == ':' {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}
