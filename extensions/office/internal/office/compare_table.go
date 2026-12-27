package office

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

const maxTableKey = 4

// Keep typed components separate. Joining with a delimiter would conflate
// a delimiter inside a cell with a boundary between two key columns.
type recordKey struct {
	// Values refer to strings already held by the bounded workbook reader.
	// Keep one type tag per component instead of another string per column.
	values [maxTableKey]string
	types  [maxTableKey]byte
}

type tableRow struct {
	number  int
	columns []int
	partner int // One-based index into the other table. Zero means absent.
}

type savedTable struct {
	sheet           *comparedSheet
	header, ignored int
	byName          map[string]int
	columns         []int
	corresponding   map[int]int
	keys            []int
	rows            []tableRow
}

func (t *savedTable) at(row, col int) savedCell {
	return t.sheet.cells[address{row: row, col: col}]
}

func (t *savedTable) heading(col int) savedCell {
	return t.at(t.header, col)
}

// Retain physical row order for repeatable diagnostics and pages. The
// addresses can be very far apart. Only saved cells occupy index space.
func readTable(sheet *comparedSheet, header int) (*savedTable, error) {
	if sheet == nil {
		return nil, fmt.Errorf("the selected worksheet is missing")
	}
	t := &savedTable{sheet: sheet, header: header, byName: map[string]int{}, corresponding: map[int]int{}}
	fields := make([]address, 0, len(sheet.cells))
	for a := range sheet.cells {
		switch {
		case a.row < header:
			t.ignored++
		case a.row == header:
			t.columns = append(t.columns, a.col)
		default:
			fields = append(fields, a)
		}
	}
	if len(t.columns) == 0 {
		return nil, fmt.Errorf("no headers on row %d", header)
	}
	slices.Sort(t.columns)
	for _, col := range t.columns {
		cell := t.heading(col)
		if cell.kind != "text" || !cell.hasValue || cell.formula != "" || strings.TrimSpace(cell.value) == "" {
			return nil, fmt.Errorf("expected a nonblank text header at %s", address{header, col}.label())
		}
		if first, ok := t.byName[cell.value]; ok {
			return nil, fmt.Errorf("duplicate headers at %s and %s", address{header, first}.label(), address{header, col}.label())
		}
		t.byName[cell.value] = col
	}
	slices.SortFunc(fields, func(a, b address) int {
		return cmp.Or(cmp.Compare(a.row, b.row), cmp.Compare(a.col, b.col))
	})
	// Share a sparse column buffer across rows, including sheets with
	// many single-cell records. No per-row maps or padded cells.
	cols := make([]int, len(fields))
	for i, a := range fields {
		if t.heading(a.col).kind == "" {
			return nil, fmt.Errorf("field %s needs a header at %s", a.label(), address{header, a.col}.label())
		}
		cols[i] = a.col
	}
	for i := 0; i < len(fields); {
		end := i + 1
		for end < len(fields) && fields[end].row == fields[i].row {
			end++
		}
		t.rows = append(t.rows, tableRow{number: fields[i].row, columns: cols[i:end:end]})
		i = end
	}
	return t, nil
}

func alignColumns(before, after *savedTable, keys []int) error {
	for _, col := range before.columns {
		if other, ok := after.byName[before.heading(col).value]; ok {
			before.corresponding[col] = other
			after.corresponding[other] = col
		}
	}
	for _, col := range keys {
		ref := address{before.header, col}.label()
		if before.heading(col).kind == "" {
			return fmt.Errorf("first workbook: no key header at %s", ref)
		}
		other := before.corresponding[col]
		if other == 0 {
			return fmt.Errorf("second workbook: no header matching the first workbook's key at %s", ref)
		}
		before.keys = append(before.keys, col)
		after.keys = append(after.keys, other)
	}
	return nil
}

func (t *savedTable) identity(row int) (recordKey, error) {
	var key recordKey
	for i, col := range t.keys {
		cell := t.at(row, col)
		if !cell.hasValue || strings.TrimSpace(cell.value) == "" {
			return recordKey{}, fmt.Errorf("missing key at %s", address{row, col}.label())
		}
		switch cell.kind {
		case "text":
			key.types[i] = 't'
		case "number":
			key.types[i] = 'n'
		case "date":
			key.types[i] = 'd'
		case "boolean":
			key.types[i] = 'b'
		}
		if cell.formula != "" || key.types[i] == 0 {
			return recordKey{}, fmt.Errorf("key at %s must be a constant without a saved error", address{row, col}.label())
		}
		key.values[i] = cell.key
	}
	return key, nil
}

// One lookup per record, including unmatched additions. Validate both
// sides completely before emitting a single change or a private value.
func alignRecords(before, after *savedTable) error {
	type pair struct{ firstIndex, secondRow int }
	seen := make(map[recordKey]pair, len(before.rows))
	for i, row := range before.rows {
		key, err := before.identity(row.number)
		if err != nil {
			return fmt.Errorf("first workbook: %w", err)
		}
		if prev, ok := seen[key]; ok {
			return fmt.Errorf("first workbook: duplicate record keys on rows %d and %d", before.rows[prev.firstIndex-1].number, row.number)
		}
		seen[key] = pair{firstIndex: i + 1}
	}
	for i, row := range after.rows {
		key, err := after.identity(row.number)
		if err != nil {
			return fmt.Errorf("second workbook: %w", err)
		}
		previous := seen[key]
		if previous.secondRow != 0 {
			return fmt.Errorf("second workbook: duplicate record keys on rows %d and %d", previous.secondRow, row.number)
		}
		previous.secondRow = row.number
		seen[key] = previous
		if previous.firstIndex != 0 {
			original := &before.rows[previous.firstIndex-1]
			original.partner = i + 1
			after.rows[i].partner = previous.firstIndex
		}
	}
	return nil
}
