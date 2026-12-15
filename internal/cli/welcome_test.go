package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/welcome"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain/keychaintest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/style"
	buildinfo "github.com/cloudinary/cloudinary-cli/v2/internal/version"
)

// welcomeRun runs args with the given terminal state, environment and terminal width (0: the
// width cannot be read), following the Unix rules for styling (the locale, COLORTERM) on every
// machine: Windows' rules (Windows Terminal, escape sequences turned on) are
// TestWelcomeLayoutWindows'. The keychain fails the test if called, and the width and
// virtual-terminal probes fail it if called off a terminal.
func welcomeRun(t *testing.T, args []string, stdinTTY, stdoutTTY bool, env map[string]string, width int) result {
	t.Helper()
	rc, _, _ := runctx.NewTest("", env)
	rc.GOOS = "linux"
	rc.StdinIsTerminal, rc.StdoutIsTerminal, rc.StderrIsTerminal = stdinTTY, stdoutTTY, stdoutTTY
	rc.Keychain = keychaintest.New().FailIfCalled(t)
	rc.KeychainAvailable = func() bool { return true }
	rc.TerminalWidth = func() (int, bool) {
		if !stdinTTY || !stdoutTTY {
			t.Errorf("%q: the terminal width was read off a terminal", args)
		}
		return width, width > 0
	}
	rc.EnableVirtualTerminal = func() bool {
		t.Errorf("%q: virtual terminal processing was asked for off Windows", args)
		return false
	}
	return runWith(context.Background(), rc, args)
}

// TestWelcomeGate: bare `cld` shows the welcome screen only with stdin and stdout on a
// terminal, CI neither "true" nor "1", TERM not "dumb" and a terminal at least 60 columns wide.
// Every other run, and every run with an argument or flag, is what it was before: root help
// byte for byte (or, with --json, the same JSON help and summary line as off a terminal), with
// the same exit code and stderr.
func TestWelcomeGate(t *testing.T) {
	t.Parallel()
	rootHelp := readGolden(t, "help/root.golden")
	argSets := [][]string{nil, {}, {"--no-input"}, {"--non-interactive"}, {"--json"}, {"--quiet"}, {"--help"}, {"-h"}}
	envs := []map[string]string{
		nil,
		{"CI": "true"},
		{"CI": "1"},
		{"CI": "false"},
		{"TERM": "dumb"},
		{"TERM": "xterm-256color", "COLORTERM": "truecolor", "LANG": "en_US.UTF-8"},
		{"NO_COLOR": "1"},
	}
	widths := []int{0, 59, 60, 79, 80, 200}
	shown := 0
	for _, args := range argSets {
		ref := welcomeRun(t, args, false, false, nil, 80)
		if ref.code != 0 {
			t.Fatalf("%q off a terminal: exit %d, stderr %q", args, ref.code, ref.stderr)
		}
		if !slices.Contains(args, "--json") && (ref.stdout != rootHelp || ref.stderr != "") {
			t.Fatalf("%q off a terminal is not root help:\n%s\nstderr %q", args, ref.stdout, ref.stderr)
		}
		for _, env := range envs {
			for mask := range 4 {
				stdinTTY, stdoutTTY := mask&1 != 0, mask&2 != 0
				for _, w := range widths {
					where := fmt.Sprintf("%q env %v stdin tty %v stdout tty %v width %d", args, env, stdinTTY, stdoutTTY, w)
					got := welcomeRun(t, args, stdinTTY, stdoutTTY, env, w)
					want := len(args) == 0 && stdinTTY && stdoutTTY &&
						env["CI"] != "true" && env["CI"] != "1" && env["TERM"] != "dumb" && (w == 0 || w >= welcome.MinWidth)
					if !want {
						// Help on a stdout that takes colour is styled, only adding escapes.
						styles := stdoutTTY && !slices.Contains(args, "--json") && env["CI"] != "true" &&
							env["CI"] != "1" && env["TERM"] != "dumb" && env["NO_COLOR"] == ""
						if strings.Contains(got.stdout, "\x1b") != styles {
							t.Errorf("%s: styled %v, want %v", where, !styles, styles)
						}
						if unstyled(got) != ref {
							t.Errorf("%s: differs from the run off a terminal\n got %+v\nwant %+v", where, got, ref)
						}
						continue
					}
					shown++
					if got.code != 0 || got.stderr != "" || !strings.Contains(got.stdout, "Cloudinary CLI") ||
						!strings.Contains(got.stdout, "cld learn") || got.stdout == rootHelp {
						t.Errorf("%s: no welcome screen: exit %d, stderr %q, stdout\n%s", where, got.code, got.stderr, got.stdout)
					}
				}
			}
		}
	}
	if shown == 0 {
		t.Fatal("the welcome screen was never shown")
	}
}

// TestWelcomeScreenRun checks the screen bare `cld` writes: the version `cld --version`
// reports, the layout the environment asks for, and the colour mode.
func TestWelcomeScreenRun(t *testing.T) {
	t.Parallel()
	version := buildinfo.Version
	if v := runArgs([]string{"--version"}).stdout; !strings.Contains(v, "version: "+version+"\n") {
		t.Fatalf("cld --version does not report %q: %q", version, v)
	}
	for _, tt := range []struct {
		name  string
		env   map[string]string
		width int
		want  welcome.Input
	}{
		{"utf-8, truecolor", map[string]string{"LANG": "en_US.UTF-8", "COLORTERM": "truecolor"}, 100,
			welcome.Input{Width: 100, Color: style.TrueColor, Unicode: true}},
		{"utf8 in LC_CTYPE, 24bit", map[string]string{"LC_CTYPE": "C.utf8", "COLORTERM": "24bit"}, 80,
			welcome.Input{Width: 80, Color: style.TrueColor, Unicode: true}},
		{"256 colours", map[string]string{"LANG": "en_GB.UTF-8"}, 80,
			welcome.Input{Width: 80, Color: style.Color256, Unicode: true}},
		{"LC_ALL wins", map[string]string{"LC_ALL": "C", "LANG": "en_US.UTF-8"}, 80,
			welcome.Input{Width: 80, Color: style.Color256}},
		{"no locale", nil, 80, welcome.Input{Width: 80, Color: style.Color256}},
		{"NO_COLOR", map[string]string{"LANG": "en_US.UTF-8", "NO_COLOR": "1", "COLORTERM": "truecolor"}, 80,
			welcome.Input{Width: 80, Unicode: true}},
		{"empty NO_COLOR", map[string]string{"LANG": "en_US.UTF-8", "NO_COLOR": ""}, 80,
			welcome.Input{Width: 80, Color: style.Color256, Unicode: true}},
		{"unread width", map[string]string{"LANG": "en_US.UTF-8"}, 0,
			welcome.Input{Width: 80, Color: style.Color256, Unicode: true}},
		{"unread width, COLUMNS", map[string]string{"LANG": "en_US.UTF-8", "COLUMNS": "70"}, 0,
			welcome.Input{Width: 70, Color: style.Color256, Unicode: true}},
		{"narrow", map[string]string{"LANG": "en_US.UTF-8"}, 70,
			welcome.Input{Width: 70, Color: style.Color256, Unicode: true}},
	} {
		got := welcomeRun(t, nil, true, true, tt.env, tt.width)
		want := tt.want
		want.Version = version
		if got.stdout != welcome.Render(want) || got.stderr != "" || got.code != 0 {
			t.Errorf("%s: got exit %d, stderr %q, stdout\n%s\nwant\n%s", tt.name, got.code, got.stderr, got.stdout, welcome.Render(want))
		}
	}
}

// TestWelcomeLayoutWindows: on Windows the logo, Unicode and colour need Windows Terminal
// (WT_SESSION) and escape sequences switched on; any other console gets plain ASCII.
func TestWelcomeLayoutWindows(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		env    map[string]string
		vt     func() bool
		calls  int
		wantIn welcome.Input
	}{
		{"console", map[string]string{"LANG": "en_US.UTF-8", "COLORTERM": "truecolor"}, func() bool { return true }, 0, welcome.Input{Width: 80}},
		{"Windows Terminal", map[string]string{"WT_SESSION": "x", "COLORTERM": "truecolor"}, func() bool { return true }, 1,
			welcome.Input{Width: 80, Color: style.TrueColor, Unicode: true}},
		// Nothing styled: the console's mode is left alone (style.Detect decides first).
		{"Windows Terminal, NO_COLOR", map[string]string{"WT_SESSION": "x", "NO_COLOR": "1"}, func() bool { return true }, 0,
			welcome.Input{Width: 80, Unicode: true}},
		{"VT refused", map[string]string{"WT_SESSION": "x"}, func() bool { return false }, 1, welcome.Input{Width: 80}},
		{"no VT probe", map[string]string{"WT_SESSION": "x"}, nil, 0, welcome.Input{Width: 80}},
	} {
		calls := 0
		vt := tt.vt
		if vt != nil {
			vt = func() bool { calls++; return tt.vt() }
		}
		env := tt.env
		in, ok := welcomeLayout(welcomeProbe{
			stdinTTY: true, stdoutTTY: true, getenv: func(k string) string { return env[k] },
			width: func() (int, bool) { return 80, true }, goos: "windows", enableVT: vt,
		})
		if !ok || in != tt.wantIn || calls != tt.calls {
			t.Errorf("%s: got %+v, %v, %d calls; want %+v, %d calls", tt.name, in, ok, calls, tt.wantIn, tt.calls)
		}
	}
	// Off a terminal, or in CI, nothing is asked of the console.
	for _, p := range []welcomeProbe{
		{stdinTTY: true, getenv: func(string) string { return "" }},
		{stdinTTY: true, stdoutTTY: true, getenv: func(k string) string { return map[string]string{"CI": "true", "WT_SESSION": "x"}[k] }},
	} {
		p.goos = "windows"
		p.enableVT = func() bool { t.Error("virtual terminal processing asked for"); return true }
		p.width = func() (int, bool) { return 80, true }
		if _, ok := welcomeLayout(p); ok {
			t.Errorf("%+v: welcome shown", p)
		}
	}
}

// TestWelcomeCloud: the cloud on the screen is the one cld would use, resolved without the
// keychain, the network or a lock, and with nothing written; any error resolving is "not
// connected", never an error. No key, secret or address reaches the screen.
func TestWelcomeCloud(t *testing.T) {
	t.Parallel()
	const key, secret = "135792468013579", "welcomeSECRETvalue-0042"
	for _, tt := range []struct {
		name     string
		profiles string // cld-profiles.json, or "" for none
		config   string // config.json, or "" for none
		env      map[string]string
		want     string
	}{
		{"nothing", "", "", nil, "not connected"},
		{"keychain default", `{"version": 1, "default": "kc", "profiles": {"kc": {"address": "cloudinary://` + key + `@kc-cloud", "store": "keychain"}}}`,
			"", nil, "kc-cloud"},
		{"broken profiles file", `{"version": 1, "default": `, `{"old": "cloudinary://` + key + `:` + secret + `@old-cloud", "__default__": "old"}`,
			map[string]string{"CLOUDINARY_URL": "cloudinary://" + key + ":" + secret + "@env-cloud"}, "not connected"},
		{"profiles file of another version", `{"version": 99}`, "", nil, "not connected"},
		{"old CLI OAuth default", "", `{"browser": "cloudinary://oauth-cloud?oauth_token=tok` + secret + `", "__default__": "browser"}`,
			nil, "not connected"},
		{"old CLI default", "", `{"old": "cloudinary://` + key + `:` + secret + `@old-cloud", "__default__": "old"}`, nil, "old-cloud"},
		{"old config not JSON", "", `{`, map[string]string{"CLOUDINARY_URL": "cloudinary://" + key + ":" + secret + "@env-cloud"}, "not connected"},
		{"CLOUDINARY_URL", "", "", map[string]string{"CLOUDINARY_URL": "cloudinary://" + key + ":" + secret + "@env-cloud"}, "env-cloud"},
		{"split environment", "", "", map[string]string{"CLOUDINARY_CLOUD_NAME": "split-cloud", "CLOUDINARY_API_KEY": key, "CLOUDINARY_API_SECRET": secret}, "split-cloud"},
		{"bad CLOUDINARY_URL", "", "", map[string]string{"CLOUDINARY_URL": "nonsense " + secret}, "not connected"},
	} {
		dir := t.TempDir()
		if tt.profiles != "" {
			if err := os.WriteFile(filepath.Join(dir, "cld-profiles.json"), []byte(tt.profiles), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if tt.config != "" {
			if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(tt.config), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		before := snapshot(t, dir)
		// CLD_NO_USAGE: this test is about the cloud name alone, resolved with no keychain call;
		// the usage lookup, which may read the keychain, is TestWelcomeUsage*.
		env := map[string]string{"CLOUDINARY_HOME": dir, "LANG": "en_US.UTF-8", "CLD_NO_USAGE": "1"}
		for k, v := range tt.env {
			env[k] = v
		}
		got := welcomeRun(t, nil, true, true, env, 80)
		if got.code != 0 || got.stderr != "" {
			t.Errorf("%s: exit %d, stderr %q", tt.name, got.code, got.stderr)
		}
		header := ""
		for line := range strings.Lines(got.stdout) {
			if strings.Contains(line, "Cloudinary CLI") {
				header = line
			}
		}
		if !strings.Contains(header, " · "+tt.want+" · ") {
			t.Errorf("%s: header %q, want the cloud %q", tt.name, header, tt.want)
		}
		for _, bad := range []string{key, secret, "cloudinary://", "oauth", "tok"} {
			if strings.Contains(got.stdout, bad) {
				t.Errorf("%s: %q on the screen:\n%s", tt.name, bad, got.stdout)
			}
		}
		if after := snapshot(t, dir); !mapsEqual(before, after) {
			t.Errorf("%s: files changed: before %v, after %v", tt.name, before, after)
		}
	}
}

// TestWelcomeMentionsExist: every command and flag the welcome screen names is real: `cld
// <word>` is a root command, and every flag after it is one of that command's (or a global
// flag); a bare flag is a global flag.
func TestWelcomeMentionsExist(t *testing.T) {
	t.Parallel()
	root := newRoot(&runctx.Options{})
	hasFlag := func(cmd *cobra.Command, f string) bool {
		if name, ok := strings.CutPrefix(f, "--"); ok {
			return cmd.Flags().Lookup(name) != nil || cmd.InheritedFlags().Lookup(name) != nil || root.PersistentFlags().Lookup(name) != nil
		}
		short := strings.TrimPrefix(f, "-")
		return cmd.Flags().ShorthandLookup(short) != nil || root.PersistentFlags().ShorthandLookup(short) != nil
	}
	for _, m := range welcome.Mentions() {
		words := strings.Fields(m)
		cmd := root
		if words[0] == "cld" {
			words = words[1:]
			if !strings.HasPrefix(words[0], "-") {
				found, _, err := root.Find(words[:1])
				if err != nil || found == root {
					t.Errorf("%q: cld %s is not a command", m, words[0])
					continue
				}
				cmd, words = found, words[1:]
			}
		}
		for _, w := range words {
			if strings.HasPrefix(w, "-") && !hasFlag(cmd, w) {
				t.Errorf("%q: %s is not a flag of %s", m, w, cmd.CommandPath())
			}
		}
	}
}
