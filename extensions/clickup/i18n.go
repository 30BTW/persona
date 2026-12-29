package main

import "strings"

type texts struct {
	tasks, noTasks, teams, spaces, lists, create, back, more, missingConfig, limited string
	name, description, status, open, review, update, list, due                       string
	dueFilter, allDue, overdueDue, upcomingDue                                       string
	activeDueFilter, clearDueFilter, noDueMatches, noDueMatchesMorePages             string
	filteredTruncated                                                                string
	showMarkdown, hideMarkdown, markdownTitle, markdownTruncated                     string
	markdownHeader, markdownHeaderUntitled                                           string
	markdownStatus, markdownDue, markdownList, markdownDescription, markdownNone     string
}

var locales = map[string]*texts{
	"en": {
		tasks: "My ClickUp tasks", noTasks: "No assigned open tasks in this workspace.", teams: "Workspaces", spaces: "Spaces", lists: "Lists", create: "Create task", back: "Back", more: "Load more", missingConfig: "Set the ClickUp personal API key in Settings › Extensions first.", limited: "List limit reached; any remaining items are not shown.",
		name: "Title", description: "Description", status: "Status", open: "Open in ClickUp", review: "Review", update: "Update status", list: "List", due: "Due",
		dueFilter: "Filter by due date", allDue: "All", overdueDue: "Overdue", upcomingDue: "Upcoming",
		activeDueFilter: "Due filter: %s · %d matching tasks among loaded tasks", clearDueFilter: "Clear due filter",
		noDueMatches: "No loaded tasks match this filter.", noDueMatchesMorePages: "No loaded tasks match this filter; more tasks may exist on the server. Load more or clear the filter.",
		filteredTruncated: "Only the first %d loaded tasks are checked; narrow the filter or load more to check any remaining tasks.",
		showMarkdown:      "Show Markdown brief", hideMarkdown: "Hide Markdown brief", markdownTitle: "Markdown task brief",
		markdownTruncated: "Showing %d of %d lines; the Markdown brief stops at the 2000-character and 2000-byte limit.",
		markdownHeader:    "# Task %s: %s", markdownHeaderUntitled: "# Task %s",
		markdownStatus: "Status: %s", markdownDue: "Due date: %s", markdownList: "List: %s",
		markdownDescription: "## Description", markdownNone: "none",
	},
	"ja": {
		tasks: "ClickUpの自分のタスク", noTasks: "このワークスペースに自分の未完了タスクはありません。", teams: "ワークスペース", spaces: "スペース", lists: "リスト", create: "タスクを作成", back: "戻る", more: "さらに読み込む", missingConfig: "設定 › 拡張機能でClickUp個人APIキーを設定してください。", limited: "表示上限に達したため、残りの項目は表示されていません。",
		name: "タイトル", description: "説明", status: "ステータス", open: "ClickUpで開く", review: "確認", update: "ステータスを更新", list: "リスト", due: "期限",
		dueFilter: "期限で絞り込む", allDue: "すべて", overdueDue: "期限超過", upcomingDue: "今後7日",
		activeDueFilter: "絞り込み：%s・読み込み済みタスクで%d件一致", clearDueFilter: "期限の絞り込みを解除",
		noDueMatches: "読み込み済みタスクにこの絞り込みと一致するタスクはありません。", noDueMatchesMorePages: "読み込み済みタスクに一致するものはありません。サーバーに未読み込みのページがある可能性があります。さらに読み込むか絞り込みを解除してください。",
		filteredTruncated: "読み込み済みタスクの先頭%d件までを確認しています。絞り込みを狭めるか、さらに読み込んで残りを確認してください。",
		showMarkdown:      "Markdownタスク概要を表示", hideMarkdown: "Markdownタスク概要を隠す", markdownTitle: "Markdownタスク概要",
		markdownTruncated: "%d/%d行のみエクスポートしました。Markdownの上限は2000文字・2000バイトです。",
		markdownHeader:    "# タスク#%s：%s", markdownHeaderUntitled: "# タスク#%s",
		markdownStatus: "ステータス：%s", markdownDue: "期限：%s", markdownList: "リスト：%s",
		markdownDescription: "## 説明", markdownNone: "なし",
	},
	"zh-Hans": {
		tasks: "我的 ClickUp 任务", noTasks: "这个工作区里没有分配给你的未完成任务。", teams: "工作区", spaces: "空间", lists: "列表", create: "创建任务", back: "返回", more: "加载更多", missingConfig: "先在「设置 › 扩展」中填写 ClickUp 个人 API key。", limited: "已达列表上限，其余项目未显示。",
		name: "标题", description: "描述", status: "状态", open: "在 ClickUp 中打开", review: "预览", update: "更新状态", list: "列表", due: "截止",
		dueFilter: "按截止日期筛选", allDue: "全部", overdueDue: "已逾期", upcomingDue: "即将到期",
		activeDueFilter: "当前筛选：%s · 当前已加载任务中匹配 %d 条", clearDueFilter: "清除到期筛选",
		noDueMatches: "当前已加载任务中没有符合此筛选的任务。", noDueMatchesMorePages: "当前已加载任务中没有符合此筛选的任务；服务端可能还有未加载的页面，可加载更多或清除筛选。",
		filteredTruncated: "当前已加载任务中仅检查前 %d 条；请缩小筛选范围或加载更多以检查其余任务。",
		showMarkdown:      "显示 Markdown 任务简报", hideMarkdown: "收起 Markdown 任务简报", markdownTitle: "Markdown 任务简报",
		markdownTruncated: "仅导出 %d/%d 行：Markdown 任务简报上限为 2000 字符与 2000 字节。",
		markdownHeader:    "# 任务 %s：%s", markdownHeaderUntitled: "# 任务 %s",
		markdownStatus: "状态：%s", markdownDue: "截止日期：%s", markdownList: "列表：%s",
		markdownDescription: "## 描述", markdownNone: "无",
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
