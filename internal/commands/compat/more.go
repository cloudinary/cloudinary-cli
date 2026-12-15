package compat

import (
	"crypto/sha1" //nolint:gosec // the SDK's notification signature is SHA-1 unless told otherwise
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/cldurl"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/sign"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// The builds of the later families, ported from cloudinary-python 1.47.0: collections.py,
// provisioning/account.py with api_client/call_account_api.py, and utils.py.

// ---- collections ------------------------------------------------------------------------------

var (
	publicPageParams       = strs("name", "available_from", "expires_at", "show_download_original_option", "download_transformations", "create_download_transformations")
	publicPageUpdateParams = append(append([]string(nil), publicPageParams...), "protection_mode", "allowed_emails", "allowed_domains", "allow_any", "custom_layout_url")
)

// collectionsAPI is __call_collections_api: _call_v2_api with the module asset_management. The
// X-Cld-Customer-External-Id header the SDK added for an OAuth token is not sent (cld api
// collections does not send it either).
func (c *call) collectionsAPI(method string, uri []any, params any) (reqs, error) {
	return c.admin(method, jsonV2, "asset_management", append([]any{"collections"}, uri...), params)
}

// colCall is a collections function whose parameters are only(options, keys...) and whose URI is
// uri: an argument name stands for its value, any other word is literal.
func colCall(method string, keys []string, uri ...string) func(*call) (reqs, error) {
	return func(c *call) (reqs, error) {
		params := newDict()
		if len(keys) > 0 {
			var err error
			if params, err = c.only(c.o, keys...); err != nil {
				return nil, err
			}
		}
		return c.collectionsAPI(method, c.uriOf(uri), params)
	}
}

// uriOf replaces each word of uri that names an argument with the argument's value.
func (c *call) uriOf(uri []string) []any {
	out := make([]any, len(uri))
	for i, u := range uri {
		if v, ok := c.a[u]; ok {
			out[i] = oneSegment{v}
		} else {
			out[i] = u
		}
	}
	return out
}

func colCreate(c *call) (reqs, error) {
	params, err := c.only(c.o, "description", "type", "configuration")
	if err != nil {
		return nil, err
	}
	params.Set("name", c.arg("name"))
	return c.collectionsAPI("post", nil, params)
}

// colAssets is add_collection_assets and remove_collection_assets: the body is the list of asset
// IDs (__asset_ids_list: a string is wrapped in a list).
func colAssets(method string) func(*call) (reqs, error) {
	return func(c *call) (reqs, error) {
		var ids []any
		switch v := c.arg("asset_ids").(type) {
		case string:
			ids = []any{v}
		case []any:
			ids = v
		default:
			return nil, c.pyError(fmt.Sprintf("'%s' object is not iterable", typeName(v)))
		}
		return c.collectionsAPI(method, []any{oneSegment{c.arg("collection_id")}, "assets"}, ids)
	}
}

// ---- provisioning -----------------------------------------------------------------------------

// accountReserved are the options _call_account_api and execute_request took to change the
// connection: refused, as for admin.
var accountReserved = []string{"provisioning_api_key", "provisioning_api_secret", "upload_prefix", "api_version",
	"oauth_token", "api_key", "api_secret", "headers", "extra_headers", "body", "params", "method", "uri", "auth",
	"http_connector", "api_url"}

// argParams returns the params dict of a provisioning function, built from its named arguments in
// order: "key" takes the argument of that name, "key=arg" the argument arg.
func argParams(keys ...string) func(*call) *Dict {
	return func(c *call) *Dict {
		d := newDict()
		for _, k := range keys {
			key, arg, ok := strings.Cut(k, "=")
			if !ok {
				arg = key
			}
			d.Set(key, c.arg(arg))
		}
		return d
	}
}

// provCall is a provisioning function: params from its arguments, and the URI after the
// account: "@name" is the argument's value, "%name" its str(), any other word literal.
func provCall(method string, params func(*call) *Dict, uri ...string) func(*call) (reqs, error) {
	return func(c *call) (reqs, error) {
		p := newDict()
		if params != nil {
			p = params(c)
		}
		segs := make([]any, 0, len(uri))
		for _, u := range uri {
			switch {
			case strings.HasPrefix(u, "@"):
				segs = append(segs, oneSegment{c.arg(u[1:])})
			case strings.HasPrefix(u, "%"):
				s, ok := pyStr(c.arg(u[1:]))
				if !ok {
					return nil, c.pyError("the " + u[1:] + " must be a single value")
				}
				segs = append(segs, oneSegment{s})
			default:
				segs = append(segs, u)
			}
		}
		return c.account(method, segs, p)
	}
}

func provUsers(c *call) (reqs, error) {
	ids, err := c.encodeList(c.arg("user_ids"))
	if err != nil {
		return nil, err
	}
	p := dictOf("ids", ids, "sub_account_id", c.arg("sub_account_id"), "status", c.arg("status"),
		"prefix", c.arg("prefix"), "last_login", c.arg("last_login"), "from", c.arg("from_date"), "to", c.arg("to_date"))
	return c.account("get", []any{"users"}, p)
}

func provDeleteAccessKey(c *call) (reqs, error) {
	segs := []any{"sub_accounts", oneSegment{c.arg("sub_account_id")}, "access_keys"}
	if k := c.arg("api_key"); k != nil {
		s, ok := pyStr(k)
		if !ok {
			return nil, c.pyError("the api_key must be a single value")
		}
		segs = append(segs, oneSegment{s})
		c.operation = "deleteAccessKey"
	}
	return c.account("delete", segs, dictOf("name", c.arg("name")))
}

// account builds a Provisioning API request as _call_account_api did: the URL
// <host>/v1_1/provisioning/accounts/<account_id>/<uri>, the account_id option overriding the
// configured account, basic authentication with the provisioning key pair (the transport adds it
// from CLOUDINARY_ACCOUNT_URL), params normalised, a GET's as the query and the others' as a
// JSON body.
func (c *call) account(method string, uri []any, params *Dict) (reqs, error) {
	if err := c.checkReserved(accountReserved); err != nil {
		return nil, err
	}
	timeout, err := c.timeout()
	if err != nil {
		return nil, err
	}
	acct := c.o.Pop("account_id", c.cloud)
	if !truthy(acct) {
		e := clierr.New(clierr.AuthMissing, "No account is configured: the provisioning methods work on an account.")
		e.Fix = "Set CLOUDINARY_ACCOUNT_URL=account://<provisioning_key>:<provisioning_secret>@<account_id>."
		return nil, e
	}
	// Every value from the command line (the account, the IDs) is one segment ("/" escaped,
	// "." and ".." refused), so the account's key pair goes to no other endpoint.
	parts := []string{"", "v1_1", "provisioning"}
	for _, s := range append([]any{"accounts", oneSegment{acct}}, uri...) {
		if one, ok := s.(oneSegment); ok {
			seg, err := c.segment(one.v)
			if err != nil {
				return nil, err
			}
			parts = append(parts, seg)
			continue
		}
		parts = append(parts, s.(string))
	}
	path := strings.Join(parts, "/")
	method = strings.ToUpper(method)
	req := transport.Request{
		Method: method, Path: path, Auth: transport.AuthBasic, Timeout: timeout,
		Write: method != "GET", Idempotent: method == "GET" || method == "PUT" || method == "DELETE",
	}
	if method == "GET" {
		q, err := c.query(params)
		if err != nil {
			return nil, err
		}
		req.Query = q
	} else {
		req.Encoding = transport.EncodingJSON
		req.JSONBody = []byte(pyDumps(normalized(params), false))
	}
	return []transport.Request{req}, nil
}

// ---- utils ------------------------------------------------------------------------------------

// utilsReserved are the options of the signing utilities that would replace the configured
// credentials: refused, as credentials come from the configuration.
var utilsReserved = []string{"api_key", "api_secret", "oauth_token", "signature_version", "non_signable"}

// localResult is what a utils method returns: a text value, or a verification's outcome.
type localResult struct {
	text     string
	verified *bool
}

// secret returns the configured API secret, or the error saying the configuration has none.
func (c *call) secret(what string) (string, error) {
	if c.opts.APISecret != "" {
		return c.opts.APISecret, nil
	}
	if c.opts.NeedSecret != nil {
		return "", c.opts.NeedSecret(what)
	}
	e := clierr.New(clierr.AuthMissing, what+" needs the API secret, and the credentials have none.")
	e.Fix = "Set CLOUDINARY_URL to cloudinary://<api_key>:<api_secret>@<cloud_name>."
	return "", e
}

// algorithm reads an algorithm argument or option as compute_hex_hash did: a falsy value is the
// configured signature_algorithm; otherwise only "sha1" and "sha256", exactly (the SDK's
// signature_algorithms keys: "SHA256" was refused). The value given is never echoed: it may be
// a secret typed in the wrong place.
func (c *call) algorithm(v any) (sign.Algorithm, error) {
	if !truthy(v) {
		alg, ok := sign.ParseAlgorithm(c.opts.SignatureAlgorithm)
		if !ok {
			return "", usageErr("The configuration's signature_algorithm is neither sha1 nor sha256.",
				"Set signature_algorithm to sha1 or sha256 in the configuration, or remove it.")
		}
		return alg, nil
	}
	switch v {
	case "sha1":
		return sign.SHA1, nil
	case "sha256":
		return sign.SHA256, nil
	}
	return "", usageErr(fmt.Sprintf("cld %s %s: unsupported hash algorithm.", c.m.Family, c.m.Name),
		"Give sha1 or sha256, in lower case.")
}

// optionAlgorithm is sign_request's options.get("signature_algorithm", config).
func (c *call) optionAlgorithm() (sign.Algorithm, error) {
	if !c.o.Has("signature_algorithm") {
		return c.algorithm(nil)
	}
	v := c.o.Get("signature_algorithm", nil)
	if !truthy(v) {
		return "", usageErr(fmt.Sprintf("cld %s %s: unsupported hash algorithm.", c.m.Family, c.m.Name),
			"Give signature_algorithm=sha1 or sha256, or leave it out.")
	}
	return c.algorithm(v)
}

// pySignParam is one value of api_sign_request's params_to_sign as api_string_to_sign wrote it,
// with no cleanup_params first: a falsy value (False, None, "", 0, 0.0, an empty list or dict)
// is left out, True is "true", a list is joined with commas (its items must be strings), any
// other value is str(). A non-empty dict, whose str() is a Python repr, is refused.
func (c *call) pySignParam(k string, v any) (sign.Param, bool, error) {
	if !truthy(v) {
		return sign.Param{}, false, nil
	}
	switch x := v.(type) {
	case bool:
		return sign.Param{Key: k, Value: "true"}, true, nil
	case string:
		return sign.Param{Key: k, Value: x}, true, nil
	case pyInt:
		return sign.Param{Key: k, Value: string(x)}, true, nil
	case float64:
		return sign.Param{Key: k, Value: sign.PythonFloat(x)}, true, nil
	case []any:
		items, err := c.strItems(x)
		if err != nil {
			return sign.Param{}, false, err
		}
		return sign.Param{Key: k, Value: strings.Join(items, ",")}, true, nil
	}
	return sign.Param{}, false, c.pyError(fmt.Sprintf("a %s value cannot be signed (parameter %s)", typeName(v), k))
}

// signParam is one value as api_string_to_sign wrote it: keep is false for a value it left out.
func (c *call) signParam(k string, v any) (sign.Param, bool, error) {
	var s string
	var keep bool
	switch x := v.(type) {
	case pyInt:
		n, err := strconv.ParseInt(string(x), 10, 64)
		if err != nil {
			s, keep = string(x), x != "0"
		} else {
			s, keep = sign.Serialize(n)
		}
	case []any:
		items, err := c.strItems(x)
		if err != nil {
			return sign.Param{}, false, err
		}
		s, keep = sign.Serialize(items)
	case string, bool, float64, nil:
		s, keep = sign.Serialize(x)
	default:
		return sign.Param{}, false, c.pyError(fmt.Sprintf("a %s value cannot be signed (parameter %s)", typeName(v), k))
	}
	return sign.Param{Key: k, Value: s}, keep, nil
}

// signedURL is sign_request(params) appended to base as a query: cleanup_params, the signature
// over every value kept (signature version 2), then signature and api_key, encoded as urlencode
// does (spaces as +). With doseq a list is sent as name[] values (bracketize_seq); without it a
// list cannot be sent.
func (c *call) signedURL(base string, params *Dict, doseq bool) (string, error) {
	secret, err := c.secret("Signing a download URL")
	if err != nil {
		return "", err
	}
	alg, err := c.optionAlgorithm()
	if err != nil {
		return "", err
	}
	p := cleanupParams(params)
	var toSign []sign.Param
	var q []string
	for _, k := range p.keys {
		v := p.vals[k]
		sp, keep, err := c.signParam(k, v)
		if err != nil {
			return "", err
		}
		if keep {
			toSign = append(toSign, sp)
		}
		if list, ok := v.([]any); ok {
			if !doseq {
				return "", c.pyError(fmt.Sprintf("a list cannot be sent in this URL (parameter %s)", k))
			}
			for _, item := range list {
				s, _ := pyStr(item)
				q = append(q, url.QueryEscape(k+"[]")+"="+url.QueryEscape(s))
			}
			continue
		}
		s, ok := pyStr(v)
		if !ok {
			return "", c.pyError(fmt.Sprintf("a %s value cannot be sent in a URL (parameter %s)", typeName(v), k))
		}
		q = append(q, url.QueryEscape(k)+"="+url.QueryEscape(s))
	}
	sig := sign.Sign(toSign, secret, alg, sign.DefaultVersion)
	q = append(q, "signature="+url.QueryEscape(sig), "api_key="+url.QueryEscape(c.opts.APIKey))
	return base + "?" + strings.Join(q, "&"), nil
}

// apiURL is base_api_url(path...): the upload_prefix option or the configured API host, v1_1,
// the cloud_name option or the configured cloud, then path.
func (c *call) apiURL(path ...any) (string, error) {
	prefix := c.o.Get("upload_prefix", c.opts.APIHost)
	ps, ok := prefix.(string)
	if !ok {
		return "", c.pyError("upload_prefix must be a string")
	}
	if ps == "" {
		ps = cldurl.DefaultAPIHost
	}
	cloud, err := c.cloudName(false)
	if err != nil {
		return "", err
	}
	parts := []string{ps, "v1_1", cloud}
	for i, s := range path {
		str, ok := s.(string)
		if !ok {
			return "", c.pyError(fmt.Sprintf("sequence item %d: expected str instance, %s found", i+3, typeName(s)))
		}
		parts = append(parts, str)
	}
	return strings.Join(parts, "/"), nil
}

// resourceTypeURL is cloudinary_api_url(action): the resource_type option (default image), then
// action.
func (c *call) resourceTypeURL(action string) (string, error) {
	return c.apiURL(c.o.Get("resource_type", "image"), action)
}

func (c *call) text(s string) (reqs, error) {
	c.local = &localResult{text: s}
	return nil, nil
}

func (c *call) verified(ok bool) (reqs, error) {
	c.local = &localResult{verified: &ok}
	return nil, nil
}

func utilAPISignRequest(c *call) (reqs, error) {
	params, ok := c.arg("params_to_sign").(*Dict)
	if !ok {
		return nil, c.pyError(fmt.Sprintf("'%s' object has no attribute 'items'", typeName(c.arg("params_to_sign"))))
	}
	secret, ok := c.arg("api_secret").(string)
	if !ok || secret == "" {
		return nil, c.pyError("Must supply api_secret")
	}
	c.secrets = append(c.secrets, secret)
	// Its algorithm is passed straight to compute_hex_hash: unlike the verify utilities, an
	// empty, null or false one is not the configured algorithm but an error.
	if !truthy(c.arg("algorithm")) {
		return nil, usageErr("cld utils api_sign_request: unsupported hash algorithm.", "Give sha1 or sha256, in lower case.")
	}
	alg, err := c.algorithm(c.arg("algorithm"))
	if err != nil {
		return nil, err
	}
	// api_string_to_sign only compares signature_version >= 2: any number (or bool) will do.
	version := 1
	switch v := c.arg("signature_version").(type) {
	case pyInt:
		if n, err := strconv.ParseInt(string(v), 10, 64); err != nil || n >= 2 {
			version = 2
		}
	case float64:
		if v >= 2 {
			version = 2
		}
	case bool:
	default:
		return nil, c.pyError(fmt.Sprintf("'>=' not supported between instances of '%s' and 'int'", typeName(v)))
	}
	var toSign []sign.Param
	for _, k := range params.keys {
		sp, keep, err := c.pySignParam(k, params.vals[k])
		if err != nil {
			return nil, err
		}
		if keep {
			toSign = append(toSign, sp)
		}
	}
	return c.text(sign.Sign(toSign, secret, alg, version))
}

func utilCloudinaryURL(c *call) (reqs, error) {
	if err := c.checkReserved(utilsReserved); err != nil {
		return nil, err
	}
	// The SDK took only a string (a number failed in a regular expression), and an empty one
	// gave an empty URL, which the old CLI printed as nothing and exit 1.
	source, ok := c.arg("source").(string)
	if !ok {
		return nil, c.pyError(fmt.Sprintf("expected string or bytes-like object, got '%s'", typeName(c.arg("source"))))
	}
	if source == "" {
		return nil, usageErr("cld utils cloudinary_url needs a public ID or a remote URL as its source.",
			"Give one, for example: cld utils cloudinary_url sample.")
	}
	opts := cldurl.Options{}
	for _, k := range c.o.keys {
		opts[k] = urlValue(c.o.vals[k])
	}
	cfg := c.opts.Delivery
	if signs, _ := opts["sign_url"].(bool); signs || truthy(c.o.Get("sign_url", nil)) {
		secret, err := c.secret("Signing a URL")
		if err != nil {
			return nil, err
		}
		cfg.APISecret = secret
	}
	u, err := cldurl.Build(cfg, source, opts)
	if err != nil {
		return nil, err
	}
	return c.text(u)
}

// downloadArchiveURL is download_archive_url(**o): archive_params with mode=download, signed, on
// <resource_type>/generate_archive.
func (c *call) downloadArchiveURL(o *Dict) (reqs, error) {
	if err := c.checkReserved(utilsReserved); err != nil {
		return nil, err
	}
	p, err := c.archiveParams(o)
	if err != nil {
		return nil, err
	}
	p.Set("mode", "download")
	base, err := c.resourceTypeURL("generate_archive")
	if err != nil {
		return nil, err
	}
	u, err := c.signedURL(base, p, true)
	if err != nil {
		return nil, err
	}
	return c.text(u)
}

func utilDownloadArchiveURL(c *call) (reqs, error) { return c.downloadArchiveURL(c.o) }

func utilDownloadZipURL(c *call) (reqs, error) {
	o := c.o.Copy()
	o.Set("target_format", "zip")
	c.o = o
	return c.downloadArchiveURL(o)
}

func utilDownloadFolder(c *call) (reqs, error) {
	c.o.Set("prefixes", c.arg("folder_path"))
	if !c.o.Has("resource_type") {
		c.o.Set("resource_type", "all")
	}
	return c.downloadArchiveURL(c.o)
}

func utilDownloadBackedupAsset(c *call) (reqs, error) {
	if err := c.checkReserved(utilsReserved); err != nil {
		return nil, err
	}
	p := dictOf("timestamp", c.o.Get("timestamp", c.now), "asset_id", c.arg("asset_id"), "version_id", c.arg("version_id"))
	base, err := c.apiURL("download_backup")
	if err != nil {
		return nil, err
	}
	u, err := c.signedURL(base, p, true)
	if err != nil {
		return nil, err
	}
	return c.text(u)
}

func utilPrivateDownloadURL(c *call) (reqs, error) {
	if err := c.checkReserved(utilsReserved); err != nil {
		return nil, err
	}
	p := dictOf("timestamp", c.now, "public_id", c.arg("public_id"), "format", c.arg("format"),
		"type", c.o.Get("type", nil), "attachment", c.o.Get("attachment", nil), "expires_at", c.o.Get("expires_at", nil))
	base, err := c.resourceTypeURL("download")
	if err != nil {
		return nil, err
	}
	u, err := c.signedURL(base, p, false)
	if err != nil {
		return nil, err
	}
	return c.text(u)
}

func utilVerifyAPIResponseSignature(c *call) (reqs, error) {
	secret, err := c.secret("Verifying a signature")
	if err != nil {
		return nil, err
	}
	alg, err := c.algorithm(c.arg("algorithm"))
	if err != nil {
		return nil, err
	}
	var toSign []sign.Param
	for _, k := range []string{"public_id", "version"} {
		sp, keep, err := c.pySignParam(k, c.arg(k))
		if err != nil {
			return nil, err
		}
		if keep {
			toSign = append(toSign, sp)
		}
	}
	got, _ := c.arg("signature").(string)
	_, isStr := c.arg("signature").(string)
	return c.verified(isStr && got == sign.Sign(toSign, secret, alg, 1))
}

func utilVerifyNotificationSignature(c *call) (reqs, error) {
	secret, err := c.secret("Verifying a signature")
	if err != nil {
		return nil, err
	}
	ts, ok := pyStr(c.arg("timestamp"))
	tsInt, perr := strconv.ParseInt(strings.TrimSpace(ts), 10, 64)
	if !ok || perr != nil {
		return nil, c.pyError(fmt.Sprintf("invalid literal for int() with base 10: '%v'", ts))
	}
	var vf float64
	switch v := c.arg("valid_for").(type) {
	case pyInt:
		n, err := strconv.ParseFloat(string(v), 64)
		if err != nil {
			return nil, c.pyError("valid_for must be a number of seconds")
		}
		vf = n
	case float64:
		vf = v
	default:
		return nil, c.pyError("valid_for must be a number of seconds")
	}
	now, _ := strconv.ParseInt(c.now, 10, 64)
	if float64(tsInt) < float64(now)-vf {
		return c.verified(false)
	}
	body, ok := c.arg("body").(string)
	if !ok {
		return nil, c.pyError("Body should be type of string")
	}
	alg, err := c.algorithm(c.arg("algorithm"))
	if err != nil {
		return nil, err
	}
	payload := []byte(body + ts + secret)
	var sum string
	if alg == sign.SHA256 {
		h := sha256.Sum256(payload)
		sum = hex.EncodeToString(h[:])
	} else {
		h := sha1.Sum(payload) //nolint:gosec // the SDK's default
		sum = hex.EncodeToString(h[:])
	}
	got, isStr := c.arg("signature").(string)
	return c.verified(isStr && got == sum)
}
