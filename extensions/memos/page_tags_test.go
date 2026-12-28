package main

import (
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func notesSection(v *wire.View) *wire.Section {
	if v == nil || len(v.Sections) < 2 {
		if v != nil && len(v.Sections) == 1 {
			return &v.Sections[0]
		}
		return &wire.Section{}
	}
	return &v.Sections[len(v.Sections)-2]
}

func countComponents(v *wire.View) int {
	n := 0
	for _, sec := range v.Sections {
		for _, it := range sec.Items {
			n += max(1, len(it.Tiles)+len(it.Nodes)+len(it.Pins)+len(it.Markers))
		}
	}
	return n
}

var componentMinVersion = map[string]int{
	wire.ComponentText: 1, wire.ComponentMetric: 1, wire.ComponentProgress: 1, wire.ComponentRow: 1,
	wire.ComponentButton: 1, wire.ComponentLink: 1, wire.ComponentField: 1, wire.ComponentDivider: 1,
	wire.ComponentSegmented: 2, wire.ComponentMarkdown: 3, wire.ComponentTable: 3, wire.ComponentEmpty: 3, wire.ComponentLoading: 3,
	wire.ComponentHeader: 4, wire.ComponentBreadcrumb: 4, wire.ComponentFileTree: 4, wire.ComponentCode: 4,
	wire.ComponentDiff: 4, wire.ComponentCommentThread: 4, wire.ComponentComposer: 4,
}

func assertViewForVersion(t *testing.T, v *wire.View, version int) {
	t.Helper()
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("v%d CheckView: %v", version, err)
	}
	if len(v.State) > wire.StateMost {
		t.Fatalf("v%d state len=%d > %d", version, len(v.State), wire.StateMost)
	}
	if countComponents(v) > wire.ItemsMost {
		t.Fatalf("v%d components=%d > %d", version, countComponents(v), wire.ItemsMost)
	}
	for _, sec := range v.Sections {
		for _, it := range sec.Items {
			minVersion, ok := componentMinVersion[it.Type]
			if !ok {
				t.Fatalf("v%d unknown component type %q", version, it.Type)
			}
			if minVersion > version {
				t.Fatalf("v%d emitted component %q that needs v%d", version, it.Type, minVersion)
			}
		}
	}
}

func newTagPageFixture(t *testing.T, notes []memo) *app {
	t.Helper()
	a := &app{client: newClient("https://memos.example.com", testToken), username: "reader", creator: "users/reader", receipts: newWriteStore("")}
	a.client.http.Transport = checklistTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer "+testToken || r.URL.Host != "memos.example.com" ||
			strings.Contains(r.URL.String(), testToken) || r.Body != nil {
			t.Fatal("unexpected page tag request")
		}
		status := 200
		var body string
		if strings.HasPrefix(r.URL.Path, "/api/memos/") {
			id := strings.TrimPrefix(r.URL.Path, "/api/memos/")
			found := false
			for _, item := range notes {
				if memoID(item.Name) == id {
					raw, _ := json.Marshal(item)
					body = string(raw)
					found = true
					break
				}
			}
			if !found {
				status = 404
			}
		} else if r.URL.Path == "/api/memos" {
			q := r.URL.Query()
			if !strings.Contains(q.Get("filter"), `creator == "users/reader"`) {
				status = 400
			} else {
				page := 0
				unknownToken := false
				if tok := q.Get("pageToken"); tok != "" {
					if strings.HasPrefix(tok, "p") {
						if n, err := strconv.Atoi(strings.TrimPrefix(tok, "p")); err == nil {
							page = n + 1
						} else {
							unknownToken = true
						}
					} else {
						unknownToken = true
					}
				}
				if status == 200 && unknownToken {
					raw, _ := json.Marshal(memoPage{})
					body = string(raw)
				} else if status == 200 {
					var selected []memo
					pinnedOnly := strings.Contains(q.Get("filter"), "pinned == true")
					for _, item := range notes {
						if pinnedOnly && !item.Pinned {
							continue
						}
						selected = append(selected, item)
					}
					start := page * 50
					out := memoPage{}
					if start < len(selected) {
						end := min(start+50, len(selected))
						out.Memos = selected[start:end]
						if end < len(selected) {
							out.NextPageToken = fmt.Sprintf("p%d", page)
						}
					}
					raw, _ := json.Marshal(out)
					body = string(raw)
				}
			}
		} else {
			status = 404
		}
		return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	return a
}

func pageTagNotes() []memo {
	return []memo{
		{Name: "memos/n1", Creator: "users/reader", State: "NORMAL", Content: "# 标题\n讨论 #工作/复盘 和 #阅读", Tags: []string{"API"}, Snippet: "First", Pinned: true, UpdateTime: "2026-11-10T10:00:00Z"},
		{Name: "memos/n2", Creator: "users/reader", State: "NORMAL", Content: "只写 #工作/复盘 和 #工作台", Snippet: "Second", UpdateTime: "2026-11-09T10:00:00Z"},
		{Name: "memos/n3", Creator: "users/reader", State: "NORMAL", Content: "代码 `#notatag` 和 #阅读", Snippet: "Third", UpdateTime: "2026-11-08T10:00:00Z"},
		{Name: "memos/n4", Creator: "users/reader", State: "NORMAL", Content: "#工作", Snippet: "Fourth", UpdateTime: "2026-11-07T10:00:00Z"},
		{Name: "memos/foreign", Creator: "users/other", State: "NORMAL", Content: "#外来", Snippet: "Foreign", UpdateTime: "2026-11-06T10:00:00Z"},
	}
}

func findTagSection(v *wire.View) *wire.Section {
	for i := range v.Sections {
		if v.Sections[i].Title == textsFor("en").tags || v.Sections[i].Title == textsFor("zh-Hans").tags || v.Sections[i].Title == textsFor("ja").tags {
			return &v.Sections[i]
		}
	}
	return nil
}

func componentByType(sec *wire.Section, typ string) *wire.Component {
	for i := range sec.Items {
		if sec.Items[i].Type == typ {
			return &sec.Items[i]
		}
	}
	return nil
}

func TestPageTagFilterSelectsClearsAndSurvivesDetail(t *testing.T) {
	a := newTagPageFixture(t, pageTagNotes())
	req := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
	v, err := a.render(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	assertViewForVersion(t, v, 6)
	tagSec := findTagSection(v)
	if tagSec == nil {
		t.Fatal("missing tag filter section")
	}
	seg := componentByType(tagSec, wire.ComponentSegmented)
	if seg == nil || seg.Name != "tag" || seg.Value != allTagChoice || len(seg.Choices) != 5 || seg.Choices[0].Value != allTagChoice || seg.Choices[0].Title != "All tags" {
		t.Fatalf("unexpected segmented filter: %+v", seg)
	}
	if seg.Choices[1].Value != "工作/复盘" || seg.Choices[1].Title != "#工作/复盘" || seg.Choices[2].Value != "阅读" {
		t.Fatalf("tag order: %+v", seg.Choices)
	}
	for _, c := range seg.Choices {
		if c.Value == "外来" || strings.Contains(c.Title, "外来") {
			t.Fatalf("foreign note tag leaked into choices: %+v", seg.Choices)
		}
	}
	foreign, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "tag", State: v.State, Values: map[string]string{"tag": "外来"},
	}})
	if err != nil || foreign.View == nil {
		t.Fatalf("foreign tag action: %v", err)
	}
	assertViewForVersion(t, foreign.View, 6)
	if len(notesSection(foreign.View).Items) != 1 || componentByType(notesSection(foreign.View), wire.ComponentEmpty) == nil {
		t.Fatalf("foreign tag matched notes: %+v", notesSection(foreign.View).Items)
	}
	if got := len(notesSection(v).Items); got != 4 {
		t.Fatalf("unfiltered rows = %d, want 4", got)
	}

	// Tap a tag through the segmented control values.
	res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "tag", State: v.State, Values: map[string]string{"tag": "工作/复盘"},
	}})
	if err != nil || res.View == nil {
		t.Fatalf("tag action: %v %+v", err, res)
	}
	filtered := res.View
	assertViewForVersion(t, filtered, 6)
	var st pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: filtered.State}}).DecodeState(&st); err != nil || st.Tag != "工作/复盘" {
		t.Fatalf("state after tag action: %+v %v", st, err)
	}
	tagSec = findTagSection(filtered)
	if seg = componentByType(tagSec, wire.ComponentSegmented); seg == nil || seg.Value != "工作/复盘" {
		t.Fatalf("segmented value after filter: %+v", seg)
	}
	active := componentByType(tagSec, wire.ComponentText)
	if active == nil || !strings.Contains(active.Text, "#工作/复盘") || !strings.Contains(active.Text, "2") {
		t.Fatalf("active tag text: %+v", active)
	}
	clear := componentByType(tagSec, wire.ComponentButton)
	if clear == nil || clear.Action == nil || clear.Action.ID != "clear-tag" || clear.Title != "Clear tag filter" {
		t.Fatalf("clear button: %+v", clear)
	}
	rows := notesSection(filtered).Items
	if len(rows) != 2 || rows[0].Key != "memo-n1" || rows[1].Key != "memo-n2" {
		t.Fatalf("filtered rows: %+v", rows)
	}
	if notesSection(filtered).Title != "2 notes" {
		t.Fatalf("filtered title = %q", notesSection(filtered).Title)
	}

	// Open a matching note, then go back: the tag filter stays active.
	det, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "detail", State: filtered.State, Values: map[string]string{"id": "n1"},
	}})
	if err != nil || det.View == nil {
		t.Fatalf("detail action: %v %+v", err, det)
	}
	assertViewForVersion(t, det.View, 6)
	var dst pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: det.View.State}}).DecodeState(&dst); err != nil || dst.Tag != "工作/复盘" || dst.Mode != "detail" {
		t.Fatalf("detail state: %+v %v", dst, err)
	}
	back, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "back", State: det.View.State,
	}})
	if err != nil || back.View == nil {
		t.Fatalf("back action: %v %+v", err, back)
	}
	assertViewForVersion(t, back.View, 6)
	var bst pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: back.View.State}}).DecodeState(&bst); err != nil || bst.Tag != "工作/复盘" || bst.Mode != "" {
		t.Fatalf("back state lost tag: %+v %v", bst, err)
	}
	if got := len(notesSection(back.View).Items); got != 2 {
		t.Fatalf("back rows = %d, want 2 filtered rows", got)
	}
	if active = componentByType(findTagSection(back.View), wire.ComponentText); active == nil || !strings.Contains(active.Text, "#工作/复盘") {
		t.Fatalf("back lost active tag text: %+v", active)
	}

	// Clearing through the button restores every loaded note.
	cleared, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "clear-tag", State: back.View.State,
	}})
	if err != nil || cleared.View == nil {
		t.Fatalf("clear-tag: %v %+v", err, cleared)
	}
	assertViewForVersion(t, cleared.View, 6)
	if got := len(notesSection(cleared.View).Items); got != 4 {
		t.Fatalf("cleared rows = %d, want 4", got)
	}
	tagSec = findTagSection(cleared.View)
	if componentByType(tagSec, wire.ComponentText) != nil || componentByType(tagSec, wire.ComponentButton) != nil {
		t.Fatalf("cleared view kept active controls: %+v", tagSec)
	}
	if seg = componentByType(tagSec, wire.ComponentSegmented); seg == nil || seg.Value != allTagChoice {
		t.Fatalf("cleared segmented value: %+v", seg)
	}

	// Choosing the All choice clears the filter as well.
	all, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "tag", State: filtered.State, Values: map[string]string{"tag": allTagChoice},
	}})
	if err != nil || all.View == nil || len(notesSection(all.View).Items) != 4 {
		t.Fatalf("all choice: %v %+v", err, all)
	}

	// A row-style encoded action id (used before UI version 4) selects a tag too.
	rowAction, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 1, Action: "tag:阅读", State: v.State,
	}})
	if err != nil || rowAction.View == nil {
		t.Fatalf("row tag action: %v %+v", err, rowAction)
	}
	assertViewForVersion(t, rowAction.View, 1)
	if got := len(notesSection(rowAction.View).Items); got != 2 {
		t.Fatalf("row tag rows = %d, want 2", got)
	}
	if seg = componentByType(findTagSection(rowAction.View), wire.ComponentSegmented); seg != nil {
		t.Fatalf("v1 emitted segmented: %+v", seg)
	}
	if active = componentByType(findTagSection(rowAction.View), wire.ComponentText); active == nil || !strings.Contains(active.Text, "#阅读") {
		t.Fatalf("v1 active text: %+v", active)
	}
}

func TestPageTagFilterRejectsInvalidValuesAndStates(t *testing.T) {
	a := newTagPageFixture(t, pageTagNotes())
	for _, state := range []string{
		`{"t":"#工作"}`, `{"t":"工作/"}`, `{"t":"bad tag"}`, `{"t":"work\u202e"}`, `{"t":"a//b"}`,
		fmt.Sprintf(`{"t":%q}`, strings.Repeat("字", 65)),
	} {
		if _, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: state}}); err == nil {
			t.Fatalf("render accepted invalid tag state %s", state)
		}
	}
	validState := ext.EncodeState(pageState{Tag: "工作/复盘"})
	if v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: validState}}); err != nil {
		t.Fatalf("valid tag state rejected: %v", err)
	} else {
		assertViewForVersion(t, v, 6)
	}
	base := ext.EncodeState(pageState{})
	for _, tc := range []struct {
		action string
		values map[string]string
	}{
		{"tag", nil},
		{"tag", map[string]string{"tag": "#"}},
		{"tag", map[string]string{"tag": "工作/"}},
		{"tag", map[string]string{"tag": "bad tag"}},
		{"tag:", map[string]string{}},
		{"tag:work/", nil},
		{"tag:\u202e", nil},
		{"tag", map[string]string{"tag": strings.Repeat("字", 65)}},
		{"unknown", nil},
	} {
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6, Action: tc.action, State: base, Values: tc.values,
		}}); err == nil {
			t.Fatalf("action %q values %v accepted", tc.action, tc.values)
		}
	}
}

func TestPageTagFilterUIVersionCompatibilityAndBudget(t *testing.T) {
	a := newTagPageFixture(t, pageTagNotes())
	locales := []string{"en", "ja", "zh-Hans"}
	for version := 1; version <= 6; version++ {
		for _, locale := range locales {
			req := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}
			v, err := a.render(t.Context(), req)
			if err != nil {
				t.Fatalf("v%d %s: %v", version, locale, err)
			}
			assertViewForVersion(t, v, version)
			tagSec := findTagSection(v)
			if tagSec == nil {
				t.Fatalf("v%d %s missing tag section", version, locale)
			}
			seg := componentByType(tagSec, wire.ComponentSegmented)
			if version == 1 {
				if seg != nil {
					t.Fatalf("v1 %s emitted segmented", locale)
				}
				rows := 0
				for _, it := range tagSec.Items {
					if it.Type == wire.ComponentRow && strings.HasPrefix(it.Action.ID, "tag:") {
						rows++
					}
				}
				if rows != maxTagViewChips {
					t.Fatalf("v1 %s tag rows = %d, want %d", locale, rows, maxTagViewChips)
				}
			} else {
				if seg == nil {
					t.Fatalf("v%d %s missing segmented", version, locale)
				}
				if len(seg.Choices) < 2 || len(seg.Choices) > 5 {
					t.Fatalf("v%d %s choices = %d", version, locale, len(seg.Choices))
				}
				for _, c := range seg.Choices {
					if utf8.RuneCountInString(c.Title) > 12 {
						t.Fatalf("v%d %s choice title %q too long", version, locale, c.Title)
					}
				}
			}

			// Filtered and empty states for this version and locale.
			filtered, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: locale, UIVersion: version, Action: "tag", State: v.State, Values: map[string]string{"tag": "阅读"},
			}})
			if err != nil || filtered.View == nil {
				t.Fatalf("v%d %s filter: %v", version, locale, err)
			}
			assertViewForVersion(t, filtered.View, version)
			if len(notesSection(filtered.View).Items) != 2 {
				t.Fatalf("v%d %s filtered rows = %d", version, locale, len(notesSection(filtered.View).Items))
			}

			empty, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: locale, UIVersion: version, State: ext.EncodeState(pageState{Tag: "不存在"}),
			}})
			if err != nil {
				t.Fatalf("v%d %s empty: %v", version, locale, err)
			}
			assertViewForVersion(t, empty, version)
			emptyComp := componentByType(notesSection(empty), wire.ComponentEmpty)
			textComp := componentByType(notesSection(empty), wire.ComponentText)
			if version < 3 {
				if emptyComp != nil || textComp == nil || !strings.Contains(textComp.Text, textsFor(locale).noTagNotes) {
					t.Fatalf("v%d %s empty state not degraded: %+v", version, locale, notesSection(empty).Items)
				}
			} else if emptyComp == nil || emptyComp.Title != textsFor(locale).noTagNotes {
				t.Fatalf("v%d %s missing empty component: %+v", version, locale, notesSection(empty).Items)
			}

			// Detail and back keep the active tag at every version.
			det, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: locale, UIVersion: version, Action: "detail", State: filtered.View.State, Values: map[string]string{"id": "n1"},
			}})
			if err != nil || det.View == nil {
				t.Fatalf("v%d %s detail: %v", version, locale, err)
			}
			assertViewForVersion(t, det.View, version)
			back, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: locale, UIVersion: version, Action: "back", State: det.View.State,
			}})
			if err != nil || back.View == nil {
				t.Fatalf("v%d %s back: %v", version, locale, err)
			}
			assertViewForVersion(t, back.View, version)
			var st pageState
			if err := (&ext.UIRequest{UIParams: wire.UIParams{State: back.View.State}}).DecodeState(&st); err != nil || st.Tag != "阅读" {
				t.Fatalf("v%d %s back tag state: %+v %v", version, locale, st, err)
			}
			if len(notesSection(back.View).Items) != 2 {
				t.Fatalf("v%d %s back rows = %d", version, locale, len(notesSection(back.View).Items))
			}
		}
	}

	// No configuration: empty state degrades below UI version 3.
	unconfigured := newApp()
	for version := 1; version <= 6; version++ {
		v, err := unconfigured.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version}})
		if err != nil {
			t.Fatalf("v%d no config: %v", version, err)
		}
		assertViewForVersion(t, v, version)
		item := v.Sections[0].Items[0]
		if version < 3 && item.Type != wire.ComponentText {
			t.Fatalf("v%d no config type = %q", version, item.Type)
		}
		if version >= 3 && item.Type != wire.ComponentEmpty {
			t.Fatalf("v%d no config type = %q", version, item.Type)
		}
	}

	// 250 loaded notes plus the tag filter stay within the component budget.
	many := make([]memo, 0, 250)
	for i := range 250 {
		many = append(many, memo{
			Name:       fmt.Sprintf("memos/many-%d", i),
			Creator:    "users/reader",
			Content:    fmt.Sprintf("note %d #tag-%d #shared", i, i%20),
			Snippet:    fmt.Sprintf("note %d", i),
			UpdateTime: "2026-11-10T10:00:00Z",
		})
	}
	big := newTagPageFixture(t, many)
	for _, version := range []int{1, 6} {
		v, err := big.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version}})
		if err != nil {
			t.Fatal(err)
		}
		for range 4 {
			sec := notesSection(v)
			if sec.More == nil {
				t.Fatalf("v%d missing more at %d notes", version, len(sec.Items))
			}
			res, err := big.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: "en", UIVersion: version, Action: "more", State: v.State, Values: sec.More.Action.Values,
			}})
			if err != nil || res.View == nil {
				t.Fatalf("v%d more: %v", version, err)
			}
			v = res.View
			assertViewForVersion(t, v, version)
		}
		if got := len(notesSection(v).Items); got != 250 {
			t.Fatalf("v%d loaded rows = %d, want 250", version, got)
		}
		if countComponents(v) > 260 {
			t.Fatalf("v%d component count = %d", version, countComponents(v))
		}
		filtered, err := big.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: version, Action: "tag", State: v.State, Values: map[string]string{"tag": "tag-3"},
		}})
		if err != nil || filtered.View == nil {
			t.Fatalf("v%d big filter: %v", version, err)
		}
		assertViewForVersion(t, filtered.View, version)
		if got := len(notesSection(filtered.View).Items); got != 13 {
			t.Fatalf("v%d tag-3 rows = %d, want 13", version, got)
		}
	}
}

func TestPageTagFilterLongTagsActiveChoiceAndNearLimitState(t *testing.T) {
	longTag := "一个非常非常长的标签名字"
	if utf8.RuneCountInString("#"+longTag) <= 12 {
		t.Fatalf("test setup: tag %q is not longer than 12 runes", longTag)
	}
	notes := []memo{
		{Name: "memos/l1", Creator: "users/reader", State: "NORMAL", Content: "#" + longTag + " #a #b #c #d #e", Snippet: "long", UpdateTime: "2026-11-10T10:00:00Z"},
		{Name: "memos/l2", Creator: "users/reader", State: "NORMAL", Content: "#" + longTag + " #a", Snippet: "short", UpdateTime: "2026-11-09T10:00:00Z"},
	}
	a := newTagPageFixture(t, notes)
	for version := 1; version <= 6; version++ {
		v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version}})
		if err != nil {
			t.Fatal(err)
		}
		assertViewForVersion(t, v, version)
		tagSec := findTagSection(v)
		if componentByType(tagSec, wire.ComponentSegmented) != nil {
			t.Fatalf("v%d segmented shown although a top tag exceeds 12 characters", version)
		}
		rows := 0
		longRow := false
		for _, it := range tagSec.Items {
			if it.Type == wire.ComponentRow {
				rows++
				if it.Action == nil || !strings.HasPrefix(it.Action.ID, "tag:") {
					t.Fatalf("v%d long tag row action: %+v", version, it)
				}
				if it.Action.ID == "tag:"+longTag {
					longRow = true
				}
			}
		}
		if rows == 0 || rows > maxTagViewChips || !longRow {
			t.Fatalf("v%d row tag chips = %d longRow=%v", version, rows, longRow)
		}
		selected, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: version, Action: "tag:" + longTag, State: v.State,
		}})
		if err != nil || selected.View == nil {
			t.Fatalf("v%d select long tag: %v", version, err)
		}
		assertViewForVersion(t, selected.View, version)
		if rows := notesSection(selected.View).Items; len(rows) != 2 || rows[0].Key != "memo-l1" || rows[1].Key != "memo-l2" {
			t.Fatalf("v%d long tag rows: %+v", version, rows)
		}
		byValues, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: version, Action: "tag", State: v.State, Values: map[string]string{"tag": longTag},
		}})
		if err != nil || byValues.View == nil {
			t.Fatalf("v%d select long tag by values: %v", version, err)
		}
		assertViewForVersion(t, byValues.View, version)
		if rows := notesSection(byValues.View).Items; len(rows) != 2 {
			t.Fatalf("v%d long tag values rows: %d", version, len(rows))
		}
	}

	// An active tag outside the top four is kept as a segmented choice from UI version 2.
	shortNotes := []memo{
		{Name: "memos/s1", Creator: "users/reader", State: "NORMAL", Content: "#a #b #c #d #e", Snippet: "one", UpdateTime: "2026-11-10T10:00:00Z"},
		{Name: "memos/s2", Creator: "users/reader", State: "NORMAL", Content: "#a", Snippet: "two", UpdateTime: "2026-11-09T10:00:00Z"},
		{Name: "memos/s3", Creator: "users/reader", State: "NORMAL", Content: "#f", Snippet: "three", UpdateTime: "2026-11-08T10:00:00Z"},
		{Name: "memos/s4", Creator: "users/reader", State: "NORMAL", Content: "#g #h", Snippet: "four", UpdateTime: "2026-11-07T10:00:00Z"},
	}
	short := newTagPageFixture(t, shortNotes)
	for version := 1; version <= 6; version++ {
		v, err := short.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, State: ext.EncodeState(pageState{Tag: "h"})}})
		if err != nil {
			t.Fatal(err)
		}
		assertViewForVersion(t, v, version)
		tagSec := findTagSection(v)
		if version == 1 {
			if componentByType(tagSec, wire.ComponentSegmented) != nil {
				t.Fatalf("v1 emitted segmented")
			}
			if active := componentByType(tagSec, wire.ComponentText); active == nil || !strings.Contains(active.Text, "#h") {
				t.Fatalf("v1 active text: %+v", active)
			}
			continue
		}
		seg := componentByType(tagSec, wire.ComponentSegmented)
		if seg == nil || seg.Value != "h" {
			t.Fatalf("v%d active tag missing from segmented: %+v", version, seg)
		}
		found := false
		for _, c := range seg.Choices {
			if c.Value == "h" {
				found = true
			}
		}
		if !found {
			t.Fatalf("v%d active tag not in choices: %+v", version, seg.Choices)
		}
	}

	// Near-limit state keeps the active tag through detail and back.
	history := make([]string, 6)
	for i := range history {
		history[i] = fmt.Sprintf("h%d-%s", i, strings.Repeat("t", 1900))
	}
	near := pageState{Tag: "a", History: history, PageToken: "p-" + strings.Repeat("u", 1900), NextToken: "n-" + strings.Repeat("v", 900)}
	encoded := ext.EncodeState(near)
	if len(encoded) > wire.StateMost {
		t.Fatalf("near-limit state too large: %d", len(encoded))
	}
	det, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "detail", State: encoded, Values: map[string]string{"id": "l1"},
	}})
	if err != nil || det.View == nil {
		t.Fatalf("near-limit detail: %v", err)
	}
	assertViewForVersion(t, det.View, 6)
	var dst pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: det.View.State}}).DecodeState(&dst); err != nil || dst.Tag != "a" {
		t.Fatalf("near-limit detail state: %+v %v", dst, err)
	}
	back, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "back", State: det.View.State,
	}})
	if err != nil || back.View == nil {
		t.Fatalf("near-limit back: %v", err)
	}
	assertViewForVersion(t, back.View, 6)
	var bst pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: back.View.State}}).DecodeState(&bst); err != nil || bst.Tag != "a" {
		t.Fatalf("near-limit back state: %+v %v", bst, err)
	}
}

func TestPageTagFilterConcurrentRenderAndActions(t *testing.T) {
	a := newTagPageFixture(t, pageTagNotes())
	var wg sync.WaitGroup
	errCh := make(chan error, 16)
	for worker := range 8 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for iter := range 10 {
				version := 1 + (worker+iter)%6
				req := &ext.UIRequest{UIParams: wire.UIParams{Locale: []string{"en", "ja", "zh-Hans"}[worker%3], UIVersion: version}}
				v, err := a.render(t.Context(), req)
				if err != nil {
					errCh <- err
					return
				}
				if err := wire.CheckView(v); err != nil {
					errCh <- err
					return
				}
				action := "tag:阅读"
				values := map[string]string(nil)
				if worker%2 == 0 {
					action = "tag"
					values = map[string]string{"tag": "工作/复盘"}
				}
				res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
					Locale: req.Locale, UIVersion: version, Action: action, State: v.State, Values: values,
				}})
				if err != nil || res.View == nil {
					errCh <- fmt.Errorf("action %s: %v", action, err)
					return
				}
				if err := wire.CheckView(res.View); err != nil {
					errCh <- err
					return
				}
			}
		}(worker)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

func TestPageTagFilterPreservesFilterThroughEditCreateSearchViewAndMore(t *testing.T) {
	a := newTagPageFixture(t, pageTagNotes())
	for _, version := range []int{1, 6} {
		v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version}})
		if err != nil {
			t.Fatal(err)
		}
		filteredRes, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: version, Action: "tag", State: v.State, Values: map[string]string{"tag": "工作/复盘"},
		}})
		if err != nil || filteredRes.View == nil {
			t.Fatalf("v%d filter: %v", version, err)
		}
		filtered := filteredRes.View
		assertViewForVersion(t, filtered, version)
		if len(notesSection(filtered).Items) != 2 {
			t.Fatalf("v%d filtered rows = %d", version, len(notesSection(filtered).Items))
		}

		// Detail -> Edit -> Back keeps the active tag.
		det, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: version, Action: "detail", State: filtered.State, Values: map[string]string{"id": "n1"},
		}})
		if err != nil || det.View == nil {
			t.Fatalf("v%d detail: %v", version, err)
		}
		assertViewForVersion(t, det.View, version)
		editState := ""
		for _, it := range det.View.Sections[0].Items {
			if it.Action != nil && it.Action.ID == "edit" && it.Action.Push != nil {
				editState = it.Action.Push.State
			}
		}
		var editor *wire.View
		if editState != "" {
			editor, err = a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, State: editState}})
		} else {
			res, aerr := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: "en", UIVersion: version, Action: "edit", State: det.View.State,
			}})
			if aerr != nil {
				t.Fatalf("v%d edit action: %v", version, aerr)
			}
			editor = res.View
			err = nil
		}
		if err != nil || editor == nil {
			t.Fatalf("v%d edit view: %v", version, err)
		}
		assertViewForVersion(t, editor, version)
		back, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: version, Action: "back", State: editor.State,
		}})
		if err != nil || back.View == nil {
			t.Fatalf("v%d edit back: %v", version, err)
		}
		assertViewForVersion(t, back.View, version)
		var st pageState
		if err := (&ext.UIRequest{UIParams: wire.UIParams{State: back.View.State}}).DecodeState(&st); err != nil || st.Tag != "工作/复盘" {
			t.Fatalf("v%d edit back state: %+v %v", version, st, err)
		}
		if len(notesSection(back.View).Items) != 2 {
			t.Fatalf("v%d edit back rows = %d", version, len(notesSection(back.View).Items))
		}

		// Create -> Back keeps the active tag.
		createPush := ""
		for _, it := range filtered.Sections[len(filtered.Sections)-1].Items {
			if it.Action != nil && it.Action.ID == "create" && it.Action.Push != nil {
				createPush = it.Action.Push.State
			}
		}
		if createPush == "" {
			t.Fatalf("v%d missing create push", version)
		}
		cv, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, State: createPush}})
		if err != nil || cv == nil {
			t.Fatalf("v%d create view: %v", version, err)
		}
		assertViewForVersion(t, cv, version)
		cb, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: version, Action: "back", State: cv.State,
		}})
		if err != nil || cb.View == nil {
			t.Fatalf("v%d create back: %v", version, err)
		}
		assertViewForVersion(t, cb.View, version)
		st = pageState{}
		if err := (&ext.UIRequest{UIParams: wire.UIParams{State: cb.View.State}}).DecodeState(&st); err != nil || st.Tag != "工作/复盘" {
			t.Fatalf("v%d create back state: %+v %v", version, st, err)
		}
		if len(notesSection(cb.View).Items) != 2 {
			t.Fatalf("v%d create back rows = %d", version, len(notesSection(cb.View).Items))
		}

		// Search and view changes keep the active tag filter.
		sv, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: version, Action: "search", State: filtered.State, Values: map[string]string{"q": "讨论"},
		}})
		if err != nil || sv.View == nil {
			t.Fatalf("v%d search: %v", version, err)
		}
		assertViewForVersion(t, sv.View, version)
		st = pageState{}
		if err := (&ext.UIRequest{UIParams: wire.UIParams{State: sv.View.State}}).DecodeState(&st); err != nil || st.Tag != "工作/复盘" || st.Query != "讨论" {
			t.Fatalf("v%d search state: %+v %v", version, st, err)
		}
		if len(notesSection(sv.View).Items) != 2 {
			t.Fatalf("v%d search rows = %d", version, len(notesSection(sv.View).Items))
		}
		pv, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: version, Action: "view", State: filtered.State, Values: map[string]string{"view": "pinned"},
		}})
		if err != nil || pv.View == nil {
			t.Fatalf("v%d view: %v", version, err)
		}
		assertViewForVersion(t, pv.View, version)
		st = pageState{}
		if err := (&ext.UIRequest{UIParams: wire.UIParams{State: pv.View.State}}).DecodeState(&st); err != nil || st.Tag != "工作/复盘" || st.View != "pinned" {
			t.Fatalf("v%d view state: %+v %v", version, st, err)
		}
		if rows := notesSection(pv.View).Items; len(rows) != 1 || rows[0].Key != "memo-n1" {
			t.Fatalf("v%d pinned rows: %+v", version, rows)
		}
	}

	// Load more keeps the active tag filter across pages.
	many := make([]memo, 0, 101)
	for i := range 101 {
		many = append(many, memo{
			Name: fmt.Sprintf("memos/mm-%d", i), Creator: "users/reader", State: "NORMAL",
			Content: fmt.Sprintf("note %d #shared", i), Snippet: fmt.Sprintf("note %d", i), UpdateTime: "2026-11-10T10:00:00Z",
		})
	}
	big := newTagPageFixture(t, many)
	v, err := big.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3}})
	if err != nil {
		t.Fatal(err)
	}
	filteredRes, err := big.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 3, Action: "tag", State: v.State, Values: map[string]string{"tag": "shared"},
	}})
	if err != nil || filteredRes.View == nil {
		t.Fatalf("many filter: %v", err)
	}
	cur := filteredRes.View
	if len(notesSection(cur).Items) != 50 || notesSection(cur).More == nil {
		t.Fatalf("many filtered initial rows=%d more=%v", len(notesSection(cur).Items), notesSection(cur).More)
	}
	res, err := big.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 3, Action: "more", State: cur.State, Values: notesSection(cur).More.Action.Values,
	}})
	if err != nil || res.View == nil {
		t.Fatalf("many more: %v", err)
	}
	assertViewForVersion(t, res.View, 3)
	var st pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: res.View.State}}).DecodeState(&st); err != nil || st.Tag != "shared" {
		t.Fatalf("many more state: %+v %v", st, err)
	}
	if len(notesSection(res.View).Items) != 100 {
		t.Fatalf("many more rows = %d, want 100", len(notesSection(res.View).Items))
	}
}

func TestPageTagFilterSixtyFourRuneTagAndLargeNoteBudget(t *testing.T) {
	tag64 := strings.Repeat("长", maxTagRunes)
	notes := []memo{
		{Name: "memos/big", Creator: "users/reader", State: "NORMAL", Content: strings.Repeat("x\n", 1<<20), Snippet: "big", UpdateTime: "2026-11-10T10:00:00Z"},
		{Name: "memos/t64", Creator: "users/reader", State: "NORMAL", Content: "#" + tag64, Snippet: "t64", UpdateTime: "2026-11-09T10:00:00Z"},
	}
	budget := maxTagViewBytes
	if got := memoTagsBudget(notes[0], &budget); len(got) != 0 {
		t.Fatalf("large note tags: %v", got)
	}
	if budget < maxTagViewBytes-maxTagNoteBytes-8 || budget > maxTagViewBytes {
		t.Fatalf("budget charged %d, want about %d", maxTagViewBytes-budget, maxTagNoteBytes)
	}
	a := newTagPageFixture(t, notes)
	v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}})
	if err != nil {
		t.Fatal(err)
	}
	assertViewForVersion(t, v, 6)
	tagSec := findTagSection(v)
	if componentByType(tagSec, wire.ComponentSegmented) != nil {
		t.Fatal("segmented shown for 64-rune tag")
	}
	foundRow := false
	for _, it := range tagSec.Items {
		if it.Type == wire.ComponentRow && it.Action != nil && it.Action.ID == "tag:"+tag64 {
			foundRow = true
		}
	}
	if !foundRow {
		t.Fatalf("missing 64-rune tag row: %+v", tagSec.Items)
	}
	selected, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "tag:" + tag64, State: v.State,
	}})
	if err != nil || selected.View == nil {
		t.Fatalf("select 64-rune tag: %v", err)
	}
	assertViewForVersion(t, selected.View, 6)
	var st pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: selected.View.State}}).DecodeState(&st); err != nil || st.Tag != tag64 {
		t.Fatalf("64-rune state: %+v %v", st, err)
	}
	if rows := notesSection(selected.View).Items; len(rows) != 1 || rows[0].Key != "memo-t64" {
		t.Fatalf("64-rune rows: %+v", rows)
	}
	byValues, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "tag", State: v.State, Values: map[string]string{"tag": tag64},
	}})
	if err != nil || byValues.View == nil {
		t.Fatalf("64-rune values action: %v", err)
	}
	assertViewForVersion(t, byValues.View, 6)
}

func TestPageTagStateBoundsAndFitBoundedState(t *testing.T) {
	history := make([]string, 9)
	for i := range history {
		history[i] = strings.Repeat("h", 1800)
	}
	st := pageState{Tag: "工作/复盘", History: history, PageToken: strings.Repeat("p", 1800), Query: "q", View: "recent"}
	if len(ext.EncodeState(st)) <= wire.StateMost {
		t.Fatalf("test setup: state len=%d <= StateMost", len(ext.EncodeState(st)))
	}
	fit := fitBoundedState(st)
	if len(ext.EncodeState(fit)) > wire.StateMost || fit.Tag != "工作/复盘" || fit.History != nil || fit.PageToken != "" {
		t.Fatalf("fitBoundedState kept pagination or lost tag: %+v", fit)
	}
	st2 := pageState{Tag: "工作", Query: "q", View: "recent", Content: strings.Repeat("<", 3000)}
	fit2 := fitBoundedState(st2)
	if len(ext.EncodeState(fit2)) > wire.StateMost || fit2.Tag != "" || fit2.Content != "" || fit2.Query != "" || fit2.View != "" {
		t.Fatalf("fitBoundedState did not clear escaped content: %+v", fit2)
	}

	// A raw state under StateMost can re-encode past it because JSON escapes '<'.
	rawState := `{"t":"工作","c":"` + strings.Repeat("<", 10000) + `"}`
	if len(rawState) > wire.StateMost {
		t.Fatalf("test setup: raw state len=%d > StateMost", len(rawState))
	}
	a := newTagPageFixture(t, pageTagNotes())
	v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: rawState}})
	if err != nil || v == nil {
		t.Fatalf("render escaped content state: %v", err)
	}
	assertViewForVersion(t, v, 6)
	tagged, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "tag", State: rawState, Values: map[string]string{"tag": "工作/复盘"},
	}})
	if err != nil || tagged.View == nil {
		t.Fatalf("tag action on escaped content state: %v", err)
	}
	assertViewForVersion(t, tagged.View, 6)
	det, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "detail", State: rawState, Values: map[string]string{"id": "n1"},
	}})
	if err != nil || det.View == nil {
		t.Fatalf("detail action on escaped content state: %v", err)
	}
	assertViewForVersion(t, det.View, 6)
	back, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "back", State: det.View.State,
	}})
	if err != nil || back.View == nil {
		t.Fatalf("back after escaped content detail: %v", err)
	}
	assertViewForVersion(t, back.View, 6)
}

func TestPageTagStateSeededProperty(t *testing.T) {
	const seeds = 16
	const steps = 20
	a := newTagPageFixture(t, pageTagNotes())
	locales := []string{"en", "ja", "zh-Hans"}
	tagValues := []string{"工作/复盘", "阅读", "API", "工作", "不存在"}
	var tagActions, clearActions, detailActions, backActions, rowActions int
	for seed := range seeds {
		rng := rand.New(rand.NewPCG(uint64(seed)+21, uint64(seed)*0x9e3779b97f4a7c15+29))
		version := 1 + seed%6
		locale := locales[seed%3]
		v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}})
		if err != nil {
			t.Fatalf("seed %d render: %v", seed, err)
		}
		expectedTag := ""
		for step := range steps {
			assertViewForVersion(t, v, version)
			var st pageState
			if err := (&ext.UIRequest{UIParams: wire.UIParams{State: v.State}}).DecodeState(&st); err != nil || st.Tag != expectedTag {
				t.Fatalf("seed %d step %d state tag=%q want=%q err=%v", seed, step, st.Tag, expectedTag, err)
			}
			action := ""
			values := map[string]string(nil)
			switch rng.IntN(5) {
			case 0:
				action = "tag"
				values = map[string]string{"tag": tagValues[rng.IntN(len(tagValues))]}
				expectedTag = values["tag"]
				tagActions++
			case 1:
				action = "clear-tag"
				expectedTag = ""
				clearActions++
			case 2:
				action = "detail"
				values = map[string]string{"id": "n1"}
				detailActions++
			case 3:
				action = "back"
				backActions++
			case 4:
				tag := tagValues[rng.IntN(len(tagValues))]
				action = "tag:" + tag
				expectedTag = tag
				rowActions++
			}
			res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: locale, UIVersion: version, Action: action, State: v.State, Values: values,
			}})
			if err != nil || res.View == nil {
				t.Fatalf("seed %d step %d action %q: %v", seed, step, action, err)
			}
			v = res.View
		}
	}
	if tagActions < seeds || clearActions < seeds || detailActions < seeds || backActions < seeds || rowActions < seeds {
		t.Fatalf("anti-vacuity gate failed: tag=%d clear=%d detail=%d back=%d row=%d", tagActions, clearActions, detailActions, backActions, rowActions)
	}
}
