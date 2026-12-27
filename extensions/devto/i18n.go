package main

import "strings"

type texts struct {
	articles, recent, search, results, read, back, open, summary, comments, noArticles, more string
	listTruncated, listTruncatedEmpty                                                        string
}

var locales = map[string]*texts{
	"en":      {articles: "DEV articles", recent: "Recent", search: "Search articles", results: "%d articles", read: "Read", back: "Back", open: "Open article", summary: "Summary", comments: "Comments", noArticles: "No articles match your interests.", more: "Load more", listTruncated: "Only the first %d articles are shown. Search or narrow the filters to see the rest.", listTruncatedEmpty: "More articles exist beyond the display limit, but none are visible here. Search or narrow the filters."},
	"ja":      {articles: "DEV 記事", recent: "新着", search: "記事を検索", results: "%d 件", read: "読む", back: "戻る", open: "記事を開く", summary: "概要", comments: "コメント", noArticles: "条件に合う記事はありません。", more: "さらに読み込む", listTruncated: "最初の %d 件のみ表示しています。残りは検索や絞り込みでご確認ください。", listTruncatedEmpty: "表示上限を超える記事がありますが、ここには表示できません。検索や絞り込みでご確認ください。"},
	"zh-Hans": {articles: "DEV 技术文章", recent: "最新", search: "搜索文章", results: "%d 篇", read: "阅读", back: "返回", open: "打开原文", summary: "摘要", comments: "评论", noArticles: "没有符合你关注条件的文章。", more: "加载更多", listTruncated: "仅显示前 %d 篇；请搜索或缩小筛选范围查看其余内容。", listTruncatedEmpty: "还有超出显示上限的文章，但当前无法展示；请搜索或缩小筛选范围。"},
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
