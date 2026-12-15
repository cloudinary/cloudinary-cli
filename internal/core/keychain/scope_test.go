package keychain

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// mapStore is a minimal backend for Guard: a map.
type mapStore map[string]string

func (m mapStore) Get(_ context.Context, n string) (string, error) {
	if v, ok := m[n]; ok {
		return v, nil
	}
	return "", ErrNotFound
}
func (m mapStore) Set(_ context.Context, n, s string) error { m[n] = s; return nil }
func (m mapStore) Delete(_ context.Context, n string) error {
	if _, ok := m[n]; !ok {
		return ErrNotFound
	}
	delete(m, n)
	return nil
}

func TestDirScope(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	real, _ := filepath.EvalSymlinks(base) // the temporary directory may itself be behind a link
	dir := filepath.Join(real, "cfg")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(dir))
	want := hex.EncodeToString(sum[:6])
	if got := DirScope(dir, ""); got != want || len(got) != 12 {
		t.Errorf("scope %q, want %q", got, want)
	}
	// Other spellings of the same directory: a trailing separator, "." and "..", a link.
	link := filepath.Join(real, "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{dir + string(filepath.Separator), filepath.Join(dir, ".", "x", ".."), link} {
		if got := DirScope(s, ""); got != want {
			t.Errorf("%q: scope %q, want %q", s, got, want)
		}
	}
	// A directory that does not exist yet, reached through a link, has the scope it will have
	// once created: the existing ancestor's links are resolved, the rest appended.
	missing := filepath.Join(link, "new", "cfg")
	before := DirScope(missing, "")
	sum = sha256.Sum256([]byte(filepath.Join(dir, "new", "cfg")))
	if before != hex.EncodeToString(sum[:6]) {
		t.Errorf("missing behind a link: %q", before)
	}
	if err := os.MkdirAll(missing, 0o700); err != nil {
		t.Fatal(err)
	}
	if after := DirScope(missing, ""); after != before {
		t.Errorf("scope changed when the directory was created: %q then %q", before, after)
	}
	// The default directory named by another route before it exists is the default, and stays
	// so once created.
	def := filepath.Join(dir, ".cloudinary-cli")
	if DirScope(filepath.Join(link, ".cloudinary-cli"), def) != "" {
		t.Error("the missing default through a link is not the default")
	}
	if err := os.Mkdir(def, 0o700); err != nil {
		t.Fatal(err)
	}
	if DirScope(filepath.Join(link, ".cloudinary-cli"), def) != "" {
		t.Error("the created default through a link is not the default")
	}
	// The default directory, however named, has no scope.
	for _, s := range []string{dir, link, dir + "/"} {
		if got := DirScope(s, dir); got != "" {
			t.Errorf("%q as the default: %q", s, got)
		}
	}
	if DirScope(dir, filepath.Join(real, "other")) != want {
		t.Error("a directory that is not the default lost its scope")
	}
}

func TestAccount(t *testing.T) {
	t.Parallel()
	if Account("", "prod") != "prod" || Account("", "prod:claim") != "prod:claim" {
		t.Error("the default directory's accounts are not bare")
	}
	if got := Account("0123456789ab", "prod:claim"); got != "0123456789ab/prod:claim" {
		t.Errorf("scoped %q", got)
	}
	long := strings.Repeat("n", MaxNameBytes)
	for acct, ok := range map[string]bool{
		"prod": true, "0123456789ab/prod": true, "0123456789ab/prod:claim": true, "0123456789ab/" + long: true,
		"0123456789AB/prod": false, "0123456789a/prod": false, "0123456789ab/": false, "0123456789ab/a/b": false,
		"x/prod": false, "/prod": false, "0123456789abc/prod": false,
	} {
		if ValidAccount(acct) != ok {
			t.Errorf("ValidAccount(%.30q) = %v", acct, !ok)
		}
	}
	// A name can never be a scoped account: names refuse '/'.
	if ValidName("0123456789ab/prod") {
		t.Error("a name may contain '/'")
	}
	// Guard passes a scoped account through and refuses a malformed one.
	m := mapStore{}
	g := Guard(m, 0)
	if err := g.Set(context.Background(), "0123456789ab/prod", "s"); err != nil || m["0123456789ab/prod"] != "s" {
		t.Errorf("scoped set: %v %v", err, m)
	}
	if err := g.Set(context.Background(), "x/prod", "s"); err != ErrInvalidName {
		t.Errorf("malformed: %v", err)
	}
}

// A directory's scope is the same before and after it is created, whatever its name: an
// existing parent with upper-case letters (the reduced form of a missing child of a root or a
// volume), two missing levels, non-ASCII letters, a parent with no letters. Names are kept
// exactly as given, never folded.
func TestDirScopeStableAcrossCreation(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	real, _ := filepath.EvalSymlinks(base)
	parent := filepath.Join(real, "CldHome")
	digits := filepath.Join(real, "2026")
	for _, p := range []string{parent, digits} {
		if err := os.Mkdir(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{
		filepath.Join(parent, "Cfg"),
		filepath.Join(parent, "Two", "Levels"),
		filepath.Join(parent, "İx"),
		filepath.Join(parent, "\u212aelvin"), // KELVIN SIGN
		filepath.Join(digits, "Cfg"),
	} {
		before := DirScope(dir, "")
		sum := sha256.Sum256([]byte(dir))
		if before != hex.EncodeToString(sum[:6]) {
			t.Errorf("%q: scope %q is not of the path as given", dir, before)
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if after := DirScope(dir, ""); after != before {
			t.Errorf("%q: scope changed when created: %q then %q", dir, before, after)
		}
	}
	// Spellings that differ only in letter case keep different scopes, whether they are two
	// directories (a case-sensitive file system) or one (macOS by default, where creating cfg
	// finds Cfg): the scope is of the path as given, never folded. On Windows resolving the
	// existing part gives the spelling on disk (the contract's known limits), so two spellings
	// of one existing directory share its scope there.
	err := os.Mkdir(filepath.Join(parent, "cfg"), 0o700)
	if err != nil && !errors.Is(err, fs.ErrExist) {
		t.Fatal(err)
	}
	oneDir := err != nil
	same := DirScope(filepath.Join(parent, "Cfg"), "") == DirScope(filepath.Join(parent, "cfg"), "")
	if want := runtime.GOOS == "windows" && oneDir; same != want {
		t.Errorf("two spellings that differ by case (one directory: %v) share a scope: %v, want %v", oneDir, same, want)
	}
}
