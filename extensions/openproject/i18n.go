package main

import "strings"

type texts struct {
	work, noWork, projects, noProjects, create, back, more, missingConfig     string
	subject, description, start, due, review, project, typeLabel              string
	listTruncated, listTruncatedEmpty                                         string
	dueFilter, allDue, overdueDue, upcomingDue                                string
	activeDueFilter, clearDueFilter, noDueMatches, noDueMatchesMorePages      string
	filteredTruncated                                                         string
	showMarkdown, hideMarkdown, markdownTitle, markdownTruncated              string
	markdownHeader, markdownHeaderUntitled                                    string
	markdownProject, markdownType, markdownStatus, markdownStart, markdownDue string
	markdownDescription, markdownNone                                         string
}

var locales = map[string]*texts{
	"en": {
		work: "My OpenProject work packages", noWork: "No assigned work packages in this view.", projects: "Projects", noProjects: "No active projects are visible.", create: "Create work package", back: "Back", more: "Load more", missingConfig: "Set the OpenProject instance URL and opapi token in Settings › Extensions first.",
		subject: "Subject", description: "Description", start: "Start date (YYYY-MM-DD)", due: "Due date (YYYY-MM-DD)", review: "Review", project: "Project", typeLabel: "Type",
		listTruncated:      "Showing only the first %d work packages. Use the work package tools to page through the rest.",
		listTruncatedEmpty: "Some work packages could not be loaded; use the work package tools to page through them.",
		dueFilter:          "Filter by due date", allDue: "All", overdueDue: "Overdue", upcomingDue: "Upcoming",
		activeDueFilter:        "Due filter: %s · %d matching work packages among loaded work packages",
		clearDueFilter:         "Clear due filter",
		noDueMatches:           "No loaded work packages match this filter.",
		noDueMatchesMorePages:  "No loaded work packages match this filter; more work packages may exist on the server. Load more or clear the filter.",
		filteredTruncated:      "Only the first %d loaded work packages are checked; narrow the filter or load more to check any remaining work packages.",
		showMarkdown:           "Show Markdown brief",
		hideMarkdown:           "Hide Markdown brief",
		markdownTitle:          "Markdown work package brief",
		markdownTruncated:      "Showing %d of %d lines; the Markdown brief stops at the 2000-character and 2000-byte limit.",
		markdownHeader:         "# Work package #%s: %s",
		markdownHeaderUntitled: "# Work package #%s",
		markdownProject:        "Project: %s",
		markdownType:           "Type: %s",
		markdownStatus:         "Status: %s",
		markdownStart:          "Start date: %s",
		markdownDue:            "Due date: %s",
		markdownDescription:    "## Description",
		markdownNone:           "none",
	},
	"ja": {
		work: "自分のOpenProject作業パッケージ", noWork: "この表示に自分の作業パッケージはありません。", projects: "プロジェクト", noProjects: "アクティブなプロジェクトはありません。", create: "作業パッケージを作成", back: "戻る", more: "さらに読み込む", missingConfig: "設定 › 拡張機能でOpenProjectインスタンスURLとopapiトークンを設定してください。",
		subject: "件名", description: "説明", start: "開始日(YYYY-MM-DD)", due: "期限(YYYY-MM-DD)", review: "確認", project: "プロジェクト", typeLabel: "種類",
		listTruncated:      "最初の%d件の作業パッケージのみ表示しています。続きは作業パッケージツールでページ送りしてください。",
		listTruncatedEmpty: "作業パッケージを読み込めませんでした。作業パッケージツールでページ送りしてください。",
		dueFilter:          "期限で絞り込む", allDue: "すべて", overdueDue: "期限超過", upcomingDue: "今後7日",
		activeDueFilter:        "絞り込み：%s・読み込み済み作業パッケージで%d件一致",
		clearDueFilter:         "期限の絞り込みを解除",
		noDueMatches:           "読み込み済み作業パッケージにこの絞り込みと一致するものはありません。",
		noDueMatchesMorePages:  "読み込み済み作業パッケージに一致するものはありません。サーバーに未読み込みのページがある可能性があります。さらに読み込むか絞り込みを解除してください。",
		filteredTruncated:      "読み込み済み作業パッケージの先頭%d件までを確認しています。絞り込みを狭めるか、さらに読み込んで残りを確認してください。",
		showMarkdown:           "Markdown作業パッケージ概要を表示",
		hideMarkdown:           "Markdown作業パッケージ概要を隠す",
		markdownTitle:          "Markdown作業パッケージ概要",
		markdownTruncated:      "%d/%d行のみエクスポートしました。Markdownの上限は2000文字・2000バイトです。",
		markdownHeader:         "# 作業パッケージ#%s：%s",
		markdownHeaderUntitled: "# 作業パッケージ#%s",
		markdownProject:        "プロジェクト：%s",
		markdownType:           "種類：%s",
		markdownStatus:         "状態：%s",
		markdownStart:          "開始日：%s",
		markdownDue:            "期限：%s",
		markdownDescription:    "## 説明",
		markdownNone:           "なし",
	},
	"zh-Hans": {
		work: "我的 OpenProject 工作包", noWork: "这个视图里没有分配给你的工作包。", projects: "项目", noProjects: "没有可见的活跃项目。", create: "创建工作包", back: "返回", more: "加载更多", missingConfig: "先在「设置 › 扩展」中填写 OpenProject 实例地址和 opapi token。",
		subject: "主题", description: "描述", start: "开始日期 (YYYY-MM-DD)", due: "截止日期 (YYYY-MM-DD)", review: "预览", project: "项目", typeLabel: "类型",
		listTruncated:      "仅显示前 %d 个工作包。其余内容可用工作包工具翻页查看。",
		listTruncatedEmpty: "部分工作包未能加载，可用工作包工具翻页查看。",
		dueFilter:          "按截止日期筛选", allDue: "全部", overdueDue: "已逾期", upcomingDue: "即将到期",
		activeDueFilter:        "当前筛选：%s · 当前已加载工作包中匹配 %d 条",
		clearDueFilter:         "清除到期筛选",
		noDueMatches:           "当前已加载工作包中没有符合此筛选的工作包。",
		noDueMatchesMorePages:  "当前已加载工作包中没有符合此筛选的工作包；服务端可能还有未加载的页面，可加载更多或清除筛选。",
		filteredTruncated:      "当前已加载工作包中仅检查前 %d 条；请缩小筛选范围或加载更多以检查其余工作包。",
		showMarkdown:           "显示 Markdown 工作包简报",
		hideMarkdown:           "收起 Markdown 工作包简报",
		markdownTitle:          "Markdown 工作包简报",
		markdownTruncated:      "仅导出 %d/%d 行：Markdown 工作包简报上限为 2000 字符与 2000 字节。",
		markdownHeader:         "# 工作包 #%s：%s",
		markdownHeaderUntitled: "# 工作包 #%s",
		markdownProject:        "项目：%s",
		markdownType:           "类型：%s",
		markdownStatus:         "状态：%s",
		markdownStart:          "开始日期：%s",
		markdownDue:            "截止日期：%s",
		markdownDescription:    "## 描述",
		markdownNone:           "无",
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
