// Package config finds the credentials a command calls Cloudinary with.
//
// Credentials come from, in order: a saved configuration named with --profile, a cloudinary://
// address given with -c, the default saved configuration, CLOUDINARY_URL, and finally
// CLOUDINARY_CLOUD_NAME with CLOUDINARY_API_KEY and CLOUDINARY_API_SECRET. Saved configurations
// are the old
// Python CLI's config.json, which this package only ever opens for reading: it never creates,
// locks, changes or removes that file or its lock file.
//
// The package uses only the standard library and other internal/core packages, and writes to
// no stream. Errors never contain a credential or any part of one.
package config

import (
	"strings"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// DefaultAPIHost is the API address used when the credentials name no upload_prefix.
const DefaultAPIHost = "https://api.cloudinary.com"

// Credentials are the key pair and options for one product environment.
type Credentials struct {
	// CloudName is the product environment.
	CloudName string
	// APIKey and APISecret are the key pair. The caller declares APISecret secret before it can
	// reach any output.
	APIKey    string
	APISecret string
	// APIHost is the base address for API calls: upload_prefix, else DefaultAPIHost. It has no
	// trailing slash.
	APIHost string
	// APIProxy is api_proxy, when given.
	APIProxy string
	// Delivery holds the options for building delivery URLs.
	Delivery DeliveryOptions
	// ClaimURL is claim_url, set for an unclaimed cloud saved in the old config file or given
	// as an address. A claimable cloud saved in the keychain keeps its claim link in the
	// keychain instead (ClaimEntry): ClaimURL is then empty and Claimable still reports it.
	ClaimURL string
	// ExpiresAt is expires_at: when an unclaimed claimable cloud is removed, as the service
	// wrote it (RFC 3339). Empty for any other cloud.
	ExpiresAt string
	// DeliveryIPs is delivery_ips, comma-separated in the address: the addresses an unclaimed
	// cloud delivers media to.
	DeliveryIPs []string
	// Source says where the credentials came from: "flag:--profile <name>", "flag:-c",
	// "config:<name> (default)", "env:CLOUDINARY_URL" or "env:CLOUDINARY_CLOUD_NAME".
	Source string
	// Keychain is the name of the keychain entry that holds APISecret, for a configuration saved
	// in the keychain (cld-profiles.json); "" for every other source. Resolve leaves APISecret
	// empty then: the caller reads it from the keychain.
	Keychain string
	// SignIn is the account ID of the sign-in a configuration saved by cld login uses
	// (signin.go); "" for every other source. Such credentials have no key or secret: every
	// request carries the sign-in's access token instead.
	SignIn string
	// Options holds every option as given, raw: query parameters of the address (a nested
	// a[b]=c is kept under the key "a[b]"), or the CLOUDINARY_* variables read in the
	// environment form, under their lower-case names. Examples: signature_algorithm,
	// upload_prefix, api_proxy, claim_url.
	Options map[string]string
}

// DeliveryOptions are the options that shape delivery URLs.
type DeliveryOptions struct {
	// SecureDistribution is secure_distribution, or the path of the address (as the Python SDK
	// reads it), which also turns PrivateCDN on.
	SecureDistribution string
	// CName is cname.
	CName string
	// PrivateCDN is private_cdn.
	PrivateCDN bool
	// CDNSubdomain is cdn_subdomain.
	CDNSubdomain bool
	// SecureCDNSubdomain is secure_cdn_subdomain.
	SecureCDNSubdomain bool
	// Secure is secure; true unless an option turns it off.
	Secure bool
}

// applyOptions sets the typed fields of c from c.Options. Fields already set from the address
// itself (a path giving secure_distribution) are overridden by an explicit option.
func (c *Credentials) applyOptions() {
	c.APIHost = DefaultAPIHost
	c.Delivery.Secure = true
	o := c.Options
	if v := o["upload_prefix"]; v != "" {
		c.APIHost = strings.TrimRight(v, "/")
	}
	c.APIProxy = o["api_proxy"]
	c.ClaimURL = o["claim_url"]
	c.ExpiresAt = strings.TrimSpace(o["expires_at"])
	c.DeliveryIPs = nil
	for _, ip := range strings.Split(o["delivery_ips"], ",") {
		if ip = strings.TrimSpace(ip); ip != "" {
			c.DeliveryIPs = append(c.DeliveryIPs, ip)
		}
	}
	if v, ok := o["secure_distribution"]; ok {
		c.Delivery.SecureDistribution = v
	}
	c.Delivery.CName = o["cname"]
	if v, ok := o["private_cdn"]; ok {
		c.Delivery.PrivateCDN = truthy(v)
	}
	c.Delivery.CDNSubdomain = truthy(o["cdn_subdomain"])
	c.Delivery.SecureCDNSubdomain = truthy(o["secure_cdn_subdomain"])
	if v, ok := o["secure"]; ok {
		c.Delivery.Secure = truthy(v)
	}
}

// Claimable reports whether the credentials are those of a claimable cloud that cld last saw
// unclaimed: an address with a claim_url (as the old CLI and cld save one in the config file),
// an expires_at, or claimable=true (as cld init records one). cld cannot learn
// that a cloud was claimed: the record says so until it is saved again or removed.
func (c Credentials) Claimable() bool {
	return c.ClaimURL != "" || c.ExpiresAt != "" || truthy(c.Options[ClaimableOption])
}

// Claimed reports whether the address records that the claimable cloud was claimed
// (claimed=true, which cld init writes once the service has accepted it well past its expiry).
func (c Credentials) Claimed() bool { return truthy(c.Options[ClaimedOption]) }

// Unclaimed reports whether the credentials are those of a claimable cloud not known to be
// claimed: the cloud cld warns about.
func (c Credentials) Unclaimed() bool { return c.Claimable() && !c.Claimed() }

// MarkedClaimable reports whether the address says plainly that cld init or the old CLI's
// claimable flow made this cloud: claimable=true, or a claim_url. An expires_at alone, which
// anyone can write into an address, does not.
func (c Credentials) MarkedClaimable() bool {
	return truthy(c.Options[ClaimableOption]) || c.ClaimURL != ""
}

// ClaimedOption is the option cld init records once a claimable cloud is known to be claimed.
const ClaimedOption = "claimed"

// ClaimableOption is the option cld init records in the address of a claimable cloud, so it is
// known as one even when the service gave no expiry.
const ClaimableOption = "claimable"

// Expiry returns ExpiresAt as a time, and whether it is one (RFC 3339).
func (c Credentials) Expiry() (time.Time, bool) {
	if c.ExpiresAt == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, c.ExpiresAt)
	return t, err == nil
}

// Expired reports whether an unclaimed claimable cloud's expiry is known and has passed at now.
func (c Credentials) Expired(now time.Time) bool {
	t, ok := c.Expiry()
	return c.Unclaimed() && ok && !now.Before(t)
}

// ClaimSuffix ends the name of the keychain entry that holds a claimable cloud's claim link,
// beside the entry of its secret: <name>:claim.
const ClaimSuffix = ":claim"

// ClaimEntry is the name of the keychain entry holding the claim link of the configuration
// name.
func ClaimEntry(name string) string { return name + ClaimSuffix }

// ValidNewName checks the name of a configuration about to be saved: ValidName, and not ending
// in ClaimSuffix, which would make its keychain entry another configuration's claim link entry,
// or in SignInSuffix, which would make it a sign-in's tokens entry (USAGE). Names saved before
// this rule are still read, listed and removed.
func ValidNewName(name string) error {
	if err := ValidName(name); err != nil {
		return err
	}
	if strings.HasSuffix(name, SignInSuffix) {
		e := clierr.New(clierr.Usage, "A configuration name may not end in \""+SignInSuffix+"\": that name is kept for a sign-in's tokens.")
		e.Fix = "Choose a name that does not end in \"" + SignInSuffix + "\", such as " + strings.TrimSuffix(name, SignInSuffix) + "-signin."
		return e
	}
	if strings.HasSuffix(name, ClaimSuffix) {
		e := clierr.New(clierr.Usage, "A configuration name may not end in \""+ClaimSuffix+"\": that name is kept for a claimable cloud's claim link.")
		e.Fix = "Choose a name that does not end in \"" + ClaimSuffix + "\", such as " + strings.TrimSuffix(name, ClaimSuffix) + "-claim."
		return e
	}
	return nil
}

// ProvisioningCredentials are the credentials-free settings for a request that needs none
// (creating a claimable cloud): the API host from CLOUDINARY_UPLOAD_PREFIX, else
// DefaultAPIHost, and the proxy from CLOUDINARY_API_PROXY, read as the split environment form
// reads them and as the SDKs read upload_prefix for the provisioning API. No key or secret.
func ProvisioningCredentials(getenv func(string) string) Credentials {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	opts := map[string]string{}
	for _, name := range []string{"upload_prefix", "api_proxy"} {
		if v := strings.TrimSpace(getenv("CLOUDINARY_" + strings.ToUpper(name))); v != "" {
			opts[name] = v
		}
	}
	c := Credentials{Options: opts}
	c.applyOptions()
	return c
}

// truthy reads a boolean option: "true", "1" and "yes" (any case) are true.
func truthy(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "1", "yes":
		return true
	}
	return false
}

// NeedsSecret returns the error for an action that needs the API secret (what, such as
// "Signing a URL") when creds have none, or nil when they have one. A signed-in configuration
// never has one; its message says so (AUTH_MISSING). drop names how to do without it ("drop
// --sign"), or "" when there is no way.
func NeedsSecret(creds Credentials, what, drop string) error {
	if creds.APISecret != "" {
		return nil
	}
	if creds.SignIn != "" {
		e := clierr.New(clierr.AuthMissing, what+" needs the API secret, and a sign-in has none ("+sourceLabel(creds.Source)+" is signed in).")
		e.Fix = "Use an API key for this: pass -c " + URLShape + ", set CLOUDINARY_URL, or pass --profile with a configuration saved with cld config -n"
		if drop != "" {
			e.Fix += "; or " + drop
		}
		e.Fix += "."
		return e
	}
	e := clierr.New(clierr.AuthMissing, what+" needs the API secret, and the credentials have none.")
	e.Fix = "Set CLOUDINARY_URL to " + URLShape
	if drop != "" {
		e.Fix += ", or " + drop
	}
	e.Fix += "."
	return e
}
