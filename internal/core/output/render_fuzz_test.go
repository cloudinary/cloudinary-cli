package output

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

// FuzzRenderersAgree checks the --json, --ndjson and -0 renderers against each other. From the fuzz
// input it builds a list of records whose keys and string values are arbitrary valid UTF-8
// (newlines, quotes, HTML characters, U+2028 and so on), plus a number, a boolean and a null. Then:
//
//   - JSON is one line ending in one newline, and parses back to the same records: the same
//     keys in the same order, with the same values;
//   - every '<', '>' and '&' of the input appears literally in the JSON (none is HTML-escaped);
//   - the NDJSON lines are byte for byte the JSON array's elements, in order;
//   - the -0 output split on NUL is the IDs.
//
// Input that is not valid UTF-8 is skipped: encoding/json replaces it, so it cannot round-trip.
func FuzzRenderersAgree(f *testing.F) {
	f.Add("name|format|tags", "sample", uint8(2), int64(42), true)
	f.Add("a\nb|\"quoted\"|<b>&amp;</b>", "id with spaces", uint8(3), int64(-1), false)
	f.Add("ünï|日本語|emoji 🎉|  ", "ü/🎉", uint8(1), int64(0), true)
	f.Add("|||", "x", uint8(0), int64(1<<62), false)
	f.Add("back\\slash|tab\there|\x01ctl", "line\nbreak", uint8(4), int64(7), true)
	f.Add(`<|<|>|&`, "<&>", uint8(2), int64(3), false)

	f.Fuzz(func(t *testing.T, data, id string, count uint8, num int64, flag bool) {
		if !utf8.ValidString(data) || !utf8.ValidString(id) || id == "" || strings.Contains(id, "\x00") {
			return
		}
		parts := strings.Split(data, "|")
		n := int(count%5) + 1
		records := make([]Record, n)
		ids := make([]string, n)
		for i := range records {
			ids[i] = id + "-" + strconv.Itoa(i)
			fields := []Field{{Name: "public_id", Value: ids[i]}}
			for j, p := range parts {
				fields = append(fields, Field{Name: p, Value: parts[(j+i)%len(parts)]})
			}
			fields = append(fields,
				Field{Name: "bytes", Value: num + int64(i)},
				Field{Name: "flag", Value: flag},
				Field{Name: "none", Value: nil})
			records[i] = NewRecord("public_id", fields...)
		}
		res := List(records...)

		js, err := JSON(res)
		if err != nil {
			t.Fatalf("JSON: %v", err)
		}
		if bytes.Count(js, []byte("\n")) != 1 || !bytes.HasSuffix(js, []byte("\n")) {
			t.Fatalf("JSON is not one line ending in one newline: %q", js)
		}
		// Each part of data is once a key and once a value in every record; id is in every ID.
		for _, c := range []string{"<", ">", "&"} {
			if want, got := 2*strings.Count(data, c)*n+strings.Count(id, c)*n, bytes.Count(js, []byte(c)); got != want {
				t.Fatalf("JSON holds %d %q, want %d (HTML-escaped?): %s", got, c, want, js)
			}
		}
		decoded, err := decodeOrdered(js)
		if err != nil {
			t.Fatalf("JSON does not parse: %v\n%s", err, js)
		}
		if want := recordsAsOrdered(records); !reflect.DeepEqual(decoded, want) {
			t.Fatalf("JSON parses back to\n%#v\nwant\n%#v\nJSON: %s", decoded, want, js)
		}

		nd, err := NDJSON(res)
		if err != nil {
			t.Fatalf("NDJSON: %v", err)
		}
		var elems []json.RawMessage
		if err := json.Unmarshal(js, &elems); err != nil {
			t.Fatalf("JSON is not an array: %v", err)
		}
		if !bytes.HasSuffix(nd, []byte("\n")) {
			t.Fatalf("NDJSON does not end in a newline: %q", nd)
		}
		lines := bytes.Split(bytes.TrimSuffix(nd, []byte("\n")), []byte("\n"))
		if len(lines) != len(elems) {
			t.Fatalf("NDJSON has %d lines, JSON has %d elements\nNDJSON: %q\nJSON: %q", len(lines), len(elems), nd, js)
		}
		for i := range lines {
			if !bytes.Equal(lines[i], elems[i]) {
				t.Fatalf("NDJSON line %d is %q; JSON element is %q", i, lines[i], elems[i])
			}
		}

		z, err := IDsNull(res)
		if err != nil {
			t.Fatalf("IDsNull: %v", err)
		}
		if got := strings.Split(string(z), "\x00"); !reflect.DeepEqual(got, append(ids, "")) {
			t.Fatalf("-0 output %q split on NUL is %q; want the IDs %q then the empty tail", z, got, ids)
		}
	})
}

// kv is one key and value of a JSON object, as decodeOrdered returns it.
type kv struct {
	Key   string
	Value any
}

// decodeOrdered parses b as one JSON value, keeping object keys in order: an object is a []kv,
// an array a []any, a number a json.Number, and strings, booleans and null as encoding/json
// gives them. Trailing data other than whitespace is an error.
func decodeOrdered(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	v, err := decodeValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err == nil {
		return nil, fmt.Errorf("trailing data after the value")
	}
	return v, nil
}

func decodeValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch tok {
	case json.Delim('{'):
		obj := []kv{}
		for dec.More() {
			k, err := dec.Token()
			if err != nil {
				return nil, err
			}
			v, err := decodeValue(dec)
			if err != nil {
				return nil, err
			}
			obj = append(obj, kv{Key: k.(string), Value: v})
		}
		_, err := dec.Token() // '}'
		return obj, err
	case json.Delim('['):
		arr := []any{}
		for dec.More() {
			v, err := decodeValue(dec)
			if err != nil {
				return nil, err
			}
			arr = append(arr, v)
		}
		_, err := dec.Token() // ']'
		return arr, err
	default:
		return tok, nil
	}
}

// recordsAsOrdered is what decodeOrdered should give for the JSON array of records, whose
// values are strings, int64s, booleans or nil.
func recordsAsOrdered(records []Record) []any {
	out := []any{}
	for _, r := range records {
		obj := []kv{}
		for _, f := range r.Fields {
			v := f.Value
			if i, isInt := v.(int64); isInt {
				v = json.Number(strconv.FormatInt(i, 10))
			}
			obj = append(obj, kv{Key: f.Name, Value: v})
		}
		out = append(out, obj)
	}
	return out
}
