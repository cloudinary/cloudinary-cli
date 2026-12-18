package cli

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/initcmd"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/signin/signintest"
)

// cld init's browser sign-in through cli.Execute, against the stand-in
// authorization server, gateway and API of signintest (the login test rig): the person at the
// terminal answers the question on stdin and opens the address shown on stderr. No real
// browser, no live sign-in, no real keychain.

// initRecordOf decodes a --json run's one record.
func initRecordOf(t *testing.T, res result) map[string]any {
	t.Helper()
	var obj map[string]any
	if err := json.Unmarshal([]byte(res.stdout), &obj); err != nil {
		t.Fatalf("stdout is not one JSON object: %v\nstdout %q\nstderr %q", err, res.stdout, res.stderr)
	}
	return obj
}

// The answer account at a terminal: cld login's address lines, the account's only environment
// saved with no further question and made the default; the record of the contract; no token on
// a stream; cld whoami then uses it with no --profile.
func TestInitSignIn(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, true)
	res := r.run(t, runOpts{open: signintest.Browser(), terminal: true, stdin: "account\n"}, "init", "--json")
	if res.code != 0 {
		t.Fatalf("exit %d\n%s", res.code, res.stderr)
	}
	for _, want := range []string{initcmd.Question + " [account/paste/claimable/nothing] ", `{"event":"login.url","url":"http://127.0.0.1:`, `"wait_seconds":300}`} {
		if !strings.Contains(res.stderr, want) {
			t.Errorf("stderr lacks %q:\n%s", want, res.stderr)
		}
	}
	if strings.Contains(res.stderr, initcmd.DefaultQuestion) {
		t.Error("asked for the default with one environment")
	}
	obj := initRecordOf(t, res)
	want := map[string]any{"name": "demo", "cloud_name": "demo", "action": "signed in", "store": "keychain", "default": "made",
		"source": config.DefaultSource("demo"), "claim_url": "", "expires_at": "", "env_file": ""}
	for k, v := range want {
		if obj[k] != v {
			t.Errorf("%s = %v, want %v", k, obj[k], v)
		}
	}
	if ips, ok := obj["delivery_ips"].([]any); !ok || len(ips) != 0 {
		t.Errorf("delivery_ips %v", obj["delivery_ips"])
	}
	if p := r.profiles(t); p.Default() != "demo" {
		t.Errorf("default %q", p.Default())
	}
	// Without --json: cld login's three lines for a person, and the outcome sentence.
	text := newSigninRig(t, false)
	res = text.run(t, runOpts{open: signintest.Browser(), terminal: true, stdin: "account\n"}, "init")
	for _, want := range []string{"Opening your browser to sign in. If it does not open, go to:\nhttp://127.0.0.1:",
		"Waiting up to 5 minutes for you to approve.", "Signed in to account " + signintest.AccountID + " and saved 1 configuration: demo (now the default). The tokens are in plain text in " +
			filepath.Join(text.home, config.TokensFileName) + ", readable only by you."} {
		if res.code != 0 || !strings.Contains(res.stderr, want) {
			t.Errorf("text: exit %d, stderr lacks %q:\n%s", res.code, want, res.stderr)
		}
	}
	who := r.run(t, runOpts{}, "whoami", "--json")
	if who.code != 0 || !strings.Contains(who.stdout, `"cloud_name":"demo"`) {
		t.Errorf("whoami: %d %s %s", who.code, who.stdout, who.stderr)
	}
}

// Several environments picked: the person is asked which becomes the default; all are saved;
// the record is the default one, under --name; the tokens go to the file with --store file.
func TestInitSignInSeveral(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	threeCustomers(r)
	res := r.run(t, runOpts{open: signintest.Browser(), terminal: true, stdin: "a\n1 2\nstaging\n"},
		"init", "--name", "stage", "--store", "file", "--json")
	if res.code != 0 {
		t.Fatalf("exit %d\n%s", res.code, res.stderr)
	}
	if !strings.Contains(res.stderr, initcmd.DefaultQuestion+" [demo/staging] ") {
		t.Errorf("no default question:\n%s", res.stderr)
	}
	obj := initRecordOf(t, res)
	if obj["name"] != "stage" || obj["cloud_name"] != "staging" || obj["default"] != "made" || obj["store"] != "file" {
		t.Errorf("record %v", obj)
	}
	p := r.profiles(t)
	if p.Default() != "stage" || strings.Join(p.SignInProfilesOf(signintest.AccountID), ",") != "demo,stage" {
		t.Errorf("default %q, saved %v", p.Default(), p.SignInProfilesOf(signintest.AccountID))
	}
	if _, err := os.Stat(filepath.Join(r.home, config.TokensFileName)); err != nil {
		t.Errorf("no tokens file: %v", err)
	}
}

// A sign-in that fails keeps cld login's code, saves nothing, and its fix names paste and
// --claimable: denied, the port in use, the default question unanswered.
func TestInitSignInFails(t *testing.T) {
	t.Parallel()
	denied := newSigninRig(t, true)
	denied.srv.DenyAuth = true
	res := denied.run(t, runOpts{open: signintest.Browser(), terminal: true, stdin: "account\n"}, "init", "--json")
	_, fix := wantSignInError(t, res, "AUTH_INVALID", 3)
	if fix != initcmd.SignInFix {
		t.Errorf("fix %q", fix)
	}
	denied.nothingSaved(t)

	busy := newSigninRig(t, false)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	port := fmt.Sprint(ln.Addr().(*net.TCPAddr).Port)
	res = busy.run(t, runOpts{terminal: true, stdin: "account\n", env: map[string]string{"CLOUDINARY_OAUTH_REDIRECT_PORT": port}}, "init", "--json")
	wantSignInError(t, res, "CONFLICT", 5, port, "the answer paste", "cld init --claimable")
	busy.nothingSaved(t)

	unanswered := newSigninRig(t, false)
	threeCustomers(unanswered)
	res = unanswered.run(t, runOpts{open: signintest.Browser(), terminal: true, stdin: "account\n1 2\n\n"}, "init", "--json")
	wantSignInError(t, res, "USAGE", 2, "the answer paste", "cld init --claimable")
	unanswered.nothingSaved(t)
	if len(unanswered.srv.Revoked()) != 1 {
		t.Errorf("revoked %d", len(unanswered.srv.Revoked()))
	}
}

// Nothing picked: exit 0, action empty, nothing saved, the sign-in revoked.
func TestInitSignInNothingPicked(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	threeCustomers(r)
	res := r.run(t, runOpts{open: signintest.Browser(), terminal: true, stdin: "account\n\n"}, "init", "--json")
	if res.code != 0 || initRecordOf(t, res)["action"] != "" {
		t.Fatalf("exit %d %s\n%s", res.code, res.stdout, res.stderr)
	}
	r.nothingSaved(t)
	if len(r.srv.Revoked()) != 1 {
		t.Errorf("revoked %d", len(r.srv.Revoked()))
	}
}

// With --env-file sign-in is not offered: the question has paste, claimable and nothing, and
// the answer account is not one of them.
func TestInitSignInEnvFile(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	env := filepath.Join(t.TempDir(), ".env")
	res := r.run(t, runOpts{open: signintest.Browser(), terminal: true, stdin: "account\n"}, "init", "--env-file", env, "--json")
	wantSignInError(t, res, "USAGE", 2)
	if !strings.Contains(res.stderr, initcmd.QuestionEnvFile+" [paste/claimable/nothing] ") || strings.Contains(res.stderr, "/oauth2/auth?") {
		t.Errorf("stderr:\n%s", res.stderr)
	}
	r.nothingSaved(t)
}

// Agents and CI: no question, no sign-in address, nothing sent to the authorization server; a
// dry run at a terminal names the three ways and opens nothing.
func TestInitSignInNotForAgents(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		o    runOpts
		args []string
	}{
		{"off a terminal", runOpts{open: signintest.Browser()}, []string{"--json"}},
		{"--no-input", runOpts{open: signintest.Browser(), terminal: true}, []string{"--no-input", "--json"}},
		{"CI=true", runOpts{open: signintest.Browser(), terminal: true, env: map[string]string{"CI": "true"}}, []string{"--json"}},
		{"--dry-run", runOpts{open: signintest.Browser(), terminal: true, stdin: "account\n"}, []string{"--dry-run"}},
	} {
		r := newSigninRig(t, false)
		// The provisioning request goes to the stand-in too, which does not know it: the run may
		// fail there, but it must never have asked or signed in.
		res := r.run(t, c.o, append([]string{"init"}, c.args...)...)
		if strings.Contains(res.stderr, initcmd.Question) || strings.Contains(res.stderr, "login.url") || strings.Contains(res.stderr, "/oauth2/auth?") {
			t.Errorf("%s: asked or signed in:\n%s", c.name, res.stderr)
		}
		if n := len(r.srv.UserAgents()); n != 0 {
			t.Errorf("%s: %d token requests", c.name, n)
		}
		if c.name == "--dry-run" {
			if res.code != 0 || !strings.Contains(res.stderr, "Would ask whether to sign in with a browser, paste an account's CLOUDINARY_URL or create a claimable cloud") {
				t.Errorf("dry run: %d\n%s", res.code, res.stderr)
			}
			r.nothingSaved(t)
		}
	}
}
