package syncplan

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private/privatetest"
)

func TestRecordPath(t *testing.T) {
	a := RecordPath("/cache", "cloud", "/f/", "/home/u/pics")
	if a != RecordPath("/cache", "cloud", "f", "/home/u/pics") {
		t.Error("slashes around the remote folder change the path")
	}
	if !strings.HasPrefix(a, filepath.Join("/cache", "cld", "sync")+string(filepath.Separator)) || !strings.HasSuffix(a, ".json") {
		t.Errorf("path %q", a)
	}
	if len(filepath.Base(a)) != 64+len(".json") {
		t.Errorf("name %q is not a sha256", filepath.Base(a))
	}
	others := []string{
		RecordPath("/cache", "cloud2", "f", "/home/u/pics"),
		RecordPath("/cache", "cloud", "g", "/home/u/pics"),
		RecordPath("/cache", "cloud", "f", "/home/u/pics2"),
		// No ambiguity from joining the three.
		RecordPath("/cache", "cloudf", "", "/home/u/pics"),
	}
	for _, o := range others {
		if o == a {
			t.Errorf("collision: %q", o)
		}
	}
}

func TestRecordSaveLoad(t *testing.T) {
	cache := t.TempDir()
	p := RecordPath(cache, "demo", "f", "/l")
	r := LoadRecord(p, "demo", "f", "/l")
	if len(r.Entries) != 0 || r.Version != RecordVersion || r.Cloud != "demo" {
		t.Fatalf("missing record: %+v", r)
	}
	e := Entry{MD5: "abc", Size: 3, AssetID: "id1", PublicID: "f/a", ResourceType: "image", Type: "upload", UploadedAt: "2026-11-18T10:00:00Z"}
	r.Put("a.jpg", e)
	r.Put("b.jpg", Entry{MD5: "def", AssetID: "id2"})
	r.Put("c.jpg", Entry{MD5: "ghi", AssetID: "id3"})
	r.Delete("c.jpg")
	r.Prune([]string{"a.jpg", "zzz"})
	if err := r.Save(p); err != nil {
		t.Fatal(err)
	}
	got := LoadRecord(p, "demo", "/f/", "/l")
	if !reflect.DeepEqual(got.Entries, map[string]Entry{"a.jpg": e}) {
		t.Fatalf("entries %+v", got.Entries)
	}
	privatetest.File(t, p)
	privatetest.Dir(t, filepath.Dir(p))
	entries, _ := os.ReadDir(filepath.Dir(p))
	if len(entries) != 1 {
		t.Errorf("%d files in the record folder", len(entries))
	}
}

// The record holds names, sizes, MD5 values and asset identifiers, and no field that could
// carry a credential, URL or signature.
func TestRecordHoldsNoSecretField(t *testing.T) {
	cache := t.TempDir()
	p := RecordPath(cache, "demo", "f", "/l")
	r := LoadRecord(p, "demo", "f", "/l")
	r.Put("a.jpg", Entry{MD5: "m", Size: 1, AssetID: "i", PublicID: "p", ResourceType: "image", Type: "upload", UploadedAt: "t",
		Sent: "s", Version: 2, Replaced: []string{"r"}})
	if err := r.Save(p); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		t.Fatal(err)
	}
	var entries map[string]map[string]any
	if err := json.Unmarshal(top["entries"], &entries); err != nil {
		t.Fatal(err)
	}
	fields := []string{}
	for k := range top {
		fields = append(fields, k)
	}
	for k := range entries["a.jpg"] {
		fields = append(fields, "entries."+k)
	}
	sort.Strings(fields)
	want := []string{"cloud", "entries", "entries.asset_id", "entries.md5", "entries.public_id",
		"entries.replaced_etags", "entries.resource_type", "entries.sent_md5", "entries.size", "entries.type",
		"entries.uploaded_at", "entries.version", "local_root", "remote_folder", "version"}
	if !reflect.DeepEqual(fields, want) {
		t.Fatalf("fields %v", fields)
	}
	for _, bad := range []string{"secret", "key", "token", "signature", "password", "url", "cloudinary://"} {
		for _, f := range fields {
			if strings.Contains(strings.ToLower(f), bad) && f != "entries.public_id" && f != "entries.asset_id" {
				t.Errorf("field %q looks like it could hold a secret", f)
			}
		}
	}
}

func TestLoadRecordIgnoresBadRecords(t *testing.T) {
	cache := t.TempDir()
	p := RecordPath(cache, "demo", "f", "/l")
	good := LoadRecord(p, "demo", "f", "/l")
	good.Put("a.jpg", Entry{MD5: "m", AssetID: "i"})
	if err := good.Save(p); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(p)
	if len(LoadRecord(p, "demo", "f", "/l").Entries) != 1 {
		t.Fatal("good record not read")
	}
	// Another cloud, folder or root named in the file, with the same path: ignored.
	for _, args := range [][3]string{{"other", "f", "/l"}, {"demo", "g", "/l"}, {"demo", "f", "/m"}} {
		if r := LoadRecord(p, args[0], args[1], args[2]); len(r.Entries) != 0 || r.Cloud != args[0] {
			t.Errorf("%v: %+v", args, r)
		}
	}
	for name, content := range map[string]string{
		"malformed":     "{not json",
		"truncated":     string(data[:len(data)/2]),
		"wrong version": strings.Replace(string(data), `"version":1`, `"version":2`, 1),
		"not an object": "[]",
		"empty":         "",
	} {
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if r := LoadRecord(p, "demo", "f", "/l"); len(r.Entries) != 0 || r.Entries == nil {
			t.Errorf("%s: %+v", name, r)
		}
	}
	// Unreadable: a folder where the file should be.
	dir := filepath.Join(cache, "dir.json")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if r := LoadRecord(dir, "demo", "f", "/l"); len(r.Entries) != 0 {
		t.Errorf("unreadable: %+v", r)
	}
	// Saving where the folder cannot be made is an IO error with a fix.
	blocker := filepath.Join(cache, "blocker")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err := good.Save(filepath.Join(blocker, "x", "r.json"))
	assertIO(t, err)
}

func TestNeedsConfirm(t *testing.T) {
	now := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	at := func(d time.Duration) string { return now.Add(-d).Format(time.RFC3339) }
	r := &Record{Entries: map[string]Entry{
		"a.jpg": {MD5: "ma", AssetID: "ida", UploadedAt: at(time.Minute)},        // not listed: check it
		"b.jpg": {MD5: "old", AssetID: "idb", UploadedAt: at(time.Minute)},       // changed since: check it too
		"c.jpg": {MD5: "mc", AssetID: "idc", UploadedAt: at(time.Minute)},        // listed: no
		"d.jpg": {MD5: "md", AssetID: "", UploadedAt: at(time.Minute)},           // no asset ID: no
		"e.jpg": {MD5: "me", AssetID: "ida", UploadedAt: at(time.Minute)},        // same asset twice: once
		"g.jpg": {MD5: "mg", AssetID: "idg", UploadedAt: at(time.Minute)},        // no local file: no
		"h.jpg": {MD5: "mh", AssetID: "idh", UploadedAt: at(RecordWindow)},       // too old: no
		"i.jpg": {MD5: "mi", AssetID: "idi"},                                     // no time: no
		"j.jpg": {MD5: "mj", AssetID: "idj", UploadedAt: at(RecordWindow - 1e9)}, // just inside: check
	}}
	local := []LocalFile{{Rel: "a.JPEG", MD5: "ma"}, {Rel: "b.jpg", MD5: "mb"}, {Rel: "c.jpg", MD5: "mc"},
		{Rel: "d.jpg", MD5: "md"}, {Rel: "e.jpg", MD5: "me"}, {Rel: "h.jpg", MD5: "mh"}, {Rel: "i.jpg", MD5: "mi"}, {Rel: "j.jpg", MD5: "mj"}}
	got := r.NeedsConfirm(local, []RemoteAsset{{AssetID: "idc"}}, now)
	if !reflect.DeepEqual(got, []string{"ida", "idb", "idj"}) {
		t.Errorf("NeedsConfirm = %v", got)
	}
	var nilRec *Record
	if nilRec.NeedsConfirm(local, nil, now) != nil {
		t.Error("nil record")
	}
	if got := r.NeedsConfirm(local, nil, time.Time{}); got != nil {
		t.Errorf("no clock: %v", got)
	}
	r.PruneStale(now)
	keys := make([]string, 0, len(r.Entries))
	for k := range r.Entries {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if !reflect.DeepEqual(keys, []string{"a.jpg", "b.jpg", "c.jpg", "d.jpg", "e.jpg", "g.jpg", "j.jpg"}) {
		t.Errorf("after PruneStale: %v", keys)
	}
}
