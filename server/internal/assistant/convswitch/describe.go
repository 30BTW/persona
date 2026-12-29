package convswitch

import (
	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// What persona_settings says about this package's settings, and their defaults.
func init() {
	describe.Setting("title_follow_defaults_across_agents", modapi.Setting{Key: "assistant.follow_defaults_across_agents", Meta: &modapi.SettingMeta{
		Title: "Hand conversations off when the defaults move to another kind of agent",
		About: "off (the default): a conversation that follows the defaults keeps its own agent when they move to another kind of " +
			"agent (Claude Code and Codex, say). on: it is handed off to the defaults' launcher on its next message, through the " +
			"conversation switch, with that message as the new agent's first turn. It never interrupts a turn, a queue or another " +
			"switch; a handoff that fails waits 30 minutes before the same launcher is tried again. Applies from each " +
			"conversation's next message",
		Value: "true or false",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "bool:false",
	}})
	describe.Setting("title_switch_reference_handoff", modapi.Setting{Key: "assistant.switch_reference_handoff", Meta: &modapi.SettingMeta{
		Title: "Lightweight handoff when switching",
		About: "When switching tools, computers or accounts without an explicit handoff choice, use recent conversation turns, open to-dos, workflow instructions and links to previous sessions. Skip saved summaries and summary generation. Turn off to restore the usual handoff without losing history.",
		Value: "true or false (default false)",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "bool:false",
	}})
}
