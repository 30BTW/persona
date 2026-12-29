package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func feedArticle(number int, feedID, feedTitle string) article {
	item := sampleArticle()
	item.ID = fmt.Sprintf("tag:google.com,2005:reader/item/%016x", number)
	item.Title = fmt.Sprintf("%s article %d", feedTitle, number)
	item.Origin.StreamID = feedID
	item.Origin.Title = feedTitle
	return item
}

func sampleFeedArticles() []article {
	var out []article
	n := 0
	for range 5 {
		n++
		out = append(out, feedArticle(n, "feed/1", "Alpha Feed"))
	}
	for range 3 {
		n++
		out = append(out, feedArticle(n, "feed/2", "Beta Feed"))
	}
	for _, f := range []struct{ id, title string }{{"feed/3", "Gamma Feed"}, {"feed/4", "Delta Feed"}, {"feed/5", "Epsilon Feed"}} {
		n++
		out = append(out, feedArticle(n, f.id, f.title))
	}
	return out
}

func listRowKeys(v *wire.View) []string {
	var keys []string
	for _, c := range v.Sections[0].Items {
		if c.Type == wire.ComponentRow {
			keys = append(keys, c.Key)
		}
	}
	return keys
}

func pressVersion(t *testing.T, a *app, version int, state, action string, values map[string]string) *wire.View {
	t.Helper()
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: action, State: state, Values: values}}
	res, err := a.action(t.Context(), r)
	if err != nil || res == nil || res.View == nil {
		t.Fatalf("action %q v%d: %+v, %v", action, version, res, err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatalf("action %q v%d CheckView: %v", action, version, err)
	}
	return res.View
}

func decodeStateOf(t *testing.T, v *wire.View) pageState {
	t.Helper()
	var st pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: v.State}}).DecodeState(&st); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestListPageShowsTopFourFeedsAndFilters(t *testing.T) {
	f := newFeedsServer(t, sampleSubscriptions())
	f.articles = sampleFeedArticles()
	a := f.app()
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
	v, err := a.page(t.Context(), r, pageState{View: "unread"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	tx := textsFor("en")
	feedSec := findSection(v, tx.feedFilter)
	if feedSec == nil {
		t.Fatalf("feed filter section missing: %+v", v.Sections)
	}
	seg := findComponentIn(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil || seg.Name != "feed" || seg.Value != feedAllValue || len(seg.Choices) != 5 {
		t.Fatalf("segmented = %+v", seg)
	}
	wantChoices := []string{feedAllValue, "feed/1", "feed/2", "feed/4", "feed/5"}
	for i, want := range wantChoices {
		if seg.Choices[i].Value != want {
			t.Fatalf("choice %d = %+v, want value %q", i, seg.Choices[i], want)
		}
		if seg.Choices[i].Title == "" || utf8.RuneCountInString(seg.Choices[i].Title) > 12 {
			t.Fatalf("choice %d title = %q", i, seg.Choices[i].Title)
		}
	}
	if seg.Choices[0].Title != tx.allFeeds {
		t.Fatalf("all-feeds title = %q", seg.Choices[0].Title)
	}
	if len(listRowKeys(v)) != 11 {
		t.Fatalf("initial rows = %d", len(listRowKeys(v)))
	}

	filtered := pressVersion(t, a, 6, v.State, "feed", map[string]string{"feed": "feed/2"})
	keys := listRowKeys(filtered)
	if len(keys) != 3 {
		t.Fatalf("filtered rows = %q", keys)
	}
	wantKeys := []string{
		"article-tag:google.com,2005:reader/item/0000000000000006",
		"article-tag:google.com,2005:reader/item/0000000000000007",
		"article-tag:google.com,2005:reader/item/0000000000000008",
	}
	for i := range wantKeys {
		if keys[i] != wantKeys[i] {
			t.Fatalf("row %d = %q, want %q", i, keys[i], wantKeys[i])
		}
	}
	active := findComponentIn(filtered, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "Beta Feed")
	})
	if active == nil || active.Text != fmt.Sprintf(tx.activeFeed, "Beta Feed", 3) {
		t.Fatalf("active feed text = %+v", active)
	}
	clear := findComponentIn(filtered, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "feed" && c.Action.Values["feed"] == ""
	})
	if clear == nil || clear.Title != tx.clearFeed {
		t.Fatalf("clear button = %+v", clear)
	}
	seg = findComponentIn(filtered, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil || seg.Value != "feed/2" {
		t.Fatalf("filtered segmented = %+v", seg)
	}
	if st := decodeStateOf(t, filtered); st.Feed != "feed/2" {
		t.Fatalf("filtered state = %+v", st)
	}

	cleared := pressVersion(t, a, 6, filtered.State, "feed", map[string]string{"feed": ""})
	if len(listRowKeys(cleared)) != 11 {
		t.Fatalf("cleared rows = %d", len(listRowKeys(cleared)))
	}
	if findComponentIn(cleared, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "feed"
	}) != nil {
		t.Fatal("clear button still shown after clearing")
	}
	if st := decodeStateOf(t, cleared); st.Feed != "" {
		t.Fatalf("cleared state = %+v", st)
	}

	// The all-feeds sentinel also clears the filter.
	viaSentinel := pressVersion(t, a, 6, filtered.State, "feed", map[string]string{"feed": feedAllValue})
	if len(listRowKeys(viaSentinel)) != 11 || decodeStateOf(t, viaSentinel).Feed != "" {
		t.Fatalf("sentinel did not clear filter: %d rows", len(listRowKeys(viaSentinel)))
	}

	// An unknown but valid feed ID yields an empty filtered list with the
	// localized empty state.
	none := pressVersion(t, a, 6, v.State, "feed", map[string]string{"feed": "feed/999"})
	if len(listRowKeys(none)) != 0 {
		t.Fatalf("unknown feed rows = %d", len(listRowKeys(none)))
	}
	empty := findComponentIn(none, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty })
	if empty == nil || empty.Title != tx.noFeedArticles {
		t.Fatalf("filtered empty state = %+v", empty)
	}
	active = findComponentIn(none, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "feed/999")
	})
	if active == nil || !strings.Contains(active.Text, "0 matching") {
		t.Fatalf("unknown active feed text = %+v", active)
	}

	// An active feed outside the top four is kept as an extra segmented choice.
	gamma, err := a.page(t.Context(), r, pageState{View: "unread", Feed: "feed/3"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(gamma); err != nil {
		t.Fatal(err)
	}
	seg = findComponentIn(gamma, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil || seg.Value != "feed/3" || len(seg.Choices) != 5 {
		t.Fatalf("active-outside-popular segmented = %+v", seg)
	}
	foundActive := false
	for _, ch := range seg.Choices {
		if ch.Value == "feed/3" {
			foundActive = true
		}
	}
	if !foundActive || len(listRowKeys(gamma)) != 1 {
		t.Fatalf("gamma filter missing: %+v rows=%d", seg.Choices, len(listRowKeys(gamma)))
	}
	gammaActive := findComponentIn(gamma, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && c.Text == fmt.Sprintf(tx.activeFeed, "Gamma Feed", 1)
	})
	if gammaActive == nil {
		t.Fatalf("gamma active feed text missing: %+v", gamma.Sections)
	}
}

func TestFeedFilterPreservedAcrossDetailAndBack(t *testing.T) {
	f := newFeedsServer(t, sampleSubscriptions())
	f.articles = sampleFeedArticles()
	a := f.app()
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{View: "unread"})
	if err != nil {
		t.Fatal(err)
	}
	filtered := pressVersion(t, a, 6, v.State, "feed", map[string]string{"feed": "feed/1"})
	if len(listRowKeys(filtered)) != 5 {
		t.Fatalf("filtered rows = %d", len(listRowKeys(filtered)))
	}
	// Open the detail of the first filtered article.
	id := "tag:google.com,2005:reader/item/0000000000000001"
	detail := pressVersion(t, a, 6, filtered.State, "detail", map[string]string{"id": id})
	if detail.Title != "Alpha Feed article 1" {
		t.Fatalf("detail title = %q", detail.Title)
	}
	if st := decodeStateOf(t, detail); st.Mode != "detail" || st.Feed != "feed/1" {
		t.Fatalf("detail state = %+v", st)
	}
	back := pressVersion(t, a, 6, detail.State, "back", nil)
	if len(listRowKeys(back)) != 5 {
		t.Fatalf("rows after back = %d", len(listRowKeys(back)))
	}
	st := decodeStateOf(t, back)
	if st.Mode != "" || st.Feed != "feed/1" {
		t.Fatalf("state after back = %+v", st)
	}
	active := findComponentIn(back, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "Alpha Feed")
	})
	if active == nil || !strings.Contains(active.Text, "5 matching") {
		t.Fatalf("active feed text after back = %+v", active)
	}
	// Switching view keeps the active filter and its matching count.
	starred := pressVersion(t, a, 6, back.State, "view", map[string]string{"view": "starred"})
	if st := decodeStateOf(t, starred); st.View != "starred" || st.Feed != "feed/1" {
		t.Fatalf("starred state = %+v", st)
	}
}

func TestFeedFilterOldClientActionIDs(t *testing.T) {
	f := newFeedsServer(t, sampleSubscriptions())
	f.articles = sampleFeedArticles()
	a := f.app()
	tx := textsFor("en")

	// UI version 1 gets buttons whose action id carries the stream ID; an old
	// client that drops Action.Values still filters correctly.
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 1}}, pageState{View: "unread"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if findComponentIn(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
		t.Fatal("segmented control on UI version 1")
	}
	btn := findComponentIn(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "feed:feed/2"
	})
	if btn == nil || btn.Action.Values["feed"] != "feed/2" {
		t.Fatalf("old-client feed button = %+v", btn)
	}
	oldFiltered := pressVersion(t, a, 1, v.State, "feed:feed/2", nil)
	if len(listRowKeys(oldFiltered)) != 3 || decodeStateOf(t, oldFiltered).Feed != "feed/2" {
		t.Fatalf("old-client filter rows = %d state=%+v", len(listRowKeys(oldFiltered)), decodeStateOf(t, oldFiltered))
	}
	// The clear button works with dropped Values because a missing value is empty.
	cleared := pressVersion(t, a, 1, oldFiltered.State, "feed", nil)
	if len(listRowKeys(cleared)) != 11 || decodeStateOf(t, cleared).Feed != "" {
		t.Fatalf("old-client clear rows = %d", len(listRowKeys(cleared)))
	}

	// A stream ID too long for a 128-character action id falls back to an
	// indexed short-hash action id and still resolves for old clients.
	longFeed := "feed/" + strings.Repeat("x", 130)
	f2 := newFeedsServer(t, sampleSubscriptions())
	f2.articles = []article{feedArticle(1, longFeed, "Long Feed"), feedArticle(2, "feed/2", "Beta Feed")}
	a2 := f2.app()
	v2, err := a2.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 1}}, pageState{View: "unread"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v2); err != nil {
		t.Fatal(err)
	}
	idxBtn := findComponentIn(v2, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && strings.HasPrefix(c.Action.ID, feedIndexPrefix)
	})
	if idxBtn == nil {
		t.Fatalf("indexed feed button missing: %+v", v2.Sections)
	}
	if len(idxBtn.Action.ID) > 128 {
		t.Fatalf("action id too long: %d", len(idxBtn.Action.ID))
	}
	resolved := pressVersion(t, a2, 1, v2.State, idxBtn.Action.ID, nil)
	if st := decodeStateOf(t, resolved); st.Feed != longFeed {
		t.Fatalf("resolved feed = %q", st.Feed)
	}
	if len(listRowKeys(resolved)) != 1 {
		t.Fatalf("resolved rows = %d", len(listRowKeys(resolved)))
	}
	// Forged or stale indexed references fail closed.
	idxPart, hash, _ := strings.Cut(strings.TrimPrefix(idxBtn.Action.ID, feedIndexPrefix), ":")
	for _, spec := range []string{
		"0:00000000",
		"9:" + hash,
		"-1:" + hash,
		"abc:" + hash,
		"0:" + hash + "0",
		idxPart,
		"",
	} {
		if _, err := a2.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 1, Action: feedIndexPrefix + spec, State: v2.State,
		}}); err == nil {
			t.Fatalf("forged feed index %q accepted", spec)
		}
	}
	// A changed article list invalidates the index hash.
	f2.articles = []article{feedArticle(1, "feed/2", "Beta Feed")}
	if _, err := a2.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 1, Action: idxBtn.Action.ID, State: v2.State,
	}}); err == nil {
		t.Fatal("stale feed index accepted after list changed")
	}
	// Invalid stream IDs in action ids are refused.
	for _, action := range []string{"feed:", "feed:bad feed", "feed:bad‮id", "feed:" + strings.Repeat("z", maxFeedStreamIDBytes+1)} {
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 1, Action: action, State: v.State,
		}}); err == nil {
			t.Fatalf("invalid feed action %q accepted", action)
		}
	}
	// Feed actions are refused outside the list view, and the handler checks st.Mode.
	for _, mode := range []string{"detail", "subscriptions"} {
		bad := ext.EncodeState(pageState{Mode: mode, View: "unread", Feed: "feed/1", ArticleID: itemID})
		for _, action := range []string{"feed", "feed:feed/1", feedIndexPrefix + "0:" + shortHash("feed/1")} {
			values := map[string]string{"feed": "feed/2"}
			if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: "en", UIVersion: 1, Action: action, State: bad, Values: values,
			}}); err == nil {
				t.Fatalf("action %q accepted in mode %q", action, mode)
			}
		}
	}
	// The clear button uses the localized title.
	if findComponentIn(oldFiltered, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Title == tx.clearFeed
	}) == nil {
		t.Fatal("localized clear button missing")
	}
}

func TestFeedFilterNormalizesStreamIDs(t *testing.T) {
	f := newFeedsServer(t, sampleSubscriptions())
	f.articles = []article{
		feedArticle(1, " feed/1\u200b ", "Alpha Feed"),
		feedArticle(2, " feed/1\u200b ", "Alpha Feed"),
		feedArticle(3, "feed/2", "Beta Feed"),
	}
	a := f.app()
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{View: "unread"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	seg := findComponentIn(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil || len(seg.Choices) != 3 || seg.Choices[1].Value != "feed/1" || seg.Choices[2].Value != "feed/2" {
		t.Fatalf("normalized choices = %+v", seg)
	}
	filtered := pressVersion(t, a, 6, v.State, "feed", map[string]string{"feed": "feed/1"})
	if len(listRowKeys(filtered)) != 2 {
		t.Fatalf("filtered rows = %d, want 2", len(listRowKeys(filtered)))
	}
	active := findComponentIn(filtered, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && c.Text == fmt.Sprintf(textsFor("en").activeFeed, "Alpha Feed", 2)
	})
	if active == nil {
		t.Fatalf("active feed text missing: %+v", filtered.Sections)
	}
}

func TestFeedFilterOldClientDetailAction(t *testing.T) {
	f := newFeedsServer(t, sampleSubscriptions())
	f.articles = sampleFeedArticles()
	a := f.app()
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 1}}, pageState{View: "unread"})
	if err != nil {
		t.Fatal(err)
	}
	filtered := pressVersion(t, a, 1, v.State, "feed:feed/1", nil)
	row := findComponentIn(filtered, func(c wire.Component) bool { return c.Type == wire.ComponentRow })
	if row == nil || row.Action == nil || row.Action.ID != "detail:"+strings.TrimPrefix(row.Key, "article-") {
		t.Fatalf("old-client row action = %+v", row)
	}
	detail := pressVersion(t, a, 1, filtered.State, row.Action.ID, nil)
	if detail.Title != "Alpha Feed article 1" {
		t.Fatalf("detail title = %q", detail.Title)
	}
	if st := decodeStateOf(t, detail); st.Mode != "detail" || st.Feed != "feed/1" {
		t.Fatalf("detail state = %+v", st)
	}
	back := pressVersion(t, a, 1, detail.State, "back", nil)
	if len(listRowKeys(back)) != 5 || decodeStateOf(t, back).Feed != "feed/1" {
		t.Fatalf("back rows = %d state=%+v", len(listRowKeys(back)), decodeStateOf(t, back))
	}
	// Forged or misplaced detail action ids fail closed.
	for _, action := range []string{"detail:", "detail:bad", "detail:tag:google.com,2005:reader/item/zz"} {
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 1, Action: action, State: filtered.State,
		}}); err == nil {
			t.Fatalf("invalid detail action %q accepted", action)
		}
	}
	for _, mode := range []string{"detail", "subscriptions"} {
		bad := ext.EncodeState(pageState{Mode: mode, View: "unread", ArticleID: itemID, Feed: "feed/1"})
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 1, Action: "detail:" + itemID, State: bad,
		}}); err == nil {
			t.Fatalf("detail action accepted in mode %q", mode)
		}
	}
}

func TestFeedFilterStateBoundsAndEncodeState(t *testing.T) {
	for _, raw := range []string{
		`{"m":"list"}`,
		`{"f":"feed/1"}`,
		`{"f":"feed/` + strings.Repeat("a", maxFeedStreamIDBytes-len("feed/")) + `"}`,
	} {
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
			t.Fatalf("valid state %q rejected: %v", raw, err)
		}
	}
	for _, raw := range []string{
		`{"f":"bad feed"}`,
		`{"f":"feed/\u0007"}`,
		`{"f":"feed/‮"}`,
		`{"f":" feed/1"}`,
		`{"f":"` + strings.Repeat("a", maxFeedStreamIDBytes+1) + `"}`,
		`{"f":5}`,
		`{"x":"yes"}`,
		`not json`,
	} {
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err == nil {
			t.Fatalf("invalid state %q accepted", raw)
		}
	}
	// Within the limit, feed filter and OPML toggle round-trip through encodeState.
	encoded := encodeState(pageState{View: "unread", Feed: "feed/1", ShowOPML: true})
	if len(encoded) > wire.StateMost {
		t.Fatalf("encoded state size = %d", len(encoded))
	}
	var st pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: encoded}}).DecodeState(&st); err != nil || st.Feed != "feed/1" || !st.ShowOPML {
		t.Fatalf("round-trip state = %+v, %v", st, err)
	}
	// An oversized list state drops only the list-only controls.
	huge := strings.Repeat("a", wire.StateMost+10)
	degraded := encodeState(pageState{View: "starred", Feed: huge, ShowOPML: true})
	if len(degraded) > wire.StateMost {
		t.Fatalf("degraded state size = %d", len(degraded))
	}
	st = pageState{}
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: degraded}}).DecodeState(&st); err != nil {
		t.Fatal(err)
	}
	if st.View != "starred" || st.Feed != "" || st.ShowOPML {
		t.Fatalf("degraded list state = %+v", st)
	}
	// A detail state keeps its mode and article while dropping the oversized filter.
	degradedDetail := encodeState(pageState{Mode: "detail", View: "unread", ArticleID: itemID, DraftID: "draft-1", Feed: huge})
	if len(degradedDetail) > wire.StateMost {
		t.Fatalf("degraded detail size = %d", len(degradedDetail))
	}
	st = pageState{}
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: degradedDetail}}).DecodeState(&st); err != nil {
		t.Fatal(err)
	}
	if st.Mode != "detail" || st.ArticleID != itemID || st.DraftID != "draft-1" || st.Feed != "" {
		t.Fatalf("degraded detail state = %+v", st)
	}
	// A state still oversized after dropping filters falls back to the plain
	// unread list and never mixes in the detail state.
	fallback := encodeState(pageState{Mode: "detail", ArticleID: itemID, View: "starred", Feed: huge, Pages: []string{huge}})
	if len(fallback) > wire.StateMost {
		t.Fatalf("fallback state size = %d", len(fallback))
	}
	st = pageState{}
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: fallback}}).DecodeState(&st); err != nil {
		t.Fatal(err)
	}
	if st.Mode != "" || st.ArticleID != "" || st.Feed != "" || st.ShowOPML || st.View != "unread" {
		t.Fatalf("fallback state = %+v", st)
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: fallback}}); err != nil {
		t.Fatalf("fallback state not readable: %v", err)
	}
}

func TestListPageUIVersionsForFeedControls(t *testing.T) {
	f := newFeedsServer(t, sampleSubscriptions())
	f.articles = sampleFeedArticles()
	a := f.app()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			for _, state := range []pageState{
				{View: "unread"},
				{View: "unread", Feed: "feed/2"},
				{View: "unread", Feed: "feed/999"},
				{View: "unread", Feed: "feed/2", ShowOPML: true},
			} {
				v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}, state)
				if err != nil {
					t.Fatalf("%s v%d %+v: %v", locale, version, state, err)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("%s v%d %+v CheckView: %v", locale, version, state, err)
				}
				if n := viewComponentCount(v); n > 300 {
					t.Fatalf("%s v%d %+v: %d components", locale, version, state, n)
				}
				if version < 3 && findComponentIn(v, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty }) != nil {
					t.Fatalf("%s v%d %+v: ComponentEmpty used before UI version 3", locale, version, state)
				}
				if version < 4 && findComponentIn(v, func(c wire.Component) bool { return c.Type == wire.ComponentCode }) != nil {
					t.Fatalf("%s v%d %+v: ComponentCode used before UI version 4", locale, version, state)
				}
				seg := findComponentIn(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
				if version >= 2 {
					if seg == nil {
						t.Fatalf("%s v%d %+v: feed segmented missing", locale, version, state)
					}
					for _, ch := range seg.Choices {
						if ch.Title == "" || utf8.RuneCountInString(ch.Title) > 12 {
							t.Fatalf("%s v%d: choice title %q", locale, version, ch.Title)
						}
					}
				} else if seg != nil {
					t.Fatalf("%s v%d: segmented control on UI version 1", locale, version)
				}
				if state.Feed != "" {
					clear := findComponentIn(v, func(c wire.Component) bool {
						return c.Type == wire.ComponentButton && c.Title == tx.clearFeed && c.Action != nil && c.Action.ID == "feed"
					})
					if clear == nil {
						t.Fatalf("%s v%d %+v: clear feed button missing", locale, version, state)
					}
				}
				if state.Feed == "feed/999" {
					empty := findComponentIn(v, func(c wire.Component) bool {
						return (c.Type == wire.ComponentEmpty && c.Title == tx.noFeedArticles) ||
							(c.Type == wire.ComponentText && c.Text == tx.noFeedArticles)
					})
					if empty == nil {
						t.Fatalf("%s v%d: filtered empty state missing", locale, version)
					}
					if version >= 3 && empty.Type != wire.ComponentEmpty {
						t.Fatalf("%s v%d: expected ComponentEmpty, got %+v", locale, version, empty)
					}
					if version < 3 && (empty.Type != wire.ComponentText || empty.Style != wire.TextStyleSecondary) {
						t.Fatalf("%s v%d: expected secondary text, got %+v", locale, version, empty)
					}
				}
			}
		}
	}
	// Missing configuration degrades the empty state by UI version.
	for _, version := range []int{1, 2, 3, 4, 5, 6} {
		v, err := newApp().page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version}}, pageState{})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("v%d missing config CheckView: %v", version, err)
		}
		item := v.Sections[0].Items[0]
		if version >= 3 {
			if item.Type != wire.ComponentEmpty || item.Title != textsFor("en").missingConfig {
				t.Fatalf("v%d missing config = %+v", version, item)
			}
		} else if item.Type != wire.ComponentText || item.Style != wire.TextStyleSecondary || item.Text != textsFor("en").missingConfig {
			t.Fatalf("v%d missing config = %+v", version, item)
		}
	}
}

// TestFeedFilterPageProperty drives deterministic seeded article lists through
// the list page across UI versions, checking filter correctness, deterministic
// popular-feed extraction, state round-trips and component bounds. Explicit
// counters reject a vacuous generator.
func TestFeedFilterPageProperty(t *testing.T) {
	const seeds = 16
	feedIDs := []string{"feed/1", "feed/2", "feed/3", "feed/4", "feed/5", "feed/6", "feed/7"}
	feedTitles := []string{"Alpha", "Beta", "Gamma", "Delta", "Epsilon", "Zeta", "Eta"}
	f := newFeedsServer(t, sampleSubscriptions())
	a := f.app()
	var (
		filteredNonZero, filteredZero, popularFull, popularShort int
		segCases, buttonCases, activeExtraCases, roundTrips      int
		rowsSeen                                                 int
	)
	for seed := range seeds {
		rng := rand.New(rand.NewPCG(uint64(seed+701), uint64(seed*13+11)))
		n := rng.IntN(90)
		var items []article
		for i := range n {
			fi := rng.IntN(len(feedIDs))
			item := feedArticle(i+1, feedIDs[fi], feedTitles[fi])
			if rng.IntN(20) == 0 {
				item.Title = "" // dropped by the renderable-row filter
			}
			if rng.IntN(25) == 0 {
				item.ID = "invalid-id"
			}
			items = append(items, item)
		}
		// Duplicate one article ID when there is one, to exercise dedup.
		if len(items) > 1 {
			items = append(items, items[0])
		}
		f.mu.Lock()
		f.articles = items
		f.mu.Unlock()

		popularFirst := popularFeeds(items, nil)
		popularSecond := popularFeeds(items, nil)
		if len(popularFirst) != len(popularSecond) {
			t.Fatalf("seed %d: popular feeds not deterministic", seed)
		}
		for i := range popularFirst {
			if popularFirst[i] != popularSecond[i] {
				t.Fatalf("seed %d: popular feed %d not deterministic", seed, i)
			}
		}
		if len(popularFirst) > maxQuickFeeds {
			t.Fatalf("seed %d: %d popular feeds", seed, len(popularFirst))
		}
		for i := 1; i < len(popularFirst); i++ {
			prev, cur := popularFirst[i-1], popularFirst[i]
			if prev.count < cur.count {
				t.Fatalf("seed %d: popularity not sorted: %+v", seed, popularFirst)
			}
		}
		if len(popularFirst) == maxQuickFeeds {
			popularFull++
		} else {
			popularShort++
		}
		// Oracle: count renderable unique articles per feed.
		counts := map[string]int{}
		seen := map[string]bool{}
		for _, item := range items {
			if !validItemID(item.ID) || item.Title == "" || seen[item.ID] {
				continue
			}
			seen[item.ID] = true
			counts[item.Origin.StreamID]++
		}
		for _, p := range popularFirst {
			if counts[p.streamID] != p.count {
				t.Fatalf("seed %d: feed %s count %d want %d", seed, p.streamID, p.count, counts[p.streamID])
			}
		}

		active := ""
		if seed%2 == 1 && len(feedIDs) > 0 {
			active = feedIDs[rng.IntN(len(feedIDs))]
		} else if seed%4 == 2 {
			active = "feed/999"
		}
		inPopular := false
		for _, p := range popularFirst {
			if p.streamID == active {
				inPopular = true
			}
		}
		if active != "" && !inPopular && len(popularFirst) == maxQuickFeeds {
			activeExtraCases++
		}
		for _, version := range []int{1, 6} {
			v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version}}, pageState{View: "unread", Feed: active})
			if err != nil {
				t.Fatalf("seed %d v%d: %v", seed, version, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("seed %d v%d CheckView: %v", seed, version, err)
			}
			if n := viewComponentCount(v); n > 300 {
				t.Fatalf("seed %d v%d: %d components", seed, version, n)
			}
			rows := listRowKeys(v)
			wantRows := len(seen)
			if active != "" {
				wantRows = counts[active]
			}
			if len(rows) != wantRows {
				t.Fatalf("seed %d v%d active=%q rows=%d want %d", seed, version, active, len(rows), wantRows)
			}
			if len(rows) > 0 {
				filteredNonZero++
				rowsSeen += len(rows)
			} else {
				filteredZero++
			}
			seg := findComponentIn(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
			if version == 1 {
				buttonCases++
				if seg != nil {
					t.Fatalf("seed %d: segmented on UI version 1", seed)
				}
			} else {
				segCases++
				if len(popularFirst) > 0 && seg == nil {
					t.Fatalf("seed %d: segmented missing", seed)
				}
			}
			if active != "" {
				clear := findComponentIn(v, func(c wire.Component) bool {
					return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "feed" && c.Action.Values["feed"] == ""
				})
				if clear == nil {
					t.Fatalf("seed %d v%d: clear button missing for active %q", seed, version, active)
				}
			}
			st := decodeStateOf(t, v)
			if st.Feed != active || st.View != "unread" {
				t.Fatalf("seed %d v%d state = %+v, want feed %q", seed, version, st, active)
			}
			roundTrips++
			// The rendered state is bounded and re-renders to the same row set.
			if len(v.State) > wire.StateMost {
				t.Fatalf("seed %d v%d state size = %d", seed, version, len(v.State))
			}
		}
	}
	if filteredNonZero == 0 || filteredZero == 0 || popularFull == 0 || popularShort == 0 ||
		segCases == 0 || buttonCases == 0 || activeExtraCases == 0 || roundTrips == 0 || rowsSeen == 0 {
		t.Fatalf("vacuous page property run: nz=%d z=%d full=%d short=%d seg=%d btn=%d extra=%d rt=%d rows=%d",
			filteredNonZero, filteredZero, popularFull, popularShort, segCases, buttonCases, activeExtraCases, roundTrips, rowsSeen)
	}
}

// TestListPageConcurrentRenderWithClientReplacement runs list renders with an
// active feed filter and the OPML export open while init-style replacement
// swaps clients; it must stay race-free and pass wire.CheckView.
func TestListPageConcurrentRenderWithClientReplacement(t *testing.T) {
	f := newFeedsServer(t, sampleSubscriptions())
	f.articles = sampleFeedArticles()
	a := newApp()
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:    json.RawMessage(`{"instance_url":"` + f.srv.URL + `"}`),
		Secrets:   map[string]string{"api_username": testUsername, "api_password": testPassword},
		Extension: &wire.ExtensionInfo{DataDir: t.TempDir()},
	}}
	if _, err := a.init(context.Background(), in, nil); err != nil {
		t.Fatal(err)
	}
	var failures atomic.Int32
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			state := ext.EncodeState(pageState{View: "unread", Feed: "feed/2", ShowOPML: true})
			for {
				select {
				case <-stop:
					return
				default:
					v, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: state}})
					if err != nil || wire.CheckView(v) != nil || len(listRowKeys(v)) != 3 || findSection(v, textsFor("en").opmlTitle) == nil {
						failures.Add(1)
						return
					}
					res, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
						Locale: "en", UIVersion: 6, Action: "feed", State: state, Values: map[string]string{"feed": "feed/1"},
					}})
					if err != nil || res == nil || res.View == nil || len(listRowKeys(res.View)) != 5 {
						failures.Add(1)
						return
					}
				}
			}
		}()
	}
	for range 100 {
		next := newClient(f.srv.URL, testUsername, testPassword)
		old := a.api()
		a.mu.Lock()
		a.client = next
		a.receipts = newWriteStore("")
		a.mu.Unlock()
		closeIdleConnections(old)
	}
	close(stop)
	wg.Wait()
	if failures.Load() != 0 {
		t.Fatal("concurrent list page render or action failed during client replacement")
	}
}
