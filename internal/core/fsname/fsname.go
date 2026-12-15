// Package fsname answers which names a folder's file system keeps as one file: names that
// differ only in letter case (macOS and Windows by default) and names that differ only in
// Unicode normalisation, a precomposed "é" against "e" and a combining accent (macOS).
//
// Invariants (the package's tests, and the sync invariant tests in internal/commands/sync,
// check them):
//
//  1. Nothing here creates, writes, truncates, renames or removes anything on disk. Every
//     answer comes from reading (Lstat, ReadDir) or from a rule, so planning and dry runs that
//     use it change nothing, whatever names a remote listing holds.
//  2. Every disk access goes through FS, so tests count and simulate them.
//  3. What a folder folds costs no disk access at all (Detect is the platform's rule), and Key
//     is a pure function, linear in the length of the name, so grouping n names costs O(n) map
//     operations and no disk access. The only reads are OnDisk's, one lookup per file placed.
//
// Unicode normalisation cannot be found without creating a file, so it is decided by the
// platform's rule: macOS file systems (APFS, HFS+, in every variant) treat
// canonically equivalent names as one; Linux's native file systems and Windows' NTFS compare
// names as stored. A folder that breaks its platform's rule (an exFAT or SMB volume, say) is
// still never overwritten: the last check before a download is placed (sync's place, cld
// download's question) looks the name up on disk, read-only, and refuses to replace a file
// under another spelling.
package fsname

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// Folding is what a folder's file system treats as the same name.
type Folding struct {
	// Case: names that differ only in letter case are one file.
	Case bool
	// Unicode: names that differ only in Unicode normalisation (canonically equivalent) are
	// one file.
	Unicode bool
}

// FS is the read-only access fsname uses: nothing else touches the disk.
type FS interface {
	Lstat(name string) (fs.FileInfo, error)
	ReadDir(name string) ([]fs.DirEntry, error)
	// SameFile is os.SameFile for the FileInfos this FS returns.
	SameFile(a, b fs.FileInfo) bool
}

// OS is the machine's file system, read only.
type OS struct{}

// Lstat is os.Lstat.
func (OS) Lstat(name string) (fs.FileInfo, error) { return os.Lstat(name) }

// ReadDir is os.ReadDir.
func (OS) ReadDir(name string) ([]fs.DirEntry, error) { return os.ReadDir(name) }

// SameFile is os.SameFile.
func (OS) SameFile(a, b fs.FileInfo) bool { return os.SameFile(a, b) }

// FoldsUnicode is the platform rule for Unicode normalisation: true on macOS (darwin, ios).
func FoldsUnicode(goos string) bool { return goos == "darwin" || goos == "ios" }

// Detect is what a folder on goos folds, by the platform's rule alone, reading nothing:
// Unicode normalisation on macOS (FoldsUnicode). Case is left false: nothing in cld acts on
// it, because the letter case rule applies on every system (a test that needs to know whether
// this machine's disk folds case reads it with fsnametest.FoldsCase).
func Detect(goos string) Folding { return Folding{Unicode: FoldsUnicode(goos)} }

// Key is name as a file system folding f compares it: canonically decomposed (NFD) when f
// folds Unicode, then case-folded (each character replaced by the smallest of its simple case
// folding orbit, so Key(a) == Key(b) exactly when strings.EqualFold holds) when f folds case.
// Two names are one file on such a file system exactly when their keys are equal (up to the
// differences between the platform's own tables and Unicode's, which the last check before a
// write covers). Linear in the length of name; no disk access.
func Key(name string, f Folding) string {
	if f.Unicode {
		name = NFD(name)
	}
	if !f.Case {
		return name
	}
	var b strings.Builder
	b.Grow(len(name))
	for _, r := range name {
		low := r
		for g := unicode.SimpleFold(r); g != r; g = unicode.SimpleFold(g) {
			if g < low {
				low = g
			}
		}
		b.WriteRune(low)
	}
	return b.String()
}

// OnDisk is the name under which the folder holding path keeps the file path names, read only:
// base(path) itself when an entry is spelt exactly so, else the entry that is the same file
// (another spelling the file system folds to it), else the entry that differs only in letter
// case or normalisation (a file system that does not report stable file identities, such as
// some FUSE ones); "" when path names nothing. A name a file system folds in a way it cannot
// match is returned as given: the file is still found.
func OnDisk(fsys FS, path string) string {
	st, err := fsys.Lstat(path)
	if err != nil {
		return ""
	}
	base := filepath.Base(path)
	entries, err := fsys.ReadDir(filepath.Dir(path))
	if err != nil {
		return base
	}
	for _, e := range entries {
		if e.Name() == base {
			return base
		}
	}
	for _, e := range entries {
		if other, err := fsys.Lstat(filepath.Join(filepath.Dir(path), e.Name())); err == nil && fsys.SameFile(st, other) {
			return e.Name()
		}
	}
	all := Folding{Case: true, Unicode: true}
	for _, e := range entries {
		if Key(e.Name(), all) == Key(base, all) {
			return e.Name()
		}
	}
	return base
}

// Names answers Folding and OnDisk for one run. Use New, NewFS or Simulated.
type Names struct {
	fsys  FS
	goos  string
	fixed *Folding // Simulated: the answer for every folder
}

// New is a Names for a run on goos that reads the machine's file system.
func New(goos string) *Names { return NewFS(OS{}, goos) }

// NewFS is a Names that reads fsys (tests count or simulate the reads through it).
func NewFS(fsys FS, goos string) *Names {
	return &Names{fsys: fsys, goos: goos}
}

// Simulated is a Names for tests that answers as a disk folding f would, whatever this
// machine's does: every folder folds f, and the reads go through FoldingOS{f}, so OnDisk (the
// production code) finds entries as such a disk would. It writes nothing.
func Simulated(f Folding) *Names { return SimulatedDisk(f, f) }

// SimulatedDisk is Simulated with Folding answering plan for every folder while the disk folds
// disk: a disk that breaks its platform's rule (an exFAT or SMB volume), which only the last
// check before a write can catch.
func SimulatedDisk(plan, disk Folding) *Names {
	return &Names{fsys: FoldingOS{Fold: disk}, fixed: &plan}
}

// FoldingOS is the machine's file system, read only, looked up as a disk folding Fold would: a
// path that does not exist as spelt is found under an existing entry whose Key under Fold is
// the same, folder by folder. Tests use it to run the production code against a
// case-insensitive or normalisation-insensitive disk on any machine.
type FoldingOS struct{ Fold Folding }

// resolve is p spelt as the disk holds it, or p when nothing answers to it.
func (f FoldingOS) resolve(p string) string {
	if _, err := os.Lstat(p); err == nil {
		return p
	}
	parent := filepath.Dir(p)
	if parent == p {
		return p
	}
	parent = f.resolve(parent)
	base := filepath.Base(p)
	if entries, err := os.ReadDir(parent); err == nil {
		for _, e := range entries {
			if Key(e.Name(), f.Fold) == Key(base, f.Fold) {
				return filepath.Join(parent, e.Name())
			}
		}
	}
	return filepath.Join(parent, base)
}

// Lstat is os.Lstat of the entry p lands on.
func (f FoldingOS) Lstat(p string) (fs.FileInfo, error) { return os.Lstat(f.resolve(p)) }

// ReadDir is os.ReadDir of the folder p lands on.
func (f FoldingOS) ReadDir(p string) ([]fs.DirEntry, error) { return os.ReadDir(f.resolve(p)) }

// SameFile is os.SameFile.
func (FoldingOS) SameFile(a, b fs.FileInfo) bool { return os.SameFile(a, b) }

// Folding is what dir folds: Simulated's answer, else the platform's rule (Detect). It reads
// nothing.
func (n *Names) Folding(string) Folding {
	if n.fixed != nil {
		return *n.fixed
	}
	return Detect(n.goos)
}

// OnDisk is the name the file path names is kept under (the package function OnDisk), ""
// when path names nothing.
func (n *Names) OnDisk(path string) string { return OnDisk(n.fsys, path) }

// ReservedOnWindows reports whether Windows treats a file named name (one path segment) as a
// device rather than a file: CON, PRN, AUX, NUL, COM0 to COM9 and LPT0 to LPT9 (with the
// superscript digits ¹, ² and ³ too), CONIN$ and CONOUT$, in any letter case, alone or with any
// extension ("nul.jpg", "Com1.tar.gz"), trailing spaces ignored. Writing such a name writes to
// the device: the bytes are lost and the file never appears.
func ReservedOnWindows(name string) bool {
	stem := name
	if i := strings.IndexByte(stem, '.'); i >= 0 {
		stem = stem[:i]
	}
	stem = strings.ToUpper(strings.TrimRight(stem, " "))
	switch stem {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return true
	}
	if len(stem) < 4 || (stem[:3] != "COM" && stem[:3] != "LPT") {
		return false
	}
	switch rest := stem[3:]; rest {
	case "0", "1", "2", "3", "4", "5", "6", "7", "8", "9", "¹", "²", "³":
		return true
	}
	return false
}
