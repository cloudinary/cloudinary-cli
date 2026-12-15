package shellword

import "testing"

// Unix: exactly the POSIX quoting cld always used; never refused.
func TestQuotePOSIX(t *testing.T) {
	t.Parallel()
	for _, goos := range []string{"linux", "darwin", "freebsd"} {
		for in, want := range map[string]string{
			"":              "''",
			"sample":        "sample",
			"a-b_c.d/e:f":   "a-b_c.d/e:f",
			"a,b=c+d@e%f":   "a,b=c+d@e%f",
			"a b":           "'a b'",
			"a';calc;'":     `'a'\'';calc;'\'''`,
			"a & calc":      "'a & calc'",
			"%PATH%":        "%PATH%",
			"$(x)":          "'$(x)'",
			"a`b":           "'a`b'",
			"!x!":           "'!x!'",
			`a"b`:           `'a"b'`,
			"a\nb":          "'a\nb'",
			"@x":            "@x",
			"-x":            "-x",
			"données":       "'données'",
			`C:\Users\me\x`: `'C:\Users\me\x'`,
		} {
			if got, ok := Quote(goos, in); got != want || !ok {
				t.Errorf("%s %q: %q %v, want %q", goos, in, got, ok, want)
			}
		}
		if got, ok := QuoteAlways(goos, "abc"); got != "'abc'" || !ok {
			t.Errorf("%s always: %q %v", goos, got, ok)
		}
	}
}

// Windows: bare only for ASCII letters, digits and -_./: (not -a.b); single quotes
// when nothing in the value means anything to cmd, splits there, or ends a single-quoted
// string; refused otherwise.
func TestQuoteWindows(t *testing.T) {
	t.Parallel()
	bare := []string{"sample", "a-b_c.d/e:f", "products/shoes/boot-1", "C:/x/y", "123", "x-y", "-x", "--type", "--next-cursor"}
	quoted := []string{"a,b", "@x", "x@y", "a=b", "a+b", "$(x)", "$env:PATH", "${x}", "données", "日本語", "a~b",
		`C:\Users\me\x`, `C:\Users\RUNNER~1\c.jpg`, "a#b", "a;b", "(x)", "a*b?", "{x}", "[x]", "max_results=5",
		"public_id,tags", "-a.b", "-x:y", "--to=a.b"}
	refused := []string{"", "a';calc;'", "it's", "a & calc", "a|b", "a<b", "a>b", "a^b", "%PATH%", "50%", "!x!", `a"b`,
		"a`b", "a\nb", "a\rb", "a\tb", "a\x00b", "a\u2028b", "a\u2019b", "a\u2018b", "a\u201ab", "a\u201bb", `C:\x\`,
		"a\xffb", "a b", "my file", `C:\Users\RUNNER~1\a b\c.jpg`, "a\u00a0b", "a\u3000b", "x --to C:/Users/Public/y.cmd --tag z",
		"a\u202eb", "a\u200bb", "a\ufeffb", "\x1b[2J"}
	for _, s := range bare {
		if got, ok := Quote("windows", s); got != s || !ok {
			t.Errorf("bare %q: %q %v", s, got, ok)
		}
	}
	for _, s := range quoted {
		if got, ok := Quote("windows", s); got != "'"+s+"'" || !ok {
			t.Errorf("quoted %q: %q %v", s, got, ok)
		}
	}
	for _, s := range refused {
		if got, ok := Quote("windows", s); got != "" || ok {
			t.Errorf("refused %q: %q %v", s, got, ok)
		}
		if got, ok := QuoteAlways("windows", s); got != "" || ok {
			t.Errorf("always, refused %q: %q %v", s, got, ok)
		}
	}
	if got, ok := QuoteAlways("windows", "abc"); got != "'abc'" || !ok {
		t.Errorf("always: %q %v", got, ok)
	}
}

func TestLine(t *testing.T) {
	t.Parallel()
	if got, ok := Line("windows", "cld", "get", "a,b", "--type", "upload"); got != "cld get 'a,b' --type upload" || !ok {
		t.Errorf("%q %v", got, ok)
	}
	if got, ok := Line("windows", "cld", "get", "a & calc"); got != "" || ok {
		t.Errorf("refused: %q %v", got, ok)
	}
	if got, ok := Line("linux", "cld", "get", "a & calc"); got != "cld get 'a & calc'" || !ok {
		t.Errorf("linux: %q %v", got, ok)
	}
}
