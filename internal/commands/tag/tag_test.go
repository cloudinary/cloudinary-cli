package tag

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
	form         url.Values
}

func (s sent) ids() []string { return s.form["public_ids[]"] }

// fakeAPI answers each POST with reply(n, ids), n counting from 1 over the POSTs, and each GET
// (the listing by public IDs) with the IDs of exists whose resource type is the path's.
type fakeAPI struct {
	reqs   []sent
	reply  func(n int, ids []string) (int, string)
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
		s := sent{method: req.Method, path: req.URL.EscapedPath(), header: req.Header, form: req.URL.Query()}
		f.reqs = append(f.reqs, s)
		return f.listing().Answer(req)
	}
	data, _ := io.ReadAll(req.Body)
	form, _ := url.ParseQuery(string(data))
	s := sent{method: req.Method, path: req.URL.EscapedPath(), header: req.Header, form: form}
	f.reqs = append(f.reqs, s)
	f.posts++
	status, body := f.reply(f.posts, s.ids())
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

// updatedAll answers every ID as updated, except those in skip.
func updatedAll(skip ...string) func(int, []string) (int, string) {
	return func(_ int, ids []string) (int, string) {
		out := []string{}
		for _, id := range ids {
			if !slices.Contains(skip, id) {
				out = append(out, id)
			}
		}
		b, _ := json.Marshal(map[string]any{"public_ids": out})
		return 200, string(b)
	}
}

func setup(stdin string, reply func(int, []string) (int, string)) (*runctx.Context, *fakeAPI, func() string) {
	rc, stdout, _ := runctx.NewTest(stdin, map[string]string{"CLOUDINARY_URL": testURL})
	api := &fakeAPI{reply: reply}
	rc.HTTP = api
	rc.Now = func() time.Time { return time.Unix(1700000000, 0) }
	return rc, api, stdout.String
}

func parsed(t *testing.T, flags ...string) *Options {
	t.Helper()
	o := &Options{}
	fs := pflag.NewFlagSet("tag", pflag.ContinueOnError)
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

// checkSignature recomputes the SHA-1 signature over every field sent but signature, api_key,
// file, resource_type and cloud_name, as the SDK does.
func checkSignature(t *testing.T, form url.Values) {
	t.Helper()
	var pairs []string
	for k, v := range form {
		switch k {
		case "signature", "api_key", "file", "resource_type", "cloud_name":
			continue
		}
		pairs = append(pairs, strings.TrimSuffix(k, "[]")+"="+strings.Join(v, ","))
	}
	sort.Strings(pairs)
	sum := sha1.Sum([]byte(strings.Join(pairs, "&") + testSecret)) //nolint:gosec
	if got := form.Get("signature"); got != hex.EncodeToString(sum[:]) {
		t.Errorf("signature %s over %v", got, pairs)
	}
	if form.Get("api_key") != "123456789012345" || form.Get("timestamp") != "1700000000" {
		t.Errorf("api_key/timestamp %v", form)
	}
}

func TestTagAdd(t *testing.T) {
	rc, api, stdout := setup("", updatedAll("had"))
	res, err := parsed(t).Run(rc, []string{"add", "summer sale", "a b/ü", "had", "c"})
	if err != nil {
		t.Fatal(err)
	}
	// An ID left out of the answer has no such asset (live: only missing IDs are left out).
	if !slices.Equal(rows(res), []string{"a b/ü true added ",
		"had false <nil> NOT_FOUND:No image asset with delivery type upload has this public ID.", "c true added "}) {
		t.Errorf("rows %q", rows(res))
	}
	// "had" was looked up everywhere and is not there: no tip about other types, and no retry
	// tip (a retry cannot find it).
	if res.Outcome != "Added tag summer sale to 2 of 3 assets; 1 failed." || len(res.Warnings) != 0 || len(res.Tips) != 0 {
		t.Errorf("outcome %q, warnings %v, tips %v", res.Outcome, res.Warnings, res.Tips)
	}
	// "had" looked up as video, raw and image, each with every delivery type.
	if len(api.reqs) != 4 || api.reqs[1].path != "/v1_1/demo/resources/video" || !slices.Equal(api.reqs[3].ids(), []string{"had"}) {
		t.Errorf("lookups %+v", api.list.Places())
	}
	api.reqs = api.reqs[:1]
	r := api.reqs[0]
	if len(api.reqs) != 1 || r.method != http.MethodPost || r.path != "/v1_1/demo/image/tags" ||
		r.header.Get("Content-Type") != "application/x-www-form-urlencoded" || r.header.Get("Authorization") != "" {
		t.Errorf("request %+v", r)
	}
	if r.form.Get("tag") != "summer sale" || r.form.Get("command") != "add" || r.form.Get("type") != "upload" ||
		!slices.Equal(r.ids(), []string{"a b/ü", "had", "c"}) {
		t.Errorf("form %v", r.form)
	}
	checkSignature(t, r.form)
	if stdout() != "" {
		t.Error("wrote to stdout")
	}
	for _, rec := range output.BatchRecords(res.Items) {
		if !slices.Equal(rec.Names(), Fields()) {
			t.Errorf("fields %v", rec.Names())
		}
	}
}

func TestTagRemoveStdin(t *testing.T) {
	for _, action := range []string{"rm", "remove"} {
		rc, api, _ := setup("a\x00b\x00", updatedAll())
		res, err := parsed(t, "--resource-type", "video", "--type", "private").Run(rc, []string{action, "old", "-"})
		if err != nil {
			t.Fatal(err)
		}
		r := api.reqs[0]
		if r.path != "/v1_1/demo/video/tags" || r.form.Get("command") != "remove" || r.form.Get("type") != "private" ||
			!slices.Equal(r.ids(), []string{"a", "b"}) {
			t.Errorf("%s: %+v", action, r)
		}
		checkSignature(t, r.form)
		if res.Outcome != "Removed tag old from 2 assets." || len(res.Warnings) != 0 {
			t.Errorf("outcome %q", res.Outcome)
		}
	}
}

func manyIDs(n int) []string {
	ids := make([]string, n)
	for i := range ids {
		ids[i] = fmt.Sprintf("id%04d", i)
	}
	return ids
}

func TestTagBatches(t *testing.T) {
	rc, api, _ := setup("", updatedAll())
	res, err := parsed(t).Run(rc, append([]string{"add", "x"}, manyIDs(2500)...))
	if err != nil {
		t.Fatal(err)
	}
	if len(api.reqs) != 3 || len(api.reqs[0].ids()) != 1000 || len(api.reqs[2].ids()) != 500 || len(res.Items) != 2500 {
		t.Fatalf("%d requests", len(api.reqs))
	}
	for _, r := range api.reqs {
		checkSignature(t, r.form)
	}
}

func TestTagFailures(t *testing.T) {
	ok := updatedAll()
	// A failing middle batch fails its IDs; the run goes on.
	rc, api, _ := setup("", func(n int, ids []string) (int, string) {
		if n == 2 {
			return 404, `{"error":{"message":"nope"}}`
		}
		return ok(n, ids)
	})
	res, _ := parsed(t).Run(rc, append([]string{"add", "x"}, manyIDs(2500)...))
	r := rows(res)
	if len(api.reqs) != 3 || r[999] != "id0999 true added " || r[1000] != "id1000 false <nil> NOT_FOUND:The named thing does not exist: nope." ||
		r[2000] != "id2000 true added " {
		t.Errorf("rows %q %q %q", r[999], r[1000], r[2000])
	}
	if res.Outcome != "Added tag x to 1500 of 2500 assets; 1000 failed." {
		t.Errorf("outcome %q", res.Outcome)
	}
	// A rate limit on batch 2 of 3 stops the run.
	rc, api, _ = setup("", func(n int, ids []string) (int, string) {
		if n == 2 {
			return 420, `{"error":{"message":"Rate Limit Exceeded"}}`
		}
		return ok(n, ids)
	})
	res, _ = parsed(t).Run(rc, append([]string{"add", "x"}, manyIDs(2500)...))
	r = rows(res)
	if len(api.reqs) != 2 || !strings.HasPrefix(r[1000], "id1000 false <nil> RATE_LIMITED:") || r[2000] != "id2000 false <nil> RATE_LIMITED:Not attempted." ||
		res.Stop == nil || res.Stop.Code != clierr.RateLimited {
		t.Errorf("%d requests, rows %q %q", len(api.reqs), r[1000], r[2000])
	}
	// Cancelled while the first batch is answered: the run ends as cancelled after a progress
	// event saying how far it got; the rest are not sent.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rc, api, _ = setup("", func(n int, ids []string) (int, string) { cancel(); return ok(n, ids) })
	rc.Ctx = ctx
	res, err := parsed(t).Run(rc, append([]string{"add", "x"}, manyIDs(1500)...))
	if !isCancelled(err, "Interrupted after 1000 of 1500.") || len(api.reqs) != 1 || len(res.Items) != 0 {
		t.Errorf("cancel: %v, %d requests, %d items", err, len(api.reqs), len(res.Items))
	}
	if got := rc.Stderr.(*bytes.Buffer).String(); !strings.HasSuffix(got, "tag.cancelled: done=1000 total=1500\n") {
		t.Errorf("progress %q", got)
	}
}

func TestTagDryRunAndNonInteractive(t *testing.T) {
	rc, api, _ := setup("", updatedAll())
	rc.Options.DryRun, rc.Options.NoInput = true, true
	res, err := parsed(t, "--resource-type", "image", "--type", "upload").Run(rc, []string{"rm", "x", "a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if len(api.reqs) != 0 || !res.DryRun || res.Outcome != "Would remove tag x from 2 assets." ||
		!slices.Equal(rows(res), []string{"a true would remove ", "b true would remove "}) {
		t.Errorf("%+v", res)
	}
	// Not destructive: a non-interactive run needs no --yes, and stdin IDs on a terminal are fine.
	rc, api, _ = setup("a\n", updatedAll())
	rc.Options.NoInput = true
	if _, err := parsed(t).Run(rc, []string{"add", "x", "-"}); err != nil || len(api.reqs) != 1 {
		t.Errorf("%v, %d requests", err, len(api.reqs))
	}
}

func TestTagUsage(t *testing.T) {
	for _, args := range [][]string{
		nil, {"add"}, {"add", "x"}, {"put", "x", "a"}, {"add", "a,b", "a"}, {"add", " ", "a"}, {"add", "x", "a", "-"},
	} {
		rc, api, _ := setup("", updatedAll())
		_, err := parsed(t).Run(rc, args)
		var e *clierr.Error
		if !errors.As(err, &e) || e.Code != clierr.Usage || e.Fix == "" || len(api.reqs) != 0 {
			t.Errorf("%q: %v", args, err)
		}
	}
	rc, _, _ := setup("", updatedAll())
	_, err := parsed(t, "--resource-type", "auto").Run(rc, []string{"add", "x", "a"})
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.Usage {
		t.Errorf("resource type: %v", err)
	}
}

func TestTagRerunIsSafe(t *testing.T) {
	// The service lists an asset that already had the tag as updated, so a re-run reports the
	// same outcome as the first run, with no failure.
	for i := 0; i < 2; i++ {
		rc, _, _ := setup("", updatedAll())
		res, err := parsed(t, "--resource-type", "video").Run(rc, []string{"add", "x", "a", "b"})
		if err != nil || res.Outcome != "Added tag x to 2 assets." || len(res.Tips) != 0 {
			t.Errorf("run %d: %v %q", i, err, res.Outcome)
		}
	}
	// A missing video: no hint about --resource-type, since one was given, and no retry tip.
	rc, _, _ := setup("", updatedAll("a"))
	res, _ := parsed(t, "--resource-type", "video").Run(rc, []string{"rm", "x", "a"})
	if r := rows(res); r[0] != "a false <nil> NOT_FOUND:No video asset with delivery type upload has this public ID." || len(res.Tips) != 0 {
		t.Errorf("rows %q tips %v", r, res.Tips)
	}
}

// isCancelled reports whether err is CANCELLED with message msg (how far the run got).
func isCancelled(err error, msg string) bool {
	var e *clierr.Error
	return errors.As(err, &e) && e.Code == clierr.Cancelled && e.Message == msg
}

// TestTagExplicitImageKeepsTip: with --resource-type image and --type given, nothing is looked up and the
// general tip about video and raw files stays (the retry tip does not: a retry finds nothing).
func TestTagExplicitImageKeepsTip(t *testing.T) {
	rc, api, _ := setup("", updatedAll("had"))
	res, _ := parsed(t, "--resource-type", "image", "--type", "upload").Run(rc, []string{"add", "x", "had"})
	if len(api.reqs) != 1 || len(res.Tips) != 1 || !strings.Contains(res.Tips[0], "--resource-type video or raw") {
		t.Errorf("%d requests, tips %q", len(api.reqs), res.Tips)
	}
}

// TestTagOtherResourceType: an ID that exists as raw fails naming the type and the flag, in a
// real run and in a dry run alike.
func TestTagOtherResourceType(t *testing.T) {
	exists := map[string]string{"a": "image", "doc.pdf": "raw"}
	want := []string{"a true added ",
		"doc.pdf false <nil> NOT_FOUND:doc.pdf is not an image; it exists as raw. Pass --resource-type raw.",
		"nope false <nil> NOT_FOUND:No image asset with delivery type upload has this public ID."}
	rc, api, _ := setup("", updatedAll("doc.pdf", "nope"))
	api.exists = exists
	res, err := parsed(t).Run(rc, []string{"add", "x", "a", "doc.pdf", "nope"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rows(res), want) || res.Outcome != "Added tag x to 1 of 3 assets; 2 failed." ||
		!slices.Contains(res.Tips, "1 ID exists as raw and was left alone: run it again with --resource-type raw.") {
		t.Errorf("rows %q, outcome %q, tips %q", rows(res), res.Outcome, res.Tips)
	}
	rc, api, _ = setup("", updatedAll())
	api.exists = exists
	rc.Options.DryRun = true
	res, err = parsed(t).Run(rc, []string{"add", "x", "a", "doc.pdf", "nope"})
	if err != nil {
		t.Fatal(err)
	}
	wantDry := slices.Clone(want)
	wantDry[0] = "a true would add "
	if !slices.Equal(rows(res), wantDry) || !res.DryRun || res.Outcome != "Would add tag x to 1 of 3 assets; 2 failed." || api.posts != 0 {
		t.Errorf("dry run rows %q, outcome %q, %d posts", rows(res), res.Outcome, api.posts)
	}
}

// TestTagPagedAndPrivate: the lookup follows every page (the fake pages at 10): 25 raw IDs all
// fail naming raw; an ID that exists as image/private fails naming --type private.
func TestTagPagedAndPrivate(t *testing.T) {
	ids := manyIDs(25)
	rc, api, _ := setup("", updatedAll(append(ids, "priv")...))
	api.exists = map[string]string{}
	for _, id := range ids {
		api.exists[id] = "raw"
	}
	api.places = map[string]assets.Place{"priv": {ResourceType: "image", Type: "private"}}
	res, err := parsed(t).Run(rc, append(append([]string{"add", "x"}, ids...), "priv"))
	if err != nil {
		t.Fatal(err)
	}
	r := rows(res)
	for _, row := range r[:25] {
		if !strings.Contains(row, "it exists as raw. Pass --resource-type raw.") {
			t.Errorf("row %q", row)
		}
	}
	if r[25] != "priv false <nil> NOT_FOUND:priv is not an image with delivery type upload; it exists as image with delivery type private. Pass --type private." {
		t.Errorf("row %q", r[25])
	}
}

// TestTagLookupStopsAndInterrupt: a rate limit on the lookup stops the run with that error; an
// interruption during it is CANCELLED, counting the IDs the tag call handled.
func TestTagLookupStopsAndInterrupt(t *testing.T) {
	rc, api, _ := setup("", updatedAll("b"))
	rc.HTTP = getsWith{api, func() (*http.Response, error) {
		return &http.Response{StatusCode: 429, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"Rate Limit Exceeded"}}`))}, nil
	}}
	res, err := parsed(t).Run(rc, []string{"add", "x", "a", "b"})
	if err != nil || res.Stop == nil || res.Stop.Code != clierr.RateLimited || !strings.HasPrefix(rows(res)[1], "b false <nil> RATE_LIMITED:") {
		t.Errorf("%v, stop %+v, rows %q", err, res.Stop, rows(res))
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rc, api, _ = setup("", updatedAll("b"))
	rc.Ctx = ctx
	rc.HTTP = getsWith{api, func() (*http.Response, error) { cancel(); return nil, context.Canceled }}
	_, err = parsed(t).Run(rc, []string{"add", "x", "a", "b"})
	if !isCancelled(err, "Interrupted after 2 of 2.") {
		t.Errorf("cancel: %v", err)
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

// The retry tip follows a retryable failure (a 5xx) in a real run only: never a 400, never a dry
// run, which sent nothing to retry.
func TestRetryTipOnlyRealAndRetryable(t *testing.T) {
	item := func(status int) []output.ItemOutcome {
		return []output.ItemOutcome{{ID: "a", OK: true}, {ID: "b", Error: &output.ItemError{Code: "API", Message: "x", HTTPStatus: status}}}
	}
	o := parsed(t)
	if res := o.result(item(503), addAction, "t", "image", assets.Lookup{}, false); len(res.Tips) != 1 {
		t.Errorf("503: tips %q", res.Tips)
	}
	if res := o.result(item(400), addAction, "t", "image", assets.Lookup{}, false); len(res.Tips) != 0 {
		t.Errorf("400: tips %q", res.Tips)
	}
	if res := o.result(item(503), addAction, "t", "image", assets.Lookup{}, true); len(res.Tips) != 0 {
		t.Errorf("dry run: tips %q", res.Tips)
	}
}
