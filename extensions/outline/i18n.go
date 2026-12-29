package main

import "strings"

type texts struct {
	knowledge, search, searchHint, results, noDocuments, back, more, missingConfig string
	collections, noCollections, create, personal, review, title, text, draftNotice string
	updated, document, untitledDocument                                            string
	statusFilter, allDocuments, publishedDocuments, draftDocuments                 string
	activeStatusFilter, clearStatusFilter, noFilteredDocuments, noFilteredWithMore string
	listTruncated                                                                  string
	showMarkdown, hideMarkdown, markdownTitle, markdownTruncated                   string
}

var locales = map[string]*texts{
	"en": {
		knowledge: "Outline knowledge", search: "Search accessible documents", searchHint: "Search the knowledge you can access, or create an unpublished draft.", results: "Documents", noDocuments: "No accessible documents matched.", back: "Back", more: "Load more", missingConfig: "Set the Outline instance URL and API key in Settings › Extensions first.",
		collections: "Choose a collection", noCollections: "No active accessible collections.", create: "Create draft", personal: "Personal collection", review: "Review", title: "Title", text: "Markdown content", draftNotice: "This creates an unpublished document (publish: false); it does not deliberately publish to workspace members.",
		updated: "Updated", document: "Markdown document", untitledDocument: "Document",
		statusFilter: "Filter by status", allDocuments: "All", publishedDocuments: "Published", draftDocuments: "Draft",
		activeStatusFilter: "Filter: %s · %d loaded documents match", clearStatusFilter: "Clear status filter",
		noFilteredDocuments: "No loaded documents match this status filter.",
		noFilteredWithMore:  "No loaded documents match this status filter yet; unscanned pages remain.",
		listTruncated:       "Only the first %d loaded documents are searched; the server has more pages.",
		showMarkdown:        "Show copyable Markdown", hideMarkdown: "Hide copyable Markdown", markdownTitle: "Copyable Markdown",
		markdownTruncated: "Exported %d/%d lines; the Markdown export stops at the 2000-character and 2000-byte limit.",
	},
	"ja": {
		knowledge: "Outlineナレッジ", search: "アクセス可能なドキュメントを検索", searchHint: "アクセス可能なナレッジを検索するか、非公開の下書きを作成します。", results: "ドキュメント", noDocuments: "一致するドキュメントはありません。", back: "戻る", more: "さらに読み込む", missingConfig: "設定 › 拡張機能でOutlineのインスタンスURLとAPIキーを設定してください。",
		collections: "コレクションを選択", noCollections: "有効なコレクションはありません。", create: "下書きを作成", personal: "個人コレクション", review: "確認", title: "タイトル", text: "Markdown本文", draftNotice: "非公開ドキュメントを作成します（publish: false）。ワークスペースのメンバーへ意図的に公開しません。",
		updated: "更新日", document: "Markdownドキュメント", untitledDocument: "ドキュメント",
		statusFilter: "ステータスで絞り込む", allDocuments: "すべて", publishedDocuments: "公開済み", draftDocuments: "下書き",
		activeStatusFilter: "絞り込み：%s・読み込み済みのドキュメントで%d件一致", clearStatusFilter: "ステータスの絞り込みを解除",
		noFilteredDocuments: "読み込み済みのドキュメントに一致するものはありません。",
		noFilteredWithMore:  "読み込み済みのドキュメントに一致するものはありません。まだ未読み込みのページがあります。",
		listTruncated:       "最初の%d件の読み込み済みドキュメントのみ検索しています。サーバーにはさらにページがあります。",
		showMarkdown:        "コピーできるMarkdownを表示", hideMarkdown: "コピーできるMarkdownを隠す", markdownTitle: "コピーできるMarkdown",
		markdownTruncated: "%d/%d行のみエクスポートしました。Markdownの上限は2000文字・2000バイトです。",
	},
	"zh-Hans": {
		knowledge: "Outline 知识库", search: "搜索可访问的文档", searchHint: "搜索你能访问的知识，或创建不公开的草稿。", results: "文档", noDocuments: "没有匹配的可访问文档。", back: "返回", more: "加载更多", missingConfig: "先在「设置 › 扩展」中填写 Outline 实例地址和 API key。",
		collections: "选择集合", noCollections: "没有可访问的有效集合。", create: "创建草稿", personal: "个人集合", review: "预览", title: "标题", text: "Markdown 正文", draftNotice: "将创建不公开的文档（publish: false），不会主动向工作区成员发布。",
		updated: "更新时间", document: "Markdown 文档", untitledDocument: "文档",
		statusFilter: "按状态筛选", allDocuments: "全部", publishedDocuments: "已发布", draftDocuments: "草稿",
		activeStatusFilter: "当前筛选：%s · 已加载文档中匹配 %d 条", clearStatusFilter: "清除状态筛选",
		noFilteredDocuments: "已加载的文档里没有符合这个状态筛选的。",
		noFilteredWithMore:  "已加载的文档里暂时没有符合这个状态筛选的，后面还有未扫描的页。",
		listTruncated:       "仅检索前 %d 条已加载文档；服务端还有更多页。",
		showMarkdown:        "显示可复制的 Markdown", hideMarkdown: "收起可复制的 Markdown", markdownTitle: "可复制的 Markdown",
		markdownTruncated: "仅导出 %d/%d 行：Markdown 导出上限为 2000 字符与 2000 字节。",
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
