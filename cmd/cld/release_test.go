package main

import (
	"bufio"
	"bytes"
	"context"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/repotest"
)

// releaseTestTimeout bounds each release test, builds included, so a hung child cannot hang
// the run. On Windows it leaves the package inside the 20 minutes its CI job gives go test.
var releaseTestTimeout = limitFor(5*time.Minute, 12*time.Minute)

// The version package and the fixed stamps the release tests build with.
const (
	versionPkg   = "github.com/cloudinary/cloudinary-cli/v2/internal/version"
	stampVersion = "1.2.3-test"
	stampCommit  = "abc1234"
	stampDate    = "2026-01-02T03:04:05Z"
)

// syftVersion is the SBOM tool's pinned version, in .goreleaser.yaml's hook and sboms.cmd.
const syftVersion = "v1.57.2"

// buildTags are the tags every build of cld uses (Makefile GOTAGS, .goreleaser.yaml flags):
// godbus_no_tcp leaves the D-Bus TCP transports out.
const buildTags = "godbus_no_tcp"

// releaseLDFlags are the -X stamps of .goreleaser.yaml with fixed values.
var releaseLDFlags = "-X " + versionPkg + ".Version=" + stampVersion +
	" -X " + versionPkg + ".Commit=" + stampCommit +
	" -X " + versionPkg + ".Date=" + stampDate

// skipUnlessLong skips release tests under -short: they run `go build` and child processes,
// which is too slow for the quick loop, as for TestStartTime. `make check` runs them.
func skipUnlessLong(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("release test builds binaries; skipped under -short")
	}
}

// yamlValues reads a YAML file into a map from a dotted key path (such as "builds.goos") to
// every scalar found at that path, in file order. It is NOT a YAML parser: it reads our own
// .goreleaser.yaml, which keeps to "key: value" lines, "- item" and "- key: value" list items,
// and one-line "[a, b]" lists. List items do not add to the path, so values from every item of a
// list are merged. Anchors, block scalars and multi-line flow collections are not supported.
func yamlValues(t *testing.T, path string) map[string][]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	type level struct {
		indent int
		key    string
	}
	keyLine := regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*):(?:\s+(.*))?$`)
	var stack []level
	out := map[string][]string{}
	pathOf := func(key string) string {
		parts := make([]string, 0, len(stack)+1)
		for _, l := range stack {
			parts = append(parts, l.key)
		}
		if key != "" {
			parts = append(parts, key)
		}
		return strings.Join(parts, ".")
	}
	pop := func(indent int) {
		for len(stack) > 0 && stack[len(stack)-1].indent >= indent {
			stack = stack[:len(stack)-1]
		}
	}
	add := func(p, v string) {
		v = strings.TrimSpace(v)
		if i := strings.Index(v, " #"); i >= 0 {
			v = strings.TrimSpace(v[:i])
		}
		if strings.HasPrefix(v, "[") && strings.HasSuffix(v, "]") {
			for item := range strings.SplitSeq(strings.Trim(v, "[]"), ",") {
				if item = strings.TrimSpace(item); item != "" {
					out[p] = append(out[p], unquote(item))
				}
			}
			return
		}
		out[p] = append(out[p], unquote(v))
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), " \t")
		content := strings.TrimLeft(line, " ")
		if content == "" || strings.HasPrefix(content, "#") {
			continue
		}
		indent := len(line) - len(content)
		if rest, ok := strings.CutPrefix(content, "- "); ok || content == "-" {
			pop(indent)
			indent += 2
			content = strings.TrimSpace(rest)
			if !keyLine.MatchString(content) {
				add(pathOf(""), content) // a scalar list item
				continue
			}
		}
		m := keyLine.FindStringSubmatch(content)
		if m == nil {
			t.Fatalf("%s: line not understood by this reader: %q", path, line)
		}
		pop(indent)
		if m[2] == "" {
			stack = append(stack, level{indent, m[1]})
			continue
		}
		add(pathOf(m[1]), m[2])
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func unquote(s string) string {
	if len(s) >= 2 && (s[0] == '"' && s[len(s)-1] == '"' || s[0] == '\'' && s[len(s)-1] == '\'') {
		return s[1 : len(s)-1]
	}
	return s
}

// wantGoreleaser is the whole of .goreleaser.yaml, every key and value, flattened (yflat).
// The release workflow's signing step runs goreleaser on this file with the signing secrets in
// its environment, so any key or value that can run something or change what the toolchain
// does there (build env, flags, ldflags, gcflags, asmflags, tags, hooks of any kind, before,
// signs, notarize, sboms commands and arguments, gomod, top-level env, binary and main paths,
// templates) must be exactly what was reviewed: a new or changed line here is a review of the
// signing job. Comments and layout are free.
var wantGoreleaser = []string{
	"archives[0].builds_info.mtime={{ .CommitDate }}",
	"archives[0].files[0].info.mtime={{ .CommitDate }}",
	"archives[0].files[0].src=README.md",
	"archives[0].files[1].info.mtime={{ .CommitDate }}",
	"archives[0].files[1].src=THIRD_PARTY_LICENSES",
	"archives[0].files[2].dst=completions",
	"archives[0].files[2].info.mtime={{ .CommitDate }}",
	"archives[0].files[2].src=completions/*",
	"archives[0].format_overrides[0].formats[0]=zip",
	"archives[0].format_overrides[0].goos=windows",
	"archives[0].formats[0]=tar.gz",
	"archives[0].id=cld",
	"archives[0].ids[0]=cld",
	"archives[0].name_template=cld_{{ .Version }}_{{ .Os }}_{{ .Arch }}",
	"before.hooks[0]=sh -c 'test \"{{ .IsSnapshot }}\" = true || CGO_ENABLED=0 go run -tags=godbus_no_tcp ./internal/releaseguard --tag \"{{ .Tag }}\" --version \"{{ .Version }}\" --default-branch \"{{ envOrDefault \"CLD_DEFAULT_BRANCH\" \"origin/v2\" }}\"'",
	"before.hooks[1]=sh -c 'test \"{{ .IsSnapshot }}\" = true || CGO_ENABLED=0 GOTOOLCHAIN=\"$(go env GOVERSION)\" GOBIN=\"$PWD/bin/tools/syft-v1.57.2\" go install github.com/anchore/syft/cmd/syft@v1.57.2'",
	"before.hooks[2]=sh -c 'rm -rf completions && d=$(mktemp -d) || exit 1; CGO_ENABLED=0 go build -tags=godbus_no_tcp -o \"$d/cld\" ./cmd/cld && sh scripts/gen-completions.sh \"$d/cld\" completions; s=$?; rm -rf \"$d\"; exit $s'",
	"builds[0].binary=cld",
	"builds[0].env[0]=CGO_ENABLED=0",
	"builds[0].flags[0]=-trimpath",
	"builds[0].flags[1]=-tags=godbus_no_tcp",
	"builds[0].goarch[0]=amd64",
	"builds[0].goarch[1]=arm64",
	"builds[0].goos[0]=linux",
	"builds[0].goos[1]=darwin",
	"builds[0].goos[2]=windows",
	"builds[0].id=cld",
	"builds[0].ldflags[0]=-X github.com/cloudinary/cloudinary-cli/v2/internal/version.Version={{ .Version }}",
	"builds[0].ldflags[1]=-X github.com/cloudinary/cloudinary-cli/v2/internal/version.Commit={{ .ShortCommit }}",
	"builds[0].ldflags[2]=-X github.com/cloudinary/cloudinary-cli/v2/internal/version.Date={{ .CommitDate }}",
	"builds[0].main=./cmd/cld",
	"builds[0].mod_timestamp={{ .CommitTimestamp }}",
	"changelog.disable=true",
	"checksum.algorithm=sha256",
	"env[0]=CLD_RELEASE_REPO={{ envOrDefault \"CLD_RELEASE_REPO\" \"" + releaseRepoToken + "\" }}",
	"checksum.name_template=checksums.txt",
	"homebrew_casks[0].binaries[0]=cld",
	"homebrew_casks[0].completions.bash=completions/cld.bash",
	"homebrew_casks[0].completions.fish=completions/cld.fish",
	"homebrew_casks[0].completions.zsh=completions/_cld",
	"homebrew_casks[0].description=Cloudinary command-line interface",
	"homebrew_casks[0].homepage=https://cloudinary.com",
	"homebrew_casks[0].ids[0]=cld",
	"homebrew_casks[0].name=cld",
	"homebrew_casks[0].repository.name={{ index (split (envOrDefault \"CLD_HOMEBREW_TAP\" \"cloudinary/homebrew-tap\") \"/\") 1 }}",
	"homebrew_casks[0].repository.owner={{ index (split (envOrDefault \"CLD_HOMEBREW_TAP\" \"cloudinary/homebrew-tap\") \"/\") 0 }}",
	"homebrew_casks[0].repository.token={{ envOrDefault \"HOMEBREW_TAP_TOKEN\" \"\" }}",
	"homebrew_casks[0].skip_upload={{ if and (eq (envOrDefault \"CLD_GORELEASER_PUBLISH\" \"\") \"1\") (isEnvSet \"HOMEBREW_TAP_TOKEN\") (isEnvSet \"MACOS_NOTARY_KEY\") }}false{{ else }}true{{ end }}",
	"homebrew_casks[0].url.template=https://github.com/{{ .Env.CLD_RELEASE_REPO }}/releases/download/{{ .Tag }}/{{ .ArtifactName }}",
	"notarize.macos[0].enabled={{ and (isEnvSet \"MACOS_SIGN_P12\") (isEnvSet \"MACOS_SIGN_PASSWORD\") }}",
	"notarize.macos[0].ids[0]=cld",
	"notarize.macos[0].notarize.issuer_id={{ envOrDefault \"MACOS_NOTARY_ISSUER_ID\" \"\" }}",
	"notarize.macos[0].notarize.key={{ envOrDefault \"MACOS_NOTARY_KEY\" \"\" }}",
	"notarize.macos[0].notarize.key_id={{ envOrDefault \"MACOS_NOTARY_KEY_ID\" \"\" }}",
	"notarize.macos[0].notarize.timeout=20m",
	"notarize.macos[0].notarize.wait=true",
	"notarize.macos[0].sign.certificate={{ .Env.MACOS_SIGN_P12 }}",
	"notarize.macos[0].sign.password={{ .Env.MACOS_SIGN_PASSWORD }}",
	"project_name=cld",
	"release.disable={{ ne (envOrDefault \"CLD_GORELEASER_PUBLISH\" \"\") \"1\" }}",
	"release.draft=true",
	"release.github.name={{ index (split .Env.CLD_RELEASE_REPO \"/\") 1 }}",
	"release.github.owner={{ index (split .Env.CLD_RELEASE_REPO \"/\") 0 }}",
	"release.name_template=cld {{ .Tag }}",
	"release.prerelease=auto",
	"sboms[0].args[0]=scan",
	"sboms[0].args[1]=$artifact",
	"sboms[0].args[2]=--output",
	"sboms[0].args[3]=spdx-json=$document",
	"sboms[0].artifacts=archive",
	"sboms[0].cmd=../bin/tools/syft-v1.57.2/syft",
	"sboms[0].disable={{ .IsSnapshot }}",
	"sboms[0].env[0]=SYFT_FILE_METADATA_CATALOGER_ENABLED=true",
	"sboms[0].env[1]=SYFT_CHECK_FOR_APP_UPDATE=false",
	"sboms[0].id=archive",
	"version=2",
}

// releaseRepoToken stands in wantGoreleaser for CLD_RELEASE_REPO's value in
// packaging/release.env, so the repository's name is written in that file only.
const releaseRepoToken = "<CLD_RELEASE_REPO>"

// TestReleaseConfig checks .goreleaser.yaml and the Makefile's pin of goreleaser without
// running goreleaser.
func TestReleaseConfig(t *testing.T) {
	root := filepath.Join("..", "..")
	repo := releaseParams(t)["CLD_RELEASE_REPO"]
	wantGR := make([]string, len(wantGoreleaser))
	for i, l := range wantGoreleaser {
		wantGR[i] = strings.ReplaceAll(l, releaseRepoToken, repo)
	}
	if got := yflat(readYAML(t, filepath.Join(root, ".goreleaser.yaml"))); !slices.Equal(got, wantGR) {
		for _, l := range got {
			if !slices.Contains(wantGR, l) {
				t.Errorf(".goreleaser.yaml has %q, which has not been reviewed for the signing job", l)
			}
		}
		for _, l := range wantGR {
			if !slices.Contains(got, l) {
				t.Errorf(".goreleaser.yaml lacks %q", l)
			}
		}
	}
	skipUnlessLong(t)
	v := yamlValues(t, filepath.Join(root, ".goreleaser.yaml"))

	want := func(key string, values ...string) {
		t.Helper()
		got := v[key]
		for _, w := range values {
			if !slices.Contains(got, w) {
				t.Errorf("%s: %q missing (have %q)", key, w, got)
			}
		}
	}
	exactly := func(key string, values ...string) {
		t.Helper()
		got := slices.Clone(v[key])
		slices.Sort(got)
		w := slices.Clone(values)
		slices.Sort(w)
		if !slices.Equal(got, w) {
			t.Errorf("%s: got %q, want %q", key, v[key], values)
		}
	}

	exactly("version", "2")
	exactly("builds.main", "./cmd/cld")
	exactly("builds.binary", "cld")
	exactly("builds.goos", "linux", "darwin", "windows")
	exactly("builds.goarch", "amd64", "arm64")
	want("builds.env", "CGO_ENABLED=0")
	want("builds.flags", "-trimpath", "-tags="+buildTags)
	exactly("builds.mod_timestamp", "{{ .CommitTimestamp }}")
	for _, f := range []string{"-s", "-w"} {
		for _, l := range v["builds.ldflags"] {
			if slices.Contains(strings.Fields(l), f) {
				t.Errorf("builds.ldflags strips the binary with %s; stripping is not decided", f)
			}
		}
	}
	stamps := map[string]string{"Version": "{{ .Version }}", "Commit": "{{ .ShortCommit }}", "Date": "{{ .CommitDate }}"}
	for name, tmpl := range stamps {
		want("builds.ldflags", "-X "+versionPkg+"."+name+"="+tmpl)
	}

	exactly("archives.name_template", "cld_{{ .Version }}_{{ .Os }}_{{ .Arch }}")
	exactly("archives.formats", "tar.gz")
	exactly("archives.format_overrides.goos", "windows")
	exactly("archives.format_overrides.formats", "zip")
	want("archives.files.src", "README.md", "THIRD_PARTY_LICENSES", "completions/*")
	exactly("archives.files.dst", "completions")
	// Three hooks: the release guard and the SBOM tool, both for a release proper only, then the
	// completion scripts, generated before the archives by a host binary.
	hooks := v["before.hooks"]
	if len(hooks) != 3 {
		t.Fatalf("before.hooks: %q, want three hooks", hooks)
	}
	const notSnapshot = `sh -c 'test "{{ .IsSnapshot }}" = true || `
	for i, part := range []string{
		"CGO_ENABLED=0 go run -tags=" + buildTags + ` ./internal/releaseguard --tag "{{ .Tag }}" --version "{{ .Version }}" --default-branch "{{ envOrDefault "CLD_DEFAULT_BRANCH" "origin/v2" }}"'`,
		`CGO_ENABLED=0 GOTOOLCHAIN="$(go env GOVERSION)" GOBIN="$PWD/bin/tools/syft-` + syftVersion + `" go install github.com/anchore/syft/cmd/syft@` + syftVersion + `'`,
	} {
		if hooks[i] != notSnapshot+part {
			t.Errorf("before.hooks[%d]: %q, want %q", i, hooks[i], notSnapshot+part)
		}
	}
	completions := hooks[2]
	// The host build carries the release build tags too.
	for _, part := range []string{"rm -rf completions &&", "go build -tags=" + buildTags + " -o \"$d/cld\" ./cmd/cld &&",
		"sh scripts/gen-completions.sh \"$d/cld\" completions; s=$?; rm -rf \"$d\"; exit $s"} {
		if !strings.Contains(completions, part) {
			t.Errorf("before.hooks: %q lacks %q", completions, part)
		}
	}
	if strings.Contains(completions, "GOOS") || strings.Contains(completions, "GOARCH") {
		t.Errorf("before.hooks: %q must build for this machine", completions)
	}
	ignore, err := os.ReadFile(filepath.Join(root, ".gitignore"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(strings.Split(string(ignore), "\n"), "/completions/") {
		t.Error(".gitignore does not ignore /completions/")
	}

	exactly("checksum.name_template", "checksums.txt")
	exactly("checksum.algorithm", "sha256")
	exactly("changelog.disable", "true")

	// A draft GitHub release, a pre-release for a tag with a hyphen.
	exactly("release.draft", "true")
	exactly("release.prerelease", "auto")
	// goreleaser publishes nothing unless CLD_GORELEASER_PUBLISH=1, whatever tokens are set.
	exactly("release.disable", `{{ ne (envOrDefault "CLD_GORELEASER_PUBLISH" "") "1" }}`)
	if _, ok := v["release.replace_existing_draft"]; ok {
		t.Error("release.replace_existing_draft deletes the notes written on a draft")
	}
	// Signing and notarisation only with the certificate, the cask upload only with the tap
	// token and notarisation, SBOMs only for a release proper.
	exactly("notarize.macos.enabled", `{{ and (isEnvSet "MACOS_SIGN_P12") (isEnvSet "MACOS_SIGN_PASSWORD") }}`)
	exactly("notarize.macos.ids", "cld")
	exactly("homebrew_casks.skip_upload", `{{ if and (eq (envOrDefault "CLD_GORELEASER_PUBLISH" "") "1") (isEnvSet "HOMEBREW_TAP_TOKEN") (isEnvSet "MACOS_NOTARY_KEY") }}false{{ else }}true{{ end }}`)
	exactly("homebrew_casks.repository.token", `{{ envOrDefault "HOMEBREW_TAP_TOKEN" "" }}`)
	exactly("sboms.disable", "{{ .IsSnapshot }}")
	exactly("sboms.cmd", "../bin/tools/syft-"+syftVersion+"/syft")
	for key := range v {
		top, _, _ := strings.Cut(key, ".")
		switch top {
		case "brews", "scoops", "nfpms", "dockers", "dockers_v2", "docker_manifests",
			"signs", "binary_signs", "docker_signs", "publishers", "blobs", "uploads",
			"announce", "npms", "winget", "aurs", "snapcrafts", "chocolateys", "nix", "krews":
			t.Errorf(".goreleaser.yaml has %q: not a channel of the first release", top)
		}
	}

	// The signing step of the release workflow reads this file with the signing secrets in its
	// environment: nothing in it may run code there, or read those secrets but notarize.
	raw, err := os.ReadFile(filepath.Join(root, ".goreleaser.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"readFile", "mustReadFile", "env_files"} {
		if strings.Contains(string(raw), f) {
			t.Errorf(".goreleaser.yaml uses %s", f)
		}
	}
	const caskGate = `{{ if and (eq (envOrDefault "CLD_GORELEASER_PUBLISH" "") "1") (isEnvSet "HOMEBREW_TAP_TOKEN") (isEnvSet "MACOS_NOTARY_KEY") }}false{{ else }}true{{ end }}`
	for key, values := range v {
		parts := strings.Split(key, ".")
		top := parts[0]
		if slices.Contains(parts, "hooks") && key != "before.hooks" {
			t.Errorf(".goreleaser.yaml has %s: the only hooks allowed are before.hooks, which the signing step skips", key)
		}
		if top == "builds" && len(parts) > 1 && slices.Contains([]string{"gobinary", "tool", "command", "builder"}, parts[1]) {
			t.Errorf(".goreleaser.yaml has %s: the build must be plain go build", key)
		}
		// env names the release repository once, and nothing else: every pipe, signing
		// included, sees it.
		if top == "env" && (len(values) != 1 || !strings.HasPrefix(values[0], "CLD_RELEASE_REPO={{ envOrDefault \"CLD_RELEASE_REPO\" ")) {
			t.Errorf(".goreleaser.yaml env: %q, want the one CLD_RELEASE_REPO default", values)
		}
		if !slices.Contains([]string{"version", "project_name", "env", "before", "builds", "notarize", "archives", "checksum",
			"sboms", "release", "changelog", "homebrew_casks"}, top) {
			t.Errorf(".goreleaser.yaml has a section %q the signing step has not been reviewed for", top)
		}
		for _, val := range values {
			if strings.Contains(val, "MACOS_") && top != "notarize" && (key != "homebrew_casks.skip_upload" || val != caskGate) {
				t.Errorf(".goreleaser.yaml reads a MACOS_ variable outside notarize: %s: %s", key, val)
			}
		}
	}

	mk, err := os.ReadFile(filepath.Join(root, "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	pin := regexp.MustCompile(`(?m)^GORELEASER_VERSION := v\d+\.\d+\.\d+$`)
	if !pin.Match(mk) {
		t.Error("Makefile does not pin GORELEASER_VERSION to an exact vX.Y.Z")
	}
	if !strings.Contains(string(mk), "go run github.com/goreleaser/goreleaser/v2@$(GORELEASER_VERSION)") {
		t.Error("Makefile does not run goreleaser through go run at the pinned version")
	}
	if strings.Contains(string(mk), "@latest") {
		t.Error("Makefile uses @latest")
	}
	// Every goreleaser run in the Makefile publishes nothing.
	runs := regexp.MustCompile(`(?m)^\t\$\(GORELEASER\) release .*$`).FindAllString(string(mk), -1)
	if len(runs) != 2 {
		t.Errorf("Makefile runs goreleaser release %d times, want 2 (release-snapshot, release-dry-run): %q", len(runs), runs)
	}
	for _, r := range runs {
		if !regexp.MustCompile(`--snapshot .*--skip=publish(,|$| )`).MatchString(r) {
			t.Errorf("Makefile line %q does not pass --snapshot and --skip=publish", r)
		}
	}
	for _, target := range []string{"release-snapshot", "release-dry-run"} {
		re := regexp.MustCompile(`(?m)^` + target + `:\n\t\$\(GORELEASER\) release --snapshot --clean --skip=publish`)
		if !re.Match(mk) {
			t.Errorf("make %s does not start with a snapshot that skips publishing", target)
		}
		// goreleaser writes one checksum file (SHA-256); the SHA-512 file follows it at once.
		re = regexp.MustCompile(`(?m)^` + target + `:\n\t\$\(GORELEASER\) release [^\n]*\n\tpython3 packaging/sha512sums\.py\n`)
		if !re.Match(mk) {
			t.Errorf("make %s does not write checksums.sha512.txt right after goreleaser", target)
		}
	}
	if !strings.Contains(string(mk), "\tpython3 packaging/test_sha512sums.py\n") {
		t.Error("make release-packages-test does not run packaging/test_sha512sums.py")
	}
	gomod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(gomod), "goreleaser") {
		t.Error("go.mod names goreleaser; it is a build tool, run with go run")
	}
}

// TestMakefileBuildTags checks that every Makefile line that builds, tests, vets, lints or scans
// the module passes the build tags, and that make check scans the macOS and Windows code paths
// with a scanner built for this machine.
func TestMakefileBuildTags(t *testing.T) {
	mk, err := os.ReadFile(filepath.Join("..", "..", "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(mk)
	if !regexp.MustCompile(`(?m)^GOTAGS := ` + buildTags + `$`).MatchString(text) {
		t.Errorf("Makefile does not set GOTAGS := %s", buildTags)
	}
	if !regexp.MustCompile(`(?m)^TAGS := -tags \$\(GOTAGS\)$`).MatchString(text) {
		t.Error("Makefile does not set TAGS := -tags $(GOTAGS)")
	}
	commands := regexp.MustCompile(`\bgo (build|test|vet|list) |golangci-lint run|\$\(GOVULNCHECK\) `)
	checked := 0
	for i, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") || !commands.MatchString(line) {
			continue
		}
		checked++
		for _, m := range commands.FindAllStringIndex(line, -1) {
			rest := strings.TrimLeft(line[m[1]:], " ")
			if !strings.HasPrefix(rest, "$(TAGS)") && !strings.HasPrefix(rest, "--build-tags $(GOTAGS)") {
				t.Errorf("Makefile line %d runs %q without the build tags: %s", i+1, line[m[0]:m[1]], strings.TrimSpace(line))
			}
		}
	}
	if checked < 8 {
		t.Errorf("found only %d tool lines in the Makefile; the check is out of step with it", checked)
	}
	for _, goos := range []string{"darwin", "windows"} {
		if !strings.Contains(text, "GOOS="+goos+" $(GOVULNCHECK) $(TAGS) ./...") {
			t.Errorf("make vuln does not scan GOOS=%s", goos)
		}
	}
	if !regexp.MustCompile(`(?m)^vuln: \$\(GOVULNCHECK\)$`).MatchString(text) ||
		!strings.Contains(text, "go install golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)") {
		t.Error("make vuln does not use a govulncheck built for this machine at the pinned version")
	}
	if !regexp.MustCompile(`(?m)^check: vet lint test vuln$`).MatchString(text) {
		t.Error("make check no longer runs vet, lint, test and vuln")
	}
}

// buildRelease builds ./cmd/cld with the release flags for goos/goarch into out, with extra
// environment entries (such as GOCACHE).
func buildRelease(ctx context.Context, t *testing.T, goos, goarch, out string, extraEnv ...string) {
	t.Helper()
	buildReleaseIn(ctx, t, "", goos, goarch, out, extraEnv...)
}

// buildReleaseIn is buildRelease run in dir, a cmd/cld directory ("" is this one).
func buildReleaseIn(ctx context.Context, t *testing.T, dir, goos, goarch, out string, extraEnv ...string) {
	t.Helper()
	cmd := exec.CommandContext(ctx, "go", "build", "-trimpath", "-tags="+buildTags, "-ldflags", releaseLDFlags, "-o", out, ".")
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "CGO_ENABLED=0", "GOOS="+goos, "GOARCH="+goarch)
	cmd.Env = append(cmd.Env, extraEnv...)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build %s/%s: %v\n%s", goos, goarch, err, b)
	}
}

// TestReleaseBuild builds linux/amd64 twice with the release flags and checks the binaries are
// byte for byte the same, that the stamps are reported, and how the binary was built. The
// second build uses an empty build cache, so it is a
// full rebuild rather than a copy of the first. Both build from one copy of the module's
// sources (snapshotSource), so a file edited in the working tree while the test runs cannot
// make the two builds' inputs differ: the claim is that the same sources give the same bytes.
func TestReleaseBuild(t *testing.T) {
	skipUnlessLong(t)
	ctx, cancel := context.WithTimeout(context.Background(), releaseTestTimeout)
	defer cancel()

	src := filepath.Join(snapshotSource(t), "cmd", "cld")
	first := filepath.Join(t.TempDir(), "cld")
	second := filepath.Join(t.TempDir(), "cld")
	buildReleaseIn(ctx, t, src, "linux", "amd64", first)
	buildReleaseIn(ctx, t, src, "linux", "amd64", second, "GOCACHE="+t.TempDir())
	a, err := os.ReadFile(first)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(second)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Errorf("two release builds differ (%d and %d bytes)", len(a), len(b))
	}
	t.Logf("linux/amd64 release build: %d bytes", len(a))

	info, err := buildinfo.ReadFile(first)
	if err != nil {
		t.Fatal(err)
	}
	settings := map[string]string{}
	for _, s := range info.Settings {
		settings[s.Key] = s.Value
	}
	if settings["CGO_ENABLED"] != "0" {
		t.Errorf("CGO_ENABLED = %q, want 0", settings["CGO_ENABLED"])
	}
	if settings["-trimpath"] != "true" {
		t.Errorf("-trimpath = %q, want true", settings["-trimpath"])
	}
	if settings["-tags"] != buildTags {
		t.Errorf("-tags = %q, want %q", settings["-tags"], buildTags)
	}
	for _, dep := range info.Deps {
		if strings.Contains(dep.Path, "cloudinary-go") {
			t.Errorf("the binary links %s", dep.Path)
		}
	}

	bin := first
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		bin = filepath.Join(t.TempDir(), "cld")
		if runtime.GOOS == "windows" {
			bin += ".exe"
		}
		buildRelease(ctx, t, runtime.GOOS, runtime.GOARCH, bin)
	}
	cmd := exec.CommandContext(ctx, bin, "--version", "--json")
	cmd.Env = []string{"HOME=" + t.TempDir()}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("cld --version --json: %v\n%s", err, stderr.String())
	}
	var got map[string]string
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("stdout is not one JSON object: %v\n%s", err, stdout.String())
	}
	wantStamps := map[string]string{"version": stampVersion, "commit": stampCommit, "date": stampDate}
	for k, w := range wantStamps {
		if got[k] != w {
			t.Errorf("--version %s = %q, want %q", k, got[k], w)
		}
	}
}

// snapshotSource copies what a build of cld reads from the module, go.mod, go.sum and the
// cmd and internal trees (embedded files included: go:embed cannot reach outside a
// package's directory), into a new temporary directory and returns it. It is outside any
// repository, so the builds carry no VCS stamp, the same for both. Only regular files and
// directories are copied; anything else fails the test, so nothing is silently left out.
func snapshotSource(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	for _, name := range []string{"go.mod", "go.sum", "cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, name), func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			to := filepath.Join(dst, rel)
			switch {
			case d.IsDir():
				return os.MkdirAll(to, 0o755)
			case d.Type().IsRegular():
				data, err := os.ReadFile(p)
				if err != nil {
					return err
				}
				return os.WriteFile(to, data, 0o644)
			}
			return fmt.Errorf("%s is neither a file nor a directory", rel)
		})
		if err != nil {
			t.Fatalf("copying the sources: %v", err)
		}
	}
	return dst
}

// TestReleaseCrossBuild builds two of the six release targets with the release flags, as a
// quick check; `make cross` and `make release-snapshot` build all six.
func TestReleaseCrossBuild(t *testing.T) {
	skipUnlessLong(t)
	ctx, cancel := context.WithTimeout(context.Background(), releaseTestTimeout)
	defer cancel()
	for _, target := range [][2]string{{"windows", "arm64"}, {"darwin", "arm64"}} {
		buildRelease(ctx, t, target[0], target[1], filepath.Join(t.TempDir(), "cld"))
	}
}

// TestInstallScript runs scripts/install_test.sh against a binary built for this machine. It needs
// a POSIX sh, tar and sha256sum or shasum, so not Windows. When dash is installed it runs
// install.sh with dash too, to catch bash-only syntax.
func TestInstallScript(t *testing.T) {
	skipUnlessLong(t)
	if runtime.GOOS == "windows" {
		t.Skip("the install script is for Linux and macOS; Windows uses the zip by hand")
	}
	ctx, cancel := context.WithTimeout(context.Background(), releaseTestTimeout)
	defer cancel()
	bin := filepath.Join(t.TempDir(), "cld")
	buildRelease(ctx, t, runtime.GOOS, runtime.GOARCH, bin)
	script := filepath.Join("..", "..", "scripts", "install_test.sh")

	shells := []string{"sh"}
	if _, err := exec.LookPath("dash"); err == nil {
		shells = append(shells, "dash")
	}
	for _, sh := range shells {
		if out, err := exec.CommandContext(ctx, sh, "-n", filepath.Join("..", "..", "scripts", "install.sh")).CombinedOutput(); err != nil {
			t.Errorf("%s -n install.sh: %v\n%s", sh, err, out)
		}
		cmd := exec.CommandContext(ctx, "sh", script, bin)
		cmd.Env = append(cmd.Environ(), "INSTALL_SH_SHELL="+sh, "TMPDIR="+t.TempDir())
		out, err := cmd.CombinedOutput()
		t.Logf("install_test.sh with %s:\n%s", sh, out)
		if err != nil {
			t.Errorf("install_test.sh with %s: %v", sh, err)
		}
	}
}

// TestSHA512Sums runs packaging/test_sha512sums.py: packaging/sha512sums.py writes
// checksums.sha512.txt for exactly the files checksums.txt lists, the packaging refuses a missing
// or wrong one, and the release workflow's own shell line writes the same file.
func TestSHA512Sums(t *testing.T) {
	skipUnlessLong(t)
	ctx, cancel := context.WithTimeout(context.Background(), releaseTestTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "python3", filepath.Join("..", "..", "packaging", "test_sha512sums.py"))
	cmd.Env = append(cmd.Environ(), "TMPDIR="+t.TempDir(), "PYTHONDONTWRITEBYTECODE=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Errorf("test_sha512sums.py: %v\n%s", err, out)
	}
}

// TestGenCompletions runs scripts/gen-completions.sh, as the goreleaser hook does, against a
// binary built for this machine, and checks the four scripts it writes; a bad
// binary path or a missing argument fails, writing nothing.
func TestGenCompletions(t *testing.T) {
	skipUnlessLong(t)
	if runtime.GOOS == "windows" {
		t.Skip("the release hook runs on Linux and macOS")
	}
	ctx, cancel := context.WithTimeout(context.Background(), releaseTestTimeout)
	defer cancel()
	bin := filepath.Join(t.TempDir(), "cld")
	buildRelease(ctx, t, runtime.GOOS, runtime.GOARCH, bin)
	script := filepath.Join("..", "..", "scripts", "gen-completions.sh")
	if out, err := exec.CommandContext(ctx, "sh", "-n", script).CombinedOutput(); err != nil {
		t.Fatalf("sh -n: %v\n%s", err, out)
	}
	out := filepath.Join(t.TempDir(), "completions")
	if b, err := exec.CommandContext(ctx, "sh", script, bin, out).CombinedOutput(); err != nil {
		t.Fatalf("gen-completions.sh: %v\n%s", err, b)
	}
	markers := map[string]string{
		"cld.bash": "# bash completion V2 for cld", "_cld": "#compdef cld",
		"cld.fish": "# fish completion for cld", "cld.ps1": "# powershell completion for cld",
	}
	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if want := []string{"_cld", "cld.bash", "cld.fish", "cld.ps1"}; !slices.Equal(names, want) {
		t.Errorf("files %q, want %q", names, want)
	}
	for name, marker := range markers {
		data, err := os.ReadFile(filepath.Join(out, name))
		if err != nil || len(data) == 0 || !bytes.HasPrefix(data, []byte(marker)) {
			t.Errorf("%s: %v, %d bytes, starts %.40q", name, err, len(data), data)
		}
	}
	// A bare name is refused: the file checked must be the file run, never one on PATH.
	if b, err := exec.CommandContext(ctx, "sh", script, "cld", t.TempDir()).CombinedOutput(); err == nil ||
		!strings.Contains(string(b), "not a bare name") {
		t.Errorf("gen-completions.sh cld: %v, %s", err, b)
	}
	// A binary that fails for one shell: the run fails and leaves none of the files it wrote.
	fake := filepath.Join(t.TempDir(), "fake-cld")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\n[ \"$2\" = zsh ] && { echo partial; exit 3; }\necho \"# $2 script\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	partial := filepath.Join(t.TempDir(), "out")
	if b, err := exec.CommandContext(ctx, "sh", script, fake, partial).CombinedOutput(); err == nil ||
		!strings.Contains(string(b), "cld completion zsh failed") {
		t.Errorf("gen-completions.sh with a failing shell: %v, %s", err, b)
	}
	if left, _ := os.ReadDir(partial); len(left) != 0 {
		t.Errorf("a failed run left %d files in the output directory", len(left))
	}
	for _, args := range [][]string{{}, {bin}, {filepath.Join(t.TempDir(), "absent"), filepath.Join(t.TempDir(), "x")}} {
		cmd := exec.CommandContext(ctx, "sh", append([]string{script}, args...)...)
		if b, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(b), "gen-completions.sh:") {
			t.Errorf("gen-completions.sh %q: %v, %s", args, err, b)
		}
	}
}

// TestGenCompletionsHookCleansUp runs the goreleaser before hook where the build fails (a
// directory with no cmd/cld): the hook fails and its temporary directory is gone.
func TestGenCompletionsHookCleansUp(t *testing.T) {
	skipUnlessLong(t)
	if runtime.GOOS == "windows" {
		t.Skip("the release hook runs on Linux and macOS")
	}
	v := yamlValues(t, filepath.Join("..", "..", ".goreleaser.yaml"))
	var hook []string
	for _, h := range v["before.hooks"] {
		if strings.Contains(h, "gen-completions.sh") {
			hook = append(hook, h)
		}
	}
	if len(hook) != 1 || !strings.HasPrefix(hook[0], "sh -c '") || !strings.HasSuffix(hook[0], "'") {
		t.Fatalf("before.hooks: %q", hook)
	}
	ctx, cancel := context.WithTimeout(context.Background(), releaseTestTimeout)
	defer cancel()
	work, tmp := t.TempDir(), t.TempDir()
	cmd := exec.CommandContext(ctx, "sh", "-c", strings.TrimSuffix(strings.TrimPrefix(hook[0], "sh -c '"), "'"))
	cmd.Dir = work
	cmd.Env = append(cmd.Environ(), "TMPDIR="+tmp)
	if b, err := cmd.CombinedOutput(); err == nil {
		t.Errorf("the hook succeeded with no cmd/cld: %s", b)
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Errorf("the hook left %d entries in TMPDIR", len(left))
	}
}

// TestReleaseHooksSkipSnapshots runs the release guard and SBOM tool hooks as goreleaser would
// for a snapshot (nothing runs) and the guard hook for a release proper (the guard runs; in an
// empty directory, go run fails).
func TestReleaseHooksSkipSnapshots(t *testing.T) {
	skipUnlessLong(t)
	if runtime.GOOS == "windows" {
		t.Skip("the release hooks run on Linux and macOS")
	}
	v := yamlValues(t, filepath.Join("..", "..", ".goreleaser.yaml"))
	hooks := v["before.hooks"]
	if len(hooks) != 3 {
		t.Fatalf("before.hooks: %q", hooks)
	}
	ctx, cancel := context.WithTimeout(context.Background(), releaseTestTimeout)
	defer cancel()
	expand := func(hook, snapshot string) string {
		r := strings.NewReplacer("{{ .IsSnapshot }}", snapshot, "{{ .Tag }}", "v2.0.0-beta.1", "{{ .Version }}", "2.0.0-beta.1")
		return strings.TrimSuffix(strings.TrimPrefix(r.Replace(hook), "sh -c '"), "'")
	}
	for i, hook := range hooks[:2] {
		cmd := exec.CommandContext(ctx, "sh", "-c", expand(hook, "true"))
		cmd.Dir = t.TempDir()
		if out, err := cmd.CombinedOutput(); err != nil || len(out) != 0 {
			t.Errorf("hook %d for a snapshot: %v, %q; want nothing run", i, err, out)
		}
	}
	cmd := exec.CommandContext(ctx, "sh", "-c", expand(hooks[0], "false"))
	cmd.Dir = t.TempDir()
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Errorf("the guard hook for a release proper succeeded in an empty directory: %q", out)
	}
}

// releaseParams reads packaging/release.env.
func releaseParams(t *testing.T) map[string]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "packaging", "release.env"))
	if err != nil {
		t.Fatal(err)
	}
	params := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, val, ok := strings.Cut(line, "=")
		if !ok || val == "" || strings.ContainsAny(val, " \"'") {
			t.Fatalf("release.env: not a KEY=value line: %q", line)
		}
		params[k] = val
	}
	return params
}

// TestReleaseParameters checks that the defaults written where packaging/release.env cannot be
// read (goreleaser templates, the install script, the Makefile, the public README, the CI
// workflow's trigger) are that file's values.
func TestReleaseParameters(t *testing.T) {
	root := filepath.Join("..", "..")
	params := releaseParams(t)
	for _, k := range []string{"CLD_RELEASE_REPO", "CLD_RELEASE_BRANCH", "CLD_HOMEBREW_TAP", "CLD_NPM_PACKAGE", "CLD_PYPI_PROJECT", "CLD_LICENSE", "CLD_FIRST_PRERELEASE"} {
		if params[k] == "" {
			t.Errorf("release.env has no %s", k)
		}
	}
	v := yamlValues(t, filepath.Join(root, ".goreleaser.yaml"))
	for key, want := range map[string]string{
		"env":                             `CLD_RELEASE_REPO={{ envOrDefault "CLD_RELEASE_REPO" "` + params["CLD_RELEASE_REPO"] + `" }}`,
		"release.github.owner":            ".Env.CLD_RELEASE_REPO",
		"release.github.name":             ".Env.CLD_RELEASE_REPO",
		"homebrew_casks.url.template":     ".Env.CLD_RELEASE_REPO",
		"homebrew_casks.repository.owner": `envOrDefault "CLD_HOMEBREW_TAP" "` + params["CLD_HOMEBREW_TAP"] + `"`,
		"homebrew_casks.repository.name":  `envOrDefault "CLD_HOMEBREW_TAP" "` + params["CLD_HOMEBREW_TAP"] + `"`,
	} {
		if got := v[key]; len(got) != 1 || !strings.Contains(got[0], want) {
			t.Errorf(".goreleaser.yaml %s: %q, want it to contain %s", key, got, want)
		}
	}
	// The release guard goreleaser runs checks the release branch unless CLD_DEFAULT_BRANCH is set.
	gr, err := os.ReadFile(filepath.Join(root, ".goreleaser.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if want := `--default-branch "{{ envOrDefault "CLD_DEFAULT_BRANCH" "origin/` + params["CLD_RELEASE_BRANCH"] + `" }}"`; !strings.Contains(string(gr), want) {
		t.Errorf(".goreleaser.yaml's release guard hook does not default to the release branch: want %s", want)
	}
	// The public README's install command fetches the install script from the release
	// repository's release branch (not its default branch, which holds another CLI).
	readme, err := os.ReadFile(filepath.Join(root, "public", "README.md"))
	if errors.Is(err, fs.ErrNotExist) {
		readme, err = os.ReadFile(filepath.Join(root, "README.md")) // the public tree
	}
	if err != nil {
		t.Fatal(err)
	}
	installURL := "https://raw.githubusercontent.com/" + params["CLD_RELEASE_REPO"] + "/" + params["CLD_RELEASE_BRANCH"] + "/scripts/install.sh"
	if cmds := regexp.MustCompile(`(?m)^curl -fsSL (\S+) \| sh`).FindAllSubmatch(readme, -1); len(cmds) != 1 || string(cmds[0][1]) != installURL {
		t.Errorf("the public README's install command fetches %q, want exactly one, from %s", cmds, installURL)
	}
	// The Go code's one name for the repository: where bugs are reported.
	if want := "https://github.com/" + params["CLD_RELEASE_REPO"] + "/issues"; clierr.IssuesURL != want {
		t.Errorf("clierr.IssuesURL is %q, want %q (CLD_RELEASE_REPO)", clierr.IssuesURL, want)
	}
	install, err := os.ReadFile(filepath.Join(root, "scripts", "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "\nDEFAULT_FROM=\"github:" + params["CLD_RELEASE_REPO"] + "\"\n"; !strings.Contains(string(install), want) {
		t.Errorf("scripts/install.sh does not set %q", strings.TrimSpace(want))
	}
	// The install script recognises cld 2 by go.mod's module path.
	gomod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	module, _, _ := strings.Cut(strings.TrimPrefix(string(gomod), "module "), "\n")
	if want := "\nCLD_MODULE=\"" + module + "\"\n"; !strings.HasPrefix(string(gomod), "module ") || !strings.Contains(string(install), want) {
		t.Errorf("scripts/install.sh does not set %q (go.mod's module)", strings.TrimSpace(want))
	}
	if !strings.HasSuffix(module, "/v2") {
		t.Errorf("go.mod's module %q does not end in /v2, which Go requires of a module tagged v2", module)
	}
	mk, err := os.ReadFile(filepath.Join(root, "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mk), "sed -n 's/^CLD_FIRST_PRERELEASE=//p' packaging/release.env") {
		t.Error("the Makefile's DRY_RUN_TAG does not come from packaging/release.env")
	}
	if !strings.Contains(string(mk), "\nDEFAULT_BRANCH := origin/$(shell sed -n 's/^CLD_RELEASE_BRANCH=//p' packaging/release.env)\n") {
		t.Error("the Makefile's DEFAULT_BRANCH does not come from packaging/release.env's CLD_RELEASE_BRANCH")
	}
	// The release workflow reads the branch from release.env in gates and build, never the
	// repository's default branch; ci.yml's push trigger is checked by TestCIWorkflow.
	wf := releaseWorkflow(t)
	if strings.Contains(wf, "default_branch") {
		t.Error("the release workflow reads the repository's default branch; release tags are on CLD_RELEASE_BRANCH")
	}
	if n := strings.Count(wf, "branch=$(sed -n 's/^CLD_RELEASE_BRANCH=//p' packaging/release.env)"); n != 2 {
		t.Errorf("the release workflow reads CLD_RELEASE_BRANCH %d times, want 2 (gates and build)", n)
	}
	if ci := ciWorkflow(t); !strings.Contains(ci, "\n    branches: ["+params["CLD_RELEASE_BRANCH"]+"]\n") {
		t.Errorf("ci.yml does not run on pushes to %s (CLD_RELEASE_BRANCH)", params["CLD_RELEASE_BRANCH"])
	}
}

// releaseWorkflow returns the release workflow: public/.github/workflows/release.yml here,
// .github/workflows/release.yml in the public tree, where releases run.
func releaseWorkflow(t *testing.T) string {
	t.Helper()
	return publicWorkflow(t, "release.yml")
}

// workflowJobs splits a workflow into its jobs' bodies, by name, and their order.
func workflowJobs(t *testing.T, wf string) (map[string]string, []string) {
	t.Helper()
	i := strings.Index(wf, "\njobs:\n")
	if i < 0 {
		t.Fatal("the workflow has no jobs")
	}
	jobs := map[string]string{}
	var order []string
	var name string
	for _, line := range strings.Split(wf[i:], "\n") {
		if m := regexp.MustCompile(`^  ([a-z-]+):$`).FindStringSubmatch(line); m != nil {
			name = m[1]
			order = append(order, name)
			continue
		}
		if name != "" {
			jobs[name] += line + "\n"
		}
	}
	return jobs, order
}

// TestReleaseWorkflow checks the release workflow, public/.github/workflows/release.yml (the
// export writes it to .github/workflows/release.yml in the public repository, where releases
// run; it runs in both trees): every action pinned by a full commit SHA with its version; a
// pinned runner and Node.js; no pull_request trigger and no default permissions; the signing
// secrets only in the release environment, in the one step that runs no repository code; no
// tests in a job that can sign attestations; and every publishing job limited to tag pushes,
// its own switch and environment, and a published release. TestReleaseWorkflowStructure and
// the TestRelease*Script tests (release_workflow_test.go) pin its structure and run its key
// steps; TestReleaseWorkflowDocumented checks the release page describes it.
func TestReleaseWorkflow(t *testing.T) {
	wf := releaseWorkflow(t)
	if regexp.MustCompile(`(?m)^\s+(pull_request|pull_request_target|workflow_run):`).MatchString(wf) {
		t.Error("the workflow has a pull_request, pull_request_target or workflow_run trigger")
	}
	if !regexp.MustCompile(`(?m)^permissions: \{\}$`).MatchString(wf) {
		t.Error("the workflow's default permissions are not empty")
	}
	if !regexp.MustCompile(`(?m)^  push:\n    tags: \["v\*"\]\n  workflow_dispatch:$`).MatchString(wf) {
		t.Error("the workflow's triggers are not a v* tag push and workflow_dispatch")
	}
	uses := regexp.MustCompile(`(?m)^\s+(?:- )?uses: (.*)$`).FindAllStringSubmatch(wf, -1)
	if len(uses) < 15 {
		t.Errorf("only %d uses: lines", len(uses))
	}
	pinned := regexp.MustCompile(`^[\w.-]+/[\w.-]+@([0-9a-f]{40}) # v\d+\.\d+\.\d+$`)
	for _, u := range uses {
		if pinned.FindStringSubmatch(u[1]) == nil {
			t.Errorf("not pinned by a full commit SHA with its version: %s", u[1])
		}
	}
	// Each pin is also in the release page's table of pins: TestReleaseWorkflowDocumented.
	for _, line := range regexp.MustCompile(`(?m)^\s+(runs-on|node-version): .*$`).FindAllString(wf, -1) {
		if !strings.HasSuffix(line, "runs-on: ubuntu-24.04") && !strings.HasSuffix(line, `node-version: "24.22.3"`) {
			t.Errorf("not pinned: %s", strings.TrimSpace(line))
		}
	}
	if !strings.Contains(wf, "github.com/anchore/syft/cmd/syft@"+syftVersion) {
		t.Errorf("the workflow does not install syft %s", syftVersion)
	}

	jobs, order := workflowJobs(t, wf)
	if want := []string{"gates", "build", "sign", "packages", "attest", "draft", "pypi", "npm", "homebrew", "dry-run"}; !slices.Equal(order, want) {
		t.Fatalf("jobs %q, want %q", order, want)
	}
	// build, sign and packages run for a v* tag, pushed or run by hand on it (a rehearsal that
	// publishes nothing); everything that attests, drafts or publishes only for a pushed tag.
	const tagPush = "    if: github.event_name == 'push' && startsWith(github.ref, 'refs/tags/v')"
	for _, job := range []string{"attest", "draft", "pypi", "npm", "homebrew"} {
		if !strings.Contains(jobs[job], tagPush) {
			t.Errorf("job %s does not run only for a v* tag push", job)
		}
	}
	for _, job := range []string{"build", "sign", "packages"} {
		if !strings.Contains(jobs[job], "    if: startsWith(github.ref, 'refs/tags/v')\n") {
			t.Errorf("job %s does not run only for a v* tag", job)
		}
	}
	for job, body := range jobs {
		if !strings.Contains(body, "    permissions:\n") {
			t.Errorf("job %s does not set its permissions", job)
		}
		env := regexp.MustCompile(`(?m)^    environment:\n      name: (\S+)$`).FindStringSubmatch(body)
		envName := ""
		if env != nil {
			envName = env[1]
		}
		// Secrets: the signing ones in sign, the tap's key in homebrew, the PyPI API token in
		// pypi, the npm API token in npm; nowhere else.
		secrets := regexp.MustCompile(`secrets\.(\w+)`).FindAllStringSubmatch(body, -1)
		for _, sec := range secrets {
			switch {
			case job == "sign" && strings.HasPrefix(sec[1], "MACOS_"), job == "homebrew" && sec[1] == "HOMEBREW_TAP_APP_PRIVATE_KEY",
				job == "pypi" && sec[1] == pypiTokenSecret, job == "npm" && sec[1] == npmTokenSecret:
			default:
				t.Errorf("job %s reads secrets.%s", job, sec[1])
			}
		}
		if len(secrets) > 0 && envName != job && (job != "sign" || envName != "signing") {
			t.Errorf("job %s reads secrets outside its own environment (%q)", job, envName)
		}
		// A job that can sign attestations runs no repository code: no checkout, no make, no tests.
		if strings.Contains(body, "id-token: write") || strings.Contains(body, "attestations: write") {
			for _, s := range []string{"actions/checkout", "make ", "test_", "python3 packaging"} {
				if strings.Contains(body, s) {
					t.Errorf("job %s holds id-token or attestations and runs %q", job, s)
				}
			}
		}
		if regexp.MustCompile(`(?m)^      contents: write`).MatchString(body) && job != "draft" {
			t.Errorf("job %s can write the repository", job)
		}
	}
	for _, job := range []string{"build", "packages"} {
		if strings.Contains(jobs[job], "environment:") || strings.Contains(jobs[job], "secrets.") {
			t.Errorf("the %s job has an environment or secrets; it runs the repository's code and tests", job)
		}
	}
	// sign runs no repository code: no make, no Python, no npm, no script from the checkout.
	for _, s := range []string{"make ", "python3", "packaging/", "npm ", "node ", "sh scripts", "./"} {
		if strings.Contains(jobs["sign"], s) {
			t.Errorf("the sign job runs %q", s)
		}
	}
	// No check is neutered and no failure is ignored where releases are made.
	for _, job := range []string{"build", "sign", "packages", "attest", "draft"} {
		if strings.Contains(jobs[job], "|| true") || strings.Contains(jobs[job], "continue-on-error") {
			t.Errorf("job %s ignores a failure (|| true or continue-on-error)", job)
		}
	}
	const compare = `          grep -E '_(linux|windows)_[a-z0-9]+\.(tar\.gz|zip)$' "$RUNNER_TEMP/unsigned/dist/checksums.txt" >"$RUNNER_TEMP/tested.txt"
          grep -E '_(linux|windows)_[a-z0-9]+\.(tar\.gz|zip)$' dist/checksums.txt >"$RUNNER_TEMP/rebuilt.txt"
          test "$(wc -l <"$RUNNER_TEMP/tested.txt")" -eq 4
          diff "$RUNNER_TEMP/tested.txt" "$RUNNER_TEMP/rebuilt.txt"
`
	if !strings.Contains(jobs["sign"], "      - name: The rebuild is the tested build\n        run: |\n"+compare+"      - name:") {
		t.Error("the sign job does not compare the rebuilt Linux and Windows archives with the build job's, as its own step")
	}
	if !strings.Contains(jobs["packages"], "          python3 packaging/check_macos_signed.py --log dist/notary.log\n          echo \"notarised=true\" >>\"$GITHUB_OUTPUT\"\n") {
		t.Error("the packages job does not set notarised=true right after a passing check")
	}
	if !strings.Contains(jobs["draft"], `existing=$(gh api --paginate "repos/$GITHUB_REPOSITORY/releases"`) ||
		!regexp.MustCompile(`(?s)          if \[ -n "\$existing" \]; then\n            echo [^\n]*>&2\n            exit 1\n          fi\n      - name: Create the draft release`).MatchString(jobs["draft"]) ||
		strings.Index(jobs["draft"], "Refuse if a release for the tag exists") > strings.Index(jobs["draft"], "gh release create") {
		t.Error("the draft job does not refuse, before creating it, when a release for the tag exists")
	}
	// The artifacts: each job reads exactly these, and attest covers every file a later job
	// publishes.
	artifacts := regexp.MustCompile(`(?m)^          name: (unsigned|signed|packages|dry-run)$`)
	wantArtifacts := map[string][]string{
		"build": {"unsigned"}, "sign": {"unsigned", "signed"}, "packages": {"signed", "packages"},
		"attest": {"signed", "packages"}, "draft": {"signed"}, "pypi": {"signed", "packages"}, "npm": {"signed", "packages"},
		"homebrew": {"signed"}, "dry-run": {"dry-run"},
	}
	for job, want := range wantArtifacts {
		var got []string
		for _, m := range artifacts.FindAllStringSubmatch(jobs[job], -1) {
			got = append(got, m[1])
		}
		if !slices.Equal(got, want) {
			t.Errorf("job %s uses the artifacts %q, want %q", job, got, want)
		}
	}
	for _, subject := range []string{"signed/cld_*.tar.gz", "signed/cld_*.zip", "signed/cld_*.sbom.json", "signed/checksums.txt",
		"signed/checksums.sha512.txt", "signed/homebrew/Casks/cld.rb", "packages/pip/*.whl", "packages/npm-pack/*.tgz"} {
		if !strings.Contains(jobs["attest"], "            "+subject+"\n") {
			t.Errorf("attest does not cover %s", subject)
		}
	}
	// Nothing is written into the checkout before goreleaser runs in build or sign: goreleaser
	// refuses a dirty tree. Artifacts and logs go to $RUNNER_TEMP.
	for _, job := range []string{"build", "sign"} {
		before, _, ok := strings.Cut(jobs[job], "go run \"github.com/goreleaser/goreleaser/v2@${version}\" release")
		if !ok {
			t.Fatalf("job %s does not run goreleaser", job)
		}
		for _, line := range strings.Split(before, "\n") {
			l := strings.TrimSpace(line)
			if strings.HasPrefix(l, "path:") && !strings.HasPrefix(l, "path: ${{ runner.temp }}/") {
				t.Errorf("job %s puts an artifact in the checkout before goreleaser: %s", job, l)
			}
			if strings.Contains(strings.ReplaceAll(l, ">&2", ""), ">") && !strings.Contains(l, `>>"$GITHUB_OUTPUT"`) && !strings.Contains(l, `>"$RUNNER_TEMP/`) {
				t.Errorf("job %s writes a file before goreleaser: %s", job, l)
			}
			if (strings.HasPrefix(l, "cp ") || strings.HasPrefix(l, "mkdir ") || strings.HasPrefix(l, "tee ")) &&
				l != `cp -R "$RUNNER_TEMP/unsigned/completions" completions` {
				t.Errorf("job %s writes into the checkout before goreleaser: %s", job, l)
			}
		}
	}
	// checksums.sha512.txt: the SHA-512 of exactly the files in checksums.txt, written in shell
	// (sign runs no repository code) after signing, checked, collected, attested (above),
	// put in the draft and in the dry run's files.
	const sha512Write = `while read -r _ name; do sha512sum -- "$name"; done <checksums.txt >checksums.sha512.txt`
	const sha512Check = `sha512sum -c checksums.sha512.txt`
	for _, job := range []string{"build", "sign"} {
		if !strings.Contains(jobs[job], "          cd dist\n") || !strings.Contains(jobs[job], "          "+sha512Write+"\n          "+sha512Check+"\n") {
			t.Errorf("job %s does not write and check checksums.sha512.txt in dist/", job)
		}
	}
	if i, j, k := strings.Index(jobs["sign"], "The rebuild is the tested build"), strings.Index(jobs["sign"], sha512Write),
		strings.Index(jobs["sign"], "Collect the signed files"); i < 0 || j < i || k < j {
		t.Error("the sign job does not write checksums.sha512.txt after the rebuild is checked and before the files are collected")
	}
	if !strings.Contains(jobs["sign"], "dist/checksums.txt dist/checksums.sha512.txt \"$RUNNER_TEMP/notary.log\" \"$RUNNER_TEMP/signed/\"") {
		t.Error("the sign job does not collect checksums.sha512.txt")
	}
	if !strings.Contains(jobs["draft"], "signed/checksums.txt \\\n            signed/checksums.sha512.txt\n") {
		t.Error("the draft release does not carry checksums.sha512.txt")
	}
	if !strings.Contains(jobs["dry-run"], "            dist/checksums.sha512.txt\n") {
		t.Error("the dry run does not keep checksums.sha512.txt")
	}
	if !strings.Contains(jobs["sign"], `| tee "$RUNNER_TEMP/goreleaser.log"`) {
		t.Error("the sign job keeps goreleaser's log in the checkout")
	}
	// The rehearsal runs the same commands as the workflow.
	rehearsal, err := os.ReadFile(filepath.Join("..", "..", "packaging", "rehearse_build_sign.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{
		`go run "github.com/goreleaser/goreleaser/v2@${version}" release --clean --skip=publish,notarize`,
		`go run "github.com/goreleaser/goreleaser/v2@${version}" release --clean --skip=before,publish 2>&1 | tee "$RUNNER_TEMP/goreleaser.log"`,
		`cp -R "$RUNNER_TEMP/unsigned/completions" completions`,
		`CGO_ENABLED=0 GOTOOLCHAIN="$(go env GOVERSION)" GOBIN="$PWD/bin/tools/syft-v1.57.2" go install github.com/anchore/syft/cmd/syft@v1.57.2`,
		strings.TrimSpace(compare),
		sha512Write,
		sha512Check,
		`cp dist/cld_*.tar.gz dist/cld_*.zip dist/cld_*.sbom.json dist/checksums.txt dist/checksums.sha512.txt "$RUNNER_TEMP/notary.log" "$RUNNER_TEMP/signed/"`,
	} {
		for _, l := range strings.Split(line, "\n") {
			l = strings.TrimSpace(l)
			if !strings.Contains(wf, l) {
				t.Errorf("the workflow lacks %q", l)
			}
			if !strings.Contains(string(rehearsal), l) {
				t.Errorf("packaging/rehearse_build_sign.sh lacks the workflow's %q", l)
			}
		}
	}
	// A tag reaches make only from the environment, after the job's own check of its form.
	for _, job := range []string{"build", "packages", "dry-run"} {
		body := jobs[job]
		check := strings.Index(body, "      - name: Check the tag before make reads it\n        run: |\n          if ! [[ \"$TAG\" =~ $TAG_PATTERN ]]; then\n")
		first := strings.Index(body, "make ")
		if check < 0 || first < 0 || check > first {
			t.Errorf("job %s does not check the tag's form before make reads it", job)
		}
		if !regexp.MustCompile(`(?m)^      TAG: \$\{\{ (github\.ref_name|inputs\.tag) \}\}$`).MatchString(body) {
			t.Errorf("job %s does not take the tag from its environment", job)
		}
	}
	// No expression is pasted into a script: values reach run: steps through env only.
	inRun := false
	for _, line := range strings.Split(wf, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "run:") {
			inRun = true
			if strings.Contains(trimmed, "${{") {
				t.Errorf("an expression in a run: line: %s", trimmed)
			}
			continue
		}
		if inRun && (strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "uses:") || strings.HasPrefix(trimmed, "env:") ||
			strings.HasPrefix(trimmed, "with:") || (len(line)-len(strings.TrimLeft(line, " ")) <= 8 && trimmed != "")) {
			inRun = false
		}
		if inRun && strings.Contains(line, "${{") {
			t.Errorf("an expression inside a run: script: %s", trimmed)
		}
	}
	if strings.Contains(jobs["homebrew"], "app-id:") || !strings.Contains(jobs["homebrew"], "client-id: ${{ vars.HOMEBREW_TAP_APP_CLIENT_ID }}") {
		t.Error("the homebrew job does not mint its token with client-id")
	}
	// In sign, the signing secrets are in one step, which runs goreleaser with no hooks.
	steps := strings.Split(jobs["sign"], "\n      - ")
	signing := 0
	for _, st := range steps {
		if !strings.Contains(st, "secrets.MACOS_SIGN_P12 }}") {
			continue
		}
		signing++
		if !strings.Contains(st, "release --clean --skip=before,publish") || strings.Contains(st, "make ") {
			t.Errorf("the signing step runs repository code:\n%s", st)
		}
	}
	if signing != 1 {
		t.Errorf("%d steps hold the signing secrets, want 1", signing)
	}
	for _, job := range []string{"build", "sign"} {
		if !strings.Contains(jobs[job], "GORELEASER_CURRENT_TAG: ${{ github.ref_name }}") {
			t.Errorf("job %s does not set GORELEASER_CURRENT_TAG", job)
		}
	}
	for _, job := range []string{"pypi", "npm", "homebrew"} {
		body := jobs[job]
		sw := "CLD_PUBLISH_" + strings.ToUpper(job)
		if !strings.Contains(body, "vars."+sw+" == 'true'") || !strings.Contains(body, "    environment:\n      name: "+job+"\n") {
			t.Errorf("job %s is not behind vars.%s and the %s environment", job, sw, job)
		}
		if !strings.Contains(body, "--json isDraft --jq .isDraft | grep -qx false") {
			t.Errorf("job %s does not wait for the release to be published", job)
		}
	}
	if !strings.Contains(jobs["homebrew"], "needs.packages.outputs.notarised == 'true'") {
		t.Error("the homebrew job does not need a checked notarisation")
	}
	// A file already published is skipped only when it is this run's (TestReleasePyPIScript and
	// TestReleaseNPMScript run these steps; TestReleaseNPMDistTagScripts runs npm's dist-tag rule
	// and check, which is packaging/npm/registry.py's, polled: TestReleaseNPMCheckPolls).
	if !strings.Contains(jobs["pypi"], "is on PyPI with the same SHA-256; skipped") || !strings.Contains(jobs["pypi"], "sys.exit(") {
		t.Error("the pypi job does not skip only identical files already published")
	}
	if !strings.Contains(jobs["npm"], "is already published with the same contents; skipped") ||
		!strings.Contains(jobs["npm"], "run: python3 -I packages/registry.py check packages/npm-pack/*.tgz\n") {
		t.Error("the npm job does not skip published versions or check latest")
	}
	// Isolated mode: a file beside the script in the artifact is never imported in its place.
	if n := strings.Count(jobs["npm"], "python3 -I packages/registry.py "); n != 3 || strings.Contains(jobs["npm"], "python3 packages/") {
		t.Errorf("the npm job runs registry.py in isolated mode %d times, not 3, or runs it without -I", n)
	}
	if !strings.Contains(jobs["dry-run"], "    if: github.event_name == 'workflow_dispatch' && github.ref_type == 'branch'\n") ||
		strings.Contains(jobs["dry-run"], "secrets.") || !strings.Contains(jobs["dry-run"], "    permissions:\n      contents: read\n    env:\n      TAG: ${{ inputs.tag }}\n    steps:") {
		t.Error("the dry-run job is not manual-only, read-only and without secrets")
	}
}

// TestReleaseWorkflowDocumented checks docs/releasing.md describes the release workflow without
// carrying a copy of it: every action's commit is in the page's table of pins, every job is in
// its table of jobs, the page names the file, and no YAML block in it is a workflow.
//
// docs/releasing.md is in the internal repository only: the public export leaves it out, and
// there this test skips, saying so.
func TestReleaseWorkflowDocumented(t *testing.T) {
	data := repotest.ReadInternal(t, filepath.Join("..", ".."), filepath.Join("..", "..", "docs", "releasing.md"), "the release workflow's documentation")
	doc := string(data)
	wf := releaseWorkflow(t)
	_, section, ok := strings.Cut(doc, "\n## Release workflow\n")
	if !ok {
		t.Fatal("docs/releasing.md has no Release workflow section")
	}
	section, _, _ = strings.Cut(section, "\n## ")
	if !strings.Contains(section, "`public/.github/workflows/release.yml`") {
		t.Error("the Release workflow section does not name public/.github/workflows/release.yml")
	}
	for _, m := range regexp.MustCompile(`(?m)^\s+(?:- )?uses: ([\w.-]+/[\w.-]+)@([0-9a-f]{40}) # (v[\d.]+)`).FindAllStringSubmatch(wf, -1) {
		if !regexp.MustCompile("(?m)^\\| `" + regexp.QuoteMeta(m[1]) + "` \\| " + regexp.QuoteMeta(m[3]) + "\\b.*\\| `" + m[2] + "` \\|").MatchString(doc) {
			t.Errorf("%s@%s (%s) is not in the table of pins", m[1], m[2], m[3])
		}
	}
	_, order := workflowJobs(t, wf)
	for _, job := range order {
		if job == "dry-run" {
			continue // described in prose: Run workflow
		}
		if !strings.Contains(section, "| `"+job+"` |") {
			t.Errorf("job %s is not in the table of jobs", job)
		}
	}
	// One source of truth: no copy of the workflow in the page.
	for _, block := range regexp.MustCompile("(?s)```ya?ml\n(.*?)```").FindAllStringSubmatch(doc, -1) {
		if strings.Contains(block[1], "jobs:") || strings.Contains(block[1], "runs-on:") || strings.Contains(block[1], "uses: ") {
			t.Errorf("the release page carries workflow YAML; the workflow is the file:\n%.200s", block[1])
		}
	}
	if strings.Contains(doc, "TestReleaseWorkflowProposal") {
		t.Error("the release page names TestReleaseWorkflowProposal, now TestReleaseWorkflow")
	}
}

// TestMakefileTagIsData runs the release targets with tags and versions that hold shell and
// make syntax: nothing they hold is run, and the targets refuse them as tags.
func TestMakefileTagIsData(t *testing.T) {
	skipUnlessLong(t)
	if runtime.GOOS == "windows" {
		t.Skip("the release targets run on Linux and macOS")
	}
	if _, err := exec.LookPath("make"); err != nil {
		t.Fatal("make is needed by the release targets")
	}
	ctx, cancel := context.WithTimeout(context.Background(), releaseTestTimeout)
	defer cancel()
	// GNU Make 4.4 changed when make expands exported variables; report which make ran.
	ver, err := exec.CommandContext(ctx, "make", "--version").Output()
	if err != nil {
		t.Fatalf("make --version: %v", err)
	}
	makeVersion, _, _ := strings.Cut(string(ver), "\n")
	t.Logf("make: %s", makeVersion)
	dir := t.TempDir()
	marker := func(n int) string { return filepath.Join(dir, fmt.Sprintf("ran%d", n)) }
	cases := [][]string{
		{"release-guard", `TAG=v1";touch ` + marker(1) + `;"`},
		{"release-guard", "TAG=v1';touch " + marker(2) + ";'"},
		{"release-guard", "TAG=$(shell touch " + marker(3) + ")"},
		{"release-guard", "TAG=v2.0.0", "DEFAULT_BRANCH=$(shell touch " + marker(4) + ")"},
		{"release-packages", "TAG=v2.0.0-beta.1", "DIST_VERSION=';touch " + marker(5) + ";'"},
		{"release-packages", "TAG=v2.0.0-beta.1\n"},
		{"release-packages", "TAG=$(shell touch " + marker(6) + ")", "DIST_VERSION=$(shell touch " + marker(7) + ")"},
	}
	for _, c := range cases {
		cmd := exec.CommandContext(ctx, "make", append([]string{"-C", filepath.Join("..", ".."), "--no-print-directory"}, c...)...)
		cmd.Env = append(cmd.Environ(), "CLD_TEST_DIST="+dir)
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Errorf("make %q succeeded under %s:\n%s", c, makeVersion, out)
		}
	}
	// The same values from the environment, as the release workflow's jobs set TAG.
	for i, kv := range []string{"TAG=$(shell touch " + marker(8) + ")", "DIST_VERSION=$(shell touch " + marker(9) + ")",
		`TAG=v1";touch ` + marker(10) + `;"`} {
		cmd := exec.CommandContext(ctx, "make", "-C", filepath.Join("..", ".."), "--no-print-directory", "release-packages")
		cmd.Env = append(cmd.Environ(), "CLD_TEST_DIST="+dir, kv)
		if i == 1 {
			cmd.Env = append(cmd.Env, "TAG=v2.0.0-beta.1")
		}
		if out, err := cmd.CombinedOutput(); err == nil {
			t.Errorf("make release-packages with %q in the environment succeeded under %s:\n%s", kv, makeVersion, out)
		}
	}
	for n := 1; n <= 10; n++ {
		if _, err := os.Stat(marker(n)); err == nil {
			t.Errorf("a make variable's value was run (marker %d) under %s", n, makeVersion)
		}
	}
}

// TestMakefileDefaults reads the release variables as make sets them, with nothing on the
// command line: the dry run's tag is CLD_FIRST_PRERELEASE and the default branch origin/ and
// CLD_RELEASE_BRANCH.
func TestMakefileDefaults(t *testing.T) {
	skipUnlessLong(t)
	if _, err := exec.LookPath("make"); err != nil {
		t.Fatal("make is needed by the release targets")
	}
	ctx, cancel := context.WithTimeout(context.Background(), releaseTestTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "make", "-C", filepath.Join("..", ".."), "--no-print-directory", "-p", "-n", "release-check")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("make -p: %v", err)
	}
	// make on Windows writes its database with "\r\n" line ends.
	out = bytes.ReplaceAll(out, []byte("\r\n"), []byte("\n"))
	env, err := os.ReadFile(filepath.Join("..", "..", "packaging", "release.env"))
	if err != nil {
		t.Fatal(err)
	}
	first := regexp.MustCompile(`(?m)^CLD_FIRST_PRERELEASE=(\S+)$`).FindSubmatch(env)
	if first == nil {
		t.Fatal("release.env has no CLD_FIRST_PRERELEASE")
	}
	branch := regexp.MustCompile(`(?m)^CLD_RELEASE_BRANCH=(\S+)$`).FindSubmatch(env)
	if branch == nil {
		t.Fatal("release.env has no CLD_RELEASE_BRANCH")
	}
	for _, want := range []string{"\nDRY_RUN_TAG := " + string(first[1]) + "\n", "\nDEFAULT_BRANCH := origin/" + string(branch[1]) + "\n"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("make does not set %q", strings.TrimSpace(want))
		}
	}
}
