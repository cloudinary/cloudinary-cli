// Package assetstest is a stand-in for the Admin API's listing by public IDs, for the tests of
// the commands that look assets up elsewhere (internal/commands/assets, Locator). It pages as a
// service may: PageSize results at most per answer, whatever max_results asks, with a
// next_cursor to the rest.
package assetstest

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
)

// Listing answers GET /v1_1/<cloud>/resources/<resource_type>?public_ids[]=...[&type=<type>]
// (and the older .../<resource_type>/<type> form) with the asked IDs that exist with that resource
// type, and that delivery type when one is given (every delivery type when not), in the order
// asked, PageSize per page (0: no limit but max_results), and records each request's place (Type
// "" for every delivery type) and IDs.
type Listing struct {
	// Exists is where each public ID is.
	Exists map[string]assets.Place
	// PageSize caps the results of one answer, as a service that pages smaller than asked.
	PageSize int
	// Status, when set, answers every listing with this status and an error body.
	Status int
	// Calls are the listings received, in order.
	Calls []Call

	mu sync.Mutex
}

// Call is one listing received.
type Call struct {
	Place      assets.Place
	IDs        []string
	MaxResults string
	Cursor     string
}

// Is reports whether req is a listing by public IDs.
func Is(req *http.Request) bool {
	return req.Method == http.MethodGet && req.URL.Query().Has("public_ids[]")
}

// Answer answers req, a listing by public IDs.
func (l *Listing) Answer(req *http.Request) (*http.Response, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	segs := strings.Split(strings.Trim(req.URL.Path, "/"), "/")
	q := req.URL.Query()
	c := Call{IDs: q["public_ids[]"], MaxResults: q.Get("max_results"), Cursor: q.Get("next_cursor")}
	if len(segs) >= 4 {
		c.Place = assets.Place{ResourceType: segs[3], Type: q.Get("type")}
	}
	if len(segs) >= 5 {
		c.Place.Type = segs[4]
	}
	l.Calls = append(l.Calls, c)
	if l.Status != 0 {
		return respond(l.Status, `{"error":{"message":"listing failed"}}`), nil
	}
	var all []map[string]any
	for _, id := range c.IDs {
		p, ok := l.Exists[id]
		if ok && p.ResourceType == c.Place.ResourceType && (c.Place.Type == "" || p.Type == c.Place.Type) {
			all = append(all, map[string]any{"public_id": id, "resource_type": p.ResourceType, "type": p.Type})
		}
	}
	size := len(all)
	if n, err := strconv.Atoi(c.MaxResults); err == nil && n < size {
		size = n
	}
	if l.PageSize > 0 && l.PageSize < size {
		size = l.PageSize
	}
	start, _ := strconv.Atoi(c.Cursor)
	end := min(start+size, len(all))
	if start > len(all) {
		start = len(all)
	}
	doc := map[string]any{"resources": append([]map[string]any{}, all[start:end]...)}
	if end < len(all) {
		doc["next_cursor"] = strconv.Itoa(end)
	}
	b, _ := json.Marshal(doc)
	return respond(200, string(b)), nil
}

// Places returns the places of the calls, in order.
func (l *Listing) Places() []assets.Place {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]assets.Place, len(l.Calls))
	for i, c := range l.Calls {
		out[i] = c.Place
	}
	return out
}

func respond(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(body))}
}
