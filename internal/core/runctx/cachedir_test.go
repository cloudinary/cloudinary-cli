package runctx

import (
	"path/filepath"
	"testing"
)

// The user cache directory per platform, from the run's environment only: the rule of
// os.UserCacheDir, exercised for every platform on this machine by naming the platform.
func TestUserCacheDir(t *testing.T) {
	full := map[string]string{"XDG_CACHE_HOME": "/xdg", "HOME": "/home/u", "LocalAppData": `C:\Users\u\AppData\Local`}
	cases := []struct {
		goos string
		env  map[string]string
		want string
	}{
		{"linux", full, "/xdg"},
		{"freebsd", full, "/xdg"},
		{"linux", map[string]string{"HOME": "/home/u"}, filepath.Join("/home/u", ".cache")},
		{"linux", map[string]string{"XDG_CACHE_HOME": "rel", "HOME": "/home/u"}, filepath.Join("/home/u", ".cache")},
		{"linux", map[string]string{"XDG_CACHE_HOME": "rel"}, ""},
		{"linux", map[string]string{"HOME": "rel"}, ""},
		{"linux", nil, ""},
		// macOS: $HOME/Library/Caches; XDG_CACHE_HOME is not consulted.
		{"darwin", full, filepath.Join("/home/u", "Library", "Caches")},
		{"ios", full, filepath.Join("/home/u", "Library", "Caches")},
		{"darwin", map[string]string{"XDG_CACHE_HOME": "/xdg"}, ""},
		{"darwin", map[string]string{"HOME": "rel"}, ""},
		// Windows: %LocalAppData%; neither HOME nor XDG_CACHE_HOME.
		{"windows", full, `C:\Users\u\AppData\Local`},
		{"windows", map[string]string{"LocalAppData": `\\server\share\u`}, `\\server\share\u`},
		{"windows", map[string]string{"LocalAppData": `C:/Users/u`}, `C:/Users/u`},
		{"windows", map[string]string{"LocalAppData": `Users\u`}, ""},
		{"windows", map[string]string{"LocalAppData": `C:rel`}, ""},
		{"windows", map[string]string{"XDG_CACHE_HOME": "/xdg", "HOME": "/home/u"}, ""},
	}
	for _, c := range cases {
		rc, _, _ := NewTest("", c.env)
		rc.GOOS = c.goos
		if got := rc.CacheDir(); got != c.want {
			t.Errorf("%s %v: CacheDir %q, want %q", c.goos, c.env, got, c.want)
		}
		if got := UserCacheDir(c.goos, rc.Getenv); got != c.want {
			t.Errorf("%s %v: UserCacheDir %q, want %q", c.goos, c.env, got, c.want)
		}
		// Only the variables CacheDirEnv names are read.
		read := map[string]bool{}
		UserCacheDir(c.goos, func(k string) string { read[k] = true; return c.env[k] })
		allowed := map[string]bool{}
		for _, k := range CacheDirEnv(c.goos) {
			allowed[k] = true
		}
		for k := range read {
			if !allowed[k] {
				t.Errorf("%s: read %s, not in CacheDirEnv", c.goos, k)
			}
		}
	}
}

// With no GOOS the run follows this machine's platform.
func TestCacheDirDefaultsToThisPlatform(t *testing.T) {
	rc, _, _ := NewTest("", map[string]string{"XDG_CACHE_HOME": "/xdg", "HOME": "/home/u", "LocalAppData": `C:\L`})
	if got, want := rc.CacheDir(), UserCacheDir(rc.GOOSName(), rc.Getenv); got != want || got == "" {
		t.Errorf("CacheDir %q, want %q", got, want)
	}
	var nilRC *Context
	if nilRC.CacheDir() != "" {
		t.Error("a nil context has a cache directory")
	}
}
