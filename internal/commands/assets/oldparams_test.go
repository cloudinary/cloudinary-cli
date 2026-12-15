package assets

import (
	"errors"
	"slices"
	"testing"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

func TestSplitOldPair(t *testing.T) {
	for _, tc := range []struct {
		in, k, v string
		ok       bool
	}{
		{JoinOldPair("tags", "a,b"), "tags", "a,b", true},
		{JoinOldPair("context", "alt=a b"), "context", "alt=a b", true},
		{JoinOldPair("k", ""), "k", "", true},
		{JoinOldPair("k", "x\x1fy"), "k", "x\x1fy", true},
		{"tags=a", "", "", false},
		{JoinOldPair("", "v"), "", "", false},
	} {
		k, v, ok := SplitOldPair(tc.in)
		if k != tc.k || v != tc.v || ok != tc.ok {
			t.Errorf("SplitOldPair(%q) = %q, %q, %v", tc.in, k, v, ok)
		}
	}
}

func TestOldPairsFlag(t *testing.T) {
	var raw OldPairs
	fs := pflag.NewFlagSet("t", pflag.ContinueOnError)
	fs.VarP(&raw, "optional_parameter", "o", "Pass an optional parameter")
	err := fs.Parse([]string{"-o", JoinOldPair("tags", "a"), "--optional_parameter", JoinOldPair("tags", "b"), "-o", JoinOldPair("x", "1")})
	if err != nil {
		t.Fatal(err)
	}
	if want := [][2]string{{"tags", "a"}, {"tags", "b"}, {"x", "1"}}; !slices.Equal([][2]string(raw), want) {
		t.Fatalf("pairs = %v", raw)
	}
	if raw.String() != "tags=a,tags=b,x=1" {
		t.Fatalf("String = %q", raw.String())
	}
	if err := fs.Parse([]string{"-o", "nosep"}); err == nil {
		t.Fatal("a token without the separator was accepted")
	}
	var empty OldPairs
	if empty.String() != "" || empty.Type() == "" {
		t.Fatal("empty value")
	}
}

func TestCheckOldPair(t *testing.T) {
	for _, c := range []struct {
		flag, key, value string
		bad              string
	}{
		{"-o", "tags", "a,b", ""},
		{"-o", "tags", "--dry-run", "--dry-run"},
		{"-o", "--dry-run", "tags", "--dry-run"},
		{"-O", "x", "--yes", "--yes"},
		{"-o", "x", "--no-input", "--no-input"},
		{"-o", "x", "--non-interactive", "--non-interactive"},
		{"-o", "x", "--force", "--force"},
		{"-o", "-F", "x", "-F"},
		{"-o", "x", "--keep-unique", "--keep-unique"},
		{"-o", "x", "-K", "-K"},
		{"-o", "--push", "x", "--push"},
		{"-o", "x", "--pull", "--pull"},
		{"-o", "x", "--json", "--json"},
		{"-o", "x", "--quiet", "--quiet"},
		{"-o", "x", "--help", "--help"},
		// A flag of cld with "=" and a value is that flag too: taken as a value, the run would
		// be real.
		{"-o", "x", "--dry-run=true", "--dry-run=true"},
		{"-o", "--yes=true", "x", "--yes=true"},
		{"-O", "x", "--force=false", "--force=false"},
		{"-o", "x", "--json=", "--json="},
		{"-o", "x", "-F=true", "-F=true"},
		{"-o", "x", "--dry-runs", ""},
		{"-o", "x", "a=--dry-run", ""},
		{"-o", "x", "--fields=x", ""}, // not a safety or mode flag
		{"-o", "x", "-fm", ""},
		{"-o", "x", "-q", ""},
	} {
		err := CheckOldPair(c.flag, c.key, c.value)
		if c.bad == "" {
			if err != nil {
				t.Errorf("%v: %v", c, err)
			}
			continue
		}
		var e *clierr.Error
		msg := c.flag + " takes a KEY and a VALUE, and " + c.bad + " is a flag of cld."
		fix := "Put " + c.bad + " before " + c.flag + ", or give " + c.flag + " both its values: " + c.flag + " KEY VALUE."
		if !errors.As(err, &e) || e.Code != clierr.Usage || e.Message != msg || e.Fix != fix {
			t.Errorf("%v: %v", c, err)
		}
	}
	// extra adds the command's own flags, alone or with "=".
	for _, v := range []string{"--no-check", "--no-check=true", "--set-default"} {
		if CheckOldPair("-n", "prod", v, "--no-check", "--set-default") == nil {
			t.Errorf("-n prod %s was not refused", v)
		}
	}
	if err := CheckOldPair("-o", "x", "--no-check"); err != nil {
		t.Errorf("-o x --no-check without extra: %v", err)
	}
	if CheckOldPairs(OldPairs{{"tags", "a"}}, OldPairs{{"x", "--json"}}) == nil {
		t.Error("CheckOldPairs missed -O")
	}
	if got := PublicIDOption(OldPairs{{"tags", "a"}}, OldPairs{{"public_id", "x"}}); got != "-O" {
		t.Errorf("PublicIDOption = %q", got)
	}
}

func TestDeclareSignedURL(t *testing.T) {
	var got []string
	DeclareSignedURL(func(s string) { got = append(got, s) },
		"https://api.cloudinary.com/v1_1/demo/image/download?timestamp=1&public_id=a&signature=abcdef0123456789&api_key=1")
	if len(got) != 2 || got[1] != "abcdef0123456789" {
		t.Errorf("declared %q", got)
	}
	got = nil
	DeclareSignedURL(func(s string) { got = append(got, s) }, "https://res.cloudinary.com/demo/image/authenticated/s--AbCdEfGh--/v1/a.jpg?__cld_token__=exp=1~hmac=ff")
	if len(got) != 3 || got[1] != "exp=1~hmac=ff" || got[2] != "s--AbCdEfGh--" {
		t.Errorf("declared %q", got)
	}
	DeclareSignedURL(nil, "https://x") // no panic
}

func TestOptionFlag(t *testing.T) {
	raw := OldPairs{{"tags", "a"}, {"folder", "x"}}
	parsed := OldPairs{{"folder", "y"}, {"overwrite", "true"}}
	for key, want := range map[string]string{"folder": "-o", "overwrite": "-O", "tags": "-o", "public_id": ""} {
		if got := OptionFlag(raw, parsed, key); got != want {
			t.Errorf("%s: %q, want %q", key, got, want)
		}
	}
}
