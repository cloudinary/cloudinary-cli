package compat

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// pairsText renders pairs as key=value lines (lists as [a b]), with secret marks, for comparison.
func pairsText(ps []transport.Pair) string {
	var b strings.Builder
	for _, p := range ps {
		fmt.Fprintf(&b, "%s=%v", p.Key, p.Value)
		if p.Secret {
			b.WriteString(" (secret)")
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// fixedDefaults are upload_dir's defaults in fixed folder mode, plus its own options.
var fixedDefaults = []transport.Pair{
	{Key: "resource_type", Value: "auto"},
	{Key: "use_filename", Value: true},
	{Key: "unique_filename", Value: false},
	{Key: "invalidate", Value: true},
	{Key: "raw_transformation", Value: nil},
	{Key: "upload_preset", Value: nil},
}

func TestOldOptionsMergeAndTyping(t *testing.T) {
	t.Parallel()
	params, rt, err := OldUploadOptions(fixedDefaults,
		[][2]string{{"tags", "a,b"}, {"unique_filename", "true"}, {"public_id_prefix", "0"}},
		[][2]string{{"context", `{"alt":"a=b","caption":"x|y"}`}, {"overwrite", "false"}, {"tags", "c"}, {"use_filename", "False"}})
	if err != nil {
		t.Fatal(err)
	}
	if rt != "auto" {
		t.Errorf("resource type %q", rt)
	}
	// unique_filename from -o is the string "true", sent as given; use_filename -O False keeps its
	// default's place and becomes "0"; tags from -o and -O are grouped, then joined.
	// The body follows build_upload_params' own order, not the options' order.
	want := "public_id_prefix=0\nuse_filename=0\nunique_filename=true\ninvalidate=1\noverwrite=0\n" +
		"tags=a,b,c\ncontext=alt=a\\=b|caption=x\\|y\n"
	if got := pairsText(params); got != want {
		t.Errorf("params:\n%s\nwant:\n%s", got, want)
	}
}

func TestOldOptionsRepeatedKeyAndJSON(t *testing.T) {
	t.Parallel()
	params, _, err := OldUploadOptions(nil,
		[][2]string{{"tags", "a"}, {"tags", "b"}},
		[][2]string{{"eager", `[{"width":100},{"width":200,"crop":"scale"}]`}, {"quality_override", "80"}, {"face_coordinates", `[[1,2,3,4]]`}})
	if err != nil {
		t.Fatal(err)
	}
	want := "quality_override=80\neager=w_100|c_scale,w_200\ntags=a,b\nface_coordinates=1,2,3,4\n"
	if got := pairsText(params); got != want {
		t.Errorf("params:\n%s\nwant:\n%s", got, want)
	}
}

func TestOldOptionsResourceTypeAndDropped(t *testing.T) {
	t.Parallel()
	params, rt, err := OldUploadOptions([]transport.Pair{{Key: "resource_type", Value: "auto"}},
		[][2]string{{"resource_type", "raw"}, {"unknown_key", "x"}, {"cloud_name", "other"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if rt != "raw" || len(params) != 0 {
		t.Errorf("rt %q params %v", rt, params)
	}
	_, rt, err = OldUploadOptions(nil, nil, nil)
	if err != nil || rt != "auto" {
		t.Errorf("no options: %q %v", rt, err)
	}
	for _, bad := range [][][2]string{{{"resource_type", "a/b"}}, {{"api_secret", "x"}}} {
		if _, _, err := OldUploadOptions(nil, nil, bad); !isUsage(err) {
			t.Errorf("%v: err = %v", bad, err)
		}
	}
}

func TestOldOptionsDefaultsTypes(t *testing.T) {
	t.Parallel()
	params, err := OldOptions([]transport.Pair{
		{Key: "folder", Value: "a/b"}, {Key: "tags", Value: []string{"x", "y"}}, {Key: "quality_override", Value: 7},
		{Key: "public_id", Value: json.Number("12")}, {Key: "display_name", Value: ""},
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := "public_id=12\nfolder=a/b\nquality_override=7\ntags=x,y\n"
	if got := pairsText(params); got != want {
		t.Errorf("params:\n%s\nwant:\n%s", got, want)
	}
	if _, err := OldOptions([]transport.Pair{{Key: "x", Value: struct{}{}}}, nil, nil); err == nil {
		t.Error("an unsupported default value was accepted")
	}
}

func TestOldOptionsSecrets(t *testing.T) {
	t.Parallel()
	// No upload parameter the old SDK sent has a secret-looking name, so the marking is a
	// safeguard: a secret-looking option is not an upload parameter and is not sent at all, and
	// the connection options are refused.
	params, err := OldOptions(nil, [][2]string{{"notification_url", "https://example.com/hook"}, {"auth_token", "tok"}, {"x_password", "pw"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := pairsText(params); got != "notification_url=https://example.com/hook\n" {
		t.Errorf("params:\n%s", got)
	}
	for _, k := range []string{"api_key", "api_secret", "oauth_token"} {
		if _, err := OldOptions(nil, [][2]string{{k, "v"}}, nil); !isUsage(err) {
			t.Errorf("%s: err = %v", k, err)
		}
	}
}

// TestOldOptionsMatchUploaderUpload checks that upload_dir -o / -O send exactly what
// cld uploader upload FILE key=value sends, timestamp aside.
func TestOldOptionsMatchUploaderUpload(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args        []string
		raw, parsed [][2]string
	}{
		{[]string{"tags=a,b"}, [][2]string{{"tags", "a,b"}}, nil},
		{[]string{"overwrite=true", "context=alt=x"}, nil, [][2]string{{"overwrite", "true"}, {"context", "alt=x"}}},
		{[]string{`context={"alt":"x","n":3}`}, nil, [][2]string{{"context", `{"alt":"x","n":3}`}}},
		{[]string{"transformation=w_100", "quality_override=0"}, [][2]string{{"transformation", "w_100"}}, [][2]string{{"quality_override", "0"}}},
		{[]string{"use_filename=1"}, nil, [][2]string{{"use_filename", "1"}}},
	} {
		plan, err := Build(mustParse(t, Uploader, append([]string{"upload", fixtureFile}, tc.args...)...), buildOpts(""))
		if err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		var old []transport.Pair
		for _, p := range plan.Requests[0].Body {
			if p.Key != "timestamp" {
				old = append(old, p)
			}
		}
		_ = plan.Close()
		got, rt, err := OldUploadOptions(nil, tc.raw, tc.parsed)
		if err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		if pairsText(got) != pairsText(old) {
			t.Errorf("%v:\nOldOptions:\n%s\nuploader upload:\n%s", tc.args, pairsText(got), pairsText(old))
		}
		if want := "/v1_1/" + fixtureCloud + "/" + rt + "/upload"; plan.Requests[0].Path != want {
			t.Errorf("%v: path %s, want %s", tc.args, plan.Requests[0].Path, want)
		}
	}
}

func isUsage(err error) bool {
	e, ok := err.(*clierr.Error)
	return ok && e.Code == clierr.Usage
}
