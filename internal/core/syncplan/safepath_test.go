package syncplan

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSafeLocalPathRejectsHostileNames(t *testing.T) {
	root := t.TempDir()
	long := strings.Repeat("a", 256)
	hostile := []string{
		"", "../x", "/etc/passwd", "a/../../b", "a//b", "..", ".", "a/./b", "a/..", "a/",
		`a\..\b`, `..\x`, `a\b`, "a\x00b", "a\nb", "line\r", "tab\t", "del\x7f", long, "ok/" + long,
	}
	if runtime.GOOS == "windows" {
		hostile = append(hostile, "c:x", "a/b:c", "a.", "a ", `x?`)
	}
	for _, rel := range hostile {
		p, err := SafeLocalPath(root, rel)
		if err == nil {
			t.Errorf("SafeLocalPath(%q) = %q, want an error", rel, p)
			continue
		}
		assertIO(t, err)
	}
	// Nothing was written.
	entries, _ := os.ReadDir(root)
	if len(entries) != 0 {
		t.Errorf("root holds %d entries", len(entries))
	}
}

// The result is under the root with its links resolved: the write goes to the folder that was
// checked. (A temporary directory is reached through a link on macOS, /var → /private/var.)
func TestSafeLocalPathAcceptsPlainNames(t *testing.T) {
	root := t.TempDir()
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"a.jpg", "a/b/c.jpg", "sp ace (1).jpg", "é/ü.png", "...jpg", ".hidden", strings.Repeat("a", 255)} {
		p, err := SafeLocalPath(root, rel)
		if err != nil {
			t.Errorf("SafeLocalPath(%q): %v", rel, err)
			continue
		}
		if want := filepath.Join(real, filepath.FromSlash(rel)); p != want {
			t.Errorf("SafeLocalPath(%q) = %q, want %q", rel, p, want)
		}
	}
}

// A root named through a symbolic link, as every temporary directory is on macOS: names inside
// it are accepted (never judged outside because one path is resolved and the other not), the
// result is under the resolved root, and names that leave it are still refused. A link inside
// the root is still refused.
func TestSafeLocalPathRootThroughALink(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skip("symbolic links are not available here: " + err.Error()) // Windows without the privilege
	}
	realResolved, _ := filepath.EvalSymlinks(real)
	for _, root := range []string{link, link + string(filepath.Separator), filepath.Join(link, "new")} {
		for _, rel := range []string{"a.jpg", "a/b/c.jpg"} {
			p, err := SafeLocalPath(root, rel)
			if err != nil {
				t.Errorf("SafeLocalPath(%q, %q): %v", root, rel, err)
				continue
			}
			base := realResolved
			if strings.HasSuffix(root, "new") {
				base = filepath.Join(link, "new") // not created yet: nothing to resolve
			}
			if want := filepath.Join(base, filepath.FromSlash(rel)); p != want {
				t.Errorf("SafeLocalPath(%q, %q) = %q, want %q", root, rel, p, want)
			}
		}
		if p, err := SafeLocalPath(root, "../x"); err == nil {
			t.Errorf("SafeLocalPath(%q, ../x) = %q", root, p)
		}
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(real, "sub")); err != nil {
		t.Fatal(err)
	}
	if _, err := SafeLocalPath(link, "sub/x.jpg"); err == nil {
		t.Error("a link inside a linked root was followed")
	}
}

func TestSafeLocalPathRefusesLinkedFolders(t *testing.T) {
	if runtime.GOOS == "windows" {
		// Justified: creating symbolic links needs a privilege Windows test runners lack.
		t.Skip("symbolic links need privileges on Windows")
	}
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "sub")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"sub/passwd", "sub/deeper/x", "file/x"} {
		if _, err := SafeLocalPath(root, rel); err == nil {
			t.Errorf("SafeLocalPath(%q) accepted", rel)
		} else {
			assertIO(t, err)
		}
	}
	// A final name that is a link is replaced by the caller's rename, not followed: allowed.
	if _, err := SafeLocalPath(root, "sub"); err != nil {
		t.Errorf("final link: %v", err)
	}
}

// The Windows rules, checked on any machine by naming the system: characters Windows does not
// allow, a trailing dot or space, and device names (writing nul.jpg on Windows loses the bytes
// and leaves no file, so a later push would see the asset as only in Cloudinary).
func TestCheckRelForWindows(t *testing.T) {
	bad := []string{"a:b.jpg", "q?.jpg", `x"y`, "a|b", "a<b", "a>b", "a*b", "name.", "name ", "dir./x.jpg",
		"CON", "con.jpg", "nul.jpg", "NUL", "aux.tar.gz", "sub/COM1.png", "LPT9", "prn/x.jpg", "CONOUT$"}
	for _, rel := range bad {
		if checkRelOn("windows", rel) == "" {
			t.Errorf("windows: %q accepted", rel)
		}
	}
	for _, rel := range []string{"a.jpg", "console.jpg", "nul_.jpg", "com10.png", "sub/x.jpg", "é/ü.png"} {
		if why := checkRelOn("windows", rel); why != "" {
			t.Errorf("windows: %q refused: %s", rel, why)
		}
	}
	// Elsewhere these are plain names.
	for _, rel := range []string{"con.jpg", "nul.jpg", "name.", "a:b.jpg"} {
		if why := checkRelOn("linux", rel); why != "" {
			t.Errorf("linux: %q refused: %s", rel, why)
		}
	}
}
