package cli

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// An upload whose public ID has a path, on a cloud in dynamic folder mode, with no asset_folder
// sent: the answer shows an empty asset_folder, so the asset is in no folder. One tip says so,
// in both grammars; the request is unchanged. Never in fixed folder mode (the answer has no
// asset_folder) or when asset_folder was sent.
func TestNoAssetFolderTip(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, "logo.png")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	dynamic := func(af string) func(*http.Request) (*http.Response, error) {
		return func(req *http.Request) (*http.Response, error) {
			if strings.HasSuffix(req.URL.Path, "/config") {
				return jsonResponse(req, 200, `{"settings":{"folder_mode":"dynamic"}}`), nil
			}
			return jsonResponse(req, 200, `{"asset_id":"a1","public_id":"demo/logo","resource_type":"image","type":"upload",`+
				`"format":"png","bytes":1,"asset_folder":"`+af+`","display_name":"logo"}`), nil
		}
	}
	fixed := func(req *http.Request) (*http.Response, error) {
		return jsonResponse(req, 200, `{"asset_id":"a1","public_id":"demo/logo","resource_type":"image","type":"upload","format":"png","bytes":1}`), nil
	}
	const old = "The asset demo/logo is in no asset folder: in dynamic folder mode the path in a public ID is not a folder, " +
		"so the folder demo does not list it. To put it in one, add asset_folder=demo to this command, or upload with cld upload "
	const fresh = "The asset demo/logo is in no asset folder: in dynamic folder mode the path in a public ID is not a folder, " +
		"so the folder demo does not list it. To put an upload in one, add --param asset_folder=demo (it keeps the public ID)."
	for _, c := range []struct {
		name    string
		args    []string
		respond func(*http.Request) (*http.Response, error)
		want    string
	}{
		{"old grammar", []string{"uploader", "upload", file, "public_id=demo/logo", "tags=brand,demo"}, dynamic(""), old},
		{"old grammar, asset_folder sent", []string{"uploader", "upload", file, "public_id=demo/logo", "asset_folder=x"}, dynamic(""), ""},
		{"old grammar, in a folder", []string{"uploader", "upload", file, "public_id=demo/logo"}, dynamic("demo"), ""},
		{"old grammar, fixed folder mode", []string{"uploader", "upload", file, "public_id=demo/logo"}, fixed, ""},
		{"old grammar, no path", []string{"uploader", "upload", file, "public_id=logo"}, func(req *http.Request) (*http.Response, error) {
			return jsonResponse(req, 200, `{"public_id":"logo","asset_folder":"","display_name":"logo"}`), nil
		}, ""},
		{"new grammar", []string{"upload", file, "--public-id", "demo/logo"}, dynamic(""), fresh},
		{"new grammar, asset_folder sent", []string{"upload", file, "--public-id", "demo/logo", "--param", "asset_folder=x"}, dynamic(""), ""},
		{"new grammar, fixed folder mode", []string{"upload", file, "--public-id", "demo/logo"}, func(req *http.Request) (*http.Response, error) {
			if strings.HasSuffix(req.URL.Path, "/config") {
				return jsonResponse(req, 200, `{"settings":{"folder_mode":"fixed"}}`), nil
			}
			return fixed(req)
		}, ""},
	} {
		got, api := compatRun(t, nil, c.respond, append([]string{"--json"}, c.args...)...)
		if got.code != 0 {
			t.Errorf("%s: exit %d, stderr %q", c.name, got.code, got.stderr)
			continue
		}
		tips := strings.Join(tipsOf(t, got.stderr), "\n")
		if c.want == "" && strings.Contains(tips, "no asset folder") || c.want != "" && !strings.Contains(tips, c.want) {
			t.Errorf("%s: tips %q", c.name, tips)
		}
		// The old grammar's request is the old CLI's: no asset_folder added.
		for _, r := range api.requests() {
			if p, _ := fakeParams(r); c.args[0] == "uploader" && !hasArgPrefix(c.args, "asset_folder=") && p["asset_folder"] != nil {
				t.Errorf("%s: asset_folder sent: %v", c.name, p)
			}
		}
	}
}

// hasArgPrefix reports whether an argument starts with prefix.
func hasArgPrefix(args []string, prefix string) bool {
	for _, a := range args {
		if strings.HasPrefix(a, prefix) {
			return true
		}
	}
	return false
}
