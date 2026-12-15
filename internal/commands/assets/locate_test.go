package assets_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets/assetstest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// A dummy key pair; none is real.
const testURL = "cloudinary://123456789012345:abcdefghijklmnopqrstuvwxyz1@demo"

type doer func(*http.Request) (*http.Response, error)

func (d doer) Do(r *http.Request) (*http.Response, error) { return d(r) }

func locator(t *testing.T, d doer, rtSet, typSet bool) assets.Locator {
	t.Helper()
	rc, _, _ := runctx.NewTest("", map[string]string{"CLOUDINARY_URL": testURL})
	rc.HTTP = d
	cl, err := rc.Client()
	if err != nil {
		t.Fatal(err)
	}
	return assets.Locator{Client: cl, Cloud: "demo", At: assets.Place{ResourceType: "image", Type: "upload"},
		ResourceTypeSet: rtSet, TypeSet: typSet}
}

func ids(prefix string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("%s%02d", prefix, i)
	}
	return out
}

var raw = assets.Place{ResourceType: "raw", Type: "upload"}

// TestLocatePages: a service that pages at 10 must not hide 20 of 30 raw
// IDs. Every page is followed, and max_results is sent as the batch size.
func TestLocatePages(t *testing.T) {
	l := &assetstest.Listing{Exists: map[string]assets.Place{}, PageSize: 10}
	all := ids("r", 30)
	for _, id := range all {
		l.Exists[id] = raw
	}
	lk, err := locator(t, l.Answer, false, true).Elsewhere(context.Background(), all)
	if err != nil {
		t.Fatal(err)
	}
	if len(lk.Found) != 30 || len(lk.Failed) != 0 {
		t.Errorf("found %d, failed %d", len(lk.Found), len(lk.Failed))
	}
	// video: one page (nothing there); raw: three pages of 10.
	if len(l.Calls) != 4 || l.Calls[0].MaxResults != "30" || l.Calls[3].Cursor != "20" {
		t.Errorf("calls %+v", l.Calls)
	}
}

// TestLocateIncompleteIsNotGone: a cursor that does not advance, or too many pages, leaves the
// IDs not found as failed (unresolved), never as absent.
func TestLocateIncompleteIsNotGone(t *testing.T) {
	repeat := doer(func(r *http.Request) (*http.Response, error) {
		return resp(200, `{"resources":[],"next_cursor":"same"}`), nil
	})
	lk, err := locator(t, repeat, false, true).Elsewhere(context.Background(), []string{"a", "b"})
	if err != nil || lk.Failed["a"] == nil || lk.Failed["a"].Code != clierr.API || lk.Resolved("a") {
		t.Errorf("repeated cursor: %v, %+v", err, lk)
	}
	n := 0
	endless := doer(func(r *http.Request) (*http.Response, error) {
		n++
		return resp(200, fmt.Sprintf(`{"resources":[],"next_cursor":"c%d"}`, n)), nil
	})
	lk, _ = locator(t, endless, false, true).Elsewhere(context.Background(), []string{"a"})
	if lk.Resolved("a") || n != 2*assets.LocateMaxPages {
		t.Errorf("endless: %d requests, %+v", n, lk)
	}
}

// TestLocate414Halves: a 414 halves the batch and retries each half. Once a single ID is
// answered 414 the listing stops: its remaining IDs fail with that error (never gone), and the
// next listing starts afresh.
func TestLocate414Halves(t *testing.T) {
	l := &assetstest.Listing{Exists: map[string]assets.Place{}}
	all := ids("x", 8)
	for _, id := range all {
		l.Exists[id] = raw
	}
	d := doer(func(r *http.Request) (*http.Response, error) {
		q := r.URL.Query()["public_ids[]"]
		if len(q) > 2 || slices.Contains(q, "x05") {
			return resp(414, `{"error":{"message":"URI Too Long"}}`), nil
		}
		return l.Answer(r)
	})
	lk, err := locator(t, d, false, true).Elsewhere(context.Background(), all)
	if err != nil || len(lk.Found) != 5 || lk.Failed["x05"] == nil || lk.Failed["x06"] == nil || lk.Failed["x07"] == nil ||
		lk.Resolved("x07") {
		t.Errorf("%v, found %v, failed %v", err, lk.Found, lk.Failed)
	}
}

// TestLocate414Everywhere: a service that answers 414 to everything costs one request per
// halving per listing (100, 50, 25, 12, 6, 3, 1: 7), then the listing stops; no ID is gone.
func TestLocate414Everywhere(t *testing.T) {
	n := 0
	d := doer(func(r *http.Request) (*http.Response, error) {
		n++
		return resp(414, `{"error":{"message":"URI Too Long"}}`), nil
	})
	lk, err := locator(t, d, false, true).Elsewhere(context.Background(), ids("y", 100))
	if err != nil || n != 14 || len(lk.Failed) != 100 || lk.Failed["y99"].HTTPStatus != http.StatusRequestURITooLong {
		t.Errorf("%v, %d requests, %d failed", err, n, len(lk.Failed))
	}
}

// TestLocateStops: a rate limit stops the lookup; every ID not found is failed with it.
func TestLocateStops(t *testing.T) {
	n := 0
	d := doer(func(r *http.Request) (*http.Response, error) {
		n++
		return resp(429, `{"error":{"message":"Rate Limit Exceeded"}}`), nil
	})
	lk, err := locator(t, d, false, false).Elsewhere(context.Background(), []string{"a", "b"})
	if err != nil || lk.Stop == nil || lk.Stop.Code != clierr.RateLimited || lk.Failed["b"] != lk.Stop || n != 1 {
		t.Errorf("%v, %d requests, %+v", err, n, lk)
	}
}

// TestLocateDeliveryTypes: without --type, each resource type is listed once with every
// delivery type (no type filter), the other resource types first; an ID found is not looked up
// again, and an ID found nowhere is in exactly one listing per resource type. With
// --resource-type given, only that resource type. Every missing ID is checked: no cap.
func TestLocateDeliveryTypes(t *testing.T) {
	priv := assets.Place{ResourceType: "image", Type: "private"}
	l := &assetstest.Listing{Exists: map[string]assets.Place{"p": priv, "v": {ResourceType: "video", Type: "authenticated"}}}
	lk, err := locator(t, l.Answer, false, false).Elsewhere(context.Background(), []string{"p", "v", "none"})
	if err != nil || lk.Found["p"] != priv || lk.Found["v"].Type != "authenticated" || !lk.Resolved("none") {
		t.Fatalf("%v, %+v", err, lk)
	}
	want := []assets.Place{{ResourceType: "video"}, {ResourceType: "raw"}, {ResourceType: "image"}}
	if !slices.Equal(l.Places(), want) || !slices.Equal(l.Calls[1].IDs, []string{"p", "none"}) ||
		!slices.Equal(l.Calls[2].IDs, []string{"p", "none"}) {
		t.Errorf("calls %+v", l.Calls)
	}
	l = &assetstest.Listing{Exists: map[string]assets.Place{}}
	lk, _ = locator(t, l.Answer, true, false).Elsewhere(context.Background(), []string{"a"})
	if !slices.Equal(l.Places(), []assets.Place{{ResourceType: "image"}}) || !lk.Resolved("a") {
		t.Errorf("--resource-type given: places %v", l.Places())
	}
	// 150 IDs found nowhere: 2 listings per resource type, all checked.
	l = &assetstest.Listing{Exists: map[string]assets.Place{}}
	many := ids("m", 150)
	lk, _ = locator(t, l.Answer, false, false).Elsewhere(context.Background(), many)
	if len(l.Calls) != 6 || len(lk.Failed) != 0 || len(lk.Found) != 0 {
		t.Errorf("%d listings, failed %d", len(l.Calls), len(lk.Failed))
	}
}

// TestLocateInterrupted: an interruption is the error returned.
func TestLocateInterrupted(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	d := doer(func(r *http.Request) (*http.Response, error) { cancel(); return nil, context.Canceled })
	_, err := locator(t, d, false, true).Elsewhere(ctx, []string{"a"})
	if !assets.Interrupted(ctx, err) {
		t.Errorf("%v", err)
	}
}

func resp(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}
