package main

import "strings"

type texts struct {
	reading, unread, starred, search, results, noLinks, back, more, missingConfig string
	open, markRead, star, unstar, article, highlights, noHighlights, noContent    string
	listTruncated, listTruncatedEmpty                                             string
	tagFilter, allTags, activeTag, clearTag, noTagLinks                           string
	showMarkdown, hideMarkdown, markdownTitle, markdownTruncated, markdownMore    string
}

var locales = map[string]*texts{
	"en": {
		reading: "GoodLinks reading", unread: "Unread", starred: "Starred", search: "Search your library", results: "%d links", noLinks: "No links in this reading view.", back: "Back", more: "Load more", missingConfig: "Set the local GoodLinks API token in Settings › Extensions first.",
		open: "Open original article", markRead: "Mark read", star: "Star", unstar: "Remove star", article: "Cached article", highlights: "Highlights", noHighlights: "No highlights.", noContent: "No cached plaintext content is available for this link.",
		listTruncated:      "Only the first %d links are shown. Search or narrow the view to see the rest.",
		listTruncatedEmpty: "More links exist beyond the display limit, but none are visible on this page. Search or narrow the view to see them.",
		tagFilter:          "Filter by tag", allTags: "All tags", activeTag: "Tag: %s · %d matching links", clearTag: "Clear tag filter", noTagLinks: "No links match this tag.",
		showMarkdown: "Show Markdown highlights", hideMarkdown: "Hide Markdown highlights", markdownTitle: "Markdown highlights",
		markdownTruncated: "Showing %d of %d highlights; the Markdown export stops at the 2000-character and 2000-byte limit.",
		markdownMore:      "Exported %d highlights; more highlights remain unloaded (export limit: 2000 characters and 2000 bytes).",
	},
	"ja": {
		reading: "GoodLinksリーディング", unread: "未読", starred: "スター付き", search: "ライブラリを検索", results: "%d件のリンク", noLinks: "この表示にリンクはありません。", back: "戻る", more: "さらに読み込む", missingConfig: "設定 › 拡張機能でローカルGoodLinks APIトークンを設定してください。",
		open: "元の記事を開く", markRead: "既読にする", star: "スターを付ける", unstar: "スターを解除", article: "キャッシュされた記事", highlights: "ハイライト", noHighlights: "ハイライトはありません。", noContent: "このリンクにはキャッシュされた本文がありません。",
		listTruncated:      "最初の%d件のみ表示しています。残りは検索または表示を絞り込んでください。",
		listTruncatedEmpty: "表示上限を超えるリンクがありますが、このページには表示できません。検索または表示を絞り込んでください。",
		tagFilter:          "タグで絞り込む", allTags: "すべてのタグ", activeTag: "タグ：%s・%d件一致", clearTag: "タグの絞り込みを解除", noTagLinks: "このタグに一致するリンクはありません。",
		showMarkdown: "Markdownハイライトを表示", hideMarkdown: "Markdownハイライトを隠す", markdownTitle: "Markdownハイライト",
		markdownTruncated: "%d/%d件のハイライトのみエクスポートしました。Markdownの上限は2000文字・2000バイトです。",
		markdownMore:      "ハイライトを%d件エクスポートしましたが、未読み込みのハイライトがまだあります（エクスポート上限は2000文字・2000バイト）。",
	},
	"zh-Hans": {
		reading: "GoodLinks 阅读", unread: "未读", starred: "收藏", search: "搜索自己的阅读库", results: "%d 个链接", noLinks: "这个阅读视图里没有链接。", back: "返回", more: "加载更多", missingConfig: "先在「设置 › 扩展」中填写本机 GoodLinks API token。",
		open: "打开原文", markRead: "标记已读", star: "收藏", unstar: "取消收藏", article: "缓存正文", highlights: "划线", noHighlights: "暂无划线。", noContent: "这个链接没有可读取的缓存纯文本正文。",
		listTruncated:      "仅显示前 %d 个链接；请搜索或缩小范围查看其余内容。",
		listTruncatedEmpty: "还有超出显示上限的链接，但本页无法展示；请搜索或缩小范围。",
		tagFilter:          "按标签筛选", allTags: "全部标签", activeTag: "当前标签：%s · 匹配 %d 个链接", clearTag: "清除标签筛选", noTagLinks: "没有符合这个标签的链接。",
		showMarkdown: "显示 Markdown 划线笔记", hideMarkdown: "收起 Markdown 划线笔记", markdownTitle: "Markdown 划线笔记",
		markdownTruncated: "仅导出 %d/%d 条划线：Markdown 导出上限为 2000 字符与 2000 字节。",
		markdownMore:      "已导出 %d 条划线，仍有更多划线未加载（导出上限 2000 字符与 2000 字节）。",
	},
}

func textsFor(locale string) *texts {
	if t := locales[locale]; t != nil {
		return t
	}
	if i := strings.IndexAny(locale, "-_"); i > 0 {
		if t := locales[locale[:i]]; t != nil {
			return t
		}
	}
	return locales["en"]
}
