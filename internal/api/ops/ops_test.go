package ops

import (
	"encoding/json"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

var kebabName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// signedIDs are the operations whose body declares api_key, timestamp and signature. Changing this
// list needs a reason.
var signedIDs = []string{
	"concat", "destroyAsset", "destroyByAssetId", "explicitAsset", "explodeResource",
	"generateArchive", "renameAsset", "upload", "uploadChunk", "uploadNoResourceType",
}

// excludedPerAPI is how many operations of each description the generator leaves out because
// the description marks them as not public (x-speakeasy-ignore, or the overlay's exclude list).
// Internal items excluded: changing this needs a reason.
var excludedPerAPI = map[string]int{"asset-management": 4}

func TestCountsMatchSource(t *testing.T) {
	data, err := os.ReadFile("../spec/SOURCE.json")
	if err != nil {
		t.Fatal(err)
	}
	var src struct {
		Files []struct {
			Name       string `json:"name"`
			Operations int    `json:"operations"`
		} `json:"files"`
	}
	if err := json.Unmarshal(data, &src); err != nil {
		t.Fatal(err)
	}
	perAPI := map[string]int{}
	for _, o := range Operations {
		perAPI[o.API]++
	}
	total, excluded := 0, 0
	for _, f := range src.Files {
		total += f.Operations
		excluded += excludedPerAPI[f.Name]
		if want := f.Operations - excludedPerAPI[f.Name]; perAPI[f.Name] != want {
			t.Errorf("%s: %d operations in the table, want %d (%d in SOURCE.json, %d excluded)", f.Name, perAPI[f.Name], want, f.Operations, excludedPerAPI[f.Name])
		}
		delete(perAPI, f.Name)
	}
	if len(perAPI) != 0 {
		t.Errorf("operations from APIs not in SOURCE.json: %v", perAPI)
	}
	if total-excluded != len(Operations) {
		t.Errorf("%d operations in the table, want %d (%d in SOURCE.json, %d excluded)", len(Operations), total-excluded, total, excluded)
	}
	if total != 181 || len(Operations) != 177 {
		t.Errorf("%d operations in SOURCE.json, %d in the table, want 181 and 177; update these numbers with the vendored commit", total, len(Operations))
	}
}

func TestNamesAreUniqueAndKebab(t *testing.T) {
	seen := map[string]string{}
	ids := map[string]bool{}
	for i, o := range Operations {
		if ids[o.ID] {
			t.Errorf("duplicate ID %s", o.ID)
		}
		ids[o.ID] = true
		if !kebabName.MatchString(o.Group) {
			t.Errorf("%s: group %q", o.ID, o.Group)
		}
		for _, n := range append([]string{o.Name}, o.Aliases...) {
			if !kebabName.MatchString(n) {
				t.Errorf("%s: name or alias %q", o.ID, n)
			}
			key := o.Group + " " + n
			if other, ok := seen[key]; ok {
				t.Errorf("%s and %s both answer to %q", other, o.ID, key)
			}
			seen[key] = o.ID
		}
		if i > 0 {
			p := Operations[i-1]
			if p.Group > o.Group || p.Group == o.Group && p.Name >= o.Name {
				t.Errorf("table not sorted at %s %s", o.Group, o.Name)
			}
		}
	}
}

func TestSignedSet(t *testing.T) {
	var got []string
	for _, o := range Operations {
		if o.Auth == AuthSigned {
			got = append(got, o.ID)
		}
	}
	sort.Strings(got)
	if !slices.Equal(got, signedIDs) {
		t.Errorf("signed operations = %v, want %v", got, signedIDs)
	}
}

func TestParamRules(t *testing.T) {
	for _, o := range Operations {
		flags := map[string]bool{}
		for _, p := range o.Params {
			// A body property may be called cloud_name: createProductEnvironment names the
			// new product environment with it.
			if p.In == InPath && (p.Name == "cloud_name" || p.Name == "account_id") {
				t.Errorf("%s: %s is filled by the runtime and must not be a parameter", o.ID, p.Name)
			}
			if o.Auth == AuthSigned && (p.Name == "api_key" || p.Name == "timestamp" || p.Name == "signature") {
				t.Errorf("%s: %s is added by the runtime on a signed operation", o.ID, p.Name)
			}
			if (p.Name == "api_secret" || p.Name == "signature") && !p.Secret {
				t.Errorf("%s: %s must be secret", o.ID, p.Name)
			}
			if (p.Type == TypeArray) != (p.ItemType != TypeNone) {
				t.Errorf("%s: %s type %s item type %s", o.ID, p.Name, p.Type, p.ItemType)
			}
			if p.Type == TypeFile && p.In != InBody {
				t.Errorf("%s: file parameter %s outside the body", o.ID, p.Name)
			}
			flag := p.Name
			if p.Flag != "" {
				flag = p.Flag
			}
			if flags[flag] {
				t.Errorf("%s: two parameters answer to %q", o.ID, flag)
			}
			flags[flag] = true
			if strings.ContainsAny(p.Help, "\n\r") || len([]rune(p.Help)) > 120 {
				t.Errorf("%s: %s help is not one short line: %q", o.ID, p.Name, p.Help)
			}
			if strings.ContainsAny(p.Doc, "\n\r") || (p.Doc != "" && (p.Doc == p.Help || p.Help == "")) {
				t.Errorf("%s: %s full description is not one line that says more than the help: %q", o.ID, p.Name, p.Doc)
			}
		}
		// Required parameters come first.
		for i := 1; i < len(o.Params); i++ {
			if o.Params[i].Required && !o.Params[i-1].Required {
				t.Errorf("%s: required parameter %s after an optional one", o.ID, o.Params[i].Name)
			}
		}
		if o.Summary == "" || strings.ContainsAny(o.Summary, "\n\r") || len([]rune(o.Summary)) > 100 {
			t.Errorf("%s: summary %q", o.ID, o.Summary)
		}
		if o.BodyIsArray && o.Encoding != EncJSON {
			t.Errorf("%s: an array body must be JSON", o.ID)
		}
	}
}

// An update that replaces its whole object names the GET of the same path that reads it; only
// the upload preset update is marked (the one confirmed against the service).
func TestReplaces(t *testing.T) {
	var marked []string
	for _, o := range Operations {
		if o.Replaces == nil {
			continue
		}
		marked = append(marked, o.ID)
		r, ok := ByID(o.Replaces.Read)
		if !ok || r.Method != "GET" || r.Path != o.Path || o.Replaces.Noun == "" || !o.Write {
			t.Errorf("%s: replaces %+v", o.ID, o.Replaces)
		}
		// The list a merge takes transformation text from: a cursor-paged GET of the parent path.
		l, ok := ByID(o.Replaces.List)
		if !ok || l.Method != "GET" || o.Path != l.Path+"/{name}" || l.Paging != PagingQueryCursor || l.ListKey != "presets" || l.IDField != "name" {
			t.Errorf("%s: replaces.list %q", o.ID, o.Replaces.List)
		}
	}
	if strings.Join(marked, ",") != "updateUploadPreset" {
		t.Errorf("operations marked as replacing the whole object: %v", marked)
	}
}

func TestClassification(t *testing.T) {
	for _, o := range Operations {
		if o.Method == "GET" && o.Write {
			t.Errorf("%s: a GET is a read", o.ID)
		}
		if o.Destructive && !o.Write {
			t.Errorf("%s: destructive but not a write", o.ID)
		}
		if o.Method == "DELETE" && !o.Destructive {
			t.Errorf("%s: a DELETE is destructive", o.ID)
		}
		if (o.Paging == PagingNone) != (o.CursorParam == "") {
			t.Errorf("%s: paging %s cursor param %q", o.ID, o.Paging, o.CursorParam)
		}
		wantScope := ScopePublic
		switch {
		case strings.Contains(o.Path, "{cloud_name}"):
			wantScope = ScopeCloud
		case strings.Contains(o.Path, "{account_id}"):
			wantScope = ScopeAccount
		}
		if o.Scope != wantScope {
			t.Errorf("%s: scope %s, want %s", o.ID, o.Scope, wantScope)
		}
	}
	// Spot checks of decisions made in the overlay.
	for id, want := range map[string][2]bool{
		"destroyAsset":             {true, true},
		"getFolderById":            {false, false},
		"searchAssets":             {false, false},
		"searchFoldersPost":        {false, false},
		"evalUploadParams":         {false, false},
		"upload":                   {true, false},
		"replaceUploadMappings":    {true, true},
		"deleteProductEnvironment": {true, true},
		// readOnlyHint, but it runs a webhook trigger: a dry run must not send it.
		"testTrigger": {true, false},
		// Replacing an existing asset needs overwrite=true, which callers guard.
		"renameAsset": {true, false},
	} {
		o, ok := ByID(id)
		if !ok {
			t.Fatalf("no operation %s", id)
		}
		if o.Write != want[0] || o.Destructive != want[1] {
			t.Errorf("%s: write %v destructive %v, want %v %v", id, o.Write, o.Destructive, want[0], want[1])
		}
	}
}

func TestGroups(t *testing.T) {
	gs := Groups()
	if len(gs) != 34 {
		t.Errorf("%d groups, want 34", len(gs))
	}
	total := 0
	for i, g := range gs {
		if i > 0 && gs[i-1].Name >= g.Name {
			t.Errorf("groups not sorted at %s", g.Name)
		}
		if g.Summary == "" || len(InGroup(g.Name)) != g.Count {
			t.Errorf("group %+v has %d operations", g, len(InGroup(g.Name)))
		}
		total += g.Count
	}
	if total != len(Operations) {
		t.Errorf("group counts add up to %d, want %d", total, len(Operations))
	}
	gs[0].Name = "changed"
	if Groups()[0].Name == "changed" {
		t.Error("Groups must return a copy")
	}
}

func TestFind(t *testing.T) {
	cases := []struct {
		group, name, wantID string
	}{
		{"assets", "list-images", "listImages"},
		{"assets", "list-resources-by-asset-ids", "listResourcesByAssetIDs"},
		{"upload", "upload", "upload"},
		{"upload", "upload-asset", "upload"}, // MCP alias
		{"assets", "list-files", "listRawFiles"},
		{"access-keys", "delete-access-key", "deleteAccessKey"},
		{"video-generate", "get-video-generate-job-status", "getVideoGenerateJobStatus"},
		{"assets", "upload", ""},
		{"nope", "list-images", ""},
		{"", "", ""},
		{"upload", "", ""},
	}
	for _, c := range cases {
		o, ok := Find(c.group, c.name)
		if c.wantID == "" {
			if ok {
				t.Errorf("Find(%q, %q) = %s, want none", c.group, c.name, o.ID)
			}
			continue
		}
		if !ok || o.ID != c.wantID {
			t.Errorf("Find(%q, %q) = %v, %v; want %s", c.group, c.name, o, ok, c.wantID)
		}
	}
	for i := range Operations {
		o := &Operations[i]
		for _, n := range append([]string{o.Name}, o.Aliases...) {
			if got, ok := Find(o.Group, n); !ok || got != o {
				t.Errorf("Find(%q, %q) does not return %s", o.Group, n, o.ID)
			}
		}
		if got, ok := ByID(o.ID); !ok || got != o {
			t.Errorf("ByID(%q) does not return it", o.ID)
		}
	}
	if _, ok := ByID("noSuchOperation"); ok {
		t.Error("ByID found an unknown ID")
	}
	if InGroup("nope") != nil {
		t.Error("InGroup of an unknown group must be nil")
	}
}

func TestStrings(t *testing.T) {
	checks := []struct{ got, want string }{
		{InPath.String(), "path"}, {InQuery.String(), "query"}, {InHeader.String(), "header"}, {InBody.String(), "body"},
		{TypeNone.String(), ""}, {TypeString.String(), "string"}, {TypeInteger.String(), "integer"},
		{TypeNumber.String(), "number"}, {TypeBoolean.String(), "boolean"}, {TypeArray.String(), "array"},
		{TypeObject.String(), "object"}, {TypeFile.String(), "file"},
		{EncNone.String(), "none"}, {EncJSON.String(), "json"}, {EncForm.String(), "form"}, {EncMultipart.String(), "multipart"},
		{AuthBasic.String(), "basic"}, {AuthSigned.String(), "signed"},
		{ScopeCloud.String(), "cloud"}, {ScopeAccount.String(), "account"}, {ScopePublic.String(), "public"},
		{PagingNone.String(), "none"}, {PagingQueryCursor.String(), "query-cursor"}, {PagingBodyCursor.String(), "body-cursor"},
		{PagingCursor.String(), "cursor"}, {PagingPage.String(), "page"},
		{Location(99).String(), "unknown"}, {Type(99).String(), "unknown"}, {Encoding(99).String(), "unknown"},
		{Auth(99).String(), "unknown"}, {Scope(99).String(), "unknown"}, {Paging(99).String(), "unknown"},
	}
	for i, c := range checks {
		if c.got != c.want {
			t.Errorf("check %d: %q, want %q", i, c.got, c.want)
		}
	}
}

// TestImports: internal/api uses only the standard library and its own packages, so it
// pulls no command framework into the table and no module into the generator.
func TestImports(t *testing.T) {
	const module = "github.com/cloudinary/cloudinary-cli/v2/"
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			first, _, _ := strings.Cut(p, "/")
			if strings.Contains(first, ".") && !strings.HasPrefix(p, module+"internal/api/") {
				t.Errorf("%s imports %s", path, p)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
