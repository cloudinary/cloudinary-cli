package style

import (
	"strings"
	"testing"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

// TestDetectGates: a stream is styled only when it is a terminal, NO_COLOR is empty, TERM is
// not dumb and CI is neither true nor 1; each condition alone turns styling off.
func TestDetectGates(t *testing.T) {
	t.Parallel()
	base := map[string]string{"LANG": "en_US.UTF-8"}
	if p := Detect(Facts{Terminal: true, Getenv: env(base), GOOS: "linux"}); p != (Profile{Mode: Color256, Unicode: true}) {
		t.Fatalf("a UTF-8 terminal: %+v", p)
	}
	for _, tt := range []struct {
		name string
		set  map[string]string
		term bool
		want Profile
	}{
		{"not a terminal", nil, false, Plain},
		{"NO_COLOR", map[string]string{"NO_COLOR": "1"}, true, Profile{Unicode: true}},
		{"NO_COLOR any value", map[string]string{"NO_COLOR": "0"}, true, Profile{Unicode: true}},
		{"empty NO_COLOR", map[string]string{"NO_COLOR": ""}, true, Profile{Mode: Color256, Unicode: true}},
		{"TERM=dumb", map[string]string{"TERM": "dumb"}, true, Profile{Unicode: true}},
		{"CI=true", map[string]string{"CI": "true"}, true, Profile{Unicode: true}},
		{"CI=1", map[string]string{"CI": "1"}, true, Profile{Unicode: true}},
		{"CI=false", map[string]string{"CI": "false"}, true, Profile{Mode: Color256, Unicode: true}},
		{"truecolor", map[string]string{"COLORTERM": "truecolor"}, true, Profile{Mode: TrueColor, Unicode: true}},
		{"24bit", map[string]string{"COLORTERM": "24BIT"}, true, Profile{Mode: TrueColor, Unicode: true}},
		{"truecolor off a terminal", map[string]string{"COLORTERM": "truecolor"}, false, Plain},
		{"LC_ALL wins", map[string]string{"LC_ALL": "C"}, true, Profile{Mode: Color256}},
		{"utf8 in LC_CTYPE", map[string]string{"LANG": "", "LC_CTYPE": "C.utf8"}, true, Profile{Mode: Color256, Unicode: true}},
	} {
		e := map[string]string{}
		for k, v := range base {
			e[k] = v
		}
		for k, v := range tt.set {
			e[k] = v
		}
		if got := Detect(Facts{Terminal: tt.term, Getenv: env(e), GOOS: "darwin"}); got != tt.want {
			t.Errorf("%s: %+v, want %+v", tt.name, got, tt.want)
		}
	}
	if got := Detect(Facts{Terminal: true}); got != (Profile{Mode: Color256}) {
		t.Errorf("no environment: %+v", got)
	}
}

// TestDetectWindows: on Windows only Windows Terminal, with escape sequences turned on for
// the stream, is styled or draws Unicode; the probe runs only for such a terminal.
func TestDetectWindows(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		env   map[string]string
		term  bool
		vt    func() bool
		calls int
		want  Profile
	}{
		{"console", map[string]string{"COLORTERM": "truecolor", "LANG": "en_US.UTF-8"}, true, func() bool { return true }, 0, Plain},
		{"Windows Terminal", map[string]string{"WT_SESSION": "x", "COLORTERM": "truecolor"}, true, func() bool { return true }, 1,
			Profile{Mode: TrueColor, Unicode: true}},
		// Styling off: decided before the probe, so the console's mode is never changed.
		{"Windows Terminal, NO_COLOR", map[string]string{"WT_SESSION": "x", "NO_COLOR": "1"}, true, func() bool { return true }, 0,
			Profile{Unicode: true}},
		{"Windows Terminal, CI", map[string]string{"WT_SESSION": "x", "CI": "true"}, true, func() bool { return true }, 0,
			Profile{Unicode: true}},
		{"Windows Terminal, TERM=dumb", map[string]string{"WT_SESSION": "x", "TERM": "dumb"}, true, func() bool { return true }, 0,
			Profile{Unicode: true}},
		{"VT refused", map[string]string{"WT_SESSION": "x"}, true, func() bool { return false }, 1, Plain},
		{"no probe", map[string]string{"WT_SESSION": "x"}, true, nil, 0, Plain},
		{"not a terminal", map[string]string{"WT_SESSION": "x"}, false, func() bool { return true }, 0, Plain},
	} {
		calls := 0
		var vt func() bool
		if tt.vt != nil {
			vt = func() bool { calls++; return tt.vt() }
		}
		got := Detect(Facts{Terminal: tt.term, Getenv: env(tt.env), GOOS: "windows", EnableVT: vt})
		if got != tt.want || calls != tt.calls {
			t.Errorf("%s: %+v with %d probes, want %+v with %d", tt.name, got, calls, tt.want, tt.calls)
		}
	}
}

// TestPaint: styled runs end with a reset, line by line; nothing is styled with None; Strip
// gives the text back.
func TestPaint(t *testing.T) {
	t.Parallel()
	tc := Profile{Mode: TrueColor}
	for _, tt := range []struct {
		got, want string
	}{
		{tc.Bold("x"), "\x1b[1mx\x1b[0m"},
		{tc.Faint("x"), "\x1b[2mx\x1b[0m"},
		{tc.Color("x", Accent), "\x1b[38;2;63;95;255mx\x1b[0m"},
		{Profile{Mode: Color256}.Color("x", Accent), "\x1b[38;5;63mx\x1b[0m"},
		{tc.Paint("x", Bold, tc.Fg(Error)), "\x1b[1;38;2;229;72;77mx\x1b[0m"},
		{tc.Paint("a\n\nb\n", Bold), "\x1b[1ma\x1b[0m\n\n\x1b[1mb\x1b[0m\n"},
		{tc.Paint("x"), "x"},
		{tc.Paint("", Bold), ""},
		{tc.Paint("x", "", Profile{}.Fg(Error)), "x"},
	} {
		if tt.got != tt.want {
			t.Errorf("got %q, want %q", tt.got, tt.want)
		}
	}
	for _, p := range []Profile{Plain, {Unicode: true}} {
		for _, s := range []string{"x", "a\nb", ""} {
			if p.Bold(s) != s || p.Faint(s) != s || p.Color(s, Warning) != s || p.Paint(s, Bold, p.Fg(Success)) != s {
				t.Errorf("%+v styles %q", p, s)
			}
		}
		if p.Fg(Accent) != "" || p.Enabled() {
			t.Errorf("%+v is enabled", p)
		}
	}
	for _, s := range []string{"plain", "a\nb\n", "\x1b[31m", "x\x1b[", "\x1b[1;2;3"} {
		for _, p := range []Profile{{Mode: TrueColor}, {Mode: Color256}} {
			if got := Strip(p.Paint(s, Bold, Faint, p.Fg(Warning))); got != s && !strings.Contains(s, "\x1b[") {
				t.Errorf("Strip(Paint(%q)) = %q", s, got)
			}
		}
	}
	if got := Strip("a\x1b[1mb\x1b[0mc\x1b[12;3xd"); got != "abc\x1b[12;3xd" {
		t.Errorf("Strip keeps only non-SGR escapes: %q", got)
	}
}

// TestNearest256 checks the palette's 256-colour indices against the xterm table, worked out
// by hand: the nearest cube colour of each channel, and no grey nearer. None is one of the 16
// colours themes redefine.
func TestNearest256(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		c    Color
		want int
	}{
		{Logo, 69},     // #6F8BFF -> #5F87FF
		{Accent, 63},   // #3F5FFF -> #5F5FFF
		{Error, 167},   // #E5484D -> #D75F5F
		{Warning, 172}, // #D9822B -> #D78700
		{Success, 35},  // #2E9E6B -> #00AF5F
		{Color{0, 0, 0}, 16},
		{Color{255, 255, 255}, 231},
		{Color{128, 128, 128}, 244}, // grey ramp: 8+10*12 = 128
	} {
		if got := Nearest256(tt.c); got != tt.want {
			t.Errorf("Nearest256(%v) = %d, want %d", tt.c, got, tt.want)
		}
	}
	if got := (Profile{Mode: Color256}).Fg(Logo); got != "38;5;69" {
		t.Errorf("256-colour logo = %q", got)
	}
}
