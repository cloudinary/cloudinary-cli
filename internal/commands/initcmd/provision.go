package initcmd

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/mask"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// Creating a claimable cloud: POST
// <api host>/v1_1/provisioning/clouds with a JSON body and no credentials, through the run's
// transport (User-Agent, attribution, the proxy, --timeout, the response size limit), sent at
// most once: a write is never sent again after a transport failure, and Request.Once turns off
// the rate-limit wait and resend, whatever --max-wait says.

// ProvisioningPath is the path of the request that creates a claimable cloud.
const ProvisioningPath = "/v1_1/provisioning/clouds"

// The service's error codes (error.code) that have their own error.
const (
	codeIPRateLimit     = "ip_rate_limit_exceeded"
	codeGlobalRateLimit = "global_rate_limit_exceeded"
	codeDisabled        = "agent_registration_disabled"
	codeGeo             = "geo_location_not_permitted"
	codeDeliveryIPs     = "delivery_ips"
)

// requestBody is the creating request's body, in the SDK's order; a field with no value is
// left out.
func (o *Options) requestBody(rc *runctx.Context) []transport.Pair {
	var body []transport.Pair
	add := func(key string, v any) { body = append(body, transport.Pair{Key: key, Value: v}) }
	if len(o.IPs) > 0 {
		add("delivery_ips", append([]string(nil), o.IPs...))
	}
	if o.Email != "" {
		add("email", o.Email)
	}
	// What the run's attribution knows about the agent (X-Cld-Agent-Referral's members): the
	// tool it runs in and its model. Nothing about the person.
	ref := transport.ReferralValues(rc.Getenv, rc.Options.Referral)
	if v := ref["surface"]; v != "" {
		add("agent_framework", v)
	}
	if v := ref["model"]; v != "" {
		add("agent_llm_model", v)
	}
	if o.Goal != "" {
		add("agent_goal", o.Goal)
	}
	return body
}

// answer is what cld reads from the service's answer.
type answer struct {
	CloudName, APIKey, APISecret   string
	AccountID, ClaimURL, ExpiresAt string
	DeliveryIPs                    []string
	// Guidance is the service's guidance, unchanged: a string as sent, or, should the service
	// send another JSON value (an object, a list), that value as it is; nil when absent or null.
	Guidance any
	// warnings are what the answer itself calls for (a claim link at another host).
	warnings []string
}

// recorder wraps the client's HTTP sender to keep the status and body of the answer (the
// transport's error keeps only a message) and to learn whether the request was written before
// a failure. It counts the sends: the request goes once.
type recorder struct {
	inner transport.Doer

	mu        sync.Mutex
	sends     int
	answered  bool
	status    int
	body      []byte
	traced    bool // the sender reported connection events (a real network sender)
	connected bool // a connection was made, so the request may have been written
}

// Do sends req through the inner sender with a trace, and keeps the answer.
func (r *recorder) Do(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	r.sends++
	r.mu.Unlock()
	note := func(connected bool) {
		r.mu.Lock()
		r.traced = true
		r.connected = r.connected || connected
		r.mu.Unlock()
	}
	trace := &httptrace.ClientTrace{
		GetConn:      func(string) { note(false) },
		GotConn:      func(httptrace.GotConnInfo) { note(true) },
		WroteHeaders: func() { note(true) },
	}
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
	resp, err := r.inner.Do(req)
	if err != nil {
		return nil, err
	}
	data, rerr := io.ReadAll(io.LimitReader(resp.Body, transport.MaxResponseBytes+1))
	_ = resp.Body.Close()
	r.mu.Lock()
	r.answered, r.status, r.body = true, resp.StatusCode, data
	r.mu.Unlock()
	var body io.Reader = bytes.NewReader(data)
	if rerr != nil {
		body = io.MultiReader(body, errReader{rerr})
	}
	resp.Body = io.NopCloser(body)
	return resp, nil
}

// mayHaveSent reports whether a failed send may have reached the service: always, unless the
// sender traced its connection attempts and none connected.
func (r *recorder) mayHaveSent() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.answered || !r.traced || r.connected
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

// create sends the creating request once and reads the answer. Every secret in the answer is
// declared before it is read further. Errors follow the contract's table.
func (o *Options) create(rc *runctx.Context) (answer, error) {
	cl, err := rc.ClientFor(config.ProvisioningCredentials(rc.Getenv))
	if err != nil {
		return answer{}, err
	}
	rec := &recorder{inner: cl.HTTP}
	cl.HTTP = rec
	resp, err := cl.Do(rc.Context(), transport.Request{
		Method:   http.MethodPost,
		Path:     ProvisioningPath,
		Body:     o.requestBody(rc),
		Encoding: transport.EncodingJSON,
		Auth:     transport.AuthNone,
		Write:    true,
		Once:     true,
	})
	rec.mu.Lock()
	body := rec.body
	rec.mu.Unlock()
	declareFound(rc, body)
	if err != nil {
		return answer{}, createError(rc, err, rec, body)
	}
	if resp.DryRun {
		// Never reached: a dry run sends nothing and is answered before this. The transport's
		// description of the request must never be read as a created cloud.
		return answer{}, clierr.New(clierr.Internal, "a dry run reached the request that creates a cloud")
	}
	return parseAnswer(rc, resp.Body)
}

// createError maps a failed creating request, from the HTTP status
// and the service's error.code, never from its message.
func createError(rc *runctx.Context, err error, rec *recorder, body []byte) error {
	var e *clierr.Error
	if !errors.As(err, &e) || rc.Context().Err() != nil {
		return err
	}
	if e.Code == clierr.Network || e.Code == clierr.Timeout {
		if !rec.mayHaveSent() {
			e.Message = strings.TrimSuffix(e.Message, ".") + "; nothing was sent, so no cloud was created."
			return e
		}
		e.Message = strings.TrimSuffix(e.Message, ".") + ". A cloud may have been created and lost: the request was sent and no answer came."
		e.Fix = lostFix
		return e
	}
	if e.HTTPStatus >= 500 {
		e.Message = strings.TrimSuffix(e.Message, ".") + ". A cloud may have been created and lost: the service failed after the request reached it."
		e.Fix = lostFix
		return e
	}
	code := serviceCode(body)
	withServer := func(c clierr.Code, msg, fix string) *clierr.Error {
		n := clierr.New(c, msg)
		if text := strings.Join(strings.Fields(e.APIMessage), " "); text != "" {
			if r := []rune(text); len(r) > 300 {
				text = string(r[:300]) + "..."
			}
			n.Message = strings.TrimSuffix(msg, ".") + ": " + text
			if !strings.HasSuffix(n.Message, ".") {
				n.Message += "."
			}
		}
		n.Fix, n.HTTPStatus, n.APIMessage, n.RequestID = fix, e.HTTPStatus, e.APIMessage, e.RequestID
		if c == clierr.RateLimited {
			n.RetryAfter = e.RetryAfter
		}
		return n
	}
	const signUp = "Sign up at cloudinary.com, then save the account's address with cld config -n <name> <address>."
	switch {
	case code == codeIPRateLimit || code == codeGlobalRateLimit || e.Code == clierr.RateLimited:
		who := "from this address"
		if code == codeGlobalRateLimit {
			who = "overall"
		}
		return withServer(clierr.RateLimited, "Cloudinary refused to create a claimable cloud: too many were created "+who+" recently.",
			"Wait and run cld init again, or set CLOUDINARY_URL for an account you have.")
	case code == codeDisabled:
		return withServer(clierr.Forbidden, "Cloudinary is not creating claimable clouds at the moment.", signUp)
	case code == codeGeo:
		return withServer(clierr.Forbidden, "Cloudinary does not create claimable clouds for this location, or for one of the --ip addresses.", signUp)
	case strings.HasPrefix(code, codeDeliveryIPs):
		return withServer(clierr.Usage, "Cloudinary did not accept the delivery addresses.",
			"Pass up to three public IPv4 or IPv6 addresses with --ip (no ranges), or none: the service adds the address the request comes from.")
	case e.HTTPStatus == http.StatusForbidden:
		return withServer(clierr.Forbidden, "Cloudinary refused to create a claimable cloud and gave no reason.", signUp)
	}
	return e
}

// lostFix is the fix of a request that may have created a cloud nobody got.
const lostFix = "Run cld init again: it creates another cloud. A lost one is never claimed and expires."

// serviceCode returns error.code (or a top-level code) of an error answer, or "".
func serviceCode(body []byte) string {
	var doc struct {
		Error json.RawMessage `json:"error"`
		Code  any             `json:"code"`
	}
	if json.Unmarshal(body, &doc) != nil {
		return ""
	}
	var inner struct {
		Code any `json:"code"`
	}
	if json.Unmarshal(doc.Error, &inner) == nil {
		if s, ok := inner.Code.(string); ok && s != "" {
			return s
		}
	}
	if s, ok := doc.Code.(string); ok {
		return s
	}
	return ""
}

// declareFound declares secret every value the answer could carry a secret in, wherever it is
// in the JSON: an api_secret member, and the secret of any cloudinary:// address (the
// api_environment_variable line among them). A body that is not JSON gives none.
func declareFound(rc *runctx.Context, body []byte) {
	var doc any
	if len(body) == 0 || json.Unmarshal(body, &doc) != nil {
		return
	}
	var walk func(key string, v any)
	walk = func(key string, v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, vv := range x {
				walk(k, vv)
			}
		case []any:
			for _, vv := range x {
				walk(key, vv)
			}
		case string:
			if strings.EqualFold(key, "api_secret") {
				rc.DeclareSecret(x)
			}
			declareAddresses(rc, x)
		}
	}
	walk("", doc)
}

// declareAddresses declares the secret of each cloudinary:// address in s, and the address.
func declareAddresses(rc *runctx.Context, s string) {
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == '\n' || r == '\t' || r == '=' || r == '"' || r == '\'' }) {
		if i := strings.Index(strings.ToLower(f), "cloudinary://"); i >= 0 {
			// Only an address with a secret: the scheme alone, as running text names it, is
			// not one, and declaring it would mask every mention.
			addr := f[i:]
			if secret, ok := mask.URLSecret(addr); ok && secret != "" {
				rc.DeclareSecret(addr)
				rc.DeclareSecret(secret)
			}
		}
	}
}

// parseAnswer reads the service's answer leniently: the credentials at the top level (as the
// service sends them) or in product_environments[0] (as its documentation shows them), the top
// level first; members cld does not know are ignored; guidance is kept as it is. No credentials
// in the answer is API: a cloud may have been created, and cannot be used.
func parseAnswer(rc *runctx.Context, body []byte) (answer, error) {
	var top map[string]json.RawMessage
	if json.Unmarshal(body, &top) != nil || top == nil {
		e := transport.NotJSON(http.StatusOK)
		e.Message = "The service's answer to the request that creates a cloud is not a JSON object; a cloud may have been created and lost."
		e.Fix = "Run cld init again: it creates another cloud."
		return answer{}, e
	}
	var env map[string]json.RawMessage
	var envs []map[string]json.RawMessage
	if json.Unmarshal(top["product_environments"], &envs) == nil && len(envs) > 0 {
		env = envs[0]
	}
	str := func(key string) string {
		for _, m := range []map[string]json.RawMessage{top, env} {
			var s string
			if m != nil && json.Unmarshal(m[key], &s) == nil && s != "" {
				return s
			}
		}
		return ""
	}
	a := answer{
		CloudName: str("cloud_name"), APIKey: str("api_key"), APISecret: str("api_secret"),
		AccountID: str("account_id"), ClaimURL: str("claim_url"), ExpiresAt: str("expires_at"),
		Guidance: guidance(top, env),
	}
	rc.DeclareSecret(a.APISecret)
	rc.DeclareSecret(base64.StdEncoding.EncodeToString([]byte(a.APIKey + ":" + a.APISecret)))
	if line := str("api_environment_variable"); line != "" {
		declareAddresses(rc, line)
	}
	for _, m := range []map[string]json.RawMessage{top, env} {
		var ips []string
		if m != nil && json.Unmarshal(m["delivery_ips"], &ips) == nil && len(ips) > 0 {
			a.DeliveryIPs = ips
			break
		}
	}
	var missing []string
	for _, f := range []struct{ name, v string }{{"cloud_name", a.CloudName}, {"api_key", a.APIKey}, {"api_secret", a.APISecret}} {
		if f.v == "" {
			missing = append(missing, f.name)
		}
	}
	if len(missing) > 0 {
		e := clierr.New(clierr.API, "The service's answer has no "+strings.Join(missing, " or ")+"; a cloud may have been created, and cannot be used.")
		e.Fix = "Run cld init again: it creates another cloud."
		return answer{}, e
	}
	if bad := a.malformed(); bad != "" {
		// The value is not echoed: it may be built to look like something else.
		e := clierr.New(clierr.API, "The service's answer has "+article(bad)+" "+bad+" cld cannot use; nothing was saved, and a cloud may have been created and lost.")
		e.Fix = "Run cld init again: it creates another cloud."
		return answer{}, e
	}
	if dropped := a.dropOptional(); len(dropped) > 0 {
		a.warnings = append(a.warnings, "The service's answer had values that could not be used for "+strings.Join(dropped, ", ")+
			"; they were left out, and the cloud was saved without them.")
	}
	if a.ClaimURL != "" {
		u, _ := url.Parse(a.ClaimURL)
		if host := strings.ToLower(u.Hostname()); host != "cloudinary.com" && !strings.HasSuffix(host, ".cloudinary.com") {
			a.warnings = append(a.warnings, "The claim link points to "+host+", not cloudinary.com; check it before giving it to a person.")
		}
	}
	return a, nil
}

// guidance is the answer's guidance, top level first, then product_environments[0]: a
// non-empty string as sent, or any other JSON value but null unchanged (decoded, numbers kept
// as written); nil when neither has one. A value of another type is kept rather than dropped:
// the result shows the service's guidance unchanged.
func guidance(maps ...map[string]json.RawMessage) any {
	for _, m := range maps {
		raw, ok := m["guidance"]
		if !ok {
			continue
		}
		var s string
		if json.Unmarshal(raw, &s) == nil {
			if s != "" {
				return s
			}
			continue
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		var v any
		if dec.Decode(&v) == nil && v != nil {
			return v
		}
	}
	return nil
}

// Patterns of the values cld joins into an address or a file.
var (
	apiKeyRE    = regexp.MustCompile(`^[0-9]{1,32}$`)
	apiSecretRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	cloudNameRE = regexp.MustCompile(`^[a-z0-9_-]{1,128}$`)
)

// malformed names the first required value of the answer that is not what the service sends,
// or "": an api_key of digits (at most 32), an api_secret of letters, digits, '_' and '-' (at
// most 128), a cloud_name of lower-case letters, digits, '_' and '-' (at most 128), and a claim
// link that is an https:// URL with a host. Nothing outside these is ever joined into an
// address, a configuration or a file.
func (a answer) malformed() string {
	switch {
	case !apiKeyRE.MatchString(a.APIKey):
		return "api_key"
	case !apiSecretRE.MatchString(a.APISecret):
		return "api_secret"
	case !cloudNameRE.MatchString(a.CloudName):
		return "cloud_name"
	}
	if a.ClaimURL != "" {
		u, err := url.Parse(a.ClaimURL)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
			strings.ContainsAny(a.ClaimURL, " \t\r\n") {
			return "claim_url"
		}
	}
	return ""
}

// dropOptional leaves out the optional values that are not what the service sends, and
// returns their names: an expires_at that is not RFC 3339, delivery_ips entries that are not IP
// addresses, an account_id that is not printable ASCII without ?&#/@: . (The answer's email is
// not used.) The cloud is still saved, and still marked claimable.
func (a *answer) dropOptional() []string {
	var dropped []string
	if a.ExpiresAt != "" {
		if _, err := time.Parse(time.RFC3339, a.ExpiresAt); err != nil {
			a.ExpiresAt = ""
			dropped = append(dropped, "expires_at")
		}
	}
	var ips []string
	for _, ip := range a.DeliveryIPs {
		if net.ParseIP(ip) != nil {
			ips = append(ips, ip)
		}
	}
	if len(ips) != len(a.DeliveryIPs) {
		dropped = append(dropped, "delivery_ips")
	}
	a.DeliveryIPs = ips
	for _, r := range a.AccountID {
		if r < 0x21 || r > 0x7e || strings.ContainsRune("?&#/@:", r) {
			a.AccountID = ""
			dropped = append(dropped, "account_id")
			break
		}
	}
	return dropped
}

// article is "an" before a field name that starts with a vowel, else "a".
func article(word string) string {
	if word != "" && strings.ContainsRune("aeiou", rune(word[0])) {
		return "an"
	}
	return "a"
}
