package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// A claimable cloud's options: claim_url, expires_at and delivery_ips are read
// from an address, saved by the old CLI or by cld init, into the typed fields.
func TestClaimableOptions(t *testing.T) {
	t.Parallel()
	c, err := ParseURL("cloudinary://k:secret-long-1@c?claim_url=https%3A%2F%2Fx%2Fclaim&expires_at=2026-11-21T10:12:43Z&delivery_ips=203.0.113.7,+198.51.100.2", "")
	if err != nil {
		t.Fatal(err)
	}
	if !c.Claimable() || c.ClaimURL != "https://x/claim" || c.ExpiresAt != "2026-11-21T10:12:43Z" ||
		!slices.Equal(c.DeliveryIPs, []string{"203.0.113.7", "198.51.100.2"}) {
		t.Errorf("%+v", c)
	}
	at := time.Date(2026, 11, 21, 10, 12, 43, 0, time.UTC)
	if c.Expired(at.Add(-time.Second)) || !c.Expired(at) {
		t.Error("expiry")
	}
	// A keychain configuration records expires_at, not the claim link: still claimable.
	k, err := ParseKeychainAddress("cloudinary://k@c?expires_at=2026-11-21T10:12:43Z", "", "c")
	if err != nil || !k.Claimable() || k.ClaimURL != "" {
		t.Errorf("%+v %v", k, err)
	}
	// An unreadable expiry is never expired; a plain cloud is not claimable.
	odd := Credentials{ExpiresAt: "tomorrow"}
	if !odd.Claimable() || odd.Expired(at.Add(1000*time.Hour)) {
		t.Error("unreadable expiry")
	}
	if (Credentials{CloudName: "c"}).Claimable() {
		t.Error("plain cloud")
	}
	if ClaimEntry("trial") != "trial:claim" {
		t.Error("ClaimEntry")
	}
}

// ProvisioningCredentials take the API host and proxy from the environment's split form, and
// nothing else.
func TestProvisioningCredentials(t *testing.T) {
	t.Parallel()
	env := map[string]string{"CLOUDINARY_UPLOAD_PREFIX": "https://api-eu.cloudinary.com/", "CLOUDINARY_API_PROXY": "http://proxy:1", "CLOUDINARY_URL": "cloudinary://k:s@c"}
	c := ProvisioningCredentials(func(k string) string { return env[k] })
	if c.APIHost != "https://api-eu.cloudinary.com" || c.APIProxy != "http://proxy:1" || c.APIKey != "" || c.APISecret != "" || c.CloudName != "" {
		t.Errorf("%+v", c)
	}
	if d := ProvisioningCredentials(nil); d.APIHost != DefaultAPIHost {
		t.Errorf("default %q", d.APIHost)
	}
}

// NothingConfigured is true for Resolve's "no credentials anywhere" only, never for another
// AUTH_MISSING (a partial environment, a browser sign-in).
func TestNothingConfigured(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	resolve := func(env map[string]string) error {
		_, err := Resolve(Inputs{Getenv: func(k string) string { return env[k] }, HomeDir: home})
		return err
	}
	if err := resolve(nil); !NothingConfigured(err) {
		t.Errorf("nothing: %v", err)
	}
	for _, env := range []map[string]string{
		{"CLOUDINARY_CLOUD_NAME": "c"},
		{"CLOUDINARY_API_KEY": "123"},
		{"CLOUDINARY_API_SECRET": "abcdefgh"},
		{"CLOUDINARY_API_KEY": "123", "CLOUDINARY_API_SECRET": "abcdefgh"},
		{"CLOUDINARY_URL": "cloudinary://@c?oauth_token=abc"},
		{"CLOUDINARY_URL": "nope"},
	} {
		if err := resolve(env); err == nil || NothingConfigured(err) {
			t.Errorf("%v: %v", env, err)
		}
	}
	if NothingConfigured(nil) {
		t.Error("nil")
	}
}

// ValidNewName refuses a name ending in ":claim" (a claim link's keychain entry) with USAGE.
func TestValidNewName(t *testing.T) {
	t.Parallel()
	if err := ValidNewName("trial:claim"); err == nil || !strings.Contains(err.Error(), ":claim") {
		t.Errorf("trial:claim: %v", err)
	}
	for _, ok := range []string{"trial", "a:claims", "claim", "x:claim-2"} {
		if err := ValidNewName(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	if ValidNewName("__x__") == nil {
		t.Error("reserved name accepted")
	}
}

// Saved configurations with none chosen are not "nothing configured": SavedWithoutDefault names
// them, from either file.
func TestSavedWithoutDefault(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	dir := filepath.Join(home, ".cloudinary-cli")
	_ = os.MkdirAll(dir, 0o700)
	_ = os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"a": "cloudinary://1:abcdefgh@a"}`), 0o600)
	_ = os.WriteFile(filepath.Join(dir, ProfilesFileName), []byte(`{"version":1,"default":"","profiles":{"b":{"address":"cloudinary://1@b","store":"keychain"}}}`), 0o600)
	_, err := Resolve(Inputs{HomeDir: home})
	names, ok := SavedWithoutDefault(err)
	if !ok || NothingConfigured(err) || !slices.Equal(names, []string{"a", "b"}) {
		t.Errorf("%v %v %v", names, ok, err)
	}
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.AuthMissing {
		t.Errorf("not AUTH_MISSING: %v", err)
	}
}

// The init lock is exclusive: a second taker waits, then times out with IO.
func TestInitLock(t *testing.T) {
	t.Parallel()
	cfg := filepath.Join(t.TempDir(), "config.json")
	release, err := InitLock(context.Background(), cfg, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_, err = InitLock(context.Background(), cfg, 100*time.Millisecond)
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.IO || !strings.Contains(e.Message, "Another cld init") {
		t.Errorf("held: %v", err)
	}
	_ = release()
	r2, err := InitLock(context.Background(), cfg, 0)
	if err != nil {
		t.Errorf("after release: %v", err)
	} else {
		_ = r2()
	}
}

// The error for saved configurations with none chosen says so, with the fix naming cld config -d
// and up to three of the names, from either file (the old CLI's config.json included), quoted
// for the platform; more names, or one that cannot be written safely, point to cld config -ls.
// It stays AUTH_MISSING.
func TestSavedWithoutDefaultError(t *testing.T) {
	t.Parallel()
	const msg = "Configurations are saved, but none is the default, so no credentials were found to use."
	cases := []struct {
		name, goos, old, profiles, fix string
	}{
		{"old file only", "linux", `{"work": "cloudinary://1:abcdefgh@w"}`, "",
			"Make one the default with cld config -d <name> (work), or pass --profile <name> to use one for a single command."},
		{"both files", "linux", `{"work": "cloudinary://1:abcdefgh@w"}`,
			`{"version":1,"default":"","profiles":{"staging":{"address":"cloudinary://1@s","store":"keychain"}},"signin_profiles":{}}`,
			"Make one the default with cld config -d <name> (work, staging), or pass --profile <name> to use one for a single command."},
		{"more than three", "linux", `{"a1": "cloudinary://1:abcdefgh@a", "b2": "cloudinary://1:abcdefgh@b", "c3": "cloudinary://1:abcdefgh@c", "d4": "cloudinary://1:abcdefgh@d"}`, "",
			"Make one the default with cld config -d <name> (a1, b2, c3; cld config -ls lists all 4), or pass --profile <name> to use one for a single command."},
		{"quoted", "linux", `{"my work": "cloudinary://1:abcdefgh@w"}`, "",
			"Make one the default with cld config -d <name> ('my work'), or pass --profile <name> to use one for a single command."},
		{"cannot be written", "windows", `{"a\"b": "cloudinary://1:abcdefgh@w"}`, "",
			"Make one the default with cld config -d <name> (cld config -ls lists them), or pass --profile <name> to use one for a single command."},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			dir := filepath.Join(home, ".cloudinary-cli")
			_ = os.MkdirAll(dir, 0o700)
			_ = os.WriteFile(filepath.Join(dir, "config.json"), []byte(c.old), 0o600)
			if c.profiles != "" {
				_ = os.WriteFile(filepath.Join(dir, ProfilesFileName), []byte(c.profiles), 0o600)
			}
			_, err := Resolve(Inputs{HomeDir: home, GOOS: c.goos})
			var e *clierr.Error
			if !errors.As(err, &e) {
				t.Fatalf("not a *clierr.Error: %v", err)
			}
			if e.Code != clierr.AuthMissing || e.Message != msg || e.Fix != c.fix {
				t.Errorf("got %v (fix %q), want fix %q", err, e.Fix, c.fix)
			}
			if _, ok := SavedWithoutDefault(err); !ok {
				t.Error("not SavedWithoutDefault")
			}
		})
	}
}
