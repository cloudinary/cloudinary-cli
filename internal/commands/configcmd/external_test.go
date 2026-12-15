package configcmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain/keychaintest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// Save is `cld config -n`'s own path for another command (cld init): a claim link goes beside
// the secret in the keychain, or into the address in the config file; NewOnly never replaces.

const (
	extSecret = "extSECRETvalue000000042"
	extAddr   = "cloudinary://123456789012345:" + extSecret + "@trialcloud?expires_at=2026-11-21T10%3A12%3A43Z"
	extClaim  = "https://console.example/claim?token=abc"
)

// extRC is a run whose config directory is CLOUDINARY_HOME=<a temporary directory>, not the
// default one: its keychain entries have scoped accounts (rc.KeychainAccount).
func extRC(t *testing.T, kc *keychaintest.Fake, usable bool) (*runctx.Context, string) {
	t.Helper()
	home := t.TempDir()
	rc, _, _ := runctx.NewTest("", map[string]string{"CLOUDINARY_HOME": home})
	rc.Keychain = kc
	rc.KeychainAvailable = func() bool { return usable }
	return rc, home
}

func TestSaveClaimInTheKeychain(t *testing.T) {
	t.Parallel()
	kc := keychaintest.New()
	rc, home := extRC(t, kc, true)
	s, err := Save(rc, SaveInput{Address: extAddr, NoCheck: true, Claim: extClaim, NewOnly: true})
	if err != nil || s.Name != "trialcloud" || s.Store != StoreKeychain || s.Default != DefaultMade || s.Action != ActionSaved {
		t.Fatalf("%+v %v", s, err)
	}
	if v, _ := kc.Secret(rc.KeychainAccount("trialcloud")); v != extSecret {
		t.Errorf("secret %q", v)
	}
	if v, _ := kc.Secret(rc.KeychainAccount("trialcloud:claim")); v != extClaim {
		t.Errorf("claim %q", v)
	}
	data, _ := os.ReadFile(filepath.Join(home, config.ProfilesFileName))
	if strings.Contains(string(data), "claim") || strings.Contains(string(data), extSecret) || !strings.Contains(string(data), "expires_at=") {
		t.Errorf("profiles: %s", data)
	}
	// NewOnly: the name is taken now, with or without --yes.
	defer func() {
		// Removing it removes the claim link too.
		rc.Options.Yes = true
		if _, err := (&Options{Remove: "trialcloud", RemoveSet: true}).Run(rc, nil); err != nil || kc.Len() != 0 {
			t.Errorf("-rm: %v, keychain %d entries", err, kc.Len())
		}
	}()
	rc.Options.Yes = true
	_, err = Save(rc, SaveInput{Address: extAddr, NoCheck: true, Claim: extClaim, NewOnly: true})
	if e, ok := asCode(err); !ok || e != clierr.Conflict {
		t.Errorf("taken: %v", err)
	}
}

func TestSaveClaimInTheFile(t *testing.T) {
	t.Parallel()
	rc, home := extRC(t, keychaintest.New(), false)
	s, err := Save(rc, SaveInput{Name: "t1", Address: extAddr, NoCheck: true, Claim: extClaim, NewOnly: true})
	if err != nil || s.Store != StoreFile || len(s.Warnings) != 1 || !strings.Contains(s.Warnings[0], "No keychain is available here") {
		t.Fatalf("%+v %v", s, err)
	}
	data, _ := os.ReadFile(filepath.Join(home, "config.json"))
	creds, err := config.ParseURL(strings.Split(strings.Split(string(data), `"t1": "`)[1], `"`)[0], "")
	if err != nil || creds.ClaimURL != extClaim || creds.ExpiresAt != "2026-11-21T10:12:43Z" || creds.APISecret != extSecret {
		t.Errorf("saved %s: %+v %v", data, creds, err)
	}
}

// A claim link that cannot be stored: the secret is taken back out of the keychain and the
// save falls back to the file; another keychain configuration is untouched.
func TestSaveClaimFailsFallsBack(t *testing.T) {
	t.Parallel()
	kc := keychaintest.New()
	rc, home := extRC(t, kc, true)
	kc.Put(rc.KeychainAccount("keep"), "keepSECRETvalue0001")
	rc.Keychain = failSet{kc, rc.KeychainAccount("trialcloud:claim")}
	s, err := Save(rc, SaveInput{Address: extAddr, NoCheck: true, Claim: extClaim, NewOnly: true})
	if err != nil || s.Store != StoreFile {
		t.Fatalf("%+v %v", s, err)
	}
	if _, ok := kc.Secret(rc.KeychainAccount("trialcloud")); ok || kc.Len() != 1 {
		t.Errorf("keychain holds %d entries", kc.Len())
	}
	if v, _ := kc.Secret(rc.KeychainAccount("keep")); v != "keepSECRETvalue0001" {
		t.Errorf("keep changed: %q", v)
	}
	if data, _ := os.ReadFile(filepath.Join(home, "config.json")); !strings.Contains(string(data), "claim_url=") {
		t.Errorf("config.json %s", data)
	}
}

type failSet struct {
	*keychaintest.Fake
	name string
}

func (f failSet) Set(ctx context.Context, name, secret string) error {
	if name == f.name {
		return keychain.ErrFailed
	}
	return f.Fake.Set(ctx, name, secret)
}

func TestCheckNewName(t *testing.T) {
	t.Parallel()
	rc, _ := extRC(t, keychaintest.New(), true)
	long := strings.Repeat("n", 251) // the name fits a keychain entry, its claim entry does not
	for _, c := range []struct {
		name, store string
		claim       bool
		code        clierr.Code
	}{
		{"__x__", "", true, clierr.Usage},
		{long, "", true, clierr.Usage},
		{long, "file", true, ""},
		{"ok", "vault", false, clierr.Usage},
		{"ok", "", true, ""},
	} {
		err := CheckNewName(rc, c.name, c.store, c.claim)
		got, _ := asCode(err)
		if got != c.code {
			t.Errorf("%.10s %q: %v", c.name, c.store, err)
		}
	}
	none, _ := extRC(t, keychaintest.New(), false)
	if code, _ := asCode(CheckStore(none, StoreKeychain)); code != clierr.IO {
		t.Error("--store keychain with none")
	}
	if CheckStore(none, StoreFile) != nil || CheckStore(none, "") != nil {
		t.Error("CheckStore refused a usable choice")
	}
}

// asCode is err's code, and whether it is a *clierr.Error.
func asCode(err error) (clierr.Code, bool) {
	var e *clierr.Error
	if errors.As(err, &e) {
		return e.Code, true
	}
	return "", false
}

// A configuration named <x>:claim saved before the rule: saving x (cld init, the connect path)
// is refused, so x's claim link never takes its keychain entry.
func TestSaveRefusesALegacyClaimName(t *testing.T) {
	t.Parallel()
	kc := keychaintest.New()
	rc, home := extRC(t, kc, true)
	_ = os.WriteFile(filepath.Join(home, config.ProfilesFileName), []byte(`{"version":1,"default":"","profiles":{"trialcloud:claim":{"address":"cloudinary://2@d","store":"keychain"}}}`), 0o600)
	kc.Put(rc.KeychainAccount("trialcloud:claim"), "legacySECRETvalue0001")
	for _, in := range []SaveInput{
		{Address: extAddr, NoCheck: true},
		{Name: "trialcloud", Address: extAddr, NoCheck: true, Claim: extClaim, NewOnly: true},
	} {
		if _, err := Save(rc, in); func() clierr.Code { c, _ := asCode(err); return c }() != clierr.Conflict {
			t.Errorf("%+v: %v", in.Name, err)
		}
	}
	if v, _ := kc.Secret(rc.KeychainAccount("trialcloud:claim")); v != "legacySECRETvalue0001" {
		t.Errorf("legacy entry now %q", v)
	}
}

// MarkClaimed adds claimed=true to the address, in either store, and changes nothing else: the
// claim link entry, expires_at and the secret stay.
func TestMarkClaimed(t *testing.T) {
	t.Parallel()
	for _, kcStore := range []bool{true, false} {
		kc := keychaintest.New()
		rc, home := extRC(t, kc, kcStore)
		if _, err := Save(rc, SaveInput{Address: extAddr + "&claimable=true", NoCheck: true, Claim: extClaim, NewOnly: true}); err != nil {
			t.Fatal(err)
		}
		if changed, err := MarkClaimed(rc, "trialcloud"); err != nil || !changed {
			t.Fatalf("%v %v", changed, err)
		}
		file := "config.json"
		if kcStore {
			file = config.ProfilesFileName
		}
		data, _ := os.ReadFile(filepath.Join(home, file))
		if !strings.Contains(string(data), "claimed=true") || !strings.Contains(string(data), "expires_at") || !strings.Contains(string(data), "claimable=true") {
			t.Errorf("keychain %v: %s", kcStore, data)
		}
		if kcStore {
			if v, _ := kc.Secret(rc.KeychainAccount("trialcloud:claim")); v != extClaim {
				t.Error("claim entry changed")
			}
			if v, _ := kc.Secret(rc.KeychainAccount("trialcloud")); v != extSecret {
				t.Error("secret changed")
			}
		}
		if changed, _ := MarkClaimed(rc, "trialcloud"); changed {
			t.Error("marked twice")
		}
	}
}
