package office

import (
	"strings"
	"testing"
)

func TestKeyedComparisonRejectsBadFlagsBeforeOpeningFiles(t *testing.T) {
	for _, args := range [][]string{
		{"--key", "A"}, {"--sheet", "Sheet1", "--key", ""}, {"--sheet", "Sheet1", "--key", "A,"},
		{"--sheet", "Sheet1", "--key", "a,A"}, {"--sheet", "Sheet1", "--key", "A:B"},
		{"--sheet", "Sheet1", "--key", "A,B,C,D,E"}, {"--sheet", "Sheet1", "--key", "XFE"},
		{"--sheet", "Sheet1", "--key", "A1"}, {"--sheet", "Sheet1", "--key", "Ａ"},
		{"--sheet", "Sheet1", "--key", "A, B"}, {"--sheet", "Sheet1", "--key", ",A"},
		{"--sheet", "Sheet1", "--moves"}, {"--sheet", "Sheet1", "--header", "3"},
		{"--sheet", "Sheet1", "--after-header", "1"}, {"--sheet", "Sheet1", "--key", "A", "--after-header", "0"},
		{"--sheet", "Sheet1", "--key", "A", "--header", "1048577"}, {"--sheet", "Sheet1", "--key", "A", "--header", "-1"},
		{"--sheet", "Sheet1", "--key", "A", "--key", "B"}, {"--sheet", "Sheet1", "--key", "A", "--moves", "--moves"},
	} {
		if got := compareRun(t, 2, append([]string{"missing.xlsx", "another.xlsx"}, args...)...); !strings.Contains(got, "--key") {
			t.Fatal(args, got)
		}
	}
}

func TestAmbiguousSheetsFailWithoutExposingOneCell(t *testing.T) {
	const header = `<row><c t="str"><v>Private identifier</v></c><c t="str"><v>Hidden notes</v></c></row>`
	const valid = header + `<row><c t="str"><v>Secret key</v></c><c t="str"><v>Secret value</v></c></row>`
	first := tableBook(t, valid)
	for _, tc := range []struct{ rows, diagnostic string }{
		{"", "no headers on row 1"},
		{strings.Replace(valid, "Private identifier", "Hidden notes", 1), "A1 and B1"},
		{strings.Replace(valid, "Private identifier", " ", 1), "text header at A1"},
		{strings.Replace(valid, `<v>Private identifier</v>`, `<f>HiddenFormula()</f><v>Private identifier</v>`, 1), "text header at A1"},
		{strings.Replace(valid, `<c t="str"><v>Private identifier</v></c>`, `<c><v>22</v></c>`, 1), "text header at A1"},
		{valid + `<row><c r="C3" t="str"><v>Secret</v></c></row>`, "field C3 needs a header at C1"},
		{valid + `<row><c r="B3" t="str"><v>Secret</v></c></row>`, "missing key at A3"},
		{valid + `<row><c t="str"><v> </v></c></row>`, "missing key at A3"},
		{valid + `<row><c t="str"><v>Secret key</v></c></row>`, "duplicate record keys on rows 2 and 3"},
		{valid + `<row><c><v>1.00</v></c></row><row><c><v>1e0</v></c></row>`, "duplicate record keys on rows 3 and 4"},
		{valid + `<row><c t="b"><v>1</v></c></row><row><c t="b"><v>true</v></c></row>`, "duplicate record keys on rows 3 and 4"},
		{valid + `<row><c><f>HiddenFormula()</f><v>1</v></c></row>`, "key at A3 must be a constant"},
		{valid + `<row><c t="e"><v>#DIV/0!</v></c></row>`, "key at A3 must be a constant"},
	} {
		other := tableBook(t, tc.rows)
		for _, side := range []string{"first", "second"} {
			a, b := first, other
			if side == "first" {
				a, b = b, a
			}
			text := compareRun(t, 1, a, b, "--sheet", "Sheet1", "--key", "A", "--values")
			if !strings.Contains(text, side+" workbook") || !strings.Contains(text, tc.diagnostic) {
				t.Error(text, tc.diagnostic)
			}
			for _, secret := range []string{"Secret", "Hidden", "Private", "#DIV/0!", a, b} {
				if strings.Contains(text, secret) {
					t.Error("private diagnostic", text)
				}
			}
		}
	}
	renamed := tableBook(t, strings.Replace(valid, "Private identifier", "Other", 1))
	if got := compareRun(t, 1, first, renamed, "--sheet", "Sheet1", "--key", "A"); !strings.Contains(got, "second workbook") || !strings.Contains(got, "A1") {
		t.Fatal(got)
	}
	if got := compareRun(t, 1, first, first, "--sheet", "Sheet1", "--key", "C"); !strings.Contains(got, "C1") {
		t.Fatal(got)
	}
	if got := compareRun(t, 1, first, first, "--sheet", "Other", "--key", "A"); !strings.Contains(got, "worksheet is missing") {
		t.Fatal(got)
	}
}

func TestRecordKeysRetainTypePrecisionComponentBoundariesAndFullStrings(t *testing.T) {
	prefix := strings.Repeat("界", 161)
	data := `<row><c t="str"><v>Key</v></c><c t="str"><v>Second</v></c><c t="str"><v>Note</v></c></row>
<row><c t="str"><v>1</v></c><c><v>1</v></c></row>
<row><c><v>1</v></c><c><v>1</v></c></row>
<row><c t="b"><v>1</v></c><c><v>1</v></c></row>
<row><c><v>9007199254740992</v></c><c><v>1</v></c></row>
<row><c><v>9007199254740993</v></c><c><v>1</v></c></row>
<row><c t="str"><v>alpha|b</v></c><c t="str"><v>c</v></c></row>
<row><c t="str"><v>alpha</v></c><c t="str"><v>b|c</v></c></row>
<row><c t="str"><v>` + prefix + `a</v></c><c><v>1</v></c></row>
<row><c t="str"><v>` + prefix + `b</v></c><c><v>1</v></c><c><v>1</v></c></row>`
	other := strings.Replace(data, `<c><v>1</v></c></row>`, `<c><v>1.000</v></c></row>`, 1)
	other = other[:strings.LastIndex(other, `<c><v>1`)] + `<c><v>2</v></c></row>`
	got, text := compareRecords(t, tableBook(t, data), tableBook(t, other), "A,B", "--values")
	if got.Rows.Matched != 9 || got.Rows.Unchanged != 8 || got.Rows.Edited != 1 || got.Changes[0].BeforeCell != "C10" ||
		!got.Changes[0].Key[0].Clipped || len([]rune(got.Changes[0].Key[0].Value)) != 160 || strings.Contains(text, prefix) {
		t.Fatal(text)
	}
}

func TestTableKeyEditRemovesAndAddsInsteadOfGuessing(t *testing.T) {
	first := tableBook(t, previousTable)
	other := tableBook(t, strings.Replace(previousTable, "private-order", "another-order", 1))
	got, text := compareRecords(t, first, other, "A,B", "--values")
	if got.Rows.Added != 1 || got.Rows.Removed != 1 || got.Rows.Matched != 1 || got.Rows.Unchanged != 1 || got.Rows.Edited != 0 ||
		got.Totals.Added != 3 || got.Totals.Removed != 3 || got.Changes[0].Key[0].Value != "private-order" || got.Changes[3].Key[0].Value != "another-order" {
		t.Fatal(text)
	}
}

func TestTableHeaderOnlyStillReportsLayoutVisibilityAndDateSystem(t *testing.T) {
	sheet := func(pos int, vis string, cols ...string) *comparedSheet {
		s := &comparedSheet{position: pos, visibility: vis, cells: map[address]savedCell{}}
		for i, name := range cols {
			s.cells[address{1, i + 1}] = savedCell{kind: "text", value: name, key: name, hasValue: true}
		}
		return s
	}
	old := comparedBook{dateBase: "1900", sheets: map[string]*comparedSheet{"Table": sheet(1, "visible", "Key", "Empty")}}
	next := comparedBook{dateBase: "1904", sheets: map[string]*comparedSheet{"Table": sheet(2, "hidden", "Key", "Empty")}}
	opt := compareOptions{sheet: "Table", keys: []int{1}, header: 1, afterHeader: 1, limit: 20}
	got, err := compareTables(old, next, opt)
	if err != nil || !got.Different || !got.LayoutChanged || !got.DateSystemChanged || got.ContentChanged ||
		got.EntryCount != 0 || got.Rows.Matched != 0 || got.After.Visibility != "hidden" || got.Before.Position != 1 {
		t.Fatal(err, got)
	}
	next.dateBase = old.dateBase
	next.sheets["Table"] = sheet(1, "visible", "Key", "Renamed")
	got, err = compareTables(old, next, opt)
	if err != nil || !got.Different || got.LayoutChanged || !got.ContentChanged || got.DateSystemChanged ||
		got.Columns.Removed != 1 || got.Columns.Added != 1 || got.EntryCount != 2 || got.Totals.Changed != 0 {
		t.Fatal(err, got)
	}
	same, err := compareTables(old, old, opt)
	if err != nil || same.Different || same.EntryCount != 0 || same.Changes == nil {
		t.Fatal(same, err)
	}
}

func TestTableAboveHeaderIsCountedButDoesNotChangeARecord(t *testing.T) {
	first := tableBook(t, `<row><c t="str"><v>Private cover</v></c></row>`+previousTable)
	second := tableBook(t, `<row><c><v>7</v></c><c><v>2</v></c></row>`+previousTable)
	got, raw := compareRecords(t, first, second, "A,B", "--header", "2", "--values")
	if got.Different || got.Before.Ignored != 1 || got.After.Ignored != 2 || got.Rows.Matched != 2 || strings.Contains(raw, "Private cover") {
		t.Fatal(raw)
	}
}
