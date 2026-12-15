//go:build unix

package cli

import (
	"os"
	"slices"
	"syscall"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// While another process holds the config lock (as the old CLI's filelock does, with flock), a
// write waits up to --lock-timeout and fails with IO, writing nothing and leaving no temporary
// file; in every mode, no secret reaches a stream (cfgHome.run checks).
func TestConfigLockHeld(t *testing.T) {
	t.Parallel()
	h := newCfgHome(t)
	h.write(cfgFile)
	f, err := os.OpenFile(h.path+".lock", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	before := h.snapshot()
	entries := func() []string {
		des, err := os.ReadDir(h.dir)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, d := range des {
			out = append(out, d.Name())
		}
		return out
	}
	names := entries()
	for _, args := range [][]string{
		{"config", "-n", "x", cfgURLNew, "--no-check", "--lock-timeout", "0"},
		{"config", "-rm", "dev", "--yes", "--lock-timeout", "0"},
		{"config", "-d", "dev", "--lock-timeout", "0"},
		{"config", "-ud", "--lock-timeout", "0"},
	} {
		for _, mode := range [][]string{{"--json"}, nil, {"--ndjson"}, {"-q"}, {"--jq", "."}, {"--quiet"}} {
			got, _ := h.run(cfgOpts{}, append(slices.Clone(args), mode...)...)
			if got.code != clierr.ExitCode(clierr.IO) || got.stdout != "" {
				t.Errorf("%q %q: exit %d, stdout %q, stderr %q", args, mode, got.code, got.stdout, got.stderr)
			}
			if len(mode) == 1 && mode[0] == "--json" {
				wantFailure(t, args[1], got, clierr.IO, "--lock-timeout")
			}
		}
		if h.snapshot() != before || !slices.Equal(entries(), names) {
			t.Errorf("%q: the config directory changed: %q", args, entries())
		}
	}
	// Reads take no lock: they work while it is held.
	got, _ := h.run(cfgOpts{}, "config", "-ls", "--json")
	if got.code != 0 {
		t.Errorf("-ls with the lock held: exit %d, stderr %q", got.code, got.stderr)
	}
}
