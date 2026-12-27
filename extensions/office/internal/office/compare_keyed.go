package office

import (
	"crypto/sha256"
	"fmt"
	"io"
)

type tableState struct {
	Position   int      `json:"position"`
	Visibility string   `json:"visibility"`
	DateSystem string   `json:"date_system"`
	Header     int      `json:"header_row"`
	KeyCells   []string `json:"key_cells"`
	Ignored    int      `json:"cells_above_header"`
	Records    int      `json:"records"`
	Columns    int      `json:"columns"`
}

func (t *savedTable) state(dateSystem string) tableState {
	sheet := t.sheet.state()
	result := tableState{Position: sheet.Position, Visibility: sheet.Visibility, DateSystem: dateSystem,
		Header: t.header, Ignored: t.ignored, Records: len(t.rows), Columns: len(t.columns)}
	for _, col := range t.keys {
		result.KeyCells = append(result.KeyCells, address{t.header, col}.label())
	}
	return result
}

type mappingCounts struct {
	Added   int `json:"added"`
	Removed int `json:"removed"`
	Matched int `json:"matched"`
	Moved   int `json:"moved"`
}

type recordCounts struct {
	mappingCounts
	Edited    int `json:"edited"`
	Unchanged int `json:"unchanged"`
}

type keyPreview struct {
	Type    string `json:"type"`
	Value   string `json:"value"`
	Clipped bool   `json:"clipped,omitempty"`
}

type tableEntry struct {
	Scope      string         `json:"scope"`
	Kind       string         `json:"kind"`
	Record     string         `json:"record,omitempty"`
	BeforeRow  int            `json:"before_row,omitempty"`
	AfterRow   int            `json:"after_row,omitempty"`
	BeforeCell string         `json:"before_cell,omitempty"`
	AfterCell  string         `json:"after_cell,omitempty"`
	OldType    string         `json:"old_type,omitempty"`
	NewType    string         `json:"new_type,omitempty"`
	Key        []keyPreview   `json:"key,omitempty"`
	Header     *comparedValue `json:"header,omitempty"`
	Before     *comparedValue `json:"before,omitempty"`
	After      *comparedValue `json:"after,omitempty"`
}

type tableComparison struct {
	Mode              string        `json:"mode"`
	Sheet             string        `json:"selected_sheet"`
	Revision          string        `json:"revision"`
	Offset            int           `json:"offset"`
	NextOffset        int           `json:"next_offset,omitempty"`
	Different         bool          `json:"different"`
	ContentChanged    bool          `json:"content_changed"`
	LayoutChanged     bool          `json:"layout_changed"`
	DateSystemChanged bool          `json:"date_system_changed"`
	IncludeMoves      bool          `json:"include_moves"`
	Before            tableState    `json:"before"`
	After             tableState    `json:"after"`
	Columns           mappingCounts `json:"columns"`
	Rows              recordCounts  `json:"rows"`
	Totals            changeCounts  `json:"totals"`
	EntryCount        int           `json:"entry_count"`
	Changes           []tableEntry  `json:"changes"`
}

type tableDiff struct {
	before, after *savedTable
	opt           compareOptions
	result        tableComparison
}

// Keep paging independent of private content. Construct previews only
// for the requested page. Even an inserted row spanning many columns is
// split into bounded field entries rather than returned in one object.
func (d *tableDiff) emit(scope, kind string, oldRow, newRow, oldCol, newCol int) {
	out := &d.result
	out.EntryCount++
	if out.EntryCount <= d.opt.offset || len(out.Changes) >= d.opt.limit {
		return
	}
	entry := tableEntry{Scope: scope, Kind: kind, BeforeRow: oldRow, AfterRow: newRow}
	if oldRow != 0 && oldCol != 0 {
		entry.BeforeCell = address{oldRow, oldCol}.label()
	}
	if newRow != 0 && newCol != 0 {
		entry.AfterCell = address{newRow, newCol}.label()
	}
	if scope == "field" {
		switch {
		case oldRow == 0:
			entry.Record = "added"
		case newRow == 0:
			entry.Record = "removed"
		default:
			entry.Record = "matched"
		}
	}
	if scope != "row" {
		a, b := d.before.at(oldRow, oldCol), d.after.at(newRow, newCol)
		entry.OldType, entry.NewType = a.kind, b.kind
		if d.opt.values {
			entry.Before, entry.After = a.details(), b.details()
		}
	}
	if d.opt.values && scope != "column" {
		source, row := d.before, oldRow
		if row == 0 {
			source, row = d.after, newRow
		}
		for _, col := range source.keys {
			cell := source.at(row, col)
			text, clipped := previewText(cell.value)
			entry.Key = append(entry.Key, keyPreview{Type: cell.kind, Value: text, Clipped: clipped})
		}
		if scope == "field" {
			if oldCol != 0 {
				entry.Header = d.before.heading(oldCol).details()
			} else {
				entry.Header = d.after.heading(newCol).details()
			}
		}
	}
	out.Changes = append(out.Changes, entry)
}

func (d *tableDiff) columns() {
	counts := &d.result.Columns
	for _, col := range d.before.columns {
		dest := d.before.corresponding[col]
		if dest == 0 {
			counts.Removed++
			d.emit("column", "removed", d.before.header, 0, col, 0)
			continue
		}
		counts.Matched++
		if dest != col {
			counts.Moved++
			if d.opt.moves {
				d.emit("column", "moved", d.before.header, d.after.header, col, dest)
			}
		}
	}
	for _, col := range d.after.columns {
		if d.after.corresponding[col] == 0 {
			counts.Added++
			d.emit("column", "added", 0, d.after.header, 0, col)
		}
	}
}

func (d *tableDiff) field(oldRow, newRow, oldCol, newCol int) {
	a, b := d.before.at(oldRow, oldCol), d.after.at(newRow, newCol)
	kind := classifyChange(a, b)
	if kind == "" {
		return
	}
	d.result.Totals.record(kind)
	d.emit("field", kind, oldRow, newRow, oldCol, newCol)
}

// Walk saved fields in the original row, then saved fields without an
// original counterpart in the revised row. This visits each cell at most
// twice regardless of the Cartesian product of row and column counts.
func (d *tableDiff) fields(left, right tableRow) {
	for _, col := range left.columns {
		d.field(left.number, right.number, col, d.before.corresponding[col])
	}
	for _, col := range right.columns {
		oldCol := d.after.corresponding[col]
		if d.before.at(left.number, oldCol).kind == "" {
			d.field(left.number, right.number, oldCol, col)
		}
	}
}

func (d *tableDiff) rows() {
	counts := &d.result.Rows
	for _, row := range d.before.rows {
		if row.partner == 0 {
			counts.Removed++
			d.fields(row, tableRow{})
			continue
		}
		counts.Matched++
		dest := d.after.rows[row.partner-1]
		if dest.number != row.number {
			counts.Moved++
			if d.opt.moves {
				d.emit("row", "moved", row.number, dest.number, 0, 0)
			}
		}
		previous := d.result.Totals.Changed
		d.fields(row, dest)
		if d.result.Totals.Changed > previous {
			counts.Edited++
		} else {
			counts.Unchanged++
		}
	}
	for _, row := range d.after.rows {
		if row.partner == 0 {
			counts.Added++
			d.fields(tableRow{}, row)
		}
	}
}

func compareTables(old, newer comparedBook, opt compareOptions) (tableComparison, error) {
	before, err := readTable(old.sheets[opt.sheet], opt.header)
	if err != nil {
		return tableComparison{}, fmt.Errorf("first workbook: %w", err)
	}
	after, err := readTable(newer.sheets[opt.sheet], opt.afterHeader)
	if err != nil {
		return tableComparison{}, fmt.Errorf("second workbook: %w", err)
	}
	if err := alignColumns(before, after, opt.keys); err != nil {
		return tableComparison{}, err
	}
	if err := alignRecords(before, after); err != nil {
		return tableComparison{}, err
	}
	diff := tableDiff{before: before, after: after, opt: opt}
	out := &diff.result
	out.Mode, out.Sheet, out.Offset, out.IncludeMoves = "records", opt.sheet, opt.offset, opt.moves
	out.Before, out.After = before.state(old.dateBase), after.state(newer.dateBase)
	out.Changes = []tableEntry{}
	diff.columns()
	diff.rows()
	out.DateSystemChanged = old.dateBase != newer.dateBase
	out.ContentChanged = out.Totals.Changed != 0 || out.Columns.Added+out.Columns.Removed != 0
	out.LayoutChanged = out.Columns.Moved+out.Rows.Moved != 0 || out.Before.Header != out.After.Header ||
		out.Before.Position != out.After.Position || out.Before.Visibility != out.After.Visibility
	out.Different = out.ContentChanged || out.LayoutChanged || out.DateSystemChanged
	if end := opt.offset + len(out.Changes); end < out.EntryCount {
		out.NextOffset = end
	}
	return *out, nil
}

func compareTableCommand(old, newer comparedBook, opt compareOptions, stdout, stderr io.Writer) int {
	scope := fmt.Sprintf("records-v1/%s/%s/%t/%t/%d/%d/%v/%s", old.digest, newer.digest, opt.values, opt.moves, opt.header, opt.afterHeader, opt.keys, opt.sheet)
	revision := fmt.Sprintf("%x", sha256.Sum256([]byte(scope)))
	if opt.revision != "" && opt.revision != revision {
		fmt.Fprintln(stderr, errChangedBooks)
		return 1
	}
	out, err := compareTables(old, newer, opt)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if opt.offset > 0 && opt.offset >= out.EntryCount {
		fmt.Fprintln(stderr, "offset is past the last table change")
		return 1
	}
	out.Revision = revision
	return printJSON(stdout, stderr, out)
}
