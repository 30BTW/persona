package knowledge

import (
	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// What persona_settings says about this package's settings, and their defaults.
func init() {
	describe.Localized("title_agent_background_search", "about_agent_background_search", "agent_knowledge_boolean",
		modapi.Setting{Key: "assistant.agent_background_search", Meta: &modapi.SettingMeta{
			Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
			Risk: assistantwire.SettingRiskHigh, Default: "bool:false",
		}})
}
