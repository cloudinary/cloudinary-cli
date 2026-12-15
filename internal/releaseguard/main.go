// Command releaseguard refuses a public release that is not ready. It is a release tool, not part
// of cld: `make release-guard` and goreleaser's before hook (for every build that is not a
// snapshot) run it with `go run`.
//
//	go run ./internal/releaseguard --tag v2.0.0-beta.1 [--version 2.0.0-beta.1] [--default-branch origin/v2] [--dir .]
//
// It checks, in order:
//
//   - the tag: a release tag (vX.Y.Z with an optional -alpha.N, -beta.N or -rc.N), the commit
//     checked out, equal to --version without its "v" when given, and equal to GITHUB_REF_NAME
//     when GitHub Actions runs it for a tag.
//   - the working tree: no uncommitted or untracked files.
//   - the release branch: the tagged commit is on it (--default-branch; by default origin/ and
//     CLD_RELEASE_BRANCH in packaging/release.env, which need not be the default branch).
//   - what's new: internal/commands/welcome/whatsnew.txt changed since the previous release tag
//     (the newest lower version merged into the tag, a tag on the same commit included).
//     CLD_ALLOW_STALE_WHATSNEW=1 allows it unchanged; with no earlier tag the check is skipped.
//   - owner decisions: no tracked text file carries the owner-decision marker anywhere in a
//     line, nor one of the placeholders it guards (the first release's date); every release
//     fails while one does, a pre-release
//     included, and the message names each file and line.
//   - the licence texts: skipped, because the repository has no generator for
//     THIRD_PARTY_LICENSES; internal/cli/licenses_test.go (make check) checks it against go.mod.
//
// It prints one line per check on stderr and exits 0 when every check passes or is skipped, 1
// when one fails, and 2 for a usage error. It writes nothing to stdout and changes nothing.
package main

import "os"

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stderr))
}
