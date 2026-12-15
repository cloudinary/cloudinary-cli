package syncplan

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// Expected expressions come from the old query_cld_folder (api_utils.py:66-75), run in a
// Python venv with Search.execute replaced, for the cases also in testdata/oldcli_cases.json.
func TestSearchExpression(t *testing.T) {
	cases := []struct {
		folder string
		mode   Mode
		status string
		want   string
	}{
		{"f", ModeFixed, "", `folder:"f/*"`},
		{"/f/", ModeFixed, "", `folder:"f/*"`},
		{"", ModeFixed, "all", `folder:"*" AND status:(active OR pending)`},
		{"f", ModeFixed, "active", `folder:"f/*" AND status:active`},
		{"f", ModeDynamic, "", `asset_folder:"f/*"`},
		{"", ModeDynamic, "pending", `asset_folder:"*" AND status:pending`},
		// Read, not run: the folder is not escaped.
		{`a "b"/c`, ModeFixed, "", `folder:"a "b"/c/*"`},
	}
	for _, c := range cases {
		if got := SearchExpression(c.folder, c.mode, c.status); got != c.want {
			t.Errorf("SearchExpression(%q, %s, %q) = %s, old %s", c.folder, c.mode, c.status, got, c.want)
		}
	}
	if got := FolderExistsExpression("/a/b/"); got != `path="a/b"` {
		t.Errorf("FolderExistsExpression = %s", got)
	}
}

func TestSearchRequestJSON(t *testing.T) {
	r := NewSearchRequest("f", ModeFixed, "")
	b, _ := json.Marshal(r)
	if string(b) != `{"expression":"folder:\"f/*\"","with_field":["image_analysis"],"max_results":500}` {
		t.Errorf("first page %s", b)
	}
	r.NextCursor = "abc"
	b, _ = json.Marshal(r)
	if string(b) != `{"expression":"folder:\"f/*\"","with_field":["image_analysis"],"max_results":500,"next_cursor":"abc"}` {
		t.Errorf("next page %s", b)
	}
}

func TestParseSearchPage(t *testing.T) {
	body := `{"total_count":3,"time":12,"next_cursor":"cur","resources":[
	 {"asset_id":"a1","public_id":"f/x","format":"jpg","resource_type":"image","type":"upload",
	  "etag":"e1","created_at":"2024-01-01T00:00:00Z","bytes":123,"secure_url":"https://res/x.jpg",
	  "asset_folder":"f","display_name":"x","folder":"f","access_mode":"authenticated",
	  "access_control":[{"access_type":"anonymous"}],"image_analysis":{"face_count":0},"new_field":[1,2]},
	 {"asset_id":"a2","public_id":"f/n.txt","resource_type":"raw","type":"upload","display_name":null,
	  "bytes":"not a number","format":7},
	 {"asset_id":"a3","public_id":"f/e","display_name":"","bytes":5.0}
	]}`
	assets, cursor, err := ParseSearchPage([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if cursor != "cur" || len(assets) != 3 {
		t.Fatalf("cursor %q, %d assets", cursor, len(assets))
	}
	a := assets[0]
	if a.AssetID != "a1" || a.PublicID != "f/x" || a.Format != "jpg" || a.ResourceType != "image" || a.Type != "upload" ||
		a.ETag != "e1" || a.CreatedAt != "2024-01-01T00:00:00Z" || a.Bytes != 123 || a.SecureURL != "https://res/x.jpg" ||
		a.AssetFolder != "f" || a.DisplayName != "x" || !a.HasDisplayName || a.Folder != "f" ||
		a.AccessMode != "authenticated" || string(a.AccessControl) != `[{"access_type":"anonymous"}]` {
		t.Errorf("first asset %+v", a)
	}
	b := assets[1]
	if b.HasDisplayName || b.Format != "" || b.Bytes != 0 || b.ETag != "" || b.AccessMode != "public" || b.AccessControl != nil {
		t.Errorf("second asset %+v", b)
	}
	if c := assets[2]; !c.HasDisplayName || c.DisplayName != "" {
		t.Errorf("third asset %+v", c)
	}

	if as, cur, err := ParseSearchPage([]byte(`{"total_count":0,"resources":[]}`)); err != nil || len(as) != 0 || cur != "" {
		t.Errorf("empty page: %v %q %v", as, cur, err)
	}
	// A 200 answer without a resources list is not an empty folder: read as empty, it would plan
	// the deletion of every local file on pull.
	for _, bad := range []string{``, `[]`, `{"resources":{}}`, `{"resources":[`, `{}`, `null`, `{"total_count":0}`,
		`{"resources":null}`, `{"error":{"message":"boom"}}`, `{"resources":"x"}`} {
		_, _, err := ParseSearchPage([]byte(bad))
		var ce *clierr.Error
		if !errors.As(err, &ce) || ce.Code != clierr.API || ce.Fix == "" {
			t.Errorf("%q: %v", bad, err)
		}
	}
	// The answer with no list asks for a report, and says where.
	_, _, noList := ParseSearchPage([]byte(`{"total_count":0}`))
	var ce *clierr.Error
	if !errors.As(noList, &ce) {
		t.Fatalf("no list: %v, want a *clierr.Error", noList)
	}
	if !strings.Contains(ce.Fix, clierr.IssuesURL) {
		t.Errorf("no list: fix %q does not name %s", ce.Fix, clierr.IssuesURL)
	}
}
