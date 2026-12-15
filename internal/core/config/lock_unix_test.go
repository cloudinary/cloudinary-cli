//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package config

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// fakeSleep records the waits asked for and runs hook (if any) at each, never sleeping.
type fakeSleep struct {
	total time.Duration
	calls int
	hook  func(n int)
}

func (f *fakeSleep) sleep(d time.Duration) {
	f.calls++
	f.total += d
	if f.hook != nil {
		f.hook(f.calls)
	}
}

func noSleep(t *testing.T) func(time.Duration) {
	return func(time.Duration) { t.Error("slept") }
}

func mustAcquire(t *testing.T, path string) func() error {
	t.Helper()
	release, err := acquireLock(context.Background(), path, 0, noSleep(t))
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	return release
}

func TestLockTimeout(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "sub", "dir")
	path := filepath.Join(dir, "config.json.lock")
	release := mustAcquire(t, path) // creates the directory
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("directory: %v %v", info, err)
	}

	fs := &fakeSleep{}
	_, err := acquireLock(context.Background(), path, 1*time.Second+20*time.Millisecond, fs.sleep)
	e := assertCode(t, err, clierr.IO)
	want := "Another Cloudinary CLI process is using " + filepath.Join(dir, "config.json") + "."
	if e.Message != want || e.Fix != "Run the command again, or raise the wait with --lock-timeout <seconds>." {
		t.Errorf("error = %q / %q", e.Message, e.Fix)
	}
	if fs.total != 1*time.Second+20*time.Millisecond || fs.calls != 21 {
		t.Errorf("waited %v in %d sleeps", fs.total, fs.calls)
	}

	// Zero timeout: one try, no sleep.
	if _, err := acquireLock(context.Background(), path, 0, noSleep(t)); err == nil {
		t.Fatal("acquired a held lock")
	}

	if err := release(); err != nil {
		t.Fatal(err)
	}
	release2 := mustAcquire(t, path)
	if err := release2(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(path)
	if err != nil || info.Size() != 0 || !info.Mode().IsRegular() || info.Mode().Perm()&^0o644 != 0 {
		t.Errorf("lock file after release: %v %v", info, err)
	}
}

func TestLockWaitsThenGets(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config.json.lock")
	release := mustAcquire(t, path)
	fs := &fakeSleep{hook: func(n int) {
		if n == 3 {
			_ = release()
		}
	}}
	release2, err := acquireLock(context.Background(), path, time.Second, fs.sleep)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = release2() }()
	if fs.calls != 3 {
		t.Errorf("sleeps = %d", fs.calls)
	}
}

func TestLockContextCancelled(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config.json.lock")
	release := mustAcquire(t, path)
	defer func() { _ = release() }()
	ctx, cancel := context.WithCancel(context.Background())
	fs := &fakeSleep{hook: func(n int) {
		if n == 2 {
			cancel()
		}
	}}
	_, err := acquireLock(ctx, path, time.Hour, fs.sleep)
	if !errors.Is(err, context.Canceled) || fs.calls != 2 {
		t.Errorf("err = %v after %d sleeps", err, fs.calls)
	}
	if _, err := acquireLock(ctx, path, time.Hour, fs.sleep); !errors.Is(err, context.Canceled) {
		t.Errorf("already cancelled: %v", err)
	}
}

// A holder that removes the lock file as it releases (as filelock does on Windows) must not
// leave the waiter holding a lock on a file nobody else opens.
func TestLockFileReplacedWhileWaiting(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config.json.lock")
	release := mustAcquire(t, path)
	fs := &fakeSleep{hook: func(n int) {
		if n == 1 {
			if err := os.Remove(path); err != nil {
				t.Error(err)
			}
			_ = release()
		}
	}}
	release2, err := acquireLock(context.Background(), path, time.Second, fs.sleep)
	if err != nil {
		t.Fatal(err)
	}
	// The waiter holds the file now at path: a third party cannot lock it.
	if _, err := acquireLock(context.Background(), path, 0, noSleep(t)); err == nil {
		t.Fatal("a third acquire got the lock: the waiter locked the removed file")
	}
	if err := release2(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("lock file missing after release: %v", err)
	}
}

func TestLockRefusesSymlink(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	path := filepath.Join(dir, "config.json.lock")
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	_, err := acquireLock(context.Background(), path, 0, noSleep(t))
	e := assertCode(t, err, clierr.IO)
	if !strings.Contains(e.Message, "symbolic link") {
		t.Errorf("message = %q", e.Message)
	}
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("symlink target was created: %v", err)
	}
}

// pyHolder starts the filelock helper holding the lock at path, and returns a function that
// makes it release.
func pyHolder(t *testing.T, py, path string) (release func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	cmd := exec.CommandContext(ctx, py, "-I", filepath.Join("testdata", "pylock.py"), "hold", path)
	cmd.Env = pythonEnv("")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(stdout)
	if !lines.Scan() || lines.Text() != "locked" {
		cancel()
		t.Fatalf("python did not lock: %q", lines.Text())
	}
	return func() {
		defer cancel()
		_, _ = stdin.Write([]byte("\n"))
		if !lines.Scan() || lines.Text() != "released" {
			t.Errorf("python did not release: %q", lines.Text())
		}
		if err := cmd.Wait(); err != nil {
			t.Errorf("python: %v", err)
		}
	}
}

func pyTry(t *testing.T, py, path string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, py, "-I", filepath.Join("testdata", "pylock.py"), "try", path)
	cmd.Env = pythonEnv("")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("python: %v", err)
	}
	return strings.TrimSpace(string(out))
}

// TestLockInteropWithFilelock checks the lock against the old CLI's lock library, both ways.
// Skipped when no Python with filelock is available (see python_test.go).
func TestLockInteropWithFilelock(t *testing.T) {
	py := pythonWithFilelock(t)
	path := filepath.Join(t.TempDir(), "config.json.lock")

	pyRelease := pyHolder(t, py, path)
	_, err := acquireLock(context.Background(), path, 0, noSleep(t))
	_ = assertCode(t, err, clierr.IO)
	pyRelease()
	release := mustAcquire(t, path)

	if got := pyTry(t, py, path); got != "timeout" {
		t.Errorf("python with the Go lock held: %q, want timeout", got)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if got := pyTry(t, py, path); got != "acquired" {
		t.Errorf("python after the Go release: %q, want acquired", got)
	}
}
