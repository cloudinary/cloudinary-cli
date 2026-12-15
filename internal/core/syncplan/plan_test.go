package syncplan

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// The rules here are checked against the old CLI's code in oldcli_test.go. This file covers
// the rules that are new (record, conflicts, unsafe names, unreadable files) and the shape of
// the plan, from reading the code.

func lf(rel, content string) LocalFile {
	return LocalFile{Rel: rel, Abs: "/l/" + rel, Size: int64(len(content)), MD5: md5hex(content)}
}

func fixedImg(id, pid, content string) RemoteAsset {
	a := RemoteAsset{AssetID: id, PublicID: pid, Format: "jpg", ResourceType: "image", Type: "upload", AccessMode: "public"}
	if content != "" {
		a.ETag = md5hex(content)
	}
	return a
}

func dynImg(id, folder, name, content string) RemoteAsset {
	a := fixedImg(id, "rnd"+id, content)
	a.AssetFolder, a.DisplayName, a.HasDisplayName, a.HasAssetFolder = folder, name, true, true
	return a
}

// testNow is the planner's clock in these tests.
var testNow = time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)

// line is one item in short form: action, key, local rel, asset ID, target.
type line struct{ Action, Key, Local, Remote, Target string }

func lines(p Plan) []line {
	out := []line{}
	for _, it := range p.Items {
		l := line{Action: string(it.Action), Key: it.Key, Target: it.Target}
		if it.Local != nil {
			l.Local = it.Local.Rel
		}
		if it.Remote != nil {
			l.Remote = it.Remote.AssetID
		}
		if it.Reason == "" {
			l.Action += " (no reason)"
		}
		out = append(out, l)
	}
	return out
}

func TestBuildRules(t *testing.T) {
	rec := func(entries map[string]Entry) *Record { return &Record{Version: RecordVersion, Entries: entries} }
	fresh := func(md5, id string) Entry {
		return Entry{MD5: md5, AssetID: id, UploadedAt: testNow.Add(-time.Minute).Format(time.RFC3339)}
	}
	conf := func(as ...RemoteAsset) map[string]RemoteAsset {
		m := map[string]RemoteAsset{}
		for _, a := range as {
			m[a.AssetID] = a
		}
		return m
	}
	cases := []struct {
		name string
		in   Input
		want []line
	}{
		{
			name: "push: new, changed, equal, remote only, missing etag",
			in: Input{Direction: Push, Mode: ModeFixed, RemoteFolder: "f",
				Local:  []LocalFile{lf("new.jpg", "N"), lf("changed.jpg", "C2"), lf("same.jpg", "S"), lf("noetag.jpg", "E")},
				Remote: []RemoteAsset{fixedImg("1", "f/changed", "C1"), fixedImg("2", "f/same", "S"), fixedImg("3", "f/remote", "R"), fixedImg("4", "f/noetag", "")}},
			want: []line{
				{"upload", "changed.jpg", "changed.jpg", "1", "f"},
				{"upload", "new.jpg", "new.jpg", "", "f"},
				{"upload", "noetag.jpg", "noetag.jpg", "4", "f"},
				{"delete-remote", "remote.jpg", "", "3", ""},
				{"in-sync", "same.jpg", "same.jpg", "2", ""},
			},
		},
		{
			name: "pull: changed downloads over the local name, remote only, local only",
			in: Input{Direction: Pull, Mode: ModeFixed, RemoteFolder: "f",
				Local:  []LocalFile{lf("Changed.JPEG", "C2"), lf("local.jpg", "L")},
				Remote: []RemoteAsset{fixedImg("1", "f/Changed", "C1"), fixedImg("2", "f/sub/remote", "R")}},
			want: []line{
				{"download", "Changed.jpg", "Changed.JPEG", "1", "Changed.JPEG"},
				{"delete-local", "local.jpg", "local.jpg", "", ""},
				{"download", "sub/remote.jpg", "", "2", "sub/remote.jpg"},
			},
		},
		{
			name: "record: just uploaded and missing from search, confirmed",
			in: Input{Direction: Push, Mode: ModeFixed, RemoteFolder: "f", Now: testNow,
				Local:     []LocalFile{lf("a.jpg", "A"), lf("b.jpg", "B")},
				Record:    rec(map[string]Entry{"a.jpg": fresh(md5hex("A"), "ida"), "b.jpg": fresh(md5hex("B"), "idb")}),
				Confirmed: conf(fixedImg("ida", "f/a", "A"))},
			want: []line{
				{"in-sync", "a.jpg", "a.jpg", "ida", ""},
				{"upload", "b.jpg", "b.jpg", "", "f"}, // not confirmed: ignored
			},
		},
		{
			name: "record: confirmed without an etag, the record's MD5 decides",
			in: Input{Direction: Push, Mode: ModeFixed, RemoteFolder: "f", Now: testNow,
				Local:     []LocalFile{lf("a.jpg", "A")},
				Record:    rec(map[string]Entry{"a.jpg": fresh(md5hex("A"), "ida")}),
				Confirmed: conf(fixedImg("ida", "f/a", ""))},
			want: []line{{"in-sync", "a.jpg", "a.jpg", "ida", ""}},
		},
		{
			name: "record: file changed since the recorded upload",
			in: Input{Direction: Push, Mode: ModeFixed, RemoteFolder: "f", Now: testNow,
				Local:     []LocalFile{lf("a.jpg", "A2")},
				Record:    rec(map[string]Entry{"a.jpg": fresh(md5hex("A"), "ida")}),
				Confirmed: conf(fixedImg("ida", "f/a", "A"))},
			want: []line{{"upload", "a.jpg", "a.jpg", "", "f"}},
		},
		{
			// The listing decides; a record never overrides a listed etag.
			name: "record: push, listed under this name with another etag",
			in: Input{Direction: Push, Mode: ModeFixed, RemoteFolder: "f", Now: testNow,
				Local:  []LocalFile{lf("a.jpg", "A2")},
				Remote: []RemoteAsset{fixedImg("ida", "f/a", "A1")},
				Record: rec(map[string]Entry{"a.jpg": fresh(md5hex("A2"), "ida")})},
			want: []line{{"upload", "a.jpg", "a.jpg", "ida", "f"}},
		},
		{
			name: "record: pull, a listed asset's etag decides",
			in: Input{Direction: Pull, Mode: ModeFixed, RemoteFolder: "f", Now: testNow,
				Local:  []LocalFile{lf("a.jpg", "A2")},
				Remote: []RemoteAsset{fixedImg("ida", "f/a", "A1")},
				Record: rec(map[string]Entry{"a.jpg": fresh(md5hex("A2"), "ida")})},
			want: []line{{"download", "a.jpg", "a.jpg", "ida", "a.jpg"}},
		},
		{
			name: "record: pull keeps a just-pushed file the index has not seen",
			in: Input{Direction: Pull, Mode: ModeDynamic, RemoteFolder: "f", Now: testNow,
				Local:     []LocalFile{lf("a.jpg", "A")},
				Record:    rec(map[string]Entry{"a.jpg": fresh(md5hex("A"), "new")}),
				Confirmed: conf(dynImg("new", "f", "a", "A"))},
			want: []line{{"in-sync", "a.jpg", "a.jpg", "new", ""}},
		},
		{
			// The old asset is listed with an older etag: the listing decides, the file goes up
			// again, replacing the listed asset in place.
			name: "record: dynamic re-upload not indexed yet; the old asset is still listed",
			in: Input{Direction: Push, Mode: ModeDynamic, RemoteFolder: "f", Now: testNow,
				Local:     []LocalFile{lf("a.jpg", "A2")},
				Remote:    []RemoteAsset{dynImg("old", "f", "a", "A1")},
				Record:    rec(map[string]Entry{"a.jpg": fresh(md5hex("A2"), "new")}),
				Confirmed: conf(dynImg("new", "f", "a", "A2"))},
			want: []line{{"upload", "a.jpg", "a.jpg", "old", "f"}},
		},
		{
			name: "record: asset listed under another name is not trusted",
			in: Input{Direction: Push, Mode: ModeFixed, RemoteFolder: "f", Now: testNow,
				Local:  []LocalFile{lf("a.jpg", "A")},
				Remote: []RemoteAsset{fixedImg("ida", "f/renamed", "A")},
				Record: rec(map[string]Entry{"a.jpg": fresh(md5hex("A"), "ida")})},
			want: []line{
				{"upload", "a.jpg", "a.jpg", "", "f"},
				{"delete-remote", "renamed.jpg", "", "ida", ""},
			},
		},
		{
			// Confirmed, but in another folder.
			name: "record: confirmed asset in another folder is not trusted (fixed)",
			in: Input{Direction: Push, Mode: ModeFixed, RemoteFolder: "f", Now: testNow,
				Local:     []LocalFile{lf("a.jpg", "A")},
				Record:    rec(map[string]Entry{"a.jpg": fresh(md5hex("A"), "ida")}),
				Confirmed: conf(fixedImg("ida", "elsewhere/a", "A"))},
			want: []line{{"upload", "a.jpg", "a.jpg", "", "f"}},
		},
		{
			name: "record: confirmed asset in another folder is not trusted (dynamic)",
			in: Input{Direction: Push, Mode: ModeDynamic, RemoteFolder: "f", Now: testNow,
				Local:     []LocalFile{lf("a.jpg", "A")},
				Record:    rec(map[string]Entry{"a.jpg": fresh(md5hex("A"), "ida")}),
				Confirmed: conf(dynImg("ida", "marketing/live", "a", "A"))},
			want: []line{{"upload", "a.jpg", "a.jpg", "", "f"}},
		},
		{
			name: "record: confirmed asset with another display name is not trusted",
			in: Input{Direction: Push, Mode: ModeDynamic, RemoteFolder: "f", Now: testNow,
				Local:     []LocalFile{lf("a.jpg", "A")},
				Record:    rec(map[string]Entry{"a.jpg": fresh(md5hex("A"), "ida")}),
				Confirmed: conf(dynImg("ida", "f", "renamed", "A"))},
			want: []line{{"upload", "a.jpg", "a.jpg", "", "f"}},
		},
		{
			name: "record: confirmed without asset_folder is not trusted",
			in: Input{Direction: Push, Mode: ModeDynamic, RemoteFolder: "f", Now: testNow,
				Local:  []LocalFile{lf("a.jpg", "A")},
				Record: rec(map[string]Entry{"a.jpg": fresh(md5hex("A"), "ida")}),
				Confirmed: conf(func() RemoteAsset {
					a := dynImg("ida", "f", "a", "A")
					a.HasAssetFolder = false
					return a
				}())},
			want: []line{{"upload", "a.jpg", "a.jpg", "", "f"}},
		},
		{
			// With no listing: the confirmed etag differs (changed elsewhere).
			name: "record: confirmed etag differs from the file",
			in: Input{Direction: Push, Mode: ModeFixed, RemoteFolder: "f", Now: testNow,
				Local:     []LocalFile{lf("a.jpg", "A")},
				Record:    rec(map[string]Entry{"a.jpg": fresh(md5hex("A"), "ida")}),
				Confirmed: conf(fixedImg("ida", "f/a", "other"))},
			want: []line{{"upload", "a.jpg", "a.jpg", "", "f"}},
		},
		{
			name: "record: an entry older than the window is ignored",
			in: Input{Direction: Push, Mode: ModeFixed, RemoteFolder: "f", Now: testNow,
				Local: []LocalFile{lf("a.jpg", "A")},
				Record: rec(map[string]Entry{"a.jpg": {MD5: md5hex("A"), AssetID: "ida",
					UploadedAt: testNow.Add(-RecordWindow).Format(time.RFC3339)}}),
				Confirmed: conf(fixedImg("ida", "f/a", "A"))},
			want: []line{{"upload", "a.jpg", "a.jpg", "", "f"}},
		},
		{
			name: "record: an entry just inside the window is used",
			in: Input{Direction: Push, Mode: ModeFixed, RemoteFolder: "f", Now: testNow,
				Local: []LocalFile{lf("a.jpg", "A")},
				Record: rec(map[string]Entry{"a.jpg": {MD5: md5hex("A"), AssetID: "ida",
					UploadedAt: testNow.Add(-RecordWindow + time.Second).Format(time.RFC3339)}}),
				Confirmed: conf(fixedImg("ida", "f/a", "A"))},
			want: []line{{"in-sync", "a.jpg", "a.jpg", "ida", ""}},
		},
		{
			name: "record: no clock, no record",
			in: Input{Direction: Push, Mode: ModeFixed, RemoteFolder: "f",
				Local:     []LocalFile{lf("a.jpg", "A")},
				Record:    rec(map[string]Entry{"a.jpg": fresh(md5hex("A"), "ida")}),
				Confirmed: conf(fixedImg("ida", "f/a", "A"))},
			want: []line{{"upload", "a.jpg", "a.jpg", "", "f"}},
		},
		{
			name: "unreadable local folder: nothing under it is deleted on push",
			in: Input{Direction: Push, Mode: ModeFixed, RemoteFolder: "rf",
				Local:    []LocalFile{lf("a.jpg", "A")},
				Problems: []Problem{{Rel: "sub", Dir: true, Err: ioErr("cannot read", "fix it")}},
				Remote:   []RemoteAsset{fixedImg("1", "rf/a", "A"), fixedImg("2", "rf/only", "O"), fixedImg("3", "rf/sub/b", "B"), fixedImg("4", "rf/sub/deep/c", "C"), fixedImg("5", "rf/subway", "W")}},
			want: []line{
				{"in-sync", "a.jpg", "a.jpg", "1", ""},
				{"delete-remote", "only.jpg", "", "2", ""},
				{"conflict", "sub", "", "", ""},
				{"conflict", "sub/b.jpg", "", "3", ""},
				{"conflict", "sub/deep/c.jpg", "", "4", ""},
				{"delete-remote", "subway.jpg", "", "5", ""},
			},
		},
		{
			name: "unreadable local folder: nothing under it is downloaded on pull",
			in: Input{Direction: Pull, Mode: ModeFixed, RemoteFolder: "rf",
				Problems: []Problem{{Rel: "sub", Dir: true, Err: ioErr("cannot read", "fix it")}},
				Remote:   []RemoteAsset{fixedImg("3", "rf/sub/b", "B"), fixedImg("2", "rf/only", "O")}},
			want: []line{
				{"download", "only.jpg", "", "2", "only.jpg"},
				{"conflict", "sub", "", "", ""},
				{"conflict", "sub/b.jpg", "", "3", ""},
			},
		},
		{
			name: "hidden remote paths are skipped without -H, on pull and push",
			in: Input{Direction: Pull, Mode: ModeDynamic, RemoteFolder: "f",
				Remote: []RemoteAsset{dynImg("1", "f/.cache", "x", "X"), dynImg("2", "f", ".dot", "D"), dynImg("3", "f", "ok", "O")}},
			want: []line{
				{"skip", ".cache/x.jpg", "", "1", ""},
				{"skip", ".dot.jpg", "", "2", ""},
				{"download", "ok.jpg", "", "3", "ok.jpg"},
			},
		},
		{
			name: "hidden remote paths are skipped without -H on push",
			in: Input{Direction: Push, Mode: ModeDynamic, RemoteFolder: "f",
				Remote: []RemoteAsset{dynImg("1", "f/.cache", "x", "X")}},
			want: []line{{"skip", ".cache/x.jpg", "", "1", ""}},
		},
		{
			name: "hidden remote paths sync with -H",
			in: Input{Direction: Pull, Mode: ModeDynamic, RemoteFolder: "f", IncludeHidden: true,
				Remote: []RemoteAsset{dynImg("1", "f/.cache", "x", "X")}},
			want: []line{{"download", ".cache/x.jpg", "", "1", ".cache/x.jpg"}},
		},
		{
			name: "conflict: two local files with one key",
			in: Input{Direction: Push, Mode: ModeFixed, RemoteFolder: "f",
				Local:  []LocalFile{lf("a.JPG", "1"), lf("a.jpeg", "2"), lf("b.png", "B")},
				Remote: []RemoteAsset{fixedImg("1", "f/a", "1")}},
			want: []line{
				{"conflict", "a.jpg", "", "1", ""},
				{"conflict", "a.jpg", "a.JPG", "", ""},
				{"conflict", "a.jpg", "a.jpeg", "", ""},
				{"upload", "b.png", "b.png", "", "f"},
			},
		},
		{
			name: "conflict: name map sends a local file onto another local file's name",
			in: Input{Direction: Pull, Mode: ModeFixed, RemoteFolder: "f",
				Local:   []LocalFile{lf("a b.jpg", "X"), lf("a_b.jpg", "Y")},
				Remote:  []RemoteAsset{fixedImg("1", "f/a_b", "X")},
				NameMap: NameMap{"a b.jpg": "a_b.jpg"}},
			want: []line{
				{"conflict", "a b.jpg", "a b.jpg", "", ""},
				{"conflict", "a_b.jpg", "", "1", ""},
				{"conflict", "a_b.jpg", "a_b.jpg", "", ""},
			},
		},
		{
			name: "conflict: matched duplicate takes a name a listed asset has",
			in: Input{Direction: Pull, Mode: ModeDynamic, RemoteFolder: "f",
				Local:  []LocalFile{lf("x (1).jpg", "D2")},
				Remote: []RemoteAsset{dynImg("1", "f", "x", "D1"), dynImg("2", "f", "x", "D2"), dynImg("3", "f", "x (1)", "R")}},
			want: []line{
				{"conflict", "x (1).jpg", "", "2", ""},
				{"conflict", "x (1).jpg", "", "3", ""},
				{"conflict", "x (1).jpg", "x (1).jpg", "", ""},
				{"download", "x (2).jpg", "", "1", "x (2).jpg"},
			},
		},
		{
			name: "name map: sanitised name in sync, entry for a gone file dropped",
			in: Input{Direction: Push, Mode: ModeFixed, RemoteFolder: "f",
				Local:   []LocalFile{lf("my file.JPEG", "M")},
				Remote:  []RemoteAsset{fixedImg("1", "f/my_file", "M"), fixedImg("2", "f/gone_", "G")},
				NameMap: NameMap{"my file.jpeg": "my_file.JPG", "gone.jpg": "gone_.jpg"}},
			want: []line{
				{"delete-remote", "gone_.jpg", "", "2", ""},
				{"in-sync", "my file.jpg", "my file.JPEG", "1", ""},
			},
		},
		{
			name: "unreadable local file: the asset of its name is neither deleted nor downloaded",
			in: Input{Direction: Push, Mode: ModeFixed, RemoteFolder: "f",
				Problems: []Problem{{Rel: "bad.JPG", Err: ioErr("cannot read", "fix it")}},
				Remote:   []RemoteAsset{fixedImg("1", "f/bad", "B")}},
			want: []line{
				{"conflict", "bad.jpg", "", "", ""},
				{"conflict", "bad.jpg", "", "1", ""},
			},
		},
		{
			name: "hostile remote names on pull",
			in: Input{Direction: Pull, Mode: ModeDynamic, RemoteFolder: "f",
				Remote: []RemoteAsset{
					dynImg("1", "f", "../../x", "1"), dynImg("2", "f", `a\..\b`, "2"), dynImg("3", "f", "new\nline", "3"),
					dynImg("4", "f/../..", "up", "4"), dynImg("5", "f", strings.Repeat("n", 300), "5"), dynImg("6", "f", "ok", "6"),
					dynImg("7", "f", "a//b", "7")}},
			want: []line{
				{"conflict", "../up.jpg", "", "4", ""},
				{"conflict", "../x.jpg", "", "1", ""},
				{"download", "a/b.jpg", "", "7", "a/b.jpg"},
				{"conflict", `a\..\b.jpg`, "", "2", ""},
				{"conflict", "new\nline.jpg", "", "3", ""},
				{"conflict", strings.Repeat("n", 300) + ".jpg", "", "5", ""},
				{"download", "ok.jpg", "", "6", "ok.jpg"},
			},
		},
		{
			name: "hostile remote names on push are only remote deletions",
			in: Input{Direction: Push, Mode: ModeFixed, RemoteFolder: "f",
				Remote: []RemoteAsset{fixedImg("1", "f/../x", "1")}},
			want: []line{{"delete-remote", "../x.jpg", "", "1", ""}},
		},
		{
			name: "the name map file itself is never synced",
			in: Input{Direction: Push, Mode: ModeFixed, RemoteFolder: "f",
				Local:  []LocalFile{lf(MetaFile, "{}"), lf("sub/"+MetaFile, "{}")},
				Remote: []RemoteAsset{{AssetID: "1", PublicID: "f/" + MetaFile, ResourceType: "raw", Type: "upload"}}},
			want: []line{},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p, err := Build(c.in)
			if err != nil {
				t.Fatal(err)
			}
			if got := lines(p); !reflect.DeepEqual(got, c.want) {
				t.Errorf("plan:\n got %q\nwant %q%s", got, c.want, dump(p))
			}
			total := 0
			for _, n := range p.Counts {
				total += n
			}
			if total != len(p.Items) {
				t.Errorf("counts %v for %d items", p.Counts, len(p.Items))
			}
		})
	}
}

func TestBuildUploadParams(t *testing.T) {
	local := []LocalFile{lf("top.jpg", "T"), lf("a/b/deep.png", "D")}
	for _, c := range []struct {
		mode   Mode
		folder string
		want   map[string][]Param
	}{
		{ModeFixed, "/r/", map[string][]Param{
			"top.jpg":      {{"use_filename", "1"}, {"unique_filename", "0"}, {"invalidate", "1"}, {"folder", "r"}},
			"a/b/deep.png": {{"use_filename", "1"}, {"unique_filename", "0"}, {"invalidate", "1"}, {"folder", "r/a/b"}},
		}},
		{ModeFixed, "", map[string][]Param{
			"top.jpg":      {{"use_filename", "1"}, {"unique_filename", "0"}, {"invalidate", "1"}},
			"a/b/deep.png": {{"use_filename", "1"}, {"unique_filename", "0"}, {"invalidate", "1"}, {"folder", "a/b"}},
		}},
		{ModeDynamic, "r", map[string][]Param{
			"top.jpg":      {{"use_filename_as_display_name", "1"}, {"asset_folder", "r"}},
			"a/b/deep.png": {{"use_filename_as_display_name", "1"}, {"asset_folder", "r/a/b"}},
		}},
		{ModeDynamic, "", map[string][]Param{
			"top.jpg":      {{"use_filename_as_display_name", "1"}},
			"a/b/deep.png": {{"use_filename_as_display_name", "1"}, {"asset_folder", "a/b"}},
		}},
	} {
		p, err := Build(Input{Direction: Push, Mode: c.mode, RemoteFolder: c.folder, Local: local})
		if err != nil {
			t.Fatal(err)
		}
		got := map[string][]Param{}
		for _, it := range p.Items {
			if it.Action != Upload || it.ResourceType != "auto" {
				t.Fatalf("%+v", it)
			}
			got[it.Local.Rel] = it.Params
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s %q: %v", c.mode, c.folder, got)
		}
	}
}

func TestBuildIsDeterministic(t *testing.T) {
	local := []LocalFile{lf("b.jpg", "B"), lf("a.jpg", "A"), lf("c/d.jpg", "X"), lf("img.jpg", "I2")}
	remote := []RemoteAsset{dynImg("9", "f", "img", "I1"), dynImg("8", "f", "img", "I2"), dynImg("7", "f", "img", "I3"),
		dynImg("6", "f/c", "d", "Y"), dynImg("5", "f", "z", "Z")}
	first, err := Build(Input{Direction: Push, Mode: ModeDynamic, RemoteFolder: "f", Local: local, Remote: remote})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		// Reversed input order: the local order must not matter, and equal created_at values
		// keep the listing order, so reverse only the local files.
		rev := make([]LocalFile, len(local))
		for j := range local {
			rev[j] = local[len(local)-1-j]
		}
		p, _ := Build(Input{Direction: Push, Mode: ModeDynamic, RemoteFolder: "f", Local: rev, Remote: remote})
		if !reflect.DeepEqual(lines(p), lines(first)) {
			t.Fatalf("run %d differs:\n%v\n%v", i, lines(p), lines(first))
		}
	}
	for i := 1; i < len(first.Items); i++ {
		if first.Items[i-1].Key > first.Items[i].Key {
			t.Fatalf("not sorted by key: %v", lines(first))
		}
	}
	want := map[Action]int{Upload: 3, InSync: 1, DeleteRemote: 3}
	if !reflect.DeepEqual(first.Counts, want) {
		t.Errorf("counts %v, want %v", first.Counts, want)
	}
	if !reflect.DeepEqual(first.DuplicateNames, map[string][]string{"img.jpg": {"7", "8", "9"}}) {
		t.Errorf("duplicates %v", first.DuplicateNames)
	}
}

func TestBuildRejectsBadInput(t *testing.T) {
	for _, in := range []Input{{Direction: "both", Mode: ModeFixed}, {Direction: Push, Mode: "FIXED"}} {
		_, err := Build(in)
		var ce *clierr.Error
		if !errors.As(err, &ce) || ce.Code != clierr.Usage || ce.Fix == "" {
			t.Errorf("%+v: %v", in, err)
		}
	}
}

func TestPlanNameMapIsNormalised(t *testing.T) {
	p, err := Build(Input{Direction: Push, Mode: ModeFixed, RemoteFolder: "f",
		Local:   []LocalFile{lf("My File.JPEG", "M")},
		Remote:  []RemoteAsset{fixedImg("1", "f/My_File", "M")},
		NameMap: NameMap{"My File.JPEG": "My_File.JPG"}})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(p.NameMap, NameMap{"My File.jpg": "My_File.jpg"}) {
		t.Errorf("name map %v", p.NameMap)
	}
}
