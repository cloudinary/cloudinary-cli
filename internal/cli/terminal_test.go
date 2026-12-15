package cli

import (
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/style"
)

// screen is a tiny terminal emulator for tests: it applies text written to a terminal of width
// columns (0: no wrapping) to a screen buffer and returns the lines left on the screen. It
// knows printable text, "\n" (new line, as a terminal's output processing turns it into CR LF),
// "\r", erase to the end of the line (ESC [ K) and SGR sequences (ESC [ ... m, which change no
// text). Any other escape sequence, cursor-up and cursor-hide among them, fails the test.
func screen(t *testing.T, s string, width int) []string {
	t.Helper()
	lines := []string{""}
	row, col := 0, 0
	put := func(r rune) {
		if width > 0 && col == width {
			row, col = row+1, 0
			if row == len(lines) {
				lines = append(lines, "")
			}
		}
		line := []rune(lines[row])
		for len(line) < col {
			line = append(line, ' ')
		}
		if col < len(line) {
			line[col] = r
		} else {
			line = append(line, r)
		}
		lines[row] = string(line)
		col++
	}
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		switch r := rs[i]; r {
		case '\n':
			row, col = row+1, 0
			if row == len(lines) {
				lines = append(lines, "")
			}
		case '\r':
			col = 0
		case 0x1b:
			j := i + 1
			if j >= len(rs) || rs[j] != '[' {
				t.Fatalf("escape without [ at %d in %q", i, s)
			}
			j++
			for j < len(rs) && (rs[j] == ';' || rs[j] == '?' || rs[j] >= '0' && rs[j] <= '9') {
				j++
			}
			if j >= len(rs) {
				t.Fatalf("unfinished escape at %d in %q", i, s)
			}
			switch seq := string(rs[i : j+1]); {
			case rs[j] == 'm' && !strings.Contains(seq, "?"):
			case seq == "\x1b[K":
				line := []rune(lines[row])
				if col < len(line) {
					lines[row] = string(line[:col])
				}
			default:
				t.Fatalf("escape sequence %q is not allowed (at %d in %q)", seq, i, s)
			}
			i = j
		default:
			put(r)
		}
	}
	return lines
}

// settled is the text a terminal shows once s has been written to it: screen's lines, with
// their trailing spaces dropped, joined with newlines (so text ending in a newline ends in one).
func settled(t *testing.T, s string) string {
	t.Helper()
	lines := screen(t, s, 0)
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " ")
	}
	return strings.Join(lines, "\n")
}

// progressLine matches a plain progress line of runctx.Progress: "<event>" or
// "<event>: name=value ...".
var progressLine = regexp.MustCompile(`^(rate_limited|[a-z_]+\.[a-z_]+)(: [a-z_]+=.*)?$`)

// withoutProgress returns text without its plain progress lines.
func withoutProgress(text string) string {
	var out []string
	for _, l := range strings.SplitAfter(text, "\n") {
		if l != "" && !progressLine.MatchString(strings.TrimSuffix(l, "\n")) {
			out = append(out, l)
		}
	}
	return strings.Join(out, "")
}

// asPiped is what a run on terminals leaves for a person to read, comparable with the same run
// piped: escape sequences gone, the live progress line settled (it leaves nothing), and the
// progress lines of both dropped, as the live line replaces them on a terminal. It is used by
// the identity tests; the live line itself is tested in live_test.go.
func asPiped(t *testing.T, r result) result {
	t.Helper()
	return result{
		stdout: style.Strip(r.stdout),
		stderr: withoutProgress(style.Strip(settled(t, r.stderr))),
		code:   r.code,
	}
}

// tableHeaderBold is table as a terminal shows it when nothing needs shortening: the header
// row (its first line) bold.
func tableHeaderBold(table string) string {
	header, rest, _ := strings.Cut(table, "\n")
	return "\x1b[1m" + header + "\x1b[0m\n" + rest
}

// keysBold is a record's `name: value` lines as a terminal shows them: each `name:` bold.
func keysBold(record string) string {
	lines := strings.SplitAfter(record, "\n")
	for i, l := range lines {
		if name, rest, ok := strings.Cut(l, ": "); ok {
			lines[i] = "\x1b[1m" + name + ":\x1b[0m " + rest
		}
	}
	return strings.Join(lines, "")
}

// styleAllowed reports, from the environment and terminal state alone (never from the code
// under test), whether a stream may carry styling: it is a terminal, NO_COLOR is empty, TERM
// is not "dumb", CI is neither "true" nor "1", and on Windows it is Windows Terminal.
func styleAllowed(env map[string]string, terminal bool) bool {
	if !terminal || env["NO_COLOR"] != "" || env["TERM"] == "dumb" || env["CI"] == "true" || env["CI"] == "1" {
		return false
	}
	return runtime.GOOS != "windows" || env["WT_SESSION"] != ""
}

// machineMode reports whether args choose a machine output mode (--json, --ndjson, -q, -0,
// --jq), whose stdout is exact on every terminal.
func machineMode(args []string) bool {
	for _, a := range args {
		switch {
		case a == "--json", a == "--ndjson", a == "-q", a == "--ids", a == "-0", a == "--null", a == "--jq",
			strings.HasPrefix(a, "--jq="), strings.HasPrefix(a, "--json="):
			return true
		}
	}
	return false
}

// checkExactOrStyled checks stream text got against want: byte for byte wherever the promise
// is exact (styling not allowed on the stream, or exact set), and with SGR escapes removed
// where styling is allowed, which must then be the only escapes.
func checkExactOrStyled(t *testing.T, where, stream, got, want string, allowed, exact bool) {
	t.Helper()
	if !allowed || exact {
		if got != want {
			t.Errorf("%s: %s is not exact\n got %q\nwant %q", where, stream, got, want)
		}
		return
	}
	if s := style.Strip(got); s != want || strings.Contains(s, "\x1b") {
		t.Errorf("%s: %s differs with escapes removed\n got %q\nwant %q", where, stream, got, want)
	}
}
