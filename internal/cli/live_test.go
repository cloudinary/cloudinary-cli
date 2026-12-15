package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/progress"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/style"
)

// liveSecret is a secret the scripted run puts in a file name.
const liveSecret = "zqxLIVEsecret-90210"

// step is one moment of the scripted run: at the time given, either a progress event or a
// plain write to stderr (another writer, as a prompt from interact would be).
type step struct {
	at     time.Duration
	event  string
	fields []output.Field
	write  string
}

func fld(name string, v any) output.Field { return output.Field{Name: name, Value: v} }

// liveScript is long work: the parts of a file, an item that failed, a rate-limit wait, a
// warning written mid-way, and items counted to the end. cancelled cuts it short with Ctrl-C.
func liveScript(cancelled bool) []step {
	long := "/home/someone/Pictures/2026/summer/" + liveSecret + "/hero-banner-final.jpg"
	steps := []step{
		{at: 0, event: "upload.part", fields: []output.Field{fld("file", long), fld("part", 1), fld("parts", 3),
			fld("bytes_sent", int64(5<<20)), fld("bytes_total", int64(12<<20))}},
		{at: 50 * time.Millisecond, event: "upload.part", fields: []output.Field{fld("file", long), fld("part", 2), fld("parts", 3),
			fld("bytes_sent", int64(10<<20)), fld("bytes_total", int64(12<<20))}},
		{at: 200 * time.Millisecond, event: "upload.part", fields: []output.Field{fld("file", long), fld("part", 3), fld("parts", 3),
			fld("bytes_sent", int64(12<<20)), fld("bytes_total", int64(12<<20))}},
		{at: 250 * time.Millisecond, event: "upload.done", fields: []output.Field{fld("file", long), fld("public_id", "hero"), fld("existing", false)}},
		{at: 300 * time.Millisecond, event: "sync.item", fields: []output.Field{fld("done", 1), fld("total", 3), fld("file", "c.jpg"), fld("error", "API")}},
		{at: 310 * time.Millisecond, event: "rate_limited", fields: []output.Field{fld("wait_seconds", 42)}},
		{at: 320 * time.Millisecond, write: "Warning: the folder is large.\n"},
		{at: 500 * time.Millisecond, event: "sync.item", fields: []output.Field{fld("done", 2), fld("total", 3)}},
	}
	if cancelled {
		return append(steps, step{at: 550 * time.Millisecond, event: "sync.cancelled", fields: []output.Field{fld("done", 2), fld("total", 3)}})
	}
	return append(steps,
		step{at: 700 * time.Millisecond, event: "sync.item", fields: []output.Field{fld("done", 3), fld("total", 3)}},
		step{at: 750 * time.Millisecond, event: "sync.item", fields: []output.Field{fld("done", 3), fld("total", 3)}})
}

// scripted is a test command that plays steps on the run, advancing clock, and ends with an
// outcome or, when cancelled, CANCELLED.
func scripted(clock *time.Time, steps []step, cancelled bool) *cobra.Command {
	return command("work", "Test command work.", func(rc *runctx.Context, _ []string) (output.Result, error) {
		start := *clock
		for _, s := range steps {
			*clock = start.Add(s.at)
			if s.write != "" {
				_, _ = io.WriteString(rc.Stderr, s.write)
				continue
			}
			rc.Progress(s.event, s.fields...)
		}
		if cancelled {
			e := clierr.New(clierr.Cancelled, "Interrupted after 2 of 3.")
			e.Fix = "Run the same command again."
			return output.Result{}, e
		}
		res := output.List(output.NewRecord("id", output.Field{Name: "id", Value: "hero"}))
		res.Outcome = "Synced 3 items."
		return res, nil
	})
}

// chunk is one write that reached the stream, and the clock when it did.
type chunk struct {
	at   time.Time
	text string
}

// recorder is a stderr that keeps each write with the time.
type recorder struct {
	bytes.Buffer
	clock  *time.Time
	chunks []chunk
}

func (r *recorder) Write(p []byte) (int, error) {
	r.chunks = append(r.chunks, chunk{*r.clock, string(p)})
	return r.Buffer.Write(p)
}

// liveRun plays the script with stderr a terminal (or not) of the given width, in env plus a
// UTF-8 locale and the secret.
func liveRun(t *testing.T, cancelled, stderrTTY bool, width int, env map[string]string, flags ...string) (result, []chunk) {
	t.Helper()
	all := map[string]string{"LANG": "en_US.UTF-8", "CLOUDINARY_API_SECRET": liveSecret}
	for k, v := range env {
		all[k] = v
	}
	rc, _, _ := runctx.NewTest("", all)
	rc.GOOS = "linux" // a terminal styled by the Unix rules (the locale), on every machine
	clock := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	rec := &recorder{clock: &clock}
	rc.Stderr = rec
	rc.Now = func() time.Time { return clock }
	rc.StderrIsTerminal = stderrTTY
	rc.EnableStderrVirtualTerminal = func() bool { return true }
	rc.StderrWidth = func() (int, bool) { return width, width > 0 }
	got := runWith(context.Background(), rc, append([]string{"work"}, flags...), scripted(&clock, liveScript(cancelled), cancelled))
	for i := 0; i+6 <= len(liveSecret); i++ {
		if strings.Contains(got.stdout+got.stderr, liveSecret[i:i+6]) {
			t.Errorf("a piece of the secret %q reached a stream: %q", liveSecret[i:i+6], got.stderr)
		}
	}
	return got, rec.chunks
}

// The plain stderr of the script, as every run off a terminal writes it today.
const (
	plainFile  = "/home/someone/Pictures/2026/summer/****/hero-banner-final.jpg"
	plainParts = "upload.part: file=" + plainFile + " part=1 parts=3 bytes_sent=5242880 bytes_total=12582912\n" +
		"upload.part: file=" + plainFile + " part=2 parts=3 bytes_sent=10485760 bytes_total=12582912\n" +
		"upload.part: file=" + plainFile + " part=3 parts=3 bytes_sent=12582912 bytes_total=12582912\n" +
		"upload.done: file=" + plainFile + " public_id=hero existing=false\n"
	plainFailed = "sync.item: done=1 total=3 file=c.jpg error=API\n"
	plainMiddle = "rate_limited: wait_seconds=42\n" + "Warning: the folder is large.\n" + "sync.item: done=2 total=3\n"
	plainDone   = plainParts + plainFailed + plainMiddle + "sync.item: done=3 total=3\n" + "sync.item: done=3 total=3\n" + "Synced 3 items.\n"
	plainCancel = plainParts + plainFailed + plainMiddle + "sync.cancelled: done=2 total=3\n" +
		"Interrupted after 2 of 3.\nCode: CANCELLED\nFix: Run the same command again.\n"
	screenDone   = plainFailed + "Warning: the folder is large.\n" + "Synced 3 items.\n"
	screenCancel = plainFailed + "Warning: the folder is large.\n" + "sync.cancelled: done=2 total=3\n" +
		"Interrupted after 2 of 3.\nCode: CANCELLED\nFix: Run the same command again.\n"
)

// TestLiveProgressOffTerminal: piped, with --json, with --quiet, and on a terminal where
// styling is off, progress is today's bytes.
func TestLiveProgressOffTerminal(t *testing.T) {
	t.Parallel()
	for _, cancelled := range []bool{false, true} {
		want := plainDone
		if cancelled {
			want = plainCancel
		}
		got, _ := liveRun(t, cancelled, false, 100, nil)
		if got.stderr != want {
			t.Errorf("cancelled %v piped:\n got %q\nwant %q", cancelled, got.stderr, want)
		}
		for _, env := range []map[string]string{{"NO_COLOR": "1"}, {"CI": "true"}, {"TERM": "dumb"}} {
			if on, _ := liveRun(t, cancelled, true, 100, env); on.stderr != want {
				t.Errorf("cancelled %v %v on a terminal:\n got %q\nwant %q", cancelled, env, on.stderr, want)
			}
		}
		for _, flags := range [][]string{{"--json"}, {"--quiet"}, {"--json", "--quiet"}, {"--jq", "."}} {
			on, _ := liveRun(t, cancelled, true, 100, nil, flags...)
			off, _ := liveRun(t, cancelled, false, 100, nil, flags...)
			// (The error text on a terminal is styled, as before: compare it unstyled.)
			if unstyled(on) != off || strings.Contains(on.stderr, "\r") || strings.Contains(on.stderr, "\x1b[K") {
				t.Errorf("cancelled %v %q: on a terminal %q, piped %q", cancelled, flags, on.stderr, off.stderr)
			}
			if flags[0] == "--json" && len(flags) == 1 && !strings.Contains(on.stderr, `{"event":"upload.part","file":"`+plainFile+`"`) {
				t.Errorf("%q: no JSON event: %q", flags, on.stderr)
			}
		}
	}
	// --quiet: no progress; only the script's own write remains.
	if got, _ := liveRun(t, false, true, 100, nil, "--quiet"); got.stderr != "Warning: the folder is large.\n" {
		t.Errorf("--quiet: %q", got.stderr)
	}
}

// TestLiveProgressOnTerminal: at 60 and 100 columns, the run redraws one live line, keeps the
// records as their own lines in order, clears the live line before any other write and at the
// end, and leaves the screen as a person should see it: the records, the warning, and the
// outcome last, with no live line left.
func TestLiveProgressOnTerminal(t *testing.T) {
	t.Parallel()
	for _, width := range []int{60, 100} {
		for _, cancelled := range []bool{false, true} {
			where := fmt.Sprintf("width %d cancelled %v", width, cancelled)
			got, chunks := liveRun(t, cancelled, true, width, nil)
			want := screenDone
			if cancelled {
				want = screenCancel
			}
			if got.stdout != "" && cancelled || got.stdout == "" && !cancelled {
				t.Errorf("%s: stdout %q", where, got.stdout)
			}
			if !strings.Contains(got.stderr, "\r\x1b[K") {
				t.Errorf("%s: no redraw: %q", where, got.stderr)
			}
			for _, bad := range []string{"\x1b[A", "\x1b[?25l", "\x1b[?25h", "\x1b[s", "\x1b[u"} {
				if strings.Contains(got.stderr, bad) {
					t.Errorf("%s: %q in %q", where, bad, got.stderr)
				}
			}
			// The final screen, with the terminal's wrapping at width.
			lines := screen(t, got.stderr, width)
			for i, l := range lines {
				lines[i] = strings.TrimRight(style.Strip(l), " ")
			}
			if s := strings.Join(lines, "\n"); s != want {
				t.Errorf("%s: final screen\n%s\nwant\n%s\nfrom %q", where, s, want, got.stderr)
			}
			checkLiveWrites(t, where, got.stderr, width)
			checkThrottle(t, where, chunks)
		}
	}
}

// liveVerbs start the text of a live line.
var liveVerbs = []string{"Uploading", "Uploaded", "Retrying", "Resuming", "Rate limited", "Syncing", "Fetching", "Working"}

// checkLiveWrites: split at each clear, a piece that holds a newline (a write that is not a
// redraw) never starts with a live line, so nothing was written after a live line without a
// clear first; every live line fits in width-1 columns; the stream ends with no live line.
func checkLiveWrites(t *testing.T, where, stderr string, width int) {
	t.Helper()
	pieces := strings.Split(stderr, progress.ClearLine)
	for i, p := range pieces {
		text := style.Strip(p)
		first, _, hasNewline := strings.Cut(text, "\n")
		isLive := false
		for _, v := range liveVerbs {
			if strings.HasPrefix(first, v) {
				isLive = true
			}
		}
		if i > 0 && isLive && hasNewline {
			t.Errorf("%s: text written after a live line without clearing it: %q", where, p)
		}
		if i > 0 && isLive && utf8.RuneCountInString(first) > width-1 {
			t.Errorf("%s: live line of %d columns: %q", where, utf8.RuneCountInString(first), first)
		}
		if i == len(pieces)-1 && isLive {
			t.Errorf("%s: the run ended with a live line: %q", where, p)
		}
	}
}

// checkThrottle: two redraws (writes starting with a clear and holding no newline) of the same
// subject with no other write between them are at least progress.Interval apart on the run's
// clock.
func checkThrottle(t *testing.T, where string, chunks []chunk) {
	t.Helper()
	var last *chunk
	for i := range chunks {
		c := &chunks[i]
		redraw := strings.HasPrefix(c.text, progress.ClearLine) && !strings.Contains(c.text, "\n") && len(c.text) > len(progress.ClearLine)
		if !redraw {
			last = nil
			continue
		}
		// The throttle is per subject: the text before the first double space ("Uploading
		// <file>", "Syncing") names it; a new subject is drawn at once.
		subject := func(c *chunk) string {
			text, _, _ := strings.Cut(style.Strip(strings.TrimPrefix(c.text, progress.ClearLine)), "  ")
			return text
		}
		if last != nil && subject(last) == subject(c) && c.at.Sub(last.at) < progress.Interval {
			t.Errorf("%s: redraws %v apart: %q then %q", where, c.at.Sub(last.at), last.text, c.text)
		}
		last = c
	}
}

// TestLiveProgressMasks: the secret in the file name is masked in the live line, which cuts
// the name, at every width (liveRun checks no piece of it reaches a stream).
func TestLiveProgressMasks(t *testing.T) {
	t.Parallel()
	for _, w := range []int{30, 60, 100, 300} {
		got, _ := liveRun(t, false, true, w, nil)
		if !strings.Contains(got.stderr, "Uploading") {
			t.Errorf("width %d: no live line: %q", w, got.stderr)
		}
	}
}
