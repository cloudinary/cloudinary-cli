package configcmd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private/privatetest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// Dummy credentials; none is real. Every secret below is searched for in every result and error.
const (
	keyA    = "123456789012345"
	secretA = "abcdefghijklmnopqrstuvwxyz1"
	urlA    = "cloudinary://" + keyA + ":" + secretA + "@demo"

	keyB    = "987654321098765"
	secretB = "zyxwvutsrqponmlkjihgfedcba2"
	urlB    = "cloudinary://" + keyB + ":" + secretB + "@other"

	keyC      = "111122223333444"
	secretC   = "optcloudSECRETvalue3"
	proxyPass = "proxyPASSWORD99"
	optSecret = "optionSECRETvalue77"
	urlOpts   = "cloudinary://" + keyC + ":" + secretC + "@optcloud?upload_prefix=https://api-eu.cloudinary.com" +
		"&api_proxy=http://puser:" + proxyPass + "@proxy.example.test:8080&my_token=" + optSecret + "&cname=img.example.test"

	oauthTok   = "oauthTOKENvalue-1234567890"
	refreshTok = "refreshTOKENvalue-0987654321"
	urlOAuth   = "cloudinary://@browser?oauth_token=" + oauthTok + "&refresh_token=" + refreshTok

	// The secret of an address given on the command line (-c) and of one saved by a test.
	secretCLI = "commandLINEsecret-555"
	urlCLI    = "cloudinary://555566667777888:" + secretCLI + "@clicloud"
	secretNew = "newADDRESSsecret-666"
	urlNew    = "cloudinary://999988887777666:" + secretNew + "@newcloud"
	secretEnv = "environmentSECRET-777"
	urlEnv    = "cloudinary://444455556666777:" + secretEnv + "@envcloud"
)

var allSecrets = []string{secretA, secretB, secretC, proxyPass, optSecret, oauthTok, refreshTok, secretCLI, secretNew, secretEnv,
	"puser:" + proxyPass, urlA, urlB, urlOpts, urlOAuth, urlCLI, urlNew, urlEnv}

// fakeAPI answers every request with status and body, and records the requests.
type fakeAPI struct {
	status int
	body   string
	err    error
	onDo   func()
	reqs   []*http.Request
}

func (f *fakeAPI) Do(req *http.Request) (*http.Response, error) {
	f.reqs = append(f.reqs, req)
	if f.onDo != nil {
		f.onDo()
	}
	if f.err != nil {
		return nil, f.err
	}
	return &http.Response{StatusCode: f.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(f.body))}, nil
}

// env is one test's run: a context with a temp home, a fake API, and the config directory.
type env struct {
	t      *testing.T
	rc     *runctx.Context
	api    *fakeAPI
	stdout *bytes.Buffer
	stderr *bytes.Buffer
	dir    string // the config directory, not created
	path   string // config.json
}

func newEnv(t *testing.T, vars map[string]string) *env {
	t.Helper()
	rc, stdout, stderr := runctx.NewTest("", vars)
	rc.HomeDir = t.TempDir()
	api := &fakeAPI{status: 200, body: `{"status":"ok"}`}
	rc.HTTP = api
	rc.Sleep = func(context.Context, time.Duration) error { return nil }
	dir := filepath.Join(rc.HomeDir, ".cloudinary-cli")
	return &env{t: t, rc: rc, api: api, stdout: stdout, stderr: stderr, dir: dir, path: filepath.Join(dir, "config.json")}
}

// write writes config.json (mode 0600) and an empty lock file beside it, both at an old time.
func (e *env) write(content string) {
	e.t.Helper()
	if err := os.MkdirAll(e.dir, 0o700); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(e.path, []byte(content), 0o600); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(e.path+".lock", nil, 0o644); err != nil {
		e.t.Fatal(err)
	}
	old := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, p := range []string{e.path, e.path + ".lock"} {
		if err := os.Chtimes(p, old, old); err != nil {
			e.t.Fatal(err)
		}
	}
}

func (e *env) read() string {
	e.t.Helper()
	b, err := os.ReadFile(e.path)
	if err != nil {
		e.t.Fatal(err)
	}
	return string(b)
}

// snapshot describes the home directory tree: every path, its mode, size, time and content hash.
func (e *env) snapshot() string {
	e.t.Helper()
	var b strings.Builder
	err := filepath.Walk(e.rc.HomeDir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(e.rc.HomeDir, p)
		fmt.Fprintf(&b, "%s %v %d %d", rel, info.Mode(), info.Size(), info.ModTime().UnixNano())
		if !info.IsDir() {
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			fmt.Fprintf(&b, " %x", sha256.Sum256(data))
		}
		b.WriteString("\n")
		return nil
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return b.String()
}

// run runs o and checks that nothing reached a stream, and that no secret is in the result or
// the error.
func (e *env) run(o *Options, args ...string) (output.Result, error) {
	e.t.Helper()
	e.rc.ResetLazy() // as the runner does: each run resolves afresh and has its own keychain deadline
	res, err := o.Run(e.rc, args)
	if !e.rc.StdinIsTerminal && (e.stdout.Len() != 0 || e.stderr.Len() != 0) {
		e.t.Errorf("Run wrote to a stream: %q %q", e.stdout.String(), e.stderr.String())
	}
	assertNoSecret(e.t, res, err)
	return res, err
}

// texts returns every string of a result and an error.
func texts(res output.Result, err error) []string {
	var out []string
	add := func(r output.Record) {
		for _, f := range r.Fields {
			out = append(out, f.Name, fmt.Sprint(f.Value))
		}
	}
	for _, r := range res.Records {
		add(r)
	}
	add(res.Object)
	out = append(out, res.Outcome)
	out = append(out, res.Warnings...)
	out = append(out, res.Tips...)
	for _, a := range res.NextActions {
		out = append(out, a.Command, a.Description)
	}
	if err != nil {
		out = append(out, err.Error())
		var e *clierr.Error
		if errors.As(err, &e) {
			out = append(out, e.Message, e.Fix, e.APIMessage)
		}
	}
	return out
}

func assertNoSecret(t *testing.T, res output.Result, err error) {
	t.Helper()
	all := strings.Join(texts(res, err), "\n")
	for _, s := range allSecrets {
		if strings.Contains(all, s) {
			t.Errorf("a secret reached the result or error: %q in\n%s", s, all)
		}
	}
	basic := base64.StdEncoding.EncodeToString([]byte(keyA + ":" + secretA))
	if strings.Contains(all, basic) {
		t.Errorf("a basic-auth value reached the result")
	}
}

// assertCode checks err is a *clierr.Error with code and a fix naming each of fixHas.
func assertCode(t *testing.T, err error, code clierr.Code, fixHas ...string) {
	t.Helper()
	_ = checkCode(t, err, code, fixHas...)
}

// checkCode is assertCode, returning the error.
func checkCode(t *testing.T, err error, code clierr.Code, fixHas ...string) *clierr.Error {
	t.Helper()
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != code {
		t.Fatalf("error %v, want %s", err, code)
	}
	if e.Fix == "" {
		t.Errorf("%s error %q has no fix", code, e.Message)
	}
	for _, s := range fixHas {
		if !strings.Contains(e.Fix, s) {
			t.Errorf("fix %q does not name %q", e.Fix, s)
		}
	}
	return e
}

func get(t *testing.T, r output.Record, name string) any {
	t.Helper()
	v, ok := r.Get(name)
	if !ok {
		t.Fatalf("record has no %s: %v", name, r.Names())
	}
	return v
}

// newOpts returns Options with the flag defaults, as BindFlags sets them.
func newOpts() *Options {
	o := &Options{}
	BindFlags(pflag.NewFlagSet("config", pflag.ContinueOnError), o)
	return o
}

// parse parses command-line flags into new Options.
func parse(t *testing.T, args ...string) (*Options, []string) {
	t.Helper()
	o := &Options{}
	fs := pflag.NewFlagSet("config", pflag.ContinueOnError)
	BindFlags(fs, o)
	if err := fs.Parse(args); err != nil {
		t.Fatalf("parse %q: %v", args, err)
	}
	return o, fs.Args()
}

func saveOpts(name, address string) *Options {
	o := newOpts()
	o.New, o.NewSet = name+PairSeparator+address, true
	return o
}

// fixture is a file with two API-key entries, a browser sign-in, an entry with options, a value
// that is not text, a text value that is not an address, and a default.
const fixture = `{
  "prod": "` + urlA + `",
  "staging": "` + urlB + `",
  "browser": "` + urlOAuth + `",
  "opts": "` + urlOpts + `",
  "weird": 42,
  "junk": "not an address",
  "__default__": "prod"
}`

func TestFlags(t *testing.T) {
	o, args := parse(t, "--new", "a"+PairSeparator+urlA, "--set-default", "--no-check", "--lock-timeout", "0")
	if !o.NewSet || !o.SetDefault || !o.NoCheck || o.LockTimeout != 0 || len(args) != 0 {
		t.Errorf("parsed %+v %q", o, args)
	}
	o, _ = parse(t)
	if o.LockTimeout != DefaultLockTimeoutSeconds {
		t.Errorf("default lock timeout %d", o.LockTimeout)
	}
	o, _ = parse(t, "-s", "", "--from_url", "x", "-r")
	if !o.ShowSet || !o.FromURLSet || o.FromURL != "x" || !o.Refresh {
		t.Errorf("parsed %+v", o)
	}
	o, args = parse(t, "-r", "name")
	if !o.Refresh || !slices.Equal(args, []string{"name"}) {
		t.Errorf("-r name: %+v %q", o, args)
	}
	if got := OldShortFlags(); got["-ls"] != "--ls" || got["-j"] != "--json" || got["-url"] != "--from-url" ||
		got["-rm"] != "--rm" || got["-ud"] != "--unset-default" || got["-ra"] != "--refresh-all" {
		t.Errorf("OldShortFlags %v", got)
	}
	if got := OldTwoValueFlags(); got["-n"] != "--new" || got["--new"] != "--new" {
		t.Errorf("OldTwoValueFlags %v", got)
	}
	fs := pflag.NewFlagSet("config", pflag.ContinueOnError)
	BindFlags(fs, &Options{})
	if fs.Lookup("json") != nil {
		t.Error("a local --json is declared")
	}
	for _, short := range []string{"n", "s", "d", "r", "f"} {
		if fs.ShorthandLookup(short) == nil {
			t.Errorf("-%s is not declared", short)
		}
	}
	for _, e := range Examples() {
		if !strings.HasPrefix(e, "cld config") {
			t.Errorf("example %q", e)
		}
	}
}

func TestResultFields(t *testing.T) {
	cases := []struct {
		o       *Options
		want    []string
		lenient bool
	}{
		{&Options{}, detailFields(), true},
		{&Options{ShowSet: true}, detailFields(), true},
		{&Options{List: true}, []string{"name", "cloud_name", "type", "source", "store", "default", "active"}, false},
		{&Options{NewSet: true}, []string{"name", "cloud_name", "action", "default", "store"}, false},
		{&Options{FromURLSet: true}, []string{"name", "cloud_name", "action", "default", "store"}, false},
		{&Options{RemoveSet: true}, []string{"name", "action", "default"}, false},
		{&Options{DefaultSet: true}, []string{"name", "action"}, false},
		{&Options{UnsetDefault: true}, []string{"name", "action"}, false},
	}
	for _, c := range cases {
		if got := c.o.ResultFields(); !slices.Equal(got, c.want) || c.o.LenientFields() != c.lenient {
			t.Errorf("%+v: %q lenient %v", c.o, got, c.o.LenientFields())
		}
		for _, f := range c.want {
			if !slices.Contains(Fields(), f) {
				t.Errorf("%s is not in Fields()", f)
			}
		}
	}
}

// --- Reading ---

func TestListRows(t *testing.T) {
	e := newEnv(t, map[string]string{"CLOUDINARY_URL": urlEnv})
	e.rc.CredentialsURL = urlCLI
	e.write(fixture)
	before := e.snapshot()
	res, err := e.run(newOpts().with(func(o *Options) { o.List = true }))
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != output.KindList {
		t.Fatalf("kind %v", res.Kind)
	}
	type row struct {
		name, cloud, typ, source string
		def, active              bool
	}
	want := []row{
		{"(command-line)", "clicloud", "api_key", "command-line", false, true},
		{"(environment)", "envcloud", "api_key", "environment", false, false},
		{"prod", "demo", "api_key", "saved", true, false},
		{"staging", "other", "api_key", "saved", false, false},
		{"browser", "browser", "oauth", "saved", false, false},
		{"opts", "optcloud", "api_key", "saved", false, false},
		{"weird", "", "unusable", "saved", false, false},
		{"junk", "", "unusable", "saved", false, false},
	}
	if len(res.Records) != len(want) {
		t.Fatalf("%d rows, want %d", len(res.Records), len(want))
	}
	for i, r := range res.Records {
		if !slices.Equal(r.Names(), listFields()) || r.IDField != "name" {
			t.Errorf("row %d fields %q", i, r.Names())
		}
		got := row{get(t, r, "name").(string), get(t, r, "cloud_name").(string), get(t, r, "type").(string),
			get(t, r, "source").(string), get(t, r, "default").(bool), get(t, r, "active").(bool)}
		if got != want[i] {
			t.Errorf("row %d = %+v, want %+v", i, got, want[i])
		}
	}
	if res.Outcome != "6 saved configurations; the default is prod; in use: the -c address." {
		t.Errorf("outcome %q", res.Outcome)
	}
	if after := e.snapshot(); after != before {
		t.Errorf("listing changed the directory:\n%s\n%s", before, after)
	}
	if len(e.api.reqs) != 0 {
		t.Errorf("%d requests", len(e.api.reqs))
	}
}

// with applies fn to o and returns it.
func (o *Options) with(fn func(*Options)) *Options { fn(o); return o }

func TestListActive(t *testing.T) {
	cases := []struct {
		name    string
		vars    map[string]string
		profile string
		file    string
		active  string
	}{
		{"default wins over the environment", map[string]string{"CLOUDINARY_URL": urlEnv}, "", fixture, "prod"},
		{"--profile", map[string]string{"CLOUDINARY_URL": urlEnv}, "staging", fixture, "staging"},
		{"--profile naming a browser sign-in", nil, "browser", fixture, "browser"},
		{"--profile unknown", nil, "nope", fixture, ""},
		{"environment with no default", map[string]string{"CLOUDINARY_CLOUD_NAME": "split", "CLOUDINARY_API_KEY": keyA, "CLOUDINARY_API_SECRET": secretA},
			"", `{"a": "` + urlA + `"}`, "(environment)"},
		{"dangling default", map[string]string{"CLOUDINARY_URL": urlEnv}, "", `{"a": "` + urlA + `", "__default__": "gone"}`, "(environment)"},
		{"nothing", nil, "", `{"a": "` + urlA + `"}`, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, c.vars)
			e.rc.Options.Profile = c.profile
			e.write(c.file)
			res, err := e.run(newOpts().with(func(o *Options) { o.List = true }))
			if err != nil {
				t.Fatal(err)
			}
			var active []string
			for _, r := range res.Records {
				if get(t, r, "active").(bool) {
					active = append(active, r.ID())
				}
			}
			if c.active == "" && len(active) != 0 || c.active != "" && !slices.Equal(active, []string{c.active}) {
				t.Errorf("active %q, want %q", active, c.active)
			}
			if c.name == "environment with no default" {
				if cloud := get(t, res.Records[0], "cloud_name"); cloud != "split" {
					t.Errorf("environment row cloud %v", cloud)
				}
			}
			if c.name == "dangling default" {
				for _, r := range res.Records {
					if get(t, r, "default").(bool) {
						t.Errorf("a dangling default is shown as %s", r.ID())
					}
				}
			}
		})
	}
}

func TestListEmpty(t *testing.T) {
	for _, content := range []string{"", "{}", "missing", "no directory"} {
		t.Run(content, func(t *testing.T) {
			e := newEnv(t, nil)
			switch content {
			case "no directory":
			case "missing":
				if err := os.MkdirAll(e.dir, 0o700); err != nil {
					t.Fatal(err)
				}
			default:
				e.write(content)
			}
			before := e.snapshot()
			res, err := e.run(newOpts().with(func(o *Options) { o.List = true }))
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Records) != 0 || res.Outcome != "No saved configurations." ||
				!slices.Equal(res.Tips, []string{"Save one with cld config -n <name> <address>."}) {
				t.Errorf("result %+v", res)
			}
			if after := e.snapshot(); after != before {
				t.Errorf("changed:\n%s\n%s", before, after)
			}
		})
	}
}

func TestShowSaved(t *testing.T) {
	e := newEnv(t, nil)
	e.write(fixture)
	before := e.snapshot()
	res, err := e.run(newOpts().with(func(o *Options) { o.Show, o.ShowSet = "opts", true }))
	if err != nil {
		t.Fatal(err)
	}
	r := res.Object
	wantNames := append(detailFields(), "api_proxy", "cname", "my_token", "upload_prefix")
	if !slices.Equal(r.Names(), wantNames) || r.ID() != "opts" {
		t.Fatalf("fields %q", r.Names())
	}
	want := map[string]any{
		"type": "api_key", "cloud_name": "optcloud", "api_key": keyC, "api_secret": "****", "source": "saved",
		"default": false, "active": false, "api_proxy": "http://proxy.example.test:8080", "cname": "img.example.test",
		"my_token": "****", "upload_prefix": "https://api-eu.cloudinary.com",
	}
	for k, v := range want {
		if got := get(t, r, k); got != v {
			t.Errorf("%s = %v, want %v", k, got, v)
		}
	}
	if res.Outcome != "The saved configuration opts holds the cloud optcloud; it is not in use." {
		t.Errorf("outcome %q", res.Outcome)
	}

	res, err = e.run(newOpts().with(func(o *Options) { o.Show, o.ShowSet = "prod", true }))
	if err != nil {
		t.Fatal(err)
	}
	if get(t, res.Object, "default") != true || get(t, res.Object, "active") != true {
		t.Errorf("prod %v", res.Object)
	}

	res, err = e.run(newOpts().with(func(o *Options) { o.Show, o.ShowSet = "browser", true }))
	if err != nil {
		t.Fatal(err)
	}
	if get(t, res.Object, "type") != "oauth" || get(t, res.Object, "oauth_token") != "****" ||
		get(t, res.Object, "refresh_token") != "****" || get(t, res.Object, "cloud_name") != "browser" {
		t.Errorf("browser %v", res.Object)
	}

	for _, name := range []string{"weird", "junk"} {
		res, err = e.run(newOpts().with(func(o *Options) { o.Show, o.ShowSet = name, true }))
		if err != nil {
			t.Fatal(err)
		}
		if get(t, res.Object, "type") != "unusable" || get(t, res.Object, "cloud_name") != "" || len(res.Warnings) != 1 {
			t.Errorf("%s: %v %q", name, res.Object, res.Warnings)
		}
		if strings.Contains(strings.Join(texts(res, nil), " "), "not an address") {
			t.Errorf("%s: the raw value was shown", name)
		}
	}

	_, err = e.run(newOpts().with(func(o *Options) { o.Show, o.ShowSet = "prd", true }))
	ce := checkCode(t, err, clierr.NotFound, "prod", "cld config -ls")
	if ce.Message != "No saved configuration named prd." {
		t.Errorf("message %q", ce.Message)
	}
	_, err = e.run(newOpts().with(func(o *Options) { o.Show, o.ShowSet = "__default__", true }))
	assertCode(t, err, clierr.NotFound, "cld config -ls")
	if after := e.snapshot(); after != before {
		t.Errorf("changed:\n%s\n%s", before, after)
	}
}

func TestShowActive(t *testing.T) {
	t.Run("saved default", func(t *testing.T) {
		e := newEnv(t, map[string]string{"CLOUDINARY_URL": urlEnv})
		e.write(fixture)
		before := e.snapshot()
		res, err := e.run(newOpts())
		if err != nil {
			t.Fatal(err)
		}
		if res.Object.ID() != "prod" || get(t, res.Object, "source") != "saved" || get(t, res.Object, "default") != true ||
			get(t, res.Object, "active") != true || get(t, res.Object, "api_secret") != "****" || get(t, res.Object, "cloud_name") != "demo" {
			t.Errorf("%v", res.Object)
		}
		if res.Outcome != "Using the saved configuration prod, for the cloud demo." {
			t.Errorf("outcome %q", res.Outcome)
		}
		if after := e.snapshot(); after != before {
			t.Errorf("changed:\n%s\n%s", before, after)
		}
	})
	t.Run("--profile, options", func(t *testing.T) {
		e := newEnv(t, nil)
		e.write(fixture)
		e.rc.Options.Profile = "opts"
		res, err := e.run(newOpts())
		if err != nil {
			t.Fatal(err)
		}
		if res.Object.ID() != "opts" || get(t, res.Object, "default") != false || get(t, res.Object, "my_token") != "****" ||
			get(t, res.Object, "api_proxy") != "http://proxy.example.test:8080" {
			t.Errorf("%v", res.Object)
		}
	})
	t.Run("environment", func(t *testing.T) {
		e := newEnv(t, map[string]string{"CLOUDINARY_URL": urlEnv + "/cdn.example.test"})
		res, err := e.run(newOpts())
		if err != nil {
			t.Fatal(err)
		}
		if res.Object.ID() != "(environment)" || get(t, res.Object, "source") != "environment" ||
			get(t, res.Object, "secure_distribution") != "cdn.example.test" || get(t, res.Object, "private_cdn") != "true" {
			t.Errorf("%v", res.Object)
		}
		if _, err := os.Stat(e.dir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the config directory was created: %v", err)
		}
	})
	t.Run("command line", func(t *testing.T) {
		e := newEnv(t, map[string]string{"CLOUDINARY_URL": urlEnv})
		e.rc.CredentialsURL = urlCLI
		res, err := e.run(newOpts())
		if err != nil {
			t.Fatal(err)
		}
		if res.Object.ID() != "(command-line)" || get(t, res.Object, "source") != "command-line" || get(t, res.Object, "cloud_name") != "clicloud" {
			t.Errorf("%v", res.Object)
		}
	})
	t.Run("none", func(t *testing.T) {
		e := newEnv(t, nil)
		_, err := e.run(newOpts())
		assertCode(t, err, clierr.AuthMissing)
	})
	t.Run("malformed file", func(t *testing.T) {
		e := newEnv(t, nil)
		e.write(`{"a": `)
		before := e.snapshot()
		for _, o := range []*Options{newOpts(), newOpts().with(func(o *Options) { o.List = true }),
			newOpts().with(func(o *Options) { o.Show, o.ShowSet = "a", true })} {
			_, err := e.run(o)
			assertCode(t, err, clierr.IO, e.path)
		}
		if after := e.snapshot(); after != before {
			t.Errorf("changed:\n%s\n%s", before, after)
		}
	})
}

// --- Saving ---

func TestSaveNew(t *testing.T) {
	e := newEnv(t, nil)
	res, err := e.run(saveOpts("prod", urlNew))
	if err != nil {
		t.Fatal(err)
	}
	r := res.Object
	if !slices.Equal(r.Names(), []string{"name", "cloud_name", "action", "default", "store"}) || r.ID() != "prod" || get(t, r, "store") != "file" ||
		get(t, r, "cloud_name") != "newcloud" || get(t, r, "action") != "saved" || get(t, r, "default") != "made" {
		t.Errorf("%v", r)
	}
	if res.Outcome != "Saved newcloud as prod; it is now the default." {
		t.Errorf("outcome %q", res.Outcome)
	}
	if len(e.api.reqs) != 1 || e.api.reqs[0].URL.Path != "/v1_1/newcloud/ping" || e.api.reqs[0].URL.Host != "api.cloudinary.com" {
		t.Fatalf("requests %v", e.api.reqs)
	}
	if user, pass, ok := e.api.reqs[0].BasicAuth(); !ok || user != "999988887777666" || pass != secretNew {
		t.Errorf("the ping did not use the new address's key pair")
	}
	want := "{\n  \"prod\": \"" + urlNew + "\",\n  \"__default__\": \"prod\"\n}"
	if got := e.read(); got != want {
		t.Errorf("file:\n%s\nwant:\n%s", got, want)
	}
	privatetest.File(t, e.path)
	privatetest.Dir(t, e.dir)

	// A second one is not the default.
	res, err = e.run(saveOpts("staging", urlB))
	if err != nil {
		t.Fatal(err)
	}
	if get(t, res.Object, "default") != "no" || res.Outcome != "Saved other as staging." || len(res.Tips) != 1 {
		t.Errorf("%v %q %q", res.Object, res.Outcome, res.Tips)
	}
}

func TestSaveUsesTheAddressHost(t *testing.T) {
	e := newEnv(t, map[string]string{"CLOUDINARY_URL": urlEnv})
	if _, err := e.run(saveOpts("eu", urlNew+"?upload_prefix=https://api-eu.cloudinary.com")); err != nil {
		t.Fatal(err)
	}
	if len(e.api.reqs) != 1 || e.api.reqs[0].URL.Host != "api-eu.cloudinary.com" || e.api.reqs[0].URL.Path != "/v1_1/newcloud/ping" {
		t.Errorf("requests %v", e.api.reqs)
	}
}

func TestSaveAutoDefault(t *testing.T) {
	cases := []struct {
		name   string
		vars   map[string]string
		file   string
		setDef bool
		want   string
	}{
		{"first, nothing in the environment", nil, "", false, "made"},
		{"first, CLOUDINARY_URL set", map[string]string{"CLOUDINARY_URL": urlEnv}, "", false, "no"},
		{"first, split environment", map[string]string{"CLOUDINARY_CLOUD_NAME": "c", "CLOUDINARY_API_KEY": "k", "CLOUDINARY_API_SECRET": "s"}, "", false, "no"},
		{"first, cloud name alone", map[string]string{"CLOUDINARY_CLOUD_NAME": "c"}, "", false, "made"},
		{"--set-default with the environment", map[string]string{"CLOUDINARY_URL": urlEnv}, "", true, "made"},
		{"second", nil, `{"a": "` + urlA + `"}`, false, "no"},
		{"second, --set-default", nil, `{"a": "` + urlA + `", "__default__": "a"}`, true, "made"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, c.vars)
			if c.file != "" {
				e.write(c.file)
			}
			o := saveOpts("prod", urlNew)
			o.SetDefault = c.setDef
			o.NoCheck = true
			res, err := e.run(o)
			if err != nil {
				t.Fatal(err)
			}
			if got := get(t, res.Object, "default"); got != c.want {
				t.Errorf("default %v, want %s", got, c.want)
			}
			hasDefault := strings.Contains(e.read(), `"__default__": "prod"`)
			if hasDefault != (c.want == "made") {
				t.Errorf("file %s", e.read())
			}
		})
	}
}

func TestSaveFromURL(t *testing.T) {
	e := newEnv(t, nil)
	o := newOpts()
	o.FromURL, o.FromURLSet, o.NoCheck = urlNew, true, true
	res, err := e.run(o)
	if err != nil {
		t.Fatal(err)
	}
	if res.Object.ID() != "newcloud" || get(t, res.Object, "action") != "saved" || len(e.api.reqs) != 0 {
		t.Errorf("%v, %d requests", res.Object, len(e.api.reqs))
	}
	if !strings.Contains(e.read(), `"newcloud": "`+urlNew+`"`) {
		t.Errorf("file %s", e.read())
	}
}

func TestSaveTwoTokenFormWithoutPrepass(t *testing.T) {
	e := newEnv(t, nil)
	o, args := parse(t, "-n", "prod", urlNew, "--no-check")
	res, err := e.run(o, args...)
	if err != nil {
		t.Fatal(err)
	}
	if res.Object.ID() != "prod" || get(t, res.Object, "action") != "saved" {
		t.Errorf("%v", res.Object)
	}
}

func TestSaveUnchanged(t *testing.T) {
	e := newEnv(t, nil)
	e.write(`{"prod": "` + urlNew + `", "__default__": "prod"}`)
	before := e.snapshot()
	res, err := e.run(saveOpts("prod", urlNew))
	if err != nil {
		t.Fatal(err)
	}
	if get(t, res.Object, "action") != "unchanged" || get(t, res.Object, "default") != "already" ||
		res.Outcome != "prod already holds this address; it is the default." {
		t.Errorf("%v %q", res.Object, res.Outcome)
	}
	if len(e.api.reqs) != 0 {
		t.Errorf("%d requests, want none", len(e.api.reqs))
	}
	if after := e.snapshot(); after != before {
		t.Errorf("changed:\n%s\n%s", before, after)
	}

	// The same address with --set-default makes it the default without a check.
	e.write(`{"other": "` + urlA + `", "prod": "` + urlNew + `", "__default__": "other"}`)
	o := saveOpts("prod", urlNew)
	o.SetDefault = true
	res, err = e.run(o)
	if err != nil {
		t.Fatal(err)
	}
	if get(t, res.Object, "action") != "unchanged" || get(t, res.Object, "default") != "made" || len(e.api.reqs) != 0 ||
		!strings.Contains(e.read(), `"__default__": "prod"`) {
		t.Errorf("%v, %d requests, file %s", res.Object, len(e.api.reqs), e.read())
	}
}

func TestSaveReplace(t *testing.T) {
	const file = `{"prod": "` + urlA + `"}`
	t.Run("off a terminal without --yes", func(t *testing.T) {
		e := newEnv(t, nil)
		e.write(file)
		before := e.snapshot()
		_, err := e.run(saveOpts("prod", urlNew))
		assertCode(t, err, clierr.Usage, "--yes")
		if after := e.snapshot(); after != before || len(e.api.reqs) != 0 {
			t.Errorf("changed or checked:\n%s\n%s", before, after)
		}
	})
	t.Run("--yes", func(t *testing.T) {
		e := newEnv(t, nil)
		e.write(file)
		e.rc.Options.Yes = true
		res, err := e.run(saveOpts("prod", urlNew))
		if err != nil {
			t.Fatal(err)
		}
		if get(t, res.Object, "action") != "replaced" || res.Outcome != "Replaced prod with newcloud; it is now the default." {
			t.Errorf("%v %q", res.Object, res.Outcome)
		}
		if !strings.Contains(e.read(), `"prod": "`+urlNew+`"`) {
			t.Errorf("file %s", e.read())
		}
	})
	for _, answer := range []string{"y\n", "n\n"} {
		t.Run("interactive "+strings.TrimSpace(answer), func(t *testing.T) {
			e := newEnv(t, nil)
			e.write(file)
			e.rc.StdinIsTerminal = true
			e.rc.Stdin = strings.NewReader(answer)
			before := e.snapshot()
			res, err := e.run(saveOpts("prod", urlNew))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(e.stderr.String(), "Replace the saved configuration prod? [y/N]") || e.stdout.Len() != 0 {
				t.Errorf("prompt %q, stdout %q", e.stderr.String(), e.stdout.String())
			}
			if answer == "y\n" {
				if get(t, res.Object, "action") != "replaced" || len(e.api.reqs) != 1 {
					t.Errorf("%v", res.Object)
				}
				return
			}
			if get(t, res.Object, "action") != "unchanged" || res.Outcome != "Nothing saved; prod was left as it was." || len(e.api.reqs) != 0 {
				t.Errorf("%v %q", res.Object, res.Outcome)
			}
			if after := e.snapshot(); after != before {
				t.Errorf("changed")
			}
		})
	}
}

func TestSaveOverBrowserLogin(t *testing.T) {
	e := newEnv(t, nil)
	e.write(fixture)
	e.rc.Options.Yes = true
	before := e.snapshot()
	_, err := e.run(saveOpts("browser", urlNew))
	ce := checkCode(t, err, clierr.Conflict, "another name")
	if ce.Message != "The saved configuration browser is a browser sign-in; cld does not replace it." || ce.Fix != "Save under another name." {
		t.Errorf("%+v", ce)
	}
	if after := e.snapshot(); after != before || len(e.api.reqs) != 0 {
		t.Error("changed or checked")
	}
}

func TestSaveCheckFails(t *testing.T) {
	t.Run("rejected", func(t *testing.T) {
		e := newEnv(t, nil)
		e.api.status, e.api.body = 401, `{"error":{"message":"Invalid api_key `+keyA+`"}}`
		_, err := e.run(saveOpts("prod", urlNew))
		ce := checkCode(t, err, clierr.AuthInvalid, "--no-check")
		if ce.Fix != "Check the API key and secret, or pass --no-check to save without checking." {
			t.Errorf("fix %q", ce.Fix)
		}
		if _, err := os.Stat(e.dir); !errors.Is(err, os.ErrNotExist) {
			t.Error("something was written")
		}
	})
	t.Run("network", func(t *testing.T) {
		e := newEnv(t, nil)
		e.api.err = errors.New("connection refused")
		_, err := e.run(saveOpts("prod", urlNew))
		assertCode(t, err, clierr.Network, "--no-check")
		if _, err := os.Stat(e.dir); !errors.Is(err, os.ErrNotExist) {
			t.Error("something was written")
		}
	})
	t.Run("not ok", func(t *testing.T) {
		e := newEnv(t, nil)
		e.api.body = `{"status":"maybe"}`
		_, err := e.run(saveOpts("prod", urlNew))
		assertCode(t, err, clierr.API, "--no-check")
	})
	t.Run("--no-check", func(t *testing.T) {
		e := newEnv(t, nil)
		e.api.status = 401
		o := saveOpts("prod", urlNew)
		o.NoCheck = true
		if _, err := e.run(o); err != nil {
			t.Fatal(err)
		}
		if len(e.api.reqs) != 0 {
			t.Errorf("%d requests", len(e.api.reqs))
		}
	})
}

func TestSaveDryRun(t *testing.T) {
	for _, c := range []struct {
		name, file, action, dflt, outcome string
	}{
		{"new", "", "would save", "made", "Would save newcloud as prod; it would become the default; nothing was written."},
		{"new, second", `{"a": "` + urlA + `"}`, "would save", "no", "Would save newcloud as prod; nothing was written."},
		{"replace", `{"prod": "` + urlA + `", "__default__": "prod"}`, "would replace", "already",
			"Would replace prod with newcloud; it would stay the default; nothing was written."},
		{"same", `{"prod": "` + urlNew + `"}`, "unchanged", "made", "prod already holds this address; it is now the default."},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, nil)
			if c.file != "" {
				e.write(c.file)
			}
			e.rc.Options.DryRun = true
			before := e.snapshot()
			o := saveOpts("prod", urlNew)
			o.SetDefault = c.name == "same"
			res, err := e.run(o)
			if err != nil {
				t.Fatal(err)
			}
			if !res.DryRun || get(t, res.Object, "action") != c.action || get(t, res.Object, "default") != c.dflt || res.Outcome != c.outcome {
				t.Errorf("%v %q dry %v", res.Object, res.Outcome, res.DryRun)
			}
			if after := e.snapshot(); after != before || len(e.api.reqs) != 0 {
				t.Errorf("changed or checked:\n%s\n%s", before, after)
			}
		})
	}
}

func TestSaveInvalid(t *testing.T) {
	cases := []struct {
		name, label, address string
	}{
		{"", "empty name", urlNew},
		{"-x", "dash", urlNew},
		{"__x__", "reserved", urlNew},
		{"a\tb", "control", urlNew},
		{"(environment)", "synthetic", urlNew},
		{"(command-line)", "synthetic 2", urlNew},
		{"prod", "no secret", "cloudinary://999988887777666@newcloud"},
		{"prod", "empty secret", "cloudinary://999988887777666:@newcloud"},
		{"prod", "not an address", "https://" + secretNew + "@example.test"},
		{"prod", "browser sign-in", urlOAuth},
	}
	for _, c := range cases {
		t.Run(c.label, func(t *testing.T) {
			e := newEnv(t, nil)
			_, err := e.run(saveOpts(c.name, c.address))
			ce := checkCode(t, err, clierr.Usage)
			if c.address != urlNew && !strings.Contains(ce.Fix, "cloudinary://<api_key>:<api_secret>@<cloud_name>") {
				t.Errorf("fix %q", ce.Fix)
			}
			if strings.Contains(ce.Message+ce.Fix, "999988887777666") {
				t.Errorf("the address was echoed: %q %q", ce.Message, ce.Fix)
			}
			if len(e.api.reqs) != 0 {
				t.Error("checked")
			}
			if _, err := os.Stat(e.dir); !errors.Is(err, os.ErrNotExist) {
				t.Error("something was written")
			}
		})
	}
	// -n with a name only.
	e := newEnv(t, nil)
	o := newOpts()
	o.New, o.NewSet = "prod", true
	_, err := e.run(o)
	assertCode(t, err, clierr.Usage, "cld config -n <name>")
}

func TestSaveDeclaresSecrets(t *testing.T) {
	e := newEnv(t, nil)
	var declared []string
	e.rc.SecretSink = func(s string) { declared = append(declared, s) }
	_, err := e.run(saveOpts("bad name\x01", urlNew))
	assertCode(t, err, clierr.Usage)
	for _, s := range []string{urlNew, secretNew} {
		if !slices.Contains(declared, s) {
			t.Errorf("%q was not declared before the error", s)
		}
	}
}

func TestSaveRedecidesUnderTheLock(t *testing.T) {
	t.Run("the name appears with another value", func(t *testing.T) {
		e := newEnv(t, nil)
		e.write(`{"a": "` + urlA + `"}`)
		changed := `{"a": "` + urlA + `", "prod": "` + urlB + `"}`
		e.api.onDo = func() { e.write(changed) }
		_, err := e.run(saveOpts("prod", urlNew))
		assertCode(t, err, clierr.Usage, "--yes")
		if got := e.read(); got != changed {
			t.Errorf("file %s", got)
		}
		var ce *clierr.Error
		if errors.As(err, &ce) && (ce.Message != "Another process saved prod, with another address, while this one was being checked; nothing was written." ||
			ce.Fix != "Run the command again: it asks before replacing prod; off a terminal, pass --yes to replace it.") {
			t.Errorf("error %q / %q", ce.Message, ce.Fix)
		}
	})
	// With --yes, consent to replace was given, so a name that appeared
	// meanwhile with another value is replaced (not refused with a fix naming --yes).
	t.Run("the name appears with another value, --yes given", func(t *testing.T) {
		e := newEnv(t, nil)
		e.write(`{"a": "` + urlA + `"}`)
		e.rc.Options.Yes = true
		e.api.onDo = func() { e.write(`{"a": "` + urlA + `", "prod": "` + urlB + `"}`) }
		res, err := e.run(saveOpts("prod", urlNew))
		if err != nil || get(t, res.Object, "action") != "replaced" {
			t.Fatalf("%v %v", res.Object, err)
		}
		if want := "{\n  \"a\": \"" + urlA + "\",\n  \"prod\": \"" + urlNew + "\"\n}"; e.read() != want {
			t.Errorf("file %s", e.read())
		}
	})
	t.Run("the name becomes a browser sign-in", func(t *testing.T) {
		e := newEnv(t, nil)
		e.write(`{"prod": "` + urlA + `"}`)
		e.rc.Options.Yes = true
		changed := `{"prod": "` + urlOAuth + `"}`
		e.api.onDo = func() { e.write(changed) }
		_, err := e.run(saveOpts("prod", urlNew))
		assertCode(t, err, clierr.Conflict)
		if got := e.read(); got != changed {
			t.Errorf("file %s", got)
		}
	})
	t.Run("another entry is added", func(t *testing.T) {
		e := newEnv(t, nil)
		e.write(`{"a": "` + urlA + `"}`)
		o := saveOpts("prod", urlNew)
		o.NoCheck = true
		o.beforeWrite = func() { e.write(`{"a": "` + urlA + `", "b": "` + urlB + `"}`) }
		res, err := e.run(o)
		if err != nil {
			t.Fatal(err)
		}
		want := "{\n  \"a\": \"" + urlA + "\",\n  \"b\": \"" + urlB + "\",\n  \"prod\": \"" + urlNew + "\"\n}"
		if got := e.read(); got != want || get(t, res.Object, "action") != "saved" {
			t.Errorf("file %s", got)
		}
	})
	t.Run("the same address was saved meanwhile", func(t *testing.T) {
		e := newEnv(t, nil)
		o := saveOpts("prod", urlNew)
		o.NoCheck = true
		o.beforeWrite = func() { e.write(`{"prod": "` + urlNew + `", "__default__": "prod"}`) }
		res, err := e.run(o)
		if err != nil {
			t.Fatal(err)
		}
		if get(t, res.Object, "action") != "unchanged" || get(t, res.Object, "default") != "already" {
			t.Errorf("%v", res.Object)
		}
	})
}

// TestSaveMatchesTheOldCLI runs the old CLI's own save and remove cases (written by its code,
// internal/core/config/testdata/oldcli_cases.json) through the command, and compares the bytes.
func TestSaveMatchesTheOldCLI(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "core", "config", "testdata", "oldcli_cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Cases []struct {
			Name   string  `json:"name"`
			Input  *string `json:"input"`
			Output string  `json:"output"`
			Result any     `json:"result"`
			Op     struct {
				Op         string `json:"op"`
				Name       string `json:"name"`
				Address    string `json:"address"`
				SetDefault bool   `json:"setDefault"`
				Env        bool   `json:"env"`
			} `json:"op"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, c := range file.Cases {
		if c.Op.Op != "save" && c.Op.Op != "removeConfig" {
			continue
		}
		t.Run(c.Name, func(t *testing.T) {
			vars := map[string]string{}
			if c.Op.Env {
				vars["CLOUDINARY_URL"] = urlEnv
			}
			e := newEnv(t, vars)
			if c.Input != nil {
				in, err := base64.StdEncoding.DecodeString(*c.Input)
				if err != nil {
					t.Fatal(err)
				}
				e.write(string(in))
			}
			want, err := base64.StdEncoding.DecodeString(c.Output)
			if err != nil {
				t.Fatal(err)
			}
			e.rc.Options.Yes = true
			var o *Options
			if c.Op.Op == "save" {
				o = saveOpts(c.Op.Name, c.Op.Address)
				o.SetDefault, o.NoCheck = c.Op.SetDefault, true
			} else {
				o = newOpts()
				o.Remove, o.RemoveSet = c.Op.Name, true
			}
			res, err := o.Run(e.rc, nil)
			if c.Result == false { // removing a name that is not there
				assertCode(t, err, clierr.NotFound)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if c.Op.Op == "save" && get(t, res.Object, "default") != c.Result {
				t.Errorf("default %v, the old CLI said %v", get(t, res.Object, "default"), c.Result)
			}
			if got := e.read(); got != string(want) {
				t.Errorf("file:\n%s\nthe old CLI wrote:\n%s", got, want)
			}
		})
		n++
	}
	if n < 10 {
		t.Errorf("only %d cases", n)
	}
}

// --- Removing and the default ---

func removeOpts(name string) *Options {
	o := newOpts()
	o.Remove, o.RemoveSet = name, true
	return o
}

func TestRemove(t *testing.T) {
	cases := []struct {
		name, file, target string
		vars               map[string]string
		dflt, outcome      string
		after              string
	}{
		{"not the default", `{"a": "` + urlA + `", "b": "` + urlB + `", "__default__": "a"}`, "b", nil, "unchanged",
			"Removed b.", "{\n  \"a\": \"" + urlA + "\",\n  \"__default__\": \"a\"\n}"},
		{"the default, lone survivor", `{"a": "` + urlA + `", "b": "` + urlB + `", "__default__": "a"}`, "a", nil, "moved to b",
			"Removed a; b is now the default.", "{\n  \"b\": \"" + urlB + "\",\n  \"__default__\": \"b\"\n}"},
		{"the default, lone survivor, environment", `{"a": "` + urlA + `", "b": "` + urlB + `", "__default__": "a"}`, "a",
			map[string]string{"CLOUDINARY_URL": urlEnv}, "cleared", "Removed a; the default is cleared.", "{\n  \"b\": \"" + urlB + "\"\n}"},
		{"the default, two survivors", `{"a": "` + urlA + `", "b": "` + urlB + `", "c": "` + urlNew + `", "__default__": "a"}`, "a", nil, "cleared",
			"Removed a; the default is cleared.", "{\n  \"b\": \"" + urlB + "\",\n  \"c\": \"" + urlNew + "\"\n}"},
		{"a browser sign-in", fixture, "browser", nil, "unchanged", "Removed browser.", ""},
		{"a dangling default stays", `{"a": "` + urlA + `", "b": "` + urlB + `", "__default__": "gone"}`, "b", nil, "unchanged",
			"Removed b.", "{\n  \"a\": \"" + urlA + "\",\n  \"__default__\": \"gone\"\n}"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, c.vars)
			e.write(c.file)
			e.rc.Options.Yes = true
			res, err := e.run(removeOpts(c.target))
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(res.Object.Names(), []string{"name", "action", "default"}) || res.Object.ID() != c.target ||
				get(t, res.Object, "action") != "removed" || get(t, res.Object, "default") != c.dflt || res.Outcome != c.outcome {
				t.Errorf("%v %q", res.Object, res.Outcome)
			}
			if c.after != "" && e.read() != c.after {
				t.Errorf("file:\n%s\nwant:\n%s", e.read(), c.after)
			}
			if strings.Contains(e.read(), `"`+c.target+`"`) && c.target != "a" {
				t.Errorf("%s is still there", c.target)
			}
		})
	}
}

func TestRemoveRefusals(t *testing.T) {
	const file = `{"prod": "` + urlA + `", "staging": "` + urlB + `", "__default__": "prod"}`
	t.Run("unknown", func(t *testing.T) {
		e := newEnv(t, nil)
		e.write(file)
		e.rc.Options.Yes = true
		before := e.snapshot()
		_, err := e.run(removeOpts("prd"))
		assertCode(t, err, clierr.NotFound, "prod", "cld config -ls")
		_, err = e.run(removeOpts("__default__"))
		assertCode(t, err, clierr.NotFound)
		if after := e.snapshot(); after != before {
			t.Error("changed")
		}
	})
	t.Run("off a terminal without --yes", func(t *testing.T) {
		e := newEnv(t, nil)
		e.write(file)
		before := e.snapshot()
		_, err := e.run(removeOpts("staging"))
		assertCode(t, err, clierr.Usage, "--yes")
		if after := e.snapshot(); after != before {
			t.Error("changed")
		}
	})
	t.Run("interactive no", func(t *testing.T) {
		e := newEnv(t, nil)
		e.write(file)
		e.rc.StdinIsTerminal = true
		e.rc.Stdin = strings.NewReader("n\n")
		before := e.snapshot()
		res, err := e.run(removeOpts("staging"))
		if err != nil {
			t.Fatal(err)
		}
		if get(t, res.Object, "action") != "unchanged" || !strings.Contains(e.stderr.String(), "Remove the saved configuration staging?") {
			t.Errorf("%v %q", res.Object, e.stderr.String())
		}
		if after := e.snapshot(); after != before {
			t.Error("changed")
		}
	})
	t.Run("interactive yes", func(t *testing.T) {
		e := newEnv(t, nil)
		e.write(file)
		e.rc.StdinIsTerminal = true
		e.rc.Stdin = strings.NewReader("yes\n")
		res, err := e.run(removeOpts("staging"))
		if err != nil || get(t, res.Object, "action") != "removed" {
			t.Fatalf("%v %v", res.Object, err)
		}
	})
	t.Run("dry run", func(t *testing.T) {
		e := newEnv(t, nil)
		e.write(file)
		e.rc.Options.DryRun = true
		before := e.snapshot()
		res, err := e.run(removeOpts("prod"))
		if err != nil {
			t.Fatal(err)
		}
		if !res.DryRun || get(t, res.Object, "action") != "would remove" || get(t, res.Object, "default") != "moved to staging" ||
			res.Outcome != "Would remove prod; staging would become the default; nothing was written." {
			t.Errorf("%v %q", res.Object, res.Outcome)
		}
		if after := e.snapshot(); after != before {
			t.Error("changed")
		}
	})
	t.Run("removed by another process meanwhile", func(t *testing.T) {
		e := newEnv(t, nil)
		e.write(file)
		e.rc.StdinIsTerminal = true
		e.rc.Stdin = &hookReader{r: strings.NewReader("y\n"), fn: func() { e.write(`{"prod": "` + urlA + `"}`) }}
		_, err := e.run(removeOpts("staging"))
		assertCode(t, err, clierr.NotFound)
		if e.read() != `{"prod": "`+urlA+`"}` {
			t.Errorf("file %s", e.read())
		}
	})
}

// hookReader runs fn on the first read: the file changes while the question is answered.
type hookReader struct {
	r    io.Reader
	fn   func()
	done bool
}

func (h *hookReader) Read(p []byte) (int, error) {
	if !h.done {
		h.done = true
		h.fn()
	}
	return h.r.Read(p)
}

func TestSetDefault(t *testing.T) {
	const file = `{"prod": "` + urlA + `", "staging": "` + urlB + `", "__default__": "prod"}`
	d := func(name string) *Options {
		o := newOpts()
		o.Default, o.DefaultSet = name, true
		return o
	}
	t.Run("set", func(t *testing.T) {
		e := newEnv(t, nil)
		e.write(file)
		res, err := e.run(d("staging"))
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(res.Object.Names(), []string{"name", "action"}) || get(t, res.Object, "action") != "default set" ||
			res.Outcome != "staging is now the default." {
			t.Errorf("%v %q", res.Object, res.Outcome)
		}
		want := "{\n  \"prod\": \"" + urlA + "\",\n  \"staging\": \"" + urlB + "\",\n  \"__default__\": \"staging\"\n}"
		if e.read() != want {
			t.Errorf("file %s", e.read())
		}
	})
	t.Run("already", func(t *testing.T) {
		e := newEnv(t, nil)
		e.write(file)
		before := e.snapshot()
		res, err := e.run(d("prod"))
		if err != nil || get(t, res.Object, "action") != "unchanged" {
			t.Fatalf("%v %v", res.Object, err)
		}
		if after := e.snapshot(); after != before {
			t.Error("changed")
		}
	})
	t.Run("unknown", func(t *testing.T) {
		e := newEnv(t, nil)
		e.write(file)
		before := e.snapshot()
		_, err := e.run(d("stagign"))
		assertCode(t, err, clierr.NotFound, "staging", "cld config -ls")
		if after := e.snapshot(); after != before {
			t.Error("changed")
		}
	})
	t.Run("dangling default replaced", func(t *testing.T) {
		e := newEnv(t, nil)
		e.write(`{"__default__": "gone", "a": "` + urlA + `"}`)
		if _, err := e.run(d("a")); err != nil {
			t.Fatal(err)
		}
		if want := "{\n  \"a\": \"" + urlA + "\",\n  \"__default__\": \"a\"\n}"; e.read() != want {
			t.Errorf("file %s", e.read())
		}
	})
	t.Run("dry run", func(t *testing.T) {
		e := newEnv(t, nil)
		e.write(file)
		e.rc.Options.DryRun = true
		before := e.snapshot()
		res, err := e.run(d("staging"))
		if err != nil || !res.DryRun || get(t, res.Object, "action") != "would set default" {
			t.Fatalf("%v %v", res.Object, err)
		}
		if after := e.snapshot(); after != before {
			t.Error("changed")
		}
	})
}

func TestUnsetDefault(t *testing.T) {
	ud := func() *Options { o := newOpts(); o.UnsetDefault = true; return o }
	t.Run("clear", func(t *testing.T) {
		e := newEnv(t, nil)
		e.write(`{"prod": "` + urlA + `", "__default__": "prod"}`)
		res, err := e.run(ud())
		if err != nil {
			t.Fatal(err)
		}
		// name is the record's ID (-q prints it): the default that was cleared.
		if !slices.Equal(res.Object.Names(), []string{"name", "action"}) || res.Object.ID() != "prod" ||
			get(t, res.Object, "action") != "default cleared" {
			t.Errorf("%v", res.Object)
		}
		if want := "{\n  \"prod\": \"" + urlA + "\"\n}"; e.read() != want {
			t.Errorf("file %s", e.read())
		}
	})
	// A dangling default is no longer "no default" here: -ud is the write that changes it (below).
	for _, file := range []string{"", `{"prod": "` + urlA + `"}`, `{"prod": "` + urlA + `", "__default__": null}`} {
		t.Run("no default "+file, func(t *testing.T) {
			e := newEnv(t, nil)
			if file != "" {
				e.write(file)
			}
			before := e.snapshot()
			res, err := e.run(ud())
			if err != nil || get(t, res.Object, "action") != "unchanged" || res.Object.ID() != "" || res.Outcome != "No default is set; nothing changed." {
				t.Fatalf("%v %v", res.Object, err)
			}
			if after := e.snapshot(); after != before {
				t.Errorf("changed:\n%s\n%s", before, after)
			}
		})
	}
	// The old CLI's clear_default_config removes __default__ whatever it
	// names: a dangling name, and a reserved-looking key that exists.
	for _, c := range []struct{ file, name, want string }{
		{`{"prod": "` + urlA + `", "__default__": "gone"}`, "gone", "{\n  \"prod\": \"" + urlA + "\"\n}"},
		{`{"__x__": "` + urlA + `", "__default__": "__x__"}`, "__x__", "{\n  \"__x__\": \"" + urlA + "\"\n}"},
		{`{"prod": "` + urlA + `", "__default__": 5}`, "5", "{\n  \"prod\": \"" + urlA + "\"\n}"},
	} {
		t.Run("clear "+c.name, func(t *testing.T) {
			e := newEnv(t, nil)
			e.write(c.file)
			res, err := e.run(ud())
			if err != nil || get(t, res.Object, "action") != "default cleared" || res.Object.ID() != c.name {
				t.Fatalf("%v %v", res.Object, err)
			}
			if e.read() != c.want {
				t.Errorf("file %q, want %q", e.read(), c.want)
			}
		})
	}
	t.Run("dry run", func(t *testing.T) {
		e := newEnv(t, nil)
		e.write(`{"prod": "` + urlA + `", "__default__": "prod"}`)
		e.rc.Options.DryRun = true
		before := e.snapshot()
		res, err := e.run(ud())
		if err != nil || !res.DryRun || get(t, res.Object, "action") != "would clear default" || res.Object.ID() != "prod" {
			t.Fatalf("%v %v", res.Object, err)
		}
		if after := e.snapshot(); after != before {
			t.Error("changed")
		}
	})
}

// --- Refusals ---

func TestUsageErrors(t *testing.T) {
	cases := []struct {
		name string
		args []string
		fix  []string
		msg  string
	}{
		{"-r with none in use", []string{"-r"}, []string{"cld config -r <name>"}, "No saved configuration is in use, so -r has no sign-in to refresh."},
		{"-r an API key", []string{"-r", "a"}, []string{"cld login"}, "The configuration a uses an API key, not a sign-in; there is no token to refresh."},
		{"--refresh=NAME an API key", []string{"--refresh=a"}, []string{"cld login"}, "The configuration a uses an API key, not a sign-in; there is no token to refresh."},
		{"-f alone", []string{"-f"}, []string{"-r <name>", "-ra"}, "-f/--force only applies to -r/--refresh or -ra/--refresh-all."},
		{"-r and -ls", []string{"-r", "a", "--ls"}, []string{"once for each action"}, "One action per command: -ls and -r were both given."},
		{"two actions", []string{"-n", "a" + PairSeparator + urlNew, "--rm", "b"}, []string{"once for each action"}, "One action per command: -n and -rm were both given."},
		{"three actions", []string{"--ls", "-s", "a", "-d", "b"}, []string{"-ls"}, "One action per command: -ls and -s and -d were both given."},
		{"--set-default alone", []string{"--set-default"}, []string{"-d <name>"}, "--set-default needs -n or -url."},
		{"--set-default with -d", []string{"--set-default", "-d", "a"}, []string{"-n"}, "--set-default needs -n or -url."},
		{"negative lock timeout", []string{"--ls", "--lock-timeout", "-1"}, []string{"--lock-timeout"}, "--lock-timeout must be 0 or more seconds, not -1."},
		{"stray argument", []string{"--ls", "x"}, []string{"-n"}, "cld config takes no arguments besides the name and address of -n."},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, nil)
			e.write(`{"a": "` + urlA + `"}`)
			before := e.snapshot()
			o, args := parse(t, c.args...)
			_, err := e.run(o, args...)
			ce := checkCode(t, err, clierr.Usage, c.fix...)
			if ce.Message != c.msg {
				t.Errorf("message %q", ce.Message)
			}
			if after := e.snapshot(); after != before || len(e.api.reqs) != 0 {
				t.Error("changed or checked")
			}
		})
	}
}

// TestNoSecretAnywhere runs every form with every secret in play (a -c address, the environment,
// a file with tokens and secret options) and checks no result or error carries one (run does).
func TestNoSecretAnywhere(t *testing.T) {
	forms := map[string]func() *Options{
		"show":          newOpts,
		"list":          func() *Options { o := newOpts(); o.List = true; return o },
		"show opts":     func() *Options { o := newOpts(); o.Show, o.ShowSet = "opts", true; return o },
		"show browser":  func() *Options { o := newOpts(); o.Show, o.ShowSet = "browser", true; return o },
		"show missing":  func() *Options { o := newOpts(); o.Show, o.ShowSet = "nope", true; return o },
		"save":          func() *Options { return saveOpts("new", urlNew) },
		"save replace":  func() *Options { return saveOpts("prod", urlNew) },
		"save browser":  func() *Options { return saveOpts("browser", urlNew) },
		"save bad":      func() *Options { return saveOpts("x", "cloudinary://k@"+secretNew) },
		"from url":      func() *Options { o := newOpts(); o.FromURL, o.FromURLSet = urlNew, true; return o },
		"remove":        func() *Options { return removeOpts("opts") },
		"remove absent": func() *Options { return removeOpts("nope") },
		"default":       func() *Options { o := newOpts(); o.Default, o.DefaultSet = "opts", true; return o },
		"unset":         func() *Options { o := newOpts(); o.UnsetDefault = true; return o },
	}
	names := make([]string, 0, len(forms))
	for n := range forms {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		for _, mode := range []string{"plain", "dry run", "rejected", "no yes"} {
			t.Run(n+" "+mode, func(t *testing.T) {
				e := newEnv(t, map[string]string{"CLOUDINARY_URL": urlEnv})
				e.rc.CredentialsURL = urlCLI
				e.write(fixture)
				e.rc.Options.Yes = mode != "no yes"
				e.rc.Options.DryRun = mode == "dry run"
				if mode == "rejected" {
					e.api.status, e.api.body = 401, `{"error":{"message":"Invalid credentials"}}`
				}
				_, _ = e.run(forms[n]()) // run checks the result and the error
			})
		}
	}
}
