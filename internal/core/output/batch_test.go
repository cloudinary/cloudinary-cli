package output

import (
	"slices"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

func sampleItems() []ItemOutcome {
	return []ItemOutcome{
		{ID: "item-1", OK: true},
		{ID: "item-2", OK: false, Error: &ItemError{Code: "NOT_FOUND", Message: "Simulated <item> failure."}},
		{ID: "item-3", OK: false}, // failed with no error detail
		{ID: "item-4", OK: true, Error: &ItemError{Code: "API", Message: "ignored"}},
	}
}

func TestBatchFields(t *testing.T) {
	t.Parallel()
	got := BatchFields()
	if want := []string{"id", "ok", "error"}; !slices.Equal(got, want) {
		t.Fatalf("BatchFields() = %v, want %v", got, want)
	}
	got[0] = "changed"
	if BatchFields()[0] != "id" {
		t.Errorf("BatchFields returned a shared slice")
	}
}

func TestBatchRecordsShape(t *testing.T) {
	t.Parallel()
	records := BatchRecords(sampleItems())
	if len(records) != 4 {
		t.Fatalf("%d records, want 4", len(records))
	}
	for i, r := range records {
		if !slices.Equal(r.Names(), BatchFields()) {
			t.Errorf("record %d names = %v, want %v", i, r.Names(), BatchFields())
		}
		if r.IDField != "id" || r.ID() != sampleItems()[i].ID {
			t.Errorf("record %d ID = %q (field %q)", i, r.ID(), r.IDField)
		}
	}
	if got := BatchRecords(nil); len(got) != 0 {
		t.Errorf("BatchRecords(nil) = %v, want empty", got)
	}
}

func TestBatchRecordsRender(t *testing.T) {
	t.Parallel()
	res := List(BatchRecords(sampleItems())...)

	data, err := JSON(res)
	if err != nil {
		t.Fatal(err)
	}
	const wantJSON = `[{"id":"item-1","ok":true,"error":null},` +
		`{"id":"item-2","ok":false,"error":{"code":"NOT_FOUND","message":"Simulated <item> failure."}},` +
		`{"id":"item-3","ok":false,"error":null},` +
		`{"id":"item-4","ok":true,"error":null}]` + "\n"
	if string(data) != wantJSON {
		t.Errorf("JSON:\n got %s\nwant %s", data, wantJSON)
	}

	data, notice, err := Table(res)
	if err != nil || notice != "" {
		t.Fatalf("Table: notice %q, err %v", notice, err)
	}
	const wantTable = "ID      OK     ERROR\n" +
		"item-1  true\n" +
		"item-2  false  NOT_FOUND: Simulated <item> failure.\n" +
		"item-3  false\n" +
		"item-4  true\n"
	if string(data) != wantTable {
		t.Errorf("Table:\n got %q\nwant %q", data, wantTable)
	}

	data, err = IDs(res)
	if err != nil || string(data) != "item-1\nitem-2\nitem-3\nitem-4\n" {
		t.Errorf("IDs = %q, %v", data, err)
	}

	sel, err := SelectFields(res, []string{"error", "id"})
	if err != nil {
		t.Fatal(err)
	}
	data, err = NDJSON(sel)
	const wantNDJSON = `{"error":null,"id":"item-1"}` + "\n" +
		`{"error":{"code":"NOT_FOUND","message":"Simulated <item> failure."},"id":"item-2"}` + "\n" +
		`{"error":null,"id":"item-3"}` + "\n" + `{"error":null,"id":"item-4"}` + "\n"
	if err != nil || string(data) != wantNDJSON {
		t.Errorf("NDJSON with --fields error,id:\n got %q (%v)\nwant %q", data, err, wantNDJSON)
	}
}

// TestBatchErrorCellWrittenOut: a newline or tab in an item's error is written out as text, so
// it neither breaks the row nor reaches the terminal raw.
func TestBatchErrorCellWrittenOut(t *testing.T) {
	t.Parallel()
	got, err := tableCell(itemErrorValue{code: "API", message: "line\none\ttab"})
	if err != nil || got != `API: line\none\ttab` {
		t.Errorf("tableCell = %q, %v", got, err)
	}
}

func TestBatchRecordsExtraFields(t *testing.T) {
	t.Parallel()
	items := []ItemOutcome{
		{ID: "a.png", OK: true, Fields: []Field{{Name: "public_id", Value: "a"}, {Name: "bytes", Value: 12}}},
		{ID: "b.png", OK: false, Error: &ItemError{Code: "API", Message: "Bad file."},
			Fields: []Field{{Name: "public_id", Value: nil}, {Name: "bytes", Value: nil}}},
	}
	records := BatchRecords(items)
	want := []string{"id", "ok", "error", "public_id", "bytes"}
	for i, r := range records {
		if !slices.Equal(r.Names(), want) || r.ID() != items[i].ID {
			t.Errorf("record %d: names %v, ID %q", i, r.Names(), r.ID())
		}
	}
	data, err := NDJSON(List(records...))
	const wantNDJSON = `{"id":"a.png","ok":true,"error":null,"public_id":"a","bytes":12}` + "\n" +
		`{"id":"b.png","ok":false,"error":{"code":"API","message":"Bad file."},"public_id":null,"bytes":null}` + "\n"
	if err != nil || string(data) != wantNDJSON {
		t.Errorf("NDJSON:\n got %q (%v)\nwant %q", data, err, wantNDJSON)
	}
	table, _, err := Table(List(records...))
	const wantTable = "ID     OK     ERROR           PUBLIC_ID  BYTES\n" +
		"a.png  true                   a          12\n" +
		"b.png  false  API: Bad file.\n"
	if err != nil || string(table) != wantTable {
		t.Errorf("Table:\n got %q (%v)\nwant %q", table, err, wantTable)
	}
	// Extra fields are masked like every other string value.
	masked := MapStrings(Batch(items...), func(s string) string {
		if s == "a" {
			return "****"
		}
		return s
	})
	if got := masked.Items[0].Fields[0].Value; got != "****" {
		t.Errorf("masked extra field = %v, want ****", got)
	}
	if items[0].Fields[0].Value != "a" {
		t.Errorf("MapStrings changed its input")
	}
}

// TestBatchStop: a batch carries no stop unless one is set, and MapStrings keeps the stop as it
// is (the runner masks the run's error itself).
func TestBatchStop(t *testing.T) {
	res := Batch(ItemOutcome{ID: "a"})
	if res.Stop != nil {
		t.Errorf("Batch stop %+v", res.Stop)
	}
	stop := clierr.New(clierr.RateLimited, "secret-ish text")
	res.Stop = stop
	got := MapStrings(res, func(string) string { return "****" })
	if got.Stop != stop || stop.Message != "secret-ish text" || got.Items[0].ID != "****" {
		t.Errorf("MapStrings stop %+v, items %+v", got.Stop, got.Items)
	}
}
