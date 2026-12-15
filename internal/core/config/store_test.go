package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private/privatetest"
)

// testStore returns a Store for a config.json in a new directory (not created).
func testStore(t *testing.T) *Store {
	t.Helper()
	s := NewStore(env(map[string]string{"CLOUDINARY_HOME": filepath.Join(t.TempDir(), "home")}), "")
	s.sleep = func(time.Duration) { t.Error("slept") }
	return s
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func writeFile(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

// setTimes puts every entry of dir at an old time, so a rewrite or touch shows.
func setTimes(t *testing.T, dir string) {
	t.Helper()
	old := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if err := os.Chtimes(filepath.Join(dir, e.Name()), old, old); err != nil {
			t.Fatal(err)
		}
	}
}

// released is the snapshot before as it is once a lock has been taken and released: on Windows
// the lock file is gone, since release deletes it as the old CLI's filelock does there
// (removeOnRelease); elsewhere it stays as it was.
func released(before string) string {
	if runtime.GOOS != "windows" {
		return before
	}
	var b strings.Builder
	for line := range strings.Lines(before) {
		if !strings.HasPrefix(line, FileName+".lock ") {
			b.WriteString(line)
		}
	}
	return b.String()
}

func TestNewStore(t *testing.T) {
	t.Parallel()
	s := NewStore(env(map[string]string{"CLOUDINARY_HOME": "/x"}), "/home/u")
	if s.Path != filepath.Join("/x", FileName) || s.LockTimeout != DefaultLockTimeout {
		t.Errorf("%+v", s)
	}
	if s := NewStore(env(nil), "/home/u"); s.Path != filepath.Join("/home/u", ".cloudinary-cli", FileName) {
		t.Errorf("%+v", s)
	}
}

// TestStoreOldCLICases replays every old CLI case through Update on a real file and requires
// the old CLI's bytes, mode 0600 and a 0700 directory.
func TestStoreOldCLICases(t *testing.T) {
	t.Parallel()
	for _, c := range loadOldCLICases(t) {
		s := testStore(t)
		if in := c.input(t); in != nil {
			writeFile(t, s.Path, in, 0o644)
		}
		err := s.Update(context.Background(), func(d *Doc) (bool, error) { return c.apply(t, d), nil })
		if err != nil {
			t.Errorf("%s: %v", c.Name, err)
			continue
		}
		if got := readFile(t, s.Path); !bytes.Equal(got, c.output(t)) {
			t.Errorf("%s:\ngot:\n%s\nthe old CLI wrote:\n%s", c.Name, got, c.output(t))
		}
		if changed := c.Input == nil || !bytes.Equal(c.input(t), c.output(t)); changed {
			privatetest.File(t, s.Path)
		}
		if c.Input == nil { // the directory was created by the write
			privatetest.Dir(t, filepath.Dir(s.Path))
		}
		entries, _ := os.ReadDir(filepath.Dir(s.Path))
		for _, e := range entries {
			if e.Name() != FileName && e.Name() != FileName+".lock" {
				t.Errorf("%s: left %s", c.Name, e.Name())
			}
		}
	}
}

func TestStoreReadMissingCreatesNothing(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	s := NewStore(env(map[string]string{"CLOUDINARY_HOME": filepath.Join(parent, "absent")}), "")
	d, err := s.Read()
	if err != nil || len(d.Members()) != 0 {
		t.Fatalf("Read = %v, %v", d, err)
	}
	if entries, err := os.ReadDir(parent); err != nil || len(entries) != 0 {
		t.Errorf("parent gained entries: %v %v", entries, err)
	}
}

// Reads and an Update whose fn changes nothing leave both files' bytes and times.
func TestStoreReadAndNoChangeLeaveFilesAlone(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	dir := filepath.Dir(s.Path)
	writeFile(t, s.Path, []byte(`{"a": "`+testURL("a")+`", "__default__": "a"}`), 0o600)
	writeFile(t, s.Path+".lock", nil, 0o644)
	setTimes(t, dir)
	before := snapshot(t, dir)

	d, err := s.Read()
	if err != nil || d.Default() != "a" {
		t.Fatalf("Read: %v %v", d, err)
	}
	if err := s.Update(context.Background(), func(d *Doc) (bool, error) {
		d.Set("b", "x") // changed in memory, but reported unchanged: nothing is written
		return false, nil
	}); err != nil {
		t.Fatal(err)
	}
	fnErr := errors.New("stop")
	if err := s.Update(context.Background(), func(d *Doc) (bool, error) {
		d.Set("b", "x")
		return true, fnErr
	}); !errors.Is(err, fnErr) {
		t.Fatalf("fn error not returned: %v", err)
	}
	if after := snapshot(t, dir); after != released(before) {
		t.Errorf("files changed:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func TestStoreMalformed(t *testing.T) {
	t.Parallel()
	for _, content := range []string{`{"a": broken ` + testSecret, `[]`, " "} {
		s := testStore(t)
		dir := filepath.Dir(s.Path)
		writeFile(t, s.Path, []byte(content), 0o600)
		setTimes(t, dir)
		before := snapshot(t, dir)
		_, err := s.Read()
		_ = assertCode(t, err, clierr.IO)
		called := false
		err = s.Update(context.Background(), func(*Doc) (bool, error) { called = true; return true, nil })
		e := assertCode(t, err, clierr.IO)
		if called || !strings.Contains(e.Message, s.Path) {
			t.Errorf("%q: called %v, %q", content, called, e.Message)
		}
		// Only the lock file may have appeared.
		_ = os.Remove(s.Path + ".lock")
		if after := snapshot(t, dir); after != before {
			t.Errorf("%q: changed:\n%s\n%s", content, before, after)
		}
	}
}

func TestStoreLockTimeout(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	dir := filepath.Dir(s.Path)
	writeFile(t, s.Path, []byte(`{"a": "A"}`), 0o600)
	release := mustAcquireStore(t, s)
	defer func() { _ = release() }()
	setTimes(t, dir)
	before := snapshot(t, dir)

	var waited time.Duration
	s.sleep = func(d time.Duration) { waited += d }
	s.LockTimeout = 300 * time.Millisecond
	called := false
	err := s.Update(context.Background(), func(*Doc) (bool, error) { called = true; return true, nil })
	e := assertCode(t, err, clierr.IO)
	if called || waited != 300*time.Millisecond || !strings.Contains(e.Message, s.Path) {
		t.Errorf("called %v, waited %v, %q", called, waited, e.Message)
	}
	if after := snapshot(t, dir); after != before {
		t.Errorf("changed:\n%s\n%s", before, after)
	}
}

func mustAcquireStore(t *testing.T, s *Store) func() error {
	t.Helper()
	release, err := acquireLock(context.Background(), s.lockPath(), 0, func(time.Duration) {})
	if err != nil {
		t.Fatal(err)
	}
	return release
}

func TestStoreModeAndDirectory(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	writeFile(t, s.Path, []byte(`{"a": "A"}`), 0o644)
	if err := s.Update(context.Background(), func(d *Doc) (bool, error) { d.Set("b", "B"); return true, nil }); err != nil {
		t.Fatal(err)
	}
	privatetest.File(t, s.Path) // an existing 0644 (or broadly shared) file is replaced by a private one

	s2 := testStore(t) // directory missing: created 0700
	if err := s2.Update(context.Background(), func(d *Doc) (bool, error) { d.Set("a", "A"); return true, nil }); err != nil {
		t.Fatal(err)
	}
	privatetest.Dir(t, filepath.Dir(s2.Path))
	privatetest.File(t, s2.Path)
}

// A failed rename leaves the original file and no temporary file.
func TestStoreFailedRenameKeepsOriginal(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	dir := filepath.Dir(s.Path)
	writeFile(t, s.Path, []byte(`{"a": "A"}`), 0o600)
	writeFile(t, s.Path+".lock", nil, 0o644)
	setTimes(t, dir)
	before := snapshot(t, dir)
	s.rename = func(string, string) error { return errors.New("disk on fire") }
	err := s.Update(context.Background(), func(d *Doc) (bool, error) { d.Set("b", "B"); return true, nil })
	_ = assertCode(t, err, clierr.IO)
	if after := snapshot(t, dir); after != released(before) {
		t.Errorf("changed:\n%s\n%s", before, after)
	}
	// The lock was released.
	_ = mustAcquireStore(t, s)()
}

// Update re-reads under the lock: a change made by another process after the Store was made
// (and after an earlier Read) survives.
func TestStoreUpdateRereads(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	writeFile(t, s.Path, []byte(`{"a": "A"}`), 0o600)
	if _, err := s.Read(); err != nil {
		t.Fatal(err)
	}
	writeFile(t, s.Path, []byte(`{"a": "A", "other": "O"}`), 0o600) // another process
	if err := s.Update(context.Background(), func(d *Doc) (bool, error) { d.Set("b", "B"); return true, nil }); err != nil {
		t.Fatal(err)
	}
	want := "{\n  \"a\": \"A\",\n  \"other\": \"O\",\n  \"b\": \"B\"\n}"
	if got := string(readFile(t, s.Path)); got != want {
		t.Errorf("got:\n%s", got)
	}
}

// Concurrent writers at the package level: 20 writers, each with its own Store and file
// descriptors, each adding a name; all 20 are in the file afterwards. The waits are real (50 ms
// polls), bounded by the lock timeout; no test sleeps.
func TestStoreConcurrentUpdates(t *testing.T) {
	t.Parallel()
	home := filepath.Join(t.TempDir(), "home")
	const n = 20
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := NewStore(env(map[string]string{"CLOUDINARY_HOME": home}), "")
			s.LockTimeout = 30 * time.Second
			errs <- s.Update(context.Background(), func(d *Doc) (bool, error) {
				d.SaveConfig(fmt.Sprintf("name%02d", i), testURL(fmt.Sprintf("c%d", i)), false, false)
				return true, nil
			})
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	d, err := NewStore(env(map[string]string{"CLOUDINARY_HOME": home}), "").Read()
	if err != nil {
		t.Fatal(err)
	}
	names := d.Names()
	slices.Sort(names)
	var want []string
	for i := range n {
		want = append(want, fmt.Sprintf("name%02d", i))
	}
	if !slices.Equal(names, want) {
		t.Errorf("names = %q", names)
	}
	if d.Default() == "" {
		t.Error("the first save did not become the default")
	}
}

// TestStoreInteropWithOldCLI writes with Go, reads with the old CLI's own code, adds an entry
// with the old CLI's save, and reads it back with Go. Skipped without Python and the old CLI
// (see python_test.go).
func TestStoreInteropWithOldCLI(t *testing.T) {
	py, src := pythonWithOldCLI(t)
	home := t.TempDir()
	s := NewStore(env(map[string]string{"CLOUDINARY_HOME": home}), "")
	err := s.Update(context.Background(), func(d *Doc) (bool, error) {
		for _, name := range []string{"one", "two é", "three"} {
			d.SaveConfig(name, testURL(strings.Fields(name)[0]), false, false)
		}
		d.SetDefault("two é")
		return true, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	run := func(args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, py, append([]string{"-I", filepath.Join("testdata", "oldcli_config.py"), src}, args...)...)
		cmd.Env = pythonEnv(home)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("old CLI %s: %v\n%s", args[0], err, stderr.String())
		}
		return strings.TrimSpace(string(out))
	}

	var listed struct {
		Names         []string `json:"names"`
		Default       string   `json:"default"`
		Listed        []string `json:"listed"`
		ListedDefault []string `json:"listed_default"`
	}
	if err := json.Unmarshal([]byte(run("list")), &listed); err != nil {
		t.Fatal(err)
	}
	want := []string{"one", "two é", "three"}
	if !slices.Equal(listed.Names, want) || !slices.Equal(listed.Listed, want) ||
		listed.Default != "two é" || !slices.Equal(listed.ListedDefault, []string{"two é"}) {
		t.Errorf("the old CLI read %+v", listed)
	}

	if got := run("save", "four", testURL("four")); got != "no" {
		t.Errorf("old CLI save = %q", got)
	}
	d, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Names(); !slices.Equal(got, append(want, "four")) || d.Default() != "two é" {
		t.Errorf("Go read %q, default %q", got, d.Default())
	}
	oldBytes := readFile(t, s.Path)
	if err := s.Update(context.Background(), func(*Doc) (bool, error) { return true, nil }); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, s.Path); !bytes.Equal(got, oldBytes) {
		t.Errorf("Go rewrite differs from the old CLI's file:\n%s\n%s", got, oldBytes)
	}
}

// A write removes, under the lock, the temporary files an earlier write
// left when it was killed before the rename (each a full copy of the file), once they are older
// than StaleTempAge; nothing else is touched: not a fresh one, not a name that only looks
// alike, not a directory, not a link (nor what it points to), not the config or lock file.
func TestStoreRemovesStaleTempFiles(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	dir := filepath.Dir(s.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	old, fresh := now.Add(-2*time.Hour), now.Add(-30*time.Minute)
	outside := filepath.Join(t.TempDir(), "target")
	files := map[string]time.Time{
		".tmp-cld-123": old, ".tmp-cld-4567890": old, // removed
		".tmp-cld-456": fresh, ".tmp-cld-12a": old, ".tmp-cld-": old, "x.tmp-cld-1": old, ".tmp-cld-1.bak": old,
		"config.json.lock": old, "notes.txt": old,
	}
	for name, at := range files {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("copy"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, ".tmp-cld-999"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(outside, old, old); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, ".tmp-cld-777")
	if err := os.Symlink(outside, link); err != nil {
		t.Skip("symbolic links are not available here:", err)
	}
	if err := s.Update(context.Background(), func(d *Doc) (bool, error) {
		d.Set("a", "cloudinary://1:secret@c")
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	for name := range files {
		_, err := os.Lstat(filepath.Join(dir, name))
		gone := errors.Is(err, os.ErrNotExist)
		// The lock file is kept, except on Windows, where releasing the lock deletes it.
		want := name == ".tmp-cld-123" || name == ".tmp-cld-4567890" || name == "config.json.lock" && runtime.GOOS == "windows"
		if gone != want {
			t.Errorf("%s: removed %v, want %v", name, gone, want)
		}
	}
	for _, p := range []string{filepath.Join(dir, ".tmp-cld-999"), link, outside} {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("%s was removed: %v", p, err)
		}
	}
	// A read takes no lock and removes nothing.
	p := filepath.Join(dir, ".tmp-cld-888")
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(p); err != nil {
		t.Errorf("a read removed a stale temporary file: %v", err)
	}
}
