package main

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	fsrs "github.com/open-spaced-repetition/go-fsrs/v4"
)

func exportUIRequest(action string, st pageState, uiVersion int, locale string, values map[string]string) *ext.UIRequest {
	return &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: pageID, Placement: "nav_page", Size: "full", UIVersion: uiVersion, Locale: locale,
		Action: action, State: ext.EncodeState(st), Values: values,
	}}
}

func viewTexts(v *wire.View) []string {
	var out []string
	if v.Title != "" {
		out = append(out, v.Title)
	}
	for _, s := range v.Sections {
		if s.Title != "" {
			out = append(out, s.Title)
		}
		for _, c := range s.Items {
			switch c.Type {
			case wire.ComponentText:
				out = append(out, c.Text)
			case wire.ComponentCode:
				out = append(out, c.Text)
			case wire.ComponentEmpty:
				out = append(out, c.Title, c.Detail)
			case wire.ComponentRow, wire.ComponentButton:
				out = append(out, c.Title, c.Subtitle)
			case wire.ComponentSegmented:
				for _, ch := range c.Choices {
					out = append(out, ch.Title)
				}
			}
		}
	}
	return out
}

func componentCount(v *wire.View) int {
	n := 0
	for _, s := range v.Sections {
		n += len(s.Items)
		for _, c := range s.Items {
			if c.Type == wire.ComponentGrid {
				n += len(c.Tiles)
			}
		}
	}
	return n
}

func viewItems(v *wire.View) []wire.Component {
	var items []wire.Component
	for _, s := range v.Sections {
		items = append(items, s.Items...)
	}
	return items
}

func assertActionsHaveNoValues(t *testing.T, label string, v *wire.View) {
	t.Helper()
	for _, c := range viewItems(v) {
		if c.Action != nil && len(c.Action.Values) != 0 {
			t.Fatalf("%s: action %s carries values %v", label, c.Action.ID, c.Action.Values)
		}
	}
}

func exportAllowedTypes(version int) map[string]bool {
	allowed := map[string]bool{wire.ComponentRow: true, wire.ComponentText: true, wire.ComponentButton: true}
	if version >= 2 {
		allowed[wire.ComponentSegmented] = true
	}
	if version >= 3 {
		allowed[wire.ComponentEmpty] = true
	}
	if version >= 4 {
		allowed[wire.ComponentCode] = true
	}
	return allowed
}

func findPreview(v *wire.View) (text string, code bool, style string) {
	for _, s := range v.Sections {
		for _, c := range s.Items {
			if c.Type == wire.ComponentCode {
				return c.Text, true, ""
			}
			if c.Type == wire.ComponentText && c.Style == wire.TextStyleCode {
				return c.Text, false, c.Style
			}
		}
	}
	return "", false, ""
}

func viewHasType(v *wire.View, typ string) bool {
	for _, s := range v.Sections {
		for _, c := range s.Items {
			if c.Type == typ {
				return true
			}
		}
	}
	return false
}

func exportViewFixture(t *testing.T) *app {
	t.Helper()
	a := testApp(t, &fakeHub{}, defaults())
	if n, err := a.addDirect([]cardText{
		{Front: "Weak question", Back: "weak answer", Topic: "Algebra"},
		{Front: "Shaky question", Back: "shaky answer", Topic: "Algebra"},
		{Front: "Solid question", Back: "solid answer", Topic: "Geometry"},
		{Front: "New question", Back: "new answer", Topic: "History"},
		{Front: "Due question", Back: "due answer", Topic: "Algebra"},
	}, Source{Kind: srcManual}); err != nil || n != 5 {
		t.Fatal(n, err)
	}
	now := a.now()
	byFront := map[string]*Card{}
	for _, c := range a.st.Cards {
		byFront[c.Front] = c
	}
	set := func(front string, state fsrs.State, stability, difficulty float64, lapses uint64, last, due time.Time) {
		c := byFront[front]
		c.FSRS.State, c.FSRS.Stability, c.FSRS.Difficulty, c.FSRS.Lapses = state, stability, difficulty, lapses
		c.FSRS.LastReview, c.FSRS.Due = last, due
	}
	set("Weak question", fsrs.Review, 0.5, 10, 4, now.Add(-time.Hour), now.Add(24*time.Hour))
	set("Shaky question", fsrs.Review, 2, 6, 0, now.Add(-24*time.Hour), now.Add(24*time.Hour))
	set("Solid question", fsrs.Review, 30, 3, 0, now.Add(-time.Hour), now.Add(72*time.Hour))
	set("Due question", fsrs.Review, 30, 3, 0, now.Add(-time.Hour), now.Add(-time.Hour))
	if n, err := a.addDrafts([]cardText{{Front: "Draft one", Back: "draft answer", Topic: "Draft Topic"}}, Source{Kind: srcManual}); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	return a
}

func TestExportViewVersionFallbacksAndBounds(t *testing.T) {
	a := exportViewFixture(t)
	formats := []string{"", "csv", "tsv", "markdown"}
	filters := []string{"", "all", "due", "weak", "drafts"}
	for version := 1; version <= 6; version++ {
		for _, format := range formats {
			for _, filter := range filters {
				st := pageState{Mode: modeExport, ExportFormat: format, ExportStatus: filter}
				v, err := a.render(t.Context(), exportUIRequest("", st, version, "zh-Hans", nil))
				if err != nil {
					t.Fatalf("v%d %+v: %v", version, st, err)
				}
				checkPage(t, fmt.Sprintf("export v%d %s %s", version, format, filter), v)
				if count := componentCount(v); count > 300 {
					t.Fatalf("v%d: %d components", version, count)
				}
				if version < 2 && viewHasType(v, wire.ComponentSegmented) {
					t.Fatalf("v%d used segmented", version)
				}
				if version >= 2 && !viewHasType(v, wire.ComponentSegmented) {
					t.Fatalf("v%d did not use segmented", version)
				}
				if version < 2 && !viewHasType(v, wire.ComponentRow) {
					t.Fatalf("v%d missing row fallback", version)
				}
				if version < 4 && viewHasType(v, wire.ComponentCode) {
					t.Fatalf("v%d used code component", version)
				}
				if version >= 4 && !viewHasType(v, wire.ComponentCode) {
					t.Fatalf("v%d did not use code component", version)
				}
				preview, code, style := findPreview(v)
				if version >= 4 && !code {
					t.Fatalf("v%d preview not code", version)
				}
				if version < 4 && (code || style != wire.TextStyleCode) {
					t.Fatalf("v%d preview fallback style %q code=%v", version, style, code)
				}
				if len(preview) > maxPreviewBytes || utf8.RuneCountInString(preview) > maxPreviewBytes {
					t.Fatalf("v%d preview is %d bytes", version, len(preview))
				}
				assertActionsHaveNoValues(t, fmt.Sprintf("export v%d %s %s", version, format, filter), v)
				allowed := exportAllowedTypes(version)
				for _, c := range viewItems(v) {
					if !allowed[c.Type] {
						t.Fatalf("v%d emitted %s", version, c.Type)
					}
				}
				if version == 1 {
					var formatRows, statusRows int
					for _, c := range viewItems(v) {
						if c.Type != wire.ComponentRow || c.Action == nil {
							continue
						}
						if strings.HasPrefix(c.Action.ID, "export_format:") {
							formatRows++
						}
						if strings.HasPrefix(c.Action.ID, "export_status:") {
							statusRows++
						}
					}
					if formatRows != 3 || statusRows != 4 {
						t.Fatalf("v1 row actions: format=%d status=%d", formatRows, statusRows)
					}
				}
			}
		}
		// Empty state uses ComponentEmpty only from UI version 3.
		empty := testApp(t, &fakeHub{}, defaults())
		v, err := empty.render(t.Context(), exportUIRequest("", pageState{Mode: modeExport}, version, "en", nil))
		if err != nil {
			t.Fatal(err)
		}
		checkPage(t, fmt.Sprintf("export empty v%d", version), v)
		assertActionsHaveNoValues(t, fmt.Sprintf("export empty v%d", version), v)
		allowed := exportAllowedTypes(version)
		for _, c := range viewItems(v) {
			if !allowed[c.Type] {
				t.Fatalf("empty v%d emitted %s", version, c.Type)
			}
		}
		if version < minEmptyUIVersion && viewHasType(v, wire.ComponentEmpty) {
			t.Fatalf("v%d used empty component", version)
		}
		if version >= minEmptyUIVersion && !viewHasType(v, wire.ComponentEmpty) {
			t.Fatalf("v%d did not use empty component", version)
		}
		if preview, _, _ := findPreview(v); preview != "" {
			t.Fatalf("v%d drew a preview for no matches", version)
		}
	}
}

func TestExportViewActionsAndStateRoundTrip(t *testing.T) {
	a := exportViewFixture(t)
	for version := 1; version <= 6; version++ {
		st := pageState{Mode: modeExport}
		for _, format := range []string{"tsv", "markdown", "csv"} {
			res, err := a.action(t.Context(), exportUIRequest("export_format", st, version, "en", map[string]string{"format": format}))
			if err != nil {
				t.Fatalf("v%d format %s: %v", version, format, err)
			}
			checkPage(t, fmt.Sprintf("action format v%d %s", version, format), res.View)
			st = stateOf(t, res.View)
			if st.ExportFormat != format || st.Mode != modeExport {
				t.Fatalf("v%d state: %+v", version, st)
			}
			if _, err := a.render(t.Context(), exportUIRequest("", st, version, "en", nil)); err != nil {
				t.Fatalf("v%d round trip: %v", version, err)
			}
		}
		for _, filter := range []string{"due", "weak", "drafts", "all"} {
			res, err := a.action(t.Context(), exportUIRequest("export_status", st, version, "en", map[string]string{"status": filter}))
			if err != nil {
				t.Fatalf("v%d status %s: %v", version, filter, err)
			}
			checkPage(t, fmt.Sprintf("action status v%d %s", version, filter), res.View)
			st = stateOf(t, res.View)
			if st.ExportStatus != filter {
				t.Fatalf("v%d state: %+v", version, st)
			}
		}
		// The UI v1 row fallback carries the choice in the action ID, so it
		// still works when older clients send no action values.
		res, err := a.action(t.Context(), exportUIRequest("export_format:markdown", st, version, "en", nil))
		if err != nil {
			t.Fatalf("v%d encoded format: %v", version, err)
		}
		checkPage(t, fmt.Sprintf("encoded format v%d", version), res.View)
		st = stateOf(t, res.View)
		if st.ExportFormat != "markdown" {
			t.Fatalf("v%d encoded format state: %+v", version, st)
		}
		res, err = a.action(t.Context(), exportUIRequest("export_status:drafts", st, version, "en", nil))
		if err != nil {
			t.Fatalf("v%d encoded status: %v", version, err)
		}
		checkPage(t, fmt.Sprintf("encoded status v%d", version), res.View)
		st = stateOf(t, res.View)
		if st.ExportStatus != "drafts" {
			t.Fatalf("v%d encoded status state: %+v", version, st)
		}
		assertActionsHaveNoValues(t, fmt.Sprintf("action view v%d", version), res.View)
	}
	// Invalid action values and forged state values are refused.
	for _, tc := range []struct {
		action string
		values map[string]string
	}{
		{"export_format", map[string]string{"format": "xlsx"}},
		{"export_format", map[string]string{"format": ""}},
		{"export_status", map[string]string{"status": "shaky"}},
		{"export_status", map[string]string{"status": "bogus"}},
		{"export_format:xlsx", nil},
		{"export_format:", nil},
		{"export_status:shaky", nil},
		{"delete:foo", nil},
		{"keep:foo", nil},
		{"home:foo", nil},
	} {
		if _, err := a.action(t.Context(), exportUIRequest(tc.action, pageState{Mode: modeExport}, 4, "en", tc.values)); err == nil {
			t.Fatalf("accepted %s %v", tc.action, tc.values)
		}
	}
	for _, st := range []pageState{
		{Mode: modeExport, ExportFormat: "xlsx"},
		{Mode: modeExport, ExportStatus: "shaky"},
		{Mode: modeExport, ExportStatus: "bogus"},
	} {
		if _, err := a.render(t.Context(), exportUIRequest("", st, 4, "en", nil)); err == nil {
			t.Fatalf("accepted state %+v", st)
		}
	}
}

func TestExportViewFiltersShowMatchingCounts(t *testing.T) {
	a := exportViewFixture(t)
	for _, tc := range []struct {
		filter string
		total  int
	}{
		{"all", 5},
		{"due", 2}, // the due review card and the new card within today's allowance
		{"weak", 1},
		{"drafts", 1},
	} {
		v, err := a.render(t.Context(), exportUIRequest("", pageState{Mode: modeExport, ExportStatus: tc.filter}, 4, "en", nil))
		if err != nil {
			t.Fatal(err)
		}
		preview, _, _ := findPreview(v)
		_, _, _, meta := splitExport(t, "csv", preview)
		if meta.status != tc.filter || meta.total != tc.total {
			t.Fatalf("%s: meta %+v", tc.filter, meta)
		}
		if !strings.Contains(strings.Join(viewTexts(v), "\n"), fmt.Sprintf("Matched %d cards", tc.total)) {
			t.Fatalf("%s: count text missing", tc.filter)
		}
	}
	// Format selection flows into the preview header.
	v, err := a.render(t.Context(), exportUIRequest("", pageState{Mode: modeExport, ExportFormat: "markdown", ExportStatus: "drafts"}, 4, "en", nil))
	if err != nil {
		t.Fatal(err)
	}
	preview, _, _ := findPreview(v)
	if !strings.HasPrefix(preview, "<!-- study_export format=markdown status=drafts ") || !strings.Contains(preview, "Draft one") {
		t.Fatalf("draft markdown preview:\n%s", preview)
	}
}

func TestExportViewHomeEntryAndNavigation(t *testing.T) {
	a := exportViewFixture(t)
	for version := 1; version <= 6; version++ {
		for _, tc := range []struct {
			locale string
			want   string
		}{
			{"", "导出卡片"},
			{"zh-Hans", "导出卡片"},
			{"en", "Export cards"},
			{"ja", "カードを書き出す"},
		} {
			v, err := a.render(t.Context(), exportUIRequest("", pageState{Mode: modeHome}, version, tc.locale, nil))
			if err != nil {
				t.Fatal(err)
			}
			checkPage(t, fmt.Sprintf("home v%d %q", version, tc.locale), v)
			if !strings.Contains(strings.Join(viewTexts(v), "\n"), tc.want) {
				t.Fatalf("home v%d %q missing %q", version, tc.locale, tc.want)
			}
			found := false
			for _, c := range viewItems(v) {
				if c.Type == wire.ComponentRow && c.Title == tc.want && c.Action != nil && c.Action.ID == "go" {
					found = true
					if c.Action.Push == nil || c.Action.Push.Title != tc.want {
						t.Fatalf("home v%d %q push title: %+v", version, tc.locale, c.Action.Push)
					}
				}
			}
			if !found {
				t.Fatalf("home v%d %q missing export row", version, tc.locale)
			}
		}
	}
	// Empty home still offers the export entry.
	empty := testApp(t, &fakeHub{}, defaults())
	v, err := empty.render(t.Context(), exportUIRequest("", pageState{Mode: modeHome}, 4, "zh-Hans", nil))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(viewTexts(v), "\n"), "导出卡片") {
		t.Fatal("empty home missing export entry")
	}
	// Navigating through go switches to the export view.
	res, err := a.action(t.Context(), exportUIRequest("go", pageState{Mode: modeHome}, 4, "en", map[string]string{"mode": modeExport}))
	if err != nil {
		t.Fatal(err)
	}
	checkPage(t, "go export", res.View)
	if st := stateOf(t, res.View); st.Mode != modeExport {
		t.Fatalf("mode = %q", st.Mode)
	}
	if push, title := pushTarget("go", map[string]string{"mode": modeExport}, "Export cards"); push == nil || push.Mode != modeExport || title != "Export cards" {
		t.Fatalf("push target: %+v %q", push, title)
	}
	if push, title := pushTarget("go", map[string]string{"mode": modeExport}, ""); push == nil || title != "导出卡片" {
		t.Fatalf("default push target: %+v %q", push, title)
	}
	// Actions other than the export pickers keep exact names; a colon form is
	// refused instead of being split into an existing action.
	for _, action := range []string{"delete:foo", "keep:foo", "home:foo", "go:export", "export_format:"} {
		if _, err := a.action(t.Context(), exportUIRequest(action, pageState{Mode: modeHome}, 4, "en", nil)); err == nil {
			t.Fatalf("accepted colon action %q", action)
		}
	}
}

func TestExportViewPreviewKeepsWholeRowsAndCards(t *testing.T) {
	a := testApp(t, &fakeHub{}, defaults())
	var cards []cardText
	for i := 0; i < 80; i++ {
		front := fmt.Sprintf("Question %02d, with \"quotes\" and\nsecond line %s", i, strings.Repeat("问", 20+(i%5)*10))
		back := fmt.Sprintf("Answer %02d %s", i, strings.Repeat("答", 30+(i%7)*20))
		cards = append(cards, cardText{Front: front, Back: back, Topic: fmt.Sprintf("Topic %02d", i%4)})
	}
	if n, err := a.addDirect(cards, Source{Kind: srcManual}); err != nil || n != len(cards) {
		t.Fatal(n, err)
	}
	for _, format := range []string{"csv", "tsv", "markdown"} {
		for version := 1; version <= 6; version++ {
			v, err := a.render(t.Context(), exportUIRequest("", pageState{Mode: modeExport, ExportFormat: format, ExportStatus: "all"}, version, "zh-Hans", nil))
			if err != nil {
				t.Fatal(err)
			}
			checkPage(t, fmt.Sprintf("preview %s v%d", format, version), v)
			preview, _, _ := findPreview(v)
			if len(preview) > maxPreviewBytes || utf8.RuneCountInString(preview) > maxPreviewBytes {
				t.Fatalf("%s v%d: preview %d bytes", format, version, len(preview))
			}
			_, body, _, meta := splitExport(t, format, preview)
			if meta.format != format || meta.status != "all" || meta.total != 80 || meta.exported <= 0 || meta.exported >= meta.total || !meta.truncated {
				t.Fatalf("%s v%d meta: %+v", format, version, meta)
			}
			switch format {
			case "csv":
				r := csv.NewReader(strings.NewReader(body))
				records, err := r.ReadAll()
				if err != nil {
					t.Fatalf("truncated csv broken: %v\n%s", err, body)
				}
				if len(records)-1 != meta.exported {
					t.Fatalf("csv rows %d != %d", len(records)-1, meta.exported)
				}
				for _, row := range records[1:] {
					if len(row) != 3 || !strings.HasPrefix(row[0], "Question ") || !strings.HasPrefix(row[1], "Answer ") {
						t.Fatalf("partial csv row: %v", row)
					}
				}
			case "tsv":
				rows := parseTSVBody(t, body)
				if len(rows)-1 != meta.exported {
					t.Fatalf("tsv rows %d != %d", len(rows)-1, meta.exported)
				}
				for _, row := range rows[1:] {
					if len(row) != 3 || !strings.HasPrefix(row[0], "Question ") {
						t.Fatalf("partial tsv row: %v", row)
					}
				}
			case "markdown":
				if got := strings.Count(body, "### Card "); got != meta.exported {
					t.Fatalf("markdown cards %d != %d", got, meta.exported)
				}
				if strings.Count(body, "**Question:**") != meta.exported || strings.Count(body, "**Answer:**") != meta.exported {
					t.Fatal("partial markdown card in preview")
				}
				if !strings.HasSuffix(body, "\n\n") {
					t.Fatalf("markdown body does not end at a whole card: %q", body)
				}
			}
			texts := strings.Join(viewTexts(v), "\n")
			if !strings.Contains(texts, "study_export") || !strings.Contains(texts, fmt.Sprintf("预览只显示前 %d 张（共 80 张）", meta.exported)) {
				t.Fatalf("%s v%d: truncation notice missing:\n%s", format, version, texts)
			}
			// One more whole record would not fit the preview budget.
			q := exportQuery{format: format, status: "all", limit: maxExportLimit}
			entries, total := collectExport(a.st, a.sched, a.now(), a.loc, a.cfg.NewPerDay, q)
			gotText, gotExported, gotTruncated := buildExport(q, entries, total, maxPreviewBytes)
			if gotText != preview || gotExported != meta.exported || !gotTruncated {
				t.Fatalf("%s: buildExport preview mismatch", format)
			}
			nextText, nextExported, _ := buildExport(q, entries[:gotExported+1], total, maxPreviewBytes)
			if nextExported != gotExported || nextText != preview {
				t.Fatalf("%s: preview exported %d but next card fit", format, gotExported)
			}
		}
	}
}

func TestExportViewSingleHugeCardShowsNoPartialPreview(t *testing.T) {
	a := testApp(t, &fakeHub{}, defaults())
	huge := cardText{Front: strings.Repeat("问", maxFront), Back: strings.Repeat("答", maxBack), Topic: "Huge"}
	if n, err := a.addDirect([]cardText{huge}, Source{Kind: srcManual}); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	for _, format := range []string{"csv", "tsv", "markdown"} {
		for version := 1; version <= 6; version++ {
			v, err := a.render(t.Context(), exportUIRequest("", pageState{Mode: modeExport, ExportFormat: format}, version, "en", nil))
			if err != nil {
				t.Fatal(err)
			}
			checkPage(t, fmt.Sprintf("huge %s v%d", format, version), v)
			preview, _, _ := findPreview(v)
			if len(preview) > maxPreviewBytes || utf8.RuneCountInString(preview) > maxPreviewBytes {
				t.Fatalf("%s v%d preview %d bytes", format, version, len(preview))
			}
			_, body, _, meta := splitExport(t, format, preview)
			if meta.exported != 0 || meta.total != 1 || !meta.truncated {
				t.Fatalf("%s v%d huge meta: %+v", format, version, meta)
			}
			if strings.Contains(body, "问") || strings.Contains(body, "答") || strings.Contains(body, "### Card") {
				t.Fatalf("%s v%d partial card leaked into preview:\n%s", format, version, body)
			}
			if format == "csv" {
				if records := parseCSVBody(t, body); len(records) != 1 {
					t.Fatalf("csv v%d huge preview rows: %v", version, records)
				}
			}
			if format == "tsv" {
				if rows := parseTSVBody(t, body); len(rows) != 1 {
					t.Fatalf("tsv v%d huge preview rows: %v", version, rows)
				}
			}
			texts := strings.Join(viewTexts(v), "\n")
			if !strings.Contains(texts, "study_export") || !strings.Contains(texts, "A whole card does not fit") {
				t.Fatalf("%s v%d huge notice missing:\n%s", format, version, texts)
			}
		}
	}
}

func TestExportViewLocales(t *testing.T) {
	a := exportViewFixture(t)
	for _, tc := range []struct {
		locale string
		wants  []string
	}{
		{"zh-Hans", []string{"导出卡片", "格式", "筛选", "全部", "待复习", "薄弱", "草稿", "返回", "匹配 5 张"}},
		{"", []string{"导出卡片", "格式", "筛选", "全部", "返回"}},
		{"en", []string{"Export cards", "Format", "Filter", "All", "Due", "Weak", "Drafts", "Back", "Matched 5 cards"}},
		{"en-US", []string{"Export cards", "Format", "Filter", "All", "Back"}},
		{"ja", []string{"カードを書き出す", "形式", "絞り込み", "すべて", "復習待ち", "苦手", "下書き", "戻る", "5枚に一致"}},
		{"ja-JP", []string{"カードを書き出す", "形式", "絞り込み", "すべて", "戻る"}},
		{"zh-CN", []string{"导出卡片", "格式", "筛选", "全部", "返回"}},
		{"zh_CN", []string{"导出卡片", "格式", "筛选", "全部", "返回"}},
		{"fr-FR", []string{"Export cards", "Format", "Filter", "All", "Back"}},
		{"xx", []string{"Export cards", "Format", "Filter", "All", "Back"}},
	} {
		v, err := a.render(t.Context(), exportUIRequest("", pageState{Mode: modeExport}, 4, tc.locale, nil))
		if err != nil {
			t.Fatalf("%q: %v", tc.locale, err)
		}
		checkPage(t, "locale "+tc.locale, v)
		texts := strings.Join(viewTexts(v), "\n")
		for _, want := range tc.wants {
			if !strings.Contains(texts, want) {
				t.Fatalf("%q missing %q:\n%s", tc.locale, want, texts)
			}
		}
	}
	// Truncation notices are localized and point to study_export.
	big := testApp(t, &fakeHub{}, defaults())
	var cards []cardText
	for i := 0; i < 40; i++ {
		cards = append(cards, cardText{Front: fmt.Sprintf("Q%d %s", i, strings.Repeat("x", 120)), Back: "A", Topic: "T"})
	}
	if n, err := big.addDirect(cards, Source{Kind: srcManual}); err != nil || n != len(cards) {
		t.Fatal(n, err)
	}
	for _, tc := range []struct {
		locale string
		want   string
	}{
		{"en", "Ask the assistant to use study_export for a larger export, still capped at 200 cards and 28 KiB; narrow the filter by topic or status and export in batches for more."},
		{"zh-Hans", "完整导出请让助手用 study_export：它最多导出 200 张卡片、总长不超过 28 KiB，数据多时建议按知识点或状态缩小筛选范围，分批导出。"},
		{"ja", "アシスタントにstudy_exportの実行を頼んでください。上限は200枚・28KiBで、データが多いときはトピックや状態で絞り込んで分けて書き出すのがおすすめです。"},
	} {
		v, err := big.render(t.Context(), exportUIRequest("", pageState{Mode: modeExport}, 4, tc.locale, nil))
		if err != nil {
			t.Fatal(err)
		}
		texts := strings.Join(viewTexts(v), "\n")
		if !strings.Contains(texts, tc.want) {
			t.Fatalf("%s notice missing %q:\n%s", tc.locale, tc.want, texts)
		}
	}
}

func messageFieldValues(tx any) map[string]string {
	v := reflect.ValueOf(tx)
	out := make(map[string]string, v.NumField())
	for i := 0; i < v.NumField(); i++ {
		out[v.Type().Field(i).Name] = v.Field(i).String()
	}
	return out
}

func TestStudyMessagesAllLocalesAndJapaneseSpacing(t *testing.T) {
	type bundle struct {
		name     string
		messages map[string]any
		asciiJA  map[string]bool
	}
	bundles := []bundle{
		{"deck", map[string]any{}, nil},
		{"history", map[string]any{}, nil},
		{"sheet", map[string]any{}, nil},
		{"export", map[string]any{}, map[string]bool{"FormatCSV": true, "FormatTSV": true, "FormatMD": true}},
	}
	for k, v := range deckMessages {
		bundles[0].messages[k] = v
	}
	for k, v := range historyMessages {
		bundles[1].messages[k] = v
	}
	for k, v := range sheetMessages {
		bundles[2].messages[k] = v
	}
	for k, v := range exportMessages {
		bundles[3].messages[k] = v
	}
	placeholder := regexp.MustCompile(`%[a-zA-Z]`)
	japanese := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}]`)
	han := regexp.MustCompile(`\p{Han}`)
	jpClass := `[\p{Hiragana}\p{Katakana}\p{Han}\x{30FC}\x{30FB}]`
	spaced := regexp.MustCompile(jpClass + `[\s\p{Zs}]|[\s\p{Zs}]` + jpClass)
	for _, b := range bundles {
		for _, locale := range []string{"en", "zh-Hans", "ja"} {
			if b.messages[locale] == nil {
				t.Fatalf("%s missing locale %s", b.name, locale)
			}
		}
		if len(b.messages) != 3 {
			t.Fatalf("%s has %d locales", b.name, len(b.messages))
		}
		base := messageFieldValues(b.messages["zh-Hans"])
		for _, locale := range []string{"en", "zh-Hans", "ja"} {
			fields := messageFieldValues(b.messages[locale])
			if len(fields) != len(base) {
				t.Fatalf("%s %s has %d fields, want %d", b.name, locale, len(fields), len(base))
			}
			for name, value := range fields {
				if strings.TrimSpace(value) == "" {
					t.Fatalf("%s %s %s is empty", b.name, locale, name)
				}
				if locale != "en" && len(placeholder.FindAllString(value, -1)) != len(placeholder.FindAllString(base[name], -1)) {
					t.Fatalf("%s %s %s placeholder count differs: %q vs %q", b.name, locale, name, value, base[name])
				}
				if locale == "ja" {
					if match := spaced.FindString(value); match != "" {
						t.Fatalf("%s ja.%s puts a space between Japanese and English/numbers (%q): %q", b.name, name, match, value)
					}
					if !b.asciiJA[name] && !japanese.MatchString(value) {
						t.Fatalf("%s ja.%s has no Japanese characters: %q", b.name, name, value)
					}
				}
				if locale == "en" && han.MatchString(value) {
					t.Fatalf("%s en.%s contains Han characters: %q", b.name, name, value)
				}
			}
			// Placeholder order and names match the base language.
			if locale != "zh-Hans" {
				for name, value := range fields {
					want := placeholder.FindAllString(base[name], -1)
					got := placeholder.FindAllString(value, -1)
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("%s %s.%s placeholders %v, want %v", b.name, locale, name, got, want)
					}
				}
			}
		}
	}
	// Manifest and README carry the new version, tool and export formats.
	manifestRaw, err := os.ReadFile("persona-extension.json")
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Version     string `json:"version"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal(manifestRaw, &m); err != nil {
		t.Fatal(err)
	}
	if m.Version != "0.11.0" {
		t.Fatalf("manifest version %q", m.Version)
	}
	for _, want := range []string{"导出", "CSV", "TSV", "Markdown"} {
		if !strings.Contains(m.Description, want) {
			t.Fatalf("manifest description missing %q", want)
		}
	}
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"study_export", "CSV", "TSV", "Markdown"} {
		if !strings.Contains(string(readme), want) {
			t.Fatalf("README missing %q", want)
		}
	}
	skill, err := os.ReadFile("skills/quiz/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(skill), "study_export") {
		t.Fatal("SKILL.md tool list missing study_export")
	}
}

func TestJapaneseSpacingRegexCatchesViolations(t *testing.T) {
	jpClass := `[\p{Hiragana}\p{Katakana}\p{Han}\x{30FC}\x{30FB}]`
	spaced := regexp.MustCompile(jpClass + `[\s\p{Zs}]|[\s\p{Zs}]` + jpClass)
	for _, bad := range []string{
		"%s を", "%d 枚", "カード %d", "study_export の", "Persona サーバー", "1 行目",
		"サーバー 1", "CSV・ TSV", "カード　1", "カード #card", "50% の", "コンピューター の",
	} {
		if !spaced.MatchString(bad) {
			t.Fatalf("regex missed violation %q", bad)
		}
	}
	for _, good := range []string{
		"%sを一時停止", "%d枚", "CSV・TSV", "study_exportの実行", "Personaサーバー", "1行目", "50%の", "コンピューターの",
	} {
		if spaced.MatchString(good) {
			t.Fatalf("regex rejected valid text %q", good)
		}
	}
}

// Ensure the exported text never contains a character the apps reject in a
// view string (control characters outside newline and tab, or BiDi marks).
func assertNoUnsafeControls(t *testing.T, s string) {
	t.Helper()
	for _, r := range s {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			t.Fatalf("control character %U in export", r)
		}
		if unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
			t.Fatalf("format or line separator %U in export", r)
		}
	}
}
