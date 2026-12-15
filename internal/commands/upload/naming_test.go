package upload

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// A --param that changes how the public ID is formed: the dry run never shows an ID it cannot
// know. A random one (use_filename off, unique_filename on) is shown as unknown (an empty
// public_id, as a source without a name), with a warning; an option not checked against the
// service keeps the row as without it, with a warning; options observed to leave the ID
// alone (format and discard_original_filename on an image; unique_filename and filename_override
// beside --public-id) change nothing.
func TestDryRunNamingParams(t *testing.T) {
	dir := t.TempDir()
	png := write(t, dir, "shoe.png", "S")
	csv := write(t, dir, "b3.csv", "c")
	for _, c := range []struct {
		name  string
		file  string
		flags []string
		want  string
		warn  string // "" for no warning
	}{
		{"unique_filename true", png, []string{"--param", "unique_filename=true"}, "", "random suffix"},
		{"unique_filename 1", png, []string{"--param", "unique_filename=1"}, "", "random suffix"},
		{"use_filename false", png, []string{"--param", "use_filename=false"}, "", "assigns a random public ID"},
		{"use_filename 0 with unique_filename true", png, []string{"--param", "use_filename=0", "--param", "unique_filename=true"}, "", "assigns a random public ID"},
		{"random under a folder", png, []string{"--folder", "f", "--param", "unique_filename=true"}, "", "random suffix"},
		{"defaults restated", png, []string{"--param", "use_filename=true", "--param", "unique_filename=false"}, "shoe", ""},
		{"format on an image (live: unchanged)", png, []string{"--param", "format=jpg"}, "shoe", ""},
		{"discard_original_filename (live: unchanged)", png, []string{"--param", "discard_original_filename=true"}, "shoe", ""},
		{"format on a raw file", csv, []string{"--resource-type", "raw", "--param", "format=txt"}, "b3.txt", ""},
		{"public_id_prefix", png, []string{"--param", "public_id_prefix=pre"}, "shoe", "--param public_id_prefix"},
		{"use_asset_folder_as_public_id_prefix", png, []string{"--param", "use_asset_folder_as_public_id_prefix=true"}, "shoe",
			"--param use_asset_folder_as_public_id_prefix"},
		{"use_asset_folder_as_public_id_prefix off", png, []string{"--param", "use_asset_folder_as_public_id_prefix=false"}, "shoe", ""},
		{"filename_override", png, []string{"--param", "filename_override=z"}, "shoe", "--param filename_override"},
		{"unreadable unique_filename", png, []string{"--param", "unique_filename=yes"}, "shoe", "--param unique_filename"},
		{"format on a video", write(t, dir, "clip.mov", "v"), []string{"--param", "format=mp4"}, "clip", "--param format"},
		{"--public-id with unique_filename (live: unchanged)", png, []string{"--public-id", "x", "--param", "unique_filename=true"}, "x", ""},
		{"--public-id with filename_override (live: unchanged)", png, []string{"--public-id", "x", "--param", "filename_override=z"}, "x", ""},
		{"--public-id with use_filename false (live: unchanged)", png, []string{"--public-id", "x", "--param", "use_filename=false"}, "x", ""},
		{"--public-id with public_id_prefix", png, []string{"--public-id", "x", "--param", "public_id_prefix=pre"}, "x", "--param public_id_prefix"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rc, api, _, _ := setup(t, okReply(false))
			rc.Options.DryRun = true
			res, err := parsed(t, c.flags...).Run(rc, []string{c.file})
			if err != nil {
				t.Fatal(err)
			}
			if len(api.reqs) != 0 {
				t.Errorf("%d requests", len(api.reqs))
			}
			if got := res.Records[0].ID(); got != c.want {
				t.Errorf("public_id %q, want %q", got, c.want)
			}
			w := strings.Join(res.Warnings, "\n")
			if c.warn == "" && w != "" {
				t.Errorf("warnings %q", w)
			}
			if c.warn != "" && !strings.Contains(w, c.warn) {
				t.Errorf("warnings %q, want %q", w, c.warn)
			}
		})
	}
}

// Several files: one warning, not one per file.
func TestDryRunNamingParamsWarnOnce(t *testing.T) {
	dir := t.TempDir()
	a, b := write(t, dir, "a.png", "A"), write(t, dir, "b.png", "B")
	rc, _, _, _ := setup(t, okReply(false))
	rc.Options.DryRun = true
	res, err := parsed(t, "--param", "unique_filename=true").Run(rc, []string{a, b})
	if err != nil || len(res.Warnings) != 1 || res.Records[0].ID() != "" || res.Records[1].ID() != "" {
		t.Errorf("%v %q %q %q", err, res.Warnings, res.Records[0].ID(), res.Records[1].ID())
	}
}

// With a preset, a sent naming --param is part of the allow-list key: a preset folder with
// unique_filename=true is not computed (it would show pf/shoe, where the service adds a suffix).
// format and discard_original_filename on an image were observed to leave the ID alone, so
// the preset's row is kept.
func TestDryRunPresetWithNamingParam(t *testing.T) {
	for _, c := range []struct {
		flags []string
		want  string
	}{
		{[]string{"--param", "unique_filename=true"}, ""},
		{[]string{"--param", "use_filename=false"}, ""},
	} {
		_, run := presetSetup(t, 200, `{"name":"p","settings":{"folder":"pf"}}`)
		res, err := run(append([]string{"--preset", "p"}, c.flags...)...)
		if err != nil {
			t.Fatal(err)
		}
		if got := res.Records[0].ID(); got != c.want || get(res.Records[0], assets.FieldAssetFolder) != nil {
			t.Errorf("%v: %q af %v, want %q", c.flags, got, get(res.Records[0], assets.FieldAssetFolder), c.want)
		}
		if w := strings.Join(res.Warnings, "\n"); !strings.Contains(w, "not checked against the service") {
			t.Errorf("%v: warnings %q", c.flags, w)
		}
		if len(res.Tips) != 1 || strings.Contains(res.Tips[0], "rows show its folder") {
			t.Errorf("%v: tips %q", c.flags, res.Tips)
		}
	}
	for _, flags := range [][]string{
		{"--param", "format=jpg"}, {"--param", "discard_original_filename=true"},
		{"--param", "use_filename=true", "--param", "unique_filename=false"},
	} {
		_, run := presetSetup(t, 200, `{"name":"p","settings":{"folder":"pf"}}`)
		res, err := run(append([]string{"--preset", "p"}, flags...)...)
		if err != nil || res.Records[0].ID() != "pf/shoe" || get(res.Records[0], assets.FieldAssetFolder) != "pf" || len(res.Warnings) != 0 {
			t.Errorf("%v: %v %q af %v warnings %q", flags, err, res.Records[0].ID(), get(res.Records[0], assets.FieldAssetFolder), res.Warnings)
		}
	}
	// On a video, format was not checked: not computed.
	dir := t.TempDir()
	mov := write(t, dir, "clip.mov", "v")
	rc, api, _, _ := setup(t, okReply(false))
	api.get = presetFake(200, `{"name":"p","settings":{"folder":"pf"}}`, "dynamic")
	rc.Options.DryRun = true
	res, err := parsed(t, "--preset", "p", "--param", "format=mp4").Run(rc, []string{mov})
	if err != nil || res.Records[0].ID() != "clip" || !strings.Contains(strings.Join(res.Warnings, "\n"), "not checked against the service") {
		t.Errorf("video format: %v %q %q", err, res.Records[0].ID(), res.Warnings)
	}
}

// The collision check of several files follows the same planning: random IDs never collide; a
// format leaves images alike (a real collision) and makes raw files alike.
func TestCollisionsWithNamingParams(t *testing.T) {
	dir := t.TempDir()
	png, jpg := write(t, dir, "a.png", "1"), write(t, dir, "a.jpg", "2")
	csv, txt := write(t, dir, "c.csv", "3"), write(t, dir, "c.txt", "4")
	for _, c := range []struct {
		flags    []string
		files    []string
		conflict string // "" for none
	}{
		{[]string{"--param", "unique_filename=true"}, []string{png, jpg}, ""},
		{[]string{"--param", "use_filename=false"}, []string{png, jpg}, ""},
		{[]string{"--param", "format=webp"}, []string{png, jpg}, "a (image)"},
		{[]string{"--param", "discard_original_filename=true"}, []string{png, jpg}, "a (image)"},
		{[]string{"--resource-type", "raw", "--param", "format=txt"}, []string{csv, txt}, "c.txt (raw)"},
		{[]string{"--resource-type", "raw"}, []string{csv, txt}, ""},
	} {
		rc, api, _, _ := setup(t, okReply(false))
		rc.Options.DryRun = true
		_, err := parsed(t, c.flags...).Run(rc, c.files)
		var ce *clierr.Error
		switch {
		case c.conflict == "" && err != nil:
			t.Errorf("%v: %v", c.flags, err)
		case c.conflict != "" && (!errors.As(err, &ce) || ce.Code != clierr.Conflict || !strings.Contains(ce.Message, c.conflict)):
			t.Errorf("%v: %v, want CONFLICT on %s", c.flags, err, c.conflict)
		}
		if len(api.reqs) != 0 {
			t.Errorf("%v: %d requests", c.flags, len(api.reqs))
		}
	}
}

// The large-file lookup reads only an ID the dry run can show: with unique_filename=true the
// stored ID gets a suffix, and with a prefix option the ID is not the one given, so no lookup
// is made and the file is uploaded. format on an image keeps the ID (live), so the lookup stays.
func TestLargeFileLookupWithNamingParams(t *testing.T) {
	for _, c := range []struct {
		flags  []string
		lookup string // "" for none
	}{
		{[]string{"--param", "unique_filename=true"}, ""},
		{[]string{"--param", "use_filename=false"}, ""},
		{[]string{"--public-id", "x", "--param", "public_id_prefix=pre"}, ""},
		{[]string{"--param", "public_id_prefix=pre"}, ""},
		{[]string{"--param", "format=jpg"}, "/v1_1/demo/resources/image/upload/big"},
		{[]string{"--public-id", "x", "--param", "unique_filename=true"}, "/v1_1/demo/resources/image/upload/x"},
		{[]string{"--resource-type", "raw", "--param", "format=txt"}, "/v1_1/demo/resources/raw/upload/big.txt"},
	} {
		dir := t.TempDir()
		ext := ".png"
		if strings.Contains(strings.Join(c.flags, " "), "raw") {
			ext = ".csv"
		}
		f := write(t, dir, "big"+ext, strings.Repeat("x", 64))
		rc, api, _, _ := setup(t, okReply(false))
		o := parsed(t, c.flags...)
		o.threshold = 10
		if _, err := o.Run(rc, []string{f}); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, r := range api.reqs {
			if r.method == http.MethodGet {
				got = append(got, r.path)
			}
		}
		switch {
		case c.lookup == "" && len(got) != 0:
			t.Errorf("%v: lookups %v, want none", c.flags, got)
		case c.lookup != "" && (len(got) != 1 || got[0] != c.lookup):
			t.Errorf("%v: lookups %v, want %s", c.flags, got, c.lookup)
		}
	}
}

// A real run (not a dry run) of raw files a format makes alike is CONFLICT before any request:
// c.csv and c.txt with format=txt would both be stored as c.txt.
func TestRealRunRawFormatCollision(t *testing.T) {
	dir := t.TempDir()
	csv, txt := write(t, dir, "c.csv", "3"), write(t, dir, "c.txt", "4")
	rc, api, _, _ := setup(t, okReply(false))
	_, err := parsed(t, "--resource-type", "raw", "--param", "format=txt").Run(rc, []string{csv, txt})
	var ce *clierr.Error
	if !errors.As(err, &ce) || ce.Code != clierr.Conflict || !strings.Contains(ce.Message, "c.txt (raw)") {
		t.Fatalf("error %v", err)
	}
	if len(api.reqs) != 0 {
		t.Errorf("%d requests", len(api.reqs))
	}
}

// Under auto, a file planned as raw takes a format's extension in the row, as in the collision
// check.
func TestDryRunAutoRawFormat(t *testing.T) {
	dir := t.TempDir()
	csv := write(t, dir, "b3.csv", "c")
	rc, _, _, _ := setup(t, okReply(false))
	rc.Options.DryRun = true
	res, err := parsed(t, "--param", "format=txt").Run(rc, []string{csv})
	if err != nil || res.Records[0].ID() != "b3.txt" {
		t.Errorf("%v %q", err, res.Records[0].ID())
	}
}

// Observed: --public-id with use_filename=false keeps the given ID, so the dry
// run shows it without a warning and the large-file lookup reads it; and a raw public ID that
// already ends with the format's extension stays as given.
func TestPublicIDNeutralParams(t *testing.T) {
	dir := t.TempDir()
	png := write(t, dir, "shoe.png", "S")
	rc, _, _, _ := setup(t, okReply(false))
	rc.Options.DryRun = true
	res, err := parsed(t, "--public-id", "x", "--param", "use_filename=false").Run(rc, []string{png})
	if err != nil || res.Records[0].ID() != "x" || len(res.Warnings) != 0 {
		t.Errorf("dry run: %v %q %q", err, res.Records[0].ID(), res.Warnings)
	}
	big := write(t, dir, "big.png", strings.Repeat("x", 64))
	rc, api, _, _ := setup(t, okReply(false))
	o := parsed(t, "--public-id", "x", "--param", "use_filename=false")
	o.threshold = 10
	if _, err := o.Run(rc, []string{big}); err != nil {
		t.Fatal(err)
	}
	if len(api.reqs) == 0 || api.reqs[0].method != http.MethodGet || api.reqs[0].path != "/v1_1/demo/resources/image/upload/x" {
		t.Errorf("lookup %+v", api.reqs)
	}
	csv := write(t, dir, "b.csv", "c")
	rc, _, _, _ = setup(t, okReply(false))
	rc.Options.DryRun = true
	res, err = parsed(t, "--resource-type", "raw", "--public-id", "a/f.txt", "--param", "format=txt").Run(rc, []string{csv})
	if err != nil || res.Records[0].ID() != "a/f.txt" || len(res.Warnings) != 0 {
		t.Errorf("raw ending with the format: %v %q %q", err, res.Records[0].ID(), res.Warnings)
	}
}
