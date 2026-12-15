package config

import (
	"os"
	"time"
)

// On Windows a file cannot be renamed over while another process has it open: a cld run (or the
// old CLI) reading config.json, which takes no lock, or a virus scanner or indexer looking at a
// file just written, makes the rename fail with ERROR_ACCESS_DENIED or
// ERROR_SHARING_VIOLATION until it closes the file, which it does within moments. A write holds
// the lock, so no other write can come between; it tries the rename again for a short while
// rather than failing a save that another program's read happened to overlap. This is what the
// Go command itself does for its own files on Windows (cmd/go/internal/robustio).
//
// Reads have the mirror problem: a read that opens the file while another process is renaming
// over it gets ERROR_SHARING_VIOLATION (the rename holds the file for deletion). A read opens the
// file sharing deletion (openRead), so it does not collide with a rename in the first place,
// and tries again in the same bounded way when it still meets one (openRegular). Off Windows
// nothing is busy (renameBusyFor and openBusyFor are 0): every error is returned at once, as
// before.

// replaceRetryFor bounds how long an operation refused because another process has the file
// open is tried again.
const replaceRetryFor = 2 * time.Second

// deniedRetryFor bounds how long a read refused with ERROR_ACCESS_DENIED is tried again. A file
// that is being replaced is briefly in a "delete pending" state that refuses an open that way;
// it ends when the last handle on the old file closes, within milliseconds. A file this user
// simply cannot read is refused the same way, and every command reads the config, so the wait
// is kept short: 200 ms, ten tries, rather than the 2 s a rename gets.
const deniedRetryFor = 200 * time.Millisecond

// replaceStep is the wait between two tries.
const replaceStep = 20 * time.Millisecond

// retryBusy runs op, and while it fails with an error busyFor gives a time for (how long that
// error may be waited out; 0: not at all), runs it again every replaceStep until that much has
// been waited in all; any other error, or the last busy one, is returned. Time is counted by
// the sleeps asked for, so sleep (nil: time.Sleep) is the only clock.
func retryBusy(op func() error, busyFor func(error) time.Duration, sleep func(time.Duration)) error {
	if sleep == nil {
		sleep = time.Sleep
	}
	var waited time.Duration
	for {
		err := op()
		if err == nil || waited >= busyFor(err) {
			return err
		}
		sleep(replaceStep)
		waited += replaceStep
	}
}

// replaceFile renames oldpath over newpath with rename, tried again while busy (retryBusy).
func replaceFile(rename func(oldpath, newpath string) error, oldpath, newpath string,
	busyFor func(error) time.Duration, sleep func(time.Duration)) error {
	return retryBusy(func() error { return rename(oldpath, newpath) }, busyFor, sleep)
}

// openSleep is the wait between two tries of openRegular; tests replace it.
var openSleep = time.Sleep

// openRegular opens path for reading only when it is a regular file, a link to one included:
// it stats first, so a FIFO, device, socket or directory is refused at once rather than
// opened (opening a FIFO blocks until a writer appears). A missing file is fs.ErrNotExist, at
// once. On Windows a stat or open refused as busy (another process replacing the file) is tried
// again (retryBusy, openBusyFor).
func openRegular(path string) (*os.File, error) {
	var f *os.File
	err := retryBusy(func() error {
		var err error
		f, err = openRegularOnce(path)
		return err
	}, openBusyFor, openSleep)
	return f, err
}

// openRegularOnce is one try of openRegular.
func openRegularOnce(path string) (*os.File, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errNotRegular
	}
	return openRead(path)
}
