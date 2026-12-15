package syncplan

import (
	"fmt"
	"path"
	"runtime"
	"sort"
	"strings"
	"time"
)

// Action is what the plan does with one item.
type Action string

// The actions of a plan.
const (
	Upload       Action = "upload"
	Download     Action = "download"
	DeleteRemote Action = "delete-remote"
	DeleteLocal  Action = "delete-local"
	InSync       Action = "in-sync"
	Conflict     Action = "conflict"
	// Skip is an asset left alone because its local path would be hidden and -H was not
	// given: the walk does not look at hidden paths, so neither side acts on them.
	Skip Action = "skip"
)

// The two directions.
const (
	Push = "push"
	Pull = "pull"
)

// Param is one upload parameter, as the old CLI's SDK sends it (booleans as "1" and "0",
// utils.cleanup_params; empty values left out).
type Param struct {
	Key, Value string
}

// Item is one file or asset of the plan.
type Item struct {
	// Key is the local name the item is matched under: the local file's key, or for an asset
	// with no local file, the name a pull would give it.
	Key    string
	Action Action
	// Reason says why, in a few words: "new", "changed", "only on the remote", ...
	Reason string
	Local  *LocalFile
	Remote *RemoteAsset
	// Target is, for an upload, the remote folder the file goes to (the folder or asset_folder
	// parameter, "" for the root); for a download, the path relative to the local folder to
	// write, which the caller passes to SafeLocalPath before writing.
	Target string
	// ResourceType is "auto" for an upload: it goes in the endpoint, not in Params.
	ResourceType string
	// Params are the upload parameters the old CLI sends for this file in this folder mode,
	// in its order (get_default_upload_options then get_destination_folder_options,
	// api_utils.py:206-234). The caller's -o/-O parameters go between the defaults and the
	// folder parameter, replacing a default of the same name in place; the folder parameter
	// stays last and wins, as in the old dict merge (sync.py:186-200).
	Params []Param
	// LocalUnreadable is set on a conflict caused by a local read failure: the unreadable file
	// or folder itself, and every asset under an unreadable folder. The caller reports them all
	// the same way (an IO failure), whatever else it can tell about each path.
	LocalUnreadable bool
	// Replace is, for an upload in dynamic folder mode, the asset the file replaces in place
	// (public_id and overwrite): the matched asset when it is still in the folder the file maps
	// to, or an asset the record names that the service confirmed there. nil uploads the file
	// as a new asset.
	Replace *RemoteAsset
}

// Plan is what one sync run does.
type Plan struct {
	Items  []Item // sorted by Key, then local path, then asset ID
	Counts map[Action]int
	// NameMap is the name map as the run used it (keys and values normalised with Key,
	// entries for files and assets that are gone dropped, raw dynamic-mode files added). It
	// is the starting point for NextNameMap after a push.
	NameMap NameMap
	// DuplicateNames lists remote names that more than one asset has, before the duplicate
	// rule renamed them (sync.py:118, for the old warning): name → asset IDs, sorted.
	DuplicateNames map[string][]string
}

// Input is everything Build needs.
type Input struct {
	Direction    string // Push or Pull
	Mode         Mode
	RemoteFolder string
	Local        []LocalFile
	// LocalDirs are the local folders WalkAll entered, relative to the local folder. On pull a
	// remote path whose folder is spelt differently from one of them, only in letter case, is a
	// conflict (see caseCollisions).
	LocalDirs []string
	// Problems are the local files Walk could not read. They become conflict items, and an
	// asset with the same name is neither deleted nor downloaded over them.
	Problems []Problem
	// Remote is the listing, in the order the service returned it.
	Remote  []RemoteAsset
	NameMap NameMap
	Record  *Record // may be nil
	// Confirmed are the assets the caller fetched by ID (resources/by_asset_ids) for the
	// record's entries the listing did not have or lists with content this machine replaced
	// (Record.ConfirmIDs), keyed by asset ID. An entry bridges the search index delay only when
	// its asset is here, still where this sync put it (for a listed one, at the version its
	// upload made), and the entry is recent (RecordWindow before Now). An asset missing here is
	// unconfirmed: the listing decides for it.
	Confirmed map[string]RemoteAsset
	// Now is the time the record's entries are aged against; the zero time uses no entry.
	Now time.Time
	// IncludeHidden is -H. Without it, assets whose local path would be hidden are skipped on
	// both sides (the walk does not look at hidden paths).
	IncludeHidden bool
	// FoldUnicode is set where the local folder's file system keeps names that differ only in
	// Unicode normalisation as one file (fsname.Folding.Unicode: macOS). Such names then fall
	// under the letter case rule, grouped by their canonical decomposition (fsname.NFD). Letter
	// case itself needs no answer: that rule applies on every system. Planning reads nothing
	// from the disk for it.
	FoldUnicode bool
	// GOOS is the system whose file names a pull must be able to write, as runtime.GOOS names
	// it; "" is this machine's. Tests set it to plan for another system.
	GOOS string
}

// goos is the system the plan's names are checked for (Input.GOOS).
func (b *builder) goos() string {
	if b.in.GOOS != "" {
		return b.in.GOOS
	}
	return runtime.GOOS
}

// remoteEntry is one listed asset while the plan is built.
type remoteEntry struct {
	a          *RemoteAsset
	normalized string // the old normalized_path
	unique     string // the old normalized_unique_path
}

// Build makes the plan, with the old CLI's rules (SyncDir.__init__, sync.py:68-158) and the
// differences listed in the package tests. In sync means the local MD5 equals the asset's etag.
func Build(in Input) (Plan, error) {
	if in.Direction != Push && in.Direction != Pull {
		return Plan{}, usageErr(fmt.Sprintf("unknown sync direction %q", in.Direction), "Use --push or --pull")
	}
	if in.Mode != ModeFixed && in.Mode != ModeDynamic {
		return Plan{}, usageErr(fmt.Sprintf("unknown folder mode %q", in.Mode), "Use -fm fixed or -fm dynamic")
	}
	b := &builder{in: in, folder: strings.Trim(in.RemoteFolder, "/"), consumedLocal: map[string]bool{}, consumedRemote: map[*RemoteAsset]bool{}}
	b.locals()
	b.remotes()
	b.nameMap()
	b.match()
	return b.plan(), nil
}

type builder struct {
	in     Input
	folder string

	// localAll holds every local key, readable or not, with its files.
	localAll map[string][]LocalFile
	// local holds the keys with exactly one readable file: what the old local_files held.
	local     map[string]*LocalFile
	localKeys []string // sorted keys of local
	problem   map[string]Problem

	remote      map[string]*remoteEntry // by unique name, without collisions
	collided    map[string]string       // unique names several assets have → reason
	remoteOrder []*remoteEntry          // listing order, without collisions
	dupNames    map[string][]string

	nm       NameMap
	inverted map[string]string

	items          []Item
	consumedLocal  map[string]bool
	consumedRemote map[*RemoteAsset]bool
}

// locals groups the local files by key (walk_dir, file_utils.py:86-102) and turns two files
// with one key into conflicts (the old code kept one and dropped the other silently).
func (b *builder) locals() {
	b.localAll = map[string][]LocalFile{}
	b.local = map[string]*LocalFile{}
	b.problem = map[string]Problem{}
	for i := range b.in.Local {
		f := b.in.Local[i]
		k := Key(f.Rel)
		if path.Base(k) == MetaFile {
			continue
		}
		b.localAll[k] = append(b.localAll[k], f)
	}
	for _, p := range b.in.Problems {
		k := Key(p.Rel)
		b.problem[k] = p
		if _, ok := b.localAll[k]; !ok {
			b.localAll[k] = nil
		}
	}
	for k, fs := range b.localAll {
		_, bad := b.problem[k]
		if len(fs) == 1 && !bad {
			f := fs[0]
			b.local[k] = &f
			b.localKeys = append(b.localKeys, k)
		}
	}
	sort.Strings(b.localKeys)
}

// remotes computes each asset's name and applies the duplicate display name rule
// (_normalize_remote_file_names, sync.py:260-308), then drops MetaFile (sync.py:116).
func (b *builder) remotes() {
	// The old code keyed the listing by asset ID: a repeated asset keeps its first place and
	// its last value. Assets without an ID are kept apart.
	byID := map[string]*remoteEntry{}
	var order []*remoteEntry
	for i := range b.in.Remote {
		a := b.in.Remote[i]
		n := RemoteKey(a, b.folder, b.in.Mode)
		e := &remoteEntry{a: &a, normalized: n, unique: n}
		if a.AssetID != "" {
			if old, ok := byID[a.AssetID]; ok {
				*old = *e
				continue
			}
			byID[a.AssetID] = e
		}
		order = append(order, e)
	}

	// Groups of one normalized name, in order of first appearance.
	groups := map[string][]*remoteEntry{}
	var names []string
	for _, e := range order {
		if _, ok := groups[e.normalized]; !ok {
			names = append(names, e.normalized)
		}
		groups[e.normalized] = append(groups[e.normalized], e)
	}
	b.dupNames = map[string][]string{}
	for _, name := range names {
		dups := groups[name]
		if len(dups) < 2 {
			continue
		}
		ids := make([]string, 0, len(dups))
		for _, d := range dups {
			ids = append(ids, d.a.AssetID)
		}
		sort.Strings(ids)
		b.dupNames[name] = ids

		// Oldest first. The old code sorted a set, so equal created_at values came out in no
		// fixed order; here they keep listing order.
		sorted := append([]*remoteEntry(nil), dups...)
		sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].a.CreatedAt < sorted[j].a.CreatedAt })

		// A duplicate whose etag equals a local candidate's MD5 takes that file's name.
		cands := b.candidates(name)
		var remaining []*remoteEntry
		for _, d := range sorted {
			matched := -1
			for i, c := range cands {
				if d.a.ETag != "" && b.local[c].MD5 == d.a.ETag {
					matched = i
					break
				}
			}
			if matched < 0 {
				remaining = append(remaining, d)
				continue
			}
			d.unique = cands[matched]
			cands = append(cands[:matched:matched], cands[matched+1:]...)
		}
		// The others take "name (i).ext", skipping names any asset already has.
		taken := map[string]bool{}
		for _, e := range order {
			taken[e.unique] = true
		}
		idx := 0
		for _, d := range remaining {
			cand := populateDuplicateName(d.normalized, idx)
			for taken[cand] {
				idx++
				cand = populateDuplicateName(d.normalized, idx)
			}
			d.unique = cand
			idx++
		}
	}

	// Two assets left with one name: the old dict kept the last; here both are conflicts.
	byUnique := map[string][]*remoteEntry{}
	for _, e := range order {
		if path.Base(e.unique) == MetaFile {
			continue
		}
		byUnique[e.unique] = append(byUnique[e.unique], e)
	}
	b.remote = map[string]*remoteEntry{}
	b.collided = map[string]string{}
	for _, e := range order {
		es := byUnique[e.unique]
		switch {
		case len(es) == 0:
		case len(es) > 1:
			reason := fmt.Sprintf("%d assets in Cloudinary have this name", len(es))
			b.collided[e.unique] = reason
			b.conflictRemote(e.unique, e, reason)
		default:
			b.remote[e.unique] = e
			b.remoteOrder = append(b.remoteOrder, e)
		}
	}
}

// candidates is the old _local_candidates (sync.py:330-336): the local keys equal to name or
// "<root> (<n>)<ext>", ordered by the name without its extension.
func (b *builder) candidates(name string) []string {
	var out []string
	for _, k := range b.localKeys {
		if matchesCandidate(k, name) {
			out = append(out, k)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		ri, _ := splitExt(out[i])
		rj, _ := splitExt(out[j])
		return ri < rj
	})
	return out
}

// nameMap normalises and checks the name map (sync.py:138-141, _verify_diverse_file_names
// sync.py:310-328) and finds local files that two names claim.
func (b *builder) nameMap() {
	keys := make([]string, 0, len(b.in.NameMap))
	for k := range b.in.NameMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	norm := map[string]string{}
	for _, k := range keys {
		norm[Key(k)] = Key(b.in.NameMap[k])
	}
	// Keep entries whose asset is listed. Deliberate difference: also drop entries whose
	// local file is gone (the old code dropped them only when it next wrote the file, and
	// until then a pull could download a file and delete it again on the next run).
	b.nm = NameMap{}
	values := map[string]bool{}
	for k, v := range norm {
		if _, listed := b.remote[v]; listed {
			if _, local := b.localAll[k]; local {
				b.nm[k] = v
				values[v] = true
			}
		}
	}
	// Dynamic mode: a raw asset with no local file of its name may match a local copy saved
	// without the extension ("notes", "notes (1)") with the same content.
	if b.in.Mode == ModeDynamic {
		for _, e := range b.remoteOrder {
			_, isLocal := b.localAll[e.unique]
			if e.a.ResourceType != "raw" || isLocal || values[e.unique] {
				continue
			}
			root, _ := splitExt(e.normalized)
			for _, ln := range b.candidates(root) {
				_, listed := b.remote[ln]
				_, mapped := b.nm[ln]
				if !listed && !mapped && e.a.ETag != "" && b.local[ln].MD5 == e.a.ETag {
					b.nm[ln] = e.unique
					values[e.unique] = true
					break
				}
			}
		}
	}

	// Local names that end up stored under one remote name: all of them are conflicts (the old
	// code uploaded both over one asset).
	claim := map[string][]string{}
	for k := range b.localAll {
		c := k
		if v, ok := b.nm[k]; ok {
			c = v
		}
		claim[c] = append(claim[c], k)
	}
	for c, ks := range claim {
		if len(ks) < 2 {
			continue
		}
		sort.Strings(ks)
		reason := fmt.Sprintf("local files %s would be stored under one name in Cloudinary, %q", quoteList(ks), c)
		for _, k := range ks {
			b.conflictLocalKey(k, reason)
			delete(b.nm, k)
		}
		if e, ok := b.remote[c]; ok {
			b.conflictRemote(c, e, reason)
		}
	}

	b.inverted = map[string]string{}
	for k, v := range b.nm {
		b.inverted[v] = k
	}
}

// match classifies what is left (sync.py:141-158) and builds the items.
func (b *builder) match() {
	// Conflicts already named for local keys: two files with one key, unreadable files.
	for _, k := range sortedKeys(b.localAll) {
		fs := b.localAll[k]
		if p, bad := b.problem[k]; bad {
			b.items = append(b.items, Item{Key: k, Action: Conflict, Reason: "the local file could not be read: " + p.Err.Message,
				LocalUnreadable: true})
		}
		if len(fs) > 1 {
			rels := make([]string, 0, len(fs))
			for _, f := range fs {
				rels = append(rels, f.Rel)
			}
			b.conflictLocalKey(k, fmt.Sprintf("local files %s have the same name in Cloudinary", quoteList(rels)))
		} else if _, bad := b.problem[k]; bad {
			b.conflictLocalKey(k, "another local file with this name could not be read")
		}
	}

	// A local file whose name several assets have (and that the name map sends nowhere else).
	for _, k := range sortedKeys(b.collided) {
		if _, mapped := b.nm[k]; !mapped {
			b.conflictLocalKey(k, b.collided[k])
		}
	}

	// Each listed asset under the local name it is matched to.
	recovered := map[string][]*remoteEntry{}
	for _, e := range b.remoteOrder {
		if b.consumedRemote[e.a] {
			continue
		}
		k := e.unique
		if l, ok := b.inverted[k]; ok {
			k = l
		}
		recovered[k] = append(recovered[k], e)
	}
	listed := map[string]bool{}
	for _, e := range b.remoteOrder {
		if e.a.AssetID != "" {
			listed[e.a.AssetID] = true
		}
	}
	b.caseCollisions(recovered)

	for _, k := range sortedKeys(recovered) {
		es := recovered[k]
		_, localHere := b.localAll[k]
		if dir, under := b.underProblemDir(k); under && !localHere {
			// Nothing under an unreadable folder is known: never delete or download there.
			for _, e := range es {
				if !b.consumedRemote[e.a] {
					b.consumedRemote[e.a] = true
					b.add(Item{Key: k, Action: Conflict, Reason: fmt.Sprintf("the local folder %q could not be read", dir),
						Remote: e.a, LocalUnreadable: true})
				}
			}
			continue
		}
		switch {
		case len(es) > 1:
			reason := fmt.Sprintf("%d assets in Cloudinary match this local name", len(es))
			for _, e := range es {
				b.conflictRemote(k, e, reason)
			}
			b.conflictLocalKey(k, reason)
		case localHere && (b.local[k] == nil || b.consumedLocal[k]):
			// The local side is already a conflict (two files, or unreadable): leave the asset.
			b.conflictRemote(k, es[0], "the local side of this name is a conflict")
		}
	}

	for _, k := range b.localKeys {
		if b.consumedLocal[k] {
			continue
		}
		f := b.local[k]
		var r *remoteEntry
		if es := recovered[k]; len(es) == 1 && !b.consumedRemote[es[0].a] {
			r = es[0]
			b.consumedRemote[r.a] = true
		}
		b.consumedLocal[k] = true
		var ra *RemoteAsset
		if r != nil {
			ra = r.a
		}
		// A listed asset decides by its etag, unless the listing has not caught up with
		// a replacement this machine made (ownReplacement: confirmed by version).
		if r != nil && r.a.ETag != "" && r.a.ETag == f.MD5 {
			b.add(Item{Key: k, Action: InSync, Reason: "same content", Local: f, Remote: ra})
			continue
		}
		if r != nil {
			if own := b.ownReplacement(k, f, r.a); own != nil {
				b.add(Item{Key: k, Action: InSync, Reason: "replaced by an earlier push and confirmed; the search index " +
					"still lists the previous content", Local: f, Remote: own})
				continue
			}
		}
		// Not listed: an asset the record names may bridge the search index delay.
		var bridged *RemoteAsset
		if r == nil {
			bridged = b.bridge(k, listed)
		}
		if bridged != nil && b.recordedSame(k, f, bridged) {
			b.add(Item{Key: k, Action: InSync, Reason: "uploaded by an earlier push and confirmed; the search index has not caught up",
				Local: f, Remote: bridged})
			continue
		}
		reason := "only in the local folder"
		if r != nil {
			reason = "changed"
			if r.a.ETag == "" {
				reason = "changed (Cloudinary gave no etag)"
			}
		} else if bridged != nil {
			reason = "changed since an earlier push (the search index has not caught up)"
		}
		switch {
		case b.in.Direction == Push:
			it := b.upload(k, f, ra, reason)
			if b.in.Mode == ModeDynamic {
				switch {
				case r != nil && b.listedInPlace(k, r):
					it.Replace = r.a
				case bridged != nil:
					it.Replace = bridged
				}
			}
			b.add(it)
		case r != nil:
			b.add(Item{Key: k, Action: Download, Reason: reason, Local: f, Remote: ra, Target: f.Rel})
		case bridged != nil:
			b.add(Item{Key: k, Action: Download, Reason: reason, Local: f, Remote: bridged, Target: f.Rel})
		default:
			b.add(Item{Key: k, Action: DeleteLocal, Reason: reason, Local: f})
		}
	}

	for _, k := range sortedKeys(recovered) {
		for _, e := range recovered[k] {
			if b.consumedRemote[e.a] {
				continue
			}
			b.consumedRemote[e.a] = true
			if !b.in.IncludeHidden && hiddenRel(k) {
				b.add(Item{Key: k, Action: Skip, Reason: "its local path is hidden; pass -H to sync hidden files", Remote: e.a})
				continue
			}
			if b.in.Direction == Push {
				b.add(Item{Key: k, Action: DeleteRemote, Reason: "only in Cloudinary", Remote: e.a})
				continue
			}
			if why := checkRelOn(b.goos(), k); why != "" {
				b.add(Item{Key: k, Action: Conflict, Reason: "cannot be pulled: " + why, Remote: e.a})
				continue
			}
			b.add(Item{Key: k, Action: Download, Reason: "only in Cloudinary", Remote: e.a, Target: k})
		}
	}
}

// RecordWindow is how long after an upload the record may stand in for the search index: long
// enough for the index to catch up, short enough that an entry never outlives what the service
// says. Older entries are ignored, and pruned when the record is saved.
const RecordWindow = 15 * time.Minute

// bridge returns the asset the record names for local key k when the record may stand in for
// the listing: the asset is not listed, the entry is recent (RecordWindow), the caller
// confirmed the asset by ID, and it is still where this sync put it. Otherwise nil.
func (b *builder) bridge(k string, listed map[string]bool) *RemoteAsset {
	if b.in.Record == nil {
		return nil
	}
	e, ok := b.in.Record.Entries[k]
	if !ok || e.AssetID == "" || listed[e.AssetID] || !e.Fresh(b.in.Now) {
		return nil
	}
	a, ok := b.in.Confirmed[e.AssetID]
	if !ok || a.AssetID != e.AssetID || !b.atLocation(k, &a) {
		return nil
	}
	return &a
}

// recordedSame reports whether the confirmed asset holds file f: its etag when the service
// gave one, else (resources by asset ID gives none) the MD5 the record kept for it, provided
// the asset still has the version the recorded upload made when both are known (a later write
// of its bytes gives it another).
func (b *builder) recordedSame(k string, f *LocalFile, a *RemoteAsset) bool {
	if a.ETag != "" {
		return a.ETag == f.MD5
	}
	e := b.in.Record.Entries[k]
	if a.Version != 0 && e.Version != 0 && a.Version != e.Version {
		return false
	}
	return e.MD5 == f.MD5
}

// ownReplacement returns the confirmed asset when listed asset l, matched to local file f, is
// a replacement this machine made that the search index has not caught up with: the record's
// entry for k is fresh (RecordWindow), names l, says f still holds what sync sent, and the
// listing shows content this machine's uploads replaced on l (Entry.laggingListing); and the
// service, asked by asset ID, gives the asset the version that upload made, where the listing
// has it. Then the asset holds f's bytes and nothing has written it since: in sync, on push and
// on pull alike. Anything else (another etag in the listing, another version, an old entry, no
// version) returns nil and the listing decides, as without a record.
func (b *builder) ownReplacement(k string, f *LocalFile, l *RemoteAsset) *RemoteAsset {
	if b.in.Record == nil {
		return nil
	}
	e, ok := b.in.Record.Entries[k]
	if !ok || !e.Fresh(b.in.Now) || !e.laggingListing(*f, *l) {
		return nil
	}
	a, ok := b.in.Confirmed[e.AssetID]
	if !ok || a.AssetID != e.AssetID || a.Version == 0 || a.Version != e.Version {
		return nil
	}
	if a.PublicID != l.PublicID || a.ResourceType != l.ResourceType || a.Type != l.Type {
		return nil
	}
	if b.in.Mode == ModeDynamic && (!a.HasAssetFolder || !a.HasDisplayName || a.AssetFolder != l.AssetFolder ||
		a.DisplayName != l.DisplayName) {
		return nil
	}
	if a.ETag == "" {
		a.ETag = e.MD5
	}
	return &a
}

// expected is the remote name local key k is stored under: the name map's, or k itself.
func (b *builder) expected(k string) string {
	if v, ok := b.nm[k]; ok {
		return v
	}
	return k
}

// atLocation reports whether asset a is where this sync puts local key k: in dynamic folder
// mode its asset folder and display name give k's remote name, in fixed mode its public ID
// does. An asset the service described without the fields that say so is not.
func (b *builder) atLocation(k string, a *RemoteAsset) bool {
	if a.PublicID == "" {
		return false
	}
	if b.in.Mode == ModeDynamic && (!a.HasDisplayName || !a.HasAssetFolder) {
		return false
	}
	return RemoteKey(*a, b.folder, b.in.Mode) == b.expected(k)
}

// listedInPlace reports whether a listed asset matched to local key k may be replaced in place:
// it is in the asset folder k maps to (the duplicate display name rule may have renamed it, so
// its name is the one the plan matched).
func (b *builder) listedInPlace(k string, r *remoteEntry) bool {
	if r.a.PublicID == "" || !r.a.HasAssetFolder {
		return false
	}
	want := b.expected(k)
	if r.normalized != want && r.unique != want {
		return false
	}
	return r.a.AssetFolder == destinationFolder(b.folder, want)
}

// underProblemDir reports whether key k lies under a local folder the walk could not read, and
// which one.
func (b *builder) underProblemDir(k string) (string, bool) {
	for _, p := range b.in.Problems {
		if p.Dir && strings.HasPrefix(k, strings.TrimSuffix(p.Rel, "/")+"/") {
			return p.Rel, true
		}
	}
	return "", false
}

// hiddenRel reports whether a relative path has a hidden segment (a name starting with ".";
// "." and ".." are not names, and checkRel refuses them on pull).
func hiddenRel(rel string) bool {
	for _, seg := range strings.Split(rel, "/") {
		if strings.HasPrefix(seg, ".") && seg != "." && seg != ".." {
			return true
		}
	}
	return false
}

// upload is the upload item for local file f, with the old upload options.
func (b *builder) upload(k string, f *LocalFile, r *RemoteAsset, reason string) Item {
	dest := destinationFolder(b.folder, k)
	var params []Param
	key := "folder"
	if b.in.Mode == ModeFixed {
		params = []Param{{"use_filename", "1"}, {"unique_filename", "0"}, {"invalidate", "1"}}
	} else {
		params = []Param{{"use_filename_as_display_name", "1"}}
		key = "asset_folder"
	}
	if dest != "" {
		params = append(params, Param{key, dest})
	}
	return Item{Key: k, Action: Upload, Reason: reason, Local: f, Remote: r, Target: dest, ResourceType: "auto", Params: params}
}

// conflictLocalKey makes every local file of key k a conflict item, once.
func (b *builder) conflictLocalKey(k, reason string) {
	if b.consumedLocal[k] {
		return
	}
	b.consumedLocal[k] = true
	for i := range b.localAll[k] {
		f := b.localAll[k][i]
		b.add(Item{Key: k, Action: Conflict, Reason: reason, Local: &f})
	}
}

// conflictRemote makes the asset a conflict item under key k, once.
func (b *builder) conflictRemote(k string, e *remoteEntry, reason string) {
	if b.consumedRemote[e.a] {
		return
	}
	b.consumedRemote[e.a] = true
	b.add(Item{Key: k, Action: Conflict, Reason: reason, Remote: e.a})
}

func (b *builder) add(it Item) { b.items = append(b.items, it) }

// plan sorts the items and counts them.
func (b *builder) plan() Plan {
	items := b.items
	sort.SliceStable(items, func(i, j int) bool {
		a, c := items[i], items[j]
		if a.Key != c.Key {
			return a.Key < c.Key
		}
		if la, lc := localRel(a), localRel(c); la != lc {
			return la < lc
		}
		return remoteID(a) < remoteID(c)
	})
	counts := map[Action]int{}
	for _, it := range items {
		counts[it.Action]++
	}
	return Plan{Items: items, Counts: counts, NameMap: b.nm, DuplicateNames: b.dupNames}
}

func localRel(it Item) string {
	if it.Local == nil {
		return ""
	}
	return it.Local.Rel
}

func remoteID(it Item) string {
	if it.Remote == nil {
		return ""
	}
	return it.Remote.AssetID + "\x00" + it.Remote.PublicID
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func quoteList(ss []string) string {
	q := make([]string, len(ss))
	for i, s := range ss {
		q[i] = fmt.Sprintf("%q", s)
	}
	return strings.Join(q, " and ")
}
