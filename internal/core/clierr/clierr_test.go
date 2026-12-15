package clierr

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/repotest"
)

const (
	// specPath is the spec the error-code and HTTP tables come from. It is in the internal
	// repository only (the public export leaves specs/ out).
	specPath = "../../../specs/001-core-contract/spec.md"
	// tablesPath holds the spec's two tables exactly as the spec has them (specTablesExcerpt);
	// TestErrorTablesFixture keeps it equal to the spec where the spec exists.
	tablesPath = "../../../testdata/contracts/error-codes.md"
	// schemaPath is the contract's summary-line schema, copied; internal/cli's
	// TestContractSchemaCopies keeps the copy equal to the contract where the contract exists.
	schemaPath = "../../../testdata/contracts/summary-line.schema.json"
)

// The two tables of the spec, located by these lines.
const (
	errorCodesHeading = "### Error codes"
	httpTableMarker   = "HTTP status mapping for API errors:"
	tablesHeader      = "<!-- The error-code and HTTP status tables of the cld contract, copied from its spec.\n" +
		"internal/core/clierr's TestErrorTablesFixture checks this copy wherever the spec exists. -->\n\n"
)

// firstTable returns the first Markdown table after the line equal to marker, one line per row.
func firstTable(lines []string, marker string) ([]string, error) {
	start := -1
	for i, l := range lines {
		if strings.TrimSpace(l) == marker {
			start = i + 1
			break
		}
	}
	if start < 0 {
		return nil, fmt.Errorf("no %q line", marker)
	}
	var table []string
	for _, l := range lines[start:] {
		if strings.HasPrefix(strings.TrimSpace(l), "|") {
			table = append(table, l)
		} else if len(table) > 0 || strings.HasPrefix(strings.TrimSpace(l), "#") {
			break
		}
	}
	if len(table) == 0 {
		return nil, fmt.Errorf("no table after %q", marker)
	}
	return table, nil
}

// specTablesExcerpt is the content of the tables fixture for a spec: a header, then each
// table under the line that introduces it in the spec, rows unchanged.
func specTablesExcerpt(spec string) (string, error) {
	lines := strings.Split(spec, "\n")
	codes, err := firstTable(lines, errorCodesHeading)
	if err != nil {
		return "", err
	}
	http, err := firstTable(lines, httpTableMarker)
	if err != nil {
		return "", err
	}
	return tablesHeader + errorCodesHeading + "\n\n" + strings.Join(codes, "\n") + "\n\n" +
		httpTableMarker + "\n\n" + strings.Join(http, "\n") + "\n", nil
}

// TestErrorTablesFixture requires testdata/contracts/error-codes.md to hold exactly the
// spec's two tables, so the registry tests below, which read the fixture, test the spec. It
// runs only where the spec exists; in the public tree it skips, saying so.
func TestErrorTablesFixture(t *testing.T) {
	spec := repotest.ReadInternal(t, "../../..", specPath, tablesPath+" against the spec")
	want, err := specTablesExcerpt(string(spec))
	if err != nil {
		t.Fatalf("spec: %v", err)
	}
	got, err := os.ReadFile(tablesPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Errorf("%s differs from the spec's tables; it should be exactly:\n%s", tablesPath, want)
	}
}

// allConstants lists every exported Code constant. Test 3 checks it against
// the registry, so a constant with a typo or a missing row fails.
var allConstants = []Code{
	Internal, Usage, AuthMissing, AuthInvalid, Forbidden, NotFound, Conflict,
	API, Network, RateLimited, Timeout, IO, Partial, Cancelled,
}

// parseSpecTable reads the spec's "### Error codes" table from the fixture that copies it
// (tablesPath), skipping the header, the separator and the (success) row. It fails the test
// if the table is missing or empty, so the comparison can never pass vacuously.
func parseSpecTable(t *testing.T) []Info {
	t.Helper()
	data, err := os.ReadFile(tablesPath)
	if err != nil {
		t.Fatalf("read spec tables: %v", err)
	}
	lines := strings.Split(string(data), "\n")
	start := -1
	for i, l := range lines {
		if strings.TrimSpace(l) == errorCodesHeading {
			start = i + 1
			break
		}
	}
	if start < 0 {
		t.Fatalf("spec tables have no %q heading", errorCodesHeading)
	}

	var rows []Info
	inTable := false
	headerSeen := false
	for _, l := range lines[start:] {
		trimmed := strings.TrimSpace(l)
		if strings.HasPrefix(trimmed, "#") {
			break
		}
		if !strings.HasPrefix(trimmed, "|") {
			if inTable {
				break // the first table ended
			}
			continue
		}
		inTable = true
		cells := strings.Split(strings.Trim(trimmed, "|"), "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(strings.ReplaceAll(cells[i], "`", ""))
		}
		if !headerSeen {
			want := []string{"Code", "Exit code", "Meaning", "Generic fix"}
			if fmt.Sprint(cells) != fmt.Sprint(want) {
				t.Fatalf("error codes table header = %q, want %q", cells, want)
			}
			headerSeen = true
			continue
		}
		if strings.HasPrefix(cells[0], "---") {
			continue
		}
		if cells[0] == "(success)" {
			continue
		}
		if len(cells) != 4 {
			t.Fatalf("error codes row has %d cells, want 4: %q", len(cells), l)
		}
		exit, err := strconv.Atoi(cells[1])
		if err != nil {
			t.Fatalf("error codes row %q: bad exit code: %v", cells[0], err)
		}
		rows = append(rows, Info{Code: Code(cells[0]), ExitCode: exit, Meaning: cells[2], Fix: cells[3]})
	}
	if len(rows) == 0 {
		t.Fatal("spec error codes table parsed to zero rows")
	}
	return rows
}

func TestRegistryEqualsSpecTable(t *testing.T) {
	want := parseSpecTable(t)
	got := All()
	if len(got) != 14 {
		t.Errorf("registry has %d rows, want 14", len(got))
	}
	if len(got) != len(want) {
		t.Fatalf("registry has %d rows, spec table has %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("row %d:\n got  %+v\n want %+v", i, got[i], want[i])
		}
	}
}

func TestRegistryInvariants(t *testing.T) {
	seen := map[Code]bool{}
	for _, info := range All() {
		if seen[info.Code] {
			t.Errorf("duplicate code %s", info.Code)
		}
		seen[info.Code] = true
		if info.Code == "" {
			t.Error("empty code in registry")
		}
		if info.ExitCode < 1 {
			t.Errorf("%s: exit code %d < 1", info.Code, info.ExitCode)
		}
		if info.Meaning == "" {
			t.Errorf("%s: empty meaning", info.Code)
		}
		if info.Fix == "" {
			t.Errorf("%s: empty fix", info.Code)
		}
	}
}

func TestConstantsMatchRegistry(t *testing.T) {
	all := All()
	if len(allConstants) != len(all) {
		t.Fatalf("%d constants, %d registry rows", len(allConstants), len(all))
	}
	for i, c := range allConstants {
		if all[i].Code != c {
			t.Errorf("constant %d = %q, registry row %d = %q", i, c, i, all[i].Code)
		}
	}
}

func TestRegistryMatchesSchemaEnum(t *testing.T) {
	data, err := os.ReadFile(schemaPath)
	if err != nil {
		t.Fatalf("read schema: %v", err)
	}
	var schema struct {
		Properties struct {
			Error struct {
				Properties struct {
					Code struct {
						Enum []string `json:"enum"`
					} `json:"code"`
				} `json:"properties"`
			} `json:"error"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatalf("parse schema: %v", err)
	}
	enum := schema.Properties.Error.Properties.Code.Enum
	if len(enum) == 0 {
		t.Fatal("schema properties.error.properties.code.enum is missing or empty")
	}
	inSchema := map[Code]bool{}
	for _, c := range enum {
		inSchema[Code(c)] = true
	}
	inRegistry := map[Code]bool{}
	for _, info := range All() {
		inRegistry[info.Code] = true
		if !inSchema[info.Code] {
			t.Errorf("registry code %s not in schema enum", info.Code)
		}
	}
	for c := range inSchema {
		if !inRegistry[c] {
			t.Errorf("schema enum code %s not in registry", c)
		}
	}
	if len(enum) != len(inSchema) {
		t.Errorf("schema enum has duplicates: %v", enum)
	}
}

func TestExitCode(t *testing.T) {
	tests := []struct {
		code Code
		want int
	}{
		{Internal, 1}, {Usage, 2}, {AuthMissing, 3}, {AuthInvalid, 3}, {Forbidden, 3},
		{NotFound, 4}, {Conflict, 5}, {API, 6}, {Network, 7}, {RateLimited, 8},
		{Timeout, 9}, {IO, 10}, {Partial, 11}, {Cancelled, 130},
		{Code("NO_SUCH_CODE"), 1}, {Code(""), 1}, {Code("usage"), 1},
	}
	for _, tt := range tests {
		if got := ExitCode(tt.code); got != tt.want {
			t.Errorf("ExitCode(%q) = %d, want %d", tt.code, got, tt.want)
		}
	}
}

func TestLookup(t *testing.T) {
	info, ok := Lookup(RateLimited)
	if !ok {
		t.Fatal("Lookup(RATE_LIMITED) missed")
	}
	if info.Code != RateLimited || info.ExitCode != 8 || info.Fix != "Wait until the time given, then run the same command" {
		t.Errorf("Lookup(RATE_LIMITED) = %+v", info)
	}
	if info, ok := Lookup(Code("BOGUS")); ok || info != (Info{}) {
		t.Errorf("Lookup(BOGUS) = %+v, %v; want zero, false", info, ok)
	}
}

func TestAllReturnsCopy(t *testing.T) {
	first := All()
	first[0].Code = "MUTATED"
	first[0].ExitCode = 99
	first[0].Fix = ""
	_ = append(first[:1], Info{Code: "EXTRA"})
	second := All()
	if second[0].Code != Internal || second[0].ExitCode != 1 || second[0].Fix == "" {
		t.Errorf("All() row 0 changed after mutating an earlier result: %+v", second[0])
	}
	if second[1].Code != Usage {
		t.Errorf("All() row 1 changed after mutating an earlier result: %+v", second[1])
	}
	if _, ok := Lookup("MUTATED"); ok {
		t.Error("Lookup sees a code written into All()'s result")
	}
}

func TestNew(t *testing.T) {
	tests := []struct {
		name        string
		code        Code
		message     string
		wantCode    Code
		wantMessage string
		wantFix     string
	}{
		{
			name: "default fix", code: NotFound, message: "asset sample not found",
			wantCode: NotFound, wantMessage: "asset sample not found", wantFix: "Check the name; list what exists.",
		},
		{
			name: "empty message uses meaning", code: Network, message: "",
			wantCode: Network, wantMessage: "The API could not be reached.", wantFix: "Check the connection and proxy settings.",
		},
		{
			name: "unknown code becomes internal", code: Code("BOGUS"), message: "something",
			wantCode: Internal, wantMessage: `unknown error code "BOGUS": something`, wantFix: ReportFix,
		},
		{
			name: "unknown code, empty message", code: Code(""), message: "",
			wantCode: Internal, wantMessage: `unknown error code ""`, wantFix: ReportFix,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := New(tt.code, tt.message)
			if e.Code != tt.wantCode || e.Message != tt.wantMessage || e.Fix != tt.wantFix {
				t.Errorf("New(%q, %q) = {Code:%q Message:%q Fix:%q}, want {Code:%q Message:%q Fix:%q}",
					tt.code, tt.message, e.Code, e.Message, e.Fix, tt.wantCode, tt.wantMessage, tt.wantFix)
			}
			if e.Error() != e.Message {
				t.Errorf("Error() = %q, want %q", e.Error(), e.Message)
			}
			if e.HTTPStatus != 0 || e.APIMessage != "" || e.RetryAfter != nil {
				t.Errorf("New set API fields: %+v", e)
			}
		})
	}
}

// TestSentence checks the one rule for ending messages and fixes: a full stop unless the text
// already ends with ".", "!" or "?"; empty stays empty.
func TestSentence(t *testing.T) {
	for in, want := range map[string]string{
		"":                        "",
		"Run the command again":   "Run the command again.",
		"Run the command again.":  "Run the command again.",
		"Did it work?":            "Did it work?",
		"Stop!":                   "Stop!",
		"Check the name; list it": "Check the name; list it.",
		"Wait 3s...":              "Wait 3s...",
	} {
		if got := Sentence(in); got != want {
			t.Errorf("Sentence(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestNewEndsWithAFullStop checks every registry code's default message and fix from New end
// as sentences, while the registry rows (what `cld errors` prints) stay as the spec has them.
func TestNewEndsWithAFullStop(t *testing.T) {
	for _, info := range All() {
		e := New(info.Code, "")
		wantFix := Sentence(info.Fix)
		if info.Code == Internal {
			wantFix = ReportFix // the spec's generic fix, with the address to report it at
		}
		if e.Message != Sentence(info.Meaning) || e.Fix != wantFix {
			t.Errorf("New(%s, \"\") = %q / %q; want the meaning and fix as sentences", info.Code, e.Message, e.Fix)
		}
		if !strings.HasSuffix(e.Fix, ".") || !strings.HasSuffix(e.Message, ".") {
			t.Errorf("New(%s, \"\"): message %q or fix %q has no full stop", info.Code, e.Message, e.Fix)
		}
		if row, _ := Lookup(info.Code); row != info {
			t.Errorf("Lookup(%s) changed: %+v", info.Code, row)
		}
	}
}

func TestNewMessageNeverEmpty(t *testing.T) {
	for _, info := range All() {
		e := New(info.Code, "")
		if e.Message == "" || e.Fix == "" {
			t.Errorf("New(%s, \"\") = %+v; message and fix must be non-empty", info.Code, e)
		}
	}
}

func TestErrorsAs(t *testing.T) {
	retry := 0
	orig := New(RateLimited, "rate limit hit")
	orig.HTTPStatus = 420
	orig.RetryAfter = &retry
	wrapped := fmt.Errorf("uploading: %w", orig)

	var got *Error
	if !errors.As(wrapped, &got) {
		t.Fatal("errors.As did not find *Error through %w")
	}
	if got != orig {
		t.Errorf("errors.As found %p, want %p", got, orig)
	}
	if got.RetryAfter == nil || *got.RetryAfter != 0 {
		t.Errorf("RetryAfter = %v, want pointer to 0", got.RetryAfter)
	}
	if wrapped.Error() != "uploading: rate limit hit" {
		t.Errorf("wrapped.Error() = %q", wrapped.Error())
	}
}

func TestReportFix(t *testing.T) {
	// The issues of the release repository, CLD_RELEASE_REPO in packaging/release.env (the
	// one place that names it).
	env, err := os.ReadFile(filepath.Join("..", "..", "..", "packaging", "release.env"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^CLD_RELEASE_REPO=([A-Za-z0-9-]+/[A-Za-z0-9._-]+)$`).FindSubmatch(env)
	if m == nil {
		t.Fatal("packaging/release.env has no CLD_RELEASE_REPO=<owner>/<name> line")
	}
	url := "https://github.com/" + string(m[1]) + "/issues"
	if IssuesURL != url {
		t.Errorf("IssuesURL = %q, want %q (CLD_RELEASE_REPO)", IssuesURL, url)
	}
	if want := "Report it at " + url + " with the command that was run."; ReportFix != want {
		t.Errorf("ReportFix = %q, want %q", ReportFix, want)
	}
	if got, want := RetryThenReport("Run the same command again"),
		"Run the same command again. If it keeps failing, report it at "+url+" with the command that was run."; got != want {
		t.Errorf("RetryThenReport = %q, want %q", got, want)
	}
	if got := RetryThenReport("Run it again."); got != "Run it again. If it keeps failing, report it at "+url+" with the command that was run." {
		t.Errorf("RetryThenReport with a full stop = %q", got)
	}
	// An INTERNAL error built with New names where to report it.
	if e := New(Internal, "boom"); e.Fix != ReportFix {
		t.Errorf("New(Internal).Fix = %q, want %q", e.Fix, ReportFix)
	}
}

// reportLiteral is a string literal that asks for a report: every such fix is built from
// ReportFix or RetryThenReport, so each one names IssuesURL.
var reportLiteral = regexp.MustCompile(`"[^"\n]*(?i:\breport (it|this)\b)[^"\n]*"`)

// TestNoBareReport: no source outside this package asks for a report without saying where.
func TestNoBareReport(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	n := 0
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") ||
				filepath.Base(filepath.Dir(path)) == "clierr" {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			n++
			for i, line := range strings.Split(string(data), "\n") {
				if m := reportLiteral.FindString(line); m != "" {
					t.Errorf("%s:%d: %s asks for a report without the address: use clierr.ReportFix or clierr.RetryThenReport", path, i+1, m)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if n < 100 {
		t.Fatalf("only %d Go files read", n)
	}
}
