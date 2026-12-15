package style

import (
	"strings"
	"testing"
)

func TestWidth(t *testing.T) {
	t.Parallel()
	for s, want := range map[string]int{
		"":                      0,
		"abc":                   3,
		"日本語のファイル名":             18,
		"ｆｕｌｌ":                  8, // fullwidth Latin
		strings.Repeat("é", 5): 5, // combining acute: zero width
		"a\u200db":              2, // zero-width joiner
		"🎉":                     2,
		"…":                     1,
		"é":                     1,
		"\x1b":                  2, // a control: counted wide, never under-counted
		"\xff":                  2, // an invalid byte
		"\U000E0100":            0, // a variation selector (Mn)
		"":                     2, // private use: cannot classify
		string(rune(0x0378)):    2, // unassigned
		"한국어":                   6,
		"ABC日本":                 7,
	} {
		if got := Width(s); got != want {
			t.Errorf("Width(%q) = %d, want %d", s, got, want)
		}
	}
}

func TestHeadTail(t *testing.T) {
	t.Parallel()
	acc := strings.Repeat("é", 5)
	for _, c := range []struct {
		s          string
		w          int
		head, tail string
	}{
		{"abcdef", 3, "abc", "def"},
		{"日本語の", 5, "日本", "語の"},
		{"日本語の", 4, "日本", "語の"},
		{acc, 2, "éé", "éé"},
		{acc, 0, "", ""},
		{"abc", 10, "abc", "abc"},
	} {
		if got := Head(c.s, c.w); got != c.head || Width(got) > c.w {
			t.Errorf("Head(%q, %d) = %q, want %q", c.s, c.w, got, c.head)
		}
		if got := Tail(c.s, c.w); got != c.tail || Width(got) > c.w {
			t.Errorf("Tail(%q, %d) = %q, want %q", c.s, c.w, got, c.tail)
		}
	}
}

// TestVisible: every C0 control, DEL, C1 control and invalid byte is written out as text;
// nothing else changes.
func TestVisible(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"plain 日本 é":            "plain 日本 é",
		"a\nb\tc\rd":            `a\nb\tc\rd`,
		"\x1b[2J":               `\x1b[2J`,
		"\x1b]0;title\x07":      `\x1b]0;title\x07`,
		"\x00\x7f":              `\x00\x7f`,
		"\u009b31m\u0085":       `\u009b31m\u0085`,
		"bad\xffbyte\x9b":       `bad\xffbyte\x9b`,
		strings.Repeat("é", 2): strings.Repeat("é", 2),
	} {
		got := Visible(in)
		if got != want {
			t.Errorf("Visible(%q) = %q, want %q", in, got, want)
		}
		for _, r := range got {
			if r < 0x20 || r >= 0x7f && r < 0xa0 {
				t.Errorf("Visible(%q) kept the control %U", in, r)
			}
		}
	}
}

// esc is the text Visible writes for the rune with hexadecimal code point h: a backslash, "u"
// and four digits, or "U" and eight beyond U+FFFF. (Spelt out so no source line holds the
// escape itself.)
func esc(h string) string {
	if len(h) > 4 {
		return `\` + "U" + strings.Repeat("0", 8-len(h)) + h
	}
	return `\` + "u" + h
}

// TestVisibleFormatCharacters: the bidirectional, zero-width and other format characters (Cf)
// and the line and paragraph separators are written out as text, so they cannot reorder or
// hide what a line says; the joiner and tags that emoji need are kept, and so is ordinary
// text: accents, CJK, emoji with variation selectors and skin tones.
func TestVisibleFormatCharacters(t *testing.T) {
	t.Parallel()
	const (
		zwj  = "\U0000200D"
		vs16 = "\U0000FE0F"
		vs15 = "\U0000FE0E"
	)
	man, woman, girl := "\U0001F468", "\U0001F469", "\U0001F467"
	family := man + zwj + woman + zwj + girl
	rainbow := "\U0001F3F3" + vs16 + zwj + "\U0001F308"
	heartFire := "\U00002764" + vs16 + zwj + "\U0001F525"
	toned := "\U0001F44B\U0001F3FD"
	scotland := "\U0001F3F4\U000E0067\U000E0062\U000E0073\U000E0063\U000E0074\U000E007F"
	keycap := "1" + vs16 + "\U000020E3"
	for in, want := range map[string]string{
		"a\U0000202Eb": "a" + esc("202e") + "b",
		"\U0000202A\U0000202B\U0000202C\U0000202D":    esc("202a") + esc("202b") + esc("202c") + esc("202d"),
		"\U00002066x\U00002067y\U00002068z\U00002069": esc("2066") + "x" + esc("2067") + "y" + esc("2068") + "z" + esc("2069"),
		"\U0000200B\U0000200C\U0000200E\U0000200F":    esc("200b") + esc("200c") + esc("200e") + esc("200f"),
		"a" + zwj + "b": "a" + esc("200d") + "b", // a joiner between letters
		man + zwj + "x": man + esc("200d") + "x",
		"x" + zwj + man: "x" + esc("200d") + man,
		"\U00002060\U0000FEFF\U0000061C\U0000180E\U000000AD":          esc("2060") + esc("feff") + esc("061c") + esc("180e") + esc("00ad"),
		"line\U00002028para\U00002029":                                "line" + esc("2028") + "para" + esc("2029"),
		"tag\U000E0041\U000E007F":                                     "tag" + esc("e0041") + esc("e007f"),        // tags outside a flag
		"\U0001F3F4\U000E0067\U000E0062":                              "\U0001F3F4" + esc("e0067") + esc("e0062"), // no cancel tag
		"\U0001F3F4" + strings.Repeat("\U000E0061", 8) + "\U000E007F": "\U0001F3F4" + strings.Repeat(esc("e0061"), 8) + esc("e007f"),
		"\U0001D173":         esc("1d173"),
		family:               family,
		rainbow:              rainbow,
		heartFire:            heartFire,
		toned:                toned,
		scotland:             scotland,
		keycap:               keycap,
		"\U00002764" + vs15:  "\U00002764" + vs15,
		"café 日本語 中文 한국어":    "café 日本語 中文 한국어",
		"e\U00000301":        "e\U00000301",
		"a\x1b\U0000202Eb\n": `a\x1b` + esc("202e") + `b\n`,
	} {
		got := Visible(in)
		if got != want {
			t.Errorf("Visible(%+q) = %+q, want %+q", in, got, want)
		}
		keepsEmoji := in == family || in == rainbow || in == heartFire || in == scotland
		for _, r := range got {
			if formatChar(r) && !keepsEmoji {
				t.Errorf("Visible(%+q) kept the format character %U", in, r)
			}
		}
		if Visible(got) != got {
			t.Errorf("Visible(%+q) is not a fixed point: %+q", got, Visible(got))
		}
	}
}

// TestWidthNeverUnderCounts: format characters left in raw text count one column, the soft
// hyphen included, and a text symbol drawn as an emoji (U+FE0F after it) counts two, as
// terminals draw it; Head and Tail keep such a pair whole.
func TestWidthNeverUnderCounts(t *testing.T) {
	t.Parallel()
	const vs16, heartAlone = "\U0000FE0F", "\U00002764"
	heart := heartAlone + vs16
	for s, want := range map[string]int{
		"\U000000AD":                     1,
		"a\U0000202Eb":                   3,
		"\U0000200B":                     1,
		heart:                            2,
		heartAlone:                       1,
		heartAlone + "\U0000FE0E":        1,
		"\U0001F389" + vs16:              2, // already wide: still two
		"1" + vs16 + "\U000020E3":        2,
		"\U0001F468\U0000200D\U0001F469": 4,
	} {
		if got := Width(s); got != want {
			t.Errorf("Width(%+q) = %d, want %d", s, got, want)
		}
	}
	if got := Head("a"+heart+"b", 2); got != "a" {
		t.Errorf("Head cut the emoji pair: %+q", got)
	}
	if got := Head("a"+heart+"b", 3); got != "a"+heart {
		t.Errorf("Head(..., 3) = %+q, want %+q", got, "a"+heart)
	}
	if got := Tail("a"+heart, 2); got != heart {
		t.Errorf("Tail(..., 2) = %+q, want %+q", got, heart)
	}
	if got := Tail("a"+heart, 1); got != "" {
		t.Errorf("Tail(..., 1) = %+q, want empty", got)
	}
}
