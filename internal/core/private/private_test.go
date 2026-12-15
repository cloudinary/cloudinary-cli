package private_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private/privatetest"
)

// MkdirAll makes every missing folder private and leaves an existing one as it is, as
// os.MkdirAll(dir, 0o700) does on Unix.
func TestMkdirAll(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	existing := filepath.Join(base, "existing")
	if err := os.Mkdir(existing, 0o755); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(existing)
	if err != nil {
		t.Fatal(err)
	}
	deep := filepath.Join(existing, "a", "b")
	if err := private.MkdirAll(deep); err != nil {
		t.Fatal(err)
	}
	privatetest.Dir(t, filepath.Join(existing, "a"))
	privatetest.Dir(t, deep)
	if after, err := os.Stat(existing); err != nil || after.Mode() != before.Mode() {
		t.Errorf("the existing folder changed: %v, then %v (%v)", before.Mode(), after.Mode(), err)
	}
	if err := private.MkdirAll(deep); err != nil {
		t.Errorf("again: %v", err)
	}
	// Every folder one call creates is private in its own right (on Windows a protected list of
	// its own, not one inherited from the folder above it).
	tree := filepath.Join(base, "cld", "welcome", "inner")
	if err := private.MkdirAll(tree); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{filepath.Join(base, "cld"), filepath.Join(base, "cld", "welcome"), tree} {
		privatetest.Dir(t, d)
	}
	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := private.MkdirAll(filepath.Join(file, "sub")); err == nil {
		t.Error("a folder under a file was made")
	}
}

// CreateTemp names a file as os.CreateTemp does and creates it private; Restrict keeps it so.
func TestCreateTemp(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f, err := private.CreateTemp(dir, ".tmp-cld-*")
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Base(f.Name())
	if digits, ok := strings.CutPrefix(name, ".tmp-cld-"); !ok || digits == "" || strings.Trim(digits, "0123456789") != "" {
		t.Errorf("name %q", name)
	}
	if filepath.Dir(f.Name()) != dir {
		t.Errorf("made in %q, want %q", filepath.Dir(f.Name()), dir)
	}
	privatetest.File(t, f.Name())
	if _, err := f.WriteString("secret"); err != nil {
		t.Fatal(err)
	}
	if err := private.Restrict(f); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	privatetest.File(t, f.Name())
	if _, err := private.CreateTemp(dir, "a/b*"); err == nil {
		t.Error("a pattern with a separator was accepted")
	}
}

// CreateNew creates a private file and never opens one that exists.
func TestCreateNew(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), ".env")
	f, err := private.CreateNew(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("A=1\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	privatetest.File(t, p)
	if _, err := private.CreateNew(p); !errors.Is(err, fs.ErrExist) {
		t.Errorf("an existing file: %v", err)
	}
	if b, _ := os.ReadFile(p); string(b) != "A=1\n" {
		t.Errorf("content %q", b)
	}
}
