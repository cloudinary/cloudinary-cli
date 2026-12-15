package keychain

import (
	"context"
	"errors"
	"io/fs"
	"runtime"
	"strings"
	"testing"

	"github.com/zalando/go-keyring"
)

// Obviously fake values; never a real credential.
const (
	testName   = "prod"
	testSecret = "not-a-real-secret-0000"
)

func TestAvailable(t *testing.T) {
	const uid = 1000
	const sock = "/run/user/1000/bus"
	statOK := func(p string) error {
		if p == sock {
			return nil
		}
		return fs.ErrNotExist
	}
	statNone := func(string) error { return fs.ErrNotExist }
	env := func(addr string) func(string) string {
		return func(k string) string {
			if k == "DBUS_SESSION_BUS_ADDRESS" {
				return addr
			}
			return ""
		}
	}
	cases := []struct {
		name string
		goos string
		addr string
		stat func(string) error
		uid  int
		want bool
	}{
		{"darwin", "darwin", "", statNone, uid, true},
		{"darwin ignores a tcp address", "darwin", "tcp:host=127.0.0.1,port=1", statNone, uid, true},
		{"windows", "windows", "", statNone, -1, true},
		{"freebsd", "freebsd", "unix:path=/x", statOK, uid, false},
		{"openbsd", "openbsd", "unix:path=/x", statOK, uid, false},
		{"empty goos", "", "", statOK, uid, false},
		{"linux unix path", "linux", "unix:path=/run/user/1000/bus", statNone, uid, true},
		{"linux unix abstract", "linux", "unix:abstract=/tmp/dbus-x,guid=0", statNone, uid, true},
		{"linux two unix entries", "linux", "unix:path=/a;unix:abstract=/b", statNone, uid, true},
		{"linux tcp", "linux", "tcp:host=127.0.0.1,port=45871", statOK, uid, false},
		{"linux nonce-tcp", "linux", "nonce-tcp:host=127.0.0.1,port=1,noncefile=/tmp/n", statOK, uid, false},
		{"linux unixexec", "linux", "unixexec:path=/bin/sh", statOK, uid, false},
		{"linux launchd", "linux", "launchd:env=DBUS_LAUNCHD_SESSION_BUS_SOCKET", statOK, uid, false},
		{"linux autolaunch", "linux", "autolaunch:", statOK, uid, false},
		{"linux mixed unix then tcp", "linux", "unix:path=/a;tcp:host=h,port=1", statOK, uid, false},
		{"linux mixed tcp then unix", "linux", "tcp:host=h,port=1;unix:path=/a", statOK, uid, false},
		{"linux trailing empty entry", "linux", "unix:path=/a;", statOK, uid, false},
		{"linux garbage", "linux", "garbage", statOK, uid, false},
		{"linux upper case scheme", "linux", "UNIX:path=/a", statOK, uid, false},
		{"linux leading space", "linux", " unix:path=/a", statOK, uid, false},
		{"linux unset with socket", "linux", "", statOK, uid, true},
		{"linux unset without socket", "linux", "", statNone, uid, false},
		{"linux unset, socket of another user", "linux", "", statOK, 1001, false},
		{"linux unset, unknown uid", "linux", "", statOK, -1, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Available(env(c.addr), c.stat, c.goos, c.uid); got != c.want {
				t.Errorf("Available = %v, want %v", got, c.want)
			}
		})
	}
}

// The library adapter, against go-keyring's in-memory provider. MockInit replaces a package
// global of the library, so these tests do not run in parallel.
func TestLibraryWithMock(t *testing.T) {
	keyring.MockInit()
	ctx := context.Background()
	l := &library{available: func() bool { return true }}
	if _, err := l.Get(ctx, testName); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get before Set: %v, want ErrNotFound", err)
	}
	if err := l.Set(ctx, testName, testSecret); err != nil {
		t.Fatal(err)
	}
	if got, err := keyring.Get(Service, testName); err != nil || got != testSecret {
		t.Fatalf("stored under service %q: %q %v", Service, got, err)
	}
	if got, err := l.Get(ctx, testName); err != nil || got != testSecret {
		t.Fatalf("Get: %q %v", got, err)
	}
	if err := l.Delete(ctx, testName); err != nil {
		t.Fatal(err)
	}
	if err := l.Delete(ctx, testName); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second Delete: %v, want ErrNotFound", err)
	}
}

// Errors from the library lose their text: a system error that quotes the secret becomes
// ErrFailed, and the library's own sentinels map to ours.
func TestLibraryErrorsCarryNoSystemText(t *testing.T) {
	ctx := context.Background()
	l := &library{available: func() bool { return true }}
	hostile := errors.New("security: exit status 36: " + testSecret)
	cases := []struct {
		err  error
		want error
	}{
		{hostile, ErrFailed},
		{keyring.ErrNotFound, ErrNotFound},
		{keyring.ErrUnsupportedPlatform, ErrUnavailable},
		{keyring.ErrSetDataTooBig, ErrSecretTooLong},
	}
	for _, c := range cases {
		keyring.MockInitWithError(c.err)
		errs := []error{l.Set(ctx, testName, testSecret), l.Delete(ctx, testName)}
		_, gerr := l.Get(ctx, testName)
		errs = append(errs, gerr)
		for _, err := range errs {
			if err != c.want {
				t.Errorf("library error %v: got %v, want %v", c.err, err, c.want)
			}
			if err != nil && strings.Contains(err.Error(), testSecret) {
				t.Errorf("error text holds the secret: %q", err)
			}
		}
	}
}

// When the keychain is not available the library is not called.
func TestLibraryUnavailableDoesNotCall(t *testing.T) {
	keyring.MockInit()
	ctx := context.Background()
	l := &library{available: func() bool { return false }}
	if err := l.Set(ctx, testName, testSecret); err != ErrUnavailable {
		t.Fatalf("Set: %v", err)
	}
	if _, err := keyring.Get(Service, testName); !errors.Is(err, keyring.ErrNotFound) {
		t.Fatalf("the library was called: %v", err)
	}
	if err := keyring.Set(Service, testName, testSecret); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Get(ctx, testName); err != ErrUnavailable {
		t.Fatalf("Get: %v", err)
	}
	if err := l.Delete(ctx, testName); err != ErrUnavailable {
		t.Fatalf("Delete: %v", err)
	}
	if got, err := keyring.Get(Service, testName); err != nil || got != testSecret {
		t.Fatalf("Delete reached the library: %q %v", got, err)
	}
}

// System on Linux with a TCP bus address refuses before the library: with the mock provider in
// place, nothing is stored. Only Linux, where the address decides; on macOS and Windows System
// would use the real keychain, which no test touches.
func TestSystemRefusesTCPBus(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the session-bus rule applies on Linux only; elsewhere System would reach the real keychain")
	}
	keyring.MockInit()
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "tcp:host=127.0.0.1,port=1")
	if SystemAvailable() {
		t.Fatal("SystemAvailable with a tcp: address")
	}
	s := System()
	ctx := context.Background()
	if err := s.Set(ctx, testName, testSecret); err != ErrUnavailable {
		t.Fatalf("Set: %v", err)
	}
	if _, err := s.Get(ctx, testName); err != ErrUnavailable {
		t.Fatalf("Get: %v", err)
	}
	if err := s.Delete(ctx, testName); err != ErrUnavailable {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := keyring.Get(Service, testName); !errors.Is(err, keyring.ErrNotFound) {
		t.Fatalf("the library was called: %v", err)
	}
}
