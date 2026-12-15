package output

import (
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/style"
)

// wideList is a list as `cld ls` returns it: an ID, short codes and numbers, a date, and long
// URLs and tags.
func wideList() Result {
	rec := func(id, format string, bytes int, url, tags string) Record {
		return NewRecord("public_id",
			Field{Name: "public_id", Value: id},
			Field{Name: "format", Value: format},
			Field{Name: "bytes", Value: bytes},
			Field{Name: "large", Value: bytes > 1000},
			Field{Name: "created_at", Value: "2026-11-19T10:00:00Z"},
			Field{Name: "secure_url", Value: url},
			Field{Name: "tags", Value: tags},
		)
	}
	return List(
		rec("products/summer/hero-banner-2026", "jpg", 123456,
			"https://res.cloudinary.com/demo/image/upload/v1731000000/products/summer/hero-banner-2026.jpg", "summer,hero,banner"),
		rec("sample", "png", 42, "https://res.cloudinary.com/demo/image/upload/v1/sample.png", ""),
		rec("docs/japanese-file-name", "webp", 7, "https://res.cloudinary.com/demo/image/upload/v1/docs/x.webp", "a,b,c,d,e,f,g,h,i,j,k,l"),
	)
}

var fitProfiles = map[string]style.Profile{
	"none":      style.Plain,
	"256":       {Mode: style.Color256, Unicode: true},
	"truecolor": {Mode: style.TrueColor, Unicode: true},
	"ascii":     {Mode: style.Color256},
}

// minFit is the narrowest the rules let wideList's table get: the ID column and the headers
// whole, every other column at its widest cell of 12 columns or fewer (or a number), and at
// least 8.
func minFit(t *testing.T, res Result) int {
	t.Helper()
	grid, err := tableGrid(res.Records)
	if err != nil {
		t.Fatal(err)
	}
	total := 2 * (len(grid[0]) - 1)
	for c := range grid[0] {
		w := 8
		for r, row := range grid {
			n := utf8.RuneCountInString(row[c])
			if r == 0 || c == 0 || n <= 12 || row[c] == "true" || row[c] == "false" || isNumber(row[c]) {
				w = max(w, n)
			}
		}
		total += w
	}
	return total
}

func isNumber(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

// TestTableForTerminal covers widths (40, 80, 120, unreadable) and profiles (none, 256,
// truecolor, ASCII): off a terminal the bytes are Table's; on one the header is bold, no line
// is wider than the width when the rules allow, the ID column is whole, cut is reported exactly
// when a cell was shortened, and with the escapes removed and nothing cut the bytes are Table's.
func TestTableForTerminal(t *testing.T) {
	t.Parallel()
	res := wideList()
	plain, _, err := Table(res)
	if err != nil {
		t.Fatal(err)
	}
	floor := minFit(t, res)
	for name, p := range fitProfiles {
		for _, w := range []int{40, 80, 120, 0} {
			where := name + " width " + strconv.Itoa(w)
			data, notice, cut, err := TableForTerminal(res, TerminalTable{Profile: p, Width: w})
			if err != nil || notice != "" {
				t.Fatalf("%s: err %v notice %q", where, err, notice)
			}
			if !p.Enabled() {
				if string(data) != string(plain) || cut {
					t.Errorf("%s: off a terminal the table changed:\n%s", where, data)
				}
				continue
			}
			text := style.Strip(string(data))
			lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
			if !strings.HasPrefix(string(data), "\x1b[1m"+lines[0]+"\x1b[0m\n") {
				t.Errorf("%s: header not bold: %q", where, data)
			}
			if strings.Count(string(data), "\x1b[") != 2 {
				t.Errorf("%s: more than the header is styled: %q", where, data)
			}
			widest := 0
			for _, l := range lines {
				widest = max(widest, utf8.RuneCountInString(l))
			}
			if w > 0 && floor <= w && widest > w {
				t.Errorf("%s: a line of %d columns:\n%s", where, widest, text)
			}
			for _, rec := range res.Records {
				if !strings.Contains(text, "\n"+rec.ID()+" ") {
					t.Errorf("%s: the ID %q is not whole:\n%s", where, rec.ID(), text)
				}
			}
			for _, keep := range []string{"123456", "true", "false", "webp"} {
				if !strings.Contains(text, keep) {
					t.Errorf("%s: %q was cut:\n%s", where, keep, text)
				}
			}
			mark := "…"
			if !p.Unicode {
				mark = "..."
			}
			if cut != strings.Contains(text, mark) {
				t.Errorf("%s: cut %v, but the mark %q present %v:\n%s", where, cut, mark, !cut, text)
			}
			// Cut only when the table is too wide and the cuts make it fit.
			if wantCut := w > 0 && utf8.RuneCountInString(strings.SplitN(string(plain), "\n", 2)[0]) > w && floor <= w; cut != wantCut {
				t.Errorf("%s: cut %v, want %v", where, cut, wantCut)
			}
			if !cut && text != string(plain) {
				t.Errorf("%s: nothing cut, but the text differs:\n%s\nwant\n%s", where, text, plain)
			}
		}
	}
}

// TestTableForTerminalLimits: a column is never cut below 8 columns and short cells are never
// cut; a table that fits only at those limits is cut to them, and one that cannot fit even
// then is not cut at all (the terminal wraps it).
func TestTableForTerminalLimits(t *testing.T) {
	t.Parallel()
	p := style.Profile{Mode: style.Color256, Unicode: true}
	res := List(NewRecord("id",
		Field{Name: "id", Value: "an-id-that-is-long-and-never-cut"},
		Field{Name: "a", Value: "abcdefghijklmnopqrstuvwxyz"},
		Field{Name: "b", Value: "twelve-chars"},
	))
	plain, _, _ := Table(res)
	data, _, cut, err := TableForTerminal(res, TerminalTable{Profile: p, Width: 56})
	if err != nil || !cut {
		t.Fatalf("err %v cut %v", err, cut)
	}
	want := "ID                                A         B\n" +
		"an-id-that-is-long-and-never-cut  abcdefg…  twelve-chars\n"
	if got := style.Strip(string(data)); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	for _, w := range []int{20, 55} {
		data, _, cut, err := TableForTerminal(res, TerminalTable{Profile: p, Width: w})
		if err != nil || cut || style.Strip(string(data)) != string(plain) {
			t.Errorf("width %d: cut %v err %v:\n%s", w, cut, err, data)
		}
	}
}

// TestTableForTerminalWrapsUncut: the shape of `cld upload` at 100 columns: a header row wider
// than the terminal and one long value column. Cutting the value cannot make the table fit,
// so nothing is cut: the full values, the bold header, no cut reported.
func TestTableForTerminalWrapsUncut(t *testing.T) {
	t.Parallel()
	p := style.Profile{Mode: style.Color256, Unicode: true}
	rec := func(id, file string) Record {
		return NewRecord("public_id",
			Field{Name: "public_id", Value: id},
			Field{Name: "resource_type", Value: "image"},
			Field{Name: "type", Value: "upload"},
			Field{Name: "format", Value: "jpg"},
			Field{Name: "bytes", Value: 22},
			Field{Name: "width", Value: 32},
			Field{Name: "height", Value: 32},
			Field{Name: "created_at", Value: ""},
			Field{Name: "asset_folder", Value: "shots"},
			Field{Name: "secure_url", Value: ""},
			Field{Name: "existing", Value: false},
			Field{Name: "file", Value: file},
		)
	}
	res := List(rec("shots/photo-0", "/tmp/shots-1bagr7_c/photo-0.jpg"), rec("shots/photo-1", "/tmp/shots-1bagr7_c/photo-1.jpg"))
	plain, _, _ := Table(res)
	header, _, _ := strings.Cut(string(plain), "\n")
	if utf8.RuneCountInString(header) <= 100 {
		t.Fatalf("the header is not wider than the terminal: %q", header)
	}
	data, _, cut, err := TableForTerminal(res, TerminalTable{Profile: p, Width: 100})
	if err != nil || cut {
		t.Fatalf("err %v cut %v", err, cut)
	}
	if want := "\x1b[1m" + header + "\x1b[0m\n" + strings.SplitN(string(plain), "\n", 2)[1]; string(data) != want {
		t.Errorf("got\n%q\nwant\n%q", data, want)
	}
}

// TestTableForTerminalObject: a record's `name:` is bold, its values are never cut, and with the
// escapes removed it is Table's; raw and text results are Table's on a terminal too.
func TestTableForTerminalObject(t *testing.T) {
	t.Parallel()
	p := style.Profile{Mode: style.TrueColor, Unicode: true}
	long := strings.Repeat("x", 300)
	res := Object(NewRecord("id", Field{Name: "id", Value: "a1"}, Field{Name: "url", Value: long}))
	data, _, cut, err := TableForTerminal(res, TerminalTable{Profile: p, Width: 40})
	if err != nil || cut {
		t.Fatalf("err %v cut %v", err, cut)
	}
	if want := "\x1b[1mid:\x1b[0m a1\n\x1b[1murl:\x1b[0m " + long + "\n"; string(data) != want {
		t.Errorf("got %q\nwant %q", data, want)
	}
	for _, r := range []Result{RawJSON([]byte(`{"a":1}`), "", ""), {Kind: KindList, Text: []byte("text\n")}, List()} {
		want, wantNotice, _ := Table(r)
		got, notice, cut, err := TableForTerminal(r, TerminalTable{Profile: p, Width: 10})
		if string(got) != string(want) || notice != wantNotice || cut || err != nil {
			t.Errorf("%v: got %q %q %v %v, want %q", r.Kind, got, notice, cut, err, want)
		}
	}
}

// TestTableForTerminalHeadersWhole: a header is never cut: a long header holds its column's
// width while other values are cut to fit; a table whose only long cells are headers, or that
// cannot fit once they are kept, is not cut at all, and the terminal wraps it.
func TestTableForTerminalHeadersWhole(t *testing.T) {
	t.Parallel()
	p := style.Profile{Mode: style.Color256, Unicode: true}
	res := List(NewRecord("id",
		Field{Name: "id", Value: "one"},
		Field{Name: "resource_type_of_the_asset", Value: "image"},
		Field{Name: "note", Value: "a note long enough to be cut down"},
	))
	if _, _, cut, _ := TableForTerminal(res, TerminalTable{Profile: p, Width: 30}); cut {
		t.Error("cut a table that cannot fit")
	}
	data, _, cut, err := TableForTerminal(res, TerminalTable{Profile: p, Width: 41})
	if err != nil || !cut {
		t.Fatalf("err %v cut %v", err, cut)
	}
	want := "ID   RESOURCE_TYPE_OF_THE_ASSET  NOTE\n" +
		"one  image                       a note …\n"
	if got := style.Strip(string(data)); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	res = List(NewRecord("id", Field{Name: "id", Value: "one"}, Field{Name: "resource_type_of_the_asset", Value: "image"}))
	if _, _, cut, _ := TableForTerminal(res, TerminalTable{Profile: p, Width: 20}); cut {
		t.Error("a header was cut")
	}
}

// TestTableForTerminalWide: columns are measured and aligned in display columns: CJK cells
// count two per character and line up, a table of them is cut only when it then really fits,
// and a combining sequence is measured as one column and never split.
func TestTableForTerminalWide(t *testing.T) {
	t.Parallel()
	p := style.Profile{Mode: style.Color256, Unicode: true}
	const jp = "日本語のファイル名" // 18 columns
	res := List(NewRecord("id", Field{Name: "id", Value: "a"}, Field{Name: "name", Value: jp}, Field{Name: "note", Value: "x"}))
	data, _, cut, _ := TableForTerminal(res, TerminalTable{Profile: p, Width: 80})
	want := "ID  NAME                NOTE\n" +
		"a   " + jp + "  x\n"
	if got := style.Strip(string(data)); got != want || cut {
		t.Errorf("aligned:\n%q\nwant\n%q", got, want)
	}

	res = List(NewRecord("id", Field{Name: "id", Value: "a"}, Field{Name: "name", Value: jp + jp}, Field{Name: "note", Value: "x"}))
	data, _, cut, _ = TableForTerminal(res, TerminalTable{Profile: p, Width: 30})
	want = "ID  NAME                 NOTE\n" +
		"a   " + jp + "…  x\n"
	if got := style.Strip(string(data)); got != want || !cut {
		t.Errorf("cut:\n%q\nwant\n%q", got, want)
	}
	for _, line := range strings.Split(strings.TrimSuffix(style.Strip(string(data)), "\n"), "\n") {
		if style.Width(line) > 30 {
			t.Errorf("a line of %d columns: %q", style.Width(line), line)
		}
	}
	// At its narrowest (NAME cut to 8) the table is 2+2+8+2+4 = 18 columns: at 17 nothing is cut.
	if _, _, cut, _ := TableForTerminal(res, TerminalTable{Profile: p, Width: 17}); cut {
		t.Error("cut a CJK table that cannot fit")
	}

	accent := strings.Repeat("e\u0301", 20) // 20 columns, 40 runes
	res = List(NewRecord("id", Field{Name: "id", Value: "a"}, Field{Name: "word", Value: accent}))
	if data, _, cut, _ = TableForTerminal(res, TerminalTable{Profile: p, Width: 40}); cut {
		t.Errorf("a combining sequence of 20 columns was cut at 40: %q", data)
	}
	data, _, cut, _ = TableForTerminal(res, TerminalTable{Profile: p, Width: 14})
	want = "ID  WORD\n" + "a   " + strings.Repeat("e\u0301", 9) + "…\n"
	if got := style.Strip(string(data)); got != want || !cut {
		t.Errorf("combining cut:\n%q\nwant\n%q", got, want)
	}
}

// TestTableControls: control characters in values and names reach no terminal raw, on or off a
// terminal: written out as text before measuring and cutting, so a cut never leaves half an
// escape sequence. The cases: a public_id that clears the screen, one that sets the
// window title.
func TestTableControls(t *testing.T) {
	t.Parallel()
	res := List(
		NewRecord("public_id", Field{Name: "public_id", Value: "x\x1b[2J"}, Field{Name: "note\x07", Value: "\x1b]0;title\x07 and a long tail to be cut off here"}),
		NewRecord("public_id", Field{Name: "public_id", Value: "c1\u009b31m"}, Field{Name: "note\x07", Value: "bad\xffbyte"}),
	)
	plain, _, err := Table(res)
	if err != nil {
		t.Fatal(err)
	}
	want := `PUBLIC_ID    NOTE\x07` + "\n" +
		`x\x1b[2J     \x1b]0;title\x07 and a long tail to be cut off here` + "\n" +
		`c1\u009b31m  bad\xffbyte` + "\n"
	if string(plain) != want {
		t.Errorf("off a terminal:\n%s\nwant\n%s", plain, want)
	}
	for _, w := range []int{0, 40} {
		data, _, _, err := TableForTerminal(res, TerminalTable{Profile: style.Profile{Mode: style.TrueColor, Unicode: true}, Width: w})
		if err != nil {
			t.Fatal(err)
		}
		text := style.Strip(string(data))
		if strings.ContainsAny(text, "\x1b\x07\u009b") || strings.Contains(text, "\xff") {
			t.Errorf("width %d: a raw control reached the table: %q", w, data)
		}
		if w == 40 && !strings.Contains(text, `\x1b]0;title\x07 and a lon…`) {
			t.Errorf("width %d: not cut after writing out: %q", w, text)
		}
	}
	obj, _, _ := Table(Object(NewRecord("", Field{Name: "k\x1b", Value: "v\x1b[31m"})))
	if string(obj) != `k\x1b: v\x1b[31m`+"\n" {
		t.Errorf("object: %q", obj)
	}
}
