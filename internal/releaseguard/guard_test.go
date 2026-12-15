package main

import (
	"bufio"
	"bytes"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/repotest"
)

// gitEnv isolates git from the machine's configuration.
func gitEnv(t *testing.T) []string {
	return append(os.Environ(),
		"GIT_CONFIG_GLOBAL="+filepath.Join(t.TempDir(), "gitconfig"), "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.invalid",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.invalid",
		"GIT_AUTHOR_DATE=2026-01-02T03:04:05Z", "GIT_COMMITTER_DATE=2026-01-02T03:04:05Z")
}

// repo is a temporary git repository with a whatsnew.txt.
type repo struct {
	t   *testing.T
	dir string
	env []string
}

func newRepo(t *testing.T) *repo {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Fatal("git is needed by the release guard and its tests")
	}
	r := &repo{t: t, dir: t.TempDir(), env: gitEnv(t)}
	r.git("init", "-q", "-b", "main")
	r.write(whatsNewPath, "First item\n")
	r.commit("first")
	return r
}

func (r *repo) git(args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", r.dir, "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}, args...)...)
	cmd.Env = r.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %q: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (r *repo) write(rel, content string) {
	r.t.Helper()
	p := filepath.Join(r.dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *repo) commit(msg string) {
	r.t.Helper()
	r.git("add", "-A")
	r.git("commit", "-q", "-m", msg)
}

func (r *repo) tag(name string) { r.git("tag", "-a", name, "-m", name) }

// guardRun runs the guard against the repository with the given environment.
func guardRun(t *testing.T, dir string, env map[string]string, args ...string) (int, string) {
	t.Helper()
	var stderr bytes.Buffer
	getenv := func(k string) string { return env[k] }
	if !slices.Contains(args, "--default-branch") {
		args = append(args, "--default-branch", "main")
	}
	code := run(append(args, "--dir", dir), getenv, &stderr)
	return code, stderr.String()
}

func wantLine(t *testing.T, out, status, name string) {
	t.Helper()
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "releaseguard: "+status) && strings.Contains(l, " "+name+": ") {
			return
		}
	}
	t.Errorf("no %q line for %q in:\n%s", status, name, out)
}

func TestGuardPassesAReadyRelease(t *testing.T) {
	r := newRepo(t)
	r.tag("v2.0.0-beta.1")
	r.write(whatsNewPath, "Second item\n")
	r.commit("second")
	r.tag("v2.0.0-beta.2")
	code, out := guardRun(t, r.dir, nil, "--tag", "v2.0.0-beta.2", "--version", "2.0.0-beta.2")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	for _, name := range []string{"tag", "working tree", "release branch", "what's new", "owner decisions"} {
		wantLine(t, out, "ok", name)
	}
	wantLine(t, out, "skip", "licence texts")
	if !strings.Contains(out, "v2.0.0-beta.2 can be released") {
		t.Errorf("no closing line:\n%s", out)
	}
}

func TestGuardTag(t *testing.T) {
	r := newRepo(t)
	r.tag("v2.0.0-beta.1")
	cases := []struct {
		name string
		env  map[string]string
		args []string
		want string
	}{
		{"not a release tag", nil, []string{"--tag", "v2.0.0-preview.1"}, "is not a release tag"},
		{"tag missing", nil, []string{"--tag", "v2.0.0-beta.2"}, "no tag v2.0.0-beta.2"},
		{"version differs", nil, []string{"--tag", "v2.0.0-beta.1", "--version", "2.0.0-beta.2"}, "the version being built is"},
		{"workflow ref differs", map[string]string{"GITHUB_REF_TYPE": "tag", "GITHUB_REF_NAME": "v2.0.0-beta.9"},
			[]string{"--tag", "v2.0.0-beta.1"}, "the workflow runs for tag"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, out := guardRun(t, r.dir, c.env, c.args...)
			if code != 1 || !strings.Contains(out, c.want) {
				t.Errorf("exit %d, want 1 with %q:\n%s", code, c.want, out)
			}
			wantLine(t, out, "FAIL", "tag")
			wantLine(t, out, "skip", "what's new")
		})
	}

	// A tag on an earlier commit than HEAD.
	r.write("other.txt", "x\n")
	r.commit("later")
	code, out := guardRun(t, r.dir, nil, "--tag", "v2.0.0-beta.1")
	if code != 1 || !strings.Contains(out, "check out the tag") {
		t.Errorf("HEAD not at the tag: exit %d:\n%s", code, out)
	}
}

func TestGuardDirtyTree(t *testing.T) {
	r := newRepo(t)
	r.tag("v2.0.0-beta.1")
	r.write("untracked.txt", "x\n")
	code, out := guardRun(t, r.dir, nil, "--tag", "v2.0.0-beta.1")
	if code != 1 || !strings.Contains(out, "untracked.txt") {
		t.Errorf("untracked file: exit %d:\n%s", code, out)
	}
	wantLine(t, out, "FAIL", "working tree")

	// Ignored files, such as dist/, do not count.
	r.write(".gitignore", "dist/\n")
	r.commit("ignore dist")
	r.git("tag", "-d", "v2.0.0-beta.1")
	r.tag("v2.0.0-beta.1")
	r.write("dist/cld", "binary\n")
	if code, out := guardRun(t, r.dir, nil, "--tag", "v2.0.0-beta.1"); code != 0 {
		t.Errorf("an ignored file failed the guard: exit %d:\n%s", code, out)
	}

	r.write(whatsNewPath, "Changed\n")
	code, out = guardRun(t, r.dir, nil, "--tag", "v2.0.0-beta.1")
	if code != 1 || !strings.Contains(out, whatsNewPath) {
		t.Errorf("modified file: exit %d:\n%s", code, out)
	}
}

func TestGuardWhatsNew(t *testing.T) {
	r := newRepo(t)
	r.tag("v2.0.0-beta.1")
	code, out := guardRun(t, r.dir, nil, "--tag", "v2.0.0-beta.1")
	if code != 0 {
		t.Fatalf("first release: exit %d:\n%s", code, out)
	}
	wantLine(t, out, "skip", "what's new")

	r.write("other.txt", "x\n")
	r.commit("no news")
	r.tag("v2.0.0-beta.2")
	code, out = guardRun(t, r.dir, nil, "--tag", "v2.0.0-beta.2")
	if code != 1 || !strings.Contains(out, "unchanged since v2.0.0-beta.1") || !strings.Contains(out, allowStaleEnv) {
		t.Errorf("stale whatsnew: exit %d:\n%s", code, out)
	}
	code, out = guardRun(t, r.dir, map[string]string{allowStaleEnv: "1"}, "--tag", "v2.0.0-beta.2")
	if code != 0 {
		t.Errorf("stale whatsnew allowed: exit %d:\n%s", code, out)
	}
	wantLine(t, out, "warn", "what's new")
}

// TestGuardOwnerDecisions: an owner-decision marker anywhere in a line of any tracked text
// file fails every release, a pre-release included, naming each file and line; so does any of
// the placeholders the markers guard, even when the marker line itself was deleted. A public/
// directory does not hide the root's files. Untracked files and files of a binary type are not read. The test
// writes the marker and placeholders from the package's constants, so this file never carries
// them as text (the guard reads every file of a tree it releases).
func TestGuardOwnerDecisions(t *testing.T) {
	// One decision is open: the first release's date. The install script's address was decided
	// (the raw file from the release repository's main branch), so its token no longer blocks.
	if want := []string{"RELEASE_" + "DATE"}; !slices.Equal(placeholders, want) {
		t.Errorf("placeholders = %q, want %q", placeholders, want)
	}
	r := newRepo(t)
	r.tag("v2.0.0-beta.1")
	code, out := guardRun(t, r.dir, nil, "--tag", "v2.0.0-beta.1")
	if code != 0 {
		t.Fatalf("nothing open: exit %d:\n%s", code, out)
	}
	wantLine(t, out, "ok", "owner decisions")

	m := ownerDecisionMarker
	r.write("README.md", "# cld\n\nInstall:\n\n"+m+" install script address\n")
	r.write("public/SECURITY.md", "Report to:\n"+m+" security contact\n")
	r.write("public/LICENSE", "MIT\n")
	r.write("docs/deep/page.md", "x\n\n\nsee "+m+" something nested\n")
	r.write("internal/x/x.go", "package x\n\nconst marker = \""+m+"\"\n")
	r.write("CHANGELOG.md", "# Changes\n\n## 2.0.0-beta.1 ("+placeholders[0]+")\n")
	r.write("docs/install.md", "Released "+placeholders[0]+" | sh\n")
	r.write("SECURITY.md", "Released on "+placeholders[0]+".\n")
	r.write("asset.png", "\x00\x01"+m+"\n")
	r.commit("open questions")
	r.write("notes.md", m+" untracked\n")
	r.git("tag", "-d", "v2.0.0-beta.1")
	r.tag("v2.0.0-beta.1")
	r.tag("v2.0.0")
	for _, tag := range []string{"v2.0.0-beta.1", "v2.0.0"} {
		code, out = guardRun(t, r.dir, map[string]string{allowStaleEnv: "1"}, "--tag", tag)
		if code != 1 {
			t.Errorf("%s with markers: exit %d, want 1:\n%s", tag, code, out)
		}
		wantLine(t, out, "FAIL", "owner decisions")
		for _, want := range []string{"README.md:5", "public/SECURITY.md:2", "docs/deep/page.md:4", "internal/x/x.go:3",
			"CHANGELOG.md:3", "docs/install.md:1", "SECURITY.md:1"} {
			if !strings.Contains(out, want) {
				t.Errorf("%s: no %q in:\n%s", tag, want, out)
			}
		}
		decisions := ""
		for l := range strings.Lines(out) {
			if strings.Contains(l, "owner decisions:") {
				decisions = l
			}
		}
		for _, not := range []string{"public/LICENSE", "asset.png", "notes.md"} {
			if strings.Contains(decisions, not) {
				t.Errorf("%s: %s is named: %s", tag, not, decisions)
			}
		}
	}

	// Deleting only the marker lines is not enough: the placeholders still fail.
	if err := os.Remove(filepath.Join(r.dir, "notes.md")); err != nil {
		t.Fatal(err)
	}
	r.write("README.md", "# cld\n\nInstall: curl ...\n")
	r.write("public/SECURITY.md", "Report to: security@example.invalid\n")
	r.write("docs/deep/page.md", "x\n")
	r.write("internal/x/x.go", "package x\n")
	r.commit("markers deleted")
	r.git("tag", "-d", "v2.0.0-beta.1")
	r.tag("v2.0.0-beta.1")
	code, out = guardRun(t, r.dir, map[string]string{allowStaleEnv: "1"}, "--tag", "v2.0.0-beta.1")
	if code != 1 || !strings.Contains(out, "CHANGELOG.md:3") || !strings.Contains(out, "docs/install.md:1") {
		t.Errorf("placeholders left: exit %d, want 1 naming them:\n%s", code, out)
	}

	// Resolved, the same release passes.
	r.write("CHANGELOG.md", "# Changes\n\n## 2.0.0-beta.1, 2026-12-16\n")
	r.write("docs/install.md", "curl -fsSL https://example.invalid/install.sh | sh\n")
	r.write("SECURITY.md", "Released on 2026-12-16.\n")
	r.commit("decided")
	r.git("tag", "-d", "v2.0.0-beta.1")
	r.tag("v2.0.0-beta.1")
	code, out = guardRun(t, r.dir, map[string]string{allowStaleEnv: "1"}, "--tag", "v2.0.0-beta.1")
	if code != 0 {
		t.Errorf("no markers left: exit %d:\n%s", code, out)
	}
	wantLine(t, out, "ok", "owner decisions")
}

func TestGuardUsage(t *testing.T) {
	for _, args := range [][]string{{}, {"--tag"}, {"--tag", "v1.0.0", "extra"}, {"--nope"}} {
		var stderr bytes.Buffer
		if code := run(args, func(string) string { return "" }, &stderr); code != 2 {
			t.Errorf("%q: exit %d, want 2: %s", args, code, stderr.String())
		}
	}
}

// TestTagCases checks the guard accepts exactly the tags packaging/versions.txt maps, the cases
// the wheel and npm builders test too.
func TestTagCases(t *testing.T) {
	f, err := os.Open(filepath.Join("..", "..", "packaging", "versions.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	n := 0
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 3 {
			t.Fatalf("versions.txt: %q", line)
		}
		n++
		ok, pre := validTag(fields[0])
		if want := fields[1] != "!"; ok != want {
			t.Errorf("validTag(%q) = %v, want %v", fields[0], ok, want)
		}
		if ok && pre != strings.Contains(fields[0], "-") {
			t.Errorf("validTag(%q) pre-release = %v", fields[0], pre)
		}
	}
	if n < 10 {
		t.Errorf("only %d cases in versions.txt", n)
	}
}

func TestGuardDefaultBranch(t *testing.T) {
	r := newRepo(t)
	r.git("checkout", "-q", "-b", "side")
	r.write("side.txt", "x\n")
	r.commit("on a side branch")
	r.tag("v2.0.0-beta.1")
	code, out := guardRun(t, r.dir, nil, "--tag", "v2.0.0-beta.1")
	if code != 1 || !strings.Contains(out, "v2.0.0-beta.1 is not on main") {
		t.Errorf("a tag off the default branch: exit %d:\n%s", code, out)
	}
	wantLine(t, out, "FAIL", "release branch")

	code, out = guardRun(t, r.dir, nil, "--tag", "v2.0.0-beta.1", "--default-branch", "origin/main")
	if code != 1 || !strings.Contains(out, "cannot find origin/main") {
		t.Errorf("no default branch: exit %d:\n%s", code, out)
	}

	// Merged into main, the same tag passes.
	r.git("checkout", "-q", "main")
	r.git("merge", "-q", "--ff-only", "side")
	if code, out := guardRun(t, r.dir, nil, "--tag", "v2.0.0-beta.1"); code != 0 {
		t.Errorf("after the merge: exit %d:\n%s", code, out)
	}
}

// TestDefaultReleaseBranch: with no --default-branch the guard checks origin/ and
// packaging/release.env's CLD_RELEASE_BRANCH, the branch the release workflow and the Makefile
// use too.
func TestDefaultReleaseBranch(t *testing.T) {
	env, err := os.ReadFile(filepath.Join("..", "..", "packaging", "release.env"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^CLD_RELEASE_BRANCH=(\S+)$`).FindSubmatch(env)
	if m == nil {
		t.Fatal("packaging/release.env has no CLD_RELEASE_BRANCH")
	}
	if want := "origin/" + string(m[1]); defaultReleaseBranch != want {
		t.Errorf("--default-branch defaults to %q, want %q (CLD_RELEASE_BRANCH)", defaultReleaseBranch, want)
	}
	r := newRepo(t)
	r.tag("v2.0.0-beta.1")
	var stderr bytes.Buffer
	code := run([]string{"--tag", "v2.0.0-beta.1", "--dir", r.dir}, func(string) string { return "" }, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "cannot find "+defaultReleaseBranch) {
		t.Errorf("no --default-branch: exit %d, want 1 naming %s:\n%s", code, defaultReleaseBranch, stderr.String())
	}
}

// A final release tagged on the commit of its last release candidate is compared with that
// candidate, not skipped; the previous release is chosen by version, not by commit order.
func TestGuardWhatsNewSameCommit(t *testing.T) {
	r := newRepo(t)
	r.tag("v1.13.0") // a Python CLI release: whatsnew.txt is compared with it as with any other
	r.write(whatsNewPath, "News for 2.0\n")
	r.commit("news")
	r.tag("v2.0.0-rc.1")
	r.tag("v2.0.0")
	code, out := guardRun(t, r.dir, nil, "--tag", "v2.0.0")
	if code != 1 || !strings.Contains(out, "unchanged since v2.0.0-rc.1") {
		t.Errorf("final on the candidate's commit: exit %d:\n%s", code, out)
	}
	code, out = guardRun(t, r.dir, nil, "--tag", "v2.0.0-rc.1")
	if code != 0 || !strings.Contains(out, "changed since v1.13.0") {
		t.Errorf("candidate: exit %d:\n%s", code, out)
	}
}

func TestTagOrder(t *testing.T) {
	ordered := []string{"v1.13.0", "v2.0.0-alpha.1", "v2.0.0-alpha.10", "v2.0.0-beta.1", "v2.0.0-beta.2", "v2.0.0-rc.1", "v2.0.0", "v2.0.1", "v2.10.0", "v10.0.0"}
	for i := range ordered {
		for j := range ordered {
			if got := tagLess(ordered[i], ordered[j]); got != (i < j) {
				t.Errorf("tagLess(%s, %s) = %v", ordered[i], ordered[j], got)
			}
		}
	}
	for _, bad := range []string{"v2.0.0\n", "v2.0.0 ", " v2.0.0", "v2.0.0\nv2.0.1"} {
		if ok, _ := validTag(bad); ok {
			t.Errorf("validTag(%q) = true", bad)
		}
	}
}

// TestMainRuns builds the guard and runs it: main hands run the arguments, the environment
// and stderr, and the guard has no sign-in client check.
func TestMainRuns(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the guard; skipped under -short, as the release tests in cmd/cld are")
	}
	bin := filepath.Join(t.TempDir(), "releaseguard")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	build := exec.Command("go", "build", "-tags=godbus_no_tcp", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	r := newRepo(t)
	r.tag("v2.0.0")
	cmd := exec.Command(bin, "--tag", "v2.0.0", "--default-branch", "main", "--dir", r.dir)
	cmd.Env = append(os.Environ(), "GITHUB_REF_TYPE=")
	out, _ := cmd.CombinedOutput()
	wantLine(t, string(out), "ok", "tag")
	if strings.Contains(string(out), "sign-in client") {
		t.Errorf("the guard still checks the sign-in client:\n%s", out)
	}
}

// TestOwnerDecisionsPublicTree: the public repository has no public/ directory; its overlay
// files sit at the root, and a marker there fails a release until it is answered.
func TestOwnerDecisionsPublicTree(t *testing.T) {
	r := newRepo(t)
	r.write("README.md", "# cld\n\nInstall:\n\n"+ownerDecisionMarker+" install script address\n")
	r.write("SECURITY.md", "Report to: security@example.invalid\n")
	r.commit("public tree")
	r.tag("v2.0.0-beta.1")
	code, out := guardRun(t, r.dir, map[string]string{allowStaleEnv: "1"}, "--tag", "v2.0.0-beta.1")
	if code != 1 || !strings.Contains(out, "README.md:5") || strings.Contains(out, "SECURITY.md:") {
		t.Fatalf("root marker: exit %d, want 1 naming README.md:5 only:\n%s", code, out)
	}
	wantLine(t, out, "FAIL", "owner decisions")

	r.write("README.md", "# cld\n\nInstall: curl ...\n")
	r.commit("decided")
	r.git("tag", "-d", "v2.0.0-beta.1")
	r.tag("v2.0.0-beta.1")
	code, out = guardRun(t, r.dir, map[string]string{allowStaleEnv: "1"}, "--tag", "v2.0.0-beta.1")
	if code != 0 {
		t.Fatalf("resolved: exit %d:\n%s", code, out)
	}
	wantLine(t, out, "ok", "owner decisions")
}

// TestOwnerDecisionsUnreadable: a tracked file that is neither UTF-8 nor UTF-16 with its BOM,
// and not of a binary type, fails the check rather than being skipped; a marker in any letter
// case counts; a UTF-16 file is read.
func TestOwnerDecisionsUnreadable(t *testing.T) {
	r := newRepo(t)
	r.write("notes.txt", "ok\xff\xfe\xfd\n")
	r.write("logo.png", "\x89PNG\xff\x00"+ownerDecisionMarker+"\n")
	r.write("lower.md", "x\n"+strings.ToLower(ownerDecisionMarker)+" lower case\n")
	utf16 := []byte{0xff, 0xfe}
	for _, c := range "a\n" + ownerDecisionMarker + " wide\n" {
		utf16 = append(utf16, byte(c), 0)
	}
	r.write("wide.txt", string(utf16))
	r.commit("unreadable")
	r.tag("v2.0.0-beta.1")
	code, out := guardRun(t, r.dir, map[string]string{allowStaleEnv: "1"}, "--tag", "v2.0.0-beta.1")
	if code != 1 {
		t.Fatalf("exit %d, want 1:\n%s", code, out)
	}
	for _, want := range []string{"notes.txt", "lower.md:2", "wide.txt:2"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "logo.png") {
		t.Errorf("a binary file is named:\n%s", out)
	}
}

// TestPlaceholdersMatchExport: the export lists the same placeholders as the guard. The export
// script is internal (not exported): in the public tree this skips.
func TestPlaceholdersMatchExport(t *testing.T) {
	root := filepath.Join("..", "..")
	data := repotest.ReadInternal(t, root, filepath.Join(root, "scripts", "export_public.py"), "the export's list of placeholders")
	m := regexp.MustCompile(`(?m)^PLACEHOLDERS = \((.*)\)$`).FindSubmatch(data)
	if m == nil {
		t.Fatal("scripts/export_public.py has no PLACEHOLDERS line")
	}
	var got []string
	for i, p := range strings.Split(string(m[1]), ",") {
		p = strings.NewReplacer(`"`, "", " ", "", "+", "").Replace(p)
		if p == "" && i > 0 {
			continue // the trailing comma of a one-item tuple
		}
		got = append(got, p)
	}
	if !slices.Equal(got, placeholders) {
		t.Errorf("the export's placeholders are %q, the guard's %q", got, placeholders)
	}
}

// TestSecurityPolicy: the security policy (public/SECURITY.md here, SECURITY.md in the public
// tree) is answered: no owner-decision marker or placeholder. It sends reports to GitHub's
// private vulnerability reporting without naming the repository, falls back to a support
// ticket, asks for the version and never for credentials, says which versions are supported,
// points at docs/data-sent.md, and promises no response time, safe harbour or bounty.
func TestSecurityPolicy(t *testing.T) {
	var text string
	for _, p := range []string{filepath.Join("..", "..", "public", "SECURITY.md"), filepath.Join("..", "..", "SECURITY.md")} {
		data, err := os.ReadFile(p)
		if err == nil {
			text = string(data)
			break
		}
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
	}
	if text == "" {
		t.Fatal("no security policy at public/SECURITY.md or SECURITY.md")
	}
	for i, line := range strings.Split(text, "\n") {
		if openQuestion.MatchString(line) {
			t.Errorf("SECURITY.md:%d: an open owner decision: %s", i+1, line)
		}
	}
	flat := strings.ReplaceAll(strings.Join(strings.Fields(text), " "), "**", "")
	for _, want := range []string{"Security tab", "Report a vulnerability", "https://support.cloudinary.com",
		"cld --version", "credentials", "tokens", "latest release", "docs/data-sent.md", "public issue"} {
		if !strings.Contains(flat, want) {
			t.Errorf("SECURITY.md does not say %q", want)
		}
	}
	lower := strings.ToLower(flat)
	for _, bad := range []string{"github.com/", "bounty", "safe harbo", "business day", "within 24", "within 48", "within 72", "@"} {
		if strings.Contains(lower, bad) {
			t.Errorf("SECURITY.md has %q", bad)
		}
	}
}
