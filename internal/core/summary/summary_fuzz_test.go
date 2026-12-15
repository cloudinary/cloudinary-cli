package summary

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
)

// FuzzSummaryLine checks the --json summary line: for any registry code and
// any message, fix, API message, warning, tip and next-action text (kinds fuzzed too), with ok
// true or false, completed or not (any outcome text), dry run or not, any HTTP status, retry-after
// and item counts, JSONLine is exactly one line, parses as one JSON object and passes the
// summary-line schema checker in schema_test.go.
func FuzzSummaryLine(f *testing.F) {
	f.Add(uint8(1), false, false, "Input needed: name.", "Pass --name <value>.", "", "w", "t", 0, 0, false, -1, 0, 0, "cld errors", "run", "", "cld x", "template")
	f.Add(uint8(9), false, true, "Too many requests.", "Wait.", "Rate limit\r\nexceeded", "", "", 429, 30, true, 3, 1, 2, "cld a", "human", "d", "", "run")
	f.Add(uint8(0), true, true, "", "", "", "line\nbreak", "tab\there", 0, -5, true, 5, 3, 2, "cld <&>", "maybe", " ", "c", "")
	f.Add(uint8(13), false, false, "", "", "\x00\xff", "\"quoted\"", "</script>", 42, -1, true, -1, -2, -3, "\n", "run", "\r", "x", "Run")
	f.Add(uint8(200), false, false, "\xff", "\xfe", "api", " ", "日本語", 999, 1<<40, true, 1<<40, 0, 0, "cld b", "template", "e", "cld c", "human")

	all := clierr.All()
	f.Fuzz(func(t *testing.T, codeIdx uint8, ok, dryRun bool, message, fix, apiMessage, warning, tip string,
		httpStatus, retryAfter int, hasRetry bool, total, succeeded, failed int,
		cmd1, kind1, desc1, cmd2, kind2 string) {
		s := Summary{
			OK:       ok,
			DryRun:   dryRun,
			Warnings: []string{warning},
			Tips:     []string{tip},
			NextActions: []output.NextAction{
				{Command: cmd1, Kind: kind1, Description: desc1},
				{Command: cmd2, Kind: kind2},
			},
		}
		if !ok {
			e := &clierr.Error{
				Code:       all[int(codeIdx)%len(all)].Code,
				Message:    message,
				Fix:        fix,
				HTTPStatus: httpStatus,
				APIMessage: apiMessage,
			}
			if hasRetry {
				e.RetryAfter = &retryAfter
			}
			s.Error = e
		}
		if total != -1 { // -1: not a batch; any other value, negative too, is a count
			s.Items = &Items{Total: total, Succeeded: succeeded, Failed: failed}
		}

		line := s.JSONLine()
		if strings.ContainsAny(line, "\n\r") {
			t.Fatalf("summary line is not one line: %q", line)
		}
		if !json.Valid([]byte(line)) {
			t.Fatalf("summary line is not JSON: %q", line)
		}
		if errs := schemaErrors(decodeLine(t, line)); len(errs) != 0 {
			t.Fatalf("summary line %s breaks the schema: %v", line, errs)
		}

		// The same run reported as completed, with any outcome text, is valid too.
		s.Completed, s.Outcome = true, tip
		line = s.JSONLine()
		if strings.ContainsAny(line, "\n\r") || !json.Valid([]byte(line)) {
			t.Fatalf("completed summary line is not one JSON line: %q", line)
		}
		if errs := schemaErrors(decodeLine(t, line)); len(errs) != 0 {
			t.Fatalf("completed summary line %s breaks the schema: %v", line, errs)
		}
	})
}
