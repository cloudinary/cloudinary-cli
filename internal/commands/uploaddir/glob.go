package uploaddir

import (
	"path"
	"path/filepath"
	"strings"
)

// A glob pattern as upload_dir's -g takes it: the old CLI passed it to Python's Path.glob on the
// directory. This matcher supports what people write there:
//
//   - The pattern is split on "/" (and on "\" on Windows) into segments; empty and "."
//     segments are dropped, as Path.glob drops them.
//   - A segment that is exactly "**" matches zero or more folders. At the end of a pattern it
//     matches every file below (as Python 3.13 does; earlier versions returned only folders).
//   - Any other segment matches one name with path.Match: "*" (any run of characters, a
//     leading "." included, as Path.glob does), "?", and "[...]" classes. "**" inside a
//     segment ("a**") is "*".
//   - Matching is case-sensitive.
//
// So "**/*" is every file, "*.jpg" the .jpg files at the top only, "**/*.png" the .png files at
// any depth, and "sub/*" the files directly in sub. An empty pattern, an absolute one, a ".."
// segment, or a malformed class ("[a") is USAGE.

// globPattern is a parsed -g pattern.
type globPattern struct {
	segs []string
}

// parseGlob parses p. ok is false for a pattern this command does not accept (see above).
func parseGlob(p string) (globPattern, bool) {
	if strings.TrimSpace(p) == "" {
		return globPattern{}, false
	}
	p = filepath.ToSlash(p)
	if strings.HasPrefix(p, "/") || filepath.IsAbs(filepath.FromSlash(p)) || filepath.VolumeName(filepath.FromSlash(p)) != "" {
		return globPattern{}, false
	}
	var segs []string
	for _, s := range strings.Split(p, "/") {
		switch s {
		case "", ".":
			continue
		case "..":
			return globPattern{}, false
		}
		if s != "**" {
			if _, err := path.Match(s, "x"); err != nil {
				return globPattern{}, false
			}
		}
		segs = append(segs, s)
	}
	if len(segs) == 0 {
		return globPattern{}, false
	}
	return globPattern{segs: segs}, true
}

// match reports whether rel, a file's path relative to the directory with "/" separators,
// matches the pattern.
func (g globPattern) match(rel string) bool {
	return matchSegs(g.segs, strings.Split(rel, "/"))
}

func matchSegs(pat, name []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			// Collapse repeated ** segments.
			for len(pat) > 1 && pat[1] == "**" {
				pat = pat[1:]
			}
			if len(pat) == 1 {
				return len(name) > 0 // a trailing ** matches every file below
			}
			// ** matches zero or more folders: never the file's own name, the last segment.
			for skip := 0; skip < len(name); skip++ {
				if matchSegs(pat[1:], name[skip:]) {
					return true
				}
			}
			return false
		}
		if len(name) == 0 {
			return false
		}
		if ok, _ := path.Match(pat[0], name[0]); !ok {
			return false
		}
		pat, name = pat[1:], name[1:]
	}
	return len(name) == 0
}
