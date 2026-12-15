package style

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Display width: how many terminal columns text takes. Width never under-counts: a rune it
// cannot classify counts as two columns, a format character as one, and a rune drawn as an
// emoji with U+FE0F after it as two, so text measured to fit always fits. (Visible writes most
// format characters out as text anyway; the ones it keeps, the joiner and the tags of emoji,
// count as nothing, since the emoji around them are counted on their own.)

// RuneWidth is the number of columns r takes on a terminal when it stands alone: 0 for
// combining marks, variation selectors, the zero-width joiner U+200D and the tag characters
// of emoji flags; 1 for the other format characters (Cf: the soft hyphen, which terminals
// draw, and the bidirectional and zero-width controls, which some draw as a box); 2 for East
// Asian wide and fullwidth characters and the common emoji ranges; 2 for a rune it cannot
// classify (unassigned, private use, a control character, an invalid byte); and 1 for
// everything else. Width, Head and Tail also count a rune of width 1 followed by U+FE0F (a text
// symbol asked to be drawn as an emoji, such as a heart followed by U+FE0F) as two.
func RuneWidth(r rune) int {
	switch {
	case r == utf8.RuneError:
		return 2
	case r < 0x20 || r >= 0x7f && r < 0xa0:
		return 2 // a control character: never printed as is by cld (Visible), counted wide
	case r < 0x7f:
		return 1
	case r == zwj || isTag(r):
		return 0
	case unicode.Is(unicode.Cf, r):
		return 1
	case unicode.In(r, unicode.Mn, unicode.Me):
		return 0
	case wide(r):
		return 2
	case unicode.In(r, unicode.Co, unicode.Cs) || !assigned(r):
		return 2
	}
	return 1
}

// emojiPresentation is U+FE0F, the variation selector that asks for the emoji form of the
// symbol before it: terminals then draw that symbol two columns wide.
const emojiPresentation = 0xFE0F

// widthBefore is the width of r when rest follows it: RuneWidth, except that a rune of width
// 1 followed by U+FE0F is two.
func widthBefore(r rune, rest string) int {
	w := RuneWidth(r)
	if w == 1 && runeAt(rest, 0) == emojiPresentation {
		return 2
	}
	return w
}

// assigned reports whether r is an assigned character.
func assigned(r rune) bool {
	return unicode.In(r, unicode.L, unicode.M, unicode.N, unicode.P, unicode.S, unicode.Zs, unicode.Zl, unicode.Zp)
}

// wideRanges are the East Asian Wide (W) and Fullwidth (F) ranges and the emoji presented wide
// by default, in order. A few narrow runes inside them count as wide, which over-counts.
var wideRanges = [][2]rune{
	{0x1100, 0x115F}, {0x231A, 0x231B}, {0x2329, 0x232A}, {0x23E9, 0x23EC}, {0x23F0, 0x23F0},
	{0x23F3, 0x23F3}, {0x25FD, 0x25FE}, {0x2614, 0x2615}, {0x2648, 0x2653}, {0x267F, 0x267F},
	{0x2693, 0x2693}, {0x26A1, 0x26A1}, {0x26AA, 0x26AB}, {0x26BD, 0x26BE}, {0x26C4, 0x26C5},
	{0x26CE, 0x26CE}, {0x26D4, 0x26D4}, {0x26EA, 0x26EA}, {0x26F2, 0x26F3}, {0x26F5, 0x26F5},
	{0x26FA, 0x26FA}, {0x26FD, 0x26FD}, {0x2705, 0x2705}, {0x270A, 0x270B}, {0x2728, 0x2728},
	{0x274C, 0x274C}, {0x274E, 0x274E}, {0x2753, 0x2755}, {0x2757, 0x2757}, {0x2795, 0x2797},
	{0x27B0, 0x27B0}, {0x27BF, 0x27BF}, {0x2B1B, 0x2B1C}, {0x2B50, 0x2B50}, {0x2B55, 0x2B55},
	{0x2E80, 0x303E}, {0x3041, 0x33FF}, {0x3400, 0x4DBF}, {0x4E00, 0x9FFF}, {0xA000, 0xA4CF},
	{0xA960, 0xA97F}, {0xAC00, 0xD7A3}, {0xF900, 0xFAFF}, {0xFE10, 0xFE19}, {0xFE30, 0xFE6F},
	{0xFF00, 0xFF60}, {0xFFE0, 0xFFE6}, {0x16FE0, 0x16FE4}, {0x17000, 0x18CFF}, {0x1B000, 0x1B2FF},
	{0x1F004, 0x1F004}, {0x1F0CF, 0x1F0CF}, {0x1F18E, 0x1F18E}, {0x1F191, 0x1F19A},
	{0x1F200, 0x1F2FF}, {0x1F300, 0x1F64F}, {0x1F680, 0x1F6FF}, {0x1F7E0, 0x1F7EB},
	{0x1F900, 0x1F9FF}, {0x1FA70, 0x1FAFF}, {0x20000, 0x2FFFD}, {0x30000, 0x3FFFD},
}

// wide reports whether r is in wideRanges.
func wide(r rune) bool { return inRanges(r, wideRanges) }

// inRanges reports whether r is in one of ranges, which are sorted and do not overlap.
func inRanges(r rune, ranges [][2]rune) bool {
	lo, hi := 0, len(ranges)
	for lo < hi {
		m := (lo + hi) / 2
		switch {
		case r < ranges[m][0]:
			hi = m
		case r > ranges[m][1]:
			lo = m + 1
		default:
			return true
		}
	}
	return false
}

// Width is the number of columns s takes on a terminal: the sum of RuneWidth over its runes,
// an invalid byte counting two, and a rune of width 1 followed by U+FE0F counting two. Escape sequences are not skipped: measure text before styling
// it, or Strip it first.
func Width(s string) int {
	n := 0
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		n += widthBefore(r, s[i+size:])
		i += size
	}
	return n
}

// Head returns the longest start of s at most width columns wide. A zero-width rune (a
// combining mark) stays with the rune before it: it is kept when that rune is, so a sequence
// is never split from its base.
func Head(s string, width int) string {
	n := 0
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		w := widthBefore(r, s[i+size:])
		if w > 0 && n+w > width {
			return s[:i]
		}
		n += w
		i += size
	}
	return s
}

// Tail returns the longest end of s at most width columns wide that does not start with a
// zero-width rune cut from its base.
func Tail(s string, width int) string {
	n := 0
	start := len(s)
	for i := len(s); i > 0; {
		r, size := utf8.DecodeLastRuneInString(s[:i])
		w := widthBefore(r, s[i:])
		if n+w > width {
			break
		}
		n += w
		i -= size
		if w > 0 {
			start = i // the end from here starts with a base rune
		}
	}
	return s[start:]
}

// Visible returns s with every character that could drive a terminal or hide what the text
// says written out as text, so text from the server or from file names can do neither:
//
//   - each C0 control (U+0000 to U+001F, tab and newline included) and DEL as "\n", "\t", "\r"
//     or "\xNN" (for example "\x1b" and "\x07");
//   - each C1 control (U+0080 to U+009F) as "\u0085";
//   - each byte that is not valid UTF-8 as "\xNN";
//   - each format character (Unicode category Cf: the bidirectional controls U+202A to U+202E
//     and U+2066 to U+2069, U+061C, the zero-width characters U+200B to U+200F, U+2060 and
//     U+FEFF, the soft hyphen, U+180E and the rest) and the line and paragraph separators
//     U+2028 and U+2029 as "\u202e", or "\U000e0001" beyond U+FFFF.
//
// Two format characters are kept where emoji need them: the zero-width joiner U+200D between
// two emoji (as in a family or a rainbow flag), and the tag characters of a subdivision flag
// (U+1F3F4, then one to seven tags U+E0020 to U+E007E, then U+E007F). Everywhere else they are
// written out too. Everything else is kept, variation selectors included: accents, CJK and
// emoji are unchanged. Text with none of these is returned unchanged.
func Visible(s string) string {
	if !needsEscape(s) {
		return s
	}
	var b strings.Builder
	var base rune // the last rune that is not an emoji modifier, for the joiner rule
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			b.WriteString(`\x` + hex2(s[i]))
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\r':
			b.WriteString(`\r`)
		case r < 0x20 || r == 0x7f:
			b.WriteString(`\x` + hex2(byte(r)))
		case r >= 0x80 && r < 0xa0:
			b.WriteString(`\u00` + hex2(byte(r)))
		case r == zwj && emoji(base) && emoji(runeAt(s, i+size)):
			b.WriteString(s[i : i+size])
		case base == blackFlag && isTag(r):
			if n := flagTags(s[i:]); n > 0 {
				b.WriteString(s[i : i+n])
				i += n
				base = 0
				continue
			}
			b.WriteString(codePoint(r))
			base = 0
			i += size
			continue
		case formatChar(r):
			b.WriteString(codePoint(r))
		default:
			b.WriteString(s[i : i+size])
		}
		if !emojiModifier(r) {
			base = r
		}
		i += size
	}
	return b.String()
}

// The runes of the emoji rules: the zero-width joiner, the black flag that starts a
// subdivision flag, the tag characters and the cancel tag that ends them.
const (
	zwj       = 0x200D
	blackFlag = 0x1F3F4
	tagFirst  = 0xE0020
	tagLast   = 0xE007E
	cancelTag = 0xE007F
)

// formatChar reports whether r is written out by Visible beyond the controls: a format
// character (Cf) or a line or paragraph separator.
func formatChar(r rune) bool {
	return r == 0x2028 || r == 0x2029 || unicode.Is(unicode.Cf, r)
}

// isTag reports whether r is a tag character or the cancel tag.
func isTag(r rune) bool { return r >= tagFirst && r <= cancelTag }

// flagTags returns the length in bytes of the tags of a subdivision flag at the start of s:
// one to seven tags U+E0020 to U+E007E, then the cancel tag U+E007F. It returns 0 when s does
// not start with such a sequence.
func flagTags(s string) int {
	n := 0
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r >= tagFirst && r <= tagLast && n < 7:
			n++
		case r == cancelTag && n > 0:
			return i + size
		default:
			return 0
		}
		i += size
	}
	return 0
}

// runeAt is the rune at byte offset i of s, or 0 past its end.
func runeAt(s string, i int) rune {
	if i >= len(s) {
		return 0
	}
	r, _ := utf8.DecodeRuneInString(s[i:])
	return r
}

// emojiModifier reports whether r modifies the emoji before it rather than standing alone: a
// variation selector, the combining keycap or a tag character. The joiner rule looks past
// them to the emoji they modify.
func emojiModifier(r rune) bool {
	return r == 0xFE0E || r == 0xFE0F || r == 0x20E3 || isTag(r)
}

// emojiRanges are the ranges emoji are drawn from, in order: the symbols and pictographs that
// take an emoji presentation, and the emoji blocks (skin tones included).
var emojiRanges = [][2]rune{
	{0x00A9, 0x00A9}, {0x00AE, 0x00AE}, {0x203C, 0x203C}, {0x2049, 0x2049}, {0x2122, 0x2122},
	{0x2139, 0x2139}, {0x2190, 0x21FF}, {0x2300, 0x23FF}, {0x24C2, 0x24C2}, {0x25A0, 0x25FF},
	{0x2600, 0x27BF}, {0x2934, 0x2935}, {0x2B00, 0x2BFF}, {0x3030, 0x3030}, {0x303D, 0x303D},
	{0x3297, 0x3297}, {0x3299, 0x3299}, {0x1F000, 0x1FAFF},
}

// emoji reports whether r is in emojiRanges.
func emoji(r rune) bool { return inRanges(r, emojiRanges) }

// codePoint is r written out as "\uXXXX", or "\UXXXXXXXX" beyond U+FFFF, in lower case.
func codePoint(r rune) string {
	h := strconv.FormatUint(uint64(r), 16)
	if r > 0xFFFF {
		return `\U` + strings.Repeat("0", 8-len(h)) + h
	}
	return `\u` + strings.Repeat("0", 4-len(h)) + h
}

// needsEscape reports whether Visible may change s: it holds a control, an invalid byte, a
// format character or a separator.
func needsEscape(s string) bool {
	for i := 0; i < len(s); {
		c := s[i]
		if c < 0x20 || c == 0x7f {
			return true
		}
		if c < 0x80 {
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 || r < 0xa0 || formatChar(r) {
			return true
		}
		i += size
	}
	return false
}

// hex2 is b as two lower-case hexadecimal digits.
func hex2(b byte) string {
	h := strconv.FormatUint(uint64(b), 16)
	if len(h) == 1 {
		return "0" + h
	}
	return h
}
