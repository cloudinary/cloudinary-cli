package config

import (
	"errors"
	"os"
	"syscall"
	"time"
)

// renameBusyFor is how long a rename that failed with err may be tried again (retryBusy): while
// another process has the file open, the rename is refused with ERROR_ACCESS_DENIED or
// ERROR_SHARING_VIOLATION, for up to replaceRetryFor; any other error, not at all.
func renameBusyFor(err error) time.Duration {
	if errors.Is(err, syscall.ERROR_ACCESS_DENIED) || errors.Is(err, errorSharingViolation) {
		return replaceRetryFor
	}
	return 0
}

// openBusyFor is the same for a stat or open: ERROR_SHARING_VIOLATION (a rename over the file
// under way) for up to replaceRetryFor, ERROR_ACCESS_DENIED (a replaced file pending deletion,
// or a file the user cannot read) for only deniedRetryFor.
func openBusyFor(err error) time.Duration {
	switch {
	case errors.Is(err, errorSharingViolation):
		return replaceRetryFor
	case errors.Is(err, syscall.ERROR_ACCESS_DENIED):
		return deniedRetryFor
	}
	return 0
}

// longPath is the length from which a path may need the \\?\ prefix on Windows (MAX_PATH less
// room for a file name, as os does).
const longPath = 248

// openRead opens path for reading as os.Open does, but sharing deletion too, so a read never
// stops another process renaming a new file over this one, nor collides with that rename.
func openRead(path string) (*os.File, error) {
	if len(path) >= longPath {
		// os.Open knows how to reach a path this long (it adds the \\?\ prefix); a read of it
		// that meets a rename is tried again instead (openRegular).
		return os.Open(path)
	}
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE, nil,
		syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(h), path), nil
}
