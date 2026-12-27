package office

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func tableBook(t *testing.T, rows string) string {
	t.Helper()
	return compareFile(t, makeMinimalXlsx(t, rows, nil))
}

func compareRecords(t *testing.T, left, right, key string, extra ...string) (tableComparison, string) {
	t.Helper()
	args := []string{left, right, "--sheet", "Sheet1", "--key", key}
	raw := compareRun(t, 0, append(args, extra...)...)
	var result tableComparison
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	return result, raw
}

const previousTable = `<row><c t="str"><v>Order reference</v></c><c t="str"><v>Line ID</v></c><c t="str"><v>Price</v></c></row>
<row><c t="str"><v>private-order</v></c><c><v>1</v></c><c><v>12345</v></c></row>
<row><c t="str"><v>private-order</v></c><c><v>2.0</v></c><c><v>800</v></c></row>`

const sortedTable = `<row><c t="str"><v>Price</v></c><c t="str"><v>Order reference</v></c><c t="str"><v>Line ID</v></c></row>
<row><c><v>800</v></c><c t="str"><v>private-order</v></c><c><v>2e0</v></c></row>
<row><c><v>12345</v></c><c t="str"><v>private-order</v></c><c><v>1.00</v></c></row>`

func TestKeyedSortingAndReorderedFieldsAreLayoutOnly(t *testing.T) {
	before, after := tableBook(t, previousTable), tableBook(t, sortedTable)
	result, raw := compareRecords(t, before, after, "A,B")
	if result.Mode != "records" || !result.Different || result.ContentChanged || !result.LayoutChanged || result.DateSystemChanged ||
		result.Totals.Changed != 0 || result.Rows.Matched != 2 || result.Rows.Moved != 2 || result.Rows.Unchanged != 2 ||
		result.Columns.Matched != 3 || result.Columns.Moved != 3 || result.EntryCount != 0 || len(result.Changes) != 0 {
		t.Fatal(raw)
	}
	if !slices.Equal(result.Before.KeyCells, []string{"A1", "B1"}) || !slices.Equal(result.After.KeyCells, []string{"B1", "C1"}) {
		t.Fatal(raw)
	}
	detail, text := compareRecords(t, before, after, "a,b", "--moves")
	if detail.EntryCount != 5 || len(detail.Changes) != 5 || detail.Revision == result.Revision {
		t.Fatal(text)
	}
	for _, s := range []string{"private-order", "Price", "Order reference", "Line ID", `"12345"`, before, after} {
		if strings.Contains(raw, s) || strings.Contains(text, s) {
			t.Fatal("exposed table content", s)
		}
	}
	for i, row := range detail.Changes {
		if row.Kind != "moved" || (i < 3 && row.Scope != "column") || (i >= 3 && row.Scope != "row") {
			t.Fatal(row)
		}
	}
	if detail.Changes[0].BeforeCell != "A1" || detail.Changes[0].AfterCell != "B1" || detail.Changes[3].BeforeRow != 2 || detail.Changes[3].AfterRow != 3 {
		t.Fatal(text)
	}
	// Coordinate comparison remains available and intentionally sees
	// differences at the original addresses.
	var basic comparison
	if err := json.Unmarshal([]byte(compareRun(t, 0, before, after)), &basic); err != nil || basic.Totals.Changed == 0 {
		t.Fatal(basic, err)
	}
}

func TestMovedEditedRowStillReportsBothCoordinates(t *testing.T) {
	before := tableBook(t, previousTable)
	after := tableBook(t, strings.Replace(sortedTable, "12345", "12347", 1))
	hidden, raw := compareRecords(t, before, after, "A,B")
	if hidden.Totals.Value != 1 || hidden.Rows.Edited != 1 || hidden.Rows.Unchanged != 1 || hidden.Rows.Moved != 2 ||
		hidden.EntryCount != 1 || len(hidden.Changes) != 1 || !hidden.ContentChanged || !hidden.LayoutChanged {
		t.Fatal(raw)
	}
	item := hidden.Changes[0]
	if item.Scope != "field" || item.Kind != "value" || item.BeforeCell != "C2" || item.AfterCell != "A3" || item.Record != "matched" ||
		item.BeforeRow != 2 || item.AfterRow != 3 || item.Before != nil || item.After != nil || len(item.Key) != 0 || item.Header != nil {
		t.Fatal(item)
	}
	for _, s := range []string{"private-order", "Order reference", "Price", `"12345"`, `"12347"`} {
		if strings.Contains(raw, s) {
			t.Fatal("exposed saved content", s)
		}
	}
	visible, text := compareRecords(t, before, after, "A,B", "--values")
	field := visible.Changes[0]
	if visible.Revision == hidden.Revision || len(field.Key) != 2 || field.Key[0].Type != "text" || field.Key[0].Value != "private-order" ||
		field.Key[1].Type != "number" || field.Key[1].Value != "1" || field.Header == nil || *field.Header.Value != "Price" ||
		*field.Before.Value != "12345" || *field.After.Value != "12347" {
		t.Fatal(text)
	}
}

func TestRecordCoverageIncludesSchemaAndSparseAddedFields(t *testing.T) {
	left := tableBook(t, `<row><c t="str"><v>Cover text</v></c></row>
<row r="3"><c t="str"><v>Code</v></c><c t="str"><v>Retired</v></c><c t="str"><v>Units</v></c></row>
<row><c t="str"><v>First</v></c><c><v>7</v></c></row>
<row><c t="str"><v>Removed</v></c><c r="C5"><v>2</v></c></row>`)
	right := tableBook(t, `<row><c t="str"><v>Revised title</v></c></row>
<row><c t="str"><v>Code</v></c><c t="str"><v>Units</v></c><c r="XFD2" t="str"><v>Extra</v></c></row>
<row><c t="str"><v>First</v></c><c><v>8</v></c><c r="XFD3"><v>9</v></c></row>
<row r="1048576"><c t="str"><v>New</v></c><c r="XFD1048576"><v>13</v></c></row>`)
	report, raw := compareRecords(t, left, right, "A", "--header", "3", "--after-header", "2")
	if report.Rows.Added != 1 || report.Rows.Removed != 1 || report.Rows.Matched != 1 || report.Rows.Edited != 1 ||
		report.Columns.Added != 1 || report.Columns.Removed != 1 || report.Columns.Moved != 1 ||
		report.Before.Ignored != 1 || report.After.Ignored != 1 || report.Before.Records != 2 || report.After.Columns != 3 ||
		report.Totals.Changed != 7 || report.Totals.Added != 4 || report.Totals.Removed != 3 || report.EntryCount != 9 {
		t.Fatal(raw)
	}
	var seen []string
	for _, e := range report.Changes {
		seen = append(seen, fmt.Sprintf("%s/%s/%s/%s/%s", e.Scope, e.Kind, e.Record, e.BeforeCell, e.AfterCell))
	}
	want := []string{
		"column/removed//B3/", "column/added///XFD2",
		"field/removed/matched/B4/", "field/added/matched/C4/B3", "field/added/matched//XFD3",
		"field/removed/removed/A5/", "field/removed/removed/C5/",
		"field/added/added//A1048576", "field/added/added//XFD1048576",
	}
	if !slices.Equal(seen, want) {
		t.Fatal(seen)
	}
}

func TestTableComparisonPagesBindInputsAndOrderWithoutLeakingContents(t *testing.T) {
	before := tableBook(t, previousTable)
	after := tableBook(t, strings.Replace(sortedTable, "12345", "12347", 1))
	full, _ := compareRecords(t, before, after, "A,B", "--moves")
	var sequence []string
	offset := 0
	for pass := 0; pass < 4; pass++ {
		args := []string{"--moves", "--limit", "2"}
		if offset > 0 {
			args = append(args, "--offset", strconv.Itoa(offset), "--revision", full.Revision)
		}
		page, raw := compareRecords(t, before, after, "A,B", args...)
		if page.EntryCount != 6 || page.Totals != full.Totals || page.Rows != full.Rows || page.Columns != full.Columns || page.Offset != offset || len(page.Changes) != 2 ||
			page.Revision != full.Revision || strings.Contains(raw, "private-order") {
			t.Fatal(raw)
		}
		for _, e := range page.Changes {
			sequence = append(sequence, e.Kind)
		}
		offset = page.NextOffset
		if offset == 0 {
			break
		}
	}
	if !slices.Equal(sequence, []string{"moved", "moved", "moved", "moved", "value", "moved"}) {
		t.Fatal(sequence)
	}
	page := []string{"--offset", "2", "--revision", full.Revision}
	for _, different := range [][]string{
		{"--key", "B,A", "--moves"}, {"--key", "B", "--moves"}, {"--key", "A,B"}, {"--key", "A,B", "--moves", "--values"},
		{"--key", "A,B", "--moves", "--header", "2"}, {"--key", "A,B", "--moves", "--after-header", "2"}, {},
	} {
		args := append([]string{before, after, "--sheet", "Sheet1"}, different...)
		if got := compareRun(t, 1, append(args, page...)...); !strings.Contains(got, "changed") {
			t.Fatal(different, got)
		}
	}
	args := []string{before, after, "--sheet", "Sheet1", "--key", "A,B", "--moves"}
	compareRun(t, 1, append(args, "--offset", "6", "--revision", full.Revision)...)
	reverse := slices.Clone(args)
	reverse[0], reverse[1] = reverse[1], reverse[0]
	compareRun(t, 1, append(reverse, page...)...)
	if err := os.WriteFile(after, makeMinimalXlsx(t, sortedTable, nil), 0600); err != nil {
		t.Fatal(err)
	}
	if got := compareRun(t, 1, append(args, page...)...); !strings.Contains(got, "changed") {
		t.Fatal(got)
	}
}

func TestTableFormulaTextAndSavedResultsAreSeparate(t *testing.T) {
	const headers = `<row><c t="str"><v>SKU</v></c><c t="str"><v>Result</v></c></row>`
	left := tableBook(t, headers+`<row><c><v>12</v></c><c><f>A2+1</f><v>13</v></c></row>
<row><c><v>34</v></c><c><f>17*2</f><v>36</v></c></row>`)
	right := tableBook(t, headers+`<row><c><v>34</v></c><c><f>17*2</f><v>34</v></c></row>
<row><c><v>12</v></c><c><f>A3+1</f><v>13</v></c></row>`)
	got, text := compareRecords(t, left, right, "A")
	if got.Rows.Moved != 2 || got.Rows.Edited != 2 || got.Totals.Formula != 1 || got.Totals.Cache != 1 || got.Totals.Changed != 2 ||
		got.Changes[0].Kind != "formula" || got.Changes[1].Kind != "cache" || strings.Contains(text, "A2+1") || strings.Contains(text, "17*2") {
		t.Fatal(text)
	}
	values, raw := compareRecords(t, left, right, "A", "--values")
	if values.Changes[0].After.Formula != "A3+1" || *values.Changes[1].Before.Value != "36" {
		t.Fatal(raw)
	}
}
