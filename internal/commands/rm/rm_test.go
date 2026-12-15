package rm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// sent is one request the fake received.
type sent struct {
	method, path string
	header       http.Header
	ids          []string
	body         map[string]any
}

// fakeAPI answers each DELETE with reply(n, ids), n counting from 1 over the DELETEs, and each
// GET (the listing by public IDs) with the IDs of exists whose resource type is the path's.
type fakeAPI struct {
	reqs    []sent
	reply   func(n int, ids []string) (int, string)
	exists  map[string]string       // public ID -> resource type (delivery type upload), for the listing
	places  map[string]assets.Place // public ID -> another place, for the listing
	deletes int
	list    *assetstest.Listing
}

// pageSize is the listing's page size in every test: smaller than a batch, so a lookup that does
// not follow next_cursor misses IDs.
const pageSize = 10

// listing is the listing stand-in for exists and places, paging at pageSize.
func (f *fakeAPI) listing() *assetstest.Listing {
	if f.list == nil {
		f.list = &assetstest.Listing{Exists: map[string]assets.Place{}, PageSize: pageSize}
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
		s := sent{method: req.Method, path: req.URL.EscapedPath(), header: req.Header, ids: req.URL.Query()["public_ids[]"]}
		f.reqs = append(f.reqs, s)
		return f.listing().Answer(req)
	}
	data, _ := io.ReadAll(req.Body)
	s := sent{method: req.Method, path: req.URL.EscapedPath(), header: req.Header}
	_ = json.Unmarshal(data, &s.body)
	if list, ok := s.body["public_ids"].([]any); ok {
		for _, v := range list {
			s.ids = append(s.ids, v.(string))
		}
	}
	f.reqs = append(f.reqs, s)
	f.deletes++
	status, body := f.reply(f.deletes, s.ids)
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

// deletedAll answers every ID as deleted, except those in gone (not_found).
func deletedAll(gone ...string) func(int, []string) (int, string) {
	return func(_ int, ids []string) (int, string) {
		m := map[string]string{}
		for _, id := range ids {
			m[id] = "deleted"
			if slices.Contains(gone, id) {
				m[id] = "not_found"
			}
		}
		b, _ := json.Marshal(map[string]any{"deleted": m, "deleted_counts": map[string]any{}, "partial": false})
		return 200, string(b)
	}
}

func setup(stdin string, reply func(int, []string) (int, string)) (*runctx.Context, *fakeAPI, func() string) {
	rc, stdout, _ := runctx.NewTest(stdin, map[string]string{"CLOUDINARY_URL": testURL})
	api := &fakeAPI{reply: reply}
	rc.HTTP = api
	rc.Options.Yes = true
	return rc, api, stdout.String
}

func parsed(t *testing.T, flags ...string) *Options {
	t.Helper()
	o := &Options{}
	fs := pflag.NewFlagSet("rm", pflag.ContinueOnError)
	BindFlags(fs, o)
	if err := fs.Parse(flags); err != nil {
		t.Fatal(err)
	}
	return o
}

// rows returns "id ok result code" per item.
func rows(res output.Result) []string {
	var out []string
	for _, r := range output.BatchRecords(res.Items) {
		id, _ := r.Get("id")
		ok, _ := r.Get("ok")
		result, _ := r.Get("result")
		code := ""
		if e, _ := r.Get("error"); e != nil {
			b, _ := json.Marshal(e)
			var m map[string]string
			_ = json.Unmarshal(b, &m)
			code = m["code"] + ":" + m["message"]
		}
		out = append(out, fmt.Sprintf("%v %v %v %s", id, ok, result, code))
	}
	return out
}

func TestRemoveArgs(t *testing.T) {
	rc, api, stdout := setup("", deletedAll("gone"))
	res, err := parsed(t, "--invalidate").Run(rc, []string{"a b/ü", "gone", "x"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"a b/ü true removed ", "gone true already gone ", "x true removed "}
	if !slices.Equal(rows(res), want) {
		t.Errorf("rows %q", rows(res))
	}
	if res.Kind != output.KindBatch || res.Outcome != "Removed 3 assets from demo (1 already gone)." || res.DryRun {
		t.Errorf("outcome %q", res.Outcome)
	}
	// The delete, then the ID not found as an image/upload is looked up as video and raw, then
	// as image, each with every delivery type (--type was not given either).
	if len(api.reqs) != 4 || api.reqs[0].method != http.MethodDelete || !slices.Equal(api.reqs[3].ids, []string{"gone"}) ||
		!slices.Equal(api.list.Places(), allOtherPlaces) {
		t.Fatalf("requests %+v", api.list.Places())
	}
	api.reqs = api.reqs[:1]
	r := api.reqs[0]
	if r.method != http.MethodDelete || r.path != "/v1_1/demo/resources/image/upload" ||
		!strings.HasPrefix(r.header.Get("Authorization"), "Basic ") || r.header.Get("Content-Type") != "application/json" {
		t.Errorf("request %+v", r)
	}
	if !slices.Equal(r.ids, []string{"a b/ü", "gone", "x"}) || r.body["invalidate"] != true {
		t.Errorf("body %v", r.body)
	}
	if !slices.Equal(Fields(), []string{"id", "ok", "error", "result"}) {
		t.Errorf("fields %v", Fields())
	}
	for _, rec := range output.BatchRecords(res.Items) {
		if !slices.Equal(rec.Names(), Fields()) {
			t.Errorf("record fields %v", rec.Names())
		}
	}
	if stdout() != "" {
		t.Error("wrote to stdout")
	}
}

func TestRemoveStdin(t *testing.T) {
	for _, in := range []string{"a\nb c\r\n\nd/é\n", "a\x00b c\x00d/é\x00"} {
		rc, api, _ := setup(in, deletedAll())
		res, err := parsed(t, "--resource-type", "video", "--type", "private").Run(rc, []string{"-"})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Items) != 3 || !slices.Equal(api.reqs[0].ids, []string{"a", "b c", "d/é"}) ||
			api.reqs[0].path != "/v1_1/demo/resources/video/private" {
			t.Errorf("%q: %v %+v", in, rows(res), api.reqs[0])
		}
		if _, ok := api.reqs[0].body["invalidate"]; ok {
			t.Error("invalidate sent without the flag")
		}
	}
}

func manyIDs(n int) []string {
	ids := make([]string, n)
	for i := range ids {
		ids[i] = fmt.Sprintf("id%03d", i)
	}
	return ids
}

func TestRemoveBatches(t *testing.T) {
	rc, api, _ := setup("", deletedAll())
	res, err := parsed(t).Run(rc, manyIDs(250))
	if err != nil {
		t.Fatal(err)
	}
	if len(api.reqs) != 3 || len(api.reqs[0].ids) != 100 || len(api.reqs[1].ids) != 100 || len(api.reqs[2].ids) != 50 {
		t.Fatalf("%d requests", len(api.reqs))
	}
	if api.reqs[1].ids[0] != "id100" || api.reqs[2].ids[49] != "id249" || len(res.Items) != 250 || res.Items[249].ID != "id249" {
		t.Error("order")
	}
	if res.Outcome != "Removed 250 assets from demo." {
		t.Errorf("outcome %q", res.Outcome)
	}
}

func TestRemoveFailingMiddleBatch(t *testing.T) {
	ok := deletedAll()
	rc, api, _ := setup("", func(n int, ids []string) (int, string) {
		if n == 2 {
			return 500, `{"error":{"message":"boom"}}`
		}
		return ok(n, ids)
	})
	res, err := parsed(t).Run(rc, manyIDs(250))
	if err != nil {
		t.Fatal(err)
	}
	if len(api.reqs) != 3 {
		t.Fatalf("%d requests", len(api.reqs))
	}
	r := rows(res)
	if r[99] != "id099 true removed " || r[100] != "id100 false <nil> API:The API failed (HTTP 500): boom." ||
		r[199] != "id199 false <nil> API:The API failed (HTTP 500): boom." || r[200] != "id200 true removed " {
		t.Errorf("rows %q %q %q %q", r[99], r[100], r[199], r[200])
	}
	if res.Outcome != "Removed 150 of 250 assets from demo; 100 failed." || len(res.Tips) != 1 {
		t.Errorf("outcome %q", res.Outcome)
	}
}

func TestRemoveRateLimitStops(t *testing.T) {
	ok := deletedAll()
	rc, api, _ := setup("", func(n int, ids []string) (int, string) {
		if n == 2 {
			return 429, `{"error":{"message":"Rate Limit Exceeded"}}`
		}
		return ok(n, ids)
	})
	res, err := parsed(t).Run(rc, manyIDs(250))
	if err != nil {
		t.Fatal(err)
	}
	if len(api.reqs) != 2 {
		t.Fatalf("%d requests, want 2", len(api.reqs))
	}
	r := rows(res)
	if len(r) != 250 || r[0] != "id000 true removed " || !strings.HasPrefix(r[100], "id100 false <nil> RATE_LIMITED:") ||
		r[200] != "id200 false <nil> RATE_LIMITED:Not attempted." || r[249] != "id249 false <nil> RATE_LIMITED:Not attempted." {
		t.Errorf("rows %q %q %q", r[0], r[100], r[200])
	}
	if res.Outcome != "Removed 100 of 250 assets from demo; 150 failed." {
		t.Errorf("outcome %q", res.Outcome)
	}
	// The run fails with the rate limit itself (Result.Stop), not PARTIAL.
	if res.Stop == nil || res.Stop.Code != clierr.RateLimited || !strings.Contains(res.Stop.Fix, "continues") {
		t.Errorf("stop %+v", res.Stop)
	}
}

func TestRemoveAuthStopsAtFirstBatch(t *testing.T) {
	rc, api, _ := setup("", func(int, []string) (int, string) { return 401, `{"error":{"message":"Invalid api_key"}}` })
	res, err := parsed(t).Run(rc, manyIDs(150))
	if err != nil || len(api.reqs) != 1 {
		t.Fatalf("%v, %d requests", err, len(api.reqs))
	}
	r := rows(res)
	if !strings.HasPrefix(r[0], "id000 false <nil> AUTH_INVALID:") || r[100] != "id100 false <nil> AUTH_INVALID:Not attempted." {
		t.Errorf("rows %q %q", r[0], r[100])
	}
	if res.Stop == nil || res.Stop.Code != clierr.AuthInvalid || res.Stop.HTTPStatus != 401 {
		t.Errorf("stop %+v", res.Stop)
	}
	// A stop on the only (last) batch is still a stop.
	rc, _, _ = setup("", func(int, []string) (int, string) { return 401, `{"error":{"message":"Invalid api_key"}}` })
	res, _ = parsed(t).Run(rc, []string{"a"})
	if r := rows(res); len(r) != 1 || !strings.HasPrefix(r[0], "a false <nil> AUTH_INVALID:") || res.Stop == nil || res.Stop.Code != clierr.AuthInvalid {
		t.Errorf("one batch: rows %q, stop %+v", r, res.Stop)
	}
}

func TestRemoveUnknownStatus(t *testing.T) {
	rc, _, _ := setup("", func(int, []string) (int, string) {
		return 200, `{"deleted":{"a":"error"},"partial":true}`
	})
	res, err := parsed(t).Run(rc, []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if r := rows(res); r[0] != "a false <nil> API:The service answered error for this ID." ||
		r[1] != "b false <nil> API:The service did not report on this ID." {
		t.Errorf("rows %q", r)
	}
	// A body that is not JSON fails the batch.
	rc, _, _ = setup("", func(int, []string) (int, string) { return 200, `<html>` })
	res, _ = parsed(t).Run(rc, []string{"a"})
	if r := rows(res); !strings.HasPrefix(r[0], "a false <nil> API:") {
		t.Errorf("rows %q", r)
	}
}

func TestRemoveConfirmation(t *testing.T) {
	var e *clierr.Error
	// Non-interactive without --yes: USAGE naming --yes, nothing sent.
	rc, api, _ := setup("", deletedAll())
	rc.Options.Yes = false
	_, err := parsed(t).Run(rc, []string{"a"})
	if !errors.As(err, &e) || e.Code != clierr.Usage || !strings.Contains(e.Fix, "--yes") || len(api.reqs) != 0 {
		t.Errorf("non-interactive: %v, %d requests", err, len(api.reqs))
	}
	// IDs on stdin, on a terminal, without --yes: USAGE before stdin is read.
	rc, api, _ = setup("a\n", deletedAll())
	rc.Options.Yes, rc.StdinIsTerminal = false, true
	_, err = parsed(t).Run(rc, []string{"-"})
	if !errors.As(err, &e) || e.Code != clierr.Usage || !strings.Contains(e.Fix, "--yes") || len(api.reqs) != 0 {
		t.Errorf("stdin: %v", err)
	}
	if b, _ := io.ReadAll(rc.Stdin); string(b) != "a\n" {
		t.Error("stdin was read")
	}
	// On a terminal: the question names the count and the cloud; "y" removes, anything else does not.
	for _, c := range []struct {
		answer string
		reqs   int
	}{{"y\n", 1}, {"n\n", 0}, {"\n", 0}} {
		rc, stdout, stderr := runctx.NewTest(c.answer, map[string]string{"CLOUDINARY_URL": testURL})
		api := &fakeAPI{reply: deletedAll()}
		rc.HTTP, rc.StdinIsTerminal = api, true
		res, err := parsed(t).Run(rc, []string{"a", "b", "c"})
		if err != nil || len(api.reqs) != c.reqs {
			t.Errorf("%q: %v, %d requests", c.answer, err, len(api.reqs))
		}
		if !strings.Contains(stderr.String(), "Remove 3 assets from demo? [y/N]") || stdout.Len() != 0 {
			t.Errorf("prompt %q", stderr.String())
		}
		if c.reqs == 0 && (res.Outcome != "Nothing removed." || len(res.Items) != 0) {
			t.Errorf("declined: %+v", res)
		}
	}
}

func TestRemoveDryRun(t *testing.T) {
	rc, api, _ := setup("a\nb\n", deletedAll())
	rc.Options.Yes, rc.Options.DryRun, rc.Options.NoInput = false, true, true
	res, err := parsed(t, "--resource-type", "image", "--type", "upload").Run(rc, []string{"-"})
	if err != nil {
		t.Fatal(err)
	}
	if len(api.reqs) != 0 || !res.DryRun || res.Kind != output.KindBatch || res.Outcome != "Would remove 2 assets." ||
		!slices.Equal(rows(res), []string{"a true would remove ", "b true would remove "}) {
		t.Errorf("%d requests, %+v", len(api.reqs), res)
	}
}

func TestRemoveUsage(t *testing.T) {
	for _, c := range []struct {
		flags, args []string
	}{
		{nil, nil},
		{nil, []string{"a", "-"}},
		{[]string{"--resource-type", "auto"}, []string{"a"}},
	} {
		rc, api, _ := setup("", deletedAll())
		_, err := parsed(t, c.flags...).Run(rc, c.args)
		var e *clierr.Error
		if !errors.As(err, &e) || e.Code != clierr.Usage || e.Fix == "" || len(api.reqs) != 0 {
			t.Errorf("%v %v: %v", c.flags, c.args, err)
		}
	}
	// No credentials: AUTH_MISSING before anything is sent.
	rc, _, _ := runctx.NewTest("", nil)
	rc.Options.Yes = true
	_, err := parsed(t).Run(rc, []string{"a"})
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.AuthMissing {
		t.Errorf("no credentials: %v", err)
	}
}

func TestRemoveCancelled(t *testing.T) {
	// Ctrl-C while the first batch is answered: the run ends as cancelled (the runner reports
	// CANCELLED, exit 130) after a progress event saying how far it got; no more requests.
	ok := deletedAll()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rc, api, _ := setup("", func(n int, ids []string) (int, string) {
		cancel()
		return ok(n, ids)
	})
	rc.Ctx = ctx
	res, err := parsed(t).Run(rc, manyIDs(150))
	if !isCancelled(err, "Interrupted after 100 of 150.") || len(api.reqs) != 1 || len(res.Items) != 0 {
		t.Fatalf("%v, %d requests, %d items", err, len(api.reqs), len(res.Items))
	}
	if got := rc.Stderr.(*bytes.Buffer).String(); got != "rm.batch: done=100 total=150\nrm.cancelled: done=100 total=150\n" {
		t.Errorf("progress %q", got)
	}
	// Cancelled before the first request: nothing is sent.
	rc, api, _ = setup("", ok)
	rc.Ctx = ctx
	if _, err := parsed(t).Run(rc, []string{"a"}); !isCancelled(err, "Interrupted after 0 of 1.") || len(api.reqs) != 0 {
		t.Errorf("%v, %d requests", err, len(api.reqs))
	}
}

// isCancelled reports whether err is CANCELLED with message msg (how far the run got).
func isCancelled(err error, msg string) bool {
	var e *clierr.Error
	return errors.As(err, &e) && e.Code == clierr.Cancelled && e.Message == msg
}

// allOtherPlaces are the listings an ID not found as image/upload is looked up with, in order,
// when neither --resource-type nor --type is given.
// Each resource type is listed once with every delivery type (Type ""): the other resource
// types first, then image itself.
var allOtherPlaces = []assets.Place{{ResourceType: "video"}, {ResourceType: "raw"}, {ResourceType: "image"}}

// TestRemoveOtherResourceType is the reported case: IDs that exist as raw or video are not
// "already gone" when --resource-type is not given. They fail with NOT_FOUND naming the type
// and the flag, the run is PARTIAL, and the outcome counts them as failed only.
func TestRemoveOtherResourceType(t *testing.T) {
	ids := []string{"img1", "doc.docx", "img2", "clip", "gone"}
	exists := map[string]string{"img1": "image", "img2": "image", "doc.docx": "raw", "clip": "video"}
	rc, api, _ := setup("", deletedAll("doc.docx", "clip", "gone"))
	api.exists = exists
	res, err := parsed(t).Run(rc, ids)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"img1 true removed ",
		"doc.docx false <nil> NOT_FOUND:doc.docx is not an image; it exists as raw. Pass --resource-type raw.",
		"img2 true removed ",
		"clip false <nil> NOT_FOUND:clip is not an image; it exists as video. Pass --resource-type video.",
		"gone true already gone ",
	}
	if !slices.Equal(rows(res), want) {
		t.Errorf("rows\n%q\nwant\n%q", rows(res), want)
	}
	if res.Outcome != "Removed 3 of 5 assets from demo (1 already gone); 2 failed." {
		t.Errorf("outcome %q", res.Outcome)
	}
	wantTips := []string{
		"1 ID exists as video and was left alone: run it again with --resource-type video.",
		"1 ID exists as raw and was left alone: run it again with --resource-type raw.",
	}
	if !slices.Equal(res.Tips, wantTips) {
		t.Errorf("tips %q", res.Tips)
	}
	// One DELETE, then one listing per resource type: video for the three missing, raw for the
	// two still missing after it, then image (every delivery type) for the one left.
	if api.deletes != 1 || len(api.reqs) != 4 || !slices.Equal(api.reqs[1].ids, []string{"doc.docx", "clip", "gone"}) ||
		!slices.Equal(api.reqs[2].ids, []string{"doc.docx", "gone"}) || !slices.Equal(api.list.Places(), allOtherPlaces) {
		t.Errorf("requests %+v", api.list.Places())
	}

	// The same IDs in a dry run: the same outcome, read with listings only (image first).
	rc, api, _ = setup("", deletedAll())
	api.exists = exists
	rc.Options.DryRun = true
	res, err = parsed(t).Run(rc, ids)
	if err != nil {
		t.Fatal(err)
	}
	wantDry := slices.Clone(want)
	wantDry[0], wantDry[2] = "img1 true would remove ", "img2 true would remove "
	if !slices.Equal(rows(res), wantDry) || !res.DryRun || res.Outcome != "Would remove 3 of 5 assets (1 already gone); 2 failed." {
		t.Errorf("dry run rows %q, outcome %q", rows(res), res.Outcome)
	}
	if api.deletes != 0 || len(api.reqs) != 4 || api.list.Calls[0].Place != (assets.Place{ResourceType: "image", Type: "upload"}) ||
		!slices.Equal(api.reqs[0].ids, ids) || api.list.Calls[0].MaxResults != "5" {
		t.Errorf("dry run requests %+v", api.list.Calls)
	}

	// With --resource-type and --type given, nothing is looked up: today's behaviour.
	rc, api, _ = setup("", deletedAll("doc.docx"))
	api.exists = exists
	res, _ = parsed(t, "--resource-type", "image", "--type", "upload").Run(rc, []string{"doc.docx"})
	if len(api.reqs) != 1 || rows(res)[0] != "doc.docx true already gone " {
		t.Errorf("explicit type: %d requests, rows %q", len(api.reqs), rows(res))
	}
}

// TestRemoveOtherTypeLookupBatches: many missing IDs from stdin are looked up 100 per listing,
// per resource type, only for the IDs still missing, every page followed (the fake pages at 10).
// Every ID is checked, whatever the count: those found nowhere are "already gone".
func TestRemoveOtherTypeLookupBatches(t *testing.T) {
	ids := manyIDs(250)
	exists := map[string]string{}
	for _, id := range ids[:120] {
		exists[id] = "video"
	}
	rc, api, _ := setup(strings.Join(ids, "\n"), func(_ int, batch []string) (int, string) {
		return deletedAll(batch...)(0, batch) // none is an image
	})
	api.exists = exists
	res, err := parsed(t).Run(rc, []string{"-"})
	if err != nil {
		t.Fatal(err)
	}
	var gets []int
	for _, r := range api.reqs {
		if r.method == http.MethodGet {
			gets = append(gets, len(r.ids))
		}
	}
	// video: the first 100 (all videos) over 10 pages, the next 100 (20 videos) over 2, the last
	// 50 in 1; raw: the 130 left, 100 and 30; image (every delivery type): the same 130.
	want := []int{100, 100, 100, 100, 100, 100, 100, 100, 100, 100, 100, 100, 50, 100, 30, 100, 30}
	if !slices.Equal(gets, want) || api.deletes != 3 {
		t.Errorf("listings %v, %d deletes", gets, api.deletes)
	}
	if res.Outcome != "Removed 130 of 250 assets from demo (130 already gone); 120 failed." {
		t.Errorf("outcome %q", res.Outcome)
	}
	r := rows(res)
	if r[0] != "id000 false <nil> NOT_FOUND:id000 is not an image; it exists as video. Pass --resource-type video." ||
		r[120] != "id120 true already gone " || r[249] != "id249 true already gone " {
		t.Errorf("rows %q %q %q", r[0], r[120], r[249])
	}
	if len(res.Warnings) != 0 || len(res.Tips) != 1 || !strings.Contains(res.Tips[0], "--resource-type video") {
		t.Errorf("warnings %q, tips %q", res.Warnings, res.Tips)
	}
}

// TestRemoveRerunIsSafe: removing many IDs that are already gone, without --type, is a success
// at any size: every ID is checked, none is reported failed.
func TestRemoveRerunIsSafe(t *testing.T) {
	ids := manyIDs(250)
	rc, api, _ := setup(strings.Join(ids, "\n"), func(_ int, batch []string) (int, string) {
		return deletedAll(batch...)(0, batch)
	})
	res, err := parsed(t).Run(rc, []string{"-"})
	if err != nil || failed(res.Items) != 0 || res.Outcome != "Removed 250 assets from demo (250 already gone)." || len(res.Tips) != 0 {
		t.Fatalf("%v, outcome %q, tips %q", err, res.Outcome, res.Tips)
	}
	// 3 deletes, then 3 listings (100, 100, 50) per resource type: no ID twice per listing.
	if len(api.reqs) != 12 || len(api.list.Calls) != 9 {
		t.Errorf("%d requests, %d listings", len(api.reqs), len(api.list.Calls))
	}
}

// TestRemoveAllPrivate: 250 IDs that all exist as image/private all fail naming private; the
// generic retry tip is not given (the per-type tip says what to do).
func TestRemoveAllPrivate(t *testing.T) {
	ids := manyIDs(250)
	rc, api, _ := setup(strings.Join(ids, "\n"), func(_ int, batch []string) (int, string) {
		return deletedAll(batch...)(0, batch)
	})
	api.places = map[string]assets.Place{}
	for _, id := range ids {
		api.places[id] = assets.Place{ResourceType: "image", Type: "private"}
	}
	res, err := parsed(t).Run(rc, []string{"-"})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows(res) {
		if !strings.HasSuffix(r, "it exists as image with delivery type private. Pass --type private.") {
			t.Fatalf("row %q", r)
		}
	}
	if len(res.Tips) != 1 || !strings.Contains(res.Tips[0], "250 IDs exist as image with delivery type private") {
		t.Errorf("tips %q", res.Tips)
	}
}

// TestRemoveOtherTypeLookupFails: an ID is never reported gone unchecked.
func TestRemoveOtherTypeLookupFails(t *testing.T) {
	rc, api, _ := setup("", deletedAll("a"))
	api.exists = map[string]string{}
	rc.HTTP = failingGets{api}
	res, err := parsed(t).Run(rc, []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	r := rows(res)
	if r[1] != "b true removed " || !strings.HasPrefix(r[0], "a false <nil> API:Not found as an image with delivery type upload; could not check the other types:") {
		t.Errorf("rows %q", r)
	}
}

// failingGets answers every GET with HTTP 500.
type failingGets struct{ *fakeAPI }

func (f failingGets) Do(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodGet {
		return &http.Response{StatusCode: 500, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"boom"}}`))}, nil
	}
	return f.fakeAPI.Do(req)
}

// TestRemoveRawPaged: 30 IDs that all exist as raw, a listing that pages at
// 10. None is reported gone: every page is followed.
func TestRemoveRawPaged(t *testing.T) {
	ids := manyIDs(30)
	rc, api, _ := setup("", deletedAll(ids...))
	api.exists = map[string]string{}
	for _, id := range ids {
		api.exists[id] = "raw"
	}
	res, err := parsed(t).Run(rc, ids)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows(res) {
		if !strings.Contains(r, "NOT_FOUND:") || !strings.Contains(r, "it exists as raw") {
			t.Errorf("row %q", r)
		}
	}
	if res.Outcome != "Removed 0 of 30 assets from demo; 30 failed." {
		t.Errorf("outcome %q", res.Outcome)
	}
	// video: 1 listing; raw: 3 pages of 10; no delivery-type lookups (all found).
	if len(api.list.Calls) != 4 || api.list.Calls[1].MaxResults != "30" {
		t.Errorf("listings %+v", api.list.Calls)
	}
}

// TestRemovePrivate: an ID that exists as image with delivery type private is not "already
// gone": it fails naming the delivery type and --type.
func TestRemovePrivate(t *testing.T) {
	rc, api, _ := setup("", deletedAll("priv"))
	api.places = map[string]assets.Place{"priv": {ResourceType: "image", Type: "private"}}
	res, err := parsed(t).Run(rc, []string{"priv"})
	if err != nil {
		t.Fatal(err)
	}
	want := "priv false <nil> NOT_FOUND:priv is not an image with delivery type upload; it exists as image with delivery type private. Pass --type private."
	if r := rows(res); r[0] != want {
		t.Errorf("rows %q", r)
	}
	if len(res.Tips) != 1 || !strings.Contains(res.Tips[0], "--type private") {
		t.Errorf("tips %q", res.Tips)
	}
	// With --type given, the delivery types are not searched: today's "already gone".
	rc, api, _ = setup("", deletedAll("priv"))
	api.places = map[string]assets.Place{"priv": {ResourceType: "image", Type: "private"}}
	res, _ = parsed(t, "--type", "upload").Run(rc, []string{"priv"})
	if r := rows(res); r[0] != "priv true already gone " || len(api.list.Calls) != 2 {
		t.Errorf("--type given: rows %q, %d listings", r, len(api.list.Calls))
	}
}

// TestRemoveInterruptedDuringLookup: Ctrl-C while the IDs not found are looked up: the run is
// CANCELLED and counts the IDs the deletes already handled, not 0.
func TestRemoveInterruptedDuringLookup(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rc, api, _ := setup("", deletedAll("c"))
	rc.Ctx = ctx
	rc.HTTP = cancelOnGet{api, cancel}
	res, err := parsed(t).Run(rc, []string{"a", "b", "c"})
	if !isCancelled(err, "Interrupted after 3 of 3.") || len(res.Items) != 0 || api.deletes != 1 {
		t.Errorf("%v, %d deletes", err, api.deletes)
	}
}

// cancelOnGet cancels the run when a listing is sent, before it is answered.
type cancelOnGet struct {
	*fakeAPI
	cancel func()
}

func (c cancelOnGet) Do(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodGet {
		c.cancel()
		return nil, context.Canceled
	}
	return c.fakeAPI.Do(req)
}

// TestRemoveLookupRateLimited: a rate limit on the lookup stops the run as one on a delete does:
// the run fails RATE_LIMITED (Result.Stop), and the ID it was for is not reported gone.
func TestRemoveLookupRateLimited(t *testing.T) {
	for _, status := range []int{429, 401} {
		rc, api, _ := setup("", deletedAll("b"))
		rc.HTTP = statusGets{api, status}
		res, err := parsed(t).Run(rc, []string{"a", "b"})
		if err != nil {
			t.Fatal(err)
		}
		r := rows(res)
		if r[0] != "a true removed " || strings.Contains(r[1], "already gone") || res.Stop == nil {
			t.Errorf("%d: rows %q, stop %+v", status, r, res.Stop)
		}
		want := map[int]clierr.Code{429: clierr.RateLimited, 401: clierr.AuthInvalid}[status]
		if res.Stop.Code != want || !strings.Contains(r[1], string(want)+":") {
			t.Errorf("%d: stop %s, row %q", status, res.Stop.Code, r[1])
		}
	}
}

// statusGets answers every GET with status.
type statusGets struct {
	*fakeAPI
	status int
}

func (f statusGets) Do(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodGet {
		return &http.Response{StatusCode: f.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"no"}}`))}, nil
	}
	return f.fakeAPI.Do(req)
}

// TestRemoveDryRunUnreachable: a dry run that cannot reach the service to look IDs up still
// prints the plan, every ID "would remove", with a warning; rejected credentials still fail it.
func TestRemoveDryRunUnreachable(t *testing.T) {
	rc, api, _ := setup("", deletedAll())
	rc.Options.DryRun = true
	rc.HTTP = unreachableGets{api}
	res, err := parsed(t).Run(rc, []string{"a", "b"})
	if err != nil || !res.DryRun || res.Outcome != "Would remove 2 assets." ||
		!slices.Equal(rows(res), []string{"a true would remove ", "b true would remove "}) ||
		len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "Could not reach the service") {
		t.Errorf("%v, %+v", err, res)
	}
	rc, api, _ = setup("", deletedAll())
	rc.Options.DryRun = true
	rc.HTTP = statusGets{api, 401}
	_, err = parsed(t).Run(rc, []string{"a"})
	if e := (*clierr.Error)(nil); !errors.As(err, &e) || e.Code != clierr.AuthInvalid {
		t.Errorf("401: %v", err)
	}
}

// unreachableGets fails every GET as an unreachable network does.
type unreachableGets struct{ *fakeAPI }

func (f unreachableGets) Do(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodGet {
		return nil, errors.New("dial tcp: connection refused")
	}
	return f.fakeAPI.Do(req)
}

// TestRemoveLookup414Everywhere: a service that answers 414 to every listing costs one request
// per halving per resource type (100, 50, 25, 12, 6, 3, 1), then that listing stops; no ID is
// reported gone, and no generic retry tip is given.
func TestRemoveLookup414Everywhere(t *testing.T) {
	ids := manyIDs(100)
	rc, api, _ := setup("", deletedAll(ids...))
	api.listing().Status = http.StatusRequestURITooLong
	res, err := parsed(t).Run(rc, ids)
	if err != nil {
		t.Fatal(err)
	}
	if len(api.list.Calls) != 21 || failed(res.Items) != 100 || len(res.Tips) != 0 {
		t.Errorf("%d listings, %d failed, tips %q", len(api.list.Calls), failed(res.Items), res.Tips)
	}
	if r := rows(res)[99]; !strings.HasPrefix(r, "id099 false <nil> API:Not found as an image with delivery type upload; could not check the other types:") {
		t.Errorf("row %q", r)
	}
}
