package regen

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// Dummy credentials; none is real. The reference signatures below were made with the same
// secret by the Python SDK's api_sign_request (cloudinary 1.47.0).
const testURL = "cloudinary://123456789012345:abcdefghijklmnopqrstuvwxyz1@demo"

type sent struct {
	method, path string
	query        url.Values
	form         url.Values
	header       http.Header
}

// fakeAPI answers the transformation listing with pages (the last repeats) and each explicit
// call with explicit(form).
type fakeAPI struct {
	mu       sync.Mutex
	reqs     []sent
	pages    []string
	listed   int
	explicit func(form url.Values) (int, string)
}

func (f *fakeAPI) Do(req *http.Request) (*http.Response, error) {
	data, _ := io.ReadAll(req.Body)
	form, _ := url.ParseQuery(string(data))
	f.mu.Lock()
	f.reqs = append(f.reqs, sent{req.Method, req.URL.Path, req.URL.Query(), form, req.Header}) // decoded: "," may be sent as %2C
	var status int
	var body string
	if req.Method == http.MethodGet {
		f.listed++
		status, body = 200, f.pages[min(f.listed, len(f.pages))-1]
		if strings.HasPrefix(body, "404") {
			status, body = 404, `{"error":{"message":"Transformation not found"}}`
		}
	}
	explicit := f.explicit
	f.mu.Unlock()
	if req.Method == http.MethodPost {
		if err := req.Context().Err(); err != nil {
			return nil, err
		}
		status, body = 200, `{"public_id":"x","eager":[{"transformation":"t","secure_url":"https://res.cloudinary.com/demo/image/upload/t/`+form.Get("public_id")+`.jpg"}]}`
		if explicit != nil {
			status, body = explicit(form)
		}
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func (f *fakeAPI) posts() []sent {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []sent
	for _, r := range f.reqs {
		if r.method == http.MethodPost {
			out = append(out, r)
		}
	}
	return out
}

func (f *fakeAPI) gets() []sent {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []sent
	for _, r := range f.reqs {
		if r.method == http.MethodGet {
			out = append(out, r)
		}
	}
	return out
}

const (
	listing3 = `{"name":"c_fill,w_33,h_33","named":false,"used":true,"derived":[` +
		`{"public_id":"dir/a b","resource_type":"image","type":"upload","format":"jpg","id":"1"},` +
		`{"public_id":"v1","resource_type":"video","type":"private","id":"2"},` +
		`{"public_id":"c","resource_type":"image","type":"upload","id":"3"}]}`
	namedPage1 = `{"name":"t_thumb","named":true,"next_cursor":"cur/1","derived":[{"public_id":"p1","resource_type":"image","type":"upload"}]}`
	namedPage2 = `{"name":"t_thumb","named":true,"derived":[{"public_id":"p2","resource_type":"raw","type":"authenticated"}]}`
)

var fixedNow = func() time.Time { return time.Unix(1795000000, 0) }

func setup(pages ...string) (*runctx.Context, *fakeAPI) {
	rc, _, _ := runctx.NewTest("", map[string]string{"CLOUDINARY_URL": testURL})
	api := &fakeAPI{pages: pages}
	rc.HTTP, rc.Now = api, fixedNow
	return rc, api
}

func parsed(t *testing.T, flags ...string) *Options {
	t.Helper()
	o := &Options{}
	fs := pflag.NewFlagSet("regen_derived", pflag.ContinueOnError)
	BindFlags(fs, o)
	if err := fs.Parse(flags); err != nil {
		t.Fatal(err)
	}
	return o
}

func field(it output.ItemOutcome, name string) any {
	for _, f := range it.Fields {
		if f.Name == name {
			return f.Value
		}
	}
	return "absent"
}

func itemIDs(items []output.ItemOutcome) []string {
	var out []string
	for _, it := range items {
		out = append(out, it.ID)
	}
	return out
}

// TestRegenForce: -F regenerates each derived asset, with the old CLI's explicit parameters.
func TestRegenForce(t *testing.T) {
	rc, api := setup(listing3)
	res, err := parsed(t, "-F").Run(rc, []string{"c_fill,w_33,h_33"})
	if err != nil {
		t.Fatal(err)
	}
	gets := api.gets()
	if len(gets) != 1 || gets[0].path != "/v1_1/demo/transformations/c_fill,w_33,h_33" {
		t.Fatalf("listing %+v", gets)
	}
	if gets[0].query.Get("max_results") != "10" || gets[0].query.Has("next_cursor") || !strings.HasPrefix(gets[0].header.Get("Authorization"), "Basic ") {
		t.Errorf("listing query %v", gets[0].query)
	}
	posts := api.posts()
	if len(posts) != 3 {
		t.Fatalf("%d explicit calls", len(posts))
	}
	byID := map[string]sent{}
	for _, p := range posts {
		byID[p.form.Get("public_id")] = p
	}
	v := byID["v1"]
	if v.path != "/v1_1/demo/video/explicit" || v.form.Get("type") != "private" || v.form.Get("eager") != "c_fill,w_33,h_33" ||
		v.form.Get("eager_async") != "0" || v.form.Get("overwrite") != "1" || v.form.Get("invalidate") != "1" ||
		v.form.Has("eager_notification_url") || v.form.Get("api_key") != "123456789012345" || v.header.Get("Authorization") != "" {
		t.Errorf("explicit %s %v", v.path, v.form)
	}
	if byID["dir/a b"].path != "/v1_1/demo/image/explicit" {
		t.Errorf("path %s", byID["dir/a b"].path)
	}
	if res.Kind != output.KindBatch || !slices.Equal(itemIDs(res.Items), []string{"dir/a b", "v1", "c"}) ||
		res.Outcome != "Regenerated 3 derived assets of c_fill,w_33,h_33." || res.Stop != nil || len(res.Warnings) != 0 {
		t.Errorf("result %+v", res)
	}
	for _, it := range res.Items {
		if !it.OK || field(it, FieldAction) != ActionRegenerated || field(it, FieldURL) != "https://res.cloudinary.com/demo/image/upload/t/"+it.ID+".jpg" {
			t.Errorf("item %+v", it)
		}
	}
	if names := output.BatchRecords(res.Items)[0].Names(); !slices.Equal(names, Fields()) {
		t.Errorf("fields %v, declared %v", names, Fields())
	}
}

// TestRegenSignature: the explicit call's signature is the SDK's over every parameter sent.
func TestRegenSignature(t *testing.T) {
	cases := []struct {
		listing, trans string
		flags          []string
		id, want       string
	}{
		{`{"named":true,"derived":[{"public_id":"dir/a b","resource_type":"image","type":"upload"}]}`, "thumb", []string{"-F"},
			"dir/a b", "e3f1fc896475789035d82d7f99e6dcca331842df"},
		{`{"named":false,"derived":[{"public_id":"v1","resource_type":"video","type":"private"}]}`, "c_fill,w_33,h_33",
			[]string{"-F", "--eager_async", "--eager-notification-url", "https://hook.example/x?a=1"}, "v1", "6e073f4e27057d4c204f61b4a4b6ad124cf17606"},
	}
	for _, c := range cases {
		rc, api := setup(c.listing)
		if _, err := parsed(t, c.flags...).Run(rc, []string{c.trans}); err != nil {
			t.Fatal(err)
		}
		p := api.posts()[0].form
		if p.Get("signature") != c.want || p.Get("timestamp") != "1795000000" || p.Get("public_id") != c.id {
			t.Errorf("%s: signature %s over %v", c.trans, p.Get("signature"), p)
		}
	}
}

// TestRegenNamed: the t_ prefix is added only to a named transformation given without it.
func TestRegenNamed(t *testing.T) {
	cases := []struct {
		named       bool
		trans, want string
	}{
		{true, "thumb", "t_thumb"},
		{true, "t_thumb", "t_thumb"},
		{false, "c_fill,w_33", "c_fill,w_33"},
		{false, "thumb", "thumb"},
	}
	for _, c := range cases {
		rc, api := setup(fmt.Sprintf(`{"named":%v,"derived":[{"public_id":"p","resource_type":"image","type":"upload"}]}`, c.named))
		if _, err := parsed(t, "-F").Run(rc, []string{c.trans}); err != nil {
			t.Fatal(err)
		}
		if got := api.posts()[0].form.Get("eager"); got != c.want {
			t.Errorf("%v %s: eager %s", c.named, c.trans, got)
		}
		if g := api.gets()[0].path; g != "/v1_1/demo/transformations/"+c.trans {
			t.Errorf("path %s", g)
		}
	}
	// A chained transformation keeps its slash in the path.
	rc, api := setup(`{"named":false,"derived":[]}`)
	if _, err := parsed(t, "-F").Run(rc, []string{"c_fill,w_1/e_sepia"}); err != nil || !strings.Contains(api.gets()[0].path, "w_1/e_sepia") {
		t.Errorf("chained: %v %s", err, api.gets()[0].path)
	}
}

// TestRegenPaging: without -A only the first -n, with a warning naming -A; with -A every page.
func TestRegenPaging(t *testing.T) {
	rc, api := setup(namedPage1, namedPage2)
	res, err := parsed(t, "-F", "-n", "1").Run(rc, []string{"thumb"})
	if err != nil || len(api.gets()) != 1 || api.gets()[0].query.Get("max_results") != "1" || len(api.posts()) != 1 {
		t.Fatalf("%v %d %d", err, len(api.gets()), len(api.posts()))
	}
	// Singular agreement: not "the first 1 derived asset ... are".
	if len(res.Warnings) != 1 || res.Warnings[0] != "Only the first derived asset of thumb is regenerated; pass -A to regenerate all of them." {
		t.Errorf("warnings %v", res.Warnings)
	}
	// -A: 500 per page, following the cursor.
	rc, stdout, stderr := runctx.NewTest("", map[string]string{"CLOUDINARY_URL": testURL})
	api = &fakeAPI{pages: []string{namedPage1, namedPage2}}
	rc.HTTP = api
	res, err = parsed(t, "-A", "--force").Run(rc, []string{"thumb"})
	gets := api.gets()
	if err != nil || len(gets) != 2 || gets[0].query.Get("max_results") != "500" || gets[1].query.Get("next_cursor") != "cur/1" ||
		!slices.Equal(itemIDs(res.Items), []string{"p1", "p2"}) || len(res.Warnings) != 0 || stdout.Len() != 0 {
		t.Fatalf("-A: %v %+v %+v", err, gets, res)
	}
	paths := []string{api.posts()[0].path, api.posts()[1].path}
	slices.Sort(paths)
	if !slices.Equal(paths, []string{"/v1_1/demo/image/explicit", "/v1_1/demo/raw/explicit"}) {
		t.Errorf("paths %v", paths)
	}
	if !strings.Contains(stderr.String(), "regen.page: pages=2 derived=2") || !strings.Contains(stderr.String(), "regen.item: done=2 total=2") {
		t.Errorf("progress %q", stderr.String())
	}
	// A repeated cursor stops -A before any write.
	rc, api = setup(namedPage1, namedPage1)
	var e *clierr.Error
	if _, err := parsed(t, "-A", "-F").Run(rc, []string{"thumb"}); !errors.As(err, &e) || e.Code != clierr.API || len(api.posts()) != 0 {
		t.Errorf("repeated cursor: %v", err)
	}
}

// TestRegenConfirm: it asks unless -F or --yes; off a terminal it is USAGE with no write.
func TestRegenConfirm(t *testing.T) {
	var e *clierr.Error
	rc, api := setup(listing3)
	_, err := parsed(t).Run(rc, []string{"c_fill,w_33,h_33"})
	if !errors.As(err, &e) || e.Code != clierr.Usage || !strings.Contains(e.Fix, "-F") || !strings.Contains(e.Fix, "--yes") || len(api.posts()) != 0 {
		t.Errorf("non-interactive: %v %d", err, len(api.posts()))
	}
	rc, api = setup(listing3)
	rc.Options.Yes = true
	if res, err := parsed(t).Run(rc, []string{"x"}); err != nil || len(api.posts()) != 3 || len(res.Items) != 3 {
		t.Errorf("--yes: %v", err)
	}
	for _, c := range []struct {
		answer string
		posts  int
	}{{"y\n", 3}, {"n\n", 0}, {"", 0}} {
		rc, _, stderr := runctx.NewTest(c.answer, map[string]string{"CLOUDINARY_URL": testURL})
		api := &fakeAPI{pages: []string{listing3}}
		rc.HTTP, rc.StdinIsTerminal = api, true
		res, err := parsed(t).Run(rc, []string{"c_fill,w_33,h_33"})
		if err != nil || len(api.posts()) != c.posts ||
			!strings.Contains(stderr.String(), "Regenerate 3 derived assets of c_fill,w_33,h_33? Each is generated again and invalidated on the CDN") {
			t.Errorf("%q: %v %d %q", c.answer, err, len(api.posts()), stderr.String())
		}
		if c.posts == 0 && (res.Outcome != "Nothing regenerated." || len(res.Items) != 0) {
			t.Errorf("declined: %+v", res)
		}
	}
	// Dry run: reads the listing, never asks, sends no explicit call.
	rc, api = setup(listing3)
	rc.Options.DryRun = true
	rc.StdinIsTerminal = true
	res, err := parsed(t).Run(rc, []string{"c_fill,w_33,h_33"})
	if err != nil || len(api.gets()) != 1 || len(api.posts()) != 0 || !res.DryRun || len(res.Items) != 3 ||
		field(res.Items[0], FieldAction) != ActionWouldRegenerate || res.Outcome != "Would regenerate 3 derived assets of c_fill,w_33,h_33." {
		t.Errorf("dry run: %v %+v", err, res)
	}
	// Nothing derived: no question, an empty batch.
	rc, _ = setup(`{"named":false,"derived":[]}`)
	if res, err := parsed(t).Run(rc, []string{"x"}); err != nil || len(res.Items) != 0 || !strings.HasPrefix(res.Outcome, "No derived assets use x") {
		t.Errorf("none: %v %+v", err, res)
	}
}

// TestRegenAsync: -ea marks items processing and sends the notification URL.
func TestRegenAsync(t *testing.T) {
	rc, api := setup(listing3)
	api.explicit = func(url.Values) (int, string) {
		return 200, `{"public_id":"x","eager":[{"status":"processing","batch_id":"b"}]}`
	}
	res, err := parsed(t, "-F", "--eager-async", "--eager_notification_url", "https://hook.example/n").Run(rc, []string{"x"})
	if err != nil || res.Outcome != "Regenerated 3 derived assets of x (3 still processing)." {
		t.Fatalf("%v %q", err, res.Outcome)
	}
	p := api.posts()[0].form
	if p.Get("eager_async") != "1" || p.Get("eager_notification_url") != "https://hook.example/n" {
		t.Errorf("form %v", p)
	}
	if it := res.Items[0]; field(it, FieldAction) != ActionProcessing || field(it, FieldURL) != nil {
		t.Errorf("item %+v", it)
	}
	// Without -ea, a pending eager in the answer is processing too.
	rc, api = setup(listing3)
	api.explicit = func(url.Values) (int, string) { return 200, `{"eager":[{"status":"pending"}]}` }
	if res, _ := parsed(t, "-F").Run(rc, []string{"x"}); field(res.Items[0], FieldAction) != ActionProcessing {
		t.Errorf("pending: %+v", res.Items[0])
	}
}

// TestRegenFailures: a failed item makes the run partial; a rate limit stops it.
func TestRegenFailures(t *testing.T) {
	rc, api := setup(listing3)
	api.explicit = func(f url.Values) (int, string) {
		if f.Get("public_id") == "v1" {
			return 400, `{"error":{"message":"Invalid transformation"}}`
		}
		return 200, `{"eager":[{"secure_url":"https://x/y.jpg"}]}`
	}
	res, err := parsed(t, "-F").Run(rc, []string{"x"})
	// A 400 fails again the same way: no retry tip (the summary carries the item's own fix).
	if err != nil || res.Stop != nil || res.Outcome != "Regenerated 2 of 3 derived assets of x; 1 failed." || len(res.Tips) != 0 {
		t.Fatalf("%v %+v", err, res)
	}
	if it := res.Items[1]; it.OK || it.Error == nil || it.Error.Code != string(clierr.API) || !strings.Contains(it.Error.Message, "Invalid transformation") ||
		field(it, FieldAction) != nil || field(it, FieldURL) != nil {
		t.Errorf("failed item %+v %+v", it, it.Error)
	}
	// A 429 (no Retry-After: over the wait cap) on the second item with one worker stops the run.
	rc, api = setup(listing3)
	api.explicit = func(f url.Values) (int, string) {
		if f.Get("public_id") == "v1" {
			return 429, `{"error":{"message":"Rate Limit Exceeded"}}`
		}
		return 200, `{"eager":[{"secure_url":"https://x/y.jpg"}]}`
	}
	res, err = parsed(t, "-F", "-w", "1").Run(rc, []string{"x"})
	if err != nil || res.Stop == nil || res.Stop.Code != clierr.RateLimited || len(api.posts()) != 2 {
		t.Fatalf("stop: %v %+v %d", err, res.Stop, len(api.posts()))
	}
	if !res.Items[0].OK || res.Items[1].Error.Code != string(clierr.RateLimited) || res.Items[2].Error.Code != string(clierr.RateLimited) ||
		res.Items[2].Error.Message != "Not attempted." {
		t.Errorf("items %+v", res.Items)
	}
	// An unknown transformation: NOT_FOUND with a fix naming the listing, nothing written.
	rc, api = setup(listing3)
	api.pages = []string{"404"}
	var e *clierr.Error
	if _, err := parsed(t, "-F").Run(rc, []string{"nope"}); !errors.As(err, &e) || e.Code != clierr.NotFound ||
		!strings.Contains(e.Fix, "cld api transformations list-transformations") || len(api.posts()) != 0 {
		t.Errorf("404: %v", err)
	}
}

// TestRegenCancel: Ctrl-C partway ends the run as CANCELLED.
func TestRegenCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rc, api := setup(listing3)
	rc.Ctx = ctx
	api.explicit = func(f url.Values) (int, string) {
		cancel() // the first call is interrupted: the rest are never started
		return 200, `{}`
	}
	_, err := parsed(t, "-F", "-w", "1").Run(rc, []string{"x"})
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.Cancelled || len(api.posts()) != 1 {
		t.Errorf("%v %d", err, len(api.posts()))
	}
}

// TestRegenUsage: bad flags fail with USAGE before anything is sent.
func TestRegenUsage(t *testing.T) {
	for _, c := range []struct {
		flags []string
		args  []string
	}{
		{[]string{"-w", "0"}, []string{"x"}}, {[]string{"-w", "-3"}, []string{"x"}},
		{[]string{"-n", "0"}, []string{"x"}}, {[]string{"-n", "501"}, []string{"x"}},
		{nil, []string{" "}}, {nil, nil},
	} {
		rc, api := setup(listing3)
		_, err := parsed(t, c.flags...).Run(rc, c.args)
		var e *clierr.Error
		if !errors.As(err, &e) || e.Code != clierr.Usage || e.Fix == "" || len(api.reqs) != 0 {
			t.Errorf("%v %v: %v", c.flags, c.args, err)
		}
	}
	// A zero Options (not bound) uses the defaults.
	rc, api := setup(listing3)
	if _, err := (&Options{Force: true}).Run(rc, []string{"x"}); err != nil || api.gets()[0].query.Get("max_results") != "10" {
		t.Errorf("zero options: %v", err)
	}
}

func TestRegenFlags(t *testing.T) {
	pairs := [][2][]string{
		{{"--eager_notification_url", "u"}, {"--eager-notification-url", "u"}},
		{{"--eager_async"}, {"--eager-async"}},
		{{"--auto_paginate", "--force"}, {"-A", "-F"}},
		{{"--max_results", "5"}, {"-n", "5"}},
		{{"--concurrent_workers", "4"}, {"-w", "4"}},
		{{"--concurrent-workers", "4"}, {"-w", "4"}},
	}
	for _, p := range pairs {
		a, b := parsed(t, p[0]...), parsed(t, p[1]...)
		if fmt.Sprintf("%+v", *a) != fmt.Sprintf("%+v", *b) {
			t.Errorf("%v and %v differ:\n%+v\n%+v", p[0], p[1], *a, *b)
		}
	}
	if o := parsed(t); o.MaxResults != 10 || o.Workers != 30 {
		t.Errorf("defaults %+v", o)
	}
	if m := OldShortFlags(); len(m) != 2 || m["-enu"] != "--eager_notification_url" || m["-ea"] != "--eager_async" {
		t.Errorf("OldShortFlags %v", m)
	}
	fs := pflag.NewFlagSet("r", pflag.ContinueOnError)
	BindFlags(fs, &Options{})
	if fs.ShorthandLookup("w").Name != "concurrent-workers" || !fs.Lookup("concurrent_workers").Hidden || fs.ShorthandLookup("n").Name != "max-results" {
		t.Error("flag letters")
	}
}

// The transformation is a path value; "." and ".." segments and empty ones from
// a leading, trailing or doubled slash are USAGE, and nothing is sent.
func TestRegenRejectsPathSegments(t *testing.T) {
	for _, tr := range []string{"../../resources/image/upload", "..", ".", "a/./b", "/t_thumb", "c_fill//w_1", "t_thumb//", "/"} {
		rc, api := setup(listing3)
		_, err := parsed(t, "-F").Run(rc, []string{tr})
		var e *clierr.Error
		if !errors.As(err, &e) || e.Code != clierr.Usage || e.Fix == "" || len(api.gets())+len(api.posts()) != 0 {
			t.Errorf("%q: %v", tr, err)
		}
	}
	// A chained transformation, and the name the cloud records with one trailing slash.
	for _, tr := range []string{"c_fill,w_100/a_90", "c_fill,w_28,h_22/f_auto/"} {
		rc, _ := setup(listing3)
		if _, err := parsed(t, "-F").Run(rc, []string{tr}); err != nil {
			t.Errorf("%q: %v", tr, err)
		}
	}
}
