//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package config

import (
	"errors"
	"os"
	"syscall"
)

// openLockFile opens the lock file as filelock does: read-write, created 0644, never through
// a symbolic link, non-blocking (a lease on the file must not stall the open). A file this user
// cannot write is opened read-only, which flock accepts.
func openLockFile(path string) (*os.File, error) {
	flags := syscall.O_NOFOLLOW | syscall.O_NONBLOCK | syscall.O_CLOEXEC
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CREAT|flags, 0o644)
	if errors.Is(err, syscall.EACCES) {
		fd, err = syscall.Open(path, syscall.O_RDONLY|flags, 0)
	}
	if errors.Is(err, syscall.EINTR) {
		return nil, errLockBusy
	}
	if errors.Is(err, syscall.ELOOP) {
		return nil, lockIOError(path, "The lock file "+path+" is a symbolic link; cld does not follow it.")
	}
	if err != nil {
		return nil, lockOpenError(path, err)
	}
	return os.NewFile(uintptr(fd), path), nil
}

// tryLock makes one non-blocking attempt at an exclusive flock. Like filelock, it counts
// EACCES as contention, since some file systems report it.
func tryLock(f *os.File) error {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, syscall.EWOULDBLOCK), errors.Is(err, syscall.EAGAIN),
		errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EINTR):
		return errLockBusy
	}
	return lockIOError(f.Name(), "Could not lock "+f.Name()+".")
}

func unlockFile(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
}

// removeOnRelease does nothing: on Unix the old CLI leaves the lock file in place.
func removeOnRelease(string) {}
