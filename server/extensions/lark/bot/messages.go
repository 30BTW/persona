package bot

// Local strings the plugin itself shows. Host-generated text (press results) already arrives in the
// owner's language; these cover local rejections before the host is consulted.
var messages = map[string]map[string]string{
	"en": {
		"owner_only":       "Only the paired owner can use these buttons.",
		"invalid_callback": "This button is no longer valid.",
		"press_failed":     "The action could not be delivered.",
		"press_check_app":  "The result is taking longer; please check the Persona App for the outcome.",
		"chat_not_allowed": "Buttons only work in your private chat or an enabled group.",
		"card_ended":       "This question has ended.",
	},
	"zh-Hans": {
		"owner_only":       "只有配对的主人可以使用这些按钮。",
		"invalid_callback": "这个按钮已失效。",
		"press_failed":     "操作未能送达。",
		"press_check_app":  "处理结果较慢，请在 Persona App 中查看最终结果。",
		"chat_not_allowed": "按钮仅可在主人私聊或已启用的群里使用。",
		"card_ended":       "该问题已结束。",
	},
	"ja": {
		"owner_only":       "このボタンを使えるのはペアリングされた所有者だけです。",
		"invalid_callback": "このボタンは無効です。",
		"press_failed":     "操作を送信できませんでした。",
		"press_check_app":  "結果の確認に時間がかかっています。Persona App で結果をご確認ください。",
		"chat_not_allowed": "ボタンは所有者のチャットまたは有効なグループでのみ使用できます。",
		"card_ended":       "この質問は終了しました。",
	},
}

func (s *Service) message(key string) string {
	lang := s.cfg.lang
	if lang == "" {
		lang = "en"
	}
	if table, ok := messages[lang]; ok {
		if text, ok := table[key]; ok && text != "" {
			return text
		}
	}
	return messages["en"][key]
}
