package core

import (
	"errors"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const modulePath = "github.com/cloudinary/cloudinary-cli/v2"

// forbiddenInCore lists the import roots no package under internal/core may use: the command layer
// and the flag library sit above the core.
var forbiddenInCore = []string{
	"github.com/spf13/cobra",
	"github.com/spf13/pflag",
}

// forbiddenAnywhere lists the import roots no package in the module may use.
var forbiddenAnywhere = []string{
	"github.com/spf13/cobra/doc",
	"github.com/itchyny/gojq/cli",
}

// underPath reports whether imp is root itself or a sub-path of it.
func underPath(imp, root string) bool {
	return imp == root || strings.HasPrefix(imp, root+"/")
}

// forbiddenCoreImport reports whether a file under internal/core may not import imp.
func forbiddenCoreImport(imp string) bool {
	for _, root := range forbiddenInCore {
		if underPath(imp, root) {
			return true
		}
	}
	return underPath(imp, modulePath) && !underPath(imp, modulePath+"/internal/core")
}

// forbiddenModuleImport reports whether no file in the module may import imp.
func forbiddenModuleImport(imp string) bool {
	for _, root := range forbiddenAnywhere {
		if underPath(imp, root) {
			return true
		}
	}
	return false
}

func TestForbiddenCoreImport(t *testing.T) {
	cases := []struct {
		imp  string
		want bool
	}{
		{"github.com/spf13/cobra", true},
		{"github.com/spf13/cobra/doc", true},
		{"github.com/spf13/pflag", true},
		{modulePath + "/internal/cli", true},
		{modulePath + "/internal/commands/version", true},
		{modulePath + "/internal/version", true},
		{modulePath + "/cmd/cld", true},
		{modulePath, true},
		{modulePath + "/internal/core", false},
		{modulePath + "/internal/core/clierr", false},
		{modulePath + "/internal/corelike", true},
		{"github.com/spf13/cobrax", false},
		{"fmt", false},
		{"github.com/itchyny/gojq", false},
		{"golang.org/x/term", false},
	}
	for _, c := range cases {
		if got := forbiddenCoreImport(c.imp); got != c.want {
			t.Errorf("forbiddenCoreImport(%q) = %v, want %v", c.imp, got, c.want)
		}
	}
}

func TestForbiddenModuleImport(t *testing.T) {
	cases := []struct {
		imp  string
		want bool
	}{
		{"github.com/spf13/cobra/doc", true},
		{"github.com/spf13/cobra/doc/sub", true},
		{"github.com/itchyny/gojq/cli", true},
		{"github.com/spf13/cobra", false},
		{"github.com/spf13/cobra/docs", false},
		{"github.com/itchyny/gojq", false},
		{"github.com/itchyny/gojq/client", false},
		{"fmt", false},
	}
	for _, c := range cases {
		if got := forbiddenModuleImport(c.imp); got != c.want {
			t.Errorf("forbiddenModuleImport(%q) = %v, want %v", c.imp, got, c.want)
		}
	}
}

// goFileImports walks root and calls check for every import of every .go file.
// It skips hidden and underscore directories, testdata, bin, dist and nested
// modules, and returns the number of files parsed.
func goFileImports(t *testing.T, root string, check func(file, imp string)) int {
	t.Helper()
	fset := token.NewFileSet()
	files := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path == root {
				return nil
			}
			name := d.Name()
			if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") ||
				name == "testdata" || name == "bin" || name == "dist" {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		files++
		for _, spec := range f.Imports {
			imp, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			check(path, imp)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walking %s: %v", root, err)
	}
	return files
}

// moduleRoot walks up from the working directory to the directory holding go.mod.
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

func TestCoreImportsNothingAboveIt(t *testing.T) {
	coreDir := filepath.Join(moduleRoot(t), "internal", "core")
	n := goFileImports(t, coreDir, func(file, imp string) {
		if forbiddenCoreImport(imp) {
			t.Errorf("%s imports %q: internal/core must not import cobra, pflag or module packages outside internal/core", file, imp)
		}
	})
	t.Logf("scanned %d Go files under %s", n, coreDir)
}

func TestNoForbiddenImportsAnywhere(t *testing.T) {
	root := moduleRoot(t)
	n := goFileImports(t, root, func(file, imp string) {
		if forbiddenModuleImport(imp) {
			t.Errorf("%s imports %q, which the module must not use", file, imp)
		}
	})
	t.Logf("scanned %d Go files under %s", n, root)
}
