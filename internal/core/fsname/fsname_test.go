package fsname_test

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/fsname"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/fsname/fsnametest"
)

// Detect is the platform's rule and reads nothing: a Names over a counting disk answers any
// number of questions about any folders with no read at all, and the disk is unchanged.
func TestDetectReadsNothing(t *testing.T) {
	for goos, want := range map[string]bool{"darwin": true, "ios": true, "linux": false, "windows": false} {
		if f := fsname.Detect(goos); f.Unicode != want || f.Case {
			t.Errorf("%s: %+v", goos, f)
		}
	}
	dir := t.TempDir()
	before := treeHash(t, filepath.Dir(dir))
	m := fsnametest.NewMemFS(fsname.Folding{Case: true}, "/r/a.jpg")
	n := fsname.NewFS(m, "darwin")
	for range 100 {
		if f := n.Folding(dir); !f.Unicode {
			t.Fatalf("Folding %+v", f)
		}
	}
	if m.Total() != 0 {
		t.Errorf("%v reads for 100 questions", m.Ops)
	}
	if treeHash(t, filepath.Dir(dir)) != before {
		t.Error("the disk changed")
	}
}

// treeHash hashes every name, mode, size and content under root.
func treeHash(t *testing.T, root string) string {
	t.Helper()
	h := sha256.New()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		st, err := os.Lstat(p)
		if err != nil {
			return err
		}
		h.Write([]byte(p + "\x00" + st.Mode().String() + "\x00"))
		if st.Mode().IsRegular() {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			h.Write(b)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func TestFoldsUnicode(t *testing.T) {
	for goos, want := range map[string]bool{"darwin": true, "ios": true, "linux": false, "windows": false, "freebsd": false} {
		if fsname.FoldsUnicode(goos) != want {
			t.Errorf("%s: %v", goos, !want)
		}
	}
}

// Key groups exactly the names a folding file system keeps as one: letter case, canonical
// equivalence (U+037E and U+1FEF included, which are singletons for ";" and "`"), or both.
func TestKey(t *testing.T) {
	both := fsname.Folding{Case: true, Unicode: true}
	for _, p := range [][2]string{
		{"a.jpg", "A.JPG"},
		{"café.jpg", "café.jpg"},
		{"CafÉ.jpg", "café.jpg"},
		{"한.jpg", "한.jpg"},
		{"ǖ.png", "ǖ.png"},
		{"x/ü/y", "x/ü/y"},
		{"a;", "a;"},
		{"`", "`"},
		{"Å", "Å"},
	} {
		if fsname.Key(p[0], both) != fsname.Key(p[1], both) {
			t.Errorf("fsname.Key(%+q) %+q != fsname.Key(%+q) %+q", p[0], fsname.Key(p[0], both), p[1], fsname.Key(p[1], both))
		}
	}
	for _, p := range [][2]string{{"a.jpg", "b.jpg"}, {"a/b", "ab"}, {"e.jpg", "é.jpg"}, {"日", "本"}} {
		if fsname.Key(p[0], both) == fsname.Key(p[1], both) {
			t.Errorf("fsname.Key(%+q) == fsname.Key(%+q)", p[0], p[1])
		}
	}
	if fsname.Key("A\u00e9", fsname.Folding{}) != "A\u00e9" || fsname.Key("A\u00e9", fsname.Folding{Unicode: true}) != "Ae\u0301" ||
		fsname.Key("A\u00e9", fsname.Folding{Case: true}) != fsname.Key("a\u00c9", fsname.Folding{Case: true}) || fsname.Key("\u00e9", fsname.Folding{Case: true}) == fsname.Key("e\u0301", fsname.Folding{Case: true}) {
		t.Error("Key honours each kind of folding alone")
	}
}

// OnDisk finds the entry a name lands on, reading only: the exact spelling first, then the same
// file under another spelling; "" when nothing answers to the name.
func TestOnDisk(t *testing.T) {
	m := fsnametest.NewMemFS(fsname.Folding{Case: true, Unicode: true}, "/d/X.png", "/d/café.jpg", "/d/y.png")
	for name, want := range map[string]string{
		"/d/x.png": "X.png", "/d/X.png": "X.png", "/d/café.jpg": "café.jpg", "/d/y.png": "y.png", "/d/z.png": "",
	} {
		if got := fsname.OnDisk(m, name); got != want {
			t.Errorf("fsname.OnDisk(%q) %q, want %q", name, got, want)
		}
	}
	if got := fsname.OnDisk(fsnametest.NewMemFS(fsname.Folding{}, "/d/X.png"), "/d/x.png"); got != "" {
		t.Errorf("case-sensitive: %q", got)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "x.jpg"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := fsname.OnDisk(fsname.OS{}, filepath.Join(dir, "x.jpg")); got != "x.jpg" {
		t.Errorf("real disk: %q", got)
	}
}

// Simulated answers as told and finds entries by Key.
func TestNames(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.jpg"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ci := fsname.Simulated(fsname.Folding{Case: true, Unicode: true})
	if !ci.Folding(dir).Case || ci.OnDisk(filepath.Join(dir, "A.JPG")) != "a.jpg" {
		t.Error("case-insensitive simulation")
	}
	// A simulation reads the real disk, so it cannot make a case-insensitive disk (macOS's,
	// Windows') keep two spellings apart: there A.jpg still lands on a.jpg.
	cs := fsname.Simulated(fsname.Folding{})
	if cs.Folding(dir).Case || cs.OnDisk(filepath.Join(dir, "A.jpg")) != "" && !fsnametest.FoldsCase(fsname.OS{}, dir) {
		t.Error("case-sensitive simulation")
	}
}

func TestReservedOnWindows(t *testing.T) {
	for _, n := range []string{"CON", "con", "Con.jpg", "nul.jpg", "NUL", "aux.tar.gz", "prn.txt", "COM1", "com9.png",
		"LPT1", "lpt0.x", "COM¹", "lpt².jpg", "CONIN$", "conout$.txt", "nul .jpg", "CON "} {
		if !fsname.ReservedOnWindows(n) {
			t.Errorf("%q not reserved", n)
		}
	}
	for _, n := range []string{"cons.jpg", "nul_.jpg", "xnul", "COM", "COM10", "LPT", "a.con", "console", ".nul", "com1x.jpg", "café", ""} {
		if fsname.ReservedOnWindows(n) {
			t.Errorf("%q reserved", n)
		}
	}
}
