package uploaddir

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/fsname"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/fsname/fsnametest"
)

// foldedName is name spelt as an existing file in dir that differs from it only in letter
// case, as a case-insensitive file system resolves it.
func foldedName(dir, name string) string {
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if strings.EqualFold(e.Name(), name) {
			return e.Name()
		}
	}
	return name
}

// Two files that would be uploaded to one public ID in fixed folder mode: the run fails with
// CONFLICT before any upload, dry run included. Where the ID cannot be known (dynamic mode, an
// option or preset that names it) nothing changes.
func TestPublicIDCollisions(t *testing.T) {
	cases := []struct {
		name    string
		mode    string
		files   []string
		flags   []string
		dryRun  bool
		wantErr []string // "" for success
		// fold writes the files as a case-insensitive file system keeps them (a name that
		// differs only in letter case from an existing file writes to that file).
		fold bool
		// folded is the number of uploads where the files are kept so (fold, or this machine's
		// file system, fsnametest.FoldsCase); 0 is one per name.
		folded int
	}{
		{name: "jpg and png with one stem", mode: "fixed", files: []string{"a.jpg", "a.png", "b.jpg"},
			flags: []string{"-f", "p"}, wantErr: []string{"p/d/a (image): the local files", "/d/a.jpg", "/d/a.png"}},
		{name: "names the service cleans up alike", mode: "fixed", files: []string{"a b.jpg", "a_b.jpg"},
			flags: []string{"-f", "p"}, wantErr: []string{"p/d/a_b", "a b.jpg", "a_b.jpg"}},
		{name: "raw files keep their extension in the ID", mode: "fixed", files: []string{"n o.txt", "n_o.txt"},
			flags: []string{"-e"}, wantErr: []string{"n_o.txt (raw): the local files", "n o.txt"}},
		{name: "a camera raw file and its JPEG", mode: "fixed", files: []string{"IMG_1.JPG", "IMG_1.CR2"},
			wantErr: []string{"d/IMG_1 (image)", "IMG_1.CR2", "IMG_1.JPG"}},
		{name: "two video formats", mode: "fixed", files: []string{"b.mp4", "b.wmv"}, wantErr: []string{"d/b (video)"}},
		{name: "dry run reports the same failure", mode: "fixed", files: []string{"a.jpg", "a.png"},
			dryRun: true, wantErr: []string{"d/a"}},
		{name: "-o use_filename true", mode: "fixed", files: []string{"a.jpg", "a.png"},
			flags: []string{"-o", assets.JoinOldPair("use_filename", "true")}, wantErr: []string{"d/a (image)"}},
		{name: "-O use_filename true", mode: "fixed", files: []string{"a.jpg", "a.png"},
			flags: []string{"-O", assets.JoinOldPair("use_filename", "true")}, wantErr: []string{"d/a (image)"}},
		{name: "-o unique_filename false", mode: "fixed", files: []string{"a.jpg", "a.png"},
			flags: []string{"-o", assets.JoinOldPair("unique_filename", "false")}, wantErr: []string{"d/a (image)"}},
		{name: "-O unique_filename false", mode: "fixed", files: []string{"a.jpg", "a.png"},
			flags: []string{"-O", assets.JoinOldPair("unique_filename", "false")}, wantErr: []string{"d/a (image)"}},
		{name: "-o folder is dropped (the destination wins)", mode: "fixed", files: []string{"a.jpg", "a.png"},
			flags: []string{"-f", "p", "-o", assets.JoinOldPair("folder", "elsewhere")}, wantErr: []string{"p/d/a (image)"}},
		{name: "-O folder is dropped too", mode: "fixed", files: []string{"a.jpg", "a.png"},
			flags: []string{"-f", "p", "-O", assets.JoinOldPair("folder", "elsewhere")}, wantErr: []string{"p/d/a (image)"}},
		{name: "-o type upload", mode: "fixed", files: []string{"a.jpg", "a.png"},
			flags: []string{"-o", assets.JoinOldPair("type", "upload")}, wantErr: []string{"d/a (image)"}},
		{name: "-o type private", mode: "fixed", files: []string{"a.jpg", "a.png"},
			flags: []string{"-o", assets.JoinOldPair("type", "private")}, wantErr: []string{"d/a (image, private)"}},
		{name: "-o format jpg", mode: "fixed", files: []string{"a.jpg", "a.png"},
			flags: []string{"-o", assets.JoinOldPair("format", "jpg")}, wantErr: []string{"d/a (image)"}},
		{name: "-o asset_folder", mode: "fixed", files: []string{"a.jpg", "a.png"},
			flags: []string{"-o", assets.JoinOldPair("asset_folder", "x")}, wantErr: []string{"d/a (image)"}},
		{name: "-o use_filename yes (unreadable: the check stays on)", mode: "fixed", files: []string{"a.jpg", "a.png"},
			flags: []string{"-o", assets.JoinOldPair("use_filename", "yes")}, wantErr: []string{"d/a (image)"}},
		{name: "-o unique_filename yes (unreadable: the check stays on)", mode: "fixed", files: []string{"a.jpg", "a.png"},
			flags: []string{"-o", assets.JoinOldPair("unique_filename", "yes")}, wantErr: []string{"d/a (image)"}},
		{name: "image and video with one stem do not collide", mode: "fixed", files: []string{"a.jpg", "a.mp4"}},
		{name: "raw and image with one stem do not collide", mode: "fixed", files: []string{"a.txt", "a.jpg"}},
		// Two files and two public IDs where the file system keeps the spellings apart; one file
		// and one upload where it does not. On this machine's file system, and simulated.
		{name: "letter case keeps public IDs apart", mode: "fixed", files: []string{"a.jpg", "A.jpg"}, folded: 1},
		{name: "letter case on a case-insensitive file system", mode: "fixed", files: []string{"a.jpg", "A.jpg"}, fold: true, folded: 1},
		{name: "same name in different folders", mode: "fixed", files: []string{"s/a.jpg", "t/a.jpg"}},
		{name: "dynamic mode is not checked", mode: "dynamic", files: []string{"a.jpg", "a.png"}},
		{name: "a preset makes the ID unknowable", mode: "fixed", files: []string{"a.jpg", "a.png"}, flags: []string{"-p", "x"}},
		{name: "an option that names the ID makes it unknowable", mode: "fixed", files: []string{"a.jpg", "a.png"},
			flags: []string{"-o", assets.JoinOldPair("public_id_prefix", "x")}},
		{name: "-O use_filename false makes it unknowable", mode: "fixed", files: []string{"a.jpg", "a.png"},
			flags: []string{"-O", assets.JoinOldPair("use_filename", "false")}},
		{name: "-o unique_filename true makes it unknowable", mode: "fixed", files: []string{"a.jpg", "a.png"},
			flags: []string{"-o", assets.JoinOldPair("unique_filename", "true")}},
		{name: "resource type image strips every extension", mode: "fixed", files: []string{"a.txt", "a.jpg"},
			flags: []string{"-o", assets.JoinOldPair("resource_type", "image")}, wantErr: []string{"d/a (image)"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := filepath.Join(t.TempDir(), "d")
			for _, f := range c.files {
				if c.fold {
					f = foldedName(d, f)
				}
				write(t, d, f, "data:"+f)
			}
			want := len(c.files)
			if c.folded != 0 && (c.fold || fsnametest.FoldsCase(fsname.OS{}, d)) {
				want = c.folded
			}
			rc, api := setup(t, c.mode, okReply)
			rc.Options.DryRun = c.dryRun
			res, err := parsed(t, c.flags...).Run(rc, []string{d})
			if len(c.wantErr) == 0 {
				if err != nil {
					t.Fatal(err)
				}
				if len(res.Items) != want || len(api.uploads()) != want {
					t.Errorf("%d items, %d uploads, want %d", len(res.Items), len(api.uploads()), want)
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
			if strings.Contains(ce.Message, `\\`) {
				t.Errorf("paths with backslashes: %q", ce.Message)
			}
			if n := len(api.uploads()); n != 0 {
				t.Errorf("%d uploads", n)
			}
		})
	}
}
