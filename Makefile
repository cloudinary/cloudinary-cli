# cld: the local gate. A CI workflow can call the same tools directly.

# Release inputs (TAG, DEFAULT_BRANCH, DIST_VERSION, DRY_RUN_TAG) are data, never make syntax.
# make expands an exported variable to put it in an environment: for every recipe, and from GNU
# Make 4.4 for every $(shell ...) too, the first of which is a few lines below. So they are
# unexported here, before anything runs, and recipes only ever read them with $(value) (see
# shq). A command-line or environment value holding a "$" is refused outright; the strict tag
# pattern is checked in each recipe's shell before the value is used. $(value) and
# $(findstring) do not expand what they return; $(call) would, so it is never given these values.
unexport TAG DEFAULT_BRANCH DIST_VERSION DRY_RUN_TAG
$(foreach v,TAG DEFAULT_BRANCH DIST_VERSION DRY_RUN_TAG,$(if $(findstring $$,$(value $(v))),$(error $(v) holds a "$$": a release input is a plain value)))

# Tools started with `go run pkg@version` are built with the toolchain this module selects
# (go.mod's toolchain line, or a newer local Go), so they can load the module's packages.
export GOTOOLCHAIN := $(shell go env GOVERSION)

# Pinned: the latest golang.org/x/vuln release on 2026-11-17.
GOVULNCHECK_VERSION := v1.9.0

# Pinned: the latest stable goreleaser v2 release on the Go module proxy on 2026-11-18. A build
# tool only: not linked into cld and not in go.mod.
GORELEASER_VERSION := v2.20.2
GORELEASER := go run github.com/goreleaser/goreleaser/v2@$(GORELEASER_VERSION)

VERSION_PKG := github.com/cloudinary/cloudinary-cli/v2/internal/version
VERSION ?= $(shell git describe --tags --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo dev)
DATE    ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -X $(VERSION_PKG).Version=$(VERSION) -X $(VERSION_PKG).Commit=$(COMMIT) -X $(VERSION_PKG).Date=$(DATE)

FUZZTIME ?= 20s

# Build tags for every build, test, vet, lint, scan, cross and fuzz run. godbus_no_tcp leaves the
# D-Bus TCP transports out of the binary.
# Release builds carry the same tag in .goreleaser.yaml; cmd/cld/release_test.go checks both.
GOTAGS := godbus_no_tcp
TAGS := -tags $(GOTAGS)

# The vulnerability scanner, built for this machine, so it can scan other targets' code paths
# with GOOS set (`go run` with GOOS set would build the scanner for that target instead).
GOVULNCHECK := bin/tools/govulncheck-$(GOVULNCHECK_VERSION)/govulncheck

.PHONY: build test vet lint vuln check cross fuzz release-check release-snapshot release-guard \
	release-packages release-packages-test release-dry-run

build:
	CGO_ENABLED=0 go build $(TAGS) -ldflags "$(LDFLAGS)" -o bin/cld ./cmd/cld

test:
	go test $(TAGS) -race ./...

vet:
	go vet $(TAGS) ./...

lint:
	golangci-lint run --build-tags $(GOTAGS)

# Scans the host's code paths, then macOS's and Windows': the host scan never sees wincred or
# the macOS keychain code.
vuln: $(GOVULNCHECK)
	go mod verify
	$(GOVULNCHECK) $(TAGS) ./...
	GOOS=darwin $(GOVULNCHECK) $(TAGS) ./...
	GOOS=windows $(GOVULNCHECK) $(TAGS) ./...

$(GOVULNCHECK):
	GOBIN=$(CURDIR)/$(dir $(GOVULNCHECK)) go install golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)

# Fails on any finding from any step.
check: vet lint test vuln

# Builds ./cmd/cld with cgo off for each release target, writing no binary; stops at the
# first failure. A CI workflow can run the same builds.
cross:
	@set -e; for os in linux darwin windows; do \
		for arch in amd64 arm64; do \
			echo "cross $$os/$$arch"; \
			CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build $(TAGS) -o /dev/null ./cmd/cld; \
		done; \
	done

# Runs every fuzz target in the module for $(FUZZTIME) each.
fuzz:
	@set -e; for pkg in $$(go list $(TAGS) ./...); do \
		for target in $$(go test $(TAGS) -list '^Fuzz' $$pkg | grep '^Fuzz' || true); do \
			echo "fuzz $$pkg $$target"; \
			go test $(TAGS) -run '^$$' -fuzz "^$$target\$$" -fuzztime $(FUZZTIME) $$pkg; \
		done; \
	done

# Checks .goreleaser.yaml with the pinned goreleaser.
release-check:
	$(GORELEASER) check

# Builds the archives for every release target, checksums.txt (SHA-256, goreleaser's) and
# checksums.sha512.txt (SHA-512 of the same files, packaging/sha512sums.py) into dist/, from the
# current commit, and publishes nothing. A dirty tree still builds; the version says SNAPSHOT. The
# cask is skipped so dist/ holds the archives and checksums only, as before; release-dry-run
# writes it.
release-snapshot:
	$(GORELEASER) release --snapshot --clean --skip=publish,homebrew
	python3 packaging/sha512sums.py

# The release tag: the v* tag on HEAD, or TAG=vX.Y.Z[-beta.N]. (After the unexport at the top,
# a variable given neither on the command line nor in the environment has origin "file".)
ifeq ($(filter command line environment,$(origin TAG)),)
TAG := $(shell git describe --tags --exact-match --match 'v[0-9]*' 2>/dev/null)
endif
# The branch a release tag must be on: origin/ and CLD_RELEASE_BRANCH in packaging/release.env,
# which need not be the repository's default branch.
ifeq ($(filter command line environment,$(origin DEFAULT_BRANCH)),)
DEFAULT_BRANCH := origin/$(shell sed -n 's/^CLD_RELEASE_BRANCH=//p' packaging/release.env)
endif
# The tag make release-dry-run builds packages for: CLD_FIRST_PRERELEASE in packaging/release.env.
ifeq ($(filter command line environment,$(origin DRY_RUN_TAG)),)
DRY_RUN_TAG := $(shell sed -n 's/^CLD_FIRST_PRERELEASE=//p' packaging/release.env)
endif

# $(call shq,NAME): the value of the variable NAME as one single-quoted shell word. make does not
# expand it ($(value)) and the shell does not split or run it, whatever a tag or version holds.
shq = '$(subst ','\'',$(value $(1)))'

# Fails, naming the target, unless the shell variable TAG holds a release tag.
CHECK_TAG = case "$$TAG" in "") echo "$@: HEAD has no v* tag; pass TAG=vX.Y.Z[-beta.N]" >&2; exit 2 ;; *[!0-9A-Za-z.-]*) echo "$@: not a release tag (vX.Y.Z, or with -alpha.N, -beta.N or -rc.N)" >&2; exit 2 ;; esac; printf '%s\n' "$$TAG" | grep -Eqx 'v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(alpha|beta|rc)\.(0|[1-9][0-9]*))?' || { echo "$@: not a release tag (vX.Y.Z, or with -alpha.N, -beta.N or -rc.N)" >&2; exit 2; }

# Fails unless this commit can be released as $(TAG): HEAD
# is the tag and on $(DEFAULT_BRANCH), a clean tree, whatsnew.txt changed since the previous tag (or
# CLD_ALLOW_STALE_WHATSNEW=1). goreleaser runs it too, for every build that is not a snapshot.
release-guard:
	@TAG=$(call shq,TAG); DEFAULT_BRANCH=$(call shq,DEFAULT_BRANCH); $(CHECK_TAG); \
		echo "go run ./internal/releaseguard --tag $$TAG --default-branch $$DEFAULT_BRANCH"; \
		CGO_ENABLED=0 go run $(TAGS) ./internal/releaseguard --tag "$$TAG" --default-branch "$$DEFAULT_BRANCH"

# The pip wheels (dist/pip/) and npm packages (dist/npm/) for $(TAG), from the archives in dist/.
# DIST_VERSION=auto reads a snapshot's archives, whatever their version.
release-packages:
	@TAG=$(call shq,TAG); $(CHECK_TAG); \
		set -x; \
		python3 packaging/pip/build_wheels.py --tag "$$TAG" $(if $(value DIST_VERSION),--dist-version $(call shq,DIST_VERSION)) && \
		python3 packaging/npm/build_packages.py --tag "$$TAG" $(if $(value DIST_VERSION),--dist-version $(call shq,DIST_VERSION))

# Tests the wheel and npm builders against dist/ (run release-snapshot first): structure,
# install into a fresh virtual environment and an npm project, offline, and running cld; the
# macOS signing check, which must refuse a snapshot's unsigned binaries; and the SHA-512 file.
release-packages-test:
	python3 packaging/pip/test_wheels.py
	python3 packaging/npm/test_npm.py
	python3 packaging/test_check_macos.py
	python3 packaging/test_sha512sums.py

# Everything a release builds, from the current commit, as a snapshot: archives, both checksum
# files, the cask (dist/homebrew/), wheels and npm packages for $(DRY_RUN_TAG), and their
# tests. Publishes nothing, needs no secret. A rehearsal: the packages may carry the README's
# internal banner (CLD_ALLOW_INTERNAL_README=1), which a real release refuses.
release-dry-run:
	$(GORELEASER) release --snapshot --clean --skip=publish
	python3 packaging/sha512sums.py
	CLD_ALLOW_INTERNAL_README=1 $(MAKE) release-packages TAG=$(call shq,DRY_RUN_TAG) DIST_VERSION=auto
	$(MAKE) release-packages-test

# Maintainers' targets (verify, export-public, export-public-check) that need files the public
# tree does not have. Optional: the Makefile works without the file.
-include scripts/maintainers.mk
