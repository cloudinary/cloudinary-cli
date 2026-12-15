//go:build unix

package initcmd

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A FIFO (or any non-regular file) where git keeps a file makes the answer unknown at
// once: nothing blocks on it.
func TestGitIgnoredFIFOs(t *testing.T) {
	t.Parallel()
	for _, where := range []string{".gitignore", ".git/info/exclude", ".gitconfig", ".config/git/ignore", ".git/config", "dot-git-file"} {
		root := t.TempDir()
		home := t.TempDir()
		if where == "dot-git-file" {
			if err := syscall.Mkfifo(filepath.Join(root, ".git"), 0o600); err != nil {
				t.Fatal(err)
			}
		} else {
			_ = os.MkdirAll(filepath.Join(root, ".git", "info"), 0o700)
			base := root
			if where == ".gitconfig" || where == ".config/git/ignore" {
				base = home
			}
			p := filepath.Join(base, where)
			_ = os.MkdirAll(filepath.Dir(p), 0o700)
			if err := syscall.Mkfifo(p, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		done := make(chan ignoreState, 1)
		go func() { done <- gitIgnored(filepath.Join(root, ".env"), home, "") }()
		select {
		case got := <-done:
			if got != ignoreUnknown {
				t.Errorf("%s: %v, want unknown", where, got)
			}
		case <-time.After(5 * time.Second): // a hang is the failure this test catches
			t.Fatalf("%s: gitIgnored blocked on a FIFO", where)
		}
	}
}
