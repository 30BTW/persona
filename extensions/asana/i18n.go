package main

import "strings"

type texts struct {
	tasks, workspaces, noWorkspaces, noTasks, noProjects, create, back, more, missingConfig string
	name, notes, project, none, due, open, complete, review, description, noNotes           string
	listTruncated, projectsTruncated, nextPageUnavailable                                   string
	dueFilter, allDue, overdueDue, upcomingDue                                              string
	activeDueFilter, clearDueFilter, noDueMatches, noDueMatchesMorePages, filteredTruncated string
	showMarkdown, hideMarkdown, markdownTitle, markdownTruncated                            string
	markdownHeader, markdownHeaderUntitled                                                  string
	markdownDue, markdownProject, markdownStatus                                            string
	markdownOpen, markdownCompleted, markdownNone, markdownNotes                            string
}

var locales = map[string]*texts{
	"en": {
		tasks: "My Asana tasks", workspaces: "Workspaces", noWorkspaces: "No workspaces are visible to this token.", noTasks: "No incomplete tasks assigned to you.", noProjects: "No active projects; the task will still be assigned to you in this workspace.", create: "Create task", back: "Back", more: "Load more", missingConfig: "Set the Asana personal access token in Settings › Extensions first.",
		name: "Title", notes: "Notes", project: "Project", none: "No project", due: "Due date (YYYY-MM-DD)", open: "Open in Asana", complete: "Mark complete", review: "Review", description: "Notes", noNotes: "No notes.",
		listTruncated: "Only the first 250 items on this page are shown.", projectsTruncated: "Only the first 49 active projects are listed here; use the tool to target another project.", nextPageUnavailable: "More items exist, but the next page token cannot be displayed here.",
		dueFilter: "Filter by due date", allDue: "All", overdueDue: "Overdue", upcomingDue: "Upcoming",
		activeDueFilter: "Due filter: %s · %d matching tasks among loaded tasks", clearDueFilter: "Clear due filter",
		noDueMatches: "No loaded tasks match this filter.", noDueMatchesMorePages: "No loaded tasks match this filter; more tasks exist on the server. Load more or clear the filter.",
		filteredTruncated: "Only the first %d loaded tasks on this page are checked; narrow the filter or load more to see the rest.",
		showMarkdown:      "Show Markdown brief", hideMarkdown: "Hide Markdown brief", markdownTitle: "Markdown task brief",
		markdownTruncated: "Showing %d of %d lines; the Markdown brief stops at the 2000-character and 2000-byte limit.",
		markdownHeader:    "# Task %s: %s", markdownHeaderUntitled: "# Task %s",
		markdownDue: "Due date: %s", markdownProject: "Project: %s", markdownStatus: "Status: %s",
		markdownOpen: "open", markdownCompleted: "completed", markdownNone: "none", markdownNotes: "## Notes",
	},
	"ja": {
		tasks: "Asanaの自分のタスク", workspaces: "ワークスペース", noWorkspaces: "このトークンで表示できるワークスペースはありません。", noTasks: "自分に割り当てられた未完了タスクはありません。", noProjects: "アクティブなプロジェクトはありません。このワークスペースに自分のタスクを作成できます。", create: "タスクを作成", back: "戻る", more: "さらに読み込む", missingConfig: "設定 › 拡張機能でAsana個人アクセストークンを設定してください。",
		name: "タイトル", notes: "メモ", project: "プロジェクト", none: "プロジェクトなし", due: "期限(YYYY-MM-DD)", open: "Asanaで開く", complete: "完了にする", review: "確認", description: "メモ", noNotes: "メモはありません。",
		listTruncated: "このページの先頭250件のみを表示しています。", projectsTruncated: "ここには先頭49件のアクティブなプロジェクトのみを表示しています。ほかのプロジェクトはツールから指定してください。", nextPageUnavailable: "続きの項目がありますが、この画面では次ページのトークンを表示できません。",
		dueFilter: "期限で絞り込む", allDue: "すべて", overdueDue: "期限超過", upcomingDue: "今後7日",
		activeDueFilter: "絞り込み：%s・読み込み済みタスクで%d件一致", clearDueFilter: "期限の絞り込みを解除",
		noDueMatches: "読み込み済みタスクにこの絞り込みと一致するタスクはありません。", noDueMatchesMorePages: "読み込み済みタスクに一致するものはありません。サーバーには未読み込みのページがあります。さらに読み込むか絞り込みを解除してください。",
		filteredTruncated: "このページで確認できた読み込み済みタスクは先頭%d件までです。絞り込みを狭めるか、さらに読み込んでください。",
		showMarkdown:      "Markdownタスク概要を表示", hideMarkdown: "Markdownタスク概要を隠す", markdownTitle: "Markdownタスク概要",
		markdownTruncated: "%d/%d行のみエクスポートしました。Markdownの上限は2000文字・2000バイトです。",
		markdownHeader:    "# タスク#%s：%s", markdownHeaderUntitled: "# タスク#%s",
		markdownDue: "期限：%s", markdownProject: "プロジェクト：%s", markdownStatus: "ステータス：%s",
		markdownOpen: "未完了", markdownCompleted: "完了", markdownNone: "なし", markdownNotes: "## メモ",
	},
	"zh-Hans": {
		tasks: "我的 Asana 任务", workspaces: "工作区", noWorkspaces: "这个令牌看不到任何工作区。", noTasks: "没有分配给你的未完成任务。", noProjects: "没有活跃项目；任务仍会在这个工作区中分配给你。", create: "创建任务", back: "返回", more: "加载更多", missingConfig: "先在「设置 › 扩展」中填写 Asana 个人访问令牌。",
		name: "标题", notes: "备注", project: "项目", none: "不属于项目", due: "截止日期 (YYYY-MM-DD)", open: "在 Asana 中打开", complete: "标记完成", review: "预览", description: "备注", noNotes: "暂无备注。",
		listTruncated: "当前页面仅显示前 250 条记录，其余条目已省略。", projectsTruncated: "此处仅列出前 49 个活跃项目；如需选择其他项目请使用工具调用。", nextPageUnavailable: "还有更多条目，但下一页游标超出界面限制无法在此继续加载。",
		dueFilter: "按截止日期筛选", allDue: "全部", overdueDue: "已逾期", upcomingDue: "即将到期",
		activeDueFilter: "当前筛选：%s · 当前已加载任务中匹配 %d 条", clearDueFilter: "清除到期筛选",
		noDueMatches: "当前已加载任务中没有符合此筛选的任务。", noDueMatchesMorePages: "当前已加载任务中没有符合此筛选的任务；服务端还有未加载的页面，可加载更多或清除筛选。",
		filteredTruncated: "当前已加载任务中仅检查本页前 %d 条；请缩小筛选范围或加载更多以查看其余任务。",
		showMarkdown:      "显示 Markdown 任务简报", hideMarkdown: "收起 Markdown 任务简报", markdownTitle: "Markdown 任务简报",
		markdownTruncated: "仅导出 %d/%d 行：Markdown 任务简报上限为 2000 字符与 2000 字节。",
		markdownHeader:    "# 任务 %s：%s", markdownHeaderUntitled: "# 任务 %s",
		markdownDue: "截止日期：%s", markdownProject: "项目：%s", markdownStatus: "状态：%s",
		markdownOpen: "未完成", markdownCompleted: "已完成", markdownNone: "无", markdownNotes: "## 备注",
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
