package syncplan

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// Mode is the cloud's folder mode.
type Mode string

// The two folder modes.
const (
	ModeFixed   Mode = "fixed"
	ModeDynamic Mode = "dynamic"
)

// RemoteAsset is one asset of a Search API listing, with the fields the old CLI reads
// (api_utils.py:83-104) and a few the command reports. Undeclared fields are ignored.
type RemoteAsset struct {
	AssetID      string `json:"asset_id"`
	PublicID     string `json:"public_id"`
	Format       string `json:"format"`
	ResourceType string `json:"resource_type"`
	Type         string `json:"type"`
	// DisplayName and AssetFolder are the dynamic folder mode fields. HasDisplayName is false
	// when the listing had no display_name (or null), which the old code treats apart from "".
	DisplayName    string `json:"display_name"`
	HasDisplayName bool   `json:"-"`
	AssetFolder    string `json:"asset_folder"`
	// HasAssetFolder is false when the listing had no asset_folder string.
	HasAssetFolder bool   `json:"-"`
	Folder         string `json:"folder"`
	// ETag is the MD5 of the stored bytes. Empty when the listing had none; an empty etag
	// never matches a file (the old code used "0", api_utils.py:96).
	ETag      string `json:"etag"`
	CreatedAt string `json:"created_at"`
	SecureURL string `json:"secure_url"`
	Bytes     int64  `json:"bytes"`
	// Version is the asset's version: every write of its bytes gives it a new one. 0 when the
	// answer had none. Resources by asset ID gives it, and no etag.
	Version int64 `json:"version,omitempty"`
	// AccessMode is "public" when the listing had none (api_utils.py:98); download signs the
	// URL when it is "authenticated" or Type is private or authenticated (api_utils.py:242).
	AccessMode    string          `json:"access_mode"`
	AccessControl json.RawMessage `json:"access_control,omitempty"`
}

// SearchRequest is the body of the Search API request the old query_cld_folder sends
// (api_utils.py:75): POST resources/search with these fields, in this order, and next_cursor
// from the second page on.
type SearchRequest struct {
	Expression string   `json:"expression"`
	WithField  []string `json:"with_field"`
	MaxResults int      `json:"max_results"`
	NextCursor string   `json:"next_cursor,omitempty"`
}

// NewSearchRequest is the first page's request for folder in mode with the -st status.
func NewSearchRequest(folder string, mode Mode, status string) SearchRequest {
	return SearchRequest{
		Expression: SearchExpression(folder, mode, status),
		WithField:  []string{"image_analysis"},
		MaxResults: 500,
	}
}

// SearchExpression is the old query_cld_folder's expression (api_utils.py:69-75), byte for
// byte: `folder:"<f>/*"` in fixed mode, `asset_folder:"<f>/*"` in dynamic mode, `"*"` for the
// root, then ` AND status:<s>`, with "all" meaning `(active OR pending)`. Slashes around the
// folder are dropped. The folder is not escaped, as in the old code.
func SearchExpression(folder string, mode Mode, status string) string {
	folder = strings.Trim(folder, "/")
	key := "folder"
	if mode == ModeDynamic {
		key = "asset_folder"
	}
	query := "*"
	if folder != "" {
		query = folder + "/*"
	}
	if status == "all" {
		status = "(active OR pending)"
	}
	expr := key + `:"` + query + `"`
	if status != "" {
		expr += " AND status:" + status
	}
	return expr
}

// FolderExistsExpression is the old cld_folder_exists expression (api_utils.py:112-120) for
// the folders search; the root folder (empty after trimming "/") always exists, and the
// caller sends no request for it.
func FolderExistsExpression(folder string) string {
	return `path="` + strings.Trim(folder, "/") + `"`
}

// searchPage is the part of a Search API response the old code reads.
type searchPage struct {
	Resources  *[]map[string]json.RawMessage `json:"resources"`
	NextCursor string                        `json:"next_cursor"`
}

// ParseSearchPage reads one Search API response page. Fields it does not know are ignored, and
// a field of an unexpected type is left empty rather than failing the page; only a body that
// is not a JSON object with a resources list is an error (API).
func ParseSearchPage(body []byte) (assets []RemoteAsset, nextCursor string, err error) {
	var page searchPage
	if err := json.Unmarshal(body, &page); err != nil {
		e := clierr.New(clierr.API, clierr.Sentence(fmt.Sprintf("the search response could not be read: %v", err)))
		e.Fix = clierr.RetryThenReport("Run the command again")
		return nil, "", e
	}
	if page.Resources == nil {
		// An answer without a list says nothing about what is there: never read it as empty,
		// which would plan deletions of everything on the other side.
		e := clierr.New(clierr.API, "The search response has no resources list.")
		e.Fix = clierr.RetryThenReport("Run the command again, and check the folder with cld search")
		return nil, "", e
	}
	resources := *page.Resources
	assets = make([]RemoteAsset, 0, len(resources))
	for _, raw := range resources {
		a := RemoteAsset{
			AssetID:      str(raw, "asset_id"),
			PublicID:     str(raw, "public_id"),
			Format:       str(raw, "format"),
			ResourceType: str(raw, "resource_type"),
			Type:         str(raw, "type"),
			AssetFolder:  str(raw, "asset_folder"),
			Folder:       str(raw, "folder"),
			ETag:         str(raw, "etag"),
			CreatedAt:    str(raw, "created_at"),
			SecureURL:    str(raw, "secure_url"),
			AccessMode:   str(raw, "access_mode"),
		}
		if v, ok := raw["display_name"]; ok {
			var s *string
			if json.Unmarshal(v, &s) == nil && s != nil {
				a.DisplayName, a.HasDisplayName = *s, true
			}
		}
		if v, ok := raw["asset_folder"]; ok && string(v) != "null" {
			var s string
			a.HasAssetFolder = json.Unmarshal(v, &s) == nil
		}
		if a.AccessMode == "" {
			a.AccessMode = "public"
		}
		if v, ok := raw["bytes"]; ok {
			var n json.Number
			if json.Unmarshal(v, &n) == nil {
				if i, err := n.Int64(); err == nil {
					a.Bytes = i
				}
			}
		}
		if v, ok := raw["version"]; ok {
			var n json.Number
			if json.Unmarshal(v, &n) == nil {
				if i, err := n.Int64(); err == nil {
					a.Version = i
				}
			}
		}
		if v, ok := raw["access_control"]; ok && string(v) != "null" {
			a.AccessControl = append(json.RawMessage(nil), v...)
		}
		assets = append(assets, a)
	}
	return assets, page.NextCursor, nil
}

// str is the string at key, or "" when it is absent, null or not a string.
func str(raw map[string]json.RawMessage, key string) string {
	v, ok := raw[key]
	if !ok {
		return ""
	}
	var s string
	if json.Unmarshal(v, &s) != nil {
		return ""
	}
	return s
}
