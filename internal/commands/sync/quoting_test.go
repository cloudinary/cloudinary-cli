package synccmd

import (
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/shellword"
)

// A pull whose download fails names cld get in the item's fix: with the public ID quoted on
// Linux, and on Windows, where an ID with & cannot be written safely for every shell there,
// with no command at all (shellword).
func TestPullFailedDownloadFixQuoting(t *testing.T) {
	for goos, want := range map[string]string{
		"linux":   "Check the asset with: cld get 'f/a & calc', then run the same command.",
		"windows": "Check the asset with: cld get and the asset's public ID (" + shellword.NotShown + "), then run the same command.",
	} {
		e := newEnv(t, "fixed", nil)
		e.goos = goos
		e.cloud.add(&fakeAsset{PublicID: "f/a & calc", Format: "jpg", data: []byte("A")})
		e.cloud.downloadStatus = 500
		res, err := e.run("--pull")
		if err != nil {
			t.Fatalf("%s: %v", goos, err)
		}
		var fixes []string
		for _, it := range res.Items {
			if it.Error != nil {
				fixes = append(fixes, it.Error.Fix)
			}
		}
		if len(fixes) != 1 || fixes[0] != want {
			t.Errorf("%s: fixes %q, want %q", goos, fixes, want)
		}
		if goos == "windows" && strings.Contains(fixes[0], "calc") {
			t.Errorf("windows: the ID is in a command in %q", fixes[0])
		}
	}
}
