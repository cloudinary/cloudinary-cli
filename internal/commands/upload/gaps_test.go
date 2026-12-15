package upload

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
)

// get reads one field of rec.
func get(rec output.Record, name string) any {
	v, _ := rec.Get(name)
	return v
}

// A raw file's explicit public ID is planned as the service stored it: its
// extension appended, or put in place of the same one in any letter case; a format parameter's
// extension stands for the file's. With resource type auto an extension outside the image and
// video tables is not sure to be raw (the service decides from the content): the ID is shown
// as given, with a warning. An image keeps the ID.
func TestDryRunRawExplicitID(t *testing.T) {
	dir := t.TempDir()
	csv := write(t, dir, "b.csv", "a,b\n")
	upper := write(t, dir, "B.CSV", "a,b\n")
	gz := write(t, dir, "x.tar.gz", "z")
	env := write(t, dir, ".env", "A=1")
	png := write(t, dir, "b.png", "P")
	jfif := write(t, dir, "c.jfif", "J")
	for _, c := range []struct {
		file   string
		flags  []string
		wantID string
		warn   string
	}{
		{csv, []string{"--resource-type", "raw", "--public-id", "a/b"}, "a/b.csv", ""},
		{csv, []string{"--resource-type", "raw", "--public-id", "a/c.csv"}, "a/c.csv", ""},
		{csv, []string{"--resource-type", "raw", "--public-id", "a/e.txt"}, "a/e.txt.csv", ""},
		{upper, []string{"--resource-type", "raw", "--public-id", "a/b.csv"}, "a/b.CSV", ""},
		{csv, []string{"--resource-type", "raw", "--public-id", "a/b."}, "a/b..csv", ""},
		{gz, []string{"--resource-type", "raw", "--public-id", "a/t"}, "a/t.gz", ""},
		{env, []string{"--resource-type", "raw", "--public-id", "a/e"}, "a/e.env", ""},
		{csv, []string{"--resource-type", "raw", "--public-id", "a/f", "--param", "format=txt"}, "a/f.txt", ""},
		// R4qr.txt with format=txt stayed r4qr.txt; another letter case was not
		// checked.
		{csv, []string{"--resource-type", "raw", "--public-id", "a/f.txt", "--param", "format=txt"}, "a/f.txt", ""},
		{csv, []string{"--resource-type", "raw", "--public-id", "a/f.TXT", "--param", "format=txt"}, "a/f.TXT", "was not checked"},
		{csv, []string{"--resource-type", "raw", "--folder", "f", "--public-id", "b"}, "f/b.csv", ""},
		{csv, []string{"--public-id", "a/d"}, "a/d", "decides from the content"},
		{jfif, []string{"--public-id", "a/j"}, "a/j", "decides from the content"},
		{csv, []string{"--resource-type", "image", "--public-id", "a/b"}, "a/b", ""},
		{png, []string{"--public-id", "a/b"}, "a/b", ""},
		{png, []string{"--resource-type", "raw", "--public-id", "a/b"}, "a/b.png", ""},
		// A remote source: the service names a raw file from what it fetches, which the dry run
		// cannot see, so no extension is planned.
		{"https://example.com/x/report.csv?v=1", []string{"--resource-type", "raw", "--public-id", "r"}, "r", "cannot see"},
		{"https://example.com/get.php?f=a.csv", []string{"--resource-type", "raw", "--public-id", "q"}, "q", "cannot see"},
		// A name ending in a dot was not checked.
		{write(t, dir, "b.", "x"), []string{"--resource-type", "raw", "--public-id", "a/b"}, "a/b", "was not checked"},
		// Under auto, an extensionless file has no extension to warn about.
		{write(t, dir, "README", "x"), []string{"--public-id", "a/r"}, "a/r", ""},
		// Under auto without --public-id, an extension outside the image and video tables is
		// planned as before, with the same warning as with one.
		{jfif, nil, "c.jfif", "decides from the content"},
		// Named after the file, a raw file with a format takes the format's extension (live:
		// b3.csv with format=txt became b3.txt).
		{csv, []string{"--resource-type", "raw", "--param", "format=txt"}, "b.txt", ""},
	} {
		rc, api, _, _ := setup(t, okReply(false))
		rc.Options.DryRun = true
		res, err := parsed(t, c.flags...).Run(rc, []string{c.file})
		if err != nil || len(res.Records) != 1 || res.Records[0].ID() != c.wantID {
			t.Errorf("%s %v: %v %v", c.file, c.flags, err, res.Records)
			continue
		}
		if c.warn == "" && len(res.Warnings) != 0 || c.warn != "" && (len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], c.warn)) {
			t.Errorf("%s %v: warnings %q", c.file, c.flags, res.Warnings)
		}
		if len(api.reqs) != 0 {
			t.Errorf("%s %v: %d requests in a dry run", c.file, c.flags, len(api.reqs))
		}
	}
}

// Where the dry run cannot see the extension (a data: source), a raw or auto upload with an
// explicit public ID keeps it as given, with a warning that a raw file keeps its extension.
func TestDryRunRawExplicitIDUnknownExtension(t *testing.T) {
	for _, rt := range []string{"auto", "raw"} {
		rc, _, _, _ := setup(t, okReply(false))
		rc.Options.DryRun = true
		res, err := parsed(t, "--resource-type", rt, "--public-id", "d").Run(rc, []string{"data:text/plain;base64,QQ=="})
		if err != nil || res.Records[0].ID() != "d" || len(res.Warnings) != 1 ||
			!strings.Contains(res.Warnings[0], "raw file keeps its extension") ||
			!strings.HasPrefix(res.Warnings[0], "The public ID of a data: source is shown as given") {
			t.Errorf("%s: %v %q %q", rt, err, res.Records[0].ID(), res.Warnings)
		}
	}
	rc, _, _, _ := setup(t, okReply(false))
	rc.Options.DryRun = true
	res, err := parsed(t, "--resource-type", "image", "--public-id", "d").Run(rc, []string{"data:image/png;base64,QQ=="})
	if err != nil || len(res.Warnings) != 0 {
		t.Errorf("image: %v %q", err, res.Warnings)
	}
}

// The large-file lookup asks for the ID the service would store: B.CSV as raw with
// --public-id a/big.csv is a/big.CSV (live); as auto, the ID as given, as before.
func TestLargeFileLookupRawID(t *testing.T) {
	for _, c := range []struct {
		rt, want string
	}{{"raw", "/v1_1/demo/resources/raw/upload/a/big.CSV"}, {"auto", "/v1_1/demo/resources/raw/upload/a/big.csv"}} {
		dir := t.TempDir()
		f := write(t, dir, "BIG.CSV", strings.Repeat("x", 64))
		rc, api, _, _ := setup(t, okReply(false))
		o := parsed(t, "--resource-type", c.rt, "--public-id", "a/big.csv")
		o.threshold = 10
		if _, err := o.Run(rc, []string{f}); err != nil {
			t.Fatal(err)
		}
		if len(api.reqs) == 0 || api.reqs[0].method != http.MethodGet || api.reqs[0].path != c.want {
			t.Errorf("%s: first request %+v, want GET %s", c.rt, api.reqs, c.want)
		}
	}
}

// Without an explicit ID, raw files keep their extensions, so a.csv and a.txt are two assets
// (no collision) while a.png and a.jpg are one (a collision), with the IDs the dry run shows.
func TestRawCollisionsUseThePlannedID(t *testing.T) {
	dir := t.TempDir()
	csv, txt := write(t, dir, "a.csv", "1"), write(t, dir, "a.txt", "2")
	rc, _, _, _ := setup(t, okReply(false))
	rc.Options.DryRun = true
	res, err := parsed(t).Run(rc, []string{csv, txt})
	if err != nil || res.Records[0].ID() != "a.csv" || res.Records[1].ID() != "a.txt" {
		t.Errorf("a.csv, a.txt: %v %v", err, res.Records)
	}
	// As raw by flag, a.png and a.jpg keep their extensions too: no collision.
	png, jpg := write(t, dir, "a.png", "1"), write(t, dir, "a.jpg", "2")
	rc, _, _, _ = setup(t, okReply(false))
	rc.Options.DryRun = true
	res, err = parsed(t, "--resource-type", "raw").Run(rc, []string{png, jpg})
	if err != nil || res.Records[0].ID() != "a.png" || res.Records[1].ID() != "a.jpg" {
		t.Errorf("raw a.png, a.jpg: %v %v", err, res.Records)
	}
	rc, _, _, _ = setup(t, okReply(false))
	rc.Options.DryRun = true
	_, err = parsed(t).Run(rc, []string{png, jpg})
	if errCode(err) != clierr.Conflict {
		t.Errorf("auto a.png, a.jpg: %v, want CONFLICT", err)
	}
}

// access_control is one of upload's fields, after the asset record's and before existing and
// file, with the service's value; the default columns do not change. The fields --wait adds
// come last.
func TestAccessControlField(t *testing.T) {
	want := append(assets.Fields(), FieldAccessControl, FieldExisting, FieldFile, FieldWait, FieldBatchID, FieldEager, FieldUnrecognised)
	if !slices.Equal(Fields(), want) {
		t.Errorf("Fields %q, want %q", Fields(), want)
	}
	if slices.Contains(DefaultFields(), FieldAccessControl) {
		t.Errorf("default columns %q", DefaultFields())
	}
	dir := t.TempDir()
	f := write(t, dir, "a.png", "A")
	rc, _, _, _ := setup(t, func(_ int, _ sent) (int, string) {
		return 200, `{"public_id":"a","access_control":[{"access_type":"anonymous","start":"2024-03-15T09:00:00Z"}],"existing":false}`
	})
	res, err := parsed(t).Run(rc, []string{f})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(get(res.Records[0], FieldAccessControl))
	if string(got) != `[{"access_type":"anonymous","start":"2024-03-15T09:00:00Z"}]` {
		t.Errorf("access_control %s", got)
	}
	// An answer without it is read as before: null.
	rc, _, _, _ = setup(t, okReply(false))
	res, err = parsed(t).Run(rc, []string{f})
	if err != nil || get(res.Records[0], FieldAccessControl) != nil {
		t.Errorf("no access_control: %v %v", err, get(res.Records[0], FieldAccessControl))
	}
}

// presetBody is a preset read as the service answers it (testdata/recordings/api/
// get-upload-preset.json's shape).
const presetBody = `{"name":"web","unsigned":false,"settings":{"overwrite":true,"use_filename":true,` +
	`"unique_filename":false,"type":"authenticated","tags":["r2a","r2b"],"moderation":"manual",` +
	`"transformation":[{"width":1000,"crop":"limit"}],"eager":[[{"width":100,"crop":"fill"}]],` +
	`"access_control":"[{\"access_type\": \"anonymous\", \"start\": \"2024-03-15T09:00:00Z\"}]",` +
	`"asset_folder":"r2test","notification_url":"https://hooks.example.test/secret-path-77",` +
	`"undeclared":{"x":1}},"external_id":"e1"}`

// presetFake answers GET upload_presets/<name> with status and body, and GET config with the
// folder mode (mode "" answers 500).
func presetFake(status int, body, mode string) func(string) (int, string) {
	return func(p string) (int, string) {
		if strings.HasSuffix(p, "/config") {
			if mode == "" {
				return 500, `{"error":{"message":"boom"}}`
			}
			return 200, `{"settings":{"folder_mode":"` + mode + `"}}`
		}
		return status, body
	}
}

// presetSetup is setup with presetFake in dynamic folder mode; run runs the dry run on files
// (shoe.png when none) with flags.
func presetSetup(t *testing.T, status int, body string) (*fakeAPI, func(flags ...string) (output.Result, error)) {
	t.Helper()
	return presetSetupMode(t, status, body, "dynamic")
}

func presetSetupMode(t *testing.T, status int, body, mode string) (*fakeAPI, func(flags ...string) (output.Result, error)) {
	t.Helper()
	dir := t.TempDir()
	f := write(t, dir, "shoe.png", "S")
	rc, api, _, _ := setup(t, okReply(false))
	api.get = presetFake(status, body, mode)
	rc.Options.DryRun = true
	rc.Options.NoInput = true
	return api, func(flags ...string) (output.Result, error) {
		res, err := parsed(t, flags...).Run(rc, []string{f})
		return shownTips(res), err
	}
}

// shownTips is res with each field tip worded as when its fields are on stdout (--json), as the
// runner words it there, added to Tips.
func shownTips(res output.Result) output.Result {
	for _, ft := range res.FieldTips {
		res.Tips = append(res.Tips, ft.Shown)
	}
	res.FieldTips = nil
	return res
}

// gets lists the paths of the GETs api received.
func gets(api *fakeAPI) []string {
	var out []string
	for _, r := range api.reqs {
		if r.method == http.MethodGet {
			out = append(out, r.path)
		}
	}
	return out
}

// A dry run with --preset reads the preset (no write) and shows in the row what it would
// apply and the service was seen to apply; the summary names the settings that set row values,
// those cld's own parameters and the command line replace, the ones the rows cannot show, and
// transformation and eager without reading them. A preset value never reaches the summary.
func TestDryRunReadsPreset(t *testing.T) {
	api, run := presetSetup(t, 200, presetBody)
	res, err := run("--preset", "web")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"/v1_1/demo/upload_presets/web", "/v1_1/demo/config"}; !slices.Equal(gets(api), want) || len(api.reqs) != 2 {
		t.Fatalf("requests %v, want %v", gets(api), want)
	}
	rec := res.Records[0]
	ac, _ := json.Marshal(get(rec, FieldAccessControl))
	if rec.ID() != "shoe" || get(rec, assets.FieldAssetFolder) != "r2test" || get(rec, assets.FieldType) != "authenticated" ||
		string(ac) != `[{"access_type":"anonymous","start":"2024-03-15T09:00:00Z"}]` {
		t.Errorf("row %v", rec.Fields)
	}
	if len(res.Warnings) != 0 || len(res.Tips) != 1 {
		t.Fatalf("warnings %q tips %q", res.Warnings, res.Tips)
	}
	want := "Read upload preset web: these rows show its asset_folder, type and access_control. " +
		"The values cld sends for overwrite, unique_filename and use_filename replace the preset's (checked against the service). " +
		"Not shown in the rows: its moderation, notification_url, tags and undeclared. " +
		"It has transformation and eager, applied on upload; this dry run does not read them."
	if res.Tips[0] != want {
		t.Errorf("tip\n got %q\nwant %q", res.Tips[0], want)
	}
	all, _ := json.Marshal(struct {
		Records        []output.Record
		Tips, Warnings []string
		Outcome        string
	}{res.Records, res.Tips, res.Warnings, res.Outcome})
	if strings.Contains(string(all), "hooks.example.test") || strings.Contains(string(all), "secret-path-77") {
		t.Errorf("a preset value reached the result: %s", all)
	}
}

// Several files: the preset (and the folder mode) is read once.
func TestDryRunReadsPresetOnce(t *testing.T) {
	dir := t.TempDir()
	a, b, c := write(t, dir, "a.png", "A"), write(t, dir, "b.png", "B"), write(t, dir, "c.png", "C")
	rc, api, _, _ := setup(t, okReply(false))
	api.get = presetFake(200, presetBody, "dynamic")
	rc.Options.DryRun = true
	res, err := parsed(t, "--preset", "web").Run(rc, []string{a, b, c})
	res = shownTips(res)
	if err != nil || len(res.Records) != 3 || len(gets(api)) != 2 || len(res.Tips) != 1 {
		t.Errorf("%v: %d records, gets %v, tips %q", err, len(res.Records), gets(api), res.Tips)
	}
}

// presetCase is one combination of preset settings and sent parameters, with what the service
// stored (dynamic folder mode) as the expectation.
type presetCase struct {
	name     string
	settings string
	flags    []string
	id       string
	af, typ  any
	shown    string // "these rows show its ..." part of the tip, "" for none
	warn     string // a warning that must be given, "" for none
}

// Every combination observed, and the ones not checked, which are shown as without the
// preset with a warning naming the settings.
func TestDryRunPresetCombinations(t *testing.T) {
	cases := []presetCase{
		{"folder+prefix", `{"folder":"pf","public_id_prefix":"pre"}`, nil, "pre/shoe", "pf", nil, "public_id_prefix and folder", ""},
		{"prefix; folder+public_id sent", `{"public_id_prefix":"pre"}`, []string{"--folder", "uf", "--public-id", "x"}, "pre/x", nil, nil, "public_id_prefix", ""},
		{"prefix", `{"public_id_prefix":"pre"}`, nil, "pre/shoe", nil, nil, "public_id_prefix", ""},
		{"af+use", `{"asset_folder":"af","use_asset_folder_as_public_id_prefix":true}`, nil, "af/shoe", "af", nil, "asset_folder and use_asset_folder_as_public_id_prefix", ""},
		{"af+use (text true)", `{"asset_folder":"af","use_asset_folder_as_public_id_prefix":"true"}`, nil, "af/shoe", "af", nil, "asset_folder and use_asset_folder_as_public_id_prefix", ""},
		{"af+use; public_id sent", `{"asset_folder":"af","use_asset_folder_as_public_id_prefix":true}`, []string{"--public-id", "my/id"}, "af/my/id", "af", nil, "asset_folder and use_asset_folder_as_public_id_prefix", ""},
		{"af+use; folder sent", `{"asset_folder":"af","use_asset_folder_as_public_id_prefix":true}`, []string{"--folder", "uf"}, "uf/shoe", "af", nil, "asset_folder", ""},
		{"af+use; asset_folder sent", `{"asset_folder":"af","use_asset_folder_as_public_id_prefix":true}`, []string{"--param", "asset_folder=zz"}, "zz/shoe", nil, nil, "use_asset_folder_as_public_id_prefix", ""},
		{"af+use+prefix", `{"asset_folder":"af","use_asset_folder_as_public_id_prefix":true,"public_id_prefix":"pre"}`, nil, "pre/shoe", "af", nil, "public_id_prefix and asset_folder", ""},
		{"use off", `{"asset_folder":"af","use_asset_folder_as_public_id_prefix":false}`, nil, "shoe", "af", nil, "asset_folder", ""},
		{"folder", `{"folder":"pf"}`, nil, "pf/shoe", "pf", nil, "folder", ""},
		{"folder; folder sent", `{"folder":"pf"}`, []string{"--folder", "uf"}, "uf/shoe", nil, nil, "", ""},
		{"asset_folder", `{"asset_folder":"presetaf"}`, nil, "shoe", "presetaf", nil, "asset_folder", ""},
		{"asset_folder; asset_folder sent", `{"asset_folder":"presetaf"}`, []string{"--param", "asset_folder=explicitaf"}, "shoe", nil, nil, "", ""},
		{"asset_folder; folder sent", `{"asset_folder":"presetaf"}`, []string{"--folder", "explicitfolder"}, "explicitfolder/shoe", "presetaf", nil, "asset_folder", ""},
		{"public_id", `{"public_id":"r3ppresetpid"}`, nil, "r3ppresetpid", nil, nil, "public_id", ""},
		{"filename_override, type, display_name", `{"filename_override":"r3pzzz","type":"authenticated","display_name":"r3p dn"}`, nil, "r3pzzz", nil, "authenticated", "filename_override, type and display_name", ""},
		{"type sent", `{"filename_override":"r3pzzz","type":"authenticated"}`, []string{"--type", "private"}, "r3pzzz", nil, nil, "filename_override", ""},
		{"empty and off settings", `{"folder":"","asset_folder":null,"use_asset_folder_as_public_id_prefix":false,"type":""}`, nil, "shoe", nil, nil, "", ""},
		// Not checked: shown as without the preset, with a warning.
		{"folder+asset_folder", `{"folder":"pf","asset_folder":"af"}`, nil, "shoe", nil, nil, "", "was not checked against the service"},
		{"prefix; asset_folder sent", `{"public_id_prefix":"pre"}`, []string{"--param", "asset_folder=zz"}, "shoe", nil, nil, "", "was not checked against the service"},
		{"public_id+folder", `{"public_id":"p","folder":"pf"}`, nil, "shoe", nil, nil, "", "was not checked against the service"},
		{"use without folder", `{"use_asset_folder_as_public_id_prefix":true}`, nil, "shoe", nil, nil, "", "was not checked against the service"},
		{"naming --param", `{"public_id_prefix":"pre"}`, []string{"--param", "public_id_prefix=other"}, "shoe", nil, nil, "", "was not checked against the service"},
		{"unmodelled", `{"format":"jpg","resource_type":"raw","discard_original_filename":true}`, nil, "shoe", nil, nil, "", "do not account for upload preset p's resource_type, format and discard_original_filename"},
	}
	for _, c := range cases {
		_, run := presetSetup(t, 200, `{"name":"p","settings":`+c.settings+`}`)
		res, err := run(append([]string{"--preset", "p"}, c.flags...)...)
		if err != nil || len(res.Records) != 1 {
			t.Errorf("%s: %v %+v", c.name, err, res)
			continue
		}
		rec := res.Records[0]
		if rec.ID() != c.id || get(rec, assets.FieldAssetFolder) != c.af || get(rec, assets.FieldType) != c.typ {
			t.Errorf("%s: id %q af %v type %v, want %q %v %v", c.name, rec.ID(), get(rec, assets.FieldAssetFolder), get(rec, assets.FieldType), c.id, c.af, c.typ)
		}
		tip := strings.Join(res.Tips, "\n")
		if c.shown == "" && !strings.Contains(tip, "none of its settings change these rows") ||
			c.shown != "" && !strings.Contains(tip, "these rows show its "+c.shown+".") {
			t.Errorf("%s: tip %q, want shown %q", c.name, tip, c.shown)
		}
		warns := strings.Join(res.Warnings, "\n")
		if c.warn == "" && warns != "" || c.warn != "" && !strings.Contains(warns, c.warn) {
			t.Errorf("%s: warnings %q, want %q", c.name, warns, c.warn)
		}
	}
}

// What cld sends on its own (use_filename, unique_filename, overwrite) is said to replace the
// preset's, apart from what the command line replaces; sent tags replace the preset's, not
// merged (all observed). A setting is never both shown and replaced.
func TestDryRunPresetReplacedWording(t *testing.T) {
	_, run := presetSetup(t, 200, `{"name":"p","settings":{"overwrite":true,"use_filename":false,"unique_filename":true,"tags":["a"],"type":"authenticated"}}`)
	res, err := run("--preset", "p", "-t", "b", "--type", "private", "--overwrite")
	if err != nil {
		t.Fatal(err)
	}
	tip := res.Tips[0]
	for _, want := range []string{
		"none of its settings change these rows.",
		"The values cld sends for unique_filename and use_filename replace the preset's (checked against the service).",
		"The command line replaces its overwrite, tags and type (tags are replaced, not merged).",
	} {
		if !strings.Contains(tip, want) {
			t.Errorf("tip %q lacks %q", tip, want)
		}
	}
	// One unread setting is "it".
	_, run = presetSetup(t, 200, `{"name":"p","settings":{"eager":"w_10"}}`)
	res, _ = run("--preset", "p")
	if !strings.HasSuffix(res.Tips[0], "It has eager, applied on upload; this dry run does not read it.") {
		t.Errorf("tip %q", res.Tips[0])
	}
}

// The naming of a preset was checked in dynamic folder mode only: in fixed mode, or when the
// mode cannot be read, the public ID and asset folder are shown as without the preset, with a
// warning; a preset that names nothing needs no mode read.
func TestDryRunPresetFolderMode(t *testing.T) {
	for _, c := range []struct{ mode, warn string }{
		{"fixed", "this product environment uses fixed folders"},
		{"", "the folder mode could not be read"},
	} {
		_, run := presetSetupMode(t, 200, `{"name":"p","settings":{"public_id_prefix":"pre","type":"authenticated"}}`, c.mode)
		res, err := run("--preset", "p")
		if err != nil || res.Records[0].ID() != "shoe" || get(res.Records[0], assets.FieldType) != "authenticated" ||
			len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], c.warn) || !strings.Contains(res.Warnings[0], "public_id_prefix") {
			t.Errorf("%q: %v %v %q", c.mode, err, res.Records[0].Fields, res.Warnings)
		}
	}
	api, run := presetSetupMode(t, 200, `{"name":"p","settings":{"type":"authenticated"}}`, "")
	if _, err := run("--preset", "p"); err != nil || len(gets(api)) != 1 {
		t.Errorf("no naming: %v, gets %v", err, gets(api))
	}
}

// A preset that cannot be read keeps today's row and adds a warning; the dry run never fails
// on it. A missing preset (404) is what a real run hits (HTTP 400 "Upload preset
// not found."): each file fails with API and status 400, so the run's fix names the list command
// rather than calling the failure temporary.
func TestDryRunPresetNotRead(t *testing.T) {
	for _, c := range []struct {
		status int
		body   string
		want   string
	}{
		{403, `{"error":{"message":"Forbidden"}}`, "FORBIDDEN"},
		{401, `{"error":{"message":"Invalid credentials"}}`, "AUTH_INVALID"},
		{500, `{"error":{"message":"boom"}}`, "API"},
		{420, `{"error":{"message":"Rate limit"}}`, "RATE_LIMITED"},
		{200, `{"name":"web"}`, "no settings"},
		{200, `not json`, "API"},
	} {
		api, run := presetSetup(t, c.status, c.body)
		res, err := run("--preset", "web")
		if err != nil || len(res.Records) != 1 || res.Records[0].ID() != "shoe" || get(res.Records[0], assets.FieldAssetFolder) != nil {
			t.Errorf("%d: %v %+v", c.status, err, res)
			continue
		}
		if len(api.reqs) != 1 || len(res.Tips) != 0 || len(res.Warnings) != 1 ||
			!strings.Contains(res.Warnings[0], "Upload preset web could not be read") ||
			!strings.Contains(res.Warnings[0], c.want) ||
			!strings.Contains(res.Warnings[0], "these rows do not reflect its settings") {
			t.Errorf("%d: %d requests, warnings %q tips %q", c.status, len(api.reqs), res.Warnings, res.Tips)
		}
	}

	api, run := presetSetup(t, 404, `{"error":{"message":"Upload preset not found"}}`)
	res, err := run("--preset", "nope")
	if err != nil || res.Kind != output.KindBatch || len(res.Items) != 1 || res.Items[0].OK {
		t.Fatalf("404: %v %+v", err, res)
	}
	e := res.Items[0].Error
	if e.Code != string(clierr.API) || e.HTTPStatus != 400 || e.Retryable() ||
		!strings.Contains(e.Message, "Upload preset nope does not exist") ||
		!strings.Contains(e.Message, "HTTP 400): Upload preset not found.") ||
		!strings.Contains(e.Fix, "Upload preset nope does not exist") ||
		!strings.Contains(e.Fix, "cld api upload-presets list-upload-presets") {
		t.Errorf("404 item %+v", e)
	}
	if !res.DryRun || res.Outcome != "Would upload 0 of 1 file to demo; 1 failed." || len(api.reqs) != 1 {
		t.Errorf("404 outcome %q, %d requests", res.Outcome, len(api.reqs))
	}
}

// The preset read honours --timeout when it is shorter than the 15 seconds it allows itself.
func TestDryRunPresetReadTimeout(t *testing.T) {
	dir := t.TempDir()
	f := write(t, dir, "shoe.png", "S")
	rc, api, _, _ := setup(t, okReply(false))
	api.stallGet = true
	rc.Options.DryRun = true
	rc.Options.Timeout, rc.Options.TimeoutSet = 50*time.Millisecond, true
	start := time.Now()
	res, err := parsed(t, "--preset", "web").Run(rc, []string{f})
	if err != nil || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "could not be read") {
		t.Errorf("%v %q", err, res.Warnings)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("the read took %v", d)
	}
}

// A run that uploads never reads the preset: the service applies it.
func TestRealRunDoesNotReadPreset(t *testing.T) {
	dir := t.TempDir()
	f := write(t, dir, "a.png", "A")
	rc, api, _, _ := setup(t, okReply(false))
	api.get = func(string) (int, string) { return 200, presetBody }
	if _, err := parsed(t, "--preset", "web").Run(rc, []string{f}); err != nil {
		t.Fatal(err)
	}
	for _, r := range api.reqs {
		if r.method == http.MethodGet {
			t.Errorf("a real run read %s", r.path)
		}
	}
	if len(api.reqs) != 1 || api.reqs[0].fields["upload_preset"] != "web" {
		t.Errorf("requests %+v", api.reqs)
	}
}

// Help says how to ask for eager transformations and when a delivery URL uses one.
func TestHelpNamesEager(t *testing.T) {
	if !strings.Contains(Long, "Eager (pre-generated) transformations: --param 'eager=<tx1>|<tx2>'; a delivery URL uses one\nonly when its transformation is exactly one of them.") {
		t.Errorf("Long %q", Long)
	}
}

// Help says what --wait returns, the resume route, the 24 hours, and that --wait never uses a
// named channel, whose readers compete, and shows an example.
func TestHelpNamesWait(t *testing.T) {
	for _, want := range []string{"--wait returns the finished result", "cld notifications receive --batch-id <id> --ack",
		"24 hours", "never a named channel", "compete"} {
		if !strings.Contains(strings.ReplaceAll(Long, "\n", " "), want) {
			t.Errorf("Long has no %q: %q", want, Long)
		}
	}
	if !slices.ContainsFunc(Examples(), func(e string) bool { return strings.Contains(e, "--wait") }) {
		t.Errorf("no --wait example: %q", Examples())
	}
}

// Preset naming was checked with image files only: for a raw file, or one auto may store as
// raw, the row is as without the preset, with the warning (a raw explicit ID gets the extension).
func TestDryRunPresetNamingImageOrVideoOnly(t *testing.T) {
	dir := t.TempDir()
	csv := write(t, dir, "b.csv", "a,b")
	for _, c := range []struct {
		settings string
		flags    []string
		id       string
	}{
		{`{"public_id":"pid"}`, []string{"--resource-type", "raw"}, "b.csv"},
		{`{"public_id":"pid"}`, nil, "b.csv"},
		{`{"folder":"pf"}`, []string{"--resource-type", "raw"}, "b.csv"},
		{`{"public_id_prefix":"pre"}`, nil, "b.csv"},
		{`{"asset_folder":"af","use_asset_folder_as_public_id_prefix":true}`, []string{"--resource-type", "raw"}, "b.csv"},
	} {
		rc, api, _, _ := setup(t, okReply(false))
		api.get = presetFake(200, `{"name":"p","settings":`+c.settings+`}`, "dynamic")
		rc.Options.DryRun = true
		res, err := parsed(t, append([]string{"--preset", "p"}, c.flags...)...).Run(rc, []string{csv})
		if err != nil || res.Records[0].ID() != c.id || get(res.Records[0], assets.FieldAssetFolder) != nil ||
			!strings.Contains(strings.Join(res.Warnings, "\n"), "do not reflect upload preset p") {
			t.Errorf("%s %v: %v %q %q", c.settings, c.flags, err, res.Records[0].ID(), res.Warnings)
		}
	}
	// A video is sure, like an image: computed.
	mp4 := write(t, dir, "clip.mp4", "v")
	rc, api, _, _ := setup(t, okReply(false))
	api.get = presetFake(200, `{"name":"p","settings":{"public_id_prefix":"pre"}}`, "dynamic")
	rc.Options.DryRun = true
	res, err := parsed(t, "--preset", "p").Run(rc, []string{mp4})
	if err != nil || res.Records[0].ID() != "pre/clip" || len(res.Warnings) != 0 {
		t.Errorf("video: %v %q %q", err, res.Records[0].ID(), res.Warnings)
	}
}

// Only a combination of preset naming settings and sent options that is a row of the probe
// table computes: every other one, out of all of them, shows the row a dry run without the
// preset shows, with the warning.
func TestDryRunPresetAllowListOnly(t *testing.T) {
	presetKeys := []struct{ key, json string }{
		{"folder", `"folder":"pf"`}, {"public_id_prefix", `"public_id_prefix":"pre"`},
		{"asset_folder", `"asset_folder":"af"`}, {"use_asset_folder_as_public_id_prefix", `"use_asset_folder_as_public_id_prefix":true`},
		{"public_id", `"public_id":"pid"`}, {"filename_override", `"filename_override":"zzz"`},
	}
	sentOpts := []struct {
		key   string
		flags []string
	}{
		{"asset_folder", []string{"--param", "asset_folder=zz"}}, {"folder", []string{"--folder", "uf"}},
		{"public_id", []string{"--public-id", "x"}},
	}
	dir := t.TempDir()
	f := write(t, dir, "shoe.png", "S")
	computed := 0
	for pm := 1; pm < 1<<len(presetKeys); pm++ {
		var keys, parts []string
		for i, k := range presetKeys {
			if pm&(1<<i) != 0 {
				keys, parts = append(keys, k.key), append(parts, k.json)
			}
		}
		for sm := 0; sm < 1<<len(sentOpts); sm++ {
			var sentKeys, flags []string
			for i, o := range sentOpts {
				if sm&(1<<i) != 0 {
					sentKeys, flags = append(sentKeys, o.key), append(flags, o.flags...)
				}
			}
			allowed := namingAllowed(keys, sentKeys)
			rc, api, _, _ := setup(t, okReply(false))
			api.get = presetFake(200, `{"name":"p","settings":{`+strings.Join(parts, ",")+`}}`, "dynamic")
			rc.Options.DryRun = true
			res, err := parsed(t, append([]string{"--preset", "p"}, flags...)...).Run(rc, []string{f})
			rc0, _, _, _ := setup(t, okReply(false))
			rc0.Options.DryRun = true
			base, err0 := parsed(t, flags...).Run(rc0, []string{f})
			if err != nil || err0 != nil {
				t.Fatalf("%v %v: %v %v", keys, sentKeys, err, err0)
			}
			warned := strings.Contains(strings.Join(res.Warnings, "\n"), "do not reflect upload preset p")
			if allowed {
				computed++
				if warned {
					t.Errorf("%v sent %v: allowed but warned %q", keys, sentKeys, res.Warnings)
				}
				continue
			}
			if !warned || res.Records[0].ID() != base.Records[0].ID() || get(res.Records[0], assets.FieldAssetFolder) != nil {
				t.Errorf("%v sent %v: not allowed, got %q af %v warnings %q; want %q, no asset_folder and the warning",
					keys, sentKeys, res.Records[0].ID(), get(res.Records[0], assets.FieldAssetFolder), res.Warnings, base.Records[0].ID())
			}
		}
	}
	if computed != 15 {
		t.Errorf("%d combinations computed, want the 15 rows of the probe table", computed)
	}
}

// The filename_override row holds only for an image, without an extension in the value and
// without --public-id.
func TestDryRunPresetFilenameOverrideGuard(t *testing.T) {
	dir := t.TempDir()
	png, csv := write(t, dir, "shoe.png", "S"), write(t, dir, "b.csv", "c")
	for _, c := range []struct {
		settings, file string
		flags          []string
		want           string
	}{
		{`{"filename_override":"zzz"}`, png, nil, "zzz"},
		{`{"filename_override":"zzz.png"}`, png, nil, "shoe"},
		{`{"filename_override":"zzz"}`, png, []string{"--public-id", "x"}, "x"},
		{`{"filename_override":"zzz"}`, csv, []string{"--resource-type", "raw"}, "b.csv"},
	} {
		rc, api, _, _ := setup(t, okReply(false))
		api.get = presetFake(200, `{"name":"p","settings":`+c.settings+`}`, "dynamic")
		rc.Options.DryRun = true
		res, err := parsed(t, append([]string{"--preset", "p"}, c.flags...)...).Run(rc, []string{c.file})
		warned := strings.Contains(strings.Join(res.Warnings, "\n"), "do not reflect upload preset p")
		if err != nil || res.Records[0].ID() != c.want || warned != (c.want != "zzz") {
			t.Errorf("%s %v: %v %q %q", c.settings, c.flags, err, res.Records[0].ID(), res.Warnings)
		}
	}
}

// A folder upload where the preset sets one row's value and the command line replaces it in
// another: the tip says some rows show it, and does not call it replaced.
func TestDryRunPresetTipSomeRows(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "top.png", "T")
	write(t, dir, "sub/a.png", "A")
	rc, api, _, _ := setup(t, okReply(false))
	api.get = presetFake(200, `{"name":"p","settings":{"folder":"pf"}}`, "dynamic")
	rc.Options.DryRun = true
	res, err := parsed(t, "--preset", "p").Run(rc, []string{dir})
	res = shownTips(res)
	if err != nil || len(res.Records) != 2 {
		t.Fatalf("%v %+v", err, res)
	}
	if res.Records[0].ID() != "sub/a" || res.Records[1].ID() != "pf/top" {
		t.Errorf("ids %q %q", res.Records[0].ID(), res.Records[1].ID())
	}
	tip := res.Tips[0]
	if !strings.Contains(tip, "some rows show its folder") || strings.Contains(tip, "none of its settings") ||
		strings.Contains(tip, "replaces its folder") {
		t.Errorf("tip %q", tip)
	}
}

// A preset public_id or filename_override names every file the same: a warning says a real
// run stores one and reports the rest as existing.
func TestDryRunPresetSameIDForEveryFile(t *testing.T) {
	dir := t.TempDir()
	a, b := write(t, dir, "a.png", "A"), write(t, dir, "b.png", "B")
	for _, settings := range []string{`{"public_id":"pid"}`, `{"filename_override":"zzz"}`} {
		rc, api, _, _ := setup(t, okReply(false))
		api.get = presetFake(200, `{"name":"p","settings":`+settings+`}`, "dynamic")
		rc.Options.DryRun = true
		res, err := parsed(t, "--preset", "p").Run(rc, []string{a, b})
		if err != nil || !strings.Contains(strings.Join(res.Warnings, "\n"), "every file would get the same public ID") {
			t.Errorf("%s: %v %q", settings, err, res.Warnings)
		}
	}
	// One file: nothing to say.
	rc, api, _, _ := setup(t, okReply(false))
	api.get = presetFake(200, `{"name":"p","settings":{"public_id":"pid"}}`, "dynamic")
	rc.Options.DryRun = true
	res, _ := parsed(t, "--preset", "p").Run(rc, []string{a})
	if strings.Contains(strings.Join(res.Warnings, "\n"), "same public ID") {
		t.Errorf("one file: %q", res.Warnings)
	}
}

// A data: source among files: its row is named in the warning, which does not read as if no
// row reflects the preset.
func TestDryRunPresetDataSourceAmongFiles(t *testing.T) {
	dir := t.TempDir()
	a := write(t, dir, "a.png", "A")
	rc, api, _, _ := setup(t, okReply(false))
	api.get = presetFake(200, `{"name":"p","settings":{"public_id_prefix":"pre"}}`, "dynamic")
	rc.Options.DryRun = true
	res, err := parsed(t, "--preset", "p").Run(rc, []string{a, "data:image/png;base64,QQ=="})
	if err != nil || res.Records[0].ID() != "pre/a" {
		t.Fatalf("%v %v", err, res.Records)
	}
	w := strings.Join(res.Warnings, "\n")
	if !strings.Contains(w, "The public ID and asset folder of a data: source do not reflect upload preset p") ||
		strings.Contains(w, "The public IDs and asset folders shown do not reflect") {
		t.Errorf("warnings %q", res.Warnings)
	}
}

// The tip says the rows show the preset's settings only where the output shows those fields:
// the default columns do not include asset_folder, type or access_control, so the wording for
// an output without them names them and says how to see them. A setting that only changes the
// public ID (a default column) needs no such wording.
func TestDryRunPresetTipForTheColumnsShown(t *testing.T) {
	dir := t.TempDir()
	f := write(t, dir, "shoe.png", "S")
	rc, api, _, _ := setup(t, okReply(false))
	api.get = presetFake(200, presetBody, "dynamic")
	rc.Options.DryRun = true
	res, err := parsed(t, "--preset", "web").Run(rc, []string{f})
	if err != nil || len(res.FieldTips) != 1 || len(res.Tips) != 0 {
		t.Fatalf("%v: tips %q field tips %+v", err, res.Tips, res.FieldTips)
	}
	ft := res.FieldTips[0]
	if !slices.Equal(ft.Fields, []string{"asset_folder", "type", "access_control"}) {
		t.Errorf("fields %q", ft.Fields)
	}
	rest := " The values cld sends for overwrite, unique_filename and use_filename replace the preset's (checked against the service)."
	if !strings.HasPrefix(ft.Shown, "Read upload preset web: these rows show its asset_folder, type and access_control."+rest) ||
		ft.Lead != "Read upload preset web: it sets asset_folder, type and access_control on these rows;" ||
		!strings.HasPrefix(ft.Rest, rest) || !slices.Equal(ft.Keep, []string{"public_id"}) {
		t.Errorf("field tip %+v", ft)
	}

	_, run := presetSetup(t, 200, `{"name":"p","settings":{"public_id_prefix":"pre"}}`)
	res, err = run("--preset", "p")
	if err != nil || len(res.Tips) != 1 || !strings.Contains(res.Tips[0], "these rows show its public_id_prefix.") {
		t.Fatalf("%v: tips %q", err, res.Tips)
	}
	rc2, api2, _, _ := setup(t, okReply(false))
	api2.get = presetFake(200, `{"name":"p","settings":{"public_id_prefix":"pre"}}`, "dynamic")
	rc2.Options.DryRun = true
	res, _ = parsed(t, "--preset", "p").Run(rc2, []string{f})
	if len(res.FieldTips) != 1 || !slices.Equal(res.FieldTips[0].Fields, []string{"public_id"}) {
		t.Errorf("field tips %+v", res.FieldTips)
	}
}
