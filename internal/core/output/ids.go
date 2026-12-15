package output

import (
	"bytes"
	"fmt"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// IDs returns the -q rendering of res: each record's ID followed by "\n".
func IDs(res Result) ([]byte, error) {
	return idsRender(res, '\n')
}

// IDsNull returns the -0 rendering of res: each record's ID followed by a NUL byte.
func IDsNull(res Result) ([]byte, error) {
	return idsRender(res, 0)
}

// idsRender writes each record's ID raw, followed by term. A record without
// an ID fails the whole rendering with a USAGE error and no data.
//
// A KindRaw result prints each item's IDField value (see rawIDs).
func idsRender(res Result, term byte) ([]byte, error) {
	var records []Record
	switch res.Kind {
	case KindRaw:
		return rawIDs(res, term)
	case KindList:
		records = res.Records
	case KindObject:
		records = []Record{res.Object}
	default:
		return nil, fmt.Errorf("output: %s results cannot be rendered as IDs yet", res.Kind)
	}
	var buf bytes.Buffer
	for _, r := range records {
		id := r.ID()
		if r.IDField == "" || id == "" {
			return nil, idsNoIDError()
		}
		buf.WriteString(id)
		buf.WriteByte(term)
	}
	return buf.Bytes(), nil
}

// idsNoIDError is the USAGE error for data that has no ID to print.
func idsNoIDError() *clierr.Error {
	e := clierr.New(clierr.Usage, "This command's data has no ID field, so -q and -0 cannot be used.")
	e.Fix = "Use --json or --fields instead."
	return e
}
