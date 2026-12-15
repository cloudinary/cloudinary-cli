package clierr

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
)

func intPtr(n int) *int { return &n }

// wantCodeForStatus is the mapping rule written out independently of FromHTTP.
func wantCodeForStatus(status int) Code {
	switch status {
	case 401:
		return AuthInvalid
	case 403:
		return Forbidden
	case 404:
		return NotFound
	case 409:
		return Conflict
	case 420, 429:
		return RateLimited
	}
	return API
}

func TestFromHTTPSpecRows(t *testing.T) {
	t.Parallel()
	tests := []struct {
		status      int
		wantCode    Code
		wantMessage string
		wantFix     string
	}{
		{401, AuthInvalid, "Credentials rejected.", "Sign in again or check the credentials."},
		{403, Forbidden, "Credentials valid but not allowed to do this.", "Use credentials with access, or ask an admin."},
		{404, NotFound, "The named thing does not exist.", "Check the name; list what exists."},
		{409, Conflict, "The thing already exists or is in the wrong state.", "Check the current state, then change or remove what is in the way."},
		{420, RateLimited, "The rate limit was hit.", "Wait until the time given, then run the same command."},
		{429, RateLimited, "The rate limit was hit.", "Wait until the time given, then run the same command."},
		{400, API, "The API rejected the request (HTTP 400).", "Read the server message and correct the request."},
		{422, API, "The API rejected the request (HTTP 422).", "Read the server message and correct the request."},
		{500, API, "The API failed (HTTP 500).", "Retry in a moment; the server failed."},
		{503, API, "The API failed (HTTP 503).", "Retry in a moment; the server failed."},
		{302, API, "Unexpected HTTP status 302.", "Read the server message and correct the request."},
		{0, API, "Unexpected HTTP status 0.", "Read the server message and correct the request."},
		{600, API, "Unexpected HTTP status 600.", "Read the server message and correct the request."},
	}
	for _, tt := range tests {
		t.Run(strconv.Itoa(tt.status), func(t *testing.T) {
			t.Parallel()
			e := FromHTTP(tt.status, "server says no", nil)
			if e.Code != tt.wantCode || e.Message != tt.wantMessage || e.Fix != tt.wantFix {
				t.Errorf("FromHTTP(%d) = {Code:%q Message:%q Fix:%q}, want {Code:%q Message:%q Fix:%q}",
					tt.status, e.Code, e.Message, e.Fix, tt.wantCode, tt.wantMessage, tt.wantFix)
			}
			if e.HTTPStatus != tt.status {
				t.Errorf("HTTPStatus = %d, want %d", e.HTTPStatus, tt.status)
			}
			if e.APIMessage != "server says no" {
				t.Errorf("APIMessage = %q", e.APIMessage)
			}
			if e.RetryAfter != nil {
				t.Errorf("RetryAfter = %d, want nil", *e.RetryAfter)
			}
			if e.Error() != e.Message {
				t.Errorf("Error() = %q, want %q", e.Error(), e.Message)
			}
		})
	}
}

func TestFromHTTPSweep(t *testing.T) {
	t.Parallel()
	statuses := []int{0, -1, 600, 999}
	for s := 100; s <= 599; s++ {
		statuses = append(statuses, s)
	}
	for _, s := range statuses {
		for _, ra := range []*int{nil, intPtr(0), intPtr(30)} {
			e := FromHTTP(s, "m", ra)
			if want := wantCodeForStatus(s); e.Code != want {
				t.Errorf("FromHTTP(%d).Code = %s, want %s", s, e.Code, want)
			}
			if e.Message == "" || e.Fix == "" {
				t.Errorf("FromHTTP(%d): empty message or fix: %+v", s, e)
			}
			if strings.Contains(e.Fix, "Shown per case") {
				t.Errorf("FromHTTP(%d).Fix = %q uses the placeholder fix", s, e.Fix)
			}
			if !strings.HasSuffix(e.Message, ".") || !strings.HasSuffix(e.Fix, ".") {
				t.Errorf("FromHTTP(%d): message %q or fix %q lacks a full stop", s, e.Message, e.Fix)
			}
			if e.HTTPStatus != s {
				t.Errorf("FromHTTP(%d).HTTPStatus = %d", s, e.HTTPStatus)
			}
			if e.Code != RateLimited && e.RetryAfter != nil {
				t.Errorf("FromHTTP(%d) kept RetryAfter for %s", s, e.Code)
			}
			if _, ok := Lookup(e.Code); !ok {
				t.Errorf("FromHTTP(%d).Code = %q not in registry", s, e.Code)
			}
		}
	}
}

func TestFromHTTPUnlistedStatusesAreAPI(t *testing.T) {
	t.Parallel()
	tests := []struct {
		status      int
		wantMessage string
		wantFix     string
	}{
		{402, "The API rejected the request (HTTP 402).", "Read the server message and correct the request."},
		{405, "The API rejected the request (HTTP 405).", "Read the server message and correct the request."},
		{410, "The API rejected the request (HTTP 410).", "Read the server message and correct the request."},
		{418, "The API rejected the request (HTTP 418).", "Read the server message and correct the request."},
		{422, "The API rejected the request (HTTP 422).", "Read the server message and correct the request."},
		{451, "The API rejected the request (HTTP 451).", "Read the server message and correct the request."},
		// Statuses a retry may clear (a timeout, a lock, too early, a closed request).
		{408, "The API rejected the request (HTTP 408).", "Retry in a moment; this failure is usually temporary."},
		{423, "The API rejected the request (HTTP 423).", "Retry in a moment; this failure is usually temporary."},
		{425, "The API rejected the request (HTTP 425).", "Retry in a moment; this failure is usually temporary."},
		{499, "The API rejected the request (HTTP 499).", "Retry in a moment; this failure is usually temporary."},
		{500, "The API failed (HTTP 500).", "Retry in a moment; the server failed."},
		{502, "The API failed (HTTP 502).", "Retry in a moment; the server failed."},
		{503, "The API failed (HTTP 503).", "Retry in a moment; the server failed."},
		{504, "The API failed (HTTP 504).", "Retry in a moment; the server failed."},
		{-1, "Unexpected HTTP status -1.", "Read the server message and correct the request."},
		{999, "Unexpected HTTP status 999.", "Read the server message and correct the request."},
	}
	for _, tt := range tests {
		t.Run(strconv.Itoa(tt.status), func(t *testing.T) {
			t.Parallel()
			e := FromHTTP(tt.status, "", intPtr(5))
			if e.Code != API || e.Message != tt.wantMessage || e.Fix != tt.wantFix {
				t.Errorf("FromHTTP(%d) = {Code:%q Message:%q Fix:%q}, want {Code:API Message:%q Fix:%q}",
					tt.status, e.Code, e.Message, e.Fix, tt.wantMessage, tt.wantFix)
			}
			if e.RetryAfter != nil {
				t.Errorf("RetryAfter kept for API: %d", *e.RetryAfter)
			}
		})
	}
}

func TestFromHTTPKeepsAPIMessage(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		msg  string
	}{
		{"empty", ""},
		{"plain", "Resource not found - shoes"},
		{"surrounding space", "  padded message \n"},
		{"unicode", "Ressource introuvable – chaussures 👟 日本語"},
		{"tabs and quotes", "\t\"quoted\"\t"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			for _, s := range []int{404, 429, 500} {
				e := FromHTTP(s, tt.msg, nil)
				if e.APIMessage != tt.msg {
					t.Errorf("FromHTTP(%d).APIMessage = %q, want %q", s, e.APIMessage, tt.msg)
				}
				if e.Message == "" {
					t.Errorf("FromHTTP(%d).Message empty", s)
				}
			}
		})
	}
}

func TestFromHTTPRetryAfter(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		status     int
		retryAfter *int
		wantRetry  *int
		wantFix    string
	}{
		{"429 absent", 429, nil, nil, "Wait until the time given, then run the same command."},
		{"429 zero", 429, intPtr(0), intPtr(0), "Run the same command again."},
		{"429 one", 429, intPtr(1), intPtr(1), "Wait 1 second, then run the same command."},
		{"429 thirty", 429, intPtr(30), intPtr(30), "Wait 30 seconds, then run the same command."},
		{"420 zero", 420, intPtr(0), intPtr(0), "Run the same command again."},
		{"420 two", 420, intPtr(2), intPtr(2), "Wait 2 seconds, then run the same command."},
		{"429 negative", 429, intPtr(-1), nil, "Wait until the time given, then run the same command."},
		{"420 negative", 420, intPtr(-60), nil, "Wait until the time given, then run the same command."},
		{"404 dropped", 404, intPtr(10), nil, "Check the name; list what exists."},
		{"503 dropped", 503, intPtr(10), nil, "Retry in a moment; the server failed."},
		{"401 dropped", 401, intPtr(0), nil, "Sign in again or check the credentials."},
		{"409 dropped", 409, intPtr(3), nil, "Check the current state, then change or remove what is in the way."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := FromHTTP(tt.status, "x", tt.retryAfter)
			if e.Fix != tt.wantFix {
				t.Errorf("Fix = %q, want %q", e.Fix, tt.wantFix)
			}
			switch {
			case tt.wantRetry == nil && e.RetryAfter != nil:
				t.Errorf("RetryAfter = %d, want nil", *e.RetryAfter)
			case tt.wantRetry != nil && e.RetryAfter == nil:
				t.Errorf("RetryAfter = nil, want %d", *tt.wantRetry)
			case tt.wantRetry != nil && *e.RetryAfter != *tt.wantRetry:
				t.Errorf("RetryAfter = %d, want %d", *e.RetryAfter, *tt.wantRetry)
			}
			if e.RetryAfter != nil && e.RetryAfter == tt.retryAfter {
				t.Error("RetryAfter aliases the caller's pointer")
			}
		})
	}
}

func TestFromHTTPRetryAfterIsCopied(t *testing.T) {
	t.Parallel()
	n := 7
	e := FromHTTP(429, "slow down", &n)
	if e.RetryAfter == &n {
		t.Fatal("RetryAfter aliases the caller's pointer")
	}
	n = 99
	if e.RetryAfter == nil || *e.RetryAfter != 7 {
		t.Errorf("RetryAfter changed with the caller's variable: %v", e.RetryAfter)
	}
	if e.Fix != "Wait 7 seconds, then run the same command." {
		t.Errorf("Fix = %q", e.Fix)
	}
}

func TestFromHTTPExitCodes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		status int
		want   int
	}{
		{401, 3}, {403, 3}, {404, 4}, {409, 5}, {420, 8}, {429, 8},
		{400, 6}, {418, 6}, {500, 6}, {599, 6}, {302, 6}, {0, 6},
	}
	for _, tt := range tests {
		e := FromHTTP(tt.status, "", nil)
		if got := ExitCode(e.Code); got != tt.want {
			t.Errorf("ExitCode(FromHTTP(%d).Code = %s) = %d, want %d", tt.status, e.Code, got, tt.want)
		}
	}
}

func TestFromHTTPMatchesNotFoundExample(t *testing.T) {
	t.Parallel()
	// The contract shows a NOT_FOUND summary line with this fix,
	// http_status and api_message.
	e := FromHTTP(404, "Resource not found - shoes", nil)
	if e.Code != NotFound || e.Fix != "Check the name; list what exists." ||
		e.HTTPStatus != 404 || e.APIMessage != "Resource not found - shoes" {
		t.Errorf("FromHTTP(404) = %+v", e)
	}
}

// httpRow is one row of the spec's HTTP status mapping table: the exact
// statuses it names, the classes ("4xx", "5xx") it covers, and its code.
type httpRow struct {
	statuses []int
	classes  []int // 4 for 4xx, 5 for 5xx
	code     Code
}

// parseSpecHTTPTable reads the spec's "HTTP status mapping for API errors:" table from the
// fixture that copies it (tablesPath). It fails the test if the table is missing, empty or
// has a cell it cannot read, so the comparison can never pass vacuously.
func parseSpecHTTPTable(t *testing.T) []httpRow {
	t.Helper()
	data, err := os.ReadFile(tablesPath)
	if err != nil {
		t.Fatalf("read spec tables: %v", err)
	}
	const marker = httpTableMarker
	lines := strings.Split(string(data), "\n")
	start := -1
	for i, l := range lines {
		if strings.TrimSpace(l) == marker {
			start = i + 1
			break
		}
	}
	if start < 0 {
		t.Fatalf("spec has no %q line", marker)
	}

	var rows []httpRow
	inTable := false
	headerSeen := false
	for _, l := range lines[start:] {
		trimmed := strings.TrimSpace(l)
		if strings.HasPrefix(trimmed, "#") {
			break
		}
		if !strings.HasPrefix(trimmed, "|") {
			if inTable {
				break
			}
			continue
		}
		inTable = true
		cells := strings.Split(strings.Trim(trimmed, "|"), "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(strings.ReplaceAll(cells[i], "`", ""))
		}
		if !headerSeen {
			want := []string{"HTTP status", "Code"}
			if fmt.Sprint(cells) != fmt.Sprint(want) {
				t.Fatalf("HTTP mapping table header = %q, want %q", cells, want)
			}
			headerSeen = true
			continue
		}
		if strings.HasPrefix(cells[0], "---") {
			continue
		}
		if len(cells) != 2 {
			t.Fatalf("HTTP mapping row has %d cells, want 2: %q", len(cells), l)
		}
		var row httpRow
		row.code = Code(cells[1])
		for _, field := range strings.FieldsFunc(cells[0], func(r rune) bool { return r == ',' || r == ' ' }) {
			if n, err := strconv.Atoi(field); err == nil {
				row.statuses = append(row.statuses, n)
				continue
			}
			if len(field) == 3 && strings.HasSuffix(field, "xx") && field[0] >= '1' && field[0] <= '5' {
				row.classes = append(row.classes, int(field[0]-'0'))
			}
			// Other words ("and", "any", "other") carry no status.
		}
		if len(row.statuses) == 0 && len(row.classes) == 0 {
			t.Fatalf("HTTP mapping row %q names no status", cells[0])
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		t.Fatal("spec HTTP mapping table parsed to zero rows")
	}
	return rows
}

func TestFromHTTPMatchesSpecTable(t *testing.T) {
	t.Parallel()
	rows := parseSpecHTTPTable(t)

	// Exact statuses win over a class row ("any other 4xx").
	exact := map[int]Code{}
	class := map[int]Code{}
	for _, r := range rows {
		if _, ok := Lookup(r.code); !ok {
			t.Errorf("HTTP mapping row names unknown code %q", r.code)
		}
		for _, s := range r.statuses {
			if prev, ok := exact[s]; ok && prev != r.code {
				t.Errorf("status %d mapped to both %s and %s", s, prev, r.code)
			}
			exact[s] = r.code
		}
		for _, c := range r.classes {
			class[c] = r.code
		}
	}
	if len(exact) == 0 || len(class) == 0 {
		t.Fatalf("parsed table has %d exact statuses and %d classes; want both", len(exact), len(class))
	}
	checked := 0
	for s := 400; s <= 599; s++ {
		want, ok := exact[s]
		if !ok {
			want, ok = class[s/100]
		}
		if !ok {
			t.Errorf("spec table covers no code for status %d", s)
			continue
		}
		if got := FromHTTP(s, "", nil).Code; got != want {
			t.Errorf("FromHTTP(%d).Code = %s, spec table says %s", s, got, want)
		}
		checked++
	}
	for s, want := range exact {
		if s >= 400 && s <= 599 {
			continue
		}
		if got := FromHTTP(s, "", nil).Code; got != want {
			t.Errorf("FromHTTP(%d).Code = %s, spec table says %s", s, got, want)
		}
		checked++
	}
	if checked < 200 {
		t.Errorf("checked %d statuses against the spec table, want at least 200", checked)
	}
}
