package configcmd

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain/keychaintest"
)

// The keychain keeps configuration directories apart: a configuration's entry is service "cld",
// account "<name>" in the default directory and "<scope>/<name>" in any other, where scope is
// the first 6 bytes of SHA-256 of the directory's resolved path, in lowercase hex.

// expectScope works the scope out independently of the code under test.
func expectScope(t *testing.T, dir string) string {
	t.Helper()
	abs, err := filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		abs = r
	}
	sum := sha256.Sum256([]byte(filepath.Clean(abs)))
	return hex.EncodeToString(sum[:6])
}

// homeEnv is an env whose config directory is CLOUDINARY_HOME=dir, using the keychain f.
func homeEnv(t *testing.T, dir string, f *keychaintest.Fake) *env {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, map[string]string{"CLOUDINARY_HOME": dir})
	e.dir, e.path = dir, filepath.Join(dir, "config.json")
	e.keychain(f, true)
	return e
}

func TestKeychainScopedByConfigDir(t *testing.T) {
	f := keychaintest.New()
	dir1, dir2 := filepath.Join(t.TempDir(), "one"), filepath.Join(t.TempDir(), "two")
	e1, e2 := homeEnv(t, dir1, f), homeEnv(t, dir2, f)
	s1, s2 := expectScope(t, dir1), expectScope(t, dir2)
	if s1 == s2 || len(s1) != 12 {
		t.Fatalf("scopes %q %q", s1, s2)
	}
	if _, err := e1.run(saveOpts("prod", urlNew)); err != nil {
		t.Fatal(err)
	}
	if _, err := e2.run(saveOpts("prod", urlB)); err != nil {
		t.Fatal(err)
	}
	want := []string{s1 + "/prod", s2 + "/prod"}
	if s1 > s2 {
		want[0], want[1] = want[1], want[0]
	}
	if got := f.Names(); !slicesEqual(got, want) {
		t.Fatalf("entries %q, want %q", got, want)
	}
	if s, _ := f.Secret(s1 + "/prod"); s != secretNew {
		t.Errorf("dir1's entry was replaced")
	}
	if s, _ := f.Secret(s2 + "/prod"); s != secretB {
		t.Errorf("dir2's entry holds another secret")
	}
	// Each directory reads back its own.
	for _, c := range []struct {
		e      *env
		secret string
	}{{e1, secretNew}, {e2, secretB}} {
		c.e.rc.ResetLazy()
		c.e.rc.Options.Profile = "prod"
		creds, err := c.e.rc.Credentials()
		if err != nil || creds.APISecret != c.secret {
			t.Errorf("read back: %v", err)
		}
		c.e.rc.Options.Profile = ""
	}
	// Removing one leaves the other.
	e1.rc.Options.Yes = true
	if _, err := e1.run(removeOpts("prod")); err != nil {
		t.Fatal(err)
	}
	if got := f.Names(); !slicesEqual(got, []string{s2 + "/prod"}) {
		t.Errorf("after removal %q", got)
	}
	// The same directory through a symbolic link has the same scope.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir2, link); err != nil {
		t.Fatal(err)
	}
	e3 := homeEnv(t, link, f)
	e3.rc.Options.Profile = "prod"
	if creds, err := e3.rc.Credentials(); err != nil || creds.APISecret != secretB {
		t.Errorf("through a link: %v", err)
	}
	if got := e3.rc.KeychainAccount("prod"); got != s2+"/prod" {
		t.Errorf("account through a link %q", got)
	}
	// Bare entries are not read from a non-default directory.
	f2 := keychaintest.New()
	f2.Put("prod", secretB)
	e4 := homeEnv(t, dir2, f2)
	e4.rc.Options.Profile = "prod"
	_, err := e4.rc.Credentials()
	ce := checkCode(t, err, clierr.AuthMissing, "cld config -n prod")
	if !strings.Contains(ce.Message, `account "`+s2+`/prod"`) {
		t.Errorf("message %q does not name the account looked for", ce.Message)
	}
}

// The default directory keeps the bare account, also when CLOUDINARY_HOME names it.
func TestKeychainDefaultDirIsBare(t *testing.T) {
	f := keychaintest.New()
	e := newEnv(t, nil)
	e.keychain(f, true)
	if _, err := e.run(saveOpts("prod", urlNew)); err != nil {
		t.Fatal(err)
	}
	if got := f.Names(); !slicesEqual(got, []string{"prod"}) {
		t.Errorf("entries %q", got)
	}
	if got := e.rc.KeychainAccount("prod"); got != "prod" {
		t.Errorf("account %q", got)
	}
	e2 := newEnv(t, map[string]string{"CLOUDINARY_HOME": e.rc.HomeDir + "/./.cloudinary-cli/"})
	e2.rc.HomeDir = e.rc.HomeDir
	if got := e2.rc.KeychainAccount("prod:claim"); got != "prod:claim" {
		t.Errorf("CLOUDINARY_HOME naming the default: %q", got)
	}
}

// The warning that tells a person which entry to delete by hand names the scoped account.
func TestKeychainMayRemainNamesScopedAccount(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cfg")
	e := homeEnv(t, dir, keychaintest.New().FailWith(keychain.ErrUnavailable))
	e.writeProfiles("", "kc")
	e.rc.Options.Yes = true
	res, err := e.run(removeOpts("kc"))
	if err != nil {
		t.Fatal(err)
	}
	want := `account "` + expectScope(t, dir) + `/kc"`
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], want) {
		t.Errorf("warnings %q, want %s", res.Warnings, want)
	}
}

// dirEnv is an env with HomeDir home and the given variables, whose config directory is dir;
// unlike homeEnv it creates nothing, so the first save creates the directory.
func dirEnv(t *testing.T, home, dir string, vars map[string]string, f *keychaintest.Fake) *env {
	t.Helper()
	e := newEnv(t, vars)
	e.rc.HomeDir = home
	e.dir, e.path = dir, filepath.Join(dir, "config.json")
	e.keychain(f, true)
	return e
}

// A config directory that does not exist yet, reached through a symbolic link: the save
// creates it, and every later run (a new process) finds the same account, reads the secret,
// and removal deletes that entry.
func TestKeychainScopeStableWhenTheDirIsCreated(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	f := keychaintest.New()
	home := t.TempDir()
	dir := filepath.Join(link, "cfg")
	vars := map[string]string{"CLOUDINARY_HOME": dir}
	first := dirEnv(t, home, dir, vars, f)
	before := first.rc.KeychainAccount("prod")
	if _, err := first.run(saveOpts("prod", urlNew)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(real, "cfg")); err != nil {
		t.Fatalf("the save did not create the directory: %v", err)
	}
	want := expectScope(t, filepath.Join(real, "cfg")) + "/prod"
	if got := f.Names(); !slicesEqual(got, []string{want}) || before != want {
		t.Fatalf("entries %q, account before the directory existed %q, want %q", got, before, want)
	}
	next := dirEnv(t, home, dir, vars, f)
	if got := next.rc.KeychainAccount("prod"); got != want {
		t.Errorf("account after the directory exists %q, want %q", got, want)
	}
	next.rc.Options.Profile = "prod"
	if creds, err := next.rc.Credentials(); err != nil || creds.APISecret != secretNew {
		t.Fatalf("next run: %v", err)
	}
	next.rc.Options.Profile = ""
	next.rc.Options.Yes = true
	if _, err := next.run(removeOpts("prod")); err != nil || f.Len() != 0 {
		t.Errorf("removal: %v, entries %q", err, f.Names())
	}
}

// HOME reached through a symbolic link, CLOUDINARY_HOME naming the default directory by its
// real path before it exists: it is the default directory, before and after the save creates
// it, so the entry is bare and a later run without CLOUDINARY_HOME reads it.
func TestKeychainDefaultByRealPathBeforeItExists(t *testing.T) {
	realHome := t.TempDir()
	linkHome := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(realHome, linkHome); err != nil {
		t.Fatal(err)
	}
	f := keychaintest.New()
	dir := filepath.Join(realHome, ".cloudinary-cli")
	vars := map[string]string{"CLOUDINARY_HOME": dir}
	first := dirEnv(t, linkHome, dir, vars, f)
	if got := first.rc.KeychainAccount("prod"); got != "prod" {
		t.Errorf("before the directory exists: %q", got)
	}
	if _, err := first.run(saveOpts("prod", urlNew)); err != nil {
		t.Fatal(err)
	}
	if got := f.Names(); !slicesEqual(got, []string{"prod"}) {
		t.Fatalf("entries %q", got)
	}
	for _, v := range []map[string]string{vars, nil} {
		next := dirEnv(t, linkHome, dir, v, f)
		next.rc.Options.Profile = "prod"
		if creds, err := next.rc.Credentials(); err != nil || creds.APISecret != secretNew {
			t.Errorf("CLOUDINARY_HOME %v: %v", v, err)
		}
	}
}
