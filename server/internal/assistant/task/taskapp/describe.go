package taskapp

import (
	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

// What persona_settings says about this package's settings, and their defaults.
func init() {
	describe.Setting("title_delivery_gate", modapi.Setting{Key: "assistant.delivery_gate", Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.Default, "assistant-settings_tool.title_delivery_gate"),
		About: "Minimum delivery requirement for supervised code tasks. Opening a PR is not completion. " +
			"merged (default): wait for delivery PRs to merge and related issues to close. live: also verify deployment. " +
			"off: no global requirement. Stricter task commitments still apply. Tasks without code delivery are unaffected. Changes require owner confirmation.",
		Value: "off, merged or live",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskHigh, Default: "choice:merged",
	}})
	describe.Setting("title_done_needs_delivery", modapi.Setting{Key: "assistant.done_needs_delivery", Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.Default, "assistant-settings_tool.title_done_needs_delivery"),
		About: "Legacy alias for assistant.delivery_gate: true sets live, false sets off. Prefer assistant.delivery_gate for merged. Changes require owner confirmation.",
		Value: "true or false",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskHigh, Default: "bool:false",
	}})
}
