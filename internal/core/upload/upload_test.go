package upload

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private/privatetest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/sign"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// Test credentials: made up, never real.
const (
	testCloud  = "demo"
	testKey    = "test-key-123456"
	testSecret = "test-secret-abcdef"
)

// call is one request the fake service received.
type call struct {
	path     string
	uploadID string
	rng      string // the Content-Range header, "" for a single request
	start    int64
	end      int64 // inclusive
	total    int64
	fields   map[string]string
	file     []byte
	fileName string
}

// fakeService is a transport.Doer that behaves like the upload endpoint, checks every request
// (signature, range, data) and records it. hook, when set, runs after the checks and may answer
// instead (a failure, or a cancellation).
type fakeService struct {
	t    *testing.T
	data []byte // the file being uploaded, to check each part's bytes

	mu    sync.Mutex
	calls []call
	held  map[string]map[int64]int64 // upload ID -> part start -> part length
	hook  func(n int, c call, req *http.Request) (*http.Response, error)
}

func newFake(t *testing.T, data []byte) *fakeService {
	return &fakeService{t: t, data: data, held: map[string]map[int64]int64{}}
}

func answer(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(body))}
}

func (f *fakeService) Do(req *http.Request) (*http.Response, error) {
	f.t.Helper()
	c := f.parse(req)
	f.mu.Lock()
	n := len(f.calls)
	f.calls = append(f.calls, c)
	hook := f.hook
	f.mu.Unlock()
	if hook != nil {
		if resp, err := hook(n, c, req); resp != nil || err != nil {
			return resp, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if c.rng == "" {
		return answer(200, fmt.Sprintf(`{"public_id":%q,"bytes":%d,"extra":{"kept":true}}`, c.fields["public_id"], len(c.file))), nil
	}
	parts := f.held[c.uploadID]
	if parts == nil {
		parts = map[int64]int64{}
		f.held[c.uploadID] = parts
	}
	parts[c.start] = c.end - c.start + 1
	var held int64
	for _, l := range parts {
		held += l
	}
	pid := c.fields["public_id"]
	if pid == "" {
		pid = "generated-" + c.uploadID
	}
	if c.end+1 == c.total {
		if held != c.total {
			return answer(200, fmt.Sprintf(`{"bytes":%d,"done":false,"kind":"x","public_id":%q,"resource_type":"raw"}`, held, pid)), nil
		}
		return answer(200, fmt.Sprintf(`{"public_id":%q,"bytes":%d,"done":true,"unknown_field":[1,2]}`, pid, held)), nil
	}
	return answer(200, fmt.Sprintf(`{"bytes":%d,"done":false,"kind":"x","public_id":%q,"resource_type":"raw"}`, held, pid)), nil
}

// parse reads and checks one request: the path, the signature over every field, the range and
// that the part's bytes are the file's bytes in that range.
func (f *fakeService) parse(req *http.Request) call {
	t := f.t
	t.Helper()
	c := call{path: req.URL.Path, fields: map[string]string{}, uploadID: req.Header.Get("X-Unique-Upload-Id"), rng: req.Header.Get("Content-Range")}
	mt, mp, err := mime.ParseMediaType(req.Header.Get("Content-Type"))
	if err != nil || mt != "multipart/form-data" {
		t.Errorf("content type %q", req.Header.Get("Content-Type"))
		return c
	}
	r := multipart.NewReader(req.Body, mp["boundary"])
	for {
		p, err := r.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Errorf("multipart: %v", err)
			return c
		}
		data, _ := io.ReadAll(p)
		if p.FormName() == "file" && p.FileName() != "" {
			c.file, c.fileName = data, p.FileName()
			continue
		}
		c.fields[p.FormName()] = string(data)
	}
	if strings.HasPrefix(req.Header.Get("Authorization"), "Bearer ") {
		// A sign-in's token authenticates it: nothing is signed (bearer_test.go).
		if _, has := c.fields["signature"]; has || c.fields["api_key"] != "" {
			t.Errorf("a request with a token is signed: %v", c.fields)
		}
	} else {
		var toSign []sign.Param
		for k, v := range c.fields {
			if k != "signature" && k != "api_key" && k != "file" {
				toSign = append(toSign, sign.Param{Key: k, Value: v})
			}
		}
		if c.fields["timestamp"] == "" || c.fields["api_key"] != testKey {
			t.Errorf("request has no timestamp or api_key: %v", c.fields)
		}
		if want := sign.Sign(toSign, testSecret, sign.SHA1, sign.DefaultVersion); c.fields["signature"] != want {
			t.Errorf("signature %q, want %q", c.fields["signature"], want)
		}
	}
	if c.rng != "" {
		if _, err := fmt.Sscanf(c.rng, "bytes %d-%d/%d", &c.start, &c.end, &c.total); err != nil {
			t.Errorf("Content-Range %q: %v", c.rng, err)
		}
		if c.uploadID == "" {
			t.Errorf("part without X-Unique-Upload-Id")
		}
		if c.total != int64(len(f.data)) || c.end < c.start || c.end >= c.total {
			t.Errorf("bad range %q for %d bytes", c.rng, len(f.data))
		} else if !bytes.Equal(c.file, f.data[c.start:c.end+1]) {
			t.Errorf("part %q carries the wrong bytes", c.rng)
		}
	}
	return c
}

func (f *fakeService) recorded() []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func newClient(d transport.Doer) *transport.Client {
	return &transport.Client{
		Creds:     config.Credentials{CloudName: testCloud, APIKey: testKey, APISecret: testSecret, APIHost: "https://api.example.test"},
		HTTP:      d,
		UserAgent: "test",
	}
}

type event struct {
	name string
	kv   map[string]any
}

type recorder struct {
	mu     sync.Mutex
	events []event
}

func (r *recorder) progress(name string, kv ...any) {
	m := map[string]any{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i].(string)] = kv[i+1]
	}
	r.mu.Lock()
	r.events = append(r.events, event{name, m})
	r.mu.Unlock()
}

func (r *recorder) named(name string) []event {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []event
	for _, e := range r.events {
		if e.name == name {
			out = append(out, e)
		}
	}
	return out
}

// testOptions uses parts of 10 bytes above 10 bytes.
func testOptions(t *testing.T, rec *recorder) Options {
	o := Options{PartSize: 10, Threshold: 10, StateDir: filepath.Join(t.TempDir(), "state"), minPartSize: 1}
	if rec != nil {
		o.Progress = rec.progress
	}
	return o
}

func writeFile(t *testing.T, size int) (string, []byte) {
	t.Helper()
	data := make([]byte, size)
	_, _ = rand.Read(data)
	path := filepath.Join(t.TempDir(), "asset.raw")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path, data
}

func sessionFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, filepath.Join(dir, e.Name()))
	}
	return out
}

func readSession(t *testing.T, dir string) session {
	t.Helper()
	files := sessionFiles(t, dir)
	if len(files) != 1 {
		t.Fatalf("want one session file in %s, got %v", dir, files)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var s session
	if err := json.Unmarshal(data, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func wantCode(t *testing.T, err error, code clierr.Code) *clierr.Error {
	t.Helper()
	var ce *clierr.Error
	if !errors.As(err, &ce) || ce.Code != code {
		t.Fatalf("error %v, want code %s", err, code)
	}
	if ce.Fix == "" {
		t.Errorf("error %s has no fix", code)
	}
	return ce
}

// ranges lists the Content-Range of each part call.
func ranges(calls []call) []string {
	var out []string
	for _, c := range calls {
		out = append(out, c.rng)
	}
	return out
}

func TestSingleUpload(t *testing.T) {
	path, data := writeFile(t, 10)
	fake := newFake(t, data)
	rec := &recorder{}
	opt := testOptions(t, rec)
	params := Params{{Key: "public_id", Value: "folder/x"}, {Key: "tags", Value: "a,b"}, {Key: "overwrite", Value: false}}
	res, err := File(context.Background(), newClient(fake), path, params, opt)
	if err != nil {
		t.Fatal(err)
	}
	calls := fake.recorded()
	if len(calls) != 1 {
		t.Fatalf("%d calls, want 1", len(calls))
	}
	c := calls[0]
	if c.path != "/v1_1/demo/auto/upload" || c.rng != "" || c.uploadID != "" {
		t.Errorf("call %+v", c)
	}
	if !bytes.Equal(c.file, data) || c.fileName != "asset.raw" {
		t.Errorf("file part %q (%d bytes)", c.fileName, len(c.file))
	}
	if c.fields["public_id"] != "folder/x" || c.fields["tags"] != "a,b" || c.fields["overwrite"] != "0" {
		t.Errorf("fields %v", c.fields)
	}
	want := `{"public_id":"folder/x","bytes":10,"extra":{"kept":true}}`
	if string(res.Body) != want || res.Parts != 1 || res.Resumed || res.DryRun {
		t.Errorf("result %+v body %s", res, res.Body)
	}
	if files := sessionFiles(t, opt.StateDir); len(files) != 0 {
		t.Errorf("single upload saved state: %v", files)
	}
	if ev := rec.named(EventPart); len(ev) != 1 || ev[0].kv["parts"] != 1 || ev[0].kv["bytes_total"] != int64(10) {
		t.Errorf("events %v", rec.events)
	}
}

func TestSingleUploadNotRetried(t *testing.T) {
	path, data := writeFile(t, 10)
	fake := newFake(t, data)
	fake.hook = func(int, call, *http.Request) (*http.Response, error) {
		return answer(503, `{"error":{"message":"busy"}}`), nil
	}
	_, err := File(context.Background(), newClient(fake), path, nil, testOptions(t, nil))
	if ce := wantCode(t, err, clierr.API); ce.HTTPStatus != 503 {
		t.Errorf("status %d", ce.HTTPStatus)
	}
	if n := len(fake.recorded()); n != 1 {
		t.Errorf("single upload sent %d times, want 1", n)
	}
}

func TestThresholdBoundary(t *testing.T) {
	for _, tc := range []struct {
		size  int
		parts int
	}{{10, 1}, {11, 2}} {
		t.Run(fmt.Sprint(tc.size), func(t *testing.T) {
			path, data := writeFile(t, tc.size)
			fake := newFake(t, data)
			res, err := File(context.Background(), newClient(fake), path, nil, testOptions(t, nil))
			if err != nil {
				t.Fatal(err)
			}
			calls := fake.recorded()
			if len(calls) != tc.parts || res.Parts != tc.parts {
				t.Fatalf("%d calls, result parts %d, want %d", len(calls), res.Parts, tc.parts)
			}
			if tc.parts == 1 && calls[0].rng != "" {
				t.Errorf("size == threshold was sent in parts")
			}
			if tc.parts > 1 && calls[0].rng == "" {
				t.Errorf("size > threshold was sent whole")
			}
		})
	}
}

func TestPartRanges(t *testing.T) {
	cases := []struct {
		size int
		want []string
	}{
		{30, []string{"bytes 0-9/30", "bytes 10-19/30", "bytes 20-29/30"}},
		{35, []string{"bytes 0-9/35", "bytes 10-19/35", "bytes 20-29/35", "bytes 30-34/35"}},
		{21, []string{"bytes 0-9/21", "bytes 10-19/21", "bytes 20-20/21"}},
	}
	for _, tc := range cases {
		for _, given := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d/public_id_given=%v", tc.size, given), func(t *testing.T) {
				path, data := writeFile(t, tc.size)
				fake := newFake(t, data)
				opt := testOptions(t, nil)
				opt.ResourceType = "raw"
				var params Params
				if given {
					params = Params{{Key: "public_id", Value: "mine"}}
				}
				res, err := File(context.Background(), newClient(fake), path, params, opt)
				if err != nil {
					t.Fatal(err)
				}
				calls := fake.recorded()
				if got := ranges(calls); !slices.Equal(got, tc.want) {
					t.Fatalf("ranges %v, want %v", got, tc.want)
				}
				first := calls[0]
				if len(first.uploadID) < 16 {
					t.Errorf("upload ID %q is shorter than 16 characters", first.uploadID)
				}
				timestamps := map[string]bool{}
				for i, c := range calls {
					if c.path != "/v1_1/demo/raw/upload" || c.uploadID != first.uploadID {
						t.Errorf("part %d: path %s, ID %s", i+1, c.path, c.uploadID)
					}
					timestamps[c.fields["timestamp"]] = true
					wantPID := "mine"
					if !given {
						wantPID = ""
						if i > 0 {
							wantPID = "generated-" + first.uploadID
						}
					}
					if c.fields["public_id"] != wantPID {
						t.Errorf("part %d public_id %q, want %q", i+1, c.fields["public_id"], wantPID)
					}
				}
				var final map[string]any
				if err := json.Unmarshal(res.Body, &final); err != nil || final["done"] != true || final["bytes"] != float64(tc.size) {
					t.Errorf("final body %s", res.Body)
				}
				if res.Parts != len(tc.want) || res.Resumed {
					t.Errorf("result %+v", res)
				}
				if files := sessionFiles(t, opt.StateDir); len(files) != 0 {
					t.Errorf("session left after success: %v", files)
				}
			})
		}
	}
}

func TestPartRetriedThenSucceeds(t *testing.T) {
	path, data := writeFile(t, 30)
	fake := newFake(t, data)
	failures := 0
	fake.hook = func(_ int, c call, _ *http.Request) (*http.Response, error) {
		if c.start == 10 && failures < 2 {
			failures++
			if failures == 1 {
				return answer(502, `<html>bad gateway</html>`), nil
			}
			return nil, errors.New("connection reset by peer")
		}
		return nil, nil
	}
	rec := &recorder{}
	opt := testOptions(t, rec)
	res, err := File(context.Background(), newClient(fake), path, nil, opt)
	if err != nil {
		t.Fatal(err)
	}
	calls := fake.recorded()
	want := []string{"bytes 0-9/30", "bytes 10-19/30", "bytes 10-19/30", "bytes 10-19/30", "bytes 20-29/30"}
	if got := ranges(calls); !slices.Equal(got, want) {
		t.Fatalf("ranges %v, want %v", got, want)
	}
	for _, c := range calls[1:] {
		if c.uploadID != calls[0].uploadID {
			t.Errorf("retry changed the upload ID")
		}
	}
	retries := rec.named(EventRetry)
	if len(retries) != 2 || retries[0].kv["code"] != "API" || retries[1].kv["code"] != "NETWORK" ||
		retries[0].kv["part"] != 2 || retries[1].kv["attempt"] != 2 {
		t.Errorf("retry events %v", retries)
	}
	if res.Parts != 3 {
		t.Errorf("result %+v", res)
	}
}

func TestPartRetriesExhausted(t *testing.T) {
	path, data := writeFile(t, 30)
	fake := newFake(t, data)
	fake.hook = func(_ int, c call, _ *http.Request) (*http.Response, error) {
		if c.start == 10 {
			return nil, errors.New("connection refused")
		}
		return nil, nil
	}
	opt := testOptions(t, nil)
	opt.MaxPartRetries = 2
	_, err := File(context.Background(), newClient(fake), path, nil, opt)
	_ = wantCode(t, err, clierr.Network)
	want := []string{"bytes 0-9/30", "bytes 10-19/30", "bytes 10-19/30", "bytes 10-19/30"}
	if got := ranges(fake.recorded()); !slices.Equal(got, want) {
		t.Fatalf("ranges %v, want %v", got, want)
	}
	s := readSession(t, opt.StateDir)
	if s.BytesAccepted != 10 || s.UploadID != fake.recorded()[0].uploadID || s.Size != 30 || s.PartSize != 10 {
		t.Errorf("session %+v", s)
	}
}

func TestPartClientErrorNotRetried(t *testing.T) {
	path, data := writeFile(t, 30)
	fake := newFake(t, data)
	fake.hook = func(_ int, c call, _ *http.Request) (*http.Response, error) {
		if c.start == 10 {
			return answer(400, `{"error":{"message":"All parts except EOF-chunk must be larger than 5mb"}}`), nil
		}
		return nil, nil
	}
	rec := &recorder{}
	_, err := File(context.Background(), newClient(fake), path, nil, testOptions(t, rec))
	ce := wantCode(t, err, clierr.API)
	if ce.HTTPStatus != 400 || ce.APIMessage == "" {
		t.Errorf("error %+v", ce)
	}
	if n := len(fake.recorded()); n != 2 {
		t.Errorf("%d calls, want 2 (no retry after 400)", n)
	}
	if len(rec.named(EventRetry)) != 0 {
		t.Errorf("retry event after 400")
	}
}

func TestCancelThenResume(t *testing.T) {
	path, data := writeFile(t, 40)
	fake := newFake(t, data)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fake.hook = func(_ int, c call, req *http.Request) (*http.Response, error) {
		if c.start == 10 {
			cancel() // interrupted while part 2 is in flight
			return nil, req.Context().Err()
		}
		return nil, nil
	}
	rec := &recorder{}
	opt := testOptions(t, rec)
	_, err := File(ctx, newClient(fake), path, nil, opt)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error %v, want context.Canceled", err)
	}
	if len(rec.named(EventRetry)) != 0 {
		t.Errorf("a cancelled part was retried")
	}
	first := fake.recorded()
	if got := ranges(first); !slices.Equal(got, []string{"bytes 0-9/40", "bytes 10-19/40"}) {
		t.Fatalf("first run ranges %v", got)
	}
	s := readSession(t, opt.StateDir)
	if s.BytesAccepted != 10 || s.UploadID != first[0].uploadID || s.PublicID != "generated-"+first[0].uploadID {
		t.Fatalf("session %+v", s)
	}

	fake.hook = nil
	fake.mu.Lock()
	fake.calls = nil
	fake.mu.Unlock()
	rec2 := &recorder{}
	opt.Progress = rec2.progress
	res, err := File(context.Background(), newClient(fake), path, nil, opt)
	if err != nil {
		t.Fatal(err)
	}
	second := fake.recorded()
	if got := ranges(second); !slices.Equal(got, []string{"bytes 10-19/40", "bytes 20-29/40", "bytes 30-39/40"}) {
		t.Fatalf("resumed ranges %v", got)
	}
	for _, c := range second {
		if c.uploadID != first[0].uploadID || c.fields["public_id"] != s.PublicID {
			t.Errorf("resumed part %s: ID %s public_id %q", c.rng, c.uploadID, c.fields["public_id"])
		}
	}
	if !res.Resumed || res.Parts != 4 {
		t.Errorf("result %+v", res)
	}
	if ev := rec2.named(EventResumed); len(ev) != 1 || ev[0].kv["part"] != 2 || ev[0].kv["bytes_accepted"] != int64(10) {
		t.Errorf("resumed events %v", ev)
	}
	if files := sessionFiles(t, opt.StateDir); len(files) != 0 {
		t.Errorf("session left after success: %v", files)
	}
}

func TestCancelledBeforeStart(t *testing.T) {
	path, data := writeFile(t, 30)
	fake := newFake(t, data)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := File(ctx, newClient(fake), path, nil, testOptions(t, nil))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error %v", err)
	}
	if n := len(fake.recorded()); n != 0 {
		t.Errorf("%d calls after cancellation", n)
	}
}

// interrupted runs an upload that stops after part 1 and returns the options it used.
func interrupted(t *testing.T, path string, data []byte, params Params) (Options, string) {
	t.Helper()
	fake := newFake(t, data)
	fake.hook = func(_ int, c call, _ *http.Request) (*http.Response, error) {
		if c.start == 10 {
			return answer(400, `{"error":{"message":"stop"}}`), nil
		}
		return nil, nil
	}
	opt := testOptions(t, nil)
	if _, err := File(context.Background(), newClient(fake), path, params, opt); err == nil {
		t.Fatal("interrupted upload succeeded")
	}
	s := readSession(t, opt.StateDir)
	if s.BytesAccepted != 10 {
		t.Fatalf("session %+v", s)
	}
	return opt, s.UploadID
}

func TestSessionDiscarded(t *testing.T) {
	params := Params{{Key: "tags", Value: "a"}}
	cases := map[string]func(t *testing.T, path string) (Params, []byte){
		"size changed": func(t *testing.T, path string) (Params, []byte) {
			data := make([]byte, 31)
			_, _ = rand.Read(data)
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			return params, data
		},
		"mod time changed": func(t *testing.T, path string) (Params, []byte) {
			later := time.Now().Add(time.Hour)
			if err := os.Chtimes(path, later, later); err != nil {
				t.Fatal(err)
			}
			data, _ := os.ReadFile(path)
			return params, data
		},
		"params changed": func(t *testing.T, path string) (Params, []byte) {
			data, _ := os.ReadFile(path)
			return Params{{Key: "tags", Value: "b"}}, data
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			path, data := writeFile(t, 30)
			opt, oldID := interrupted(t, path, data, params)
			newParams, newData := change(t, path)
			fake := newFake(t, newData)
			rec := &recorder{}
			opt.Progress = rec.progress
			res, err := File(context.Background(), newClient(fake), path, newParams, opt)
			if err != nil {
				t.Fatal(err)
			}
			calls := fake.recorded()
			if calls[0].start != 0 || calls[0].uploadID == oldID || res.Resumed || len(rec.named(EventResumed)) != 0 {
				t.Errorf("session was not discarded: first range %s, same ID %v, result %+v", calls[0].rng, calls[0].uploadID == oldID, res)
			}
		})
	}
}

func TestSessionTimestampIgnoredInParamsHash(t *testing.T) {
	a := paramsHash("demo", "auto", Params{{Key: "tags", Value: "a"}, {Key: "timestamp", Value: "1"}, {Key: "signature", Value: "x"}})
	b := paramsHash("demo", "auto", Params{{Key: "tags", Value: "a"}, {Key: "timestamp", Value: "2"}})
	if a != b {
		t.Errorf("timestamp or signature changed the params hash")
	}
	if a == paramsHash("demo", "image", Params{{Key: "tags", Value: "a"}}) || a == paramsHash("other", "auto", Params{{Key: "tags", Value: "a"}}) {
		t.Errorf("resource type or cloud did not change the params hash")
	}
}

func TestSessionFileHasNoSecretAndIsPrivate(t *testing.T) {
	path, data := writeFile(t, 30)
	opt, _ := interrupted(t, path, data, Params{{Key: "public_id", Value: "p"}})
	files := sessionFiles(t, opt.StateDir)
	if len(files) != 1 {
		t.Fatalf("files %v", files)
	}
	privatetest.File(t, files[0])
	privatetest.Dir(t, opt.StateDir)
	raw, _ := os.ReadFile(files[0])
	for _, bad := range []string{testSecret, testKey, "signature\"", "timestamp", "api_key"} {
		if bytes.Contains(raw, []byte(bad)) {
			t.Errorf("session file contains %q", bad)
		}
	}
	var keys map[string]any
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatal(err)
	}
	want := []string{"bytes_accepted", "file", "mod_time", "params_hash", "part_size", "size", "upload_id"}
	got := slices.Sorted(func(yield func(string) bool) {
		for k := range keys {
			if !yield(k) {
				return
			}
		}
	})
	if !slices.Equal(got, want) {
		t.Errorf("session keys %v, want %v", got, want)
	}
	abs, _ := filepath.Abs(path)
	if keys["file"] != abs {
		t.Errorf("file %v, want %s", keys["file"], abs)
	}
}

func TestNoStateDirSavesNothing(t *testing.T) {
	path, data := writeFile(t, 30)
	fake := newFake(t, data)
	fake.hook = func(_ int, c call, _ *http.Request) (*http.Response, error) {
		if c.start == 10 {
			return answer(400, `{}`), nil
		}
		return nil, nil
	}
	opt := testOptions(t, nil)
	opt.StateDir = ""
	if _, err := File(context.Background(), newClient(fake), path, nil, opt); err == nil {
		t.Fatal("want an error")
	}
	fake.hook = nil
	fake.mu.Lock()
	fake.calls = nil
	fake.mu.Unlock()
	res, err := File(context.Background(), newClient(fake), path, nil, opt)
	if err != nil {
		t.Fatal(err)
	}
	if calls := fake.recorded(); calls[0].start != 0 || res.Resumed {
		t.Errorf("an upload without a state dir resumed: first range %s", calls[0].rng)
	}
}

func TestDryRun(t *testing.T) {
	for _, tc := range []struct {
		size  int
		parts int
	}{{10, 1}, {35, 4}} {
		t.Run(fmt.Sprint(tc.size), func(t *testing.T) {
			path, data := writeFile(t, tc.size)
			fake := newFake(t, data)
			c := newClient(fake)
			c.DryRun = true
			rec := &recorder{}
			opt := testOptions(t, rec)
			res, err := File(context.Background(), c, path, Params{{Key: "public_id", Value: "x"}}, opt)
			if err != nil {
				t.Fatal(err)
			}
			if n := len(fake.recorded()); n != 0 {
				t.Errorf("dry run sent %d requests", n)
			}
			if _, err := os.Stat(opt.StateDir); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("dry run touched the state dir: %v", err)
			}
			if !res.DryRun || res.Parts != tc.parts || len(rec.events) != 0 {
				t.Errorf("result %+v events %v", res, rec.events)
			}
			var desc map[string]any
			if err := json.Unmarshal(res.Body, &desc); err != nil {
				t.Fatalf("description %s: %v", res.Body, err)
			}
			if strings.Contains(string(res.Body), testSecret) {
				t.Errorf("description has the secret")
			}
			headers, _ := desc["headers"].(map[string]any)
			if tc.parts > 1 {
				if desc["parts"] != float64(tc.parts) || headers["Content-Range"] != "bytes 0-9/35" || headers["X-Unique-Upload-Id"] == nil {
					t.Errorf("description %s", res.Body)
				}
			} else if _, ok := desc["parts"]; ok || headers["Content-Range"] != nil {
				t.Errorf("single description %s", res.Body)
			}
		})
	}
}

func TestProgressEvents(t *testing.T) {
	path, data := writeFile(t, 25)
	fake := newFake(t, data)
	rec := &recorder{}
	if _, err := File(context.Background(), newClient(fake), path, nil, testOptions(t, rec)); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range rec.events {
		got = append(got, fmt.Sprintf("%s %v %v/%v %v/%v", e.name, e.kv["file"] == path, e.kv["part"], e.kv["parts"], e.kv["bytes_sent"], e.kv["bytes_total"]))
	}
	want := []string{"upload.part true 1/3 10/25", "upload.part true 2/3 20/25", "upload.part true 3/3 25/25"}
	if !slices.Equal(got, want) {
		t.Errorf("events %v, want %v", got, want)
	}
}

func TestResumeRestartsWhenServiceLostParts(t *testing.T) {
	path, data := writeFile(t, 30)
	opt, oldID := interrupted(t, path, data, nil)
	fake := newFake(t, data) // a new service that holds nothing for oldID
	rec := &recorder{}
	opt.Progress = rec.progress
	res, err := File(context.Background(), newClient(fake), path, nil, opt)
	if err != nil {
		t.Fatal(err)
	}
	calls := fake.recorded()
	want := []string{"bytes 10-19/30", "bytes 0-9/30", "bytes 10-19/30", "bytes 20-29/30"}
	if got := ranges(calls); !slices.Equal(got, want) {
		t.Fatalf("ranges %v, want %v", got, want)
	}
	if calls[0].uploadID != oldID || calls[1].uploadID == oldID || calls[3].uploadID != calls[1].uploadID {
		t.Errorf("upload IDs: resume should use the saved one, the restart a new one")
	}
	if calls[1].fields["public_id"] != "" {
		t.Errorf("restart kept the old public_id %q", calls[1].fields["public_id"])
	}
	if ev := rec.named(EventRestart); len(ev) != 1 {
		t.Errorf("restart events %v", rec.events)
	}
	if res.Resumed {
		t.Errorf("a restarted upload is reported as resumed")
	}
}

func TestLastPartNotDone(t *testing.T) {
	path, data := writeFile(t, 30)
	fake := newFake(t, data)
	fake.hook = func(_ int, c call, _ *http.Request) (*http.Response, error) {
		if c.start == 20 {
			return answer(200, `{"bytes":10,"done":false}`), nil
		}
		return nil, nil
	}
	opt := testOptions(t, nil)
	_, err := File(context.Background(), newClient(fake), path, nil, opt)
	_ = wantCode(t, err, clierr.API)
	if files := sessionFiles(t, opt.StateDir); len(files) != 0 {
		t.Errorf("session kept after the service lost the upload: %v", files)
	}
}

func TestLenientFinalResponse(t *testing.T) {
	path, data := writeFile(t, 30)
	fake := newFake(t, data)
	fake.hook = func(_ int, c call, _ *http.Request) (*http.Response, error) {
		switch c.start {
		case 0:
			return answer(200, `not json`), nil
		case 20:
			return answer(200, `{"new_field":true}`), nil
		}
		return nil, nil
	}
	res, err := File(context.Background(), newClient(fake), path, nil, testOptions(t, nil))
	if err != nil || string(res.Body) != `{"new_field":true}` {
		t.Fatalf("result %s, error %v", res.Body, err)
	}
}

func TestFileErrors(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.jpg")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c := newClient(newFake(t, nil))
	missing := filepath.Join(dir, "missing.jpg")
	_, err := File(context.Background(), c, missing, nil, testOptions(t, nil))
	if ce := wantCode(t, err, clierr.IO); !strings.Contains(ce.Fix, missing) {
		t.Errorf("fix %q does not name the path", ce.Fix)
	}
	_, err = File(context.Background(), c, dir, nil, testOptions(t, nil))
	_ = wantCode(t, err, clierr.Usage)
	_, err = File(context.Background(), c, empty, nil, testOptions(t, nil))
	_ = wantCode(t, err, clierr.Usage)

	path, _ := writeFile(t, 30)
	_, err = File(context.Background(), c, path, nil, Options{PartSize: 5_000_000})
	_ = wantCode(t, err, clierr.Usage)
}

func TestFileUnreadable(t *testing.T) {
	// Tests run as root here, which reads a mode-000 file, so the mapping is checked directly.
	err := fileError("/x/a.jpg", &fs.PathError{Op: "open", Path: "/x/a.jpg", Err: fs.ErrPermission})
	if ce := wantCode(t, err, clierr.IO); !strings.Contains(ce.Fix, "/x/a.jpg") || !strings.Contains(ce.Message, "permission") {
		t.Errorf("error %+v", ce)
	}
	err = fileError("/x/a.jpg", errors.New("odd"))
	if ce := wantCode(t, err, clierr.IO); !strings.Contains(ce.Fix, "/x/a.jpg") {
		t.Errorf("error %+v", ce)
	}
}

func TestDefaults(t *testing.T) {
	o, err := Options{}.withDefaults()
	if err != nil {
		t.Fatal(err)
	}
	if o.ResourceType != "auto" || o.PartSize != 20_000_000 || o.Threshold != 20_000_000 || o.MaxPartRetries != 3 {
		t.Errorf("defaults %+v", o)
	}
	if _, err := (Options{PartSize: MinPartSize}).withDefaults(); err != nil {
		t.Errorf("5 MiB parts rejected: %v", err)
	}
	if o, _ := (Options{MaxPartRetries: -1}).withDefaults(); o.MaxPartRetries != 0 {
		t.Errorf("negative retries gave %d", o.MaxPartRetries)
	}
}

func TestRemote(t *testing.T) {
	var got *http.Request
	var fields map[string]string
	doer := doerFunc(func(req *http.Request) (*http.Response, error) {
		got = req
		_, mp, _ := mime.ParseMediaType(req.Header.Get("Content-Type"))
		r := multipart.NewReader(req.Body, mp["boundary"])
		fields = map[string]string{}
		for {
			p, err := r.NextPart()
			if err != nil {
				break
			}
			if p.FileName() != "" {
				t.Errorf("remote upload sent a file part")
			}
			b, _ := io.ReadAll(p)
			fields[p.FormName()] = string(b)
		}
		return answer(200, `{"public_id":"r"}`), nil
	})
	opt := testOptions(t, nil)
	opt.ResourceType = "image"
	res, err := Remote(context.Background(), newClient(doer), "https://example.com/a.jpg", Params{{Key: "public_id", Value: "r"}}, opt)
	if err != nil {
		t.Fatal(err)
	}
	if got.URL.Path != "/v1_1/demo/image/upload" || fields["file"] != "https://example.com/a.jpg" || fields["signature"] == "" {
		t.Errorf("request %s fields %v", got.URL.Path, fields)
	}
	if string(res.Body) != `{"public_id":"r"}` || res.Parts != 1 {
		t.Errorf("result %+v", res)
	}
	_, err = Remote(context.Background(), newClient(doer), " ", nil, opt)
	_ = wantCode(t, err, clierr.Usage)
}

func TestRemoteSecretURL(t *testing.T) {
	const signed = "https://api.example.test/v1_1/src/image/download?signature=abcdef0123456789&api_key=1"
	var sentFile string
	doer := doerFunc(func(req *http.Request) (*http.Response, error) {
		_, mp, _ := mime.ParseMediaType(req.Header.Get("Content-Type"))
		r := multipart.NewReader(req.Body, mp["boundary"])
		for {
			p, err := r.NextPart()
			if err != nil {
				break
			}
			b, _ := io.ReadAll(p)
			if p.FormName() == "file" {
				sentFile = string(b)
			}
		}
		return answer(200, `{"public_id":"r"}`), nil
	})
	var declared []string
	var events []string
	cl := newClient(doer)
	cl.DeclareSecret = func(s string) { declared = append(declared, s) }
	opt := Options{SecretURL: true, Progress: func(event string, kv ...any) { events = append(events, fmt.Sprint(kv...)) }}
	if _, err := Remote(context.Background(), cl, signed, nil, opt); err != nil {
		t.Fatal(err)
	}
	if sentFile != signed {
		t.Errorf("sent %q, want the address unchanged", sentFile)
	}
	if !slices.Contains(declared, signed) {
		t.Errorf("the address was not declared secret: %q", declared)
	}
	for _, e := range events {
		if strings.Contains(e, "signature") {
			t.Errorf("a progress event names the address: %s", e)
		}
	}
	// A dry run describes it as ****.
	cl = newClient(doer)
	cl.DryRun = true
	res, err := Remote(context.Background(), cl, signed, nil, Options{SecretURL: true})
	if err != nil || !res.DryRun || strings.Contains(string(res.Body), "signature=") || !strings.Contains(string(res.Body), "****") {
		t.Errorf("dry run %v: %s", err, res.Body)
	}
}

type doerFunc func(*http.Request) (*http.Response, error)

func (f doerFunc) Do(r *http.Request) (*http.Response, error) { return f(r) }

// stubBearer is a sign-in's token source for the bearer tests: it counts refreshes and hands
// out tok-0, tok-1, ...
type stubBearer struct {
	mu        sync.Mutex
	n         int
	refreshed []string
}

func (b *stubBearer) Token(context.Context) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return fmt.Sprintf("tok-%d", b.n), nil
}

func (b *stubBearer) Refresh(_ context.Context, rejected string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refreshed = append(b.refreshed, rejected)
	b.n++
	return fmt.Sprintf("tok-%d", b.n), nil
}

// A large upload with a sign-in whose token expires part-way: the refused part is sent again
// with a refreshed token, and the upload continues from that part; no part already accepted is
// sent again.
func TestPartRefreshesTokenAndContinues(t *testing.T) {
	path, data := writeFile(t, 30)
	fake := newFake(t, data)
	var auths []string
	fake.hook = func(_ int, c call, req *http.Request) (*http.Response, error) {
		auths = append(auths, c.rng+" "+req.Header.Get("Authorization"))
		if c.start == 10 && req.Header.Get("Authorization") == "Bearer tok-0" {
			return answer(401, `{"error":{"message":"Invalid token"}}`), nil
		}
		return nil, nil
	}
	cl := newClient(fake)
	cl.Creds.APIKey, cl.Creds.APISecret, cl.Creds.APIHost = "", "", "http://127.0.0.1:9"
	bearer := &stubBearer{}
	cl.Bearer = bearer
	res, err := File(context.Background(), cl, path, nil, testOptions(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"bytes 0-9/30 Bearer tok-0", "bytes 10-19/30 Bearer tok-0", "bytes 10-19/30 Bearer tok-1", "bytes 20-29/30 Bearer tok-1"}
	if !slices.Equal(auths, want) {
		t.Fatalf("requests %q, want %q", auths, want)
	}
	if len(bearer.refreshed) != 1 || bearer.refreshed[0] != "tok-0" || res.Parts != 3 {
		t.Errorf("refreshed %v, result %+v", bearer.refreshed, res)
	}
}

// Options.Name names the file in progress events and messages; the file is still read from
// the path given.
func TestNameInEventsAndMessages(t *testing.T) {
	path, data := writeFile(t, 25)
	rec := &recorder{}
	opt := testOptions(t, rec)
	opt.Name = "sub/shown.bin"
	if _, err := File(context.Background(), newClient(newFake(t, data)), path, nil, opt); err != nil {
		t.Fatal(err)
	}
	if len(rec.events) != 3 {
		t.Fatalf("events %v", rec.events)
	}
	for _, e := range rec.events {
		if e.kv["file"] != "sub/shown.bin" {
			t.Errorf("event %v", e)
		}
	}
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.jpg")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c := newClient(newFake(t, nil))
	for _, p := range []string{empty, filepath.Join(dir, "missing.jpg"), dir} {
		_, err := File(context.Background(), c, p, nil, Options{Name: "shown"})
		var ce *clierr.Error
		if !errors.As(err, &ce) || !strings.Contains(ce.Message, "shown") || strings.Contains(ce.Message+ce.Fix, dir) {
			t.Errorf("%s: %v", p, err)
		}
	}
}

// The batch ID and the polling target of --wait are on every part, the request
// that completes the upload included, and the result is that request's answer.
func TestPartsCarryWaitParams(t *testing.T) {
	path, data := writeFile(t, 25)
	fake := newFake(t, data)
	opt := testOptions(t, nil)
	opt.ResourceType = "raw"
	params := Params{{Key: "batch_id", Value: "cld-Zk3v0pQ7mX1cR8tYb2NwEA"}, {Key: "notification_url", Value: "poll://*"},
		{Key: "eager", Value: "w_10"}, {Key: "eager_notification_url", Value: "poll://*"}}
	res, err := File(context.Background(), newClient(fake), path, params, opt)
	if err != nil {
		t.Fatal(err)
	}
	calls := fake.recorded()
	if len(calls) != 3 {
		t.Fatalf("%d parts", len(calls))
	}
	for i, c := range calls {
		if c.fields["batch_id"] != "cld-Zk3v0pQ7mX1cR8tYb2NwEA" || c.fields["notification_url"] != "poll://*" || c.fields["eager_notification_url"] != "poll://*" {
			t.Errorf("part %d fields %v", i+1, c.fields)
		}
	}
	var final map[string]any
	if json.Unmarshal(res.Body, &final) != nil || final["done"] != true {
		t.Errorf("result is not the completing part's answer: %s", res.Body)
	}
}

// A part that fails once the client's deadline has passed is not sent again, so no retry event
// is emitted for it: an upload.retry event always precedes a send that happens.
func TestNoRetryEventAfterDeadline(t *testing.T) {
	path, data := writeFile(t, 30)
	fake := newFake(t, data)
	var mu sync.Mutex
	clock := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	deadline := clock.Add(10 * time.Second)
	fake.hook = func(_ int, c call, _ *http.Request) (*http.Response, error) {
		if c.start == 10 {
			// The part runs out of the time limit: the clock passes the deadline.
			mu.Lock()
			clock = deadline.Add(time.Second)
			mu.Unlock()
			return nil, errors.New("connection reset by peer")
		}
		return nil, nil
	}
	rec := &recorder{}
	cl := newClient(fake)
	cl.Deadline = deadline
	cl.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	_, err := File(context.Background(), cl, path, nil, testOptions(t, rec))
	if err == nil {
		t.Fatal("no error")
	}
	if got := ranges(fake.recorded()); !slices.Equal(got, []string{"bytes 0-9/30", "bytes 10-19/30"}) {
		t.Fatalf("ranges %v", got)
	}
	if retries := rec.named(EventRetry); len(retries) != 0 {
		t.Errorf("retry events for retries never sent: %v", retries)
	}
}

// At the boundary: the clock is just before the deadline when the failed part is looked at,
// and past it when the send would be made. One reading of the clock decides both whether the
// part is sent again and whether the retry event is emitted, so no event is emitted for a send
// that is not made.
func TestNoRetryEventAtDeadlineBoundary(t *testing.T) {
	path, data := writeFile(t, 30)
	fake := newFake(t, data)
	var mu sync.Mutex
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	deadline := start.Add(10 * time.Second)
	edge := false // after the failure: the next reading is before the deadline, every later one past it
	reads := 0
	fake.hook = func(_ int, c call, _ *http.Request) (*http.Response, error) {
		if c.start == 10 {
			mu.Lock()
			edge = true
			mu.Unlock()
			return nil, errors.New("connection reset by peer")
		}
		return nil, nil
	}
	rec := &recorder{}
	cl := newClient(fake)
	cl.Deadline = deadline
	cl.Now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		if !edge {
			return start
		}
		reads++
		if reads == 1 {
			return deadline.Add(-time.Millisecond)
		}
		return deadline.Add(time.Millisecond)
	}
	_, err := File(context.Background(), cl, path, nil, testOptions(t, rec))
	if err == nil {
		t.Fatal("no error")
	}
	got := ranges(fake.recorded())
	if retries := rec.named(EventRetry); len(retries) != len(got)-2 {
		t.Errorf("%d retry events for %d resends made (%v)", len(retries), len(got)-2, got)
	}
}
