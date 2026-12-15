package syncplan

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/fsname"
)

// foldKey is s with each character replaced by the smallest character of its Unicode simple
// case folding orbit (unicode.SimpleFold), so foldKey(a) == foldKey(b) exactly when
// strings.EqualFold(a, b). There is no full case folding ("ß" is not "ss") and no Unicode
// normalisation: a name spelt with a precomposed "é" and one with "e" and a combining accent
// stay apart.
func foldKey(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		low := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if f < low {
				low = f
			}
		}
		b.WriteRune(low)
	}
	return b.String()
}

// caseCollisions applies the letter case rule. Names that differ only in letter case are one
// file on a case-insensitive file system (macOS, Windows): a pull would write them over each
// other, and a push from such a machine would delete or overwrite an asset the local file only
// case-collides with. The rule is the same on every OS, so a synced folder can move between
// machines.
//
// Whole paths: the local keys and the listed assets' names (each under the local name it is
// matched to, folder parts included) are grouped by foldKey. A group with at least one listed
// spelling is a conflict, every local file and asset in it left alone:
//   - on push, unless every listed spelling also exists locally, spelt exactly the same (listed ⊆
//     local): extra local spellings are then uploaded as new public IDs, and nothing listed is
//     deleted or replaced because of a case-mate;
//   - on pull, unless the local and listed spellings are the same set.
//
// Folders, on pull only: the folders of every path (local files, local folders, listed assets)
// and the paths themselves are grouped the same way, a folder marked with a trailing "/". A
// group with two spellings that differ (not only by the mark), at least one of them a folder
// and one of them listed, is a conflict unless the local and listed spellings are the same
// set: every local file and asset at or under any spelling of the group is left alone, with the
// reason of the topmost clashing folder above it.
func (b *builder) caseCollisions(recovered map[string][]*remoteEntry) {
	var remoteKeys []string
	for _, k := range sortedKeys(recovered) {
		_, localHere := b.localAll[k]
		if !localHere {
			if !b.in.IncludeHidden && hiddenRel(k) {
				continue // skipped on both sides
			}
			if _, under := b.underProblemDir(k); under {
				continue // a conflict already: nothing under an unreadable folder is touched
			}
		}
		for _, e := range recovered[k] {
			if !b.consumedRemote[e.a] {
				remoteKeys = append(remoteKeys, k)
				break
			}
		}
	}

	whole := newSpellings()
	for k := range b.localAll {
		whole.add(k, false, b.in.FoldUnicode)
	}
	for _, k := range remoteKeys {
		whole.add(k, true, b.in.FoldUnicode)
	}
	for _, fk := range sortedKeys(whole) {
		g := whole[fk]
		names := g.names()
		if len(g.remote) == 0 || len(names) < 2 {
			continue
		}
		if b.in.Direction == Push && subset(g.remote, g.local) || b.in.Direction == Pull && sameSet(g.local, g.remote) {
			continue
		}
		reason := fmt.Sprintf("names %s differ only in letter case, and a case-insensitive file system keeps them as one file; none of them is synced",
			quoteList(names))
		if g.accents() {
			reason = fmt.Sprintf("names %s differ only in letter case or in how accented letters are encoded, and this file system keeps them as one file; none of them is synced",
				quoteList(names))
		}
		for _, k := range names {
			b.conflictKey(k, recovered, reason)
		}
	}

	if b.in.Direction == Pull {
		b.folderClashes(remoteKeys, recovered)
	}
}

// folderClashes is the folder part of caseCollisions (pull only).
func (b *builder) folderClashes(remoteKeys []string, recovered map[string][]*remoteEntry) {
	sp := newSpellings()
	addPath := func(p string, isDir, remote bool) {
		segs := strings.Split(p, "/")
		for i := 1; i < len(segs); i++ {
			sp.add(strings.Join(segs[:i], "/")+"/", remote, b.in.FoldUnicode)
		}
		if isDir {
			sp.add(p+"/", remote, b.in.FoldUnicode)
		} else {
			sp.add(p, remote, b.in.FoldUnicode)
		}
	}
	for k := range b.localAll {
		addPath(k, false, false)
	}
	for _, d := range b.in.LocalDirs {
		addPath(strings.Trim(d, "/"), true, false)
	}
	for _, pr := range b.in.Problems {
		if pr.Dir {
			addPath(strings.Trim(pr.Rel, "/"), true, false)
		}
	}
	for _, k := range remoteKeys {
		addPath(k, false, true)
	}

	// Each clashing spelling, folders with their trailing "/", with its group's reason.
	clash := map[string]string{}
	for _, fk := range sortedKeys(sp) {
		g := sp[fk]
		names := g.names()
		bare := map[string]bool{}
		folder := false
		for _, n := range names {
			bare[strings.TrimSuffix(n, "/")] = true
			folder = folder || strings.HasSuffix(n, "/")
		}
		if len(g.remote) == 0 || len(bare) < 2 || !folder || sameSet(g.local, g.remote) {
			continue
		}
		reason := fmt.Sprintf("paths %s differ only in letter case, and a case-insensitive file system keeps them as one; nothing at or under them is synced",
			quoteList(names))
		if g.accents() {
			reason = fmt.Sprintf("paths %s differ only in letter case or in how accented letters are encoded, and this file system keeps them as one; nothing at or under them is synced",
				quoteList(names))
		}
		for _, n := range names {
			clash[n] = reason
		}
	}
	if len(clash) == 0 {
		return
	}
	// One pass over the keys: a key is left alone when one of its folders, or the key itself,
	// is a clashing spelling; the topmost one gives the reason. Linear in the length of the
	// keys, however many nested folders clash only because their parents do.
	for _, k := range append(sortedKeys(b.localAll), remoteKeys...) {
		reason, hit := "", false
		for i := 0; i < len(k) && !hit; i++ {
			if k[i] == '/' {
				reason, hit = clash[k[:i+1]]
			}
		}
		if !hit {
			reason, hit = clash[k]
		}
		if hit {
			b.conflictKey(k, recovered, reason)
		}
	}
}

// conflictKey leaves local key k and the assets matched to it alone, as conflicts.
func (b *builder) conflictKey(k string, recovered map[string][]*remoteEntry, reason string) {
	b.conflictLocalKey(k, reason)
	for _, e := range recovered[k] {
		b.conflictRemote(k, e, reason)
	}
}

// caseGroup is the spellings of one group, by side. cases holds the foldKey of each spelling:
// more than one means the spellings differ in more than letter case (Unicode normalisation).
type caseGroup struct {
	local, remote map[string]bool
	cases         map[string]bool
}

// spellings groups spellings by groupKey.
type spellings map[string]*caseGroup

func newSpellings() spellings { return spellings{} }

// groupKey is the key names are grouped by: foldKey, of the canonical decomposition
// (fsname.NFD) where the file system folds Unicode normalisation. Linear in the name's length,
// no disk access.
func groupKey(name string, unicode bool) string {
	if unicode {
		name = fsname.NFD(name)
	}
	return foldKey(name)
}

// add files name under its groupKey; a folder's trailing "/" is left out of the key, so a file
// and a folder of one name fall together.
func (s spellings) add(name string, remote, unicode bool) {
	bare := strings.TrimSuffix(name, "/")
	fk := groupKey(bare, unicode)
	g := s[fk]
	if g == nil {
		g = &caseGroup{local: map[string]bool{}, remote: map[string]bool{}, cases: map[string]bool{}}
		s[fk] = g
	}
	g.cases[foldKey(bare)] = true
	if remote {
		g.remote[name] = true
	} else {
		g.local[name] = true
	}
}

// accents reports whether the group's spellings differ in more than letter case.
func (g *caseGroup) accents() bool { return len(g.cases) > 1 }

// names is every spelling of the group, sorted.
func (g *caseGroup) names() []string {
	all := map[string]bool{}
	for n := range g.local {
		all[n] = true
	}
	for n := range g.remote {
		all[n] = true
	}
	return sortedKeys(all)
}

func subset(a, b map[string]bool) bool {
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

func sameSet(a, b map[string]bool) bool { return len(a) == len(b) && subset(a, b) }
