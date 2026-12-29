package main

import "strings"

type texts struct {
	reading, unread, favorites, search, results, noBookmarks, back, more, missingConfig string
	listTruncated, listTruncatedEmpty                                                   string
	open, save, review, url, title, labels, update, progress, marked                    string
	article, highlights, noHighlights, noContent, note, minutes                         string
	labelFilter, allLabels, activeLabel, clearLabel, noLabelBookmarks                   string
	showMarkdown, hideMarkdown, markdownTitle, markdownTruncated                        string
}

var locales = map[string]*texts{
	"en": {
		reading: "Readeck reading", unread: "Unread", favorites: "Favorites", search: "Search saved articles", results: "Saved reading", noBookmarks: "No bookmarks in this reading view.", back: "Back", more: "Load more", missingConfig: "Set the Readeck instance URL and API token in Settings › Extensions first.",
		listTruncated:      "Only the first %d bookmarks are shown. Search or narrow the view to see the rest.",
		listTruncatedEmpty: "More bookmarks exist, but none of the loaded pages can be shown. Search or narrow the view.",
		open:               "Open original article", save: "Save webpage", review: "Review", url: "Webpage URL", title: "Optional title", labels: "Labels (comma-separated)", update: "Update reading", progress: "Reading progress (0–100)", marked: "Favorite (true or false)",
		article: "Saved article", highlights: "Highlights", noHighlights: "No highlights.", noContent: "Readeck has not saved a readable Markdown article yet. Saving a URL does not guarantee extraction has finished.", note: "Personal note", minutes: "min",
		labelFilter: "Filter by label", allLabels: "All labels", activeLabel: "Label: %s · %d matching bookmarks on this page", clearLabel: "Clear label filter", noLabelBookmarks: "No bookmarks on this page match this label.",
		showMarkdown: "Show Markdown highlights", hideMarkdown: "Hide Markdown highlights", markdownTitle: "Markdown highlights",
		markdownTruncated: "Showing %d of %d highlights; the Markdown export stops at the 2000-character and 2000-byte limit.",
	},
	"ja": {
		reading: "Readeckリーディング", unread: "未読", favorites: "お気に入り", search: "保存した記事を検索", results: "保存したリーディング", noBookmarks: "この表示にブックマークはありません。", back: "戻る", more: "さらに読み込む", missingConfig: "設定 › 拡張機能でReadeckのインスタンスURLとAPIトークンを設定してください。",
		listTruncated:      "先頭の%d件のみ表示しています。検索や絞り込みで残りを表示できます。",
		listTruncatedEmpty: "追加のブックマークがありますが、読み込んだページに表示できる項目がありません。検索や絞り込みでご確認ください。",
		open:               "元の記事を開く", save: "ウェブページを保存", review: "確認", url: "ウェブページURL", title: "タイトル（任意）", labels: "ラベル（カンマ区切り）", update: "リーディングを更新", progress: "読書の進捗（0〜100）", marked: "お気に入り（trueまたはfalse）",
		article: "保存した記事", highlights: "ハイライト", noHighlights: "ハイライトはありません。", noContent: "読み取り可能なMarkdown記事はまだ保存されていません。URLの保存は抽出の完了を意味しません。", note: "個人メモ", minutes: "分",
		labelFilter: "ラベルで絞り込む", allLabels: "すべてのラベル", activeLabel: "ラベル：%s・このページで%d件一致", clearLabel: "ラベルの絞り込みを解除", noLabelBookmarks: "このページにはこのラベルに一致するブックマークはありません。",
		showMarkdown: "Markdownハイライトを表示", hideMarkdown: "Markdownハイライトを隠す", markdownTitle: "Markdownハイライト",
		markdownTruncated: "%d/%d件のハイライトのみエクスポートしました。Markdownの上限は2000文字・2000バイトです。",
	},
	"zh-Hans": {
		reading: "Readeck 阅读", unread: "未读", favorites: "收藏", search: "搜索已保存的文章", results: "已保存的阅读", noBookmarks: "这个阅读视图里没有书签。", back: "返回", more: "加载更多", missingConfig: "先在「设置 › 扩展」中填写 Readeck 实例地址和 API token。",
		listTruncated:      "仅显示前 %d 条书签；可搜索或缩小范围查看其余内容。",
		listTruncatedEmpty: "还有更多书签，但已加载页面中没有可显示的条目；请搜索或缩小范围。",
		open:               "打开原文", save: "保存网页", review: "预览", url: "网页 URL", title: "标题（可选）", labels: "标签（用逗号分隔）", update: "更新阅读状态", progress: "阅读进度（0–100）", marked: "收藏（true 或 false）",
		article: "已保存的正文", highlights: "划线", noHighlights: "暂无划线。", noContent: "Readeck 还没有保存可读取的 Markdown 正文。URL 已保存不代表正文已抓取完成。", note: "个人笔记", minutes: "分钟",
		labelFilter: "按标签筛选", allLabels: "全部标签", activeLabel: "当前标签：%s · 本页匹配 %d 个书签", clearLabel: "清除标签筛选", noLabelBookmarks: "本页没有符合这个标签的书签。",
		showMarkdown: "显示 Markdown 划线笔记", hideMarkdown: "收起 Markdown 划线笔记", markdownTitle: "Markdown 划线笔记",
		markdownTruncated: "仅导出 %d/%d 条划线：Markdown 导出上限为 2000 字符与 2000 字节。",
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
