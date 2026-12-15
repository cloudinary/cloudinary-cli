package searchfolders

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// Dummy credentials; none is real.
const testURL = "cloudinary://123456789012345:abcdefghijklmnopqrstuvwxyz1@demo"

type sent struct {
	method, path string
	header       http.Header
	body         string
}

// fakeAPI answers each request with pages[n-1] (the last repeats); "!" is a 429.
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
	page1 = `{"total_count":3,"time":5,"next_cursor":"cur/1 x","folders":[` +
		`{"name":"a","path":"top/a","created_at":"2026-01-01T00:00:00+00:00","external_id":"e1","extra":1},` +
		`{"name":"b c","path":"top/b c","external_id":"e2"}]}`
	page2 = `{"total_count":3,"time":4,"folders":[{"name":"ünï","path":"ünï","external_id":"e3"}],` +
		`"aggregations":{"x":{"y":1}}}`
)

// setup's run prints commands for a POSIX shell (rc.GOOS linux) on every machine; the Windows
// rules are search's and shellword's tests.
func setup(pages ...string) (*runctx.Context, *fakeAPI, func() string) {
	rc, stdout, _ := runctx.NewTest("", map[string]string{"CLOUDINARY_URL": testURL})
	rc.GOOS = "linux"
	api := &fakeAPI{pages: pages}
	rc.HTTP = api
	return rc, api, stdout.String
}

func parsed(t *testing.T, flags ...string) *Options {
	t.Helper()
	o := &Options{}
	fs := pflag.NewFlagSet("search_folders", pflag.ContinueOnError)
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

func TestSearchFoldersOnePage(t *testing.T) {
	rc, api, stdout := setup(page1)
	res, err := parsed(t, "-f", "extra", "-s", "created_at:asc", "--return-field", "name").Run(rc, []string{"name:a", "AND", "path:top"})
	if err != nil {
		t.Fatal(err)
	}
	if len(api.reqs) != 1 {
		t.Fatalf("%d requests", len(api.reqs))
	}
	r := api.reqs[0]
	want := `{"expression":"name:a AND path:top","with_field":["extra"],"fields":["name"],"sort_by":[{"created_at":"asc"}],"max_results":10}`
	if r.method != http.MethodPost || r.path != "/v1_1/demo/folders/search" || r.body != want ||
		!strings.HasPrefix(r.header.Get("Authorization"), "Basic ") || r.header.Get("Content-Type") != "application/json" {
		t.Errorf("request %s %s %s", r.method, r.path, r.body)
	}
	if !slices.Equal(ids(res), []string{"top/a", "top/b c"}) || res.Outcome != "Found 3 folders; showing 2." {
		t.Errorf("ids %v, outcome %q", ids(res), res.Outcome)
	}
	if names := res.Records[0].Names(); !slices.Equal(names, append(Fields(), "extra")) {
		t.Errorf("fields %v", names)
	}
	if v, _ := res.Records[1].Get("created_at"); v != nil {
		t.Errorf("absent created_at %v", v)
	}
	if len(res.NextActions) != 1 || res.NextActions[0].Command !=
		"cld search_folders name:a AND path:top --with-field extra --return-field name --sort-by created_at:asc --next-cursor 'cur/1 x'" {
		t.Errorf("next %+v", res.NextActions)
	}
	if res.Next != nil || stdout() != "" || len(res.Warnings) != 0 {
		t.Errorf("Next %v, stdout %q, warnings %v", res.Next != nil, stdout(), res.Warnings)
	}
	// -c continues; a total of one is "1 folder".
	rc, api, _ = setup(`{"total_count":1,"folders":[{"path":"p"}]}`)
	res, err = parsed(t, "--next-cursor", "cur/1 x", "-n", "2").Run(rc, nil)
	if err != nil || api.reqs[0].body != `{"expression":"","next_cursor":"cur/1 x","max_results":2}` || res.Outcome != "Found 1 folder; showing 1." {
		t.Errorf("cursor: %v %s %q", err, api.reqs[0].body, res.Outcome)
	}
}

func TestSearchFoldersStreams(t *testing.T) {
	rc, api, _ := setup(page1, page2)
	rc.Options.IDs = true
	res, err := parsed(t).Run(rc, nil)
	if err != nil || res.Next == nil || !strings.HasSuffix(api.reqs[0].body, `"max_results":500}`) {
		t.Fatalf("%v, next %v, %s", err, res.Next != nil, api.reqs[0].body)
	}
	next, err := res.Next()
	if err != nil || !slices.Equal(ids(next), []string{"ünï"}) || next.Next != nil ||
		api.reqs[1].body != `{"expression":"","max_results":500,"next_cursor":"cur/1 x"}` {
		t.Errorf("next page %v %v %s", err, ids(next), api.reqs[1].body)
	}
	// A page that repeats its cursor stops the stream.
	rc, _, _ = setup(page1, page1)
	rc.Options.NDJSON = true
	res, _ = parsed(t).Run(rc, nil)
	var e *clierr.Error
	if _, err := res.Next(); !errors.As(err, &e) || e.Code != clierr.API {
		t.Errorf("repeated cursor: %v", err)
	}
}

func TestSearchFoldersAutoPaginate(t *testing.T) {
	var e *clierr.Error
	rc, api, _ := setup(page1, page2)
	res, err := parsed(t, "-A", "-F").Run(rc, []string{"x"})
	if err != nil || len(api.reqs) != 2 || !slices.Equal(ids(res), []string{"top/a", "top/b c", "ünï"}) ||
		len(res.NextActions) != 0 || res.Outcome != "Found 3 folders; showing 3." {
		t.Fatalf("%v %d %v %q", err, len(api.reqs), ids(res), res.Outcome)
	}
	// Non-interactive without -F or --yes: USAGE naming --yes, no second page.
	rc, api, _ = setup(page1, page2)
	_, err = parsed(t, "--auto_paginate").Run(rc, nil)
	if !errors.As(err, &e) || e.Code != clierr.Usage || !strings.Contains(e.Fix, "--yes") || !strings.Contains(e.Fix, "-F") || len(api.reqs) != 1 {
		t.Errorf("non-interactive: %v, %d requests", err, len(api.reqs))
	}
	// --yes answers it.
	rc, api, _ = setup(page1, page2)
	rc.Options.Yes = true
	if _, err := parsed(t, "-A").Run(rc, nil); err != nil || len(api.reqs) != 2 {
		t.Errorf("--yes: %v", err)
	}
	// On a terminal: yes fetches every page (progress names folders); no keeps the first page.
	for _, c := range []struct {
		answer string
		reqs   int
	}{{"y\n", 2}, {"n\n", 1}} {
		rc, _, stderr := runctx.NewTest(c.answer, map[string]string{"CLOUDINARY_URL": testURL})
		rc.GOOS = "linux" // the next action is written for a POSIX shell (as setup)
		api := &fakeAPI{pages: []string{page1, page2}}
		rc.HTTP, rc.StdinIsTerminal = api, true
		res, err := parsed(t, "-A").Run(rc, nil)
		if err != nil || len(api.reqs) != c.reqs || !strings.Contains(stderr.String(), "3 results in all") {
			t.Errorf("%q: %v %d %q", c.answer, err, len(api.reqs), stderr.String())
		}
		if c.reqs == 2 && !strings.Contains(stderr.String(), "search_folders.page: pages=2 folders=3") {
			t.Errorf("progress %q", stderr.String())
		}
		if c.reqs == 1 && (len(res.Warnings) != 1 || len(res.NextActions) != 1) {
			t.Errorf("declined: %+v", res)
		}
	}
	// A repeated cursor stops -A; a rate limit fails the run.
	rc, _, _ = setup(page1, page1)
	if _, err := parsed(t, "-A", "-F").Run(rc, nil); !errors.As(err, &e) || e.Code != clierr.API {
		t.Errorf("repeated cursor: %v", err)
	}
	rc, _, _ = setup(page1, "!")
	if _, err := parsed(t, "-A", "-F").Run(rc, nil); !errors.As(err, &e) || e.Code != clierr.RateLimited {
		t.Errorf("rate limit: %v", err)
	}
	// Dry run: it only reads, so it sends nothing; -A with --dry-run never asks.
	rc, api, _ = setup(page1, page2)
	rc.Options.DryRun = true
	if res, err := parsed(t, "-A").Run(rc, nil); err != nil || len(api.reqs) != 0 || !res.IsEmptyRaw() {
		t.Errorf("dry run: %v %d", err, len(api.reqs))
	}
}

func TestSearchFoldersFilterAndAggregate(t *testing.T) {
	rc, _, _ := setup(page1)
	res, err := parsed(t, "--filter_fields", "path,external_id").Run(rc, nil)
	if err != nil || !slices.Equal(res.Records[0].Names(), []string{"path", "external_id"}) || res.Records[1].ID() != "top/b c" {
		t.Errorf("%v %v", err, res.Records[0].Names())
	}
	rc, api, _ := setup(page2)
	res, err = parsed(t, "-a", "x").Run(rc, nil)
	if err != nil || res.Kind != output.KindRaw || res.ListKey != "folders" || res.IDField != "path" {
		t.Fatalf("%v %+v", err, res)
	}
	var doc map[string]any
	if json.Unmarshal(res.Raw, &doc) != nil || doc["aggregations"] == nil || len(doc["folders"].([]any)) != 1 || doc["resources"] != nil {
		t.Errorf("doc %s", res.Raw)
	}
	if !strings.Contains(api.reqs[0].body, `"aggregate":["x"]`) {
		t.Errorf("body %s", api.reqs[0].body)
	}
}

func TestSearchFoldersFiles(t *testing.T) {
	dir := t.TempDir()
	csvPath, savePath := filepath.Join(dir, "out"), filepath.Join(dir, "out.json")
	rc, _, _ := setup(page2)
	res, err := parsed(t, "--csv", csvPath, "--save", savePath).Run(rc, nil)
	if err != nil || !strings.HasSuffix(res.Outcome, " Saved to "+savePath+" and "+csvPath+".csv.") {
		t.Fatalf("%v %q", err, res.Outcome)
	}
	if data, _ := os.ReadFile(csvPath + ".csv"); string(data) != "external_id,name,path\r\ne3,ünï,ünï\r\n" {
		t.Errorf("csv %q", data)
	}
	var saved []map[string]any
	if data, _ := os.ReadFile(savePath); json.Unmarshal(data, &saved) != nil || len(saved) != 1 || saved[0]["path"] != "ünï" {
		t.Errorf("saved %s", data)
	}
	// Replacing a file off a terminal without --yes: USAGE before any request.
	var e *clierr.Error
	rc, api, _ := setup(page1)
	if _, err := parsed(t, "--save", savePath).Run(rc, nil); !errors.As(err, &e) || e.Code != clierr.Usage || len(api.reqs) != 0 {
		t.Errorf("existing: %v", err)
	}
	// Declined on a terminal: nothing searched.
	rc2, _, _ := runctx.NewTest("n\n", map[string]string{"CLOUDINARY_URL": testURL})
	rc2.GOOS = "linux" // the next action is written for a POSIX shell (as setup)
	api = &fakeAPI{pages: []string{page1}}
	rc2.HTTP, rc2.StdinIsTerminal = api, true
	if res, err := parsed(t, "--save", savePath).Run(rc2, nil); err != nil || len(api.reqs) != 0 || !strings.HasPrefix(res.Outcome, "Nothing searched") {
		t.Errorf("declined: %v %q", err, res.Outcome)
	}
}

func TestSearchFoldersDocAndUsage(t *testing.T) {
	rc, api, _ := setup(page1)
	res, err := parsed(t, "-d").Run(rc, nil)
	if err != nil || len(api.reqs) != 0 || res.Object.ID() != DocURL || !res.IDDefault || !strings.Contains(res.Outcome, "Search Folders API") {
		t.Errorf("doc: %v %+v", err, res)
	}
	for _, flags := range [][]string{{"-n", "0"}, {"-n", "501"}, {"-d", "-A"}, {"-s", ":asc"}, {"--csv", "a.csv", "--save", "a.csv"}} {
		rc, api, _ := setup(page1)
		_, err := parsed(t, flags...).Run(rc, nil)
		var e *clierr.Error
		if !errors.As(err, &e) || e.Code != clierr.Usage || e.Fix == "" || len(api.reqs) != 0 {
			t.Errorf("%v: %v", flags, err)
		}
	}
	rc, _, _ = runctx.NewTest("", nil)
	var e *clierr.Error
	if _, err := parsed(t).Run(rc, nil); !errors.As(err, &e) || e.Code != clierr.AuthMissing {
		t.Errorf("no credentials: %v", err)
	}
	// A zero Options (not bound) still searches folders.
	rc, api, _ = setup(page2)
	if _, err := (&Options{}).Run(rc, nil); err != nil || api.reqs[0].path != "/v1_1/demo/folders/search" {
		t.Errorf("zero options: %v", err)
	}
}

func TestSearchFoldersFlags(t *testing.T) {
	fs := pflag.NewFlagSet("s", pflag.ContinueOnError)
	BindFlags(fs, &Options{})
	// No -t or -u (the old search_folders had neither); the rest as search.
	if fs.Lookup("ttl") != nil || fs.Lookup("url") != nil || fs.ShorthandLookup("t") != nil || fs.ShorthandLookup("u") != nil {
		t.Error("-t or -u present")
	}
	for _, n := range []string{"with_field", "with-field", "return-field", "sort_by", "aggregate", "max_results", "next_cursor",
		"auto_paginate", "force", "filter_fields", "csv", "save", "doc"} {
		if fs.Lookup(n) == nil {
			t.Errorf("missing --%s", n)
		}
	}
	for _, s := range []string{"f", "s", "a", "n", "c", "A", "F", "d"} {
		if fs.ShorthandLookup(s) == nil {
			t.Errorf("missing -%s", s)
		}
	}
	if m := OldShortFlags(); m["-fi"] != "--return-field" || m["-ff"] != "--filter_fields" {
		t.Errorf("OldShortFlags %v", m)
	}
	if m := OldTwoValueFlags(); m["-s"] != "--sort_by" {
		t.Errorf("OldTwoValueFlags %v", m)
	}
	if !slices.Equal(Fields(), []string{"path", "name", "created_at", "external_id"}) {
		t.Errorf("Fields %v", Fields())
	}
}

// search_folders shares the engine: a --return-field name the answer has is on the record, one it
// lacks adds no key.
func TestSearchFoldersReturnField(t *testing.T) {
	rc, _, _ := setup(`{"total_count":1,"folders":[{"path":"p","name":"p","extra_attr":"v"}]}`)
	res, err := parsed(t, "--return-field", "extra_attr,nosuch").Run(rc, nil)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := res.Records[0].Get("extra_attr"); !ok || v != "v" {
		t.Errorf("record %+v", res.Records[0])
	}
	if _, ok := res.Records[0].Get("nosuch"); ok {
		t.Errorf("record %+v has nosuch", res.Records[0])
	}
	// One folder with the field and one without: both carry the key; --fields names it: a key.
	rc, _, _ = setup(`{"total_count":2,"folders":[{"path":"p","extra_attr":"v"},{"path":"q"}]}`)
	rc.Options.Fields, rc.Options.FieldsSet = []string{"path", "nosuch"}, true
	res, err = parsed(t, "--return-field", "extra_attr,nosuch").Run(rc, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range res.Records {
		if _, ok := r.Get("extra_attr"); !ok {
			t.Errorf("record %+v lacks extra_attr", r)
		}
		if v, ok := r.Get("nosuch"); !ok || v != nil {
			t.Errorf("record %+v: nosuch should be a null key", r)
		}
	}
	if got := parsed(t, "--return-field", "extra_attr").RunFields(Fields()); !slices.Contains(got, "extra_attr") {
		t.Errorf("run fields %q", got)
	}
}
