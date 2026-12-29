package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func markdownServer(t *testing.T, item document) *digestServer {
	t.Helper()
	d := newDigestServer(t, map[int][]searchResult{0: {digestDoc(item.ID, item.CollectionID, item.Title, item.UpdatedAt, item.PublishedAt, "ctx")}}, nil)
	d.addDoc(item)
	return d
}

func TestDetailMarkdownToggleAndComponentByUIVersion(t *testing.T) {
	item := document{
		ID: "doc-md", CollectionID: "col", Title: "Export title",
		Text: "# Heading\n\nLine one\nLine two", UpdatedAt: "2026-01-01T00:00:00Z", PublishedAt: "2026-01-01T00:00:00Z",
	}
	d := markdownServer(t, item)
	a := d.appWithToken(testToken)
	tx := textsFor("en")
	for ui := 1; ui <= 6; ui++ {
		r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: ui, State: ext.EncodeState(pageState{Mode: "detail", DocumentID: item.ID})}}
		v, err := a.render(t.Context(), r)
		if err != nil {
			t.Fatalf("ui %d render detail: %v", ui, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("ui %d detail CheckView: %v", ui, err)
		}
		if findSection(v, tx.markdownTitle) != nil {
			t.Fatalf("ui %d showed Markdown section before toggling", ui)
		}
		first := v.Sections[0]
		btn := findButton(&first, tx.showMarkdown)
		if btn == nil || btn.Action == nil || btn.Action.ID != "markdown" {
			t.Fatalf("ui %d missing show Markdown button: %+v", ui, first.Items)
		}
		r.Action, r.State = "markdown", v.State
		shown, err := a.action(t.Context(), r)
		if err != nil {
			t.Fatalf("ui %d show markdown: %v", ui, err)
		}
		if err := wire.CheckView(shown.View); err != nil {
			t.Fatalf("ui %d shown CheckView: %v", ui, err)
		}
		mdSec := findSection(shown.View, tx.markdownTitle)
		if mdSec == nil || len(mdSec.Items) == 0 {
			t.Fatalf("ui %d missing Markdown section: %+v", ui, shown.View.Sections)
		}
		comp := mdSec.Items[0]
		want := "# Export title\n\n# Heading\n\nLine one\nLine two"
		if comp.Text != want {
			t.Fatalf("ui %d export text = %q, want %q", ui, comp.Text, want)
		}
		if ui >= 4 {
			if comp.Type != wire.ComponentCode || comp.Language != "markdown" {
				t.Fatalf("ui %d component = %+v, want code markdown", ui, comp)
			}
		} else {
			if comp.Type != wire.ComponentText || comp.Style != wire.TextStyleCode {
				t.Fatalf("ui %d component = %+v, want code-styled text", ui, comp)
			}
		}
		if findButton(&shown.View.Sections[0], tx.hideMarkdown) == nil {
			t.Fatalf("ui %d missing hide Markdown button", ui)
		}
		r.Action, r.State = "markdown", shown.View.State
		hidden, err := a.action(t.Context(), r)
		if err != nil {
			t.Fatalf("ui %d hide markdown: %v", ui, err)
		}
		if err := wire.CheckView(hidden.View); err != nil {
			t.Fatalf("ui %d hidden CheckView: %v", ui, err)
		}
		if findSection(hidden.View, tx.markdownTitle) != nil || findButton(&hidden.View.Sections[0], tx.showMarkdown) == nil {
			t.Fatalf("ui %d did not collapse Markdown section", ui)
		}
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "markdown", State: ext.EncodeState(pageState{Query: "reading"})}}); err == nil {
		t.Fatal("markdown action accepted outside the detail view")
	}
}

func TestDetailMarkdownLabelsAndTruncationNoticeInAllLocales(t *testing.T) {
	item := document{
		ID: "doc-long", CollectionID: "col", Title: "Long doc",
		Text: "first\n" + strings.Repeat("x", 3000) + "\nthird", UpdatedAt: "2026-01-01T00:00:00Z",
	}
	d := markdownServer(t, item)
	a := d.appWithToken(testToken)
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6, State: ext.EncodeState(pageState{Mode: "detail", DocumentID: item.ID})}}
		if _, err := a.render(t.Context(), r); err != nil {
			t.Fatalf("%s render: %v", locale, err)
		}
		r.Action = "markdown"
		shown, err := a.action(t.Context(), r)
		if err != nil {
			t.Fatalf("%s toggle: %v", locale, err)
		}
		if err := wire.CheckView(shown.View); err != nil {
			t.Fatalf("%s CheckView: %v", locale, err)
		}
		if findButton(&shown.View.Sections[0], tx.hideMarkdown) == nil {
			t.Fatalf("%s missing hide label %q", locale, tx.hideMarkdown)
		}
		mdSec := findSection(shown.View, tx.markdownTitle)
		if mdSec == nil || len(mdSec.Items) != 2 {
			t.Fatalf("%s Markdown section = %+v", locale, mdSec)
		}
		wantNotice := fmt.Sprintf(tx.markdownTruncated, 1, 3)
		if mdSec.Items[1].Text != wantNotice || !strings.Contains(wantNotice, "1/3") {
			t.Fatalf("%s truncation notice = %q, want %q", locale, mdSec.Items[1].Text, wantNotice)
		}
		if mdSec.Items[1].Type != wire.ComponentText || mdSec.Items[1].Style != wire.TextStyleSecondary {
			t.Fatalf("%s notice component = %+v", locale, mdSec.Items[1])
		}
		for _, other := range []string{"en", "zh-Hans", "ja"} {
			if other == locale {
				continue
			}
			otherTx := textsFor(other)
			if mdSec.Title == otherTx.markdownTitle && otherTx.markdownTitle != tx.markdownTitle {
				t.Fatalf("%s used %s title %q", locale, other, mdSec.Title)
			}
			if findButton(&shown.View.Sections[0], otherTx.hideMarkdown) != nil && otherTx.hideMarkdown != tx.hideMarkdown {
				t.Fatalf("%s used %s hide label", locale, other)
			}
		}
	}
}

func TestMarkdownExportNormalizesRedactsAndKeepsLineBreaks(t *testing.T) {
	item := document{
		ID: "doc-secret", CollectionID: "col",
		Title: "Secret ol_api_synthetic_token\u200bTitle",
		Text: "line one ol_api_synthetic_token\n" +
			"line two\u202eEvil\u2028line three\n" +
			"Basic setup instructions\n" +
			"Authorization: Bearer abc12345\n" +
			"https://user:pass@example.com/x\n" +
			"https://example.com/@user",
		UpdatedAt: "2026-01-01T00:00:00Z",
	}
	md := buildMarkdownExport(item, textsFor("en"), testToken)
	if !md.HasContent || md.Truncated || md.Shown != 7 || md.Total != 7 {
		t.Fatalf("export metadata = %+v", md)
	}
	if len([]rune(md.Text)) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
		t.Fatalf("export exceeded caps: runes=%d bytes=%d", len([]rune(md.Text)), len(md.Text))
	}
	for _, leaked := range []string{testToken, "\u200b", "\u202e", "abc12345", "user:pass"} {
		if strings.Contains(md.Text, leaked) {
			t.Fatalf("export leaked %q: %q", leaked, md.Text)
		}
	}
	for _, want := range []string{
		"# Secret [REDACTED]Title",
		"line one [REDACTED]\nline twoEvil\nline three\n",
		"Basic setup instructions",
		"Authorization: [REDACTED]",
		"https://[REDACTED]@example.com/x",
		"https://example.com/@user",
	} {
		if !strings.Contains(md.Text, want) {
			t.Fatalf("export missing %q: %q", want, md.Text)
		}
	}

	d := markdownServer(t, item)
	a := d.appWithToken(testToken)
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{Mode: "detail", DocumentID: item.ID, ShowMarkdown: true})}}
	v, err := a.render(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	mdSec := findSection(v, textsFor("en").markdownTitle)
	if mdSec == nil || mdSec.Items[0].Text != md.Text {
		t.Fatalf("detail view export mismatch: %+v", mdSec)
	}
}

func TestMarkdownExportTruncatesWholeLinesWithinRuneAndByteCaps(t *testing.T) {
	tx := textsFor("en")
	cases := []struct {
		name       string
		title      string
		body       string
		wantShown  int
		wantTotal  int
		wantTrunc  bool
		wantText   string
		wantRunes  int
		wantBytes  int
		wantNotice bool
	}{
		{
			name: "long second line stops whole-line", title: "T",
			body:      "first line\n" + strings.Repeat("字", 1000) + "\nlast",
			wantShown: 1, wantTotal: 3, wantTrunc: true, wantText: "# T\n\nfirst line", wantNotice: true,
		},
		{
			name: "exact 2000 byte boundary included", title: "T",
			body:      strings.Repeat("a", 1995),
			wantShown: 1, wantTotal: 1, wantTrunc: false, wantText: "# T\n\n" + strings.Repeat("a", 1995), wantRunes: 2000, wantBytes: 2000,
		},
		{
			name: "one byte over boundary omits whole line", title: "T",
			body:      strings.Repeat("a", 1996),
			wantShown: 0, wantTotal: 1, wantTrunc: true, wantText: "# T", wantNotice: true,
		},
		{
			name: "multibyte exact byte boundary included", title: "T",
			body:      strings.Repeat("字", 665) + "\nsecond",
			wantShown: 1, wantTotal: 2, wantTrunc: true, wantText: "# T\n\n" + strings.Repeat("字", 665), wantRunes: 670, wantBytes: 2000, wantNotice: true,
		},
		{
			name: "multibyte one char over byte boundary omitted", title: "T",
			body:      strings.Repeat("字", 666),
			wantShown: 0, wantTotal: 1, wantTrunc: true, wantText: "# T", wantNotice: true,
		},
		{
			name: "multiple whole lines exact fit", title: "T",
			body:      "1234567890\nabcdefghij",
			wantShown: 2, wantTotal: 2, wantTrunc: false, wantText: "# T\n\n1234567890\nabcdefghij", wantRunes: 26, wantBytes: 26,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			item := document{ID: "doc-1", Title: tc.title, Text: tc.body, UpdatedAt: "2026-01-01T00:00:00Z"}
			md := buildMarkdownExport(item, tx, "")
			if md.Shown != tc.wantShown || md.Total != tc.wantTotal || md.Truncated != tc.wantTrunc || md.Text != tc.wantText {
				t.Fatalf("export = %+v, want shown=%d total=%d trunc=%v text=%q", md, tc.wantShown, tc.wantTotal, tc.wantTrunc, tc.wantText)
			}
			if len([]rune(md.Text)) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
				t.Fatalf("caps exceeded: runes=%d bytes=%d", len([]rune(md.Text)), len(md.Text))
			}
			if tc.wantRunes != 0 && utf8.RuneCountInString(md.Text) != tc.wantRunes {
				t.Fatalf("runes = %d, want %d", utf8.RuneCountInString(md.Text), tc.wantRunes)
			}
			if tc.wantBytes != 0 && len(md.Text) != tc.wantBytes {
				t.Fatalf("bytes = %d, want %d", len(md.Text), tc.wantBytes)
			}
			d := markdownServer(t, item)
			a := d.appWithToken(testToken)
			r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{Mode: "detail", DocumentID: item.ID, ShowMarkdown: true})}}
			v, err := a.render(t.Context(), r)
			if err != nil {
				t.Fatalf("render detail: %v", err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("CheckView: %v", err)
			}
			mdSec := findSection(v, tx.markdownTitle)
			if mdSec == nil || mdSec.Items[0].Text != md.Text {
				t.Fatalf("detail Markdown component mismatch: %+v", mdSec)
			}
			if tc.wantNotice {
				want := fmt.Sprintf(tx.markdownTruncated, tc.wantShown, tc.wantTotal)
				if len(mdSec.Items) != 2 || mdSec.Items[1].Text != want {
					t.Fatalf("notice = %+v, want %q", mdSec.Items, want)
				}
			} else if len(mdSec.Items) != 1 {
				t.Fatalf("unexpected notice for untruncated export: %+v", mdSec.Items)
			}
		})
	}
}

func TestTextComponentsRespectExactChunkBoundary(t *testing.T) {
	exact := strings.Repeat("a", 1800)
	parts := textComponents(exact)
	if len(parts) != 1 || parts[0].Text != exact {
		t.Fatalf("exact 1800-rune line was clipped: parts=%d len=%d", len(parts), len([]rune(parts[0].Text)))
	}
	over := strings.Repeat("a", 1801)
	parts = textComponents(over)
	if len(parts) != 2 || parts[0].Text != exact || parts[1].Text != "a" {
		t.Fatalf("1801-rune line split wrong: parts=%d", len(parts))
	}
}

func TestDetailWithoutMarkdownContentHidesExport(t *testing.T) {
	item := document{ID: "doc-empty", Title: "Empty", Text: " \u200b\u202e\u0007 ", UpdatedAt: "2026-01-01T00:00:00Z"}
	d := markdownServer(t, item)
	a := d.appWithToken(testToken)
	tx := textsFor("en")
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{Mode: "detail", DocumentID: item.ID})}}
	v, err := a.render(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	if findButton(&v.Sections[0], tx.showMarkdown) != nil {
		t.Fatal("empty document offered a Markdown export button")
	}
	r.Action = "markdown"
	shown, err := a.action(t.Context(), r)
	if err != nil {
		t.Fatalf("markdown toggle on empty doc: %v", err)
	}
	if findSection(shown.View, tx.markdownTitle) != nil {
		t.Fatal("empty document rendered a Markdown section")
	}
	if err := wire.CheckView(shown.View); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentFilteredAndMarkdownViewsAreSafe(t *testing.T) {
	item := document{
		ID: "doc-race", CollectionID: "col", Title: "Race doc",
		Text: strings.Repeat("line 字\n", 80), UpdatedAt: "2026-01-01T00:00:00Z", PublishedAt: "2026-01-01T00:00:00Z",
	}
	docs := []searchResult{
		digestDoc(item.ID, "col", item.Title, item.UpdatedAt, item.PublishedAt, "snippet"),
		digestDoc("doc-draft", "col", "Draft doc", "2026-01-01T00:00:00Z", "", "snippet"),
	}
	d := newDigestServer(t, map[int][]searchResult{0: docs}, nil)
	d.addDoc(item)
	d.addDoc(docs[1].Document)
	a := d.appWithToken(testToken)
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(4)
		go func() {
			defer wg.Done()
			v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{Query: "reading", Status: "published"})}})
			if err != nil || v == nil || len(resultKeys(v.Sections[0])) != 1 {
				t.Errorf("concurrent filtered render: view=%v err=%v", v, err)
			}
		}()
		go func() {
			defer wg.Done()
			v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-Hans", UIVersion: 3, State: ext.EncodeState(pageState{Mode: "detail", DocumentID: item.ID, ShowMarkdown: true})}})
			if err != nil || v == nil || findSection(v, textsFor("zh-Hans").markdownTitle) == nil {
				t.Errorf("concurrent detail render: view=%v err=%v", v, err)
			}
		}()
		go func() {
			defer wg.Done()
			res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "ja", UIVersion: 6, Action: "status-filter", Values: map[string]string{"status": "draft"}, State: ext.EncodeState(pageState{Query: "reading"})}})
			if err != nil || res == nil || res.View == nil || len(resultKeys(res.View.Sections[0])) != 1 {
				t.Errorf("concurrent filter action: res=%v err=%v", res, err)
			}
		}()
		go func() {
			defer wg.Done()
			out, err := a.callTool(t.Context(), "outline_digest", []byte(`{"query":"reading","status":"published"}`))
			if err != nil || !strings.Contains(out, "matched: 1") {
				t.Errorf("concurrent digest: out=%q err=%v", out, err)
			}
		}()
	}
	wg.Wait()
}

func TestDetailAndListViewsDegradeOversizedStateWithinLimit(t *testing.T) {
	item := document{ID: "doc-md", Title: "Title", Text: "Body line", UpdatedAt: "2026-01-01T00:00:00Z"}
	huge := strings.Repeat("x", 20000)
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
	v := detailViewWithToken(r, pageState{Mode: "detail", DocumentID: item.ID, Status: "published", ShowMarkdown: true, Title: huge, Text: huge, DraftID: huge}, item, "")
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if len(v.State) > wire.StateMost {
		t.Fatalf("degraded detail state = %d bytes", len(v.State))
	}
	var st pageState
	if err := json.Unmarshal([]byte(v.State), &st); err != nil || st.Mode != "detail" || st.DocumentID != item.ID || st.Status != "published" || !st.ShowMarkdown {
		t.Fatalf("degraded detail state = %+v %v", st, err)
	}
	hugeID := detailViewWithToken(r, pageState{Mode: "detail", DocumentID: huge, ShowMarkdown: true}, item, "")
	if err := wire.CheckView(hugeID); err != nil || len(hugeID.State) > wire.StateMost {
		t.Fatalf("huge document ID detail view: %v state=%d", err, len(hugeID.State))
	}
	listState := encodeListState(pageState{Query: "reading", Status: "published", Offset: 25, Text: huge, Title: huge, DraftID: huge})
	if listState == "" || len(listState) > wire.StateMost {
		t.Fatalf("list state = %d bytes", len(listState))
	}
	if err := json.Unmarshal([]byte(listState), &st); err != nil || st.Query != "reading" || st.Status != "published" || st.Offset != 25 || st.Text != "" {
		t.Fatalf("degraded list state = %+v %v", st, err)
	}
}
