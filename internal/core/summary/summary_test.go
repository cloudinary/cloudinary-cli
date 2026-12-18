package summary

import (
	"slices"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/repotest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/style"
)

func intPtr(v int) *int { return &v }

// contractExamples are Summary values equivalent to the five example summary lines of the
// CLI's contract, with the exact lines expected.
var contractExamples = []struct {
	s    Summary
	want string
}{
	{Summary{OK: true}, `{"ok":true}`},
	{
		Summary{OK: true, DryRun: true, NextActions: []output.NextAction{{Command: "cld errors", Kind: output.ActionRun}}},
		`{"ok":true,"dry_run":true,"next_actions":[{"command":"cld errors","kind":"run"}]}`,
	},
	{
		Summary{Error: &clierr.Error{Code: clierr.Usage, Message: "Input needed: name.", Fix: "Pass --name <value>."}},
		`{"ok":false,"error":{"code":"USAGE","exit_code":2,"message":"Input needed: name.","fix":"Pass --name <value>."}}`,
	},
	{
		Summary{Error: &clierr.Error{
			Code: clierr.NotFound, Message: "Asset not found.", Fix: "Check the name; list what exists.",
			HTTPStatus: 404, APIMessage: "Resource not found - shoes",
		}},
		`{"ok":false,"error":{"code":"NOT_FOUND","exit_code":4,"message":"Asset not found.","fix":"Check the name; list what exists.","http_status":404,"api_message":"Resource not found - shoes"}}`,
	},
	{
		Summary{Error: &clierr.Error{
			Code: clierr.API, Message: "The API failed (HTTP 500): General Error.", Fix: "Retry in a moment; the server failed.",
			HTTPStatus: 500, APIMessage: "General Error", RequestID: "0123456789abcdef0123456789abcdef",
		}},
		`{"ok":false,"error":{"code":"API","exit_code":6,"message":"The API failed (HTTP 500): General Error.","fix":"Retry in a moment; the server failed.","http_status":500,"api_message":"General Error","request_id":"0123456789abcdef0123456789abcdef"}}`,
	},
	{
		Summary{
			Error:    &clierr.Error{Code: clierr.Partial, Message: "2 of 5 items failed.", Fix: partialExampleFix},
			Items:    &Items{Total: 5, Succeeded: 3, Failed: 2},
			Warnings: []string{"Failed: 2 items (item-4, item-5): NOT_FOUND: Simulated item failure."},
		},
		`{"ok":false,"error":{"code":"PARTIAL","exit_code":11,"message":"2 of 5 items failed.","fix":"` + partialExampleFix +
			`"},"items":{"total":5,"succeeded":3,"failed":2},"warnings":["Failed: 2 items (item-4, item-5): NOT_FOUND: Simulated item failure."]}`,
	},
}

// partialExampleFix is the PARTIAL fix of the contract's example (cld debug contract --batch 5
// --fail-items 2: two NOT_FOUND items, which a retry is unlikely to fix).
const partialExampleFix = "Running the same command again is likely to fail the same way. " +
	"Fix each failed item as its error says (listed in the warnings), then run the command for those items."

// contractPath is the contract the examples come from. It is in the internal repository only:
// the public export leaves specs/ out.
const contractPath = "../../../specs/001-core-contract/contracts/cli.md"

func TestJSONLineReproducesContractExamples(t *testing.T) {
	for _, ex := range contractExamples {
		got := ex.s.JSONLine()
		if got != ex.want {
			t.Errorf("JSONLine() =\n%s\nwant\n%s", got, ex.want)
		}
		if errs := schemaErrors(decodeLine(t, got)); len(errs) != 0 {
			t.Errorf("%s breaks the schema: %v", got, errs)
		}
	}
}

// TestContractHasExamples checks every example above is a line of the contract, so the
// examples cannot drift from the contract. It runs only where the contract exists.
func TestContractHasExamples(t *testing.T) {
	contract := repotest.ReadInternal(t, "../../..", contractPath, "the summary examples against the contract")
	lines := strings.Split(string(contract), "\n")
	for _, ex := range contractExamples {
		if !slices.Contains(lines, ex.want) {
			t.Errorf("example %s is not a line of %s", ex.want, contractPath)
		}
	}
}

func TestEveryCodeGivesAValidLine(t *testing.T) {
	for _, info := range clierr.All() {
		for _, e := range []*clierr.Error{clierr.New(info.Code, ""), {Code: info.Code}} {
			line := Summary{Error: e}.JSONLine()
			obj := decodeLine(t, line)
			if errs := schemaErrors(obj); len(errs) != 0 {
				t.Errorf("%s: %s breaks the schema: %v", info.Code, line, errs)
				continue
			}
			got := obj["error"].(map[string]any)
			if got["code"] != string(info.Code) || got["exit_code"] != float64(info.ExitCode) {
				t.Errorf("%s: line %s, want code %s exit_code %d", info.Code, line, info.Code, info.ExitCode)
			}
		}
	}
}

func TestJSONLineNormalisesBadInput(t *testing.T) {
	cases := map[string]Summary{
		"not ok, no error":     {},
		"ok with error":        {OK: true, Error: clierr.New(clierr.Usage, "x")},
		"unknown code":         {Error: &clierr.Error{Code: "OOPS", Message: "m", Fix: "f"}},
		"empty message, fix":   {Error: &clierr.Error{Code: clierr.API}},
		"out of range status":  {Error: &clierr.Error{Code: clierr.API, HTTPStatus: 42}},
		"negative retry":       {Error: &clierr.Error{Code: clierr.RateLimited, RetryAfter: intPtr(-3)}},
		"empty slices":         {OK: true, Warnings: []string{}, Tips: []string{}, NextActions: []output.NextAction{}},
		"invalid next actions": {OK: true, NextActions: []output.NextAction{{Command: "", Kind: "run"}, {Command: "x", Kind: "maybe"}}},
		"negative items":       {OK: true, Items: &Items{Total: -1, Succeeded: -2, Failed: -3}},
		"newline in message":   {Error: clierr.New(clierr.IO, "line one\nline two <b>&</b>")},
	}
	for name, s := range cases {
		line := s.JSONLine()
		if strings.Contains(line, "\n") {
			t.Errorf("%s: line contains a newline: %q", name, line)
		}
		if errs := schemaErrors(decodeLine(t, line)); len(errs) != 0 {
			t.Errorf("%s: %s breaks the schema: %v", name, line, errs)
		}
	}
}

func TestJSONLineDetails(t *testing.T) {
	cases := []struct {
		s    Summary
		want string
	}{
		{Summary{}, `{"ok":false,"error":{"code":"INTERNAL","exit_code":1,"message":"A bug in the CLI.","fix":"Report it at ` + clierr.IssuesURL + ` with the command that was run."}}`},
		{Summary{OK: true, Error: clierr.New(clierr.Usage, "x")}, `{"ok":true}`},
		{Summary{Error: &clierr.Error{Code: clierr.RateLimited, Message: "Slow down.", Fix: "Wait.", HTTPStatus: 420, RetryAfter: intPtr(0)}},
			`{"ok":false,"error":{"code":"RATE_LIMITED","exit_code":8,"message":"Slow down.","fix":"Wait.","http_status":420,"retry_after":0}}`},
		{Summary{Error: clierr.New(clierr.IO, "a <b> & c")}, `{"ok":false,"error":{"code":"IO","exit_code":10,"message":"a <b> & c","fix":"Check the path and permissions."}}`},
		{Summary{OK: true, Warnings: []string{"w"}, Tips: []string{"t"}, NextActions: []output.NextAction{{Command: "cld x <id>", Kind: output.ActionTemplate, Description: "Do x."}}},
			`{"ok":true,"warnings":["w"],"tips":["t"],"next_actions":[{"command":"cld x <id>","kind":"template","description":"Do x."}]}`},
		// Completed: the command did its work and only its output failed. The outcome goes on
		// the line with it; without Completed, and on success, it does not.
		{Summary{Completed: true, DryRun: true, Outcome: "Would delete a.", Error: &clierr.Error{Code: clierr.Usage, Message: "m.", Fix: "f."}, Warnings: []string{"w"}},
			`{"ok":false,"completed":true,"dry_run":true,"outcome":"Would delete a.","error":{"code":"USAGE","exit_code":2,"message":"m.","fix":"f."},"warnings":["w"]}`},
		{Summary{Completed: true, Error: &clierr.Error{Code: clierr.Usage, Message: "m.", Fix: "f."}},
			`{"ok":false,"completed":true,"error":{"code":"USAGE","exit_code":2,"message":"m.","fix":"f."}}`},
		{Summary{OK: true, Completed: true, Outcome: "Deleted a."}, `{"ok":true}`},
		// request_id: kept when in the accepted form, left out (never empty) otherwise.
		{Summary{Error: &clierr.Error{Code: clierr.API, Message: "m.", Fix: "f.", HTTPStatus: 502, RequestID: "a1.B2:c3-d_4"}},
			`{"ok":false,"error":{"code":"API","exit_code":6,"message":"m.","fix":"f.","http_status":502,"request_id":"a1.B2:c3-d_4"}}`},
		{Summary{Error: &clierr.Error{Code: clierr.API, Message: "m.", Fix: "f.", RequestID: "bad\x1b[31mid"}},
			`{"ok":false,"error":{"code":"API","exit_code":6,"message":"m.","fix":"f."}}`},
		{Summary{Error: &clierr.Error{Code: clierr.API, Message: "m.", Fix: "f.", RequestID: strings.Repeat("a", 129)}},
			`{"ok":false,"error":{"code":"API","exit_code":6,"message":"m.","fix":"f."}}`},
		{Summary{OK: true, Error: &clierr.Error{Code: clierr.API, RequestID: "abc"}}, `{"ok":true}`},
	}
	for _, c := range cases {
		if got := c.s.JSONLine(); got != c.want {
			t.Errorf("JSONLine() =\n%s\nwant\n%s", got, c.want)
		}
	}
}

// textCase is a summary and its plain text.
type textCase struct {
	name string
	s    Summary
	want string
}

// textCases are the summaries TestText and TestStyledText render.
func textCases() []textCase {
	return []textCase{
		{"nothing to say", Summary{OK: true}, ""},
		{"failure", Summary{Error: &clierr.Error{Code: clierr.Usage, Message: "Input needed: name.", Fix: "Pass --name <value>."}},
			"Input needed: name.\nCode: USAGE\nFix: Pass --name <value>.\n"},
		{"failure with defaults", Summary{Error: &clierr.Error{Code: clierr.NotFound}},
			"The named thing does not exist\nCode: NOT_FOUND\nFix: Check the name; list what exists\n"},
		{"failure without error", Summary{}, "A bug in the CLI.\nCode: INTERNAL\nFix: Report it at " + clierr.IssuesURL + " with the command that was run.\n"},
		{"success", Summary{
			OK: true, Outcome: "Deleted 3 assets.", Warnings: []string{"w1", "w2"}, Tips: []string{"t"},
			NextActions: []output.NextAction{{Command: "cld errors", Kind: output.ActionRun}, {Command: "", Kind: output.ActionRun}},
		}, "Deleted 3 assets.\nWarning: w1\nWarning: w2\nTip: t\nNext: cld errors\n"},
		{"warnings only", Summary{OK: true, Warnings: []string{"w"}}, "Warning: w\n"},
		{"next action kinds", Summary{OK: true, NextActions: []output.NextAction{
			{Command: "cld errors", Kind: output.ActionRun, Description: "List the codes."},
			{Command: "cld x <id>", Kind: output.ActionTemplate},
			{Command: "Open the console.", Kind: output.ActionHuman, Description: "A step for a person."},
			{Command: "cld y", Kind: "maybe"},
		}}, "Next: cld errors (List the codes.)\nNext (fill in the placeholders): cld x <id>\n" +
			"Next (by hand): Open the console. (A step for a person.)\n"},
		{"dry run", Summary{OK: true, DryRun: true, Outcome: "Would delete 3 assets.", Tips: []string{"t"}},
			"Dry run: Would delete 3 assets.\nTip: t\n"},
		{"dry run without outcome", Summary{OK: true, DryRun: true}, "Dry run: nothing was changed.\n"},
		{"dry run with hints only", Summary{OK: true, DryRun: true, Warnings: []string{"w"}},
			"Dry run: nothing was changed.\nWarning: w\n"},
		// A failed dry run reports the failure as any failure does.
		{"dry run failure", Summary{DryRun: true, Outcome: "Would delete.", Error: &clierr.Error{Code: clierr.IO, Message: "m.", Fix: "f."}},
			"m.\nCode: IO\nFix: f.\n"},
		// A PARTIAL batch keeps its hints; the outcome sentence is for success only.
		{"failure with hints", Summary{
			Error:   &clierr.Error{Code: clierr.Partial, Message: "2 of 5 items failed.", Fix: "Retry only the failed items listed."},
			Items:   &Items{Total: 5, Succeeded: 3, Failed: 2},
			Outcome: "Processed 5 items.", Warnings: []string{"w"}, Tips: []string{"t"},
			NextActions: []output.NextAction{{Command: "cld errors", Kind: output.ActionRun}},
		}, "2 of 5 items failed.\nCode: PARTIAL\nFix: Retry only the failed items listed.\nWarning: w\nTip: t\nNext: cld errors\n"},
		// Completed: the outcome line a success would print, then the failure.
		{"completed", Summary{Completed: true, Outcome: "Deleted a.", Warnings: []string{"w"},
			Error: &clierr.Error{Code: clierr.Usage, Message: "m.", Fix: "f."}},
			"Deleted a.\nm.\nCode: USAGE\nFix: f.\nWarning: w\n"},
		{"completed dry run", Summary{Completed: true, DryRun: true, Error: &clierr.Error{Code: clierr.Usage, Message: "m.", Fix: "f."}},
			"Dry run: nothing was changed.\nm.\nCode: USAGE\nFix: f.\n"},
		{"completed without outcome", Summary{Completed: true, Error: &clierr.Error{Code: clierr.Usage, Message: "m.", Fix: "f."}},
			"m.\nCode: USAGE\nFix: f.\n"},
		// A newline inside a value is the value's, not a line of the summary: it is written
		// out as text (style.Visible), and only the summary's own newlines are real.
		{"newline in a value", Summary{Error: &clierr.Error{Code: clierr.API, Message: "first\nsecond", Fix: "f."},
			Warnings: []string{"a\nb"}}, "first\\nsecond\nCode: API\nFix: f.\nWarning: a\\nb\n"},
		// The service's request ID is one more line after Fix:, before the hints; an ID not in
		// the accepted form is not shown at all.
		{"request id", Summary{Error: &clierr.Error{Code: clierr.API, Message: "The API failed (HTTP 500): General Error.",
			Fix: "Retry in a moment; the server failed.", HTTPStatus: 500, RequestID: "0123456789abcdef0123456789abcdef"}, Warnings: []string{"w"}},
			"The API failed (HTTP 500): General Error.\nCode: API\nFix: Retry in a moment; the server failed.\n" +
				"Request ID: 0123456789abcdef0123456789abcdef\nWarning: w\n"},
		{"request id not shown", Summary{Error: &clierr.Error{Code: clierr.API, Message: "m.", Fix: "f.", RequestID: "id\x1b]0;x\x07"}},
			"m.\nCode: API\nFix: f.\n"},
	}
}

func TestText(t *testing.T) {
	for _, c := range textCases() {
		if got := c.s.Text(); got != c.want {
			t.Errorf("%s: Text() = %q, want %q", c.name, got, c.want)
		}
	}
}

// A PARTIAL batch with hints, and a success with items and every kind of next action, give
// valid lines with the error, items and hints in schema order.
func TestJSONLineBatchWithHints(t *testing.T) {
	actions := []output.NextAction{
		{Command: "cld errors", Kind: output.ActionRun, Description: "List."},
		{Command: "cld x <id>", Kind: output.ActionTemplate},
		{Command: "Ask an admin.", Kind: output.ActionHuman},
	}
	cases := []struct {
		s    Summary
		want string
	}{
		{Summary{
			Error: &clierr.Error{Code: clierr.Partial, Message: "1 of 2 items failed.", Fix: "Retry only the failed items listed."},
			Items: &Items{Total: 2, Succeeded: 1, Failed: 1}, Warnings: []string{"w"}, Tips: []string{"t"}, NextActions: actions,
			Outcome: "ignored",
		}, `{"ok":false,"error":{"code":"PARTIAL","exit_code":11,"message":"1 of 2 items failed.","fix":"Retry only the failed items listed."},` +
			`"items":{"total":2,"succeeded":1,"failed":1},"warnings":["w"],"tips":["t"],"next_actions":[{"command":"cld errors","kind":"run","description":"List."},` +
			`{"command":"cld x <id>","kind":"template"},{"command":"Ask an admin.","kind":"human"}]}`},
		{Summary{OK: true, Items: &Items{Total: 2, Succeeded: 2}, NextActions: actions[2:]},
			`{"ok":true,"items":{"total":2,"succeeded":2,"failed":0},"next_actions":[{"command":"Ask an admin.","kind":"human"}]}`},
	}
	for _, c := range cases {
		got := c.s.JSONLine()
		if got != c.want {
			t.Errorf("JSONLine() =\n%s\nwant\n%s", got, c.want)
		}
		if errs := schemaErrors(decodeLine(t, got)); len(errs) != 0 {
			t.Errorf("%s breaks the schema: %v", got, errs)
		}
	}
}

// TestStyledText: styled text is the plain text with escape sequences added and nothing else;
// a profile that styles nothing gives the plain text itself. No line leaves a style open and
// no background is set.
func TestStyledText(t *testing.T) {
	profiles := []style.Profile{
		{Mode: style.TrueColor, Unicode: true}, {Mode: style.Color256}, style.Plain, {Unicode: true},
	}
	for _, c := range textCases() {
		for _, p := range profiles {
			got := c.s.StyledText(p)
			if !p.Enabled() && got != c.want {
				t.Errorf("%s, %+v: %q, want the plain text %q", c.name, p, got, c.want)
			}
			if style.Strip(got) != c.want {
				t.Errorf("%s, %+v: stripped %q, want %q", c.name, p, style.Strip(got), c.want)
			}
			if p.Enabled() && c.want != "" && !strings.Contains(got, "\x1b[") {
				t.Errorf("%s, %+v: not styled: %q", c.name, p, got)
			}
			for _, line := range strings.Split(got, "\n") {
				if i := strings.LastIndex(line, "\x1b["); i >= 0 && !strings.HasPrefix(line[i:], "\x1b[0m") {
					t.Errorf("%s, %+v: line %q leaves a style open", c.name, p, line)
				}
				if hasBackground(line) {
					t.Errorf("%s, %+v: a background in %q", c.name, p, line)
				}
			}
		}
	}
	tc := style.Profile{Mode: style.TrueColor}
	fail := Summary{Error: &clierr.Error{Code: clierr.Usage, Message: "Input needed: name.", Fix: "Pass --name <value>."}}
	if got, want := fail.StyledText(tc), "\x1b[1;38;2;229;72;77mInput needed: name.\x1b[0m\n"+
		"\x1b[1mCode:\x1b[0m USAGE\n\x1b[1mFix:\x1b[0m Pass --name <value>.\n"; got != want {
		t.Errorf("failure: %q, want %q", got, want)
	}
	withID := Summary{Error: &clierr.Error{Code: clierr.API, Message: "m.", Fix: "f.", RequestID: "abc123"}}
	if got, want := withID.StyledText(tc), "\x1b[1;38;2;229;72;77mm.\x1b[0m\n"+
		"\x1b[1mCode:\x1b[0m API\n\x1b[1mFix:\x1b[0m f.\n\x1b[1mRequest ID:\x1b[0m abc123\n"; got != want {
		t.Errorf("failure with a request ID: %q, want %q", got, want)
	}
	ok := Summary{OK: true, DryRun: true, Outcome: "Would delete a.", Warnings: []string{"w"}, Tips: []string{"t"},
		NextActions: []output.NextAction{{Command: "cld errors", Kind: output.ActionRun}}}
	if got, want := ok.StyledText(tc), "\x1b[1mDry run:\x1b[0m Would delete a.\n"+
		"\x1b[1;38;2;217;130;43mWarning:\x1b[0m\x1b[38;2;217;130;43m w\x1b[0m\n"+
		"\x1b[2mTip: t\x1b[0m\n\x1b[2mNext: cld errors\x1b[0m\n"; got != want {
		t.Errorf("success: %q, want %q", got, want)
	}
	if got := (Summary{OK: true, Outcome: "Done."}).StyledText(tc); got != "Done.\n" {
		t.Errorf("the outcome sentence is styled: %q", got)
	}
}

// hasBackground reports whether an SGR sequence in s sets a background: 40 to 49 or 100 to
// 107, skipping the colour values after 38 (38;5;n or 38;2;r;g;b).
func hasBackground(s string) bool {
	for {
		i := strings.Index(s, "\x1b[")
		if i < 0 {
			return false
		}
		s = s[i+2:]
		j := strings.IndexByte(s, 'm')
		if j < 0 {
			return false
		}
		params := strings.Split(s[:j], ";")
		s = s[j+1:]
		for k := 0; k < len(params); k++ {
			switch p := params[k]; {
			case p == "38" && k+1 < len(params) && params[k+1] == "5":
				k += 2
			case p == "38" && k+1 < len(params) && params[k+1] == "2":
				k += 4
			case len(p) == 2 && p[0] == '4', len(p) == 3 && strings.HasPrefix(p, "10"):
				return true
			}
		}
	}
}
