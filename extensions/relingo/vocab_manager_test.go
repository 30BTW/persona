package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

func findComponent(v *wire.View, match func(wire.Component) bool) *wire.Component {
	for si := range v.Sections {
		for ci := range v.Sections[si].Items {
			if match(v.Sections[si].Items[ci]) {
				return &v.Sections[si].Items[ci]
			}
		}
	}
	return nil
}

func savedRowTitles(v *wire.View) []string {
	var out []string
	for _, s := range v.Sections {
		for _, c := range s.Items {
			if c.Type == wire.ComponentRow && c.Action != nil && strings.HasPrefix(c.Action.ID, "saved:") {
				out = append(out, c.Title)
			}
		}
	}
	return out
}

func hasTitle(titles []string, want string) bool {
	for _, title := range titles {
		if title == want {
			return true
		}
	}
	return false
}

func countComponents(v *wire.View) int {
	n := 0
	for _, s := range v.Sections {
		n += len(s.Items)
	}
	return n
}

func TestSavedWordDetailOpensForAnySavedWord(t *testing.T) {
	tr := &staticTranslator{text: "译"}
	a := testApp(t, tr)
	ctx := context.Background()
	a.store.setMode(modeVocabulary)

	// Saved through text_lookup from elsewhere: not part of the sample article.
	res, err := a.lookupSave(ctx, lookupParams{Word: "compass", UILang: "zh-Hans"})
	if err != nil || !res.Saved {
		t.Fatalf("lookupSave compass: %+v %v", res, err)
	}
	saved := a.store.snapshot().Words["compass"]
	if saved.Lemma != "compass" || saved.Gloss == "" {
		t.Fatalf("saved compass: %+v", saved)
	}

	out := doAction(t, a, "saved:compass", "zh-Hans", 6, nil, pageState{})
	if st := stateFromView(t, out.View); st.Word != "compass" {
		t.Fatalf("state word = %q, want compass", st.Word)
	}
	text := viewText(out.View)
	for _, want := range []string{"compass", saved.Gloss, "已记下 · 学习中", "标为已掌握", "移出生词本", "收起"} {
		if !strings.Contains(text, want) {
			t.Fatalf("saved detail missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "记下这个词") {
		t.Fatalf("saved detail offered to save again:\n%s", text)
	}

	// A word outside the dictionary that only has the user's gloss opens too.
	a.store.save("customterm", "我的自定义释义")
	out = doAction(t, a, "saved:customterm", "zh-Hans", 6, nil, pageState{})
	if st := stateFromView(t, out.View); st.Word != "customterm" {
		t.Fatalf("state word = %q, want customterm", st.Word)
	}
	text = viewText(out.View)
	for _, want := range []string{"customterm", "我的自定义释义", "已记下 · 学习中", "标为已掌握", "移出生词本"} {
		if !strings.Contains(text, want) {
			t.Fatalf("custom-term detail missing %q:\n%s", want, text)
		}
	}

	// Saved details open in translation mode as well.
	doAction(t, a, "mode", "zh-Hans", 6, map[string]string{"mode": modeTranslation}, pageState{})
	out = doAction(t, a, "saved:compass", "zh-Hans", 6, nil, pageState{})
	if !strings.Contains(viewText(out.View), "已记下 · 学习中") {
		t.Fatalf("translation mode hid saved detail:\n%s", viewText(out.View))
	}
}

func TestMasteredToggleRemoveActions(t *testing.T) {
	a := testApp(t, &staticTranslator{text: "译"})
	a.store.save("lantern", "灯笼")

	out := doAction(t, a, "mastered:lantern", "zh-Hans", 6, nil, pageState{Word: "lantern"})
	if !a.store.snapshot().Words["lantern"].Mastered {
		t.Fatal("mastered action did not persist the mark")
	}
	if st := stateFromView(t, out.View); st.Word != "lantern" {
		t.Fatalf("state word = %q", st.Word)
	}
	text := viewText(out.View)
	for _, want := range []string{"已记下 · 已掌握", "移回学习中", "移出生词本", "收起"} {
		if !strings.Contains(text, want) {
			t.Fatalf("mastered detail missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "标为已掌握") {
		t.Fatalf("mastered detail offered marking mastered again:\n%s", text)
	}
	reopened := openStore(filepath.Dir(a.store.path), t.Logf)
	if !reopened.snapshot().Words["lantern"].Mastered {
		t.Fatal("mastered mark lost after reopen")
	}

	out = doAction(t, a, "learning:lantern", "zh-Hans", 6, nil, pageState{Word: "lantern"})
	if a.store.snapshot().Words["lantern"].Mastered {
		t.Fatal("learning action did not clear the mark")
	}
	text = viewText(out.View)
	if !strings.Contains(text, "已记下 · 学习中") || !strings.Contains(text, "标为已掌握") || strings.Contains(text, "移回学习中") {
		t.Fatalf("learning detail:\n%s", text)
	}

	out = doAction(t, a, "remove:lantern", "zh-Hans", 6, nil, pageState{Word: "lantern"})
	if _, ok := a.store.snapshot().Words["lantern"]; ok {
		t.Fatal("remove action left the word saved")
	}
	if st := stateFromView(t, out.View); st.Word != "" {
		t.Fatalf("state word after remove = %q", st.Word)
	}
	text = viewText(out.View)
	if strings.Contains(text, "灯笼") || strings.Contains(text, "已记下") {
		t.Fatalf("removed word still shown:\n%s", text)
	}

	// Unknown words are ignored without touching the store.
	doAction(t, a, "mastered:missing", "zh-Hans", 6, nil, pageState{})
	doAction(t, a, "learning:missing", "zh-Hans", 6, nil, pageState{})
	doAction(t, a, "remove:missing", "zh-Hans", 6, nil, pageState{})
	if len(a.store.snapshot().Words) != 0 {
		t.Fatalf("unknown actions changed words: %+v", a.store.snapshot().Words)
	}
	if a.store.setMastered("missing", true) {
		t.Fatal("setMastered accepted an unsaved word")
	}
}

func TestVocabularySearchAndFilter(t *testing.T) {
	a := testApp(t, &staticTranslator{text: "译"})
	ctx := context.Background()
	a.store.save("lantern", "灯笼")
	a.store.save("compass", "指南针")
	a.store.save("umbrella", "雨伞")
	a.store.save("kernel", "Kernel Module")
	if !a.store.setMastered("compass", true) {
		t.Fatal("setMastered compass failed")
	}
	a.store.setMode(modeVocabulary)
	zh := textsFor("zh-Hans")

	out := doAction(t, a, "filter", "zh-Hans", 6, map[string]string{"vocab_filter": filterLearning}, pageState{})
	if st := stateFromView(t, out.View); st.Filter != filterLearning {
		t.Fatalf("filter state = %q", st.Filter)
	}
	rows := savedRowTitles(out.View)
	if !strings.Contains(viewText(out.View), fmt.Sprintf(zh.matchingCount, 3, 4)) || len(rows) != 3 || !hasTitle(rows, "lantern") || !hasTitle(rows, "umbrella") || !hasTitle(rows, "kernel") || hasTitle(rows, "compass") {
		t.Fatalf("learning filter rows %v:\n%s", rows, viewText(out.View))
	}

	out = doAction(t, a, "filter", "zh-Hans", 6, map[string]string{"vocab_filter": filterMastered}, pageState{Filter: filterLearning})
	rows = savedRowTitles(out.View)
	if !strings.Contains(viewText(out.View), fmt.Sprintf(zh.matchingCount, 1, 4)) || len(rows) != 1 || rows[0] != "compass" {
		t.Fatalf("mastered filter rows %v:\n%s", rows, viewText(out.View))
	}

	out = doAction(t, a, "filter:all", "zh-Hans", 6, nil, pageState{Filter: filterMastered})
	if st := stateFromView(t, out.View); st.Filter != filterAll {
		t.Fatalf("direct filter arg state = %q", st.Filter)
	}
	if !strings.Contains(viewText(out.View), fmt.Sprintf(zh.matchingCount, 4, 4)) {
		t.Fatalf("all filter view:\n%s", viewText(out.View))
	}

	// Case-insensitive English lemma search.
	out = doAction(t, a, "search", "zh-Hans", 6, map[string]string{"vocab_q": "LANTERN"}, pageState{Filter: filterAll})
	st := stateFromView(t, out.View)
	if st.Query != "LANTERN" || st.Filter != filterAll {
		t.Fatalf("search state = %+v", st)
	}
	rows = savedRowTitles(out.View)
	if !strings.Contains(viewText(out.View), fmt.Sprintf(zh.matchingCount, 1, 4)) || len(rows) != 1 || rows[0] != "lantern" {
		t.Fatalf("uppercase lemma search rows %v:\n%s", rows, viewText(out.View))
	}
	field := findComponent(out.View, func(c wire.Component) bool { return c.Type == wire.ComponentField && c.Name == "vocab_q" })
	if field == nil || field.Value != "LANTERN" {
		t.Fatalf("search field did not keep the query: %+v", field)
	}

	// Chinese gloss search.
	out = doAction(t, a, "search", "zh-Hans", 6, map[string]string{"vocab_q": "指南"}, pageState{Filter: filterAll})
	rows = savedRowTitles(out.View)
	if !strings.Contains(viewText(out.View), fmt.Sprintf(zh.matchingCount, 1, 4)) || len(rows) != 1 || rows[0] != "compass" {
		t.Fatalf("chinese gloss search rows %v:\n%s", rows, viewText(out.View))
	}

	// Case-insensitive English gloss search.
	out = doAction(t, a, "search", "zh-Hans", 6, map[string]string{"vocab_q": "module"}, pageState{Filter: filterAll})
	rows = savedRowTitles(out.View)
	if !strings.Contains(viewText(out.View), fmt.Sprintf(zh.matchingCount, 1, 4)) || len(rows) != 1 || rows[0] != "kernel" {
		t.Fatalf("english gloss search rows %v:\n%s", rows, viewText(out.View))
	}

	// Control and BiDi characters are cleaned from the query.
	out = doAction(t, a, "search", "zh-Hans", 6, map[string]string{"vocab_q": "lan\u202etern\x00\x07"}, pageState{Filter: filterAll})
	if st := stateFromView(t, out.View); st.Query != "lantern" {
		t.Fatalf("sanitized query = %q, want lantern", st.Query)
	}
	rows = savedRowTitles(out.View)
	if !strings.Contains(viewText(out.View), fmt.Sprintf(zh.matchingCount, 1, 4)) || len(rows) != 1 || rows[0] != "lantern" {
		t.Fatalf("sanitized query rows %v:\n%s", rows, viewText(out.View))
	}

	// Filter and query survive another action such as the CSV toggle.
	out = doAction(t, a, "csv", "zh-Hans", 6, nil, pageState{Filter: filterLearning, Query: "lan"})
	st = stateFromView(t, out.View)
	if st.Filter != filterLearning || st.Query != "lan" || !st.ShowCSV {
		t.Fatalf("state lost across action: %+v", st)
	}
	rows = savedRowTitles(out.View)
	if !strings.Contains(viewText(out.View), fmt.Sprintf(zh.matchingCount, 1, 4)) || len(rows) != 1 || rows[0] != "lantern" {
		t.Fatalf("filtered rows lost after csv toggle %v:\n%s", rows, viewText(out.View))
	}

	// Clear search keeps the filter.
	out = doAction(t, a, "clear-search", "zh-Hans", 6, nil, stateFromView(t, out.View))
	if st := stateFromView(t, out.View); st.Query != "" || st.Filter != filterLearning {
		t.Fatalf("after clear search: %+v", st)
	}

	// No matches shows a clear empty state.
	out = doAction(t, a, "search", "zh-Hans", 6, map[string]string{"vocab_q": "zzz"}, pageState{Filter: filterAll})
	empty := findComponent(out.View, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty })
	if empty == nil || empty.Title != zh.emptyTitle || empty.Detail != zh.emptyDetail {
		t.Fatalf("empty component: %+v\n%s", empty, viewText(out.View))
	}
	for _, version := range []int{1, 2} {
		legacy, lerr := a.render(ctx, uiReq("", "zh-Hans", version, nil, pageState{Filter: filterAll, Query: "zzz"}))
		if lerr != nil {
			t.Fatal(lerr)
		}
		checkView(t, legacy)
		if findComponent(legacy, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty }) != nil {
			t.Fatalf("v%d empty state used the empty component", version)
		}
		titleText := findComponent(legacy, func(c wire.Component) bool { return c.Type == wire.ComponentText && c.Text == zh.emptyTitle })
		detailText := findComponent(legacy, func(c wire.Component) bool { return c.Type == wire.ComponentText && c.Text == zh.emptyDetail })
		if titleText == nil || detailText == nil {
			t.Fatalf("v%d empty state text fallback missing:\n%s", version, viewText(legacy))
		}
	}
	v3, err := a.render(ctx, uiReq("", "zh-Hans", minEmptyUIVersion, nil, pageState{Filter: filterAll, Query: "zzz"}))
	if err != nil {
		t.Fatal(err)
	}
	checkView(t, v3)
	if findComponent(v3, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty }) == nil {
		t.Fatalf("v%d empty state did not use the empty component", minEmptyUIVersion)
	}

	// Forged oversized state is clipped on read.
	forged, err := a.render(ctx, uiReq("", "zh-Hans", 6, nil, pageState{Query: strings.Repeat("x", 300), Filter: "bogus"}))
	if err != nil {
		t.Fatal(err)
	}
	checkView(t, forged)
	st = stateFromView(t, forged)
	if utf8.RuneCountInString(st.Query) != maxSearchRunes || st.Filter != filterAll {
		t.Fatalf("forged state not sanitized: query %d runes filter %q", utf8.RuneCountInString(st.Query), st.Filter)
	}

	// UI version 1 falls back to rows for the status filter.
	old, err := a.render(ctx, uiReq("", "zh-Hans", 1, nil, pageState{Filter: filterMastered}))
	if err != nil {
		t.Fatal(err)
	}
	checkView(t, old)
	if strings.Contains(string(mustJSON(t, old)), `"segmented"`) {
		t.Fatal("UI version 1 got a segmented filter")
	}
	if !strings.Contains(viewText(old), zh.current) || !hasTitle(savedRowTitles(old), "compass") {
		t.Fatalf("v1 filter view:\n%s", viewText(old))
	}
}

func TestCSVExportFormatAndFormulaGuard(t *testing.T) {
	cases := []struct{ in, want string }{
		{"=1+1", "'=1+1"},
		{"+cmd", "'+cmd"},
		{"-2", "'-2"},
		{"@SUM", "'@SUM"},
		{"\tx", "'\tx"},
		{"\rx", "\"'\rx\""},
		{"\nx", "\"'\nx\""},
		{"\n=1+1", "\"'\n=1+1\""},
		{" =cmd", "' =cmd"},
		{" =cmd|' /C calc'!A0", "' =cmd|' /C calc'!A0"},
		{" +SUM(A1)", "' +SUM(A1)"},
		{"  -2", "'  -2"},
		{" @SUM", "' @SUM"},
		{" \t=1", "' \t=1"},
		{"  plain", "  plain"},
		{"plain", "plain"},
		{"a,b", `"a,b"`},
		{`a"b`, `"a""b"`},
		{"a\nb", "\"a\nb\""},
		{"a\r\nb", "\"a\r\nb\""},
		{`=a,"b"`, `"'=a,""b"""`},
	}
	for _, tc := range cases {
		if got := csvCell(tc.in); got != tc.want {
			t.Fatalf("csvCell(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	a := testApp(t, &staticTranslator{text: "译"})
	words := []struct{ lemma, gloss string }{
		{"lantern", `n. 灯笼, "bright"`},
		{"compass", "=SUM(A1:A2)"},
		{"umbrella", "+cmd"},
		{"saddle", "-2+3"},
		{"whistle", "@SUM"},
		{"velvet", "\t=1"},
		{"granite", "\r=2"},
		{"meadow", " =SUM(B1)"},
		{"orchard", "\n=2"},
	}
	for _, w := range words {
		a.store.save(w.lemma, w.gloss)
	}
	a.store.setMastered("compass", true)
	a.store.setMode(modeVocabulary)

	out := doAction(t, a, "csv", "zh-Hans", 6, nil, pageState{})
	st := stateFromView(t, out.View)
	if !st.ShowCSV {
		t.Fatal("csv action did not show the CSV list")
	}
	code := findComponent(out.View, func(c wire.Component) bool { return c.Type == wire.ComponentCode })
	if code == nil || code.Language != "csv" {
		t.Fatalf("csv code component: %+v", code)
	}
	csv := code.Text
	if !strings.HasPrefix(csv, "lemma,gloss,status,saved_at\r\n") {
		t.Fatalf("csv header: %q", csv)
	}
	rows := strings.Split(strings.TrimSuffix(csv, "\r\n"), "\r\n")
	if len(rows) != len(words)+1 {
		t.Fatalf("csv rows = %d, want %d:\n%s", len(rows), len(words)+1, csv)
	}
	order := []string{"compass", "granite", "lantern", "meadow", "orchard", "saddle", "umbrella", "velvet", "whistle"}
	for i, lemma := range order {
		if !strings.HasPrefix(rows[i+1], lemma+",") {
			t.Fatalf("row %d = %q, want lemma %q\n%s", i+1, rows[i+1], lemma, csv)
		}
	}
	for _, want := range []string{
		"compass,'=SUM(A1:A2),mastered,",
		"granite,\"'\r=2\",learning,",
		"lantern,\"n. 灯笼, \"\"bright\"\"\",learning,",
		"meadow,' =SUM(B1),learning,",
		"orchard,\"'\n=2\",learning,",
		"saddle,'-2+3,learning,",
		"umbrella,'+cmd,learning,",
		"velvet,'\t=1,learning,",
		"whistle,'@SUM,learning,",
	} {
		if !strings.Contains(csv, want) {
			t.Fatalf("csv missing %q:\n%s", want, csv)
		}
	}

	legacy, err := a.render(context.Background(), uiReq("", "zh-Hans", 1, nil, pageState{ShowCSV: true}))
	if err != nil {
		t.Fatal(err)
	}
	checkView(t, legacy)
	if findComponent(legacy, func(c wire.Component) bool { return c.Type == wire.ComponentCode }) != nil {
		t.Fatal("v1 CSV used the code component")
	}
	wantCSV, _ := buildCSV(a.store.snapshot().Words)
	legacyCSV := findComponent(legacy, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && c.Style == wire.TextStyleCode
	})
	if legacyCSV == nil || legacyCSV.Text != wantCSV || !strings.HasPrefix(legacyCSV.Text, "lemma,gloss,status,saved_at\r\n") {
		t.Fatalf("v1 CSV text fallback: %+v", legacyCSV)
	}

	out = doAction(t, a, "csv", "zh-Hans", 6, nil, stateFromView(t, out.View))
	if stateFromView(t, out.View).ShowCSV {
		t.Fatal("csv action did not hide the CSV list")
	}
	if findComponent(out.View, func(c wire.Component) bool { return c.Type == wire.ComponentCode }) != nil {
		t.Fatal("hidden CSV list still rendered")
	}

	// Byte cap: many long glosses stop cleanly before the limit.
	big := make(map[string]savedWord, 400)
	for i := range 400 {
		lemma := fmt.Sprintf("%c%c%c%c", 'a'+i/26/26%26, 'a'+i/26%26, 'a'+i%26, 'z')
		big[lemma] = savedWord{Lemma: lemma, Gloss: strings.Repeat("g", 1800), At: "2026-01-01T00:00:00Z"}
	}
	capped, truncated := buildCSV(big)
	if !truncated {
		t.Fatal("oversized CSV was not reported as truncated")
	}
	if len(capped) > maxCSVBytes {
		t.Fatalf("CSV is %d bytes, want <= %d", len(capped), maxCSVBytes)
	}
	if !strings.HasPrefix(capped, "lemma,gloss,status,saved_at\r\n") || !strings.HasSuffix(capped, "\r\n") {
		t.Fatalf("capped CSV boundaries:\n%.80s", capped)
	}
	lines := strings.Split(strings.TrimSuffix(capped, "\r\n"), "\r\n")
	if len(lines) < 2 || len(lines) > len(big)+1 {
		t.Fatalf("capped CSV rows = %d", len(lines))
	}
	empty, cut := buildCSV(map[string]savedWord{})
	if cut || empty != "lemma,gloss,status,saved_at\r\n" {
		t.Fatalf("empty CSV = %q truncated=%v", empty, cut)
	}
}
