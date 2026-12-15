package interact

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/mask"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// neverRead is a stdin that fails the test if anything reads it.
type neverRead struct {
	t    *testing.T
	read bool
}

func (r *neverRead) Read([]byte) (int, error) {
	r.t.Helper()
	r.read = true
	r.t.Errorf("stdin was read in a run that must not read it")
	return 0, io.EOF
}

// failingReader returns its error on every read.
type failingReader struct{ err error }

func (r failingReader) Read([]byte) (int, error) { return 0, r.err }

// interactiveRC is a terminal run whose stdin holds input: stdin and stderr are the same
// terminal, which echoes a typed newline itself.
func interactiveRC(input string) (rc *runctx.Context, stdout, stderr *bytes.Buffer) {
	rc, stdout, stderr = runctx.NewTest(input, nil)
	rc.StdinIsTerminal = true
	rc.StderrIsTerminal = true
	return rc, stdout, stderr
}

// promptEnd is what the prompt's line ends with on a terminal stderr after input: nothing
// when the input has a newline (the terminal echoed it), else "\n".
func promptEnd(input string) string {
	if strings.Contains(input, "\n") {
		return ""
	}
	return "\n"
}

// nonInteractiveCase builds a run that must not prompt, with a stdin that must not be read.
type nonInteractiveCase struct {
	name  string
	build func(t *testing.T) (*runctx.Context, *neverRead, *bytes.Buffer, *bytes.Buffer)
}

func nonInteractiveCases() []nonInteractiveCase {
	mk := func(stdinTerminal, noInput bool, env map[string]string) func(t *testing.T) (*runctx.Context, *neverRead, *bytes.Buffer, *bytes.Buffer) {
		return func(t *testing.T) (*runctx.Context, *neverRead, *bytes.Buffer, *bytes.Buffer) {
			rc, stdout, stderr := runctx.NewTest("", env)
			stdin := &neverRead{t: t}
			rc.Stdin = stdin
			rc.StdinIsTerminal = stdinTerminal
			rc.StdoutIsTerminal = true
			rc.StderrIsTerminal = true
			rc.Options.NoInput = noInput
			return rc, stdin, stdout, stderr
		}
	}
	return []nonInteractiveCase{
		{"stdin not a terminal", mk(false, false, nil)},
		{"no-input", mk(true, true, nil)},
		{"CI=true", mk(true, false, map[string]string{"CI": "true"})},
		{"CI=1", mk(true, false, map[string]string{"CI": "1"})},
	}
}

// assertUsage checks err is a USAGE *clierr.Error with exactly this message and fix, and
// that the fix is not the registry's generic one.
func assertUsage(t *testing.T, err error, message, fix string) {
	t.Helper()
	var ce *clierr.Error
	if !errors.As(err, &ce) {
		t.Fatalf("error = %v (%T), want *clierr.Error", err, err)
	}
	if ce.Code != clierr.Usage {
		t.Errorf("Code = %s, want USAGE", ce.Code)
	}
	if ce.Message != message {
		t.Errorf("Message = %q, want %q", ce.Message, message)
	}
	if ce.Fix != fix {
		t.Errorf("Fix = %q, want %q", ce.Fix, fix)
	}
	generic, _ := clierr.Lookup(clierr.Usage)
	if ce.Fix == generic.Fix {
		t.Errorf("Fix is the registry's generic fix %q", ce.Fix)
	}
}

func assertSilent(t *testing.T, stdin *neverRead, stdout, stderr *bytes.Buffer) {
	t.Helper()
	if stdin.read {
		t.Error("stdin was read")
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}
}

func TestAskNonInteractive(t *testing.T) {
	for _, c := range nonInteractiveCases() {
		t.Run(c.name, func(t *testing.T) {
			rc, stdin, stdout, stderr := c.build(t)
			got, err := Ask(rc, "Name?", "--name")
			if got != "" {
				t.Errorf("answer = %q, want empty", got)
			}
			assertUsage(t, err, "Input needed: Name.", "Pass --name <value>.")
			if !strings.Contains(err.(*clierr.Error).Fix, "--name") {
				t.Error("fix does not name --name")
			}
			assertSilent(t, stdin, stdout, stderr)
		})
	}
}

func TestAskNonInteractiveContractExample(t *testing.T) {
	rc, stdout, stderr := runctx.NewTest("", nil)
	stdin := &neverRead{t: t}
	rc.Stdin = stdin
	_, err := Ask(rc, "name", "--name")
	assertUsage(t, err, "Input needed: name.", "Pass --name <value>.")
	assertSilent(t, stdin, stdout, stderr)
}

func TestAskNonInteractiveTrimsQuestion(t *testing.T) {
	for question, want := range map[string]string{
		"Cloud name: ":  "Input needed: Cloud name.",
		"Cloud name?":   "Input needed: Cloud name.",
		"Cloud name ?:": "Input needed: Cloud name.",
		"Cloud name":    "Input needed: Cloud name.",
	} {
		rc, _, _ := runctx.NewTest("", nil)
		rc.Stdin = &neverRead{t: t}
		_, err := Ask(rc, question, "--cloud")
		assertUsage(t, err, want, "Pass --cloud <value>.")
	}
}

func TestAskNonInteractiveWithoutFlag(t *testing.T) {
	rc, stdout, stderr := runctx.NewTest("", nil)
	stdin := &neverRead{t: t}
	rc.Stdin = stdin
	_, err := Ask(rc, "Name?", "")
	assertUsage(t, err, "Input needed: Name.", "Run the command in a terminal to answer the prompt.")
	assertSilent(t, stdin, stdout, stderr)
}

func TestAskNilContext(t *testing.T) {
	_, err := Ask(nil, "Name?", "--name")
	assertUsage(t, err, "Input needed: Name.", "Pass --name <value>.")
}

func TestAskInteractive(t *testing.T) {
	cases := []struct {
		name, input, want string
	}{
		{"newline", "alice\n", "alice"},
		{"crlf", "alice\r\n", "alice"},
		{"spaces trimmed", "  alice smith \t\r\n", "alice smith"},
		{"no newline before EOF", "alice", "alice"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rc, stdout, stderr := interactiveRC(c.input)
			got, err := Ask(rc, "Name?", "--name")
			if err != nil {
				t.Fatalf("Ask: %v", err)
			}
			if got != c.want {
				t.Errorf("answer = %q, want %q", got, c.want)
			}
			if want := "Name? " + promptEnd(c.input); stderr.String() != want {
				t.Errorf("stderr = %q, want %q", stderr.String(), want)
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", stdout.String())
			}
		})
	}
}

func TestAskTwiceReadsTwoLines(t *testing.T) {
	rc, stdout, stderr := interactiveRC("alice\r\nbob\nleft over")
	first, err := Ask(rc, "First?", "--first")
	if err != nil {
		t.Fatalf("first Ask: %v", err)
	}
	second, err := Ask(rc, "Second?", "--second")
	if err != nil {
		t.Fatalf("second Ask: %v", err)
	}
	if first != "alice" || second != "bob" {
		t.Errorf("answers = %q, %q; want \"alice\", \"bob\"", first, second)
	}
	if want := "First? Second? "; stderr.String() != want {
		t.Errorf("stderr = %q, want %q", stderr.String(), want)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
	rest, err := io.ReadAll(rc.Stdin)
	if err != nil {
		t.Fatal(err)
	}
	if string(rest) != "left over" {
		t.Errorf("stdin left after two Asks = %q, want %q", rest, "left over")
	}
}

func TestAskNoAnswer(t *testing.T) {
	for name, input := range map[string]string{
		"EOF":          "",
		"empty line":   "\n",
		"blank line":   "   \r\n",
		"only spaces":  "  ",
		"crlf at once": "\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			rc, stdout, stderr := interactiveRC(input)
			got, err := Ask(rc, "Name?", "--name")
			if got != "" {
				t.Errorf("answer = %q, want empty", got)
			}
			assertUsage(t, err, "No answer given for: Name.", "Pass --name <value>.")
			if want := "Name? " + promptEnd(input); stderr.String() != want {
				t.Errorf("stderr = %q, want %q", stderr.String(), want)
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", stdout.String())
			}
		})
	}
}

func TestAskReadErrorIsIO(t *testing.T) {
	rc, _, _ := interactiveRC("")
	rc.Stdin = failingReader{errors.New("device gone")}
	_, err := Ask(rc, "Name?", "--name")
	var ce *clierr.Error
	if !errors.As(err, &ce) {
		t.Fatalf("error = %v (%T), want *clierr.Error", err, err)
	}
	if ce.Code != clierr.IO {
		t.Errorf("Code = %s, want IO", ce.Code)
	}
	if !strings.Contains(ce.Message, "device gone") {
		t.Errorf("Message = %q, want it to carry the read error", ce.Message)
	}
}

func TestAskCancelledContext(t *testing.T) {
	rc, stdout, stderr := interactiveRC("alice\n")
	stdin := &neverRead{t: t}
	rc.Stdin = stdin
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rc.Ctx = ctx
	_, err := Ask(rc, "Name?", "--name")
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}
	assertSilent(t, stdin, stdout, stderr)
}

func TestConfirmNonInteractive(t *testing.T) {
	for _, c := range nonInteractiveCases() {
		t.Run(c.name, func(t *testing.T) {
			rc, stdin, stdout, stderr := c.build(t)
			got, err := Confirm(rc, "Delete 3 files?")
			if got {
				t.Error("Confirm = true, want false")
			}
			assertUsage(t, err, "Confirmation needed: Delete 3 files.", "Pass --yes to confirm.")
			if !strings.Contains(err.(*clierr.Error).Fix, "--yes") {
				t.Error("fix does not name --yes")
			}
			assertSilent(t, stdin, stdout, stderr)
		})
	}
}

// A question that ends with a sentence of its own gets one full stop in the message, not two.
func TestConfirmQuestionEndingWithASentence(t *testing.T) {
	_, err := Confirm(nil, "Regenerate 2 derived assets? Each counts toward transformation usage.")
	assertUsage(t, err, "Confirmation needed: Regenerate 2 derived assets? Each counts toward transformation usage.",
		"Pass --yes to confirm.")
	_, err = Choose(nil, "Sync would delete 2 files. Delete them?", []string{"yes", "no"}, "--force")
	var e *clierr.Error
	if !errors.As(err, &e) || e.Message != "Choice needed: Sync would delete 2 files. Delete them." {
		t.Errorf("Choose: %v", err)
	}
}

func TestConfirmNilContext(t *testing.T) {
	_, err := Confirm(nil, "Delete?")
	assertUsage(t, err, "Confirmation needed: Delete.", "Pass --yes to confirm.")
}

func TestConfirmYesOrDryRunProceeds(t *testing.T) {
	setters := map[string]func(*runctx.Options){
		"yes":         func(o *runctx.Options) { o.Yes = true },
		"dry-run":     func(o *runctx.Options) { o.DryRun = true },
		"yes+dry-run": func(o *runctx.Options) { o.Yes = true; o.DryRun = true },
	}
	for name, set := range setters {
		// Both in a run that may prompt and in every run that may not.
		builds := append([]nonInteractiveCase{{"interactive", func(t *testing.T) (*runctx.Context, *neverRead, *bytes.Buffer, *bytes.Buffer) {
			rc, stdout, stderr := interactiveRC("")
			stdin := &neverRead{t: t}
			rc.Stdin = stdin
			return rc, stdin, stdout, stderr
		}}}, nonInteractiveCases()...)
		for _, b := range builds {
			t.Run(name+"/"+b.name, func(t *testing.T) {
				rc, stdin, stdout, stderr := b.build(t)
				set(&rc.Options)
				got, err := Confirm(rc, "Delete?")
				if err != nil {
					t.Fatalf("Confirm: %v", err)
				}
				if !got {
					t.Error("Confirm = false, want true")
				}
				assertSilent(t, stdin, stdout, stderr)
			})
		}
	}
}

func TestConfirmInteractive(t *testing.T) {
	cases := []struct {
		input string
		want  bool
	}{
		{"y\n", true},
		{"Y\n", true},
		{"yes\n", true},
		{"YES\r\n", true},
		{"  Yes  \n", true},
		{"y", true},
		{"n\n", false},
		{"no\n", false},
		{"\n", false},
		{"", false},
		{"yep\n", false},
		{"sure\n", false},
	}
	for _, c := range cases {
		t.Run(strings.TrimSpace(c.input), func(t *testing.T) {
			rc, stdout, stderr := interactiveRC(c.input)
			got, err := Confirm(rc, "Delete 3 files?")
			if err != nil {
				t.Fatalf("Confirm(%q): %v", c.input, err)
			}
			if got != c.want {
				t.Errorf("Confirm(%q) = %v, want %v", c.input, got, c.want)
			}
			if want := "Delete 3 files? [y/N] " + promptEnd(c.input); stderr.String() != want {
				t.Errorf("stderr = %q, want %q", stderr.String(), want)
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", stdout.String())
			}
		})
	}
}

func TestConfirmReadsOneLine(t *testing.T) {
	rc, _, _ := interactiveRC("y\nnext\n")
	if ok, err := Confirm(rc, "Go?"); err != nil || !ok {
		t.Fatalf("Confirm = %v, %v; want true, nil", ok, err)
	}
	got, err := Ask(rc, "Then?", "--then")
	if err != nil || got != "next" {
		t.Errorf("Ask after Confirm = %q, %v; want \"next\", nil", got, err)
	}
}

func TestConfirmReadErrorIsIO(t *testing.T) {
	rc, _, _ := interactiveRC("")
	rc.Stdin = failingReader{errors.New("device gone")}
	got, err := Confirm(rc, "Delete?")
	if got {
		t.Error("Confirm = true, want false")
	}
	var ce *clierr.Error
	if !errors.As(err, &ce) || ce.Code != clierr.IO {
		t.Errorf("error = %v, want an IO *clierr.Error", err)
	}
}

func TestConfirmCancelledContext(t *testing.T) {
	rc, stdout, stderr := interactiveRC("")
	stdin := &neverRead{t: t}
	rc.Stdin = stdin
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rc.Ctx = ctx
	got, err := Confirm(rc, "Delete?")
	if got || !errors.Is(err, context.Canceled) {
		t.Errorf("Confirm = %v, %v; want false, context.Canceled", got, err)
	}
	assertSilent(t, stdin, stdout, stderr)
}

// promptSeen is a stdin that, on its first read, records what the terminal behind stderr
// had received, then reads from r.
type promptSeen struct {
	r        io.Reader
	terminal *bytes.Buffer
	seen     *string
}

func (p *promptSeen) Read(b []byte) (int, error) {
	if *p.seen == "" {
		*p.seen = p.terminal.String()
	}
	return p.r.Read(b)
}

// The runner's stderr is a line-buffered masking writer; a prompt has no newline, so it must
// be flushed to reach the terminal before stdin is read.
func TestPromptReachesTerminalBeforeRead(t *testing.T) {
	for name, ask := range map[string]func(*runctx.Context) error{
		"Ask":     func(rc *runctx.Context) error { _, err := Ask(rc, "Name:", "--name"); return err },
		"Confirm": func(rc *runctx.Context) error { _, err := Confirm(rc, "Delete?"); return err },
	} {
		t.Run(name, func(t *testing.T) {
			rc, _, _ := interactiveRC("")
			terminal := new(bytes.Buffer)
			rc.Stderr = mask.NewWriter(terminal, mask.NewRegistry())
			var seen string
			rc.Stdin = &promptSeen{r: strings.NewReader("y\n"), terminal: terminal, seen: &seen}
			if err := ask(rc); err != nil {
				t.Fatal(err)
			}
			if seen == "" {
				t.Errorf("stdin was read before the prompt reached the terminal")
			}
			if !strings.HasSuffix(seen, " ") || strings.Contains(seen, "\n") {
				t.Errorf("terminal before the read = %q, want the prompt only", seen)
			}
		})
	}
}

// A secret in a prompt is still masked when the prompt is flushed.
func TestPromptIsMasked(t *testing.T) {
	rc, _, _ := interactiveRC("x\n")
	terminal := new(bytes.Buffer)
	reg := mask.NewRegistry()
	reg.Add("s3cret")
	rc.Stderr = mask.NewWriter(terminal, reg)
	if _, err := Ask(rc, "Key for s3cret:", "--key"); err != nil {
		t.Fatal(err)
	}
	if want := "Key for ****: "; terminal.String() != want {
		t.Errorf("terminal = %q, want %q", terminal.String(), want)
	}
}

// blockingStdin is a terminal stdin whose Read blocks until a chunk arrives on data, or data
// is closed (end of input). Its first Read calls onFirst before blocking, so a test can
// cancel the run exactly while the prompt waits. Only the reading goroutine touches pending.
type blockingStdin struct {
	onFirst func()
	data    chan string
	first   sync.Once
	pending string
}

func newBlockingStdin(onFirst func()) *blockingStdin {
	return &blockingStdin{onFirst: onFirst, data: make(chan string, 1)}
}

func (b *blockingStdin) Read(p []byte) (int, error) {
	b.first.Do(b.onFirst)
	if b.pending == "" {
		d, ok := <-b.data
		if !ok {
			return 0, io.EOF
		}
		b.pending = d
	}
	n := copy(p, b.pending)
	b.pending = b.pending[n:]
	return n, nil
}

// cancelOnRead is a stdin that cancels the run on its first Read and then returns input at
// once, so the answer arrives after the cancellation.
type cancelOnRead struct {
	cancel context.CancelFunc
	r      io.Reader
}

func (c *cancelOnRead) Read(p []byte) (int, error) {
	c.cancel()
	return c.r.Read(p)
}

// within runs fn and fails the test if it has not returned within a generous guard; a prompt
// that ignores the cancellation would block until input arrives, which these tests send only
// afterwards.
func within(t *testing.T, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the prompt did not return after the context was cancelled")
	}
}

// Ctrl-C while the prompt waits returns the context's error at once, and an answer typed
// afterwards is ignored.
func TestPromptCancelledWhileWaiting(t *testing.T) {
	for name, ask := range map[string]func(*runctx.Context) (any, error){
		"Ask":     func(rc *runctx.Context) (any, error) { return Ask(rc, "Name:", "--name") },
		"Confirm": func(rc *runctx.Context) (any, error) { return Confirm(rc, "Delete?") },
	} {
		t.Run(name, func(t *testing.T) {
			rc, stdout, _ := interactiveRC("")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			rc.Ctx = ctx
			stdin := newBlockingStdin(cancel)
			defer close(stdin.data) // unblocks the abandoned read
			rc.Stdin = stdin
			var got any
			var err error
			within(t, func() { got, err = ask(rc) })
			stdin.data <- "y\n" // typed after Ctrl-C: must change nothing
			if !errors.Is(err, context.Canceled) {
				t.Errorf("error = %v, want context.Canceled", err)
			}
			if got != "" && got != false {
				t.Errorf("answer = %v, want the zero value", got)
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", stdout.String())
			}
		})
	}
}

// An answer that arrives after Ctrl-C, even "yes", returns the context's error.
func TestPromptCancelledBeforeAnswer(t *testing.T) {
	for _, input := range []string{"y\n", "yes", "alice\n"} {
		rc, _, _ := interactiveRC("")
		ctx, cancel := context.WithCancel(context.Background())
		rc.Ctx = ctx
		rc.Stdin = &cancelOnRead{cancel: cancel, r: strings.NewReader(input)}
		ok, err := Confirm(rc, "Delete?")
		if ok || !errors.Is(err, context.Canceled) {
			t.Errorf("Confirm with %q after Ctrl-C = %v, %v; want false, context.Canceled", input, ok, err)
		}
		ctx, cancel = context.WithCancel(context.Background())
		rc.Ctx = ctx
		rc.Stdin = &cancelOnRead{cancel: cancel, r: strings.NewReader(input)}
		got, err := Ask(rc, "Name:", "--name")
		if got != "" || !errors.Is(err, context.Canceled) {
			t.Errorf("Ask with %q after Ctrl-C = %q, %v; want \"\", context.Canceled", input, got, err)
		}
	}
}

// The prompt's line is ended on stderr unless stderr is the terminal that echoed a typed
// newline, so whatever is written next starts on its own line.
func TestPromptLineEnded(t *testing.T) {
	for _, c := range []struct {
		name             string
		stderrIsTerminal bool
		input            string
		end              string
	}{
		{"stderr a terminal, newline", true, "y\n", ""},
		{"stderr a terminal, crlf", true, "y\r\n", ""},
		{"stderr a terminal, end of input after text", true, "y", "\n"},
		{"stderr a terminal, end of input", true, "", "\n"},
		{"stderr redirected, newline", false, "y\n", "\n"},
		{"stderr redirected, end of input after text", false, "y", "\n"},
		{"stderr redirected, end of input", false, "", "\n"},
	} {
		for name, ask := range map[string]func(*runctx.Context) error{
			"Ask":     func(rc *runctx.Context) error { _, err := Ask(rc, "Name:", "--name"); return err },
			"Confirm": func(rc *runctx.Context) error { _, err := Confirm(rc, "Delete?"); return err },
		} {
			t.Run(name+"/"+c.name, func(t *testing.T) {
				rc, stdout, stderr := interactiveRC(c.input)
				rc.StderrIsTerminal = c.stderrIsTerminal
				_ = ask(rc) // an empty answer to Ask is USAGE; the line is ended all the same
				prompt := "Name: "
				if name == "Confirm" {
					prompt = "Delete? [y/N] "
				}
				if want := prompt + c.end; stderr.String() != want {
					t.Errorf("stderr = %q, want %q", stderr.String(), want)
				}
				if stdout.Len() != 0 {
					t.Errorf("stdout = %q, want empty", stdout.String())
				}
			})
		}
	}
	// A read failure ends the line too.
	rc, _, stderr := interactiveRC("")
	rc.Stdin = failingReader{errors.New("device gone")}
	if _, err := Ask(rc, "Name:", "--name"); err == nil {
		t.Fatal("Ask with a failing stdin succeeded")
	}
	if want := "Name: \n"; stderr.String() != want {
		t.Errorf("read failure: stderr = %q, want %q", stderr.String(), want)
	}
}

func TestChoose(t *testing.T) {
	opts := []string{"fix", "send", "cancel"}
	for _, c := range []struct{ input, want string }{
		{"fix\n", "fix"}, {"SEND\n", "send"}, {"  c \n", "cancel"}, {"f", "fix"}, {"se\n", "send"},
	} {
		rc, stdout, stderr := interactiveRC(c.input)
		got, err := Choose(rc, "Use --max-results?", opts, "--allow-unknown")
		if err != nil || got != c.want {
			t.Errorf("Choose(%q) = %q, %v; want %q", c.input, got, err, c.want)
		}
		if want := "Use --max-results? [fix/send/cancel] " + promptEnd(c.input); stderr.String() != want || stdout.Len() != 0 {
			t.Errorf("Choose(%q): stderr %q, stdout %q; want stderr %q", c.input, stderr, stdout, want)
		}
	}
	for _, input := range []string{"", "\n", "maybe\n", "x"} {
		rc, _, _ := interactiveRC(input)
		_, err := Choose(rc, "Pick?", []string{"start", "stop"}, "--mode")
		var e *clierr.Error
		if !errors.As(err, &e) || e.Code != clierr.Usage || !strings.Contains(e.Fix, "start, stop") || !strings.Contains(e.Fix, "--mode") {
			t.Errorf("Choose(%q) = %v, want USAGE listing the options", input, err)
		}
	}
	// An ambiguous prefix names no single option.
	rc, _, _ := interactiveRC("st\n")
	if _, err := Choose(rc, "Pick?", []string{"start", "stop"}, ""); err == nil {
		t.Error("an ambiguous answer was accepted")
	}
	rc, _, _ = interactiveRC("x\n")
	rc.Stdin = failingReader{errors.New("broken")}
	var e *clierr.Error
	if _, err := Choose(rc, "Pick?", opts, ""); !errors.As(err, &e) || e.Code != clierr.IO {
		t.Errorf("read failure: %v, want IO", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rc, _, _ = interactiveRC("fix\n")
	rc.Ctx = ctx
	if _, err := Choose(rc, "Pick?", opts, ""); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
}

func TestChooseNeverPromptsOffATerminal(t *testing.T) {
	for _, c := range nonInteractiveCases() {
		rc, stdin, stdout, stderr := c.build(t)
		_, err := Choose(rc, "Use --max-results?", []string{"fix", "send"}, "--allow-unknown")
		var e *clierr.Error
		if !errors.As(err, &e) || e.Code != clierr.Usage || !strings.Contains(e.Fix, "--allow-unknown") {
			t.Errorf("%s: %v, want USAGE naming the flag", c.name, err)
		}
		if stdin.read || stdout.Len() != 0 || stderr.Len() != 0 {
			t.Errorf("%s: read stdin %v, wrote %q / %q", c.name, stdin.read, stdout, stderr)
		}
	}
}

// gatedStdin blocks every Read until gate is closed, then reads from r: the test decides when
// the answer can arrive.
type gatedStdin struct {
	gate chan struct{}
	r    io.Reader
}

func (g *gatedStdin) Read(p []byte) (int, error) {
	<-g.gate
	return g.r.Read(p)
}

// Ctrl-C and a typed answer with its newline can arrive together, with stderr the terminal that
// echoed the newline. readAnswer's select may then take either case; both must end the prompt's
// line, so the summary line written next starts on a line of its own. Each ordering is forced
// here, without sleeps: the cancelled case by cancelling while the read is held back, so only
// ctx.Done is ready; the answer case by calling finishAnswer with a cancelled context and the
// answer, which is what readAnswer does when select takes that case.
func TestPromptLineEndedWhicheverCaseWins(t *testing.T) {
	// The cancelled case wins.
	rc, _, stderrA := interactiveRC("")
	ctx, cancel := context.WithCancel(context.Background())
	rc.Ctx = ctx
	stdin := &gatedStdin{gate: make(chan struct{}), r: strings.NewReader("y\n")}
	rc.Stdin = stdin
	cancel()
	line, err := readAnswer(rc)
	close(stdin.gate) // lets the abandoned read finish
	if line != "" || !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled case: %q, %v; want \"\", context.Canceled", line, err)
	}

	// The answer case wins, the context already cancelled.
	rc, _, stderrB := interactiveRC("")
	ctx, cancel = context.WithCancel(context.Background())
	cancel()
	line, err = finishAnswer(rc, ctx, lineResult{line: "y", newline: true})
	if line != "" || !errors.Is(err, context.Canceled) {
		t.Errorf("answer case: %q, %v; want \"\", context.Canceled", line, err)
	}

	if stderrA.String() != "\n" || stderrB.String() != stderrA.String() {
		t.Errorf("stderr: cancelled case %q, answer case %q; want the line ended (\"\\n\") in both", stderrA.String(), stderrB.String())
	}

	// Not cancelled: a typed newline on a terminal stderr is the terminal's echo; nothing is added.
	rc, _, stderrC := interactiveRC("")
	line, err = finishAnswer(rc, context.Background(), lineResult{line: "y", newline: true})
	if line != "y" || err != nil || stderrC.String() != "" {
		t.Errorf("not cancelled: %q, %v, stderr %q", line, err, stderrC.String())
	}
}

// AskHidden refuses off a terminal like every prompt, naming what supplies the value, and
// reads nothing.
func TestAskHiddenNonInteractive(t *testing.T) {
	t.Parallel()
	for _, c := range nonInteractiveCases() {
		rc, stdin, stdout, stderr := c.build(t)
		rc.ReadHidden = func() (string, error) { t.Errorf("%s: ReadHidden called", c.name); return "", nil }
		_, err := AskHidden(rc, "Paste the address:", "cld config -n <name> <address>")
		assertUsage(t, err, "Input needed: Paste the address.", "Use cld config -n <name> <address> instead.")
		assertSilent(t, stdin, stdout, stderr)
	}
}

// AskHidden reads with ReadHidden when it is set (echo off: the line is always ended on
// stderr), else a line of stdin; an empty answer is USAGE; a read failure is IO; a cancelled
// run returns the context's error.
func TestAskHidden(t *testing.T) {
	t.Parallel()
	rc, _, stderr := interactiveRC("must not be read")
	rc.ReadHidden = func() (string, error) { return "  cloudinary://k:s@c \n", nil }
	got, err := AskHidden(rc, "Paste:", "")
	if err != nil || got != "cloudinary://k:s@c" || stderr.String() != "Paste: \n" {
		t.Errorf("hidden: %q %v, stderr %q", got, err, stderr.String())
	}
	rc, _, _ = interactiveRC("typed line\nnext\n")
	if got, err := AskHidden(rc, "Paste:", ""); err != nil || got != "typed line" {
		t.Errorf("stdin: %q %v", got, err)
	}
	rc, _, _ = interactiveRC("\n")
	_, err = AskHidden(rc, "Paste:", "--x")
	assertUsage(t, err, "No answer given for: Paste.", "Use --x instead.")
	rc, _, _ = interactiveRC("")
	rc.ReadHidden = func() (string, error) { return "", errors.New("tty gone") }
	if _, err := AskHidden(rc, "Paste:", ""); !errors.As(err, new(*clierr.Error)) || err.(*clierr.Error).Code != clierr.IO {
		t.Errorf("read failure: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	rc, _, _ = interactiveRC("")
	rc.Ctx = ctx
	block := make(chan struct{})
	defer close(block)
	rc.ReadHidden = func() (string, error) { <-block; return "late", nil }
	go cancel()
	if _, err := AskHidden(rc, "Paste:", ""); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
}

func TestChooseMany(t *testing.T) {
	opts := []Option{{"alpha", "alpha", "Alpha site"}, {"beta", "beta", "Beta"}, {"gamma", "gamma", "\x1b[31mred\x1b[0m"}}
	for answer, want := range map[string][]int{
		"1,3\n": {0, 2}, "3 1\n": {0, 2}, "BETA\n": {1}, "all\n": {0, 1, 2}, "2, beta\n": {1}, "\n": nil, "": nil,
	} {
		rc, _, stderr := interactiveRC(answer)
		got, err := ChooseMany(rc, "Which?", opts, "--cloud or --all")
		if err != nil || fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%q: %v %v, want %v", answer, got, err, want)
		}
		out := stderr.String()
		if !strings.Contains(out, "  1. alpha  Alpha site\n") || !strings.Contains(out, "Which? [numbers or names, or all] ") || strings.Contains(out, "\x1b") {
			t.Errorf("%q: prompt %q", answer, out)
		}
	}
	rc, _, _ := interactiveRC("4\ndleta\nbeat\n")
	if _, err := ChooseMany(rc, "Which?", opts, "--cloud"); err == nil || !strings.Contains(err.Error(), "beat") {
		t.Errorf("three wrong answers: %v", err)
	}
	// A typo is asked again, naming it; the next answer counts.
	rc, _, stderr := interactiveRC("bta\nbeta\n")
	got, err := ChooseMany(rc, "Which?", opts, "--cloud")
	if err != nil || fmt.Sprint(got) != "[1]" || !strings.Contains(stderr.String(), `"bta" is not in the list; try again. Which?`) {
		t.Errorf("typo then right: %v %v %q", got, err, stderr.String())
	}
	for _, c := range nonInteractiveCases() {
		rc, stdin, stdout, stderr := c.build(t)
		_, err := ChooseMany(rc, "Which?", opts, "--cloud or --all")
		var ce *clierr.Error
		if !errors.As(err, &ce) || ce.Code != clierr.Usage || !strings.Contains(ce.Fix, "--cloud or --all") {
			t.Errorf("%s: %v", c.name, err)
		}
		assertSilent(t, stdin, stdout, stderr)
	}
}
