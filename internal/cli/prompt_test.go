package cli

import (
	"context"
	"io"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// heldStdin is a terminal stdin whose Read blocks until a chunk arrives on data, or data is
// closed (end of input). Its first Read calls onFirst before blocking, so a test can cancel
// the run exactly while a prompt waits. Only the reading goroutine touches pending.
type heldStdin struct {
	onFirst func()
	data    chan string
	first   sync.Once
	pending string
}

func newHeldStdin(onFirst func()) *heldStdin {
	return &heldStdin{onFirst: onFirst, data: make(chan string, 1)}
}

func (h *heldStdin) Read(p []byte) (int, error) {
	h.first.Do(h.onFirst)
	if h.pending == "" {
		d, ok := <-h.data
		if !ok {
			return 0, io.EOF
		}
		h.pending = d
	}
	n := copy(p, h.pending)
	h.pending = h.pending[n:]
	return n, nil
}

// cancelThenAnswer is a stdin that cancels the run on its first Read and returns the answer
// in the same call, so the answer arrives after the cancellation.
type cancelThenAnswer struct {
	cancel context.CancelFunc
	r      io.Reader
}

func (c *cancelThenAnswer) Read(p []byte) (int, error) {
	c.cancel()
	return c.r.Read(p)
}

// runGuarded runs args and fails the test if the run has not returned within a generous
// guard: a prompt that ignores Ctrl-C blocks until input arrives, which these tests send only
// afterwards.
func runGuarded(t *testing.T, ctx context.Context, rc *runctx.Context, args []string) result {
	t.Helper()
	done := make(chan result, 1)
	go func() { done <- runWith(ctx, rc, args) }()
	select {
	case got := <-done:
		return got
	case <-time.After(10 * time.Second):
		t.Fatal("the run did not end after Ctrl-C at the prompt")
		return result{}
	}
}

// checkCancelled checks a run ended by Ctrl-C: exit 130, stdout empty, and with --json a
// CANCELLED summary line that is valid and last on stderr.
func checkCancelled(t *testing.T, name string, got result, jsonOn bool) {
	t.Helper()
	if got.code != 130 || got.stdout != "" {
		t.Errorf("%s: exit %d, stdout %q; want 130 and empty", name, got.code, got.stdout)
	}
	if !jsonOn {
		if !strings.HasSuffix(got.stderr, "\nCode: CANCELLED\n"+lastLine(got.stderr)) {
			t.Errorf("%s: stderr %q, want the CANCELLED text", name, got.stderr)
		}
		return
	}
	s, err := lastSummary(got.stderr, false)
	if err != nil {
		t.Errorf("%s: %v", name, err)
		return
	}
	if s.Error.Code != "CANCELLED" {
		t.Errorf("%s: code %s, want CANCELLED", name, s.Error.Code)
	}
}

// lastLine is the last line of s, with its newline.
func lastLine(s string) string {
	body := strings.TrimSuffix(s, "\n")
	return body[strings.LastIndexByte(body, '\n')+1:] + "\n"
}

// Ctrl-C at the --destroy confirmation ends the run as CANCELLED at once, and the state
// directory is unchanged even when "y" is typed afterwards.
func TestDestroyCancelledAtPrompt(t *testing.T) {
	t.Parallel()
	for _, jsonOn := range []bool{true, false} {
		dir := destroyDir(t)
		before := dirBytes(t, dir)
		ctx, cancel := context.WithCancel(context.Background())
		rc, _, _ := runctx.NewTest("", nil)
		rc.StdinIsTerminal, rc.StdoutIsTerminal, rc.StderrIsTerminal = true, true, true
		stdin := newHeldStdin(cancel)
		rc.Stdin = stdin
		args := debugArgs("--destroy", "--state-dir", dir)
		if jsonOn {
			args = append(args, "--json")
		}
		got := runGuarded(t, ctx, rc, args)
		stdin.data <- "y\n" // typed after Ctrl-C
		close(stdin.data)
		checkCancelled(t, "destroy", unstyled(got), jsonOn)
		if after := dirBytes(t, dir); !reflect.DeepEqual(after, before) {
			t.Errorf("the directory changed after Ctrl-C: %v -> %v", before, after)
		}
		cancel()
	}
}

// "y" that arrives after Ctrl-C does not confirm.
func TestDestroyAnswerAfterCancel(t *testing.T) {
	t.Parallel()
	dir := destroyDir(t)
	before := dirBytes(t, dir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rc, _, _ := runctx.NewTest("", nil)
	rc.StdinIsTerminal, rc.StdoutIsTerminal, rc.StderrIsTerminal = true, true, true
	rc.Stdin = &cancelThenAnswer{cancel: cancel, r: strings.NewReader("y\n")}
	got := runGuarded(t, ctx, rc, debugArgs("--destroy", "--state-dir", dir, "--json"))
	checkCancelled(t, "destroy", got, true)
	if after := dirBytes(t, dir); !reflect.DeepEqual(after, before) {
		t.Errorf("the directory changed after Ctrl-C: %v -> %v", before, after)
	}
}

// Ctrl-C at the --ask prompt ends the run as CANCELLED at once.
func TestAskCancelledAtPrompt(t *testing.T) {
	t.Parallel()
	for _, jsonOn := range []bool{true, false} {
		ctx, cancel := context.WithCancel(context.Background())
		rc, _, _ := runctx.NewTest("", nil)
		rc.StdinIsTerminal, rc.StdoutIsTerminal, rc.StderrIsTerminal = true, true, true
		stdin := newHeldStdin(cancel)
		rc.Stdin = stdin
		args := debugArgs("--ask")
		if jsonOn {
			args = append(args, "--json")
		}
		got := runGuarded(t, ctx, rc, args)
		stdin.data <- "bob\n"
		close(stdin.data)
		checkCancelled(t, "ask", unstyled(got), jsonOn)
		if !strings.HasPrefix(got.stderr, "Name: \n") {
			t.Errorf("ask: stderr %q, want the prompt line ended", got.stderr)
		}
		cancel()
	}
}

// After a prompt, the last stderr line with --json is a valid summary line, whether or not
// stderr is the terminal the answer was typed on.
func TestPromptThenSummaryLine(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name             string
		args             []string
		stderrIsTerminal bool
		input            string
		want             result
	}{
		{"ask, stderr redirected", []string{"--ask", "--json"}, false, "bob\n",
			result{stdout: `{"name":"bob","greeting":"Hello, bob."}` + "\n", stderr: "Name: \n" + okLine}},
		{"ask, stderr a terminal", []string{"--ask", "--json"}, true, "bob\n",
			result{stdout: `{"name":"bob","greeting":"Hello, bob."}` + "\n", stderr: "Name: " + okLine}},
		{"ask, end of input after text", []string{"--ask", "--json"}, true, "bob",
			result{stdout: `{"name":"bob","greeting":"Hello, bob."}` + "\n", stderr: "Name: \n" + okLine}},
		{"ask, text, stderr redirected", []string{"--ask"}, false, "bob\n",
			result{stdout: "name: bob\ngreeting: Hello, bob.\n", stderr: "Name: \nGreeted bob.\n"}},
		{"ask, text, stderr a terminal", []string{"--ask"}, true, "bob\n",
			result{stdout: "name: bob\ngreeting: Hello, bob.\n", stderr: "Name: Greeted bob.\n"}},
		{"ask, end of input", []string{"--ask", "--json"}, true, "",
			result{stderr: "Name: \n" + `{"ok":false,"error":{"code":"USAGE","exit_code":2,"message":"No answer given for: Name.","fix":"Pass --name <value>."}}` + "\n", code: 2}},
	} {
		rc, _, _ := runctx.NewTest(c.input, nil)
		rc.StdinIsTerminal, rc.StderrIsTerminal = true, c.stderrIsTerminal
		got := runWith(context.Background(), rc, debugArgs(c.args...))
		check(t, c.name, got, c.want)
		// On a terminal stderr the echoed newline is not in the buffer; the terminal shows it.
		if slices.Contains(c.args, "--json") && strings.HasPrefix(got.stderr, "Name: \n") {
			if err := checkSummaryLine(strings.TrimSuffix(lastLine(got.stderr), "\n")); err != nil {
				t.Errorf("%s: last stderr line: %v", c.name, err)
			}
		}
	}
}

// The same for the --destroy confirmation, including end of input (Ctrl-D) at [y/N].
func TestConfirmThenSummaryLine(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name             string
		stderrIsTerminal bool
		input            string
		end              string
	}{
		{"stderr redirected", false, "n\n", "\n"},
		{"stderr a terminal", true, "n\n", ""},
		{"end of input", true, "", "\n"},
		{"end of input, stderr redirected", false, "", "\n"},
	} {
		for _, jsonOn := range []bool{true, false} {
			dir := destroyDir(t)
			rc, _, _ := runctx.NewTest(c.input, nil)
			rc.StdinIsTerminal, rc.StderrIsTerminal = true, c.stderrIsTerminal
			args := debugArgs("--destroy", "--state-dir", dir)
			after := "Nothing destroyed.\n"
			if jsonOn {
				args = append(args, "--json")
				after = okLine
			}
			got := runWith(context.Background(), rc, args)
			want := "Destroy the state in " + dir + "? [y/N] " + c.end + after
			if got.code != 0 || got.stderr != want {
				t.Errorf("%s json=%v: exit %d, stderr %q; want 0, %q", c.name, jsonOn, got.code, got.stderr, want)
			}
			if jsonOn && c.end != "" {
				if err := checkSummaryLine(strings.TrimSuffix(lastLine(got.stderr), "\n")); err != nil {
					t.Errorf("%s: last stderr line: %v", c.name, err)
				}
			}
		}
	}
}
