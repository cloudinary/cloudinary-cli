package clierr

import (
	"net/http"
	"regexp"
	"strings"
)

// RequestIDHeader is the response header in which the service names the request it answered.
const RequestIDHeader = "X-Request-Id"

// requestIDForm is the only form of request ID cld shows: 1 to 128 characters of
// [A-Za-z0-9._:-]. The value comes from the network and is printed to a terminal and into
// JSON, so anything else (control characters, escape sequences, spaces) is dropped, not shown.
var requestIDForm = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

// RequestID returns s when it is a request ID cld shows (1 to 128 characters of
// [A-Za-z0-9._:-]), and "" otherwise. It never trims or repairs a value: one that does not
// match exactly is dropped.
func RequestID(s string) string {
	if requestIDForm.MatchString(s) {
		return s
	}
	return ""
}

// RequestIDFrom returns the request ID in h's X-Request-Id header (the name in any case), or ""
// when there is none or its value is not in the accepted form (see RequestID). With the header
// repeated, only the first value is read.
func RequestIDFrom(h http.Header) string {
	if v, ok := h[RequestIDHeader]; ok {
		return first(v)
	}
	for k, v := range h { // a header map built by hand may hold the name in another case
		if strings.EqualFold(k, RequestIDHeader) {
			return first(v)
		}
	}
	return ""
}

// first is the first of a header's values, in the accepted form, or "".
func first(v []string) string {
	if len(v) == 0 {
		return ""
	}
	return RequestID(v[0])
}
