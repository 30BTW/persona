package main

import (
	"fmt"
	"strings"
)

// uiCopy holds the trilingual strings introduced by this hardening pass.
// The extension's pre-existing calendar copy is Chinese-first; every newly
// added user-facing string is provided in English, Simplified Chinese and
// Japanese. Unknown locales fall back to Simplified Chinese to preserve the
// extension's default presentation.
var uiCopy = map[string]map[string]string{
	"en": {
		"recurring_limit": "Showing the first %d monthly subscriptions; manage the rest through the API or remove older rules.",
	},
	"zh-hans": {
		"recurring_limit": "仅展示前 %d 条周期订阅，更多规则可通过接口管理或删除较早规则。",
	},
	"ja": {
		"recurring_limit": "月次購読は最初の %d 件のみ表示しています。残りは API で管理するか古いルールを削除してください。",
	},
}

func uiText(locale, key string, args ...any) string {
	norm := strings.ToLower(strings.TrimSpace(locale))
	table, ok := uiCopy[norm]
	if !ok {
		// Accept language-region forms such as en-US, JA-JP or zh-Hans-CN.
		if i := strings.IndexAny(norm, "-_"); i > 0 {
			table, ok = uiCopy[norm[:i]]
		}
	}
	if !ok {
		table = uiCopy["zh-hans"]
	}
	tmpl, ok := table[key]
	if !ok {
		tmpl = uiCopy["en"][key]
	}
	return fmt.Sprintf(tmpl, args...)
}
