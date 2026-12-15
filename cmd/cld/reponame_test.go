package main

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/repotest"
)

// cld 2 is published from a branch (CLD_RELEASE_BRANCH) of the Python CLI's repository; it was
// once to be published from a separate beta repository. The repository's name is written in as
// few places as possible, and each place outside packaging/release.env is checked against that
// file (TestReleaseParameters), so a change of repository is one edit there plus the places below.
//
// repoNameRE matches the release repository's name and the former beta repository's
// (owner/name, and the bare beta name, as trusted publishers take it), so neither creeps back. The pattern is built in
// pieces so this file does not name either repository itself.
var repoNameRE = regexp.MustCompile(regexp.QuoteMeta("cloudinary/"+"cloudinary-cli") + `(?:-v2)?|` + regexp.QuoteMeta("cloudinary-cli"+"-v2"))

// modulePathRE is the Go module path. It ends in /v2 and is the GA repository's, so it does not
// change at GA; it is not a use of the repository name.
var modulePathRE = regexp.MustCompile(regexp.QuoteMeta("github.com/cloudinary/"+"cloudinary-cli/v2") + `\b`)

// repoNameUses is every public file allowed to name either repository, with how many times. The
// internal files allowed to are listed in repoNameInternalUses, which the export leaves out.
var repoNameUses = map[string]int{
	// The definitions: one per language that cannot read packaging/release.env.
	"packaging/release.env":          1, // CLD_RELEASE_REPO: the shell, Python and the workflow read it
	"internal/core/clierr/clierr.go": 1, // IssuesURL, checked against release.env
	"scripts/install.sh":             1, // DEFAULT_FROM, checked against release.env
	".goreleaser.yaml":               1, // the global env's default, checked against release.env
	// Their documented uses.
	"public/README.md":                  2, // the install address, the issues link
	"testdata/errors/json.golden":       1, // cld errors' output: IssuesURL
	"testdata/errors/ndjson.golden":     1,
	"testdata/errors/table.golden":      1,
	"testdata/contracts/error-codes.md": 1, // the spec's error table, with IssuesURL
}

// repoNameInternalUses lists the internal files allowed to name either repository: lines of
// "<path> <count>", with # comments. It is read in the internal repository only.
const repoNameInternalUses = "scripts/repo-name-uses.txt"

// repoFiles lists the repository's files, relative to root: git's tracked and untracked files
// that are not ignored when root is a git checkout, every file otherwise (an export).
func repoFiles(t *testing.T, root string) []string {
	t.Helper()
	if _, err := os.Stat(filepath.Join(root, ".git")); err == nil {
		out, err := exec.Command("git", "-C", root, "ls-files", "-z", "--cached", "--others", "--exclude-standard").Output()
		if err != nil {
			t.Fatalf("git ls-files: %v", err)
		}
		var files []string
		for _, f := range strings.Split(string(out), "\x00") {
			if f != "" {
				files = append(files, f)
			}
		}
		return files
	}
	var files []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "bin", "dist", "completions", "__pycache__":
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// repoNameCount counts the repository names in data, the module path left out.
func repoNameCount(data []byte) int {
	return len(repoNameRE.FindAllIndex(modulePathRE.ReplaceAll(data, nil), -1))
}

// TestRepositoryNameUses fails when either repository's name appears outside the definitions
// and their documented uses listed in repoNameUses, or a listed file names it a different number
// of times.
func TestRepositoryNameUses(t *testing.T) {
	root := filepath.Join("..", "..")
	uses := map[string]int{}
	for f, n := range repoNameUses {
		uses[f] = n
	}
	if repotest.Internal(root) {
		data := repotest.ReadInternal(t, root, filepath.Join(root, repoNameInternalUses), "the internal files that name the repository")
		for _, line := range strings.Split(string(data), "\n") {
			line, _, _ = strings.Cut(line, "#")
			f := strings.Fields(line)
			if len(f) == 0 {
				continue
			}
			n, err := strconv.Atoi(f[len(f)-1])
			if len(f) != 2 || err != nil {
				t.Fatalf("%s: not <path> <count>: %q", repoNameInternalUses, line)
			}
			uses[f[0]] = n
		}
	} else {
		uses["README.md"] = uses["public/README.md"] // the export's overlay puts it there
	}
	seen := map[string]bool{}
	for _, f := range repoFiles(t, root) {
		p := filepath.Join(root, filepath.FromSlash(f))
		if st, err := os.Stat(p); err != nil || !st.Mode().IsRegular() {
			continue // deleted in the working tree, or a submodule
		}
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		n := repoNameCount(data)
		want, listed := uses[f]
		if listed {
			seen[f] = true
		}
		if n != want {
			if listed {
				t.Errorf("%s names the repository %d times, want %d: update repoNameUses only for a documented use", f, n, want)
			} else {
				t.Errorf("%s names the repository %d times: derive it from CLD_RELEASE_REPO (packaging/release.env) or clierr.IssuesURL instead", f, n)
			}
		}
	}
	// The definitions are in both trees; README.md is the public one only there.
	for _, f := range []string{"packaging/release.env", "internal/core/clierr/clierr.go", "scripts/install.sh", ".goreleaser.yaml"} {
		if !seen[f] {
			t.Errorf("%s was not read", f)
		}
	}
}

// TestRepositoryNamePattern checks what the scan counts: both names, and not the module path.
func TestRepositoryNamePattern(t *testing.T) {
	beta, ga := "cloudinary/"+"cloudinary-cli"+"-v2", "cloudinary/"+"cloudinary-cli"
	mod := "github.com/" + ga + "/v2"
	for _, c := range []struct {
		text string
		n    int
	}{
		{"https://github.com/" + beta + "/issues", 1},
		{"https://github.com/" + ga + "/issues", 1},
		{"Repository name: `" + "cloudinary-cli" + "-v2`", 1},
		{`import "` + mod + `/internal/cli"`, 0},
		{"module " + mod + "\n", 0},
		{"-X " + mod + "/internal/version.Version=", 0},
		{"github.com/" + ga + "/internal/cli", 1}, // the module path before /v2
		{"github.com/" + ga + "/v20", 1},
		{"pip install cloudinary-cli", 0},
		{beta + " and " + ga, 2},
	} {
		if got := repoNameCount([]byte(c.text)); got != c.n {
			t.Errorf("%q: %d names, want %d", c.text, got, c.n)
		}
	}
	if !slices.Contains(repoFiles(t, filepath.Join("..", "..")), "go.mod") {
		t.Error("the file list has no go.mod")
	}
}
