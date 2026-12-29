package main

import "strings"

type texts struct {
	issues, noIssues, projects, noProjects, create, back, more, missingConfig string
	subject, description, journals, noJournals, review, project               string
	issuesCapped, issuesCappedMore, projectsCapped, projectsCappedMore        string

	dueFilter, allDue, overdueDue, upcomingDue                         string
	activeDueFilter, clearDueFilter, noDueMatches, noDueMatchesMore    string
	showMarkdown, hideMarkdown, markdownTitle, markdownTruncated       string
	markdownHeader, markdownHeaderUntitled                             string
	markdownProject, markdownTracker, markdownStatus, markdownPriority string
	markdownProgress, markdownDeadline                                 string
	markdownDescription, markdownJournals, markdownNone                string
}

var locales = map[string]*texts{
	"en": {
		issues: "My open Redmine issues", noIssues: "No open issues assigned to you.", projects: "Projects", noProjects: "No visible projects.", create: "Create issue", back: "Back", more: "Load more", missingConfig: "Set the Redmine instance URL and API key in Settings › Extensions first.",
		subject: "Subject", description: "Description", journals: "Journals", noJournals: "No journal notes.", review: "Review", project: "Project",
		issuesCapped: "Showing the first %d of %d open issues.", issuesCappedMore: "Showing the first %d open issues; more are available in Redmine.",
		projectsCapped: "Showing the first %d of %d projects.", projectsCappedMore: "Showing the first %d projects; more are available in Redmine.",
		dueFilter: "Filter by due date", allDue: "All", overdueDue: "Overdue", upcomingDue: "Upcoming",
		activeDueFilter: "Due filter: %s · %d matching issues among loaded issues", clearDueFilter: "Clear due filter",
		noDueMatches: "No loaded issues match this filter.", noDueMatchesMore: "No loaded issues match this filter; more issues exist on the server. Load more or clear the filter.",
		showMarkdown: "Show Markdown brief", hideMarkdown: "Hide Markdown brief", markdownTitle: "Markdown issue brief",
		markdownTruncated: "Showing %d of %d lines; the Markdown brief stops at the 2000-character and 2000-byte limit.",
		markdownHeader:    "# Issue #%s: %s", markdownHeaderUntitled: "# Issue #%s",
		markdownProject: "Project: %s", markdownTracker: "Tracker: %s", markdownStatus: "Status: %s", markdownPriority: "Priority: %s", markdownProgress: "Progress: %d%%", markdownDeadline: "Due date: %s",
		markdownDescription: "## Description", markdownJournals: "## Journals", markdownNone: "none",
	},
	"ja": {
		issues: "自分の未解決Redmine課題", noIssues: "自分に割り当てられた未解決の課題はありません。", projects: "プロジェクト", noProjects: "表示できるプロジェクトはありません。", create: "課題を作成", back: "戻る", more: "さらに読み込む", missingConfig: "設定 › 拡張機能でRedmineインスタンスURLとAPIキーを設定してください。",
		subject: "件名", description: "説明", journals: "履歴", noJournals: "履歴メモはありません。", review: "確認", project: "プロジェクト",
		issuesCapped: "先頭%d件（全%d件）の未解決課題を表示しています。", issuesCappedMore: "先頭%d件の未解決課題を表示しています（さらに課題があります）。",
		projectsCapped: "先頭%d件（全%d件）のプロジェクトを表示しています。", projectsCappedMore: "先頭%d件のプロジェクトを表示しています（さらにプロジェクトがあります）。",
		dueFilter: "期限で絞り込む", allDue: "すべて", overdueDue: "期限超過", upcomingDue: "今後7日",
		activeDueFilter: "絞り込み：%s・読み込み済み課題で%d件一致", clearDueFilter: "期限の絞り込みを解除",
		noDueMatches: "読み込み済み課題にこの絞り込みと一致する課題はありません。", noDueMatchesMore: "読み込み済み課題に一致するものはありません。サーバーには未読み込みのページがあります。さらに読み込むか絞り込みを解除してください。",
		showMarkdown: "Markdown課題概要を表示", hideMarkdown: "Markdown課題概要を隠す", markdownTitle: "Markdown課題概要",
		markdownTruncated: "%d/%d行のみエクスポートしました。Markdownの上限は2000文字・2000バイトです。",
		markdownHeader:    "# 課題#%s：%s", markdownHeaderUntitled: "# 課題#%s",
		markdownProject: "プロジェクト：%s", markdownTracker: "トラッカー：%s", markdownStatus: "状態：%s", markdownPriority: "優先度：%s", markdownProgress: "進捗：%d%%", markdownDeadline: "期限：%s",
		markdownDescription: "## 説明", markdownJournals: "## 履歴", markdownNone: "なし",
	},
	"zh-Hans": {
		issues: "我的 Redmine 开放工作项", noIssues: "没有分配给你的开放工作项。", projects: "项目", noProjects: "没有可见的项目。", create: "创建工作项", back: "返回", more: "加载更多", missingConfig: "先在「设置 › 扩展」中填写 Redmine 实例地址和 API key。",
		subject: "主题", description: "描述", journals: "处理记录", noJournals: "暂无处理记录。", review: "预览", project: "项目",
		issuesCapped: "仅显示前 %d 个开放工作项（共 %d 个）。", issuesCappedMore: "仅显示前 %d 个开放工作项（Redmine 中还有更多）。",
		projectsCapped: "仅显示前 %d 个项目（共 %d 个）。", projectsCappedMore: "仅显示前 %d 个项目（Redmine 中还有更多）。",
		dueFilter: "按截止日期筛选", allDue: "全部", overdueDue: "已逾期", upcomingDue: "即将到期",
		activeDueFilter: "当前筛选：%s · 当前已加载工作项中匹配 %d 条", clearDueFilter: "清除到期筛选",
		noDueMatches: "当前已加载工作项中没有符合此筛选的工作项。", noDueMatchesMore: "当前已加载工作项中没有符合此筛选的工作项；服务端还有未加载的页面，可加载更多或清除筛选。",
		showMarkdown: "显示 Markdown 工作项简报", hideMarkdown: "收起 Markdown 工作项简报", markdownTitle: "Markdown 工作项简报",
		markdownTruncated: "仅导出 %d/%d 行：Markdown 工作项简报上限为 2000 字符与 2000 字节。",
		markdownHeader:    "# 工作项 #%s：%s", markdownHeaderUntitled: "# 工作项 #%s",
		markdownProject: "项目：%s", markdownTracker: "追踪器：%s", markdownStatus: "状态：%s", markdownPriority: "优先级：%s", markdownProgress: "进度：%d%%", markdownDeadline: "截止日期：%s",
		markdownDescription: "## 描述", markdownJournals: "## 处理记录", markdownNone: "无",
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
