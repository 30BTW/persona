package deployverify

import (
	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

// What persona_settings says about this package's settings, and their defaults.
func init() {
	describe.Setting("title_external_deploy_verifiers", modapi.Setting{Key: Key, Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.Default, "assistant-settings_tool.title_external_deploy_verifiers"),
		About: "Use installed deployment verifier extensions for live delivery reviews and to wait for external deployments. Live reviews require a single matching environment. External waits name their environment explicitly.",
		Value: "true or false (default false)",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureExperimental,
		Risk: assistantwire.SettingRiskMedium, Default: "bool:false",
	}})
}
