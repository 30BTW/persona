package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func markdownApp(t *testing.T, item issue) *app {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/issues/42.json" && r.URL.Query().Get("include") == "journals" {
			_ = json.NewEncoder(w).Encode(map[string]any{"issue": item})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	return &app{client: newClient(srv.URL, testToken), receipts: newWriteStore(""), now: dueTestNow}
}

func fullBriefIssue() issue {
	return issue{
		ID:          42,
		Subject:     "Preserve reading context",
		Description: "Keep source context.\nSecond line of the description.",
		Project:     namedResource{ID: 7, Name: "Reading"},
		Tracker:     namedResource{ID: 1, Name: "Feature"},
		Status:      namedResource{ID: 1, Name: "New"},
		Priority:    namedResource{ID: 2, Name: "High"},
		DueDate:     "2026-11-30",
		DoneRatio:   20,
		Journals: []journal{
			{ID: 1, User: namedResource{ID: 3, Name: "Ann"}, CreatedOn: "2026-11-10T11:00:00Z", Notes: "Keep the original context."},
			{ID: 2, User: namedResource{ID: 4, Name: "Bob"}, CreatedOn: "2026-11-11T11:00:00Z", Notes: "Private note already returned.", PrivateNotes: true},
		},
	}
}

func markdownSection(v *wire.View) *wire.Section {
	if v == nil {
		return nil
	}
	for i := range v.Sections {
		if v.Sections[i].Title != "" && len(v.Sections[i].Items) > 0 {
			first := v.Sections[i].Items[0]
			if first.Type == wire.ComponentCode || (first.Type == wire.ComponentText && first.Style == wire.TextStyleCode) {
				return &v.Sections[i]
			}
		}
	}
	return nil
}

func TestMarkdownBriefToggleAndExportAcrossUIVersionsAndLocales(t *testing.T) {
	item := fullBriefIssue()
	a := markdownApp(t, item)
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for _, version := range []int{1, 3, 4, 6} {
			base, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: locale, UIVersion: version,
				State: ext.EncodeState(pageState{Mode: "detail", IssueID: 42}),
			}})
			if err != nil {
				t.Fatalf("%s v%d detail: %v", locale, version, err)
			}
			if err := wire.CheckView(base); err != nil {
				t.Fatalf("%s v%d detail CheckView: %v", locale, version, err)
			}
			if markdownSection(base) != nil {
				t.Fatalf("%s v%d markdown visible before toggle", locale, version)
			}
			toggle := findComponent(base.Sections[0].Items, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
			})
			if toggle == nil || toggle.Title != tx.showMarkdown {
				t.Fatalf("%s v%d toggle = %+v", locale, version, toggle)
			}
			shown, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: locale, UIVersion: version, Action: "markdown", State: base.State,
			}})
			if err != nil || shown.View == nil {
				t.Fatalf("%s v%d toggle on: %v %+v", locale, version, err, shown)
			}
			if err := wire.CheckView(shown.View); err != nil {
				t.Fatalf("%s v%d toggle on CheckView: %v", locale, version, err)
			}
			st := decodePageState(t, shown.View.State)
			if st.Mode != "detail" || st.IssueID != 42 || !st.ShowMarkdown {
				t.Fatalf("%s v%d state after toggle on = %+v", locale, version, st)
			}
			toggleOff := findComponent(shown.View.Sections[0].Items, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
			})
			if toggleOff == nil || toggleOff.Title != tx.hideMarkdown {
				t.Fatalf("%s v%d hide toggle = %+v", locale, version, toggleOff)
			}
			sec := sectionByTitle(shown.View, tx.markdownTitle)
			if sec == nil || len(sec.Items) == 0 {
				t.Fatalf("%s v%d markdown section = %+v", locale, version, sec)
			}
			code := sec.Items[0]
			if version >= minCodeUIVersion {
				if code.Type != wire.ComponentCode || code.Language != "markdown" {
					t.Fatalf("%s v%d markdown component = %+v", locale, version, code)
				}
			} else if code.Type != wire.ComponentText || code.Style != wire.TextStyleCode {
				t.Fatalf("%s v%d markdown fallback component = %+v", locale, version, code)
			}
			text := code.Text
			if utf8.RuneCountInString(text) > maxMarkdownRunes || len(text) > maxMarkdownBytes {
				t.Fatalf("%s v%d export bounds exceeded: runes=%d bytes=%d", locale, version, utf8.RuneCountInString(text), len(text))
			}
			header := fmt.Sprintf(tx.markdownHeader, "42", "Preserve reading context")
			if !strings.HasPrefix(text, header) {
				t.Fatalf("%s v%d header missing:\n%s", locale, version, text)
			}
			for _, want := range []string{
				fmt.Sprintf(tx.markdownProject, "Reading"),
				fmt.Sprintf(tx.markdownTracker, "Feature"),
				fmt.Sprintf(tx.markdownStatus, "New"),
				fmt.Sprintf(tx.markdownPriority, "High"),
				fmt.Sprintf(tx.markdownProgress, 20),
				fmt.Sprintf(tx.markdownDeadline, "2026-11-30"),
				tx.markdownDescription,
				"Keep source context.",
				"Second line of the description.",
				tx.markdownJournals,
				"Ann",
				"Keep the original context.",
				"Bob",
				"Private note already returned.",
			} {
				if !strings.Contains(text, want) {
					t.Fatalf("%s v%d missing %q in:\n%s", locale, version, want, text)
				}
			}
			if locale != "en" {
				for _, englishOnly := range []string{"Project: Reading", "Tracker: Feature", "Status: New", "Priority: High", "Progress: 20%", "Due date: 2026-11-30", "## Description", "## Journals"} {
					if strings.Contains(text, englishOnly) {
						t.Fatalf("%s v%d kept hardcoded English label %q:\n%s", locale, version, englishOnly, text)
					}
				}
			}
			hidden, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: locale, UIVersion: version, Action: "markdown", State: shown.View.State,
			}})
			if err != nil || hidden.View == nil {
				t.Fatalf("%s v%d toggle off: %v %+v", locale, version, err, hidden)
			}
			if st := decodePageState(t, hidden.View.State); st.ShowMarkdown {
				t.Fatalf("%s v%d state still shows markdown", locale, version)
			}
			if markdownSection(hidden.View) != nil {
				t.Fatalf("%s v%d markdown still visible after hide", locale, version)
			}
		}
	}
}

func TestMarkdownBriefHiddenWhenNoContent(t *testing.T) {
	a := markdownApp(t, issue{ID: 42, Project: namedResource{ID: 7, Name: "Reading"}})
	detail, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{Mode: "detail", IssueID: 42}),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if findComponent(detail.Sections[0].Items, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
	}) != nil {
		t.Fatalf("empty issue rendered markdown toggle: %+v", detail.Sections[0].Items)
	}
	shown, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "markdown", State: detail.State,
	}})
	if err != nil || shown.View == nil {
		t.Fatalf("toggle on empty issue: %v %+v", err, shown)
	}
	if err := wire.CheckView(shown.View); err != nil {
		t.Fatal(err)
	}
	if st := decodePageState(t, shown.View.State); st.ShowMarkdown {
		t.Fatalf("empty issue state kept ShowMarkdown: %+v", st)
	}
	if markdownSection(shown.View) != nil {
		t.Fatal("empty issue rendered markdown section")
	}
}

func TestBriefLineWriterSeparatorAndWholeLineLimits(t *testing.T) {
	var w briefLineWriter
	w.add("alpha")
	w.add("beta")
	if w.b.String() != "alpha\nbeta" || w.shown != 2 || w.total != 2 {
		t.Fatalf("writer = %q shown=%d total=%d", w.b.String(), w.shown, w.total)
	}
	var empty briefLineWriter
	empty.add("")
	if empty.b.String() != "" || empty.shown != 1 {
		t.Fatalf("empty first line = %q shown=%d", empty.b.String(), empty.shown)
	}
	empty.add("beta")
	if empty.b.String() != "\nbeta" || empty.shown != 2 {
		t.Fatalf("separator after empty first line = %q shown=%d", empty.b.String(), empty.shown)
	}
	var runes briefLineWriter
	for runes.total < 10 {
		runes.add(strings.Repeat("字", 100))
	}
	if runes.shown != 6 || runes.total != 10 || runes.b.Len() > maxMarkdownBytes {
		t.Fatalf("rune boundary writer shown=%d total=%d full=%v len=%d", runes.shown, runes.total, runes.full, runes.b.Len())
	}
	var bytesWriter briefLineWriter
	for bytesWriter.total < 10 {
		bytesWriter.add(strings.Repeat("a", 400))
	}
	if bytesWriter.shown != 4 || bytesWriter.total != 10 || utf8.RuneCountInString(bytesWriter.b.String()) > maxMarkdownRunes {
		t.Fatalf("byte boundary writer shown=%d total=%d bytes=%d", bytesWriter.shown, bytesWriter.total, bytesWriter.b.Len())
	}
	var exact briefLineWriter
	exact.add(strings.Repeat("a", 1000))
	exact.add(strings.Repeat("a", 999))
	if exact.b.Len() != 2000 || exact.shown != 2 {
		t.Fatalf("exact byte limit writer bytes=%d shown=%d", exact.b.Len(), exact.shown)
	}
	exact.add("overflow")
	exact.add("another")
	if exact.shown != 2 || exact.total != 4 {
		t.Fatalf("lines after full = shown %d total %d", exact.shown, exact.total)
	}
}

func TestMarkdownBriefTruncatesAtWholeLineBoundariesForRunesAndBytes(t *testing.T) {
	var body strings.Builder
	for i := 0; i < 500; i++ {
		fmt.Fprintf(&body, "line %03d with enough text", i)
		if i < 499 {
			body.WriteByte('\n')
		}
	}
	md := buildMarkdownBrief(issue{ID: 42, Subject: "Many lines", Description: body.String()}, textsFor("en"), "")
	if !md.Truncated || md.Text == "" {
		t.Fatalf("brief truncation = %+v", md)
	}
	if utf8.RuneCountInString(md.Text) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
		t.Fatalf("brief bounds exceeded: runes=%d bytes=%d", utf8.RuneCountInString(md.Text), len(md.Text))
	}
	if got := strings.Count(md.Text, "\n") + 1; md.Shown != got {
		t.Fatalf("shown lines = %d, newline count + 1 = %d", md.Shown, got)
	}
	for _, line := range strings.Split(md.Text, "\n") {
		if strings.HasPrefix(line, "line ") && !strings.Contains(line, "with enough text") {
			t.Fatalf("partial line emitted: %q", line)
		}
	}

	cjk := strings.Repeat(strings.Repeat("字", 30)+"\n", 100)
	mdCJK := buildMarkdownBrief(issue{ID: 42, Subject: "CJK", Description: cjk}, textsFor("en"), "")
	if utf8.RuneCountInString(mdCJK.Text) > maxMarkdownRunes || len(mdCJK.Text) > maxMarkdownBytes {
		t.Fatalf("CJK brief bounds exceeded: runes=%d bytes=%d", utf8.RuneCountInString(mdCJK.Text), len(mdCJK.Text))
	}
	if !mdCJK.Truncated {
		t.Fatal("CJK brief was not marked truncated")
	}

	oversized := "short line\n" + strings.Repeat("x", 3000)
	mdBig := buildMarkdownBrief(issue{ID: 42, Subject: "Big", Description: oversized}, textsFor("en"), "")
	if !mdBig.Truncated || !strings.Contains(mdBig.Text, "short line") || strings.Contains(mdBig.Text, "xxxx") {
		t.Fatalf("oversized line brief = %+v", mdBig)
	}

	mdTitle := buildMarkdownBrief(issue{ID: 42, Subject: strings.Repeat("名", 2500), Description: "Body"}, textsFor("en"), "")
	if !mdTitle.Truncated || utf8.RuneCountInString(mdTitle.Text) > maxMarkdownRunes || len(mdTitle.Text) > maxMarkdownBytes {
		t.Fatalf("long title brief = truncated:%v runes:%d bytes:%d", mdTitle.Truncated, utf8.RuneCountInString(mdTitle.Text), len(mdTitle.Text))
	}
}

func TestMarkdownBriefRedactsSplitSecretsAndPreservesNewlines(t *testing.T) {
	clearProxyEnv(t)
	token := testToken
	split := token[:5] + "\u200b" + token[5:]
	item := issue{
		ID:          42,
		Subject:     "Issue " + split,
		Description: "first " + split + "\nsecond https://user:pass@redmine.example/x Authorization: Bearer abc123456789",
		Project:     namedResource{ID: 7, Name: "Reading " + split},
		Journals: []journal{
			{ID: 1, User: namedResource{ID: 3, Name: "Ann " + split}, Notes: "note " + split + "\nmore https://u:secretpass@redmine.example/y"},
		},
	}
	md := buildMarkdownBrief(item, textsFor("en"), token)
	for _, leaked := range []string{token, split, "user:pass", "abc123456789", "secretpass", "u:secretpass", "\u200b"} {
		if strings.Contains(md.Text, leaked) {
			t.Fatalf("brief leaked %q:\n%s", leaked, md.Text)
		}
	}
	if !strings.Contains(md.Text, "[REDACTED]") || !strings.Contains(md.Text, "\nsecond https://[REDACTED]@redmine.example/x Authorization: [REDACTED]") {
		t.Fatalf("brief redaction or line breaks wrong:\n%s", md.Text)
	}
	if !strings.Contains(md.Text, "\n  more https://[REDACTED]@redmine.example/y") {
		t.Fatalf("brief journal redaction wrong:\n%s", md.Text)
	}
}

func TestMarkdownBriefLocalizedTruncationNotice(t *testing.T) {
	var body strings.Builder
	for i := 0; i < 400; i++ {
		fmt.Fprintf(&body, "- step %d", i)
		if i < 399 {
			body.WriteByte('\n')
		}
	}
	item := issue{ID: 42, Subject: "Long issue", Description: body.String(), Project: namedResource{ID: 7, Name: "Reading"}}
	a := markdownApp(t, item)
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: locale, UIVersion: 6,
			State: ext.EncodeState(pageState{Mode: "detail", IssueID: 42, ShowMarkdown: true}),
		}})
		if err != nil {
			t.Fatalf("%s: %v", locale, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s CheckView: %v", locale, err)
		}
		sec := sectionByTitle(v, tx.markdownTitle)
		if sec == nil || len(sec.Items) != 2 {
			t.Fatalf("%s markdown section = %+v", locale, sec)
		}
		md := buildMarkdownBrief(item, tx, testToken)
		wantNotice := fmt.Sprintf(tx.markdownTruncated, md.Shown, md.Total)
		if sec.Items[1].Text != wantNotice {
			t.Fatalf("%s notice = %q, want %q", locale, sec.Items[1].Text, wantNotice)
		}
		if md.Shown >= md.Total {
			t.Fatalf("%s truncation counts = %d/%d", locale, md.Shown, md.Total)
		}
	}
}

func TestMarkdownBriefLocalizedLabelsAndNone(t *testing.T) {
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		md := buildMarkdownBrief(issue{ID: 42, Description: "Body"}, tx, "")
		for _, want := range []string{
			fmt.Sprintf(tx.markdownHeaderUntitled, "42"),
			fmt.Sprintf(tx.markdownProject, tx.markdownNone),
			fmt.Sprintf(tx.markdownTracker, tx.markdownNone),
			fmt.Sprintf(tx.markdownStatus, tx.markdownNone),
			fmt.Sprintf(tx.markdownPriority, tx.markdownNone),
			fmt.Sprintf(tx.markdownProgress, 0),
			fmt.Sprintf(tx.markdownDeadline, tx.markdownNone),
			tx.markdownDescription,
			"Body",
		} {
			if !strings.Contains(md.Text, want) {
				t.Fatalf("%s brief missing %q:\n%s", locale, want, md.Text)
			}
		}
		if strings.Contains(md.Text, tx.markdownJournals) {
			t.Fatalf("%s brief included empty journals section:\n%s", locale, md.Text)
		}
		titleOnly := buildMarkdownBrief(issue{ID: 42, Subject: "Only title"}, tx, "")
		if !strings.HasPrefix(titleOnly.Text, fmt.Sprintf(tx.markdownHeader, "42", "Only title")) {
			t.Fatalf("untitled header wrong:\n%s", titleOnly.Text)
		}
		if strings.Contains(titleOnly.Text, tx.markdownDescription) || strings.Contains(titleOnly.Text, tx.markdownJournals) {
			t.Fatalf("%s brief included empty sections:\n%s", locale, titleOnly.Text)
		}
	}
}

func TestDetailComponentCountFitsItemsMost(t *testing.T) {
	huge := fullBriefIssue()
	huge.Description = strings.Repeat("step\n", 500)
	huge.Journals = notes(2000, "\nline")
	a := markdownApp(t, huge)
	for _, version := range []int{3, 4, 6} {
		for _, show := range []bool{false, true} {
			v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: "en", UIVersion: version,
				State: ext.EncodeState(pageState{Mode: "detail", IssueID: 42, ShowMarkdown: show}),
			}})
			if err != nil {
				t.Fatalf("v%d show=%v: %v", version, show, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("v%d show=%v CheckView: %v", version, show, err)
			}
			if n := viewItemCount(v); n > maxViewItems || n > wire.ItemsMost {
				t.Fatalf("v%d show=%v components = %d > %d", version, show, n, wire.ItemsMost)
			}
		}
	}
}

func TestPageAndMarkdownRenderConcurrentDeterministic(t *testing.T) {
	a := markdownApp(t, fullBriefIssue())
	req := &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6,
		State: ext.EncodeState(pageState{Mode: "detail", IssueID: 42, ShowMarkdown: true}),
	}}
	first, err := a.render(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	want := allViewText(first)
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, err := a.render(t.Context(), req)
			if err != nil {
				t.Errorf("concurrent render: %v", err)
				return
			}
			if got := allViewText(v); got != want {
				t.Errorf("concurrent render differs")
			}
		}()
	}
	wg.Wait()
}
