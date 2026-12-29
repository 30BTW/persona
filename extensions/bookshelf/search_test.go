package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

// searchBook is a synthetic book with Chinese, English, mixed and accented text across three chapters.
func searchBook() *Book {
	return &Book{Title: "搜索测试", Chapters: []Chapter{
		{Title: "第一章 起点", Paragraphs: []string{
			"春天来了，Hello World 在这里。",
			"第二段只有别的字，没有英文。",
		}},
		{Title: "Chapter Two", Paragraphs: []string{
			"The QUICK brown fox jumps over the lazy dog.",
			"Café naïve ÉCOLE 与 中文English 混排。",
			"a.*b 和 axxb 测试特殊字符。",
		}},
		{Title: "第三章 终章", Paragraphs: []string{
			"结尾一段，再见 Hello。",
		}},
	}}
}

// hitText is the exact chapter text a hit points at for n runes.
func hitText(b *Book, h SearchHit, n int) string {
	rs := chapterRunes(b.Chapters[h.Chapter])
	if h.Offset < 0 || h.Offset+n > len(rs) {
		return ""
	}
	return string(rs[h.Offset : h.Offset+n])
}

func TestSearchFindsChineseEnglishAndCaseInsensitive(t *testing.T) {
	b := searchBook()
	cases := []struct {
		query   string
		chapter int
		want    string // the exact text at the hit's offset
		hits    int
	}{
		{"hello", 0, "Hello", 2},
		{"HELLO", 0, "Hello", 2},
		{"world", 0, "World", 1},
		{"QUICK", 1, "QUICK", 1},
		{"quick", 1, "QUICK", 1},
		{"café", 1, "Café", 1},
		{"CAFÉ", 1, "Café", 1},
		{"école", 1, "ÉCOLE", 1},
		{"中文English", 1, "中文English", 1},
		{"混排", 1, "混排", 1},
		{"春天", 0, "春天", 1},
		{"没有的词", 0, "", 0},
	}
	for _, tc := range cases {
		hits, truncated, err := Search(b, tc.query)
		if err != nil {
			t.Fatalf("%q: %v", tc.query, err)
		}
		if truncated {
			t.Fatalf("%q: unexpectedly truncated", tc.query)
		}
		if len(hits) != tc.hits {
			t.Fatalf("%q: %d hits, want %d: %+v", tc.query, len(hits), tc.hits, hits)
		}
		for _, h := range hits {
			q := []rune(tc.query)
			if tc.query == "hello" || tc.query == "HELLO" || tc.query == "world" || tc.query == "QUICK" ||
				tc.query == "quick" || tc.query == "café" || tc.query == "CAFÉ" || tc.query == "école" {
				// case-insensitive: the matched runes equal the query ignoring case
				if got := hitText(b, h, len(q)); !strings.EqualFold(got, tc.query) {
					t.Fatalf("%q: hit text %q does not match", tc.query, got)
				}
			} else if got := hitText(b, h, len(q)); got != tc.query {
				t.Fatalf("%q: hit text %q", tc.query, got)
			}
			if h.Chapter < 0 || h.Chapter >= len(b.Chapters) || h.Title != clip(cleanTitle(b.Chapters[h.Chapter].Title), 80) {
				t.Fatalf("%q: bad title/chapter: %+v", tc.query, h)
			}
			if h.Excerpt == "" || utf8.RuneCountInString(h.Excerpt) > excerptMost {
				t.Fatalf("%q: bad excerpt %q", tc.query, h.Excerpt)
			}
			if want := independentPercent(b, h.Chapter, h.Offset); math.Abs(h.Percent-want) > 1e-12 {
				t.Fatalf("%q: percent %v, want %v", tc.query, h.Percent, want)
			}
		}
		if tc.hits > 0 && hits[0].Chapter != tc.chapter {
			t.Fatalf("%q: first hit in chapter %d, want %d", tc.query, hits[0].Chapter, tc.chapter)
		}
		if tc.hits == 2 {
			// cross-chapter: the second Hello is in chapter 2
			if hits[1].Chapter != 2 || hitText(b, hits[1], 5) != "Hello" {
				t.Fatalf("%q: second hit %+v", tc.query, hits[1])
			}
		}
	}
}

func TestSearchExcerptIsSingleLineBoundedAndRuneSafe(t *testing.T) {
	long := strings.Repeat("前", 100) + "关键词" + strings.Repeat("后", 100)
	start := "关键词" + strings.Repeat("后", 200)
	end := strings.Repeat("前", 200) + "关键词"
	unsafe := strings.Repeat("前", 80) + "\u0007‮关键词\u0000后⁦" + strings.Repeat("后", 80)
	emoji := strings.Repeat("😀", 60) + "关键词" + strings.Repeat("🚀", 60)
	spaced := []string{"第一段内容。", "第二段关键词内容。"}
	b := &Book{Chapters: []Chapter{
		{Title: "长文", Paragraphs: []string{long}},
		{Title: "开头", Paragraphs: []string{start}},
		{Title: "结尾", Paragraphs: []string{end}},
		{Title: "控制符", Paragraphs: []string{unsafe}},
		{Title: "表情", Paragraphs: []string{emoji}},
		{Title: "段落", Paragraphs: spaced},
	}}
	checkExcerpt := func(name, excerpt, wantSub string, prefix, suffix bool) {
		t.Helper()
		if !utf8.ValidString(excerpt) {
			t.Fatalf("%s: invalid UTF-8: %q", name, excerpt)
		}
		if n := utf8.RuneCountInString(excerpt); n > excerptMost {
			t.Fatalf("%s: excerpt has %d runes, max %d: %q", name, n, excerptMost, excerpt)
		}
		if !strings.Contains(excerpt, wantSub) {
			t.Fatalf("%s: excerpt %q does not contain %q", name, excerpt, wantSub)
		}
		if prefix != strings.HasPrefix(excerpt, "…") || suffix != strings.HasSuffix(excerpt, "…") {
			t.Fatalf("%s: ellipses wrong (prefix=%v suffix=%v): %q", name, prefix, suffix, excerpt)
		}
		for _, r := range excerpt {
			if r == ' ' {
				continue
			}
			if unicode.IsSpace(r) || isUnsafeTextRune(r) {
				t.Fatalf("%s: excerpt holds whitespace/control %U: %q", name, r, excerpt)
			}
		}
	}
	find := func(chapter int, query string) SearchHit {
		t.Helper()
		hits, _, err := Search(b, query)
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range hits {
			if h.Chapter == chapter {
				return h
			}
		}
		t.Fatalf("no hit for %q in chapter %d", query, chapter)
		return SearchHit{}
	}
	checkExcerpt("middle", find(0, "关键词").Excerpt, "关键词", true, true)
	checkExcerpt("start", find(1, "关键词").Excerpt, "关键词", false, true)
	checkExcerpt("end", find(2, "关键词").Excerpt, "关键词", true, false)
	checkExcerpt("unsafe", find(3, "关键词").Excerpt, "关键词", true, true)
	checkExcerpt("emoji", find(4, "关键词").Excerpt, "关键词", true, true)
	if got := find(4, "关键词").Excerpt; !strings.Contains(got, "😀") || !strings.Contains(got, "🚀") {
		t.Fatalf("emoji split or dropped: %q", got)
	}
	// a phrase with a space matches across a paragraph break (the break reads as a space)
	h := find(5, "第一段内容。 第二段")
	if h.Offset != 0 || !strings.Contains(h.Excerpt, "第一段内容。 第二段") {
		t.Fatalf("cross-paragraph hit %+v", h)
	}
	if strings.ContainsAny(h.Excerpt, "\n\r") {
		t.Fatalf("excerpt not single line: %q", h.Excerpt)
	}

	// Direct bounds checks for every small width, out-of-range positions and rune safety.
	sample := []rune("　甲乙😀丙‮丁\n戊己")
	for most := 0; most <= 10; most++ {
		for _, pos := range []int{-3, 0, 1, 4, len(sample), len(sample) + 5} {
			for _, before := range []int{0, 2, 20} {
				got := excerptAround(sample, pos, before, most)
				if !utf8.ValidString(got) {
					t.Fatalf("most=%d pos=%d: invalid UTF-8 %q", most, pos, got)
				}
				if n := utf8.RuneCountInString(got); n > most {
					t.Fatalf("most=%d pos=%d before=%d: %d runes %q", most, pos, before, n, got)
				}
				for _, r := range got {
					if r != ' ' && (isUnsafeTextRune(r) || unicode.IsSpace(r)) {
						t.Fatalf("most=%d: unsafe/space rune %U in %q", most, r, got)
					}
				}
			}
			at := excerptAt(sample, pos, most)
			if !utf8.ValidString(at) || utf8.RuneCountInString(at) > most {
				t.Fatalf("excerptAt most=%d pos=%d: %q", most, pos, at)
			}
			for _, r := range at {
				if r != ' ' && (isUnsafeTextRune(r) || unicode.IsSpace(r)) {
					t.Fatalf("excerptAt most=%d: unsafe/space rune %U in %q", most, r, at)
				}
			}
		}
	}
	if excerptAt(nil, 3, excerptMost) != "" {
		t.Fatal("excerptAt of an empty chapter must be empty")
	}
}

func TestSearchAcrossChaptersTruncationAndOrder(t *testing.T) {
	makeBook := func(perChapter ...int) *Book {
		b := &Book{}
		for i, n := range perChapter {
			var ps []string
			for j := 0; j < n; j++ {
				ps = append(ps, fmt.Sprintf("第%d章第%d段包含锚点两个字。", i+1, j+1))
			}
			b.Chapters = append(b.Chapters, Chapter{Title: fmt.Sprintf("第%d章", i+1), Paragraphs: ps})
		}
		return b
	}
	// 30 matches across three chapters: only the first maxSearchHits are returned and truncation is reported.
	b := makeBook(10, 10, 10)
	hits, truncated, err := Search(b, "锚点")
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != maxSearchHits || !truncated {
		t.Fatalf("%d hits, truncated=%v; want %d and true", len(hits), truncated, maxSearchHits)
	}
	prevChapter, prevOffset := -1, -1
	seenChapters := map[int]bool{}
	for i, h := range hits {
		if h.Chapter < prevChapter || (h.Chapter == prevChapter && h.Offset <= prevOffset) {
			t.Fatalf("hit %d out of reading order: %+v after chapter %d offset %d", i, h, prevChapter, prevOffset)
		}
		if got := hitText(b, h, 2); got != "锚点" {
			t.Fatalf("hit %d points at %q", i, got)
		}
		if !strings.Contains(h.Excerpt, "锚点") {
			t.Fatalf("hit %d excerpt %q lacks the word", i, h.Excerpt)
		}
		if h.Title != clip(cleanTitle(b.Chapters[h.Chapter].Title), 80) {
			t.Fatalf("hit %d title %q", i, h.Title)
		}
		seenChapters[h.Chapter] = true
		prevChapter, prevOffset = h.Chapter, h.Offset
	}
	if !seenChapters[0] || !seenChapters[1] || !seenChapters[2] {
		t.Fatalf("hits did not span all chapters: %v", seenChapters)
	}
	// exactly maxSearchHits matches is not truncated; one more is.
	hits, truncated, err = Search(makeBook(25), "锚点")
	if err != nil || len(hits) != maxSearchHits || truncated {
		t.Fatalf("exact limit: %d hits truncated=%v err=%v", len(hits), truncated, err)
	}
	hits, truncated, err = Search(makeBook(26), "锚点")
	if err != nil || len(hits) != maxSearchHits || !truncated {
		t.Fatalf("over limit: %d hits truncated=%v err=%v", len(hits), truncated, err)
	}
	// a chapter with no paragraphs is skipped without error
	empty := &Book{Chapters: []Chapter{{Title: "空章"}, {Title: "有字", Paragraphs: []string{"有字"}}}}
	hits, truncated, err = Search(empty, "有字")
	if err != nil || len(hits) != 1 || truncated || hits[0].Chapter != 1 {
		t.Fatalf("empty chapter: %+v truncated=%v err=%v", hits, truncated, err)
	}
}

func TestSearchQueryValidationAndSpecialCharacters(t *testing.T) {
	for _, raw := range []string{"", "   ", "\t\n　", "\x00‮"} {
		if _, err := cleanQuery(raw); !errors.Is(err, errEmptyQuery) {
			t.Fatalf("cleanQuery(%q) = %v, want errEmptyQuery", raw, err)
		}
		if _, _, err := Search(searchBook(), raw); !errors.Is(err, errEmptyQuery) {
			t.Fatalf("Search(%q) = %v, want errEmptyQuery", raw, err)
		}
	}
	exact := strings.Repeat("字", maxQueryRunes)
	if q, err := cleanQuery(exact); err != nil || q != exact {
		t.Fatalf("query of %d runes rejected: %q %v", maxQueryRunes, q, err)
	}
	tooLong := strings.Repeat("字", maxQueryRunes+1)
	if _, err := cleanQuery(tooLong); !errors.Is(err, errQueryTooLong) {
		t.Fatalf("overlong query: %v", err)
	}
	if _, _, err := Search(searchBook(), tooLong); !errors.Is(err, errQueryTooLong) {
		t.Fatalf("Search overlong: %v", err)
	}
	if q, err := cleanQuery("  hello   \t world  "); err != nil || q != "hello world" {
		t.Fatalf("whitespace collapse: %q %v", q, err)
	}
	// invalid UTF-8 bytes are dropped rather than breaking the match
	if hits, _, err := Search(searchBook(), "he\xffllo"); err != nil || len(hits) != 2 {
		t.Fatalf("invalid UTF-8 query: %+v %v", hits, err)
	}

	// Regex metacharacters are searched literally, not interpreted.
	b := &Book{Chapters: []Chapter{{Title: "特殊字符", Paragraphs: []string{
		"第一行 a.*b 是字面量。",
		"第二行 axxb 不应命中。",
		"第三行 a+b (c) [d] ^$ 都在。",
	}}}}
	for _, tc := range []struct {
		query string
		want  int
	}{
		{".*", 1},
		{"a.*b", 1},
		{"(c)", 1},
		{"[d]", 1},
		{"^$", 1},
		{"a+b", 1},
		{"axxb", 1},
		{"\\", 0},
	} {
		hits, _, err := Search(b, tc.query)
		if err != nil {
			t.Fatalf("%q: %v", tc.query, err)
		}
		if len(hits) != tc.want {
			t.Fatalf("%q: %d hits, want %d: %+v", tc.query, len(hits), tc.want, hits)
		}
	}
	// Overlapping matches are reported without duplicates (non-overlapping scan).
	ov := &Book{Chapters: []Chapter{{Title: "重叠", Paragraphs: []string{"aaaa"}}}}
	hits, _, err := Search(ov, "aa")
	if err != nil || len(hits) != 2 || hits[0].Offset != 0 || hits[1].Offset != 2 {
		t.Fatalf("overlapping: %+v %v", hits, err)
	}
}

// searchTxt is a book with known words in three chapters for page-jump tests. Chapter 2 is 16 lines at the full-page
// layout (15 lines a page by default): the late match sits on page 2 at 15 lines and on page 1 at 19 lines.
const searchTxt = `书名：寻词记
作者：测试

第一章 晨光
清晨的院子里有一棵老树，树下的石桌上刻着 KEYWORD_ALPHA 和 晨曦二字，院子角落还有一口老井和几丛青草，井水清冽，青草随风摇摆，阳光洒在石阶上，安静而温暖，远处的炊烟缓缓升起。
第二段讲的是微风与落叶，没有别的，只有安静的院子，屋檐下的风铃轻轻响着，午后的光线斜斜照进来，尘埃在光里慢慢飘动，时间仿佛停在了这一刻，连远处的狗吠都听不见了，连猫都睡着了，连灯都熄了，夜深了。

第二章 夜色
夜色降临，远处传来钟声，混着 English Phrase 与 KEYWORD_ALPHA。
这一段重复 KEYWORD_ALPHA 一次，还有繁星点点。
夜色中的长街安静而漫长灯火一盏一盏亮起来照着归人的脚步也照着远方的山影
夜色中的长街安静而漫长灯火一盏一盏亮起来照着归人的脚步也照着远方的山影
夜色中的长街安静而漫长灯火一盏一盏亮起来照着归人的脚步也照着远方的山影
夜色中的长街安静而漫长灯火一盏一盏亮起来照着归人的脚步也照着远方的山影
夜色中的长街安静而漫长灯火一盏一盏亮起来照着归人的脚步也照着远方的山影
夜色中的长街安静而漫长灯火一盏一盏亮起来照着归人的脚步也照着远方的山影
夜色中的长街安静而漫长灯火一盏一盏亮起来照着归人的脚步也照着远方的山影
夜色中的长街安静而漫长灯火一盏一盏亮起来照着归人的脚步也照着远方的山影
夜色中的长街安静而漫长灯火一盏一盏亮起来照着归人的脚步也照着远方的山影
夜色中的长街安静而漫长灯火一盏一盏亮起来照着归人的脚步也照着远方的山影
夜色中的长街安静而漫长灯火一盏一盏亮起来照着归人的脚步也照着远方的山影
夜色中的长街安静而漫长灯火一盏一盏亮起来照着归人的脚步也照着远方的山影
夜色中的长街安静而漫长灯火一盏一盏亮起来照着归人的脚步也照着远方的山影
第二处 KEYWORD_ALPHA 放在后面，测试翻页定位。

第三章 归途
归途上写着最后一句话：晨曦 与 KEYWORD_ALPHA 再次出现。
`

func searchTestApp(t *testing.T, pageChars int) (*App, string, *Book) {
	t.Helper()
	books := t.TempDir()
	if err := os.WriteFile(filepath.Join(books, "寻词记.txt"), []byte(searchTxt), 0o644); err != nil {
		t.Fatal(err)
	}
	a := newApp(t, books, t.TempDir())
	if pageChars > 0 {
		a.PageChars = pageChars
	}
	list, err := a.Lib.List()
	if err != nil || len(list) != 1 {
		t.Fatalf("list: %v %v", list, err)
	}
	b, err := a.Lib.Open(list[0])
	if err != nil {
		t.Fatal(err)
	}
	return a, list[0].ID, b
}

// searchRows returns the hit rows of a contents view.
func searchRows(v *wire.View) []wire.Component {
	for _, s := range v.Sections {
		if s.Title == "书内搜索" || s.Title == "Search in book" || s.Title == "本文内検索" {
			var out []wire.Component
			for _, c := range s.Items {
				if c.Type == "row" {
					out = append(out, c)
				}
			}
			return out
		}
	}
	return nil
}

// searchFooter returns the contents search section's footer.
func searchFooter(v *wire.View) string {
	for _, s := range v.Sections {
		if s.Title == "书内搜索" || s.Title == "Search in book" || s.Title == "本文内検索" {
			return s.Footer
		}
	}
	return ""
}

// searchSectionView returns the contents search section.
func searchSectionView(t *testing.T, v *wire.View) wire.Section {
	t.Helper()
	for _, s := range v.Sections {
		if s.Title == "书内搜索" || s.Title == "Search in book" || s.Title == "本文内検索" {
			return s
		}
	}
	t.Fatalf("no search section in %+v", v.Sections)
	return wire.Section{}
}

func doSearch(t *testing.T, a *App, state, query string, panel bool) (*wire.ActionResult, *wire.View) {
	t.Helper()
	q := req(state, "search", 15)
	q.Values = map[string]string{"q": query}
	var res *wire.ActionResult
	var err error
	if panel {
		pq := panelReq(state, "search")
		pq.Values = q.Values
		res, err = a.PanelAction(context.Background(), pq)
	} else {
		res, err = a.Action(context.Background(), q)
	}
	if err != nil || res == nil {
		t.Fatalf("search %q: %+v %v", query, res, err)
	}
	if res.View != nil {
		checkView(t, res.View, false)
	}
	return res, res.View
}

// pageOfFooter reads the page number from a reading page's footer ("本章 2/5 页 · 全书 10%" or "2/5 · 10%").
func pageOfFooter(t *testing.T, v *wire.View) (page, total int) {
	t.Helper()
	footer := pageSec(v).Footer
	footer = strings.TrimPrefix(footer, "本章 ")
	if _, err := fmt.Sscanf(footer, "%d/%d", &page, &total); err != nil {
		t.Fatalf("footer %q: %v", pageSec(v).Footer, err)
	}
	return page, total
}

func TestSearchFormAndJumpInFullPageAndPanel(t *testing.T) {
	a, id, b := searchTestApp(t, 600)
	// open the book, then its contents: a text field named q and a submitting Search button
	shelf := render(t, a, "")
	v := act(t, a, shelf, "open:"+id)
	toc := act(t, a, v, "toc")
	sec := searchSectionView(t, toc)
	var field *wire.Component
	var btn *wire.Component
	for i := range sec.Items {
		c := &sec.Items[i]
		switch c.Type {
		case "field":
			field = c
		case "button":
			if c.Action != nil && c.Action.ID == "search" {
				btn = c
			}
		}
	}
	if field == nil || field.Kind != "text" || field.Name != "q" || field.Label == "" || btn == nil || !btn.Action.Submit {
		t.Fatalf("search form: field=%+v btn=%+v", field, btn)
	}

	// empty and whitespace-only queries are refused with a toast and no new view
	for _, bad := range []string{"", "   ", "\t　"} {
		res, view := doSearch(t, a, toc.State, bad, false)
		if res.Toast != zhHans.searchEmpty || view != nil {
			t.Fatalf("empty query %q: %+v", bad, res)
		}
	}
	// overlong query is refused with the limit in the message
	res, view := doSearch(t, a, toc.State, strings.Repeat("字", maxQueryRunes+1), false)
	if view != nil || !strings.Contains(res.Toast, "120") {
		t.Fatalf("overlong query: %+v", res)
	}

	// a Chinese/English search: every hit row carries chapter title, excerpt and percentage
	res, found := doSearch(t, a, toc.State, "keyword_alpha", false)
	if res.Toast != "" || found == nil {
		t.Fatalf("search result: %+v", res)
	}
	if decodeState(found.State).Query != "keyword_alpha" || decodeState(found.State).View != "toc" {
		t.Fatalf("state after search: %s", found.State)
	}
	hits := searchRows(found)
	if len(hits) != 5 {
		t.Fatalf("%d hits, want 5: %+v", len(hits), hits)
	}
	if footer := searchFooter(found); !strings.Contains(footer, "5") {
		t.Fatalf("search footer %q", footer)
	}
	chapters := []string{"第一章 晨光", "第二章 夜色", "第二章 夜色", "第二章 夜色", "第三章 归途"}
	for i, h := range hits {
		if h.Title != chapters[i] || !strings.Contains(strings.ToUpper(h.Subtitle), "KEYWORD_ALPHA") || h.Value == "" || h.Action == nil {
			t.Fatalf("hit %d: %+v", i, h)
		}
		if n := utf8.RuneCountInString(h.Subtitle); n > excerptMost {
			t.Fatalf("hit %d excerpt %d runes", i, n)
		}
	}

	// jumping to a late hit opens the page holding it, updates progress, and keeps the query for Contents.
	hit := hits[3] // the late hit of chapter 2
	targetC, targetO, ok := parsePlace(strings.TrimPrefix(hit.Action.ID, "jump:"))
	if !ok || targetC != 2 {
		t.Fatalf("hit action %q", hit.Action.ID)
	}
	page := act(t, a, found, hit.Action.ID)
	st := decodeState(page.State)
	if st.View != "read" || st.Chapter != targetC || st.Offset != targetO {
		t.Fatalf("jump state %+v, want chapter %d offset %d", st, targetC, targetO)
	}
	if !strings.Contains(strings.ToUpper(squash(pageText(page))), "KEYWORD_ALPHA") {
		t.Fatalf("jumped page does not show the match: %q", clip(pageText(page), 60))
	}
	if p, ok := a.Store.Get(id); !ok || p.Chapter != targetC || p.Offset != targetO {
		t.Fatalf("progress after jump: %+v %v", p, ok)
	}
	// page number matches the layout's pagination of that offset; at 15 lines the hit is on page 2
	fullPages := Paginate(b.Chapters[targetC], a.measure())
	wantPage := PageOf(fullPages, targetO) + 1
	if got, _ := pageOfFooter(t, page); got != wantPage || wantPage != 2 {
		t.Fatalf("jump landed on page %d, want %d (page 2)", got, wantPage)
	}

	// Contents keeps the query and results; changing the page length keeps them and still lands on the match
	tocAgain := act(t, a, page, "toc")
	if decodeState(tocAgain.State).Query != "keyword_alpha" || len(searchRows(tocAgain)) != 5 {
		t.Fatalf("contents lost the search: %s", tocAgain.State)
	}
	res, tocLonger := actResult(t, a, tocAgain.State, "len:+")
	if res.Toast == "" || tocLonger == nil || len(searchRows(tocLonger)) != 5 {
		t.Fatalf("len:+ lost search: %+v", res)
	}
	longerPages := Paginate(b.Chapters[targetC], a.measure())
	page2 := act(t, a, tocLonger, hit.Action.ID)
	if st2 := decodeState(page2.State); st2.Chapter != targetC || st2.Offset != targetO {
		t.Fatalf("jump after len:+ at %+v", st2)
	}
	if !strings.Contains(strings.ToUpper(squash(pageText(page2))), "KEYWORD_ALPHA") {
		t.Fatal("page after len:+ does not show the match")
	}
	if got, _ := pageOfFooter(t, page2); got != PageOf(longerPages, targetO)+1 || got != 1 {
		t.Fatalf("jump after len:+ page %d, want %d (page 1)", got, PageOf(longerPages, targetO)+1)
	}

	// the side panel: the same search form, results and jump, laid out in panel lines
	tocPanel := panelAct(t, a, page2, "toc")
	if decodeState(tocPanel.State).Query != "keyword_alpha" || len(searchRows(tocPanel)) != 5 {
		t.Fatalf("panel contents lost the search: %s", tocPanel.State)
	}
	if sec := searchSectionView(t, tocPanel); len(sec.Items) < 2 {
		t.Fatalf("panel search section %+v", sec)
	}
	pjump := panelAct(t, a, tocPanel, hit.Action.ID)
	pst := decodeState(pjump.State)
	if pst.View != "read" || pst.Chapter != targetC || pst.Offset != targetO {
		t.Fatalf("panel jump state %+v", pst)
	}
	if !strings.Contains(strings.ToUpper(squash(pageText(pjump))), "KEYWORD_ALPHA") {
		t.Fatalf("panel page does not show the match: %q", clip(pageText(pjump), 60))
	}
	panelPages := Paginate(b.Chapters[targetC], Measure{LineChars: panelLineChars, Lines: a.panel().lines()})
	if got, _ := pageOfFooter(t, pjump); got != PageOf(panelPages, targetO)+1 {
		t.Fatalf("panel jump page %d, want %d", got, PageOf(panelPages, targetO)+1)
	}
	// change the panel page length, search again in the panel, jump, and verify the new pagination
	pres, tocPanel2 := panelActResult(t, a, tocPanel.State, "len:+")
	if pres.Toast != "每页 28 行" || tocPanel2 == nil {
		t.Fatalf("panel len:+: %+v", pres)
	}
	pres, pfound := doSearch(t, a, tocPanel2.State, "繁星", true)
	if pres.Toast != "" || pfound == nil || len(searchRows(pfound)) != 1 {
		t.Fatalf("panel search: %+v", pres)
	}
	phit := searchRows(pfound)[0]
	pc, po, _ := parsePlace(strings.TrimPrefix(phit.Action.ID, "jump:"))
	pjump2 := panelAct(t, a, pfound, phit.Action.ID)
	if st := decodeState(pjump2.State); st.Chapter != pc || st.Offset != po {
		t.Fatalf("panel second jump state %+v", st)
	}
	if !strings.Contains(pageText(pjump2), "繁星") {
		t.Fatalf("panel second jump page lacks 繁星: %q", clip(pageText(pjump2), 40))
	}
	panelPages2 := Paginate(b.Chapters[pc], Measure{LineChars: panelLineChars, Lines: a.panel().lines()})
	if got, _ := pageOfFooter(t, pjump2); got != PageOf(panelPages2, po)+1 {
		t.Fatalf("panel second jump page %d, want %d", got, PageOf(panelPages2, po)+1)
	}

	// search with no matches says so in the footer
	res, none := doSearch(t, a, toc.State, "不存在的词", false)
	if res.Toast != "" || none == nil || len(searchRows(none)) != 0 || !strings.Contains(searchFooter(none), "不存在的词") {
		t.Fatalf("no-hit search: %+v footer=%q", res, searchFooter(none))
	}
	// a query with more than maxSearchHits matches reports the limit
	many := t.TempDir()
	var sb strings.Builder
	sb.WriteString("第一章 重复\n")
	for i := 0; i < maxSearchHits+5; i++ {
		sb.WriteString("重复词又出现了。\n")
	}
	sb.WriteString("第二章 另一章\n别的内容。\n")
	if err := os.WriteFile(filepath.Join(many, "重复.txt"), []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	am := newApp(t, many, t.TempDir())
	mshelf := render(t, am, "")
	mv := act(t, am, mshelf, rows(mshelf)[0].Action.ID)
	mtoc := act(t, am, mv, "toc")
	_, mfound := doSearch(t, am, mtoc.State, "重复词", false)
	if got := searchRows(mfound); len(got) != maxSearchHits || !strings.Contains(searchFooter(mfound), fmt.Sprintf("%d", maxSearchHits)) {
		t.Fatalf("truncated search: %d rows footer=%q", len(got), searchFooter(mfound))
	}
}

// actResult runs an action and returns its result and view (view may be nil for toast-only answers).
func actResult(t *testing.T, a *App, state, action string) (*wire.ActionResult, *wire.View) {
	t.Helper()
	res, err := a.Action(context.Background(), req(state, action, 15))
	if err != nil || res == nil {
		t.Fatalf("%s: %+v %v", action, res, err)
	}
	if res.View != nil {
		checkView(t, res.View, false)
	}
	return res, res.View
}

func panelActResult(t *testing.T, a *App, state, action string) (*wire.ActionResult, *wire.View) {
	t.Helper()
	res, err := a.PanelAction(context.Background(), panelReq(state, action))
	if err != nil || res == nil {
		t.Fatalf("panel %s: %+v %v", action, res, err)
	}
	if res.View != nil {
		checkView(t, res.View, false)
	}
	return res, res.View
}

// squash removes all whitespace, for comparing page text with chapter text.
func squash(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
}

// independentPercent computes a position's share of the book directly from the paragraphs, without Percent.
func independentPercent(b *Book, chapter, offset int) float64 {
	total, before := 0, 0
	for i, ch := range b.Chapters {
		n := 0
		for _, p := range ch.Paragraphs {
			n += utf8.RuneCountInString(p) + 1
		}
		total += n
		if i < chapter {
			before += n
		}
	}
	if total == 0 {
		return 0
	}
	r := float64(before+offset) / float64(total)
	if r > 1 {
		return 1
	}
	return r
}

// TestSearchKeepsBookFolderUntouched runs search and jumps and proves the books folder did not change.
func TestSearchKeepsBookFolderUntouched(t *testing.T) {
	books := t.TempDir()
	if err := os.WriteFile(filepath.Join(books, "寻词记.txt"), []byte(searchTxt), 0o644); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, books)
	a := newApp(t, books, t.TempDir())
	shelf := render(t, a, "")
	v := act(t, a, shelf, rows(shelf)[0].Action.ID)
	toc := act(t, a, v, "toc")
	_, found := doSearch(t, a, toc.State, "晨曦", false)
	hits := searchRows(found)
	if len(hits) == 0 {
		t.Fatal("no hits for 晨曦")
	}
	for _, h := range hits {
		act(t, a, found, h.Action.ID)
	}
	if after := snapshot(t, books); after != before {
		t.Fatalf("books folder changed:\n%s\n%s", before, after)
	}
}

// TestSearchStateIsSanitizedAndQuerySurvivesNavigation pins two state-boundary rules: a phrase arriving in page state
// is cleaned and bounded before it reaches the field, the results or the returned state; and the phrase survives
// jumping to a hit, re-rendering the side panel, picking a chapter, and moving to the next or previous chapter, so
// Contents always brings the results back.
func TestSearchStateIsSanitizedAndQuerySurvivesNavigation(t *testing.T) {
	a, id, _ := searchTestApp(t, 600)
	cases := []struct {
		raw, want string
	}{
		{"   ", ""},
		{"\u202eabc", "abc"},
		{strings.Repeat("字", maxQueryRunes+1), ""},
		{strings.Repeat("x", 15000), ""},
	}
	for _, tc := range cases {
		rawState, err := json.Marshal(State{View: "toc", Book: id, Query: tc.raw})
		if err != nil {
			t.Fatal(err)
		}
		v := render(t, a, string(rawState))
		if got := decodeState(v.State).Query; got != tc.want {
			t.Fatalf("state %q: query %q, want %q", clip(tc.raw, 20), got, tc.want)
		}
		sec := searchSectionView(t, v)
		var fieldVal string
		for _, c := range sec.Items {
			if c.Type == "field" {
				fieldVal = c.Value
			}
		}
		if fieldVal != tc.want {
			t.Fatalf("state %q: field value %q, want %q", clip(tc.raw, 20), fieldVal, tc.want)
		}
		rawView, _ := json.Marshal(v)
		if strings.ContainsRune(string(rawView), '\u202e') || strings.ContainsRune(string(rawView), '\u0000') {
			t.Fatalf("state %q: unsafe rune reached the view", clip(tc.raw, 20))
		}
		if len(v.State) > 1024 {
			t.Fatalf("state %q: returned state is %d bytes", clip(tc.raw, 20), len(v.State))
		}
		if tc.want == "" && sec.Footer != "" {
			t.Fatalf("state %q: unexpected footer %q", clip(tc.raw, 20), sec.Footer)
		}
	}

	shelf := render(t, a, "")
	v := act(t, a, shelf, "open:"+id)
	toc := act(t, a, v, "toc")
	_, found := doSearch(t, a, toc.State, "keyword_alpha", false)
	hits := searchRows(found)
	if len(hits) == 0 {
		t.Fatal("no hits")
	}
	jumped := act(t, a, found, hits[0].Action.ID)
	if decodeState(jumped.State).Query != "keyword_alpha" {
		t.Fatalf("hit jump dropped the query: %s", jumped.State)
	}
	if back := act(t, a, jumped, "toc"); len(searchRows(back)) != 5 {
		t.Fatalf("Contents after hit jump lost results: %+v", searchRows(back))
	}
	// picking a chapter row from the search results keeps the phrase
	chView := act(t, a, found, "ch:0")
	if decodeState(chView.State).Query != "keyword_alpha" {
		t.Fatalf("chapter pick dropped the query: %s", chView.State)
	}
	if chToc := act(t, a, chView, "toc"); len(searchRows(chToc)) != 5 {
		t.Fatalf("Contents after chapter pick lost results: %+v", searchRows(chToc))
	}
	// next/previous chapter from the contents keep the phrase
	next := act(t, a, found, "chnext")
	if decodeState(next.State).Query != "keyword_alpha" {
		t.Fatalf("next chapter dropped the query: %s", next.State)
	}
	prev := act(t, a, next, "chprev")
	if decodeState(prev.State).Query != "keyword_alpha" {
		t.Fatalf("previous chapter dropped the query: %s", prev.State)
	}
	// the side panel: re-rendering a read state keeps the phrase and results
	panelRead := panelRender(t, a, jumped.State)
	if decodeState(panelRead.State).Query != "keyword_alpha" {
		t.Fatalf("panel re-render dropped the query: %s", panelRead.State)
	}
	panelToc := panelAct(t, a, panelRead, "toc")
	if len(searchRows(panelToc)) != 5 {
		t.Fatalf("panel Contents lost results: %+v", searchRows(panelToc))
	}
	panelAgain := panelRender(t, a, panelToc.State)
	if len(searchRows(panelAgain)) != 5 {
		t.Fatalf("panel Contents re-render lost results: %+v", searchRows(panelAgain))
	}
}

// wantPercentText formats a position's percentage independently of the percent helper.
func wantPercentText(b *Book, chapter, offset int) string {
	r := independentPercent(b, chapter, offset)
	if r > 0 && r < 0.01 {
		return "<1%"
	}
	return fmt.Sprintf("%.0f%%", r*100)
}
