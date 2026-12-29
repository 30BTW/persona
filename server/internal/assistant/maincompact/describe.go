package maincompact

import (
	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// What persona_settings says about this package's settings, and their defaults.
func init() {
	describe.Setting("title_main_auto_compact_tokens", modapi.Setting{Key: "assistant.main_auto_compact_tokens", Meta: &modapi.SettingMeta{
		Title: "Post-turn compaction threshold for the main chat",
		About: "0 (the default): post-turn auto-compaction of the main chat triggers at 75% of the effective compaction window " +
			"(the smaller of context_window and assistant.main_compact_window, or context_window when main_compact_window is 0). " +
			"Set a token count to override that threshold explicitly, or 0 to restore the 75% default. " +
			"Independent of assistant.idle_auto_compact_tokens, which governs idle-time and pre-release compaction",
		Value: "0 (default 75% of effective window), or a whole number from 10000 to 10000000",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "int:0",
	}})
	describe.Setting("title_main_auto_compact_turn_end", modapi.Setting{Key: "assistant.main_auto_compact_turn_end", Meta: &modapi.SettingMeta{
		Title: "Compact main chat at turn end before supervision wakes",
		About: "off (the default): keeps the standard settle delay and waits for queued relays to clear before post-turn " +
			"auto-compaction. When on (with assistant.idle_auto_compact enabled), an over-threshold main chat compacts " +
			"shortly after turn end (5s settle cap) and ahead of queued or direct unattended supervision wakes, " +
			"without interrupting owner messages or card answers. Pair with assistant.main_auto_compact_tokens (down to 10000) " +
			"for a lower threshold",
		Value: "true or false",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureExperimental,
		Risk: assistantwire.SettingRiskMedium, Default: "bool:false",
	}})
	describe.Setting("title_main_compact_window", modapi.Setting{Key: "assistant.main_compact_window", Meta: &modapi.SettingMeta{
		Title: "Compaction window for the main chat and directions",
		About: "400000 (the default): the main conversation and each leader conversation (a direction's lead, " +
			"assistant.leaders) are compacted at about this many tokens (and sent /compact when idle at 75% of it) instead " +
			"of their model's whole window, when they run on a launcher Persona manages that declares a larger one; fewer " +
			"tokens re-read every turn and rewritten after a long pause, while early details stay in the task ledger and the " +
			"old conversation. 0: the launcher's window, as for every other conversation and Agent. Applies from each one's " +
			"next message while it is idle. On Antigravity every Assistant conversation, not only these, also compacts " +
			"silently between turns at this size",
		Value: "0, or a whole number of tokens, 100000–10000000",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "int:400000",
	}})
}
