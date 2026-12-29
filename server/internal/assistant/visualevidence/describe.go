package visualevidence

import (
	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

// What persona_settings says about this package's settings, and their defaults.
func init() {
	describe.Setting("title_visual_evidence_any_path", modapi.Setting{Key: "assistant.visual_evidence_any_path", Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.Default, "assistant-settings_tool.title_visual_evidence_any_path"),
		About: "off (the default): task_review screenshot paths are limited to the task agent workspace, the hub artifact root " +
			"and the manager scratch directory. on: any absolute path on this computer is admitted after magic-byte image checks " +
			"(PNG, JPEG, WebP, GIF, BMP), the 5 MiB cap, symlink/directory/empty-file refusal and credential-location denial " +
			"(.ssh, .env, keys/certificates, the Persona data directory except its assistant scratch tree). Validated bytes are " +
			"copied into the task's private evidence store",
		Value: "true or false (default false)",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskHigh, Default: "bool:false",
	}})
}
