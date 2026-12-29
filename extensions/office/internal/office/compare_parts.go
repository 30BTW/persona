package office

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path"
	"strings"
)

type comparisonLimits struct {
	contentBytes int64
	checkLimits
	cells, strings int
}

func compareLimits() comparisonLimits {
	return comparisonLimits{checkLimits: defaultCheckLimits(), cells: maxComparisonCells, strings: 100000, contentBytes: 32 << 20}
}

func openInspectionFile(name string, lim checkLimits) (*os.File, os.FileInfo, error) {
	// Check before opening a named pipe and recheck the open handle.
	check := func(fi os.FileInfo, err error) error {
		if err != nil || !fi.Mode().IsRegular() {
			return errCompare
		}
		if fi.Size() > lim.zipBytes {
			return errCheckLimitExceeded
		}
		return nil
	}
	if err := check(os.Stat(name)); err != nil {
		return nil, nil, err
	}
	f, err := os.Open(name)
	if err != nil {
		return nil, nil, errCompare
	}
	current, err := f.Stat()
	if err := check(current, err); err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, current, nil
}

// sameSnapshot verifies that neither the open file nor the directory entry at
// path changed while the archive was inspected (catching both in-place edits
// and atomic rename replacements).
func sameSnapshot(path string, f *os.File, before os.FileInfo) bool {
	after, err := f.Stat()
	if err != nil || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return false
	}
	named, err := os.Stat(path)
	return err == nil && os.SameFile(before, named)
}

func readComparedBook(name string, opt compareOptions) (comparedBook, error) {
	// XML decoder messages and relationship targets may include private
	// cell text. Only return bounded diagnostics from the command.
	book, err := readLimitedBook(name, opt, compareLimits())
	switch {
	case err == nil:
		return book, nil
	case errors.Is(err, errCheckLimitExceeded):
		return comparedBook{}, errCheckLimitExceeded
	case errors.Is(err, errChangedBooks):
		return comparedBook{}, errChangedBooks
	case errors.Is(err, errFormulaMode):
		return comparedBook{}, errFormulaMode
	default:
		return comparedBook{}, errCompare
	}
}

func readLimitedBook(name string, opt compareOptions, lim comparisonLimits) (comparedBook, error) {
	f, current, err := openInspectionFile(name, lim.checkLimits)
	if err != nil {
		return comparedBook{}, err
	}
	defer f.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, io.NewSectionReader(f, 0, current.Size())); err != nil {
		return comparedBook{}, err
	}
	z, err := zip.NewReader(f, current.Size())
	if err != nil {
		return comparedBook{}, err
	}
	if len(z.File) > lim.zipEntries {
		return comparedBook{}, errCheckLimitExceeded
	}
	r := comparisonReader{files: map[string]*zip.File{}, guard: newCheckGuard(lim.checkLimits), limits: lim}
	for _, member := range z.File {
		if r.files[member.Name] != nil {
			return comparedBook{}, errCompare
		}
		r.files[member.Name] = member
	}
	book := comparedBook{sheets: map[string]*comparedSheet{}, digest: hex.EncodeToString(sum.Sum(nil)), dateBase: "1900"}
	sheets, err := r.directory(&book)
	if err != nil {
		return comparedBook{}, err
	}
	targets, err := r.targets()
	if err != nil {
		return comparedBook{}, err
	}
	if err := r.stringsTable(); err != nil {
		return comparedBook{}, err
	}
	for i, s := range sheets {
		target := targets[s.id]
		if target == "" || r.files[target] == nil {
			return comparedBook{}, errCompare
		}
		if opt.sheet != "" && opt.sheet != s.name {
			continue
		}
		cells, err := r.readCells(target)
		if err != nil {
			return comparedBook{}, err
		}
		book.order = append(book.order, s.name)
		book.sheets[s.name] = &comparedSheet{visibility: s.state, position: i + 1, cells: cells}
	}
	if !sameSnapshot(name, f, current) {
		return comparedBook{}, errChangedBooks
	}
	return book, nil
}

func (r *comparisonReader) directory(book *comparedBook) ([]workbookSheetRef, error) {
	var sheets []workbookSheetRef
	found, properties := false, false
	err := r.walk("xl/workbook.xml", "workbook", func(p partPath, token xml.Token) error {
		t, ok := token.(xml.StartElement)
		if !ok {
			return nil
		}
		switch {
		case p.matches("workbookPr"):
			if properties {
				return errCompare
			}
			properties = true
			switch sheetAttr(t, "date1904") {
			case "", "false", "0":
			case "1", "true":
				book.dateBase = "1904"
			default:
				return errCompare
			}
		case p.matches("sheets"):
			if found {
				return errCompare
			}
			found = true
		case p.matches("sheets", "sheet"):
			if len(sheets) >= r.limits.sheets {
				return errCheckLimitExceeded
			}
			row := workbookSheetRef{name: sheetAttr(t, "name"), state: sheetAttr(t, "state"), id: relIDAttr(t)}
			if strings.TrimSpace(row.name) == "" || excelLen(row.name) > 31 || row.id == "" {
				return errCompare
			}
			switch row.state {
			case "", "visible", "hidden", "veryHidden":
			default:
				return errCompare
			}
			for _, earlier := range sheets {
				if strings.EqualFold(row.name, earlier.name) {
					return errCompare
				}
			}
			sheets = append(sheets, row)
		}
		return nil
	})
	if err == nil && len(sheets) == 0 {
		return nil, errCompare
	}
	return sheets, err
}

func (r *comparisonReader) targets() (map[string]string, error) {
	result := map[string]string{}
	err := r.walk("xl/_rels/workbook.xml.rels", "Relationships", func(p partPath, token xml.Token) error {
		t, ok := token.(xml.StartElement)
		if !ok || !p.matches("Relationship") {
			return nil
		}
		id := sheetAttr(t, "Id")
		if len(result) >= r.limits.zipEntries {
			return errCheckLimitExceeded
		}
		if _, ok := result[id]; id == "" || ok {
			return errCompare
		}
		result[id] = ""
		mode := sheetAttr(t, "TargetMode")
		if mode != "" && mode != "Internal" {
			return nil
		}
		target := strings.ReplaceAll(sheetAttr(t, "Target"), "\\", "/")
		if target == "" || strings.ContainsAny(target, ":?#") {
			return nil
		}
		if strings.HasPrefix(target, "/") {
			target = strings.TrimPrefix(path.Clean(target), "/")
		} else {
			target = path.Clean(path.Join("xl", target))
		}
		if strings.HasPrefix(target, "xl/") {
			result[id] = target
		}
		return nil
	})
	return result, err
}

// Only spreadsheet text contributes to a shared string. Ignore phonetic
// guides and extension metadata even if they contain t or si elements.
func (r *comparisonReader) stringsTable() error {
	const file = "xl/sharedStrings.xml"
	if r.files[file] == nil {
		return nil
	}
	var text strings.Builder
	return r.walk(file, "sst", func(p partPath, tok xml.Token) error {
		switch t := tok.(type) {
		case xml.StartElement:
			if p.matches("si") {
				text.Reset()
			}
		case xml.CharData:
			if p.matches("si", "t") || p.matches("si", "r", "t") {
				if len(t)+text.Len() > 4*maxCellChars {
					return errCheckLimitExceeded
				}
				text.Write(t)
			}
		case xml.EndElement:
			if p.matches("si") {
				if len(r.shared) >= r.limits.strings || excelLen(text.String()) > maxCellChars {
					return errCheckLimitExceeded
				}
				r.shared = append(r.shared, text.String())
			}
		}
		return nil
	})
}
