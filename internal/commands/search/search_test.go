package search

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// Dummy credentials; none is real. The SDK URLs below were made with the same ones.
const (
	testURL       = "cloudinary://123456789012345:abcdefghijklmnopqrstuvwxyz1@demo"
	sdkURL        = "cloudinary://key:secret@demo"
	sdkURLSecured = "cloudinary://key:secret@demo?secure=true"
)

type sent struct {
	method, path string
	header       http.Header
	body         string
}

// fakeAPI answers each search with pages[n-1] (the last repeats).
type fakeAPI struct {
	reqs  []sent
	pages []string
}

func (f *fakeAPI) Do(req *http.Request) (*http.Response, error) {
	data, _ := io.ReadAll(req.Body)
	f.reqs = append(f.reqs, sent{req.Method, req.URL.EscapedPath(), req.Header, string(data)})
	body := f.pages[min(len(f.reqs), len(f.pages))-1]
	status := 200
	if strings.HasPrefix(body, "!") {
		status, body = 429, `{"error":{"message":"Rate Limit Exceeded"}}`
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

const (
	page1 = `{"total_count":3,"time":5,"next_cursor":"cur/1 x","resources":[` +
		`{"public_id":"a","resource_type":"image","type":"upload","format":"jpg","bytes":10,"url":"http://x/a.jpg","tags":["t1"],"context":{"k":"v"}},` +
		`{"public_id":"dir/b c","resource_type":"image","type":"upload","bytes":20,"tags":[]}]}`
	page2 = `{"total_count":3,"time":4,"resources":[{"public_id":"ünï","bytes":30,"tags":["x"],"secret_flag":true}],` +
		`"aggregations":{"format":{"jpg":1}}}`
)

// setup's run prints commands for a POSIX shell (rc.GOOS linux) on every machine: the tests
// here check that quoting; TestSearchNextActionOnWindows checks Windows'.
func setup(env string, pages ...string) (*runctx.Context, *fakeAPI, func() string) {
	rc, stdout, _ := runctx.NewTest("", map[string]string{"CLOUDINARY_URL": env})
	rc.GOOS = "linux"
	api := &fakeAPI{pages: pages}
	rc.HTTP = api
	return rc, api, stdout.String
}

func parsed(t *testing.T, flags ...string) *Options {
	t.Helper()
	o := &Options{}
	fs := pflag.NewFlagSet("search", pflag.ContinueOnError)
	BindFlags(fs, o)
	if err := fs.Parse(flags); err != nil {
		t.Fatal(err)
	}
	return o
}

func ids(res output.Result) []string {
	var out []string
	for _, r := range res.Records {
		out = append(out, r.ID())
	}
	return out
}

func TestSearchURLMatchesSDK(t *testing.T) {
	// Expected values: cloudinary.search.Search().to_url() of the Python SDK (cloudinary 1.x in
	// the scratch venv), with the query built as the old CLI builds it from the same flags,
	// CLOUDINARY_URL=cloudinary://key:secret@demo.
	cases := []struct {
		flags []string
		args  []string
		want  string
	}{
		{nil, []string{"cat"},
			"http://res.cloudinary.com/demo/search/0dc27432b39b7b251882dcf76139c49707c306458c796ed56c65049ee76ce980/300/eyJleHByZXNzaW9uIjoiY2F0IiwibWF4X3Jlc3VsdHMiOjEwfQ=="},
		{[]string{"-f", "tags", "--with_field", "context", "-s", "created_at:desc", "-t", "600"}, []string{"tags:kitten", "AND", "format:jpg"},
			"http://res.cloudinary.com/demo/search/2faad9a4ab0698e8015a5d1726669b56d860998593123fa2c16b8ba2fbadaabe/600/eyJleHByZXNzaW9uIjoidGFnczpraXR0ZW4gQU5EIGZvcm1hdDpqcGciLCJtYXhfcmVzdWx0cyI6MTAsInNvcnRfYnkiOlt7ImNyZWF0ZWRfYXQiOiJkZXNjIn1dLCJ3aXRoX2ZpZWxkIjpbInRhZ3MiLCJjb250ZXh0Il19"},
		{[]string{"--return-field", "public_id,tags", "-a", "format", "--aggregate", "bytes:small_-500000,large_500000-", "-n", "50", "-c", "abc123"}, nil,
			"http://res.cloudinary.com/demo/search/8b0aa99385e88608730ee843a37665a2ca994c1388a048a78c4ba6b75bdcc038/300/eyJhZ2dyZWdhdGUiOlsiZm9ybWF0Iix7InJhbmdlcyI6W3sia2V5Ijoic21hbGwiLCJ0byI6NTAwMDAwfSx7ImZyb20iOjUwMDAwMCwia2V5IjoibGFyZ2UifV0sInR5cGUiOiJieXRlcyJ9XSwiZXhwcmVzc2lvbiI6IiIsImZpZWxkcyI6WyJwdWJsaWNfaWQiLCJ0YWdzIl0sIm1heF9yZXN1bHRzIjo1MH0=/abc123"},
		{[]string{"--with-field", "tags,tags", "-s", "public_id:asc", "--sort-by", "created_at", "-s", "public_id:desc", "--ttl", "60"}, []string{`ünï 😀 / <x> "q"`},
			"http://res.cloudinary.com/demo/search/0ff2109b17f619367bab1fe8323271904935da29640ec795f4b5147a1640826d/60/eyJleHByZXNzaW9uIjoiXHUwMGZjblx1MDBlZiBcdWQ4M2RcdWRlMDAgLyA8eD4gXCJxXCIiLCJtYXhfcmVzdWx0cyI6MTAsInNvcnRfYnkiOlt7InB1YmxpY19pZCI6ImRlc2MifSx7ImNyZWF0ZWRfYXQiOiJkZXNjIn1dLCJ3aXRoX2ZpZWxkIjpbInRhZ3MiXX0="},
		{[]string{"-a", `{"type":"bytes","ranges":[{"key":"tiny","to":1.5}]}`, "-a", "format", "-a", "format", "-a", "pixels:s_1.0-2.5", "--max-results", "500"}, []string{"a"},
			"http://res.cloudinary.com/demo/search/429e5310cd21ddb94d55b78c4d1bb4b5726bc2982d793a107828ed2065e7d790/300/eyJhZ2dyZWdhdGUiOlt7InJhbmdlcyI6W3sia2V5IjoidGlueSIsInRvIjoxLjV9XSwidHlwZSI6ImJ5dGVzIn0sImZvcm1hdCIseyJyYW5nZXMiOlt7ImZyb20iOjEsImtleSI6InMiLCJ0byI6Mi41fV0sInR5cGUiOiJwaXhlbHMifV0sImV4cHJlc3Npb24iOiJhIiwibWF4X3Jlc3VsdHMiOjUwMH0="},
	}
	for i, c := range cases {
		rc, api, stdout := setup(sdkURL, page1)
		res, err := parsed(t, append(c.flags, "-u")...).Run(rc, c.args)
		if err != nil {
			t.Fatalf("case %d: %v", i, err)
		}
		if got, _ := res.Object.Get("url"); got != c.want || res.Object.ID() != c.want || len(api.reqs) != 0 {
			t.Errorf("case %d:\n got %v\nwant %s", i, got, c.want)
		}
		if res.Kind != output.KindObject || !slices.Equal(res.Object.Names(), []string{"url"}) || stdout() != "" {
			t.Errorf("case %d: %+v", i, res)
		}
	}
	// secure=true in the credentials: https, as the SDK.
	rc, _, _ := setup(sdkURLSecured, page1)
	res, err := parsed(t, "--url").Run(rc, []string{"cat"})
	if got, _ := res.Object.Get("url"); err != nil || got != "https://res.cloudinary.com/demo/search/0dc27432b39b7b251882dcf76139c49707c306458c796ed56c65049ee76ce980/300/eyJleHByZXNzaW9uIjoiY2F0IiwibWF4X3Jlc3VsdHMiOjEwfQ==" {
		t.Errorf("secure: %v %v", got, err)
	}
	// No credentials: AUTH_MISSING.
	rc, _, _ = runctx.NewTest("", nil)
	var e *clierr.Error
	if _, err := parsed(t, "-u").Run(rc, nil); !errors.As(err, &e) || e.Code != clierr.AuthMissing {
		t.Errorf("no credentials: %v", err)
	}
}

// TestSearchOneFound: a total of one is "1 asset", not "1 assets".
func TestSearchOneFound(t *testing.T) {
	rc, _, _ := setup(testURL, `{"total_count":1,"resources":[{"public_id":"a"}]}`)
	res, err := parsed(t).Run(rc, nil)
	if err != nil || res.Outcome != "Found 1 asset; showing 1." {
		t.Errorf("%v, outcome %q", err, res.Outcome)
	}
}

func TestSearchOnePage(t *testing.T) {
	rc, api, stdout := setup(testURL, page1)
	res, err := parsed(t, "-f", "tags", "-s", "created_at:asc").Run(rc, []string{"tags:x", "AND", "format:jpg"})
	if err != nil {
		t.Fatal(err)
	}
	if len(api.reqs) != 1 {
		t.Fatalf("%d requests", len(api.reqs))
	}
	r := api.reqs[0]
	want := `{"expression":"tags:x AND format:jpg","with_field":["tags"],"sort_by":[{"created_at":"asc"}],"max_results":10}`
	if r.method != http.MethodPost || r.path != "/v1_1/demo/resources/search" || r.body != want ||
		!strings.HasPrefix(r.header.Get("Authorization"), "Basic ") || r.header.Get("Content-Type") != "application/json" {
		t.Errorf("request %s %s %s", r.method, r.path, r.body)
	}
	if !slices.Equal(ids(res), []string{"a", "dir/b c"}) || res.Outcome != "Found 3 assets; showing 2." {
		t.Errorf("ids %v, outcome %q", ids(res), res.Outcome)
	}
	if names := res.Records[0].Names(); !slices.Equal(names, append(Fields(), "tags")) {
		t.Errorf("fields %v", names)
	}
	if v, _ := res.Records[0].Get("url"); v != "http://x/a.jpg" {
		t.Errorf("url %v", v)
	}
	if len(res.NextActions) != 1 || res.NextActions[0].Command !=
		"cld search tags:x AND format:jpg --with-field tags --sort-by created_at:asc --next-cursor 'cur/1 x'" {
		t.Errorf("next %+v", res.NextActions)
	}
	if res.Next != nil || stdout() != "" {
		t.Error("Next set without a streaming mode, or wrote to stdout")
	}
	// The cursor continues with -c, also spelled --next-cursor.
	rc, api, _ = setup(testURL, page2)
	res, err = parsed(t, "--next-cursor", "cur/1 x", "--max_results", "2").Run(rc, nil)
	if err != nil || api.reqs[0].body != `{"expression":"","next_cursor":"cur/1 x","max_results":2}` ||
		len(res.NextActions) != 0 || res.Outcome != "Found 3 assets; showing 1." {
		t.Errorf("cursor: %v %s %q", err, api.reqs[0].body, res.Outcome)
	}
}

func TestSearchStreams(t *testing.T) {
	rc, api, _ := setup(testURL, page1, page2)
	rc.Options.IDs = true
	res, err := parsed(t).Run(rc, nil)
	if err != nil || res.Next == nil {
		t.Fatalf("%v, next %v", err, res.Next != nil)
	}
	if !strings.HasSuffix(api.reqs[0].body, `"max_results":500}`) {
		t.Errorf("page size %s", api.reqs[0].body)
	}
	next, err := res.Next()
	if err != nil || !slices.Equal(ids(next), []string{"ünï"}) || next.Next != nil ||
		api.reqs[1].body != `{"expression":"","max_results":500,"next_cursor":"cur/1 x"}` {
		t.Errorf("next page %v %v %s", err, ids(next), api.reqs[1].body)
	}
	// -n given: kept.
	rc, api, _ = setup(testURL, page1)
	rc.Options.NDJSON = true
	if _, err := parsed(t, "-n", "7").Run(rc, nil); err != nil || !strings.HasSuffix(api.reqs[0].body, `"max_results":7}`) {
		t.Errorf("-n: %s", api.reqs[0].body)
	}
}

func TestSearchAutoPaginate(t *testing.T) {
	var e *clierr.Error
	// -F: every page, no question, page size 500.
	rc, api, _ := setup(testURL, page1, page2)
	res, err := parsed(t, "-A", "-F").Run(rc, []string{"x"})
	if err != nil || len(api.reqs) != 2 || !slices.Equal(ids(res), []string{"a", "dir/b c", "ünï"}) ||
		res.Next != nil || len(res.NextActions) != 0 || res.Outcome != "Found 3 assets; showing 3." {
		t.Fatalf("%v %d %v %q", err, len(api.reqs), ids(res), res.Outcome)
	}
	if !strings.HasSuffix(api.reqs[0].body, `"max_results":500}`) || !strings.Contains(api.reqs[1].body, `"next_cursor":"cur/1 x"`) {
		t.Errorf("bodies %s / %s", api.reqs[0].body, api.reqs[1].body)
	}
	// Non-interactive without -F or --yes: USAGE naming --yes after the first page.
	rc, api, _ = setup(testURL, page1, page2)
	_, err = parsed(t, "--auto_paginate").Run(rc, nil)
	if !errors.As(err, &e) || e.Code != clierr.Usage || !strings.Contains(e.Fix, "--yes") || len(api.reqs) != 1 {
		t.Errorf("non-interactive: %v, %d requests", err, len(api.reqs))
	}
	// --yes answers it.
	rc, api, _ = setup(testURL, page1, page2)
	rc.Options.Yes = true
	if _, err := parsed(t, "--auto-paginate").Run(rc, nil); err != nil || len(api.reqs) != 2 {
		t.Errorf("--yes: %v", err)
	}
	// One page only: no question.
	rc, api, _ = setup(testURL, page2)
	if _, err := parsed(t, "-A").Run(rc, nil); err != nil || len(api.reqs) != 1 {
		t.Errorf("one page: %v", err)
	}
	// On a terminal: the question gives the count; no keeps the first page.
	for _, c := range []struct {
		answer string
		reqs   int
	}{{"y\n", 2}, {"n\n", 1}} {
		rc, _, stderr := runctx.NewTest(c.answer, map[string]string{"CLOUDINARY_URL": testURL})
		rc.GOOS = "linux" // the next action is written for a POSIX shell (as setup)
		api := &fakeAPI{pages: []string{page1, page2}}
		rc.HTTP, rc.StdinIsTerminal = api, true
		res, err := parsed(t, "-A").Run(rc, nil)
		if err != nil || len(api.reqs) != c.reqs ||
			!strings.Contains(stderr.String(), "3 results in all; fetching every page takes about 1 more Admin API calls. Continue? [y/N]") {
			t.Errorf("%q: %v %d %q", c.answer, err, len(api.reqs), stderr.String())
		}
		if c.reqs == 1 && (len(res.Warnings) != 1 || len(res.NextActions) != 1) {
			t.Errorf("declined: %+v", res)
		}
	}
	// A rate limit on page 2 fails the run (a read: nothing to report per item).
	rc, _, _ = setup(testURL, page1, "!")
	if _, err := parsed(t, "-A", "-F").Run(rc, nil); !errors.As(err, &e) || e.Code != clierr.RateLimited {
		t.Errorf("rate limit: %v", err)
	}
}

func TestSearchFilterAndAggregate(t *testing.T) {
	// --filter_fields (old -ff) keeps only those fields and -f's.
	rc, _, _ := setup(testURL, page1)
	res, err := parsed(t, "--filter_fields", "public_id,bytes", "-f", "tags").Run(rc, nil)
	if err != nil || !slices.Equal(res.Records[0].Names(), []string{"public_id", "bytes", "tags"}) || res.Records[1].ID() != "dir/b c" {
		t.Errorf("%v %v", err, res.Records[0].Names())
	}
	// -a: the service's document, with aggregations.
	rc, api, _ := setup(testURL, page2)
	res, err = parsed(t, "-a", "format").Run(rc, nil)
	if err != nil || res.Kind != output.KindRaw || res.ListKey != "resources" || res.IDField != "public_id" {
		t.Fatalf("%v %+v", err, res)
	}
	var doc map[string]any
	if json.Unmarshal(res.Raw, &doc) != nil || doc["aggregations"] == nil || len(doc["resources"].([]any)) != 1 {
		t.Errorf("doc %s", res.Raw)
	}
	if !strings.Contains(api.reqs[0].body, `"aggregate":["format"]`) {
		t.Errorf("body %s", api.reqs[0].body)
	}
}

func TestSearchFiles(t *testing.T) {
	dir := t.TempDir()
	csvPath, savePath := filepath.Join(dir, "out"), filepath.Join(dir, "out.json")
	rc, _, _ := setup(testURL, page1, page2)
	rc.Options.Yes = true
	res, err := parsed(t, "-A", "--csv", csvPath, "--save", savePath).Run(rc, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(res.Outcome, " Saved to "+savePath+" and "+csvPath+".csv.") {
		t.Errorf("outcome %q", res.Outcome)
	}
	data, err := os.ReadFile(csvPath + ".csv")
	if err != nil {
		t.Fatal(err)
	}
	wantCSV := "bytes,context,format,public_id,resource_type,tags,type,url\r\n" +
		"10,\"{\"\"k\"\":\"\"v\"\"}\",jpg,a,image,\"[\"\"t1\"\"]\",upload,http://x/a.jpg\r\n" +
		"20,,,dir/b c,image,[],upload,\r\n" +
		"30,,,ünï,,\"[\"\"x\"\"]\",,\r\n"
	// secret_flag (only in the last row) comes after the keys seen before it.
	wantCSV = strings.Replace(wantCSV, "type,url\r\n", "type,url,secret_flag\r\n", 1)
	wantCSV = strings.Replace(wantCSV, "upload,http://x/a.jpg\r\n", "upload,http://x/a.jpg,\r\n", 1)
	wantCSV = strings.Replace(wantCSV, "dir/b c,image,[],upload,\r\n", "dir/b c,image,[],upload,,\r\n", 1)
	wantCSV = strings.Replace(wantCSV, "ünï,,\"[\"\"x\"\"]\",,\r\n", "ünï,,\"[\"\"x\"\"]\",,,True\r\n", 1)
	if string(data) != wantCSV {
		t.Errorf("csv\n%q\nwant\n%q", data, wantCSV)
	}
	var saved []map[string]any
	data, _ = os.ReadFile(savePath)
	if json.Unmarshal(data, &saved) != nil || len(saved) != 3 || saved[2]["public_id"] != "ünï" || !strings.Contains(string(data), "\n  {") {
		t.Errorf("saved %s", data)
	}
	// --filter_fields sets the CSV columns.
	rc, _, _ = setup(testURL, page2)
	if _, err := parsed(t, "--filter-fields", "public_id", "--csv", filepath.Join(dir, "f.csv")).Run(rc, nil); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "f.csv")); string(data) != "public_id\r\nünï\r\n" {
		t.Errorf("filtered csv %q", data)
	}

	// An existing file: non-interactive without --yes is USAGE before any request.
	var e *clierr.Error
	rc, api, _ := setup(testURL, page1)
	_, err = parsed(t, "--save", savePath).Run(rc, nil)
	if !errors.As(err, &e) || e.Code != clierr.Usage || !strings.Contains(e.Fix, "--yes") || len(api.reqs) != 0 {
		t.Errorf("existing: %v", err)
	}
	// Declined on a terminal: nothing searched, file kept.
	rc2, _, _ := runctx.NewTest("n\n", map[string]string{"CLOUDINARY_URL": testURL})
	rc2.GOOS = "linux" // the next action is written for a POSIX shell (as setup)
	api = &fakeAPI{pages: []string{page1}}
	rc2.HTTP, rc2.StdinIsTerminal = api, true
	res, err = parsed(t, "--save", savePath).Run(rc2, nil)
	if err != nil || len(api.reqs) != 0 || !strings.HasPrefix(res.Outcome, "Nothing searched") {
		t.Errorf("declined: %v %q", err, res.Outcome)
	}
	// --dry-run: searches, writes nothing.
	before, _ := os.ReadFile(savePath)
	rc, api, _ = setup(testURL, page2)
	rc.Options.DryRun, rc.Options.NoInput = true, true
	newCSV := filepath.Join(dir, "new.csv")
	res, err = parsed(t, "--save", savePath, "--csv", newCSV).Run(rc, nil)
	after, _ := os.ReadFile(savePath)
	if _, statErr := os.Stat(newCSV); err != nil || len(api.reqs) != 1 || string(before) != string(after) || statErr == nil ||
		!strings.HasSuffix(res.Outcome, "Would save to "+savePath+" and "+newCSV+".") {
		t.Errorf("dry run: %v %q", err, res.Outcome)
	}
}

func TestSearchDoc(t *testing.T) {
	opened := ""
	rc, api, _ := setup(testURL, page1)
	o := parsed(t, "-d")
	rc.OpenURL = func(u string) error { opened = u; return nil }
	res, err := o.Run(rc, []string{"ignored"})
	if err != nil || len(api.reqs) != 0 || opened != "" || res.Object.ID() != DocURL {
		t.Errorf("non-interactive: %v %q %+v", err, opened, res)
	}
	rc.StdinIsTerminal = true
	o = parsed(t, "--doc")
	if _, err := o.Run(rc, nil); err != nil || opened != DocURL {
		t.Errorf("interactive: %v %q", err, opened)
	}
	rc.OpenURL = func(string) error { return errors.New("no browser") }
	if res, _ := o.Run(rc, nil); len(res.Warnings) != 1 {
		t.Errorf("warnings %v", res.Warnings)
	}
	// No opener on the run context (every test but main's): nothing opened, no warning.
	rc.OpenURL = nil
	if res, err := o.Run(rc, nil); err != nil || len(res.Warnings) != 0 || res.Object.ID() != DocURL {
		t.Errorf("no opener: %v %+v", err, res)
	}
}

func TestSearchUsage(t *testing.T) {
	for _, flags := range [][]string{
		{"-n", "0"}, {"-n", "501"}, {"-u", "-d"}, {"-u", "--csv", "x"}, {"-d", "-A"}, {"-s", ":asc"},
		{"-a", "{bad"}, {"-a", `{"x":1}`}, {"-a", "bytes:nounderscore"}, {"-a", "bytes:k_1"}, {"-a", "bytes:k_x-1"},
		{"-t", "0"}, {"--csv", "a.csv", "--save", "a.csv"},
	} {
		rc, api, _ := setup(testURL, page1)
		_, err := parsed(t, flags...).Run(rc, nil)
		var e *clierr.Error
		if !errors.As(err, &e) || e.Code != clierr.Usage || e.Fix == "" || len(api.reqs) != 0 {
			t.Errorf("%v: %v", flags, err)
		}
	}
	// No credentials: AUTH_MISSING; a 401 passes through.
	rc, _, _ := runctx.NewTest("", nil)
	var e *clierr.Error
	if _, err := parsed(t).Run(rc, nil); !errors.As(err, &e) || e.Code != clierr.AuthMissing {
		t.Errorf("no credentials: %v", err)
	}
}

func TestSearchFlagSpellings(t *testing.T) {
	pairs := [][2][]string{
		{{"--with_field", "a"}, {"--with-field", "a"}},
		{{"--return-field", "a"}, {"--return_field", "a"}},
		{{"--sort_by", "a:asc"}, {"--sort-by", "a:asc"}},
		{{"--max_results", "5"}, {"--max-results", "5"}},
		{{"--next_cursor", "c"}, {"--next-cursor", "c"}},
		{{"--auto_paginate", "--force"}, {"--auto-paginate", "-F"}},
		{{"--filter_fields", "a"}, {"--filter-fields", "a"}},
		{{"--ttl", "9", "--url"}, {"-t", "9", "-u"}},
	}
	for _, p := range pairs {
		a, b := parsed(t, p[0]...), parsed(t, p[1]...)
		if fmt.Sprintf("%+v", *a) != fmt.Sprintf("%+v", *b) {
			t.Errorf("%v and %v differ:\n%+v\n%+v", p[0], p[1], *a, *b)
		}
	}
	// Repeats accumulate across spellings.
	o := parsed(t, "-f", "a", "--with-field", "b", "--with_field", "c,d")
	if !slices.Equal(o.WithField, []string{"a", "b", "c,d"}) {
		t.Errorf("with_field %v", o.WithField)
	}
	if m := OldShortFlags(); len(m) != 3 || m["-fi"] != "--return-field" || m["-ff"] != "--filter_fields" || m["-sq"] != "--search-query" {
		t.Errorf("OldShortFlags %v", m)
	}
	if m := OldTwoValueFlags(); m["-s"] != "--sort_by" || m["--sort-by"] != "--sort_by" {
		t.Errorf("OldTwoValueFlags %v", m)
	}
	// The new short letters keep the old meanings: -n count, -t ttl.
	fs := pflag.NewFlagSet("s", pflag.ContinueOnError)
	BindFlags(fs, &Options{})
	// Help shows the "-" spelling (the help schema allows no "_"); the "_" one is hidden.
	if fs.ShorthandLookup("n").Name != "max-results" || !fs.Lookup("max_results").Hidden || fs.ShorthandLookup("t").Name != "ttl" || fs.Lookup("fields") != nil || fs.Lookup("json") != nil {
		t.Error("flag letters")
	}
}

func TestPyJSON(t *testing.T) {
	cases := []struct {
		v    any
		want string
	}{
		{"a/b <&> \"\\\n\t\r\b\f\x01\x7f é 😀", `"a/b <&> \"\\\n\t\r\b\f\u0001\u007f \u00e9 \ud83d\ude00"`},
		{object{{"b", 1}, {"a", []any{true, nil, 1.5, int64(2), 1e20}}}, `{"a":[true,null,1.5,2,1e+20],"b":1}`},
		{map[string]any{"z": json.Number("1.0"), "a": []string{"x"}}, `{"a":["x"],"z":1.0}`},
	}
	for _, c := range cases {
		if got := pyJSON(c.v, true); got != c.want {
			t.Errorf("got %s\nwant %s", got, c.want)
		}
	}
	if got := pyJSON(object{{"b", 1}, {"a", 2}}, false); got != `{"b":1,"a":2}` {
		t.Errorf("unsorted %s", got)
	}
}

// -sq (old hidden --search-query) returns the request body the search would send, as the old
// CLI printed search.as_dict(), and sends nothing: the query is the data. It needs no
// credentials. Both long spellings work and are hidden.
func TestSearchQueryFlag(t *testing.T) {
	for _, flag := range []string{"--search-query", "--search_query"} {
		rc, api, _ := runctxNoCreds(t)
		res, err := parsed(t, flag, "-f", "tags", "-s", "created_at:asc", "-a", "format", "-n", "50", "-c", "cur").Run(rc, []string{"cat", "AND", "tags:ünï"})
		if err != nil {
			t.Fatalf("%s: %v", flag, err)
		}
		want := `{"expression":"cat AND tags:\u00fcn\u00ef","with_field":["tags"],"sort_by":[{"created_at":"asc"}],"aggregate":["format"],"next_cursor":"cur","max_results":50}`
		if res.Kind != output.KindRaw || string(res.Raw) != want || len(api.reqs) != 0 {
			t.Errorf("%s: kind %v, body %s, %d requests", flag, res.Kind, res.Raw, len(api.reqs))
		}
		if res.Outcome != "The search query; nothing was sent." {
			t.Errorf("outcome %q", res.Outcome)
		}
	}
	// -A shows the page size it would use, as the old CLI did.
	rc, _, _ := runctxNoCreds(t)
	res, err := parsed(t, "--search-query", "-A").Run(rc, nil)
	if err != nil || string(res.Raw) != `{"expression":"","max_results":500}` {
		t.Errorf("-A: %v %s", err, res.Raw)
	}
	// It makes no search, so files and -u, -d are refused.
	for _, flags := range [][]string{{"--search-query", "--csv", "x"}, {"--search-query", "--save", "x.json"}, {"--search-query", "-u"}, {"--search-query", "-d"}} {
		rc, api, _ := setup(testURL, page1)
		if _, err := parsed(t, flags...).Run(rc, nil); errCode(err) != clierr.Usage || len(api.reqs) != 0 {
			t.Errorf("%v: %v", flags, err)
		}
	}
	// The query has no IDs or records: -q, -0 and --fields are refused up front.
	for _, set := range []func(*runctx.Context){
		func(rc *runctx.Context) { rc.Options.IDs = true },
		func(rc *runctx.Context) { rc.Options.Null = true },
		func(rc *runctx.Context) { rc.Options.Fields, rc.Options.FieldsSet = []string{"expression"}, true },
	} {
		rc, api, _ := runctxNoCreds(t)
		set(rc)
		_, err := parsed(t, "--search-query").Run(rc, []string{"cat"})
		var e *clierr.Error
		if !errors.As(err, &e) || e.Code != clierr.Usage || !strings.Contains(e.Message, "-q, -0 and --fields") || e.Fix == "" || len(api.reqs) != 0 {
			t.Errorf("machine flag with -sq: %v", err)
		}
	}
	fs := pflag.NewFlagSet("s", pflag.ContinueOnError)
	BindFlags(fs, &Options{})
	if !fs.Lookup("search-query").Hidden || !fs.Lookup("search_query").Hidden {
		t.Error("--search-query is not hidden")
	}
}

// runctxNoCreds is a run with no credentials and a fake that records any request.
func runctxNoCreds(t *testing.T) (*runctx.Context, *fakeAPI, func() string) {
	t.Helper()
	rc, stdout, _ := runctx.NewTest("", nil)
	api := &fakeAPI{pages: []string{page1}}
	rc.HTTP = api
	return rc, api, stdout.String
}

func errCode(err error) clierr.Code {
	var e *clierr.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// --fields tags asks the search for tags (as -f tags would) instead of being refused; nothing
// else changes: a declared field, a name already asked for, or search_folders and -u.
func TestRequestSelected(t *testing.T) {
	base := Fields()
	o := parsed(t)
	o.RequestSelected([]string{"public_id", "tags", "folder", "context"}, base)
	if !slices.Equal(o.WithField, []string{"tags", "context"}) {
		t.Errorf("with_field %q", o.WithField)
	}
	if got := o.RunFields(base); !slices.Contains(got, "tags") || !slices.Contains(got, "context") || slices.Contains(got, "folder") {
		t.Errorf("run fields %q", got)
	}
	o = parsed(t, "-f", "tags")
	o.RequestSelected([]string{"tags"}, base)
	if !slices.Equal(o.WithField, []string{"tags"}) {
		t.Errorf("asked twice: %q", o.WithField)
	}
	for _, flags := range [][]string{{"-u"}, {"-d"}} {
		o = parsed(t, flags...)
		o.RequestSelected([]string{"tags"}, base)
		if len(o.WithField) != 0 {
			t.Errorf("%v: with_field %q", flags, o.WithField)
		}
	}
	o = parsed(t)
	o.Target = &Target{Command: "search_folders"}
	o.RequestSelected([]string{"tags"}, base)
	if len(o.WithField) != 0 {
		t.Errorf("search_folders: with_field %q", o.WithField)
	}
}

// A --jq expression that reads an attribute the search did not ask for gets a warning naming -f;
// the check is on the expression's text, so .image_metadata is not .metadata and $tags is not
// .tags.
func TestJQUnaskedWarning(t *testing.T) {
	for _, c := range []struct {
		expr, with, want string
	}{
		{".[].tags", "", "--jq reads tags, which the search returns only when asked, so it is null here: add -f tags."},
		{"map({id: .public_id, t: .tags, c: .context.custom})", "", "--jq reads tags, context, which the search returns only when asked, so it is null here: add -f tags -f context."},
		{".[].tags", "tags", ""},
		{".[].tags", "context,tags", ""},
		{".[].image_metadata", "", "--jq reads image_metadata, which the search returns only when asked, so it is null here: add -f image_metadata."},
		{".[].public_id", "", ""},
		{"$tags", "", ""},
		{".[].tagsx", "", ""},
		{".[].foo.tags", "", ""},
		{".tags", "", "--jq reads tags, which the search returns only when asked, so it is null here: add -f tags."},
		// Not a read: a comment, a string (a regex too), a key deleted.
		{".[].public_id # .tags later", "", ""},
		{"# .tags\n.[].public_id", "", ""},
		{`.[] | select(.public_id | test("\\.tags$"))`, "", ""},
		{`.[] | "see .tags"`, "", ""},
		{`.[] | "\(.public_id) .tags"`, "", ""},
		{".[] | del(.tags)", "", ""},
		{".[] | del (.tags)", "", ""},
		{`.[] | "\(.public_id)" + .tags`, "", "--jq reads tags, which the search returns only when asked, so it is null here: add -f tags."},
		{`.[] | "a\"b" + .tags`, "", "--jq reads tags, which the search returns only when asked, so it is null here: add -f tags."},
		{".[] | del(.url, .tags) | .context", "", "--jq reads context, which the search returns only when asked, so it is null here: add -f context."},
		// Bracket and quoted key forms are reads.
		{`.[]["tags"]`, "", "--jq reads tags, which the search returns only when asked, so it is null here: add -f tags."},
		{`.[]."tags"`, "", "--jq reads tags, which the search returns only when asked, so it is null here: add -f tags."},
		{`.[] | ["tags"]`, "", ""},
		{`.[] | {k: "tags"}`, "", ""},
		{`.[] | del(.["tags"])`, "", ""},
		// An assignment writes the key; it does not read it.
		{`.[] | .tags = ["x"]`, "", ""},
		{`.[] | .tags |= . + ["x"] | .context`, "", "--jq reads context, which the search returns only when asked, so it is null here: add -f context."},
		{`.[] | .tags += ["x"]`, "", ""},
		{`.[] | select(.tags == ["x"])`, "", "--jq reads tags, which the search returns only when asked, so it is null here: add -f tags."},
	} {
		var flags []string
		if c.with != "" {
			flags = []string{"-f", c.with}
		}
		if got := parsed(t, flags...).jqUnaskedWarning(c.expr); got != c.want {
			t.Errorf("%q with %q: %q, want %q", c.expr, c.with, got, c.want)
		}
	}
	if got := parsed(t, "-u").jqUnaskedWarning(".tags"); got != "" {
		t.Errorf("-u: %q", got)
	}
	// --return-field tags asks for tags too.
	if got := parsed(t, "--return-field", "tags").jqUnaskedWarning(".[].tags"); got != "" {
		t.Errorf("--return-field tags: %q", got)
	}
}

// --return-field names count as asked: --fields may name them, the records carry them, and
// --fields does not add them to with_field as well.
func TestReturnFieldCountsAsAsked(t *testing.T) {
	base := Fields()
	o := parsed(t, "--return-field", "tags,public_id")
	o.RequestSelected([]string{"public_id", "tags", "context"}, base)
	if !slices.Equal(o.WithField, []string{"context"}) {
		t.Errorf("with_field %q", o.WithField)
	}
	if got := o.RunFields(base); !slices.Contains(got, "tags") {
		t.Errorf("run fields %q", got)
	}
	rc, api, _ := setup(testURL, `{"total_count":1,"resources":[{"public_id":"a","tags":["x"]}]}`)
	res, err := parsed(t, "--return-field", "tags").Run(rc, []string{"cat"})
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := res.Records[0].Get("tags"); !ok || v == nil {
		t.Errorf("record %+v", res.Records[0])
	}
	if b := api.reqs[0].body; strings.Contains(b, "with_field") {
		t.Errorf("body %s", b)
	}
}

// Run adds the warning when --jq reads tags that were not asked for.
func TestSearchJQWarningInRun(t *testing.T) {
	rc, _, _ := setup(testURL, `{"total_count":1,"resources":[{"public_id":"a"}]}`)
	rc.Options.JQ, rc.Options.JQSet = ".[].tags", true
	res, err := parsed(t).Run(rc, []string{"cat"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(res.Warnings, func(w string) bool { return strings.Contains(w, "add -f tags") }) {
		t.Errorf("warnings %q", res.Warnings)
	}
}

// jqReadKeys is one pass over the expression: its allocations do not grow with the number of
// strings, del( calls or keys in it (the old version copied the whole expression for each).
func TestJQReadKeysLinear(t *testing.T) {
	expr := func(n int) string {
		var b strings.Builder
		b.WriteString(".[]")
		for range n {
			b.WriteString(` | del(.url) | select(.public_id != "x") | .format | .["bytes"]`)
		}
		return b.String()
	}
	small, large := expr(10), expr(2000) // about 130 KB
	a := testing.AllocsPerRun(5, func() { jqReadKeys(small) })
	b := testing.AllocsPerRun(5, func() { jqReadKeys(large) })
	if b > a+4 {
		t.Errorf("allocations grow with the expression: %v for %d bytes, %v for %d bytes", a, len(small), b, len(large))
	}
	if got := jqReadKeys(large); !got["format"] || !got["bytes"] || got["url"] {
		t.Errorf("keys %v", got)
	}
}

// --return-field names that the service does not return add no key: records carry a
// --return-field value only when the answer has it.
func TestReturnFieldOnlyWhenReturned(t *testing.T) {
	rc, _, _ := setup(testURL, `{"total_count":2,"resources":[{"public_id":"a","tags":["x"]},{"public_id":"b"}]}`)
	res, err := parsed(t, "--return-field", "tags,nosuch").Run(rc, []string{"cat"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := res.Records[0].Get("nosuch"); ok {
		t.Errorf("record %+v has nosuch", res.Records[0])
	}
	if v, ok := res.Records[0].Get("tags"); !ok || v == nil {
		t.Errorf("record %+v lacks tags", res.Records[0])
	}
	// Every record of the result has the same keys: tags is null where absent.
	if v, ok := res.Records[1].Get("tags"); !ok || v != nil {
		t.Errorf("record %+v: tags should be a null key", res.Records[1])
	}
	// A name --fields names is a key even when no record has it.
	rc, _, _ = setup(testURL, `{"total_count":1,"resources":[{"public_id":"a"}]}`)
	rc.Options.Fields, rc.Options.FieldsSet = []string{"public_id", "context"}, true
	res, err = parsed(t, "--return-field", "context").Run(rc, []string{"cat"})
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := res.Records[0].Get("context"); !ok || v != nil {
		t.Errorf("--fields context: %+v", res.Records[0])
	}
	// -f still adds the key to every record, null when absent, as before.
	rc, _, _ = setup(testURL, `{"total_count":1,"resources":[{"public_id":"a"}]}`)
	res, _ = parsed(t, "-f", "context").Run(rc, []string{"cat"})
	if v, ok := res.Records[0].Get("context"); !ok || v != nil {
		t.Errorf("-f context: %+v", res.Records[0])
	}
}

// On Windows the next-page command is written for Git Bash, PowerShell and cmd alike
// (shellword): a cursor or expression word that cannot be written there leaves it out.
func TestSearchNextActionOnWindows(t *testing.T) {
	for _, c := range []struct {
		cursor string
		args   []string
		want   string
	}{
		{"cur/1", []string{"tags:x"}, "cld search tags:x --next-cursor cur/1"},
		{"c+1=", []string{"tags:x"}, "cld search tags:x --next-cursor 'c+1='"},
		{"cur/1 x", []string{"tags:x"}, ""},
		{"cur/1", []string{`tags="a b"`}, ""},
	} {
		page := `{"total_count":3,"next_cursor":` + strconv.Quote(c.cursor) + `,"resources":[{"public_id":"a"}]}`
		rc, _, _ := setup(testURL, page)
		rc.GOOS = "windows"
		res, err := parsed(t).Run(rc, c.args)
		if err != nil {
			t.Fatal(err)
		}
		var got string
		if len(res.NextActions) > 0 {
			got = res.NextActions[0].Command
		}
		if got != c.want {
			t.Errorf("%q %q: next action %q, want %q", c.cursor, c.args, got, c.want)
		}
	}
}
