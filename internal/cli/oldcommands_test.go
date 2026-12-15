package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Tests of the old commands and options restored: cld utils, cld
// provisioning, cld collections, cld config -r/-ra, the root -v/--verbosity, and the old agent
// commands' redirects. Every run uses a loopback stand-in or no network at all.

// A throwaway account address, as CLOUDINARY_ACCOUNT_URL; its secret must never reach a stream.
const (
	oldAcctSecret = "provsecret-0000-abcdefgh"
	oldAcctURL    = "account://provkey:" + oldAcctSecret + "@acct-old"
	// testSecret is the throwaway API secret of these tests.
	testSecret = "cloudsecret-0000-abcdefgh"
)

// --- -v / --verbosity --------------------------------------------------------------------------

func TestOldVerbosity(t *testing.T) {
	t.Parallel()
	base := runArgs([]string{"errors", "--json"})
	if base.code != 0 {
		t.Fatalf("errors: %d %s", base.code, base.stderr)
	}
	for _, args := range [][]string{
		{"-v", "DEBUG", "errors", "--json"},
		{"-v", "info", "errors", "--json"},
		{"--verbosity", "WARNING", "errors", "--json"},
		{"--verbosity=error", "errors", "--json"},
		{"-vCRITICAL", "errors", "--json"},
		{"--json", "-v", "DEBUG", "errors"},
	} {
		got := runArgs(args)
		if got.code != 0 || got.stdout != base.stdout {
			t.Errorf("%q: exit %d, stdout differs from the run without -v", args, got.code)
			continue
		}
		var sum map[string]any
		lines := strings.Split(strings.TrimRight(got.stderr, "\n"), "\n")
		_ = json.Unmarshal([]byte(lines[len(lines)-1]), &sum)
		ws, _ := sum["warnings"].([]any)
		n := 0
		for _, w := range ws {
			if w == VerbosityWarning {
				n++
			}
		}
		if n != 1 || len(lines) != 1 {
			t.Errorf("%q: want one warning on the one summary line, got %q", args, got.stderr)
		}
	}
	// Without --json the warning is one line of text.
	if got := runArgs([]string{"-v", "INFO", "errors"}); got.code != 0 || strings.Count(got.stderr, "-v/--verbosity is accepted") != 1 {
		t.Errorf("text: exit %d, stderr %q", got.code, got.stderr)
	}
	// --version keeps its meaning beside -v.
	if got := runArgs([]string{"-v", "INFO", "--version", "--json"}); got.code != 0 || !strings.Contains(got.stdout, `"version"`) {
		t.Errorf("-v INFO --version: exit %d, stdout %q", got.code, got.stdout)
	}
	// A level the old CLI refused, and a missing level, are USAGE before any work.
	for _, args := range [][]string{{"-v", "LOUD", "errors", "--json"}, {"-v"}, {"--verbosity"}, {"--verbosity=", "errors"}} {
		got := runArgs(args)
		if got.code != 2 || got.stdout != "" {
			t.Errorf("%q: exit %d, stdout %q; want USAGE", args, got.code, got.stdout)
		}
	}
	// After the command word -v is the command's: errors has none (the old CLI refused it too).
	if got := runArgs([]string{"errors", "-v", "DEBUG"}); got.code != 2 {
		t.Errorf("errors -v DEBUG: exit %d, want USAGE", got.code)
	}
}

// migrate's own -v/--verbose keeps working, after the root -v too: the file is read (and found
// missing, IO), so -v was taken as migrate's flag, not refused.
func TestOldVerbosityLeavesMigrateVerbose(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"migrate", "-v", "map1", "no-such-file.txt", "--json"},
		{"migrate", "--verbose", "map1", "no-such-file.txt", "--json"},
		{"-v", "DEBUG", "migrate", "-v", "map1", "no-such-file.txt", "--json"},
	} {
		got, _ := compatRun(t, nil, noRequest(t), args...)
		if e := errorOf(t, got.stderr); e["code"] != "IO" {
			t.Errorf("%q: error %v, want IO (the missing file)", args, e)
		}
	}
}

// --- agent ---------------------------------------------------------------------------------------

func TestOldAgentRedirects(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		args []string
		fix  string
	}{
		{[]string{"agent", "signup", "you@example.com", "claude-code", "m1", "a goal"}, "cld init --claimable"},
		{[]string{"agent", "cloud", "create", "you@example.com", "--claim", "--ip", "1.2.3.4"}, "cld init --claimable"},
		{[]string{"agent", "cloud", "create", "--no-save", "--json"}, "--email"},
		{[]string{"agent", "cloud", "claim", "mycloud", "--print"}, "cld whoami --profile <name> --fields claim_url"},
		{[]string{"agent"}, "cld init --claimable"},
		{[]string{"agent", "nope"}, "cld init --claimable"},
		{[]string{"make", "upload_widget"}, "documentation"},
	} {
		got, api := compatRun(t, nil, noRequest(t), append([]string{"--json"}, c.args...)...)
		e := errorOf(t, got.stderr)
		if got.code != 2 || e["code"] != "USAGE" || !strings.Contains(e["fix"].(string), c.fix) || got.stdout != "" || len(api.requests()) != 0 {
			t.Errorf("%q: exit %d, error %v; want USAGE naming %q", c.args, got.code, e, c.fix)
		}
	}
}

// --- utils -------------------------------------------------------------------------------------

func TestOldUtils(t *testing.T) {
	t.Parallel()
	env := map[string]string{"CLOUDINARY_URL": "cloudinary://key:" + testSecret + "@demo"}
	// The README's command line: stdout is the URL alone, as the old CLI printed it.
	got, api := compatRun(t, env, noRequest(t), "utils", "cloudinary_url", "sample")
	if got.code != 0 || got.stdout != "http://res.cloudinary.com/demo/image/upload/sample\n" || len(api.requests()) != 0 {
		t.Errorf("cloudinary_url: exit %d, stdout %q", got.code, got.stdout)
	}
	got, _ = compatRun(t, env, noRequest(t), "utils", "private_download_url", "sample", "jpg", "--json")
	var rec map[string]any
	if err := json.Unmarshal([]byte(got.stdout), &rec); err != nil || rec["method"] != "private_download_url" ||
		!strings.HasPrefix(rec["result"].(string), "https://api.cloudinary.com/v1_1/demo/image/download?") {
		t.Errorf("--json: %q %v", got.stdout, err)
	}
	if strings.Contains(got.stdout+got.stderr, testSecret) {
		t.Error("the API secret reached a stream")
	}
	// A verification that fails is AUTH_INVALID; one that holds prints True.
	got, _ = compatRun(t, env, noRequest(t), "utils", "verify_notification_signature", "hello", "1", "abc", "--json")
	if e := errorOf(t, got.stderr); got.code != 3 || e["code"] != "AUTH_INVALID" || got.stdout != "" {
		t.Errorf("failed verification: exit %d, %v", got.code, e)
	}
	// -ls with no configuration at all, and an unknown method with a suggestion.
	got, _ = compatRun(t, map[string]string{"CLOUDINARY_URL": ""}, noRequest(t), "utils", "-ls", "--json")
	if got.code != 0 || strings.Count(got.stdout, `"method"`) != 9 {
		t.Errorf("-ls: exit %d, stdout %q", got.code, got.stdout)
	}
	got, _ = compatRun(t, env, noRequest(t), "utils", "cloudinary_ur", "sample", "--json")
	if e := errorOf(t, got.stderr); got.code != 2 || !strings.Contains(e["fix"].(string), "cloudinary_url") {
		t.Errorf("unknown method: %v", e)
	}
	// An API secret given on the command line is masked wherever it would appear.
	got, _ = compatRun(t, env, noRequest(t), "utils", "api_sign_request", `{"a":"1"}`, "given-secret-12345", "x=1", "--json")
	if got.code != 2 || strings.Contains(got.stderr, "given-secret-12345") {
		t.Errorf("api_sign_request x=1: exit %d, stderr %q", got.code, got.stderr)
	}
}

// A sign-in configuration has no API secret: the utilities that sign fail cleanly, naming the
// fix; an unsigned URL still builds.
func TestOldUtilsSignIn(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	access, refresh := r.srv.Issue()
	r.seed(t, access, refresh, "demo")
	res := r.run(t, runOpts{}, "utils", "private_download_url", "sample", "jpg", "--json")
	if e := errorOf(t, res.stderr); res.code != 3 || e["code"] != "AUTH_MISSING" || !strings.Contains(e["message"].(string), "sign-in") {
		t.Errorf("signed: exit %d, %v", res.code, e)
	}
	res = r.run(t, runOpts{}, "utils", "cloudinary_url", "sample")
	if res.code != 0 || res.stdout != "http://res.cloudinary.com/demo/image/upload/sample\n" {
		t.Errorf("unsigned: exit %d, %q %q", res.code, res.stdout, res.stderr)
	}
}

// --- provisioning ------------------------------------------------------------------------------

// The account's key pair authenticates; the cloud's never goes to the account endpoints, and
// the provisioning secret reaches neither stream.
func TestOldProvisioning(t *testing.T) {
	t.Parallel()
	env := map[string]string{"CLOUDINARY_URL": "cloudinary://key:" + testSecret + "@demo", "CLOUDINARY_ACCOUNT_URL": oldAcctURL}
	got, api := compatRun(t, env, answering(200, `{"sub_accounts":[{"id":"sa1","name":"A"}]}`), "provisioning", "sub_accounts", "--json")
	reqs := api.requests()
	if got.code != 0 || len(reqs) != 1 {
		t.Fatalf("sub_accounts: exit %d, %d requests, %s", got.code, len(reqs), got.stderr)
	}
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("provkey:"+oldAcctSecret))
	if reqs[0].Method != http.MethodGet || reqs[0].URL.Path != "/v1_1/provisioning/accounts/acct-old/sub_accounts" || reqs[0].Header.Get("Authorization") != want {
		t.Errorf("request %s %s, auth matches %v", reqs[0].Method, reqs[0].URL.Path, reqs[0].Header.Get("Authorization") == want)
	}
	if !strings.Contains(got.stdout, `"sa1"`) || strings.Contains(got.stdout+got.stderr, oldAcctSecret) {
		t.Errorf("stdout %q, stderr %q", got.stdout, got.stderr)
	}
	// A delete asks first: off a terminal it is refused naming -F and --yes; --dry-run sends
	// nothing and shows the request with the authorization masked.
	got, api = compatRun(t, env, noRequest(t), "provisioning", "delete_user", "u1", "--json")
	if e := errorOf(t, got.stderr); got.code != 2 || e["fix"] != "Pass -F or --yes to confirm." || len(api.requests()) != 0 {
		t.Errorf("delete_user: exit %d, %v", got.code, e)
	}
	got, api = compatRun(t, env, noRequest(t), "provisioning", "delete_user", "u1", "--dry-run", "--json")
	if got.code != 0 || len(api.requests()) != 0 || !strings.Contains(got.stdout, `"DELETE"`) || strings.Contains(got.stdout+got.stderr, oldAcctSecret) {
		t.Errorf("--dry-run: exit %d, stdout %q", got.code, got.stdout)
	}
	got, api = compatRun(t, env, answering(200, `{"message":"ok"}`), "provisioning", "delete_user", "u1", "-F", "--json")
	if got.code != 0 || len(api.requests()) != 1 || api.requests()[0].Method != http.MethodDelete {
		t.Errorf("-F: exit %d, %d requests", got.code, len(api.requests()))
	}
	// No account address: AUTH_MISSING naming it, nothing sent. create_cloud names cld init.
	got, api = compatRun(t, map[string]string{"CLOUDINARY_ACCOUNT_URL": ""}, noRequest(t), "provisioning", "users", "--json")
	if e := errorOf(t, got.stderr); got.code != 3 || !strings.Contains(e["fix"].(string), "CLOUDINARY_ACCOUNT_URL") || len(api.requests()) != 0 {
		t.Errorf("no account: exit %d, %v", got.code, e)
	}
	got, _ = compatRun(t, env, noRequest(t), "provisioning", "create_cloud", "--json")
	if e := errorOf(t, got.stderr); got.code != 2 || !strings.Contains(e["fix"].(string), "cld init --claimable") {
		t.Errorf("create_cloud: %v", e)
	}
}

// --- collections -------------------------------------------------------------------------------

func TestOldCollectionsReadme(t *testing.T) {
	t.Parallel()
	env := map[string]string{"CLOUDINARY_URL": "cloudinary://key:" + testSecret + "@demo"}
	for _, c := range []struct {
		args       []string
		method     string
		path, body string
	}{
		{[]string{"collections", "create_collection", "Summer campaign", "-o", "description", "Campaign assets"},
			"POST", "/v2/asset_management/demo/collections", `{"description": "Campaign assets", "name": "Summer campaign"}`},
		{[]string{"collections", "add_collection_assets", "col1", `["aid1"]`},
			"POST", "/v2/asset_management/demo/collections/col1/assets", `["aid1"]`},
		{[]string{"collections", "create_collection_public_page", "col1"},
			"POST", "/v2/asset_management/demo/collections/col1/public_pages", `{}`},
		{[]string{"collections", "create_collection", "Summer images", "-o", "type", "dynamic", "-O", "configuration", `{"expression": "tags=summer"}`},
			"POST", "/v2/asset_management/demo/collections", `{"type": "dynamic", "configuration": {"expression": "tags=summer"}, "name": "Summer images"}`},
	} {
		got, api := compatRun(t, env, answering(200, `{"id":"col1"}`), append(c.args, "--json")...)
		reqs := api.requests()
		if got.code != 0 || len(reqs) != 1 {
			t.Errorf("%q: exit %d, %d requests, %s", c.args, got.code, len(reqs), got.stderr)
			continue
		}
		s, _ := readSeen(reqs[0])
		gotBody, _ := json.Marshal(s.jsonBody)
		var want any
		_ = json.Unmarshal([]byte(c.body), &want)
		wantBody, _ := json.Marshal(want)
		if reqs[0].Method != c.method || reqs[0].URL.Path != c.path || string(gotBody) != string(wantBody) || s.auth != "basic" {
			t.Errorf("%q: %s %s %s (%s), want %s %s %s", c.args, reqs[0].Method, reqs[0].URL.Path, gotBody, s.auth, c.method, c.path, wantBody)
		}
		if strings.Contains(got.stdout+got.stderr, testSecret) {
			t.Errorf("%q: the secret reached a stream", c.args)
		}
	}
	// delete_collection asks first off a terminal.
	got, api := compatRun(t, env, noRequest(t), "collections", "delete_collection", "col1", "--json")
	if got.code != 2 || len(api.requests()) != 0 {
		t.Errorf("delete_collection: exit %d", got.code)
	}
}

// runSealed runs args in the rig with the real sender sealed to loopback (signintest.Sealed),
// so a refresh that tried to leave this machine would fail rather than go out.
func (r *signinRig) runSealed(t *testing.T, args ...string) result {
	t.Helper()
	rc, _ := r.rc(runOpts{})
	rc.HTTP = sealedReal(t, rc, "")
	res := runWith(context.Background(), rc, args)
	r.noTokens(t, res)
	return res
}

// --- config -r / -ra ---------------------------------------------------------------------------

func TestConfigRefreshSignIn(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	access, refresh := r.srv.IssueExpired()
	r.seed(t, access, refresh, "demo", "demo2")
	// --dry-run refreshes nothing.
	res := r.runSealed(t, "config", "-r", "demo", "--dry-run", "--json")
	if res.code != 0 || !strings.Contains(res.stdout, `"action":"would refresh"`) || r.srv.Refreshes() != 0 {
		t.Fatalf("dry run: exit %d, %q, %d refreshes", res.code, res.stdout, r.srv.Refreshes())
	}
	// Expired: refreshed once, with the new expiry.
	res = r.runSealed(t, "config", "-r", "demo", "--json")
	var rec map[string]any
	_ = json.Unmarshal([]byte(res.stdout), &rec)
	if res.code != 0 || rec["action"] != "refreshed" || rec["account_id"] != r.srv.Account || rec["access_expires_at"] == "" || r.srv.Refreshes() != 1 {
		t.Fatalf("-r demo: exit %d, %q %s", res.code, res.stdout, res.stderr)
	}
	// Now fresh: kept, as the old --refresh kept a fresh token; -f refreshes it anyway.
	res = r.runSealed(t, "config", "--refresh", "demo2", "--json")
	if res.code != 0 || !strings.Contains(res.stdout, `"action":"fresh"`) || r.srv.Refreshes() != 1 {
		t.Errorf("fresh: exit %d, %q", res.code, res.stdout)
	}
	res = r.runSealed(t, "config", "-r", "demo", "-f", "--json")
	if res.code != 0 || !strings.Contains(res.stdout, `"action":"refreshed"`) || r.srv.Refreshes() != 2 {
		t.Errorf("-f: exit %d, %q, %d refreshes", res.code, res.stdout, r.srv.Refreshes())
	}
	// -r with no name: the configuration in use (the default, demo).
	res = r.runSealed(t, "config", "-r", "--json")
	if res.code != 0 || !strings.Contains(res.stdout, `"name":"demo"`) {
		t.Errorf("-r: exit %d, %q %s", res.code, res.stdout, res.stderr)
	}
	// -ra: one item per sign-in, naming its configurations; with -f it refreshes.
	res = r.runSealed(t, "config", "-ra", "-f", "--json")
	if res.code != 0 || !strings.Contains(res.stdout, `"configurations":"demo,demo2"`) || r.srv.Refreshes() != 3 {
		t.Errorf("-ra -f: exit %d, %q, %d refreshes", res.code, res.stdout, r.srv.Refreshes())
	}
	// The rotated tokens were stored and are the ones in use.
	if pair := r.tokens(t, r.srv.Account); pair.Refresh == refresh || !r.srv.Live(pair.Refresh) {
		t.Error("the refreshed tokens were not stored")
	}
}

// The sign-in's refresh failing (its refresh token revoked) is its error, naming cld login.
func TestConfigRefreshSignInFails(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	access, _ := r.srv.IssueExpired()
	r.seed(t, access, "ory_rt_unknown", "demo")
	res := r.runSealed(t, "config", "-r", "demo", "--json")
	if e := errorOf(t, res.stderr); res.code == 0 || !strings.Contains(e["fix"].(string), "cld login") {
		t.Errorf("exit %d, %v", res.code, e)
	}
	res = r.runSealed(t, "config", "-ra", "--json")
	if res.code != 11 || !strings.Contains(res.stdout, `"ok":false`) {
		t.Errorf("-ra: exit %d, %q", res.code, res.stdout)
	}
}

// --- help and examples of the hidden old-grammar commands ---------------------------------------

// cld utils, provisioning and collections --help, byte for byte, and every example runs: the
// reads against the stand-in, the writes with --dry-run. They are hidden from root help, so the
// discovery test that walks root help does not reach them.
func TestOldCommandsHelpAndExamples(t *testing.T) {
	t.Parallel()
	env := map[string]string{"CLOUDINARY_URL": "cloudinary://key:" + testSecret + "@demo", "CLOUDINARY_ACCOUNT_URL": oldAcctURL}
	for _, f := range []string{"utils", "provisioning", "collections"} {
		want := readGolden(t, "help/"+f+".golden")
		got, _ := compatRun(t, env, noRequest(t), f, "--help")
		if got.code != 0 || got.stdout != want {
			t.Errorf("%s --help differs from its golden:\n%s", f, got.stdout)
		}
		examples := helpSection(got.stdout, "Examples")
		if len(examples) == 0 {
			t.Errorf("%s --help has no examples", f)
		}
		for _, ex := range examples {
			args := strings.Fields(strings.TrimPrefix(ex, "cld "))
			res, _ := compatRun(t, env, answering(200, `{"data":[],"sub_accounts":[]}`), args...)
			if res.code != 0 || res.stdout == "" {
				t.Errorf("example %q: exit %d, stdout %q, stderr %q", ex, res.code, res.stdout, res.stderr)
			}
		}
	}
	// admin and uploader help name the three in one line.
	for _, f := range []string{"admin", "uploader"} {
		if !strings.Contains(readGolden(t, "help/"+f+".golden"), "cld utils, cld provisioning and cld collections, each with -ls") {
			t.Errorf("%s help does not name the other old-grammar commands", f)
		}
	}
}

// --- edge cases --------------------------------------------------------------------------------

// The confirmation of a provisioning delete names the account the request goes to: the one
// account_id= gives, at a terminal and off one.
func TestOldProvisioningConfirmNamesTargetAccount(t *testing.T) {
	t.Parallel()
	env := map[string]string{"CLOUDINARY_ACCOUNT_URL": oldAcctURL}
	got, api := compatRun(t, env, noRequest(t), "provisioning", "delete_user", "u1", "account_id=other9", "--json")
	if e := errorOf(t, got.stderr); got.code != 2 || !strings.Contains(e["message"].(string), "account other9") ||
		strings.Contains(e["message"].(string), "acct-old") || len(api.requests()) != 0 {
		t.Errorf("off a terminal: exit %d, %v", got.code, e)
	}
	// At a terminal: the question names other9; "n" sends nothing.
	rc, api := compatCtx(t, env, noRequest(t))
	rc.Stdin = strings.NewReader("n\n")
	rc.StdinIsTerminal = true
	got = runWith(context.Background(), rc, []string{"provisioning", "delete_user", "u1", "account_id=other9"})
	if got.code != 130 || !strings.Contains(got.stderr, "on account other9") || strings.Contains(got.stderr, "acct-old") || len(api.requests()) != 0 {
		t.Errorf("terminal: exit %d, stderr %q", got.code, got.stderr)
	}
	// "y" sends the DELETE to other9.
	rc, api = compatCtx(t, env, answering(200, `{"message":"ok"}`))
	rc.Stdin = strings.NewReader("y\n")
	rc.StdinIsTerminal = true
	got = runWith(context.Background(), rc, []string{"provisioning", "delete_user", "u1", "account_id=other9"})
	if reqs := api.requests(); got.code != 0 || len(reqs) != 1 || reqs[0].URL.Path != "/v1_1/provisioning/accounts/other9/users/u1" {
		t.Errorf("terminal yes: exit %d, %d requests, %s", got.code, len(reqs), got.stderr)
	}
}

// A secret typed in the wrong slot of api_sign_request reaches neither stream, in text or JSON.
func TestOldUtilsSecretInWrongSlot(t *testing.T) {
	t.Parallel()
	const typed = "typed-secret-0123456789"
	for _, args := range [][]string{
		{"utils", "api_sign_request", `{"a":"b"}`, "sha1", typed, "--json"},
		{"utils", "api_sign_request", `{"a":"b"}`, "sha1", typed},
		{"utils", "api_sign_request", `{"a":"b"}`, typed, typed + "x", "--json"},
		{"utils", "cloudinary_url", "sample", "-o", "api_secret", typed, "--json"},
	} {
		got, _ := compatRun(t, nil, noRequest(t), args...)
		if got.code == 0 || strings.Contains(got.stdout+got.stderr, typed) {
			t.Errorf("%q: exit %d, the secret reached a stream: %s", args, got.code, got.stderr)
		}
	}
}

func TestOldUtilsMessages(t *testing.T) {
	t.Parallel()
	got, _ := compatRun(t, nil, noRequest(t), "utils", "verify_api_response_signature", "sample", "1", "abc", "--json")
	if e := errorOf(t, got.stderr); got.code != 3 || strings.Contains(e["message"].(string), "valid_for") {
		t.Errorf("verify_api_response_signature: %v", e)
	}
	got, _ = compatRun(t, nil, noRequest(t), "utils", "cloudinary_url", "", "--json")
	if e := errorOf(t, got.stderr); got.code != 2 || strings.Contains(got.stderr, "ID field") || !strings.Contains(e["fix"].(string), "cloudinary_url sample") {
		t.Errorf("empty source: exit %d, %v", got.code, e)
	}
}

// Typos of the hidden old-grammar commands are suggested.
func TestOldCommandsSuggested(t *testing.T) {
	t.Parallel()
	for word, want := range map[string]string{"utls": "cld utils", "provision": "cld provisioning", "collection": "cld collections"} {
		got := runArgs([]string{word, "--json"})
		if e := errorOf(t, got.stderr); got.code != 2 || !strings.Contains(e["fix"].(string), "`"+want+"`") {
			t.Errorf("%s: %v", word, e)
		}
	}
}

// -version is the flag parser's unknown flag, not -v ersion; -v=INFO is accepted.
func TestOldVerbosityEdgeSpellings(t *testing.T) {
	t.Parallel()
	got := runArgs([]string{"-version", "--json"})
	if e := errorOf(t, got.stderr); got.code != 2 || strings.Contains(e["message"].(string), "verbosity") {
		t.Errorf("-version: %v", e)
	}
	if got := runArgs([]string{"-v=INFO", "errors", "--json"}); got.code != 0 || !strings.Contains(got.stderr, VerbosityWarning) {
		t.Errorf("-v=INFO: exit %d, %q", got.code, got.stderr)
	}
}

// --profile and -C naming no configuration fail for provisioning as for every command.
func TestOldProvisioningUnknownProfile(t *testing.T) {
	t.Parallel()
	env := map[string]string{"CLOUDINARY_ACCOUNT_URL": oldAcctURL}
	for _, args := range [][]string{
		{"--profile", "nosuch", "provisioning", "users", "--json"},
		{"-C", "nosuch", "provisioning", "users", "--json"},
	} {
		got, api := compatRun(t, env, noRequest(t), args...)
		if got.code == 0 || len(api.requests()) != 0 {
			t.Errorf("%q: exit %d, %d requests", args, got.code, len(api.requests()))
		}
	}
}

// config -r edge cases: a dry run says "Dry run:" once; extra or empty names are usage errors
// naming -r; -ra warns about the old CLI's sign-ins it passed over, naming cld login.
func TestConfigRefreshEdges(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	access, refresh := r.srv.Issue()
	r.seed(t, access, refresh, "demo")
	res := r.runSealed(t, "config", "-r", "demo", "--dry-run")
	if res.code != 0 || strings.Count(res.stderr, "Dry run") != 1 {
		t.Errorf("dry run: %q", res.stderr)
	}
	for _, args := range [][]string{{"config", "-r", "a", "b", "--json"}, {"config", "--refresh=a", "b", "--json"}, {"config", "-ra", "a", "--json"}} {
		res = r.runSealed(t, args...)
		if e := errorOf(t, res.stderr); res.code != 2 || !strings.Contains(e["fix"].(string), "-r") {
			t.Errorf("%q: %v", args, e)
		}
	}
	res = r.runSealed(t, "config", "-r", "", "--json")
	if e := errorOf(t, res.stderr); res.code != 2 || !strings.Contains(e["message"].(string), "empty") {
		t.Errorf("empty name: %v", e)
	}
	// An old CLI sign-in in config.json is passed over by -ra, with a warning.
	if err := os.WriteFile(filepath.Join(r.home, "config.json"), []byte(`{"oldone": "cloudinary://demo?oauth_token=old-token-value-123"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	res = r.runSealed(t, "config", "-ra", "--json")
	if res.code != 0 || !strings.Contains(res.stderr, "oldone") || !strings.Contains(res.stderr, "cld login") || strings.Contains(res.stderr, "old-token-value") {
		t.Errorf("-ra: exit %d, %q", res.code, res.stderr)
	}
}

// -vv is not the flag parser's: the fix says -v takes a level.
func TestOldVerbosityStacked(t *testing.T) {
	t.Parallel()
	got := runArgs([]string{"-vv", "utils", "-ls", "--json"})
	if e := errorOf(t, got.stderr); got.code != 2 || !strings.Contains(e["fix"].(string), "-v INFO") {
		t.Errorf("-vv: %v", e)
	}
}
