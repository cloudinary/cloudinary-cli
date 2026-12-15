package syncplan

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/fsname"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/fsname/fsnametest"
)

// The cases in testdata/oldcli_cases.json were run through the old CLI's own code: SyncDir
// from cloudinary_cli/modules/sync.py (1.18), with query_cld_folder, walk_dir, the duplicate
// rule, the name map and get_default_upload_options all real, and only the network replaced
// (search answered from the case's "remote", uploads and downloads recorded instead of sent,
// deletions recorded). "old" is what that code decided. Each case here is built with Build
// and must decide the same, except where oldDifferences says why not.

type oldCase struct {
	Name          string                     `json:"name"`
	Mode          Mode                       `json:"mode"`
	Direction     string                     `json:"direction"`
	RemoteFolder  string                     `json:"remote_folder"`
	Status        string                     `json:"status"`
	IncludeHidden bool                       `json:"include_hidden"`
	Local         map[string]string          `json:"local"`
	Remote        []json.RawMessage          `json:"remote"`
	NameMap       *string                    `json:"namemap"`
	UploadResults map[string]json.RawMessage `json:"upload_results"`
	Old           oldOutcome                 `json:"old"`
}

type oldOutcome struct {
	Uploads []struct {
		Rel     string  `json:"rel"`
		Options [][]any `json:"options"`
	} `json:"uploads"`
	Downloads []struct {
		AssetID string `json:"asset_id"`
		Local   string `json:"local"`
	} `json:"downloads"`
	Deletes      []string          `json:"deletes"`
	DeletedLocal []string          `json:"deleted_local"`
	Synced       int               `json:"synced"`
	Search       json.RawMessage   `json:"search"`
	NameMapAfter *string           `json:"namemap_after"`
	RemoteKeys   map[string]string `json:"remote_keys"`
}

// outcome is the comparable part of a plan.
type outcome struct {
	Uploads      map[string][]Param // local Rel → params
	Downloads    map[string]string  // asset ID → local path
	Deletes      []string           // public IDs
	DeletedLocal []string           // local keys
	Synced       int
	Conflicts    []string // keys, Go only
}

// oldDifferences are the cases where Build deliberately decides otherwise, and how.
var oldDifferences = map[string]struct {
	why  string
	edit func(*outcome)
}{
	"local_dup_keys": {
		"two local files with one name are conflicts; the old code kept whichever os.walk listed last",
		func(o *outcome) {
			o.Uploads = map[string][]Param{}
			o.Synced = 0
			o.Conflicts = []string{"a.jpg", "a.jpg", "a.jpg", "b.tiff", "b.tiff"}
		},
	},
	"hostile_pull": {
		"a remote name that leaves the local folder is a conflict; the old code wrote ../x.jpg",
		func(o *outcome) {
			delete(o.Downloads, "1")
			o.Conflicts = []string{"../x.jpg"}
		},
	},
	"namemap_fixed_changed_pull": {
		"a changed file with a sanitised remote name is downloaded over the local file; the old code wrote it under the remote name, beside the local one",
		func(o *outcome) { o.Downloads["1"] = "my file.jpeg" },
	},
}

func oldParams(options [][]any) (rt string, out []Param) {
	for _, kv := range options {
		k := kv[0].(string)
		switch v := kv[1].(type) {
		case bool:
			if v {
				out = append(out, Param{k, "1"})
			} else {
				out = append(out, Param{k, "0"})
			}
		case string:
			if k == "resource_type" {
				rt = v
				continue
			}
			if v != "" {
				out = append(out, Param{k, v})
			}
		default:
			panic(fmt.Sprintf("unexpected option %v", kv))
		}
	}
	return rt, out
}

func loadOldCases(t *testing.T) []oldCase {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "oldcli_cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Cases []oldCase `json:"cases"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Cases) == 0 {
		t.Fatal("no cases")
	}
	return doc.Cases
}

func parseAssets(t *testing.T, raws []json.RawMessage) []RemoteAsset {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"resources": raws})
	assets, _, err := ParseSearchPage(body)
	if err != nil {
		t.Fatal(err)
	}
	return assets
}

// foldedOutcomes are what Build decides for the cases whose local names differ only in letter
// case, where the file system keeps those names as one file (macOS, Windows): the old CLI's
// outcome was recorded on a case-sensitive one and cannot be set up there. The files are
// written in name order, so the first spelling and the last content win.
var foldedOutcomes = map[string]outcome{
	// a.JPG (written first) holds "A", a.jpg's content: in sync with f/a. b.tif and b.tiff
	// still collide.
	"local_dup_keys": {Uploads: map[string][]Param{}, Downloads: map[string]string{}, Synced: 1,
		Conflicts: []string{"b.tiff", "b.tiff"}},
}

// foldCollides reports whether two of names differ only in letter case.
func foldCollides(names map[string]string) bool {
	seen := map[string]bool{}
	for n := range names {
		if seen[strings.ToLower(n)] {
			return true
		}
		seen[strings.ToLower(n)] = true
	}
	return false
}

func TestAgainstOldCLI(t *testing.T) {
	for _, c := range loadOldCases(t) {
		testAgainstOldCLI(t, c, c.Name, false)
		if foldCollides(c.Local) {
			// The case-insensitive branch, simulated, so it runs on every machine.
			testAgainstOldCLI(t, c, c.Name+"/case-insensitive (simulated)", true)
		}
	}
}

func testAgainstOldCLI(t *testing.T, c oldCase, name string, fold bool) {
	t.Helper()
	{
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			rels := make([]string, 0, len(c.Local))
			for rel := range c.Local {
				rels = append(rels, rel)
			}
			sort.Strings(rels)
			for _, rel := range rels {
				content := c.Local[rel]
				if fold {
					rel = foldedRel(root, rel)
				}
				p := filepath.Join(root, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			folded := foldCollides(c.Local) && (fold || fsnametest.FoldsCase(fsname.OS{}, root))
			if c.NameMap != nil {
				if err := os.WriteFile(filepath.Join(root, MetaFile), []byte(*c.NameMap), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			local, problems, err := Walk(root, c.IncludeHidden)
			if err != nil || len(problems) != 0 {
				t.Fatalf("Walk: %v %v", err, problems)
			}
			nm, warn := LoadNameMap(root)
			if warn != "" {
				t.Fatalf("name map warning: %s", warn)
			}
			remote := parseAssets(t, c.Remote)

			// The search request, as the old code built it.
			got, _ := json.Marshal(NewSearchRequest(c.RemoteFolder, c.Mode, c.Status))
			var gotM, wantM map[string]any
			_ = json.Unmarshal(got, &gotM)
			_ = json.Unmarshal(c.Old.Search, &wantM)
			if !reflect.DeepEqual(gotM, wantM) {
				t.Errorf("search request = %s, old %s", got, c.Old.Search)
			}

			plan, err := Build(Input{Direction: c.Direction, Mode: c.Mode, RemoteFolder: c.RemoteFolder,
				Local: local, Remote: remote, NameMap: nm})
			if err != nil {
				t.Fatal(err)
			}

			want := outcome{Uploads: map[string][]Param{}, Downloads: map[string]string{},
				Deletes: c.Old.Deletes, DeletedLocal: c.Old.DeletedLocal, Synced: c.Old.Synced}
			for _, u := range c.Old.Uploads {
				rt, ps := oldParams(u.Options)
				if rt != "auto" {
					t.Fatalf("old resource_type %q", rt)
				}
				want.Uploads[u.Rel] = ps
			}
			for _, d := range c.Old.Downloads {
				want.Downloads[d.AssetID] = d.Local
			}
			norm(&want)
			if d, ok := oldDifferences[c.Name]; ok {
				before := clone(want)
				d.edit(&want)
				norm(&want)
				if reflect.DeepEqual(before, want) {
					t.Fatalf("difference %q changes nothing", d.why)
				}
			}
			if folded {
				want = foldedOutcomes[c.Name]
				norm(&want)
			}
			if gotO := planOutcome(t, plan); !reflect.DeepEqual(gotO, want) {
				t.Errorf("plan differs from the old CLI\n got: %+v\nwant: %+v\nitems: %s", gotO, want, dump(plan))
			}

			// The remote names after the duplicate rule, where nothing conflicts.
			if _, differs := oldDifferences[c.Name]; !differs && !folded {
				b := &builder{in: Input{Mode: c.Mode, Remote: remote, Local: local}, folder: trimSlash(c.RemoteFolder),
					consumedLocal: map[string]bool{}, consumedRemote: map[*RemoteAsset]bool{}}
				b.locals()
				b.remotes()
				keys := map[string]string{}
				for k, e := range b.remote {
					keys[k] = e.a.AssetID
				}
				if !reflect.DeepEqual(keys, c.Old.RemoteKeys) {
					t.Errorf("remote names = %v, old %v", keys, c.Old.RemoteKeys)
				}
			}

			// The name map the old code left after a push.
			if c.Direction == Push {
				uploaded := map[string]string{}
				for rel, raw := range c.UploadResults {
					a := parseAssets(t, []json.RawMessage{raw})[0]
					uploaded[Key(rel)] = RemoteKey(a, c.RemoteFolder, c.Mode)
				}
				next, write := NextNameMap(plan.NameMap, local, uploaded)
				before := ""
				if c.NameMap != nil {
					before = *c.NameMap
				}
				after := ""
				if c.Old.NameMapAfter != nil {
					after = *c.Old.NameMapAfter
				}
				if oldWrote := after != before; write != oldWrote {
					t.Errorf("NextNameMap write = %v, the old code wrote: %v", write, oldWrote)
				}
				if write {
					var oldMap map[string]string
					if err := json.Unmarshal([]byte(after), &oldMap); err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(map[string]string(next), oldMap) {
						t.Errorf("name map = %v, old %v", next, oldMap)
					}
				}
			}
		})
	}
}

func trimSlash(s string) string {
	for len(s) > 0 && s[0] == '/' {
		s = s[1:]
	}
	for len(s) > 0 && s[len(s)-1] == '/' {
		s = s[:len(s)-1]
	}
	return s
}

func planOutcome(t *testing.T, p Plan) outcome {
	t.Helper()
	o := outcome{Uploads: map[string][]Param{}, Downloads: map[string]string{}}
	for _, it := range p.Items {
		switch it.Action {
		case Upload:
			if it.ResourceType != "auto" {
				t.Errorf("%s: resource type %q", it.Key, it.ResourceType)
			}
			o.Uploads[it.Local.Rel] = it.Params
		case Download:
			o.Downloads[it.Remote.AssetID] = it.Target
		case DeleteRemote:
			o.Deletes = append(o.Deletes, it.Remote.PublicID)
		case DeleteLocal:
			o.DeletedLocal = append(o.DeletedLocal, it.Key)
		case InSync:
			o.Synced++
		case Conflict:
			o.Conflicts = append(o.Conflicts, it.Key)
		}
	}
	norm(&o)
	return o
}

func norm(o *outcome) {
	for _, s := range []*[]string{&o.Deletes, &o.DeletedLocal, &o.Conflicts} {
		if len(*s) == 0 {
			*s = nil
		}
		sort.Strings(*s)
	}
}

func clone(o outcome) outcome {
	c := o
	c.Uploads = map[string][]Param{}
	for k, v := range o.Uploads {
		c.Uploads[k] = v
	}
	c.Downloads = map[string]string{}
	for k, v := range o.Downloads {
		c.Downloads[k] = v
	}
	c.Conflicts = append([]string(nil), o.Conflicts...)
	return c
}

func dump(p Plan) string {
	s := ""
	for _, it := range p.Items {
		rel, id := "", ""
		if it.Local != nil {
			rel = it.Local.Rel
		}
		if it.Remote != nil {
			id = it.Remote.AssetID
		}
		s += fmt.Sprintf("\n  %-14s %-20q local=%q remote=%q target=%q (%s)", it.Action, it.Key, rel, id, it.Target, it.Reason)
	}
	return s
}

// foldedRel is rel with each segment spelt as an existing entry under root that differs from
// it only in letter case, as a case-insensitive file system resolves it.
func foldedRel(root, rel string) string {
	dir := root
	segs := strings.Split(rel, "/")
	for i, seg := range segs {
		ents, _ := os.ReadDir(dir)
		for _, e := range ents {
			if strings.EqualFold(e.Name(), seg) {
				segs[i] = e.Name()
				break
			}
		}
		dir = filepath.Join(dir, segs[i])
	}
	return strings.Join(segs, "/")
}
