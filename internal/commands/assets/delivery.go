package assets

import (
	neturl "net/url"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/cldurl"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
)

// DeliveryConfig maps the credentials' delivery options into the URL builder's configuration,
// as `cld url` does: secure is on unless the credentials turn it off, secure_cdn_subdomain
// follows cdn_subdomain on shared domains when unset, as in the SDK.
func DeliveryConfig(creds config.Credentials) cldurl.Config {
	d := creds.Delivery
	secure, privateCDN := d.Secure, d.PrivateCDN
	cdnSub := d.CDNSubdomain
	cfg := cldurl.Config{
		CloudName:          creds.CloudName,
		APISecret:          creds.APISecret,
		Secure:             &secure,
		PrivateCDN:         &privateCDN,
		CDNSubdomain:       &cdnSub,
		SignatureAlgorithm: creds.Options["signature_algorithm"],
	}
	if _, ok := creds.Options["secure_cdn_subdomain"]; ok {
		secureCDNSub := d.SecureCDNSubdomain
		cfg.SecureCDNSubdomain = &secureCDNSub
	}
	if d.CName != "" {
		cname := d.CName
		cfg.CName = &cname
	}
	if d.SecureDistribution != "" {
		sd := d.SecureDistribution
		cfg.SecureDistribution = &sd
	}
	if v, ok := creds.Options["long_url_signature"]; ok {
		long := Truthy(v)
		cfg.LongURLSignature = &long
	}
	return cfg
}

// Truthy reports whether an option's text means true: true, 1 or yes, in any case.
func Truthy(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "1", "yes":
		return true
	}
	return false
}

// DeclareSignedURL declares a signed address secret before it can reach any output: the whole
// address, and the values that sign it (signature, and an auth token's __cld_token__ in the
// query or the path), so a server that echoes only part of it is masked too. declare may be nil.
func DeclareSignedURL(declare func(string), u string) {
	if declare == nil || u == "" {
		return
	}
	declare(u)
	parsed, err := neturl.Parse(u)
	if err != nil {
		return
	}
	q := parsed.Query()
	for _, k := range []string{"signature", "__cld_token__"} {
		if v := q.Get(k); v != "" {
			declare(v)
		}
	}
	for _, seg := range strings.Split(parsed.Path, "/") {
		if strings.HasPrefix(seg, "__cld_token__=") {
			declare(strings.TrimPrefix(seg, "__cld_token__="))
		} else if strings.HasPrefix(seg, "s--") && strings.HasSuffix(seg, "--") {
			declare(seg)
		}
	}
}
