package models

import (
	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// What persona_settings says about this package's settings, and their defaults.
func init() {
	describe.Setting("title_limit_fallbacks", modapi.Setting{Key: "assistant.limit_fallbacks", Meta: &modapi.SettingMeta{
		Title: "Backup launchers for a usage limit",
		About: "[] (the default): a conversation a subscription's usage limit stops waits for the reset, and the main chat, the " +
			"leaders and the background supervisor are continued a minute after it, as before. A list of the assistant's " +
			"launchers, first choice first: when the limit stops the main chat, a leader, the background supervisor or a " +
			"side chat answering the owner, and it resets 10 minutes or more later, the conversation moves to the first " +
			"listed launcher it is not on that is not itself failing (launcher health) and that its role can run on, with " +
			"the usual summary of what went before, and goes on with the work there; a minute after the reset it moves " +
			"back to the launcher it was on, unless someone switched it meanwhile. Coding Agents and spaces are never " +
			"moved; a backup that meets its own limit waits for its reset. Once moved, a conversation keeps the launcher " +
			"and model it was moved to, as after any switch: a later change of the main chat's model setting applies to " +
			"the next new main chat, and the chat's own model menu still changes it",
		Value: "a JSON list of launcher names from this setting's get, at most 8; [] turns it off",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "empty:list",
	}})
	describe.Setting("title_machine_fallbacks", modapi.Setting{Key: "assistant.machine_fallbacks", Meta: &modapi.SettingMeta{
		Title: "Backup computers when offline",
		About: "[] (the default): automatic cross-machine failover is off; the main chat, direction leaders and default " +
			"scheduled routines stay on their configured computer while it is offline. An ordered list of non-work computer " +
			"IDs, first choice first: when the computer hosting the main chat or an active direction leader stays offline " +
			"longer than assistant.machine_fallback_minutes, Persona moves it to the first listed computer that is online, " +
			"not a work computer, and has a healthy launcher supporting supervision policy, carrying over persisted history " +
			"and summary and draining queued messages. Unbound default scheduled routines also fall back to the first " +
			"eligible online backup computer. Manual conversation changes are never overwritten (epoch fenced)",
		Value: "a JSON list of non-work computer IDs from this setting's get, at most 8; [] turns it off",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskHigh, Default: "empty:list",
	}})
	describe.Setting("title_machine_fallback_minutes", modapi.Setting{Key: "assistant.machine_fallback_minutes", Meta: &modapi.SettingMeta{
		Title: "Offline minutes before computer failover",
		About: "how many minutes a computer must stay offline before assistant.machine_fallbacks moves the main chat, " +
			"direction leaders or unbound default scheduled routines to a backup computer; 10 minutes by default",
		Value: "a whole number of minutes, 1–1440",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "int:10",
	}})
}
