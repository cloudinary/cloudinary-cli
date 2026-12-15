package cli

import (
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/style"
)

// Styling, for people at a terminal: help on stdout and the run's messages on stderr. Each
// stream has its own profile (style.Detect): it is styled only when that stream is a
// terminal, NO_COLOR is empty, TERM is not "dumb", CI is neither "true" nor "1", and on
// Windows in Windows Terminal with escape sequences on. Styling only ever adds SGR escape
// sequences: with them removed the bytes are those of an unstyled run, which is what every
// pipe, agent and CI run gets. JSON (help with --json, the summary line) is never styled.

// stdoutStyle is the style profile of the run's stdout.
func stdoutStyle(rc *runctx.Context) style.Profile {
	return style.Detect(style.Facts{
		Terminal: rc.StdoutIsTerminal, Getenv: rc.Getenv, GOOS: rc.GOOSName(), EnableVT: rc.EnableVirtualTerminal,
	})
}

// stderrStyle is the style profile of the run's stderr.
func stderrStyle(rc *runctx.Context) style.Profile {
	return style.Detect(style.Facts{
		Terminal: rc.StderrIsTerminal, Getenv: rc.Getenv, GOOS: rc.GOOSName(), EnableVT: rc.EnableStderrVirtualTerminal,
	})
}

// helpKind is the kind of section a help line is in, which decides how its entries are
// styled.
type helpKind int

const (
	helpPlain    helpKind = iota // usage, examples, long text: not styled
	helpCommands                 // one command per line: its name in the accent colour
	helpFlags                    // one flag per line: the flag names bold
)

// helpHeading reports whether line is a section heading of text help, and the section it
// starts: the headings the help renderers write (helpText, and apicmd's for `cld api`), and the
// old options of `cld admin` and `cld uploader`.
func helpHeading(line string) (helpKind, bool) {
	switch line {
	case "Usage:", "Examples:":
		return helpPlain, true
	case "Commands:":
		return helpCommands, true
	case "Flags:", "Global flags:", "Parameters:":
		return helpFlags, true
	}
	if strings.HasSuffix(line, ":") &&
		(strings.HasPrefix(line, `Parameters matching "`) || strings.HasPrefix(line, "Old options (")) {
		return helpFlags, true
	}
	return helpPlain, false
}

// The markers groupHelp puts after an API operation that writes.
var helpMarkers = []string{"[destructive]", "[write]"}

// styleHelp styles text help for a stream with profile p: section headings bold; in a
// commands list, each command's name in the accent colour and a [destructive] or [write]
// marker at the line's end in the warning colour; in a flags list, the flag names (-x, --long)
// bold; the trailing "Run `...`" hints faint. Everything else, examples included, keeps the
// terminal's colour. It only adds escape sequences: style.Strip(styleHelp(text, p)) == text.
// With a profile that styles nothing it returns text unchanged.
func styleHelp(text string, p style.Profile) string {
	if !p.Enabled() {
		return text
	}
	lines := strings.Split(text, "\n")
	section := helpPlain
	for i, line := range lines {
		if line == "" || line[0] != ' ' {
			// A line that is not indented ends the section it was in.
			section = helpPlain
			if s, ok := helpHeading(line); ok {
				section = s
				lines[i] = p.Bold(line)
			} else if strings.HasPrefix(line, "Run `") {
				lines[i] = p.Faint(line)
			}
			continue
		}
		switch section {
		case helpCommands:
			lines[i] = styleCommandLine(line, p)
		case helpFlags:
			lines[i] = styleFlagLine(line, p)
		}
	}
	return strings.Join(lines, "\n")
}

// styleCommandLine styles one line of a commands list: the name, the first word after the
// indent, in the accent colour, and a write marker at the end in the warning colour.
func styleCommandLine(line string, p style.Profile) string {
	body := strings.TrimLeft(line, " ")
	indent := line[:len(line)-len(body)]
	name, rest, found := strings.Cut(body, " ")
	if found {
		rest = " " + rest
	}
	for _, m := range helpMarkers {
		if before, ok := strings.CutSuffix(rest, " "+m); ok {
			rest = before + " " + p.Color(m, style.Warning)
			break
		}
	}
	return indent + p.Color(name, style.Accent) + rest
}

// styleFlagLine styles one line of a flags list. Its left column runs from the first word to
// the first run of two spaces; when it starts with a flag (-x or --long), each flag name in
// it is bold, and its value's name and the description are not. In root help's grouped global
// flags ("  Output:  --json  --jq <expression>") the group's name is left as is and each flag
// name after it is bold. Any other line (a note under a parameters list) is left as is.
func styleFlagLine(line string, p style.Profile) string {
	body := strings.TrimLeft(line, " ")
	indent := line[:len(line)-len(body)]
	if word, rest, ok := strings.Cut(body, "  "); ok && strings.HasSuffix(word, ":") && !strings.HasPrefix(word, "-") {
		return indent + word + "  " + boldFlags(rest, p) // a group of global flags
	}
	if !strings.HasPrefix(body, "-") {
		return line
	}
	left, rest, found := strings.Cut(body, "  ")
	if found {
		rest = "  " + rest
	}
	return indent + boldFlags(left, p) + rest
}

// boldFlags returns s with each flag name in it bold: a run of letters, digits, '-' and '_'
// that starts with '-' at the start of s or after a space, '(' or '/' ("-q/--ids",
// "(--non-interactive)"), and has a letter or digit after its dashes.
func boldFlags(s string, p style.Profile) string {
	var b strings.Builder
	i := 0
	for i < len(s) {
		if s[i] == '-' && (i == 0 || strings.IndexByte(" (/", s[i-1]) >= 0) {
			j := i
			for j < len(s) && s[j] == '-' {
				j++
			}
			if j-i <= 2 && j < len(s) && isFlagChar(s[j]) && s[j] != '-' {
				for j < len(s) && isFlagChar(s[j]) {
					j++
				}
				b.WriteString(p.Bold(s[i:j]))
				i = j
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// isFlagChar reports whether c can be part of a flag's name.
func isFlagChar(c byte) bool {
	return c == '-' || c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}
