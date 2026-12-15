package synccmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/syncplan"
)

// On pull, every asset under a local folder that could not
// be read is one failure, IO, with one reason, whatever else can be told about its path. Before,
// a path whose check also failed (a folder below the unreadable one: Lstat refused for a user
// who is not root) was IO and the others CONFLICT. Root reads any folder, so the check's own
// failure is made here with a symbolic link below the problem folder.
func TestPullUnderUnreadableFolderIsIO(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "sub", "deep")); err != nil {
		t.Skip("symbolic links are not available here:", err) // Windows without the privilege
	}
	if _, err := syncplan.SafeLocalPath(root, "sub/deep/c.jpg"); err == nil {
		t.Fatal("sub/deep/c.jpg passes SafeLocalPath: the test does not reproduce the old split")
	}
	plan, err := syncplan.Build(syncplan.Input{Direction: syncplan.Pull, Mode: syncplan.ModeFixed, RemoteFolder: "rf",
		Problems: []syncplan.Problem{{Rel: "sub", Dir: true, Err: &clierr.Error{Code: clierr.IO, Message: "cannot read"}}},
		Remote: []syncplan.RemoteAsset{
			{AssetID: "3", PublicID: "rf/sub/b", Format: "jpg", ResourceType: "image", Type: "upload", ETag: "b"},
			{AssetID: "4", PublicID: "rf/sub/deep/c", Format: "jpg", ResourceType: "image", Type: "upload", ETag: "c"},
		}})
	if err != nil {
		t.Fatal(err)
	}
	r := &run{rootAbs: root, problems: map[string]string{"sub": "sub"}}
	var reasons []string
	n := 0
	for _, it := range plan.Items {
		if it.Remote == nil {
			continue
		}
		n++
		w := r.conflictRow(it)
		if w.err == nil || w.err.Code != string(clierr.IO) {
			t.Errorf("%s: %+v, want IO", it.Key, w.err)
			continue
		}
		reasons = append(reasons, w.err.Message)
	}
	if n != 2 || len(reasons) != 2 || reasons[0] != reasons[1] {
		t.Errorf("%d assets, reasons %q; want two with one reason", n, reasons)
	}
}
