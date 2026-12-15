package main

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// kebab turns an identifier or a tag into kebab-case, keeping acronyms whole:
// "listResourcesByAssetIDs" → "list-resources-by-asset-ids", "getCDNUsage" →
// "get-cdn-usage", "Product Environments" → "product-environments",
// "asset_relations" → "asset-relations".
//
// Words are split at spaces, underscores, hyphens and other punctuation; before an
// upper-case letter that follows a lower-case letter or a digit; and before the last
// letter of an upper-case run that is followed by lower-case letters ("CDNUsage" →
// "CDN", "Usage"). A run followed by a lone "s" is a plural acronym and stays whole
// ("IDs", "URLs").
func kebab(s string) string {
	r := []rune(s)
	var words []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			words = append(words, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	for i := 0; i < len(r); i++ {
		c := r[i]
		if !unicode.IsLetter(c) && !unicode.IsDigit(c) {
			flush()
			continue
		}
		if unicode.IsUpper(c) && len(cur) > 0 {
			prev := cur[len(cur)-1]
			if unicode.IsLower(prev) || unicode.IsDigit(prev) {
				flush()
			} else if unicode.IsUpper(prev) && i+1 < len(r) && unicode.IsLower(r[i+1]) && !pluralAcronym(r, i) {
				flush()
			}
		}
		cur = append(cur, c)
		// A plural acronym ends after its "s": "IDsFoo" → "IDs", "Foo".
		if c == 's' && len(cur) >= 3 && unicode.IsUpper(cur[len(cur)-2]) && unicode.IsUpper(cur[len(cur)-3]) {
			flush()
		}
	}
	flush()
	return strings.Join(words, "-")
}

// pluralAcronym reports whether the upper-case letter at r[i], inside an upper-case run,
// is followed by a lone "s" that ends the word: the "D" of "IDs" in "AssetIDs" or
// "AssetIDsBy".
func pluralAcronym(r []rune, i int) bool {
	if i+1 >= len(r) || r[i+1] != 's' {
		return false
	}
	return i+2 == len(r) || !unicode.IsLower(r[i+2])
}

var (
	mdLink   = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	mdStrong = regexp.MustCompile(`\*\*|__`)
	spaces   = regexp.MustCompile(`\s+`)
)

// abbreviations end with a full stop that does not end a sentence.
var abbreviations = []string{"e.g.", "i.e.", "etc.", "vs.", "approx.", "max.", "min.", "no."}

// oneLine collapses a description to plain single-line text: Markdown links become their
// text, bold markers go, and runs of white space become one space.
func oneLine(s string) string {
	s = mdLink.ReplaceAllString(s, "$1")
	s = mdStrong.ReplaceAllString(s, "")
	return strings.TrimSpace(spaces.ReplaceAllString(s, " "))
}

// firstSentence returns the first sentence of a description as one line, trimmed to max
// characters (runes) with "..." when cut.
func firstSentence(s string, max int) string {
	s = oneLine(s)
	for i := 0; i < len(s); i++ {
		if s[i] != '.' || i+1 < len(s) && s[i+1] != ' ' || endsWithAbbreviation(s[:i+1]) {
			continue
		}
		s = s[:i+1]
		break
	}
	return truncate(strings.TrimSpace(s), max)
}

func endsWithAbbreviation(s string) bool {
	lower := strings.ToLower(s)
	for _, a := range abbreviations {
		if strings.HasSuffix(lower, a) && (len(lower) == len(a) || !isWordByte(lower[len(lower)-len(a)-1])) {
			return true
		}
	}
	return false
}

func isWordByte(b byte) bool {
	return b == '_' || b >= 'a' && b <= 'z' || b >= '0' && b <= '9'
}

// truncate cuts s to at most max runes, at a word boundary where it can, ending in "...".
func truncate(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)[:max-3]
	cut := string(r)
	if sp := strings.LastIndexByte(cut, ' '); sp > max/2 {
		cut = cut[:sp]
	}
	return strings.TrimRight(cut, " ,;:.-") + "..."
}

// titleFromTag derives a summary from a tag name: "Image To Video Prompts" → "Image to
// video prompts", "asset_relations" → "Asset relations".
func titleFromTag(tag string) string {
	words := strings.Split(kebab(tag), "-")
	if len(words) > 0 && words[0] != "" {
		words[0] = strings.ToUpper(words[0][:1]) + words[0][1:]
	}
	return strings.Join(words, " ")
}

var kebabName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
