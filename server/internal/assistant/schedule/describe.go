package schedule

import (
	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistant/settings/promptprofile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

// What persona_settings says about this package's settings, and their defaults.
func init() {
	describe.Setting("", modapi.Setting{Key: "assistant.schedules_paused", Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.Default, "assistant-settings_tool.title_schedules_paused"),
		About: "Pause automatic due scheduled-task dispatches while keeping saved schedules intact (default false).",
		Value: "true or false",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskHigh, Default: "bool:false",
	}})
	describe.Setting("title_schedule_conclusion_relay", modapi.Setting{Key: "assistant.schedule_conclusion_relay", Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.Default, "assistant-settings_tool.title_schedule_conclusion_relay"),
		About: "off by default. On puts each scheduled run's conclusion (the task title, the answer up to a length cap " +
			"and a link to its conversation) into the main conversation as a quiet message that does not wake it, unless " +
			"the run ended with schedule_run_quiet or ran in the main conversation itself; a failed run is relayed too. " +
			"Applies from the next run" + promptprofile.TierNote,
		Value: "true or false",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureExperimental,
		Risk: assistantwire.SettingRiskMedium, Default: "bool:false",
	}})
	describe.Setting("title_schedule_launcher_fallback", modapi.Setting{Key: "assistant.schedule_launcher_fallback", Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.Default, "assistant-settings_tool.title_schedule_launcher_fallback"),
		About: "off by default. On reruns a scheduled run that hit its usage limit or failed to start once, at once, on " +
			"the next launcher of its role (the task's tier, else the default collaboration role) in a new conversation " +
			"for that round only. When that rerun fails too, or a task fails twice in a row, the main conversation gets a " +
			"quiet message that does not wake it and the Inbox a row. Applies from the next run" + promptprofile.TierNote,
		Value: "true or false",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureExperimental,
		Risk: assistantwire.SettingRiskMedium, Default: "bool:false",
	}})
}
