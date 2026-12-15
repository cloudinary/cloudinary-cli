package signin_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain/keychaintest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/signin"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/signin/signintest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// setFails is a keychain whose writes fail and whose reads work.
type setFails struct{ keychain.Store }

func (s setFails) Set(context.Context, string, string) error { return keychain.ErrFailed }

// countingDoer counts the requests it sends.
type countingDoer struct{ n atomic.Int32 }

func (c *countingDoer) Do(r *http.Request) (*http.Response, error) {
	c.n.Add(1)
	return sealed.Do(r)
}

// rig is a config home with one stored sign-in of the stand-in's account, and a Source for it.
type rig struct {
	srv      *signintest.Server
	store    *config.Store
	kc       keychain.Store
	doer     *countingDoer
	mu       sync.Mutex
	warnings []string
}

func newRig(t *testing.T, where, issuer string, kc keychain.Store, access, refresh string) *rig {
	return newRigAt(t, where, issuer, kc, access, refresh, "")
}

// newRigAt is newRig with the record's obtained_at.
func newRigAt(t *testing.T, where, issuer string, kc keychain.Store, access, refresh, obtained string) *rig {
	t.Helper()
	srv := signintest.New(t)
	home := t.TempDir()
	r := &rig{srv: srv, store: config.NewStore(func(k string) string {
		if k == "CLOUDINARY_HOME" {
			return home
		}
		return ""
	}, ""), kc: kc, doer: &countingDoer{}}
	if issuer == "" {
		issuer = srv.URL
	}
	if access == "" {
		access, refresh = srv.IssueExpired()
	}
	doc, _ := json.Marshal(map[string]any{"version": 1, "default": "demo", "profiles": map[string]any{},
		"signins":         map[string]any{signintest.AccountID: map[string]string{"client_id": signintest.ClientID, "issuer": issuer, "store": where, "obtained_at": obtained}},
		"signin_profiles": map[string]any{"demo": map[string]string{"cloud_name": "demo", "account_id": signintest.AccountID}}})
	if err := os.WriteFile(filepath.Join(home, config.ProfilesFileName), doc, 0o600); err != nil {
		t.Fatal(err)
	}
	pair := config.TokenPair{Access: access, Refresh: refresh}
	if where == config.SignInStoreFile {
		tk, _ := json.Marshal(map[string]any{"version": 1, "tokens": map[string]any{signintest.AccountID: pair}})
		if err := os.WriteFile(filepath.Join(home, config.TokensFileName), tk, 0o600); err != nil {
			t.Fatal(err)
		}
	} else {
		v, _ := signin.KeychainValue(pair)
		if err := kc.Set(context.Background(), config.SignInEntry(signintest.AccountID), v); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func (r *rig) source() *signin.Source {
	return &signin.Source{
		Account: signintest.AccountID, Cloud: "demo", Store: r.store,
		Tokens: func(name string) signin.TokenStore {
			if name == config.SignInStoreFile {
				return signin.FileTokens{Path: r.store.TokensPath()}
			}
			return signin.KeychainTokens{Keychain: func() keychain.Store { return r.kc }}
		},
		NewClient: func(si config.SignIn) *signin.Client {
			return &signin.Client{Issuer: si.Issuer, ClientID: si.ClientID, UserAgent: "CloudinaryCLI/test", HTTP: r.doer}
		},
		Warn: func(w string) { r.mu.Lock(); r.warnings = append(r.warnings, w); r.mu.Unlock() },
	}
}

func (r *rig) stored(t *testing.T) (config.TokenPair, string) {
	t.Helper()
	p, err := r.store.ReadProfiles()
	if err != nil {
		t.Fatal(err)
	}
	si, _ := p.SignIn(signintest.AccountID)
	if si.Store == config.SignInStoreFile {
		tk, err := config.LoadTokens(r.store.TokensPath())
		if err != nil {
			t.Fatal(err)
		}
		pair, _ := tk.Get(signintest.AccountID)
		return pair, si.Store
	}
	v, _ := r.kc.Get(context.Background(), config.SignInEntry(signintest.AccountID))
	var pair config.TokenPair
	_ = json.Unmarshal([]byte(v), &pair)
	return pair, si.Store
}

// An interrupt that comes once the refresh request is sent does not lose the rotated tokens:
// the request and the save finish, then the run stops; the next run uses what was stored.
func TestRefreshInterruptedKeepsTokens(t *testing.T) {
	t.Parallel()
	for _, where := range []string{config.SignInStoreFile, config.SignInStoreKeychain} {
		t.Run(where, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, where, "", keychain.Guard(keychaintest.New(), 0), "", "")
			_, old := func() (string, string) { p, _ := r.stored(t); return p.Access, p.Refresh }()
			ctx, cancel := context.WithCancel(context.Background())
			r.srv.OnToken = func(string) { cancel() } // Ctrl-C as the request reaches the server
			_, err := r.source().Token(ctx)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("Token: %v, want the cancellation", err)
			}
			pair, _ := r.stored(t)
			if pair.Refresh == old || !r.srv.Live(pair.Refresh) || r.srv.Refreshes() != 1 {
				t.Fatalf("rotated tokens not stored: live %v, refreshes %d", r.srv.Live(pair.Refresh), r.srv.Refreshes())
			}
			r.srv.OnToken = nil
			tok, err := r.source().Token(context.Background())
			if err != nil || tok != pair.Access || r.srv.Refreshes() != 1 {
				t.Errorf("next run: %v, refreshes %d", err, r.srv.Refreshes())
			}
		})
	}
}

// An interrupt before the request is sent sends nothing and spends nothing.
func TestRefreshCancelledBeforeSending(t *testing.T) {
	t.Parallel()
	r := newRig(t, config.SignInStoreFile, "", nil, "", "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.source().Token(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Token: %v", err)
	}
	if r.doer.n.Load() != 0 {
		t.Error("a request was sent")
	}
}

// A keychain that will not take the new pair (a refusal here; a run whose keychain timed out
// refuses the same way) does not lose it: it goes to the tokens file, the record follows, and
// a warning says so.
func TestRefreshKeychainSaveFailsFallsBackToFile(t *testing.T) {
	t.Parallel()
	kc := keychain.Guard(keychaintest.New(), 0)
	r := newRig(t, config.SignInStoreKeychain, "", kc, "", "")
	r.kc = setFails{kc}
	if _, err := r.source().Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	pair, where := r.stored(t)
	if where != config.SignInStoreFile || !r.srv.Live(pair.Refresh) {
		t.Fatalf("store %q, live %v", where, r.srv.Live(pair.Refresh))
	}
	if len(r.warnings) != 1 || !strings.Contains(r.warnings[0], "The keychain could not be used (it refused or failed), so the sign-in's new tokens were saved in") {
		t.Errorf("warnings %q", r.warnings)
	}
}

// A stored issuer cld does not sign in with is never sent a token: the sign-in is unusable,
// with a fix naming cld login.
func TestRefreshRefusesStoredIssuer(t *testing.T) {
	t.Parallel()
	for _, issuer := range []string{"http://evil.example", "https://evil.example", "https://res.cloudinary.com"} {
		r := newRig(t, config.SignInStoreFile, issuer, nil, "", "")
		_, err := r.source().Token(context.Background())
		var ce *clierr.Error
		if !errors.As(err, &ce) || ce.Code != clierr.AuthMissing || !strings.Contains(ce.Fix, "cld login") {
			t.Errorf("%s: %v", issuer, err)
		}
		if r.doer.n.Load() != 0 {
			t.Errorf("%s: %d requests sent", issuer, r.doer.n.Load())
		}
	}
	// The client refuses too, whatever its caller checked.
	c := &signin.Client{Issuer: "http://evil.example", ClientID: "x", UserAgent: "u", HTTP: &countingDoer{}}
	if _, err := c.Refresh(context.Background(), "refresh-token-000"); err == nil || c.HTTP.(*countingDoer).n.Load() != 0 {
		t.Errorf("client sent to a disallowed issuer: %v", err)
	}
	if err := c.Revoke(context.Background(), "refresh-token-000"); err == nil || c.HTTP.(*countingDoer).n.Load() != 0 {
		t.Errorf("client revoked at a disallowed issuer: %v", err)
	}
}

// The fresh-token rule uses only this machine's clock: when this run obtained the token, else
// the obtained_at stored by the run that did. The token's iat (the server's clock) is ignored.
func TestRefreshFreshRuleUsesLocalClock(t *testing.T) {
	t.Parallel()
	now := time.Now()
	stamp := func(t time.Time) string { return t.UTC().Format(time.RFC3339) }
	cases := []struct {
		name      string
		iatAgo    time.Duration // how long ago the server says it issued the token
		obtained  string        // the stored obtained_at
		refreshes bool
	}{
		{"obtained moments ago here", 10 * time.Minute, stamp(now.Add(-5 * time.Second)), false},            // server clock behind
		{"obtained long ago here, iat says now", -5 * time.Minute, stamp(now.Add(-10 * time.Minute)), true}, // server clock ahead
		{"obtained in the future: skew", 0, stamp(now.Add(5 * time.Minute)), true},
		{"unknown", 0, "", true},
	}
	for _, c := range cases {
		srv := signintest.New(t)
		srv.IssuedAgo = c.iatAgo
		access, refresh := srv.Issue()
		r := newRigAt(t, config.SignInStoreFile, "", nil, access, refresh, c.obtained)
		src := r.source()
		tok, err := src.Token(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		_, err = src.Refresh(context.Background(), tok)
		if fresh := errors.Is(err, transport.ErrTokenFresh); fresh == c.refreshes {
			t.Errorf("%s: refresh allowed %v, want %v (%v)", c.name, !fresh, c.refreshes, err)
		}
	}
	// A token this run obtained moments ago is fresh, whatever its iat.
	r := newRig(t, config.SignInStoreFile, "", nil, "", "")
	r.srv.IssuedAgo = time.Hour
	src := r.source()
	tok, err := src.Token(context.Background()) // refreshes the expired one
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.Refresh(context.Background(), tok); !errors.Is(err, transport.ErrTokenFresh) || src.Refreshes() != 1 {
		t.Errorf("just obtained: %v, refreshes %d", err, src.Refreshes())
	}
}

// A token issued moments ago that is refused is the API refusing a sign-in: no refresh.
func TestRefreshNotForAFreshToken(t *testing.T) {
	t.Parallel()
	srv := signintest.New(t)
	access, refresh := srv.Issue()
	r := newRigAt(t, config.SignInStoreFile, "", nil, access, refresh, time.Now().UTC().Format(time.RFC3339))
	src := r.source()
	tok, err := src.Token(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.Refresh(context.Background(), tok); !errors.Is(err, transport.ErrTokenFresh) {
		t.Errorf("Refresh of a fresh token: %v", err)
	}
	if r.doer.n.Load() != 0 || src.Refreshes() != 0 {
		t.Error("a fresh token was refreshed")
	}
}

// RefreshNow (cld config -r): a fresh token is kept unless forced; an expired one, or a fresh
// one with force, is refreshed once and stored; the new expiry is returned.
func TestRefreshNow(t *testing.T) {
	t.Parallel()
	for _, where := range []string{config.SignInStoreFile, config.SignInStoreKeychain} {
		t.Run(where, func(t *testing.T) {
			t.Parallel()
			// Fresh: kept without force, refreshed with it.
			issuer := newRig(t, where, "", keychain.Guard(keychaintest.New(), 0), "", "").srv
			access, refresh := issuer.Issue()
			r := newRig(t, where, issuer.URL, keychain.Guard(keychaintest.New(), 0), access, refresh)
			exp, what, err := r.source().RefreshNow(context.Background(), false)
			if err != nil || what != signin.RefreshKept || exp.IsZero() || issuer.Refreshes() != 0 {
				t.Fatalf("fresh, no force: %v %q %v, %d refreshes", exp, what, err, issuer.Refreshes())
			}
			exp2, what, err := r.source().RefreshNow(context.Background(), true)
			if err != nil || what != signin.RefreshMade || exp2.IsZero() || issuer.Refreshes() != 1 {
				t.Fatalf("fresh, force: %v %q %v, %d refreshes", exp2, what, err, issuer.Refreshes())
			}
			pair, _ := r.stored(t)
			if pair.Refresh == refresh || pair.Access == access {
				t.Error("forced refresh did not store new tokens")
			}
			// Expired: refreshed without force.
			e := newRig(t, where, "", keychain.Guard(keychaintest.New(), 0), "", "")
			_, what, err = e.source().RefreshNow(context.Background(), false)
			if err != nil || what != signin.RefreshMade || e.srv.Refreshes() != 1 {
				t.Fatalf("expired: %q %v, %d refreshes", what, err, e.srv.Refreshes())
			}
		})
	}
}
