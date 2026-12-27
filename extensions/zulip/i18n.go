package main

import "strings"

type texts struct {
	inbox, streams, streamsTruncated, noStreams, topics, topicsTruncated, noTopics, emptyTopic, latest, messages, messagesTruncated, noMessages, historyLimit, more, back, missingConfig string
}

var locales = map[string]*texts{
	"en": {
		inbox: "Zulip unread", streams: "Subscribed streams", streamsTruncated: "Showing the first %d streams.", noStreams: "No accessible streams.", topics: "Topics", topicsTruncated: "Showing the first %d topics.", noTopics: "No topics in this stream.", emptyTopic: "(no topic)", latest: "Latest message ID: %d", messages: "Messages", messagesTruncated: "Showing the first %d messages.", noMessages: "No messages in this topic.", historyLimit: "Older messages are not shown after the page limit.", more: "Older messages", back: "Back", missingConfig: "Set the Zulip instance URL, API email and API key in Settings › Extensions first.",
	},
	"ja": {
		inbox: "Zulip 未読", streams: "購読中のストリーム", streamsTruncated: "先頭の %d 件のストリームを表示しています。", noStreams: "アクセス可能なストリームはありません。", topics: "トピック", topicsTruncated: "先頭の %d 件のトピックを表示しています。", noTopics: "このストリームにトピックはありません。", emptyTopic: "（トピックなし）", latest: "最新メッセージ ID: %d", messages: "メッセージ", messagesTruncated: "先頭の %d 件のメッセージを表示しています。", noMessages: "このトピックにメッセージはありません。", historyLimit: "ページ上限に達したため、古いメッセージは表示しません。", more: "過去のメッセージ", back: "戻る", missingConfig: "設定 › 拡張機能で Zulip のインスタンス URL、API メール、API キーを設定してください。",
	},
	"zh-Hans": {
		inbox: "Zulip 未读话题", streams: "已订阅频道", streamsTruncated: "仅显示前 %d 个频道。", noStreams: "没有可访问的频道。", topics: "话题", topicsTruncated: "仅显示前 %d 个话题。", noTopics: "这个频道没有话题。", emptyTopic: "（无话题）", latest: "最新消息 ID：%d", messages: "消息", messagesTruncated: "仅显示前 %d 条消息。", noMessages: "这个话题没有消息。", historyLimit: "已达到翻页上限，不再显示更早消息。", more: "更早的消息", back: "返回", missingConfig: "先在「设置 › 扩展」中填写 Zulip 实例地址、API 邮箱和 API key。",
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
