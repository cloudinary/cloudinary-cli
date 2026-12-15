package output

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestNewRecordNames(t *testing.T) {
	rec := NewRecord("public_id",
		Field{Name: "public_id", Value: "sample"},
		Field{Name: "bytes", Value: 120},
		Field{Name: "format", Value: "jpg"},
	)
	if rec.IDField != "public_id" {
		t.Errorf("IDField = %q, want %q", rec.IDField, "public_id")
	}
	want := []string{"public_id", "bytes", "format"}
	if got := rec.Names(); !reflect.DeepEqual(got, want) {
		t.Errorf("Names() = %v, want %v", got, want)
	}
	if got := NewRecord("").Names(); len(got) != 0 {
		t.Errorf("empty record Names() = %v, want empty", got)
	}
}

func TestRecordGet(t *testing.T) {
	rec := NewRecord("id",
		Field{Name: "id", Value: "a"},
		Field{Name: "dup", Value: 1},
		Field{Name: "dup", Value: 2},
		Field{Name: "nil", Value: nil},
	)
	tests := []struct {
		name   string
		field  string
		want   any
		wantOK bool
	}{
		{"hit", "id", "a", true},
		{"duplicate returns first", "dup", 1, true},
		{"nil value is a hit", "nil", nil, true},
		{"miss", "absent", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := rec.Get(tt.field)
			if ok != tt.wantOK || !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Get(%q) = %v, %v; want %v, %v", tt.field, got, ok, tt.want, tt.wantOK)
			}
		})
	}
}

func TestRecordID(t *testing.T) {
	tests := []struct {
		name string
		rec  Record
		want string
	}{
		{"string", NewRecord("id", Field{Name: "id", Value: "folder/sample"}), "folder/sample"},
		{"int", NewRecord("id", Field{Name: "id", Value: 42}), "42"},
		{"float", NewRecord("id", Field{Name: "id", Value: 1.5}), "1.5"},
		{"missing ID field", NewRecord("id", Field{Name: "other", Value: "x"}), ""},
		{"empty IDField", NewRecord("", Field{Name: "id", Value: "x"}), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.rec.ID(); got != tt.want {
				t.Errorf("ID() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRecordMarshalJSON(t *testing.T) {
	tests := []struct {
		name string
		rec  Record
		want string
	}{
		{
			name: "empty record",
			rec:  NewRecord(""),
			want: `{}`,
		},
		{
			name: "declared order kept, not alphabetical",
			rec: NewRecord("zeta",
				Field{Name: "zeta", Value: "z"},
				Field{Name: "alpha", Value: "a"},
				Field{Name: "mid", Value: "m"},
			),
			want: `{"zeta":"z","alpha":"a","mid":"m"}`,
		},
		{
			name: "nested values",
			rec: NewRecord("",
				Field{Name: "map", Value: map[string]any{"b": 1, "a": 2}},
				Field{Name: "slice", Value: []any{1, "two", true}},
				Field{Name: "nil", Value: nil},
				Field{Name: "num", Value: 3.25},
				Field{Name: "bool", Value: false},
			),
			want: `{"map":{"a":2,"b":1},"slice":[1,"two",true],"nil":null,"num":3.25,"bool":false}`,
		},
		{
			// Called directly: a top-level json.Marshal re-escapes HTML in a
			// Marshaler's output, but the renderers call MarshalJSON directly
			// or use their own non-escaping encoder.
			name: "HTML characters not escaped",
			rec:  NewRecord("", Field{Name: "<k&>", Value: "a<b>&c"}),
			want: `{"<k&>":"a<b>&c"}`,
		},
		{
			name: "unicode kept as UTF-8",
			rec:  NewRecord("", Field{Name: "name", Value: "café 日本 🙂"}),
			want: `{"name":"café 日本 🙂"}`,
		},
		{
			name: "quotes, backslashes and newlines escaped",
			rec:  NewRecord("", Field{Name: "q\"k", Value: "line1\nline2\t\"x\"\\"}),
			want: `{"q\"k":"line1\nline2\t\"x\"\\"}`,
		},
		{
			name: "nested record keeps order",
			rec: NewRecord("",
				Field{Name: "inner", Value: NewRecord("",
					Field{Name: "y", Value: 1},
					Field{Name: "x", Value: 2},
				)},
			),
			want: `{"inner":{"y":1,"x":2}}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.rec.MarshalJSON()
			if err != nil {
				t.Fatalf("MarshalJSON() error = %v", err)
			}
			if string(got) != tt.want {
				t.Errorf("MarshalJSON() = %s, want %s", got, tt.want)
			}
			if strings.HasSuffix(string(got), "\n") {
				t.Errorf("MarshalJSON() has a trailing newline: %q", got)
			}
			var back map[string]any
			if err := json.Unmarshal(got, &back); err != nil {
				t.Fatalf("output does not round-trip: %v", err)
			}
		})
	}
}

func TestRecordMarshalJSONRoundTrip(t *testing.T) {
	values := map[string]string{
		"quote":   `say "hi"`,
		"newline": "a\nb\r\nc",
		"html":    "<script>&</script>",
		"unicode": "naïve ✓  ",
		"ctrl":    "\x01\x1f",
	}
	for name, v := range values {
		t.Run(name, func(t *testing.T) {
			got, err := NewRecord("", Field{Name: name, Value: v}).MarshalJSON()
			if err != nil {
				t.Fatalf("MarshalJSON() error = %v", err)
			}
			var back map[string]string
			if err := json.Unmarshal(got, &back); err != nil {
				t.Fatalf("Unmarshal(%s) error = %v", got, err)
			}
			if back[name] != v {
				t.Errorf("round trip = %q, want %q", back[name], v)
			}
		})
	}
}

func TestRecordMarshalJSONError(t *testing.T) {
	rec := NewRecord("", Field{Name: "ch", Value: make(chan int)})
	if _, err := rec.MarshalJSON(); err == nil {
		t.Fatal("MarshalJSON() with a channel value: want error, got nil")
	}
}

func TestRecordSliceMarshalKeepsOrder(t *testing.T) {
	recs := []Record{
		NewRecord("b", Field{Name: "b", Value: 1}, Field{Name: "a", Value: 2}),
		NewRecord("", Field{Name: "z", Value: "x"}, Field{Name: "c", Value: nil}),
		NewRecord(""),
	}
	got, err := json.Marshal(recs)
	if err != nil {
		t.Fatalf("json.Marshal error = %v", err)
	}
	want := `[{"b":1,"a":2},{"z":"x","c":null},{}]`
	if string(got) != want {
		t.Errorf("json.Marshal([]Record) = %s, want %s", got, want)
	}
}

func TestKindString(t *testing.T) {
	tests := []struct {
		kind Kind
		want string
	}{
		{KindList, "list"},
		{KindObject, "object"},
		{KindBatch, "batch"},
		{KindRaw, "raw"},
		{Kind(99), "Kind(99)"},
	}
	for _, tt := range tests {
		if got := tt.kind.String(); got != tt.want {
			t.Errorf("Kind(%d).String() = %q, want %q", int(tt.kind), got, tt.want)
		}
	}
}

func TestConstructors(t *testing.T) {
	a := NewRecord("id", Field{Name: "id", Value: "a"})
	b := NewRecord("id", Field{Name: "id", Value: "b"})
	failed := ItemOutcome{ID: "y", OK: false, Error: &ItemError{Code: "NOT_FOUND", Message: "No such asset."}}

	tests := []struct {
		name string
		got  Result
		want Result
	}{
		{"list", List(a, b), Result{Kind: KindList, Records: []Record{a, b}}},
		{"empty list", List(), Result{Kind: KindList}},
		{"object", Object(a), Result{Kind: KindObject, Object: a}},
		{"batch", Batch(ItemOutcome{ID: "x", OK: true}, failed),
			Result{Kind: KindBatch, Items: []ItemOutcome{{ID: "x", OK: true}, failed}}},
		{"empty batch", Batch(), Result{Kind: KindBatch}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !reflect.DeepEqual(tt.got, tt.want) {
				t.Errorf("got %+v, want %+v", tt.got, tt.want)
			}
		})
	}
	if r := List(); r.Records != nil {
		t.Errorf("List() Records = %#v, want nil", r.Records)
	}
	if got := Batch(failed).Items[0].Error.Code; got != "NOT_FOUND" {
		t.Errorf("batch item error code = %q, want NOT_FOUND", got)
	}
}

func TestResultCarriesMetadata(t *testing.T) {
	actions := []NextAction{
		{Command: "cld assets list", Kind: ActionRun, Description: "List assets."},
		{Command: "cld assets get <public_id>", Kind: ActionTemplate},
		{Command: "Open the console to confirm.", Kind: ActionHuman},
	}
	r := Object(NewRecord("id", Field{Name: "id", Value: "a"}))
	r.Outcome = "Deleted 1 asset."
	r.Warnings = []string{"w1", "w2"}
	r.Tips = []string{"t1"}
	r.NextActions = actions
	r.DryRun = true

	if r.Kind != KindObject || r.Object.ID() != "a" {
		t.Errorf("payload changed: kind %v, id %q", r.Kind, r.Object.ID())
	}
	if r.Outcome != "Deleted 1 asset." {
		t.Errorf("Outcome = %q", r.Outcome)
	}
	if !reflect.DeepEqual(r.Warnings, []string{"w1", "w2"}) {
		t.Errorf("Warnings = %v", r.Warnings)
	}
	if !reflect.DeepEqual(r.Tips, []string{"t1"}) {
		t.Errorf("Tips = %v", r.Tips)
	}
	if !reflect.DeepEqual(r.NextActions, actions) {
		t.Errorf("NextActions = %+v", r.NextActions)
	}
	if !r.DryRun {
		t.Error("DryRun = false, want true")
	}
	if ActionRun != "run" || ActionTemplate != "template" || ActionHuman != "human" {
		t.Errorf("action kinds = %q %q %q", ActionRun, ActionTemplate, ActionHuman)
	}
}

// Retryable: what a plain retry may fix (network, timeout, rate limit, interruption, a 5xx or an
// API failure with no status), never a 4xx validation failure, a usage or local problem.
func TestItemErrorRetryable(t *testing.T) {
	for _, c := range []struct {
		e    *ItemError
		want bool
	}{
		{nil, false},
		{&ItemError{Code: "NETWORK"}, true},
		{&ItemError{Code: "TIMEOUT"}, true},
		{&ItemError{Code: "RATE_LIMITED", HTTPStatus: 429}, true},
		{&ItemError{Code: "RATE_LIMITED", HTTPStatus: 420}, true},
		{&ItemError{Code: "CANCELLED"}, true},
		{&ItemError{Code: "API", HTTPStatus: 500}, true},
		{&ItemError{Code: "API", HTTPStatus: 503}, true},
		{&ItemError{Code: "API"}, true},
		{&ItemError{Code: "API", HTTPStatus: 400}, false},
		// Timeouts and conditions the service or a proxy expects to clear.
		{&ItemError{Code: "API", HTTPStatus: 408}, true},
		{&ItemError{Code: "API", HTTPStatus: 423}, true},
		{&ItemError{Code: "API", HTTPStatus: 425}, true},
		{&ItemError{Code: "API", HTTPStatus: 499}, true},
		{&ItemError{Code: "NOT_FOUND", HTTPStatus: 404}, false},
		{&ItemError{Code: "FORBIDDEN", HTTPStatus: 403}, false},
		{&ItemError{Code: "CONFLICT"}, false},
		{&ItemError{Code: "USAGE"}, false},
		{&ItemError{Code: "IO"}, false},
	} {
		if got := c.e.Retryable(); got != c.want {
			t.Errorf("%+v: Retryable %v, want %v", c.e, got, c.want)
		}
	}
	items := []ItemOutcome{{ID: "a", OK: true}, {ID: "b", Error: &ItemError{Code: "API", HTTPStatus: 400}}}
	if AnyRetryable(items) {
		t.Error("a 400 alone is retryable")
	}
	items = append(items, ItemOutcome{ID: "c", Error: &ItemError{Code: "API", HTTPStatus: 502}})
	if !AnyRetryable(items) {
		t.Error("a 502 is not retryable")
	}
}
