package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

func markdownSectionOf(v *wire.View, title string) *wire.Section {
	for i := range v.Sections {
		if v.Sections[i].Title == title {
			return &v.Sections[i]
		}
	}
	return nil
}

func TestDetailMarkdownToggleAndContent(t *testing.T) {
	req := pageUIRequest("en", 6)
	item := sampleEntry()
	body := []byte("line one\nline two\n")

	closed := detailView(req, pageState{Mode: "detail", Path: "Notes/reading.md"}, item, body)
	if err := wire.CheckView(closed); err != nil {
		t.Fatal(err)
	}
	btn := findPageComponent(closed, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
	})
	if btn == nil || btn.Title != "Show Markdown excerpt" {
		t.Fatalf("closed toggle button = %+v", btn)
	}
	if markdownSectionOf(closed, textsFor("en").markdownTitle) != nil {
		t.Fatal("markdown excerpt shown before toggling")
	}

	open := detailView(req, pageState{Mode: "detail", Path: "Notes/reading.md", ShowMarkdown: true}, item, body)
	if err := wire.CheckView(open); err != nil {
		t.Fatal(err)
	}
	btn = findPageComponent(open, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
	})
	if btn == nil || btn.Title != "Hide Markdown excerpt" {
		t.Fatalf("open toggle button = %+v", btn)
	}
	sec := markdownSectionOf(open, textsFor("en").markdownTitle)
	if sec == nil || len(sec.Items) == 0 {
		t.Fatalf("markdown excerpt section missing: %+v", open.Sections)
	}
	code := sec.Items[0]
	if code.Type != wire.ComponentCode || code.Language != "markdown" {
		t.Fatalf("markdown component = %+v", code)
	}
	if code.Text != "line one\nline two" {
		t.Fatalf("markdown text = %q", code.Text)
	}
	if len(sec.Items) != 1 {
		t.Fatalf("unexpected truncation notice on complete export: %+v", sec.Items)
	}

	// Through the page actions: detail, toggle on, toggle off, and refusal outside detail.
	f := newPageFixtureServer(t, sampleKindEntries(), map[string]string{"Notes/a.md": "line one\nline two\n"})
	a := f.app()
	detail := withPageAction(pageUIRequest("en", 6), "detail", pageState{Query: "notes"}, map[string]string{"path": "Notes/a.md"})
	res, err := a.action(t.Context(), detail)
	if err != nil || res.View == nil {
		t.Fatalf("detail action: %+v %v", res, err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if markdownSectionOf(res.View, textsFor("en").markdownTitle) != nil {
		t.Fatal("markdown excerpt open before toggling")
	}
	st := decodePageViewState(t, res.View)
	if st.ShowMarkdown || st.Mode != "detail" || st.Path != "Notes/a.md" {
		t.Fatalf("detail state = %+v", st)
	}
	res, err = a.action(t.Context(), withPageAction(pageUIRequest("en", 6), "markdown", st, nil))
	if err != nil || res.View == nil {
		t.Fatalf("markdown action: %+v %v", res, err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if markdownSectionOf(res.View, textsFor("en").markdownTitle) == nil {
		t.Fatal("markdown excerpt missing after toggle")
	}
	st = decodePageViewState(t, res.View)
	if !st.ShowMarkdown || st.Mode != "detail" || st.Path != "Notes/a.md" {
		t.Fatalf("state after open = %+v", st)
	}
	res, err = a.action(t.Context(), withPageAction(pageUIRequest("en", 6), "markdown", st, nil))
	if err != nil || res.View == nil || wire.CheckView(res.View) != nil || markdownSectionOf(res.View, textsFor("en").markdownTitle) != nil || decodePageViewState(t, res.View).ShowMarkdown {
		t.Fatalf("markdown collapse: %+v %v", res, err)
	}
	if _, err := a.action(t.Context(), withPageAction(pageUIRequest("en", 6), "markdown", pageState{Query: "notes"}, nil)); err == nil {
		t.Fatal("markdown action accepted in list mode")
	}
	if _, err := a.action(t.Context(), withPageAction(pageUIRequest("en", 6), "markdown", pageState{Mode: "detail"}, nil)); err == nil {
		t.Fatal("markdown action accepted without a file path")
	}
	if _, err := a.action(t.Context(), withPageAction(pageUIRequest("en", 6), "markdown", pageState{Mode: "create", DraftID: "d1"}, nil)); err == nil {
		t.Fatal("markdown action accepted in create mode")
	}

	// Empty or invisible-only content hides the toggle and resets the state.
	for _, content := range []string{"", "\u202e\u200b\x00", " \n\t "} {
		fixture := newPageFixtureServer(t, sampleKindEntries(), map[string]string{"Notes/a.md": content})
		app := fixture.app()
		v, err := app.page(t.Context(), pageUIRequest("en", 6), pageState{Mode: "detail", Path: "Notes/a.md", ShowMarkdown: true})
		if err != nil {
			t.Fatalf("empty content %q: %v", content, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		if findPageComponent(v, func(c wire.Component) bool {
			return c.Action != nil && c.Action.ID == "markdown"
		}) != nil {
			t.Fatalf("content %q exposed markdown toggle", content)
		}
		if markdownSectionOf(v, textsFor("en").markdownTitle) != nil {
			t.Fatalf("content %q exposed markdown excerpt", content)
		}
		if decodePageViewState(t, v).ShowMarkdown {
			t.Fatalf("content %q kept ShowMarkdown set", content)
		}
	}
}

func TestDetailMarkdownExportNormalizesThenRedactsPreservingNewlines(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	password := "synthetic-nextcloud-app-password"
	basic := base64.StdEncoding.EncodeToString([]byte("reader:" + password))
	content := strings.Join([]string{
		"line one " + password,
		"line two https://user:secretpass@example.com/a",
		"Authorization: Bearer headersecret",
		"Basic " + basic,
		"Basic setup instructions",
		"split " + password[:8] + "\u200b" + password[8:],
		"raw \u202e\u200b\x07 text",
		"proxyuser proxypass",
	}, "\n")
	md := buildFileMarkdownExport(content, "reader", password)
	if !md.HasContent || md.Truncated || md.Shown != 8 || md.Total != 8 {
		t.Fatalf("export summary = %+v", md)
	}
	for _, leak := range []string{password, basic, "headersecret", "secretpass", "user:secretpass", "proxyuser", "proxypass", "\u200b", "\u202e", "\x07"} {
		if strings.Contains(md.Text, leak) {
			t.Fatalf("export leaked %q:\n%s", leak, md.Text)
		}
	}
	want := "line one [REDACTED]\nline two https://[REDACTED]@example.com/a\nAuthorization: Bearer [REDACTED]\nBasic [REDACTED]\nBasic setup instructions\nsplit [REDACTED]\nraw  text\n[REDACTED] [REDACTED]"
	if md.Text != want {
		t.Fatalf("export text:\n%q\nwant:\n%q", md.Text, want)
	}

	// Percent-encoded credentials match regardless of hex letter case, and CRLF
	// line endings normalize while newlines stay.
	special := "p@ss/w d"
	query := strings.ReplaceAll(url.QueryEscape(special), "%2F", "%2f")
	path := strings.ReplaceAll(url.PathEscape(special), "%2F", "%2f")
	crlf := "first " + query + "\r\nsecond " + path + "\r\nthird " + special[:3] + "\u200b" + special[3:]
	md = buildFileMarkdownExport(crlf, "reader", special)
	for _, leak := range []string{special, query, path, special[:3] + special[3:]} {
		if strings.Contains(strings.ToLower(md.Text), strings.ToLower(leak)) {
			t.Fatalf("export leaked percent or split credential %q:\n%s", leak, md.Text)
		}
	}
	if strings.Contains(md.Text, "\r") || !strings.Contains(md.Text, "first [REDACTED]\nsecond [REDACTED]\nthird [REDACTED]") {
		t.Fatalf("export did not normalize line endings:\n%q", md.Text)
	}

	// Ordinary joiner text stays intact when no secret is split.
	joined := "\U0001F468\u200d\U0001F469\u200d\U0001F467 family and می\u200cخواهم"
	if md := buildFileMarkdownExport(joined, "reader", "unrelated-password"); md.Text != joined {
		t.Fatalf("ordinary joiners changed: %q", md.Text)
	}

	// Through the page, the whole view JSON carries no configured secret.
	f := newPageFixtureServer(t, sampleKindEntries(), map[string]string{"Notes/a.md": content})
	v, err := f.app().page(t.Context(), pageUIRequest("en", 6), pageState{Mode: "detail", Path: "Notes/a.md", ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(v)
	for _, leak := range []string{testPassword, basic, "headersecret", "secretpass", "proxyuser", "proxypass"} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("detail view leaked %q: %s", leak, raw)
		}
	}
	if !strings.Contains(string(raw), "Basic setup instructions") {
		t.Fatalf("detail view lost ordinary prose: %s", raw)
	}
}

func TestDetailMarkdownExportWholeLineTruncationAndLimits(t *testing.T) {
	for _, tc := range []struct {
		name      string
		content   string
		wantShown int
		wantTotal int
		wantTrunc bool
		wantText  string
	}{
		{"exact 2000 ascii", strings.Repeat("a", 2000), 1, 1, false, strings.Repeat("a", 2000)},
		{"1999 plus next line", strings.Repeat("a", 1999) + "\nb", 1, 2, true, strings.Repeat("a", 1999)},
		{"2000 plus next line", strings.Repeat("a", 2000) + "\nb", 1, 2, true, strings.Repeat("a", 2000)},
		{"1000 lines fit", strings.Repeat("a\n", 999) + "a", 1000, 1000, false, strings.Repeat("a\n", 999) + "a"},
		{"1001 lines cut", strings.Repeat("a\n", 1000) + "a", 1000, 1001, true, strings.Repeat("a\n", 999) + "a"},
		{"cjk byte limit", strings.Repeat("字", 600) + "\n" + strings.Repeat("字", 600), 1, 2, true, strings.Repeat("字", 600)},
		{"cjk 666 fits", strings.Repeat("字", 666), 1, 1, false, strings.Repeat("字", 666)},
		{"cjk 667 too large", strings.Repeat("字", 667), 0, 1, true, ""},
		{"exact 2000 bytes mixed", strings.Repeat("字", 500) + strings.Repeat("a", 500), 1, 1, false, strings.Repeat("字", 500) + strings.Repeat("a", 500)},
		{"exact 2000 bytes plus line", strings.Repeat("字", 500) + strings.Repeat("a", 500) + "\nz", 1, 2, true, strings.Repeat("字", 500) + strings.Repeat("a", 500)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			md := buildFileMarkdownExport(tc.content, "", "")
			if md.Shown != tc.wantShown || md.Total != tc.wantTotal || md.Truncated != tc.wantTrunc || md.Text != tc.wantText {
				t.Fatalf("export = {shown:%d total:%d trunc:%v len:%d}, want {shown:%d total:%d trunc:%v len:%d}",
					md.Shown, md.Total, md.Truncated, len(md.Text), tc.wantShown, tc.wantTotal, tc.wantTrunc, len(tc.wantText))
			}
			if len(md.Text) > maxMarkdownBytes || utf8.RuneCountInString(md.Text) > maxMarkdownRunes {
				t.Fatalf("export exceeds limits: %d bytes, %d runes", len(md.Text), utf8.RuneCountInString(md.Text))
			}
		})
	}

	// Whole-line boundary: after the shown lines, the next whole line never fits.
	lines := []string{strings.Repeat("a", 700), strings.Repeat("b", 700), strings.Repeat("c", 700)}
	md := buildFileMarkdownExport(strings.Join(lines, "\n"), "", "")
	if md.Shown != 2 || md.Total != 3 || !md.Truncated {
		t.Fatalf("three-line export = %+v", md)
	}
	if len(md.Text)+1+len(lines[2]) <= maxMarkdownBytes && utf8.RuneCountInString(md.Text)+1+utf8.RuneCountInString(lines[2]) <= maxMarkdownRunes {
		t.Fatalf("next whole line would still fit: %d bytes", len(md.Text))
	}
	if strings.Contains(md.Text, "c") {
		t.Fatalf("excluded line leaked into export: %q", md.Text)
	}

	// The exported N of M lines notice is localized and shown only when cut.
	req := pageUIRequest("en", 6)
	item := sampleEntry()
	item.ContentType = "text/markdown"
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		req.Locale = locale
		v := detailView(req, pageState{Mode: "detail", Path: "Notes/reading.md", ShowMarkdown: true}, item, []byte(strings.Repeat("字", 600)+"\n"+strings.Repeat("字", 600)))
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s: %v", locale, err)
		}
		sec := markdownSectionOf(v, tx.markdownTitle)
		if sec == nil || len(sec.Items) != 2 {
			t.Fatalf("%s markdown section = %+v", locale, sec)
		}
		notice := sec.Items[1]
		want := fmt.Sprintf(tx.markdownTruncated, 1, 2)
		if notice.Type != wire.ComponentText || notice.Style != wire.TextStyleSecondary || notice.Text != want {
			t.Fatalf("%s notice = %+v, want %q", locale, notice, want)
		}
	}

	// An oversized single line exports zero lines and still shows an honest notice.
	item = sampleEntry()
	item.ContentType = "text/markdown"
	v := detailView(pageUIRequest("en", 6), pageState{Mode: "detail", Path: "Notes/reading.md", ShowMarkdown: true}, item, []byte(strings.Repeat("x", 2500)))
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	sec := markdownSectionOf(v, textsFor("en").markdownTitle)
	if sec == nil || len(sec.Items) != 1 {
		t.Fatalf("zero-line export section = %+v", sec)
	}
	if sec.Items[0].Type != wire.ComponentText || !strings.Contains(sec.Items[0].Text, "0 of 1") {
		t.Fatalf("zero-line notice = %+v", sec.Items[0])
	}
	if strings.Contains(fmt.Sprint(sec.Items), "xxx") {
		t.Fatalf("oversized line partially exported: %+v", sec.Items)
	}
}

func TestDetailMarkdownExportUsesCodeOnlyOnUIVersion4Plus(t *testing.T) {
	f := newPageFixtureServer(t, sampleKindEntries(), map[string]string{"Notes/a.md": "line one\nline two\n"})
	a := f.app()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			v, err := a.page(t.Context(), pageUIRequest(locale, version), pageState{Mode: "detail", Path: "Notes/a.md", ShowMarkdown: true})
			if err != nil {
				t.Fatalf("%s v%d: %v", locale, version, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s v%d CheckView: %v", locale, version, err)
			}
			if n := countPageComponents(v); n > 300 {
				t.Fatalf("%s v%d: %d components", locale, version, n)
			}
			if len(v.State) > wire.StateMost {
				t.Fatalf("%s v%d state %d bytes", locale, version, len(v.State))
			}
			code := findPageComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentCode })
			styled := findPageComponent(v, func(c wire.Component) bool {
				return c.Type == wire.ComponentText && c.Style == wire.TextStyleCode
			})
			if version >= minCodeUIVersion {
				if code == nil || code.Language != "markdown" || code.Text != "line one\nline two" {
					t.Fatalf("%s v%d code component = %+v", locale, version, code)
				}
				if styled != nil {
					t.Fatalf("%s v%d used code-styled text on modern UI", locale, version)
				}
			} else {
				if code != nil {
					t.Fatalf("%s v%d used code component below UI version %d", locale, version, minCodeUIVersion)
				}
				if styled == nil || styled.Text != "line one\nline two" {
					t.Fatalf("%s v%d code-styled text = %+v", locale, version, styled)
				}
			}
			hide := findPageComponent(v, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
			})
			if hide == nil || hide.Title != tx.hideMarkdown {
				t.Fatalf("%s v%d hide button = %+v, want %q", locale, version, hide, tx.hideMarkdown)
			}
			closed, err := a.page(t.Context(), pageUIRequest(locale, version), pageState{Mode: "detail", Path: "Notes/a.md"})
			if err != nil {
				t.Fatal(err)
			}
			show := findPageComponent(closed, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
			})
			if show == nil || show.Title != tx.showMarkdown {
				t.Fatalf("%s v%d show button = %+v, want %q", locale, version, show, tx.showMarkdown)
			}
			sec := markdownSectionOf(v, tx.markdownTitle)
			if sec == nil {
				t.Fatalf("%s v%d localized markdown section title missing", locale, version)
			}
			if locale != "en" && (tx.showMarkdown == textsFor("en").showMarkdown || tx.hideMarkdown == textsFor("en").hideMarkdown || tx.markdownTitle == textsFor("en").markdownTitle) {
				t.Fatalf("%s labels are not localized", locale)
			}
		}
	}
}

func TestDetailMarkdownExportDoesNotBreakCreateDraftFlow(t *testing.T) {
	f := newPageFixtureServer(t, sampleKindEntries(), map[string]string{"Notes/a.md": "line one\nline two"})
	a := f.app()
	// Starting from a detail state with kind and Markdown toggle set must not
	// leak those fields into the create draft state.
	create := withPageAction(pageUIRequest("en", 6), "create", pageState{Mode: "detail", Path: "Notes/a.md", Query: "notes", Kind: "markdown", ShowMarkdown: true}, nil)
	res, err := a.action(t.Context(), create)
	if err != nil || res.View == nil {
		t.Fatalf("create action: %+v %v", res, err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	st := decodePageViewState(t, res.View)
	if st.Mode != "create" || st.DraftID == "" || st.Query != "" || st.Kind != "" || st.ShowMarkdown {
		t.Fatalf("create state = %+v", st)
	}
	review := withPageAction(pageUIRequest("en", 6), "review-create", st, map[string]string{"path": "Notes/new-note.md", "text": "# Note\n\nbody"})
	res, err = a.action(t.Context(), review)
	if err != nil || res.View == nil {
		t.Fatalf("review-create: %+v %v", res, err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	rst := decodePageViewState(t, res.View)
	if rst.Mode != "review-create" || rst.Path != "Notes/new-note.md" || rst.Text != "# Note\n\nbody" {
		t.Fatalf("review state = %+v", rst)
	}
	// Back to create keeps the draft, then re-review and confirm uploads once.
	back := withPageAction(pageUIRequest("en", 6), "create", rst, nil)
	res, err = a.action(t.Context(), back)
	if err != nil || decodePageViewState(t, res.View).Text != "# Note\n\nbody" {
		t.Fatalf("back to create: %+v %v", res, err)
	}
	rst = decodePageViewState(t, res.View)
	res, err = a.action(t.Context(), withPageAction(pageUIRequest("en", 6), "review-create", rst, map[string]string{"path": "Notes/new-note.md", "text": "# Note\n\nbody"}))
	if err != nil {
		t.Fatal(err)
	}
	rst = decodePageViewState(t, res.View)
	confirm := withPageAction(pageUIRequest("en", 6), "confirm-create", rst, nil)
	res, err = a.action(t.Context(), confirm)
	if err != nil || !res.Pop || res.Toast == "" {
		t.Fatalf("confirm-create: %+v %v", res, err)
	}
	f.mu.Lock()
	uploads := append([]string(nil), f.uploads...)
	f.mu.Unlock()
	if len(uploads) != 1 || uploads[0] != "# Note\n\nbody" {
		t.Fatalf("uploads = %v", uploads)
	}
}

func TestTextComponentsExactBoundaryNoMisclip(t *testing.T) {
	line := strings.Repeat("x", 1800)
	exact := textComponents("")
	if len(exact) != 1 || exact[0].Style != wire.TextStyleSecondary || exact[0].Text != " " {
		t.Fatalf("empty textComponents = %+v", exact)
	}
	exact = textComponents(strings.Repeat(line+"\n", 199) + line)
	if len(exact) != 200 {
		t.Fatalf("200 exact components = %d", len(exact))
	}
	if exact[199].Text != line || strings.Contains(exact[199].Text, " […]") {
		t.Fatalf("exact boundary was clipped: %q", exact[199].Text)
	}
	more := textComponents(strings.Repeat(line+"\n", 200) + "tail")
	if len(more) != 200 {
		t.Fatalf("clipped components = %d", len(more))
	}
	if !strings.HasSuffix(more[199].Text, " […]") || utf8.RuneCountInString(more[199].Text) != 1704 {
		t.Fatalf("truncated last component = %d runes, %q", utf8.RuneCountInString(more[199].Text), more[199].Text[len(more[199].Text)-10:])
	}
	split := textComponents(line + "x")
	if len(split) != 2 || split[0].Text != line || split[1].Text != "x" {
		t.Fatalf("1801-rune split = %d components", len(split))
	}
	exactLine := textComponents(line)
	if len(exactLine) != 1 || exactLine[0].Text != line {
		t.Fatalf("1800-rune line = %d components", len(exactLine))
	}
	// 199 full components plus a 1801-rune line leaves one rune after the
	// 200th component, so only that overflowing content is disclosed.
	overflow := textComponents(strings.Repeat(line+"\n", 199) + line + "y")
	if len(overflow) != 200 || !strings.HasSuffix(overflow[199].Text, " […]") {
		t.Fatalf("overflow boundary = %d components, last suffix=%q", len(overflow), overflow[len(overflow)-1].Text[len(overflow[len(overflow)-1].Text)-6:])
	}
	view := &wire.View{Sections: []wire.Section{{Items: textComponents(strings.Repeat(line+"\n", 250))}}}
	if err := wire.CheckView(view); err != nil {
		t.Fatalf("text components view CheckView: %v", err)
	}
}

func TestDetailMarkdownExportConcurrentRenderAndToggle(t *testing.T) {
	f := newPageFixtureServer(t, sampleKindEntries(), map[string]string{"Notes/a.md": strings.Repeat("line\n", 100)})
	a := f.app()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for i := range 8 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := range 12 {
				r := pageUIRequest([]string{"en", "zh-Hans", "ja"}[i%3], 1+((i+j)%6))
				switch (i + j) % 2 {
				case 0:
					v, err := a.page(ctx, r, pageState{Mode: "detail", Path: "Notes/a.md", Query: "notes", Kind: "markdown", ShowMarkdown: true})
					if err != nil || wire.CheckView(v) != nil {
						errs <- fmt.Errorf("detail render: %v", err)
						return
					}
				case 1:
					act := withPageAction(r, "markdown", pageState{Mode: "detail", Path: "Notes/a.md", Query: "notes", Kind: "markdown"}, nil)
					res, err := a.action(ctx, act)
					if err != nil || res.View == nil || wire.CheckView(res.View) != nil {
						errs <- fmt.Errorf("markdown toggle: %v", err)
						return
					}
				}
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func TestDetailMarkdownExportAccountsForRedactionExpansionBeforeTruncation(t *testing.T) {
	// Each short line is replaced by the 10-character marker; truncation is
	// decided on the exported (redacted) text, not the raw text.
	content := strings.Join(make([]string, 200), "")
	lines := make([]string, 200)
	for i := range lines {
		lines[i] = "x"
	}
	content = strings.Join(lines, "\n")
	md := buildFileMarkdownExport(content, "reader", "x")
	if md.Total != 200 || md.Shown != 181 || !md.Truncated {
		t.Fatalf("redaction expansion summary = %+v", md)
	}
	if len(md.Text) != 1990 || utf8.RuneCountInString(md.Text) != 1990 {
		t.Fatalf("redaction expansion text length = %d bytes %d runes", len(md.Text), utf8.RuneCountInString(md.Text))
	}
	if md.Text != strings.TrimSuffix(strings.Repeat("[REDACTED]\n", 181), "\n") {
		t.Fatalf("redaction expansion text = %q", md.Text)
	}
	if len(md.Text)+1+len("[REDACTED]") <= maxMarkdownBytes && utf8.RuneCountInString(md.Text)+1+10 <= maxMarkdownRunes {
		t.Fatal("next redacted line would still fit")
	}
}

func TestDetailMarkdownExportDropsTrailingBlankLinesAndPreservesInnerBlanks(t *testing.T) {
	md := buildFileMarkdownExport("a\n\nb\n\n", "", "")
	if md.Total != 3 || md.Shown != 3 || md.Truncated || md.Text != "a\n\nb" {
		t.Fatalf("trailing blank lines export = %+v", md)
	}
	md = buildFileMarkdownExport("a\n\n", "", "")
	if md.Total != 1 || md.Shown != 1 || md.Text != "a" {
		t.Fatalf("single trailing blank line export = %+v", md)
	}
}

func TestDetailMarkdownExportPreservesJoinersWithUnrelatedSecret(t *testing.T) {
	clearProxyEnv(t)
	joined := "\U0001F468\u200d\U0001F469\u200d\U0001F467 family and می\u200cخواهم"
	content := joined + "\nline " + testPassword
	md := buildFileMarkdownExport(content, testUsername, testPassword)
	if !strings.Contains(md.Text, joined) || strings.Contains(md.Text, testPassword) || !strings.Contains(md.Text, "line [REDACTED]") {
		t.Fatalf("joiners or redaction wrong: %q", md.Text)
	}
}
