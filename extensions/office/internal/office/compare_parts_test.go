package office

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func comparisonParts() map[string]string {
	return map[string]string{
		"xl/workbook.xml":            `<workbook xmlns="` + sheetNamespace + `" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="Data" r:id="id1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="id1" Target="worksheets/sheet.xml"/></Relationships>`,
		"xl/worksheets/sheet.xml":    `<worksheet xmlns="` + sheetNamespace + `"><sheetData><row><c t="s"><v>0</v></c></row></sheetData></worksheet>`,
		"xl/sharedStrings.xml":       `<sst xmlns="` + sheetNamespace + `"><si><r><t>North</t></r><rPh><t>omit</t></rPh><r><t> Star</t></r></si></sst>`,
	}
}

func TestCompareReadsWorkbookDateBasisAndRealTextOnly(t *testing.T) {
	parts := comparisonParts()
	old := makeZip(t, parts)
	parts["xl/sharedStrings.xml"] = `<sst xmlns="` + strictSheetNamespace + `" xmlns:x="urn:test"><x:si><x:t>wrong index</x:t></x:si><si><t>North Star</t><extLst><t>wrong</t></extLst></si></sst>`
	parts["xl/worksheets/sheet.xml"] = strings.Replace(parts["xl/worksheets/sheet.xml"], "<row>", `<row><extLst><c><v>100</v></c></extLst>`, 1)
	parts["xl/workbook.xml"] = strings.Replace(parts["xl/workbook.xml"], "<sheets>", `<workbookPr date1904="1"/><sheets>`, 1)
	got := compareResult(t, old, makeZip(t, parts))
	if !got.Different || got.Totals.Changed != 0 || got.ChangedSheets != 0 || got.BeforeDates != "1900" || got.AfterDates != "1904" {
		t.Fatal(got)
	}
}

func TestCompareRejectsAmbiguousPartsAndProtectsPrivateText(t *testing.T) {
	base := compareFile(t, makeZip(t, comparisonParts()))
	const book = "xl/workbook.xml"
	const rels = "xl/_rels/workbook.xml.rels"
	const sheet = "xl/worksheets/sheet.xml"
	for _, tc := range []struct{ part, find, replace string }{
		{book, `name="Data"`, `name="Data" name="private-field"`},
		{book, `name="Data"`, `name="Data" state="invalid"`},
		{book, "<sheets>", `<workbookPr date1904="maybe"/><sheets>`},
		{book, "</sheets>", `<sheet name="DATA" r:id="id1"/></sheets>`},
		{book, "</workbook>", `</workbook><workbook/>`},
		{rels, "</Relationships>", `<Relationship Id="id1" Target="worksheets/sheet.xml"/></Relationships>`},
		{rels, `Id="id1"`, `Id="id1" TargetMode="External"`},
		{rels, "worksheets/sheet.xml", "../private-field.xml"},
		{sheet, `<c t="s">`, `<c t="s" t="n">`},
		{sheet, "<sheetData>", "<sheetData/><sheetData>"},
		{sheet, "</sheetData>", "</sheetData><private-field>"},
	} {
		parts := comparisonParts()
		parts[tc.part] = strings.Replace(parts[tc.part], tc.find, tc.replace, 1)
		message := compareRun(t, 1, base, compareFile(t, makeZip(t, parts)))
		if strings.Contains(message, "private-field") {
			t.Fatal("file contents reached diagnostics")
		}
	}
	var members []part
	for name, data := range comparisonParts() {
		members = append(members, part{name, data})
	}
	members = append(members, part{book, comparisonParts()[book]})
	duplicate, err := pack(members)
	if err != nil {
		t.Fatal(err)
	}
	compareRun(t, 1, base, compareFile(t, duplicate))
	compareRun(t, 1, base, compareFile(t, []byte("broken")))
	compareRun(t, 2, base, "a.docx")
	compareRun(t, 1, base, filepath.Join(t.TempDir(), "missing.xlsx"))
}

func TestCompareSmallFixturesEnforceEveryBudget(t *testing.T) {
	book := compareFile(t, makeZip(t, comparisonParts()))
	for _, set := range []func(*comparisonLimits){
		func(l *comparisonLimits) { l.zipEntries = 1 },
		func(l *comparisonLimits) { l.zipBytes = 4 },
		func(l *comparisonLimits) { l.totalBytes = 200 },
		func(l *comparisonLimits) { l.partBytes = 16 },
		func(l *comparisonLimits) { l.sheets = 0 },
		func(l *comparisonLimits) { l.xmlDepth = 2 },
		func(l *comparisonLimits) { l.cells = 0 },
		func(l *comparisonLimits) { l.strings = 0 },
	} {
		l := compareLimits()
		set(&l)
		if _, err := readLimitedBook(book, compareOptions{}, l); !errors.Is(err, errCheckLimitExceeded) {
			t.Fatalf("budget %+v returned %v", l, err)
		}
	}
}

func TestCompareReadsOfficeGeneratorAndNoOp(t *testing.T) {
	input := []byte("Code,Units\n007,3\n")
	data, err := XlsxFromCSV(input, "Orders", "Orders")
	if err != nil {
		t.Fatal(err)
	}
	old := compareFile(t, data)
	same := compareRun(t, 0, old, old)
	var r comparison
	if err := json.Unmarshal([]byte(same), &r); err != nil || r.Different || len(r.Sheets) != 1 || r.Sheets[0].Before.Cells != 4 {
		t.Fatal(err, r)
	}
	data2, err := XlsxFromCSV(bytes.ReplaceAll(input, []byte("3"), []byte("4")), "Orders", "Orders")
	if err != nil {
		t.Fatal(err)
	}
	newer := compareFile(t, data2)
	changed := compareRun(t, 0, old, newer)
	if !strings.Contains(changed, `"B2"`) || strings.Contains(changed, "007") {
		t.Fatal(changed)
	}
	if text, _ := os.ReadFile(old); !bytes.Equal(text, data) {
		t.Fatal("source changed")
	}
}

func TestCompareCountsReferencedTextAndScopesTheReport(t *testing.T) {
	parts := comparisonParts()
	const name = "xl/worksheets/sheet.xml"
	parts[name] = strings.Replace(parts[name], "</row>", `<c t="s"><v>0</v></c></row>`, 1)
	book := compareFile(t, makeZip(t, parts))
	l := compareLimits()
	l.contentBytes = int64(len("North Star"))
	if _, err := readLimitedBook(book, compareOptions{}, l); !errors.Is(err, errCheckLimitExceeded) {
		t.Fatal("repeated text was not counted", err)
	}
	var out comparison
	raw := compareRun(t, 0, book, book, "--sheet", "Data", "--limit", "1")
	if json.Unmarshal([]byte(raw), &out) != nil || out.SelectedSheet != "Data" || out.Different || len(out.Changes) > 0 {
		t.Fatal(raw)
	}
}

func TestCompareRecognizesFormulaReplacementInGeneratedWorkbooks(t *testing.T) {
	source := func(value string) []byte {
		t.Helper()
		data, err := Xlsx([]byte(`{"sheets":[{"name":"Costs","header":["Fee","Total"],"rows":[[5,`+value+`]]}]}`), "Budget")
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	r := compareResult(t, source(`"=A2*2"`), source("10"), "--values")
	if !r.Different || len(r.Changes) != 1 || r.Totals.Formula != 1 || r.Changes[0].Before.Formula != "A2*2" ||
		*r.Changes[0].Before.Value != "10" || *r.Changes[0].After.Value != "10" {
		t.Fatal(r)
	}
}
