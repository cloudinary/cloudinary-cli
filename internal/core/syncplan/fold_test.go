package syncplan

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/fsname"
)

// Names that differ only in letter case are one file on a case-insensitive file system (macOS,
// Windows). The plan treats them the same way on every OS, so a synced folder can move between
// machines: a remote asset is never downloaded over, deleted for, or overwritten by a name it
// only case-collides with.
func TestCaseFoldCollisions(t *testing.T) {
	cases := []struct {
		name string
		in   Input
		want []line
		// reasons each conflict item's reason must mention
		mention []string
	}{
		{
			name: "pull: two remote assets that fold together are neither written; the rest is pulled",
			in: Input{Direction: Pull, Mode: ModeFixed, RemoteFolder: "f",
				Remote: []RemoteAsset{fixedImg("1", "f/A", "X"), fixedImg("2", "f/a", "Y"), fixedImg("3", "f/b", "B")}},
			want: []line{
				{"conflict", "A.jpg", "", "1", ""},
				{"conflict", "a.jpg", "", "2", ""},
				{"download", "b.jpg", "", "3", "b.jpg"},
			},
			mention: []string{`"A.jpg"`, `"a.jpg"`},
		},
		{
			name: "pull: folder parts count (Photos/a vs photos/a)",
			in: Input{Direction: Pull, Mode: ModeFixed, RemoteFolder: "f",
				Remote: []RemoteAsset{fixedImg("1", "f/Photos/a", "X"), fixedImg("2", "f/photos/a", "Y")}},
			want: []line{
				{"conflict", "Photos/a.jpg", "", "1", ""},
				{"conflict", "photos/a.jpg", "", "2", ""},
			},
			mention: []string{`"Photos/a.jpg"`, `"photos/a.jpg"`},
		},
		{
			// On macOS both land in one folder, which the next run
			// would report as a conflict for ever.
			name: "pull: folders spelt differently collide, whatever the file names",
			in: Input{Direction: Pull, Mode: ModeFixed, RemoteFolder: "f",
				Remote: []RemoteAsset{fixedImg("1", "f/Photos/a", "X"), fixedImg("2", "f/photos/b", "Y"), fixedImg("3", "f/z", "Z")}},
			want: []line{
				{"conflict", "Photos/a.jpg", "", "1", ""},
				{"conflict", "photos/b.jpg", "", "2", ""},
				{"download", "z.jpg", "", "3", "z.jpg"},
			},
			mention: []string{`"Photos/"`, `"photos/"`},
		},
		{
			name: "pull: a file and a folder spelt differently collide",
			in: Input{Direction: Pull, Mode: ModeFixed, RemoteFolder: "f",
				Remote: []RemoteAsset{rawAsset("1", "f/X.txt", "X"), fixedImg("2", "f/x.TXT/b", "Y")}},
			want: []line{
				{"conflict", "X.txt", "", "1", ""},
				{"conflict", "x.TXT/b.jpg", "", "2", ""},
			},
			mention: []string{`"X.txt"`, `"x.TXT/"`},
		},
		{
			name: "pull: a local folder counts as a spelling",
			in: Input{Direction: Pull, Mode: ModeFixed, RemoteFolder: "f", LocalDirs: []string{"s", "t"},
				Local:  []LocalFile{lf("s/x.jpg", "L")},
				Remote: []RemoteAsset{fixedImg("1", "f/S/a", "X"), fixedImg("2", "f/t/b", "B")}},
			want: []line{
				{"conflict", "S/a.jpg", "", "1", ""},
				{"conflict", "s/x.jpg", "s/x.jpg", "", ""},
				{"download", "t/b.jpg", "", "2", "t/b.jpg"},
			},
			mention: []string{`"S/"`, `"s/"`},
		},
		{
			name: "pull: an empty local folder counts too",
			in: Input{Direction: Pull, Mode: ModeFixed, RemoteFolder: "f", LocalDirs: []string{"s"},
				Remote: []RemoteAsset{fixedImg("1", "f/S/a", "X")}},
			want:    []line{{"conflict", "S/a.jpg", "", "1", ""}},
			mention: []string{`"S/"`, `"s/"`},
		},
		{
			name: "pull: both folder spellings on both sides (a case-sensitive file system) are in sync",
			in: Input{Direction: Pull, Mode: ModeFixed, RemoteFolder: "f", LocalDirs: []string{"S", "s"},
				Local:  []LocalFile{lf("S/a.jpg", "X"), lf("s/b.jpg", "Y")},
				Remote: []RemoteAsset{fixedImg("1", "f/S/a", "X"), fixedImg("2", "f/s/b", "Y")}},
			want: []line{
				{"in-sync", "S/a.jpg", "S/a.jpg", "1", ""},
				{"in-sync", "s/b.jpg", "s/b.jpg", "2", ""},
			},
		},
		{
			name: "push: folder spellings are not checked (public IDs keep them apart)",
			in: Input{Direction: Push, Mode: ModeFixed, RemoteFolder: "f",
				Local:  []LocalFile{lf("S/a.jpg", "X")},
				Remote: []RemoteAsset{fixedImg("1", "f/s/b", "Y")}},
			want: []line{
				{"upload", "S/a.jpg", "S/a.jpg", "", "f/S"},
				{"delete-remote", "s/b.jpg", "", "1", ""},
			},
		},
		{
			name: "pull: a local file that case-collides with a remote asset is not replaced or deleted",
			in: Input{Direction: Pull, Mode: ModeFixed, RemoteFolder: "f",
				Local:  []LocalFile{lf("A.jpg", "L")},
				Remote: []RemoteAsset{fixedImg("1", "f/a", "R")}},
			want: []line{
				{"conflict", "A.jpg", "A.jpg", "", ""},
				{"conflict", "a.jpg", "", "1", ""},
			},
			mention: []string{`"A.jpg"`, `"a.jpg"`},
		},
		{
			name: "push: local a.jpg vs remote A.jpg: no upload, no delete",
			in: Input{Direction: Push, Mode: ModeFixed, RemoteFolder: "f",
				Local:  []LocalFile{lf("a.jpg", "L"), lf("z.jpg", "Z")},
				Remote: []RemoteAsset{fixedImg("1", "f/A", "R")}},
			want: []line{
				{"conflict", "A.jpg", "", "1", ""},
				{"conflict", "a.jpg", "a.jpg", "", ""},
				{"upload", "z.jpg", "z.jpg", "", "f"},
			},
			mention: []string{`"A.jpg"`, `"a.jpg"`},
		},
		{
			name: "push: two remote assets fold together; the exact local match is left alone too",
			in: Input{Direction: Push, Mode: ModeFixed, RemoteFolder: "f",
				Local:  []LocalFile{lf("a.jpg", "L")},
				Remote: []RemoteAsset{fixedImg("1", "f/A", "X"), fixedImg("2", "f/a", "Y")}},
			want: []line{
				{"conflict", "A.jpg", "", "1", ""},
				{"conflict", "a.jpg", "", "2", ""},
				{"conflict", "a.jpg", "a.jpg", "", ""},
			},
			mention: []string{`"A.jpg"`, `"a.jpg"`},
		},
		{
			name: "push: two local files that fold together and nothing remote both upload (distinct public IDs)",
			in: Input{Direction: Push, Mode: ModeFixed, RemoteFolder: "f",
				Local: []LocalFile{lf("A.jpg", "1"), lf("a.jpg", "2")}},
			want: []line{
				{"upload", "A.jpg", "A.jpg", "", "f"},
				{"upload", "a.jpg", "a.jpg", "", "f"},
			},
		},
		{
			// A case-sensitive file system holds both: each name matches exactly, nothing is
			// deleted or replaced because of a case-mate.
			name: "push: both spellings local and listed exactly: acted on as before",
			in: Input{Direction: Push, Mode: ModeFixed, RemoteFolder: "f",
				Local:  []LocalFile{lf("A.jpg", "1"), lf("a.jpg", "2b")},
				Remote: []RemoteAsset{fixedImg("1", "f/A", "1"), fixedImg("2", "f/a", "2")}},
			want: []line{
				{"in-sync", "A.jpg", "A.jpg", "1", ""},
				{"upload", "a.jpg", "a.jpg", "2", "f"},
			},
		},
		{
			// Every listed spelling exists locally, so the new spelling
			// is a new public ID and nothing listed is touched because of it.
			name: "push: a new local spelling of a synced name uploads",
			in: Input{Direction: Push, Mode: ModeFixed, RemoteFolder: "f",
				Local:  []LocalFile{lf("A.jpg", "1"), lf("a.jpg", "2")},
				Remote: []RemoteAsset{fixedImg("2", "f/a", "2")}},
			want: []line{
				{"upload", "A.jpg", "A.jpg", "", "f"},
				{"in-sync", "a.jpg", "a.jpg", "2", ""},
			},
		},
		{
			name: "push: a listed spelling with no exact local file is a conflict",
			in: Input{Direction: Push, Mode: ModeFixed, RemoteFolder: "f",
				Local:  []LocalFile{lf("A.jpg", "1"), lf("b.jpg", "B")},
				Remote: []RemoteAsset{fixedImg("1", "f/A", "1"), fixedImg("2", "f/a", "2")}},
			want: []line{
				{"conflict", "A.jpg", "", "1", ""},
				{"conflict", "A.jpg", "A.jpg", "", ""},
				{"conflict", "a.jpg", "", "2", ""},
				{"upload", "b.jpg", "b.jpg", "", "f"},
			},
			mention: []string{`"A.jpg"`, `"a.jpg"`},
		},
		{
			// The same spellings on both sides (a case-sensitive file
			// system) are synced as usual.
			name: "pull: both spellings local and listed: acted on as before",
			in: Input{Direction: Pull, Mode: ModeFixed, RemoteFolder: "f",
				Local:  []LocalFile{lf("A.jpg", "1"), lf("a.jpg", "2b")},
				Remote: []RemoteAsset{fixedImg("1", "f/A", "1"), fixedImg("2", "f/a", "2")}},
			want: []line{
				{"in-sync", "A.jpg", "A.jpg", "1", ""},
				{"download", "a.jpg", "a.jpg", "2", "a.jpg"},
			},
		},
		{
			name: "pull: both spellings listed, one local: a conflict",
			in: Input{Direction: Pull, Mode: ModeFixed, RemoteFolder: "f",
				Local:  []LocalFile{lf("a.jpg", "2")},
				Remote: []RemoteAsset{fixedImg("1", "f/A", "1"), fixedImg("2", "f/a", "2")}},
			want: []line{
				{"conflict", "A.jpg", "", "1", ""},
				{"conflict", "a.jpg", "", "2", ""},
				{"conflict", "a.jpg", "a.jpg", "", ""},
			},
			mention: []string{`"A.jpg"`, `"a.jpg"`},
		},
		{
			name: "Unicode simple folding: Straße vs STRASSE is not a simple fold, ÄBC vs äbc is",
			in: Input{Direction: Pull, Mode: ModeFixed, RemoteFolder: "f",
				Remote: []RemoteAsset{fixedImg("1", "f/ÄBC", "X"), fixedImg("2", "f/äbc", "Y"),
					fixedImg("3", "f/Straße", "S"), fixedImg("4", "f/STRASSE", "T")}},
			want: []line{
				{"download", "STRASSE.jpg", "", "4", "STRASSE.jpg"},
				{"download", "Straße.jpg", "", "3", "Straße.jpg"},
				{"conflict", "ÄBC.jpg", "", "1", ""},
				{"conflict", "äbc.jpg", "", "2", ""},
			},
			mention: []string{`"ÄBC.jpg"`, `"äbc.jpg"`},
		},
		{
			name: "no folding together: exact matches unchanged",
			in: Input{Direction: Push, Mode: ModeFixed, RemoteFolder: "f",
				Local:  []LocalFile{lf("A.jpg", "1"), lf("b.JPG", "2")},
				Remote: []RemoteAsset{fixedImg("1", "f/A", "1"), fixedImg("2", "f/c", "C")}},
			want: []line{
				{"in-sync", "A.jpg", "A.jpg", "1", ""},
				{"upload", "b.jpg", "b.JPG", "", "f"},
				{"delete-remote", "c.jpg", "", "2", ""},
			},
		},
		{
			name: "dynamic mode: display names that fold together",
			in: Input{Direction: Pull, Mode: ModeDynamic, RemoteFolder: "f",
				Remote: []RemoteAsset{dynImg("1", "f", "Cat", "X"), dynImg("2", "f", "cat", "Y")}},
			want: []line{
				{"conflict", "Cat.jpg", "", "1", ""},
				{"conflict", "cat.jpg", "", "2", ""},
			},
			mention: []string{`"Cat.jpg"`, `"cat.jpg"`},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p, err := Build(c.in)
			if err != nil {
				t.Fatal(err)
			}
			if got := lines(p); !reflect.DeepEqual(got, c.want) {
				t.Errorf("plan\n got %+v\nwant %+v", got, c.want)
			}
			for _, it := range p.Items {
				if it.Action != Conflict {
					continue
				}
				for _, m := range c.mention {
					if !strings.Contains(it.Reason, m) {
						t.Errorf("%s: reason %q does not name %s", it.Key, it.Reason, m)
					}
				}
			}
		})
	}
}

func rawAsset(id, pid, content string) RemoteAsset {
	return RemoteAsset{AssetID: id, PublicID: pid, ResourceType: "raw", Type: "upload", AccessMode: "public", ETag: md5hex(content)}
}

func TestFoldKey(t *testing.T) {
	cases := []struct {
		a, b string
		same bool
	}{
		{"a.jpg", "A.jpg", true},
		{"Photos/a.jpg", "photos/A.jpg", true},
		{"ÄBC", "äbc", true},
		{"K", "K", true}, // Kelvin sign folds with K
		{"ς", "Σ", true}, // final sigma
		{"Straße", "STRASSE", false},
		{"a b", "a_b", false},
	}
	for _, c := range cases {
		if got := foldKey(c.a) == foldKey(c.b); got != c.same {
			t.Errorf("foldKey(%q) == foldKey(%q): %v, want %v", c.a, c.b, got, c.same)
		}
		if got := strings.EqualFold(c.a, c.b); got != c.same {
			t.Errorf("EqualFold(%q, %q) = %v disagrees with the table", c.a, c.b, got)
		}
	}
}

// A clash high up (S/ and s/) covers everything under either spelling, however deep, with one
// reason naming the topmost spellings; nested folders that clash only because their parents do
// add nothing. A clash deeper down in a folder that does not clash is its own.
func TestFolderClashNested(t *testing.T) {
	in := Input{Direction: Pull, Mode: ModeFixed, RemoteFolder: "f", LocalDirs: []string{"s", "s/w", "u"},
		Local: []LocalFile{lf("s/w/l.jpg", "L")},
		Remote: []RemoteAsset{
			fixedImg("1", "f/S/x/a", "A"), fixedImg("2", "f/s/x/b", "B"), fixedImg("3", "f/S/y/z/c", "C"),
			fixedImg("4", "f/s/W/d", "D"), fixedImg("5", "f/u/P/e", "E"), fixedImg("6", "f/u/p/g", "G"),
			fixedImg("7", "f/v/h", "H"),
		}}
	p, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	want := []line{
		{"conflict", "S/x/a.jpg", "", "1", ""},
		{"conflict", "S/y/z/c.jpg", "", "3", ""},
		{"conflict", "s/W/d.jpg", "", "4", ""},
		{"conflict", "s/w/l.jpg", "s/w/l.jpg", "", ""},
		{"conflict", "s/x/b.jpg", "", "2", ""},
		{"conflict", "u/P/e.jpg", "", "5", ""},
		{"conflict", "u/p/g.jpg", "", "6", ""},
		{"download", "v/h.jpg", "", "7", "v/h.jpg"},
	}
	if got := lines(p); !reflect.DeepEqual(got, want) {
		t.Fatalf("plan\n got %+v\nwant %+v", got, want)
	}
	for _, it := range p.Items {
		switch {
		case it.Action != Conflict:
		case strings.HasPrefix(it.Key, "u/"):
			if !strings.Contains(it.Reason, `"u/P/" and "u/p/"`) {
				t.Errorf("%s: reason %q", it.Key, it.Reason)
			}
		default:
			if !strings.Contains(it.Reason, `paths "S/" and "s/" differ`) {
				t.Errorf("%s: reason %q", it.Key, it.Reason)
			}
		}
	}
}

// foldTree is a pull of files×folders assets under ten top folders whose spelling alternates
// between "T<n>" and "t<n>" from one file to the next, so every folder clashes at every level:
// a large case (90,000 files in 3,000 folders).
func foldTree(folders, files int) Input {
	in := Input{Direction: Pull, Mode: ModeFixed, RemoteFolder: "f"}
	for d := 0; d < folders; d++ {
		for f := 0; f < files; f++ {
			top := fmt.Sprintf("T%d", d%10)
			if f%2 == 1 {
				top = strings.ToLower(top)
			}
			in.Remote = append(in.Remote, fixedImg(fmt.Sprintf("%d-%d", d, f), fmt.Sprintf("f/%s/d%d/x%d", top, d, f), "X"))
		}
	}
	return in
}

// BenchmarkFolderClashPull plans the measured case; it asserts nothing (timing depends on the
// machine). Run with: go test ./internal/core/syncplan -run '^$' -bench FolderClash
func BenchmarkFolderClashPull(b *testing.B) {
	in := foldTree(3000, 30)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Build(in); err != nil {
			b.Fatal(err)
		}
	}
}

// Every asset of the measured shape is a conflict, each with its top folder's reason.
func TestFolderClashLargeTree(t *testing.T) {
	p, err := Build(foldTree(300, 3))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Items) != 900 || p.Counts[Conflict] != 900 {
		t.Fatalf("%d items, %d conflicts", len(p.Items), p.Counts[Conflict])
	}
	for _, it := range p.Items {
		top := strings.SplitN(it.Key, "/", 2)[0]
		if !strings.Contains(it.Reason, fmt.Sprintf(`paths "%s/" and "%s/" differ`, strings.ToUpper(top), strings.ToLower(top))) {
			t.Fatalf("%s: reason %q", it.Key, it.Reason)
		}
	}
}

// Names that differ only in Unicode normalisation (a precomposed "é" against "e" and a
// combining accent) are one file where the file system folds them (macOS). With FoldUnicode
// set, as sync sets it there, they fall under the letter case rule: nothing in the group is
// downloaded over another, deleted or overwritten. Without it (Linux, Windows), they are
// different names, as the service keeps them. Planning is pure, so this runs on any machine.
func TestUnicodeFoldCollisions(t *testing.T) {
	nfc, nfd := "café", "café"
	cases := []struct {
		name string
		in   Input
		fold bool
		want []line
	}{
		{
			name: "pull, folding: both spellings are conflicts; the rest is pulled",
			in: Input{Direction: Pull, Mode: ModeFixed, RemoteFolder: "f",
				Remote: []RemoteAsset{fixedImg("1", "f/"+nfc, "X"), fixedImg("2", "f/"+nfd, "Y"), fixedImg("3", "f/b", "B")}},
			fold: true,
			want: []line{
				{"download", "b.jpg", "", "3", "b.jpg"},
				{"conflict", nfd + ".jpg", "", "2", ""},
				{"conflict", nfc + ".jpg", "", "1", ""},
			},
		},
		{
			name: "pull, no folding: two names, both pulled",
			in: Input{Direction: Pull, Mode: ModeFixed, RemoteFolder: "f",
				Remote: []RemoteAsset{fixedImg("1", "f/"+nfc, "X"), fixedImg("2", "f/"+nfd, "Y")}},
			want: []line{
				{"download", nfd + ".jpg", "", "2", nfd + ".jpg"},
				{"download", nfc + ".jpg", "", "1", nfc + ".jpg"},
			},
		},
		{
			name: "pull, folding: a local file in the other spelling is never downloaded over",
			in: Input{Direction: Pull, Mode: ModeFixed, RemoteFolder: "f",
				Local: []LocalFile{lf(nfd+".jpg", "L")}, Remote: []RemoteAsset{fixedImg("1", "f/"+nfc, "X")}},
			fold: true,
			want: []line{
				{"conflict", nfd + ".jpg", nfd + ".jpg", "", ""},
				{"conflict", nfc + ".jpg", "", "1", ""},
			},
		},
		{
			name: "pull, folding: folders spelt with either encoding clash",
			in: Input{Direction: Pull, Mode: ModeFixed, RemoteFolder: "f", LocalDirs: []string{nfd},
				Local: []LocalFile{lf(nfd+"/a.jpg", "A")}, Remote: []RemoteAsset{fixedImg("1", "f/"+nfc+"/b", "B")}},
			fold: true,
			want: []line{
				{"conflict", nfd + "/a.jpg", nfd + "/a.jpg", "", ""},
				{"conflict", nfc + "/b.jpg", "", "1", ""},
			},
		},
		{
			name: "push --force, folding: the asset in the other spelling is neither deleted nor replaced",
			in: Input{Direction: Push, Mode: ModeFixed, RemoteFolder: "f",
				Local: []LocalFile{lf(nfc+".jpg", "L")}, Remote: []RemoteAsset{fixedImg("1", "f/"+nfd, "R")}},
			fold: true,
			want: []line{
				{"conflict", nfd + ".jpg", "", "1", ""},
				{"conflict", nfc + ".jpg", nfc + ".jpg", "", ""},
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := c.in
			in.FoldUnicode = c.fold
			p, err := Build(in)
			if err != nil {
				t.Fatal(err)
			}
			got := lines(p)
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("plan\n got %v\nwant %v", got, c.want)
			}
			for _, it := range p.Items {
				if it.Action == Conflict && !strings.Contains(it.Reason, "accented letters") {
					t.Errorf("%s: reason %q", it.Key, it.Reason)
				}
			}
		})
	}
}

// A pull planned for Windows never downloads a name Windows cannot hold as a file (a device
// name, a trailing dot): each is a conflict that names why, and the rest is pulled.
func TestPullNamesWindowsCannotWrite(t *testing.T) {
	in := Input{Direction: Pull, Mode: ModeFixed, RemoteFolder: "f", GOOS: "windows",
		Remote: []RemoteAsset{fixedImg("1", "f/nul", "N"), fixedImg("2", "f/con/x", "C"), fixedImg("3", "f/b", "B")}}
	p, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	want := []line{{"download", "b.jpg", "", "3", "b.jpg"}, {"conflict", "con/x.jpg", "", "2", ""}, {"conflict", "nul.jpg", "", "1", ""}}
	if got := lines(p); !reflect.DeepEqual(got, want) {
		t.Errorf("plan\n got %v\nwant %v", got, want)
	}
	for _, it := range p.Items {
		if it.Action == Conflict && !strings.Contains(it.Reason, "device name on Windows") {
			t.Errorf("%s: %s", it.Key, it.Reason)
		}
	}
	in.GOOS = "linux"
	if p, _ := Build(in); len(p.Items) != 3 || p.Items[0].Action != Download || p.Items[1].Action != Download || p.Items[2].Action != Download {
		t.Errorf("linux: %v", lines(p))
	}
}

// Grouping is by a key per name, never by comparing pairs: 5,000 names in scripts where every
// letter is non-ASCII (CJK, Cyrillic, Hangul), all distinct, plan as 5,000 downloads with no
// conflict, folding or not; the same names with one in each encoding pair up exactly.
func TestUnicodeFoldManyNonLatinNames(t *testing.T) {
	var remote []RemoteAsset
	for i := 0; i < 5000; i++ {
		name := string([]rune{0x4E00 + rune(i), 0x0410 + rune(i%32), 0xAC00 + rune(i%11172)})
		remote = append(remote, fixedImg(fmt.Sprint(i), "f/"+name, "x"))
	}
	for _, fold := range []bool{false, true} {
		p, err := Build(Input{Direction: Pull, Mode: ModeFixed, RemoteFolder: "f", Remote: remote, FoldUnicode: fold})
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Items) != 5000 {
			t.Fatalf("fold %v: %d items", fold, len(p.Items))
		}
		for _, it := range p.Items {
			if it.Action != Download {
				t.Fatalf("fold %v: %s %s: %s", fold, it.Action, it.Key, it.Reason)
			}
		}
	}
	// A decomposed copy of every hundredth name: each pair is a conflict, nothing else.
	twins := append([]RemoteAsset(nil), remote...)
	for i := 0; i < 5000; i += 100 {
		twins = append(twins, fixedImg(fmt.Sprint("d", i), fsname.NFD(remote[i].PublicID), "y"))
	}
	p, err := Build(Input{Direction: Pull, Mode: ModeFixed, RemoteFolder: "f", Remote: twins, FoldUnicode: true})
	if err != nil {
		t.Fatal(err)
	}
	conflicts := 0
	for _, it := range p.Items {
		if it.Action == Conflict {
			conflicts++
		}
	}
	if conflicts != 100 {
		t.Errorf("%d conflicts, want 100 (50 pairs)", conflicts)
	}
}
