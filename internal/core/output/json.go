package output

import (
	"bytes"
	"fmt"
)

// JSON returns the --json document for res, ending in one newline: a
// KindList result is a JSON array of its records ("[]\n" when there are
// none), a KindObject result is the record's JSON object. The JSON is
// compact, keeps keys in declared field order and is not HTML-escaped. Any
// other kind returns an error.
//
// A KindRaw result is its document unchanged, plus one newline when it does not end with one;
// an empty one is zero bytes.
func JSON(res Result) ([]byte, error) {
	switch res.Kind {
	case KindRaw:
		return rawDocument(res), nil
	case KindList:
		var buf bytes.Buffer
		buf.WriteByte('[')
		for i, rec := range res.Records {
			if i > 0 {
				buf.WriteByte(',')
			}
			b, err := jsonRecord(rec, i)
			if err != nil {
				return nil, err
			}
			buf.Write(b)
		}
		buf.WriteString("]\n")
		return buf.Bytes(), nil
	case KindObject:
		b, err := jsonObject(res.Object)
		if err != nil {
			return nil, err
		}
		return append(b, '\n'), nil
	default:
		return nil, jsonUnsupported(res.Kind)
	}
}

// NDJSON returns the --ndjson lines for res: one record object per line,
// each ending in a newline. A KindList result with no records returns zero
// bytes; a KindObject result returns exactly one line. A KindRaw result
// returns one line per item, each compacted with the server's key order and
// unknown keys kept (see rawItems). Any other kind returns an error.
func NDJSON(res Result) ([]byte, error) {
	switch res.Kind {
	case KindRaw:
		return rawNDJSON(res)
	case KindList:
		var buf bytes.Buffer
		for i, rec := range res.Records {
			b, err := jsonRecord(rec, i)
			if err != nil {
				return nil, err
			}
			buf.Write(b)
			buf.WriteByte('\n')
		}
		return buf.Bytes(), nil
	case KindObject:
		b, err := jsonObject(res.Object)
		if err != nil {
			return nil, err
		}
		return append(b, '\n'), nil
	default:
		return nil, jsonUnsupported(res.Kind)
	}
}

// jsonRecord encodes the list record at index i, wrapping any error with the
// index. MarshalJSON is called directly so HTML stays unescaped.
func jsonRecord(rec Record, i int) ([]byte, error) {
	b, err := rec.MarshalJSON()
	if err != nil {
		return nil, fmt.Errorf("output: record %d: %w", i, err)
	}
	return b, nil
}

// jsonObject encodes the record of an object result.
func jsonObject(rec Record) ([]byte, error) {
	b, err := rec.MarshalJSON()
	if err != nil {
		return nil, fmt.Errorf("output: object: %w", err)
	}
	return b, nil
}

// jsonUnsupported is the error for a result kind the JSON renderers do not
// handle yet.
func jsonUnsupported(k Kind) error {
	return fmt.Errorf("output: %s results cannot be rendered as JSON yet", k)
}
