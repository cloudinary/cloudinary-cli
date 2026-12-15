package cli

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A tip that says the rows show some fields is worded for what this run's stdout shows
// (output.FieldTip): cld upload --dry-run --preset names the preset's settings; its default
// columns do not include asset_folder, type or access_control, so there the tip says how to
// see them, and with --json or --fields that include them it keeps the short wording.
func TestPresetTipWordedForTheColumnsShown(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, "beach.jpg")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	respond := func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.Path, "/upload_presets/") {
			return jsonResponse(req, 200, `{"name":"demo-web","settings":{"asset_folder":"web","type":"authenticated",`+
				`"access_control":[{"access_type":"anonymous"}]}}`), nil
		}
		return jsonResponse(req, 200, `{"settings":{"folder_mode":"dynamic"}}`), nil
	}
	const (
		lead    = "Read upload preset demo-web: it sets asset_folder, type and access_control on these rows; "
		shown   = "Read upload preset demo-web: these rows show its asset_folder, type and access_control."
		all     = "public_id,asset_folder,type,access_control"
		hidden  = lead + "this output leaves out asset_folder, type and access_control: add --fields " + all + " or use --json to see them."
		some    = lead + "this output leaves out type and access_control: use --fields " + all + " or --json to see them."
		ids     = lead + "this output leaves out asset_folder, type and access_control: run with --json, or with --fields " + all + " instead of -q, to see them."
		jsonFew = lead + "this output leaves out asset_folder, type and access_control: add them to --fields (--fields " + all + ") to see them."
		unknown = lead + "the command's full output (--json) shows them."
	)
	for _, c := range []struct {
		args []string
		want string
	}{
		{nil, hidden},
		{[]string{"--fields", "public_id,asset_folder"}, some},
		{[]string{"-q"}, ids},
		{[]string{"--json", "--fields", "public_id"}, jsonFew},
		{[]string{"--json"}, shown},
		{[]string{"--ndjson"}, shown},
		{[]string{"--fields", all}, shown},
		{[]string{"--fields", "all"}, shown},
		{[]string{"--jq", "."}, unknown},
	} {
		args := append([]string{"upload", file, "--dry-run", "--preset", "demo-web"}, c.args...)
		got, _ := apiRun(map[string]string{"CLOUDINARY_URL": testCloudURL}, respond, args...)
		if got.code != 0 || !strings.Contains(got.stderr, c.want) {
			t.Errorf("%q: exit %d, stderr %q", c.args, got.code, got.stderr)
		}
	}
}
