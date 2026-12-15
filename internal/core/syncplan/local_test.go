package syncplan

import (
	"crypto/md5" //nolint:gosec // the service's etag
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

func md5hex(s string) string {
	sum := md5.Sum([]byte(s)) //nolint:gosec // the service's etag
	return hex.EncodeToString(sum[:])
}

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func assertIO(t *testing.T, err error) {
	t.Helper()
	var ce *clierr.Error
	if !errors.As(err, &ce) || ce.Code != clierr.IO || ce.Fix == "" || ce.Message == "" {
		t.Fatalf("want an IO error with a fix, got %#v", err)
	}
	if info, _ := clierr.Lookup(clierr.IO); ce.Fix == clierr.Sentence(info.Fix) {
		t.Errorf("IO error uses the generic fix: %q", ce.Fix)
	}
}

func rels(fs []LocalFile) []string {
	out := []string{}
	for _, f := range fs {
		out = append(out, f.Rel)
	}
	return out
}

func TestWalk(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"b.JPEG": "B", "a/z.png": "Z", "a/.hid.png": "H", ".git/config": "G", "empty.txt": "",
		MetaFile: "{}", "a/" + MetaFile: "{}", "é/ü.jpg": "U",
	})
	files, problems, err := Walk(root, false)
	if err != nil || len(problems) != 0 {
		t.Fatal(err, problems)
	}
	// Abs is under the root with its links resolved, as the walk reads it (a temporary
	// directory is reached through a link on macOS: /var → /private/var).
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a/z.png", "b.JPEG", "empty.txt", "é/ü.jpg"}; !reflect.DeepEqual(rels(files), want) {
		t.Errorf("files %v", rels(files))
	}
	for _, f := range files {
		if f.Rel == "b.JPEG" && (f.MD5 != md5hex("B") || f.Size != 1 || f.Abs != filepath.Join(real, "b.JPEG")) {
			t.Errorf("b.JPEG: %+v", f)
		}
		if f.Rel == "empty.txt" && (f.MD5 != md5hex("") || f.Size != 0) {
			t.Errorf("empty: %+v", f)
		}
	}
	files, _, _ = Walk(root, true)
	if want := []string{".git/config", "a/.hid.png", "a/z.png", "b.JPEG", "empty.txt", "é/ü.jpg"}; !reflect.DeepEqual(rels(files), want) {
		t.Errorf("with hidden: %v", rels(files))
	}
}

func TestWalkRootItselfMayBeHidden(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".pics")
	writeFiles(t, root, map[string]string{"a.jpg": "A"})
	files, _, err := Walk(root, false)
	if err != nil || len(files) != 1 {
		t.Fatalf("%v %v", files, err)
	}
}

func TestWalkNoRoot(t *testing.T) {
	_, _, err := Walk(filepath.Join(t.TempDir(), "missing"), false)
	if !errors.Is(err, ErrNoRoot) {
		t.Errorf("missing: %v", err)
	}
	f := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(f, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Walk(f, false); !errors.Is(err, ErrNoRoot) {
		t.Errorf("file: %v", err)
	}
}

func TestWalkLinksAndProblems(t *testing.T) {
	if runtime.GOOS == "windows" {
		// Justified: creating symbolic links needs a privilege Windows test runners lack; the
		// walk rules are the same there.
		t.Skip("symbolic links need privileges on Windows")
	}
	outside := t.TempDir()
	writeFiles(t, outside, map[string]string{"dir/in.jpg": "I", "target.jpg": "T"})
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"ok.jpg": "OK", "locked/x.jpg": "X", "secret.jpg": "S"})
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Symlink(filepath.Join(outside, "dir"), filepath.Join(root, "linkdir")))
	must(os.Symlink(filepath.Join(outside, "target.jpg"), filepath.Join(root, "linkfile.jpg")))
	must(os.Symlink(filepath.Join(outside, "nothing"), filepath.Join(root, "broken.jpg")))
	unreadable := os.Getuid() != 0 // root reads anything
	if unreadable {
		must(os.Chmod(filepath.Join(root, "secret.jpg"), 0))
		must(os.Chmod(filepath.Join(root, "locked"), 0))
		t.Cleanup(func() { _ = os.Chmod(filepath.Join(root, "locked"), 0o755) })
	}

	files, problems, err := Walk(root, false)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"linkfile.jpg", "ok.jpg"}
	if !unreadable {
		want = []string{"linkfile.jpg", "locked/x.jpg", "ok.jpg", "secret.jpg"}
	}
	if !reflect.DeepEqual(rels(files), want) {
		t.Errorf("files %v, want %v (a linked folder is not entered)", rels(files), want)
	}
	for _, f := range files {
		if f.Rel == "linkfile.jpg" && f.MD5 != md5hex("T") {
			t.Errorf("link not read through: %+v", f)
		}
	}
	wantProblems := []string{"broken.jpg"}
	if unreadable {
		wantProblems = []string{"broken.jpg", "locked", "secret.jpg"}
	}
	got := []string{}
	for _, p := range problems {
		got = append(got, p.Rel)
		assertIO(t, p.Err)
	}
	if !reflect.DeepEqual(got, wantProblems) {
		t.Errorf("problems %v, want %v", got, wantProblems)
	}
}

func TestWalkSkipsFIFO(t *testing.T) {
	// Justified skips: FIFOs exist only on Unix systems.
	if runtime.GOOS == "windows" {
		t.Skip("no FIFOs on Windows")
	}
	root := t.TempDir()
	if err := mkfifo(filepath.Join(root, "pipe")); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	files, problems, err := Walk(root, false)
	if err != nil || len(files) != 0 || len(problems) != 1 || !strings.Contains(problems[0].Err.Message, "not a regular file") {
		t.Fatalf("%v %v %v", files, problems, err)
	}
	// Named by its path in the local folder, as sync's rows name it.
	if msg := problems[0].Err.Message; msg != `"pipe" is not a regular file.` {
		t.Errorf("message %q", msg)
	}
}

// A local folder named through a symbolic link was read as empty (WalkDir
// does not enter a root that is a link), so a push with --force deleted the whole remote folder.
func TestWalkRootThroughLink(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "loc")
	writeFiles(t, real, map[string]string{"a.jpg": "A", "sub/b.jpg": "B"})
	link := filepath.Join(dir, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skip("symbolic links are not available here:", err)
	}
	files, problems, err := Walk(link, false)
	if err != nil || len(problems) != 0 {
		t.Fatal(err, problems)
	}
	if got := rels(files); !reflect.DeepEqual(got, []string{"a.jpg", "sub/b.jpg"}) {
		t.Errorf("files %v", got)
	}
	resolved, _ := filepath.EvalSymlinks(real)
	if files[0].Abs != filepath.Join(resolved, "a.jpg") {
		t.Errorf("abs %q, want it under the resolved root %q", files[0].Abs, resolved)
	}
	if r, err := ResolveRoot(link); err != nil || r != resolved {
		t.Errorf("ResolveRoot = %q, %v", r, err)
	}
	// SafeLocalPath agrees with the walk through the same link.
	if p, err := SafeLocalPath(link, "a.jpg"); err != nil || p != files[0].Abs {
		t.Errorf("SafeLocalPath = %q, %v", p, err)
	}

	// A link to nothing is ErrNoRoot, a link to a file is not a folder.
	dangling := filepath.Join(dir, "dangling")
	if err := os.Symlink(filepath.Join(dir, "nowhere"), dangling); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Walk(dangling, false); !errors.Is(err, ErrNoRoot) {
		t.Errorf("dangling link: %v", err)
	}
	toFile := filepath.Join(dir, "tofile")
	if err := os.Symlink(filepath.Join(real, "a.jpg"), toFile); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Walk(toFile, false); !errors.Is(err, ErrNoRoot) {
		t.Errorf("link to a file: %v", err)
	}
}

// An unreadable sub-folder is a Problem marked Dir, so the plan protects
// everything under it. chmod cannot make a folder unreadable for root, so this needs another
// user; the planner's rule is tested with an injected Problem in plan_test.go.
func TestWalkUnreadableFolderIsADirProblem(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a non-root Unix user: root reads a folder whatever its mode")
	}
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"a.jpg": "A", "sub/b.jpg": "B"})
	sub := filepath.Join(root, "sub")
	if err := os.Chmod(sub, 0); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(sub, 0o755) }()
	files, problems, err := Walk(root, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := rels(files); !reflect.DeepEqual(got, []string{"a.jpg"}) {
		t.Errorf("files %v", got)
	}
	if len(problems) != 1 || problems[0].Rel != "sub" || !problems[0].Dir {
		t.Errorf("problems %+v", problems)
	}
}
