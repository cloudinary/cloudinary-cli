package output_test

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
)

func jsonTestRecords() []output.Record {
	return []output.Record{
		output.NewRecord("public_id",
			output.Field{Name: "public_id", Value: "shoes/red"},
			output.Field{Name: "bytes", Value: 120},
			output.Field{Name: "format", Value: "jpg"},
		),
		output.NewRecord("public_id",
			output.Field{Name: "public_id", Value: "hats/blue"},
			output.Field{Name: "bytes", Value: 3.5},
			output.Field{Name: "format", Value: nil},
		),
	}
}

func TestJSONRender(t *testing.T) {
	t.Parallel()
	recs := jsonTestRecords()
	tests := []struct {
		name string
		res  output.Result
		want string
	}{
		{
			name: "list of records",
			res:  output.List(recs...),
			want: `[{"public_id":"shoes/red","bytes":120,"format":"jpg"},{"public_id":"hats/blue","bytes":3.5,"format":null}]` + "\n",
		},
		{
			name: "empty list from List()",
			res:  output.List(),
			want: "[]\n",
		},
		{
			name: "empty non-nil records",
			res:  output.Result{Kind: output.KindList, Records: []output.Record{}},
			want: "[]\n",
		},
		{
			name: "object",
			res:  output.Object(recs[0]),
			want: `{"public_id":"shoes/red","bytes":120,"format":"jpg"}` + "\n",
		},
		{
			name: "field order kept, not alphabetical",
			res: output.Object(output.NewRecord("zeta",
				output.Field{Name: "zeta", Value: 1},
				output.Field{Name: "alpha", Value: 2},
				output.Field{Name: "mid", Value: 3},
			)),
			want: `{"zeta":1,"alpha":2,"mid":3}` + "\n",
		},
		{
			name: "HTML and non-ASCII unescaped",
			res: output.List(output.NewRecord("",
				output.Field{Name: "<k&>", Value: "a<b>&c"},
				output.Field{Name: "name", Value: "café 日本 🙂"},
			)),
			want: `[{"<k&>":"a<b>&c","name":"café 日本 🙂"}]` + "\n",
		},
		{
			name: "nested values",
			res: output.Object(output.NewRecord("",
				output.Field{Name: "slice", Value: []any{1, "two", true}},
				output.Field{Name: "map", Value: map[string]any{"b": 1, "a": "<x>"}},
				output.Field{Name: "num", Value: 3.25},
				output.Field{Name: "bool", Value: false},
				output.Field{Name: "nil", Value: nil},
			)),
			want: `{"slice":[1,"two",true],"map":{"a":"<x>","b":1},"num":3.25,"bool":false,"nil":null}` + "\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := output.JSON(tt.res)
			if err != nil {
				t.Fatalf("JSON() error = %v", err)
			}
			if string(got) != tt.want {
				t.Errorf("JSON() = %q, want %q", got, tt.want)
			}
			if !strings.HasSuffix(string(got), "\n") || strings.HasSuffix(string(got), "\n\n") {
				t.Errorf("JSON() does not end in exactly one newline: %q", got)
			}
			if !json.Valid(got) {
				t.Errorf("JSON() output is not valid JSON: %q", got)
			}
		})
	}
}

func TestNDJSONRender(t *testing.T) {
	t.Parallel()
	recs := jsonTestRecords()
	tests := []struct {
		name string
		res  output.Result
		want string
	}{
		{
			name: "list of records",
			res:  output.List(recs...),
			want: `{"public_id":"shoes/red","bytes":120,"format":"jpg"}` + "\n" +
				`{"public_id":"hats/blue","bytes":3.5,"format":null}` + "\n",
		},
		{
			name: "empty list from List()",
			res:  output.List(),
			want: "",
		},
		{
			name: "object is one line",
			res:  output.Object(recs[1]),
			want: `{"public_id":"hats/blue","bytes":3.5,"format":null}` + "\n",
		},
		{
			name: "HTML and non-ASCII unescaped",
			res: output.List(output.NewRecord("",
				output.Field{Name: "html", Value: "<script>&</script>"},
				output.Field{Name: "name", Value: "naïve ✓"},
			)),
			want: `{"html":"<script>&</script>","name":"naïve ✓"}` + "\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := output.NDJSON(tt.res)
			if err != nil {
				t.Fatalf("NDJSON() error = %v", err)
			}
			if string(got) != tt.want {
				t.Errorf("NDJSON() = %q, want %q", got, tt.want)
			}
			if tt.want == "" && len(got) != 0 {
				t.Errorf("NDJSON() = %d bytes, want 0", len(got))
			}
		})
	}
}

func TestNDJSONMatchesJSONArray(t *testing.T) {
	t.Parallel()
	recs := append(jsonTestRecords(),
		output.NewRecord("", output.Field{Name: "nested", Value: map[string]any{"k": []any{1, nil}}}),
		output.NewRecord(""),
	)
	res := output.List(recs...)

	arr, err := output.JSON(res)
	if err != nil {
		t.Fatalf("JSON() error = %v", err)
	}
	nd, err := output.NDJSON(res)
	if err != nil {
		t.Fatalf("NDJSON() error = %v", err)
	}

	var fromArray []json.RawMessage
	if err := json.Unmarshal(arr, &fromArray); err != nil {
		t.Fatalf("Unmarshal(JSON) error = %v", err)
	}
	lines := bytes.Split(bytes.TrimSuffix(nd, []byte("\n")), []byte("\n"))
	if len(lines) != len(fromArray) {
		t.Fatalf("NDJSON has %d lines, JSON array has %d elements", len(lines), len(fromArray))
	}
	for i, line := range lines {
		if !bytes.Equal(line, fromArray[i]) {
			t.Errorf("line %d = %s, array element = %s", i, line, fromArray[i])
		}
		var a, b any
		if err := json.Unmarshal(line, &a); err != nil {
			t.Fatalf("Unmarshal(line %d) error = %v", i, err)
		}
		if err := json.Unmarshal(fromArray[i], &b); err != nil {
			t.Fatalf("Unmarshal(element %d) error = %v", i, err)
		}
		if !reflect.DeepEqual(a, b) {
			t.Errorf("line %d parses to %v, element to %v", i, a, b)
		}
	}
}

func TestJSONRenderErrors(t *testing.T) {
	t.Parallel()
	bad := output.NewRecord("", output.Field{Name: "ch", Value: make(chan int)})
	good := output.NewRecord("", output.Field{Name: "ok", Value: 1})
	tests := []struct {
		name    string
		res     output.Result
		wantSub string
	}{
		{"unmarshalable list record", output.List(good, bad), "record 1"},
		{"unmarshalable object", output.Object(bad), "ch"},
		{"batch", output.Batch(output.ItemOutcome{ID: "x", OK: true}), "batch results cannot be rendered as JSON yet"},
		{"unknown kind", output.Result{Kind: output.Kind(99)}, "Kind(99)"},
	}
	renderers := map[string]func(output.Result) ([]byte, error){
		"JSON":   output.JSON,
		"NDJSON": output.NDJSON,
	}
	for _, tt := range tests {
		for rname, render := range renderers {
			t.Run(rname+"/"+tt.name, func(t *testing.T) {
				t.Parallel()
				got, err := render(tt.res)
				if err == nil {
					t.Fatalf("%s() = %q, want error", rname, got)
				}
				if got != nil {
					t.Errorf("%s() returned %q with error, want nil", rname, got)
				}
				if !strings.Contains(err.Error(), tt.wantSub) {
					t.Errorf("%s() error = %q, want it to contain %q", rname, err, tt.wantSub)
				}
			})
		}
	}
}
