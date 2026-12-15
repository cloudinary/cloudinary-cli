package configcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestOldCLIReadsWhatConfigWrites saves, replaces, removes and sets the default with the command,
// then reads the file with the old CLI's own code (internal/core/config/testdata/oldcli_config.py),
// and saves with the old CLI and lists with the command. It needs CLD_TEST_PYTHON (a Python that
// can import the old CLI's dependencies) and CLD_TEST_OLDCLI (the old CLI's source checkout);
// without them it is skipped, as the store's interoperability tests are.
func TestOldCLIReadsWhatConfigWrites(t *testing.T) {
	py, src := os.Getenv("CLD_TEST_PYTHON"), os.Getenv("CLD_TEST_OLDCLI")
	if py == "" || src == "" {
		t.Skip("no old CLI for the interoperability test: set CLD_TEST_PYTHON and CLD_TEST_OLDCLI")
	}
	script, err := filepath.Abs(filepath.Join("..", "..", "core", "config", "testdata", "oldcli_config.py"))
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	newRun := func() *env {
		e := newEnv(t, map[string]string{"CLOUDINARY_HOME": home})
		e.dir, e.path = home, filepath.Join(home, "config.json")
		e.rc.Options.Yes = true
		return e
	}
	oldCLI := func(args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, py, append([]string{"-I", script, src}, args...)...)
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "CLOUDINARY") && !strings.HasPrefix(kv, "HOME=") && !strings.HasPrefix(kv, "PYTHON") {
				cmd.Env = append(cmd.Env, kv)
			}
		}
		cmd.Env = append(cmd.Env, "HOME="+home, "CLOUDINARY_HOME="+home)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("old CLI %s: %v\n%s", args[0], err, stderr.String())
		}
		return strings.TrimSpace(string(out))
	}
	type listing struct {
		Names   []string `json:"names"`
		Default *string  `json:"default"`
	}
	oldList := func() listing {
		t.Helper()
		var l listing
		if err := json.Unmarshal([]byte(oldCLI("list")), &l); err != nil {
			t.Fatal(err)
		}
		return l
	}
	must := func(o *Options) {
		t.Helper()
		o.NoCheck = true
		if _, err := newRun().run(o); err != nil {
			t.Fatal(err)
		}
	}

	must(saveOpts("prod", urlA))
	must(saveOpts("staging é", urlB))
	must(saveOpts("prod", urlNew)) // replace
	if l := oldList(); !slices.Equal(l.Names, []string{"prod", "staging é"}) || l.Default == nil || *l.Default != "prod" {
		t.Errorf("the old CLI read %+v", l)
	}
	must(newOpts().with(func(o *Options) { o.Default, o.DefaultSet = "staging é", true }))
	must(removeOpts("prod"))
	if l := oldList(); !slices.Equal(l.Names, []string{"staging é"}) || l.Default == nil || *l.Default != "staging é" {
		t.Errorf("the old CLI read %+v", l)
	}

	if got := oldCLI("save", "third", urlEnv); got != "no" {
		t.Errorf("old CLI save = %q", got)
	}
	e := newRun()
	res, err := e.run(newOpts().with(func(o *Options) { o.List = true }))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, r := range res.Records {
		names = append(names, r.ID())
	}
	if !slices.Equal(names, []string{"staging é", "third"}) {
		t.Errorf("cld listed %q", names)
	}
}
