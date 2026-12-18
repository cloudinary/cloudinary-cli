package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/initcmd"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain/keychaintest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private/privatetest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// `cld init` through the runner: every row of the contract's tables, against a
// stand-in for the service built from a recording (testdata/recordings/init/create-cloud.json). No
// test calls the service.

// The recording's values (all fake).
const (
	initCloud   = "dfakecld1"
	initKey     = "123456789012345"
	initSecret  = "fakefakefakefakefakefake000"
	initClaim   = "https://console.cloudinary.com/users/claim?token=FAKEFAKEFAKEFAKE.FAKEFAKEFAKEFAKEFAKEFAKE"
	initExpires = "2026-11-21T10:12:43Z"
	initIP      = "203.0.113.7"
	initAccount = "00000000-0000-4000-8000-000000000000"
)

// initNow is the clock of every run: one day before the recording's expiry.
var initNow = time.Date(2026, 11, 20, 10, 12, 43, 0, time.UTC)

// initRecording returns the recorded answer.
func initRecording(t *testing.T) string {
	t.Helper()
	return readGolden(t, "recordings/init/create-cloud.json")
}

// provisioner is the stand-in service: it answers the creating request with answer (or
// status and body), pings with ok, and records every request with its body.
type provisioner struct {
	mu     sync.Mutex
	reqs   []*http.Request
	bodies []string
	// respond, when set, answers the creating request; the default answers 200 with the recording.
	respond func(req *http.Request) (*http.Response, error)
	answer  string
	// other, when set, answers every other request; the default is fakeCloudinary.
	other func(req *http.Request) (*http.Response, error)
}

func (p *provisioner) Do(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		body, _ = io.ReadAll(req.Body)
	}
	p.mu.Lock()
	p.reqs = append(p.reqs, req)
	p.bodies = append(p.bodies, string(body))
	p.mu.Unlock()
	if req.URL.Path == initcmd.ProvisioningPath {
		if p.respond != nil {
			return p.respond(req)
		}
		return jsonResponse(req, 200, p.answer), nil
	}
	if p.other != nil {
		return p.other(req)
	}
	return fakeCloudinary(req)
}

// creates returns how many creating requests were sent.
func (p *provisioner) creates() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, r := range p.reqs {
		if r.URL.Path == initcmd.ProvisioningPath {
			n++
		}
	}
	return n
}

// all returns the number of requests of any kind.
func (p *provisioner) all() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.reqs)
}

// initEnv is one test's setting: a config home, a working directory for --env-file, the
// stand-in service and the keychain.
type initEnv struct {
	t     *testing.T
	home  string
	work  string
	api   *provisioner
	kc    *keychaintest.Fake
	kcOK  bool
	env   map[string]string
	tty   bool
	stdin string
	now   time.Time
	// goos, when set, is the platform whose rules the run follows (runctx.Context.GOOS).
	goos string
	// keys, when set, makes stdin and stderr a terminal the arrow-key picker can draw on, and
	// are its input, one key (or line) per read.
	keys []string
}

func newInitEnv(t *testing.T) *initEnv {
	t.Helper()
	return &initEnv{t: t, home: t.TempDir(), work: t.TempDir(), api: &provisioner{answer: initRecording(t)},
		kc: keychaintest.New(), env: map[string]string{}, now: initNow}
}

// run runs `cld args...` in the setting and checks that the secret reached neither stream.
func (e *initEnv) run(args ...string) result {
	e.t.Helper()
	return e.runOn(false, args...)
}

// runOn is run with stdout and stderr on a terminal or not (stdin as e.tty says), with colour.
func (e *initEnv) runOn(outTTY bool, args ...string) result {
	e.t.Helper()
	vars := map[string]string{"CLOUDINARY_HOME": e.home}
	for k, v := range e.env {
		vars[k] = v
	}
	rc, _, _ := runctx.NewTest(e.stdin, vars)
	rc.HomeDir = e.home
	rc.GOOS = e.goos
	rc.HTTP = e.api
	rc.Keychain = e.kc
	ok := e.kcOK
	rc.KeychainAvailable = func() bool { return ok }
	now := e.now
	rc.Now = func() time.Time { return now }
	rc.Sleep = func(context.Context, time.Duration) error { return nil }
	rc.StdinIsTerminal = e.tty
	rc.StdoutIsTerminal, rc.StderrIsTerminal = outTTY, outTTY
	if e.keys != nil {
		pickerTerminal(rc, e.keys)
	}
	got := runWith(context.Background(), rc, args)
	for _, leak := range []string{initSecret, initKey + ":" + initSecret} {
		if strings.Contains(got.stdout, leak) || strings.Contains(got.stderr, leak) {
			e.t.Errorf("%q: the API secret reached a stream:\nstdout %q\nstderr %q", args, got.stdout, got.stderr)
		}
	}
	return got
}

// acct is the keychain account of entry for the setting's config directory: CLOUDINARY_HOME is
// e.home, not the default directory (e.home/.cloudinary-cli), so entries are scoped.
func (e *initEnv) acct(entry string) string { return kcAccount(e.home, entry) }

// kcAccount is the keychain account of entry for the config directory dir, which is not the
// default one.
func kcAccount(dir, entry string) string { return keychain.Account(keychain.DirScope(dir, ""), entry) }

// object decodes a --json run's stdout.
func initObject(t *testing.T, got result) map[string]any {
	t.Helper()
	var obj map[string]any
	if err := json.Unmarshal([]byte(got.stdout), &obj); err != nil {
		t.Fatalf("stdout is not one JSON object: %v\nstdout %q\nstderr %q", err, got.stdout, got.stderr)
	}
	return obj
}

// summary decodes the last stderr line.
func initSummary(t *testing.T, got result) map[string]any {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(got.stderr), "\n")
	var obj map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &obj); err != nil {
		t.Fatalf("no summary line: %q", got.stderr)
	}
	return obj
}

// errorCode is the summary's error code, or "".
func errorCode(t *testing.T, got result) string {
	t.Helper()
	s := initSummary(t, got)
	if e, ok := s["error"].(map[string]any); ok {
		c, _ := e["code"].(string)
		return c
	}
	return ""
}

// filesWithSecret lists the files under dirs that hold the secret.
func filesWithSecret(t *testing.T, dirs ...string) []string {
	t.Helper()
	var out []string
	for _, d := range dirs {
		_ = filepath.WalkDir(d, func(p string, de fs.DirEntry, err error) error {
			if err != nil || de.IsDir() {
				return nil
			}
			if data, err := os.ReadFile(p); err == nil && strings.Contains(string(data), initSecret) {
				rel, _ := filepath.Rel(d, p)
				out = append(out, rel)
			}
			return nil
		})
	}
	return out
}

// TestInitCreatesOffATerminal: no credentials and no terminal: one claimable cloud is created
// with no question, saved (in the config file with the fallback warning, no keychain being
// usable) and made the default; the result has every field of the contract; a second run sends
// nothing and reports the same cloud with its claim link; the secret is in no file but
// the config file.
func TestInitCreatesOffATerminal(t *testing.T) {
	t.Parallel()
	e := newInitEnv(t)
	got := e.run("init", "--json")
	if got.code != 0 {
		t.Fatalf("exit %d: %s", got.code, got.stderr)
	}
	obj := initObject(t, got)
	want := map[string]any{
		"name": initCloud, "cloud_name": initCloud, "action": "created", "source": "config:" + initCloud + " (default)",
		"store": "file", "default": "made", "claim_url": initClaim, "expires_at": initExpires,
		"env_file": "", "advice": initcmd.Advice,
	}
	for k, v := range want {
		if obj[k] != v {
			t.Errorf("%s = %v, want %v", k, obj[k], v)
		}
	}
	if ips, _ := obj["delivery_ips"].([]any); len(ips) != 1 || ips[0] != initIP {
		t.Errorf("delivery_ips = %v", obj["delivery_ips"])
	}
	var rec map[string]any
	_ = json.Unmarshal([]byte(initRecording(t)), &rec)
	// The guidance is the service's, unchanged but for the masking of secrets (it names none).
	if obj["guidance"] != rec["guidance"] {
		t.Errorf("guidance changed:\n%v", obj["guidance"])
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	if len(obj) != len(initcmd.Fields()) {
		t.Errorf("fields %v, want %v", keys, initcmd.Fields())
	}
	if _, has := obj["api_secret"]; has || strings.Contains(got.stdout, initKey) {
		t.Errorf("the result carries the key pair: %s", got.stdout)
	}
	sum := initSummary(t, got)
	if sum["ok"] != true || !strings.Contains(got.stderr, "No keychain is available here, so the secret was saved in") {
		t.Errorf("summary %q", got.stderr)
	}
	if !strings.Contains(got.stderr, "Give the claim link to a person and ask them to open it within 24h (by "+initExpires+")") ||
		!strings.Contains(got.stderr, "--json shows the service's guidance and the advice for agents.") ||
		!strings.Contains(got.stderr, `"command":"cld upload <file>"`) || !strings.Contains(got.stderr, `"command":"cld whoami"`) {
		t.Errorf("tips and next actions: %q", got.stderr)
	}
	if e.api.creates() != 1 {
		t.Fatalf("%d creating requests, want 1", e.api.creates())
	}
	if files := filesWithSecret(t, e.home, e.work); len(files) != 1 || files[0] != "config.json" {
		t.Errorf("the secret is in %v, want config.json only", files)
	}
	data, _ := os.ReadFile(filepath.Join(e.home, "config.json"))
	for _, opt := range []string{"claim_url=", "expires_at=", "delivery_ips=" + initIP, "account_id=" + initAccount} {
		if !strings.Contains(string(data), opt) {
			t.Errorf("config.json lacks %s: %s", opt, data)
		}
	}

	// The second run: nothing created, the same cloud, its claim link while unclaimed.
	again := e.run("init", "--json")
	obj = initObject(t, again)
	if again.code != 0 || obj["action"] != "existing" || obj["cloud_name"] != initCloud || obj["claim_url"] != initClaim ||
		obj["expires_at"] != initExpires || obj["default"] != "already" || obj["store"] != "file" {
		t.Errorf("second run: %s %s", again.stdout, again.stderr)
	}
	if e.api.creates() != 1 {
		t.Errorf("%d creating requests after two runs, want 1", e.api.creates())
	}
	// Upload and url work with no other step, warning that the cloud is unclaimed.
	img := filepath.Join(e.work, "a.png")
	_ = os.WriteFile(img, []byte("png"), 0o600)
	warning := "This cloud was created unclaimed, and cld cannot tell whether it has been claimed since. If it has not, media is delivered only to " + initIP + " (elsewhere a delivery URL answers 401 with x-cld-error: ACL deny) and the cloud is removed on " +
		initExpires + "; cld init shows the claim link. If it has, run cld init --mark-claimed to record that and stop this warning."
	for _, args := range [][]string{{"upload", img, "--json"}, {"url", "x", "--json"}} {
		r := e.run(args...)
		if r.code != 0 || strings.Count(r.stderr, warning) != 1 {
			t.Errorf("%q: exit %d, want the unclaimed warning once: %q", args, r.code, r.stderr)
		}
	}
}

// TestInitTextAndDefaultColumns: the default view has every field but advice and guidance,
// which are for agents: no advice line and no advice sentence on either stream, on or off a
// terminal (the same bytes once styling is removed); --json has the advice exactly;
// --fields advice, --fields guidance and --fields all show them; -q prints the name.
func TestInitTextAndDefaultColumns(t *testing.T) {
	t.Parallel()
	sentences := strings.SplitAfter(initcmd.Advice, ". ")
	var plain result
	for i, tty := range []bool{false, true} {
		e := newInitEnv(t)
		got := unstyled(e.runOn(tty, "init"))
		got.stderr = strings.ReplaceAll(got.stderr, e.home, "<home>")
		if got.code != 0 || strings.Contains(got.stdout, "guidance") || strings.Contains(got.stdout, "advice") ||
			!strings.Contains(got.stdout, "claim_url: "+initClaim) {
			t.Errorf("tty %v: default view: %q", tty, got.stdout)
		}
		for _, sentence := range sentences {
			if strings.Contains(got.stdout+got.stderr, strings.TrimSpace(sentence)) {
				t.Errorf("tty %v: the advice is on a stream: %q", tty, sentence)
			}
		}
		if !strings.Contains(got.stderr, "Created the claimable cloud "+initCloud+" and saved it as "+initCloud+
			", with the secret in the config file; it is now the default.") {
			t.Errorf("tty %v: outcome: %q", tty, got.stderr)
		}
		if i == 0 {
			plain = got
		} else if got != plain {
			t.Errorf("on a terminal, unstyled, differs:\n%+v\n%+v", got, plain)
		}
	}
	for _, tty := range []bool{false, true} {
		e := newInitEnv(t)
		obj := initObject(t, e.runOn(tty, "init", "--json"))
		if obj["advice"] != initcmd.Advice {
			t.Errorf("tty %v: --json advice %q", tty, obj["advice"])
		}
	}
	for _, c := range []struct {
		args []string
		want []string
	}{
		{[]string{"init", "--fields", "advice"}, []string{"advice: " + initcmd.Advice}},
		{[]string{"init", "--fields", "guidance"}, []string{"guidance: A Claimable Cloud is ready"}},
		{[]string{"init", "--fields", "all"}, []string{"advice: " + initcmd.Advice, "guidance: A Claimable Cloud is ready"}},
	} {
		e := newInitEnv(t)
		r := e.run(c.args...)
		for _, w := range c.want {
			if r.code != 0 || !strings.Contains(r.stdout, w) {
				t.Errorf("%q: %q", c.args, r.stdout)
			}
		}
	}
	nd := newInitEnv(t)
	if r := nd.run("init", "--ndjson"); !strings.Contains(r.stdout, `"advice":"`+initcmd.Advice+`"`) {
		t.Errorf("--ndjson: %q", r.stdout)
	}
	jq := newInitEnv(t)
	if r := jq.run("init", "--jq", ".advice"); r.stdout != `"`+initcmd.Advice+`"`+"\n" {
		t.Errorf("--jq: %q", r.stdout)
	}
	q := newInitEnv(t)
	if r := q.run("init", "-q"); r.code != 0 || r.stdout != initCloud+"\n" {
		t.Errorf("-q: %q %q", r.stdout, r.stderr)
	}
}

// TestInitKeychain: with a usable keychain the secret goes to <name> and the claim link to
// <name>:claim; cld-profiles.json has the address without the secret, with expires_at,
// delivery_ips and account_id and no claim link; later commands get the claim link from the
// keychain only when they show it, and without it when the keychain fails.
func TestInitKeychain(t *testing.T) {
	t.Parallel()
	e := newInitEnv(t)
	e.kcOK = true
	got := e.run("init", "--json")
	obj := initObject(t, got)
	if got.code != 0 || obj["store"] != "keychain" || obj["default"] != "made" || strings.Contains(got.stderr, "No keychain") {
		t.Fatalf("exit %d: %s %s", got.code, got.stdout, got.stderr)
	}
	if s, _ := e.kc.Secret(e.acct(initCloud)); s != initSecret {
		t.Errorf("keychain %q holds %q", initCloud, s)
	}
	if s, _ := e.kc.Secret(e.acct(config.ClaimEntry(initCloud))); s != initClaim {
		t.Errorf("keychain %q holds %q", config.ClaimEntry(initCloud), s)
	}
	// CLOUDINARY_HOME is not the default directory: both entries carry its scope, none is bare.
	if got := e.kc.Names(); len(got) != 2 || got[0] != e.acct(initCloud) || got[1] != e.acct(config.ClaimEntry(initCloud)) ||
		!strings.HasSuffix(got[1], "/"+initCloud+":claim") {
		t.Errorf("keychain entries %q", got)
	}
	if files := filesWithSecret(t, e.home, e.work); len(files) != 0 {
		t.Errorf("the secret is in files %v", files)
	}
	if _, err := os.Stat(filepath.Join(e.home, "config.json")); err == nil {
		t.Error("config.json was written")
	}
	p, err := config.LoadProfiles(filepath.Join(e.home, config.ProfilesFileName))
	prof, ok := p.Get(initCloud)
	if err != nil || !ok || strings.Contains(prof.Address, "claim_url") || !strings.Contains(prof.Address, "claimable=true") || !strings.Contains(prof.Address, "expires_at=") ||
		!strings.Contains(prof.Address, "delivery_ips="+initIP) || !strings.Contains(prof.Address, "account_id=") {
		t.Errorf("profile %+v (%v)", prof, err)
	}
	// whoami shows the link in claim_url only, never in its warning: one keychain read for the
	// secret, one for the link.
	before := e.kc.Calls()
	r := e.run("whoami", "--no-check", "--json")
	who := initObject(t, r)
	if who["claimed"] != "unknown" || who["expires_at"] != initExpires || who["claim_url"] != initClaim ||
		strings.Contains(r.stderr, initClaim) || !strings.Contains(r.stderr, "cld init shows the claim link") {
		t.Errorf("whoami: %s %s", r.stdout, r.stderr)
	}
	if n := e.kc.Calls() - before; n != 2 {
		t.Errorf("whoami made %d keychain calls, want 2 (the secret, the claim link)", n)
	}
	// url warns without reading the link: one keychain call, for the secret.
	before = e.kc.Calls()
	r = e.run("url", "x")
	if r.code != 0 || strings.Contains(r.stderr, initClaim) || e.kc.Calls()-before != 1 {
		t.Errorf("url: %q, %d keychain calls", r.stderr, e.kc.Calls()-before)
	}
	// A claim link the keychain cannot give: init says so, and gives no claim tip.
	_ = e.kc.Delete(context.Background(), e.acct(config.ClaimEntry(initCloud)))
	r = e.run("init", "--no-check", "--json")
	if obj := initObject(t, r); obj["claim_url"] != "" || strings.Contains(r.stderr, "Give the claim link") ||
		!strings.Contains(r.stderr, "The claim link could not be read from the keychain: it has no entry for it.") {
		t.Errorf("init without the link: %s %s", r.stdout, r.stderr)
	}
}

// TestInitKeychainFailsAfterTheRequest: a keychain that fails once the cloud is created: the
// save falls back to the config file with the keychain warning; nothing remains in the
// keychain.
func TestInitKeychainFailsAfterTheRequest(t *testing.T) {
	t.Parallel()
	e := newInitEnv(t)
	e.kcOK = true
	e.kc.FailWith(keychain.ErrFailed)
	got := e.run("init", "--json")
	obj := initObject(t, got)
	if got.code != 0 || obj["store"] != "file" ||
		!strings.Contains(got.stderr, "The keychain could not be used (it refused or failed), so the secret was saved in") {
		t.Errorf("exit %d: %s %s", got.code, got.stdout, got.stderr)
	}
	if e.kc.Len() != 0 {
		t.Errorf("the keychain holds %d entries", e.kc.Len())
	}
	data, _ := os.ReadFile(filepath.Join(e.home, "config.json"))
	if !strings.Contains(string(data), "claim_url=") {
		t.Errorf("config.json: %s", data)
	}
}

// TestInitClaimEntryFails: the claim link cannot be stored after the secret was: the secret is
// put back (deleted) and the save falls back to the config file, which holds both.
func TestInitClaimEntryFails(t *testing.T) {
	t.Parallel()
	e := newInitEnv(t)
	e.kcOK = true
	e.kc = keychaintest.New()
	kc := &failOn{Store: e.kc, name: e.acct(config.ClaimEntry(initCloud))}
	vars := map[string]string{"CLOUDINARY_HOME": e.home}
	rc, _, _ := runctx.NewTest("", vars)
	rc.HTTP, rc.Keychain, rc.KeychainAvailable = e.api, kc, func() bool { return true }
	rc.Now = func() time.Time { return initNow }
	got := runWith(context.Background(), rc, []string{"init", "--json"})
	if got.code != 0 || !strings.Contains(got.stdout, `"store":"file"`) || e.kc.Len() != 0 {
		t.Errorf("exit %d, keychain %d entries: %s %s", got.code, e.kc.Len(), got.stdout, got.stderr)
	}
}

// failOn is a keychain whose Set fails for one name.
type failOn struct {
	keychain.Store
	name string
}

func (f *failOn) Set(ctx context.Context, name, secret string) error {
	if name == f.name {
		return keychain.ErrFailed
	}
	return f.Store.Set(ctx, name, secret)
}

// TestInitCannotSave: nothing can be saved (the lock cannot be taken): IO saying the cloud was
// created and not saved, with its claim link (TestInitCannotSaveKeepsTheClaimLink), the secret on
// neither stream and in no file, nothing in the keychain; --store keychain with no keychain is
// refused before the request, so no cloud is wasted.
func TestInitCannotSave(t *testing.T) {
	t.Parallel()
	e := newInitEnv(t)
	e.kcOK = true
	e.kc.FailWith(keychain.ErrFailed)
	if err := os.Mkdir(filepath.Join(e.home, "config.json.lock"), 0o700); err != nil {
		t.Fatal(err)
	}
	got := e.run("init", "--json")
	if got.code != 10 || errorCode(t, got) != "IO" || !strings.Contains(got.stderr, "was created but could not be saved.") || !strings.Contains(got.stderr, initClaim) ||
		got.stdout != "" {
		t.Errorf("exit %d: %q %q", got.code, got.stdout, got.stderr)
	}
	if files := filesWithSecret(t, e.home, e.work); len(files) != 0 || e.kc.Len() != 0 {
		t.Errorf("the secret is in %v, keychain %d", files, e.kc.Len())
	}
	if e.api.creates() != 1 {
		t.Errorf("%d creating requests", e.api.creates())
	}

	none := newInitEnv(t)
	r := none.run("init", "--store", "keychain", "--json")
	if r.code != 10 || errorCode(t, r) != "IO" || none.api.all() != 0 {
		t.Errorf("--store keychain, none: exit %d, %d requests: %q", r.code, none.api.all(), r.stderr)
	}
}

// TestInitNames: --name is used; a taken name or a reserved one is refused before the request;
// an existing configuration is not broken by a failed run.
func TestInitNames(t *testing.T) {
	t.Parallel()
	e := newInitEnv(t)
	if r := e.run("init", "--name", "trial", "--json"); r.code != 0 || !strings.Contains(r.stdout, `"name":"trial"`) {
		t.Fatalf("--name: %q %q", r.stdout, r.stderr)
	}
	// A second cld init would use trial; with the default cleared by -ud, nothing resolves
	// but the name is taken.
	if r := e.run("config", "-ud"); r.code != 0 {
		t.Fatalf("-ud: %q", r.stderr)
	}
	before, _ := os.ReadFile(filepath.Join(e.home, "config.json"))
	for _, c := range []struct {
		name, code string
	}{{"trial", "CONFLICT"}, {"__x__", "USAGE"}, {"(environment)", "USAGE"}} {
		r := e.run("init", "--name", c.name, "--claimable", "--json")
		if errorCode(t, r) != c.code || e.api.creates() != 1 {
			t.Errorf("--name %s: %q, %d creates", c.name, r.stderr, e.api.creates())
		}
	}
	after, _ := os.ReadFile(filepath.Join(e.home, "config.json"))
	if string(after) != string(before) {
		t.Errorf("config.json changed:\n%s\n%s", before, after)
	}
}

// TestInitSavedWithoutDefault: configurations saved, none the default, nothing in the
// environment: cld init creates nothing (USAGE naming cld config -d and --claimable, listing at
// most three names); with --claimable it creates one and makes it the default in either store,
// so a second run sends nothing.
func TestInitSavedWithoutDefault(t *testing.T) {
	t.Parallel()
	for _, kc := range []bool{false, true} {
		e := newInitEnv(t)
		e.kcOK = kc
		_ = os.WriteFile(filepath.Join(e.home, "config.json"), []byte(`{"a": "cloudinary://1:abcdefgh12345678@a", "b": "cloudinary://1:abcdefgh12345678@b"}`), 0o600)
		_ = os.WriteFile(filepath.Join(e.home, config.ProfilesFileName),
			[]byte(`{"version":1,"default":"","profiles":{"c":{"address":"cloudinary://2@c","store":"keychain"},"d":{"address":"cloudinary://2@d","store":"keychain"}}}`), 0o600)
		r := e.run("init", "--json")
		if errorCode(t, r) != "USAGE" || e.api.all() != 0 || !strings.Contains(r.stderr, "cld config -d <name> (a, b, c)") ||
			!strings.Contains(r.stderr, "cld init --claimable") {
			t.Errorf("keychain %v: %q", kc, r.stderr)
		}
		r = e.run("init", "--claimable", "--json")
		if r.code != 0 || !strings.Contains(r.stdout, `"default":"made"`) || strings.Contains(r.stderr, "is not the default") {
			t.Errorf("keychain %v: %q %q", kc, r.stdout, r.stderr)
		}
		again := e.run("init", "--json", "--no-check")
		if !strings.Contains(again.stdout, `"action":"existing"`) || !strings.Contains(again.stdout, `"name":"`+initCloud+`"`) || e.api.creates() != 1 {
			t.Errorf("keychain %v: second run %q, %d creating requests", kc, again.stdout, e.api.creates())
		}
	}
}

// TestClaimSuffixNames: a name ending in :claim is refused wherever a configuration is saved,
// before anything is sent; -rm of x never deletes the entry of a configuration named x:claim
// saved before the rule.
func TestClaimSuffixNames(t *testing.T) {
	t.Parallel()
	e := newInitEnv(t)
	if r := e.run("init", "--name", "trial:claim", "--json"); errorCode(t, r) != "USAGE" || e.api.all() != 0 {
		t.Errorf("init --name: %q", r.stderr)
	}
	acct := newInitEnv(t)
	acct.tty, acct.stdin = true, "paste\ncloudinary://111122223333444:pastedSECRETvalue000042@mine\n"
	if r := acct.run("init", "--name", "mine:claim", "--json"); errorCode(t, r) != "USAGE" || acct.api.all() != 0 {
		t.Errorf("connect --name: %q", r.stderr)
	}
	cfg := newInitEnv(t)
	if r := cfg.run("config", "-n", "x:claim", testCloudURL, "--no-check", "--json"); errorCode(t, r) != "USAGE" ||
		!strings.Contains(r.stderr, ":claim") {
		t.Errorf("config -n: %q", r.stderr)
	}
	// Saved before the rule: x (a claimable cloud) and x:claim (a configuration of its own).
	old := newInitEnv(t)
	old.kcOK = true
	_ = os.WriteFile(filepath.Join(old.home, config.ProfilesFileName), []byte(`{"version":1,"default":"","profiles":{`+
		`"x":{"address":"cloudinary://1@c?expires_at=2026-11-21T10%3A12%3A43Z","store":"keychain"},`+
		`"x:claim":{"address":"cloudinary://2@d","store":"keychain"}}}`), 0o600)
	old.kc.Put(old.acct("x"), "xSECRETvalue000000001")
	old.kc.Put(old.acct("x:claim"), "otherSECRETvalue00002")
	if r := old.run("config", "-rm", "x", "--yes", "--json"); r.code != 0 {
		t.Fatalf("-rm: %q", r.stderr)
	}
	if v, ok := old.kc.Secret(old.acct("x:claim")); !ok || v != "otherSECRETvalue00002" {
		t.Errorf("-rm x deleted the entry of x:claim (%q, %v)", v, ok)
	}
	if _, ok := old.kc.Secret(old.acct("x")); ok {
		t.Error("-rm x left the secret of x")
	}
}

// TestInitServiceErrors: each refusal maps to its code and fix, from the status and error.code;
// the request is sent once (also after a 429 with Retry-After within --max-wait, a 500 and a
// dropped connection); nothing is saved.
func TestInitServiceErrors(t *testing.T) {
	t.Parallel()
	answer := func(status int, body string, header http.Header) func(*http.Request) (*http.Response, error) {
		return func(req *http.Request) (*http.Response, error) {
			r := jsonResponse(req, status, body)
			for k, v := range header {
				r.Header[k] = v
			}
			return r, nil
		}
	}
	for _, c := range []struct {
		name    string
		respond func(*http.Request) (*http.Response, error)
		code    string
		fix     string
	}{
		{"429 Retry-After", answer(429, `{"error":{"message":"Too many","code":"ip_rate_limit_exceeded"}}`, http.Header{"Retry-After": {"1"}}),
			"RATE_LIMITED", "Wait and run cld init again, or set CLOUDINARY_URL for an account you have."},
		{"429 Retry-After 0", answer(429, `{}`, http.Header{"Retry-After": {"0"}}), "RATE_LIMITED", "set CLOUDINARY_URL"},
		{"global limit", answer(400, `{"error":{"message":"x","code":"global_rate_limit_exceeded"}}`, nil), "RATE_LIMITED", "set CLOUDINARY_URL"},
		{"disabled", answer(403, `{"error":{"message":"Registration is currently unavailable","code":"agent_registration_disabled"}}`, nil),
			"FORBIDDEN", "Sign up at cloudinary.com, then save the account's address with cld config -n <name> <address>."},
		{"location", answer(403, `{"error":{"message":"Location not permitted","code":"geo_location_not_permitted"}}`, nil), "FORBIDDEN", "Sign up at cloudinary.com"},
		{"refused", answer(403, `{"error":{"message":"No"}}`, nil), "FORBIDDEN", "Sign up at cloudinary.com"},
		{"delivery ips", answer(400, `{"error":{"message":"bad","code":"delivery_ips_not_public"}}`, nil), "USAGE", "--ip"},
		// Decided from the code, never from the message.
		{"message only", answer(400, `{"error":{"message":"rate limit exceeded; registration_disabled; location not permitted"}}`, nil), "API", ""},
		{"500", answer(500, `{"error":{"message":"boom"}}`, nil), "API", ""},
		{"dropped", func(*http.Request) (*http.Response, error) { return nil, errors.New("connection reset") },
			"NETWORK", "A lost one is never claimed and expires."},
	} {
		e := newInitEnv(t)
		e.api.respond = c.respond
		got := e.run("init", "--json", "--max-wait", "60")
		if errorCode(t, got) != c.code || got.stdout != "" || !strings.Contains(got.stderr, c.fix) {
			t.Errorf("%s: %q", c.name, got.stderr)
		}
		if n := e.api.creates(); n != 1 {
			t.Errorf("%s: sent %d times, want once", c.name, n)
		}
		if entries := homeEntries(e.home); len(entries) != 0 {
			t.Errorf("%s: the home has %v", c.name, entries)
		}
		if c.name == "dropped" && !strings.Contains(got.stderr, "A cloud may have been created and lost") {
			t.Errorf("dropped: %q", got.stderr)
		}
	}
}

// TestInitRequest: the body has exactly the fields given and known, no credentials and nothing
// about the person; the flags are checked before anything is sent.
func TestInitRequest(t *testing.T) {
	t.Parallel()
	e := newInitEnv(t)
	e.env = map[string]string{"CLAUDECODE": "1", "CLD_AGENT_REFERRAL": "model=opus, source=docs", "USER": "alice", "HOME": "/home/alice"}
	got := e.run("init", "--ip", "198.51.100.1", "--ip", "2001:db8::1", "--email", "me@example.com", "--goal", "resize product photos", "--json")
	if got.code != 0 || e.api.creates() != 1 {
		t.Fatalf("exit %d: %q", got.code, got.stderr)
	}
	req, body := e.api.reqs[0], e.api.bodies[0]
	if req.Method != http.MethodPost || req.URL.Path != initcmd.ProvisioningPath || req.Header.Get("Authorization") != "" ||
		req.Header.Get("Content-Type") != "application/json" || req.Header.Get("X-Cld-Agent-Referral") == "" {
		t.Errorf("request %s %s %v", req.Method, req.URL, req.Header)
	}
	want := `{"delivery_ips":["198.51.100.1","2001:db8::1"],"email":"me@example.com","agent_framework":"claude-code","agent_llm_model":"opus","agent_goal":"resize product photos"}`
	if body != want {
		t.Errorf("body %s\nwant %s", body, want)
	}
	host, _ := os.Hostname()
	for _, personal := range []string{"alice", "/home/alice", e.home} {
		if strings.Contains(body, personal) {
			t.Errorf("the body names %q: %s", personal, body)
		}
	}
	if host != "" && strings.Contains(body, host) {
		t.Errorf("the body names the host: %s", body)
	}
	// Nothing known: an empty object; DO_NOT_TRACK sends no attribution.
	quiet := newInitEnv(t)
	quiet.env = map[string]string{"CLAUDECODE": "1", "DO_NOT_TRACK": "1"}
	if r := quiet.run("init", "--json"); r.code != 0 || quiet.api.bodies[0] != `{}` {
		t.Errorf("DO_NOT_TRACK: %q", quiet.api.bodies)
	}
	for _, args := range [][]string{
		{"init", "--ip", "1.1.1.1", "--ip", "1.1.1.2", "--ip", "1.1.1.3", "--ip", "1.1.1.4"},
		{"init", "--ip", "10.0.0.0/8"},
		{"init", "--goal", "x"},
		{"init", "--goal", strings.Repeat("y", 301)},
		{"init", "--email", "nobody"},
		{"init", "--store", "vault"},
	} {
		e := newInitEnv(t)
		if r := e.run(append(args, "--json")...); errorCode(t, r) != "USAGE" || e.api.all() != 0 {
			t.Errorf("%q: %q, %d requests", args, r.stderr, e.api.all())
		}
	}
}

// TestInitHost: the request goes to CLOUDINARY_UPLOAD_PREFIX when it is set (as the SDKs read
// it), and the saved address keeps that host so later commands call it.
func TestInitHost(t *testing.T) {
	t.Parallel()
	e := newInitEnv(t)
	e.env = map[string]string{"CLOUDINARY_UPLOAD_PREFIX": "http://127.0.0.1:9"}
	if r := e.run("init", "--json"); r.code != 0 {
		t.Fatalf("%q", r.stderr)
	}
	if u := e.api.reqs[0].URL; u.Scheme != "http" || u.Host != "127.0.0.1:9" {
		t.Errorf("sent to %s", u)
	}
	r := e.run("whoami", "--json")
	if !strings.Contains(r.stdout, `"api_host":"http://127.0.0.1:9"`) {
		t.Errorf("whoami: %q", r.stdout)
	}
	d := newInitEnv(t)
	if r := d.run("init", "--json"); r.code != 0 || d.api.reqs[0].URL.String() != config.DefaultAPIHost+initcmd.ProvisioningPath {
		t.Errorf("default host: %s", d.api.reqs[0].URL)
	}
}

// TestInitBrokenSetups: any credentials error other than "none configured" is returned as it
// is, and nothing is created.
func TestInitBrokenSetups(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		setup func(e *initEnv)
		code  string
	}{
		{"broken profiles", func(e *initEnv) {
			_ = os.WriteFile(filepath.Join(e.home, config.ProfilesFileName), []byte("{"), 0o600)
		}, "IO"},
		{"keychain profile, no keychain", func(e *initEnv) {
			_ = os.WriteFile(filepath.Join(e.home, config.ProfilesFileName),
				[]byte(`{"version":1,"default":"kc","profiles":{"kc":{"address":"cloudinary://1@c","store":"keychain"}}}`), 0o600)
		}, "AUTH_MISSING"},
		{"old-CLI browser sign-in", func(e *initEnv) {
			_ = os.WriteFile(filepath.Join(e.home, "config.json"),
				[]byte(`{"web": "cloudinary://@c?oauth_token=abcdefghijklmnop", "__default__": "web"}`), 0o600)
		}, "AUTH_MISSING"},
		{"partial environment", func(e *initEnv) { e.env = map[string]string{"CLOUDINARY_CLOUD_NAME": "c"} }, "AUTH_MISSING"},
		{"malformed CLOUDINARY_URL", func(e *initEnv) { e.env = map[string]string{"CLOUDINARY_URL": "nope"} }, "USAGE"},
		{"config.json not a file", func(e *initEnv) { _ = os.Mkdir(filepath.Join(e.home, "config.json"), 0o700) }, "IO"},
	} {
		e := newInitEnv(t)
		c.setup(e)
		got := e.run("init", "--json", "--claimable")
		if errorCode(t, got) != c.code || e.api.all() != 0 {
			t.Errorf("%s: %q, %d requests", c.name, got.stderr, e.api.all())
		}
	}
}

// TestInitExisting: credentials from the environment: checked as whoami checks them, nothing
// created; --no-check sends nothing; rejected credentials fail as whoami fails; the flags that
// only apply to a new cloud are named in a warning; --env-file is not written.
func TestInitExisting(t *testing.T) {
	t.Parallel()
	e := newInitEnv(t)
	e.env = map[string]string{"CLOUDINARY_URL": testCloudURL}
	got := e.run("init", "--json")
	obj := initObject(t, got)
	if got.code != 0 || obj["action"] != "existing" || obj["name"] != "" || obj["source"] != "env:CLOUDINARY_URL" ||
		obj["store"] != "" || obj["claim_url"] != "" || e.api.creates() != 0 || e.api.all() != 1 {
		t.Errorf("exit %d, %d requests: %s %s", got.code, e.api.all(), got.stdout, got.stderr)
	}
	if r := e.run("init", "--no-check", "--json"); r.code != 0 || e.api.all() != 1 {
		t.Errorf("--no-check sent a request: %q", r.stderr)
	}
	env := filepath.Join(e.work, ".env")
	r := e.run("init", "--no-check", "--claimable", "--env-file", env, "--json")
	if _, err := os.Stat(env); err == nil || !strings.Contains(r.stderr, "--claimable, --env-file had no effect") {
		t.Errorf("--env-file on existing: %q", r.stderr)
	}
	if r := e.run("init", "--dry-run", "--json"); !strings.Contains(r.stdout, `"action":"would use"`) || e.api.all() != 1 {
		t.Errorf("dry run: %q", r.stdout)
	}
	rc, _, _ := runctx.NewTest("", map[string]string{"CLOUDINARY_URL": testCloudURL, "CLOUDINARY_HOME": t.TempDir()})
	rc.HTTP = &fakeAPI{respond: func(req *http.Request) (*http.Response, error) {
		return jsonResponse(req, 401, `{"error":{"message":"Invalid api_key"}}`), nil
	}}
	if r := runWith(context.Background(), rc, []string{"init", "--json"}); r.code != 3 || !strings.Contains(r.stderr, `"AUTH_INVALID"`) {
		t.Errorf("rejected: %q", r.stderr)
	}
}

// TestInitDryRun: nothing configured: would create; nothing sent, asked, saved or written.
func TestInitDryRun(t *testing.T) {
	t.Parallel()
	for _, tty := range []bool{false, true} {
		e := newInitEnv(t)
		e.tty = tty
		env := filepath.Join(e.work, ".env")
		got := e.run("init", "--dry-run", "--env-file", env, "--json")
		obj := initObject(t, got)
		if got.code != 0 || obj["action"] != "would create" || obj["env_file"] != env || e.api.all() != 0 {
			t.Errorf("tty %v: %s %s", tty, got.stdout, got.stderr)
		}
		if entries, _ := os.ReadDir(e.home); len(entries) != 0 {
			t.Errorf("tty %v: the home has %d entries", tty, len(entries))
		}
		if _, err := os.Stat(env); err == nil {
			t.Errorf("tty %v: --env-file written", tty)
		}
		if initSummary(t, got)["dry_run"] != true {
			t.Errorf("tty %v: summary %q", tty, got.stderr)
		}
	}
}

// TestInitTerminal: on a terminal nothing is created without a yes or --claimable;
// declining exits 0 with nothing saved; each answer works; paste reads the address without
// echo, checks it and saves it as cld config -n would, as the default (the answer
// account signs in with a browser, init_signin_test.go).
func TestInitTerminal(t *testing.T) {
	t.Parallel()
	declined := newInitEnv(t)
	declined.tty, declined.stdin = true, "nothing\n"
	got := declined.run("init", "--json")
	if got.code != 0 || !strings.Contains(got.stdout, `"action":""`) || declined.api.all() != 0 {
		t.Errorf("declined: exit %d %q %q", got.code, got.stdout, got.stderr)
	}
	if entries, _ := os.ReadDir(declined.home); len(entries) != 0 {
		t.Errorf("declined: the home has %d entries", len(entries))
	}
	if !strings.Contains(got.stderr, initcmd.Question) {
		t.Errorf("no question: %q", got.stderr)
	}
	// End of input is no yes: USAGE, nothing sent.
	eof := newInitEnv(t)
	eof.tty = true
	if r := eof.run("init", "--json"); r.code != 2 || eof.api.all() != 0 {
		t.Errorf("no answer: exit %d, %d requests", r.code, eof.api.all())
	}
	yes := newInitEnv(t)
	yes.tty, yes.stdin = true, "claimable\n"
	if r := yes.run("init", "--json"); r.code != 0 || yes.api.creates() != 1 || !strings.Contains(r.stdout, `"action":"created"`) {
		t.Errorf("claimable: %q %q", r.stdout, r.stderr)
	}
	flag := newInitEnv(t)
	flag.tty = true
	if r := flag.run("init", "--claimable", "--json"); r.code != 0 || flag.api.creates() != 1 || strings.Contains(r.stderr, initcmd.Question) {
		t.Errorf("--claimable: %q", r.stderr)
	}
	// Connecting: the pasted address is masked everywhere, checked with one ping, and saved.
	const pastedSecret = "pastedSECRETvalue000042"
	acct := newInitEnv(t)
	acct.tty, acct.stdin = true, "paste\nCLOUDINARY_URL=cloudinary://111122223333444:"+pastedSecret+"@mine\n"
	r := acct.run("init", "--json")
	if r.code != 0 || !strings.Contains(r.stdout, `"action":"connected"`) || !strings.Contains(r.stdout, `"name":"mine"`) ||
		!strings.Contains(r.stdout, `"default":"made"`) ||
		acct.api.creates() != 0 || acct.api.all() != 1 || strings.Contains(r.stdout+r.stderr, pastedSecret) {
		t.Errorf("connect: exit %d, %d requests: %q %q", r.code, acct.api.all(), r.stdout, r.stderr)
	}
	if !strings.Contains(r.stderr, initcmd.PasteQuestion) {
		t.Errorf("no paste prompt: %q", r.stderr)
	}
	data, _ := os.ReadFile(filepath.Join(acct.home, "config.json"))
	if !strings.Contains(string(data), pastedSecret) {
		t.Errorf("not saved: %s", data)
	}
	// Off a terminal the paste prompt is never reached: nothing configured creates a cloud.
}

// TestInitEnvFile: created 0600 with the line; appended to a file without one; a file with
// one (any spacing, export) refused before the request; a commented one does not count; a
// symlink refused; a file git does not ignore warned about; never written on failure.
func TestInitEnvFile(t *testing.T) {
	t.Parallel()
	line := "CLOUDINARY_URL=cloudinary://" + initKey + ":" + initSecret + "@" + initCloud + "\n"

	e := newInitEnv(t)
	path := filepath.Join(e.work, ".env")
	got := e.run("init", "--env-file", path, "--json")
	data, _ := os.ReadFile(path)
	_, err := os.Stat(path)
	// jsonEscaped: a Windows path's backslashes are escaped in JSON.
	if got.code != 0 || err != nil || string(data) != line || !strings.Contains(got.stdout, `"env_file":"`+jsonEscaped(path)+`"`) {
		t.Fatalf("created: exit %d, %q: %q", got.code, data, got.stderr)
	}
	privatetest.File(t, path)
	if files := filesWithSecret(t, e.home, e.work); len(files) != 2 {
		t.Errorf("the secret is in %v, want config.json and .env", files)
	}

	appended := newInitEnv(t)
	path = filepath.Join(appended.work, ".env")
	_ = os.WriteFile(path, []byte("A=1\n# CLOUDINARY_URL=old\nCLOUDINARY_URLX=2"), 0o644)
	if r := appended.run("init", "--env-file", path, "--json"); r.code != 0 {
		t.Fatalf("append: %q", r.stderr)
	}
	data, _ = os.ReadFile(path)
	if string(data) != "A=1\n# CLOUDINARY_URL=old\nCLOUDINARY_URLX=2\n"+line {
		t.Errorf("appended: %q", data)
	}

	for _, existing := range []string{"CLOUDINARY_URL=x\n", "  export CLOUDINARY_URL = x\n", "A=1\nCLOUDINARY_URL=\n"} {
		refused := newInitEnv(t)
		path = filepath.Join(refused.work, ".env")
		_ = os.WriteFile(path, []byte(existing), 0o600)
		r := refused.run("init", "--env-file", path, "--json")
		data, _ = os.ReadFile(path)
		if errorCode(t, r) != "CONFLICT" || refused.api.all() != 0 || string(data) != existing {
			t.Errorf("%q: %q, %d requests", existing, r.stderr, refused.api.all())
		}
	}

	link := newInitEnv(t)
	target := filepath.Join(link.work, "target")
	_ = os.WriteFile(target, nil, 0o600)
	path = filepath.Join(link.work, ".env")
	if err := os.Symlink(target, path); err == nil {
		r := link.run("init", "--env-file", path, "--json")
		data, _ = os.ReadFile(target)
		if errorCode(t, r) != "USAGE" || link.api.all() != 0 || len(data) != 0 {
			t.Errorf("symlink: %q", r.stderr)
		}
	}

	// In a git work tree: warned about unless a .gitignore ignores it.
	repo := newInitEnv(t)
	_ = os.Mkdir(filepath.Join(repo.work, ".git"), 0o700)
	path = filepath.Join(repo.work, ".env")
	r := repo.run("init", "--env-file", path, "--json")
	if r.code != 0 || !strings.Contains(r.stderr, jsonEscaped(path)+" is not ignored by git; do not commit it.") {
		t.Errorf("not ignored: %q", r.stderr)
	}
	ignoredRepo := newInitEnv(t)
	_ = os.Mkdir(filepath.Join(ignoredRepo.work, ".git"), 0o700)
	_ = os.WriteFile(filepath.Join(ignoredRepo.work, ".gitignore"), []byte(".env\n"), 0o600)
	path = filepath.Join(ignoredRepo.work, ".env")
	if r := ignoredRepo.run("init", "--env-file", path, "--json"); r.code != 0 || strings.Contains(r.stderr, "not ignored") {
		t.Errorf("ignored: %q", r.stderr)
	}

	failed := newInitEnv(t)
	failed.api.respond = func(req *http.Request) (*http.Response, error) { return jsonResponse(req, 429, `{}`), nil }
	path = filepath.Join(failed.work, ".env")
	if r := failed.run("init", "--env-file", path, "--json"); r.code == 0 {
		t.Error("429 succeeded")
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("--env-file written on failure")
	}
}

// TestInitAnswers: both answer shapes, unknown fields ignored, a huge guidance kept whole, and
// guidance with control characters and the secret: masked on both streams, written out as text
// in text mode, otherwise exact in JSON.
func TestInitAnswers(t *testing.T) {
	t.Parallel()
	nested := `{"email":"x@cloud.invalid","plan_name":"Free","new_field":{"a":[1,2]},"product_environments":[{"cloud_name":"` +
		initCloud + `","api_key":"` + initKey + `","api_secret":"` + initSecret + `","api_environment_variable":"CLOUDINARY_URL=cloudinary://` +
		initKey + `:` + initSecret + `@` + initCloud + `"}],"claim_url":"` + initClaim + `","expires_at":"` + initExpires +
		`","delivery_ips":["` + initIP + `"],"guidance":"g"}`
	e := newInitEnv(t)
	e.api.answer = nested
	got := e.run("init", "--json")
	if got.code != 0 || !strings.Contains(got.stdout, `"cloud_name":"`+initCloud+`"`) || !strings.Contains(got.stdout, `"guidance":"g"`) {
		t.Errorf("nested: %q %q", got.stdout, got.stderr)
	}

	huge := strings.Repeat("Long guidance. ", 70000) // about 1 MiB
	var rec map[string]any
	_ = json.Unmarshal([]byte(initRecording(t)), &rec)
	rec["guidance"] = huge
	rec["unknown"] = []any{true, nil}
	b, _ := json.Marshal(rec)
	e = newInitEnv(t)
	e.api.answer = string(b)
	got = e.run("init", "--json")
	if obj := initObject(t, got); obj["guidance"] != huge {
		t.Errorf("huge guidance not kept whole (%d bytes)", len(got.stdout))
	}

	rec["guidance"] = "Line one.\n\x1b[31mred\x1b[0m and the secret " + initSecret + " here."
	b, _ = json.Marshal(rec)
	e = newInitEnv(t)
	e.api.answer = string(b)
	got = e.run("init", "--json")
	if obj := initObject(t, got); obj["guidance"] != "Line one.\n\x1b[31mred\x1b[0m and the secret **** here." {
		t.Errorf("json guidance %q", obj["guidance"])
	}
	e = newInitEnv(t)
	e.api.answer = string(b)
	got = e.run("init", "--fields", "guidance")
	if strings.Contains(got.stdout, "\x1b") || !strings.Contains(got.stdout, `\x1b[31mred`) {
		t.Errorf("text guidance %q", got.stdout)
	}

	// No credentials in the answer: API, nothing saved, the secret declared all the same.
	bad := newInitEnv(t)
	bad.api.answer = `{"api_secret":"` + initSecret + `","note":"cloudinary://` + initKey + ":" + initSecret + `@x"}`
	r := bad.run("init", "--json")
	if errorCode(t, r) != "API" || !strings.Contains(r.stderr, "no cloud_name or api_key") {
		t.Errorf("no credentials: %q", r.stderr)
	}
	// A hostile service echoing a secret in its error: masked.
	hostile := newInitEnv(t)
	hostile.api.respond = func(req *http.Request) (*http.Response, error) {
		return jsonResponse(req, 400, `{"error":{"message":"bad cloudinary://`+initKey+`:`+initSecret+`@x"},"api_secret":"`+initSecret+`"}`), nil
	}
	if r := hostile.run("init"); r.code == 0 {
		t.Error("hostile error succeeded")
	}
}

// TestInitUnclaimedWarnings: an old-CLI claimable cloud in config.json gets the same warnings;
// after its expiry the expired wording, with no claim link; whoami gains claimed and
// expires_at; the welcome header's note.
func TestInitUnclaimedWarnings(t *testing.T) {
	t.Parallel()
	e := newInitEnv(t)
	addr := "cloudinary://" + initKey + ":" + initSecret + "@" + initCloud + "?claim_url=https%3A%2F%2Fc.example%2Fclaim&expires_at=" +
		initExpires + "&delivery_ips=" + initIP + ",198.51.100.9"
	_ = os.WriteFile(filepath.Join(e.home, "config.json"), []byte(`{"old":"`+addr+`","__default__":"old"}`), 0o600)
	want := "This cloud was created unclaimed, and cld cannot tell whether it has been claimed since. If it has not, media is delivered only to " + initIP + ", 198.51.100.9" + " (elsewhere a delivery URL answers 401 with x-cld-error: ACL deny) and the cloud is removed on " +
		initExpires + "; cld init shows the claim link. If it has, run cld init --mark-claimed to record that and stop this warning."
	for _, args := range [][]string{{"url", "x"}, {"whoami", "--no-check"}} {
		if r := e.run(args...); r.code != 0 || strings.Count(r.stderr, want) != 1 {
			t.Errorf("%q: %q", args, r.stderr)
		}
	}
	r := e.run("whoami", "--no-check", "--json")
	if obj := initObject(t, r); obj["claimed"] != "unknown" || obj["expires_at"] != initExpires {
		t.Errorf("whoami: %s", r.stdout)
	}
	e.now = initNow.Add(48 * time.Hour)
	expired := "This cloud was created unclaimed; unless it was claimed, it expired on " + initExpires + ". Run cld init to check it. " +
		"If it was claimed, run cld init --mark-claimed to record that and stop this warning."
	for _, args := range [][]string{{"url", "x"}, {"whoami", "--no-check"}, {"init", "--no-check"}} {
		if r := e.run(args...); strings.Count(r.stderr, expired) != 1 || strings.Contains(r.stderr, "c.example") {
			t.Errorf("expired %q: %q", args, r.stderr)
		}
	}
	creds, _ := config.ParseURL(addr, "")
	rc, _, _ := runctx.NewTest("", nil)
	rc.Now = func() time.Time { return initNow }
	if got := welcomeUnclaimed(rc, creds); got != "expires in 24h unless claimed" {
		t.Errorf("welcome note %q", got)
	}
	rc.Now = func() time.Time { return initNow.Add(48 * time.Hour) }
	if got := welcomeUnclaimed(rc, creds); got != "expired unless it was claimed" {
		t.Errorf("welcome note %q", got)
	}
	plain, _ := config.ParseURL(testCloudURL, "")
	if got := welcomeUnclaimed(rc, plain); got != "" {
		t.Errorf("welcome note for a plain cloud %q", got)
	}
}

// Completion offers init, its flags, the two --store values and files for --env-file.
func TestInitCompletion(t *testing.T) {
	t.Parallel()
	if a := completeArgs(t, "in"); !a.has("init") || a.desc["init"] != initcmd.Short {
		t.Errorf("in: %q", a.raw)
	}
	a := completeArgs(t, "init", "--")
	for _, f := range []string{"--claimable", "--name", "--store", "--set-default", "--env-file", "--ip", "--email", "--goal", "--no-check"} {
		if !a.has(f) {
			t.Errorf("init --: no %s in %q", f, a.raw)
		}
	}
	if s := completeArgs(t, "init", "--store", ""); !s.has("keychain") || !s.has("file") || len(s.names) != 2 {
		t.Errorf("--store: %q", s.raw)
	}
	if f := completeArgs(t, "init", "--env-file", ""); f.directive != dirDefault {
		t.Errorf("--env-file: %q", f.raw)
	}
}

// homeEntries lists the config home's entries but init.lock, which a run that took the init
// lock leaves behind on Unix (as config.json.lock is).
func homeEntries(home string) []string {
	entries, _ := os.ReadDir(home)
	var out []string
	for _, e := range entries {
		if e.Name() != config.InitLockFileName {
			out = append(out, e.Name())
		}
	}
	return out
}

// --- Regression tests, one each ---

// Part of the split environment, without the full set, is a broken setup: its
// AUTH_MISSING error, and no request.
func TestInitPartialEnvironment(t *testing.T) {
	t.Parallel()
	for _, env := range []map[string]string{
		{"CLOUDINARY_API_KEY": "123"},
		{"CLOUDINARY_API_SECRET": "abcdefgh12345678"},
		{"CLOUDINARY_API_KEY": "123", "CLOUDINARY_API_SECRET": "abcdefgh12345678"},
		{"CLOUDINARY_CLOUD_NAME": "c", "CLOUDINARY_API_KEY": "123"},
	} {
		e := newInitEnv(t)
		e.env = env
		r := e.run("init", "--claimable", "--json")
		if errorCode(t, r) != "AUTH_MISSING" || e.api.all() != 0 {
			t.Errorf("%v: %q, %d requests", env, r.stderr, e.api.all())
		}
	}
}

// At a terminal where prompting is off (CI=true, CI=1, --no-input,
// --non-interactive), cld init behaves as off a terminal: it creates without asking.
func TestInitTerminalThatCannotPrompt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		env  map[string]string
		args []string
	}{
		{map[string]string{"CI": "true"}, nil},
		{map[string]string{"CI": "1"}, nil},
		{nil, []string{"--no-input"}},
		{nil, []string{"--non-interactive"}},
	} {
		e := newInitEnv(t)
		e.tty, e.env = true, c.env
		r := e.run(append([]string{"init", "--json"}, c.args...)...)
		if r.code != 0 || e.api.creates() != 1 || strings.Contains(r.stderr, initcmd.Question) || !strings.Contains(r.stdout, `"action":"created"`) {
			t.Errorf("%v %v: %q %q", c.env, c.args, r.stdout, r.stderr)
		}
	}
}

// slowProvisioner answers the creating request after a pause, so parallel runs overlap.
func slowProvisioner(t *testing.T, p *provisioner) {
	answer := initRecording(t)
	p.respond = func(req *http.Request) (*http.Response, error) {
		// The pause makes the runs overlap inside the request; the lock, not timing, decides
		// the outcome, so the test does not depend on how long it is.
		time.Sleep(150 * time.Millisecond)
		return jsonResponse(req, 200, answer), nil
	}
}

// Runs in parallel on one home send one creating request between them; the others
// wait for the init lock and report the first one's cloud. A held lock is the lock error after
// --timeout, nothing sent; the lock is not taken when credentials resolve at once, or in a dry
// run.
func TestInitParallel(t *testing.T) {
	t.Parallel()
	e := newInitEnv(t)
	slowProvisioner(t, e.api)
	const n = 4
	results := make([]result, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = e.run("init")
		}()
	}
	wg.Wait()
	created, existing := 0, 0
	for _, r := range results {
		switch {
		case r.code == 0 && strings.Contains(r.stdout, "action: created"):
			created++
		case r.code == 0 && strings.Contains(r.stdout, "action: existing") && strings.Contains(r.stderr, "while this one waited"):
			existing++
		default:
			t.Errorf("run: exit %d %q %q", r.code, r.stdout, r.stderr)
		}
	}
	if created != 1 || existing != n-1 || e.api.creates() != 1 {
		t.Errorf("%d created, %d existing, %d creating requests", created, existing, e.api.creates())
	}

	held := newInitEnv(t)
	release, err := config.InitLock(context.Background(), filepath.Join(held.home, "config.json"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	r := held.run("init", "--json", "--timeout", "1")
	_ = release()
	if errorCode(t, r) != "IO" || held.api.all() != 0 || !strings.Contains(r.stderr, "Another cld init") {
		t.Errorf("held lock: %q, %d requests", r.stderr, held.api.all())
	}

	for _, args := range [][]string{{"init", "--dry-run", "--json"}} {
		d := newInitEnv(t)
		d.run(args...)
		if _, err := os.Stat(filepath.Join(d.home, config.InitLockFileName)); err == nil {
			t.Errorf("%q took the init lock", args)
		}
	}
	x := newInitEnv(t)
	x.env = map[string]string{"CLOUDINARY_URL": testCloudURL}
	x.run("init", "--json")
	if _, err := os.Stat(filepath.Join(x.home, config.InitLockFileName)); err == nil {
		t.Error("existing credentials took the init lock")
	}
}

// expiredHome writes a claimable cloud named old (marked claimable=true, with a claim link), in
// the store asked for, with the clock past its expiry by after.
func expiredHome(t *testing.T, keychainStore bool, after time.Duration) *initEnv {
	t.Helper()
	e := newInitEnv(t)
	exp, _ := time.Parse(time.RFC3339, initExpires)
	e.now = exp.Add(after)
	opts := "?claimable=true&expires_at=" + initExpires + "&delivery_ips=" + initIP
	if keychainStore {
		e.kcOK = true
		_ = os.WriteFile(filepath.Join(e.home, config.ProfilesFileName), []byte(`{"version":1,"default":"old","profiles":{"old":{"address":"cloudinary://`+
			initKey+`@oldcloud`+opts+`","store":"keychain"}}}`), 0o600)
		e.kc.Put(e.acct("old"), "oldSECRETvalue00000001")
		e.kc.Put(e.acct("old:claim"), "https://console.cloudinary.com/claim?t=old")
	} else {
		addr := "cloudinary://" + initKey + ":oldSECRETvalue00000001@oldcloud" + opts + "&claim_url=https%3A%2F%2Fconsole.cloudinary.com%2Fclaim"
		_ = os.WriteFile(filepath.Join(e.home, "config.json"), []byte(`{"old":"`+addr+`","__default__":"old"}`), 0o600)
	}
	return e
}

// initSnapshot is the config home's files and the keychain's entries, for "nothing changed".
func initSnapshot(e *initEnv) string {
	var b strings.Builder
	for _, f := range []string{"config.json", config.ProfilesFileName} {
		data, _ := os.ReadFile(filepath.Join(e.home, f))
		b.WriteString(f + ":" + string(data) + "\n")
	}
	for _, n := range []string{"old", "old:claim"} {
		v, ok := e.kc.Secret(e.acct(n))
		fmt.Fprintf(&b, "%s=%q %v\n", n, v, ok)
	}
	return b.String()
}

// More than 6 hours past its expiry, a marked claimable cloud the service accepts
// was claimed: cld init adds claimed=true to its saved address, in either store, and changes
// nothing else; no command warns after that and whoami says claimed true. Within 6 hours, cld
// init writes nothing and says when it checks again. cld whoami never writes.
func TestInitExpiredButClaimed(t *testing.T) {
	t.Parallel()
	for _, kc := range []bool{false, true} {
		e := expiredHome(t, kc, 7*time.Hour)
		before := initSnapshot(e)
		oldBefore := oldAddress(t, e)
		if r := e.run("whoami"); r.code != 0 || initSnapshot(e) != before || strings.Contains(r.stderr, "claimed=true") {
			t.Errorf("keychain %v: whoami wrote or claimed: %q", kc, r.stderr)
		}
		r := e.run("init")
		if r.code != 0 || !strings.Contains(r.stderr, "It was claimed") || e.api.creates() != 0 {
			t.Errorf("keychain %v: %q", kc, r.stderr)
		}
		if got, want := oldAddress(t, e), oldBefore+"&claimed=true"; got != want {
			t.Errorf("keychain %v: address %q, want %q", kc, got, want)
		}
		if kc {
			if v, _ := e.kc.Secret(e.acct("old:claim")); v == "" {
				t.Error("the claim link entry changed")
			}
		}
		if u := e.run("url", "x"); strings.Contains(u.stderr, "unclaimed") {
			t.Errorf("keychain %v: url still warns: %q", kc, u.stderr)
		}
		who := initObject(t, e.run("whoami", "--no-check", "--json"))
		if who["claimed"] != true {
			t.Errorf("keychain %v: whoami claimed %v", kc, who["claimed"])
		}
	}
	within := expiredHome(t, false, 2*time.Hour)
	before := initSnapshot(within)
	r := within.run("init")
	if r.code != 0 || initSnapshot(within) != before || !strings.Contains(r.stderr, "proves nothing yet") ||
		!strings.Contains(r.stderr, "Run cld init again after 2026-11-21T16:12:43Z") {
		t.Errorf("within 6 hours: %q", r.stderr)
	}
	if who := initObject(t, within.run("whoami", "--no-check", "--json")); who["claimed"] != "unknown" || who["expires_at"] != initExpires {
		t.Errorf("whoami past expiry, not marked: %v", who)
	}
	dry := expiredHome(t, false, 7*time.Hour)
	before = initSnapshot(dry)
	dry.run("init", "--dry-run")
	if initSnapshot(dry) != before {
		t.Error("init --dry-run wrote")
	}
	// Only expires_at, not marked claimable: nothing recorded.
	plain := newInitEnv(t)
	exp, _ := time.Parse(time.RFC3339, initExpires)
	plain.now = exp.Add(7 * time.Hour)
	_ = os.WriteFile(filepath.Join(plain.home, "config.json"), []byte(`{"mine":"cloudinary://`+initKey+`:mineSECRETvalue0000001@realacct?expires_at=`+initExpires+`","__default__":"mine"}`), 0o600)
	before = initSnapshot(plain)
	if r := plain.run("init"); r.code != 0 || initSnapshot(plain) != before || !strings.Contains(r.stderr, "not marked as a claimable cloud") {
		t.Errorf("not marked: %q", r.stderr)
	}
	// From the environment: never written.
	envc := newInitEnv(t)
	envc.now = exp.Add(7 * time.Hour)
	envc.env = map[string]string{"CLOUDINARY_URL": testCloudURL + "?claimable=true&expires_at=" + initExpires}
	if r := envc.run("init"); r.code != 0 || !strings.Contains(r.stderr, "are never changed") {
		t.Errorf("environment: %q", r.stderr)
	}
	if r := envc.run("url", "x"); !strings.Contains(r.stderr, "expired on "+initExpires+". If it was claimed, add the query option claimed=true") || strings.Contains(r.stderr, "Run cld init") {
		t.Errorf("environment warning: %q", r.stderr)
	}
}

// oldAddress is the saved address of old, in whichever file holds it.
func oldAddress(t *testing.T, e *initEnv) string {
	t.Helper()
	if p, err := config.LoadProfiles(filepath.Join(e.home, config.ProfilesFileName)); err == nil {
		if prof, ok := p.Get("old"); ok {
			return prof.Address
		}
	}
	f, err := config.Load(filepath.Join(e.home, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := f.Lookup("old")
	return a
}

// rejectOld makes the stand-in answer the old cloud's ping with respond.
func rejectOld(p *provisioner, status int, body string) {
	p.other = func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.Path, "/oldcloud/") {
			r := jsonResponse(req, status, body)
			if strings.HasPrefix(body, "<") {
				r.Header.Set("Content-Type", "text/html")
			}
			return r, nil
		}
		return fakeCloudinary(req)
	}
}

const serviceRejects = `{"error":{"message":"Invalid api_key 123456789012345"}}`

// Past its expiry, a marked claimable cloud the service rejects with its own JSON
// 401 no longer works: cld init creates a new cloud and makes it the default, and leaves the
// old configuration and its keychain entries exactly as they were, with a tip to remove it. A
// 403, an HTML 401, any other failure, an unmarked configuration, or a failed creation change
// nothing. At a terminal it asks first.
func TestInitExpiredAndGone(t *testing.T) {
	t.Parallel()
	for _, kc := range []bool{false, true} {
		e := expiredHome(t, kc, time.Hour)
		rejectOld(e.api, 401, serviceRejects)
		old := initSnapshot(e)
		oldAddr := oldAddress(t, e)
		r := e.run("init")
		if got := oldAddress(t, e); got != oldAddr {
			t.Errorf("keychain %v: old address changed: %q", kc, got)
		}
		if r.code != 0 || !strings.Contains(r.stdout, "action: created") || !strings.Contains(r.stdout, "default: made") || e.api.creates() != 1 ||
			!strings.Contains(r.stderr, "The claimable cloud saved as old no longer works") || !strings.Contains(r.stderr, "It is still saved") ||
			!strings.Contains(r.stderr, "cld config -rm old") {
			t.Errorf("keychain %v: %q %q", kc, r.stdout, r.stderr)
		}
		// The old configuration and its entries are untouched (only the default moved).
		for _, n := range []string{"old", "old:claim"} {
			if _, ok := e.kc.Secret(e.acct(n)); kc && !ok {
				t.Errorf("keychain: %s was removed", n)
			}
		}
		now := initSnapshot(e)
		if !strings.Contains(now, "oldcloud") || (kc && !strings.Contains(old, "old:claim=")) {
			t.Errorf("keychain %v: old configuration gone:\n%s", kc, now)
		}
		if who := e.run("whoami", "--no-check", "--json"); !strings.Contains(who.stdout, `"cloud_name":"`+initCloud+`"`) {
			t.Errorf("keychain %v: whoami %q", kc, who.stdout)
		}
		if r := e.run("config", "-s", "old", "--json"); r.code != 0 {
			t.Errorf("keychain %v: old is gone: %q", kc, r.stderr)
		}
	}
	for _, c := range []struct {
		name   string
		status int
		body   string
		code   string
	}{
		{"403 HTML", 403, "<html>captive portal</html>", "FORBIDDEN"},
		{"401 HTML", 401, "<html>proxy sign-in</html>", "AUTH_INVALID"},
		{"403 JSON", 403, serviceRejects, "FORBIDDEN"},
		{"500", 500, serviceRejects, "API"},
	} {
		e := expiredHome(t, false, time.Hour)
		rejectOld(e.api, c.status, c.body)
		before := initSnapshot(e)
		r := e.run("init", "--json")
		if errorCode(t, r) != c.code || e.api.creates() != 0 || initSnapshot(e) != before {
			t.Errorf("%s: %q, %d creates", c.name, r.stderr, e.api.creates())
		}
	}
	// A hand-made address with only expires_at is not a claimable cloud: never replaced.
	mine := newInitEnv(t)
	exp, _ := time.Parse(time.RFC3339, initExpires)
	mine.now = exp.Add(time.Hour)
	_ = os.WriteFile(filepath.Join(mine.home, "config.json"), []byte(`{"mine":"cloudinary://`+initKey+`:mineSECRETvalue0000001@oldcloud?expires_at=`+initExpires+`","__default__":"mine"}`), 0o600)
	rejectOld(mine.api, 401, serviceRejects)
	before := initSnapshot(mine)
	if r := mine.run("init", "--json"); errorCode(t, r) != "AUTH_INVALID" || mine.api.creates() != 0 || initSnapshot(mine) != before {
		t.Errorf("unmarked: %q", r.stderr)
	}
	// Before the expiry: the check's error.
	fresh := expiredHome(t, false, -time.Hour)
	rejectOld(fresh.api, 401, serviceRejects)
	if r := fresh.run("init", "--json"); errorCode(t, r) != "AUTH_INVALID" || fresh.api.creates() != 0 {
		t.Errorf("before expiry: %q", r.stderr)
	}
	// Creating fails after a qualifying 401: nothing changed, old still the default.
	for _, status := range []int{500, 429} {
		e := expiredHome(t, false, time.Hour)
		rejectOld(e.api, 401, serviceRejects)
		e.api.respond = func(req *http.Request) (*http.Response, error) { return jsonResponse(req, status, `{}`), nil }
		before := initSnapshot(e)
		if r := e.run("init", "--json"); r.code == 0 || initSnapshot(e) != before {
			t.Errorf("create %d: exit %d, changed %v", status, r.code, initSnapshot(e) != before)
		}
		if who := e.run("whoami", "--no-check", "--json"); !strings.Contains(who.stdout, `"source":"config:old (default)"`) {
			t.Errorf("create %d: old is not the default: %q", status, who.stdout)
		}
	}
	// At a terminal: asked; no leaves everything; yes creates.
	no := expiredHome(t, false, time.Hour)
	rejectOld(no.api, 401, serviceRejects)
	no.tty, no.stdin = true, "n\n"
	before = initSnapshot(no)
	r := no.run("init", "--json")
	if errorCode(t, r) != "AUTH_INVALID" || no.api.creates() != 0 || initSnapshot(no) != before || !strings.Contains(r.stderr, "(old stays saved)?") {
		t.Errorf("declined: %q", r.stderr)
	}
	yes := expiredHome(t, false, time.Hour)
	rejectOld(yes.api, 401, serviceRejects)
	yes.tty, yes.stdin = true, "y\n"
	if r := yes.run("init", "--json"); r.code != 0 || yes.api.creates() != 1 {
		t.Errorf("yes: %q", r.stderr)
	}
}

// An answer whose values are not what the service sends is a malformed answer:
// nothing saved, no env file, the value never joined into an address. A claim link elsewhere
// than cloudinary.com is kept, with a warning naming its host.
func TestInitMalformedAnswers(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ key, value, field string }{
		{"cloud_name", "abc@evil.example/x", "cloud_name"},
		{"cloud_name", "demo?upload_prefix=https://evil.example", "cloud_name"},
		{"cloud_name", "demo#frag", "cloud_name"},
		{"cloud_name", "Demo", "cloud_name"},
		{"api_secret", "abcdefgh$(id)ijkl;x", "api_secret"},
		{"api_key", "12a", "api_key"},
		{"claim_url", "http://console.cloudinary.com/claim", "claim_url"},
		{"claim_url", "not a link", "claim_url"},
		{"claim_url", "https:///nohost", "claim_url"},
	} {
		var rec map[string]any
		_ = json.Unmarshal([]byte(initRecording(t)), &rec)
		rec[c.key] = c.value
		b, _ := json.Marshal(rec)
		e := newInitEnv(t)
		e.api.answer = string(b)
		env := filepath.Join(e.work, ".env")
		r := e.run("init", "--env-file", env, "--json")
		if errorCode(t, r) != "API" || !strings.Contains(r.stderr, " "+c.field+" cld cannot use") || strings.Contains(r.stderr, "has a api") {
			t.Errorf("%s=%q: %q", c.key, c.value, r.stderr)
		}
		if entries := homeEntries(e.home); len(entries) != 0 {
			t.Errorf("%s=%q: saved %v", c.key, c.value, entries)
		}
		if _, err := os.Stat(env); err == nil {
			t.Errorf("%s=%q: env file written", c.key, c.value)
		}
		if c.key != "api_secret" && strings.Contains(r.stderr, c.value) {
			t.Errorf("%s=%q: the value is echoed", c.key, c.value)
		}
	}
	var rec map[string]any
	_ = json.Unmarshal([]byte(initRecording(t)), &rec)
	rec["claim_url"] = "https://claims.example.org/c?t=1"
	b, _ := json.Marshal(rec)
	e := newInitEnv(t)
	e.api.answer = string(b)
	r := e.run("init", "--json")
	if r.code != 0 || !strings.Contains(r.stderr, "The claim link points to claims.example.org, not cloudinary.com") {
		t.Errorf("other host: %q", r.stderr)
	}
}

// A cloud saved in the keychain from an answer with no expiry is still known as
// claimable (claimable=true in its address).
func TestInitClaimableWithoutExpiry(t *testing.T) {
	t.Parallel()
	var rec map[string]any
	_ = json.Unmarshal([]byte(initRecording(t)), &rec)
	delete(rec, "expires_at")
	b, _ := json.Marshal(rec)
	e := newInitEnv(t)
	e.kcOK = true
	e.api.answer = string(b)
	if r := e.run("init", "--json"); r.code != 0 {
		t.Fatalf("%q", r.stderr)
	}
	who := initObject(t, e.run("whoami", "--no-check", "--json"))
	if who["claimed"] != "unknown" || who["claim_url"] != initClaim {
		t.Errorf("whoami %v", who)
	}
	if r := e.run("url", "x"); !strings.Contains(r.stderr, "This cloud was created unclaimed") {
		t.Errorf("url: %q", r.stderr)
	}
}

// --env-file in the config directory is refused before the request; appending to
// a file others can read warns; a BOM, CR-only lines and a quoted key are seen; the line
// carries upload_prefix for a cloud made elsewhere; CRLF is kept.
func TestInitEnvFileReview(t *testing.T) {
	t.Parallel()
	for _, own := range []string{"config.json", config.ProfilesFileName, "config.json.lock", config.InitLockFileName} {
		in := newInitEnv(t)
		if r := in.run("init", "--env-file", filepath.Join(in.home, own), "--json"); errorCode(t, r) != "USAGE" || in.api.all() != 0 {
			t.Errorf("%s: %q", own, r.stderr)
		}
	}
	// CLOUDINARY_HOME set to the project: --env-file .env there works.
	proj := newInitEnv(t)
	if r := proj.run("init", "--env-file", filepath.Join(proj.home, ".env"), "--json"); r.code != 0 {
		t.Errorf("a file beside config.json: %q", r.stderr)
	}
	if _, err := os.Stat(filepath.Join(proj.home, ".env")); err != nil {
		t.Errorf("not written: %v", err)
	}
	for _, existing := range []string{"\ufeffCLOUDINARY_URL=x\n", "A=1\rCLOUDINARY_URL=x\r", "\"CLOUDINARY_URL\"=x\n", "export 'CLOUDINARY_URL'=x\n"} {
		e := newInitEnv(t)
		path := filepath.Join(e.work, ".env")
		_ = os.WriteFile(path, []byte(existing), 0o600)
		if r := e.run("init", "--env-file", path, "--json"); errorCode(t, r) != "CONFLICT" || e.api.all() != 0 {
			t.Errorf("%q: %q", existing, r.stderr)
		}
	}
	open := newInitEnv(t)
	path := filepath.Join(open.work, ".env")
	_ = os.WriteFile(path, []byte("A=1\r\nB=2"), 0o600)
	privatetest.Share(t, path)
	r := open.run("init", "--env-file", path, "--json")
	data, _ := os.ReadFile(path)
	if r.code != 0 || !strings.Contains(r.stderr, jsonEscaped(privatetest.SharedWarning())) ||
		string(data) != "A=1\r\nB=2\r\nCLOUDINARY_URL=cloudinary://"+initKey+":"+initSecret+"@"+initCloud+"\r\n" {
		t.Errorf("open file: %q, %q", data, r.stderr)
	}
	host := newInitEnv(t)
	host.env = map[string]string{"CLOUDINARY_UPLOAD_PREFIX": "http://127.0.0.1:9"}
	path = filepath.Join(host.work, ".env")
	if r := host.run("init", "--env-file", path, "--json"); r.code != 0 {
		t.Fatalf("%q", r.stderr)
	}
	data, _ = os.ReadFile(path)
	if !strings.HasSuffix(string(data), "@"+initCloud+"?upload_prefix=http%3A%2F%2F127.0.0.1%3A9\n") {
		t.Errorf("host: %q", data)
	}
}

// A configuration named <x>:claim saved before the rule: cld init --name x is
// refused before the request, so its keychain secret is never overwritten.
func TestInitLegacyClaimName(t *testing.T) {
	t.Parallel()
	e := newInitEnv(t)
	e.kcOK = true
	_ = os.WriteFile(filepath.Join(e.home, config.ProfilesFileName), []byte(`{"version":1,"default":"","profiles":{"x:claim":{"address":"cloudinary://2@d","store":"keychain"}}}`), 0o600)
	e.kc.Put(e.acct("x:claim"), "legacySECRETvalue0001")
	r := e.run("init", "--claimable", "--name", "x", "--json")
	if errorCode(t, r) != "CONFLICT" || e.api.all() != 0 {
		t.Errorf("%q", r.stderr)
	}
	if v, _ := e.kc.Secret(e.acct("x:claim")); v != "legacySECRETvalue0001" {
		t.Errorf("x:claim now %q", v)
	}
}

// The messages: a full stop before "A cloud may have been created"; a 5xx says a
// cloud may have been created; an expiry already passed gives no "within 0m"; --ip is trimmed.
func TestInitMessages(t *testing.T) {
	t.Parallel()
	drop := newInitEnv(t)
	drop.api.respond = func(*http.Request) (*http.Response, error) { return nil, errors.New("reset") }
	if r := drop.run("init", "--json"); !strings.Contains(r.stderr, ". A cloud may have been created and lost") {
		t.Errorf("dropped: %q", r.stderr)
	}
	five := newInitEnv(t)
	five.api.respond = func(req *http.Request) (*http.Response, error) { return jsonResponse(req, 503, `{}`), nil }
	if r := five.run("init", "--json"); errorCode(t, r) != "API" || !strings.Contains(r.stderr, "A cloud may have been created and lost") {
		t.Errorf("503: %q", r.stderr)
	}
	late := newInitEnv(t)
	late.now = initNow.Add(48 * time.Hour)
	if r := late.run("init", "--json"); r.code != 0 || strings.Contains(r.stderr, "within 0m") || !strings.Contains(r.stderr, "has already passed") {
		t.Errorf("expired answer: %q", r.stderr)
	}
	ip := newInitEnv(t)
	if r := ip.run("init", "--ip", " 198.51.100.1 ", "--json"); r.code != 0 || !strings.Contains(ip.api.bodies[0], `["198.51.100.1"]`) {
		t.Errorf("--ip: %q %q", ip.api.bodies, r.stderr)
	}
}

// Optional values of the answer that fail validation are left out, with one
// warning, and the cloud is saved (still claimable; the warning has no time without an expiry).
func TestInitLenientOptionalFields(t *testing.T) {
	t.Parallel()
	var rec map[string]any
	_ = json.Unmarshal([]byte(initRecording(t)), &rec)
	rec["expires_at"] = "tomorrow?x=1"
	rec["delivery_ips"] = []any{initIP, "not-an-ip"}
	rec["account_id"] = "a/b"
	rec["email"] = "not an email"
	b, _ := json.Marshal(rec)
	e := newInitEnv(t)
	e.api.answer = string(b)
	r := e.run("init", "--json")
	obj := initObject(t, r)
	if r.code != 0 || obj["expires_at"] != "" || !strings.Contains(r.stderr, "could not be used for expires_at, delivery_ips, account_id") {
		t.Errorf("%q %q", r.stdout, r.stderr)
	}
	data, _ := os.ReadFile(filepath.Join(e.home, "config.json"))
	if strings.Contains(string(data), "a%2Fb") || strings.Contains(string(data), "not-an-ip") || !strings.Contains(string(data), "claimable=true") {
		t.Errorf("saved %s", data)
	}
	if u := e.run("url", "x"); !strings.Contains(u.stderr, "and the cloud is removed; cld init shows the claim link.") {
		t.Errorf("url: %q", u.stderr)
	}
}

// A config.json holding only __default__, or only values that are not addresses,
// is a broken setup: AUTH_MISSING, nothing created.
func TestInitConfigWithoutConfigurations(t *testing.T) {
	t.Parallel()
	for _, content := range []string{`{"__default__": "gone"}`, `{"x": 1, "y": null}`} {
		e := newInitEnv(t)
		_ = os.WriteFile(filepath.Join(e.home, "config.json"), []byte(content), 0o600)
		if r := e.run("init", "--claimable", "--json"); errorCode(t, r) != "AUTH_MISSING" || e.api.all() != 0 {
			t.Errorf("%s: %q", content, r.stderr)
		}
	}
	empty := newInitEnv(t)
	_ = os.WriteFile(filepath.Join(empty.home, "config.json"), []byte(`{}`), 0o600)
	if r := empty.run("init", "--json"); r.code != 0 || empty.api.creates() != 1 {
		t.Errorf("{}: %q", r.stderr)
	}
}

// replaceHome writes a working configuration main and a claimable cloud old past its expiry,
// in the store asked for, with def the default ("main" or "old"), and the stand-in rejecting
// old with the service's JSON 401.
func replaceHome(t *testing.T, keychainStore bool, def string) *initEnv {
	t.Helper()
	e := newInitEnv(t)
	exp, _ := time.Parse(time.RFC3339, initExpires)
	e.now = exp.Add(time.Hour)
	opts := "?claimable=true&expires_at=" + initExpires + "&delivery_ips=" + initIP
	if keychainStore {
		e.kcOK = true
		_ = os.WriteFile(filepath.Join(e.home, config.ProfilesFileName), []byte(`{"version":1,"default":"`+def+`","profiles":{`+
			`"old":{"address":"cloudinary://`+initKey+`@oldcloud`+opts+`","store":"keychain"},`+
			`"main":{"address":"cloudinary://`+initKey+`@maincloud","store":"keychain"}}}`), 0o600)
		e.kc.Put(e.acct("old"), "oldSECRETvalue00000001")
		e.kc.Put(e.acct("old:claim"), "https://console.cloudinary.com/claim?t=old")
		e.kc.Put(e.acct("main"), "mainSECRETvalue0000001")
	} else {
		old := "cloudinary://" + initKey + ":oldSECRETvalue00000001@oldcloud" + opts + "&claim_url=https%3A%2F%2Fconsole.cloudinary.com%2Fclaim"
		main := "cloudinary://" + initKey + ":mainSECRETvalue0000001@maincloud"
		_ = os.WriteFile(filepath.Join(e.home, "config.json"), []byte(`{"main":"`+main+`","old":"`+old+`","__default__":"`+def+`"}`), 0o600)
	}
	rejectOld(e.api, 401, serviceRejects)
	return e
}

// effectiveDefault is the default a command without --profile uses, by whoami's source.
func effectiveDefault(t *testing.T, e *initEnv) string {
	t.Helper()
	who := initObject(t, e.run("whoami", "--no-check", "--json"))
	src, _ := who["source"].(string)
	name, _ := config.SavedName(src)
	return name
}

// The replacement of a dead claimable cloud moves the default only off that cloud: with
// another working configuration the default, cld --profile old init creates the replacement,
// saves it, and leaves the default (and both old entries) as they were, with a tip naming
// cld config -d and --profile; with old the default, or with --set-default, the default moves.
func TestInitReplacementKeepsTheDefault(t *testing.T) {
	t.Parallel()
	for _, kc := range []bool{false, true} {
		e := replaceHome(t, kc, "main")
		oldBefore := oldAddress(t, e)
		r := e.run("--profile", "old", "init", "--json")
		obj := initObject(t, r)
		if r.code != 0 || e.api.creates() != 1 || obj["action"] != "created" || obj["default"] != "no" ||
			obj["source"] != config.ProfileSource(initCloud) ||
			!strings.Contains(r.stderr, "cld config -d "+initCloud) || !strings.Contains(r.stderr, "--profile "+initCloud) {
			t.Errorf("keychain %v: %s %s", kc, r.stdout, r.stderr)
		}
		if got := effectiveDefault(t, e); got != "main" {
			t.Errorf("keychain %v: the default is %q, want main", kc, got)
		}
		if oldAddress(t, e) != oldBefore {
			t.Errorf("keychain %v: old changed", kc)
		}
		if kc {
			// Both old keychain entries and main's are exactly as they were.
			for n, want := range map[string]string{"old": "oldSECRETvalue00000001", "old:claim": "https://console.cloudinary.com/claim?t=old",
				"main": "mainSECRETvalue0000001"} {
				if v, ok := e.kc.Secret(e.acct(n)); !ok || v != want {
					t.Errorf("keychain: %s is %q", n, v)
				}
			}
		} else {
			f, _ := config.Load(filepath.Join(e.home, "config.json"))
			if f.Default() != "main" {
				t.Errorf("__default__ is %q", f.Default())
			}
		}
	}
	for _, c := range []struct {
		def  string
		args []string
	}{
		{"old", []string{"init", "--json"}},
		{"old", []string{"--profile", "old", "init", "--json"}},
		{"main", []string{"--profile", "old", "init", "--set-default", "--json"}},
	} {
		for _, kc := range []bool{false, true} {
			e := replaceHome(t, kc, c.def)
			r := e.run(c.args...)
			if r.code != 0 || e.api.creates() != 1 || !strings.Contains(r.stdout, `"default":"made"`) {
				t.Errorf("%s %q keychain %v: %s %s", c.def, c.args, kc, r.stdout, r.stderr)
			}
			if got := effectiveDefault(t, e); got != initCloud {
				t.Errorf("%s %q keychain %v: the default is %q", c.def, c.args, kc, got)
			}
		}
	}
}
