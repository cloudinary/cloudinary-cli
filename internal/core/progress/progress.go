// Package progress draws the progress of long work as one status line on a terminal, redrawn in
// place, for a person watching stderr.
//
// The Renderer is pure: it is given each event and the time it arrived, and returns the bytes
// to write. It writes nothing and starts nothing (no timer, no goroutine); the runner owns the
// one writer, so the live line and every other stderr write are ordered. A redraw is a carriage
// return and an erase to the end of the line (Clear) followed by the line; the cursor never
// moves up and is never hidden. Off a terminal, with --json and with --quiet the runner does not
// use it, and progress is the plain lines of runctx.Progress.
package progress

import (
	"strconv"
	"strings"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/style"
)

// ClearLine returns the cursor to the start of the line and erases the line.
const ClearLine = "\r\x1b[K"

// Interval is the shortest time between two redraws of a line that is showing.
const Interval = 100 * time.Millisecond

// DefaultWidth is the width used when the terminal's width cannot be read.
const DefaultWidth = 80

// barMinWidth is the narrowest terminal that shows a bar; barWidth is the bar's width.
const (
	barMinWidth = 60
	barWidth    = 20
	// minName is the shortest a cut name gets before the bar is dropped to make room for it.
	minName = 20
)

// Renderer turns progress events into the bytes that draw them. Its zero value draws ASCII at
// DefaultWidth with no colour and masks nothing. It is not safe for concurrent use: the runner
// calls it under its writer's lock.
type Renderer struct {
	// Width is the terminal's width in columns; 0 or less is DefaultWidth.
	Width int
	// Profile is stderr's style profile: whether to draw Unicode, and the bar's colour.
	Profile style.Profile
	// Mask hides secrets in text taken from an event before it is fitted to the width, so a
	// secret is never cut into a piece the mask no longer recognises. nil masks nothing.
	Mask func(string) string

	showing bool      // a live line is on the screen
	drawn   time.Time // when it was drawn
	subject string    // what the line showing is about (Status.Subject)
}

// Showing reports whether a live line is on the screen.
func (r *Renderer) Showing() bool { return r.showing }

// Clear returns the bytes that erase the live line (ClearLine) when one is showing, and nil
// otherwise. Afterwards no live line is showing.
func (r *Renderer) Clear() []byte {
	if !r.showing {
		return nil
	}
	r.showing = false
	return []byte(ClearLine)
}

// Event returns the bytes that show one progress event that arrived at now. plain is the
// event's plain line as runctx.Progress writes it off a terminal, without its newline.
//
// An event of work under way (Status) redraws the live line: ClearLine and the line, fitted to
// the width. While a line is showing, a new update of the same subject (the same file, the
// same phase) is drawn at most once per Interval: one that comes sooner returns nil, and the
// next one shows the latest state. An event about another subject is drawn at once, so the
// line never shows a finished file while the next one is under way. Any other event is a
// record worth keeping (an item that failed, a warning, a cancellation, an event this package
// does not know): it is written as its plain line and a newline, after clearing the live line
// if one is showing, and the next status event draws the live line again below it.
func (r *Renderer) Event(now time.Time, event string, fields []output.Field, plain string) []byte {
	s, ok := Describe(event, fields)
	if !ok {
		return append(r.Clear(), plain+"\n"...)
	}
	if r.showing && s.Subject == r.subject && now.Sub(r.drawn) < Interval {
		return nil
	}
	r.showing, r.drawn, r.subject = true, now, s.Subject
	return []byte(ClearLine + r.line(s))
}

// Status is what a live line says: a verb, the name of what it acts on, a detail (a count or
// bytes), and how far along it is when the total is known.
type Status struct {
	Verb   string
	Name   string
	Detail string
	// Fraction is how much is done, from 0 to 1; it is drawn as a bar when HasTotal.
	Fraction float64
	HasTotal bool
	// Subject is what the status is about: the file for the upload events, else the event.
	// The throttle applies only to repeated updates of one subject.
	Subject string
}

// itemVerbs are the verbs of the commands whose ".item", ".batch" or ".moved" events count
// items done out of a total, by the event's prefix.
var itemVerbs = map[string]string{
	"sync":       "Syncing",
	"clone":      "Cloning",
	"upload_dir": "Uploading",
	"rm":         "Deleting",
	"tag":        "Tagging",
	"mv":         "Moving",
	"regen":      "Regenerating",
	"migrate":    "Checking",
}

// Describe returns the status an event shows on the live line, and false when the event is a
// record to keep as its own line instead. The events of work under way are:
//
//   - upload.part (file, part, parts, bytes_sent, bytes_total): "Uploading <file>", with bytes
//     sent of the total and a bar when the total is known;
//   - upload.retry (file, part, attempt, code), upload.resumed (file, part, bytes_accepted) and
//     upload.done (file, public_id, existing);
//   - rate_limited (wait_seconds): "Rate limited; waiting 42s…";
//   - <command>.item, .batch and .moved with exactly done and total: "<Verb> 12/40 items"
//     ("files" for upload_dir), with a bar;
//   - <command>.page with exactly pages and one count: "Fetching page 3, 1200 assets";
//   - debug.step (step, of).
//
// Everything else (sync.plan, upload.warning, upload.restart, *.cancelled, an item event
// carrying more than its counts) is a record.
func Describe(event string, fields []output.Field) (Status, bool) {
	s, ok := describe(event, fields)
	s.Subject = event
	if strings.HasPrefix(event, "upload.") {
		s.Subject = "upload " + s.Name
	}
	return s, ok
}

// describe is Describe without the subject.
func describe(event string, fields []output.Field) (Status, bool) {
	get := func(name string) (any, bool) {
		for _, f := range fields {
			if f.Name == name {
				return f.Value, true
			}
		}
		return nil, false
	}
	only := func(names ...string) bool {
		if len(fields) != len(names) {
			return false
		}
		for i, n := range names {
			if fields[i].Name != n {
				return false
			}
		}
		return true
	}
	str := func(name string) string {
		v, _ := get(name)
		s, _ := v.(string)
		return s
	}
	num := func(name string) (int64, bool) {
		v, ok := get(name)
		if !ok {
			return 0, false
		}
		return toInt(v)
	}
	switch event {
	case "upload.part":
		s := Status{Verb: "Uploading", Name: str("file")}
		sent, ok1 := num("bytes_sent")
		total, ok2 := num("bytes_total")
		if ok1 && ok2 && total > 0 {
			s.Detail = Bytes(sent) + " of " + Bytes(total)
			s.Fraction, s.HasTotal = float64(sent)/float64(total), true
		}
		return s, true
	case "upload.retry":
		part, _ := num("part")
		attempt, _ := num("attempt")
		return Status{Verb: "Retrying", Name: str("file"),
			Detail: "part " + strconv.FormatInt(part, 10) + ", attempt " + strconv.FormatInt(attempt, 10)}, true
	case "upload.resumed":
		part, _ := num("part")
		return Status{Verb: "Resuming", Name: str("file"), Detail: "from part " + strconv.FormatInt(part, 10)}, true
	case "upload.done":
		return Status{Verb: "Uploaded", Name: str("file")}, true
	case "rate_limited":
		secs, _ := num("wait_seconds")
		return Status{Verb: "Rate limited; waiting " + strconv.FormatInt(secs, 10) + "s…"}, true
	case "debug.step":
		step, ok1 := num("step")
		of, ok2 := num("of")
		if !ok1 || !ok2 || !only("step", "of") {
			return Status{}, false
		}
		return counted("Working", step, of, "steps"), true
	}
	prefix, kind, found := strings.Cut(event, ".")
	if !found {
		return Status{}, false
	}
	switch kind {
	case "item", "batch", "moved":
		verb, known := itemVerbs[prefix]
		done, ok1 := num("done")
		total, ok2 := num("total")
		if !known || !ok1 || !ok2 || !only("done", "total") {
			return Status{}, false
		}
		unit := "items"
		if prefix == "upload_dir" {
			unit = "files"
		}
		return counted(verb, done, total, unit), true
	case "page":
		if len(fields) != 2 || fields[0].Name != "pages" {
			return Status{}, false
		}
		pages, ok1 := toInt(fields[0].Value)
		n, ok2 := toInt(fields[1].Value)
		if !ok1 || !ok2 {
			return Status{}, false
		}
		return Status{Verb: "Fetching", Detail: "page " + strconv.FormatInt(pages, 10) + ", " +
			strconv.FormatInt(n, 10) + " " + fields[1].Name}, true
	}
	return Status{}, false
}

// counted is the status of done out of total units.
func counted(verb string, done, total int64, unit string) Status {
	s := Status{Verb: verb, Detail: strconv.FormatInt(done, 10) + "/" + strconv.FormatInt(total, 10) + " " + unit}
	if total > 0 {
		s.Fraction, s.HasTotal = float64(done)/float64(total), true
	}
	return s
}

// toInt reads an event's whole number, of any integer type or a float64 with no fraction.
func toInt(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int32:
		return int64(n), true
	case int64:
		return n, true
	case uint32:
		return int64(n), true
	case uint64:
		return int64(n), true
	case float64:
		if n == float64(int64(n)) {
			return int64(n), true
		}
	}
	return 0, false
}

// Bytes formats n bytes in binary units (1 KB is 1024 bytes) to one decimal, without a
// trailing ".0": "512 B", "35.2 MB", "120 MB".
func Bytes(n int64) string {
	if n < 1024 {
		return strconv.FormatInt(n, 10) + " B"
	}
	v := float64(n)
	units := []string{"KB", "MB", "GB", "TB", "PB"}
	unit := ""
	for _, u := range units {
		v /= 1024
		unit = u
		if v < 1024 {
			break
		}
	}
	s := strconv.FormatFloat(v, 'f', 1, 64)
	return strings.TrimSuffix(s, ".0") + " " + unit
}

// width is the terminal's width, or DefaultWidth.
func (r *Renderer) width() int {
	if r.Width <= 0 {
		return DefaultWidth
	}
	return r.Width
}

// columns is the width of s in terminal columns (style.Width).
func columns(s string) int { return style.Width(s) }

// line is the live line for s, at most one column narrower than the terminal (so it never
// reaches the last column, where some terminals wrap): the verb, the name, the detail, and a
// bar when the total is known and the terminal is at least barMinWidth wide. A name too long
// to fit is cut in the middle; when even that cannot fit, the bar goes, then the line's end.
func (r *Renderer) line(s Status) string {
	room := r.width() - 1
	mark := "..."
	if r.Profile.Unicode {
		mark = "…"
	}
	mask := r.Mask
	if mask == nil {
		mask = func(s string) string { return s }
	}
	verb := s.Verb
	if !r.Profile.Unicode {
		verb = strings.ReplaceAll(verb, "…", "...")
	}
	// Masked first, then control characters written out as text, then measured and cut.
	name := strings.Join(strings.Fields(style.Visible(mask(s.Name))), " ")
	detail := style.Visible(mask(s.Detail))

	bar := ""
	barCols := 0
	if s.HasTotal && r.width() >= barMinWidth {
		bar, barCols = r.bar(s.Fraction), barWidth+2
	}
	fixed := columns(verb)
	if detail != "" {
		fixed += 2 + columns(detail)
	}
	if name != "" {
		if over := fixed + 1 + columns(name) + barCols - room; over > 0 && bar != "" {
			// Keep at least minName columns of the name before keeping the bar.
			if columns(name)-over < minName {
				bar, barCols = "", 0
			}
		}
		if avail := room - fixed - 1 - barCols; columns(name) > avail {
			name = cutMiddle(name, avail, mark)
		}
	}
	text := verb
	if name != "" {
		text += " " + name
	}
	if detail != "" {
		text += "  " + detail
	}
	if columns(text) > room {
		text = cutEnd(text, room, mark)
		bar = ""
	}
	if bar != "" && columns(text)+barCols <= room {
		text += "  " + bar
	}
	return text
}

// bar draws fraction f as barWidth cells, the filled ones in the accent colour.
func (r *Renderer) bar(f float64) string {
	f = min(max(f, 0), 1)
	filled := int(f*barWidth + 0.5)
	full, empty := "#", "-"
	if r.Profile.Unicode {
		full, empty = "█", "░"
	}
	return r.Profile.Color(strings.Repeat(full, filled), style.Accent) + strings.Repeat(empty, barWidth-filled)
}

// cutMiddle shortens s to width columns by replacing its middle with mark, keeping a third of
// the room for its start and the rest for its end, where a path has its file's name. Below the
// width of mark and one rune on each side it returns s cut at its end instead.
func cutMiddle(s string, width int, mark string) string {
	if columns(s) <= width {
		return s
	}
	keep := width - columns(mark)
	if keep < 2 {
		return cutEnd(s, width, mark)
	}
	head := style.Head(s, max(keep/3, 1))
	return head + mark + style.Tail(s[len(head):], keep-columns(head))
}

// cutEnd shortens s to width columns, ending it with mark when there is room for it.
func cutEnd(s string, width int, mark string) string {
	if columns(s) <= width {
		return s
	}
	if width <= 0 {
		return ""
	}
	if width <= columns(mark) {
		return style.Head(s, width)
	}
	return style.Head(s, width-columns(mark)) + mark
}
