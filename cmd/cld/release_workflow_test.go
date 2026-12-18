package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// The release workflow, read as a tree (yamlsubset_test.go). These tests pin its structure
// exactly, so that a change to a trigger, a permission, an environment, a job's condition or
// dependencies, or a step added, removed, reordered or made conditional fails a test; and they
// run the shell of the steps whose behaviour matters, with good and bad inputs, against local
// stand-ins for git, gh, npm and PyPI.

func releaseTree(t *testing.T) any {
	t.Helper()
	return mustYAML(t, "release.yml", releaseWorkflow(t))
}

// wfSteps returns a job's steps.
func wfSteps(t *testing.T, wf any, job string) []any {
	t.Helper()
	v, ok := yget(wf, "jobs", job, "steps")
	steps, isList := v.([]any)
	if !ok || !isList {
		t.Fatalf("job %s has no steps", job)
	}
	return steps
}

// wfStep returns a job's step by name.
func wfStep(t *testing.T, wf any, job, name string) any {
	t.Helper()
	for _, s := range wfSteps(t, wf, job) {
		if ystr(s, "name") == name {
			return s
		}
	}
	t.Fatalf("job %s has no step %q", job, name)
	return nil
}

// The whole workflow but its jobs, flattened.
var wantReleaseTop = []string{
	"concurrency.cancel-in-progress=false",
	"concurrency.group=release-${{ github.ref }}",
	`env.TAG_PATTERN=^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(alpha|beta|rc)\.(0|[1-9][0-9]*))?$`,
	"env.UNSIGNED_MACOS_EFFECT=If you download a macOS archive with a web browser, macOS refuses to open cld and says Apple could not verify it; you can allow it in System Settings, Privacy & Security, Open Anyway. The install script, pip and npm do not mark the file as downloaded, so macOS runs it without that prompt. There is no Homebrew cask for this release.",
	"env.UNSIGNED_MACOS_NOTICE=" + unsignedNotice,
	"name=release",
	"on.push.tags[0]=v*",
	"on.workflow_dispatch.inputs.tag.default=v2.0.0-beta.1",
	"on.workflow_dispatch.inputs.tag.description=Dry run on a branch: the version the wheels and npm packages claim (the binaries are a snapshot)",
	"on.workflow_dispatch.inputs.tag.required=true",
	"permissions={}",
}

const unsignedNotice = "The macOS binaries of this release are not signed or notarised by Apple."

// pypiTokenSecret is the secret holding the PyPI API token the pypi job publishes with.
const pypiTokenSecret = "PYPI_API_TOKEN"

// npmTokenSecret is the secret holding the npm API token the npm job publishes with. Only its
// two steps that run npm publish or npm dist-tag receive it, as npmTokenEnv.
const (
	npmTokenSecret = "SDK_NPM_AUTH_TOKEN"
	npmTokenEnv    = "NODE_AUTH_TOKEN"
)

// Each job, but its steps, flattened: its condition, dependencies, environment, permissions,
// timeout, outputs and environment variables, exactly.
const (
	tagRef  = "if=startsWith(github.ref, 'refs/tags/v')"
	tagPush = "if=github.event_name == 'push' && startsWith(github.ref, 'refs/tags/v')"
)

var wantReleaseJobs = map[string][]string{
	"gates": {"name=Gates", "permissions.contents=read", "runs-on=ubuntu-24.04", "timeout-minutes=90"},
	"build": {"env.CLD_ALLOW_INTERNAL_README=${{ vars.CLD_ALLOW_INTERNAL_README }}", "env.CLD_ALLOW_STALE_WHATSNEW=${{ vars.CLD_ALLOW_STALE_WHATSNEW }}",
		"env.GORELEASER_CURRENT_TAG=${{ github.ref_name }}",
		"env.TAG=${{ github.ref_name }}", tagRef, "name=Build and test (unsigned, no secrets)", "needs=gates",
		"permissions.contents=read", "runs-on=ubuntu-24.04", "timeout-minutes=60"},
	"sign": {"env.GORELEASER_CURRENT_TAG=${{ github.ref_name }}", "environment.name=signing", tagRef,
		"name=Sign and notarise (no repository code runs)", "needs=build", "outputs.signed=${{ steps.signing.outputs.signed }}",
		"permissions.contents=read", "runs-on=ubuntu-24.04", "timeout-minutes=60"},
	"packages": {"env.CLD_ALLOW_INTERNAL_README=${{ vars.CLD_ALLOW_INTERNAL_README }}", "env.TAG=${{ github.ref_name }}", tagRef,
		"name=Check notarisation, build and test the packages (no secrets)", "needs=sign", "outputs.notarised=${{ steps.notary.outputs.notarised }}",
		"permissions.contents=read", "runs-on=ubuntu-24.04", "timeout-minutes=45"},
	"attest": {tagPush, "name=Attest build provenance", "needs[0]=sign", "needs[1]=packages", "permissions.attestations=write",
		"permissions.contents=read", "permissions.id-token=write", "runs-on=ubuntu-24.04", "timeout-minutes=15"},
	"draft": {"env.GH_TOKEN=${{ github.token }}", "env.SIGNED=${{ needs.sign.outputs.signed }}", "env.TAG=${{ github.ref_name }}",
		"environment.name=release", tagPush, "name=Draft the GitHub release", "needs[0]=sign", "needs[1]=attest",
		"permissions.contents=write", "runs-on=ubuntu-24.04", "timeout-minutes=15"},
	"pypi": {"env.TAG=${{ github.ref_name }}", "environment.name=pypi", "environment.url=https://pypi.org/project/cloudinary-cli/",
		tagPush + " && vars.CLD_PUBLISH_PYPI == 'true'", "name=Publish to PyPI", "needs[0]=draft", "needs[1]=packages",
		"permissions.contents=read", "runs-on=ubuntu-24.04", "timeout-minutes=20"},
	"npm": {"env.TAG=${{ github.ref_name }}", "environment.name=npm",
		tagPush + " && vars.CLD_PUBLISH_NPM == 'true'", "name=Publish to npm", "needs[0]=draft", "needs[1]=packages",
		"permissions.contents=read", "permissions.id-token=write", "runs-on=ubuntu-24.04", "timeout-minutes=45"},
	"homebrew": {"env.TAG=${{ github.ref_name }}", "environment.name=homebrew",
		tagPush + " && !contains(github.ref_name, '-') && vars.CLD_PUBLISH_HOMEBREW == 'true' && needs.packages.outputs.notarised == 'true'", "name=Publish the Homebrew cask",
		"needs[0]=draft", "needs[1]=packages", "permissions.contents=read", "runs-on=ubuntu-24.04", "timeout-minutes=15"},
	"dry-run": {"env.TAG=${{ inputs.tag }}", "if=github.event_name == 'workflow_dispatch' && github.ref_type == 'branch'",
		"name=Dry run (builds everything, publishes nothing)", "needs=gates", "permissions.contents=read", "runs-on=ubuntu-24.04", "timeout-minutes=60"},
}

var releaseJobOrder = []string{"gates", "build", "sign", "packages", "attest", "draft", "pypi", "npm", "homebrew", "dry-run"}

// Each job's steps, in order, with their conditions (stepID).
const (
	published    = "The GitHub release must be published first"
	releaseFiles = "The release's files are this run's"
	fetchTag     = "Fetch the annotated tag"
	checkTag     = "Check the tag before make reads it"

	npmScript   = "The registry script is the one this workflow names"
	npmChoose   = "Choose the dist-tag"
	npmPublish  = "Publish, platform packages first, skipping versions already published"
	npmWait     = "Wait until the registry shows this version"
	npmLatest   = "Move latest to this pre-release while there is no final release"
	npmDistTags = "Check the dist-tags"
)

var wantReleaseSteps = map[string][]string{
	"gates": {"uses:actions/checkout", "Check the tag and the repository", "uses:actions/setup-go", "Install golangci-lint", "Check", "Verify"},
	"build": {"uses:actions/checkout", fetchTag, "uses:actions/setup-go", "uses:actions/setup-node", checkTag, "The release branch", "Release guard",
		"Build, unsigned", "Check the release files, and write the SHA-512 checksums", "Build and test the wheels and npm packages",
		"uses:actions/upload-artifact"},
	"sign": {"uses:actions/checkout", fetchTag, "uses:actions/setup-go", "uses:actions/download-artifact",
		"Take the completions from the unsigned build", "Install the SBOM tool", "Whether the signing secrets are set", "Rebuild, sign and notarise",
		"The rebuild is the tested build", "Keep goreleaser's notarisation lines", "Write the SHA-512 checksums", "Collect the signed files",
		"uses:actions/upload-artifact"},
	"packages": {checkTag, "uses:actions/checkout", "uses:actions/setup-node", "uses:actions/download-artifact", "Check signing and notarisation",
		"Build and test the wheels and npm packages from the signed archives", "uses:actions/upload-artifact"},
	"attest": {"uses:actions/download-artifact", "uses:actions/download-artifact", "uses:actions/attest-build-provenance"},
	"draft":  {"uses:actions/download-artifact", "Refuse if a release for the tag exists", "Create the draft release"},
	"pypi": {published, "uses:actions/download-artifact", "uses:actions/download-artifact", releaseFiles,
		"Skip the wheels PyPI has, refuse different ones", "uses:pypa/gh-action-pypi-publish if: steps.pypi.outputs.upload == 'true'"},
	"npm": {published, "uses:actions/setup-node", "uses:actions/download-artifact", "uses:actions/download-artifact", releaseFiles,
		npmScript, npmChoose, npmPublish, npmWait, npmLatest, npmDistTags},
	"homebrew": {published, "uses:actions/checkout", "The tap", "uses:actions/download-artifact", releaseFiles, "The tag is the newest stable release",
		"uses:actions/create-github-app-token", "Push Casks/cld.rb to the tap"},
	"dry-run": {checkTag, "uses:actions/checkout", "uses:actions/setup-go", "uses:actions/setup-node",
		"Snapshot build, cask, wheels and npm packages, with their tests", "Pack the npm packages", "uses:actions/upload-artifact"},
}

// The tag fetch of build and sign: the token as a header for this one command, masked, never
// written to git's configuration.
const wantFetchScript = `auth=$(printf 'x-access-token:%s' "$FETCH_TOKEN" | base64 -w0)
echo "::add-mask::$auth"
git -c "http.$GITHUB_SERVER_URL/.extraheader=AUTHORIZATION: basic $auth" fetch --force --tags origin
`

// TestReleaseWorkflowStructure pins the release workflow's structure; see the file comment.
func TestReleaseWorkflowStructure(t *testing.T) {
	wf := releaseTree(t)
	if got := ykeys(wf); !slices.Equal(got, []string{"name", "on", "permissions", "concurrency", "env", "jobs"}) {
		t.Errorf("top-level keys %q", got)
	}
	var top []string
	for _, l := range yflat(wf) {
		if !strings.HasPrefix(l, "jobs.") {
			top = append(top, l)
		}
	}
	if !slices.Equal(top, wantReleaseTop) {
		t.Errorf("the workflow's triggers, default permissions, concurrency or env differ:\ngot  %q\nwant %q", top, wantReleaseTop)
	}
	if got := ykeys(wf, "jobs"); !slices.Equal(got, releaseJobOrder) {
		t.Fatalf("jobs %q, want %q", got, releaseJobOrder)
	}
	for _, job := range releaseJobOrder {
		jm, _ := yget(wf, "jobs", job)
		var got []string
		for _, l := range yflat(jm) {
			if !strings.HasPrefix(l, "steps[") {
				got = append(got, l)
			}
		}
		want := slices.Clone(wantReleaseJobs[job])
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("job %s: its condition, needs, environment, permissions, timeout, outputs or env differ:\ngot  %q\nwant %q", job, got, want)
		}
		var ids []string
		for _, s := range wfSteps(t, wf, job) {
			ids = append(ids, stepID(s))
		}
		if !slices.Equal(ids, wantReleaseSteps[job]) {
			t.Errorf("job %s: steps\n%q\nwant\n%q", job, ids, wantReleaseSteps[job])
		}
	}

	// Exactly one job is in the signing environment: sign, which runs no repository code.
	for _, job := range releaseJobOrder {
		if (ystr(wf, "jobs", job, "environment", "name") == "signing") != (job == "sign") {
			t.Errorf("job %s: the signing environment is for the sign job alone", job)
		}
	}

	pin := regexp.MustCompile(`^([\w.-]+/[\w.-]+)@[0-9a-f]{40}$`)
	stepKeys := []string{"name", "id", "if", "uses", "with", "env", "run"}
	for _, job := range releaseJobOrder {
		for _, s := range wfSteps(t, wf, job) {
			id := job + ": " + stepID(s)
			for _, k := range ykeys(s) {
				if !slices.Contains(stepKeys, k) {
					t.Errorf("%s: step key %q (no shell, continue-on-error, working-directory or timeout override)", id, k)
				}
			}
			if run := ystr(s, "run"); run != "" {
				if strings.Contains(run, "${{") {
					t.Errorf("%s: an expression inside its run: script", id)
				}
				for _, bad := range []string{"set +e", "set +o", "set -o posix"} {
					if strings.Contains(run, bad) {
						t.Errorf("%s: %q: a failing command must stop the step", id, bad)
					}
				}
				if slices.Contains([]string{"gates", "build", "sign", "packages", "attest", "draft"}, job) && strings.Contains(run, "|| true") {
					t.Errorf("%s: ignores a failure with || true", id)
				}
			}
			uses := ystr(s, "uses")
			if uses == "" {
				continue
			}
			m := pin.FindStringSubmatch(uses)
			if m == nil {
				t.Errorf("%s: %s is not pinned by a full commit SHA", id, uses)
				continue
			}
			with := map[string]string{}
			for _, l := range yflat(func() any { v, _ := yget(s, "with"); return v }()) {
				k, v, _ := strings.Cut(l, "=")
				with[k] = v
			}
			allowed := func(keys ...string) {
				for k := range with {
					if !slices.Contains(keys, k) && !strings.HasPrefix(k, "subject-path") {
						t.Errorf("%s: with.%s", id, k)
					}
				}
			}
			switch m[1] {
			case "actions/checkout":
				allowed("persist-credentials", "fetch-depth", "sparse-checkout", "sparse-checkout-cone-mode")
				if with["persist-credentials"] != "false" {
					t.Errorf("%s: the checkout keeps credentials (persist-credentials: %q)", id, with["persist-credentials"])
				}
			case "actions/setup-go":
				if fmt.Sprint(with) != fmt.Sprint(map[string]string{"cache": "false", "go-version-file": "go.mod"}) {
					t.Errorf("%s: setup-go with %v, want go.mod and cache: false", id, with)
				}
			case "actions/setup-node":
				// Only the npm job's setup-node has a registry-url: with it, setup-node writes the
				// npm configuration file every later step's npm reads, naming NODE_AUTH_TOKEN, which
				// only the job's publish and dist-tag steps set to the token.
				want := map[string]string{"node-version": "24.22.3", "package-manager-cache": "false"}
				if job == "npm" {
					want["registry-url"] = "https://registry.npmjs.org"
				}
				if fmt.Sprint(with) != fmt.Sprint(want) {
					t.Errorf("%s: setup-node with %v, want %v", id, with, want)
				}
			case "actions/download-artifact":
				allowed("name", "path")
			case "actions/upload-artifact":
				allowed("name", "path", "if-no-files-found", "retention-days")
				if with["if-no-files-found"] != "error" {
					t.Errorf("%s: an upload that does not fail when it finds nothing", id)
				}
			case "actions/attest-build-provenance":
				allowed()
			case "actions/create-github-app-token":
				want := map[string]string{"client-id": "${{ vars.HOMEBREW_TAP_APP_CLIENT_ID }}", "private-key": "${{ secrets.HOMEBREW_TAP_APP_PRIVATE_KEY }}",
					"owner": "${{ steps.tap.outputs.owner }}", "repositories": "${{ steps.tap.outputs.name }}", "permission-contents": "write"}
				if fmt.Sprint(with) != fmt.Sprint(want) {
					t.Errorf("%s: the tap's token is not limited to the tap repository and contents: %v", id, with)
				}
			case "pypa/gh-action-pypi-publish":
				// The API token, as the secret's expression, and no PEP 740 attestations (PyPI
				// accepts them only from a trusted publisher); no user, no skip-existing.
				want := map[string]string{"packages-dir": "packages/pip/", "password": "${{ secrets." + pypiTokenSecret + " }}", "attestations": "false"}
				if fmt.Sprint(with) != fmt.Sprint(want) {
					t.Errorf("%s: with %v, want %v", id, with, want)
				}
			default:
				t.Errorf("%s: an action this test has not been reviewed for: %s", id, m[1])
			}
		}
	}

	// Values from the event, inputs, secrets and tokens: where each may appear.
	var refs []string
	for _, job := range releaseJobOrder {
		for _, s := range wfSteps(t, wf, job) {
			for _, l := range yflat(s) {
				if strings.Contains(l, "secrets.") || strings.Contains(l, "github.token") {
					refs = append(refs, job+": "+stepID(s)+": "+l)
				}
				if (strings.Contains(l, "github.event.") || strings.Contains(l, "inputs.") || strings.Contains(l, "github.head_ref")) && !regexp.MustCompile(`^env\.[A-Z_]+=`).MatchString(l) {
					t.Errorf("%s: %s: an event field or input outside an environment variable", job, l)
				}
			}
		}
	}
	slices.Sort(refs)
	wantRefs := []string{
		"build: " + fetchTag + ": env.FETCH_TOKEN=${{ github.token }}",
		"homebrew: " + published + ": env.GH_TOKEN=${{ github.token }}",
		"homebrew: " + releaseFiles + ": env.GH_TOKEN=${{ github.token }}",
		"homebrew: The tag is the newest stable release: env.GH_TOKEN=${{ github.token }}",
		"homebrew: uses:actions/create-github-app-token: with.private-key=${{ secrets.HOMEBREW_TAP_APP_PRIVATE_KEY }}",
		"npm: " + npmLatest + ": env." + npmTokenEnv + "=${{ secrets." + npmTokenSecret + " }}",
		"npm: " + npmPublish + ": env." + npmTokenEnv + "=${{ secrets." + npmTokenSecret + " }}",
		"npm: " + published + ": env.GH_TOKEN=${{ github.token }}",
		"npm: " + releaseFiles + ": env.GH_TOKEN=${{ github.token }}",
		"pypi: " + published + ": env.GH_TOKEN=${{ github.token }}",
		"pypi: " + releaseFiles + ": env.GH_TOKEN=${{ github.token }}",
		"pypi: uses:pypa/gh-action-pypi-publish if: steps.pypi.outputs.upload == 'true': with.password=${{ secrets." + pypiTokenSecret + " }}",
		"sign: " + fetchTag + ": env.FETCH_TOKEN=${{ github.token }}",
		"sign: Rebuild, sign and notarise: env.MACOS_NOTARY_ISSUER_ID=${{ secrets.MACOS_NOTARY_ISSUER_ID }}",
		"sign: Rebuild, sign and notarise: env.MACOS_NOTARY_KEY=${{ secrets.MACOS_NOTARY_KEY }}",
		"sign: Rebuild, sign and notarise: env.MACOS_NOTARY_KEY_ID=${{ secrets.MACOS_NOTARY_KEY_ID }}",
		"sign: Rebuild, sign and notarise: env.MACOS_SIGN_P12=${{ secrets.MACOS_SIGN_P12 }}",
		"sign: Rebuild, sign and notarise: env.MACOS_SIGN_PASSWORD=${{ secrets.MACOS_SIGN_PASSWORD }}",
		"sign: Whether the signing secrets are set: env.HAS_NOTARY_ISSUER_ID=${{ secrets.MACOS_NOTARY_ISSUER_ID != '' }}",
		"sign: Whether the signing secrets are set: env.HAS_NOTARY_KEY=${{ secrets.MACOS_NOTARY_KEY != '' }}",
		"sign: Whether the signing secrets are set: env.HAS_NOTARY_KEY_ID=${{ secrets.MACOS_NOTARY_KEY_ID != '' }}",
		"sign: Whether the signing secrets are set: env.HAS_SIGN_P12=${{ secrets.MACOS_SIGN_P12 != '' }}",
		"sign: Whether the signing secrets are set: env.HAS_SIGN_PASSWORD=${{ secrets.MACOS_SIGN_PASSWORD != '' }}",
	}
	if !slices.Equal(refs, wantRefs) {
		t.Errorf("secrets and the workflow's token are read at\n%q\nwant\n%q", refs, wantRefs)
	}
	// The secrets the signing step gets, and those whose presence decides "signed", are the
	// MACOS_* variables .goreleaser.yaml's notarize section reads.
	gr, err := os.ReadFile(filepath.Join("..", "..", ".goreleaser.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	macos := regexp.MustCompile(`MACOS_[A-Z0-9_]+`)
	notarize := slices.Compact(slices.Sorted(slices.Values(macos.FindAllString(strings.Join(yflat(mustYAML(t, ".goreleaser.yaml", string(gr)).(*ymap).vals["notarize"]), "\n"), -1))))
	for _, step := range []string{"Whether the signing secrets are set", "Rebuild, sign and notarise"} {
		var got []string
		for _, l := range yflat(wfStep(t, wf, "sign", step)) {
			got = append(got, macos.FindAllString(regexp.MustCompile(`secrets\.MACOS_[A-Z0-9_]+`).FindString(l), -1)...)
		}
		got = slices.Compact(slices.Sorted(slices.Values(got)))
		if !slices.Equal(got, notarize) || len(got) != 5 {
			t.Errorf("sign, %s: reads the secrets %q, .goreleaser.yaml's notarize reads %q", step, got, notarize)
		}
	}

	// Steps pinned to their exact script.
	for job, scripts := range map[string]map[string]string{
		"gates": {"Check": "make check", "Verify": "python3 scripts/verify.py",
			"Install golangci-lint": `GOTOOLCHAIN="$(go env GOVERSION)" go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@` + ciLintVersion(t)},
		"build": {fetchTag: wantFetchScript},
		"sign":  {fetchTag: wantFetchScript},
	} {
		for step, want := range scripts {
			if got := ystr(wfStep(t, wf, job, step), "run"); got != want {
				t.Errorf("%s, %s: run is\n%s\nwant\n%s", job, step, got, want)
			}
		}
	}
	files := ystr(wfStep(t, wf, "pypi", releaseFiles), "run")
	for _, job := range []string{"npm", "homebrew"} {
		if ystr(wfStep(t, wf, job, releaseFiles), "run") != files {
			t.Errorf("%s: %q differs from pypi's", job, releaseFiles)
		}
	}

	// sign runs no repository code: only these commands, and no file from the checkout.
	allowedCmd := regexp.MustCompile(`^(?:set -o pipefail|version=\$\(sed -n 's/\^GORELEASER_VERSION := //p' Makefile\)|test |export GOTOOLCHAIN="\$\(go env GOVERSION\)"$|` +
		`go run "github\.com/goreleaser/goreleaser/v2@\$\{version\}" release --clean --skip=before,publish 2>&1 \| tee "\$RUNNER_TEMP/goreleaser\.log"$|` +
		`CGO_ENABLED=0 GOTOOLCHAIN="\$\(go env GOVERSION\)" GOBIN="\$PWD/bin/tools/syft-v[\d.]+" go install github\.com/anchore/syft/cmd/syft@v[\d.]+$|` +
		`grep -E |diff |cd dist$|while read -r _ name; do sha512sum -- "\$name"; done <checksums\.txt >checksums\.sha512\.txt$|sha512sum -c |` +
		`mkdir |cp |auth=|echo |git -c "http\.\$GITHUB_SERVER_URL/\.extraheader=AUTHORIZATION: basic \$auth" fetch --force --tags origin$|` +
		`set="\$HAS_|if \[ |fi$|exit [01]$)`)
	for _, s := range wfSteps(t, wf, "sign") {
		for _, line := range strings.Split(ystr(s, "run"), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			if !allowedCmd.MatchString(line) {
				t.Errorf("sign, %s: a command this job may not run: %s", stepID(s), line)
			}
			for _, bad := range []string{"make", "python", "node", "npm", "./", "go generate", "go test", "go build", "go vet",
				"source ", "scripts/", "packaging/", "git config", "eval"} {
				if strings.Contains(line, bad) {
					t.Errorf("sign, %s: runs %q", stepID(s), bad)
				}
			}
			if regexp.MustCompile(`(^|[\s;|&(])(sh|bash|zsh|dash)(\s|$)`).MatchString(line) {
				t.Errorf("sign, %s: runs a shell script: %s", stepID(s), line)
			}
		}
	}

	// Each publishing or signing action in its own job only.
	for s, only := range map[string][]string{
		"gh release create": {"draft"}, "npm publish": {"npm"}, "pypa/gh-action-pypi-publish": {"pypi"},
		"actions/attest-build-provenance": {"attest"}, "actions/create-github-app-token": {"homebrew"}, "-X PUT": {"homebrew"},
		"--skip=before,publish": {"sign"}, "gh release download": {"pypi", "npm", "homebrew"},
	} {
		for _, job := range releaseJobOrder {
			text := strings.Join(yflat(func() any { v, _ := yget(wf, "jobs", job); return v }()), "\n")
			if strings.Contains(text, s) && !slices.Contains(only, job) {
				t.Errorf("job %s has %q", job, s)
			}
		}
	}
	draft := ystr(wfStep(t, wf, "draft", "Create the draft release"), "run")
	for _, bad := range []string{"--target", "gh release edit", "draft=false", "-X PATCH", "gh release upload", "make_latest"} {
		if strings.Contains(strings.Join(yflat(wf), "\n"), bad) {
			t.Errorf("the workflow has %q: the release stays a draft of the tag until a person publishes it", bad)
		}
	}
	if !strings.Contains(draft, `gh release create "$TAG" --repo "$GITHUB_REPOSITORY" --draft --verify-tag $pre \`) {
		t.Error("the release is not created as a draft of the existing tag")
	}

	// No long-lived publishing token but PyPI's, which only its publish step receives, and
	// npm's, which only the npm job's publish and dist-tag steps receive (the secrets list above); a
	// tag reaches make only as the checked "$TAG".
	all := strings.Join(yflat(wf), "\n")
	for _, bad := range []string{"NPM_TOKEN", "PYPI_TOKEN", "password:", "api-token", "__token__", "personal access token", "skip-existing", "_authToken=$NODE"} {
		if strings.Contains(all, bad) {
			t.Errorf("the workflow has %q", bad)
		}
	}
	if n := strings.Count(releaseWorkflow(t), "secrets."+pypiTokenSecret); n != 1 {
		t.Errorf("the workflow names secrets.%s %d times, want once: the PyPI publish step's password", pypiTokenSecret, n)
	}
	if n := strings.Count(releaseWorkflow(t), "secrets."+npmTokenSecret); n != 2 {
		t.Errorf("the workflow names secrets.%s %d times, want twice: the npm job's publish and dist-tag steps", npmTokenSecret, n)
	}
	// The token's variable: setup-node (registry-url, checked above) writes the npm configuration
	// file that names it; only the two steps that write to the registry set it, in their env, and
	// no step writes or chooses an npm configuration file of its own.
	for _, job := range releaseJobOrder {
		for _, s := range wfSteps(t, wf, job) {
			id := job + ": " + stepID(s)
			text := strings.Join(yflat(s), "\n")
			for _, bad := range []string{"_authToken", "NPM_CONFIG_USERCONFIG", "npm_config_userconfig", ".npmrc", "npm config set", "npm login", "--userconfig"} {
				if strings.Contains(text, bad) {
					t.Errorf("%s: %q: the npm configuration file is setup-node's alone", id, bad)
				}
			}
			run := ystr(s, "run")
			writes := strings.Contains(run, "npm publish") || strings.Contains(run, "npm dist-tag add")
			if job != "npm" || (stepID(s) != npmPublish && stepID(s) != npmLatest) {
				if strings.Contains(text, npmTokenEnv) || writes {
					t.Errorf("%s: names the npm token, or writes to the registry outside the publish and dist-tag steps", id)
				}
				continue
			}
			if strings.Contains(run, npmTokenEnv) || !writes {
				t.Errorf("%s: names the token's variable in its script, or does not write to the registry", id)
			}
		}
	}
	for _, job := range releaseJobOrder {
		for _, s := range wfSteps(t, wf, job) {
			for _, l := range strings.Split(ystr(s, "run"), "\n") {
				if l = strings.TrimSpace(l); strings.HasPrefix(l, "make ") && strings.Contains(l, "TAG") && !strings.Contains(l, `TAG="$TAG"`) {
					t.Errorf("%s, %s: hands make a tag other than the checked \"$TAG\": %s", job, stepID(s), l)
				}
			}
		}
	}

	// The tag pattern is the Makefile's, anchored.
	mk, err := os.ReadFile(filepath.Join("..", "..", "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	mkPattern := regexp.MustCompile(`grep -Eqx '([^']+)'`).FindSubmatch(mk)
	if mkPattern == nil || ystr(wf, "env", "TAG_PATTERN") != "^"+string(mkPattern[1])+"$" {
		t.Errorf("TAG_PATTERN is not the Makefile's tag pattern (%q)", mkPattern)
	}

	// Pins: one commit per action, the one ci.yml and this repository's workflows use.
	shas := map[string]string{}
	compare := func(file, text string) {
		for _, m := range regexp.MustCompile(`uses: ([\w.-]+/[\w.-]+)@([0-9a-f]{40})`).FindAllStringSubmatch(text, -1) {
			if prev, ok := shas[m[1]]; ok && prev != m[2] {
				t.Errorf("%s pins %s to %s, elsewhere %s", file, m[1], m[2], prev)
			}
			if file == "release.yml" {
				shas[m[1]] = m[2]
			}
		}
	}
	compare("release.yml", releaseWorkflow(t))
	compare("ci.yml", ciWorkflow(t))
	if entries, err := os.ReadDir(filepath.Join("..", "..", ".github", "workflows")); err == nil {
		for _, e := range entries {
			data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			compare(e.Name(), string(data))
		}
	}
}

// ciLintVersion is ci.yml's GOLANGCI_LINT_VERSION.
func ciLintVersion(t *testing.T) string {
	t.Helper()
	v := ystr(mustYAML(t, "ci.yml", ciWorkflow(t)), "env", "GOLANGCI_LINT_VERSION")
	if v == "" {
		t.Fatal("ci.yml has no GOLANGCI_LINT_VERSION")
	}
	return v
}

// stepRun is what one step's script did.
type stepRun struct {
	code           int
	stdout, stderr string
	output         string // what it wrote to $GITHUB_OUTPUT
	runner         string // its $RUNNER_TEMP
}

// runStep runs a step's script as GitHub's runner does on Linux (bash -e), in dir, with the
// workflow's literal env values, the step's literal env values, then env; stubs are commands
// put first on PATH (name to script). Nothing else from this process's environment is passed,
// proxies and tokens included.
func runStep(t *testing.T, wf any, job, name, dir string, env map[string]string, stubs map[string]string) stepRun {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the workflow's steps run on Linux")
	}
	script := ystr(wfStep(t, wf, job, name), "run")
	if script == "" {
		t.Fatalf("%s, %s: no run: script", job, name)
	}
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "bin")
	runner := filepath.Join(tmp, "runner")
	for _, d := range []string{bin, runner} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for n, body := range stubs {
		if err := os.WriteFile(filepath.Join(bin, n), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(tmp, "github_output")
	if err := os.WriteFile(out, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	vars := map[string]string{"PATH": bin + string(os.PathListSeparator) + os.Getenv("PATH"), "HOME": tmp, "LC_ALL": "C",
		"GITHUB_OUTPUT": out, "RUNNER_TEMP": runner, "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": filepath.Join(tmp, "gitconfig")}
	for _, m := range []any{func() any { v, _ := yget(wf, "env"); return v }(), func() any { v, _ := yget(wfStep(t, wf, job, name), "env"); return v }()} {
		if mm, ok := m.(*ymap); ok {
			for _, k := range mm.keys {
				if v, _ := mm.vals[k].(string); !strings.Contains(v, "${{") {
					vars[k] = v
				}
			}
		}
	}
	for k, v := range env {
		vars[k] = v
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-e", "-c", script)
	cmd.Dir = dir
	for k, v := range vars {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	code := 0
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			t.Fatalf("%s, %s: %v", job, name, err)
		}
		code = ee.ExitCode()
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return stepRun{code, stdout.String(), stderr.String(), string(got), runner}
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+filepath.Join(dir, "..", "gitconfig"),
		"GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@example.invalid")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %q: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// TestReleaseGateScript runs the gates job's check of the tag and the repository: the tag's
// form (as data, never run), the repository, the tagged commit on the release branch
// (CLD_RELEASE_BRANCH in release.env, not the repository's default branch), and a public
// repository for a pushed tag; a run by hand on a branch only checks the input.
func TestReleaseGateScript(t *testing.T) {
	wf := releaseTree(t)
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "init", "-q", "-b", "main")
	const releaseEnv = "# x\nCLD_RELEASE_REPO=acme/cld\nCLD_RELEASE_BRANCH=v2\n"
	writeFiles(t, repo, map[string]string{"packaging/release.env": releaseEnv})
	gitIn(t, repo, "add", ".")
	gitIn(t, repo, "commit", "-q", "-m", "a")
	onMain := gitIn(t, repo, "rev-parse", "HEAD")
	gitIn(t, repo, "update-ref", "refs/remotes/origin/v2", onMain)
	gitIn(t, repo, "commit", "-q", "--allow-empty", "-m", "b")
	offMain := gitIn(t, repo, "rev-parse", "HEAD")
	// The repository's default branch has every commit: it does not count.
	gitIn(t, repo, "update-ref", "refs/remotes/origin/main", offMain)

	good := map[string]string{"EVENT": "push", "REF_TYPE": "tag", "REF_NAME": "v2.0.0-beta.1", "INPUT_TAG": "",
		"REPO_PRIVATE": "false", "GITHUB_REPOSITORY": "acme/cld", "GITHUB_SHA": onMain}
	with := func(kv ...string) map[string]string {
		m := map[string]string{}
		for k, v := range good {
			m[k] = v
		}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	// The cases whose packaging/release.env is not releaseEnv.
	otherEnv := map[string]string{
		"no release branch":                    "CLD_RELEASE_REPO=acme/cld\n",
		"a release branch that is not a name":  "CLD_RELEASE_REPO=acme/cld\nCLD_RELEASE_BRANCH=v2$(touch pwned)\n",
		"a release branch that is an option":   "CLD_RELEASE_REPO=acme/cld\nCLD_RELEASE_BRANCH=--all\n",
		"a release branch that is not fetched": "CLD_RELEASE_REPO=acme/cld\nCLD_RELEASE_BRANCH=v3\n",
	}
	for _, c := range []struct {
		name string
		env  map[string]string
		code int
		says string
	}{
		{"a pushed release tag", good, 0, ""},
		{"a final release", with("REF_NAME", "v2.0.0"), 0, ""},
		{"18-digit components", with("REF_NAME", "v2.0.123456789012345678"), 0, ""},
		{"19-digit component", with("REF_NAME", "v2.0.1234567890123456789"), 1, "more than 18 digits"},
		{"by hand, 19-digit input", with("EVENT", "workflow_dispatch", "REF_TYPE", "branch", "REF_NAME", "main", "INPUT_TAG", "v1234567890123456789.0.0"), 1, "more than 18 digits"},
		{"not a release tag", with("REF_NAME", "v2.0.0-preview.1"), 1, "not a release tag"},
		{"a leading zero in the major version", with("REF_NAME", "v010.0.0"), 1, "not a release tag"},
		{"a leading zero in the minor version", with("REF_NAME", "v2.01.0"), 1, "not a release tag"},
		{"a leading zero in the patch version", with("REF_NAME", "v2.0.01"), 1, "not a release tag"},
		{"a leading zero in the pre-release number", with("REF_NAME", "v2.0.0-beta.01"), 1, "not a release tag"},
		{"a zero component alone", with("REF_NAME", "v0.0.0-rc.0"), 0, ""},
		{"by hand, a leading zero", with("EVENT", "workflow_dispatch", "REF_TYPE", "branch", "REF_NAME", "main", "INPUT_TAG", "v2.01.0"), 1, "not a release tag"},
		{"by hand on a tag with a leading zero", with("EVENT", "workflow_dispatch", "INPUT_TAG", "v2.0.0-beta.1", "REF_NAME", "v010.0.0"), 1, "not a release tag"},
		{"shell in the tag", with("REF_NAME", `v2.0.0$(touch pwned)`), 1, "not a release tag"},
		{"another repository", with("GITHUB_REPOSITORY", "fork/cld"), 1, "releases come from acme/cld"},
		{"not on the release branch", with("GITHUB_SHA", offMain), 1, "not on v2 (CLD_RELEASE_BRANCH"},
		{"no release branch", good, 1, "not a branch name"},
		{"a release branch that is not a name", good, 1, "not a branch name"},
		{"a release branch that is an option", good, 1, "not a branch name"},
		{"a release branch that is not fetched", good, 1, "not on v3"},
		{"a private repository", with("REPO_PRIVATE", "true"), 1, "is private"},
		{"visibility unknown", with("REPO_PRIVATE", ""), 1, "is private"},
		{"a branch push", with("REF_TYPE", "branch", "REF_NAME", "main"), 1, ""},
		{"by hand on a branch", with("EVENT", "workflow_dispatch", "REF_TYPE", "branch", "REF_NAME", "main", "INPUT_TAG", "v2.0.0-rc.1", "REPO_PRIVATE", "true"), 0, "dry run from a branch"},
		{"by hand, a bad input", with("EVENT", "workflow_dispatch", "REF_TYPE", "branch", "REF_NAME", "main", "INPUT_TAG", "2.0.0"), 1, "not a release tag"},
		{"by hand on a tag, private", with("EVENT", "workflow_dispatch", "INPUT_TAG", "v2.0.0-beta.1", "REPO_PRIVATE", "true"), 0, ""},
		{"by hand on a tag off the release branch", with("EVENT", "workflow_dispatch", "INPUT_TAG", "v2.0.0-beta.1", "GITHUB_SHA", offMain), 1, "not on v2"},
		{"by hand on a tag from another repository", with("EVENT", "workflow_dispatch", "INPUT_TAG", "v2.0.0-beta.1", "GITHUB_REPOSITORY", "fork/cld"), 1, "releases come from"},
		{"by hand on a tag that is not a release tag", with("EVENT", "workflow_dispatch", "INPUT_TAG", "v2.0.0-beta.1", "REF_NAME", "v2"), 1, "not a release tag"},
	} {
		file, ok := otherEnv[c.name]
		if !ok {
			file = releaseEnv
		}
		writeFiles(t, repo, map[string]string{"packaging/release.env": file})
		r := runStep(t, wf, "gates", "Check the tag and the repository", repo, c.env, nil)
		if r.code != c.code || !strings.Contains(r.stdout+r.stderr, c.says) {
			t.Errorf("%s: exit %d, want %d saying %q:\n%s%s", c.name, r.code, c.code, c.says, r.stdout, r.stderr)
		}
	}
	if _, err := os.Stat(filepath.Join(repo, "pwned")); err == nil {
		t.Error("a tag's text was run")
	}
}

// TestReleaseBranchScript runs the build job's reading of the release branch, which the
// release guard and goreleaser's run of it check: origin/ and CLD_RELEASE_BRANCH from
// packaging/release.env, refused unless it is a plain branch name.
func TestReleaseBranchScript(t *testing.T) {
	wf := releaseTree(t)
	for _, c := range []struct {
		name, file string
		code       int
		output     string
	}{
		{"the release branch", "CLD_RELEASE_REPO=acme/cld\nCLD_RELEASE_BRANCH=v2\n", 0, "ref=origin/v2\n"},
		{"a nested branch", "CLD_RELEASE_BRANCH=release/v2\n", 0, "ref=origin/release/v2\n"},
		{"none", "CLD_RELEASE_REPO=acme/cld\n", 1, ""},
		{"shell", "CLD_RELEASE_BRANCH=v2$(touch pwned)\n", 1, ""},
		{"an option", "CLD_RELEASE_BRANCH=-v2\n", 1, ""},
	} {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{"packaging/release.env": c.file})
		r := runStep(t, wf, "build", "The release branch", dir, nil, nil)
		if r.code != c.code || r.output != c.output {
			t.Errorf("%s: exit %d output %q, want %d %q:\n%s%s", c.name, r.code, r.output, c.code, c.output, r.stdout, r.stderr)
		}
		if _, err := os.Stat(filepath.Join(dir, "pwned")); err == nil {
			t.Errorf("%s: the branch's text was run", c.name)
		}
	}
}

// TestReleaseTagFetchScript: build and sign fetch the annotated tag with the token as a header
// of that one git command, masked in the log, and nothing else (no git config).
func TestReleaseTagFetchScript(t *testing.T) {
	wf := releaseTree(t)
	auth := base64.StdEncoding.EncodeToString([]byte("x-access-token:tok123"))
	for _, job := range []string{"build", "sign"} {
		dir := t.TempDir()
		log := filepath.Join(dir, "git.log")
		r := runStep(t, wf, job, fetchTag, dir, map[string]string{"FETCH_TOKEN": "tok123", "GITHUB_SERVER_URL": "https://github.com", "GIT_LOG": log},
			map[string]string{"git": "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done >>\"$GIT_LOG\"\necho -- >>\"$GIT_LOG\"\n"})
		if r.code != 0 {
			t.Fatalf("%s: exit %d: %s", job, r.code, r.stderr)
		}
		calls, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		want := "-c\nhttp.https://github.com/.extraheader=AUTHORIZATION: basic " + auth + "\nfetch\n--force\n--tags\norigin\n--\n"
		if string(calls) != want {
			t.Errorf("%s: git ran\n%s\nwant one call\n%s", job, calls, want)
		}
		if r.stdout != "::add-mask::"+auth+"\n" {
			t.Errorf("%s: the header is not masked first: %q", job, r.stdout)
		}
		if strings.Contains(r.stdout+r.stderr, "tok123") {
			t.Errorf("%s: printed the token", job)
		}
	}
}

// TestReleaseSigningScripts: the sign job's decision on the signing secrets (all five, or none;
// none refused for a pushed tag unless CLD_ALLOW_UNSIGNED_MACOS is 1), and the packages job's
// check (a failing notarisation check fails the step; unsigned binaries need the variable and a
// README.md that says so for a pushed tag).
func TestReleaseSigningScripts(t *testing.T) {
	wf := releaseTree(t)
	all := func(v string) map[string]string {
		return map[string]string{"HAS_SIGN_P12": v, "HAS_SIGN_PASSWORD": v, "HAS_NOTARY_ISSUER_ID": v, "HAS_NOTARY_KEY_ID": v, "HAS_NOTARY_KEY": v}
	}
	for _, c := range []struct {
		name         string
		has          map[string]string
		event, allow string
		code         int
		output       string
		says         string
	}{
		{"all five", all("true"), "push", "", 0, "signed=true\n", "on"},
		{"none, pushed tag", all("false"), "push", "", 1, "", "refusing a release with unsigned macOS binaries"},
		{"none, pushed tag, allowed", all("false"), "push", "1", 0, "signed=false\n", "not signed"},
		{"none, by hand", all("false"), "workflow_dispatch", "", 0, "signed=false\n", "not signed"},
		{"some", func() map[string]string { m := all("true"); m["HAS_NOTARY_KEY"] = "false"; return m }(), "push", "1", 1, "", "set all five, or none"},
	} {
		env := map[string]string{"EVENT": c.event, "ALLOW_UNSIGNED": c.allow}
		for k, v := range c.has {
			env[k] = v
		}
		r := runStep(t, wf, "sign", "Whether the signing secrets are set", t.TempDir(), env, nil)
		if r.code != c.code || r.output != c.output || !strings.Contains(r.stdout+r.stderr, c.says) {
			t.Errorf("signing, %s: exit %d output %q, want %d %q saying %q:\n%s%s", c.name, r.code, r.output, c.code, c.output, c.says, r.stdout, r.stderr)
		}
	}

	check := "import os, sys\nsys.exit(int(os.environ.get('CHECK_EXIT', '0')))\n"
	for _, c := range []struct {
		name                       string
		signed, event, allow, exit string
		readme                     string
		code                       int
		output                     string
	}{
		{"signed and checked", "true", "push", "", "0", "# cld\n", 0, "notarised=true\n"},
		{"signed, the check fails", "true", "push", "", "1", "# cld\n", 1, ""},
		{"unsigned, pushed tag", "false", "push", "", "0", "# cld\n" + unsignedNotice + "\n", 1, ""},
		{"unsigned, allowed, README silent", "false", "push", "1", "0", "# cld\n", 1, ""},
		{"unsigned, allowed, README says so", "false", "push", "1", "0", "# cld\n\n" + unsignedNotice + " More.\n", 0, "notarised=false\n"},
		{"unsigned, by hand", "false", "workflow_dispatch", "", "0", "# cld\n", 0, "notarised=false\n"},
	} {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{"README.md": c.readme, "packaging/check_macos_signed.py": check, "dist/notary.log": "x\n"})
		r := runStep(t, wf, "packages", "Check signing and notarisation", dir,
			map[string]string{"SIGNED": c.signed, "EVENT": c.event, "ALLOW_UNSIGNED": c.allow, "CHECK_EXIT": c.exit}, nil)
		if r.code != c.code || r.output != c.output {
			t.Errorf("notarisation, %s: exit %d output %q, want %d %q:\n%s%s", c.name, r.code, r.output, c.code, c.output, r.stdout, r.stderr)
		}
	}
}

// TestReleaseDraftScript: the draft is created with --draft --verify-tag, a pre-release for a
// hyphenated tag, with the release files, and its notes say plainly when the macOS binaries
// are not signed.
func TestReleaseDraftScript(t *testing.T) {
	wf := releaseTree(t)
	for _, signed := range []string{"true", "false"} {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{"signed/cld_2.0.0-beta.1_linux_amd64.tar.gz": "a", "signed/cld_2.0.0-beta.1_windows_amd64.zip": "b",
			"signed/cld_2.0.0-beta.1_linux_amd64.tar.gz.sbom.json": "c", "signed/checksums.txt": "d", "signed/checksums.sha512.txt": "e"})
		args, notes := filepath.Join(dir, "args"), filepath.Join(dir, "notes")
		r := runStep(t, wf, "draft", "Create the draft release", dir,
			map[string]string{"TAG": "v2.0.0-beta.1", "SIGNED": signed, "GITHUB_REPOSITORY": "acme/cld", "GH_ARGS": args, "GH_NOTES": notes},
			map[string]string{"gh": "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done >\"$GH_ARGS\"\n" +
				"while [ $# -gt 0 ]; do [ \"$1\" = --notes-file ] && cp \"$2\" \"$GH_NOTES\"; shift; done\nexit 0\n"})
		if r.code != 0 {
			t.Fatalf("signed=%s: exit %d: %s", signed, r.code, r.stderr)
		}
		a, _ := os.ReadFile(args)
		got := strings.Split(strings.TrimSpace(string(a)), "\n")
		want := []string{"release", "create", "v2.0.0-beta.1", "--repo", "acme/cld", "--draft", "--verify-tag", "--prerelease", "--title", "cld v2.0.0-beta.1",
			"--notes-file", "(the notes file)",
			"signed/cld_2.0.0-beta.1_linux_amd64.tar.gz", "signed/cld_2.0.0-beta.1_windows_amd64.zip", "signed/cld_2.0.0-beta.1_linux_amd64.tar.gz.sbom.json",
			"signed/checksums.txt", "signed/checksums.sha512.txt"}
		if len(got) != len(want) || !slices.Equal(got[:11], want[:11]) || !slices.Equal(got[12:], want[12:]) || !strings.HasSuffix(got[11], "/runner/notes.md") {
			t.Errorf("signed=%s: gh %q\nwant %q", signed, got, want)
		}
		n, _ := os.ReadFile(notes)
		if strings.Contains(string(n), unsignedNotice) != (signed == "false") || !strings.HasPrefix(string(n), "cld v2.0.0-beta.1. Release notes to follow.\n") {
			t.Errorf("signed=%s: notes %q", signed, n)
		}
		if signed == "false" && !strings.Contains(string(n), "macOS refuses to open cld") {
			t.Errorf("notes do not say what a user will see: %q", n)
		}
	}
}

// TestReleaseFilesScript: before publishing, every file on the release is the file this run
// built (by SHA-256, against the run's own artifact), with none missing and none extra.
func TestReleaseFilesScript(t *testing.T) {
	wf := releaseTree(t)
	files := map[string]string{"cld_1_linux_amd64.tar.gz": "a", "cld_1_windows_amd64.zip": "b", "cld_1_linux_amd64.tar.gz.sbom.json": "c",
		"checksums.txt": "d", "checksums.sha512.txt": "e"}
	gh := "#!/bin/sh\nd=\"\"\nwhile [ $# -gt 0 ]; do [ \"$1\" = --dir ] && d=\"$2\"; shift; done\ncp -a \"$FIXTURE\"/. \"$d\"/\nexit 0\n"
	for _, c := range []struct {
		name   string
		change func(map[string]string)
		code   int
	}{
		{"the same files", func(map[string]string) {}, 0},
		{"a replaced archive", func(m map[string]string) { m["cld_1_linux_amd64.tar.gz"] = "evil" }, 1},
		{"a replaced checksums.txt", func(m map[string]string) { m["checksums.txt"] = "evil" }, 1},
		{"an extra file", func(m map[string]string) { m["cld_1_darwin_arm64.tar.gz"] = "x" }, 1},
		{"a missing file", func(m map[string]string) { delete(m, "checksums.sha512.txt") }, 1},
		{"no files", func(m map[string]string) { clear(m) }, 1},
		{"an extra dot file", func(m map[string]string) { m[".evil"] = "x" }, 1},
		{"an extra ..x", func(m map[string]string) { m["..x"] = "x" }, 1},
		{"an extra name with a newline", func(m map[string]string) { m["checksums.txt\nx"] = "x" }, 1},
		{"an extra directory", func(m map[string]string) { m["sub/checksums.txt"] = "d" }, 1},
		{"an extra name with a leading dash", func(m map[string]string) { m["-n"] = "x" }, 1},
		{"an extra name with a space", func(m map[string]string) { m["checksums.txt checksums.sha512.txt"] = "d" }, 1},
		{"an extra name that is a glob", func(m map[string]string) { m["cld_*.zip"] = "b" }, 1},
	} {
		dir := t.TempDir()
		signed := map[string]string{"signed/notary.log": "n", "signed/homebrew/Casks/cld.rb": "cask"}
		release := map[string]string{}
		for k, v := range files {
			signed["signed/"+k] = v
			release[k] = v
		}
		c.change(release)
		writeFiles(t, dir, signed)
		fixture := filepath.Join(dir, "fixture")
		if err := os.Mkdir(fixture, 0o755); err != nil {
			t.Fatal(err)
		}
		writeFiles(t, fixture, release)
		for _, job := range []string{"pypi", "npm", "homebrew"} {
			r := runStep(t, wf, job, releaseFiles, dir, map[string]string{"TAG": "v1.0.0", "GITHUB_REPOSITORY": "acme/cld", "FIXTURE": fixture},
				map[string]string{"gh": gh})
			if r.code != c.code {
				t.Errorf("%s, %s: exit %d, want %d:\n%s%s", job, c.name, r.code, c.code, r.stdout, r.stderr)
			}
		}
	}
}

// TestReleasePublishedScript: each publishing job stops while the release is a draft or when
// it cannot be read.
func TestReleasePublishedScript(t *testing.T) {
	wf := releaseTree(t)
	gh := "#!/bin/sh\n[ -n \"$GH_FAIL\" ] && exit 1\necho \"$IS_DRAFT\"\n"
	for _, job := range []string{"pypi", "npm", "homebrew"} {
		for _, c := range []struct {
			draft, fail string
			code        int
		}{{"false", "", 0}, {"true", "", 1}, {"", "1", 1}} {
			r := runStep(t, wf, job, published, t.TempDir(), map[string]string{"TAG": "v1.0.0", "GITHUB_REPOSITORY": "acme/cld", "IS_DRAFT": c.draft, "GH_FAIL": c.fail},
				map[string]string{"gh": gh})
			if r.code != c.code {
				t.Errorf("%s: isDraft %q, gh failing %q: exit %d, want %d", job, c.draft, c.fail, r.code, c.code)
			}
		}
	}
}

// TestReleaseNewestScript: the cask follows the newest stable release. A pre-release never
// moves it; a stable tag moves it only when it is the highest stable version published, compared
// as numbers (components of ten digits or more included; more than 18 are not versions).
func TestReleaseNewestScript(t *testing.T) {
	wf := releaseTree(t)
	gh := "#!/bin/sh\nprintf '%s\\n' \"$TAGS\"\n"
	for _, c := range []struct {
		tag, tags string
		code      int
	}{
		{"v2.0.1", "v2.0.1\nv2.1.0-beta.1\nv2.0.0\n1.18.0", 0},
		{"v2.0.0", "v2.0.1\nv2.1.0-beta.1\nv2.0.0", 1},
		{"v2.1.0-beta.1", "v2.0.1\nv2.1.0-beta.1", 1},
		{"v2.10.0", "v2.9.9\nv2.10.0", 0},
		{"v2.9.9", "v2.9.9\nv2.10.0", 1},
		{"v2.0.0-rc.10", "v2.0.0-rc.9\nv2.0.0-rc.10", 1},
		{"v2.0.0-rc.9", "v2.0.0-rc.9\nv2.0.0-rc.10", 1},
		{"v2.0.0", "v2.0.0-rc.10\nv2.0.0\nv2.0.0-rc.9", 0},
		{"v2.0.10000000000", "v2.0.9999999999\nv2.0.10000000000", 0},
		{"v2.0.9999999999", "v2.0.9999999999\nv2.0.10000000000", 1},
		{"v2.0.0", "v2.0.0\nv2.0.1234567890123456789", 0},
		{"v10.0.0", "v9.99.99\nv10.0.0", 0},
		{"v2.0.0", "", 1},
	} {
		r := runStep(t, wf, "homebrew", "The tag is the newest stable release", t.TempDir(),
			map[string]string{"TAG": c.tag, "TAGS": c.tags, "GITHUB_REPOSITORY": "acme/cld"}, map[string]string{"gh": gh})
		if r.code != c.code {
			t.Errorf("%s among %q: exit %d, want %d: %s", c.tag, c.tags, r.code, c.code, r.stderr)
		}
	}
}

// TestReleaseTapScript: the tap's owner and name come from packaging/release.env, and anything
// that is not owner/name stops the job before a token is minted.
func TestReleaseTapScript(t *testing.T) {
	wf := releaseTree(t)
	for _, c := range []struct {
		line, output string
		code         int
	}{
		{"CLD_HOMEBREW_TAP=acme/homebrew-tap", "owner=acme\nname=homebrew-tap\n", 0},
		{"CLD_HOMEBREW_TAP=", "", 1},
		{"CLD_HOMEBREW_TAP=acme", "", 1},
		{"CLD_HOMEBREW_TAP=acme/tap/x", "", 1},
	} {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{"packaging/release.env": c.line + "\n"})
		r := runStep(t, wf, "homebrew", "The tap", dir, nil, nil)
		if r.code != c.code || r.output != c.output {
			t.Errorf("%q: exit %d output %q, want %d %q", c.line, r.code, r.output, c.code, c.output)
		}
	}
}

// TestReleasePyPIScript: a wheel PyPI already has is skipped only when its SHA-256 is this
// run's; a different one fails the job; nothing published means everything is uploaded.
func TestReleasePyPIScript(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("python3 is needed")
	}
	wf := releaseTree(t)
	const wheel = "cloudinary_cli-2.0.0b1-py3-none-any.whl"
	sum := sha256.Sum256([]byte("wheel"))
	for _, c := range []struct {
		name   string
		status int
		digest string
		code   int
		output string
		kept   bool
	}{
		{"not on PyPI", 404, "", 0, "upload=true\n", true},
		{"the same wheel", 200, hex.EncodeToString(sum[:]), 0, "upload=false\n", false},
		{"a different wheel", 200, strings.Repeat("0", 64), 1, "", true},
		{"PyPI fails", 500, "", 1, "", true},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/cloudinary_cli/2.0.0b1/json" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if c.status != http.StatusOK {
				w.WriteHeader(c.status)
				return
			}
			_, _ = fmt.Fprintf(w, `{"urls": [{"filename": %q, "digests": {"sha256": %q}}]}`, wheel, c.digest)
		}))
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{"packages/pip/" + wheel: "wheel"})
		r := runStep(t, wf, "pypi", "Skip the wheels PyPI has, refuse different ones", dir, map[string]string{"PYPI_JSON": srv.URL}, nil)
		srv.Close()
		_, err := os.Stat(filepath.Join(dir, "packages", "pip", wheel))
		if r.code != c.code || r.output != c.output || (err == nil) != c.kept {
			t.Errorf("%s: exit %d output %q kept %v, want %d %q %v:\n%s%s", c.name, r.code, r.output, err == nil, c.code, c.output, c.kept, r.stdout, r.stderr)
		}
	}
}

// npmTgz is an npm tarball holding package/package.json alone.
func npmTgz(t *testing.T, pkg string) []byte {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "package/package.json", Mode: 0o644, Size: int64(len(pkg))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(pkg)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// setupNodeEnv is the environment actions/setup-node with registry-url leaves the npm job's
// later steps: the configuration file it wrote, and a stand-in token, which only the publish
// and dist-tag steps replace with the token (their env).
func setupNodeEnv(dir string) map[string]string {
	return map[string]string{"NPM_CONFIG_USERCONFIG": filepath.Join(dir, "setup-node.npmrc"), npmTokenEnv: "XXXXX-XXXXX-XXXXX-XXXXX"}
}

// checkNpmAuth checks a publishing step's run: the token was not printed, and nothing was
// written under $RUNNER_TEMP (the npm configuration file is setup-node's).
func checkNpmAuth(t *testing.T, name string, r stepRun) {
	t.Helper()
	if strings.Contains(r.stdout+r.stderr, "tok-secret") {
		t.Errorf("%s: printed the token", name)
	}
	if entries, err := os.ReadDir(r.runner); err != nil || len(entries) != 0 {
		t.Errorf("%s: wrote under $RUNNER_TEMP: %v %v", name, entries, err)
	}
}

// TestReleaseNPMScript: npm versions already published are skipped only when their integrity
// is this run's tarball's; platform packages are published before the main package, with
// setup-node's configuration file and the token, under the dist-tag the step before chose, which
// must be one the tag can have; a refused publish says a re-run later is safe.
func TestReleaseNPMScript(t *testing.T) {
	for _, tool := range []string{"python3", "openssl", "tar"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s is needed", tool)
		}
	}
	wf := releaseTree(t)
	main := npmTgz(t, `{"name": "@acme/cli", "version": "1.0.0", "optionalDependencies": {"@acme/cli-linux-x64": "1.0.0"}}`)
	plat := npmTgz(t, `{"name": "@acme/cli-linux-x64", "version": "1.0.0"}`)
	integrity := func(b []byte) string {
		s := sha512.Sum512(b)
		return "sha512-" + base64.StdEncoding.EncodeToString(s[:])
	}
	// publish logs the tarball, its other arguments, the configuration file it was given and
	// whether it had the token.
	npm := "#!/bin/sh\ncase \"$1\" in\nview)\n" +
		"  [ -n \"$PUBLISHED\" ] || exit 1\n  case \"$3\" in\n  version) echo \"${2##*@}\" ;;\n" +
		"  dist.integrity) grep \"^$2 \" \"$INTEGRITY\" | cut -d' ' -f2 ;;\n  esac ;;\n" +
		"publish) shift; [ -z \"$PUBLISH_FAIL\" ] || { echo 'npm error code E403' >&2; exit 1; }\n  [ \"$NODE_AUTH_TOKEN\" = tok-secret ] && t=token || t=no-token\n  echo \"$* $NPM_CONFIG_USERCONFIG $t\" >>\"$PUBLISH_LOG\" ;;\n*) exit 9 ;;\nesac\n"
	publishes := func(tag string) string {
		return "packages/npm-pack/z-plat.tgz --provenance --access public --tag " + tag + " $DIR/setup-node.npmrc token\n" +
			"packages/npm-pack/a-main.tgz --provenance --access public --tag " + tag + " $DIR/setup-node.npmrc token"
	}
	same := map[string]string{"@acme/cli@1.0.0": integrity(main), "@acme/cli-linux-x64@1.0.0": integrity(plat)}
	for _, c := range []struct {
		name, published string
		have            map[string]string
		code            int
		publishes       string
		tag, distTag    string
		fail            bool
		says            string
	}{
		{name: "nothing published", publishes: publishes("latest")},
		{name: "the same versions", published: "1", have: same},
		{name: "a different platform package", published: "1", have: map[string]string{"@acme/cli@1.0.0": integrity(main), "@acme/cli-linux-x64@1.0.0": integrity(main)},
			code: 1, says: "published with different contents"},
		{name: "an older line's final release", distTag: "latest-1.0", publishes: publishes("latest-1.0")},
		{name: "a pre-release", tag: "v1.0.0-beta.1", distTag: "next", publishes: publishes("next")},
		{name: "a final release under next", distTag: "next", code: 1, says: "not one it can have: next"},
		{name: "a pre-release under latest", tag: "v1.0.0-beta.1", distTag: "latest", code: 1, says: "not one it can have: latest"},
		{name: "no dist-tag chosen", distTag: "-", code: 1, says: "not one it can have"},
		{name: "a dist-tag that is not a line", distTag: "latest-1", code: 1, says: "not one it can have: latest-1"},
		// A re-run while the registry does not show the first run's publish yet: npm refuses it.
		{name: "npm refuses the publish", fail: true, code: 1, says: "re-run this job later"},
	} {
		if c.tag == "" {
			c.tag = "v1.0.0"
		}
		switch c.distTag {
		case "":
			c.distTag = "latest"
		case "-":
			c.distTag = ""
		}
		fail := ""
		if c.fail {
			fail = "1"
		}
		dir := t.TempDir()
		pack := filepath.Join(dir, "packages", "npm-pack")
		if err := os.MkdirAll(pack, 0o755); err != nil {
			t.Fatal(err)
		}
		for n, b := range map[string][]byte{"a-main.tgz": main, "z-plat.tgz": plat} {
			if err := os.WriteFile(filepath.Join(pack, n), b, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		var lines []string
		for k, v := range c.have {
			lines = append(lines, k+" "+v)
		}
		writeFiles(t, dir, map[string]string{"integrity": strings.Join(lines, "\n") + "\n", "publish.log": ""})
		env := setupNodeEnv(dir)
		maps.Copy(env, map[string]string{"TAG": c.tag, "DIST_TAG": c.distTag, "PUBLISH_FAIL": fail, "PUBLISHED": c.published, "INTEGRITY": filepath.Join(dir, "integrity"),
			"PUBLISH_LOG": filepath.Join(dir, "publish.log"), npmTokenEnv: "tok-secret"})
		r := runStep(t, wf, "npm", npmPublish, dir, env, map[string]string{"npm": npm})
		log, _ := os.ReadFile(filepath.Join(dir, "publish.log"))
		// The main package is published last, whatever its file name.
		got := strings.ReplaceAll(strings.TrimSpace(string(log)), dir, "$DIR")
		checkNpmAuth(t, c.name, r)
		if r.code != c.code || got != c.publishes || !strings.Contains(r.stderr, c.says) {
			t.Errorf("%s: exit %d published %q, want %d %q saying %q:\n%s%s", c.name, r.code, got, c.code, c.publishes, c.says, r.stdout, r.stderr)
		}
	}
}

// npmPkg is one name in npmRegistryStub's state: its dist-tags and versions, and the answers
// npm view gives first, one per call, while the registry stages a publish: "404", "stage" (the
// placeholder alone), "fail" (a server error) or "before" (Before: the state before the
// registry applied the changes).
type npmPkg struct {
	Tags     map[string]string `json:"dist-tags"`
	Versions []string          `json:"versions"`
	Staged   []string          `json:"staged,omitempty"`
	Before   *npmPkg           `json:"before,omitempty"`
}

// npmBoth gives the two test packages the same dist-tags and versions.
func npmBoth(tags map[string]string, versions ...string) map[string]npmPkg {
	m := map[string]npmPkg{}
	for _, n := range []string{"@acme/cli", "@acme/cli-linux-x64"} {
		m[n] = npmPkg{Tags: maps.Clone(tags), Versions: versions}
	}
	return m
}

// npmTags is a dist-tags object from name, version pairs.
func npmTags(kv ...string) map[string]string {
	m := map[string]string{}
	for i := 0; i < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return m
}

// npmJobDir writes, in a new directory, what the npm job's steps find in theirs: the two test
// packages at version v under packages/npm-pack, packages/registry.py (the repository's
// packaging/npm/registry.py, as the packages job copies it) and the stub registry's state.
func npmJobDir(t *testing.T, v string, state map[string]npmPkg) string {
	t.Helper()
	dir := t.TempDir()
	script, err := os.ReadFile(filepath.Join("..", "..", "packaging", "npm", "registry.py"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{
		"packages/npm-pack/cloudinary-cli-" + v + ".tgz":           npmTgz(t, `{"name": "@acme/cli", "version": "`+v+`", "optionalDependencies": {"@acme/cli-linux-x64": "`+v+`"}}`),
		"packages/npm-pack/cloudinary-cli-linux-x64-" + v + ".tgz": npmTgz(t, `{"name": "@acme/cli-linux-x64", "version": "`+v+`"}`),
		"packages/registry.py":                                     script,
		"state.json":                                               st,
	}
	for n, b := range files {
		p := filepath.Join(dir, filepath.FromSlash(n))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// npmRegistryStub is an npm that answers npm view from a JSON file of packages (name to npmPkg)
// and records npm dist-tag add in it and in NPM_LOG, and each npm view in VIEW_LOG when set. It
// refuses npm dist-tag add without setup-node's configuration file or without the token, and
// anything else. A name it does not have is a 404, as npm says it with --json.
const npmRegistryStub = `#!/usr/bin/env python3
import json, os, sys
a = sys.argv[1:]
path = os.environ["NPM_STATE"]
with open(path) as f:
    state = json.load(f)
if a[:1] == ["view"]:
    if os.environ.get("VIEW_LOG"):
        with open(os.environ["VIEW_LOG"], "a") as f:
            f.write(" ".join(a) + "\n")
    if os.environ.get("VIEW_FAIL"):
        sys.exit("npm error code E500")
    if os.environ.get("VIEW_EMPTY"):
        sys.exit(0)
    fields = [x for x in a[2:] if not x.startswith("--")]
    if "--json" not in a or "--prefer-online" not in a:
        sys.exit("npm view without --json --prefer-online")
    p = state.get(a[1])
    if p is not None and p.get("staged"):
        answer = p["staged"].pop(0)
        with open(path, "w") as f:
            json.dump(state, f)
        if answer == "fail":
            sys.exit("npm error code E500")
        if answer == "before":
            p = p["before"]
        else:
            p = None if answer == "404" else {"dist-tags": {"latest": "0.0.0-stage"}, "versions": ["0.0.0-stage"]}
    if p is None:
        print(json.dumps({"error": {"code": "E404", "summary": "Not Found"}}))
        sys.exit("npm error code E404")
    if fields == ["versions"]:
        print(json.dumps(p["versions"]))
    elif fields == ["dist-tags"]:
        print(json.dumps(p["dist-tags"]))
    elif fields == ["dist-tags", "versions"]:
        print(json.dumps({"dist-tags": p["dist-tags"], "versions": p["versions"]}))
    else:
        sys.exit("unexpected npm view %r" % a)
elif a[:2] == ["dist-tag", "add"] and a[3:] == ["latest"]:
    if not os.environ.get("NPM_CONFIG_USERCONFIG", "").endswith("/setup-node.npmrc") or os.environ.get("NODE_AUTH_TOKEN") != "tok-secret":
        sys.exit("npm dist-tag add without the configuration file or the token")
    if os.environ.get("ADD_FAIL"):
        sys.exit("npm error code E403")
    name, version = a[2].rsplit("@", 1)
    state[name]["dist-tags"]["latest"] = version
    with open(path, "w") as f:
        json.dump(state, f)
    with open(os.environ["NPM_LOG"], "a") as f:
        f.write("dist-tag add %s latest\n" % a[2])
else:
    sys.exit("unexpected npm %r" % a)
`

// TestReleaseNPMDistTagScripts: for a pre-release, latest moves to it only while it is absent,
// not a release version (the registry's placeholder) or an older pre-release (never off a final
// release, never back); a final release moves nothing; any registry error fails; then the check
// of every name's dist-tags, latest the highest final release once there is one.
func TestReleaseNPMDistTagScripts(t *testing.T) {
	for _, tool := range []string{"python3", "tar"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s is needed", tool)
		}
	}
	wf := releaseTree(t)
	both, tags := npmBoth, npmTags
	adds := func(v string) string {
		return "dist-tag add @acme/cli-linux-x64@" + v + " latest\ndist-tag add @acme/cli@" + v + " latest\n"
	}
	const b1, b2, rc1 = "2.0.0-beta.1", "2.0.0-beta.2", "2.0.0-rc.1"
	for _, c := range []struct {
		name      string
		tag       string
		state     map[string]npmPkg
		env       map[string]string
		moveCode  int
		adds      string
		checkCode int
		says      string
	}{
		{name: "the first pre-release", tag: "v" + b1, state: both(tags("latest", b1, "next", b1), b1), says: "latest is already " + b1},
		{name: "the second pre-release", tag: "v" + b2, state: both(tags("latest", b1, "next", b2), b1, b2), adds: adds(b2),
			says: "latest is the older pre-release " + b1},
		{name: "an rc after betas", tag: "v" + rc1, state: both(tags("latest", b2, "next", rc1), b1, b2, rc1), adds: adds(rc1)},
		{name: "no latest", tag: "v" + b2, state: both(tags("next", b2), b1, b2), adds: adds(b2), says: "no latest"},
		{name: "latest is a final release", tag: "v2.1.0-beta.1", state: both(tags("latest", "2.0.0", "next", "2.1.0-beta.1"), b1, "2.0.0", "2.1.0-beta.1"),
			says: "latest is the final release 2.0.0"},
		{name: "a re-run of an older pre-release", tag: "v" + b1, state: both(tags("latest", b2, "next", b2), b1, b2),
			says: "latest is already " + b2 + ", not older than " + b1},
		{name: "the same pre-release again", tag: "v" + b2, state: both(tags("latest", b2, "next", b2), b1, b2), says: "latest is already " + b2},
		{name: "a final release", tag: "v2.0.0", state: both(tags("latest", "2.0.0", "next", rc1), b1, rc1, "2.0.0"), says: "no dist-tag to move"},
		{name: "a final release, latest not moved by its publish", tag: "v2.0.0", state: both(tags("latest", rc1, "next", rc1), b1, rc1, "2.0.0"),
			checkCode: 1, says: "latest is " + rc1 + ", not the highest final release 2.0.0"},
		{name: "a final release of an older line", tag: "v2.0.1", state: both(tags("latest", "2.1.0", "latest-2.0", "2.0.1"), "2.0.0", "2.1.0", "2.0.1"),
			says: "no dist-tag to move"},
		{name: "a final release of an older line moved latest back", tag: "v2.0.1", state: both(tags("latest", "2.0.1"), "2.0.0", "2.1.0", "2.0.1"),
			checkCode: 1, says: "latest is 2.0.1, not the highest final release 2.1.0"},
		{name: "a final release higher than every other", tag: "v2.1.0", state: both(tags("latest", "2.1.0", "latest-2.0", "2.0.1"), "2.0.0", "2.0.1", "2.1.0"),
			says: "no dist-tag to move"},
		{name: "a pre-release after a final release", tag: "v2.2.0-beta.1", state: both(tags("latest", "2.1.0", "next", "2.2.0-beta.1"), "2.0.0", "2.1.0", "2.2.0-beta.1"),
			says: "latest is the final release 2.1.0"},
		{name: "the registry fails", tag: "v" + b2, state: both(tags("latest", b1, "next", b2), b1, b2), env: map[string]string{"VIEW_FAIL": "1"},
			moveCode: 1, checkCode: 1, says: "E500"},
		{name: "an empty answer", tag: "v" + b2, state: both(tags("latest", b1, "next", b2), b1, b2), env: map[string]string{"VIEW_EMPTY": "1"},
			moveCode: 1, checkCode: 1},
		{name: "the package is absent", tag: "v" + b2, state: map[string]npmPkg{}, moveCode: 1, checkCode: 1, says: "E404"},
		// The registry's placeholder for a staged publish, or any other version that is not a
		// release's, is as if there were no latest.
		{name: "latest is the registry's placeholder", tag: "v" + b1, state: both(tags("latest", "0.0.0-stage", "next", b1), "0.0.0-stage", b1), adds: adds(b1),
			says: "latest is 0.0.0-stage, not a release version; latest becomes " + b1},
		{name: "latest is not a release version", tag: "v" + b2, state: both(tags("latest", "2.0.0-preview.1", "next", b2), b1, b2), adds: adds(b2),
			says: "latest is 2.0.0-preview.1, not a release version"},
		{name: "npm dist-tag add fails", tag: "v" + b2, state: both(tags("latest", b1, "next", b2), b1, b2), env: map[string]string{"ADD_FAIL": "1"},
			moveCode: 1, checkCode: 1, says: "E403"},
		{name: "next is not this pre-release", tag: "v" + b2, state: both(tags("latest", b2, "next", b1), b1, b2), checkCode: 1, says: "next is " + b1},
		{name: "this version is not published", tag: "v" + b2, state: both(tags("latest", b1, "next", b1), b1), adds: adds(b2), checkCode: 1,
			says: b2 + " is not published"},
	} {
		dir := npmJobDir(t, strings.TrimPrefix(c.tag, "v"), c.state)
		env := setupNodeEnv(dir)
		maps.Copy(env, map[string]string{"TAG": c.tag, "NPM_STATE": filepath.Join(dir, "state.json"), "NPM_LOG": filepath.Join(dir, "npm.log"), npmTokenEnv: "tok-secret"})
		maps.Copy(env, c.env)
		stubs := map[string]string{"npm": npmRegistryStub}
		r := runStep(t, wf, "npm", npmLatest, dir, env, stubs)
		log, _ := os.ReadFile(filepath.Join(dir, "npm.log"))
		if r.code != c.moveCode || string(log) != c.adds {
			t.Errorf("%s: move latest: exit %d, npm ran\n%s\nwant %d,\n%s\n%s%s", c.name, r.code, log, c.moveCode, c.adds, r.stdout, r.stderr)
		}
		checkNpmAuth(t, c.name, r)
		// The check has setup-node's stand-in, not the token: npm dist-tag add would fail. No
		// wait: a state that is wrong now fails at once (TestReleaseNPMCheckPolls has the wait).
		maps.Copy(env, setupNodeEnv(dir))
		maps.Copy(env, map[string]string{"CLD_NPM_WAIT_SECONDS": "0", "CLD_NPM_WAIT_INTERVAL_SECONDS": "0"})
		k := runStep(t, wf, "npm", npmDistTags, dir, env, stubs)
		if k.code != c.checkCode {
			t.Errorf("%s: check: exit %d, want %d:\n%s%s", c.name, k.code, c.checkCode, k.stdout, k.stderr)
		}
		if out := r.stdout + r.stderr + k.stdout + k.stderr; !strings.Contains(out, c.says) {
			t.Errorf("%s: does not say %q:\n%s", c.name, c.says, out)
		}
		if c.checkCode == 0 && !strings.Contains(k.stdout, "@acme/cli: latest ") {
			t.Errorf("%s: the check does not print the dist-tags:\n%s", c.name, k.stdout)
		}
	}
}

// TestReleaseNPMRegistryScript: the npm job holds id-token and the npm token and runs no
// repository code but packaging/npm/registry.py, which the packages job copies into its
// artifact; the npm job runs it only after checking its SHA-256 against the one the workflow
// names, which is this file's, and never in a step that receives the token. The wait's budget
// and interval are the script's defaults: the workflow does not set them.
func TestReleaseNPMRegistryScript(t *testing.T) {
	wf := releaseTree(t)
	script, err := os.ReadFile(filepath.Join("..", "..", "packaging", "npm", "registry.py"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(script)
	want := `echo "` + hex.EncodeToString(sum[:]) + `  packages/registry.py" | sha256sum -c -`
	if got := strings.TrimSpace(ystr(wfStep(t, wf, "npm", npmScript), "run")); got != want {
		t.Errorf("%s: run is\n%s\nwant (packaging/npm/registry.py's SHA-256)\n%s", npmScript, got, want)
	}
	if !strings.Contains(ystr(wfStep(t, wf, "packages", "Build and test the wheels and npm packages from the signed archives"), "run"),
		"\ncp packaging/npm/registry.py \"$RUNNER_TEMP/packages/\"\n") {
		t.Error("the packages job does not copy packaging/npm/registry.py into its artifact")
	}
	checked := false
	var runs []string
	for _, s := range wfSteps(t, wf, "npm") {
		id := stepID(s)
		run := ystr(s, "run")
		if id == npmScript {
			checked = true
			continue
		}
		if !strings.Contains(run, "registry.py") {
			continue
		}
		runs = append(runs, id)
		if !checked {
			t.Errorf("%s runs registry.py before its SHA-256 is checked", id)
		}
		if strings.Contains(strings.Join(yflat(s), "\n"), npmTokenEnv) {
			t.Errorf("%s runs registry.py with the npm token", id)
		}
	}
	if want := []string{npmChoose, npmWait, npmDistTags}; !slices.Equal(runs, want) {
		t.Errorf("registry.py runs in %q, want %q", runs, want)
	}
	if strings.Contains(releaseWorkflow(t), "CLD_NPM_WAIT") {
		t.Error("the workflow sets the wait's budget or interval: they are the script's defaults")
	}

	// The check passes on the repository's file and fails on any other.
	dir := npmJobDir(t, "1.0.0", nil)
	if r := runStep(t, wf, "npm", npmScript, dir, nil, nil); r.code != 0 {
		t.Errorf("%s: exit %d on the repository's file:\n%s%s", npmScript, r.code, r.stdout, r.stderr)
	}
	writeFiles(t, dir, map[string]string{"packages/registry.py": string(script) + "\n"})
	if r := runStep(t, wf, "npm", npmScript, dir, nil, nil); r.code == 0 {
		t.Errorf("%s: passes a changed file", npmScript)
	}
}

// TestReleaseNPMChooseDistTag: a pre-release goes to next without reading the registry; a final
// release to latest when it is higher than every final release published under any name, and
// otherwise to latest-<major>.<minor>; a registry error fails, a name not on it yet does not.
func TestReleaseNPMChooseDistTag(t *testing.T) {
	wf := releaseTree(t)
	only := func(main, plat []string) map[string]npmPkg {
		return map[string]npmPkg{"@acme/cli": {Tags: npmTags(), Versions: main}, "@acme/cli-linux-x64": {Tags: npmTags(), Versions: plat}}
	}
	both := func(versions ...string) map[string]npmPkg { return npmBoth(npmTags(), versions...) }
	for _, c := range []struct {
		name, version string
		state         map[string]npmPkg
		env           map[string]string
		code          int
		tag, says     string
	}{
		{name: "a pre-release, without reading the registry", version: "2.0.0-beta.2", state: both("2.1.0"), env: map[string]string{"VIEW_FAIL": "1"}, tag: "next"},
		{name: "the first final release", version: "2.0.0", state: both("0.0.0-stage", "2.0.0-beta.1", "2.0.0-rc.1"), tag: "latest",
			says: "higher than every final release"},
		{name: "the names are not on the registry yet", version: "2.0.0", state: map[string]npmPkg{}, tag: "latest"},
		{name: "a higher final release", version: "2.1.0", state: both("2.0.0", "2.0.1", "2.1.0-rc.1"), tag: "latest"},
		{name: "an older line", version: "2.0.1", state: both("2.0.0", "2.1.0"), tag: "latest-2.0", says: "lower than the final release 2.1.0: published under latest-2.0; latest stays"},
		{name: "an older line, on one name only", version: "2.0.1", state: only([]string{"2.0.0"}, []string{"2.0.0", "2.1.0"}), tag: "latest-2.0"},
		{name: "a re-run of an older line", version: "2.0.1", state: both("2.0.0", "2.0.1", "2.1.0"), tag: "latest-2.0"},
		{name: "a re-run of the newest", version: "2.1.0", state: both("2.0.0", "2.0.1", "2.1.0"), tag: "latest"},
		{name: "a newer pre-release does not count", version: "2.1.0", state: both("2.0.0", "2.2.0-beta.1"), tag: "latest"},
		{name: "numbers, not strings", version: "10.0.0", state: both("9.9.9"), tag: "latest"},
		{name: "an older major", version: "1.9.3", state: both("2.0.0"), tag: "latest-1.9"},
		{name: "the registry fails", version: "2.0.0", state: both("1.0.0"), env: map[string]string{"VIEW_FAIL": "1"}, code: 1, says: "cannot read its versions"},
		{name: "an empty answer", version: "2.0.0", state: both("1.0.0"), env: map[string]string{"VIEW_EMPTY": "1"}, code: 1, says: "cannot read its versions: an empty answer"},
	} {
		dir := npmJobDir(t, c.version, c.state)
		env := setupNodeEnv(dir)
		maps.Copy(env, map[string]string{"TAG": "v" + c.version, "NPM_STATE": filepath.Join(dir, "state.json")})
		maps.Copy(env, c.env)
		r := runStep(t, wf, "npm", npmChoose, dir, env, map[string]string{"npm": npmRegistryStub})
		want := ""
		if c.tag != "" && c.code == 0 {
			want = "dist_tag=" + c.tag + "\n"
		}
		if r.code != c.code || r.output != want || !strings.Contains(r.stderr, c.says) {
			t.Errorf("%s: exit %d output %q, want %d %q saying %q:\n%s%s", c.name, r.code, r.output, c.code, want, c.says, r.stdout, r.stderr)
		}
	}
}

// TestReleaseNPMWait: after the publish, the job waits, polling the registry, until every name
// lists this version (a 404, the placeholder alone or a failed read is "not yet"), then the
// strict steps run; the wait is bounded and its failure names what is missing. The interval is
// 0 so that nothing sleeps; the budget, large when the wait must succeed, is never reached then.
func TestReleaseNPMWait(t *testing.T) {
	wf := releaseTree(t)
	const b1 = "2.0.0-beta.1"
	adds := "dist-tag add @acme/cli-linux-x64@" + b1 + " latest\ndist-tag add @acme/cli@" + b1 + " latest\n"
	// staged gives the two packages, once visible, the dist-tags and versions, and first the
	// answers of a staged publish, per name.
	staged := func(tags map[string]string, main, plat []string) map[string]npmPkg {
		m := npmBoth(tags, "0.0.0-stage", b1)
		m["@acme/cli"] = npmPkg{Tags: m["@acme/cli"].Tags, Versions: m["@acme/cli"].Versions, Staged: main}
		m["@acme/cli-linux-x64"] = npmPkg{Tags: m["@acme/cli-linux-x64"].Tags, Versions: m["@acme/cli-linux-x64"].Versions, Staged: plat}
		return m
	}
	ready := npmTags("latest", b1, "next", b1)
	for _, c := range []struct {
		name     string
		state    map[string]npmPkg
		budget   string
		code     int
		views    int // npm view calls by the wait, when not 0
		says     []string
		notSays  []string
		adds     string
		moveSays string
	}{
		{name: "everything is visible: no wait", state: staged(ready, nil, nil), views: 2,
			says: []string{"the registry shows " + b1 + " for all 2 packages"}, notSays: []string{"waiting"}, moveSays: "latest is already " + b1},
		{name: "a 404, then the placeholder, then the version, at different times per name",
			state:  staged(ready, []string{"404", "404", "stage"}, []string{"404", "stage", "stage", "stage", "stage"}),
			views:  10,
			budget: "600",
			says: []string{"waiting for 2 of 2 packages to appear: @acme/cli-linux-x64 (not found), @acme/cli (not found)",
				"waiting for 2 of 2 packages to appear: @acme/cli-linux-x64 (versions: 0.0.0-stage), @acme/cli (not found)",
				"waiting for 1 of 2 packages to appear: @acme/cli-linux-x64 (versions: 0.0.0-stage) (",
				"the registry shows " + b1 + " for all 2 packages"},
			notSays: []string{"waiting for 0"}, moveSays: "latest is already " + b1},
		{name: "a failed read is not yet", state: staged(ready, []string{"fail", "fail"}, nil), budget: "600",
			says: []string{"waiting for 1 of 2 packages to appear: @acme/cli (npm view failed: npm error code E500)", "the registry shows"}},
		{name: "latest is still the placeholder when the version appears", state: staged(npmTags("latest", "0.0.0-stage", "next", b1), []string{"stage"}, []string{"404"}),
			budget: "600", adds: adds, moveSays: "latest is 0.0.0-stage, not a release version; latest becomes " + b1},
		{name: "the budget runs out", state: staged(ready, nil, []string{"404", "stage", "stage"}), budget: "0", code: 1,
			says: []string{"does not show " + b1 + " for 1 of 2 packages: @acme/cli-linux-x64 (not found)", "The publish step succeeded",
				"Re-running this job later is safe"},
			notSays: []string{"@acme/cli (", "waiting"}},
	} {
		dir := npmJobDir(t, b1, c.state)
		env := setupNodeEnv(dir)
		maps.Copy(env, map[string]string{"TAG": "v" + b1, "NPM_STATE": filepath.Join(dir, "state.json"), "NPM_LOG": filepath.Join(dir, "npm.log"),
			"VIEW_LOG": filepath.Join(dir, "view.log"), "CLD_NPM_WAIT_INTERVAL_SECONDS": "0"})
		if c.budget != "" {
			env["CLD_NPM_WAIT_SECONDS"] = c.budget
		}
		stubs := map[string]string{"npm": npmRegistryStub}
		w := runStep(t, wf, "npm", npmWait, dir, env, stubs)
		out := w.stdout + w.stderr
		if w.code != c.code {
			t.Errorf("%s: wait: exit %d, want %d:\n%s", c.name, w.code, c.code, out)
		}
		for _, s := range c.says {
			if !strings.Contains(out, s) {
				t.Errorf("%s: wait does not say %q:\n%s", c.name, s, out)
			}
		}
		for _, s := range c.notSays {
			if strings.Contains(out, s) {
				t.Errorf("%s: wait says %q:\n%s", c.name, s, out)
			}
		}
		views, _ := os.ReadFile(filepath.Join(dir, "view.log"))
		if n := strings.Count(string(views), "\n"); c.views != 0 && n != c.views {
			t.Errorf("%s: wait read the registry %d times, want %d:\n%s", c.name, n, c.views, views)
		}
		if c.code != 0 {
			continue
		}
		// Then the strict steps, unchanged by the wait, see the real versions.
		maps.Copy(env, map[string]string{npmTokenEnv: "tok-secret"})
		r := runStep(t, wf, "npm", npmLatest, dir, env, stubs)
		log, _ := os.ReadFile(filepath.Join(dir, "npm.log"))
		if r.code != 0 || string(log) != c.adds || !strings.Contains(r.stdout, c.moveSays) {
			t.Errorf("%s: move latest: exit %d, npm ran\n%s\nwant 0,\n%s\nsaying %q:\n%s%s", c.name, r.code, log, c.adds, c.moveSays, r.stdout, r.stderr)
		}
		maps.Copy(env, setupNodeEnv(dir))
		if k := runStep(t, wf, "npm", npmDistTags, dir, env, stubs); k.code != 0 {
			t.Errorf("%s: check: exit %d:\n%s%s", c.name, k.code, k.stdout, k.stderr)
		}
	}
}

// TestReleaseNPMCheckPolls: the last check is polled until it passes, since the registry
// applies dist-tag changes minutes after npm accepts them (the version and next lagging, latest
// lagging its dist-tag add, at a different time per name); a state that never becomes right
// fails when the budget runs out, with every problem; a state already right is read once.
func TestReleaseNPMCheckPolls(t *testing.T) {
	wf := releaseTree(t)
	const b1, b2 = "2.0.0-beta.1", "2.0.0-beta.2"
	right := npmTags("latest", b2, "next", b2)
	// What the second pre-release's registry showed after its publish and dist-tag add: on
	// one name nothing yet, on the other the version and next but not latest.
	nothingYet := npmPkg{Tags: npmTags("latest", b1, "next", b1), Versions: []string{b1}}
	latestLags := npmPkg{Tags: npmTags("latest", b1, "next", b2), Versions: []string{b1, b2}}
	lagging := func(main, plat int) map[string]npmPkg {
		m := npmBoth(right, b1, b2)
		m["@acme/cli"] = npmPkg{Tags: right, Versions: []string{b1, b2}, Staged: slices.Repeat([]string{"before"}, main), Before: &nothingYet}
		m["@acme/cli-linux-x64"] = npmPkg{Tags: right, Versions: []string{b1, b2}, Staged: slices.Repeat([]string{"before"}, plat), Before: &latestLags}
		return m
	}
	for _, c := range []struct {
		name    string
		state   map[string]npmPkg
		env     map[string]string
		code    int
		views   int
		says    []string
		notSays []string
	}{
		{name: "already right: no wait", state: lagging(0, 0), views: 2,
			says:    []string{"@acme/cli: latest " + b2 + ", next " + b2, "the dist-tags of all 2 packages are as " + b2 + " requires"},
			notSays: []string{"waiting"}},
		// Rounds: both wrong twice; the main package right on its third read; the platform
		// package on its fifth: 2+2+2+1+1 reads.
		{name: "lagging, then right, per name at different times", state: lagging(2, 4), env: map[string]string{"CLD_NPM_WAIT_SECONDS": "600"}, views: 8,
			says: []string{
				"waiting for the dist-tags of 2 of 2 packages: @acme/cli-linux-x64 (latest is " + b1 + ", not the highest pre-release " + b2 + "), @acme/cli (" +
					b2 + " is not published; next is " + b1 + ", not " + b2 + " or a newer pre-release) (",
				"waiting for the dist-tags of 1 of 2 packages: @acme/cli-linux-x64 (latest is " + b1,
				"@acme/cli-linux-x64: latest " + b2 + ", next " + b2, "the dist-tags of all 2 packages are as " + b2 + " requires"}},
		{name: "never right", state: npmBoth(npmTags("latest", "2.0.0-beta.0", "next", b2), b1, b2), code: 1,
			env: map[string]string{"CLD_NPM_WAIT_SECONDS": "0.5", "CLD_NPM_WAIT_INTERVAL_SECONDS": "0.05"},
			says: []string{"@acme/cli: latest is 2.0.0-beta.0, not the highest pre-release " + b2,
				"@acme/cli-linux-x64: latest is 2.0.0-beta.0", "@acme/cli: latest 2.0.0-beta.0, next " + b2,
				"the dist-tags of 2 of 2 packages are not as " + b2 + " requires", "The publish and dist-tag steps succeeded",
				"Re-running this job later is safe", "If the same problems remain, the dist-tags are wrong"},
			notSays: []string{"are as " + b2 + " requires"}},
		{name: "a failing registry, to the end", state: npmBoth(right, b1, b2), code: 1,
			env:  map[string]string{"CLD_NPM_WAIT_SECONDS": "0", "VIEW_FAIL": "1"},
			says: []string{"@acme/cli: npm view failed: npm error code E500"}},
	} {
		dir := npmJobDir(t, b2, c.state)
		env := setupNodeEnv(dir)
		maps.Copy(env, map[string]string{"TAG": "v" + b2, "NPM_STATE": filepath.Join(dir, "state.json"), "VIEW_LOG": filepath.Join(dir, "view.log"),
			"CLD_NPM_WAIT_INTERVAL_SECONDS": "0"})
		maps.Copy(env, c.env)
		k := runStep(t, wf, "npm", npmDistTags, dir, env, map[string]string{"npm": npmRegistryStub})
		out := k.stdout + k.stderr
		if k.code != c.code {
			t.Errorf("%s: exit %d, want %d:\n%s", c.name, k.code, c.code, out)
		}
		for _, s := range c.says {
			if !strings.Contains(out, s) {
				t.Errorf("%s: does not say %q:\n%s", c.name, s, out)
			}
		}
		for _, s := range c.notSays {
			if strings.Contains(out, s) {
				t.Errorf("%s: says %q:\n%s", c.name, s, out)
			}
		}
		views, _ := os.ReadFile(filepath.Join(dir, "view.log"))
		if n := strings.Count(string(views), "\n"); c.views != 0 && n != c.views {
			t.Errorf("%s: read the registry %d times, want %d:\n%s", c.name, n, c.views, views)
		}
	}
}

// jobText returns a job's lines as the workflow file has them, from "  <job>:" to the next job.
func jobText(t *testing.T, wf, job string) string {
	t.Helper()
	lines := strings.Split(wf, "\n")
	start := slices.Index(lines, "  "+job+":")
	if start < 0 {
		t.Fatalf("no job %s", job)
	}
	end := start + 1
	for end < len(lines) && !regexp.MustCompile(`^  [a-z][a-z-]*:$`).MatchString(lines[end]) {
		end++
	}
	return strings.TrimRight(strings.Join(lines[start:end], "\n"), "\n") + "\n"
}

// TestReleaseWorkflowPinnedJobs: every job is pinned verbatim, byte for byte, to
// testdata/release-workflow/<job>.txt: every step's name, uses, with, env, if and run, and every
// key a step could gain. Any change to a job fails until its golden file is changed in the same
// reviewed diff. sign holds the signing secrets and must run no repository code; gates decides
// whether anything runs at all; the others sign attestations, draft or publish.
func TestReleaseWorkflowPinnedJobs(t *testing.T) {
	wf := releaseWorkflow(t)
	entries, err := os.ReadDir(filepath.Join("..", "..", "testdata", "release-workflow"))
	if err != nil {
		t.Fatal(err)
	}
	var goldens []string
	for _, e := range entries {
		goldens = append(goldens, strings.TrimSuffix(e.Name(), ".txt"))
	}
	if want := slices.Sorted(slices.Values(releaseJobOrder)); !slices.Equal(goldens, want) {
		t.Errorf("golden files %q, want one per job %q", goldens, want)
	}
	for _, job := range releaseJobOrder {
		golden := filepath.Join("..", "..", "testdata", "release-workflow", job+".txt")
		want, err := os.ReadFile(golden)
		if err != nil {
			t.Fatal(err)
		}
		got := jobText(t, wf, job)
		if got == string(want) {
			continue
		}
		g, w := strings.Split(got, "\n"), strings.Split(string(want), "\n")
		for i := 0; i < len(g) || i < len(w); i++ {
			var a, b string
			if i < len(g) {
				a = g[i]
			}
			if i < len(w) {
				b = w[i]
			}
			if a != b {
				t.Errorf("job %s differs from %s at line %d:\n  workflow: %q\n  golden:   %q\nA change to this job is a review of it: update the golden file in the same diff.", job, golden, i+1, a, b)
				break
			}
		}
	}
}

// wantStepEnv is every step's env, in every job, exactly: a value that comes from a context
// (vars, the event, secrets, a step or job output) must be that expression, never a literal
// that would switch a check off.
var wantStepEnv = []string{
	"build: Build, unsigned: CLD_DEFAULT_BRANCH=${{ steps.branch.outputs.ref }}",
	"build: Fetch the annotated tag: FETCH_TOKEN=${{ github.token }}",
	"build: Release guard: CLD_DEFAULT_BRANCH=${{ steps.branch.outputs.ref }}",
	"gates: Check the tag and the repository: EVENT=${{ github.event_name }}",
	"gates: Check the tag and the repository: INPUT_TAG=${{ inputs.tag }}",
	"gates: Check the tag and the repository: REF_NAME=${{ github.ref_name }}",
	"gates: Check the tag and the repository: REF_TYPE=${{ github.ref_type }}",
	"gates: Check the tag and the repository: REPO_PRIVATE=${{ github.event.repository.private }}",
	"homebrew: Push Casks/cld.rb to the tap: GH_TOKEN=${{ steps.app.outputs.token }}",
	"homebrew: Push Casks/cld.rb to the tap: TAP=${{ steps.tap.outputs.owner }}/${{ steps.tap.outputs.name }}",
	"homebrew: The GitHub release must be published first: GH_TOKEN=${{ github.token }}",
	"homebrew: The release's files are this run's: GH_TOKEN=${{ github.token }}",
	"homebrew: The tag is the newest stable release: GH_TOKEN=${{ github.token }}",
	"npm: The GitHub release must be published first: GH_TOKEN=${{ github.token }}",
	"npm: The release's files are this run's: GH_TOKEN=${{ github.token }}",
	"npm: " + npmLatest + ": NODE_AUTH_TOKEN=${{ secrets.SDK_NPM_AUTH_TOKEN }}",
	"npm: " + npmPublish + ": DIST_TAG=${{ steps.disttag.outputs.dist_tag }}",
	"npm: " + npmPublish + ": NODE_AUTH_TOKEN=${{ secrets.SDK_NPM_AUTH_TOKEN }}",
	"packages: Check signing and notarisation: ALLOW_UNSIGNED=${{ vars.CLD_ALLOW_UNSIGNED_MACOS }}",
	"packages: Check signing and notarisation: CLD_MACOS_TEAM_ID=${{ vars.CLD_MACOS_TEAM_ID }}",
	"packages: Check signing and notarisation: EVENT=${{ github.event_name }}",
	"packages: Check signing and notarisation: SIGNED=${{ needs.sign.outputs.signed }}",
	"pypi: Skip the wheels PyPI has, refuse different ones: PYPI_JSON=https://pypi.org/pypi",
	"pypi: The GitHub release must be published first: GH_TOKEN=${{ github.token }}",
	"pypi: The release's files are this run's: GH_TOKEN=${{ github.token }}",
	"sign: Fetch the annotated tag: FETCH_TOKEN=${{ github.token }}",
	"sign: Rebuild, sign and notarise: MACOS_NOTARY_ISSUER_ID=${{ secrets.MACOS_NOTARY_ISSUER_ID }}",
	"sign: Rebuild, sign and notarise: MACOS_NOTARY_KEY=${{ secrets.MACOS_NOTARY_KEY }}",
	"sign: Rebuild, sign and notarise: MACOS_NOTARY_KEY_ID=${{ secrets.MACOS_NOTARY_KEY_ID }}",
	"sign: Rebuild, sign and notarise: MACOS_SIGN_P12=${{ secrets.MACOS_SIGN_P12 }}",
	"sign: Rebuild, sign and notarise: MACOS_SIGN_PASSWORD=${{ secrets.MACOS_SIGN_PASSWORD }}",
	"sign: Whether the signing secrets are set: ALLOW_UNSIGNED=${{ vars.CLD_ALLOW_UNSIGNED_MACOS }}",
	"sign: Whether the signing secrets are set: EVENT=${{ github.event_name }}",
	"sign: Whether the signing secrets are set: HAS_NOTARY_ISSUER_ID=${{ secrets.MACOS_NOTARY_ISSUER_ID != '' }}",
	"sign: Whether the signing secrets are set: HAS_NOTARY_KEY=${{ secrets.MACOS_NOTARY_KEY != '' }}",
	"sign: Whether the signing secrets are set: HAS_NOTARY_KEY_ID=${{ secrets.MACOS_NOTARY_KEY_ID != '' }}",
	"sign: Whether the signing secrets are set: HAS_SIGN_P12=${{ secrets.MACOS_SIGN_P12 != '' }}",
	"sign: Whether the signing secrets are set: HAS_SIGN_PASSWORD=${{ secrets.MACOS_SIGN_PASSWORD != '' }}",
}

// TestReleaseWorkflowStepEnv pins every step's env in every job (the workflow's and each job's
// env are pinned by TestReleaseWorkflowStructure).
func TestReleaseWorkflowStepEnv(t *testing.T) {
	wf := releaseTree(t)
	var got []string
	for _, job := range releaseJobOrder {
		for _, s := range wfSteps(t, wf, job) {
			v, ok := yget(s, "env")
			if !ok {
				continue
			}
			for _, l := range yflat(v) {
				got = append(got, job+": "+stepID(s)+": "+l)
			}
		}
	}
	slices.Sort(got)
	for _, l := range got {
		if !slices.Contains(wantStepEnv, l) {
			t.Errorf("a step env not reviewed: %s", l)
		}
	}
	for _, l := range wantStepEnv {
		if !slices.Contains(got, l) {
			t.Errorf("a step env missing or changed: %s", l)
		}
	}
}
