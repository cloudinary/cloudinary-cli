// Package repotest lets a test check the code against a file that only the internal
// repository has (a spec, a contract, a release page), and tell a missing file that is an error
// from one that is expected.
//
// The public tree is exported from the internal repository without those files. There such a
// test skips, saying so. In the internal repository a missing file is a failure, so renaming
// or moving the file the test reads cannot turn the test into a silent skip.
package repotest

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// Marker is a file at the root of the internal repository, with no other purpose, that the
// public export never carries (scripts/export_public.py refuses to export it, and its tests
// check the manifest never lists it). Its presence means "internal".
const Marker = ".internal-repository"

// Internal reports whether root, the repository root as seen from the test's package
// directory, is the internal repository.
func Internal(root string) bool {
	_, err := os.Stat(filepath.Join(root, Marker))
	return err == nil
}

// ReadInternal returns the bytes of the file at path, relative to the test's package directory.
// When the file does not exist it fails the test in the internal repository, and skips it
// in the public tree, naming the file and what goes unchecked. root is the repository root, as
// seen from the package directory.
func ReadInternal(t testing.TB, root, path, unchecked string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		if Internal(root) {
			t.Fatalf("%s is missing from the internal repository (%s is at its root): it was moved "+
				"or renamed; point the test at its new place. Unchecked: %s", path, Marker, unchecked)
		}
		t.Skipf("%s is not in this tree (the public export leaves it out): %s is not checked", path, unchecked)
	}
	if err != nil {
		t.Fatal(err)
	}
	return data
}
