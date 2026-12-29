package main

import "strings"

type texts struct {
	reading, unread, starred, articles, noArticles, more, missingConfig      string
	subscriptions, noSubscriptions, open, markRead, back, content, noContent string
	listTruncated, listTruncatedEmpty                                        string
	feedFilter, allFeeds, activeFeed, clearFeed, noFeedArticles              string
	showOPML, hideOPML, opmlTitle, opmlTruncated, opmlSkipped                string
	noOPMLSubscriptions                                                      string
}

var locales = map[string]*texts{
	"en": {
		reading: "FreshRSS reading", unread: "Unread", starred: "Starred", articles: "Articles", noArticles: "No articles in this view.", more: "Load more", missingConfig: "Set the FreshRSS API URL, username and dedicated API password in Settings › Extensions first.",
		subscriptions: "Subscriptions", noSubscriptions: "No subscriptions.", open: "Open original article", markRead: "Mark read", back: "Back", content: "Article text", noContent: "No readable article content is available.",
		listTruncated:      "Only the first %d items are shown.",
		listTruncatedEmpty: "More items exist, but none fit the current reading view. Narrow or refresh the view to see them.",
		feedFilter:         "Filter by feed", allFeeds: "All feeds", activeFeed: "Feed: %s · %d matching articles", clearFeed: "Clear feed filter", noFeedArticles: "No articles from this feed.",
		showOPML: "Show copyable OPML export", hideOPML: "Hide OPML export", opmlTitle: "OPML subscriptions",
		opmlTruncated:       "Showing %d of %d subscriptions; the OPML export stops at the 2000-character and 2000-byte limit.",
		opmlSkipped:         "Skipped %d subscriptions without a usable https feed URL.",
		noOPMLSubscriptions: "No subscriptions with a valid https feed URL to export.",
	},
	"ja": {
		reading: "FreshRSSリーディング", unread: "未読", starred: "スター付き", articles: "記事", noArticles: "この表示に記事はありません。", more: "さらに読み込む", missingConfig: "設定 › 拡張機能でFreshRSSのAPI URL、ユーザー名、専用APIパスワードを設定してください。",
		subscriptions: "購読フィード", noSubscriptions: "購読フィードはありません。", open: "元の記事を開く", markRead: "既読にする", back: "戻る", content: "記事本文", noContent: "読み取り可能な記事本文はありません。",
		listTruncated:      "先頭の%d件のみ表示しています。",
		listTruncatedEmpty: "表示上限に達しましたが、現在の表示に合う記事がありません。表示を絞り込むか更新してください。",
		feedFilter:         "フィードで絞り込む", allFeeds: "すべてのフィード", activeFeed: "フィード：%s・%d件一致", clearFeed: "フィードの絞り込みを解除", noFeedArticles: "このフィードの記事はありません。",
		showOPML: "コピー可能なOPMLエクスポートを表示", hideOPML: "OPMLエクスポートを隠す", opmlTitle: "OPML購読フィード",
		opmlTruncated:       "%d/%d件の購読フィードのみエクスポートしました。OPMLの上限は2000文字・2000バイトです。",
		opmlSkipped:         "利用可能なhttpsフィードURLがない購読フィードを%d件スキップしました。",
		noOPMLSubscriptions: "エクスポートできる有効なhttpsフィードURLの購読フィードはありません。",
	},
	"zh-Hans": {
		reading: "FreshRSS 阅读", unread: "未读", starred: "收藏", articles: "文章", noArticles: "这个视图里没有文章。", more: "加载更多", missingConfig: "先在「设置 › 扩展」中填写 FreshRSS API 地址、用户名和专用 API 密码。",
		subscriptions: "订阅源", noSubscriptions: "暂无订阅源。", open: "打开原文", markRead: "标记已读", back: "返回", content: "文章正文", noContent: "没有可读取的文章正文。",
		listTruncated:      "仅显示前 %d 项。",
		listTruncatedEmpty: "还有更多内容，但当前阅读视图没有可显示的条目。请缩小范围或刷新视图。",
		feedFilter:         "按订阅源筛选", allFeeds: "全部订阅源", activeFeed: "当前订阅源：%s · 匹配 %d 篇文章", clearFeed: "清除订阅源筛选", noFeedArticles: "这个订阅源没有文章。",
		showOPML: "显示可复制的 OPML 导出", hideOPML: "收起 OPML 导出", opmlTitle: "OPML 订阅源导出",
		opmlTruncated:       "仅导出 %d/%d 个订阅源：OPML 导出上限为 2000 字符与 2000 字节。",
		opmlSkipped:         "已跳过 %d 个没有可用 https 订阅地址的订阅源。",
		noOPMLSubscriptions: "没有可导出的合法 https 订阅源地址。",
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
