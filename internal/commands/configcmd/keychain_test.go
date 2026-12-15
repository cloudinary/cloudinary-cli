package configcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain/keychaintest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private/privatetest"
)

// `cld config` with the keychain store, against
// keychaintest.Fake behind keychain.Guard with a short limit, as keychain.System wraps the
// library. No test touches a real keychain.

// kcLimit is Guard's limit for a keychain that never answers: the outcome does not depend on
// it, only how long the test waits. kcNoLimit is the limit for one that answers, which must
// never fire: a fake answers at once, but on a loaded machine its goroutine can wait longer
// than kcLimit for a CPU, and the call would then end as a timeout.
//
// kcWaitBound is how long a command may take when the keychain never answers: one kcLimit,
// plus 1.5 s for a loaded machine to schedule the run. The call counts prove the keychain is
// waited on once; this bound proves the command then returns, and catches an extra wait of 2 s
// or more with 0.5 s to spare. A bound of kcLimit + 1 s failed once in 2,400 loaded runs.
const (
	kcLimit     = 100 * time.Millisecond
	kcNoLimit   = time.Hour
	kcWaitBound = kcLimit + 1500*time.Millisecond
)

// perCallGuard is a keychain behind keychain.Guard whose limit is chosen at each call: kcLimit
// for a call that never answers (silent reports which), kcNoLimit for one that answers, so no
// answering call can end as a timeout on a loaded machine.
type perCallGuard struct {
	short, long keychain.Store
	silent      func(op string) bool
}

// guardPerCall wraps inner in Guard twice, with kcLimit and kcNoLimit, choosing by silent.
func guardPerCall(inner keychain.Store, silent func(op string) bool) perCallGuard {
	return perCallGuard{short: keychain.Guard(inner, kcLimit), long: keychain.Guard(inner, kcNoLimit), silent: silent}
}

func (g perCallGuard) pick(op string) keychain.Store {
	if g.silent(op) {
		return g.short
	}
	return g.long
}

func (g perCallGuard) Get(ctx context.Context, name string) (string, error) {
	return g.pick("Get").Get(ctx, name)
}

func (g perCallGuard) Set(ctx context.Context, name, secret string) error {
	return g.pick("Set").Set(ctx, name, secret)
}

func (g perCallGuard) Delete(ctx context.Context, name string) error {
	return g.pick("Delete").Delete(ctx, name)
}

// kcAddressB is keyB's address for kccloud without its secret, as cld-profiles.json holds it.
const kcAddressB = "cloudinary://" + keyB + "@kccloud"

// keychain gives the run a keychain: f behind Guard, usable or not as KeychainAvailable says.
// The Guard's limit is kcLimit while f is in Hang mode, decided at each call, so f may be put
// in Hang mode before or after.
func (e *env) keychain(f *keychaintest.Fake, usable bool) *keychaintest.Fake {
	e.rc.Keychain = guardPerCall(f, func(string) bool { return f.Hangs() })
	e.rc.KeychainAvailable = func() bool { return usable }
	return f
}

func (e *env) profilesPath() string { return filepath.Join(e.dir, "cld-profiles.json") }

// profiles returns cld-profiles.json parsed, or nil when there is none.
func (e *env) profiles() map[string]any {
	e.t.Helper()
	data, err := os.ReadFile(e.profilesPath())
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		e.t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		e.t.Fatalf("cld-profiles.json %q: %v", data, err)
	}
	return m
}

// profileNames returns the names in cld-profiles.json and its default.
func (e *env) profileNames() (names []string, def string) {
	e.t.Helper()
	m := e.profiles()
	if m == nil {
		return nil, ""
	}
	for n := range m["profiles"].(map[string]any) {
		names = append(names, n)
	}
	def, _ = m["default"].(string)
	return names, def
}

// writeProfiles writes cld-profiles.json with keychain configurations names (each kcAddressB)
// and the default def.
func (e *env) writeProfiles(def string, names ...string) {
	e.t.Helper()
	profs := map[string]any{}
	for _, n := range names {
		profs[n] = map[string]any{"address": kcAddressB, "store": "keychain"}
	}
	data, _ := json.Marshal(map[string]any{"version": 1, "default": def, "profiles": profs})
	if err := os.MkdirAll(e.dir, 0o700); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(e.profilesPath(), data, 0o600); err != nil {
		e.t.Fatal(err)
	}
}

// oldFile returns config.json parsed, or nil when there is none.
func (e *env) oldFile() map[string]any {
	e.t.Helper()
	data, err := os.ReadFile(e.path)
	if os.IsNotExist(err) {
		return nil
	}
	var m map[string]any
	if err != nil || json.Unmarshal(data, &m) != nil {
		e.t.Fatalf("config.json %q: %v", data, err)
	}
	return m
}

// filesWith returns the files under the home directory holding s.
func (e *env) filesWith(s string) []string {
	e.t.Helper()
	var out []string
	_ = filepath.Walk(e.rc.HomeDir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			if data, _ := os.ReadFile(p); bytes.Contains(data, []byte(s)) {
				out = append(out, p)
			}
		}
		return nil
	})
	return out
}

func storeOpts(name, address, store string) *Options {
	o := saveOpts(name, address)
	if store != "" {
		o.Store, o.StoreSet = store, true
	}
	return o
}

func fallbackText(path string) string {
	return "No keychain is available here, so the secret was saved in " + path +
		". Pass --store file to choose that, or --store keychain to require the keychain."
}

// A save with no --store and a usable keychain: the secret in the keychain (read back), the
// record without it in cld-profiles.json, no config.json, no file holding the secret,
// and the first configuration becomes the default.
func TestKeychainSaveDefault(t *testing.T) {
	e := newEnv(t, nil)
	f := e.keychain(keychaintest.New(), true)
	res, err := e.run(saveOpts("prod", urlNew))
	if err != nil {
		t.Fatal(err)
	}
	r := res.Object
	if get(t, r, "store") != "keychain" || get(t, r, "action") != "saved" || get(t, r, "default") != "made" || len(res.Warnings) != 0 {
		t.Errorf("%v %q", r, res.Warnings)
	}
	if res.Outcome != "Saved newcloud as prod, with the secret in the keychain; it is now the default." {
		t.Errorf("outcome %q", res.Outcome)
	}
	if s, ok := f.Secret("prod"); !ok || s != secretNew {
		t.Errorf("the keychain holds %v", ok)
	}
	if len(e.api.reqs) != 1 {
		t.Errorf("the save was not checked first: %d requests", len(e.api.reqs))
	}
	m := e.profiles()
	prof := m["profiles"].(map[string]any)["prod"].(map[string]any)
	if prof["address"] != "cloudinary://999988887777666@newcloud" || prof["store"] != "keychain" || m["default"] != "prod" {
		t.Errorf("cld-profiles.json %v", m)
	}
	if e.oldFile() != nil {
		t.Errorf("config.json was written")
	}
	privatetest.File(t, e.profilesPath())
	if got := e.filesWith(secretNew); len(got) != 0 {
		t.Errorf("files hold the secret: %v", got)
	}
	// A second save is not the default and gets the tip.
	res, err = e.run(saveOpts("staging", urlB))
	if err != nil || get(t, res.Object, "default") != "no" || len(res.Tips) != 1 {
		t.Errorf("second: %v %v", res.Object, err)
	}
	if got := e.filesWith(secretB); len(got) != 0 {
		t.Errorf("files hold the second secret: %v", got)
	}
}

// With no usable keychain, or one that is absent, locked or silent when asked, a save with no
// --store goes to the old file with the contract's warning naming the real path.
func TestKeychainSaveFallsBack(t *testing.T) {
	for _, c := range []struct {
		name   string
		fake   func() *keychaintest.Fake
		usable bool
		why    string // "" for the contract's no-keychain sentence
		remain bool   // a warning that an entry may remain
	}{
		{"no keychain", func() *keychaintest.Fake { return keychaintest.New() }, false, "", false},
		{"unavailable when asked", func() *keychaintest.Fake { return keychaintest.New().FailWith(keychain.ErrUnavailable) }, true, "", false},
		{"refuses", func() *keychaintest.Fake { return keychaintest.New().FailWith(errors.New("locked")) }, true, "it refused or failed", false},
		{"never answers", func() *keychaintest.Fake { return keychaintest.New().Hang() }, true, "it did not answer", true},
		{"hostile", func() *keychaintest.Fake { return keychaintest.New().Hostile() }, true, "it refused or failed", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, nil)
			f := e.keychain(c.fake(), c.usable)
			if !c.usable {
				f.FailIfCalled(t)
			}
			start := time.Now()
			res, err := e.run(saveOpts("prod", urlNew))
			// A keychain that never answers is waited on once (one call reaches it), and the
			// command returns within kcWaitBound. Nothing waits in the other cases.
			if d := time.Since(start); f.Hangs() && (f.Calls() != 1 || d > kcWaitBound) {
				t.Errorf("%d keychain calls, want 1; took %v, want under %v", f.Calls(), d, kcWaitBound)
			}
			if err != nil {
				t.Fatal(err)
			}
			want := []string{fallbackText(e.path)}
			if c.why != "" {
				want[0] = "The keychain could not be used (" + c.why + "), so the secret was saved in " + e.path +
					". Pass --store file to choose that, or --store keychain to require the keychain."
			}
			if c.remain {
				want = append(want, `The secret of prod may remain in a keychain: the keychain did not answer, and may still store it. Delete the entry for service "cld", account "prod" with the system's keychain tool.`)
			}
			if get(t, res.Object, "store") != "file" || get(t, res.Object, "action") != "saved" ||
				strings.Join(res.Warnings, "\n") != strings.Join(want, "\n") {
				t.Errorf("%v\n%q\nwant %q", res.Object, res.Warnings, want)
			}
			if e.oldFile()["prod"] != urlNew || e.profiles() != nil {
				t.Errorf("config.json %v, cld-profiles.json %v", e.oldFile(), e.profiles())
			}
			if len(e.api.reqs) != 1 {
				t.Errorf("%d checks, want one", len(e.api.reqs))
			}
		})
	}
	// Saving the address the file already holds saves nothing, so there is no warning.
	e := newEnv(t, nil)
	e.write(`{"prod": "` + urlNew + `"}`)
	e.keychain(keychaintest.New(), false).FailIfCalled(t)
	res, err := e.run(saveOpts("prod", urlNew))
	if err != nil || get(t, res.Object, "action") != "unchanged" || len(res.Warnings) != 0 {
		t.Errorf("unchanged: %v %q %v", res.Object, res.Warnings, err)
	}
	// --store file: no warning, no keychain call.
	e = newEnv(t, nil)
	e.keychain(keychaintest.New(), true).FailIfCalled(t)
	res, err = e.run(storeOpts("prod", urlNew, "file"))
	if err != nil || len(res.Warnings) != 0 || get(t, res.Object, "store") != "file" || e.oldFile()["prod"] != urlNew {
		t.Errorf("--store file: %v %q %v", res.Object, res.Warnings, err)
	}
}

// The contract's error table for --store keychain, and the read-back row with no --store:
// each fails with its code and fix, and saves nothing, in the keychain or in either file.
func TestKeychainSaveErrors(t *testing.T) {
	for _, c := range []struct {
		name   string
		fake   func() *keychaintest.Fake
		usable bool
		store  string
		code   clierr.Code
		fix    string
	}{
		{"--store keychain, none usable", func() *keychaintest.Fake { return keychaintest.New() }, false, "keychain", clierr.IO, "--store file"},
		{"--store keychain, unavailable when asked", func() *keychaintest.Fake { return keychaintest.New().FailWith(keychain.ErrUnavailable) }, true, "keychain", clierr.IO, "--store file"},
		{"--store keychain, no answer", func() *keychaintest.Fake { return keychaintest.New().Hang() }, true, "keychain", clierr.Timeout, "Unlock the keychain"},
		{"--store keychain, refuses", func() *keychaintest.Fake { return keychaintest.New().FailWith(errors.New("refused")) }, true, "keychain", clierr.IO, "--store file"},
		{"--store keychain, hostile", func() *keychaintest.Fake { return keychaintest.New().Hostile() }, true, "keychain", clierr.IO, "--store file"},
		{"--store keychain, wrong read-back", func() *keychaintest.Fake { return keychaintest.New().WrongReadBack() }, true, "keychain", clierr.IO, "Run again"},
		{"default, wrong read-back", func() *keychaintest.Fake { return keychaintest.New().WrongReadBack() }, true, "", clierr.IO, "--store file"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, nil)
			f := e.keychain(c.fake(), c.usable)
			if !c.usable {
				f.FailIfCalled(t)
			}
			start := time.Now()
			_, err := e.run(storeOpts("prod", urlNew, c.store))
			// A keychain that never answers is waited on once (one call reaches it), and the
			// command returns within kcWaitBound. Nothing waits in the other cases.
			if d := time.Since(start); f.Hangs() && (f.Calls() != 1 || d > kcWaitBound) {
				t.Errorf("%d keychain calls, want 1; took %v, want under %v", f.Calls(), d, kcWaitBound)
			}
			ce := checkCode(t, err, c.code, c.fix)
			if strings.Contains(ce.Message, "org.freedesktop") || strings.Contains(ce.Message, "security") {
				t.Errorf("system text in %q", ce.Message)
			}
			// The lock file may exist (the keychain is called under the lock); neither file.
			if e.oldFile() != nil || e.profiles() != nil {
				t.Errorf("a file was written")
			}
			if f.Len() != 0 {
				t.Errorf("an entry was left in the keychain")
			}
		})
	}
}

// The limits apply to the keychain store only, before anything is called: a name outside the
// accepted characters or a secret over 2,048 bytes is USAGE naming --store file; the file store
// takes both.
func TestKeychainSaveLimits(t *testing.T) {
	long := "cloudinary://" + keyA + ":" + strings.Repeat("s", 2049) + "@demo"
	for _, c := range []struct{ name, address string }{{"my prod", urlNew}, {"prod/1", urlNew}, {"prod", long}} {
		for _, store := range []string{"", "keychain"} {
			e := newEnv(t, nil)
			e.keychain(keychaintest.New(), true).FailIfCalled(t)
			_, err := e.run(storeOpts(c.name, c.address, store))
			assertCode(t, err, clierr.Usage, "--store file")
			if len(e.api.reqs) != 0 {
				t.Errorf("%q: checked with the service before refusing", c.name)
			}
		}
		e := newEnv(t, nil)
		e.keychain(keychaintest.New(), true).FailIfCalled(t)
		if _, err := e.run(storeOpts(c.name, c.address, "file")); err != nil {
			t.Errorf("%q --store file: %v", c.name, err)
		}
	}
}

func TestKeychainStoreFlag(t *testing.T) {
	e := newEnv(t, nil)
	e.keychain(keychaintest.New(), true).FailIfCalled(t)
	_, err := e.run(storeOpts("prod", urlNew, "vault"))
	ce := checkCode(t, err, clierr.Usage, "--store keychain", "--store file")
	if strings.Contains(ce.Message, "vault") {
		t.Errorf("the value is echoed: %q", ce.Message)
	}
	o := newOpts()
	o.List, o.Store, o.StoreSet = true, "file", true
	_, err = e.run(o)
	assertCode(t, err, clierr.Usage, "-n")
	o, args := parse(t, "--store", "file")
	if !o.StoreSet || o.Store != "file" || len(args) != 0 {
		t.Errorf("parsed %+v", o)
	}
}

// --dry-run calls nothing in the keychain, writes nothing and says which store it would use.
func TestKeychainSaveDryRun(t *testing.T) {
	for _, usable := range []bool{true, false} {
		e := newEnv(t, nil)
		e.keychain(keychaintest.New(), usable).FailIfCalled(t)
		e.rc.Options.DryRun = true
		res, err := e.run(saveOpts("prod", urlNew))
		if err != nil {
			t.Fatal(err)
		}
		want := map[bool]string{true: "keychain", false: "file"}[usable]
		if get(t, res.Object, "store") != want || get(t, res.Object, "action") != "would save" || !res.DryRun {
			t.Errorf("usable %v: %v", usable, res.Object)
		}
		if !usable && (len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "would be saved in "+e.path)) {
			t.Errorf("dry-run warnings %q", res.Warnings)
		}
		if _, err := os.Stat(e.dir); !os.IsNotExist(err) || len(e.api.reqs) != 0 {
			t.Errorf("a dry run wrote or asked")
		}
	}
	e := newEnv(t, nil)
	e.write(`{"old": "` + urlA + `"}`)
	e.writeProfiles("kc", "kc")
	before := e.snapshot()
	e.keychain(keychaintest.New(), true).FailIfCalled(t)
	e.rc.Options.DryRun = true
	for _, o := range []*Options{removeOpts("kc"), removeOpts("old"), storeOpts("kc", urlNew, "file"), storeOpts("old", urlNew, "keychain"),
		newOpts().with(func(o *Options) { o.Default, o.DefaultSet = "old", true }),
		newOpts().with(func(o *Options) { o.UnsetDefault = true })} {
		if _, err := e.run(o); err != nil {
			t.Errorf("%+v: %v", o, err)
		}
	}
	if e.snapshot() != before {
		t.Errorf("a dry run changed the directory")
	}
}

// -ls, -s and bare config never call the keychain; every row and view says its store.
func TestKeychainReadsNeverCall(t *testing.T) {
	e := newEnv(t, map[string]string{"CLOUDINARY_URL": urlEnv})
	e.write(`{"old": "` + urlA + `", "__default__": "old"}`)
	e.writeProfiles("kc", "kc", "kc2")
	before := e.snapshot()
	e.keychain(keychaintest.New(), true).FailIfCalled(t)

	res, err := e.run(&Options{List: true})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range res.Records {
		got = append(got, get(t, r, "name").(string)+"/"+get(t, r, "store").(string)+"/"+
			map[bool]string{true: "default", false: "-"}[get(t, r, "default").(bool)]+"/"+
			map[bool]string{true: "active", false: "-"}[get(t, r, "active").(bool)])
		if !slicesEqual(r.Names(), listFields()) {
			t.Errorf("row fields %q", r.Names())
		}
	}
	want := []string{"(environment)//-/-", "old/file/-/-", "kc/keychain/default/active", "kc2/keychain/-/-"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("rows %q\nwant %q", got, want)
	}
	if res.Outcome != "3 saved configurations; the default is kc; in use: kc." {
		t.Errorf("outcome %q", res.Outcome)
	}

	res, err = e.run(newOpts().with(func(o *Options) { o.Show, o.ShowSet = "kc2", true }))
	if err != nil || get(t, res.Object, "store") != "keychain" || get(t, res.Object, "api_secret") != HiddenSecret ||
		get(t, res.Object, "api_key") != keyB || get(t, res.Object, "cloud_name") != "kccloud" {
		t.Errorf("-s kc2: %v %v", res.Object, err)
	}

	res, err = e.run(newOpts())
	if err != nil || get(t, res.Object, "name") != "kc" || get(t, res.Object, "store") != "keychain" ||
		get(t, res.Object, "default") != true || get(t, res.Object, "active") != true {
		t.Errorf("bare config: %v %v", res.Object, err)
	}
	e.rc.ResetLazy()
	e.rc.Options.Profile = "old"
	res, err = e.run(newOpts())
	if err != nil || get(t, res.Object, "store") != "file" || get(t, res.Object, "default") != false {
		t.Errorf("--profile old: %v %v", res.Object, err)
	}
	e.rc.ResetLazy()
	e.rc.Options.Profile = ""
	e.rc.CredentialsURL = urlCLI
	res, err = e.run(newOpts())
	if err != nil || get(t, res.Object, "store") != "" {
		t.Errorf("-c: %v %v", res.Object, err)
	}
	if e.snapshot() != before {
		t.Errorf("a read changed the directory")
	}
}

// A cld-profiles.json that cannot be read: -ls still lists the old file with a warning; a
// write fails IO and changes nothing.
func TestKeychainBrokenProfilesFile(t *testing.T) {
	e := newEnv(t, nil)
	e.write(`{"old": "` + urlA + `"}`)
	if err := os.WriteFile(e.profilesPath(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := e.snapshot()
	e.keychain(keychaintest.New(), true).FailIfCalled(t)
	res, err := e.run(&Options{List: true})
	if err != nil || len(res.Records) != 1 || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "cld-profiles.json") {
		t.Errorf("-ls: %v %q %v", res.Records, res.Warnings, err)
	}
	for _, o := range []*Options{storeOpts("x", urlNew, "file"), saveOpts("x", urlNew), removeOpts("old")} {
		o.NoCheck = true
		e.rc.Options.Yes = true
		_, err := e.run(o)
		assertCode(t, err, clierr.IO, "cld-profiles.json")
	}
	if e.snapshot() != before {
		t.Errorf("the directory changed")
	}
}

// Names are unique across stores: saving a name that is in the other store asks (off a terminal,
// --yes), then leaves exactly one copy, in the new place; the default follows it.
func TestKeychainMoveFileToKeychain(t *testing.T) {
	e := newEnv(t, nil)
	e.write(`{"prod": "` + urlA + `", "__default__": "prod", "other": "` + urlB + `"}`)
	before := e.snapshot()
	f := e.keychain(keychaintest.New(), true)
	// A move is an explicit --store (spec, Assumptions).
	_, err := e.run(storeOpts("prod", urlNew, "keychain"))
	assertCode(t, err, clierr.Usage, "--yes")
	if e.snapshot() != before || f.Calls() != 0 || len(e.api.reqs) != 0 {
		t.Fatalf("an unconfirmed move changed something")
	}
	e.rc.Options.Yes = true
	res, err := e.run(storeOpts("prod", urlNew, "keychain"))
	if err != nil || get(t, res.Object, "action") != "replaced" || get(t, res.Object, "store") != "keychain" ||
		get(t, res.Object, "default") != "already" {
		t.Fatalf("%v %v", res.Object, err)
	}
	old := e.oldFile()
	if _, ok := old["prod"]; ok || old["__default__"] != nil || old["other"] != urlB {
		t.Errorf("config.json %v", old)
	}
	names, def := e.profileNames()
	if strings.Join(names, ",") != "prod" || def != "prod" {
		t.Errorf("cld-profiles.json %v default %q", names, def)
	}
	if s, _ := f.Secret("prod"); s != secretNew || len(e.filesWith(secretNew)) != 0 || len(e.filesWith(secretA)) != 0 {
		t.Errorf("not exactly one copy")
	}
}

func TestKeychainMoveKeychainToFile(t *testing.T) {
	e := newEnv(t, nil)
	e.writeProfiles("kc", "kc")
	f := e.keychain(keychaintest.New(), true)
	f.Put("kc", secretB)
	e.rc.Options.Yes = true
	res, err := e.run(storeOpts("kc", urlNew, "file"))
	if err != nil || get(t, res.Object, "action") != "replaced" || get(t, res.Object, "store") != "file" ||
		get(t, res.Object, "default") != "already" || len(res.Warnings) != 0 {
		t.Fatalf("%v %q %v", res.Object, res.Warnings, err)
	}
	if names, def := e.profileNames(); len(names) != 0 || def != "" {
		t.Errorf("cld-profiles.json still has %v default %q", names, def)
	}
	if old := e.oldFile(); old["kc"] != urlNew || old["__default__"] != "kc" {
		t.Errorf("config.json %v", old)
	}
	if f.Len() != 0 {
		t.Errorf("the keychain entry was not deleted")
	}
	// The keychain cannot delete: the move is done, with a warning that the secret may remain.
	e = newEnv(t, nil)
	e.writeProfiles("", "kc")
	e.keychain(keychaintest.New().FailWith(keychain.ErrUnavailable), true)
	e.rc.Options.Yes = true
	res, err = e.run(storeOpts("kc", urlNew, "file"))
	if err != nil || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "may remain in a keychain") ||
		!strings.Contains(res.Warnings[0], `account "kc"`) {
		t.Errorf("%q %v", res.Warnings, err)
	}
}

// Saving to the keychain over a keychain name replaces its secret, after confirmation.
func TestKeychainReplace(t *testing.T) {
	e := newEnv(t, nil)
	e.writeProfiles("", "kc")
	f := e.keychain(keychaintest.New(), true)
	f.Put("kc", secretB)
	_, err := e.run(saveOpts("kc", urlNew))
	assertCode(t, err, clierr.Usage, "--yes")
	if s, _ := f.Secret("kc"); s != secretB {
		t.Errorf("replaced without confirmation")
	}
	e.rc.Options.Yes = true
	res, err := e.run(saveOpts("kc", urlNew))
	if err != nil || get(t, res.Object, "action") != "replaced" {
		t.Fatalf("%v %v", res.Object, err)
	}
	if s, _ := f.Secret("kc"); s != secretNew {
		t.Errorf("secret not replaced")
	}
	if m := e.profiles(); m["profiles"].(map[string]any)["kc"].(map[string]any)["address"] != "cloudinary://999988887777666@newcloud" {
		t.Errorf("record %v", m)
	}
}

// failRename makes the rename onto the file named base fail.
func (e *env) failRename(base string) func(*config.Store) {
	return func(s *config.Store) {
		s.SetRename(func(oldpath, newpath string) error {
			if filepath.Base(newpath) == base {
				return errors.New("rename refused by the test")
			}
			return os.Rename(oldpath, newpath)
		})
	}
}

// (a) Replacing a keychain configuration when cld-profiles.json cannot be written: the old
// address and the old secret are both intact. A new name whose record cannot be written leaves
// no entry.
func TestKeychainReplaceRecordFails(t *testing.T) {
	e := newEnv(t, nil)
	e.writeProfiles("kc", "kc")
	before := e.profiles()
	f := e.keychain(keychaintest.New(), true)
	f.Put("kc", secretB)
	e.rc.Options.Yes = true
	o := saveOpts("kc", urlNew)
	o.storeHook = e.failRename("cld-profiles.json")
	_, err := e.run(o)
	assertCode(t, err, clierr.IO)
	if s, _ := f.Secret("kc"); s != secretB {
		t.Errorf("the old secret was not put back")
	}
	if got := e.profiles(); fmt.Sprint(got) != fmt.Sprint(before) {
		t.Errorf("record %v, was %v", got, before)
	}
	o = saveOpts("fresh", urlNew)
	o.storeHook = e.failRename("cld-profiles.json")
	_, err = e.run(o)
	assertCode(t, err, clierr.IO)
	if _, ok := f.Secret("fresh"); ok {
		t.Errorf("an entry was left with no record")
	}
}

// (b) Moving a file configuration to the keychain when the second write (config.json) fails:
// cld-profiles.json already names it, so the entry stays, and the configuration still resolves
// and works, as the default it was. When the first write fails, nothing changes and the file
// configuration still works.
func TestKeychainMoveSecondWriteFails(t *testing.T) {
	e := newEnv(t, nil)
	e.write(`{"prod": "` + urlA + `", "__default__": "prod"}`)
	f := e.keychain(keychaintest.New(), true)
	e.rc.Options.Yes = true
	o := storeOpts("prod", urlNew, "keychain")
	o.storeHook = e.failRename("config.json")
	_, err := e.run(o)
	assertCode(t, err, clierr.IO)
	if s, ok := f.Secret("prod"); !ok || s != secretNew {
		t.Fatalf("the entry named by cld-profiles.json was removed")
	}
	if names, def := e.profileNames(); strings.Join(names, ",") != "prod" || def != "prod" {
		t.Errorf("cld-profiles.json %v %q", names, def)
	}
	e.rc.ResetLazy()
	creds, err := e.rc.Credentials()
	if err != nil || creds.APISecret != secretNew || creds.Keychain != "prod" {
		t.Errorf("it does not resolve: %q %v", creds.Keychain, err)
	}

	e = newEnv(t, nil)
	e.write(`{"prod": "` + urlA + `", "__default__": "prod"}`)
	f = e.keychain(keychaintest.New(), true)
	e.rc.Options.Yes = true
	o = storeOpts("prod", urlNew, "keychain")
	o.storeHook = e.failRename("cld-profiles.json")
	_, err = e.run(o)
	assertCode(t, err, clierr.IO)
	if f.Len() != 0 || e.oldFile()["prod"] != urlA || e.profiles() != nil {
		t.Errorf("not as before: %d entries, %v", f.Len(), e.oldFile())
	}
	e.rc.ResetLazy()
	if creds, err := e.rc.Credentials(); err != nil || creds.APISecret != secretA {
		t.Errorf("the file configuration no longer resolves: %v", err)
	}
}

// onceWrong is a keychain whose first Set stores a wrong value, as a keychain that reports
// success and stores something else would; later calls work.
type onceWrong struct {
	*keychaintest.Fake
	sets int
}

func (w *onceWrong) Set(ctx context.Context, name, secret string) error {
	w.sets++
	if w.sets == 1 {
		secret = "wrong-" + secret
	}
	return w.Fake.Set(ctx, name, secret)
}

// (c) A read-back that differs over an existing keychain configuration: the old secret is put
// back, the record is intact, and the message says so. Over a new name, the wrong value is
// deleted and the message claims no restore.
func TestKeychainMismatchRestores(t *testing.T) {
	e := newEnv(t, nil)
	e.writeProfiles("kc", "kc")
	before := e.profiles()
	f := keychaintest.New()
	f.Put("kc", secretB)
	e.rc.Keychain = keychain.Guard(&onceWrong{Fake: f}, kcNoLimit)
	e.rc.KeychainAvailable = func() bool { return true }
	e.rc.Options.Yes = true
	_, err := e.run(saveOpts("kc", urlNew))
	ce := checkCode(t, err, clierr.IO, "Run again")
	if !strings.Contains(ce.Message, "previous secret of kc was put back") {
		t.Errorf("message %q", ce.Message)
	}
	if s, _ := f.Secret("kc"); s != secretB {
		t.Errorf("the old secret was not put back")
	}
	if fmt.Sprint(e.profiles()) != fmt.Sprint(before) {
		t.Errorf("the record changed")
	}

	e = newEnv(t, nil)
	f = keychaintest.New()
	e.rc.Keychain = keychain.Guard(&onceWrong{Fake: f}, kcNoLimit)
	e.rc.KeychainAvailable = func() bool { return true }
	_, err = e.run(storeOpts("fresh", urlNew, "keychain"))
	ce = checkCode(t, err, clierr.IO)
	if strings.Contains(ce.Message, "put back") || f.Len() != 0 {
		t.Errorf("message %q, %d entries", ce.Message, f.Len())
	}
}

// With no --store, a saved name stays in its store; only a new name gets the default store.
func TestKeychainNameKeepsItsStore(t *testing.T) {
	e := newEnv(t, nil)
	e.write(`{"old": "` + urlA + `"}`)
	e.writeProfiles("", "kc")
	f := e.keychain(keychaintest.New(), true)
	f.Put("kc", secretB)
	e.rc.Options.Yes = true
	res, err := e.run(saveOpts("old", urlB))
	if err != nil || get(t, res.Object, "store") != "file" || e.oldFile()["old"] != urlB {
		t.Errorf("file name: %v %v", res.Object, err)
	}
	res, err = e.run(saveOpts("kc", urlNew))
	if err != nil || get(t, res.Object, "store") != "keychain" || e.oldFile()["kc"] != nil {
		t.Errorf("keychain name: %v %v", res.Object, err)
	}
	if s, _ := f.Secret("kc"); s != secretNew {
		t.Errorf("keychain secret not replaced")
	}
	// A keychain name with no usable keychain and no --store: IO naming --store file.
	e.rc.KeychainAvailable = func() bool { return false }
	_, err = e.run(saveOpts("kc", urlA))
	assertCode(t, err, clierr.IO, "--store file")
}

// Re-saving what a keychain configuration holds is unchanged: one Get, no confirmation, no
// check with the service, no write.
func TestKeychainSameIsUnchanged(t *testing.T) {
	e := newEnv(t, nil)
	f := e.keychain(keychaintest.New(), true)
	if _, err := e.run(saveOpts("prod", urlNew)); err != nil {
		t.Fatal(err)
	}
	before, calls, reqs := e.snapshot(), f.Calls(), len(e.api.reqs)
	for _, o := range []*Options{saveOpts("prod", urlNew), storeOpts("prod", urlNew, "keychain")} {
		res, err := e.run(o)
		if err != nil || get(t, res.Object, "action") != "unchanged" || get(t, res.Object, "store") != "keychain" {
			t.Errorf("%v %v", res.Object, err)
		}
	}
	if e.snapshot() != before || len(e.api.reqs) != reqs || f.Calls()-calls != 2 {
		t.Errorf("an unchanged save wrote, asked the service, or called the keychain %d times (want one Get each)", f.Calls()-calls)
	}
	// Another secret under the same address is a replacement, which needs --yes.
	other := "cloudinary://999988887777666:anotherSECRETvalue-55@newcloud"
	_, err := e.run(saveOpts("prod", other))
	assertCode(t, err, clierr.Usage, "--yes")
}

// After a keychain timeout in a run nothing else waits on it: each command makes one
// keychain call and stays under twice the (injected) limit.
func TestKeychainOneWaitPerCommand(t *testing.T) {
	for _, c := range []struct {
		name string
		opts func() *Options
	}{
		{"replace a keychain name", func() *Options { return saveOpts("kc", urlNew) }},
		{"move to the file", func() *Options { return storeOpts("kc", urlNew, "file") }},
		{"remove", func() *Options { return removeOpts("kc") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, nil)
			e.writeProfiles("", "kc")
			f := e.keychain(keychaintest.New().Hang(), true)
			e.rc.Options.Yes = true
			start := time.Now()
			res, err := e.run(c.opts())
			// The call count is the proof of one wait on the keychain; the bound is the proof
			// that the command then returns.
			if d := time.Since(start); d > kcWaitBound {
				t.Errorf("took %v, want under %v", d, kcWaitBound)
			}
			if f.Calls() != 1 {
				t.Errorf("%d keychain calls, want 1", f.Calls())
			}
			if err == nil && !strings.Contains(strings.Join(res.Warnings, " "), "may remain") {
				t.Errorf("no warning that the secret may remain: %q", res.Warnings)
			}
		})
	}
}

// Options that look secret, other than the API secret, are recorded as given in
// cld-profiles.json, with a warning naming them (never their values).
func TestKeychainSecretOptionsWarn(t *testing.T) {
	e := newEnv(t, nil)
	e.keychain(keychaintest.New(), true)
	res, err := e.run(saveOpts("opts", urlOpts))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "api_proxy, my_token") ||
		!strings.Contains(res.Warnings[0], "cld-profiles.json") {
		t.Errorf("warnings %q", res.Warnings)
	}
	res, err = e.run(saveOpts("plain", urlB))
	if err != nil || len(res.Warnings) != 0 {
		t.Errorf("plain: %q %v", res.Warnings, err)
	}
}

// A name hand-edited into both files is listed once, the keychain one, with a warning.
func TestKeychainListsADuplicateOnce(t *testing.T) {
	e := newEnv(t, nil)
	e.write(`{"kc": "` + urlA + `", "old": "` + urlB + `"}`)
	e.writeProfiles("", "kc")
	e.keychain(keychaintest.New(), true).FailIfCalled(t)
	res, err := e.run(&Options{List: true})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range res.Records {
		got = append(got, get(t, r, "name").(string)+"/"+get(t, r, "store").(string))
	}
	if strings.Join(got, " ") != "old/file kc/keychain" || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "kc") {
		t.Errorf("rows %q, warnings %q", got, res.Warnings)
	}
}

// The first-save default rule never fires on a move: moving the only configuration, which is
// not the default, does not make it one.
func TestKeychainMoveIsNotAFirstSave(t *testing.T) {
	e := newEnv(t, nil)
	e.write(`{"prod": "` + urlA + `"}`)
	e.keychain(keychaintest.New(), true)
	e.rc.Options.Yes = true
	res, err := e.run(storeOpts("prod", urlNew, "keychain"))
	if err != nil || get(t, res.Object, "default") != "no" {
		t.Fatalf("to the keychain: %v %v", res.Object, err)
	}
	if _, def := e.profileNames(); def != "" {
		t.Errorf("the move made a default: %q", def)
	}
	res, err = e.run(storeOpts("prod", urlA, "file"))
	if err != nil || get(t, res.Object, "default") != "no" || e.oldFile()["__default__"] != nil {
		t.Errorf("back to the file: %v %v %v", res.Object, err, e.oldFile())
	}
}

// -rm of a keychain configuration: the record, then the entry by its exact name. A missing
// entry is not an error; an unavailable keychain leaves a warning.
func TestKeychainRemove(t *testing.T) {
	for _, c := range []struct {
		name    string
		fake    func() *keychaintest.Fake
		warning string
	}{
		{"entry deleted", func() *keychaintest.Fake {
			f := keychaintest.New()
			f.Put("kc", secretB)
			f.Put("kc2", secretA)
			return f
		}, ""},
		{"no entry", func() *keychaintest.Fake { return keychaintest.New() }, ""},
		{"unavailable", func() *keychaintest.Fake { return keychaintest.New().FailWith(keychain.ErrUnavailable) }, "no keychain is available here"},
		{"no answer", func() *keychaintest.Fake { return keychaintest.New().Hang() }, "did not answer"},
		{"hostile", func() *keychaintest.Fake { f := keychaintest.New(); f.Put("kc", secretB); return f.Hostile() }, "refused"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, nil)
			e.writeProfiles("kc", "kc", "kc2")
			f := e.keychain(c.fake(), true)
			e.rc.Options.Yes = true
			res, err := e.run(removeOpts("kc"))
			if err != nil || get(t, res.Object, "action") != "removed" || get(t, res.Object, "default") != "cleared" {
				t.Fatalf("%v %v", res.Object, err)
			}
			if names, def := e.profileNames(); strings.Join(names, ",") != "kc2" || def != "" {
				t.Errorf("cld-profiles.json %v %q", names, def)
			}
			if c.warning == "" && len(res.Warnings) != 0 || c.warning != "" && (len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], c.warning)) {
				t.Errorf("warnings %q", res.Warnings)
			}
			if _, ok := f.Secret("kc"); ok && c.name == "entry deleted" {
				t.Errorf("entry not deleted")
			}
			if _, ok := f.Secret("kc2"); !ok && c.name == "entry deleted" {
				t.Errorf("another entry was deleted")
			}
		})
	}
	// Off a terminal without --yes: refused, nothing called.
	e := newEnv(t, nil)
	e.writeProfiles("", "kc")
	before := e.snapshot()
	e.keychain(keychaintest.New(), true).FailIfCalled(t)
	_, err := e.run(removeOpts("kc"))
	assertCode(t, err, clierr.Usage, "--yes")
	if e.snapshot() != before {
		t.Errorf("changed")
	}
	// An unknown name lists both stores' names.
	e.write(`{"old": "` + urlA + `"}`)
	_, err = e.run(removeOpts("kc3"))
	assertCode(t, err, clierr.NotFound, "kc")
}

// The contract's default table, row by row: what each action does to cld-profiles.json's
// default and the old file's.
func TestKeychainDefaultTable(t *testing.T) {
	setup := func(t *testing.T, kcDef, oldDef string) *env {
		e := newEnv(t, nil)
		content := `{"old": "` + urlA + `", "old2": "` + urlB + `"`
		if oldDef != "" {
			content += `, "__default__": "` + oldDef + `"`
		}
		e.write(content + "}")
		e.writeProfiles(kcDef, "kc", "kc2")
		f := e.keychain(keychaintest.New(), true)
		f.Put("kc", secretB)
		f.Put("kc2", secretB)
		e.rc.Options.Yes = true
		return e
	}
	defaults := func(e *env) (string, string) {
		_, kc := e.profileNames()
		old, _ := e.oldFile()["__default__"].(string)
		return kc, old
	}
	for _, c := range []struct {
		name            string
		kcDef, oldDef   string
		opts            func() *Options
		wantKC, wantOld string
	}{
		{"-d keychain name", "", "old", func() *Options {
			return newOpts().with(func(o *Options) { o.Default, o.DefaultSet = "kc", true })
		}, "kc", "old"},
		{"save to the keychain with --set-default", "", "old", func() *Options {
			o := storeOpts("new", urlNew, "keychain")
			o.SetDefault = true
			return o
		}, "new", "old"},
		{"-d file name", "kc", "old", func() *Options {
			return newOpts().with(func(o *Options) { o.Default, o.DefaultSet = "old2", true })
		}, "", "old2"},
		{"save to the file with --set-default", "kc", "old", func() *Options {
			o := storeOpts("new", urlNew, "file")
			o.SetDefault = true
			return o
		}, "", "new"},
		{"-ud", "kc", "old", func() *Options { return newOpts().with(func(o *Options) { o.UnsetDefault = true }) }, "", ""},
		{"remove the keychain default", "kc", "old", func() *Options { return removeOpts("kc") }, "", "old"},
		// The old CLI's rule: the lone surviving entry of the old file becomes its default.
		{"remove the file default (old rules)", "", "old", func() *Options { return removeOpts("old") }, "", "old2"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := setup(t, c.kcDef, c.oldDef)
			if _, err := e.run(c.opts()); err != nil {
				t.Fatal(err)
			}
			if kc, old := defaults(e); kc != c.wantKC || old != c.wantOld {
				t.Errorf("defaults: cld-profiles.json %q, config.json %q; want %q, %q", kc, old, c.wantKC, c.wantOld)
			}
		})
	}
	// -d of the name already in effect is unchanged; -d of a file default shadowed by a
	// keychain default is a change.
	e := setup(t, "kc", "old")
	res, err := e.run(newOpts().with(func(o *Options) { o.Default, o.DefaultSet = "kc", true }))
	if err != nil || get(t, res.Object, "action") != "unchanged" {
		t.Errorf("-d kc again: %v %v", res.Object, err)
	}
	res, err = e.run(newOpts().with(func(o *Options) { o.Default, o.DefaultSet = "old", true }))
	if err != nil || get(t, res.Object, "action") != "default set" {
		t.Errorf("-d old: %v %v", res.Object, err)
	}
	// Removing the keychain default when the old file has one: the effective default moves.
	e = setup(t, "kc", "old")
	res, err = e.run(removeOpts("kc"))
	if err != nil || get(t, res.Object, "default") != "moved to old" {
		t.Errorf("-rm kc: %v %v", res.Object, err)
	}
	// -ud names the default in effect.
	e = setup(t, "kc", "old")
	res, err = e.run(newOpts().with(func(o *Options) { o.UnsetDefault = true }))
	if err != nil || get(t, res.Object, "name") != "kc" {
		t.Errorf("-ud: %v %v", res.Object, err)
	}
}

// The first configuration saved becomes the default only when none of either kind is saved, no
// default exists and the environment configures nothing.
func TestKeychainFirstSaveDefault(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(e *env)
		store string
		want  string
	}{
		{"keychain, nothing saved", func(*env) {}, "keychain", "made"},
		{"file, nothing saved", func(*env) {}, "file", "made"},
		{"keychain, a file one saved", func(e *env) { e.write(`{"old": "` + urlA + `"}`) }, "keychain", "no"},
		{"file, a keychain one saved", func(e *env) { e.writeProfiles("", "kc") }, "file", "no"},
		{"keychain, the environment configured", func(e *env) { e.rc.LookupEnv = envLookup(map[string]string{"CLOUDINARY_URL": urlEnv}) }, "keychain", "no"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, nil)
			c.setup(e)
			e.keychain(keychaintest.New(), true)
			res, err := e.run(storeOpts("prod", urlNew, c.store))
			if err != nil || get(t, res.Object, "default") != c.want {
				t.Errorf("%v %v", res.Object, err)
			}
		})
	}
}

func envLookup(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

// A hostile keychain on every path: the secret is in no result, outcome, warning or error
// (e.run checks every one against every test secret).
func TestKeychainHostileNeverLeaks(t *testing.T) {
	for _, store := range []string{"", "keychain"} {
		e := newEnv(t, nil)
		e.writeProfiles("", "kc")
		f := e.keychain(keychaintest.New(), true)
		f.Put("kc", secretB)
		f.Hostile()
		e.rc.Options.Yes = true
		_, _ = e.run(storeOpts("prod", urlNew, store))
		_, _ = e.run(storeOpts("kc", urlA, store))
		_, _ = e.run(removeOpts("kc"))
	}
}

func slicesEqual(a, b []string) bool { return strings.Join(a, "\x00") == strings.Join(b, "\x00") }

// cancelOnSet is a keychain whose Set stores the value and then cancels the run, as a Ctrl-C
// arriving just after the keychain answered would; every other call works.
type cancelOnSet struct {
	*keychaintest.Fake
	cancel context.CancelFunc
	sets   int
}

func (c *cancelOnSet) Set(ctx context.Context, name, secret string) error {
	c.sets++
	err := c.Fake.Set(ctx, name, secret)
	if c.sets == 1 {
		c.cancel()
	}
	return err
}

// A run cancelled between the keychain Set and the record write: the undo still runs (under a
// context the cancellation does not reach), the run ends CANCELLED, and the error says whether
// the previous secret was put back. Over a keychain name the old secret is back and the record
// is unchanged; over a new name the new entry is deleted.
func TestKeychainCancelAfterSetUndoes(t *testing.T) {
	e := newEnv(t, nil)
	e.writeProfiles("kc", "kc")
	before := e.profiles()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.rc.Ctx = ctx
	f := keychaintest.New()
	f.Put("kc", secretB)
	e.rc.Keychain = keychain.Guard(&cancelOnSet{Fake: f, cancel: cancel}, kcNoLimit)
	e.rc.KeychainAvailable = func() bool { return true }
	e.rc.Options.Yes = true
	_, err := e.run(saveOpts("kc", urlNew))
	ce := checkCode(t, err, clierr.Cancelled)
	if !strings.Contains(ce.Message, "previous secret of kc was put back") {
		t.Errorf("message %q", ce.Message)
	}
	if s, _ := f.Secret("kc"); s != secretB {
		t.Errorf("the new secret was left under the old record")
	}
	if fmt.Sprint(e.profiles()) != fmt.Sprint(before) {
		t.Errorf("the record changed")
	}

	e = newEnv(t, nil)
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	e.rc.Ctx = ctx
	f = keychaintest.New()
	e.rc.Keychain = keychain.Guard(&cancelOnSet{Fake: f, cancel: cancel}, kcNoLimit)
	e.rc.KeychainAvailable = func() bool { return true }
	_, err = e.run(storeOpts("fresh", urlNew, "keychain"))
	ce = checkCode(t, err, clierr.Cancelled)
	if strings.Contains(ce.Message, "put back") || f.Len() != 0 || e.profiles() != nil {
		t.Errorf("message %q, %d entries, record %v", ce.Message, f.Len(), e.profiles())
	}
}

// The undo honours the sticky timeout even in a cancelled run: after a keychain timeout nothing
// is called, and the note says the previous secret may not have been put back.
func TestKeychainUndoAfterTimeoutCallsNothing(t *testing.T) {
	e := newEnv(t, nil)
	f := e.keychain(keychaintest.New().Hang(), true)
	ctx, cancel := context.WithCancel(context.Background())
	e.rc.Ctx = ctx
	if _, err := e.rc.KeychainStore().Get(ctx, "kc"); !e.rc.KeychainTimedOut() {
		t.Fatalf("no timeout: %v", err)
	}
	cancel()
	calls := f.Calls()
	j := &saveJob{rc: e.rc, name: "kc"}
	note := j.undoKeychain(keychainOutcome{set: true, wasRecord: true, hadOld: true, old: secretB})
	if f.Calls() != calls || !strings.Contains(note, "may not have been put back") || !strings.Contains(note, "--yes") {
		t.Errorf("%d calls, note %q", f.Calls()-calls, note)
	}
	note = j.undoKeychain(keychainOutcome{set: true})
	if f.Calls() != calls || !strings.Contains(note, "did not answer") {
		t.Errorf("%d calls, note %q", f.Calls()-calls, note)
	}
}

// The undo's note is never dropped, whatever the error: a *clierr.Error carries it in its
// message, a cancellation becomes CANCELLED with it, anything else INTERNAL with it.
func TestKeychainUndoNoteAlwaysReported(t *testing.T) {
	const note = "The previous secret of kc was put back."
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, c := range []struct {
		name string
		ctx  context.Context
		err  error
		code clierr.Code
	}{
		{"typed", context.Background(), clierr.New(clierr.IO, "Could not write."), clierr.IO},
		{"cancelled", cancelled, context.Canceled, clierr.Cancelled},
		{"cancelled, other error", cancelled, errors.New("lock wait ended"), clierr.Cancelled},
		{"untyped", context.Background(), errors.New("something else"), clierr.Internal},
	} {
		var e *clierr.Error
		if err := withNote(c.ctx, c.err, note); !errors.As(err, &e) || e.Code != c.code || !strings.Contains(e.Message, note) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// hangOnSet is a keychain whose Set never answers; Get and Delete work.
type hangOnSet struct{ *keychaintest.Fake }

func (h hangOnSet) Set(ctx context.Context, _, _ string) error { <-ctx.Done(); return ctx.Err() }

// guardHangOnSet is h behind Guard: kcLimit for its Set, which never answers, and kcNoLimit
// for Get and Delete, which answer.
func guardHangOnSet(h hangOnSet) keychain.Store {
	return guardPerCall(h, func(op string) bool { return op == "Set" })
}

// A Set that times out over a keychain configuration may or may not have replaced its secret:
// the error says so and tells to save it again, never to delete the entry (which
// cld-profiles.json names, and which may still work). Over a new name the delete advice stays.
func TestKeychainReplaceTimeoutAdvice(t *testing.T) {
	e := newEnv(t, nil)
	e.writeProfiles("kc", "kc")
	f := keychaintest.New()
	f.Put("kc", secretB)
	e.rc.Keychain = guardHangOnSet(hangOnSet{f})
	e.rc.KeychainAvailable = func() bool { return true }
	e.rc.Options.Yes = true
	_, err := e.run(saveOpts("kc", urlNew))
	ce := checkCode(t, err, clierr.Timeout, "cld config -n kc <address> --yes")
	if !strings.Contains(ce.Message, "may or may not have been replaced") || strings.Contains(ce.Message+ce.Fix, "Delete the entry") ||
		strings.Contains(ce.Message, "nothing was saved") {
		t.Errorf("message %q fix %q", ce.Message, ce.Fix)
	}
	if s, _ := f.Secret("kc"); s != secretB {
		t.Errorf("the entry was changed")
	}

	e = newEnv(t, nil)
	e.rc.Keychain = guardHangOnSet(hangOnSet{keychaintest.New()})
	e.rc.KeychainAvailable = func() bool { return true }
	_, err = e.run(storeOpts("fresh", urlNew, "keychain"))
	ce = checkCode(t, err, clierr.Timeout)
	if !strings.Contains(ce.Message, `Delete the entry for service "cld", account "fresh"`) {
		t.Errorf("new name: message %q", ce.Message)
	}
}

// A name in both files that the old file's default names, with no default in
// cld-profiles.json: commands use the keychain one, as the -ls warning says, and -ls, -s and
// bare config mark that one default and active.
func TestKeychainDuplicateDefaultIsTheKeychainOne(t *testing.T) {
	e := newEnv(t, nil)
	e.write(`{"kc": "` + urlA + `", "old": "` + urlB + `", "__default__": "kc"}`)
	e.writeProfiles("", "kc")
	e.keychain(keychaintest.New(), true).FailIfCalled(t)
	res, err := e.run(&Options{List: true})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range res.Records {
		got = append(got, get(t, r, "name").(string)+"/"+get(t, r, "store").(string)+"/"+
			fmt.Sprint(get(t, r, "default"))+"/"+fmt.Sprint(get(t, r, "active")))
	}
	if strings.Join(got, " ") != "old/file/false/false kc/keychain/true/true" || len(res.Warnings) != 1 ||
		!strings.Contains(res.Outcome, "in use: kc") {
		t.Errorf("rows %q, warnings %q, outcome %q", got, res.Warnings, res.Outcome)
	}
	res, err = e.run(newOpts().with(func(o *Options) { o.Show, o.ShowSet = "kc", true }))
	if err != nil || get(t, res.Object, "store") != "keychain" || get(t, res.Object, "default") != true || get(t, res.Object, "active") != true {
		t.Errorf("-s kc: %v %v", res.Object, err)
	}
	res, err = e.run(newOpts())
	if err != nil || get(t, res.Object, "name") != "kc" || get(t, res.Object, "store") != "keychain" ||
		get(t, res.Object, "default") != true || get(t, res.Object, "cloud_name") != "kccloud" {
		t.Errorf("bare config: %v %v", res.Object, err)
	}
	// With or without --profile, kc is the same configuration.
	e.rc.Options.Profile = "kc"
	res, err = e.run(newOpts())
	if err != nil || get(t, res.Object, "store") != "keychain" || get(t, res.Object, "cloud_name") != "kccloud" {
		t.Errorf("--profile kc: %v %v", res.Object, err)
	}
	// -d kc names what is already the default.
	e.rc.Options.Profile = ""
	res, err = e.run(newOpts().with(func(o *Options) { o.Default, o.DefaultSet = "kc", true }))
	if err != nil || get(t, res.Object, "action") != ActionUnchanged {
		t.Errorf("-d kc: %v %v", res.Object, err)
	}
}

// A same-address save whose secret differs reads the keychain (sameSecret) and then saves under
// the lock: all those calls share one deadline, so a slow but answering keychain cannot make it
// wait a full limit for each.
func TestKeychainSaveSharesOneDeadline(t *testing.T) {
	e := newEnv(t, nil)
	e.writeProfiles("", "prod")
	f := keychaintest.New()
	f.Put("prod", secretB)
	d := &deadlineKeychain{Fake: f}
	e.rc.Keychain = keychain.Guard(d, kcNoLimit)
	e.rc.KeychainAvailable = func() bool { return true }
	e.rc.Options.Yes = true
	other := "cloudinary://" + keyB + ":anotherSECRETvalue-55@kccloud"
	res, err := e.run(saveOpts("prod", other))
	if err != nil || get(t, res.Object, "action") != "replaced" {
		t.Fatalf("%v %v", res.Object, err)
	}
	// sameSecret's Get, the Get of the old secret, Set and its read-back.
	if len(d.got) != 4 {
		t.Fatalf("%d keychain calls, want 4", len(d.got))
	}
	for i, dl := range d.got {
		if dl.IsZero() || !dl.Equal(d.got[0]) {
			t.Errorf("call %d: deadline %v, want the shared %v", i, dl, d.got[0])
		}
	}
}

// deadlineKeychain records the deadline of each call's context.
type deadlineKeychain struct {
	*keychaintest.Fake
	got []time.Time
}

func (d *deadlineKeychain) record(ctx context.Context) {
	dl, _ := ctx.Deadline()
	d.got = append(d.got, dl)
}

func (d *deadlineKeychain) Get(ctx context.Context, name string) (string, error) {
	d.record(ctx)
	return d.Fake.Get(ctx, name)
}

func (d *deadlineKeychain) Set(ctx context.Context, name, secret string) error {
	d.record(ctx)
	return d.Fake.Set(ctx, name, secret)
}
