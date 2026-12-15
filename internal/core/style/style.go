// Package style decides whether a stream is styled, and styles text for it: colour and
// attributes as SGR escape sequences, for people at a terminal.
//
// Styling only ever adds escape sequences: with them removed (Strip), styled text is the
// unstyled text byte for byte. Each stream has its own Profile, decided by Detect from facts
// the caller injects (whether that stream is a terminal, the environment, the platform), so
// stdout and stderr are styled independently. A Profile whose Mode is None styles nothing:
// every helper returns its input unchanged, so pipes, agents and CI see exactly the plain text.
//
// The package does no work until it is called: no package-level state is computed at start.
package style

import (
	"strconv"
	"strings"
)

// Mode is how a stream is coloured.
type Mode int

const (
	// None writes no escape sequence at all.
	None Mode = iota
	// Color256 uses the nearest colours of the xterm 256-colour palette.
	Color256
	// TrueColor uses 24-bit colours.
	TrueColor
)

// Color is a 24-bit foreground colour.
type Color struct{ R, G, B uint8 }

// The palette. Foreground only: body text keeps the terminal's own colour, so output reads on
// light and dark themes alike. In 256-colour mode each is drawn as the nearest colour of the
// xterm colour cube or grey ramp (Nearest256), never one of the 16 colours themes redefine.
var (
	// Accent is Cloudinary blue, for headings and names a person looks for.
	Accent = Color{0x3F, 0x5F, 0xFF}
	// Logo is the lighter blue of the logo.
	Logo = Color{0x6F, 0x8B, 0xFF}
	// Error is red, for the message of a failure.
	Error = Color{0xE5, 0x48, 0x4D}
	// Warning is amber, for warnings and for markers of writes.
	Warning = Color{0xD9, 0x82, 0x2B}
	// Success is green.
	Success = Color{0x2E, 0x9E, 0x6B}
)

// Profile is how one stream is styled: its colour mode, and whether it can draw Unicode
// beyond ASCII (box drawing, bullets, the logo).
type Profile struct {
	Mode    Mode
	Unicode bool
}

// Plain is the profile that styles nothing and draws ASCII only.
var Plain = Profile{}

// Enabled reports whether p writes escape sequences.
func (p Profile) Enabled() bool { return p.Mode != None }

// Attr is one SGR attribute or colour, as its parameters (for example "1" or "38;5;63").
// The zero Attr adds nothing.
type Attr string

// The attributes. There is no background attribute: a background is never set.
const (
	Bold  Attr = "1"
	Faint Attr = "2"
)

// reset ends every styled run.
const reset = "\x1b[0m"

// Fg is the attribute that sets the foreground to c in p's mode: a 24-bit colour, or the
// nearest colour of the xterm 256-colour palette. With None it is the zero Attr.
func (p Profile) Fg(c Color) Attr {
	switch p.Mode {
	case TrueColor:
		return Attr("38;2;" + strconv.Itoa(int(c.R)) + ";" + strconv.Itoa(int(c.G)) + ";" + strconv.Itoa(int(c.B)))
	case Color256:
		return Attr("38;5;" + strconv.Itoa(Nearest256(c)))
	}
	return ""
}

// Paint returns text in the attributes attrs, each line of it a run of its own that ends with
// a reset, so no style is left open at a line's end. Newlines and empty lines are left as
// they are. With None, no attribute or no text, it returns text unchanged.
func (p Profile) Paint(text string, attrs ...Attr) string {
	if p.Mode == None || text == "" {
		return text
	}
	var params []string
	for _, a := range attrs {
		if a != "" {
			params = append(params, string(a))
		}
	}
	if len(params) == 0 {
		return text
	}
	start := "\x1b[" + strings.Join(params, ";") + "m"
	var b strings.Builder
	for i, line := range strings.Split(text, "\n") {
		if i > 0 {
			b.WriteByte('\n')
		}
		if line != "" {
			b.WriteString(start + line + reset)
		}
	}
	return b.String()
}

// Bold returns text in bold.
func (p Profile) Bold(text string) string { return p.Paint(text, Bold) }

// Faint returns text faint (dim).
func (p Profile) Faint(text string) string { return p.Paint(text, Faint) }

// Color returns text in the foreground colour c.
func (p Profile) Color(text string, c Color) string { return p.Paint(text, p.Fg(c)) }

// Strip removes the SGR escape sequences (ESC [ params m) from s. Other bytes are kept.
func Strip(s string) string {
	if !strings.Contains(s, "\x1b[") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && (s[j] == ';' || s[j] >= '0' && s[j] <= '9') {
				j++
			}
			if j < len(s) && s[j] == 'm' {
				i = j
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// cubeLevels are the channel values of the xterm 6x6x6 colour cube (indices 16 to 231).
var cubeLevels = [6]int{0, 95, 135, 175, 215, 255}

// Nearest256 returns the index of the colour of the xterm 256-colour palette nearest to c by
// squared distance in RGB, among the colour cube (16 to 231) and the grey ramp (232 to 255).
// The 16 system colours (0 to 15) are left out: terminal themes redefine them.
func Nearest256(c Color) int {
	best, bestD := 16, -1
	consider := func(idx, r, g, b int) {
		dr, dg, db := int(c.R)-r, int(c.G)-g, int(c.B)-b
		if d := dr*dr + dg*dg + db*db; bestD < 0 || d < bestD {
			best, bestD = idx, d
		}
	}
	for ri, r := range cubeLevels {
		for gi, g := range cubeLevels {
			for bi, b := range cubeLevels {
				consider(16+36*ri+6*gi+bi, r, g, b)
			}
		}
	}
	for i := range 24 {
		v := 8 + 10*i
		consider(232+i, v, v, v)
	}
	return best
}
