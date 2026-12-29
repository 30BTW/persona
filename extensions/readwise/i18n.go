package main

import "strings"

type texts struct {
	new, later, shortlist, archive, feed, search, results, progress, read, open, back             string
	move, note, save, review, confirm, noDocuments, missingToken, notes, highlights, noText, more string
	listTruncated, listTruncatedEmpty                                                             string
	progressFilter, allProgress, inProgress, unreadProgress, activeProgressFilter                 string
	clearProgressFilter, noProgressMatches, progressNoMatchesMore, progressNoMatchesCap           string
	progressLoadedCap, showMarkdown, hideMarkdown, markdownTitle, markdownTruncated               string
	mdAuthor, mdSource, mdProgress, mdNotePrefix                                                  string
}

var locales = map[string]*texts{
	"en": {
		new: "New", later: "Later", shortlist: "Shortlist", archive: "Archive", feed: "Feed", search: "Search reading",
		results: "%d documents", progress: "Progress %.0f%%", read: "Read", open: "Open original", back: "Back",
		move: "Move to Shortlist", note: "Note", save: "Save a link", review: "Review and save", confirm: "Confirm save",
		noDocuments: "Nothing in this queue.", missingToken: "Add your Readwise access token in Settings › Extensions first.", notes: "Notes", highlights: "Highlights", noText: "Reader has no article text for this document yet.", more: "Load more",
		listTruncated:      "Only the first %d documents are shown. Narrow the search or queue to see the rest.",
		listTruncatedEmpty: "More documents exist, but none of the loaded pages can be shown. Narrow the search or queue.",
		progressFilter:     "Reading progress", allProgress: "All", inProgress: "In progress", unreadProgress: "Unread",
		activeProgressFilter:  "%s · %d of %d documents on this page",
		clearProgressFilter:   "Clear progress filter",
		noProgressMatches:     "No loaded documents match this filter.",
		progressNoMatchesMore: "No loaded documents match this filter. More pages remain on the server; load more to check them.",
		progressNoMatchesCap:  "No loaded documents match this filter. Only the first %d loaded documents were checked; narrow the queue or change the filter to see the rest.",
		progressLoadedCap:     "Only the first %d loaded documents were checked; more documents exist. Narrow the queue or filters to see the rest.",
		showMarkdown:          "Show Markdown export",
		hideMarkdown:          "Hide Markdown export",
		markdownTitle:         "Markdown notes and highlights",
		markdownTruncated:     "Showing %d of %d lines.",
		mdAuthor:              "Author: ",
		mdSource:              "Source: ",
		mdProgress:            "Progress: ",
		mdNotePrefix:          "Note: ",
	},
	"ja": {
		new: "新規", later: "あとで", shortlist: "ショートリスト", archive: "アーカイブ", feed: "フィード", search: "読書を検索",
		results: "%d件", progress: "進捗%.0f%%", read: "読む", open: "元のページを開く", back: "戻る",
		move: "ショートリストへ移動", note: "メモ", save: "リンクを保存", review: "確認して保存", confirm: "保存を確認",
		noDocuments: "このキューには何もありません。", missingToken: "設定 › 拡張機能でReadwiseアクセストークンを追加してください。", notes: "メモ", highlights: "ハイライト", noText: "このドキュメントにはまだ本文がありません。", more: "さらに読み込む",
		listTruncated:      "先頭の%d件のみ表示しています。検索やキューの絞り込みで残りを表示できます。",
		listTruncatedEmpty: "追加のドキュメントがありますが、読み込んだページに表示できる項目がありません。検索やキューの絞り込みでご確認ください。",
		progressFilter:     "読書の進捗", allProgress: "すべて", inProgress: "読書中", unreadProgress: "未読",
		activeProgressFilter:  "%s・このページ%d/%d件",
		clearProgressFilter:   "進捗フィルターを解除",
		noProgressMatches:     "読み込んだドキュメントにこのフィルターに一致するものはありません。",
		progressNoMatchesMore: "読み込んだドキュメントにこのフィルターに一致するものはありません。サーバーに未読み込みのページが残っています。さらに読み込んで確認してください。",
		progressNoMatchesCap:  "読み込んだドキュメントにこのフィルターに一致するものはありません。読み込み済みの先頭%d件のみ確認しました。キューやフィルターを絞り込んでください。",
		progressLoadedCap:     "読み込み済みの先頭%d件のみ確認しました。さらにドキュメントがあります。キューやフィルターを絞り込んでください。",
		showMarkdown:          "Markdownエクスポートを表示",
		hideMarkdown:          "Markdownエクスポートを隠す",
		markdownTitle:         "Markdownのメモとハイライト",
		markdownTruncated:     "%d/%d行を表示しています。",
		mdAuthor:              "著者：",
		mdSource:              "出典：",
		mdProgress:            "進捗：",
		mdNotePrefix:          "メモ：",
	},
	"zh-Hans": {
		new: "待读", later: "稍后读", shortlist: "短名单", archive: "归档", feed: "订阅", search: "搜索阅读",
		results: "%d 篇", progress: "进度 %.0f%%", read: "阅读", open: "打开原文", back: "返回",
		move: "移入短名单", note: "笔记", save: "收藏链接", review: "复核并收藏", confirm: "确认收藏",
		noDocuments: "这个队列还没有内容。", missingToken: "先在「设置 › 扩展」中填写 Readwise 访问令牌。", notes: "笔记", highlights: "划线", noText: "这篇文章还没有可显示的正文。", more: "加载更多",
		listTruncated:      "仅显示前 %d 篇文档；可搜索或缩小队列范围查看其余内容。",
		listTruncatedEmpty: "还有更多文档，但已加载页面中没有可显示的条目；请搜索或缩小队列范围。",
		progressFilter:     "阅读进度", allProgress: "全部", inProgress: "在读", unreadProgress: "未读",
		activeProgressFilter:  "%s · 当前页 %d/%d 篇",
		clearProgressFilter:   "清除进度筛选",
		noProgressMatches:     "已加载的文档中没有符合此筛选的内容。",
		progressNoMatchesMore: "已加载的文档中没有符合此筛选的内容；服务端还有未加载的页面，可加载更多查看。",
		progressNoMatchesCap:  "已加载的文档中没有符合此筛选的内容；仅检查了前 %d 篇已加载文档，可缩小队列范围或更换筛选查看其余内容。",
		progressLoadedCap:     "仅检查了前 %d 篇已加载文档；还有更多文档，可缩小队列范围或筛选条件。",
		showMarkdown:          "显示 Markdown 导出",
		hideMarkdown:          "收起 Markdown 导出",
		markdownTitle:         "Markdown 笔记与划线",
		markdownTruncated:     "仅显示前 %d/%d 行。",
		mdAuthor:              "作者：",
		mdSource:              "来源：",
		mdProgress:            "进度：",
		mdNotePrefix:          "备注：",
	},
}

// textsFor resolves the UI language by its language subtag, following
// docs/protocol/i18n.md: any Chinese variant resolves to zh-Hans, Japanese to
// ja, and unsupported languages fall back to English.
func textsFor(locale string) *texts {
	if t := locales[locale]; t != nil {
		return t
	}
	lower := strings.ToLower(strings.ReplaceAll(locale, "_", "-"))
	tag := lower
	if i := strings.IndexByte(tag, '-'); i > 0 {
		tag = tag[:i]
	}
	switch tag {
	case "zh":
		return locales["zh-Hans"]
	case "ja":
		return locales["ja"]
	case "en":
		return locales["en"]
	}
	return locales["en"]
}
