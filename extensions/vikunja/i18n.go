package main

import "strings"

type texts struct {
	tasks, search, noTasks, back, more, missingConfig                              string
	projects, noProjects, create, review, title, description, due                  string
	complete, comments, noComments, user                                           string
	tasksTruncated, tasksTruncatedEmpty, projectsTruncated, projectsTruncatedEmpty string
	descriptionTruncated, commentsTruncated                                        string
	dueFilter, allDue, overdueDue, upcomingDue                                     string
	activeDueFilter, clearDueFilter, noDueMatches                                  string
	showMarkdown, hideMarkdown, markdownTitle, markdownTruncated                   string
	markdownHeader, markdownHeaderUntitled                                         string
	markdownProject, markdownDue, markdownNone                                     string
	markdownDescription, markdownComments                                          string
}

var locales = map[string]*texts{
	"en": {
		tasks: "My Vikunja tasks", search: "Search accessible tasks", noTasks: "No tasks in this view.", back: "Back", more: "Load more", missingConfig: "Set the Vikunja instance URL and API token in Settings › Extensions first.",
		projects: "Choose a project", noProjects: "No active accessible projects.", create: "Create task", review: "Review", title: "Title", description: "Description", due: "Due date (RFC3339)",
		complete: "Mark complete", comments: "Comments", noComments: "No comments.", user: "Vikunja user",
		tasksTruncated:         "Only the first %d tasks are shown. Narrow the search to see the rest.",
		tasksTruncatedEmpty:    "Some tasks are hidden because the list is too long. Narrow the search to see the rest.",
		projectsTruncated:      "Only the first %d projects are shown. Open Vikunja if your project is missing.",
		projectsTruncatedEmpty: "Some projects are hidden because the list is too long. Open Vikunja if your project is missing.",
		descriptionTruncated:   "The description is too long; part of it is omitted.",
		commentsTruncated:      "Only the first %d comments are shown; the remaining comments are omitted.",
		dueFilter:              "Filter by due date", allDue: "All", overdueDue: "Overdue", upcomingDue: "Upcoming",
		activeDueFilter: "Due filter: %s · %d matching tasks among loaded tasks", clearDueFilter: "Clear due filter", noDueMatches: "No loaded tasks match this filter.",
		showMarkdown: "Show Markdown brief", hideMarkdown: "Hide Markdown brief", markdownTitle: "Markdown task brief",
		markdownTruncated: "Showing %d of %d lines; the Markdown brief stops at the 2000-character and 2000-byte limit.",
		markdownHeader:    "# Task #%d: %s", markdownHeaderUntitled: "# Task #%d",
		markdownProject: "Project: %d", markdownDue: "Due: %s", markdownNone: "none",
		markdownDescription: "## Description", markdownComments: "## Comments",
	},
	"ja": {
		tasks: "Vikunjaの自分のタスク", search: "アクセス可能なタスクを検索", noTasks: "この表示にタスクはありません。", back: "戻る", more: "さらに読み込む", missingConfig: "設定 › 拡張機能でVikunjaのインスタンスURLとAPIトークンを設定してください。",
		projects: "プロジェクトを選択", noProjects: "有効なプロジェクトはありません。", create: "タスクを作成", review: "確認", title: "タイトル", description: "説明", due: "期限（RFC3339）",
		complete: "完了にする", comments: "コメント", noComments: "コメントはありません。", user: "Vikunjaユーザー",
		tasksTruncated:         "最初の%d件のタスクだけを表示しています。残りを見るには検索条件を絞ってください。",
		tasksTruncatedEmpty:    "一覧が長すぎるため、一部のタスクは非表示になっています。検索条件を絞ってください。",
		projectsTruncated:      "最初の%d件のプロジェクトだけを表示しています。目的のプロジェクトがない場合はVikunjaを開いてください。",
		projectsTruncatedEmpty: "一覧が長すぎるため、一部のプロジェクトは非表示になっています。Vikunjaで目的のプロジェクトを確認してください。",
		descriptionTruncated:   "説明が長いため、一部を省略しています。",
		commentsTruncated:      "最初の%d件のコメントだけを表示し、残りのコメントは省略しています。",
		dueFilter:              "期限で絞り込む", allDue: "すべて", overdueDue: "期限超過", upcomingDue: "今後7日",
		activeDueFilter: "絞り込み：%s・読み込み済みタスクで%d件一致", clearDueFilter: "期限の絞り込みを解除", noDueMatches: "読み込み済みタスクにこの絞り込みと一致するタスクはありません。",
		showMarkdown: "Markdownタスク概要を表示", hideMarkdown: "Markdownタスク概要を隠す", markdownTitle: "Markdownタスク概要",
		markdownTruncated: "%d/%d行のみエクスポートしました。Markdownの上限は2000文字・2000バイトです。",
		markdownHeader:    "# タスク #%d：%s", markdownHeaderUntitled: "# タスク #%d",
		markdownProject: "プロジェクト：%d", markdownDue: "期限：%s", markdownNone: "なし",
		markdownDescription: "## 説明", markdownComments: "## コメント",
	},
	"zh-Hans": {
		tasks: "我的 Vikunja 任务", search: "搜索可访问的任务", noTasks: "这个视图里没有任务。", back: "返回", more: "加载更多", missingConfig: "先在「设置 › 扩展」中填写 Vikunja 实例地址和 API token。",
		projects: "选择项目", noProjects: "没有可访问的有效项目。", create: "创建任务", review: "预览", title: "标题", description: "描述", due: "截止日期（RFC3339）",
		complete: "标记完成", comments: "评论", noComments: "暂无评论。", user: "Vikunja 用户",
		tasksTruncated:         "仅显示前 %d 条任务；请缩小搜索范围以查看其余任务。",
		tasksTruncatedEmpty:    "列表过长，部分任务已隐藏；请缩小搜索范围。",
		projectsTruncated:      "仅显示前 %d 个项目；如果目标项目不在其中，请在 Vikunja 中查看。",
		projectsTruncatedEmpty: "列表过长，部分项目已隐藏；请在 Vikunja 中查看。",
		descriptionTruncated:   "描述过长，部分内容已省略。",
		commentsTruncated:      "仅显示前 %d 条评论，其余评论已省略。",
		dueFilter:              "按截止日期筛选", allDue: "全部", overdueDue: "已逾期", upcomingDue: "即将到期",
		activeDueFilter: "当前筛选：%s · 当前已加载任务中匹配 %d 条", clearDueFilter: "清除到期筛选", noDueMatches: "当前已加载任务中没有符合此筛选的任务。",
		showMarkdown: "显示 Markdown 任务简报", hideMarkdown: "收起 Markdown 任务简报", markdownTitle: "Markdown 任务简报",
		markdownTruncated: "仅导出 %d/%d 行：Markdown 任务简报上限为 2000 字符与 2000 字节。",
		markdownHeader:    "# 任务 #%d：%s", markdownHeaderUntitled: "# 任务 #%d",
		markdownProject: "项目：%d", markdownDue: "截止日期：%s", markdownNone: "无",
		markdownDescription: "## 描述", markdownComments: "## 评论",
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
