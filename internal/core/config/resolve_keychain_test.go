package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// Resolution with cld-profiles.json. Resolve never calls a keychain: a keychain configuration comes back with
// Keychain set and no secret.

// keychainAddress is a keychain profile's address: no secret.
func keychainAddress(cloud string) string { return "cloudinary://" + testKey + "@" + cloud }

// writeBoth writes config.json (when cfg is not "") and cld-profiles.json (when profiles is not
// "") in a new directory and returns it.
func writeBoth(t *testing.T, cfg, profiles string) string {
	t.Helper()
	dir := t.TempDir()
	if cfg != "" {
		if err := os.WriteFile(filepath.Join(dir, FileName), []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if profiles != "" {
		if err := os.WriteFile(filepath.Join(dir, ProfilesFileName), []byte(profiles), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// profilesJSON is a cld-profiles.json with keychain profiles kc and kc2 and the given default.
func profilesJSON(def string) string {
	return `{"version": 1, "default": "` + def + `", "profiles": {` +
		`"kc": {"address": "` + keychainAddress("kc-cloud") + `?upload_prefix=https://api-eu.cloudinary.com", "store": "keychain"},` +
		`"kc2": {"address": "` + keychainAddress("kc2-cloud") + `", "store": "keychain"},` +
		`"prod": {"address": "` + keychainAddress("kc-prod") + `", "store": "keychain"}}}`
}

func TestResolveKeychainOrder(t *testing.T) {
	t.Parallel()
	both := writeBoth(t, savedConfig, profilesJSON("kc"))
	noKCDefault := writeBoth(t, savedConfig, profilesJSON(""))
	onlyKC := writeBoth(t, "", profilesJSON(""))
	noDuplicate := writeBoth(t, savedConfig, `{"version": 1, "default": "", "profiles": {"kc2": {"address": "`+keychainAddress("kc2-cloud")+`", "store": "keychain"}}}`)
	tests := []struct {
		name       string
		in         Inputs
		dir        string
		env        map[string]string
		wantCloud  string
		wantSource string
		keychain   string
	}{
		{"--profile: cld-profiles.json first", Inputs{Profile: "kc2"}, both, fullEnv, "kc2-cloud", "flag:--profile kc2", "kc2"},
		{"--profile: a name in both is the keychain one", Inputs{Profile: "prod"}, both, fullEnv, "kc-prod", "flag:--profile prod", "prod"},
		{"--profile: then the old file", Inputs{Profile: "staging"}, both, fullEnv, "saved-staging", "flag:--profile staging", ""},
		{"-c beats both defaults", Inputs{URL: testURL("flagcloud")}, both, fullEnv, "flagcloud", "flag:-c", ""},
		{"cld-profiles.json's default beats the old file's", Inputs{}, both, fullEnv, "kc-cloud", "config:kc (default)", "kc"},
		{"no keychain default: the old file's", Inputs{}, noDuplicate, fullEnv, "saved-prod", "config:prod (default)", ""},
		// prod is in both files: the old file's default names the keychain one, as --profile prod does.
		{"no keychain default: the old file's, a name in both is the keychain one", Inputs{}, noKCDefault, fullEnv, "kc-prod", "config:prod (default)", "prod"},
		{"no default anywhere: the environment", Inputs{}, onlyKC, fullEnv, "envurl", "env:CLOUDINARY_URL", ""},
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
			if c.CloudName != tt.wantCloud || c.Source != tt.wantSource || c.Keychain != tt.keychain {
				t.Errorf("got cloud %q source %q keychain %q, want %q %q %q", c.CloudName, c.Source, c.Keychain, tt.wantCloud, tt.wantSource, tt.keychain)
			}
			if tt.keychain != "" && (c.APISecret != "" || c.APIKey != testKey) {
				t.Errorf("a keychain configuration came back with key %q and a secret %v", c.APIKey, c.APISecret != "")
			}
			if name, ok := SavedName(c.Source); tt.keychain != "" && (!ok || name != tt.keychain) {
				t.Errorf("SavedName(%q) = %q %v", c.Source, name, ok)
			}
		})
	}
	// The keychain profile's options are read as any address's.
	c, err := Resolve(Inputs{Profile: "kc", Getenv: env(withHome(nil, both))})
	if err != nil || c.APIHost != "https://api-eu.cloudinary.com" {
		t.Errorf("kc: host %q, %v", c.APIHost, err)
	}
}

// An unknown --profile name is USAGE naming the closest names of both stores.
func TestResolveKeychainUnknownName(t *testing.T) {
	t.Parallel()
	dir := writeBoth(t, savedConfig, profilesJSON(""))
	_, err := Resolve(Inputs{Profile: "kc3", Getenv: env(withHome(nil, dir))})
	e := assertCode(t, err, clierr.Usage)
	if !strings.Contains(e.Fix, "kc") {
		t.Errorf("fix %q does not name the keychain names", e.Fix)
	}
	dir = writeBoth(t, "", profilesJSON(""))
	_, err = Resolve(Inputs{Profile: "zzzzzzzz", Getenv: env(withHome(nil, dir))})
	e = assertCode(t, err, clierr.Usage)
	if !strings.Contains(e.Fix, "kc, kc2, prod") {
		t.Errorf("fix %q does not list the saved names", e.Fix)
	}
}

// A cld-profiles.json that cannot be read, is malformed or of another version is IO for every
// resolution that could reach it, whatever would have matched after it: --profile (the name may
// be in it, even one in the old file), the old file's default and the environment. Running
// against another account would be worse. Only -c does not read it.
func TestResolveMalformedProfilesFile(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"not JSON":             "{",
		"unknown version":      `{"version": 2, "profiles": {}}`,
		"a secret in it":       `{"version": 1, "profiles": {"x": {"address": "` + testURL("c") + `", "store": "keychain"}}}`,
		"an api_secret member": `{"version": 1, "profiles": {"x": {"address": "` + keychainAddress("c") + `", "store": "keychain", "API_Secret": "v"}}}`,
		"a name with ESC":      `{"version": 1, "profiles": {"x\u001b[2J": {"address": "` + keychainAddress("c") + `", "store": "keychain"}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, cfg := range []string{noDefaultConfig, savedConfig} {
				dir := writeBoth(t, cfg, body)
				for _, in := range []Inputs{{}, {Profile: "prod"}, {Profile: "kc"}} {
					in.Getenv = env(withHome(fullEnv, dir))
					_, err := Resolve(in)
					e := assertCode(t, err, clierr.IO)
					if !strings.Contains(e.Fix, "remove") || !strings.Contains(e.Message, ProfilesFileName) {
						t.Errorf("%+v: %q / %q", in.Profile, e.Message, e.Fix)
					}
					if strings.Contains(e.Message, "\x1b") {
						t.Errorf("an escape reached the message: %q", e.Message)
					}
				}
				in := Inputs{URL: testURL("flagcloud"), Getenv: env(withHome(fullEnv, dir))}
				if c, err := Resolve(in); err != nil || c.Source != SourceFlagURL {
					t.Errorf("-c: %v, %q", err, c.Source)
				}
			}
		})
	}
}

// Resolve only reads cld-profiles.json: no lock, no write, nothing created.
func TestResolveKeychainLeavesFilesUntouched(t *testing.T) {
	t.Parallel()
	dir := writeBoth(t, savedConfig, profilesJSON("kc"))
	before := snapshot(t, dir)
	for _, in := range []Inputs{{}, {Profile: "kc"}, {Profile: "staging"}, {Profile: "nope"}} {
		in.Getenv = env(withHome(fullEnv, dir))
		_, _ = Resolve(in)
	}
	if after := snapshot(t, dir); after != before {
		t.Errorf("Resolve changed the directory:\n%s\nwas\n%s", after, before)
	}
}

func TestParseKeychainAddress(t *testing.T) {
	t.Parallel()
	c, err := ParseKeychainAddress(keychainAddress("cloud")+"/cdn.example.test?secure=false", "flag:--profile x", "x")
	if err != nil || c.CloudName != "cloud" || c.APIKey != testKey || c.APISecret != "" || c.Keychain != "x" ||
		c.Delivery.SecureDistribution != "cdn.example.test" || c.Delivery.Secure {
		t.Errorf("%+v %v", c, err)
	}
	for _, bad := range []string{
		testURL("cloud"), // a secret
		keychainAddress("cloud") + "?api_secret=" + testSecret,
		"cloudinary://cloud",
		"cloudinary://" + testKey + "@",
		"https://" + testKey + "@cloud",
	} {
		_, err := ParseKeychainAddress(bad, "flag:--profile x", "x")
		e := assertCode(t, err, clierr.Usage)
		if !strings.Contains(e.Message, "x") {
			t.Errorf("%q: message %q does not name the configuration", bad, e.Message)
		}
	}
}

func TestSecretlessAddress(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		testURL("cloud"): keychainAddress("cloud"),
		testURL("cloud") + "?upload_prefix=https://api-eu.cloudinary.com&secure=false": keychainAddress("cloud") + "?upload_prefix=https://api-eu.cloudinary.com&secure=false",
		testURL("cloud") + "/cdn.example.test":                                         keychainAddress("cloud") + "/cdn.example.test",
		testURL("cloud") + "?api_secret=" + testSecret + "&cname=a.test":               keychainAddress("cloud") + "?cname=a.test",
	} {
		got, ok := SecretlessAddress(in)
		if !ok || got != want {
			t.Errorf("SecretlessAddress: got %q %v, want %q", got, ok, want)
		}
		assertNoSecret(t, strings.ReplaceAll(got, testKey, ""))
		if err := checkAddress(got); err != nil {
			t.Errorf("%q is not accepted by cld-profiles.json: %v", got, err)
		}
	}
	for _, bad := range []string{"", "nonsense", "cloudinary://cloud", "https://a:b@c"} {
		if got, ok := SecretlessAddress(bad); ok || got != "" {
			t.Errorf("SecretlessAddress(%q) = %q %v", bad, got, ok)
		}
	}
}
