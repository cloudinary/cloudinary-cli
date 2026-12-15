package keychain

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const (
	modulePath   = "github.com/cloudinary/cloudinary-cli/v2"
	keyringPath  = "github.com/zalando/go-keyring"
	keychainDir  = "internal/core/keychain"
	keychainTest = modulePath + "/internal/core/keychain/keychaintest"
)

// neverImported are module roots no file imports directly: go-keyring brings them in.
var neverImported = []string{"github.com/godbus/dbus", "github.com/danieljoos/wincred"}

// testOnlyIdents are go-keyring functions that must not appear in non-test code: the test
// helpers that swap the provider, and DeleteAll.
var testOnlyIdents = map[string]bool{"MockInit": true, "MockInitWithError": true, "DeleteAll": true}

func under(imp, root string) bool { return imp == root || strings.HasPrefix(imp, root+"/") }

// importProblem returns why file (a slash path relative to the module root) may not import imp,
// or "".
func importProblem(file, imp string) string {
	isTest := strings.HasSuffix(file, "_test.go")
	dir := filepath.ToSlash(filepath.Dir(file))
	if under(imp, keyringPath) && dir != keychainDir {
		return "only " + keychainDir + " may import " + keyringPath
	}
	for _, root := range neverImported {
		if under(imp, root) {
			return root + " is used only through " + keyringPath + ", never imported directly"
		}
	}
	if imp == keychainTest && !isTest {
		return "keychaintest is for _test.go files only"
	}
	return ""
}

func TestImportProblem(t *testing.T) {
	cases := []struct {
		file, imp string
		bad       bool
	}{
		{"internal/core/keychain/system.go", keyringPath, false},
		{"internal/core/keychain/system_test.go", keyringPath, false},
		{"internal/core/keychain/x.go", keyringPath + "/secret_service", false},
		{"internal/core/keychain/keychaintest/fake.go", keyringPath, true},
		{"internal/core/config/store.go", keyringPath, true},
		{"internal/cli/root_test.go", keyringPath, true},
		{"cmd/cld/main.go", keyringPath + "/secret_service", true},
		{"internal/core/keychain/system.go", "github.com/godbus/dbus/v5", true},
		{"internal/core/keychain/system.go", "github.com/godbus/dbus", true},
		{"internal/core/keychain/system.go", "github.com/danieljoos/wincred", true},
		{"internal/cli/x.go", keychainTest, true},
		{"internal/cli/x_test.go", keychainTest, false},
		{"internal/cli/x.go", modulePath + "/internal/core/keychain", false},
		{"internal/cli/x.go", "github.com/zalando/go-keyringx", false},
		{"internal/cli/x.go", "fmt", false},
	}
	for _, c := range cases {
		if got := importProblem(c.file, c.imp) != ""; got != c.bad {
			t.Errorf("importProblem(%q, %q) = %v, want %v", c.file, c.imp, got, c.bad)
		}
	}
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		} else if !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found above the working directory")
		}
		dir = parent
	}
}

// TestKeyringImportRule parses every Go file in the module (build tags ignored, so every
// platform's files are seen) and checks the import rule and that the library's test helpers and
// DeleteAll are not named outside _test.go files.
func TestKeyringImportRule(t *testing.T) {
	root := moduleRoot(t)
	fset := token.NewFileSet()
	files, importers := 0, 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if path != root && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") ||
				name == "testdata" || name == "bin" || name == "dist") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		files++
		for _, spec := range f.Imports {
			imp, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			if under(imp, keyringPath) {
				importers++
			}
			if why := importProblem(rel, imp); why != "" {
				t.Errorf("%s imports %q: %s", rel, imp, why)
			}
		}
		if strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && testOnlyIdents[id.Name] {
				t.Errorf("%s: %s names %s, which non-test code must never use", rel, fset.Position(id.Pos()), id.Name)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files < 50 || importers == 0 {
		t.Fatalf("scanned %d files and found %d imports of %s: the walk is not seeing the module", files, importers, keyringPath)
	}
}
