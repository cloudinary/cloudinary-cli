package config

import (
	"context"
	"path/filepath"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// InitLockFileName is the lock cld init holds while it creates and saves a claimable cloud, in
// the config file's directory. It is cld's own: the old CLI never takes it.
const InitLockFileName = "init.lock"

// InitLock takes the exclusive lock on init.lock beside the config file at configPath, with the
// config lock's implementation (flock on Unix, LockFileEx on Windows), waiting up to timeout.
// Runs of cld init that would each create a cloud are serialised by it: the second finds the
// first one's cloud. A timeout is IO, and nothing has been done.
func InitLock(ctx context.Context, configPath string, timeout time.Duration) (release func() error, err error) {
	if configPath == "" {
		e := clierr.New(clierr.IO, "The home directory for the saved configurations file could not be found.")
		e.Fix = "Set CLOUDINARY_HOME to the directory that holds config.json."
		return nil, e
	}
	path := filepath.Join(filepath.Dir(configPath), InitLockFileName)
	release, err = acquireLock(ctx, path, timeout, sleepCtx(ctx))
	if e, ok := err.(*clierr.Error); ok && e.Code == clierr.IO && e.Message == lockTimeoutError(path).Message {
		e.Message = "Another cld init is setting up credentials in " + filepath.Dir(configPath) + "; nothing was created."
		e.Fix = "Run cld init again when it has finished, or allow a longer wait with --timeout <seconds>."
	}
	return release, err
}
