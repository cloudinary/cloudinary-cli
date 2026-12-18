// Package summary builds the run summary: the one-line JSON summary written last on stderr
// with --json, and the plain text written to stderr without it.
//
// The JSON line always satisfies the summary-line schema
// (testdata/contracts/summary-line.schema.json), whatever the Summary holds: values the schema
// would reject are normalised or left out.
package summary

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf16"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/style"
)

// Items counts the items of a batch run.
type Items struct {
	// Total is the number of items.
	Total int `json:"total"`
	// Succeeded is the number of items that succeeded.
	Succeeded int `json:"succeeded"`
	// Failed is the number of items that failed.
	Failed int `json:"failed"`
}

// Summary is the outcome of one run.
type Summary struct {
	// OK reports whether the run succeeded.
	OK bool
	// DryRun reports whether the run was a dry run.
	DryRun bool
	// Error is the failure; used only when OK is false.
	Error *clierr.Error
	// Items counts batch items; nil for runs that are not batches.
	Items *Items
	// Warnings are non-fatal problems.
	Warnings []string
	// Tips are hints for the user.
	Tips []string
	// NextActions are suggested follow-up commands.
	NextActions []output.NextAction
	// Outcome is the outcome sentence for people. On success it is used by Text only; on a
	// failure with Completed set, both Text and the JSON line carry it.
	Outcome string
	// Completed reports, on a failure, that the command itself did its work (or, with DryRun,
	// planned it) and only producing its output failed afterwards, for example a --jq
	// expression that failed on the data. It is used only when OK is false: the JSON line
	// then has "completed":true and the outcome, and Text starts with the outcome sentence a
	// success would print.
	Completed bool
}

// jsonLine is the summary line's JSON shape; field order is key order.
type jsonLine struct {
	OK          bool         `json:"ok"`
	Completed   bool         `json:"completed,omitempty"`
	DryRun      bool         `json:"dry_run,omitempty"`
	Outcome     string       `json:"outcome,omitempty"`
	Error       *jsonError   `json:"error,omitempty"`
	Items       *Items       `json:"items,omitempty"`
	Warnings    []string     `json:"warnings,omitempty"`
	Tips        []string     `json:"tips,omitempty"`
	NextActions []jsonAction `json:"next_actions,omitempty"`
}

type jsonError struct {
	Code       clierr.Code `json:"code"`
	ExitCode   int         `json:"exit_code"`
	Message    string      `json:"message"`
	Fix        string      `json:"fix"`
	HTTPStatus int         `json:"http_status,omitempty"`
	APIMessage string      `json:"api_message,omitempty"`
	RetryAfter *int        `json:"retry_after,omitempty"`
	RequestID  string      `json:"request_id,omitempty"`
}

type jsonAction struct {
	Command     string `json:"command"`
	Kind        string `json:"kind"`
	Description string `json:"description,omitempty"`
}

// fallbackLine is returned if encoding ever fails; it is itself a valid summary line.
const fallbackLine = `{"ok":false,"error":{"code":"INTERNAL","exit_code":1,"message":"The summary could not be encoded.","fix":"` + clierr.ReportFix + `"}}`

// JSONLine returns the summary as one compact JSON object on a single line, with no trailing
// newline and no HTML escaping. Every value is exact. JSON escapes the C0 controls itself; the
// characters it would leave raw that a terminal could act on (DEL, the C1 controls and the
// format characters, such as the bidirectional controls) are written as \u escapes too
// (escapeForTerminal), which decode to the same value.
func (s Summary) JSONLine() string {
	line := jsonLine{OK: s.OK, DryRun: s.DryRun, Warnings: s.Warnings, Tips: s.Tips}
	if !s.OK {
		e := normalError(s.Error)
		je := &jsonError{
			Code:       e.Code,
			ExitCode:   clierr.ExitCode(e.Code),
			Message:    e.Message,
			Fix:        e.Fix,
			APIMessage: e.APIMessage,
			RequestID:  clierr.RequestID(e.RequestID),
		}
		if e.HTTPStatus >= 100 && e.HTTPStatus <= 599 {
			je.HTTPStatus = e.HTTPStatus
		}
		if e.RetryAfter != nil && *e.RetryAfter >= 0 {
			v := *e.RetryAfter
			je.RetryAfter = &v
		}
		line.Error = je
		if s.Completed {
			line.Completed, line.Outcome = true, s.Outcome
		}
	}
	if s.Items != nil {
		line.Items = &Items{
			Total:     max(0, s.Items.Total),
			Succeeded: max(0, s.Items.Succeeded),
			Failed:    max(0, s.Items.Failed),
		}
	}
	for _, a := range validActions(s.NextActions) {
		line.NextActions = append(line.NextActions, jsonAction(a))
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(line); err != nil {
		return fallbackLine
	}
	return escapeForTerminal(strings.TrimSuffix(buf.String(), "\n"))
}

// escapeForTerminal returns the encoded JSON text j with each DEL, C1 control (U+0080 to
// U+009F), format character (Cf) and line or paragraph separator written as a \u escape (a
// surrogate pair beyond U+FFFF). Such runes only occur inside JSON strings, where the escape
// decodes to the same rune, so the value is unchanged and no raw byte of them reaches stderr.
func escapeForTerminal(j string) string {
	if !strings.ContainsFunc(j, terminalRune) {
		return j
	}
	var b strings.Builder
	for _, r := range j {
		if !terminalRune(r) {
			b.WriteRune(r)
			continue
		}
		if r > 0xFFFF {
			hi, lo := utf16.EncodeRune(r)
			fmt.Fprintf(&b, `\u%04x\u%04x`, hi, lo)
			continue
		}
		fmt.Fprintf(&b, `\u%04x`, r)
	}
	return b.String()
}

// terminalRune reports whether r is one escapeForTerminal writes as an escape.
func terminalRune(r rune) bool {
	return r == 0x7f || r >= 0x80 && r < 0xa0 || r == 0x2028 || r == 0x2029 || unicode.Is(unicode.Cf, r)
}

// Text returns the summary as plain text for stderr, each line ending in "\n", or "" when
// there is nothing to say. On success: the outcome sentence, then the hints. A successful dry
// run always has an outcome line, prefixed "Dry run: "; with no outcome it is
// "Dry run: nothing was changed." On failure: the
// message, then the Code: and Fix: lines, then a Request ID: line when the service named the
// request (an ID not in the accepted form is never shown), then the hints (a PARTIAL batch can carry them). A
// failure with Completed set starts with the outcome line a success would print.
// The hints are one line per warning, tip and next action; see actionText.
//
// Text is for a terminal, so every value in it (the outcome, the message, the fix, each
// warning, tip, next action and description) is written through style.Visible as it is
// composed: a control or format character in a value, a newline included, is written out as
// text, and only the newlines Text puts between its own lines are real. The JSON line keeps
// every value exact.
func (s Summary) Text() string { return s.StyledText(style.Plain) }

// StyledText is Text styled for a stream with profile p. Styling only adds escape sequences:
// with them removed (style.Strip) it is Text byte for byte, and with a profile that styles
// nothing it is Text. The error message is bold in the error colour; the Code:, Fix: and Request ID: labels
// and the Dry run: prefix are bold; warnings are in the warning colour, their label bold too;
// tips and next actions are faint. The outcome sentence and the fix text are not styled.
// Values are written through style.Visible before they are styled, so the only escape
// sequences in the result are the styling's own.
func (s Summary) StyledText(p style.Profile) string {
	v := style.Visible
	var b strings.Builder
	if !s.OK {
		if s.Completed {
			b.WriteString(s.outcomeLine(p))
		}
		e := normalError(s.Error)
		b.WriteString(p.Paint(v(e.Message), style.Bold, p.Fg(style.Error)) + "\n")
		b.WriteString(p.Bold("Code:") + " " + v(string(e.Code)) + "\n")
		b.WriteString(p.Bold("Fix:") + " " + v(e.Fix) + "\n")
		if id := clierr.RequestID(e.RequestID); id != "" {
			b.WriteString(p.Bold("Request ID:") + " " + id + "\n")
		}
	} else {
		b.WriteString(s.outcomeLine(p))
	}
	for _, w := range s.Warnings {
		b.WriteString(p.Paint("Warning:", style.Bold, p.Fg(style.Warning)) + p.Color(" "+v(w), style.Warning) + "\n")
	}
	for _, t := range s.Tips {
		b.WriteString(p.Faint("Tip: "+v(t)) + "\n")
	}
	for _, a := range validActions(s.NextActions) {
		b.WriteString(p.Faint(actionText(a)) + "\n")
	}
	return b.String()
}

// outcomeLine is the outcome line of a successful run, ending in "\n", or "" when there is
// none: the outcome sentence, prefixed "Dry run: " for a dry run, which always has one. Only
// the "Dry run:" label is styled (bold). The sentence is written through style.Visible.
func (s Summary) outcomeLine(p style.Profile) string {
	switch {
	case s.DryRun:
		return p.Bold(strings.TrimSuffix(dryRunPrefix, " ")) + " " + style.Visible(orDefault(s.Outcome, dryRunNothing)) + "\n"
	case s.Outcome != "":
		return style.Visible(s.Outcome) + "\n"
	}
	return ""
}

// The dry-run marker on the plain outcome sentence, and the sentence when there is no outcome.
const (
	dryRunPrefix  = "Dry run: "
	dryRunNothing = "nothing was changed."
)

// orDefault returns s, or def when s is empty.
func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// actionText is one next action as a line of text, so a person can tell what to do with it:
// "Next: <command>" for a command runnable as is, "Next (fill in the placeholders): <command>"
// for a template and "Next (by hand): <step>" for a step for a person. A description follows
// in parentheses. The command and the description are written through style.Visible. A
// command that Visible changed (a value in it held a control or format character) is no longer
// the command to run, since the text form is not the value, even inside the shell quotes:
// it is labelled as a step by hand, never "Next:". The JSON line keeps the exact command.
func actionText(a output.NextAction) string {
	cmd := style.Visible(a.Command)
	kind := a.Kind
	if kind == output.ActionRun && cmd != a.Command {
		kind = output.ActionHuman
	}
	var line string
	switch kind {
	case output.ActionTemplate:
		line = "Next (fill in the placeholders): " + cmd
	case output.ActionHuman:
		line = "Next (by hand): " + cmd
	default:
		line = "Next: " + cmd
	}
	if a.Description != "" {
		line += " (" + style.Visible(a.Description) + ")"
	}
	return line
}

// normalError returns a copy of e that the schema accepts: a nil error becomes INTERNAL, a
// code outside the registry becomes INTERNAL, and an empty message or fix falls back to the
// registry's meaning or generic fix.
func normalError(e *clierr.Error) clierr.Error {
	if e == nil {
		return *clierr.New(clierr.Internal, "")
	}
	out := *e
	info, ok := clierr.Lookup(out.Code)
	if !ok {
		n := clierr.New(out.Code, out.Message)
		out.Code, out.Message, out.Fix = n.Code, n.Message, n.Fix
		return out
	}
	if out.Message == "" {
		out.Message = info.Meaning
	}
	if out.Fix == "" {
		out.Fix = info.Fix
	}
	return out
}

// validActions returns the next actions the schema accepts: a non-empty command and a known
// kind. Others are dropped.
func validActions(actions []output.NextAction) []output.NextAction {
	var out []output.NextAction
	for _, a := range actions {
		if a.Command == "" {
			continue
		}
		switch a.Kind {
		case output.ActionRun, output.ActionTemplate, output.ActionHuman:
			out = append(out, a)
		}
	}
	return out
}
