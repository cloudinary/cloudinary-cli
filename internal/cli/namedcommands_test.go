package cli

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// cldWord finds "cld <word>" in a string: a command a fix, tip, warning, outcome or next
// action tells people to run.
var cldWord = regexp.MustCompile(`\bcld (<[a-z]+>|[a-z][a-z0-9_-]*)`)

// notCommands are the words that follow "cld" in a string without naming a command: the
// placeholders of help and fixes, and prose where cld is the subject ("cld did not change
// it"). A new entry must be one of these two kinds, never a command that does not exist.
var notCommands = map[string]bool{
	// Placeholders.
	"<command>": true,
	// Prose.
	"adds": true, "cannot": true, "did": true, "does": true, "flag": true, "itself": true,
	"opens": true, "sends": true, "sets": true, "signs": true, "would": true,
}

// TestNamedCommandsExist: every "cld <word>" in a string literal of the non-test Go files
// under internal/ names a root command of the full tree, or is a placeholder or prose
// (notCommands). A fix that names a command which does not exist (cld config) sends people
// and agents nowhere.
func TestNamedCommandsExist(t *testing.T) {
	t.Parallel()
	roots := map[string]bool{}
	for _, c := range newRoot(&runctx.Options{}).Commands() {
		roots[c.Name()] = true
		for _, a := range c.Aliases {
			roots[a] = true
		}
	}
	fset := token.NewFileSet()
	seen := 0
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			for _, m := range cldWord.FindAllStringSubmatch(s, -1) {
				seen++
				if !roots[m[1]] && !notCommands[m[1]] {
					t.Errorf("%s: %q names cld %s, which is not a command", fset.Position(lit.Pos()), s, m[1])
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen < 100 {
		t.Errorf("only %d mentions of cld <word> found; the scan is not reading the sources", seen)
	}
}
