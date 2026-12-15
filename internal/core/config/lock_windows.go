package config

import (
	"errors"
	"os"
	"syscall"
	"unsafe"
)

// The Windows lock is the call filelock 4.x makes: LockFileEx, exclusive and failing at once,
// on the one byte at offset 0. It is written from filelock's source (_windows.py); this
// package's lock tests run on Windows in CI (the Go (Windows) job). Interoperation with the old
// CLI's own lock is not tested there (no Python with filelock on that job). It uses only the
// standard library's syscall package, so the module's requirements do not change.

var (
	modkernel32      = syscall.NewLazyDLL("kernel32.dll") // a KnownDLL: always the system copy
	procLockFileEx   = modkernel32.NewProc("LockFileEx")
	procUnlockFileEx = modkernel32.NewProc("UnlockFileEx")
)

const (
	lockfileFailImmediately = 0x00000001
	lockfileExclusiveLock   = 0x00000002
	errorLockViolation      = syscall.Errno(33)
	errorSharingViolation   = syscall.Errno(32)
	errorNotLocked          = syscall.Errno(158)
	fileFlagOpenReparse     = 0x00200000
	fileAttributeReparse    = 0x00000400
)

// openLockFile opens or creates the lock file, sharing read and write (as Python's os.open
// does) and refusing a reparse point (a symbolic link or junction), as filelock does.
func openLockFile(path string) (*os.File, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, lockOpenError(path, err)
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ|syscall.GENERIC_WRITE,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE, nil, syscall.OPEN_ALWAYS,
		syscall.FILE_ATTRIBUTE_NORMAL|fileFlagOpenReparse, 0)
	if err != nil {
		// A directory at the path also gives ERROR_ACCESS_DENIED: it never goes away by
		// waiting, so it fails at once, as opening it fails on Unix (EISDIR).
		if info, serr := os.Lstat(path); serr == nil && info.IsDir() {
			return nil, lockOpenError(path, syscall.EISDIR)
		}
		// A peer deleting the file as it releases, or holding it in a way that refuses us,
		// is contention: try again on the next round.
		if errors.Is(err, errorSharingViolation) || errors.Is(err, syscall.ERROR_ACCESS_DENIED) {
			return nil, errLockBusy
		}
		return nil, lockOpenError(path, err)
	}
	var info syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(h, &info); err != nil {
		_ = syscall.CloseHandle(h)
		return nil, lockOpenError(path, err)
	}
	if info.FileAttributes&fileAttributeReparse != 0 {
		_ = syscall.CloseHandle(h)
		return nil, lockIOError(path, "The lock file "+path+" is a symbolic link; cld does not follow it.")
	}
	return os.NewFile(uintptr(h), path), nil
}

func tryLock(f *os.File) error {
	var ol syscall.Overlapped
	r, _, err := procLockFileEx.Call(f.Fd(), lockfileExclusiveLock|lockfileFailImmediately, 0, 1, 0,
		uintptr(unsafe.Pointer(&ol)))
	if r != 0 {
		return nil
	}
	if errors.Is(err, errorLockViolation) {
		return errLockBusy
	}
	return lockIOError(f.Name(), "Could not lock "+f.Name()+".")
}

func unlockFile(f *os.File) error {
	var ol syscall.Overlapped
	r, _, err := procUnlockFileEx.Call(f.Fd(), 0, 1, 0, uintptr(unsafe.Pointer(&ol)))
	if r == 0 && !errors.Is(err, errorNotLocked) {
		return err
	}
	return nil
}

// removeOnRelease deletes the lock file after release, as filelock does on Windows. It fails,
// harmlessly, while another process has the file open.
func removeOnRelease(path string) { _ = os.Remove(path) }
