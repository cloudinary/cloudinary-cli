package transport

import (
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// maxRetryAfter caps a stated wait, in seconds, so it fits in a time.Duration; a wait this long
// is never waited out.
const maxRetryAfter = math.MaxInt32

// retryWait returns how many whole seconds a 420 or 429 response asks the client to wait, and
// whether it says at all: Retry-After as seconds or an HTTP date, else X-FeatureRateLimit-Reset
// as an HTTP date. A time in the past is a wait of 0. No limit is assumed when neither says. A
// wait longer than maxRetryAfter, however many digits, is maxRetryAfter.
func retryWait(h http.Header, now time.Time) (int, bool) {
	if v := strings.TrimSpace(h.Get("Retry-After")); v != "" {
		n, err := strconv.Atoi(v)
		switch {
		case err == nil && n >= 0:
			return min(n, maxRetryAfter), true
		case errors.Is(err, strconv.ErrRange) && v[0] != '-':
			return maxRetryAfter, true
		}
		if t, err := http.ParseTime(v); err == nil {
			return untilSeconds(t, now), true
		}
	}
	if v := strings.TrimSpace(h.Get("X-FeatureRateLimit-Reset")); v != "" {
		if t, err := http.ParseTime(v); err == nil {
			return untilSeconds(t, now), true
		}
	}
	return 0, false
}

// untilSeconds is the whole seconds from now to t, rounded up, never negative.
func untilSeconds(t, now time.Time) int {
	d := t.Sub(now)
	if d <= 0 {
		return 0
	}
	s := math.Ceil(d.Seconds())
	if s > maxRetryAfter {
		return maxRetryAfter
	}
	return int(s)
}
