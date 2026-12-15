package config

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private"
)

// The lock is the one the old CLI takes through Python's filelock: an exclusive lock on
// config.json.lock, flock on Unix and LockFileEx on byte 0 on Windows. The platform files
// provide openLockFile, tryLock, unlockFile and removeOnRelease.

// lockPoll is how often a held lock is tried again, as filelock does.
const lockPoll = 50 * time.Millisecond

// errLockBusy is what tryLock returns when another holder has the lock.
var errLockBusy = errors.New("lock held elsewhere")

// acquireLock takes the exclusive lock on the lock file at path, creating it (and its parent
// directory, 0700) when missing. It tries every 50 ms until it gets the lock, timeout has passed
// or ctx is done; timeout <= 0 tries once. Time is counted by the sleeps it asks for, so sleep
// is the only clock and a test can pass a fake one. When the lock file was removed or replaced
// while it waited, it opens the new file and tries again. release unlocks and closes the file;
// it leaves the file in place on Unix and removes it on Windows, as filelock does.
func acquireLock(ctx context.Context, path string, timeout time.Duration, sleep func(time.Duration)) (release func() error, err error) {
	if err := private.MkdirAll(filepath.Dir(path)); err != nil {
		return nil, lockIOError(path, "Could not create the directory of "+configPathOf(path)+".")
	}
	var waited time.Duration
	var f *os.File
	defer func() {
		if err != nil && f != nil {
			_ = f.Close()
		}
	}()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if f == nil {
			if f, err = openLockFile(path); err != nil {
				f = nil
				if !errors.Is(err, errLockBusy) {
					return nil, err
				}
			}
		}
		if f != nil {
			err = tryLock(f)
			switch {
			case err == nil:
				if sameLockFile(f, path) {
					locked := f
					return func() error {
						uerr := unlockFile(locked)
						cerr := locked.Close()
						removeOnRelease(path)
						return errors.Join(uerr, cerr)
					}, nil
				}
				// Replaced or removed while we waited: our lock is on a file nobody else
				// will open. Drop it and lock the file now at path.
				_ = unlockFile(f)
				_ = f.Close()
				f = nil
				continue
			case errors.Is(err, errLockBusy):
			default:
				return nil, err
			}
		}
		if waited >= timeout {
			return nil, lockTimeoutError(path)
		}
		step := min(lockPoll, timeout-waited)
		sleep(step)
		waited += step
	}
}

// sameLockFile reports whether f is still the file at path.
func sameLockFile(f *os.File, path string) bool {
	held, err := f.Stat()
	if err != nil {
		return false
	}
	now, err := os.Lstat(path)
	if err != nil {
		return false
	}
	return os.SameFile(held, now)
}

func configPathOf(lockPath string) string { return strings.TrimSuffix(lockPath, ".lock") }

func lockTimeoutError(lockPath string) *clierr.Error {
	e := clierr.New(clierr.IO, "Another Cloudinary CLI process is using "+configPathOf(lockPath)+".")
	e.Fix = "Run the command again, or raise the wait with --lock-timeout <seconds>."
	return e
}

func lockIOError(lockPath, msg string) *clierr.Error {
	e := clierr.New(clierr.IO, msg)
	e.Fix = "Check that " + filepath.Dir(lockPath) + " is a directory you can write to; cld did not change " + configPathOf(lockPath) + "."
	return e
}

// lockOpenError is the IO error for a lock file that cannot be opened.
func lockOpenError(lockPath string, err error) *clierr.Error {
	if errors.Is(err, fs.ErrPermission) {
		return lockIOError(lockPath, "Could not open the lock file "+lockPath+": permission denied.")
	}
	return lockIOError(lockPath, "Could not open the lock file "+lockPath+".")
}

// sleepCtx returns a sleep that ends early when ctx is done.
func sleepCtx(ctx context.Context) func(time.Duration) {
	return func(d time.Duration) {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-t.C:
		case <-ctx.Done():
		}
	}
}
