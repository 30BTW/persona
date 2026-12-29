package main

import "strings"

type texts struct {
	incomplete                                                                                           string
	today, overdue, upcoming, all, search, tasks, projects, create, edit, complete                       string
	back, open, detail, description, noTasks, missingToken, project, section, labels                     string
	due, priority, recurring, confirm, created, updated, completed, newTask, titleOptional, more, review string
	labelFilter, allLabels, activeLabel, clearLabel, noLabelTasks, listTruncated                         string
	showMarkdown, hideMarkdown, markdownTitle, markdownTruncated                                         string
	markdownHeading, markdownHeadingLabel                                                                string
	markdownTask, markdownDue, markdownDueRecurring, markdownProject, markdownSection, markdownLabels    string
}

var locales = map[string]*texts{
	"en": {
		incomplete: "Incomplete results. The page limit was reached and more tasks may match.",
		today:      "Today", overdue: "Overdue", upcoming: "Next 7 days", all: "All tasks", search: "Search tasks",
		tasks: "%d tasks", projects: "Projects", create: "New task", edit: "Edit task", complete: "Complete",
		back: "Back", open: "Open in Todoist", detail: "Task", description: "Description", noTasks: "No tasks here.",
		missingToken: "Add your Todoist API token in Settings › Extensions first.", project: "Project", section: "Section", labels: "Labels",
		due: "Due", priority: "Priority (1 highest)", recurring: "Recurring", confirm: "Confirm create", created: "Created", updated: "Updated", completed: "Completed", newTask: "Create", titleOptional: "Title (optional)", more: "Load more", review: "Review and create",
		labelFilter: "Filter by label", allLabels: "All labels", activeLabel: "Label: %s · %d matching loaded tasks", clearLabel: "Clear label filter", noLabelTasks: "No loaded tasks match this label.", listTruncated: "Only the first %d loaded tasks are shown; narrow the view to see the rest.",
		showMarkdown: "Show Markdown checklist", hideMarkdown: "Hide Markdown checklist", markdownTitle: "Markdown checklist", markdownTruncated: "Exported %d of %d tasks; the Markdown export stops at the 2000-character and 2000-byte limit.",
		markdownHeading: "# Todoist tasks: %s", markdownHeadingLabel: "# Todoist tasks: %s · label: %s",
		markdownTask: "Task", markdownDue: "due: %s", markdownDueRecurring: "due: %s (recurring)",
		markdownProject: "project: %s", markdownSection: "section: %s", markdownLabels: "labels: %s",
	},
	"ja": {
		incomplete: "ページ数の上限に達しました。ほかにも該当するタスクがある可能性があります。",
		today:      "今日", overdue: "期限切れ", upcoming: "今後7日間", all: "すべてのタスク", search: "タスクを検索",
		tasks: "%d件のタスク", projects: "プロジェクト", create: "新しいタスク", edit: "タスクを編集", complete: "完了",
		back: "戻る", open: "Todoistで開く", detail: "タスク", description: "説明", noTasks: "タスクはありません。",
		missingToken: "設定 › 拡張機能でTodoist APIトークンを追加してください。", project: "プロジェクト", section: "セクション", labels: "ラベル",
		due: "期限", priority: "優先度（1が最高）", recurring: "繰り返し", confirm: "作成を確認", created: "作成", updated: "更新", completed: "完了", newTask: "作成", titleOptional: "タイトル（任意）", more: "さらに読み込む", review: "確認して作成",
		labelFilter: "ラベルで絞り込む", allLabels: "すべてのラベル", activeLabel: "ラベル：%s・読み込み済みタスクで%d件一致", clearLabel: "ラベルの絞り込みを解除", noLabelTasks: "読み込み済みタスクにはこのラベルに一致するものはありません。", listTruncated: "読み込み済みタスクの先頭%d件のみ表示しています。絞り込むと残りを確認できます。",
		showMarkdown: "Markdownチェックリストを表示", hideMarkdown: "Markdownチェックリストを隠す", markdownTitle: "Markdownチェックリスト", markdownTruncated: "タスクを%d/%d件エクスポートしました。Markdownの上限は2000文字・2000バイトです。",
		markdownHeading: "# Todoistタスク：%s", markdownHeadingLabel: "# Todoistタスク：%s・ラベル：%s",
		markdownTask: "タスク", markdownDue: "期限：%s", markdownDueRecurring: "期限：%s（繰り返し）",
		markdownProject: "プロジェクト：%s", markdownSection: "セクション：%s", markdownLabels: "ラベル：%s",
	},
	"zh-Hans": {
		incomplete: "已达到分页上限，可能还有符合条件的任务。",
		today:      "今天", overdue: "已逾期", upcoming: "近七天", all: "全部任务", search: "搜索任务",
		tasks: "%d 项任务", projects: "项目", create: "新建任务", edit: "编辑任务", complete: "完成",
		back: "返回", open: "在 Todoist 中打开", detail: "任务", description: "描述", noTasks: "这里没有任务。",
		missingToken: "先在「设置 › 扩展」中填写 Todoist API Token。", project: "项目", section: "分区", labels: "标签",
		due: "截止", priority: "优先级（1 最高）", recurring: "循环", confirm: "确认创建", created: "已创建", updated: "已修改", completed: "已完成", newTask: "创建", titleOptional: "标题（可选）", more: "加载更多", review: "复核并创建",
		labelFilter: "按标签筛选", allLabels: "全部标签", activeLabel: "当前标签：%s · 已加载任务中匹配 %d 项", clearLabel: "清除标签筛选", noLabelTasks: "已加载任务中没有符合这个标签的任务。", listTruncated: "仅显示已加载任务中的前 %d 项；可缩小范围查看其余内容。",
		showMarkdown: "显示 Markdown 清单", hideMarkdown: "收起 Markdown 清单", markdownTitle: "Markdown 清单", markdownTruncated: "已导出 %d/%d 条任务：Markdown 导出上限为 2000 字符与 2000 字节。",
		markdownHeading: "# Todoist 任务：%s", markdownHeadingLabel: "# Todoist 任务：%s · 标签：%s",
		markdownTask: "任务", markdownDue: "截止：%s", markdownDueRecurring: "截止：%s（循环）",
		markdownProject: "项目：%s", markdownSection: "分区：%s", markdownLabels: "标签：%s",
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
