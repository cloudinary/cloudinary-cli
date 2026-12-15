package welcome

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private/privatetest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/style"
)

// readGolden reads a golden file under testdata/welcome at the module root.
func readGolden(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "welcome", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// goldenCases are the screens kept as golden files under testdata/welcome.
func goldenCases() map[string]Input {
	cases := map[string]Input{
		"narrow-79.golden": {Version: "1.2.3", Width: 79, Color: style.TrueColor, Unicode: true},
		"narrow-60.golden": {Version: "1.2.3", Cloud: "demo-cloud", Width: 60, Color: style.Color256, Unicode: true},
		"ascii.golden":     {Version: "1.2.3", Width: 80, Color: style.Color256},
		// A pre-release: the header ends with its label.
		"beta.golden": {Version: "2.0.0-beta.1", Cloud: "demo-cloud", Width: 80, Color: style.None, Unicode: true},
		// The usage line: with credits, without (storage and bandwidth),
		// from a stale cache, and nothing usable (no line, no gap).
		"usage-credits.golden": {Version: "1.2.3", Cloud: "demo-cloud", Width: 80, Color: style.Color256, Unicode: true,
			Usage: &Usage{Plan: "Free", CreditsUsed: ptr(0.01), CreditsLimit: ptr(25), CreditsPercent: ptr(0.04)}},
		"usage-no-credits.golden": {Version: "1.2.3", Cloud: "demo-cloud", Width: 80, Color: style.None, Unicode: true,
			Usage: &Usage{Plan: "Plus", StorageBytes: ptr(2048576), BandwidthBytes: ptr(102400)}},
		"usage-stale.golden": {Version: "1.2.3", Cloud: "demo-cloud", Width: 80, Color: style.TrueColor, Unicode: true,
			Usage: &Usage{Plan: "Advanced", CreditsUsed: ptr(61.5), CreditsLimit: ptr(225), Stale: true, Age: 3*time.Hour + 20*time.Minute}},
		"usage-none.golden": {Version: "1.2.3", Cloud: "demo-cloud", Width: 80, Color: style.None, Unicode: true,
			Usage: &Usage{Plan: " \t ", CreditsLimit: ptr(25), StorageBytes: ptr(-1)}},
		// An unclaimed claimable cloud: the note after the cloud name.
		"unclaimed.golden": {Version: "1.2.3", Cloud: "dfakecld1", Width: 80, Color: style.Color256, Unicode: true,
			Unclaimed: UnclaimedNote("23h", false, true)},
	}
	modes := map[string]style.Mode{"truecolor": style.TrueColor, "256": style.Color256, "none": style.None}
	for mname, mode := range modes {
		for _, cloud := range []string{"", "demo-cloud"} {
			conn := "connected"
			if cloud == "" {
				conn = "not-connected"
			}
			for _, w := range []int{80, 120} {
				cases[fmt.Sprintf("%s-%s-%d.golden", mname, conn, w)] = Input{Version: "1.2.3", Cloud: cloud, Width: w, Color: mode, Unicode: true}
			}
		}
	}
	return cases
}

func TestRenderGolden(t *testing.T) {
	t.Parallel()
	// Nothing usable in the usage answer is no line and no gap: the screen with no usage.
	if readGolden(t, "usage-none.golden") != readGolden(t, "none-connected-80.golden") {
		t.Error("usage-none.golden differs from none-connected-80.golden")
	}
	for name, in := range goldenCases() {
		if got, want := Render(in), readGolden(t, name); got != want {
			t.Errorf("%s: %+v renders\n%s\nwant\n%s", name, in, got, want)
		}
	}
}

func ptr(f float64) *float64 { return &f }

// sgrReset ends every styled run.
const sgrReset = "\x1b[0m"

// ansi matches an SGR escape sequence.
var ansi = regexp.MustCompile("\x1b\\[[0-9;]*m")

// sgrParams matches the parameters of an SGR sequence.
var sgrParams = regexp.MustCompile("\x1b\\[([0-9;]*)m")

// propertyInputs are many inputs: every colour mode, both character sets, connected or not
// (with long names too), at widths from MinWidth to beyond the widest line.
func propertyInputs() []Input {
	var out []Input
	for _, mode := range []style.Mode{style.None, style.Color256, style.TrueColor} {
		for _, unicode := range []bool{true, false} {
			for _, cloud := range []string{"", "demo-cloud", "a-rather-long-cloud-name-for-a-test-0123456789"} {
				for _, version := range []string{"dev", "v1.2.3-45-gabcdef0-dirty"} {
					for w := MinWidth; w <= 140; w++ {
						in := Input{Version: version, Cloud: cloud, Width: w, Color: mode, Unicode: unicode}
						if cloud != "" {
							in.Usage = propertyUsages[w%len(propertyUsages)]
						}
						out = append(out, in)
					}
				}
			}
		}
	}
	return out
}

// propertyUsages are usage answers of every shape, the longest the cleaning lets through among
// them.
var propertyUsages = []*Usage{
	nil,
	{Plan: "Free"},
	{Plan: "Free", CreditsUsed: ptr(0.01), CreditsLimit: ptr(25), CreditsPercent: ptr(0.04)},
	{Plan: strings.Repeat("Enterprise ", 10), CreditsUsed: ptr(999999999.99), CreditsLimit: ptr(999999999.99),
		CreditsPercent: ptr(999999999.99), Stale: true, Age: 400 * 24 * time.Hour},
	{Plan: "Plus", StorageBytes: ptr(1 << 61), BandwidthBytes: ptr(1023.99 * 1024), Stale: true, Age: 59 * time.Minute},
	{Plan: "\x1b]8;;http://x\x07evil\x1b[0m \u202e ünï", StorageBytes: ptr(-1), BandwidthBytes: ptr(5)},
}

func TestRenderProperties(t *testing.T) {
	t.Parallel()
	for _, in := range propertyInputs() {
		where := fmt.Sprintf("%+v", in)
		got := Render(in)
		if !strings.HasSuffix(got, "\n") || !strings.HasPrefix(got, "\n") {
			t.Fatalf("%s: does not start and end with a newline: %q", where, got)
		}
		if in.Color == style.None && strings.ContainsRune(got, 0x1b) {
			t.Fatalf("%s: an escape byte without colour: %q", where, got)
		}
		if !in.Unicode {
			for _, r := range got {
				if r >= utf8.RuneSelf && in.Color == style.None {
					t.Fatalf("%s: non-ASCII %q in the ASCII screen", where, r)
				}
			}
			if s := ansi.ReplaceAllString(got, ""); strings.IndexFunc(s, func(r rune) bool { return r >= utf8.RuneSelf }) >= 0 {
				t.Fatalf("%s: non-ASCII in the ASCII screen: %q", where, s)
			}
		}
		for _, m := range sgrParams.FindAllStringSubmatch(got, -1) {
			for _, p := range strings.Split(m[1], ";") {
				if strings.HasPrefix(p, "4") && len(p) == 2 || p == "48" {
					t.Fatalf("%s: a background colour %q", where, m[0])
				}
			}
		}
		logoShown := strings.Contains(got, "⣿")
		if logoShown != (in.Unicode && in.Width >= LogoWidth) {
			t.Fatalf("%s: logo shown %v", where, logoShown)
		}
		for i, line := range strings.Split(strings.TrimSuffix(got, "\n"), "\n") {
			plain := ansi.ReplaceAllString(line, "")
			if strings.ContainsRune(plain, 0x1b) {
				t.Fatalf("%s: line %d has an escape that is not SGR: %q", where, i, line)
			}
			limit := min(in.Width, 78)
			if strings.ContainsAny(plain, "⣿⠀") {
				limit = LogoWidth // the logo, drawn only when the terminal is at least that wide
			}
			if n := utf8.RuneCountInString(plain); n > limit {
				t.Fatalf("%s: line %d is %d columns, more than %d: %q", where, i, n, limit, plain)
			}
			// The last sequence on a styled line is a reset, so nothing runs past it (a What's
			// new item is plain text after its accent bullet).
			if seqs := ansi.FindAllString(line, -1); len(seqs) > 0 && seqs[len(seqs)-1] != sgrReset {
				t.Fatalf("%s: line %d does not end reset: %q", where, i, line)
			}
			if open := strings.Count(line, "\x1b[") - 2*strings.Count(line, sgrReset); open != 0 {
				t.Fatalf("%s: line %d leaves a sequence open: %q", where, i, line)
			}
		}
		plain := ansi.ReplaceAllString(got, "")
		if plain != style.Strip(got) {
			t.Fatalf("%s: style.Strip and the SGR pattern disagree", where)
		}
		for _, bad := range []string{"cld errors", "For agents", "--dry-run"} {
			if strings.Contains(plain, bad) {
				t.Fatalf("%s: %q is on the screen:\n%s", where, bad, plain)
			}
		}
		for _, want := range []string{"Cloudinary CLI", "What's new", "cld learn for agents", "cld --help for all commands", in.Version} {
			if !strings.Contains(plain, want) {
				t.Fatalf("%s: %q missing:\n%s", where, want, plain)
			}
		}
		if in.Cloud != "" {
			if !strings.Contains(plain, in.Cloud) || strings.Contains(plain, "not connected") || strings.Contains(plain, "get a temporary cloud") {
				t.Fatalf("%s: connected screen without the cloud, or with the not-connected rows:\n%s", where, plain)
			}
		} else if !strings.Contains(plain, "not connected") || !strings.Contains(plain, "get a temporary cloud") {
			t.Fatalf("%s: not-connected screen without its rows:\n%s", where, plain)
		}
		for _, bad := range []string{"cloudinary://", "api_key", "api_secret", "secret:", "key:"} {
			if strings.Contains(plain, bad) {
				t.Fatalf("%s: %q on the screen:\n%s", where, bad, plain)
			}
		}
	}
}

// TestRenderSameAtAnyWideTerminal: from maxLine+2 columns up, the screen is the same: the
// layout is decided by the content, never by a width above the logo's.
func TestRenderSameAtAnyWideTerminal(t *testing.T) {
	t.Parallel()
	for _, cloud := range []string{"", "demo-cloud"} {
		ref := Render(Input{Version: "1.0.0", Cloud: cloud, Width: LogoWidth, Color: style.TrueColor, Unicode: true})
		for w := LogoWidth; w <= 300; w++ {
			if got := Render(Input{Version: "1.0.0", Cloud: cloud, Width: w, Color: style.TrueColor, Unicode: true}); got != ref {
				t.Fatalf("width %d differs from width %d", w, LogoWidth)
			}
		}
	}
}

// TestLogoIsTheEmbeddedFile: the logo is the designer's file, unchanged: 8 lines, the widest
// LogoWidth columns, drawn without indent.
func TestLogoIsTheEmbeddedFile(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("logo.txt")
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != logo {
		t.Fatal("the embedded logo differs from logo.txt")
	}
	lines := strings.Split(strings.TrimSuffix(logo, "\n"), "\n")
	widest := 0
	for _, l := range lines {
		widest = max(widest, utf8.RuneCountInString(l))
	}
	if len(lines) != 8 || widest != LogoWidth {
		t.Fatalf("logo: %d lines, widest %d; want 8 and %d", len(lines), widest, LogoWidth)
	}
	got := Render(Input{Version: "1", Width: 80, Color: style.None, Unicode: true})
	if !strings.HasPrefix(got, "\n"+logo+"\n") {
		t.Fatalf("the logo is not drawn as is, after one blank line:\n%s", got)
	}
}

// TestHeadingColour: the section headings are bold in the accent blue (#3F5FFF, 256-colour
// index 63), never cyan, which is unreadable on light terminals.
func TestHeadingColour(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		mode style.Mode
		want string
	}{
		{style.TrueColor, "\x1b[1;38;2;63;95;255mGet started\x1b[0m"},
		{style.Color256, "\x1b[1;38;5;63mWhat's new\x1b[0m"},
	} {
		got := Render(Input{Version: "1", Cloud: "c", Width: 80, Color: tt.mode, Unicode: true})
		if !strings.Contains(got, tt.want) {
			t.Errorf("mode %d: no heading %q in\n%q", tt.mode, tt.want, got)
		}
		for _, cyan := range []string{"38;5;81", "38;2;95;229;250"} {
			if strings.Contains(got, cyan) {
				t.Errorf("mode %d: cyan %q is still used", tt.mode, cyan)
			}
		}
	}
}

// TestColumnsSideBySide: two sections that fit side by side are drawn so, each aligned on its
// own; ones that do not are stacked. (The screen's own sections never fit in 76 columns side
// by side, so the screen always stacks them: Get started is 43 columns wide connected and 51 not
// connected, What's new 51.)
func TestColumnsSideBySide(t *testing.T) {
	t.Parallel()
	g := glyphsFor(true)
	p := style.Plain
	left := section{heading: "Left", rows: []row{{"cld a", "one"}, {"cld bb", "two"}, {"cld c", "three"}}}
	right := section{heading: "Right", rows: []row{{"--x", "four"}, {"--yy", "five"}, {"--z", "six"}}}
	got := strings.Join(columns(p, g, 76, left, right), "\n")
	want := strings.Join([]string{
		"",
		"Left              Right",
		"❯ cld a   one     ❯ --x   four",
		"❯ cld bb  two     ❯ --yy  five",
		"❯ cld c   three   ❯ --z   six",
		"",
	}, "\n")
	if got != want {
		t.Errorf("side by side:\n%s\nwant\n%s", got, want)
	}
	// Colour does not change the layout.
	coloured := columns(style.Profile{Mode: style.TrueColor, Unicode: true}, g, 76, left, right)
	for i, l := range coloured {
		if ansi.ReplaceAllString(l, "") != strings.Split(want, "\n")[i] {
			t.Errorf("coloured line %d: %q", i, l)
		}
	}
	for _, start := range []section{startNotConnected, startConnected} {
		if s := columns(p, g, 74, start, whatsNew()); len(s) != 11 {
			t.Errorf("the screen's sections should stack: %q", s)
		}
	}
	// Side by side with an item section: no padding after the left column's last line, and
	// the item section keeps its own bullet.
	items := section{heading: "New", bullet: "+", rows: []row{{cmd: "one thing"}}}
	got = strings.Join(columns(p, g, 76, left, items), "\n")
	want = strings.Join([]string{
		"",
		"Left              New",
		"❯ cld a   one     + one thing",
		"❯ cld bb  two",
		"❯ cld c   three",
		"",
	}, "\n")
	if got != want {
		t.Errorf("side by side with items:\n%s\nwant\n%s", got, want)
	}
	// An empty What's new leaves the section out.
	if s := columns(p, g, 76, left, section{heading: "New"}); len(s) != 6 {
		t.Errorf("an empty section is drawn: %q", s)
	}
	// Stacked, a section of items does not widen the other's command column.
	stacked := columns(p, g, 30, left, section{heading: "New", bullet: "+", rows: []row{{cmd: "a rather long item that wraps at spaces"}}})
	wantStacked := []string{"", "Left", "❯ cld a   one", "❯ cld bb  two", "❯ cld c   three", "", "New",
		"+ a rather long item that", "  wraps at spaces", ""}
	if strings.Join(stacked, "\n") != strings.Join(wantStacked, "\n") {
		t.Errorf("stacked with items: %q", stacked)
	}
	// A row too wide even alone puts its description under the command.
	narrow := sectionLines(p, g, 20, section{heading: "H", rows: []row{{"cld config -n <name> <url>", "save it"}}}, 26)
	if len(narrow) != 3 || narrow[2] != "  save it" {
		t.Errorf("narrow row: %q", narrow)
	}
}

// TestHeaderWraps: a header too long for the width starts a new line rather than being cut.
func TestHeaderWraps(t *testing.T) {
	t.Parallel()
	lines := headerLines(style.Plain, glyphsFor(true), 50, "dev", "not connected", "")
	want := []string{"Cloudinary CLI   dev · not connected", "development build"}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Errorf("got %q, want %q", lines, want)
	}
}

// TestReleaseLabel: the header's label comes from the version alone: the kind of a pre-release,
// nothing for a final release, "development build" for anything else.
func TestReleaseLabel(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"2.0.0-beta.1":                    "beta",
		"v2.0.0-beta.1":                   "beta",
		"2.0.0-beta.12":                   "beta",
		"2.0.0-alpha.3":                   "alpha",
		"2.0.0-rc.1":                      "release candidate",
		"2.0.0":                           "",
		"v2.0.0":                          "",
		"1.2.3":                           "",
		"dev":                             "development build",
		"":                                "development build",
		"v2.0.0-beta.1-dirty":             "development build",
		"v2.0.0-beta.1-3-gabcdef0":        "development build",
		"v1.2.3-45-gabcdef0-dirty":        "development build",
		"2.0.0-beta.1-SNAPSHOT-abcdef0":   "development build",
		"0.0.0-SNAPSHOT-abcdef0":          "development build",
		"2.0.0-preview.1":                 "development build",
		"2.0.0-beta":                      "development build",
		"02.0.0":                          "development build",
		"2.0":                             "development build",
		"2.0.0+build.5":                   "development build",
		"internal proof of concept 2.0.0": "development build",
	}
	for v, want := range cases {
		if got := ReleaseLabel(v); got != want {
			t.Errorf("ReleaseLabel(%q) = %q, want %q", v, got, want)
		}
	}
	for v, want := range map[string]string{"2.0.0-beta.1": "beta", "dev": "development build", "1.2.3": ""} {
		plain := style.Strip(Render(Input{Version: v, Width: 80, Unicode: true}))
		header := ""
		for l := range strings.Lines(plain) {
			if strings.Contains(l, "Cloudinary CLI") {
				header = strings.TrimSpace(l)
			}
		}
		wantHeader := "Cloudinary CLI   " + v + " · not connected"
		if want != "" {
			wantHeader += " · " + want
		}
		if header != wantHeader {
			t.Errorf("version %q: header %q, want %q", v, header, wantHeader)
		}
		if strings.Contains(plain, "internal") || strings.Contains(plain, "proof of concept") {
			t.Errorf("version %q: internal wording on the screen:\n%s", v, plain)
		}
	}
}

// TestMentions lists every command line and flag the screen shows.
func TestMentions(t *testing.T) {
	t.Parallel()
	m := Mentions()
	plain := ansi.ReplaceAllString(Render(Input{Version: "1", Width: 80, Unicode: true})+
		Render(Input{Version: "1", Cloud: "c", Width: 80, Unicode: true}), "")
	for _, s := range m {
		if !strings.Contains(plain, s) {
			t.Errorf("mention %q is not on either screen", s)
		}
	}
	if len(m) != 9 {
		t.Errorf("%d mentions: %q", len(m), m)
	}
}

// TestWhatsNewFile checks whatsnew.txt: at most three items are used, each at most
// WhatsNewWidth columns, with no trailing punctuation and no control character; the embedded
// text is the file.
func TestWhatsNewFile(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("whatsnew.txt")
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != whatsNewText {
		t.Fatal("the embedded text differs from whatsnew.txt")
	}
	items := WhatsNew()
	if len(items) > maxWhatsNew {
		t.Errorf("%d items used", len(items))
	}
	for _, item := range items {
		if n := utf8.RuneCountInString(item); n > WhatsNewWidth {
			t.Errorf("%q is %d columns, more than %d", item, n, WhatsNewWidth)
		}
		if strings.ContainsAny(item[len(item)-1:], ".,;:!?") {
			t.Errorf("%q ends with punctuation", item)
		}
		for _, r := range item {
			if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
				t.Errorf("%q has a control character %U", item, r)
			}
		}
	}
	if len(items) == 0 {
		t.Error("whatsnew.txt has no items")
	}
}

// TestWhatsNewParse: the first three non-empty lines, trimmed; blank content omits the section.
func TestWhatsNewParse(t *testing.T) {
	old := whatsNewText
	t.Cleanup(func() { whatsNewText = old })
	whatsNewText = "\n  one  \n\n two\nthree\nfour\n"
	if got := WhatsNew(); strings.Join(got, "|") != "one|two|three" {
		t.Errorf("got %q", got)
	}
	whatsNewText = " \n\n"
	got := Render(Input{Version: "1", Width: 80, Unicode: true})
	if strings.Contains(got, "What's new") || len(WhatsNew()) != 0 {
		t.Errorf("an empty whatsnew.txt still draws the section:\n%s", got)
	}
}

// TestUsageLine: the forms of the usage line, in both character sets.
func TestUsageLine(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		u    *Usage
		want string
	}{
		{nil, ""},
		{&Usage{}, ""},
		{&Usage{Plan: "Free"}, "Free plan"},
		{&Usage{Plan: "Free plan"}, "Free plan"},
		{&Usage{Plan: "Free", CreditsUsed: ptr(0.01), CreditsLimit: ptr(25), CreditsPercent: ptr(0.04)}, "Free plan · 0.01 of 25 credits used (0.04%)"},
		{&Usage{Plan: "Plus", CreditsUsed: ptr(12.345), CreditsLimit: ptr(225)}, "Plus plan · 12.35 of 225 credits used (5.49%)"},
		{&Usage{CreditsUsed: ptr(3)}, "3 credits used"},
		{&Usage{Plan: "Free", CreditsUsed: ptr(3), CreditsLimit: ptr(0)}, "Free plan · 3 credits used"},
		{&Usage{Plan: "Free", StorageBytes: ptr(2048576), BandwidthBytes: ptr(102400)}, "Free plan · storage 2.0 MiB · bandwidth 100.0 KiB"},
		{&Usage{Plan: "Free", BandwidthBytes: ptr(512)}, "Free plan · bandwidth 512 B"},
		{&Usage{StorageBytes: ptr(1023.99 * 1024)}, "storage 1.0 MiB"},
		{&Usage{Plan: "Free", CreditsUsed: ptr(1), StorageBytes: ptr(1)}, "Free plan · 1 credits used"},
		{&Usage{Plan: "Free", Stale: true, Age: 3*time.Hour + 59*time.Minute}, "Free plan (as of 3 hours ago)"},
		{&Usage{Plan: "Free", Stale: true, Age: time.Hour}, "Free plan (as of 1 hour ago)"},
		{&Usage{Plan: "Free", Stale: true, Age: 30 * time.Second}, "Free plan (as of just now)"},
		{&Usage{Plan: "Free", Stale: true, Age: 5 * time.Minute}, "Free plan (as of 5 minutes ago)"},
		{&Usage{Plan: "Free", Stale: true, Age: 72 * time.Hour}, "Free plan (as of 3 days ago)"},
		{&Usage{Stale: true, Age: time.Hour}, ""},
		{&Usage{Plan: "\x1b[31mRed\x07\n", StorageBytes: ptr(-5)}, "[31mRed plan"},
		{&Usage{Plan: "Free", CreditsUsed: ptr(1e300)}, "Free plan"},
	} {
		got := strings.Join(usageLines(glyphsFor(true), 74, tt.u), "\n")
		if got != tt.want {
			t.Errorf("%+v: %q, want %q", tt.u, got, tt.want)
		}
		ascii := strings.Join(usageLines(glyphsFor(false), 74, tt.u), "\n")
		if ascii != strings.ReplaceAll(tt.want, "·", "|") {
			t.Errorf("%+v in ASCII: %q", tt.u, ascii)
		}
	}
	// Too long for the width: broken before a separator.
	lines := usageLines(glyphsFor(true), 30, &Usage{Plan: "Free", CreditsUsed: ptr(1), CreditsLimit: ptr(25)})
	if strings.Join(lines, "|") != "Free plan|1 of 25 credits used (4%)" {
		t.Errorf("wrapped: %q", lines)
	}
}

// TestParseUsage reads the recorded usage answer and leniently reads others.
func TestParseUsage(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "recordings", "api", "get-usage.json"))
	if err != nil {
		t.Fatal(err)
	}
	u, ok := ParseUsage(b)
	if !ok || u.Plan != "Free" || *u.CreditsUsed != 0.01 || *u.CreditsLimit != 25 || *u.CreditsPercent != 0.04 ||
		*u.StorageBytes != 2048576 || *u.BandwidthBytes != 102400 {
		t.Fatalf("recording: %+v %v", u, ok)
	}
	for _, tt := range []struct {
		body, want string
	}{
		{`{"plan":"Free",  "x_undeclared": {"k":[1, 2.50]}, "note":"café"}`, "Free plan"},
		{`{"plan":"Plus","storage":{"usage":1048576,"limit":"lots"},"bandwidth":{"usage":"n/a"}}`, "Plus plan · storage 1.0 MiB"},
		{`{"plan":7,"credits":{"usage":2,"limit":10}}`, "2 of 10 credits used (20%)"},
		{`{"credits":"none","storage":[1]}`, ""},
		{`[1,2]`, ""},
		{`not json`, ""},
		{`{}`, ""},
	} {
		u, ok := ParseUsage([]byte(tt.body))
		got := strings.Join(usageLines(glyphsFor(true), 74, &u), "\n")
		if got != tt.want || ok != (tt.want != "") {
			t.Errorf("%s: %q %v, want %q", tt.body, got, ok, tt.want)
		}
	}
}

// TestUsageCacheFile: the cache is written 0600 in a folder created 0700, holds only the cloud
// name, plan, numbers and time, is read back, and a corrupt or foreign file is ignored and
// overwritten.
func TestUsageCacheFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "cld", "welcome", "usage.json")
	at := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	u := Usage{Plan: "Free", CreditsUsed: ptr(1), CreditsLimit: ptr(25), Stale: true, Age: time.Hour}
	writeCache(path, readCache(path), "demo", u, at)
	privatetest.File(t, path)
	privatetest.Dir(t, filepath.Dir(path))
	b, _ := os.ReadFile(path)
	want := `{"version":1,"clouds":{"demo":{"plan":"Free","credits_used":1,"credits_limit":25,"fetched_at":"2026-11-19T10:00:00Z"}}}`
	if string(b) != want {
		t.Errorf("cache file %s\nwant %s", b, want)
	}
	f := readCache(path)
	if e := f.Clouds["demo"]; e.Plan != "Free" || !e.FetchedAt.Equal(at) || e.Stale {
		t.Errorf("read back %+v", e)
	}
	for _, bad := range []string{"{", `{"version":2,"clouds":{"demo":{"plan":"X"}}}`, `{"version":1}`, `[]`, "\x00\xff"} {
		if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if f := readCache(path); len(f.Clouds) != 0 {
			t.Errorf("%q read as %+v", bad, f)
		}
		writeCache(path, readCache(path), "demo", u, at)
		if b, _ := os.ReadFile(path); string(b) != want {
			t.Errorf("%q not overwritten: %s", bad, b)
		}
	}
	// No temporary file is left behind.
	if ents, _ := os.ReadDir(filepath.Dir(path)); len(ents) != 1 {
		t.Errorf("files left: %v", ents)
	}
	// No path, no cache; a path that cannot be written is ignored.
	writeCache("", cacheFile{}, "demo", u, at)
	blocker := filepath.Join(dir, "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	writeCache(filepath.Join(blocker, "usage.json"), cacheFile{}, "demo", u, at)
}

// TestUsageCacheBounded: the cache keeps at most maxCachedClouds clouds, dropping the oldest.
func TestUsageCacheBounded(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "usage.json")
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range maxCachedClouds + 4 {
		writeCache(path, readCache(path), fmt.Sprintf("c%02d", i), Usage{Plan: "Free"}, at.Add(time.Duration(i)*time.Hour))
	}
	f := readCache(path)
	if len(f.Clouds) != maxCachedClouds {
		t.Fatalf("%d clouds", len(f.Clouds))
	}
	if _, ok := f.Clouds["c00"]; ok {
		t.Error("the oldest cloud was kept")
	}
	if _, ok := f.Clouds[fmt.Sprintf("c%02d", maxCachedClouds+3)]; !ok {
		t.Error("the newest cloud was dropped")
	}
}

// TestRenderLongNames: a 150-character cloud name, a cloud name of wide
// characters, and a plan name longer than the cap leave no line, the logo's aside, wider than
// the content width; the cloud name is cut in the middle with an ellipsis.
func TestRenderLongNames(t *testing.T) {
	t.Parallel()
	long := "c" + strings.Repeat("x", 148) + "z"
	for _, c := range []struct {
		cloud string
		plan  string
	}{
		{long, "Free"},
		{strings.Repeat("日本語", 30), "Free"},
		{"demo", strings.Repeat("Enterprise ", 20)},
		{"a\x1b[2Jb", "Free"},
	} {
		for _, w := range []int{MinWidth, 80, 120} {
			for _, uni := range []bool{true, false} {
				got := style.Strip(Render(Input{Version: "1.0.0", Cloud: c.cloud, Width: w, Color: style.TrueColor, Unicode: uni,
					Usage: &Usage{Plan: c.plan, CreditsUsed: ptr(1), CreditsLimit: ptr(25)}}))
				limit := min(maxLine, w)
				for i, line := range strings.Split(got, "\n") {
					if strings.ContainsFunc(line, func(r rune) bool { return r >= 0x2800 && r <= 0x28FF }) {
						continue // the logo, 80 columns, drawn only when the terminal has room
					}
					if n := style.Width(line); n > limit {
						t.Errorf("cloud %.20q plan %.20q width %d unicode %v: line %d is %d columns: %q", c.cloud, c.plan, w, uni, i, n, line)
					}
					if strings.ContainsAny(line, "\x1b\x07") {
						t.Errorf("a raw control: %q", line)
					}
				}
				mark := "…"
				if !uni {
					mark = "..."
				}
				if c.cloud == long && (!strings.Contains(got, "c"+strings.Repeat("x", 10)) || !strings.Contains(got, mark) || !strings.Contains(got, "xz")) {
					t.Errorf("width %d: the long cloud name is not cut in the middle:\n%s", w, got)
				}
			}
		}
	}
}

// The header's note never says the cloud IS unclaimed: cld cannot know whether it was claimed.
func TestUnclaimedNote(t *testing.T) {
	for _, c := range []struct {
		left           string
		expired, known bool
		want           string
	}{
		{"23h", false, true, "expires in 23h unless claimed"},
		{"", true, true, "expired unless it was claimed"},
		{"", false, false, "created unclaimed"},
	} {
		if got := UnclaimedNote(c.left, c.expired, c.known); got != c.want {
			t.Errorf("%+v: %q", c, got)
		}
	}
}
