package synccmd

import (
	"bytes"
	"context"
	"crypto/md5" //nolint:gosec // the service's etag
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/fsname"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/fsname/fsnametest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private/privatetest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/syncplan"
	engine "github.com/cloudinary/cloudinary-cli/v2/internal/core/upload"
)

// env is one test's cloud, cache directory and local folder.
type env struct {
	t     *testing.T
	cloud *fakeCloud
	cache string
	root  string
	// fold makes write behave as on a case-insensitive file system (macOS, Windows): a name
	// that differs only in letter case from an existing entry writes to that entry, which keeps
	// its spelling.
	fold bool
	// names, when set, is the run's answer to which names the file system keeps as one file
	// (fsname.Simulated); nil asks this machine's file system.
	names *fsname.Names
	// goos, when set, is the platform whose rules the run follows (runctx.Context.GOOS).
	goos string
}

func newEnv(t *testing.T, mode string, files map[string]string) *env {
	t.Helper()
	return newEnvFold(t, mode, files, false)
}

// newEnvFold is newEnv with fold set: the files are written as a case-insensitive file system
// keeps them. Files are written in name order, so that on such a system (real or simulated)
// the same spelling and content win every time.
func newEnvFold(t *testing.T, mode string, files map[string]string, fold bool) *env {
	t.Helper()
	e := &env{t: t, cloud: newCloud(mode), cache: t.TempDir(), root: filepath.Join(t.TempDir(), "local"), fold: fold}
	if files != nil {
		if err := os.MkdirAll(e.root, 0o755); err != nil {
			t.Fatal(err)
		}
		names := make([]string, 0, len(files))
		for name := range files {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			e.write(name, files[name])
		}
	}
	return e
}

// caseInsensitive reports whether the env's files behave as on a case-insensitive file
// system: simulated (fold), or because this machine's is one (fsnametest.FoldsCase).
func (e *env) caseInsensitive() bool {
	return e.fold || fsnametest.FoldsCase(fsname.OS{}, e.root)
}

func (e *env) write(name, content string) {
	e.t.Helper()
	if e.fold {
		name = e.folded(name)
	}
	p := filepath.Join(e.root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

// folded is name with each segment spelt as an existing entry that differs from it only in
// letter case, as a case-insensitive file system resolves it.
func (e *env) folded(name string) string {
	dir := e.root
	segs := strings.Split(name, "/")
	for i, seg := range segs {
		ents, _ := os.ReadDir(dir)
		for _, ent := range ents {
			if strings.EqualFold(ent.Name(), seg) {
				segs[i] = ent.Name()
				break
			}
		}
		dir = filepath.Join(dir, segs[i])
	}
	return strings.Join(segs, "/")
}

// rc is a new run context on the fake cloud; stdin answers prompts when terminal is true.
func (e *env) rc(terminal bool, stdin string) (*runctx.Context, *lockedBuffer) {
	rc, _, _ := runctx.NewTest(stdin, map[string]string{"CLOUDINARY_URL": testURL})
	stderr := &lockedBuffer{}
	rc.Stderr = stderr
	rc.HTTP = e.cloud
	rc.Names = e.names
	rc.GOOS = e.goos
	rc.StdinIsTerminal = terminal
	rc.Now = func() time.Time { return time.Unix(1700000000, 0) }
	return rc, stderr
}

// lockedBuffer is stderr for tests: workers report progress at once, as the runner's stream
// writer allows.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (e *env) opts(flags ...string) *Options {
	e.t.Helper()
	o := &Options{}
	fs := pflag.NewFlagSet("sync", pflag.ContinueOnError)
	BindFlags(fs, o)
	if err := fs.Parse(flags); err != nil {
		e.t.Fatal(err)
	}
	o.CacheDir = e.cache
	return o
}

// run runs sync non-interactively with flags on the env's folder and remote folder "f".
func (e *env) run(flags ...string) (output.Result, error) {
	e.t.Helper()
	rc, _ := e.rc(false, "")
	var own []string
	for _, f := range flags {
		switch f {
		case "--dry-run": // global flags
			rc.Options.DryRun = true
		case "--yes":
			rc.Options.Yes = true
		default:
			own = append(own, f)
		}
	}
	return e.opts(own...).Run(rc, []string{e.root, "f"})
}

func (e *env) mustRun(flags ...string) output.Result {
	e.t.Helper()
	res, err := e.run(flags...)
	if err != nil {
		e.t.Fatalf("sync %v: %v", flags, err)
	}
	return res
}

// rows renders each item as "id ok action public_id bytes CODE:message".
func rows(res output.Result) []string {
	out := make([]string, len(res.Items))
	for i, it := range res.Items {
		s := fmt.Sprintf("%s %v", it.ID, it.OK)
		for _, f := range it.Fields {
			s += fmt.Sprintf(" %v", f.Value)
		}
		if it.Error != nil {
			s += " " + it.Error.Code + ":" + it.Error.Message
		}
		out[i] = s
	}
	return out
}

func md5hex(s string) string {
	h := md5.Sum([]byte(s)) //nolint:gosec // the service's etag
	return hex.EncodeToString(h[:])
}

func usage(t *testing.T, err error, want string) {
	t.Helper()
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.Usage {
		t.Fatalf("error %v, want USAGE", err)
	}
	if want != "" && !strings.Contains(e.Message+" "+e.Fix, want) {
		t.Errorf("error %q (fix %q), want it to mention %q", e.Message, e.Fix, want)
	}
	if e.Fix == "" {
		t.Error("USAGE error without a fix")
	}
}

// snapshot is every file and folder under dir with its content, for a before/after check.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel) // the same keys on Windows
		if d.IsDir() {
			out[rel+"/"] = ""
			return nil
		}
		b, _ := os.ReadFile(p)
		out[rel] = string(b)
		return nil
	})
	return out
}

func TestFlagsAndArguments(t *testing.T) {
	e := newEnv(t, "fixed", map[string]string{"a.jpg": "A"})
	cases := []struct {
		flags []string
		args  []string
		want  string
	}{
		{nil, []string{e.root, "f"}, "--push"},
		{[]string{"--push", "--pull"}, []string{e.root, "f"}, "--pull"},
		{[]string{"--push", "-F", "-K"}, []string{e.root, "f"}, "--keep-unique"},
		{[]string{"--push", "-w", "0"}, []string{e.root, "f"}, "-w"},
		{[]string{"--push", "-w", "-3"}, []string{e.root, "f"}, "-w"},
		{[]string{"--push", "-D", "0"}, []string{e.root, "f"}, "-D"},
		{[]string{"--push", "-D", "101"}, []string{e.root, "f"}, "-D"},
		{[]string{"--push", "--folder-mode", "nested"}, []string{e.root, "f"}, "-fm"},
		{[]string{"--push", "--status", "gone"}, []string{e.root, "f"}, "-st"},
		{[]string{"--push", "--optional_parameter", assets.JoinOldPair("api_secret", "x")}, []string{e.root, "f"}, ""},
		{[]string{"--push"}, []string{filepath.Join(e.root, "missing"), "f"}, "does not exist"},
		{[]string{"--pull"}, []string{filepath.Join(e.root, "a.jpg"), "f"}, "not a folder"},
		{[]string{"--push"}, []string{e.root}, "local folder and a Cloudinary folder"},
	}
	for _, c := range cases {
		rc, _ := e.rc(false, "")
		_, err := e.opts(c.flags...).Run(rc, c.args)
		usage(t, err, c.want)
	}
	if n := len(e.cloud.requests("", "")); n != 0 {
		t.Errorf("%d requests sent before the flags were checked", n)
	}
}

func TestOldFlagSpellings(t *testing.T) {
	o := &Options{}
	fs := pflag.NewFlagSet("sync", pflag.ContinueOnError)
	BindFlags(fs, o)
	err := fs.Parse([]string{"--push", "--include_hidden", "--concurrent-workers", "4", "--keep_unique",
		"--deletion_batch_size", "7", "--folder_mode", "dynamic", "--status", "all",
		"--optional-parameter", assets.JoinOldPair("tags", "a"), "--optional_parameter_parsed", assets.JoinOldPair("x", "1")})
	if err != nil {
		t.Fatal(err)
	}
	if !o.Push || !o.IncludeHidden || o.Workers != 4 || !o.KeepUnique || o.DeletionBatchSize != 7 ||
		o.FolderMode != "dynamic" || o.Status != "all" || len(o.Optional) != 1 || len(o.OptionalParsed) != 1 {
		t.Errorf("options %+v", o)
	}
	if fs.Lookup("folder-mode") == nil || !fs.Lookup("folder-mode").Hidden {
		t.Error("--folder-mode should be hidden, as in the old CLI")
	}
	if got := OldShortFlags(); got["-fm"] != "--folder-mode" || got["-st"] != "--status" {
		t.Errorf("short flags %v", got)
	}
	for _, f := range []string{"-o", "-O", "--optional_parameter", "--optional-parameter-parsed"} {
		long := OldTwoValueFlags()[f]
		if long == "" || fs.Lookup(strings.TrimPrefix(long, "--")) == nil {
			t.Errorf("two-value flag %s → %q", f, long)
		}
	}
	if !reflect.DeepEqual(Fields(), []string{"id", "ok", "error", "action", "public_id", "bytes"}) {
		t.Errorf("fields %v", Fields())
	}
}

func TestPushToEmptyRemote(t *testing.T) {
	e := newEnv(t, "fixed", map[string]string{"a.jpg": "A", "sub/b.png": "B", "notes.txt": "N", ".hidden.jpg": "H"})
	rc, stderr := e.rc(false, "")
	res, err := e.opts("--push").Run(rc, []string{e.root, "f"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"a.jpg true uploaded f/a 1 ",
		"notes.txt true uploaded f/notes.txt 1 ",
		"sub/b.png true uploaded f/sub/b 1 ",
	}
	if got := rows(res); !reflect.DeepEqual(got, trimAll(want)) {
		t.Errorf("rows %q", got)
	}
	if res.Outcome != fmt.Sprintf("Pushed %s to f in demo: 3 uploaded, 0 already in sync.", e.root) {
		t.Errorf("outcome %q", res.Outcome)
	}
	ups := e.cloud.requests("POST", "/upload")
	if len(ups) != 3 {
		t.Fatalf("%d uploads", len(ups))
	}
	for _, u := range ups {
		if u.path != "/v1_1/demo/auto/upload" || u.fields["use_filename"] != "1" || u.fields["unique_filename"] != "0" ||
			u.fields["invalidate"] != "1" || u.fields["signature"] == "" {
			t.Errorf("upload %s %v", u.path, u.fields)
		}
	}
	if !strings.Contains(stderr.String(), "sync.plan: upload=3 download=0 delete=0 in_sync=0 conflict=0 kept=0") {
		t.Errorf("progress %q", stderr.String())
	}
	if s := e.cloud.requests("POST", "/resources/search"); len(s) != 1 || s[0].fields["expression"] != `folder:"f/*"` ||
		s[0].fields["max_results"] != "500" || s[0].fields["with_field"] != "image_analysis" {
		t.Errorf("search %v", s)
	}
}

func trimAll(ss []string) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = strings.TrimSuffix(s, " ")
	}
	return out
}

func TestRepeatPushWhileSearchLags(t *testing.T) {
	for _, mode := range []string{"fixed", "dynamic"} {
		t.Run(mode, func(t *testing.T) {
			e := newEnv(t, mode, map[string]string{"a.jpg": "A", "b/c.txt": "C"})
			e.cloud.indexLag = true
			e.mustRun("--push")
			if len(e.cloud.ids()) != 2 {
				t.Fatalf("assets %v", e.cloud.ids())
			}
			before := len(e.cloud.requests("POST", "/upload"))
			res := e.mustRun("--push")
			if n := len(e.cloud.requests("POST", "/upload")) - before; n != 0 {
				t.Errorf("%d uploads on the repeat push, want 0", n)
			}
			if n := len(e.cloud.requests("GET", "/by_asset_ids")); n != 1 {
				t.Errorf("%d by_asset_ids calls, want 1", n)
			}
			if len(res.Items) != 0 || res.Outcome != e.root+" and f are in sync (2 files)." || !res.OutcomeSaysEmpty {
				t.Errorf("rows %q outcome %q", rows(res), res.Outcome)
			}
			// A dry run of the same: the plan summary says it; no "No results." as well.
			if dry := e.mustRun("--push", "--dry-run"); len(dry.Items) != 0 || !dry.OutcomeSaysEmpty ||
				dry.Outcome != "Would upload 0; 2 already in sync." {
				t.Errorf("dry run: rows %q outcome %q", rows(dry), dry.Outcome)
			}
			if len(e.cloud.ids()) != 2 {
				t.Errorf("assets %v", e.cloud.ids())
			}
		})
	}
}

func TestRepeatPushWithoutRecordUsesEtags(t *testing.T) {
	e := newEnv(t, "dynamic", map[string]string{"a.jpg": "A", "b.png": "B"})
	e.mustRun("--push")
	if err := os.RemoveAll(filepath.Join(e.cache, "cld", "sync")); err != nil {
		t.Fatal(err)
	}
	res := e.mustRun("--push")
	if len(e.cloud.requests("POST", "/upload")) != 2 || len(e.cloud.requests("GET", "/by_asset_ids")) != 0 || len(res.Items) != 0 {
		t.Errorf("uploads %d, rows %q", len(e.cloud.requests("POST", "/upload")), rows(res))
	}
}

func TestChangedFileFixedModeOverwrites(t *testing.T) {
	e := newEnv(t, "fixed", map[string]string{"a.jpg": "new"})
	old := e.cloud.add(&fakeAsset{PublicID: "f/a", Format: "jpg", data: []byte("old")})
	res := e.mustRun("--push")
	if got := rows(res); !reflect.DeepEqual(got, []string{"a.jpg true uploaded f/a 3"}) {
		t.Errorf("rows %q", got)
	}
	if ids := e.cloud.ids(); !reflect.DeepEqual(ids, []string{"f/a"}) || old.etag() != md5hex("new") {
		t.Errorf("assets %v etag %s", ids, old.etag())
	}
	if u := e.cloud.requests("POST", "/upload")[0]; u.fields["public_id"] != "" || u.fields["folder"] != "f" {
		t.Errorf("fixed mode sends the old options only: %v", u.fields)
	}
}

func TestChangedFileDynamicModeReplacesAsset(t *testing.T) {
	e := newEnv(t, "dynamic", map[string]string{"a.jpg": "new"})
	old := e.cloud.add(&fakeAsset{PublicID: "q1w2e3", Format: "jpg", DisplayName: "a", AssetFolder: "f", data: []byte("old")})
	res := e.mustRun("--push")
	if got := rows(res); !reflect.DeepEqual(got, []string{"a.jpg true uploaded q1w2e3 3"}) {
		t.Errorf("rows %q", got)
	}
	u := e.cloud.requests("POST", "/upload")[0]
	if u.fields["public_id"] != "q1w2e3" || u.fields["overwrite"] != "1" || u.fields["asset_folder"] != "f" ||
		u.fields["use_filename_as_display_name"] != "1" {
		t.Errorf("upload fields %v", u.fields)
	}
	if ids := e.cloud.ids(); !reflect.DeepEqual(ids, []string{"q1w2e3"}) || old.etag() != md5hex("new") {
		t.Errorf("assets %v: a second asset was made", ids)
	}
}

// A file changed right after a push, while search still lags: the record and by_asset_ids
// name the asset to replace.
func TestChangedFileDynamicModeReplacesThroughRecord(t *testing.T) {
	e := newEnv(t, "dynamic", map[string]string{"a.jpg": "v1"})
	e.cloud.indexLag = true
	e.mustRun("--push")
	e.write("a.jpg", "v2")
	res := e.mustRun("--push")
	ids := e.cloud.ids()
	if len(ids) != 1 || !reflect.DeepEqual(rows(res), []string{"a.jpg true uploaded " + ids[0] + " 2"}) {
		t.Errorf("assets %v rows %q", ids, rows(res))
	}
	if u := e.cloud.requests("POST", "/upload")[1]; u.fields["public_id"] != ids[0] || u.fields["overwrite"] != "1" {
		t.Errorf("second upload %v", u.fields)
	}
}

func TestRemoteOnlyNonInteractiveFailsBeforeAnyWrite(t *testing.T) {
	e := newEnv(t, "fixed", map[string]string{"a.jpg": "A", "new.png": "N"})
	e.cloud.add(&fakeAsset{PublicID: "f/a", Format: "jpg", data: []byte("changed")})
	e.cloud.add(&fakeAsset{PublicID: "f/old", Format: "jpg", data: []byte("O")})
	_, err := e.run("--push")
	usage(t, err, "--keep-unique")
	var u *clierr.Error
	if errors.As(err, &u); u.Message != "Sync would delete 1 file that exists only on the remote side." || !strings.Contains(u.Fix, "--force") {
		t.Errorf("error %q fix %q", u.Message, u.Fix)
	}
	if n := e.cloud.writes(); n != 0 {
		t.Errorf("%d write requests, want 0", n)
	}
	// The same off a terminal with CI set.
	rc, _ := e.rc(true, "yes\n")
	rc.LookupEnv = func(k string) (string, bool) {
		if k == "CI" {
			return "true", true
		}
		if k == "CLOUDINARY_URL" {
			return testURL, true
		}
		return "", false
	}
	_, err = e.opts("--push").Run(rc, []string{e.root, "f"})
	usage(t, err, "--force")
	if n := e.cloud.writes(); n != 0 {
		t.Errorf("%d write requests, want 0", n)
	}
}

func TestRemoteOnlyKeepForceYes(t *testing.T) {
	setup := func(t *testing.T) *env {
		e := newEnv(t, "fixed", map[string]string{"a.jpg": "A"})
		e.cloud.add(&fakeAsset{PublicID: "f/a", Format: "jpg", data: []byte("A")})
		e.cloud.add(&fakeAsset{PublicID: "f/old", Format: "jpg", data: []byte("O")})
		return e
	}
	t.Run("keep", func(t *testing.T) {
		e := setup(t)
		res := e.mustRun("--push", "-K")
		if got := rows(res); !reflect.DeepEqual(got, []string{"old.jpg true kept f/old 1"}) {
			t.Errorf("rows %q", got)
		}
		if len(e.cloud.ids()) != 2 || e.cloud.writes() != 0 {
			t.Errorf("assets %v", e.cloud.ids())
		}
		if res.Outcome != fmt.Sprintf("Pushed %s to f in demo: 0 uploaded, 1 kept, 1 already in sync.", e.root) {
			t.Errorf("outcome %q", res.Outcome)
		}
	})
	for _, flag := range []string{"-F", "--yes"} {
		t.Run(flag, func(t *testing.T) {
			e := setup(t)
			rc, _ := e.rc(false, "")
			o := e.opts("--push")
			if flag == "-F" {
				o.Force = true
			} else {
				rc.Options.Yes = true
			}
			res, err := o.Run(rc, []string{e.root, "f"})
			if err != nil {
				t.Fatal(err)
			}
			if got := rows(res); !reflect.DeepEqual(got, []string{"old.jpg true deleted f/old 1"}) {
				t.Errorf("rows %q", got)
			}
			if !reflect.DeepEqual(e.cloud.ids(), []string{"f/a"}) {
				t.Errorf("assets %v", e.cloud.ids())
			}
			d := e.cloud.requests("DELETE", "")
			if len(d) != 1 || d[0].path != "/v1_1/demo/resources/image/upload" || d[0].fields["invalidate"] != "true" {
				t.Errorf("deletes %+v", d)
			}
		})
	}
}

func TestInteractiveChoice(t *testing.T) {
	for _, c := range []struct {
		answer, want string
		left         int
	}{{"y", "old.jpg true deleted f/old 1", 1}, {"keep", "old.jpg true kept f/old 1", 2}, {"cancel", "", 2}} {
		t.Run(c.answer, func(t *testing.T) {
			e := newEnv(t, "fixed", map[string]string{"a.jpg": "A", "b.jpg": "B"})
			e.cloud.add(&fakeAsset{PublicID: "f/a", Format: "jpg", data: []byte("A")})
			e.cloud.add(&fakeAsset{PublicID: "f/old", Format: "jpg", data: []byte("O")})
			rc, stderr := e.rc(true, c.answer+"\n")
			res, err := e.opts("--push").Run(rc, []string{e.root, "f"})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(stderr.String(), "Sync would delete 1 file that exists only on the remote side. Delete them? [yes/keep/cancel]") {
				t.Errorf("prompt %q", stderr.String())
			}
			got := rows(res)
			if c.want == "" {
				if len(got) != 0 || res.Outcome != "Nothing changed." || e.cloud.writes() != 0 {
					t.Errorf("cancel: rows %q outcome %q writes %d", got, res.Outcome, e.cloud.writes())
				}
				return
			}
			if got[0] != c.want || len(got) != 2 || got[1] != "b.jpg true uploaded f/b 1" {
				t.Errorf("rows %q", got)
			}
			if len(e.cloud.ids()) != c.left+1 {
				t.Errorf("assets %v", e.cloud.ids())
			}
		})
	}
}

func TestDeletionChunksByTypeAndFailure(t *testing.T) {
	e := newEnv(t, "fixed", map[string]string{"keep.jpg": "K"})
	e.cloud.add(&fakeAsset{PublicID: "f/keep", Format: "jpg", data: []byte("K")})
	for i := 1; i <= 3; i++ {
		e.cloud.add(&fakeAsset{PublicID: fmt.Sprintf("f/i%d", i), Format: "jpg", data: []byte("x")})
	}
	e.cloud.add(&fakeAsset{PublicID: "f/r1.txt", ResourceType: "raw", data: []byte("r")})
	e.cloud.add(&fakeAsset{PublicID: "f/r2.txt", ResourceType: "raw", data: []byte("r")})
	e.cloud.add(&fakeAsset{PublicID: "f/p1", Format: "jpg", Type: "private", data: []byte("p")})
	e.cloud.onDelete = func(n int, ids []string) (int, string) {
		if n == 1 {
			return 500, `{"error":{"message":"boom"}}`
		}
		return 0, ""
	}
	res := e.mustRun("--push", "-F", "-D", "2")
	var got []string
	for _, d := range e.cloud.requests("DELETE", "") {
		got = append(got, d.path+" "+d.fields["public_ids"])
	}
	want := []string{
		"/v1_1/demo/resources/image/upload f/i1,f/i2",
		"/v1_1/demo/resources/image/upload f/i3",
		"/v1_1/demo/resources/image/private f/p1",
		"/v1_1/demo/resources/raw/upload f/r1.txt,f/r2.txt",
	}
	sort.Strings(got)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("deletes %q", got)
	}
	r := rows(res)
	if len(r) != 6 || !strings.HasPrefix(r[0], "i1.jpg false <nil> f/i1 <nil> API:") || !strings.HasPrefix(r[1], "i2.jpg false") ||
		r[2] != "i3.jpg true deleted f/i3 1" || r[3] != "p1.jpg true deleted f/p1 1" || r[4] != "r1.txt true deleted f/r1.txt 1" {
		t.Errorf("rows %q", r)
	}
	if res.Stop != nil || !strings.HasSuffix(res.Outcome, "; 2 failed.") {
		t.Errorf("stop %v outcome %q", res.Stop, res.Outcome)
	}
}

func TestPullIntoEmptyFolder(t *testing.T) {
	e := newEnv(t, "dynamic", nil)
	jpg := string([]byte{0xff, 0xd8, 0xff, 0xe0, 0, 1, 2, 3})
	e.cloud.add(&fakeAsset{PublicID: "x1", Format: "jpg", DisplayName: "photo", AssetFolder: "f", data: []byte(jpg)})
	e.cloud.add(&fakeAsset{PublicID: "x2.txt", ResourceType: "raw", DisplayName: "notes", AssetFolder: "f/docs", data: []byte("hello\n")})
	res := e.mustRun("--pull")
	if got := rows(res); !reflect.DeepEqual(got, []string{"docs/notes.txt true downloaded x2.txt 6", "photo.jpg true downloaded x1 8"}) {
		t.Errorf("rows %q", got)
	}
	if got := snapshot(t, e.root); !reflect.DeepEqual(got, map[string]string{"./": "", "docs/": "", "docs/notes.txt": "hello\n", "photo.jpg": jpg}) {
		t.Errorf("tree %q", got)
	}
	dl := e.cloud.requests("GET", "/download")
	if len(dl) != 2 || dl[0].header.Get("Authorization") != "" {
		t.Errorf("downloads %+v", dl)
	}
	for _, d := range dl {
		if d.query.Get("public_id") == "x2.txt" && (d.path != "/v1_1/demo/raw/download" || d.query.Get("format") != "") {
			t.Errorf("raw download %s %v", d.path, d.query)
		}
	}
	if res.Outcome != fmt.Sprintf("Pulled f in demo to %s: 2 downloaded, 0 already in sync.", e.root) {
		t.Errorf("outcome %q", res.Outcome)
	}
	// Pulling again does nothing.
	if res := e.mustRun("--pull"); len(res.Items) != 0 {
		t.Errorf("second pull %q", rows(res))
	}
}

func TestPullBytesMismatchLeavesNoFile(t *testing.T) {
	e := newEnv(t, "fixed", map[string]string{})
	e.cloud.add(&fakeAsset{PublicID: "f/a", Format: "jpg", data: []byte("original")})
	e.cloud.deliver = func(*fakeAsset) []byte { return []byte("re-encoded") }
	res := e.mustRun("--pull")
	r := rows(res)
	if len(r) != 1 || !strings.Contains(r[0], "API:The delivered bytes of f/a differ from the stored original") {
		t.Errorf("rows %q", r)
	}
	if got := snapshot(t, e.root); len(got) != 1 {
		t.Errorf("files left %q", got)
	}
}

// A failed download removes the folders it created for
// the file once they are empty again, and never a folder that was there before or one that
// another download filled.
func TestPullFailureRemovesTheFoldersItCreated(t *testing.T) {
	e := newEnv(t, "fixed", map[string]string{})
	for _, id := range []string{"f/sub/deep/a", "f/keep/b", "f/mix/good", "f/mix/bad"} {
		e.cloud.add(&fakeAsset{PublicID: id, Format: "jpg", data: []byte("original " + id)})
	}
	e.cloud.deliver = func(a *fakeAsset) []byte {
		if strings.HasSuffix(a.PublicID, "good") {
			return a.data
		}
		return []byte("re-encoded")
	}
	if err := os.MkdirAll(filepath.Join(e.root, "keep"), 0o755); err != nil {
		t.Fatal(err)
	}
	res := e.mustRun("--pull")
	failed := 0
	for _, r := range rows(res) {
		if strings.Contains(r, "API:The delivered bytes") {
			failed++
		}
	}
	if failed != 3 {
		t.Errorf("rows %q, want three failed downloads", rows(res))
	}
	want := map[string]string{"./": "", "keep/": "", "mix/": "", "mix/good.jpg": "original f/mix/good"}
	if got := snapshot(t, e.root); !reflect.DeepEqual(got, want) {
		t.Errorf("tree %q, want %q", got, want)
	}
}

func TestMkdirAllCreated(t *testing.T) {
	root := t.TempDir()
	created, err := mkdirAllCreated(filepath.Join(root, "a", "b", "c"), 0o755)
	if err != nil || !reflect.DeepEqual(created, []string{filepath.Join(root, "a"), filepath.Join(root, "a", "b"), filepath.Join(root, "a", "b", "c")}) {
		t.Errorf("created %q, %v", created, err)
	}
	created, err = mkdirAllCreated(filepath.Join(root, "a", "b", "d"), 0o755)
	if err != nil || !reflect.DeepEqual(created, []string{filepath.Join(root, "a", "b", "d")}) {
		t.Errorf("second: created %q, %v", created, err)
	}
	if err := os.WriteFile(filepath.Join(root, "file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := mkdirAllCreated(filepath.Join(root, "file", "x"), 0o755); err == nil {
		t.Error("a file in the way is not an error")
	}
}

func TestPullHostileNames(t *testing.T) {
	e := newEnv(t, "fixed", map[string]string{})
	e.cloud.add(&fakeAsset{PublicID: "f/../../escape", Format: "jpg", data: []byte("1")})
	e.cloud.add(&fakeAsset{PublicID: "/abs/x", Format: "jpg", data: []byte("2")})
	e.cloud.add(&fakeAsset{PublicID: `f/back\slash`, Format: "jpg", data: []byte("3")})
	e.cloud.add(&fakeAsset{PublicID: "f/new\nline", Format: "jpg", data: []byte("4")})
	e.cloud.add(&fakeAsset{PublicID: "f/ok", Format: "jpg", data: []byte("5")})
	parent := filepath.Dir(e.root)
	res := e.mustRun("--pull")
	conflicts := 0
	for _, it := range res.Items {
		if it.ID == "ok.jpg" {
			if !it.OK {
				t.Errorf("ok.jpg failed: %+v", it.Error)
			}
			continue
		}
		if it.OK || it.Error.Code != string(clierr.IO) || it.Fields[0].Value != ActionConflict {
			t.Errorf("item %q: %+v %+v", it.ID, it.Error, it.Fields)
		}
		conflicts++
	}
	if conflicts != 4 {
		t.Errorf("%d conflicts, rows %q", conflicts, rows(res))
	}
	if got := snapshot(t, parent); !reflect.DeepEqual(got, map[string]string{"./": "", "local/": "", "local/ok.jpg": "5"}) {
		t.Errorf("written %q", got)
	}
}

func TestPullDeletesLocalOnlyAndEmptyFolders(t *testing.T) {
	files := map[string]string{"a.jpg": "A", "gone/deep/x.jpg": "X", "empty/.keep-dir-name": ""}
	e := newEnv(t, "fixed", files)
	if err := os.Remove(filepath.Join(e.root, "empty", ".keep-dir-name")); err != nil {
		t.Fatal(err)
	}
	e.cloud.add(&fakeAsset{PublicID: "f/a", Format: "jpg", data: []byte("A")})

	before := snapshot(t, e.root)
	res := e.mustRun("--pull", "--dry-run")
	if got := rows(res); !reflect.DeepEqual(got, []string{"gone/deep/x.jpg true would delete <nil> 1"}) || !res.DryRun {
		t.Errorf("dry rows %q", got)
	}
	if after := snapshot(t, e.root); !reflect.DeepEqual(before, after) {
		t.Errorf("dry run changed the tree: %q", after)
	}
	if res.Outcome != "Would download 0, delete 1 locally; 1 already in sync." {
		t.Errorf("dry outcome %q", res.Outcome)
	}

	res = e.mustRun("--pull", "-F")
	if got := rows(res); !reflect.DeepEqual(got, []string{"gone/deep/x.jpg true deleted <nil> 1"}) {
		t.Errorf("rows %q", got)
	}
	// gone/deep and gone were emptied by this run and go; empty/ was empty before and stays
	// (only folders this run emptied are removed).
	if got := snapshot(t, e.root); !reflect.DeepEqual(got, map[string]string{"./": "", "a.jpg": "A", "empty/": ""}) {
		t.Errorf("tree %q", got)
	}
}

// A pull with nothing to delete removed every empty local folder.
func TestPullKeepsEmptyFoldersItDidNotEmpty(t *testing.T) {
	e := newEnv(t, "fixed", map[string]string{"a.jpg": "A", "keep/x.jpg": "X"})
	for _, d := range []string{"empty", "nested/empty"} {
		if err := os.MkdirAll(filepath.Join(e.root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	e.cloud.add(&fakeAsset{PublicID: "f/a", Format: "jpg", data: []byte("A")})
	e.cloud.add(&fakeAsset{PublicID: "f/keep/x", Format: "jpg", data: []byte("X")})
	before := snapshot(t, e.root)
	if res := e.mustRun("--pull"); len(res.Items) != 0 {
		t.Errorf("rows %q", rows(res))
	}
	if after := snapshot(t, e.root); !reflect.DeepEqual(before, after) {
		t.Errorf("an in-sync pull changed the tree: %q", after)
	}
	// Deleting keep/y.jpg leaves keep/ holding x.jpg: it stays, and so do the other empty ones.
	e.write("keep/y.jpg", "Y")
	e.mustRun("--pull", "-F")
	want := map[string]string{"./": "", "a.jpg": "A", "keep/": "", "keep/x.jpg": "X", "empty/": "", "nested/": "", "nested/empty/": ""}
	if got := snapshot(t, e.root); !reflect.DeepEqual(got, want) {
		t.Errorf("tree %q", got)
	}
}

func TestDryRunChangesNothing(t *testing.T) {
	for _, dir := range []string{"--push", "--pull"} {
		t.Run(dir, func(t *testing.T) {
			e := newEnv(t, "dynamic", map[string]string{"same.jpg": "S", "changed.jpg": "new", "new.png": "N"})
			e.cloud.add(&fakeAsset{PublicID: "p1", Format: "jpg", DisplayName: "same", AssetFolder: "f", data: []byte("S")})
			e.cloud.add(&fakeAsset{PublicID: "p2", Format: "jpg", DisplayName: "changed", AssetFolder: "f", data: []byte("old")})
			e.cloud.add(&fakeAsset{PublicID: "p3", Format: "gif", DisplayName: "remote", AssetFolder: "f/sub", data: []byte("R")})
			// A name map and a record exist, so writing either would show.
			if err := os.WriteFile(filepath.Join(e.root, ".cld-sync"), []byte("{}"), 0o644); err != nil {
				t.Fatal(err)
			}
			beforeLocal, beforeCache := snapshot(t, e.root), snapshot(t, e.cache)
			rc, stderr := e.rc(true, "") // a terminal, but nothing is asked
			rc.Options.DryRun = true
			res, err := e.opts(dir).Run(rc, []string{e.root, "f"})
			if err != nil {
				t.Fatal(err)
			}
			var want []string
			if dir == "--push" {
				want = []string{"sub/remote.gif true would delete p3 1", "changed.jpg true would upload p2 3", "new.png true would upload <nil> 1"}
				// changed.jpg replaces p2, so the plan says it is invalidated (the row shape is
				// unchanged).
				if res.Outcome != "Would upload 2 (1 replacing an existing asset, with CDN invalidation), delete 1; 1 already in sync." {
					t.Errorf("outcome %q", res.Outcome)
				}
			} else {
				want = []string{"new.png true would delete <nil> 1", "changed.jpg true would download p2 3", "sub/remote.gif true would download p3 1"}
			}
			if got := rows(res); !reflect.DeepEqual(got, want) || !res.DryRun {
				t.Errorf("rows %q", got)
			}
			if e.cloud.writes() != 0 || len(e.cloud.requests("GET", "/download")) != 0 {
				t.Errorf("writes %d", e.cloud.writes())
			}
			if strings.Contains(stderr.String(), "[yes/keep/cancel]") {
				t.Errorf("asked: %q", stderr.String())
			}
			if a, c := snapshot(t, e.root), snapshot(t, e.cache); !reflect.DeepEqual(a, beforeLocal) || !reflect.DeepEqual(c, beforeCache) {
				t.Errorf("local %q cache %q", a, c)
			}
		})
	}
}

func TestPullCreatesMissingLocalFolderButNotInDryRun(t *testing.T) {
	e := newEnv(t, "fixed", nil)
	e.cloud.add(&fakeAsset{PublicID: "f/a", Format: "jpg", data: []byte("A")})
	rc, _ := e.rc(false, "")
	rc.Options.DryRun = true
	if _, err := e.opts("--pull").Run(rc, []string{e.root, "f"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(e.root); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("dry run created the folder: %v", err)
	}
	e.mustRun("--pull")
	if b, err := os.ReadFile(filepath.Join(e.root, "a.jpg")); err != nil || string(b) != "A" {
		t.Errorf("a.jpg %q %v", b, err)
	}
}

func TestPullCreatesEmptyLocalFolder(t *testing.T) {
	e := newEnv(t, "fixed", nil)
	e.cloud.folders = []string{"f"}
	res := e.mustRun("--pull")
	if st, err := os.Stat(e.root); err != nil || !st.IsDir() || len(res.Items) != 0 {
		t.Errorf("folder %v, rows %q", err, rows(res))
	}
}

func TestPullFromMissingRemoteFolderDoesNothing(t *testing.T) {
	e := newEnv(t, "fixed", map[string]string{"a.jpg": "A"})
	res := e.mustRun("--pull", "-F")
	if len(res.Items) != 0 || res.Outcome != "The Cloudinary folder f does not exist in demo; nothing to pull." {
		t.Errorf("rows %q outcome %q", rows(res), res.Outcome)
	}
	if _, err := os.Stat(filepath.Join(e.root, "a.jpg")); err != nil {
		t.Error("a local file was deleted")
	}
}

func TestUnreadableLocalFile(t *testing.T) {
	e := newEnv(t, "fixed", map[string]string{"a.jpg": "A"})
	if err := os.Symlink(filepath.Join(e.root, "nowhere"), filepath.Join(e.root, "b.jpg")); err != nil {
		t.Skip("symbolic links are not available here:", err)
	}
	e.cloud.add(&fakeAsset{PublicID: "f/b", Format: "jpg", data: []byte("B")})
	res := e.mustRun("--push", "-F")
	r := rows(res)
	if len(r) != 3 || r[0] != "a.jpg true uploaded f/a 1" || !strings.HasPrefix(r[1], "b.jpg false conflict <nil> <nil> IO:") ||
		!strings.HasPrefix(r[2], "b.jpg false conflict f/b 1 CONFLICT:") {
		t.Errorf("rows %q", r)
	}
	if len(e.cloud.requests("DELETE", "")) != 0 || !reflect.DeepEqual(e.cloud.ids(), []string{"f/a", "f/b"}) {
		t.Errorf("the remote twin was touched: %v", e.cloud.ids())
	}
}

func TestTwoLocalFilesOneKey(t *testing.T) {
	e := newEnv(t, "fixed", map[string]string{"a.jpg": "1", "a.JPEG": "2"})
	res := e.mustRun("--push")
	r := rows(res)
	if len(r) != 2 || !strings.HasPrefix(r[0], "a.JPEG false conflict <nil> 1 CONFLICT:") || !strings.HasPrefix(r[1], "a.jpg false conflict") {
		t.Errorf("rows %q", r)
	}
	if len(e.cloud.requests("POST", "/upload")) != 0 {
		t.Error("a conflicting file was uploaded")
	}
}

func TestOptionsReachUploadAndFolderWins(t *testing.T) {
	e := newEnv(t, "fixed", map[string]string{"sub/a.jpg": "A"})
	e.mustRun("--push",
		"-o", assets.JoinOldPair("tags", "x,y"), "-o", assets.JoinOldPair("folder", "elsewhere"),
		"-O", assets.JoinOldPair("context", `{"alt":"cat"}`), "-O", assets.JoinOldPair("unique_filename", "true"))
	u := e.cloud.requests("POST", "/upload")[0]
	if u.fields["tags"] != "x,y" || u.fields["context"] != "alt=cat" || u.fields["folder"] != "f/sub" ||
		u.fields["unique_filename"] != "1" || u.fields["use_filename"] != "1" {
		t.Errorf("fields %v", u.fields)
	}
}

func TestRateLimitStopsAndRerunContinues(t *testing.T) {
	e := newEnv(t, "dynamic", map[string]string{"1.jpg": "1", "2.jpg": "2", "3.jpg": "3", "4.jpg": "4"})
	e.cloud.indexLag = true
	e.cloud.onUpload = func(n int, _ fakeReq) (int, string) {
		if n == 3 {
			return 429, `{"error":{"message":"Rate Limit Exceeded"}}`
		}
		return 0, ""
	}
	res := e.mustRun("--push", "-w", "1")
	r := rows(res)
	if len(r) != 4 || !strings.HasPrefix(r[0], "1.jpg true uploaded") || !strings.HasPrefix(r[2], "3.jpg false <nil> <nil> <nil> RATE_LIMITED:") ||
		r[3] != "4.jpg false <nil> <nil> <nil> RATE_LIMITED:Not attempted." {
		t.Errorf("rows %q", r)
	}
	if res.Stop == nil || res.Stop.Code != clierr.RateLimited || !strings.Contains(res.Stop.Fix, "continues") {
		t.Errorf("stop %+v", res.Stop)
	}
	if !res.Items[3].Error.NotAttempted || res.Items[2].Error.NotAttempted {
		t.Errorf("not attempted: %+v %+v", res.Items[2].Error, res.Items[3].Error)
	}
	e.cloud.onUpload = nil
	res = e.mustRun("--push", "-w", "1")
	if got := rows(res); len(got) != 2 || !strings.HasPrefix(got[0], "3.jpg true uploaded") || !strings.HasPrefix(got[1], "4.jpg true uploaded") {
		t.Errorf("rerun rows %q", got)
	}
	if n := len(e.cloud.ids()); n != 4 {
		t.Errorf("%d assets, want 4", n)
	}
}

func TestCancellationSavesRecord(t *testing.T) {
	e := newEnv(t, "dynamic", map[string]string{"1.jpg": "1", "2.jpg": "2", "3.jpg": "3"})
	e.cloud.indexLag = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.cloud.onUpload = func(n int, _ fakeReq) (int, string) {
		if n == 2 {
			cancel() // Ctrl-C while the second file is in flight
		}
		return 0, ""
	}
	rc, stderr := e.rc(false, "")
	rc.Ctx = ctx
	_, err := e.opts("--push", "-w", "1").Run(rc, []string{e.root, "f"})
	var ce *clierr.Error
	if !errors.As(err, &ce) || ce.Code != clierr.Cancelled || ce.Message != "Interrupted after 2 of 3." {
		t.Fatalf("error %v", err)
	}
	if !strings.HasSuffix(stderr.String(), "sync.cancelled: done=2 total=3\n") {
		t.Errorf("progress %q", stderr.String())
	}
	e.cloud.onUpload = nil
	res := e.mustRun("--push")
	if got := rows(res); len(got) != 1 || !strings.HasPrefix(got[0], "3.jpg true uploaded") {
		t.Errorf("rerun rows %q", got)
	}
}

func TestWorkerLimitAndOrder(t *testing.T) {
	names := map[string]string{"d.jpg": "d", "c.jpg": "c", "b.jpg": "b", "a.jpg": "a"}
	e := newEnv(t, "fixed", names)
	var mu sync.Mutex
	inflight, peak := 0, 0
	gate := make(chan struct{})
	var once sync.Once
	e.cloud.onUpload = func(n int, _ fakeReq) (int, string) {
		mu.Lock()
		inflight++
		peak = max(peak, inflight)
		full := inflight == 2
		mu.Unlock()
		if full {
			once.Do(func() { close(gate) })
		}
		select {
		case <-gate: // both workers are busy: let them finish
		case <-time.After(10 * time.Second): // a guard against a hang, never reached when the pool works
			t.Error("the second worker never started")
		}
		mu.Lock()
		inflight--
		mu.Unlock()
		return 0, ""
	}
	res := e.mustRun("--push", "-w", "2")
	if peak != 2 {
		t.Errorf("peak %d workers, want 2", peak)
	}
	var ids []string
	for _, it := range res.Items {
		ids = append(ids, it.ID)
	}
	if !reflect.DeepEqual(ids, []string{"a.jpg", "b.jpg", "c.jpg", "d.jpg"}) {
		t.Errorf("order %v", ids)
	}
}

func TestLargeFileGoesInParts(t *testing.T) {
	size := int(engine.MinPartSize) + 1000
	e := newEnv(t, "fixed", map[string]string{"big.bin": strings.Repeat("x", size)})
	o := e.opts("--push")
	o.threshold, o.partSize = 1<<20, engine.MinPartSize
	rc, _ := e.rc(false, "")
	res, err := o.Run(rc, []string{e.root, "f"})
	if err != nil {
		t.Fatal(err)
	}
	ups := e.cloud.requests("POST", "/upload")
	if len(ups) != 2 || ups[0].header.Get("X-Unique-Upload-Id") == "" ||
		ups[1].header.Get("Content-Range") != fmt.Sprintf("bytes %d-%d/%d", engine.MinPartSize, size-1, size) {
		t.Fatalf("%d parts", len(ups))
	}
	if got := rows(res); !reflect.DeepEqual(got, []string{fmt.Sprintf("big.bin true uploaded f/big.bin %d", size)}) {
		t.Errorf("rows %q", got)
	}
	if a := e.cloud.find("f/big.bin"); a == nil || a.etag() != md5hex(strings.Repeat("x", size)) {
		t.Error("the parts were not joined")
	}
}

func TestStatusReachesExpression(t *testing.T) {
	for st, want := range map[string]string{"all": ` AND status:(active OR pending)`, "PENDING": ` AND status:pending`, "": ``} {
		e := newEnv(t, "dynamic", map[string]string{"a.jpg": "A"})
		flags := []string{"--push"}
		if st != "" {
			flags = append(flags, "--status", st)
		}
		e.mustRun(flags...)
		if s := e.cloud.requests("POST", "/resources/search"); s[0].fields["expression"] != `asset_folder:"f/*"`+want {
			t.Errorf("status %q: expression %q", st, s[0].fields["expression"])
		}
	}
}

func TestSearchPagesAndRepeatedCursor(t *testing.T) {
	e := newEnv(t, "fixed", map[string]string{"a1.jpg": "1", "a2.jpg": "2", "a3.jpg": "3"})
	for i := 1; i <= 3; i++ {
		e.cloud.add(&fakeAsset{PublicID: fmt.Sprintf("f/a%d", i), Format: "jpg", data: []byte(fmt.Sprint(i))})
	}
	e.cloud.pageSize = 1
	res := e.mustRun("--push")
	if len(res.Items) != 0 || len(e.cloud.requests("POST", "/resources/search")) != 3 {
		t.Errorf("rows %q, %d pages", rows(res), len(e.cloud.requests("POST", "/resources/search")))
	}
	e.cloud.pageSize = 0 // every page answers with cursor "0", the one that asked for it
	_, err := e.run("--push")
	var ce *clierr.Error
	if !errors.As(err, &ce) || ce.Code != clierr.API || ce.Message != "The same page was returned twice." {
		t.Errorf("error %v", err)
	}
}

func TestNameMapWrittenOnlyWhenNeeded(t *testing.T) {
	// The old CLI's case namemap_fixed_changed_push (internal/core/syncplan/testdata).
	e := newEnv(t, "fixed", map[string]string{"my file.jpeg": "M2", "café.png": "C", "a b.gif": "AB"})
	e.cloud.add(&fakeAsset{PublicID: "f/my_file", Format: "jpg", data: []byte("M")})
	e.cloud.add(&fakeAsset{PublicID: "f/cafe", Format: "png", data: []byte("C")})
	nm := filepath.Join(e.root, ".cld-sync")
	old := "{\n  \"my file.JPEG\": \"my_file.jpg\",\n  \"caf\\u00e9.png\": \"cafe.png\",\n  \"gone.jpg\": \"gone_.jpg\"\n}"
	if err := os.WriteFile(nm, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	read := func() string { b, _ := os.ReadFile(nm); return string(b) }

	e.mustRun("--push", "--dry-run")
	if read() != old {
		t.Error("a dry run wrote the name map")
	}
	res := e.mustRun("--push")
	if got := rows(res); !reflect.DeepEqual(got, []string{"a b.gif true uploaded f/a_b 2", "my file.jpeg true uploaded f/my_file 2"}) {
		t.Errorf("rows %q", got)
	}
	want := "{\n  \"a b.gif\": \"a_b.gif\",\n  \"caf\\u00e9.png\": \"cafe.png\",\n  \"my file.jpg\": \"my_file.jpg\"\n}"
	if got := read(); got != want {
		t.Errorf("name map\n%s\nwant\n%s", got, want)
	}
	// Nothing to upload: the file is left alone.
	if err := os.WriteFile(nm, []byte(want+" "), 0o644); err != nil {
		t.Fatal(err)
	}
	if res := e.mustRun("--push"); len(res.Items) != 0 || read() != want+" " {
		t.Errorf("rows %q, name map rewritten", rows(res))
	}
	// A pull never writes it, even with a stale entry that a push would drop.
	stale := "{\n  \"zz.jpg\": \"zz_.jpg\"\n}"
	if err := os.WriteFile(nm, []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}
	e.write("only-local.jpg", "L")
	e.mustRun("--pull", "-K")
	if read() != stale {
		t.Error("a pull wrote the name map")
	}
}

func TestRecordFileModeAndNoSecret(t *testing.T) {
	e := newEnv(t, "fixed", map[string]string{"a.jpg": "A"})
	e.mustRun("--push")
	// The record is keyed by the local folder with its links resolved (a temporary directory
	// is reached through one on macOS: /var is a link to /private/var).
	abs, _ := filepath.EvalSymlinks(e.root)
	p := syncplan.RecordPath(e.cache, "demo", "f", abs)
	privatetest.File(t, p)
	b, _ := os.ReadFile(p)
	if strings.Contains(string(b), testSecret) || !strings.Contains(string(b), md5hex("A")) {
		t.Errorf("record %s", b)
	}
}

// A local folder named through a symbolic link (as every temporary directory is on macOS,
// where /var and /tmp are links into /private) keys its record by the resolved path, so naming
// the folder either way finds the same record.
func TestRecordKeyThroughALinkedFolder(t *testing.T) {
	e := newEnv(t, "fixed", map[string]string{"a.jpg": "A"})
	real, err := filepath.EvalSymlinks(e.root)
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skip("symbolic links are not available here: " + err.Error()) // Windows without the privilege
	}
	e.root = link
	e.mustRun("--push")
	if _, err := os.Stat(syncplan.RecordPath(e.cache, "demo", "f", real)); err != nil {
		t.Errorf("no record under the resolved folder: %v", err)
	}
	if _, err := os.Stat(syncplan.RecordPath(e.cache, "demo", "f", link)); err == nil {
		t.Error("a record under the link")
	}
	e.root = real
	if res := e.mustRun("--push"); len(res.Items) != 0 || e.cloud.writes() != 1 {
		t.Errorf("second push through the real path: %q, %d writes", rows(res), e.cloud.writes())
	}
}

func TestUnclaimedAndDuplicateWarnings(t *testing.T) {
	e := newEnv(t, "dynamic", map[string]string{"a.jpg": "A"})
	e.cloud.add(&fakeAsset{PublicID: "p1", Format: "jpg", DisplayName: "dup", AssetFolder: "f", data: []byte("1")})
	e.cloud.add(&fakeAsset{PublicID: "p2", Format: "jpg", DisplayName: "dup", AssetFolder: "f", data: []byte("2")})
	rc, _, _ := runctx.NewTest("", map[string]string{"CLOUDINARY_URL": testURL + "?claim_url=https://example.test/claim"})
	rc.Stderr = &lockedBuffer{}
	rc.HTTP = e.cloud
	res, err := e.opts("--push", "-K").Run(rc, []string{e.root, "f"})
	if err != nil {
		t.Fatal(err)
	}
	// sync, run again and again, does not repeat the unclaimed warning.
	want := []string{"The Cloudinary folder f contains 1 duplicate asset name."}
	if !reflect.DeepEqual(res.Warnings, want) {
		t.Errorf("warnings %q", res.Warnings)
	}
}

func TestRateLimitDuringDeletionStopsBeforeTransfers(t *testing.T) {
	e := newEnv(t, "fixed", map[string]string{"new.jpg": "N"})
	e.cloud.add(&fakeAsset{PublicID: "f/o1", Format: "jpg", data: []byte("1")})
	e.cloud.add(&fakeAsset{PublicID: "f/o2", Format: "jpg", data: []byte("2")})
	e.cloud.onDelete = func(int, []string) (int, string) { return 429, `{"error":{"message":"Rate Limit Exceeded"}}` }
	res := e.mustRun("--push", "-F", "-D", "1")
	r := rows(res)
	if len(r) != 3 || !strings.HasPrefix(r[0], "o1.jpg false <nil> f/o1 <nil> RATE_LIMITED:") ||
		r[1] != "o2.jpg false <nil> f/o2 <nil> RATE_LIMITED:Not attempted." || r[2] != "new.jpg false <nil> <nil> <nil> RATE_LIMITED:Not attempted." {
		t.Errorf("rows %q", r)
	}
	if res.Stop == nil || res.Stop.Code != clierr.RateLimited || len(e.cloud.requests("DELETE", "")) != 1 || len(e.cloud.requests("POST", "/upload")) != 0 {
		t.Errorf("stop %+v", res.Stop)
	}
}

// A replaced asset would keep serving its old bytes from the CDN cache: sync sends invalidate
// when it replaces an asset (dynamic folder mode: public_id and overwrite), never on a new
// upload, and -O invalidate false wins. The dry run and the outcome say how many are invalidated.
func TestReplaceInvalidatesDynamic(t *testing.T) {
	e := newEnv(t, "dynamic", map[string]string{"a.jpg": "new", "fresh.png": "F"})
	e.cloud.add(&fakeAsset{PublicID: "q1w2e3", Format: "jpg", DisplayName: "a", AssetFolder: "f", data: []byte("old")})
	dry := e.mustRun("--push", "--dry-run")
	if dry.Outcome != "Would upload 2 (1 replacing an existing asset, with CDN invalidation); 0 already in sync." {
		t.Errorf("dry outcome %q", dry.Outcome)
	}
	if got := rows(dry); !reflect.DeepEqual(got, []string{"a.jpg true would upload q1w2e3 3", "fresh.png true would upload <nil> 1"}) {
		t.Errorf("dry rows %q (the row shape is unchanged)", got)
	}
	res := e.mustRun("--push")
	ups := e.cloud.requests("POST", "/upload")
	if len(ups) != 2 {
		t.Fatalf("%d uploads", len(ups))
	}
	for _, u := range ups {
		replace := u.fields["public_id"] == "q1w2e3"
		if replace && u.fields["invalidate"] != "1" {
			t.Errorf("the replacing upload has no invalidate: %v", u.fields)
		}
		if !replace {
			if _, ok := u.fields["invalidate"]; ok {
				t.Errorf("a new upload sent invalidate: %v", u.fields)
			}
		}
	}
	if want := fmt.Sprintf("Pushed %s to f in demo: 2 uploaded (1 replaced, CDN invalidation requested; it can take a few minutes), 0 already in sync.", e.root); res.Outcome != want {
		t.Errorf("outcome %q", res.Outcome)
	}
	// The --json summary has no outcome sentence: a tip says it there, in both runs.
	if len(dry.Tips) != 1 || !strings.Contains(dry.Tips[0], "A real run asks the CDN to drop the cached copies of 1 replaced asset") {
		t.Errorf("dry tips %q", dry.Tips)
	}
	if len(res.Tips) != 1 || !strings.Contains(res.Tips[0], "The CDN was asked to drop the cached copies of 1 replaced asset") {
		t.Errorf("tips %q", res.Tips)
	}

	// The user's value wins, false included: nothing is said to be invalidated.
	e = newEnv(t, "dynamic", map[string]string{"a.jpg": "new"})
	e.cloud.add(&fakeAsset{PublicID: "q1w2e3", Format: "jpg", DisplayName: "a", AssetFolder: "f", data: []byte("old")})
	if dry := e.mustRun("--push", "--dry-run", "-O", assets.JoinOldPair("invalidate", "false")); dry.Outcome != "Would upload 1; 0 already in sync." {
		t.Errorf("dry outcome with -O invalidate false %q", dry.Outcome)
	}
	res = e.mustRun("--push", "-O", assets.JoinOldPair("invalidate", "false"))
	u := e.cloud.requests("POST", "/upload")[0]
	if v, ok := u.fields["invalidate"]; !ok || v == "1" || u.fields["public_id"] != "q1w2e3" {
		t.Errorf("-O invalidate false: fields %v", u.fields)
	}
	if strings.Contains(res.Outcome, "invalidat") || len(res.Tips) != 0 {
		t.Errorf("outcome %q tips %q", res.Outcome, res.Tips)
	}
}

// Fixed folder mode sends the old CLI's invalidate on every upload; an upload over a listed asset
// is counted as invalidated, a new one is not, and -O invalidate false wins there too.
func TestReplaceInvalidatesFixed(t *testing.T) {
	e := newEnv(t, "fixed", map[string]string{"a.jpg": "new", "fresh.png": "F"})
	e.cloud.add(&fakeAsset{PublicID: "f/a", Format: "jpg", data: []byte("old")})
	if dry := e.mustRun("--push", "--dry-run"); dry.Outcome != "Would upload 2 (1 replacing an existing asset, with CDN invalidation); 0 already in sync." {
		t.Errorf("dry outcome %q", dry.Outcome)
	}
	res := e.mustRun("--push")
	if !strings.Contains(res.Outcome, "2 uploaded (1 replaced, CDN invalidation requested") {
		t.Errorf("outcome %q", res.Outcome)
	}
	// The old CLI's options: a new upload in fixed mode still sends invalidate=1.
	if ups := e.cloud.requests("POST", "/upload"); len(ups) != 2 || ups[0].fields["invalidate"] != "1" || ups[1].fields["invalidate"] != "1" {
		t.Errorf("uploads %v", ups)
	}
	e = newEnv(t, "fixed", map[string]string{"a.jpg": "new"})
	e.cloud.add(&fakeAsset{PublicID: "f/a", Format: "jpg", data: []byte("old")})
	res = e.mustRun("--push", "-O", assets.JoinOldPair("invalidate", "false"))
	if u := e.cloud.requests("POST", "/upload")[0]; u.fields["invalidate"] == "1" || u.fields["invalidate"] == "" {
		t.Errorf("-O invalidate false: fields %v", u.fields)
	}
	if strings.Contains(res.Outcome, "invalidat") {
		t.Errorf("outcome %q", res.Outcome)
	}
}

// An empty (0-byte) file is found while planning: the dry run and the real run agree that it
// fails (USAGE, as cld upload reports one), it is never sent, its own fix is kept, and no retry
// tip follows (a retry fails the same way).
func TestEmptyFileFailsInPlanAndRun(t *testing.T) {
	e := newEnv(t, "dynamic", map[string]string{"a.jpg": "A", "empty.jpg": ""})
	dry := e.mustRun("--push", "--dry-run")
	want := []string{"a.jpg true would upload <nil> 1", "empty.jpg false <nil> <nil> <nil> USAGE:empty.jpg is empty."}
	if got := rows(dry); !reflect.DeepEqual(got, want) {
		t.Errorf("dry rows %q", got)
	}
	if dry.Outcome != "Would upload 1; 0 already in sync; 1 would fail." || len(dry.Tips) != 0 {
		t.Errorf("dry outcome %q tips %q", dry.Outcome, dry.Tips)
	}
	if e.cloud.writes() != 0 {
		t.Errorf("the dry run wrote")
	}
	res := e.mustRun("--push")
	r := rows(res)
	if len(r) != 2 || !strings.HasPrefix(r[0], "a.jpg true uploaded") || r[1] != want[1] {
		t.Errorf("rows %q", r)
	}
	if n := len(e.cloud.requests("POST", "/upload")); n != 1 {
		t.Errorf("%d uploads, want 1 (the empty file is never sent)", n)
	}
	if len(res.Tips) != 0 || !strings.HasSuffix(res.Outcome, "; 1 failed.") {
		t.Errorf("outcome %q tips %q", res.Outcome, res.Tips)
	}
	it := res.Items[1].Error
	if it.Retryable() || !strings.Contains(it.Fix, "empty file") {
		t.Errorf("item error %+v", it)
	}
}

// A retryable failure (a 5xx) still gets the retry tip; a 400 does not.
func TestRetryTipOnlyForRetryableFailures(t *testing.T) {
	for _, c := range []struct {
		status int
		tip    bool
	}{{400, false}, {500, true}} {
		e := newEnv(t, "dynamic", map[string]string{"a.jpg": "A"})
		e.cloud.onUpload = func(int, fakeReq) (int, string) {
			return c.status, `{"error":{"message":"Invalid image file"}}`
		}
		res := e.mustRun("--push", "-w", "1")
		if got := len(res.Tips) > 0; got != c.tip {
			t.Errorf("HTTP %d: tips %q", c.status, res.Tips)
		}
		if res.Items[0].Error == nil || res.Items[0].Error.HTTPStatus != c.status || res.Items[0].Error.Fix == "" {
			t.Errorf("HTTP %d: item error %+v", c.status, res.Items[0].Error)
		}
	}
}

// An asset of another delivery type under the file's name is not replaced by the upload (it makes
// a new upload-type asset), so it is not counted as invalidated.
func TestFixedOtherDeliveryTypeNotCountedReplaced(t *testing.T) {
	e := newEnv(t, "fixed", map[string]string{"a.jpg": "new"})
	e.cloud.add(&fakeAsset{PublicID: "f/a", Format: "jpg", Type: "private", data: []byte("old")})
	dry := e.mustRun("--push", "--dry-run")
	if strings.Contains(dry.Outcome, "invalidation") || len(dry.Tips) != 0 {
		t.Errorf("outcome %q tips %q", dry.Outcome, dry.Tips)
	}
}

// -o public_id with one file to send and an empty one never sent is not "2 files".
func TestPublicIDOptionCountsOnlyFilesSent(t *testing.T) {
	e := newEnv(t, "dynamic", map[string]string{"a.jpg": "A", "empty.jpg": ""})
	res, err := e.run("--push", "-o", assets.JoinOldPair("public_id", "chosen"))
	if err != nil {
		t.Fatalf("refused: %v", err)
	}
	ups := e.cloud.requests("POST", "/upload")
	if len(ups) != 1 || ups[0].fields["public_id"] != "chosen" || len(res.Items) != 2 {
		t.Errorf("uploads %v rows %q", ups, rows(res))
	}
	// Two files that would be sent are still refused.
	e = newEnv(t, "dynamic", map[string]string{"a.jpg": "A", "b.jpg": "B"})
	_, err = e.run("--push", "-o", assets.JoinOldPair("public_id", "chosen"))
	usage(t, err, "would upload 2 files")
}

// An invalidate option given explicitly, even empty, means sync adds none of its own.
func TestExplicitEmptyInvalidateWins(t *testing.T) {
	e := newEnv(t, "dynamic", map[string]string{"a.jpg": "new"})
	e.cloud.add(&fakeAsset{PublicID: "q1w2e3", Format: "jpg", DisplayName: "a", AssetFolder: "f", data: []byte("old")})
	res := e.mustRun("--push", "-o", assets.JoinOldPair("invalidate", ""))
	u := e.cloud.requests("POST", "/upload")[0]
	if u.fields["public_id"] != "q1w2e3" || u.fields["invalidate"] == "1" {
		t.Errorf("fields %v", u.fields)
	}
	if strings.Contains(res.Outcome, "invalidat") {
		t.Errorf("outcome %q", res.Outcome)
	}
}

// An empty file found while planning reads as cld upload (and the engine, for a file emptied
// after the plan) reports it: the same message and fix, naming the file as the row does (its
// path in the local folder; cld upload names it as given).
func TestEmptyFileMessageMatchesEngine(t *testing.T) {
	e := newEnv(t, "dynamic", map[string]string{"empty.jpg": ""})
	abs := filepath.Join(e.root, "empty.jpg")
	_, err := engine.File(context.Background(), nil, abs, nil, engine.Options{Name: "empty.jpg"})
	want := assets.ItemError(err)
	res := e.mustRun("--push")
	got := res.Items[0].Error
	if got.Code != want.Code || got.Message != want.Message || got.Fix != want.Fix {
		t.Errorf("plan %+v, engine %+v", got, want)
	}
}

// An item with no transfer result is "not attempted" only when a stop explains it; otherwise it
// is an INTERNAL failure the summary lists, not one it folds into the not-attempted count.
func TestNotSentRow(t *testing.T) {
	it := syncplan.Item{Key: "a.jpg", Action: syncplan.Upload}
	if e := notSentRow(it, nil).err; e.Code != string(clierr.Internal) || e.NotAttempted {
		t.Errorf("no stop: %+v", e)
	}
	if e := notSentRow(it, clierr.New(clierr.RateLimited, "x")).err; e.Code != string(clierr.RateLimited) || !e.NotAttempted {
		t.Errorf("stop: %+v", e)
	}
}

// The sync record's cache directory comes from the run's environment and platform, never from
// the process's: with no Options.CacheDir, a push under macOS's rules keeps its record under
// the run's $HOME/Library/Caches, and the process's XDG_CACHE_HOME and HOME stay empty.
func TestRecordInTheRunsCacheDirectory(t *testing.T) {
	processCache, processHome := t.TempDir(), t.TempDir()
	t.Setenv("XDG_CACHE_HOME", processCache)
	t.Setenv("HOME", processHome)
	for goos, sub := range map[string][]string{
		"darwin":  {"home", "Library", "Caches"},
		"linux":   {"xdg"},
		"windows": {"local"},
	} {
		e := newEnv(t, "fixed", map[string]string{"a.jpg": "A"})
		e.goos = goos
		runEnv := t.TempDir()
		rc, _ := e.rc(false, "")
		rc.LookupEnv = func(k string) (string, bool) {
			v, ok := map[string]string{"CLOUDINARY_URL": testURL, "HOME": filepath.Join(runEnv, "home"),
				"XDG_CACHE_HOME": filepath.Join(runEnv, "xdg"), "LocalAppData": filepath.Join(runEnv, "local")}[k]
			return v, ok
		}
		o := e.opts("--push")
		o.CacheDir = ""
		if _, err := o.Run(rc, []string{e.root, "f"}); err != nil {
			t.Fatal(err)
		}
		real, _ := filepath.EvalSymlinks(e.root)
		want := syncplan.RecordPath(filepath.Join(append([]string{runEnv}, sub...)...), "demo", "f", real)
		if _, err := os.Stat(want); err != nil {
			t.Errorf("%s: no record at %s: %v", goos, want, err)
		}
	}
	for _, d := range []string{processCache, processHome} {
		if ents, _ := os.ReadDir(d); len(ents) != 0 {
			t.Errorf("the process's %s was written: %v", d, ents)
		}
	}
}
