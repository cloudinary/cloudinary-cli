package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
)

// TestSavedWithoutDefaultCommands: configurations saved (one in the old CLI's config.json, one in
// cld-profiles.json), none the default, nothing in the environment. A command that needs
// credentials (cld whoami) and bare cld config fail with AUTH_MISSING (exit 3) saying so, with a
// fix naming cld config -d and the saved names, in both forms; stdout stays empty, nothing is
// sent and neither file changes.
func TestSavedWithoutDefaultCommands(t *testing.T) {
	t.Parallel()
	const (
		msg = "Configurations are saved, but none is the default, so no credentials were found to use."
		fix = "Make one the default with cld config -d <name> (work, staging), or pass --profile <name> to use one for a single command."
	)
	e := newInitEnv(t)
	e.kcOK = true
	oldFile := filepath.Join(e.home, "config.json")
	profiles := filepath.Join(e.home, config.ProfilesFileName)
	_ = os.WriteFile(oldFile, []byte(`{"work": "cloudinary://1:abcdefgh12345678@work"}`), 0o600)
	_ = os.WriteFile(profiles, []byte(`{"version":1,"default":"","profiles":{"staging":{"address":"cloudinary://2@staging","store":"keychain"}}}`), 0o600)
	beforeOld, _ := os.ReadFile(oldFile)
	beforeProfiles, _ := os.ReadFile(profiles)
	for _, args := range [][]string{{"whoami"}, {"config"}} {
		r := e.run(append(args, "--json")...)
		if r.code != 3 || r.stdout != "" || errorCode(t, r) != "AUTH_MISSING" {
			t.Fatalf("%v --json: exit %d, stdout %q, stderr %q", args, r.code, r.stdout, r.stderr)
		}
		s := initSummary(t, r)
		errObj, _ := s["error"].(map[string]any)
		if errObj["message"] != msg || errObj["fix"] != fix {
			b, _ := json.Marshal(s)
			t.Errorf("%v --json: summary %s", args, b)
		}
		h := e.run(args...)
		if h.code != 3 || h.stdout != "" || !strings.Contains(h.stderr, msg) || !strings.Contains(h.stderr, fix) ||
			strings.Contains(h.stderr, "No Cloudinary credentials were found") {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", args, h.code, h.stdout, h.stderr)
		}
	}
	if e.api.all() != 0 {
		t.Errorf("%d requests sent", e.api.all())
	}
	afterOld, _ := os.ReadFile(oldFile)
	afterProfiles, _ := os.ReadFile(profiles)
	if string(afterOld) != string(beforeOld) || string(afterProfiles) != string(beforeProfiles) {
		t.Error("a configuration file changed")
	}
}
