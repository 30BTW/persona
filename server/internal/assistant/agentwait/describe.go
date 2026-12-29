package agentwait

import (
	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// What persona_settings says about this package's settings, and their defaults.
func init() {
	describe.Setting("title_agent_reply_wake_default", modapi.Setting{Key: "assistant.agent_reply_wake_default", Meta: &modapi.SettingMeta{
		Title: "Wake Persona after Agent replies",
		About: "What happens after Persona (the main chat or a direction lead) sends a follow-up message to an Agent working on a task Persona supervises and the send does not choose reply_wake. immediate (default) wakes Persona as soon as the ordinary reply batch settles, as before. deferred merges replies for the same task into one wake after a fixed 600-second window, reducing model runs; a reply may arrive up to that window later. none keeps the ordinary reply out of any wake and the sender can read it later in the Agent conversation. Explicit reply_wake always wins, and completion, review, failure, blocked, question, ask, decision, needs-you, interrupted and offline outcomes still wake Persona immediately. Handoff sends stay immediate. The policy is fixed when each send is made; changing this setting does not change already-queued waits.",
		Value: `"immediate", "deferred" or "none" (default "immediate")`,
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "choice:immediate",
	}})
}
