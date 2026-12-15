// Package cldurl builds Cloudinary delivery URLs. It is the CLI's own port of
// the Python SDK's cloudinary_url (cloudinary 1.47.0), proven byte for byte
// against the SDK by the cases in testdata/reference/urls.json. The Go SDK is
// never used: URL building and signing are the CLI's own code.
package cldurl

import (
	"bytes"
	"encoding/json"
	"hash/crc32"
	"regexp"
	"strconv"
	"strings"
)

const (
	sharedCDN          = "res.cloudinary.com"
	oldAkamaiSharedCDN = "cloudinary-a.akamaihd.net"
)

var (
	collapseSlashesRE = regexp.MustCompile(`([^:])/+`)
	httpRE            = regexp.MustCompile(`^https?:`)
	httpSlashRE       = regexp.MustCompile(`^https?:/`)
	versionRE         = regexp.MustCompile(`^v[0-9]+`)
	sharedCDNRE       = regexp.MustCompile(`res.cloudinary.com`)
)

// Config is the account configuration the SDK reads when an option is absent.
// A nil pointer is Python's None: absent and unset are the same thing.
type Config struct {
	CloudName          string         `json:"cloud_name"`
	APISecret          string         `json:"api_secret"`
	Secure             *bool          `json:"secure,omitempty"`
	CName              *string        `json:"cname,omitempty"`
	PrivateCDN         *bool          `json:"private_cdn,omitempty"`
	SecureDistribution *string        `json:"secure_distribution,omitempty"`
	CDNSubdomain       *bool          `json:"cdn_subdomain,omitempty"`
	SecureCDNSubdomain *bool          `json:"secure_cdn_subdomain,omitempty"`
	SignatureAlgorithm string         `json:"signature_algorithm,omitempty"` // "" means sha1
	LongURLSignature   *bool          `json:"long_url_signature,omitempty"`
	AuthToken          map[string]any `json:"auth_token,omitempty"`
}

// value returns the configured value for an option key, nil when unset.
func (c Config) value(key string) any {
	switch key {
	case "secure":
		return boolPtr(c.Secure)
	case "cname":
		return strPtr(c.CName)
	case "private_cdn":
		return boolPtr(c.PrivateCDN)
	case "secure_distribution":
		return strPtr(c.SecureDistribution)
	case "cdn_subdomain":
		return boolPtr(c.CDNSubdomain)
	case "secure_cdn_subdomain":
		return boolPtr(c.SecureCDNSubdomain)
	case "long_url_signature":
		return boolPtr(c.LongURLSignature)
	case "signature_algorithm":
		if c.SignatureAlgorithm == "" {
			return signatureSHA1
		}
		return c.SignatureAlgorithm
	case "api_secret":
		if c.APISecret == "" {
			return nil
		}
		return c.APISecret
	case "cloud_name":
		if c.CloudName == "" {
			return nil
		}
		return c.CloudName
	}
	return nil
}

func boolPtr(p *bool) any {
	if p == nil {
		return nil
	}
	return *p
}

func strPtr(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

// Options holds every option cloudinary_url accepts, keyed by the SDK's names
// (width, crop, transformation, sign_url, ...). Values are nil, bool, string,
// numbers (json.Number, int, int64, float64), []any, []string and
// map[string]any; order matters only inside lists, so chains and variables are
// lists. DecodeOptions reads one from JSON.
type Options map[string]any

// DecodeOptions reads Options from a JSON object, keeping numbers exactly as
// written so they print as the SDK prints them.
func DecodeOptions(data []byte) (Options, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var o Options
	if err := dec.Decode(&o); err != nil {
		return nil, err
	}
	return o, nil
}

// Simple is the small typed front door for the CLI's own use.
type Simple struct {
	ResourceType      string // "" means image
	Type              string // "" means upload
	Format            string
	Version           string
	RawTransformation string
	Sign              bool
	Secure            *bool // nil follows Config.Secure
}

// Options returns s as Options.
func (s Simple) Options() Options {
	o := Options{}
	if s.ResourceType != "" {
		o["resource_type"] = s.ResourceType
	}
	if s.Type != "" {
		o["type"] = s.Type
	}
	if s.Format != "" {
		o["format"] = s.Format
	}
	if s.Version != "" {
		o["version"] = s.Version
	}
	if s.RawTransformation != "" {
		o["raw_transformation"] = s.RawTransformation
	}
	if s.Sign {
		o["sign_url"] = true
	}
	if s.Secure != nil {
		o["secure"] = *s.Secure
	}
	return o
}

// BuildSimple is Build with typed options.
func BuildSimple(cfg Config, source string, s Simple) (string, error) {
	return Build(cfg, source, s.Options())
}

// Build returns the delivery URL for source, as the SDK's
// cloudinary_url(source, **opts) does with cfg as its configuration. opts is
// not changed. Every error is a *clierr.Error with code USAGE.
func Build(cfg Config, source string, opts Options) (string, error) {
	o := copyMap(opts)

	// patch_fetch_format
	useFetchFormat := pop(o, "use_fetch_format", nil)
	if eqStr(get(o, "type", "upload"), "fetch") || truthy(useFetchFormat) {
		resourceFormat := pop(o, "format", nil)
		if _, ok := o["fetch_format"]; !ok {
			o["fetch_format"] = resourceFormat
		}
	}
	typ := pop(o, "type", "upload")

	transformation, err := generateTransformation(copyMap(o))
	if err != nil {
		return "", err
	}

	resourceType := pop(o, "resource_type", "image")
	forceVersion := pop(o, "force_version", nil)
	if forceVersion == nil {
		forceVersion = true
	}
	version := pop(o, "version", nil)
	format := pop(o, "format", nil)
	shorten := pop(o, "shorten", nil)
	signURL := pop(o, "sign_url", nil)
	apiSecret := pop(o, "api_secret", cfg.value("api_secret"))
	urlSuffix := pop(o, "url_suffix", nil)
	useRootPath := pop(o, "use_root_path", nil)
	authToken := pop(o, "auth_token", nil)
	longURLSignature := pop(o, "long_url_signature", cfg.value("long_url_signature"))
	signatureAlgorithm := pop(o, "signature_algorithm", cfg.value("signature_algorithm"))
	if b, ok := authToken.(bool); !ok || b {
		var cfgToken any
		if cfg.AuthToken != nil {
			cfgToken = cfg.AuthToken
		}
		authToken, err = mergeDicts(cfgToken, authToken)
		if err != nil {
			return "", err
		}
	}

	if source == "" || eqStr(typ, "upload") && httpRE.MatchString(source) {
		return source, nil
	}

	resourceType, typ, err = finalizeResourceType(resourceType, typ, urlSuffix, useRootPath, shorten)
	if err != nil {
		return "", err
	}
	source, sourceToSign, err := finalizeSource(source, format, urlSuffix)
	if err != nil {
		return "", err
	}

	if !truthy(version) && truthy(forceVersion) && strings.Contains(sourceToSign, "/") &&
		!httpSlashRE.MatchString(sourceToSign) && !versionRE.MatchString(sourceToSign) {
		version = "1"
	}
	if truthy(version) {
		version = "v" + pyStr(version)
	} else {
		version = nil
	}

	transformation = collapseSlashesRE.ReplaceAllString(transformation, "${1}/")

	var signature any
	if truthy(signURL) {
		sign := !truthy(authToken)
		if !sign {
			tok := authToken.(map[string]any)
			sign = truthy(pop(tok, "set_url_signature", false))
		}
		if sign {
			s, err := urlSignature(transformation, sourceToSign, apiSecret, longURLSignature, signatureAlgorithm)
			if err != nil {
				return "", err
			}
			signature = s
		}
	}

	o["source"] = source
	prefix, err := distributionPrefix(cfg, o)
	if err != nil {
		return "", err
	}

	parts := []any{prefix, resourceType, typ, signature, transformation, version, source}
	var kept []any
	for _, p := range parts {
		if truthy(p) {
			kept = append(kept, p)
		}
	}
	url, err := joinStrings(kept, "/", "resource_type and type")
	if err != nil {
		return "", err
	}

	if truthy(signURL) && truthy(authToken) {
		params := copyMap(authToken.(map[string]any))
		params["url"] = urlPath(url)
		token, err := generateAuthToken(params)
		if err != nil {
			return "", err
		}
		url += "?" + token
	}
	return url, nil
}

// mergeDicts is the SDK's merge(a, b) of two optional mappings.
func mergeDicts(dicts ...any) (any, error) {
	var result map[string]any
	for _, d := range dicts {
		if d == nil {
			continue
		}
		m, ok := d.(map[string]any)
		if !ok {
			return nil, errType("auth_token", "a mapping or false")
		}
		if result == nil {
			result = copyMap(m)
			continue
		}
		for k, v := range m {
			result[k] = v
		}
	}
	if result == nil {
		return nil, nil
	}
	return result, nil
}

// finalizeResourceType is finalize_resource_type.
func finalizeResourceType(resourceType, typ, urlSuffix, useRootPath, shorten any) (any, any, error) {
	uploadType := typ
	if !truthy(uploadType) {
		uploadType = "upload"
	}
	if urlSuffix != nil {
		switch {
		case eqStr(resourceType, "image") && eqStr(uploadType, "upload"):
			resourceType, uploadType = "images", nil
		case eqStr(resourceType, "raw") && eqStr(uploadType, "upload"):
			resourceType, uploadType = "files", nil
		default:
			return nil, nil, errPy("url_suffix works only for image/upload and raw/upload",
				"Drop --url-suffix, or use it with image or raw assets of type upload")
		}
	}
	if truthy(useRootPath) {
		if eqStr(resourceType, "image") && eqStr(uploadType, "upload") ||
			eqStr(resourceType, "images") && uploadType == nil {
			resourceType, uploadType = nil, nil
		} else {
			return nil, nil, errPy("use_root_path works only for image/upload",
				"Drop use_root_path, or use it with image assets of type upload")
		}
	}
	if truthy(shorten) && eqStr(resourceType, "image") && eqStr(uploadType, "upload") {
		resourceType, uploadType = "iu", nil
	}
	return resourceType, uploadType, nil
}

// finalizeSource is finalize_source: the escaped source for the URL and the
// source that is signed.
func finalizeSource(source string, format, urlSuffix any) (string, string, error) {
	source = collapseSlashesRE.ReplaceAllString(source, "${1}/")
	if httpSlashRE.MatchString(source) {
		source = smartEscape(source, unsafeDefault)
		return source, source, nil
	}
	source = smartEscape(pyUnquote(source), unsafeDefault)
	toSign := source
	if urlSuffix != nil {
		suffix, ok := urlSuffix.(string)
		if !ok {
			return "", "", errType("url_suffix", "a string")
		}
		if strings.ContainsAny(suffix, "./") {
			return "", "", errPy("url_suffix must not contain . or /", "Pass a url_suffix without . or /")
		}
		source += "/" + suffix
	}
	if format != nil {
		f, ok := format.(string)
		if !ok {
			return "", "", errType("format", "a string")
		}
		source += "." + f
		toSign += "." + f
	}
	return source, toSign, nil
}

// DistributionPrefix is the SDK's build_distribution_domain({}) for cfg: the scheme, host and,
// on shared domains, the cloud name, with no trailing slash (http://res.cloudinary.com/demo).
// The search URL is built on it. A missing cloud name is USAGE.
func DistributionPrefix(cfg Config) (string, error) {
	return distributionPrefix(cfg, map[string]any{})
}

// distributionPrefix is build_distribution_domain with
// unsigned_download_url_prefix: the scheme, host and, on shared domains, the
// cloud name.
func distributionPrefix(cfg Config, o map[string]any) (string, error) {
	source, _ := pop(o, "source", "").(string)
	cloudNameV := pop(o, "cloud_name", cfg.value("cloud_name"))
	if cloudNameV == nil {
		return "", errPy("no cloud name", "Set a cloud name with CLOUDINARY_URL or --cloud-name")
	}
	cloudName, ok := cloudNameV.(string)
	if !ok {
		return "", errType("cloud_name", "a string")
	}
	secure := pop(o, "secure", cfg.value("secure"))
	privateCDN := pop(o, "private_cdn", cfg.value("private_cdn"))
	cname := pop(o, "cname", cfg.value("cname"))
	secureDistribution := pop(o, "secure_distribution", cfg.value("secure_distribution"))
	cdnSubdomain := pop(o, "cdn_subdomain", cfg.value("cdn_subdomain"))
	secureCDNSubdomain := pop(o, "secure_cdn_subdomain", cfg.value("secure_cdn_subdomain"))

	sharedDomain := !truthy(privateCDN)
	shard := strconv.Itoa(int(crc32.ChecksumIEEE([]byte(source))%5 + 1))
	var prefix string
	switch {
	case truthy(secure):
		if secureDistribution == nil || eqStr(secureDistribution, oldAkamaiSharedCDN) {
			if truthy(privateCDN) {
				secureDistribution = cloudName + "-res.cloudinary.com"
			} else {
				secureDistribution = sharedCDN
			}
		}
		dist, ok := secureDistribution.(string)
		if !ok {
			return "", errType("secure_distribution", "a host name")
		}
		sharedDomain = sharedDomain || dist == sharedCDN
		if secureCDNSubdomain == nil && sharedDomain {
			secureCDNSubdomain = cdnSubdomain
		}
		if truthy(secureCDNSubdomain) {
			dist = sharedCDNRE.ReplaceAllLiteralString(dist, "res-"+shard+".cloudinary.com")
		}
		prefix = "https://" + dist
	case truthy(cname):
		host, ok := cname.(string)
		if !ok {
			return "", errType("cname", "a host name")
		}
		subdomain := ""
		if truthy(cdnSubdomain) {
			subdomain = "a" + shard + "."
		}
		prefix = "http://" + subdomain + host
	default:
		subdomain := "res"
		if truthy(privateCDN) {
			subdomain = cloudName + "-res"
		}
		if truthy(cdnSubdomain) {
			subdomain += "-" + shard
		}
		prefix = "http://" + subdomain + ".cloudinary.com"
	}
	if sharedDomain {
		prefix += "/" + cloudName
	}
	return prefix, nil
}

// urlPath is urllib.parse.urlparse(url).path for the URLs Build makes.
func urlPath(url string) string {
	if i := strings.IndexByte(url, '#'); i >= 0 {
		url = url[:i]
	}
	if i := strings.IndexByte(url, '?'); i >= 0 {
		url = url[:i]
	}
	if i := strings.Index(url, "://"); i >= 0 {
		rest := url[i+3:]
		if j := strings.IndexByte(rest, '/'); j >= 0 {
			url = rest[j:]
		} else {
			url = ""
		}
	}
	// urlparse moves ";params" off the last path segment.
	if strings.Contains(url, "/") {
		if i := strings.IndexByte(url[strings.LastIndexByte(url, '/'):], ';'); i >= 0 {
			url = url[:strings.LastIndexByte(url, '/')+i]
		}
	} else if i := strings.IndexByte(url, ';'); i >= 0 {
		url = url[:i]
	}
	return url
}
