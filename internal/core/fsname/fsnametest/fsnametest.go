// Package fsnametest is test support for code that depends on how a disk treats names: whether
// this machine's disk keeps names that differ only in letter case as one file, found by
// reading only. cld itself never asks (its letter case rule applies on every system), so this
// lives outside the product.
package fsnametest

import (
	"errors"
	"io/fs"
	"path/filepath"
	"unicode"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/fsname"
)

// FoldsCase reports whether dir's file system keeps names that differ only in letter case as
// one file, by reading: an entry of dir (else dir's own name in its parent, and so on up) is
// looked up under another spelling of one letter; found, and not listed as an entry of its
// own, means it folds; not found, or listed (two files), means it does not. It costs at most a
// few reads in all. When no name on the way up to the root has a letter, the answer
// is true ("may fold"). Tests use it to know what this machine's disk does with two spellings;
// cld itself never needs it (its letter case rule applies on every system).
func FoldsCase(fsys fsname.FS, dir string) bool {
	dir = existing(fsys, dir)
	if entries, err := fsys.ReadDir(dir); err == nil {
		for _, e := range entries {
			if other, ok := otherCase(e.Name()); ok {
				return sameEntry(fsys, dir, other, entries)
			}
		}
	}
	for {
		parent := filepath.Dir(dir)
		if parent == dir {
			return true
		}
		if other, ok := otherCase(filepath.Base(dir)); ok {
			entries, err := fsys.ReadDir(parent)
			if err != nil {
				return true // cannot tell: "may fold"
			}
			return sameEntry(fsys, parent, other, entries)
		}
		dir = parent
	}
}

// sameEntry reports whether the spelling other of dir's entry name lands on that entry, from
// dir's listing (entries) and one lookup: other not found means no; found and listed as an
// entry of its own means two files, no; found but not listed means the disk folded the lookup
// onto an existing entry, yes. The listing decides, not os.SameFile, so a disk that reports no
// stable file identities (some FUSE file systems) answers right too.
func sameEntry(fsys fsname.FS, dir, other string, entries []fs.DirEntry) bool {
	if _, err := fsys.Lstat(filepath.Join(dir, other)); err != nil {
		return false
	}
	for _, e := range entries {
		if e.Name() == other {
			return false
		}
	}
	return true
}

// otherCase is name with its first letter that has another case spelt in that case.
func otherCase(name string) (string, bool) {
	for i, r := range name {
		if f := unicode.SimpleFold(r); f != r {
			return name[:i] + string(f) + name[i+len(string(r)):], true
		}
	}
	return "", false
}

// existing is dir made absolute, or its nearest existing ancestor.
func existing(fsys fsname.FS, dir string) string {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	for {
		if _, err := fsys.Lstat(dir); err == nil || !errors.Is(err, fs.ErrNotExist) {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return dir
		}
		dir = parent
	}
}
