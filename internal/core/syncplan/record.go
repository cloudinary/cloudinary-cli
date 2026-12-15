package syncplan

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private"
)

// RecordVersion is the version of the record file this code reads and writes.
const RecordVersion = 1

// Record is what earlier pushes of one local folder to one remote folder of one cloud
// uploaded. It lives under the user cache directory, never
// in the synced folder, and holds names, sizes, MD5 values and asset identifiers only: no
// credential, URL or signature.
type Record struct {
	Version      int    `json:"version"`
	Cloud        string `json:"cloud"`
	RemoteFolder string `json:"remote_folder"`
	LocalRoot    string `json:"local_root"`
	// Entries are keyed by the local file's Key.
	Entries map[string]Entry `json:"entries"`
}

// Entry is one uploaded file.
type Entry struct {
	// MD5 is the stored asset's etag from the upload's answer, else the MD5 sync sent.
	MD5          string `json:"md5"`
	Size         int64  `json:"size"`
	AssetID      string `json:"asset_id"`
	PublicID     string `json:"public_id"`
	ResourceType string `json:"resource_type"`
	Type         string `json:"type"`
	UploadedAt   string `json:"uploaded_at"`
	// Sent is the MD5 of the bytes sync sent: the local file's when it was uploaded. Version is
	// the asset's version in the upload's answer (0 when it gave none). Replaced are the etags
	// of the contents this machine's uploads replaced on that asset within RecordWindow, oldest
	// first, at most MaxReplaced: what a search listing that has not caught up may still show
	// for it. Entries written before these fields existed have none of them.
	Sent     string   `json:"sent_md5,omitempty"`
	Version  int64    `json:"version,omitempty"`
	Replaced []string `json:"replaced_etags,omitempty"`
}

// MaxReplaced is how many replaced etags an entry keeps.
const MaxReplaced = 8

// SentMD5 is the MD5 of what sync sent for the entry: Sent, or MD5 for an entry without it.
func (e Entry) SentMD5() string {
	if e.Sent != "" {
		return e.Sent
	}
	return e.MD5
}

// laggingListing reports whether listed asset a, which file f is matched to, may be the
// entry's own upload as a search index that has not caught up still lists it: a is the asset
// the entry names, f still holds what sync sent, the upload's answer gave f's MD5 as the etag
// (MD5 is that etag; the MD5 sent when the answer had none), the entry knows the version that
// upload made, and the listing shows content (an etag other than f's) that this machine's uploads
// replaced on that asset. It says nothing about freshness: see Fresh.
func (e Entry) laggingListing(f LocalFile, a RemoteAsset) bool {
	return e.AssetID != "" && a.AssetID == e.AssetID && e.Version != 0 && f.MD5 != "" && e.SentMD5() == f.MD5 &&
		e.MD5 == f.MD5 &&
		a.ETag != "" && a.ETag != f.MD5 && slices.Contains(e.Replaced, a.ETag)
}

// RecordPath is <cacheDir>/cld/sync/<sha256 of cloud, remote folder and local root>.json.
// The remote folder is taken without slashes at either end, as sync uses it.
func RecordPath(cacheDir, cloud, remoteFolder, localRootAbs string) string {
	id, _ := json.Marshal([]string{cloud, strings.Trim(remoteFolder, "/"), localRootAbs})
	sum := sha256.Sum256(id)
	return filepath.Join(cacheDir, "cld", "sync", hex.EncodeToString(sum[:])+".json")
}

// newRecord is an empty record for the three names.
func newRecord(cloud, remoteFolder, localRootAbs string) *Record {
	return &Record{Version: RecordVersion, Cloud: cloud, RemoteFolder: strings.Trim(remoteFolder, "/"),
		LocalRoot: localRootAbs, Entries: map[string]Entry{}}
}

// LoadRecord reads the record at path. A record that is missing, unreadable, malformed, of
// another version, or names another cloud, remote folder or local folder is ignored: the
// result is an empty record for the names given, never an error.
func LoadRecord(path, cloud, remoteFolder, localRootAbs string) *Record {
	empty := newRecord(cloud, remoteFolder, localRootAbs)
	data, err := os.ReadFile(path)
	if err != nil {
		return empty
	}
	var r Record
	if json.Unmarshal(data, &r) != nil {
		return empty
	}
	if r.Version != RecordVersion || r.Cloud != empty.Cloud || r.RemoteFolder != empty.RemoteFolder ||
		r.LocalRoot != empty.LocalRoot {
		return empty
	}
	if r.Entries == nil {
		r.Entries = map[string]Entry{}
	}
	return &r
}

// Put records an upload of the file with local key k.
func (r *Record) Put(k string, e Entry) {
	if r.Entries == nil {
		r.Entries = map[string]Entry{}
	}
	r.Entries[k] = e
}

// PutUpload records the upload of the file with local key k, which replaced content with etag
// replaced on the same asset ("" for none, or not known). When the entry it supersedes names
// the same asset and is Fresh at now, that entry's replaced etags and what it sent are kept as
// replaced too: until the search index catches up, the listing may show any of them.
func (r *Record) PutUpload(k string, e Entry, replaced string, now time.Time) {
	var prev []string
	if old, ok := r.Entries[k]; ok && old.AssetID != "" && old.AssetID == e.AssetID && old.Fresh(now) {
		prev = append(prev, old.Replaced...)
		prev = append(prev, old.SentMD5(), old.MD5)
	}
	prev = append(prev, replaced)
	// Each etag once, at its newest place: the one replaced now (what the listing shows) comes
	// last, so the cap drops it last.
	var out []string
	for i, p := range prev {
		if p == "" || p == e.MD5 || p == e.SentMD5() || slices.Contains(prev[i+1:], p) {
			continue
		}
		out = append(out, p)
	}
	if len(out) > MaxReplaced {
		out = out[len(out)-MaxReplaced:]
	}
	e.Replaced = out
	r.Put(k, e)
}

// Delete forgets the file with local key k.
func (r *Record) Delete(k string) { delete(r.Entries, k) }

// Prune keeps only the entries whose key is in keys (the files present locally).
func (r *Record) Prune(keys []string) {
	keep := make(map[string]bool, len(keys))
	for _, k := range keys {
		keep[k] = true
	}
	for k := range r.Entries {
		if !keep[k] {
			delete(r.Entries, k)
		}
	}
}

// Fresh reports whether the entry was written less than RecordWindow before now (and not after
// it). An entry without a readable time, and any entry when now is zero, is not fresh.
func (e Entry) Fresh(now time.Time) bool {
	if now.IsZero() {
		return false
	}
	t, err := time.Parse(time.RFC3339, e.UploadedAt)
	if err != nil {
		return false
	}
	age := now.Sub(t)
	return age >= -time.Minute && age < RecordWindow
}

// PruneStale forgets the entries that are not Fresh at now: once the search index has had
// time to catch up, the listing alone decides.
func (r *Record) PruneStale(now time.Time) {
	for k, e := range r.Entries {
		if !e.Fresh(now) {
			delete(r.Entries, k)
		}
	}
}

// NeedsConfirm returns, sorted and once each, the asset IDs the caller should fetch from the
// service (resources/by_asset_ids) before Build: those of fresh entries (see Fresh) recorded for
// a present local file and either missing from the listing, whether or not the file changed
// since (a changed file may replace the asset in place), or listed with content this
// machine's uploads replaced while the file still holds what sync sent (the listing has not
// caught up with a replacement). Pass what the service returns as Input.Confirmed; Build
// checks each asset's content or version, and its place.
func (r *Record) NeedsConfirm(local []LocalFile, remote []RemoteAsset, now time.Time) []string {
	unlisted, lagging := r.ConfirmIDs(local, remote, now)
	out := append(unlisted, lagging...)
	sort.Strings(out)
	return out
}

// ConfirmIDs is NeedsConfirm in two lists, each sorted: unlisted are the assets missing from
// the listing, lagging those listed with content this machine's uploads replaced. A failed read
// of the lagging ones can be left out (the listing then decides, as without a record); a failed
// read of the unlisted ones cannot (without them sync would upload a second asset).
func (r *Record) ConfirmIDs(local []LocalFile, remote []RemoteAsset, now time.Time) (unlisted, lagging []string) {
	if r == nil {
		return nil, nil
	}
	listed := map[string][]RemoteAsset{}
	for _, a := range remote {
		listed[a.AssetID] = append(listed[a.AssetID], a)
	}
	seen := map[string]bool{}
	for _, f := range local {
		e, ok := r.Entries[Key(f.Rel)]
		if !ok || e.AssetID == "" || !e.Fresh(now) || seen[e.AssetID] {
			continue
		}
		as, isListed := listed[e.AssetID]
		switch {
		case !isListed:
			unlisted = append(unlisted, e.AssetID)
		case slices.ContainsFunc(as, func(a RemoteAsset) bool { return e.laggingListing(f, a) }):
			lagging = append(lagging, e.AssetID)
		default:
			continue
		}
		seen[e.AssetID] = true
	}
	sort.Strings(unlisted)
	sort.Strings(lagging)
	return unlisted, lagging
}

// Save writes the record to path atomically (a temporary file in the same folder, then a
// rename), mode 0600, creating the folder with mode 0700.
func (r *Record) Save(path string) error {
	dir := filepath.Dir(path)
	if err := private.MkdirAll(dir); err != nil {
		return ioErr(fmt.Sprintf("cannot create the sync record folder %q: %v", dir, err), "Check the cache folder's permissions")
	}
	if r.Entries == nil {
		r.Entries = map[string]Entry{}
	}
	data, err := json.Marshal(r)
	if err != nil {
		return ioErr(fmt.Sprintf("cannot encode the sync record: %v", err), clierr.ReportFix)
	}
	tmp, err := private.CreateTemp(dir, ".record-*.tmp")
	if err != nil {
		return ioErr(fmt.Sprintf("cannot write the sync record in %q: %v", dir, err), "Check the cache folder's permissions")
	}
	name := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = tmp.Close()
			_ = os.Remove(name)
		}
	}()
	fail := func(err error) error {
		return ioErr(fmt.Sprintf("cannot write the sync record %q: %v", path, err), "Check the cache folder and the disk")
	}
	if err := private.Restrict(tmp); err != nil {
		return fail(err)
	}
	if _, err := tmp.Write(data); err != nil {
		return fail(err)
	}
	if err := tmp.Sync(); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		return fail(err)
	}
	if err := os.Rename(name, path); err != nil {
		return fail(err)
	}
	ok = true
	return nil
}
