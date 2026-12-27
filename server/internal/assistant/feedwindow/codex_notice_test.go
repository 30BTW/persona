package feedwindow

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
)

func TestIsCodexRouteFeed(t *testing.T) {
	for _, lang := range i18n.Langs {
		text := i18n.T(lang, CodexRouteNoticeKey)
		for _, tc := range []struct {
			name, id, kind, ref string
			body                map[string]string
			want                bool
		}{
			{"stored per to-do", "feed_codex_effort_01", "notice", "todo_1", map[string]string{"text": "an older wording"}, true},
			{"stored notice", "feed_1", "notice", "todo_1", map[string]string{"text": text}, true},
			{"stored progress report", "feed_1", "report", "todo_1", map[string]string{"kind": "progress", "text": text}, true},
			{"another notice", "feed_1", "notice", "todo_1", map[string]string{"text": "Moved to another computer."}, false},
			{"a real report", "feed_1", "report", "todo_1", map[string]string{"kind": "done", "text": text}, false},
			{"a message quoting it", "feed_1", "message", "todo_1", map[string]string{"text": text}, false},
		} {
			body, _ := json.Marshal(tc.body)
			if got := IsCodexRouteFeed(tc.id, tc.kind, tc.ref, body); got != tc.want {
				t.Errorf("%s, %s: got %v, want %v", lang, tc.name, got, tc.want)
			}
		}
	}
}
