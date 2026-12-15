package repotest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// recorder is a testing.TB that records Fatalf and Skipf instead of ending the test.
type recorder struct {
	testing.TB
	fatal, skip string
}

func (r *recorder) Helper() {}
func (r *recorder) Fatalf(format string, args ...any) {
	r.fatal = format
	panic(r)
}
func (r *recorder) Skipf(format string, args ...any) {
	r.skip = format
	panic(r)
}
func (r *recorder) Fatal(args ...any) { r.fatal = "fatal"; panic(r) }

func run(t *testing.T, root, path string) (r *recorder, data []byte) {
	r = &recorder{TB: t}
	defer func() {
		if v := recover(); v != nil && v != r {
			panic(v)
		}
	}()
	data = ReadInternal(r, root, path, "something")
	return r, data
}

func TestReadInternal(t *testing.T) {
	root := t.TempDir()
	present := filepath.Join(root, "a.txt")
	if err := os.WriteFile(present, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(root, "specs", "gone.md")

	// The public tree: no marker. A present file is read; a missing one skips.
	if r, data := run(t, root, present); string(data) != "x" || r.fatal != "" || r.skip != "" {
		t.Errorf("public, present: %q %+v", data, r)
	}
	if r, _ := run(t, root, missing); r.skip == "" || r.fatal != "" {
		t.Errorf("public, missing: want a skip, got %+v", r)
	}

	// The internal repository: the marker is at the root. A missing file fails.
	if err := os.WriteFile(filepath.Join(root, Marker), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !Internal(root) {
		t.Fatal("Internal is false with the marker present")
	}
	if r, _ := run(t, root, missing); r.fatal == "" || r.skip != "" || !strings.Contains(r.fatal, "moved") {
		t.Errorf("internal, missing: want a failure, got %+v", r)
	}
	if r, data := run(t, root, present); string(data) != "x" || r.fatal != "" {
		t.Errorf("internal, present: %q %+v", data, r)
	}
}
