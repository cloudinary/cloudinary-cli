package urlcmd

import (
	"errors"
	"net/http"
	"regexp"
	"slices"
	"testing"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// Dummy credentials. The expected URLs were computed with the Python SDK (cloudinary 1.47.0,
// cloudinary_url with the arguments the old CLI's url command passes) and
// CLOUDINARY_URL=cloudinary://key:secret@demo.
const sdkURL = "cloudinary://key:secret@demo"

// noNetwork fails the test on any request.
type noNetwork struct{ t *testing.T }

func (n noNetwork) Do(*http.Request) (*http.Response, error) {
	n.t.Error("url made a request")
	return nil, errors.New("no network")
}

func setup(t *testing.T, cloudinaryURL string) *runctx.Context {
	env := map[string]string{}
	if cloudinaryURL != "" {
		env["CLOUDINARY_URL"] = cloudinaryURL
	}
	rc, _, _ := runctx.NewTest("", env)
	rc.HTTP = noNetwork{t}
	return rc
}

func parsed(t *testing.T, flags ...string) *Options {
	t.Helper()
	o := &Options{}
	fs := pflag.NewFlagSet("url", pflag.ContinueOnError)
	BindFlags(fs, o)
	if err := fs.Parse(flags); err != nil {
		t.Fatal(err)
	}
	return o
}

func TestURLMatchesSDK(t *testing.T) {
	cases := []struct {
		name  string
		env   string
		args  []string
		flags []string
		want  string
	}{
		{"plain", sdkURL, []string{"sample"}, nil, "https://res.cloudinary.com/demo/image/upload/sample"},
		{"transformation", sdkURL, []string{"sample", "c_fill,w_32,h_32"}, nil,
			"https://res.cloudinary.com/demo/image/upload/c_fill,w_32,h_32/sample"},
		{"signed", sdkURL, []string{"sample", "c_fill,w_32,h_32"}, []string{"-s"},
			"https://res.cloudinary.com/demo/image/upload/s--3J5eFU5Q--/c_fill,w_32,h_32/sample"},
		{"authenticated signs", sdkURL, []string{"folder/sample"}, []string{"-t", "authenticated"},
			"https://res.cloudinary.com/demo/image/authenticated/s--p1hBNzTK--/v1/folder/sample"},
		{"list adds .json", sdkURL, []string{"mylist"}, []string{"--type", "list"},
			"https://res.cloudinary.com/demo/image/list/mylist.json"},
		{"video", sdkURL, []string{"dog", "w_100"}, []string{"--resource_type", "video"},
			"https://res.cloudinary.com/demo/video/upload/w_100/dog"},
		{"video, new spelling", sdkURL, []string{"dog", "w_100"}, []string{"--resource-type", "video"},
			"https://res.cloudinary.com/demo/video/upload/w_100/dog"},
		{"non-ASCII signed", sdkURL, []string{"dir/ünï café"}, []string{"--sign"},
			"https://res.cloudinary.com/demo/image/upload/s--J4NKJNar--/v1/dir/%C3%BCn%C3%AF%20caf%C3%A9"},
		{"format and version", sdkURL, []string{"sample"}, []string{"--format", "webp", "--asset-version", "v123"},
			"https://res.cloudinary.com/demo/image/upload/v123/sample.webp"},
		{"private CDN with distribution", sdkURL + "?private_cdn=true&secure_distribution=cdn.example.com",
			[]string{"sample"}, nil, "https://cdn.example.com/image/upload/sample"},
		{"private CDN", sdkURL + "?private_cdn=true", []string{"sample"}, nil,
			"https://demo-res.cloudinary.com/image/upload/sample"},
		{"CDN subdomain", sdkURL + "?cdn_subdomain=true", []string{"sample"}, nil,
			"https://res-1.cloudinary.com/demo/image/upload/sample"},
		{"insecure with cname", sdkURL + "?secure=false&cname=img.example.com", []string{"sample"}, nil,
			"http://img.example.com/demo/image/upload/sample"},
		{"sha256", "cloudinary://key:secret@demo?signature_algorithm=sha256", []string{"sample", "w_10"}, []string{"-s"},
			"https://res.cloudinary.com/demo/image/upload/s--CapkmRxF--/w_10/sample"},
	}
	for _, c := range cases {
		rc := setup(t, c.env)
		res, err := parsed(t, c.flags...).Run(rc, c.args)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got, _ := res.Object.Get("url"); got != c.want {
			t.Errorf("%s:\n got %v\nwant %s", c.name, got, c.want)
		}
		if pid, _ := res.Object.Get("public_id"); pid != c.args[0] {
			t.Errorf("%s: public_id %v", c.name, pid)
		}
	}
}

func TestOutputModes(t *testing.T) {
	rc := setup(t, sdkURL)
	res, err := parsed(t).Run(rc, []string{"sample", "w_10"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != output.KindObject || res.Object.IDField != "url" || !slices.Equal(res.Object.Names(), Fields()) {
		t.Fatalf("result %+v", res)
	}
	const u = "https://res.cloudinary.com/demo/image/upload/w_10/sample"
	ids, err := output.IDs(res)
	if err != nil || string(ids) != u+"\n" {
		t.Errorf("-q: %q %v", ids, err)
	}
	js, _ := output.JSON(res)
	if string(js) != `{"public_id":"sample","url":"`+u+`"}`+"\n" {
		t.Errorf("--json: %s", js)
	}
	table, _, _ := output.Table(res)
	if string(table) != "public_id: sample\nurl: "+u+"\n" {
		t.Errorf("table: %q", table)
	}
	if res.Outcome == "" || len(res.Warnings) != 0 {
		t.Errorf("outcome %q warnings %q", res.Outcome, res.Warnings)
	}
}

func TestOpen(t *testing.T) {
	// Non-interactive: nothing launched, a warning.
	rc := setup(t, sdkURL)
	o := parsed(t, "-o")
	launched := 0
	rc.OpenURL = func(string) error { launched++; return nil }
	res, err := o.Run(rc, []string{"sample"})
	if err != nil || launched != 0 || !slices.Equal(res.Warnings, []string{NonInteractiveOpenWarning}) {
		t.Errorf("non-interactive: %v launched=%d warnings=%q", err, launched, res.Warnings)
	}
	// Interactive: launched with the URL; a failure is a warning.
	rc = setup(t, sdkURL)
	rc.StdinIsTerminal = true
	var got string
	rc.OpenURL = func(u string) error { got = u; return errors.New("no browser") }
	res, err = o.Run(rc, []string{"sample"})
	if err != nil || got != "https://res.cloudinary.com/demo/image/upload/sample" ||
		!slices.Equal(res.Warnings, []string{"Could not open a browser: no browser"}) {
		t.Errorf("interactive: %v %q %q", err, got, res.Warnings)
	}
	// Interactive with no opener on the run context (every test but main's): nothing opened,
	// no warning.
	rc.OpenURL = nil
	res, err = o.Run(rc, []string{"sample"})
	if err != nil || len(res.Warnings) != 0 {
		t.Errorf("no opener: %v %q", err, res.Warnings)
	}
}

func TestUnclaimed(t *testing.T) {
	rc := setup(t, sdkURL+"?claim_url=https://example.test/claim/abc")
	res, err := parsed(t).Run(rc, []string{"sample"})
	want := "This cloud was created unclaimed, and cld cannot tell whether it has been claimed since. If it has not, media is delivered only to the addresses it was created for (elsewhere a delivery URL answers 401 with x-cld-error: ACL deny) and the cloud is removed; cld init shows the claim link. If it has, add the query option claimed=true to its address (?claimed=true, or &claimed=true after other options) to record that and stop this warning."
	if err != nil || !slices.Equal(res.Warnings, []string{want}) {
		t.Errorf("%v %q", err, res.Warnings)
	}
}

func TestFailures(t *testing.T) {
	cases := []struct {
		env   string
		flags []string
		args  []string
		code  clierr.Code
	}{
		{"", nil, []string{"sample"}, clierr.AuthMissing},
		{sdkURL, nil, nil, clierr.Usage},
		{sdkURL, nil, []string{"a", "b", "c"}, clierr.Usage},
		{sdkURL, nil, []string{""}, clierr.Usage},
		{sdkURL, []string{"--resource_type", "auto"}, []string{"a"}, clierr.Usage},
		{sdkURL, []string{"-t", "nope"}, []string{"a"}, clierr.Usage},
		{sdkURL, []string{"--asset-version", "abc"}, []string{"a"}, clierr.Usage},
		{sdkURL, []string{"--asset-version", "v"}, []string{"a"}, clierr.Usage},
	}
	for _, c := range cases {
		rc := setup(t, c.env)
		rc.Options.NoInput = true
		_, err := parsed(t, c.flags...).Run(rc, c.args)
		var e *clierr.Error
		if !errors.As(err, &e) || e.Code != c.code || e.Fix == "" {
			t.Errorf("%v %v: %v, want %s", c.flags, c.args, err, c.code)
		}
	}
}

func TestOldShortFlags(t *testing.T) {
	m := OldShortFlags()
	if len(m) != 1 || m["-rt"] != "--resource_type" {
		t.Errorf("OldShortFlags = %v", m)
	}
	fs := pflag.NewFlagSet("url", pflag.ContinueOnError)
	BindFlags(fs, &Options{})
	if fs.Lookup("resource_type") == nil || fs.Lookup(m["-rt"][2:]) == nil || fs.ShorthandLookup("t").Name != "type" ||
		fs.ShorthandLookup("o").Name != "open" || fs.ShorthandLookup("s").Name != "sign" {
		t.Error("old flags missing")
	}
	if len(Examples()) == 0 || Short == "" || Long == "" {
		t.Error("help text missing")
	}
}

// TestHelpTransformationsKeepTheRules is the guard: every transformation in the help text, the
// examples and the usage error's fix keeps the rules cld learn teaches, and each example passes
// its transformation through to the URL unchanged.
func TestHelpTransformationsKeepTheRules(t *testing.T) {
	var txs []string
	for _, ex := range Examples() {
		txs = append(txs, urlTransformations(ex)...)
	}
	if !slices.Contains(txs, "c_fill,g_auto,h_200,w_300/f_auto/q_auto") || len(txs) < 3 {
		t.Errorf("examples have transformations %q", txs)
	}
	long := regexp.MustCompile(`such as (\S+?)\.\s`).FindStringSubmatch(Long)
	if long == nil {
		t.Fatalf("Long names no transformation: %q", Long)
	}
	txs = append(txs, long[1])
	_, err := parsed(t).Run(setup(t, sdkURL), nil)
	var e *clierr.Error
	if !errors.As(err, &e) {
		t.Fatalf("no usage error: %v", err)
	}
	fix := urlTransformations(e.Fix)
	if len(fix) != 1 {
		t.Fatalf("the fix %q names %d transformations, want 1", e.Fix, len(fix))
	}
	txs = append(txs, fix...)
	checkTransformations(t, "url help", txs)

	for _, tx := range txs {
		res, err := parsed(t).Run(setup(t, sdkURL), []string{"sample", tx})
		if err != nil {
			t.Fatal(err)
		}
		if u, _ := res.Object.Get(fieldURL); u != "https://res.cloudinary.com/demo/image/upload/"+tx+"/sample" {
			t.Errorf("%s: url = %v, want the transformation unchanged", tx, u)
		}
	}
}
