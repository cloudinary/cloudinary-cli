package cli

import (
	"sync"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/mask"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/progress"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// liveStderr is the run's stderr when stderr is a terminal: the one writer through which the
// live progress line (package progress) and every other stderr write go, so they never mix. Each
// write that is not a redraw first clears a live line that is showing, so nothing is glued to
// it or left half-drawn. Whether the live line is drawn at all is decided at the first progress
// event, once the flags are parsed: only for plain progress (not --json, --jq or --quiet,
// which runctx.Progress handles before offering an event) on a stderr whose style profile is
// enabled (not NO_COLOR, CI or TERM=dumb). Otherwise it passes every write through as is.
type liveStderr struct {
	mu sync.Mutex
	w  *mask.Writer
	rc *runctx.Context
	// maskText masks the run's secrets in text taken from an event, before it is fitted.
	maskText func(string) string
	r        *progress.Renderer // nil until decided; nil after deciding means progress stays plain
	set      bool               // the decision was made
}

// newLiveStderr returns the live writer over w for the run rc, whose secrets reg holds.
func newLiveStderr(w *mask.Writer, rc *runctx.Context, reg *mask.Registry) *liveStderr {
	return &liveStderr{w: w, rc: rc, maskText: reg.Mask}
}

// Write clears the live line if one is showing, then writes p.
func (l *liveStderr) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.clear(); err != nil {
		return 0, err
	}
	return l.w.Write(p)
}

// Flush flushes the masking writer, so a prompt with no trailing newline is shown.
func (l *liveStderr) Flush() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Flush()
}

// end clears the live line if one is showing, before stdout is written or the run ends.
func (l *liveStderr) end() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.r != nil && l.r.Showing() {
		_ = l.clear()
		_ = l.w.Flush()
	}
}

// clear writes the bytes that clear the live line, if one is showing. l.mu is held.
func (l *liveStderr) clear() error {
	if l.r == nil {
		return nil
	}
	if b := l.r.Clear(); b != nil {
		_, err := l.w.Write(b)
		return err
	}
	return nil
}

// progress is the run's runctx.Context.LiveProgress: it shows a plain progress event on the
// live line, or reports false so it is written as its plain line.
func (l *liveStderr) progress(event string, fields []output.Field, plain string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.set {
		l.set = true
		if p := stderrStyle(l.rc); p.Enabled() {
			r := &progress.Renderer{Profile: p}
			if l.rc.StderrWidth != nil {
				if w, ok := l.rc.StderrWidth(); ok {
					r.Width = w
				}
			}
			r.Mask = l.maskText
			l.r = r
		}
	}
	if l.r == nil {
		return false
	}
	now := time.Now
	if l.rc.Now != nil {
		now = l.rc.Now
	}
	if b := l.r.Event(now(), event, fields, plain); len(b) > 0 {
		_, _ = l.w.Write(b)
		// A redraw has no newline: flush it so it reaches the terminal now. The masking
		// writer masks the whole redraw, which is written in one piece.
		_ = l.w.Flush()
	}
	return true
}
