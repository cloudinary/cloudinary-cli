//go:build !(darwin || dragonfly || freebsd || linux || netbsd || openbsd || windows)

package config

import (
	"os"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// On systems without flock or LockFileEx, writing the config file is refused.

func openLockFile(path string) (*os.File, error) {
	e := clierr.New(clierr.IO, "The lock file "+path+" cannot be locked on this system.")
	e.Fix = "Change saved configurations with the Cloudinary CLI on this system; cld did not change " + configPathOf(path) + "."
	return nil, e
}

func tryLock(*os.File) error    { return nil }
func unlockFile(*os.File) error { return nil }
func removeOnRelease(string)    {}
