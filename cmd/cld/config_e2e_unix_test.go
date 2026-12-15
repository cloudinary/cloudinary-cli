//go:build unix

package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestE2EConfigLockHeld holds the config lock from this process, as the old CLI's filelock does
// (an exclusive flock on config.json.lock), and runs a save with --lock-timeout 1: it waits
// inside the binary for about a second, then fails with IO (exit 10), leaving the file unchanged
// and no temporary file.
func TestE2EConfigLockHeld(t *testing.T) {
	if testing.Short() {
		t.Skip("built-binary test runs `go build`; skipped under -short")
	}
	ctx, cancel := context.WithTimeout(context.Background(), e2eTimeout)
	defer cancel()
	bin := buildCLD(ctx, t)
	home := t.TempDir()
	env := cfgE2EEnv(home)
	address := cfgAddress(cfgE2ESecret, "democloud", "http://127.0.0.1:9")
	if r := runCLD(ctx, t, bin, env, "config", "-n", "prod", address, "--no-check", "--store", "file"); r.code != 0 {
		t.Fatalf("first save: exit %d, stderr %q", r.code, r.stderr)
	}
	f, err := os.OpenFile(filepath.Join(home, "config.json.lock"), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	before := cfgState(t, home)
	names := func() []string {
		des, _ := os.ReadDir(home)
		var out []string
		for _, d := range des {
			out = append(out, d.Name())
		}
		return out
	}
	listing := names()
	start := time.Now()
	r := runCLD(ctx, t, bin, env, "config", "-n", "x", address, "--no-check", "--store", "file", "--lock-timeout", "1", "--json")
	took := time.Since(start)
	cfgNoSecret(t, "lock held", r, address)
	if r.code != 10 || r.stdout != "" || !strings.Contains(lastLine(r.stderr), `"code":"IO"`) || !strings.Contains(lastLine(r.stderr), "--lock-timeout") {
		t.Errorf("exit %d, stdout %q, stderr %q; want IO (10) naming --lock-timeout", r.code, r.stdout, r.stderr)
	}
	// The wait is the binary's own: the lower bound proves it waited for the timeout. The upper
	// bound only catches a wait that ignores --lock-timeout altogether; it is generous so a
	// loaded machine (a slow process start, a busy scheduler) cannot make it fail.
	if took < 900*time.Millisecond || took >= 30*time.Second {
		t.Errorf("returned after %v; want about 1 second (at least 0.9, under 30)", took)
	}
	if after := cfgState(t, home); after != before {
		t.Errorf("the config files changed:\n%s\nwas\n%s", after, before)
	}
	if got := names(); !slices.Equal(got, listing) {
		t.Errorf("directory %q, was %q (a temporary file left?)", got, listing)
	}
	t.Logf("with the lock held, cld config -n --lock-timeout 1 returned exit %d after %v", r.code, took.Round(time.Millisecond))
	// Once the lock is released, the same save works.
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	if r := runCLD(ctx, t, bin, env, "config", "-n", "x", address, "--no-check", "--store", "file", "--lock-timeout", "1"); r.code != 0 {
		t.Errorf("after release: exit %d, stderr %q", r.code, r.stderr)
	}
}
