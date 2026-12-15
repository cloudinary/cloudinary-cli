//go:build !windows

package privatetest

import (
	"os"
	"testing"
)

// File checks that path is a file only its owner can read: mode 0600.
func File(t testing.TB, path string) {
	t.Helper()
	check(t, path, 0o600)
}

// Dir checks that path is a folder only its owner can enter: mode 0700.
func Dir(t testing.TB, path string) {
	t.Helper()
	check(t, path, 0o700)
}

func check(t testing.TB, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Errorf("%s: %v", path, err)
		return
	}
	if info.Mode().Perm() != want {
		t.Errorf("%s: mode %v, want %04o", path, info.Mode().Perm(), want)
	}
}

// Share makes the file at path readable by other users: mode 0644.
func Share(t testing.TB, path string) {
	t.Helper()
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
}

// SharedWarning is how cld init's --env-file warning describes a file Share made readable.
func SharedWarning() string { return "can be read by other users (mode 0644)" }
