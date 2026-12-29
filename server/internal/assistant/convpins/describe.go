package convpins

import (
	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// What persona_settings says about this package's settings, and their defaults.
func init() {
	describe.Setting("title_recent_task_chats", modapi.Setting{Key: "assistant.recent_task_chats", Meta: &modapi.SettingMeta{
		Title: "Show scheduled task chats in Recent",
		About: "off (the default): the sidebar's Recent in the apps leaves out the chats a scheduled task or the background " +
			"supervisor started (they stay in All chats and under Scheduled Tasks); on: Recent lists them by last activity with " +
			"the user's other chats, within its usual count. One value for all of the user's devices. Display only: what runs " +
			"is unchanged",
		Value: "true or false",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureBasic,
		Risk: assistantwire.SettingRiskLow, Default: "bool:false",
	}})
}
