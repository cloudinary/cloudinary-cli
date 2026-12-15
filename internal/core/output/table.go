package output

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/style"
)

// NoResults is the notice for stderr when a list has no records.
const NoResults = "No results."

// Table returns the default (human) rendering of res and a notice for stderr.
// KindList with records: a header row and one row per record; notice "".
// KindList with no records: no data (zero bytes) and notice NoResults.
// KindObject: `field: value` lines, one per field in declared order; notice "".
// KindRaw: no table; the document unchanged, as JSON prints it; notice "".
// A result with Text (not nil), of any kind, renders as a copy of Text; notice "".
// The output has no colour and does not depend on the terminal.
func Table(res Result) (data []byte, notice string, err error) {
	if res.Text != nil {
		return append([]byte{}, res.Text...), "", nil
	}
	switch res.Kind {
	case KindRaw:
		return rawDocument(res), "", nil
	case KindList:
		if len(res.Records) == 0 {
			return nil, NoResults, nil
		}
		data, err = tableList(res.Records)
		return data, "", err
	case KindObject:
		data, err = tableObject(res.Object)
		return data, "", err
	default:
		return nil, "", fmt.Errorf("output: %s results cannot be rendered as a table yet", res.Kind)
	}
}

// tableList renders records as an aligned table whose columns are the first
// record's field names. Trailing spaces on each line are dropped, so padding
// after an empty last cell never shows.
func tableList(records []Record) ([]byte, error) {
	grid, err := tableGrid(records)
	if err != nil {
		return nil, err
	}
	return alignGrid(grid), nil
}

// tableGrid returns the cells of the table of records: the header row (the
// first record's field names, upper-cased) and then one row per record.
func tableGrid(records []Record) ([][]string, error) {
	columns := records[0].Names()
	header := make([]string, len(columns))
	for i, c := range columns {
		header[i] = style.Visible(strings.ToUpper(c))
	}
	grid := make([][]string, 0, len(records)+1)
	grid = append(grid, header)
	for _, rec := range records {
		cells := make([]string, len(columns))
		for i, c := range columns {
			v, _ := rec.Get(c)
			text, err := tableCell(v)
			if err != nil {
				return nil, fmt.Errorf("output: field %q: %w", c, err)
			}
			cells[i] = text
		}
		grid = append(grid, cells)
	}
	return grid, nil
}

// alignGrid aligns the rows of grid in columns two spaces apart, each column
// as wide as its widest cell in runes, and drops trailing spaces on each line.
func alignGrid(grid [][]string) []byte {
	var raw bytes.Buffer
	tw := tabwriter.NewWriter(&raw, 0, 8, 2, ' ', 0)
	for _, row := range grid {
		// Writes to a tabwriter over a bytes.Buffer cannot fail.
		_, _ = tw.Write([]byte(strings.Join(row, "\t") + "\n"))
	}
	_ = tw.Flush()

	lines := strings.SplitAfter(raw.String(), "\n")
	var out bytes.Buffer
	for _, line := range lines {
		if line == "" {
			continue
		}
		out.WriteString(strings.TrimRight(strings.TrimSuffix(line, "\n"), " "))
		out.WriteByte('\n')
	}
	return out.Bytes()
}

// tableObject renders rec as `field: value` lines in declared order.
func tableObject(rec Record) ([]byte, error) {
	var buf bytes.Buffer
	for _, f := range rec.Fields {
		text, err := tableCell(f.Value)
		if err != nil {
			return nil, fmt.Errorf("output: field %q: %w", f.Name, err)
		}
		buf.WriteString(style.Visible(f.Name) + ": " + text + "\n")
	}
	return buf.Bytes(), nil
}

// tableTexter is a value with its own table cell text, such as a batch item's
// error.
type tableTexter interface {
	tableText() string
}

// tableCell returns v as one line of text: a string as is, nil as "", a
// tableTexter as its tableText, any other value as compact JSON that is not
// HTML-escaped. Control characters (newlines and tabs included) are written out
// as text (style.Visible), so a value from the server or a file name can neither
// break a row nor drive the terminal.
func tableCell(v any) (string, error) {
	switch s := v.(type) {
	case nil:
		return "", nil
	case string:
		return style.Visible(s), nil
	case tableTexter:
		return style.Visible(s.tableText()), nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return style.Visible(strings.TrimSuffix(buf.String(), "\n")), nil
}
