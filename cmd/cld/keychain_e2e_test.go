package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The built binary with the keychain modules linked, where there is
// no usable keychain. On Linux, noBus (a tcp: session bus address) makes the keychain
// unavailable without anything being dialled; the keychain library is never called then. On
// macOS and Windows the keychain is always "available" and the default store would be the real
// one, so the tests that rely on its absence run on Linux only. No test here touches a real
// keychain, a real session bus or the network.

const (
	kcE2ESecret = "e2eKEYCHAINsecretValue-0003"
	// kcFastLimit is how long a run that never calls the keychain may take, well under the
	// keychain's 3-second limit: these runs never wait for it.
	kcFastLimit = 2 * time.Second
)

// requireNoKeychainOS skips on systems where only the real keychain could answer.
func requireNoKeychainOS(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("only Linux can be made to have no keychain by its environment (DBUS_SESSION_BUS_ADDRESS); elsewhere the default store is the real keychain")
	}
}

// kcSummary is the summary line of r, which must be JSON.
func kcSummary(t *testing.T, where string, r e2eRun) map[string]any {
	t.Helper()
	var s map[string]any
	if err := json.Unmarshal([]byte(lastLine(r.stderr)), &s); err != nil {
		t.Fatalf("%s: the last stderr line is not JSON: %q", where, r.stderr)
	}
	return s
}

// kcFallback is the contract's warning for a save that fell back to the file at path.
func kcFallback(path string) string {
	return "No keychain is available here, so the secret was saved in " + path +
		". Pass --store file to choose that, or --store keychain to require the keychain."
}

// writeProfiles writes a hand-made cld-profiles.json in home naming name, its secret in the
// keychain, as the default when def is set.
func writeProfiles(t *testing.T, home, name string, def bool) {
	t.Helper()
	d := ""
	if def {
		d = name
	}
	body := `{"version": 1, "default": "` + d + `", "profiles": {"` + name + `": {"address": "cloudinary://` + cfgE2EKey + `@kccloud", "store": "keychain"}}}`
	if err := os.WriteFile(filepath.Join(home, "cld-profiles.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestE2EKeychainNone: with no usable keychain, a save with no --store lands in config.json with
// the contract's warning and exit 0; --store keychain fails IO naming --store file and
// writes nothing; --store file saves with no warning; nothing reaches a stream; and every run
// returns at once.
func TestE2EKeychainNone(t *testing.T) {
	if testing.Short() {
		t.Skip("built-binary test runs `go build`; skipped under -short")
	}
	requireNoKeychainOS(t)
	ctx, cancel := context.WithTimeout(context.Background(), e2eTimeout)
	defer cancel()
	bin := buildCLD(ctx, t)
	address := cfgAddress(kcE2ESecret, "democloud", "http://127.0.0.1:9")
	run := func(home string, args ...string) e2eRun {
		t.Helper()
		start := time.Now()
		r := runCLD(ctx, t, bin, cfgE2EEnv(home), args...)
		if d := time.Since(start); d > kcFastLimit {
			t.Errorf("%q took %v; no keychain is called, so it must not wait", args, d)
		}
		cfgNoSecret(t, strings.Join(args[:2], " "), r, address, kcE2ESecret)
		return r
	}

	// The default store falls back to the file, with the warning naming the real path.
	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.json")
	r := run(home, "config", "-n", "prod", address, "--no-check", "--json")
	if r.code != 0 || r.stdout != `{"name":"prod","cloud_name":"democloud","action":"saved","default":"made","store":"file"}`+"\n" {
		t.Fatalf("default save: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	if w, _ := kcSummary(t, "default save", r)["warnings"].([]any); len(w) != 1 || w[0] != kcFallback(cfgPath) {
		t.Errorf("default save warnings %v, want [%q]", w, kcFallback(cfgPath))
	}
	if data, err := os.ReadFile(cfgPath); err != nil || !strings.Contains(string(data), `"prod": "`+address+`"`) {
		t.Errorf("config.json %q (%v) does not hold prod", data, err)
	}
	if _, err := os.Stat(filepath.Join(home, "cld-profiles.json")); !os.IsNotExist(err) {
		t.Errorf("a file save created cld-profiles.json (%v)", err)
	}
	// The plain form says it too, on stderr.
	r = run(t.TempDir(), "config", "-n", "prod", address, "--no-check")
	if r.code != 0 || !strings.Contains(r.stderr, "No keychain is available here") {
		t.Errorf("plain default save: exit %d, stderr %q", r.code, r.stderr)
	}

	// --store keychain: IO, the fix names --store file, nothing written.
	home = t.TempDir()
	r = run(home, "config", "-n", "prod", address, "--no-check", "--store", "keychain", "--json")
	if r.code != 10 || r.stdout != "" {
		t.Errorf("--store keychain: exit %d, stdout %q", r.code, r.stdout)
	}
	e, _ := kcSummary(t, "--store keychain", r)["error"].(map[string]any)
	if e["code"] != "IO" || !strings.Contains(e["fix"].(string), "--store file") {
		t.Errorf("--store keychain: error %v", e)
	}
	if des, _ := os.ReadDir(home); len(des) != 0 {
		t.Errorf("--store keychain wrote %v", des)
	}

	// --store file: saved, no warning at all.
	home = t.TempDir()
	r = run(home, "config", "-n", "prod", address, "--no-check", "--store", "file", "--json")
	if r.code != 0 || !strings.HasSuffix(r.stdout, `"store":"file"}`+"\n") {
		t.Errorf("--store file: exit %d, stdout %q", r.code, r.stdout)
	}
	if _, ok := kcSummary(t, "--store file", r)["warnings"]; ok {
		t.Errorf("--store file warned: %q", r.stderr)
	}

	// --store with another value: USAGE naming both, before anything.
	r = run(home, "config", "-n", "x", address, "--store", "vault", "--json")
	if e, _ := kcSummary(t, "--store vault", r)["error"].(map[string]any); r.code != 2 || e["code"] != "USAGE" ||
		!strings.Contains(e["fix"].(string), "keychain") || !strings.Contains(e["fix"].(string), "file") {
		t.Errorf("--store vault: exit %d, error %v", r.code, e)
	}
}

// TestE2EKeychainProfile: a hand-written cld-profiles.json naming a keychain configuration. With
// no usable keychain, a command naming it fails AUTH_MISSING with the contract's fix, quickly
// (the library is never called); -ls lists it with store keychain; -d on it writes
// cld-profiles.json only; -rm removes the record and warns that the secret may remain; the old
// config file is never touched by any of it.
func TestE2EKeychainProfile(t *testing.T) {
	if testing.Short() {
		t.Skip("built-binary test runs `go build`; skipped under -short")
	}
	requireNoKeychainOS(t)
	ctx, cancel := context.WithTimeout(context.Background(), e2eTimeout)
	defer cancel()
	bin := buildCLD(ctx, t)
	home := t.TempDir()
	writeProfiles(t, home, "x", false)
	cfgPath := filepath.Join(home, "config.json")
	oldFile := `{"other": "` + cfgAddress(cfgE2ESecret, "othercloud", "http://127.0.0.1:9") + `"}`
	if err := os.WriteFile(cfgPath, []byte(oldFile), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) e2eRun {
		t.Helper()
		start := time.Now()
		r := runCLD(ctx, t, bin, cfgE2EEnv(home), args...)
		if d := time.Since(start); d > kcFastLimit {
			t.Errorf("%q took %v, want well under the keychain's 3s limit", args, d)
		}
		cfgNoSecret(t, strings.Join(args, " "), r)
		if data, _ := os.ReadFile(cfgPath); string(data) != oldFile {
			t.Errorf("%q changed config.json: %q", args, data)
		}
		return r
	}

	r := run("whoami", "--profile", "x", "--json")
	e, _ := kcSummary(t, "whoami", r)["error"].(map[string]any)
	// Named with --profile: CLOUDINARY_URL would not be used, so the fix offers -c or a new save.
	if r.code != 3 || e["code"] != "AUTH_MISSING" || strings.Contains(e["fix"].(string), "CLOUDINARY_URL") ||
		!strings.Contains(e["fix"].(string), "-c <address>") || !strings.Contains(e["fix"].(string), "again") {
		t.Errorf("whoami --profile x: exit %d, error %v", r.code, e)
	}

	r = run("config", "-ls", "--json")
	var rows []map[string]any
	if err := json.Unmarshal([]byte(r.stdout), &rows); err != nil || r.code != 0 {
		t.Fatalf("-ls: exit %d, stdout %q", r.code, r.stdout)
	}
	var stores []string
	for _, row := range rows {
		stores = append(stores, row["name"].(string)+"="+row["store"].(string))
	}
	if !slices.Equal(stores, []string{"other=file", "x=keychain"}) {
		t.Errorf("-ls rows %v", stores)
	}
	if r = run("config", "-s", "x", "--json"); r.code != 0 || !strings.Contains(r.stdout, `"api_secret":"****","source":"saved","store":"keychain"`) {
		t.Errorf("-s x: exit %d, stdout %q", r.code, r.stdout)
	}

	// -d x: cld-profiles.json gets the default; config.json is unchanged (checked by run).
	if r = run("config", "-d", "x", "--json"); r.code != 0 || r.stdout != `{"name":"x","action":"default set"}`+"\n" {
		t.Errorf("-d x: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	// Now a bare command uses it, and fails the same way.
	if r = run("whoami", "--json"); r.code != 3 {
		t.Errorf("whoami with x the default: exit %d, stderr %q", r.code, r.stderr)
	}
	// Bare `cld config` shows it without asking the keychain.
	if r = run("config", "--json"); r.code != 0 || !strings.Contains(r.stdout, `"name":"x"`) || !strings.Contains(r.stdout, `"store":"keychain","default":true,"active":true`) {
		t.Errorf("config: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}

	// -rm x: the record goes; the keychain is unavailable, so a warning says the secret may
	// remain.
	r = run("config", "-rm", "x", "--yes", "--json")
	if r.code != 0 || r.stdout != `{"name":"x","action":"removed","default":"cleared"}`+"\n" {
		t.Errorf("-rm x: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	if w, _ := kcSummary(t, "-rm x", r)["warnings"].([]any); len(w) != 1 || !strings.Contains(w[0].(string), "may remain in a keychain") {
		t.Errorf("-rm x warnings %v", w)
	}
	data, err := os.ReadFile(filepath.Join(home, "cld-profiles.json"))
	if err != nil || strings.Contains(string(data), `"x"`) {
		t.Errorf("cld-profiles.json after -rm: %q (%v)", data, err)
	}
}

// silentBus listens on a Unix socket that accepts connections and never answers: a session bus
// that would hang whoever dials it. It counts the connections.
func silentBus(t *testing.T) (address string, accepted *atomic.Int64) {
	t.Helper()
	dir, err := os.MkdirTemp("", "cldbus") // short: a socket path has a small limit
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "bus")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Skipf("no Unix socket here: %v", err)
	}
	accepted = new(atomic.Int64)
	var held []net.Conn
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			held = append(held, c) // held open, never read or written
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		<-done
		for _, c := range held {
			_ = c.Close()
		}
	})
	return "unix:path=" + path, accepted
}

// TestE2EKeychainNeverCalled: with a session bus that would hang anyone who dialled it, help,
// version, completion requests, `cld learn`, `cld config -ls` and runs with credentials from the
// environment or -c return at once and never connect to it. A command naming a
// keychain configuration does dial it, and gives up with TIMEOUT within the 3-second limit plus
// a margin.
func TestE2EKeychainNeverCalled(t *testing.T) {
	if testing.Short() {
		t.Skip("built-binary test runs `go build`; skipped under -short")
	}
	requireNoKeychainOS(t)
	ctx, cancel := context.WithTimeout(context.Background(), e2eTimeout)
	defer cancel()
	bin := buildCLD(ctx, t)
	bus, accepted := silentBus(t)
	home := t.TempDir()
	writeProfiles(t, home, "x", true)
	env := []string{"HOME=" + home, "CLOUDINARY_HOME=" + home, "DBUS_SESSION_BUS_ADDRESS=" + bus}
	// Credentials from the environment, -c or the old file reach a local server that answers
	// 404, so each run ends at once without the keychain.
	srv := httptest.NewServer(&recorder{status: 404})
	defer srv.Close()
	good := cfgAddress(cfgE2ESecret, "democloud", srv.URL)
	// A home whose keychain configuration is not the default, with an old-file one that is.
	other := t.TempDir()
	writeProfiles(t, other, "x", false)
	if err := os.WriteFile(filepath.Join(other, "config.json"), []byte(`{"old": "`+good+`", "__default__": "old"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	envOther := []string{"HOME=" + other, "CLOUDINARY_HOME=" + other, "DBUS_SESSION_BUS_ADDRESS=" + bus}
	// A home with a keychain configuration that is not the default, and CLOUDINARY_URL.
	envHome := t.TempDir()
	writeProfiles(t, envHome, "x", false)
	envURL := []string{"HOME=" + envHome, "CLOUDINARY_HOME=" + envHome, "DBUS_SESSION_BUS_ADDRESS=" + bus, "CLOUDINARY_URL=" + good}
	for _, c := range []struct {
		env  []string
		args []string
	}{
		{env, []string{"--help"}},
		{env, []string{"--version"}},
		{env, []string{"config", "--help"}},
		{env, []string{"__complete", "--profile", ""}},
		{env, []string{"__complete", "config", "-d", ""}},
		{env, []string{"learn"}},
		{env, []string{"config", "-ls", "--json"}},
		{env, []string{"config", "-s", "x", "--json"}},
		{env, []string{"config", "--json"}},
		{env, []string{"config", "-n", "y", cfgAddress(cfgE2ESecret, "democloud", "http://127.0.0.1:9"), "--dry-run", "--json"}},
		{env, []string{"config", "-rm", "x", "--dry-run", "--json"}},
		{env, []string{"-c", good, "whoami", "--json"}},
		{envURL, []string{"whoami", "--json"}},
		{envOther, []string{"whoami", "--json"}},
		{envOther, []string{"--profile", "old", "whoami", "--json"}},
	} {
		start := time.Now()
		r := runCLD(ctx, t, bin, c.env, c.args...)
		if d := time.Since(start); d > kcFastLimit {
			t.Errorf("%q took %v", c.args, d)
		}
		if n := accepted.Load(); n != 0 {
			t.Fatalf("%q connected to the session bus (%d connections): the keychain was called", c.args, n)
		}
		if strings.Contains(r.stderr, `"code":"TIMEOUT"`) {
			t.Errorf("%q: %q", c.args, r.stderr)
		}
	}
	// Completion offers the keychain name, read from the file.
	if r := runCLD(ctx, t, bin, env, "__complete", "--profile", ""); !strings.Contains(r.stdout, "x\n") {
		t.Errorf("completion of --profile: %q", r.stdout)
	}

	// The keychain default is used, the bus is dialled and never answers: TIMEOUT within the
	// limit plus a margin, and no wait for the abandoned call.
	start := time.Now()
	r := runCLD(ctx, t, bin, env, "whoami", "--json")
	d := time.Since(start)
	if e, _ := kcSummary(t, "whoami", r)["error"].(map[string]any); r.code == 0 || e["code"] != "TIMEOUT" ||
		!strings.Contains(e["fix"].(string), "--store file") {
		t.Errorf("whoami: exit %d, stderr %q", r.code, r.stderr)
	}
	if d < 2*time.Second || d > 4*time.Second {
		t.Errorf("whoami took %v; want the 3s limit, plus at most 1s", d)
	}
	if accepted.Load() == 0 {
		t.Errorf("whoami never dialled the bus; the test proves nothing")
	}
	t.Logf("whoami against a silent bus: TIMEOUT after %v", d)
}

// TestE2EKeychainOldCLI: after cld writes of both kinds (a file save, and edits of a keychain
// configuration's record), the old CLI's own reader lists exactly the configurations saved in
// the file. It needs CLD_TEST_PYTHON and CLD_TEST_OLDCLI, as TestE2EConfigOldCLI does.
func TestE2EKeychainOldCLI(t *testing.T) {
	if testing.Short() {
		t.Skip("built-binary test runs `go build`; skipped under -short")
	}
	py, src := os.Getenv("CLD_TEST_PYTHON"), os.Getenv("CLD_TEST_OLDCLI")
	if py == "" || src == "" {
		t.Skip("no old CLI for the interoperability test: set CLD_TEST_PYTHON and CLD_TEST_OLDCLI")
	}
	requireNoKeychainOS(t)
	script, err := filepath.Abs(filepath.Join("..", "..", "internal", "core", "config", "testdata", "oldcli_config.py"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), e2eTimeout)
	defer cancel()
	bin := buildCLD(ctx, t)
	home := t.TempDir()
	env := cfgE2EEnv(home)
	writeProfiles(t, home, "kc", false)
	a := cfgAddress(cfgE2ESecret, "democloud", "http://127.0.0.1:9")
	b := cfgAddress(cfgE2ESecret, "othercloud", "http://127.0.0.1:9")
	for _, args := range [][]string{
		{"config", "-n", "prod", a, "--no-check"},                       // the default store, falling back
		{"config", "-n", "staging", b, "--no-check", "--store", "file"}, // the file, chosen
		{"config", "-d", "kc"},                                          // cld-profiles.json only
		{"config", "-d", "staging"},                                     // both files
		{"config", "-d", "kc"},
	} {
		if r := runCLD(ctx, t, bin, env, args...); r.code != 0 {
			t.Fatalf("%q: exit %d, stderr %q", args, r.code, r.stderr)
		}
	}
	cmd := exec.CommandContext(ctx, py, "-I", script, src, "list")
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "CLOUDINARY") && !strings.HasPrefix(kv, "HOME=") && !strings.HasPrefix(kv, "PYTHON") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "HOME="+home, "CLOUDINARY_HOME="+home)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("old CLI list: %v\n%s", err, stderr.String())
	}
	var l struct {
		Names   []string `json:"names"`
		Default *string  `json:"default"`
		Listed  []string `json:"listed"`
	}
	if err := json.Unmarshal(out, &l); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(l.Names, []string{"prod", "staging"}) || !slices.Equal(l.Listed, l.Names) {
		t.Errorf("the old CLI read %+v, want exactly the file-stored prod and staging", l)
	}
	// -d staging set the old file's default; -d kc then left it, as the contract's table says.
	if l.Default == nil || *l.Default != "staging" {
		t.Errorf("the old CLI's default is %v, want staging", l.Default)
	}
	t.Logf("the old CLI read %v, default %q", l.Names, *l.Default)
}
