package modulevalues

import (
	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

// What persona_settings says about this package's settings, and their defaults.
func init() {
	describe.Setting("title_briefing_waits", modapi.Setting{Key: BriefingWaitsKey, Meta: &modapi.SettingMeta{
		Title: "Briefing wait rows",
		About: "thresholds for the deterministic per-direction wait rows in morning/evening facts. Defaults come from the existing " +
			"supervision floors: stalled_minutes=20 (superviseStallMin), silent_minutes=120 (superviseSilentMin), " +
			"orphan_minutes=10 (orphanOfflineAfter), card_minutes=3 (superviseNeedsAfter); max_rows=15 bounds only non-owner " +
			"rows per direction, and every owner-wait row is kept. These values do not change supervision notifications",
		Value: "the whole object {stalled_minutes, silent_minutes, orphan_minutes, card_minutes, max_rows}; minutes 1–10080, max_rows 1–100; null restores the defaults",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskLow, Default: "policy:supervision_thresholds",
	}})
	describe.Setting("", modapi.Setting{Key: modapi.OwnerWordsProgressAwayKey, Meta: &modapi.SettingMeta{
		Title: "Summary when I come back",
		About: "after how many hours away Persona sums up, when you come back, what became of your messages and tasks (Task Workspace)",
		Value: "hours: 0 (off) or 0.5–24; null restores the default, 2",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureBasic,
		Risk: assistantwire.SettingRiskMedium, Default: "int:2",
	}})
	describe.Setting("owner_words_triage_title", modapi.Setting{Key: modapi.OwnerWordsTriageEnabledKey, Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.En, "assistant-settings_tool.owner_words_triage_title"),
		About: i18n.T(i18n.En, "assistant-settings_tool.owner_words_triage_about"),
		Value: i18n.T(i18n.En, "assistant-settings_tool.owner_words_triage_value"),
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureExperimental,
		Risk: assistantwire.SettingRiskMedium, Default: "bool:false",
	}})
	describe.Setting("", modapi.Setting{Key: modapi.OwnerWordsTriageEveryKey, Meta: &modapi.SettingMeta{
		Title: "How long my messages wait to be sorted",
		About: "with automatic task creation from your messages on (Task Workspace), the longest a message waits before " +
			"Persona sorts the waiting ones into tasks in one go; 20 waiting messages are sorted at once. Each sort is one " +
			"model call, so a longer wait makes fewer calls",
		Value: "whole minutes from 5 to 240; null restores the default, 15",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "int:15",
	}})
}
