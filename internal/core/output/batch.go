package output

import "bytes"

// The field names of a batch item's record, in order. id is the ID.
const (
	batchFieldID    = "id"
	batchFieldOK    = "ok"
	batchFieldError = "error"
)

// BatchFields returns the field names of every record BatchRecords returns, in order, as a new
// slice, so the runner can check --fields for a batch command before it runs.
func BatchFields() []string {
	return []string{batchFieldID, batchFieldOK, batchFieldError}
}

// BatchRecords converts batch item outcomes into records, one per item in the same order, so
// a batch renders through the list renderers and --fields and --jq work unchanged.
//
// Each record has the fields id (the ID), ok and error, in that order, followed by the item's
// own Fields, if any, in their order (a batch command whose items carry more, such as upload's
// asset fields, declares those names itself). error is nil
// for an item that succeeded, and also for a failed item that carries no ItemError. For a
// failed item with an ItemError it is a value that marshals as {"code":"...","message":"..."},
// in that key order and not HTML-escaped, and that a table shows as "CODE: message".
func BatchRecords(items []ItemOutcome) []Record {
	records := make([]Record, len(items))
	for i, it := range items {
		var errValue any
		if !it.OK && it.Error != nil {
			errValue = itemErrorValue{code: it.Error.Code, message: it.Error.Message}
		}
		fields := make([]Field, 0, 3+len(it.Fields))
		fields = append(fields,
			Field{Name: batchFieldID, Value: it.ID},
			Field{Name: batchFieldOK, Value: it.OK},
			Field{Name: batchFieldError, Value: errValue},
		)
		records[i] = NewRecord(batchFieldID, append(fields, it.Fields...)...)
	}
	return records
}

// itemErrorValue is a failed item's error as a record value.
type itemErrorValue struct {
	code, message string
}

// MarshalJSON encodes the error as {"code":"...","message":"..."}, keys in that order, not
// HTML-escaped.
func (v itemErrorValue) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString(`{"code":`)
	if err := encodeCompact(&buf, v.code); err != nil {
		return nil, err
	}
	buf.WriteString(`,"message":`)
	if err := encodeCompact(&buf, v.message); err != nil {
		return nil, err
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// tableText is the error's table cell: "CODE: message".
func (v itemErrorValue) tableText() string {
	return v.code + ": " + v.message
}
