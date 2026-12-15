#!/bin/sh
# Rehearses the release workflow's build, sign and packages jobs on this machine, laying files
# out as the workflow does, and publishes nothing.
#
#   sh packaging/rehearse_build_sign.sh [tag]      # default: CLD_FIRST_PRERELEASE
#
# Each job runs in a fresh clone of HEAD, tagged with the tag in that clone only, and
# $RUNNER_TEMP is a directory outside every clone, as on GitHub's runners. It checks what the
# workflow depends on: that the sign job's checkout is still clean when goreleaser runs (it
# refuses a dirty tree, and Go records untracked files as vcs.modified), and that the rebuilt
# Linux and Windows archives are byte for byte those the build job made.
#
# GITHUB_TOKEN and GH_TOKEN are unset, goreleaser runs with --skip=publish, and the MACOS_*
# variables are unset, so nothing is signed or sent anywhere. The internal README and an
# unchanged whatsnew.txt are allowed, the default-branch check is pointed
# at HEAD, and the packages are built for the tag: a rehearsal, not a release.
# The commands in the three jobs are the workflow's own (TestReleaseWorkflow checks the
# key ones are the same here). Exit 0 when every step passes.

set -eu
unset GITHUB_TOKEN GH_TOKEN GITLAB_TOKEN GITEA_TOKEN
# The workflow's commands run here as written: on a Mac without GNU coreutils, sha256sum and
# sha512sum are shasum (the same output and -c format).
command -v sha256sum >/dev/null 2>&1 || sha256sum() { shasum -a 256 "$@"; }
command -v sha512sum >/dev/null 2>&1 || sha512sum() { shasum -a 512 "$@"; }
unset MACOS_SIGN_P12 MACOS_SIGN_PASSWORD MACOS_NOTARY_ISSUER_ID MACOS_NOTARY_KEY_ID MACOS_NOTARY_KEY

here=$(cd "$(dirname "$0")/.." && pwd)
[ -n "$here" ] && [ -d "$here/.git" ] || [ -f "$here/.git" ] || {
	echo "rehearse_build_sign.sh: run it from the repository" >&2
	exit 2
}
TAG="${1:-$(sed -n 's/^CLD_FIRST_PRERELEASE=//p' "$here/packaging/release.env")}"
printf '%s\n' "$TAG" | grep -Eqx 'v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(alpha|beta|rc)\.(0|[1-9][0-9]*))?' || {
	echo "rehearse_build_sign.sh: not a release tag: $TAG" >&2
	exit 2
}
export TAG GORELEASER_CURRENT_TAG="$TAG"
export CLD_ALLOW_STALE_WHATSNEW=1 CLD_ALLOW_INTERNAL_README=1 CLD_DEFAULT_BRANCH=HEAD

work=$(mktemp -d "${TMPDIR:-/tmp}/cld-rehearsal.XXXXXX") || exit 2
if [ -z "$work" ] || [ ! -d "$work" ]; then
	echo "rehearse_build_sign.sh: cannot make a temporary directory" >&2
	exit 2
fi
trap 'rm -rf "$work"' EXIT
mkdir "$work/runner-temp"
RUNNER_TEMP="$work/runner-temp"
export RUNNER_TEMP

# checkout <job>: a fresh clone of HEAD, tagged, as actions/checkout leaves it.
checkout() {
	git clone -q "$here" "$work/$1"
	cd "$work/$1"
	git -c user.name=rehearsal -c user.email=rehearsal@example.invalid tag -a "$TAG" -m "cld $TAG (rehearsal)"
}
goreleaser_version=$(sed -n 's/^GORELEASER_VERSION := //p' "$here/Makefile")
step() { printf '\n== %s\n' "$*"; }

step "build: release guard"
checkout build
make release-guard TAG="$TAG" DEFAULT_BRANCH="$CLD_DEFAULT_BRANCH"
step "build: goreleaser, unsigned"
version="$goreleaser_version"
test -n "$version"
GOTOOLCHAIN="$(go env GOVERSION)"
export GOTOOLCHAIN
go run "github.com/goreleaser/goreleaser/v2@${version}" release --clean --skip=publish,notarize
step "build: check the release files, and write the SHA-512 checksums"
(
	cd dist
	sha256sum -c checksums.txt
	while read -r _ name; do sha512sum -- "$name"; done <checksums.txt >checksums.sha512.txt
	sha512sum -c checksums.sha512.txt
	test "$(ls cld_*.tar.gz cld_*.zip | wc -l)" -eq 6
	test "$(ls cld_*.sbom.json | wc -l)" -eq 6
)
step "build: upload the unsigned artifact"
mkdir -p "$RUNNER_TEMP/unsigned/dist"
cp -R completions "$RUNNER_TEMP/unsigned/completions"
cp dist/checksums.txt "$RUNNER_TEMP/unsigned/dist/checksums.txt"

step "sign: checkout, the artifact under \$RUNNER_TEMP"
unset GOTOOLCHAIN
checkout sign
cp -R "$RUNNER_TEMP/unsigned/completions" completions
CGO_ENABLED=0 GOTOOLCHAIN="$(go env GOVERSION)" GOBIN="$PWD/bin/tools/syft-v1.57.2" go install github.com/anchore/syft/cmd/syft@v1.57.2
if [ -n "$(git status --porcelain)" ]; then
	echo "rehearse_build_sign.sh: the sign job's checkout is not clean before goreleaser:" >&2
	git status --porcelain >&2
	exit 1
fi
step "sign: rebuild (no signing material here), with --skip=before,publish"
version="$goreleaser_version"
test -n "$version"
GOTOOLCHAIN="$(go env GOVERSION)"
export GOTOOLCHAIN
go run "github.com/goreleaser/goreleaser/v2@${version}" release --clean --skip=before,publish 2>&1 | tee "$RUNNER_TEMP/goreleaser.log"
step "sign: the rebuild is the tested build"
grep -E '_(linux|windows)_[a-z0-9]+\.(tar\.gz|zip)$' "$RUNNER_TEMP/unsigned/dist/checksums.txt" >"$RUNNER_TEMP/tested.txt"
grep -E '_(linux|windows)_[a-z0-9]+\.(tar\.gz|zip)$' dist/checksums.txt >"$RUNNER_TEMP/rebuilt.txt"
test "$(wc -l <"$RUNNER_TEMP/tested.txt")" -eq 4
diff "$RUNNER_TEMP/tested.txt" "$RUNNER_TEMP/rebuilt.txt"
echo "the four Linux and Windows archives are identical to the build job's"
step "sign: write the SHA-512 checksums"
(
	cd dist
	while read -r _ name; do sha512sum -- "$name"; done <checksums.txt >checksums.sha512.txt
	sha512sum -c checksums.sha512.txt
)
step "sign: collect the signed files"
grep -E 'notariz|sign & notarize' "$RUNNER_TEMP/goreleaser.log" >"$RUNNER_TEMP/notary.log" || test "$(wc -c <"$RUNNER_TEMP/goreleaser.log")" -gt 0
mkdir "$RUNNER_TEMP/signed"
cp dist/cld_*.tar.gz dist/cld_*.zip dist/cld_*.sbom.json dist/checksums.txt dist/checksums.sha512.txt "$RUNNER_TEMP/notary.log" "$RUNNER_TEMP/signed/"
mkdir -p "$RUNNER_TEMP/signed/homebrew/Casks"
cp dist/homebrew/Casks/cld.rb "$RUNNER_TEMP/signed/homebrew/Casks/"

step "packages: the signed artifact as dist/, packages and their tests"
unset GOTOOLCHAIN
checkout packages
cp -R "$RUNNER_TEMP/signed" dist
echo "no signing material in a rehearsal: the notarisation check is skipped, as in the workflow"
make release-packages TAG="$TAG"
python3 packaging/pip/test_wheels.py
python3 packaging/npm/test_npm.py
mkdir -p "$RUNNER_TEMP/packages/npm-pack" "$RUNNER_TEMP/packages/pip"
cp dist/pip/*.whl "$RUNNER_TEMP/packages/pip/"
for d in dist/npm/*/; do npm pack --pack-destination "$RUNNER_TEMP/packages/npm-pack" "$d"; done

step "done: build, sign and packages passed for $TAG; nothing was published"
