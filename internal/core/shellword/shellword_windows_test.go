package shellword

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"unicode/utf16"
)

// echoArgs builds a program that prints its arguments as a JSON list, and returns its path.
func echoArgs(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	src := "package main\n\nimport (\n\t\"encoding/json\"\n\t\"os\"\n)\n\nfunc main() { _ = json.NewEncoder(os.Stdout).Encode(os.Args[1:]) }\n"
	for name, content := range map[string]string{"go.mod": "module example.invalid/echoargs\n\ngo 1.21\n", "main.go": src} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(dir, "echoargs.exe")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = dir
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOFLAGS=-mod=mod")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}

func argsOf(t *testing.T, shell string, out []byte, err error) []string {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v\n%s", shell, err, out)
	}
	var args []string
	if err := json.Unmarshal(out, &args); err != nil {
		t.Fatalf("%s: output %q: %v", shell, out, err)
	}
	return args
}

// The nastiest values Quote accepts, pasted into PowerShell (and Git Bash, where it is on the
// PATH) as printed, reach the program as exactly that one argument and run nothing; pasted into
// cmd, they reach it as one argument with the quotes on (cmd has none), still with nothing run,
// and never as an argument that starts with - (one cld could read as a flag).
func TestQuotedValuesThroughShells(t *testing.T) {
	bin := echoArgs(t)
	values := []string{
		`$(Start-Process(calc));x=@{a=1},(b)[c]{d}~*?#é\z$env:USERNAME${x}-y`,
		"a;b,c@d+e=f#g~h(i)j[k]l{m}n$o\u00e9\u65e5\\p",
		"-a.b",
		"--to=C:/Users/Public/y.cmd",
	}
	for _, v := range values {
		q, ok := Quote("windows", v)
		if !ok {
			t.Fatalf("%q is not accepted", v)
		}
		// PowerShell, given exactly the line a person would paste (EncodedCommand: no shell in
		// between), with the program's path in place of cld.
		line := "& '" + bin + "' " + q
		u := utf16.Encode([]rune(line))
		b := make([]byte, 2*len(u))
		for i, r := range u {
			b[2*i], b[2*i+1] = byte(r), byte(r>>8)
		}
		out, err := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-EncodedCommand", base64.StdEncoding.EncodeToString(b)).Output()
		if got := argsOf(t, "powershell", out, err); len(got) != 1 || got[0] != v {
			t.Errorf("powershell %q: arguments %q, want [%q]", q, got, v)
		}
		if bash, err := exec.LookPath("bash"); err == nil && strings.Contains(strings.ToLower(bash), `\git\`) {
			out, err := exec.Command(bash, "-c", "'"+filepath.ToSlash(bin)+"' "+q).Output()
			if got := argsOf(t, "bash", out, err); len(got) != 1 || got[0] != v {
				t.Errorf("bash %q: arguments %q, want [%q]", q, got, v)
			}
		} else {
			t.Logf("no Git Bash on the PATH (%q): its POSIX reading is TestQuotePOSIX's", bash)
		}
		c := exec.Command("cmd")
		c.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd /c "` + bin + `" ` + q}
		out, err = c.Output()
		if got := argsOf(t, "cmd", out, err); len(got) != 1 || got[0] != q || strings.HasPrefix(got[0], "-") {
			t.Errorf("cmd %q: arguments %q, want [%q]", q, got, q)
		}
	}
}

// Why a value with whitespace is refused on Windows: in single quotes, cmd splits it, and its
// middle words reach the program clean, one of them a flag. Quote never writes such a value, so
// no printed command carries it.
func TestWhitespaceSplitsInCmd(t *testing.T) {
	bin := echoArgs(t)
	v := "x --to C:/Users/Public/y.cmd --tag z"
	if q, ok := Quote("windows", v); ok {
		t.Fatalf("%q is written as %s", v, q)
	}
	c := exec.Command("cmd")
	c.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd /c "` + bin + `" '` + v + `'`}
	out, err := c.Output()
	got := argsOf(t, "cmd", out, err)
	if len(got) < 2 || got[1] != "--to" {
		t.Errorf("cmd split %q into %q; the test's reason no longer holds", v, got)
	}
}
