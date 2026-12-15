package config

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

func mustDoc(t *testing.T, s string) *Doc {
	t.Helper()
	d, err := parseDoc("p", []byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestDocGetNamesDefault(t *testing.T) {
	t.Parallel()
	d := mustDoc(t, `{"b": "B", "__default__": "b", "__meta__": "m", "n": 5, "a": "A"}`)
	if got := d.Names(); !slices.Equal(got, []string{"b", "n", "a"}) {
		t.Errorf("Names = %q", got)
	}
	if d.Default() != "b" {
		t.Errorf("Default = %q", d.Default())
	}
	if m, ok := d.Get("a"); !ok || !m.IsString || m.Str != "A" || string(m.Raw) != `"A"` {
		t.Errorf("Get(a) = %+v %v", m, ok)
	}
	if m, ok := d.Get("n"); !ok || m.IsString || string(m.Raw) != "5" {
		t.Errorf("Get(n) = %+v %v", m, ok)
	}
	if _, ok := d.Get("zz"); ok {
		t.Error("Get(zz) found")
	}
	for _, in := range []string{
		`{"a": "A", "__default__": "zz"}`,        // names nothing
		`{"a": "A", "__default__": 1}`,           // not a string
		`{"__m__": "x", "__default__": "__m__"}`, // a reserved key is not a configuration
		`{"a": "A", "__default__": "__default__"}`,
		`{"a": "A"}`,
	} {
		if def := mustDoc(t, in).Default(); def != "" {
			t.Errorf("%s: Default = %q", in, def)
		}
	}
	// A non-string entry may be the default: it is a configuration, unusable but listed.
	if def := mustDoc(t, `{"n": 1, "__default__": "n"}`).Default(); def != "n" {
		t.Errorf("Default = %q", def)
	}
}

func TestDocEdits(t *testing.T) {
	t.Parallel()
	d := mustDoc(t, `{"a": "A", "__default__": "a", "b": "B"}`)
	if d.Set("a", "A2") != true || d.Set("c", "C") != false {
		t.Error("Set replaced flags")
	}
	want := "{\n  \"a\": \"A2\",\n  \"__default__\": \"a\",\n  \"b\": \"B\",\n  \"c\": \"C\"\n}"
	if got := string(d.Bytes()); got != want {
		t.Errorf("after Set:\n%s", got)
	}
	d.SetDefault("c")
	if d.Default() != "c" || string(d.Bytes()) != "{\n  \"a\": \"A2\",\n  \"__default__\": \"c\",\n  \"b\": \"B\",\n  \"c\": \"C\"\n}" {
		t.Errorf("after SetDefault:\n%s", d.Bytes())
	}
	if !d.Remove("a") || d.Remove("a") {
		t.Error("Remove flags")
	}
	if !d.ClearDefault() || d.ClearDefault() {
		t.Error("ClearDefault flags")
	}
	if got := string(d.Bytes()); got != "{\n  \"b\": \"B\",\n  \"c\": \"C\"\n}" {
		t.Errorf("after Remove and ClearDefault:\n%s", got)
	}
	d.SetDefault("b") // none stored: appended
	if got := string(d.Bytes()); got != "{\n  \"b\": \"B\",\n  \"c\": \"C\",\n  \"__default__\": \"b\"\n}" {
		t.Errorf("after SetDefault:\n%s", got)
	}
	// Removing a member keeps the index right for the ones after it.
	d.Remove("b")
	if m, ok := d.Get("c"); !ok || m.Str != "C" || d.Default() != "" {
		t.Errorf("Get(c) after Remove = %+v %v, default %q", m, ok, d.Default())
	}
	// Keys that differ only by escaping are one key, as in Python.
	e := mustDoc(t, `{"a": "1"}`)
	if e.Set("a", "2") != true || len(e.Members()) != 1 {
		t.Errorf("escaped key not matched: %s", e.Bytes())
	}
}

// A dangling default is left alone by writes that do not change the default, unlike the old
// CLI, which drops it on every write.
func TestDocDanglingDefaultKept(t *testing.T) {
	t.Parallel()
	d := mustDoc(t, `{"__default__": "gone", "a": "A"}`)
	if d.SaveConfig("b", "B", false, false) != DefaultNo {
		t.Error("SaveConfig result")
	}
	if got := string(d.Bytes()); got != "{\n  \"__default__\": \"gone\",\n  \"a\": \"A\",\n  \"b\": \"B\"\n}" {
		t.Errorf("bytes:\n%s", got)
	}
	if !d.RemoveConfig("a", false) {
		t.Error("RemoveConfig")
	}
	if got := string(d.Bytes()); got != "{\n  \"__default__\": \"gone\",\n  \"b\": \"B\"\n}" {
		t.Errorf("bytes:\n%s", got)
	}
}

func TestDocSaveAndRemoveRules(t *testing.T) {
	t.Parallel()
	d := mustDoc(t, ``)
	if d.SaveConfig("a", "A", false, false) != DefaultMade || d.Default() != "a" {
		t.Error("first save is not the default")
	}
	if d.SaveConfig("a", "A2", false, false) != DefaultAlready {
		t.Error("save of the default")
	}
	if d.SaveConfig("b", "B", false, false) != DefaultNo || d.Default() != "a" {
		t.Error("second save")
	}
	if d.SaveConfig("b", "B", true, true) != DefaultMade || d.Default() != "b" {
		t.Error("save with set default")
	}
	if d.RemoveConfig("zz", false) || d.RemoveConfig("__default__", false) {
		t.Error("removed what is not a configuration")
	}
	if !d.RemoveConfig("b", false) || d.Default() != "a" {
		t.Errorf("lone survivor not promoted: %s", d.Bytes())
	}
	if !d.RemoveConfig("a", false) || string(d.Bytes()) != "{}" {
		t.Errorf("last removed: %s", d.Bytes())
	}
	e := mustDoc(t, ``)
	if e.SaveConfig("a", "A", false, true) != DefaultNo || e.Default() != "" {
		t.Error("environment configured: no automatic default")
	}
}

func TestValidName(t *testing.T) {
	t.Parallel()
	for _, ok := range []string{"prod", "a b", "é", "x-y", "1", "_a_", "__a", "a__", "(env)"} {
		if err := ValidName(ok); err != nil {
			t.Errorf("ValidName(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"", "__", "___", "__x__", "__default__", "-a", "--set-default", "a\nb", "a\tb", "a\x7f", "a\u0085",
		"(environment)", "(command-line)", "\xff",
		// Blank, and spaces around the name.
		" ", "   ", "\u00a0", " a", "a ", "\u3000a"} {
		_ = assertCode(t, ValidName(bad), clierr.Usage)
	}
	if e := assertCode(t, ValidName(" "), clierr.Usage); e.Message != "The configuration name is blank." || e.Fix == "" {
		t.Errorf("blank: %q / %q", e.Message, e.Fix)
	}
	if e := assertCode(t, ValidName(" prod"), clierr.Usage); e.Message != "The configuration name starts or ends with a space." || e.Fix == "" {
		t.Errorf("space: %q / %q", e.Message, e.Fix)
	}
	if e := assertCode(t, ValidName("a\x1fb"), clierr.Usage); e.Message != "The configuration name contains a control character." {
		t.Errorf("separator: %q", e.Message)
	}
}

// A CLOUDINARY_HOME that is set but empty counts as not set, so the file
// is the usual one and never config.json in the current directory.
func TestPathEmptyCloudinaryHome(t *testing.T) {
	t.Parallel()
	if got := Path(env(map[string]string{"CLOUDINARY_HOME": ""}), "/home/u"); got != filepath.Join("/home/u", ".cloudinary-cli", FileName) {
		t.Errorf("empty CLOUDINARY_HOME: %q", got)
	}
}
