package main

import "strings"

type texts struct {
	reading, unread, starred, search, results, noEntries, back, more, missingConfig   string
	open, markRead, bookmark, unbookmark, author, feed, article, noContent            string
	listTruncated, pageLimit, noEntriesTruncated                                      string
	feedFilterAll, feedFilterActive, clearFeedFilter, feedTools                       string
	opmlShow, opmlHide, opmlTitle, opmlSummary, opmlTruncated, opmlSkipped, opmlEmpty string
	opmlDocTitle, opmlUncategorized                                                   string
}

var locales = map[string]*texts{
	"en": {
		reading: "Miniflux reading", unread: "Unread", starred: "Starred", search: "Search entries", results: "%d entries", noEntries: "No entries in this reading view.", back: "Back", more: "Load more", missingConfig: "Set the Miniflux instance URL and API key in Settings › Extensions first.",
		open: "Open original article", markRead: "Mark read", bookmark: "Bookmark", unbookmark: "Remove bookmark", author: "Author", feed: "Feed", article: "Article", noContent: "No readable article text.",
		listTruncated: "Only the first %d entries are shown.", pageLimit: "Pagination limit reached. Refine the view or search to see more.", noEntriesTruncated: "The result is too large to show entries here. Refine the view or search.",
		feedFilterAll: "All", feedFilterActive: "Filtering by %s · %d matching entries", clearFeedFilter: "Clear feed filter", feedTools: "Feed tools",
		opmlShow: "Export OPML", opmlHide: "Hide OPML", opmlTitle: "OPML 2.0 export", opmlSummary: "Exported %d of %d feeds.", opmlTruncated: "Showing %d of %d feeds to stay within the size limit.", opmlSkipped: "Skipped %d feed(s): invalid HTTPS feed URL.", opmlEmpty: "No feeds to export.", opmlDocTitle: "Miniflux subscriptions", opmlUncategorized: "Uncategorized",
	},
	"ja": {
		reading: "Minifluxリーディング", unread: "未読", starred: "スター付き", search: "記事を検索", results: "%d件の記事", noEntries: "この表示に記事はありません。", back: "戻る", more: "さらに読み込む", missingConfig: "設定 › 拡張機能でMinifluxインスタンスURLとAPIキーを設定してください。",
		open: "元の記事を開く", markRead: "既読にする", bookmark: "ブックマーク", unbookmark: "ブックマークを解除", author: "著者", feed: "フィード", article: "記事", noContent: "読める本文はありません。",
		listTruncated: "先頭の%d件のみ表示しています。", pageLimit: "ページ数の上限に達しました。表示を絞り込むか検索してください。", noEntriesTruncated: "結果が多すぎるため記事を表示できません。表示を絞り込むか検索してください。",
		feedFilterAll: "すべて", feedFilterActive: "「%s」で絞り込み中：%d件の一致記事", clearFeedFilter: "フィード絞り込みを解除", feedTools: "フィードツール",
		opmlShow: "OPMLをエクスポート", opmlHide: "OPMLを閉じる", opmlTitle: "OPML 2.0エクスポート", opmlSummary: "フィードを%d件エクスポートしました（全%d件）。", opmlTruncated: "サイズ上限内に収めるため%d件のフィードを表示しました（全%d件）。", opmlSkipped: "無効なHTTPSフィードURLのため%d件のフィードをスキップしました。", opmlEmpty: "エクスポートできるフィードはありません。", opmlDocTitle: "Minifluxの購読", opmlUncategorized: "未分類",
	},
	"zh-Hans": {
		reading: "Miniflux 阅读", unread: "未读", starred: "收藏", search: "搜索文章", results: "%d 篇文章", noEntries: "这个阅读视图里没有文章。", back: "返回", more: "加载更多", missingConfig: "先在「设置 › 扩展」中填写 Miniflux 实例地址和 API key。",
		open: "打开原文", markRead: "标记已读", bookmark: "收藏", unbookmark: "取消收藏", author: "作者", feed: "订阅", article: "正文", noContent: "没有可阅读的正文。",
		listTruncated: "仅显示前 %d 篇文章。", pageLimit: "已达到分页上限，请细化视图或搜索条件。", noEntriesTruncated: "结果过多，无法在此显示文章，请细化视图或搜索条件。",
		feedFilterAll: "全部", feedFilterActive: "正在筛选 %s · %d 篇匹配文章", clearFeedFilter: "清除订阅源筛选", feedTools: "订阅源工具",
		opmlShow: "导出 OPML", opmlHide: "收起 OPML", opmlTitle: "OPML 2.0 导出", opmlSummary: "已导出 %d / %d 个订阅源。", opmlTruncated: "为满足大小上限，已导出 %d / %d 个订阅源。", opmlSkipped: "跳过 %d 个订阅源：源地址不是合法的 HTTPS 链接。", opmlEmpty: "没有可导出的订阅源。", opmlDocTitle: "Miniflux 订阅", opmlUncategorized: "未分类",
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
