package syncplan

import (
	"reflect"
	"testing"
	"time"
)

// What the record keeps of a replacement, and how it bridges a listing that still shows the
// asset's previous content.

func TestPutUploadKeepsReplacedContent(t *testing.T) {
	now := testNow
	at := func(d time.Duration) string { return now.Add(-d).Format(time.RFC3339) }
	r := &Record{Entries: map[string]Entry{}}
	r.PutUpload("a", Entry{MD5: "v1", Sent: "v1", AssetID: "x", Version: 1, UploadedAt: at(time.Minute)}, "", now)
	if got := r.Entries["a"].Replaced; got != nil {
		t.Errorf("a new upload replaced %v", got)
	}
	r.PutUpload("a", Entry{MD5: "v2", Sent: "v2", AssetID: "x", Version: 2, UploadedAt: at(0)}, "", now)
	if got := r.Entries["a"].Replaced; !reflect.DeepEqual(got, []string{"v1"}) {
		t.Errorf("replaced %v, want the earlier upload's content", got)
	}
	r.PutUpload("a", Entry{MD5: "v3", Sent: "v3", AssetID: "x", Version: 3, UploadedAt: at(0)}, "v2", now)
	if got := r.Entries["a"].Replaced; !reflect.DeepEqual(got, []string{"v1", "v2"}) {
		t.Errorf("replaced %v", got)
	}
	// Back to content replaced before: it is what the asset holds now, not replaced.
	r.PutUpload("a", Entry{MD5: "v1", Sent: "v1", AssetID: "x", Version: 4, UploadedAt: at(0)}, "v3", now)
	if got := r.Entries["a"].Replaced; !reflect.DeepEqual(got, []string{"v2", "v3"}) {
		t.Errorf("replaced %v", got)
	}
	// Another asset, or a stale entry: nothing is carried over.
	r.PutUpload("a", Entry{MD5: "w", Sent: "w", AssetID: "y", Version: 5, UploadedAt: at(0)}, "z", now)
	if got := r.Entries["a"].Replaced; !reflect.DeepEqual(got, []string{"z"}) {
		t.Errorf("another asset: replaced %v", got)
	}
	r.Entries["a"] = Entry{MD5: "w", Sent: "w", AssetID: "y", Replaced: []string{"q"}, UploadedAt: at(RecordWindow)}
	r.PutUpload("a", Entry{MD5: "w2", Sent: "w2", AssetID: "y", Version: 6, UploadedAt: at(0)}, "", now)
	if got := r.Entries["a"].Replaced; got != nil {
		t.Errorf("stale entry carried over: %v", got)
	}
	// At most MaxReplaced, the newest kept.
	for i := 0; i < MaxReplaced+3; i++ {
		r.PutUpload("b", Entry{MD5: string(rune('a' + i)), AssetID: "z", UploadedAt: at(0)}, "", now)
	}
	if got := r.Entries["b"].Replaced; len(got) != MaxReplaced || got[len(got)-1] != string(rune('a'+MaxReplaced+1)) {
		t.Errorf("replaced %v", got)
	}
}

func TestBuildOwnReplacementUnderIndexLag(t *testing.T) {
	f := lf("a.jpg", "v2")
	entry := Entry{MD5: md5hex("v2"), Sent: md5hex("v2"), AssetID: "1", Version: 7, Replaced: []string{md5hex("v1")},
		UploadedAt: testNow.Add(-time.Minute).Format(time.RFC3339)}
	listed := map[Mode]RemoteAsset{ModeFixed: fixedImg("1", "f/a", "v1"), ModeDynamic: dynImg("1", "f", "a", "v1")}
	for _, mode := range []Mode{ModeFixed, ModeDynamic} {
		for _, dir := range []string{Push, Pull} {
			cases := []struct {
				name    string
				entry   func(Entry) Entry
				listing func(RemoteAsset) RemoteAsset
				byID    func(RemoteAsset) RemoteAsset
				inSync  bool
				// fixedInSync is the expectation in fixed folder mode, where the asset folder and
				// display name do not place an asset.
				fixedInSync bool
			}{
				{name: "listing lags", inSync: true},
				{name: "another version", byID: func(a RemoteAsset) RemoteAsset { a.Version = 8; return a }},
				{name: "no version", byID: func(a RemoteAsset) RemoteAsset { a.Version = 0; return a }},
				{name: "not confirmed", byID: func(a RemoteAsset) RemoteAsset { a.AssetID = "2"; return a }},
				{name: "moved", byID: func(a RemoteAsset) RemoteAsset { a.PublicID, a.AssetFolder = "g/a", "g"; return a }},
				{name: "moved to another asset folder, same version", byID: func(a RemoteAsset) RemoteAsset { a.AssetFolder = "g"; return a },
					fixedInSync: true},
				{name: "renamed, same version", byID: func(a RemoteAsset) RemoteAsset { a.DisplayName = "b"; return a }, fixedInSync: true},
				{name: "answer etag not the bytes sent", entry: func(e Entry) Entry { e.MD5 = md5hex("transformed"); return e }},
				{name: "third content listed", listing: func(a RemoteAsset) RemoteAsset { a.ETag = md5hex("v3"); return a }},
				{name: "changed locally", entry: func(e Entry) Entry { e.Sent = md5hex("v0"); return e }},
				{name: "stale entry", entry: func(e Entry) Entry {
					e.UploadedAt = testNow.Add(-RecordWindow).Format(time.RFC3339)
					return e
				}},
				{name: "entry without version", entry: func(e Entry) Entry { e.Version = 0; return e }},
				{name: "entry for another asset", entry: func(e Entry) Entry { e.AssetID = "9"; return e }},
			}
			for _, c := range cases {
				e, l := entry, listed[mode]
				if c.entry != nil {
					e = c.entry(e)
				}
				if c.listing != nil {
					l = c.listing(l)
				}
				a := listed[mode]
				a.ETag, a.Version = "", 7 // by asset ID: a version, no etag
				if c.byID != nil {
					a = c.byID(a)
				}
				rec := &Record{Entries: map[string]Entry{"a.jpg": e}}
				ids := rec.NeedsConfirm([]LocalFile{f}, []RemoteAsset{l}, testNow)
				p, err := Build(Input{Direction: dir, Mode: mode, RemoteFolder: "f", Local: []LocalFile{f},
					Remote: []RemoteAsset{l}, Record: rec, Confirmed: map[string]RemoteAsset{a.AssetID: a}, Now: testNow})
				if err != nil {
					t.Fatal(err)
				}
				got := p.Items[0].Action
				want := c.inSync || mode == ModeFixed && c.fixedInSync
				if want != (got == InSync) {
					t.Errorf("%s %s %s: %s (%s)", mode, dir, c.name, got, p.Items[0].Reason)
				}
				// Asked by ID when the listing may be lagging behind this machine's upload (or, as
				// before, when the entry's asset is not listed at all).
				wantAsk := c.entry == nil && c.listing == nil || c.name == "entry for another asset"
				if (len(ids) == 1) != wantAsk {
					t.Errorf("%s %s %s: NeedsConfirm %v", mode, dir, c.name, ids)
				}
			}
		}
	}
}

// resources/by_asset_ids gives a version and no etag: a confirmed asset written since the
// recorded upload (another version) is not taken for the recorded content.
func TestBridgeChecksVersion(t *testing.T) {
	f := lf("a.jpg", "v1")
	for _, c := range []struct {
		version int64
		inSync  bool
	}{{7, true}, {0, true}, {8, false}} {
		a := dynImg("1", "f", "a", "")
		a.Version = c.version
		rec := &Record{Entries: map[string]Entry{"a.jpg": {MD5: md5hex("v1"), AssetID: "1", Version: 7,
			UploadedAt: testNow.Add(-time.Minute).Format(time.RFC3339)}}}
		p, err := Build(Input{Direction: Push, Mode: ModeDynamic, RemoteFolder: "f", Local: []LocalFile{f}, Record: rec,
			Confirmed: map[string]RemoteAsset{"1": a}, Now: testNow})
		if err != nil {
			t.Fatal(err)
		}
		if got := p.Items[0].Action == InSync; got != c.inSync {
			t.Errorf("version %d: %s (%s)", c.version, p.Items[0].Action, p.Items[0].Reason)
		}
	}
}

func TestParseVersion(t *testing.T) {
	as, _, err := ParseSearchPage([]byte(`{"resources":[{"asset_id":"1","version":1796211400},{"asset_id":"2","version":"x"}]}`))
	if err != nil || as[0].Version != 1796211400 || as[1].Version != 0 {
		t.Errorf("%v %+v", err, as)
	}
}
