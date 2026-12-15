package runctx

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
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain/keychaintest"
)

// Credentials for a configuration saved in the keychain: the secret
// is read once, lazily, under the run's context, and declared secret; the keychain is never
// called for any other source; errors carry no text from the keychain.

const (
	kcSecret = "fakeKEYCHAINsecretVALUE01"
	kcKey    = "123456789012345"
	// kcLimit is the short limit for a guarded fake that never answers, so a hang is seen
	// without waiting 3s. The outcome does not depend on it, only how long the test waits.
	kcLimit = 100 * time.Millisecond
	// kcNoLimit is the limit for a guarded fake that answers, which must never fire: a fake
	// answers at once, but on a loaded machine its goroutine can wait longer than kcLimit for a
	// CPU, and the call would then end as a timeout.
	kcNoLimit = time.Hour
	// kcWaitBound is how long a run may take when the keychain never answers: one kcLimit,
	// plus 1.5 s for a loaded machine to schedule the run. The call counts prove the keychain
	// is waited on once; this bound proves the run then returns, and does not wait in some other
	// way after the timeout. It catches an extra wait of 2 s or more (a timeout path that
	// sleeps, or waits for the abandoned call) with 0.5 s to spare, and leaves 1.5 s where a
	// bound of kcLimit + 1 s failed once in 2,400 runs at load average 18 (it measured 1.117 s).
	kcWaitBound = kcLimit + 1500*time.Millisecond
)

// kcHome writes cld-profiles.json with the keychain configuration "kc" (the default when def),
// and config.json with "old" (the default when oldDef), and returns a test context for it.
func kcHome(t *testing.T, def, oldDef bool, env map[string]string) *Context {
	t.Helper()
	dir := t.TempDir()
	d := ""
	if def {
		d = "kc"
	}
	profiles := `{"version": 1, "default": "` + d + `", "profiles": {"kc": {"address": "cloudinary://` + kcKey + `@kccloud", "store": "keychain"}}}`
	if err := os.WriteFile(filepath.Join(dir, "cld-profiles.json"), []byte(profiles), 0o600); err != nil {
		t.Fatal(err)
	}
	old := `{"old": "` + lazyURL + `"`
	if oldDef {
		old += `, "__default__": "old"`
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(old+"}"), 0o600); err != nil {
		t.Fatal(err)
	}
	vars := map[string]string{"CLOUDINARY_HOME": dir}
	for k, v := range env {
		vars[k] = v
	}
	rc, _, _ := NewTest("", vars)
	return rc
}

func TestCredentialsFromTheKeychain(t *testing.T) {
	fake := keychaintest.New()
	for _, c := range []struct {
		name    string
		profile string
		def     bool
	}{{"--profile", "kc", false}, {"the default", "", true}} {
		t.Run(c.name, func(t *testing.T) {
			rc := kcHome(t, c.def, true, map[string]string{"CLOUDINARY_URL": "cloudinary://1:envSECRETvalue-99@env"})
			// kcHome's directory is not the default one: the entry has its scoped account.
			fake.Put(rc.KeychainAccount("kc"), kcSecret)
			rc.Options.Profile = c.profile
			rc.Keychain = keychain.Guard(fake, kcNoLimit)
			declared := sinkOf(rc)
			before := fake.Calls()
			for range 3 {
				creds, err := rc.Credentials()
				if err != nil || creds.APISecret != kcSecret || creds.APIKey != kcKey || creds.CloudName != "kccloud" || creds.Keychain != "kc" {
					t.Fatalf("%+v %v", creds, err)
				}
			}
			if got := fake.Calls() - before; got != 1 {
				t.Errorf("the keychain was called %d times in one run, want once", got)
			}
			if !slices.Contains(*declared, kcSecret) {
				t.Errorf("the secret was not declared: %q", *declared)
			}
			// A new run reads it again.
			rc.ResetLazy()
			if _, err := rc.Credentials(); err != nil || fake.Calls()-before != 2 {
				t.Errorf("after ResetLazy: %v, %d calls", err, fake.Calls()-before)
			}
		})
	}
}

// Every source but a keychain configuration never calls the keychain: the environment, -c, an
// old-file configuration named or the default, and a sealed run. CredentialsWithoutSecret never
// calls it either.
func TestCredentialsNeverCallTheKeychain(t *testing.T) {
	cases := []struct {
		name    string
		profile string
		url     string
		oldDef  bool
		env     map[string]string
	}{
		{"environment", "", "", false, map[string]string{"CLOUDINARY_URL": lazyURL}},
		{"split environment", "", "", false, map[string]string{"CLOUDINARY_CLOUD_NAME": "c", "CLOUDINARY_API_KEY": "k", "CLOUDINARY_API_SECRET": lazySecret}},
		{"-c", "", lazyURL, false, nil},
		{"old-file --profile", "old", "", false, nil},
		{"old-file default", "", "", true, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rc := kcHome(t, false, c.oldDef, c.env)
			rc.Options.Profile, rc.CredentialsURL = c.profile, c.url
			rc.Keychain = keychaintest.New().FailIfCalled(t)
			if _, err := rc.Credentials(); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("without secret", func(t *testing.T) {
		rc := kcHome(t, true, false, nil)
		rc.Keychain = keychaintest.New().FailIfCalled(t)
		creds, err := rc.CredentialsWithoutSecret()
		if err != nil || creds.Keychain != "kc" || creds.APISecret != "" {
			t.Errorf("%+v %v", creds, err)
		}
	})
	t.Run("sealed", func(t *testing.T) {
		rc := kcHome(t, true, false, nil)
		rc.Keychain = keychaintest.New().FailIfCalled(t)
		rc.Seal(nil)
		if _, err := rc.Credentials(); err == nil {
			t.Error("a sealed run resolved credentials")
		}
		if _, err := rc.CredentialsWithoutSecret(); err == nil {
			t.Error("a sealed run resolved credentials without the secret")
		}
	})
}

// The contract's error table for reading a secret, with the fake behind Guard as the system
// keychain is: no entry or no keychain is AUTH_MISSING; no answer is TIMEOUT within the limit;
// anything else is IO. No error holds the secret or any text from the keychain.
func TestCredentialsKeychainErrors(t *testing.T) {
	hostile := func() *keychaintest.Fake {
		f := keychaintest.New().Hostile()
		f.Put("kc", kcSecret)
		return f
	}
	// fake is nil for no keychain. limit is the Guard's limit, 0 for a bare fake: kcLimit only
	// for the fake that never answers, so no outcome depends on how fast a goroutine is
	// scheduled. calls is how many keychain calls the run makes: one, even when it times out.
	cases := []struct {
		name  string
		fake  *keychaintest.Fake
		limit time.Duration
		code  clierr.Code
		fix   string
		calls int
	}{
		{"no entry", keychaintest.New(), kcNoLimit, clierr.AuthMissing, "cld config -ud", 1},
		{"no keychain (nil)", nil, 0, clierr.AuthMissing, "save it again", 0},
		{"unavailable", keychaintest.New().FailWith(keychain.ErrUnavailable), kcNoLimit, clierr.AuthMissing, "-c <address>", 1},
		{"hang", keychaintest.New().Hang(), kcLimit, clierr.Timeout, "Unlock the keychain", 1},
		{"failed", keychaintest.New().FailWith(errors.New("dbus: org.freedesktop.Secret " + kcSecret)), kcNoLimit, clierr.IO, "Unlock the keychain", 1},
		{"hostile", hostile(), kcNoLimit, clierr.IO, "Unlock the keychain", 1},
		// Unguarded, a hostile error still never reaches the message: errors are mapped by
		// sentinel only.
		{"hostile, unguarded", hostile(), 0, clierr.IO, "Unlock the keychain", 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rc := kcHome(t, true, false, nil)
			switch {
			case c.fake == nil:
				rc.Keychain = nil
			case c.limit == 0:
				rc.Keychain = c.fake
			default:
				rc.Keychain = keychain.Guard(c.fake, c.limit)
			}
			start := time.Now()
			creds, err := rc.Credentials()
			// A keychain that never answers: the run returns within kcWaitBound. The call count
			// shows the run waited on the keychain once, not once per call. The cases whose
			// keychain answers read no clock: nothing in them waits.
			if d := time.Since(start); c.fake != nil && c.fake.Hangs() && d > kcWaitBound {
				t.Errorf("took %v, want under %v", d, kcWaitBound)
			}
			if c.fake != nil && c.fake.Calls() != c.calls {
				t.Errorf("%d keychain calls, want %d", c.fake.Calls(), c.calls)
			}
			var e *clierr.Error
			if !errors.As(err, &e) || e.Code != c.code || !strings.Contains(e.Fix, c.fix) {
				t.Fatalf("error %v, want %s with a fix naming %q", err, c.code, c.fix)
			}
			if creds.APISecret != "" {
				t.Errorf("credentials returned with the error")
			}
			text := e.Message + " " + e.Fix + " " + e.Error()
			for _, bad := range []string{kcSecret, "dbus", "freedesktop", "security", "exit status"} {
				if strings.Contains(text, bad) {
					t.Errorf("the error carries %q: %q", bad, text)
				}
			}
			if !strings.Contains(e.Message, "kc") {
				t.Errorf("the message %q does not name the configuration", e.Message)
			}
			// The default outranks the environment, so CLOUDINARY_URL would not help.
			if strings.Contains(e.Fix, "CLOUDINARY_URL") {
				t.Errorf("the fix suggests CLOUDINARY_URL: %q", e.Fix)
			}
		})
	}
}

// A cancelled run returns the context's error, which the runner reports as CANCELLED.
func TestCredentialsKeychainCancelled(t *testing.T) {
	rc := kcHome(t, true, false, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rc.Ctx = ctx
	// The limit is longer than the run's keychain deadline, so only the cancellation can end
	// the call with context.Canceled: the error is the proof, with no clock to read.
	rc.Keychain = keychain.Guard(keychaintest.New().Hang(), time.Minute)
	_, err := rc.Credentials()
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error %v, want the context's", err)
	}
}

// A configuration named with --profile: the fix says to save it again or pass -c, never
// CLOUDINARY_URL, which --profile outranks; nor -ud, which would not help.
func TestCredentialsKeychainNamedFix(t *testing.T) {
	rc := kcHome(t, false, false, nil)
	rc.Options.Profile = "kc"
	rc.Keychain = keychain.Guard(keychaintest.New(), kcNoLimit)
	_, err := rc.Credentials()
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.AuthMissing || !strings.Contains(e.Fix, "-c <address>") ||
		!strings.Contains(e.Fix, "cld config -n kc <address>") || strings.Contains(e.Fix, "CLOUDINARY_URL") || strings.Contains(e.Fix, "-ud") {
		t.Errorf("%v", err)
	}
}

// After a keychain call of a run times out, no later call of the run waits: only the first
// call reaches the keychain, and the whole run returns within kcWaitBound.
func TestKeychainTimeoutIsSticky(t *testing.T) {
	rc, _, _ := NewTest("", nil)
	f := keychaintest.New().Hang()
	rc.Keychain = keychain.Guard(f, kcLimit)
	start := time.Now()
	for range 5 {
		if _, err := rc.KeychainStore().Get(context.Background(), "kc"); !errors.Is(err, keychain.ErrTimeout) {
			t.Fatalf("Get: %v", err)
		}
		if err := rc.KeychainStore().Delete(context.Background(), "kc"); !errors.Is(err, keychain.ErrTimeout) {
			t.Fatalf("Delete: %v", err)
		}
	}
	// The call count is the proof that later calls do not wait on the keychain: only the first
	// reaches it. The bound is the proof that the run returns after that one wait.
	if d := time.Since(start); d > kcWaitBound {
		t.Errorf("ten calls took %v, want under %v", d, kcWaitBound)
	}
	if f.Calls() != 1 || !rc.KeychainTimedOut() {
		t.Errorf("%d calls reached the keychain, want 1; timed out %v", f.Calls(), rc.KeychainTimedOut())
	}
	// A deadline the caller set counts too, and a new run starts afresh.
	// The Guard's limit must not fire here: with kcLimit beside the caller's deadline, the two
	// timers raced, and on a loaded machine both could be due when the call looked, so either
	// error came back. With kcNoLimit only the caller's deadline can end the call.
	rc.ResetLazy()
	rc.Keychain = keychain.Guard(f, kcNoLimit)
	ctx, cancel := context.WithTimeout(context.Background(), kcLimit/2)
	defer cancel()
	if _, err := rc.KeychainStore().Get(ctx, "kc"); !errors.Is(err, context.DeadlineExceeded) || !rc.KeychainTimedOut() {
		t.Errorf("deadline: %v, timed out %v", err, rc.KeychainTimedOut())
	}
}

// A cld-profiles.json that cannot be read: Credentials fails IO, without the keychain, unless
// the address came with -c.
func TestCredentialsBrokenProfilesFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "cld-profiles.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	rc, _, _ := NewTest("", map[string]string{"CLOUDINARY_HOME": dir, "CLOUDINARY_URL": lazyURL})
	rc.Keychain = keychaintest.New().FailIfCalled(t)
	_, err := rc.Credentials()
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.IO || !strings.Contains(e.Fix, "Fix or remove") {
		t.Errorf("environment: %v", err)
	}
	rc.ResetLazy()
	rc.CredentialsURL = lazyURL
	if _, err := rc.Credentials(); err != nil {
		t.Errorf("-c: %v", err)
	}
}

func TestKeychainStoreAndUsable(t *testing.T) {
	var nilCtx *Context
	if nilCtx.KeychainUsable() {
		t.Error("a nil context has a usable keychain")
	}
	rc, _, _ := NewTest("", nil)
	if rc.KeychainUsable() {
		t.Error("NewTest has a usable keychain")
	}
	for _, err := range []error{
		func() error { _, err := rc.KeychainStore().Get(context.Background(), "x"); return err }(),
		rc.KeychainStore().Set(context.Background(), "x", "y"),
		rc.KeychainStore().Delete(context.Background(), "x"),
	} {
		if !errors.Is(err, keychain.ErrUnavailable) {
			t.Errorf("no keychain: %v", err)
		}
	}
	rc.KeychainAvailable = func() bool { return true }
	if !rc.KeychainUsable() {
		t.Error("KeychainAvailable true is not usable")
	}
}

// deadlines is a keychain that records the deadline of each call's context.
type deadlines struct {
	*keychaintest.Fake
	got []time.Time
}

func (d *deadlines) record(ctx context.Context) {
	dl, _ := ctx.Deadline()
	d.got = append(d.got, dl)
}

func (d *deadlines) Get(ctx context.Context, name string) (string, error) {
	d.record(ctx)
	return d.Fake.Get(ctx, name)
}

func (d *deadlines) Set(ctx context.Context, name, secret string) error {
	d.record(ctx)
	return d.Fake.Set(ctx, name, secret)
}

func (d *deadlines) Delete(ctx context.Context, name string) error {
	d.record(ctx)
	return d.Fake.Delete(ctx, name)
}

// All keychain calls of one run share one deadline, keychain.Limit after the first call, so a
// slow but answering keychain cannot make a command wait a full limit per call. A new run
// (ResetLazy) starts its own.
func TestKeychainCallsShareOneDeadline(t *testing.T) {
	rc, _, _ := NewTest("", nil)
	d := &deadlines{Fake: keychaintest.New()}
	rc.Keychain = d
	start := time.Now()
	k := rc.KeychainStore()
	_, _ = k.Get(rc.Context(), "kc")
	_ = k.Set(rc.Context(), "kc", kcSecret)
	_ = rc.KeychainStore().Delete(context.Background(), "kc")
	if len(d.got) != 3 {
		t.Fatalf("%d calls", len(d.got))
	}
	first := d.got[0]
	if first.Before(start.Add(keychain.Limit)) || first.After(time.Now().Add(keychain.Limit)) {
		t.Errorf("deadline %v is not keychain.Limit after the first call (%v)", first, start)
	}
	for i, dl := range d.got {
		if !dl.Equal(first) {
			t.Errorf("call %d: deadline %v, want the shared %v", i, dl, first)
		}
	}
	rc.ResetLazy()
	_, _ = rc.KeychainStore().Get(rc.Context(), "kc")
	if last := d.got[len(d.got)-1]; last.IsZero() || last.Before(first) {
		t.Errorf("a new run's deadline %v is not its own", last)
	}
}

// ClaimURL: the address's claim_url as it is; for a keychain configuration the <name>:claim
// entry, read under the run's keychain deadline; the keychain's error when it fails, and no
// call at all for a cloud that is not claimable.
func TestClaimURL(t *testing.T) {
	t.Parallel()
	rc, _, _ := NewTest("", nil)
	fake := keychaintest.New()
	rc.Keychain = fake
	if got, err := rc.ClaimURL(config.Credentials{CloudName: "c"}); got != "" || err != nil || fake.Calls() != 0 {
		t.Errorf("plain: %q %v, %d calls", got, err, fake.Calls())
	}
	if got, err := rc.ClaimURL(config.Credentials{ClaimURL: "https://x/claim"}); got != "https://x/claim" || err != nil || fake.Calls() != 0 {
		t.Errorf("address: %q %v, %d calls", got, err, fake.Calls())
	}
	fake.Put("trial:claim", "https://k/claim")
	kc := config.Credentials{ExpiresAt: "2026-11-21T10:12:43Z", Keychain: "trial"}
	if got, err := rc.ClaimURL(kc); got != "https://k/claim" || err != nil || fake.Calls() != 1 {
		t.Errorf("keychain: %q %v, %d calls", got, err, fake.Calls())
	}
	missing := config.Credentials{ExpiresAt: "x", Keychain: "none"}
	if _, err := rc.ClaimURL(missing); !errors.Is(err, keychain.ErrNotFound) {
		t.Errorf("no entry: %v", err)
	}
	rc.Keychain = keychaintest.New().FailWith(keychain.ErrFailed)
	if got, err := rc.ClaimURL(kc); got != "" || !errors.Is(err, keychain.ErrFailed) {
		t.Errorf("failing keychain: %q %v", got, err)
	}
}

// KeychainStore calls the keychain with the account of the run's config directory: the bare
// name in the default directory (CLOUDINARY_HOME unset, or naming it), "<scope>/<name>" in
// another; KeychainAccount names the same account.
func TestKeychainStoreScopesByConfigDir(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	other := filepath.Join(t.TempDir(), "cfg")
	for _, c := range []struct {
		name, dir string
		scoped    bool
	}{{"unset", "", false}, {"the default named", filepath.Join(home, ".cloudinary-cli"), false}, {"another", other, true}} {
		vars := map[string]string{}
		if c.dir != "" {
			vars["CLOUDINARY_HOME"] = c.dir
		}
		rc, _, _ := NewTest("", vars)
		rc.HomeDir = home
		fake := keychaintest.New()
		rc.Keychain = fake
		if err := rc.KeychainStore().Set(context.Background(), "prod", "s1"); err != nil {
			t.Fatal(err)
		}
		if err := rc.KeychainStore().Set(context.Background(), config.ClaimEntry("prod"), "s2"); err != nil {
			t.Fatal(err)
		}
		want := []string{"prod", "prod:claim"}
		if c.scoped {
			s := keychain.DirScope(other, "")
			want = []string{s + "/prod", s + "/prod:claim"}
		}
		if got := fake.Names(); strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s: entries %q, want %q", c.name, got, want)
		}
		if got := rc.KeychainAccount(config.ClaimEntry("prod")); got != want[1] {
			t.Errorf("%s: KeychainAccount %q", c.name, got)
		}
		if v, err := rc.KeychainStore().Get(context.Background(), "prod"); err != nil || v != "s1" {
			t.Errorf("%s: read back %q %v", c.name, v, err)
		}
		if err := rc.KeychainStore().Delete(context.Background(), "prod"); err != nil || fake.Len() != 1 {
			t.Errorf("%s: delete %v, %d left", c.name, err, fake.Len())
		}
	}
}

// Warn records a warning that Warnings returns, in order; an empty one is dropped.
func TestWarn(t *testing.T) {
	t.Parallel()
	rc, _, _ := NewTest("", nil)
	rc.Warn("one")
	rc.Warn("")
	rc.Warn("two")
	if got := rc.Warnings(); strings.Join(got, ",") != "one,two" {
		t.Errorf("%q", got)
	}
	var nilRC *Context
	nilRC.Warn("x")
}
