package outboundcomposeadapt

import (
	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

// What persona_settings says about this package's settings, and their defaults.
func init() {
	describe.Setting("title_outbound_compose_mode", modapi.Setting{Key: "assistant.outbound_compose_mode", Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.Default, "assistant-settings_tool.title_outbound_compose_mode"),
		About: "off (the default, or follows manager.json's assistant.outbound_compose_mode until changed here): disables stateless outbound message composition. " +
			"shadow: runs the stateless outbound composer and dialect/integrity guards asynchronously in the background and logs anonymous telemetry with zero visible card changes. " +
			"enforce: enables composed outbound drafts subject to deterministic integrity guards and automatic fallback to baseline",
		Value: `"off", "shadow" or "enforce" (default "off")`,
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskHigh, Default: "choice:off",
	}})
	describe.Setting("title_outbound_doc_brief_mode", modapi.Setting{Key: "assistant.outbound_doc_brief_mode", Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.Default, "assistant-settings_tool.title_outbound_doc_brief_mode"),
		About: "off (the default, or follows manager.json's assistant.outbound_doc_brief_mode until changed here): disables proposal Decision Brief insertion and local doc link freshness hints. " +
			"shadow: runs deterministic local doc prechecks and single-pass Decision Brief generation for telemetry without modifying documents or approval cards. " +
			"enforce: prepends a guarded Decision Brief to explicit proposal_review new/full drafts while keeping the body untouched, and shows non-blocking stale-doc hints from local write logs",
		Value: `"off", "shadow" or "enforce" (default "off")`,
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskHigh, Default: "choice:off",
	}})
}
