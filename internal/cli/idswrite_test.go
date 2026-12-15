package cli

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// `cld config -ud -q` cleared the default and then failed with USAGE
// because its result had no ID to print. A run reported as a usage failure must not have
// written anything. This walks every visible root command: each that can write is run with -q
// and with -0 in a mode where it writes, against the fake API and a temporary config home, and
// must either succeed or fail before any write request and any file change. A new root command
// must be added to writingLines or to readOnlyCommands, so the walk cannot miss it.

// readOnlyCommands never write: no write request, no file.
var readOnlyCommands = []string{"ls", "get", "url", "search", "search_folders", "learn", "whoami", "errors", "completion"}

// writingLines returns, for each command that can write, command lines that write. dir is an
// example directory (exampleDir); the config home holds testTargetName and a default.
func writingLines(dir string) map[string][][]string {
	return map[string][][]string{
		"upload":        {{"upload", filepath.Join(dir, "photo.jpg"), "--folder", "f"}},
		"tag":           {{"tag", "add", "sale", "a", "b"}},
		"mv":            {{"mv", "a", "b"}},
		"rm":            {{"rm", "a", "b", "--yes"}},
		"download":      {{"download", "sample", "--to", filepath.Join(dir, "out.jpg"), "--yes"}},
		"sync":          {{"sync", filepath.Join(dir, "images"), "products", "--push", "-K", "-w", "1"}},
		"upload_dir":    {{"upload_dir", filepath.Join(dir, "images"), "-f", "products", "-w", "1"}},
		"clone":         {{"clone", testTargetURL, "-F"}},
		"regen_derived": {{"regen_derived", "t_thumb", "-F"}},
		"migrate":       {{"migrate", "legacy", filepath.Join(dir, "urls.txt")}},
		"api":           {{"api", "upload", "destroy-asset", "--public-id", "a", "--resource-type", "image", "--yes"}, {"api", "assets", "rename-asset", "--from-public-id", "a", "--to-public-id", "b", "--resource-type", "image"}},
		"admin":         {{"admin", "delete_resources", "public_ids=a", "--yes"}},
		"uploader":      {{"uploader", "destroy", "a", "--yes"}},
		// With a default saved, init reports it and writes nothing (initcmd_test.go covers -q
		// with a cloud created).
		"init": {{"init", "--no-check"}},
		// A real sign-in needs the browser and the authorization server, which this walk must
		// never reach: login runs as a dry run; logout with nothing signed in writes nothing
		// (login_test.go covers both writing, against stand-ins).
		"login":  {{"login", "--cloud", "demo", "--no-browser", "--dry-run"}},
		"logout": {{"logout", "--all", "--yes"}},
		"config": {
			{"config", "-ud"}, {"config", "-d", "other"}, {"config", "-rm", "other", "--yes"},
			{"config", "-n", "fresh", cfgURLNew, "--no-check"}, {"config", "-n", "fresh", cfgURLNew},
			{"config", "-url", cfgURLNew, "--no-check"}, {"config", "-n", testTargetName, cfgURLNew, "--no-check", "--yes"},
		},
	}
}

// isWriteRequest reports whether req changes something: isWrite's uploads, explicit calls,
// deletions and delivery fetches, and any other POST, PUT or DELETE that is not a search.
func isWriteRequest(req *http.Request) bool {
	if isWrite(req) {
		return true
	}
	switch req.Method {
	case http.MethodPost, http.MethodPut, http.MethodDelete:
		return !strings.HasSuffix(req.URL.Path, "/search")
	}
	return false
}

// treeState describes every file under dirs: path, size, time and content hash.
func treeState(t *testing.T, dirs ...string) string {
	t.Helper()
	var b strings.Builder
	for _, d := range dirs {
		_ = filepath.WalkDir(d, func(p string, e fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			// Lstat, not e.Info(): on Windows a listing reports an entry's times as its parent's
			// index holds them, which NTFS brings up to date lazily.
			info, err := os.Lstat(p)
			if err != nil {
				return nil
			}
			fmt.Fprintf(&b, "%s %d %d", p, info.Size(), info.ModTime().UnixNano())
			if !e.IsDir() {
				data, _ := os.ReadFile(p)
				fmt.Fprintf(&b, " %x", sha256.Sum256(data))
			}
			b.WriteString("\n")
			return nil
		})
	}
	return b.String()
}

func TestIDModesNeverFailAfterAWrite(t *testing.T) {
	t.Parallel()
	lines := writingLines(t.TempDir())
	for _, c := range newRoot(&runctx.Options{}).Commands() {
		if !c.IsAvailableCommand() {
			continue
		}
		if _, ok := lines[c.Name()]; !ok && !slices.Contains(readOnlyCommands, c.Name()) {
			t.Errorf("root command %q is in neither writingLines nor readOnlyCommands", c.Name())
		}
	}
	var report []string
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for k := range lines {
			if !yield(k) {
				return
			}
		}
	}) {
		for i := range lines[name] {
			for _, mode := range []string{"-q", "-0"} {
				dir := exampleDir(t)
				home := t.TempDir()
				cfg := `{"` + testTargetName + `": "` + testTargetURL + `", "other": "` + cfgURLB + `", "__default__": "other"}`
				if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(cfg), 0o600); err != nil {
					t.Fatal(err)
				}
				args := append(slices.Clone(writingLines(dir)[name][i]), mode)
				before := treeState(t, dir, home)
				rc, api := offlineTest(map[string]string{"CLOUDINARY_HOME": home})
				rc.Stdin = unreadStdin{t}
				got := runWith(context.Background(), rc, args)
				writes := 0
				for _, r := range api.requests() {
					if isWriteRequest(r) {
						writes++
					}
				}
				changed := treeState(t, dir, home) != before
				report = append(report, fmt.Sprintf("%q: exit %d, %d writes, files changed %v", args, got.code, writes, changed))
				if got.code != 0 && (writes > 0 || changed) {
					t.Errorf("%q: exit %d after %d write requests (files changed: %v); stderr %q",
						args, got.code, writes, changed, got.stderr)
				}
			}
		}
	}
	t.Log("\n" + strings.Join(report, "\n"))
}
