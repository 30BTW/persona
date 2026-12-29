package main

import "strings"

// Page chrome follows the hub locale (zh-Hans, en, ja). An empty or unknown locale
// is zh-Hans, matching the hub's default. The article itself stays English.

type texts struct {
	title                           string
	modeTranslation, modeVocabulary string
	current, saved, save, close     string
	wordsTitle, savedTitle          string
	times, savedCount               string
	more, less                      string
	failed, failedBare              string
	attribution, reading            string
	intro                           string

	customTitle, customLabel, customPlaceholder string
	customSubmit, customRestore, customActive   string
	customTruncated                             string
	noticeCustomEmpty, noticeCustomTooLong      string
	noticeSaveFailed                            string

	filterAll, filterLearning, filterMastered string
	searchLabel, searchPlaceholder            string
	searchButton, clearSearch                 string
	matchingCount, vocabShown                 string
	emptyTitle, emptyDetail                   string
	statusLearning, statusMastered            string
	markMastered, markLearning, removeWord    string
	showCSV, hideCSV, csvHint, csvTruncated   string
}

var locales = map[string]*texts{
	"zh-Hans": {
		title: "英文阅读", modeTranslation: "翻译模式", modeVocabulary: "生词模式",
		current: "当前", saved: "已记下", save: "记下这个词", close: "收起",
		wordsTitle: "生词", savedTitle: "已记的词",
		times: "出现 %d 次", savedCount: "已记下 %d",
		more: "再显示一段", less: "收起新增的一段",
		failed: "这一段暂时没翻译出来，过一会儿再打开试试（原因：%s）", failedBare: "这一段暂时没翻译出来，过一会儿再打开试试",
		attribution: "释义来自 ECDICT（MIT，Linwei）。", reading: "正文",
		intro: "用一篇英文短文练阅读。「翻译模式」在每段原文下面附上中文；「生词模式」列出文中较难的词，点一个看意思，有用就记下来。记下的词会一直留着。也可以粘贴自己的英文短文来读；记下的词可以搜索、筛选、标记已掌握，还能导出 CSV。",

		customTitle: "自己的文章", customLabel: "粘贴英文短文",
		customPlaceholder: "把英文短文粘贴到这里，最多 8000 个字符",
		customSubmit:      "阅读这篇文章", customRestore: "恢复示例短文", customActive: "正在读你粘贴的文章。",
		customTruncated:   "文章较长，只显示前 40 段。",
		noticeCustomEmpty: "请先粘贴一段英文短文。", noticeCustomTooLong: "文章太长了，请控制在 8000 个字符以内。",
		noticeSaveFailed: "刚才没有保存成功，请再试一次。",

		filterAll: "全部", filterLearning: "学习中", filterMastered: "已掌握",
		searchLabel: "搜索生词", searchPlaceholder: "输入英文或释义",
		searchButton: "搜索", clearSearch: "清除搜索",
		matchingCount: "匹配 %d 个词（共 %d 个）", vocabShown: "只显示前 %d 个，可用搜索缩小范围。",
		emptyTitle: "没有匹配的生词", emptyDetail: "换个关键词或筛选试试。",
		statusLearning: "学习中", statusMastered: "已掌握",
		markMastered: "标为已掌握", markLearning: "移回学习中", removeWord: "移出生词本",
		showCSV: "显示 CSV 词表", hideCSV: "收起 CSV 词表",
		csvHint: "复制下面的 CSV，可导入 Anki、Excel 或 Notion。", csvTruncated: "生词太多，CSV 只包含前一部分。",
	},
	"en": {
		title: "English reading", modeTranslation: "Translation", modeVocabulary: "Vocabulary",
		current: "On", saved: "Saved", save: "Save word", close: "Close",
		wordsTitle: "Words", savedTitle: "Saved words",
		times: "%d times", savedCount: "Saved %d",
		more: "Show another paragraph", less: "Hide the extra paragraph",
		failed: "This paragraph could not be translated right now. Try opening the page again later (reason: %s).", failedBare: "This paragraph could not be translated right now. Try opening the page again later.",
		attribution: "Glosses from ECDICT (MIT), Linwei.", reading: "Article",
		intro: "Practise reading with a short English article. Translation puts a translation under each paragraph; Vocabulary lists the harder words: tap one to see its meaning and keep the useful ones. You can also paste your own English passage, and saved words can be searched, filtered, marked as mastered and exported as CSV.",

		customTitle: "Your own passage", customLabel: "Paste an English passage",
		customPlaceholder: "Paste an English passage here, up to 8000 characters",
		customSubmit:      "Read this passage", customRestore: "Restore the sample article", customActive: "Reading your pasted passage.",
		customTruncated:   "This passage is long, so only the first 40 paragraphs are shown.",
		noticeCustomEmpty: "Paste an English passage first.", noticeCustomTooLong: "This passage is too long. Keep it within 8000 characters.",
		noticeSaveFailed: "That did not save. Please try again.",

		filterAll: "All", filterLearning: "Learning", filterMastered: "Mastered",
		searchLabel: "Search saved words", searchPlaceholder: "Type a word or meaning",
		searchButton: "Search", clearSearch: "Clear search",
		matchingCount: "%d of %d matching", vocabShown: "Showing the first %d; search to narrow the list.",
		emptyTitle: "No matching saved words", emptyDetail: "Try another keyword or filter.",
		statusLearning: "Learning", statusMastered: "Mastered",
		markMastered: "Mark as mastered", markLearning: "Move back to learning", removeWord: "Remove from saved words",
		showCSV: "Show CSV list", hideCSV: "Hide CSV list",
		csvHint: "Copy the CSV below to import it into Anki, Excel or Notion.", csvTruncated: "There are many saved words, so the CSV includes only the first part.",
	},
	"ja": {
		title: "英文リーディング", modeTranslation: "翻訳モード", modeVocabulary: "単語モード",
		current: "選択中", saved: "記録済み", save: "この単語を覚える", close: "閉じる",
		wordsTitle: "単語", savedTitle: "記録した単語",
		times: "%d回", savedCount: "記録%d",
		more: "もう一段表示", less: "追加の段を隠す",
		failed: "この段落は今は翻訳できませんでした。しばらくしてからもう一度開いてください（理由：%s）。", failedBare: "この段落は今は翻訳できませんでした。しばらくしてからもう一度開いてください。",
		attribution: "語義はECDICT（MIT、Linwei）によります。", reading: "本文",
		intro: "短い英文で読む練習をします。「翻訳モード」は各段落の下に訳を付けます。「単語モード」は難しめの単語を並べます。タップすると意味が見られ、役に立つ単語は記録できます。自分の英文を貼り付けて読むこともでき、記録した単語は検索・絞り込み・習得済みの印付け・CSV書き出しができます。",

		customTitle: "自分の文章", customLabel: "英文を貼り付け",
		customPlaceholder: "英文の文章をここに貼り付け（最大8000文字）",
		customSubmit:      "この文章を読む", customRestore: "サンプル記事に戻す", customActive: "貼り付けた文章を読んでいます。",
		customTruncated:   "文章が長いため、最初の40段だけを表示しています。",
		noticeCustomEmpty: "先に英文を貼り付けてください。", noticeCustomTooLong: "文章が長すぎます。8000文字以内にしてください。",
		noticeSaveFailed: "保存できませんでした。もう一度お試しください。",

		filterAll: "すべて", filterLearning: "学習中", filterMastered: "習得済み",
		searchLabel: "単語を検索", searchPlaceholder: "単語や意味を入力",
		searchButton: "検索", clearSearch: "検索を消す",
		matchingCount: "%d件一致（全%d件）", vocabShown: "先頭の%d件だけを表示しています。検索で絞り込めます。",
		emptyTitle: "一致する単語はありません", emptyDetail: "別のキーワードや絞り込みを試してください。",
		statusLearning: "学習中", statusMastered: "習得済み",
		markMastered: "習得済みにする", markLearning: "学習中に戻す", removeWord: "単語帳から削除",
		showCSV: "CSVリストを表示", hideCSV: "CSVリストを隠す",
		csvHint: "下のCSVをコピーしてAnki・Excel・Notionに取り込めます。", csvTruncated: "単語が多いため、CSVには先頭の一部だけが含まれます。",
	},
}

func textsFor(locale string) *texts {
	loc := strings.ToLower(strings.TrimSpace(locale))
	switch {
	case strings.HasPrefix(loc, "en"):
		return locales["en"]
	case strings.HasPrefix(loc, "ja"):
		return locales["ja"]
	default:
		return locales["zh-Hans"]
	}
}
