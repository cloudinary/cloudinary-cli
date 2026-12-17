package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// loginTips is the tips of a --json run's summary line.
func loginTips(t *testing.T, res result) []string {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(res.stderr), "\n")
	var s struct {
		Tips []string `json:"tips"`
	}
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &s); err != nil {
		t.Fatalf("no summary line: %q", res.stderr)
	}
	return s.Tips
}

// A sign-in when configurations are already saved (here only in the old CLI's config.json) and
// none is the default: by the first-save rule the new one is not made the default, the tip says
// that commands then need --profile and how to make it the default, and a command that names
// none fails AUTH_MISSING saying configurations are saved but none is the default, naming both.
// The old config file is not written.
func TestLoginSavedWithoutDefault(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	oldFile := filepath.Join(r.home, "config.json")
	before := []byte(`{"work": "cloudinary://1:abcdefgh12345678@work"}`)
	_ = os.WriteFile(oldFile, before, 0o600)
	res := r.login(t, "--cloud", "demo")
	if !strings.Contains(res.stdout, `"default":"no"`) {
		t.Errorf("stdout %s", res.stdout)
	}
	want := "No configuration is the default yet. Make this one the default with cld config -d demo, " +
		"or use it for one command with --profile demo. Next time, cld login --set-default does it at sign-in."
	if tips := loginTips(t, res); len(tips) != 1 || tips[0] != want {
		t.Errorf("tips %q", tips)
	}
	if r.profiles(t).Default() != "" {
		t.Error("a default was made")
	}
	who := r.run(t, runOpts{}, "whoami", "--json")
	if who.code != 3 || errorCode(t, who) != "AUTH_MISSING" ||
		!strings.Contains(who.stderr, "Configurations are saved, but none is the default") ||
		!strings.Contains(who.stderr, "cld config -d <name> (work, demo)") {
		t.Errorf("whoami: %d %q", who.code, who.stderr)
	}
	if after, _ := os.ReadFile(oldFile); string(after) != string(before) {
		t.Errorf("config.json changed: %s", after)
	}
	// --set-default makes it the default all the same.
	r.srv.Clouds["staging"] = true
	set := r.login(t, "--cloud", "staging", "--set-default")
	if !strings.Contains(set.stdout, `"default":"made"`) || r.profiles(t).Default() != "staging" {
		t.Errorf("--set-default: %s", set.stdout)
	}
}

// A sign-in when a default exists (here the old config file's) leaves it, and the tip keeps
// its plain form.
func TestLoginKeepsDefault(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	oldFile := filepath.Join(r.home, "config.json")
	before := []byte(`{"work": "cloudinary://1:abcdefgh12345678@work", "__default__": "work"}`)
	_ = os.WriteFile(oldFile, before, 0o600)
	res := r.login(t, "--cloud", "demo")
	if !strings.Contains(res.stdout, `"default":"no"`) {
		t.Errorf("stdout %s", res.stdout)
	}
	want := "Use it with --profile demo, or make it the default with cld config -d demo."
	if tips := loginTips(t, res); len(tips) != 1 || tips[0] != want {
		t.Errorf("tips %q", tips)
	}
	if r.profiles(t).Default() != "" {
		t.Error("cld-profiles.json got a default")
	}
	if after, _ := os.ReadFile(oldFile); string(after) != string(before) {
		t.Errorf("config.json changed: %s", after)
	}
}
