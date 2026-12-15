package private_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private/privatetest"
)

// A file written into a folder whose DACL passes full control to Everyone down to what is
// created in it still ends up private, whether it is created there (CreateTemp, CreateNew),
// renamed into place over a file that inherited the broad DACL, or written in a new folder
// (MkdirAll) under it.
func TestPrivateUnderABroadFolder(t *testing.T) {
	t.Parallel()
	user, err := private.UserSID()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "shared")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	privatetest.SetDACL(t, dir, "D:P(A;OICI;FA;;;WD)(A;OICI;FA;;;"+user+")")

	// A file made the ordinary way here inherits Everyone: the folder really is broad.
	plain := filepath.Join(dir, "config.json")
	if err := os.WriteFile(plain, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if others, err := private.OtherReaders(plain); err != nil || !slices.Contains(others, "S-1-1-0") {
		t.Fatalf("a plain file in the folder: readers %v (%v), want Everyone among them", others, err)
	}

	tmp, err := private.CreateTemp(dir, ".tmp-cld-*")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tmp.WriteString(`{"a": "secret"}`); err != nil {
		t.Fatal(err)
	}
	if err := private.Restrict(tmp); err != nil {
		t.Fatal(err)
	}
	if err := tmp.Close(); err != nil {
		t.Fatal(err)
	}
	privatetest.File(t, tmp.Name())
	if err := os.Rename(tmp.Name(), plain); err != nil {
		t.Fatal(err)
	}
	privatetest.File(t, plain) // the rename kept the temporary file's DACL
	if others, err := private.OtherReaders(plain); err != nil || len(others) != 0 {
		t.Errorf("readers after the rename %v (%v)", others, err)
	}

	f, err := private.CreateNew(filepath.Join(dir, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	privatetest.File(t, f.Name())

	sub := filepath.Join(dir, "cld", "sync")
	if err := private.MkdirAll(sub); err != nil {
		t.Fatal(err)
	}
	privatetest.Dir(t, filepath.Join(dir, "cld"))
	privatetest.Dir(t, sub)
	// What another program creates inside a private folder inherits the private entries only.
	inner := filepath.Join(sub, "other.txt")
	if err := os.WriteFile(inner, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if others, err := private.OtherReaders(inner); err != nil || len(others) != 0 {
		t.Errorf("readers of a file made inside the private folder %v (%v)", others, err)
	}
}

// OtherReaders names exactly the accounts beyond the user, owner, SYSTEM and Administrators
// that can read a file, and AccountName names them.
func TestOtherReadersOfAFile(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	privatetest.Share(t, p)
	if others, err := private.OtherReaders(p); err != nil || !slices.Equal(others, []string{privatetest.SIDUsers}) {
		t.Errorf("readers %v (%v), want Users", others, err)
	}
	if name := private.AccountName(privatetest.SIDUsers); name == privatetest.SIDUsers || name == "" {
		t.Errorf("Users named %q", name)
	}
	if name := private.AccountName("not a SID"); name != "not a SID" {
		t.Errorf("not a SID named %q", name)
	}
}

// A real file's DACL read back: an entry that only lets Users change the list counts, and a
// NULL DACL (no list at all) counts as Everyone.
func TestOtherReadersOfAFileWayIn(t *testing.T) {
	t.Parallel()
	user, err := private.UserSID()
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	privatetest.SetDACL(t, p, "D:P(A;;FA;;;"+user+")(A;;WD;;;"+privatetest.SIDUsers+")")
	if others, err := private.OtherReaders(p); err != nil || !slices.Equal(others, []string{privatetest.SIDUsers}) {
		t.Errorf("WRITE_DAC: readers %v (%v), want Users", others, err)
	}
	privatetest.SetDACL(t, p, "D:NO_ACCESS_CONTROL")
	if others, err := private.OtherReaders(p); err != nil || !slices.Equal(others, []string{private.SIDEveryone}) {
		t.Errorf("NULL DACL: readers %v (%v), want Everyone", others, err)
	}
}
