package notifications

import (
	"errors"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// TestReadRetry: the one rule for reading again after a failed read, shared by the waiter and
// receive --follow: a rate limit's stated wait (1 second when none or 0), the pauses of
// RetryPause for a 5xx or a dropped connection, and no retry for a refusal.
func TestReadRetry(t *testing.T) {
	t.Parallel()
	limited := func(after *int) error {
		e := clierr.New(clierr.RateLimited, "")
		e.RetryAfter = after
		return e
	}
	seven, zero := 7, 0
	server := clierr.New(clierr.API, "")
	server.HTTPStatus = 503
	notImpl := clierr.New(clierr.API, "")
	notImpl.HTTPStatus = 501
	cases := []struct {
		name    string
		err     error
		attempt int
		pause   time.Duration
		again   bool
	}{
		{"rate limit stated", limited(&seven), 3, 7 * time.Second, true},
		{"rate limit zero", limited(&zero), 0, time.Second, true},
		{"rate limit none", limited(nil), 0, time.Second, true},
		{"503 first", server, 0, time.Second, true},
		{"503 third", server, 2, 4 * time.Second, true},
		{"dropped", clierr.New(clierr.Network, ""), 9, 5 * time.Second, true},
		{"501", notImpl, 0, 0, false},
		{"401", clierr.New(clierr.AuthInvalid, ""), 0, 0, false},
		{"plain", errors.New("x"), 0, 0, false},
	}
	for _, c := range cases {
		pause, again := ReadRetry(c.err, c.attempt)
		if pause != c.pause || again != c.again {
			t.Errorf("%s: %v %v, want %v %v", c.name, pause, again, c.pause, c.again)
		}
	}
	if !IsRateLimit(limited(nil)) || IsRateLimit(server) {
		t.Error("IsRateLimit")
	}
}
