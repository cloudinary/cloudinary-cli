package interact

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/style"
)

// PlainPromptsEnv set to any non-empty value forces typed prompts: no arrow-key picker.
const PlainPromptsEnv = "CLD_PLAIN_PROMPTS"

// Terminal sequences the picker writes. Only these are used: cursor up, carriage return,
// erase to the end of the screen, hide and show the cursor.
const (
	hideCursor = "\x1b[?25l"
	showCursor = "\x1b[?25h"
	eraseDown  = "\x1b[J"
)

// Picker is a multi-select drawn on a terminal: a question, one row per option with a cursor
// marker and a checkbox, and a key hint. With Single it is a single-select: no checkboxes, the
// row under the cursor is the choice. It reads keys as raw bytes from In and draws on Out
// (stderr). Every field is injectable, so tests feed bytes and read frames deterministically.
type Picker struct {
	// In delivers the keys, a chunk per Read as a raw terminal delivers them.
	In io.Reader
	// Out is where the picker is drawn (stderr, never stdout).
	Out io.Writer
	// Size returns the terminal's width and height in cells; it is read before each redraw.
	Size func() (width, height int)
	// Profile styles the question and the cursor row; a Plain profile draws no colour.
	Profile style.Profile
	// Done prefixes the line written after the picker is erased, with the values chosen
	// ("Saving: "); "" writes the question instead.
	Done string
	// Single makes it a single-select: no checkboxes; Space and a do not tick; Enter chooses the
	// row under the cursor; a digit 1 to 9 or a letter moves the cursor (see Pick).
	Single bool
	// Note, when set, is a dimmed line drawn under the question.
	Note string
	// EscWait returns a channel that fires when a lone Esc, or an unfinished sequence, has
	// waited long enough for the rest of it; nil waits EscDelay. Tests inject it, so no test depends on timing.
	EscWait func() <-chan time.Time
}

// EscDelay is how long a lone Esc waits for the rest of an escape sequence before it counts as
// the Esc key, and how long an unfinished sequence waits before it is dropped.
const EscDelay = 50 * time.Millisecond

func (p *Picker) escTimer() <-chan time.Time {
	if p.EscWait != nil {
		return p.EscWait()
	}
	return time.After(EscDelay)
}

// PickResult is how a pick ended.
type PickResult int

// The ways a pick ends.
const (
	Picked      PickResult = iota // Enter: the indexes chosen
	Cancelled                     // Esc or q: nothing chosen, as an empty answer
	Interrupted                   // Ctrl-C: as an interrupt of the run
)

// key is one key the picker acts on.
type key int

const (
	keyNone key = iota
	keyUp
	keyDown
	keyHome
	keyEnd
	keyToggle
	keyAll
	keyEnter
	keyCancel
	keyInterrupt
	// keyJump is the base of the keys a single-select moves to by their character: keyJump+c
	// for a printable ASCII character c that is no other key (a and A are keyAll, read there as
	// a jump too). A multi-select ignores them.
	keyJump key = 1000
)

// parseKeys turns raw input into keys, and returns what is left over at its end: an escape
// sequence not finished yet (ESC [ with only parameter bytes so far, or ESC O), or a lone ESC,
// which the caller keeps for the next read (a key's bytes may arrive split across reads). CSI
// (ESC [ A) and SS3 (ESC O A) arrows are read, and Home and End in their CSI, SS3 and "~" forms.
// An ESC followed by another byte that does not start a sequence is the Esc key. Unknown
// sequences and keys are dropped.
//
// A CSI sequence is ESC [, parameter bytes 0x30..0x3f, and a final byte 0x40..0x7e; an SS3
// sequence is ESC O and one final byte. Any other byte where a parameter or the final byte
// should be (Ctrl-C, Enter, Space, another ESC) abandons the sequence and is read as a key, so
// a sequence that never finishes (Alt+[ sends exactly ESC [) cannot swallow the keys after it.
// Intermediate bytes (0x20..0x2f) are not accepted: no key sends them, and Space is one.
func parseKeys(b []byte) (keys []key, rest []byte) {
	var out []key
	for i := 0; i < len(b); i++ {
		c := b[i]
		switch c {
		case 0x1b:
			if i+1 >= len(b) {
				return out, b[i:] // a lone ESC so far: the caller decides
			}
			if b[i+1] != '[' && b[i+1] != 'O' {
				out = append(out, keyCancel) // Esc then another key: Esc, then that key
				continue
			}
			j := i + 2
			if b[i+1] == '[' {
				for j < len(b) && b[j] >= 0x30 && b[j] <= 0x3f {
					j++
				}
			}
			if j >= len(b) {
				return out, b[i:] // not finished: wait for the rest
			}
			if b[j] < 0x40 || b[j] > 0x7e {
				i = j - 1 // abandoned: b[j] is read as a key next
				continue
			}
			if k := sequenceKey(string(b[i+2:j]), b[j]); k != keyNone {
				out = append(out, k)
			}
			i = j
		case 'k':
			out = append(out, keyUp)
		case 'j':
			out = append(out, keyDown)
		case 'g':
			out = append(out, keyHome)
		case 'G':
			out = append(out, keyEnd)
		case ' ':
			out = append(out, keyToggle)
		case 'a', 'A':
			out = append(out, keyAll)
		case '\r', '\n':
			out = append(out, keyEnter)
		case 'q', 'Q':
			out = append(out, keyCancel)
		case 0x03:
			out = append(out, keyInterrupt)
		default:
			if c > 0x20 && c < 0x7f {
				out = append(out, keyJump+key(c))
			}
		}
	}
	return out, nil
}

// sequenceKey is the key a finished CSI or SS3 sequence stands for, by its parameters and final
// byte; keyNone for one the picker does not use. Modifiers (ESC [ 1 ; 5 B) are ignored.
func sequenceKey(params string, final byte) key {
	switch final {
	case 'A':
		return keyUp
	case 'B':
		return keyDown
	case 'H':
		return keyHome
	case 'F':
		return keyEnd
	case '~':
		switch params {
		case "1", "7":
			return keyHome
		case "4", "8":
			return keyEnd
		}
	}
	return keyNone
}

// pickState is the picker's state.
type pickState struct {
	cursor, top int
	ticked      []bool
}

// Pick draws options and lets the person choose with the keys: Up/Down or k/j move (wrapping),
// Home/End or g/G jump, Space ticks the row, a ticks all (or clears all when all are ticked),
// Enter confirms the ticked rows (the row under the cursor when none is), Esc or q cancels,
// Ctrl-C interrupts. A single-select (Single) has no ticks: Enter chooses the cursor row, and a
// digit 1 to 9 moves the cursor to that row, a letter to the next row whose label starts with it
// (any case; the keys above take precedence), without choosing: only Enter chooses, so a
// stray key cannot pick a row. It returns the indexes chosen, in order, and how it ended. A read error
// ends it with that error. A cancelled ctx ends it with ctx's error. The caller restores the
// terminal's mode; Pick restores the cursor and erases what it drew on every way out.
func (p *Picker) Pick(ctx context.Context, question string, options []Option) (chosen []int, how PickResult, err error) {
	if len(options) == 0 {
		return nil, Cancelled, errors.New("interact: a pick needs at least one option")
	}
	st := &pickState{ticked: make([]bool, len(options))}
	lines := 0 // lines of the frame on screen
	confirmed := false
	defer func() {
		// Erase the frame and show the cursor, whatever ended the pick (a panic included).
		p.write(p.erase(lines) + showCursor)
		if confirmed {
			p.write(style.Visible(p.doneLine(question, options, chosen)) + "\r\n")
		}
	}()
	p.write(hideCursor)
	lines = p.draw(question, options, st, 0)
	// The reader reads only when the pick asks for a key (want), one read per ask, so a pick that
	// ends on Enter leaves no read behind: the next prompt (another pick, a typed or hidden
	// answer) gets every byte typed after it. A read cannot be interrupted portably, so a pick that
	// ends while a read is outstanding (a lone Esc's wait, a cancelled context) may leave that one
	// read blocked until a key arrives or the process exits; the key it then reads is handed to
	// nobody. Nothing in cld reads stdin after a pick ends that way.
	type readResult struct {
		chunk []byte
		err   error
	}
	want := make(chan struct{}, 1)
	got := make(chan readResult, 1)
	defer close(want)
	go func() {
		buf := make([]byte, 64)
		for range want {
			n, err := p.In.Read(buf)
			got <- readResult{chunk: append([]byte(nil), buf[:n]...), err: err}
		}
	}()
	asked := false
	var readErr error  // a read's error, acted on after its bytes
	var pending []byte // an escape sequence, or a lone ESC, whose rest may come in the next read
	for {
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return nil, Cancelled, nil
			}
			return nil, Cancelled, readError(readErr)
		}
		var chunk []byte
		var escWait <-chan time.Time
		if len(pending) > 0 {
			// A lone ESC is the Esc key, and an unfinished sequence is dropped, unless more
			// bytes (the rest of the sequence) come soon.
			escWait = p.escTimer()
		}
		if !asked {
			want <- struct{}{}
			asked = true
		}
		select {
		case <-ctx.Done():
			return nil, Interrupted, ctx.Err()
		case <-escWait:
			if len(pending) == 1 {
				return nil, Cancelled, nil
			}
			pending = nil // never finished: drop it, and read the next keys as keys
			continue
		case r := <-got:
			asked = false
			chunk, readErr = r.chunk, r.err
		}
		parsed, rest := parseKeys(append(pending, chunk...))
		pending = append([]byte(nil), rest...)
		for _, k := range parsed {
			n := len(options)
			switch k {
			case keyUp:
				st.cursor = (st.cursor - 1 + n) % n
			case keyDown:
				st.cursor = (st.cursor + 1) % n
			case keyHome:
				st.cursor = 0
			case keyEnd:
				st.cursor = n - 1
			case keyToggle:
				if !p.Single {
					st.ticked[st.cursor] = !st.ticked[st.cursor]
				}
			case keyAll:
				if p.Single {
					st.cursor = jump(options, st.cursor, 'a')
					continue
				}
				all := true
				for _, t := range st.ticked {
					all = all && t
				}
				for i := range st.ticked {
					st.ticked[i] = !all
				}
			case keyEnter:
				for i, t := range st.ticked {
					if t {
						chosen = append(chosen, i)
					}
				}
				if len(chosen) == 0 {
					chosen = []int{st.cursor}
				}
				confirmed = true
				return chosen, Picked, nil
			case keyCancel:
				return nil, Cancelled, nil
			case keyInterrupt:
				return nil, Interrupted, context.Canceled
			default:
				if p.Single && k > keyJump {
					st.cursor = jump(options, st.cursor, byte(k-keyJump))
				}
			}
		}
		lines = p.draw(question, options, st, lines)
	}
}

// jump is where a single-select's cursor moves for the character c: a digit 1 to 9 is that
// row; a letter is the next row after cur, wrapping, whose label starts with it in any case;
// anything else, or no such row, leaves it at cur.
func jump(options []Option, cur int, c byte) int {
	if c >= '1' && c <= '9' {
		if i := int(c - '1'); i < len(options) {
			return i
		}
		return cur
	}
	lc := strings.ToLower(string(c))
	for d := 1; d <= len(options); d++ {
		i := (cur + d) % len(options)
		if strings.HasPrefix(strings.ToLower(options[i].Label), lc) {
			return i
		}
	}
	return cur
}

// doneLine is the line left after the picker: Done (or the question, on one line) and the
// values chosen; a single-select names the row's label.
func (p *Picker) doneLine(question string, options []Option, chosen []int) string {
	vals := make([]string, 0, len(chosen))
	for _, i := range chosen {
		if p.Single {
			vals = append(vals, options[i].Label)
		} else {
			vals = append(vals, options[i].Value)
		}
	}
	head := p.Done
	if head == "" {
		head = strings.ReplaceAll(question, "\n", " ") + " "
	}
	return head + strings.Join(vals, ", ")
}

func (p *Picker) write(s string) {
	if p.Out != nil {
		_, _ = io.WriteString(p.Out, s)
		if f, ok := p.Out.(flusher); ok {
			_ = f.Flush()
		}
	}
}

// erase is the sequence that moves to the first line of a frame of n lines and erases it.
func (p *Picker) erase(n int) string {
	if n <= 0 {
		return ""
	}
	s := "\r"
	if n > 1 {
		s = "\x1b[" + strconv.Itoa(n-1) + "A\r"
	}
	return s + eraseDown
}

// draw redraws the frame over the previous one (prev lines) and returns its line count. Every
// line is cut to the width, so none wraps; every value is written out as text (style.Visible).
func (p *Picker) draw(question string, options []Option, st *pickState, prev int) int {
	width, height := 80, 24
	if p.Size != nil {
		if w, h := p.Size(); w > 0 && h > 0 {
			width, height = w, h
		}
	}
	qlines := len(strings.Split(question, "\n")) // the question may have several lines; each is cut
	if p.Note != "" {
		qlines++
	}
	avail := max(height-1-qlines, 3) // rows for options, between the question and the hint
	n := len(options)
	window, markers := n, false
	if n > avail {
		markers = true
		window = max(avail-2, 1)
	}
	if st.cursor < st.top {
		st.top = st.cursor
	}
	if st.cursor >= st.top+window {
		st.top = st.cursor - window + 1
	}
	st.top = max(0, min(st.top, n-window))

	labelWidth := 0
	for _, o := range options {
		labelWidth = max(labelWidth, style.Width(style.Visible(o.Label)))
	}
	cut := func(s string) string {
		if style.Width(s) <= width-1 {
			return s
		}
		mark := "..."
		if p.Profile.Unicode {
			mark = "…"
		}
		return style.Head(s, width-1-style.Width(mark)) + mark
	}
	var out []string
	for _, q := range strings.Split(question, "\n") {
		out = append(out, p.Profile.Bold(cut(style.Visible(q))))
	}
	if p.Note != "" {
		out = append(out, p.Profile.Faint(cut(style.Visible(p.Note))))
	}
	if markers {
		above := ""
		if st.top > 0 {
			above = fmt.Sprintf("  %d more above", st.top)
		}
		out = append(out, p.Profile.Faint(cut(above)))
	}
	for i := st.top; i < st.top+window; i++ {
		o := options[i]
		cursor, box := "  ", "[ ] "
		if i == st.cursor {
			cursor = "> "
		}
		if st.ticked[i] {
			box = "[x] "
		}
		if p.Single {
			box = ""
		}
		label := style.Visible(o.Label)
		row := cursor + box + label
		if p.Single {
			out = append(out, p.singleRow(row, label, o.Detail, labelWidth, i == st.cursor, cut))
			continue
		}
		if o.Detail != "" {
			row += strings.Repeat(" ", labelWidth-style.Width(label)+2) + style.Visible(o.Detail)
		}
		row = cut(row)
		if i == st.cursor {
			row = p.Profile.Bold(row)
		}
		out = append(out, row)
	}
	if markers {
		below := ""
		if rest := n - (st.top + window); rest > 0 {
			below = fmt.Sprintf("  %d more below", rest)
		}
		out = append(out, p.Profile.Faint(cut(below)))
	}
	hint := "up/down move, space select, a all, enter confirm, esc cancel"
	if p.Profile.Unicode {
		hint = "↑/↓ move · space select · a all · enter confirm · esc cancel"
	}
	if p.Single {
		hint = "up/down move, enter select, esc cancel"
		if p.Profile.Unicode {
			hint = "↑/↓ move · enter select · esc cancel"
		}
	}
	out = append(out, p.Profile.Faint(cut(hint)))
	p.write(p.erase(prev) + strings.Join(out, "\r\n"))
	return len(out)
}

// singleRow is a single-select's row: head (cursor marker and label), then the detail padded to
// a column, cut to the width; the cursor row's head is bold and every detail is dimmed.
func (p *Picker) singleRow(head, label, detail string, labelWidth int, atCursor bool, cut func(string) string) string {
	row := head
	if detail != "" {
		head += strings.Repeat(" ", labelWidth-style.Width(label)+2)
		row = head + style.Visible(detail)
	}
	row = cut(row)
	styled, tail := row, ""
	if detail != "" && strings.HasPrefix(row, head) && len(row) > len(head) {
		styled, tail = row[:len(head)], row[len(head):]
	}
	if atCursor {
		styled = p.Profile.Bold(styled)
	}
	if tail != "" {
		styled += p.Profile.Faint(tail)
	}
	return styled
}

// usePicker reports whether ChooseMany may draw the picker in rc: stdin and stderr are
// terminals, prompts are allowed, TERM is not dumb, CLD_PLAIN_PROMPTS is unset, the run can
// put the terminal in raw mode and read the terminal's size, and on Windows escape sequences
// can be turned on for stderr.
func usePicker(rc *runctx.Context) bool {
	if !Interactive(rc) || !rc.StdinIsTerminal || !rc.StderrIsTerminal || rc.RawInput == nil || rc.StderrSize == nil {
		return false
	}
	if rc.Getenv("TERM") == "dumb" || rc.Getenv(PlainPromptsEnv) != "" {
		return false
	}
	if rc.GOOSName() == "windows" && (rc.EnableStderrVirtualTerminal == nil || !rc.EnableStderrVirtualTerminal()) {
		return false
	}
	_, _, ok := rc.StderrSize()
	return ok
}

// pick runs the picker on rc's terminal: raw mode on, and always off again (also on a panic);
// a failure to enter raw mode reports false, and the caller asks with the typed prompt.
func pick(rc *runctx.Context, question string, options []Option) (chosen []int, ok bool, err error) {
	return pickMode(rc, question, "", options, false)
}

// pickMode is pick as a multi-select, or (single) a single-select with note under the question.
func pickMode(rc *runctx.Context, question, note string, options []Option, single bool) (chosen []int, ok bool, err error) {
	restore, rerr := rc.RawInput()
	if rerr != nil || restore == nil {
		return nil, false, nil
	}
	defer restore()
	p := &Picker{
		In:  rc.Stdin,
		Out: rc.Stderr,
		Size: func() (int, int) {
			w, h, _ := rc.StderrSize()
			return w, h
		},
		Profile: style.Detect(style.Facts{Terminal: rc.StderrIsTerminal, Getenv: rc.Getenv, GOOS: rc.GOOSName(),
			EnableVT: rc.EnableStderrVirtualTerminal}),
		Done:   pickDone,
		Single: single,
		Note:   note,
	}
	chosen, how, err := p.Pick(rc.Context(), question, options)
	switch how {
	case Cancelled:
		return nil, true, err
	case Interrupted:
		if err == nil {
			err = context.Canceled
		}
		return nil, true, fmt.Errorf("choice interrupted: %w", err)
	}
	return chosen, true, err
}

// pickDone is the prefix of the line left after a pick; "" repeats the question.
var pickDone = ""
