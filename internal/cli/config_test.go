package cli

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private/privatetest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// `cld config` through cli.Execute: every acceptance scenario of the three
// user stories, every row of the contract's error table, the old flags through the real
// pre-pass, and masking in every mode and failure path. Each run has its own temporary config
// directory (CLOUDINARY_HOME) and the fake API; none touches a real home.

// Dummy credentials; none is real. Each secret is long enough to be masked.
const (
	cfgKeyA    = "123456789012345"
	cfgSecretA = "savedPRODsecretValue-0001"
	cfgURLA    = "cloudinary://" + cfgKeyA + ":" + cfgSecretA + "@prodcloud"

	cfgKeyB    = "987654321098765"
	cfgSecretB = "savedDEVsecretValue-0002"
	cfgURLB    = "cloudinary://" + cfgKeyB + ":" + cfgSecretB + "@devcloud"

	cfgOAuthTok   = "oauthTOKENvalue-1234567890"
	cfgRefreshTok = "refreshTOKENvalue-0987654321"
	cfgURLOAuth   = "cloudinary://@browsercloud?oauth_token=" + cfgOAuthTok + "&refresh_token=" + cfgRefreshTok

	cfgProxyPass = "proxyPASSWORD-99887766"
	cfgKeyP      = "111122223333444"
	cfgSecretP   = "savedPROXYsecretValue-0003"
	cfgURLProxy  = "cloudinary://" + cfgKeyP + ":" + cfgSecretP + "@proxycloud?api_proxy=http://puser:" + cfgProxyPass + "@proxy.example.test:8080"

	// The address given on the command line, and a second value for the same name.
	cfgKeyNew     = "999988887777666"
	cfgSecretNew  = "commandLINEsecret-555555"
	cfgURLNew     = "cloudinary://" + cfgKeyNew + ":" + cfgSecretNew + "@newcloud"
	cfgSecretNew2 = "commandLINEsecret-666666"
	cfgURLNew2    = "cloudinary://" + cfgKeyNew + ":" + cfgSecretNew2 + "@newcloud"
)

// cfgFile is a config file the old CLI could have written: two API-key entries, a browser
// sign-in, an entry with a proxy password, and a default, in the old CLI's layout.
const cfgFile = "{\n  \"prod\": \"" + cfgURLA + "\",\n  \"__default__\": \"prod\",\n  \"dev\": \"" + cfgURLB +
	"\",\n  \"browser\": \"" + cfgURLOAuth + "\",\n  \"proxy\": \"" + cfgURLProxy + "\"\n}"

// cfgSecrets are every value that must never reach a stream, with the user information of each
// address and the basic-auth value made from each key pair.
func cfgSecrets() []string {
	out := []string{cfgSecretA, cfgSecretB, cfgOAuthTok, cfgRefreshTok, cfgProxyPass, cfgSecretP, cfgSecretNew, cfgSecretNew2,
		cfgURLA, cfgURLB, cfgURLOAuth, cfgURLProxy, cfgURLNew, cfgURLNew2, "puser:" + cfgProxyPass}
	for _, kp := range [][2]string{{cfgKeyA, cfgSecretA}, {cfgKeyB, cfgSecretB}, {cfgKeyP, cfgSecretP}, {cfgKeyNew, cfgSecretNew}, {cfgKeyNew, cfgSecretNew2}} {
		out = append(out, kp[0]+":"+kp[1], base64.StdEncoding.EncodeToString([]byte(kp[0]+":"+kp[1])))
	}
	return out
}

// cfgHome is one test's config directory: CLOUDINARY_HOME points at dir.
type cfgHome struct {
	t    *testing.T
	dir  string
	path string // config.json
}

func newCfgHome(t *testing.T) *cfgHome {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "cfg")
	return &cfgHome{t: t, dir: dir, path: filepath.Join(dir, "config.json")}
}

// write writes config.json (0600) and an empty lock file beside it, both at an old time, so a
// change of either is seen.
func (h *cfgHome) write(content string) {
	h.t.Helper()
	if err := os.MkdirAll(h.dir, 0o700); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(h.path, []byte(content), 0o600); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(h.path+".lock", nil, 0o644); err != nil {
		h.t.Fatal(err)
	}
	old := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, p := range []string{h.path, h.path + ".lock"} {
		if err := os.Chtimes(p, old, old); err != nil {
			h.t.Fatal(err)
		}
	}
}

func (h *cfgHome) read() string {
	h.t.Helper()
	b, err := os.ReadFile(h.path)
	if err != nil {
		h.t.Fatal(err)
	}
	return string(b)
}

// snapshot describes the config directory's tree: each path, mode, size, time and content hash
// ("" when the directory does not exist).
func (h *cfgHome) snapshot() string {
	h.t.Helper()
	var b strings.Builder
	err := filepath.Walk(h.dir, func(p string, info os.FileInfo, err error) error {
		if os.IsNotExist(err) && p == h.dir {
			return filepath.SkipDir
		}
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(h.dir, p)
		fmt.Fprintf(&b, "%s %v %d %d", rel, info.Mode(), info.Size(), info.ModTime().UnixNano())
		if !info.IsDir() {
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			fmt.Fprintf(&b, " %x", sha256.Sum256(data))
		}
		b.WriteString("\n")
		return nil
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return b.String()
}

// cfgOpts are a run's conditions besides its arguments.
type cfgOpts struct {
	env       map[string]string // added to CLOUDINARY_HOME; no CLOUDINARY_URL unless set here
	terminals int               // stdin, stdout, stderr as bits 0, 1, 2
	stdin     string            // read only on a terminal; "" with terminals 0 fails if read
	respond   func(*http.Request) (*http.Response, error)
}

// run runs args with CLOUDINARY_HOME set to h.dir and the fake API (pingOK unless respond is
// set), and fails the test if any of cfgSecrets is on either stream.
func (h *cfgHome) run(o cfgOpts, args ...string) (result, *fakeAPI) {
	h.t.Helper()
	env := map[string]string{"CLOUDINARY_HOME": h.dir}
	for k, v := range o.env {
		env[k] = v
	}
	rc, _, _ := runctx.NewTest(o.stdin, env)
	api := &fakeAPI{respond: pingOK}
	if o.respond != nil {
		api.respond = o.respond
	}
	rc.HTTP = api
	if o.stdin == "" {
		rc.Stdin = unreadStdin{h.t}
	}
	rc.StdinIsTerminal, rc.StdoutIsTerminal, rc.StderrIsTerminal = o.terminals&1 != 0, o.terminals&2 != 0, o.terminals&4 != 0
	got := runWith(h.t.Context(), rc, args)
	cfgNoLeak(h.t, fmt.Sprintf("%q", args), got)
	return got, api
}

// cfgNoLeak fails the test if a secret of cfgSecrets, in any escaped form, is on either stream.
func cfgNoLeak(t *testing.T, where string, got result) {
	t.Helper()
	for _, v := range cfgSecrets() {
		for _, form := range secretForms(v) {
			if strings.Contains(got.stdout, form) || strings.Contains(got.stderr, form) {
				t.Errorf("%s: %q reached a stream: stdout %q, stderr %q", where, form, got.stdout, got.stderr)
			}
		}
	}
}

// wantFailure checks a --json run failed with code, its exit code and a fix holding every one
// of fix, with stdout empty, and returns the error object.
func wantFailure(t *testing.T, where string, got result, code clierr.Code, fix ...string) map[string]any {
	t.Helper()
	if got.code != clierr.ExitCode(code) || got.stdout != "" {
		t.Errorf("%s: exit %d, stdout %q, stderr %q; want %s (exit %d)", where, got.code, got.stdout, got.stderr, code, clierr.ExitCode(code))
		return nil
	}
	e := errorOf(t, got.stderr)
	if e["code"] != string(code) || e["fix"] == "" {
		t.Errorf("%s: error %v, want %s with a fix", where, e, code)
	}
	for _, f := range fix {
		if !strings.Contains(fmt.Sprint(e["fix"]), f) {
			t.Errorf("%s: fix %q does not name %q", where, e["fix"], f)
		}
	}
	return e
}

// ---- See what is saved and what is in use ----

func TestConfigList(t *testing.T) {
	t.Parallel()
	h := newCfgHome(t)
	h.write(cfgFile)
	before := h.snapshot()
	env := map[string]string{"CLOUDINARY_URL": cfgURLB}
	got, api := h.run(cfgOpts{env: env}, "config", "-ls", "--json")
	if got.code != 0 || len(api.requests()) != 0 {
		t.Fatalf("exit %d, %d requests, stderr %q", got.code, len(api.requests()), got.stderr)
	}
	type row struct {
		Name, CloudName, Type, Source string
		Default, Active               bool
	}
	var rows []struct {
		Name      string `json:"name"`
		CloudName string `json:"cloud_name"`
		Type      string `json:"type"`
		Source    string `json:"source"`
		Default   bool   `json:"default"`
		Active    bool   `json:"active"`
	}
	if err := json.Unmarshal([]byte(got.stdout), &rows); err != nil {
		t.Fatal(err)
	}
	var have []row
	for _, r := range rows {
		have = append(have, row{r.Name, r.CloudName, r.Type, r.Source, r.Default, r.Active})
	}
	want := []row{
		{"(environment)", "devcloud", "api_key", "environment", false, false},
		{"prod", "prodcloud", "api_key", "saved", true, true},
		{"dev", "devcloud", "api_key", "saved", false, false},
		{"browser", "browsercloud", "oauth", "saved", false, false},
		{"proxy", "proxycloud", "api_key", "saved", false, false},
	}
	if !slices.Equal(have, want) {
		t.Errorf("rows %+v\nwant %+v", have, want)
	}
	if !strings.HasPrefix(got.stdout, `[{"name":"(environment)","cloud_name":"devcloud","type":"api_key","source":"environment","store":"","default":false,"active":false}`) {
		t.Errorf("field order: %q", got.stdout)
	}
	// -j is --json; the table and -q show the same rows.
	j, _ := h.run(cfgOpts{env: env}, "config", "-ls", "-j")
	if j.stdout != got.stdout || j.stderr != got.stderr {
		t.Errorf("-j differs from --json: %q %q", j.stdout, j.stderr)
	}
	q, _ := h.run(cfgOpts{env: env}, "config", "-ls", "-q")
	if q.stdout != "(environment)\nprod\ndev\nbrowser\nproxy\n" {
		t.Errorf("-q: %q", q.stdout)
	}
	if after := h.snapshot(); after != before {
		t.Errorf("-ls changed the config directory:\n%s\nwas\n%s", after, before)
	}
}

func TestConfigShow(t *testing.T) {
	t.Parallel()
	h := newCfgHome(t)
	h.write(cfgFile)
	before := h.snapshot()
	got, api := h.run(cfgOpts{}, "config", "-s", "proxy", "--json")
	if got.code != 0 || len(api.requests()) != 0 {
		t.Fatalf("exit %d, stderr %q", got.code, got.stderr)
	}
	want := `{"name":"proxy","type":"api_key","cloud_name":"proxycloud","api_key":"` + cfgKeyP +
		`","api_secret":"****","source":"saved","store":"file","default":false,"active":false,"api_proxy":"http://proxy.example.test:8080"}` + "\n"
	if got.stdout != want {
		t.Errorf("stdout %q\nwant %q", got.stdout, want)
	}
	// A browser sign-in: its tokens are never shown.
	got, _ = h.run(cfgOpts{}, "config", "-s", "browser", "--json")
	if got.code != 0 || !strings.Contains(got.stdout, `"type":"oauth"`) || !strings.Contains(got.stdout, `"oauth_token":"****"`) {
		t.Errorf("browser: exit %d, stdout %q", got.code, got.stdout)
	}
	// An unknown name: NOT_FOUND with the closest name and -ls in the fix.
	got, _ = h.run(cfgOpts{}, "config", "-s", "prd", "--json")
	wantFailure(t, "-s prd", got, clierr.NotFound, "prod", "cld config -ls")
	// Bare config shows the configuration in use: the default, prod.
	got, _ = h.run(cfgOpts{}, "config", "--json")
	if got.code != 0 || !strings.HasPrefix(got.stdout, `{"name":"prod","type":"api_key","cloud_name":"prodcloud","api_key":"`+cfgKeyA+`","api_secret":"****","source":"saved","store":"file","default":true,"active":true}`) {
		t.Errorf("bare config: exit %d, stdout %q", got.code, got.stdout)
	}
	// --profile, and the old root-position -C, choose another.
	for _, args := range [][]string{{"config", "--profile", "dev", "--json"}, {"-C", "dev", "config", "--json"}, {"--config_saved", "dev", "config", "--json"}} {
		got, _ = h.run(cfgOpts{}, args...)
		if got.code != 0 || !strings.HasPrefix(got.stdout, `{"name":"dev","type":"api_key","cloud_name":"devcloud"`) || !strings.Contains(got.stdout, `"active":true`) {
			t.Errorf("%q: exit %d, stdout %q", args, got.code, got.stdout)
		}
	}
	got, _ = h.run(cfgOpts{}, "-C", "dev", "config", "-ls", "--json")
	if !strings.Contains(got.stdout, `{"name":"dev","cloud_name":"devcloud","type":"api_key","source":"saved","store":"file","default":false,"active":true}`) {
		t.Errorf("-C dev -ls: %q", got.stdout)
	}
	// A -c address at the root is the command-line row, in use, and bare config shows it.
	got, _ = h.run(cfgOpts{}, "-c", cfgURLNew, "config", "-ls", "--json")
	if got.code != 0 || !strings.HasPrefix(got.stdout, `[{"name":"(command-line)","cloud_name":"newcloud","type":"api_key","source":"command-line","store":"","default":false,"active":true}`) {
		t.Errorf("-c -ls: exit %d, stdout %q", got.code, got.stdout)
	}
	got, _ = h.run(cfgOpts{}, "-c", cfgURLNew, "config", "--json")
	if got.code != 0 || !strings.HasPrefix(got.stdout, `{"name":"(command-line)","type":"api_key","cloud_name":"newcloud","api_key":"`+cfgKeyNew+`","api_secret":"****","source":"command-line"`) {
		t.Errorf("-c config: exit %d, stdout %q", got.code, got.stdout)
	}
	if after := h.snapshot(); after != before {
		t.Errorf("reading changed the config directory:\n%s\nwas\n%s", after, before)
	}
}

// With nothing configured, bare config is AUTH_MISSING; -ls is empty; neither creates the
// directory.
func TestConfigNothingConfigured(t *testing.T) {
	t.Parallel()
	h := newCfgHome(t)
	got, _ := h.run(cfgOpts{}, "config", "--json")
	wantFailure(t, "config", got, clierr.AuthMissing)
	got, _ = h.run(cfgOpts{}, "config", "-ls", "--json")
	if got.code != 0 || got.stdout != "[]\n" {
		t.Errorf("-ls: exit %d, stdout %q", got.code, got.stdout)
	}
	if _, err := os.Stat(h.dir); !os.IsNotExist(err) {
		t.Errorf("a read created the config directory: %v", err)
	}
}

// Every read, in every mode, leaves both files byte for byte and time for time unchanged and
// creates nothing.
func TestConfigReadsChangeNothing(t *testing.T) {
	t.Parallel()
	h := newCfgHome(t)
	h.write(cfgFile)
	before := h.snapshot()
	for _, args := range [][]string{{"config"}, {"config", "-ls"}, {"config", "-s", "dev"}, {"config", "-s", "nope"}, {"config", "-ls", "-j"},
		{"config", "-ls", "--ndjson"}, {"config", "-ls", "-q"}, {"config", "--jq", ".name"}, {"config", "-s", "browser", "--quiet"}} {
		got, api := h.run(cfgOpts{}, args...)
		if len(api.requests()) != 0 {
			t.Errorf("%q: %d requests", args, len(api.requests()))
		}
		if after := h.snapshot(); after != before {
			t.Errorf("%q (exit %d) changed the config directory:\n%s\nwas\n%s", args, got.code, after, before)
		}
	}
}

// ---- Save a configuration ----

func TestConfigSave(t *testing.T) {
	t.Parallel()
	h := newCfgHome(t)
	// The first save into an empty home: checked once with the new address's key pair, then
	// written with mode 0600 and made the default.
	got, api := h.run(cfgOpts{}, "config", "-n", "prod", cfgURLNew, "--json")
	if got.code != 0 || got.stdout != `{"name":"prod","cloud_name":"newcloud","action":"saved","default":"made","store":"file"}`+"\n" {
		t.Fatalf("exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
	reqs := api.requests()
	if len(reqs) != 1 || reqs[0].Method != http.MethodGet || reqs[0].URL.Path != "/v1_1/newcloud/ping" {
		t.Fatalf("requests %v", reqs)
	}
	if user, pass, ok := reqs[0].BasicAuth(); !ok || user != cfgKeyNew || pass != cfgSecretNew {
		t.Errorf("the check did not use the new address's key pair")
	}
	if want := "{\n  \"prod\": \"" + cfgURLNew + "\",\n  \"__default__\": \"prod\"\n}"; h.read() != want {
		t.Errorf("file %q, want %q", h.read(), want)
	}
	privatetest.File(t, h.path)
	privatetest.Dir(t, h.dir)
	// Saving the same address again is a no-op: no check, no write.
	before := h.snapshot()
	got, api = h.run(cfgOpts{}, "config", "-n", "prod", cfgURLNew, "--json")
	if got.code != 0 || got.stdout != `{"name":"prod","cloud_name":"newcloud","action":"unchanged","default":"already","store":"file"}`+"\n" ||
		len(api.requests()) != 0 || h.snapshot() != before {
		t.Errorf("same again: exit %d, stdout %q, %d requests", got.code, got.stdout, len(api.requests()))
	}
	// A second one with --no-check: nothing asked; not the default; a tip says how to use it.
	got, api = h.run(cfgOpts{}, "config", "-n", "dev", cfgURLB, "--no-check")
	if got.code != 0 || len(api.requests()) != 0 || !strings.Contains(got.stderr, "--profile dev") {
		t.Errorf("--no-check: exit %d, %d requests, stderr %q", got.code, len(api.requests()), got.stderr)
	}
	// -url saves under the cloud name; --set-default makes it the default.
	got, _ = h.run(cfgOpts{}, "config", "-url", cfgURLA, "--set-default", "--json")
	if got.code != 0 || got.stdout != `{"name":"prodcloud","cloud_name":"prodcloud","action":"saved","default":"made","store":"file"}`+"\n" {
		t.Errorf("-url: exit %d, stdout %q", got.code, got.stdout)
	}
	if want := "{\n  \"prod\": \"" + cfgURLNew + "\",\n  \"__default__\": \"prodcloud\",\n  \"dev\": \"" + cfgURLB +
		"\",\n  \"prodcloud\": \"" + cfgURLA + "\"\n}"; h.read() != want {
		t.Errorf("file %q\nwant %q", h.read(), want)
	}
}

// An entry added to a file the old CLI wrote keeps every other entry's bytes and place.
func TestConfigSaveKeepsTheOldBytes(t *testing.T) {
	t.Parallel()
	h := newCfgHome(t)
	h.write(cfgFile)
	got, _ := h.run(cfgOpts{}, "config", "-n", "new", cfgURLNew, "--no-check")
	if got.code != 0 {
		t.Fatalf("exit %d, stderr %q", got.code, got.stderr)
	}
	if want := strings.TrimSuffix(cfgFile, "\n}") + ",\n  \"new\": \"" + cfgURLNew + "\"\n}"; h.read() != want {
		t.Errorf("file %q\nwant %q", h.read(), want)
	}
}

// With the environment configured, the first saved configuration does not become the default.
func TestConfigSaveWithTheEnvironment(t *testing.T) {
	t.Parallel()
	h := newCfgHome(t)
	got, _ := h.run(cfgOpts{env: map[string]string{"CLOUDINARY_URL": cfgURLB}}, "config", "-n", "prod", cfgURLNew, "--no-check", "--json")
	if got.code != 0 || got.stdout != `{"name":"prod","cloud_name":"newcloud","action":"saved","default":"no","store":"file"}`+"\n" {
		t.Errorf("exit %d, stdout %q", got.code, got.stdout)
	}
}

func TestConfigSaveRejected(t *testing.T) {
	t.Parallel()
	h := newCfgHome(t)
	h.write(cfgFile)
	before := h.snapshot()
	echo := func(req *http.Request) (*http.Response, error) {
		return jsonResponse(req, 401, fakeJSON(map[string]any{"error": map[string]any{
			"message": "Invalid credentials for " + req.URL.String() + " with " + req.Header.Get("Authorization") + " " + cfgSecretNew}})), nil
	}
	for _, mode := range [][]string{{"--json"}, nil, {"--quiet"}} {
		got, _ := h.run(cfgOpts{respond: echo}, append([]string{"config", "-n", "x", cfgURLNew}, mode...)...)
		if got.code != clierr.ExitCode(clierr.AuthInvalid) || got.stdout != "" {
			t.Errorf("%q: exit %d, stdout %q", mode, got.code, got.stdout)
		}
		if mode != nil && mode[0] == "--json" {
			wantFailure(t, "rejected", got, clierr.AuthInvalid, "--no-check")
		}
	}
	if h.snapshot() != before {
		t.Errorf("a rejected save changed the config directory")
	}
}

// A name that holds another value: off a terminal without --yes, USAGE naming --yes and nothing
// written; with --yes, replaced; on a terminal, asked: n keeps it, y replaces it.
func TestConfigReplace(t *testing.T) {
	t.Parallel()
	h := newCfgHome(t)
	h.write("{\n  \"prod\": \"" + cfgURLNew + "\"\n}")
	before := h.snapshot()
	for _, cond := range nonInteractiveConditions() {
		terminals := 0
		if cond.terminal {
			terminals = 7
		}
		args := append([]string{"config", "-n", "prod", cfgURLNew2, "--no-check", "--json"}, cond.flags...)
		got, _ := h.run(cfgOpts{env: cond.env, terminals: terminals}, args...)
		wantFailure(t, cond.name, got, clierr.Usage, "--yes")
		if h.snapshot() != before {
			t.Errorf("%s: the file changed", cond.name)
		}
	}
	got, _ := h.run(cfgOpts{terminals: 7, stdin: "n\n"}, "config", "-n", "prod", cfgURLNew2, "--no-check", "--json")
	if got.code != 0 || !strings.Contains(got.stdout, `"action":"unchanged"`) || h.snapshot() != before {
		t.Errorf("answer n: exit %d, stdout %q", got.code, got.stdout)
	}
	got, _ = h.run(cfgOpts{terminals: 7, stdin: "y\n"}, "config", "-n", "prod", cfgURLNew2, "--no-check", "--json")
	if got.code != 0 || !strings.Contains(got.stdout, `"action":"replaced"`) || !strings.Contains(h.read(), cfgSecretNew2) {
		t.Errorf("answer y: exit %d, stdout %q", got.code, got.stdout)
	}
	// The answer y made the lone entry the default, by the old rules; it stays so.
	got, _ = h.run(cfgOpts{}, "config", "-n", "prod", cfgURLNew, "--no-check", "--yes", "--json")
	if got.code != 0 || got.stdout != `{"name":"prod","cloud_name":"newcloud","action":"replaced","default":"already","store":"file"}`+"\n" ||
		!strings.Contains(h.read(), cfgSecretNew) {
		t.Errorf("--yes: exit %d, stdout %q", got.code, got.stdout)
	}
}

// A browser sign-in entry is never replaced: CONFLICT, nothing written.
func TestConfigSaveOverBrowserLogin(t *testing.T) {
	t.Parallel()
	h := newCfgHome(t)
	h.write(cfgFile)
	before := h.snapshot()
	got, api := h.run(cfgOpts{}, "config", "-n", "browser", cfgURLNew, "--yes", "--json")
	wantFailure(t, "browser", got, clierr.Conflict, "another name")
	if h.snapshot() != before || len(api.requests()) != 0 {
		t.Errorf("the file changed or a request was sent")
	}
}

// --dry-run writes nothing and takes no lock: no lock file appears, and the result says what
// would happen, its secret masked.
func TestConfigDryRun(t *testing.T) {
	t.Parallel()
	h := newCfgHome(t)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"config", "-n", "prod", cfgURLNew}, `{"name":"prod","cloud_name":"newcloud","action":"would save","default":"made","store":"file"}`},
		{[]string{"config", "-url", cfgURLNew, "--set-default"}, `{"name":"newcloud","cloud_name":"newcloud","action":"would save","default":"made","store":"file"}`},
		{[]string{"config", "-ud"}, `{"name":"","action":"unchanged"}`},
	} {
		got, api := h.run(cfgOpts{}, append(c.args, "--dry-run", "--json")...)
		if got.code != 0 || got.stdout != c.want+"\n" || len(api.requests()) != 0 || !strings.Contains(got.stderr, `"dry_run":true`) {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", c.args, got.code, got.stdout, got.stderr)
		}
		if _, err := os.Stat(h.dir); !os.IsNotExist(err) {
			t.Errorf("%q: --dry-run created the config directory", c.args)
		}
	}
	h.write(cfgFile)
	if err := os.Remove(h.path + ".lock"); err != nil {
		t.Fatal(err)
	}
	before := h.snapshot()
	for _, args := range [][]string{
		{"config", "-n", "prod", cfgURLNew}, {"config", "-n", "fresh", cfgURLNew}, {"config", "-rm", "dev"},
		{"config", "-d", "dev"}, {"config", "-ud"},
	} {
		got, api := h.run(cfgOpts{}, append(args, "--dry-run", "--json")...)
		if got.code != 0 || !strings.Contains(got.stdout, `"would `) || len(api.requests()) != 0 {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", args, got.code, got.stdout, got.stderr)
		}
		if h.snapshot() != before {
			t.Errorf("%q --dry-run changed the config directory (a lock file?):\n%s", args, h.snapshot())
		}
	}
}

// ---- Remove one, and choose the default ----

func TestConfigRemove(t *testing.T) {
	t.Parallel()
	h := newCfgHome(t)
	h.write(cfgFile)
	before := h.snapshot()
	// Off a terminal without --yes: USAGE naming --yes, nothing written.
	got, _ := h.run(cfgOpts{}, "config", "-rm", "dev", "--json")
	wantFailure(t, "-rm without --yes", got, clierr.Usage, "--yes")
	// On a terminal: asked; n keeps it.
	got, _ = h.run(cfgOpts{terminals: 7, stdin: "n\n"}, "config", "-rm", "dev", "--json")
	if got.code != 0 || !strings.Contains(got.stdout, `"action":"unchanged"`) {
		t.Errorf("answer n: exit %d, stdout %q", got.code, got.stdout)
	}
	// A name that is not saved: NOT_FOUND.
	got, _ = h.run(cfgOpts{}, "config", "-rm", "nope", "--yes", "--json")
	wantFailure(t, "-rm nope", got, clierr.NotFound, "cld config -ls")
	if h.snapshot() != before {
		t.Errorf("the file changed")
	}
	// With --yes: only that entry goes.
	got, _ = h.run(cfgOpts{}, "config", "-rm", "dev", "--yes", "--json")
	if got.code != 0 || got.stdout != `{"name":"dev","action":"removed","default":"unchanged"}`+"\n" {
		t.Errorf("-rm dev: exit %d, stdout %q", got.code, got.stdout)
	}
	if strings.Contains(h.read(), `"dev"`) || !strings.Contains(h.read(), `"prod": "`+cfgURLA) {
		t.Errorf("file %q", h.read())
	}
	// On a terminal: y removes.
	got, _ = h.run(cfgOpts{terminals: 7, stdin: "y\n"}, "config", "-rm", "proxy", "--json")
	if got.code != 0 || !strings.Contains(got.stdout, `"action":"removed"`) {
		t.Errorf("answer y: exit %d, stdout %q", got.code, got.stdout)
	}
}

// Removing the default with one other entry left moves the default to it; with none left the
// default is cleared.
func TestConfigRemoveTheDefault(t *testing.T) {
	t.Parallel()
	h := newCfgHome(t)
	h.write("{\n  \"prod\": \"" + cfgURLA + "\",\n  \"dev\": \"" + cfgURLB + "\",\n  \"__default__\": \"prod\"\n}")
	got, _ := h.run(cfgOpts{}, "config", "-rm", "prod", "--yes", "--json")
	if got.code != 0 || got.stdout != `{"name":"prod","action":"removed","default":"moved to dev"}`+"\n" {
		t.Errorf("exit %d, stdout %q", got.code, got.stdout)
	}
	got, _ = h.run(cfgOpts{}, "config", "-rm", "dev", "--yes", "--json")
	if got.code != 0 || got.stdout != `{"name":"dev","action":"removed","default":"cleared"}`+"\n" {
		t.Errorf("exit %d, stdout %q", got.code, got.stdout)
	}
	if h.read() != "{}" {
		t.Errorf("file %q", h.read())
	}
}

func TestConfigDefault(t *testing.T) {
	t.Parallel()
	h := newCfgHome(t)
	h.write(cfgFile)
	got, _ := h.run(cfgOpts{}, "config", "-d", "dev", "--json")
	if got.code != 0 || got.stdout != `{"name":"dev","action":"default set"}`+"\n" || !strings.Contains(h.read(), `"__default__": "dev"`) {
		t.Errorf("-d dev: exit %d, stdout %q, file %q", got.code, got.stdout, h.read())
	}
	before := h.snapshot()
	got, _ = h.run(cfgOpts{}, "config", "-d", "nope", "--json")
	wantFailure(t, "-d nope", got, clierr.NotFound, "cld config -ls")
	got, _ = h.run(cfgOpts{}, "config", "-d", "dev", "--json")
	if got.code != 0 || got.stdout != `{"name":"dev","action":"unchanged"}`+"\n" || h.snapshot() != before {
		t.Errorf("-d dev again: exit %d, stdout %q", got.code, got.stdout)
	}
	got, _ = h.run(cfgOpts{}, "config", "-ud", "--json")
	if got.code != 0 || got.stdout != `{"name":"dev","action":"default cleared"}`+"\n" || strings.Contains(h.read(), "__default__") {
		t.Errorf("-ud: exit %d, stdout %q, file %q", got.code, got.stdout, h.read())
	}
	before = h.snapshot()
	got, _ = h.run(cfgOpts{}, "config", "-ud", "--json")
	if got.code != 0 || got.stdout != `{"name":"","action":"unchanged"}`+"\n" || h.snapshot() != before {
		t.Errorf("-ud with no default: exit %d, stdout %q", got.code, got.stdout)
	}
}

// ---- The contract's error table ----

func TestConfigErrorTable(t *testing.T) {
	t.Parallel()
	h := newCfgHome(t)
	h.write(cfgFile)
	before := h.snapshot()
	for _, c := range []struct {
		name string
		args []string
		code clierr.Code
		fix  []string
	}{
		{"name not saved (-s)", []string{"config", "-s", "prd"}, clierr.NotFound, []string{"prod", "cld config -ls"}},
		{"name not saved (-rm)", []string{"config", "-rm", "prd", "--yes"}, clierr.NotFound, []string{"prod", "cld config -ls"}},
		{"name not saved (-d)", []string{"config", "-d", "prd"}, clierr.NotFound, []string{"prod", "cld config -ls"}},
		{"name reserved", []string{"config", "-n", "__default__", cfgURLNew, "--no-check"}, clierr.Usage, nil},
		{"name synthetic", []string{"config", "-n", "(environment)", cfgURLNew, "--no-check"}, clierr.Usage, nil},
		{"name starts with -", []string{"config", "--new=-x", cfgURLNew, "--no-check"}, clierr.Usage, nil},
		{"address not cloudinary://", []string{"config", "-n", "x", "https://" + cfgKeyNew + ":" + cfgSecretNew + "@host", "--no-check"}, clierr.Usage, []string{"cloudinary://<api_key>:<api_secret>@<cloud_name>"}},
		{"address with no secret", []string{"config", "-n", "x", "cloudinary://" + cfgKeyNew + "@newcloud", "--no-check"}, clierr.Usage, []string{"cloudinary://<api_key>:<api_secret>@<cloud_name>"}},
		{"address with no cloud", []string{"config", "-url", "cloudinary://" + cfgKeyNew + ":" + cfgSecretNew + "@", "--no-check"}, clierr.Usage, []string{"cloudinary://"}},
		{"replace without --yes", []string{"config", "-n", "prod", cfgURLNew, "--no-check"}, clierr.Usage, []string{"--yes"}},
		{"browser login", []string{"config", "-n", "browser", cfgURLNew, "--no-check", "--yes"}, clierr.Conflict, []string{"another name"}},
		{"-r NAME, an API key", []string{"config", "-r", "prod"}, clierr.Usage, []string{"cld login"}},
		{"-r NAME -f, an API key", []string{"config", "-r", "prod", "-f"}, clierr.Usage, []string{"cld login"}},
		{"-r NAME, an old CLI sign-in", []string{"config", "-r", "browser"}, clierr.AuthMissing, []string{"cld login"}},
		{"-r NAME, not saved", []string{"config", "-r", "prd"}, clierr.NotFound, []string{"prod", "cld config -ls"}},
		{"-f", []string{"config", "-f"}, clierr.Usage, []string{"-r <name>"}},
		{"two actions", []string{"config", "-n", "x", cfgURLNew, "-rm", "prod"}, clierr.Usage, []string{"once for each action"}},
		{"-ls and -s", []string{"config", "-ls", "-s", "prod"}, clierr.Usage, []string{"once for each action"}},
		{"--set-default alone", []string{"config", "--set-default"}, clierr.Usage, []string{"-n"}},
		{"-n missing its address", []string{"config", "-n", "x"}, clierr.Usage, []string{"cld config -n <name>"}},
		{"-n then --", []string{"config", "-n", "x", "--", cfgURLNew}, clierr.Usage, []string{"cld config -n <name>"}},
	} {
		// --json goes first: after -n NAME it would be taken as the ADDRESS (and refused).
		got, api := h.run(cfgOpts{}, append([]string{"config", "--json"}, c.args[1:]...)...)
		e := wantFailure(t, c.name, got, c.code, c.fix...)
		if c.name == "-n missing its address" && e != nil && e["message"] != "-n needs a NAME and an ADDRESS." {
			t.Errorf("%s: message %q", c.name, e["message"])
		}
		if len(api.requests()) != 0 {
			t.Errorf("%s: %d requests", c.name, len(api.requests()))
		}
		if h.snapshot() != before {
			t.Errorf("%s: the config directory changed", c.name)
		}
	}
}

// A malformed or unreadable file: IO naming the file, which is not changed, for reads and writes.
func TestConfigMalformedFile(t *testing.T) {
	t.Parallel()
	h := newCfgHome(t)
	h.write(`{"prod": "` + cfgURLA + `", `)
	before := h.snapshot()
	for _, args := range [][]string{{"config", "-ls"}, {"config", "-s", "prod"}, {"config", "-n", "x", cfgURLNew, "--no-check"},
		{"config", "-rm", "prod", "--yes"}, {"config", "-d", "prod"}, {"config", "-ud"}} {
		got, _ := h.run(cfgOpts{}, append(args, "--json")...)
		e := wantFailure(t, fmt.Sprintf("%q", args), got, clierr.IO, h.path)
		if e != nil && !strings.Contains(fmt.Sprint(e["fix"]), "not change") {
			t.Errorf("%q: fix %q does not say the file was left alone", args, e["fix"])
		}
	}
	if h.snapshot() != before {
		t.Errorf("the malformed file was changed")
	}
}

// A rate-limit wait during the check reaches the summary line as a warning (runctx.ClientFor
// carries the run's warnings).
func TestConfigSaveCheckWarning(t *testing.T) {
	t.Parallel()
	h := newCfgHome(t)
	n := 0
	limited := func(req *http.Request) (*http.Response, error) {
		n++
		if n == 1 {
			r := jsonResponse(req, 429, `{"error":{"message":"slow down"}}`)
			r.Header.Set("Retry-After", "1")
			return r, nil
		}
		return pingOK(req)
	}
	env := map[string]string{"CLOUDINARY_HOME": h.dir}
	rc, _, _ := runctx.NewTest("", env)
	rc.Stdin = unreadStdin{t}
	api := &fakeAPI{respond: limited}
	rc.HTTP = api
	rc.Sleep = func(context.Context, time.Duration) error { return nil }
	got := runWith(t.Context(), rc, []string{"config", "-n", "prod", cfgURLNew, "--json"})
	cfgNoLeak(t, "rate limited", got)
	s := summaryOfRun(t, got.stderr)
	if got.code != 0 || s["ok"] != true || !strings.Contains(fmt.Sprint(s["warnings"]), "Rate limited") || len(api.requests()) != 2 {
		t.Errorf("exit %d, stderr %q, %d requests", got.code, got.stderr, len(api.requests()))
	}
}

// ---- The old flags, through the real pre-pass ----

func TestConfigOldFlagForms(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		args   []string
		code   int
		stdout string // a prefix, with --json added
		file   string // a substring of the file afterwards ("" for no check)
	}{
		{[]string{"config", "-ls"}, 0, `[{"name":"prod","cloud_name":"prodcloud","type":"api_key","source":"saved","store":"file","default":true,"active":true}`, ""},
		{[]string{"config", "-ls", "-j"}, 0, `[{"name":"prod"`, ""},
		{[]string{"config", "-s", "prod"}, 0, `{"name":"prod","type":"api_key"`, ""},
		{[]string{"config", "-n", "fresh", cfgURLNew}, 0, `{"name":"fresh","cloud_name":"newcloud","action":"saved","default":"no","store":"file"}`, `"fresh": "` + cfgURLNew},
		{[]string{"config", "-n", "fresh", cfgURLNew, "--set-default", "--no-check"}, 0, `{"name":"fresh","cloud_name":"newcloud","action":"saved","default":"made","store":"file"}`, `"__default__": "fresh"`},
		{[]string{"config", "--new", "fresh", cfgURLNew, "--no-check"}, 0, `{"name":"fresh","cloud_name":"newcloud","action":"saved"`, `"fresh": "`},
		{[]string{"config", "--new=fresh", cfgURLNew, "--no-check"}, 0, `{"name":"fresh","cloud_name":"newcloud","action":"saved"`, `"fresh": "`},
		{[]string{"config", "-url", cfgURLNew}, 0, `{"name":"newcloud","cloud_name":"newcloud","action":"saved"`, `"newcloud": "`},
		{[]string{"config", "-url=" + cfgURLNew, "--no-check"}, 0, `{"name":"newcloud"`, `"newcloud": "`},
		{[]string{"config", "--from_url", cfgURLNew, "--no-check"}, 0, `{"name":"newcloud"`, `"newcloud": "`},
		{[]string{"config", "--from-url", cfgURLNew, "--no-check"}, 0, `{"name":"newcloud"`, `"newcloud": "`},
		{[]string{"config", "-rm", "prod", "--yes"}, 0, `{"name":"prod","action":"removed","default":"moved to dev"}`, `"__default__": "dev"`},
		{[]string{"config", "-d", "dev"}, 0, `{"name":"dev","action":"default set"}`, `"__default__": "dev"`},
		{[]string{"config", "-ud"}, 0, `{"name":"prod","action":"default cleared"}`, ""},
		// The default prod has an API key: nothing to refresh. No sign-in: -ra refreshes none.
		{[]string{"config", "-r"}, 2, "", ""},
		{[]string{"config", "--refresh", "prod"}, 2, "", ""},
		{[]string{"config", "-ra"}, 0, `[]`, ""},
		{[]string{"config", "--refresh-all", "-f"}, 0, `[]`, ""},
		{[]string{"config", "-f"}, 2, "", ""},
		// A NAME or ADDRESS of -n that is a flag of cld is refused: taken as a value, the run
		// would be real (or save "--dry-run").
		{[]string{"config", "-n", "fresh", "--dry-run"}, 2, "", ""},
		{[]string{"config", "-n", "fresh", "--dry-run=true"}, 2, "", ""},
		{[]string{"config", "-n", "--yes", cfgURLNew}, 2, "", ""},
		{[]string{"config", "-n", "fresh", "--no-check", cfgURLNew}, 2, "", ""},
		{[]string{"config", "-n", "--set-default=true", cfgURLNew}, 2, "", ""},
	} {
		h := newCfgHome(t)
		h.write("{\n  \"prod\": \"" + cfgURLA + "\",\n  \"__default__\": \"prod\",\n  \"dev\": \"" + cfgURLB + "\"\n}")
		before := h.read()
		got, _ := h.run(cfgOpts{}, append(c.args, "--json")...)
		where := fmt.Sprintf("%q", c.args)
		if got.code != c.code || !strings.HasPrefix(got.stdout, c.stdout) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", where, got.code, got.stdout, got.stderr)
		}
		if c.file != "" && !strings.Contains(h.read(), c.file) {
			t.Errorf("%s: file %q lacks %q", where, h.read(), c.file)
		}
		if c.code != 0 {
			if h.read() != before {
				t.Errorf("%s: a refused command changed the file", where)
			}
			if e := errorOf(t, got.stderr); e["code"] != "USAGE" || e["fix"] == "" {
				t.Errorf("%s: error %v", where, e)
			}
		}
	}
	// The refusal of a flag in place of -n's values names the flag and the form.
	h := newCfgHome(t)
	got, _ := h.run(cfgOpts{}, "config", "-n", "fresh", "--no-check", cfgURLNew, "--json")
	if e := errorOf(t, got.stderr); e["message"] != "-n takes a NAME and an ADDRESS, and --no-check is a flag of cld." ||
		e["fix"] != "Put --no-check before -n, or give -n both its values: -n <name> <address>." {
		t.Errorf("error %v", e)
	}
}

// The old -n's two values are joined in the pre-pass only under config, and its address is
// declared there, before cobra parses anything.
func TestConfigPrepass(t *testing.T) {
	t.Parallel()
	root := newRoot(&runctx.Options{})
	valueFlags := rootValueFlags(root)
	pair := func(k, v string) string { return k + "\x1f" + v }
	for _, c := range []struct {
		name     string
		args     []string
		want     []string
		declared []string
		errMsg   string
	}{
		{"-ls -j", []string{"config", "-ls", "-j"}, []string{"config", "--ls", "--json"}, nil, ""},
		{"-rm -ud -ra", []string{"config", "-rm", "x", "-ud", "-ra"}, []string{"config", "--rm", "x", "--unset-default", "--refresh-all"}, nil, ""},
		{"-n NAME ADDRESS", []string{"config", "-n", "prod", cfgURLNew}, []string{"config", "--new", pair("prod", cfgURLNew)}, []string{cfgURLNew}, ""},
		{"--new NAME ADDRESS", []string{"config", "--new", "prod", cfgURLNew, "--no-check"}, []string{"config", "--new", pair("prod", cfgURLNew), "--no-check"}, []string{cfgURLNew}, ""},
		{"-n ADDRESS NAME", []string{"config", "-n", cfgURLNew, "prod"}, []string{"config", "--new", pair(cfgURLNew, "prod")}, []string{cfgURLNew, "prod"}, ""},
		{"-url ADDRESS", []string{"config", "-url", cfgURLNew}, []string{"config", "--from-url", cfgURLNew}, []string{cfgURLNew}, ""},
		{"-url=ADDRESS", []string{"config", "-url=" + cfgURLNew}, []string{"config", "--from-url=" + cfgURLNew}, []string{cfgURLNew}, ""},
		{"--from_url ADDRESS", []string{"config", "--from_url", cfgURLNew}, []string{"config", "--from_url", cfgURLNew}, []string{cfgURLNew}, ""},
		{"positional address", []string{"config", "--new=x", cfgURLNew}, []string{"config", "--new=x", cfgURLNew}, []string{cfgURLNew}, ""},
		{"-n missing", []string{"config", "-n", cfgURLNew}, nil, []string{cfgURLNew}, "-n needs a NAME and an ADDRESS."},
		{"-n NAME then the end", []string{"config", "-n", "x"}, nil, nil, "-n needs a NAME and an ADDRESS."},
		{"-n NAME --", []string{"config", "-n", "x", "--", cfgURLNew}, nil, nil, "-n needs a NAME and an ADDRESS."},
		{"-n NAME flag", []string{"config", "-n", "x", "--dry-run=true"}, nil, nil, "-n takes a NAME and an ADDRESS, and --dry-run=true is a flag of cld."},
		{"-n is another command's", []string{"search", "-n", "x", "y"}, []string{"search", "-n", "x", "y"}, nil, ""},
		{"-ls is another command's", []string{"admin", "-ls"}, []string{"admin", "-ls"}, nil, ""},
		{"-s value", []string{"config", "-s", "-ls"}, []string{"config", "-s", "-ls"}, nil, ""},
	} {
		var declared []string
		env := prepassEnv{
			declare:           func(s string) { declared = append(declared, s) },
			commandValueFlags: func(name string) map[string]bool { return commandValueFlags(root, name) },
		}
		got, _, err := prepass(c.args, valueFlags, env)
		if c.errMsg != "" {
			e, ok := err.(*clierr.Error)
			if !ok || e.Code != clierr.Usage || e.Message != c.errMsg || e.Fix == "" {
				t.Errorf("%s: error %v, want USAGE %q", c.name, err, c.errMsg)
			}
		} else if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: %q (%v), want %q", c.name, got, err, c.want)
		}
		if !slices.Equal(declared, c.declared) {
			t.Errorf("%s: declared %q, want %q", c.name, declared, c.declared)
		}
	}
}

// ---- Masking: every form and failure path, in every mode ----

func TestConfigMasking(t *testing.T) {
	t.Parallel()
	echo := func(req *http.Request) (*http.Response, error) {
		return jsonResponse(req, 401, fakeJSON(map[string]any{"error": map[string]any{
			"message": "Rejected " + req.URL.String() + " " + req.Header.Get("Authorization") + " " + cfgURLNew + " " + cfgSecretNew}})), nil
	}
	modes := [][]string{nil, {"--json"}, {"--ndjson"}, {"-q"}, {"--jq", "."}, {"--quiet"}}
	type form struct {
		name    string
		args    []string
		file    string
		respond func(*http.Request) (*http.Response, error)
	}
	forms := []form{
		{"list", []string{"config", "-ls"}, cfgFile, nil},
		{"show", []string{"config"}, cfgFile, nil},
		{"show proxy", []string{"config", "-s", "proxy"}, cfgFile, nil},
		{"show browser", []string{"config", "-s", "browser"}, cfgFile, nil},
		{"-c list", []string{"-c", cfgURLNew, "config", "-ls"}, cfgFile, nil},
		{"save", []string{"config", "-n", "x", cfgURLNew}, cfgFile, nil},
		{"save dry run", []string{"config", "-n", "x", cfgURLNew, "--dry-run"}, cfgFile, nil},
		{"-url dry run", []string{"config", "-url", cfgURLNew, "--dry-run"}, cfgFile, nil},
		{"remove", []string{"config", "-rm", "proxy", "--yes"}, cfgFile, nil},
		{"bad address", []string{"config", "-n", "x", "cloudinary://" + cfgKeyNew + ":" + cfgSecretNew + "@"}, cfgFile, nil},
		{"bad scheme", []string{"config", "-n", "x", "https://" + cfgKeyNew + ":" + cfgSecretNew + "@h"}, cfgFile, nil},
		{"flag parse error", []string{"config", "-url", cfgURLNew, "--lock-timeout", "abc"}, cfgFile, nil},
		{"unknown flag after the address", []string{"config", "-n", "x", cfgURLNew, "--bogus"}, cfgFile, nil},
		{"unknown flag -c after the command", []string{"config", "-c", cfgURLNew}, cfgFile, nil},
		{"--fields nope", []string{"config", "-n", "x", cfgURLNew, "--fields", "nope"}, cfgFile, nil},
		{"positional address", []string{"config", cfgURLNew}, cfgFile, nil},
		{"-n missing its address", []string{"config", "-n", cfgURLNew}, cfgFile, nil},
		{"rejected credentials", []string{"config", "-n", "x", cfgURLNew}, cfgFile, echo},
		{"rejected -url", []string{"config", "-url=" + cfgURLNew}, cfgFile, echo},
		{"replace refused", []string{"config", "-n", "prod", cfgURLNew}, cfgFile, nil},
		{"malformed file", []string{"config", "-n", "x", cfgURLNew, "--no-check"}, `{"prod": "` + cfgURLA + `", "dev": `, nil},
		{"malformed file list", []string{"config", "-ls"}, `{"prod": "` + cfgURLA + `", "dev": `, nil},
	}
	for _, f := range forms {
		for _, mode := range modes {
			h := newCfgHome(t)
			h.write(f.file)
			// cfgHome.run fails the test if a secret reaches either stream.
			got, _ := h.run(cfgOpts{respond: f.respond}, append(slices.Clone(f.args), mode...)...)
			if got.stdout == "" && got.stderr == "" && mode == nil {
				t.Errorf("%s: no output at all", f.name)
			}
		}
	}
}

// ---- The shared contract checks ----

// configCmds are config's command lines for the checks every command shares (tasks_test.go),
// run in a context whose home has no config file and whose environment has the dummy address.
func configCmds() []taskCmd {
	same := func(args ...string) func(string) []string { return func(string) []string { return args } }
	return []taskCmd{
		{name: "config -ls", ok: same("config", "-ls"), fail: same("config", "-n", "x", cfgURLNew),
			failWith: failingWith(401, taskSecretMessage+" "+cfgSecretNew), failCode: clierr.AuthInvalid},
		{name: "config", ok: same("config"), fail: same("config", "-s", "nope"), failCode: clierr.NotFound},
	}
}

func TestConfigSucceedsAndFails(t *testing.T) {
	t.Parallel()
	checkSucceedAndFail(t, configCmds(), t.TempDir())
}

func TestConfigStdoutIdentity(t *testing.T) {
	t.Parallel()
	checkStdoutIdentity(t, configCmds(), t.TempDir())
}

func TestConfigNonInteractive(t *testing.T) {
	t.Parallel()
	checkNonInteractive(t, configCmds(), t.TempDir())
}

func TestConfigChecksFieldsFirst(t *testing.T) {
	t.Parallel()
	checkFieldsFirst(t, configCmds(), t.TempDir())
	// The fields of each action: a write result's fields are not a list row's.
	h := newCfgHome(t)
	h.write(cfgFile)
	for _, c := range []struct {
		args []string
		code int
	}{
		{[]string{"config", "-ls", "--fields", "name,active"}, 0},
		{[]string{"config", "-ls", "--fields", "action"}, 2},
		{[]string{"config", "-n", "x", cfgURLNew, "--dry-run", "--fields", "action,default"}, 0},
		{[]string{"config", "-n", "x", cfgURLNew, "--dry-run", "--fields", "active"}, 2},
		{[]string{"config", "-s", "proxy", "--fields", "name,api_proxy"}, 0},
		{[]string{"config", "-s", "proxy", "--fields", "nope"}, 2},
		{[]string{"config", "--fields", "nope"}, 2},
	} {
		got, api := h.run(cfgOpts{}, c.args...)
		if got.code != c.code || len(api.requests()) != 0 {
			t.Errorf("%q: exit %d, %d requests, stderr %q", c.args, got.code, len(api.requests()), got.stderr)
		}
	}
}
