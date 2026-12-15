package synccmd

import (
	"strings"
	"testing"

	engine "github.com/cloudinary/cloudinary-cli/v2/internal/core/upload"
)

// Progress names each file as its row does, by its path in the local folder: never by the
// absolute path sync reads it from. A whole request and a file sent in parts alike, in the plain
// and the JSON progress lines.
func TestProgressNamesFilesAsRows(t *testing.T) {
	for _, jsonOut := range []bool{false, true} {
		big := strings.Repeat("x", int(engine.MinPartSize)+10)
		e := newEnv(t, "dynamic", map[string]string{"banners/hero.jpg": "H", "big.bin": big})
		o := e.opts("--push")
		o.threshold, o.partSize = 1<<20, engine.MinPartSize
		rc, stderr := e.rc(false, "")
		rc.Options.JSON = jsonOut
		if _, err := o.Run(rc, []string{e.root, "f"}); err != nil {
			t.Fatal(err)
		}
		out := stderr.String()
		hero, bin := "upload.part: file=banners/hero.jpg part=1", "upload.part: file=big.bin part=2"
		if jsonOut {
			hero, bin = `"file":"banners/hero.jpg"`, `"file":"big.bin","part":2`
		}
		if !strings.Contains(out, hero) || !strings.Contains(out, bin) || strings.Contains(out, e.root) {
			t.Errorf("json %v: progress\n%s", jsonOut, out)
		}
	}
}
