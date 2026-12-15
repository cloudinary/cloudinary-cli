package config

import (
	"net/url"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// Scheme is the scheme of a credentials address.
const Scheme = "cloudinary"

// URLShape is the expected form of a credentials address, shown in fixes.
const URLShape = "cloudinary://<api_key>:<api_secret>@<cloud_name>"

// ParseURL reads a cloudinary://<api_key>:<api_secret>@<cloud_name> address, as the Python SDK
// does: the host is the cloud name, the user information is the key and secret, a non-empty
// path is secure_distribution and turns private_cdn on, and every query parameter is an option
// (the first value of each; empty values are ignored). source is recorded in the result and
// names the address in errors (see Credentials.Source).
//
// A missing or malformed address, or one with no cloud name, key or secret, is USAGE naming the
// source. An address with no key and an oauth_token parameter is an old browser sign-in, which
// is AUTH_MISSING. No error contains the address or any part of it.
func ParseURL(raw, source string) (Credentials, error) {
	return parseURL(raw, source, false)
}

// ParseKeychainAddress reads the address of a configuration whose secret is in the keychain:
// cloudinary://<api_key>@<cloud_name> with options, as ParseURL reads it but with no secret.
// name is the keychain entry, recorded in Credentials.Keychain; APISecret is left empty for the
// caller to fill from the keychain. An address with a secret, or with no key or cloud name, is
// USAGE naming the source, never echoing the address.
func ParseKeychainAddress(raw, source, name string) (Credentials, error) {
	c, err := parseURL(raw, source, true)
	if err != nil {
		return Credentials{}, err
	}
	c.Keychain = name
	return c, nil
}

// SecretlessAddress returns address without its API secret: the password of its user
// information and any api_secret option removed, the rest as url.URL writes it. It is what
// cld-profiles.json records for a configuration saved in the keychain. An address that does not
// parse is returned as "" and false.
func SecretlessAddress(address string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(address))
	if err != nil || !strings.EqualFold(u.Scheme, Scheme) || u.User == nil || u.User.Username() == "" {
		return "", false
	}
	u.User = url.User(u.User.Username())
	if u.RawQuery != "" {
		q, err := url.ParseQuery(u.RawQuery)
		if err != nil {
			return "", false
		}
		if q.Has("api_secret") {
			q.Del("api_secret")
			u.RawQuery = q.Encode()
		}
	}
	out := u.String()
	if checkAddress(out) != nil {
		return "", false
	}
	return out, true
}

func parseURL(raw, source string, secretless bool) (Credentials, error) {
	label := sourceLabel(source)
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !strings.EqualFold(u.Scheme, Scheme) {
		return Credentials{}, invalidURL(label)
	}
	opts := map[string]string{}
	values, _ := url.ParseQuery(u.RawQuery) // lenient, like parse_qs: keep what parses
	for k, vs := range values {
		for _, v := range vs {
			if v != "" {
				opts[k] = v
				break
			}
		}
	}
	key, secret := "", ""
	if u.User != nil {
		key = u.User.Username()
		secret, _ = u.User.Password()
	}
	if key == "" && secret == "" && opts["oauth_token"] != "" {
		return Credentials{}, browserSignIn(label)
	}
	cloud := u.Hostname()
	if cloud == "" || key == "" || (secret == "") != secretless {
		return Credentials{}, invalidURL(label)
	}
	if secretless && opts["api_secret"] != "" {
		return Credentials{}, invalidURL(label)
	}
	c := Credentials{CloudName: cloud, APIKey: key, APISecret: secret, Source: source, Options: opts}
	if u.Path != "" {
		c.Delivery.SecureDistribution = strings.TrimPrefix(u.Path, "/")
		c.Delivery.PrivateCDN = true
	}
	c.applyOptions()
	return c, nil
}

// sourceLabel names a source in a sentence, at its start.
func sourceLabel(source string) string {
	switch {
	case source == SourceEnvURL:
		return "CLOUDINARY_URL"
	case source == SourceFlagURL:
		return "The -c address"
	case strings.HasPrefix(source, sourceProfilePrefix):
		return "The saved configuration " + strings.TrimPrefix(source, sourceProfilePrefix)
	case strings.HasPrefix(source, sourceConfigPrefix) && strings.HasSuffix(source, sourceDefaultSuffix):
		return "The saved configuration " + strings.TrimSuffix(strings.TrimPrefix(source, sourceConfigPrefix), sourceDefaultSuffix)
	case source == "":
		return "The address"
	}
	return source
}

func invalidURL(label string) *clierr.Error {
	e := clierr.New(clierr.Usage, label+" is not a valid cloudinary:// address.")
	e.Fix = "Use the form " + URLShape + "."
	return e
}

func browserSignIn(label string) *clierr.Error {
	e := clierr.New(clierr.AuthMissing, label+" is a sign-in of the old CLI, which cld cannot use.")
	e.Fix = "Sign in again with cld login, or use an API key: set CLOUDINARY_URL=" + URLShape + ", or pick another configuration with --profile <name>."
	return e
}
