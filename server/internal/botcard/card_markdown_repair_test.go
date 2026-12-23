package botcard

import (
	"strings"
	"testing"
)

func TestRepairStrongPunctuation(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "cjk full-width colon before cjk text",
			in:   "**标签：**内容",
			want: "**标签**：内容",
		},
		{
			name: "ascii colon before text",
			in:   "**label:**text",
			want: "**label**:text",
		},
		{
			name: "parenthetical note before text",
			in:   "**note (important)**text",
			want: "**note (important**)text",
		},
		{
			name: "cjk parenthetical note before cjk text",
			in:   "**说明（重要）**内容",
			want: "**说明（重要**）内容",
		},
		{
			name: "opening flanking failure after cjk text",
			in:   "中文**「重点」**",
			want: "中文「**重点」**",
		},
		{
			name: "both opening and closing flanking failures",
			in:   "中文**「重点」**说明",
			want: "中文「**重点**」说明",
		},
		{
			name: "multiple spans on one line",
			in:   "**第一：**说明一，**第二：**说明二",
			want: "**第一**：说明一，**第二**：说明二",
		},
		{
			name: "multiple trailing punctuation runes",
			in:   "**标题：）**内容",
			want: "**标题**：）内容",
		},
		{
			name: "already valid with space after closing",
			in:   "**Note:** hello world",
			want: "**Note:** hello world",
		},
		{
			name: "already valid at end of line",
			in:   "**标签：**",
			want: "**标签：**",
		},
		{
			name: "already valid followed by punctuation",
			in:   "**标签：**。",
			want: "**标签：**。",
		},
		{
			name: "already valid plain bold next to cjk",
			in:   "前置**重点**后置",
			want: "前置**重点**后置",
		},
		{
			name: "already valid with space before opening punct",
			in:   "中文 **「重点」** 说明",
			want: "中文 **「重点」** 说明",
		},
		{
			name: "does not move excluded markdown syntax characters",
			in:   "**看 `code`**内容 和 **a|**b 和 **a&**b",
			want: "**看 `code`**内容 和 **a|**b 和 **a&**b",
		},
		{
			name: "does not split trailing html entity",
			in:   "**a &amp;**b",
			want: "**a &amp;**b",
		},
		{
			name: "does not steal closing paren from explicit link inside bold",
			in:   "**看 [文档](https://example.com)**内容",
			want: "**看 [文档](https://example.com)**内容",
		},
		{
			name: "does not produce empty bold when only punctuation",
			in:   "**：**内容",
			want: "**：**内容",
		},
		{
			name: "does not expose trailing space before closing delimiter",
			in:   "**foo :**bar",
			want: "**foo :**bar",
		},
		{
			name: "ignores triple asterisk runs",
			in:   "***标签：***内容",
			want: "***标签：***内容",
		},
		{
			name: "ignores backslash escaped delimiter",
			in:   `\**标签：**内容`,
			want: `\**标签：**内容`,
		},
		{
			name: "skips backtick fenced code block",
			in:   "```\n**标签：**内容\n```\n**标签：**内容",
			want: "```\n**标签：**内容\n```\n**标签**：内容",
		},
		{
			name: "skips tilde fenced code block",
			in:   "~~~\n**标签：**内容\n~~~\n**标签：**内容",
			want: "~~~\n**标签：**内容\n~~~\n**标签**：内容",
		},
		{
			name: "skips indented code block",
			in:   "说明\n\n    **标签：**内容\n\n**标签：**内容",
			want: "说明\n\n    **标签：**内容\n\n**标签**：内容",
		},
		{
			name: "repairs nested list item even with four spaces",
			in:   "- 外层\n    - **标签：**内容",
			want: "- 外层\n    - **标签**：内容",
		},
		{
			name: "skips inline code spans including multi-backtick",
			in:   "inline `**标签：**内容` and ``**label:**text`` and **标签：**内容",
			want: "inline `**标签：**内容` and ``**label:**text`` and **标签**：内容",
		},
		{
			name: "skips explicit links, reference links, definitions, images, autolinks, feishu tags",
			in: strings.Join([]string{
				"[**标签：**内容](https://example.com)",
				"[**标签：**内容][ref]",
				"[ref]: https://example.com \"**标签：**内容\"",
				"![**标签：**内容](https://example.com/a.png)",
				"<https://example.com/**a:**b>",
				"<font color='red'>**标签：**内容</font>",
				"<at id=ou_1>**标签：**内容</at>",
				"<text_tag color='blue'>**标签：**内容</text_tag>",
			}, "\n"),
			want: strings.Join([]string{
				"[**标签：**内容](https://example.com)",
				"[**标签：**内容][ref]",
				"[ref]: https://example.com \"**标签：**内容\"",
				"![**标签：**内容](https://example.com/a.png)",
				"<https://example.com/**a:**b>",
				"<font color='red'>**标签：**内容</font>",
				"<at id=ou_1>**标签：**内容</at>",
				"<text_tag color='blue'>**标签：**内容</text_tag>",
			}, "\n"),
		},
		{
			name: "orphan spaced asterisks do not prevent pairing later bold span",
			in:   "2 ** 3 and **标签：**内容",
			want: "2 ** 3 and **标签**：内容",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := repairStrongPunctuation(tc.in)
			if got != tc.want {
				t.Fatalf("repairStrongPunctuation(%q)\ngot  %q\nwant %q", tc.in, got, tc.want)
			}
			// Must be strictly idempotent.
			if again := repairStrongPunctuation(got); again != got {
				t.Fatalf("repairStrongPunctuation not idempotent:\nfirst  %q\nsecond %q", got, again)
			}
		})
	}
}

func TestProtectMarkdownURLs(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "plain bare url stays untouched",
			in:   "Visit https://example.com/docs/guide for details.",
			want: "Visit https://example.com/docs/guide for details.",
		},
		{
			name: "bare url with underscore wraps and keeps raw underscore in destination",
			in:   "See https://example.com/my_doc_v2.",
			want: "See [example.com/my&#95;doc&#95;v2](https://example.com/my_doc_v2).",
		},
		{
			name: "bare url with tilde wraps and keeps raw tilde in destination",
			in:   "Profile https://example.com/~alice/notes,",
			want: "Profile [example.com/&#126;alice/notes](https://example.com/~alice/notes),",
		},
		{
			name: "bare url with balanced parens encodes parens and trims outer paren and period",
			in:   "(see https://en.wikipedia.org/wiki/Go_(programming_language)).",
			want: "(see [en.wikipedia.org/wiki/Go&#95;(programming&#95;language)](https://en.wikipedia.org/wiki/Go_%28programming_language%29)).",
		},
		{
			name: "bare url with brackets outside host encodes brackets and trims outer bracket",
			in:   "[https://example.com/q?filter[0]=a_b].",
			want: "[[example.com/q?filter&#91;0&#93;=a&#95;b](https://example.com/q?filter%5B0%5D=a_b)].",
		},
		{
			name: "bare ipv6 url preserves host brackets and encodes path brackets",
			in:   "Local http://[::1]:8080/a_b?x=[1] now",
			want: "Local [&#91;::1&#93;:8080/a&#95;b?x=&#91;1&#93;](http://[::1]:8080/a_b?x=%5B1%5D) now",
		},
		{
			name: "bare url inside bold delimiters trims trailing bold markers",
			in:   "**see https://example.com/my_doc**",
			want: "**see [example.com/my&#95;doc](https://example.com/my_doc)**",
		},
		{
			name: "bare url followed by cjk punctuation",
			in:   "参考https://example.com/a_b，详情见下。",
			want: "参考[example.com/a&#95;b](https://example.com/a_b)，详情见下。",
		},
		{
			name: "explicit link encodes parens and path brackets while keeping underscore, tilde, ipv6 host",
			in:   "[spec](http://[::1]:8080/~user/my_file_(v1)?a=[2] \"Draft (1)\")",
			want: "[spec](http://[::1]:8080/~user/my_file_%28v1%29?a=%5B2%5D \"Draft (1)\")",
		},
		{
			name: "explicit link with only underscore and tilde stays unchanged",
			in:   "[doc](https://example.com/~alice/my_file)",
			want: "[doc](https://example.com/~alice/my_file)",
		},
		{
			name: "explicit link with angle-bracket target stays untouched for proseText",
			in:   "[doc](<https://example.com/a_(b)>)",
			want: "[doc](<https://example.com/a_(b)>)",
		},
		{
			name: "skips fenced code, indented code, inline code, images, ref links/defs, autolinks, feishu tags",
			in: strings.Join([]string{
				"```",
				"https://example.com/in_backtick_fence",
				"```",
				"~~~",
				"https://example.com/in_tilde_fence",
				"~~~",
				"",
				"    https://example.com/in_indented_code",
				"",
				"inline `https://example.com/in_inline_code`",
				"![img](https://example.com/pic_(1).png)",
				"[ref link][id]",
				"[id]: https://example.com/ref_def_(1)",
				"<https://example.com/angle_autolink_(1)>",
				"<font color='red'>https://example.com/in_font_tag</font>",
				"<at id=ou_1>https://example.com/in_at_tag</at>",
				"<text_tag color='blue'>https://example.com/in_text_tag</text_tag>",
			}, "\n"),
			want: strings.Join([]string{
				"```",
				"https://example.com/in_backtick_fence",
				"```",
				"~~~",
				"https://example.com/in_tilde_fence",
				"~~~",
				"",
				"    https://example.com/in_indented_code",
				"",
				"inline `https://example.com/in_inline_code`",
				"![img](https://example.com/pic_(1).png)",
				"[ref link][id]",
				"[id]: https://example.com/ref_def_(1)",
				"<https://example.com/angle_autolink_(1)>",
				"<font color='red'>https://example.com/in_font_tag</font>",
				"<at id=ou_1>https://example.com/in_at_tag</at>",
				"<text_tag color='blue'>https://example.com/in_text_tag</text_tag>",
			}, "\n"),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := protectMarkdownURLs(tc.in)
			if got != tc.want {
				t.Fatalf("protectMarkdownURLs(%q)\ngot  %q\nwant %q", tc.in, got, tc.want)
			}
			// Destination must never percent-encode RFC 3986 unreserved `_` or `~`.
			if strings.Contains(got, "%5F") || strings.Contains(got, "%5f") || strings.Contains(got, "%7E") || strings.Contains(got, "%7e") {
				t.Fatalf("RFC 3986 unreserved char was percent-encoded: %q", got)
			}
			// Must be strictly idempotent.
			if again := protectMarkdownURLs(got); again != got {
				t.Fatalf("protectMarkdownURLs not idempotent:\nfirst  %q\nsecond %q", got, again)
			}
		})
	}
}

func TestProtectMarkdownURLsLongLabelClippedBeforeEscaping(t *testing.T) {
	u := "https://example.com/org/repo/" + strings.Repeat("a_b/", 25) + "file_name.md"
	got := protectMarkdownURLs("Link: " + u)
	if !strings.HasPrefix(got, "Link: [") || !strings.HasSuffix(got, "]("+u+")") {
		t.Fatalf("unexpected wrapped long URL: %q", got)
	}
	label := strings.TrimPrefix(got, "Link: [")
	label = strings.TrimSuffix(label, "]("+u+")")
	if !strings.HasSuffix(label, "…") {
		t.Fatalf("long URL label was not clipped concisely: %q", label)
	}
	if strings.Contains(label, "_") {
		t.Fatalf("label left raw underscore unescaped: %q", label)
	}
	// Verify clipping did not truncate an HTML entity.
	if strings.Contains(label, "&#9…") || strings.Contains(label, "&#…") || strings.Contains(label, "&…") {
		t.Fatalf("label clipped inside an HTML entity: %q", label)
	}
}

func TestCardMarkdownAndRenderAnswerIntegration(t *testing.T) {
	in := strings.Join([]string{
		"**结论：**已完成修复，见 https://example.com/docs/my_guide_(v2) 和 [维基](https://en.wikipedia.org/wiki/Go_(programming_language))。",
		"另见 <https://a.example/x_(y)> 和 `**保持：**原样`。",
	}, "\n")

	got := CardMarkdown(in)
	for _, want := range []string{
		"**结论**：已完成修复",
		"[example.com/docs/my&#95;guide&#95;(v2)](https://example.com/docs/my_guide_%28v2%29)",
		"[维基](https://en.wikipedia.org/wiki/Go_%28programming_language%29)",
		"[https://a.example/x&#95;(y)](https://a.example/x_%28y%29)",
		"`**保持：**原样`",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("CardMarkdown missing %q in:\n%s", want, got)
		}
	}

	// RenderAnswer keeps bottom open_url button extraction working alongside CardMarkdown repair.
	_, cards := renderCards(t, in, 6000, 5)
	urls, _ := buttonURLs(cards[0].elements())
	if len(urls) < 2 {
		t.Fatalf("expected RenderAnswer to extract bottom link buttons, got %v", urls)
	}
	prose := allContent(cards[0].elements())
	if !strings.Contains(prose, "**结论**：已完成修复") {
		t.Fatalf("RenderAnswer prose missing repaired CJK bold: %q", prose)
	}
	if !strings.Contains(prose, "https://example.com/docs/my_guide_%28v2%29") {
		t.Fatalf("RenderAnswer prose missing protected bare URL: %q", prose)
	}
}
