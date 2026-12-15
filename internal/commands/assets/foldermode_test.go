package assets

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

type fakeDoer struct {
	status int
	body   string
	reqs   []*http.Request
}

func (f *fakeDoer) Do(req *http.Request) (*http.Response, error) {
	f.reqs = append(f.reqs, req)
	return &http.Response{StatusCode: f.status, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(f.body))}, nil
}

func fakeClient(d *fakeDoer) *transport.Client {
	return &transport.Client{
		Creds: config.Credentials{CloudName: "demo", APIKey: "key", APISecret: "test-secret",
			APIHost: "https://api.cloudinary.com", Options: map[string]string{}},
		HTTP: d, UserAgent: "test", MaxWait: time.Second, DefaultTimeout: time.Minute,
	}
}

func TestResolveFolderModeFlagWins(t *testing.T) {
	for flag, want := range map[string]FolderMode{"fixed": FolderFixed, "dynamic": FolderDynamic, "Dynamic": FolderDynamic} {
		d := &fakeDoer{status: 200, body: `{}`}
		got, err := ResolveFolderMode(context.Background(), fakeClient(d), "demo", flag)
		if err != nil || got != want {
			t.Fatalf("%s: %q, %v", flag, got, err)
		}
		if len(d.reqs) != 0 {
			t.Fatalf("%s: sent %d requests", flag, len(d.reqs))
		}
	}
}

func TestResolveFolderModeBadFlag(t *testing.T) {
	d := &fakeDoer{status: 200, body: `{}`}
	_, err := ResolveFolderMode(context.Background(), fakeClient(d), "demo", "fluid")
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.Usage || !strings.Contains(e.Fix, "-fm fixed") {
		t.Fatalf("err = %#v", err)
	}
	if len(d.reqs) != 0 {
		t.Fatal("sent a request")
	}
}

func TestResolveFolderModeFromService(t *testing.T) {
	for body, want := range map[string]FolderMode{
		`{"cloudinary":{},"settings":{"folder_mode":"dynamic","other":1}}`: FolderDynamic,
		`{"settings":{"folder_mode":"fixed"}}`:                             FolderFixed,
	} {
		d := &fakeDoer{status: 200, body: body}
		got, err := ResolveFolderMode(context.Background(), fakeClient(d), "demo", "")
		if err != nil || got != want {
			t.Fatalf("%s: %q, %v", body, got, err)
		}
		if len(d.reqs) != 1 {
			t.Fatalf("%d requests", len(d.reqs))
		}
		r := d.reqs[0]
		if r.Method != http.MethodGet || r.URL.Path != "/v1_1/demo/config" || r.URL.Query().Get("settings") != "true" {
			t.Fatalf("request %s %s", r.Method, r.URL)
		}
		if _, _, ok := r.BasicAuth(); !ok {
			t.Fatal("no basic auth")
		}
	}
}

func TestResolveFolderModeMissing(t *testing.T) {
	for _, body := range []string{`{}`, `{"settings":{}}`, `{"settings":{"folder_mode":"other"}}`} {
		d := &fakeDoer{status: 200, body: body}
		_, err := ResolveFolderMode(context.Background(), fakeClient(d), "demo", "")
		var e *clierr.Error
		if !errors.As(err, &e) || e.Code != clierr.API || !strings.Contains(e.Fix, "-fm") {
			t.Fatalf("%s: err = %#v", body, err)
		}
	}
}

func TestResolveFolderModeUnauthorized(t *testing.T) {
	d := &fakeDoer{status: 401, body: `{"error":{"message":"Invalid api_key"}}`}
	_, err := ResolveFolderMode(context.Background(), fakeClient(d), "demo", "")
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.AuthInvalid {
		t.Fatalf("err = %#v", err)
	}
}
