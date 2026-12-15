package cli

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/style"
)

// wideResult is a list like `cld ls`, wider than 60 columns, with its outcome.
func wideResult() output.Result {
	rec := func(id string, bytes int, url string) output.Record {
		return output.NewRecord("public_id",
			output.Field{Name: "public_id", Value: id},
			output.Field{Name: "format", Value: "jpg"},
			output.Field{Name: "bytes", Value: bytes},
			output.Field{Name: "secure_url", Value: url},
		)
	}
	res := output.List(
		rec("products/hero", 123456, "https://res.cloudinary.com/demo/image/upload/v1731000000/products/hero.jpg"),
		rec("sample", 42, "https://res.cloudinary.com/demo/image/upload/v1/sample.jpg"),
	)
	res.Outcome = "2 assets."
	return res
}

// fitRun runs `cld wide` and args with stdout and stderr both terminals or both piped.
func fitRun(t *testing.T, args []string, tty bool, width int, env map[string]string) result {
	t.Helper()
	return fitRunStreams(t, args, tty, tty, width, env)
}

// fitRunStreams runs `cld wide` and args with stdout and stderr each a terminal or not, the
// terminal width readable (width > 0) or not, in env (with a UTF-8 locale unless env sets
// one). It follows the Unix rules for styling on every machine, so the locale decides the
// character set (an ASCII terminal is one of the cases); Windows' rules are style.Detect's tests.
func fitRunStreams(t *testing.T, args []string, stdoutTTY, stderrTTY bool, width int, env map[string]string) result {
	t.Helper()
	env = maps.Clone(env)
	if env == nil {
		env = map[string]string{}
	}
	if _, ok := env["LANG"]; !ok {
		env["LANG"] = "en_US.UTF-8"
	}
	rc, _, _ := runctx.NewTest("", env)
	rc.GOOS = "linux"
	rc.StdoutIsTerminal, rc.StderrIsTerminal = stdoutTTY, stderrTTY
	rc.EnableVirtualTerminal = func() bool { return true }
	rc.EnableStderrVirtualTerminal = func() bool { return true }
	if width > 0 {
		rc.TerminalWidth = func() (int, bool) { return width, true }
	} else {
		rc.TerminalWidth = func() (int, bool) { return 0, false }
	}
	return runWith(context.Background(), rc, append([]string{"wide"}, args...), returning("wide", wideResult(), nil))
}

const shortenedTipLine = "Tip: " + output.ShortenedTip + "\n"

// TestTableFitsTerminal: on a terminal 41 to 80 columns wide a wide table is shortened to fit,
// its header bold, its IDs whole, and the run adds the tip; too narrow for it to fit, nothing
// is cut; piped, with styling off, with an unread
// width, or in a machine mode, stdout is today's and there is no tip.
func TestTableFitsTerminal(t *testing.T) {
	t.Parallel()
	piped := fitRun(t, nil, false, 60, nil)
	wantTable, _, _ := output.Table(wideResult())
	if piped.stdout != string(wantTable) || piped.stderr != "2 assets.\n" || piped.code != 0 {
		t.Fatalf("piped: %q %q %d", piped.stdout, piped.stderr, piped.code)
	}

	for _, w := range []int{41, 60, 80} {
		got := fitRun(t, nil, true, w, nil)
		where := fmt.Sprintf("width %d", w)
		text := style.Strip(got.stdout)
		for i, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
			if n := utf8.RuneCountInString(line); n > w {
				t.Errorf("%s: line %d is %d columns: %q", where, i, n, line)
			}
		}
		for _, id := range []string{"\nproducts/hero ", "\nsample "} {
			if !strings.Contains(text, id) {
				t.Errorf("%s: ID %q not whole: %q", where, id, text)
			}
		}
		if !strings.HasPrefix(got.stdout, "\x1b[1mPUBLIC_ID") || !strings.Contains(text, "…") {
			t.Errorf("%s: header not bold or nothing cut: %q", where, got.stdout)
		}
		if style.Strip(got.stderr) != "2 assets.\n"+shortenedTipLine || got.code != 0 {
			t.Errorf("%s: stderr %q, exit %d", where, got.stderr, got.code)
		}
	}

	// Too narrow to fit even with every allowed cut (41 columns at least, as SECURE_URL is
	// kept whole): nothing is cut, only the header is bold, and there is no tip.
	if got := fitRun(t, nil, true, 40, nil); got.stdout != tableHeaderBold(piped.stdout) || style.Strip(got.stderr) != piped.stderr {
		t.Errorf("width 40: %q %q", got.stdout, got.stderr)
	}
	// Wide enough: only the header is bold, and there is no tip.
	if got := fitRun(t, nil, true, 200, nil); got.stdout != tableHeaderBold(piped.stdout) || style.Strip(got.stderr) != piped.stderr {
		t.Errorf("width 200: %q %q", got.stdout, got.stderr)
	}
	// The width cannot be read: nothing is cut.
	if got := fitRun(t, nil, true, 0, nil); got.stdout != tableHeaderBold(piped.stdout) || style.Strip(got.stderr) != piped.stderr {
		t.Errorf("unread width: %q %q", got.stdout, got.stderr)
	}
	// Styling off: today's bytes.
	for _, env := range []map[string]string{{"NO_COLOR": "1"}, {"CI": "true"}, {"TERM": "dumb"}} {
		if got := fitRun(t, nil, true, 40, env); got != piped {
			t.Errorf("%v: %q %q", env, got.stdout, got.stderr)
		}
	}
	// Machine modes on a terminal are the same as piped, with no tip.
	for _, mode := range [][]string{{"--json"}, {"--ndjson"}, {"-q"}, {"-0"}, {"--jq", ".[0]"}} {
		on, off := fitRun(t, mode, true, 40, nil), fitRun(t, mode, false, 40, nil)
		if on.stdout != off.stdout || style.Strip(on.stderr) != off.stderr || strings.Contains(on.stderr, "shortened") {
			t.Errorf("%q: on a terminal %q %q, piped %q %q", mode, on.stdout, on.stderr, off.stdout, off.stderr)
		}
	}
	// --fields that fit: no cut, no tip; --fields that do not: cut, with the tip.
	if got := fitRun(t, []string{"--fields", "public_id,bytes"}, true, 40, nil); strings.Contains(got.stderr, "shortened") ||
		strings.Contains(got.stdout, "…") {
		t.Errorf("--fields that fit: %q %q", got.stdout, got.stderr)
	}
	if got := fitRun(t, []string{"--fields", "format,secure_url"}, true, 40, nil); !strings.HasSuffix(style.Strip(got.stderr), shortenedTipLine) {
		t.Errorf("--fields format,secure_url: %q %q", got.stdout, got.stderr)
	}
	// Without the ID field the first column is the ID, and it is never cut.
	if got := fitRun(t, []string{"--fields", "secure_url"}, true, 40, nil); got.stdout != tableHeaderBold(fitRun(t, []string{"--fields", "secure_url"}, false, 40, nil).stdout) {
		t.Errorf("--fields secure_url: %q %q", got.stdout, got.stderr)
	}
	// ASCII terminal: the mark is "...".
	if got := fitRun(t, nil, true, 60, map[string]string{"LANG": "C"}); !strings.Contains(got.stdout, "...") || strings.Contains(got.stdout, "…") {
		t.Errorf("ASCII: %q", got.stdout)
	}
}

// TestTableTipTextOnly: with --json there is no table, so no tip; with --quiet no hint is
// written at all.
func TestTableTipTextOnly(t *testing.T) {
	t.Parallel()
	if got := fitRun(t, []string{"--json"}, true, 40, nil); strings.Contains(got.stderr, "shortened") {
		t.Errorf("--json: %q", got.stderr)
	}
	if got := fitRun(t, []string{"--quiet"}, true, 40, nil); got.stderr != "" {
		t.Errorf("--quiet: %q", got.stderr)
	}
}

// TestTableNotShortenedWithoutTip: a table is shortened only when the run can say so on a
// styled stderr terminal. With --quiet (--fields public_id,asset_folder --quiet on 40 columns)
// or with stderr piped, every value stays whole, the header may still
// be bold, and stderr is byte for byte the piped run's.
func TestTableNotShortenedWithoutTip(t *testing.T) {
	t.Parallel()
	piped := fitRun(t, nil, false, 60, nil)
	got := fitRun(t, []string{"--quiet"}, true, 60, nil)
	if got.stdout != tableHeaderBold(piped.stdout) || got.stderr != "" {
		t.Errorf("--quiet: %q %q", got.stdout, got.stderr)
	}
	got = fitRunStreams(t, nil, true, false, 60, nil)
	if got.stdout != tableHeaderBold(piped.stdout) || got.stderr != piped.stderr {
		t.Errorf("stderr piped: %q %q, want stderr %q", got.stdout, got.stderr, piped.stderr)
	}
	// Stderr a terminal with styling off (NO_COLOR applies to both streams): today's bytes.
	if got := fitRunStreams(t, nil, true, true, 60, map[string]string{"NO_COLOR": "1"}); got != piped {
		t.Errorf("NO_COLOR: %q %q", got.stdout, got.stderr)
	}
	// Both styled terminals, not quiet: cut, with the tip.
	if got := fitRun(t, nil, true, 60, nil); !strings.Contains(got.stdout, "…") || !strings.Contains(got.stderr, "shortened") {
		t.Errorf("both terminals: %q %q", got.stdout, got.stderr)
	}
}

// TestTableModeFollowsNoPages: the table is never shortened on one page and not another,
// because table mode never follows pages (followsPages): only -q, -0 and --ndjson do.
func TestTableModeFollowsNoPages(t *testing.T) {
	t.Parallel()
	for m, want := range map[outputMode]bool{modeTable: false, modeJSON: false, modeIDs: true, modeNull: true, modeNDJSON: true} {
		if got := (&runState{mode: m}).followsPages(); got != want {
			t.Errorf("mode %d follows pages: %v, want %v", m, got, want)
		}
	}
}

// TestTableControlsReachNoTerminal: public_id values that clear the screen and
// set the window title are written out as text in the table, piped and on a terminal alike;
// JSON carries the exact value (escaped as JSON does), and -q the exact ID.
func TestTableControlsReachNoTerminal(t *testing.T) {
	t.Parallel()
	res := output.List(
		output.NewRecord("public_id", output.Field{Name: "public_id", Value: "a\x1b[2J"}, output.Field{Name: "note", Value: "\x1b]0;title\x07"}),
	)
	run := func(args []string, tty bool) result {
		rc, _, _ := runctx.NewTest("", map[string]string{"LANG": "en_US.UTF-8", "WT_SESSION": "test"})
		rc.StdoutIsTerminal, rc.StderrIsTerminal = tty, tty
		rc.EnableVirtualTerminal = func() bool { return true }
		rc.EnableStderrVirtualTerminal = func() bool { return true }
		rc.TerminalWidth = func() (int, bool) { return 20, true }
		return runWith(context.Background(), rc, append([]string{"evil"}, args...), returning("evil", res, nil))
	}
	want := "PUBLIC_ID  NOTE\n" + `a\x1b[2J   \x1b]0;title\x07` + "\n"
	if got := run(nil, false); got.stdout != want {
		t.Errorf("piped: %q, want %q", got.stdout, want)
	}
	// On 20 columns the written-out text is cut like any other: never half an escape sequence.
	cut := "PUBLIC_ID  NOTE\n" + `a\x1b[2J   \x1b]0;t…` + "\n"
	if got := run(nil, true); style.Strip(got.stdout) != cut || strings.ContainsAny(style.Strip(got.stdout), "\x1b\x07") {
		t.Errorf("terminal: %q", got.stdout)
	}
	if got := run([]string{"--json"}, true); got.stdout != `[{"public_id":"a\u001b[2J","note":"\u001b]0;title\u0007"}]`+"\n" {
		t.Errorf("--json: %q", got.stdout)
	}
	if got := run([]string{"-q"}, false); got.stdout != "a\x1b[2J\n" {
		t.Errorf("-q: %q", got.stdout)
	}
}
