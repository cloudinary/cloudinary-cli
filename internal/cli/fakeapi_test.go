package cli

import (
	"bytes"
	"context"
	"crypto/md5" //nolint:gosec // the service's etag
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// Dummy credentials for offline runs. None is real; the secret is long enough to be masked.
const (
	testAPIKey    = "123456789012345"
	testAPISecret = "abcdefghijklmnopqrstuvwxyz1"
	testCloud     = "demo"
	testCloudURL  = "cloudinary://" + testAPIKey + ":" + testAPISecret + "@" + testCloud
	// Dummy account credentials for provisioning and permissions operations.
	testAccountKey    = "987654321098765"
	testAccountSecret = "zyxwvutsrqponmlkjihgfedcba9"
	testAccountID     = "acct-0000"
	testAccountURL    = "account://" + testAccountKey + ":" + testAccountSecret + "@" + testAccountID
)

// fakeAPI is an HTTP sender for tests: it records each request and answers with respond.
type fakeAPI struct {
	mu      sync.Mutex
	reqs    []*http.Request
	at      []time.Time // when each request was sent
	respond func(*http.Request) (*http.Response, error)
}

// Do records req, and when it came, and answers it. It reads the body first, as a server reads
// the request before it answers, and keeps it for the test to read later: after the run, the
// files a request streamed from are closed.
func (f *fakeAPI) Do(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		data, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, err
		}
		req.Body = io.NopCloser(bytes.NewReader(data))
	}
	f.mu.Lock()
	f.reqs = append(f.reqs, req)
	f.at = append(f.at, time.Now())
	respond := f.respond
	f.mu.Unlock()
	if respond == nil {
		respond = pingOK
	}
	return respond(req)
}

// sentAt returns when each request was sent.
func (f *fakeAPI) sentAt() []time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]time.Time(nil), f.at...)
}

// requests returns the requests sent so far.
func (f *fakeAPI) requests() []*http.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*http.Request(nil), f.reqs...)
}

// jsonResponse is a response with status and a JSON body.
func jsonResponse(req *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
}

// pingOK answers GET /v1_1/<cloud>/ping with {"status":"ok"}, and anything else with 404.
func pingOK(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/v1_1/") && strings.HasSuffix(req.URL.Path, "/ping") {
		return jsonResponse(req, 200, `{"status":"ok"}`), nil
	}
	return jsonResponse(req, 404, `{"error":{"message":"Not found"}}`), nil
}

// fakeCloudinary answers like the API for offline runs of any command: ping as pingOK does,
// a download (a path ending in /download or /download_backup) with a few bytes that are not
// JSON, the endpoints the task commands call with small realistic bodies (fakeTaskAnswer), a
// delivery URL (res.cloudinary.com) with fakeDelivered, an upload preset read with a preset of
// one setting, and any other /v1_1/ or /v2/ path with a small canned JSON object. Anything else
// is 404.
func fakeCloudinary(req *http.Request) (*http.Response, error) {
	p := req.URL.Path
	if req.URL.Host == fakeDeliveryHost {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"image/jpeg"}},
			Body: io.NopCloser(strings.NewReader(fakeDelivered)), Request: req}, nil
	}
	switch {
	case strings.HasSuffix(p, "/ping"):
		return pingOK(req)
	case strings.HasSuffix(p, "/download") || strings.HasSuffix(p, "/download_backup"):
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"image/jpeg"}},
			Body: io.NopCloser(strings.NewReader(fakeStored)), Request: req}, nil
	case strings.HasPrefix(p, "/v1_1/") || strings.HasPrefix(p, "/v2/"):
		if body, ok := fakeBulkAnswer(req); ok {
			return jsonResponse(req, 200, body), nil
		}
		if body, ok := fakeTaskAnswer(req); ok {
			return jsonResponse(req, 200, body), nil
		}
		if dir, name := path.Split(p); req.Method == http.MethodGet && strings.HasSuffix(dir, "/upload_presets/") {
			// A preset read, which the preset update merges with: a preset with one setting.
			return jsonResponse(req, 200, `{"name":"`+name+`","unsigned":false,"settings":{"tags":["fake"]}}`), nil
		}
		return jsonResponse(req, 200, `{"fake":true}`), nil
	}
	return pingOK(req)
}

// The delivery host and what fakeCloudinary delivers from it.
const (
	fakeDeliveryHost = "res.cloudinary.com"
	fakeDelivered    = "\xff\xd8fake delivered image"
	// fakeCursor is the next_cursor of every first page fakeTaskAnswer lists.
	fakeCursor = "fake-cursor-2"
)

// fakeTaskAnswer answers the endpoints of the task commands (paths after /v1_1/<cloud>/):
//
//   - POST <rt>/upload: the asset named by public_id, else folder plus the file's base name.
//   - GET resources/<rt>[/<type>], resources/<rt>/tags/<tag>, resources/by_asset_folder and
//     POST resources/search: two assets and next_cursor fakeCursor, or, given that cursor, one
//     more asset and no cursor.
//   - GET resources/<rt>/<type>/<public_id>: that asset; POST to it (an update): that asset in
//     the asset folder given.
//   - DELETE resources/<rt>/<type>: every public ID given as deleted.
//   - POST <rt>/tags: every public ID given; POST <rt>/rename: the asset at to_public_id.
//
// ok is false for any other request.
func fakeTaskAnswer(req *http.Request) (body string, ok bool) {
	segs := strings.Split(strings.TrimPrefix(req.URL.Path, "/"), "/")
	if len(segs) < 4 || segs[0] != "v1_1" {
		return "", false
	}
	segs = segs[2:]
	params, file := fakeParams(req)
	one := func(k string) string {
		if v := params[k]; len(v) > 0 {
			return v[0]
		}
		return ""
	}
	page := func(prefix, rt string) string {
		if one("next_cursor") == fakeCursor {
			return fakeJSON(map[string]any{"resources": []any{fakeAsset(prefix+"banner", rt, "")}})
		}
		return fakeJSON(map[string]any{"resources": []any{fakeAsset(prefix+"sample", rt, ""), fakeAsset(prefix+"shoe", rt, "")},
			"next_cursor": fakeCursor})
	}
	m := req.Method
	switch {
	case m == http.MethodPost && len(segs) == 2 && segs[1] == "upload":
		rt := segs[0]
		if rt == "auto" {
			rt = "image"
		}
		id := one("public_id")
		if id == "" {
			id = strings.TrimSuffix(path.Base(file), path.Ext(file))
			if f := one("folder"); f != "" {
				id = f + "/" + id
			}
		}
		a := fakeAsset(id, rt, one("folder"))
		a["existing"] = false
		return fakeJSON(a), true
	case m == http.MethodPost && len(segs) == 2 && segs[1] == "tags":
		return fakeJSON(map[string]any{"public_ids": params["public_ids"]}), true
	case m == http.MethodPost && len(segs) == 2 && segs[1] == "rename":
		return fakeJSON(fakeAsset(one("to_public_id"), segs[0], "")), true
	case segs[0] != "resources":
		return "", false
	case m == http.MethodPost && len(segs) == 2 && segs[1] == "search":
		return page("", "image"), true
	case m == http.MethodGet && len(segs) == 2 && segs[1] == "by_asset_folder":
		return page(one("asset_folder")+"/", "image"), true
	case m == http.MethodGet && (len(segs) == 2 || len(segs) == 3) && len(params["public_ids"]) > 0:
		// The listing by public IDs (resources/<rt>?type=..., or resources/<rt>/<type>): every
		// asked ID exists with delivery type upload, under every resource type, except those
		// named nothing...; none under another delivery type.
		typ := one("type")
		if len(segs) == 3 {
			typ = segs[2]
		}
		list := []any{}
		for _, id := range params["public_ids"] {
			if (typ == "" || typ == "upload") && !strings.HasPrefix(id, "nothing") {
				list = append(list, fakeAsset(id, segs[1], ""))
			}
		}
		return fakeJSON(map[string]any{"resources": list}), true
	case m == http.MethodGet && (len(segs) == 2 || len(segs) == 3 || len(segs) == 4 && segs[2] == "tags"):
		return page(one("prefix"), segs[1]), true
	case m == http.MethodDelete && len(segs) == 3:
		deleted := map[string]any{}
		for _, id := range params["public_ids"] {
			deleted[id] = "deleted"
		}
		return fakeJSON(map[string]any{"deleted": deleted, "partial": false}), true
	case len(segs) >= 4 && (m == http.MethodGet || m == http.MethodPost):
		id, err := url.PathUnescape(strings.Join(segs[3:], "/"))
		if err != nil {
			return "", false
		}
		return fakeJSON(fakeAsset(id, segs[1], one("asset_folder"))), true
	}
	return "", false
}

// fakeBulkAnswer answers the endpoints the bulk commands call besides those of the task
// commands (paths after /v1_1/<cloud>/; upload, search and ping are fakeTaskAnswer's and
// pingOK's, for any cloud name, so a second cloud stands for clone's target):
//
//   - GET config?settings=true: dynamic folder mode.
//   - POST folders/search: two folders and next_cursor fakeCursor, or, given that cursor, one
//     more folder and no cursor; total_count 3.
//   - GET transformations/<transformation>: named, two derived assets and next_cursor
//     fakeCursor, or, given that cursor, one more and no cursor.
//   - POST <rt>/explicit: the asset with one eager, its secure_url built from the eager given.
//   - GET upload_mappings?folder=F: the mapping of F, template https://example.com/<F>/.
//   - POST resources/search with sync's expression (asset_folder:"F/*" or folder:"F/*"): one
//     asset in F, display name remote, whose etag is the MD5 of what a download serves
//     (fakeStored), so a pull saves it and checks it; a push sees it as remote-only.
//   - GET resources/by_asset_ids: one asset per ID asked for, with that asset_id.
//
// ok is false for any other request.
func fakeBulkAnswer(req *http.Request) (body string, ok bool) {
	segs := strings.Split(strings.TrimPrefix(req.URL.Path, "/"), "/")
	if len(segs) < 3 || segs[0] != "v1_1" {
		return "", false
	}
	cloud, segs := segs[1], segs[2:]
	params, _ := fakeParams(req)
	one := func(k string) string {
		if v := params[k]; len(v) > 0 {
			return v[0]
		}
		return ""
	}
	m := req.Method
	switch {
	case m == http.MethodGet && len(segs) == 1 && segs[0] == "config":
		return `{"cloud_name":"` + cloud + `","settings":{"folder_mode":"dynamic"}}`, true
	case m == http.MethodPost && len(segs) == 2 && segs[0] == "folders" && segs[1] == "search":
		folder := func(name string) map[string]any {
			return map[string]any{"name": name, "path": "products/" + name, "created_at": "2026-11-18T10:00:00Z",
				"external_id": "ext-" + name, "undeclared_field": true}
		}
		if one("next_cursor") == fakeCursor {
			return fakeJSON(map[string]any{"total_count": 3, "folders": []any{folder("shoes")}}), true
		}
		return fakeJSON(map[string]any{"total_count": 3, "folders": []any{folder("archive"), folder("hats")},
			"next_cursor": fakeCursor}), true
	case m == http.MethodGet && len(segs) >= 2 && segs[0] == "transformations":
		d := func(id string) map[string]any {
			return map[string]any{"public_id": id, "resource_type": "image", "type": "upload", "format": "jpg",
				"id": "d-" + id, "bytes": 100}
		}
		if one("next_cursor") == fakeCursor {
			return fakeJSON(map[string]any{"named": true, "derived": []any{d("banner")}}), true
		}
		return fakeJSON(map[string]any{"named": true, "derived": []any{d("sample"), d("shoe")}, "next_cursor": fakeCursor}), true
	case m == http.MethodPost && len(segs) == 2 && segs[1] == "explicit":
		id := one("public_id")
		eager := map[string]any{"transformation": one("eager"),
			"secure_url": "https://" + fakeDeliveryHost + "/" + cloud + "/" + segs[0] + "/upload/" + one("eager") + "/" + id + ".jpg"}
		a := fakeAsset(id, segs[0], "")
		a["eager"] = []any{eager}
		return fakeJSON(a), true
	case m == http.MethodPost && len(segs) == 2 && segs[0] == "resources" && segs[1] == "search" &&
		(strings.HasPrefix(one("expression"), `asset_folder:"`) || strings.HasPrefix(one("expression"), `folder:"`)):
		_, rest, _ := strings.Cut(one("expression"), `"`)
		folder, _, _ := strings.Cut(rest, `"`)
		folder = strings.TrimSuffix(strings.TrimSuffix(folder, "*"), "/")
		return fakeJSON(map[string]any{"total_count": 1, "resources": []any{fakeSyncAsset(folder)}}), true
	case m == http.MethodGet && len(segs) == 2 && segs[0] == "resources" && segs[1] == "by_asset_ids":
		list := []any{}
		for _, id := range params["asset_ids"] {
			a := fakeSyncAsset("")
			a["asset_id"] = id
			list = append(list, a)
		}
		return fakeJSON(map[string]any{"resources": list}), true
	case m == http.MethodGet && len(segs) == 1 && segs[0] == "upload_mappings":
		f := one("folder")
		return fakeJSON(map[string]any{"folder": f, "template": "https://example.com/" + f + "/"}), true
	}
	return "", false
}

// fakeStored is what fakeCloudinary serves from a download endpoint (<rt>/download): an asset's
// stored original.
const fakeStored = "\xff\xd8fake"

// fakeSyncAsset is the one asset fakeBulkAnswer lists in folder for sync: dynamic folder mode,
// display name remote, etag the MD5 of fakeStored.
func fakeSyncAsset(folder string) map[string]any {
	a := fakeAsset("rnd-remote", "image", folder)
	sum := md5.Sum([]byte(fakeStored))
	a["display_name"], a["etag"] = "remote", hex.EncodeToString(sum[:])
	return a
}

// fakeAsset is an asset record as the API returns it, with fields no command declares too.
func fakeAsset(publicID, rt, folder string) map[string]any {
	format := map[string]string{"image": "jpg", "video": "mp4", "raw": ""}[rt]
	ext := ""
	if format != "" {
		ext = "." + format
	}
	return map[string]any{
		"asset_id": "0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f", "public_id": publicID, "version": 1700000000,
		"format": format, "resource_type": rt, "type": "upload", "created_at": "2026-11-18T10:00:00Z",
		"bytes": len(fakeDelivered), "width": 32, "height": 32, "asset_folder": folder,
		"secure_url":       "https://" + fakeDeliveryHost + "/demo/" + rt + "/upload/v1700000000/" + publicID + ext,
		"undeclared_field": map[string]any{"kept": true},
	}
}

// fakeJSON encodes v.
func fakeJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// fakeParams returns the parameters of req, from its query and from a JSON, form or multipart
// body ("key[]" read as key; JSON lists as several values), and the file name of a multipart
// file part. The body is put back, so it can be read again.
func fakeParams(req *http.Request) (map[string][]string, string) {
	out := map[string][]string{}
	for k, v := range req.URL.Query() {
		out[strings.TrimSuffix(k, "[]")] = append(out[strings.TrimSuffix(k, "[]")], v...)
	}
	if req.Body == nil {
		return out, ""
	}
	data, _ := io.ReadAll(req.Body)
	req.Body = io.NopCloser(bytes.NewReader(data))
	ct, ctParams, _ := mime.ParseMediaType(req.Header.Get("Content-Type"))
	file := ""
	switch {
	case ct == "application/json":
		var doc map[string]any
		_ = json.Unmarshal(data, &doc)
		for k, v := range doc {
			if list, ok := v.([]any); ok {
				for _, e := range list {
					out[k] = append(out[k], fmt.Sprint(e))
				}
				continue
			}
			out[k] = append(out[k], fmt.Sprint(v))
		}
	case ct == "application/x-www-form-urlencoded":
		form, _ := url.ParseQuery(string(data))
		for k, v := range form {
			out[strings.TrimSuffix(k, "[]")] = append(out[strings.TrimSuffix(k, "[]")], v...)
		}
	case strings.HasPrefix(ct, "multipart/"):
		r := multipart.NewReader(bytes.NewReader(data), ctParams["boundary"])
		for {
			part, err := r.NextPart()
			if err != nil {
				break
			}
			if part.FileName() != "" {
				file = part.FileName()
				continue
			}
			v, _ := io.ReadAll(part)
			k := strings.TrimSuffix(part.FormName(), "[]")
			out[k] = append(out[k], string(v))
		}
	}
	return out, file
}

// answering returns a respond function that answers every request with status and body.
func answering(status int, body string) func(*http.Request) (*http.Response, error) {
	return func(req *http.Request) (*http.Response, error) { return jsonResponse(req, status, body), nil }
}

// blockUntilDone is a respond function that waits until the request's context is done and
// returns its error, as a real sender does when a deadline passes or the run is cancelled.
// before, when set, runs first (to cancel the run from inside the request).
func blockUntilDone(before func()) func(*http.Request) (*http.Response, error) {
	return func(req *http.Request) (*http.Response, error) {
		if before != nil {
			before()
		}
		<-req.Context().Done()
		return nil, req.Context().Err()
	}
}

// offlineTest builds a test context for commands that need credentials and the API: env (nil
// is empty) plus CLOUDINARY_URL and CLOUDINARY_ACCOUNT_URL set to the dummy testCloudURL and
// testAccountURL unless env sets them, and a fakeAPI that answers as fakeCloudinary does. The
// home directory is NewTest's, which has no config file.
func offlineTest(env map[string]string) (*runctx.Context, *fakeAPI) {
	e := maps.Clone(env)
	if e == nil {
		e = map[string]string{}
	}
	if _, ok := e["CLOUDINARY_URL"]; !ok {
		e["CLOUDINARY_URL"] = testCloudURL
	}
	if _, ok := e["CLOUDINARY_ACCOUNT_URL"]; !ok {
		e["CLOUDINARY_ACCOUNT_URL"] = testAccountURL
	}
	rc, _, _ := runctx.NewTest("", e)
	api := &fakeAPI{respond: fakeCloudinary}
	rc.HTTP = api
	return rc, api
}

// runOffline runs args in offlineTest(env).
func runOffline(env map[string]string, args []string) result {
	rc, _ := offlineTest(env)
	return runWith(context.Background(), rc, args)
}
