package progress

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/style"
)

func f(name string, v any) output.Field { return output.Field{Name: name, Value: v} }

func part(file string, sent, total int64) []output.Field {
	return []output.Field{f("file", file), f("part", 1), f("parts", 3), f("bytes_sent", sent), f("bytes_total", total)}
}

var t0 = time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)

func TestBytes(t *testing.T) {
	t.Parallel()
	for n, want := range map[int64]string{
		0: "0 B", 1023: "1023 B", 1024: "1 KB", 1536: "1.5 KB",
		36909875: "35.2 MB", 120 << 20: "120 MB", 5 << 30: "5 GB",
	} {
		if got := Bytes(n); got != want {
			t.Errorf("Bytes(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestDescribe(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		event  string
		fields []output.Field
		live   bool
		verb   string
		detail string
	}{
		{"upload.part", part("a.mov", 36909875, 120<<20), true, "Uploading", "35.2 MB of 120 MB"},
		{"upload.part", part("empty", 0, 0), true, "Uploading", ""},
		{"upload.retry", []output.Field{f("file", "a"), f("part", 2), f("attempt", 2), f("code", "NETWORK")}, true, "Retrying", "part 2, attempt 2"},
		{"upload.resumed", []output.Field{f("file", "a"), f("part", 3), f("bytes_accepted", 10)}, true, "Resuming", "from part 3"},
		{"upload.done", []output.Field{f("file", "a"), f("public_id", "a"), f("existing", false)}, true, "Uploaded", ""},
		{"rate_limited", []output.Field{f("wait_seconds", 42)}, true, "Rate limited; waiting 42s…", ""},
		{"sync.item", []output.Field{f("done", 12), f("total", 40)}, true, "Syncing", "12/40 items"},
		{"upload_dir.item", []output.Field{f("done", 1), f("total", 4)}, true, "Uploading", "1/4 files"},
		{"rm.batch", []output.Field{f("done", 100), f("total", 250)}, true, "Deleting", "100/250 items"},
		{"search.page", []output.Field{f("pages", 3), f("assets", 1200)}, true, "Fetching", "page 3, 1200 assets"},
		{"debug.step", []output.Field{f("step", 2), f("of", 5)}, true, "Working", "2/5 steps"},
		// Records kept as their own lines.
		{"sync.plan", []output.Field{f("upload", 3), f("download", 0)}, false, "", ""},
		{"upload.warning", []output.Field{f("file", "a"), f("message", "m")}, false, "", ""},
		{"upload.restart", []output.Field{f("file", "a"), f("reason", "r")}, false, "", ""},
		{"sync.cancelled", []output.Field{f("done", 1), f("total", 2)}, false, "", ""},
		{"migrate.item", []output.Field{f("done", 1), f("total", 2), f("url", "u"), f("status", 404)}, false, "", ""},
		{"nosuch.thing", nil, false, "", ""},
		{"plain", nil, false, "", ""},
	} {
		s, live := Describe(c.event, c.fields)
		if live != c.live || s.Verb != c.verb || s.Detail != c.detail {
			t.Errorf("Describe(%s) = %+v, %v; want verb %q detail %q live %v", c.event, s, live, c.verb, c.detail, c.live)
		}
	}
}

// visible is s without its SGR sequences and the ClearLine prefix.
func visible(s string) string { return style.Strip(strings.TrimPrefix(s, ClearLine)) }

// TestLineFits: every live line is at most one column narrower than the terminal, a long name
// is cut in the middle, the bar appears only from 60 columns with a known total, and the marks
// follow the profile.
func TestLineFits(t *testing.T) {
	t.Parallel()
	long := "/home/someone/Pictures/2026/summer-campaign/hero-banners/final-final/banner-wide-01.png"
	profiles := map[string]style.Profile{
		"ascii":     {Mode: style.Color256},
		"unicode":   {Mode: style.Color256, Unicode: true},
		"truecolor": {Mode: style.TrueColor, Unicode: true},
	}
	for name, p := range profiles {
		for _, w := range []int{20, 40, 59, 60, 80, 100, 200} {
			for _, ev := range []struct {
				event  string
				fields []output.Field
			}{
				{"upload.part", part(long, 36909875, 120<<20)},
				{"upload.part", part("a.png", 10, 20)},
				{"rate_limited", []output.Field{f("wait_seconds", 42)}},
				{"sync.item", []output.Field{f("done", 12), f("total", 40)}},
				{"upload.retry", []output.Field{f("file", long), f("part", 2), f("attempt", 2), f("code", "NETWORK")}},
			} {
				r := &Renderer{Width: w, Profile: p}
				out := string(r.Event(t0, ev.event, ev.fields, "plain"))
				where := name + " " + ev.event
				if !strings.HasPrefix(out, ClearLine) || strings.Contains(out, "\n") {
					t.Fatalf("%s at %d: not a redraw: %q", where, w, out)
				}
				text := visible(out)
				if n := utf8.RuneCountInString(text); n > w-1 {
					t.Errorf("%s at %d: %d columns: %q", where, w, n, text)
				}
				hasBar := strings.Contains(text, "░") || strings.Contains(text, "--------")
				if hasBar && w < 60 {
					t.Errorf("%s at %d: a bar below 60 columns: %q", where, w, text)
				}
				if w >= 100 && ev.event == "sync.item" && !hasBar {
					t.Errorf("%s at %d: no bar: %q", where, w, text)
				}
				if p.Unicode && (strings.Contains(text, "...") || strings.Contains(text, "#")) ||
					!p.Unicode && (strings.ContainsAny(text, "…█░")) {
					t.Errorf("%s at %d: marks do not follow the profile: %q", where, w, text)
				}
				if ev.fields[0].Value == long && w >= 60 && !strings.Contains(text, "wide-01.png") {
					t.Errorf("%s at %d: the name was not cut in the middle: %q", where, w, text)
				}
			}
		}
	}
}

// TestBarColour: the bar's filled part is in the accent colour; nothing else is coloured.
func TestBarColour(t *testing.T) {
	t.Parallel()
	p := style.Profile{Mode: style.TrueColor, Unicode: true}
	r := &Renderer{Width: 100, Profile: p}
	out := string(r.Event(t0, "sync.item", []output.Field{f("done", 1), f("total", 2)}, ""))
	want := ClearLine + "Syncing  1/2 items  " + p.Color(strings.Repeat("█", 10), style.Accent) + strings.Repeat("░", 10)
	if out != want {
		t.Errorf("got %q\nwant %q", out, want)
	}
}

// TestThrottle: while a line is showing it is redrawn at most once per Interval of the
// injected clock; a record always goes out, clears the line, and the next status draws again.
func TestThrottle(t *testing.T) {
	t.Parallel()
	r := &Renderer{Width: 80}
	ev := []output.Field{f("done", 1), f("total", 9)}
	var draws []time.Time
	for i := 0; i < 50; i++ {
		now := t0.Add(time.Duration(i) * 30 * time.Millisecond)
		if b := r.Event(now, "sync.item", ev, ""); b != nil {
			draws = append(draws, now)
		}
	}
	for i := 1; i < len(draws); i++ {
		if d := draws[i].Sub(draws[i-1]); d < Interval {
			t.Fatalf("redraws %v apart", d)
		}
	}
	if len(draws) < 10 || len(draws) > 15 {
		t.Errorf("%d redraws in 1.5s of events every 30ms", len(draws))
	}
	now := draws[len(draws)-1].Add(time.Millisecond)
	if got := string(r.Event(now, "upload.warning", nil, "upload.warning: file=a")); got != ClearLine+"upload.warning: file=a\n" {
		t.Errorf("record = %q", got)
	}
	if r.Showing() {
		t.Error("a line shows after a record")
	}
	if b := r.Event(now, "sync.item", ev, ""); b == nil {
		t.Error("the status after a record was not drawn")
	}
	if got := string(r.Clear()); got != ClearLine || r.Showing() || r.Clear() != nil {
		t.Errorf("Clear = %q, then showing %v", got, r.Showing())
	}
	// A record with nothing showing is written as is.
	if got := string(r.Event(now, "x.y", nil, "x.y")); got != "x.y\n" {
		t.Errorf("record = %q", got)
	}
}

// TestMaskBeforeCut: a secret in a name is masked before the name is fitted, so no piece of it
// survives the cut.
func TestMaskBeforeCut(t *testing.T) {
	t.Parallel()
	const secret = "zqxSECRETvalue-77731"
	r := &Renderer{Width: 40, Mask: func(s string) string { return strings.ReplaceAll(s, secret, "****") }}
	for _, name := range []string{"/tmp/" + secret + "/a-very-long-file-name-that-is-cut.jpg", secret} {
		out := string(r.Event(t0.Add(time.Hour), "upload.part", part(name, 1, 2), ""))
		r.Clear()
		for i := 0; i+6 <= len(secret); i++ {
			if strings.Contains(out, secret[i:i+6]) {
				t.Errorf("a piece of the secret %q in %q", secret[i:i+6], out)
			}
		}
	}
}

// TestNewSubjectDrawsAtOnce: `cld upload small.txt big.bin`: the first part of
// big.bin, coming right after small.txt finished, is drawn at once; repeated updates of
// big.bin are throttled again.
func TestNewSubjectDrawsAtOnce(t *testing.T) {
	t.Parallel()
	r := &Renderer{Width: 80}
	if r.Event(t0, "upload.part", part("small.txt", 10, 10), "") == nil {
		t.Fatal("first event not drawn")
	}
	b := r.Event(t0.Add(10*time.Millisecond), "upload.part", part("big.bin", 5<<20, 100<<20), "")
	if !strings.Contains(string(b), "big.bin") {
		t.Errorf("a new file was not drawn at once: %q", b)
	}
	if b := r.Event(t0.Add(20*time.Millisecond), "upload.part", part("big.bin", 10<<20, 100<<20), ""); b != nil {
		t.Errorf("a repeated update within the interval was drawn: %q", b)
	}
	if b := r.Event(t0.Add(30*time.Millisecond), "sync.item", []output.Field{f("done", 1), f("total", 2)}, ""); b == nil {
		t.Error("a new phase was not drawn at once")
	}
	if b := r.Event(t0.Add(130*time.Millisecond), "upload.part", part("big.bin", 20<<20, 100<<20), ""); b == nil {
		t.Error("back to big.bin after the interval: not drawn")
	}
}

// TestLineDisplayWidth: names of wide characters or combining sequences are measured in
// display columns, so the line never wraps; control characters in a name are written out.
func TestLineDisplayWidth(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		"/photos/日本語のファイル名/日本語のファイル名日本語のファイル名.jpg",
		strings.Repeat("é", 60) + ".jpg",
		"x\x1b[2J\x1b]0;title\x07" + strings.Repeat("y", 50),
	} {
		for _, w := range []int{30, 40, 60, 100} {
			for _, p := range []style.Profile{{Mode: style.Color256, Unicode: true}, {Mode: style.Color256}} {
				r := &Renderer{Width: w, Profile: p}
				text := visible(string(r.Event(t0, "upload.part", part(name, 1, 2), "")))
				if n := style.Width(text); n > w-1 {
					t.Errorf("%q at %d: %d columns: %q", name, w, n, text)
				}
				if strings.ContainsAny(text, "\x1b\x07\r\n") {
					t.Errorf("%q at %d: a raw control: %q", name, w, text)
				}
				if strings.HasPrefix(text, "́") || strings.Contains(text, "…́") || strings.Contains(text, "...́") {
					t.Errorf("%q at %d: a combining mark cut from its base: %q", name, w, text)
				}
			}
		}
	}
}
