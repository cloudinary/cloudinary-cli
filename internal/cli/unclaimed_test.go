package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
)

// TestUnclaimedWarningWhereURLsAreHandedOut: with a claim_url in the credentials, the commands
// whose output carries a delivery URL warn once (url and upload, plus get and upload_dir); ls, search, download and sync, run again and again, do not.
func TestUnclaimedWarningWhereURLsAreHandedOut(t *testing.T) {
	t.Parallel()
	const claim = "https://example.test/claim"
	warning := assets.UnclaimedText("linux", config.Credentials{ClaimURL: claim}, time.Now())
	env := map[string]string{"CLOUDINARY_URL": testCloudURL + "?claim_url=" + claim}
	dir := t.TempDir()
	img := filepath.Join(dir, "up.jpg")
	_ = os.WriteFile(img, []byte("jpg"), 0o600)
	updir := filepath.Join(dir, "updir")
	_ = os.Mkdir(updir, 0o700)
	_ = os.WriteFile(filepath.Join(updir, "x.jpg"), []byte("jpg"), 0o600)
	for _, c := range []struct {
		args []string
		want int
	}{
		{[]string{"url", "sample"}, 1},
		{[]string{"upload", img, "--json"}, 1},
		{[]string{"upload_dir", updir, "--json"}, 1},
		{[]string{"get", "sample", "--json"}, 1},
		{[]string{"ls", "--json"}, 0},
		{[]string{"ls", "-q"}, 0},
		{[]string{"ls", "--ndjson"}, 0},
		{[]string{"search", "tags=x", "--json"}, 0},
		{[]string{"search", "tags=x", "-q"}, 0},
		{[]string{"download", "sample", "--to", filepath.Join(dir, "a.jpg"), "--json"}, 0},
		{[]string{"download", "sample", "--to", filepath.Join(dir, "b.jpg"), "--dry-run", "--json"}, 0},
	} {
		got := runOffline(env, c.args)
		if got.code != 0 {
			t.Errorf("%q: exit %d, stderr %q", c.args, got.code, got.stderr)
			continue
		}
		if n := strings.Count(got.stderr, warning); n != c.want {
			t.Errorf("%q: the warning is on stderr %d times, want %d: %q", c.args, n, c.want, got.stderr)
		}
		if strings.Contains(got.stdout, "unclaimed") {
			t.Errorf("%q: the warning reached stdout: %q", c.args, got.stdout)
		}
	}
	// Without a claim URL there is no warning.
	if got := runOffline(nil, []string{"get", "sample", "--json"}); strings.Contains(got.stderr, "unclaimed") {
		t.Errorf("no claim URL: %q", got.stderr)
	}
}
