package config

import (
	"bytes"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// This file reads the old CLI's config file as an ordered list of members and writes the bytes
// the old CLI's json.dump(obj, f, indent=2) would write for the same mapping. The old CLI parses
// the whole file with Python's json module, changes one key of the resulting dict and dumps every
// value again, so the writer here models Python's parser and dumper rather than Go's.

// Member is one member of the config file's top-level object.
type Member struct {
	// Key is the member's name, decoded. A lone UTF-16 surrogate escape decodes to U+FFFD here;
	// the writer keeps the original code point.
	Key string
	// Raw is the member's value exactly as it is in the file, or the JSON written for it when it
	// was set by Set.
	Raw []byte
	// IsString reports whether the value is a JSON string; Str is then its decoded text.
	IsString bool
	Str      string
}

// Doc is the config file as Python's json.load then dict see it: members in file order, a
// duplicated key keeping its first place and its last value. Values of any JSON type are kept.
type Doc struct {
	members []docMember
	index   map[string]int // canonical key (its Python-escaped form) to position in members
}

type docMember struct {
	key   pyValue // a string value
	canon string
	raw   []byte
	val   pyValue
}

// Value kinds as Python's json module sees them.
const (
	kindString = iota
	kindNumber // num holds the text Python's json.dump writes
	kindTrue
	kindFalse
	kindNull
	kindObject
	kindArray
)

// pyValue is a parsed JSON value. Strings are kept as code points, so a lone surrogate escape
// survives a round trip as it does in Python.
type pyValue struct {
	kind  int
	str   []rune
	num   string
	keys  []pyValue // object member names, deduplicated as a dict would
	vals  []pyValue
	items []pyValue
}

func newDoc() *Doc { return &Doc{index: map[string]int{}} }

// notObject is the IO error for content that is not one JSON object.
func notObject(path string) *clierr.Error {
	e := clierr.New(clierr.IO, "The saved configurations file "+path+" is not a JSON object.")
	e.Fix = "Check " + path + " is a JSON object of names to cloudinary:// addresses; cld did not change it."
	return e
}

// parseDoc parses the content of the config file at path (named in errors). Zero bytes are an
// empty Doc, as the old CLI reads them. Anything Python's json.loads would refuse, any top-level
// value that is not an object, and content that is not UTF-8, is IO.
func parseDoc(path string, data []byte) (*Doc, error) {
	d := newDoc()
	if len(data) == 0 {
		return d, nil
	}
	if !utf8.Valid(data) {
		return nil, notObject(path)
	}
	p := &pyParser{data: data}
	p.skipSpace()
	if p.pos >= len(data) || data[p.pos] != '{' {
		return nil, notObject(path)
	}
	p.pos++
	p.skipSpace()
	if p.peek() == '}' {
		p.pos++
	} else {
		for {
			p.skipSpace()
			if p.peek() != '"' {
				return nil, notObject(path)
			}
			key, ok := p.parseString()
			if !ok {
				return nil, notObject(path)
			}
			p.skipSpace()
			if p.peek() != ':' {
				return nil, notObject(path)
			}
			p.pos++
			p.skipSpace()
			start := p.pos
			val, ok := p.parseValue(0)
			if !ok {
				return nil, notObject(path)
			}
			raw := bytes.Clone(data[start:p.pos])
			d.put(key, raw, val)
			p.skipSpace()
			c := p.peek()
			p.pos++
			if c == '}' {
				break
			}
			if c != ',' {
				return nil, notObject(path)
			}
		}
	}
	p.skipSpace()
	if p.pos != len(data) {
		return nil, notObject(path)
	}
	return d, nil
}

// put sets key to val, keeping the key's first place when it is already there.
func (d *Doc) put(key pyValue, raw []byte, val pyValue) {
	canon := string(appendPyString(nil, key.str))
	if i, ok := d.index[canon]; ok {
		d.members[i].raw, d.members[i].val = raw, val
		return
	}
	d.index[canon] = len(d.members)
	d.members = append(d.members, docMember{key: key, canon: canon, raw: raw, val: val})
}

func canonKey(name string) string { return string(appendPyString(nil, []rune(name))) }

func stringValue(s string) ([]byte, pyValue) {
	v := pyValue{kind: kindString, str: []rune(s)}
	return appendPyString(nil, v.str), v
}

func (m docMember) public() Member {
	out := Member{Key: string(m.key.str), Raw: bytes.Clone(m.raw)}
	if m.val.kind == kindString {
		out.IsString, out.Str = true, string(m.val.str)
	}
	return out
}

// Members returns the members in file order.
func (d *Doc) Members() []Member {
	out := make([]Member, len(d.members))
	for i, m := range d.members {
		out[i] = m.public()
	}
	return out
}

// Bytes returns what the old CLI's json.dump(obj, f, indent=2) writes for the Doc: every value
// dumped again as Python dumps it, two-space indentation, no trailing newline.
func (d *Doc) Bytes() []byte {
	if len(d.members) == 0 {
		return []byte("{}")
	}
	b := []byte("{\n")
	for i, m := range d.members {
		if i > 0 {
			b = append(b, ",\n"...)
		}
		b = append(b, "  "...)
		b = appendPyString(b, m.key.str)
		b = append(b, ": "...)
		b = appendPyValue(b, m.val, 1)
	}
	return append(b, "\n}"...)
}

// appendPyValue appends v as json.dump(indent=2) writes it at the given nesting level.
func appendPyValue(b []byte, v pyValue, level int) []byte {
	switch v.kind {
	case kindString:
		return appendPyString(b, v.str)
	case kindNumber:
		return append(b, v.num...)
	case kindTrue:
		return append(b, "true"...)
	case kindFalse:
		return append(b, "false"...)
	case kindNull:
		return append(b, "null"...)
	case kindArray:
		if len(v.items) == 0 {
			return append(b, "[]"...)
		}
		b = append(b, '[')
		for i, it := range v.items {
			if i > 0 {
				b = append(b, ',')
			}
			b = appendIndent(b, level+1)
			b = appendPyValue(b, it, level+1)
		}
		b = appendIndent(b, level)
		return append(b, ']')
	default: // kindObject
		if len(v.keys) == 0 {
			return append(b, "{}"...)
		}
		b = append(b, '{')
		for i, k := range v.keys {
			if i > 0 {
				b = append(b, ',')
			}
			b = appendIndent(b, level+1)
			b = appendPyString(b, k.str)
			b = append(b, ": "...)
			b = appendPyValue(b, v.vals[i], level+1)
		}
		b = appendIndent(b, level)
		return append(b, '}')
	}
}

func appendIndent(b []byte, level int) []byte {
	b = append(b, '\n')
	for range level {
		b = append(b, "  "...)
	}
	return b
}

const hexDigits = "0123456789abcdef"

// appendPyString appends s quoted as Python's json.dumps(ensure_ascii=True) does: printable
// ASCII as it is (including &, <, > and /), the short escapes for " \ \n \r \t \b \f, and
// everything else as lowercase \uXXXX, astral code points as a surrogate pair.
func appendPyString(b []byte, s []rune) []byte {
	b = append(b, '"')
	for _, r := range s {
		switch {
		case r == '"':
			b = append(b, `\"`...)
		case r == '\\':
			b = append(b, `\\`...)
		case r == '\n':
			b = append(b, `\n`...)
		case r == '\r':
			b = append(b, `\r`...)
		case r == '\t':
			b = append(b, `\t`...)
		case r == '\b':
			b = append(b, `\b`...)
		case r == '\f':
			b = append(b, `\f`...)
		case r >= 0x20 && r <= 0x7e:
			b = append(b, byte(r))
		case r > 0xffff:
			r -= 0x10000
			b = appendU(b, 0xd800+(r>>10))
			b = appendU(b, 0xdc00+(r&0x3ff))
		default:
			b = appendU(b, r)
		}
	}
	return append(b, '"')
}

func appendU(b []byte, r rune) []byte {
	return append(b, '\\', 'u', hexDigits[r>>12&0xf], hexDigits[r>>8&0xf], hexDigits[r>>4&0xf], hexDigits[r&0xf])
}

// pyParser parses JSON as Python's json.loads does with its defaults: strict strings (no raw
// control characters), NaN, Infinity and -Infinity accepted, a surrogate pair of escapes joined.
type pyParser struct {
	data []byte
	pos  int
}

// maxDepth bounds nesting so a hostile file cannot exhaust the stack.
const maxDepth = 500

func (p *pyParser) peek() byte {
	if p.pos < len(p.data) {
		return p.data[p.pos]
	}
	return 0
}

func (p *pyParser) skipSpace() {
	for p.pos < len(p.data) {
		switch p.data[p.pos] {
		case ' ', '\t', '\n', '\r':
			p.pos++
		default:
			return
		}
	}
}

func (p *pyParser) literal(word string) bool {
	if bytes.HasPrefix(p.data[p.pos:], []byte(word)) {
		p.pos += len(word)
		return true
	}
	return false
}

func (p *pyParser) parseValue(depth int) (pyValue, bool) {
	if depth > maxDepth {
		return pyValue{}, false
	}
	switch c := p.peek(); {
	case c == '"':
		return p.parseString()
	case c == '{':
		return p.parseObject(depth)
	case c == '[':
		return p.parseArray(depth)
	case p.literal("true"):
		return pyValue{kind: kindTrue}, true
	case p.literal("false"):
		return pyValue{kind: kindFalse}, true
	case p.literal("null"):
		return pyValue{kind: kindNull}, true
	case p.literal("NaN"):
		return pyValue{kind: kindNumber, num: "NaN"}, true
	case p.literal("Infinity"):
		return pyValue{kind: kindNumber, num: "Infinity"}, true
	case p.literal("-Infinity"):
		return pyValue{kind: kindNumber, num: "-Infinity"}, true
	case c == '-' || (c >= '0' && c <= '9'):
		return p.parseNumber()
	}
	return pyValue{}, false
}

func (p *pyParser) parseObject(depth int) (pyValue, bool) {
	p.pos++ // {
	v := pyValue{kind: kindObject}
	index := map[string]int{}
	p.skipSpace()
	if p.peek() == '}' {
		p.pos++
		return v, true
	}
	for {
		p.skipSpace()
		if p.peek() != '"' {
			return pyValue{}, false
		}
		k, ok := p.parseString()
		if !ok {
			return pyValue{}, false
		}
		p.skipSpace()
		if p.peek() != ':' {
			return pyValue{}, false
		}
		p.pos++
		p.skipSpace()
		val, ok := p.parseValue(depth + 1)
		if !ok {
			return pyValue{}, false
		}
		canon := string(appendPyString(nil, k.str))
		if i, dup := index[canon]; dup {
			v.vals[i] = val
		} else {
			index[canon] = len(v.keys)
			v.keys = append(v.keys, k)
			v.vals = append(v.vals, val)
		}
		p.skipSpace()
		c := p.peek()
		p.pos++
		if c == '}' {
			return v, true
		}
		if c != ',' {
			return pyValue{}, false
		}
	}
}

func (p *pyParser) parseArray(depth int) (pyValue, bool) {
	p.pos++ // [
	v := pyValue{kind: kindArray}
	p.skipSpace()
	if p.peek() == ']' {
		p.pos++
		return v, true
	}
	for {
		p.skipSpace()
		it, ok := p.parseValue(depth + 1)
		if !ok {
			return pyValue{}, false
		}
		v.items = append(v.items, it)
		p.skipSpace()
		c := p.peek()
		p.pos++
		if c == ']' {
			return v, true
		}
		if c != ',' {
			return pyValue{}, false
		}
	}
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// parseNumber reads -?(0|[1-9]\d*)(\.\d+)?([eE][-+]?\d+)? as Python's scanner does: without a
// fraction or exponent it is an int, else a float.
func (p *pyParser) parseNumber() (pyValue, bool) {
	start := p.pos
	if p.peek() == '-' {
		p.pos++
	}
	switch c := p.peek(); {
	case c == '0':
		p.pos++
	case c >= '1' && c <= '9':
		for isDigit(p.peek()) {
			p.pos++
		}
	default:
		return pyValue{}, false
	}
	isFloat := false
	if p.peek() == '.' && p.pos+1 < len(p.data) && isDigit(p.data[p.pos+1]) {
		isFloat = true
		p.pos++
		for isDigit(p.peek()) {
			p.pos++
		}
	}
	if c := p.peek(); c == 'e' || c == 'E' {
		q := p.pos + 1
		if q < len(p.data) && (p.data[q] == '+' || p.data[q] == '-') {
			q++
		}
		if q < len(p.data) && isDigit(p.data[q]) {
			isFloat = true
			p.pos = q
			for isDigit(p.peek()) {
				p.pos++
			}
		}
	}
	text := string(p.data[start:p.pos])
	if !isFloat {
		// Python's int repr: the same digits, except that -0 is 0.
		if text == "-0" {
			text = "0"
		}
		return pyValue{kind: kindNumber, num: text}, true
	}
	// The grammar is already checked, so the only error is out of range, where ParseFloat
	// returns ±Inf (Python's float() gives inf too) or ±0 for an underflow.
	f, _ := strconv.ParseFloat(text, 64)
	return pyValue{kind: kindNumber, num: pyFloatRepr(f)}, true
}

// pyFloatRepr returns Python's repr of f, which json.dump writes for a float: the shortest
// digits that round-trip, positional when the decimal exponent is in [-4, 16), with ".0" added
// to an integral value, else d.ddde+XX with at least two exponent digits.
func pyFloatRepr(f float64) string {
	switch {
	case f != f:
		return "NaN"
	case f > 1.7976931348623157e308:
		return "Infinity"
	case f < -1.7976931348623157e308:
		return "-Infinity"
	}
	e := strconv.FormatFloat(f, 'e', -1, 64) // -d.ddde±XX
	sign := ""
	if e[0] == '-' {
		sign, e = "-", e[1:]
	}
	mant, expText, _ := strings.Cut(e, "e")
	digits := strings.Replace(mant, ".", "", 1)
	exp, _ := strconv.Atoi(expText)
	decpt := exp + 1 // value = 0.digits * 10^decpt
	if decpt <= -4 || decpt > 16 {
		m := digits[:1]
		if len(digits) > 1 {
			m += "." + digits[1:]
		}
		x := decpt - 1
		xs := "+"
		if x < 0 {
			xs, x = "-", -x
		}
		xd := strconv.Itoa(x)
		if len(xd) < 2 {
			xd = "0" + xd
		}
		return sign + m + "e" + xs + xd
	}
	switch {
	case decpt <= 0:
		return sign + "0." + strings.Repeat("0", -decpt) + digits
	case decpt >= len(digits):
		return sign + digits + strings.Repeat("0", decpt-len(digits)) + ".0"
	default:
		return sign + digits[:decpt] + "." + digits[decpt:]
	}
}

// parseString reads a JSON string as Python's scanstring does in strict mode.
func (p *pyParser) parseString() (pyValue, bool) {
	p.pos++ // opening quote
	var out []rune
	for {
		if p.pos >= len(p.data) {
			return pyValue{}, false
		}
		c := p.data[p.pos]
		switch {
		case c == '"':
			p.pos++
			return pyValue{kind: kindString, str: out}, true
		case c < 0x20:
			return pyValue{}, false
		case c == '\\':
			if p.pos+1 >= len(p.data) {
				return pyValue{}, false
			}
			esc := p.data[p.pos+1]
			p.pos += 2
			switch esc {
			case '"', '\\', '/':
				out = append(out, rune(esc))
			case 'b':
				out = append(out, '\b')
			case 'f':
				out = append(out, '\f')
			case 'n':
				out = append(out, '\n')
			case 'r':
				out = append(out, '\r')
			case 't':
				out = append(out, '\t')
			case 'u':
				r, ok := p.hex4()
				if !ok {
					return pyValue{}, false
				}
				if r >= 0xd800 && r <= 0xdbff && bytes.HasPrefix(p.data[p.pos:], []byte(`\u`)) {
					save := p.pos
					p.pos += 2
					lo, ok := p.hex4()
					if ok && lo >= 0xdc00 && lo <= 0xdfff {
						r = 0x10000 + (r-0xd800)<<10 + (lo - 0xdc00)
					} else {
						p.pos = save
					}
				}
				out = append(out, r)
			default:
				return pyValue{}, false
			}
		case c < utf8.RuneSelf:
			out = append(out, rune(c))
			p.pos++
		default:
			r, size := utf8.DecodeRune(p.data[p.pos:])
			out = append(out, r)
			p.pos += size
		}
	}
}

func (p *pyParser) hex4() (rune, bool) {
	if p.pos+4 > len(p.data) {
		return 0, false
	}
	v, err := strconv.ParseUint(string(p.data[p.pos:p.pos+4]), 16, 32)
	if err != nil {
		return 0, false
	}
	p.pos += 4
	return rune(v), true
}
