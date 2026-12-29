package main

import "strings"

type texts struct {
	work, projects, noProjects, items, noItems, open, back, more, missingConfig string
	state, priority, due, description, create, edit, review, save, name, body   string
	urgent, high, medium, low, none, noDescription                              string
	focusFilter, focusAll, focusHigh, focusOverdue                              string
	activeFocusFilter, clearFocusFilter, noFocusMatches, noFocusMatchesMore     string
	workItemsTruncated, workItemsTruncatedEmpty                                 string
	showMarkdown, hideMarkdown, markdownTitle, markdownTruncated                string
	markdownHeader, markdownHeaderUntitled, markdownSequence                    string
	markdownState, markdownPriority, markdownDue, markdownNone                  string
	markdownDescription                                                         string
	dueHint                                                                     string
}

var locales = map[string]*texts{
	"en": {
		work: "Plane work items", projects: "Projects", noProjects: "No projects in this workspace.", items: "%d work items", noItems: "No work items in this project.", open: "Open in Plane", back: "Back", more: "Load more", missingConfig: "Set the Plane workspace slug and API key in Settings › Extensions first.",
		state: "State", priority: "Priority", due: "Due", description: "Description", create: "Create work item", edit: "Edit state and priority", review: "Review", save: "Save changes", name: "Title", body: "Description",
		urgent: "Urgent", high: "High", medium: "Medium", low: "Low", none: "None", noDescription: "No description.",
		focusFilter: "Focus filter", focusAll: "All", focusHigh: "Urgent/High", focusOverdue: "Overdue",
		activeFocusFilter: "Focus: %s · %d matching work items among loaded work items", clearFocusFilter: "Clear focus filter",
		noFocusMatches: "No loaded work items match this filter.", noFocusMatchesMore: "No loaded work items match this filter. More work items remain on the server; load more to check them.",
		workItemsTruncated: "Only the first %d work items are shown. Narrow the list to see the rest.", workItemsTruncatedEmpty: "Some work items are hidden because the list is too long. Narrow the list to see the rest.",
		showMarkdown: "Show Markdown brief", hideMarkdown: "Hide Markdown brief", markdownTitle: "Markdown work item brief",
		markdownTruncated: "Showing %d of %d lines; the Markdown brief stops at the 2000-character and 2000-byte limit.",
		markdownHeader:    "# Work item #%d: %s", markdownHeaderUntitled: "# Work item #%d",
		markdownSequence: "Sequence: #%d", markdownState: "State: %s", markdownPriority: "Priority: %s", markdownDue: "Target date: %s", markdownNone: "none",
		markdownDescription: "## Description",
		dueHint:             "Due (YYYY-MM-DD)",
	},
	"ja": {
		work: "Plane作業項目", projects: "プロジェクト", noProjects: "このワークスペースにプロジェクトはありません。", items: "%d件の作業項目", noItems: "このプロジェクトに作業項目はありません。", open: "Planeで開く", back: "戻る", more: "さらに読み込む", missingConfig: "設定 › 拡張機能でPlaneワークスペースslugとAPIキーを設定してください。",
		state: "状態", priority: "優先度", due: "期限", description: "説明", create: "作業項目を作成", edit: "状態と優先度を編集", review: "確認", save: "変更を保存", name: "タイトル", body: "説明",
		urgent: "緊急", high: "高", medium: "中", low: "低", none: "なし", noDescription: "説明はありません。",
		focusFilter: "フォーカスフィルター", focusAll: "すべて", focusHigh: "緊急・高", focusOverdue: "期限超過",
		activeFocusFilter: "絞り込み：%s・読み込み済み作業項目で%d件一致", clearFocusFilter: "フォーカスフィルターを解除",
		noFocusMatches: "読み込み済み作業項目にこの絞り込みと一致する作業項目はありません。", noFocusMatchesMore: "読み込み済み作業項目にこの絞り込みと一致する作業項目はありません。サーバーにはさらに作業項目があります。さらに読み込んで確認してください。",
		workItemsTruncated: "最初の%d件の作業項目だけを表示しています。残りを見るには条件を絞ってください。", workItemsTruncatedEmpty: "一覧が長すぎるため、一部の作業項目は非表示になっています。条件を絞ってください。",
		showMarkdown: "Markdown作業項目概要を表示", hideMarkdown: "Markdown作業項目概要を隠す", markdownTitle: "Markdown作業項目概要",
		markdownTruncated: "%d/%d行のみエクスポートしました。Markdownの上限は2000文字・2000バイトです。",
		markdownHeader:    "# 作業項目 #%d：%s", markdownHeaderUntitled: "# 作業項目 #%d",
		markdownSequence: "番号：#%d", markdownState: "状態：%s", markdownPriority: "優先度：%s", markdownDue: "期限：%s", markdownNone: "なし",
		markdownDescription: "## 説明",
		dueHint:             "期限（YYYY-MM-DD）",
	},
	"zh-Hans": {
		work: "Plane 工作项", projects: "项目", noProjects: "这个工作区里没有项目。", items: "%d 个工作项", noItems: "这个项目里没有工作项。", open: "在 Plane 中打开", back: "返回", more: "加载更多", missingConfig: "先在「设置 › 扩展」中填写 Plane 工作区 slug 和 API key。",
		state: "状态", priority: "优先级", due: "截止日期", description: "描述", create: "创建工作项", edit: "编辑状态和优先级", review: "预览", save: "保存更改", name: "标题", body: "描述",
		urgent: "紧急", high: "高", medium: "中", low: "低", none: "无", noDescription: "暂无描述。",
		focusFilter: "聚焦筛选", focusAll: "全部", focusHigh: "紧急与高优", focusOverdue: "已逾期",
		activeFocusFilter: "当前筛选：%s · 当前已加载工作项中匹配 %d 条", clearFocusFilter: "清除聚焦筛选",
		noFocusMatches: "当前已加载工作项中没有符合此筛选的工作项。", noFocusMatchesMore: "当前已加载工作项中没有符合此筛选的工作项；服务端还有更多工作项，加载更多后再查看。",
		workItemsTruncated: "仅显示前 %d 个工作项；请缩小范围以查看其余工作项。", workItemsTruncatedEmpty: "列表过长，部分工作项已隐藏；请缩小范围。",
		showMarkdown: "显示 Markdown 工作项简报", hideMarkdown: "收起 Markdown 工作项简报", markdownTitle: "Markdown 工作项简报",
		markdownTruncated: "仅导出 %d/%d 行：Markdown 工作项简报上限为 2000 字符与 2000 字节。",
		markdownHeader:    "# 工作项 #%d：%s", markdownHeaderUntitled: "# 工作项 #%d",
		markdownSequence: "序号：#%d", markdownState: "状态：%s", markdownPriority: "优先级：%s", markdownDue: "目标日期：%s", markdownNone: "无",
		markdownDescription: "## 描述",
		dueHint:             "截止日期 (YYYY-MM-DD)",
	},
}

func textsFor(locale string) *texts {
	if t := locales[locale]; t != nil {
		return t
	}
	norm := strings.ReplaceAll(locale, "_", "-")
	if t := locales[norm]; t != nil {
		return t
	}
	for i := strings.LastIndex(norm, "-"); i > 0; i = strings.LastIndex(norm[:i], "-") {
		if t := locales[norm[:i]]; t != nil {
			return t
		}
	}
	if strings.HasPrefix(norm, "zh") {
		return locales["zh-Hans"]
	}
	if strings.HasPrefix(norm, "ja") {
		return locales["ja"]
	}
	return locales["en"]
}
