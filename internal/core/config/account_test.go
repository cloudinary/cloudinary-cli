package config

import (
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

const testAccountURL = "account://" + testKey + ":" + testSecret + "@acct-1234"

func TestResolveAccount(t *testing.T) {
	c, err := ResolveAccount(env(map[string]string{AccountEnv: testAccountURL}))
	if err != nil {
		t.Fatal(err)
	}
	if c.CloudName != "acct-1234" || c.APIKey != testKey || c.APISecret != testSecret ||
		c.APIHost != DefaultAPIHost || c.Source != SourceEnvAccountURL {
		t.Errorf("got %+v", c)
	}
	c, err = ResolveAccount(env(map[string]string{AccountEnv: testAccountURL + "?upload_prefix=https://api-eu.cloudinary.com/"}))
	if err != nil || c.APIHost != "https://api-eu.cloudinary.com" {
		t.Errorf("upload_prefix: host %q, err %v", c.APIHost, err)
	}
}

func TestResolveAccountMissing(t *testing.T) {
	for _, getenv := range []func(string) string{nil, env(nil), env(map[string]string{AccountEnv: "  "})} {
		_, err := ResolveAccount(getenv)
		e := assertCode(t, err, clierr.AuthMissing)
		if !strings.Contains(e.Fix, AccountEnv) {
			t.Errorf("fix %q does not name %s", e.Fix, AccountEnv)
		}
	}
}

func TestResolveAccountInvalid(t *testing.T) {
	for _, bad := range []string{
		testURL("demo"), // the wrong scheme
		"account://" + testKey + "@acct",
		"account://:" + testSecret + "@acct",
		"account://" + testKey + ":" + testSecret + "@",
		"account://%zz",
	} {
		_, err := ResolveAccount(env(map[string]string{AccountEnv: bad}))
		_ = assertCode(t, err, clierr.Usage)
	}
}

func TestAccountURLSecret(t *testing.T) {
	if s, ok := AccountURLSecret(testAccountURL); !ok || s != testSecret {
		t.Errorf("AccountURLSecret = %q, %v", s, ok)
	}
	if _, ok := AccountURLSecret("nothing"); ok {
		t.Error("AccountURLSecret accepted a non-address")
	}
}
