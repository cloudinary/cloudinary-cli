package main

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// completionStartRuns are the completion requests timed against the start-time budget:
// a command name, the API groups, a group's operations and an operation's flags.
var completionStartRuns = [][]string{
	{"__complete", "up"},
	{"__complete", "api", ""},
	{"__complete", "api", "assets", ""},
	{"__complete", "api", "assets", "list-images", "--"},
}

// TestE2ECompletionStartTime times each completion request as TestStartTime times a run,
// against the 20 ms budget (checkStart: the median CPU time and the fastest wall-clock time of
// 20 warm runs, each over the baseline's). `cld --version` is logged beside them.
func TestE2ECompletionStartTime(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the binary; skipped under -short")
	}
	ctx, cancel := context.WithTimeout(context.Background(), startTestTimeout)
	defer cancel()
	bin := buildCLD(ctx, t)
	completes := func(out []byte) bool { return strings.Contains(string(out), ":") }
	for _, args := range completionStartRuns {
		st, base := startTime(ctx, t, bin, args, completes)
		checkStart(t, args, st, base, "the completion start-time budget")
	}
	startTime(ctx, t, bin, []string{"--version"}, completes)
}

// TestE2ECompletionMakesNoRequest gives the binary dummy credentials that point at a local
// server, with saved configurations too, and checks that 30 different completion requests send
// it nothing, leave stderr empty and exit 0, and leave the config file and its lock file as
// they were.
func TestE2ECompletionMakesNoRequest(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the binary; skipped under -short")
	}
	ctx, cancel := context.WithTimeout(context.Background(), e2eTimeout)
	defer cancel()
	bin := buildCLD(ctx, t)
	rec := &recorder{}
	srv := httptest.NewServer(rec)
	defer srv.Close()
	env := e2eEnv(t, dummyURL(srv.URL), "CLOUDINARY_ACCOUNT_URL=account://key:"+e2eSecret+"@acct")
	home := strings.TrimPrefix(env[0], "HOME=")
	cfg := filepath.Join(home, "config.json")
	files := map[string]string{
		cfg:           `{"prod": "` + dummyURL(srv.URL) + `", "staging": "` + dummyURL(srv.URL) + `", "__default__": "prod"}`,
		cfg + ".lock": "",
	}
	stamp := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	for p, data := range files {
		if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	requests := [][]string{
		{""}, {"up"}, {"whoami", ""}, {"whoami", "--"}, {"ls", ""}, {"ls", "--json", ""}, {"rm", "x", "--yes", ""},
		{"upload", "a.jpg", "--resource-type", ""}, {"api", ""}, {"api", "assets", ""},
		{"api", "assets", "list-images", "--"}, {"api", "usage", "get-usage", "--json", ""},
		{"admin", ""}, {"admin", "ping", ""}, {"uploader", "upload", ""}, {"config", "-ls", ""},
		{"config", "-s", ""}, {"clone", ""}, {"--profile", ""}, {"-C", ""},
		{"-C", "prod", "whoami", ""}, {"sync", "a", "b", "--push", ""}, {"search", "-A", ""},
		{"learn", ""}, {"errors", ""}, {"completion", ""}, {"--version", ""}, {"--help", ""},
		{"migrate", "m", ""}, {"nope", ""},
	}
	if len(requests) != 30 {
		t.Fatalf("%d requests, want 30", len(requests))
	}
	for _, words := range requests {
		r := runCLD(ctx, t, bin, env, append([]string{"__complete"}, words...)...)
		if r.code != 0 || r.stderr != "" || !strings.Contains(r.stdout, ":") {
			t.Errorf("__complete %q: exit %d, stderr %q, stdout %q", words, r.code, r.stderr, r.stdout)
		}
		if strings.Contains(r.stdout, "://") || strings.Contains(r.stdout, "{") {
			t.Errorf("__complete %q: an address or a summary on stdout: %q", words, r.stdout)
		}
		noSecret(t, "__complete", r)
	}
	if n := len(rec.requests()); n != 0 {
		t.Errorf("completion requests sent %d requests to the server", n)
	}
	names := runCLD(ctx, t, bin, env, "__complete", "--profile", "")
	if names.stdout != "prod\nstaging\n:4\n" {
		t.Errorf("--profile names: %q", names.stdout)
	}
	for p, data := range files {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := os.ReadFile(p)
		if string(got) != data || !info.ModTime().Equal(stamp) {
			t.Errorf("%s changed: %q, %v", filepath.Base(p), got, info.ModTime())
		}
	}
	entries, _ := os.ReadDir(home)
	if len(entries) != 2 {
		t.Errorf("the home holds %d entries, want the config file and its lock file only", len(entries))
	}
}

// TestE2ECompletionScripts checks the scripts with each shell's own syntax check where it is
// installed, and completes `cld up` and `cld api ass` in a real bash session.
func TestE2ECompletionScripts(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the binary; skipped under -short")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the shells checked here are not on Windows")
	}
	ctx, cancel := context.WithTimeout(context.Background(), e2eTimeout)
	defer cancel()
	bin := buildCLD(ctx, t)
	dir := t.TempDir()
	env := e2eEnv(t, "")
	scripts := map[string]string{}
	for _, shell := range []string{"bash", "zsh", "fish", "powershell"} {
		r := runCLD(ctx, t, bin, env, "completion", shell)
		if r.code != 0 || r.stderr != "" || !strings.Contains(r.stdout, "cld") || strings.Contains(r.stdout, filepath.Dir(bin)) {
			t.Fatalf("completion %s: exit %d, stderr %q", shell, r.code, r.stderr)
		}
		p := filepath.Join(dir, "cld."+shell)
		if err := os.WriteFile(p, []byte(r.stdout), 0o600); err != nil {
			t.Fatal(err)
		}
		scripts[shell] = p
	}
	for shell, check := range map[string][]string{"bash": {"-n"}, "zsh": {"-n"}, "fish": {"--no-execute"}} {
		path, err := exec.LookPath(shell)
		if err != nil {
			t.Logf("%s is not installed: its script is generated and shape-checked only", shell)
			continue
		}
		out, err := exec.CommandContext(ctx, path, append(check, scripts[shell])...).CombinedOutput()
		if err != nil {
			t.Errorf("%s %v: %v\n%s", shell, check, err, out)
		}
	}

	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not installed: no real session")
	}
	// The generated script uses bash-completion's _init_completion when it is loaded, and
	// otherwise its own minimal version, which calls bash-completion's _get_comp_words_by_ref.
	// bash-completion is not installed here, so the session defines that one function the way
	// bash-completion does for a line with no word breaks inside words; everything else is the
	// generated script and the binary.
	session := `
_get_comp_words_by_ref() { cur=${COMP_WORDS[COMP_CWORD]}; prev=${COMP_WORDS[COMP_CWORD-1]}; words=("${COMP_WORDS[@]}"); cword=$COMP_CWORD; }
source "$1"
spec=$(complete -p cld) || exit 3
fn=${spec#*-F }; fn=${fn%% *}
try() {
	COMP_WORDS=("$@"); COMP_CWORD=$(( ${#COMP_WORDS[@]} - 1 ))
	COMP_LINE="${COMP_WORDS[*]}"; COMP_POINT=${#COMP_LINE}; COMPREPLY=()
	"$fn" cld "${COMP_WORDS[COMP_CWORD]}" "${COMP_WORDS[COMP_CWORD-1]}" 2>/dev/null
	printf '%s\n' "${COMPREPLY[@]}"; echo ---
}
try cld up
try cld api ass
try cld upload --resource-type ""
`
	cmd := exec.CommandContext(ctx, bash, "--norc", "--noprofile", "-c", session, "session", scripts["bash"])
	home := t.TempDir()
	cmd.Env = []string{"PATH=" + filepath.Dir(bin) + ":/usr/bin:/bin", "HOME=" + home, "CLOUDINARY_HOME=" + home}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("bash session: %v\n%s", err, out)
	}
	parts := strings.Split(string(out), "---\n")
	if len(parts) < 3 {
		t.Fatalf("bash session output: %q", out)
	}
	for i, want := range [][]string{{"upload", "upload_dir", "uploader"}, {"asset-metadata", "asset-relations", "assets"},
		{"auto", "image", "video", "raw"}} {
		got := strings.Fields(parts[i])
		for _, w := range want {
			if !slices.Contains(got, w) {
				t.Errorf("bash completion %d: %q lacks %q", i, got, w)
			}
		}
	}
}
