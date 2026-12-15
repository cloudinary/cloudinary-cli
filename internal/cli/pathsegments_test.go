package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// A value that becomes part of an API address (a free-text --type, --tag, a public ID, a
// transformation, the cloud name) with an empty, "." or ".." part is USAGE before anything is
// sent, in a dry run too, in every task and bulk command, as in the old-grammar commands. A new
// delivery type name still passes.
func TestPathSegmentsRefused(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty")
	if err := os.Mkdir(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	urls := filepath.Join(dir, "urls.txt")
	if err := os.WriteFile(urls, []byte("https://example.com/a.jpg\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cloudEnv := map[string]string{"CLOUDINARY_URL": "cloudinary://key:" + testSecret + "@demo"}
	badCloud := map[string]string{"CLOUDINARY_URL": "cloudinary://key:" + testSecret + "@.."}
	values := []string{"..", ".", "a/../b", "%2e%2e"}
	type line struct {
		env  map[string]string
		args []string
	}
	var lines []line
	for _, v := range values {
		for _, args := range [][]string{
			{"ls", "--type", v},
			{"ls", "--tag", v},
			{"get", "x", "--type", v},
			{"get", v},
			{"download", "x", "--type", v, "--dry-run"},
			{"download", v, "--dry-run"},
			{"rm", "x", "--type", v, "--dry-run"},
			{"rm", "x", "--type", v, "--yes"},
			{"mv", "x", "--folder", "f", "--type", v, "--dry-run"},
			{"regen_derived", v, "--dry-run", "-F"},
		} {
			lines = append(lines, line{cloudEnv, args})
		}
	}
	// An empty --type is the default type (upload), not an empty part of the address; an empty
	// segment is refused where one would be placed (TestPathRefusesDotSegments in assets).
	// The cloud name from the configuration, in every command that puts it in an address.
	for _, args := range [][]string{
		{"ls"}, {"get", "x"}, {"rm", "x", "--dry-run"}, {"tag", "add", "t", "x"}, {"mv", "a", "b"},
		{"download", "x", "--dry-run"}, {"search", "tags=x"}, {"search_folders", "name=x"},
		{"sync", empty, "f", "--push", "--dry-run", "-F"}, {"clone", "target", "tags=x", "--dry-run", "-F"},
		{"regen_derived", "t", "--dry-run", "-F"}, {"migrate", "map1", urls, "--dry-run"}, {"whoami"},
	} {
		lines = append(lines, line{badCloud, args})
	}
	for _, l := range lines {
		got, api := compatRun(t, l.env, noRequest(t), append(l.args, "--json")...)
		e := errorOf(t, got.stderr)
		fix, _ := e["fix"].(string)
		if got.code != 2 || e["code"] != "USAGE" || len(api.requests()) != 0 {
			t.Errorf("%q: exit %d, %v, %d requests; want USAGE, nothing sent", l.args, got.code, e, len(api.requests()))
			continue
		}
		// The cloud and the clone target's checks may come first with their own wording.
		if !strings.Contains(fix, "Remove the . or .. part") && !strings.Contains(fix, "transformation") && l.args[0] != "clone" {
			t.Errorf("%q: fix %q", l.args, fix)
		}
	}
	// A delivery type that is new to cld still goes through.
	for _, args := range [][]string{
		{"ls", "--type", "my_new_type"},
		{"get", "x", "--type", "my_new_type"},
		{"rm", "x", "--type", "my_new_type", "--yes"},
	} {
		got, api := compatRun(t, cloudEnv, answering(200, `{"resources":[],"public_id":"x","deleted":{"x":"deleted"}}`), append(args, "--json")...)
		reqs := api.requests()
		if got.code != 0 || len(reqs) != 1 || !strings.Contains(reqs[0].URL.Path, "/my_new_type") {
			t.Errorf("%q: exit %d, %d requests, %s", args, got.code, len(reqs), got.stderr)
		}
	}
	if transport.DotSegmentFix == "" {
		t.Fatal("no fix")
	}
}

// The upload options that go into an address (-o resource_type) are checked once, at the start
// of sync and upload_dir, before any request, question, delete or upload, in a dry run too; and
// cld upload refuses a cloud name with a dot part as one USAGE error, not an item.
func TestPathSegmentsCheckedFirst(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	if err := os.Mkdir(src, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(src, "a.txt")
	if err := os.WriteFile(file, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"CLOUDINARY_URL": "cloudinary://key:" + testSecret + "@demo"}
	for _, l := range []struct {
		env  map[string]string
		args []string
		name string
	}{
		{env, []string{"sync", src, "remote", "--push", "-F", "-o", "resource_type", ".."}, "-o resource_type"},
		{env, []string{"sync", src, "remote", "--push", "-F", "-O", "resource_type", `".."`, "--dry-run"}, "-o resource_type"},
		{env, []string{"upload_dir", src, "-o", "resource_type", ".."}, "-o resource_type"},
		{env, []string{"upload_dir", src, "-o", "resource_type", "%2e%2e", "--dry-run"}, "-o resource_type"},
		{map[string]string{"CLOUDINARY_URL": "cloudinary://key:" + testSecret + "@.."}, []string{"upload", file}, "cloud name"},
		{env, []string{"ls", "--type", ".."}, "--type"},
		{env, []string{"ls", "--tag", "%2E"}, "--tag"},
		{env, []string{"get", "a/%2E/b"}, "public ID"},
		{env, []string{"get", "x", "--type", "a/../b"}, "--type"},
	} {
		got, api := compatRun(t, l.env, noRequest(t), append(l.args, "--json")...)
		e := errorOf(t, got.stderr)
		msg, _ := e["message"].(string)
		if got.code != 2 || e["code"] != "USAGE" || len(api.requests()) != 0 || !strings.Contains(msg, l.name) {
			t.Errorf("%q: exit %d, %v, %d requests; want one USAGE naming %s, nothing sent", l.args, got.code, e, len(api.requests()), l.name)
		}
		if strings.Contains(l.args[len(l.args)-1], "%") && !strings.Contains(msg, "decodes to") {
			t.Errorf("%q: message %q does not say the part decodes to a dot", l.args, msg)
		}
	}
}
