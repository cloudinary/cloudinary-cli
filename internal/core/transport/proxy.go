package transport

import (
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// ProxyFunc returns the proxy choice for the HTTP transport. apiProxy (the credentials'
// api_proxy) is used for every request when set, except to a loopback address, which is never
// proxied; an invalid one is USAGE. Otherwise the
// environment decides, read through getenv once, now: HTTPS_PROXY (or https_proxy) for https
// URLs, HTTP_PROXY (or http_proxy) for http URLs, and NO_PROXY (or no_proxy) for exceptions.
//
// It follows net/http's ProxyFromEnvironment, which cannot be used because it reads the process
// environment once per process: localhost and loopback addresses are never proxied; a proxy
// with no scheme is http://; NO_PROXY is a comma list of "*", IP addresses, CIDR ranges and
// domain names, read as golang.org/x/net/http/httpproxy reads it (see useProxy).
func ProxyFunc(getenv func(string) string, apiProxy string) (func(*http.Request) (*url.URL, error), error) {
	if apiProxy != "" {
		u, err := parseProxy(apiProxy)
		if err != nil {
			e := clierr.New(clierr.Usage, "The api_proxy option is not a valid proxy address.")
			e.Fix = "Set api_proxy to an address such as http://proxy.example.com:3128, or remove it."
			return nil, e
		}
		return func(req *http.Request) (*url.URL, error) {
			if loopbackHost(req.URL.Hostname()) {
				return nil, nil
			}
			return u, nil
		}, nil
	}
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	first := func(names ...string) string {
		for _, n := range names {
			if v := getenv(n); v != "" {
				return v
			}
		}
		return ""
	}
	httpsProxy := first("HTTPS_PROXY", "https_proxy")
	httpProxy := first("HTTP_PROXY", "http_proxy")
	noProxy := first("NO_PROXY", "no_proxy")
	return func(req *http.Request) (*url.URL, error) {
		proxy := httpProxy
		if req.URL.Scheme == "https" {
			proxy = httpsProxy
		}
		if proxy == "" || !useProxy(req.URL, noProxy) {
			return nil, nil
		}
		u, err := parseProxy(proxy)
		if err != nil {
			e := clierr.New(clierr.Network, "The proxy address in HTTPS_PROXY or HTTP_PROXY is not valid.")
			e.Fix = networkFix
			return nil, e
		}
		return u, nil
	}, nil
}

// parseProxy reads a proxy address; one with no scheme is http://.
func parseProxy(s string) (*url.URL, error) {
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return nil, err
	}
	if u.Host == "" {
		return nil, errBadProxy
	}
	return u, nil
}

var errBadProxy = errors.New("no host in proxy address")

// useProxy reports whether a request to u goes through the proxy, given NO_PROXY. It follows
// golang.org/x/net/http/httpproxy (vendored in the standard library) rule for rule, except that
// a non-ASCII host name is compared as written rather than in its IDNA form:
//
//   - localhost and loopback addresses are never proxied; "*" matches every host.
//   - A CIDR range (10.0.0.0/8, 2001:db8::/32) matches the IP addresses inside it, any port.
//   - An IP address (1.2.3.4, 2001:db8::1), optionally with a port (1.2.3.4:80, [2001:db8::1]:80),
//     matches that address, on that port when one is given.
//   - A domain name, optionally with a port, matches only when the host is not an IP address:
//     "example.com" matches example.com and every subdomain; ".example.com" and "*.example.com"
//     match subdomains only, not example.com itself.
//   - An entry with an empty host (":80") is ignored. The request's port defaults to 80 for http
//     and 443 for https.
func useProxy(u *url.URL, noProxy string) bool {
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" {
		port = map[string]string{"https": "443", "http": "80"}[u.Scheme]
	}
	if host == "localhost" {
		return false
	}
	ip := net.ParseIP(host)
	if ip != nil && ip.IsLoopback() {
		return false
	}
	for _, entry := range strings.Split(noProxy, ",") {
		entry = strings.ToLower(strings.TrimSpace(entry))
		switch entry {
		case "":
			continue
		case "*":
			return false
		}
		if _, cidr, err := net.ParseCIDR(entry); err == nil {
			if ip != nil && cidr.Contains(ip) {
				return false
			}
			continue
		}
		name, entryPort, err := net.SplitHostPort(entry)
		if err == nil {
			if name == "" {
				continue
			}
			if name[0] == '[' && name[len(name)-1] == ']' {
				name = name[1 : len(name)-1]
			}
		} else {
			name, entryPort = entry, ""
		}
		if eip := net.ParseIP(name); eip != nil {
			if ip != nil && eip.Equal(ip) && (entryPort == "" || entryPort == port) {
				return false
			}
			continue
		}
		if name == "" || ip != nil {
			continue
		}
		if strings.HasPrefix(name, "*.") {
			name = name[1:]
		}
		matchApex := name[0] != '.'
		if matchApex {
			name = "." + name
		}
		if (strings.HasSuffix(host, name) || (matchApex && host == name[1:])) &&
			(entryPort == "" || entryPort == port) {
			return false
		}
	}
	return true
}
