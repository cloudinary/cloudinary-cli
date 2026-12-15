package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private/privatetest"
)

// A cloud that cld init created is never lost for want of a save: a taken name gets a free one
// beside it; a save that cannot happen at all still gives the claim link (never the API secret)
// and writes --env-file. The creating request is sent once in every case.

// TestInitNameTakenSavesUnderAnother: the cloud's name is already saved (and --name was not
// given): the cloud is saved as <cloud>-2 with a warning saying why, in either store, and one
// creating request is sent. --name naming a saved configuration is refused before the request.
func TestInitNameTakenSavesUnderAnother(t *testing.T) {
	t.Parallel()
	for _, kc := range []bool{false, true} {
		e := newInitEnv(t)
		e.kcOK = kc
		if r := e.run("init", "--json"); r.code != 0 {
			t.Fatalf("keychain %v: first: %q", kc, r.stderr)
		}
		if r := e.run("config", "-ud"); r.code != 0 {
			t.Fatalf("-ud: %q", r.stderr)
		}
		// --name taken: CONFLICT, nothing sent.
		r := e.run("init", "--claimable", "--name", initCloud, "--json")
		if errorCode(t, r) != "CONFLICT" || e.api.creates() != 1 {
			t.Errorf("keychain %v: --name taken: %q, %d creates", kc, r.stderr, e.api.creates())
		}
		// No --name: the service gives the same cloud name again, which is taken.
		r = e.run("init", "--claimable", "--json")
		obj := initObject(t, r)
		want := initCloud + "-2"
		if r.code != 0 || obj["name"] != want || obj["action"] != "created" || obj["claim_url"] != initClaim || obj["default"] != "made" {
			t.Fatalf("keychain %v: exit %d: %s %s", kc, r.code, r.stdout, r.stderr)
		}
		if e.api.creates() != 2 {
			t.Errorf("keychain %v: %d creating requests, want 2 (one per run)", kc, e.api.creates())
		}
		warn := "The name " + initCloud + " is taken by a saved configuration, so the new cloud was saved as " + want + "."
		if !strings.Contains(r.stderr, warn) {
			t.Errorf("keychain %v: no warning %q in %q", kc, warn, r.stderr)
		}
		// Both are saved; the new one is the default and reads back.
		who := e.run("whoami", "--no-check", "--json")
		if w := initObject(t, who); w["claim_url"] != initClaim || !strings.Contains(who.stdout, want) {
			t.Errorf("keychain %v: whoami %s %s", kc, who.stdout, who.stderr)
		}
		if kc {
			if s, _ := e.kc.Secret(e.acct(want)); s != initSecret {
				t.Errorf("keychain entry of %s: %q", want, s)
			}
			if s, _ := e.kc.Secret(e.acct(config.ClaimEntry(want))); s != initClaim {
				t.Errorf("claim entry of %s: %q", want, s)
			}
		}
	}
}

// TestInitTakenNamesRunOut: when <cloud> and every <cloud>-N up to the bound are taken, the
// cloud cannot be saved: the error says it was created and gives the claim link.
func TestInitTakenNamesRunOut(t *testing.T) {
	t.Parallel()
	e := newInitEnv(t)
	var b strings.Builder
	b.WriteString(`{"` + initCloud + `": "cloudinary://1:a@x"`)
	for i := 2; i <= 9; i++ {
		b.WriteString(`, "` + initCloud + "-" + string(rune('0'+i)) + `": "cloudinary://1:a@x"`)
	}
	b.WriteString("}")
	if err := os.WriteFile(filepath.Join(e.home, "config.json"), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	r := e.run("init", "--claimable", "--json")
	if errorCode(t, r) != "IO" || !strings.Contains(r.stderr, initClaim) || e.api.creates() != 1 {
		t.Errorf("exit %d, %d creates: %q", r.code, e.api.creates(), r.stderr)
	}
}

// TestInitCannotSaveKeepsTheClaimLink: the config directory cannot be written (its lock file is
// a directory): IO saying the cloud was created and not saved, with the claim link in the
// message (unmasked) and no API secret, in plain and --json output; one creating request; with
// --env-file the line is written, the only copy of the credentials, and the error says so.
func TestInitCannotSaveKeepsTheClaimLink(t *testing.T) {
	t.Parallel()
	for _, kc := range []bool{false, true} {
		for _, json := range []bool{false, true} {
			e := newInitEnv(t)
			e.kcOK = kc
			if kc {
				e.kc.FailWith(keychain.ErrFailed)
			}
			if err := os.Mkdir(filepath.Join(e.home, "config.json.lock"), 0o700); err != nil {
				t.Fatal(err)
			}
			args := []string{"init"}
			if json {
				args = append(args, "--json")
			}
			r := e.run(args...)
			if r.code != 10 || r.stdout != "" || !strings.Contains(r.stderr, "The claimable cloud "+initCloud+" was created but could not be saved") ||
				!strings.Contains(r.stderr, initClaim) || strings.Contains(r.stderr, initSecret) {
				t.Errorf("keychain %v, json %v: exit %d: %q %q", kc, json, r.code, r.stdout, r.stderr)
			}
			if json {
				s := initSummary(t, r)
				ee, _ := s["error"].(map[string]any)
				msg, _ := ee["message"].(string)
				fix, _ := ee["fix"].(string)
				if ee["code"] != "IO" || !strings.Contains(msg, initClaim) || !strings.Contains(fix, "claim link") {
					t.Errorf("summary error %v", ee)
				}
			}
			if files := filesWithSecret(t, e.home, e.work); len(files) != 0 || e.kc.Len() != 0 {
				t.Errorf("the secret is in %v, keychain %d", files, e.kc.Len())
			}
			if e.api.creates() != 1 {
				t.Errorf("%d creating requests", e.api.creates())
			}
		}
	}

	e := newInitEnv(t)
	if err := os.Mkdir(filepath.Join(e.home, "config.json.lock"), 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(e.work, ".env")
	r := e.run("init", "--env-file", path, "--json")
	data, _ := os.ReadFile(path)
	line := "CLOUDINARY_URL=cloudinary://" + initKey + ":" + initSecret + "@" + initCloud + "\n"
	if errorCode(t, r) != "IO" || string(data) != line || !strings.Contains(r.stderr, initClaim) ||
		!strings.Contains(r.stderr, "The CLOUDINARY_URL line was written to "+jsonEscaped(path)+", the only copy of its credentials") {
		t.Errorf("--env-file: %q, file %q", r.stderr, data)
	}
	if e.api.creates() != 1 {
		t.Errorf("%d creating requests", e.api.creates())
	}
}

// linkedMissingHome points e at a config directory that does not exist yet, under a symbolic
// link, and returns the directory's real path.
func linkedMissingHome(t *testing.T, e *initEnv) string {
	t.Helper()
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	e.home = filepath.Join(link, "cfg")
	return filepath.Join(real, "cfg")
}

// TestInitScopeStableWhenTheDirIsCreated: cld init with CLOUDINARY_HOME a directory that does
// not exist yet behind a symbolic link, creating a cloud and connecting an account: the run
// creates the directory, and the entries it stores are the ones the next run reads (secret
// and claim link), under the scope of the directory's real path.
func TestInitScopeStableWhenTheDirIsCreated(t *testing.T) {
	t.Parallel()
	e := newInitEnv(t)
	e.kcOK = true
	real := linkedMissingHome(t, e)
	if r := e.run("init", "--json"); r.code != 0 || initObject(t, r)["store"] != "keychain" {
		t.Fatalf("init: %q %q", r.stdout, r.stderr)
	}
	scope := keychain.DirScope(real, "")
	want := []string{scope + "/" + initCloud, scope + "/" + config.ClaimEntry(initCloud)}
	if got := e.kc.Names(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("entries %q, want %q", got, want)
	}
	r := e.run("whoami", "--no-check", "--json")
	if who := initObject(t, r); who["claim_url"] != initClaim || r.code != 0 {
		t.Errorf("next run: %s %s", r.stdout, r.stderr)
	}
	if e.api.creates() != 1 {
		t.Errorf("%d creates", e.api.creates())
	}

	// Connecting an account at a terminal saves through the same path.
	const pasted = "pastedSECRETvalue000077"
	c := newInitEnv(t)
	c.kcOK = true
	real = linkedMissingHome(t, c)
	c.tty, c.stdin = true, "account\nCLOUDINARY_URL=cloudinary://111122223333444:"+pasted+"@mine\n"
	if r := c.run("init", "--json"); r.code != 0 || !strings.Contains(r.stdout, `"action":"connected"`) {
		t.Fatalf("connect: %q %q", r.stdout, r.stderr)
	}
	if got := c.kc.Names(); strings.Join(got, ",") != keychain.DirScope(real, "")+"/mine" {
		t.Fatalf("connect entries %q", got)
	}
	c.tty, c.stdin = false, ""
	if r := c.run("--profile", "mine", "whoami", "--no-check", "--json"); r.code != 0 {
		t.Errorf("connect, next run: %q", r.stderr)
	}
}

// TestInitLongestCloudNameTaken: the longest cloud name the answer may carry (128 characters)
// is taken: <cloud>-2 still fits the keychain's name rule with its claim entry (130 + ":claim"
// is under 256 bytes), so the cloud is saved under it in the keychain, with one request.
func TestInitLongestCloudNameTaken(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("c", 128)
	e := newInitEnv(t)
	e.kcOK = true
	e.api.answer = strings.ReplaceAll(e.api.answer, initCloud, long)
	if r := e.run("init", "--json"); r.code != 0 {
		t.Fatalf("first: %q", r.stderr)
	}
	if r := e.run("config", "-ud"); r.code != 0 {
		t.Fatalf("-ud: %q", r.stderr)
	}
	r := e.run("init", "--claimable", "--json")
	if obj := initObject(t, r); obj["name"] != long+"-2" || obj["store"] != "keychain" {
		t.Fatalf("%s %s", r.stdout, r.stderr)
	}
	if s, _ := e.kc.Secret(e.acct(config.ClaimEntry(long + "-2"))); s != initClaim || e.api.creates() != 2 {
		t.Errorf("claim entry %q, %d creates", s, e.api.creates())
	}
}

// TestInitCannotSaveEnvFileWarnings: when the save failed and --env-file holds the only copy
// of the secret, the file's warnings (readable by others, not ignored by git) are on the
// summary beside the error.
func TestInitCannotSaveEnvFileWarnings(t *testing.T) {
	t.Parallel()
	e := newInitEnv(t)
	if err := os.Mkdir(filepath.Join(e.home, "config.json.lock"), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.Mkdir(filepath.Join(e.work, ".git"), 0o700)
	path := filepath.Join(e.work, ".env")
	if err := os.WriteFile(path, []byte("A=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	privatetest.Share(t, path)
	r := e.run("init", "--env-file", path, "--json")
	s := initSummary(t, r)
	ws, _ := s["warnings"].([]any)
	var all []string
	for _, w := range ws {
		all = append(all, w.(string))
	}
	joined := strings.Join(all, "\n")
	if errorCode(t, r) != "IO" || !strings.Contains(joined, path+" "+privatetest.SharedWarning()) ||
		!strings.Contains(joined, path+" is not ignored by git; do not commit it.") {
		t.Errorf("warnings %q: %q", all, r.stderr)
	}
	// In text mode they are on stderr too.
	e2 := newInitEnv(t)
	_ = os.Mkdir(filepath.Join(e2.home, "config.json.lock"), 0o700)
	_ = os.Mkdir(filepath.Join(e2.work, ".git"), 0o700)
	path = filepath.Join(e2.work, ".env")
	r = e2.run("init", "--env-file", path)
	if r.code != 10 || !strings.Contains(r.stderr, path+" is not ignored by git; do not commit it.") {
		t.Errorf("text: %q", r.stderr)
	}
}
