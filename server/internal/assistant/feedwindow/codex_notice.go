package feedwindow

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
)

// CodexRouteNoticeKey is the i18n key for the Codex effort terminal fallback notice.
const CodexRouteNoticeKey = "assistant-tasks.codex_effort_terminal"

// codexRouteFeedPrefix starts the feed ID of the notices earlier hubs stored, one per conversation and to-do.
const codexRouteFeedPrefix = "feed_codex_effort_"

// IsCodexRouteFeed reports whether a stored feed item is a Codex terminal fallback notice an earlier hub wrote, as a
// notice or as a progress report. The hub no longer writes any, and conversations leave the stored ones out.
func IsCodexRouteFeed(id, kind, ref string, body json.RawMessage) bool {
	if kind == "notice" && strings.HasPrefix(id, codexRouteFeedPrefix) {
		return true
	}
	var stored struct {
		Kind string `json:"kind"`
		Text string `json:"text"`
	}
	if ref == "" || kind != "notice" && kind != "report" || json.Unmarshal(body, &stored) != nil {
		return false
	}
	return (kind == "notice" || stored.Kind == "progress") && IsCodexRouteNoticeText(stored.Text)
}

// IsCodexRouteNoticeText reports whether text matches the hub's Codex terminal
// fallback notice in any supported language.
func IsCodexRouteNoticeText(text string) bool {
	trimmed := strings.TrimSpace(text)
	return slices.ContainsFunc(i18n.Langs, func(lang i18n.Lang) bool {
		return trimmed == i18n.T(lang, CodexRouteNoticeKey)
	})
}
