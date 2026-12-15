package output

import (
	"errors"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// textResult is an object result with prepared text, as `cld learn` returns.
func textResult() Result {
	res := Object(NewRecord("",
		Field{Name: "title", Value: "Guide"},
		Field{Name: "rules", Value: []string{"one", "two"}},
	))
	res.Text = []byte("GUIDE\n- one\n- two\n")
	return res
}

func TestTableUsesText(t *testing.T) {
	t.Parallel()
	res := textResult()
	data, notice, err := Table(res)
	if err != nil || notice != "" || string(data) != "GUIDE\n- one\n- two\n" {
		t.Fatalf("Table = %q, %q, %v; want the text", data, notice, err)
	}
	// The bytes are a copy: changing them does not change the result.
	data[0] = 'X'
	if string(res.Text) != "GUIDE\n- one\n- two\n" {
		t.Errorf("Table returned Text itself, not a copy")
	}
	// An empty, non-nil Text prints nothing; a list with Text prints the text, not a table.
	empty := List()
	empty.Text = []byte{}
	if data, notice, err := Table(empty); err != nil || len(data) != 0 || notice != "" {
		t.Errorf("empty Text: Table = %q, %q, %v; want nothing", data, notice, err)
	}
	// Without Text the object renders as field lines, as before.
	res.Text = nil
	data, _, err = Table(res)
	if err != nil || string(data) != "title: Guide\nrules: [\"one\",\"two\"]\n" {
		t.Errorf("no Text: Table = %q, %v", data, err)
	}
}

func TestMachineModesIgnoreText(t *testing.T) {
	t.Parallel()
	res := textResult()
	if data, err := JSON(res); err != nil || string(data) != `{"title":"Guide","rules":["one","two"]}`+"\n" {
		t.Errorf("JSON = %q, %v", data, err)
	}
	if data, err := NDJSON(res); err != nil || string(data) != `{"title":"Guide","rules":["one","two"]}`+"\n" {
		t.Errorf("NDJSON = %q, %v", data, err)
	}
	// The record has no ID: -q is USAGE with its own fix, as for any record without one.
	_, err := IDs(res)
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.Usage || e.Fix == "" {
		t.Errorf("IDs error = %v; want USAGE with a fix", err)
	}
}

func TestSelectFieldsDropsText(t *testing.T) {
	t.Parallel()
	res := textResult()
	same, err := SelectFields(res, nil)
	if err != nil || string(same.Text) != string(res.Text) {
		t.Errorf("no names: Text = %q, %v; want it kept", same.Text, err)
	}
	sel, err := SelectFields(res, []string{"rules"})
	if err != nil {
		t.Fatal(err)
	}
	if sel.Text != nil {
		t.Errorf("--fields kept Text %q", sel.Text)
	}
	if res.Text == nil {
		t.Errorf("SelectFields changed its argument")
	}
	data, _, err := Table(sel)
	if err != nil || string(data) != "rules: [\"one\",\"two\"]\n" {
		t.Errorf("Table after --fields = %q, %v", data, err)
	}
}

func TestMapStringsMapsText(t *testing.T) {
	t.Parallel()
	res := textResult()
	got := MapStrings(res, upper)
	if string(got.Text) != "GUIDE\n- ONE\n- TWO\n" {
		t.Errorf("Text = %q; want it mapped", got.Text)
	}
	if string(res.Text) != "GUIDE\n- one\n- two\n" {
		t.Errorf("MapStrings changed its argument's Text: %q", res.Text)
	}
	if MapStrings(Object(NewRecord("")), strings.ToUpper).Text != nil {
		t.Errorf("a nil Text became non-nil")
	}
}
