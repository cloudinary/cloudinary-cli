package privatetest_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private/privatetest"
)

// recorder is a testing.TB that records failures instead of failing the test.
type recorder struct {
	testing.TB
	failed []string
}

func (r *recorder) Helper() {}

func (r *recorder) Errorf(format string, args ...any) {
	r.failed = append(r.failed, fmt.Sprintf(format, args...))
}

func (r *recorder) Fatal(args ...any) { r.failed = append(r.failed, fmt.Sprint(args...)) }

func (r *recorder) Fatalf(format string, args ...any) { r.Errorf(format, args...) }

// expect runs check on path with a recorder and reports whether it failed as wanted.
func expect(t *testing.T, name string, check func(testing.TB, string), path string, fail bool) {
	t.Helper()
	r := &recorder{TB: t}
	check(r, path)
	if failed := len(r.failed) > 0; failed != fail {
		t.Errorf("%s: failed %v (%q), want %v", name, failed, r.failed, fail)
	}
}

// File and Dir pass what package private made and fail a file others can read, on every system.
func TestChecks(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "d")
	if err := private.MkdirAll(dir); err != nil {
		t.Fatal(err)
	}
	f, err := private.CreateNew(filepath.Join(dir, "f"))
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	expect(t, "private file", privatetest.File, f.Name(), false)
	expect(t, "private folder", privatetest.Dir, dir, false)
	expect(t, "a folder checked as a file", privatetest.File, dir, true)
	expect(t, "a file checked as a folder", privatetest.Dir, f.Name(), true)
	expect(t, "missing", privatetest.File, filepath.Join(dir, "absent"), true)
	privatetest.Share(t, f.Name())
	expect(t, "shared file", privatetest.File, f.Name(), true)
	if err := os.Remove(f.Name()); err != nil {
		t.Fatal(err)
	}
}
