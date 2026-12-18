package notifications

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// Fixes of the refusals of the notification service.
const (
	authInvalidFix = "The notification service refused these credentials%s. It accepts an API key of the whole product " +
		"environment, or a sign-in that names a user; a key tied to one user is refused. cld whoami shows which credentials are in use."
	forbiddenFix = "The notification service refused access%s. The credentials need read access to triggers; a token with no " +
		"user, or a cloud in a region this host does not serve, cannot read notifications. Use an API key of the product environment."
	unavailableFix   = "The notification service is unavailable for now. Run the same command again in a moment."
	reportFix        = "The request was refused unexpectedly. " + clierr.ReportFix
	addressFix       = "Give exactly one of --batch-id and --channel; a batch ID uses 1 to 128 characters from " + BatchIDRule + "."
	badRequestFix    = "Correct the request as the service's message says, then run it again."
	rateLimitedFix   = "Wait %d seconds, then read again."
	rateLimitedNoFix = "Wait a moment, then read again."
	// signatureFix is the fix of a message that failed its signature check.
	signatureFix = "Check which API key signs notifications for this product environment, or read the message with --no-verify to inspect it."
)

// paramFixes are the fixes of a 400 whose body names a parameter out of range: the service
// answers those with a bare JSON string, not its error envelope.
var paramFixes = map[string]string{
	"visibility_timeout": fmt.Sprintf("Give --visibility from 1 to %d seconds.", MaxVisibility),
	"wait_seconds":       fmt.Sprintf("Give --wait-seconds from 0 to %d.", MaxWaitSeconds),
	"max_messages":       fmt.Sprintf("Give --max from 1 to %d.", MaxMessages),
}

// refusal keeps the final refusal of one request (transport.Request.OnRefusal).
type refusal struct {
	status int
	header http.Header
	body   []byte
}

func (r *refusal) keep(status int, header http.Header, body []byte) {
	r.status, r.header, r.body = status, header, body
}

// error returns the error for a request that failed with err: when the service answered, the
// refusal mapped to a code and a fix, keeping the rate-limit
// wait err carries; otherwise err itself (a transport failure, a cancellation, USAGE).
func (r *refusal) error(err error) error {
	if r.status == 0 {
		return err
	}
	var retryAfter *int
	var te *clierr.Error
	if errors.As(err, &te) && te.Code == clierr.RateLimited {
		retryAfter = te.RetryAfter
	}
	return refusalError(r.status, r.header, r.body, retryAfter)
}

// serviceError is the service's error envelope:
// {"error":{"category","code","message","details":{"reason"},"request_id"}}.
type serviceError struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Details struct {
			Reason string `json:"reason"`
		} `json:"details"`
		RequestID string `json:"request_id"`
	} `json:"error"`
}

// refusalError maps one refusal of the notification service, keeping the request ID the
// service gave it (the envelope's request_id, else the X-Request-Id header).
func refusalError(status int, header http.Header, body []byte, retryAfter *int) *clierr.Error {
	var env serviceError
	var bare string
	if json.Unmarshal(body, &env) != nil {
		env = serviceError{}
		if json.Unmarshal(body, &bare) != nil {
			bare = ""
		}
	}
	msg := env.Error.Message
	if msg == "" {
		msg = bare
	}
	reason := env.Error.Details.Reason
	if reason == "" && header != nil {
		reason = header.Get("X-Cld-Error")
	}
	if reason == "" {
		reason = msg
	}
	e := clierr.FromHTTP(status, msg, retryAfter)
	// The envelope's request_id is the service's own, as its reason is preferred to the header;
	// X-Request-Id is used when the body names none. Either must be in the accepted form.
	e.RequestID = clierr.RequestID(env.Error.RequestID)
	if e.RequestID == "" {
		e.RequestID = clierr.RequestIDFrom(header)
	}
	shown := oneLine(msg)
	switch {
	case status == http.StatusUnauthorized:
		e.Message = "The notification service refused these credentials."
		e.Fix = fmt.Sprintf(authInvalidFix, inParens(reason))
	case status == http.StatusForbidden:
		e.Message = "The notification service refused access."
		e.Fix = fmt.Sprintf(forbiddenFix, inParens(reason))
	case status == 420 || status == http.StatusTooManyRequests:
		e.Message = "The notification service limited the rate of requests."
		if e.RetryAfter != nil {
			e.Fix = fmt.Sprintf(rateLimitedFix, *e.RetryAfter)
		} else {
			e.Fix = rateLimitedNoFix
		}
	case status == http.StatusNotImplemented:
		e.Message = fmt.Sprintf("The notification service does not offer this (HTTP %d).", status)
		e.Fix = reportFix
	case status >= 500:
		e.Message = fmt.Sprintf("The notification service failed (HTTP %d).", status)
		e.Fix = unavailableFix
	default:
		e.Message = fmt.Sprintf("The notification service refused the request (HTTP %d).", status)
		e.Fix = badRequestFix
		switch env.Error.Code {
		case "NT_00001":
			e.Fix = addressFix
		case "NT_00003", "NT_00004", "NT_00005":
			e.Fix = reportFix
		}
		if param, _, ok := strings.Cut(bare, ":"); ok {
			if fix, known := paramFixes[strings.TrimSpace(param)]; known {
				e.Fix = fix
			}
		}
	}
	if shown != "" {
		e.Message = strings.TrimSuffix(e.Message, ".") + ": " + clierr.Sentence(shown)
	}
	return e
}

// inParens is " (reason)", or "" for no reason.
func inParens(reason string) string {
	if r := oneLine(reason); r != "" {
		return " (" + r + ")"
	}
	return ""
}

// maxShown is the most of a service message shown in an error's text, in runes.
const maxShown = 300

// oneLine flattens s to one line, cut at maxShown runes.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > maxShown {
		s = string(r[:maxShown]) + "..."
	}
	return s
}

// Retryable reports whether a read that failed with err may be sent again within a time limit:
// a 5xx other than 501, a network failure, or a request that ran out of its own time. A refusal,
// a rate limit (waited separately), a body that is not the answer, a cancellation are not.
func Retryable(err error) bool {
	var e *clierr.Error
	if !errors.As(err, &e) {
		return false
	}
	switch e.Code {
	case clierr.Network, clierr.Timeout:
		return true
	case clierr.API:
		return e.HTTPStatus >= 500 && e.HTTPStatus != http.StatusNotImplemented
	}
	return false
}

// SignatureError is the item error of a message that failed its signature check: API, since the
// service's answer could not be trusted (no code is added).
func SignatureError() *clierr.Error {
	e := clierr.New(clierr.API, "A notification did not match its signature, so it was not used or acknowledged.")
	e.Fix = signatureFix
	return e
}

// ReadRetry says how long to pause before reading again after a read failed with err, and
// whether to read again at all: a rate limit's stated wait (1 second when it states none or 0),
// or RetryPause(attempt) for a 5xx or a dropped connection. The waiter and receive --follow
// both use it; each caller still checks the pause fits in its time left.
func ReadRetry(err error, attempt int) (time.Duration, bool) {
	if IsRateLimit(err) {
		var e *clierr.Error
		errors.As(err, &e)
		if e.RetryAfter != nil && *e.RetryAfter > 0 {
			return time.Duration(*e.RetryAfter) * time.Second, true
		}
		return time.Second, true
	}
	if Retryable(err) {
		return RetryPause(attempt), true
	}
	return 0, false
}

// IsRateLimit reports whether err is RATE_LIMITED.
func IsRateLimit(err error) bool {
	var e *clierr.Error
	return errors.As(err, &e) && e.Code == clierr.RateLimited
}
