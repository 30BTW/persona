package promisecheck

import (
	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

// What persona_settings says about this package's settings, and their defaults.
func init() {
	describe.Setting("title_promise_check", modapi.Setting{Key: "assistant.promise_check", Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.Default, "assistant-settings_tool.title_promise_check"),
		About: "on (the default): after a main or direction-lead reply with a narrow explicit follow-up promise and no recorded to-do, task dispatch, follow-up schedule or question card in the same turn, queue one advisory to record the work or explicitly decline it; never blocks or rewrites the reply",
		Value: "true or false",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "bool:true",
	}})
}
