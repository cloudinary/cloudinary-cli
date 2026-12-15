package summary

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/style"
)

// hostile is text a service could send that drives or fools a terminal: an escape sequence, a
// title change, a C1 CSI, a newline and a bidirectional override.
const hostile = "a\x1b[2J\x1b]0;t\x07\U0000009B\n\U0000202Eb\x7f"

// hostileText is hostile as Text writes it.
const hostileText = `a\x1b[2J\x1b]0;t\x07` + `\` + `u009b\n` + `\` + `u202eb\x7f`

// rawTerminalRune reports whether r must never reach a terminal raw from a value.
func rawTerminalRune(r rune) bool {
	return r < 0x20 && r != '\n' || r == 0x7f || r >= 0x80 && r < 0xa0 || r == utf8.RuneError ||
		r == 0x2028 || r == 0x2029 || unicode.Is(unicode.Cf, r)
}

// TestTextWritesValuesOut: every value Text shows is written through style.Visible, styled or
// not; the summary's own newlines are the only ones, one per line.
func TestTextWritesValuesOut(t *testing.T) {
	t.Parallel()
	ok := Summary{OK: true, Outcome: "Found " + hostile + ".", Warnings: []string{hostile}, Tips: []string{hostile},
		NextActions: []output.NextAction{{Command: "cld url " + hostile, Kind: output.ActionRun, Description: hostile}}}
	fail := Summary{Error: &clierr.Error{Code: clierr.API, Message: "Rejected: " + hostile, Fix: "Fix " + hostile,
		APIMessage: hostile}, Completed: true, Outcome: hostile}
	dry := Summary{OK: true, DryRun: true, Outcome: hostile}
	for name, c := range map[string]struct {
		s     Summary
		lines int
	}{"success": {ok, 4}, "failure": {fail, 4}, "dry run": {dry, 1}} {
		for _, p := range []style.Profile{style.Plain, {Mode: style.TrueColor, Unicode: true}, {Mode: style.Color256}} {
			got := c.s.StyledText(p)
			if n := strings.Count(got, "\n"); n != c.lines {
				t.Errorf("%s %v: %d lines, want %d: %q", name, p, n, c.lines, got)
			}
			plain := style.Strip(got)
			for _, r := range plain {
				if rawTerminalRune(r) {
					t.Errorf("%s %v: raw %U in %q", name, p, r, got)
				}
			}
			if !strings.Contains(plain, hostileText) {
				t.Errorf("%s %v: the text form %q is missing from %q", name, p, hostileText, plain)
			}
		}
	}
}

// TestActionTextNotRunnableWhenWrittenOut: a command whose value Visible had to write out is no
// longer the command to run, so it is never shown as "Next:"; a template keeps its label, and a
// command with nothing to write out is unchanged. The JSON line keeps the exact command.
func TestActionTextNotRunnableWhenWrittenOut(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		a    output.NextAction
		want string
	}{
		{output.NextAction{Command: "cld url 'a\x1bb'", Kind: output.ActionRun}, `Next (by hand): cld url 'a\x1bb'`},
		{output.NextAction{Command: "cld url 'a\U0000202Eb'", Kind: output.ActionRun}, `Next (by hand): cld url 'a` + `\` + `u202eb'`},
		{output.NextAction{Command: "cld url café", Kind: output.ActionRun}, "Next: cld url café"},
		{output.NextAction{Command: "cld url x", Kind: output.ActionRun, Description: "d\x1b"}, `Next: cld url x (d\x1b)`},
		{output.NextAction{Command: "cld url <id\x1b>", Kind: output.ActionTemplate}, `Next (fill in the placeholders): cld url <id\x1b>`},
		{output.NextAction{Command: "open\x1b", Kind: output.ActionHuman}, `Next (by hand): open\x1b`},
	} {
		if got := actionText(c.a); got != c.want {
			t.Errorf("actionText(%+q) = %q, want %q", c.a.Command, got, c.want)
		}
		line := Summary{OK: true, NextActions: []output.NextAction{c.a}}.JSONLine()
		var v struct {
			NextActions []jsonAction `json:"next_actions"`
		}
		if err := json.Unmarshal([]byte(line), &v); err != nil || len(v.NextActions) != 1 ||
			v.NextActions[0].Command != c.a.Command || v.NextActions[0].Kind != c.a.Kind {
			t.Errorf("JSON line %s does not keep the action %+v exactly (%v)", line, c.a, err)
		}
	}
}

// TestJSONLineNoRawTerminalBytes: with any control or format character in any value, the JSON
// line holds none of them raw (JSON escapes the C0 controls; DEL, the C1 controls and the
// format characters are escaped too) and decodes to the exact values.
func TestJSONLineNoRawTerminalBytes(t *testing.T) {
	t.Parallel()
	values := []string{hostile, "\x00\b\r\n\t", "\x7f", "\U0000009B", "\U0000202E\U00002066\U0000200B\U0000FEFF",
		"\U0000061C\U0000180E\U00002028\U00002029", "tag\U000E0041", "family \U0001F468\U0000200D\U0001F469",
		"café 日本語 \U00002764\U0000FE0F"}
	for _, v := range values {
		s := Summary{Error: &clierr.Error{Code: clierr.API, Message: v, Fix: v, APIMessage: v}, Warnings: []string{v},
			Tips: []string{v}, Completed: true, Outcome: v,
			NextActions: []output.NextAction{{Command: v, Kind: output.ActionRun, Description: v}}}
		line := s.JSONLine()
		for _, r := range line {
			if r < 0x20 || rawTerminalRune(r) {
				t.Errorf("JSON line for %+q holds a raw %U: %q", v, r, line)
			}
		}
		var got struct {
			Outcome string   `json:"outcome"`
			Warn    []string `json:"warnings"`
			Tips    []string `json:"tips"`
			Error   struct {
				Message, Fix string
				API          string `json:"api_message"`
			} `json:"error"`
			Next []jsonAction `json:"next_actions"`
		}
		if err := json.Unmarshal([]byte(line), &got); err != nil {
			t.Fatalf("JSON line for %+q is not JSON: %v: %q", v, err, line)
		}
		for name, g := range map[string]string{"outcome": got.Outcome, "warning": got.Warn[0], "tip": got.Tips[0],
			"message": got.Error.Message, "fix": got.Error.Fix, "api_message": got.Error.API,
			"command": got.Next[0].Command, "description": got.Next[0].Description} {
			if g != v {
				t.Errorf("%s: decoded %+q, want the exact %+q", name, g, v)
			}
		}
	}
	// Ordinary text is written as is, not escaped.
	if line := (Summary{OK: true, Warnings: []string{"café 日本語"}}).JSONLine(); line != `{"ok":true,"warnings":["café 日本語"]}` {
		t.Errorf("ordinary text changed: %s", line)
	}
}
