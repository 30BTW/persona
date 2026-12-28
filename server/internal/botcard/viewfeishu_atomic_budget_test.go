package botcard

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestViewFeishuAtomicItemBudgetNoOrphans(t *testing.T) {
	t.Run("table past MaxCardTables drops its title, caption, and section header", func(t *testing.T) {
		firstItems := make([]wire.Component, 0, MaxCardTables)
		for i := range MaxCardTables {
			firstItems = append(firstItems, wire.Component{
				Type:    wire.ComponentTable,
				Title:   fmt.Sprintf("Kept Table %d", i+1),
				Columns: []wire.TableColumn{{Title: "Col"}},
				Rows:    [][]string{{"val"}},
			})
		}
		v := &wire.View{
			Fallback: "tables",
			Sections: []wire.Section{
				{Title: "First Section", Items: firstItems},
				{
					Title: "Overflow Section",
					Items: []wire.Component{{
						Type:    wire.ComponentTable,
						Title:   "Overflow Table Title",
						Caption: "Overflow Table Caption",
						Columns: []wire.TableColumn{{Title: "Col"}},
						Rows:    [][]string{{"dropped"}},
					}},
				},
			},
		}
		els := ViewFeishuElementsLang(v, i18n.En, nil)
		joined := elementsJSON(t, els)
		for _, forbidden := range []string{"Overflow Section", "Overflow Table Title", "Overflow Table Caption"} {
			if strings.Contains(joined, forbidden) {
				t.Fatalf("dropped table leaked orphan %q into card elements: %s", forbidden, joined)
			}
		}
		if got := countTag(els, "table"); got != MaxCardTables {
			t.Fatalf("table count = %d, want %d", got, MaxCardTables)
		}
	})

	t.Run("chart exceeding remaining byte budget drops its title, caption, and section header", func(t *testing.T) {
		// Fill near viewFeishuMaxBytes leaving ~350 bytes: enough for section title, chart title, and caption
		// markdown, but not enough for the VChart element (~700+ bytes).
		var filler []wire.Component
		for range 37 {
			filler = append(filler, wire.Component{
				Type: wire.ComponentText,
				Text: strings.Repeat("a", viewFeishuMaxText),
			})
		}
		filler = append(filler, wire.Component{
			Type: wire.ComponentText,
			Text: strings.Repeat("b", 260),
		})
		v := &wire.View{
			Fallback: "chart overflow",
			Sections: []wire.Section{
				{Items: filler},
				{
					Title: "Chart Section",
					Items: []wire.Component{{
						Type:   wire.ComponentChart,
						Kind:   wire.ChartKindLine,
						Title:  "Revenue Trend",
						Unit:   "USD",
						Detail: "Q4 actuals",
						Series: []wire.ChartSeries{{
							Name: "Series A",
							Points: []wire.ChartPoint{
								{Label: "Oct", Value: 100},
								{Label: "Nov", Value: 120},
								{Label: "Dec", Value: 150},
							},
						}},
					}},
				},
			},
		}
		els := ViewFeishuElementsLang(v, i18n.En, nil)
		joined := elementsJSON(t, els)
		if countTag(els, "chart") != 0 {
			t.Fatalf("expected chart to exceed remaining byte budget; test setup did not fill budget")
		}
		for _, forbidden := range []string{"Chart Section", "Revenue Trend", "USD", "Q4 actuals"} {
			if strings.Contains(joined, forbidden) {
				t.Fatalf("dropped chart leaked orphan %q into card elements: %s", forbidden, joined)
			}
		}
	})

	t.Run("table exceeding remaining component budget drops its title, caption, and section header", func(t *testing.T) {
		// Each 6-stat grid is 1 column_set + 6*(1 column + 2 markdown) = 19 components.
		// Eight stat grids = 152 components, leaving 18 components: enough for title+caption (2), not a 5x4 table (25).
		var filler []wire.Component
		sixStats := make([]wire.Stat, 6)
		for i := range sixStats {
			sixStats[i] = wire.Stat{Label: "L", Value: "1"}
		}
		for range 8 {
			filler = append(filler, wire.Component{
				Type:  wire.ComponentStatGrid,
				Stats: sixStats,
			})
		}
		v := &wire.View{
			Fallback: "component overflow",
			Sections: []wire.Section{
				{Items: filler},
				{
					Title: "Component Overflow Section",
					Items: []wire.Component{{
						Type:    wire.ComponentTable,
						Title:   "Big Table Title",
						Caption: "Big Table Caption",
						Columns: []wire.TableColumn{{Title: "A"}, {Title: "B"}, {Title: "C"}, {Title: "D"}},
						Rows:    [][]string{{"1", "2", "3", "4"}, {"1", "2", "3", "4"}, {"1", "2", "3", "4"}, {"1", "2", "3", "4"}, {"1", "2", "3", "4"}},
					}},
				},
			},
		}
		els := ViewFeishuElementsLang(v, i18n.En, nil)
		joined := elementsJSON(t, els)
		if countTag(els, "table") != 0 {
			t.Fatalf("expected table to exceed component budget; got %d tables", countTag(els, "table"))
		}
		for _, forbidden := range []string{"Component Overflow Section", "Big Table Title", "Big Table Caption"} {
			if strings.Contains(joined, forbidden) {
				t.Fatalf("dropped table leaked orphan %q into card elements", forbidden)
			}
		}
	})
}

func TestViewFeishuAtomicItemBudgetProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nSections := rapid.IntRange(1, 5).Draw(rt, "nSections")
		type tableSpec struct {
			titleTag   string
			bodyTag    string
			captionTag string
		}
		type chartSpec struct {
			titleTag   string
			bodyTag    string
			captionTag string
		}
		type secSpec struct {
			titleTag string
			itemTags []string
		}
		var (
			sections   []wire.Section
			tableSpecs []tableSpec
			chartSpecs []chartSpec
			secSpecs   []secSpec
			itemSeq    int
		)
		for s := range nSections {
			secTitle := fmt.Sprintf("SECTAG%dX", s)
			nItems := rapid.IntRange(1, 4).Draw(rt, fmt.Sprintf("nItems_%d", s))
			items := make([]wire.Component, 0, nItems)
			var bodyTags []string
			for j := range nItems {
				itemSeq++
				kind := rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("kind_%d_%d", s, j))
				switch kind {
				case 0: // titled & captioned table
					tTag := fmt.Sprintf("TBLTITLE%dX", itemSeq)
					bTag := fmt.Sprintf("TBLBODY%dX", itemSeq)
					cTag := fmt.Sprintf("TBLCAP%dX", itemSeq)
					nCols := rapid.IntRange(1, 4).Draw(rt, fmt.Sprintf("tcols_%d", itemSeq))
					nRows := rapid.IntRange(1, 6).Draw(rt, fmt.Sprintf("trows_%d", itemSeq))
					cols := make([]wire.TableColumn, nCols)
					for c := range cols {
						cols[c] = wire.TableColumn{Title: fmt.Sprintf("C%d", c)}
					}
					rows := make([][]string, nRows)
					for r := range rows {
						row := make([]string, nCols)
						for c := range row {
							row[c] = "v"
						}
						if r == 0 {
							row[0] = bTag
						}
						rows[r] = row
					}
					items = append(items, wire.Component{
						Type:    wire.ComponentTable,
						Title:   tTag,
						Caption: cTag,
						Columns: cols,
						Rows:    rows,
					})
					tableSpecs = append(tableSpecs, tableSpec{titleTag: tTag, bodyTag: bTag, captionTag: cTag})
					bodyTags = append(bodyTags, bTag)
				case 1: // titled & captioned chart
					tTag := fmt.Sprintf("CHRTITLE%dX", itemSeq)
					bTag := fmt.Sprintf("CHRBODY%dX", itemSeq)
					cTag := fmt.Sprintf("CHRCAP%dX", itemSeq)
					items = append(items, wire.Component{
						Type:   wire.ComponentChart,
						Kind:   wire.ChartKindBar,
						Title:  tTag,
						Detail: cTag,
						Series: []wire.ChartSeries{{
							Name: bTag,
							Points: []wire.ChartPoint{
								{Label: "A", Value: 1},
								{Label: "B", Value: 2},
							},
						}},
					})
					chartSpecs = append(chartSpecs, chartSpec{titleTag: tTag, bodyTag: bTag, captionTag: cTag})
					bodyTags = append(bodyTags, bTag)
				case 2: // large text block to create byte pressure
					bTag := fmt.Sprintf("TXTBODY%dX", itemSeq)
					padLen := rapid.IntRange(20, 560).Draw(rt, fmt.Sprintf("txtLen_%d", itemSeq))
					items = append(items, wire.Component{
						Type: wire.ComponentText,
						Text: bTag + " " + strings.Repeat("x", padLen),
					})
					bodyTags = append(bodyTags, bTag)
				case 3: // stat grid to create component pressure
					bTag := fmt.Sprintf("STATBODY%dX", itemSeq)
					nStats := rapid.IntRange(1, 6).Draw(rt, fmt.Sprintf("nStats_%d", itemSeq))
					stats := make([]wire.Stat, nStats)
					for k := range stats {
						stats[k] = wire.Stat{Label: "L", Value: "1"}
					}
					stats[0].Label = bTag
					items = append(items, wire.Component{
						Type:  wire.ComponentStatGrid,
						Stats: stats,
					})
					bodyTags = append(bodyTags, bTag)
				}
			}
			sections = append(sections, wire.Section{Title: secTitle, Items: items})
			secSpecs = append(secSpecs, secSpec{titleTag: secTitle, itemTags: bodyTags})
		}

		v := &wire.View{Fallback: "prop", Sections: sections}
		els := ViewFeishuElementsLang(v, i18n.En, nil)

		// Budget invariants must always hold.
		totalComps := CountComponents(els)
		totalBytes := 0
		totalTables := 0
		for _, el := range els {
			totalBytes += elementBytes(el)
			totalTables += tableCountOf(el)
		}
		if totalComps > viewFeishuMaxComponents {
			rt.Fatalf("components %d > %d", totalComps, viewFeishuMaxComponents)
		}
		if totalBytes > viewFeishuMaxBytes {
			rt.Fatalf("bytes %d > %d", totalBytes, viewFeishuMaxBytes)
		}
		if totalTables > MaxCardTables {
			rt.Fatalf("tables %d > %d", totalTables, MaxCardTables)
		}

		raw := elementsJSON(rt, els)
		for _, ts := range tableSpecs {
			hasTitle := strings.Contains(raw, ts.titleTag)
			hasBody := strings.Contains(raw, ts.bodyTag)
			hasCap := strings.Contains(raw, ts.captionTag)
			if hasTitle != hasBody || hasCap != hasBody {
				rt.Fatalf("table item split across budget: title=%v body=%v caption=%v (%+v)", hasTitle, hasBody, hasCap, ts)
			}
		}
		for _, cs := range chartSpecs {
			hasTitle := strings.Contains(raw, cs.titleTag)
			hasBody := strings.Contains(raw, cs.bodyTag)
			hasCap := strings.Contains(raw, cs.captionTag)
			if hasTitle != hasBody || hasCap != hasBody {
				rt.Fatalf("chart item split across budget: title=%v body=%v caption=%v (%+v)", hasTitle, hasBody, hasCap, cs)
			}
		}
		for _, ss := range secSpecs {
			hasTitle := strings.Contains(raw, ss.titleTag)
			hasChild := false
			for _, tag := range ss.itemTags {
				if strings.Contains(raw, tag) {
					hasChild = true
					break
				}
			}
			if hasTitle && !hasChild {
				rt.Fatalf("orphan section title %q with no rendered children", ss.titleTag)
			}
		}
	})
}

func elementsJSON(t interface{ Fatalf(string, ...any) }, els []any) string {
	b, err := json.Marshal(els)
	if err != nil {
		t.Fatalf("marshal elements: %v", err)
	}
	return string(b)
}

func countTag(els []any, tag string) int {
	n := 0
	for _, el := range els {
		if m, ok := el.(map[string]any); ok && m["tag"] == tag {
			n++
		}
	}
	return n
}
