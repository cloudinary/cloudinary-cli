package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// dynamicSearch answers the Search API with two assets of a dynamic-folder cloud: random public
// IDs, the file names in display_name, and the -f fields asked for (tags, metadata); anything
// else as fakeCloudinary does.
func dynamicSearch(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodPost || !strings.HasSuffix(req.URL.Path, "/resources/search") {
		return fakeCloudinary(req)
	}
	a := func(id, name string) map[string]any {
		return map[string]any{"asset_id": "aid-" + id, "public_id": id, "display_name": name, "resource_type": "image",
			"type": "upload", "format": "jpg", "bytes": 10, "asset_folder": "gdrive-migration",
			"tags": []any{"t"}, "metadata": map[string]any{"sku": id}}
	}
	b, _ := json.Marshal(map[string]any{"total_count": 2, "resources": []any{a("qzx1", "Invoice"), a("qzx2", "Logo")}})
	return jsonResponse(req, 200, string(b)), nil
}

// TestSearchDisplayName is the reported case: --fields display_name is accepted, and
// display_name and asset_id are in --json and --jq input.
func TestSearchDisplayName(t *testing.T) {
	t.Parallel()
	got, _ := taskRun(t, nil, 0, nil, dynamicSearch, "search", "asset_folder:gdrive-migration*", "--fields", "public_id,display_name")
	if got.code != 0 || got.stdout != "PUBLIC_ID  DISPLAY_NAME\nqzx1       Invoice\nqzx2       Logo\n" {
		t.Errorf("--fields: exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
	got, _ = taskRun(t, nil, 0, nil, dynamicSearch, "search", "x", "--jq", ".[] | .display_name + \" \" + .asset_id")
	if got.code != 0 || got.stdout != "\"Invoice aid-qzx1\"\n\"Logo aid-qzx2\"\n" {
		t.Errorf("--jq: exit %d, stdout %q", got.code, got.stdout)
	}
	// ls carries it too.
	got, _ = taskRun(t, nil, 0, nil, nil, "ls", "--fields", "public_id,display_name,asset_id")
	if got.code != 0 || tableHeader(got.stdout)[1] != "display_name" {
		t.Errorf("ls --fields: exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
}

// TestSearchWithFieldReachesOutput: a field asked for with -f can be named in --fields, shows
// in the default table, and is in --json; --fields alone asks for it; an unknown name is still
// refused before any request.
func TestSearchWithFieldReachesOutput(t *testing.T) {
	t.Parallel()
	got, _ := taskRun(t, nil, 0, nil, dynamicSearch, "search", "x", "-f", "metadata", "-f", "tags", "--fields", "public_id,metadata,tags")
	if got.code != 0 || got.stdout != "PUBLIC_ID  METADATA        TAGS\nqzx1       {\"sku\":\"qzx1\"}  [\"t\"]\nqzx2       {\"sku\":\"qzx2\"}  [\"t\"]\n" {
		t.Errorf("--fields: exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
	got, _ = taskRun(t, nil, 0, nil, dynamicSearch, "search", "x", "-f", "display_name,metadata")
	want := []string{"public_id", "resource_type", "format", "bytes", "created_at", "display_name", "metadata"}
	if h := tableHeader(got.stdout); got.code != 0 || !slices.Equal(h, want) {
		t.Errorf("-f columns %q, want %q", h, want)
	}
	// Without -f, --fields metadata asks the search for it (with_field), as -f would.
	got, api := taskRun(t, nil, 0, nil, dynamicSearch, "search", "x", "--fields", "public_id,metadata")
	if got.code != 0 || got.stdout != "PUBLIC_ID  METADATA\nqzx1       {\"sku\":\"qzx1\"}\nqzx2       {\"sku\":\"qzx2\"}\n" {
		t.Errorf("--fields metadata without -f: exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
	if reqs := api.requests(); len(reqs) != 1 {
		t.Errorf("%d requests", len(reqs))
	} else if body, _ := reqs[0].GetBody(); body == nil {
		t.Error("no body")
	} else if b, _ := io.ReadAll(body); !strings.Contains(string(b), `"with_field":["metadata"]`) {
		t.Errorf("request body %s", b)
	}
	// A name that is neither a field nor an attribute search can return is still refused first.
	got, api = taskRun(t, nil, 0, nil, dynamicSearch, "search", "x", "--fields", "nope")
	if got.code != 2 || len(api.requests()) != 0 || !strings.Contains(got.stderr, `Unknown field "nope"`) {
		t.Errorf("unknown: exit %d, %d requests, stderr %q", got.code, len(api.requests()), got.stderr)
	}
}

// TestEmptyListOneLine: an empty ls says "No results." once (no "No assets." as well).
func TestEmptyListOneLine(t *testing.T) {
	t.Parallel()
	empty := func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/by_asset_folder") {
			return jsonResponse(req, 200, `{"resources":[]}`), nil
		}
		return fakeCloudinary(req)
	}
	got, _ := taskRun(t, nil, 0, nil, empty, "ls", "empty")
	if got.code != 0 || got.stdout != "" || got.stderr != "No results.\n" {
		t.Errorf("exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
}
