package cli

import (
	"io"
	"strconv"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/style"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/summary"
)

// noSummaryEnv is the environment variable that turns the summary line off: any non-empty
// value counts.
const noSummaryEnv = "CLD_NO_SUMMARY"

// stderrMode is what the runner writes to stderr at the end of a run.
type stderrMode int

const (
	stderrText       stderrMode = iota // outcome sentence, hints; or message, Code:, Fix: on failure
	stderrSummary                      // the one-line JSON summary
	stderrErrorsOnly                   // --quiet without --json: nothing on success, the error text on failure
	stderrNothing                      // --quiet with --json
)

// resolveStderr decides the mode from --json/--jq, --quiet and CLD_NO_SUMMARY. With --json,
// CLD_NO_SUMMARY drops the summary
// line but keeps the plain text, so a failure is still explained; --quiet with --json writes
// nothing at all. Neither stdout nor the exit code depends on the mode.
func resolveStderr(jsonOn, quiet bool, noSummaryEnv string) stderrMode {
	switch {
	case quiet && jsonOn:
		return stderrNothing
	case quiet:
		return stderrErrorsOnly
	case jsonOn && noSummaryEnv == "":
		return stderrSummary
	default:
		return stderrText
	}
}

// writeStderr writes the end of a run to w in mode m: the notice ("No results.", text mode
// only) and then the summary s, as the JSON line or as text. The text is styled for stderr's
// profile p (summary.StyledText); the notice and the JSON line never are.
//
// This is the one place the runner writes text for people to stderr, so it is where text
// from the service is made safe for a terminal: the notice here and every value of the
// summary in StyledText are written through style.Visible, which writes control and format
// characters out as text. The JSON line keeps every value exact: it carries them as JSON
// escapes (summary.JSONLine).
func writeStderr(w io.Writer, m stderrMode, notice string, s summary.Summary, p style.Profile) {
	switch m {
	case stderrSummary:
		_, _ = io.WriteString(w, s.JSONLine()+"\n")
	case stderrText:
		if notice != "" {
			_, _ = io.WriteString(w, style.Visible(notice)+"\n")
		}
		_, _ = io.WriteString(w, s.StyledText(p))
	case stderrErrorsOnly:
		if !s.OK {
			s.Warnings, s.Tips, s.NextActions = nil, nil, nil // --quiet: no hints
			s.Completed = false                               // nor the outcome sentence
			_, _ = io.WriteString(w, s.StyledText(p))
		}
	case stderrNothing:
	}
}

// boolFlagInArgs reports whether args turn on the boolean flag name (for example "--json").
// It is used only when flag parsing did not finish, so the parsed options cannot be trusted:
// it scans args up to "--" for name and "name=<bool>", the last one winning. A flag value that
// happens to read like name counts.
func boolFlagInArgs(args []string, name string) bool {
	on := false
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == name {
			on = true
		} else if v, ok := strings.CutPrefix(a, name+"="); ok {
			if b, err := strconv.ParseBool(v); err == nil {
				on = b
			}
		}
	}
	return on
}

// valueFlagInArgs reports whether args give the value flag name (for example "--jq"), as
// "name value" or "name=value". Like boolFlagInArgs it is used only when flag parsing did not
// finish, and scans args up to "--".
func valueFlagInArgs(args []string, name string) bool {
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == name || strings.HasPrefix(a, name+"=") {
			return true
		}
	}
	return false
}
