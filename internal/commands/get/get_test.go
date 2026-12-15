package get

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets/assetstest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// A dummy key pair; none is real.
const testURL = "cloudinary://123456789012345:abcdefghijklmnopqrstuvwxyz1@demo"

type fakeAPI struct {
	status int
	body   string
	reqs   []*http.Request
}

func (f *fakeAPI) Do(req *http.Request) (*http.Response, error) {
	f.reqs = append(f.reqs, req)
	return &http.Response{StatusCode: f.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(f.body))}, nil
}

func setup(status int, body string) (*runctx.Context, *fakeAPI, func() string) {
	rc, stdout, stderr := runctx.NewTest("", map[string]string{"CLOUDINARY_URL": testURL})
	api := &fakeAPI{status: status, body: body}
	rc.HTTP = api
	return rc, api, func() string { return stdout.String() + stderr.String() }
}

func parsed(t *testing.T, flags ...string) *Options {
	t.Helper()
	o := &Options{}
	fs := pflag.NewFlagSet("get", pflag.ContinueOnError)
	BindFlags(fs, o)
	if err := fs.Parse(flags); err != nil {
		t.Fatal(err)
	}
	return o
}

const assetJSON = `{"asset_id":"x","public_id":"folder/sample","resource_type":"image","type":"upload",` +
	`"format":"jpg","bytes":120253,"width":864,"height":576,"created_at":"2026-11-18T10:00:00Z",` +
	`"asset_folder":"folder","secure_url":"https://res.cloudinary.com/demo/image/upload/v1/folder/sample.jpg","tags":[]}`

func TestGet(t *testing.T) {
	rc, api, streams := setup(200, assetJSON)
	res, err := parsed(t).Run(rc, []string{"folder/sample"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != output.KindObject || res.Object.ID() != "folder/sample" || !slices.Equal(res.Object.Names(), Fields()) {
		t.Fatalf("result %+v", res)
	}
	data, _ := output.JSON(res)
	want := `{"public_id":"folder/sample","resource_type":"image","type":"upload","format":"jpg","bytes":120253,` +
		`"width":864,"height":576,"created_at":"2026-11-18T10:00:00Z","asset_folder":"folder",` +
		`"secure_url":"https://res.cloudinary.com/demo/image/upload/v1/folder/sample.jpg","display_name":null,"asset_id":"x",` +
		`"tags":[],"context":null,"metadata":null,"access_mode":null,"access_control":null,"moderation":null,` +
		`"version":null,"etag":null,"derived":null}` + "\n"
	if string(data) != want {
		t.Errorf("JSON\n got %s\nwant %s", data, want)
	}
	if len(api.reqs) != 1 || api.reqs[0].Method != http.MethodGet ||
		api.reqs[0].URL.EscapedPath() != "/v1_1/demo/resources/image/upload/folder/sample" || api.reqs[0].URL.RawQuery != "" {
		t.Errorf("request %v", api.reqs[0].URL)
	}
	if !strings.HasPrefix(api.reqs[0].Header.Get("Authorization"), "Basic ") {
		t.Error("no basic auth")
	}
	if res.Outcome != "Found folder/sample (image, upload)." || len(res.NextActions) != 1 ||
		res.NextActions[0].Command != "cld url folder/sample" {
		t.Errorf("outcome %q, next %+v", res.Outcome, res.NextActions)
	}
	if streams() != "" {
		t.Errorf("wrote to a stream: %q", streams())
	}
}

func TestGetFlagsAndEscaping(t *testing.T) {
	rc, api, _ := setup(200, `{"public_id":"a b/ünï?x"}`)
	rc.GOOS = "linux" // the next action is written for a POSIX shell (TestGetNextActionOnWindows)
	res, err := parsed(t, "--resource-type", "video", "--type", "private").Run(rc, []string{"a b/ünï?x"})
	if err != nil {
		t.Fatal(err)
	}
	if got := api.reqs[0].URL.EscapedPath(); got != "/v1_1/demo/resources/video/private/a%20b/%C3%BCn%C3%AF%3Fx" {
		t.Errorf("path %s", got)
	}
	if api.reqs[0].URL.RawQuery != "" {
		t.Errorf("query %q", api.reqs[0].URL.RawQuery)
	}
	if got := res.NextActions[0].Command; got != "cld url 'a b/ünï?x' --resource-type video --type private" {
		t.Errorf("next action %q", got)
	}
	// Missing fields stay nil.
	if v, ok := res.Object.Get("bytes"); !ok || v != nil {
		t.Errorf("bytes = %v, %v", v, ok)
	}
}

// On Windows the next action is written for Git Bash, PowerShell and cmd alike: an ID with no
// space is quoted, one with a space (which cmd would split) gets no next action.
func TestGetNextActionOnWindows(t *testing.T) {
	for id, want := range map[string]string{
		"ünï?x":     "cld url 'ünï?x' --resource-type video --type private",
		"a b/ünï?x": "",
	} {
		rc, _, _ := setup(200, `{"public_id":"`+id+`"}`)
		rc.GOOS = "windows"
		res, err := parsed(t, "--resource-type", "video", "--type", "private").Run(rc, []string{id})
		if err != nil {
			t.Fatal(err)
		}
		var got string
		if len(res.NextActions) > 0 {
			got = res.NextActions[0].Command
		}
		if got != want {
			t.Errorf("%q: next action %q, want %q", id, got, want)
		}
	}
}

func TestGetNotFound(t *testing.T) {
	for _, c := range []struct {
		flags []string
		fix   string
	}{
		// Looked for everywhere the flags leave open (the listings answer 404 here: no match).
		{nil, "It was looked for under every resource type and delivery type and not found; check the public ID, or list what exists with: cld ls"},
		{[]string{"--resource-type", "image"}, "It was looked for as image under every delivery type and not found; check the public ID and --resource-type, or list what exists with: cld ls"},
		{[]string{"--type", "upload"}, "It was looked for under every resource type with delivery type upload and not found; check the public ID and --type, or list what exists with: cld ls"},
		// Nothing looked up: today's fix.
		{[]string{"--resource-type", "image", "--type", "upload"}, "Check the public ID, resource type and delivery type; list what exists with: cld ls"},
	} {
		rc, _, streams := setup(404, `{"error":{"message":"Resource not found - nope"}}`)
		_, err := parsed(t, c.flags...).Run(rc, []string{"nope"})
		var e *clierr.Error
		if !errors.As(err, &e) || e.Code != clierr.NotFound {
			t.Fatalf("error %v", err)
		}
		if e.Fix != c.fix || e.APIMessage != "Resource not found - nope" || e.HTTPStatus != 404 {
			t.Errorf("fix %q, api message %q", e.Fix, e.APIMessage)
		}
		if streams() != "" {
			t.Errorf("wrote to a stream")
		}
	}
}

func TestGetFailures(t *testing.T) {
	// Bad arguments and a bad resource type fail before any request.
	for _, c := range []struct {
		flags []string
		args  []string
	}{
		{nil, nil},
		{nil, []string{"a", "b"}},
		{nil, []string{""}},
		{[]string{"--resource-type", "auto"}, []string{"a"}},
	} {
		rc, api, _ := setup(200, assetJSON)
		_, err := parsed(t, c.flags...).Run(rc, c.args)
		var e *clierr.Error
		if !errors.As(err, &e) || e.Code != clierr.Usage || e.Fix == "" || len(api.reqs) != 0 {
			t.Errorf("%v %v: %v, %d requests", c.flags, c.args, err, len(api.reqs))
		}
	}
	// No credentials: AUTH_MISSING, no request.
	rc, _, _ := runctx.NewTest("", nil)
	_, err := parsed(t).Run(rc, []string{"a"})
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.AuthMissing {
		t.Errorf("no credentials: %v", err)
	}
	// 401 passes through.
	rc, _, _ = setup(401, `{"error":{"message":"Invalid api_key"}}`)
	_, err = parsed(t).Run(rc, []string{"a"})
	if !errors.As(err, &e) || e.Code != clierr.AuthInvalid {
		t.Errorf("401: %v", err)
	}
	// A body that is not JSON is API.
	rc, _, _ = setup(200, `<html>`)
	_, err = parsed(t).Run(rc, []string{"a"})
	if !errors.As(err, &e) || e.Code != clierr.API {
		t.Errorf("html: %v", err)
	}
}

func TestGetNonInteractiveDryRun(t *testing.T) {
	// cld get only reads: a dry, non-interactive run sends nothing and returns no data.
	rc, api, _ := setup(200, assetJSON)
	rc.Options.DryRun, rc.Options.NoInput = true, true
	res, err := parsed(t).Run(rc, []string{"folder/sample"})
	if err != nil || len(api.reqs) != 0 || !res.IsEmptyRaw() || !res.DryRun || len(res.Warnings) != 1 || res.Warnings[0] != runctx.ReadOnlyDryRunWarning {
		t.Errorf("%v, %d requests, %+v", err, len(api.reqs), res)
	}
}

// TestGetWrittenValues: the values an agent checks after a write (structured metadata, context,
// tags, display_name and the access settings) are in the record, exactly as the service sent
// them, and the default view shows metadata, tags, context and display_name when present.
func TestGetWrittenValues(t *testing.T) {
	body := `{"asset_id":"a1","public_id":"rnd123","resource_type":"image","type":"upload","format":"png",` +
		`"display_name":"cat","tags":["a","b"],"context":{"custom":{"alt":"A cat"}},` +
		`"metadata":{"sku":"X-1","colors":["red"]},"access_mode":"public",` +
		`"access_control":[{"access_type":"anonymous"}],"moderation":[{"kind":"manual","status":"pending"}],"undeclared":1}`
	rc, _, _ := setup(200, body)
	res, err := parsed(t).Run(rc, []string{"rnd123"})
	if err != nil {
		t.Fatal(err)
	}
	data, _ := output.JSON(res)
	for _, want := range []string{`"metadata":{"colors":["red"],"sku":"X-1"}`, `"context":{"custom":{"alt":"A cat"}}`,
		`"tags":["a","b"]`, `"display_name":"cat"`, `"asset_id":"a1"`, `"access_mode":"public"`,
		`"access_control":[{"access_type":"anonymous"}]`, `"moderation":[{"kind":"manual","status":"pending"}]`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("JSON lacks %s: %s", want, data)
		}
	}
	if strings.Contains(string(data), "undeclared") {
		t.Errorf("an undeclared field is in the record: %s", data)
	}
	defaults := DefaultFields(res.Object)
	if !slices.Equal(defaults[10:], []string{"display_name", "tags", "context", "metadata"}) {
		t.Errorf("defaults %v", defaults)
	}
	// Absent or empty: not in the default view, and no error.
	rc, _, _ = setup(200, assetJSON)
	res, err = parsed(t).Run(rc, []string{"folder/sample"})
	if err != nil || len(DefaultFields(res.Object)) != 10 {
		t.Errorf("%v, defaults %v", err, DefaultFields(res.Object))
	}
}

// TestGetOtherResourceType: an ID that exists as raw is not shown as raw silently: NOT_FOUND
// names the type and gives the command with the flag. With --resource-type given nothing is
// looked up.
//
// The lookup pages (routeAPI pages are one result here; assetstest pages elsewhere).
func TestGetOtherResourceType(t *testing.T) {
	api := &routeAPI{routes: map[string]string{
		"/v1_1/demo/resources/video": `{"resources":[]}`,
		"/v1_1/demo/resources/raw":   `{"resources":[{"public_id":"doc.pdf","resource_type":"raw","type":"upload"}]}`,
	}}
	rc, _, _ := runctx.NewTest("", map[string]string{"CLOUDINARY_URL": testURL})
	rc.HTTP = api
	_, err := parsed(t).Run(rc, []string{"doc.pdf"})
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.NotFound || e.Message != "doc.pdf is not an image; it exists as raw." ||
		e.Fix != "Pass --resource-type raw: cld get --resource-type raw doc.pdf" {
		t.Fatalf("error %+v", err)
	}
	if len(api.reqs) != 3 || api.reqs[1].URL.Query().Get("public_ids[]") != "doc.pdf" {
		t.Errorf("requests %v", api.reqs)
	}
	api.reqs = nil
	_, err = parsed(t, "--resource-type", "image", "--type", "upload").Run(rc, []string{"doc.pdf"})
	if !errors.As(err, &e) || e.Code != clierr.NotFound || len(api.reqs) != 1 {
		t.Errorf("explicit: %v, %d requests", err, len(api.reqs))
	}
}

// routeAPI answers a GET whose path is in routes with 200 and that body, anything else 404.
type routeAPI struct {
	routes map[string]string
	reqs   []*http.Request
}

func (f *routeAPI) Do(req *http.Request) (*http.Response, error) {
	f.reqs = append(f.reqs, req)
	status, body := 404, `{"error":{"message":"Resource not found"}}`
	if b, ok := f.routes[req.URL.EscapedPath()]; ok {
		status, body = 200, b
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

// TestGetPrivatePagedAndLookupFails: an asset of delivery type private is named with --type
// (found through a listing that pages at 1); a lookup that fails leaves NOT_FOUND with a warning;
// a rate limit on it is that error; an interruption is CANCELLED; an ID starting with "-" gets a
// fix that runs.
func TestGetPrivatePagedAndLookupFails(t *testing.T) {
	l := &assetstest.Listing{Exists: map[string]assets.Place{"-p": {ResourceType: "image", Type: "private"}}, PageSize: 1}
	rc, _, _ := runctx.NewTest("", map[string]string{"CLOUDINARY_URL": testURL})
	rc.HTTP = getsOr{l.Answer, 404}
	_, err := parsed(t).Run(rc, []string{"-p"})
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.NotFound ||
		e.Message != "-p is not an image with delivery type upload; it exists as image with delivery type private." ||
		e.Fix != "Pass --type private: cld get --type private -- -p" {
		t.Fatalf("private: %+v", err)
	}
	for _, c := range []struct {
		status int
		code   clierr.Code
		warn   bool
	}{{500, clierr.NotFound, true}, {429, clierr.RateLimited, false}} {
		rc, _, _ = runctx.NewTest("", map[string]string{"CLOUDINARY_URL": testURL})
		rc.HTTP = getsOr{func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: c.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"listing failed"}}`))}, nil
		}, 404}
		_, err = parsed(t).Run(rc, []string{"x"})
		if !errors.As(err, &e) || e.Code != c.code || (len(rc.Warnings()) == 1) != c.warn {
			t.Errorf("%d: %v, warnings %q", c.status, err, rc.Warnings())
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rc, _, _ = runctx.NewTest("", map[string]string{"CLOUDINARY_URL": testURL})
	rc.Ctx = ctx
	rc.HTTP = getsOr{func(*http.Request) (*http.Response, error) { cancel(); return nil, context.Canceled }, 404}
	_, err = parsed(t).Run(rc, []string{"x"})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("cancel: %v", err)
	}
}

// getsOr answers listings by public IDs with list, and the asset's details with status.
type getsOr struct {
	list   func(*http.Request) (*http.Response, error)
	status int
}

func (g getsOr) Do(req *http.Request) (*http.Response, error) {
	if assetstest.Is(req) {
		return g.list(req)
	}
	return &http.Response{StatusCode: g.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"Resource not found"}}`))}, nil
}

// version, etag and derived (the derived versions, as the service lists them by default) are
// in the record: what shows that an edit went live. The default view does not change; a
// derived list cut by the service (derived_next_cursor) gets a tip.
func TestGetVersionEtagDerived(t *testing.T) {
	body := `{"public_id":"s","version":1733000000,"etag":"0f343b0931126a20f133d67c2b018a3b",` +
		`"derived":[{"transformation":"c_fill,w_100","format":"jpg","bytes":3200,"id":"d1",` +
		`"url":"http://res.cloudinary.com/demo/image/upload/c_fill,w_100/v1/s.jpg",` +
		`"secure_url":"https://res.cloudinary.com/demo/image/upload/c_fill,w_100/v1/s.jpg","extra":true}],` +
		`"derived_next_cursor":"dc1"}`
	rc, api, _ := setup(200, body)
	res, err := parsed(t).Run(rc, []string{"s"})
	if err != nil {
		t.Fatal(err)
	}
	data, _ := output.JSON(res)
	for _, want := range []string{`"version":1733000000`, `"etag":"0f343b0931126a20f133d67c2b018a3b"`,
		// Every member as the service sent it (an object's keys print sorted, as tags and context do).
		`"derived":[{"bytes":3200,"extra":true,"format":"jpg","id":"d1",` +
			`"secure_url":"https://res.cloudinary.com/demo/image/upload/c_fill,w_100/v1/s.jpg","transformation":"c_fill,w_100",` +
			`"url":"http://res.cloudinary.com/demo/image/upload/c_fill,w_100/v1/s.jpg"}]`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("JSON %s lacks %s", data, want)
		}
	}
	if strings.Contains(string(data), "derived_next_cursor") {
		t.Errorf("JSON has derived_next_cursor: %s", data)
	}
	for _, n := range []string{FieldVersion, FieldEtag, FieldDerived} {
		if !slices.Contains(Fields(), n) || slices.Contains(DefaultFields(res.Object), n) {
			t.Errorf("%s: fields %q, defaults %q", n, Fields(), DefaultFields(res.Object))
		}
	}
	if api.reqs[0].URL.RawQuery != "" {
		t.Errorf("query %q", api.reqs[0].URL.RawQuery)
	}
	if len(res.Tips) != 1 || !strings.Contains(res.Tips[0], "derived lists only the first") {
		t.Errorf("tips %q", res.Tips)
	}
	// Without derived_next_cursor, no tip.
	rc, _, _ = setup(200, `{"public_id":"s","derived":[]}`)
	res, err = parsed(t).Run(rc, []string{"s"})
	if err != nil || len(res.Tips) != 0 {
		t.Errorf("%v %q", err, res.Tips)
	}
}
