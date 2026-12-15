package synccmd

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/fsname"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
)

// Two local files that would be uploaded to one public ID (fixed folder mode, use_filename):
// the run fails with CONFLICT before any request that writes, dry run included; nothing is
// uploaded or deleted. Files the service keeps apart (another resource type, another letter
// case) are uploaded as before.
func TestPushPublicIDCollisions(t *testing.T) {
	cases := []struct {
		name   string
		mode   string
		files  map[string]string
		remote []*fakeAsset
		flags  []string
		// wantErr is "" for a run that succeeds; else words the message must contain.
		wantErr []string
		wantIDs []string // the cloud's public IDs after a run that succeeds
		// fold writes the files as a case-insensitive file system keeps them; foldedIDs replaces
		// wantIDs where the files are kept so (fold, or this machine's file system).
		fold      bool
		foldedIDs []string
	}{
		{name: "jpg and png with one stem", mode: "fixed", files: map[string]string{"a.jpg": "J", "a.png": "P", "b.jpg": "B"},
			flags: []string{"--push"}, wantErr: []string{"f/a (image)", `the local files "a.jpg", "a.png"`}},
		{name: "names the service cleans up alike", mode: "fixed", files: map[string]string{"a b.jpg": "1", "a_b.jpg": "2"},
			flags: []string{"--push"}, wantErr: []string{"f/a_b", `"a b.jpg"`, `"a_b.jpg"`}},
		{name: "in sub-folders too", mode: "fixed", files: map[string]string{"s/x.gif": "1", "s/x.webp": "2"},
			flags: []string{"--push"}, wantErr: []string{"f/s/x", `"s/x.gif"`, `"s/x.webp"`}},
		{name: "a camera raw file and its JPEG", mode: "fixed", files: map[string]string{"IMG_1.JPG": "J", "IMG_1.CR2": "R"},
			flags: []string{"--push"}, wantErr: []string{"f/IMG_1 (image)", `"IMG_1.CR2"`, `"IMG_1.JPG"`}},
		{name: "two video formats", mode: "fixed", files: map[string]string{"b.mp4": "M", "b.wmv": "W"},
			flags: []string{"--push"}, wantErr: []string{"f/b (video)", `"b.mp4"`, `"b.wmv"`}},
		{name: "dry run reports the same failure", mode: "fixed", files: map[string]string{"a.jpg": "J", "a.png": "P"},
			flags: []string{"--push", "--dry-run"}, wantErr: []string{"f/a"}},
		{name: "a new file over one already in sync", mode: "fixed", files: map[string]string{"a.jpg": "J", "a.png": "P"},
			remote: []*fakeAsset{{PublicID: "f/a", Format: "jpg", data: []byte("J")}},
			flags:  []string{"--push"}, wantErr: []string{"f/a", `the local file "a.png" and the existing asset f/a (in sync with "a.jpg")`}},
		{name: "nothing deleted with --force either", mode: "fixed", files: map[string]string{"a.jpg": "J", "a.png": "P"},
			remote: []*fakeAsset{{PublicID: "f/old", Format: "jpg", data: []byte("O")}},
			flags:  []string{"--push", "--force"}, wantErr: []string{"f/a"}},
		{name: "an upload over an asset left alone as a conflict", mode: "fixed", files: map[string]string{"a.jpg": "J", "a.png": "P"},
			remote: []*fakeAsset{{PublicID: "f/a", Format: "jpg", data: []byte("lower")}, {PublicID: "f/A", Format: "jpg", data: []byte("upper")}},
			flags:  []string{"--push", "--force"}, wantErr: []string{"f/a (image)", `the local file "a.png" and the existing asset f/a (left alone as a conflict)`}},
		// -K keeps the remote-only asset: an upload must not replace it.
		{name: "-K keeps the asset an upload would replace", mode: "fixed", files: map[string]string{"a.png": "P"},
			remote: []*fakeAsset{{PublicID: "f/a", Format: "jpg", data: []byte("J")}},
			flags:  []string{"--push", "-K"}, wantErr: []string{`the local file "a.png" and the existing asset f/a (only in Cloudinary; this run keeps it)`}},
		{name: "-K with a name the service cleans up", mode: "fixed", files: map[string]string{"a b.jpg": "P"},
			remote: []*fakeAsset{{PublicID: "f/a_b", Format: "jpg", data: []byte("J")}},
			flags:  []string{"--push", "-K"}, wantErr: []string{`f/a_b (image): the local file "a b.jpg" and the existing asset f/a_b`}},
		{name: "-K in a dry run", mode: "fixed", files: map[string]string{"a.png": "P"},
			remote: []*fakeAsset{{PublicID: "f/a", Format: "jpg", data: []byte("J")}},
			flags:  []string{"--push", "-K", "--dry-run"}, wantErr: []string{"f/a"}},
		// Deleted first, then uploaded: what a push means.
		{name: "--force deletes the asset, then uploads", mode: "fixed", files: map[string]string{"a.png": "P"},
			remote: []*fakeAsset{{PublicID: "f/a", Format: "jpg", data: []byte("J")}},
			flags:  []string{"--push", "--force"}, wantIDs: []string{"f/a"}},
		// Options that restate a default, or do not change the ID, leave the check on.
		{name: "-o use_filename true", mode: "fixed", files: map[string]string{"a.jpg": "J", "a.png": "P"},
			flags: []string{"--push", "-o", assets.JoinOldPair("use_filename", "true")}, wantErr: []string{"f/a (image)"}},
		{name: "-O use_filename true", mode: "fixed", files: map[string]string{"a.jpg": "J", "a.png": "P"},
			flags: []string{"--push", "-O", assets.JoinOldPair("use_filename", "true")}, wantErr: []string{"f/a (image)"}},
		{name: "-o unique_filename false", mode: "fixed", files: map[string]string{"a.jpg": "J", "a.png": "P"},
			flags: []string{"--push", "-o", assets.JoinOldPair("unique_filename", "false")}, wantErr: []string{"f/a (image)"}},
		{name: "-O unique_filename false", mode: "fixed", files: map[string]string{"a.jpg": "J", "a.png": "P"},
			flags: []string{"--push", "-O", assets.JoinOldPair("unique_filename", "false")}, wantErr: []string{"f/a (image)"}},
		{name: "-o folder (the sync folder wins)", mode: "fixed", files: map[string]string{"a.jpg": "J", "a.png": "P"},
			flags: []string{"--push", "-o", assets.JoinOldPair("folder", "elsewhere")}, wantErr: []string{"f/a (image)"}},
		{name: "-o type upload", mode: "fixed", files: map[string]string{"a.jpg": "J", "a.png": "P"},
			flags: []string{"--push", "-o", assets.JoinOldPair("type", "upload")}, wantErr: []string{"f/a (image)"}},
		{name: "-o type private: same namespace for both", mode: "fixed", files: map[string]string{"a.jpg": "J", "a.png": "P"},
			flags: []string{"--push", "-o", assets.JoinOldPair("type", "private")}, wantErr: []string{"f/a (image, private)"}},
		{name: "-o format jpg", mode: "fixed", files: map[string]string{"a.jpg": "J", "a.png": "P"},
			flags: []string{"--push", "-o", assets.JoinOldPair("format", "jpg")}, wantErr: []string{"f/a (image)"}},
		{name: "-o asset_folder", mode: "fixed", files: map[string]string{"a.jpg": "J", "a.png": "P"},
			flags: []string{"--push", "-o", assets.JoinOldPair("asset_folder", "x")}, wantErr: []string{"f/a (image)"}},
		{name: "-o use_filename yes (unreadable: the check stays on)", mode: "fixed", files: map[string]string{"a.jpg": "J", "a.png": "P"},
			flags: []string{"--push", "-o", assets.JoinOldPair("use_filename", "yes")}, wantErr: []string{"f/a (image)"}},
		{name: "image and video with one stem do not collide", mode: "fixed", files: map[string]string{"a.jpg": "J", "a.mp4": "V"},
			flags: []string{"--push", "--folder-mode", "fixed"}, wantIDs: []string{"f/a", "f/a"}},
		// Two spellings are two files and two public IDs where the file system keeps them apart;
		// where it does not, they were only ever one file (the first spelling written), and one
		// asset. Run on this machine's file system and on a simulated case-insensitive one.
		{name: "letter case keeps public IDs apart", mode: "fixed", files: map[string]string{"a.jpg": "1", "A.jpg": "2"},
			flags: []string{"--push"}, wantIDs: []string{"f/A", "f/a"}, foldedIDs: []string{"f/A"}},
		{name: "letter case on a case-insensitive file system", mode: "fixed", files: map[string]string{"a.jpg": "1", "A.jpg": "2"},
			flags: []string{"--push"}, fold: true, foldedIDs: []string{"f/A"}},
		{name: "an option that names the asset makes the ID unknowable", mode: "fixed", files: map[string]string{"a.jpg": "J", "a.png": "P"},
			flags: []string{"--push", "-o", assets.JoinOldPair("public_id_prefix", "x")}},
		{name: "unique_filename true makes the ID unknowable", mode: "fixed", files: map[string]string{"a.jpg": "J", "a.png": "P"},
			flags: []string{"--push", "-o", assets.JoinOldPair("unique_filename", "true")}},
		{name: "dynamic mode: each upload gets its own public ID", mode: "dynamic", files: map[string]string{"a.jpg": "J", "a.png": "P"},
			flags: []string{"--push"}, wantIDs: []string{"rnd001", "rnd002"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnvFold(t, c.mode, c.files, c.fold)
			for _, a := range c.remote {
				e.cloud.add(a)
			}
			nFiles := 0
			for name := range snapshot(t, e.root) {
				if !strings.HasSuffix(name, "/") {
					nFiles++
				}
			}
			wantIDs := c.wantIDs
			if c.foldedIDs != nil && e.caseInsensitive() {
				wantIDs = c.foldedIDs
			}
			before := e.cloud.ids()
			res, err := e.run(c.flags...)
			if len(c.wantErr) == 0 {
				if err != nil {
					t.Fatal(err)
				}
				for _, it := range res.Items {
					if !it.OK {
						t.Errorf("item %q", rows(res))
					}
				}
				if n := len(e.cloud.requests("POST", "/upload")); n != nFiles {
					t.Errorf("%d uploads, want %d", n, nFiles)
				}
				if got := e.cloud.ids(); wantIDs != nil && !reflect.DeepEqual(got, wantIDs) {
					t.Errorf("ids %v, want %v", got, wantIDs)
				}
				return
			}
			var ce *clierr.Error
			if !errors.As(err, &ce) || ce.Code != clierr.Conflict {
				t.Fatalf("error %v, want CONFLICT", err)
			}
			for _, w := range c.wantErr {
				if !strings.Contains(ce.Message, w) {
					t.Errorf("message %q does not mention %s", ce.Message, w)
				}
			}
			if !strings.Contains(ce.Fix, "Rename or move") {
				t.Errorf("fix %q", ce.Fix)
			}
			if n := e.cloud.writes(); n != 0 {
				t.Errorf("%d requests that write", n)
			}
			if got := e.cloud.ids(); !reflect.DeepEqual(got, before) {
				t.Errorf("cloud changed: %v → %v", before, got)
			}
		})
	}
}

// A collision list is capped.
func TestPushPublicIDCollisionCap(t *testing.T) {
	files := map[string]string{}
	for _, ext := range []string{"jpg", "png", "gif", "webp", "bmp", "tiff", "avif"} {
		for _, stem := range []string{"a", "b", "c", "d"} {
			files[stem+"."+ext] = ext
		}
	}
	e := newEnv(t, "fixed", files)
	_, err := e.run("--push")
	var ce *clierr.Error
	if !errors.As(err, &ce) || ce.Code != clierr.Conflict {
		t.Fatalf("error %v", err)
	}
	if !strings.Contains(ce.Message, "and 2 more") || !strings.Contains(ce.Message, "1 more public ID") {
		t.Errorf("message %q", ce.Message)
	}
}

// On a case-insensitive file system two remote names that differ only in letter case are one
// file: a pull writes neither; the rest of the pull goes on.
func TestPullCaseCollision(t *testing.T) {
	e := newEnv(t, "fixed", nil)
	e.cloud.add(&fakeAsset{PublicID: "f/A", Format: "jpg", data: []byte("upper")})
	e.cloud.add(&fakeAsset{PublicID: "f/a", Format: "jpg", data: []byte("lower")})
	e.cloud.add(&fakeAsset{PublicID: "f/b", Format: "jpg", data: []byte("b")})
	res, err := e.run("--pull")
	if err != nil {
		t.Fatal(err)
	}
	r := rows(res)
	if len(r) != 3 || !strings.HasPrefix(r[0], "A.jpg false conflict f/A 5 CONFLICT:") || !strings.Contains(r[0], `"a.jpg"`) ||
		!strings.HasPrefix(r[1], "a.jpg false conflict f/a 5 CONFLICT:") || !strings.Contains(r[1], `"A.jpg"`) ||
		r[2] != "b.jpg true downloaded f/b 1" {
		t.Errorf("rows %q", r)
	}
	if got := snapshot(t, e.root); !reflect.DeepEqual(got, map[string]string{"./": "", "b.jpg": "b"}) {
		t.Errorf("tree %q", got)
	}
}

// A local file must never delete or overwrite a remote asset it only case-collides with, even
// with --force.
func TestPushCaseCollisionWithForce(t *testing.T) {
	e := newEnv(t, "fixed", map[string]string{"a.jpg": "local", "z.jpg": "Z"})
	e.cloud.add(&fakeAsset{PublicID: "f/A", Format: "jpg", data: []byte("remote")})
	res, err := e.run("--push", "--force")
	if err != nil {
		t.Fatal(err)
	}
	r := rows(res)
	if len(r) != 3 || !strings.HasPrefix(r[0], "A.jpg false conflict f/A 6 CONFLICT:") ||
		!strings.HasPrefix(r[1], "a.jpg false conflict <nil> 5 CONFLICT:") || r[2] != "z.jpg true uploaded f/z 1" {
		t.Errorf("rows %q", r)
	}
	if len(e.cloud.requests("DELETE", "")) != 0 {
		t.Error("a case-colliding asset was deleted")
	}
	if a := e.cloud.find("f/A"); a == nil || string(a.data) != "remote" {
		t.Errorf("f/A touched: %+v", a)
	}
	if got := e.cloud.ids(); !reflect.DeepEqual(got, []string{"f/A", "f/z"}) {
		t.Errorf("ids %v", got)
	}
}

// fileSystems are the two ways a test with names that differ only in letter case runs: on this
// machine's file system (whichever kind it is) and on a simulated case-insensitive one, so
// the case-insensitive behaviour is checked on every machine.
var fileSystems = []struct {
	name string
	fold bool
}{{"this file system", false}, {"case-insensitive (simulated)", true}}

// On a case-sensitive file system a.jpg and A.jpg are two files and two public IDs: a push
// uploads both, and the next push finds both in sync instead of a conflict. On a
// case-insensitive one they are one file, A.jpg (written first), and one public ID.
func TestPushBothSpellingsTwice(t *testing.T) {
	for _, fsys := range fileSystems {
		t.Run(fsys.name, func(t *testing.T) {
			e := newEnvFold(t, "fixed", map[string]string{"a.jpg": "1", "A.jpg": "2"}, fsys.fold)
			want, writes := []string{"f/A", "f/a"}, 2
			if e.caseInsensitive() {
				want, writes = []string{"f/A"}, 1
			}
			e.mustRun("--push")
			if got := e.cloud.ids(); !reflect.DeepEqual(got, want) {
				t.Fatalf("ids %v, want %v", got, want)
			}
			res := e.mustRun("--push", "--force")
			if len(res.Items) != 0 || e.cloud.writes() != writes {
				t.Errorf("second push %q, %d writes in all", rows(res), e.cloud.writes())
			}
		})
	}
}

// The answer at the prompt decides whether the remote-only asset stays: keep is checked again
// before anything is written; yes deletes it first, then uploads.
func TestPromptKeepRechecksCollisions(t *testing.T) {
	for _, c := range []struct {
		answer string
		fail   bool
	}{{"keep", true}, {"yes", false}} {
		t.Run(c.answer, func(t *testing.T) {
			e := newEnv(t, "fixed", map[string]string{"a.png": "P"})
			e.cloud.add(&fakeAsset{PublicID: "f/a", Format: "jpg", data: []byte("J")})
			rc, stderr := e.rc(true, c.answer+"\n")
			res, err := e.opts("--push").Run(rc, []string{e.root, "f"})
			if !strings.Contains(stderr.String(), "Delete them?") {
				t.Fatalf("no prompt: %q", stderr.String())
			}
			if c.fail {
				var ce *clierr.Error
				if !errors.As(err, &ce) || ce.Code != clierr.Conflict || !strings.Contains(ce.Message, "this run keeps it") {
					t.Fatalf("error %v", err)
				}
				if e.cloud.writes() != 0 || string(e.cloud.find("f/a").data) != "J" {
					t.Errorf("%d writes; f/a %q", e.cloud.writes(), e.cloud.find("f/a").data)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := rows(res); !reflect.DeepEqual(got, []string{"a.jpg true deleted f/a 1", "a.png true uploaded f/a 1"}) {
				t.Errorf("rows %q", got)
			}
		})
	}
}

// A deletion that fails leaves the asset there: the upload planned on its public ID is not sent.
func TestFailedDeletionBlocksTheUploadOverIt(t *testing.T) {
	e := newEnv(t, "fixed", map[string]string{"a.png": "P", "b.jpg": "B"})
	e.cloud.add(&fakeAsset{PublicID: "f/a", Format: "jpg", data: []byte("J")})
	e.cloud.onDelete = func(int, []string) (int, string) { return 500, `{"error":{"message":"down"}}` }
	res, err := e.run("--push", "--force")
	if err != nil {
		t.Fatal(err)
	}
	got := rows(res)
	if len(got) != 3 || !strings.HasPrefix(got[0], "a.jpg false") ||
		!strings.HasPrefix(got[1], "a.png false conflict <nil> 1 CONFLICT:The asset f/a was not deleted") || got[2] != "b.jpg true uploaded f/b 1" {
		t.Errorf("rows %q", got)
	}
	if a := e.cloud.find("f/a"); a == nil || string(a.data) != "J" {
		t.Errorf("f/a replaced: %+v", a)
	}
}

// A folder that holds both spellings (case-sensitive file system), or the one file a
// case-insensitive one keeps, synced, pulls cleanly.
func TestPullBothSpellingsInSync(t *testing.T) {
	for _, fsys := range fileSystems {
		t.Run(fsys.name, func(t *testing.T) {
			e := newEnvFold(t, "fixed", map[string]string{"a.jpg": "1", "A.jpg": "2"}, fsys.fold)
			want := "are in sync (2 files)"
			if e.caseInsensitive() {
				want = "are in sync (1 file)"
			}
			e.mustRun("--push")
			res := e.mustRun("--pull")
			if len(res.Items) != 0 || !strings.Contains(res.Outcome, want) {
				t.Errorf("pull %q %q, want %q", rows(res), res.Outcome, want)
			}
		})
	}
}

// A new spelling of a synced name is a new public ID: it is uploaded, nothing else is touched.
// On a case-insensitive file system writing the new spelling changes the synced file instead
// (it keeps its name), and that change is uploaded to its public ID.
func TestPushNewSpelling(t *testing.T) {
	for _, fsys := range fileSystems {
		t.Run(fsys.name, func(t *testing.T) {
			e := newEnvFold(t, "fixed", map[string]string{"a.jpg": "1"}, fsys.fold)
			wantRows, wantIDs := []string{"A.jpg true uploaded f/A 1"}, []string{"f/A", "f/a"}
			if e.caseInsensitive() {
				wantRows, wantIDs = []string{"a.jpg true uploaded f/a 1"}, []string{"f/a"}
			}
			e.mustRun("--push")
			e.write("A.jpg", "2")
			res := e.mustRun("--push", "--force")
			if got := rows(res); !reflect.DeepEqual(got, wantRows) {
				t.Errorf("rows %q, want %q", got, wantRows)
			}
			if got := e.cloud.ids(); !reflect.DeepEqual(got, wantIDs) {
				t.Errorf("ids %v, want %v", got, wantIDs)
			}
			if a := e.cloud.find(wantIDs[len(wantIDs)-1]); e.caseInsensitive() && (a == nil || string(a.data) != "2") {
				t.Errorf("f/a not updated: %+v", a)
			}
		})
	}
}

// Folders spelt differently only in letter case are one folder on macOS and Windows: nothing
// under either is pulled, a local folder counts as a spelling, and the rest goes on.
func TestPullFolderCaseCollision(t *testing.T) {
	e := newEnv(t, "fixed", map[string]string{"t/x.jpg": "X"})
	e.cloud.add(&fakeAsset{PublicID: "f/S/a", Format: "jpg", data: []byte("a")})
	e.cloud.add(&fakeAsset{PublicID: "f/s/b", Format: "jpg", data: []byte("b")})
	e.cloud.add(&fakeAsset{PublicID: "f/T/c", Format: "jpg", data: []byte("c")})
	e.cloud.add(&fakeAsset{PublicID: "f/u/d", Format: "jpg", data: []byte("d")})
	res, err := e.run("--pull", "--force")
	if err != nil {
		t.Fatal(err)
	}
	got := rows(res)
	if len(got) != 5 || !strings.HasPrefix(got[0], "S/a.jpg false conflict f/S") || !strings.Contains(got[0], `"S/" and "s/"`) ||
		!strings.HasPrefix(got[1], "T/c.jpg false conflict f/T/c") || !strings.Contains(got[1], `"T/" and "t/"`) ||
		!strings.HasPrefix(got[2], "s/b.jpg false conflict f/s/b") ||
		!strings.HasPrefix(got[3], "t/x.jpg false conflict <nil> 1") || got[4] != "u/d.jpg true downloaded f/u/d 1" {
		t.Errorf("rows %q", got)
	}
	if got := snapshot(t, e.root); !reflect.DeepEqual(got, map[string]string{"./": "", "t/": "", "t/x.jpg": "X", "u/": "", "u/d.jpg": "d"}) {
		t.Errorf("tree %q", got)
	}
}

// nfcName and nfdName are one name, "café", precomposed (NFC) and decomposed (NFD): two public
// IDs for the service, one file on macOS.
const (
	nfcName = "café"
	nfdName = "café"
)

// A pull of two assets whose names differ only in Unicode normalisation, where the file system
// keeps them as one file: neither is written (no silent overwrite), both are conflicts naming
// each other, the rest is pulled. The file system's answer is simulated, so this runs on any
// machine.
func TestPullUnicodeCollision(t *testing.T) {
	e := newEnv(t, "fixed", nil)
	e.names = fsname.Simulated(fsname.Folding{Case: true, Unicode: true})
	e.cloud.add(&fakeAsset{PublicID: "f/" + nfcName, Format: "jpg", data: []byte("nfc")})
	e.cloud.add(&fakeAsset{PublicID: "f/" + nfdName, Format: "jpg", data: []byte("nfd")})
	e.cloud.add(&fakeAsset{PublicID: "f/b", Format: "jpg", data: []byte("b")})
	res, err := e.run("--pull")
	if err != nil {
		t.Fatal(err)
	}
	r := rows(res)
	if len(r) != 3 || r[0] != "b.jpg true downloaded f/b 1" ||
		!strings.HasPrefix(r[1], nfdName+".jpg false conflict f/"+nfdName+" 3 CONFLICT:") ||
		!strings.HasPrefix(r[2], nfcName+".jpg false conflict f/"+nfcName+" 3 CONFLICT:") ||
		!strings.Contains(r[1], `"`+nfcName+`.jpg"`) || !strings.Contains(r[2], `"`+nfdName+`.jpg"`) {
		t.Errorf("rows %q", r)
	}
	if got := snapshot(t, e.root); !reflect.DeepEqual(got, map[string]string{"./": "", "b.jpg": "b"}) {
		t.Errorf("tree %q", got)
	}
}

// The same pull on this machine's own file system: where it keeps the two names apart (Linux,
// Windows), both are pulled; where it folds them (macOS), neither is written. Both branches of
// the product run on every machine: TestPullUnicodeCollision simulates the folding one.
func TestPullUnicodeNamesOnThisFileSystem(t *testing.T) {
	e := newEnv(t, "fixed", nil)
	e.cloud.add(&fakeAsset{PublicID: "f/" + nfcName, Format: "jpg", data: []byte("nfc")})
	e.cloud.add(&fakeAsset{PublicID: "f/" + nfdName, Format: "jpg", data: []byte("nfd")})
	res, err := e.run("--pull")
	if err != nil {
		t.Fatal(err)
	}
	r := rows(res)
	if fsname.FoldsUnicode(runtime.GOOS) {
		if len(r) != 2 || !strings.Contains(r[0], "false conflict") || !strings.Contains(r[1], "false conflict") {
			t.Errorf("folding file system: rows %q", r)
		}
		if got := snapshot(t, e.root); !reflect.DeepEqual(got, map[string]string{"./": ""}) {
			t.Errorf("folding file system: tree %q", got)
		}
		return
	}
	want := map[string]string{"./": "", nfcName + ".jpg": "nfc", nfdName + ".jpg": "nfd"}
	if got := snapshot(t, e.root); len(r) != 2 || !reflect.DeepEqual(got, want) {
		t.Errorf("rows %q, tree %q", r, got)
	}
}

// The last check before a new file is renamed into place: when the file system already has a
// file under a name it keeps as the same (one the plan could not foresee, here because the
// probe said nothing folds), the second download is not written over the first. It fails with
// CONFLICT naming both; the first is kept intact. Simulated, so it runs on any machine.
func TestPullNeverReplacesAFileUnderAnotherSpelling(t *testing.T) {
	e := newEnv(t, "fixed", nil)
	e.names = fsname.SimulatedDisk(fsname.Folding{}, fsname.Folding{Case: true, Unicode: true})
	e.cloud.add(&fakeAsset{PublicID: "f/" + nfcName, Format: "jpg", data: []byte("nfc")})
	e.cloud.add(&fakeAsset{PublicID: "f/" + nfdName, Format: "jpg", data: []byte("nfd")})
	res, err := e.run("--pull")
	if err != nil {
		t.Fatal(err)
	}
	ok, conflicts := 0, 0
	for _, it := range res.Items {
		switch {
		case it.OK:
			ok++
		case it.Error != nil && it.Error.Code == string(clierr.Conflict) &&
			strings.Contains(it.Error.Message, "keeps as the same file") && actionOf(it) == ActionConflict:
			conflicts++
		}
	}
	if ok != 1 || conflicts != 1 {
		t.Errorf("rows %q", rows(res))
	}
	got := snapshot(t, e.root)
	if len(got) != 2 {
		t.Errorf("tree %q", got)
	}
	for name, content := range got {
		if name != "./" && content != map[string]string{nfcName + ".jpg": "nfc", nfdName + ".jpg": "nfd"}[name] {
			t.Errorf("%s holds %q", name, content)
		}
	}
}

// actionOf is an item's action field.
func actionOf(it output.ItemOutcome) any {
	for _, f := range it.Fields {
		if f.Name == FieldAction {
			return f.Value
		}
	}
	return nil
}

// Under macOS's rules, with nothing simulated (this machine's disk, read by the production
// code), two assets whose names differ only in normalisation are both conflicts and neither is
// written; under Linux's and Windows' rules both are pulled where the disk keeps them apart.
func TestPullUnicodeByPlatformRule(t *testing.T) {
	for _, goos := range []string{"darwin", "ios", "linux", "windows"} {
		e := newEnv(t, "fixed", nil)
		e.goos = goos
		e.cloud.add(&fakeAsset{PublicID: "f/" + nfcName, Format: "jpg", data: []byte("nfc")})
		e.cloud.add(&fakeAsset{PublicID: "f/" + nfdName, Format: "jpg", data: []byte("nfd")})
		res, err := e.run("--pull")
		if err != nil {
			t.Fatal(err)
		}
		folds := goos == "darwin" || goos == "ios"
		// This machine's disk: on a Mac it folds normalisation whatever rule the run follows,
		// and the last check then refuses the second of two downloads the plan allowed.
		diskFolds := fsname.FoldsUnicode(runtime.GOOS)
		conflicts := 0
		for _, it := range res.Items {
			if actionOf(it) == ActionConflict {
				conflicts++
			}
		}
		wantConflicts, wantTree := 0, 3
		switch {
		case folds:
			wantConflicts, wantTree = 2, 1
		case diskFolds:
			wantConflicts, wantTree = 1, 2
		}
		if conflicts != wantConflicts || len(snapshot(t, e.root)) != wantTree {
			t.Errorf("%s: rows %q, tree %q", goos, rows(res), snapshot(t, e.root))
		}
	}
}

// A file another program creates at a new file's name while it downloads is never replaced:
// the hard link that places the file fails in one step, and the item is a CONFLICT with action
// conflict; that file keeps its bytes and no temporary file is left.
func TestPullNeverReplacesAFileThatAppeared(t *testing.T) {
	e := newEnv(t, "fixed", map[string]string{"keep.txt": "K"})
	e.cloud.add(&fakeAsset{PublicID: "f/new", Format: "jpg", data: []byte("remote")})
	e.cloud.deliver = func(a *fakeAsset) []byte {
		if err := os.WriteFile(filepath.Join(e.root, "new.jpg"), []byte("theirs"), 0o600); err != nil {
			t.Error(err)
		}
		return a.data
	}
	res, err := e.run("--pull", "-K")
	if err != nil {
		t.Fatal(err)
	}
	r := rows(res)
	if len(r) != 2 || r[0] != "keep.txt true kept <nil> 1" || actionOf(res.Items[1]) != ActionConflict ||
		res.Items[1].Error == nil || res.Items[1].Error.Code != string(clierr.Conflict) || !strings.Contains(r[1], "appeared") {
		t.Errorf("rows %q", r)
	}
	if got := snapshot(t, e.root); !reflect.DeepEqual(got, map[string]string{"./": "", "keep.txt": "K", "new.jpg": "theirs"}) {
		t.Errorf("tree %q", got)
	}
}

// The window the read-only check cannot close: another program creates the file after the check
// and before the file is placed. The hard link fails in one step, so that file is not replaced:
// the item is a CONFLICT with action conflict and the file keeps its bytes. (A rename in the
// link's place would replace it, and this test would fail.)
func TestPullNeverReplacesAFileCreatedAfterTheCheck(t *testing.T) {
	e := newEnv(t, "fixed", nil)
	e.cloud.add(&fakeAsset{PublicID: "f/new", Format: "jpg", data: []byte("remote")})
	o := e.opts("--pull")
	hooked := 0
	o.beforePlace = func(dest string) {
		hooked++
		if err := os.WriteFile(dest, []byte("theirs"), 0o600); err != nil {
			t.Error(err)
		}
	}
	rc, _ := e.rc(false, "")
	res, err := o.Run(rc, []string{e.root, "f"})
	if err != nil {
		t.Fatal(err)
	}
	r := rows(res)
	if hooked != 1 || len(r) != 1 || actionOf(res.Items[0]) != ActionConflict || res.Items[0].Error == nil ||
		res.Items[0].Error.Code != string(clierr.Conflict) || !strings.Contains(r[0], "appeared") {
		t.Errorf("hooked %d, rows %q", hooked, r)
	}
	if got := snapshot(t, e.root); !reflect.DeepEqual(got, map[string]string{"./": "", "new.jpg": "theirs"}) {
		t.Errorf("tree %q", got)
	}
}
