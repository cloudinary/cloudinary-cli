package cldurl

import (
	"encoding/json"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// The Python SDK is the reference for every URL this package builds, and much of
// its behaviour comes from Python's own rules for values: what is true, how a
// value prints, when two values are equal. The helpers in this file reproduce
// those rules for the values an Options map can hold: nil (None), bool,
// json.Number, int, int64, float64, string, []any, []string and map[string]any.

// errPy returns the USAGE error that stands for an exception the SDK raises.
func errPy(message, fix string) error {
	e := clierr.New(clierr.Usage, message)
	e.Fix = clierr.Sentence(fix)
	return e
}

// errType stands for the SDK's TypeError and AttributeError cases: an option
// whose value has the wrong type.
func errType(option, want string) error {
	return errPy("option "+option+" must be "+want, "Pass "+option+" as "+want)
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
	case json.Number, int, int64, float64:
		f, _ := numberValue(x)
		return f != 0
	case []any:
		return len(x) > 0
	case []string:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}

// eqZero is Python's v == 0: true for False and for any number equal to zero.
func eqZero(v any) bool {
	switch x := v.(type) {
	case bool:
		return !x
	case json.Number, int, int64, float64:
		f, _ := numberValue(x)
		return f == 0
	}
	return false
}

// eqStr is Python's v == s for a string s.
func eqStr(v any, s string) bool {
	x, ok := v.(string)
	return ok && x == s
}

// isNumber reports whether v is a Python Number (bool included).
func isNumber(v any) bool {
	switch v.(type) {
	case bool, json.Number, int, int64, float64:
		return true
	}
	return false
}

// numberValue returns the value of a number as a float64.
func numberValue(v any) (float64, bool) {
	switch x := v.(type) {
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case json.Number:
		f, err := strconv.ParseFloat(string(x), 64)
		return f, err == nil
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case float64:
		return x, true
	}
	return 0, false
}

// isIntLiteral reports whether v is a Python int (bool included): a JSON number
// written without a fraction or exponent counts, as Python's json decodes it so.
func isIntLiteral(v any) bool {
	switch x := v.(type) {
	case bool, int, int64:
		return true
	case json.Number:
		return !strings.ContainsAny(string(x), ".eE")
	}
	return false
}

// pyStr is Python's str(v).
func pyStr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case bool:
		if x {
			return "True"
		}
		return "False"
	case string:
		return x
	case json.Number:
		// Python's json writes floats with repr, so the literal is str's output.
		return string(x)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return pyFloatRepr(x)
	case []string:
		items := make([]any, len(x))
		for i, s := range x {
			items[i] = s
		}
		return pyStr(items)
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = pyRepr(e)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case map[string]any:
		// Python keeps insertion order; a Go map has none, so keys are sorted.
		keys := sortedKeys(x)
		parts := make([]string, len(keys))
		for i, k := range keys {
			parts[i] = pyRepr(k) + ": " + pyRepr(x[k])
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	return ""
}

// pyRepr is Python's repr(v).
func pyRepr(v any) string {
	s, ok := v.(string)
	if !ok {
		return pyStr(v)
	}
	quote := byte('\'')
	if strings.Contains(s, "'") && !strings.Contains(s, "\"") {
		quote = '"'
	}
	var b strings.Builder
	b.WriteByte(quote)
	for _, r := range s {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case r == rune(quote):
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20 || r == 0x7f:
			b.WriteString(`\x` + hex2(byte(r)))
		case !unicode.IsPrint(r) && r != ' ':
			if r < 0x10000 {
				b.WriteString(`\u` + strconv.FormatInt(int64(r)+0x10000, 16)[1:])
			} else {
				b.WriteString(`\U` + strconv.FormatInt(int64(r)+0x100000000, 16)[1:])
			}
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte(quote)
	return b.String()
}

func hex2(c byte) string {
	const digits = "0123456789abcdef"
	return string([]byte{digits[c>>4], digits[c&15]})
}

// pyFloatRepr is Python's repr(float): the shortest round-trip digits, in
// fixed notation for exponents from -4 to 15 and with ".0" on whole numbers.
func pyFloatRepr(f float64) string {
	switch {
	case math.IsNaN(f):
		return "nan"
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	}
	e := strconv.FormatFloat(f, 'e', -1, 64)
	exp, _ := strconv.Atoi(e[strings.IndexByte(e, 'e')+1:])
	if exp < -4 || exp >= 16 {
		return e
	}
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

// pyInt is Python's int(v) for the values _ensure_int converts: strings of
// digits (with surrounding space, a sign and underscores between digits) and
// floats, truncated.
func pyInt(v any) (int64, bool) {
	switch x := v.(type) {
	case string:
		s := strings.TrimSpace(x)
		sign := int64(1)
		if s != "" && (s[0] == '+' || s[0] == '-') {
			if s[0] == '-' {
				sign = -1
			}
			s = s[1:]
		}
		if s == "" || s[0] == '_' || s[len(s)-1] == '_' || strings.Contains(s, "__") {
			return 0, false
		}
		s = strings.ReplaceAll(s, "_", "")
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return 0, false
		}
		return sign * n, true
	case bool, int, int64, json.Number, float64:
		if isIntLiteral(x) {
			switch y := x.(type) {
			case bool:
				if y {
					return 1, true
				}
				return 0, true
			case int:
				return int64(y), true
			case int64:
				return y, true
			case json.Number:
				n, err := y.Int64()
				return n, err == nil
			}
		}
		f, ok := numberValue(x)
		if !ok || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return int64(f), true
	}
	return 0, false
}

// isSpace is Python's str.isspace().
func isSpace(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

// buildArray is the SDK's build_array.
func buildArray(v any) []any {
	switch x := v.(type) {
	case nil:
		return nil
	case []any:
		return x
	case []string:
		out := make([]any, len(x))
		for i, s := range x {
			out[i] = s
		}
		return out
	}
	return []any{v}
}

// joinStrings is Python's sep.join(items), which accepts only strings.
func joinStrings(items []any, sep, option string) (string, error) {
	parts := make([]string, len(items))
	for i, it := range items {
		s, ok := it.(string)
		if !ok {
			return "", errType(option, "a string or a list of strings")
		}
		parts[i] = s
	}
	return strings.Join(parts, sep), nil
}

// pyOr is Python's a or b.
func pyOr(a, b any) any {
	if truthy(a) {
		return a
	}
	return b
}

// pop is Python's d.pop(key, def).
func pop(d map[string]any, key string, def any) any {
	if v, ok := d[key]; ok {
		delete(d, key)
		return v
	}
	return def
}

// get is Python's d.get(key, def).
func get(d map[string]any, key string, def any) any {
	if v, ok := d[key]; ok {
		return v
	}
	return def
}

func copyMap(d map[string]any) map[string]any {
	out := make(map[string]any, len(d))
	for k, v := range d {
		out[k] = v
	}
	return out
}

func sortedKeys(d map[string]any) []string {
	keys := make([]string, 0, len(d))
	for k := range d {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// pyUnquote is Python's urllib.parse.unquote: %XX sequences become bytes, and
// each run of them is decoded as UTF-8 with invalid bytes replaced.
func pyUnquote(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var out strings.Builder
	var run []byte
	flush := func() {
		for len(run) > 0 {
			r, size := utf8.DecodeRune(run)
			out.WriteRune(r)
			run = run[size:]
		}
	}
	for i := 0; i < len(s); {
		if s[i] == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			run = append(run, unhex(s[i+1])<<4|unhex(s[i+2]))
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
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}

func unhex(c byte) byte {
	switch {
	case '0' <= c && c <= '9':
		return c - '0'
	case 'a' <= c && c <= 'f':
		return c - 'a' + 10
	}
	return c - 'A' + 10
}

// smartEscape is the SDK's smart_escape: every run of bytes that unsafe
// matches becomes %XX for each byte, upper case.
func smartEscape(s string, unsafe func(byte) bool) string {
	const digits = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if unsafe(c) {
			b.WriteByte('%')
			b.WriteByte(digits[c>>4])
			b.WriteByte(digits[c&15])
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

// unsafeDefault is the complement of smart_escape's default safe set
// [a-zA-Z0-9_.\-/:].
func unsafeDefault(c byte) bool {
	switch {
	case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		return false
	}
	return !strings.ContainsRune("_.-/:", rune(c))
}

// unsafeCommaSlash is the set [,/] the SDK escapes in overlay text first.
func unsafeCommaSlash(c byte) bool { return c == ',' || c == '/' }

// unsafeAuthToken is auth_token.AUTH_TOKEN_UNSAFE_RE: these ASCII characters
// only, so bytes outside ASCII pass through.
func unsafeAuthToken(c byte) bool {
	return c < 0x80 && strings.ContainsRune(" \"#%&'/:;<=>?@[\\]^`{|}~", rune(c))
}
