package interact

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/style"
)

// The single-select mode of the picker (Picker.Single), as cld init's question uses it.

// connectRows are rows shaped like cld init's.
func connectRows() []Option {
	return []Option{
		{Value: "account", Label: "Sign in with a browser", Detail: "use a Cloudinary account you have"},
		{Value: "paste", Label: "Paste a CLOUDINARY_URL", Detail: "an account's API key and secret"},
		{Value: "claimable", Label: "Create a temporary cloud", Detail: "works at once"},
		{Value: "nothing", Label: "Do nothing"},
	}
}

func pickSingle(t *testing.T, p *Picker, options []Option, keys ...string) ([]int, PickResult, string, error) {
	t.Helper()
	var out bytes.Buffer
	p.In, p.Out, p.Single = &chunks{parts: keys}, &out, true
	if p.Size == nil {
		p.Size = func() (int, int) { return 80, 24 }
	}
	chosen, how, err := p.Pick(context.Background(), "No credentials.\nHow?", options)
	return chosen, how, out.String(), err
}

// Enter chooses the cursor row; arrows and k/j wrap; Home/End; a digit or a letter only moves
// the cursor (Enter still chooses); Space and a do not tick anything.
func TestSingleSelectKeys(t *testing.T) {
	t.Parallel()
	cases := []struct {
		keys []string
		want int
	}{
		{[]string{"\r"}, 0},                      // preselected: the first row
		{[]string{"\x1b[B", "\x1bOB", "\r"}, 2},  // CSI and SS3 arrows
		{[]string{"\x1b[A", "\r"}, 3},            // up from the top wraps
		{[]string{"G", "j", "\r"}, 0},            // End, then down wraps
		{[]string{"G", "g", "\r"}, 0},            // End, Home
		{[]string{"3", "\r"}, 2},                 // a digit is that row
		{[]string{"9", "\r"}, 0},                 // no row 9: stays
		{[]string{"d", "\r"}, 3},                 // a letter: the row whose label starts with it
		{[]string{"P", "\r"}, 1},                 // any case
		{[]string{"x", "\r"}, 0},                 // no such row: stays
		{[]string{" ", " ", "\r"}, 0},            // Space ticks nothing
		{[]string{"j", "\t", "\x1b[C", "\r"}, 1}, // other keys and sequences ignored
		{[]string{"jj\r"}, 2},                    // several keys in one chunk
	}
	for _, c := range cases {
		got, how, _, err := pickSingle(t, &Picker{}, connectRows(), c.keys...)
		if err != nil || how != Picked || fmt.Sprint(got) != fmt.Sprint([]int{c.want}) {
			t.Errorf("%q: %v %v %v, want [%d]", c.keys, got, how, err, c.want)
		}
	}
	// A letter cycles among the rows it starts, from the cursor; a also jumps.
	rows := []Option{{Value: "a1", Label: "alpha"}, {Value: "b", Label: "beta"}, {Value: "a2", Label: "Apple"}}
	for keys, want := range map[string]int{"a\r": 2, "aa\r": 0, "jA\r": 2} {
		if got, _, _, _ := pickSingle(t, &Picker{}, rows, keys); fmt.Sprint(got) != fmt.Sprint([]int{want}) {
			t.Errorf("%q: %v, want [%d]", keys, got, want)
		}
	}
}

// A key that moves never chooses: input that ends without Enter is a cancel. Esc, q and end of
// input cancel; Ctrl-C interrupts; the cursor is shown again each time.
func TestSingleSelectCancel(t *testing.T) {
	t.Parallel()
	for _, keys := range [][]string{{"3"}, {"d"}, {"\x1b"}, {"q"}, {"j", "\x1b"}, {}} {
		got, how, out, err := pickSingle(t, &Picker{}, connectRows(), keys...)
		if got != nil || how != Cancelled || err != nil || !strings.HasSuffix(out, showCursor) {
			t.Errorf("%q: %v %v %v", keys, got, how, err)
		}
	}
	got, how, out, err := pickSingle(t, &Picker{}, connectRows(), "\x03")
	if got != nil || how != Interrupted || !errors.Is(err, context.Canceled) || !strings.HasSuffix(out, showCursor) {
		t.Errorf("Ctrl-C: %v %v %v", got, how, err)
	}
}

// The frame: the question's lines, the note, rows with no checkboxes and details in a column,
// and the single-select hint; after Enter, one line with the question and the chosen label.
func TestSingleSelectFrame(t *testing.T) {
	t.Parallel()
	_, _, out, _ := pickSingle(t, &Picker{Note: "A note."}, connectRows(), "j", "\x1b")
	want := []string{
		"No credentials.",
		"How?",
		"A note.",
		"  Sign in with a browser    use a Cloudinary account you have",
		"> Paste a CLOUDINARY_URL    an account's API key and secret",
		"  Create a temporary cloud  works at once",
		"  Do nothing",
		"up/down move, enter select, esc cancel",
	}
	if got := lastFrame(out); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("frame:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	_, _, out, _ = pickSingle(t, &Picker{Profile: style.Profile{Unicode: true}}, connectRows(), "\r")
	if f := lastFrame(out); f[len(f)-1] != "↑/↓ move · enter select · esc cancel" {
		t.Errorf("unicode hint %q", f[len(f)-1])
	}
	if !strings.HasSuffix(out, showCursor+"No credentials. How? Sign in with a browser\r\n") {
		t.Errorf("done line: %q", out)
	}
}

// Styling: the question bold, the note and every detail dimmed, the cursor row's label bold.
func TestSingleSelectStyling(t *testing.T) {
	t.Parallel()
	pr := style.Profile{Mode: style.TrueColor, Unicode: true}
	_, _, out, _ := pickSingle(t, &Picker{Profile: pr, Note: "A note."}, connectRows(), "\x1b")
	for _, want := range []string{pr.Bold("No credentials."), pr.Faint("A note."), pr.Bold("> Sign in with a browser    ") + pr.Faint("use a Cloudinary account you have"),
		"  Paste a CLOUDINARY_URL    " + pr.Faint("an account's API key and secret"), "  Do nothing"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in %q", want, out)
		}
	}
}

// A narrow terminal cuts every line, never wraps; the size is read again at each redraw, so a
// resize takes effect at the next key.
func TestSingleSelectNarrowAndResize(t *testing.T) {
	t.Parallel()
	_, _, out, _ := pickSingle(t, &Picker{Size: func() (int, int) { return 20, 24 }}, connectRows(), "\x1b")
	for _, l := range lastFrame(out) {
		if style.Width(l) > 19 {
			t.Errorf("line of %d columns: %q", style.Width(l), l)
		}
	}
	if f := lastFrame(out); f[2] != "> Sign in with a..." {
		t.Errorf("cut row %q", f[2])
	}
	width := 80
	p := &Picker{Size: func() (int, int) { return width, 24 }}
	p.In = &chunks{parts: []string{"j", "\x1b"}}
	var buf bytes.Buffer
	p.Out, p.Single = &buf, true
	first := true
	p.Size = func() (int, int) {
		if !first {
			width = 30
		}
		first = false
		return width, 24
	}
	_, _, _ = p.Pick(context.Background(), "Q", connectRows())
	for _, l := range lastFrame(buf.String()) {
		if style.Width(l) > 29 {
			t.Errorf("after the resize, a line of %d columns: %q", style.Width(l), l)
		}
	}
}

// The multi-select ignores the single-select's jump keys.
func TestMultiSelectIgnoresJumps(t *testing.T) {
	t.Parallel()
	got, how, _, err := pickWith(t, opts(3), 80, 24, "3", "o", "\r")
	if err != nil || how != Picked || fmt.Sprint(got) != "[0]" {
		t.Errorf("%v %v %v", got, how, err)
	}
}

// Select draws the single-select where the picker can be drawn, returns the row's value,
// writes nothing to stdout and restores the terminal; Esc returns "" and no error; Ctrl-C is an
// interrupt. Everywhere else it is Choose's typed prompt, unchanged.
func TestSelect(t *testing.T) {
	t.Parallel()
	sel := Selection{Question: "Q1\nQ2", Note: "N", Options: connectRows(), Typed: "Typed?", Flag: "--claimable"}
	rc, stdout, stderr, raws, restores := pickerRC([]string{"\x1b[B", "\x1b[B", "\r"}, nil)
	got, err := Select(rc, sel)
	if err != nil || got != "claimable" || *raws != 1 || *restores != 1 || stdout.Len() != 0 ||
		strings.Contains(stderr.String(), "Typed?") || !strings.HasSuffix(stderr.String(), "Q1 Q2 Create a temporary cloud\r\n") {
		t.Errorf("picker: %q %v raw %d restore %d stdout %q stderr %q", got, err, *raws, *restores, stdout.String(), stderr.String())
	}
	rc, _, _, _, restores = pickerRC([]string{"\x1b"}, nil)
	if got, err := Select(rc, sel); got != "" || err != nil || *restores != 1 {
		t.Errorf("Esc: %q %v", got, err)
	}
	rc, _, _, _, restores = pickerRC([]string{"\x03"}, nil)
	if _, err := Select(rc, sel); !errors.Is(err, context.Canceled) || *restores != 1 {
		t.Errorf("Ctrl-C: %v, restores %d", err, *restores)
	}
	typed := func(name string, mod func(env map[string]string) map[string]string, rcMod func(*bool)) {
		t.Helper()
		rc, so, se, raws, _ := pickerRC(nil, mod(map[string]string{}))
		rc.Stdin = strings.NewReader("p\n")
		if rcMod != nil {
			rcMod(&rc.StderrIsTerminal)
		}
		got, err := Select(rc, sel)
		if err != nil || got != "paste" || so.Len() != 0 || *raws != 0 || strings.Contains(se.String(), hideCursor) ||
			!strings.Contains(se.String(), "Typed? [account/paste/claimable/nothing] ") {
			t.Errorf("%s: %q %v %q", name, got, err, se.String())
		}
	}
	typed("TERM=dumb", func(e map[string]string) map[string]string { e["TERM"] = "dumb"; return e }, nil)
	typed("CLD_PLAIN_PROMPTS", func(e map[string]string) map[string]string { e[PlainPromptsEnv] = "1"; return e }, nil)
	typed("stderr not a terminal", func(e map[string]string) map[string]string { return e }, func(b *bool) { *b = false })
	// Raw mode refused: the typed prompt too.
	rc, _, se, _, _ := pickerRC(nil, nil)
	rc.Stdin = strings.NewReader("n\n")
	rc.RawInput = func() (func(), error) { return nil, errors.New("not a tty") }
	if got, err := Select(rc, sel); err != nil || got != "nothing" || !strings.Contains(se.String(), "Typed? [") {
		t.Errorf("raw mode fails: %q %v %q", got, err, se.String())
	}
	// An empty typed answer is still USAGE, as Choose has it.
	rc, _, _, _, _ = pickerRC(nil, map[string]string{PlainPromptsEnv: "1"})
	rc.Stdin = strings.NewReader("\n")
	if _, err := Select(rc, sel); err == nil {
		t.Error("an empty typed answer was accepted")
	}
}

// A pick that ends on Enter leaves no read behind: the next pick, or a typed answer, on the same
// input gets every key typed after it (cld init asks with a pick, then login's pick, then the
// default's, or the hidden paste prompt).
func TestPickLeavesNoReadBehind(t *testing.T) {
	t.Parallel()
	in := &chunks{parts: []string{"\r", "j", "\r", "r", "e", "s", "t", "\n"}} // a line typed key by key
	var out bytes.Buffer
	for i, want := range []string{"[0]", "[1]"} {
		p := &Picker{In: in, Out: &out, Size: func() (int, int) { return 80, 24 }, Single: i == 0}
		got, how, err := p.Pick(context.Background(), "Q", connectRows())
		if err != nil || how != Picked || fmt.Sprint(got) != want {
			t.Fatalf("pick %d: %v %v %v", i, got, how, err)
		}
	}
	line, _, err := readLine(in)
	if err != nil || line != "rest" {
		t.Errorf("the typed answer after two picks: %q %v", line, err)
	}
}
