package initcmd

import (
	"bufio"
	"bytes"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Whether git ignores the --env-file, decided without running git: by reading the
// ignore files git reads, conservatively. cld init warns only when it can tell the file is
// inside a git work tree and that none of those files ignores it. Anything it cannot read with
// certainty makes the answer unknown, and unknown never warns: a negated pattern ("!"), a "**"
// pattern, an escape, or a core.excludesFile setting (which can name any file).

// ignoreState is what gitIgnored found.
type ignoreState int

const (
	ignoreUnknown ignoreState = iota // cannot tell: no warning
	notInRepo                        // not inside a git work tree: no warning
	ignored                          // an ignore file ignores it, or a directory above it
	notIgnored                       // inside a work tree, and nothing ignores it: warn
)

// maxIgnoreBytes is the largest ignore or config file read; a larger one makes the answer
// unknown.
const maxIgnoreBytes = 1 << 20

// ignoreRule is one pattern and the directory its file applies from.
type ignoreRule struct {
	base    string // absolute directory the pattern is relative to
	pattern string // without a trailing "/" and without a leading "/"
	dirOnly bool   // the pattern ended with "/"
	rooted  bool   // the pattern has a "/" before its end: matched against the path from base
}

// gitIgnored reports whether git would ignore the file at file (an absolute path need not
// exist). home is the user's home directory and xdg is XDG_CONFIG_HOME ("" for ~/.config),
// where git's own global ignore and config files are.
func gitIgnored(file, home, xdg string) ignoreState {
	abs, err := filepath.Abs(file)
	if err != nil {
		return ignoreUnknown
	}
	root, gitDir, ok := findWorkTree(filepath.Dir(abs))
	if !ok {
		return notInRepo
	}
	if gitDir == "" {
		return ignoreUnknown
	}
	if xdg == "" && home != "" {
		xdg = filepath.Join(home, ".config")
	}
	var configs []string
	if home != "" {
		configs = append(configs, filepath.Join(home, ".gitconfig"))
	}
	if xdg != "" {
		configs = append(configs, filepath.Join(xdg, "git", "config"))
	}
	configs = append(configs, filepath.Join(gitDir, "config"))
	for _, c := range configs {
		data, ok := readSmall(c)
		if !ok || bytes.Contains(bytes.ToLower(data), []byte("excludesfile")) {
			return ignoreUnknown
		}
	}
	var rules []ignoreRule
	add := func(file, base string) bool {
		data, ok := readSmall(file)
		if !ok {
			return false
		}
		rs, ok := parseIgnore(data, base)
		rules = append(rules, rs...)
		return ok
	}
	if xdg != "" && !add(filepath.Join(xdg, "git", "ignore"), root) {
		return ignoreUnknown
	}
	if !add(filepath.Join(gitDir, "info", "exclude"), root) {
		return ignoreUnknown
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return ignoreUnknown
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	dir := root
	for i := range parts {
		if !add(filepath.Join(dir, ".gitignore"), dir) {
			return ignoreUnknown
		}
		if i < len(parts)-1 {
			dir = filepath.Join(dir, parts[i])
		}
	}
	// The file is ignored when it, or a directory above it, matches a rule.
	for i := range parts {
		target := filepath.Join(root, filepath.Join(parts[:i+1]...))
		isDir := i < len(parts)-1
		for _, r := range rules {
			if r.matches(target, isDir) {
				return ignored
			}
		}
	}
	return notIgnored
}

// findWorkTree looks for a .git directory or file in dir and each directory above it, and
// returns the work tree's root and its git directory ("" when .git is a file that does not
// name one plainly).
func findWorkTree(dir string) (root, gitDir string, ok bool) {
	for {
		g := filepath.Join(dir, ".git")
		if info, err := os.Stat(g); err == nil {
			if info.IsDir() {
				return dir, g, true
			}
			data, ok := readSmall(g)
			if ok {
				if rest, found := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:"); found {
					gd := strings.TrimSpace(rest)
					if !filepath.IsAbs(gd) {
						gd = filepath.Join(dir, gd)
					}
					return dir, gd, true
				}
			}
			return dir, "", true
		}
		up := filepath.Dir(dir)
		if up == dir {
			return "", "", false
		}
		dir = up
	}
}

// readSmall reads a regular file of at most maxIgnoreBytes, and reports whether it could: a
// missing file is read as empty; anything else that is not a regular file (a FIFO, a device, a
// directory, a symbolic link), unreadable or larger, is not read, so it can never block the run.
func readSmall(file string) ([]byte, bool) {
	info, err := os.Lstat(file)
	switch {
	case os.IsNotExist(err):
		return nil, true
	case err != nil, !info.Mode().IsRegular(), info.Size() > maxIgnoreBytes:
		return nil, false
	}
	f, err := os.Open(file)
	if err != nil {
		return nil, false
	}
	defer func() { _ = f.Close() }()
	if now, err := f.Stat(); err != nil || !os.SameFile(now, info) {
		return nil, false
	}
	data, err := io.ReadAll(io.LimitReader(f, maxIgnoreBytes+1))
	if err != nil || len(data) > maxIgnoreBytes {
		return nil, false
	}
	return data, true
}

// parseIgnore reads the patterns of one ignore file applying from base. It reports false when
// the file has a pattern this reading cannot follow with certainty (negation, "**", an escape).
func parseIgnore(data []byte, base string) ([]ignoreRule, bool) {
	var out []ignoreRule
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), maxIgnoreBytes+1)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), " \t\r")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "!") || strings.Contains(line, "**") || strings.Contains(line, `\`) {
			return nil, false
		}
		r := ignoreRule{base: base}
		if strings.HasSuffix(line, "/") {
			r.dirOnly = true
			line = strings.TrimRight(line, "/")
		}
		if strings.Contains(line, "/") {
			r.rooted = true
			line = strings.TrimPrefix(line, "/")
		}
		if line == "" {
			continue
		}
		if _, err := path.Match(line, ""); err != nil {
			return nil, false
		}
		r.pattern = line
		out = append(out, r)
	}
	return out, true
}

// matches reports whether r ignores target, a file or directory (isDir) at or below r.base.
func (r ignoreRule) matches(target string, isDir bool) bool {
	if r.dirOnly && !isDir {
		return false
	}
	rel, err := filepath.Rel(r.base, target)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return false
	}
	rel = filepath.ToSlash(rel)
	if r.rooted {
		ok, _ := path.Match(r.pattern, rel)
		return ok
	}
	ok, _ := path.Match(r.pattern, path.Base(rel))
	return ok
}
