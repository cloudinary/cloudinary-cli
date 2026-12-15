// Package suggest finds the known names closest to a mistyped one, so that
// "unknown command" and "unknown field" errors can say "did you mean ...".
//
// Distance is Levenshtein over runes, compared case-insensitively. The largest
// distance offered grows with the name's length: a third of its runes, at most
// 2 (the rule rustc and clang use), so a short name is not "corrected" into an
// unrelated word. The package uses only the standard library and writes to no
// stream.
package suggest

import (
	"slices"
	"strings"
	"unicode/utf8"
)

// distanceCap is the largest edit distance ever offered as a suggestion.
const distanceCap = 2

// maxDistance is the largest edit distance offered for a name of n runes: a
// third of n, at most distanceCap. Names of 1 to 2 runes get 0, 3 to 5 get 1,
// 6 or more get 2.
func maxDistance(n int) int {
	return min(distanceCap, n/3)
}

// maxResults is the most suggestions Closest returns.
const maxResults = 3

// Closest returns the candidates closest to name: at most three, nearest
// first, ties in the candidates' order. A candidate qualifies when its
// case-insensitive Levenshtein distance from name is at most a third of
// name's length in runes, capped at 2: a name of 1 to 2 runes matches only a
// candidate equal to it ignoring case, 3 to 5 runes allow one edit, 6 or more
// allow two.
func Closest(name string, candidates []string) []string {
	if name == "" {
		return nil
	}
	lname := strings.ToLower(name)
	nameLen := utf8.RuneCountInString(lname)
	limit := maxDistance(nameLen)

	type match struct {
		candidate string
		distance  int
	}
	var matches []match
	seen := make(map[string]bool)
	for _, c := range candidates {
		if c == "" || seen[c] {
			continue
		}
		seen[c] = true
		lc := strings.ToLower(c)
		if diff := utf8.RuneCountInString(lc) - nameLen; diff > limit || diff < -limit {
			continue
		}
		if d := levenshtein(lname, lc); d <= limit {
			matches = append(matches, match{candidate: c, distance: d})
		}
	}
	if len(matches) == 0 {
		return nil
	}
	slices.SortStableFunc(matches, func(a, b match) int { return a.distance - b.distance })
	if len(matches) > maxResults {
		matches = matches[:maxResults]
	}
	out := make([]string, len(matches))
	for i, m := range matches {
		out[i] = m.candidate
	}
	return out
}

// levenshtein returns the edit distance between a and b, counting runes, using
// two rows of the dynamic-programming table.
func levenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	curr := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		curr[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			curr[j] = min(
				prev[j]+1,      // deletion
				curr[j-1]+1,    // insertion
				prev[j-1]+cost, // substitution
			)
		}
		prev, curr = curr, prev
	}
	return prev[len(rb)]
}

// Distance returns the case-insensitive Levenshtein distance between a and b, counting runes,
// with no bound: for callers that apply a fixed bound of their own.
func Distance(a, b string) int {
	return levenshtein(strings.ToLower(a), strings.ToLower(b))
}
