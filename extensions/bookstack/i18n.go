package main

import "strings"

type texts struct {
	knowledge, books, noBooks, page, pages, noPages, search, more, back, missingConfig string
	open, create, edit, save, review, name, content, noContent, noMarkdown             string
	statusFilter, allPages, publishedPages, draftPages, activePageFilter               string
	clearPageFilter, noFilteredPages, showMarkdown, hideMarkdown, markdownTitle        string
	markdownTruncated                                                                  string
}

var locales = map[string]*texts{
	"en": {
		knowledge: "BookStack knowledge", books: "Books", noBooks: "No visible books.", page: "Page", pages: "%d pages", noPages: "No pages in this book.", search: "Search documentation", more: "Load more", back: "Back", missingConfig: "Set the BookStack instance URL, Token ID and Token Secret in Settings › Extensions first.",
		open: "Open in BookStack", create: "New page", edit: "Edit Markdown", save: "Save page", review: "Review", name: "Title", content: "Markdown", noContent: "No readable content.", noMarkdown: "This page has no Markdown source. Edit it in BookStack to avoid an implicit HTML conversion.",
		statusFilter: "Filter by status", allPages: "All", publishedPages: "Published", draftPages: "Draft", activePageFilter: "Filter: %s · %d pages on this page", clearPageFilter: "Clear filter", noFilteredPages: "No pages match this filter on this page.",
		showMarkdown: "Show copyable Markdown source", hideMarkdown: "Hide copyable Markdown source", markdownTitle: "Markdown source", markdownTruncated: "Showing %d of %d lines; the Markdown export stops at the 2000-character and 2000-byte limit.",
	},
	"ja": {
		knowledge: "BookStackナレッジ", books: "ブック", noBooks: "表示できるブックはありません。", page: "ページ", pages: "%d件のページ", noPages: "このブックにページはありません。", search: "ドキュメントを検索", more: "さらに読み込む", back: "戻る", missingConfig: "設定 › 拡張機能でBookStackインスタンスURL、Token IDとToken Secretを設定してください。",
		open: "BookStackで開く", create: "新しいページ", edit: "Markdownを編集", save: "ページを保存", review: "確認", name: "タイトル", content: "Markdown", noContent: "読める本文はありません。", noMarkdown: "このページにはMarkdownソースがありません。HTMLを暗黙に変換しないようBookStackで編集してください。",
		statusFilter: "ステータスで絞り込む", allPages: "すべて", publishedPages: "公開済み", draftPages: "下書き", activePageFilter: "絞り込み：%s・このページの一致%d件", clearPageFilter: "絞り込みを解除", noFilteredPages: "このページに一致するページはありません。",
		showMarkdown: "コピーできるMarkdownソースを表示", hideMarkdown: "コピーできるMarkdownソースを隠す", markdownTitle: "Markdownソース", markdownTruncated: "%d/%d行のみエクスポートしました。Markdownの上限は2000文字・2000バイトです。",
	},
	"zh-Hans": {
		knowledge: "BookStack 知识库", books: "书籍", noBooks: "没有可见的书籍。", page: "页面", pages: "%d 个页面", noPages: "这本书里没有页面。", search: "搜索文档", more: "加载更多", back: "返回", missingConfig: "先在「设置 › 扩展」中填写 BookStack 实例地址、Token ID 和 Token Secret。",
		open: "在 BookStack 中打开", create: "新建页面", edit: "编辑 Markdown", save: "保存页面", review: "预览", name: "标题", content: "Markdown", noContent: "没有可阅读的内容。", noMarkdown: "这个页面没有 Markdown 源文。为避免隐式转换 HTML，请在 BookStack 中编辑。",
		statusFilter: "按状态筛选", allPages: "全部", publishedPages: "正式页", draftPages: "草稿", activePageFilter: "当前筛选：%s · 当前页匹配 %d 个页面", clearPageFilter: "清除筛选", noFilteredPages: "当前页没有符合这个筛选的页面。",
		showMarkdown: "显示可复制的 Markdown 源码", hideMarkdown: "收起可复制的 Markdown 源码", markdownTitle: "Markdown 源码", markdownTruncated: "仅导出 %d/%d 行：Markdown 导出上限为 2000 字符与 2000 字节。",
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
