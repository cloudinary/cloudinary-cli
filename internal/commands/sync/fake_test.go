package synccmd

import (
	"bytes"
	"crypto/md5" //nolint:gosec // the service's etag
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// A dummy key pair; none is real.
const (
	testKey    = "123456789012345"
	testSecret = "abcdefghijklmnopqrstuvwxyz1"
	testURL    = "cloudinary://" + testKey + ":" + testSecret + "@demo"
)

// fakeAsset is one asset of the fake cloud.
type fakeAsset struct {
	AssetID, PublicID, Format, ResourceType, Type string
	DisplayName, AssetFolder                      string
	CreatedAt                                     string
	data                                          []byte
	// Version changes with every write of the bytes, as the service's does.
	Version int64
	// hidden assets are not in the search index yet.
	hidden bool
	// indexed, when set, is what search lists for the asset instead of its current state: the
	// index has not caught up with a replacement (staleIndex).
	indexed map[string]any
}

func (a *fakeAsset) etag() string {
	s := md5.Sum(a.data) //nolint:gosec // the service's etag
	return hex.EncodeToString(s[:])
}

func (a *fakeAsset) json(mode string) map[string]any {
	m := map[string]any{
		"asset_id": a.AssetID, "public_id": a.PublicID, "resource_type": a.ResourceType, "type": a.Type,
		"etag": a.etag(), "bytes": len(a.data), "created_at": a.CreatedAt,
	}
	if a.Version != 0 {
		m["version"] = a.Version
	}
	if a.Format != "" {
		m["format"] = a.Format
	}
	if mode == "dynamic" {
		m["display_name"] = a.DisplayName
		m["asset_folder"] = a.AssetFolder
	} else {
		m["folder"] = path.Dir(a.PublicID)
	}
	return m
}

// fakeReq is one request the fake received.
type fakeReq struct {
	method, path string
	raw          string // the path as sent, escaped
	query        url.Values
	fields       map[string]string // multipart or JSON body fields (lists joined with ",")
	header       http.Header
	file         []byte
	fileName     string
}

// write reports whether the request changes data.
func (r fakeReq) write() bool {
	return r.method == http.MethodDelete || strings.HasSuffix(r.path, "/upload") ||
		(r.method == http.MethodPost && !strings.HasSuffix(r.path, "/search"))
}

// fakeCloud models a tiny cloud: folder mode, search with pages, by_asset_ids, folders
// search, upload (in parts too), delete and the download endpoint.
type fakeCloud struct {
	mu       sync.Mutex
	mode     string
	assets   []*fakeAsset
	folders  []string // folders that exist without assets
	pageSize int
	next     int
	reqs     []fakeReq
	parts    map[string][]byte
	// indexLag hides every asset uploaded from search (the index has not caught up).
	indexLag bool
	// staleIndex keeps search listing an asset as it was before the first upload that replaced
	// it (the index has not caught up with the replacement; observed), until a test clears the
	// asset's indexed.
	staleIndex bool
	// version is the last version given to a write.
	version int64
	// byIDsFail makes by_asset_ids fail: an HTTP status ("500", "420") or "network".
	byIDsFail string
	// searchBody and folderBody, when set, are the body of every search or folders search
	// answer (status 200).
	searchBody, folderBody string

	// hooks; each may be nil. onUpload runs before an upload is stored; a non-zero status
	// answers with it instead. onDelete likewise for a delete request (n counts deletes).
	onUpload func(n int, r fakeReq) (int, string)
	onDelete func(n int, ids []string) (int, string)
	// presets are the bodies GET upload_presets/<name> answers (status 200); a name not in it
	// answers presetStatus (404 when 0).
	presets      map[string]string
	presetStatus int
	// deliver replaces the bytes the download endpoint serves.
	deliver func(a *fakeAsset) []byte
	// downloadStatus, when set, is the status every download answers with instead.
	downloadStatus   int
	uploads, deletes int
}

func newCloud(mode string) *fakeCloud {
	return &fakeCloud{mode: mode, pageSize: 500, parts: map[string][]byte{}}
}

// add stores an asset and returns it.
func (c *fakeCloud) add(a *fakeAsset) *fakeAsset {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.next++
	if a.AssetID == "" {
		a.AssetID = fmt.Sprintf("aid%03d", c.next)
	}
	if a.ResourceType == "" {
		a.ResourceType = "image"
	}
	if a.Type == "" {
		a.Type = "upload"
	}
	if a.CreatedAt == "" {
		a.CreatedAt = fmt.Sprintf("2026-11-18T10:%02d:00Z", c.next%60)
	}
	c.assets = append(c.assets, a)
	return a
}

// nextVersion is a new version for a write. Called with the lock held.
func (c *fakeCloud) nextVersion() int64 {
	if c.version == 0 {
		c.version = 1700000000
	}
	c.version++
	return c.version
}

func (c *fakeCloud) find(pid string) *fakeAsset {
	for _, a := range c.assets {
		if a.PublicID == pid {
			return a
		}
	}
	return nil
}

// requests returns the requests matching method and a path suffix.
func (c *fakeCloud) requests(method, suffix string) []fakeReq {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []fakeReq
	for _, r := range c.reqs {
		if (method == "" || r.method == method) && strings.HasSuffix(r.path, suffix) {
			out = append(out, r)
		}
	}
	return out
}

func (c *fakeCloud) writes() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, r := range c.reqs {
		if r.write() {
			n++
		}
	}
	return n
}

func reply(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}

func jsonReply(v any) *http.Response {
	b, _ := json.Marshal(v)
	return reply(200, string(b))
}

func (c *fakeCloud) Do(req *http.Request) (*http.Response, error) {
	r := fakeReq{method: req.Method, path: req.URL.Path, raw: req.URL.EscapedPath(), query: req.URL.Query(), fields: map[string]string{}, header: req.Header}
	if req.Body != nil {
		ct := req.Header.Get("Content-Type")
		data, _ := io.ReadAll(req.Body)
		switch {
		case strings.HasPrefix(ct, "multipart/"):
			_, mp, _ := mime.ParseMediaType(ct)
			mr := multipart.NewReader(bytes.NewReader(data), mp["boundary"])
			for {
				p, err := mr.NextPart()
				if err != nil {
					break
				}
				b, _ := io.ReadAll(p)
				if p.FileName() != "" {
					r.file, r.fileName = b, p.FileName()
					continue
				}
				r.fields[p.FormName()] = string(b)
			}
		case strings.Contains(ct, "json") && len(data) > 0:
			var m map[string]any
			_ = json.Unmarshal(data, &m)
			for k, v := range m {
				switch x := v.(type) {
				case string:
					r.fields[k] = x
				case []any:
					s := make([]string, len(x))
					for i, e := range x {
						s[i] = fmt.Sprint(e)
					}
					r.fields[k] = strings.Join(s, ",")
				default:
					r.fields[k] = fmt.Sprint(x)
				}
			}
		}
	}
	c.mu.Lock()
	c.reqs = append(c.reqs, r)
	c.mu.Unlock()
	if err := req.Context().Err(); err != nil {
		return nil, err
	}

	p := r.path
	switch {
	case p == "/v1_1/demo/config":
		return jsonReply(map[string]any{"settings": map[string]any{"folder_mode": c.mode}}), nil
	case p == "/v1_1/demo/resources/search":
		return c.search(r), nil
	case strings.HasPrefix(p, "/v1_1/demo/upload_presets/") && req.Method == http.MethodGet:
		c.mu.Lock()
		body, ok := c.presets[strings.TrimPrefix(p, "/v1_1/demo/upload_presets/")]
		status := c.presetStatus
		c.mu.Unlock()
		if ok {
			return reply(200, body), nil
		}
		if status == 0 {
			status = 404
		}
		return reply(status, `{"error":{"message":"Can't find upload preset"}}`), nil
	case p == "/v1_1/demo/folders/search":
		return c.folderSearch(r), nil
	case p == "/v1_1/demo/resources/by_asset_ids":
		c.mu.Lock()
		fail := c.byIDsFail
		c.mu.Unlock()
		switch fail {
		case "":
		case "network":
			return nil, errors.New("connection reset by peer")
		default:
			status, _ := strconv.Atoi(fail)
			return reply(status, `{"error":{"message":"by_asset_ids failed"}}`), nil
		}
		return c.byIDs(r), nil
	case strings.HasSuffix(p, "/upload") && req.Method == http.MethodPost:
		return c.upload(r), nil
	case req.Method == http.MethodDelete && strings.HasPrefix(p, "/v1_1/demo/resources/"):
		return c.delete(r), nil
	case strings.HasSuffix(p, "/download") && req.Method == http.MethodGet:
		if c.downloadStatus != 0 {
			return reply(c.downloadStatus, `{"error":{"message":"download failed"}}`), nil
		}
		return c.download(r), nil
	}
	return reply(404, `{"error":{"message":"no route"}}`), nil
}

func (c *fakeCloud) search(r fakeReq) *http.Response {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.searchBody != "" {
		return reply(200, c.searchBody)
	}
	var visible []*fakeAsset
	for _, a := range c.assets {
		if !a.hidden {
			visible = append(visible, a)
		}
	}
	start, _ := strconv.Atoi(r.fields["next_cursor"])
	end := min(start+c.pageSize, len(visible))
	res := []any{}
	for _, a := range visible[min(start, end):end] {
		if a.indexed != nil {
			res = append(res, a.indexed)
			continue
		}
		res = append(res, a.json(c.mode))
	}
	out := map[string]any{"total_count": len(visible), "resources": res}
	if end < len(visible) {
		out["next_cursor"] = strconv.Itoa(end)
	}
	return jsonReply(out)
}

func (c *fakeCloud) folderSearch(r fakeReq) *http.Response {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.folderBody != "" {
		return reply(200, c.folderBody)
	}
	want := strings.TrimSuffix(strings.TrimPrefix(r.fields["expression"], `path="`), `"`)
	n := 0
	for _, f := range c.folders {
		if f == want {
			n++
		}
	}
	for _, a := range c.assets {
		folder := a.AssetFolder
		if c.mode == "fixed" {
			folder = path.Dir(a.PublicID)
		}
		if folder == want || strings.HasPrefix(folder, want+"/") {
			n = 1
		}
	}
	return jsonReply(map[string]any{"total_count": n, "folders": []any{}})
}

func (c *fakeCloud) byIDs(r fakeReq) *http.Response {
	c.mu.Lock()
	defer c.mu.Unlock()
	res := []any{}
	for _, id := range r.query["asset_ids[]"] {
		for _, a := range c.assets {
			if a.AssetID == id {
				// Resources by asset ID gives the version and no etag.
				m := a.json(c.mode)
				delete(m, "etag")
				res = append(res, m)
			}
		}
	}
	return jsonReply(map[string]any{"resources": res})
}

// The fake's own view of what resource type auto makes of an extension, written apart from
// assets.MediaType so a wrong production list fails a test: images and videos the tests use,
// raw for everything else.
var (
	fakeImageExt = map[string]bool{".jpg": true, ".jpeg": true, ".png": true, ".gif": true, ".webp": true, ".cr2": true, ".tif": true}
	fakeVideoExt = map[string]bool{".mp4": true, ".wmv": true, ".mov": true, ".mp3": true}
	// fakeUnsafe is what the service turns into "_" in a use_filename public ID.
	fakeUnsafe = regexp.MustCompile(`[^\p{L}\p{N}_.-]`)
)

// presetSettings are the settings of preset name as upload fields ("1"/"0" for booleans).
// Called with the lock held.
func (c *fakeCloud) presetSettings(name string) map[string]string {
	out := map[string]string{}
	var doc struct {
		Settings map[string]any `json:"settings"`
	}
	_ = json.Unmarshal([]byte(c.presets[name]), &doc)
	for k, v := range doc.Settings {
		switch x := v.(type) {
		case bool:
			out[k] = map[bool]string{true: "1", false: "0"}[x]
		default:
			out[k] = fmt.Sprint(x)
		}
	}
	return out
}

// fakeOn and fakeOff read a boolean field as the service does: on is "1" or "true"; off is "0"
// or "false", and a field not sent counts as unique_filename's default, on.
func fakeOn(v string) bool  { return v == "1" || v == "true" }
func fakeOff(v string) bool { return v == "0" || v == "false" }

// findTyped is the asset with public ID pid and resource type rt.
func (c *fakeCloud) findTyped(pid, rt string) *fakeAsset {
	for _, a := range c.assets {
		if a.PublicID == pid && a.ResourceType == rt {
			return a
		}
	}
	return nil
}

func (c *fakeCloud) upload(r fakeReq) *http.Response {
	c.mu.Lock()
	c.uploads++
	n := c.uploads
	hook := c.onUpload
	c.mu.Unlock()
	if hook != nil {
		if status, body := hook(n, r); status != 0 {
			return reply(status, body)
		}
	}
	data := r.file
	if cr := r.header.Get("Content-Range"); cr != "" {
		id := r.header.Get("X-Unique-Upload-Id")
		var s, e, total int
		_, _ = fmt.Sscanf(cr, "bytes %d-%d/%d", &s, &e, &total)
		c.mu.Lock()
		c.parts[id] = append(c.parts[id], data...)
		got := c.parts[id]
		c.mu.Unlock()
		if e+1 < total {
			return jsonReply(map[string]any{"done": false, "bytes": len(got)})
		}
		data = got
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	ext := path.Ext(r.fileName)
	base := strings.TrimSuffix(r.fileName, ext)
	rt, format := "raw", ""
	switch low := strings.ToLower(ext); {
	case fakeImageExt[low]:
		rt, format = "image", strings.TrimPrefix(low, ".")
	case fakeVideoExt[low]:
		rt, format = "video", strings.TrimPrefix(low, ".")
	}
	if format == "jpeg" {
		format = "jpg"
	}
	var a *fakeAsset
	if c.mode == "fixed" {
		pid := fakeUnsafe.ReplaceAllString(base, "_")
		if rt == "raw" {
			pid = fakeUnsafe.ReplaceAllString(r.fileName, "_")
		}
		if f := r.fields["folder"]; f != "" {
			pid = f + "/" + pid
		}
		a = c.findTyped(pid, rt)
		if a == nil {
			c.next++
			a = &fakeAsset{AssetID: fmt.Sprintf("aid%03d", c.next), PublicID: pid, ResourceType: rt, Type: "upload",
				Format: format, AssetFolder: path.Dir(pid), DisplayName: base, CreatedAt: "2026-11-18T11:00:00Z"}
			c.assets = append(c.assets, a)
		}
	} else {
		// The preset's settings apply where the upload sends none (live: a sent value replaces
		// the preset's).
		f := map[string]string{}
		if name := r.fields["upload_preset"]; name != "" {
			for k, v := range c.presetSettings(name) {
				f[k] = v
			}
		}
		for k, v := range r.fields {
			f[k] = v
		}
		// Naming as observed: a folder parameter prefixes the public ID, an
		// explicit one included (public_id=r4na with folder=r4nf gave r4nf/r4na);
		// public_id_prefix prefixes it and wins over use_asset_folder_as_public_id_prefix,
		// which prefixes the asset folder (r4p/sub/r4qb); the explicit ID gets them too
		// (the preset probes).
		prefix := ""
		switch {
		case f["public_id_prefix"] != "":
			prefix = f["public_id_prefix"] + "/"
		case fakeOn(f["use_asset_folder_as_public_id_prefix"]) && f["asset_folder"] != "":
			prefix = f["asset_folder"] + "/"
		case f["folder"] != "":
			prefix = f["folder"] + "/"
		}
		keep := fakeOff(f["overwrite"])
		if pid := f["public_id"]; pid != "" && f["overwrite"] == "1" {
			a = c.find(prefix + pid)
		}
		// use_filename on with unique_filename off names the asset after its file. An asset
		// with that public ID is replaced (overwrite is on by default), or with overwrite off
		// kept and answered existing (r4qo stayed in its asset folder).
		if named := fakeOn(f["use_filename"]) && fakeOff(f["unique_filename"]); a == nil && named && f["public_id"] == "" {
			pid := fakeUnsafe.ReplaceAllString(base, "_")
			if rt == "raw" {
				pid = fakeUnsafe.ReplaceAllString(r.fileName, "_")
			}
			pid = prefix + pid
			a = c.findTyped(pid, rt)
			if a != nil && keep {
				m := a.json(c.mode)
				m["existing"] = true
				return jsonReply(m)
			}
			if a == nil {
				c.next++
				a = &fakeAsset{AssetID: fmt.Sprintf("aid%03d", c.next), PublicID: pid, ResourceType: rt, Type: "upload",
					Format: format, CreatedAt: "2026-11-18T11:00:00Z"}
				c.assets = append(c.assets, a)
			}
			a.Format = format
		}
		if a == nil {
			c.next++
			pid := f["public_id"]
			if pid != "" {
				pid = prefix + pid
			} else {
				pid = prefix + fmt.Sprintf("rnd%03d", c.next)
				if rt == "raw" {
					pid += ext
				}
			}
			a = &fakeAsset{AssetID: fmt.Sprintf("aid%03d", c.next), PublicID: pid, ResourceType: rt, Type: "upload",
				Format: format, CreatedAt: "2026-11-18T11:00:00Z"}
			c.assets = append(c.assets, a)
		}
		a.AssetFolder = r.fields["asset_folder"]
		a.DisplayName = base
	}
	if c.staleIndex && a.data != nil && a.indexed == nil && !a.hidden {
		a.indexed = a.json(c.mode)
	}
	a.data = append([]byte(nil), data...)
	a.Version = c.nextVersion()
	a.hidden = c.indexLag
	m := a.json(c.mode)
	m["existing"] = false
	if r.header.Get("Content-Range") != "" {
		m["done"] = true
	}
	return jsonReply(m)
}

func (c *fakeCloud) delete(r fakeReq) *http.Response {
	segs := strings.Split(strings.TrimPrefix(r.path, "/v1_1/demo/resources/"), "/")
	ids := strings.Split(r.fields["public_ids"], ",")
	c.mu.Lock()
	c.deletes++
	n := c.deletes
	hook := c.onDelete
	c.mu.Unlock()
	if hook != nil {
		if status, body := hook(n, ids); status != 0 {
			return reply(status, body)
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	deleted := map[string]string{}
	for _, id := range ids {
		deleted[id] = "not_found"
		for i, a := range c.assets {
			if a.PublicID == id && a.ResourceType == segs[0] && a.Type == segs[1] {
				c.assets = append(c.assets[:i], c.assets[i+1:]...)
				deleted[id] = "deleted"
				break
			}
		}
	}
	return jsonReply(map[string]any{"deleted": deleted, "partial": false})
}

func (c *fakeCloud) download(r fakeReq) *http.Response {
	if r.query.Get("signature") == "" || r.query.Get("api_key") != testKey || r.query.Get("timestamp") == "" {
		return reply(401, "")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	rt := strings.Split(strings.TrimPrefix(r.path, "/v1_1/demo/"), "/")[0]
	for _, a := range c.assets {
		if a.PublicID == r.query.Get("public_id") && a.ResourceType == rt && a.Format == r.query.Get("format") {
			data := a.data
			if c.deliver != nil {
				data = c.deliver(a)
			}
			return reply(200, string(data))
		}
	}
	h := http.Header{}
	h.Set("X-Cld-Error", "Resource not found")
	return &http.Response{StatusCode: 404, Header: h, Body: io.NopCloser(strings.NewReader(""))}
}

// ids are the public IDs in the cloud, sorted.
func (c *fakeCloud) ids() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]string, 0, len(c.assets))
	for _, a := range c.assets {
		out = append(out, a.PublicID)
	}
	sort.Strings(out)
	return out
}
