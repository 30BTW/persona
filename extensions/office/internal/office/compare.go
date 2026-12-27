package office

import (
	"cmp"
	"errors"
	"slices"
)

// A stored cell has independent formula and value channels. Spreadsheet
// programs can leave a formula's saved result empty or stale.
type savedCell struct {
	kind, value, formula, key string
	hasValue                  bool
}

type address struct{ row, col int }

func (a address) label() string { return cellRef(a.col-1, a.row-1) }

type comparedSheet struct {
	visibility string
	position   int
	cells      map[address]savedCell
}

type comparedBook struct {
	digest, dateBase string
	order            []string
	sheets           map[string]*comparedSheet
}

type changeCounts struct {
	Changed int `json:"changed"`
	Added   int `json:"added"`
	Removed int `json:"removed"`
	Formula int `json:"formula"`
	Cache   int `json:"cache"`
	Value   int `json:"value"`
}

type comparedValue struct {
	Value   *string `json:"value,omitempty"`
	Formula string  `json:"formula,omitempty"`
	Clipped bool    `json:"clipped,omitempty"`
}

func previewText(text string) (string, bool) {
	const maxChars = 160
	count := 0
	for i := range text {
		if count == maxChars {
			return text[:i], true
		}
		count++
	}
	return text, false
}

func (c savedCell) details() *comparedValue {
	if c.kind == "" {
		return nil
	}
	f, clipped := previewText(c.formula)
	result := &comparedValue{Formula: f, Clipped: clipped}
	if c.hasValue {
		s, cut := previewText(c.value)
		result.Value = &s
		result.Clipped = result.Clipped || cut
	}
	return result
}

type cellChange struct {
	OldType string         `json:"old_type,omitempty"`
	NewType string         `json:"new_type,omitempty"`
	Before  *comparedValue `json:"before,omitempty"`
	After   *comparedValue `json:"after,omitempty"`
	Sheet   string         `json:"sheet"`
	Cell    string         `json:"cell"`
	Kind    string         `json:"kind"`
}

type sheetState struct {
	Position   int    `json:"position"`
	Visibility string `json:"visibility"`
	Cells      int    `json:"cells"`
}

func (s *comparedSheet) state() *sheetState {
	if s == nil {
		return nil
	}
	v := s.visibility
	if v == "" {
		v = "visible"
	}
	return &sheetState{Position: s.position, Visibility: v, Cells: len(s.cells)}
}

type sheetChange struct {
	Before    *sheetState  `json:"before,omitempty"`
	After     *sheetState  `json:"after,omitempty"`
	Different bool         `json:"different"`
	Name      string       `json:"name"`
	Counts    changeCounts `json:"counts"`
}

type comparison struct {
	SelectedSheet string        `json:"selected_sheet,omitempty"`
	BeforeDates   string        `json:"before_date_system"`
	AfterDates    string        `json:"after_date_system"`
	Revision      string        `json:"revision"`
	Offset        int           `json:"offset"`
	NextOffset    int           `json:"next_offset,omitempty"`
	ChangedSheets int           `json:"changed_sheets"`
	Different     bool          `json:"different"`
	Totals        changeCounts  `json:"totals"`
	Sheets        []sheetChange `json:"sheets"`
	Changes       []cellChange  `json:"changes"`
}

type compareOptions struct {
	limit, offset       int
	values              bool
	revision, sheet     string
	keys                []int
	header, afterHeader int
	moves               bool
}

var errCompare = errors.New("cannot compare ambiguous or unsupported workbook content")

func classifyChange(a, b savedCell) string {
	switch {
	case a.kind == "":
		return "added"
	case b.kind == "":
		return "removed"
	case a.formula != b.formula:
		return "formula"
	case a.kind == b.kind && a.hasValue == b.hasValue && a.key == b.key:
		return ""
	case a.formula != "":
		return "cache"
	default:
		return "value"
	}
}

func (s *changeCounts) record(kind string) {
	s.Changed++
	switch kind {
	case "added":
		s.Added++
	case "removed":
		s.Removed++
	case "formula":
		s.Formula++
	case "cache":
		s.Cache++
	case "value":
		s.Value++
	}
}

// The address set is sparse. Comparing A1 with XFD1048576 needs two
// entries and never allocates the intervening rows or columns.
func compareSheet(out *comparison, before, after *comparedSheet, name string, opt compareOptions) {
	summary := sheetChange{Name: name, Before: before.state(), After: after.state()}
	var left, right map[address]savedCell
	if before != nil {
		left = before.cells
	}
	if after != nil {
		right = after.cells
	}
	keys := make([]address, 0, len(left)+len(right))
	for key := range left {
		keys = append(keys, key)
	}
	for key := range right {
		if _, found := left[key]; !found {
			keys = append(keys, key)
		}
	}
	slices.SortFunc(keys, func(a, b address) int { return cmp.Or(cmp.Compare(a.row, b.row), cmp.Compare(a.col, b.col)) })
	for _, key := range keys {
		a, b := left[key], right[key]
		kind := classifyChange(a, b)
		if kind == "" {
			continue
		}
		summary.Counts.record(kind)
		out.Totals.record(kind)
		if out.Totals.Changed > opt.offset && len(out.Changes) < opt.limit {
			row := cellChange{Sheet: name, Cell: key.label(), Kind: kind, OldType: a.kind, NewType: b.kind}
			if opt.values {
				row.Before, row.After = a.details(), b.details()
			}
			out.Changes = append(out.Changes, row)
		}
	}
	summary.Different = summary.Counts.Changed > 0 || summary.Before == nil || summary.After == nil || *summary.Before != *summary.After
	if summary.Different {
		out.ChangedSheets++
	}
	out.Sheets = append(out.Sheets, summary)
}

func compareBooks(old, newer comparedBook, opt compareOptions) comparison {
	out := comparison{Sheets: []sheetChange{}, Changes: []cellChange{}}
	for _, name := range old.order {
		compareSheet(&out, old.sheets[name], newer.sheets[name], name, opt)
	}
	for _, name := range newer.order {
		if old.sheets[name] == nil {
			compareSheet(&out, nil, newer.sheets[name], name, opt)
		}
	}
	out.BeforeDates, out.AfterDates = old.dateBase, newer.dateBase
	out.Different = out.ChangedSheets > 0 || out.BeforeDates != out.AfterDates
	out.SelectedSheet = opt.sheet
	out.Offset = opt.offset
	if end := opt.offset + len(out.Changes); end < out.Totals.Changed {
		out.NextOffset = end
	}
	return out
}
