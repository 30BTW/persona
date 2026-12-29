package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"
)

func tagsFixture(t *testing.T, respond func(path string, q url.Values) (int, string)) *app {
	t.Helper()
	a := &app{client: newClient("https://memos.example.com", testToken), username: "reader", creator: "users/reader", receipts: newWriteStore("")}
	a.client.http.Transport = checklistTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer "+testToken || r.URL.Host != "memos.example.com" ||
			strings.Contains(r.URL.String(), testToken) || r.Body != nil {
			t.Fatal("unexpected tag request")
		}
		status, data := respond(r.URL.Path, r.URL.Query())
		return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(data))}, nil
	})
	return a
}

func sortedStrings(in []string) []string {
	out := slices.Clone(in)
	slices.Sort(out)
	return out
}

func TestTagExtractionSupportsLanguagesHierarchyAndNormalization(t *testing.T) {
	long64 := strings.Repeat("长", maxTagRunes)
	long65 := strings.Repeat("长", maxTagRunes+1)
	content := strings.Join([]string{
		"#工作/复盘 #reading-list #2026目标 #a_b-c/d (#括号) #trail/ #dash- #_under #tag，中文",
		"\u202e#bidi-clean #bad\u202eend \\#escaped ##double C#sharp foo#bar #-bad #/bad #___ #a//b",
		"#हिन्दी #e\u0301 #dash-- #a//",
		"#" + long64 + " #" + long65 + " #工作/复盘",
	}, "\n")
	got := extractNoteTags(content, nil, maxTagsPerNote)
	want := sortedStrings([]string{
		"工作/复盘", "reading-list", "2026目标", "a_b-c/d", "括号", "trail", "dash", "_under", "tag",
		"bidi-clean", "bad", "हिन्दी", "e\u0301", long64,
	})
	if !slices.Equal(got, want) {
		t.Fatalf("content tags = %v, want %v", got, want)
	}
	if !slices.IsSorted(got) {
		t.Fatalf("tags not sorted: %v", got)
	}
	for _, tag := range got {
		if canonical, ok := normalizeTagBody(tag); !ok || canonical != tag {
			t.Fatalf("tag %q is not canonical: %q %v", tag, canonical, ok)
		}
		if utf8.RuneCountInString(tag) > maxTagRunes {
			t.Fatalf("tag %q exceeds rune limit", tag)
		}
		for _, r := range tag {
			if isBiDiControl(r) || isLineSeparator(r) {
				t.Fatalf("tag %q kept unsafe rune %U", tag, r)
			}
		}
	}

	apiTags := []string{"api", "#hash", "with space", "ctl\u202e", "  trimmed  ", strings.Repeat("x", maxTagRunes+1), "a\nb", "", "___", "#"}
	got = extractNoteTags("#from-content", apiTags, maxTagsPerNote)
	want = sortedStrings([]string{"api", "hash", "ctl", "trimmed", "ab", "from-content"})
	if !slices.Equal(got, want) {
		t.Fatalf("api tags = %v, want %v", got, want)
	}

	// The per-note cap keeps the first tags in encounter order (API tags first).
	many := make([]string, 0, 40)
	for i := range 40 {
		many = append(many, fmt.Sprintf("t%02d", i))
	}
	got = extractNoteTags("#content-ignored", many, maxTagsPerNote)
	if len(got) != maxTagsPerNote {
		t.Fatalf("capped tag count = %d, want %d", len(got), maxTagsPerNote)
	}
	for i := range maxTagsPerNote {
		if got[i] != fmt.Sprintf("t%02d", i) {
			t.Fatalf("capped tag[%d] = %q", i, got[i])
		}
	}
}

func TestTagExtractionSkipsCodeHeadingsAndURLAnchors(t *testing.T) {
	content := strings.Join([]string{
		"# 标题",
		"## 二级标题",
		"   # 缩进标题",
		"#\t制表标题",
		"普通 #可见 (#括号) 「#引号」 #tag，结束",
		"`inline #代码` 和 ``double ` #双反引号`` 后 #码后",
		"```go",
		"#围栏",
		"```",
		"~~~md",
		"#波浪",
		"~~~",
		"  ```text",
		"  #缩进围栏",
		"  ```",
		"````",
		"#长围栏内",
		"```",
		"#仍在长围栏内",
		"````",
		"#长围栏外",
		"```inline``` #围栏后",
		"https://example.com/a#sec foo#bar /#slash ?q#query &x#amp =x#eq ?#问 &#符 =#等",
		"\\#转义 \\\\#双反斜杠 `未闭合 #未闭合标签",
		"",
		"\\`#转义反引号\\` `code\\` #代码外`",
		"",
		"`跨行代码",
		"#跨行隐藏` 之后 #跨行后",
		"> ```",
		"> #引用围栏",
		"> ```",
		"> #引用可见",
	}, "\n")
	got := extractNoteTags(content, nil, maxTagsPerNote)
	want := sortedStrings([]string{"可见", "括号", "引号", "tag", "码后", "长围栏外", "围栏后", "双反斜杠", "未闭合标签", "转义反引号", "代码外", "跨行后", "引用可见"})
	if !slices.Equal(got, want) {
		t.Fatalf("tags = %v, want %v", got, want)
	}
	for _, forbidden := range []string{"标题", "二级标题", "缩进标题", "制表标题", "代码", "双反引号", "围栏", "波浪", "缩进围栏", "长围栏内", "仍在长围栏内", "sec", "bar", "slash", "query", "amp", "eq", "问", "符", "等", "转义", "跨行隐藏", "引用围栏"} {
		if slices.Contains(got, forbidden) {
			t.Fatalf("extracted forbidden tag %q in %v", forbidden, got)
		}
	}
}

func TestTagExtractionRespectsMarkdownContainersAndTruncation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content string
		want    []string
	}{
		{"four-space line is indented code not a fence", "    ```\n#visible\n    ```\n", []string{"visible"}},
		{"indented closing does not close a fence", "```\n#hidden\n    ```\n#stillhidden\n```\n#visible\n", []string{"visible"}},
		{"blockquote closing does not close a top-level fence", "```\n#hidden\n> ```\n#visible\n", nil},
		{"blockquote fence", "> ```\n> #hidden\n> ```\n> #visible\n", []string{"visible"}},
		{"blockquote fence ends with the quote", "> ```\n> #hidden\n\n#visible\n", []string{"visible"}},
		{"list fence", "- ```\n  #hidden\n  ```\n#after\n", []string{"after"}},
		{"blank line breaks an inline code span", "`open\n   \n#tag`\n", []string{"tag"}},
		{"heading interrupts an inline code span", "`open\n# Heading\n#tag`\n", []string{"tag"}},
		{"truncation inside a fence hides the fence", "#kept\n\n```\n" + strings.Repeat("x\n", maxTagNoteBytes/2) + "#hidden\n```\n#after\n", []string{"kept"}},
		{"truncation inside a multiline code span hides the paragraph", "#kept\n\n`" + strings.Repeat("x\n", maxTagNoteBytes/2) + "#hidden`\n#after\n", []string{"kept"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := extractNoteTags(tc.content, nil, maxTagsPerNote)
			if !slices.Equal(got, sortedStrings(tc.want)) {
				t.Fatalf("tags = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestTagExtractionBoundsPerNoteScanAndSource(t *testing.T) {
	// Repeated tags stay deduplicated and bounded.
	repeated := strings.Repeat("#dup ", 5000)
	if got := extractNoteTags(repeated, nil, maxTagsPerNote); !slices.Equal(got, []string{"dup"}) {
		t.Fatalf("repeated tags = %v", got)
	}

	// Truncating an oversized note never yields a partial tag at the cut.
	cutoff := strings.Repeat("x", maxTagNoteBytes-2) + "#cutoff"
	if got := extractNoteTags(cutoff, nil, maxTagsPerNote); len(got) != 0 {
		t.Fatalf("cutoff tag extracted: %v", got)
	}
	kept := "#kept " + strings.Repeat("x", maxTagNoteBytes)
	if got := extractNoteTags(kept, nil, maxTagsPerNote); !slices.Equal(got, []string{"kept"}) {
		t.Fatalf("complete tag before cut lost: %v", got)
	}

	oversized := strings.Repeat("x", maxTagNoteBytes+1)
	tooManyNotes := make([]memo, 0, 20)
	for i := range 20 {
		tooManyNotes = append(tooManyNotes, memo{
			Name: fmt.Sprintf("memos/big-%d", i), Creator: "users/reader", State: "NORMAL",
			Content: strings.Repeat("x", 60<<10) + fmt.Sprintf(" #big-%d", i), Snippet: "big",
		})
	}
	manyTags := make([]memo, 0, 17)
	for i := range 17 {
		var b strings.Builder
		for j := range maxTagsPerNote {
			fmt.Fprintf(&b, "#n%02dt%02d ", i, j)
		}
		manyTags = append(manyTags, memo{
			Name: fmt.Sprintf("memos/tags-%d", i), Creator: "users/reader", State: "NORMAL", Content: b.String(), Snippet: "tags",
		})
	}
	pageWith := func(items []memo) string {
		raw, _ := json.Marshal(memoPage{Memos: items})
		return string(raw)
	}
	for _, tc := range []struct {
		name  string
		notes []memo
		query string
	}{
		{"oversized note", []memo{{Name: "memos/huge", Creator: "users/reader", State: "NORMAL", Content: oversized, Snippet: "huge"}}, `{}`},
		{"total source bytes", tooManyNotes, `{}`},
		{"too many distinct tags", manyTags, `{}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := tagsFixture(t, func(path string, q url.Values) (int, string) {
				if path != "/api/memos" {
					t.Fatalf("unexpected path %s", path)
				}
				return 200, pageWith(tc.notes)
			})
			text, err := a.callTool(t.Context(), tagsTool, []byte(tc.query))
			if text != "" || err == nil || err.Error() != textsFor("en").tagLimit {
				t.Fatalf("got text=%q err=%v", text, err)
			}
			if got := a.status()["state"]; got != "ok" {
				t.Fatalf("limit error poisoned status: %v", got)
			}
		})
	}

	// A single note with many tags is capped, not rejected.
	a := tagsFixture(t, func(_ string, _ url.Values) (int, string) {
		return 200, pageWith(manyTags[:1])
	})
	text, err := a.callTool(t.Context(), tagsTool, []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var ans tagLeaderboardAnswer
	if err := json.Unmarshal([]byte(text), &ans); err != nil || ans.Notes != 1 || ans.TotalTags != maxTagsPerNote {
		t.Fatalf("per-note cap: %s %v", text, err)
	}
}

func TestTagLeaderboardOrderCountsPinnedUTCAndPagination(t *testing.T) {
	var tokens, filters []string
	page := func(items []memo, next string) string {
		raw, _ := json.Marshal(memoPage{Memos: items, NextPageToken: next})
		return string(raw)
	}
	m1 := memo{Name: "memos/m1", Creator: "users/reader", State: "NORMAL", Content: "#工作/复盘 #阅读", Tags: []string{"API"}, CreateTime: "2026-11-09T10:00:00+08:00", Snippet: "one"}
	m2 := memo{Name: "memos/m2", Creator: "users/reader", State: "NORMAL", Content: "#工作/复盘 #阅读 #工作/复盘", CreateTime: "2026-11-09T01:30:00Z", Snippet: "two"}
	m3 := memo{Name: "memos/m3", Creator: "users/reader", State: "NORMAL", Content: "#API #alpha", CreateTime: "2026-11-08T00:00:00-05:00", Pinned: true, Snippet: "three"}
	m4 := memo{Name: "memos/m4", Creator: "users/reader", State: "NORMAL", Content: "plain", CreateTime: "2026-11-07T00:00:00Z", Snippet: "four"}
	a := tagsFixture(t, func(path string, q url.Values) (int, string) {
		if path != "/api/memos" || q.Get("pageSize") != "50" || q.Get("state") != "NORMAL" || q.Get("orderBy") != "pinned desc, create_time desc" {
			t.Fatalf("unexpected list query: %s %v", path, q)
		}
		filters = append(filters, q.Get("filter"))
		tok := q.Get("pageToken")
		tokens = append(tokens, tok)
		if strings.Contains(q.Get("filter"), "pinned == true") {
			return 200, page([]memo{m3}, "")
		}
		switch tok {
		case "":
			return 200, page([]memo{m1, m2}, "page-2")
		case "page-2":
			return 200, page([]memo{m3, m4}, "page-3")
		default:
			t.Fatalf("unexpected page token %q", tok)
			return 500, ""
		}
	})
	text, err := a.callTool(t.Context(), tagsTool, []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{testToken, "memos.example.com", "users/reader", "secret", "page-2", "page-3"} {
		if strings.Contains(text, secret) {
			t.Fatalf("leaderboard leaked %q: %s", secret, text)
		}
	}
	var ans tagLeaderboardAnswer
	if err := json.Unmarshal([]byte(text), &ans); err != nil {
		t.Fatal(err)
	}
	if ans.Mode != "tags" || ans.Pages != 2 || ans.Notes != 4 || !ans.More || ans.TotalTags != 4 || ans.Returned != 4 {
		t.Fatalf("leaderboard summary: %+v", ans)
	}
	wantTags := []tagSummary{
		{Tag: "API", Notes: 2, Pinned: 1, LatestTime: "2026-11-09T02:00:00Z"},
		{Tag: "工作/复盘", Notes: 2, Pinned: 0, LatestTime: "2026-11-09T02:00:00Z"},
		{Tag: "阅读", Notes: 2, Pinned: 0, LatestTime: "2026-11-09T02:00:00Z"},
		{Tag: "alpha", Notes: 1, Pinned: 1, LatestTime: "2026-11-08T05:00:00Z"},
	}
	if !slices.Equal(ans.Tags, wantTags) {
		t.Fatalf("leaderboard rows = %+v, want %+v", ans.Tags, wantTags)
	}
	if !slices.Equal(tokens, []string{"", "page-2"}) || !slices.Equal(filters, []string{`creator == "users/reader"`, `creator == "users/reader"`}) {
		t.Fatalf("tokens=%v filters=%v", tokens, filters)
	}

	// limit truncates rows while total_tags keeps the full distinct count.
	text, err = a.callTool(t.Context(), tagsTool, []byte(`{"limit":2}`))
	if err != nil {
		t.Fatal(err)
	}
	ans = tagLeaderboardAnswer{}
	if err := json.Unmarshal([]byte(text), &ans); err != nil || ans.TotalTags != 4 || ans.Returned != 2 || len(ans.Tags) != 2 || ans.Tags[0].Tag != "API" {
		t.Fatalf("limited leaderboard: %s %v", text, err)
	}

	// pinned_only sends the pinned filter and ignores any unpinned rows returned.
	text, err = a.callTool(t.Context(), tagsTool, []byte(`{"pinned_only":true}`))
	if err != nil {
		t.Fatal(err)
	}
	ans = tagLeaderboardAnswer{}
	if err := json.Unmarshal([]byte(text), &ans); err != nil || ans.Notes != 1 || ans.TotalTags != 2 || ans.More ||
		!slices.Equal(ans.Tags, []tagSummary{
			{Tag: "alpha", Notes: 1, Pinned: 1, LatestTime: "2026-11-08T05:00:00Z"},
			{Tag: "API", Notes: 1, Pinned: 1, LatestTime: "2026-11-08T05:00:00Z"},
		}) {
		t.Fatalf("pinned leaderboard: %s %v", text, err)
	}
	if filters[len(filters)-1] != `creator == "users/reader" && pinned == true` {
		t.Fatalf("pinned filter = %q", filters[len(filters)-1])
	}

	// At most 5 source pages are fetched even when the server keeps offering more.
	var fiveCalls atomic.Int32
	five := tagsFixture(t, func(_ string, q url.Values) (int, string) {
		n := fiveCalls.Add(1)
		return 200, page([]memo{{Name: fmt.Sprintf("memos/p%d", n), Creator: "users/reader", State: "NORMAL", Content: fmt.Sprintf("#tag%d", n), Snippet: "p"}}, fmt.Sprintf("t%d", n))
	})
	text, err = five.callTool(t.Context(), tagsTool, []byte(`{"pages":5}`))
	if err != nil {
		t.Fatal(err)
	}
	ans = tagLeaderboardAnswer{}
	if err := json.Unmarshal([]byte(text), &ans); err != nil || ans.Pages != 5 || ans.Notes != 5 || !ans.More || fiveCalls.Load() != 5 {
		t.Fatalf("five pages: %s %v calls=%d", text, err, fiveCalls.Load())
	}
}

func TestTagQueryExactSubtreeLimitAndFriendlyEmpty(t *testing.T) {
	notes := []memo{
		{Name: "memos/m1", Creator: "users/reader", State: "NORMAL", Content: "#工作", Snippet: "One\u202e title\nline", Pinned: true, CreateTime: "2026-11-09T10:00:00+08:00", UpdateTime: "2026-11-09T11:00:00+08:00"},
		{Name: "memos/m2", Creator: "users/reader", State: "NORMAL", Content: "#工作/复盘", Snippet: "Two", CreateTime: "2026-11-08T10:00:00Z"},
		{Name: "memos/m3", Creator: "users/reader", State: "NORMAL", Content: "#工作/复盘/2026\n正文\u202e隐藏\u2028第二行", Snippet: "", CreateTime: "2026-11-07T10:00:00Z"},
		{Name: "memos/m4", Creator: "users/reader", State: "NORMAL", Content: "#工作台", Snippet: "Four"},
		{Name: "memos/m5", Creator: "users/reader", State: "NORMAL", Content: "#其他", Snippet: strings.Repeat("长", 200)},
		{Name: "memos/m6", Creator: "users/reader", State: "NORMAL", Content: "no tags", Snippet: "Six"},
	}
	rawPage, _ := json.Marshal(memoPage{Memos: notes})
	a := tagsFixture(t, func(path string, _ url.Values) (int, string) {
		if path != "/api/memos" {
			t.Fatalf("unexpected path %s", path)
		}
		return 200, string(rawPage)
	})
	call := func(input string) tagMatchesAnswer {
		t.Helper()
		text, err := a.callTool(t.Context(), tagsTool, []byte(input))
		if err != nil {
			t.Fatalf("%s: %v", input, err)
		}
		for _, secret := range []string{testToken, "memos.example.com", "users/reader"} {
			if strings.Contains(text, secret) {
				t.Fatalf("%s leaked %q: %s", input, secret, text)
			}
		}
		var ans tagMatchesAnswer
		if err := json.Unmarshal([]byte(text), &ans); err != nil {
			t.Fatalf("%s: %v: %s", input, err, text)
		}
		return ans
	}

	exact := call(`{"tag":"工作"}`)
	if exact.Mode != "notes" || exact.Tag != "工作" || exact.Match != "exact" || exact.Matches != 1 || exact.Returned != 1 ||
		len(exact.NotesList) != 1 || exact.NotesList[0].MemoID != "m1" || !exact.NotesList[0].Pinned ||
		exact.NotesList[0].CreateTime != "2026-11-09T02:00:00Z" || exact.NotesList[0].UpdateTime != "2026-11-09T03:00:00Z" ||
		exact.NotesList[0].Summary != "One title line" {
		t.Fatalf("exact match: %+v", exact)
	}
	hashExact := call(`{"tag":"#工作/复盘"}`)
	if hashExact.Tag != "工作/复盘" || hashExact.Match != "exact" || hashExact.Matches != 1 || hashExact.NotesList[0].MemoID != "m2" {
		t.Fatalf("hash exact: %+v", hashExact)
	}
	subtree := call(`{"tag":"工作/"}`)
	if subtree.Tag != "工作" || subtree.Match != "subtree" || subtree.Matches != 3 || subtree.Returned != 3 || len(subtree.NotesList) != 3 {
		t.Fatalf("subtree: %+v", subtree)
	}
	if subtree.NotesList[0].MemoID != "m1" || subtree.NotesList[1].MemoID != "m2" || subtree.NotesList[2].MemoID != "m3" {
		t.Fatalf("subtree order: %+v", subtree.NotesList)
	}
	if strings.ContainsAny(subtree.NotesList[2].Summary, "\u202e\u2028\n") || !strings.Contains(subtree.NotesList[2].Summary, "正文隐藏 第二行") {
		t.Fatalf("m3 summary not sanitized: %q", subtree.NotesList[2].Summary)
	}
	nested := call(`{"tag":"#工作/复盘/"}`)
	if nested.Tag != "工作/复盘" || nested.Match != "subtree" || nested.Matches != 2 || len(nested.NotesList) != 2 || nested.NotesList[1].MemoID != "m3" {
		t.Fatalf("nested subtree: %+v", nested)
	}
	limited := call(`{"tag":"工作/","limit":1}`)
	if limited.Matches != 3 || limited.Returned != 1 || len(limited.NotesList) != 1 || limited.NotesList[0].MemoID != "m1" {
		t.Fatalf("limited subtree: %+v", limited)
	}
	long := call(`{"tag":"其他"}`)
	if long.Matches != 1 || utf8.RuneCountInString(long.NotesList[0].Summary) != maxTagSummaryRunes || !strings.HasSuffix(long.NotesList[0].Summary, "…") {
		t.Fatalf("long summary clip: %+v", long)
	}

	for _, lang := range []string{"en", "ja", "zh-Hans"} {
		a.client.locale = lang
		text, err := a.callTool(t.Context(), tagsTool, []byte(`{"tag":"不存在"}`))
		if err != nil {
			t.Fatal(err)
		}
		var empty tagMatchesAnswer
		if err := json.Unmarshal([]byte(text), &empty); err != nil {
			t.Fatal(err)
		}
		if empty.Matches != 0 || empty.Returned != 0 || empty.NotesList == nil || len(empty.NotesList) != 0 || empty.Message != textsFor(lang).tagNoMatch {
			t.Fatalf("%s empty match: %s", lang, text)
		}
		if !strings.Contains(text, `"notes":[]`) {
			t.Fatalf("%s empty notes not []: %s", lang, text)
		}
	}

	plain, _ := json.Marshal(memoPage{Memos: []memo{{Name: "memos/p1", Creator: "users/reader", State: "NORMAL", Content: "plain text", Snippet: "plain"}}})
	noTags := tagsFixture(t, func(_ string, _ url.Values) (int, string) { return 200, string(plain) })
	for _, lang := range []string{"en", "ja", "zh-Hans"} {
		noTags.client.locale = lang
		text, err := noTags.callTool(t.Context(), tagsTool, []byte(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		var board tagLeaderboardAnswer
		if err := json.Unmarshal([]byte(text), &board); err != nil {
			t.Fatal(err)
		}
		if board.TotalTags != 0 || board.Tags == nil || len(board.Tags) != 0 || board.Message != textsFor(lang).tagEmpty || !strings.Contains(text, `"tags":[]`) {
			t.Fatalf("%s empty leaderboard: %s", lang, text)
		}
	}
}

func TestTagsToolStrictInputAndDiscovery(t *testing.T) {
	a := tagsFixture(t, func(path string, _ url.Values) (int, string) {
		t.Fatal("invalid request reached Memos")
		return 500, ""
	})
	for _, method := range []string{"tools.list", "actions.list"} {
		result, err := a.connector(t.Context(), method, []byte("{}"))
		if err != nil {
			t.Fatal(err)
		}
		tools := result.(map[string]any)["tools"].([]tool)
		if slices.ContainsFunc(tools, func(item tool) bool { return item.Name == tagsTool }) != (method == "tools.list") {
			t.Fatal(method)
		}
	}
	def := tagsDefinition()
	if def.Name != tagsTool || len(def.InputSchema["properties"].(map[string]any)) != 4 {
		t.Fatalf("definition: %+v", def)
	}

	badInputs := []string{
		`null`, `{}{}`, `[]`, `"x"`, `{"tag":1}`, `{"tag":true}`, `{"tag":null}`, `{"pinned_only":"true"}`,
		`{"pinned_only":null}`, `{"pages":0}`, `{"pages":6}`, `{"pages":1.5}`, `{"pages":"2"}`, `{"pages":null}`,
		`{"limit":0}`, `{"limit":51}`, `{"limit":-1}`, `{"tag":""}`, `{"tag":"#"}`, `{"tag":"##work"}`,
		`{"tag":"/"}`, `{"tag":"work//x"}`, `{"tag":"work "}`, `{"tag":"work\tx"}`, `{"tag":"work\u202e"}`,
		`{"tag":"work\n"}`, `{"tag":"�"}`, `{"tag":"` + strings.Repeat("字", maxTagRunes+1) + `"}`,
		`{"Tag":"x"}`, `{"tag":"a","tag":"b"}`, `{"tag":"a","TAG":"b"}`, `{"tag":"a","unknown":1}`,
		`{"tag":"a"}extra`, "{\"tag\":\"\xff\"}", `{"pages":1e2}`, `{"tag":["x"]}`,
		`{"tag":"a",}`, `{"tag":"a"`, `{"tag":"a"} {}`, `{"pages":true}`, `{"tag":"a//"}`,
		`{"tag":"-a"}`, `{"tag":"_"}`, `{"tag":"a/b//c"}`, `{"tag":"a\tb"}`,
	}
	for _, input := range badInputs {
		for _, lang := range []string{"en", "ja", "zh-Hans"} {
			a.client.locale = lang
			text, err := a.callTool(t.Context(), tagsTool, []byte(input))
			if text != "" || err == nil || err.Error() != textsFor(lang).tagInput {
				t.Errorf("%s (%s): text=%q err=%v", input, lang, text, err)
			}
		}
	}
	if got := a.status()["state"]; got != "ok" {
		t.Fatalf("invalid inputs poisoned status: %v", got)
	}

	q, err := parseTagsQuery(nil)
	if err != nil || q.Tag != "" || q.Pinned || q.Pages != defaultTagPages || q.Limit != defaultTagLimit || q.hasTag() {
		t.Fatalf("defaults: %+v %v", q, err)
	}
	q, err = parseTagsQuery([]byte(`{"tag":"#工作/","pinned_only":true,"pages":5,"limit":50}`))
	if err != nil || q.Tag != "工作" || !q.subtree || !q.Pinned || q.Pages != 5 || q.Limit != 50 || !q.hasTag() {
		t.Fatalf("full query: %+v %v", q, err)
	}
}

func TestTagsToolPaginationErrorsRedactionAndCancellation(t *testing.T) {
	pageJSON := func(items []memo, next string) string {
		raw, _ := json.Marshal(memoPage{Memos: items, NextPageToken: next})
		return string(raw)
	}
	good := memo{Name: "memos/g1", Creator: "users/reader", State: "NORMAL", Content: "#tag", Snippet: "good"}

	t.Run("upstream status and body errors stay redacted", func(t *testing.T) {
		secretBody := `{"error":"SECRET-TOKEN https://memos.example.com/a /home/example/private"}`
		for _, tc := range []struct {
			name   string
			status int
			body   string
			want   string
			state  string
		}{
			{"unauthorized", 401, secretBody, errToken.Error(), "not_signed_in"},
			{"forbidden", 403, secretBody, errToken.Error(), "not_signed_in"},
			{"rate limited", 429, secretBody, errRateLimited.Error(), "rate_limited"},
			{"server error", 500, secretBody, "Memos returned HTTP 500", "error"},
			{"bad request", 400, secretBody, "Memos rejected the operation; check the content and permissions", "error"},
			{"invalid json", 200, `{"memos": SECRET-TOKEN https://memos.example.com/a /home/example/private}`, "Memos returned invalid JSON", "error"},
			{"redirect", 302, secretBody, "Memos returned an unexpected redirect (HTTP 302)", "error"},
			{"oversized", 200, `{"memos":[],"pad":"` + strings.Repeat("a", maxResponseBytes) + `"}`, "Memos returned an oversized response", "error"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				a := tagsFixture(t, func(string, url.Values) (int, string) { return tc.status, tc.body })
				text, err := a.callTool(t.Context(), tagsTool, []byte(`{}`))
				if text != "" || err == nil || err.Error() != tc.want {
					t.Fatalf("text=%q err=%v want %q", text, err, tc.want)
				}
				for _, secret := range []string{"SECRET-TOKEN", "memos.example.com", "/home/example", testToken} {
					if strings.Contains(err.Error(), secret) {
						t.Fatalf("error leaked %q: %v", secret, err)
					}
				}
				if got := a.status()["state"]; got != tc.state {
					t.Fatalf("status state = %v, want %s", got, tc.state)
				}
			})
		}
	})

	t.Run("malformed pages and records are data errors", func(t *testing.T) {
		rawNote := func(fields string) string {
			return `{"memos":[` + fields + `],"nextPageToken":""}`
		}
		many := make([]memo, 0, maxTagPageNotes+1)
		for i := range maxTagPageNotes + 1 {
			many = append(many, memo{Name: fmt.Sprintf("memos/m%d", i), Creator: "users/reader", State: "NORMAL", Content: "#tag", Snippet: "s"})
		}
		for _, tc := range []struct {
			name   string
			status int
			body   string
			input  string
		}{
			{"invalid next token", 200, pageJSON([]memo{good}, "bad\ntoken"), `{}`},
			{"empty page with next token", 200, pageJSON(nil, "t1"), `{}`},
			{"missing memos with next token", 200, `{"nextPageToken":"t1"}`, `{}`},
			{"empty list with next token", 200, `{"memos":[],"nextPageToken":"t1"}`, `{}`},
			{"null memos", 200, `{"memos":null}`, `{}`},
			{"wrong memos type", 200, `{"memos":{}}`, `{}`},
			{"empty body", 200, "", `{}`},
			{"no content", 204, "", `{}`},
			{"too many notes", 200, pageJSON(many, ""), `{}`},
			{"missing state", 200, pageJSON([]memo{{Name: "memos/s1", Creator: "users/reader", Content: "#tag", Snippet: "s"}}, ""), `{}`},
			{"null content", 200, rawNote(`{"name":"memos/c1","creator":"users/reader","state":"NORMAL","content":null,"snippet":"x"}`), `{}`},
			{"number content", 200, rawNote(`{"name":"memos/c1","creator":"users/reader","state":"NORMAL","content":123,"snippet":"x"}`), `{}`},
			{"object content", 200, rawNote(`{"name":"memos/c1","creator":"users/reader","state":"NORMAL","content":{},"snippet":"x"}`), `{}`},
			{"array content", 200, rawNote(`{"name":"memos/c1","creator":"users/reader","state":"NORMAL","content":[],"snippet":"x"}`), `{}`},
			{"foreign creator", 200, pageJSON([]memo{{Name: "memos/f1", Creator: "users/other", State: "NORMAL", Content: "#x", Snippet: "x"}}, ""), `{}`},
			{"archived state", 200, pageJSON([]memo{{Name: "memos/a1", Creator: "users/reader", State: "ARCHIVED", Content: "#x", Snippet: "x"}}, ""), `{}`},
			{"duplicate memo id", 200, pageJSON([]memo{good, good}, ""), `{}`},
			{"invalid memo id", 200, pageJSON([]memo{{Name: "memos/../bad", Creator: "users/reader", State: "NORMAL", Content: "#x", Snippet: "x"}}, ""), `{}`},
			{"pinned mismatch", 200, pageJSON([]memo{good}, ""), `{"pinned_only":true}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				calls := 0
				a := tagsFixture(t, func(_ string, _ url.Values) (int, string) {
					calls++
					return tc.status, tc.body
				})
				text, err := a.callTool(t.Context(), tagsTool, []byte(tc.input))
				if text != "" || err == nil || err.Error() != textsFor("en").tagData {
					t.Fatalf("text=%q err=%v", text, err)
				}
				if calls != 1 {
					t.Fatalf("malformed response fetched %d pages", calls)
				}
				if got := a.status()["state"]; got != "error" {
					t.Fatalf("data error status = %v", got)
				}
			})
		}

		t.Run("repeated token", func(t *testing.T) {
			calls := 0
			a := tagsFixture(t, func(_ string, _ url.Values) (int, string) {
				calls++
				return 200, pageJSON([]memo{{Name: fmt.Sprintf("memos/r%d", calls), Creator: "users/reader", State: "NORMAL", Content: "#tag", Snippet: "r"}}, "same")
			})
			text, err := a.callTool(t.Context(), tagsTool, []byte(`{}`))
			if text != "" || err == nil || err.Error() != textsFor("en").tagData || calls != 2 {
				t.Fatalf("text=%q err=%v calls=%d", text, err, calls)
			}
		})

		t.Run("empty array is a valid empty page", func(t *testing.T) {
			a := tagsFixture(t, func(_ string, _ url.Values) (int, string) {
				return 200, `{"memos":[],"nextPageToken":""}`
			})
			text, err := a.callTool(t.Context(), tagsTool, []byte(`{}`))
			if err != nil {
				t.Fatal(err)
			}
			var board tagLeaderboardAnswer
			if err := json.Unmarshal([]byte(text), &board); err != nil || board.Notes != 0 || board.TotalTags != 0 || board.Message != textsFor("en").tagEmpty {
				t.Fatalf("empty array: %s %v", text, err)
			}
		})
	})

	t.Run("localized limit and data errors", func(t *testing.T) {
		for _, lang := range []string{"en", "ja", "zh-Hans"} {
			data := tagsFixture(t, func(string, url.Values) (int, string) { return 200, `{"memos":null}` })
			data.client.locale = lang
			if text, err := data.callTool(t.Context(), tagsTool, []byte(`{}`)); text != "" || err == nil || err.Error() != textsFor(lang).tagData {
				t.Fatalf("%s data error: %q %v", lang, text, err)
			}
			limit := tagsFixture(t, func(string, url.Values) (int, string) {
				return 200, pageJSON([]memo{{Name: "memos/huge", Creator: "users/reader", State: "NORMAL", Content: strings.Repeat("x", maxTagNoteBytes+1), Snippet: "h"}}, "")
			})
			limit.client.locale = lang
			if text, err := limit.callTool(t.Context(), tagsTool, []byte(`{}`)); text != "" || err == nil || err.Error() != textsFor(lang).tagLimit {
				t.Fatalf("%s limit error: %q %v", lang, text, err)
			}
			if got := limit.status()["state"]; got != "ok" {
				t.Fatalf("%s limit error poisoned status: %v", lang, got)
			}
		}
	})

	t.Run("account change mid-scan returns changed error", func(t *testing.T) {
		for _, lang := range []string{"en", "ja", "zh-Hans"} {
			var a *app
			calls := 0
			a = tagsFixture(t, func(string, url.Values) (int, string) {
				calls++
				a.mu.Lock()
				a.gen++
				a.mu.Unlock()
				return 200, pageJSON([]memo{good}, "next-page")
			})
			a.client.locale = lang
			text, err := a.callTool(t.Context(), tagsTool, []byte(`{}`))
			if text != "" || err == nil || err.Error() != textsFor(lang).tagChanged || calls != 1 {
				t.Fatalf("%s changed: text=%q err=%v calls=%d", lang, text, err, calls)
			}
			if got := a.status()["state"]; got != "ok" {
				t.Fatalf("%s changed error poisoned status: %v", lang, got)
			}
		}
	})

	t.Run("cancellation stops before and between pages", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		a := tagsFixture(t, func(string, url.Values) (int, string) {
			t.Fatal("canceled request reached Memos")
			return 500, ""
		})
		if text, err := a.callTool(ctx, tagsTool, []byte(`{}`)); text != "" || !errors.Is(err, context.Canceled) {
			t.Fatalf("pre-cancel: %q %v", text, err)
		}

		ctx, cancel = context.WithCancel(t.Context())
		calls := 0
		mid := tagsFixture(t, func(string, url.Values) (int, string) {
			calls++
			cancel()
			return 200, pageJSON([]memo{good}, "next-page")
		})
		if text, err := mid.callTool(ctx, tagsTool, []byte(`{"pages":2}`)); text != "" || !errors.Is(err, context.Canceled) || calls != 1 {
			t.Fatalf("mid-cancel: %q %v calls=%d", text, err, calls)
		}
		if got := mid.status()["state"]; got != "ok" {
			t.Fatalf("cancel poisoned status: %v", got)
		}

		// Cancellation during a single-page fetch with an empty page still reports cancellation.
		ctx, cancel = context.WithCancel(t.Context())
		during := tagsFixture(t, func(string, url.Values) (int, string) {
			cancel()
			return 200, `{"memos":[],"nextPageToken":""}`
		})
		if text, err := during.callTool(ctx, tagsTool, []byte(`{"pages":1}`)); text != "" || !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel during fetch: %q %v", text, err)
		}
	})
}

func TestTagsToolTimestampsAndDefaultLimit(t *testing.T) {
	var tags strings.Builder
	for i := range 25 {
		fmt.Fprintf(&tags, "#tag%02d ", i)
	}
	notes := []memo{
		{Name: "memos/many", Creator: "users/reader", State: "NORMAL", Content: tags.String(), Snippet: "many", CreateTime: "2026-11-09T10:00:00+08:00"},
		{Name: "memos/time", Creator: "users/reader", State: "NORMAL", Content: "#time", Snippet: "time", CreateTime: "2026-11-09 10:00:00", UpdateTime: "bad"},
	}
	rawPage, _ := json.Marshal(memoPage{Memos: notes})
	a := tagsFixture(t, func(path string, _ url.Values) (int, string) {
		if path != "/api/memos" {
			t.Fatalf("unexpected path %s", path)
		}
		return 200, string(rawPage)
	})
	text, err := a.callTool(t.Context(), tagsTool, []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var board tagLeaderboardAnswer
	if err := json.Unmarshal([]byte(text), &board); err != nil {
		t.Fatal(err)
	}
	if board.TotalTags != 26 || board.Returned != defaultTagLimit || len(board.Tags) != defaultTagLimit || board.Tags[0].Tag != "tag00" || board.Tags[19].Tag != "tag19" {
		t.Fatalf("default limit: %+v", board)
	}
	text, err = a.callTool(t.Context(), tagsTool, []byte(`{"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	board = tagLeaderboardAnswer{}
	if err := json.Unmarshal([]byte(text), &board); err != nil || board.Returned != 26 || len(board.Tags) != 26 {
		t.Fatalf("limit 50: %s %v", text, err)
	}
	foundTime := false
	for _, row := range board.Tags {
		if row.Tag == "time" {
			foundTime = true
			if row.LatestTime != "" {
				t.Fatalf("invalid timestamp leaked as %q", row.LatestTime)
			}
		} else if row.LatestTime != "2026-11-09T02:00:00Z" {
			t.Fatalf("valid timestamp not UTC: %+v", row)
		}
	}
	if !foundTime {
		t.Fatal("time tag missing")
	}
	text, err = a.callTool(t.Context(), tagsTool, []byte(`{"tag":"time"}`))
	if err != nil {
		t.Fatal(err)
	}
	var matched tagMatchesAnswer
	if err := json.Unmarshal([]byte(text), &matched); err != nil || matched.Matches != 1 || matched.NotesList[0].CreateTime != "" || matched.NotesList[0].UpdateTime != "" {
		t.Fatalf("invalid timestamps in note: %s %v", text, err)
	}
}

func TestTagsToolAllowsProtoJSONOmittedOptionalFields(t *testing.T) {
	call := func(t *testing.T, body string, input string) (string, error) {
		t.Helper()
		a := tagsFixture(t, func(path string, _ url.Values) (int, string) {
			if path != "/api/memos" {
				t.Fatalf("unexpected path %s", path)
			}
			return 200, body
		})
		return a.callTool(t.Context(), tagsTool, []byte(input))
	}

	// protojson omits an empty repeated memos field: {} is a valid empty page.
	for _, tc := range []struct {
		name  string
		input string
		check func(t *testing.T, text string)
	}{
		{"leaderboard", `{}`, func(t *testing.T, text string) {
			var board tagLeaderboardAnswer
			if err := json.Unmarshal([]byte(text), &board); err != nil {
				t.Fatal(err)
			}
			if board.Mode != "tags" || board.Pages != 1 || board.Notes != 0 || board.More || board.TotalTags != 0 ||
				board.Returned != 0 || board.Tags == nil || len(board.Tags) != 0 || board.Message != textsFor("en").tagEmpty {
				t.Fatalf("empty leaderboard: %s", text)
			}
		}},
		{"tag query", `{"tag":"工作"}`, func(t *testing.T, text string) {
			var matched tagMatchesAnswer
			if err := json.Unmarshal([]byte(text), &matched); err != nil {
				t.Fatal(err)
			}
			if matched.Mode != "notes" || matched.Matches != 0 || matched.Returned != 0 || matched.NotesList == nil ||
				len(matched.NotesList) != 0 || matched.Message != textsFor("en").tagNoMatch {
				t.Fatalf("empty tag query: %s", text)
			}
		}},
		{"pinned only", `{"pinned_only":true}`, func(t *testing.T, text string) {
			var board tagLeaderboardAnswer
			if err := json.Unmarshal([]byte(text), &board); err != nil || board.Notes != 0 || board.TotalTags != 0 || board.More {
				t.Fatalf("empty pinned page: %s %v", text, err)
			}
		}},
	} {
		t.Run("empty object "+tc.name, func(t *testing.T) {
			text, err := call(t, `{}`, tc.input)
			if err != nil {
				t.Fatalf("{} should be a valid empty page: %v", err)
			}
			tc.check(t, text)
		})
	}

	// A missing memos field still fails when a next page token is present.
	for _, body := range []string{`{"nextPageToken":"tok"}`, `{"memos":[],"nextPageToken":"tok"}`, `{"memos":null,"nextPageToken":"tok"}`} {
		if text, err := call(t, body, `{}`); text != "" || err == nil || err.Error() != textsFor("en").tagData {
			t.Fatalf("body %s: text=%q err=%v", body, text, err)
		}
	}

	// protojson omits an empty string content field for attachment-only notes.
	attachment := `{"memos":[{"name":"memos/att","creator":"users/reader","state":"NORMAL","pinned":true,"tags":["附件","工作/复盘"],"snippet":"photo","createTime":"2026-11-09T10:00:00+08:00"}],"nextPageToken":""}`
	text, err := call(t, attachment, `{}`)
	if err != nil {
		t.Fatalf("attachment-only note rejected: %v", err)
	}
	var board tagLeaderboardAnswer
	if err := json.Unmarshal([]byte(text), &board); err != nil {
		t.Fatal(err)
	}
	wantRows := []tagSummary{
		{Tag: "工作/复盘", Notes: 1, Pinned: 1, LatestTime: "2026-11-09T02:00:00Z"},
		{Tag: "附件", Notes: 1, Pinned: 1, LatestTime: "2026-11-09T02:00:00Z"},
	}
	if board.Notes != 1 || board.TotalTags != 2 || board.More || !slices.Equal(board.Tags, wantRows) {
		t.Fatalf("attachment-only leaderboard: %s", text)
	}
	text, err = call(t, attachment, `{"tag":"工作/"}`)
	if err != nil {
		t.Fatal(err)
	}
	var matched tagMatchesAnswer
	if err := json.Unmarshal([]byte(text), &matched); err != nil || matched.Matches != 1 || matched.NotesList[0].MemoID != "att" ||
		!matched.NotesList[0].Pinned || matched.NotesList[0].Summary != "photo" || matched.NotesList[0].CreateTime != "2026-11-09T02:00:00Z" {
		t.Fatalf("attachment-only tag match: %s %v", text, err)
	}
	text, err = call(t, attachment, `{"pinned_only":true}`)
	if err != nil {
		t.Fatalf("attachment-only pinned scan: %v", err)
	}
	board = tagLeaderboardAnswer{}
	if err := json.Unmarshal([]byte(text), &board); err != nil || board.Notes != 1 || board.TotalTags != 2 {
		t.Fatalf("attachment-only pinned board: %s %v", text, err)
	}

	// Missing content and tags together is a valid note with no tags.
	bare := `{"memos":[{"name":"memos/bare","creator":"users/reader","state":"NORMAL"}],"nextPageToken":""}`
	text, err = call(t, bare, `{}`)
	if err != nil {
		t.Fatalf("bare note rejected: %v", err)
	}
	board = tagLeaderboardAnswer{}
	if err := json.Unmarshal([]byte(text), &board); err != nil || board.Notes != 1 || board.TotalTags != 0 || board.Tags == nil || board.Message != textsFor("en").tagEmpty {
		t.Fatalf("bare note board: %s %v", text, err)
	}
	text, err = call(t, bare, `{"tag":"工作"}`)
	if err != nil {
		t.Fatal(err)
	}
	matched = tagMatchesAnswer{}
	if err := json.Unmarshal([]byte(text), &matched); err != nil || matched.Notes != 1 || matched.Matches != 0 || matched.NotesList == nil {
		t.Fatalf("bare note tag query: %s %v", text, err)
	}

	// Explicit empty content is also accepted.
	emptyContent := `{"memos":[{"name":"memos/empty","creator":"users/reader","state":"NORMAL","content":"","tags":["空"]}],"nextPageToken":""}`
	text, err = call(t, emptyContent, `{}`)
	if err != nil {
		t.Fatalf("empty content rejected: %v", err)
	}
	board = tagLeaderboardAnswer{}
	if err := json.Unmarshal([]byte(text), &board); err != nil || board.Notes != 1 || board.TotalTags != 1 || board.Tags[0].Tag != "空" {
		t.Fatalf("empty content board: %s %v", text, err)
	}
}
