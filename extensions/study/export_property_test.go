package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	fsrs "github.com/open-spaced-repetition/go-fsrs/v4"
)

var exportSeedPatterns = []string{
	"=SUM(A1)", "+1", "-1", "@cmd", " =leading", "\t=tab", "\n=newline", "\r\n=crlf",
	"# Heading\n- item\n1. ordered\n> quote", "[link](https://example.com) ![img](x.png) <script>x</script> `code` | table & $x",
	"plain text", "中文问题", "a,b \"quoted\"\nline2", "**bold** _em_", "    indented",
}

var exportSeedTopics = []string{
	"Algebra", "algebra", "Geometry", "数学", "Topic A", "Topic B", "a-->b", "=Topic", "  Spaced  Topic  ", "Bidi‮Topic",
}

func TestExportPropertyAcrossSeeds(t *testing.T) {
	const seeds = 24
	seenFormat := map[string]int{}
	seenStatus := map[string]int{}
	seenSchedule := map[bool]int{}
	seenTruncated := map[bool]int{}
	counts := map[string]int{}
	var queries int

	for seed := 0; seed < seeds; seed++ {
		rng := rand.New(rand.NewSource(int64(seed) + 101))
		a := testApp(t, &fakeHub{}, defaults())
		now := a.now()
		n := 6 + rng.Intn(15)
		var cards []cardText
		for i := 0; i < n; i++ {
			front := exportSeedPatterns[rng.Intn(len(exportSeedPatterns))] + fmt.Sprintf(" q%d-%d", seed, i)
			back := exportSeedPatterns[rng.Intn(len(exportSeedPatterns))] + fmt.Sprintf(" a%d-%d", seed, i)
			topic := exportSeedTopics[rng.Intn(len(exportSeedTopics))]
			cards = append(cards, cardText{Front: front, Back: back, Topic: topic})
		}
		if added, err := a.addDirect(cards, Source{Kind: srcManual, Ref: "prop"}); err != nil || added == 0 {
			t.Fatalf("seed %d: addDirect %d %v", seed, added, err)
		}
		// Mutate some stored cards to exercise stored leading whitespace, BiDi,
		// invalid UTF-8 and FSRS states that addDirect normally cleans.
		idx := 0
		for _, c := range a.st.Cards {
			switch idx % 4 {
			case 0:
				c.Front = " =stored-" + fmt.Sprint(seed, "-", idx)
				c.Back = "\n=stored-back-" + fmt.Sprint(seed, "-", idx)
			case 1:
				c.Front = "\t=stored-tab-" + fmt.Sprint(seed, "-", idx)
				c.Back = "ok\x00\x07‮" + fmt.Sprint(seed, "-", idx)
			case 2:
				c.Topic = "=Topic" + fmt.Sprint(idx)
				c.Front = "[x](https://example.com) # h " + fmt.Sprint(seed, "-", idx)
			case 3:
				c.Front = "raw-\xff-" + fmt.Sprint(seed, "-", idx)
				c.Back = "line1\r\nline2\rline3\nline4"
			}
			if idx%3 != 0 {
				c.FSRS.State = fsrs.Review
				c.FSRS.Stability = []float64{0.5, 2, 30}[idx%3]
				c.FSRS.Difficulty = []float64{10, 6, 3}[idx%3]
				c.FSRS.Lapses = uint64(idx % 5)
				c.FSRS.Reps = uint64(idx % 9)
				c.FSRS.LastReview = now.Add(-time.Duration(idx%48) * time.Hour)
				c.FSRS.Due = now.Add(time.Duration((idx%7)-3) * 24 * time.Hour)
			}
			c.Suspended = idx%11 == 0
			idx++
		}
		// Pending drafts, with a mix of topics and leading whitespace.
		drafts := 1 + rng.Intn(4)
		for i := 0; i < drafts; i++ {
			front := exportSeedPatterns[rng.Intn(len(exportSeedPatterns))] + fmt.Sprintf(" d%d-%d", seed, i)
			back := exportSeedPatterns[rng.Intn(len(exportSeedPatterns))] + fmt.Sprintf(" db%d-%d", seed, i)
			_, _ = a.addDrafts([]cardText{{Front: front, Back: back, Topic: exportSeedTopics[rng.Intn(len(exportSeedTopics))]}}, Source{Kind: srcManual, Title: "Draft Source"})
		}
		for i := range a.st.Drafts {
			if i%2 == 0 {
				a.st.Drafts[i].Front = " =draft-" + fmt.Sprint(seed, "-", i)
			}
		}
		// Pick an existing effective topic for matching queries.
		var existingTopics []string
		for _, c := range a.st.Cards {
			existingTopics = append(existingTopics, cleanExportTopic(topicOf(c)))
		}
		for _, d := range a.st.Drafts {
			existingTopics = append(existingTopics, draftExportTopic(d))
		}
		beforeState, _ := json.Marshal(a.st)

		for k := 0; k < 10; k++ {
			format := exportFormats[(seed+k)%len(exportFormats)]
			status := exportStatuses[(seed*3+k)%len(exportStatuses)]
			includeSchedule := (seed+k)%2 == 0
			limit := []int{1, 2, 5, 20, 100, 200}[(seed+k)%6]
			topic := ""
			switch (seed + k) % 4 {
			case 0:
				if len(existingTopics) > 0 {
					topic = strings.ToUpper(existingTopics[rng.Intn(len(existingTopics))])
				}
			case 1:
				topic = "Missing Topic"
			}
			args := map[string]any{"format": format, "status": status, "include_schedule": includeSchedule, "limit": limit}
			if topic != "" {
				args["topic"] = topic
			}
			raw := sheetJSON(t, args)
			text, err := a.callTool(t.Context(), exportTool, raw)
			if err != nil {
				t.Fatalf("seed %d query %d %v: %v", seed, k, args, err)
			}
			queries++
			seenFormat[format]++
			seenStatus[status]++
			seenSchedule[includeSchedule]++
			assertNoUnsafeControls(t, text)
			if !utf8.ValidString(text) {
				t.Fatalf("seed %d query %d: export is not valid UTF-8", seed, k)
			}
			if len(text) > maxExportBytes || utf8.RuneCountInString(text) > maxExportBytes {
				t.Fatalf("seed %d query %d: %d bytes exceeds %d", seed, k, len(text), maxExportBytes)
			}
			again, err := a.callTool(t.Context(), exportTool, raw)
			if err != nil || again != text {
				t.Fatalf("seed %d query %d: export not deterministic", seed, k)
			}
			if strings.HasPrefix(text, "Nothing matches this export") {
				counts["empty"]++
				if topic != "" {
					counts["topicMiss"]++
				}
				if !strings.Contains(text, "0 matched") || strings.Contains(text, "# study_export") {
					t.Fatalf("seed %d: empty message %q", seed, text)
				}
				continue
			}
			counts["nonEmpty"]++
			_, body, _, meta := splitExport(t, format, text)
			if meta.format != format || meta.status != status || meta.includeSchedule != includeSchedule || meta.limit != limit {
				t.Fatalf("seed %d query %d: meta %+v args %v", seed, k, meta, args)
			}
			if meta.exported < 1 || meta.exported > limit || meta.exported > meta.total || meta.truncated != (meta.exported < meta.total) {
				t.Fatalf("seed %d query %d: meta counts %+v", seed, k, meta)
			}
			if meta.truncated {
				seenTruncated[true]++
			} else {
				seenTruncated[false]++
			}
			if topic != "" {
				if meta.topic == "any" {
					t.Fatalf("seed %d: topic filter missing from metadata", seed)
				}
				if meta.total == 0 {
					counts["topicMiss"]++
				} else {
					counts["topicMatch"]++
				}
			}
			switch status {
			case "drafts":
				if meta.exported > 0 {
					counts["draftsExported"]++
				}
			}
			switch format {
			case "csv":
				records := parseCSVBody(t, body)
				wantCols := exportColumns(exportQuery{format: format, includeSchedule: includeSchedule})
				if len(records[0]) != len(wantCols) {
					t.Fatalf("seed %d: header %v", seed, records[0])
				}
				if len(records)-1 != meta.exported {
					t.Fatalf("seed %d: rows %d != %d", seed, len(records)-1, meta.exported)
				}
				for _, row := range records[1:] {
					if len(row) != len(wantCols) {
						t.Fatalf("seed %d: row columns %v", seed, row)
					}
					for _, cell := range row {
						if exportFormulaRisk(cell) {
							t.Fatalf("seed %d: unguarded csv cell %q", seed, cell)
						}
						if strings.HasPrefix(cell, "'") && len(cell) > 1 && exportFormulaRisk(cell[1:]) {
							counts["guardedCells"]++
						}
					}
				}
				if includeSchedule && meta.exported > 0 {
					counts["scheduleRows"]++
				}
			case "tsv":
				rows := parseTSVBody(t, body)
				wantCols := exportColumns(exportQuery{format: format, includeSchedule: includeSchedule})
				if len(rows[0]) != len(wantCols) || len(rows)-1 != meta.exported {
					t.Fatalf("seed %d: tsv shape rows=%d exported=%d", seed, len(rows)-1, meta.exported)
				}
				for _, row := range rows[1:] {
					if len(row) != len(wantCols) {
						t.Fatalf("seed %d: tsv columns %q", seed, row)
					}
					for _, cell := range row {
						if strings.ContainsAny(cell, "\t\r\n") || exportFormulaRisk(cell) {
							t.Fatalf("seed %d: bad tsv cell %q", seed, cell)
						}
						if strings.HasPrefix(cell, "'") && len(cell) > 1 && exportFormulaRisk(cell[1:]) {
							counts["guardedCells"]++
						}
					}
				}
			case "markdown":
				if got := strings.Count(body, "### Card "); got != meta.exported {
					t.Fatalf("seed %d: markdown cards %d != %d", seed, got, meta.exported)
				}
				if strings.Count(body, "**Question:**") != meta.exported || strings.Count(body, "**Answer:**") != meta.exported {
					t.Fatalf("seed %d: partial markdown card", seed)
				}
				if includeSchedule && strings.Count(body, "**Schedule:**") != meta.exported {
					t.Fatalf("seed %d: schedule lines mismatch", seed)
				}
				if strings.Contains(body, "\\#") || strings.Contains(body, "\\[") || strings.Contains(body, "\\<") || strings.Contains(body, "\\-") {
					counts["markdownEscaped"]++
				}
				for _, line := range strings.Split(body, "\n") {
					if strings.HasPrefix(line, "# ") && line != "# Study cards" {
						t.Fatalf("seed %d: unescaped heading line %q", seed, line)
					}
					if line == "---" || line == "===" || strings.HasPrefix(line, "```") || strings.HasPrefix(line, "<script") {
						t.Fatalf("seed %d: unescaped markdown block %q", seed, line)
					}
				}
			}
			// Preview stays within 2000 bytes and keeps whole rows or cards.
			q := exportQuery{format: format, status: status, topic: cleanExportTopic(topic), includeSchedule: includeSchedule, limit: maxExportLimit}
			entries, total := collectExport(a.st, a.sched, now, a.loc, a.cfg.NewPerDay, q)
			preview, pExported, pTruncated := buildExport(q, entries, total, maxPreviewBytes)
			if len(preview) > maxPreviewBytes || utf8.RuneCountInString(preview) > maxPreviewBytes {
				t.Fatalf("seed %d: preview %d bytes", seed, len(preview))
			}
			if total > 0 {
				if pTruncated {
					counts["previewTruncated"]++
				}
				if pExported > 0 {
					_, pBody, _, pMeta := splitExport(t, format, preview)
					if pMeta.exported != pExported || pMeta.total != total || pMeta.truncated != pTruncated {
						t.Fatalf("seed %d: preview meta %+v", seed, pMeta)
					}
					switch format {
					case "csv":
						recs, err := csv.NewReader(strings.NewReader(pBody)).ReadAll()
						if err != nil || len(recs)-1 != pExported {
							t.Fatalf("seed %d: preview csv rows=%d exported=%d err=%v", seed, len(recs)-1, pExported, err)
						}
					case "tsv":
						rows := parseTSVBody(t, pBody)
						if len(rows)-1 != pExported {
							t.Fatalf("seed %d: preview tsv rows=%d exported=%d", seed, len(rows)-1, pExported)
						}
					case "markdown":
						if strings.Count(pBody, "### Card ") != pExported {
							t.Fatalf("seed %d: preview markdown cards mismatch", seed)
						}
					}
				}
				if pExported < len(entries) {
					next, nExported, _ := buildExport(q, entries[:pExported+1], total, maxPreviewBytes)
					if nExported != pExported || next != preview {
						t.Fatalf("seed %d: preview included partial next card", seed)
					}
				}
			}
		}
		afterState, _ := json.Marshal(a.st)
		if !bytes.Equal(beforeState, afterState) {
			t.Fatalf("seed %d: export changed state", seed)
		}
	}

	// Anti-vacuous coverage assertions: the generated cases must actually have
	// exercised every format, filter, option and truncation path.
	if seeds < 16 || queries < seeds*10 {
		t.Fatalf("too few cases: seeds=%d queries=%d", seeds, queries)
	}
	for _, format := range exportFormats {
		if seenFormat[format] < 10 {
			t.Fatalf("format %s covered %d times", format, seenFormat[format])
		}
	}
	for _, status := range exportStatuses {
		if seenStatus[status] < 5 {
			t.Fatalf("status %s covered %d times", status, seenStatus[status])
		}
	}
	if seenSchedule[true] < 10 || seenSchedule[false] < 10 {
		t.Fatalf("include_schedule coverage: %v", seenSchedule)
	}
	if seenTruncated[true] < 5 || seenTruncated[false] < 5 {
		t.Fatalf("truncation coverage: %v", seenTruncated)
	}
	for name, min := range map[string]int{
		"empty": 3, "nonEmpty": 50, "topicMatch": 3, "topicMiss": 3, "draftsExported": 3,
		"guardedCells": 3, "markdownEscaped": 3, "scheduleRows": 5, "previewTruncated": 3,
	} {
		if counts[name] < min {
			t.Fatalf("coverage %s = %d, want >= %d (all=%v)", name, counts[name], min, counts)
		}
	}
}
