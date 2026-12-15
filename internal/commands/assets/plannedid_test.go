package assets

import (
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

func TestPlannedIDs(t *testing.T) {
	cases := []struct{ dest, name, rt, wantID, wantType string }{
		{"f", "a.jpg", "auto", "f/a", "image"},
		{"f", "a.MP4", "auto", "f/a", "video"},
		{"f", "a.mp3", "auto", "f/a", "video"},
		{"f", "IMG_1.CR2", "auto", "f/IMG_1", "image"},
		{"f", "b.wmv", "auto", "f/b", "video"},
		{"f", "m.glb", "auto", "f/m", "image"},
		{"f", "s.m3u8", "auto", "f/s.m3u8", "raw"}, // raw only, per the video table
		{"f", "a b.txt", "auto", "f/a_b.txt", "raw"},
		{"", "a.txt", "image", "a", "image"},
		{"", "a.jpg", "raw", "a.jpg", "raw"},
		{"f", "", "auto", "", "raw"},
	}
	for _, c := range cases {
		if id, typ := PlannedPublicID(c.dest, c.name, c.rt), PlannedResourceType(c.name, c.rt); id != c.wantID || typ != c.wantType {
			t.Errorf("%q %q %q: %q %q", c.dest, c.name, c.rt, id, typ)
		}
	}
}

// An explicit public ID of a raw file, as the service stored it: the file's
// last extension is appended, or, when the ID already ends with it in any letter case, put in
// its place as the file has it; a format parameter's extension stands for the file's. With
// resource type auto the service decides the type from the content (a JPEG named c.jfif was
// stored as an image), so an extension outside the media tables is not sure to be raw: the ID
// is kept as given and sure is false. An image or video keeps the ID.
func TestPlannedExplicitID(t *testing.T) {
	cases := []struct {
		id, name, rt, format, want string
		sure                       bool
	}{
		{"a/b", "b.csv", "raw", "", "a/b.csv", true},          // live
		{"a/c.csv", "b.csv", "raw", "", "a/c.csv", true},      // live
		{"a/e.txt", "b.csv", "raw", "", "a/e.txt.csv", true},  // live
		{"a/b.csv", "B.CSV", "raw", "", "a/b.CSV", true},      // live
		{"a/b.", "b.csv", "raw", "", "a/b..csv", true},        // live
		{"a/t", "x.tar.gz", "raw", "", "a/t.gz", true},        // live
		{"a/e", ".env", "raw", "", "a/e.env", true},           // live
		{"a/f", "b2.csv", "raw", "txt", "a/f.txt", true},      // live
		{"a/f.txt", "b2.csv", "raw", "txt", "a/f.txt", true},  // r4qr.txt stayed
		{"a/f.TXT", "b2.csv", "raw", "txt", "a/f.TXT", false}, // another letter case: not checked
		{"a/d", "b.png", "raw", "", "a/d.png", true},
		{"a/d", "README", "raw", "", "a/d", true},
		{"a/d", "b.csv", "auto", "", "a/d", false},  // the service decides from the content
		{"a/j", "c.jfif", "auto", "", "a/j", false}, // live: stored as an image, a/j
		{"a/d", "", "auto", "", "a/d", true},        // nothing to append
		{"a/d", "README", "auto", "", "a/d", true},  // nothing to append
		{"a/b", "b.", "raw", "", "a/b", false},      // a name ending in a dot: not checked
		{"a/d", "b.png", "auto", "", "a/d", true},
		{"a/d", "b.csv", "image", "", "a/d", true},
		{"a/d", "b.mp4", "video", "", "a/d", true},
		{"", "b.csv", "raw", "", "", true},
	}
	for _, c := range cases {
		if got, sure := PlannedExplicitID(c.id, c.name, c.rt, c.format); got != c.want || sure != c.sure {
			t.Errorf("%q %q %q %q: %q %v, want %q %v", c.id, c.name, c.rt, c.format, got, sure, c.want, c.sure)
		}
	}
}

// A raw file named after itself with a format parameter takes the format's extension in place
// of its own (b3.csv with format=txt became b3.txt).
func TestPlannedRawName(t *testing.T) {
	for _, c := range []struct{ name, format, want string }{
		{"b3.csv", "txt", "b3.txt"},
		{"b3.csv", "", "b3.csv"},
	} {
		if got := PlannedRawName(c.name, c.format); got != c.want {
			t.Errorf("%q %q: %q", c.name, c.format, got)
		}
	}
}

// Every extension the published tables list is in the list, alternative spellings included.
func TestMediaExtensionsFromTheDocs(t *testing.T) {
	images := "3ds ai avif gif png webp bmp bw djvu dng ps ept eps eps3 fbx flif glb gltf heif heic ico indd " +
		"jpg jpe jpeg jp2 wdp jxr hdp jxl obj pdf ply psd arw cr2 cr3 svg tga tif tiff u3ma usdz"
	video := "3g2 3gp avi flv ts m2ts mts mov mkv mp4 mpeg mxf ogv webm wmv m4v aac aiff amr flac m4a mp3 ogg opus wav"
	for _, e := range strings.Fields(images) {
		if MediaType("."+strings.ToUpper(e)) != "image" {
			t.Errorf("%s is not an image", e)
		}
	}
	for _, e := range strings.Fields(video) {
		if MediaType(e) != "video" {
			t.Errorf("%s is not a video", e)
		}
	}
	for _, e := range []string{"m3u8", "mpd", "txt", "zip", ""} {
		if MediaType(e) != "" {
			t.Errorf("%s is not raw", e)
		}
	}
}

func TestPlanFromParams(t *testing.T) {
	base := func(extra ...transport.Pair) []transport.Pair {
		return append([]transport.Pair{{Key: "use_filename", Value: "1"}, {Key: "unique_filename", Value: "0"},
			{Key: "folder", Value: "f"}}, extra...)
	}
	cases := []struct {
		name         string
		params       []transport.Pair
		wantID, want string // want is the delivery type
	}{
		{"the defaults", base(), "f/a", "upload"},
		{"use_filename true restated", base(transport.Pair{Key: "use_filename", Value: "true"}), "f/a", "upload"},
		{"unique_filename false restated", base(transport.Pair{Key: "unique_filename", Value: "false"}), "f/a", "upload"},
		{"format and asset_folder", base(transport.Pair{Key: "format", Value: "png"}, transport.Pair{Key: "asset_folder", Value: "x"}), "f/a", "upload"},
		{"type private", base(transport.Pair{Key: "type", Value: "private"}), "f/a", "private"},
		{"the last folder wins", base(transport.Pair{Key: "folder", Value: "/g/"}), "g/a", "upload"},
		{"no folder", []transport.Pair{{Key: "use_filename", Value: true}, {Key: "unique_filename", Value: false}}, "a", "upload"},
		{"use_filename off", base(transport.Pair{Key: "use_filename", Value: "0"}), "", "upload"},
		{"use_filename missing", []transport.Pair{{Key: "unique_filename", Value: "0"}}, "", "upload"},
		{"unique_filename on", base(transport.Pair{Key: "unique_filename", Value: "true"}), "", "upload"},
		{"unique_filename missing", []transport.Pair{{Key: "use_filename", Value: "1"}}, "", "upload"},
		// An unreadable boolean never switches the check off.
		{"use_filename yes", base(transport.Pair{Key: "use_filename", Value: "yes"}), "f/a", "upload"},
		{"unique_filename yes", base(transport.Pair{Key: "unique_filename", Value: "yes"}), "f/a", "upload"},
		{"use_asset_folder_as_public_id_prefix yes", base(transport.Pair{Key: "use_asset_folder_as_public_id_prefix", Value: "yes"}), "f/a", "upload"},
		// Only exactly true, false, 1, 0 and real booleans are read (the wire carries the value
		// verbatim): another spelling never switches the check off either.
		{"use_filename FALSE", base(transport.Pair{Key: "use_filename", Value: "FALSE"}), "f/a", "upload"},
		{"use_filename ' false '", base(transport.Pair{Key: "use_filename", Value: " false "}), "f/a", "upload"},
		{"unique_filename TRUE", base(transport.Pair{Key: "unique_filename", Value: "TRUE"}), "f/a", "upload"},
		{"use_asset_folder_as_public_id_prefix TRUE", base(transport.Pair{Key: "use_asset_folder_as_public_id_prefix", Value: "TRUE"}), "f/a", "upload"},
		{"use_filename as a list", base(transport.Pair{Key: "use_filename", Value: []string{"1", "0"}}), "f/a", "upload"},
		{"public_id", base(transport.Pair{Key: "public_id", Value: "x"}), "", "upload"},
		{"public_id_prefix", base(transport.Pair{Key: "public_id_prefix", Value: "x"}), "", "upload"},
		{"upload_preset", base(transport.Pair{Key: "upload_preset", Value: "x"}), "", "upload"},
		{"filename_override", base(transport.Pair{Key: "filename_override", Value: "x.jpg"}), "", "upload"},
		{"use_asset_folder_as_public_id_prefix", base(transport.Pair{Key: "use_asset_folder_as_public_id_prefix", Value: "1"}), "", "upload"},
		{"use_asset_folder_as_public_id_prefix off", base(transport.Pair{Key: "use_asset_folder_as_public_id_prefix", Value: "0"}), "f/a", "upload"},
	}
	for _, c := range cases {
		id, rt, typ := PlanFromParams("a.jpg", "auto", c.params)
		if id != c.wantID || rt != "image" || typ != c.want {
			t.Errorf("%s: %q %q %q", c.name, id, rt, typ)
		}
	}
}

func TestPublicIDCollisions(t *testing.T) {
	ok := []PlannedUpload{
		{File: "a.jpg", ResourceType: "image", PublicID: "f/a"},
		{File: "a.mp4", ResourceType: "video", PublicID: "f/a"},
		{File: "p.jpg", ResourceType: "image", DeliveryType: "private", PublicID: "f/a"},
		{File: "x", ResourceType: "image"}, {File: "y", ResourceType: "image"},
	}
	if e := PublicIDCollisions(ok); e != nil {
		t.Errorf("no collision expected: %v", e)
	}
	e := PublicIDCollisions([]PlannedUpload{{File: "a.png", ResourceType: "image", PublicID: "f/a"},
		{File: "a.jpg", ResourceType: "image", DeliveryType: "upload", PublicID: "f/a"}})
	if e == nil || e.Code != clierr.Conflict || !strings.Contains(e.Message, `f/a (image): the local files "a.jpg", "a.png"`) || e.Fix == "" {
		t.Errorf("%+v", e)
	}
	e = PublicIDCollisions([]PlannedUpload{{File: "a.png", ResourceType: "image", DeliveryType: "private", PublicID: "f/a"},
		{Existing: true, Note: "this run keeps it", ResourceType: "image", DeliveryType: "private", PublicID: "f/a"}})
	if e == nil || !strings.Contains(e.Message, `f/a (image, private): the local file "a.png" and the existing asset f/a (this run keeps it)`) {
		t.Errorf("%+v", e)
	}
}

// MayReplace reads, from the parameters an upload sends, whether it can replace an asset that
// already exists: only when overwrite is not off and the public ID is not made unique.
func TestMayReplace(t *testing.T) {
	p := func(kv ...any) []transport.Pair {
		var out []transport.Pair
		for i := 0; i < len(kv); i += 2 {
			out = append(out, transport.Pair{Key: kv[i].(string), Value: kv[i+1]})
		}
		return out
	}
	cases := []struct {
		name   string
		params []transport.Pair
		want   bool
	}{
		{"fixed defaults", p("use_filename", "1", "unique_filename", "0", "folder", "f"), true},
		{"fixed defaults, overwrite off", p("use_filename", "1", "unique_filename", "0", "overwrite", "0"), false},
		{"overwrite false spelt out", p("use_filename", true, "unique_filename", false, "overwrite", "false"), false},
		{"overwrite on", p("use_filename", "1", "unique_filename", "0", "overwrite", "1"), true},
		{"overwrite unreadable counts as on", p("use_filename", "1", "unique_filename", "0", "overwrite", "no"), true},
		{"unique_filename on", p("use_filename", "1", "unique_filename", "1"), false},
		{"dynamic defaults: random IDs", p("use_filename_as_display_name", "1", "asset_folder", "f"), false},
		{"use_filename missing: random IDs", p("unique_filename", "0"), false},
		{"use_filename unreadable counts as on", p("use_filename", "yes", "unique_filename", "0"), true},
		{"unique_filename unreadable counts as off", p("use_filename", "1", "unique_filename", "yes"), true},
		{"a public_id names the asset", p("public_id", "x", "asset_folder", "f"), true},
		{"a public_id with overwrite off", p("public_id", "x", "overwrite", false), false},
		{"a preset may name the asset", p("upload_preset", "pre"), true},
		{"a preset with overwrite off", p("upload_preset", "pre", "overwrite", "0"), false},
		{"nil values are not sent", p("public_id", nil, "upload_preset", nil), false},
		{"a prefix keeps a file-name ID", p("public_id_prefix", "x/", "use_filename", "1", "unique_filename", "0"), true},
		{"a prefix on a random ID", p("public_id_prefix", "x/"), false},
		// Only exactly true, false, 1, 0 and real booleans are read: the wire carries the value
		// verbatim, so any other spelling counts the way that can replace.
		{"overwrite FALSE is not read", p("use_filename", "1", "unique_filename", "0", "overwrite", "FALSE"), true},
		{"overwrite ' false ' is not read", p("use_filename", "1", "unique_filename", "0", "overwrite", " false "), true},
		{"overwrite empty is not read", p("use_filename", "1", "unique_filename", "0", "overwrite", ""), true},
		{"unique_filename TRUE is not read", p("use_filename", "1", "unique_filename", "TRUE"), true},
		{"use_filename FALSE is not read", p("use_filename", "FALSE", "unique_filename", "0"), true},
		{"overwrite false exactly", p("use_filename", "1", "unique_filename", "0", "overwrite", "false"), false},
		{"unique_filename true exactly", p("use_filename", "1", "unique_filename", "true"), false},
	}
	for _, c := range cases {
		if got := MayReplace(c.params); got != c.want {
			t.Errorf("%s: MayReplace = %v, want %v", c.name, got, c.want)
		}
	}
}

// The zero wording is PublicIDCollisions' own text, byte for byte; each part can be replaced.
func TestPublicIDCollisionsWording(t *testing.T) {
	ups := []PlannedUpload{
		{File: "a.jpg", ResourceType: "image", PublicID: "a"},
		{File: "a.png", ResourceType: "image", PublicID: "a"},
	}
	def := PublicIDCollisions(ups)
	if def == nil || def.Message != `An upload replaces whatever has its public ID, and these public IDs would each be used more than once: a (image): the local files "a.jpg", "a.png". Nothing was uploaded.` ||
		def.Fix != "Rename or move the local files so each gets a public ID nothing else uses, then run the same command." {
		t.Fatalf("default %+v", def)
	}
	if z := PublicIDCollisionsWith(ups, CollisionWording{}); z.Message != def.Message || z.Fix != def.Fix || z.Code != def.Code {
		t.Errorf("zero wording %+v", z)
	}
	w := PublicIDCollisionsWith(ups, CollisionWording{Lead: "L: ", One: "one ", Many: "many ", Fix: "F."})
	if w.Message != `L: a (image): many "a.jpg", "a.png". Nothing was uploaded.` || w.Fix != "F." {
		t.Errorf("wording %+v", w)
	}
}

// PlanNamed is PlanFromParams with a format's extension on a file planned as raw; an image keeps
// its ID .
func TestPlanNamed(t *testing.T) {
	named := []transport.Pair{{Key: "use_filename", Value: true}, {Key: "unique_filename", Value: false}}
	with := func(extra ...transport.Pair) []transport.Pair {
		return append(append([]transport.Pair{}, named...), extra...)
	}
	for _, c := range []struct {
		name, rt string
		params   []transport.Pair
		want     string
	}{
		{"b3.csv", "raw", with(transport.Pair{Key: "format", Value: "txt"}), "b3.txt"},
		{"b3.csv", "auto", with(transport.Pair{Key: "format", Value: "txt"}), "b3.txt"},
		{"b3.csv", "raw", named, "b3.csv"},
		{"a.png", "auto", with(transport.Pair{Key: "format", Value: "jpg"}), "a"},
		{"a.png", "auto", with(transport.Pair{Key: "folder", Value: "f"}, transport.Pair{Key: "format", Value: "jpg"}), "f/a"},
		{"b3.csv", "raw", with(transport.Pair{Key: "folder", Value: "f"}, transport.Pair{Key: "format", Value: "txt"}), "f/b3.txt"},
		{"b3.csv", "raw", []transport.Pair{{Key: "format", Value: "txt"}}, ""},
	} {
		if got, _, _ := PlanNamed(c.name, c.rt, c.params); got != c.want {
			t.Errorf("%s %s %v: %q, want %q", c.name, c.rt, c.params, got, c.want)
		}
	}
}

// NamedAfterFile: a public_id, or use_filename on with unique_filename off (an unreadable value
// counting the way that keeps the check).
func TestNamedAfterFile(t *testing.T) {
	p := func(kv ...any) []transport.Pair {
		var out []transport.Pair
		for i := 0; i < len(kv); i += 2 {
			out = append(out, transport.Pair{Key: kv[i].(string), Value: kv[i+1]})
		}
		return out
	}
	for _, c := range []struct {
		params []transport.Pair
		want   bool
	}{
		{nil, false},
		{p("use_filename_as_display_name", true), false},
		{p("use_filename", true), false},
		{p("unique_filename", false), false},
		{p("use_filename", true, "unique_filename", false), true},
		{p("use_filename", "1", "unique_filename", "0"), true},
		{p("use_filename", "yes", "unique_filename", "false"), true},
		{p("use_filename", "true", "unique_filename", "no"), true},
		{p("use_filename", "true", "unique_filename", "true"), false},
		{p("use_filename", "false", "unique_filename", "false"), false},
		{p("public_id", "x"), true},
		{p("public_id", ""), false},
		{p("public_id", nil), false},
		{p("upload_preset", "x"), false},
	} {
		if got := NamedAfterFile(c.params); got != c.want {
			t.Errorf("%v: %v, want %v", c.params, got, c.want)
		}
	}
}
