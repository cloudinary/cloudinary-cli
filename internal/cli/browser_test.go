package cli

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// browserCommands are the command lines that open a browser in an interactive run.
var browserCommands = [][]string{
	{"search", "-d"},
	{"search_folders", "-d"},
	{"url", "sample", "--open"},
}

// TestBrowserOnlyThroughRunContext: search -d, search_folders -d and url --open open a browser
// only through rc.OpenURL, once, with the address they print; with no opener (every other test)
// they open nothing and their output is the same. A command that started the platform's opener
// itself would open real browser tabs whenever the tests run.
func TestBrowserOnlyThroughRunContext(t *testing.T) {
	t.Parallel()
	for _, args := range browserCommands {
		rc, _ := offlineTest(nil)
		rc.StdinIsTerminal = true
		var opened []string
		rc.OpenURL = func(u string) error { opened = append(opened, u); return nil }
		with := runWith(context.Background(), rc, args)
		if with.code != 0 || len(opened) != 1 || !strings.HasPrefix(opened[0], "https://") ||
			!strings.Contains(with.stdout, opened[0]) {
			t.Errorf("%q with an opener: exit %d, opened %q, stdout %q, stderr %q", args, with.code, opened, with.stdout, with.stderr)
		}

		rc, _ = offlineTest(nil)
		rc.StdinIsTerminal = true
		without := runWith(context.Background(), rc, args)
		if without != with {
			t.Errorf("%q: output differs without an opener:\n%+v\nwith one:\n%+v", args, without, with)
		}
	}
}

// TestNoPlatformOpenerOutsideMain: cmd/cld/browser.go is the only Go source that starts the
// platform's browser opener. Anywhere else it bypasses rc.OpenURL, which tests leave nil, and
// running the tests opens real browser tabs. A directory with its own go.mod is another module,
// which this one does not build, and is not walked.
func TestNoPlatformOpenerOutsideMain(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..")
	allowed := filepath.Join(root, "cmd", "cld", "browser.go")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path == root {
				return nil
			}
			if strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || path == allowed {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, opener := range []string{`"xdg-open"`, `"rundll32"`, `exec.Command("open"`} {
			if strings.Contains(string(b), opener) {
				t.Errorf("%s starts the platform's browser opener (%s); open a browser only through rc.OpenURL", path, opener)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
