package idlecompact

import (
	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// What persona_settings says about this package's settings, and their defaults.
func init() {
	describe.Setting("title_idle_auto_compact", modapi.Setting{Key: "assistant.idle_auto_compact", Meta: &modapi.SettingMeta{
		Title: "Compact idle conversations",
		About: "on (the default): compact an idle conversation when the idle time and context size thresholds are both reached. " +
			"Antigravity assistant chats (the main chat and leader chats among them) follow it and the two settings below too",
		Value: "true or false",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "bool:true",
	}})
	describe.Setting("title_idle_auto_compact_minutes", modapi.Setting{Key: "assistant.idle_auto_compact_minutes", Meta: &modapi.SettingMeta{
		Title: "Idle time before compaction",
		About: "minimum idle time before automatic compaction; 30 minutes by default",
		Value: "a whole number from 1 to 1440",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "int:30",
	}})
	describe.Setting("title_idle_auto_compact_tokens", modapi.Setting{Key: "assistant.idle_auto_compact_tokens", Meta: &modapi.SettingMeta{
		Title: "Context size before compaction",
		About: "minimum context size before idle automatic compaction; 300000 tokens by default. Once saved, it is also the size " +
			"at which the main chat is compacted before its idle process is let go (assistant.idle_release_minutes), " +
			"whatever assistant.idle_auto_compact says; never saved, that compaction stays at 75% of the conversation's window. " +
			"Does not control post-turn main-chat auto-compaction (use assistant.main_auto_compact_tokens instead)",
		Value: "a whole number from 10000 to 10000000",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "int:300000",
	}})
	describe.Setting("title_idle_auto_compact_main_leads_only", modapi.Setting{Key: "assistant.idle_auto_compact_main_leads_only", Meta: &modapi.SettingMeta{
		Title: "Compact idle only the main and direction conversations",
		About: "off (the default): every idle Assistant conversation can be compacted before release. " +
			"on: proactive idle compaction applies only to the main conversation and direction (leader) conversations; " +
			"other one-off Assistant conversations are released at their idle timeout without an idle compaction. " +
			"Compaction before a message when the context is nearly full is unchanged, as are task Agent sessions and their own thresholds",
		Value: "true or false",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "bool:false",
	}})
	describe.Setting("title_agy_idle_auto_compact", modapi.Setting{Key: "assistant.agy_idle_auto_compact", Meta: &modapi.SettingMeta{
		Title: "Compact idle Antigravity sessions",
		About: "on (the default): proactively compact Persona-managed Antigravity sessions once both their idle time and context size thresholds are reached. " +
			"Task agents use assistant.agy_idle_auto_compact_minutes and _tokens. Antigravity assistant chats (including the main chat and leader chats) " +
			"use assistant.idle_auto_compact, assistant.idle_auto_compact_minutes and _tokens, like other main chats. Off stops both",
		Value: "true or false",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "bool:true",
	}})
	describe.Setting("title_agy_idle_auto_compact_minutes", modapi.Setting{Key: "assistant.agy_idle_auto_compact_minutes", Meta: &modapi.SettingMeta{
		Title: "Antigravity task agent idle time before compaction",
		About: "An Antigravity task agent must be idle for at least this long before automatic compaction. The default is 10 minutes. " +
			"Antigravity assistant chats use assistant.idle_auto_compact_minutes instead",
		Value: "a whole number from 1 to 1440",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "int:10",
	}})
	describe.Setting("title_agy_idle_auto_compact_tokens", modapi.Setting{Key: "assistant.agy_idle_auto_compact_tokens", Meta: &modapi.SettingMeta{
		Title: "Antigravity task agent context size before compaction",
		About: "An Antigravity task agent needs at least this much context before automatic compaction. The default is 200,000 tokens. " +
			"Antigravity assistant chats use assistant.idle_auto_compact_tokens instead",
		Value: "a whole number from 10000 to 10000000",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "int:200000",
	}})
	describe.Setting("title_idle_release_minutes", modapi.Setting{Key: "assistant.idle_release_minutes", Meta: &modapi.SettingMeta{
		Title: "Main chat stays loaded when idle",
		About: "how long the main chat's process stays loaded after its last activity before it is let go (it resumes on the " +
			"next message); 20 minutes by default. Just before, it is compacted when its context is large (assistant.idle_auto_compact_tokens " +
			"once saved). Kept below an hour so that compaction still reads the prompt cache. Applies from the main chat's next message",
		Value: "a whole number of minutes from 5 to 55",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "int:20",
	}})
}
