package main

import "strings"

// userCopy contains the validation words added by the hardening pass. Existing
// extension copy remains Chinese as before; initialize hub.locale selects the
// language for these new safety messages.
type userCopy struct {
	configInvalid       string
	configUnsafeText    string
	configTooManyPlaces string
	keyInvalidInit      string
	keyInvalidSettings  string
	settingsInvalid     string
	paramsInvalid       string
	argsInvalid         string
}

var userCopies = map[string]userCopy{
	"zh-Hans": {
		configInvalid:       "常用地点配置读不懂，请检查扩展设置",
		configUnsafeText:    "常用地点设置里有不能显示的控制字符、方向标记或太长的内容",
		configTooManyPlaces: "其他常用地点最多支持 20 条",
		keyInvalidInit:      "高德 Key 格式不对，请重新复制 Web 服务 Key",
		keyInvalidSettings:  "Key 里不该有空格、换行或控制字符，也不会这么长：请从高德控制台重新复制那串 32 位的 Key",
		settingsInvalid:     "设置读不懂",
		paramsInvalid:       "参数读不懂",
		argsInvalid:         "参数里有不能显示的控制字符或方向标记，请删掉后重试",
	},
	"en": {
		configInvalid:       "The saved places configuration could not be read. Check the extension settings.",
		configUnsafeText:    "The saved place settings contain control characters, bidirectional marks, or text that is too long.",
		configTooManyPlaces: "At most 20 additional places are supported.",
		keyInvalidInit:      "The AMap key format is invalid. Copy the Web service key again.",
		keyInvalidSettings:  "The key must not contain spaces, line breaks, or control characters, and it cannot be this long. Copy the 32-character Web service key from the AMap console again.",
		settingsInvalid:     "The settings could not be read.",
		paramsInvalid:       "The request parameters could not be read.",
		argsInvalid:         "The arguments contain control characters or bidirectional marks. Remove them and try again.",
	},
	"ja": {
		configInvalid:       "よく使う場所の設定を読み取れませんでした。拡張機能の設定を確認してください。",
		configUnsafeText:    "よく使う場所の設定に、表示できない制御文字、双方向マーク、または長すぎる内容があります。",
		configTooManyPlaces: "追加できる場所は最大 20 件です。",
		keyInvalidInit:      "AMap のキーの形式が正しくありません。Web サービスキーをコピーし直してください。",
		keyInvalidSettings:  "キーに空白、改行、制御文字は使用できず、長さも不正です。高德コンソールから 32 文字の Web サービスキーをコピーし直してください。",
		settingsInvalid:     "設定を読み取れませんでした。",
		paramsInvalid:       "リクエストパラメータを読み取れませんでした。",
		argsInvalid:         "引数に表示できない制御文字または双方向マークが含まれています。削除してもう一度お試しください。",
	},
}

func normalizeLocale(locale string) string {
	locale = strings.TrimSpace(locale)
	if locale == "" {
		return "zh-Hans"
	}
	lower := strings.ToLower(locale)
	switch {
	case strings.HasPrefix(lower, "zh"):
		return "zh-Hans"
	case strings.HasPrefix(lower, "ja"):
		return "ja"
	case strings.HasPrefix(lower, "en"):
		return "en"
	default:
		return "en"
	}
}

func copyFor(locale string) userCopy {
	return userCopies[normalizeLocale(locale)]
}
