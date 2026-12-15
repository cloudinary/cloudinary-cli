package signintest

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// GatewayRequest is one request the stand-in gateway received, on any path.
type GatewayRequest struct {
	Method, Path, Query, Authorization, CloudHeader string
}

// Gateway is a stand-in for the integrations API gateway's listCustomers
// (GET /v2605/platform/customers), on 127.0.0.1. It accepts only bearer tokens its Server
// issued and that have not expired there, and records every request on every path.
type Gateway struct {
	*httptest.Server
	auth *Server

	mu sync.Mutex
	// Customers is the account's listing, as the gateway would return it.
	Customers []map[string]any
	// PageSize splits the listing into pages (0: one page).
	PageSize int
	// Mode: "" answers; "needs-cloud" answers 400 asking for a cloud name unless the
	// X-Cld-Cloud-Name header is sent; "500" fails; "not-json" answers 200 with HTML; "stuck"
	// ignores the page parameter (always page 1, with a next page).
	Mode     string
	requests []GatewayRequest
}

// NewGateway starts a stand-in gateway trusting auth's tokens, closed when the test ends.
func NewGateway(t testing.TB, auth *Server) *Gateway {
	g := &Gateway{auth: auth}
	g.Server = httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(g.Close)
	return g
}

// Customer is one listed environment with the fields cld reads, and some it does not.
func Customer(cloud, display, status string) map[string]any {
	return map[string]any{"id": "c-" + cloud, "account_id": AccountID, "cloud_name": cloud, "display_name": display,
		"status": status, "api_key": "123456789012345", "created_at": "2026-01-01T00:00:00Z", "geo": "us", "is_untrusted": false}
}

func (g *Gateway) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	g.requests = append(g.requests, GatewayRequest{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery,
		Authorization: r.Header.Get("Authorization"), CloudHeader: r.Header.Get("X-Cld-Cloud-Name")})
	mode, all, size := g.Mode, g.Customers, g.PageSize
	g.mu.Unlock()
	if r.Method != http.MethodGet || r.URL.Path != "/v2605/platform/customers" {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]string{"message": "Not found"}})
		return
	}
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	g.auth.mu.Lock()
	exp, known := g.auth.access[tok]
	now := g.auth.now()
	g.auth.mu.Unlock()
	if !ok || !known || !now.Before(exp) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": map[string]string{"message": "Unauthorized"}})
		return
	}
	switch {
	case mode == "needs-cloud" && r.Header.Get("X-Cld-Cloud-Name") == "":
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"message": "cloud_name is required (X-Cld-Cloud-Name)"}})
		return
	case mode == "500":
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": map[string]string{"message": "internal error " + tok}})
		return
	case mode == "not-json":
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html>maintenance</html>"))
		return
	}
	if size <= 0 {
		size = len(all) + 1
	}
	pages := (len(all) + size - 1) / size
	if pages == 0 {
		pages = 1
	}
	page := 1
	if p, err := strconv.Atoi(r.URL.Query().Get("page")); err == nil && p > 0 && mode != "stuck" {
		page = p
	}
	from := min((page-1)*size, len(all))
	to := min(from+size, len(all))
	var next any
	if page < pages || mode == "stuck" {
		next = page + 1
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": all[from:to], "meta": map[string]any{
		"current_page": page, "next_page": next, "total_pages": pages, "page_size": size, "total_entries": len(all),
		"max_product_environments": 10, "current_product_environments_count": len(all), "total_active": len(all)}})
}

// Requests returns every request received, in order.
func (g *Gateway) Requests() []GatewayRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]GatewayRequest(nil), g.requests...)
}

// LoopbackOnly is an HTTP transport for tests that refuses any request to a host that is not
// the loopback address, so a test that forgot a stand-in can never reach a real service.
type LoopbackOnly struct{}

// RoundTrip sends r through a plain transport with no proxy, if its host is loopback.
func (LoopbackOnly) RoundTrip(r *http.Request) (*http.Response, error) {
	h := r.URL.Hostname()
	if h != "127.0.0.1" && h != "localhost" && h != "::1" {
		return nil, &refused{host: h}
	}
	return loopback.RoundTrip(r)
}

var loopback = &http.Transport{Proxy: nil, ResponseHeaderTimeout: time.Minute, DialContext: LoopbackDial}

// LoopbackDial is a dialer that connects only to a loopback address and refuses any other,
// failing closed: put it in an http.Transport a test builds (the real sender's, to test its
// proxy rules), so a mistake can never reach a real host.
func LoopbackDial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ip := net.ParseIP(host)
	if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return nil, &refused{host: host}
	}
	var d net.Dialer
	return d.DialContext(ctx, network, addr)
}

// Sealed returns a copy of the real sender hc (transport.NewHTTPClient: its proxy rules and
// its refusal of redirects) whose connections may go to the loopback address only.
func Sealed(hc *http.Client) *http.Client {
	out := *hc
	if t, ok := hc.Transport.(*http.Transport); ok {
		t = t.Clone()
		t.DialContext = LoopbackDial
		t.DialTLSContext = nil
		out.Transport = t
	} else {
		out.Transport = LoopbackOnly{}
	}
	return &out
}

type refused struct{ host string }

func (e *refused) Error() string {
	return "test transport: refusing a request to " + e.host + " (not loopback)"
}
