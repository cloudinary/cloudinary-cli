package transport

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
)

// These tests use real sockets on localhost only.

func localClient(t *testing.T, host string) *Client {
	t.Helper()
	creds := testCreds()
	creds.APIHost = host
	c, err := New(creds, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	c.UserAgent = testUA
	return c
}

// stalledServer never answers until the test ends or the client goes away.
func stalledServer(t *testing.T, arrived chan<- struct{}) *httptest.Server {
	t.Helper()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if arrived != nil {
			arrived <- struct{}{}
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) }) // runs first: lets the handler return before Close waits
	return srv
}

func TestTimeoutOnStalledServer(t *testing.T) {
	t.Parallel()
	srv := stalledServer(t, nil)
	c := localClient(t, srv.URL)
	_, err := c.Do(context.Background(), Request{Method: "GET", Path: "/x", Idempotent: true, Timeout: 100 * time.Millisecond})
	e := asCLIError(t, err, clierr.Timeout)
	if e.Message != "The request did not finish within 100ms." {
		t.Errorf("message %q", e.Message)
	}
}

func TestCancelledWhileWaiting(t *testing.T) {
	t.Parallel()
	arrived := make(chan struct{}, 1)
	srv := stalledServer(t, arrived)
	c := localClient(t, srv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-arrived // the request is in the server's hands: cancel now
		cancel()
	}()
	_, err := c.Do(ctx, Request{Method: "GET", Path: "/x", Idempotent: true, Timeout: -1})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	var e *clierr.Error
	if errors.As(err, &e) {
		t.Errorf("cancellation returned as %s", e.Code)
	}
}

func TestConnectionRefused(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.NotFoundHandler())
	addr := srv.URL
	srv.Close()
	c := localClient(t, addr)
	_, err := c.Do(context.Background(), Request{Method: "POST", Path: "/x", Write: true})
	_ = asCLIError(t, err, clierr.Network)
}

func TestRedirectNotFollowed(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	c := localClient(t, srv.URL)
	_, err := c.Do(context.Background(), Request{Method: "GET", Path: "/x"})
	e := asCLIError(t, err, clierr.API)
	mu.Lock()
	defer mu.Unlock()
	if e.HTTPStatus != http.StatusFound || hits != 1 {
		t.Errorf("status %d, hits %d", e.HTTPStatus, hits)
	}
}

func TestRealServerRoundTrip(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, secret, ok := r.BasicAuth()
		if !ok || key != testKey || secret != testSecret || r.Header.Get("User-Agent") != testUA {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"bad auth"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	t.Cleanup(srv.Close)
	c := localClient(t, srv.URL)
	resp, err := c.Do(context.Background(), Request{Method: "GET", Path: "/v1_1/democloud/ping"})
	if err != nil || string(resp.Body) != `{"status":"ok"}` || resp.Status != 200 {
		t.Errorf("resp %s, %v", resp.Body, err)
	}
}

// proxyServer answers as an HTTP proxy, recording the absolute URL it was asked for.
func proxyServer(t *testing.T) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Host+" "+r.URL.String())
		mu.Unlock()
		_, _ = w.Write([]byte(`{"via":"proxy"}`))
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

// The API host is a reserved .test name: the request can only succeed through the proxy, and
// no name is ever looked up.
const proxiedHost = "http://api.cloudinary.test"

func TestProxyFromEnvironment(t *testing.T) {
	// Not parallel: t.Setenv.
	for _, name := range []string{"HTTP_PROXY", "http_proxy"} {
		t.Run(name, func(t *testing.T) {
			proxy, seen := proxyServer(t)
			t.Setenv("HTTP_PROXY", "")
			t.Setenv("http_proxy", "")
			t.Setenv("NO_PROXY", "")
			t.Setenv("no_proxy", "")
			t.Setenv(name, proxy.URL)
			creds := testCreds()
			creds.APIHost = proxiedHost
			c, err := New(creds, os.Getenv)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := c.Do(context.Background(), Request{Method: "GET", Path: "/v1_1/democloud/ping"})
			if err != nil || string(resp.Body) != `{"via":"proxy"}` {
				t.Fatalf("resp %s, %v", resp.Body, err)
			}
			if got := seen(); len(got) != 1 || got[0] != "api.cloudinary.test http://api.cloudinary.test/v1_1/democloud/ping" {
				t.Errorf("proxy saw %q", got)
			}
		})
	}
}

func TestAPIProxyFromCredentials(t *testing.T) {
	t.Parallel()
	proxy, seen := proxyServer(t)
	creds := testCreds()
	creds.APIHost = proxiedHost
	creds.APIProxy = proxy.URL
	c, err := New(creds, func(k string) string {
		if k == "HTTP_PROXY" {
			return "http://127.0.0.1:1" // ignored: api_proxy wins
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Do(context.Background(), Request{Method: "GET", Path: "/p"}); err != nil {
		t.Fatal(err)
	}
	if got := seen(); len(got) != 1 {
		t.Errorf("proxy saw %q", got)
	}
}

func TestBadAPIProxy(t *testing.T) {
	t.Parallel()
	creds := testCreds()
	creds.APIProxy = "http://[bad"
	_, err := New(creds, nil)
	e := asCLIError(t, err, clierr.Usage)
	if e.Fix == "" {
		t.Error("no fix")
	}
}

func TestNewDefaults(t *testing.T) {
	t.Parallel()
	c, err := New(config.Credentials{APIHost: testHost}, func(k string) string {
		if k == "CLAUDECODE" {
			return "1"
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	if c.MaxWait != DefaultMaxWait || c.DefaultTimeout != DefaultTimeout || c.Referral != `surface="claude-code"` || c.UserAgent != UserAgent("dev") {
		t.Errorf("defaults %+v", c)
	}
}

func TestProxyFunc(t *testing.T) {
	t.Parallel()
	env := map[string]string{
		"HTTPS_PROXY": "secure-proxy.example:8443",
		"http_proxy":  "http://plain-proxy.example:3128",
		"NO_PROXY":    "internal.example, .corp.example, 10.0.0.0/8, 192.168.1.5, special.example:8080",
	}
	proxy, err := ProxyFunc(func(k string) string { return env[k] }, "")
	if err != nil {
		t.Fatal(err)
	}
	tests := map[string]string{
		"https://api.cloudinary.com/v1_1/x": "http://secure-proxy.example:8443",
		"http://api.cloudinary.com/v1_1/x":  "http://plain-proxy.example:3128",
		"https://localhost:8080/":           "",
		"https://127.0.0.1/":                "",
		"https://[::1]/":                    "",
		"https://internal.example/":         "",
		"https://a.internal.example/":       "",
		"https://notinternal.example/":      "http://secure-proxy.example:8443",
		"https://x.corp.example/":           "",
		"https://corp.example/":             "http://secure-proxy.example:8443", // ".corp.example": subdomains only
		"https://10.2.3.4/":                 "",
		"https://11.2.3.4/":                 "http://secure-proxy.example:8443",
		"https://192.168.1.5/":              "",
		"http://special.example:8080/":      "",
		"https://special.example/":          "http://secure-proxy.example:8443",
	}
	for raw, want := range tests {
		u, _ := url.Parse(raw)
		got, err := proxy(&http.Request{URL: u})
		if err != nil {
			t.Errorf("%s: %v", raw, err)
			continue
		}
		gotS := ""
		if got != nil {
			gotS = got.String()
		}
		if gotS != want {
			t.Errorf("proxy(%s) = %q, want %q", raw, gotS, want)
		}
	}

	all, _ := ProxyFunc(func(k string) string {
		return map[string]string{"HTTPS_PROXY": "http://p.example", "NO_PROXY": "*"}[k]
	}, "")
	u, _ := url.Parse("https://api.cloudinary.com/")
	if got, _ := all(&http.Request{URL: u}); got != nil {
		t.Errorf("NO_PROXY=* still proxied: %v", got)
	}

	none, _ := ProxyFunc(nil, "")
	if got, _ := none(&http.Request{URL: u}); got != nil {
		t.Errorf("no environment proxied: %v", got)
	}

	bad, _ := ProxyFunc(func(k string) string {
		return map[string]string{"HTTPS_PROXY": "http://[bad"}[k]
	}, "")
	if _, err := bad(&http.Request{URL: u}); err == nil {
		t.Error("bad proxy accepted")
	}
}

// TestNoProxyRules checks useProxy against the rules of golang.org/x/net/http/httpproxy (the
// copy vendored in the standard library), one table row per documented rule.
func TestNoProxyRules(t *testing.T) {
	t.Parallel()
	tests := []struct {
		noProxy, url string
		proxied      bool
	}{
		// A domain name matches that name and all subdomains.
		{"foo.com", "https://foo.com/", false},
		{"foo.com", "https://bar.foo.com/", false},
		{"foo.com", "https://barfoo.com/", true},
		// A leading "." matches subdomains only: ".y.com" matches x.y.com but not y.com.
		{".y.com", "https://x.y.com/", false},
		{".y.com", "https://y.com/", true},
		// "*." is the same as ".".
		{"*.y.com", "https://x.y.com/", false},
		{"*.y.com", "https://a.x.y.com/", false},
		{"*.y.com", "https://y.com/", true},
		// Only "*." is special: "*y.com" is an ordinary name that matches no real host.
		{"*y.com", "https://y.com/", true},
		// Names are compared in lower case, entries trimmed.
		{"  FOO.com ", "https://Bar.FOO.COM/", false},
		// A domain with a port matches only that port; the URL's port defaults by scheme.
		{"foo.com:8080", "https://foo.com:8080/", false},
		{"foo.com:8080", "https://foo.com/", true},
		{"foo.com:443", "https://foo.com/", false},
		{"foo.com:80", "http://foo.com/", false},
		{".y.com:8080", "https://x.y.com:8080/", false},
		{".y.com:8080", "https://x.y.com:9090/", true},
		// A domain entry never matches an IP address host.
		{"1.2.3", "https://1.2.3.4/", true},
		// An IP address matches that address, any port unless one is given.
		{"1.2.3.4", "https://1.2.3.4/", false},
		{"1.2.3.4", "https://1.2.3.4:8443/", false},
		{"1.2.3.4", "https://1.2.3.5/", true},
		{"1.2.3.4:80", "http://1.2.3.4/", false},
		{"1.2.3.4:80", "https://1.2.3.4/", true},
		// IPv6: bare, or bracketed with a port; a bracketed address with no port is not an IP
		// entry and matches nothing.
		{"2001:db8::1", "https://[2001:db8::1]/", false},
		{"2001:db8::1", "https://[2001:db8::1]:8443/", false},
		{"[2001:db8::1]:443", "https://[2001:db8::1]/", false},
		{"[2001:db8::1]:443", "https://[2001:db8::1]:8443/", true},
		{"[2001:db8::1]", "https://[2001:db8::1]/", true},
		// CIDR ranges, IPv4 and IPv6, any port; they never match a name.
		{"10.0.0.0/8", "https://10.1.2.3:9999/", false},
		{"10.0.0.0/8", "https://11.1.2.3/", true},
		{"2001:db8::/32", "https://[2001:db8:1::5]/", false},
		{"10.0.0.0/8", "https://ten.example/", true},
		// "*" matches everything, wherever it is in the list.
		{"foo.com, *", "https://example.org/", false},
		// An entry with no host is ignored; empty entries are skipped.
		{":443", "https://example.org/", true},
		{",,", "https://example.org/", true},
		// localhost and loopback are never proxied, whatever NO_PROXY says.
		{"", "https://localhost/", false},
		{"", "https://127.0.0.2/", false},
		{"", "https://[::1]/", false},
		{"", "https://example.org/", true},
	}
	for _, tt := range tests {
		u, err := url.Parse(tt.url)
		if err != nil {
			t.Fatal(err)
		}
		if got := useProxy(u, tt.noProxy); got != tt.proxied {
			t.Errorf("NO_PROXY=%q, %s: proxied %v, want %v", tt.noProxy, tt.url, got, tt.proxied)
		}
	}
}
