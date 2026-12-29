package office

import (
	"testing"
)

const utf8BOM = "\ufeff"

func TestOfficeXMLPartsAcceptUTF8ByteOrderMark(t *testing.T) {
	t.Run("check document, workbook, worksheet, shared strings and slides", func(t *testing.T) {
		docx := makeZip(t, map[string]string{
			"word/document.xml": utf8BOM + validDocxXML(),
		})
		if _, err := Check(writeCheckZip(t, docx)); err != nil {
			t.Fatalf("document with leading byte order mark: %v", err)
		}
		xlsx := makeZip(t, map[string]string{
			"xl/workbook.xml": utf8BOM + `<workbook ` + spreadMLNS +
				` xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
				`<sheets><sheet name="Sheet1" r:id="rId1"/></sheets></workbook>`,
			"xl/_rels/workbook.xml.rels": utf8BOM + `<Relationships ` + relsNS + `>` +
				`<Relationship Id="rId1" Target="worksheets/sheet1.xml"/></Relationships>`,
			"xl/sharedStrings.xml": utf8BOM + `<sst ` + spreadMLNS + `><si><t>Real</t></si></sst>`,
			"xl/worksheets/sheet1.xml": utf8BOM + `<worksheet ` + spreadMLNS + `><sheetData>` +
				`<row r="1"><c r="A1" t="s"><v>0</v></c></row></sheetData></worksheet>`,
		})
		report := decodeXlsxCheck(t, xlsx)
		if len(report.Sheets) != 1 || len(report.Sheets[0].FirstRow) != 1 || report.Sheets[0].FirstRow[0] != "Real" {
			t.Fatalf("workbook report = %+v, want first_row [Real]", report.Sheets)
		}
		pptx := makeZip(t, minimalPptxEntriesWithBOM())
		if _, err := Check(writeCheckZip(t, pptx)); err != nil {
			t.Fatalf("presentation with leading byte order mark: %v", err)
		}
	})

	t.Run("byte order mark after the root is rejected", func(t *testing.T) {
		workbook := `<workbook ` + spreadMLNS +
			` xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
			`<sheets><sheet name="Sheet1" r:id="rId1"/></sheets></workbook>`
		rels := `<Relationships ` + relsNS + `><Relationship Id="rId1" Target="worksheets/sheet1.xml"/></Relationships>`
		for name, parts := range map[string]map[string]string{
			"worksheet": {
				"xl/workbook.xml":            workbook,
				"xl/_rels/workbook.xml.rels": rels,
				"xl/worksheets/sheet1.xml":   `<worksheet ` + spreadMLNS + `><sheetData/></worksheet>` + utf8BOM,
			},
			"shared strings": {
				"xl/workbook.xml":            workbook,
				"xl/_rels/workbook.xml.rels": rels,
				"xl/sharedStrings.xml":       `<sst ` + spreadMLNS + `><si><t>Real</t></si></sst>` + utf8BOM,
				"xl/worksheets/sheet1.xml":   `<worksheet ` + spreadMLNS + `><sheetData/></worksheet>`,
			},
		} {
			t.Run(name, func(t *testing.T) {
				if _, err := Check(writeCheckZip(t, makeZip(t, parts))); err == nil {
					t.Fatalf("Check accepted a byte order mark after the root in %s", name)
				}
			})
		}
	})
}

func minimalPptxEntriesWithBOM() map[string]string {
	entries := minimalPptxEntries()
	for name := range entries {
		entries[name] = utf8BOM + entries[name]
	}
	return entries
}
