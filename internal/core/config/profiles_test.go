package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private/privatetest"
)

// keyURL is a secret-less address for cloud.
func keyURL(cloud string) string { return "cloudinary://" + testKey + "@" + cloud }

func TestProfilesPath(t *testing.T) {
	t.Parallel()
	s := NewStore(env(map[string]string{"CLOUDINARY_HOME": "/h"}), "")
	if got := s.ProfilesPath(); got != filepath.Join("/h", "cld-profiles.json") {
		t.Errorf("ProfilesPath = %q", got)
	}
	if got := ProfilesPath(filepath.Join("/x", ".cloudinary-cli", "config.json")); got != filepath.Join("/x", ".cloudinary-cli", "cld-profiles.json") {
		t.Errorf("ProfilesPath = %q", got)
	}
	if ProfilesPath("") != "" {
		t.Error("empty config path gave a profiles path")
	}
	if p, err := LoadProfiles(""); err != nil || p.Exists || len(p.Names()) != 0 {
		t.Errorf("LoadProfiles(\"\") = %v %v", p, err)
	}
}

// Missing file or directory: an empty set, nothing created.
func TestLoadProfilesMissing(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	p, err := s.ReadProfiles()
	if err != nil || p.Exists || len(p.Names()) != 0 || p.Default() != "" {
		t.Fatalf("ReadProfiles: %+v %v", p, err)
	}
	if _, err := os.Stat(filepath.Dir(s.Path)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the directory was created: %v", err)
	}
}

// Round trip through UpdateProfiles: deterministic bytes, sorted names, two-space indent,
// trailing newline, no HTML escaping, no secret.
func TestProfilesRoundTrip(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	ctx := context.Background()
	err := s.UpdateProfiles(ctx, func(p *Profiles) (bool, error) {
		for _, n := range []string{"zeta", "alpha", "mid"} {
			if err := p.SetProfile(n, Profile{Address: keyURL(n) + "?secure=true&cname=a.example"}); err != nil {
				return false, err
			}
		}
		if !p.SetDefault("mid") {
			t.Error("SetDefault mid")
		}
		return true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `{
  "default": "mid",
  "profiles": {
    "alpha": {
      "address": "cloudinary://KEY987654321@alpha?secure=true&cname=a.example",
      "store": "keychain"
    },
    "mid": {
      "address": "cloudinary://KEY987654321@mid?secure=true&cname=a.example",
      "store": "keychain"
    },
    "zeta": {
      "address": "cloudinary://KEY987654321@zeta?secure=true&cname=a.example",
      "store": "keychain"
    }
  },
  "version": 1
}
`
	got := string(readFile(t, s.ProfilesPath()))
	if got != want {
		t.Fatalf("file:\n%s\nwant:\n%s", got, want)
	}
	p, err := s.ReadProfiles()
	if err != nil {
		t.Fatal(err)
	}
	if !p.Exists || p.Default() != "mid" || !slices.Equal(p.Names(), []string{"alpha", "mid", "zeta"}) {
		t.Errorf("read back: %v %q %q", p.Exists, p.Default(), p.Names())
	}
	if prof, ok := p.Get("alpha"); !ok || prof.Address != keyURL("alpha")+"?secure=true&cname=a.example" || prof.Store != StoreKeychain {
		t.Errorf("Get alpha: %+v %v", prof, ok)
	}
	if string(p.Bytes()) != want {
		t.Error("rewrite is not byte for byte the same")
	}
	// The old config file was not created.
	if _, err := os.Stat(s.Path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("config.json: %v", err)
	}
}

// Members this version does not know are kept on rewrite.
func TestProfilesKeepUnknownMembers(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	writeFile(t, s.ProfilesPath(), []byte(`{"version": 1, "future": {"x": [1, 2]}, "default": "a",
	 "profiles": {"a": {"address": "`+keyURL("a")+`", "store": "keychain", "note": "kept"}}}`), 0o600)
	if err := s.UpdateProfiles(context.Background(), func(p *Profiles) (bool, error) {
		return true, p.SetProfile("a", Profile{Address: keyURL("a2")})
	}); err != nil {
		t.Fatal(err)
	}
	got := string(readFile(t, s.ProfilesPath()))
	for _, w := range []string{`"future": {`, `"note": "kept"`, keyURL("a2"), `"default": "a"`} {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q in:\n%s", w, got)
		}
	}
}

func TestProfilesEdits(t *testing.T) {
	t.Parallel()
	p := newProfiles("x")
	if p.SetDefault("a") {
		t.Error("SetDefault of a missing profile")
	}
	if err := p.SetProfile("a", Profile{Address: keyURL("a")}); err != nil {
		t.Fatal(err)
	}
	if err := p.SetProfile("b", Profile{Address: keyURL("b"), Store: StoreKeychain}); err != nil {
		t.Fatal(err)
	}
	if !p.SetDefault("a") || p.Default() != "a" {
		t.Error("SetDefault a")
	}
	if !p.ClearDefault() || p.Default() != "" || p.ClearDefault() {
		t.Error("ClearDefault")
	}
	p.SetDefault("b")
	if !p.RemoveProfile("b") || p.Default() != "" {
		t.Error("removing the default did not clear it")
	}
	if p.RemoveProfile("b") {
		t.Error("removed twice")
	}
	if err := p.SetProfile("", Profile{Address: keyURL("a")}); err == nil {
		t.Error("empty name accepted")
	}
	if err := p.SetProfile("c", Profile{Address: keyURL("c"), Store: "file"}); err == nil {
		t.Error("store file accepted")
	}
	if !slices.Equal(p.Names(), []string{"a"}) {
		t.Errorf("names %q", p.Names())
	}
}

// No address with a secret is ever recorded, and no error quotes the address.
func TestProfilesRejectSecrets(t *testing.T) {
	t.Parallel()
	bad := []string{
		testURL("c"),
		"cloudinary://" + testKey + ":@c",
		keyURL("c") + "?api_secret=" + testSecret,
		"cloudinary://" + testKey + ":" + testSecret + "@c%zz",
		"https://" + testKey + "@c",
		"cloudinary://c",
		"cloudinary://" + testKey + "@",
		"",
		"not a url " + testKey,
	}
	for _, addr := range bad {
		p := newProfiles("x")
		err := p.SetProfile("n", Profile{Address: addr})
		if err == nil {
			t.Errorf("SetProfile accepted %q", addr)
			continue
		}
		var e *clierr.Error
		if !errors.As(err, &e) {
			t.Fatalf("%T", err)
		}
		assertNoSecret(t, e.Message+" "+e.Fix)
		if len(p.Names()) != 0 {
			t.Errorf("%q recorded", addr)
		}

		s := testStore(t)
		writeFile(t, s.ProfilesPath(), []byte(`{"version": 1, "default": "", "profiles": {"n": {"address": `+quoteName(addr)+`, "store": "keychain"}}}`), 0o600)
		_, err = s.ReadProfiles()
		e = assertCode(t, err, clierr.IO)
		if !strings.Contains(e.Message, s.ProfilesPath()) {
			t.Errorf("error does not name the file: %q", e.Message)
		}
	}
	if err := newProfiles("x").SetProfile("n", Profile{Address: keyURL("c") + "/dist?secure=true"}); err != nil {
		t.Errorf("good address refused: %v", err)
	}
}

func TestProfilesMalformed(t *testing.T) {
	t.Parallel()
	cases := []string{
		`{"version": 1, "profiles": broken`,
		`[]`,
		`null`,
		``,
		` `,
		`{}`,
		`{"version": "1", "profiles": {}}`,
		`{"version": 1, "default": 3, "profiles": {}}`,
		`{"version": 1, "profiles": []}`,
		`{"version": 1, "profiles": {"a": "` + keyURL("a") + `"}}`,
		`{"version": 1, "profiles": {"a": {"store": "keychain"}}}`,
		`{"version": 1, "profiles": {"a": {"address": "` + keyURL("a") + `"}}}`,
		`{"version": 1, "profiles": {"a": {"address": "` + keyURL("a") + `", "store": "file"}}}`,
		`{"version": 1, "profiles": {"a": {"address": 1, "store": "keychain"}}}`,
	}
	for _, content := range cases {
		s := testStore(t)
		dir := filepath.Dir(s.Path)
		writeFile(t, s.ProfilesPath(), []byte(content), 0o600)
		setTimes(t, dir)
		before := snapshot(t, dir)
		_, err := s.ReadProfiles()
		e := assertCode(t, err, clierr.IO)
		if !strings.Contains(e.Message, s.ProfilesPath()) {
			t.Errorf("%q: error does not name the file: %q", content, e.Message)
		}
		called := false
		err = s.UpdateProfiles(context.Background(), func(*Profiles) (bool, error) { called = true; return true, nil })
		_ = assertCode(t, err, clierr.IO)
		if called {
			t.Errorf("%q: fn called", content)
		}
		_ = os.Remove(s.Path + ".lock")
		if after := snapshot(t, dir); after != before {
			t.Errorf("%q: changed:\n%s\n%s", content, before, after)
		}
	}
}

func TestProfilesUnknownVersion(t *testing.T) {
	t.Parallel()
	for _, v := range []string{"2", "0", "1.5", "-1"} {
		s := testStore(t)
		writeFile(t, s.ProfilesPath(), []byte(`{"version": `+v+`, "profiles": {}}`), 0o600)
		_, err := s.ReadProfiles()
		e := assertCode(t, err, clierr.IO)
		if !strings.Contains(e.Message, "version "+v) || !strings.Contains(e.Message, s.ProfilesPath()) {
			t.Errorf("version %s: %q", v, e.Message)
		}
	}
}

// A default naming no profile is dropped on reading.
func TestProfilesDanglingDefault(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	writeFile(t, s.ProfilesPath(), []byte(`{"version": 1, "default": "gone", "profiles": {}}`), 0o600)
	p, err := s.ReadProfiles()
	if err != nil || p.Default() != "" {
		t.Fatalf("%q %v", p.Default(), err)
	}
}

// Reading leaves the file's bytes and time unchanged and creates no lock file.
func TestProfilesReadLeavesFilesAlone(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	dir := filepath.Dir(s.Path)
	writeFile(t, s.ProfilesPath(), []byte(`{"version": 1, "default": "a", "profiles": {"a": {"address": "`+keyURL("a")+`", "store": "keychain"}}}`), 0o600)
	setTimes(t, dir)
	before := snapshot(t, dir)
	for range 2 {
		if p, err := s.ReadProfiles(); err != nil || p.Default() != "a" {
			t.Fatalf("%v %v", p, err)
		}
	}
	if after := snapshot(t, dir); after != before {
		t.Errorf("changed:\n%s\n%s", before, after)
	}
	if _, err := os.Stat(s.Path + ".lock"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("lock file: %v", err)
	}
}

// An edit that reports no change, or fails, writes nothing.
func TestProfilesNoChangeWritesNothing(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	dir := filepath.Dir(s.Path)
	writeFile(t, s.ProfilesPath(), []byte(`{"version": 1, "default": "", "profiles": {}}`), 0o600)
	writeFile(t, s.Path+".lock", nil, 0o600)
	setTimes(t, dir)
	before := snapshot(t, dir)
	if err := s.UpdateProfiles(context.Background(), func(p *Profiles) (bool, error) {
		_ = p.SetProfile("a", Profile{Address: keyURL("a")})
		return false, nil
	}); err != nil {
		t.Fatal(err)
	}
	stop := errors.New("stop")
	if err := s.UpdateProfiles(context.Background(), func(p *Profiles) (bool, error) {
		_ = p.SetProfile("a", Profile{Address: keyURL("a")})
		return true, stop
	}); !errors.Is(err, stop) {
		t.Fatalf("fn error: %v", err)
	}
	if after := snapshot(t, dir); after != released(before) {
		t.Errorf("changed:\n%s\n%s", before, after)
	}
}

func TestProfilesMode(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	writeFile(t, s.ProfilesPath(), []byte(`{"version": 1, "profiles": {}}`), 0o644)
	if err := s.UpdateProfiles(context.Background(), func(p *Profiles) (bool, error) {
		return true, p.SetProfile("a", Profile{Address: keyURL("a")})
	}); err != nil {
		t.Fatal(err)
	}
	privatetest.File(t, s.ProfilesPath()) // an existing 0644 file is replaced by a private one
	s2 := testStore(t)
	if err := s2.UpdateProfiles(context.Background(), func(p *Profiles) (bool, error) {
		return true, p.SetProfile("a", Profile{Address: keyURL("a")})
	}); err != nil {
		t.Fatal(err)
	}
	privatetest.Dir(t, filepath.Dir(s2.Path))
	privatetest.File(t, s2.ProfilesPath())
}

// The profiles file is edited under config.json.lock: while another holder has it, an edit
// waits for the lock timeout and writes nothing.
func TestProfilesLockTimeout(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	dir := filepath.Dir(s.Path)
	writeFile(t, s.ProfilesPath(), []byte(`{"version": 1, "profiles": {}}`), 0o600)
	release := mustAcquireStore(t, s)
	defer func() { _ = release() }()
	setTimes(t, dir)
	before := snapshot(t, dir)
	var waited time.Duration
	s.sleep = func(d time.Duration) { waited += d }
	s.LockTimeout = 200 * time.Millisecond
	called := false
	err := s.UpdateProfiles(context.Background(), func(*Profiles) (bool, error) { called = true; return true, nil })
	e := assertCode(t, err, clierr.IO)
	if called || waited != 200*time.Millisecond || !strings.Contains(e.Message, s.Path) {
		t.Errorf("called %v, waited %v, %q", called, waited, e.Message)
	}
	if after := snapshot(t, dir); after != before {
		t.Errorf("changed:\n%s\n%s", before, after)
	}
}

// Updates re-read under the lock: a profile another process added survives.
func TestProfilesUpdateRereads(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	writeFile(t, s.ProfilesPath(), []byte(`{"version": 1, "profiles": {}}`), 0o600)
	if _, err := s.ReadProfiles(); err != nil {
		t.Fatal(err)
	}
	writeFile(t, s.ProfilesPath(), []byte(`{"version": 1, "profiles": {"other": {"address": "`+keyURL("o")+`", "store": "keychain"}}}`), 0o600)
	if err := s.UpdateProfiles(context.Background(), func(p *Profiles) (bool, error) {
		return true, p.SetProfile("a", Profile{Address: keyURL("a")})
	}); err != nil {
		t.Fatal(err)
	}
	p, err := s.ReadProfiles()
	if err != nil || !slices.Equal(p.Names(), []string{"a", "other"}) {
		t.Errorf("%q %v", p.Names(), err)
	}
}

// 20 writers in goroutines, each with its own Store, half editing the profiles file alone and
// half moving a name between the two files under one lock; nothing is lost. The waits are the
// lock's real 50 ms polls, bounded by the lock timeout; no test sleeps.
func TestProfilesConcurrentEdits(t *testing.T) {
	t.Parallel()
	home := filepath.Join(t.TempDir(), "home")
	const n = 20
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := NewStore(env(map[string]string{"CLOUDINARY_HOME": home}), "")
			s.LockTimeout = 30 * time.Second
			name := fmt.Sprintf("p%02d", i)
			if i%2 == 0 {
				errs <- s.UpdateProfiles(context.Background(), func(p *Profiles) (bool, error) {
					return true, p.SetProfile(name, Profile{Address: keyURL(name)})
				})
				return
			}
			errs <- s.UpdateBoth(context.Background(), func(d *Doc, p *Profiles) (bool, bool, error) {
				d.Set(name+"-file", testURL(name))
				return true, true, p.SetProfile(name, Profile{Address: keyURL(name)})
			})
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	s := NewStore(env(map[string]string{"CLOUDINARY_HOME": home}), "")
	p, err := s.ReadProfiles()
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for i := range n {
		want = append(want, fmt.Sprintf("p%02d", i))
	}
	if !slices.Equal(p.Names(), want) {
		t.Errorf("profiles %q", p.Names())
	}
	d, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Names()) != n/2 {
		t.Errorf("config names %q", d.Names())
	}
}

// UpdateBoth moves a name from one file to the other in one lock acquisition, and writes only
// what changed.
func TestUpdateBothMoves(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	ctx := context.Background()
	writeFile(t, s.Path, []byte(`{"a": "`+testURL("a")+`"}`), 0o600)
	// File to keychain.
	if err := s.UpdateBoth(ctx, func(d *Doc, p *Profiles) (bool, bool, error) {
		d.Remove("a")
		return true, true, p.SetProfile("a", Profile{Address: keyURL("a")})
	}); err != nil {
		t.Fatal(err)
	}
	d, _ := s.Read()
	p, _ := s.ReadProfiles()
	if len(d.Names()) != 0 || !slices.Equal(p.Names(), []string{"a"}) {
		t.Fatalf("after move to keychain: %q %q", d.Names(), p.Names())
	}
	if strings.Contains(string(readFile(t, s.ProfilesPath())), testSecret) {
		t.Error("the profiles file holds the secret")
	}
	// Keychain to file.
	if err := s.UpdateBoth(ctx, func(d *Doc, p *Profiles) (bool, bool, error) {
		p.RemoveProfile("a")
		d.Set("a", testURL("a"))
		return true, true, nil
	}); err != nil {
		t.Fatal(err)
	}
	d, _ = s.Read()
	p, _ = s.ReadProfiles()
	if !slices.Equal(d.Names(), []string{"a"}) || len(p.Names()) != 0 {
		t.Fatalf("after move to file: %q %q", d.Names(), p.Names())
	}
	// Only the profiles file changes when only it is reported changed.
	dir := filepath.Dir(s.Path)
	setTimes(t, dir)
	cfgBefore := snapshotFile(t, s.Path)
	if err := s.UpdateBoth(ctx, func(d *Doc, p *Profiles) (bool, bool, error) {
		d.Set("ignored", testURL("x")) // not reported, not written
		return false, true, p.SetProfile("b", Profile{Address: keyURL("b")})
	}); err != nil {
		t.Fatal(err)
	}
	if snapshotFile(t, s.Path) != cfgBefore {
		t.Error("config.json was rewritten")
	}
}

// When a write fails part way, the order keeps a moved name in at least one file: an edit that
// removes a profile writes config.json first, so a failure there leaves the profile in place.
func TestUpdateBothOrder(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	ctx := context.Background()
	if err := s.UpdateProfiles(ctx, func(p *Profiles) (bool, error) {
		return true, p.SetProfile("a", Profile{Address: keyURL("a")})
	}); err != nil {
		t.Fatal(err)
	}
	var renamed []string
	s.rename = func(oldpath, newpath string) error {
		renamed = append(renamed, filepath.Base(newpath))
		if len(renamed) == 1 {
			return errors.New("disk full")
		}
		return os.Rename(oldpath, newpath)
	}
	err := s.UpdateBoth(ctx, func(d *Doc, p *Profiles) (bool, bool, error) {
		p.RemoveProfile("a")
		d.Set("a", testURL("a"))
		return true, true, nil
	})
	_ = assertCode(t, err, clierr.IO)
	if !slices.Equal(renamed, []string{FileName}) {
		t.Errorf("renamed %q, want config.json first and nothing after its failure", renamed)
	}
	if p, _ := s.ReadProfiles(); !slices.Equal(p.Names(), []string{"a"}) {
		t.Errorf("profile lost: %q", p.Names())
	}

	// Adding a profile writes the profiles file first.
	renamed = nil
	err = s.UpdateBoth(ctx, func(d *Doc, p *Profiles) (bool, bool, error) {
		d.Set("x", testURL("x"))
		return true, true, p.SetProfile("b", Profile{Address: keyURL("b")})
	})
	_ = assertCode(t, err, clierr.IO)
	if !slices.Equal(renamed, []string{ProfilesFileName}) {
		t.Errorf("renamed %q, want the profiles file first", renamed)
	}
}

func snapshotFile(t *testing.T, path string) string {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%v %d %d %s", info.Mode(), info.Size(), info.ModTime().UnixNano(), readFile(t, path))
}
