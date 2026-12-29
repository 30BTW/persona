package archiveread

import (
	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

// What persona_settings says about this package's settings, and their defaults.
func init() {
	describe.Setting("", modapi.Setting{Key: "assistant.archive_closed_days", Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.Default, "assistant-settings_tool.title_archive_closed_days"),
		About: "Days a closed session waits before automatic archiving (0 turns auto-archive off, default 3).",
		Value: "integer 0 to 3650",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "int:3",
	}})
	describe.Setting("", modapi.Setting{Key: "assistant.keep_open_pr_sessions", Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.Default, "assistant-settings_tool.title_keep_open_pr_sessions"),
		About: "Keep closed Agent sessions whose associated pull request is still open out of automatic archiving (default true).",
		Value: "true or false",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "bool:true",
	}})
	describe.Setting("", modapi.Setting{Key: "assistant.archive_merged_pr_hours", Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.Default, "assistant-settings_tool.title_archive_merged_pr_hours"),
		About: "Hours a closed Agent session waits before automatic archiving once its associated delivery pull requests have merged (0 turns fast post-merge archiving off, default 2).",
		Value: "integer 0 to 8760",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "int:2",
	}})
}
