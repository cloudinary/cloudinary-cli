package output

import (
	"bytes"
	"strings"
	"testing"
)

func TestTableRendering(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		res  Result
		want string
	}{
		{
			name: "list with columns of differing widths",
			res: List(
				NewRecord("public_id",
					Field{Name: "public_id", Value: "sample"},
					Field{Name: "format", Value: "jpg"},
					Field{Name: "bytes", Value: 120},
				),
				NewRecord("public_id",
					Field{Name: "public_id", Value: "x"},
					Field{Name: "format", Value: "webp"},
					Field{Name: "bytes", Value: 7},
				),
			),
			want: "PUBLIC_ID  FORMAT  BYTES\n" +
				"sample     jpg     120\n" +
				"x          webp    7\n",
		},
		{
			name: "header upper-cases snake case",
			res: List(NewRecord("code",
				Field{Name: "code", Value: "USAGE"},
				Field{Name: "exit_code", Value: 2},
			)),
			want: "CODE   EXIT_CODE\n" +
				"USAGE  2\n",
		},
		{
			name: "missing columns give empty cells",
			res: List(
				NewRecord("id",
					Field{Name: "id", Value: "a1"},
					Field{Name: "format", Value: "png"},
					Field{Name: "size", Value: 42},
				),
				NewRecord("id",
					Field{Name: "id", Value: "b2"},
					Field{Name: "size", Value: 9},
				),
				NewRecord("id",
					Field{Name: "id", Value: "c3"},
					Field{Name: "format", Value: "gif"},
				),
			),
			want: "ID  FORMAT  SIZE\n" +
				"a1  png     42\n" +
				"b2          9\n" +
				"c3  gif\n",
		},
		{
			name: "columns come from the first record; extra fields are ignored",
			res: List(
				NewRecord("id", Field{Name: "id", Value: "a"}),
				NewRecord("id",
					Field{Name: "extra", Value: "ignored"},
					Field{Name: "id", Value: "b"},
				),
			),
			want: "ID\na\nb\n",
		},
		{
			name: "non-string values in a list",
			res: List(NewRecord("id",
				Field{Name: "id", Value: "a"},
				Field{Name: "n", Value: 3},
				Field{Name: "ok", Value: true},
				Field{Name: "tags", Value: []string{"x", "y"}},
				Field{Name: "none", Value: nil},
				Field{Name: "last", Value: "z"},
			)),
			want: "ID  N  OK    TAGS       NONE  LAST\n" +
				"a   3  true  [\"x\",\"y\"]        z\n",
		},
		{
			name: "list cells with newline, carriage return and tab are written out",
			res: List(NewRecord("id",
				Field{Name: "id", Value: "a\nb"},
				Field{Name: "note", Value: "c\td\re"},
			)),
			want: "ID    NOTE\n" +
				`a\nb  c\td\re` + "\n",
		},
		{
			name: "list cells are not HTML-escaped",
			res: List(NewRecord("id",
				Field{Name: "id", Value: "<a&b>"},
				Field{Name: "meta", Value: map[string]string{"k": "<v>&"}},
			)),
			want: "ID     META\n" +
				"<a&b>  {\"k\":\"<v>&\"}\n",
		},
		{
			name: "object",
			res: Object(NewRecord("id",
				Field{Name: "id", Value: "a1"},
				Field{Name: "size", Value: 42},
				Field{Name: "tags", Value: []string{"x", "<y>"}},
			)),
			want: "id: a1\nsize: 42\ntags: [\"x\",\"<y>\"]\n",
		},
		{
			name: "object non-string values",
			res: Object(NewRecord("",
				Field{Name: "ok", Value: false},
				Field{Name: "ratio", Value: 1.5},
				Field{Name: "none", Value: nil},
				Field{Name: "list", Value: []int{1, 2}},
			)),
			want: "ok: false\nratio: 1.5\nnone: \nlist: [1,2]\n",
		},
		{
			name: "object values with newline and tab are written out",
			res: Object(NewRecord("",
				Field{Name: "note", Value: "line1\nline2\tend\r"},
				Field{Name: "nested", Value: []string{"a\nb"}},
			)),
			want: `note: line1\nline2\tend\r` + "\n" + `nested: ["a\nb"]` + "\n",
		},
		{
			name: "empty object",
			res:  Object(NewRecord("")),
			want: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			data, notice, err := Table(tt.res)
			if err != nil {
				t.Fatalf("Table() error = %v", err)
			}
			if notice != "" {
				t.Errorf("notice = %q, want empty", notice)
			}
			if got := string(data); got != tt.want {
				t.Errorf("data mismatch\n got: %q\nwant: %q", got, tt.want)
			}
		})
	}
}

func TestTableEmptyList(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		res  Result
	}{
		{name: "no records", res: List()},
		{name: "empty non-nil records", res: Result{Kind: KindList, Records: []Record{}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			data, notice, err := Table(tt.res)
			if err != nil {
				t.Fatalf("Table() error = %v", err)
			}
			if len(data) != 0 {
				t.Errorf("data = %q, want zero bytes", data)
			}
			if notice != NoResults {
				t.Errorf("notice = %q, want %q", notice, NoResults)
			}
		})
	}
}

func TestTableNoTrailingWhitespaceOrEscapes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		res  Result
	}{
		{
			name: "list with empty last cells and mixed widths",
			res: List(
				NewRecord("id",
					Field{Name: "id", Value: "a-very-long-id"},
					Field{Name: "format", Value: "jpg"},
					Field{Name: "tags", Value: nil},
				),
				NewRecord("id",
					Field{Name: "id", Value: "b"},
					Field{Name: "format", Value: ""},
				),
				NewRecord("id",
					Field{Name: "id", Value: "c"},
					Field{Name: "format", Value: "webp"},
					Field{Name: "tags", Value: []string{"t"}},
				),
			),
		},
		{
			name: "object",
			res: Object(NewRecord("id",
				Field{Name: "id", Value: "a1"},
				Field{Name: "size", Value: 42},
			)),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			data, _, err := Table(tt.res)
			if err != nil {
				t.Fatalf("Table() error = %v", err)
			}
			if len(data) == 0 {
				t.Fatal("data is empty")
			}
			if bytes.IndexByte(data, 0x1b) >= 0 {
				t.Errorf("data contains an ESC byte: %q", data)
			}
			if !bytes.HasSuffix(data, []byte("\n")) {
				t.Errorf("data does not end with a newline: %q", data)
			}
			for i, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
				if strings.TrimRight(line, " \t") != line {
					t.Errorf("line %d has trailing whitespace: %q", i, line)
				}
			}
		})
	}
}

func TestTableErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		res     Result
		wantSub []string
	}{
		{
			name:    "batch is not supported yet",
			res:     Batch(ItemOutcome{ID: "a", OK: true}),
			wantSub: []string{"batch results cannot be rendered as a table yet"},
		},
		{
			name: "unmarshalable list value names the field",
			res: List(NewRecord("id",
				Field{Name: "id", Value: "a"},
				Field{Name: "bad", Value: make(chan int)},
			)),
			wantSub: []string{`"bad"`},
		},
		{
			name: "unmarshalable object value names the field",
			res: Object(NewRecord("",
				Field{Name: "fn", Value: func() {}},
			)),
			wantSub: []string{`"fn"`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			data, notice, err := Table(tt.res)
			if err == nil {
				t.Fatalf("Table() error = nil, data = %q", data)
			}
			if data != nil {
				t.Errorf("data = %q, want nil", data)
			}
			if notice != "" {
				t.Errorf("notice = %q, want empty", notice)
			}
			for _, sub := range tt.wantSub {
				if !strings.Contains(err.Error(), sub) {
					t.Errorf("error %q does not contain %q", err, sub)
				}
			}
		})
	}
}
