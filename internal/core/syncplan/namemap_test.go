package syncplan

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// oldNameMapFile was written by the old CLI's own write_json_to_file(..., atomic=True)
// (cloudinary_cli/utils/json_utils.py), the call _save_sync_meta_file makes, from a dict with
// these keys in sorted order, in a Python venv. The bytes are pasted unchanged.
const oldNameMapFile = "{\n" +
	"  \"a b.jpg\": \"a_b.jpg\",\n" +
	"  \"caf\\u00e9.png\": \"cafe.png\",\n" +
	"  \"ctl\\u0001\\b\\f\\r\": \"c\",\n" +
	"  \"del\\u007f\": \"d\",\n" +
	"  \"emoji \\ud83d\\ude00.gif\": \"emoji_.gif\",\n" +
	"  \"q\\\"uote\\\\back.txt\": \"q.txt\",\n" +
	"  \"slash/<&>\": \"s\",\n" +
	"  \"tab\\tnl\\n.raw\": \"x\",\n" +
	"  \"z/sub dir/\\u00fc.JPG\": \"z/sub_dir/u.jpg\"\n" +
	"}"

func TestNameMapRoundTripsOldFileByteForByte(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, MetaFile)
	if err := os.WriteFile(p, []byte(oldNameMapFile), 0o644); err != nil {
		t.Fatal(err)
	}
	m, warn := LoadNameMap(root)
	if warn != "" {
		t.Fatal(warn)
	}
	want := NameMap{
		"a b.jpg": "a_b.jpg", "café.png": "cafe.png", "ctl\x01\b\f\r": "c", "del\x7f": "d",
		"emoji 😀.gif": "emoji_.gif", `q"uote\back.txt`: "q.txt", "slash/<&>": "s",
		"tab\tnl\n.raw": "x", "z/sub dir/ü.JPG": "z/sub_dir/u.jpg",
	}
	if !reflect.DeepEqual(m, want) {
		t.Fatalf("loaded %q", m)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := SaveNameMap(root, m); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != oldNameMapFile {
		t.Fatalf("written:\n%s\nold:\n%s", got, oldNameMapFile)
	}
	// No temporary file is left behind.
	entries, _ := os.ReadDir(root)
	if len(entries) != 1 {
		t.Fatalf("folder holds %d entries", len(entries))
	}
}

func TestEncodeNameMapEmptyAndInvalidUTF8(t *testing.T) {
	// Old write_json_to_file({}) wrote "{}".
	if got := string(EncodeNameMap(nil)); got != "{}" {
		t.Errorf("empty = %q", got)
	}
	// A Linux name that is not UTF-8: Python names byte 0xff "\udcff" (surrogateescape).
	if got := string(EncodeNameMap(NameMap{"a\xff": "b"})); got != "{\n  \"a\\udcff\": \"b\"\n}" {
		t.Errorf("invalid UTF-8 = %q", got)
	}
}

func TestLoadNameMapMissingEmptyAndMalformed(t *testing.T) {
	root := t.TempDir()
	if m, warn := LoadNameMap(root); len(m) != 0 || warn != "" {
		t.Errorf("missing: %v %q", m, warn)
	}
	for _, c := range []struct {
		content string
		warns   bool
	}{
		{"", false},
		{"{}", false},
		{"   ", true},
		{"{not json", true},
		{"[1,2]", true},
		{"null", true},
		{`{"a": 1}`, true},
		{`{"a": "b", "a": "c"}`, false},
	} {
		if err := os.WriteFile(filepath.Join(root, MetaFile), []byte(c.content), 0o644); err != nil {
			t.Fatal(err)
		}
		m, warn := LoadNameMap(root)
		if (warn != "") != c.warns {
			t.Errorf("%q: warning %q", c.content, warn)
		}
		if c.warns && len(m) != 0 {
			t.Errorf("%q: map %v", c.content, m)
		}
		if warn != "" && !strings.Contains(warn, MetaFile) {
			t.Errorf("warning does not name the file: %q", warn)
		}
	}
	// Duplicate keys: the last wins, as in Python's json.loads.
	if m, _ := LoadNameMap(root); m["a"] != "c" {
		t.Errorf("duplicate key: %v", m)
	}
}

func TestSaveNameMapFailsWithIOFix(t *testing.T) {
	err := SaveNameMap(filepath.Join(t.TempDir(), "missing"), NameMap{"a": "b"})
	if err == nil {
		t.Fatal("no error")
	}
	assertIO(t, err)
}

func TestNextNameMap(t *testing.T) {
	local := []LocalFile{{Rel: "my file.JPEG"}, {Rel: "a b.gif"}, {Rel: "same.png"}}
	cur := NameMap{"my file.jpg": "my_file.jpg", "gone.jpg": "gone_.jpg"}

	// Nothing uploaded under another name, nothing gone: no write.
	if _, write := NextNameMap(NameMap{"my file.jpg": "my_file.jpg"}, local, map[string]string{"same.png": "same.png"}); write {
		t.Error("wrote with nothing to change")
	}
	// An entry for a file that is gone is dropped, and that alone is a write.
	next, write := NextNameMap(cur, local, nil)
	if !write || !reflect.DeepEqual(next, NameMap{"my file.jpg": "my_file.jpg"}) {
		t.Errorf("gone entry: %v %v", next, write)
	}
	// A new sanitised name is added, with both sides normalised.
	next, write = NextNameMap(cur, local, map[string]string{"a b.gif": "a_b.GIF", "same.png": "same.png"})
	if !write || !reflect.DeepEqual(next, NameMap{"my file.jpg": "my_file.jpg", "a b.gif": "a_b.gif"}) {
		t.Errorf("added: %v %v", next, write)
	}
}
