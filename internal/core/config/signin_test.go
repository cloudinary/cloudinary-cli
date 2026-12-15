package config

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private/privatetest"
)

// A file with no sign-ins keeps its bytes through a rewrite: the new members appear only when
// there is a sign-in.
func TestProfilesWithoutSignInsUnchanged(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	ctx := context.Background()
	if err := s.UpdateProfiles(ctx, func(p *Profiles) (bool, error) {
		return true, p.SetProfile("prod", Profile{Address: keyURL("prod")})
	}); err != nil {
		t.Fatal(err)
	}
	data := readFile(t, s.ProfilesPath())
	if bytes.Contains(data, []byte("signin")) {
		t.Errorf("sign-in members written: %s", data)
	}
}

func signInFile(t *testing.T, s *Store, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, s.ProfilesPath(), []byte(body), 0o600)
}

const signInDoc = `{"version": 1, "default": "demo", "profiles": {"prod": {"address": "cloudinary://` + testKey + `@prod", "store": "keychain"}},
 "signins": {"acct-1": {"client_id": "cid", "issuer": "https://oauth.cloudinary.com", "store": "file", "expires_at": "2026-11-27T10:00:00Z", "future": 1}},
 "signin_profiles": {"demo": {"cloud_name": "demo", "account_id": "acct-1"}, "two": {"cloud_name": "two", "account_id": "acct-1", "later": "x"}},
 "unknown": true}`

// Round trip: the sign-ins are read, the default may name a signed-in configuration, unknown
// members are kept, and Names lists both kinds.
func TestProfilesSignIns(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	signInFile(t, s, signInDoc)
	p, err := s.ReadProfiles()
	if err != nil {
		t.Fatal(err)
	}
	if p.Default() != "demo" || strings.Join(p.Names(), ",") != "demo,prod,two" || strings.Join(p.KeychainNames(), ",") != "prod" {
		t.Errorf("default %q names %v keychain %v", p.Default(), p.Names(), p.KeychainNames())
	}
	si, ok := p.SignIn("acct-1")
	if !ok || si.ClientID != "cid" || si.Store != "file" || si.ExpiresAt == "" {
		t.Errorf("sign-in %+v", si)
	}
	if got := p.SignInProfilesOf("acct-1"); strings.Join(got, ",") != "demo,two" {
		t.Errorf("profiles of acct-1: %v", got)
	}
	err = s.UpdateProfiles(context.Background(), func(p *Profiles) (bool, error) {
		si, _ := p.SignIn("acct-1")
		si.ExpiresAt = "2026-11-27T11:00:00Z"
		return true, p.SetSignIn(si)
	})
	if err != nil {
		t.Fatal(err)
	}
	data := readFile(t, s.ProfilesPath())
	for _, want := range []string{`"future": 1`, `"later": "x"`, `"unknown": true`, `"expires_at": "2026-11-27T11:00:00Z"`} {
		if !bytes.Contains(data, []byte(want)) {
			t.Errorf("rewrite lost %s:\n%s", want, data)
		}
	}
	// Removing the sign-in removes its configurations and the default naming one.
	p, _ = s.ReadProfiles()
	if got := p.RemoveSignIn("acct-1"); strings.Join(got, ",") != "demo,two" || p.Default() != "" || len(p.SignInAccounts()) != 0 {
		t.Errorf("RemoveSignIn: %v, default %q", got, p.Default())
	}
	// A name is either kind, never both.
	p, _ = s.ReadProfiles()
	var ce *clierr.Error
	if err := p.SetProfile("demo", Profile{Address: keyURL("demo")}); !errors.As(err, &ce) || ce.Code != clierr.Conflict {
		t.Errorf("SetProfile over a sign-in: %v", err)
	}
	if err := p.SetSignInProfile("prod", SignInProfile{CloudName: "prod", AccountID: "acct-1"}); !errors.As(err, &ce) || ce.Code != clierr.Conflict {
		t.Errorf("SetSignInProfile over a key: %v", err)
	}
}

// A record with a token, an unknown store, a name in both kinds or a bad account is IO.
func TestProfilesSignInsMalformed(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		`{"version": 1, "signins": {"acct-1": {"client_id": "c", "issuer": "i", "store": "file", "refresh_token": "x"}}}`,
		`{"version": 1, "signins": {"acct-1": {"client_id": "c", "issuer": "i", "store": "elsewhere"}}}`,
		`{"version": 1, "signins": {"acct 1": {"client_id": "c", "issuer": "i", "store": "file"}}}`,
		`{"version": 1, "signins": {"acct-1": {"issuer": "i", "store": "file"}}}`,
		`{"version": 1, "profiles": {"a": {"address": "cloudinary://` + testKey + `@a", "store": "keychain"}}, "signin_profiles": {"a": {"cloud_name": "a", "account_id": "x"}}}`,
		`{"version": 1, "signin_profiles": {"a": {"cloud_name": "a", "account_id": "x", "access_token": "t"}}}`,
		`{"version": 1, "signin_profiles": {"a": {"account_id": "x"}}}`,
		`{"version": 1, "signins": []}`,
	} {
		s := testStore(t)
		signInFile(t, s, body)
		_, err := s.ReadProfiles()
		var ce *clierr.Error
		if !errors.As(err, &ce) || ce.Code != clierr.IO {
			t.Errorf("%s: %v", body, err)
		}
	}
}

// Resolve gives a signed-in configuration's credentials: the cloud, the account, no key or
// secret, the API host from the configuration or CLOUDINARY_UPLOAD_PREFIX; one whose sign-in
// has ended is AUTH_MISSING.
func TestResolveSignIn(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "home")
	s := NewStore(env(map[string]string{"CLOUDINARY_HOME": dir}), "")
	signInFile(t, s, signInDoc)
	c, err := Resolve(Inputs{Getenv: env(map[string]string{"CLOUDINARY_HOME": dir})})
	if err != nil || c.CloudName != "demo" || c.SignIn != "acct-1" || c.APIKey != "" || c.APISecret != "" || c.APIHost != DefaultAPIHost || c.Source != DefaultSource("demo") {
		t.Errorf("default: %+v %v", c, err)
	}
	c, err = Resolve(Inputs{Profile: "two", Getenv: env(map[string]string{"CLOUDINARY_HOME": dir, "CLOUDINARY_UPLOAD_PREFIX": "http://127.0.0.1:1"})})
	if err != nil || c.CloudName != "two" || c.APIHost != "http://127.0.0.1:1" {
		t.Errorf("--profile two: %+v %v", c, err)
	}
	signInFile(t, s, `{"version": 1, "signin_profiles": {"gone": {"cloud_name": "gone", "account_id": "acct-9"}}}`)
	_, err = Resolve(Inputs{Profile: "gone", Getenv: env(map[string]string{"CLOUDINARY_HOME": dir})})
	var ce *clierr.Error
	if !errors.As(err, &ce) || ce.Code != clierr.AuthMissing || !strings.Contains(ce.Fix, "cld login --cloud gone") {
		t.Errorf("ended: %v", err)
	}
	if err := NeedsSecret(Credentials{SignIn: "acct-1", Source: ProfileSource("two")}, "Signing a URL", "drop --sign"); !errors.As(err, &ce) || !strings.Contains(ce.Message, "sign-in") {
		t.Errorf("NeedsSecret: %v", err)
	}
}

func TestValidNewNameSignInSuffix(t *testing.T) {
	t.Parallel()
	if err := ValidNewName("acct-1" + SignInSuffix); err == nil {
		t.Error("a name ending in :signin was accepted")
	}
	if !ValidAccountID("acct-1") || ValidAccountID("") || ValidAccountID("a/b") {
		t.Error("ValidAccountID")
	}
}

// The tokens file: written only under the lock, mode 0600, removed when it holds none.
func TestTokensFile(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	ctx := context.Background()
	err := s.Locked(ctx, func(l *Locked) error {
		tk, err := l.ReadTokens()
		if err != nil {
			return err
		}
		tk.Set("acct-1", TokenPair{Access: "a-token-0000", Refresh: "r-token-0000"})
		return l.WriteTokens(tk)
	})
	if err != nil {
		t.Fatal(err)
	}
	privatetest.File(t, s.TokensPath())
	tk, err := LoadTokens(s.TokensPath())
	if pair, ok := tk.Get("acct-1"); err != nil || !ok || pair.Refresh != "r-token-0000" {
		t.Errorf("read back: %+v %v", pair, err)
	}
	err = s.Locked(ctx, func(l *Locked) error {
		tk, _ := l.ReadTokens()
		tk.Delete("acct-1")
		return l.WriteTokens(tk)
	})
	if _, serr := os.Stat(s.TokensPath()); err != nil || !errors.Is(serr, os.ErrNotExist) {
		t.Errorf("empty tokens file kept: %v %v", err, serr)
	}
	writeFile(t, s.TokensPath(), []byte(`{"version": 2}`), 0o600)
	if _, err := LoadTokens(s.TokensPath()); err == nil {
		t.Error("another version read")
	}
}
