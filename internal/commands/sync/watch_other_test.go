//go:build !linux

package synccmd

import "testing"

// watchTree has no kernel watch on this system (inotify is Linux's): it reports nothing, and
// the no-write invariant rests on the injected file system's record and the tree snapshot
// (folders' modification times included, which show a file created and removed again).
func watchTree(t *testing.T, _ ...string) func() []string {
	t.Helper()
	return func() []string { return nil }
}
