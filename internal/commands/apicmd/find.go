package apicmd

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/cloudinary/cloudinary-cli/v2/internal/api/ops"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// `cld api find <words>...` searches the generated table for the operations that fit a task,
// offline: no credentials, no request, no configuration. Its name is not a group's
// (TestFindNameIsFree): `search` is one, so the command is `find`.

// FindUse is the name of `cld api find`.
const FindUse = "find"

// Limits of -n, --max-results.
const (
	FindDefaultMax = 10
	FindMaxMax     = 50
)

// The fields of a match record, in declared order. command is the ID; the default table shows
// command, marker and summary.
const (
	findFieldCommand     = "command"
	findFieldMarker      = "marker"
	findFieldSummary     = "summary"
	findFieldGroup       = "group"
	findFieldOperation   = "operation"
	findFieldDestructive = "destructive"
	findFieldWrite       = "write"
	findFieldScore       = "score"
)

// FindFields returns the fields of a match record, in order.
func FindFields() []string {
	return []string{findFieldCommand, findFieldMarker, findFieldSummary, findFieldGroup, findFieldOperation,
		findFieldDestructive, findFieldWrite, findFieldScore}
}

// FindDefaultFields returns the columns of the default table, in declared order.
func FindDefaultFields() []string {
	return []string{findFieldCommand, findFieldMarker, findFieldSummary}
}

// findExamples are the examples of `cld api find`; they run offline and need no quoting.
func findExamples() []string {
	return []string{"cld api find rename asset", "cld api find delete folder --json", "cld api find upload preset -q"}
}

// newFind builds `cld api find`.
func newFind(b Binder) *cobra.Command {
	maxResults := FindDefaultMax
	cmd := &cobra.Command{
		Use:   FindUse + " <words>...",
		Short: "Find the API operations for a task from a few words, offline.",
		Long: "Words are matched ignoring case, also as the start of a longer word, without a plural,\n" +
			"-ing or -ed ending, and through a few synonyms. Names and summaries weigh most; the best\n" +
			"matches come first.",
		Args: cobra.ArbitraryArgs,
	}
	cmd.Flags().IntVarP(&maxResults, "max-results", "n", FindDefaultMax, "Show at most this many operations, 1 to 50")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return b.Run(cmd, func(_ *runctx.Context, _ []string) (output.Result, error) {
			return runFind(args, maxResults)
		})
	}
	b.Fields(cmd, false, FindFields()...)
	if b.DefaultFields != nil {
		b.DefaultFields(cmd, FindDefaultFields()...)
	}
	b.Examples(cmd, findExamples()...)
	return cmd
}

// runFind is the command: the matches for the words, at most max of them, as records.
func runFind(words []string, max int) (output.Result, error) {
	query := strings.Join(strings.Fields(strings.Join(words, " ")), " ")
	if query == "" {
		return output.Result{}, usage("cld api find needs at least one word.",
			"Describe the task in a few words, for example: cld api find rename asset")
	}
	if max < 1 || max > FindMaxMax {
		return output.Result{}, usage(fmt.Sprintf("-n %d is out of range.", max),
			fmt.Sprintf("Pass -n from 1 to %d.", FindMaxMax))
	}
	if len(queryStems(query)) == 0 {
		return output.Result{}, usage("cld api find needs at least one word that is not a common word such as \"the\".",
			"Describe the task in a few words, for example: cld api find rename asset")
	}
	matches := FindOperations(query)
	if len(matches) == 0 {
		// The runner says the contract's "No results." for an empty list; the tip says what next.
		res := output.List()
		res.Tips = []string{"Run cld api to list the groups, then cld api <group> for their operations."}
		return res, nil
	}
	shown := matches[:min(max, len(matches))]
	records := make([]output.Record, len(shown))
	for i, m := range shown {
		records[i] = findRecord(m)
	}
	res := output.List(records...)
	noun := "operations"
	if len(matches) == 1 {
		noun = "operation"
	}
	res.Outcome = fmt.Sprintf("Found %d %s for \"%s\"; showing %d.", len(matches), noun, query, len(shown))
	res.NextActions = []output.NextAction{{
		Command:     findCommand(shown[0].Op) + " --help",
		Kind:        output.ActionRun,
		Description: "See the parameters of the best match.",
	}}
	return res, nil
}

// findCommand is the command line that runs op.
func findCommand(op *ops.Operation) string {
	return "cld " + Use + " " + op.Group + " " + op.Name
}

// findRecord is the record of one match.
func findRecord(m Match) output.Record {
	op := m.Op
	summary := op.Summary
	if strings.TrimSpace(summary) == "" {
		summary = op.Method + " " + op.Path
	}
	marker := ""
	switch {
	case op.Destructive:
		marker = "[destructive]"
	case op.Write:
		marker = "[write]"
	}
	return output.NewRecord(findFieldCommand,
		output.Field{Name: findFieldCommand, Value: findCommand(op)},
		output.Field{Name: findFieldMarker, Value: marker},
		output.Field{Name: findFieldSummary, Value: summary},
		output.Field{Name: findFieldGroup, Value: op.Group},
		output.Field{Name: findFieldOperation, Value: op.Name},
		output.Field{Name: findFieldDestructive, Value: op.Destructive},
		output.Field{Name: findFieldWrite, Value: op.Write},
		output.Field{Name: findFieldScore, Value: m.Score},
	)
}

// Match is an operation that matches a query, and its score.
type Match struct {
	Op    *ops.Operation
	Score float64
	// unmatched is how many words of the operation's name no query word matches, not counting
	// stop words and words that name one of its parameters (the "public-id" of
	// "delete-resources-by-public-id"); exact is how many query words equal a word of the name
	// as typed, before stemming. Both break ties.
	unmatched, exact int
}

// Scoring. The query and each operation's text are split into words on anything that is not a
// letter or a digit, lower-cased and stemmed (stem); stop words and repeated words of the query
// are dropped. Each field also holds its adjacent word pairs joined ("sub-folders" gives
// "subfolder"). A query word matches a field word equal to it at full weight, and at half
// weight one it starts (a query word of 4 or more letters) or one of its synonyms. The score is
// the sum, over the query's words, of the best weight each reaches: operation name 10, group
// name 8, summary 5, parameter names 1, description (the group's summary and the parameters'
// help) 1, plus 2 for a word that is the whole group name.
//
// An operation is a match when a query word reaches its name, group or summary; parameter
// names and description add to its score. Only when no operation matches that way do those
// alone make matches. Matches scoring under 60% of the best are dropped. The order is by score,
// then fewer words of the operation's name left unmatched (Match.unmatched), then more query
// words equal to a name word as typed, then group and operation name, so it is stable.
const (
	weightName    = 10
	weightGroup   = 8
	weightSummary = 5
	weightParam   = 1
	weightDesc    = 1
	bonusGroup    = 2
	// keepShare is the share of the best score a match needs to be listed.
	keepShare = 0.6
)

// stopWords are dropped from a query.
var stopWords = map[string]bool{
	"a": true, "an": true, "the": true, "of": true, "to": true, "for": true, "from": true, "in": true,
	"on": true, "by": true, "with": true, "and": true, "or": true, "my": true, "all": true, "i": true,
	"me": true, "how": true, "do": true, "is": true, "it": true, "this": true, "that": true, "into": true,
	"at": true, "as": true, "be": true, "can": true, "what": true, "which": true, "using": true, "via": true,
	"am": true, "are": true, "much": true, "many": true, "we": true, "our": true, "its": true,
}

// synonyms are sets of words that stand for one another, matched at half weight: the verbs and
// nouns the API's names and summaries use differently ("delete" tags, the summary says
// "removes"; an asset is a "resource").
var synonyms = [][]string{
	{"delete", "remove", "destroy"},
	{"add", "create", "new", "generate", "make"},
	{"list", "get", "show", "view", "fetch"},
	{"info", "details", "get"},
	{"find", "search", "query"},
	{"edit", "change", "update", "modify", "set"},
	{"rename", "move"},
	{"restore", "undelete", "recover"},
	{"webhook", "notification", "trigger"},
	{"zip", "archive"},
	{"usage", "storage", "quota", "consumption"},
	{"asset", "resource"},
}

// synonymsOf returns the stems of the synonyms of the stem q.
func synonymsOf(q string) []string {
	var out []string
	for _, set := range synonyms {
		stemmed := make([]string, len(set))
		for i, w := range set {
			stemmed[i] = stem(w)
		}
		if slices.Contains(stemmed, q) {
			for _, w := range stemmed {
				if w != q && !slices.Contains(out, w) {
					out = append(out, w)
				}
			}
		}
	}
	return out
}

// words splits s into lower-case words of letters and digits.
func words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// stem reduces a word so its forms compare equal, applying stemOnce until nothing changes, so
// stem(stem(w)) == stem(w): "settings" and "setting" are "sett", "ids" is "id", "policies" is
// "policy", "deleted" and "delete" are "delet"; "string" stays "string".
func stem(w string) string {
	for {
		next := stemOnce(w)
		if next == w {
			return w
		}
		w = next
	}
}

// stemOnce strips one ending: a plural first (-ies to -y; -es after s, x, z, ch or sh; -s, not
// -ss or -us), leaving at least 2 letters; else -ing or -ed, then a final -e, leaving at least 4.
func stemOnce(w string) string {
	n := len(w)
	switch {
	case strings.HasSuffix(w, "ies") && n-3 >= 2:
		return w[:n-3] + "y"
	case strings.HasSuffix(w, "es") && n-2 >= 2 && (strings.HasSuffix(w[:n-2], "s") || strings.HasSuffix(w[:n-2], "x") ||
		strings.HasSuffix(w[:n-2], "z") || strings.HasSuffix(w[:n-2], "ch") || strings.HasSuffix(w[:n-2], "sh")):
		return w[:n-2]
	case strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss") && !strings.HasSuffix(w, "us") && n-1 >= 2:
		return w[:n-1]
	case strings.HasSuffix(w, "ing") && n-3 >= 4:
		return w[:n-3]
	case strings.HasSuffix(w, "ed") && n-2 >= 4:
		return w[:n-2]
	case strings.HasSuffix(w, "e") && n-1 >= 4:
		return w[:n-1]
	}
	return w
}

// stems returns the stems of the words of s, then the stems of each pair of adjacent words
// joined, so "sub-folders" also gives "subfolder".
func stems(s string) []string {
	ws := words(s)
	out := make([]string, 0, 2*len(ws))
	for _, w := range ws {
		out = append(out, stem(w))
	}
	for i := 0; i+1 < len(ws); i++ {
		out = append(out, stem(ws[i]+ws[i+1]))
	}
	return out
}

// queryWord is one word of a query: its stem, its synonyms' stems and the word as typed.
type queryWord struct {
	stem, typed string
	syn         []string
}

// queryWords returns the distinct words of the query that are not stop words, in order.
func queryWords(query string) []queryWord {
	var out []queryWord
	for _, w := range words(query) {
		if stopWords[w] {
			continue
		}
		s := stem(w)
		if slices.ContainsFunc(out, func(q queryWord) bool { return q.stem == s }) {
			continue
		}
		out = append(out, queryWord{stem: s, typed: w, syn: synonymsOf(s)})
	}
	return out
}

// queryStems returns the stems of queryWords.
func queryStems(query string) []string {
	var out []string
	for _, q := range queryWords(query) {
		out = append(out, q.stem)
	}
	return out
}

// hit is the share of a field's weight q reaches on the word w: 1 for an equal word, 0.5 for a
// word it starts (q of 4 or more letters) or a synonym, 0 for none.
func hit(q queryWord, w string) float64 {
	switch {
	case w == q.stem:
		return 1
	case len(q.stem) >= 4 && len(w) > len(q.stem) && strings.HasPrefix(w, q.stem), slices.Contains(q.syn, w):
		return 0.5
	}
	return 0
}

// searchField is one weighted field of an operation, as stems.
type searchField struct {
	weight float64
	stems  []string
}

// fieldScore is the best weight q reaches in f.
func fieldScore(q queryWord, f searchField) float64 {
	best := 0.0
	for _, w := range f.stems {
		best = max(best, f.weight*hit(q, w))
	}
	return best
}

// FindOperations returns the operations that match query, best first (see Scoring).
func FindOperations(query string) []Match {
	qs := queryWords(query)
	if len(qs) == 0 {
		return nil
	}
	groupSummary := map[string]string{}
	for _, g := range ops.Groups() {
		groupSummary[g.Name] = g.Summary
	}
	var strong, weak []Match
	for i := range ops.Operations {
		op := &ops.Operations[i]
		var params, help []string
		for _, p := range op.Params {
			params = append(params, p.Name)
			help = append(help, p.Help)
		}
		main := []searchField{
			{weightName, stems(op.Name)},
			{weightGroup, stems(op.Group)},
			{weightSummary, stems(op.Summary)},
		}
		extra := []searchField{
			{weightParam, stems(strings.Join(params, " "))},
			{weightDesc, stems(groupSummary[op.Group] + " " + strings.Join(help, " "))},
		}
		group := strings.Join(words(op.Group), "")
		m := Match{Op: op}
		isStrong := false
		for _, q := range qs {
			best := 0.0
			for _, f := range main {
				best = max(best, fieldScore(q, f))
			}
			isStrong = isStrong || best > 0
			for _, f := range extra {
				best = max(best, fieldScore(q, f))
			}
			if best > 0 && q.stem == stem(group) {
				best += bonusGroup
			}
			m.Score += best
		}
		if m.Score == 0 {
			continue
		}
		nameWords := words(op.Name)
		paramStems := extra[0].stems
		for _, w := range nameWords {
			sw := stem(w)
			if stopWords[w] || slices.Contains(paramStems, sw) {
				continue // "by", and the key a name says it looks up by ("by-public-id")
			}
			if !slices.ContainsFunc(qs, func(q queryWord) bool { return hit(q, sw) > 0 }) {
				m.unmatched++
			}
		}
		for _, q := range qs {
			if slices.Contains(nameWords, q.typed) {
				m.exact++
			}
		}
		if isStrong {
			strong = append(strong, m)
		} else {
			weak = append(weak, m)
		}
	}
	out := strong
	if len(out) == 0 {
		out = weak
	}
	slices.SortStableFunc(out, compareMatches)
	if len(out) > 0 {
		floor := out[0].Score * keepShare
		out = slices.DeleteFunc(out, func(m Match) bool { return m.Score < floor })
	}
	return out
}

// compareMatches orders matches: higher score, fewer unmatched name words, more words as typed,
// then group and operation name.
func compareMatches(a, b Match) int {
	switch {
	case a.Score != b.Score:
		if a.Score > b.Score {
			return -1
		}
		return 1
	case a.unmatched != b.unmatched:
		return a.unmatched - b.unmatched
	case a.exact != b.exact:
		return b.exact - a.exact
	case a.Op.Group != b.Op.Group:
		return strings.Compare(a.Op.Group, b.Op.Group)
	}
	return strings.Compare(a.Op.Name, b.Op.Name)
}
