package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// publicWorkflow returns one of the public repository's workflows, by file name:
// public/.github/workflows/<name> here, .github/workflows/<name> in the public tree, where the
// export's overlay puts it.
func publicWorkflow(t *testing.T, name string) string {
	t.Helper()
	for _, p := range []string{
		filepath.Join("..", "..", "public", ".github", "workflows", name),
		filepath.Join("..", "..", ".github", "workflows", name),
	} {
		data, err := os.ReadFile(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	t.Fatalf("no workflow at public/.github/workflows/%s or .github/workflows/%s", name, name)
	return ""
}

// ciWorkflow returns the public repository's CI workflow.
func ciWorkflow(t *testing.T) string {
	t.Helper()
	return publicWorkflow(t, "ci.yml")
}

// TestCIWorkflow: the public CI reads the code and nothing else. Its default permissions are
// contents: read and no job asks for more; it uses no secret and publishes nothing; it runs on
// pushes to the release branch (CLD_RELEASE_BRANCH in packaging/release.env) and on pull requests, never pull_request_target; every action is pinned by a
// full commit SHA with its version in a comment; and it runs the checks: build, vet, lint, the
// race-enabled tests, module verification, the vulnerability scan, the Python tests and the
// end-to-end harness.
func TestCIWorkflow(t *testing.T) {
	wf := ciWorkflow(t)
	var active []string // the lines that are not comments
	for _, l := range strings.Split(wf, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(l), "#") {
			active = append(active, l)
		}
	}
	code := strings.Join(active, "\n")
	if !strings.Contains(code, "\npermissions:\n  contents: read\n") {
		t.Error("the default permissions are not contents: read")
	}
	if n := strings.Count(code, "permissions:"); n != 1 {
		t.Errorf("%d permissions blocks, want the one default", n)
	}
	for _, bad := range []string{"secrets.", "pull_request_target", "workflow_run", "id-token", ": write",
		"goreleaser", "git push", "gh release", "npm publish", "twine", "attest"} {
		if strings.Contains(code, bad) {
			t.Errorf("the workflow has %q", bad)
		}
	}
	branch := releaseParams(t)["CLD_RELEASE_BRANCH"]
	if branch == "" {
		t.Fatal("packaging/release.env has no CLD_RELEASE_BRANCH")
	}
	if !regexp.MustCompile(`(?m)^on:\n  push:\n    branches: \[` + regexp.QuoteMeta(branch) + `\]\n  pull_request:\n\n`).MatchString(code) {
		t.Errorf("the triggers are not a push to %s (CLD_RELEASE_BRANCH) and pull requests", branch)
	}
	uses := regexp.MustCompile(`(?m)^\s+(?:- )?uses: (.*)$`).FindAllStringSubmatch(code, -1)
	if len(uses) == 0 {
		t.Fatal("no actions")
	}
	pinned := regexp.MustCompile(`^[a-z0-9-]+/[a-z0-9-]+@[0-9a-f]{40} # v[0-9]+\.[0-9]+\.[0-9]+$`)
	for _, u := range uses {
		if !pinned.MatchString(u[1]) {
			t.Errorf("action %q is not pinned by a full commit SHA with its version", u[1])
		}
	}
	for _, step := range []string{
		"go build -tags \"$GOTAGS\"", "go vet -tags \"$GOTAGS\" ./...", "golangci-lint\" run --build-tags \"$GOTAGS\"",
		"go test -tags \"$GOTAGS\" -race ./...", "go mod verify", "govulncheck@\"$GOVULNCHECK_VERSION\"",
		"python3 -m py_compile", "python3 packaging/test_sha512sums.py", "python3 scripts/verify.py",
	} {
		if !strings.Contains(code, step) {
			t.Errorf("the workflow does not run %s", step)
		}
	}
	// The Go tests run with CLD_REQUIRE_PYYAML=1, after a step that makes PyYAML importable, so
	// TestYAMLSubsetMatchesPyYAML runs rather than skips.
	if !regexp.MustCompile(`(?m)^      - name: PyYAML\n        run: \|\n(?:          .*\n)+      - name: Test\n        env:\n          CLD_REQUIRE_PYYAML: "1"\n        run: go test -tags "\$GOTAGS" -race \./\.\.\.\n`).MatchString(code) {
		t.Error("the Go tests do not run with CLD_REQUIRE_PYYAML=1 after the PyYAML step")
	}
	if !strings.Contains(code, "python3 -I -c 'import yaml") {
		t.Error("the PyYAML step does not check that PyYAML imports")
	}
	// Read as a tree: every checkout keeps no credentials, and no step overrides its shell or
	// ignores its failure.
	tree := mustYAML(t, "ci.yml", wf)
	checkouts := 0
	for _, job := range ykeys(tree, "jobs") {
		if v, _ := yget(tree, "jobs", job, "continue-on-error"); v != nil {
			t.Errorf("job %s: continue-on-error", job)
		}
		steps, _ := yget(tree, "jobs", job, "steps")
		list, _ := steps.([]any)
		for _, st := range list {
			for _, k := range ykeys(st) {
				if !slices.Contains([]string{"name", "id", "uses", "with", "env", "run", "shell", "if"}, k) {
					t.Errorf("job %s, %s: step key %q", job, stepID(st), k)
				}
			}
			// A step may name bash (the Windows runner's default is PowerShell) and may run only
			// after a failure, to print more; nothing else.
			if sh := ystr(st, "shell"); sh != "" && sh != "bash" {
				t.Errorf("job %s, %s: shell %q", job, stepID(st), sh)
			}
			if cond := ystr(st, "if"); cond != "" && cond != "failure()" {
				t.Errorf("job %s, %s: if %q", job, stepID(st), cond)
			}
			if strings.HasPrefix(ystr(st, "uses"), "actions/checkout@") {
				checkouts++
				if ystr(st, "with", "persist-credentials") != "false" {
					t.Errorf("job %s: the checkout keeps credentials", job)
				}
			}
		}
	}
	if checkouts != 5 {
		t.Errorf("%d checkouts, want 5 (go, python, harness, macos, windows)", checkouts)
	}
	checkPlatformJobs(t, tree)
	// The Makefile's scanner version is the workflow's.
	mk, err := os.ReadFile(filepath.Join("..", "..", "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^GOVULNCHECK_VERSION := (\S+)$`).FindSubmatch(mk)
	if m == nil || !strings.Contains(code, "GOVULNCHECK_VERSION: "+string(m[1])+"\n") {
		t.Errorf("GOVULNCHECK_VERSION differs from the Makefile's (%s)", m)
	}
}

// checkPlatformJobs: the macOS and Windows jobs run on pull requests only (job-level
// condition; the workflow keeps its push trigger, so the Linux jobs still run on pushes to
// main), on the hosted runners, and build, vet and test with the same tags; they print the
// toolchain first and re-run failing packages verbosely; every Windows step names bash and
// none runs make. The Linux jobs have no condition.
func checkPlatformJobs(t *testing.T, tree any) {
	t.Helper()
	const prOnly = "github.event_name == 'pull_request'"
	runsOn := map[string]string{"go": "ubuntu-24.04", "python": "ubuntu-24.04", "harness": "ubuntu-24.04",
		"macos": "macos-latest", "windows": "windows-latest"}
	if got := ykeys(tree, "jobs"); !slices.Equal(got, []string{"go", "python", "harness", "macos", "windows"}) {
		t.Errorf("jobs %v", got)
	}
	for job, want := range runsOn {
		if got := ystr(tree, "jobs", job, "runs-on"); got != want {
			t.Errorf("job %s runs on %q, want %q", job, got, want)
		}
		cond := ystr(tree, "jobs", job, "if")
		switch {
		case (job == "macos" || job == "windows") && cond != prOnly:
			t.Errorf("job %s: if %q, want %q", job, cond, prOnly)
		case job != "macos" && job != "windows" && cond != "":
			t.Errorf("job %s: if %q, want none (it runs on pushes to main too)", job, cond)
		}
		if v, _ := yget(tree, "jobs", job, "strategy"); v != nil {
			t.Errorf("job %s: a strategy (a matrix's fail-fast would cancel the other platform)", job)
		}
	}
	for _, job := range []string{"macos", "windows"} {
		steps, _ := yget(tree, "jobs", job, "steps")
		list, _ := steps.([]any)
		var runs []string
		for _, st := range list {
			r := ystr(st, "run")
			runs = append(runs, r)
			if ystr(st, "uses") == "" && ystr(st, "shell") != "bash" {
				t.Errorf("job %s, %s: does not name bash", job, stepID(st))
			}
			if strings.Contains(r, "make ") {
				t.Errorf("job %s, %s: runs make", job, stepID(st))
			}
		}
		all := strings.Join(runs, "\n")
		// The exact test commands: macOS with -race and go test's default timeout; Windows without
		// -race (it needs cgo there) and with 20 minutes, since the reproducible cold release build
		// alone takes minutes on Windows.
		tests := []string{"go test -tags \"$GOTAGS\" -race -count=1 ./... 2>&1 | tee \"$RUNNER_TEMP/go-test.log\"",
			"go test -tags \"$GOTAGS\" -count=1 -v $pkgs || true"}
		if job == "windows" {
			tests = []string{"go test -tags \"$GOTAGS\" -count=1 -timeout 20m ./... 2>&1 | tee \"$RUNNER_TEMP/go-test.log\"",
				"go test -tags \"$GOTAGS\" -count=1 -timeout 20m -v $pkgs || true"}
		}
		for _, want := range append(tests, "go env", "bash --version", "CGO_ENABLED=0 go build -tags \"$GOTAGS\"",
			"go vet -tags \"$GOTAGS\" ./...", "packaging/test_sha512sums.py", "py_compile") {
			if !strings.Contains(all, want) {
				t.Errorf("job %s does not run %s", job, want)
			}
		}
		for _, line := range strings.Split(all, "\n") {
			if line = strings.TrimSpace(line); strings.HasPrefix(line, "go test ") && !slices.Contains(tests, line) {
				t.Errorf("job %s runs %q, not one of the pinned test commands %q", job, line, tests)
			}
		}
		// The built binary is run once, to show it starts: with the --version flag. cld has no
		// version subcommand, and a job that runs one fails before any test.
		if !strings.Contains(all, "\" --version") || strings.Contains(all, "\" version") {
			t.Errorf("job %s must run the built binary with --version, not a version subcommand", job)
		}
		if !strings.Contains(all, "[ -f \"$RUNNER_TEMP/go-test.log\" ] || exit 0") {
			t.Errorf("job %s: the step that repeats failing packages must do nothing when the tests never ran", job)
		}
		if (job == "windows") == strings.Contains(all, "-race") {
			t.Errorf("job %s: -race where it should not be, or missing", job)
		}
	}
}
