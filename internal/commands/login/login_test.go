package login

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain/keychaintest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/signin/signintest"
)

func loginRC(t *testing.T, srv *signintest.Server, home, stdin string) *runctx.Context {
	t.Helper()
	gw := signintest.NewGateway(t, srv)
	gw.Customers = []map[string]any{signintest.Customer("demo", "Demo", "active")}
	rc, _, _ := runctx.NewTest(stdin, map[string]string{
		"CLOUDINARY_HOME": home, "CLOUDINARY_OAUTH_CLIENT_ID": signintest.ClientID, "CLOUDINARY_OAUTH_HOST": srv.URL,
		"CLOUDINARY_OAUTH_REDIRECT_PORT": "0", "CLOUDINARY_UPLOAD_PREFIX": srv.URL, "CLOUDINARY_GATEWAY_HOST": gw.URL,
	})
	rc.HTTP = &http.Client{Transport: signintest.LoopbackOnly{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return rc
}

// person returns an Options whose browser is the test's person.
func person() *Options {
	o := &Options{Wait: 300, NoBrowser: true}
	browser := signintest.Browser()
	o.SetShown(func(u string) { go func() { _ = browser(u) }() })
	return o
}

// At a terminal with no --cloud: the browser is opened (here: the test's browser), the address
// is also shown in sentences, and the account's only environment is saved with no question.
func TestLoginAtATerminal(t *testing.T) {
	t.Parallel()
	srv := signintest.New(t)
	rc := loginRC(t, srv, t.TempDir(), "")
	stderr := rc.Stderr.(interface{ String() string })
	rc.StdinIsTerminal = true
	var mu sync.Mutex
	var opened, shown []string
	o := &Options{Wait: 300}
	o.SetShown(func(u string) { mu.Lock(); shown = append(shown, u); mu.Unlock() })
	browser := signintest.Browser()
	o.SetLaunch(func(u string) error {
		mu.Lock()
		opened = append(opened, u)
		mu.Unlock()
		go func() { _ = browser(u) }()
		return nil
	})
	res, err := o.Run(rc, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := "Opening your browser to sign in. If it does not open, go to:\n" + shown[0] + "\nWaiting up to 5 minutes for you to approve.\n"
	if len(opened) != 1 || len(shown) != 1 || opened[0] != shown[0] || !strings.HasPrefix(stderr.String(), want) {
		t.Errorf("opened %v shown %v stderr %q", opened, shown, stderr.String())
	}
	if strings.Contains(stderr.String(), "Which") {
		t.Errorf("asked with one environment: %q", stderr.String())
	}
	if len(res.Items) != 1 || res.Items[0].ID != "demo" || !res.Items[0].OK {
		t.Errorf("result %+v", res)
	}
}

// An interrupt while the approved code is being exchanged does not leave a grant nobody holds:
// the exchange finishes, and the grant is revoked because the run stopped before saving.
func TestLoginInterruptedDuringExchange(t *testing.T) {
	t.Parallel()
	srv := signintest.New(t)
	home := t.TempDir()
	rc := loginRC(t, srv, home, "")
	ctx, cancel := context.WithCancel(context.Background())
	rc.Ctx = ctx
	srv.OnToken = func(gt string) {
		if gt == "authorization_code" {
			cancel()
		}
	}
	o := person()
	o.Clouds = []string{"demo"}
	_, err := o.Run(rc, nil)
	var ce *clierr.Error
	if !errors.As(err, &ce) || ce.Code != clierr.Cancelled || !strings.Contains(ce.Message, "the new sign-in was revoked") {
		t.Fatalf("Run: %v", err)
	}
	if len(srv.Revoked()) != 1 || srv.Live(srv.Revoked()[0]) {
		t.Errorf("the new grant was not revoked: %d revoked", len(srv.Revoked()))
	}
	if _, err := os.Stat(filepath.Join(home, config.ProfilesFileName)); err == nil {
		t.Error("something was saved")
	}
}

// A repeat sign-in whose profile write fails leaves the earlier sign-in exactly as it was,
// stored and usable, and revokes the new grant. Also when the new one asked for another store.
func TestLoginAgainFailsKeepsEarlier(t *testing.T) {
	t.Parallel()
	for _, again := range [][]string{nil, {"file"}} {
		srv := signintest.New(t)
		home := t.TempDir()
		kc := keychaintest.New()
		mk := func() *runctx.Context {
			rc := loginRC(t, srv, home, "")
			rc.Keychain = keychain.Guard(kc, 0)
			rc.KeychainAvailable = func() bool { return true }
			return rc
		}
		o := person()
		o.Clouds = []string{"demo"}
		if _, err := o.Run(mk(), nil); err != nil {
			t.Fatal(err)
		}
		entry := mk().KeychainAccount(config.SignInEntry(signintest.AccountID))
		before, ok := kc.Secret(entry)
		if !ok {
			t.Fatal("no keychain entry after the first sign-in")
		}
		profiles, _ := os.ReadFile(filepath.Join(home, config.ProfilesFileName))
		var first config.TokenPair
		_ = json.Unmarshal([]byte(before), &first)

		o = person()
		o.Clouds = []string{"demo"}
		if again != nil {
			o.Store, o.StoreSet = again[0], true
		}
		o.storeHook = func(s *config.Store) {
			s.SetRename(func(from, to string) error {
				if filepath.Base(to) == config.ProfilesFileName {
					return errors.New("disk full")
				}
				return os.Rename(from, to)
			})
		}
		if _, err := o.Run(mk(), nil); err == nil {
			t.Fatal("the failing sign-in succeeded")
		}
		after, _ := kc.Secret(entry)
		now, _ := os.ReadFile(filepath.Join(home, config.ProfilesFileName))
		if after != before || string(now) != string(profiles) {
			t.Errorf("store %v: the earlier sign-in changed", again)
		}
		if tk, err := config.LoadTokens(filepath.Join(home, config.TokensFileName)); err == nil {
			if _, ok := tk.Get(signintest.AccountID); ok {
				t.Errorf("store %v: the new tokens remain in the tokens file", again)
			}
		}
		if !srv.Live(first.Refresh) {
			t.Errorf("store %v: the earlier refresh token was spent or revoked", again)
		}
		rv := srv.Revoked()
		if len(rv) != 1 || rv[0] == first.Refresh {
			t.Errorf("store %v: the new grant was not revoked (%d revoked)", again, len(rv))
		}
	}
}

// A logout whose profile write fails leaves the sign-in usable: its tokens are still stored and
// nothing was revoked. A logout that succeeds removes the account's lock file and, for a sign-in
// whose tokens fell back to the file, the stale keychain entry.
func TestLogoutWriteFailsKeepsSignIn(t *testing.T) {
	t.Parallel()
	srv := signintest.New(t)
	home := t.TempDir()
	kc := keychaintest.New()
	mk := func() *runctx.Context {
		rc := loginRC(t, srv, home, "")
		rc.Keychain = keychain.Guard(kc, 0)
		rc.KeychainAvailable = func() bool { return true }
		rc.Options.Yes = true
		return rc
	}
	o := person()
	o.Clouds = []string{"demo"}
	if _, err := o.Run(mk(), nil); err != nil {
		t.Fatal(err)
	}
	entry := mk().KeychainAccount(config.SignInEntry(signintest.AccountID))
	before, _ := kc.Secret(entry)
	lo := &LogoutOptions{storeHook: func(s *config.Store) {
		s.SetRename(func(from, to string) error {
			if filepath.Base(to) == config.ProfilesFileName {
				return errors.New("disk full")
			}
			return os.Rename(from, to)
		})
	}}
	if _, err := lo.Run(mk(), nil); err == nil {
		t.Fatal("the failing logout succeeded")
	}
	if after, ok := kc.Secret(entry); !ok || after != before || len(srv.Revoked()) != 0 {
		t.Errorf("the sign-in was changed: entry kept %v, revoked %d", ok, len(srv.Revoked()))
	}
	// A stale keychain entry beside a file store, as a refresh that fell back leaves one.
	p, _ := config.LoadProfiles(filepath.Join(home, config.ProfilesFileName))
	si, _ := p.SignIn(signintest.AccountID)
	pair := config.TokenPair{}
	_ = json.Unmarshal([]byte(before), &pair)
	tk, _ := json.Marshal(map[string]any{"version": 1, "tokens": map[string]any{signintest.AccountID: pair}})
	if err := os.WriteFile(filepath.Join(home, config.TokensFileName), tk, 0o600); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(home, config.ProfilesFileName))
	b = []byte(strings.Replace(string(b), `"store": "`+si.Store+`"`, `"store": "file"`, 1))
	if err := os.WriteFile(filepath.Join(home, config.ProfilesFileName), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := (&LogoutOptions{}).Run(mk(), nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := kc.Secret(entry); ok {
		t.Error("the stale keychain entry remains")
	}
	if _, err := os.Stat(filepath.Join(home, "cld-signin-"+signintest.AccountID+".lock")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the sign-in lock file remains: %v", err)
	}
	if len(srv.Revoked()) != 1 {
		t.Errorf("revoked %d", len(srv.Revoked()))
	}
}

// SignIn with a prepare hook (cld init's use): the hook gets the clouds that passed their
// checks, in order; a renamed one is saved under its new name, and the one it names is made the
// default even though the first-save rule would have picked the first.
func TestSignInPrepareHook(t *testing.T) {
	t.Parallel()
	srv := signintest.New(t)
	srv.Clouds["staging"] = true
	home := t.TempDir()
	rc := loginRC(t, srv, home, "")
	o := person()
	o.Clouds = []string{"demo", "staging"}
	var got []Target
	o.SetPrepare(func(_ *runctx.Context, good []Target) ([]Target, string, error) {
		got = append([]Target(nil), good...)
		good[1].Name = "stage"
		return good, "stage", nil
	})
	out, err := o.SignIn(rc)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != (Target{Name: "demo", Cloud: "demo"}) || got[1] != (Target{Name: "staging", Cloud: "staging"}) {
		t.Errorf("the hook got %+v", got)
	}
	if len(out.Saved) != 2 || out.Saved[0].Default != DefaultNo || out.Saved[1] != (SavedConfig{Name: "stage", Cloud: "staging", Action: ActionSaved, Default: DefaultMade}) {
		t.Errorf("saved %+v", out.Saved)
	}
	if len(out.Items) != 2 || out.Items[1].Name != "stage" || out.Account != signintest.AccountID {
		t.Errorf("items %+v", out.Items)
	}
	p, err := config.LoadProfiles(filepath.Join(home, config.ProfilesFileName))
	if err != nil || p.Default() != "stage" {
		t.Errorf("default %q, %v", p.Default(), err)
	}
}

// A prepare hook that fails ends the sign-in: the grant is revoked and nothing is saved.
func TestSignInPrepareHookFails(t *testing.T) {
	t.Parallel()
	srv := signintest.New(t)
	home := t.TempDir()
	rc := loginRC(t, srv, home, "")
	o := person()
	o.Clouds = []string{"demo"}
	o.SetPrepare(func(*runctx.Context, []Target) ([]Target, string, error) {
		return nil, "", clierr.New(clierr.Usage, "no")
	})
	if _, err := o.SignIn(rc); err == nil {
		t.Fatal("the sign-in succeeded")
	}
	if len(srv.Revoked()) != 1 {
		t.Errorf("revoked %d", len(srv.Revoked()))
	}
	if _, err := os.Stat(filepath.Join(home, config.ProfilesFileName)); err == nil {
		t.Error("something was saved")
	}
}
