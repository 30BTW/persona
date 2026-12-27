package main

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func cardSource(note, text string) highlight {
	return highlight{BookID: 7, Note: note, Text: text, Updated: "2027-01-03T10:00:00Z", ReadwiseURL: "https://example.com/private-source",
		Tags: []tag{{ID: 7, Name: "private-tag"}}}
}

func cardPage(items ...highlight) page[highlight] {
	for i := range items {
		items[i].ID = int64(101 + i)
	}
	return page[highlight]{Count: len(items), Results: items}
}

func cardSettings() cardRequest { return cardRequest{BookID: 7, Page: 1, Front: "note"} }

func cardPlanFor(t *testing.T, q cardRequest, p page[highlight]) cardPlan {
	t.Helper()
	plan, err := buildCardPlan(q, p, "first", testToken)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestCardPreviewKeepsTheEntireTextPrivate(t *testing.T) {
	p := cardPage(
		cardSource("Core question?", "Original answer"),
		cardSource("  core  QUESTION? ", "Original answer"),
		cardSource("Second question", "Earlier"),
		cardSource("Second question", "Different"),
		cardSource("", "No question"),
		cardSource("No answer", "  "),
		cardSource(strings.Repeat("q", 601), "Long question"),
		cardSource("Long answer", strings.Repeat("z", 2001)),
		cardSource("Private "+testToken, "Not disclosed"),
		cardSource("Misleading\u202e label", "Other"),
		cardSource("=SUM(A2:A3)", "Formula"),
	)
	q := cardSettings()
	plan := cardPlanFor(t, q, p)
	r := plan.report
	if r.Ready != 1 || len(r.Rows) != 11 || len(r.Revision) != 64 || r.BookID != 7 || r.Page != 1 || r.Front != "note" {
		t.Fatal(r)
	}
	want := []string{"ready", "duplicate", "conflict", "conflict", "empty_front", "empty_back", "front_too_long", "back_too_long", "private_value", "unsafe_text", "formula_prefix"}
	for i, row := range r.Rows {
		if row.Row != i+1 || row.HighlightID != p.Results[i].ID || row.Status != want[i] {
			t.Errorf("row %d %+v", i+1, row)
		}
	}
	if r.Rows[0].FrontLength != 14 || r.Rows[0].BackLength != 15 || r.Rows[1].DuplicateOf != 1 {
		t.Fatal(r.Rows[:2])
	}
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"Core question", "Original answer", "No answer", "private-tag", "private-source", "Second question", testToken} {
		if strings.Contains(string(raw), v) {
			t.Fatal("preview disclosed source text")
		}
	}
	for _, selection := range [][]int{{2}, {1, 3}, {4}, {5, 6}, {7}, {8}, {9}, {10}, {11}, {12}, {1, 1}, {}} {
		if out, err := plan.table(r.Revision, selection); err == nil || out.Table != "" {
			t.Fatal("unsafe selection accepted", selection)
		}
	}
}

func TestCardExportRoundTripsSelectedFieldsInOriginalOrder(t *testing.T) {
	q := cardSettings()
	q.Topic = "Travel words"
	p := cardPage(
		cardSource("Why, exactly?", "An explanation with \"quotes\", commas and\ta tab."),
		cardSource("private-unselected", "private other answer"),
		cardSource("Question\r\ncontinued", "A line\n\nAnother line"),
	)
	plan := cardPlanFor(t, q, p)
	out, err := plan.table(plan.report.Revision, []int{3, 1})
	if err != nil || out.Count != 2 || !slices.Equal(out.SourceRows, []int{1, 3}) ||
		strings.Contains(out.Table, "private") || out.Bytes != len(out.Table) {
		t.Fatal(out, err)
	}
	reader := csv.NewReader(strings.NewReader(out.Table))
	reader.Comma = '\t'
	records, err := reader.ReadAll()
	want := [][]string{
		{"front", "back", "topic"},
		{"Why, exactly?", "An explanation with \"quotes\", commas and\ta tab.", "Travel words"},
		{"Question\ncontinued", "A line\n\nAnother line", "Travel words"},
	}
	if err != nil || !reflect.DeepEqual(records, want) {
		t.Fatalf("round trip: %v, %v", records, err)
	}
	q.Front, q.Topic = "highlight", ""
	reversed := cardPlanFor(t, q, p)
	if _, err := reversed.table(plan.report.Revision, []int{1}); !errors.Is(err, errCardsStale) {
		t.Fatal("changed direction accepted", err)
	}
	swapped, err := reversed.table(reversed.report.Revision, []int{1})
	if err != nil {
		t.Fatal(err)
	}
	rd := csv.NewReader(strings.NewReader(swapped.Table))
	rd.Comma = '\t'
	fields, err := rd.ReadAll()
	if err != nil || !reflect.DeepEqual(fields, [][]string{{"front", "back"}, {want[1][1], want[1][0]}}) {
		t.Fatal(fields, err)
	}
}

func TestCardRevisionCoversUnselectedChangesAndAccountButNotUnrelatedMetadata(t *testing.T) {
	q := cardSettings()
	original := cardPage(cardSource("A", "one"), cardSource("B", "two"))
	first := cardPlanFor(t, q, original)
	for _, kind := range []string{"order", "note", "text", "updated", "identity", "connection", "topic", "front"} {
		t.Run(kind, func(t *testing.T) {
			p := original
			p.Results = slices.Clone(original.Results)
			cfg := q
			scope := "first"
			switch kind {
			case "order":
				slices.Reverse(p.Results)
			case "note":
				p.Results[1].Note = "new prompt"
			case "text":
				p.Results[0].Text = "changed answer"
			case "updated":
				p.Results[1].Updated = "other"
			case "identity":
				p.Results[1].ID = 900
			case "connection":
				scope = "second"
			case "topic":
				cfg.Topic = "New"
			case "front":
				cfg.Front = "highlight"
			}
			next, err := buildCardPlan(cfg, p, scope, testToken)
			if err != nil {
				t.Fatal(err)
			}
			if result, err := next.table(first.report.Revision, []int{1}); !errors.Is(err, errCardsStale) || result.Table != "" {
				t.Fatal(kind, "stale review exposed text", err)
			}
		})
	}
	original.Results[0].Tags = nil
	original.Results[0].ReadwiseURL = "https://example.com/other"
	if refreshed := cardPlanFor(t, q, original); refreshed.report.Revision != first.report.Revision {
		t.Fatal("unrelated metadata invalidated a stable pair")
	}
}

func TestCardExportBoundIsMeasuredOnDecodedTSVWithoutTruncation(t *testing.T) {
	rows := make([]highlight, maxCardRows)
	for i := range rows {
		rows[i] = cardSource(fmt.Sprintf("Question %d", i), strings.Repeat("語", 2000))
	}
	plan := cardPlanFor(t, cardSettings(), cardPage(rows...))
	all := make([]int, len(rows))
	for i := range all {
		all[i] = i + 1
	}
	if out, err := plan.table(plan.report.Revision, all); !errors.Is(err, errCardsSize) || out.Table != "" {
		t.Fatal("issued a truncated export", err)
	}
	smaller, err := plan.table(plan.report.Revision, all[:2])
	if err != nil || strings.Count(smaller.Table, "語") != 4000 {
		t.Fatal("shortened multibyte field", err)
	}
}
