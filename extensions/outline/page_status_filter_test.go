package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func findSection(v *wire.View, title string) *wire.Section {
	for i := range v.Sections {
		if v.Sections[i].Title == title {
			return &v.Sections[i]
		}
	}
	return nil
}

func findButton(sec *wire.Section, title string) *wire.Component {
	for i := range sec.Items {
		if sec.Items[i].Type == wire.ComponentButton && sec.Items[i].Title == title {
			return &sec.Items[i]
		}
	}
	return nil
}

func segmentedComponent(sec *wire.Section) *wire.Component {
	for i := range sec.Items {
		if sec.Items[i].Type == wire.ComponentSegmented {
			return &sec.Items[i]
		}
	}
	return nil
}

func statusPageDocs() []searchResult {
	return []searchResult{
		digestDoc("doc-p1", "col", "Published one", "2026-01-05T00:00:00Z", "2026-01-01T00:00:00Z", "snippet p1"),
		digestDoc("doc-p2", "col", "Published two", "2026-01-04T00:00:00Z", "2026-01-02T00:00:00Z", "snippet p2"),
		digestDoc("doc-d1", "col", "Draft one", "2026-01-03T00:00:00Z", "", "snippet d1"),
		digestDoc("doc-d2", "col", "Draft two", "2026-01-02T00:00:00Z", "", "snippet d2"),
		digestDoc("doc-d3", "col", "Invisible timestamp", "2026-01-01T00:00:00Z", " \u200b ", "snippet d3"),
	}
}

func TestStatusFilterSegmentedButtonsAndClearAcrossUIVersions(t *testing.T) {
	d := newDigestServer(t, map[int][]searchResult{0: statusPageDocs()}, nil)
	a := d.appWithToken(testToken)
	tx := textsFor("en")
	for ui := 1; ui <= 6; ui++ {
		r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: ui, State: ext.EncodeState(pageState{Query: "reading"})}}
		v, err := a.render(t.Context(), r)
		if err != nil {
			t.Fatalf("ui %d render: %v", ui, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("ui %d CheckView: %v", ui, err)
		}
		sec := findSection(v, tx.statusFilter)
		if sec == nil {
			t.Fatalf("ui %d missing status filter section", ui)
		}
		if !strings.Contains(sec.Items[0].Text, "5 loaded documents match") {
			t.Fatalf("ui %d active filter text = %q", ui, sec.Items[0].Text)
		}
		seg := segmentedComponent(sec)
		if ui == 1 {
			if seg != nil {
				t.Fatalf("ui 1 used segmented control: %+v", seg)
			}
			for _, suffix := range []string{"all", "published", "draft"} {
				found := false
				for _, comp := range sec.Items {
					if comp.Type == wire.ComponentButton && comp.Action != nil && comp.Action.ID == statusFilterActionPrefix+suffix && comp.Action.Values["status"] == suffix {
						found = true
					}
				}
				if !found {
					t.Fatalf("ui 1 missing colon-suffixed button %s: %+v", suffix, sec.Items)
				}
			}
		} else {
			if seg == nil || seg.Name != "status" || seg.Action == nil || seg.Action.ID != "status-filter" || seg.Value != statusAllValue || len(seg.Choices) != 3 {
				t.Fatalf("ui %d segmented filter = %+v", ui, seg)
			}
			if seg.Choices[0].Title != tx.allDocuments || seg.Choices[1].Title != tx.publishedDocuments || seg.Choices[2].Title != tx.draftDocuments {
				t.Fatalf("ui %d choices = %+v", ui, seg.Choices)
			}
		}
		if findButton(sec, tx.clearStatusFilter) != nil {
			t.Fatalf("ui %d showed clear button without active filter", ui)
		}
	}

	// Filter to published through the segmented action.
	base := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{Query: "reading"})}}
	if _, err := a.render(t.Context(), base); err != nil {
		t.Fatal(err)
	}
	base.Action, base.Values = "status-filter", map[string]string{"status": "published"}
	res, err := a.action(t.Context(), base)
	if err != nil || res.View == nil {
		t.Fatalf("status-filter published: %v", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	keys := resultKeys(res.View.Sections[0])
	if strings.Join(keys, ",") != "document-doc-p1,document-doc-p2" {
		t.Fatalf("published rows = %v", keys)
	}
	sec := findSection(res.View, tx.statusFilter)
	if seg := segmentedComponent(sec); seg == nil || seg.Value != "published" {
		t.Fatalf("published segmented value = %+v", seg)
	}
	if !strings.Contains(sec.Items[0].Text, "2 loaded documents match") {
		t.Fatalf("published active text = %q", sec.Items[0].Text)
	}
	clear := findButton(sec, tx.clearStatusFilter)
	if clear == nil || clear.Action == nil || clear.Action.ID != "clear-status-filter" {
		t.Fatalf("missing dedicated clear-status-filter button: %+v", clear)
	}

	// UIVersion < 4 uses the colon-suffixed action id without Values.
	old := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, State: ext.EncodeState(pageState{Query: "reading"})}}
	old.Action = statusFilterActionPrefix + "draft"
	res, err = a.action(t.Context(), old)
	if err != nil {
		t.Fatalf("colon draft action: %v", err)
	}
	if keys := resultKeys(res.View.Sections[0]); strings.Join(keys, ",") != "document-doc-d1,document-doc-d2,document-doc-d3" {
		t.Fatalf("draft rows = %v", keys)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}

	// Dedicated clear action restores all loaded documents and keeps the filter section.
	clearReq := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, Action: "clear-status-filter", State: res.View.State}}
	cleared, err := a.action(t.Context(), clearReq)
	if err != nil {
		t.Fatalf("clear-status-filter: %v", err)
	}
	if len(resultKeys(cleared.View.Sections[0])) != 5 {
		t.Fatalf("cleared rows = %v", resultKeys(cleared.View.Sections[0]))
	}
	clearSec := findSection(cleared.View, tx.statusFilter)
	if segmentedComponent(clearSec).Value != statusAllValue || findButton(clearSec, tx.clearStatusFilter) != nil {
		t.Fatalf("cleared filter section = %+v", clearSec.Items)
	}
	if err := wire.CheckView(cleared.View); err != nil {
		t.Fatal(err)
	}

	// Selecting All through the action value (sentinel and plain "all") clears the filter.
	for _, tc := range []struct {
		ui     int
		action string
		values map[string]string
		state  pageState
	}{
		{6, "status-filter", map[string]string{"status": statusAllValue}, pageState{Query: "reading", Status: "published"}},
		{6, "status-filter", map[string]string{"status": "all"}, pageState{Query: "reading", Status: "draft"}},
		{3, statusFilterActionPrefix + "all", nil, pageState{Query: "reading", Status: "draft"}},
	} {
		allReq := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: tc.ui, Action: tc.action, Values: tc.values, State: ext.EncodeState(tc.state)}}
		allRes, err := a.action(t.Context(), allReq)
		if err != nil || allRes.View == nil {
			t.Fatalf("all filter action %s ui %d: %v", tc.action, tc.ui, err)
		}
		if len(resultKeys(allRes.View.Sections[0])) != 5 {
			t.Fatalf("all filter action rows = %v", resultKeys(allRes.View.Sections[0]))
		}
		allSec := findSection(allRes.View, tx.statusFilter)
		if segmentedComponent(allSec).Value != statusAllValue || findButton(allSec, tx.clearStatusFilter) != nil {
			t.Fatalf("all filter action did not clear: %+v", allSec.Items)
		}
		if err := wire.CheckView(allRes.View); err != nil {
			t.Fatal(err)
		}
	}

	for _, raw := range []string{"", "other", "ALL", "__all__ "} {
		bad := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "status-filter", Values: map[string]string{"status": raw}, State: ext.EncodeState(pageState{Query: "reading"})}}
		if _, err := a.action(t.Context(), bad); err == nil {
			t.Fatalf("status-filter accepted %q", raw)
		}
	}
	for _, action := range []string{"status-filter", "clear-status-filter"} {
		bad := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: action, Values: map[string]string{"status": "published"}, State: ext.EncodeState(pageState{Mode: "detail", DocumentID: "doc-p1"})}}
		if _, err := a.action(t.Context(), bad); err == nil {
			t.Fatalf("%s accepted outside the search results view", action)
		}
	}
}

func TestStatusFilterLongLabelsFallBackToButtons(t *testing.T) {
	long := *textsFor("en")
	long.allDocuments = strings.Repeat("A", 13)
	sec := statusFilterSection(&ext.UIRequest{UIParams: wire.UIParams{UIVersion: 6}}, &long, "", 1)
	if segmentedComponent(&sec) != nil {
		t.Fatal("long label used segmented control")
	}
	if len(sec.Items) != 4 { // active line plus three buttons
		t.Fatalf("long label section items = %d", len(sec.Items))
	}
	short := *textsFor("en")
	if seg := segmentedComponent(func() *wire.Section {
		s := statusFilterSection(&ext.UIRequest{UIParams: wire.UIParams{UIVersion: 2}}, &short, "", 1)
		return &s
	}()); seg == nil {
		t.Fatal("short labels at UI version 2 did not use segmented control")
	}
	if seg := segmentedComponent(func() *wire.Section {
		s := statusFilterSection(&ext.UIRequest{UIParams: wire.UIParams{UIVersion: 1}}, &short, "", 1)
		return &s
	}()); seg != nil {
		t.Fatal("UI version 1 used segmented control")
	}
	exact := *textsFor("en")
	exact.allDocuments = strings.Repeat("A", 12)
	if seg := segmentedComponent(func() *wire.Section {
		s := statusFilterSection(&ext.UIRequest{UIParams: wire.UIParams{UIVersion: 6}}, &exact, "", 1)
		return &s
	}()); seg == nil {
		t.Fatal("12-rune option title did not use segmented control")
	}
	exactMulti := *textsFor("en")
	exactMulti.draftDocuments = strings.Repeat("字", 12)
	if seg := segmentedComponent(func() *wire.Section {
		s := statusFilterSection(&ext.UIRequest{UIParams: wire.UIParams{UIVersion: 6}}, &exactMulti, "", 1)
		return &s
	}()); seg == nil {
		t.Fatal("12 multibyte-rune option title did not use segmented control")
	}
	overMulti := *textsFor("en")
	overMulti.draftDocuments = strings.Repeat("字", 13)
	if seg := segmentedComponent(func() *wire.Section {
		s := statusFilterSection(&ext.UIRequest{UIParams: wire.UIParams{UIVersion: 6}}, &overMulti, "", 1)
		return &s
	}()); seg != nil {
		t.Fatal("13-rune option title used segmented control")
	}
}

func TestStatusFilterPreservedThroughDetailAndBack(t *testing.T) {
	docs := statusPageDocs()
	d := newDigestServer(t, map[int][]searchResult{0: docs}, nil)
	item := docs[0].Document
	item.Text = "# Body\n\nPublished content."
	d.addDoc(item)
	a := d.appWithToken(testToken)
	tx := textsFor("en")

	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{Query: "reading"})}}
	if _, err := a.render(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	r.Action, r.Values = "status-filter", map[string]string{"status": "published"}
	res, err := a.action(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	r.Action, r.Values, r.State = "detail", map[string]string{"id": "doc-p1"}, res.View.State
	detailRes, err := a.action(t.Context(), r)
	if err != nil {
		t.Fatalf("detail action: %v", err)
	}
	if err := wire.CheckView(detailRes.View); err != nil {
		t.Fatal(err)
	}
	var detailState pageState
	if err := json.Unmarshal([]byte(detailRes.View.State), &detailState); err != nil || detailState.Status != "published" {
		t.Fatalf("detail state lost status: %+v %v", detailState, err)
	}
	back := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "back", State: detailRes.View.State}}
	backRes, err := a.action(t.Context(), back)
	if err != nil {
		t.Fatalf("back action: %v", err)
	}
	if err := wire.CheckView(backRes.View); err != nil {
		t.Fatal(err)
	}
	keys := resultKeys(backRes.View.Sections[0])
	if strings.Join(keys, ",") != "document-doc-p1,document-doc-p2" {
		t.Fatalf("back did not preserve published filter: %v", keys)
	}
	sec := findSection(backRes.View, tx.statusFilter)
	if seg := segmentedComponent(sec); seg == nil || seg.Value != "published" || findButton(sec, tx.clearStatusFilter) == nil {
		t.Fatalf("back filter controls = %+v", sec)
	}
}

func TestMoreMountsOnlyWhenNextStateFitsAndCarriesFilter(t *testing.T) {
	page0 := make([]searchResult, 25)
	page1 := make([]searchResult, 25)
	for i := range page0 {
		page0[i] = digestDoc(fmt.Sprintf("doc-%02d", i+1), "col", fmt.Sprintf("P %d", i+1), "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z", "ctx")
	}
	for i := range page1 {
		page1[i] = digestDoc(fmt.Sprintf("doc-%02d", i+26), "col", fmt.Sprintf("P %d", i+26), "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z", "ctx")
	}
	d := newDigestServer(t, map[int][]searchResult{0: page0, 25: page1}, map[int]int{0: 25})
	a := d.appWithToken(testToken)

	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{Query: "reading", Status: "published"})}}
	v, err := a.render(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	if v.Sections[0].More == nil || v.Sections[0].More.Action.Values["offset"] != "25" {
		t.Fatalf("missing More with filter: %+v", v.Sections[0].More)
	}
	var viewState pageState
	if err := json.Unmarshal([]byte(v.State), &viewState); err != nil || viewState.Status != "published" {
		t.Fatalf("view state lost filter: %+v %v", viewState, err)
	}
	r.Action, r.Values, r.State = "more", v.Sections[0].More.Action.Values, v.State
	more, err := a.action(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	if len(resultKeys(more.View.Sections[0])) != 50 {
		t.Fatalf("more with filter loaded %d rows", len(resultKeys(more.View.Sections[0])))
	}
	if err := json.Unmarshal([]byte(more.View.State), &viewState); err != nil || viewState.Status != "published" || viewState.Offset != 25 {
		t.Fatalf("more state = %+v %v", viewState, err)
	}
	if err := wire.CheckView(more.View); err != nil {
		t.Fatal(err)
	}

	// A state near StateMost whose next state (with the full filter and next
	// offset) exceeds StateMost must not mount More.
	base := pageState{Query: "reading", Status: "published"}
	lo, hi := 0, 11000
	for lo < hi {
		mid := (lo + hi + 1) / 2
		candidate := base
		candidate.Text = strings.Repeat("\x01", mid)
		if raw := encodePageState(candidate); raw != "" && len(raw) <= wire.StateMost {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	nearLimit := base
	nearLimit.Text = strings.Repeat("\x01", lo)
	if raw := encodePageState(nearLimit); raw == "" || len(raw) > wire.StateMost {
		t.Fatalf("could not build a near-limit state")
	}
	nextState := nearLimit
	nextState.Offset = 25
	if raw := encodePageState(nextState); raw == "" || len(raw) <= wire.StateMost {
		t.Fatalf("next state did not exceed StateMost: len=%d", len(raw))
	}
	nearReq := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: encodePageState(nearLimit)}}
	nearView, err := a.render(t.Context(), nearReq)
	if err != nil {
		t.Fatalf("near-limit render: %v", err)
	}
	if nearView.Sections[0].More != nil {
		t.Fatal("More was mounted although the next state exceeds StateMost")
	}
	if err := wire.CheckView(nearView); err != nil {
		t.Fatal(err)
	}
}

func TestFooterTruncationUsesLoadedTotalAndSparseFilterHints(t *testing.T) {
	tx := textsFor("en")
	makePages := func(total int, everyPublished int) (map[int][]searchResult, map[int]int) {
		pages := map[int][]searchResult{}
		next := map[int]int{}
		for offset := 0; offset < total; offset += 25 {
			var results []searchResult
			for i := 0; i < 25 && offset+i < total; i++ {
				published := ""
				if everyPublished == 1 || (everyPublished > 1 && (offset+i)%everyPublished == 0) {
					published = "2026-01-01T00:00:00Z"
				}
				results = append(results, digestDoc(fmt.Sprintf("doc-%03d", offset+i+1), "col", "Title", "2026-01-01T00:00:00Z", published, "ctx"))
			}
			pages[offset] = results
			if offset+25 < total {
				next[offset] = offset + 25
			}
		}
		return pages, next
	}

	pages, next := makePages(250, 1)
	d := newDigestServer(t, pages, next)
	a := d.appWithToken(testToken)
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{Query: "reading", Offset: 150})}}
	v, err := a.render(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	if len(resultKeys(v.Sections[0])) != 125 || v.Sections[0].More != nil {
		t.Fatalf("cap view rows=%d more=%+v", len(resultKeys(v.Sections[0])), v.Sections[0].More)
	}
	if !strings.Contains(v.Sections[0].Footer, "Only the first 125 loaded documents are searched") {
		t.Fatalf("footer truncation missing loaded total: %q", v.Sections[0].Footer)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}

	// Sparse filter with zero matches on a capped load still reports truncation
	// based on the loaded total and hints that unscanned pages remain.
	r.State = ext.EncodeState(pageState{Query: "reading", Offset: 150, Status: "draft"})
	v, err = a.render(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(v.Sections[0].Footer, "Only the first 125 loaded documents are searched") {
		t.Fatalf("sparse filtered footer = %q", v.Sections[0].Footer)
	}
	if v.Sections[0].Items[0].Title != tx.noFilteredWithMore {
		t.Fatalf("sparse filtered empty state = %+v", v.Sections[0].Items[0])
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}

	// Mixed statuses: footer still uses the loaded total, not the matched count.
	pages, next = makePages(250, 40)
	d2 := newDigestServer(t, pages, next)
	a2 := d2.appWithToken(testToken)
	r2 := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{Query: "reading", Offset: 150, Status: "published"})}}
	v2, err := a2.render(t.Context(), r2)
	if err != nil {
		t.Fatal(err)
	}
	matched := len(resultKeys(v2.Sections[0]))
	if matched == 0 || matched >= 125 {
		t.Fatalf("expected sparse non-zero matches, got %d", matched)
	}
	if !strings.Contains(v2.Sections[0].Footer, "Only the first 125 loaded documents are searched") {
		t.Fatalf("filtered footer used matched count instead of loaded total: %q", v2.Sections[0].Footer)
	}

	// Sparse filter with unscanned pages still offers More and says so honestly.
	pages, next = makePages(26, 1)
	d3 := newDigestServer(t, pages, next)
	a3 := d3.appWithToken(testToken)
	r3 := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{Query: "reading", Status: "draft"})}}
	v3, err := a3.render(t.Context(), r3)
	if err != nil {
		t.Fatal(err)
	}
	if v3.Sections[0].More == nil {
		t.Fatal("sparse filter with unscanned pages did not offer More")
	}
	if v3.Sections[0].Items[0].Title != tx.noFilteredWithMore {
		t.Fatalf("unscanned sparse empty state = %q", v3.Sections[0].Items[0].Title)
	}
	if v3.Sections[0].Footer != "" {
		t.Fatalf("unexpected truncation footer under cap: %q", v3.Sections[0].Footer)
	}
	if err := wire.CheckView(v3); err != nil {
		t.Fatal(err)
	}

	// No unscanned pages: the empty state says the loaded set has no match.
	pages, next = makePages(1, 1)
	d4 := newDigestServer(t, pages, next)
	a4 := d4.appWithToken(testToken)
	r4 := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{Query: "reading", Status: "draft"})}}
	v4, err := a4.render(t.Context(), r4)
	if err != nil {
		t.Fatal(err)
	}
	if v4.Sections[0].More != nil || v4.Sections[0].Items[0].Title != tx.noFilteredDocuments {
		t.Fatalf("fully scanned sparse empty state = %+v", v4.Sections[0])
	}

	// Exactly 125 loaded with no further server pages is not truncated.
	pages, next = makePages(125, 1)
	d5 := newDigestServer(t, pages, next)
	a5 := d5.appWithToken(testToken)
	r5 := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{Query: "reading", Offset: 100})}}
	v5, err := a5.render(t.Context(), r5)
	if err != nil {
		t.Fatal(err)
	}
	if len(resultKeys(v5.Sections[0])) != 125 || v5.Sections[0].Footer != "" {
		t.Fatalf("exact cap without more pages: rows=%d footer=%q", len(resultKeys(v5.Sections[0])), v5.Sections[0].Footer)
	}
}

func TestSegmentedFilterActionWorksForUIVersionsTwoThroughSix(t *testing.T) {
	d := newDigestServer(t, map[int][]searchResult{0: statusPageDocs()}, nil)
	a := d.appWithToken(testToken)
	tx := textsFor("en")
	for ui := 2; ui <= 6; ui++ {
		r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: ui, State: ext.EncodeState(pageState{Query: "reading"})}}
		v, err := a.render(t.Context(), r)
		if err != nil {
			t.Fatalf("ui %d render: %v", ui, err)
		}
		seg := segmentedComponent(findSection(v, tx.statusFilter))
		if seg == nil || seg.Action == nil || seg.Action.ID != "status-filter" {
			t.Fatalf("ui %d segmented filter = %+v", ui, seg)
		}
		actionReq := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: ui, Action: seg.Action.ID, Values: map[string]string{seg.Name: "draft"}, State: v.State}}
		res, err := a.action(t.Context(), actionReq)
		if err != nil || res.View == nil {
			t.Fatalf("ui %d segmented action: %v", ui, err)
		}
		if keys := resultKeys(res.View.Sections[0]); strings.Join(keys, ",") != "document-doc-d1,document-doc-d2,document-doc-d3" {
			t.Fatalf("ui %d segmented draft rows = %v", ui, keys)
		}
		var st pageState
		if err := json.Unmarshal([]byte(res.View.State), &st); err != nil || st.Status != "draft" {
			t.Fatalf("ui %d segmented state = %+v %v", ui, st, err)
		}
		if err := wire.CheckView(res.View); err != nil {
			t.Fatalf("ui %d segmented CheckView: %v", ui, err)
		}
	}
}

func TestOldUIActionIDsCarryMoreDetailAndCreateWithoutValues(t *testing.T) {
	page0 := make([]searchResult, 25)
	page1 := make([]searchResult, 1)
	for i := range page0 {
		page0[i] = digestDoc(fmt.Sprintf("doc-%03d", i+1), collectionID, fmt.Sprintf("P %d", i+1), "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z", "ctx")
	}
	page1[0] = digestDoc("doc-026", collectionID, "P 26", "2026-01-01T00:00:00Z", "", "ctx")
	d := newDigestServer(t, map[int][]searchResult{0: page0, 25: page1}, map[int]int{0: 25})
	for _, doc := range append(append([]searchResult(nil), page0...), page1...) {
		d.addDoc(doc.Document)
	}
	a := d.appWithToken(testToken)

	// UI version 3 list: More, detail rows and collection create rows carry their
	// values in colon-suffixed action IDs because older apps drop Action.Values.
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, State: ext.EncodeState(pageState{Query: "reading"})}}
	v, err := a.render(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	more := v.Sections[0].More
	if more == nil || more.Action.ID != "more:25" {
		t.Fatalf("ui3 More action = %+v", more)
	}
	moreReq := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, Action: more.Action.ID, State: v.State}}
	moreRes, err := a.action(t.Context(), moreReq)
	if err != nil || moreRes.View == nil || len(resultKeys(moreRes.View.Sections[0])) != 26 {
		t.Fatalf("ui3 More by action ID: %v rows=%v", err, resultKeys(moreRes.View.Sections[0]))
	}
	if err := wire.CheckView(moreRes.View); err != nil {
		t.Fatal(err)
	}
	rowAction := v.Sections[0].Items[0].Action
	if rowAction == nil || rowAction.ID != "detail:doc-001" {
		t.Fatalf("ui3 detail action = %+v", rowAction)
	}
	detailReq := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, Action: rowAction.ID, State: v.State}}
	detailRes, err := a.action(t.Context(), detailReq)
	if err != nil || detailRes.View == nil || findSection(detailRes.View, textsFor("en").document) == nil {
		t.Fatalf("ui3 detail by action ID: %v", err)
	}
	if err := wire.CheckView(detailRes.View); err != nil {
		t.Fatal(err)
	}

	colsReq := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, State: ext.EncodeState(pageState{Mode: "collections"})}}
	cols, err := a.render(t.Context(), colsReq)
	if err != nil {
		t.Fatal(err)
	}
	createAction := cols.Sections[0].Items[0].Action
	if createAction == nil || createAction.ID != "create:"+collectionID {
		t.Fatalf("ui3 create action = %+v", createAction)
	}
	createReq := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, Action: createAction.ID, State: cols.State}}
	createRes, err := a.action(t.Context(), createReq)
	if err != nil || createRes.View == nil || findSection(createRes.View, textsFor("en").draftNotice) == nil {
		t.Fatalf("ui3 create by action ID: %v", err)
	}
	if err := wire.CheckView(createRes.View); err != nil {
		t.Fatal(err)
	}
}

func TestStatusFilterParserRejectsTrailingSpaceSentinel(t *testing.T) {
	if _, ok := parseStatusFilter("__all__ "); ok {
		t.Fatal("parseStatusFilter accepted the trailing-space sentinel")
	}
	if _, ok := parseStatusFilter("__all__"); !ok {
		t.Fatal("parseStatusFilter rejected the canonical all sentinel")
	}
	if _, ok := parseStatusFilter("all"); !ok {
		t.Fatal("parseStatusFilter rejected all")
	}
}

func TestCollectionsStateDegradesWithinWireLimit(t *testing.T) {
	d := newDigestServer(t, map[int][]searchResult{}, nil)
	a := d.appWithToken(testToken)
	huge := strings.Repeat("q", wire.StateMost)
	cases := []struct {
		name          string
		state         pageState
		wantStatus    string
		wantQueryKept bool
	}{
		{"huge query keeps status", pageState{Mode: "collections", Query: huge, Status: "published"}, "published", false},
		{"huge text keeps status", pageState{Mode: "collections", Query: "reading", Status: "draft", Text: huge, Title: huge}, "draft", false},
		{"huge status falls back to mode only", pageState{Mode: "collections", Status: strings.Repeat("s", wire.StateMost)}, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, tc.state)
			if err != nil {
				t.Fatalf("page: %v", err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("CheckView: %v", err)
			}
			if len(v.State) > wire.StateMost {
				t.Fatalf("state = %d bytes, want <= %d", len(v.State), wire.StateMost)
			}
			var decoded pageState
			if err := json.Unmarshal([]byte(v.State), &decoded); err != nil {
				t.Fatalf("decode state: %v", err)
			}
			if decoded.Mode != "collections" || decoded.Status != tc.wantStatus {
				t.Fatalf("decoded state = %+v, want status %q", decoded, tc.wantStatus)
			}
		})
	}
}

func TestSearchAndCollectionsPreserveActiveStatusFilter(t *testing.T) {
	d := newDigestServer(t, map[int][]searchResult{0: statusPageDocs()}, nil)
	a := d.appWithToken(testToken)
	tx := textsFor("en")

	searchReq := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "search", Values: map[string]string{"q": "reading"}, State: ext.EncodeState(pageState{Query: "old", Status: "draft"})}}
	res, err := a.action(t.Context(), searchReq)
	if err != nil || res.View == nil {
		t.Fatalf("search with active filter: %v", err)
	}
	var st pageState
	if err := json.Unmarshal([]byte(res.View.State), &st); err != nil || st.Status != "draft" || st.Query != "reading" {
		t.Fatalf("search dropped active filter: %+v %v", st, err)
	}
	if keys := resultKeys(res.View.Sections[0]); strings.Join(keys, ",") != "document-doc-d1,document-doc-d2,document-doc-d3" {
		t.Fatalf("search filtered rows = %v", keys)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}

	// Opening the collections page and coming back keeps the list filter and query.
	listReq := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{Query: "reading", Status: "published"})}}
	v, err := a.render(t.Context(), listReq)
	if err != nil {
		t.Fatal(err)
	}
	lastSection := v.Sections[len(v.Sections)-1]
	push := lastSection.Items[0].Action.Push
	if push == nil {
		t.Fatal("collections button did not push a page")
	}
	var pushState pageState
	if err := json.Unmarshal([]byte(push.State), &pushState); err != nil || pushState.Mode != "collections" || pushState.Query != "reading" || pushState.Status != "published" {
		t.Fatalf("collections push state lost filter: %+v %v", pushState, err)
	}
	backReq := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "back", State: push.State}}
	back, err := a.action(t.Context(), backReq)
	if err != nil || back.View == nil {
		t.Fatalf("back from collections: %v", err)
	}
	if keys := resultKeys(back.View.Sections[0]); strings.Join(keys, ",") != "document-doc-p1,document-doc-p2" {
		t.Fatalf("back from collections rows = %v", keys)
	}
	sec := findSection(back.View, tx.statusFilter)
	if seg := segmentedComponent(sec); seg == nil || seg.Value != "published" {
		t.Fatalf("back from collections filter = %+v", seg)
	}
	if err := wire.CheckView(back.View); err != nil {
		t.Fatal(err)
	}
}
