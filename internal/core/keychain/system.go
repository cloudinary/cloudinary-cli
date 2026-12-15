package keychain

import (
	"context"
	"errors"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/zalando/go-keyring"
)

// Available reports whether the system keychain may be used, from the environment and the file
// system only: it never calls the keychain library and never opens the session bus. goos is
// runtime.GOOS and uid the user id.
//
//   - darwin and windows: true.
//   - linux: true when DBUS_SESSION_BUS_ADDRESS is set and every ';'-separated entry of it
//     starts with "unix:", or when it is unset or empty and /run/user/<uid>/bus exists (stat
//     returns nil). Any other address (tcp:, nonce-tcp:, unixexec:, launchd:, autolaunch:, a
//     list mixing those with unix:, an empty entry) is false: the library would otherwise dial
//     it, or run dbus-launch from PATH.
//   - anything else: false.
func Available(getenv func(string) string, stat func(string) error, goos string, uid int) bool {
	return available(getenv, stat, goos, uid, runDir)
}

// runDir is the directory of per-user runtime directories on Linux: /run/user/<uid>/bus is the
// session bus socket when DBUS_SESSION_BUS_ADDRESS is unset.
const runDir = "/run/user"

// userBus is the session bus socket of uid under root.
func userBus(root string, uid int) string { return root + "/" + strconv.Itoa(uid) + "/bus" }

func available(getenv func(string) string, stat func(string) error, goos string, uid int, root string) bool {
	switch goos {
	case "darwin", "windows":
		return true
	case "linux":
	default:
		return false
	}
	if addr := getenv("DBUS_SESSION_BUS_ADDRESS"); addr != "" {
		for entry := range strings.SplitSeq(addr, ";") {
			if !strings.HasPrefix(entry, "unix:") {
				return false
			}
		}
		return true
	}
	if uid < 0 {
		return false
	}
	return stat(userBus(root, uid)) == nil
}

// pinBus names the session bus for the library before its first call, so it never looks for
// one itself: when DBUS_SESSION_BUS_ADDRESS is unset or empty on Linux, it sets
// DBUS_SESSION_BUS_ADDRESS=unix:path=<the per-user socket> in this process. Without it the D-Bus
// library does its own discovery, which with cgo off and a user missing from /etc/passwd runs
// dbus-launch from PATH. It is called only once Available has
// said true, which on Linux with the variable unset means the socket existed then; it does not
// look at the socket again, so a socket that vanished since is still named (the library then
// fails to dial it) and the library can never be left to discover a bus. Anything else is left
// alone: Available has then already refused, or the variable names a unix: socket.
func pinBus(getenv func(string) string, setenv func(string, string) error, goos string, uid int, root string) {
	if goos != "linux" || uid < 0 || getenv("DBUS_SESSION_BUS_ADDRESS") != "" {
		return
	}
	_ = setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+userBus(root, uid))
}

// SystemAvailable is Available for this process: its environment, file system, system and
// user id.
func SystemAvailable() bool {
	return Available(os.Getenv, statErr, runtime.GOOS, os.Getuid())
}

func statErr(p string) error { _, err := os.Stat(p); return err }

// System returns the system keychain behind Guard with the default Limit. Each call first
// checks SystemAvailable and returns ErrUnavailable without calling the library when it is
// false, and names the session bus for the library (pinBus) before its first call. System
// itself does nothing until a method is called.
func System() Store {
	return Guard(newLibrary(runDir), Limit)
}

// newLibrary is the system library with the per-user runtime directories under root (runDir;
// tests use another).
func newLibrary(root string) *library {
	return &library{
		available: func() bool { return available(os.Getenv, statErr, runtime.GOOS, os.Getuid(), root) },
		prepare:   sync.OnceFunc(func() { pinBus(os.Getenv, os.Setenv, runtime.GOOS, os.Getuid(), root) }),
	}
}

// library is the only code that calls go-keyring. It reads and writes the entry for Service and
// the exact name, never all entries, and maps the library's errors to this
// package's, dropping their text.
type library struct {
	available func() bool
	// prepare runs before every library call; nil does nothing.
	prepare func()
}

// ready reports whether the library may be called, preparing it first.
func (l *library) ready() bool {
	if !l.available() {
		return false
	}
	if l.prepare != nil {
		l.prepare()
	}
	return true
}

func (l *library) Get(_ context.Context, name string) (string, error) {
	if !l.ready() {
		return "", ErrUnavailable
	}
	s, err := keyring.Get(Service, name)
	if err != nil {
		return "", libraryError(err)
	}
	return s, nil
}

func (l *library) Set(_ context.Context, name, secret string) error {
	if !l.ready() {
		return ErrUnavailable
	}
	if err := keyring.Set(Service, name, secret); err != nil {
		return libraryError(err)
	}
	return nil
}

func (l *library) Delete(_ context.Context, name string) error {
	if !l.ready() {
		return ErrUnavailable
	}
	if err := keyring.Delete(Service, name); err != nil {
		return libraryError(err)
	}
	return nil
}

// libraryError maps an error from go-keyring to one of this package's errors. The library's
// own text (which may quote the system) is dropped.
func libraryError(err error) error {
	switch {
	case errors.Is(err, keyring.ErrNotFound):
		return ErrNotFound
	case errors.Is(err, keyring.ErrUnsupportedPlatform):
		return ErrUnavailable
	case errors.Is(err, keyring.ErrSetDataTooBig):
		return ErrSecretTooLong
	}
	return ErrFailed
}
