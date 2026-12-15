package config

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private"
)

// DefaultLockTimeout is how long a write waits for another process holding the lock.
const DefaultLockTimeout = 5 * time.Second

// Store reads and writes the old CLI's config file. Reads take no lock and write nothing;
// Update locks, re-reads, applies one change and replaces the file atomically.
type Store struct {
	// Path is the config.json file; its lock is Path + ".lock".
	Path string
	// LockTimeout bounds the wait for the lock; zero or less tries once.
	LockTimeout time.Duration

	// For tests: sleep replaces the real wait between lock attempts, rename the final rename,
	// now the clock that decides which temporary files are stale, and replaceSleep the wait
	// before a rename is tried again (replaceFile).
	sleep        func(time.Duration)
	rename       func(oldpath, newpath string) error
	now          func() time.Time
	replaceSleep func(time.Duration)
}

// tempPrefix starts the name of the temporary file a write renames over the config file;
// os.CreateTemp puts decimal digits after it.
const tempPrefix = ".tmp-cld-"

// StaleTempAge is how old a temporary file of an earlier write must be before a write removes
// it: one whose process was killed between writing it and the rename. Each is a full copy of
// the file, secrets included.
const StaleTempAge = time.Hour

// NewStore returns a Store for the config file at Path(getenv, homeDir), with the default lock
// timeout.
func NewStore(getenv func(string) string, homeDir string) *Store {
	return &Store{Path: Path(getenv, homeDir), LockTimeout: DefaultLockTimeout}
}

func (s *Store) lockPath() string { return s.Path + ".lock" }

// SetRename replaces the rename that puts a written file in place; nil restores os.Rename. It
// is for tests in other packages, to make one write fail.
func (s *Store) SetRename(fn func(oldpath, newpath string) error) { s.rename = fn }

// Read returns the file's members. It takes no lock, creates nothing and writes nothing. A
// missing file or directory is an empty Doc.
func (s *Store) Read() (*Doc, error) {
	if s.Path == "" {
		return newDoc(), nil
	}
	return s.read()
}

func (s *Store) read() (*Doc, error) {
	fh, err := openRegular(s.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return newDoc(), nil
	}
	if errors.Is(err, errNotRegular) {
		return nil, notRegular(s.Path)
	}
	if err != nil {
		return nil, unreadable(s.Path)
	}
	defer func() { _ = fh.Close() }()
	data, err := io.ReadAll(io.LimitReader(fh, MaxFileBytes+1))
	if err != nil {
		return nil, unreadable(s.Path)
	}
	if len(data) > MaxFileBytes {
		e := clierr.New(clierr.IO, "The saved configurations file "+s.Path+" is larger than 1 MiB.")
		e.Fix = "Check that " + s.Path + " is the saved configurations file of the Cloudinary CLI, a small JSON object of names to cloudinary:// addresses; cld did not change it."
		return nil, e
	}
	return parseDoc(s.Path, data)
}

// Update changes the file. It creates the directory (0700) if missing, takes the lock (waiting
// up to LockTimeout), re-reads the file under it and calls fn. When fn returns an error or
// changed == false nothing is written. Otherwise the Doc's bytes go to a temporary file (0600)
// in the same directory, which is flushed to disk and renamed over the file. The lock is
// released on every path; the temporary file is removed on any failure.
func (s *Store) Update(ctx context.Context, fn func(d *Doc) (changed bool, err error)) error {
	return s.locked(ctx, func(dir string) error {
		d, err := s.read()
		if err != nil {
			return err
		}
		changed, err := fn(d)
		if err != nil || !changed {
			return err
		}
		return s.write(dir, s.Path, d.Bytes())
	})
}

// locked creates the directory (0700) if missing, takes the lock (waiting up to LockTimeout),
// runs fn with the directory and releases the lock on every path.
func (s *Store) locked(ctx context.Context, fn func(dir string) error) error {
	if s.Path == "" {
		e := clierr.New(clierr.IO, "The home directory for the saved configurations file could not be found.")
		e.Fix = "Set CLOUDINARY_HOME to the directory that holds config.json."
		return e
	}
	dir := filepath.Dir(s.Path)
	if err := private.MkdirAll(dir); err != nil {
		return writeError(s.Path, "Could not create the directory "+dir+".")
	}
	sleep := s.sleep
	if sleep == nil {
		sleep = sleepCtx(ctx)
	}
	release, err := acquireLock(ctx, s.lockPath(), s.LockTimeout, sleep)
	if err != nil {
		return err
	}
	// A failed unlock is not reported: closing the file, which release always does, drops
	// the lock, and the write has already succeeded or failed on its own.
	defer func() { _ = release() }()
	s.removeStaleTemps(dir)
	return fn(dir)
}

// write replaces the file at path (in dir) with data: a temporary file (0600) in dir, flushed
// to disk and renamed over path. The caller holds the lock.
func (s *Store) write(dir, path string, data []byte) error {
	tmp, err := private.CreateTemp(dir, tempPrefix+"*")
	if err != nil {
		return writeError(path, "Could not create a temporary file in "+dir+".")
	}
	name := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = tmp.Close()
			_ = os.Remove(name)
		}
	}()
	if err := private.Restrict(tmp); err != nil {
		return writeError(path, "Could not set the mode of "+name+".")
	}
	if _, err := tmp.Write(data); err != nil {
		return writeError(path, "Could not write "+name+".")
	}
	if err := tmp.Sync(); err != nil {
		return writeError(path, "Could not flush "+name+" to disk.")
	}
	if err := tmp.Close(); err != nil {
		return writeError(path, "Could not write "+name+".")
	}
	rename := s.rename
	if rename == nil {
		rename = os.Rename
	}
	if err := replaceFile(rename, name, path, renameBusyFor, s.replaceSleep); err != nil {
		return writeError(path, "Could not replace "+path+".")
	}
	ok = true
	syncDir(dir)
	return nil
}

// removeStaleTemps removes, best effort, the temporary files that earlier writes left in dir
// and that are older than StaleTempAge: regular files (never a link, never a directory) whose
// name is exactly tempPrefix followed by digits. It runs under the lock, so no write of this
// CLI is using one; the config and lock files never match.
func (s *Store) removeStaleTemps(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	now := time.Now
	if s.now != nil {
		now = s.now
	}
	for _, e := range entries {
		if !e.Type().IsRegular() || !isTempName(e.Name()) {
			continue
		}
		info, err := e.Info() // Lstat: a link is never followed
		if err != nil || !info.Mode().IsRegular() || now().Sub(info.ModTime()) <= StaleTempAge {
			continue
		}
		_ = os.Remove(filepath.Join(dir, e.Name()))
	}
}

// isTempName reports whether name is tempPrefix followed by one or more decimal digits.
func isTempName(name string) bool {
	digits, ok := strings.CutPrefix(name, tempPrefix)
	if !ok || digits == "" {
		return false
	}
	for _, c := range digits {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// syncDir flushes the directory entry of the rename to disk, best effort, on Unix.
func syncDir(dir string) {
	if runtime.GOOS == "windows" {
		return
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}

func writeError(path, msg string) *clierr.Error {
	e := clierr.New(clierr.IO, msg)
	e.Fix = "Check that " + filepath.Dir(path) + " is a directory you can write to and the disk is not full; " + path + " was not changed."
	return e
}
