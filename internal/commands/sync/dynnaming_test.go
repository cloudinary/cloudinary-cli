package synccmd

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// dynCase is one dynamic-folder-mode run of TestDynamicNamingOptions.
type dynCase struct {
	name    string
	files   map[string]string
	remote  []*fakeAsset
	presets map[string]string // GET upload_presets/<name> bodies
	// presetStatus answers a preset not in presets (404 when 0).
	presetStatus int
	flags        []string
	// code is "" for a run that succeeds; else the error code and words its message holds
	// (and words it must not hold).
	code              clierr.Code
	wantErr, notErr   []string
	wantIDs           []string
	wantWarn, wantTip string
	// sent checks every upload request: fields it must have (value "" for absent).
	sent map[string]string
	// failed are items that fail with CONFLICT.
	failed []string
}

// In dynamic folder mode an upload normally gets a random public ID, but options that name it
// after its file (use_filename on, unique_filename off) make a.jpg and a.png both "a": the second
// would replace the first. Sync plans those public IDs as observed (the folder option, a
// public_id_prefix, the asset folder as prefix) and stops with the CONFLICT fixed folder mode
// gives, before any write, dry run included; options it cannot plan with are refused (USAGE). A
// changed file's replacement drops the options that would send it to another asset.
func TestDynamicNamingOptions(t *testing.T) {
	o := func(k, v string) []string { return []string{"-o", assets.JoinOldPair(k, v)} }
	oo := func(k, v string) []string { return []string{"-O", assets.JoinOldPair(k, v)} }
	join := func(parts ...[]string) []string {
		out := []string{"--push"}
		for _, p := range parts {
			out = append(out, p...)
		}
		return out
	}
	named := join(o("use_filename", "true"), o("unique_filename", "false"))
	with := func(extra ...[]string) []string { return append(append([]string{}, named...), join(extra...)[1:]...) }
	q1 := func() []*fakeAsset {
		return []*fakeAsset{{PublicID: "q1", Format: "jpg", DisplayName: "a", AssetFolder: "f", data: []byte("J")}}
	}
	cases := []dynCase{
		{name: "named after the file: a.jpg and a.png collide", files: map[string]string{"a.jpg": "J", "a.png": "P", "b.jpg": "B"},
			flags: named, code: clierr.Conflict, wantErr: []string{"a (image)", `the local files "a.jpg", "a.png"`}},
		{name: "-O gives the same", files: map[string]string{"a.jpg": "J", "a.png": "P"},
			flags: join(oo("use_filename", "true"), oo("unique_filename", "false")), code: clierr.Conflict, wantErr: []string{"a (image)"}},
		{name: "1 and 0 too", files: map[string]string{"a.jpg": "J", "a.png": "P"},
			flags: join(o("use_filename", "1"), o("unique_filename", "0")), code: clierr.Conflict, wantErr: []string{"a (image)"}},
		{name: "the dry run reports the same", files: map[string]string{"a.jpg": "J", "a.png": "P"},
			flags: append(with(), "--dry-run"), code: clierr.Conflict, wantErr: []string{"a (image)", `"a.jpg", "a.png"`}},
		{name: "a folder option prefixes both alike", files: map[string]string{"a.jpg": "J", "a.png": "P"},
			flags: with(o("folder", "x")), code: clierr.Conflict, wantErr: []string{"x/a (image)"}},
		{name: "names the service cleans up alike", files: map[string]string{"a b.jpg": "1", "a_b.jpg": "2"},
			flags: named, code: clierr.Conflict, wantErr: []string{"a_b (image)"}},
		{name: "one name in two sub-folders", files: map[string]string{"a/x.jpg": "1", "b/x.jpg": "2"},
			flags: named, code: clierr.Conflict, wantErr: []string{"x (image)", `"a/x.jpg", "b/x.jpg"`}},
		{name: "over an asset in sync", files: map[string]string{"a.jpg": "J", "a.png": "P"},
			remote: []*fakeAsset{{PublicID: "a", Format: "jpg", DisplayName: "a", AssetFolder: "f", data: []byte("J")}},
			flags:  named, code: clierr.Conflict, wantErr: []string{`the local file "a.png" and the existing asset a (in sync with "a.jpg")`}},
		{name: "over an asset a changed file replaces", files: map[string]string{"a.jpg": "J2", "a.png": "P"},
			remote: []*fakeAsset{{PublicID: "a", Format: "jpg", DisplayName: "a", AssetFolder: "f", data: []byte("J")}},
			flags:  named, code: clierr.Conflict, wantErr: []string{`a (image): the local files "a.jpg", "a.png"`}},
		{name: "kept with -K", files: map[string]string{"a.png": "P"},
			remote: []*fakeAsset{{PublicID: "a", Format: "jpg", DisplayName: "a", AssetFolder: "f", data: []byte("J")}},
			flags:  append(with(), "-K"), code: clierr.Conflict, wantErr: []string{"this run keeps it"}},
		// Assets that stay although no row acts on them.
		{name: "over a hidden asset the run skips", files: map[string]string{"a.jpg": "J"},
			remote: []*fakeAsset{{PublicID: "a", Format: "jpg", DisplayName: ".a", AssetFolder: "f", data: []byte("H")}},
			flags:  named, code: clierr.Conflict, wantErr: []string{"the existing asset a (skipped"}},
		{name: "over the asset of an empty file", files: map[string]string{"a.jpg": "", "a.png": "P"},
			remote: []*fakeAsset{{PublicID: "a", Format: "jpg", DisplayName: "a", AssetFolder: "f", data: []byte("J")}},
			flags:  named, code: clierr.Conflict, wantErr: []string{`the existing asset a (matched to the empty file "a.jpg"`}},

		// Random public IDs: nothing to check, uploaded as before.
		{name: "no options: random IDs", files: map[string]string{"a.jpg": "J", "a.png": "P"},
			flags: []string{"--push"}, wantIDs: []string{"rnd001", "rnd002"}, sent: map[string]string{"overwrite": ""}},
		{name: "use_filename alone keeps unique_filename on", files: map[string]string{"a.jpg": "J", "a.png": "P"},
			flags: join(o("use_filename", "true")), wantIDs: []string{"rnd001", "rnd002"}},
		{name: "unique_filename false alone keeps use_filename off", files: map[string]string{"a.jpg": "J", "a.png": "P"},
			flags: join(o("unique_filename", "false")), wantIDs: []string{"rnd001", "rnd002"}},
		{name: "a prefix option with random IDs", files: map[string]string{"a.jpg": "J", "a.png": "P"},
			flags: join(o("public_id_prefix", "pre")), wantIDs: []string{"pre/rnd001", "pre/rnd002"}},
		{name: "a folder option on new uploads with random IDs", files: map[string]string{"a.jpg": "J", "a.png": "P"},
			flags: join(o("folder", "x")), wantIDs: []string{"x/rnd001", "x/rnd002"}},

		// Named, and no two alike: uploaded with overwrite off.
		{name: "named, no two alike", files: map[string]string{"a.jpg": "J", "b.png": "P"},
			flags: named, wantIDs: []string{"a", "b"}, sent: map[string]string{"overwrite": "0"}},
		{name: "image and video with one stem", files: map[string]string{"a.jpg": "J", "a.mp4": "V"},
			flags: named, wantIDs: []string{"a", "a"}},
		{name: "-O overwrite true is the user's", files: map[string]string{"a.jpg": "J"},
			flags: with(oo("overwrite", "true")), wantIDs: []string{"a"}, sent: map[string]string{"overwrite": "1"}},

		// Prefixes planned as observed.
		{name: "use_asset_folder_as_public_id_prefix: sub-folders apart", files: map[string]string{"a/x.jpg": "1", "b/x.jpg": "2"},
			flags: with(o("use_asset_folder_as_public_id_prefix", "true")), wantIDs: []string{"f/a/x", "f/b/x"}},
		{name: "use_asset_folder_as_public_id_prefix: a.jpg and a.png collide", files: map[string]string{"a.jpg": "J", "a.png": "P"},
			flags: with(oo("use_asset_folder_as_public_id_prefix", "true")), code: clierr.Conflict, wantErr: []string{"f/a (image)"}},
		{name: "public_id_prefix: sub-folders alike", files: map[string]string{"a/x.jpg": "1", "b/x.jpg": "2"},
			flags: with(o("public_id_prefix", "pre")), code: clierr.Conflict, wantErr: []string{"pre/x (image)"}},
		{name: "public_id_prefix wins over the asset folder", files: map[string]string{"a/x.jpg": "1", "b/x.jpg": "2"},
			flags: with(o("public_id_prefix", "pre"), o("use_asset_folder_as_public_id_prefix", "true")), code: clierr.Conflict,
			wantErr: []string{"pre/x (image)"}},
		{name: "public_id_prefix, no two alike", files: map[string]string{"a.jpg": "1", "s/b.jpg": "2"},
			flags: with(o("public_id_prefix", "pre")), wantIDs: []string{"pre/a", "pre/b"}},
		{name: "use_asset_folder_as_public_id_prefix off is no prefix", files: map[string]string{"a.jpg": "J", "a.png": "P"},
			flags: with(o("use_asset_folder_as_public_id_prefix", "false")), code: clierr.Conflict, wantErr: []string{"a (image)"},
			notErr: []string{"f/a"}},

		// Named, with an option whose effect cannot be planned: refused.
		{name: "filename_override", files: map[string]string{"a.jpg": "J"},
			flags: with(o("filename_override", "z")), code: clierr.Usage, wantErr: []string{"-o filename_override", "named after their files"}},
		{name: "a prefix on a raw file was not checked", files: map[string]string{"r.csv": "R"},
			flags: with(o("public_id_prefix", "pre")), code: clierr.Usage, wantErr: []string{"-o public_id_prefix"}},
		{name: "a prefix with a folder option was not checked", files: map[string]string{"a.jpg": "J"},
			flags: with(o("public_id_prefix", "pre"), o("folder", "x")), code: clierr.Usage, wantErr: []string{"-o public_id_prefix"}},
		{name: "refused in a dry run too", files: map[string]string{"a.jpg": "J"},
			flags: append(with(o("filename_override", "z")), "--dry-run"), code: clierr.Usage, wantErr: []string{"-o filename_override"}},
		// A value that is a list cannot be planned.
		{name: "two folder options", files: map[string]string{"a.jpg": "J"},
			flags: with(o("folder", "x"), o("folder", "y")), code: clierr.Usage, wantErr: []string{"-o folder"}},
		{name: "a type given as a list", files: map[string]string{"a.jpg": "J"},
			flags: with(oo("type", `["upload"]`)), code: clierr.Usage, wantErr: []string{"-O type"}},

		// -o public_id on one new file (item 6, 10).
		{name: "public_id with filename_override", files: map[string]string{"a.jpg": "J"},
			flags: join(o("public_id", "x"), o("filename_override", "z")), wantIDs: []string{"x"}, sent: map[string]string{"overwrite": "0"}},
		{name: "public_id and a prefix: worded for public_id", files: map[string]string{"a.jpg": "J"},
			flags: join(o("public_id", "x"), o("public_id_prefix", "pre")), code: clierr.Usage,
			wantErr: []string{"-o public_id_prefix", "-o public_id names the upload"}, notErr: []string{"named after their files", "use_filename"}},
		{name: "public_id under a folder option, over an asset in sync", files: map[string]string{"a.jpg": "J", "b.jpg": "B"},
			remote: []*fakeAsset{{PublicID: "y/x", Format: "jpg", DisplayName: "b", AssetFolder: "f", data: []byte("B")}},
			flags:  join(o("public_id", "x"), o("folder", "y")), code: clierr.Conflict,
			wantErr: []string{`y/x (image): the local file "a.jpg" and the existing asset y/x (in sync with "b.jpg")`}},
		{name: "public_id with an extension auto may keep: nothing else has it", files: map[string]string{"a.jfif": "J"},
			flags: join(o("public_id", "x")), wantIDs: []string{"x"}},
		{name: "public_id with an extension auto may keep: an asset has it", files: map[string]string{"a.jfif": "J", "b.jpg": "B"},
			remote: []*fakeAsset{{PublicID: "x", Format: "jpg", DisplayName: "b", AssetFolder: "f", data: []byte("B")}},
			flags:  join(o("public_id", "x")), code: clierr.Usage, wantErr: []string{"-o public_id", `"a.jfif"`, "the existing asset x"}},

		// A named upload over an asset sync does not list (another asset folder): with overwrite
		// off the service keeps it and answers existing; the file fails with CONFLICT.
		{name: "an asset outside the folder has the ID", files: map[string]string{"a.jpg": "J", "b.jpg": "B"},
			remote: []*fakeAsset{{PublicID: "a", Format: "jpg", DisplayName: "a", AssetFolder: "elsewhere", data: []byte("O"), hidden: true}},
			flags:  named, failed: []string{"a.jpg"}, wantIDs: []string{"a", "b"}},
		{name: "the dry run says it cannot see such assets", files: map[string]string{"a.jpg": "J"},
			flags: append(with(), "--dry-run"), wantTip: "overwrite=0"},

		// A changed file replaces its asset by public ID: options that would send it elsewhere
		// are left off that request, so it lands on the asset.
		{name: "replace with a folder option", files: map[string]string{"a.jpg": "J2"}, remote: q1(),
			flags: join(o("folder", "x")), wantIDs: []string{"q1"}, sent: map[string]string{"folder": "", "public_id": "q1"}},
		{name: "replace with public_id_prefix", files: map[string]string{"a.jpg": "J2"}, remote: q1(),
			flags: join(o("public_id_prefix", "pre")), wantIDs: []string{"q1"}, sent: map[string]string{"public_id_prefix": ""}},
		{name: "replace with use_asset_folder_as_public_id_prefix", files: map[string]string{"a.jpg": "J2"}, remote: q1(),
			flags: join(o("use_asset_folder_as_public_id_prefix", "true")), wantIDs: []string{"q1"},
			sent: map[string]string{"use_asset_folder_as_public_id_prefix": ""}},
		{name: "replace, named, with a folder: the dry run too", files: map[string]string{"a.jpg": "J2"}, remote: q1(),
			flags: append(with(o("folder", "x")), "--dry-run")},
		{name: "replace with another delivery type", files: map[string]string{"a.jpg": "J2"}, remote: q1(),
			flags: join(o("type", "private")), code: clierr.Usage, wantErr: []string{"-o type"}},
		{name: "replace with another resource type", files: map[string]string{"a.jpg": "J2"}, remote: q1(),
			flags: join(o("resource_type", "raw")), code: clierr.Usage, wantErr: []string{"-o resource_type"}},
		{name: "replace with the asset's own delivery type", files: map[string]string{"a.jpg": "J2"},
			remote: []*fakeAsset{{PublicID: "q1", Format: "jpg", Type: "private", DisplayName: "a", AssetFolder: "f", data: []byte("J")}},
			flags:  join(o("type", "private")), wantIDs: []string{"q1"}},
		{name: "replace with options that leave it in place", files: map[string]string{"a.jpg": "J2"}, remote: q1(),
			flags: with(o("filename_override", "z"), o("type", "upload")), wantIDs: []string{"q1"}},
		// A raw asset and a format: kept when the ID already has the format's extension (live:
		// r4qr.txt with format=txt stayed), left off when the ID has the file's own, else refused.
		// (A matched raw asset's ID ends with the file's extension, or has none.)
		{name: "replace raw: the ID ends with the format's extension", files: map[string]string{"r.csv": "R2"},
			remote: []*fakeAsset{{PublicID: "rnd8.csv", ResourceType: "raw", DisplayName: "r.csv", AssetFolder: "f", data: []byte("R")}},
			flags:  join(o("format", "csv")), wantIDs: []string{"rnd8.csv"}, sent: map[string]string{"format": "csv", "public_id": "rnd8.csv"}},
		{name: "replace raw: the ID ends with the file's extension", files: map[string]string{"r.csv": "R2"},
			remote: []*fakeAsset{{PublicID: "rnd9.csv", ResourceType: "raw", DisplayName: "r.csv", AssetFolder: "f", data: []byte("R")}},
			flags:  join(o("format", "txt")), wantIDs: []string{"rnd9.csv"}, sent: map[string]string{"format": "", "public_id": "rnd9.csv"},
			wantWarn: `-o format txt is left off the replacement of "r.csv"`},
		{name: "replace raw: neither", files: map[string]string{"r.csv": "R2"},
			remote: []*fakeAsset{{PublicID: "rnd9", ResourceType: "raw", DisplayName: "r.csv", AssetFolder: "f", data: []byte("R")}},
			flags:  join(o("format", "txt")), code: clierr.Usage, wantErr: []string{"-o format", "rnd9"}},

		// -o upload_preset: read once.
		{name: "a preset that names uploads after their files", files: map[string]string{"a.jpg": "J", "a.png": "P"},
			presets: map[string]string{"p": `{"name":"p","settings":{"use_filename":true,"unique_filename":false}}`},
			flags:   join(o("upload_preset", "p")), code: clierr.Conflict, wantErr: []string{"a (image)"}},
		{name: "a preset with random IDs", files: map[string]string{"a.jpg": "J", "a.png": "P"},
			presets: map[string]string{"p": `{"name":"p","settings":{"tags":"x"}}`},
			flags:   join(o("upload_preset", "p")), wantIDs: []string{"rnd001", "rnd002"}},
		{name: "a preset prefix beside sync's asset folder was not checked", files: map[string]string{"a.jpg": "J"},
			presets: map[string]string{"p": `{"name":"p","settings":{"use_filename":true,"unique_filename":false,"public_id_prefix":"pre"}}`},
			flags:   join(o("upload_preset", "p")), code: clierr.Usage, wantErr: []string{"Upload preset p", "public_id_prefix"}},
		{name: "a preset with the asset folder as prefix", files: map[string]string{"s/x.jpg": "1", "t/x.jpg": "2"},
			presets: map[string]string{"p": `{"name":"p","settings":{"use_filename":true,"unique_filename":false,"use_asset_folder_as_public_id_prefix":true}}`},
			flags:   join(o("upload_preset", "p")), wantIDs: []string{"f/s/x", "f/t/x"}, sent: map[string]string{"overwrite": "0"}},
		{name: "a preset's own overwrite is kept", files: map[string]string{"a.jpg": "J"},
			presets: map[string]string{"p": `{"name":"p","settings":{"use_filename":true,"unique_filename":false,"overwrite":true}}`},
			flags:   join(o("upload_preset", "p")), wantIDs: []string{"a"}, sent: map[string]string{"overwrite": ""}},
		{name: "a preset that cannot be read: warned", files: map[string]string{"a.jpg": "J", "a.png": "P"}, presetStatus: 500,
			flags: join(o("upload_preset", "p")), wantIDs: []string{"rnd001", "rnd002"}, wantWarn: "cannot check public-ID collisions",
			sent: map[string]string{"overwrite": "0"}},
		{name: "a preset that cannot be read, over an asset outside the folder", files: map[string]string{"a.jpg": "J"}, presetStatus: 500,
			remote: []*fakeAsset{{PublicID: "a", Format: "jpg", DisplayName: "a", AssetFolder: "elsewhere", data: []byte("O"), hidden: true}},
			flags:  join(o("upload_preset", "p"), o("use_filename", "true"), o("unique_filename", "false")), failed: []string{"a.jpg"},
			wantIDs: []string{"a"}},
		{name: "the dry run tip with a preset that cannot be read", files: map[string]string{"a.jpg": "J"}, presetStatus: 500,
			flags: append(join(o("upload_preset", "p")), "--dry-run"), wantTip: "overwrite=0"},
		// Prefixes are stored as given, not cleaned like a file name (asset
		// folder "r4z dir" gave "r4z dir/r4zb"; public_id_prefix "r4 site" gave "r4 site/r4zc").
		{name: "a prefix with a space is kept as given", files: map[string]string{"my dir/x.jpg": "1", "my_dir/x.jpg": "2"},
			flags: with(o("use_asset_folder_as_public_id_prefix", "true")), wantIDs: []string{"f/my dir/x", "f/my_dir/x"}},
		{name: "public_id_prefix with a space", files: map[string]string{"a.jpg": "1"},
			flags: with(o("public_id_prefix", "my site")), wantIDs: []string{"my site/a"}},
		{name: "a prefix with a slash at an end", files: map[string]string{"a.jpg": "1"},
			flags: with(o("public_id_prefix", "pre/")), code: clierr.Usage, wantErr: []string{"-o public_id_prefix"}},
		// The preset's settings, worded for the preset and planned where proven.
		{name: "a preset public_id", files: map[string]string{"a.jpg": "J"},
			presets: map[string]string{"p": `{"name":"p","settings":{"public_id":"same"}}`},
			flags:   join(o("upload_preset", "p")), code: clierr.Usage, wantErr: []string{"Upload preset p", "public_id",
				`the upload of "a.jpg" would get that public ID`},
			notErr: []string{"use_filename", "named after their files", "every upload"}},
		{name: "a preset public_id, two files", files: map[string]string{"a.jpg": "J", "b.jpg": "B"},
			presets: map[string]string{"p": `{"name":"p","settings":{"public_id":"same"}}`},
			flags:   join(o("upload_preset", "p")), code: clierr.Usage, wantErr: []string{"Upload preset p sets public_id, so every upload would get that one public ID"}},
		{name: "a preset folder on named new uploads", files: map[string]string{"a.jpg": "J"},
			presets: map[string]string{"p": `{"name":"p","settings":{"use_filename":true,"unique_filename":false,"folder":"pf"}}`},
			flags:   join(o("upload_preset", "p")), code: clierr.Usage, wantErr: []string{"Upload preset p's folder", "upload preset p's use_filename"},
			notErr: []string{"-o use_filename", "-o unique_filename"}},
		{name: "a preset folder with -o naming", files: map[string]string{"a.jpg": "J"},
			presets: map[string]string{"p": `{"name":"p","settings":{"folder":"pf"}}`},
			flags:   with(o("upload_preset", "p")), code: clierr.Usage, wantErr: []string{"Upload preset p's folder", "-o use_filename"}},
		{name: "a preset format on images is planned", files: map[string]string{"a.jpg": "J", "a.png": "P"},
			presets: map[string]string{"p": `{"name":"p","settings":{"use_filename":true,"unique_filename":false,"format":"webp"}}`},
			flags:   join(o("upload_preset", "p")), code: clierr.Conflict, wantErr: []string{"a (image)"}},
		{name: "a preset format on a raw file is not", files: map[string]string{"r.csv": "R"},
			presets: map[string]string{"p": `{"name":"p","settings":{"use_filename":true,"unique_filename":false,"format":"txt"}}`},
			flags:   join(o("upload_preset", "p")), code: clierr.Usage, wantErr: []string{"Upload preset p's format"}},
		{name: "a preset resource_type equal to sync's", files: map[string]string{"a.jpg": "J", "a.png": "P"},
			presets: map[string]string{"p": `{"name":"p","settings":{"use_filename":true,"unique_filename":false,"resource_type":"auto"}}`},
			flags:   join(o("upload_preset", "p")), code: clierr.Conflict, wantErr: []string{"a (image)"}},
		{name: "a preset resource_type other than sync's", files: map[string]string{"a.jpg": "J"},
			presets: map[string]string{"p": `{"name":"p","settings":{"use_filename":true,"unique_filename":false,"resource_type":"raw"}}`},
			flags:   join(o("upload_preset", "p")), code: clierr.Usage, wantErr: []string{"Upload preset p's resource_type"}},
		{name: "a preset folder on a replacement cannot be left off", files: map[string]string{"a.jpg": "J2"}, remote: q1(),
			presets: map[string]string{"p": `{"name":"p","settings":{"folder":"pf"}}`},
			flags:   join(o("upload_preset", "p")), code: clierr.Usage, wantErr: []string{"Upload preset p", "folder", "q1"}},
		{name: "a preset without naming settings on a replacement", files: map[string]string{"a.jpg": "J2"}, remote: q1(),
			presets: map[string]string{"p": `{"name":"p","settings":{"tags":"x"}}`},
			flags:   join(o("upload_preset", "p")), wantIDs: []string{"q1"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { runDynCase(t, c) })
	}
}

func runDynCase(t *testing.T, c dynCase) {
	t.Helper()
	e := newEnv(t, "dynamic", c.files)
	e.cloud.presets, e.cloud.presetStatus = c.presets, c.presetStatus
	for _, a := range c.remote {
		e.cloud.add(a)
	}
	before := e.cloud.ids()
	res, err := e.run(c.flags...)
	if c.code == "" {
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range res.Items {
			want := false
			for _, f := range c.failed {
				want = want || it.ID == f
			}
			switch {
			case want && (it.OK || it.Error == nil || it.Error.Code != string(clierr.Conflict) || !strings.Contains(it.Error.Message, "already exists outside")):
				t.Errorf("item %s: want CONFLICT, got %q", it.ID, rows(res))
			case !want && !it.OK:
				t.Errorf("item %q", rows(res))
			}
		}
		if got := e.cloud.ids(); c.wantIDs != nil && !reflect.DeepEqual(got, c.wantIDs) {
			t.Errorf("ids %v, want %v", got, c.wantIDs)
		}
		if c.wantWarn != "" && !strings.Contains(strings.Join(res.Warnings, "\n"), c.wantWarn) {
			t.Errorf("warnings %q, want %q", res.Warnings, c.wantWarn)
		}
		if c.wantTip != "" && !strings.Contains(strings.Join(res.Tips, "\n"), c.wantTip) {
			t.Errorf("tips %q, want %q", res.Tips, c.wantTip)
		}
		for _, r := range e.cloud.requests("POST", "/upload") {
			for k, v := range c.sent {
				if got, ok := r.fields[k]; v == "" && ok || v != "" && got != v {
					t.Errorf("upload sent %s=%q (present %v), want %q", k, got, ok, v)
				}
			}
		}
		if len(c.files) > 0 && c.wantIDs == nil && e.cloud.writes() != 0 && strings.Contains(strings.Join(c.flags, " "), "--dry-run") {
			t.Errorf("%d writes in a dry run", e.cloud.writes())
		}
		return
	}
	var ce *clierr.Error
	if !errors.As(err, &ce) || ce.Code != c.code {
		t.Fatalf("error %v, want %s", err, c.code)
	}
	for _, w := range c.wantErr {
		if !strings.Contains(ce.Message, w) {
			t.Errorf("message %q does not mention %s", ce.Message, w)
		}
	}
	for _, w := range c.notErr {
		if strings.Contains(ce.Message+" "+ce.Fix, w) {
			t.Errorf("message %q / fix %q mentions %s", ce.Message, ce.Fix, w)
		}
	}
	if ce.Fix == "" {
		t.Error("no fix")
	}
	if c.code == clierr.Conflict && !strings.Contains(ce.Fix, "Rename or move") {
		t.Errorf("fix %q", ce.Fix)
	}
	if n := e.cloud.writes(); n != 0 {
		t.Errorf("%d requests that write", n)
	}
	if got := e.cloud.ids(); !reflect.DeepEqual(got, before) {
		t.Errorf("cloud changed: %v → %v", before, got)
	}
}

// Without the fix the reproduction: two uploads of one public ID, the second replacing the
// first, exit 0; every later push uploads one of them again. With it, nothing is uploaded.
func TestDynamicNamedCollisionUploadsNothing(t *testing.T) {
	e := newEnv(t, "dynamic", map[string]string{"a.jpg": "J", "a.png": "P"})
	_, err := e.run("--push", "-o", assets.JoinOldPair("use_filename", "true"), "-o", assets.JoinOldPair("unique_filename", "false"))
	var ce *clierr.Error
	if !errors.As(err, &ce) || ce.Code != clierr.Conflict {
		t.Fatalf("error %v", err)
	}
	if n := len(e.cloud.requests("POST", "/upload")); n != 0 {
		t.Errorf("%d uploads", n)
	}
}

// The workflow item 2 unblocks: named uploads under a folder option, then a changed file on
// the next push replaces its asset in place, and a third push finds everything in sync.
func TestDynamicNamedWithFolderAcrossPushes(t *testing.T) {
	flags := []string{"--push", "-o", assets.JoinOldPair("use_filename", "true"), "-o", assets.JoinOldPair("unique_filename", "false"),
		"-o", assets.JoinOldPair("folder", "x")}
	e := newEnv(t, "dynamic", map[string]string{"a.jpg": "J", "b.jpg": "B"})
	e.mustRun(flags...)
	if got := e.cloud.ids(); !reflect.DeepEqual(got, []string{"x/a", "x/b"}) {
		t.Fatalf("first push: ids %v", got)
	}
	e.write("a.jpg", "J2")
	res := e.mustRun(flags...)
	if got := rows(res); !reflect.DeepEqual(got, []string{"a.jpg true uploaded x/a 2"}) {
		t.Errorf("second push %q", got)
	}
	if got := e.cloud.ids(); !reflect.DeepEqual(got, []string{"x/a", "x/b"}) || string(e.cloud.find("x/a").data) != "J2" {
		t.Errorf("second push: ids %v", got)
	}
	if res := e.mustRun(flags...); len(res.Items) != 0 {
		t.Errorf("third push %q", rows(res))
	}
}

// The preset is read once per run, in a dry run too, and only when there is something to upload.
func TestDynamicPresetReadOnce(t *testing.T) {
	e := newEnv(t, "dynamic", map[string]string{"a.jpg": "J", "b.jpg": "B"})
	e.cloud.presets = map[string]string{"p": `{"name":"p","settings":{}}`}
	e.mustRun("--push", "--dry-run", "-o", assets.JoinOldPair("upload_preset", "p"))
	if n := len(e.cloud.requests("GET", "/upload_presets/p")); n != 1 {
		t.Errorf("%d preset reads", n)
	}
	f := newEnv(t, "fixed", map[string]string{"a.jpg": "J"})
	f.mustRun("--push", "-o", assets.JoinOldPair("upload_preset", "p"))
	if n := len(f.cloud.requests("GET", "/upload_presets/p")); n != 0 {
		t.Errorf("fixed mode: %d preset reads", n)
	}
}

// Index lag and no sync record (a CI job): the second push of named uploads finds nothing in
// the listing, sends them again with overwrite=0 and is answered existing. The answer names the
// stored asset's asset folder, display name and etag: an asset where this
// file maps to is sync's own; unchanged, it is in sync; changed, it is replaced in place.
func TestDynamicNamedIndexLag(t *testing.T) {
	named := []string{"--push", "-o", assets.JoinOldPair("use_filename", "true"), "-o", assets.JoinOldPair("unique_filename", "false")}
	setup := func(t *testing.T) *env {
		e := newEnv(t, "dynamic", map[string]string{"a.jpg": "J", "b.png": "B"})
		e.cloud.indexLag = true
		e.mustRun(named...)
		e.cache = t.TempDir() // another machine: no sync record
		return e
	}
	t.Run("unchanged: in sync", func(t *testing.T) {
		e := setup(t)
		res := e.mustRun(named...)
		if len(res.Items) != 0 {
			t.Errorf("rows %q", rows(res))
		}
		if got := e.cloud.ids(); !reflect.DeepEqual(got, []string{"a", "b"}) || string(e.cloud.find("a").data) != "J" {
			t.Errorf("ids %v", got)
		}
	})
	t.Run("changed: replaced in place", func(t *testing.T) {
		e := setup(t)
		e.write("a.jpg", "J2")
		n := len(e.cloud.requests("POST", "/upload"))
		res := e.mustRun(named...)
		if got := rows(res); !reflect.DeepEqual(got, []string{"a.jpg true uploaded a 2"}) {
			t.Errorf("rows %q", got)
		}
		if got := e.cloud.ids(); !reflect.DeepEqual(got, []string{"a", "b"}) || string(e.cloud.find("a").data) != "J2" {
			t.Errorf("ids %v", got)
		}
		// Workers run at once: find the replacement among the second push's requests.
		ups := e.cloud.requests("POST", "/upload")[n:]
		var re map[string]string
		for _, u := range ups {
			if u.fields["public_id"] != "" {
				re = u.fields
			}
		}
		if len(ups) != 3 || re["public_id"] != "a" || re["overwrite"] != "1" || re["invalidate"] != "1" {
			t.Errorf("%d uploads; the replacement %v", len(ups), re)
		}
	})
	t.Run("an answer that does not say where: CONFLICT for both", func(t *testing.T) {
		e := newEnv(t, "dynamic", map[string]string{"a.jpg": "J"})
		e.cloud.onUpload = func(int, fakeReq) (int, string) {
			return 200, `{"public_id":"a","resource_type":"image","type":"upload","existing":true,"asset_id":"x1"}`
		}
		res, err := e.run(named...)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Items) != 1 || res.Items[0].OK || res.Items[0].Error.Code != string(clierr.Conflict) ||
			!strings.Contains(res.Items[0].Error.Message, "in a minute") || strings.Contains(res.Items[0].Error.Fix, "remove") {
			t.Errorf("rows %q", rows(res))
		}
	})
}

// Nothing to upload: the preset is not read.
func TestDynamicPresetNotReadWhenInSync(t *testing.T) {
	e := newEnv(t, "dynamic", map[string]string{"a.jpg": "J"})
	e.mustRun("--push")
	e.cloud.presets = map[string]string{"p": `{"name":"p","settings":{}}`}
	e.mustRun("--push", "-o", assets.JoinOldPair("upload_preset", "p"))
	if n := len(e.cloud.requests("GET", "/upload_presets/p")); n != 0 {
		t.Errorf("%d preset reads", n)
	}
}

// A preset name is one part of the address, escaped ("a/b" is a%2Fb).
func TestDynamicPresetNameEscaped(t *testing.T) {
	e := newEnv(t, "dynamic", map[string]string{"a.jpg": "J"})
	e.cloud.presets = map[string]string{"a/b": `{"name":"a/b","settings":{}}`}
	e.mustRun("--push", "-o", assets.JoinOldPair("upload_preset", "a/b"))
	reqs := e.cloud.requests("GET", "/upload_presets/a/b")
	if len(reqs) != 1 || reqs[0].raw != "/v1_1/demo/upload_presets/a%2Fb" {
		t.Errorf("reads %+v", reqs)
	}
}

// The local folder synced to the root: no asset folder to prefix, refused.
func TestDynamicAssetFolderPrefixAtRoot(t *testing.T) {
	e := newEnv(t, "dynamic", map[string]string{"a.jpg": "J"})
	rc, _ := e.rc(false, "")
	_, err := e.opts("--push", "-o", assets.JoinOldPair("use_filename", "true"), "-o", assets.JoinOldPair("unique_filename", "false"),
		"-o", assets.JoinOldPair("use_asset_folder_as_public_id_prefix", "true")).Run(rc, []string{e.root, ""})
	var ce *clierr.Error
	if !errors.As(err, &ce) || ce.Code != clierr.Usage || !strings.Contains(ce.Message, "use_asset_folder_as_public_id_prefix") {
		t.Fatalf("error %v", err)
	}
	if e.cloud.writes() != 0 {
		t.Error("written")
	}
}
