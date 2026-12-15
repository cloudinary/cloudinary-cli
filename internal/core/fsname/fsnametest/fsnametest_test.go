package fsnametest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/fsname"
)

// FoldsCase reads the answer from the disk, on a case-insensitive and a case-sensitive one
// (both simulated, so both branches run on every machine): through an entry of the folder,
// through the folder's own name when it is empty, and through an ancestor when the folder does
// not exist yet. Only a fixed handful of reads, never one per entry.
func TestFoldsCase(t *testing.T) {
	for _, c := range []struct {
		name  string
		paths []string
		dir   string
	}{
		{"an entry of the folder", []string{"/r/p/x.jpg", "/r/p/1.jpg"}, "/r/p"},
		{"the folder's own name", []string{"/r/Pics/"}, "/r/Pics"},
		{"a folder not created yet", []string{"/r/Pics/"}, "/r/Pics/new/deeper"},
		{"names with no letters up to an ancestor's", []string{"/Root/1/2/"}, "/Root/1/2"},
	} {
		for _, fold := range []bool{true, false} {
			m := NewMemFS(fsname.Folding{Case: fold}, c.paths...)
			if got := FoldsCase(m, c.dir); got != fold {
				t.Errorf("%s, case-insensitive %v: FoldsCase %v", c.name, fold, got)
			}
			if m.Total() > 12 {
				t.Errorf("%s: %v reads", c.name, m.Ops)
			}
		}
	}
	// No name with a letter up to the root: "may fold".
	if m := NewMemFS(fsname.Folding{}, "/1/2/"); !FoldsCase(m, "/1/2") {
		t.Error("no letters: not reported as may fold")
	}
	// Two spellings that are two files: case-sensitive, whatever the lookup finds.
	if m := NewMemFS(fsname.Folding{}, "/r/a.jpg", "/r/A.jpg"); FoldsCase(m, "/r") {
		t.Error("a.jpg and A.jpg are two files")
	}
}

// On this machine's disk FoldsCase agrees with what the disk then does with two spellings.
func TestFoldsCaseThisDisk(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "x.jpg"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := os.Stat(filepath.Join(dir, "X.jpg"))
	if got := FoldsCase(fsname.OS{}, dir); got != (err == nil) {
		t.Errorf("FoldsCase %v; X.jpg found: %v", got, err == nil)
	}
	if FoldsCase(fsname.OS{}, filepath.Join(dir, "missing", "deeper")) != (err == nil) {
		t.Error("a missing folder answers differently from its parent")
	}
}
