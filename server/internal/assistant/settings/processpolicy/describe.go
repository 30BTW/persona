package processpolicy

import (
	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// What persona_settings says about this package's settings, and their defaults.
func init() {
	describe.Setting("title_interject_background", modapi.Setting{Key: "assistant.interject_background", Meta: &modapi.SettingMeta{
		Title: "Follow-up messages while replying",
		About: "false (the default, Queue): a message the user sends while the assistant is still replying waits in queue on runtimes " +
			"(such as Antigravity) or until the foreground command or subagent ends in a Claude conversation; true (Send immediately): " +
			"follow-ups steer into the active turn at once on Antigravity (falling back to queue if options changed or an approval is open), " +
			"and on Claude Code 2.1.139 or later move foreground work to the background (it keeps running and reports when done) so " +
			"the message is answered at once. " +
			"Either way, a message the user sends into a round they did not start (supervision, a scheduled task or follow-up, another " +
			"conversation's message, a task's notice) preempts that round at once. " +
			"Applies from the next message",
		Value: "true or false",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureBasic,
		Risk: assistantwire.SettingRiskMedium, Default: "bool:false",
	}})
	describe.Setting("title_claude_interactive", modapi.Setting{Key: "assistant.claude_interactive", Meta: &modapi.SettingMeta{
		Title: "Run Claude chats in interactive Claude Code",
		About: "off (the default): Claude assistant conversations run Claude Code in print mode (claude -p), as always. on: they run " +
			"the real interactive Claude Code in a private terminal on their computer instead, with the same instructions, tools, " +
			"permission mode and settings. Why: people report that on a Claude subscription print mode uses the 5-hour limit faster " +
			"than interactive use (Anthropic does not document this). Risk: Persona then drives a program made for a person, which " +
			"Anthropic may treat as a different kind of use than it is; an account restriction is possible. Changes: replies show " +
			"a block at a time instead of word by word; images reach Claude as files it reads; cancelling a queued message or Send " +
			"now is not available. Needs tmux on that computer; when the interactive start fails the conversation runs in print mode " +
			"and says why (Settings › Assistant › Runs on), trying again 10 minutes later. Applies to each conversation's next " +
			"start; a running idle one restarts with its next message",
		Value: "true or false",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureExperimental,
		Risk: assistantwire.SettingRiskHigh, Default: "bool:false",
	}})
	describe.Setting("title_tui_submit_confirm", modapi.Setting{Key: "assistant.tui_submit_confirm", Meta: &modapi.SettingMeta{
		Title: "Confirm messages submitted to interactive Claude Code",
		About: "on (the default): after pasting a message into interactive Claude Code and pressing Enter, Persona waits about three seconds and checks that the input box cleared and the transcript received the message. If the Enter was lost, it sends Enter again without re-pasting, up to three times; if that fails it marks the message undelivered instead of leaving the conversation showing thinking. off: the previous box-only check. Applies to interactive Claude Code conversations from the next message",
		Value: "true or false",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "bool:true",
	}})
}
