package mainbackground

import (
	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// What persona_settings says about this package's settings, and their defaults.
func init() {
	describe.Setting("title_main_background_holds_turn", modapi.Setting{Key: "assistant.main_background_holds_turn", Meta: &modapi.SettingMeta{
		Title: "Background rounds wait for my next message",
		About: "off (the default): every message the hub puts into the main conversation starts a round there. on: a background message into the main conversation waits beside it, above the composer, and goes in with the owner's own next message there instead of starting a round: an unmanaged supervision digest with no decision in it, a quiet task's finished notice, another conversation's ordinary message, a spawned conversation's silent end or task end, and a delivery PR's news. What waits on the owner's decision (needs_you, a task that needs, was interrupted or failed, a failed spawned conversation, an escalated or failed start, a stuck task), is an urgent conversation relay, carries their own words, answers them, is any card relay, or is tracked for delivery (an outbox-owned to-do delivery or a deferred task-result report) still goes in at once. What waits shows above the composer and keeps the most recent 20, expiring after 7 days like any kept message. Delivery only: how a round runs, its context and compaction are unchanged. Applies at once",
		Value: "true or false",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureExperimental,
		Risk: assistantwire.SettingRiskMedium, Default: "bool:false",
	}})
	describe.Setting("title_main_background_to_notifications", modapi.Setting{Key: "assistant.main_background_to_notifications", Meta: &modapi.SettingMeta{
		Title: "Keep routine updates in Scheduled tasks",
		About: "off (the default): routine background rounds stay on the main chat timeline (folded when enabled) and " +
			"scheduled-task conclusions follow the existing relay setting. on: eligible non-owner background rounds " +
			"(patrols, scheduled tasks, titled scheduled follow-ups, routine conversation relays, quiet supervision, " +
			"informational extension events, and completed task notices) move out of the main chat timeline into " +
			"Background activity and Scheduled tasks with a cross-device seen watermark, and verified routine " +
			"asked-only scheduled conclusions stay in Scheduled tasks instead of being copied into the main chat. " +
			"Questions, approvals, explicit owner notifications, failures, errors, and owner continuations always " +
			"stay in the main chat. Turning it off restores every round to the timeline without data loss",
		Value: "true or false",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureBasic,
		Risk: assistantwire.SettingRiskMedium, Default: "bool:false",
	}})
	describe.Setting("title_main_background_folded", modapi.Setting{Key: "assistant.main_background_folded", Meta: &modapi.SettingMeta{
		Title: "Fold background rounds",
		About: "on (the default): in the apps, a main-conversation round the user did not start (another conversation's " +
			"conversation_send / conversation_new message, a scheduled task or follow-up) is one line that opens on request, and " +
			"a scheduled task's prompt is not shown; rounds that asked or told the user something (ask_user, notify_user, a " +
			"task_review verdict card) stay shown. Off: every round is shown in full. Display only: what runs is unchanged",
		Value: "true or false",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureBasic,
		Risk: assistantwire.SettingRiskLow, Default: "bool:true",
	}})
}
