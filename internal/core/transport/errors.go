package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// Fixes for the errors the transport detects itself.
const (
	networkFix = "Check the network connection and any HTTPS_PROXY setting, then run the same command."
	// AuthInvalidFix is the fix for a 401 from the API. There is no sign-in to repeat.
	AuthInvalidFix = "Check which credentials are in use: cld whoami --no-check. Then correct the API key and secret."
	// ForbiddenFix is the fix for a 403 from the API.
	ForbiddenFix = "These credentials are valid but not allowed to do this. Check the key's permissions, or use other credentials (cld whoami shows which are in use)."
	// ForbiddenPlanFix is the fix for a 403 whose message says the account lacks the feature
	// (planFeature). The key's permissions stay the other possibility.
	ForbiddenPlanFix = "The account's plan may not include this feature, or it is not turned on. Check the plan and add-ons in the Cloudinary Console or ask an account administrator; if the feature is on, check this key's permissions (cld whoami shows which credentials are in use)."
	timeoutFix       = "Run the same command again, or allow longer with --timeout <seconds>."
)

// errorFromResponse builds the error for a non-2xx response through clierr.FromHTTP, with the
// server's own message when the body is JSON that carries one. A body that is not JSON (an HTML
// page from a proxy) is never read as data: the error keeps the generic message and no server
// message.
//
// The server's message is also appended to the error's own message ("The API rejected the
// request (HTTP 400): Invalid parameter.") so text mode, which shows only the message, tells
// people and agents what the server said. It is flattened to one line and cut at
// maxMessageInText characters there; APIMessage keeps it whole.
//
// AUTH_INVALID and FORBIDDEN get AuthInvalidFix and ForbiddenFix in place of the registry's
// generic fix, which tells people to sign in again: cld has no sign-in. A 403 whose message says
// the plan lacks the feature gets ForbiddenPlanFix instead.
//
// The request ID in header's X-Request-Id, when it is in the accepted form, is kept as the
// error's RequestID; header is the response's (nil: none).
func (c *Client) errorFromResponse(status int, header http.Header, body []byte, retryAfter *int) *clierr.Error {
	var mask func(string) string
	if c != nil {
		mask = c.Mask
	}
	return errorFromResponseMasked(status, header, body, retryAfter, mask)
}

// errorFromResponseMasked is errorFromResponse with mask (nil: none) applied to the server's
// message before it is shortened for the error's text.
func errorFromResponseMasked(status int, header http.Header, body []byte, retryAfter *int, mask func(string) string) *clierr.Error {
	msg := serverMessage(body)
	e := clierr.FromHTTP(status, msg, retryAfter)
	e.RequestID = clierr.RequestIDFrom(header)
	switch e.Code {
	case clierr.AuthInvalid:
		e.Fix = AuthInvalidFix
	case clierr.Forbidden:
		e.Fix = ForbiddenFix
		if planFeature(msg) {
			e.Fix = ForbiddenPlanFix
		}
	}
	shown := msg
	if mask != nil {
		shown = mask(shown)
	}
	if text := oneLine(shown); text != "" {
		e.Message = clierr.Sentence(strings.TrimSuffix(e.Message, ".") + ": " + text)
	}
	return e
}

// planFeature reports whether msg, the service's message on a 403, says the account lacks the
// feature rather than that the credentials lack a permission. A message that says a key, a token
// or a role lacks something ("for this API key", "for the role", "the role assigned", "token is
// not authorized", "insufficient permission") is a permission and never matched; a mere mention
// of the words is not ("Token-based authentication is not enabled for this account", "the
// Permissions feature is not included in your plan"). Otherwise it matches only the wordings the
// service is known to use (from the vendored API descriptions: "People Search is not enabled for
// this customer", "Folder decoupling is not enabled for the product environment", "Account does
// not have an active subscription for image generation", a feature "on your plan") and a few
// close constructions ("subscription plan does not include", "not enabled on your current
// plan", "not enabled for cloud <name>"). None of the constructions is confirmed service text.
func planFeature(msg string) bool {
	m := strings.ToLower(msg)
	if credentialLacks.MatchString(m) {
		return false
	}
	if notEnabledFor.MatchString(m) || notEnabledOnPlan.MatchString(m) ||
		strings.Contains(m, "does not have an active subscription") || strings.Contains(m, "subscription plan does not include") {
		return true
	}
	if !strings.Contains(m, "feature") {
		return false
	}
	if planWord.MatchString(m) {
		return true
	}
	for _, w := range []string{"not available", "not included", "not enabled", "not part of"} {
		if strings.Contains(m, w) {
			return true
		}
	}
	return false
}

// credentialLacks matches a message that says the key, token or role lacks something.
var credentialLacks = regexp.MustCompile(`(for|with|to) (this|the|your)( customer's)? (api )?key\b|\bapi key (is|does|has)\b|` +
	`(for|to) (this|the|your) role\b|\brole assigned\b|\btokens? (is|are) (not authorized|unauthorized|not allowed)\b|` +
	`insufficient permissions?\b|\bpermission denied\b`)

// notEnabledFor matches "not enabled for this customer" and the like: the account, not a key.
var notEnabledFor = regexp.MustCompile(`not enabled for ((this|the|your) )?(customer|account|product environment|cloud)\b`)

// notEnabledOnPlan matches "not enabled on your current plan".
var notEnabledOnPlan = regexp.MustCompile(`not enabled on (your|the) (current )?plan\b`)

// planWord matches "plan" as a word ("explanation" does not).
var planWord = regexp.MustCompile(`\bplans?\b`)

// notJSONFix is the fix for a successful response whose body is not JSON.
const notJSONFix = "Check for a proxy or sign-in page between you and the API, then run the same command."

// CheckJSON returns an API error when body, the body of a successful response with this
// status, is not empty and is not valid JSON (a proxy's sign-in page answered 200). An empty
// body (a 204) is nil. The body is never parsed as data or re-encoded.
func CheckJSON(status int, body []byte) error {
	if len(bytes.TrimSpace(body)) == 0 || json.Valid(body) {
		return nil
	}
	return NotJSON(status)
}

// NotJSON is the API error for a successful response that is not the JSON the command needs.
func NotJSON(status int) *clierr.Error {
	e := clierr.New(clierr.API, fmt.Sprintf("The service answered HTTP %d with something that is not JSON.", status))
	e.Fix = notJSONFix
	return e
}

// maxMessageInText is the longest server message appended to an error's message, in runes.
const maxMessageInText = 300

// oneLine returns s with runs of white space as single spaces, trimmed, and cut to
// maxMessageInText runes with "..." when longer.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > maxMessageInText {
		s = string(r[:maxMessageInText]) + "..."
	}
	return s
}

// serverMessage returns the message in a JSON error body: error.message, else error when it is a
// string, else message. It returns "" for any other body.
func serverMessage(body []byte) string {
	var doc map[string]json.RawMessage
	if json.Unmarshal(body, &doc) != nil {
		return ""
	}
	if raw, ok := doc["error"]; ok {
		var obj struct {
			Message *string `json:"message"`
		}
		if json.Unmarshal(raw, &obj) == nil && obj.Message != nil {
			return *obj.Message
		}
		var s string
		if json.Unmarshal(raw, &s) == nil && s != "" {
			return s
		}
	}
	if raw, ok := doc["message"]; ok {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s
		}
	}
	return ""
}

// transportError maps a failure to send or read: the caller's context ending is returned
// wrapped (the runner reports CANCELLED); this request's own deadline, or a network timeout, is
// TIMEOUT; anything else (DNS, refused, TLS, proxy) is NETWORK. The decision is made from the
// contexts and the error's type, never from its text.
func (c *Client) transportError(parent, attempt context.Context, err error, timeout time.Duration) error {
	return transportErrorFor(c.host(), parent, attempt, err, timeout)
}

// transportErrorFor is transportError for a request to host (named in the NETWORK message).
func transportErrorFor(host string, parent, attempt context.Context, err error, timeout time.Duration) error {
	if perr := parent.Err(); perr != nil {
		return cancelled(parent, err)
	}
	var ne net.Error
	if errors.Is(attempt.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) ||
		(errors.As(err, &ne) && ne.Timeout()) {
		msg := "The request did not finish in time."
		if timeout > 0 {
			msg = fmt.Sprintf("The request did not finish within %s.", seconds(timeout))
		}
		e := clierr.New(clierr.Timeout, msg)
		e.Fix = timeoutFix
		return e
	}
	e := clierr.New(clierr.Network, "Could not reach "+host+".")
	e.Fix = networkFix
	return e
}

// cancelled wraps the context's error so the runner sees the cancellation.
func cancelled(ctx context.Context, cause error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("request stopped: %w", err)
	}
	return cause
}

// seconds writes d as a whole number of seconds ("1 second", "60 seconds"), or as given when
// shorter than one.
func seconds(d time.Duration) string {
	n := int(d / time.Second)
	switch {
	case d < time.Second:
		return d.String()
	case n == 1:
		return "1 second"
	}
	return fmt.Sprintf("%d seconds", n)
}
