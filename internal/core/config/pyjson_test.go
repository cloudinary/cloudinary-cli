package config

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// oldCLICase is one case of testdata/oldcli_cases.json, produced by
// scripts/config-cases/gen_cases.py running the old CLI's own writer.
type oldCLICase struct {
	Name   string  `json:"name"`
	Input  *string `json:"input"` // base64; null means no file
	Output string  `json:"output"`
	Result any     `json:"result"`
	Op     struct {
		Op         string `json:"op"`
		Name       string `json:"name"`
		Address    string `json:"address"`
		SetDefault bool   `json:"setDefault"`
		Env        bool   `json:"env"`
	} `json:"op"`
}

func (c oldCLICase) input(t *testing.T) []byte {
	t.Helper()
	if c.Input == nil {
		return nil
	}
	b, err := base64.StdEncoding.DecodeString(*c.Input)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (c oldCLICase) output(t *testing.T) []byte {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(c.Output)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// apply does the case's operation on d with this package's edits, as Update's fn would, and
// checks the result the old CLI returned.
func (c oldCLICase) apply(t *testing.T, d *Doc) (changed bool) {
	t.Helper()
	o := c.Op
	switch o.Op {
	case "rewrite":
		return true
	case "set":
		d.Set(o.Name, o.Address)
		return true
	case "remove":
		return d.Remove(o.Name)
	case "setDefault":
		d.SetDefault(o.Name)
		return true
	case "clearDefault":
		return d.ClearDefault()
	case "save":
		got := d.SaveConfig(o.Name, o.Address, o.SetDefault, o.Env)
		want := map[string]DefaultResult{"made": DefaultMade, "already": DefaultAlready, "no": DefaultNo}[c.Result.(string)]
		if got != want {
			t.Errorf("%s: SaveConfig = %v, the old CLI said %v", c.Name, got, c.Result)
		}
		return true
	case "removeConfig":
		got := d.RemoveConfig(o.Name, o.Env)
		if got != c.Result.(bool) {
			t.Errorf("%s: RemoveConfig = %v, the old CLI said %v", c.Name, got, c.Result)
		}
		return got
	}
	t.Fatalf("%s: unknown operation %q", c.Name, o.Op)
	return false
}

func loadOldCLICases(t *testing.T) []oldCLICase {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "oldcli_cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Cases []oldCLICase `json:"cases"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Cases) < 15 {
		t.Fatalf("loaded %d old CLI cases, want at least 15", len(f.Cases))
	}
	return f.Cases
}

// TestOldCLICases replays every case on a parsed Doc and requires the old CLI's exact bytes.
func TestOldCLICases(t *testing.T) {
	t.Parallel()
	for _, c := range loadOldCLICases(t) {
		in := c.input(t)
		d, err := parseDoc("config.json", in)
		if err != nil {
			t.Errorf("%s: parse: %v", c.Name, err)
			continue
		}
		want := c.output(t)
		got := in
		if c.apply(t, d) {
			got = d.Bytes()
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s:\ngot:\n%s\nthe old CLI wrote:\n%s", c.Name, got, want)
		}
	}
}

func TestParseDocMembers(t *testing.T) {
	t.Parallel()
	in := `{"b": "x\u00e9", "a": 1.50, "c": {"k": [1]}, "b": "y", "__default__": "b", "lone": "\ud800"}`
	d, err := parseDoc("p", []byte(in))
	if err != nil {
		t.Fatal(err)
	}
	ms := d.Members()
	if len(ms) != 5 {
		t.Fatalf("members = %+v", ms)
	}
	want := []struct {
		key, raw, str string
		isString      bool
	}{
		{"b", `"y"`, "y", true},
		{"a", `1.50`, "", false},
		{"c", `{"k": [1]}`, "", false},
		{"__default__", `"b"`, "b", true},
		{"lone", `"\ud800"`, "\ufffd", true},
	}
	for i, w := range want {
		m := ms[i]
		if m.Key != w.key || string(m.Raw) != w.raw || m.IsString != w.isString || m.Str != w.str {
			t.Errorf("member %d = %+v, want %+v", i, m, w)
		}
	}
	// The lone surrogate survives as a code point, as in Python.
	if !strings.Contains(string(d.Bytes()), `"lone": "\ud800"`) {
		t.Errorf("bytes = %s", d.Bytes())
	}
}

func TestParseDocEmpty(t *testing.T) {
	t.Parallel()
	d, err := parseDoc("p", nil)
	if err != nil || len(d.Members()) != 0 || string(d.Bytes()) != "{}" {
		t.Errorf("empty: %v %v %q", d, err, d.Bytes())
	}
}

func TestParseDocRejects(t *testing.T) {
	t.Parallel()
	for _, in := range []string{
		" ", "\n", `[]`, `"s"`, `null`, `1`, `{`, `{"a"}`, `{"a":}`, `{"a":1,}`, `{"a":1} x`, `{"a":1}{}`,
		`{a:1}`, `{'a':1}`, `{"a":01}`, `{"a":1.}`, `{"a":.5}`, `{"a":1e}`, `{"a":+1}`, `{"a":-}`,
		`{"a":"` + "\x01" + `"}`, `{"a":"tab` + "\t" + `"}`, `{"a":"\x"}`, `{"a":"\u12"}`, `{"a":"\u12G4"}`,
		`{"a":tru}`, `{"a":nan}`, `{"a":-NaN}`, `{"a":[1,]}`, `{"a":[1 2]}`, "\ufeff{}", "{\"a\":\"\xff\"}",
		`{"a":"unterminated}`, strings.Repeat("[", 600),
		`{"a":` + strings.Repeat("[", 600) + strings.Repeat("]", 600) + `}`,
	} {
		_, err := parseDoc("/x/config.json", []byte(in))
		e := assertCode(t, err, clierr.IO)
		if !strings.Contains(e.Message, "/x/config.json") || !strings.Contains(e.Fix, "cld did not change it") {
			t.Errorf("%q: %q / %q", in, e.Message, e.Fix)
		}
	}
}

func TestPyString(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"":                         `""`,
		"&<>/'":                    `"&<>/'"`,
		"\"\\\n\r\t\b\f":           `"\"\\\n\r\t\b\f"`,
		"\x00\x1f\x7f\u0080\u00e9": `"\u0000\u001f\u007f\u0080\u00e9"`,
		"\u20ac\uffff":             `"\u20ac\uffff"`,
		"\U0001F600\U00010000":     `"\ud83d\ude00\ud800\udc00"`,
		"\U0010FFFF":               `"\udbff\udfff"`,
	}
	for in, want := range cases {
		if got := string(appendPyString(nil, []rune(in))); got != want {
			t.Errorf("pyString(%q) = %s, want %s", in, got, want)
		}
	}
}

// The values come from Python 3's repr(float(x)).
func TestPyFloatRepr(t *testing.T) {
	t.Parallel()
	cases := []struct {
		f    float64
		want string
	}{
		{0, "0.0"}, {math.Copysign(0, -1), "-0.0"}, {1, "1.0"}, {-1.5, "-1.5"}, {0.1, "0.1"},
		{1e16, "1e+16"}, {1e15, "1000000000000000.0"}, {9999999999999998, "9999999999999998.0"},
		{1.5e16, "1.5e+16"}, {0.0001, "0.0001"}, {0.00001, "1e-05"}, {1.25e-5, "1.25e-05"},
		{1e100, "1e+100"}, {5e-324, "5e-324"}, {1.7976931348623157e308, "1.7976931348623157e+308"},
		{123.456, "123.456"}, {math.Inf(1), "Infinity"}, {math.Inf(-1), "-Infinity"}, {math.NaN(), "NaN"},
	}
	for _, c := range cases {
		if got := pyFloatRepr(c.f); got != c.want {
			t.Errorf("pyFloatRepr(%v) = %s, want %s", c.f, got, c.want)
		}
	}
}

func FuzzParseDoc(f *testing.F) {
	f.Add([]byte(`{"a": "b", "__default__": "a"}`))
	f.Add([]byte(`{"x": [1, 2.5e3, {"y": null}], "z": "\ud83d\ude00"}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		d, err := parseDoc("p", data)
		if err != nil {
			return
		}
		// What the writer produces must parse back to the same bytes.
		out := d.Bytes()
		d2, err := parseDoc("p", out)
		if err != nil {
			t.Fatalf("re-parse of %q: %v", out, err)
		}
		if again := d2.Bytes(); !bytes.Equal(again, out) {
			t.Fatalf("not stable:\n%s\n%s", out, again)
		}
	})
}
