package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain/keychaintest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private/privatetest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/signin"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/signin/signintest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/style"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// Sign-in through cli.Execute: cld login and cld logout against a
// stand-in authorization server and API on the loopback address (signintest), and every
// command's use of a signed-in configuration. Nothing reaches the real service; no real
// keychain is touched (a fake, or none).

// browsingStderr is a run's stderr that acts as the person at the machine: when the sign-in
// address appears (the login.url event, as JSON or as text) it opens it with open, once, in the
// background, as a browser would. It is safe for concurrent writes.
type browsingStderr struct {
	mu   sync.Mutex
	buf  bytes.Buffer
	seen bool
	open func(string) error
	urls []string
}

func (b *browsingStderr) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Write(p)
	if !b.seen && b.open != nil {
		if u := loginURL(b.buf.String()); u != "" {
			b.seen = true
			b.urls = append(b.urls, u)
			go func() { _ = b.open(u) }()
		}
	}
	return len(p), nil
}

func (b *browsingStderr) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// loginURL finds the sign-in address in stderr text: the JSON event or the plain line.
func loginURL(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(line, `{"event":"login.url"`) {
			var ev struct{ URL string }
			if json.Unmarshal([]byte(line), &ev) == nil {
				return ev.URL
			}
		}
		if strings.HasPrefix(line, "http://") || strings.HasPrefix(line, "https://") {
			return line // the address on its own line, after "... go to:" or "Open this address ..."
		}
	}
	return ""
}

// signinRig is one test's config home, stand-in and keychain.
type signinRig struct {
	srv  *signintest.Server
	gw   *signintest.Gateway
	home string
	env  map[string]string
	kc   *keychaintest.Fake // nil: no keychain
}

func newSigninRig(t *testing.T, withKeychain bool) *signinRig {
	t.Helper()
	srv := signintest.New(t)
	gw := signintest.NewGateway(t, srv)
	gw.Customers = []map[string]any{signintest.Customer("demo", "Demo", "active")}
	home := t.TempDir()
	r := &signinRig{srv: srv, gw: gw, home: home, env: map[string]string{
		"CLOUDINARY_GATEWAY_HOST":        gw.URL,
		"CLOUDINARY_HOME":                home,
		"CLOUDINARY_OAUTH_CLIENT_ID":     signintest.ClientID,
		"CLOUDINARY_OAUTH_HOST":          srv.URL,
		"CLOUDINARY_OAUTH_REDIRECT_PORT": "0",
		"CLOUDINARY_UPLOAD_PREFIX":       srv.URL,
	}}
	if withKeychain {
		r.kc = keychaintest.New()
	}
	return r
}

// runOpts are how one run is made.
type runOpts struct {
	open     func(string) error // the person's browser; nil: nobody opens the address
	env      map[string]string  // added to the rig's environment ("" removes a variable)
	http     http.RoundTripper  // the sender; nil: a plain client on the loopback address
	terminal bool
	stdin    string
	keys     []string // set: stdin and stderr a terminal the arrow-key picker draws on, and its keys
}

func (r *signinRig) rc(o runOpts) (*runctx.Context, *browsingStderr) {
	vars := map[string]string{}
	for k, v := range r.env {
		vars[k] = v
	}
	for k, v := range o.env {
		if v == "" {
			delete(vars, k)
		} else {
			vars[k] = v
		}
	}
	rc, _, _ := runctx.NewTest(o.stdin, vars)
	stderr := &browsingStderr{open: o.open}
	rc.Stderr = stderr
	rc.StdinIsTerminal = o.terminal
	transport := o.http
	if transport == nil {
		transport = signintest.LoopbackOnly{}
	}
	rc.HTTP = &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if r.kc != nil {
		rc.Keychain = keychain.Guard(r.kc, 0)
		rc.KeychainAvailable = func() bool { return true }
	}
	if o.keys != nil {
		pickerTerminal(rc, o.keys)
	}
	return rc, stderr
}

func (r *signinRig) run(t *testing.T, o runOpts, args ...string) result {
	t.Helper()
	rc, _ := r.rc(o)
	res := runWith(context.Background(), rc, args)
	r.noTokens(t, res)
	return res
}

// login signs in to the given clouds with --no-browser, the test acting as the person.
func (r *signinRig) login(t *testing.T, extra ...string) result {
	t.Helper()
	args := append([]string{"login", "--no-browser", "--json"}, extra...)
	res := r.run(t, runOpts{open: signintest.Browser()}, args...)
	if res.code != 0 {
		t.Fatalf("login failed: %d\n%s", res.code, res.stderr)
	}
	return res
}

// noTokens fails when a token the stand-in issued, or one stored, is on either stream.
func (r *signinRig) noTokens(t *testing.T, res result) {
	t.Helper()
	for _, tok := range r.storedTokens(t) {
		if strings.Contains(res.stdout, tok) || strings.Contains(res.stderr, tok) {
			t.Errorf("a token reached a stream:\nstdout: %s\nstderr: %s", res.stdout, res.stderr)
		}
	}
	// The shape check leaves out the sign-in address: its state and code_challenge are random
	// base64url and can contain "eyJ" (or any short substring) by chance. The exact-token
	// checks above still cover every line of both streams.
	var stderr []string
	for _, line := range strings.Split(res.stderr, "\n") {
		if !strings.Contains(line, "/oauth2/auth?") {
			stderr = append(stderr, line)
		}
	}
	shaped := strings.Join(stderr, "\n")
	for _, tok := range []string{"ory_rt_", "ory_ac_", "eyJ"} {
		if strings.Contains(res.stdout, tok) || strings.Contains(shaped, tok) {
			t.Errorf("something like a token (%s) reached a stream:\nstdout: %s\nstderr: %s", tok, res.stdout, res.stderr)
		}
	}
}

// storedTokens returns every token stored for the rig, in the tokens file and the keychain.
func (r *signinRig) storedTokens(t *testing.T) []string {
	t.Helper()
	var out []string
	if tk, err := config.LoadTokens(filepath.Join(r.home, config.TokensFileName)); err == nil {
		p, _ := config.LoadProfiles(filepath.Join(r.home, config.ProfilesFileName))
		for _, a := range p.SignInAccounts() {
			if pair, ok := tk.Get(a); ok {
				out = append(out, pair.Access, pair.Refresh)
			}
		}
	}
	if r.kc != nil {
		for _, name := range r.kc.Names() {
			v, _ := r.kc.Get(context.Background(), name)
			var pair config.TokenPair
			if json.Unmarshal([]byte(v), &pair) == nil {
				out = append(out, pair.Access, pair.Refresh)
			}
		}
	}
	var nonEmpty []string
	for _, s := range out {
		if s != "" {
			nonEmpty = append(nonEmpty, s)
		}
	}
	return nonEmpty
}

func (r *signinRig) profiles(t *testing.T) *config.Profiles {
	t.Helper()
	p, err := config.LoadProfiles(filepath.Join(r.home, config.ProfilesFileName))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (r *signinRig) tokens(t *testing.T, account string) config.TokenPair {
	t.Helper()
	tk, err := config.LoadTokens(filepath.Join(r.home, config.TokensFileName))
	if err != nil {
		t.Fatal(err)
	}
	pair, _ := tk.Get(account)
	return pair
}

// seed stores a sign-in for the stand-in's account with access and refresh in the tokens
// file, and a configuration per cloud using it (the first the default).
func (r *signinRig) seed(t *testing.T, access, refresh string, clouds ...string) {
	t.Helper()
	r.seedClient(t, signintest.ClientID, access, refresh, clouds...)
}

// seedClient is seed with the sign-in stored under client.
func (r *signinRig) seedClient(t *testing.T, client, access, refresh string, clouds ...string) {
	t.Helper()
	sp := map[string]any{}
	for _, c := range clouds {
		sp[c] = map[string]string{"cloud_name": c, "account_id": r.srv.Account}
	}
	doc := map[string]any{"version": 1, "default": clouds[0], "profiles": map[string]any{},
		"signins": map[string]any{r.srv.Account: map[string]string{"client_id": client, "issuer": r.srv.URL, "store": "file",
			// As the run that obtained the tokens records it (by this machine's clock).
			"obtained_at": time.Now().Add(-r.srv.IssuedAgo).UTC().Format(time.RFC3339)}},
		"signin_profiles": sp}
	b, _ := json.Marshal(doc)
	if err := os.WriteFile(filepath.Join(r.home, config.ProfilesFileName), b, 0o600); err != nil {
		t.Fatal(err)
	}
	tk, _ := json.Marshal(map[string]any{"version": 1, "tokens": map[string]any{r.srv.Account: map[string]string{"access_token": access, "refresh_token": refresh}}})
	if err := os.WriteFile(filepath.Join(r.home, config.TokensFileName), tk, 0o600); err != nil {
		t.Fatal(err)
	}
}

// summary is the run's JSON summary line.
func signInSummary(t *testing.T, res result) map[string]any {
	t.Helper()
	lines := strings.Split(strings.TrimRight(res.stderr, "\n"), "\n")
	var m map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &m); err != nil {
		t.Fatalf("no summary line: %v\n%s", err, res.stderr)
	}
	return m
}

func errCode(t *testing.T, res result) (code, msg, fix string) {
	t.Helper()
	e, _ := signInSummary(t, res)["error"].(map[string]any)
	if e == nil {
		t.Fatalf("no error in summary: %s", res.stderr)
	}
	code, _ = e["code"].(string)
	msg, _ = e["message"].(string)
	fix, _ = e["fix"].(string)
	return code, msg, fix
}

func wantSignInError(t *testing.T, res result, code string, exit int, inFix ...string) (msg, fix string) {
	t.Helper()
	got, msg, fix := errCode(t, res)
	if got != code || res.code != exit {
		t.Fatalf("got %s exit %d, want %s exit %d\n%s", got, res.code, code, exit, res.stderr)
	}
	for _, s := range inFix {
		if !strings.Contains(msg+" "+fix, s) {
			t.Errorf("message and fix do not mention %q: %s / %s", s, msg, fix)
		}
	}
	if res.stdout != "" {
		t.Errorf("stdout not empty on failure: %q", res.stdout)
	}
	return msg, fix
}

func (r *signinRig) nothingSaved(t *testing.T) {
	t.Helper()
	for _, f := range []string{config.ProfilesFileName, config.TokensFileName, config.FileName} {
		if _, err := os.Stat(filepath.Join(r.home, f)); err == nil {
			t.Errorf("%s was written", f)
		}
	}
	if r.kc != nil && len(r.kc.Names()) != 0 {
		t.Errorf("the keychain has entries: %v", r.kc.Names())
	}
}

// With CLOUDINARY_OAUTH_CLIENT_ID unset Cloudinary's official client signs in; the variable
// overrides it with any client, which signs in and is stored with the sign-in. No run adds a
// note about which client it used.
func TestLoginBuiltInClient(t *testing.T) {
	t.Parallel()
	if signin.DefaultClientID != signin.OfficialClientID {
		t.Fatalf("built-in client %q, want the official %q", signin.DefaultClientID, signin.OfficialClientID)
	}
	r := newSigninRig(t, false)
	r.srv.ClientIDWant = signin.OfficialClientID
	rc, stderr := r.rc(runOpts{open: signintest.Browser(), env: map[string]string{"CLOUDINARY_OAUTH_CLIENT_ID": ""}})
	res := runWith(context.Background(), rc, []string{"login", "--cloud", "demo", "--no-browser", "--json"})
	if res.code != 0 || len(stderr.urls) != 1 || !strings.Contains(stderr.urls[0], "client_id="+signin.OfficialClientID) {
		t.Fatalf("built-in client: %d %q %s", res.code, stderr.urls, res.stderr)
	}
	if tips := signInSummary(t, res)["tips"]; tips != nil {
		t.Errorf("tips %v", tips)
	}
	if si, _ := r.profiles(t).SignIn(signintest.AccountID); si.ClientID != signin.OfficialClientID {
		t.Errorf("stored client %q", si.ClientID)
	}
	// In text mode there is no note either.
	rc, _ = r.rc(runOpts{open: signintest.Browser(), env: map[string]string{"CLOUDINARY_OAUTH_CLIENT_ID": "", "CLOUDINARY_HOME": t.TempDir()}})
	res = runWith(context.Background(), rc, []string{"login", "--cloud", "demo", "--no-browser"})
	if res.code != 0 || strings.Contains(res.stderr, "sign-in client") {
		t.Errorf("text: %d %s", res.code, res.stderr)
	}
	// Another client through the variable: it signs in and is stored, with no note.
	r2 := newSigninRig(t, false)
	rc, stderr = r2.rc(runOpts{open: signintest.Browser()})
	res = runWith(context.Background(), rc, []string{"login", "--cloud", "demo", "--no-browser", "--json"})
	if res.code != 0 || !strings.Contains(stderr.urls[0], "client_id="+signintest.ClientID) {
		t.Errorf("override: %d %q %s", res.code, stderr.urls, res.stderr)
	}
	if tips := signInSummary(t, res)["tips"]; tips != nil {
		t.Errorf("override tips %v", tips)
	}
	if si, _ := r2.profiles(t).SignIn(signintest.AccountID); si.ClientID != signintest.ClientID {
		t.Errorf("override: stored client %q", si.ClientID)
	}
}

// A sign-in saved with another client (one chosen with CLOUDINARY_OAUTH_CLIENT_ID) keeps
// refreshing and revoking with the client stored with it, not the built-in default: a refresh
// token is bound to its client. The stand-in refuses any other client_id (invalid_client).
func TestSavedSignInKeepsItsClient(t *testing.T) {
	t.Parallel()
	const other = "11111111-2222-4333-8444-555555555555"
	if signin.DefaultClientID == other {
		t.Fatal("the built-in client is the test's other client; this test needs another default")
	}
	r := newSigninRig(t, false)
	r.srv.ClientIDWant = other
	access, refresh := r.srv.IssueExpired()
	r.seedClient(t, other, access, refresh, "demo")
	env := map[string]string{"CLOUDINARY_OAUTH_CLIENT_ID": ""} // the built-in (official) default
	res := r.run(t, runOpts{env: env}, "api", "usage", "get-usage", "--json")
	if res.code != 0 || r.srv.Refreshes() != 1 {
		t.Fatalf("refresh with the stored client: %d, refreshes %d\n%s", res.code, r.srv.Refreshes(), res.stderr)
	}
	pair := r.tokens(t, signintest.AccountID)
	if pair.Refresh == refresh || r.srv.Live(refresh) {
		t.Error("tokens not rotated")
	}
	if si, _ := r.profiles(t).SignIn(signintest.AccountID); si.ClientID != other {
		t.Errorf("stored client after refresh %q, want %q", si.ClientID, other)
	}
	res = r.run(t, runOpts{env: env}, "logout", "--yes", "--json")
	if res.code != 0 || !strings.Contains(res.stdout, `"revoked":true`) {
		t.Fatalf("logout: %d %s %s", res.code, res.stdout, res.stderr)
	}
	if rv := r.srv.Revoked(); len(rv) != 1 || rv[0] != pair.Refresh {
		t.Errorf("revoked %v, want the stored refresh token", rv)
	}
}

// Off a terminal, with no --no-browser: no listener, no wait, a fix naming --no-browser.
func TestLoginOffTerminalFailsFast(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	for _, args := range [][]string{
		{"login", "--cloud", "demo", "--json"},
		{"login", "--cloud", "demo", "--json", "--no-input"},
	} {
		res := r.run(t, runOpts{}, args...)
		wantSignInError(t, res, "USAGE", 2, "--no-browser", "cld init")
		if strings.Contains(res.stderr, "login.url") {
			t.Error("the address was shown")
		}
	}
	// At a terminal but with CI=true: the same.
	res := r.run(t, runOpts{terminal: true, env: map[string]string{"CI": "true"}}, "login", "--cloud", "demo", "--json")
	wantSignInError(t, res, "USAGE", 2, "--no-browser")
	// --no-browser but no --cloud, off a terminal: USAGE naming --cloud.
	res = r.run(t, runOpts{}, "login", "--no-browser", "--json")
	wantSignInError(t, res, "USAGE", 2, "--cloud")
	r.nothingSaved(t)
}

func TestLoginRefusesOtherHosts(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	for _, host := range []string{"http://oauth.cloudinary.com", "https://evil.example", "https://cloudinary.com.evil.example", "ftp://127.0.0.1"} {
		res := r.run(t, runOpts{env: map[string]string{"CLOUDINARY_OAUTH_HOST": host}}, "login", "--cloud", "demo", "--no-browser", "--json")
		wantSignInError(t, res, "USAGE", 2, "CLOUDINARY_OAUTH_HOST")
	}
	res := r.run(t, runOpts{env: map[string]string{"CLOUDINARY_UPLOAD_PREFIX": "https://api.example.com"}}, "login", "--cloud", "demo", "--no-browser", "--json")
	wantSignInError(t, res, "USAGE", 2, "upload_prefix")
	for _, args := range [][]string{
		{"login", "--cloud", "a", "--cloud", "b", "--name", "x"},
		{"login", "--cloud", "demo", "--store", "nowhere"},
		{"login", "--cloud", "bad:name"},
		{"login", "--cloud", "demo", "--name", "x:signin"},
	} {
		res := r.run(t, runOpts{}, append(args, "--no-browser", "--json")...)
		wantSignInError(t, res, "USAGE", 2)
	}
	r.nothingSaved(t)
}

// The full flow with --no-browser --json off a terminal: the address as an event on stderr
// before the result, the person opens it, the cloud is checked and saved as a configuration
// using one sign-in, the tokens in cld's tokens file (no keychain here) with the warning.
func TestLoginNoBrowserJSON(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	res := r.login(t, "--cloud", "demo")
	var rows []map[string]any
	if err := json.Unmarshal([]byte(res.stdout), &rows); err != nil || len(rows) != 1 {
		t.Fatalf("stdout: %v %q", err, res.stdout)
	}
	want := map[string]any{"id": "demo", "ok": true, "error": nil, "cloud_name": "demo", "account_id": signintest.AccountID, "action": "saved", "default": "made", "store": "file"}
	for k, v := range want {
		if rows[0][k] != v {
			t.Errorf("%s = %v, want %v", k, rows[0][k], v)
		}
	}
	lines := strings.Split(strings.TrimRight(res.stderr, "\n"), "\n")
	if !strings.HasPrefix(lines[0], `{"event":"login.url","url":"`+r.srv.URL+`/oauth2/auth?`) {
		t.Errorf("first stderr line is not the address event: %q", lines[0])
	}
	if !strings.Contains(lines[0], `"wait_seconds":300`) || !strings.Contains(lines[0], "code_challenge_method=S256") {
		t.Errorf("event line: %q", lines[0])
	}
	s := signInSummary(t, res)
	if s["ok"] != true || !strings.Contains(fmt.Sprint(s["warnings"]), "No keychain is available here, so the tokens were saved in") {
		t.Errorf("summary: %v", s)
	}
	p := r.profiles(t)
	si, ok := p.SignIn(signintest.AccountID)
	if !ok || si.ClientID != signintest.ClientID || si.Issuer != r.srv.URL || si.Store != "file" || si.ExpiresAt == "" || p.Default() != "demo" {
		t.Errorf("sign-in record: %+v default %q", si, p.Default())
	}
	if sp, ok := p.SignInProfile("demo"); !ok || sp.AccountID != signintest.AccountID {
		t.Errorf("configuration: %+v", sp)
	}
	pair := r.tokens(t, signintest.AccountID)
	if pair.Refresh == "" || pair.Access == "" {
		t.Fatalf("tokens: %+v", pair)
	}
	privatetest.File(t, filepath.Join(r.home, config.TokensFileName))
	if _, err := os.Stat(filepath.Join(r.home, config.FileName)); err == nil {
		t.Error("config.json was written")
	}
	profiles, _ := os.ReadFile(filepath.Join(r.home, config.ProfilesFileName))
	if bytes.Contains(profiles, []byte(pair.Refresh)) || bytes.Contains(profiles, []byte(pair.Access)) {
		t.Error("cld-profiles.json holds a token")
	}
	for _, ua := range r.srv.UserAgents() {
		if !strings.HasPrefix(ua, "CloudinaryCLI/") {
			t.Errorf("token endpoint User-Agent %q", ua)
		}
	}
	reqs := r.srv.APIRequests()
	if len(reqs) != 1 || reqs[0].Path != "/v1_1/demo/ping" || reqs[0].Authorization != "Bearer "+pair.Access {
		t.Errorf("check request: %+v", reqs)
	}
}

// With a keychain: the tokens go to one entry for the account, and no file under the config
// directory holds a token.
func TestLoginKeychain(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, true)
	res := r.login(t, "--cloud", "demo")
	if !strings.Contains(res.stdout, `"store":"keychain"`) || strings.Contains(res.stderr, "No keychain") {
		t.Errorf("stdout %s stderr %s", res.stdout, res.stderr)
	}
	names := r.kc.Names()
	if len(names) != 1 || !strings.HasSuffix(names[0], signintest.AccountID+":signin") {
		t.Fatalf("keychain entries %v", names)
	}
	v, _ := r.kc.Get(context.Background(), names[0])
	var pair config.TokenPair
	if err := json.Unmarshal([]byte(v), &pair); err != nil || pair.Access == "" || pair.Refresh == "" {
		t.Fatalf("entry: %v", err)
	}
	t.Logf("token sizes: access %d bytes, refresh %d bytes, entry %d of %d bytes", len(pair.Access), len(pair.Refresh), len(v), keychain.MaxSecretBytes)
	_ = filepath.WalkDir(r.home, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, _ := os.ReadFile(path)
		if bytes.Contains(b, []byte(pair.Refresh)) || bytes.Contains(b, []byte(pair.Access)) {
			t.Errorf("%s holds a token", path)
		}
		return nil
	})
	// Using it reads the keychain once and sends the stored token.
	res = r.run(t, runOpts{}, "whoami", "--json")
	if res.code != 0 || !strings.Contains(res.stdout, `"type":"oauth"`) || !strings.Contains(res.stdout, `"store":"keychain"`) {
		t.Fatalf("whoami: %d %s %s", res.code, res.stdout, res.stderr)
	}
	reqs := r.srv.APIRequests()
	if got := reqs[len(reqs)-1].Authorization; got != "Bearer "+pair.Access {
		t.Errorf("whoami sent %q", got)
	}
}

// An access token too long for the keychain is not stored: only the refresh token is, and
// each run refreshes (at most once per run).
func TestLoginKeychainLongAccessToken(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, true)
	r.srv.BigAccess = true
	r.login(t, "--cloud", "demo")
	v, _ := r.kc.Get(context.Background(), r.kc.Names()[0])
	var pair config.TokenPair
	_ = json.Unmarshal([]byte(v), &pair)
	if pair.Access != "" || pair.Refresh == "" || len(v) > keychain.MaxSecretBytes {
		t.Fatalf("entry kept the access token, or is too long: %d bytes", len(v))
	}
	before := r.srv.Refreshes()
	res := r.run(t, runOpts{}, "whoami", "--json")
	if res.code != 0 || r.srv.Refreshes() != before+1 {
		t.Fatalf("whoami: %d, refreshes %d -> %d\n%s", res.code, before, r.srv.Refreshes(), res.stderr)
	}
}

func TestLoginCloudOutsideAccount(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	res := r.run(t, runOpts{open: signintest.Browser()}, "login", "--cloud", "elsewhere", "--no-browser", "--json")
	wantSignInError(t, res, "FORBIDDEN", 3, "elsewhere", "not in the account")
	r.nothingSaved(t)
	if len(r.srv.Revoked()) != 1 {
		t.Errorf("the sign-in was not revoked: %v", r.srv.Revoked())
	}
	// Two good clouds and one outside: one item per cloud, the failed one with its
	// error, exit PARTIAL; the good ones are saved.
	r.srv.Clouds["staging"] = true
	res = r.run(t, runOpts{open: signintest.Browser()}, "login", "--cloud", "demo", "--cloud", "elsewhere", "--cloud", "staging", "--no-browser", "--json")
	var items []map[string]any
	_ = json.Unmarshal([]byte(res.stdout), &items)
	if res.code != 11 || len(items) != 3 || items[0]["ok"] != true || items[1]["ok"] != false || items[2]["ok"] != true ||
		items[1]["action"] != "not saved" || !strings.Contains(fmt.Sprint(items[1]["error"]), "FORBIDDEN") {
		t.Fatalf("exit %d stdout %s\nstderr %s", res.code, res.stdout, res.stderr)
	}
	if e, _ := signInSummary(t, res)["error"].(map[string]any); e["code"] != "PARTIAL" {
		t.Errorf("summary %s", res.stderr)
	}
	p := r.profiles(t)
	if _, ok := p.SignInProfile("elsewhere"); ok {
		t.Error("elsewhere was saved")
	}
	if got := p.SignInProfilesOf(signintest.AccountID); strings.Join(got, ",") != "demo,staging" {
		t.Errorf("saved %v", got)
	}
}

func TestLoginDenied(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	r.srv.DenyAuth = true
	res := r.run(t, runOpts{open: signintest.Browser()}, "login", "--cloud", "demo", "--no-browser", "--json")
	wantSignInError(t, res, "AUTH_INVALID", 3, "access_denied", "cld login")
	r.nothingSaved(t)
}

func TestLoginBotFilter(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	r.srv.BotFilter = true
	res := r.run(t, runOpts{open: signintest.Browser()}, "login", "--cloud", "demo", "--no-browser", "--json")
	msg, _ := wantSignInError(t, res, "NETWORK", 7, "bot filter")
	if strings.Contains(msg, "refused the sign-in") {
		t.Errorf("reads as a refused sign-in: %s", msg)
	}
	r.nothingSaved(t)
}

func TestLoginWaitEnds(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	// Nobody opens the address: the wait (1 second here) ends.
	res := r.run(t, runOpts{}, "login", "--cloud", "demo", "--no-browser", "--wait", "1", "--json")
	wantSignInError(t, res, "TIMEOUT", 9, "--wait")
	r.nothingSaved(t)
}

func TestLoginPortTaken(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	port := fmt.Sprint(ln.Addr().(*net.TCPAddr).Port)
	res := r.run(t, runOpts{env: map[string]string{"CLOUDINARY_OAUTH_REDIRECT_PORT": port}}, "login", "--cloud", "demo", "--no-browser", "--json")
	wantSignInError(t, res, "CONFLICT", 5, port, "API key")
	r.nothingSaved(t)
}

// A callback with another state fails the sign-in; the state is not shown, and a second
// callback is not accepted.
func TestLoginWrongState(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	var second atomic.Int32
	open := func(addr string) error {
		u, _ := url.Parse(addr)
		redirect := u.Query().Get("redirect_uri")
		sealed := &http.Client{Transport: signintest.LoopbackOnly{}}
		resp, err := sealed.Get(redirect + "?code=forged-code-123456&state=not-the-state-000") //nolint:noctx // loopback test
		if err != nil {
			return err
		}
		_ = resp.Body.Close()
		resp, err = sealed.Get(redirect + "?code=forged-code-123456&state=" + u.Query().Get("state")) //nolint:noctx // loopback test
		if err == nil {
			second.Store(int32(resp.StatusCode))
			_ = resp.Body.Close()
		}
		return nil
	}
	rc, stderr := r.rc(runOpts{open: open})
	res := runWith(context.Background(), rc, []string{"login", "--cloud", "demo", "--no-browser", "--json"})
	msg, _ := wantSignInError(t, res, "AUTH_INVALID", 3, "state")
	if strings.Contains(msg, "not-the-state") {
		t.Errorf("the wrong state is quoted: %s", msg)
	}
	_ = stderr
	if second.Load() == http.StatusOK {
		t.Error("a second callback was accepted")
	}
	r.nothingSaved(t)
	if len(r.srv.UserAgents()) != 0 {
		t.Error("a code was exchanged")
	}
}

// Signing in again to the same account replaces its tokens, revokes the old refresh token and
// adds the new clouds; a second account stays signed in beside the first.
func TestLoginAgainAndSecondAccount(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	r.srv.Clouds["staging"] = true
	r.login(t, "--cloud", "demo")
	first := r.tokens(t, signintest.AccountID)
	res := r.login(t, "--cloud", "staging")
	if !strings.Contains(res.stdout, `"default":"no"`) {
		t.Errorf("stdout %s", res.stdout)
	}
	second := r.tokens(t, signintest.AccountID)
	if second.Refresh == first.Refresh {
		t.Error("tokens not replaced")
	}
	if rv := r.srv.Revoked(); len(rv) != 1 || rv[0] != first.Refresh {
		t.Errorf("old refresh token not revoked: %d revoked", len(rv))
	}
	p := r.profiles(t)
	if got := p.SignInProfilesOf(signintest.AccountID); strings.Join(got, ",") != "demo,staging" {
		t.Errorf("configurations %v", got)
	}
	// Another account (the stand-in now issues for it).
	r.srv.Account = "acct-other99"
	r.srv.Clouds["other"] = true
	r.login(t, "--cloud", "other", "--name", "theirs")
	p = r.profiles(t)
	if got := p.SignInAccounts(); len(got) != 2 {
		t.Errorf("accounts %v", got)
	}
	if sp, _ := p.SignInProfile("theirs"); sp.CloudName != "other" || sp.AccountID != "acct-other99" {
		t.Errorf("theirs: %+v", sp)
	}
	// A name signed in to another account is refused.
	res = r.run(t, runOpts{open: signintest.Browser()}, "login", "--cloud", "demo", "--no-browser", "--json")
	wantSignInError(t, res, "CONFLICT", 5, "demo")
}

// A name saved with an API key is refused before the browser opens.
func TestLoginNameTaken(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	if err := os.WriteFile(filepath.Join(r.home, config.FileName), []byte(`{"demo": "`+testCloudURL+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	res := r.run(t, runOpts{open: signintest.Browser()}, "login", "--cloud", "demo", "--no-browser", "--json")
	wantSignInError(t, res, "CONFLICT", 5, "--name")
	if strings.Contains(res.stderr, "login.url") {
		t.Error("the browser step ran")
	}
}

func TestLoginDryRun(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	res := r.run(t, runOpts{}, "login", "--cloud", "demo", "--no-browser", "--dry-run", "--json")
	if res.code != 0 || !strings.Contains(res.stdout, `"action":"would save"`) || strings.Contains(res.stderr, "login.url") {
		t.Fatalf("%d %s %s", res.code, res.stdout, res.stderr)
	}
	r.nothingSaved(t)
}

// whoami, config -ls, -s and bare config show the kind, account and store, never a token; the
// API-key rows keep their shape.
func TestSignedInShown(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	r.login(t, "--cloud", "demo")
	res := r.run(t, runOpts{}, "whoami", "--json")
	var w map[string]any
	_ = json.Unmarshal([]byte(res.stdout), &w)
	if w["type"] != "oauth" || w["account_id"] != signintest.AccountID || w["store"] != "file" || w["access_expires_at"] == "" || w["status"] != "ok" || w["api_secret"] != nil || w["api_key"] != nil || w["claim_url"] != nil {
		t.Errorf("whoami: %s", res.stdout)
	}
	res = r.run(t, runOpts{}, "whoami", "--no-check", "--json")
	if res.code != 0 || !strings.Contains(res.stdout, `"status":"not checked"`) {
		t.Errorf("whoami --no-check: %s", res.stdout)
	}
	res = r.run(t, runOpts{}, "config", "-ls", "--json")
	if !strings.Contains(res.stdout, `{"name":"demo","cloud_name":"demo","type":"oauth","source":"saved","store":"file","default":true,"active":true}`) {
		t.Errorf("-ls: %s", res.stdout)
	}
	for _, args := range [][]string{{"config", "-s", "demo", "--json"}, {"config", "--json"}} {
		res = r.run(t, runOpts{}, args...)
		var obj map[string]any
		_ = json.Unmarshal([]byte(res.stdout), &obj)
		if obj["type"] != "oauth" || obj["account_id"] != signintest.AccountID || obj["store"] != "file" || obj["signin"] != "active" || obj["api_secret"] != nil || obj["api_key"] != nil {
			t.Errorf("%v: %s", args, res.stdout)
		}
	}
	// An API-key whoami keeps its fields.
	res = r.run(t, runOpts{env: map[string]string{"CLOUDINARY_HOME": t.TempDir(), "CLOUDINARY_URL": testCloudURL}}, "whoami", "--no-check", "--json")
	var k map[string]any
	_ = json.Unmarshal([]byte(res.stdout), &k)
	if _, has := k["type"]; has || len(k) != 9 {
		t.Errorf("API-key whoami changed shape: %s", res.stdout)
	}
}

// A stale token is refreshed once before use, under the lock, and the rotated tokens and the
// new expiry are stored.
func TestSignInRefreshBeforeUse(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	access, refresh := r.srv.IssueExpired()
	r.seed(t, access, refresh, "demo")
	res := r.run(t, runOpts{}, "api", "usage", "get-usage", "--json")
	if res.code != 0 {
		t.Fatalf("%d %s", res.code, res.stderr)
	}
	if r.srv.Refreshes() != 1 {
		t.Errorf("refreshes %d", r.srv.Refreshes())
	}
	pair := r.tokens(t, signintest.AccountID)
	if pair.Refresh == refresh || pair.Access == access || r.srv.Live(refresh) {
		t.Error("tokens not rotated")
	}
	reqs := r.srv.APIRequests()
	if len(reqs) != 1 || reqs[0].Authorization != "Bearer "+pair.Access || reqs[0].Path != "/v1_1/demo/usage" {
		t.Errorf("requests %+v", reqs)
	}
	if si, _ := r.profiles(t).SignIn(signintest.AccountID); si.ExpiresAt == "" {
		t.Error("expiry not recorded")
	}
	// The next run uses the stored token: no refresh.
	r.run(t, runOpts{}, "api", "usage", "get-usage", "--json")
	if r.srv.Refreshes() != 1 {
		t.Errorf("refreshes %d after a second run", r.srv.Refreshes())
	}
}

// A token that looks fresh but is refused is refreshed once and the request sent once more; a
// second refusal is reported with a fix naming cld login.
func TestSignInRefreshOn401(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	r.srv.IssuedAgo = time.Minute // issued a while ago, so a refusal is taken as an expiry
	access, refresh := r.srv.Issue()
	r.seed(t, access, refresh, "demo")
	r.srv.Expire(access)
	res := r.run(t, runOpts{}, "whoami", "--json")
	if res.code != 0 || r.srv.Refreshes() != 1 || len(r.srv.APIRequests()) != 2 {
		t.Fatalf("%d refreshes %d requests %d\n%s", res.code, r.srv.Refreshes(), len(r.srv.APIRequests()), res.stderr)
	}
	// Every token refused: one refresh, one resend, then the API's refusal of a token just
	// issued, which signing in again would not help.
	r2 := newSigninRig(t, false)
	r2.srv.IssuedAgo = time.Minute
	a2, f2 := r2.srv.Issue()
	r2.seed(t, a2, f2, "demo")
	r2.srv.TTL = -time.Minute // every token it issues is already expired at the server
	r2.srv.Expire(a2)
	res = r2.run(t, runOpts{}, "api", "usage", "get-usage", "--json")
	wantSignInError(t, res, "AUTH_INVALID", 3, "may not accept a sign-in")
	if r2.srv.Refreshes() != 1 || len(r2.srv.APIRequests()) != 2 {
		t.Errorf("refreshes %d requests %d", r2.srv.Refreshes(), len(r2.srv.APIRequests()))
	}
}

// An endpoint that refuses every token, a fresh one included, spends no refresh token: the
// 401 of a token issued moments ago is the API's refusal.
func TestSignInFreshTokenRefusedNoRefresh(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	access, refresh := r.srv.Issue() // issued now
	r.seed(t, access, refresh, "demo")
	r.srv.Expire(access) // the API refuses it all the same
	for i := 0; i < 3; i++ {
		res := r.run(t, runOpts{}, "api", "usage", "get-usage", "--json")
		_, fix := wantSignInError(t, res, "AUTH_INVALID", 3, "may not accept a sign-in")
		if strings.Contains(fix, "cld login") {
			t.Errorf("fix says sign in again: %s", fix)
		}
	}
	if r.srv.Refreshes() != 0 {
		t.Errorf("refreshes %d, want 0", r.srv.Refreshes())
	}
}

// "account cloud mismatch" is not a reason to refresh: it is FORBIDDEN naming the cloud.
func TestSignInCloudMismatch(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	access, refresh := r.srv.Issue()
	r.seed(t, access, refresh, "notmine")
	res := r.run(t, runOpts{}, "api", "usage", "get-usage", "--json")
	wantSignInError(t, res, "FORBIDDEN", 3, "notmine", "not in the account", "cld login --cloud notmine")
	if r.srv.Refreshes() != 0 || len(r.srv.APIRequests()) != 1 {
		t.Errorf("refreshes %d requests %d", r.srv.Refreshes(), len(r.srv.APIRequests()))
	}
}

// A refresh the server refuses fails the command with a fix naming cld login; nothing goes on
// with the expired token. A server that echoes the refresh token in its error leaks nothing.
func TestSignInRefreshFails(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	access, refresh := r.srv.IssueExpired()
	r.seed(t, access, refresh, "demo")
	r.srv.Issue() // unrelated
	// Revoke the refresh token at the server.
	rc, _ := r.rc(runOpts{})
	oc := rc.OAuthClient(config.SignIn{Issuer: r.srv.URL, ClientID: signintest.ClientID}, "")
	if err := oc.Revoke(context.Background(), refresh); err != nil {
		t.Fatal(err)
	}
	res := r.run(t, runOpts{}, "api", "usage", "get-usage", "--json")
	wantSignInError(t, res, "AUTH_INVALID", 3, "expired or was revoked", "cld login --cloud demo")
	if len(r.srv.APIRequests()) != 0 {
		t.Error("a request was sent with the expired token")
	}
	for _, s := range []string{refresh, access} {
		if strings.Contains(res.stderr, s) {
			t.Error("a token is in the error")
		}
	}
	r2 := newSigninRig(t, false)
	a2, f2 := r2.srv.IssueExpired()
	r2.seed(t, a2, f2, "demo")
	r2.srv.EchoOnRefresh = true
	res = r2.run(t, runOpts{}, "whoami", "--json")
	if res.code == 0 || strings.Contains(res.stderr, f2) || strings.Contains(res.stderr, "ory_rt_") {
		t.Errorf("echoed token: %s", res.stderr)
	}
}

// Many processes (here goroutines, each a run of its own sharing the config directory) that
// find the same stale token make exactly one refresh; the others adopt its result.
func TestSignInConcurrentRefresh(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	access, refresh := r.srv.IssueExpired()
	r.seed(t, access, refresh, "demo")
	const n = 20
	var wg sync.WaitGroup
	codes := make([]int, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rc, _ := r.rc(runOpts{})
			codes[i] = runWith(context.Background(), rc, []string{"whoami", "--json"}).code
		}(i)
	}
	wg.Wait()
	for i, c := range codes {
		if c != 0 {
			t.Errorf("run %d exit %d", i, c)
		}
	}
	if r.srv.Refreshes() != 1 || r.srv.Reused() != 0 {
		t.Errorf("refreshes %d, reused refresh tokens %d; want 1 and 0", r.srv.Refreshes(), r.srv.Reused())
	}
}

// The token goes only to the default API host or a loopback stand-in: an upload_prefix
// elsewhere fails before anything is sent, a proxy setting never sees it, and a redirect is
// not followed.
func TestSignInTokenHosts(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	access, refresh := r.srv.Issue()
	r.seed(t, access, refresh, "demo")

	var sent atomic.Int32
	recorder := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		sent.Add(1)
		return nil, fmt.Errorf("no network")
	})
	res := r.run(t, runOpts{http: recorder, env: map[string]string{"CLOUDINARY_UPLOAD_PREFIX": "https://api.example.com"}}, "whoami", "--json")
	wantSignInError(t, res, "USAGE", 2, "https://api.example.com", "upload_prefix")
	if sent.Load() != 0 {
		t.Error("a request was sent")
	}

	// A proxy (HTTPS_PROXY or api_proxy) records what it is asked for and refuses to connect.
	var mu sync.Mutex
	var asked []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		asked = append(asked, req.Method+" "+req.Host+" auth="+req.Header.Get("Authorization"))
		mu.Unlock()
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxy.Close()
	// The loopback stand-in is never proxied, by either setting: the run works, the proxy
	// sees nothing.
	for _, env := range []map[string]string{{"HTTPS_PROXY": proxy.URL, "HTTP_PROXY": proxy.URL}, {"CLOUDINARY_API_PROXY": proxy.URL}} {
		rc, _ := r.rc(runOpts{env: env})
		rc.HTTP = sealedReal(t, rc, env["CLOUDINARY_API_PROXY"]) // the real sender's proxy rules, sealed
		res = runWith(context.Background(), rc, []string{"whoami", "--json"})
		if res.code != 0 || len(asked) != 0 {
			t.Errorf("loopback with %v: exit %d, proxy saw %q\n%s", env, res.code, asked, res.stderr)
		}
	}
	// To the real API host, through either proxy setting, the proxy is asked only to CONNECT
	// (the token would travel inside TLS, end to end): it never sees an Authorization header.
	// It refuses, so nothing leaves this machine; and the sender is sealed (signintest.Sealed),
	// so a direct connection to api.cloudinary.com would be refused rather than made.
	for _, env := range []map[string]string{{"HTTPS_PROXY": proxy.URL}, {"CLOUDINARY_API_PROXY": proxy.URL}} {
		mu.Lock()
		asked = nil
		mu.Unlock()
		env["CLOUDINARY_UPLOAD_PREFIX"] = "https://api.cloudinary.com"
		rc, _ := r.rc(runOpts{env: env})
		rc.HTTP = sealedReal(t, rc, env["CLOUDINARY_API_PROXY"]) // a direct dial would be refused
		res = runWith(context.Background(), rc, []string{"whoami", "--json"})
		mu.Lock()
		got := append([]string(nil), asked...)
		mu.Unlock()
		if res.code == 0 || len(got) == 0 {
			t.Fatalf("api host through a proxy %v: exit %d, proxy saw %q", env, res.code, got)
		}
		for _, a := range got {
			if a != "CONNECT api.cloudinary.com:443 auth=" {
				t.Errorf("proxy %v was asked %q, want only a CONNECT with no Authorization", env, a)
			}
		}
		r.noTokens(t, res)
	}

	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Authorization") != "" {
			elsewhere.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer other.Close()
	redirecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, other.URL+req.URL.Path, http.StatusFound)
	}))
	defer redirecting.Close()
	rc, _ := r.rc(runOpts{env: map[string]string{"CLOUDINARY_UPLOAD_PREFIX": redirecting.URL}})
	rc.HTTP = sealedReal(t, rc, "") // the real sender: it follows no redirect
	res = runWith(context.Background(), rc, []string{"whoami", "--json"})
	if res.code == 0 || elsewhere.Load() != 0 {
		t.Errorf("redirect: exit %d, the other host got the token %d times", res.code, elsewhere.Load())
	}
}

// sealedReal is the real sender (transport.NewHTTPClient: the proxy rules of rc's environment
// and apiProxy, no redirect followed) with connections allowed to the loopback address only.
func sealedReal(t *testing.T, rc *runctx.Context, apiProxy string) *http.Client {
	t.Helper()
	hc, err := transport.NewHTTPClient(rc.Getenv, apiProxy)
	if err != nil {
		t.Fatal(err)
	}
	return signintest.Sealed(hc)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A dry run that sends nothing does not refresh; signing needs a secret a sign-in does not have.
func TestSignInDryRunAndSecret(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	access, refresh := r.srv.IssueExpired()
	r.seed(t, access, refresh, "demo")
	res := r.run(t, runOpts{}, "api", "assets", "update-resource-by-asset-id", "--asset-id", "abc", "--tags", "x", "--dry-run", "--json")
	if res.code != 0 || r.srv.Refreshes() != 0 || len(r.srv.APIRequests()) != 0 || !strings.Contains(res.stdout, "Bearer ****") {
		t.Errorf("dry run: %d refreshes %d requests %d\n%s\n%s", res.code, r.srv.Refreshes(), len(r.srv.APIRequests()), res.stdout, res.stderr)
	}
	res = r.run(t, runOpts{}, "url", "sample", "--sign", "--json")
	wantSignInError(t, res, "AUTH_MISSING", 3, "sign-in", "drop --sign")
	res = r.run(t, runOpts{}, "download", "sample", "--json", "--yes")
	wantSignInError(t, res, "AUTH_MISSING", 3, "sign-in")
	res = r.run(t, runOpts{}, "url", "sample", "--json")
	if res.code != 0 {
		t.Errorf("an unsigned URL needs no secret: %s", res.stderr)
	}
}

func TestLogout(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, true)
	r.srv.Clouds["staging"] = true
	r.login(t, "--cloud", "demo", "--cloud", "staging")
	pair := func() config.TokenPair {
		v, _ := r.kc.Get(context.Background(), r.kc.Names()[0])
		var p config.TokenPair
		_ = json.Unmarshal([]byte(v), &p)
		return p
	}()
	// Off a terminal without --yes: USAGE naming --yes, nothing changes.
	res := r.run(t, runOpts{}, "logout", "--json")
	wantSignInError(t, res, "USAGE", 2, "--yes", "demo, staging")
	if len(r.kc.Names()) != 1 {
		t.Fatal("changed without confirmation")
	}
	res = r.run(t, runOpts{}, "logout", "--dry-run", "--json")
	if res.code != 0 || !strings.Contains(res.stdout, `"action":"would sign out"`) || len(r.srv.Revoked()) != 0 {
		t.Errorf("dry run: %s", res.stdout)
	}
	// The default view is one sentence that reads as one.
	res = r.run(t, runOpts{}, "logout", "--dry-run")
	if want := "Would end the sign-in for account " + r.srv.Account + " and remove 2 configurations: demo, staging; nothing was sent or written."; res.code != 0 || !strings.Contains(res.stderr, want) {
		t.Errorf("dry run sentence: %q", res.stderr)
	}
	res = r.run(t, runOpts{}, "logout", "--yes", "--json")
	if res.code != 0 {
		t.Fatalf("%d %s", res.code, res.stderr)
	}
	if !strings.Contains(res.stdout, `"removed":["demo","staging"],"revoked":true,"default":"cleared"`) {
		t.Errorf("stdout %s", res.stdout)
	}
	if rv := r.srv.Revoked(); len(rv) != 1 || rv[0] != pair.Refresh {
		t.Error("not revoked")
	}
	if len(r.kc.Names()) != 0 {
		t.Errorf("keychain entries remain: %v", r.kc.Names())
	}
	p := r.profiles(t)
	if len(p.SignInAccounts()) != 0 || len(p.Names()) != 0 || p.Default() != "" {
		t.Errorf("profiles remain: %v %v %q", p.SignInAccounts(), p.Names(), p.Default())
	}
	// Nothing left: success, nothing to do.
	res = r.run(t, runOpts{}, "logout", "--yes", "--json")
	if res.code != 0 || res.stdout != "[]\n" {
		t.Errorf("logout with none: %d %q", res.code, res.stdout)
	}
}

// A revocation that fails still removes the sign-in here, with a warning.
func TestLogoutRevokeFails(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	r.login(t, "--cloud", "demo")
	r.srv.FailRevoke = true
	res := r.run(t, runOpts{}, "logout", "demo", "--yes", "--json")
	if res.code != 0 || !strings.Contains(fmt.Sprint(signInSummary(t, res)["warnings"]), "may still honour it") || !strings.Contains(res.stdout, `"revoked":false`) {
		t.Fatalf("%d %s %s", res.code, res.stdout, res.stderr)
	}
	if _, err := os.Stat(filepath.Join(r.home, config.TokensFileName)); err == nil {
		t.Error("the tokens file remains")
	}
}

// Several sign-ins: a name is needed; a configuration names its account; --all ends every one.
func TestLogoutChoose(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	r.login(t, "--cloud", "demo")
	r.srv.Account = "acct-second"
	r.srv.Clouds["two"] = true
	r.login(t, "--cloud", "two")
	res := r.run(t, runOpts{}, "logout", "--yes", "--json")
	wantSignInError(t, res, "USAGE", 2, "--all", "acct-second")
	res = r.run(t, runOpts{}, "logout", "nope", "--yes", "--json")
	wantSignInError(t, res, "NOT_FOUND", 4)
	res = r.run(t, runOpts{}, "logout", "two", "--yes", "--json")
	if res.code != 0 || !strings.Contains(res.stdout, `"account_id":"acct-second"`) {
		t.Fatalf("%s %s", res.stdout, res.stderr)
	}
	if got := r.profiles(t).SignInAccounts(); len(got) != 1 || got[0] != signintest.AccountID {
		t.Errorf("accounts %v", got)
	}
	res = r.run(t, runOpts{}, "logout", "--all", "--yes", "--json")
	if res.code != 0 || len(r.profiles(t).SignInAccounts()) != 0 {
		t.Errorf("--all: %s", res.stderr)
	}
}

// config -rm on a signed-in configuration removes only it; when it was the last, the run says
// the sign-in remains and how to end it. config -n under a signed-in name is CONFLICT.
func TestConfigWithSignIn(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	r.login(t, "--cloud", "demo")
	res := r.run(t, runOpts{}, "config", "-n", "demo", testCloudURL, "--no-check", "--yes", "--json")
	wantSignInError(t, res, "CONFLICT", 5, "demo")
	res = r.run(t, runOpts{}, "config", "-rm", "demo", "--yes", "--json")
	if res.code != 0 || !strings.Contains(fmt.Sprint(signInSummary(t, res)["warnings"]), "cld logout "+signintest.AccountID) {
		t.Fatalf("%d %s", res.code, res.stderr)
	}
	p := r.profiles(t)
	if _, ok := p.SignIn(signintest.AccountID); !ok || len(p.Names()) != 0 {
		t.Errorf("sign-in or configuration: %v %v", p.SignInAccounts(), p.Names())
	}
	if r.tokens(t, signintest.AccountID).Refresh == "" {
		t.Error("the tokens went with the configuration")
	}
	// cld logout by account still ends it.
	res = r.run(t, runOpts{}, "logout", signintest.AccountID, "--yes", "--json")
	if res.code != 0 {
		t.Errorf("%s", res.stderr)
	}
}

// Completion: login's --store values; logout's argument is a signed-in account or a
// configuration that uses one, read from cld-profiles.json with no keychain call and no
// request; --profile offers the signed-in configurations too.
func TestSignInCompletion(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	access, refresh := r.srv.Issue()
	r.seed(t, access, refresh, "demo", "dev")
	env := map[string]string{"CLOUDINARY_HOME": r.home}
	if got := completeWith(t, "__complete", env, "", "login", "--store", ""); strings.Join(got.names, ",") != "keychain,file" {
		t.Errorf("login --store: %v", got.names)
	}
	if got := completeWith(t, "__complete", env, "", "logout", ""); strings.Join(got.names, ",") != signintest.AccountID+",demo,dev" {
		t.Errorf("logout: %v", got.names)
	}
	if got := completeWith(t, "__complete", env, "", "--profile", "d"); strings.Join(got.names, ",") != "demo,dev" {
		t.Errorf("--profile: %v", got.names)
	}
}

// --quiet does not hide the sign-in address: it is shown whenever the command waits for it,
// and nothing else gets through.
func TestLoginQuietShowsAddress(t *testing.T) {
	t.Parallel()
	for _, mode := range [][]string{{"--quiet"}, {"--quiet", "--json"}} {
		r := newSigninRig(t, false)
		rc, stderr := r.rc(runOpts{open: signintest.Browser()})
		args := append([]string{"login", "--cloud", "demo", "--no-browser"}, mode...)
		res := runWith(context.Background(), rc, args)
		r.noTokens(t, res)
		if res.code != 0 || len(stderr.urls) != 1 {
			t.Fatalf("%v: exit %d, address shown %d times\n%s", mode, res.code, len(stderr.urls), res.stderr)
		}
		lines := strings.Split(strings.TrimRight(res.stderr, "\n"), "\n")
		if len(mode) == 2 {
			if len(lines) != 1 || !strings.HasPrefix(lines[0], `{"event":"login.url","url":`) {
				t.Errorf("%v: stderr %q, want only the address event", mode, res.stderr)
			}
		} else if len(lines) != 3 || lines[0] != "Open this address to sign in:" || lines[1] != stderr.urls[0] ||
			lines[2] != "Waiting up to 5 minutes for you to approve." {
			t.Errorf("%v: stderr %q, want only the address in sentences", mode, res.stderr)
		}
	}
}

// A config write goes ahead while a slow refresh is in flight: the refresh holds its own lock,
// not the config lock, across its network call.
func TestConfigWriteDuringRefresh(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	access, refresh := r.srv.IssueExpired()
	r.seed(t, access, refresh, "demo")
	gate := make(chan struct{})
	entered := make(chan struct{}, 1)
	r.srv.Gate = gate
	r.srv.OnToken = func(string) { entered <- struct{}{} }
	done := make(chan result, 1)
	go func() {
		rc, _ := r.rc(runOpts{})
		done <- runWith(context.Background(), rc, []string{"whoami", "--json"})
	}()
	<-entered // the refresh request is at the server, held there
	res := r.run(t, runOpts{}, "config", "-n", "other", testCloudURL, "--no-check", "--store", "file", "--lock-timeout", "1", "--json")
	close(gate)
	if res.code != 0 {
		t.Errorf("config -n during a refresh: %d %s", res.code, res.stderr)
	}
	if w := <-done; w.code != 0 || r.srv.Refreshes() != 1 {
		t.Errorf("whoami: %d, refreshes %d\n%s", w.code, r.srv.Refreshes(), w.stderr)
	}
}

// A stored issuer cld does not sign in with is never sent a token, by a command or by logout;
// logout still removes the sign-in here, with a warning.
func TestSignInStoredIssuerRefused(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	access, refresh := r.srv.IssueExpired()
	r.seed(t, access, refresh, "demo")
	path := filepath.Join(r.home, config.ProfilesFileName)
	b, _ := os.ReadFile(path)
	if err := os.WriteFile(path, bytes.ReplaceAll(b, []byte(r.srv.URL), []byte("http://evil.example")), 0o600); err != nil {
		t.Fatal(err)
	}
	var sent atomic.Int32
	recorder := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		sent.Add(1)
		return nil, fmt.Errorf("no network")
	})
	res := r.run(t, runOpts{http: recorder}, "api", "usage", "get-usage", "--json")
	wantSignInError(t, res, "AUTH_MISSING", 3, "cld login")
	res = r.run(t, runOpts{http: recorder}, "logout", "--yes", "--json")
	if res.code != 0 || !strings.Contains(res.stdout, `"revoked":false`) || !strings.Contains(res.stderr, "nothing was sent to revoke it") {
		t.Errorf("logout: %d %s %s", res.code, res.stdout, res.stderr)
	}
	if sent.Load() != 0 {
		t.Errorf("%d requests sent", sent.Load())
	}
	if len(r.profiles(t).SignInAccounts()) != 0 {
		t.Error("the sign-in was not removed")
	}
}

// An upload_prefix a token may not go to is one USAGE error before anything is sent, also for
// a command that sends many requests (cld upload), never a per-item failure.
func TestSignInUploadPrefixRefusedOnce(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	access, refresh := r.srv.Issue()
	r.seed(t, access, refresh, "demo")
	dir := t.TempDir()
	for _, n := range []string{"a.jpg", "b.jpg"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("jpeg"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	res := r.run(t, runOpts{env: map[string]string{"CLOUDINARY_UPLOAD_PREFIX": "https://upload.example.com"}},
		"upload", filepath.Join(dir, "a.jpg"), filepath.Join(dir, "b.jpg"), "--json")
	wantSignInError(t, res, "USAGE", 2, "upload_prefix")
	if len(r.srv.APIRequests()) != 0 {
		t.Error("a request was sent")
	}
}

// Listing the account's environments (cld login with no --cloud).

func threeCustomers(r *signinRig) {
	r.srv.Clouds["staging"], r.srv.Clouds["archive"] = true, true
	r.gw.Customers = []map[string]any{
		signintest.Customer("demo", "Demo site", "active"),
		signintest.Customer("staging", "Staging", "active"),
		signintest.Customer("archive", "Old \x1b[31marchive\x1b[0m", "disabled"),
	}
}

// onlyListing fails unless every request the gateway got is the listing, with the bearer.
func onlyListing(t *testing.T, r *signinRig, want int) {
	t.Helper()
	got := r.gw.Requests()
	if len(got) != want {
		t.Errorf("the gateway got %d requests, want %d: %+v", len(got), want, got)
	}
	for _, q := range got {
		if q.Method != "GET" || q.Path != "/v2605/platform/customers" || !strings.HasPrefix(q.Authorization, "Bearer ") ||
			!strings.Contains(q.Query, "sort_by=display_name") || q.CloudHeader != "" {
			t.Errorf("gateway request %+v", q)
		}
	}
}

// At a terminal with no --cloud: the environments are shown (names written out as text) and
// the person picks two of three.
func TestLoginListsAndAsks(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	threeCustomers(r)
	res := r.run(t, runOpts{open: signintest.Browser(), terminal: true, stdin: "1, archive\n"}, "login", "--no-browser", "--json")
	if res.code != 0 {
		t.Fatalf("%d %s", res.code, res.stderr)
	}
	var items []map[string]any
	_ = json.Unmarshal([]byte(res.stdout), &items)
	if len(items) != 2 || items[0]["id"] != "demo" || items[1]["id"] != "archive" {
		t.Errorf("items %s", res.stdout)
	}
	for _, want := range []string{"  1. demo     Demo site\n", "  2. staging  Staging\n", "  3. archive  Old \\x1b[31marchive\\x1b[0m [disabled]\n", "Which environments should this sign-in save?"} {
		if !strings.Contains(res.stderr, want) {
			t.Errorf("stderr lacks %q:\n%s", want, res.stderr)
		}
	}
	if strings.Contains(res.stderr, "\x1b") {
		t.Error("a control character from the listing reached stderr")
	}
	onlyListing(t, r, 1)
	if got := r.profiles(t).SignInProfilesOf(signintest.AccountID); strings.Join(got, ",") != "archive,demo" {
		t.Errorf("saved %v", got)
	}
}

func TestLoginListOneAndNone(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false) // one environment: saved with no question
	res := r.run(t, runOpts{open: signintest.Browser(), terminal: true}, "login", "--no-browser", "--json")
	if res.code != 0 || strings.Contains(res.stderr, "Which") || !strings.Contains(res.stdout, `"id":"demo"`) {
		t.Errorf("one: %d %s %s", res.code, res.stdout, res.stderr)
	}
	r = newSigninRig(t, false)
	r.gw.Customers = nil
	res = r.run(t, runOpts{open: signintest.Browser(), terminal: true}, "login", "--no-browser", "--json")
	wantSignInError(t, res, "NOT_FOUND", 4, "--cloud")
	r.nothingSaved(t)
	if len(r.srv.Revoked()) != 1 {
		t.Error("the grant was not revoked")
	}
	// Several, and an empty answer: nothing saved, the grant revoked, not an error.
	r = newSigninRig(t, false)
	threeCustomers(r)
	res = r.run(t, runOpts{open: signintest.Browser(), terminal: true, stdin: "\n"}, "login", "--no-browser", "--json")
	if res.code != 0 || res.stdout != "[]\n" || len(r.srv.Revoked()) != 1 {
		t.Errorf("declined: %d %q revoked %d", res.code, res.stdout, len(r.srv.Revoked()))
	}
	r.nothingSaved(t)
}

// --all saves every listed environment the check accepts (the PARTIAL rule applies), off a
// terminal too; --all with --cloud is USAGE.
func TestLoginAll(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	threeCustomers(r)
	delete(r.srv.Clouds, "archive") // listed, but the API refuses it
	res := r.run(t, runOpts{open: signintest.Browser()}, "login", "--all", "--no-browser", "--json")
	var items []map[string]any
	_ = json.Unmarshal([]byte(res.stdout), &items)
	if res.code != 11 || len(items) != 3 || items[2]["id"] != "archive" || items[2]["ok"] != false {
		t.Fatalf("%d %s\n%s", res.code, res.stdout, res.stderr)
	}
	onlyListing(t, r, 1)
	res = r.run(t, runOpts{}, "login", "--all", "--cloud", "demo", "--no-browser", "--json")
	wantSignInError(t, res, "USAGE", 2, "--all", "--cloud")
}

// Off a terminal with neither --cloud nor --all: USAGE naming both, before any request.
func TestLoginNoCloudOffTerminal(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	for _, extra := range [][]string{{}, {"--no-input"}} {
		res := r.run(t, runOpts{open: signintest.Browser()}, append([]string{"login", "--no-browser", "--json"}, extra...)...)
		wantSignInError(t, res, "USAGE", 2, "--cloud", "--all")
	}
	res := r.run(t, runOpts{open: signintest.Browser(), terminal: true, env: map[string]string{"CI": "true"}}, "login", "--no-browser", "--json")
	wantSignInError(t, res, "USAGE", 2, "--cloud", "--all")
	if len(r.srv.UserAgents()) != 0 || len(r.gw.Requests()) != 0 || len(r.srv.APIRequests()) != 0 {
		t.Error("a request was sent")
	}
	r.nothingSaved(t)
}

// --cloud never calls the gateway.
func TestLoginCloudSendsNothingToTheGateway(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	r.login(t, "--cloud", "demo")
	r.run(t, runOpts{}, "whoami", "--json")
	onlyListing(t, r, 0)
}

// A listing that fails: at a terminal a warning and the old question; with --all the error,
// naming --cloud, the grant revoked and nothing saved. A token the gateway echoes is masked.
func TestLoginListingFails(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"500", "not-json", "needs-cloud"} {
		r := newSigninRig(t, false)
		r.gw.Mode = mode
		res := r.run(t, runOpts{open: signintest.Browser(), terminal: true, stdin: "demo\n"}, "login", "--no-browser", "--json")
		if res.code != 0 || !strings.Contains(res.stderr, "could not be listed") || !strings.Contains(res.stdout, `"id":"demo"`) {
			t.Errorf("%s at a terminal: %d %s %s", mode, res.code, res.stdout, res.stderr)
		}
		r = newSigninRig(t, false)
		r.gw.Mode = mode
		res = r.run(t, runOpts{open: signintest.Browser()}, "login", "--all", "--no-browser", "--json")
		code, msg, fix := errCode(t, res)
		if res.code == 0 || !strings.Contains(msg, "could not be listed") || !strings.Contains(fix, "--cloud") || code == "" {
			t.Errorf("%s --all: %d %s", mode, res.code, res.stderr)
		}
		r.nothingSaved(t)
		if len(r.srv.Revoked()) != 1 {
			t.Errorf("%s --all: grant not revoked", mode)
		}
		if mode == "needs-cloud" {
			for _, q := range r.gw.Requests() {
				if q.CloudHeader != "" {
					t.Errorf("a cloud header was sent with no --cloud: %+v", q)
				}
			}
		}
	}
}

// Pages are followed while they advance; a gateway that ignores the page parameter stops the
// listing with a warning, and no environment is read twice.
func TestLoginListingPages(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	threeCustomers(r)
	r.gw.PageSize = 1
	res := r.run(t, runOpts{open: signintest.Browser()}, "login", "--all", "--no-browser", "--json")
	if res.code != 0 || strings.Count(res.stdout, `"ok":true`) != 3 {
		t.Errorf("pages: %d %s %s", res.code, res.stdout, res.stderr)
	}
	onlyListing(t, r, 3)
	r = newSigninRig(t, false)
	threeCustomers(r)
	r.gw.PageSize, r.gw.Mode = 1, "stuck"
	res = r.run(t, runOpts{open: signintest.Browser()}, "login", "--all", "--no-browser", "--json")
	if res.code != 0 || strings.Count(res.stdout, `"ok":true`) != 1 || !strings.Contains(res.stderr, "may be incomplete") {
		t.Errorf("stuck: %d %s %s", res.code, res.stdout, res.stderr)
	}
}

// A listed name that is not a usable cloud name is left out and never used or shown.
func TestLoginListingHostileNames(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	r.gw.Customers = []map[string]any{
		signintest.Customer("demo", "Demo", "active"),
		signintest.Customer("../evil\x1b[2J", "Evil", "active"),
		signintest.Customer("a/b", "Slash", "active"),
		signintest.Customer("..", "Dots", "active"),
	}
	res := r.run(t, runOpts{open: signintest.Browser()}, "login", "--all", "--no-browser", "--json")
	if res.code != 0 || strings.Count(res.stdout, `"ok":true`) != 1 || !strings.Contains(res.stderr, "3 environments listed") {
		t.Errorf("%d %s %s", res.code, res.stdout, res.stderr)
	}
	if strings.Contains(res.stderr+res.stdout, "evil") || strings.Contains(res.stderr+res.stdout, "a/b") {
		t.Error("a hostile name was shown")
	}
	for _, q := range r.srv.APIRequests() {
		if !strings.HasPrefix(q.Path, "/v1_1/demo/") {
			t.Errorf("request to %s", q.Path)
		}
	}
}

// The token is never sent to a gateway outside the allow-list: refused before the browser step.
func TestLoginGatewayHostRefused(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	for _, h := range []string{"https://evil.example", "http://api-gateway-production.cloudinary.app", "https://api-gateway-production.cloudinary.app:8443", "https://api.cloudinary.com"} {
		res := r.run(t, runOpts{open: signintest.Browser(), env: map[string]string{"CLOUDINARY_GATEWAY_HOST": h}}, "login", "--all", "--no-browser", "--json")
		wantSignInError(t, res, "USAGE", 2, "CLOUDINARY_GATEWAY_HOST")
	}
	if len(r.srv.UserAgents()) != 0 {
		t.Error("the sign-in went ahead")
	}
}

// A dry run with no --cloud says it would list and ask, and sends nothing.
func TestLoginListDryRun(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	res := r.run(t, runOpts{terminal: true}, "login", "--no-browser", "--dry-run", "--json")
	if res.code != 0 || res.stdout != "[]\n" || !strings.Contains(res.stderr, "dry_run") {
		t.Errorf("%d %q %s", res.code, res.stdout, res.stderr)
	}
	res = r.run(t, runOpts{terminal: true}, "login", "--no-browser", "--dry-run")
	if !strings.Contains(res.stderr, "list the account's environments and ask which to save") {
		t.Errorf("outcome: %s", res.stderr)
	}
	if len(r.gw.Requests()) != 0 || len(r.srv.UserAgents()) != 0 {
		t.Error("a request was sent")
	}
}

// On full success cld login's default view is the sentence alone: stdout is empty, in a pipe
// and on a terminal alike. A partial result shows its table with OK and ERROR. The machine
// modes, --fields (all included) and -q print the records as before; --quiet prints nothing but
// the address.
func TestLoginDefaultView(t *testing.T) {
	t.Parallel()
	header := func(out string) string {
		return strings.Join(strings.Fields(style.Strip(strings.SplitN(out, "\n", 2)[0])), " ")
	}
	r := newSigninRig(t, false)
	r.srv.Clouds["staging"] = true
	login := func(tty bool, args ...string) result {
		t.Helper()
		rc, _ := r.rc(runOpts{open: signintest.Browser(), env: map[string]string{"CLOUDINARY_HOME": t.TempDir()}})
		rc.StdoutIsTerminal = tty
		return runWith(context.Background(), rc, append([]string{"login", "--no-browser"}, args...))
	}
	for _, tty := range []bool{false, true} {
		res := login(tty, "--cloud", "demo", "--cloud", "staging")
		if res.code != 0 || res.stdout != "" || !strings.Contains(res.stderr,
			"Signed in to account "+signintest.AccountID+" and saved 2 configurations: demo (now the default), staging. The tokens are in ") {
			t.Errorf("full success, terminal %v: %d %q %q", tty, res.code, res.stdout, res.stderr)
		}
	}
	res := login(false, "--cloud", "demo", "--cloud", "nope")
	if res.code != 11 || header(res.stdout) != "ID OK ERROR CLOUD_NAME ACCOUNT_ID ACTION DEFAULT STORE ACCESS_EXPIRES_AT" ||
		!strings.Contains(res.stdout, "FORBIDDEN") {
		t.Errorf("partial: %d %q", res.code, res.stdout)
	}
	if res = login(false, "--cloud", "demo", "--json"); !strings.HasPrefix(res.stdout, `[{"id":"demo","ok":true,"error":null`) {
		t.Errorf("--json: %q", res.stdout)
	}
	if res = login(false, "--cloud", "demo", "--fields", "all"); !strings.HasPrefix(header(res.stdout), "ID OK ERROR") {
		t.Errorf("--fields all: %q", res.stdout)
	}
	if res = login(false, "--cloud", "demo", "--fields", "id,store"); header(res.stdout) != "ID STORE" {
		t.Errorf("--fields: %q", res.stdout)
	}
	if res = login(false, "--cloud", "demo", "-q"); res.stdout != "demo\n" {
		t.Errorf("-q: %q", res.stdout)
	}
	res = login(false, "--cloud", "demo", "--quiet")
	if lines := strings.Split(strings.TrimRight(res.stderr, "\n"), "\n"); res.code != 0 || res.stdout != "" || len(lines) != 3 || strings.Contains(res.stderr, "Signed in") {
		t.Errorf("--quiet: %d %q %q", res.code, res.stdout, res.stderr)
	}
	res = r.run(t, runOpts{}, "login", "--cloud", "demo", "--cloud", "staging", "--no-browser", "--dry-run")
	if res.code != 0 || res.stdout != "" || !strings.Contains(res.stderr, "save 2 configurations: demo, staging, with the tokens in") {
		t.Errorf("dry run: %d %q %q", res.code, res.stdout, res.stderr)
	}
	if res = r.run(t, runOpts{}, "login", "--cloud", "demo", "--no-browser", "--dry-run", "--json"); !strings.Contains(res.stdout, `"action":"would save"`) {
		t.Errorf("dry run --json: %q", res.stdout)
	}
}

// cld logout's default view is its sentence too; --json keeps the records.
func TestLogoutDefaultView(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	r.login(t, "--cloud", "demo")
	res := r.run(t, runOpts{}, "logout", "--yes")
	if res.code != 0 || res.stdout != "" || !strings.Contains(res.stderr,
		"Ended the sign-in for account "+signintest.AccountID+" and removed 1 configuration: demo; the default was cleared.") {
		t.Errorf("logout: %d %q %q", res.code, res.stdout, res.stderr)
	}
	r.login(t, "--cloud", "demo")
	if res = r.run(t, runOpts{}, "logout", "--yes", "--json"); !strings.Contains(res.stdout, `"action":"signed out"`) {
		t.Errorf("logout --json: %q", res.stdout)
	}
}

// --fields all: the records for login (its text view only stands in for the table), the text
// for the commands whose text view is the data (the guide, a completion script).
func TestFieldsAllAndTextViews(t *testing.T) {
	t.Parallel()
	if res := runArgs([]string{"learn", "--fields", "all"}); res.code != 0 || !strings.HasPrefix(res.stdout, "cld (version") {
		t.Errorf("learn --fields all: %d %q", res.code, res.stdout[:min(60, len(res.stdout))])
	}
	if res := runArgs([]string{"completion", "bash", "--fields", "all"}); res.code != 0 || !strings.HasPrefix(res.stdout, "# bash completion") {
		t.Errorf("completion bash --fields all: %d %q", res.code, res.stdout[:min(60, len(res.stdout))])
	}
	r := newSigninRig(t, false)
	res := r.run(t, runOpts{open: signintest.Browser()}, "login", "--cloud", "demo", "--no-browser", "--fields", "all")
	if !strings.HasPrefix(strings.Join(strings.Fields(strings.SplitN(res.stdout, "\n", 2)[0]), " "), "ID OK ERROR") {
		t.Errorf("login --fields all: %q", res.stdout)
	}
}

// At a terminal, a typo in the cloud asked for after a failed listing is asked again, saying
// why; the approved sign-in is not revoked for it.
func TestLoginFallbackTypoAskedAgain(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	r.gw.Mode = "500"
	res := r.run(t, runOpts{open: signintest.Browser(), terminal: true, stdin: "dmeo\ndemo\n"}, "login", "--no-browser", "--json")
	if res.code != 0 || !strings.Contains(res.stdout, `"id":"demo"`) || !strings.Contains(res.stderr, `The cloud "dmeo" cannot be saved`) || len(r.srv.Revoked()) != 0 {
		t.Errorf("%d %s %s revoked %d", res.code, res.stdout, res.stderr, len(r.srv.Revoked()))
	}
	// --cloud . is refused like any other name that is not a cloud's.
	res = r.run(t, runOpts{}, "login", "--cloud", "..", "--no-browser", "--json")
	wantSignInError(t, res, "USAGE", 2, "not a cloud name")
}
