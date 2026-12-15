package output

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// upper is the mapping the tests use: it changes every string it sees, so an unmapped string
// shows as lower case.
func upper(s string) string { return strings.ToUpper(s) }

// namedString is a string type other than string; MapStrings leaves it alone.
type namedString string

// stringer has a String method; MapStrings leaves it alone.
type stringer struct{ s string }

func (s stringer) String() string { return s.s }

// richRecord has a value of every shape MapStrings maps, and some it does not.
func richRecord() Record {
	return NewRecord("id",
		Field{Name: "id", Value: "id-a"},
		Field{Name: "n", Value: 42},
		Field{Name: "f", Value: 1.5},
		Field{Name: "b", Value: true},
		Field{Name: "nil", Value: nil},
		Field{Name: "tags", Value: []string{"x", "y"}},
		Field{Name: "any", Value: []any{"a", 1, []any{"deep"}, map[string]any{"k": "v"}}},
		Field{Name: "map", Value: map[string]any{"key": "val", "n": 2, "list": []string{"m"}}},
		Field{Name: "smap", Value: map[string]string{"sk": "sv"}},
		Field{Name: "rec", Value: NewRecord("in", Field{Name: "in", Value: "inner"})},
		Field{Name: "recs", Value: []Record{NewRecord("", Field{Name: "r", Value: "one"})}},
		Field{Name: "err", Value: itemErrorValue{code: "not_found", message: "gone"}},
		Field{Name: "named", Value: namedString("named")},
		Field{Name: "stringer", Value: stringer{"str"}},
		Field{Name: "raw", Value: json.RawMessage(`"raw"`)},
		Field{Name: "nilslice", Value: []any(nil)},
		Field{Name: "nilmap", Value: map[string]any(nil)},
	)
}

func TestMapStringsRecordValues(t *testing.T) {
	t.Parallel()
	in := richRecord()
	got := MapStrings(Object(in), upper).Object
	want := NewRecord("id",
		Field{Name: "id", Value: "ID-A"},
		Field{Name: "n", Value: 42},
		Field{Name: "f", Value: 1.5},
		Field{Name: "b", Value: true},
		Field{Name: "nil", Value: nil},
		Field{Name: "tags", Value: []string{"X", "Y"}},
		Field{Name: "any", Value: []any{"A", 1, []any{"DEEP"}, map[string]any{"k": "V"}}},
		Field{Name: "map", Value: map[string]any{"key": "VAL", "n": 2, "list": []string{"M"}}},
		Field{Name: "smap", Value: map[string]string{"sk": "SV"}},
		Field{Name: "rec", Value: NewRecord("in", Field{Name: "in", Value: "INNER"})},
		Field{Name: "recs", Value: []Record{NewRecord("", Field{Name: "r", Value: "ONE"})}},
		Field{Name: "err", Value: itemErrorValue{code: "NOT_FOUND", message: "GONE"}},
		Field{Name: "named", Value: namedString("named")},
		Field{Name: "stringer", Value: stringer{"str"}},
		Field{Name: "raw", Value: json.RawMessage(`"raw"`)},
		Field{Name: "nilslice", Value: []any(nil)},
		Field{Name: "nilmap", Value: map[string]any(nil)},
	)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %#v\nwant %#v", got, want)
	}
	if !reflect.DeepEqual(in, richRecord()) {
		t.Errorf("input changed: %#v", in)
	}
	if got.ID() != "ID-A" || got.IDField != "id" {
		t.Errorf("ID %q (field %q)", got.ID(), got.IDField)
	}
	// Nil stays nil, so JSON still says null.
	b, err := got.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"nilslice":null,"nilmap":null`) {
		t.Errorf("nil values not kept: %s", b)
	}
}

func TestMapStringsResult(t *testing.T) {
	t.Parallel()
	in := List(NewRecord("id", Field{Name: "id", Value: "a"}, Field{Name: "note", Value: "n"}),
		NewRecord("id", Field{Name: "id", Value: "b"}))
	in.Outcome = "outcome"
	in.Warnings = []string{"warn"}
	in.Tips = []string{"tip"}
	in.NextActions = []NextAction{{Command: "cmd", Kind: ActionRun, Description: "desc"}}
	in.DryRun = true

	got := MapStrings(in, upper)
	want := List(NewRecord("id", Field{Name: "id", Value: "A"}, Field{Name: "note", Value: "N"}),
		NewRecord("id", Field{Name: "id", Value: "B"}))
	want.Outcome = "OUTCOME"
	want.Warnings = []string{"WARN"}
	want.Tips = []string{"TIP"}
	want.NextActions = []NextAction{{Command: "CMD", Kind: ActionRun, Description: "DESC"}}
	want.DryRun = true
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %#v\nwant %#v", got, want)
	}
	if in.Records[0].Fields[0].Value != "a" || in.Outcome != "outcome" || in.Warnings[0] != "warn" ||
		in.Tips[0] != "tip" || in.NextActions[0].Command != "cmd" {
		t.Errorf("input changed: %#v", in)
	}
}

func TestMapStringsBatch(t *testing.T) {
	t.Parallel()
	in := Batch(sampleItems()...)
	got := MapStrings(in, upper)
	want := Batch(
		ItemOutcome{ID: "ITEM-1", OK: true},
		ItemOutcome{ID: "ITEM-2", OK: false, Error: &ItemError{Code: "NOT_FOUND", Message: "SIMULATED <ITEM> FAILURE."}},
		ItemOutcome{ID: "ITEM-3", OK: false},
		ItemOutcome{ID: "ITEM-4", OK: true, Error: &ItemError{Code: "API", Message: "IGNORED"}},
	)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %#v\nwant %#v", got, want)
	}
	if !reflect.DeepEqual(in, Batch(sampleItems()...)) {
		t.Errorf("input changed: %#v", in)
	}
	if got.Items[1].Error == in.Items[1].Error {
		t.Error("item error shared with the input")
	}
}

func TestMapStringsEmpty(t *testing.T) {
	t.Parallel()
	for _, in := range []Result{{}, List(), Object(Record{}), Batch()} {
		got := MapStrings(in, upper)
		if !reflect.DeepEqual(got, in) {
			t.Errorf("%v: got %#v, want %#v", in.Kind, got, in)
		}
	}
}

// TestMapStringsIdentity checks that the identity mapping renders every output mode byte for
// byte as before, field order included.
func TestMapStringsIdentity(t *testing.T) {
	t.Parallel()
	same := func(s string) string { return s }
	rec := richRecord()
	rec.Fields = rec.Fields[:len(rec.Fields)-5] // drop values the renderers do not need here
	for _, in := range []Result{
		List(rec, rec), Object(rec),
		List(BatchRecords(sampleItems())...),
	} {
		got := MapStrings(in, same)
		for name, render := range map[string]func(Result) ([]byte, error){
			"json": JSON, "ndjson": NDJSON, "ids": IDs,
			"table": func(r Result) ([]byte, error) { b, _, err := Table(r); return b, err },
		} {
			a, errA := render(in)
			b, errB := render(got)
			if string(a) != string(b) || (errA == nil) != (errB == nil) {
				t.Errorf("%s: %q (%v), mapped %q (%v)", name, a, errA, b, errB)
			}
		}
	}
}

// A failed item's fix reaches the summary, so it is mapped (masked) like its message; its HTTP
// status is kept.
func TestMapStringsItemFix(t *testing.T) {
	res := Batch(ItemOutcome{ID: "a", Error: &ItemError{Code: "API", Message: "m secret", Fix: "f secret", HTTPStatus: 400}})
	out := MapStrings(res, func(s string) string { return strings.ReplaceAll(s, "secret", "****") })
	if e := out.Items[0].Error; e.Message != "m ****" || e.Fix != "f ****" || e.HTTPStatus != 400 {
		t.Errorf("%+v", e)
	}
	if res.Items[0].Error.Fix != "f secret" {
		t.Error("the input was changed")
	}
}
