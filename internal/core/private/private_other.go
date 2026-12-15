//go:build !windows

package private

import "os"

// MkdirAll creates dir and any missing parents, each new folder mode 0700 (less the umask);
// existing folders are left as they are. It is os.MkdirAll(dir, 0o700).
func MkdirAll(dir string) error { return os.MkdirAll(dir, 0o700) }

// CreateTemp creates a new temporary file in dir, as os.CreateTemp does (mode 0600).
func CreateTemp(dir, pattern string) (*os.File, error) { return os.CreateTemp(dir, pattern) }

// CreateNew creates path for writing, mode 0600 (less the umask), failing when it exists.
func CreateNew(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
}

// Restrict makes f readable by its owner only: f.Chmod(0o600).
func Restrict(f *os.File) error { return f.Chmod(0o600) }
