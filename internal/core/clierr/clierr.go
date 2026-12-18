// Package clierr defines the typed error every cld command returns on failure
// and the closed registry of error codes, each with its fixed exit code,
// meaning and generic fix.
//
// The registry is the only place exit codes are defined. It mirrors the
// "Error codes" table of the CLI's contract row for row (a copy is in
// testdata/contracts/error-codes.md).
package clierr

import (
	"fmt"
	"strings"
)

// Code is a stable error code from the closed list in the spec's Error codes table.
type Code string

// The closed list of error codes, in the spec table's order.
const (
	// Internal is a bug in the CLI.
	Internal Code = "INTERNAL"
	// Usage is bad or missing arguments, an unknown command, or input needed while prompting is
	// off.
	Usage Code = "USAGE"
	// AuthMissing means no credentials were found.
	AuthMissing Code = "AUTH_MISSING"
	// AuthInvalid means the credentials were rejected.
	AuthInvalid Code = "AUTH_INVALID"
	// Forbidden means the credentials are valid but not allowed to do this.
	Forbidden Code = "FORBIDDEN"
	// NotFound means the named thing does not exist.
	NotFound Code = "NOT_FOUND"
	// Conflict means the thing already exists or is in the wrong state.
	Conflict Code = "CONFLICT"
	// API means the API rejected the request or failed.
	API Code = "API"
	// Network means the API could not be reached.
	Network Code = "NETWORK"
	// RateLimited means the rate limit was hit.
	RateLimited Code = "RATE_LIMITED"
	// Timeout means the operation did not finish in time.
	Timeout Code = "TIMEOUT"
	// IO means a local file could not be read or written.
	IO Code = "IO"
	// Partial means a batch finished with some items failed.
	Partial Code = "PARTIAL"
	// Cancelled means the run was interrupted by the user.
	Cancelled Code = "CANCELLED"
)

// Info is one row of the registry: a code, its fixed exit code, what it means
// and the generic fix shown when a failure gives no more specific one.
type Info struct {
	Code     Code
	ExitCode int
	Meaning  string
	Fix      string // the generic fix
}

// registry is the fixed code table, in the spec table's order. It is never
// handed out directly; All returns a copy.
var registry = [...]Info{
	{Internal, 1, "A bug in the CLI", "Report it at " + IssuesURL + " with the command that was run"},
	{Usage, 2, "Bad or missing arguments, unknown command, input needed but prompting is off", "Shown per case; names the flag or the closest command"},
	{AuthMissing, 3, "No credentials found", "Sign in or set credentials"},
	{AuthInvalid, 3, "Credentials rejected", "Sign in again or check the credentials"},
	{Forbidden, 3, "Credentials valid but not allowed to do this", "Use credentials with access, or ask an admin"},
	{NotFound, 4, "The named thing does not exist", "Check the name; list what exists"},
	{Conflict, 5, "The thing already exists or is in the wrong state", "Shown per case"},
	{API, 6, "The API rejected the request or failed", "Read the server message; retry on a server failure"},
	{Network, 7, "The API could not be reached", "Check the connection and proxy settings"},
	{RateLimited, 8, "The rate limit was hit", "Wait until the time given, then run the same command"},
	{Timeout, 9, "The operation did not finish in time", "Retry, or raise the timeout"},
	{IO, 10, "A local file could not be read or written", "Check the path and permissions"},
	{Partial, 11, "A batch finished with some items failed", "Retry only the failed items listed"},
	{Cancelled, 130, "Interrupted by the user", "Run the command again"},
}

// Error is the typed error every command returns on failure. Code is always
// one of the registry's codes; Message and Fix are never empty when built
// with New.
type Error struct {
	Code       Code
	Message    string
	Fix        string
	HTTPStatus int    // 0 = not an API error
	APIMessage string // the server's own message, unchanged
	RetryAfter *int   // seconds; RATE_LIMITED only; nil = absent (0 is a valid value)
	// RequestID is the service's ID for the request that failed, in the form RequestID accepts;
	// "" = none. Shown so a failure can be reported to Cloudinary support.
	RequestID string
}

// Error returns the human-readable message.
func (e *Error) Error() string { return e.Message }

// IssuesURL is where bugs in cld are reported.
const IssuesURL = "https://github.com/cloudinary/cloudinary-cli/issues"

// reportClause is how every fix asks for a bug report.
const reportClause = "report it at " + IssuesURL + " with the command that was run."

// ReportFix is the fix that asks for a bug report: INTERNAL's generic fix as a sentence.
const ReportFix = "Report it at " + IssuesURL + " with the command that was run."

// RetryThenReport is a fix that asks to try first, then for a bug report if that keeps
// failing: "<first>. If it keeps failing, report it at <IssuesURL> with the command that was run."
func RetryThenReport(first string) string {
	return Sentence(first) + " If it keeps failing, " + reportClause
}

// New returns an Error with the given code and message, and the code's
// generic fix as a sentence; an INTERNAL error's fix is ReportFix. An empty message is replaced by
// the code's meaning, as a sentence. An unknown code yields an INTERNAL error saying so,
// so a bug cannot escape the closed list. The registry rows themselves (All,
// Lookup) are unchanged: they are the spec's table.
func New(code Code, message string) *Error {
	info, ok := Lookup(code)
	if !ok {
		msg := fmt.Sprintf("unknown error code %q", string(code))
		if message != "" {
			msg += ": " + message
		}
		return &Error{Code: Internal, Message: msg, Fix: ReportFix}
	}
	if message == "" {
		message = Sentence(info.Meaning)
	}
	if code == Internal {
		return &Error{Code: code, Message: message, Fix: ReportFix}
	}
	return &Error{Code: code, Message: message, Fix: Sentence(info.Fix)}
}

// Sentence returns s ending with a full stop, as messages and fixes are shown: a full stop is added
// unless s already ends with ".", "!" or "?". An empty string stays empty.
func Sentence(s string) string {
	if s == "" || strings.HasSuffix(s, ".") || strings.HasSuffix(s, "!") || strings.HasSuffix(s, "?") {
		return s
	}
	return s + "."
}

// ExitCode returns the registry's exit code for code. An unknown code returns
// 1, INTERNAL's exit code.
func ExitCode(code Code) int {
	if info, ok := Lookup(code); ok {
		return info.ExitCode
	}
	internal, _ := Lookup(Internal)
	return internal.ExitCode
}

// Lookup returns the registry row for code and whether it exists.
func Lookup(code Code) (Info, bool) {
	for _, info := range registry {
		if info.Code == code {
			return info, true
		}
	}
	return Info{}, false
}

// All returns every registry row in the spec table's order. Each call returns
// a fresh copy, so callers cannot change the registry.
func All() []Info {
	out := make([]Info, len(registry))
	copy(out, registry[:])
	return out
}
