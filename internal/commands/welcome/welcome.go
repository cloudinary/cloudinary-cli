// Package welcome renders the screen bare `cld` shows to a person at a terminal: the logo, the
// version and the cloud in use, the cloud's plan and usage, a few first commands, what is new
// in this build and where to go next.
//
// Render is a pure renderer: it takes everything it needs in an Input and returns the text, so
// it is tested without a terminal. LookupUsage (usage.go) finds the plan and usage the screen
// shows, from a small cache or one request within a short budget. Whether the screen is shown at all, and the width, colour
// mode and character set it is drawn with, are decided by the runner in internal/cli, which
// shows the screen only when stdin and stdout are terminals and the run is not CI; every other
// run of bare `cld` prints root help, byte for byte as before.
package welcome

import (
	_ "embed"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/style"
)

// logo is the Cloudinary wordmark in Braille cells: 8 lines, the widest 80 columns.
//
//go:embed logo.txt
var logo string

// whatsNewText is the "What's new" section: one item per line, the first three non-empty lines
// used. Update it before each release.
//
//go:embed whatsnew.txt
var whatsNewText string

// LogoWidth is the width, in columns, of the widest line of the logo: the narrowest terminal
// the logo is drawn on.
const LogoWidth = 80

// MinWidth is the narrowest terminal the screen fits; below it the runner shows root help.
const MinWidth = 60

// maxLine is the widest any line but the logo's may be.
const maxLine = 78

// indent starts every line but the logo's.
const indent = "  "

// Input is everything the screen shows and how it is drawn.
type Input struct {
	// Version is the version `cld --version` reports.
	Version string
	// Cloud is the cloud name cld would use, or "" when no credentials resolve.
	Cloud string
	// Width is the terminal's width in columns; the screen never draws wider. Below LogoWidth
	// the logo is left out.
	Width int
	// Color is the colour mode: style.None draws no escape sequence at all.
	Color style.Mode
	// Unicode draws the logo and the Unicode divider, bullet and separator; false draws ASCII
	// only, with no logo.
	Unicode bool
	// Usage is the plan and usage of the cloud, shown muted under the header; nil, or nothing
	// usable in it, shows no line.
	Usage *Usage
	// Unclaimed, for a claimable cloud not known to be claimed, is what the header shows after
	// the cloud name, such as "expires in 23h unless claimed" (UnclaimedNote); "" shows nothing.
	Unclaimed string
}

// UnclaimedNote is the header's note for a claimable cloud not known to be claimed: "expires in
// <time left> unless claimed", "expired unless it was claimed" once its expiry has passed, or
// "created unclaimed" when the expiry is unknown. cld cannot ask the service whether a cloud was
// claimed, so the note never says it IS unclaimed. left is the time left (negative after the
// expiry); known says whether it is known.
func UnclaimedNote(left string, expired, known bool) string {
	switch {
	case !known:
		return "created unclaimed"
	case expired:
		return "expired unless it was claimed"
	}
	return "expires in " + left + " unless claimed"
}

// The screen's colours are style's palette, foreground only, so the body text keeps the
// terminal's own colour and the screen reads on light and dark themes alike: the logo in
// style.Logo, the section headings bold in style.Accent, the bullets in style.Accent.

// row is one line in a section: the command and what it does, or, with no desc, a short item
// of text.
type row struct{ cmd, desc string }

// section is a heading and its rows. bullet, when set, replaces the glyph set's bullet in both
// character sets.
type section struct {
	heading string
	rows    []row
	bullet  string
}

// The sections. Each command is written out in full, so the test that every `cld <word>` in the
// sources names a real command reads them.
var (
	startNotConnected = section{heading: "Get started", rows: []row{
		{"cld init", "connect an account or get a temporary cloud"},
		{"cld whoami", "check they work"},
		{"cld upload <file>", "add your first asset"},
	}}
	startConnected = section{heading: "Get started", rows: []row{
		{"cld upload <file>", "add an asset"},
		{"cld ls", "list your assets"},
		{"cld search <expression>", "find assets"},
	}}
)

// whatsNewHeading heads the What's new section, whose items are drawn after whatsNewBullet.
const (
	whatsNewHeading = "What's new"
	whatsNewBullet  = "+"
	// maxWhatsNew is how many items the section shows; WhatsNewWidth the widest each may be.
	maxWhatsNew   = 3
	WhatsNewWidth = 60
)

// WhatsNew returns the items of the What's new section: the first three non-empty lines of
// whatsnew.txt, trimmed. It is read when called, never at start-up.
func WhatsNew() []string {
	var out []string
	for l := range strings.Lines(whatsNewText) {
		if l = strings.TrimSpace(l); l != "" && len(out) < maxWhatsNew {
			out = append(out, l)
		}
	}
	return out
}

// whatsNew is the What's new section; it has no rows when whatsnew.txt is empty.
func whatsNew() section {
	s := section{heading: whatsNewHeading, bullet: whatsNewBullet}
	for _, item := range WhatsNew() {
		s.rows = append(s.rows, row{cmd: item})
	}
	return s
}

// cldWord matches a command named in running text: cld and the word after it.
var cldWord = regexp.MustCompile(`\bcld [a-z][a-z0-9-]*`)

// The footer's two halves.
const (
	footerLeft  = "cld --help for all commands"
	footerRight = "cld learn for agents"
)

// notConnected stands for the cloud when no credentials resolve.
const notConnected = "not connected"

// Mentions returns every command line and flag the screen names, in both of its forms, for
// the test that checks each one exists.
func Mentions() []string {
	var out []string
	for _, s := range []section{startNotConnected, startConnected} {
		for _, r := range s.rows {
			out = append(out, r.cmd)
		}
	}
	for _, item := range WhatsNew() {
		out = append(out, cldWord.FindAllString(item, -1)...)
	}
	return append(out, footerLeft, footerRight)
}

// Render returns the screen for in, ending with a newline.
func Render(in Input) string {
	p := style.Profile{Mode: in.Color, Unicode: in.Unicode}
	g := glyphsFor(in.Unicode)
	width := in.Width
	if width <= 0 {
		width = LogoWidth
	}
	// Every line but the logo's starts with indent and is at most inner columns after it, with
	// as much space left at the end: never wider than maxLine, nor than the terminal.
	inner := min(maxLine, width-len(indent)) - len(indent)
	var b strings.Builder
	line := func(s string) { b.WriteString(s); b.WriteByte('\n') }

	line("")
	if in.Unicode && width >= LogoWidth {
		for l := range strings.Lines(logo) {
			line(p.Color(strings.TrimRight(l, "\n"), style.Logo))
		}
	} else {
		line(indent + p.Bold("Cloudinary"))
	}
	line("")

	cloud := in.Cloud
	if cloud == "" {
		cloud = notConnected
	}
	version := in.Version
	if version == "" {
		version = "dev"
	}
	for _, l := range headerLines(p, g, inner, version, cloud, in.Unclaimed) {
		line(indent + l)
	}
	for _, l := range usageLines(g, inner, in.Usage) {
		line(indent + p.Faint(l))
	}

	divider := indent + p.Faint(strings.Repeat(g.rule, inner))
	line("")
	line(divider)
	start := startNotConnected
	if in.Cloud != "" {
		start = startConnected
	}
	for _, l := range columns(p, g, inner, start, whatsNew()) {
		if l == "" {
			line("")
			continue
		}
		line(indent + l)
	}
	line(divider)
	for _, l := range footerLines(inner) {
		line(indent + p.Faint(l))
	}
	line("")
	return b.String()
}

// releasePattern is a release version, with or without its "v": MAJOR.MINOR.PATCH and an
// optional -alpha.N, -beta.N or -rc.N, the same rule as the release tags (internal/releaseguard).
var releasePattern = regexp.MustCompile(`^v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(alpha|beta|rc)\.(0|[1-9][0-9]*))?$`)

// ReleaseLabel is what the header says about the build, from its version alone: "alpha", "beta"
// or "release candidate" for a pre-release, nothing for a final release, and "development build"
// for anything else: "dev", a snapshot, or a build between tags or with local changes.
func ReleaseLabel(version string) string {
	m := releasePattern.FindStringSubmatch(version)
	if m == nil {
		return "development build"
	}
	switch m[5] {
	case "alpha":
		return "alpha"
	case "beta":
		return "beta"
	case "rc":
		return "release candidate"
	}
	return ""
}

// headerLines is the title line: bold "Cloudinary CLI", then, muted, the version, the cloud, the
// unclaimed note when there is one, and the version's ReleaseLabel when it has one. A part that
// would pass the width starts a new line, so nothing is cut.
func headerLines(p style.Profile, g glyphs, inner int, version, cloud, unclaimed string) []string {
	const title = "Cloudinary CLI"
	sep := " " + g.dot + " "
	var lines []string
	cur, curW, muted := p.Bold(title), cols(title), ""
	// A cloud name too long for a line of its own is cut in the middle, so no line is wider
	// than inner.
	label := ReleaseLabel(version)
	cloud = cutMiddle(style.Visible(cloud), inner, g.ellipsis)
	version = cutMiddle(version, inner, g.ellipsis)
	parts := []string{version, cloud}
	if unclaimed != "" {
		parts = append(parts, cutMiddle(style.Visible(unclaimed), inner, g.ellipsis))
	}
	if label != "" {
		parts = append(parts, label)
	}
	for i, part := range parts {
		lead := sep
		if i == 0 {
			lead = "   "
		}
		if curW+cols(lead)+cols(part) <= inner {
			muted, curW = muted+lead+part, curW+cols(lead)+cols(part)
			continue
		}
		lines = append(lines, cur+p.Faint(muted))
		cur, curW, muted = "", cols(part), part
	}
	return append(lines, cur+p.Faint(muted))
}

// columns lays out the two sections side by side when both fit in inner columns with a gap of
// three, and one above the other otherwise. The choice depends only on the content and inner,
// which is the same for every terminal at least maxLine wide. A section with no rows is left
// out.
func columns(p style.Profile, g glyphs, inner int, left, right section) []string {
	const gap = 3
	if len(right.rows) == 0 {
		return append(append([]string{""}, sectionLines(p, g, inner, left, cmdWidth(left))...), "")
	}
	// Side by side, each section aligns its own descriptions.
	lw, rw := sectionWidth(g, left, cmdWidth(left)), sectionWidth(g, right, cmdWidth(right))
	if lw+gap+rw <= inner {
		l := sectionLines(p, g, inner, left, cmdWidth(left))
		r := sectionLines(p, g, inner, right, cmdWidth(right))
		out := make([]string, 0, max(len(l), len(r))+2)
		out = append(out, "")
		for i := range max(len(l), len(r)) {
			var a, b string
			if i < len(l) {
				a = l[i]
			}
			if i >= len(r) {
				out = append(out, a)
				continue
			}
			b = r[i]
			// Pad the left column with spaces, outside its escape sequences.
			pad := lw + gap - cols(style.Strip(a))
			out = append(out, a+strings.Repeat(" ", pad)+b)
		}
		return append(out, "")
	}
	// Stacked: one description column for both sections when both have descriptions and it
	// fits, else each its own.
	lc, rc := cmdWidth(left), cmdWidth(right)
	if hasDesc(left) && hasDesc(right) {
		shared := max(lc, rc)
		if max(sectionWidth(g, left, shared), sectionWidth(g, right, shared)) <= inner {
			lc, rc = shared, shared
		}
	}
	out := []string{""}
	out = append(out, sectionLines(p, g, inner, left, lc)...)
	out = append(out, "")
	out = append(out, sectionLines(p, g, inner, right, rc)...)
	return append(out, "")
}

// hasDesc reports whether every row of s has a description.
func hasDesc(s section) bool {
	for _, r := range s.rows {
		if r.desc == "" {
			return false
		}
	}
	return len(s.rows) > 0
}

// bulletOf is the bullet s is drawn with.
func bulletOf(g glyphs, s section) string {
	if s.bullet != "" {
		return s.bullet
	}
	return g.bullet
}

// cmdWidth is the width of the widest command in s.
func cmdWidth(s section) int {
	w := 0
	for _, r := range s.rows {
		w = max(w, cols(r.cmd))
	}
	return w
}

// sectionWidth is the width of s with its commands padded to cmdW; an item with no
// description is not padded.
func sectionWidth(g glyphs, s section, cmdW int) int {
	w := cols(s.heading)
	lead := cols(bulletOf(g, s)) + 1
	for _, r := range s.rows {
		if r.desc == "" {
			w = max(w, lead+cols(r.cmd))
			continue
		}
		w = max(w, lead+cmdW+2+cols(r.desc))
	}
	return w
}

// sectionLines is the heading and the rows of s, the commands padded to cmdW. A row wider
// than inner puts its description on a line of its own, under the command; an item with no
// description wider than inner wraps at spaces, its next lines under its text.
func sectionLines(p style.Profile, g glyphs, inner int, s section, cmdW int) []string {
	out := []string{p.Paint(s.heading, style.Bold, p.Fg(style.Accent))}
	glyph := bulletOf(g, s)
	bullet := p.Color(glyph, style.Accent) + " "
	lead := cols(glyph) + 1
	for _, r := range s.rows {
		if r.desc == "" {
			for i, l := range wrapWords(r.cmd, inner-lead) {
				if i == 0 {
					out = append(out, bullet+l)
				} else {
					out = append(out, strings.Repeat(" ", lead)+l)
				}
			}
			continue
		}
		if lead+cmdW+2+cols(r.desc) <= inner {
			out = append(out, bullet+r.cmd+strings.Repeat(" ", cmdW-cols(r.cmd)+2)+p.Faint(r.desc))
			continue
		}
		out = append(out, bullet+r.cmd, strings.Repeat(" ", lead)+p.Faint(r.desc))
	}
	return out
}

// wrapWords breaks s at spaces into lines at most width columns wide; a word wider than width
// is cut.
func wrapWords(s string, width int) []string {
	width = max(width, 1)
	var out []string
	cur := ""
	for _, w := range strings.Fields(s) {
		for cols(w) > width {
			if cur != "" {
				out, cur = append(out, cur), ""
			}
			head := style.Head(w, width)
			if head == "" {
				_, size := utf8.DecodeRuneInString(w) // a character wider than width alone
				head = w[:size]
			}
			out, w = append(out, head), w[len(head):]
		}
		switch {
		case cur == "":
			cur = w
		case cols(cur)+1+cols(w) <= width:
			cur += " " + w
		default:
			out, cur = append(out, cur), w
		}
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

// footerLines is the footer: its two halves on one line, the second flush with the divider's
// end, or on two lines when they do not fit.
func footerLines(inner int) []string {
	if pad := inner - cols(footerLeft) - cols(footerRight); pad >= 3 {
		return []string{footerLeft + strings.Repeat(" ", pad) + footerRight}
	}
	return []string{footerLeft, footerRight}
}

// glyphs are the characters that differ between the Unicode and the ASCII screen.
type glyphs struct{ rule, bullet, dot, ellipsis string }

func glyphsFor(unicode bool) glyphs {
	if unicode {
		return glyphs{rule: "─", bullet: "❯", dot: "·", ellipsis: "…"}
	}
	return glyphs{rule: "-", bullet: ">", dot: "|", ellipsis: "..."}
}

// cols is the display width of s, which has no escape sequence (style.Width): the screen's own
// characters (ASCII, Braille, ─, ❯, ·) are one column wide; a cloud name may hold wider ones.
func cols(s string) int { return style.Width(s) }

// cutMiddle shortens s to at most width columns by replacing its middle with mark, keeping
// as much of each end. A string that fits is returned as is.
func cutMiddle(s string, width int, mark string) string {
	if cols(s) <= width {
		return s
	}
	keep := max(width-cols(mark), 0)
	head := style.Head(s, (keep+1)/2)
	return head + mark + style.Tail(s[len(head):], keep-cols(head))
}
