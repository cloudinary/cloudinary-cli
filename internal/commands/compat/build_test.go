package compat

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

func mustParse(t *testing.T, f Family, argv ...string) Invocation {
	t.Helper()
	inv, _, err := ParseArgv(f, argv)
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

func TestUnknownMethodSuggests(t *testing.T) {
	t.Parallel()
	_, err := Build(mustParse(t, Admin, "resorces"), buildOpts(""))
	e := usageError(t, err, "resources")
	if !strings.Contains(e.Fix, "cld admin -ls") {
		t.Errorf("fix %q", e.Fix)
	}
	_, err = Build(mustParse(t, Admin, "only", "a"), buildOpts(""))
	wantUsage(t, err, "-ls")
}

func TestUnmappedMethod(t *testing.T) {
	t.Parallel()
	_, err := Build(mustParse(t, Uploader, "download_multi", "tag=t1"), buildOpts(""))
	e := usageError(t, err, "")
	if e.Message != "The old method uploader download_multi is not supported yet." {
		t.Errorf("message %q", e.Message)
	}
}

func TestPlanFields(t *testing.T) {
	t.Parallel()
	p, err := Build(mustParse(t, Admin, "resources", "resource_type=video"), buildOpts(""))
	if err != nil {
		t.Fatal(err)
	}
	r := p.Requests[0]
	if p.Operation != "listVideos" || p.NewCommand != "cld api assets list-videos" || p.CursorField != "next_cursor" ||
		r.Write || !r.Idempotent || r.Auth != transport.AuthBasic {
		t.Errorf("plan %+v request %+v", p, r)
	}
	p, err = Build(mustParse(t, Admin, "delete_resources_by_tag", "t"), buildOpts(""))
	if err != nil || !p.Destructive || !p.Requests[0].Write {
		t.Errorf("destructive %+v %v", p, err)
	}
	p, err = Build(mustParse(t, Uploader, "destroy", "s", "timeout=2.5"), buildOpts(""))
	if err != nil || p.Requests[0].Timeout != 2500*time.Millisecond || p.Requests[0].Auth != transport.AuthSigned || p.CursorField != "" {
		t.Errorf("timeout %+v %v", p, err)
	}
	_, err = Build(mustParse(t, Admin, "ping", "-o", "timeout", "5"), buildOpts(""))
	wantUsage(t, err, "timeout")
	p, err = Build(mustParse(t, Admin, "resource", "s"), buildOpts("D1"))
	if err != nil || p.CursorField != "derived_next_cursor" {
		t.Fatal(err)
	}
	if q := p.Requests[0].Query; len(q) != 2 || q[0].Key != "max_results" || q[1].Value != "D1" {
		t.Errorf("next page query %+v", q)
	}
}

func TestReservedOptions(t *testing.T) {
	t.Parallel()
	for _, argv := range [][]string{
		{"resources", "api_key=x"}, {"ping", "upload_prefix=https://x"}, {"resources", "module=x"},
	} {
		_, err := Build(mustParse(t, Admin, argv...), buildOpts(""))
		wantUsage(t, err, strings.Split(argv[1], "=")[0])
	}
	_, err := Build(mustParse(t, Uploader, "destroy", "s", "signature_version=1"), buildOpts(""))
	wantUsage(t, err, "signature_version")
	_, err = Build(mustParse(t, Uploader, "add_tag", "t", "command=x"), buildOpts(""))
	wantUsage(t, err, "command")
}

func TestValuesTheSDKCouldNotSend(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		f    Family
		argv []string
	}{
		{Uploader, []string{"rename", "a", "b", `context={"a":"b"}`}},
		{Uploader, []string{"text", "t", "opacity=0.5"}},
		{Admin, []string{"resources", `prefix={"a":1}`}},
		{Admin, []string{"resource", "[1]"}},
		{Admin, []string{"visual_search", "image_file=a.jpg"}},
		{Uploader, []string{"destroy", "s", "resource_type=ima ge"}},
		{Uploader, []string{"upload_large", "sample.jpg", "chunk_size=0"}},
	} {
		_, err := Build(mustParse(t, c.f, c.argv...), buildOpts(""))
		wantUsage(t, err, "")
	}
}

// The tags endpoint leaves notification_url and batch_id out of the signature (non_signable).
func TestTagsNotSigned(t *testing.T) {
	t.Parallel()
	p, err := Build(mustParse(t, Uploader, "add_tag", "t", "a", "notification_url=https://n.example"), buildOpts(""))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(p.Requests[0].NotSigned, ","); got != "notification_url,batch_id" {
		t.Errorf("NotSigned %q", got)
	}
	p, _ = Build(mustParse(t, Uploader, "destroy", "s"), buildOpts(""))
	if len(p.Requests[0].NotSigned) != 0 {
		t.Error("destroy signs everything")
	}
}

func TestUploadLargePlan(t *testing.T) {
	t.Parallel()
	p, err := Build(mustParse(t, Uploader, "upload_large", "sample.jpg", "chunk_size=12", "filename=other.jpg"), buildOpts(""))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	r := p.Requests[0]
	if !p.Large || p.ChunkSize != 12 || r.File == nil || r.File.Name != "other.jpg" || r.File.Size != fixtureSize ||
		r.Path != "/v1_1/demo/raw/upload" {
		t.Errorf("plan %+v request %+v", p, r)
	}
	p, err = Build(mustParse(t, Uploader, "upload_large", "https://example.com/a.jpg"), buildOpts(""))
	if err != nil || p.Large || p.Requests[0].Path != "/v1_1/demo/auto/upload" {
		t.Errorf("remote upload_large %+v %v", p, err)
	}
}

// A plan that is never sent opens no file; one that is sent can be closed.
func TestPlanOpensFilesLazily(t *testing.T) {
	t.Parallel()
	opened := 0
	o := buildOpts("")
	o.ReadFile = func(path string) (string, int64, func() (io.ReadCloser, error), error) {
		name, size, open, err := testReadFile(path)
		return name, size, func() (io.ReadCloser, error) { opened++; return open() }, err
	}
	p, err := Build(mustParse(t, Uploader, "upload", "sample.jpg"), o)
	if err != nil {
		t.Fatal(err)
	}
	if opened != 0 {
		t.Error("Build opened the file")
	}
	d := &captureDoer{response: `{}`}
	if _, err := fixtureClient(d).Do(context.Background(), p.Requests[0]); err != nil {
		t.Fatal(err)
	}
	if opened != 1 || p.Close() != nil {
		t.Errorf("opened %d", opened)
	}
}

func TestMethodsAndShortcuts(t *testing.T) {
	t.Parallel()
	if n := len(Methods(Admin)); n != 81 {
		t.Errorf("%d admin methods", n)
	}
	if n := len(Methods(Uploader)); n != 22 {
		t.Errorf("%d uploader methods", n)
	}
	for name, want := range map[string]Family{"resources": Admin, "upload": Uploader, "rename": Uploader, "ping": Admin} {
		if f, ok := RootShortcut(name); !ok || f != want {
			t.Errorf("RootShortcut(%s) = %s %v", name, f, ok)
		}
	}
	if _, ok := RootShortcut("config"); ok {
		t.Error("config is a root command")
	}
}
