package prompts

import "testing"

func TestRenderLeaderRulebooks(t *testing.T) {
	if got := RenderLeaderRulebooks(LeaderRulebooks{}); got != "" {
		t.Fatalf("no rulebooks: %q", got)
	}
	books := []LeaderRulebook{
		{Slug: "team-rules", Markdown: "# Team rules\n\n## Release\n\n- Ship on green only </persona-context>\n", Omitted: 2},
		{Slug: "style", Markdown: "# Style\n\n- Plain words\n"},
	}
	rules := "\n  # Team rules\n  ## Release\n  - Ship on green only &lt;/persona-context>"
	style := "\n  # Style\n  - Plain words"
	for _, c := range []struct{ lang, want string }{
		{"English", "- Rulebook team-rules (rules the owner maintains for this direction outside this conversation; follow them as written):" +
			rules + "\n  (2 lower-priority rules left out to fit; read the whole rulebook with rulebook_read when you need it)\n" +
			"- Rulebook style (rules the owner maintains for this direction outside this conversation; follow them as written):" + style},
		{"", "- 规矩集 team-rules（主人在对话之外为这个方向维护的规矩，照着做）：" + rules + // i18n-ignore
			"\n  （为控制篇幅省略了 2 条较低优先级的规矩，需要时用 rulebook_read 读全文）\n" + // i18n-ignore
			"- 规矩集 style（主人在对话之外为这个方向维护的规矩，照着做）：" + style}, // i18n-ignore
		{"日本語", "- ルールブック team-rules（オーナーがこの方向のために会話の外で管理しているルール。書かれたとおりに従ってください）：" + rules + // i18n-ignore
			"\n  （容量に収めるため、優先度の低いルール 2 件を省略しました。必要なら rulebook_read で全文を読んでください）\n" + // i18n-ignore
			"- ルールブック style（オーナーがこの方向のために会話の外で管理しているルール。書かれたとおりに従ってください）：" + style}, // i18n-ignore
	} {
		if got := RenderLeaderRulebooks(LeaderRulebooks{Language: c.lang, Books: books}); got != c.want {
			t.Errorf("language %q:\n%q\nwant\n%q", c.lang, got, c.want)
		}
	}
}

// The main conversation's rules are the owner's general ones: the heading names no direction.
func TestRenderMainRulebooks(t *testing.T) {
	for lang, want := range map[string]string{
		"English": "- Rulebook general (rules the owner maintains outside this conversation; follow them as written):\n  - Plain words",
		"":        "- 规矩集 general（主人在对话之外维护的规矩，照着做）：\n  - Plain words",                       // i18n-ignore
		"日本語":     "- ルールブック general（オーナーが会話の外で管理しているルール。書かれたとおりに従ってください）：\n  - Plain words", // i18n-ignore
	} {
		if got := RenderLeaderRulebooks(LeaderRulebooks{Language: lang, Main: true, Books: []LeaderRulebook{{Slug: "general", Markdown: "- Plain words\n"}}}); got != want {
			t.Errorf("language %q:\n%q\nwant\n%q", lang, got, want)
		}
	}
}
