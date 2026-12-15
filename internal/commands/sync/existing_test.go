package synccmd

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// A named new upload in dynamic folder mode, sent with overwrite off, answered existing: how the
// answer is read.

var namedFlags = []string{"--push", "-o", assets.JoinOldPair("use_filename", "true"), "-o", assets.JoinOldPair("unique_filename", "false")}

// existingOnce answers the first upload with an existing asset described by fields, and lets
// the later ones through to the fake.
func existingOnce(e *env, fields string) {
	e.cloud.onUpload = func(n int, _ fakeReq) (int, string) {
		if n == 1 {
			return 200, `{"existing":true,"asset_id":"x1","resource_type":"image","type":"upload",` + fields + `}`
		}
		return 0, ""
	}
}

// An answer at the file's place but without an etag is not taken as in sync: the file replaces
// it in place by a second request, which is counted as a replacement with invalidation.
func TestExistingWithoutEtagIsReplaced(t *testing.T) {
	e := newEnv(t, "dynamic", map[string]string{"a.jpg": "J"})
	existingOnce(e, `"public_id":"a","format":"jpg","asset_folder":"f","display_name":"a"`)
	res := e.mustRun(namedFlags...)
	ups := e.cloud.requests("POST", "/upload")
	if len(ups) != 2 || ups[1].fields["public_id"] != "a" || ups[1].fields["overwrite"] != "1" || ups[1].fields["invalidate"] != "1" {
		t.Fatalf("uploads %v", ups)
	}
	if got := rows(res); !reflect.DeepEqual(got, []string{"a.jpg true uploaded a 1"}) {
		t.Errorf("rows %q", got)
	}
	if !strings.Contains(res.Outcome, "1 uploaded (1 replaced, CDN invalidation requested") ||
		len(res.Tips) != 1 || !strings.Contains(res.Tips[0], "1 replaced asset") {
		t.Errorf("outcome %q tips %q", res.Outcome, res.Tips)
	}
}

// With a name map, sync's own asset under index lag is where the mapped name says: in sync, not
// a conflict "under another name".
func TestExistingUnderMappedName(t *testing.T) {
	e := newEnv(t, "dynamic", map[string]string{"a.jpg": "J"})
	if err := os.WriteFile(filepath.Join(e.root, ".cld-sync"), []byte(`{"a.jpg": "x.jpg"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	existingOnce(e, fmt.Sprintf(`"public_id":"x","format":"jpg","asset_folder":"f","display_name":"x","etag":%q`, md5hex("J")))
	res := e.mustRun(namedFlags...)
	if len(res.Items) != 0 || len(e.cloud.requests("POST", "/upload")) != 1 || !strings.HasSuffix(res.Outcome, "are in sync (1 file).") {
		t.Errorf("rows %q outcome %q", rows(res), res.Outcome)
	}
}

// The stored asset differs only by format: the conflict says so.
func TestExistingInAnotherFormat(t *testing.T) {
	e := newEnv(t, "dynamic", map[string]string{"a.jpg": "J"})
	existingOnce(e, `"public_id":"a","format":"png","asset_folder":"f","display_name":"a"`)
	res := e.mustRun(namedFlags...)
	if len(res.Items) != 1 || res.Items[0].Error == nil || res.Items[0].Error.Code != string(clierr.Conflict) {
		t.Fatalf("rows %q", rows(res))
	}
	msg := res.Items[0].Error.Message
	if !strings.Contains(msg, "under the same name in another format (a.png)") || strings.Contains(msg, "another name") {
		t.Errorf("message %q", msg)
	}
}

// Another name in the same folder: the message says what cld knows, not who uploaded it.
func TestExistingUnderAnotherName(t *testing.T) {
	e := newEnv(t, "dynamic", map[string]string{"a.jpg": "J"})
	existingOnce(e, `"public_id":"a","format":"jpg","asset_folder":"f","display_name":"other"`)
	res := e.mustRun(namedFlags...)
	if len(res.Items) != 1 || res.Items[0].Error == nil {
		t.Fatalf("rows %q", rows(res))
	}
	msg := res.Items[0].Error.Message
	if !strings.Contains(msg, "already exists in f under another name (other, perhaps another upload of this run), and with overwrite off") ||
		strings.Contains(msg, "uploaded by") {
		t.Errorf("message %q", msg)
	}
}
