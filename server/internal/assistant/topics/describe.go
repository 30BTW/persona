package topics

import (
	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

// What persona_settings says about this package's settings, and their defaults.
func init() {
	describe.Setting("title_conversation_topics_context", modapi.Setting{Key: "assistant.conversation_topics_context", Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.Default, "assistant-settings_tool.title_conversation_topics_context"),
		About: "off by default; when on, each turn's context and compaction recovery list the conversation's open topics. " +
			"The topics bar and topic organization work either way. Applies from the next turn",
		Value: "true or false",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureExperimental,
		Risk: assistantwire.SettingRiskMedium, Default: "bool:false",
	}})
	describe.Setting("title_conversation_topics_auto", modapi.Setting{Key: "assistant.conversation_topics_auto", Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.Default, "assistant-settings_tool.title_conversation_topics_auto"),
		About: "Off by default. Enable automatic topic updates after a conversation turn ends. You can refresh topics yourself at any time.",
		Value: "true or false",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureExperimental,
		Risk: assistantwire.SettingRiskMedium, Default: "bool:false",
	}})
}
