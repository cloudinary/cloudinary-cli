package output

// MapStrings returns res with f applied to every string value in it, so the runner can mask
// secrets in the values before any renderer pads, quotes or escapes them:
//
//   - record field values, IDs included (the ID is a field value), in Records and Object;
//   - batch items: the ID, the item error's Code and Message, and each extra field's value;
//   - Outcome, Warnings, Tips, and each next action's Command and Description;
//   - Text, as one string, when it is not nil.
//
// A field value is mapped by its dynamic type:
//
//   - string, []string and map[string]string: each string;
//   - []any and map[string]any: each element or map value, recursively;
//   - Record and []Record (nested records): each field value, recursively;
//   - a batch item's error value (from [BatchRecords]): its code and message.
//
// Not mapped: a KindRaw result's Raw, ListKey and IDField, and Next. Raw keeps the server's
// bytes exactly; the masking stream writers mask secrets in it, in every escaped form the
// runner registers. The pages Next returns are not mapped here: the runner maps each one.
//
// Also not mapped: field names, map keys, next-action kinds, IDField, Kind and DryRun, and every
// value of another type, which is kept as is. That includes named string types, pointers,
// structs, json.RawMessage and other []byte, and values with their own MarshalJSON or
// String method: their text is produced only when they are rendered. Numbers, booleans and
// nil are never strings and are kept as is.
//
// res is not modified: every slice and map that may hold a mapped string is a new copy, a nil
// slice or map stays nil, and field order and IDField are kept.
func MapStrings(res Result, f func(string) string) Result {
	out := res
	out.Records = mapRecords(res.Records, f)
	out.Object = mapRecord(res.Object, f)
	if res.Items != nil {
		out.Items = make([]ItemOutcome, len(res.Items))
		for i, it := range res.Items {
			it.ID = f(it.ID)
			if it.Error != nil {
				it.Error = &ItemError{Code: f(it.Error.Code), Message: f(it.Error.Message), Fix: f(it.Error.Fix),
					HTTPStatus: it.Error.HTTPStatus, NotAttempted: it.Error.NotAttempted}
			}
			if it.Fields != nil {
				it.Fields = mapRecord(Record{Fields: it.Fields}, f).Fields
			}
			out.Items[i] = it
		}
	}
	if res.Text != nil {
		out.Text = []byte(f(string(res.Text)))
	}
	out.Outcome = f(res.Outcome)
	out.Warnings = mapStringSlice(res.Warnings, f)
	out.Tips = mapStringSlice(res.Tips, f)
	if res.FieldTips != nil {
		out.FieldTips = make([]FieldTip, len(res.FieldTips))
		for i, t := range res.FieldTips {
			out.FieldTips[i] = FieldTip{Fields: t.Fields, Keep: t.Keep, Shown: f(t.Shown), Lead: f(t.Lead), Rest: f(t.Rest)}
		}
	}
	if res.NextActions != nil {
		out.NextActions = make([]NextAction, len(res.NextActions))
		for i, a := range res.NextActions {
			a.Command, a.Description = f(a.Command), f(a.Description)
			out.NextActions[i] = a
		}
	}
	return out
}

// mapRecord returns a copy of rec with f applied to every field value.
func mapRecord(rec Record, f func(string) string) Record {
	out := Record{IDField: rec.IDField}
	if rec.Fields != nil {
		out.Fields = make([]Field, len(rec.Fields))
		for i, fd := range rec.Fields {
			out.Fields[i] = Field{Name: fd.Name, Value: mapValue(fd.Value, f)}
		}
	}
	return out
}

// mapRecords returns a copy of records with f applied to every field value; nil stays nil.
func mapRecords(records []Record, f func(string) string) []Record {
	if records == nil {
		return nil
	}
	out := make([]Record, len(records))
	for i, r := range records {
		out[i] = mapRecord(r, f)
	}
	return out
}

// mapStringSlice returns a copy of s with f applied to each element; nil stays nil.
func mapStringSlice(s []string, f func(string) string) []string {
	if s == nil {
		return nil
	}
	out := make([]string, len(s))
	for i, v := range s {
		out[i] = f(v)
	}
	return out
}

// mapValue applies f to the strings in v, for the types MapStrings documents; any other
// value is returned as is.
func mapValue(v any, f func(string) string) any {
	switch x := v.(type) {
	case string:
		return f(x)
	case []string:
		return mapStringSlice(x, f)
	case []any:
		if x == nil {
			return x
		}
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = mapValue(e, f)
		}
		return out
	case map[string]string:
		if x == nil {
			return x
		}
		out := make(map[string]string, len(x))
		for k, e := range x {
			out[k] = f(e)
		}
		return out
	case map[string]any:
		if x == nil {
			return x
		}
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = mapValue(e, f)
		}
		return out
	case Record:
		return mapRecord(x, f)
	case []Record:
		return mapRecords(x, f)
	case itemErrorValue:
		return itemErrorValue{code: f(x.code), message: f(x.message)}
	default:
		return v
	}
}
