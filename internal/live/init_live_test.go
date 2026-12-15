package live

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/cli"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// The live pass of cld init: it creates a real claimable cloud, so it
// runs only with CLD_LIVE=1 and CLD_LIVE_INIT=1 (about 10 clouds a day can be created from one
// address). It needs no credentials. The cloud is left to expire unclaimed.
//
//	CLD_LIVE=1 CLD_LIVE_INIT=1 go test ./internal/live/ -run TestLiveInit -count=1 -v

// initEnvKeys are the only variables the runs see: a temporary home and the proxy settings.
var initEnvKeys = []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "NO_PROXY", "no_proxy"}

func TestLiveInit(t *testing.T) {
	if os.Getenv("CLD_LIVE") != "1" || os.Getenv("CLD_LIVE_INIT") != "1" {
		t.Skip("set CLD_LIVE=1 and CLD_LIVE_INIT=1 to create a real claimable cloud") // opt-in
	}
	home := t.TempDir()
	env := map[string]string{"CLOUDINARY_HOME": home, "CLD_AGENT_REFERRAL": "source=cld-live-test"}
	for _, k := range initEnvKeys {
		if v, ok := os.LookupEnv(k); ok {
			env[k] = v
		}
	}
	run := func(args ...string) (stdout, stderr string, code int) {
		var out, errOut bytes.Buffer
		rc := &runctx.Context{
			Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errOut, HomeDir: home,
			LookupEnv: func(k string) (string, bool) { v, ok := env[k]; return v, ok },
		}
		code = cli.Execute(context.Background(), rc, args)
		return out.String(), errOut.String(), code
	}
	// secret is read from the saved configuration, to check no stream carries it; never logged.
	secret := ""
	scrub := func(s string) string {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "****")
		}
		return s
	}
	check := func(what, stdout, stderr string, code int) {
		t.Helper()
		if code != 0 {
			t.Fatalf("%s: exit %d\n%s\n%s", what, code, scrub(stdout), scrub(stderr))
		}
		if secret != "" && (strings.Contains(stdout, secret) || strings.Contains(stderr, secret)) {
			t.Errorf("%s: the API secret reached a stream", what)
		}
	}

	stdout, stderr, code := run("init", "--json", "--goal", "cld live test of cld init")
	var created map[string]any
	if code == 0 {
		_ = json.Unmarshal([]byte(stdout), &created)
	}
	data, _ := os.ReadFile(filepath.Join(home, "config.json"))
	if cloud, _ := created["cloud_name"].(string); cloud != "" {
		var saved map[string]any
		_ = json.Unmarshal(data, &saved)
		if addr, _ := saved[cloud].(string); addr != "" {
			_, rest, _ := strings.Cut(addr, ":")
			rest = strings.TrimPrefix(rest, "//")
			_, after, _ := strings.Cut(rest, ":")
			secret, _, _ = strings.Cut(after, "@")
		}
	}
	check("init", stdout, stderr, code)
	cloud, _ := created["cloud_name"].(string)
	claim, _ := created["claim_url"].(string)
	expires, _ := created["expires_at"].(string)
	if created["action"] != "created" || cloud == "" || claim == "" || expires == "" || secret == "" {
		t.Fatalf("init: %s", scrub(stdout))
	}
	t.Logf("created %s, expires %s; left to expire", cloud, expires)

	stdout, stderr, code = run("whoami", "--json")
	check("whoami", stdout, stderr, code)
	var who map[string]any
	_ = json.Unmarshal([]byte(stdout), &who)
	if who["status"] != "ok" || who["claimed"] != "unknown" || who["expires_at"] != expires {
		t.Errorf("whoami: %s", scrub(stdout))
	}

	img := filepath.Join(t.TempDir(), "tiny.png")
	m := image.NewRGBA(image.Rect(0, 0, 2, 2))
	m.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	_ = png.Encode(&buf, m)
	_ = os.WriteFile(img, buf.Bytes(), 0o600)
	warning := "This cloud was created unclaimed, and cld cannot tell whether it has been claimed since. If it has not, media is delivered only to "
	stdout, stderr, code = run("upload", img, "--public-id", "cld-live-init", "--json")
	check("upload", stdout, stderr, code)
	if !strings.Contains(stderr, warning) || !strings.Contains(stderr, claim) {
		t.Errorf("upload: no unclaimed warning: %s", scrub(stderr))
	}
	stdout, stderr, code = run("url", "cld-live-init")
	check("url", stdout, stderr, code)
	if !strings.HasPrefix(stdout, "https://res.cloudinary.com/"+cloud+"/") || !strings.Contains(stderr, warning) {
		t.Errorf("url: %s %s", scrub(stdout), scrub(stderr))
	}
	// A second init creates nothing.
	stdout, stderr, code = run("init", "--json", "--no-check")
	check("init again", stdout, stderr, code)
	if !strings.Contains(stdout, `"action":"existing"`) {
		t.Errorf("init again: %s", scrub(stdout))
	}
}
