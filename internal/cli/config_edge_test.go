package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// Regression tests of `cld config`: IDs of what -ud prints, the lock timeout's limits, and
// other edge cases.

// -ud -q cleared the default and then failed with USAGE: its record had no ID. Now name is its
// ID: -q and -0 print the default that was cleared. With no default nothing is written, and -q
// has no ID to print: USAGE, with the file untouched.
func TestConfigUnsetDefaultIDs(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ mode, want string }{{"-q", "prod\n"}, {"-0", "prod\x00"}} {
		h := newCfgHome(t)
		h.write("{\n  \"prod\": \"" + cfgURLA + "\",\n  \"__default__\": \"prod\"\n}")
		got, _ := h.run(cfgOpts{}, "config", "-ud", c.mode)
		if got.code != 0 || got.stdout != c.want || strings.Contains(h.read(), "__default__") {
			t.Errorf("-ud %s: exit %d, stdout %q, stderr %q, file %q", c.mode, got.code, got.stdout, got.stderr, h.read())
		}
		before := h.snapshot()
		got, _ = h.run(cfgOpts{}, "config", "-ud", c.mode)
		if got.code != 2 || got.stdout != "" || h.snapshot() != before ||
			!strings.Contains(got.stderr, "has no ID field") || !strings.Contains(got.stderr, "Code: USAGE\nFix: ") {
			t.Errorf("-ud %s again: exit %d, stdout %q, stderr %q; want USAGE and nothing written", c.mode, got.code, got.stdout, got.stderr)
		}
	}
	// A dangling default and a reserved-looking one that names a key are cleared, as the old
	// CLI's clear_default_config does: -ud is the write that changes the default.
	for _, c := range []struct{ file, name, want string }{
		{"{\n  \"prod\": \"" + cfgURLA + "\",\n  \"__default__\": \"gone\"\n}", "gone", "{\n  \"prod\": \"" + cfgURLA + "\"\n}"},
		{"{\n  \"__x__\": \"" + cfgURLA + "\",\n  \"__default__\": \"__x__\"\n}", "__x__", "{\n  \"__x__\": \"" + cfgURLA + "\"\n}"},
	} {
		h := newCfgHome(t)
		h.write(c.file)
		got, _ := h.run(cfgOpts{}, "config", "-ud", "--json")
		if got.code != 0 || got.stdout != `{"name":"`+c.name+`","action":"default cleared"}`+"\n" || h.read() != c.want {
			t.Errorf("-ud on %q: exit %d, stdout %q, file %q", c.name, got.code, got.stdout, h.read())
		}
	}
}

// --lock-timeout above 24 hours is USAGE before anything is read or locked; the largest value
// works; a value that does not fit a number is pflag's USAGE.
func TestConfigLockTimeoutBounds(t *testing.T) {
	t.Parallel()
	h := newCfgHome(t)
	for _, v := range []string{"99999999999", "9223372037", "86401"} {
		got, _ := h.run(cfgOpts{}, "config", "-n", "b", cfgURLNew, "--no-check", "--lock-timeout", v, "--json")
		wantFailure(t, "--lock-timeout "+v, got, clierr.Usage, "86400")
	}
	got, _ := h.run(cfgOpts{}, "config", "-n", "b", cfgURLNew, "--no-check", "--lock-timeout", "99999999999999999999", "--json")
	wantFailure(t, "overflow", got, clierr.Usage)
	if _, err := os.Stat(h.dir); !os.IsNotExist(err) {
		t.Fatalf("a refused --lock-timeout created the config directory")
	}
	got, _ = h.run(cfgOpts{}, "config", "-n", "b", cfgURLNew, "--no-check", "--lock-timeout", "86400", "--json")
	if got.code != 0 {
		t.Errorf("--lock-timeout 86400: exit %d, stderr %q", got.code, got.stderr)
	}
}

// A blank name, spaces around a name, and a control character in it (the joining separator
// included) are refused as a name, and nothing is written.
func TestConfigNames(t *testing.T) {
	t.Parallel()
	h := newCfgHome(t)
	for _, c := range []struct{ name, msg string }{
		{" ", "The configuration name is blank."},
		{"   ", "The configuration name is blank."},
		{" prod", "The configuration name starts or ends with a space."},
		{"prod ", "The configuration name starts or ends with a space."},
		{"a\x1fb", "The configuration name contains a control character."},
		{"a\tb", "The configuration name contains a control character."},
	} {
		got, api := h.run(cfgOpts{}, "config", "--json", "-n", c.name, cfgURLNew, "--no-check")
		if e := wantFailure(t, "-n "+c.name, got, clierr.Usage); e != nil && e["message"] != c.msg {
			t.Errorf("-n %q: message %q, want %q", c.name, e["message"], c.msg)
		}
		if len(api.requests()) != 0 {
			t.Errorf("-n %q sent a request", c.name)
		}
	}
	if _, err := os.Stat(h.dir); !os.IsNotExist(err) {
		t.Errorf("a refused name created the config directory")
	}
}

// A CLOUDINARY_HOME that is set but empty means the usual place, <home>/.cloudinary-cli, never
// the current directory (the old CLI would use the current directory).
func TestConfigEmptyCloudinaryHome(t *testing.T) {
	home := t.TempDir()
	cwd := t.TempDir()
	t.Chdir(cwd)
	rc, _, _ := runctx.NewTest("", map[string]string{"CLOUDINARY_HOME": ""})
	rc.HomeDir = home
	rc.Stdin = unreadStdin{t}
	rc.HTTP = &fakeAPI{respond: pingOK}
	got := runWith(context.Background(), rc, []string{"config", "-n", "prod", cfgURLNew, "--no-check", "--json"})
	cfgNoLeak(t, "empty CLOUDINARY_HOME", got)
	if got.code != 0 {
		t.Fatalf("exit %d, stderr %q", got.code, got.stderr)
	}
	if _, err := os.Stat(filepath.Join(home, ".cloudinary-cli", "config.json")); err != nil {
		t.Errorf("not saved under the home directory: %v", err)
	}
	if entries, _ := os.ReadDir(cwd); len(entries) != 0 {
		t.Errorf("the current directory got %d entries", len(entries))
	}
}
