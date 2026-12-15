package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private/privatetest"
)

// The built binary's `cld config`: a local server answers the save
// check through the upload_prefix of the address being saved; every run has a temporary HOME
// and CLOUDINARY_HOME and nothing else from the test's environment. All credentials are dummy.

const (
	cfgE2EKey       = "555566667777888"
	cfgE2ESecret    = "e2eCONFIGsecretValue-0001"
	cfgE2EBadSecret = "e2eREJECTEDsecretValue-02"
)

// cfgPingServer answers GET /v1_1/<cloud>/ping: ok for the good key pair, else 401 with a
// message that echoes the request and its Authorization header (masking must hold).
type cfgPingServer struct {
	mu   sync.Mutex
	seen []*http.Request
}

func (s *cfgPingServer) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	s.mu.Lock()
	s.seen = append(s.seen, req)
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	user, pass, _ := req.BasicAuth()
	if req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/ping") && user == cfgE2EKey && pass == cfgE2ESecret {
		_, _ = w.Write([]byte(`{"status":"ok"}`))
		return
	}
	w.WriteHeader(http.StatusUnauthorized)
	msg, _ := json.Marshal("Invalid credentials for " + req.URL.String() + " " + req.Header.Get("Authorization") + " " + pass)
	_, _ = w.Write([]byte(`{"error":{"message":` + string(msg) + `}}`))
}

func (s *cfgPingServer) requests() []*http.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*http.Request(nil), s.seen...)
}

// cfgAddress is a dummy address for cloud whose API host is prefix.
func cfgAddress(secret, cloud, prefix string) string {
	return "cloudinary://" + cfgE2EKey + ":" + secret + "@" + cloud + "?upload_prefix=" + url.QueryEscape(prefix)
}

// noBus is a session bus address that makes the keychain unavailable on Linux without anything
// being dialled: keychain.Available accepts only unix: addresses, and the build leaves the TCP
// transports out (godbus_no_tcp). No test here may reach a real keychain.
const noBus = "DBUS_SESSION_BUS_ADDRESS=tcp:host=127.0.0.1,port=1"

// cfgE2EEnv is a clean environment with HOME and CLOUDINARY_HOME at home, no CLOUDINARY_URL,
// and noBus. The saves of the config file tests pass --store file: they are about the old file,
// and on macOS and Windows the default store is the real keychain.
func cfgE2EEnv(home string) []string {
	env := []string{"HOME=" + home, "USERPROFILE=" + home, "CLOUDINARY_HOME=" + home, noBus}
	if runtime.GOOS == "windows" {
		env = append(env, "SYSTEMROOT=C:\\Windows")
	}
	return env
}

// cfgNoSecret fails if a secret, an address, the user information of one, or a basic-auth value
// made from one, is on either stream.
func cfgNoSecret(t *testing.T, where string, r e2eRun, addresses ...string) {
	t.Helper()
	values := []string{cfgE2ESecret, cfgE2EBadSecret}
	for _, s := range []string{cfgE2ESecret, cfgE2EBadSecret} {
		values = append(values, cfgE2EKey+":"+s, base64.StdEncoding.EncodeToString([]byte(cfgE2EKey+":"+s)))
	}
	values = append(values, addresses...)
	for _, v := range values {
		if strings.Contains(r.stdout, v) || strings.Contains(r.stderr, v) {
			t.Errorf("%s: %q reached a stream: stdout %q, stderr %q", where, v, r.stdout, r.stderr)
		}
	}
}

// cfgState describes the config files and the directory: each name, then for config.json and
// config.json.lock their bytes, mode and modification time.
func cfgState(t *testing.T, home string) string {
	t.Helper()
	des, err := os.ReadDir(home)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, d := range des {
		b.WriteString(d.Name() + "\n")
	}
	for _, name := range []string{"config.json", "config.json.lock"} {
		p := filepath.Join(home, name)
		st, err := os.Stat(p)
		if err != nil {
			fmt.Fprintf(&b, "%s: %v\n", name, err)
			continue
		}
		data, _ := os.ReadFile(p)
		fmt.Fprintf(&b, "%s %v %d %q\n", name, st.Mode(), st.ModTime().UnixNano(), data)
	}
	return b.String()
}

// TestE2EConfig saves, lists, shows, replaces and removes through the real binary, with exit
// codes and summary lines; reads leave both files unchanged; a rejected save writes
// nothing; and the address on the command line never reaches a stream, also when the run ends
// on a flag error.
func TestE2EConfig(t *testing.T) {
	if testing.Short() {
		t.Skip("built-binary test runs `go build`; skipped under -short")
	}
	ctx, cancel := context.WithTimeout(context.Background(), e2eTimeout)
	defer cancel()
	bin := buildCLD(ctx, t)
	srv := &cfgPingServer{}
	ts := httptest.NewServer(srv)
	defer ts.Close()
	good := cfgAddress(cfgE2ESecret, "democloud", ts.URL)
	good2 := cfgAddress(cfgE2ESecret, "othercloud", ts.URL)
	bad := cfgAddress(cfgE2EBadSecret, "democloud", ts.URL)
	home := t.TempDir()
	env := cfgE2EEnv(home)
	run := func(args ...string) e2eRun {
		t.Helper()
		r := runCLD(ctx, t, bin, env, args...)
		cfgNoSecret(t, fmt.Sprintf("%q", args), r, good, good2, bad)
		return r
	}
	ok := func(where string, r e2eRun, stdout string) {
		t.Helper()
		if r.code != 0 || !strings.HasPrefix(r.stdout, stdout) || !strings.HasPrefix(lastLine(r.stderr), `{"ok":true`) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want stdout starting %q", where, r.code, r.stdout, r.stderr, stdout)
		}
	}
	failed := func(where string, r e2eRun, code string, exit int) {
		t.Helper()
		if r.code != exit || r.stdout != "" || !strings.Contains(lastLine(r.stderr), `"code":"`+code+`"`) || !strings.Contains(lastLine(r.stderr), `"fix":"`) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want %s (%d)", where, r.code, r.stdout, r.stderr, code, exit)
		}
	}

	ok("empty list", run("config", "-ls", "--json"), "[]\n")
	if _, err := os.Stat(filepath.Join(home, "config.json")); !os.IsNotExist(err) {
		t.Fatalf("a read created config.json: %v", err)
	}

	// Save: one check with the new address's key pair, at its own host; the file 0600.
	ok("save", run("config", "-n", "prod", good, "--store", "file", "--json"), `{"name":"prod","cloud_name":"democloud","action":"saved","default":"made","store":"file"}`+"\n")
	if reqs := srv.requests(); len(reqs) != 1 || reqs[0].URL.Path != "/v1_1/democloud/ping" {
		t.Fatalf("requests %v", reqs)
	}
	privatetest.File(t, filepath.Join(home, "config.json"))
	ok("save --no-check", run("config", "-n", "other", good2, "--no-check", "--store", "file", "--json"), `{"name":"other","cloud_name":"othercloud","action":"saved","default":"no","store":"file"}`+"\n")
	if n := len(srv.requests()); n != 1 {
		t.Errorf("--no-check sent a request: %d in all", n)
	}
	data, _ := os.ReadFile(filepath.Join(home, "config.json"))
	if want := "{\n  \"prod\": \"" + good + "\",\n  \"__default__\": \"prod\",\n  \"other\": \"" + good2 + "\"\n}"; string(data) != want {
		t.Errorf("file %q\nwant %q", data, want)
	}

	// Reads: list, show, show one; the files are byte- and time-identical, nothing is created.
	before := cfgState(t, home)
	ok("list", run("config", "-ls", "--json"), `[{"name":"prod","cloud_name":"democloud","type":"api_key","source":"saved","store":"file","default":true,"active":true},`+
		`{"name":"other","cloud_name":"othercloud","type":"api_key","source":"saved","store":"file","default":false,"active":false}]`)
	ok("show", run("config", "--json"), `{"name":"prod","type":"api_key","cloud_name":"democloud","api_key":"`+cfgE2EKey+`","api_secret":"****","source":"saved","store":"file","default":true,"active":true`)
	ok("show one", run("config", "-s", "other", "--json"), `{"name":"other","type":"api_key","cloud_name":"othercloud"`)
	r := run("config", "-ls")
	if r.code != 0 || !strings.Contains(r.stdout, "prod") || !strings.Contains(r.stderr, "2 saved configurations; the default is prod; in use: prod.") {
		t.Errorf("table: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	if after := cfgState(t, home); after != before {
		t.Errorf("reads changed the config files:\n%s\nwas\n%s", after, before)
	}

	// A rejected save writes nothing; replacing off a terminal needs --yes.
	failed("rejected", run("config", "-n", "bad", bad, "--store", "file", "--json"), "AUTH_INVALID", 3)
	failed("replace without --yes", run("config", "-n", "prod", good2, "--no-check", "--store", "file", "--no-input", "--json"), "USAGE", 2)
	failed("remove unknown", run("config", "-rm", "nope", "--json"), "NOT_FOUND", 4)
	// The address on the command line, on runs that end on a flag error before the command runs.
	for _, args := range [][]string{
		{"config", "-n", "x", bad, "--bogus"},
		{"config", "-url", bad, "--lock-timeout", "abc"},
		{"config", "-n", "x", bad, "--fields", "nope"},
		{"config", bad},
		{"config", "-n", bad},
		{"config", "-c", bad},
	} {
		for _, mode := range [][]string{nil, {"--json"}} {
			r := run(append(slices.Clone(args), mode...)...)
			if r.code != 2 {
				t.Errorf("%q: exit %d, stderr %q", args, r.code, r.stderr)
			}
		}
	}
	if after := cfgState(t, home); after != before {
		t.Errorf("a refused command changed the config files:\n%s\nwas\n%s", after, before)
	}

	// Remove with --yes: the default moves to the one left.
	ok("remove", run("config", "-rm", "prod", "--yes", "--json"), `{"name":"prod","action":"removed","default":"moved to other"}`+"\n")
	ok("list after remove", run("config", "-ls", "-j"), `[{"name":"other","cloud_name":"othercloud","type":"api_key","source":"saved","store":"file","default":true,"active":true}]`)
	ok("clear the default", run("config", "-ud", "--json"), `{"name":"other","action":"default cleared"}`+"\n")
	ok("set the default", run("config", "-d", "other", "--json"), `{"name":"other","action":"default set"}`+"\n")
}

// TestE2EConfigConcurrentSaves starts 20 processes, each saving a different name at once, and
// checks that all 20 are in the file afterwards, which parses and has mode 0600.
func TestE2EConfigConcurrentSaves(t *testing.T) {
	if testing.Short() {
		t.Skip("built-binary test runs `go build`; skipped under -short")
	}
	ctx, cancel := context.WithTimeout(context.Background(), e2eTimeout)
	defer cancel()
	bin := buildCLD(ctx, t)
	home := t.TempDir()
	env := cfgE2EEnv(home)
	const n = 20
	cmds := make([]*exec.Cmd, n)
	outs := make([]*bytes.Buffer, n)
	address := cfgAddress(cfgE2ESecret, "democloud", "http://127.0.0.1:9")
	for i := range n {
		cmds[i] = exec.CommandContext(ctx, bin, "config", "-n", fmt.Sprintf("name%d", i), address, "--no-check", "--store", "file", "--json")
		cmds[i].Env = env
		outs[i] = &bytes.Buffer{}
		cmds[i].Stdout, cmds[i].Stderr = outs[i], outs[i]
	}
	// Start them all before waiting for any: each is its own process, so they really race.
	for i, c := range cmds {
		if err := c.Start(); err != nil {
			t.Fatalf("start %d: %v", i, err)
		}
	}
	for i, c := range cmds {
		if err := c.Wait(); err != nil {
			t.Errorf("process %d: %v\n%s", i, err, outs[i])
		}
		cfgNoSecret(t, fmt.Sprintf("process %d", i), e2eRun{stdout: outs[i].String()}, address)
	}
	p := filepath.Join(home, "config.json")
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]string
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("the file does not parse: %v\n%s", err, data)
	}
	for i := range n {
		if doc[fmt.Sprintf("name%d", i)] != address {
			t.Errorf("name%d is missing or wrong", i)
		}
	}
	privatetest.File(t, p)
	des, _ := os.ReadDir(home)
	for _, d := range des {
		if d.Name() != "config.json" && d.Name() != "config.json.lock" {
			t.Errorf("left behind: %s", d.Name())
		}
	}
}

// TestE2EConfigOldCLI: the old CLI's own code lists what the binary wrote, keeps its bytes when
// it adds an entry, and the binary lists what the old CLI added. It needs
// CLD_TEST_PYTHON (a Python that can import the old CLI's dependencies) and CLD_TEST_OLDCLI (the
// old CLI's source checkout).
func TestE2EConfigOldCLI(t *testing.T) {
	if testing.Short() {
		t.Skip("built-binary test runs `go build`; skipped under -short")
	}
	py, src := os.Getenv("CLD_TEST_PYTHON"), os.Getenv("CLD_TEST_OLDCLI")
	if py == "" || src == "" {
		t.Skip("no old CLI for the interoperability test: set CLD_TEST_PYTHON and CLD_TEST_OLDCLI")
	}
	script, err := filepath.Abs(filepath.Join("..", "..", "internal", "core", "config", "testdata", "oldcli_config.py"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), e2eTimeout)
	defer cancel()
	bin := buildCLD(ctx, t)
	home := t.TempDir()
	env := cfgE2EEnv(home)
	oldCLI := func(args ...string) string {
		t.Helper()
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
		Listed  []string `json:"listed"`
	}
	a := cfgAddress(cfgE2ESecret, "democloud", "http://127.0.0.1:9")
	b := cfgAddress(cfgE2ESecret, "othercloud", "http://127.0.0.1:9")
	for _, args := range [][]string{
		{"config", "-n", "prod", a, "--no-check", "--store", "file"},
		{"config", "-n", "staging é", b, "--no-check", "--store", "file"},
		{"config", "-n", "prod", b, "--no-check", "--yes", "--store", "file"},
		{"config", "-d", "staging é"},
	} {
		if r := runCLD(ctx, t, bin, env, args...); r.code != 0 {
			t.Fatalf("%q: exit %d, stderr %q", args, r.code, r.stderr)
		}
	}
	var l listing
	if err := json.Unmarshal([]byte(oldCLI("list")), &l); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(l.Names, []string{"prod", "staging é"}) || !slices.Equal(l.Listed, l.Names) || l.Default == nil || *l.Default != "staging é" {
		t.Errorf("the old CLI read %+v", l)
	}
	before, _ := os.ReadFile(filepath.Join(home, "config.json"))
	if got := oldCLI("save", "third", a); got != "no" {
		t.Errorf("old CLI save = %q", got)
	}
	after, _ := os.ReadFile(filepath.Join(home, "config.json"))
	if want := strings.TrimSuffix(string(before), "\n}") + ",\n  \"third\": \"" + a + "\"\n}"; string(after) != want {
		t.Errorf("the old CLI's write changed what cld wrote:\n%q\nwant\n%q", after, want)
	}
	r := runCLD(ctx, t, bin, env, "config", "-ls", "-q")
	if r.code != 0 || r.stdout != "prod\nstaging é\nthird\n" {
		t.Errorf("cld lists %q (exit %d, stderr %q)", r.stdout, r.code, r.stderr)
	}
	t.Logf("the old CLI read %v, default %q; cld then listed %q", l.Names, *l.Default, r.stdout)
}
