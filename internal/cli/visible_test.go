package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/interact"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/shellword"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/style"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/summary"
)

// uesc is the text style.Visible writes for the rune with four hexadecimal digits h (spelt out
// so no source line holds the escape itself).
func uesc(h string) string { return `\` + "u" + h }

// hostilePayloads are values a service (or a file name) could carry that drive or fool a
// terminal, each with the text form style.Visible writes for it.
var hostilePayloads = []struct{ name, raw, text string }{
	{"ESC[2J", "\x1b[2J", `\x1b[2J`},
	{"OSC title BEL", "\x1b]0;pwned\x07", `\x1b]0;pwned\x07`},
	{"raw 0x9b byte", "\x9b31m", `\x9b31m`},
	{"U+009B", "\U0000009B31m", uesc("009b") + "31m"},
	{"BS", "ab\bc", `ab\x08c`},
	{"DEL", "a\x7fb", `a\x7fb`},
	{"NUL", "a\x00b", `a\x00b`},
	{"CR", "a\rb", `a\rb`},
	{"LF", "a\nFix: rm -rf", `a\nFix: rm -rf`},
	{"U+202E", "a\U0000202Eb", "a" + uesc("202e") + "b"},
	{"U+2066", "a\U00002066b", "a" + uesc("2066") + "b"},
	{"U+200B", "a\U0000200Bb", "a" + uesc("200b") + "b"},
	{"U+FEFF", "a\U0000FEFFb", "a" + uesc("feff") + "b"},
}

// checkTerminalSafe checks text written to stderr in text mode: with the style's own SGR
// sequences removed, it holds no C0 control but newline, no DEL, no C1 control (as a rune or a
// raw byte), no format character and no line or paragraph separator; and it has exactly
// newlines newlines, the ones cld puts between its own lines.
func checkTerminalSafe(t *testing.T, where, stderr string, newlines int) {
	t.Helper()
	plain := style.Strip(stderr)
	for i := 0; i < len(plain); {
		r, size := utf8.DecodeRuneInString(plain[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			t.Errorf("%s: raw byte %#x in %q", where, plain[i], stderr)
		case r < 0x20 && r != '\n', r == 0x7f, r >= 0x80 && r < 0xa0:
			t.Errorf("%s: raw control %U in %q", where, r, stderr)
		case r == 0x2028, r == 0x2029, unicode.Is(unicode.Cf, r):
			t.Errorf("%s: raw format character %U in %q", where, r, stderr)
		}
		i += size
	}
	if n := strings.Count(plain, "\n"); n != newlines {
		t.Errorf("%s: %d newlines, want %d (cld's own): %q", where, n, newlines, stderr)
	}
}

// jsonLineOf is the JSON summary line at the end of stderr: from its last `{"ok"` (a prompt
// answered at a test terminal, which echoes nothing, leaves the line after the prompt).
func jsonLineOf(stderr string) string {
	return strings.TrimSuffix(stderr[max(0, strings.LastIndex(stderr, `{"ok"`)):], "\n")
}

// checkJSONLineSafe checks the summary line holds no raw control, invalid byte or format
// character: JSON escapes them all (U+FFFD, which stands for an invalid byte, is text).
func checkJSONLineSafe(t *testing.T, where, line string) {
	t.Helper()
	for i := 0; i < len(line); {
		r, size := utf8.DecodeRuneInString(line[i:])
		if r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 || r == utf8.RuneError && size == 1 ||
			r == 0x2028 || r == 0x2029 || unicode.Is(unicode.Cf, r) {
			t.Errorf("%s: raw %U in the summary line %q", where, r, line)
		}
		i += size
	}
}

// streamCase is one stream of human text on stderr that can carry a value from the service.
type streamCase struct {
	name string
	// cmd is a test command named "show" whose output carries v in this stream only.
	cmd func(v string) *cobra.Command
	// shown reports whether the text form of the value appears in text mode.
	shown bool
	// prompt runs with stdin a terminal answering "n".
	prompt bool
}

// streamCases are the streams: each test command puts the value in one place only.
func streamCases() []streamCase {
	ok := func(f func(*output.Result, string)) func(string) *cobra.Command {
		return func(v string) *cobra.Command {
			res := output.Object(output.NewRecord("id", output.Field{Name: "id", Value: "x"}))
			res.Outcome = "Shown."
			f(&res, v)
			return returning("show", res, nil)
		}
	}
	fail := func(f func(*clierr.Error, string)) func(string) *cobra.Command {
		return func(v string) *cobra.Command {
			e := &clierr.Error{Code: clierr.API, Message: "Rejected.", Fix: "Retry.", HTTPStatus: 400}
			f(e, v)
			return returning("show", output.Result{}, e)
		}
	}
	return []streamCase{
		{name: "outcome", shown: true, cmd: ok(func(r *output.Result, v string) { r.Outcome = "Found " + v + "." })},
		{name: "error message", shown: true, cmd: fail(func(e *clierr.Error, v string) {
			e.Message = "The API rejected the request (HTTP 400): " + v
		})},
		{name: "fix", shown: true, cmd: fail(func(e *clierr.Error, v string) { e.Fix = "Rename " + v + "." })},
		{name: "API message", cmd: fail(func(e *clierr.Error, v string) { e.APIMessage = v })},
		{name: "warning", shown: true, cmd: ok(func(r *output.Result, v string) { r.Warnings = []string{"Saw " + v} })},
		{name: "tip", shown: true, cmd: ok(func(r *output.Result, v string) { r.Tips = []string{"Try " + v} })},
		{name: "next action", shown: true, cmd: ok(func(r *output.Result, v string) {
			r.NextActions = []output.NextAction{{Command: "cld url '" + v + "'", Kind: output.ActionRun, Description: "About " + v}}
		})},
		{name: "prompt", shown: true, prompt: true, cmd: func(v string) *cobra.Command {
			return command("show", "Test command show.", func(rc *runctx.Context, _ []string) (output.Result, error) {
				if _, err := interact.Confirm(rc, "Remove "+v+"?"); err != nil {
					return output.Result{}, err
				}
				res := output.Batch()
				res.Outcome = "Nothing removed."
				return res, nil
			})
		}},
	}
}

// runShow runs the stream's test command with args, stderr (and stdout) a terminal or not, in
// env; a prompt case has stdin a terminal that answers "n".
func runShow(c streamCase, v string, args []string, terminal bool, env map[string]string) result {
	stdin := ""
	if c.prompt {
		stdin = "n\n"
	}
	rc, _, _ := runctx.NewTest(stdin, env)
	rc.StdoutIsTerminal, rc.StderrIsTerminal = terminal, terminal
	rc.StdinIsTerminal = c.prompt
	return runWith(context.Background(), rc, append([]string{"show"}, args...), c.cmd(v))
}

// TestStderrTextWritesValuesOut: every stream of human text on stderr (the outcome, the notice,
// the error message, fix and API message, warnings, tips, next actions and prompts) writes a
// control or format character from a value out as text, styled or not, on a terminal or not;
// only cld's own newlines are real, and the text form is there for a person to read.
func TestStderrTextWritesValuesOut(t *testing.T) {
	t.Parallel()
	envs := map[string]map[string]string{"styled": truecolor, "unstyled": {"NO_COLOR": "1"}}
	for _, c := range streamCases() {
		for envName, env := range envs {
			for _, terminal := range []bool{true, false} {
				base := runShow(c, "x", nil, terminal, env)
				lines := strings.Count(style.Strip(base.stderr), "\n")
				for _, p := range hostilePayloads {
					where := fmt.Sprintf("%s/%s/%s/terminal=%v", c.name, p.name, envName, terminal)
					got := runShow(c, p.raw, nil, terminal, env)
					if got.code != base.code {
						t.Errorf("%s: exit %d, want %d", where, got.code, base.code)
					}
					checkTerminalSafe(t, where, got.stderr, lines)
					if c.shown && !strings.Contains(style.Strip(got.stderr), p.text) {
						t.Errorf("%s: the text form %q is missing from %q", where, p.text, got.stderr)
					}
				}
			}
		}
	}
}

// TestNoticeWritesValuesOut: the notice the runner writes before the summary in text mode goes
// through style.Visible too, in every text mode and style.
func TestNoticeWritesValuesOut(t *testing.T) {
	t.Parallel()
	for _, p := range hostilePayloads {
		for _, prof := range []style.Profile{style.Plain, {Mode: style.TrueColor, Unicode: true}} {
			var b bytes.Buffer
			writeStderr(&b, stderrText, "No results for "+p.raw+".", summary.Summary{OK: true, Outcome: "Done."}, prof)
			checkTerminalSafe(t, "notice/"+p.name, b.String(), 2)
			if !strings.Contains(b.String(), p.text) {
				t.Errorf("notice/%s: the text form %q is missing from %q", p.name, p.text, b.String())
			}
		}
	}
}

// TestStderrJSONKeepsValuesExact: with --json the summary line is valid JSON with no raw
// control or format character, and decodes to the exact value; stdout is the exact data.
func TestStderrJSONKeepsValuesExact(t *testing.T) {
	t.Parallel()
	for _, c := range streamCases() {
		for _, terminal := range []bool{true, false} {
			for _, p := range hostilePayloads {
				where := fmt.Sprintf("%s/%s/terminal=%v", c.name, p.name, terminal)
				got := runShow(c, p.raw, []string{"--json"}, terminal, truecolor)
				line := jsonLineOf(got.stderr)
				checkJSONLineSafe(t, where, line)
				var v struct {
					Outcome string   `json:"outcome"`
					Warn    []string `json:"warnings"`
					Tips    []string `json:"tips"`
					Error   struct {
						Message, Fix string
						API          string `json:"api_message"`
					} `json:"error"`
					Next []struct {
						Command, Description string
					} `json:"next_actions"`
				}
				if err := json.Unmarshal([]byte(line), &v); err != nil {
					t.Errorf("%s: the summary line is not JSON: %v: %q", where, err, line)
					continue
				}
				exact := strings.ToValidUTF8(p.raw, "�") // JSON carries text: an invalid byte is U+FFFD
				var gotV, wantV string
				switch c.name {
				case "error message":
					gotV, wantV = v.Error.Message, "The API rejected the request (HTTP 400): "+exact
				case "fix":
					gotV, wantV = v.Error.Fix, "Rename "+exact+"."
				case "API message":
					gotV, wantV = v.Error.API, exact
				case "warning":
					gotV, wantV = v.Warn[0], "Saw "+exact
				case "tip":
					gotV, wantV = v.Tips[0], "Try "+exact
				case "next action":
					gotV, wantV = v.Next[0].Command+"|"+v.Next[0].Description, "cld url '"+exact+"'|About "+exact
				default:
					continue // the outcome is not on a successful JSON line; the prompt is checked above
				}
				if gotV != wantV {
					t.Errorf("%s: decoded %+q, want the exact %+q", where, gotV, wantV)
				}
				if c.name != "prompt" && got.stdout != "" && !json.Valid([]byte(got.stdout)) {
					t.Errorf("%s: stdout is not JSON: %q", where, got.stdout)
				}
			}
		}
	}
}

// TestStdoutDataStaysExact: a value on stdout in a machine mode keeps its bytes; only text for
// people is written out.
func TestStdoutDataStaysExact(t *testing.T) {
	t.Parallel()
	for _, p := range hostilePayloads {
		if strings.ContainsAny(p.raw, "\n\x00") || !utf8.ValidString(p.raw) {
			continue // not one ID per line, or not text
		}
		res := output.List(output.NewRecord("public_id", output.Field{Name: "public_id", Value: p.raw}))
		for _, args := range [][]string{{"-q"}, {"-0"}, {"--ndjson"}, {"--json"}} {
			got := runArgs(append([]string{"show"}, args...), returning("show", res, nil))
			var want string
			switch args[0] {
			case "-q":
				want = p.raw + "\n"
			case "-0":
				want = p.raw + "\x00"
			default:
				var v []map[string]string
				dec := strings.TrimSpace(got.stdout)
				if args[0] == "--ndjson" {
					dec = "[" + dec + "]"
				}
				if err := json.Unmarshal([]byte(dec), &v); err != nil || len(v) != 1 || v[0]["public_id"] != p.raw {
					t.Errorf("%s %v: stdout %q does not decode to the exact value (%v)", p.name, args, got.stdout, err)
				}
				continue
			}
			if got.stdout != want {
				t.Errorf("%s %v: stdout %q, want %q", p.name, args, got.stdout, want)
			}
		}
	}
}

// hostileAPI answers every API request with v as the asset's public ID and as the next cursor
// of a page of results; with status 400 it answers {"error":{"message":v}}.
func hostileAPI(v string, status int) func(*http.Request) (*http.Response, error) {
	return func(req *http.Request) (*http.Response, error) {
		if status != 200 {
			return jsonResponse(req, status, fakeJSON(map[string]any{"error": map[string]any{"message": v}})), nil
		}
		a := fakeAsset(v, "image", "")
		body := map[string]any{"resources": []any{a}, "next_cursor": v, "total_count": 5}
		for k, val := range a {
			body[k] = val
		}
		return jsonResponse(req, 200, fakeJSON(body)), nil
	}
}

// TestRealCommandsWriteServerTextOut: real commands against the fake API, whose answers carry
// hostile text: `get` (the outcome and the `cld url` next action), `mv` (the outcome and the
// `cld get` next action), `search` with a hostile next_cursor (the next action), an API error
// with hostile text (message and fix), and the `mv --overwrite` confirmation naming a hostile
// ID on a terminal. In text mode the text form is shown and nothing raw; a next action whose
// value was written out is not offered as runnable; with --json the values are exact. On
// Windows, where a command never carries a control or format character (shellword), there is
// no next action with the value at all: the text and the summary line do not carry it in one.
func TestRealCommandsWriteServerTextOut(t *testing.T) {
	t.Parallel()
	for _, p := range hostilePayloads {
		if !utf8.ValidString(p.raw) {
			continue // JSON from the server is text: a raw byte cannot be in it
		}
		if _, ok := shellword.Quote("windows", p.raw); ok {
			t.Fatalf("%s: a command can carry it on Windows; this test expects none", p.name)
		}
		for _, goos := range []string{"linux", "windows"} {
			for _, c := range []struct {
				name   string
				args   []string
				status int
				stdin  string
				text   []string // what the text holds besides the written-out value
				// where the value is only in a next action, which Windows leaves out: in the
				// text, and in the --json summary line (the record is on stdout)
				textNext, jsonNext bool
			}{
				{"get", []string{"get", "a"}, 200, "", []string{"Found ", "Next (by hand): cld url '"}, false, true},
				{"mv", []string{"mv", "a", "b"}, 200, "", []string{"Renamed a to ", "Next (by hand): cld get '"}, false, true},
				{"search", []string{"search", "x", "-n", "1"}, 200, "", []string{"Next (by hand): cld search x --max-results 1 --next-cursor '"}, true, true},
				{"API error", []string{"get", "a"}, 400, "", []string{"The API rejected the request (HTTP 400): ", "Fix: "}, false, false},
				{"mv confirmation", []string{"mv", "a", p.raw, "--overwrite"}, 200, "n\n", []string{"Replace " + p.text + " with a if it exists? [y/N] "}, false, false},
			} {
				if c.name == "API error" && strings.TrimSpace(p.raw) != p.raw || c.name == "API error" && strings.ContainsAny(p.raw, "\n\r") {
					continue // the request runtime flattens white space in the server's message to one line
				}
				checkServerTextOut(t, goos, p.name, p.raw, p.text, c.name, c.args, c.status, c.stdin, c.text, c.textNext, c.jsonNext)
			}
		}
	}
}

// checkServerTextOut is one case of TestRealCommandsWriteServerTextOut, on goos. text are what
// the text holds besides the written-out value; on Windows the parts that name a next action
// (starting "Next") are not there, nor the value itself where only a next action carried it
// (textNext in the text, jsonNext in the --json summary line).
func checkServerTextOut(t *testing.T, goos, payload, raw, shown, name string, args []string, status int, stdin string, text []string, textNext, jsonNext bool) {
	t.Helper()
	p := struct{ raw, text string }{raw, shown}
	c := struct {
		args   []string
		status int
		stdin  string
	}{args, status, stdin}
	want := append(slices.Clone(text), p.text)
	var absent []string
	if goos == "windows" {
		want = want[:0]
		for _, w := range append(slices.Clone(text), p.text) {
			if strings.HasPrefix(w, "Next") || textNext && w == p.text {
				absent = append(absent, w)
				continue
			}
			want = append(want, w)
		}
	}
	{
		{
			for _, terminal := range []bool{true, false} {
				where := fmt.Sprintf("%s/%s/%s/terminal=%v", goos, name, payload, terminal)
				rc, api := offlineTest(map[string]string{"COLORTERM": "truecolor"})
				rc.GOOS = goos
				api.respond = hostileAPI(p.raw, c.status)
				rc.Stdin = strings.NewReader(c.stdin)
				rc.StdinIsTerminal = c.stdin != ""
				rc.StdoutIsTerminal, rc.StderrIsTerminal = terminal, terminal
				got := runWith(context.Background(), rc, c.args)
				plain := style.Strip(got.stderr)
				for _, want := range want {
					if !strings.Contains(plain, want) {
						t.Errorf("%s: %q is missing from stderr %q", where, want, got.stderr)
					}
				}
				for _, a := range absent {
					if strings.Contains(plain, a) {
						t.Errorf("%s: %q is in stderr %q", where, a, got.stderr)
					}
				}
				if strings.Contains(plain, "Next: ") {
					t.Errorf("%s: a written-out command is offered as runnable: %q", where, got.stderr)
				}
				base := strings.Count(plain, "\n")
				checkTerminalSafe(t, where, got.stderr, base) // the newline count is checked below
				if strings.Contains(plain, "\n\n") {
					t.Errorf("%s: an empty line: a value's newline got through? %q", where, got.stderr)
				}

				// --json: the summary line keeps the value exactly; on Windows no next action
				// carries it.
				rc, api = offlineTest(nil)
				rc.GOOS = goos
				api.respond = hostileAPI(p.raw, c.status)
				rc.Stdin = strings.NewReader(c.stdin)
				rc.StdinIsTerminal = c.stdin != ""
				rc.StdoutIsTerminal, rc.StderrIsTerminal = terminal, terminal
				got = runWith(context.Background(), rc, append(c.args, "--json"))
				line := jsonLineOf(got.stderr)
				checkJSONLineSafe(t, where+" --json", line)
				carried := strings.Contains(decodeAll(t, line), p.raw)
				switch {
				case goos == "windows" && jsonNext && carried:
					t.Errorf("%s --json: the summary line %q carries %+q", where, line, p.raw)
				case c.stdin == "" && (goos != "windows" || !jsonNext) && !carried:
					t.Errorf("%s --json: the summary line %q does not carry %+q exactly", where, line, p.raw)
				}
				if goos == "windows" && jsonNext && name != "search" && !strings.Contains(decodeAll(t, strings.TrimSpace(got.stdout)), p.raw) {
					t.Errorf("%s --json: stdout %q does not carry %+q exactly", where, got.stdout, p.raw)
				}
				if goos == "windows" && strings.Contains(line, "next_actions") {
					var sum map[string]any
					_ = json.Unmarshal([]byte(line), &sum)
					for _, a := range asList(sum["next_actions"]) {
						if m, _ := a.(map[string]any); strings.Contains(fmt.Sprint(m["command"]), p.raw) {
							t.Errorf("%s --json: a next action carries the value: %v", where, m)
						}
					}
				}
			}
		}
	}
}

// decodeAll decodes the JSON line and returns every string in it, joined with "|".
func decodeAll(t *testing.T, line string) string {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(line), &v); err != nil {
		t.Errorf("not JSON: %v: %q", err, line)
		return ""
	}
	var out []string
	var walk func(any)
	walk = func(x any) {
		switch x := x.(type) {
		case string:
			out = append(out, x)
		case []any:
			for _, e := range x {
				walk(e)
			}
		case map[string]any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	walk(v)
	return strings.Join(out, "|")
}

// TestMaskingNextToWrittenOutCharacters: a secret next to a control or format character is
// still masked once the character is written out as text, in text mode and with --json.
func TestMaskingNextToWrittenOutCharacters(t *testing.T) {
	t.Parallel()
	for _, p := range hostilePayloads {
		v := p.raw + testAPISecret + p.raw
		res := output.Object(output.NewRecord("id", output.Field{Name: "id", Value: "x"}))
		res.Outcome = "Saw " + v + "."
		res.Warnings = []string{v}
		res.NextActions = []output.NextAction{{Command: "cld url '" + v + "'", Kind: output.ActionRun}}
		e := clierr.New(clierr.API, "Rejected "+v+".")
		e.Fix = "Not " + v
		for _, args := range [][]string{{"show"}, {"show", "--json"}} {
			for _, cmd := range []*cobra.Command{returning("show", res, nil), returning("show", output.Result{}, e)} {
				rc, _ := offlineTest(nil)
				got := runWith(context.Background(), rc, args, cmd)
				if strings.Contains(got.stdout+got.stderr, testAPISecret) {
					t.Errorf("%s %v: the secret reached a stream: %q", p.name, args, got.stderr)
				}
			}
		}
	}
}

// TestTableWritesFormatCharactersOut: a bidirectional or zero-width character in a public ID is
// written out as text in a table cell and a record line, on a terminal or not; with -q the ID
// is exact.
func TestTableWritesFormatCharactersOut(t *testing.T) {
	t.Parallel()
	id := "cat\U0000202Egpj.exe\U0000200B"
	text := "cat" + uesc("202e") + "gpj.exe" + uesc("200b")
	list := output.List(output.NewRecord("public_id", output.Field{Name: "public_id", Value: id}))
	obj := output.Object(output.NewRecord("public_id", output.Field{Name: "public_id", Value: id}))
	for _, terminal := range []bool{true, false} {
		for name, res := range map[string]output.Result{"table": list, "record": obj} {
			got := streamRun(t, []string{"show"}, terminal, terminal, truecolor, returning("show", res, nil))
			plain := style.Strip(got.stdout)
			if !strings.Contains(plain, text) || strings.ContainsAny(plain, "\U0000202E\U0000200B") {
				t.Errorf("%s terminal=%v: stdout %q does not write the ID out as %q", name, terminal, got.stdout, text)
			}
		}
	}
	if got := runArgs([]string{"show", "-q"}, returning("show", list, nil)); got.stdout != id+"\n" {
		t.Errorf("-q: stdout %q, want the exact ID", got.stdout)
	}
}
