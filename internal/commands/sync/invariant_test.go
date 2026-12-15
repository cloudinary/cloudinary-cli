package synccmd

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/fsname"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/fsname/fsnametest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
)

// The no-write invariant, proved over a whole tree rather than sampled: planning and dry runs
// change nothing on disk, under the local folder or beside it, and a real pull changes exactly
// the files its rows say it downloaded (and the folders they needed), whatever names the
// remote listing holds: paths that climb out (../x, ../../x, a/../../x), absolute paths,
// backslash variants, names that differ only by letter case or Unicode normalisation, Windows
// device names and trailing dots. A real push writes nothing locally but the name map. Each run
// follows this machine's rules, macOS's (names that differ in normalisation are one file) and
// Windows'; the file system is this machine's.
//
// What a real macOS run (APFS, case- and normalisation-insensitive) taught: a folder's own
// size changes when entries are added to it, so a folder is compared by its modification time
// and its entries' paths, never its size; and under Windows' rules on that disk, two remote
// folders spelt "café" in the two encodings are one folder, so the second download lands in
// the first one's folder under the disk's spelling. Nothing was overwritten (the files had
// different names); the comparison names entries as the disk compares them.

// hostileAssets are remote assets whose names attack the local folder, plus a few plain ones.
func hostileAssets() []*fakeAsset {
	raw := func(id string) *fakeAsset {
		return &fakeAsset{PublicID: id, ResourceType: "raw", data: []byte("remote " + id)}
	}
	img := func(id string) *fakeAsset {
		return &fakeAsset{PublicID: id, Format: "jpg", data: []byte("remote " + id)}
	}
	return []*fakeAsset{
		img("f/../x"), img("f/../../x"), img("f/a/../../x"), img("f/sub/../../x"), img("f//etc/abs"), img("/abs/y"),
		img(`f/a\..\..\x`), img(`f/..\x`), img(`f/\abs`),
		img("f/A"), img("f/a"), img("f/B"),
		raw("f/../v-café.txt"), raw("f/../v-café.txt"),
		raw("f/w-café.txt"), raw("f/w-café.txt"),
		img("f/café/p"), img("f/café/q"),
		img("f/nul"), img("f/CON"), img("f/name."), img("f/trail "),
		img("f/plain"), img("f/deep/er/z"),
	}
}

// fileState is one path's mode and, for a regular file, size, content hash and modification
// time; for a symbolic link its target; for a folder its modification time. A folder's own
// size is never compared: on APFS and tmpfs it follows the number of entries (a real macOS run
// failed on it), which the entries' paths say exactly. A folder's modification time changes
// whenever an entry is created or removed in it, even one created and removed at once, which
// is the trace a probe file leaves; it is compared for dry runs strictly, and after a real pull
// is allowed to change only on folders that hold or held a path a row names.
type fileState struct {
	mode  fs.FileMode
	size  int64
	hash  string
	mtime int64
}

// snapshotTree is every path under dir (dir included, links not followed).
func snapshotTree(t *testing.T, dir string) map[string]fileState {
	t.Helper()
	out := map[string]fileState{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		st, err := os.Lstat(p)
		if err != nil {
			return err
		}
		s := fileState{mode: st.Mode(), mtime: st.ModTime().UnixNano()}
		switch {
		case st.Mode().IsRegular():
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(b)
			s.size, s.hash = st.Size(), hex.EncodeToString(sum[:])
		case st.Mode().Type() == fs.ModeSymlink:
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			s.hash = "link:" + target
		}
		rel, _ := filepath.Rel(dir, p)
		out[filepath.ToSlash(rel)] = s
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// changed lists the paths added, removed or changed between two snapshots, sorted.
func changed(before, after map[string]fileState) []string {
	var out []string
	for p, s := range after {
		if b, ok := before[p]; !ok || b != s {
			out = append(out, p)
		}
	}
	for p := range before {
		if _, ok := after[p]; !ok {
			out = append(out, p+" (removed)")
		}
	}
	sort.Strings(out)
	return out
}

// invariantEnv is a local folder base/l1/l2/l3/local, three levels inside the snapshotted base,
// so that ../x, ../../x and deeper climbs still land inside what is compared, with files at
// each level that climbing names would reach, and files the hostile names spell differently.
func invariantEnv(t *testing.T, goos string) (e *env, base string) {
	t.Helper()
	e = newEnv(t, "fixed", nil)
	e.goos = goos
	base = t.TempDir()
	e.root = filepath.Join(base, "l1", "l2", "l3", "local")
	if err := os.MkdirAll(e.root, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"a.jpg": "local a", "v-caf\u00e9.txt": "precious", "w-caf\u00e9.txt": "local w", "keep/me.txt": "kept",
	} {
		e.write(name, content)
	}
	for _, dir := range []string{"l1", "l1/l2", "l1/l2/l3"} {
		for name, content := range map[string]string{"x.jpg": "outside x", "v-caf\u00e9.txt": "outside v", "abs.jpg": "outside abs"} {
			if err := os.WriteFile(filepath.Join(base, filepath.FromSlash(dir), name), []byte(dir+" "+content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, a := range hostileAssets() {
		e.cloud.add(a)
	}
	return e, base
}

// recordingFS is the run's injected file system (fsname's): it records every call. Its type
// offers only reads (Lstat, ReadDir, SameFile), so a mutating call cannot even be expressed
// through it; the record shows which reads planning made.
type recordingFS struct {
	fsname.OS
	mu    sync.Mutex
	calls []string
}

func (r *recordingFS) add(op string) {
	r.mu.Lock()
	r.calls = append(r.calls, op)
	r.mu.Unlock()
}

func (r *recordingFS) Lstat(p string) (fs.FileInfo, error) { r.add("Lstat"); return r.OS.Lstat(p) }

func (r *recordingFS) ReadDir(p string) ([]fs.DirEntry, error) {
	r.add("ReadDir")
	return r.OS.ReadDir(p)
}

func (r *recordingFS) SameFile(a, b fs.FileInfo) bool { r.add("SameFile"); return r.OS.SameFile(a, b) }

// The no-write invariant. Three lines of proof:
//
//  1. Every call through the injected file system (fsname's, recordingFS) during planning and
//     dry runs is recorded, and none can mutate: the interface has only reads.
//  2. The rest of sync (the walk, the sync record, the name map, SafeLocalPath, the download
//     and delete code) calls the os package directly. On Linux, watchTree records every
//     mutating event the kernel reports anywhere in the tree (create, delete, modify, attribute
//     change, move, close after write), so a file created and removed at once, or rewritten
//     with the same bytes, is seen; planning and dry runs must cause none.
//  3. On every system, a snapshot of the whole tree (four levels: base, l1, l2, l3, local),
//     with regular files' modification times and folders' modification times, must be
//     unchanged by a dry run, and changed by a real pull only where its rows say.
func TestNoWriteInvariant(t *testing.T) {
	for _, goos := range []string{"", "darwin", "windows"} {
		t.Run("rules of "+map[string]string{"": "this machine", "darwin": "macOS", "windows": "Windows"}[goos], func(t *testing.T) {
			// Dry runs, both directions, with and without -H and --force: nothing changes.
			for _, flags := range [][]string{
				{"--pull", "--dry-run"}, {"--push", "--dry-run"}, {"--pull", "--dry-run", "-H", "--force"},
				{"--push", "--dry-run", "-H", "--force"},
			} {
				e, base := invariantEnv(t, goos)
				rec := &recordingFS{}
				e.names = fsname.NewFS(rec, e.goos)
				before := snapshotTree(t, base)
				events := watchTree(t, base, e.cache)
				if _, err := e.run(flags...); err != nil {
					t.Logf("%v: %v", flags, err) // a refusal is fine; a write is not
				}
				if got := events(); len(got) != 0 {
					t.Errorf("%v: the kernel saw writes: %q", flags, got)
				}
				if diff := changed(before, snapshotTree(t, base)); len(diff) != 0 {
					t.Errorf("%v changed %q", flags, diff)
				}
				for _, c := range rec.calls {
					if c != "Lstat" && c != "ReadDir" && c != "SameFile" {
						t.Errorf("%v: injected file system call %s", flags, c)
					}
				}
			}

			// A real pull changes exactly the files it reports downloaded or deleted (--force
			// deletes the files only on this side), and the folders they needed or emptied (a
			// folder's modification time included); nothing above the local folder.
			e, base := invariantEnv(t, goos)
			before := snapshotTree(t, base)
			res, err := e.run("--pull", "--force")
			if err != nil {
				t.Fatalf("pull: %v", err)
			}
			// Rows name files as the listing spells them; the snapshot names them as the disk
			// lists them. Where the disk folds names (macOS folds letter case and accent
			// encoding), a row's "cafe\u0301/q.jpg" is the disk's "caf\u00e9/q.jpg" when the
			// folder was created by "caf\u00e9/p.jpg" first: one entry, two spellings (a real
			// macOS run under Windows' rules showed it; nothing was overwritten). So both sides
			// are compared as this disk compares names, which keeps the check exact: an entry no
			// row accounts for still fails.
			disk := fsname.Folding{Case: fsnametest.FoldsCase(fsname.OS{}, base), Unicode: fsname.FoldsUnicode(runtime.GOOS)}
			const root = "l1/l2/l3/local"
			allowed := map[string]bool{}
			for _, it := range res.Items {
				a := actionField(it)
				if a != ActionDownloaded && a != ActionDeleted {
					continue
				}
				p := root + "/" + it.ID
				allowed[fsname.Key(root, disk)] = true // its entries changed
				for q := p; q != root && q != "."; q = filepath.ToSlash(filepath.Dir(q)) {
					allowed[fsname.Key(q, disk)] = true
					allowed[fsname.Key(q+" (removed)", disk)] = a == ActionDeleted
				}
				if a == ActionDeleted {
					continue
				}
				if b, err := os.ReadFile(filepath.Join(base, filepath.FromSlash(p))); err != nil || !strings.HasPrefix(string(b), "remote ") {
					t.Errorf("downloaded %s: %q %v", it.ID, b, err)
				}
			}
			for _, p := range changed(before, snapshotTree(t, base)) {
				if !allowed[fsname.Key(p, disk)] {
					t.Errorf("the pull changed %s, which no row says it downloaded or deleted", p)
				}
			}

			// A real push writes nothing locally but the name map (and the local folder's
			// modification time, for it).
			e, base = invariantEnv(t, goos)
			before = snapshotTree(t, base)
			if _, err := e.run("--push", "--force", "-H"); err != nil {
				t.Logf("push: %v", err)
			}
			for _, p := range changed(before, snapshotTree(t, base)) {
				if p != root+"/.cld-sync" && p != root {
					t.Errorf("the push changed %s", p)
				}
			}
		})
	}
}

// actionField is an item's action.
func actionField(it output.ItemOutcome) any {
	for _, f := range it.Fields {
		if f.Name == FieldAction {
			return f.Value
		}
	}
	return nil
}

// A data loss of an earlier design, reproduced: two listed assets whose keys are ../v-café.txt, precomposed and
// decomposed, under macOS's rules. An earlier probe created a file named after the remote key
// in a folder under the local folder, so the ".." led to the user's own v-café.txt, which it
// emptied, in a dry run. Planning, a dry run and a real pull must leave it, and everything
// else, as it was.
func TestRegressionProbeEmptiedLocalFile(t *testing.T) {
	for _, flags := range [][]string{{"--pull", "--dry-run"}, {"--push", "--dry-run"}, {"--pull", "--dry-run", "--force"}, {"--pull", "-K"}} {
		e := newEnv(t, "fixed", map[string]string{"v-café.txt": "precious"})
		e.goos = "darwin"
		e.cloud.add(&fakeAsset{PublicID: "f/../v-café.txt", ResourceType: "raw", data: []byte("nfc")})
		e.cloud.add(&fakeAsset{PublicID: "f/../v-café.txt", ResourceType: "raw", data: []byte("nfd")})
		parent := filepath.Dir(e.root)
		before := snapshotTree(t, parent)
		_, _ = e.run(flags...)
		if diff := changed(before, snapshotTree(t, parent)); len(diff) != 0 {
			t.Errorf("%v changed %q", flags, diff)
		}
		if b, _ := os.ReadFile(filepath.Join(e.root, "v-café.txt")); string(b) != "precious" {
			t.Errorf("%v: v-café.txt holds %q", flags, b)
		}
	}
}

// countFS is the machine's file system, read only, counting every operation fsname makes.
type countFS struct {
	fsname.OS
	mu  sync.Mutex
	ops int
}

func (c *countFS) count() {
	c.mu.Lock()
	c.ops++
	c.mu.Unlock()
}

func (c *countFS) Lstat(p string) (fs.FileInfo, error) { c.count(); return c.OS.Lstat(p) }

func (c *countFS) ReadDir(p string) ([]fs.DirEntry, error) { c.count(); return c.OS.ReadDir(p) }

func (c *countFS) SameFile(a, b fs.FileInfo) bool { c.count(); return c.OS.SameFile(a, b) }

// Folding costs no disk access however many names the listing holds: 5,000 names in CJK,
// Cyrillic and Hangul (every letter non-ASCII), under macOS's rules (names compared by their
// canonical decomposition), plan in a dry run with no read through the injected file system
// and no write; the real pull makes one read per new file (the last check).
func TestFoldingCostIsLinear(t *testing.T) {
	const n = 5000
	e := newEnv(t, "fixed", map[string]string{"local.txt": "L"})
	for i := 0; i < n; i++ {
		name := string([]rune{0x4E00 + rune(i), 0x0410 + rune(i%32), 0xAC00 + rune(i%11172)})
		e.cloud.add(&fakeAsset{PublicID: "f/" + name, Format: "jpg", data: []byte{byte(i)}})
	}
	cfs := &countFS{}
	e.names = fsname.NewFS(cfs, "darwin")
	parent := filepath.Dir(e.root)
	before := snapshotTree(t, parent)
	res, err := e.run("--pull", "--dry-run")
	if err != nil {
		t.Fatal(err)
	}
	planned := 0
	for _, it := range res.Items {
		if actionField(it) == ActionWouldDownload {
			planned++
		}
	}
	if planned != n {
		t.Fatalf("%d downloads planned, want %d", planned, n)
	}
	if diff := changed(before, snapshotTree(t, parent)); len(diff) != 0 {
		t.Fatalf("the dry run changed %d paths", len(diff))
	}
	dry := cfs.ops
	t.Logf("dry run: %d file system operations for %d names", dry, n)
	if dry != 0 {
		t.Errorf("dry run: %d file system operations for %d names, want none (the platform's rule reads nothing)", dry, n)
	}
	e.names = fsname.NewFS(cfs, "darwin")
	cfs.ops = 0
	if _, err := e.run("--pull", "-K"); err != nil {
		t.Fatal(err)
	}
	t.Logf("pull: %d file system operations for %d new files", cfs.ops, n)
	if cfs.ops > n {
		t.Errorf("pull: %d file system operations for %d new files, want at most one each", cfs.ops, n)
	}
}
