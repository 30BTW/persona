package office

import (
	"archive/zip"
	"encoding/xml"
	"errors"
	"io"
	"strconv"
	"strings"
)

var errFormulaMode = errors.New("shared, array and data-table formulas cannot be compared reliably")

const (
	sheetNamespace       = "http://schemas.openxmlformats.org/spreadsheetml/2006/main"
	strictSheetNamespace = "http://purl.oclc.org/ooxml/spreadsheetml/main"
	maxComparisonCells   = 100000
)

// All XML goes through the same per-member, archive-wide and depth
// budgets as check. Only exact paths from the part's root supply data.
type partPath []xml.Name

func (p partPath) matches(names ...string) bool {
	if len(p) != len(names)+1 {
		return false
	}
	for i, name := range names {
		if p[i+1].Space != p[0].Space || p[i+1].Local != name {
			return false
		}
	}
	return true
}

type comparisonReader struct {
	limits comparisonLimits
	files  map[string]*zip.File
	guard  *checkGuard
	shared []string
	cells  int
}

func (r *comparisonReader) walk(name, root string, visit func(partPath, xml.Token) error) error {
	decoder, closePart, err := r.guard.open(r.files, name)
	if err != nil {
		return err
	}
	defer closePart()
	depth := 0
	var path partPath
	started := false
	for {
		token, err := r.guard.nextToken(decoder, &depth)
		if errors.Is(err, io.EOF) {
			if !started || len(path) != 0 {
				return errCompare
			}
			return nil
		}
		if err != nil {
			return err
		}
		switch t := token.(type) {
		case xml.StartElement:
			if len(path) == 0 {
				if started || t.Name.Local != root {
					return errCompare
				}
				if root == "Relationships" {
					if t.Name.Space != "http://schemas.openxmlformats.org/package/2006/relationships" && t.Name.Space != "http://purl.oclc.org/ooxml/package/relationships" {
						return errCompare
					}
				} else if t.Name.Space != sheetNamespace && t.Name.Space != strictSheetNamespace {
					return errCompare
				}
				started = true
			}
			if len(t.Attr) > 128 {
				return errCheckLimitExceeded
			}
			names := make(map[xml.Name]bool, len(t.Attr))
			for _, a := range t.Attr {
				if names[a.Name] {
					return errCompare
				}
				names[a.Name] = true
			}
			path = append(path, t.Name)
		case xml.CharData:
			if len(path) == 0 && strings.TrimSpace(string(t)) != "" {
				return errCompare
			}
		case xml.Directive:
			return errCompare
		}
		if len(path) > 0 {
			if err := visit(path, token); err != nil {
				return err
			}
		}
		if _, ok := token.(xml.EndElement); ok {
			path = path[:len(path)-1]
		}
	}
}

type cellReader struct {
	address                        address
	typ                            string
	value, formula                 strings.Builder
	haveValue, haveFormula, inline bool
}

func (c *cellReader) saved(shared []string) (savedCell, error) {
	cell := savedCell{value: c.value.String(), kind: c.typ, formula: c.formula.String(), hasValue: c.haveValue || c.inline}
	if c.haveFormula && cell.formula == "" {
		return savedCell{}, errCompare
	}
	if c.inline != (c.typ == "inlineStr") {
		return savedCell{}, errCompare
	}
	switch c.typ {
	case "s":
		i, err := strconv.Atoi(strings.TrimSpace(cell.value))
		if err != nil || i < 0 || i >= len(shared) {
			return savedCell{}, errCompare
		}
		cell.kind = "text"
		cell.value = shared[i]
	case "inlineStr", "str":
		cell.kind = "text"
	case "", "n":
		cell.kind = "number"
	case "b":
		cell.kind = "boolean"
	case "e":
		cell.kind = "error"
	case "d":
		cell.kind = "date"
	default:
		return savedCell{}, errCompare
	}
	if c.typ != "s" && excelLen(cell.value) > maxCellChars || excelLen(cell.formula) > maxFormulaChars {
		return savedCell{}, errCheckLimitExceeded
	}
	if err := cell.normalize(); err != nil {
		return savedCell{}, err
	}
	return cell, nil
}

func (r *comparisonReader) readCells(target string) (map[address]savedCell, error) {
	cells := map[address]savedCell{}
	row, col := 0, 0
	var c cellReader
	data := false
	err := r.walk(target, "worksheet", func(p partPath, tok xml.Token) error {
		switch t := tok.(type) {
		case xml.StartElement:
			switch {
			case len(p) > 5 && (p[:5].matches("sheetData", "row", "c", "f") || p[:5].matches("sheetData", "row", "c", "v")):
				return errCompare
			case p.matches("sheetData"):
				if data {
					return errCompare
				}
				data = true
			case p.matches("sheetData", "row"):
				row++
				col = 0
				if ref := sheetAttr(t, "r"); ref != "" {
					row = parseRowNumber(ref)
				}
				if row < 1 || row > maxRows {
					return errCompare
				}
			case p.matches("sheetData", "row", "c"):
				r.cells++
				if r.cells > r.limits.cells {
					return errCheckLimitExceeded
				}
				col++
				if ref := sheetAttr(t, "r"); ref != "" {
					x, y := parseSheetRef(ref)
					if x == 0 || y != row {
						return errCompare
					}
					col = x
				}
				if col < 1 || col > maxCols {
					return errCompare
				}
				c = cellReader{address: address{row, col}, typ: sheetAttr(t, "t")}
				if _, ok := cells[c.address]; ok {
					return errCompare
				}
			case p.matches("sheetData", "row", "c", "f"):
				if c.haveFormula {
					return errCompare
				}
				if mode := sheetAttr(t, "t"); mode != "" && mode != "normal" {
					return errFormulaMode
				}
				c.haveFormula = true
			case p.matches("sheetData", "row", "c", "v"):
				if c.haveValue || c.inline {
					return errCompare
				}
				c.haveValue = true
			case p.matches("sheetData", "row", "c", "is"):
				if c.haveValue || c.inline {
					return errCompare
				}
				c.inline = true
			}
		case xml.CharData:
			switch {
			case p.matches("sheetData", "row", "c", "f"):
				c.formula.Write(t)
			case p.matches("sheetData", "row", "c", "v"),
				p.matches("sheetData", "row", "c", "is", "t"),
				p.matches("sheetData", "row", "c", "is", "r", "t"):
				c.value.Write(t)
			}
		case xml.EndElement:
			if p.matches("sheetData", "row", "c") {
				cell, err := c.saved(r.shared)
				if err != nil {
					return err
				}
				// Count a shared string at each reference. This bounds equality
				// checks even when most cells point at one long string.
				r.limits.contentBytes -= int64(len(cell.value) + len(cell.formula))
				if r.limits.contentBytes < 0 {
					return errCheckLimitExceeded
				}
				cells[c.address] = cell
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !data {
		return nil, errCompare
	}
	// Empty styled cells do not affect a saved-content comparison.
	for key, cell := range cells {
		if !cell.hasValue && cell.formula == "" {
			delete(cells, key)
		}
	}
	return cells, nil
}
