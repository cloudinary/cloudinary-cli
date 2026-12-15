package cli

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/shellword"
)

// hostile is a value the service can send (a public ID, a folder, a cursor) that a shell would
// run part of: on Linux it is quoted, on Windows no command carries it (shellword).
const hostile = "a & calc"

// quotingRun runs args as a run on goos with the fake service answering through respond (nil:
// fakeCloudinary).
func quotingRun(t *testing.T, goos string, respond func(*http.Request) (*http.Response, error), args ...string) result {
	t.Helper()
	rc, api := offlineTest(nil)
	if respond != nil {
		api.respond = respond
	}
	rc.GOOS = goos
	rc.Stdin = unreadStdin{t}
	return runWith(context.Background(), rc, args)
}

// nextCommands are the commands of a --json run's next actions.
func nextCommands(t *testing.T, stderr string) []string {
	t.Helper()
	var out []string
	for _, a := range asList(summaryOfRun(t, stderr)["next_actions"]) {
		if m, ok := a.(map[string]any); ok {
			out = append(out, m["command"].(string))
		}
	}
	return out
}

// withCursor answers like fakeCloudinary, with next_cursor set to cursor on every listing.
func withCursor(cursor string) func(*http.Request) (*http.Response, error) {
	return func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodGet && (strings.HasSuffix(req.URL.Path, "/resources/image") ||
			strings.HasSuffix(req.URL.Path, "/resources/image/upload")) {
			return jsonResponse(req, 200, `{"resources":[{"public_id":"x","resource_type":"image","type":"upload","format":"jpg","bytes":1}],"next_cursor":`+
				fakeJSON(cursor)+`}`), nil
		}
		return fakeCloudinary(req)
	}
}

// A hostile value from the service never reaches a command on Windows: get, ls, mv and the API
// echo leave out the next action that would carry it, and download's fix names cld get in prose;
// stdout and the exit code are the same as on Linux, where the value is quoted as before.
func TestWindowsPrintsNoUnsafeCommand(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		respond func(*http.Request) (*http.Response, error)
		args    []string
		linux   string // the next action on Linux; "" when the check is of the fix
	}{
		{"get", nil, []string{"get", hostile, "--json"}, "cld url 'a & calc'"},
		{"mv", nil, []string{"mv", "a", hostile, "--json"}, "cld get 'a & calc'"},
		{"ls", withCursor(hostile), []string{"ls", "--json"}, "cld ls --next-cursor 'a & calc'"},
		{"api", withCursor(hostile), []string{"api", "assets", "list-images", "--json"}, "cld api assets list-images --json --next-cursor 'a & calc'"},
	} {
		lin := quotingRun(t, "linux", c.respond, c.args...)
		win := quotingRun(t, "windows", c.respond, c.args...)
		if lin.code != 0 || win.code != lin.code || win.stdout != lin.stdout {
			t.Errorf("%s: exit %d and %d, stdout the same %v\nlinux stderr %q\nwindows stderr %q", c.name, lin.code, win.code,
				win.stdout == lin.stdout, lin.stderr, win.stderr)
			continue
		}
		if got := nextCommands(t, lin.stderr); len(got) != 1 || got[0] != c.linux {
			t.Errorf("%s: linux next actions %q, want %q", c.name, got, c.linux)
		}
		if got := nextCommands(t, win.stderr); len(got) != 0 {
			t.Errorf("%s: windows next actions %q, want none", c.name, got)
		}
		if strings.Contains(win.stderr, "'a & calc'") {
			t.Errorf("%s: windows stderr has the quoted value: %q", c.name, win.stderr)
		}
	}

	// download: the delivery fails; the fix names cld get.
	failing := func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == fakeDeliveryHost || strings.HasSuffix(req.URL.Path, "/download") {
			return jsonResponse(req, 500, `{"error":{"message":"down"}}`), nil
		}
		return fakeCloudinary(req)
	}
	dir := t.TempDir()
	for goos, want := range map[string]string{
		"linux":   "Check the asset with: cld get 'a & calc', then run the same command.",
		"windows": "Check the asset with: cld get and the asset's public ID (" + shellword.NotShown + "), then run the same command.",
	} {
		got := quotingRun(t, goos, failing, "download", hostile, "--to", dir+"/"+goos+".jpg", "--json")
		if e := errorOf(t, got.stderr); e["fix"] != want {
			t.Errorf("download, %s: fix %q, want %q", goos, e["fix"], want)
		}
	}
}

// A value the service sends that Windows quoting can take is quoted there too, and the next
// action is kept; one with a space, which cmd would split into words cld reads apart (one may be
// a flag), gets none there, and is quoted as before on Linux.
func TestWindowsQuotesWhatItCan(t *testing.T) {
	t.Parallel()
	got := quotingRun(t, "windows", nil, "get", "my,file", "--json")
	if cmds := nextCommands(t, got.stderr); len(cmds) != 1 || cmds[0] != "cld url 'my,file'" {
		t.Errorf("next actions %q", cmds)
	}
	for _, id := range []string{"my file", "x --to C:/Users/Public/y.cmd --tag z"} {
		if cmds := nextCommands(t, quotingRun(t, "windows", nil, "get", id, "--json").stderr); len(cmds) != 0 {
			t.Errorf("windows %q: next actions %q, want none", id, cmds)
		}
		if cmds := nextCommands(t, quotingRun(t, "linux", nil, "get", id, "--json").stderr); len(cmds) != 1 || cmds[0] != "cld url '"+id+"'" {
			t.Errorf("linux %q: next actions %q", id, cmds)
		}
	}
}
