package config

import (
	"net/url"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// Account-level credentials authenticate the operations that work on an account rather than on
// one product environment: provisioning (users, groups, product environments, access keys) and
// permissions. They come only from CLOUDINARY_ACCOUNT_URL, in the form the SDKs use:
// account://<provisioning_key>:<provisioning_secret>@<account_id>.

// AccountEnv is the variable that holds the account address.
const AccountEnv = "CLOUDINARY_ACCOUNT_URL"

// AccountScheme is the scheme of an account address.
const AccountScheme = "account"

// AccountURLShape is the expected form of an account address, shown in fixes.
const AccountURLShape = "account://<provisioning_key>:<provisioning_secret>@<account_id>"

// SourceEnvAccountURL is the Source of account credentials.
const SourceEnvAccountURL = "env:" + AccountEnv

// ResolveAccount returns the account credentials from CLOUDINARY_ACCOUNT_URL, read through
// getenv (nil is an empty environment). In the result CloudName holds the account ID, APIKey and
// APISecret the provisioning key pair, and APIHost upload_prefix when the address gives one, else
// DefaultAPIHost. An unset or empty variable is AUTH_MISSING; a malformed address, or one with no
// account ID, key or secret, is USAGE. No error contains the address or any part of it.
func ResolveAccount(getenv func(string) string) (Credentials, error) {
	raw := ""
	if getenv != nil {
		raw = strings.TrimSpace(getenv(AccountEnv))
	}
	if raw == "" {
		e := clierr.New(clierr.AuthMissing, "This operation works on an account, and "+AccountEnv+" is not set.")
		e.Fix = "Set " + AccountEnv + "=" + AccountURLShape + " (Settings > Account API keys in the console)."
		return Credentials{}, e
	}
	return ParseAccountURL(raw)
}

// ParseAccountURL reads an account://<key>:<secret>@<account_id> address, with query options as
// ParseURL reads them (upload_prefix, api_proxy). A malformed address is USAGE naming
// CLOUDINARY_ACCOUNT_URL, never showing its value.
func ParseAccountURL(raw string) (Credentials, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !strings.EqualFold(u.Scheme, AccountScheme) || u.User == nil {
		return Credentials{}, invalidAccountURL()
	}
	key := u.User.Username()
	secret, _ := u.User.Password()
	id := u.Hostname()
	if id == "" || key == "" || secret == "" {
		return Credentials{}, invalidAccountURL()
	}
	opts := map[string]string{}
	values, _ := url.ParseQuery(u.RawQuery)
	for k, vs := range values {
		for _, v := range vs {
			if v != "" {
				opts[k] = v
				break
			}
		}
	}
	c := Credentials{CloudName: id, APIKey: key, APISecret: secret, Source: SourceEnvAccountURL, Options: opts}
	c.applyOptions()
	return c, nil
}

// AccountURLSecret returns the secret part of an account://key:secret@id address, for masking,
// and whether s is one.
func AccountURLSecret(s string) (string, bool) {
	c, err := ParseAccountURL(s)
	if err != nil {
		return "", false
	}
	return c.APISecret, true
}

func invalidAccountURL() *clierr.Error {
	e := clierr.New(clierr.Usage, AccountEnv+" is not a valid account:// address.")
	e.Fix = "Use the form " + AccountURLShape + "."
	return e
}
