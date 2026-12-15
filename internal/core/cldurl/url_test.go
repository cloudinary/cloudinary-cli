package cldurl

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

func TestBuildSimple(t *testing.T) {
	yes := true
	cfg := Config{CloudName: "demo", APISecret: "secret"}
	cases := []struct {
		name   string
		source string
		s      Simple
		want   string
	}{
		{"plain", "sample", Simple{}, "http://res.cloudinary.com/demo/image/upload/sample"},
		{"secure folder", "folder/sample", Simple{Secure: &yes},
			"https://res.cloudinary.com/demo/image/upload/v1/folder/sample"},
		{"video with format and version", "dog", Simple{ResourceType: "video", Format: "mp4", Version: "1234"},
			"http://res.cloudinary.com/demo/video/upload/v1234/dog.mp4"},
		{"raw transformation", "sample", Simple{RawTransformation: "w_100,c_fill", Type: "private"},
			"http://res.cloudinary.com/demo/image/private/w_100,c_fill/sample"},
		// Value from cloudinary_url("sample", sign_url=True) in the SDK, same config.
		{"signed", "sample", Simple{Sign: true}, "http://res.cloudinary.com/demo/image/upload/s--lso368lG--/sample"},
	}
	for _, c := range cases {
		got, err := BuildSimple(cfg, c.source, c.s)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}

func TestBuildErrorsAreUsage(t *testing.T) {
	cfg := Config{CloudName: "demo", APISecret: "secret"}
	cases := []struct {
		name string
		cfg  Config
		opts Options
	}{
		{"url_suffix with a dot", cfg, Options{"url_suffix": "a.b"}},
		{"url_suffix on video", cfg, Options{"url_suffix": "seo", "resource_type": "video"}},
		{"root path on private", cfg, Options{"use_root_path": true, "type": "private"}},
		{"sign without secret", Config{CloudName: "demo"}, Options{"sign_url": true}},
		{"unknown algorithm", cfg, Options{"sign_url": true, "signature_algorithm": "md5"}},
		{"no cloud name", Config{}, Options{}},
		{"bad radius", cfg, Options{"radius": []any{}}},
		{"bad size", cfg, Options{"size": "100"}},
		{"keyframe zero", cfg, Options{"keyframe_interval": 0}},
		{"layer without public id", cfg, Options{"overlay": map[string]any{"resource_type": "image"}}},
		{"token without expiry", cfg, Options{"sign_url": true, "auth_token": map[string]any{"key": "00", "acl": "/*"}}},
	}
	for _, c := range cases {
		_, err := Build(c.cfg, "sample", c.opts)
		var ce *clierr.Error
		if !errors.As(err, &ce) {
			t.Errorf("%s: error %v is not a *clierr.Error", c.name, err)
			continue
		}
		if ce.Code != clierr.Usage || ce.Fix == "" || ce.Message == "" {
			t.Errorf("%s: got code %s message %q fix %q, want USAGE with a message and fix", c.name, ce.Code, ce.Message, ce.Fix)
		}
	}
}

func TestBuildLeavesOptionsUnchanged(t *testing.T) {
	opts := Options{"width": 100, "sign_url": true, "auth_token": map[string]any{
		"key": "00112233445566778899aabbccddeeff", "expiration": 1700000000, "set_url_signature": true}}
	if _, err := Build(Config{CloudName: "demo", APISecret: "secret"}, "sample", opts); err != nil {
		t.Fatal(err)
	}
	tok := opts["auth_token"].(map[string]any)
	if len(opts) != 3 || len(tok) != 3 || tok["set_url_signature"] != true {
		t.Errorf("Build changed its options: %v", opts)
	}
}

func TestPyFloatRepr(t *testing.T) {
	cases := map[float64]string{
		1: "1.0", 2.5: "2.5", 0.1: "0.1", 1e16: "1e+16", 1234567890123456: "1234567890123456.0",
		0.0001: "0.0001", 0.00001: "1e-05", 1.5e-7: "1.5e-07", 1e20: "1e+20", -3: "-3.0",
	}
	for f, want := range cases {
		if got := pyFloatRepr(f); got != want {
			t.Errorf("pyFloatRepr(%v) = %s, want %s", f, got, want)
		}
	}
}

func TestPyStr(t *testing.T) {
	cases := []struct {
		v    any
		want string
	}{
		{nil, "None"}, {true, "True"}, {false, "False"}, {json.Number("2.0"), "2.0"}, {3, "3"},
		{0.5, "0.5"}, {[]any{"a", json.Number("1")}, "['a', 1]"}, {[]any{"it's"}, `["it's"]`},
		{map[string]any{"k": "v"}, "{'k': 'v'}"},
	}
	for _, c := range cases {
		if got := pyStr(c.v); got != c.want {
			t.Errorf("pyStr(%#v) = %s, want %s", c.v, got, c.want)
		}
	}
}

func TestNormalizeExpression(t *testing.T) {
	cases := map[string]string{
		"width > 100":                "w_gt_100",
		"$foo_bar > 2":               "$foo_bar_gt_2",
		"!quoted text!":              "!quoted text!",
		"initial_width >= 300":       "iw_gte_300",
		"context:productType = shoe": "ctx:productType_eq_shoe",
		"heightx":                    "hx",
		"$width":                     "$width",
		"a>b":                        "a>b",
	}
	for in, want := range cases {
		if got := normalizeExpression(in); got != want {
			t.Errorf("normalizeExpression(%q) = %v, want %s", in, got, want)
		}
	}
}

func TestPyUnquote(t *testing.T) {
	cases := map[string]string{
		"a%20b": "a b", "%E2%82%AC": "€", "100%": "100%", "%zz": "%zz", "%2": "%2", "plain": "plain",
	}
	for in, want := range cases {
		if got := pyUnquote(in); got != want {
			t.Errorf("pyUnquote(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestURLPath(t *testing.T) {
	cases := map[string]string{
		"https://res.cloudinary.com/demo/image/upload/a": "/demo/image/upload/a",
		"http://host":         "",
		"http://host/a;b/c;d": "/a;b/c",
		"http://host/p?q=1#f": "/p",
	}
	for in, want := range cases {
		if got := urlPath(in); got != want {
			t.Errorf("urlPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDistributionPrefix(t *testing.T) {
	yes, no := true, false
	cname := "img.example.com"
	cases := []struct {
		cfg  Config
		want string
	}{
		// build_distribution_domain({}) in the SDK with the same configuration.
		{Config{CloudName: "demo"}, "http://res.cloudinary.com/demo"},
		{Config{CloudName: "demo", Secure: &yes}, "https://res.cloudinary.com/demo"},
		{Config{CloudName: "demo", Secure: &no, PrivateCDN: &yes}, "http://demo-res.cloudinary.com"},
		{Config{CloudName: "demo", Secure: &yes, PrivateCDN: &yes}, "https://demo-res.cloudinary.com"},
		{Config{CloudName: "demo", CName: &cname}, "http://img.example.com/demo"},
	}
	for _, c := range cases {
		got, err := DistributionPrefix(c.cfg)
		if err != nil || got != c.want {
			t.Errorf("%+v: got %q, %v; want %q", c.cfg, got, err, c.want)
		}
	}
	var e *clierr.Error
	if _, err := DistributionPrefix(Config{}); !errors.As(err, &e) || e.Code != clierr.Usage {
		t.Errorf("no cloud name: %v", err)
	}
}
