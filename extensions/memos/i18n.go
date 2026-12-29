package main

import "strings"

type texts struct {
	taskInput, taskData, taskLimit, taskChanged                                string
	tagInput, tagData, tagLimit, tagChanged                                    string
	notes, recent, pinned, search, results, noNotes, back, more, missingConfig string
	create, edit, save, pin, unpin, review, content, noContent                 string
	tags, allTags, clearTag, activeTag, noTagNotes, tagEmpty, tagNoMatch       string
}

var locales = map[string]*texts{
	"en": {
		taskInput: errChecklistInput.Error(), taskData: errChecklistData.Error(), taskLimit: errChecklistLimit.Error(), taskChanged: errChecklistChanged.Error(),
		tagInput: errTagInput.Error(), tagData: errTagData.Error(), tagLimit: errTagLimit.Error(), tagChanged: errTagChanged.Error(),
		notes: "Memos notes", recent: "Recent", pinned: "Pinned", search: "Search your notes", results: "%d notes", noNotes: "No notes in this view.", back: "Back", more: "Load more", missingConfig: "Set the Memos instance URL, username and access token in Settings › Extensions first.",
		create: "New private note", edit: "Edit note", save: "Save note", pin: "Pin", unpin: "Unpin", review: "Review", content: "Markdown content", noContent: "No content.",
		tags: "Tags", allTags: "All tags", clearTag: "Clear tag filter", activeTag: "Active tag: #%s · matches: %d", noTagNotes: "No notes match this tag.", tagEmpty: "No tags found in the scanned notes.", tagNoMatch: "No notes match this tag in the scanned pages.",
	},
	"ja": {
		taskInput:   "自分のメモまたはチェックリストの範囲を選び、ページの指定を確認してください。",
		taskData:    "チェックリストが不完全か、別のアカウントのメモが含まれています。",
		taskLimit:   "より短いメモを選ぶか、検索範囲を絞ってください。",
		taskChanged: "メモ、アカウントまたは検索条件が変わりました。もう一度確認してください。",
		tagInput:    "有効なタグとページの指定を確認してください。",
		tagData:     "タグの一覧が不完全か、別のアカウントのメモが含まれています。",
		tagLimit:    "より短いメモ、少ないページ、狭いタグ範囲を選んでください。",
		tagChanged:  "Memosアカウントまたは設定が変わりました。タグをもう一度確認してください。",
		notes:       "Memosノート", recent: "最近", pinned: "ピン留め", search: "自分のノートを検索", results: "%d件のノート", noNotes: "この表示にノートはありません。", back: "戻る", more: "さらに読み込む", missingConfig: "設定 › 拡張機能でMemosインスタンスURL、ユーザー名とアクセストークンを設定してください。",
		create: "新しいプライベートノート", edit: "ノートを編集", save: "ノートを保存", pin: "ピン留め", unpin: "ピン留めを解除", review: "確認", content: "Markdown本文", noContent: "本文はありません。",
		tags: "タグ", allTags: "すべてのタグ", clearTag: "タグの絞り込みを解除", activeTag: "選択中のタグ：#%s・%d件の一致するノート", noTagNotes: "このタグに一致するノートはありません。", tagEmpty: "スキャンしたノートにタグはありません。", tagNoMatch: "スキャンしたノートにこのタグと一致するものはありません。",
	},
	"zh-Hans": {
		taskInput:   "请选择自己的笔记或待办范围，并核对分页条件。",
		taskData:    "待办清单不完整，或笔记不属于当前账号。",
		taskLimit:   "请缩短笔记或缩小待办查询范围。",
		taskChanged: "笔记、账号或查询条件已变化，请重新核对待办。",
		tagInput:    "请选择有效的标签，并核对分页和条数选项。",
		tagData:     "标签列表不完整，或笔记不属于当前账号。",
		tagLimit:    "请缩短笔记、减少页数或缩小标签范围。",
		tagChanged:  "Memos 账号或设置已变化，请重新查看标签。",
		notes:       "Memos 笔记", recent: "最近", pinned: "置顶", search: "搜索自己的笔记", results: "%d 条笔记", noNotes: "这个视图里没有笔记。", back: "返回", more: "加载更多", missingConfig: "先在「设置 › 扩展」中填写 Memos 实例地址、用户名和访问令牌。",
		create: "新建私有笔记", edit: "编辑笔记", save: "保存笔记", pin: "置顶", unpin: "取消置顶", review: "预览", content: "Markdown 内容", noContent: "暂无内容。",
		tags: "标签", allTags: "全部标签", clearTag: "清除标签筛选", activeTag: "当前标签：#%s · %d 条匹配笔记", noTagNotes: "没有匹配这个标签的笔记。", tagEmpty: "扫描到的笔记里没有标签。", tagNoMatch: "扫描到的笔记里没有匹配这个标签的笔记。",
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
