// Package interact decides whether a run may prompt and asks the questions when it may.
//
// It reads streams, terminal state and the environment only through the run context.
package interact

import "github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"

// Interactive reports whether the run may prompt.
//
// A run is non-interactive, and Interactive returns false, when any of these holds:
//   - rc is nil;
//   - stdin is not a terminal (rc.StdinIsTerminal is false);
//   - --no-input or --non-interactive was given (rc.Options.NoInput);
//   - the CI environment variable is exactly "true" or "1".
//
// Any other CI value, including "TRUE", "yes", "0", "false" or the empty string, does not
// make the run non-interactive. Whether stdout or stderr is a terminal has no effect.
func Interactive(rc *runctx.Context) bool {
	if rc == nil || !rc.StdinIsTerminal || rc.Options.NoInput {
		return false
	}
	switch rc.Getenv("CI") {
	case "true", "1":
		return false
	}
	return true
}
