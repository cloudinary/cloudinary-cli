package compat

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
)

// utilsCase is a utils case of testdata/compat/requests.json: what the old CLI printed.
type utilsCase struct {
	ID       string   `json:"id"`
	Family   Family   `json:"family"`
	Method   string   `json:"method"`
	Argv     []string `json:"argv"`
	ExitCode int      `json:"exit_code"`
	Stdout   *string  `json:"stdout"`
}

func utilsOpts() BuildOptions {
	creds := config.Credentials{CloudName: fixtureCloud, APIKey: fixtureKey, APISecret: fixtureSecret, Options: map[string]string{}}
	o := buildOpts("")
	o.APIKey, o.APISecret, o.Delivery = fixtureKey, fixtureSecret, utilsDelivery(creds)
	return o
}

// TestUtilsDifferential: every utils command line the old CLI was traced running prints what it
// printed, and fails where it failed (a verification that fails is AUTH_INVALID; the old CLI
// exited 1 with no output).
func TestUtilsDifferential(t *testing.T) {
	data, err := os.ReadFile("../../../testdata/compat/requests.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Cases []utilsCase `json:"cases"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	// Deliberate differences (docs/compatibility.md): the old CLI sent Python's repr of a list.
	refused := map[string]bool{"utils.private_download_url.list-type": true}
	n := 0
	for _, c := range f.Cases {
		if c.Family != Utils {
			continue
		}
		if refused[c.ID] {
			inv, _, _ := ParseArgv(Utils, c.Argv[1:])
			var ce *clierr.Error
			if _, err := Build(inv, utilsOpts()); !errors.As(err, &ce) || ce.Code != clierr.Usage {
				t.Errorf("%s: want USAGE (a deliberate difference), got %v", c.ID, err)
			}
			continue
		}
		n++
		inv, fl, err := ParseArgv(Utils, c.Argv[1:])
		if err != nil {
			t.Errorf("%s: parse: %v", c.ID, err)
			continue
		}
		if fl.List {
			continue
		}
		plan, err := Build(inv, utilsOpts())
		switch {
		case c.ExitCode != 0:
			var ce *clierr.Error
			if err == nil && (plan.Verified == nil || *plan.Verified) {
				t.Errorf("%s: the old CLI failed; got %q verified=%v", c.ID, plan.LocalOutput, plan.Verified)
			} else if err != nil && (!errors.As(err, &ce) || ce.Fix == "") {
				t.Errorf("%s: want a typed error with a fix, got %v", c.ID, err)
			}
		case err != nil:
			t.Errorf("%s: %v", c.ID, err)
		case c.Stdout == nil:
			t.Errorf("%s: the fixture has no stdout", c.ID)
		case plan.Verified != nil:
			if !*plan.Verified || *c.Stdout != "True" {
				t.Errorf("%s: verified %v, the old CLI printed %q", c.ID, *plan.Verified, *c.Stdout)
			}
		case plan.LocalOutput != *c.Stdout:
			t.Errorf("%s:\n got %s\nwant %s", c.ID, plan.LocalOutput, *c.Stdout)
		}
	}
	if n < 30 {
		t.Errorf("%d utils cases, want at least 30", n)
	}
}

// TestUtilsSignInHasNoSecret: a configuration with no API secret (a sign-in) fails cleanly for
// every utility that signs with it, with the error NeedSecret gives; an unsigned URL still builds.
func TestUtilsSignInHasNoSecret(t *testing.T) {
	o := utilsOpts()
	o.APISecret = ""
	o.NeedSecret = func(what string) error {
		e := clierr.New(clierr.AuthMissing, what+" needs the API secret, and a sign-in has none.")
		e.Fix = "Use an API key for this."
		return e
	}
	for _, argv := range [][]string{
		{"private_download_url", "sample", "jpg"},
		{"download_backedup_asset", "aid1", "v1"},
		{"download_folder", "f1"},
		{"download_zip_url", "tags=a"},
		{"download_archive_url", "tags=a"},
		{"cloudinary_url", "sample", "sign_url=true"},
		{"verify_api_response_signature", "sample", "1", "abc"},
		{"verify_notification_signature", "hello", "1700000000", "abc"},
	} {
		inv, _, err := ParseArgv(Utils, argv)
		if err != nil {
			t.Fatal(err)
		}
		_, err = Build(inv, o)
		var ce *clierr.Error
		if !errors.As(err, &ce) || ce.Code != clierr.AuthMissing || !strings.Contains(ce.Message, "sign-in") {
			t.Errorf("%v: got %v, want AUTH_MISSING from NeedSecret", argv, err)
		}
	}
	inv, _, _ := ParseArgv(Utils, []string{"cloudinary_url", "sample"})
	plan, err := Build(inv, o)
	if err != nil || plan.LocalOutput != "http://res.cloudinary.com/demo/image/upload/sample" {
		t.Errorf("unsigned URL: %q %v", plan.LocalOutput, err)
	}
}

// TestUtilsRefusesCredentialOptions: options that would replace the configured credentials are
// USAGE; a function without **options refuses any keyword.
func TestUtilsRefusesCredentialOptions(t *testing.T) {
	for _, argv := range [][]string{
		{"private_download_url", "sample", "jpg", "api_secret=x"},
		{"cloudinary_url", "sample", "api_key=x"},
		{"verify_api_response_signature", "sample", "1", "abc", "x=1"},
	} {
		inv, _, _ := ParseArgv(Utils, argv)
		_, err := Build(inv, utilsOpts())
		var ce *clierr.Error
		if !errors.As(err, &ce) || ce.Code != clierr.Usage || ce.Fix == "" {
			t.Errorf("%v: got %v, want USAGE with a fix", argv, err)
		}
	}
}

// Values from the command line are one path segment in collections and provisioning ("/"
// escaped, ".", ".." and "" refused), so credentials reach no other endpoint; admin keeps a
// public ID's slashes but refuses dot segments.
func TestPathSegments(t *testing.T) {
	cases := []struct {
		f        Family
		argv     []string
		path     string // "" means USAGE
		provAcct bool
	}{
		{Provisioning, []string{"sub_accounts", "-o", "account_id", "../../../v1_1/demo/resources/image"}, "", true},
		{Provisioning, []string{"sub_accounts", "account_id=a/b"}, "/v1_1/provisioning/accounts/a%2Fb/sub_accounts", true},
		{Provisioning, []string{"user", ".."}, "", true},
		{Provisioning, []string{"user", "u/1"}, "/v1_1/provisioning/accounts/acct1/users/u%2F1", true},
		{Provisioning, []string{"user", "%2e%2e"}, "", true},
		{Provisioning, []string{"delete_access_key", "sa1", ".."}, "", true},
		{Collections, []string{"collection", "../../../resources/image"}, "", false},
		{Collections, []string{"collection", "a/b"}, "/v2/asset_management/demo/collections/a%2Fb", false},
		{Collections, []string{"collection", ""}, "", false},
		{Collections, []string{"collections", "cloud_name=demo/x"}, "/v2/asset_management/demo%2Fx/collections", false},
		{Admin, []string{"resource", "../x"}, "", false},
		{Admin, []string{"resource", "folder/x"}, "/v1_1/demo/resources/image/upload/folder/x", false},
		{Admin, []string{"ping", "cloud_name=demo/resources"}, "/v1_1/demo%2Fresources/ping", false},
	}
	for _, c := range cases {
		inv, _, err := ParseArgv(c.f, c.argv)
		if err != nil {
			t.Fatal(err)
		}
		plan, err := Build(inv, familyOpts(c.f, ""))
		if c.path == "" {
			var ce *clierr.Error
			if !errors.As(err, &ce) || ce.Code != clierr.Usage || ce.Fix == "" {
				t.Errorf("%s %v: got %v, want USAGE", c.f, c.argv, err)
			}
			continue
		}
		if err != nil || plan.Requests[0].Path != c.path {
			t.Errorf("%s %v: path %v (%v), want %s", c.f, c.argv, plan.Requests, err, c.path)
		}
	}
}

// The missing-argument message shows the function's real signature.
func TestSignatureInMessage(t *testing.T) {
	inv, _, _ := ParseArgv(Utils, []string{"api_sign_request", `{"a":"b"}`})
	_, err := Build(inv, utilsOpts())
	if err == nil || !strings.Contains(err.Error(), "api_sign_request(params_to_sign, api_secret, algorithm='sha1', signature_version=2)") ||
		strings.Contains(err.Error(), "**options") {
		t.Errorf("message %v", err)
	}
}

// An algorithm that is not sha1 or sha256 is refused without being repeated: it may be a secret
// typed in the wrong place.
func TestAlgorithmNotEchoed(t *testing.T) {
	inv, _, _ := ParseArgv(Utils, []string{"api_sign_request", `{"a":"b"}`, "sha1", "given-secret-abcdef"})
	_, err := Build(inv, utilsOpts())
	var ce *clierr.Error
	if !errors.As(err, &ce) || strings.Contains(ce.Message+ce.Fix, "given-secret") {
		t.Errorf("error %v", err)
	}
}

// The uploader refuses a "." or ".." value in its address (resource_type, cloud_name) with the
// same USAGE as admin, before anything is built.
func TestUploaderDotSegments(t *testing.T) {
	for _, argv := range [][]string{
		{"destroy", "x", "resource_type=.."},
		{"destroy", "x", "resource_type=."},
		{"upload", "https://example.com/a.jpg", "resource_type=.."},
		{"rename", "a", "b", "cloud_name=.."},
	} {
		inv, _, err := ParseArgv(Uploader, argv)
		if err != nil {
			t.Fatal(err)
		}
		_, err = Build(inv, buildOpts(""))
		var ce *clierr.Error
		if !errors.As(err, &ce) || ce.Code != clierr.Usage || !strings.Contains(ce.Fix, "Remove the . or .. part") {
			t.Errorf("%v: got %v, want admin's dot-segment USAGE", argv, err)
		}
	}
}

// api_sign_request's algorithm, given empty, null or false, fails as compute_hex_hash did.
func TestSignRequestFalsyAlgorithm(t *testing.T) {
	for _, alg := range []string{"", "null", "false"} {
		inv, _, _ := ParseArgv(Utils, []string{"api_sign_request", `{"a":"b"}`, "othersecret", alg})
		_, err := Build(inv, utilsOpts())
		var ce *clierr.Error
		if !errors.As(err, &ce) || ce.Code != clierr.Usage || !strings.Contains(ce.Message, "unsupported hash algorithm") {
			t.Errorf("algorithm %q: got %v", alg, err)
		}
	}
}
