package cli

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// answeringAs answers every request with status, content type and body.
func answeringAs(status int, contentType, body string) func(*http.Request) (*http.Response, error) {
	return func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {contentType}},
			Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	}
}

// notJSONFix is the fix for a 2xx answer that is not JSON.
const notJSONFix = "Check for a proxy or sign-in page between you and the API, then run the same command."

// TestSuccessThatIsNotJSON: a 2xx answer that is not JSON (a proxy's sign-in page, a cut-off
// body) is API with empty stdout for cld api, cld admin and cld whoami; an empty 200 is still
// success for api and admin; valid JSON is unchanged.
func TestSuccessThatIsNotJSON(t *testing.T) {
	t.Parallel()
	commands := map[string][]string{
		"api":    {"api", "assets", "list-images", "--json"},
		"admin":  {"admin", "resources", "--json"},
		"whoami": {"whoami", "--json"},
	}
	bad := map[string]func(*http.Request) (*http.Response, error){
		"html":      answeringAs(200, "text/html", "<html>proxy login</html>"),
		"truncated": answeringAs(200, "application/json", `{"resources":[{"public_id":"a"`),
	}
	for name, args := range commands {
		for kind, respond := range bad {
			rc, api := offlineTest(nil)
			api.respond = respond
			got := runWith(context.Background(), rc, args)
			s := wantError(t, name+" "+kind, got, clierr.API)
			if s.Error.Fix != notJSONFix {
				t.Errorf("%s %s: fix %q", name, kind, s.Error.Fix)
			}
			if name != "whoami" && !strings.Contains(s.Error.Message, "HTTP 200 with something that is not JSON") {
				t.Errorf("%s %s: message %q", name, kind, s.Error.Message)
			}
			if strings.Contains(got.stderr, "proxy login") {
				t.Errorf("%s %s: the page reached stderr: %q", name, kind, got.stderr)
			}
		}
	}

	// An empty 200 is success for api and admin; for whoami it is not a ping answer.
	for _, name := range []string{"api", "admin"} {
		rc, api := offlineTest(nil)
		api.respond = answeringAs(200, "application/json", "")
		got := runWith(context.Background(), rc, commands[name])
		if got.code != 0 || got.stdout != "" {
			t.Errorf("%s empty 200: exit %d, stdout %q, stderr %q", name, got.code, got.stdout, got.stderr)
		}
	}
	rc, api := offlineTest(nil)
	api.respond = answeringAs(200, "application/json", "")
	wantError(t, "whoami empty 200", runWith(context.Background(), rc, commands["whoami"]), clierr.API)

	// JSON that is not {"status":"ok"} does not pass the whoami check.
	for _, body := range []string{`{"status":"down"}`, `[]`, `"ok"`, `{}`} {
		rc, api := offlineTest(nil)
		api.respond = answeringAs(200, "application/json", body)
		wantError(t, "whoami "+body, runWith(context.Background(), rc, commands["whoami"]), clierr.API)
	}

	// Valid JSON is still success, byte for byte.
	for _, name := range []string{"api", "admin"} {
		rc, api := offlineTest(nil)
		api.respond = answeringAs(200, "application/json", `{"resources":[]}`)
		got := runWith(context.Background(), rc, commands[name])
		if got.code != 0 || got.stdout != "{\"resources\":[]}\n" {
			t.Errorf("%s valid JSON: exit %d, stdout %q, stderr %q", name, got.code, got.stdout, got.stderr)
		}
	}
	rc, _ = offlineTest(nil)
	if got := runWith(context.Background(), rc, commands["whoami"]); got.code != 0 || !strings.Contains(got.stdout, `"status":"ok"`) {
		t.Errorf("whoami ok: exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
}
