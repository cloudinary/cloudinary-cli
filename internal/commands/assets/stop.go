package assets

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// NotAttemptedMessage is the message of an item a stopped batch run never sent.
const NotAttemptedMessage = "Not attempted."

// Stop reports whether err, from one request of a batch run (rm, tag, mv --folder, upload),
// stops the whole run, and returns the error the run then fails with (Result.Stop): a rate
// limit (RATE_LIMITED), credentials that are missing, rejected or not allowed (AUTH_MISSING,
// AUTH_INVALID, FORBIDDEN), and any code in also. The error is a copy of err's; a rate limit's
// fix also says that running the same command again continues, and rejected credentials' fix
// names cld whoami. Any other error fails only the
// items of its request, and the run goes on. A cancellation is not a stop of this kind: check
// Interrupted first.
func Stop(err error, also ...clierr.Code) (*clierr.Error, bool) {
	var e *clierr.Error
	if err == nil || !errors.As(err, &e) || e == nil {
		return nil, false
	}
	switch e.Code {
	case clierr.RateLimited, clierr.AuthMissing, clierr.AuthInvalid, clierr.Forbidden:
	default:
		if !slices.Contains(also, e.Code) {
			return nil, false
		}
	}
	out := *e
	if e.Code == clierr.AuthInvalid && !strings.Contains(e.Fix, "cld whoami") {
		out.Fix = AuthInvalidFix
	}
	if e.Code == clierr.RateLimited {
		fix := strings.TrimSpace(e.Fix)
		if fix == "" {
			info, _ := clierr.Lookup(clierr.RateLimited)
			fix = info.Fix
		}
		out.Fix = clierr.Sentence(fix) + " " + ContinueNote
	}
	return &out, true
}

// AuthInvalidFix is the fix of a batch run stopped by rejected credentials: cld whoami.
const AuthInvalidFix = "Check the credentials in use with: cld whoami"

// ContinueNote ends the fix of a batch run that was stopped or interrupted.
const ContinueNote = "Running the same command again continues where this run stopped; items already done are safe to repeat."

// Interrupted reports whether a batch run was cancelled (Ctrl-C): ctx is done, or err wraps
// context.Canceled or is CANCELLED.
func Interrupted(ctx context.Context, err error) bool {
	if (ctx != nil && ctx.Err() != nil) || errors.Is(err, context.Canceled) {
		return true
	}
	var e *clierr.Error
	return errors.As(err, &e) && e.Code == clierr.Cancelled
}

// Cancelled ends a batch run that was interrupted: it reports event with how many items were
// done out of total, then returns the CANCELLED error (exit 130) the run ends with, whose
// message says how far it got. The items done are not returned: re-running the same command
// is safe, as each command reports an item already in the wanted state as a success.
func Cancelled(rc *runctx.Context, event string, done, total int) error {
	rc.Progress(event, output.Field{Name: "done", Value: done}, output.Field{Name: "total", Value: total})
	e := clierr.New(clierr.Cancelled, fmt.Sprintf("Interrupted after %d of %d.", done, total))
	e.Fix = ContinueNote
	return e
}

// RepeatedCursor is the error that stops following pages when the service answers a page with
// the cursor that asked for it, which would never end (the same as `cld api`).
func RepeatedCursor() *clierr.Error {
	e := clierr.New(clierr.API, "The same page was returned twice.")
	e.Fix = "Run the command with --json to fetch one page. " + clierr.ReportFix
	return e
}

// NotAttempted returns one failed outcome per id, with code and NotAttemptedMessage, each with
// the extra fields fields(id) (nil for none), so re-running with the failed IDs continues where
// a stopped run left off.
func NotAttempted(ids []string, code clierr.Code, fields func(id string) []output.Field) []output.ItemOutcome {
	out := make([]output.ItemOutcome, len(ids))
	for i, id := range ids {
		out[i] = output.ItemOutcome{ID: id, Error: &output.ItemError{Code: string(code), Message: NotAttemptedMessage, NotAttempted: true}}
		if fields != nil {
			out[i].Fields = fields(id)
		}
	}
	return out
}

// Plural is "1 <one>" or "<n> <many>".
func Plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}
