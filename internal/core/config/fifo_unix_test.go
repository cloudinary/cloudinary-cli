//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package config

import (
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// A FIFO in place of config.json or cld-profiles.json is IO at once: opening one for reading
// would block until a writer came. Each read runs in a goroutine so a regression fails the test
// instead of hanging it.
func TestReadsRefuseAFIFO(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg, profiles := filepath.Join(dir, FileName), filepath.Join(dir, ProfilesFileName)
	for _, p := range []string{cfg, profiles} {
		if err := syscall.Mkfifo(p, 0o600); err != nil {
			t.Skipf("no FIFO here: %v", err)
		}
	}
	store := &Store{Path: cfg}
	for name, read := range map[string]func() error{
		"Load":         func() error { _, err := Load(cfg); return err },
		"Store.Read":   func() error { _, err := store.Read(); return err },
		"LoadProfiles": func() error { _, err := LoadProfiles(profiles); return err },
		"Resolve": func() error {
			_, err := Resolve(Inputs{Getenv: env(map[string]string{"CLOUDINARY_HOME": dir})})
			return err
		},
	} {
		done := make(chan error, 1)
		go func() { done <- read() }()
		select {
		case err := <-done:
			e := assertCode(t, err, clierr.IO)
			if name != "Resolve" && !strings.Contains(e.Message, "not a regular file") {
				t.Errorf("%s: %q", name, e.Message)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s blocked on a FIFO", name)
		}
	}
}
