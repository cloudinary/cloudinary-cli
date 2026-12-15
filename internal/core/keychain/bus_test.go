package keychain

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
)

// pinBus names the per-user socket when the variable is unset, so the D-Bus library never does
// its own discovery. It runs only after Available said true and never looks at the
// socket again: a socket that vanished in between is still named (TestPinBusAfterTheSocketVanished).
func TestPinBus(t *testing.T) {
	for _, c := range []struct {
		name string
		env  string
		goos string
		uid  int
		want string
	}{
		{"unset", "", "linux", 1000, "unix:path=/r/1000/bus"},
		{"set: left alone", "unix:path=/x", "linux", 1000, "unix:path=/x"},
		{"not Linux", "", "darwin", 501, ""},
		{"no uid", "", "linux", -1, ""},
	} {
		env := map[string]string{"DBUS_SESSION_BUS_ADDRESS": c.env}
		pinBus(func(k string) string { return env[k] },
			func(k, v string) error { env[k] = v; return nil }, c.goos, c.uid, "/r")
		if got := env["DBUS_SESSION_BUS_ADDRESS"]; got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// Availability said true by the socket rule, then the socket vanished before the first library
// call: the library is still given the socket's address (and fails to dial it), never left with
// the variable unset, where it would discover a bus itself.
func TestPinBusAfterTheSocketVanished(t *testing.T) {
	root := t.TempDir()
	const uid = 1000
	sock := userBus(root, uid)
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{}
	getenv := func(k string) string { return env[k] }
	if !available(getenv, statErr, "linux", uid, root) {
		t.Fatal("not available with the socket present")
	}
	if err := os.Remove(sock); err != nil {
		t.Fatal(err)
	}
	pinBus(getenv, func(k, v string) error { env[k] = v; return nil }, "linux", uid, root)
	if got, want := env["DBUS_SESSION_BUS_ADDRESS"], "unix:path="+sock; got != want {
		t.Errorf("DBUS_SESSION_BUS_ADDRESS %q, want %q", got, want)
	}
}

// helperEnv marks the child process of TestLibraryNeverLaunchesABus.
const helperEnv = "CLD_KEYCHAIN_BUS_HELPER"

// TestLibraryNeverLaunchesABus runs the real library, in a child process of this test binary
// (where keyring.MockInit has never run), with DBUS_SESSION_BUS_ADDRESS unset, a per-user
// socket under an injected run directory, USER unset, and a fake dbus-launch first in PATH that
// records being run. The library must dial the socket it was given and never run dbus-launch.
// Without pinBus, the library's discovery finds no /run/user/<uid>/bus and runs dbus-launch.
func TestLibraryNeverLaunchesABus(t *testing.T) {
	if os.Getenv(helperEnv) != "" {
		libraryNeverLaunchesABusChild(t)
		return
	}
	if runtime.GOOS != "linux" {
		t.Skip("the session-bus discovery is Linux's; elsewhere the library does not use D-Bus")
	}
	dir, err := os.MkdirTemp("", "cldbus") // short: a socket path has a small limit
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	bin := filepath.Join(dir, "bin")
	marker := filepath.Join(dir, "dbus-launch-ran")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\ntouch '" + marker + "'\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "dbus-launch"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	// A socket that closes every connection at once: the library fails fast after dialling it.
	uidDir := filepath.Join(dir, "run", strconv.Itoa(os.Getuid()))
	if err := os.MkdirAll(uidDir, 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", filepath.Join(uidDir, "bus"))
	if err != nil {
		t.Skipf("no Unix socket here: %v", err)
	}
	dialled := make(chan struct{}, 16)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			dialled <- struct{}{}
			_ = c.Close()
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })

	cmd := exec.Command(os.Args[0], "-test.run=^TestLibraryNeverLaunchesABus$", "-test.v")
	cmd.Env = []string{helperEnv + "=" + filepath.Join(dir, "run"), "PATH=" + bin + ":/usr/bin:/bin", "HOME=" + dir}
	out, err := cmd.CombinedOutput()
	if _, serr := os.Stat(marker); serr == nil {
		t.Fatalf("dbus-launch was run\n%s", out)
	}
	if err != nil {
		t.Fatalf("child: %v\n%s", err, out)
	}
	if len(dialled) == 0 {
		t.Errorf("the library never dialled the pinned socket; the test proves nothing\n%s", out)
	}
}

// libraryNeverLaunchesABusChild is the child: the library with the run directory from the
// environment, one Get.
func libraryNeverLaunchesABusChild(t *testing.T) {
	if os.Getenv("DBUS_SESSION_BUS_ADDRESS") != "" || os.Getenv("USER") != "" {
		t.Fatal("the child must start with neither DBUS_SESSION_BUS_ADDRESS nor USER")
	}
	l := newLibrary(os.Getenv(helperEnv))
	_, err := l.Get(context.Background(), "prod")
	if errors.Is(err, ErrUnavailable) {
		t.Fatal("the socket was not seen")
	}
	want := "unix:path=" + filepath.Join(os.Getenv(helperEnv), strconv.Itoa(os.Getuid()), "bus")
	if got := os.Getenv("DBUS_SESSION_BUS_ADDRESS"); got != want {
		t.Errorf("DBUS_SESSION_BUS_ADDRESS = %q, want %q", got, want)
	}
}
