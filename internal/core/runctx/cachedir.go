package runctx

import (
	"path/filepath"
	"runtime"
	"strings"
)

// UserCacheDir is the user cache directory of a run on goos (as runtime.GOOS names it) whose
// environment is getenv, or "" when there is none. It is the one rule for every cache cld
// keeps (cld/uploads, cld/sync, cld/welcome); callers add "cld" and their own folder. It reads
// only getenv, never the process's environment, so a test with its own environment never
// reaches the real user's cache. The rule follows os.UserCacheDir:
//
//   - windows: %LocalAppData% (for example C:\Users\me\AppData\Local);
//   - darwin and ios: $HOME/Library/Caches (XDG_CACHE_HOME is not consulted, as on macOS
//     generally);
//   - every other system: $XDG_CACHE_HOME, else $HOME/.cache.
//
// A value that is not an absolute path is ignored, as the XDG base directory specification
// says of its variables, so a cache is never written relative to the current directory; an
// ignored XDG_CACHE_HOME falls back to $HOME/.cache.
func UserCacheDir(goos string, getenv func(string) string) string {
	switch goos {
	case "windows":
		if d := getenv("LocalAppData"); isAbs(goos, d) {
			return d
		}
		return ""
	case "darwin", "ios":
		if h := getenv("HOME"); isAbs(goos, h) {
			return filepath.Join(h, "Library", "Caches")
		}
		return ""
	}
	if d := getenv("XDG_CACHE_HOME"); isAbs(goos, d) {
		return d
	}
	if h := getenv("HOME"); isAbs(goos, h) {
		return filepath.Join(h, ".cache")
	}
	return ""
}

// CacheDirEnv is the environment variables UserCacheDir reads on goos.
func CacheDirEnv(goos string) []string {
	switch goos {
	case "windows":
		return []string{"LocalAppData"}
	case "darwin", "ios":
		return []string{"HOME"}
	}
	return []string{"XDG_CACHE_HOME", "HOME"}
}

// isAbs reports whether p is an absolute path on goos, whatever system this code runs on:
// a drive letter and a separator, or a UNC path, on Windows; a leading "/" elsewhere. A path
// absolute on this machine counts too, so a test that follows another platform's rule can
// point it at a temporary directory here.
func isAbs(goos, p string) bool {
	if filepath.IsAbs(p) {
		return true
	}
	if goos != "windows" {
		return strings.HasPrefix(p, "/")
	}
	if strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, "//") {
		return len(p) > 2
	}
	return len(p) >= 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/') &&
		('a' <= p[0] && p[0] <= 'z' || 'A' <= p[0] && p[0] <= 'Z')
}

// GOOSName is the platform whose rules the run follows: Context.GOOS, else runtime.GOOS.
func (c *Context) GOOSName() string {
	if c != nil && c.GOOS != "" {
		return c.GOOS
	}
	return runtime.GOOS
}

// CacheDir is the run's user cache directory (UserCacheDir for the run's platform and
// environment), or "" when there is none.
func (c *Context) CacheDir() string {
	return UserCacheDir(c.GOOSName(), c.Getenv)
}
