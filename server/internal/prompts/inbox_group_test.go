package prompts

import (
	"strings"
	"testing"
)

func TestInboxGroupPrefersMatchingOpenChatEvents(t *testing.T) {
	for _, tc := range []struct {
		name, language        string
		alert, followup, open string
	}{
		{"zh-Hans", "", "同一监控告警群连续重复报同一告警", "连续追问、补充同一问题", "已有的对应未处理事件"},
		{"en", "English", "repeated notifications of the same alert in a monitoring chat", "consecutive questions and updates on one issue", "matching open event"},
		{"ja", "日本語", "同じ監視グループで同じアラートが続く", "単一の障害を扱うオンコール・調査グループで追加の質問や情報", "該当する未処理案件"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, line := range strings.Split(RenderInboxGroup(InboxGroup{Language: tc.language}), "\n") {
				if strings.Contains(line, tc.alert) && strings.Contains(line, tc.followup) && strings.Contains(line, tc.open) {
					return
				}
			}
			t.Fatal("expected one rule assigning duplicate alerts and same-issue follow-ups to a matching open event")
		})
	}
}
