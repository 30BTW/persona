package taskapp

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/i18n"
)

// CodexRouteNoticeKey is the i18n key for the Codex effort terminal fallback notice.
const CodexRouteNoticeKey = feedwindow.CodexRouteNoticeKey

// DropCodexRouteNote is a task's reason line without the terminal fallback note, in any language, as
// placement.AppendWhyNote added it: the note tells of one attempt's route, and the next may take another.
func DropCodexRouteNote(why string) string {
	for _, lang := range i18n.Langs {
		note := "(" + i18n.T(lang, CodexRouteNoticeKey) + ")"
		why = strings.ReplaceAll(strings.ReplaceAll(why, " "+note, ""), note, "")
	}
	return strings.TrimSpace(why)
}

// IsCodexRouteProgress reports whether a progress record with kind and text is a
// legacy Codex terminal fallback notice previously stored in Supervision.Progress.
func IsCodexRouteProgress(kind, text string) bool {
	return kind == "progress" && feedwindow.IsCodexRouteNoticeText(text)
}
