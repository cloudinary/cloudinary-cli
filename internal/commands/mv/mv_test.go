package mv

import (
	"bytes"
	"context"
	"crypto/sha1" //nolint:gosec // the Upload API's default signature algorithm
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets/assetstest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// A dummy key pair; none is real.
const (
	testURL    = "cloudinary://123456789012345:abcdefghijklmnopqrstuvwxyz1@demo"
	testSecret = "abcdefghijklmnopqrstuvwxyz1"
)

type sent struct {
	method, path string
	header       http.Header
	raw          string
}

func (s sent) form() url.Values { v, _ := url.ParseQuery(s.raw); return v }

// fakeAPI answers each POST with reply(n, s), n counting from 1 over the POSTs, and each GET
// (the listing by public IDs) with the IDs of exists whose resource type is the path's.
type fakeAPI struct {
	reqs   []sent
	reply  func(n int, s sent) (int, string)
	exists map[string]string       // public ID -> resource type (delivery type upload), for the listing
	places map[string]assets.Place // public ID -> another place, for the listing
	posts  int
	list   *assetstest.Listing
}

// listing is the listing stand-in for exists and places, paging at 10 (smaller than a batch).
func (f *fakeAPI) listing() *assetstest.Listing {
	if f.list == nil {
		f.list = &assetstest.Listing{Exists: map[string]assets.Place{}, PageSize: 10}
		for id, rt := range f.exists {
			f.list.Exists[id] = assets.Place{ResourceType: rt, Type: "upload"}
		}
		for id, p := range f.places {
			f.list.Exists[id] = p
		}
	}
	return f.list
}

func (f *fakeAPI) Do(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodGet {
		s := sent{method: req.Method, path: req.URL.EscapedPath(), header: req.Header, raw: req.URL.RawQuery}
		f.reqs = append(f.reqs, s)
		return f.listing().Answer(req)
	}
	data, _ := io.ReadAll(req.Body)
	s := sent{method: req.Method, path: req.URL.EscapedPath(), header: req.Header, raw: string(data)}
	f.reqs = append(f.reqs, s)
	f.posts++
	status, body := f.reply(f.posts, s)
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

// setup's run prints commands for a POSIX shell (rc.GOOS linux) on every machine: the tests
// here check that quoting; TestRenameNextActionOnWindows checks Windows'.
func setup(stdin string, reply func(int, sent) (int, string)) (*runctx.Context, *fakeAPI, func() string) {
	rc, stdout, _ := runctx.NewTest(stdin, map[string]string{"CLOUDINARY_URL": testURL})
	rc.GOOS = "linux"
	api := &fakeAPI{reply: reply}
	rc.HTTP = api
	rc.Now = func() time.Time { return time.Unix(1700000000, 0) }
	return rc, api, stdout.String
}

func okAnswer(int, sent) (int, string) { return 200, `{"public_id":"new/b c","asset_folder":"f"}` }

func parsed(t *testing.T, flags ...string) *Options {
	t.Helper()
	o := &Options{}
	fs := pflag.NewFlagSet("mv", pflag.ContinueOnError)
	BindFlags(fs, o)
	if err := fs.Parse(flags); err != nil {
		t.Fatal(err)
	}
	return o
}

func rows(res output.Result) []string {
	var out []string
	for _, r := range output.BatchRecords(res.Items) {
		id, _ := r.Get("id")
		ok, _ := r.Get("ok")
		result, _ := r.Get("result")
		to, _ := r.Get("to")
		code := ""
		if e, _ := r.Get("error"); e != nil {
			b, _ := json.Marshal(e)
			var m map[string]string
			_ = json.Unmarshal(b, &m)
			code = m["code"] + ":" + m["message"]
		}
		out = append(out, fmt.Sprintf("%v %v %v %v %s", id, ok, result, to, code))
	}
	return out
}

func checkSignature(t *testing.T, form url.Values) {
	t.Helper()
	var pairs []string
	for k, v := range form {
		if k == "signature" || k == "api_key" {
			continue
		}
		pairs = append(pairs, k+"="+strings.Join(v, ","))
	}
	sort.Strings(pairs)
	sum := sha1.Sum([]byte(strings.Join(pairs, "&") + testSecret)) //nolint:gosec
	if form.Get("signature") != hex.EncodeToString(sum[:]) {
		t.Errorf("signature over %v", pairs)
	}
}

func TestRename(t *testing.T) {
	rc, api, stdout := setup("", okAnswer)
	res, err := parsed(t).Run(rc, []string{"old/a ü", "new/b c"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rows(res), []string{"old/a ü true renamed new/b c "}) || res.Outcome != "Renamed old/a ü to new/b c." {
		t.Errorf("rows %q, outcome %q", rows(res), res.Outcome)
	}
	if len(res.NextActions) != 1 || res.NextActions[0].Command != "cld get 'new/b c'" {
		t.Errorf("next %+v", res.NextActions)
	}
	r := api.reqs[0]
	f := r.form()
	if len(api.reqs) != 1 || r.method != http.MethodPost || r.path != "/v1_1/demo/image/rename" ||
		f.Get("from_public_id") != "old/a ü" || f.Get("to_public_id") != "new/b c" || f.Get("type") != "upload" ||
		f.Has("overwrite") || f.Has("invalidate") || f.Has("to_type") {
		t.Errorf("request %s %s %v", r.method, r.path, f)
	}
	checkSignature(t, f)
	if stdout() != "" {
		t.Error("wrote to stdout")
	}
	for _, rec := range output.BatchRecords(res.Items) {
		if !slices.Equal(rec.Names(), Fields()) {
			t.Errorf("fields %v", rec.Names())
		}
	}
}

func TestRenameFlags(t *testing.T) {
	rc, api, _ := setup("", okAnswer)
	rc.Options.Yes = true
	_, err := parsed(t, "--resource-type", "raw", "--type", "private", "--to-type", "upload", "--overwrite", "--invalidate").
		Run(rc, []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	f := api.reqs[0].form()
	if api.reqs[0].path != "/v1_1/demo/raw/rename" || f.Get("type") != "private" || f.Get("to_type") != "upload" ||
		f.Get("overwrite") != "1" || f.Get("invalidate") != "1" {
		t.Errorf("form %v", f)
	}
	checkSignature(t, f)
}

func TestRenameConflictAndNotFound(t *testing.T) {
	rc, _, _ := setup("", func(int, sent) (int, string) {
		return 409, `{"error":{"message":"to_public_id b already exists"}}`
	})
	_, err := parsed(t).Run(rc, []string{"a", "b"})
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.Conflict || e.Fix != "Pass --overwrite to replace b, or choose another public ID." ||
		e.APIMessage != "to_public_id b already exists" || e.Message != "An asset b already exists: to_public_id b already exists." {
		t.Errorf("conflict: %v / %+v", err, e)
	}
	// What the service answers : 400, code API, the fix names --overwrite.
	rc, _, _ = setup("", func(int, sent) (int, string) {
		return 400, `{"error":{"message":"to_public_id b already exists"}}`
	})
	_, err = parsed(t).Run(rc, []string{"a", "b"})
	// The message keeps the server's, which the fix refers to.
	if !errors.As(err, &e) || e.Code != clierr.API || e.HTTPStatus != 400 || e.APIMessage != "to_public_id b already exists" ||
		e.Message != "The service refused to rename a to b (HTTP 400): to_public_id b already exists." ||
		e.Fix != "If b already exists, pass --overwrite to replace it, or choose another public ID; otherwise correct what the server message names." {
		t.Errorf("400: %v / %+v", err, e)
	}
	// With --overwrite a 400 keeps the generic fix.
	rc, _, _ = setup("", func(int, sent) (int, string) { return 400, `{"error":{"message":"bad"}}` })
	rc.Options.Yes = true
	_, err = parsed(t, "--overwrite").Run(rc, []string{"a", "b"})
	if !errors.As(err, &e) || strings.Contains(e.Fix, "--overwrite") {
		t.Errorf("400 with --overwrite: %+v", e)
	}
	rc, _, _ = setup("", func(int, sent) (int, string) { return 404, `{"error":{"message":"Resource not found - a"}}` })
	_, err = parsed(t).Run(rc, []string{"a", "b"})
	if !errors.As(err, &e) || e.Code != clierr.NotFound || !strings.Contains(e.Fix, "cld ls") {
		t.Errorf("not found: %v", err)
	}
}

func TestRenameOverwriteConfirmation(t *testing.T) {
	var e *clierr.Error
	// Non-interactive without --yes: USAGE naming --yes, nothing sent.
	rc, api, _ := setup("", okAnswer)
	_, err := parsed(t, "--overwrite").Run(rc, []string{"a", "b"})
	if !errors.As(err, &e) || e.Code != clierr.Usage || !strings.Contains(e.Fix, "--yes") || len(api.reqs) != 0 {
		t.Errorf("non-interactive: %v", err)
	}
	// On a terminal: the question names the destination.
	for _, c := range []struct {
		answer string
		reqs   int
	}{{"yes\n", 1}, {"no\n", 0}} {
		rc, _, stderr := runctx.NewTest(c.answer, map[string]string{"CLOUDINARY_URL": testURL})
		api := &fakeAPI{reply: okAnswer}
		rc.HTTP, rc.StdinIsTerminal = api, true
		res, err := parsed(t, "--overwrite").Run(rc, []string{"a", "b"})
		if err != nil || len(api.reqs) != c.reqs || !strings.Contains(stderr.String(), "Replace b with a if it exists? [y/N]") {
			t.Errorf("%q: %v, %d requests, %q", c.answer, err, len(api.reqs), stderr.String())
		}
		if c.reqs == 0 && res.Outcome != "Nothing renamed." {
			t.Errorf("declined: %q", res.Outcome)
		}
	}
	// Without --overwrite nothing is asked, even off a terminal.
	rc, api, _ = setup("", okAnswer)
	rc.Options.NoInput = true
	if _, err := parsed(t).Run(rc, []string{"a", "b"}); err != nil || len(api.reqs) != 1 {
		t.Errorf("plain rename: %v", err)
	}
}

func TestRenameDryRun(t *testing.T) {
	rc, api, _ := setup("", okAnswer)
	rc.Options.DryRun, rc.Options.NoInput = true, true
	res, err := parsed(t, "--overwrite", "--resource-type", "image", "--type", "upload").Run(rc, []string{"a", "b"})
	if err != nil || len(api.reqs) != 0 || !res.DryRun || res.Outcome != "Would rename a to b." ||
		!slices.Equal(rows(res), []string{"a true would rename b "}) {
		t.Errorf("%v, %d requests, %+v", err, len(api.reqs), res)
	}
}

func TestMoveToFolder(t *testing.T) {
	rc, api, _ := setup("x\ny/z ü\n", func(n int, s sent) (int, string) {
		if strings.HasSuffix(s.path, "/missing") {
			return 404, `{"error":{"message":"Resource not found - missing"}}`
		}
		return 200, `{"public_id":"x","asset_folder":"f/sub"}`
	})
	res, err := parsed(t, "--folder", "/f/sub/").Run(rc, []string{"-"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rows(res), []string{"x true moved f/sub ", "y/z ü true moved f/sub "}) || res.Outcome != "Moved 2 assets to f/sub." {
		t.Errorf("rows %q, outcome %q", rows(res), res.Outcome)
	}
	r := api.reqs[1]
	if len(api.reqs) != 2 || r.method != http.MethodPost || r.path != "/v1_1/demo/resources/image/upload/y/z%20%C3%BC" ||
		r.raw != `{"asset_folder":"f/sub"}` || !strings.HasPrefix(r.header.Get("Authorization"), "Basic ") {
		t.Errorf("request %+v", r)
	}
	// A missing asset fails its item only.
	rc, api, _ = setup("", func(n int, s sent) (int, string) {
		if strings.HasSuffix(s.path, "/missing") {
			return 404, `{"error":{"message":"Resource not found - missing"}}`
		}
		return 200, `{}`
	})
	res, err = parsed(t, "--folder", "f", "--type", "private", "--resource-type", "video").Run(rc, []string{"a", "missing", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if r := rows(res); len(api.reqs) != 3 || r[1] != "missing false <nil> f NOT_FOUND:No video asset with delivery type private has this public ID." ||
		r[2] != "b true moved f " || api.reqs[0].path != "/v1_1/demo/resources/video/private/a" {
		t.Errorf("rows %q", r)
	}
	if res.Outcome != "Moved 2 of 3 assets to f; 1 failed." {
		t.Errorf("outcome %q", res.Outcome)
	}
	// The root folder (the service answers with the asset folder it set: the root's is "").
	rc, api, _ = setup("", func(int, sent) (int, string) { return 200, `{"public_id":"a","asset_folder":""}` })
	res, _ = parsed(t, "--folder", "/").Run(rc, []string{"a"})
	if api.reqs[0].raw != `{"asset_folder":""}` || res.Outcome != "Moved 1 asset to the root folder." {
		t.Errorf("root: %s %q", api.reqs[0].raw, res.Outcome)
	}
}

func TestMoveStops(t *testing.T) {
	rc, api, _ := setup("", func(n int, s sent) (int, string) {
		if n == 2 {
			return 429, `{"error":{"message":"Rate Limit Exceeded"}}`
		}
		return 200, `{}`
	})
	res, _ := parsed(t, "--folder", "f").Run(rc, []string{"a", "b", "c"})
	if r := rows(res); len(api.reqs) != 2 || r[0] != "a true moved f " || !strings.HasPrefix(r[1], "b false <nil> f RATE_LIMITED:") ||
		r[2] != "c false <nil> f RATE_LIMITED:Not attempted." || res.Stop == nil || res.Stop.Code != clierr.RateLimited {
		t.Errorf("rows %q", r)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rc, api, _ = setup("", func(int, sent) (int, string) { cancel(); return 200, `{"public_id":"a"}` })
	rc.Ctx = ctx
	res, err := parsed(t, "--folder", "f").Run(rc, []string{"a", "b"})
	if !isCancelled(err, "Interrupted after 1 of 2.") || len(api.reqs) != 1 || len(res.Items) != 0 {
		t.Errorf("cancel: %v, %d requests, %d items", err, len(api.reqs), len(res.Items))
	}
	if got := rc.Stderr.(*bytes.Buffer).String(); got != "mv.moved: done=1 total=2\nmv.cancelled: done=1 total=2\n" {
		t.Errorf("progress %q", got)
	}
}

func TestMoveDryRun(t *testing.T) {
	rc, api, _ := setup("a\nb\n", okAnswer)
	rc.Options.DryRun = true
	res, err := parsed(t, "--folder", "f", "--resource-type", "image", "--type", "upload").Run(rc, []string{"-"})
	if err != nil || len(api.reqs) != 0 || !res.DryRun || res.Outcome != "Would move 2 assets to f." ||
		!slices.Equal(rows(res), []string{"a true would move f ", "b true would move f "}) {
		t.Errorf("%v, %+v", err, res)
	}
}

func TestMoveUsage(t *testing.T) {
	for _, c := range []struct {
		flags, args []string
	}{
		{nil, nil},
		{nil, []string{"a"}},
		{nil, []string{"a", "b", "c"}},
		{nil, []string{"-", "b"}},
		{nil, []string{"a", "a"}},
		{[]string{"--folder", ""}, []string{"a"}},
		{[]string{"--folder", "f", "--overwrite"}, []string{"a"}},
		{[]string{"--folder", "f", "--to-type", "private"}, []string{"a"}},
		{[]string{"--folder", "f"}, nil},
		{[]string{"--folder", "f"}, []string{"a", "-"}},
		{[]string{"--resource-type", "auto"}, []string{"a", "b"}},
	} {
		rc, api, _ := setup("", okAnswer)
		rc.Options.Yes = true
		_, err := parsed(t, c.flags...).Run(rc, c.args)
		var e *clierr.Error
		if !errors.As(err, &e) || e.Code != clierr.Usage || e.Fix == "" || len(api.reqs) != 0 {
			t.Errorf("%v %v: %v", c.flags, c.args, err)
		}
	}
	// Same ID with another delivery type is a real change.
	rc, api, _ := setup("", okAnswer)
	if _, err := parsed(t, "--to-type", "private").Run(rc, []string{"a", "a"}); err != nil || len(api.reqs) != 1 {
		t.Errorf("to-type: %v", err)
	}
}

// isCancelled reports whether err is CANCELLED with message msg (how far the run got).
func isCancelled(err error, msg string) bool {
	var e *clierr.Error
	return errors.As(err, &e) && e.Code == clierr.Cancelled && e.Message == msg
}

// TestMoveChecksTheAnswer: a 200 that is not a JSON object (a proxy's HTML page), or that names
// another asset folder, fails that item with API instead of reporting it moved.
func TestMoveChecksTheAnswer(t *testing.T) {
	rc, api, _ := setup("", func(n int, s sent) (int, string) {
		switch n {
		case 1:
			return 200, "<html><body>Proxy says hi</body></html>"
		case 2:
			return 200, `{"public_id":"b","asset_folder":"elsewhere"}`
		}
		return 200, `{"public_id":"c","asset_folder":"f/"}`
	})
	res, err := parsed(t, "--folder", "f").Run(rc, []string{"a", "b", "c"})
	if err != nil || len(api.reqs) != 3 || res.Stop != nil {
		t.Fatalf("%v, %d requests, stop %+v", err, len(api.reqs), res.Stop)
	}
	r := rows(res)
	if !strings.HasPrefix(r[0], "a false <nil> f API:") || r[1] != `b false <nil> f API:The service answered with asset folder "elsewhere", not "f".` ||
		r[2] != "c true moved f " {
		t.Errorf("rows %q", r)
	}
	if res.Outcome != "Moved 1 of 3 assets to f; 2 failed." {
		t.Errorf("outcome %q", res.Outcome)
	}
}

// TestRenameOtherResourceType: a rename of an ID that exists as raw fails NOT_FOUND naming the
// type and giving the command with the flag, in a real run (after the 404) and in a dry run.
func TestRenameOtherResourceType(t *testing.T) {
	exists := map[string]string{"doc.pdf": "raw"}
	rc, api, _ := setup("", func(int, sent) (int, string) { return 404, `{"error":{"message":"Resource not found - doc.pdf"}}` })
	api.exists = exists
	_, err := parsed(t).Run(rc, []string{"doc.pdf", "new.pdf"})
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.NotFound || e.Message != "doc.pdf is not an image; it exists as raw." ||
		e.Fix != "Pass --resource-type raw: cld mv --resource-type raw doc.pdf new.pdf" {
		t.Fatalf("error %+v", err)
	}
	if len(api.reqs) != 3 || api.reqs[1].path != "/v1_1/demo/resources/video" || api.reqs[2].path != "/v1_1/demo/resources/raw" {
		t.Errorf("requests %+v", api.list.Places())
	}
	// Dry run: the same error, from listings only.
	rc, api, _ = setup("", okAnswer)
	api.exists = exists
	rc.Options.DryRun = true
	_, err = parsed(t).Run(rc, []string{"doc.pdf", "new.pdf"})
	if !errors.As(err, &e) || e.Code != clierr.NotFound || !strings.Contains(e.Fix, "--resource-type raw") || api.posts != 0 {
		t.Errorf("dry run: %v, %d posts", err, api.posts)
	}
	// Dry run of an image that exists: would rename, one listing.
	rc, api, _ = setup("", okAnswer)
	api.exists = map[string]string{"a": "image"}
	rc.Options.DryRun = true
	res, err := parsed(t).Run(rc, []string{"a", "b"})
	if err != nil || len(api.reqs) != 1 || res.Outcome != "Would rename a to b." {
		t.Errorf("dry run image: %v, %d requests, %q", err, len(api.reqs), res.Outcome)
	}
	// Found nowhere: today's NOT_FOUND, with a fix saying where it was looked for.
	rc, api, _ = setup("", okAnswer)
	rc.Options.DryRun = true
	_, err = parsed(t).Run(rc, []string{"a", "b"})
	if !errors.As(err, &e) || e.Code != clierr.NotFound || e.Message != "No image asset a with delivery type upload." || api.posts != 0 ||
		!strings.HasPrefix(e.Fix, "It was looked for under every resource type and delivery type and not found") {
		t.Errorf("dry run nowhere: %+v, %d posts", err, api.posts)
	}
}

// TestMoveOtherResourceType: moving IDs that exist as video fails them naming the type; the
// others move. A dry run reports the same. Moved IDs with another path prefix get one tip.
func TestMoveOtherResourceType(t *testing.T) {
	exists := map[string]string{"old/a": "image", "clip": "video"}
	reply := func(_ int, s sent) (int, string) {
		if strings.HasSuffix(s.path, "/clip") || strings.HasSuffix(s.path, "/nope") {
			return 404, `{"error":{"message":"Resource not found"}}`
		}
		return 200, `{"asset_folder":"new"}`
	}
	rc, api, _ := setup("", reply)
	api.exists = exists
	res, err := parsed(t, "--folder", "new").Run(rc, []string{"old/a", "clip", "nope"})
	if err != nil {
		t.Fatal(err)
	}
	r := rows(res)
	if r[0] != "old/a true moved new " || r[1] != "clip false <nil> new NOT_FOUND:clip is not an image; it exists as video. Pass --resource-type video." ||
		!strings.HasPrefix(r[2], "nope false <nil> new NOT_FOUND:") {
		t.Errorf("rows %q", r)
	}
	if res.Outcome != "Moved 1 of 3 assets to new; 2 failed." {
		t.Errorf("outcome %q", res.Outcome)
	}
	// No generic retry tip: clip's tip says what to do, and a retry cannot find nope.
	wantTips := []string{
		"1 ID exists as video and was left alone: run it again with --resource-type video.",
		"Public IDs keep their path: old/a is now in asset folder new, but its public ID still starts with old/. " +
			"To change a public ID, rename it: cld mv <public_id> <new_public_id>",
	}
	if !slices.Equal(res.Tips, wantTips) {
		t.Errorf("tips %q", res.Tips)
	}
	// Three POSTs, then the two 404s looked up: video (both), raw (nope only), then image with
	// every delivery type (nope only).
	if api.posts != 3 || len(api.reqs) != 6 {
		t.Errorf("%d posts, %d requests", api.posts, len(api.reqs))
	}

	// A dry run says what the move would do: never that old/a "is now" in new (an agent read
	// that as done and ran the dry run again).
	wantDryTips := []string{
		wantTips[0],
		"Public IDs keep their path: old/a would be in asset folder new, but its public ID would still start with old/. " +
			"To change a public ID, rename it: cld mv <public_id> <new_public_id>",
	}
	rc, api, _ = setup("", reply)
	api.exists = exists
	rc.Options.DryRun = true
	res, err = parsed(t, "--folder", "new").Run(rc, []string{"old/a", "clip", "nope"})
	if err != nil {
		t.Fatal(err)
	}
	r = rows(res)
	if r[0] != "old/a true would move new " || r[1] != "clip false <nil> new NOT_FOUND:clip is not an image; it exists as video. Pass --resource-type video." ||
		r[2] != "nope false <nil> new NOT_FOUND:No image asset with delivery type upload has this public ID." ||
		res.Outcome != "Would move 1 of 3 assets to new; 2 failed." || api.posts != 0 || !res.DryRun || !slices.Equal(res.Tips, wantDryTips) {
		t.Errorf("dry run rows %q, outcome %q, tips %q, %d posts", r, res.Outcome, res.Tips, api.posts)
	}
}

func TestPrefixTip(t *testing.T) {
	for _, c := range []struct {
		ids    []string
		folder string
		tip    bool
	}{
		{[]string{"a", "b"}, "new", false},
		{[]string{"new/a"}, "new", false},
		{[]string{"new/a", "x/b"}, "new", true},
		{[]string{"x/b"}, "", true},
	} {
		for _, dry := range []bool{false, true} {
			got := prefixTip(c.ids, c.folder, dry)
			if (got != "") != c.tip {
				t.Errorf("%v %q: %q", c.ids, c.folder, got)
			}
			if got != "" && strings.Contains(got, "is now") == dry {
				t.Errorf("dry %v: %q", dry, got)
			}
		}
	}
}

// TestMoveFolderPagedPrivateAndStops: the lookup follows every page (15 raw IDs, pages of 10);
// an ID that exists as image/private names --type private; a rate limit on the lookup stops the
// run with that error.
func TestMoveFolderPagedPrivateAndStops(t *testing.T) {
	notThere := func(_ int, s sent) (int, string) { return 404, `{"error":{"message":"Resource not found"}}` }
	var ids []string
	rc, api, _ := setup("", notThere)
	api.exists, api.places = map[string]string{}, map[string]assets.Place{"priv": {ResourceType: "image", Type: "private"}}
	for i := range 15 {
		id := fmt.Sprintf("r%02d", i)
		ids = append(ids, id)
		api.exists[id] = "raw"
	}
	res, err := parsed(t, "--folder", "f").Run(rc, append(ids, "priv"))
	if err != nil {
		t.Fatal(err)
	}
	r := rows(res)
	for _, row := range r[:15] {
		if !strings.Contains(row, "it exists as raw. Pass --resource-type raw.") {
			t.Errorf("row %q", row)
		}
	}
	if !strings.Contains(r[15], "it exists as image with delivery type private. Pass --type private.") {
		t.Errorf("row %q", r[15])
	}

	rc, api, _ = setup("", notThere)
	rc.HTTP = getsWith{api, func() (*http.Response, error) {
		return &http.Response{StatusCode: 429, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"Rate Limit Exceeded"}}`))}, nil
	}}
	res, err = parsed(t, "--folder", "f").Run(rc, []string{"a"})
	if err != nil || res.Stop == nil || res.Stop.Code != clierr.RateLimited || !strings.HasPrefix(rows(res)[0], "a false <nil> f RATE_LIMITED:") {
		t.Errorf("rate limit: %v, %+v, %q", err, res.Stop, rows(res))
	}

	// Interrupted during the lookup: CANCELLED, counting the moves already sent.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rc, api, _ = setup("", notThere)
	rc.Ctx = ctx
	rc.HTTP = getsWith{api, func() (*http.Response, error) { cancel(); return nil, context.Canceled }}
	_, err = parsed(t, "--folder", "f").Run(rc, []string{"a", "b"})
	if !isCancelled(err, "Interrupted after 2 of 2.") {
		t.Errorf("cancel: %v", err)
	}
}

// TestRenameLookupFailsOrInterrupted: a lookup that fails leaves the rename's NOT_FOUND with a
// warning saying why; an interruption during it is CANCELLED, not NOT_FOUND; an ID that starts
// with "-" gets a fix that runs.
func TestRenameLookupFailsOrInterrupted(t *testing.T) {
	notThere := func(_ int, s sent) (int, string) { return 404, `{"error":{"message":"Resource not found"}}` }
	rc, api, _ := setup("", notThere)
	rc.HTTP = getsWith{api, func() (*http.Response, error) {
		return &http.Response{StatusCode: 500, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"boom"}}`))}, nil
	}}
	_, err := parsed(t).Run(rc, []string{"a", "b"})
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.NotFound || len(rc.Warnings()) != 1 ||
		!strings.Contains(rc.Warnings()[0], "Could not check whether a exists as another resource or delivery type") {
		t.Errorf("%v, warnings %q", err, rc.Warnings())
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rc, api, _ = setup("", notThere)
	rc.Ctx = ctx
	rc.HTTP = getsWith{api, func() (*http.Response, error) { cancel(); return nil, context.Canceled }}
	_, err = parsed(t).Run(rc, []string{"a", "b"})
	if errors.As(err, &e) && e.Code == clierr.NotFound || !errors.Is(err, context.Canceled) {
		t.Errorf("cancel: %v", err)
	}
	rc, api, _ = setup("", notThere)
	api.exists = map[string]string{"-x": "raw"}
	_, err = parsed(t).Run(rc, []string{"-x", "y"})
	if !errors.As(err, &e) || e.Fix != "Pass --resource-type raw: cld mv --resource-type raw -- -x y" {
		t.Errorf("dash: %+v", err)
	}
}

// TestMoveDryRunUnreachable: a dry run that cannot reach the service prints the plan with a
// warning instead of failing.
func TestMoveDryRunUnreachable(t *testing.T) {
	rc, api, _ := setup("", okAnswer)
	rc.Options.DryRun = true
	rc.HTTP = getsWith{api, func() (*http.Response, error) { return nil, errors.New("dial tcp: connection refused") }}
	res, err := parsed(t, "--folder", "f").Run(rc, []string{"a"})
	if err != nil || !res.DryRun || res.Outcome != "Would move 1 asset to f." || len(res.Warnings) != 1 {
		t.Errorf("folder: %v, %+v", err, res)
	}
	res, err = parsed(t).Run(rc, []string{"a", "b"})
	if err != nil || !res.DryRun || res.Outcome != "Would rename a to b." || len(res.Warnings) != 1 {
		t.Errorf("rename: %v, %+v", err, res)
	}
}

// getsWith answers every GET with answer.
type getsWith struct {
	*fakeAPI
	answer func() (*http.Response, error)
}

func (g getsWith) Do(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodGet {
		return g.answer()
	}
	return g.fakeAPI.Do(req)
}

// On Windows the next action is written for Git Bash, PowerShell and cmd alike (shellword): a
// new public ID with a space (cmd would split it) or one cmd acts on leaves it out.
func TestRenameNextActionOnWindows(t *testing.T) {
	for to, want := range map[string]string{"new/b-c": "cld get new/b-c", "new/ü": "cld get 'new/ü'", "new/b c": "", "a&calc": ""} {
		answer := func(int, sent) (int, string) {
			return 200, `{"public_id":` + strconv.Quote(to) + `,"asset_folder":"f"}`
		}
		rc, _, _ := setup("", answer)
		rc.GOOS = "windows"
		res, err := parsed(t).Run(rc, []string{"old/a", to})
		if err != nil {
			t.Fatal(err)
		}
		var got string
		if len(res.NextActions) > 0 {
			got = res.NextActions[0].Command
		}
		if got != want {
			t.Errorf("%q: next action %q, want %q", to, got, want)
		}
	}
}
