package fsnametest

import (
	"io/fs"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/fsname"
)

// MemFS is an in-memory, read-only file system for tests: folders and files by absolute
// "/"-path, looked up as a file system folding fold would (a case-insensitive disk on any
// machine), with every operation counted.
type MemFS struct {
	fold  fsname.Folding
	paths map[string]bool // path → is a folder
	Ops   map[string]int
}

// NewMemFS holds paths (a trailing "/" makes a folder), looked up as a disk folding fold.
func NewMemFS(fold fsname.Folding, paths ...string) *MemFS {
	m := &MemFS{fold: fold, paths: map[string]bool{"/": true}, Ops: map[string]int{}}
	for _, p := range paths {
		dir := strings.HasSuffix(p, "/")
		p = path.Clean(p)
		for d := path.Dir(p); d != "/"; d = path.Dir(d) {
			m.paths[d] = true
		}
		m.paths[p] = dir
	}
	return m
}

// resolve is the stored path p names, folding as m.fold says. A volume name is dropped: on
// Windows, filepath.Abs makes "/r/p" into D:\r\p, which names the same stored "/r/p".
func (m *MemFS) resolve(p string) (string, bool) {
	p = path.Clean(filepath.ToSlash(p[len(filepath.VolumeName(p)):]))
	if _, ok := m.paths[p]; ok {
		return p, true
	}
	for q := range m.paths {
		if fsname.Key(q, m.fold) == fsname.Key(p, m.fold) {
			return q, true
		}
	}
	return "", false
}

type memInfo struct {
	name string
	dir  bool
	id   string
}

func (i memInfo) Name() string { return i.name }
func (memInfo) Size() int64    { return 0 }
func (i memInfo) Mode() fs.FileMode {
	if i.dir {
		return fs.ModeDir | 0o755
	}
	return 0o644
}
func (memInfo) ModTime() time.Time { return time.Time{} }
func (i memInfo) IsDir() bool      { return i.dir }
func (i memInfo) Sys() any         { return i.id }

// Lstat counts and looks p up.
func (m *MemFS) Lstat(p string) (fs.FileInfo, error) {
	m.Ops["Lstat"]++
	q, ok := m.resolve(p)
	if !ok {
		return nil, &fs.PathError{Op: "lstat", Path: p, Err: fs.ErrNotExist}
	}
	return memInfo{name: path.Base(p), dir: m.paths[q], id: q}, nil
}

// ReadDir counts and lists p.
func (m *MemFS) ReadDir(p string) ([]fs.DirEntry, error) {
	m.Ops["ReadDir"]++
	q, ok := m.resolve(p)
	if !ok {
		return nil, &fs.PathError{Op: "readdir", Path: p, Err: fs.ErrNotExist}
	}
	var out []fs.DirEntry
	for c, dir := range m.paths {
		if c != "/" && path.Dir(c) == q {
			out = append(out, fs.FileInfoToDirEntry(memInfo{name: path.Base(c), dir: dir, id: c}))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name() < out[j].Name() })
	return out, nil
}

// SameFile counts and compares identities.
func (m *MemFS) SameFile(a, b fs.FileInfo) bool {
	m.Ops["SameFile"]++
	return a.Sys() == b.Sys()
}

// Total is the number of operations made.
func (m *MemFS) Total() int { return m.Ops["Lstat"] + m.Ops["ReadDir"] + m.Ops["SameFile"] }
