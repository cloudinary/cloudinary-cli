package synccmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/syncplan"
)

// Regression tests of sync's edge cases. The fixture: local a.jpg; remote rf/a (in sync),
// rf/only and rf/sub/b; fixed folder mode.

// testClock is what env.rc's clock says (rc.Now).
var testClock = time.Unix(1700000000, 0).UTC()

func reviewFixture(t *testing.T) *env {
	e := newEnv(t, "fixed", map[string]string{"a.jpg": "A"})
	e.cloud.add(&fakeAsset{PublicID: "f/a", Format: "jpg", data: []byte("A")})
	e.cloud.add(&fakeAsset{PublicID: "f/only", Format: "jpg", data: []byte("O")})
	e.cloud.add(&fakeAsset{PublicID: "f/sub/b", Format: "jpg", data: []byte("B")})
	return e
}

// A local folder named through a symbolic link read as empty, so a forced push
// deleted the whole remote folder, the in-sync asset included.
func TestPushThroughSymlinkedFolder(t *testing.T) {
	e := reviewFixture(t)
	link := filepath.Join(filepath.Dir(e.root), "link")
	if err := os.Symlink(e.root, link); err != nil {
		t.Skip("symbolic links are not available here:", err)
	}
	rc, _ := e.rc(false, "")
	res, err := e.opts("--push", "--force").Run(rc, []string{link, "f"})
	if err != nil {
		t.Fatal(err)
	}
	var deleted []string
	for _, d := range e.cloud.requests("DELETE", "") {
		deleted = append(deleted, d.fields["public_ids"])
	}
	if !reflect.DeepEqual(deleted, []string{"f/only,f/sub/b"}) {
		t.Errorf("deleted %v, want only the two remote-only assets", deleted)
	}
	if !reflect.DeepEqual(e.cloud.ids(), []string{"f/a"}) || len(e.cloud.requests("POST", "/upload")) != 0 {
		t.Errorf("assets %v, rows %q", e.cloud.ids(), rows(res))
	}
	// The record is kept under the resolved folder, so the link and the folder share it.
	resolved, _ := filepath.EvalSymlinks(e.root)
	if got, want := syncplan.RecordPath(e.cache, "demo", "f", resolved), filepath.Join(e.cache, "cld", "sync"); !strings.HasPrefix(got, want) {
		t.Errorf("record path %s", got)
	}

	// A link to nothing and a link to a file are USAGE with a fix, before any request.
	before := len(e.cloud.requests("", ""))
	dangling := filepath.Join(filepath.Dir(e.root), "dangling")
	toFile := filepath.Join(filepath.Dir(e.root), "tofile")
	_ = os.Symlink(filepath.Join(e.root, "nowhere"), dangling)
	_ = os.Symlink(filepath.Join(e.root, "a.jpg"), toFile)
	for _, c := range []struct{ path, dir, want string }{
		{dangling, "--push", "points at nothing"}, {dangling, "--pull", "points at nothing"},
		{toFile, "--push", "not a folder"}, {toFile, "--pull", "not a folder"},
	} {
		rc, _ := e.rc(false, "")
		_, err := e.opts(c.dir, "-F").Run(rc, []string{c.path, "f"})
		usage(t, err, c.want)
	}
	if n := len(e.cloud.requests("", "")) - before; n != 0 {
		t.Errorf("%d requests for bad local folders", n)
	}
}

// writeRecord saves a record for the env's folder and remote folder "f".
func writeRecord(t *testing.T, e *env, entries map[string]syncplan.Entry) {
	t.Helper()
	root, err := syncplan.ResolveRoot(e.root)
	if err != nil {
		t.Fatal(err)
	}
	rec := syncplan.LoadRecord("", "demo", "f", root)
	for k, v := range entries {
		rec.Put(k, v)
	}
	if err := rec.Save(syncplan.RecordPath(e.cache, "demo", "f", root)); err != nil {
		t.Fatal(err)
	}
}

func entryAt(md5, assetID string, age time.Duration) syncplan.Entry {
	return syncplan.Entry{MD5: md5, AssetID: assetID, UploadedAt: testClock.Add(-age).Format(time.RFC3339)}
}

const aYear = 365 * 24 * time.Hour

// The listing has the recorded asset with another etag (changed elsewhere): the
// listing decides, whatever the record says or how old it is.
func TestRecordNeverOverridesAListedEtag(t *testing.T) {
	for _, age := range []time.Duration{aYear, time.Minute} {
		e := newEnv(t, "fixed", map[string]string{"a.jpg": "A"})
		a := e.cloud.add(&fakeAsset{PublicID: "f/a", Format: "jpg", data: []byte("changed elsewhere")})
		writeRecord(t, e, map[string]syncplan.Entry{"a.jpg": entryAt(md5hex("A"), a.AssetID, age)})
		res := e.mustRun("--push")
		if got := rows(res); !reflect.DeepEqual(got, []string{"a.jpg true uploaded f/a 1"}) {
			t.Errorf("record %v old: rows %q", age, got)
		}
	}
}

// Search lists nothing and by_asset_ids returns the asset in another folder: it is
// not this sync's, so the file is uploaded.
func TestRecordedAssetElsewhereIsNotTrusted(t *testing.T) {
	for _, age := range []time.Duration{aYear, time.Minute} {
		e := newEnv(t, "fixed", map[string]string{"a.jpg": "A"})
		a := e.cloud.add(&fakeAsset{PublicID: "other/a", Format: "jpg", data: []byte("A"), hidden: true})
		writeRecord(t, e, map[string]syncplan.Entry{"a.jpg": entryAt(md5hex("A"), a.AssetID, age)})
		res := e.mustRun("--push")
		if got := rows(res); !reflect.DeepEqual(got, []string{"a.jpg true uploaded f/a 1"}) {
			t.Errorf("record %v old: rows %q", age, got)
		}
	}
}

// Dynamic mode, the file changed, and the recorded asset now lives as moved_pid in
// marketing/live: the push must not overwrite it (or move it); the file goes up as a new asset.
func TestRecordedAssetMovedIsNotReplaced(t *testing.T) {
	for _, age := range []time.Duration{aYear, time.Minute} {
		e := newEnv(t, "dynamic", map[string]string{"a.jpg": "new"})
		moved := e.cloud.add(&fakeAsset{PublicID: "moved_pid", Format: "jpg", DisplayName: "a", AssetFolder: "marketing/live",
			data: []byte("old"), hidden: true})
		writeRecord(t, e, map[string]syncplan.Entry{"a.jpg": entryAt(md5hex("old"), moved.AssetID, age)})
		e.mustRun("--push")
		u := e.cloud.requests("POST", "/upload")[0]
		if u.fields["public_id"] != "" || u.fields["overwrite"] != "" || u.fields["asset_folder"] != "f" {
			t.Errorf("record %v old: upload fields %v", age, u.fields)
		}
		if moved.AssetFolder != "marketing/live" || string(moved.data) != "old" || len(e.cloud.ids()) != 2 {
			t.Errorf("record %v old: the moved asset was touched: %+v", age, moved)
		}
	}
}

// The window: an entry just inside it bridges the index delay, one just outside does not.
func TestRecordWindow(t *testing.T) {
	for _, c := range []struct {
		age     time.Duration
		uploads int
	}{{syncplan.RecordWindow - time.Second, 0}, {syncplan.RecordWindow, 1}} {
		e := newEnv(t, "dynamic", map[string]string{"a.jpg": "A"})
		a := e.cloud.add(&fakeAsset{PublicID: "p1", Format: "jpg", DisplayName: "a", AssetFolder: "f", data: []byte("A"), hidden: true})
		writeRecord(t, e, map[string]syncplan.Entry{"a.jpg": entryAt(md5hex("A"), a.AssetID, c.age)})
		e.mustRun("--push")
		if n := len(e.cloud.requests("POST", "/upload")); n != c.uploads {
			t.Errorf("entry %v old: %d uploads, want %d", c.age, n, c.uploads)
		}
	}
	// Stale entries are pruned when the record is saved.
	e := newEnv(t, "fixed", map[string]string{"a.jpg": "A", "b.jpg": "B"})
	e.cloud.add(&fakeAsset{PublicID: "f/a", Format: "jpg", data: []byte("A")})
	e.cloud.add(&fakeAsset{PublicID: "f/b", Format: "jpg", data: []byte("B")})
	writeRecord(t, e, map[string]syncplan.Entry{"a.jpg": entryAt(md5hex("A"), "x", aYear), "b.jpg": entryAt(md5hex("B"), "y", time.Minute)})
	e.mustRun("--push")
	root, _ := syncplan.ResolveRoot(e.root)
	data, _ := os.ReadFile(syncplan.RecordPath(e.cache, "demo", "f", root))
	var rec syncplan.Record
	_ = json.Unmarshal(data, &rec)
	if _, old := rec.Entries["a.jpg"]; old || len(rec.Entries) != 1 {
		t.Errorf("record after the push: %+v", rec.Entries)
	}
}

// A 200 search answer without a resources list is an error, never an empty folder.
func TestSearchWithoutResourcesIsAnError(t *testing.T) {
	for _, body := range []string{`{}`, `null`, `{"error":{"message":"boom"}}`, `{"resources":null}`} {
		e := reviewFixture(t)
		e.cloud.searchBody = body
		_, err := e.run("--pull", "--force")
		var ce *clierr.Error
		if !errors.As(err, &ce) || ce.Code != clierr.API || ce.Fix == "" {
			t.Errorf("%s: %v", body, err)
		}
		if _, err := os.Stat(filepath.Join(e.root, "a.jpg")); err != nil || e.cloud.writes() != 0 {
			t.Errorf("%s: a local file was deleted (%v) or a write sent", body, err)
		}
	}
}

// -o public_id with more than one file to upload is USAGE before anything is sent.
func TestPublicIDOptionWithManyFiles(t *testing.T) {
	e := newEnv(t, "fixed", map[string]string{"a.jpg": "A", "b.jpg": "B"})
	for _, flags := range [][]string{{"-o", assets.JoinOldPair("public_id", "x")}, {"-O", assets.JoinOldPair("public_id", `"x"`)}} {
		_, err := e.run(append([]string{"--push"}, flags...)...)
		usage(t, err, flags[0]+" public_id")
	}
	if e.cloud.writes() != 0 {
		t.Error("an upload was sent")
	}
	// One file to upload: allowed.
	one := newEnv(t, "fixed", map[string]string{"a.jpg": "A"})
	one.mustRun("--push", "-o", assets.JoinOldPair("public_id", "x"))
	if u := one.cloud.requests("POST", "/upload"); len(u) != 1 || u[0].fields["public_id"] != "x" {
		t.Errorf("uploads %v", u)
	}
}

// Deleting everything on the receiving side because the sending side is empty is
// allowed, with a warning in the result and in the question.
func TestWipeWarning(t *testing.T) {
	e := newEnv(t, "fixed", map[string]string{})
	e.cloud.add(&fakeAsset{PublicID: "f/x", Format: "jpg", data: []byte("X")})
	e.cloud.add(&fakeAsset{PublicID: "f/y", Format: "jpg", data: []byte("Y")})
	want := "The local folder has no files: this removes all 2 assets in f."
	res := e.mustRun("--push", "-F")
	if !reflect.DeepEqual(res.Warnings, []string{want}) || len(e.cloud.ids()) != 0 {
		t.Errorf("warnings %q, assets %v", res.Warnings, e.cloud.ids())
	}
	e.cloud.add(&fakeAsset{PublicID: "f/z", Format: "jpg", data: []byte("Z")})
	rc, stderr := e.rc(true, "cancel\n")
	if _, err := e.opts("--push").Run(rc, []string{e.root, "f"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderr.String(), "The local folder has no files: this removes all 1 asset in f. Sync would delete") {
		t.Errorf("question %q", stderr.String())
	}
	// Pull: the remote folder exists but lists nothing.
	p := newEnv(t, "fixed", map[string]string{"a.jpg": "A", "b.jpg": "B"})
	p.cloud.folders = []string{"f"}
	res = p.mustRun("--pull", "-F")
	if !reflect.DeepEqual(res.Warnings, []string{fmt.Sprintf("The Cloudinary folder f lists no assets: this removes all 2 files in %s.", p.root)}) {
		t.Errorf("pull warnings %q", res.Warnings)
	}
	// With -K nothing is removed and nothing is said.
	k := newEnv(t, "fixed", map[string]string{})
	k.cloud.add(&fakeAsset{PublicID: "f/x", Format: "jpg", data: []byte("X")})
	if res := k.mustRun("--push", "-K"); len(res.Warnings) != 0 {
		t.Errorf("-K warnings %q", res.Warnings)
	}
}

// Without -H, a pull does not download an asset whose local path would be hidden
// (the walk never sees it, so it came back every run); it is reported as skipped, not failed.
func TestPullSkipsHiddenPaths(t *testing.T) {
	e := newEnv(t, "dynamic", nil)
	e.cloud.add(&fakeAsset{PublicID: "p1", Format: "jpg", DisplayName: "x", AssetFolder: "f/.cache", data: []byte("X")})
	e.cloud.add(&fakeAsset{PublicID: "p2", Format: "jpg", DisplayName: "ok", AssetFolder: "f", data: []byte("O")})
	for run := 0; run < 2; run++ {
		res := e.mustRun("--pull")
		r := rows(res)
		if len(r) < 1 || r[0] != ".cache/x.jpg true skipped p1 1" || res.Stop != nil {
			t.Errorf("run %d: rows %q", run, r)
		}
		if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "-H") {
			t.Errorf("run %d: warnings %q", run, res.Warnings)
		}
	}
	if _, err := os.Stat(filepath.Join(e.root, ".cache")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a hidden folder was written: %v", err)
	}
	if n := len(e.cloud.requests("GET", "/download")); n != 1 {
		t.Errorf("%d downloads, want 1 (ok.jpg once)", n)
	}
	// With -H it is pulled, and a push without -H never deletes it.
	e.mustRun("--pull", "-H")
	if b, err := os.ReadFile(filepath.Join(e.root, ".cache", "x.jpg")); err != nil || string(b) != "X" {
		t.Errorf("-H pull: %q %v", b, err)
	}
	if err := os.RemoveAll(filepath.Join(e.root, ".cache")); err != nil {
		t.Fatal(err)
	}
	res := e.mustRun("--push", "-F")
	if len(e.cloud.requests("DELETE", "")) != 0 || rows(res)[0] != ".cache/x.jpg true skipped p1 1" {
		t.Errorf("push rows %q", rows(res))
	}
}

// The folders search that decides "the remote folder does not exist" also
// needs its answer to say so.
func TestFolderSearchWithoutAnswerIsAnError(t *testing.T) {
	e := newEnv(t, "fixed", map[string]string{"a.jpg": "A"})
	e.cloud.folderBody = `{}`
	_, err := e.run("--pull", "-F")
	var ce *clierr.Error
	if !errors.As(err, &ce) || ce.Code != clierr.API {
		t.Errorf("%v", err)
	}
}
