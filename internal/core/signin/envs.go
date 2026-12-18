package signin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// Listing the environments (product environments, "clouds") a sign-in's account holds, so
// cld login can offer them. The source is behind Lister: today the API gateway's
// listCustomers; replacing it touches this file only.

// Environment is one environment of the account, as listed. Every field is data from a server:
// the caller validates CloudName before using it.
type Environment struct {
	CloudName   string
	DisplayName string
	Status      string
	AccountID   string
}

// Listing is what a Lister found.
type Listing struct {
	Environments []Environment
	// Incomplete is set when not every page could be read (the pages did not advance, or
	// there were more than MaxListPages).
	Incomplete bool
	// Skipped counts the elements of data that were not objects: left out, not a failure.
	Skipped int
}

// Lister lists the environments of the account an access token is for. hint, when not empty,
// is a cloud of the account the caller already knows (a --cloud), which a source may need.
type Lister interface {
	List(ctx context.Context, token, hint string) (Listing, error)
}

// The gateway.
const (
	// DefaultGateway is the integrations API gateway. It is the one host besides the
	// authorization server and the API host that a sign-in's token is ever sent to, and only
	// for the listing.
	DefaultGateway = "https://api-gateway-production.cloudinary.app"
	// GatewayEnv points the listing at a loopback stand-in (tests only).
	GatewayEnv = "CLOUDINARY_GATEWAY_HOST"
	// ListPath is listCustomers.
	ListPath = "/v2605/platform/customers"
	// MaxListPages bounds how many pages a listing reads.
	MaxListPages = 20
	// cloudHeader names the cloud for an account-level token where the gateway asks for one.
	cloudHeader = "X-Cld-Cloud-Name"
)

// GatewayHost returns the gateway for this run: GatewayEnv when set, else DefaultGateway. A
// value that is neither DefaultGateway (on the default port) nor an http(s) loopback address
// is USAGE: a token is never sent anywhere else.
func GatewayHost(getenv func(string) string) (string, error) {
	raw := ""
	if getenv != nil {
		raw = strings.TrimSpace(getenv(GatewayEnv))
	}
	if raw == "" {
		return DefaultGateway, nil
	}
	if !AllowedGateway(raw) {
		e := clierr.New(clierr.Usage, GatewayEnv+" is not a gateway this CLI lists environments with.")
		e.Fix = "Unset " + GatewayEnv + "; it accepts only " + DefaultGateway + " or a loopback test server such as http://127.0.0.1:8080."
		return "", e
	}
	return strings.TrimRight(raw, "/"), nil
}

// AllowedGateway reports whether raw may receive a token for the listing: DefaultGateway on
// the default port, or http or https on a loopback address, with no user information, path,
// query or fragment.
func AllowedGateway(raw string) bool {
	u, err := url.Parse(strings.TrimRight(raw, "/"))
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Host == "" || u.Opaque != "" || (u.Path != "" && u.Path != "/") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if IsLoopback(host) {
		return u.Scheme == "http" || u.Scheme == "https"
	}
	def, _ := url.Parse(DefaultGateway)
	return u.Scheme == "https" && host == def.Hostname() && (u.Port() == "" || u.Port() == "443")
}

// GatewayLister lists with the gateway's listCustomers, sorted by display name.
type GatewayLister struct {
	// Host is the gateway (GatewayHost).
	Host string
	// HTTP sends the requests; it must follow no redirect.
	HTTP transport.Doer
	// UserAgent is cld's own.
	UserAgent string
	// Mask masks the run's secrets in a server message before it is shortened (may be nil).
	Mask func(string) string
	// Timeout limits each request; 0 is RequestTimeout.
	Timeout time.Duration
}

// List reads the first page and follows next_page (as ?page=<n>) while it advances, up to
// MaxListPages. It sends no X-Cld-Cloud-Name header, unless the gateway answers 400 asking for
// a cloud name and hint is set: then it asks once more with hint in that header. Only
// cloud_name, display_name, status and account_id (else account_external_id) are read, and
// nothing in the response is rejected for being undeclared or missing. Failures are typed
// (NETWORK, TIMEOUT, API, AUTH_INVALID) and never carry the token.
func (g *GatewayLister) List(ctx context.Context, token, hint string) (Listing, error) {
	if !AllowedGateway(g.Host) {
		e := clierr.New(clierr.Usage, "The gateway "+transport.DisplayHost(g.Host)+" is not one this CLI lists environments with; nothing was sent.")
		e.Fix = "Unset " + GatewayEnv + "."
		return Listing{}, e
	}
	var out Listing
	header := ""
	page := 0 // 0: the first page, asked for with no page parameter
	requested := map[int]bool{}
	retried := false
	for n := 0; n < MaxListPages; n++ {
		body, status, respHeader, err := g.get(ctx, token, page, header)
		if err != nil {
			return Listing{}, err
		}
		if status == http.StatusBadRequest && page == 0 && !retried && hint != "" && asksForCloud(body) {
			retried, header = true, hint
			n--
			continue
		}
		if status < 200 || status > 299 {
			return Listing{}, g.answerError(status, respHeader, body)
		}
		var doc struct {
			Data []json.RawMessage `json:"data"`
			Meta struct {
				CurrentPage *json.Number `json:"current_page"`
				NextPage    *json.Number `json:"next_page"`
			} `json:"meta"`
		}
		if err := json.Unmarshal(body, &doc); err != nil {
			e := clierr.New(clierr.API, fmt.Sprintf("The environment listing answered HTTP %d with something that is not the JSON it describes.", status))
			e.Fix = "Pass the clouds to save with --cloud <name>."
			return Listing{}, e
		}
		current := number(doc.Meta.CurrentPage)
		if page > 0 && current != page {
			// The gateway did not give the page asked for (its description documents no page
			// parameter): stop, rather than read a page twice.
			out.Incomplete = true
			return out, nil
		}
		for _, raw := range doc.Data {
			var c struct {
				CloudName         any `json:"cloud_name"`
				DisplayName       any `json:"display_name"`
				Status            any `json:"status"`
				AccountID         any `json:"account_id"`
				AccountExternalID any `json:"account_external_id"`
			}
			if len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, &c) != nil {
				out.Skipped++
				continue
			}
			env := Environment{CloudName: text(c.CloudName), DisplayName: text(c.DisplayName), Status: text(c.Status), AccountID: text(c.AccountID)}
			if env.AccountID == "" {
				env.AccountID = text(c.AccountExternalID)
			}
			out.Environments = append(out.Environments, env)
		}
		next := number(doc.Meta.NextPage)
		if next <= 0 {
			return out, nil
		}
		if requested[next] || next == current {
			out.Incomplete = true
			return out, nil
		}
		requested[next] = true
		page = next
	}
	out.Incomplete = true
	return out, nil
}

// text is a JSON value as text: a string as is, a number in decimal, anything else "".
func text(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	}
	return ""
}

// number reads a JSON number as an int; nil or not a whole number is 0.
func number(n *json.Number) int {
	if n == nil {
		return 0
	}
	i, err := n.Int64()
	if err != nil {
		f, ferr := n.Float64()
		if ferr != nil || f != float64(int64(f)) {
			return 0
		}
		i = int64(f)
	}
	return int(i)
}

// asksForCloud reports whether a 400's body says a cloud name is needed.
func asksForCloud(body []byte) bool {
	b := strings.ToLower(string(body))
	return strings.Contains(b, "cloud_name") || strings.Contains(b, "cloud name") || strings.Contains(b, strings.ToLower(cloudHeader))
}

// get sends one listing request and returns the body, status and response header.
func (g *GatewayLister) get(ctx context.Context, token string, page int, cloud string) ([]byte, int, http.Header, error) {
	timeout := g.Timeout
	if timeout <= 0 {
		timeout = RequestTimeout
	}
	actx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	q := url.Values{"sort_by": {"display_name"}}
	if page > 0 {
		q.Set("page", strconv.Itoa(page))
	}
	req, err := http.NewRequestWithContext(actx, http.MethodGet, strings.TrimRight(g.Host, "/")+ListPath+"?"+q.Encode(), nil)
	if err != nil {
		return nil, 0, nil, clierr.New(clierr.Internal, "could not build the environment listing request")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", g.UserAgent)
	if cloud != "" {
		req.Header.Set(cloudHeader, cloud)
	}
	resp, err := g.HTTP.Do(req)
	if err != nil {
		return nil, 0, nil, g.sendError(ctx, actx, err, timeout)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, 0, nil, g.sendError(ctx, actx, err, timeout)
	}
	return body, resp.StatusCode, resp.Header, nil
}

// sendError maps a failure to reach the gateway, from the contexts and the error's type only.
func (g *GatewayLister) sendError(parent, attempt context.Context, err error, timeout time.Duration) error {
	if perr := parent.Err(); perr != nil {
		return fmt.Errorf("listing stopped: %w", perr)
	}
	var ne net.Error
	if errors.Is(attempt.Err(), context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		e := clierr.New(clierr.Timeout, fmt.Sprintf("The environment listing did not answer within %d seconds.", int(timeout/time.Second)))
		e.Fix = "Pass the clouds to save with --cloud <name>."
		return e
	}
	e := clierr.New(clierr.Network, "Could not reach the environment listing at "+transport.DisplayHost(g.Host)+".")
	e.Fix = "Pass the clouds to save with --cloud <name>."
	return e
}

// answerError is the error for a refusal: the status and the server's message, masked before
// it is shortened, and the request ID in header (X-Request-Id, in the accepted form).
func (g *GatewayLister) answerError(status int, header http.Header, body []byte) error {
	code := clierr.API
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		code = clierr.AuthInvalid
	}
	msg := fmt.Sprintf("The environment listing refused the request (HTTP %d)", status)
	var doc struct {
		Error any `json:"error"`
	}
	if json.Unmarshal(body, &doc) == nil {
		var s string
		switch x := doc.Error.(type) {
		case string:
			s = x
		case map[string]any:
			s, _ = x["message"].(string)
		}
		if g.Mask != nil {
			s = g.Mask(s)
		}
		s = strings.Join(strings.Fields(s), " ")
		if r := []rune(s); len(r) > 200 {
			s = string(r[:200]) + "..."
		}
		if s != "" {
			msg += ": " + s
		}
	}
	e := clierr.New(code, msg+".")
	e.Fix = "Pass the clouds to save with --cloud <name>."
	e.HTTPStatus = status
	e.RequestID = clierr.RequestIDFrom(header)
	return e
}

// Assert GatewayLister is a Lister.
var _ Lister = (*GatewayLister)(nil)
