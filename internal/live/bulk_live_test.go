package live

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// The live checks of the bulk commands: sync, upload_dir, regen_derived, search_folders and
// download on the cloud of CLOUDINARY_URL, everything under p.prefix. Assets whose public IDs are
// not under the prefix (dynamic folder mode gives random ones) are noted in p.created and removed
// by cleanup.

// created is one asset a bulk scenario made: cleanup removes it by public ID.
type created struct{ publicID, resourceType string }

// note records the assets in a batch's outcomes for cleanup, the resource type from the file's
// extension (.txt is raw).
func (p *pass) note(outcomes []map[string]any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, o := range outcomes {
		id, _ := o["public_id"].(string)
		if id == "" {
			continue
		}
		rt := "image"
		if name, _ := o["id"].(string); strings.HasSuffix(name, ".txt") {
			rt = "raw"
		}
		p.created = append(p.created, created{id, rt})
	}
}

// eventually runs check up to 12 times, 5 seconds apart, until it returns true, and fails t
// otherwise. It is the one place the live pass waits: the Search API indexes new, changed and
// deleted assets some seconds after the write, and pull, the folder search and the remote-only
// detection of sync read through it. The wait is bounded (one minute) and follows ctx.
func (p *pass) eventually(ctx context.Context, t *testing.T, what string, check func() bool) {
	t.Helper()
	start := time.Now()
	for i := 0; i < 12; i++ {
		if check() {
			t.Logf("%s after %s", what, time.Since(start).Round(time.Second))
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("%s: %v", what, ctx.Err())
		case <-time.After(5 * time.Second): // the bounded poll described above
		}
	}
	t.Fatalf("%s: not seen within %s", what, time.Since(start).Round(time.Second))
}

// writeImage writes a small PNG or JPEG (by the name's extension) whose pixels depend on seed,
// so every file has its own bytes.
func writeImage(t *testing.T, name string, seed int) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 24, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 24; x++ {
			img.Set(x, y, color.RGBA{uint8(x*9 + seed*31), uint8(y*13 + seed*17), uint8(seed * 53), 255})
		}
	}
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasSuffix(name, ".png") {
		err = png.Encode(f, img)
	} else {
		err = jpeg.Encode(f, img, &jpeg.Options{Quality: 90})
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// files returns every regular file under dir, relative "/" path to its bytes.
func files(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		data, err := os.ReadFile(p)
		out[filepath.ToSlash(rel)] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// actions counts the outcomes by action.
func actions(outcomes []map[string]any) map[string]int {
	out := map[string]int{}
	for _, o := range outcomes {
		a, _ := o["action"].(string)
		out[a]++
	}
	return out
}

// syncPass: a push of five small images and a text file in two
// sub-folders; an immediate repeat push that uploads nothing; a changed, an added and a deleted
// file pushed with --dry-run (nothing changes) and then with --force (the changed asset keeps
// its public ID); a pull into an empty folder compared byte for byte.
func (p *pass) syncPass(t *testing.T) {
	ctx := context.Background()
	local := filepath.Join(t.TempDir(), "site")
	for i, name := range []string{"a.png", "b.jpg", "shoes/c.png", "shoes/d.jpg", "hats/e.png"} {
		writeImage(t, filepath.Join(local, filepath.FromSlash(name)), i+1)
	}
	if err := os.WriteFile(filepath.Join(local, "hats", "notes.txt"), []byte("live sync notes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	remote := p.prefix + "/sync"
	push := func(extra ...string) result {
		return p.run("", append([]string{"sync", local, remote, "--push", "--json"}, extra...)...)
	}

	r := push()
	p.want(t, r, 0)
	first := p.records(t, r)
	p.note(first)
	if a := actions(first); a["uploaded"] != 6 {
		t.Fatalf("push: actions %v, want 6 uploaded\n%s", a, p.show(r))
	}
	ids := map[string]string{}
	for _, o := range first {
		rel, _ := filepath.Rel(local, fmt.Sprint(o["id"]))
		ids[filepath.ToSlash(rel)] = fmt.Sprint(o["public_id"])
	}

	// At once, before the search index has caught up, a repeat push uploads nothing.
	_, up0, _ := p.rec.counts()
	r = push()
	p.want(t, r, 0)
	if _, up1, _ := p.rec.counts(); up1 != up0 {
		t.Fatalf("repeat push: %d Upload API calls, want 0\n%s", up1-up0, p.show(r))
	}
	if a := actions(p.records(t, r)); a["uploaded"] != 0 {
		t.Fatalf("repeat push: actions %v\n%s", a, p.show(r))
	}

	// The remote-only file is found through search: wait for the index to list all six.
	p.eventually(ctx, t, "search lists the six pushed assets", func() bool {
		r := p.run("", "search", `asset_folder:"`+remote+`/*" OR asset_folder="`+remote+`"`, "-n", "50", "-q")
		return r.code == 0 && len(strings.Fields(r.stdout)) == 6
	})

	writeImage(t, filepath.Join(local, "a.png"), 40)
	writeImage(t, filepath.Join(local, "shoes", "f.png"), 41)
	if err := os.Remove(filepath.Join(local, "hats", "e.png")); err != nil {
		t.Fatal(err)
	}
	a0, u0, _ := p.rec.counts()
	r = push("--dry-run")
	p.want(t, r, 0)
	if a := actions(p.records(t, r)); a["would upload"] != 2 || a["would delete"] != 1 {
		t.Fatalf("dry run: actions %v, want 2 would upload and 1 would delete\n%s", a, p.show(r))
	}
	if _, u1, _ := p.rec.counts(); u1 != u0 {
		t.Fatalf("dry run: %d Upload API calls", u1-u0)
	}
	t.Logf("dry run: %d Admin API calls (reads)", func() int { a1, _, _ := p.rec.counts(); return a1 - a0 }())

	r = push("--force")
	p.want(t, r, 0)
	second := p.records(t, r)
	p.note(second)
	if a := actions(second); a["uploaded"] != 2 || a["deleted"] != 1 {
		t.Fatalf("push --force: actions %v, want 2 uploaded and 1 deleted\n%s", a, p.show(r))
	}
	for _, o := range second {
		if rel, _ := filepath.Rel(local, fmt.Sprint(o["id"])); filepath.ToSlash(rel) == "a.png" && o["public_id"] != ids["a.png"] {
			t.Fatalf("the changed a.png became %v, want its public ID %s kept", o["public_id"], ids["a.png"])
		}
	}

	// Pull into an empty folder, once the index shows the changes.
	pulled := filepath.Join(t.TempDir(), "copy")
	p.eventually(ctx, t, "search shows the pushed changes", func() bool {
		r := p.run("", "sync", pulled, remote, "--pull", "--dry-run", "--json")
		if r.code != 0 {
			return false
		}
		a := actions(p.records(t, r))
		return a["would download"] == 6 && len(a) == 1
	})
	r = p.run("", "sync", pulled, remote, "--pull", "--json")
	p.want(t, r, 0)
	want, got := files(t, local), files(t, pulled)
	if len(got) != len(want) {
		t.Fatalf("pull: %d files, want %d: %v", len(got), len(want), keys(got))
	}
	for name, data := range want {
		if got[name] != data {
			t.Errorf("pull: %s differs (%d bytes, want %d)", name, len(got[name]), len(data))
		}
	}
}

func keys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// uploadDirPass: upload_dir of a tree with a hidden folder; the asset folders follow the tree.
func (p *pass) uploadDirPass(t *testing.T) {
	root := filepath.Join(t.TempDir(), "top")
	writeImage(t, filepath.Join(root, "x.png"), 7)
	writeImage(t, filepath.Join(root, "sub", "y.png"), 8)
	writeImage(t, filepath.Join(root, ".hidden", "z.png"), 9)
	dest := p.prefix + "/ud"
	r := p.run("", "upload_dir", root, "-f", dest, "--json")
	p.want(t, r, 0)
	outcomes := p.records(t, r)
	p.note(outcomes)
	if len(outcomes) != 2 {
		t.Fatalf("upload_dir: %d outcomes, want 2 (the hidden folder left out)\n%s", len(outcomes), p.show(r))
	}
	want := map[string]string{"x.png": dest + "/top", "y.png": dest + "/top/sub"}
	for _, o := range outcomes {
		r := p.run("", "get", fmt.Sprint(o["public_id"]), "--json")
		p.want(t, r, 0)
		if got := p.object(t, r)["asset_folder"]; got != want[filepath.Base(fmt.Sprint(o["id"]))] {
			t.Errorf("%v: asset_folder %v, want %s", o["id"], got, want[filepath.Base(fmt.Sprint(o["id"]))])
		}
	}
}

// regenPass: a derived asset made by fetching a delivery URL with a transformation is
// regenerated by name, the name the cloud records for it (this cloud appends /f_auto).
func (p *pass) regenPass(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "regen.png")
	writeImage(t, src, 11)
	r := p.run("", "upload", src, "--folder", p.prefix, "--json")
	p.want(t, r, 0)
	recs := p.records(t, r)
	id, _ := recs[0]["public_id"].(string)
	// Unusual sizes, so the transformation is this pass's alone.
	trans := fmt.Sprintf("c_fill,w_%d,h_%d", 23+time.Now().Second()%7, 19+time.Now().Minute()%5)
	r = p.run("", "url", id, trans)
	p.want(t, r, 0)
	fetchImage(t, strings.TrimSpace(r.stdout))

	r = p.run("", "api", "transformations", "list-transformations", "--named=false", "--max-results", "50", "--json")
	p.want(t, r, 0)
	var body struct {
		Transformations []struct {
			Name string `json:"name"`
		} `json:"transformations"`
	}
	if err := jsonDecode(r.stdout, &body); err != nil {
		t.Fatalf("list-transformations: %v\n%s", err, p.show(r))
	}
	name := ""
	for _, tr := range body.Transformations {
		if strings.HasPrefix(tr.Name, sortedTrans(trans)) || strings.HasPrefix(tr.Name, trans) {
			name = tr.Name
			break
		}
	}
	if name == "" {
		t.Fatalf("no recorded transformation for %s among %d listed", trans, len(body.Transformations))
	}
	t.Logf("the cloud records %s as %s", trans, name)

	r = p.run("", "regen_derived", name, "--no-input")
	p.want(t, r, 2)
	r = p.run("", "regen_derived", name, "-F", "--json")
	p.want(t, r, 0)
	outcomes := p.records(t, r)
	found := false
	for _, o := range outcomes {
		found = found || (o["id"] == id && o["ok"] == true)
	}
	if !found {
		t.Fatalf("regen_derived: no successful outcome for %s\n%s", id, p.show(r))
	}
}

// sortedTrans is a transformation string with its parameters in the order the cloud records
// them (sorted by key).
func sortedTrans(s string) string {
	parts := strings.Split(s, ",")
	sort.Strings(parts)
	return strings.Join(parts, ",")
}

// searchFoldersPass: the folder search finds the test folder.
func (p *pass) searchFoldersPass(t *testing.T) {
	p.eventually(context.Background(), t, "search_folders finds the test folder", func() bool {
		r := p.run("", "search_folders", "name="+p.prefix, "--json")
		if r.code != 0 {
			t.Fatalf("search_folders\n%s", p.show(r))
		}
		for _, f := range p.records(t, r) {
			if f["path"] == p.prefix {
				return true
			}
		}
		return false
	})
}

// downloadPass: cld download saves the uploaded bytes, byte for byte.
func (p *pass) downloadPass(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "orig.jpg")
	writeImage(t, src, 13)
	r := p.run("", "upload", src, "--folder", p.prefix, "--json")
	p.want(t, r, 0)
	id, _ := p.records(t, r)[0]["public_id"].(string)
	dest := filepath.Join(dir, "copy.jpg")
	r = p.run("", "download", id, "--to", dest, "--json")
	p.want(t, r, 0)
	want, _ := os.ReadFile(src)
	got, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("download: %d bytes, want the %d uploaded bytes (%v)\n%s", len(got), len(want), err, p.show(r))
	}
}

// cleanupCreated removes the assets the bulk scenarios noted.
func (p *pass) cleanupCreated(t *testing.T) {
	p.mu.Lock()
	byRT := map[string][]string{}
	for _, c := range p.created {
		byRT[c.resourceType] = append(byRT[c.resourceType], c.publicID)
	}
	p.mu.Unlock()
	for rt, list := range byRT {
		r := p.run(strings.Join(list, "\n")+"\n", "rm", "-", "--resource-type", rt, "--yes", "--json")
		if r.code != 0 {
			t.Errorf("cleanup: rm of %d %s assets failed\n%s", len(list), rt, p.show(r))
		}
	}
}

// jsonDecode decodes s into v.
func jsonDecode(s string, v any) error {
	return json.NewDecoder(strings.NewReader(s)).Decode(v)
}
