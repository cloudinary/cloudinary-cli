package config

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// Made-up credentials. Each test checks that no part of them reaches an error.
const (
	testKey    = "KEY987654321"
	testSecret = "SeCrEtVaLuE-abc_123"
)

func testURL(cloud string) string {
	return "cloudinary://" + testKey + ":" + testSecret + "@" + cloud
}

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

// writeConfig writes a config.json (and a lock file) in a new directory and returns it.
func writeConfig(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, FileName+".lock"), []byte("lock"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// assertCode checks err is a *clierr.Error with code, a Fix, and no part of the credentials.
func assertCode(t *testing.T, err error, code clierr.Code) *clierr.Error {
	t.Helper()
	var e *clierr.Error
	if !errors.As(err, &e) {
		t.Fatalf("error = %v (%T), want *clierr.Error %s", err, err, code)
	}
	if e.Code != code {
		t.Fatalf("code = %s (%q), want %s", e.Code, e.Message, code)
	}
	if e.Fix == "" {
		t.Errorf("%s error has no fix", code)
	}
	assertNoSecret(t, e.Message+" "+e.Fix+" "+e.Error())
	return e
}

func assertNoSecret(t *testing.T, text string) {
	t.Helper()
	for _, s := range []string{testKey, testSecret, testSecret[:8], testKey[:8], testKey + ":" + testSecret} {
		if strings.Contains(text, s) {
			t.Errorf("text contains a credential part %q: %q", s, text)
		}
	}
}

func TestParseURL(t *testing.T) {
	t.Parallel()
	c, err := ParseURL(testURL("democloud"), SourceEnvURL)
	if err != nil {
		t.Fatal(err)
	}
	if c.CloudName != "democloud" || c.APIKey != testKey || c.APISecret != testSecret {
		t.Errorf("parsed %q %q", c.CloudName, c.APIKey)
	}
	if c.APIHost != DefaultAPIHost || c.APIProxy != "" || c.ClaimURL != "" || c.Source != SourceEnvURL {
		t.Errorf("defaults: %+v", c)
	}
	if !c.Delivery.Secure || c.Delivery.PrivateCDN || c.Delivery.SecureDistribution != "" {
		t.Errorf("delivery defaults: %+v", c.Delivery)
	}
	if len(c.Options) != 0 {
		t.Errorf("options = %v", c.Options)
	}
}

func TestParseURLHosts(t *testing.T) {
	t.Parallel()
	for _, host := range []string{"https://api-eu.cloudinary.com", "https://api-ap.cloudinary.com", "http://127.0.0.1:8080"} {
		c, err := ParseURL(testURL("democloud")+"?upload_prefix="+host, SourceEnvURL)
		if err != nil {
			t.Fatal(err)
		}
		if c.APIHost != host || c.Options["upload_prefix"] != host {
			t.Errorf("APIHost = %q, want %q", c.APIHost, host)
		}
	}
	c, err := ParseURL(testURL("democloud")+"?upload_prefix=https://api-eu.cloudinary.com/", SourceEnvURL)
	if err != nil || c.APIHost != "https://api-eu.cloudinary.com" {
		t.Errorf("trailing slash: %q, %v", c.APIHost, err)
	}
}

func TestParseURLOptions(t *testing.T) {
	t.Parallel()
	raw := testURL("democloud") + "?api_proxy=http%3A%2F%2Fproxy.example%3A3128&signature_algorithm=sha256" +
		"&claim_url=https%3A%2F%2Fclaim.example%2Fx&cname=media.example.com&cdn_subdomain=true" +
		"&secure_cdn_subdomain=1&secure=false&custom%5Bnested%5D=v&empty=&dup=a&dup=b"
	c, err := ParseURL(raw, SourceFlagURL)
	if err != nil {
		t.Fatal(err)
	}
	if c.APIProxy != "http://proxy.example:3128" || c.ClaimURL != "https://claim.example/x" {
		t.Errorf("proxy %q claim %q", c.APIProxy, c.ClaimURL)
	}
	d := c.Delivery
	if d.CName != "media.example.com" || !d.CDNSubdomain || !d.SecureCDNSubdomain || d.Secure {
		t.Errorf("delivery %+v", d)
	}
	want := map[string]string{
		"api_proxy": "http://proxy.example:3128", "signature_algorithm": "sha256",
		"claim_url": "https://claim.example/x", "cname": "media.example.com", "cdn_subdomain": "true",
		"secure_cdn_subdomain": "1", "secure": "false", "custom[nested]": "v", "dup": "a",
	}
	if fmt.Sprint(c.Options) != fmt.Sprint(want) {
		t.Errorf("options = %v\nwant      %v", c.Options, want)
	}
}

func TestParseURLPathIsSecureDistribution(t *testing.T) {
	t.Parallel()
	c, err := ParseURL(testURL("democloud")+"/media.example.com", SourceEnvURL)
	if err != nil {
		t.Fatal(err)
	}
	if c.Delivery.SecureDistribution != "media.example.com" || !c.Delivery.PrivateCDN {
		t.Errorf("delivery %+v", c.Delivery)
	}
	c, err = ParseURL(testURL("democloud")+"/a.example?secure_distribution=b.example&private_cdn=false", SourceEnvURL)
	if err != nil {
		t.Fatal(err)
	}
	if c.Delivery.SecureDistribution != "b.example" || c.Delivery.PrivateCDN {
		t.Errorf("explicit options should win: %+v", c.Delivery)
	}
}

func TestParseURLErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, raw, source, wantMsg string
	}{
		{"empty", "", SourceEnvURL, "CLOUDINARY_URL is not a valid cloudinary:// address."},
		{"wrong scheme", "https://" + testKey + ":" + testSecret + "@democloud", SourceEnvURL, "CLOUDINARY_URL is not a valid cloudinary:// address."},
		{"no cloud", "cloudinary://" + testKey + ":" + testSecret + "@", SourceFlagURL, "The -c address is not a valid cloudinary:// address."},
		{"no secret", "cloudinary://" + testKey + "@democloud", SourceEnvURL, "CLOUDINARY_URL is not a valid cloudinary:// address."},
		{"empty secret", "cloudinary://" + testKey + ":@democloud", SourceEnvURL, "CLOUDINARY_URL is not a valid cloudinary:// address."},
		{"no key", "cloudinary://:" + testSecret + "@democloud", ProfileSource("prod"), "The saved configuration prod is not a valid cloudinary:// address."},
		{"no userinfo", "cloudinary://democloud", DefaultSource("main"), "The saved configuration main is not a valid cloudinary:// address."},
		{"bad escape", "cloudinary://" + testKey + ":" + testSecret + "%zz@democloud", SourceEnvURL, "CLOUDINARY_URL is not a valid cloudinary:// address."},
		{"control char", "cloudinary://" + testKey + ":" + testSecret + "@demo\x7fcloud", SourceEnvURL, "CLOUDINARY_URL is not a valid cloudinary:// address."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := ParseURL(tt.raw, tt.source)
			e := assertCode(t, err, clierr.Usage)
			if e.Message != tt.wantMsg {
				t.Errorf("message = %q, want %q", e.Message, tt.wantMsg)
			}
			if e.Fix != "Use the form cloudinary://<api_key>:<api_secret>@<cloud_name>." {
				t.Errorf("fix = %q", e.Fix)
			}
		})
	}
}

func TestParseURLBrowserSignIn(t *testing.T) {
	t.Parallel()
	_, err := ParseURL("cloudinary://democloud?oauth_token="+testSecret, ProfileSource("work"))
	e := assertCode(t, err, clierr.AuthMissing)
	if e.Message != "The saved configuration work is a sign-in of the old CLI, which cld cannot use." {
		t.Errorf("message = %q", e.Message)
	}
	if e.Fix != "Sign in again with cld login, or use an API key: set CLOUDINARY_URL=cloudinary://<api_key>:<api_secret>@<cloud_name>, or pick another configuration with --profile <name>." {
		t.Errorf("fix = %q", e.Fix)
	}
}

func TestPath(t *testing.T) {
	t.Parallel()
	if got := Path(env(map[string]string{"CLOUDINARY_HOME": "/x/y"}), "/home/u"); got != filepath.Join("/x/y", "config.json") {
		t.Errorf("CLOUDINARY_HOME: %q", got)
	}
	if got := Path(env(nil), "/home/u"); got != filepath.Join("/home/u", ".cloudinary-cli", "config.json") {
		t.Errorf("home: %q", got)
	}
	if got := Path(nil, "/home/u"); got != filepath.Join("/home/u", ".cloudinary-cli", "config.json") {
		t.Errorf("nil getenv: %q", got)
	}
}

func TestLoad(t *testing.T) {
	t.Parallel()
	dir := writeConfig(t, `{"prod":"`+testURL("p")+`","dev":"`+testURL("d")+`","__default__":"prod",`+
		`"__other__":"`+testURL("o")+`","num":5,"obj":{"a":"b"},"nil":null}`)
	f, err := Load(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	if !f.Exists || f.Default() != "prod" {
		t.Errorf("exists %v default %q", f.Exists, f.Default())
	}
	if got := f.Names(); !slices.Equal(got, []string{"dev", "prod"}) {
		t.Errorf("names = %v", got)
	}
	if _, ok := f.Lookup("__other__"); ok {
		t.Error("reserved name looked up")
	}
	if _, ok := f.Lookup("num"); ok {
		t.Error("non-string value kept")
	}
}

func TestLoadDefaultNamingNothing(t *testing.T) {
	t.Parallel()
	for _, content := range []string{
		`{"prod":"x","__default__":"gone"}`,
		`{"prod":"x","__default__":"__other__","__other__":"y"}`,
		`{"prod":"x","__default__":7}`,
	} {
		f, err := Load(filepath.Join(writeConfig(t, content), FileName))
		if err != nil {
			t.Fatal(err)
		}
		if f.Default() != "" {
			t.Errorf("%s: default = %q", content, f.Default())
		}
	}
}

func TestLoadMissing(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"", filepath.Join(t.TempDir(), "nope", FileName)} {
		f, err := Load(path)
		if err != nil || f.Exists || len(f.Names()) != 0 || f.Default() != "" {
			t.Errorf("Load(%q) = %+v, %v", path, f, err)
		}
	}
	var nilFile *File
	if nilFile.Names() != nil || nilFile.Default() != "" {
		t.Error("nil File")
	}
	if _, ok := nilFile.Lookup("x"); ok {
		t.Error("nil File lookup")
	}
}

func TestLoadMalformed(t *testing.T) {
	t.Parallel()
	// Zero bytes are not here: they are an empty file (TestLoadZeroBytes). White space alone is
	// still malformed, as Python's json.loads refuses it.
	for _, content := range []string{`not json ` + testSecret, `["a"]`, `"str"`, `null`, " \n", `{"a":"` + testSecret} {
		dir := writeConfig(t, content)
		path := filepath.Join(dir, FileName)
		_, err := Load(path)
		e := assertCode(t, err, clierr.IO)
		if !strings.Contains(e.Fix, path) || !strings.Contains(e.Fix, "cld did not change it") {
			t.Errorf("%q: fix = %q", content, e.Fix)
		}
	}
}

// TestLoadZeroBytes: a zero-byte file is an empty view, as the old CLI and the writer (Doc) read
// it, so the reader and the writer agree and a command falls through to the environment.
func TestLoadZeroBytes(t *testing.T) {
	t.Parallel()
	dir := writeConfig(t, ``)
	f, err := Load(filepath.Join(dir, FileName))
	if err != nil || !f.Exists || len(f.Names()) != 0 || f.Default() != "" {
		t.Fatalf("Load = %+v, %v; want an empty view of an existing file", f, err)
	}
	c, err := Resolve(Inputs{HomeDir: "", Getenv: env(map[string]string{
		"CLOUDINARY_HOME": dir, "CLOUDINARY_URL": "cloudinary://" + testKey + ":" + testSecret + "@democloud"})})
	if err != nil || c.Source != SourceEnvURL {
		t.Errorf("Resolve with a zero-byte file = %q, %v; want the environment", c.Source, err)
	}
}

func TestLoadTooLarge(t *testing.T) {
	t.Parallel()
	pad := func(n int) string { // a valid JSON object of exactly n bytes
		return `{"a":"` + strings.Repeat("x", n-8) + `"}`
	}
	dir := writeConfig(t, pad(MaxFileBytes))
	if f, err := Load(filepath.Join(dir, FileName)); err != nil || !f.Exists {
		t.Fatalf("a file of exactly %d bytes: %v", MaxFileBytes, err)
	}
	dir = writeConfig(t, pad(MaxFileBytes+1))
	path := filepath.Join(dir, FileName)
	_, err := Load(path)
	e := assertCode(t, err, clierr.IO)
	if !strings.Contains(e.Message, "larger than 1 MiB") || !strings.Contains(e.Fix, path) ||
		!strings.Contains(e.Fix, "cld did not change it") {
		t.Errorf("error %+v", e)
	}
}

func TestLoadUnreadable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	if err := os.Mkdir(path, 0o700); err != nil { // a directory cannot be read as a file
		t.Fatal(err)
	}
	_, err := Load(path)
	e := assertCode(t, err, clierr.IO)
	if !strings.Contains(e.Fix, path) || !strings.Contains(e.Fix, "cld did not change it") {
		t.Errorf("fix = %q", e.Fix)
	}
}

func TestReserved(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{
		"__default__": true, "__x__": true, "____": true, "__": false, "___": false,
		"_x_": false, "__x": false, "x__": false, "prod": false,
	} {
		if got := Reserved(name); got != want {
			t.Errorf("Reserved(%q) = %v", name, got)
		}
	}
}

// fullEnv has every environment source set, each with its own cloud name.
var fullEnv = map[string]string{
	"CLOUDINARY_URL":           testURL("envurl"),
	"CLOUDINARY_CLOUD_NAME":    "envsplit",
	"CLOUDINARY_API_KEY":       testKey,
	"CLOUDINARY_API_SECRET":    testSecret,
	"CLOUDINARY_UPLOAD_PREFIX": "https://api-eu.cloudinary.com",
}

func withHome(m map[string]string, dir string) map[string]string {
	out := map[string]string{"CLOUDINARY_HOME": dir}
	for k, v := range m {
		out[k] = v
	}
	return out
}

func without(m map[string]string, keys ...string) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		if !slices.Contains(keys, k) {
			out[k] = v
		}
	}
	return out
}

const savedConfig = `{"prod":"cloudinary://` + testKey + `:` + testSecret + `@saved-prod",` +
	`"staging":"cloudinary://` + testKey + `:` + testSecret + `@saved-staging?upload_prefix=https://api-ap.cloudinary.com",` +
	`"browser":"cloudinary://saved-browser?oauth_token=tok` + testSecret + `",` +
	`"broken":"cloudinary://saved-broken",` +
	`"__default__":"prod"}`

const noDefaultConfig = `{"prod":"cloudinary://` + testKey + `:` + testSecret + `@saved-prod"}`

func TestResolvePrecedence(t *testing.T) {
	t.Parallel()
	withDefault := writeConfig(t, savedConfig)
	noDefault := writeConfig(t, noDefaultConfig)
	missing := filepath.Join(t.TempDir(), "absent")
	tests := []struct {
		name        string
		in          Inputs
		dir         string
		env         map[string]string
		wantCloud   string
		wantSource  string
		wantAPIHost string
	}{
		{"profile beats everything", Inputs{Profile: "staging"}, withDefault, fullEnv, "saved-staging", "flag:--profile staging", "https://api-ap.cloudinary.com"},
		{"-c beats default and env", Inputs{URL: testURL("flagcloud")}, withDefault, fullEnv, "flagcloud", "flag:-c", DefaultAPIHost},
		{"default beats env", Inputs{}, withDefault, fullEnv, "saved-prod", "config:prod (default)", DefaultAPIHost},
		{"CLOUDINARY_URL beats split env", Inputs{}, noDefault, fullEnv, "envurl", "env:CLOUDINARY_URL", DefaultAPIHost},
		{"no file, CLOUDINARY_URL", Inputs{}, missing, fullEnv, "envurl", "env:CLOUDINARY_URL", DefaultAPIHost},
		{"split env", Inputs{}, noDefault, without(fullEnv, "CLOUDINARY_URL"), "envsplit", "env:CLOUDINARY_CLOUD_NAME", "https://api-eu.cloudinary.com"},
		{"split env, default host", Inputs{}, missing, without(fullEnv, "CLOUDINARY_URL", "CLOUDINARY_UPLOAD_PREFIX"), "envsplit", "env:CLOUDINARY_CLOUD_NAME", DefaultAPIHost},
		{"-c with no file", Inputs{URL: testURL("flagcloud") + "?upload_prefix=https://api-eu.cloudinary.com"}, missing, nil, "flagcloud", "flag:-c", "https://api-eu.cloudinary.com"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			in := tt.in
			in.Getenv = env(withHome(tt.env, tt.dir))
			c, err := Resolve(in)
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if c.CloudName != tt.wantCloud || c.Source != tt.wantSource || c.APIHost != tt.wantAPIHost {
				t.Errorf("got cloud %q source %q host %q, want %q %q %q",
					c.CloudName, c.Source, c.APIHost, tt.wantCloud, tt.wantSource, tt.wantAPIHost)
			}
			if c.APIKey != testKey || c.APISecret != testSecret {
				t.Error("key pair not carried through")
			}
		})
	}
}

func TestResolveHomeDir(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	dir := filepath.Join(home, ".cloudinary-cli")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(savedConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Resolve(Inputs{HomeDir: home, Getenv: env(nil)})
	if err != nil || c.CloudName != "saved-prod" {
		t.Errorf("Resolve = %q, %v", c.CloudName, err)
	}
}

func TestResolveSplitEnvOptions(t *testing.T) {
	t.Parallel()
	c, err := Resolve(Inputs{Getenv: env(map[string]string{
		"CLOUDINARY_HOME":                filepath.Join(t.TempDir(), "absent"),
		"CLOUDINARY_CLOUD_NAME":          "c",
		"CLOUDINARY_API_KEY":             testKey,
		"CLOUDINARY_API_SECRET":          testSecret,
		"CLOUDINARY_API_PROXY":           "http://proxy.example:3128",
		"CLOUDINARY_SIGNATURE_ALGORITHM": "sha256",
		"CLOUDINARY_PRIVATE_CDN":         "true",
		"CLOUDINARY_SECURE_DISTRIBUTION": "media.example.com",
	})})
	if err != nil {
		t.Fatal(err)
	}
	if c.APIProxy != "http://proxy.example:3128" || c.Options["signature_algorithm"] != "sha256" ||
		!c.Delivery.PrivateCDN || c.Delivery.SecureDistribution != "media.example.com" {
		t.Errorf("credentials %+v", c.Delivery)
	}
}

func TestResolveErrors(t *testing.T) {
	t.Parallel()
	withDefault := writeConfig(t, savedConfig)
	noDefault := writeConfig(t, noDefaultConfig)
	malformed := writeConfig(t, `{"prod": `+testSecret)
	many := writeConfig(t, `{"a1":"x","b2":"x","c3":"x","d4":"x","e5":"x","f6":"x","g7":"x"}`)
	empty := writeConfig(t, `{}`)
	notString := writeConfig(t, `{"num": 5, "obj": {"url": "x"}, "nul": null}`)
	missing := filepath.Join(t.TempDir(), "absent")
	tests := []struct {
		name    string
		in      Inputs
		dir     string
		env     map[string]string
		code    clierr.Code
		wantMsg string
		wantFix string
	}{
		{"nothing anywhere", Inputs{}, missing, nil, clierr.AuthMissing,
			"No Cloudinary credentials were found.",
			"Run cld init (a temporary cloud, no account needed) or cld login (browser sign-in), set CLOUDINARY_URL=cloudinary://<api_key>:<api_secret>@<cloud_name>, or pass --profile <name> to use a saved configuration."},
		{"nothing, file without default", Inputs{}, noDefault, nil, clierr.AuthMissing,
			"Configurations are saved, but none is the default, so no credentials were found to use.",
			"Make one the default with cld config -d <name> (prod), or pass --profile <name> to use one for a single command."},
		{"split env missing secret", Inputs{}, missing, without(fullEnv, "CLOUDINARY_URL", "CLOUDINARY_API_SECRET"), clierr.AuthMissing,
			"CLOUDINARY_CLOUD_NAME is set, but CLOUDINARY_API_SECRET is not.", ""},
		{"split env missing both", Inputs{}, missing, without(fullEnv, "CLOUDINARY_URL", "CLOUDINARY_API_SECRET", "CLOUDINARY_API_KEY"), clierr.AuthMissing,
			"CLOUDINARY_CLOUD_NAME is set, but CLOUDINARY_API_KEY and CLOUDINARY_API_SECRET are not.", ""},
		{"profile and -c", Inputs{Profile: "prod", URL: testURL("x")}, withDefault, fullEnv, clierr.Usage,
			"--profile and -c both choose the credentials.", "Pass only one of --profile and -c."},
		{"unknown profile, close", Inputs{Profile: "prd"}, withDefault, fullEnv, clierr.Usage,
			"No saved configuration named prd.", "Did you mean prod? Pass --profile with a saved name."},
		{"unknown profile, few", Inputs{Profile: "qa"}, withDefault, fullEnv, clierr.Usage,
			"No saved configuration named qa.", "Pass --profile with a saved name: broken, browser, prod, staging."},
		{"unknown profile, many", Inputs{Profile: "zzzzzz"}, many, nil, clierr.Usage,
			"No saved configuration named zzzzzz.", "Pass --profile with a saved name, such as a1, b2, c3, d4, e5."},
		{"unknown profile, none saved", Inputs{Profile: "prod"}, empty, nil, clierr.Usage,
			"No saved configuration named prod.", "No configurations are saved in " + filepath.Join(empty, FileName) + "; set CLOUDINARY_URL=cloudinary://<api_key>:<api_secret>@<cloud_name> instead."},
		{"unknown profile, no file", Inputs{Profile: "prod"}, missing, fullEnv, clierr.Usage,
			"No saved configuration named prod.", ""},
		{"reserved name as profile", Inputs{Profile: "__default__"}, withDefault, nil, clierr.Usage,
			"No saved configuration named __default__.", ""},
		{"browser sign-in profile", Inputs{Profile: "browser"}, withDefault, nil, clierr.AuthMissing,
			"The saved configuration browser is a sign-in of the old CLI, which cld cannot use.", ""},
		{"broken profile", Inputs{Profile: "broken"}, withDefault, nil, clierr.Usage,
			"The saved configuration broken is not a valid cloudinary:// address.", ""},
		{"malformed -c", Inputs{URL: "cloudinary://" + testSecret}, missing, nil, clierr.Usage,
			"The -c address is not a valid cloudinary:// address.", ""},
		{"malformed CLOUDINARY_URL", Inputs{}, missing, map[string]string{"CLOUDINARY_URL": "cloudinary://" + testKey + "@x"}, clierr.Usage,
			"CLOUDINARY_URL is not a valid cloudinary:// address.", "Use the form cloudinary://<api_key>:<api_secret>@<cloud_name>."},
		{"malformed file, profile", Inputs{Profile: "prod"}, malformed, fullEnv, clierr.IO, "", ""},
		{"number profile", Inputs{Profile: "num"}, notString, fullEnv, clierr.IO,
			"The saved configuration num in " + filepath.Join(notString, FileName) + " is not a cloudinary:// address.",
			"Save it as a cloudinary://<api_key>:<api_secret>@<cloud_name> string, or pass another --profile; cld did not change the file."},
		{"object profile", Inputs{Profile: "obj"}, notString, fullEnv, clierr.IO, "", ""},
		{"null profile", Inputs{Profile: "nul"}, notString, fullEnv, clierr.IO, "", ""},
		{"malformed file, default step", Inputs{}, malformed, fullEnv, clierr.IO, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			in := tt.in
			in.Getenv = env(withHome(tt.env, tt.dir))
			_, err := Resolve(in)
			e := assertCode(t, err, tt.code)
			if tt.wantMsg != "" && e.Message != tt.wantMsg {
				t.Errorf("message = %q, want %q", e.Message, tt.wantMsg)
			}
			if tt.wantFix != "" && e.Fix != tt.wantFix {
				t.Errorf("fix = %q, want %q", e.Fix, tt.wantFix)
			}
		})
	}
}

func TestResolveMalformedFileNotReadForURL(t *testing.T) {
	t.Parallel()
	malformed := writeConfig(t, `{`)
	c, err := Resolve(Inputs{URL: testURL("flagcloud"), Getenv: env(map[string]string{"CLOUDINARY_HOME": malformed})})
	if err != nil || c.CloudName != "flagcloud" {
		t.Errorf("-c should not read the file: %q, %v", c.CloudName, err)
	}
}

// snapshot records every entry in dir: name, mode, size, modification time and content hash.
func snapshot(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, e := range entries {
		// Lstat, not e.Info(): on Windows a listing reports an entry's size and times as its
		// parent's index holds them, which NTFS brings up to date lazily.
		info, err := os.Lstat(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		// While a lock is held its byte is locked (LockFileEx) and Windows refuses a read of
		// the lock file; an empty one has nothing to read anyway.
		var data []byte
		if heldLock := runtime.GOOS == "windows" && strings.HasSuffix(e.Name(), ".lock") && info.Size() == 0; !heldLock {
			if data, err = os.ReadFile(filepath.Join(dir, e.Name())); err != nil {
				t.Fatal(err)
			}
		}
		fmt.Fprintf(&b, "%s %v %d %d %x\n", e.Name(), info.Mode(), info.Size(), info.ModTime().UnixNano(), sha256.Sum256(data))
	}
	return b.String()
}

func TestResolveLeavesConfigAndLockUntouched(t *testing.T) {
	t.Parallel()
	for _, content := range []string{savedConfig, noDefaultConfig, `{"prod": broken`} {
		dir := writeConfig(t, content)
		old := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
		for _, name := range []string{FileName, FileName + ".lock"} {
			if err := os.Chtimes(filepath.Join(dir, name), old, old); err != nil {
				t.Fatal(err)
			}
		}
		before := snapshot(t, dir)
		inputs := []Inputs{
			{}, {Profile: "prod"}, {Profile: "staging"}, {Profile: "browser"}, {Profile: "broken"},
			{Profile: "nope"}, {URL: testURL("x")}, {Profile: "prod", URL: testURL("x")},
		}
		for _, envMap := range []map[string]string{nil, fullEnv, without(fullEnv, "CLOUDINARY_URL")} {
			for _, in := range inputs {
				in.Getenv = env(withHome(envMap, dir))
				_, _ = Resolve(in)
			}
		}
		if after := snapshot(t, dir); after != before {
			t.Errorf("config directory changed:\nbefore:\n%s\nafter:\n%s", before, after)
		}
	}

	// A missing directory is not created by any path.
	home := t.TempDir()
	absent := filepath.Join(home, "absent")
	for _, in := range []Inputs{{}, {Profile: "prod"}, {URL: testURL("x")}} {
		in.Getenv = env(map[string]string{"CLOUDINARY_HOME": absent})
		_, _ = Resolve(in)
		in.Getenv, in.HomeDir = env(nil), home
		_, _ = Resolve(in)
	}
	if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
		t.Errorf("home directory gained entries: %v, %v", entries, err)
	}
}

func TestEnvConfigured(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		env  map[string]string
		want bool
	}{
		{nil, false},
		{map[string]string{"CLOUDINARY_URL": testURL("democloud")}, true},
		{map[string]string{"CLOUDINARY_URL": "not an address"}, true}, // set, not checked
		{map[string]string{"CLOUDINARY_CLOUD_NAME": "democloud"}, false},
		{map[string]string{"CLOUDINARY_CLOUD_NAME": "democloud", "CLOUDINARY_API_KEY": testKey}, false},
		{map[string]string{"CLOUDINARY_CLOUD_NAME": "democloud", "CLOUDINARY_API_KEY": testKey, "CLOUDINARY_API_SECRET": testSecret}, true},
	} {
		if got := EnvConfigured(env(c.env)); got != c.want {
			t.Errorf("EnvConfigured(%v) = %v, want %v", slices.Sorted(maps.Keys(c.env)), got, c.want)
		}
	}
	if EnvConfigured(nil) {
		t.Error("EnvConfigured(nil) = true")
	}
}

func TestSavedName(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"prod", "two words", "x (default)", ""} {
		for _, src := range []string{ProfileSource(name), DefaultSource(name)} {
			if got, ok := SavedName(src); !ok || got != name {
				t.Errorf("SavedName(%q) = %q, %v; want %q", src, got, ok, name)
			}
		}
	}
	for _, src := range []string{SourceFlagURL, SourceEnvURL, SourceEnvSplit, SourceEnvAccountURL, "config:prod", ""} {
		if got, ok := SavedName(src); ok || got != "" {
			t.Errorf("SavedName(%q) = %q, %v; want none", src, got, ok)
		}
	}
}
