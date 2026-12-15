package clierr

import (
	"fmt"
)

// Fixes FromHTTP uses where the registry's generic fix does not fit.
const (
	conflictFix = "Check the current state, then change or remove what is in the way."
	api4xxFix   = "Read the server message and correct the request."
	api5xxFix   = "Retry in a moment; the server failed."
	// apiTransientFix is the fix of a 4xx a retry may clear: 408, 423, 425 and 499.
	apiTransientFix = "Retry in a moment; this failure is usually temporary."
	retryNowFix     = "Run the same command again."
	retryWaitFix    = "Wait %d %s, then run the same command."
)

// FromHTTP builds the error for an HTTP API response with an error status,
// following the mapping table in the spec. It keeps the raw status
// and the server's own message unchanged.
//
// A status outside 400..599 is a caller bug or an odd proxy; it maps to API
// rather than panicking. RetryAfter is kept, as a copy, only for RATE_LIMITED,
// and a negative value counts as absent. Message and Fix are never empty;
// callers may overwrite Message with something more specific.
func FromHTTP(status int, apiMessage string, retryAfter *int) *Error {
	code := codeForStatus(status)
	e := &Error{
		Code:       code,
		Message:    httpMessage(code, status),
		Fix:        httpFix(code, status, retryAfter),
		HTTPStatus: status,
		APIMessage: apiMessage,
	}
	if code == RateLimited && retryAfter != nil && *retryAfter >= 0 {
		v := *retryAfter
		e.RetryAfter = &v
	}
	return e
}

// codeForStatus maps an HTTP status to a code per the spec's mapping table.
func codeForStatus(status int) Code {
	switch status {
	case 401:
		return AuthInvalid
	case 403:
		return Forbidden
	case 404:
		return NotFound
	case 409:
		return Conflict
	case 420, 429:
		return RateLimited
	default:
		return API
	}
}

// httpMessage returns the default message for code and status.
func httpMessage(code Code, status int) string {
	if code == API {
		switch {
		case status >= 400 && status <= 499:
			return fmt.Sprintf("The API rejected the request (HTTP %d).", status)
		case status >= 500 && status <= 599:
			return fmt.Sprintf("The API failed (HTTP %d).", status)
		default:
			return fmt.Sprintf("Unexpected HTTP status %d.", status)
		}
	}
	info, _ := Lookup(code)
	return Sentence(info.Meaning)
}

// httpFix returns the default fix for code and status.
func httpFix(code Code, status int, retryAfter *int) string {
	switch code {
	case Conflict:
		return conflictFix
	case RateLimited:
		if retryAfter != nil && *retryAfter >= 0 {
			n := *retryAfter
			switch n {
			case 0:
				return retryNowFix
			case 1:
				return fmt.Sprintf(retryWaitFix, n, "second")
			default:
				return fmt.Sprintf(retryWaitFix, n, "seconds")
			}
		}
	case API:
		switch {
		case status >= 500 && status <= 599:
			return api5xxFix
		case status == 408 || status == 423 || status == 425 || status == 499:
			return apiTransientFix
		}
		return api4xxFix
	}
	info, _ := Lookup(code)
	return Sentence(info.Fix)
}
