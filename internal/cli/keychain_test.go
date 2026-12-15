package cli

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain/keychaintest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// Keychain configurations through cli.Execute: the keychain is
// called only when a run resolves a configuration saved there, the secret it returns is masked
// on both streams like every other, and a hostile or silent keychain leaks nothing and blocks
// nothing.

const (
	kcRunKey    = "246813579024681"
	kcRunSecret = "keychainRUNsecretValue-0042"
	// kcRunLimit is the Guard's limit for a fake that never answers; the outcome does not
	// depend on it, only how long the test waits.
	kcRunLimit = 100 * time.Millisecond
	// kcRunNoLimit is the Guard's limit for a fake that answers, which must never fire: on a
	// loaded machine the fake's goroutine can wait longer than kcRunLimit for a CPU, and the
	// call would then end as a timeout.
	kcRunNoLimit = time.Hour
	// kcRunWaitBound is how long a run may take when the keychain never answers: one
	// kcRunLimit, plus 1.5 s for a loaded machine to schedule the run. It proves the run
	// returns after its one wait, and catches an extra wait of 2 s or more with 0.5 s to spare;
	// a bound of the limit plus 1 s failed once in 2,400 runs at load average 18.
	kcRunWaitBound = kcRunLimit + 1500*time.Millisecond
)

// kcRunHome writes a config home with the keychain configuration kc (the default when def)
// and the old-file configuration old, and returns its directory.
func kcRunHome(t *testing.T, def bool) string {
	t.Helper()
	dir := t.TempDir()
	d := ""
	if def {
		d = "kc"
	}
	profiles := `{"version": 1, "default": "` + d + `", "profiles": {"kc": {"address": "cloudinary://` + kcRunKey + `@demo", "store": "keychain"}, "kc-two": {"address": "cloudinary://` + kcRunKey + `@demo", "store": "keychain"}}}`
	if err := os.WriteFile(filepath.Join(dir, "cld-profiles.json"), []byte(profiles), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"old": "`+testCloudURL+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// kcRun runs args with the config home dir, the keychain store, and an API that echoes the
// request's credentials back in its error message (masking must hold).
func kcRun(t *testing.T, dir string, store keychain.Store, env map[string]string, args ...string) result {
	t.Helper()
	vars := map[string]string{"CLOUDINARY_HOME": dir}
	for k, v := range env {
		vars[k] = v
	}
	rc, _, _ := runctx.NewTest("", vars)
	rc.Keychain = store
	rc.KeychainAvailable = func() bool { return true }
	rc.HTTP = &fakeAPI{respond: func(req *http.Request) (*http.Response, error) {
		_, pass, _ := req.BasicAuth()
		msg := "Invalid credentials " + req.Header.Get("Authorization") + " " + pass
		return jsonResponse(req, 401, `{"error":{"message":"`+msg+`"}}`), nil
	}}
	rc.Sleep = func(context.Context, time.Duration) error { return nil }
	return runWith(t.Context(), rc, args)
}

// kcNoLeak fails if the keychain secret, in any form, is on either stream.
func kcNoLeak(t *testing.T, where string, got result) {
	t.Helper()
	for _, v := range []string{kcRunSecret, kcRunKey + ":" + kcRunSecret, base64.StdEncoding.EncodeToString([]byte(kcRunKey + ":" + kcRunSecret))} {
		if strings.Contains(got.stdout, v) || strings.Contains(got.stderr, v) {
			t.Errorf("%s: the secret reached a stream: stdout %q, stderr %q", where, got.stdout, got.stderr)
		}
	}
}

// The keychain is never called for help, version, completion requests, learn, config's reads
// and dry runs, or credentials from the environment, -c or the old file.
func TestKeychainNeverCalledByTheRunner(t *testing.T) {
	t.Parallel()
	dir := kcRunHome(t, true)
	other := kcRunHome(t, false)
	for _, c := range []struct {
		dir  string
		env  map[string]string
		args []string
	}{
		{dir, nil, []string{"--help"}},
		{dir, nil, []string{"--version"}},
		{dir, nil, []string{"config", "--help"}},
		{dir, nil, []string{"__complete", "--profile", ""}},
		{dir, nil, []string{"__complete", "whoami", "--profile", "k"}},
		{dir, nil, []string{"learn"}},
		{dir, nil, []string{"config"}},
		{dir, nil, []string{"config", "-ls", "--json"}},
		{dir, nil, []string{"config", "-s", "kc"}},
		{dir, nil, []string{"config", "-n", "x", testCloudURL, "--dry-run"}},
		{dir, nil, []string{"config", "-rm", "kc", "--dry-run"}},
		{dir, nil, []string{"config", "-d", "old", "--dry-run"}},
		{dir, nil, []string{"-c", testCloudURL, "whoami", "--json"}},
		{dir, nil, []string{"--profile", "old", "whoami", "--json"}},
		{other, map[string]string{"CLOUDINARY_URL": testCloudURL}, []string{"whoami", "--json"}},
		{dir, nil, []string{"upload", "x.jpg", "--dry-run"}},
	} {
		got := kcRun(t, c.dir, keychaintest.New().FailIfCalled(t), c.env, c.args...)
		if strings.Contains(got.stderr, "keychain") && strings.Contains(got.stderr, "TIMEOUT") {
			t.Errorf("%q: %q", c.args, got.stderr)
		}
	}
}

// A run using a keychain configuration reads the secret once, sends it, and masks it on both
// streams in every mode, even when the API echoes it back.
func TestKeychainSecretIsMasked(t *testing.T) {
	t.Parallel()
	dir := kcRunHome(t, true)
	for _, args := range [][]string{{"whoami"}, {"whoami", "--json"}, {"--profile", "kc", "whoami", "--json"}, {"whoami", "--quiet"}, {"config", "--json"}} {
		f := keychaintest.New()
		f.Put("kc", kcRunSecret)
		got := kcRun(t, dir, keychain.Guard(f, kcRunNoLimit), nil, args...)
		kcNoLeak(t, strings.Join(args, " "), got)
		want := 1
		if args[0] == "config" {
			want = 0 // bare config shows the configuration without its secret
		}
		if f.Calls() != want {
			t.Errorf("%q: %d keychain calls, want %d", args, f.Calls(), want)
		}
	}
}

// The contract's error table for a command naming a keychain configuration, through the runner,
// in plain and --json: no keychain or no entry is AUTH_MISSING, no answer is TIMEOUT within
// kcRunWaitBound, and a hostile keychain's text (which holds the secret) never shows.
func TestKeychainResolutionErrors(t *testing.T) {
	t.Parallel()
	dir := kcRunHome(t, true)
	hostile := func() keychain.Store {
		f := keychaintest.New()
		f.Put("kc", kcRunSecret)
		return f.Hostile()
	}
	for _, c := range []struct {
		name  string
		store func() keychain.Store
		code  clierr.Code
	}{
		{"none", func() keychain.Store { return nil }, clierr.AuthMissing},
		{"no entry", func() keychain.Store { return keychain.Guard(keychaintest.New(), kcRunNoLimit) }, clierr.AuthMissing},
		{"unavailable", func() keychain.Store {
			return keychain.Guard(keychaintest.New().FailWith(keychain.ErrUnavailable), kcRunNoLimit)
		}, clierr.AuthMissing},
		{"no answer", func() keychain.Store { return keychain.Guard(keychaintest.New().Hang(), kcRunLimit) }, clierr.Timeout},
		{"hostile, guarded", func() keychain.Store { return keychain.Guard(hostile(), kcRunNoLimit) }, clierr.IO},
		{"hostile, bare", hostile, clierr.IO},
	} {
		for _, mode := range []string{"--json", ""} {
			args := []string{"whoami"}
			if mode != "" {
				args = append(args, mode)
			}
			// Only "no answer" (TIMEOUT) reads the clock: nothing waits in the other cases.
			start := time.Now()
			got := kcRun(t, dir, c.store(), nil, args...)
			if d := time.Since(start); c.code == clierr.Timeout && d > kcRunWaitBound {
				t.Errorf("%s %q: took %v, want under %v", c.name, mode, d, kcRunWaitBound)
			}
			kcNoLeak(t, c.name, got)
			if got.code != clierr.ExitCode(c.code) || got.stdout != "" {
				t.Errorf("%s %q: exit %d, stdout %q, stderr %q", c.name, mode, got.code, got.stdout, got.stderr)
			}
			for _, bad := range []string{"freedesktop", "/usr/bin/security", "User interaction"} {
				if strings.Contains(got.stderr, bad) {
					t.Errorf("%s: system text %q on stderr: %q", c.name, bad, got.stderr)
				}
			}
			if mode == "--json" {
				if e := errorOf(t, got.stderr); e["code"] != string(c.code) || e["fix"] == "" {
					t.Errorf("%s: error %v", c.name, e)
				}
			}
		}
	}
}

// A save through the runner: the secret given on the command line never shows, whatever the
// keychain says. After a keychain save no file holds it; a hostile keychain makes the
// save fall back to the file, which then holds it, as file saves do; a wrong read-back
// saves it nowhere.
func TestKeychainSaveThroughTheRunner(t *testing.T) {
	t.Parallel()
	address := "cloudinary://" + kcRunKey + ":" + kcRunSecret + "@demo"
	for _, c := range []struct {
		f      *keychaintest.Fake
		inFile bool
	}{{keychaintest.New(), false}, {keychaintest.New().Hostile(), true}, {keychaintest.New().WrongReadBack(), false}} {
		f, dir := c.f, t.TempDir()
		for _, mode := range []string{"--json", "--quiet", ""} {
			args := []string{"config", "-n", "prod", address, "--no-check", "--yes"}
			if mode != "" {
				args = append(args, mode)
			}
			got := kcRun(t, dir, keychain.Guard(f, kcRunNoLimit), nil, args...)
			kcNoLeak(t, "save", got)
		}
		_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() {
				data, _ := os.ReadFile(p)
				if want := c.inFile && filepath.Base(p) == "config.json"; strings.Contains(string(data), kcRunSecret) != want {
					t.Errorf("%s holds the secret: %v, want %v", p, !want, want)
				}
			}
			return nil
		})
	}
}

// Completion offers keychain names beside the old file's, read from the file only.
func TestSavedNamesIncludeKeychainProfiles(t *testing.T) {
	t.Parallel()
	dir := kcRunHome(t, false)
	env := completionEnv{getenv: func(k string) string {
		if k == "CLOUDINARY_HOME" {
			return dir
		}
		return ""
	}}
	if got := strings.Join(savedNames(env, ""), ","); got != "kc,kc-two,old" {
		t.Errorf("savedNames %q", got)
	}
	if got := strings.Join(savedNames(env, "kc-"), ","); got != "kc-two" {
		t.Errorf("savedNames kc- %q", got)
	}
	// A broken cld-profiles.json leaves the old file's names.
	if err := os.WriteFile(filepath.Join(dir, "cld-profiles.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(savedNames(env, ""), ","); got != "old" {
		t.Errorf("savedNames with a broken file %q", got)
	}
}

// A cld-profiles.json that cannot be read (here, another version): every command that resolves
// saved or environment credentials fails IO naming the file, rather than running against the
// environment's account; -c still works; commands that need no credentials are unaffected, and
// `config -ls` lists what it can with a warning.
func TestKeychainBrokenProfilesFileThroughTheRunner(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "cld-profiles.json"), []byte(`{"version": 2, "profiles": {}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"old": "`+testCloudURL+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"CLOUDINARY_URL": testCloudURL}
	for _, args := range [][]string{{"whoami", "--json"}, {"--profile", "old", "whoami", "--json"}, {"config", "--json"}} {
		got := kcRun(t, dir, keychaintest.New().FailIfCalled(t), env, args...)
		if e := errorOf(t, got.stderr); e["code"] != "IO" || !strings.Contains(e["message"].(string), "cld-profiles.json") ||
			!strings.Contains(e["fix"].(string), "remove") {
			t.Errorf("%q: %v", args, e)
		}
	}
	got := kcRun(t, dir, keychaintest.New().FailIfCalled(t), env, "-c", testCloudURL, "whoami", "--json")
	if e := errorOf(t, got.stderr); e["code"] == "IO" {
		t.Errorf("-c: %v", e)
	}
	for _, args := range [][]string{{"--help"}, {"--version"}, {"learn"}, {"__complete", "--profile", ""}} {
		if got := kcRun(t, dir, keychaintest.New().FailIfCalled(t), env, args...); got.code != 0 {
			t.Errorf("%q: exit %d, %q", args, got.code, got.stderr)
		}
	}
	got = kcRun(t, dir, keychaintest.New().FailIfCalled(t), env, "config", "-ls", "--json")
	if s := summaryOfRun(t, got.stderr); got.code != 0 || !strings.Contains(got.stdout, `"name":"old"`) ||
		!strings.Contains(fmt.Sprint(s["warnings"]), "cld-profiles.json") {
		t.Errorf("-ls: exit %d, %q %q", got.code, got.stdout, got.stderr)
	}
}
