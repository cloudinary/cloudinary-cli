package interact

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/style"
)

// chunks is raw terminal input: each Read returns the next chunk, as a raw terminal delivers
// one key (or one escape sequence) per read; after the last, end of input.
type chunks struct{ parts []string }

func (c *chunks) Read(b []byte) (int, error) {
	if len(c.parts) == 0 {
		return 0, io.EOF
	}
	n := copy(b, c.parts[0])
	c.parts = c.parts[1:]
	return n, nil
}

func opts(n int) []Option {
	out := make([]Option, n)
	for i := range out {
		out[i] = Option{Value: fmt.Sprintf("opt%02d", i), Label: fmt.Sprintf("opt%02d", i), Detail: fmt.Sprintf("Option %d", i)}
	}
	return out
}

func pickWith(t *testing.T, options []Option, w, h int, keys ...string) ([]int, PickResult, string, error) {
	t.Helper()
	var out bytes.Buffer
	p := &Picker{In: &chunks{parts: keys}, Out: &out, Size: func() (int, int) { return w, h }}
	chosen, how, err := p.Pick(context.Background(), "Which?", options)
	return chosen, how, out.String(), err
}

var sgr = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

// lastFrame is the last frame drawn, its lines without sequences.
func lastFrame(out string) []string {
	frames := strings.Split(out, eraseDown)
	f := frames[len(frames)-2] // the last one before the final erase
	if i := strings.LastIndex(f, "\r\x1b"); i >= 0 {
		f = f[:i]
	}
	return strings.Split(sgr.ReplaceAllString(strings.TrimSuffix(f, "\r"), ""), "\r\n")
}

func TestPickerKeys(t *testing.T) {
	t.Parallel()
	cases := []struct {
		keys []string
		want []int
	}{
		{[]string{"\r"}, []int{0}},                       // Enter with none ticked: the cursor row
		{[]string{"\x1b[B", "\x1bOB", "\r"}, []int{2}},   // CSI and SS3 arrows
		{[]string{"\x1b[A", "\r"}, []int{2}},             // up from the top wraps
		{[]string{"j", "j", "j", "\r"}, []int{0}},        // down from the bottom wraps
		{[]string{"G", "k", "\r"}, []int{1}},             // End, then up
		{[]string{"G", "g", "\r"}, []int{0}},             // End, Home
		{[]string{"\x1b[F", "\r"}, []int{2}},             // End, CSI
		{[]string{"\x1b[4~", "\x1b[1~", "\r"}, []int{0}}, // End and Home, ~ forms
		{[]string{" ", "j", "j", " ", "\r"}, []int{0, 2}},
		{[]string{" ", " ", "j", "\r"}, []int{1}}, // ticked, unticked
		{[]string{"a", "\r"}, []int{0, 1, 2}},
		{[]string{"a", "a", "j", "\r"}, []int{1}},       // all, then none
		{[]string{"x", "\t", "\x1b[C", "\r"}, []int{0}}, // other keys and sequences ignored
		{[]string{"j \r"}, []int{1}},                    // several keys in one chunk
	}
	for _, c := range cases {
		got, how, _, err := pickWith(t, opts(3), 80, 24, c.keys...)
		if err != nil || how != Picked || fmt.Sprint(got) != fmt.Sprint(c.want) {
			t.Errorf("%q: %v %v %v, want %v", c.keys, got, how, err, c.want)
		}
	}
}

// Esc alone, q and end of input cancel; Ctrl-C interrupts; an Esc that starts an arrow
// sequence is the arrow.
func TestPickerCancel(t *testing.T) {
	t.Parallel()
	for _, keys := range [][]string{{"\x1b"}, {"q"}, {"j", "\x1b"}, {}} {
		got, how, out, err := pickWith(t, opts(3), 80, 24, keys...)
		if got != nil || how != Cancelled || err != nil || !strings.HasSuffix(out, showCursor) {
			t.Errorf("%q: %v %v %v", keys, got, how, err)
		}
	}
	got, how, out, err := pickWith(t, opts(3), 80, 24, "\x03")
	if got != nil || how != Interrupted || !errors.Is(err, context.Canceled) || !strings.HasSuffix(out, showCursor) {
		t.Errorf("Ctrl-C: %v %v %v", got, how, err)
	}
	got, how, _, _ = pickWith(t, opts(3), 80, 24, "\x1b[B", "\r")
	if how != Picked || fmt.Sprint(got) != "[1]" {
		t.Errorf("arrow after Esc read as Esc: %v %v", got, how)
	}
}

// 20 options in a 6-row terminal: a window of 2 rows between "more above/below" markers,
// following the cursor.
func TestPickerScrolls(t *testing.T) {
	t.Parallel()
	keys := []string{"j", "j", "j", "j", "j", "\x1b"}
	_, _, out, _ := pickWith(t, opts(20), 80, 6, keys...)
	frame := lastFrame(out)
	if len(frame) != 6 || frame[0] != "Which?" || frame[1] != "  4 more above" || !strings.HasPrefix(frame[3], "> [ ] opt05") ||
		frame[4] != "  14 more below" || !strings.HasPrefix(frame[5], "up/down move") {
		t.Errorf("frame %q", frame)
	}
	_, _, out, _ = pickWith(t, opts(20), 80, 6, "\x1b[A", "\x1b") // wrap to the last
	if f := lastFrame(out); f[1] != "  18 more above" || !strings.HasPrefix(f[3], "> [ ] opt19") || f[4] != "" {
		t.Errorf("wrapped frame %q", f)
	}
}

// A hostile name is written out as text: it cannot move the cursor or clear the screen. Rows are
// cut to the width, never wrapped.
func TestPickerTextSafetyAndWidth(t *testing.T) {
	t.Parallel()
	options := []Option{
		{Value: "evil", Label: "evil\x1b[2J\x1b[10A\n", Detail: "\u202eesrever"},
		{Value: "long", Label: "long", Detail: strings.Repeat("Very long display name ", 5)},
	}
	_, _, out, _ := pickWith(t, options, 40, 24, "j", "\r")
	if strings.Contains(out, "\x1b[2J") || strings.Contains(out, "\x1b[10A") || strings.Contains(out, "\u202e") || strings.Contains(strings.ReplaceAll(out, "\r\n", ""), "\n") {
		t.Errorf("a control character got through: %q", out)
	}
	for _, l := range lastFrame(out) {
		if style.Width(l) > 39 {
			t.Errorf("line of %d columns: %q", style.Width(l), l)
		}
	}
	if !strings.Contains(out, `evil\x1b[2J`) {
		t.Errorf("the hostile name is not shown written out: %q", out)
	}
	if !strings.HasSuffix(out, "Which? long\r\n") {
		t.Errorf("no record line: %q", out)
	}
}

// The cursor is shown again on every way out: a panic and a cancelled context included.
func TestPickerAlwaysShowsCursor(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	calls := 0
	p := &Picker{In: &chunks{parts: []string{"j"}}, Out: &out, Size: func() (int, int) {
		calls++
		if calls > 1 {
			panic("size")
		}
		return 80, 24
	}}
	func() {
		defer func() { _ = recover() }()
		_, _, _ = p.Pick(context.Background(), "Which?", opts(3))
	}()
	if !strings.HasSuffix(out.String(), showCursor) {
		t.Errorf("after a panic: %q", out.String())
	}
	out.Reset()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p = &Picker{In: blocking{}, Out: &out, Size: func() (int, int) { return 80, 24 }}
	_, how, err := p.Pick(ctx, "Which?", opts(3))
	if how != Interrupted || !errors.Is(err, context.Canceled) || !strings.HasSuffix(out.String(), showCursor) {
		t.Errorf("cancelled: %v %v %q", how, err, out.String())
	}
}

type blocking struct{}

func (blocking) Read([]byte) (int, error) { select {} }

// pickerRC is an interactive run whose stdin and stderr are terminals, with raw mode and a
// size, and (on Windows) escape sequences that can be turned on for stderr; restored counts the
// restores.
func pickerRC(input []string, env map[string]string) (*runctx.Context, *bytes.Buffer, *bytes.Buffer, *int, *int) {
	rc, stdout, stderr := runctx.NewTest("", env)
	rc.Stdin = &chunks{parts: input}
	rc.StdinIsTerminal, rc.StderrIsTerminal = true, true
	rc.EnableStderrVirtualTerminal = func() bool { return true }
	raws, restores := 0, 0
	rc.RawInput = func() (func(), error) { raws++; return func() { restores++ }, nil }
	rc.StderrSize = func() (int, int, bool) { return 80, 24, true }
	return rc, stdout, stderr, &raws, &restores
}

// ChooseMany draws the picker where it can, restores the terminal, writes nothing to stdout,
// and falls back to the typed prompt with TERM=dumb, CLD_PLAIN_PROMPTS, no raw mode, or stderr
// not a terminal.
func TestChooseManyPicker(t *testing.T) {
	t.Parallel()
	rc, stdout, stderr, raws, restores := pickerRC([]string{"j", " ", "j", " ", "\r"}, nil)
	got, err := ChooseMany(rc, "Which?", opts(3), "--cloud")
	if err != nil || fmt.Sprint(got) != "[1 2]" || *raws != 1 || *restores != 1 || stdout.Len() != 0 ||
		!strings.Contains(stderr.String(), hideCursor) || !strings.HasSuffix(stderr.String(), "Which? opt01, opt02\r\n") {
		t.Errorf("picker: %v %v raw %d restore %d stdout %q stderr %q", got, err, *raws, *restores, stdout.String(), stderr.String())
	}
	rc, _, _, _, restores = pickerRC([]string{"\x03"}, nil)
	if _, err := ChooseMany(rc, "Which?", opts(3), "--cloud"); !errors.Is(err, context.Canceled) || *restores != 1 {
		t.Errorf("Ctrl-C: %v, restores %d", err, *restores)
	}
	rc, _, _, _, restores = pickerRC([]string{"\x1b"}, nil)
	if got, err := ChooseMany(rc, "Which?", opts(3), "--cloud"); got != nil || err != nil || *restores != 1 {
		t.Errorf("Esc: %v %v", got, err)
	}

	typed := func(name string, rc *runctx.Context, stdout, stderr *bytes.Buffer, raws *int) {
		t.Helper()
		rc.Stdin = strings.NewReader("2\n")
		got, err := ChooseMany(rc, "Which?", opts(3), "--cloud")
		if err != nil || fmt.Sprint(got) != "[1]" || strings.Contains(stderr.String(), hideCursor) ||
			!strings.Contains(stderr.String(), "[numbers or names, or all]") || stdout.Len() != 0 {
			t.Errorf("%s: %v %v %q", name, got, err, stderr.String())
		}
		if raws != nil && *raws != 0 {
			t.Errorf("%s: raw mode entered", name)
		}
	}
	rc, so, se, raws, _ := pickerRC(nil, map[string]string{"TERM": "dumb"})
	typed("TERM=dumb", rc, so, se, raws)
	rc, so, se, raws, _ = pickerRC(nil, map[string]string{PlainPromptsEnv: "1"})
	typed("CLD_PLAIN_PROMPTS", rc, so, se, raws)
	rc, so, se, _, _ = pickerRC(nil, nil)
	rc.RawInput = func() (func(), error) { return nil, errors.New("not a tty") }
	typed("raw mode fails", rc, so, se, nil)
	rc, so, se, raws, _ = pickerRC(nil, nil)
	rc.StderrIsTerminal = false
	typed("stderr not a terminal", rc, so, se, raws)
	rc, so, se, raws, _ = pickerRC(nil, nil)
	rc.StderrSize = func() (int, int, bool) { return 0, 0, false }
	typed("size unknown", rc, so, se, raws)
	// On Windows the picker needs escape sequences on stderr: refused, or no way to ask.
	rc, so, se, raws, _ = pickerRC(nil, nil)
	rc.GOOS = "windows"
	rc.EnableStderrVirtualTerminal = func() bool { return false }
	typed("Windows, escape sequences refused", rc, so, se, raws)
	rc, so, se, raws, _ = pickerRC(nil, nil)
	rc.GOOS = "windows"
	rc.EnableStderrVirtualTerminal = nil
	typed("Windows, no escape-sequence probe", rc, so, se, raws)
	// And with them on, it is drawn as anywhere else.
	rc, _, se, raws, _ = pickerRC([]string{"j", " ", "\r"}, nil)
	rc.GOOS = "windows"
	if got, err := ChooseMany(rc, "Which?", opts(3), "--cloud"); err != nil || fmt.Sprint(got) != "[1]" || *raws != 1 ||
		!strings.Contains(se.String(), hideCursor) {
		t.Errorf("Windows, escape sequences on: %v %v raw %d stderr %q", got, err, *raws, se.String())
	}
}

// An arrow key whose bytes arrive in two reads is the arrow: ESC then "[B", and "ESC [" then
// "A". The wait after a lone ESC is injected: here it never ends, so the next read decides.
func TestPickerSplitSequences(t *testing.T) {
	t.Parallel()
	never := func() <-chan time.Time { return nil }
	for _, keys := range [][]string{{"\x1b", "[B", "\r"}, {"\x1b[", "B", "\r"}, {"\x1bO", "B", "\r"}, {"\x1b", "[", "B", "\r"}} {
		var out bytes.Buffer
		p := &Picker{In: &chunks{parts: keys}, Out: &out, Size: func() (int, int) { return 80, 24 }, EscWait: never}
		got, how, err := p.Pick(context.Background(), "Which?", opts(3))
		if err != nil || how != Picked || fmt.Sprint(got) != "[1]" {
			t.Errorf("%q: %v %v %v", keys, got, how, err)
		}
	}
	// "ESC [" then "A": up, not "a" (all).
	var out bytes.Buffer
	p := &Picker{In: &chunks{parts: []string{"\x1b[", "A", "\r"}}, Out: &out, Size: func() (int, int) { return 80, 24 }, EscWait: never}
	if got, _, _ := p.Pick(context.Background(), "Which?", opts(3)); fmt.Sprint(got) != "[2]" {
		t.Errorf("ESC [ then A: %v", got)
	}
}

// A genuine lone Esc: nothing follows within the wait (injected as already over), and the
// reader has nothing more; it cancels.
func TestPickerLoneEsc(t *testing.T) {
	t.Parallel()
	over := func() <-chan time.Time { c := make(chan time.Time, 1); c <- time.Time{}; return c }
	var out bytes.Buffer
	p := &Picker{In: &thenBlock{parts: []string{"j", "\x1b"}}, Out: &out, Size: func() (int, int) { return 80, 24 }, EscWait: over}
	got, how, err := p.Pick(context.Background(), "Which?", opts(3))
	if got != nil || how != Cancelled || err != nil {
		t.Errorf("lone Esc: %v %v %v", got, how, err)
	}
	if _, _, err := (&Picker{In: &chunks{}, Out: &out}).Pick(context.Background(), "Which?", nil); err == nil {
		t.Error("a pick with no options did not fail")
	}
}

// thenBlock delivers its chunks, then blocks: a terminal on which nothing more is typed.
type thenBlock struct{ parts []string }

func (c *thenBlock) Read(b []byte) (int, error) {
	if len(c.parts) == 0 {
		select {}
	}
	n := copy(b, c.parts[0])
	c.parts = c.parts[1:]
	return n, nil
}

// An escape sequence that never gets its final byte does not swallow the keys after it. Alt+[
// sends exactly "ESC [", and Alt+O "ESC O"; a control byte, Space or any byte outside a CSI
// parameter ends the pending sequence and is then read as a key. A parameterised arrow
// (ESC [ 1 ; 5 B, Ctrl+Down) is still an arrow and the next key is still read.
func TestPickerAbandonedSequence(t *testing.T) {
	t.Parallel()
	never := func() <-chan time.Time { return nil }
	cases := []struct {
		keys []string
		want string
		how  PickResult
	}{
		{[]string{"\x1b[", "\x03"}, "[]", Interrupted},
		{[]string{"\x1b[\x03"}, "[]", Interrupted},
		{[]string{"\x1bO", "\r"}, "[0]", Picked},
		{[]string{"\x1bO\r"}, "[0]", Picked},
		{[]string{"\x1b[", " ", "j", " ", "\r"}, "[0 1]", Picked},
		{[]string{"\x1b[1;5B", " ", "\r"}, "[1]", Picked},
		{[]string{"\x1b[1;5", "B", " ", "\r"}, "[1]", Picked},
		{[]string{"\x1b[1;5B \r"}, "[1]", Picked},
	}
	for _, c := range cases {
		var out bytes.Buffer
		p := &Picker{In: &chunks{parts: c.keys}, Out: &out, Size: func() (int, int) { return 80, 24 }, EscWait: never}
		got, how, _ := p.Pick(context.Background(), "Which?", opts(3))
		if how != c.how || fmt.Sprint(got) != c.want {
			t.Errorf("%q: got %v %v, want %s %v", c.keys, got, how, c.want, c.how)
		}
	}
}

// A sequence still unfinished when the Esc wait ends is dropped, and the keys after it are read
// as keys. The wait is injected: the reader fires it, then delivers the next key, so the order
// is fixed with no timing.
func TestPickerPendingSequenceTimesOut(t *testing.T) {
	t.Parallel()
	fire := make(chan time.Time)
	in := &firesThen{fire: fire, parts: []string{"\x1b[", "j", "\r"}}
	var out bytes.Buffer
	p := &Picker{In: in, Out: &out, Size: func() (int, int) { return 80, 24 }, EscWait: func() <-chan time.Time { return fire }}
	got, how, err := p.Pick(context.Background(), "Which?", opts(3))
	if err != nil || how != Picked || fmt.Sprint(got) != "[1]" {
		t.Errorf("ESC [, wait over, j, Enter: %v %v %v", got, how, err)
	}
}

// firesThen delivers its first chunk, then before each later chunk fires the Esc wait once
// (the picker must take it before the chunk can come), then ends input.
type firesThen struct {
	fire  chan time.Time
	parts []string
	reads int
}

func (c *firesThen) Read(b []byte) (int, error) {
	if len(c.parts) == 0 {
		return 0, io.EOF
	}
	if c.reads == 1 {
		c.fire <- time.Time{}
	}
	c.reads++
	n := copy(b, c.parts[0])
	c.parts = c.parts[1:]
	return n, nil
}
