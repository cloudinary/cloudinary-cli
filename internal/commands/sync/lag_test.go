package synccmd

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/syncplan"
)

// Replacements and a search index that lags: right after sync replaces an asset, search can
// still list the asset's previous content (a push seconds after a replacement sent
// the unchanged file again). The record holds what sync sent, the version its upload made and
// the content it replaced; by_asset_ids (live: version, no etag) confirms the version.

// lagCase is one way of naming the uploads.
type lagCase struct {
	name, mode string
	flags      []string
}

func lagCases() []lagCase {
	o := func(k, v string) []string { return []string{"-o", assets.JoinOldPair(k, v)} }
	return []lagCase{
		{"fixed", "fixed", nil},
		{"dynamic random IDs", "dynamic", nil},
		{"dynamic named IDs", "dynamic", append(o("use_filename", "true"), o("unique_filename", "false")...)},
	}
}

func (e *env) uploadCount() int { return len(e.cloud.requests("POST", "/upload")) }

// heroAsset is the asset that holds banners/hero.jpg.
func (e *env) heroAsset() *fakeAsset {
	e.t.Helper()
	e.cloud.mu.Lock()
	defer e.cloud.mu.Unlock()
	for _, a := range e.cloud.assets {
		if a.DisplayName == "hero" || strings.HasSuffix(a.PublicID, "hero") {
			return a
		}
	}
	e.t.Fatalf("no hero asset in %v", e.cloud.assets)
	return nil
}

// replaceHero pushes the folder, then changes banners/hero.jpg and pushes again (replaced in
// place) while search keeps listing the previous content.
func replaceHero(t *testing.T, c lagCase) *env {
	t.Helper()
	e := newEnv(t, c.mode, map[string]string{"banners/hero.jpg": "hero v1", "a.png": "A"})
	e.cloud.staleIndex = true
	e.mustRun(append([]string{"--push"}, c.flags...)...)
	e.write("banners/hero.jpg", "hero v2")
	res := e.mustRun(append([]string{"--push"}, c.flags...)...)
	if !strings.Contains(res.Outcome, "1 uploaded (1 replaced") {
		t.Fatalf("replacing push: outcome %q rows %q", res.Outcome, rows(res))
	}
	if h := e.heroAsset(); string(h.data) != "hero v2" || h.indexed == nil || h.indexed["etag"] != md5hex("hero v1") {
		t.Fatalf("the fake does not lag: %+v", h)
	}
	return e
}

// The observed sequence: replace, add two files, push again seconds later. Only the new files
// are uploaded; the unchanged file is in sync, confirmed by one by_asset_ids call. Dry runs
// of push and pull agree.
func TestReplacedFileNotSentAgainWhileIndexLags(t *testing.T) {
	for _, c := range lagCases() {
		t.Run(c.name, func(t *testing.T) {
			e := replaceHero(t, c)
			e.write("banners/new1.jpg", "N1")
			e.write("new2.png", "N2")
			byIDs := len(e.cloud.requests("GET", "/by_asset_ids"))
			before := e.uploadCount()
			res := e.mustRun(append([]string{"--push"}, c.flags...)...)
			if n := e.uploadCount() - before; n != 2 {
				t.Errorf("%d uploads, want 2 (the new files)", n)
			}
			for _, u := range e.cloud.requests("POST", "/upload")[before:] {
				if u.fileName == "hero.jpg" {
					t.Errorf("hero.jpg was sent again: %v", u.fields)
				}
			}
			got := rows(res)
			if len(got) != 2 || !strings.HasPrefix(got[0], "banners/new1.jpg true uploaded") || !strings.HasPrefix(got[1], "new2.png true uploaded") {
				t.Errorf("rows %q", got)
			}
			if !strings.HasSuffix(res.Outcome, "2 uploaded, 2 already in sync.") {
				t.Errorf("outcome %q", res.Outcome)
			}
			ids := e.cloud.requests("GET", "/by_asset_ids")
			if len(ids)-byIDs != 1 || !reflect.DeepEqual(ids[len(ids)-1].query["asset_ids[]"], []string{e.heroAsset().AssetID}) {
				t.Errorf("by_asset_ids calls %v", ids[byIDs:])
			}
			for _, flags := range [][]string{{"--push", "--dry-run"}, {"--pull", "--dry-run", "-K"}} {
				dry := e.mustRun(append(flags, c.flags...)...)
				if len(dry.Items) != 0 || !strings.HasSuffix(dry.Outcome, "0; 4 already in sync.") {
					t.Errorf("%v: rows %q outcome %q", flags, rows(dry), dry.Outcome)
				}
			}
			// A real pull downloads nothing either.
			if res := e.mustRun("--pull", "-K"); len(res.Items) != 0 || len(e.cloud.requests("GET", "/download")) != 0 {
				t.Errorf("pull: rows %q", rows(res))
			}
		})
	}
}

// Replaced, then changed locally again: uploaded (it replaces the asset again). The next push,
// with search still listing the first content, sends nothing.
func TestReplacedFileChangedAgainIsSent(t *testing.T) {
	for _, c := range lagCases() {
		t.Run(c.name, func(t *testing.T) {
			e := replaceHero(t, c)
			e.write("banners/hero.jpg", "hero v3")
			before := e.uploadCount()
			res := e.mustRun(append([]string{"--push"}, c.flags...)...)
			h := e.heroAsset()
			if e.uploadCount()-before != 1 || string(h.data) != "hero v3" || !reflect.DeepEqual(rows(res),
				[]string{"banners/hero.jpg true uploaded " + h.PublicID + " 7"}) {
				t.Errorf("rows %q, asset %q", rows(res), h.data)
			}
			if h.indexed["etag"] != md5hex("hero v1") {
				t.Fatalf("listing %v", h.indexed)
			}
			before = e.uploadCount()
			if res := e.mustRun(append([]string{"--push"}, c.flags...)...); e.uploadCount() != before || len(res.Items) != 0 {
				t.Errorf("push after the second replacement: rows %q", rows(res))
			}
		})
	}
}

// Someone else changes the asset after the replacement: sync behaves as without the record.
// When search lists the third content, nothing is confirmed and the file is sent (as on main).
// When search still lists the first content but the asset was written since (another version),
// the confirmation shows it, and the file is sent too; a pull plans the download.
func TestReplacedThenChangedElsewhere(t *testing.T) {
	for _, c := range lagCases() {
		t.Run(c.name+"/listed", func(t *testing.T) {
			e := replaceHero(t, c)
			h := e.heroAsset()
			e.cloud.mu.Lock()
			h.data, h.Version, h.indexed = []byte("third"), e.cloud.nextVersion(), nil
			e.cloud.mu.Unlock()
			byIDs, before := len(e.cloud.requests("GET", "/by_asset_ids")), e.uploadCount()
			e.mustRun(append([]string{"--push"}, c.flags...)...)
			if e.uploadCount()-before != 1 || string(h.data) != "hero v2" {
				t.Errorf("uploads %d, asset %q", e.uploadCount()-before, h.data)
			}
			if n := len(e.cloud.requests("GET", "/by_asset_ids")) - byIDs; n != 0 {
				t.Errorf("%d by_asset_ids calls, want 0", n)
			}
		})
		t.Run(c.name+"/index lags", func(t *testing.T) {
			e := replaceHero(t, c)
			h := e.heroAsset()
			e.cloud.mu.Lock()
			h.data, h.Version = []byte("third"), e.cloud.nextVersion()
			e.cloud.mu.Unlock()
			dry := e.mustRun("--pull", "--dry-run", "-K")
			if got := rows(dry); len(got) != 1 || !strings.HasPrefix(got[0], "banners/hero.jpg true would download "+h.PublicID) {
				t.Errorf("pull dry run rows %q", got)
			}
			before := e.uploadCount()
			e.mustRun(append([]string{"--push"}, c.flags...)...)
			if e.uploadCount()-before != 1 || string(h.data) != "hero v2" {
				t.Errorf("uploads %d, asset %q", e.uploadCount()-before, h.data)
			}
		})
	}
}

// A record entry older than the window is not used: the file is sent, as on main.
func TestReplacedRecordOutsideWindow(t *testing.T) {
	for _, c := range lagCases() {
		t.Run(c.name, func(t *testing.T) {
			e := replaceHero(t, c)
			root, _ := syncplan.ResolveRoot(e.root)
			p := syncplan.RecordPath(e.cache, "demo", "f", root)
			data, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			var rec syncplan.Record
			if err := json.Unmarshal(data, &rec); err != nil {
				t.Fatal(err)
			}
			hero := rec.Entries["banners/hero.jpg"]
			if hero.Sent != md5hex("hero v2") || hero.Version == 0 || !reflect.DeepEqual(hero.Replaced, []string{md5hex("hero v1")}) {
				t.Fatalf("record entry %+v", hero)
			}
			hero.UploadedAt = testClock.Add(-syncplan.RecordWindow).Format(time.RFC3339)
			writeRecord(t, e, map[string]syncplan.Entry{"banners/hero.jpg": hero})
			before := e.uploadCount()
			e.mustRun(append([]string{"--push"}, c.flags...)...)
			if e.uploadCount()-before != 1 {
				t.Errorf("%d uploads, want 1", e.uploadCount()-before)
			}
		})
	}
}

// A new upload that search does not list yet, replaced through the record, then listed with its
// first content: in sync (the record kept the first content as replaced).
func TestNewUploadReplacedBeforeListed(t *testing.T) {
	for _, c := range lagCases() {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, c.mode, map[string]string{"a.jpg": "v1"})
			e.cloud.indexLag = true
			e.mustRun(append([]string{"--push"}, c.flags...)...)
			a := e.cloud.assets[0]
			first := a.json(c.mode)
			e.write("a.jpg", "v2")
			e.mustRun(append([]string{"--push"}, c.flags...)...)
			if string(a.data) != "v2" || len(e.cloud.ids()) != 1 {
				t.Fatalf("asset %q, ids %v", a.data, e.cloud.ids())
			}
			e.cloud.mu.Lock()
			a.hidden, a.indexed = false, first
			e.cloud.mu.Unlock()
			before := e.uploadCount()
			if res := e.mustRun(append([]string{"--push"}, c.flags...)...); e.uploadCount() != before || len(res.Items) != 0 {
				t.Errorf("rows %q", rows(res))
			}
		})
	}
}

// Fixed folder mode requests: the same as main but for the upload the fix stops (and the one
// by_asset_ids read that confirms it).
func TestReplacedFixedModeRequests(t *testing.T) {
	e := replaceHero(t, lagCases()[0])
	n := len(e.cloud.reqs)
	e.mustRun("--push")
	var got []string
	for _, r := range e.cloud.reqs[n:] {
		got = append(got, r.method+" "+r.path)
	}
	want := []string{"GET /v1_1/demo/config", "POST /v1_1/demo/resources/search", "GET /v1_1/demo/resources/by_asset_ids"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("requests %q, want %q", got, want)
	}
}

// The read that confirms a replacement under index lag fails (a server error, a rate limit, the
// network): those assets stay unconfirmed and the listing decides, as without a record (the file
// is sent again), with one warning; the run goes on and the new files are uploaded. Never in
// sync.
func TestLagConfirmationFails(t *testing.T) {
	for _, c := range lagCases() {
		for _, fail := range []string{"500", "420", "network"} {
			t.Run(c.name+"/"+fail, func(t *testing.T) {
				e := replaceHero(t, c)
				e.write("new.png", "N")
				e.cloud.byIDsFail = fail
				rc, _ := e.rc(false, "")
				before := e.uploadCount()
				res, err := e.opts(append([]string{"--push"}, c.flags...)...).Run(rc, []string{e.root, "f"})
				if err != nil {
					t.Fatalf("push: %v", err)
				}
				got := rows(res)
				if e.uploadCount()-before != 2 || len(got) != 2 || !strings.HasPrefix(got[0], "banners/hero.jpg true uploaded") ||
					!strings.HasPrefix(got[1], "new.png true uploaded") {
					t.Errorf("rows %q", got)
				}
				w := strings.Join(res.Warnings, "\n")
				if !strings.Contains(w, "Could not check 1 asset this machine replaced in the last 15 minutes with the service") ||
					!strings.Contains(w, "their files are uploaded again") {
					t.Errorf("warnings %q", res.Warnings)
				}
				// A pull dry run with the same failure plans the download.
				h := e.heroAsset()
				e.cloud.mu.Lock()
				h.indexed = h.json(c.mode)
				h.indexed["etag"] = md5hex("hero v1")
				e.cloud.mu.Unlock()
				dry := e.mustRun("--pull", "--dry-run", "-K")
				if got := rows(dry); len(got) != 1 || !strings.HasPrefix(got[0], "banners/hero.jpg true would download") ||
					!strings.Contains(strings.Join(dry.Warnings, "\n"), "and then a real run downloads their files again.") {
					t.Errorf("pull rows %q warnings %q", got, dry.Warnings)
				}
			})
		}
	}
}

// The same failure for an asset search does not list yet (a new upload under index lag) still
// fails the run, as before: without the read a push would upload a second asset.
func TestUnlistedConfirmationFailureStillFails(t *testing.T) {
	for _, c := range lagCases() {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, c.mode, map[string]string{"a.jpg": "A"})
			e.cloud.indexLag = true
			e.mustRun(append([]string{"--push"}, c.flags...)...)
			e.cloud.byIDsFail = "500"
			before := e.uploadCount()
			if _, err := e.run(append([]string{"--push"}, c.flags...)...); err == nil || e.uploadCount() != before {
				t.Errorf("err %v, %d uploads", err, e.uploadCount()-before)
			}
		})
	}
}

// Nine quick replacements while search keeps listing the first content: the content the listing
// shows stays in the record (the newest of its replaced etags), so the next push sends nothing.
func TestManyReplacementsUnderOneStaleListing(t *testing.T) {
	for _, c := range lagCases() {
		t.Run(c.name, func(t *testing.T) {
			e := replaceHero(t, c) // v1 → v2
			for i := 3; i <= 10; i++ {
				e.write("banners/hero.jpg", fmt.Sprintf("hero v%d", i))
				before := e.uploadCount()
				e.mustRun(append([]string{"--push"}, c.flags...)...)
				if e.uploadCount()-before != 1 {
					t.Fatalf("v%d: %d uploads", i, e.uploadCount()-before)
				}
			}
			if h := e.heroAsset(); h.indexed["etag"] != md5hex("hero v1") || string(h.data) != "hero v10" {
				t.Fatalf("listing %v data %q", h.indexed, h.data)
			}
			before := e.uploadCount()
			if res := e.mustRun(append([]string{"--push"}, c.flags...)...); e.uploadCount() != before || len(res.Items) != 0 {
				t.Errorf("rows %q", rows(res))
			}
		})
	}
}
