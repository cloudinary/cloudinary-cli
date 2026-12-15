package initcmd

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// The advice is at most two sentences and worded as advice.
func TestAdvice(t *testing.T) {
	t.Parallel()
	if n := strings.Count(Advice, ". "); n != 1 || !strings.HasSuffix(Advice, ".") || !strings.Contains(Advice, "ask before changing") {
		t.Errorf("advice %q", Advice)
	}
	if !slices.Equal(Fields(), append(DefaultFields(), FieldAdvice, FieldGuidance)) ||
		slices.Contains(DefaultFields(), FieldGuidance) || slices.Contains(DefaultFields(), FieldAdvice) {
		t.Errorf("fields %v / %v", Fields(), DefaultFields())
	}
}

func TestSetsURL(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]bool{
		"CLOUDINARY_URL=x":            true,
		"  CLOUDINARY_URL = x":        true,
		"export CLOUDINARY_URL=x":     true,
		"export\tCLOUDINARY_URL =x":   true,
		"A=1\nCLOUDINARY_URL=":        true,
		"# CLOUDINARY_URL=x":          false,
		"CLOUDINARY_URLX=x":           false,
		"MY_CLOUDINARY_URL=x":         false,
		"exportCLOUDINARY_URL=x":      false,
		"echo CLOUDINARY_URL=x":       false,
		"":                            false,
		"CLOUDINARY_URL":              false,
		"A=1\r\nCLOUDINARY_URL=x\r\n": true,
	} {
		if got := setsURL([]byte(in)); got != want {
			t.Errorf("%q: %v, want %v", in, got, want)
		}
	}
}

func TestPastedAddress(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"cloudinary://k:s@c":                           "cloudinary://k:s@c",
		" CLOUDINARY_URL=cloudinary://k:s@c ":          "cloudinary://k:s@c",
		"export CLOUDINARY_URL = 'cloudinary://k:s@c'": "cloudinary://k:s@c",
		`"cloudinary://k:s@c"`:                         "cloudinary://k:s@c",
	} {
		if got := pastedAddress(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

func TestServiceCode(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		`{"error":{"message":"x","code":"ip_rate_limit_exceeded"}}`: "ip_rate_limit_exceeded",
		`{"code":"agent_registration_disabled"}`:                    "agent_registration_disabled",
		`{"error":"just text"}`:                                     "",
		`{"error":{"code":42}}`:                                     "",
		`<html>`:                                                    "",
	} {
		if got := serviceCode([]byte(in)); got != want {
			t.Errorf("%s: %q", in, got)
		}
	}
}

// The answer is read leniently: the top level first, then product_environments[0]; the secret
// is declared, even inside api_environment_variable.
func TestParseAnswer(t *testing.T) {
	t.Parallel()
	var declared []string
	rc, _, _ := runctx.NewTest("", nil)
	rc.SecretSink = func(s string) { declared = append(declared, s) }
	a, err := parseAnswer(rc, []byte(`{"cloud_name":"top","product_environments":[{"cloud_name":"nested","api_key":"111",
		"api_secret":"s1-long-secret","api_environment_variable":"CLOUDINARY_URL=cloudinary://111:s1-long-secret@nested"}],
		"delivery_ips":["1.2.3.4"],"claimed":false,"x":{"y":1}}`))
	if err != nil || a.CloudName != "top" || a.APIKey != "111" || a.APISecret != "s1-long-secret" || !slices.Equal(a.DeliveryIPs, []string{"1.2.3.4"}) {
		t.Errorf("%+v %v", a, err)
	}
	if !slices.Contains(declared, "s1-long-secret") || !slices.Contains(declared, "cloudinary://111:s1-long-secret@nested") {
		t.Errorf("declared %q", declared)
	}
	for _, bad := range []string{`[]`, `"x"`, `{}`, `{"cloud_name":"c","api_key":"k"}`} {
		if _, err := parseAnswer(rc, []byte(bad)); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

// declareAddresses declares only an address with a secret: the scheme in running text is not
// one.
func TestDeclareAddresses(t *testing.T) {
	t.Parallel()
	var declared []string
	rc, _, _ := runctx.NewTest("", nil)
	rc.SecretSink = func(s string) { declared = append(declared, s) }
	declareAddresses(rc, "use the same cloudinary:// value; or cloudinary://k:sec-ret-1@c, done")
	if !slices.Equal(declared, []string{"cloudinary://k:sec-ret-1@c,", "sec-ret-1"}) {
		t.Errorf("declared %q", declared)
	}
}

func TestCheckEnvFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if _, err := checkEnvFile(filepath.Join(dir, "missing", ".env"), ""); err == nil {
		t.Error("a file in a missing directory was accepted")
	}
	if _, err := checkEnvFile(dir, ""); err == nil {
		t.Error("a directory was accepted")
	}
	big := filepath.Join(dir, "big")
	_ = os.WriteFile(big, make([]byte, maxEnvFileBytes+1), 0o600)
	if _, err := checkEnvFile(big, ""); err == nil {
		t.Error("a file over the limit was accepted")
	}
	// A file that appears between the check and the write is not replaced.
	late := filepath.Join(dir, "late")
	tgt, err := checkEnvFile(late, "")
	if err != nil || tgt.exists {
		t.Fatal(err)
	}
	_ = os.WriteFile(late, []byte("mine\n"), 0o600)
	if _, err := writeEnvFile(tgt, "CLOUDINARY_URL=x"); err == nil {
		t.Error("a file created since the check was replaced")
	}
	if data, _ := os.ReadFile(late); string(data) != "mine\n" {
		t.Errorf("late: %q", data)
	}
}

// gitIgnored reads the ignore files git reads, and says unknown (never warns) when it cannot
// be sure.
func TestGitIgnored(t *testing.T) {
	t.Parallel()
	repo := func(t *testing.T, files map[string]string) string {
		t.Helper()
		root := t.TempDir()
		_ = os.MkdirAll(filepath.Join(root, ".git", "info"), 0o700)
		for name, content := range files {
			p := filepath.Join(root, name)
			_ = os.MkdirAll(filepath.Dir(p), 0o700)
			_ = os.WriteFile(p, []byte(content), 0o600)
		}
		return root
	}
	home := t.TempDir()
	for _, c := range []struct {
		name  string
		files map[string]string
		file  string
		want  ignoreState
	}{
		{"no ignore file", nil, ".env", notIgnored},
		{"basename", map[string]string{".gitignore": "# x\n.env\n"}, ".env", ignored},
		{"glob", map[string]string{".gitignore": "*.env\n.env*\n"}, ".env.local", ignored},
		{"basename in a subdirectory", map[string]string{".gitignore": ".env\n"}, "app/.env", ignored},
		{"anchored, elsewhere", map[string]string{".gitignore": "/config/.env\n"}, ".env", notIgnored},
		{"anchored", map[string]string{".gitignore": "/config/.env\n"}, "config/.env", ignored},
		{"directory", map[string]string{".gitignore": "secrets/\n"}, "secrets/.env", ignored},
		{"directory only", map[string]string{".gitignore": ".env/\n"}, ".env", notIgnored},
		{"nested .gitignore", map[string]string{"app/.gitignore": ".env\n"}, "app/.env", ignored},
		{"nested, not above", map[string]string{"app/.gitignore": ".env\n"}, ".env", notIgnored},
		{"info/exclude", map[string]string{".git/info/exclude": ".env\n"}, ".env", ignored},
		{"other names", map[string]string{".gitignore": "node_modules\n*.log\n"}, ".env", notIgnored},
		{"negation", map[string]string{".gitignore": "*\n!.env\n"}, ".env", ignoreUnknown},
		{"double star", map[string]string{".gitignore": "**/.env\n"}, ".env", ignoreUnknown},
		{"excludesfile", map[string]string{".git/config": "[core]\n\texcludesFile = ~/.ignore\n"}, ".env", ignoreUnknown},
	} {
		root := repo(t, c.files)
		if got := gitIgnored(filepath.Join(root, c.file), home, ""); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	// Outside a work tree: no warning.
	if got := gitIgnored(filepath.Join(t.TempDir(), ".env"), home, ""); got != notInRepo {
		t.Errorf("outside: %v", got)
	}
	// The global ignore file, and a global excludesfile setting.
	g := t.TempDir()
	_ = os.MkdirAll(filepath.Join(g, ".config", "git"), 0o700)
	_ = os.WriteFile(filepath.Join(g, ".config", "git", "ignore"), []byte(".env\n"), 0o600)
	if got := gitIgnored(filepath.Join(repo(t, nil), ".env"), g, ""); got != ignored {
		t.Errorf("global ignore: %v", got)
	}
	h := t.TempDir()
	_ = os.WriteFile(filepath.Join(h, ".gitconfig"), []byte("[core]\nexcludesfile = x\n"), 0o600)
	if got := gitIgnored(filepath.Join(repo(t, nil), ".env"), h, ""); got != ignoreUnknown {
		t.Errorf("global excludesfile: %v", got)
	}
	// A worktree's .git file naming its git directory.
	wt := t.TempDir()
	gd := filepath.Join(t.TempDir(), "gitdir")
	_ = os.MkdirAll(filepath.Join(gd, "info"), 0o700)
	_ = os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: "+gd+"\n"), 0o600)
	_ = os.WriteFile(filepath.Join(gd, "info", "exclude"), []byte(".env\n"), 0o600)
	if got := gitIgnored(filepath.Join(wt, ".env"), home, ""); got != ignored {
		t.Errorf("worktree: %v", got)
	}
}

// SetsURL sees a BOM, CR-only line endings and a quoted key.
func TestSetsURLReview(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]bool{
		"\ufeffCLOUDINARY_URL=x":    true,
		"A=1\rCLOUDINARY_URL=x\r":   true,
		`"CLOUDINARY_URL"=x`:        true,
		`export 'CLOUDINARY_URL'=x`: true,
		`"CLOUDINARY_URL=x"`:        false,
		"A=1\rB=2\r":                false,
	} {
		if got := setsURL([]byte(in)); got != want {
			t.Errorf("%q: %v, want %v", in, got, want)
		}
	}
}

// unsavedError keeps a created cloud: CANCELLED when the run was cancelled, IO otherwise; the
// claim link last in the message when there is one, and "lost" only without it.
func TestUnsavedError(t *testing.T) {
	t.Parallel()
	a := answer{CloudName: "c1", ClaimURL: "https://console.example/claim?t=1", APISecret: "sec-ret-value-0001"}
	cause := clierr.New(clierr.IO, "Could not open the lock file.")
	rc, _, _ := runctx.NewTest("", nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rc.Ctx = ctx
	var e *clierr.Error
	if err := (&Options{}).unsavedError(rc, a, nil, "cloudinary://1:sec-ret-value-0001@c1", cause); !errors.As(err, &e) ||
		e.Code != clierr.Cancelled || !strings.HasSuffix(e.Message, a.ClaimURL) || strings.Contains(e.Message+e.Fix, a.APISecret) {
		t.Errorf("cancelled: %v", err)
	}
	// Cancelled, the fix keeps to this cloud: running cld init again would make another.
	if !strings.Contains(e.Fix, "claim link") || strings.Contains(e.Fix, "run cld init again") {
		t.Errorf("cancelled fix %q", e.Fix)
	}
	rc.Ctx = context.Background()
	if err := (&Options{}).unsavedError(rc, answer{CloudName: "c1"}, nil, "x", cause); !errors.As(err, &e) ||
		e.Code != clierr.IO || !strings.Contains(e.Message, "so it is lost") || !strings.Contains(e.Message, cause.Message) {
		t.Errorf("no claim link: %v", err)
	}
}

// A machine with a public IPv6 address gets a warning after creating a cloud that delivers only
// to IPv4 addresses; nothing is called over the network (the addresses come from a stand-in).
func TestIPv6Warning(t *testing.T) {
	t.Parallel()
	addrs := func(ips ...string) func() ([]net.Addr, error) {
		return func() ([]net.Addr, error) {
			var out []net.Addr
			for _, s := range ips {
				_, n, err := net.ParseCIDR(s)
				if err != nil {
					t.Fatal(err)
				}
				n.IP = net.ParseIP(strings.Split(s, "/")[0])
				out = append(out, n)
			}
			return out, nil
		}
	}
	want := "Media is delivered only to 203.0.113.7, but this machine has a public IPv6 address and may reach Cloudinary over IPv6, " +
		"where delivery URLs then answer 401 with x-cld-error: ACL deny; claiming the cloud lifts the restriction " +
		"(a new cloud can also allow an IPv6 address with --ip)."
	if got := ipv6Warning([]string{"203.0.113.7"}, addrs("127.0.0.1/8", "::1/128", "2001:db8::5/64")); got != want {
		t.Errorf("got %q", got)
	}
	if n := strings.Count(want, ". "); n != 0 {
		t.Errorf("more than one sentence: %q", want)
	}
	for name, c := range map[string]struct {
		ips   []string
		addrs func() ([]net.Addr, error)
	}{
		"IPv4 only":                {[]string{"203.0.113.7"}, addrs("127.0.0.1/8", "192.168.1.4/24", "::1/128")},
		"link-local and ULA only":  {[]string{"203.0.113.7"}, addrs("fe80::1/64", "fd00::1/64")},
		"an IPv6 delivery address": {[]string{"203.0.113.7", "2001:db8::5"}, addrs("2001:db8::5/64")},
		"addresses not readable":   {[]string{"203.0.113.7"}, func() ([]net.Addr, error) { return nil, errors.New("no") }},
	} {
		if got := ipv6Warning(c.ips, c.addrs); got != "" {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// guidance is left out of the record when the service sent none, unless --fields names it; a
// guidance that is not a string is kept as sent, never dropped.
func TestGuidanceField(t *testing.T) {
	t.Parallel()
	o := &Options{}
	if names := o.record(rec{action: ActionExisting}).Names(); slices.Contains(names, FieldGuidance) || !slices.Contains(names, FieldAdvice) {
		t.Errorf("no guidance: %v", names)
	}
	if v, _ := o.record(rec{guidance: "Save this."}).Get(FieldGuidance); v != "Save this." {
		t.Errorf("guidance %v", v)
	}
	o.guidanceAsked = true
	if names := o.record(rec{}).Names(); !slices.Equal(names, Fields()) {
		t.Errorf("--fields guidance: %v", names)
	}
	for body, want := range map[string]string{
		`{"guidance":"text"}`:           `"text"`,
		`{"guidance":["a","b"]}`:        `["a","b"]`,
		`{"guidance":{"steps":[1.50]}}`: `{"steps":[1.50]}`,
		`{"guidance":""}`:               `null`,
		`{"guidance":null}`:             `null`,
		`{}`:                            `null`,
		`{"product_environments":[{"guidance":"in env"}]}`: `"in env"`,
	} {
		var top map[string]json.RawMessage
		if err := json.Unmarshal([]byte(body), &top); err != nil {
			t.Fatal(err)
		}
		var env map[string]json.RawMessage
		var envs []map[string]json.RawMessage
		if json.Unmarshal(top["product_environments"], &envs) == nil && len(envs) > 0 {
			env = envs[0]
		}
		got, _ := json.Marshal(guidance(top, env))
		if string(got) != want {
			t.Errorf("%s: %s, want %s", body, got, want)
		}
	}
}

// Git's home for its global ignore file: HOME everywhere; on Windows, where HOME is usually
// unset outside Git's own shell, USERPROFILE (as Git for Windows reads it). Each platform's rule
// runs on this machine.
func TestHomeDirForGit(t *testing.T) {
	for _, c := range []struct {
		goos string
		env  map[string]string
		want string
	}{
		{"linux", map[string]string{"HOME": "/home/u", "USERPROFILE": `C:\Users\u`}, "/home/u"},
		{"linux", map[string]string{"USERPROFILE": `C:\Users\u`}, ""},
		{"darwin", map[string]string{"HOME": "/Users/u"}, "/Users/u"},
		{"windows", map[string]string{"HOME": `C:\h`, "USERPROFILE": `C:\Users\u`}, `C:\h`},
		{"windows", map[string]string{"USERPROFILE": `C:\Users\u`}, `C:\Users\u`},
		{"windows", nil, ""},
	} {
		rc, _, _ := runctx.NewTest("", c.env)
		rc.HomeDir, rc.GOOS = "", c.goos
		if got := homeDir(rc); got != c.want {
			t.Errorf("%s %v: %q, want %q", c.goos, c.env, got, c.want)
		}
	}
}
