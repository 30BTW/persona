package outboundvoice

import (
	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

// What persona_settings says about this package's settings, and their defaults.
func init() {
	describe.Setting("title_outbound_voice_gate", modapi.Setting{Key: "assistant.outbound_voice_gate", Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.Default, "assistant-settings_tool.title_outbound_voice_gate"),
		About: "off (the default, or follows manager.json's assistant.outbound_voice_gate until changed here): skips outbound voice lint and auto-fixes while keeping silent SHA-256 tamper binding. " +
			"advisory: runs calibrated voice lint and shows all findings as collapsed non-blocking soft hints without locking Allow or blocking standing grants. " +
			"strict: enforces blocking acknowledgement on remaining high-precision fact/polarity/commitment hard blocks while keeping calibrated heuristics non-blocking",
		Value: `"off", "advisory" or "strict" (default "off")`,
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskHigh, Default: "choice:off",
	}})
}
