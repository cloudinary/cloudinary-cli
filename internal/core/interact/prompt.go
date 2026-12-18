package interact

import (
	"context"
	"errors"
	"io"
	"strconv"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/style"
)

// noFlagFix is the fix for a needed answer that no flag supplies.
const noFlagFix = "Run the command in a terminal to answer the prompt."

// Ask returns an answer to question. flagName is the flag that supplies the
// same answer (for example "--name"), named in the fix when the run cannot prompt.
//
// In a non-interactive run Ask fails at once with USAGE, without writing anything or
// reading stdin. In an interactive run it writes "<question> " to stderr, flushes stderr
// when it has a Flush() error method (the runner's masking writer holds a partial line
// until flushed), and reads one line from stdin, without reading past it, so a later prompt
// reads the next line. The prompt's line is then ended on stderr when the terminal did not
// echo a newline (see endPrompt). The answer has its line ending and surrounding spaces
// removed; an empty answer or end of input is USAGE, and any other read failure is IO. A context cancelled before the
// prompt, while waiting for the answer, or by the time the answer arrives returns the
// context's error, whatever was typed.
func Ask(rc *runctx.Context, question, flagName string) (string, error) {
	if !Interactive(rc) {
		return "", usageError("Input needed: "+trimQuestion(question)+".", askFix(flagName))
	}
	if err := rc.Context().Err(); err != nil {
		return "", err
	}
	writePrompt(rc, question+" ")
	line, err := readAnswer(rc)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	answer := strings.TrimSpace(line)
	if answer == "" {
		return "", usageError("No answer given for: "+trimQuestion(question)+".", askFix(flagName))
	}
	return answer, nil
}

// AskHidden asks for a secret: as Ask, but the answer is read with the terminal's echo turned
// off (rc.ReadHidden; an ordinary line from rc.Stdin when it is nil), so it never shows. The
// caller declares the answer secret before anything else can show it. flagName is the flag or
// command that supplies the same value without a prompt, named in the fix when the run cannot
// prompt (a USAGE error, with nothing written or read). The prompt's line is always ended, as
// the terminal echoes nothing, not even the newline. An empty answer or end of input is
// USAGE; any other read failure is IO; a cancelled context returns its error.
func AskHidden(rc *runctx.Context, question, flagName string) (string, error) {
	fix := noFlagFix
	if flagName != "" {
		fix = "Use " + flagName + " instead."
	}
	if !Interactive(rc) {
		return "", usageError("Input needed: "+trimQuestion(question)+".", fix)
	}
	if err := rc.Context().Err(); err != nil {
		return "", err
	}
	writePrompt(rc, question+" ")
	read := rc.ReadHidden
	if read == nil {
		read = func() (string, error) {
			line, _, err := readLine(rc.Stdin)
			return line, err
		}
	}
	ctx := rc.Context()
	done := make(chan lineResult, 1) // buffered: the send never blocks once abandoned
	go func() {
		line, err := read()
		done <- lineResult{line: line, err: err}
	}()
	var r lineResult
	select {
	case <-ctx.Done():
		endPrompt(rc)
		return "", ctx.Err()
	case r = <-done:
	}
	endPrompt(rc)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if r.err != nil && !errors.Is(r.err, io.EOF) {
		return "", readError(r.err)
	}
	answer := strings.TrimSpace(r.line)
	if answer == "" {
		return "", usageError("No answer given for: "+trimQuestion(question)+".", fix)
	}
	return answer, nil
}

// Confirm asks a yes/no question before a destructive action.
//
// It returns true at once, with no prompt and no read, when --yes or --dry-run is set (a dry
// run changes nothing). Otherwise a non-interactive run fails with USAGE naming --yes, without
// reading stdin. An interactive run writes "<question> [y/N] " to stderr and reads one line:
// "y" or "yes" in any case is true; anything else, an empty answer and end of input are false
// with a nil error, since declining is not an error. A read failure other than end of input
// is IO. A context cancelled before the prompt, while waiting for the answer, or by the time
// the answer arrives returns false and the context's error, even if the answer was yes, so
// nothing destructive runs after Ctrl-C.
func Confirm(rc *runctx.Context, question string) (bool, error) {
	if rc != nil && (rc.Options.Yes || rc.Options.DryRun) {
		return true, nil
	}
	if !Interactive(rc) {
		return false, usageError("Confirmation needed: "+trimQuestion(question)+".", "Pass --yes to confirm.")
	}
	if err := rc.Context().Err(); err != nil {
		return false, err
	}
	writePrompt(rc, question+" [y/N] ")
	line, err := readAnswer(rc)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true, nil
	}
	return false, nil
}

// usageError is a USAGE error with its own fix in place of the registry's generic one.
func usageError(message, fix string) *clierr.Error {
	e := clierr.New(clierr.Usage, message)
	e.Fix = fix
	return e
}

// askFix names the flag that supplies the answer, or says to use a terminal when none does.
func askFix(flagName string) string {
	if flagName == "" {
		return noFlagFix
	}
	return "Pass " + flagName + " <value>."
}

// trimQuestion removes trailing question marks, full stops, colons and spaces, so the question
// reads as part of a sentence that ends with exactly one full stop: a question that ends with a
// sentence of its own ("...? Each counts toward usage.") does not get a second one.
func trimQuestion(question string) string {
	return strings.TrimRight(question, "?.: \t")
}

// flusher is a writer that holds output until flushed, such as the runner's masking stderr
// writer, which emits only complete lines.
type flusher interface {
	Flush() error
}

// writePrompt writes the prompt to stderr and flushes it when stderr buffers, so a prompt with
// no trailing newline reaches the terminal before stdin is read. The prompt is one line that
// can name values from the service (an asset's public ID), so it is written through
// style.Visible: a control or format character in it is written out as text and cannot drive
// the terminal. A failed write or flush is ignored: the answer is still read.
func writePrompt(rc *runctx.Context, prompt string) {
	if rc.Stderr == nil {
		return
	}
	_, _ = io.WriteString(rc.Stderr, style.Visible(prompt))
	if f, ok := rc.Stderr.(flusher); ok {
		_ = f.Flush()
	}
}

// lineResult is what a readLine call returned.
type lineResult struct {
	line    string
	newline bool
	err     error
}

// readAnswer reads one line from rc.Stdin, as readLine does, while watching rc's context.
// When the context is cancelled before the line arrives it returns the context's error at
// once; when the context is cancelled by the time the read returns it returns the context's
// error too, whatever was read. A read failure other than end of input is IO; end of input
// is io.EOF, as from readLine.
//
// Whatever the outcome, the prompt's line on stderr is then ended (endPrompt), unless stderr
// is a terminal and the answer ended with a newline, which the terminal has already echoed.
//
// The read runs in its own goroutine, because a read of a terminal cannot be interrupted.
// After a cancellation that goroutine may stay blocked in Read until the process exits (or
// until input arrives). It only reads stdin and sends to a buffered channel nobody reads any
// more: it never writes to a stream and touches no shared state.
func readAnswer(rc *runctx.Context) (string, error) {
	ctx := rc.Context()
	done := make(chan lineResult, 1) // buffered: the send never blocks once abandoned
	stdin := rc.Stdin
	go func() {
		line, newline, err := readLine(stdin)
		done <- lineResult{line, newline, err}
	}()
	select {
	case <-ctx.Done():
		endPrompt(rc)
		return "", ctx.Err()
	case r := <-done:
		return finishAnswer(rc, ctx, r)
	}
}

// finishAnswer is readAnswer once the read returned r. When the context was cancelled by then,
// both of readAnswer's cases may have been ready and select picks one at random, so this ends
// exactly as the cancelled case does: the prompt's line is always ended and the context's error
// returned, whichever case won. (On a terminal that echoed a typed newline the line was already
// ended; one more newline is harmless, a summary line glued to the prompt is not.)
func finishAnswer(rc *runctx.Context, ctx context.Context, r lineResult) (string, error) {
	if err := ctx.Err(); err != nil {
		endPrompt(rc)
		return "", err
	}
	if !r.newline || !rc.StderrIsTerminal {
		endPrompt(rc)
	}
	if r.err != nil && !errors.Is(r.err, io.EOF) {
		return "", readError(r.err)
	}
	return r.line, r.err
}

// endPrompt ends the prompt's line on stderr, so what the runner writes next (the summary
// line, with --json) starts on a line of its own. The newline the user types is echoed by
// the terminal, not written to stderr, so it is needed whenever stderr is not that terminal
// (redirected to a file) or the input ended without a newline (end of input, Ctrl-C, a read
// failure). A failed write is ignored.
func endPrompt(rc *runctx.Context) {
	if rc.Stderr != nil {
		_, _ = io.WriteString(rc.Stderr, "\n")
	}
}

// readError is the IO error for a failed read of stdin other than end of input.
func readError(err error) *clierr.Error {
	return clierr.New(clierr.IO, "Could not read the answer from stdin: "+err.Error()+".")
}

// readLine reads one line from r a byte at a time, so nothing past the newline is consumed.
// It returns the line without its "\n" or "\r\n" ending, and whether a newline ended it.
// End of input after some bytes returns those bytes and a nil error; end of input before any
// byte returns io.EOF. A nil reader is end of input.
func readLine(r io.Reader) (line string, newline bool, err error) {
	if r == nil {
		return "", false, io.EOF
	}
	var b strings.Builder
	buf := make([]byte, 1)
	read := false
	for {
		n, err := r.Read(buf)
		if n > 0 {
			read = true
			if buf[0] == '\n' {
				return strings.TrimSuffix(b.String(), "\r"), true, nil
			}
			b.WriteByte(buf[0])
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				if read {
					return strings.TrimSuffix(b.String(), "\r"), false, nil
				}
				return "", false, io.EOF
			}
			return "", false, err
		}
	}
}

// Choose asks question and returns one of options, which must be non-empty and distinct
// ignoring case. flagName is the flag (or flags) that make the same choice without a prompt,
// named in the fix when the run cannot prompt.
//
// In a non-interactive run Choose fails at once with USAGE, without writing anything or
// reading stdin. In an interactive run it writes "<question> [a/b/c] " to stderr, flushing it
// as Ask does, and reads one line. The answer, without surrounding spaces and ignoring case, is
// an option itself or the start of exactly one option ("f" for "fix"). An empty answer, end of
// input, or an answer that names no option is USAGE listing the options; a read failure other
// than end of input is IO. A context cancelled before the prompt, while waiting or by the time
// the answer arrives returns the context's error, whatever was typed.
func Choose(rc *runctx.Context, question string, options []string, flagName string) (string, error) {
	if !Interactive(rc) {
		return "", usageError("Choice needed: "+trimQuestion(question)+".", chooseFix(options, flagName))
	}
	if err := rc.Context().Err(); err != nil {
		return "", err
	}
	writePrompt(rc, question+" ["+strings.Join(options, "/")+"] ")
	line, err := readAnswer(rc)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	answer := strings.ToLower(strings.TrimSpace(line))
	if answer == "" {
		return "", usageError("No answer given for: "+trimQuestion(question)+".", chooseFix(options, flagName))
	}
	var match []string
	for _, o := range options {
		lo := strings.ToLower(o)
		if lo == answer {
			return o, nil
		}
		if strings.HasPrefix(lo, answer) {
			match = append(match, o)
		}
	}
	if len(match) == 1 {
		return match[0], nil
	}
	return "", usageError("The answer "+strconvQuote(line)+" is not one of "+strings.Join(options, ", ")+".",
		chooseFix(options, flagName))
}

// chooseFix lists the answers and names the flag that makes the choice without a prompt.
func chooseFix(options []string, flagName string) string {
	fix := "Answer one of: " + strings.Join(options, ", ") + "."
	if flagName != "" {
		fix += " Or pass " + flagName + "."
	}
	return fix
}

// strconvQuote quotes s for a message, with surrounding spaces removed.
func strconvQuote(s string) string {
	return strconv.Quote(strings.TrimSpace(s))
}

// maxAttempts is how many answers a prompt takes before a mistyped one is an error.
const maxAttempts = 3

// chooseWord marks in chosen the options word names: "all", a number from 1, or a value (any
// case). It reports false when word names none.
func chooseWord(w string, options []Option, chosen []bool) bool {
	if strings.EqualFold(w, "all") {
		for i := range chosen {
			chosen[i] = true
		}
		return true
	}
	if n, err := strconv.Atoi(w); err == nil && n >= 1 && n <= len(options) {
		chosen[n-1] = true
		return true
	}
	for i, o := range options {
		if strings.EqualFold(o.Value, w) {
			chosen[i] = true
			return true
		}
	}
	return false
}

// Option is one choice of ChooseMany: Value is what an answer may name, Label what is shown
// for it, and Detail a second column shown beside the labels (may be empty).
type Option struct {
	Value, Label, Detail string
}

// ChooseMany asks question about a list of options and returns the indexes of the ones
// chosen, in the list's order, each once. flagName names the flags that make the choice
// without a prompt, in the fix when the run cannot prompt.
//
// Where it can (usePicker: stdin and stderr terminals, raw mode, TERM not dumb, no
// CLD_PLAIN_PROMPTS) it draws an arrow-key picker on stderr (Picker); Esc or q there is an
// empty answer, Ctrl-C an interrupt (the context's cancellation error). Otherwise, or when raw
// mode cannot be entered, it asks with the typed prompt below.
//
// In a non-interactive run it fails at once with USAGE, writing nothing and reading nothing.
// In an interactive run it writes each option on a line of its own ("  1. <label>") and then
// "<question> [numbers or names, or all] " to stderr, every line through style.Visible (an
// option may come from a server), and reads one line. The answer is one or more numbers or
// values (any case), separated by commas or spaces, or "all". An empty answer or end of input
// chooses nothing: it returns no indexes and a nil error, as declining a confirmation does.
// An answer with an entry that names no option is asked again, naming the entry, up to three
// answers in all; the third is USAGE listing what is accepted; a read failure other than
// end of input is IO; a cancelled context returns its error, whatever was typed.
func ChooseMany(rc *runctx.Context, question string, options []Option, flagName string) ([]int, error) {
	fix := "Answer with numbers from 1 to " + strconv.Itoa(len(options)) + ", names from the list, or all."
	if flagName != "" {
		fix += " Or pass " + flagName + "."
	}
	if !Interactive(rc) {
		return nil, usageError("Choice needed: "+trimQuestion(question)+".", fix)
	}
	if err := rc.Context().Err(); err != nil {
		return nil, err
	}
	if usePicker(rc) {
		if chosen, ok, err := pick(rc, question, options); ok {
			return chosen, err
		}
		// Raw mode could not be entered: the typed prompt, with no word about it.
	}
	labelWidth := 0
	for _, o := range options {
		labelWidth = max(labelWidth, style.Width(style.Visible(o.Label)))
	}
	for i, o := range options {
		label := o.Label
		if o.Detail != "" {
			label += strings.Repeat(" ", labelWidth-style.Width(style.Visible(o.Label))+2) + o.Detail
		}
		writePrompt(rc, "  "+strconv.Itoa(i+1)+". "+label)
		if rc.Stderr != nil {
			_, _ = io.WriteString(rc.Stderr, "\n")
		}
	}
	var chosen []bool
	prompt := question + " [numbers or names, or all] "
	for attempt := 1; ; attempt++ {
		writePrompt(rc, prompt)
		line, err := readAnswer(rc)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		words := strings.FieldsFunc(line, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' })
		if len(words) == 0 {
			return nil, nil
		}
		var bad string
		chosen = make([]bool, len(options))
		for _, w := range words {
			if !chooseWord(w, options, chosen) {
				bad = w
				break
			}
		}
		if bad == "" {
			break
		}
		if attempt == maxAttempts || errors.Is(err, io.EOF) {
			return nil, usageError("The answer "+strconvQuote(bad)+" is not one of the choices.", fix)
		}
		// A typo is asked again, saying which entry was not recognised.
		prompt = strconvQuote(bad) + " is not in the list; try again. " + question + " [numbers or names, or all] "
	}
	var out []int
	for i, c := range chosen {
		if c {
			out = append(out, i)
		}
	}
	return out, nil
}

// Selection is a choice of one option: a single-select picker where one can be drawn, else
// Choose's typed prompt.
type Selection struct {
	// Question is the picker's question; "\n" starts another line of it.
	Question string
	// Note, when set, is a dimmed line the picker draws under the question.
	Note string
	// Options are the rows, in order; the first is under the cursor at the start. Value is the
	// answer word of the typed prompt and what Select returns; Label and Detail are drawn.
	Options []Option
	// Typed is the typed prompt's question, asked exactly as Choose asks it.
	Typed string
	// Flag is the flag (or flags) named in the typed prompt's fix.
	Flag string
	// TypedAnswers, when set, are the typed prompt's answers in its own order (the same values
	// as Options); nil uses the options' order.
	TypedAnswers []string
}

// Select asks for one of s.Options and returns its Value. Where the picker can be drawn
// (usePicker) it is a single-select (Picker.Single): Enter chooses the row under the cursor;
// Esc, q or end of input cancel, returning "" and a nil error, as ChooseMany's empty answer
// does; Ctrl-C is an interrupt (the context's cancellation error); after a choice one plain
// line says what was chosen. Otherwise, or when raw mode cannot be entered, it is
// Choose(rc, s.Typed, the values, s.Flag), unchanged: there an empty answer is USAGE.
func Select(rc *runctx.Context, s Selection) (string, error) {
	values := s.TypedAnswers
	if values == nil {
		values = make([]string, len(s.Options))
		for i, o := range s.Options {
			values[i] = o.Value
		}
	}
	if len(s.Options) > 0 && usePicker(rc) {
		if err := rc.Context().Err(); err != nil {
			return "", err
		}
		chosen, ok, err := pickMode(rc, s.Question, s.Note, s.Options, true)
		if ok {
			if err != nil || len(chosen) == 0 {
				return "", err
			}
			return s.Options[chosen[0]].Value, nil
		}
		// Raw mode could not be entered: the typed prompt, with no word about it.
	}
	return Choose(rc, s.Typed, values, s.Flag)
}
