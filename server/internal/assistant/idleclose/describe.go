package idleclose

import (
	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

// What persona_settings says about this package's settings, and their defaults.
func init() {
	describe.Setting("", modapi.Setting{Key: "assistant.idle_close_hours", Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.Default, "assistant-settings_tool.title_idle_close_hours"),
		About: "Hours an idle Persona-started Agent waits before closing automatically (0 turns idle close off, default 12).",
		Value: "integer 0 to 8760",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "int:12",
	}})
	describe.Setting("title_done_close_minutes", modapi.Setting{Key: "assistant.done_close_minutes", Meta: &modapi.SettingMeta{
		Title: "Stop completed Agents after",
		About: "How many quiet minutes a done or idle Agent with explicit completed work evidence may wait before " +
			"Persona closes its terminal; the transcript and conversation stay available. Waiting on the owner, " +
			"running work, unresolved cards and open responsible to-dos still protect it. 0 turns this completed-tier " +
			"close off; the default is 30 minutes. Changes apply to the next idle-close evaluation",
		Value: "a whole number of minutes from 0 to 525600 (default 30; 0 disables this tier)",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "int:30",
	}})
	describe.Setting("title_close_ended_terminals", modapi.Setting{Key: "assistant.close_ended_terminals", Meta: &modapi.SettingMeta{
		Title: "Close an Agent's terminal when it ends",
		About: "off (the default): an Agent's terminal tab stays open after it stops, with the shell it ran in, until the user " +
			"closes it. on: when an Agent Persona started ends, Persona closes the tab it opened for it, the way Archive and " +
			"close does: when its task is done or cancelled (an idle Agent), when it is stopped for being idle or completed " +
			"(idle_close_hours / done_close_minutes), " +
			"and when it quits by itself or is told to (/exit). " +
			"Never closed: a busy Agent (working, waiting for an answer, background work, subagents or workflows running, a " +
			"/loop, queued messages, a server it runs), one the user stopped with Stop, and " +
			"terminals Persona did not open. The conversation is kept and can be resumed in a new tab. Applies from the next " +
			"Agent that ends",
		Value: "true or false",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "bool:false",
	}})
}
