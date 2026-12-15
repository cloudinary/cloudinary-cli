package cli

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// whoamiTable is the table output of `cld whoami` with testCloudURL from the environment.
// It leaves out the claimed, expires_at and claim_url rows, which cannot apply to an API-key
// configuration that is not a claimable cloud; --json keeps them (whoamiJSON).
const whoamiTable = "cloud_name: demo\napi_key: 123456789012345\napi_secret: ****\nsource: env:CLOUDINARY_URL\n" +
	"api_host: https://api.cloudinary.com\nstatus: ok\n"

// whoamiJSON is its --json output.
const whoamiJSON = `{"cloud_name":"demo","api_key":"123456789012345","api_secret":"****","source":"env:CLOUDINARY_URL",` +
	`"api_host":"https://api.cloudinary.com","status":"ok","claimed":null,"expires_at":"","claim_url":""}` + "\n"

// addressForm is the documented address form, as fixes must print it.
const addressForm = "cloudinary://<api_key>:<api_secret>@<cloud_name>"

// TestFixesShowTheAddressForm: in text mode too, the AUTH_MISSING, malformed-URL and missing
// -c fixes print the address form, not a masked one.
func TestFixesShowTheAddressForm(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		env  map[string]string
		args []string
		fix  string
	}{
		{"AUTH_MISSING", nil, []string{"whoami"},
			"Fix: Run cld init (a temporary cloud, no account needed) or cld login (browser sign-in), set CLOUDINARY_URL=" + addressForm + ", or pass --profile <name> to use a saved configuration.\n"},
		{"malformed", map[string]string{"CLOUDINARY_URL": "nonsense"}, []string{"whoami"}, "Fix: Use the form " + addressForm + ".\n"},
		{"-c missing", nil, []string{"-c"}, "Fix: Pass a value: -c " + addressForm + ".\n"},
	}
	for _, c := range cases {
		rc, _, _ := runctx.NewTest("", c.env)
		got := runWith(context.Background(), rc, c.args)
		if !strings.HasSuffix(got.stderr, c.fix) {
			t.Errorf("%s: stderr %q, want it to end %q", c.name, got.stderr, c.fix)
		}
	}
}

// parseSummary parses the last line of stderr as a summary line.
func parseSummary(t *testing.T, stderr string) summaryOf {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(stderr, "\n"), "\n")
	var s summaryOf
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &s); err != nil {
		t.Fatalf("last stderr line is not a summary: %q", stderr)
	}
	return s
}

// wantError checks a --json failure: exit code, empty stdout, the code in the summary line.
func wantError(t *testing.T, where string, got result, code clierr.Code) summaryOf {
	t.Helper()
	if got.code != clierr.ExitCode(code) || got.stdout != "" {
		t.Errorf("%s: exit %d, stdout %q; want exit %d and no stdout; stderr %q", where, got.code, got.stdout, clierr.ExitCode(code), got.stderr)
	}
	s := parseSummary(t, got.stderr)
	if s.OK || s.Error == nil || s.Error.Code != string(code) {
		t.Fatalf("%s: summary %q, want %s", where, got.stderr, code)
	}
	if s.Error.Fix == "" {
		t.Errorf("%s: no fix", where)
	}
	return s
}

func TestWhoamiOutputModes(t *testing.T) {
	t.Parallel()
	const outcome = "Using demo from env:CLOUDINARY_URL; the service accepts these credentials.\n"
	cases := []struct {
		args []string
		want result
	}{
		{[]string{"whoami"}, result{stdout: whoamiTable, stderr: outcome}},
		{[]string{"whoami", "--json"}, result{stdout: whoamiJSON, stderr: `{"ok":true}` + "\n"}},
		{[]string{"whoami", "--ndjson"}, result{stdout: whoamiJSON, stderr: outcome}},
		{[]string{"whoami", "-q"}, result{stdout: "demo\n", stderr: outcome}},
		{[]string{"whoami", "--fields", "cloud_name,source"}, result{stdout: "cloud_name: demo\nsource: env:CLOUDINARY_URL\n", stderr: outcome}},
		{[]string{"whoami", "--fields", "cloud_name,source", "--json"}, result{
			stdout: `{"cloud_name":"demo","source":"env:CLOUDINARY_URL"}` + "\n", stderr: `{"ok":true}` + "\n"}},
		{[]string{"whoami", "--no-check"}, result{stdout: strings.Replace(whoamiTable, "status: ok", "status: not checked", 1),
			stderr: "Using demo from env:CLOUDINARY_URL; not checked.\n"}},
	}
	for _, c := range cases {
		rc, api := offlineTest(nil)
		got := runWith(context.Background(), rc, c.args)
		check(t, fmt.Sprintf("%q", c.args), got, c.want)
		reqs := api.requests()
		if slices.Contains(c.args, "--no-check") {
			if len(reqs) != 0 {
				t.Errorf("%q: %d requests, want none", c.args, len(reqs))
			}
			continue
		}
		if len(reqs) != 1 {
			t.Fatalf("%q: %d requests, want 1 ping", c.args, len(reqs))
		}
		r := reqs[0]
		if r.Method != "GET" || r.URL.String() != "https://api.cloudinary.com/v1_1/demo/ping" {
			t.Errorf("%q: request %s %s, want GET https://api.cloudinary.com/v1_1/demo/ping", c.args, r.Method, r.URL)
		}
		wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(testAPIKey+":"+testAPISecret))
		if r.Header.Get("Authorization") != wantAuth {
			t.Errorf("%q: Authorization header is not the basic-auth value of the key pair", c.args)
		}
	}
}

// TestWhoamiDryRun: whoami only reads, so --dry-run sends no ping and prints no data; with
// --no-check, which sends nothing anyway, it shows the credentials as without --dry-run.
func TestWhoamiDryRun(t *testing.T) {
	t.Parallel()
	rc, api := offlineTest(nil)
	got := runWith(context.Background(), rc, []string{"whoami", "--dry-run", "--json"})
	check(t, "--dry-run", got, result{stdout: "", stderr: readOnlyDryRunSummary + "\n"})
	if n := len(api.requests()); n != 0 {
		t.Errorf("%d requests, want none", n)
	}
	rc, api = offlineTest(nil)
	got = runWith(context.Background(), rc, []string{"whoami", "--no-check", "--dry-run", "--json"})
	if got.code != 0 || !strings.Contains(got.stdout, `"status":"not checked"`) || len(api.requests()) != 0 {
		t.Errorf("--no-check --dry-run: exit %d, %d requests, stdout %q", got.code, len(api.requests()), got.stdout)
	}
}

func TestWhoamiAuthMissing(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"whoami", "--json"}, {"whoami", "--no-check", "--json"}} {
		rc, _, _ := runctx.NewTest("", nil)
		api := &fakeAPI{}
		rc.HTTP = api
		got := runWith(context.Background(), rc, args)
		s := wantError(t, fmt.Sprintf("%q", args), got, clierr.AuthMissing)
		if got.code != 3 {
			t.Errorf("%q: exit %d, want 3", args, got.code)
		}
		// The fix shows the address form unmasked: the cloudinary:// rule keeps the placeholder.
		if s.Error.Fix != "Run cld init (a temporary cloud, no account needed) or cld login (browser sign-in), set CLOUDINARY_URL="+addressForm+", or pass --profile <name> to use a saved configuration." {
			t.Errorf("%q: fix %q, want CLOUDINARY_URL=%s and --profile", args, s.Error.Fix, addressForm)
		}
		if n := len(api.requests()); n != 0 {
			t.Errorf("%q: %d requests with no credentials, want none", args, n)
		}
	}
}

func TestWhoamiRejected(t *testing.T) {
	t.Parallel()
	rc, api := offlineTest(nil)
	api.respond = answering(401, `{"error":{"message":"Invalid credentials"}}`)
	got := runWith(context.Background(), rc, []string{"whoami", "--json"})
	s := wantError(t, "401", got, clierr.AuthInvalid)
	if s.Error.APIMessage == nil || *s.Error.APIMessage != "Invalid credentials" || s.Error.HTTPStatus != 401 {
		t.Errorf("401: summary error %+v, want the server's message and status 401", *s.Error)
	}
	const fix = "Check the API key and secret for demo: cld whoami --no-check shows which credentials are in use."
	if s.Error.Fix != fix {
		t.Errorf("401: fix %q, want %q", s.Error.Fix, fix)
	}

	rc, api = offlineTest(nil)
	api.respond = answering(403, `{"error":{"message":"Forbidden for this key"}}`)
	wantError(t, "403", runWith(context.Background(), rc, []string{"whoami", "--json"}), clierr.Forbidden)
}

// savedConfig writes an old-CLI config file, and its lock file, into a new temp home and
// returns the home and a snapshot function: the names and SHA-256 of every file in the config
// directory.
func savedConfig(t *testing.T, entries map[string]string) (home string, snapshot func() map[string][32]byte) {
	t.Helper()
	home = t.TempDir()
	dir := filepath.Join(home, ".cloudinary-cli")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json.lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot = func() map[string][32]byte {
		t.Helper()
		out := map[string][32]byte{}
		for _, d := range []string{home, dir} {
			list, err := os.ReadDir(d)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range list {
				p := filepath.Join(d, e.Name())
				if e.IsDir() {
					out[p] = [32]byte{}
					continue
				}
				b, err := os.ReadFile(p)
				if err != nil {
					t.Fatal(err)
				}
				out[p] = sha256.Sum256(b)
			}
		}
		return out
	}
	return home, snapshot
}

// Fake saved configurations. None is real.
const (
	prodSecret    = "fakePRODsavedSECRET00001"
	stagingSecret = "fakeSTAGINGsavedSECRET02"
)

var savedEntries = map[string]string{
	"__default__": "prod",
	"prod":        "cloudinary://111111111111111:" + prodSecret + "@prodcloud",
	"staging":     "cloudinary://222222222222222:" + stagingSecret + "@stagecloud",
	"browser":     "cloudinary://@browsercloud?oauth_token=fakeOAUTHtoken0001",
}

func TestWhoamiSavedProfiles(t *testing.T) {
	t.Parallel()
	home, snapshot := savedConfig(t, savedEntries)
	before := snapshot()
	run := func(env map[string]string, args ...string) result {
		rc, _ := offlineTest(env)
		rc.HomeDir = home
		return runWith(context.Background(), rc, args)
	}
	sourceOf := func(where string, got result) map[string]string {
		t.Helper()
		var obj map[string]string
		if got.code != 0 || json.Unmarshal([]byte(got.stdout), &obj) != nil {
			t.Fatalf("%s: exit %d, stdout %q, stderr %q", where, got.code, got.stdout, got.stderr)
		}
		return obj
	}

	for _, args := range [][]string{
		{"--profile", "staging", "whoami", "--json"},
		{"whoami", "--profile", "staging", "--json"},
		{"-C", "staging", "whoami", "--json"},
		{"--config_saved", "staging", "whoami", "--json"},
		{"--config_saved=staging", "--json", "whoami"},
	} {
		obj := sourceOf(fmt.Sprintf("%q", args), run(nil, args...))
		if obj["cloud_name"] != "stagecloud" || obj["source"] != "flag:--profile staging" || obj["api_key"] != "222222222222222" {
			t.Errorf("%q: %v, want stagecloud from flag:--profile staging", args, obj)
		}
	}

	// The stored default beats CLOUDINARY_URL, as in the old CLI.
	obj := sourceOf("default", run(nil, "whoami", "--json"))
	if obj["cloud_name"] != "prodcloud" || obj["source"] != "config:prod (default)" {
		t.Errorf("default: %v, want prodcloud from config:prod (default)", obj)
	}

	// -c on the command line beats the stored default.
	obj = sourceOf("-c", run(nil, "-c", "cloudinary://333333333333333:fakeFLAGurlSECRET0003@flagcloud", "whoami", "--json"))
	if obj["cloud_name"] != "flagcloud" || obj["source"] != "flag:-c" {
		t.Errorf("-c: %v, want flagcloud from flag:-c", obj)
	}

	// An unknown name is USAGE with the closest saved names.
	s := wantError(t, "unknown", run(nil, "--profile", "stagin", "whoami", "--json"), clierr.Usage)
	if !strings.Contains(s.Error.Fix, "staging") {
		t.Errorf("unknown profile: fix %q does not offer staging", s.Error.Fix)
	}

	// A browser sign-in entry is AUTH_MISSING: sign-in is not supported yet.
	s = wantError(t, "oauth", run(nil, "--profile", "browser", "whoami", "--json"), clierr.AuthMissing)
	if !strings.Contains(s.Error.Message, "sign-in") || !strings.Contains(s.Error.Fix, "API key") {
		t.Errorf("oauth: error %+v, want a sign-in message and an API key fix", *s.Error)
	}

	// The config file, its lock file and the directories are unchanged, and nothing was added.
	after := snapshot()
	if len(after) != len(before) {
		t.Errorf("files changed: before %d, after %d", len(before), len(after))
	}
	for p, h := range before {
		if after[p] != h {
			t.Errorf("%s changed or was removed", p)
		}
	}
}

func TestWhoamiCredentialFlagConflicts(t *testing.T) {
	t.Parallel()
	const url = "cloudinary://333333333333333:fakeFLAGurlSECRET0003@flagcloud"
	for _, args := range [][]string{
		{"--profile", "a", "-c", url, "whoami", "--json"},
		{"-c", url, "whoami", "--profile", "a", "--json"},
		{"-C", "a", "--profile", "b", "whoami", "--json"},
		{"-C", "a", "-c", url, "whoami", "--json"},
		{"-c", url, "--config_saved", "a", "whoami", "--json"},
	} {
		rc, api := offlineTest(nil)
		got := runWith(context.Background(), rc, args)
		s := wantError(t, fmt.Sprintf("%q", args), got, clierr.Usage)
		if s.Error.Fix != "Pass only one of --profile and -c." {
			t.Errorf("%q: fix %q", args, s.Error.Fix)
		}
		if strings.Contains(got.stderr, "fakeFLAGurlSECRET0003") {
			t.Errorf("%q: the -c secret reached stderr: %q", args, got.stderr)
		}
		if n := len(api.requests()); n != 0 {
			t.Errorf("%q: %d requests, want none", args, n)
		}
	}
}

func TestWhoamiMalformedURL(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"nonsense-NOTAURLsecret77", "cloudinary://onlyKEY77:@cloudx", "https://k:fakeHTTPSsecret777@cloud"} {
		rc, api := offlineTest(map[string]string{"CLOUDINARY_URL": bad})
		got := runWith(context.Background(), rc, []string{"whoami", "--json"})
		s := wantError(t, bad, got, clierr.Usage)
		if !strings.Contains(s.Error.Message, "CLOUDINARY_URL") {
			t.Errorf("%s: message %q does not name CLOUDINARY_URL", bad, s.Error.Message)
		}
		if s.Error.Fix != "Use the form "+addressForm+"." {
			t.Errorf("%s: fix %q, want the address form %s", bad, s.Error.Fix, addressForm)
		}
		for _, part := range []string{bad, "NOTAURLsecret77", "onlyKEY77", "fakeHTTPSsecret777"} {
			if strings.Contains(got.stderr, part) && strings.Contains(bad, part) {
				t.Errorf("%s: %q shown on stderr: %q", bad, part, got.stderr)
			}
		}
		if n := len(api.requests()); n != 0 {
			t.Errorf("%s: %d requests, want none", bad, n)
		}
	}
}

func TestWhoamiUploadPrefix(t *testing.T) {
	t.Parallel()
	rc, api := offlineTest(map[string]string{"CLOUDINARY_URL": testCloudURL + "?upload_prefix=https://api-eu.cloudinary.com"})
	got := runWith(context.Background(), rc, []string{"whoami", "--json"})
	if got.code != 0 || !strings.Contains(got.stdout, `"api_host":"https://api-eu.cloudinary.com"`) {
		t.Fatalf("exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
	reqs := api.requests()
	if len(reqs) != 1 || reqs[0].URL.String() != "https://api-eu.cloudinary.com/v1_1/demo/ping" {
		t.Errorf("requests %v, want one to https://api-eu.cloudinary.com/v1_1/demo/ping", reqs)
	}
}

func TestWhoamiHeaders(t *testing.T) {
	t.Parallel()
	wantUA := fmt.Sprintf("CloudinaryCLI/dev (Go; %s/%s)", runtime.GOOS, runtime.GOARCH)
	cases := []struct {
		name     string
		env      map[string]string
		args     []string
		referral string // "" means no header
	}{
		{"agent surface", map[string]string{"CLAUDECODE": "1"}, nil, `surface="claude-code"`},
		{"env referral", map[string]string{"CLAUDECODE": "1", "CLD_AGENT_REFERRAL": `model="opus"`}, nil,
			`surface="claude-code", model="opus"`},
		{"--referral beats env", map[string]string{"CLD_AGENT_REFERRAL": `model="opus"`}, []string{"--referral", "model=haiku, source=docs"},
			`model="haiku", source="docs"`},
		{"nothing known", nil, nil, ""},
		{"DO_NOT_TRACK", map[string]string{"CLAUDECODE": "1", "DO_NOT_TRACK": "1"}, []string{"--referral", "model=opus"}, ""},
	}
	for _, c := range cases {
		rc, api := offlineTest(c.env)
		got := runWith(context.Background(), rc, append(c.args, "whoami", "--json"))
		reqs := api.requests()
		if got.code != 0 || len(reqs) != 1 {
			t.Fatalf("%s: exit %d, %d requests; stderr %q", c.name, got.code, len(reqs), got.stderr)
		}
		h := reqs[0].Header
		if h.Get("User-Agent") != wantUA {
			t.Errorf("%s: User-Agent %q, want %q", c.name, h.Get("User-Agent"), wantUA)
		}
		v, ok := h["X-Cld-Agent-Referral"]
		switch {
		case c.referral == "" && ok:
			t.Errorf("%s: X-Cld-Agent-Referral %q sent, want none", c.name, v)
		case c.referral != "" && h.Get("X-Cld-Agent-Referral") != c.referral:
			t.Errorf("%s: X-Cld-Agent-Referral %q, want %q", c.name, h.Get("X-Cld-Agent-Referral"), c.referral)
		}
	}
}

// failingReader fails the test if stdin is read.
type failingReader struct{ t *testing.T }

func (r failingReader) Read([]byte) (int, error) {
	r.t.Error("stdin was read")
	return 0, io.EOF
}

func TestWhoamiNonInteractive(t *testing.T) {
	t.Parallel()
	for _, c := range nonInteractiveConditions() {
		rc, api := offlineTest(c.env)
		rc.Stdin = failingReader{t}
		rc.StdinIsTerminal, rc.StdoutIsTerminal, rc.StderrIsTerminal = c.terminal, c.terminal, c.terminal
		got := runWith(context.Background(), rc, append([]string{"whoami", "--json"}, c.flags...))
		check(t, c.name, got, result{stdout: whoamiJSON, stderr: `{"ok":true}` + "\n"})
		if len(api.requests()) != 1 {
			t.Errorf("%s: %d requests, want 1", c.name, len(api.requests()))
		}
	}
}

// TestWhoamiSecretNeverShown runs whoami in every output mode, on success and on each failure,
// with the secret from CLOUDINARY_URL, from the split variables, from -c and from a saved
// configuration, and requires that no secret, in any escaped form, nor the basic-auth value
// made from it, reaches either stream.
func TestWhoamiSecretNeverShown(t *testing.T) {
	t.Parallel()
	home, _ := savedConfig(t, savedEntries)
	const flagSecret = "fakeFLAGurlSECRET0003"
	flagURL := "cloudinary://333333333333333:" + flagSecret + "@flagcloud"
	secrets := []string{testAPISecret, prodSecret, stagingSecret, flagSecret, testCloudURL, flagURL, "fakeOAUTHtoken0001"}
	for _, s := range []string{testAPIKey + ":" + testAPISecret, "111111111111111:" + prodSecret, "333333333333333:" + flagSecret} {
		secrets = append(secrets, base64.StdEncoding.EncodeToString([]byte(s)))
	}
	var forms []string
	for _, s := range secrets {
		forms = append(forms, secretForms(s)...)
	}

	type setup struct {
		name    string
		env     map[string]string
		home    string
		pre     []string
		respond int // 0: ping ok
	}
	setups := []setup{
		{"env url", nil, "", nil, 0},
		{"split env", map[string]string{"CLOUDINARY_URL": "", "CLOUDINARY_CLOUD_NAME": "demo", "CLOUDINARY_API_KEY": testAPIKey,
			"CLOUDINARY_API_SECRET": testAPISecret}, "", nil, 0},
		{"-c", nil, "", []string{"-c", flagURL}, 0},
		{"saved default", nil, home, nil, 0},
		{"saved profile", nil, home, []string{"-C", "staging"}, 0},
		{"browser profile", nil, home, []string{"--profile", "browser"}, 0},
		{"unknown profile", nil, home, []string{"--profile", "nope"}, 0},
		{"conflict", nil, home, []string{"-c", flagURL, "--profile", "prod"}, 0},
		{"401", nil, "", nil, 401},
		{"403", nil, "", nil, 403},
		{"-c and 401", nil, "", []string{"-c", flagURL}, 401},
		{"500", nil, home, nil, 500},
	}
	modes := [][]string{nil, {"--json"}, {"--ndjson"}, {"-q"}, {"-0"}, {"--jq", "."}, {"--fields", "api_secret,api_key"}, {"--quiet"}, {"--no-check"}}
	for _, s := range setups {
		for _, m := range modes {
			rc, api := offlineTest(s.env)
			if s.home != "" {
				rc.HomeDir = s.home
			}
			if s.respond != 0 {
				api.respond = answering(s.respond, `{"error":{"message":"Rejected `+testAPISecret+`"}}`)
			}
			args := append(append(slices.Clone(s.pre), "whoami"), m...)
			got := runWith(context.Background(), rc, args)
			for _, f := range forms {
				if strings.Contains(got.stdout, f) || strings.Contains(got.stderr, f) {
					t.Errorf("%s %q: secret form %q shown; stdout %q, stderr %q", s.name, args, f, got.stdout, got.stderr)
				}
			}
		}
	}
}
