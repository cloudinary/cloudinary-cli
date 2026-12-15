package output

import (
	"encoding/json"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/style"
)

// ShortenedTip is the tip a run adds when a table on a terminal had a value shortened to fit.
const ShortenedTip = "Some values were shortened to fit the terminal; add --json or --fields to see them in full."

// TerminalTable says how the default rendering is drawn for a person at a terminal.
type TerminalTable struct {
	// Profile is stdout's style profile. With one that styles nothing (style.Plain, NO_COLOR,
	// CI, TERM=dumb, off a terminal) the rendering is Table's, byte for byte.
	Profile style.Profile
	// Width is the terminal's width in columns; 0 or less means it could not be read, and
	// nothing is shortened.
	Width int
}

// The limits of shortening a table to fit a terminal.
const (
	// minCutWidth is the narrowest a shortened column becomes, its ellipsis included.
	minCutWidth = 8
	// keepWidth is the widest cell that is never shortened: numbers, booleans, short codes.
	keepWidth = 12
)

// TableForTerminal is Table for a person at a terminal whose stdout profile is t.Profile.
// When the profile styles nothing it returns Table's bytes unchanged, with cut false.
// Otherwise:
//
//   - a list's header row is bold, and when the table is wider than t.Width it is shortened
//     to fit, but only if it then fits (fitGrid): cut reports whether any cell was shortened. The data cells are never
//     styled. Columns are aligned by display width (style.Width), so wide characters line
//     up; with the escape sequences removed and nothing shortened, the bytes are Table's for
//     text whose runes are each one column wide.
//   - an object's `field: value` lines are never shortened; each `field:` is bold.
//   - raw documents and results with Text are Table's, unchanged.
func TableForTerminal(res Result, t TerminalTable) (data []byte, notice string, cut bool, err error) {
	p := t.Profile
	if !p.Enabled() || res.Text != nil {
		data, notice, err = Table(res)
		return data, notice, false, err
	}
	switch res.Kind {
	case KindList:
		if len(res.Records) == 0 {
			return nil, NoResults, false, nil
		}
		grid, err := tableGrid(res.Records)
		if err != nil {
			return nil, "", false, err
		}
		if t.Width > 0 {
			cut = fitGrid(grid, idColumn(res.Records[0]), t.Width, ellipsis(p))
		}
		data = alignDisplay(grid)
		header, rest, _ := strings.Cut(string(data), "\n")
		return []byte(p.Bold(header) + "\n" + rest), "", cut, nil
	case KindObject:
		var b strings.Builder
		for _, f := range res.Object.Fields {
			text, err := tableCell(f.Value)
			if err != nil {
				return nil, "", false, err
			}
			b.WriteString(p.Bold(style.Visible(f.Name)+":") + " " + text + "\n")
		}
		return []byte(b.String()), "", false, nil
	}
	data, notice, err = Table(res)
	return data, notice, false, err
}

// ellipsis is the mark that ends a shortened cell: "…" where the profile draws Unicode,
// "..." where it does not.
func ellipsis(p style.Profile) string {
	if p.Unicode {
		return "…"
	}
	return "..."
}

// idColumn is the index of rec's ID field among its fields, or 0 when it has none.
func idColumn(rec Record) int {
	for i, f := range rec.Fields {
		if rec.IDField != "" && f.Name == rec.IDField {
			return i
		}
	}
	return 0
}

// cellWidth is the width of a cell in terminal columns (style.Width): wide East Asian
// characters and emoji count two, combining marks none.
func cellWidth(s string) int { return style.Width(s) }

// alignDisplay is alignGrid for a terminal: each column as wide as its widest cell in display
// columns, two spaces apart, trailing spaces dropped. For cells whose runes are each one
// column wide it is alignGrid's output byte for byte.
func alignDisplay(grid [][]string) []byte {
	if len(grid) == 0 {
		return nil
	}
	widths := make([]int, len(grid[0]))
	for _, row := range grid {
		for c, cell := range row {
			widths[c] = max(widths[c], cellWidth(cell))
		}
	}
	var b strings.Builder
	for _, row := range grid {
		var line strings.Builder
		for c, cell := range row {
			line.WriteString(cell)
			if c < len(row)-1 {
				line.WriteString(strings.Repeat(" ", widths[c]-cellWidth(cell)+2))
			}
		}
		b.WriteString(strings.TrimRight(line.String(), " "))
		b.WriteByte('\n')
	}
	return []byte(b.String())
}

// keepWhole reports whether a cell is never shortened: one of keepWidth columns or fewer, or a
// number or a boolean of any length.
func keepWhole(s string) bool {
	if cellWidth(s) <= keepWidth || s == "true" || s == "false" {
		return true
	}
	var n json.Number
	return json.Unmarshal([]byte(s), &n) == nil
}

// fitGrid shortens the cells of grid (a header row and data rows, aligned two spaces apart)
// so its widest line is at most width columns, and reports whether any cell was shortened.
// The widest shortenable column is narrowed one column at a time until the table fits or no
// column can narrow further. A column never narrows below minCutWidth, nor below its header,
// which names it (for --fields); the ID column (id) is never shortened, nor is a header or any
// cell keepWhole holds. A shortened cell ends with mark. The table is shortened only when it
// then fits: when even every allowed cut leaves it wider than width, nothing is cut, so no
// value is lost for nothing, and the terminal wraps the table.
func fitGrid(grid [][]string, id, width int, mark string) bool {
	cols := len(grid[0])
	limit := make([]int, cols) // each column's width after shortening
	floor := make([]int, cols) // the narrowest each column can get
	for c := 0; c < cols; c++ {
		floor[c] = minCutWidth
		for r, row := range grid {
			w := cellWidth(row[c])
			limit[c] = max(limit[c], w)
			if r == 0 || c == id || keepWhole(row[c]) {
				floor[c] = max(floor[c], w)
			}
		}
	}
	total := func() int {
		t := 2 * (cols - 1)
		for _, w := range limit {
			t += w
		}
		return t
	}
	excess := total() - width
	if excess <= 0 {
		return false
	}
	for excess > 0 {
		widest := -1
		for c := 0; c < cols; c++ {
			if c != id && limit[c] > floor[c] && (widest < 0 || limit[c] >= limit[widest]) {
				widest = c
			}
		}
		if widest < 0 {
			return false // it cannot fit: cut nothing, and the terminal wraps it
		}
		limit[widest]--
		excess--
	}
	cut := false
	for _, row := range grid[1:] {
		for c := range row {
			if c == id || cellWidth(row[c]) <= limit[c] || keepWhole(row[c]) {
				continue
			}
			row[c] = shorten(row[c], limit[c], mark)
			cut = true
		}
	}
	return cut
}

// shorten returns the start of s followed by mark, at most width columns in all. A combining
// sequence is never split (style.Head).
func shorten(s string, width int, mark string) string {
	return style.Head(s, max(width-cellWidth(mark), 0)) + mark
}
