package output

import (
	"errors"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// rawBody has odd spacing, keys out of order, an unknown nested key, non-ASCII and HTML-like
// text and escapes, and no trailing newline.
const rawBody = `{ "zeta":1,  "resources" : [ {"public_id":"a/1", "bytes": 12, "x_new":{"k":[1, 2]}, "note":"café <&> é"},` +
	`{"bytes":7.50,"public_id":"b"} ], "next_cursor":"c1" }`

func TestRawJSON(t *testing.T) {
	res := RawJSON([]byte("{}"), "items", "id")
	if res.Kind != KindRaw || string(res.Raw) != "{}" || res.ListKey != "items" || res.IDField != "id" || res.Next != nil {
		t.Errorf("RawJSON = %+v", res)
	}
}

func TestRawDocumentIsUnchanged(t *testing.T) {
	cases := []struct{ body, want string }{
		{rawBody, rawBody + "\n"},
		{rawBody + "\n", rawBody + "\n"},
		{"[1, 2]\n\n", "[1, 2]\n\n"},
		{`"text"`, "\"text\"\n"},
		{"", ""},
		{" \n\t", ""},
		{"not json", "not json\n"}, // the default and --json modes never parse the body
	}
	for _, c := range cases {
		res := RawJSON([]byte(c.body), "resources", "public_id")
		got, err := JSON(res)
		if err != nil || string(got) != c.want {
			t.Errorf("JSON(%q) = %q, %v; want %q", c.body, got, err, c.want)
		}
		data, notice, err := Table(res)
		if err != nil || string(data) != c.want || notice != "" {
			t.Errorf("Table(%q) = %q, %q, %v; want %q and no notice", c.body, data, notice, err, c.want)
		}
	}
	// The result's own bytes are never changed.
	body := []byte(`{"a":1}`)
	got, _ := JSON(RawJSON(body[:len(body):len(body)], "", ""))
	got[0] = 'X'
	if string(body) != `{"a":1}` {
		t.Errorf("JSON aliased the body: %q", body)
	}
}

func TestRawItems(t *testing.T) {
	cases := []struct {
		name, body, listKey string
		want                []string
		fromList            bool
	}{
		{"list key", rawBody, "resources", []string{
			`{"public_id":"a/1", "bytes": 12, "x_new":{"k":[1, 2]}, "note":"café <&> é"}`,
			`{"bytes":7.50,"public_id":"b"}`}, true},
		{"list key missing", `{"a":1}`, "resources", []string{`{"a":1}`}, false},
		{"list key null", `{"resources":null}`, "resources", nil, true},
		{"list key not an array", `{"resources":{"a":1}}`, "resources", []string{`{"resources":{"a":1}}`}, false},
		{"empty list", `{"resources":[]}`, "resources", nil, true},
		{"top-level array", ` [{"a":1}, 2, "x"] `, "", []string{`{"a":1}`, `2`, `"x"`}, true},
		{"top-level array with a list key", `[{"a":1}]`, "resources", []string{`[{"a":1}]`}, false},
		{"object, no list key", `{"a":1}`, "", []string{`{"a":1}`}, false},
		{"empty", "", "x", nil, false},
	}
	for _, c := range cases {
		items, fromList, err := rawItems(RawJSON([]byte(c.body), c.listKey, ""))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		var got []string
		for _, it := range items {
			got = append(got, string(it))
		}
		if strings.Join(got, "|") != strings.Join(c.want, "|") || len(got) != len(c.want) || fromList != c.fromList {
			t.Errorf("%s: items %q fromList %v, want %q %v", c.name, got, fromList, c.want, c.fromList)
		}
	}
	if _, _, err := rawItems(RawJSON([]byte(`{"a":`), "", "")); !errors.Is(err, errRawNotJSON) {
		t.Errorf("invalid JSON: err %v, want errRawNotJSON", err)
	}
}

func TestRawNDJSONKeepsTheServerBytes(t *testing.T) {
	got, err := NDJSON(RawJSON([]byte(rawBody), "resources", "public_id"))
	want := `{"public_id":"a/1","bytes":12,"x_new":{"k":[1,2]},"note":"café <&> é"}` + "\n" +
		`{"bytes":7.50,"public_id":"b"}` + "\n"
	if err != nil || string(got) != want {
		t.Errorf("NDJSON = %q, %v\nwant %q", got, err, want)
	}
	got, err = NDJSON(RawJSON([]byte(`{"b": 2, "a": 1}`), "", ""))
	if err != nil || string(got) != `{"b":2,"a":1}`+"\n" {
		t.Errorf("NDJSON of one object = %q, %v", got, err)
	}
	for _, body := range []string{"", `{"r":[]}`} {
		if got, err := NDJSON(RawJSON([]byte(body), "r", "")); err != nil || len(got) != 0 {
			t.Errorf("NDJSON(%q) = %q, %v; want nothing", body, got, err)
		}
	}
	if _, err := NDJSON(RawJSON([]byte("nope"), "", "")); err == nil {
		t.Error("NDJSON of a body that is not JSON: no error")
	}
}

func TestRawIDs(t *testing.T) {
	got, err := IDs(RawJSON([]byte(rawBody), "resources", "public_id"))
	if err != nil || string(got) != "a/1\nb\n" {
		t.Errorf("IDs = %q, %v", got, err)
	}
	got, err = IDsNull(RawJSON([]byte(`[{"id":12},{"id":1.5e3},{"id":"x y"}]`), "", "id"))
	if err != nil || string(got) != "12\x001.5e3\x00x y\x00" {
		t.Errorf("IDsNull = %q, %v", got, err)
	}
	if got, err := IDs(RawJSON([]byte(`{"r":[]}`), "r", "")); err != nil || len(got) != 0 {
		t.Errorf("IDs of no items = %q, %v", got, err)
	}
	if got, err := IDs(RawJSON(nil, "", "")); err != nil || len(got) != 0 {
		t.Errorf("IDs of an empty body = %q, %v", got, err)
	}
	for _, c := range []struct{ name, body, idField string }{
		{"no ID field", `[{"id":"a"}]`, ""},
		{"missing", `[{"id":"a"},{"name":"b"}]`, "id"},
		{"empty", `[{"id":""}]`, "id"},
		{"null", `[{"id":null}]`, "id"},
		{"object", `[{"id":{"a":1}}]`, "id"},
		{"not an object", `["a"]`, "id"},
	} {
		got, err := IDs(RawJSON([]byte(c.body), "", c.idField))
		var e *clierr.Error
		if got != nil || !errors.As(err, &e) || e.Code != clierr.Usage || e.Fix != "Use --json or --jq instead." {
			t.Errorf("%s: IDs = %q, %v; want a USAGE error with the --json or --jq fix", c.name, got, err)
		}
	}
}

func TestRawSelectFields(t *testing.T) {
	cases := []struct {
		name, body, listKey string
		fields              []string
		want                string
	}{
		{"list", rawBody, "resources", []string{"bytes", " public_id", "nope"},
			`[{"bytes":12,"public_id":"a/1"},{"bytes":7.50,"public_id":"b"}]` + "\n"},
		{"nested value kept", rawBody, "resources", []string{"x_new"}, `[{"x_new":{"k":[1,2]}},{}]` + "\n"},
		{"one object", `{"b": 2, "a": {"c" : 1}}`, "", []string{"a", "b"}, `{"a":{"c":1},"b":2}` + "\n"},
		{"top-level array", `[{"a":1},"x"]`, "", []string{"a"}, `[{"a":1},{}]` + "\n"},
		{"empty list", `{"r":[]}`, "r", []string{"a"}, "[]\n"},
	}
	for _, c := range cases {
		res := RawJSON([]byte(c.body), c.listKey, "id")
		res.Outcome = "kept"
		got, err := SelectFields(res, c.fields)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got.Kind != KindRaw || string(got.Raw) != c.want || got.ListKey != "" || got.IDField != "id" || got.Outcome != "kept" {
			t.Errorf("%s: SelectFields = %+v (Raw %q), want Raw %q", c.name, got, got.Raw, c.want)
		}
		if string(res.Raw) != c.body {
			t.Errorf("%s: the input was modified", c.name)
		}
	}
	// The reduced document renders through the usual renderers.
	got, _ := SelectFields(RawJSON([]byte(rawBody), "resources", "public_id"), []string{"public_id"})
	if nd, err := NDJSON(got); err != nil || string(nd) != `{"public_id":"a/1"}`+"\n"+`{"public_id":"b"}`+"\n" {
		t.Errorf("NDJSON after SelectFields = %q, %v", nd, err)
	}
	if empty, err := SelectFields(RawJSON(nil, "", ""), []string{"a"}); err != nil || !empty.IsEmptyRaw() {
		t.Errorf("SelectFields of an empty body = %+v, %v", empty, err)
	}
	for _, c := range []struct {
		fields []string
		msg    string
	}{
		{[]string{"a", " a"}, `Field "a" is listed more than once.`},
		{[]string{"a", ""}, "--fields has an empty field name."},
	} {
		_, err := SelectFields(RawJSON([]byte(`{"a":1}`), "", ""), c.fields)
		var e *clierr.Error
		if !errors.As(err, &e) || e.Code != clierr.Usage || e.Message != c.msg || e.Fix == "" {
			t.Errorf("SelectFields(%q) error %v, want USAGE %q", c.fields, err, c.msg)
		}
	}
	if _, err := SelectFields(RawJSON([]byte("nope"), "", ""), []string{"a"}); err == nil {
		t.Error("SelectFields of a body that is not JSON: no error")
	}
}

func TestIsEmptyRaw(t *testing.T) {
	if !RawJSON(nil, "", "").IsEmptyRaw() || !RawJSON([]byte(" \n"), "", "").IsEmptyRaw() {
		t.Error("an empty body is not empty")
	}
	if RawJSON([]byte("{}"), "", "").IsEmptyRaw() || List().IsEmptyRaw() {
		t.Error("IsEmptyRaw is true for data")
	}
}

func TestMapStringsKeepsRawAndNext(t *testing.T) {
	calls := 0
	res := RawJSON([]byte(`{"secret":"abc"}`), "k", "id")
	res.Next = func() (Result, error) { calls++; return List(), nil }
	res.Outcome = "abc"
	got := MapStrings(res, func(s string) string { return strings.ReplaceAll(s, "abc", "***") })
	if string(got.Raw) != `{"secret":"abc"}` || got.ListKey != "k" || got.IDField != "id" || got.Outcome != "***" {
		t.Errorf("MapStrings = %+v (Raw %q)", got, got.Raw)
	}
	if got.Next == nil {
		t.Fatal("MapStrings dropped Next")
	}
	if _, _ = got.Next(); calls != 1 {
		t.Errorf("Next calls = %d, want 1", calls)
	}
}

// A dotted ListKey names a list inside nested objects; a missing step, or a step that is not
// an object, makes the document the one item.
func TestRawItemsDottedListKey(t *testing.T) {
	body := `{"data":{"principals":[{"id":"p1"},{"id":"p2","x":true}]},"next_cursor":"n"}`
	res := RawJSON([]byte(body), "data.principals", "id")
	got, err := IDs(res)
	if err != nil || string(got) != "p1\np2\n" {
		t.Errorf("IDs = %q, %v", got, err)
	}
	nd, err := NDJSON(res)
	if err != nil || string(nd) != "{\"id\":\"p1\"}\n{\"id\":\"p2\",\"x\":true}\n" {
		t.Errorf("NDJSON = %q, %v", nd, err)
	}
	sel, err := SelectFields(res, []string{"x"})
	if err != nil || string(sel.Raw) != "[{},{\"x\":true}]\n" {
		t.Errorf("SelectFields = %q, %v", sel.Raw, err)
	}
	for _, c := range []struct{ body, key string }{
		{`{"data":{"other":[]}}`, "data.principals"},
		{`{"data":[1]}`, "data.principals"},
		{`{"data":null}`, "data.principals"},
	} {
		items, fromList, err := rawItems(RawJSON([]byte(c.body), c.key, ""))
		if err != nil || fromList || len(items) != 1 || string(items[0]) != c.body {
			t.Errorf("rawItems(%q, %q) = %q, %v, %v; want the document", c.body, c.key, items, fromList, err)
		}
	}
	items, fromList, err := rawItems(RawJSON([]byte(`{"data":{"principals":null}}`), "data.principals", ""))
	if err != nil || !fromList || len(items) != 0 {
		t.Errorf("null list: %q, %v, %v", items, fromList, err)
	}
}
