package output

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// fuzzDeclared is the declared field set of the records FuzzFieldsSubset selects from.
var fuzzDeclared = []string{"public_id", "format", "bytes", "url", "created_at"}

// FuzzFieldsSubset checks --fields selection. The selection is built from picks: each
// byte names a declared field (padded with spaces when its high bit is set) or, for one value
// in six, the next comma-separated part of extra, which can be any text. Then:
//
//   - every name declared and none repeated (after trimming spaces, as SelectFields does):
//     SelectFields succeeds and every record has exactly those keys, in that order, in its
//     Names() and in its JSON;
//   - any undeclared name, or any name repeated: a *clierr.Error with code USAGE and a fix;
//   - CheckFields against the declared set fails exactly when SelectFields does, with the same
//     error.
func FuzzFieldsSubset(f *testing.F) {
	f.Add([]byte{0, 1}, "")
	f.Add([]byte{4, 3, 2, 1, 0}, "")
	f.Add([]byte{0x80, 0x82}, "")
	f.Add([]byte{0, 0}, "")
	f.Add([]byte{0, 0x80}, "")
	f.Add([]byte{5}, "nope")
	f.Add([]byte{1, 5, 5}, "public_id, ,url")
	f.Add([]byte{5}, "  bytes\t")
	f.Add([]byte{5, 5}, "formatt,Format")
	f.Add([]byte{}, "anything")
	f.Add([]byte{5}, "")

	f.Fuzz(func(t *testing.T, picks []byte, extra string) {
		extras := strings.Split(extra, ",")
		var names []string
		for _, p := range picks {
			i := int(p&0x7f) % (len(fuzzDeclared) + 1)
			switch {
			case i == len(fuzzDeclared):
				names = append(names, extras[0])
				if len(extras) > 1 {
					extras = extras[1:]
				}
			case p&0x80 != 0:
				names = append(names, " "+fuzzDeclared[i]+"  ")
			default:
				names = append(names, fuzzDeclared[i])
			}
		}

		// Three records with the declared fields; the second lacks "format", so a selection of
		// it gets a null there.
		records := []Record{
			NewRecord("public_id", Field{"public_id", "a"}, Field{"format", "png"}, Field{"bytes", 1}, Field{"url", "https://x/a"}, Field{"created_at", "2026-01-01"}),
			NewRecord("public_id", Field{"public_id", "b"}, Field{"bytes", 2}, Field{"url", "https://x/b"}, Field{"created_at", "2026-01-02"}),
			NewRecord("public_id", Field{"public_id", "c<&>"}, Field{"format", "jpg"}, Field{"bytes", 3}, Field{"url", "https://x/c"}, Field{"created_at", "2026-01-03"}),
		}
		res := List(records...)

		trimmed := make([]string, len(names))
		undeclared, repeated := false, false
		for i, n := range names {
			trimmed[i] = strings.TrimSpace(n)
			if !slices.Contains(fuzzDeclared, trimmed[i]) {
				undeclared = true
			}
			if slices.Contains(trimmed[:i], trimmed[i]) {
				repeated = true
			}
		}

		got, err := SelectFields(res, names)
		checkErr := CheckFields(names, fuzzDeclared)
		if !reflect.DeepEqual(err, checkErr) {
			t.Fatalf("names %q: SelectFields error %v, CheckFields error %v; want the same", names, err, checkErr)
		}

		if undeclared || repeated {
			var ce *clierr.Error
			if !errors.As(err, &ce) {
				t.Fatalf("names %q (undeclared %v, repeated %v): error %v is not a *clierr.Error", names, undeclared, repeated, err)
			}
			if ce.Code != clierr.Usage || ce.Fix == "" {
				t.Fatalf("names %q: error code %s, fix %q; want USAGE with a fix", names, ce.Code, ce.Fix)
			}
			return
		}
		if err != nil {
			t.Fatalf("names %q: unexpected error %v", names, err)
		}

		if len(names) == 0 { // no --fields: the result is unchanged
			if !reflect.DeepEqual(got, res) {
				t.Fatalf("no names: result changed to %#v", got)
			}
			return
		}
		want := trimmed
		if len(got.Records) != len(records) {
			t.Fatalf("names %q: %d records, want %d", names, len(got.Records), len(records))
		}
		js, err := JSON(got)
		if err != nil {
			t.Fatalf("JSON: %v", err)
		}
		decoded, err := decodeOrdered(js)
		if err != nil {
			t.Fatalf("JSON does not parse: %v\n%s", err, js)
		}
		objs := decoded.([]any)
		for i, r := range got.Records {
			if fields := r.Names(); !slices.Equal(fields, want) {
				t.Fatalf("record %d has fields %q; want %q", i, fields, want)
			}
			var keys []string
			for _, p := range objs[i].([]kv) {
				keys = append(keys, p.Key)
			}
			if !slices.Equal(keys, want) {
				t.Fatalf("record %d has JSON keys %q; want %q\n%s", i, keys, want, js)
			}
			if r.IDField != "public_id" {
				t.Fatalf("record %d lost its ID field: %q", i, r.IDField)
			}
		}
	})
}
