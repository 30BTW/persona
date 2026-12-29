package overviewcard

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"pgregory.net/rapid"
)

func makeNativeTable(label string) map[string]any {
	cols := []botcard.TableColumn{
		botcard.NewTableColumn("k", "Key"),
		botcard.NewTableColumn("v", "Value"),
	}
	rows := []map[string]any{{"k": label, "v": "1"}}
	return botcard.TableBlock(cols, rows, botcard.WithTablePageSize(1))
}

func makeMarkdownPipeTable(label string) string {
	return fmt.Sprintf("| Key | Value |\n| --- | --- |\n| %s | 1 |", label)
}

type fataler interface {
	Helper()
	Fatalf(format string, args ...any)
}

func testCountTablesInJSON(t fataler, raw string) int {
	t.Helper()
	var doc struct {
		Body struct {
			Elements []any `json:"elements"`
		} `json:"body"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatalf("unmarshal card JSON: %v", err)
	}
	var walk func([]any) int
	walk = func(els []any) int {
		total := 0
		for _, item := range els {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			switch m["tag"] {
			case "table":
				total++
			case "markdown":
				if content, ok := m["content"].(string); ok {
					total += botcard.CountMarkdownTables(content)
				}
			case "column_set":
				if cols, ok := m["columns"].([]any); ok {
					for _, rawCol := range cols {
						if col, ok := rawCol.(map[string]any); ok {
							if inner, ok := col["elements"].([]any); ok {
								total += walk(inner)
							}
						}
					}
				}
			case "collapsible_panel", "form", "interactive_container":
				if inner, ok := m["elements"].([]any); ok {
					total += walk(inner)
				}
			}
		}
		return total
	}
	return walk(doc.Body.Elements)
}

func TestAppendDegradesToCompactWhenTablesWouldExceedMaxCardTables(t *testing.T) {
	digest := digestFixture()

	t.Run("four_native_tables_charts_off", func(t *testing.T) {
		base := botcard.NewCard("Board", botcard.Blue, "Board")
		for i := 0; i < 4; i++ {
			base.Body.Elements = append(base.Body.Elements, makeNativeTable(fmt.Sprintf("t%d", i)))
		}
		got, plain := Append(base, digest, i18n.En, "https://hub.example", false)
		raw := got.JSON()
		if tables := testCountTablesInJSON(t, raw); tables > botcard.MaxCardTables {
			t.Fatalf("tables = %d, exceeds MaxCardTables (%d)", tables, botcard.MaxCardTables)
		}
		if !strings.Contains(raw, "<text_tag") {
			t.Fatalf("expected compact digest tags, got: %s", raw)
		}
		if plain == "" {
			t.Fatal("expected non-empty plain fallback")
		}
	})

	t.Run("five_native_tables_charts_on", func(t *testing.T) {
		base := botcard.NewCard("Board", botcard.Blue, "Board")
		for i := 0; i < botcard.MaxCardTables; i++ {
			base.Body.Elements = append(base.Body.Elements, makeNativeTable(fmt.Sprintf("t%d", i)))
		}
		got, plain := Append(base, digest, i18n.En, "https://hub.example", true)
		raw := got.JSON()
		if tables := testCountTablesInJSON(t, raw); tables > botcard.MaxCardTables {
			t.Fatalf("tables = %d, exceeds MaxCardTables (%d)", tables, botcard.MaxCardTables)
		}
		if strings.Contains(raw, `"tag":"chart"`) {
			t.Fatalf("expected compact degradation instead of chart+table when base already has %d tables", botcard.MaxCardTables)
		}
		if !strings.Contains(raw, "<text_tag") {
			t.Fatalf("expected compact digest tags, got: %s", raw)
		}
		if plain == "" {
			t.Fatal("expected non-empty plain fallback")
		}
	})

	t.Run("four_markdown_pipe_tables_charts_off", func(t *testing.T) {
		base := botcard.NewCard("Board", botcard.Blue, "Board")
		for i := 0; i < 4; i++ {
			base.Markdown(makeMarkdownPipeTable(fmt.Sprintf("md%d", i)))
		}
		got, plain := Append(base, digest, i18n.En, "https://hub.example", false)
		raw := got.JSON()
		if tables := testCountTablesInJSON(t, raw); tables > botcard.MaxCardTables {
			t.Fatalf("tables = %d, exceeds MaxCardTables (%d)", tables, botcard.MaxCardTables)
		}
		if !strings.Contains(raw, "<text_tag") || plain == "" {
			t.Fatalf("expected compact digest with fallback, plain=%q", plain)
		}
	})

	t.Run("nested_panel_and_column_tables_counted", func(t *testing.T) {
		base := botcard.NewCard("Board", botcard.Blue, "Board")
		base.Body.Elements = append(base.Body.Elements, makeNativeTable("top1"))
		base.Body.Elements = append(base.Body.Elements, map[string]any{
			"tag": "collapsible_panel",
			"header": map[string]any{
				"title": map[string]any{"tag": "plain_text", "content": "Details"},
			},
			"elements": []any{
				map[string]any{"tag": "markdown", "content": makeMarkdownPipeTable("p1") + "\n\n" + makeMarkdownPipeTable("p2")},
			},
		})
		base.Body.Elements = append(base.Body.Elements, map[string]any{
			"tag": "column_set",
			"columns": []any{
				map[string]any{
					"tag": "column",
					"elements": []any{
						map[string]any{"tag": "markdown", "content": makeMarkdownPipeTable("c1")},
						map[string]any{"tag": "markdown", "content": makeMarkdownPipeTable("c2")},
					},
				},
			},
		})
		if n := testCountTablesInJSON(t, base.JSON()); n != 5 {
			t.Fatalf("fixture base tables = %d, want 5", n)
		}
		got, _ := Append(base, digest, i18n.En, "https://hub.example", true)
		raw := got.JSON()
		if tables := testCountTablesInJSON(t, raw); tables > botcard.MaxCardTables {
			t.Fatalf("tables = %d, exceeds MaxCardTables (%d)", tables, botcard.MaxCardTables)
		}
		if !strings.Contains(raw, "<text_tag") {
			t.Fatalf("expected compact degradation for 5 nested tables, got: %s", raw)
		}
	})

	t.Run("four_tables_charts_on_keeps_chart_and_review_table", func(t *testing.T) {
		base := botcard.NewCard("Board", botcard.Blue, "Board")
		for i := 0; i < 4; i++ {
			base.Body.Elements = append(base.Body.Elements, makeNativeTable(fmt.Sprintf("t%d", i)))
		}
		got, _ := Append(base, digest, i18n.En, "https://hub.example", true)
		raw := got.JSON()
		if tables := testCountTablesInJSON(t, raw); tables != botcard.MaxCardTables {
			t.Fatalf("tables = %d, want %d (4 base + 1 review table)", tables, botcard.MaxCardTables)
		}
		if !strings.Contains(raw, `"tag":"chart"`) {
			t.Fatalf("expected native chart to fit alongside 4+1 tables: %s", raw)
		}
	})

	t.Run("base_already_over_table_limit_returned_unchanged", func(t *testing.T) {
		base := botcard.NewCard("Board", botcard.Blue, "Board")
		for i := 0; i < botcard.MaxCardTables+1; i++ {
			base.Body.Elements = append(base.Body.Elements, makeNativeTable(fmt.Sprintf("t%d", i)))
		}
		origLen := len(base.Body.Elements)
		got, plain := Append(base, digest, i18n.En, "https://hub.example", true)
		if got != base || len(got.Body.Elements) != origLen {
			t.Fatalf("expected oversized base returned unchanged: len=%d want=%d", len(got.Body.Elements), origLen)
		}
		if plain == "" {
			t.Fatal("expected non-empty plain fallback when base is returned unchanged")
		}
	})
}

func TestAppendTableLimitProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		base := botcard.NewCard("Board", botcard.Blue, "Board")
		nativeTables := rapid.IntRange(0, 6).Draw(rt, "native_tables")
		mdTables := rapid.IntRange(0, 4).Draw(rt, "md_tables")
		panelTables := rapid.IntRange(0, 2).Draw(rt, "panel_tables")
		charts := rapid.Bool().Draw(rt, "charts")
		itemCount := rapid.IntRange(0, 5).Draw(rt, "items")
		clusterCount := rapid.IntRange(0, 3).Draw(rt, "clusters")

		for i := 0; i < nativeTables; i++ {
			base.Body.Elements = append(base.Body.Elements, makeNativeTable(fmt.Sprintf("n%d", i)))
		}
		for i := 0; i < mdTables; i++ {
			base.Markdown(makeMarkdownPipeTable(fmt.Sprintf("m%d", i)))
		}
		if panelTables > 0 {
			var parts []string
			for i := 0; i < panelTables; i++ {
				parts = append(parts, makeMarkdownPipeTable(fmt.Sprintf("p%d", i)))
			}
			base.Body.Elements = append(base.Body.Elements, map[string]any{
				"tag": "collapsible_panel",
				"header": map[string]any{
					"title": map[string]any{"tag": "plain_text", "content": "Panel"},
				},
				"elements": []any{
					map[string]any{"tag": "markdown", "content": strings.Join(parts, "\n\n")},
				},
			})
		}

		digest := assistantwire.OverviewDigest{Axis: "category"}
		for i := 0; i < itemCount; i++ {
			digest.TopN = append(digest.TopN, assistantwire.OverviewPriorityItem{
				ID:         assistantwire.OverviewDigestID(fmt.Sprintf("todo_%d", i)),
				Kind:       assistantwire.OverviewDigestKindTodo,
				Title:      fmt.Sprintf("Item %d", i),
				AgeSeconds: 3600,
			})
		}
		for i := 0; i < clusterCount; i++ {
			digest.Clusters = append(digest.Clusters, assistantwire.OverviewCluster{
				Key:       fmt.Sprintf("cat_%d", i),
				Label:     fmt.Sprintf("Cat %d", i),
				Open:      i + 1,
				Lifecycle: map[string]int{"active": i + 1},
			})
		}

		baseTables := testCountTablesInJSON(rt, base.JSON())
		baseOrigElems := len(base.Body.Elements)

		got, plain := Append(base, digest, i18n.En, "https://hub.example", charts)
		if itemCount == 0 && clusterCount == 0 {
			if got != base || plain != "" {
				rt.Fatalf("empty digest must return base unchanged and empty fallback")
			}
			return
		}
		if plain == "" {
			rt.Fatalf("non-empty digest produced empty plain fallback")
		}
		if baseTables > botcard.MaxCardTables {
			if got != base || len(got.Body.Elements) != baseOrigElems {
				rt.Fatalf("base with %d tables (> %d) should be returned unchanged", baseTables, botcard.MaxCardTables)
			}
			return
		}

		gotRaw := got.JSON()
		if gotTables := testCountTablesInJSON(rt, gotRaw); gotTables > botcard.MaxCardTables {
			rt.Fatalf("returned card has %d tables (> MaxCardTables %d); base had %d tables, charts=%v",
				gotTables, botcard.MaxCardTables, baseTables, charts)
		}
		if len(gotRaw) > assistantwire.AnswerCardMaxBytes {
			rt.Fatalf("returned card bytes %d > limit %d", len(gotRaw), assistantwire.AnswerCardMaxBytes)
		}
		if comps := botcard.CountComponents(got.Body.Elements); comps > botcard.MaxFeishuCardComponents {
			rt.Fatalf("returned card components %d > limit %d", comps, botcard.MaxFeishuCardComponents)
		}
		if err := botcard.ValidateCardNesting(gotRaw); err != nil {
			rt.Fatalf("returned card nesting invalid: %v", err)
		}
	})
}
