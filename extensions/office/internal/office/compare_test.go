package office

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func compareFile(t *testing.T, data []byte) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "source.xlsx")
	if err := os.WriteFile(name, data, 0600); err != nil {
		t.Fatal(err)
	}
	return name
}

func compareRun(t *testing.T, want int, args ...string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Main(append([]string{"compare"}, args...), &stdout, &stderr)
	if code != want {
		t.Fatalf("code %d, want %d: %s", code, want, stderr.String())
	}
	if want != 0 {
		if stdout.Len() != 0 || stderr.Len() == 0 {
			t.Fatal("failure leaked a partial report or omitted the error")
		}
		return stderr.String()
	}
	if stderr.Len() != 0 || !json.Valid(stdout.Bytes()) {
		t.Fatal(stderr.String(), stdout.String())
	}
	return stdout.String()
}

func TestCompareSavedContentAndFormulaCaches(t *testing.T) {
	first := makeMinimalXlsx(t, `<row r="2"><c r="A2" t="s"><v>0</v></c><c r="B2"><f>1+1</f><v>2</v></c><c r="C2"><f>1+1</f><v>2</v></c><c r="D2"><f>1+1</f><v>2</v></c><c r="E2" t="b"><v>1</v></c></row>`, []string{"Private Name"})
	next := makeMinimalXlsx(t, `<row r="2"><c r="A2" t="inlineStr"><is><t>Private Name</t></is></c><c r="B2"><v>2</v></c><c r="C2"><f>2+0</f><v>2</v></c><c r="D2"><f>1+1</f><v>3</v></c><c r="E2" t="str"><v>private value</v></c></row>`, nil)
	old, newer := compareFile(t, first), compareFile(t, next)
	text := compareRun(t, 0, old, newer)
	for _, secret := range []string{"Private Name", "private value", "1+1", "2+0", old, newer} {
		if strings.Contains(text, secret) {
			t.Fatal("default report leaked", secret)
		}
	}
	var result struct {
		Different bool
		Totals    struct{ Changed, Formula, Cache, Value int }
		Changes   []struct{ Cell, Kind string }
	}
	if err := json.Unmarshal([]byte(text), &result); err != nil {
		t.Fatal(err)
	}
	if !result.Different || result.Totals.Changed != 4 || result.Totals.Formula != 2 || result.Totals.Cache != 1 || result.Totals.Value != 1 || len(result.Changes) != 4 {
		t.Fatal(text)
	}
	for i, want := range []string{"B2:formula", "C2:formula", "D2:cache", "E2:value"} {
		got := result.Changes[i]
		if got.Cell+":"+got.Kind != want {
			t.Fatal(got, want)
		}
	}
	for file, original := range map[string][]byte{old: first, newer: next} {
		if raw, err := os.ReadFile(file); err != nil || !bytes.Equal(raw, original) {
			t.Fatal("comparison edited input")
		}
	}
}

func TestComparePagesKeepFullCountsAndRejectReplacedInputs(t *testing.T) {
	old := compareFile(t, makeMinimalXlsx(t, `<row><c><v>1</v></c><c><v>2</v></c></row>`, nil))
	data := makeMinimalXlsx(t, `<row><c><v>3</v></c><c r="C1"><v>5</v></c></row><row r="1048576"><c r="XFD1048576" t="e"><v>#REF!</v></c></row>`, nil)
	updated := compareFile(t, data)
	var first comparison
	if err := json.Unmarshal([]byte(compareRun(t, 0, "--limit", "2", old, updated)), &first); err != nil {
		t.Fatal(err)
	}
	if first.Totals.Changed != 4 || first.Totals.Removed != 1 || first.Totals.Added != 2 || first.NextOffset != 2 || len(first.Revision) != 64 || len(first.Changes) != 2 {
		t.Fatal(first)
	}
	page := []string{old, updated, "--limit", "2", "--offset", "2", "--revision", first.Revision}
	var second comparison
	if err := json.Unmarshal([]byte(compareRun(t, 0, page...)), &second); err != nil {
		t.Fatal(err)
	}
	if second.NextOffset != 0 || second.Totals != first.Totals || second.Changes[0].Cell != "C1" || second.Changes[1].Cell != "XFD1048576" || second.Changes[1].NewType != "error" || second.Changes[1].After != nil {
		t.Fatal(second)
	}
	disclosed := compareRun(t, 0, old, "--values", updated)
	if !strings.Contains(disclosed, "#REF!") || !strings.Contains(disclosed, `"before":`) {
		t.Fatal(disclosed)
	}
	for _, extra := range [][]string{{"--values"}, {"--sheet", "Sheet1"}} {
		compareRun(t, 1, append(page, extra...)...)
	}
	for _, extra := range [][]string{{"--offset", "2"}, {"--limit", "0"}, {"--limit", "101"}, {"--limit", "3", "--limit", "1"}, {"--offset", "-1"}, {"-o", "out.xlsx"}, {"--title", "report"}, {"--values=true", "--values"}} {
		compareRun(t, 2, append([]string{old, updated}, extra...)...)
	}
	compareRun(t, 1, old, updated, "--sheet", "Absent")
	if err := os.WriteFile(updated, makeMinimalXlsx(t, `<row><c><v>4</v></c></row>`, nil), 0600); err != nil {
		t.Fatal(err)
	}
	if got := compareRun(t, 1, page...); !strings.Contains(got, "changed") {
		t.Fatal(got)
	}
}

func TestCompareSheetIdentityIncludingEmptyAndHiddenSheets(t *testing.T) {
	data := func(names ...string) []byte {
		t.Helper()
		var wb, links strings.Builder
		files := map[string]string{}
		for i, name := range names {
			id := string(rune('a' + i))
			vis := ""
			if strings.HasPrefix(name, "*") {
				name = name[1:]
				vis = ` state="veryHidden"`
			}
			wb.WriteString(`<sheet name="` + name + `" r:id="` + id + `"` + vis + `/>`)
			links.WriteString(`<Relationship Id="` + id + `" Target="worksheets/` + id + `.xml"/>`)
			files["xl/worksheets/"+id+".xml"] = `<worksheet xmlns="` + sheetNamespace + `"><sheetData/></worksheet>`
		}
		files["xl/workbook.xml"] = `<workbook xmlns="` + sheetNamespace + `" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets>` + wb.String() + `</sheets></workbook>`
		files["xl/_rels/workbook.xml.rels"] = `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` + links.String() + `</Relationships>`
		return makeZip(t, files)
	}
	old := compareFile(t, data("Budget", "Archive", "Lost"))
	next := compareFile(t, data("Archive", "*Budget", "New"))
	var report comparison
	if err := json.Unmarshal([]byte(compareRun(t, 0, old, next)), &report); err != nil {
		t.Fatal(err)
	}
	if !report.Different || report.Totals.Changed != 0 || len(report.Sheets) != 4 || report.Sheets[0].Name != "Budget" ||
		report.Sheets[0].After.Visibility != "veryHidden" || report.Sheets[0].After.Position != 2 ||
		report.Sheets[2].After != nil || report.Sheets[3].Before != nil {
		t.Fatal(report)
	}
	one := compareRun(t, 0, old, next, "--sheet", "Budget")
	if strings.Contains(one, "Archive") || strings.Contains(one, "Lost") || !strings.Contains(one, "veryHidden") {
		t.Fatal(one)
	}
	compareRun(t, 1, old, compareFile(t, data("Duplicate", "Duplicate")))
}
