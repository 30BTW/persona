package main

import "strings"

type texts struct {
	knowledge, spaces, noSpaces, objects, noObjects, search, back, more, missingConfig  string
	create, name, body, review, typeLabel, pageType, noteType                           string
	typeFilter, allTypes, activeType, clearTypeFilter, noTypeObjects, noTypeObjectsMore string
	listTruncated, listTruncatedEmpty                                                   string
	showMarkdown, hideMarkdown, markdownTitle, markdownTruncated                        string
	mdSpace, mdType, mdObjectID                                                         string
	details, actions                                                                    string
}

var locales = map[string]*texts{
	"en": {
		knowledge: "Anytype knowledge", spaces: "Spaces", noSpaces: "No accessible spaces.", objects: "%d objects", noObjects: "No objects in this space.", search: "Search knowledge", back: "Back", more: "Load more", missingConfig: "Set the local/headless Anytype API key in Settings › Extensions first.",
		create: "Create page", name: "Title", body: "Markdown body", review: "Review", typeLabel: "Type", pageType: "Page", noteType: "Note",
		typeFilter: "Filter by type", allTypes: "All types", activeType: "Type: %s · %d matching objects", clearTypeFilter: "Clear type filter", noTypeObjects: "No objects match this type.", noTypeObjectsMore: "No loaded objects match this type; load more to scan the remaining objects.",
		listTruncated: "Only the first %d objects are shown; narrow the type filter or search to see the rest.", listTruncatedEmpty: "More objects exist beyond the display limit, but none are visible here. Narrow the type filter or search to see them.",
		showMarkdown: "Show Markdown export", hideMarkdown: "Hide Markdown export", markdownTitle: "Markdown export",
		markdownTruncated: "Showing %d of %d lines; the Markdown export stops at the 2000-character and 2000-byte limit.",
		mdSpace:           "Space", mdType: "Type", mdObjectID: "Object ID",
		details: "Details", actions: "Actions",
	},
	"ja": {
		knowledge: "Anytypeナレッジ", spaces: "スペース", noSpaces: "アクセスできるスペースはありません。", objects: "%d件のオブジェクト", noObjects: "このスペースにオブジェクトはありません。", search: "ナレッジを検索", back: "戻る", more: "さらに読み込む", missingConfig: "設定 › 拡張機能でローカル／ヘッドレスAnytype APIキーを設定してください。",
		create: "ページを作成", name: "タイトル", body: "Markdown本文", review: "確認", typeLabel: "種類", pageType: "ページ", noteType: "ノート",
		typeFilter: "種類で絞り込む", allTypes: "すべての種類", activeType: "種類：%s・%d件一致", clearTypeFilter: "種類の絞り込みを解除", noTypeObjects: "この種類に一致するオブジェクトはありません。", noTypeObjectsMore: "読み込んだオブジェクトにこの種類はありません。さらに読み込むと残りを確認できます。",
		listTruncated: "最初の%d件のオブジェクトのみ表示しています。残りは種類の絞り込みまたは検索で確認してください。", listTruncatedEmpty: "表示上限を超えるオブジェクトがありますが、このページには表示できません。種類の絞り込みまたは検索で確認してください。",
		showMarkdown: "Markdownエクスポートを表示", hideMarkdown: "Markdownエクスポートを隠す", markdownTitle: "Markdownエクスポート",
		markdownTruncated: "%d/%d行のみエクスポートしました。Markdownの上限は2000文字・2000バイトです。",
		mdSpace:           "スペース", mdType: "種類", mdObjectID: "オブジェクトID",
		details: "詳細", actions: "操作",
	},
	"zh-Hans": {
		knowledge: "Anytype 知识库", spaces: "空间", noSpaces: "没有可访问的空间。", objects: "%d 个对象", noObjects: "这个空间里没有对象。", search: "搜索知识库", back: "返回", more: "加载更多", missingConfig: "先在「设置 › 扩展」中填写本地或 headless Anytype API key。",
		create: "创建页面", name: "标题", body: "Markdown 内容", review: "预览", typeLabel: "类型", pageType: "页面", noteType: "笔记",
		typeFilter: "按类型筛选", allTypes: "全部类型", activeType: "当前类型：%s · 匹配 %d 个对象", clearTypeFilter: "清除类型筛选", noTypeObjects: "没有符合这个类型的对象。", noTypeObjectsMore: "已加载的对象里没有符合这个类型的；加载更多可继续扫描其余对象。",
		listTruncated: "仅显示前 %d 个对象；请缩小类型筛选范围或搜索查看其余内容。", listTruncatedEmpty: "还有超出显示上限的对象，但本页看不到；请缩小类型筛选范围或搜索。",
		showMarkdown: "显示 Markdown 导出", hideMarkdown: "收起 Markdown 导出", markdownTitle: "Markdown 导出",
		markdownTruncated: "仅导出 %d/%d 行：Markdown 导出上限为 2000 字符与 2000 字节。",
		mdSpace:           "空间", mdType: "类型", mdObjectID: "对象 ID",
		details: "详情", actions: "操作",
	},
}

func textsFor(locale string) *texts {
	if t := locales[locale]; t != nil {
		return t
	}
	normalized := strings.ToLower(strings.ReplaceAll(locale, "_", "-"))
	if i := strings.IndexByte(normalized, '-'); i > 0 {
		normalized = normalized[:i]
	}
	switch normalized {
	case "zh":
		return locales["zh-Hans"]
	case "ja":
		return locales["ja"]
	case "en":
		return locales["en"]
	}
	return locales["en"]
}
