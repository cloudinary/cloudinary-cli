package output

import (
	"bytes"
	"errors"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

func TestIDsRendering(t *testing.T) {
	t.Parallel()
	a := NewRecord("public_id", Field{Name: "public_id", Value: "a"}, Field{Name: "bytes", Value: 10})
	b := NewRecord("public_id", Field{Name: "public_id", Value: "b"})
	cases := []struct {
		name     string
		res      Result
		wantIDs  string
		wantNull string
	}{
		{"list", List(a, b), "a\nb\n", "a\x00b\x00"},
		{"empty list", List(), "", ""},
		{"object", Object(a), "a\n", "a\x00"},
		{"int id", List(NewRecord("n", Field{Name: "n", Value: 42})), "42\n", "42\x00"},
		{"raw id", Object(NewRecord("id", Field{Name: "id", Value: "x \"y\"\tz"})), "x \"y\"\tz\n", "x \"y\"\tz\x00"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := IDs(tc.res)
			if err != nil {
				t.Fatalf("IDs: unexpected error %v", err)
			}
			if string(got) != tc.wantIDs {
				t.Errorf("IDs = %q, want %q", got, tc.wantIDs)
			}
			gotNull, err := IDsNull(tc.res)
			if err != nil {
				t.Fatalf("IDsNull: unexpected error %v", err)
			}
			if string(gotNull) != tc.wantNull {
				t.Errorf("IDsNull = %q, want %q", gotNull, tc.wantNull)
			}
			if tc.wantIDs == "" && (len(got) != 0 || len(gotNull) != 0) {
				t.Errorf("empty result gave %d and %d bytes, want 0", len(got), len(gotNull))
			}
		})
	}
}

func TestIDsNullSplitMatchesIDs(t *testing.T) {
	t.Parallel()
	res := List(
		NewRecord("id", Field{Name: "id", Value: "one"}),
		NewRecord("id", Field{Name: "id", Value: "two words"}),
		NewRecord("id", Field{Name: "id", Value: 3}),
	)
	lines, err := IDs(res)
	if err != nil {
		t.Fatalf("IDs: %v", err)
	}
	nul, err := IDsNull(res)
	if err != nil {
		t.Fatalf("IDsNull: %v", err)
	}
	want := bytes.Split(bytes.TrimSuffix(lines, []byte("\n")), []byte("\n"))
	got := bytes.Split(bytes.TrimSuffix(nul, []byte{0}), []byte{0})
	if len(got) != len(want) {
		t.Fatalf("got %d IDs, want %d", len(got), len(want))
	}
	for i := range want {
		if !bytes.Equal(got[i], want[i]) {
			t.Errorf("ID %d = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestIDsNoIDIsUsageError(t *testing.T) {
	t.Parallel()
	ok := NewRecord("id", Field{Name: "id", Value: "a"})
	noField := NewRecord("", Field{Name: "name", Value: "x"})
	emptyID := NewRecord("id", Field{Name: "id", Value: ""})
	generic, _ := clierr.Lookup(clierr.Usage)
	cases := []struct {
		name string
		res  Result
	}{
		{"list no id field", List(ok, noField)},
		{"list empty id", List(ok, emptyID)},
		{"object no id field", Object(noField)},
		{"object empty id", Object(emptyID)},
	}
	renderers := []struct {
		name string
		fn   func(Result) ([]byte, error)
	}{
		{"IDs", IDs},
		{"IDsNull", IDsNull},
	}
	for _, tc := range cases {
		for _, r := range renderers {
			t.Run(tc.name+"/"+r.name, func(t *testing.T) {
				t.Parallel()
				data, err := r.fn(tc.res)
				if data != nil {
					t.Errorf("data = %q, want nil", data)
				}
				var ce *clierr.Error
				if !errors.As(err, &ce) {
					t.Fatalf("error = %v (%T), want *clierr.Error", err, err)
				}
				if ce.Code != clierr.Usage {
					t.Errorf("Code = %s, want %s", ce.Code, clierr.Usage)
				}
				if ce.Fix == "" || ce.Fix == generic.Fix {
					t.Errorf("Fix = %q, want a specific fix", ce.Fix)
				}
			})
		}
	}
}

func TestIDsBatchErrors(t *testing.T) {
	t.Parallel()
	res := Batch(ItemOutcome{ID: "a", OK: true})
	for _, fn := range []func(Result) ([]byte, error){IDs, IDsNull} {
		data, err := fn(res)
		if err == nil {
			t.Fatal("want an error for a batch result")
		}
		if data != nil {
			t.Errorf("data = %q, want nil", data)
		}
		var ce *clierr.Error
		if errors.As(err, &ce) {
			t.Errorf("batch error is a *clierr.Error, want a plain error")
		}
	}
}
