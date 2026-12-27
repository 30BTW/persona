package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func mappedSheetArgs(t *testing.T, table string, header bool, columns map[string]int) json.RawMessage {
	t.Helper()
	return sheetJSON(t, map[string]any{
		"title": "Course", "format": "csv", "table": table, "header": header, "columns": columns,
	})
}

func TestHeaderlessMappingPreservesTheFirstRecordAndPhysicalPositions(t *testing.T) {
	table := "\ufeffskip-1,\"a, b\",First,Topic\r\n" +
		"skip-2,\"line one\r\nline two\",Second,Topic\r\n" +
		"\r\nskip-3,wrong,Third\r\n" +
		"skip-4,\"a, b\",FIRST,Topic\r\n" +
		"skip-5,other,Last,Topic"
	args := mappedSheetArgs(t, table, false, map[string]int{"front": 3, "back": 2, "topic": 4})
	in, err := parseSheetInput(args)
	if err != nil {
		t.Fatal(err)
	}
	if in.layout != (sheetLayout{Mapped: true, Width: 4, Front: 3, Back: 2, Topic: 4}) || len(in.cards) != 3 || len(in.rows) != 5 {
		t.Fatal(in.layout, len(in.cards), len(in.rows))
	}
	if in.cards[1] != (cardText{Front: "First", Back: "a, b", Topic: "Topic"}) || in.cards[2].Back != "line one\nline two" ||
		in.cards[5].Front != "Last" || in.rows[2].Status != "wrong_columns" || in.rows[3].Status != "duplicate" ||
		in.rows[3].DuplicateOf != 1 {
		t.Fatal(in.cards, in.rows)
	}
	for i, want := range []int{1, 2, 5, 6, 7} {
		if in.rows[i].Line != want || in.rows[i].Row != i+1 {
			t.Errorf("position %+v, want line %d", in.rows[i], want)
		}
	}
}

func TestExplicitMappingHandlesRepeatedForeignHeadersAndIgnoresOtherColumns(t *testing.T) {
	// Header text is part of the input fixture. Real exports may repeat a
	// localized label on both sides of a translated card.
	table := "Mot,Texte,Texte,Auteur,Date\n" +
		"Q,private note,answer,private author,private date\n" +
		"Q,other note,answer,other author,later date\n" +
		"Q2,ignored,Answer two,other author,date"
	args := mappedSheetArgs(t, table, true, map[string]int{"front": 1, "back": 3})
	a := sheetLearner(t, "")
	raw, err := a.previewSheet(t.Context(), args)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, "private") || strings.Contains(raw, "Texte") || strings.Contains(raw, "Answer") {
		t.Fatal("preview echoed table headers or values", raw)
	}
	var r sheetReport
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		t.Fatal(err)
	}
	if !r.Layout.Mapped || !r.Layout.Header || r.Layout.Topic != 0 || r.Ready != 2 || r.Rows[1].DuplicateOf != 1 {
		t.Fatal(r)
	}
	if len(a.sheets) != 1 || len(a.sheets[0].cards) != 2 || a.sheets[0].cards[1] != (cardText{Front: "Q", Back: "answer"}) ||
		a.sheets[0].cards[3].Back != "Answer two" {
		t.Fatal("incorrect retained data")
	}
	if _, err := a.doAction(t.Context(), "changed", sheetSaveAction, sheetJSON(t, map[string]any{
		"preview": r.Preview, "rows": []int{1}, "columns": map[string]int{"front": 1, "back": 2},
	})); err == nil {
		t.Fatal("changed mapping at commit")
	}
	if _, err := a.doAction(t.Context(), "original", sheetSaveAction, selectSheet(t, r.Preview, 3)); err != nil {
		t.Fatal(err)
	}
	if len(a.st.Drafts) != 1 || a.st.Drafts[0].Back != "Answer two" || a.st.Drafts[0].Topic != "" || a.st.Drafts[0].Source.Title != "Course" {
		t.Fatal("unselected column filled the topic", a.st.Drafts)
	}
}

func TestSheetColumnSchemaAndLocalizedApproval(t *testing.T) {
	props := sheetPreviewDefinition().InputSchema["properties"].(map[string]any)
	columns := props["columns"].(map[string]any)
	if columns["additionalProperties"] != false || !slices.Equal(columns["required"].([]string), []string{"front", "back"}) ||
		props["header"].(map[string]any)["type"] != "boolean" {
		t.Fatal(columns)
	}
	for _, name := range []string{"front", "back", "topic"} {
		field := columns["properties"].(map[string]any)[name].(map[string]any)
		if field["minimum"] != 1 || field["maximum"] != maxSheetColumns || field["type"] != "integer" {
			t.Fatal(field)
		}
	}
	for _, language := range []string{"en", "zh-Hans", "ja"} {
		labels := sheetMessages[language]
		if labels.Columns == "" || labels.Topic == "" || labels.DataFirst == "" || labels.SkipHeader == "" {
			t.Fatal(language)
		}
		for _, header := range []bool{false, true} {
			a := sheetLearner(t, "")
			table := "private-id,answer,unused,topic,question"
			if header {
				table = "id,value,note,tag,term\n" + table
			}
			raw := sheetJSON(t, map[string]any{
				"table": table, "format": "csv", "title": "Study", "language": language, "header": header,
				"columns": map[string]int{"front": 5, "back": 2, "topic": 4},
			})
			preview, err := a.previewSheet(t.Context(), raw)
			if err != nil {
				t.Fatal(err)
			}
			var report sheetReport
			if err := json.Unmarshal([]byte(preview), &report); err != nil {
				t.Fatal(err)
			}
			desc, err := a.describeAction(sheetSaveAction, selectSheet(t, report.Preview, 1))
			if err != nil {
				t.Fatal(err)
			}
			text := desc["summary"].(string)
			if !strings.Contains(text, fmt.Sprintf(labels.Columns, 5, 2)) || !strings.Contains(text, fmt.Sprintf(labels.Topic, 4)) ||
				strings.Contains(text, labels.SkipHeader) != header || strings.Contains(text, labels.DataFirst) == header ||
				strings.Contains(text, "private-id") || strings.Contains(text, "%!") {
				t.Fatal(text)
			}
		}
	}
}

func TestSheetColumnModeRejectsPartialOrAmbiguousMappings(t *testing.T) {
	a := sheetLearner(t, "")
	for _, bad := range []string{
		`"header":false`, `"header":"true"`, `"header":null`, `"header":false,"header":true`,
		`"columns":null`, `"columns":{}`, `"columns":[]`, `"columns":{"front":1}`,
		`"columns":{"front":1,"back":2,"topic":1}`, `"columns":{"front":1,"back":1}`,
		`"columns":{"front":1,"back":0}`, `"columns":{"front":1,"back":3}`,
		`"columns":{"front":1,"back":2.0}`, `"columns":{"front":1,"back":"2"}`,
		`"columns":{"front":1,"back":2,"topic":null}`, `"columns":{"front":1,"Back":2}`,
		`"columns":{"front":1,"back":2,"notes":3}`, `"columns":{"front":1,"front":2,"back":1}`,
		`"columns":{"front":1,"back":2},"columns":{"front":2,"back":1}`,
		`"columns":{"front":1,"back":2},"header":true,"skip_header":false`,
	} {
		raw := json.RawMessage(`{"title":"Course","format":"csv","table":"front,back\nQ,A",` + bad + "}")
		if got, err := a.previewSheet(t.Context(), raw); err == nil || got != "" {
			t.Fatal("accepted", bad)
		}
	}
	if len(a.sheets) != 0 || len(a.st.Drafts) != 0 {
		t.Fatal("invalid mapping changed state")
	}
}

func TestSheetWidthBoundAndDefaultHeaderCompatibility(t *testing.T) {
	cols := map[string]int{"front": 1, "back": maxSheetColumns}
	widest := "prompt" + strings.Repeat(",", maxSheetColumns-1) + "answer"
	in, err := parseSheetInput(mappedSheetArgs(t, widest, false, cols))
	if err != nil || in.cards[1].Back != "answer" {
		t.Fatal(err, in.cards)
	}
	if _, err := parseSheetInput(mappedSheetArgs(t, widest+",one more", false, cols)); !errors.Is(err, errSheetMapping) {
		t.Fatal(err)
	}
	ordinary := sheetJSON(t, map[string]string{"title": "Course", "format": "csv", "table": " back ,front,Topic\nA,Q,Study"})
	original, err := parseSheetInput(ordinary)
	if err != nil || original.layout != (sheetLayout{Header: true, Width: 3, Front: 2, Back: 1, Topic: 3}) || original.cards[1].Topic != "Study" {
		t.Fatal("changed named header mode", err, original.layout)
	}
	for _, header := range []string{"front,answer", "term,back", "Front,front,back", "front,back,extra"} {
		raw := sheetJSON(t, map[string]string{"title": "Course", "format": "csv", "table": header + "\nQ,A"})
		if _, err := parseSheetInput(raw); !errors.Is(err, errSheetColumns) {
			t.Fatal("guessed unknown mapping", header, err)
		}
	}
}

func TestSheetUTF8BudgetCountsBytesAfterUnescaping(t *testing.T) {
	prefix := "front,back\nx,"
	n := (maxSheetBytes - len(prefix)) / len("é")
	atLimit := prefix + strings.Repeat("é", n) + strings.Repeat("x", maxSheetBytes-len(prefix)-2*n)
	request := func(s string) json.RawMessage {
		return sheetJSON(t, map[string]string{"title": "Course", "format": "csv", "table": s})
	}
	in, err := parseSheetInput(request(atLimit))
	if err != nil || len(in.rows) != 1 || in.rows[0].Status != "back_too_long" {
		t.Fatal("decoded size and field length conflated", err)
	}
	if _, err := parseSheetInput(request(atLimit + "a")); !errors.Is(err, errSheetInput) {
		t.Fatal("accepted more than 64 KiB", err)
	}
	if _, err := parseSheetInput(json.RawMessage(strings.Repeat(" ", maxSheetWireBytes) + "{}")); !errors.Is(err, errSheetInput) {
		t.Fatal("unbounded transport", err)
	}
}
