package office

import (
	"encoding/json"
	"strings"
	"testing"
)

func compareResult(t *testing.T, old, newer []byte, options ...string) comparison {
	t.Helper()
	args := append([]string{compareFile(t, old), compareFile(t, newer)}, options...)
	text := compareRun(t, 0, args...)
	var result comparison
	if err := json.Unmarshal([]byte(text), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestCompareExactNumberAndSharedTextSemantics(t *testing.T) {
	old := makeMinimalXlsx(t, `<row><c><v>9.100E-03</v></c><c t="s"><v>0</v></c><c t="b"><v>true</v></c><c><v>9007199254740993</v></c><c><v>-0.0</v></c><c t="e"><v>#DIV/0!</v></c></row>`, []string{"Blue sky"})
	newer := makeMinimalXlsx(t, `<row r="1"><c r="A1"><v>0.0091</v></c><c t="inlineStr"><is><r><t>Blue </t></r><rPh><t>ignored</t></rPh><r><t>sky</t></r></is></c><c t="b"><v>1</v></c><c><v>9007199254740992</v></c><c><v>0</v></c><c t="str"><v>#DIV/0!</v></c></row>`, nil)
	got := compareResult(t, old, newer, "--values")
	if got.Totals.Value != 2 || got.Totals.Changed != 2 || got.Changes[0].Cell != "D1" || *got.Changes[0].Before.Value != "9007199254740993" ||
		got.Changes[1].Cell != "F1" || got.Changes[1].OldType != "error" || got.Changes[1].NewType != "text" {
		t.Fatal(got)
	}
	if same := compareResult(t, old, old); same.Different || len(same.Changes) != 0 || same.ChangedSheets != 0 {
		t.Fatal(same)
	}
}

func TestCompareCachePresenceBlankStyleAndPreviewLength(t *testing.T) {
	long := strings.Repeat("☕", 175)
	old := makeMinimalXlsx(t, `<row><c s="1"/><c><f>SUM(C1:C2)</f></c><c t="str"><v>`+long+`</v></c><c t="str"><v/></c></row>`, nil)
	updated := makeMinimalXlsx(t, `<row><c r="B1"><f>SUM(C1:C2)</f><v>0</v></c><c t="str"><v>`+long+`!</v></c></row>`, nil)
	got := compareResult(t, old, updated, "--values")
	if got.Totals.Changed != 3 || got.Totals.Cache != 1 || got.Totals.Removed != 1 || got.Changes[0].Before.Value != nil || *got.Changes[0].After.Value != "0" ||
		!got.Changes[1].Before.Clipped || len([]rune(*got.Changes[1].Before.Value)) != 160 || *got.Changes[2].Before.Value != "" {
		t.Fatal(got)
	}
}

func TestCompareRefusesMalformedOrUnsupportedCellData(t *testing.T) {
	base := compareFile(t, makeMinimalXlsx(t, "", nil))
	for _, row := range []string{
		`<row><c r="A1"><v>1</v></c><c r="A1"/></row>`,
		`<row r="0"><c/></row>`, `<row><c r="B2"/></row>`, `<row><c r="XFE1"/></row>`,
		`<row><c t="s"><v>1</v></c></row>`, `<row><c t="unknown"><v>0</v></c></row>`,
		`<row><c><v>1</v><v>2</v></c></row>`, `<row><c t="b"><v>2</v></c></row>`,
		`<row><c><v>NaN</v></c></row>`, `<row><c><v>1e500000000000000</v></c></row>`,
		`<row><c><f t="shared" si="1">A2</f><v>2</v></c></row>`,
		`<row><c><f t="array" ref="A1:B3">A2</f></c></row>`,
		`<row><c><f/></c></row>`, `<row><c><v><extra>4</extra></v></c></row>`,
	} {
		candidate := compareFile(t, makeMinimalXlsx(t, row, nil))
		compareRun(t, 1, base, candidate)
	}
}
