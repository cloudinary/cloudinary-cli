//go:build unix

package configcmd

import (
	"os"
	"syscall"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// holdLock takes the config lock the way another CLI process does (flock on config.json.lock,
// through its own file descriptor) and releases it when the test ends.
func holdLock(t *testing.T, e *env) {
	t.Helper()
	f, err := os.OpenFile(e.path+".lock", os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	})
}

// TestWritesWithTheLockHeld: every write fails with IO and writes nothing while another process
// holds the lock. --lock-timeout 0 tries once, so the test does not wait (the store's sleep hook
// is not reachable from here).
func TestWritesWithTheLockHeld(t *testing.T) {
	const file = `{"prod": "` + urlA + `", "staging": "` + urlB + `", "__default__": "prod"}`
	forms := map[string]func() *Options{
		"save":   func() *Options { return saveOpts("new", urlNew) },
		"remove": func() *Options { return removeOpts("staging") },
		"default": func() *Options {
			o := newOpts()
			o.Default, o.DefaultSet = "staging", true
			return o
		},
		"unset": func() *Options { o := newOpts(); o.UnsetDefault = true; return o },
	}
	for name, form := range forms {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, nil)
			e.write(file)
			e.rc.Options.Yes = true
			holdLock(t, e)
			before := e.snapshot()
			o := form()
			o.LockTimeout = 0
			_, err := e.run(o)
			ce := checkCode(t, err, clierr.IO, "--lock-timeout")
			if ce.Message != "Another Cloudinary CLI process is using "+e.path+"." {
				t.Errorf("message %q", ce.Message)
			}
			if after := e.snapshot(); after != before {
				t.Errorf("changed:\n%s\n%s", before, after)
			}
		})
	}
	// Reads do not take the lock, so a held lock does not stop them.
	e := newEnv(t, nil)
	e.write(file)
	holdLock(t, e)
	o := newOpts()
	o.List = true
	if _, err := e.run(o); err != nil {
		t.Errorf("list with the lock held: %v", err)
	}
}
