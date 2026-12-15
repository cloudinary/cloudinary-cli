// Package whoami is the `cld whoami` command: it shows which credentials cld would use, where
// they came from, and checks them with one ping unless --no-check is given. The secret is never
// shown, not even masked later: its field is always the literal ****.
package whoami

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// Use is the command's name.
const Use = "whoami"

// Short is the command's one-line summary.
const Short = "Show which credentials cld would use, and check them."

// Long is the text help shown after the summary: the credential order of precedence.
const Long = `Credentials are taken from, in order:
  1. --profile <name> or -C <name>
  2. -c <url>
  3. The default saved configuration (__default__ in the old config file)
  4. CLOUDINARY_URL
  5. CLOUDINARY_CLOUD_NAME with CLOUDINARY_API_KEY and CLOUDINARY_API_SECRET

The old forms -C <name> and -c <url> go before the command: cld -C prod whoami.

For a claimable cloud (made by cld init), claimed is true once a claim is recorded, by
cld init --mark-claimed or by cld init finding the cloud still accepted well past its expiry;
expires_at is then empty. Until then claimed is unknown, since cld cannot ask the service
whether a person has claimed it. For other credentials it is empty. unknown is a string, which
jq reads as true, so test it with == true.`

// Examples returns example command lines for help, as a new slice. Each one runs as written
// and has no shell quoting.
func Examples() []string {
	return []string{"cld whoami", "cld whoami --no-check", "cld whoami --json"}
}

// The object's field names, in declared order. cloud_name is the ID.
const (
	fieldCloudName = "cloud_name"
	fieldAPIKey    = "api_key"
	fieldAPISecret = "api_secret"
	fieldSource    = "source"
	fieldAPIHost   = "api_host"
	fieldStatus    = "status"
	fieldClaimed   = "claimed"
	fieldExpiresAt = "expires_at"
	fieldClaimURL  = "claim_url"
	// The fields of a signed-in configuration only (cld login): an API-key record keeps its
	// shape.
	fieldType            = "type"
	fieldAccountID       = "account_id"
	fieldStore           = "store"
	fieldAccessExpiresAt = "access_expires_at"
)

// TypeOAuth is the type field of a signed-in configuration.
const TypeOAuth = "oauth"

// Fields returns the field names of the object Run returns, in order, as a new slice, so the
// runner can check --fields before the command runs.
func Fields() []string {
	return append(KeyFields(), fieldType, fieldAccountID, fieldStore, fieldAccessExpiresAt)
}

// KeyFields returns the fields of every record, in order: an API-key configuration's record
// has exactly these; a signed-in one's adds type, account_id, store and access_expires_at.
func KeyFields() []string {
	return []string{fieldCloudName, fieldAPIKey, fieldAPISecret, fieldSource, fieldAPIHost, fieldStatus, fieldClaimed, fieldExpiresAt, fieldClaimURL}
}

// ClaimedUnknown is the claimed field of a claimable cloud with no record of a claim: cld
// cannot ask the service whether it was claimed, so it never says false.
const ClaimedUnknown = "unknown"

// Status values.
const (
	StatusOK         = "ok"
	StatusNotChecked = "not checked"
)

// HiddenSecret is what the api_secret field always holds.
const HiddenSecret = "****"

// Options are the command's own flags.
type Options struct {
	// NoCheck is --no-check: show the credentials without calling the service.
	NoCheck bool
}

// BindFlags adds the command's flags to fs, bound to o.
func BindFlags(fs *pflag.FlagSet, o *Options) {
	fs.BoolVar(&o.NoCheck, "no-check", false, "Show the credentials without checking them with the service")
}

// Run resolves the credentials and, unless --no-check, checks them with GET
// /v1_1/<cloud_name>/ping. It returns one object: cloud_name (the ID), api_key, api_secret
// (always ****), source, api_host, status (ok, or not checked), claimed (true for a claimable
// cloud recorded as claimed, unknown for one with no record of a claim, past its expiry too;
// else empty), expires_at (the expiry of a claimable cloud with no claim recorded, else empty)
// and claim_url (an unclaimed cloud's claim link before the expiry, read from the keychain for
// a configuration saved there), with
// the unclaimed-cloud warning. It is a read: it never writes a file or the keychain, and
// stores nothing it learns from the check. No credentials is the
// AUTH_MISSING error from config, with no network call; a 401 is AUTH_INVALID with the
// server's message and a fix pointing to --no-check; a 403 is FORBIDDEN. It only reads: with
// --dry-run and the check on it sends nothing (runctx.ReadOnlyDryRun); with --no-check it sends
// nothing anyway and shows the credentials. It never writes to a stream.
func (o *Options) Run(rc *runctx.Context, _ []string) (output.Result, error) {
	if !o.NoCheck {
		if res, ok := rc.ReadOnlyDryRun(); ok {
			return res, nil
		}
	}
	creds, err := rc.Credentials()
	if err != nil {
		return output.Result{}, err
	}
	status := StatusNotChecked
	if !o.NoCheck {
		cl, err := rc.Client()
		if err != nil {
			return output.Result{}, err
		}
		if service401, err := PingService(rc, cl, creds.CloudName); err != nil {
			// A recorded claim of a cloud the service has since removed: the fix says so.
			return output.Result{}, assets.WithRecordedClaimGoneFix(rc.GOOSName(), err, service401, creds, now(rc))
		}
		status = StatusOK
	}
	var warnings []string
	claimURL := ""
	if creds.Unclaimed() && !creds.Expired(now(rc)) {
		link, err := rc.ClaimURL(creds)
		if err != nil {
			warnings = append(warnings, assets.ClaimReadWarning(err))
		}
		claimURL = link
	}
	fields := []output.Field{
		{Name: fieldCloudName, Value: creds.CloudName},
		{Name: fieldAPIKey, Value: creds.APIKey},
		{Name: fieldAPISecret, Value: HiddenSecret},
		{Name: fieldSource, Value: creds.Source},
		{Name: fieldAPIHost, Value: hostOnly(creds.APIHost)},
		{Name: fieldStatus, Value: status},
		{Name: fieldClaimed, Value: claimed(creds)},
		{Name: fieldExpiresAt, Value: expiresAt(creds)},
		{Name: fieldClaimURL, Value: claimURL},
	}
	signedIn := ""
	if creds.SignIn != "" {
		// A sign-in has no key or secret and is never a claimable cloud: those fields cannot
		// apply, so its record leaves them out (its field set already differs by its own
		// fields), in every output mode alike.
		store, expires := signInState(rc, creds.SignIn)
		fields = []output.Field{
			{Name: fieldCloudName, Value: creds.CloudName},
			{Name: fieldSource, Value: creds.Source},
			{Name: fieldAPIHost, Value: hostOnly(creds.APIHost)},
			{Name: fieldStatus, Value: status},
			{Name: fieldType, Value: TypeOAuth},
			{Name: fieldAccountID, Value: creds.SignIn},
			{Name: fieldStore, Value: store},
			{Name: fieldAccessExpiresAt, Value: expires},
		}
		signedIn = ", signed in to account " + creds.SignIn
		if t, err := time.Parse(time.RFC3339, expires); err == nil && !now(rc).Before(t) && status != StatusOK {
			signedIn += " (its access token has expired; it is refreshed when a command sends a request)"
		}
	}
	res := output.Object(output.NewRecord(fieldCloudName, fields...))
	switch {
	case status == StatusOK && creds.SignIn != "":
		res.Outcome = fmt.Sprintf("Using %s from %s%s; the service accepts the sign-in.", creds.CloudName, creds.Source, signedIn)
	case status == StatusOK:
		res.Outcome = fmt.Sprintf("Using %s from %s; the service accepts these credentials.", creds.CloudName, creds.Source)
	default:
		res.Outcome = fmt.Sprintf("Using %s from %s%s; not checked.", creds.CloudName, creds.Source, signedIn)
	}
	if claimed(creds) == ClaimedUnknown {
		// claimed is unknown for a claimable cloud with no record of a claim: cld cannot ask the
		// service (there is no status call), so the sentence says what is and is not known.
		// How to record a claim is in the warning, which every such cloud gets; not repeated here.
		res.Outcome += " It was created as a claimable cloud; cld cannot tell whether it has been claimed since."
	}
	if creds.SignIn == "" && claimed(creds) == nil {
		// Not a claimable cloud: claimed, expires_at and claim_url cannot apply. --json and the
		// other machine modes keep them, empty, as the contract documents the object; the
		// default view leaves out their empty rows, as a sign-in's record leaves out the rows
		// that cannot apply to it.
		text, _, err := output.Table(output.Object(output.NewRecord(fieldCloudName, fields[:len(KeyFields())-3]...)))
		if err == nil {
			res.Text, res.TextDefaultOnly = text, true
		}
	}
	if w := assets.UnclaimedWarning(rc, creds); w != "" {
		res.Warnings = append(res.Warnings, w)
	}
	res.Warnings = append(res.Warnings, warnings...)
	return res, nil
}

// now is the run's clock.
func now(rc *runctx.Context) time.Time {
	if rc.Now != nil {
		return rc.Now()
	}
	return time.Now()
}

// expiresAt is the expires_at field: a claimable cloud's expiry while no claim is recorded;
// empty once one is (it would read as when the cloud expires), as cld init shows it.
func expiresAt(creds config.Credentials) string {
	if creds.Claimed() {
		return ""
	}
	return creds.ExpiresAt
}

// claimed is the claimed field: true for a claimable cloud recorded as claimed (claimed=true,
// written by cld init --mark-claimed or by cld init's own check after the expiry), ClaimedUnknown
// for one with no record of a claim, nil (empty) for every other cloud. Never false: nothing
// cld can see says a cloud is unclaimed.
func claimed(creds config.Credentials) any {
	switch {
	case creds.Claimed() && creds.Claimable():
		return true
	case creds.Claimable():
		return ClaimedUnknown
	}
	return nil
}

// Ping checks the run's credentials with the service as cld whoami does: GET
// /v1_1/<cloud>/ping with basic auth through the run's client. A 401 keeps the server's
// message and gets a fix naming the cloud and --no-check.
func Ping(rc *runctx.Context, cloud string) error {
	cl, err := rc.Client()
	if err != nil {
		return err
	}
	return PingWith(rc, cl, cloud)
}

// PingService is PingWith through a copy of cl whose sender keeps the answer, and reports
// whether a failure is the service's own 401: HTTP 401 with a body in the service's error shape
// (ServiceErrorShape). A 401 from a gateway ({"message":...}, {"error":"..."}) or a proxy's
// HTML page, any other status and a network failure are not. cld init and cld whoami both
// decide with it whether a cloud no longer works.
func PingService(rc *runctx.Context, cl *transport.Client, cloud string) (service401 bool, err error) {
	keep := &answerKeeper{inner: cl.HTTP}
	c := *cl
	c.HTTP = keep
	if err := PingWith(rc, &c, cloud); err != nil {
		keep.mu.Lock()
		defer keep.mu.Unlock()
		return keep.answered && keep.status == http.StatusUnauthorized && ServiceErrorShape(keep.body), err
	}
	return false, nil
}

// ServiceErrorShape reports whether body is the service's own JSON error: an object whose
// error member is an object with a string message. Other shapes that carry a message
// ({"message":...}, {"error":"..."}) are not the service's.
func ServiceErrorShape(body []byte) bool {
	var doc struct {
		Error *struct {
			Message *string `json:"message"`
		} `json:"error"`
	}
	return json.Unmarshal(body, &doc) == nil && doc.Error != nil && doc.Error.Message != nil
}

// answerKeeper is a sender that keeps the status and body of the last answer, and hands the
// caller the same body.
type answerKeeper struct {
	inner transport.Doer

	mu       sync.Mutex
	answered bool
	status   int
	body     []byte
}

// Do sends req through the inner sender and keeps the answer.
func (k *answerKeeper) Do(req *http.Request) (*http.Response, error) {
	resp, err := k.inner.Do(req)
	if err != nil {
		return nil, err
	}
	data, rerr := io.ReadAll(io.LimitReader(resp.Body, transport.MaxResponseBytes+1))
	_ = resp.Body.Close()
	k.mu.Lock()
	k.answered, k.status, k.body = true, resp.StatusCode, data
	k.mu.Unlock()
	if rerr != nil {
		return nil, rerr
	}
	resp.Body = io.NopCloser(bytes.NewReader(data))
	return resp, nil
}

// PingWith is Ping through the client cl (one whose sender a caller watches).
func PingWith(rc *runctx.Context, cl *transport.Client, cloud string) error {
	seg, err := transport.PathSegment(cloud, false)
	if err != nil {
		return err
	}
	resp, err := cl.Do(rc.Context(), transport.Request{
		Method:     http.MethodGet,
		Path:       "/v1_1/" + seg + "/ping",
		Auth:       transport.AuthBasic,
		Write:      false,
		Idempotent: true,
	})
	var e *clierr.Error
	if errors.As(err, &e) && e.Code == clierr.AuthInvalid && cl.Bearer == nil {
		e.Fix = "Check the API key and secret for " + cloud + ": cld whoami --no-check shows which credentials are in use."
	}
	if err != nil {
		return err
	}
	if resp.DryRun {
		return nil
	}
	var answer struct {
		Status *string `json:"status"`
	}
	if json.Unmarshal(resp.Body, &answer) != nil || answer.Status == nil || *answer.Status != StatusOK {
		e := transport.NotJSON(resp.Status)
		if json.Valid(resp.Body) {
			e.Message = fmt.Sprintf("The service answered HTTP %d, but not with {\"status\": \"ok\"}.", resp.Status)
		}
		return e
	}
	return nil
}

// signInState returns where the tokens of the sign-in for account are and when its access token
// stored last expires, from cld-profiles.json: the keychain is not called and no token is read.
func signInState(rc *runctx.Context, account string) (store, expires string) {
	p, err := config.NewStore(rc.Getenv, rc.HomeDir).ReadProfiles()
	if err != nil {
		return "", ""
	}
	si, _ := p.SignIn(account)
	return si.Store, si.ExpiresAt
}

// hostOnly returns the API host without any user information, query or fragment, also when
// it has no scheme ("user:pass@host").
func hostOnly(host string) string {
	return transport.DisplayHost(host)
}
