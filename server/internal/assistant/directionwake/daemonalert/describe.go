package daemonalert

import (
	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

// What persona_settings says about this package's settings, and their defaults.
func init() {
	describe.Setting("title_daemon_alert_targets", modapi.Setting{Key: "assistant.daemon_alert_targets", Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.Default, "assistant-settings_tool.title_daemon_alert_targets"),
		About: "Explicit conversation ids allowed to receive personad daemon-alert wake requests. Empty denies every alert. " +
			"Only active, non-Space, non-outside direction supervisors are eligible; main, ordinary, guest, background, archived and side conversations are refused",
		Value: "JSON array of conversation ids, or a comma-separated string",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskHigh, Default: "empty:list",
	}})
}
