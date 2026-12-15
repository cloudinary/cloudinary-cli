package cli

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/initcmd"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
)

// `cld init --mark-claimed`: a person says the claimable cloud was claimed, and cld records it
// locally (claimed=true in the saved address, as the automatic record after ClaimedAfter
// writes it). It creates nothing, asks nothing, sends nothing that changes the cloud (one ping
// unless --no-check), and from then on no command warns and cld whoami says claimed true.

// claimableHome is expiredHome before the expiry: a claimable cloud named old, the default, in
// the store asked for, with the clock one hour before its expiry.
func claimableHome(t *testing.T, keychainStore bool) *initEnv {
	t.Helper()
	return expiredHome(t, keychainStore, -time.Hour)
}

// pings counts the requests to old's ping.
func (p *provisioner) pings() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, r := range p.reqs {
		if r.URL.Path == "/v1_1/oldcloud/ping" {
			n++
		}
	}
	return n
}

// configFile is config.json's bytes, or "" when there is none.
func configFile(e *initEnv) string {
	data, _ := os.ReadFile(filepath.Join(e.home, "config.json"))
	return string(data)
}

func TestInitClaimedRecords(t *testing.T) {
	t.Parallel()
	for _, kc := range []bool{false, true} {
		e := claimableHome(t, kc)
		oldBefore := oldAddress(t, e)
		cfgBefore := configFile(e)
		who := initObject(t, e.run("whoami", "--no-check", "--json"))
		if who["claimed"] != "unknown" {
			t.Errorf("keychain %v: before, claimed %v", kc, who["claimed"])
		}
		if u := e.run("url", "x"); !strings.Contains(u.stderr, "cld cannot tell whether it has been claimed since") ||
			!strings.Contains(u.stderr, "run cld init --mark-claimed to record that and stop this warning") {
			t.Errorf("keychain %v: url before: %q", kc, u.stderr)
		}
		r := e.run("init", "--mark-claimed", "--json")
		if r.code != 0 {
			t.Fatalf("keychain %v: exit %d %q", kc, r.code, r.stderr)
		}
		obj := initObject(t, r)
		if obj["action"] != initcmd.ActionMarkedClaimed || obj["name"] != "old" || obj["cloud_name"] != "oldcloud" ||
			obj["claim_url"] != "" || obj["expires_at"] != "" {
			t.Errorf("keychain %v: record %v", kc, obj)
		}
		if !strings.Contains(r.stderr, `"tips":["cld cannot confirm a claim`) {
			t.Errorf("keychain %v: summary %q", kc, r.stderr)
		}
		if e.api.creates() != 0 || e.api.pings() != 1 || e.api.all() != 1 {
			t.Errorf("keychain %v: %d creates, %d pings, %d requests; want one ping only", kc, e.api.creates(), e.api.pings(), e.api.all())
		}
		if got, want := oldAddress(t, e), oldBefore+"&claimed=true"; got != want {
			t.Errorf("keychain %v: address %q, want %q", kc, got, want)
		}
		if kc {
			// Saved in the keychain store: the old CLI's config file is not touched at all.
			if configFile(e) != cfgBefore {
				t.Errorf("config.json changed: %q -> %q", cfgBefore, configFile(e))
			}
			if v, _ := e.kc.Secret(e.acct("old:claim")); v == "" {
				t.Error("the claim link entry changed")
			}
		}
		// From now on: no warning, claimed true, and cld init no longer offers the claim link.
		for _, args := range [][]string{{"url", "x"}, {"whoami", "--no-check"}, {"init", "--no-check"}} {
			if u := e.run(args...); u.code != 0 || strings.Contains(u.stderr, "unclaimed") || strings.Contains(u.stderr, "--mark-claimed") {
				t.Errorf("keychain %v: %q after the record: %q", kc, args, u.stderr)
			}
		}
		if who := initObject(t, e.run("whoami", "--no-check", "--json")); who["claimed"] != true {
			t.Errorf("keychain %v: whoami claimed %v", kc, who["claimed"])
		}
		// Idempotent: already recorded, it succeeds, says so, and writes and sends nothing.
		before, reqs := initSnapshot(e), e.api.all()
		again := e.run("init", "--mark-claimed")
		if again.code != 0 || !strings.Contains(again.stderr, "already recorded") || initSnapshot(e) != before || e.api.all() != reqs {
			t.Errorf("keychain %v: again: %d %q", kc, again.code, again.stderr)
		}
	}
}

// In the config file, only the configuration's own address changes: every other entry and the
// default stay as written.
func TestInitClaimedKeepsOtherEntries(t *testing.T) {
	t.Parallel()
	e := claimableHome(t, false)
	data := configFile(e)
	other := `"keep":"cloudinary://111111111111111:keepSECRETvalue000001@keepcloud?secure=false"`
	_ = os.WriteFile(filepath.Join(e.home, "config.json"), []byte(strings.Replace(data, "{", "{"+other+",", 1)), 0o600)
	if r := e.run("init", "--mark-claimed"); r.code != 0 {
		t.Fatalf("%q", r.stderr)
	}
	var doc map[string]string
	if err := json.Unmarshal([]byte(configFile(e)), &doc); err != nil || len(doc) != 3 || doc["__default__"] != "old" ||
		doc["keep"] != "cloudinary://111111111111111:keepSECRETvalue000001@keepcloud?secure=false" || !strings.HasSuffix(doc["old"], "&claimed=true") {
		t.Errorf("config.json %s (%v)", configFile(e), err)
	}
	if _, err := os.Stat(filepath.Join(e.home, config.ProfilesFileName)); err == nil {
		t.Error("cld-profiles.json was created")
	}
}

// --profile names the configuration; the default is left alone.
func TestInitClaimedProfile(t *testing.T) {
	t.Parallel()
	e := claimableHome(t, false)
	plain := `"plain":"cloudinary://111111111111111:plainSECRETvalue00001@plaincloud"`
	_ = os.WriteFile(filepath.Join(e.home, "config.json"), []byte(strings.Replace(configFile(e), `"__default__":"old"`, plain+`,"__default__":"plain"`, 1)), 0o600)
	if u := e.run("--profile", "old", "url", "x"); !strings.Contains(u.stderr, "run cld init --mark-claimed --profile old to record that") {
		t.Errorf("url --profile: %q", u.stderr)
	}
	r := e.run("init", "--mark-claimed", "--profile", "old", "--json")
	if r.code != 0 || initObject(t, r)["name"] != "old" || !strings.Contains(configFile(e), "claimed=true") {
		t.Fatalf("%d %q %q", r.code, r.stdout, r.stderr)
	}
	var doc map[string]string
	if err := json.Unmarshal([]byte(configFile(e)), &doc); err != nil || doc["__default__"] != "plain" {
		t.Errorf("the default changed: %s", configFile(e))
	}
	// The default, not claimable: USAGE, nothing written or sent.
	before, reqs := initSnapshot(e), e.api.all()
	r = e.run("init", "--mark-claimed", "--json")
	if r.code != 2 || errorCode(t, r) != "USAGE" || initSnapshot(e) != before || e.api.all() != reqs {
		t.Errorf("not claimable: %d %q", r.code, r.stderr)
	}
	if e := initSummary(t, r)["error"].(map[string]any); !strings.Contains(e["message"].(string), "plain is not a claimable cloud") ||
		!strings.Contains(e["fix"].(string), "--profile") {
		t.Errorf("not claimable error %v", e)
	}
}

// What --mark-claimed refuses, before anything is sent or written; nothing is ever created.
func TestInitClaimedRefusals(t *testing.T) {
	t.Parallel()
	// Nothing set up: USAGE, no cloud created, no file written.
	none := newInitEnv(t)
	r := none.run("init", "--mark-claimed", "--json")
	if r.code != 2 || errorCode(t, r) != "USAGE" || none.api.all() != 0 || len(homeEntries(none.home)) != 0 {
		t.Errorf("nothing set up: %d %q %v", r.code, r.stderr, homeEntries(none.home))
	}
	// Credentials from the environment are never changed: USAGE naming the claimed=true query
	// option.
	envc := newInitEnv(t)
	envc.env = map[string]string{"CLOUDINARY_URL": testCloudURL + "?claimable=true"}
	r = envc.run("init", "--mark-claimed", "--json")
	if r.code != 2 || errorCode(t, r) != "USAGE" || envc.api.all() != 0 {
		t.Errorf("environment: %d %q", r.code, r.stderr)
	}
	if e := initSummary(t, r)["error"].(map[string]any); !strings.Contains(e["fix"].(string), "?claimed=true") ||
		!strings.Contains(e["fix"].(string), "&claimed=true") {
		t.Errorf("environment fix %v", e)
	}
	// The address itself records it then: claimed=true there stops the warning too, and
	// --mark-claimed says it is already recorded (exit 0), sending and writing nothing.
	envc.env["CLOUDINARY_URL"] += "&claimed=true"
	if u := envc.run("url", "x"); strings.Contains(u.stderr, "unclaimed") {
		t.Errorf("environment, claimed=true: %q", u.stderr)
	}
	for _, args := range [][]string{{"init", "--mark-claimed"}, {"-c", envc.env["CLOUDINARY_URL"], "init", "--mark-claimed"}} {
		r = envc.run(args...)
		if r.code != 0 || !strings.Contains(r.stderr, "already recorded") || envc.api.all() != 0 || len(homeEntries(envc.home)) != 0 {
			t.Errorf("%q, already in the address: %d %q", args, r.code, r.stderr)
		}
	}
	// The old spelling is gone, with no alias: an unknown flag.
	old := claimableHome(t, false)
	before := initSnapshot(old)
	if r := old.run("init", "--claimed", "--json"); r.code != 2 || errorCode(t, r) != "USAGE" || initSnapshot(old) != before || old.api.all() != 0 {
		t.Errorf("--claimed: %d %q", r.code, r.stderr)
	}
	// Saved configurations with none the default: the fix names them, shell-quoted for a POSIX
	// shell; on Windows, where a name with a space cannot be written for every shell there
	// (shellword), it points to cld config -ls instead and the names are not in it.
	for goos, want := range map[string]string{
		"linux":   "Name it: cld init --mark-claimed --profile <name> (b, 'my trial').",
		"windows": "Name it: cld init --mark-claimed --profile <name> (cld config -ls lists them).",
	} {
		nodef := newInitEnv(t)
		nodef.goos = goos
		_ = os.WriteFile(filepath.Join(nodef.home, "config.json"), []byte(`{"my trial":"cloudinary://`+initKey+`:x@c1?claimable=true","b":"cloudinary://`+initKey+`:x@c2"}`), 0o600)
		r = nodef.run("init", "--mark-claimed", "--json")
		if e := initSummary(t, r)["error"].(map[string]any); r.code != 2 || e["fix"] != want {
			t.Errorf("no default, %s: %d %v, want fix %q", goos, r.code, e, want)
		}
	}
	// With a creating flag: USAGE before anything.
	for _, extra := range [][]string{{"--claimable"}, {"--name", "x"}, {"--env-file", ".env"}, {"--ip", "203.0.113.9"}} {
		e := claimableHome(t, false)
		before := initSnapshot(e)
		r := e.run(append([]string{"init", "--mark-claimed", "--json"}, extra...)...)
		if r.code != 2 || errorCode(t, r) != "USAGE" || e.api.all() != 0 || initSnapshot(e) != before {
			t.Errorf("%q: %d %q", extra, r.code, r.stderr)
		}
	}
}

// --dry-run says what would be recorded and sends and writes nothing; at a terminal, with or
// without --no-input, nothing is asked.
func TestInitClaimedDryRunAndNoPrompt(t *testing.T) {
	t.Parallel()
	e := claimableHome(t, true)
	before := initSnapshot(e)
	r := e.run("init", "--mark-claimed", "--dry-run", "--json")
	obj := initObject(t, r)
	if r.code != 0 || obj["action"] != initcmd.ActionWouldMarkClaimed || initSummary(t, r)["dry_run"] != true ||
		e.api.all() != 0 || initSnapshot(e) != before {
		t.Errorf("dry run: %d %v %q", r.code, obj, r.stderr)
	}
	if r := e.run("init", "--mark-claimed", "--dry-run"); r.code != 0 || !strings.Contains(r.stderr, "Would record in old that oldcloud has been claimed") ||
		initSnapshot(e) != before || e.api.all() != 0 {
		t.Errorf("dry run, text: %q", r.stderr)
	}
	for _, args := range [][]string{{"init", "--mark-claimed"}, {"init", "--mark-claimed", "--no-input"}} {
		x := claimableHome(t, false)
		x.tty = true
		x.stdin = "claimable\nyes\n"
		r := x.run(args...)
		if r.code != 0 || strings.Contains(r.stderr, initcmd.Question) || !strings.Contains(configFile(x), "claimed=true") || x.api.creates() != 0 {
			t.Errorf("%q at a terminal: %d %q", args, r.code, r.stderr)
		}
	}
}

// Past its expiry: a cloud the service rejects with its own 401 is gone, and is not recorded
// as claimed (that would hide it from cld init's replacement); one it still accepts is recorded;
// --no-check records it with a warning that it was not checked.
func TestInitClaimedExpired(t *testing.T) {
	t.Parallel()
	gone := expiredHome(t, false, time.Hour)
	rejectOld(gone.api, 401, serviceRejects)
	before := initSnapshot(gone)
	r := gone.run("init", "--mark-claimed", "--json")
	if r.code == 0 || errorCode(t, r) != "AUTH_INVALID" || initSnapshot(gone) != before || gone.api.creates() != 0 {
		t.Errorf("gone: %d %q", r.code, r.stderr)
	}
	if e := initSummary(t, r)["error"].(map[string]any); !strings.Contains(e["fix"].(string), "nothing was recorded") {
		t.Errorf("gone fix %v", e)
	}
	accepted := expiredHome(t, true, time.Hour)
	if r := accepted.run("init", "--mark-claimed"); r.code != 0 || !strings.Contains(oldAddress(t, accepted), "claimed=true") || accepted.api.creates() != 0 ||
		!strings.Contains(r.stderr, "Recorded that oldcloud has been claimed") || !strings.Contains(r.stderr, "locally only; nothing was sent to change the cloud") {
		t.Errorf("accepted: %d %q", r.code, r.stderr)
	}
	if u := accepted.run("url", "x"); strings.Contains(u.stderr, "unclaimed") {
		t.Errorf("accepted, url: %q", u.stderr)
	}
	unchecked := expiredHome(t, false, time.Hour)
	r = unchecked.run("init", "--mark-claimed", "--no-check")
	if r.code != 0 || unchecked.api.all() != 0 || !strings.Contains(oldAddress(t, unchecked), "claimed=true") ||
		!strings.Contains(r.stderr, "were not checked (--no-check)") {
		t.Errorf("--no-check: %d %q", r.code, r.stderr)
	}
	// Past the expiry, the tip speaks of it as past, never as "still removes it at its expiry".
	if !strings.Contains(r.stderr, "Tip: cld cannot confirm a claim: if oldcloud was not in fact claimed, its expiry ("+initExpires+") has passed") ||
		strings.Contains(r.stderr, "still removes it at its expiry") {
		t.Errorf("tip past the expiry: %q", r.stderr)
	}
	early := claimableHome(t, false)
	if r := early.run("init", "--mark-claimed"); !strings.Contains(r.stderr, "the service still removes it at its expiry ("+initExpires+")") {
		t.Errorf("tip before the expiry: %q", r.stderr)
	}
}

// A re-run of cld init and cld whoami on a claimable cloud point to --mark-claimed.
func TestInitAndWhoamiPointToClaimed(t *testing.T) {
	t.Parallel()
	e := claimableHome(t, false)
	r := e.run("init", "--json")
	tips, _ := initSummary(t, r)["tips"].([]any)
	found := false
	for _, tip := range tips {
		found = found || strings.Contains(tip.(string), "cld init --mark-claimed")
	}
	if r.code != 0 || !found {
		t.Errorf("init tips %v", tips)
	}
	// whoami's text view gives the way to record a claim once, in the warning, not again in the
	// outcome.
	if w := e.run("whoami", "--no-check"); strings.Count(w.stderr, "cld init --mark-claimed") != 1 ||
		!strings.Contains(w.stderr, "Warning: This cloud was created unclaimed") ||
		!strings.Contains(w.stderr, "If it has, run cld init --mark-claimed to record that and stop this warning.") {
		t.Errorf("whoami: %q", w.stderr)
	}
}

// A failed check records nothing: any failure (a 500, a 403, the network, a 401 before the
// expiry) is the run's error, with no write and no creating request.
func TestInitMarkClaimedFailedCheckRecordsNothing(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		status int
		body   string
		netErr bool
		code   string
	}{
		{"500", 500, `{"error":{"message":"Server error"}}`, false, "API"},
		{"403", 403, `{"error":{"message":"Forbidden"}}`, false, "FORBIDDEN"},
		{"network", 0, "", true, "NETWORK"},
		{"401 before the expiry", 401, serviceRejects, false, "AUTH_INVALID"},
	} {
		for _, kc := range []bool{false, true} {
			e := claimableHome(t, kc)
			if c.netErr {
				e.api.other = func(req *http.Request) (*http.Response, error) { return nil, errors.New("connection refused") }
			} else {
				rejectOld(e.api, c.status, c.body)
			}
			before := initSnapshot(e)
			r := e.run("init", "--mark-claimed", "--json")
			if r.code == 0 || errorCode(t, r) != c.code || initSnapshot(e) != before || e.api.creates() != 0 ||
				strings.Contains(errFix(t, r), "most likely") {
				t.Errorf("%s, keychain %v: exit %d, code %q: %q", c.name, kc, r.code, errorCode(t, r), r.stderr)
			}
			if u := e.run("url", "x"); !strings.Contains(u.stderr, "cld cannot tell whether it has been claimed since") {
				t.Errorf("%s, keychain %v: the warning stopped: %q", c.name, kc, u.stderr)
			}
		}
	}
}

// The configuration changes between the check and the write (here: removed during the ping):
// CONFLICT, nothing recorded.
func TestInitMarkClaimedConflict(t *testing.T) {
	t.Parallel()
	e := claimableHome(t, false)
	other := `{"plain":"cloudinary://111111111111111:plainSECRETvalue00001@plaincloud","__default__":"plain"}`
	e.api.other = func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.Path, "/oldcloud/") {
			_ = os.WriteFile(filepath.Join(e.home, "config.json"), []byte(other), 0o600)
		}
		return fakeCloudinary(req)
	}
	r := e.run("init", "--mark-claimed", "--json")
	if r.code != 5 || errorCode(t, r) != "CONFLICT" || configFile(e) != other || e.api.creates() != 0 {
		t.Errorf("%d %q %s", r.code, r.stderr, configFile(e))
	}
}

// A recorded claim of a cloud the service has since removed (past its expiry, the service's own
// 401): cld init, cld init --claimable and cld whoami keep AUTH_INVALID, and the fix says the
// claim was only recorded locally, the cloud was most likely removed, and the way out.
func TestRecordedClaimButGone(t *testing.T) {
	t.Parallel()
	for _, kc := range []bool{false, true} {
		e := expiredHome(t, kc, 48*time.Hour)
		if r := e.run("init", "--mark-claimed", "--no-check"); r.code != 0 {
			t.Fatalf("record: %q", r.stderr)
		}
		rejectOld(e.api, 401, serviceRejects)
		before := initSnapshot(e)
		for _, args := range [][]string{{"init", "--json"}, {"init", "--claimable", "--json"}, {"whoami", "--json"}} {
			r := e.run(args...)
			fix := ""
			if er, ok := initSummary(t, r)["error"].(map[string]any); ok {
				fix, _ = er["fix"].(string)
			}
			if r.code != 3 || errorCode(t, r) != "AUTH_INVALID" || e.api.creates() != 0 || initSnapshot(e) != before ||
				!strings.Contains(fix, "recorded locally") || !strings.Contains(fix, "most likely") ||
				!strings.Contains(fix, "cld config -rm old --yes") || !strings.Contains(fix, "cld init --claimable") || !strings.Contains(fix, "console") {
				t.Errorf("keychain %v, %q: %d %q", kc, args, r.code, r.stderr)
			}
		}
	}
	// Not recorded as claimed, or an HTML 401: the usual fix.
	e := expiredHome(t, false, 48*time.Hour)
	_ = e.run("init", "--mark-claimed", "--no-check")
	rejectOld(e.api, 401, "<html>no</html>")
	if r := e.run("whoami", "--json"); strings.Contains(r.stderr, "recorded locally") {
		t.Errorf("HTML 401: %q", r.stderr)
	}
}

// Once a claim is recorded, cld whoami leaves expires_at empty (it would read as when the cloud
// expires), as cld init shows it.
func TestWhoamiClaimedHidesExpiry(t *testing.T) {
	t.Parallel()
	e := claimableHome(t, false)
	if who := initObject(t, e.run("whoami", "--no-check", "--json")); who["expires_at"] != initExpires {
		t.Errorf("before: %v", who)
	}
	_ = e.run("init", "--mark-claimed")
	if who := initObject(t, e.run("whoami", "--no-check", "--json")); who["claimed"] != true || who["expires_at"] != "" || who["claim_url"] != "" {
		t.Errorf("after: %v", who)
	}
}

// errFix is the fix of a failed --json run's summary, or "".
func errFix(t *testing.T, r result) string {
	t.Helper()
	if er, ok := initSummary(t, r)["error"].(map[string]any); ok {
		fix, _ := er["fix"].(string)
		return fix
	}
	return ""
}

// The gone-cloud fix is given only for the service's own 401 ({"error":{"message":...}}): a 401
// whose body is a gateway's {"message":...} or {"error":"..."} keeps the usual fix, in cld init
// and cld whoami alike.
func TestGoneFixOnlyForTheServicesOwn401(t *testing.T) {
	t.Parallel()
	for _, body := range []string{`{"message":"Unauthorized"}`, `{"error":"unauthorized"}`} {
		for _, args := range [][]string{{"init", "--json"}, {"whoami", "--json"}} {
			e := expiredHome(t, false, 48*time.Hour)
			if r := e.run("init", "--mark-claimed", "--no-check"); r.code != 0 {
				t.Fatalf("record: %q", r.stderr)
			}
			rejectOld(e.api, 401, body)
			before := initSnapshot(e)
			r := e.run(args...)
			if r.code != 3 || errorCode(t, r) != "AUTH_INVALID" || strings.Contains(errFix(t, r), "recorded locally") ||
				!strings.Contains(errFix(t, r), "cld whoami --no-check") || e.api.creates() != 0 || initSnapshot(e) != before {
				t.Errorf("%s, %q: %d %q", body, args, r.code, r.stderr)
			}
		}
	}
}

// The gone-cloud fix needs every condition: a saved configuration, a claimable cloud, a claim
// recorded, and the expiry passed. Without any one, the service's own 401 keeps the usual fix.
func TestGoneFixConditions(t *testing.T) {
	t.Parallel()
	exp, _ := time.Parse(time.RFC3339, initExpires)
	cases := []struct {
		name  string
		setup func(t *testing.T) *initEnv
	}{
		{"claim recorded, before the expiry", func(t *testing.T) *initEnv {
			e := claimableHome(t, false)
			if r := e.run("init", "--mark-claimed", "--no-check"); r.code != 0 {
				t.Fatalf("record: %q", r.stderr)
			}
			return e
		}},
		{"no claim recorded, past the expiry, not marked claimable", func(t *testing.T) *initEnv {
			e := newInitEnv(t)
			e.now = exp.Add(48 * time.Hour)
			_ = os.WriteFile(filepath.Join(e.home, "config.json"), []byte(`{"old":"cloudinary://`+initKey+`:oldSECRETvalue00000001@oldcloud?expires_at=`+
				initExpires+`","__default__":"old"}`), 0o600)
			return e
		}},
		{"claim recorded in the environment, past the expiry", func(t *testing.T) *initEnv {
			e := newInitEnv(t)
			e.now = exp.Add(48 * time.Hour)
			e.env = map[string]string{"CLOUDINARY_URL": "cloudinary://" + initKey + ":oldSECRETvalue00000001@oldcloud?claimable=true&claimed=true&expires_at=" + initExpires}
			return e
		}},
	}
	for _, c := range cases {
		for _, args := range [][]string{{"init", "--json"}, {"whoami", "--json"}} {
			e := c.setup(t)
			rejectOld(e.api, 401, serviceRejects)
			r := e.run(args...)
			if r.code != 3 || errorCode(t, r) != "AUTH_INVALID" || strings.Contains(errFix(t, r), "recorded locally") || e.api.creates() != 0 {
				t.Errorf("%s, %q: %d %q", c.name, args, r.code, r.stderr)
			}
		}
	}
}

// --mark-claimed past the expiry: only the service's own 401 means the cloud is gone; a 403 or
// a gateway's 401 is the check's error with its usual fix, and nothing is recorded.
func TestMarkClaimedGoneOnlyOnTheServicesOwn401(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		status int
		body   string
		code   string
	}{
		{403, `{"error":{"message":"Forbidden"}}`, "FORBIDDEN"},
		{401, `{"message":"Unauthorized"}`, "AUTH_INVALID"},
		{401, "<html>no</html>", "AUTH_INVALID"},
	} {
		e := expiredHome(t, false, time.Hour)
		rejectOld(e.api, c.status, c.body)
		before := initSnapshot(e)
		r := e.run("init", "--mark-claimed", "--json")
		if errorCode(t, r) != c.code || strings.Contains(errFix(t, r), "most likely") || initSnapshot(e) != before || e.api.creates() != 0 {
			t.Errorf("%d %s: %d %q", c.status, c.body, r.code, r.stderr)
		}
	}
}

// The way out the gone-cloud fix names works off a terminal: cld config -rm <name> --yes, then
// cld init --claimable creates a new claimable cloud.
func TestGoneFixWayOut(t *testing.T) {
	t.Parallel()
	e := expiredHome(t, false, 48*time.Hour)
	if r := e.run("init", "--mark-claimed", "--no-check"); r.code != 0 {
		t.Fatalf("record: %q", r.stderr)
	}
	rejectOld(e.api, 401, serviceRejects)
	if fix := errFix(t, e.run("whoami", "--json")); !strings.Contains(fix, "cld config -rm old --yes, then run cld init --claimable") {
		t.Fatalf("fix %q", fix)
	}
	if r := e.run("config", "-rm", "old", "--yes", "--json"); r.code != 0 {
		t.Fatalf("config -rm: %d %q", r.code, r.stderr)
	}
	if r := e.run("init", "--claimable", "--json"); r.code != 0 || e.api.creates() != 1 || initObject(t, r)["action"] != "created" {
		t.Errorf("init --claimable: %d %q", r.code, r.stderr)
	}
}
