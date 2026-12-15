package runctx

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

const (
	lazySecret = "fakeLAZYsecretVALUE0001"
	lazyURL    = "cloudinary://123456789012345:" + lazySecret + "@demo"
)

// sinkOf makes c record each declared secret in the returned slice.
func sinkOf(c *Context) *[]string {
	var got []string
	c.SecretSink = func(s string) { got = append(got, s) }
	return &got
}

func TestNewTestNeverTouchesHomeOrNetwork(t *testing.T) {
	a, _, _ := NewTest("", nil)
	b, _, _ := NewTest("", nil)
	if a.HomeDir == "" || a.HomeDir == b.HomeDir {
		t.Errorf("HomeDir %q and %q: want a fresh path for each context", a.HomeDir, b.HomeDir)
	}
	if real, err := os.UserHomeDir(); err == nil && a.HomeDir == real {
		t.Errorf("HomeDir is the real home directory")
	}
	if _, err := os.Stat(a.HomeDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("HomeDir %q exists (%v); want a path with no config file", a.HomeDir, err)
	}
	if !strings.HasPrefix(a.HomeDir, os.TempDir()) {
		t.Errorf("HomeDir %q is not under the temporary directory", a.HomeDir)
	}
	req, _ := http.NewRequest(http.MethodGet, "https://api.cloudinary.com/", nil)
	if _, err := a.HTTP.Do(req); !errors.Is(err, ErrOffline) {
		t.Errorf("HTTP.Do = %v, want ErrOffline", err)
	}
}

func TestCredentialsDeclaresSecretAndCaches(t *testing.T) {
	c, _, _ := NewTest("", map[string]string{"CLOUDINARY_URL": lazyURL})
	declared := sinkOf(c)
	creds, err := c.Credentials()
	if err != nil {
		t.Fatal(err)
	}
	if creds.CloudName != "demo" || creds.Source != "env:CLOUDINARY_URL" {
		t.Errorf("creds %s from %s", creds.CloudName, creds.Source)
	}
	if !slices.Contains(*declared, lazySecret) {
		t.Errorf("the API secret was not declared before Credentials returned")
	}
	n := len(*declared)
	c.LookupEnv = nil // a second call must not resolve again
	again, err := c.Credentials()
	if err != nil || again.CloudName != "demo" || len(*declared) != n {
		t.Errorf("second call: %v, %q, %d declarations; want the cached credentials and no new declaration", err, again.CloudName, len(*declared))
	}

	c.ResetLazy()
	if _, err := c.Credentials(); !isCode(err, clierr.AuthMissing) {
		t.Errorf("after ResetLazy with no environment: %v, want AUTH_MISSING", err)
	}
}

func isCode(err error, code clierr.Code) bool {
	var e *clierr.Error
	return errors.As(err, &e) && e.Code == code
}

func TestCredentialsErrorCached(t *testing.T) {
	c, _, _ := NewTest("", nil)
	_, err1 := c.Credentials()
	c.LookupEnv = func(k string) (string, bool) { return lazyURL, k == "CLOUDINARY_URL" }
	_, err2 := c.Credentials()
	if !isCode(err1, clierr.AuthMissing) || err1 != err2 {
		t.Errorf("errors %v and %v: want the same AUTH_MISSING error twice", err1, err2)
	}
	if _, err := c.Client(); err != err1 {
		t.Errorf("Client = %v, want the credentials error", err)
	}
}

func TestCredentialsFromFlags(t *testing.T) {
	c, _, _ := NewTest("", nil)
	declared := sinkOf(c)
	c.CredentialsURL = lazyURL
	creds, err := c.Credentials()
	if err != nil || creds.Source != "flag:-c" {
		t.Fatalf("%v, source %q", err, creds.Source)
	}
	if !slices.Contains(*declared, lazyURL) || !slices.Contains(*declared, lazySecret) {
		t.Errorf("the -c address and its secret were not both declared")
	}

	home := t.TempDir()
	dir := filepath.Join(home, ".cloudinary-cli")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"p":"`+lazyURL+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, _, _ = NewTest("", nil)
	c.HomeDir = home
	c.Options.Profile = "p"
	if creds, err := c.Credentials(); err != nil || creds.Source != "flag:--profile p" {
		t.Errorf("profile: %v, source %q", err, creds.Source)
	}
}

type fakeDoer struct{ reqs []*http.Request }

func (f *fakeDoer) Do(req *http.Request) (*http.Response, error) {
	f.reqs = append(f.reqs, req)
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
}

func TestClientCarriesTheRunOptions(t *testing.T) {
	c, _, stderr := NewTest("", map[string]string{"CLOUDINARY_URL": lazyURL, "CLAUDECODE": "1"})
	doer := &fakeDoer{}
	c.HTTP = doer
	c.Version = "1.2.3"
	c.Options.Referral = "model=opus"
	c.Options.Timeout, c.Options.TimeoutSet = 5*time.Second, true
	c.Options.MaxWait, c.Options.MaxWaitSet = 0, true
	c.Options.DryRun = true
	now := time.Unix(1700000000, 0)
	c.Now = func() time.Time { return now }
	cl, err := c.Client()
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := c.Client(); again != cl {
		t.Error("Client is not cached")
	}
	if !strings.HasPrefix(cl.UserAgent, "CloudinaryCLI/1.2.3 (Go; ") {
		t.Errorf("UserAgent %q", cl.UserAgent)
	}
	if cl.Referral != `surface="claude-code", model="opus"` {
		t.Errorf("Referral %q", cl.Referral)
	}
	if cl.DefaultTimeout != 5*time.Second || cl.MaxWait != 0 || !cl.DryRun || cl.HTTP != doer || cl.Now().Unix() != 1700000000 {
		t.Errorf("client %+v does not carry the options", cl)
	}
	// Secret request values reach the run's masking registry.
	var declared []string
	c.SecretSink = func(s string) { declared = append(declared, s) }
	if cl.DeclareSecret == nil {
		t.Fatal("client has no DeclareSecret")
	}
	cl.DeclareSecret("a-request-secret")
	if len(declared) != 1 || declared[0] != "a-request-secret" {
		t.Errorf("declared %q", declared)
	}

	// Without the flags, the transport's defaults stay.
	d, _, _ := NewTest("", map[string]string{"CLOUDINARY_URL": lazyURL})
	dl, err := d.Client()
	if err != nil || dl.DefaultTimeout != transport.DefaultTimeout || dl.MaxWait != transport.DefaultMaxWait || dl.UserAgent == "" {
		t.Errorf("defaults: %v, %+v", err, dl)
	}

	// Warnings are collected for the summary; progress goes to stderr.
	cl.Warn("first")
	cl.Warn("second")
	if got := c.Warnings(); !slices.Equal(got, []string{"first", "second"}) {
		t.Errorf("Warnings = %q", got)
	}
	cl.Progress("rate_limited", "wait_seconds", 3)
	if stderr.String() != "rate_limited: wait_seconds=3\n" {
		t.Errorf("progress on stderr %q", stderr.String())
	}
	if _, err := cl.Do(context.Background(), transport.Request{Method: "GET", Path: "/x", Auth: transport.AuthBasic}); err != nil || len(doer.reqs) != 1 {
		t.Errorf("Do: %v, %d requests to the injected sender", err, len(doer.reqs))
	}
}

func TestClientForOtherCredentials(t *testing.T) {
	const otherSecret = "fakeOTHERsecretVALUE002"
	c, _, _ := NewTest("", map[string]string{"CLOUDINARY_URL": lazyURL})
	declared := sinkOf(c)
	doer := &fakeDoer{}
	c.HTTP = doer
	c.Version = "1.2.3"
	c.Options.Referral = "model=x"
	c.Options.DryRun = true
	c.Options.Timeout, c.Options.TimeoutSet = 7*time.Second, true
	now := time.Unix(1700000000, 0)
	c.Now = func() time.Time { return now }
	other := config.Credentials{CloudName: "other", APIKey: "111", APISecret: otherSecret, APIHost: "http://127.0.0.1:1"}
	cl, err := c.ClientFor(other)
	if err != nil {
		t.Fatal(err)
	}
	if cl.Creds.CloudName != "other" || cl.Creds.APISecret != otherSecret {
		t.Errorf("client credentials %q", cl.Creds.CloudName)
	}
	if !strings.HasPrefix(cl.UserAgent, "CloudinaryCLI/1.2.3 ") || cl.Referral == "" || !cl.DryRun ||
		cl.DefaultTimeout != 7*time.Second || cl.HTTP != doer || cl.Now().Unix() != 1700000000 || cl.DeclareSecret == nil {
		t.Errorf("client does not carry the run's options: %+v", cl)
	}
	basic := base64.StdEncoding.EncodeToString([]byte("111:" + otherSecret))
	if !slices.Contains(*declared, otherSecret) || !slices.Contains(*declared, basic) {
		t.Errorf("the other secret and its basic-auth value were not declared")
	}
	if again, _ := c.ClientFor(other); again == cl {
		t.Error("ClientFor cached the client")
	}
	// The run's own client is unaffected.
	own, err := c.Client()
	if err != nil || own.Creds.CloudName != "demo" {
		t.Errorf("own client: %v, %q", err, own.Creds.CloudName)
	}
	bad := other
	bad.APIProxy = "::not a url"
	if _, err := c.ClientFor(bad); !isCode(err, clierr.Usage) {
		t.Errorf("bad api_proxy: %v, want USAGE", err)
	}
	var nilCtx *Context
	if _, err := nilCtx.ClientFor(other); err == nil {
		t.Error("ClientFor on a nil Context succeeded")
	}
}

func TestLazyOnNilContext(t *testing.T) {
	var c *Context
	if _, err := c.Credentials(); err == nil {
		t.Error("Credentials on nil: no error")
	}
	if _, err := c.Client(); err == nil {
		t.Error("Client on nil: no error")
	}
	if c.Warnings() != nil {
		t.Error("Warnings on nil")
	}
	c.ResetLazy()
}

func TestAccountCredentialsAndClient(t *testing.T) {
	const acctSecret = "fakeACCOUNTsecretVALUE01"
	acctURL := "account://987654321098765:" + acctSecret + "@acct-1"
	c, _, _ := NewTest("", map[string]string{"CLOUDINARY_ACCOUNT_URL": acctURL})
	declared := sinkOf(c)
	creds, err := c.AccountCredentials()
	if err != nil {
		t.Fatal(err)
	}
	if creds.CloudName != "acct-1" || creds.APIKey != "987654321098765" {
		t.Errorf("account credentials %s / %s", creds.CloudName, creds.APIKey)
	}
	for _, want := range []string{acctURL, acctSecret} {
		if !slices.Contains(*declared, want) {
			t.Errorf("%q was not declared secret before AccountCredentials returned", want)
		}
	}
	c.Options.DryRun = true
	c.Options.Referral = "model=x"
	cl, err := c.AccountClient()
	if err != nil {
		t.Fatal(err)
	}
	if cl.Creds.APIKey != "987654321098765" || !cl.DryRun || cl.HTTP != c.HTTP {
		t.Errorf("account client does not carry the run's options: %+v", cl)
	}
	if again, _ := c.AccountClient(); again != cl {
		t.Error("AccountClient is not cached")
	}
	// The cloud credentials are separate: none are set.
	if _, err := c.Client(); err == nil {
		t.Error("Client succeeded with only CLOUDINARY_ACCOUNT_URL set")
	}
}

func TestAccountCredentialsMissing(t *testing.T) {
	c, _, _ := NewTest("", map[string]string{"CLOUDINARY_URL": lazyURL})
	_, err := c.AccountClient()
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.AuthMissing || !strings.Contains(e.Fix, "CLOUDINARY_ACCOUNT_URL") {
		t.Fatalf("err = %v, want AUTH_MISSING naming CLOUDINARY_ACCOUNT_URL", err)
	}
	var nilCtx *Context
	if _, err := nilCtx.AccountClient(); err == nil {
		t.Error("AccountClient on a nil Context succeeded")
	}
	if _, err := nilCtx.AccountCredentials(); err == nil {
		t.Error("AccountCredentials on a nil Context succeeded")
	}
}

// A sealed context returns the error from every credential and client accessor, reading
// nothing: not CLOUDINARY_URL, not the config file, and building no client.
func TestSealStopsCredentialsAndClients(t *testing.T) {
	c, _, _ := NewTest("", map[string]string{"CLOUDINARY_URL": lazyURL, config.AccountEnv: "account://k:s@acct"})
	declared := sinkOf(c)
	sealed := errors.New("sealed for this run")
	c.Seal(sealed)
	if _, err := c.Credentials(); !errors.Is(err, sealed) {
		t.Errorf("Credentials: %v", err)
	}
	if cl, err := c.Client(); cl != nil || !errors.Is(err, sealed) {
		t.Errorf("Client: %v, %v", cl, err)
	}
	if cl, err := c.ClientFor(config.Credentials{CloudName: "x", APIKey: "k", APISecret: "s"}); cl != nil || !errors.Is(err, sealed) {
		t.Errorf("ClientFor: %v, %v", cl, err)
	}
	if _, err := c.AccountCredentials(); !errors.Is(err, sealed) {
		t.Errorf("AccountCredentials: %v", err)
	}
	if cl, err := c.AccountClient(); cl != nil || !errors.Is(err, sealed) {
		t.Errorf("AccountClient: %v, %v", cl, err)
	}
	for _, s := range *declared {
		if strings.Contains(s, lazySecret) {
			t.Errorf("a sealed context read and declared the environment's secret")
		}
	}
	c.Seal(nil)
	if _, err := c.Credentials(); err == nil {
		t.Error("Seal(nil): Credentials succeeded")
	}
	var nilCtx *Context
	nilCtx.Seal(sealed) // no panic
}
