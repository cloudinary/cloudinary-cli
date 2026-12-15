package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// allowStaleEnv is the environment variable that relaxes the what's-new check.
const allowStaleEnv = "CLD_ALLOW_STALE_WHATSNEW"

// whatsNewPath is the welcome screen's "What's new" list, relative to the repository root.
const whatsNewPath = "internal/commands/welcome/whatsnew.txt"

// tagPattern is a release tag: vMAJOR.MINOR.PATCH with an optional -alpha.N, -beta.N or -rc.N,
// no leading zeros and no build metadata. Every channel can publish such a tag: PEP 440 maps it
// to 2.0.0b1 and npm takes it as it is (packaging/versions.txt holds the shared cases).
var tagPattern = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(alpha|beta|rc)\.(0|[1-9][0-9]*))?$`)

// validTag reports whether tag is a release tag, and whether it is a pre-release.
func validTag(tag string) (ok, pre bool) {
	m := tagPattern.FindStringSubmatch(tag)
	if m == nil {
		return false, false
	}
	return true, m[4] != ""
}

// tagKey orders release tags by semantic version: a pre-release comes before its release, and
// alpha before beta before rc. It is only called with valid tags.
func tagKey(tag string) [5]int {
	m := tagPattern.FindStringSubmatch(tag)
	var k [5]int
	for i, s := range []string{m[1], m[2], m[3]} {
		k[i], _ = strconv.Atoi(s)
	}
	k[3] = map[string]int{"alpha": 0, "beta": 1, "rc": 2, "": 3}[m[5]]
	k[4], _ = strconv.Atoi(m[6])
	return k
}

func tagLess(a, b string) bool {
	ka, kb := tagKey(a), tagKey(b)
	for i := range ka {
		if ka[i] != kb[i] {
			return ka[i] < kb[i]
		}
	}
	return false
}

// result is the outcome of one check.
type result struct {
	status string // "ok", "warn", "skip" or "FAIL"
	name   string
	detail string
}

// guard holds one run's inputs.
type guard struct {
	dir     string
	tag     string
	version string
	branch  string
	getenv  func(string) string
}

// git runs git in the repository and returns its trimmed stdout.
func (g *guard) git(args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", g.dir}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", errors.New(msg)
	}
	return strings.TrimSpace(out.String()), nil
}

func (g *guard) checkTag() (result, bool) {
	const name = "tag"
	ok, pre := validTag(g.tag)
	if !ok {
		return result{"FAIL", name, fmt.Sprintf("%q is not a release tag: use vMAJOR.MINOR.PATCH, optionally with -alpha.N, -beta.N or -rc.N (such as v2.0.0-beta.1)", g.tag)}, false
	}
	if g.version != "" && g.version != strings.TrimPrefix(g.tag, "v") {
		return result{"FAIL", name, fmt.Sprintf("the version being built is %q but the tag is %s; build from the tag", g.version, g.tag)}, pre
	}
	if g.getenv("GITHUB_REF_TYPE") == "tag" {
		if ref := g.getenv("GITHUB_REF_NAME"); ref != g.tag {
			return result{"FAIL", name, fmt.Sprintf("the workflow runs for tag %q, not %s", ref, g.tag)}, pre
		}
	}
	tagCommit, err := g.git("rev-parse", "--verify", "--quiet", "refs/tags/"+g.tag+"^{commit}")
	if err != nil || tagCommit == "" {
		return result{"FAIL", name, fmt.Sprintf("no tag %s in this repository: create it with git tag -a %s -m \"cld %s\"", g.tag, g.tag, strings.TrimPrefix(g.tag, "v"))}, pre
	}
	head, err := g.git("rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return result{"FAIL", name, "cannot read HEAD: " + err.Error()}, pre
	}
	if head != tagCommit {
		return result{"FAIL", name, fmt.Sprintf("HEAD is %.12s but %s is %.12s: check out the tag", head, g.tag, tagCommit)}, pre
	}
	return result{"ok", name, fmt.Sprintf("%s is the commit checked out", g.tag)}, pre
}

func (g *guard) checkClean() result {
	const name = "working tree"
	out, err := g.git("status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return result{"FAIL", name, "cannot read the working tree: " + err.Error()}
	}
	if out != "" {
		lines := strings.Split(out, "\n")
		more := ""
		if len(lines) > 5 {
			more = fmt.Sprintf(" and %d more", len(lines)-5)
			lines = lines[:5]
		}
		return result{"FAIL", name, fmt.Sprintf("uncommitted or untracked files (%s%s): release from a clean checkout of the tag",
			strings.Join(trimAll(lines), ", "), more)}
	}
	return result{"ok", name, "clean"}
}

func trimAll(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = strings.TrimSpace(l)
	}
	return out
}

// previousRelease is the newest release tag below g.tag (by version) among the tags merged
// into it, tags on the same commit included, so a final release tagged on the commit of its
// last release candidate is compared with that candidate. "" when there is none.
func (g *guard) previousRelease() string {
	out, err := g.git("tag", "--merged", g.tag, "--list", "v*")
	if err != nil {
		return ""
	}
	prev := ""
	for _, t := range strings.Fields(out) {
		if ok, _ := validTag(t); !ok || t == g.tag || !tagLess(t, g.tag) {
			continue
		}
		if prev == "" || tagLess(prev, t) {
			prev = t
		}
	}
	return prev
}

func (g *guard) checkWhatsNew() result {
	const name = "what's new"
	prev := g.previousRelease()
	if prev == "" {
		return result{"skip", name, "no earlier release tag to compare " + whatsNewPath + " with"}
	}
	if _, err := g.git("diff", "--quiet", prev, g.tag, "--", whatsNewPath); err == nil {
		if g.getenv(allowStaleEnv) == "1" {
			return result{"warn", name, whatsNewPath + " is unchanged since " + prev + "; allowed by " + allowStaleEnv + "=1"}
		}
		return result{"FAIL", name, whatsNewPath + " is unchanged since " + prev +
			": update it for this release, or set " + allowStaleEnv + "=1 if nothing new is worth showing"}
	}
	return result{"ok", name, whatsNewPath + " changed since " + prev}
}

// defaultReleaseBranch is --default-branch's default: origin/ and CLD_RELEASE_BRANCH in
// packaging/release.env (TestDefaultReleaseBranch checks they agree). The release branch need
// not be the repository's default branch.
const defaultReleaseBranch = "origin/v2"

// checkBranch fails unless the tagged commit is on the release branch, so a tag on an
// unreviewed branch cannot be released.
func (g *guard) checkBranch() result {
	const name = "release branch"
	if _, err := g.git("rev-parse", "--verify", "--quiet", g.branch+"^{commit}"); err != nil {
		return result{"FAIL", name, fmt.Sprintf("cannot find %s: fetch it (git fetch origin), or pass --default-branch", g.branch)}
	}
	if _, err := g.git("merge-base", "--is-ancestor", g.tag+"^{commit}", g.branch); err != nil {
		return result{"FAIL", name, fmt.Sprintf("%s is not on %s: release only commits merged into the release branch", g.tag, g.branch)}
	}
	return result{"ok", name, fmt.Sprintf("%s is on %s", g.tag, g.branch)}
}

// ownerDecisionMarker marks a point that waits on a decision, and placeholders are the
// tokens such points leave in a file until they are answered: the first release's date. They are written in parts so that this
// file does not carry them (the guard reads every file of the tree it releases);
// scripts/export_public.py lists the same ones.
const ownerDecisionMarker = "OWNER-" + "DECISION:"

var placeholders = []string{"RELEASE_" + "DATE"}

// openQuestion matches the marker anywhere in a line, in any letter case, or a placeholder as a
// whole token.
var openQuestion = regexp.MustCompile(`(?i:` + regexp.QuoteMeta(ownerDecisionMarker) + `)|\b(?:` +
	strings.Join(placeholders, "|") + `)\b`)

// binaryExtensions are the file types read as binary, which are not checked; scripts/export_public.py
// has the same list. Every other tracked file must be text the check can read.
var binaryExtensions = map[string]bool{".jpg": true, ".jpeg": true, ".png": true, ".gif": true, ".webp": true,
	".ico": true, ".pdf": true, ".zip": true, ".gz": true, ".tgz": true, ".woff": true, ".woff2": true,
	".mp4": true, ".mov": true, ".wasm": true}

// textOf returns a file's text: UTF-8, or UTF-16 with its byte-order mark. ok is false when it
// is neither.
func textOf(data []byte) (text string, ok bool) {
	if len(data) >= 2 && ((data[0] == 0xff && data[1] == 0xfe) || (data[0] == 0xfe && data[1] == 0xff)) && len(data)%2 == 0 {
		little := data[0] == 0xff
		units := make([]uint16, 0, len(data)/2-1)
		for i := 2; i+1 < len(data); i += 2 {
			if little {
				units = append(units, uint16(data[i])|uint16(data[i+1])<<8)
			} else {
				units = append(units, uint16(data[i])<<8|uint16(data[i+1]))
			}
		}
		return string(utf16.Decode(units)), true
	}
	if !utf8.Valid(data) {
		return "", false
	}
	return string(data), true
}

// checkOwnerDecisions fails while any tracked text file of the tree still carries the
// owner-decision marker anywhere in a line, or one of the placeholders, naming each file and
// line (the first ten). Every release fails, a pre-release included. It reads the files git
// tracks in dir, whatever the directory (public/, the root, docs/ and code alike); untracked
// files and files of a binary type (binaryExtensions) are not read, and any other file that is
// not UTF-8 or UTF-16 with its byte-order mark fails the check, since it cannot be read.
func checkOwnerDecisions(dir string) result {
	const name = "owner decisions"
	cmd := exec.Command("git", "-C", dir, "ls-files", "-z")
	listed, err := cmd.Output()
	if err != nil {
		return result{"FAIL", name, "cannot list the tracked files: " + err.Error()}
	}
	var found []string
	for _, rel := range strings.Split(string(listed), "\x00") {
		if rel == "" {
			continue
		}
		path := filepath.Join(dir, filepath.FromSlash(rel))
		if st, err := os.Lstat(path); err != nil || !st.Mode().IsRegular() {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return result{"FAIL", name, "cannot read " + rel + ": " + err.Error()}
		}
		if binaryExtensions[strings.ToLower(filepath.Ext(rel))] {
			continue
		}
		text, ok := textOf(data)
		if !ok {
			found = append(found, rel+" (not text this check can read)")
			continue
		}
		for i, line := range strings.Split(text, "\n") {
			if openQuestion.MatchString(line) {
				found = append(found, fmt.Sprintf("%s:%d", rel, i+1))
			}
		}
	}
	if len(found) == 0 {
		return result{"ok", name, "no owner-decision marker or placeholder in the tracked files"}
	}
	more := ""
	if len(found) > 10 {
		more = fmt.Sprintf(" and %d more", len(found)-10)
		found = found[:10]
	}
	return result{"FAIL", name, fmt.Sprintf("an open owner decision (its marker or placeholder) is at %s%s: answer each one and replace the marker and the placeholder",
		strings.Join(found, ", "), more)}
}

func checkLicences() result {
	return result{"skip", "licence texts", "the repository has no generator for THIRD_PARTY_LICENSES; internal/cli/licenses_test.go (make check) checks it against go.mod"}
}

// run is the command: it parses args, runs every check and reports on stderr.
func run(args []string, getenv func(string) string, stderr io.Writer) int {
	fs := flag.NewFlagSet("releaseguard", flag.ContinueOnError)
	fs.SetOutput(stderr)
	g := &guard{getenv: getenv}
	fs.StringVar(&g.tag, "tag", "", "the release tag, such as v2.0.0-beta.1 (required)")
	fs.StringVar(&g.version, "version", "", "the version being built, which must be the tag without its v")
	fs.StringVar(&g.dir, "dir", ".", "the repository")
	fs.StringVar(&g.branch, "default-branch", defaultReleaseBranch, "the release branch, which the tagged commit must be on")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 || g.tag == "" {
		_, _ = fmt.Fprintln(stderr, "releaseguard: usage: releaseguard --tag <vX.Y.Z[-beta.N]> [--version <X.Y.Z[-beta.N]>] [--default-branch <ref>] [--dir <repository>]")
		return 2
	}

	tagResult, _ := g.checkTag()
	results := []result{tagResult, g.checkClean()}
	if tagResult.status == "ok" {
		results = append(results, g.checkBranch(), g.checkWhatsNew())
	} else {
		results = append(results, result{"skip", "release branch", "needs a valid tag on the commit checked out"},
			result{"skip", "what's new", "needs a valid tag on the commit checked out"})
	}
	results = append(results, checkLicences(), checkOwnerDecisions(g.dir))

	failed := 0
	for _, r := range results {
		if r.status == "FAIL" {
			failed++
		}
		_, _ = fmt.Fprintf(stderr, "releaseguard: %-4s  %s: %s\n", r.status, r.name, r.detail)
	}
	if failed > 0 {
		_, _ = fmt.Fprintf(stderr, "releaseguard: %d check(s) failed; this commit cannot be released as %s\n", failed, g.tag)
		return 1
	}
	_, _ = fmt.Fprintf(stderr, "releaseguard: %s can be released\n", g.tag)
	return 0
}
