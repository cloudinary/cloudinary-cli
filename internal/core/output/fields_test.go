package output

import (
	"errors"
	"reflect"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// fieldsTestRecords returns two fresh error-code records.
func fieldsTestRecords() []Record {
	return []Record{
		NewRecord("code",
			Field{Name: "code", Value: "USAGE"},
			Field{Name: "exit_code", Value: 2},
			Field{Name: "meaning", Value: "Bad arguments"},
			Field{Name: "fix", Value: "Shown per case"},
		),
		NewRecord("code",
			Field{Name: "code", Value: "IO"},
			Field{Name: "exit_code", Value: 10},
			Field{Name: "meaning", Value: "File error"},
			Field{Name: "fix", Value: "Check the path"},
		),
	}
}

func TestSelectFieldsSuccess(t *testing.T) {
	t.Parallel()
	obj := NewRecord("public_id",
		Field{Name: "public_id", Value: "a"},
		Field{Name: "bytes", Value: 10},
		Field{Name: "format", Value: "png"},
	)
	hetero := List(
		NewRecord("id", Field{Name: "id", Value: "a"}, Field{Name: "x", Value: 1}),
		NewRecord("id", Field{Name: "id", Value: "b"}, Field{Name: "y", Value: 2}),
	)
	cases := []struct {
		name  string
		res   Result
		names []string
		want  string
	}{
		{"list subset and reorder", List(fieldsTestRecords()...), []string{"exit_code", "code"},
			`[{"exit_code":2,"code":"USAGE"},{"exit_code":10,"code":"IO"}]` + "\n"},
		{"spaces trimmed", List(fieldsTestRecords()...), []string{"code", " exit_code "},
			`[{"code":"USAGE","exit_code":2},{"code":"IO","exit_code":10}]` + "\n"},
		{"object", Object(obj), []string{"format", "public_id"},
			`{"format":"png","public_id":"a"}` + "\n"},
		{"heterogeneous records get nil", hetero, []string{"id", "y", "x"},
			`[{"id":"a","y":null,"x":1},{"id":"b","y":2,"x":null}]` + "\n"},
		{"no names is a no-op", List(fieldsTestRecords()...), nil,
			`[{"code":"USAGE","exit_code":2,"meaning":"Bad arguments","fix":"Shown per case"},` +
				`{"code":"IO","exit_code":10,"meaning":"File error","fix":"Check the path"}]` + "\n"},
		{"empty list is a no-op", List(), []string{"anything"}, "[]\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := SelectFields(tc.res, tc.names)
			if err != nil {
				t.Fatalf("SelectFields: %v", err)
			}
			b, err := JSON(got)
			if err != nil {
				t.Fatalf("JSON: %v", err)
			}
			if string(b) != tc.want {
				t.Errorf("JSON =\n%s\nwant\n%s", b, tc.want)
			}
		})
	}
}

func TestSelectFieldsErrors(t *testing.T) {
	t.Parallel()
	const valid = "Valid fields: code, exit_code, meaning, fix."
	cases := []struct {
		name    string
		names   []string
		wantMsg string
		wantFix string
	}{
		{"unknown with suggestion", []string{"cod"},
			`Unknown field "cod".`, "Did you mean code? " + valid},
		{"unknown without suggestion", []string{"zzzzzz"},
			`Unknown field "zzzzzz".`, valid},
		{"several unknown", []string{"code", "a", "b"},
			`Unknown fields "a", "b".`, valid},
		{"several unknown with suggestions", []string{"cod", "fixx", "codes"},
			`Unknown fields "cod", "fixx", "codes".`, "Did you mean code, fix? " + valid},
		{"empty name", []string{"code", " "},
			`Unknown field "".`, valid},
		{"duplicate", []string{"code", "exit_code", " code"},
			`Field "code" is listed more than once.`, "List each field once in --fields."},
		{"unknown checked before duplicate", []string{"code", "code", "nope"},
			`Unknown field "nope".`, valid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := SelectFields(List(fieldsTestRecords()...), tc.names)
			var ce *clierr.Error
			if !errors.As(err, &ce) {
				t.Fatalf("err = %v, want *clierr.Error", err)
			}
			if ce.Code != clierr.Usage {
				t.Errorf("Code = %s, want %s", ce.Code, clierr.Usage)
			}
			if ce.Message != tc.wantMsg {
				t.Errorf("Message = %q, want %q", ce.Message, tc.wantMsg)
			}
			if ce.Fix != tc.wantFix {
				t.Errorf("Fix = %q, want %q", ce.Fix, tc.wantFix)
			}
		})
	}
}

func TestSelectFieldsObjectUnknown(t *testing.T) {
	t.Parallel()
	obj := Object(NewRecord("id", Field{Name: "id", Value: "a"}, Field{Name: "bytes", Value: 1}))
	_, err := SelectFields(obj, []string{"byte"})
	var ce *clierr.Error
	if !errors.As(err, &ce) {
		t.Fatalf("err = %v, want *clierr.Error", err)
	}
	if want := "Did you mean bytes? Valid fields: id, bytes."; ce.Fix != want {
		t.Errorf("Fix = %q, want %q", ce.Fix, want)
	}
}

func TestSelectFieldsKeepsMembersAndInput(t *testing.T) {
	t.Parallel()
	in := List(fieldsTestRecords()...)
	in.Outcome = "Listed 2 codes."
	in.Warnings = []string{"w"}
	in.Tips = []string{"t"}
	in.NextActions = []NextAction{{Command: "cld x", Kind: ActionRun}}
	in.DryRun = true
	in.Items = []ItemOutcome{{ID: "i", OK: true}}
	before := List(fieldsTestRecords()...)

	got, err := SelectFields(in, []string{"meaning"})
	if err != nil {
		t.Fatalf("SelectFields: %v", err)
	}
	if !reflect.DeepEqual(in.Records, before.Records) {
		t.Errorf("input records changed: %+v", in.Records)
	}
	if got.Kind != in.Kind || got.Outcome != in.Outcome || got.DryRun != in.DryRun ||
		!reflect.DeepEqual(got.Warnings, in.Warnings) || !reflect.DeepEqual(got.Tips, in.Tips) ||
		!reflect.DeepEqual(got.NextActions, in.NextActions) || !reflect.DeepEqual(got.Items, in.Items) {
		t.Errorf("members not carried over: got %+v", got)
	}
	for i, r := range got.Records {
		if r.IDField != "code" {
			t.Errorf("record %d IDField = %q, want code", i, r.IDField)
		}
		if names := r.Names(); !reflect.DeepEqual(names, []string{"meaning"}) {
			t.Errorf("record %d names = %v", i, names)
		}
	}

	obj := Object(fieldsTestRecords()[0])
	gotObj, err := SelectFields(obj, []string{"fix"})
	if err != nil {
		t.Fatalf("SelectFields object: %v", err)
	}
	if gotObj.Object.IDField != "code" || gotObj.Kind != KindObject {
		t.Errorf("object = %+v", gotObj)
	}
	if !reflect.DeepEqual(obj.Object, fieldsTestRecords()[0]) {
		t.Errorf("input object changed: %+v", obj.Object)
	}
}

func TestSelectFieldsBatchUnchanged(t *testing.T) {
	t.Parallel()
	in := Batch(ItemOutcome{ID: "a", OK: true})
	got, err := SelectFields(in, []string{"nope"})
	if err != nil {
		t.Fatalf("SelectFields: %v", err)
	}
	if !reflect.DeepEqual(got, in) {
		t.Errorf("got %+v, want %+v", got, in)
	}
}

func TestCheckFields(t *testing.T) {
	t.Parallel()
	valid := []string{"code", "exit_code", "meaning", "fix"}
	const validFix = "Valid fields: code, exit_code, meaning, fix."
	for _, names := range [][]string{nil, {}, {"code"}, {"fix", " code "}, {"code", "exit_code", "meaning", "fix"}} {
		if err := CheckFields(names, valid); err != nil {
			t.Errorf("CheckFields(%q) = %v, want nil", names, err)
		}
	}
	cases := []struct {
		name    string
		names   []string
		valid   []string
		wantMsg string
		wantFix string
	}{
		{"unknown", []string{"nope"}, valid, `Unknown field "nope".`, validFix},
		{"unknown with suggestion", []string{"cod"}, valid, `Unknown field "cod".`, "Did you mean code? " + validFix},
		{"empty name", []string{" "}, valid, `Unknown field "".`, validFix},
		{"duplicate after trimming", []string{"code", " code"}, valid,
			`Field "code" is listed more than once.`, "List each field once in --fields."},
		{"unknown before duplicate", []string{"fix", "fix", "zzzzzz"}, valid, `Unknown field "zzzzzz".`, validFix},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := CheckFields(tc.names, tc.valid)
			var ce *clierr.Error
			if !errors.As(err, &ce) {
				t.Fatalf("err = %v, want *clierr.Error", err)
			}
			if ce.Code != clierr.Usage || ce.Message != tc.wantMsg || ce.Fix != tc.wantFix {
				t.Errorf("got %s %q fix %q, want USAGE %q fix %q", ce.Code, ce.Message, ce.Fix, tc.wantMsg, tc.wantFix)
			}
		})
	}
}

// TestCheckFieldsMatchesSelectFields: the same names give the same error from
// both, since SelectFields validates through the same code.
func TestCheckFieldsMatchesSelectFields(t *testing.T) {
	t.Parallel()
	valid := []string{"code", "exit_code", "meaning", "fix"}
	for _, names := range [][]string{{"nope"}, {"cod", "fixx"}, {"code", "code"}, {""}, {"code"}} {
		_, selErr := SelectFields(List(fieldsTestRecords()...), names)
		chkErr := CheckFields(names, valid)
		if !reflect.DeepEqual(selErr, chkErr) {
			t.Errorf("%q: SelectFields error %v, CheckFields error %v", names, selErr, chkErr)
		}
	}
}

// TestDefaultColumns: the declared fields that are not defaults are dropped from every record,
// in record order, keeping fields that are not declared (a batch's id, ok and error, a -f
// field) and the ID; a result of another shape, with Text, or with no defaults is unchanged,
// and the input is not modified.
func TestDefaultColumns(t *testing.T) {
	t.Parallel()
	declared := []string{"code", "exit_code", "meaning", "fix"}
	defaults := []string{"code", "fix"}
	res := List(fieldsTestRecords()...)
	got := DefaultColumns(res, defaults, declared)
	for _, r := range got.Records {
		if !reflect.DeepEqual(r.Names(), []string{"code", "fix"}) || r.IDField != "code" {
			t.Fatalf("records %v", got.Records)
		}
	}
	if len(res.Records[0].Fields) != 4 {
		t.Error("the input was modified")
	}

	// A batch's records: id, ok, error first, then the defaults; an undeclared field is kept.
	batch := List(BatchRecords([]ItemOutcome{{ID: "a", OK: true, Fields: append(fieldsTestRecords()[0].Fields,
		Field{Name: "tags", Value: "x"})}})...)
	got = DefaultColumns(batch, defaults, declared)
	if want := []string{"id", "ok", "error", "code", "fix", "tags"}; !reflect.DeepEqual(got.Records[0].Names(), want) {
		t.Errorf("batch: %v, want %v", got.Records[0].Names(), want)
	}

	// An object with the defaults is trimmed too.
	obj := Object(fieldsTestRecords()[0])
	if got := DefaultColumns(obj, defaults, declared); !reflect.DeepEqual(got.Object.Names(), defaults) {
		t.Errorf("object: %v", got.Object.Names())
	}

	// Unchanged: a record lacking a default (another shape), Text, a raw result, no defaults.
	other := Object(NewRecord("", Field{Name: "url", Value: "https://x"}))
	for name, r := range map[string]Result{
		"other shape": other,
		"text":        {Kind: KindList, Records: fieldsTestRecords(), Text: []byte("t\n")},
		"raw":         {Kind: KindRaw},
	} {
		if got := DefaultColumns(r, defaults, append(declared, "url")); !reflect.DeepEqual(got, r) {
			t.Errorf("%s: changed to %v", name, got)
		}
	}
	if got := DefaultColumns(res, nil, declared); !reflect.DeepEqual(got, res) {
		t.Error("no defaults: changed")
	}
}

// A well-known name that is not a field, but far from it in spelling, is offered the field
// people mean: folder for asset_folder, size for bytes; only when that field is valid.
func TestFieldsUnknownAlias(t *testing.T) {
	valid := []string{"public_id", "asset_folder", "bytes"}
	err := CheckFields([]string{"public_id", "folder"}, valid)
	var ce *clierr.Error
	if !errors.As(err, &ce) || ce.Code != clierr.Usage {
		t.Fatalf("err %v", err)
	}
	if want := "Did you mean asset_folder? Valid fields: public_id, asset_folder, bytes."; ce.Fix != want {
		t.Errorf("fix %q, want %q", ce.Fix, want)
	}
	err = CheckFields([]string{"Size"}, valid)
	if !errors.As(err, &ce) || ce.Fix != "Did you mean bytes? Valid fields: public_id, asset_folder, bytes." {
		t.Errorf("size: %v", err)
	}
	// No asset_folder among the valid fields: no alias offered.
	err = CheckFields([]string{"folder"}, []string{"id", "path"})
	if !errors.As(err, &ce) || ce.Fix != "Valid fields: id, path." {
		t.Errorf("no alias target: %v", err)
	}
}
