package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/welcome"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain/keychaintest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private/privatetest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/style"
)

// The usage line on the welcome screen of bare `cld`: looked up within
// welcome.UsageBudget through the run's client, cached per cloud for an hour under the user
// cache directory, and never an error, a warning or a prompt.

// usageNow is the fake clock of these tests.
var usageNow = time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)

// usageHost is the API host of the test address; it must never reach the cache.
const usageHost = "https://usage-host.example"

// usageURL is the test address: the dummy key pair on usageHost.
const usageURL = testCloudURL + "?upload_prefix=" + usageHost

// usageBody is the recorded usage answer.
func usageBody(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "recordings", "api", "get-usage.json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// recordedUsageLine is the usage line for the recorded answer.
const recordedUsageLine = "Free plan · 0.01 of 25 credits used (0.04%)"

// usageSetup is one run of bare `cld` for the usage tests.
type usageSetup struct {
	env  map[string]string
	api  *fakeAPI
	kc   *keychaintest.Fake
	args []string
	// stdinTTY and stdoutTTY default to true; set off to leave the gate.
	offTTY bool
	width  int
	// goos, when set, is the platform whose cache directory rule the run follows.
	goos string
	// kcCalls records the keychain calls of the last run, with their deadlines.
	kcCalls *deadlineStore
	// read records every environment variable the run looked up.
	mu   sync.Mutex
	read map[string]bool
}

// newUsageSetup is a connected run (CLOUDINARY_URL) on a terminal with its own cache
// directory, a fake API answering the recorded usage, and a keychain that fails the test if
// called.
func newUsageSetup(t *testing.T) *usageSetup {
	t.Helper()
	body := usageBody(t)
	return &usageSetup{
		env: map[string]string{
			// Each platform's cache variable, so the run has a cache directory on any of them;
			// cachePath asks runctx where it is.
			"XDG_CACHE_HOME":  t.TempDir(),
			"HOME":            t.TempDir(),
			"LocalAppData":    t.TempDir(),
			"CLOUDINARY_HOME": t.TempDir(),
			"LANG":            "en_US.UTF-8",
			// Windows Terminal, so the screen is drawn the same (Unicode, colour) whichever
			// platform's rules the run follows (the escape-sequence probe answers yes).
			"WT_SESSION":     "test",
			"CLOUDINARY_URL": usageURL,
		},
		api: &fakeAPI{respond: func(req *http.Request) (*http.Response, error) {
			return jsonResponse(req, 200, body), nil
		}},
		kc:    keychaintest.New().FailIfCalled(t),
		width: 80,
		read:  map[string]bool{},
	}
}

// cachePath is the usage cache of s.
func (s *usageSetup) cachePath() string {
	dir := runctx.UserCacheDir(s.goosName(), func(k string) string { return s.env[k] })
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "cld", "welcome", "usage.json")
}

// goosName is the platform whose rules the run follows: s.goos, else this machine's.
func (s *usageSetup) goosName() string {
	if s.goos != "" {
		return s.goos
	}
	return runtime.GOOS
}

// readCacheEnv reports whether the run looked up a variable the cache directory comes from.
func (s *usageSetup) readCacheEnv() bool {
	for _, k := range runctx.CacheDirEnv(s.goosName()) {
		if s.readEnv(k) {
			return true
		}
	}
	return false
}

// dropCacheDir removes every variable a cache directory could come from.
func (s *usageSetup) dropCacheDir() {
	for _, goos := range []string{"linux", "darwin", "windows"} {
		for _, k := range runctx.CacheDirEnv(goos) {
			delete(s.env, k)
		}
	}
}

// run runs s and returns the result and how long it took.
func (s *usageSetup) run(t *testing.T) (result, time.Duration) {
	t.Helper()
	rc, _, _ := runctx.NewTest("", s.env)
	lookup := rc.LookupEnv
	rc.LookupEnv = func(k string) (string, bool) {
		s.mu.Lock()
		s.read[k] = true
		s.mu.Unlock()
		return lookup(k)
	}
	tty := !s.offTTY
	rc.StdinIsTerminal, rc.StdoutIsTerminal, rc.StderrIsTerminal = tty, tty, tty
	rc.HTTP = s.api
	rc.GOOS = s.goos
	rc.EnableVirtualTerminal = func() bool { return true }
	rc.EnableStderrVirtualTerminal = func() bool { return true }
	rc.Now = func() time.Time { return usageNow }
	rc.Sleep = func(context.Context, time.Duration) error {
		t.Error("the usage lookup waited")
		return nil
	}
	s.kcCalls = &deadlineStore{Store: s.kc}
	rc.Keychain = s.kcCalls
	rc.KeychainAvailable = func() bool { return true }
	w := s.width
	rc.TerminalWidth = func() (int, bool) { return w, true }
	start := time.Now()
	r := runWith(context.Background(), rc, s.args)
	return r, time.Since(start)
}

// deadlineStore is the run's keychain, recording when each call came and the deadline of the
// context it came with.
type deadlineStore struct {
	keychain.Store
	mu    sync.Mutex
	calls []deadlineCall
}

// deadlineCall is one call: when it came, and its context's deadline (ok false: none).
type deadlineCall struct {
	at, deadline time.Time
	ok           bool
}

func (d *deadlineStore) note(ctx context.Context) {
	dl, ok := ctx.Deadline()
	d.mu.Lock()
	d.calls = append(d.calls, deadlineCall{at: time.Now(), deadline: dl, ok: ok})
	d.mu.Unlock()
}

func (d *deadlineStore) Get(ctx context.Context, name string) (string, error) {
	d.note(ctx)
	return d.Store.Get(ctx, name)
}

func (d *deadlineStore) Set(ctx context.Context, name, secret string) error {
	d.note(ctx)
	return d.Store.Set(ctx, name, secret)
}

func (d *deadlineStore) Delete(ctx context.Context, name string) error {
	d.note(ctx)
	return d.Store.Delete(ctx, name)
}

// expectWithinBudget checks what UsageBudget promises, independently of how fast this machine
// is: every request and keychain call of the lookup carries a deadline, and that deadline is at
// most UsageBudget after the call came (the lookup starts its one budget before its first call,
// so a deadline any later would mean a longer budget, or none). With the fake answering at
// once, the rate-limit wait failing the test (rc.Sleep) and the request count, this shows the
// lookup can neither wait past its budget nor wait for nothing. It does not time the run: a
// run measured by the wall clock fails whenever the machine stalls (a 1.5 s pause of the test
// process gave "took 1.5s" in cases that make no request at all), which is not what the budget
// bounds.
func (s *usageSetup) expectWithinBudget(t *testing.T, where string) {
	t.Helper()
	at := s.api.sentAt()
	for i, req := range s.api.requests() {
		dl, ok := req.Context().Deadline()
		switch {
		case !ok:
			t.Errorf("%s: request %d has no deadline", where, i+1)
		case dl.After(at[i].Add(welcome.UsageBudget)):
			t.Errorf("%s: request %d's deadline is %v after it was sent, beyond the budget %v", where, i+1, dl.Sub(at[i]), welcome.UsageBudget)
		}
	}
	s.kcCalls.mu.Lock()
	defer s.kcCalls.mu.Unlock()
	for i, c := range s.kcCalls.calls {
		switch {
		case !c.ok:
			t.Errorf("%s: keychain call %d has no deadline", where, i+1)
		case c.deadline.After(c.at.Add(welcome.UsageBudget)):
			t.Errorf("%s: keychain call %d's deadline is %v after it came, beyond the budget %v", where, i+1, c.deadline.Sub(c.at), welcome.UsageBudget)
		}
	}
}

// hangBound catches a run that hangs instead of stopping at its budget: far above the budget,
// so a loaded machine (the race detector, parallel packages) never trips it, which a tight
// wall-clock bound did on a macOS runner (1.29 s for a lookup the fake answered at once).
const hangBound = welcome.UsageBudget + 10*time.Second

// readEnv reports whether the run looked up k.
func (s *usageSetup) readEnv(k string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.read[k]
}

// writeCache writes a cache with one answer for cloud, fetched age ago.
func (s *usageSetup) writeCache(t *testing.T, cloud, plan string, age time.Duration) {
	t.Helper()
	doc := fmt.Sprintf(`{"version":1,"clouds":{%q:{"plan":%q,"credits_used":3,"credits_limit":25,"fetched_at":%q}}}`,
		cloud, plan, usageNow.Add(-age).Format(time.RFC3339))
	s.writeCacheBytes(t, doc)
}

// writeCacheBytes writes the cache file as an earlier run of cld left it: in a folder cld made
// (private.MkdirAll, so private on every system, as expectCacheClean checks).
func (s *usageSetup) writeCacheBytes(t *testing.T, doc string) {
	t.Helper()
	if err := private.MkdirAll(filepath.Dir(s.cachePath())); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.cachePath(), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
}

// usageOf is the usage line of a welcome screen, "" when it has none: the line after the
// header.
func usageOf(t *testing.T, stdout string) string {
	t.Helper()
	lines := strings.Split(stdout, "\n")
	for i, l := range lines {
		if strings.Contains(l, "Cloudinary CLI") {
			return strings.TrimSpace(style.Strip(lines[i+1]))
		}
	}
	t.Fatalf("no welcome screen:\n%s", stdout)
	return ""
}

// expectQuiet fails unless r is a welcome screen with exit 0 and nothing on stderr.
func expectQuiet(t *testing.T, where string, r result) {
	t.Helper()
	if r.code != 0 || r.stderr != "" || !strings.Contains(r.stdout, "cld learn for agents") {
		t.Errorf("%s: exit %d, stderr %q, stdout\n%s", where, r.code, r.stderr, r.stdout)
	}
}

// TestWelcomeUsageFetch: with no cache, one GET /v1_1/<cloud>/usage through the run's client
// (basic auth, the API host of the address, attribution) gives the usage line, and the answer
// is cached: 0600, holding no key, secret or address.
func TestWelcomeUsageFetch(t *testing.T) {
	t.Parallel()
	s := newUsageSetup(t)
	s.env["CLD_AGENT_REFERRAL"] = `source="welcome-test"`
	r, _ := s.run(t)
	expectQuiet(t, "fetch", r)
	if got := usageOf(t, r.stdout); got != recordedUsageLine {
		t.Errorf("usage line %q, want %q", got, recordedUsageLine)
	}
	reqs := s.api.requests()
	if len(reqs) != 1 {
		t.Fatalf("%d requests", len(reqs))
	}
	q := reqs[0]
	if q.Method != http.MethodGet || q.URL.Path != "/v1_1/demo/usage" || q.URL.Host != "usage-host.example" {
		t.Errorf("request %s %s", q.Method, q.URL)
	}
	if want := "Basic " + base64.StdEncoding.EncodeToString([]byte(testAPIKey+":"+testAPISecret)); q.Header.Get("Authorization") != want {
		t.Errorf("Authorization %q", q.Header.Get("Authorization"))
	}
	if q.Header.Get("User-Agent") == "" || q.Header.Get("X-Cld-Agent-Referral") == "" {
		t.Errorf("no attribution: %v", q.Header)
	}
	expectCacheClean(t, s.cachePath())
	var f struct {
		Clouds map[string]struct {
			Plan      string    `json:"plan"`
			FetchedAt time.Time `json:"fetched_at"`
		} `json:"clouds"`
	}
	b, _ := os.ReadFile(s.cachePath())
	if json.Unmarshal(b, &f) != nil || f.Clouds["demo"].Plan != "Free" || !f.Clouds["demo"].FetchedAt.Equal(usageNow) {
		t.Errorf("cache %s", b)
	}
}

// expectCacheClean checks the cache file at path: mode 0600 in a 0700 folder, and none of the
// key, secret, address or API host in its bytes.
func expectCacheClean(t *testing.T, path string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("no cache: %v", err)
	}
	privatetest.File(t, path)
	privatetest.Dir(t, filepath.Dir(path))
	basic := base64.StdEncoding.EncodeToString([]byte(testAPIKey + ":" + testAPISecret))
	for _, bad := range []string{testAPIKey, testAPISecret, basic, "cloudinary://", usageHost, "usage-host", "kc-secret"} {
		if bytes.Contains(b, []byte(bad)) {
			t.Errorf("%q in the cache: %s", bad, b)
		}
	}
}

// TestWelcomeUsageCachePerPlatform: the cache is where the run's platform keeps user caches
// (macOS: $HOME/Library/Caches, Windows: %LocalAppData%, others: $XDG_CACHE_HOME), never in the
// directory another platform would use: the first run fetches and writes it there, the second
// reads it with no request. Each platform's rule runs on this machine.
func TestWelcomeUsageCachePerPlatform(t *testing.T) {
	t.Parallel()
	for _, goos := range []string{"linux", "darwin", "windows"} {
		t.Run(goos, func(t *testing.T) {
			s := newUsageSetup(t)
			s.goos = goos
			want := map[string]string{
				"linux":   filepath.Join(s.env["XDG_CACHE_HOME"], "cld", "welcome", "usage.json"),
				"darwin":  filepath.Join(s.env["HOME"], "Library", "Caches", "cld", "welcome", "usage.json"),
				"windows": filepath.Join(s.env["LocalAppData"], "cld", "welcome", "usage.json"),
			}[goos]
			if s.cachePath() != want {
				t.Fatalf("cachePath %q, want %q", s.cachePath(), want)
			}
			for i := range 2 {
				r, _ := s.run(t)
				if got := usageOf(t, r.stdout); got != recordedUsageLine {
					t.Errorf("run %d: usage line %q", i+1, got)
				}
			}
			if n := len(s.api.requests()); n != 1 {
				t.Errorf("%d requests, want 1 (the second run reads the cache)", n)
			}
			if _, err := os.Stat(want); err != nil {
				t.Errorf("no cache at %s: %v", want, err)
			}
			for other, dir := range map[string]string{"linux": s.env["XDG_CACHE_HOME"], "darwin": s.env["HOME"], "windows": s.env["LocalAppData"]} {
				if other == goos {
					continue
				}
				if ents, _ := os.ReadDir(dir); len(ents) != 0 {
					t.Errorf("%s's cache directory %s was written: %v", other, dir, ents)
				}
			}
		})
	}
}

// TestWelcomeUsageFreshCache: a cached answer under an hour old is used with no request and no
// keychain call, even for a configuration saved in the keychain.
func TestWelcomeUsageFreshCache(t *testing.T) {
	t.Parallel()
	s := newUsageSetup(t)
	delete(s.env, "CLOUDINARY_URL")
	writeKeychainProfile(t, s.env["CLOUDINARY_HOME"])
	s.writeCache(t, "kc-cloud", "Plus", 59*time.Minute)
	before, _ := os.ReadFile(s.cachePath())
	r, _ := s.run(t)
	expectQuiet(t, "fresh cache", r)
	if got := usageOf(t, r.stdout); got != "Plus plan · 3 of 25 credits used (12%)" {
		t.Errorf("usage line %q", got)
	}
	if n := len(s.api.requests()); n != 0 {
		t.Errorf("%d requests", n)
	}
	if after, _ := os.ReadFile(s.cachePath()); !bytes.Equal(before, after) {
		t.Errorf("the cache was rewritten: %s", after)
	}
}

// writeKeychainProfile saves the default configuration kc, cloud kc-cloud, with its secret in
// the keychain.
func writeKeychainProfile(t *testing.T, home string) {
	t.Helper()
	doc := `{"version": 1, "default": "kc", "profiles": {"kc": {"address": "cloudinary://` + testAPIKey +
		`@kc-cloud?upload_prefix=` + usageHost + `", "store": "keychain"}}}`
	if err := os.WriteFile(filepath.Join(home, "cld-profiles.json"), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestWelcomeUsageStaleCache: a cached answer an hour old or more is fetched again and the
// cache rewritten; a cached answer for another cloud is kept.
func TestWelcomeUsageStaleCache(t *testing.T) {
	t.Parallel()
	for _, age := range []time.Duration{time.Hour, 30 * 24 * time.Hour, -time.Minute} {
		s := newUsageSetup(t)
		s.writeCacheBytes(t, fmt.Sprintf(`{"version":1,"clouds":{"demo":{"plan":"Old","fetched_at":%q},"other":{"plan":"Kept","fetched_at":%q}}}`,
			usageNow.Add(-age).Format(time.RFC3339), usageNow.Format(time.RFC3339)))
		r, _ := s.run(t)
		expectQuiet(t, "stale cache", r)
		if got := usageOf(t, r.stdout); got != recordedUsageLine {
			t.Errorf("age %v: usage line %q", age, got)
		}
		if n := len(s.api.requests()); n != 1 {
			t.Errorf("age %v: %d requests", age, n)
		}
		b, _ := os.ReadFile(s.cachePath())
		if !strings.Contains(string(b), `"plan":"Free"`) || !strings.Contains(string(b), `"plan":"Kept"`) || strings.Contains(string(b), "Old") {
			t.Errorf("age %v: cache %s", age, b)
		}
		expectCacheClean(t, s.cachePath())
	}
}

// TestWelcomeUsageKeychain: a configuration saved in the keychain reads its secret once, within
// the run's shared keychain deadline, and sends it as basic auth; the secret never reaches the
// screen or the cache.
func TestWelcomeUsageKeychain(t *testing.T) {
	t.Parallel()
	const secret = "kc-secret-for-welcome-0001"
	s := newUsageSetup(t)
	delete(s.env, "CLOUDINARY_URL")
	writeKeychainProfile(t, s.env["CLOUDINARY_HOME"])
	s.kc = keychaintest.New()
	s.kc.Put(kcAccount(s.env["CLOUDINARY_HOME"], "kc"), secret)
	r, _ := s.run(t)
	expectQuiet(t, "keychain", r)
	if got := usageOf(t, r.stdout); got != recordedUsageLine {
		t.Errorf("usage line %q", got)
	}
	if s.kc.Calls() != 1 {
		t.Errorf("%d keychain calls", s.kc.Calls())
	}
	reqs := s.api.requests()
	if len(reqs) != 1 || reqs[0].URL.Path != "/v1_1/kc-cloud/usage" ||
		reqs[0].Header.Get("Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte(testAPIKey+":"+secret)) {
		t.Fatalf("requests %v", reqs)
	}
	if strings.Contains(r.stdout, secret) {
		t.Error("the secret is on the screen")
	}
	expectCacheClean(t, s.cachePath())
	if b, _ := os.ReadFile(s.cachePath()); bytes.Contains(b, []byte(secret)) {
		t.Error("the secret is in the cache")
	}
}

// TestWelcomeUsageTimeout: a server that does not answer gives no usage line, and the screen
// still comes: the elapsed time is checked only against a generous bound that catches a hang.
// The budget is the real one: the sender waits on the request's context, so no sleep is
// involved.
func TestWelcomeUsageTimeout(t *testing.T) {
	t.Parallel()
	for _, keychainToo := range []bool{false, true} {
		s := newUsageSetup(t)
		s.api.respond = func(req *http.Request) (*http.Response, error) {
			<-req.Context().Done()
			return nil, req.Context().Err()
		}
		if keychainToo {
			// A keychain that never answers: the one budget covers it, and no request follows.
			delete(s.env, "CLOUDINARY_URL")
			writeKeychainProfile(t, s.env["CLOUDINARY_HOME"])
			s.kc = keychaintest.New().Hang()
		}
		r, took := s.run(t)
		expectQuiet(t, "timeout", r)
		if got := usageOf(t, r.stdout); got != "" {
			t.Errorf("usage line %q after a timeout", got)
		}
		// The bound only catches a hang: on a loaded machine with the race detector the run
		// takes well over the budget before the context's deadline is even noticed, and a tight
		// margin failed there. That the lookup stops at the budget is shown by the empty usage
		// line and by the request and keychain counts.
		if took > hangBound {
			t.Errorf("keychain %v: took %v, budget %v", keychainToo, took, welcome.UsageBudget)
		}
		s.expectWithinBudget(t, fmt.Sprintf("timeout, keychain %v", keychainToo))
		if keychainToo && (len(s.api.requests()) != 0 || s.kc.Calls() != 1) {
			t.Errorf("after a silent keychain: %d requests, %d keychain calls", len(s.api.requests()), s.kc.Calls())
		}
	}
}

// TestWelcomeUsageFailures: every failure is no usage line, nothing on stderr and exit 0; with
// an older cached answer, that answer is shown marked with its age. A rate limit is not waited
// out and nothing is sent twice.
func TestWelcomeUsageFailures(t *testing.T) {
	t.Parallel()
	answer := func(status int, body string, h http.Header) func(*http.Request) (*http.Response, error) {
		return func(req *http.Request) (*http.Response, error) {
			resp := jsonResponse(req, status, body)
			for k, v := range h {
				resp.Header[k] = v
			}
			return resp, nil
		}
	}
	for _, tt := range []struct {
		name    string
		respond func(*http.Request) (*http.Response, error)
		setup   func(t *testing.T, s *usageSetup)
		sent    int // requests expected
		// noCloud: no credentials resolve, so there is no cloud and no cached answer to show.
		noCloud bool
	}{
		{"refused 401", answer(401, `{"error":{"message":"Invalid api_key `+testAPIKey+`"}}`, nil), nil, 1, false},
		{"forbidden 403", answer(403, `{"error":{"message":"no"}}`, nil), nil, 1, false},
		{"not found", answer(404, `{"error":{"message":"no"}}`, nil), nil, 1, false},
		{"server error", answer(500, `oops`, nil), nil, 1, false},
		{"rate limited 429", answer(429, `{"error":{"message":"Rate Limit Exceeded"}}`, http.Header{"Retry-After": {"1"}}), nil, 1, false},
		{"rate limited 420", answer(420, `{}`, http.Header{"Retry-After": {"0"}}), nil, 1, false},
		{"not JSON", answer(200, `<html>proxy</html>`, nil), nil, 1, false},
		{"nothing usable", answer(200, `{"plan":"","credits":{"usage":"x"}}`, nil), nil, 1, false},
		{"network", func(*http.Request) (*http.Response, error) { return nil, errors.New("connection refused") }, nil, 1, false},
		{"no credentials", nil, func(_ *testing.T, s *usageSetup) { delete(s.env, "CLOUDINARY_URL") }, 0, true},
		{"old CLI OAuth entry", nil, func(t *testing.T, s *usageSetup) {
			delete(s.env, "CLOUDINARY_URL")
			writeFile(t, filepath.Join(s.env["CLOUDINARY_HOME"], "config.json"),
				`{"browser": "cloudinary://oauth-cloud?oauth_token=tok`+testAPISecret+`", "__default__": "browser"}`)
		}, 0, true},
		{"broken profiles file", nil, func(t *testing.T, s *usageSetup) {
			writeFile(t, filepath.Join(s.env["CLOUDINARY_HOME"], "cld-profiles.json"), `{"version": 1, "default": `)
		}, 0, true},
		{"keychain has no secret", nil, func(t *testing.T, s *usageSetup) {
			delete(s.env, "CLOUDINARY_URL")
			writeKeychainProfile(t, s.env["CLOUDINARY_HOME"])
			s.kc = keychaintest.New()
		}, 0, false},
		{"keychain fails", nil, func(t *testing.T, s *usageSetup) {
			delete(s.env, "CLOUDINARY_URL")
			writeKeychainProfile(t, s.env["CLOUDINARY_HOME"])
			s.kc = keychaintest.New().FailWith(keychain.ErrUnavailable)
		}, 0, false},
		{"keychain hostile", nil, func(t *testing.T, s *usageSetup) {
			delete(s.env, "CLOUDINARY_URL")
			writeKeychainProfile(t, s.env["CLOUDINARY_HOME"])
			s.kc = keychaintest.New().Hostile()
			s.kc.Put(kcAccount(s.env["CLOUDINARY_HOME"], "kc"), "hostile-secret-0001")
		}, 0, false},
	} {
		for _, withCache := range []bool{false, true} {
			where := fmt.Sprintf("%s (cache %v)", tt.name, withCache)
			s := newUsageSetup(t)
			if tt.respond != nil {
				s.api.respond = tt.respond
			}
			if tt.setup != nil {
				tt.setup(t, s)
			}
			cloud := "demo"
			if strings.HasPrefix(tt.name, "keychain") {
				cloud = "kc-cloud"
			}
			if withCache {
				s.writeCache(t, cloud, "Plus", 3*time.Hour+5*time.Minute)
			}
			r, took := s.run(t)
			expectQuiet(t, where, r)
			want := ""
			if withCache && !tt.noCloud {
				want = "Plus plan · 3 of 25 credits used (12%) (as of 3 hours ago)"
			}
			if got := usageOf(t, r.stdout); got != want {
				t.Errorf("%s: usage line %q, want %q", where, got, want)
			}
			if n := len(s.api.requests()); n != tt.sent {
				t.Errorf("%s: %d requests, want %d", where, n, tt.sent)
			}
			s.expectWithinBudget(t, where)
			if took > hangBound {
				t.Errorf("%s: took %v: a hang", where, took)
			}
		}
	}
}

func writeFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestWelcomeUsageOptOut: CLD_NO_USAGE (any non-empty value) makes no request, no keychain call,
// and reads no cache: the cache directory is not even looked up. Empty is not set.
func TestWelcomeUsageOptOut(t *testing.T) {
	t.Parallel()
	for _, v := range []string{"1", "yes", "0"} {
		s := newUsageSetup(t)
		s.env["CLD_NO_USAGE"] = v
		s.writeCache(t, "demo", "Plus", time.Minute)
		r, _ := s.run(t)
		expectQuiet(t, "CLD_NO_USAGE="+v, r)
		if got := usageOf(t, r.stdout); got != "" {
			t.Errorf("CLD_NO_USAGE=%s: usage line %q", v, got)
		}
		if n := len(s.api.requests()); n != 0 {
			t.Errorf("CLD_NO_USAGE=%s: %d requests", v, n)
		}
		if s.readCacheEnv() {
			t.Errorf("CLD_NO_USAGE=%s: the cache directory was looked up", v)
		}
	}
	s := newUsageSetup(t)
	s.env["CLD_NO_USAGE"] = ""
	r, _ := s.run(t)
	if got := usageOf(t, r.stdout); got != recordedUsageLine {
		t.Errorf("empty CLD_NO_USAGE: usage line %q", got)
	}
}

// TestWelcomeUsageNoCacheDir: with no user cache directory, the answer is fetched each time and
// nothing is written.
func TestWelcomeUsageNoCacheDir(t *testing.T) {
	t.Parallel()
	s := newUsageSetup(t)
	s.dropCacheDir()
	home := s.env["CLOUDINARY_HOME"]
	before := snapshot(t, home)
	for range 2 {
		r, _ := s.run(t)
		if got := usageOf(t, r.stdout); got != recordedUsageLine {
			t.Errorf("usage line %q", got)
		}
	}
	if n := len(s.api.requests()); n != 2 {
		t.Errorf("%d requests", n)
	}
	if after := snapshot(t, home); !mapsEqual(before, after) {
		t.Errorf("files written: %v", after)
	}
}

// TestWelcomeUsageCorruptCache: a malformed cache is ignored and overwritten.
func TestWelcomeUsageCorruptCache(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"{", "null", `{"version":1,"clouds":{"demo":"x"}}`, `{"version":1,"clouds":{"demo":{"plan":"\u001b[2J","fetched_at":"never"}}}`, "\x00\xff"} {
		s := newUsageSetup(t)
		s.writeCacheBytes(t, bad)
		r, _ := s.run(t)
		expectQuiet(t, "corrupt "+bad, r)
		if got := usageOf(t, r.stdout); got != recordedUsageLine {
			t.Errorf("%q: usage line %q", bad, got)
		}
		if n := len(s.api.requests()); n != 1 {
			t.Errorf("%q: %d requests", bad, n)
		}
		expectCacheClean(t, s.cachePath())
		if b, _ := os.ReadFile(s.cachePath()); !json.Valid(b) || !strings.Contains(string(b), `"plan":"Free"`) {
			t.Errorf("%q: not overwritten: %s", bad, b)
		}
	}
}

// TestWelcomeUsageOffGate: off the gate (piped, CI, TERM=dumb, a narrow terminal, any argument)
// a connected run with a stale cache and a keychain configuration makes no request, no keychain
// call, reads and writes no cache (neither CLD_NO_USAGE nor the cache directory is looked up),
// and root help is byte for byte what it was.
func TestWelcomeUsageOffGate(t *testing.T) {
	t.Parallel()
	rootHelp := readGolden(t, "help/root.golden")
	type off struct {
		name   string
		args   []string
		env    map[string]string
		offTTY bool
		width  int
	}
	for _, o := range []off{
		{name: "piped", offTTY: true},
		{name: "CI=true", env: map[string]string{"CI": "true"}},
		{name: "CI=1", env: map[string]string{"CI": "1"}},
		{name: "TERM=dumb", env: map[string]string{"TERM": "dumb"}},
		{name: "narrow", width: 59},
		{name: "--help", args: []string{"--help"}},
		{name: "--no-input", args: []string{"--no-input"}},
		{name: "--json", args: []string{"--json"}},
		{name: "--version", args: []string{"--version"}},
		{name: "ls --help", args: []string{"ls", "--help"}},
	} {
		for _, kc := range []bool{false, true} {
			where := fmt.Sprintf("%s (keychain %v)", o.name, kc)
			s := newUsageSetup(t)
			if kc {
				delete(s.env, "CLOUDINARY_URL")
				writeKeychainProfile(t, s.env["CLOUDINARY_HOME"])
			}
			for k, v := range o.env {
				s.env[k] = v
			}
			s.args, s.offTTY = o.args, o.offTTY
			if o.width != 0 {
				s.width = o.width
			}
			s.writeCache(t, "demo", "Plus", 2*time.Hour)
			before, _ := os.ReadFile(s.cachePath())
			r, _ := s.run(t)
			if n := len(s.api.requests()); n != 0 {
				t.Errorf("%s: %d requests", where, n)
			}
			if s.readEnv("CLD_NO_USAGE") {
				t.Errorf("%s: CLD_NO_USAGE was looked up", where)
			}
			if s.readCacheEnv() {
				t.Errorf("%s: the cache directory was looked up", where)
			}
			if after, _ := os.ReadFile(s.cachePath()); !bytes.Equal(before, after) {
				t.Errorf("%s: the cache changed", where)
			}
			if ents, _ := os.ReadDir(filepath.Dir(s.cachePath())); len(ents) != 1 {
				t.Errorf("%s: cache folder holds %v", where, ents)
			}
			if len(o.args) == 0 || o.args[0] == "--help" || o.args[0] == "--no-input" {
				if unstyled(r).stdout != rootHelp || r.code != 0 {
					t.Errorf("%s: not root help:\n%s", where, r.stdout)
				}
			}
		}
	}
}

// TestWelcomeUsageScreenNeverShowsSecrets: whatever the server answers, the screen holds no key,
// secret or address, and no escape byte with NO_COLOR.
func TestWelcomeUsageScreenNeverShowsSecrets(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		`{"plan":"` + testAPISecret + `"}`,
		`{"plan":"cloudinary://` + testAPIKey + `:` + testAPISecret + `@demo"}`,
		`{"plan":"key ` + testAPIKey + `"}`,
		`{"plan":"\u001b[31mred\u001b]0;title\u0007"}`,
	} {
		s := newUsageSetup(t)
		s.env["NO_COLOR"] = "1"
		s.api.respond = func(req *http.Request) (*http.Response, error) { return jsonResponse(req, 200, body), nil }
		r, _ := s.run(t)
		expectQuiet(t, body, r)
		for _, bad := range []string{testAPIKey, testAPISecret, "cloudinary://", usageHost, "\x1b", "\x07"} {
			if strings.Contains(r.stdout, bad) {
				t.Errorf("%s: %q on the screen:\n%s", body, bad, r.stdout)
			}
		}
		for _, l := range strings.Split(r.stdout, "\n") {
			if n := len([]rune(l)); n > 80 {
				t.Errorf("%s: a line of %d columns", body, n)
			}
		}
	}
}

// TestWelcomeUsageCacheWriters: processes writing the cache at once never leave it torn: every
// read of it, during and after, is a whole cache file.
func TestWelcomeUsageCacheWriters(t *testing.T) {
	if os.Getenv("CLD_TEST_USAGE_WRITER") != "" {
		return // the writer's own run of this test; see TestWelcomeUsageCacheWriter
	}
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "cld", "welcome", "usage.json")
	var cmds []*exec.Cmd
	for i := range 3 {
		cmd := exec.Command(os.Args[0], "-test.run=^TestWelcomeUsageCacheWriter$", "-test.count=1") //nolint:gosec // the test binary
		cmd.Env = append(os.Environ(), "CLD_TEST_USAGE_WRITER="+path, fmt.Sprintf("CLD_TEST_USAGE_CLOUD=w%d", i))
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmds = append(cmds, cmd)
		t.Cleanup(func() {
			if t.Failed() {
				t.Log(out.String())
			}
		})
	}
	done := make(chan error, len(cmds))
	for _, c := range cmds {
		go func() { done <- c.Wait() }()
	}
	reads := 0
	for finished := 0; finished < len(cmds); {
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("writer: %v", err)
			}
			finished++
		default:
			if b, err := os.ReadFile(path); err == nil {
				reads++
				if !json.Valid(b) {
					t.Fatalf("a torn cache file: %q", b)
				}
			}
		}
	}
	b, err := os.ReadFile(path)
	if err != nil || !json.Valid(b) || !strings.Contains(string(b), `"version":1`) {
		t.Fatalf("final cache %q, %v", b, err)
	}
	if ents, _ := os.ReadDir(filepath.Dir(path)); len(ents) != 1 {
		t.Errorf("temporary files left: %v", ents)
	}
	t.Logf("%d reads during the writes", reads)
}

// TestWelcomeUsageCacheWriter is one writer process of TestWelcomeUsageCacheWriters: it looks up
// usage 200 times with a clock an hour apart each time, so each lookup fetches and rewrites
// the cache.
func TestWelcomeUsageCacheWriter(t *testing.T) {
	path := os.Getenv("CLD_TEST_USAGE_WRITER")
	if path == "" {
		t.Skip("run only as a writer process by TestWelcomeUsageCacheWriters")
	}
	cloud := os.Getenv("CLD_TEST_USAGE_CLOUD")
	rc, _, _ := runctx.NewTest("", nil)
	rc.HTTP = &fakeAPI{respond: func(req *http.Request) (*http.Response, error) {
		return jsonResponse(req, 200, `{"plan":"Free","credits":{"usage":1,"limit":25}}`), nil
	}}
	now := usageNow
	rc.Now = func() time.Time { return now }
	creds, err := rc.CredentialsWithoutSecret()
	_ = err // no credentials in the environment; set them directly
	creds.CloudName, creds.APIKey, creds.APISecret, creds.APIHost = cloud, testAPIKey, testAPISecret, usageHost
	for range 200 {
		now = now.Add(time.Hour)
		if u := welcome.LookupUsage(rc, creds, path, welcome.UsageBudget); u == nil || u.Stale {
			t.Fatalf("lookup: %+v", u)
		}
	}
}
