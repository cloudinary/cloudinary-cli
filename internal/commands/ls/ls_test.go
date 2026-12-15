package ls

import (
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/shellword"
)

// A dummy key pair; none is real.
const testURL = "cloudinary://123456789012345:abcdefghijklmnopqrstuvwxyz1@demo"

type answer struct {
	status int
	body   string
	header http.Header
}

// fakeAPI answers requests in order with answers; the last answer repeats.
type fakeAPI struct {
	answers []answer
	reqs    []*http.Request
}

func (f *fakeAPI) Do(req *http.Request) (*http.Response, error) {
	f.reqs = append(f.reqs, req)
	a := f.answers[min(len(f.reqs), len(f.answers))-1]
	h := a.header
	if h == nil {
		h = http.Header{}
	}
	return &http.Response{StatusCode: a.status, Header: h, Body: io.NopCloser(strings.NewReader(a.body))}, nil
}

// setup is a run that follows the Unix rules for the commands it prints (rc.GOOS linux), on
// every machine: the tests here check POSIX quoting; TestWindowsCommands checks Windows'.
func setup(answers ...answer) (*runctx.Context, *fakeAPI, func() string) {
	rc, stdout, stderr := runctx.NewTest("", map[string]string{"CLOUDINARY_URL": testURL})
	rc.GOOS = "linux"
	api := &fakeAPI{answers: answers}
	rc.HTTP = api
	return rc, api, func() string { return stdout.String() + stderr.String() }
}

func parsed(t *testing.T, flags ...string) *Options {
	t.Helper()
	o := &Options{}
	fs := pflag.NewFlagSet("ls", pflag.ContinueOnError)
	BindFlags(fs, o)
	if err := fs.Parse(flags); err != nil {
		t.Fatal(err)
	}
	return o
}

const page1 = `{"resources":[{"public_id":"a","resource_type":"image","type":"upload","bytes":10},` +
	`{"public_id":"dir/b c","resource_type":"image","type":"upload","bytes":20}],"next_cursor":"cur 1/x"}`
const page2 = `{"resources":[{"public_id":"ünï","resource_type":"image","type":"upload","bytes":30}]}`

func ids(res output.Result) []string {
	var out []string
	for _, r := range res.Records {
		out = append(out, r.ID())
	}
	return out
}

func TestOnePage(t *testing.T) {
	rc, api, streams := setup(answer{200, page1, nil})
	res, err := parsed(t).Run(rc, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ids(res), []string{"a", "dir/b c"}) || !slices.Equal(res.Records[0].Names(), Fields()) {
		t.Fatalf("records %v", ids(res))
	}
	if res.Next != nil {
		t.Error("Next set in table mode")
	}
	if res.Outcome != "Listed 2 assets; more are available." {
		t.Errorf("outcome %q", res.Outcome)
	}
	if len(res.NextActions) != 1 || res.NextActions[0].Command != "cld ls --next-cursor 'cur 1/x'" ||
		res.NextActions[0].Kind != output.ActionRun {
		t.Errorf("next actions %+v", res.NextActions)
	}
	r := api.reqs[0]
	if r.URL.Path != "/v1_1/demo/resources/image" || r.URL.RawQuery != "max_results=50" || r.Method != http.MethodGet {
		t.Errorf("request %s %s", r.URL.Path, r.URL.RawQuery)
	}
	if streams() != "" {
		t.Errorf("wrote to a stream")
	}
}

func TestLastPageAndEmpty(t *testing.T) {
	rc, _, _ := setup(answer{200, page2, nil})
	res, err := parsed(t, "-n", "1", "--next-cursor", "abc").Run(rc, nil)
	if err != nil || res.Outcome != "Listed 1 asset." || len(res.NextActions) != 0 {
		t.Errorf("%v %q %+v", err, res.Outcome, res.NextActions)
	}
	rc, api, _ := setup(answer{200, `{"resources":[]}`, nil})
	res, err = parsed(t, "-n", "7", "--next-cursor", "abc").Run(rc, nil)
	if err != nil || res.Outcome != "" || len(res.Records) != 0 || res.Kind != output.KindList {
		t.Errorf("%v %q", err, res.Outcome)
	}
	if q := api.reqs[0].URL.RawQuery; q != "max_results=7&next_cursor=abc" {
		t.Errorf("query %q", q)
	}
}

func TestAllPagesStreamed(t *testing.T) {
	for _, mode := range []string{"ids", "null", "ndjson"} {
		rc, api, _ := setup(answer{200, page1, nil}, answer{200, page2, nil})
		switch mode {
		case "ids":
			rc.Options.IDs = true
		case "null":
			rc.Options.Null = true
		case "ndjson":
			rc.Options.NDJSON = true
		}
		res, err := parsed(t).Run(rc, nil)
		if err != nil || res.Next == nil {
			t.Fatalf("%s: %v, Next %v", mode, err, res.Next != nil)
		}
		next, err := res.Next()
		// The runner reports the last page's outcome, so it counts every page: 2 + 1.
		if err != nil || !slices.Equal(ids(next), []string{"ünï"}) || next.Next != nil || next.Outcome != "Listed 3 assets." {
			t.Errorf("%s: page 2 %v %v %q", mode, err, ids(next), next.Outcome)
		}
		wantSize := "500"
		if mode == "ndjson" {
			wantSize = "50"
		}
		if q := api.reqs[0].URL.Query(); q.Get("max_results") != wantSize {
			t.Errorf("%s: page size %s, want %s", mode, q.Get("max_results"), wantSize)
		}
		if q := api.reqs[1].URL.Query(); q.Get("next_cursor") != "cur 1/x" || q.Get("max_results") != wantSize {
			t.Errorf("%s: second query %v", mode, q)
		}
	}
	// -n given keeps its size with -q.
	rc, api, _ := setup(answer{200, page2, nil})
	rc.Options.IDs = true
	if _, err := parsed(t, "-n", "5").Run(rc, nil); err != nil || api.reqs[0].URL.Query().Get("max_results") != "5" {
		t.Errorf("-n with -q: %v %v", err, api.reqs[0].URL.RawQuery)
	}
}

func TestRateLimitOnSecondPage(t *testing.T) {
	rc, _, _ := setup(answer{200, page1, nil},
		answer{429, `{"error":{"message":"Rate Limit Exceeded"}}`, http.Header{"Retry-After": {"3600"}}})
	rc.Options.IDs = true
	res, err := parsed(t).Run(rc, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = res.Next()
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.RateLimited {
		t.Errorf("page 2: %v", err)
	}
}

func TestFolder(t *testing.T) {
	rc, api, _ := setup(answer{200, `{"resources":[{"public_id":"my folder/x","asset_folder":"my folder"}],"total_count":1,"next_cursor":null}`, nil})
	res, err := parsed(t).Run(rc, []string{"my folder/"})
	if err != nil {
		t.Fatal(err)
	}
	r := api.reqs[0]
	if r.URL.Path != "/v1_1/demo/resources/by_asset_folder" || r.URL.Query().Get("asset_folder") != "my folder" {
		t.Errorf("request %s ? %s", r.URL.Path, r.URL.RawQuery)
	}
	if !slices.Equal(ids(res), []string{"my folder/x"}) || res.Outcome != "Listed 1 asset." || len(res.Warnings) != 0 {
		t.Errorf("%v %q %q", ids(res), res.Outcome, res.Warnings)
	}
}

func TestFolderNextAction(t *testing.T) {
	rc, _, _ := setup(answer{200, `{"resources":[{"public_id":"x"}],"next_cursor":"n2"}`, nil})
	res, err := parsed(t, "-n", "1").Run(rc, []string{"my folder"})
	if err != nil || res.NextActions[0].Command != "cld ls 'my folder' -n 1 --next-cursor n2" {
		t.Errorf("%v %+v", err, res.NextActions)
	}
}

// A folder that does not exist (404) lists nothing, with no warning and no second request; a
// 400 is passed on with a fix pointing at --prefix (no automatic fallback, which used to
// mislabel a missing folder on a dynamic-folder cloud as fixed folder mode).
func TestFolderNotFoundAndBadRequest(t *testing.T) {
	rc, api, _ := setup(answer{404, `{"error":{"message":"Can't find folder with path shop"}}`, nil})
	res, err := parsed(t).Run(rc, []string{"shop"})
	if err != nil || len(api.reqs) != 1 || len(ids(res)) != 0 || res.Outcome != "" || len(res.Warnings) != 0 {
		t.Errorf("404: %v, %d requests, outcome %q, warnings %q", err, len(api.reqs), res.Outcome, res.Warnings)
	}
	rc, api, _ = setup(answer{400, `{"error":{"message":"Unsupported in fixed folder mode"}}`, nil})
	_, err = parsed(t).Run(rc, []string{"my shop"})
	var e *clierr.Error
	if !errors.As(err, &e) || e.HTTPStatus != 400 || len(api.reqs) != 1 ||
		e.Fix != "If this cloud uses fixed folders, list by prefix instead: cld ls --prefix 'my shop/'" {
		t.Errorf("400: %v (%+v), %d requests", err, e, len(api.reqs))
	}
	// Without a folder a 404 is not hidden.
	rc, _, _ = setup(answer{404, `{"error":{"message":"Not found"}}`, nil})
	if _, err := parsed(t).Run(rc, nil); err == nil {
		t.Error("404 without a folder: no error")
	}
}

func TestPrefixTypeTagResourceType(t *testing.T) {
	cases := []struct {
		flags []string
		path  string
		query string
		next  string
	}{
		{[]string{"--prefix", "dir/a b"}, "/v1_1/demo/resources/image/upload", "prefix=dir%2Fa+b&max_results=50",
			"cld ls --prefix 'dir/a b' --next-cursor c"},
		{[]string{"--prefix", "p", "--type", "private", "--resource-type", "raw"}, "/v1_1/demo/resources/raw/private",
			"prefix=p&max_results=50", "cld ls --resource-type raw --type private --prefix p --next-cursor c"},
		{[]string{"--type", "authenticated"}, "/v1_1/demo/resources/image/authenticated", "max_results=50",
			"cld ls --type authenticated --next-cursor c"},
		{[]string{"-t", "on sale", "--resource-type", "video"}, "/v1_1/demo/resources/video/tags/on%20sale", "max_results=50",
			"cld ls --resource-type video --tag 'on sale' --next-cursor c"},
	}
	for _, c := range cases {
		rc, api, _ := setup(answer{200, `{"resources":[{"public_id":"x"}],"next_cursor":"c"}`, nil})
		res, err := parsed(t, c.flags...).Run(rc, nil)
		if err != nil {
			t.Fatalf("%v: %v", c.flags, err)
		}
		if p := api.reqs[0].URL.EscapedPath(); p != c.path || api.reqs[0].URL.RawQuery != c.query {
			t.Errorf("%v: %s ? %s", c.flags, p, api.reqs[0].URL.RawQuery)
		}
		if res.NextActions[0].Command != c.next {
			t.Errorf("%v: next %q", c.flags, res.NextActions[0].Command)
		}
	}
}

func TestUsageErrors(t *testing.T) {
	cases := []struct {
		flags []string
		args  []string
	}{
		{[]string{"-n", "0"}, nil},
		{[]string{"-n", "501"}, nil},
		{[]string{"--resource-type", "auto"}, nil},
		{nil, []string{"a", "b"}},
		{nil, []string{"/"}},
		{[]string{"--prefix", "x"}, []string{"f"}},
		{[]string{"--resource-type", "image"}, []string{"f"}},
		{[]string{"-t", "x", "--prefix", "y"}, nil},
		{[]string{"-t", "x", "--type", "upload"}, nil},
	}
	for _, c := range cases {
		rc, api, _ := setup(answer{200, page1, nil})
		_, err := parsed(t, c.flags...).Run(rc, c.args)
		var e *clierr.Error
		if !errors.As(err, &e) || e.Code != clierr.Usage || e.Fix == "" || len(api.reqs) != 0 {
			t.Errorf("%v %v: %v, %d requests", c.flags, c.args, err, len(api.reqs))
		}
	}
	// Zero Options use the defaults.
	rc, api, _ := setup(answer{200, page2, nil})
	if _, err := (&Options{}).Run(rc, nil); err != nil || api.reqs[0].URL.RawQuery != "max_results=50" {
		t.Errorf("zero options: %v", err)
	}
}

func TestAPIErrors(t *testing.T) {
	rc, _, streams := setup(answer{401, `{"error":{"message":"Invalid api_key 1"}}`, nil})
	_, err := parsed(t).Run(rc, nil)
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.AuthInvalid || e.APIMessage != "Invalid api_key 1" {
		t.Errorf("401: %v", err)
	}
	if streams() != "" {
		t.Error("wrote to a stream")
	}
	// No credentials: AUTH_MISSING in a non-interactive run, no request.
	rc, _, _ = runctx.NewTest("", nil)
	rc.Options.NoInput = true
	if _, err := parsed(t).Run(rc, nil); !errors.As(err, &e) || e.Code != clierr.AuthMissing {
		t.Errorf("no credentials: %v", err)
	}
}

// --fields tags asks the listing for tags (tags=true) and adds tags to each record; without it
// nothing is asked and the records are unchanged. A folder listing cannot return tags: USAGE.
func TestTagsField(t *testing.T) {
	if !slices.Equal(SelectableFields(), append(Fields(), FieldTags)) || slices.Contains(Fields(), FieldTags) ||
		slices.Contains(DefaultFields(), FieldTags) {
		t.Fatalf("fields %q selectable %q defaults %q", Fields(), SelectableFields(), DefaultFields())
	}
	body := `{"resources":[{"public_id":"a","tags":["x","y"]},{"public_id":"b"}]}`
	for _, c := range []struct {
		flags []string
		path  string
	}{
		{nil, "/v1_1/demo/resources/image"},
		{[]string{"--resource-type", "raw", "--prefix", "docs/"}, "/v1_1/demo/resources/raw/upload"},
		{[]string{"-t", "sale"}, "/v1_1/demo/resources/image/tags/sale"},
	} {
		rc, api, _ := setup(answer{200, body, nil})
		rc.Options.Fields, rc.Options.FieldsSet = []string{"public_id", "tags"}, true
		res, err := parsed(t, c.flags...).Run(rc, nil)
		if err != nil {
			t.Fatal(err)
		}
		q := api.reqs[0].URL.Query()
		if api.reqs[0].URL.Path != c.path || q.Get("tags") != "true" {
			t.Errorf("%v: request %v", c.flags, api.reqs[0].URL)
		}
		want := append(Fields(), FieldTags)
		if !slices.Equal(res.Records[0].Names(), want) {
			t.Errorf("%v: names %q", c.flags, res.Records[0].Names())
		}
		if v, _ := res.Records[0].Get(FieldTags); !slices.Equal(toStrings(v), []string{"x", "y"}) {
			t.Errorf("%v: tags %v", c.flags, v)
		}
		if v, ok := res.Records[1].Get(FieldTags); !ok || v != nil {
			t.Errorf("%v: no tags: %v %v", c.flags, v, ok)
		}
	}
	// Not selected (no --fields, another field, or --fields all, which the runner passes as
	// none): nothing asked, no tags field.
	for _, sel := range [][]string{nil, {"public_id", "bytes"}} {
		rc, api, _ := setup(answer{200, body, nil})
		rc.Options.Fields, rc.Options.FieldsSet = sel, sel != nil
		res, err := parsed(t).Run(rc, nil)
		if err != nil || api.reqs[0].URL.Query().Has("tags") || !slices.Equal(res.Records[0].Names(), Fields()) {
			t.Errorf("%v: %v %v %q", sel, err, api.reqs[0].URL, res.Records[0].Names())
		}
	}
	// The folder listing returns tags with tags=true too.
	rc, api, _ := setup(answer{200, body, nil})
	rc.Options.Fields, rc.Options.FieldsSet = []string{"public_id", "tags"}, true
	res, err := parsed(t).Run(rc, []string{"products"})
	if err != nil || len(api.reqs) != 1 || api.reqs[0].URL.Path != "/v1_1/demo/resources/by_asset_folder" ||
		api.reqs[0].URL.Query().Get("tags") != "true" || api.reqs[0].URL.Query().Get("asset_folder") != "products" {
		t.Fatalf("folder with tags: %v %v", err, api.reqs)
	}
	if v, _ := res.Records[0].Get(FieldTags); !slices.Equal(toStrings(v), []string{"x", "y"}) {
		t.Errorf("folder tags %v", v)
	}
}

// With tags asked for, the next-page command carries --fields, so the next page has them too;
// the streaming modes ask for tags on every page.
func TestTagsOnEveryPage(t *testing.T) {
	first := `{"resources":[{"public_id":"a","tags":["x"]}],"next_cursor":"c2"}`
	second := `{"resources":[{"public_id":"b","tags":["y"]}]}`
	rc, api, _ := setup(answer{200, first, nil}, answer{200, second, nil})
	rc.Options.Fields, rc.Options.FieldsSet = []string{"public_id", "tags"}, true
	res, err := parsed(t).Run(rc, nil)
	if err != nil || len(api.reqs) != 1 || len(res.NextActions) != 1 ||
		res.NextActions[0].Command != "cld ls --fields public_id,tags --next-cursor c2" {
		t.Fatalf("%v %+v", err, res.NextActions)
	}
	// Without tags, the next command is as before.
	rc2, _, _ := setup(answer{200, first, nil})
	res2, _ := parsed(t).Run(rc2, nil)
	if res2.NextActions[0].Command != "cld ls --next-cursor c2" {
		t.Errorf("no tags: %q", res2.NextActions[0].Command)
	}
	// Streaming: Next asks for page 2 with tags=true.
	rc, api, _ = setup(answer{200, first, nil}, answer{200, second, nil})
	rc.Options.Fields, rc.Options.FieldsSet, rc.Options.NDJSON = []string{"public_id", "tags"}, true, true
	res, err = parsed(t).Run(rc, nil)
	if err != nil || res.Next == nil {
		t.Fatalf("%v", err)
	}
	next, err := res.Next()
	if err != nil || len(api.reqs) != 2 || api.reqs[1].URL.Query().Get("tags") != "true" ||
		api.reqs[1].URL.Query().Get("next_cursor") != "c2" {
		t.Fatalf("page 2: %v %v", err, api.reqs)
	}
	if v, _ := next.Records[0].Get(FieldTags); !slices.Equal(toStrings(v), []string{"y"}) {
		t.Errorf("page 2 tags %v", v)
	}
}

func toStrings(v any) []string {
	list, _ := v.([]any)
	var out []string
	for _, x := range list {
		s, _ := x.(string)
		out = append(out, s)
	}
	return out
}

// Help says how to list video and raw files.
func TestHelpNamesOtherResourceTypes(t *testing.T) {
	if !strings.Contains(Long, "--resource-type video") || !strings.Contains(Long, "--resource-type raw") ||
		!strings.Contains(Long, "--fields all does not include them") {
		t.Errorf("Long %q", Long)
	}
	if !slices.ContainsFunc(Examples(), func(s string) bool { return strings.Contains(s, "--resource-type raw") }) ||
		!slices.ContainsFunc(Examples(), func(s string) bool { return strings.Contains(s, "tags") }) {
		t.Errorf("examples %q", Examples())
	}
}

// On Windows the commands ls prints are written for Git Bash, PowerShell and cmd alike
// (shellword): a value with a space or one cmd acts on gets no next action, and the folder fixes
// name --prefix in words without the folder; other values are quoted.
func TestWindowsCommands(t *testing.T) {
	win := func(answers ...answer) (*runctx.Context, *fakeAPI) {
		rc, api, _ := setup(answers...)
		rc.GOOS = "windows"
		return rc, api
	}
	// Next page: the cursor, the folder and --fields.
	for _, c := range []struct {
		cursor string
		args   []string
		fields bool
		want   string
	}{
		{"n2", []string{"shop"}, false, "cld ls shop --next-cursor n2"},
		{"n2", []string{"my folder"}, false, ""},
		{"cur 1/x", nil, false, ""},
		{"a&calc", nil, false, ""},
		{"c+1=", nil, false, "cld ls --next-cursor 'c+1='"},
		{"c2", nil, true, "cld ls --fields 'public_id,tags' --next-cursor c2"},
	} {
		rc, _ := win(answer{200, `{"resources":[{"public_id":"x"}],"next_cursor":` + strconv.Quote(c.cursor) + `}`, nil})
		if c.fields {
			rc.Options.Fields, rc.Options.FieldsSet = []string{"public_id", "tags"}, true
		}
		res, err := parsed(t).Run(rc, c.args)
		if err != nil {
			t.Fatal(err)
		}
		var got string
		if len(res.NextActions) > 0 {
			got = res.NextActions[0].Command
		}
		if got != c.want {
			t.Errorf("%q %v: next action %q, want %q", c.cursor, c.args, got, c.want)
		}
	}
	// The fixed-folders fix (a 400 on the folder listing): the folder never in a command.
	for folder, want := range map[string]string{
		"shop":    "If this cloud uses fixed folders, list by prefix instead: cld ls --prefix shop/",
		"my shop": "If this cloud uses fixed folders, list by prefix instead: cld ls with --prefix and the folder (" + shellword.NotShown + ").",
		"a&b":     "If this cloud uses fixed folders, list by prefix instead: cld ls with --prefix and the folder (" + shellword.NotShown + ").",
	} {
		rc, _ := win(answer{400, `{"error":{"message":"bad"}}`, nil})
		_, err := parsed(t).Run(rc, []string{folder})
		var e *clierr.Error
		if !errors.As(err, &e) || e.Fix != want {
			t.Errorf("%q: %v, fix %q, want %q", folder, err, e.Fix, want)
		}
	}
	// A folder with other flags (USAGE before any request): the same.
	for folder, want := range map[string]string{
		"shop":    "Pass either a folder or those flags, for example: cld ls --prefix shop/",
		"my shop": "Pass either a folder or those flags, for example --prefix with the folder (" + shellword.NotShown + ").",
	} {
		rc, _ := win()
		_, err := parsed(t, "--tag", "t").Run(rc, []string{folder})
		var e *clierr.Error
		if !errors.As(err, &e) || e.Fix != want || strings.Contains(e.Fix, "'") {
			t.Errorf("%q with --tag: %v, fix %q, want %q", folder, err, e.Fix, want)
		}
	}
}
