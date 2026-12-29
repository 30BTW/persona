package promptprofile

import (
	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

// What persona_settings says about this package's settings, and their defaults.
func init() {
	describe.Setting("title_prompt_worker_slim", modapi.Setting{Key: "assistant.prompt_worker_slim", Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.Default, "assistant-settings_tool.title_prompt_worker_slim"),
		About: "Off by default. When on, newly started task workers receive shorter instructions tailored to their assignment." +
			TierNote,
		Value: "true or false",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureExperimental,
		Risk: assistantwire.SettingRiskMedium, Default: "bool:false",
	}})
	describe.Setting("title_prompt_runtime_slim", modapi.Setting{Key: "assistant.prompt_runtime_slim", Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.Default, "assistant-settings_tool.title_prompt_runtime_slim"),
		About: "on by default; use shorter Assistant instructions tailored to the active runtime (set false explicitly to opt out under guided). Applies when the conversation loads its instructions again." +
			promptSlimDefaultOnTierNote,
		Value: "true or false (default true)",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureExperimental,
		Risk: assistantwire.SettingRiskMedium, Default: "bool:true",
	}})
	describe.Setting("title_prompt_context_dedup", modapi.Setting{Key: "assistant.prompt_context_dedup", Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.Default, "assistant-settings_tool.title_prompt_context_dedup"),
		About: "on by default; groups follow-up signals for the same task and skips repeating About Me notes when recovering after compaction (set false explicitly to opt out under guided)." +
			promptSlimDefaultOnTierNote,
		Value: "true or false (default true)",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureExperimental,
		Risk: assistantwire.SettingRiskMedium, Default: "bool:true",
	}})
	describe.Setting("title_prompt_direct", modapi.Setting{Key: "assistant.prompt_direct", Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.Default, "assistant-settings_tool.title_prompt_direct"),
		About: "Only has an effect while assistant.orchestration_policy is autonomous, where unset means on: the main conversation gets the direct prompt " +
			"(a minimal instruction file, a short pointer to its supervision policy, which is kept in a file beside the instructions, and each turn's " +
			"context cut to the time and what needs the owner; the rest comes from tools and the persona-work skill). Direction leaders get the direct " +
			"per-turn context too (their role, the time, what needs the owner, and the owner's rulebooks and decisions) while their complete " +
			"supervision policy and direction notes stay in their system prompt. Store false to keep the standard " +
			"prompt under autonomous. Under guided the standard prompt always applies, whatever is stored. The main conversation and the leaders change prompt when they " +
			"next restart while idle. get shows the effective value, its source and the stored value; set changes the stored value",
		Value: "true or false (unset: on under autonomous)",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureExperimental,
		Risk: assistantwire.SettingRiskMedium, Default: "bool:false",
	}})
	describe.Setting("", modapi.Setting{Key: "assistant.work_guide", Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.Default, "assistant-settings_tool.title_work_guide"),
		About: "Enable the on-demand work guide and helper tools (default true).",
		Value: "true or false",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureBasic,
		Risk: assistantwire.SettingRiskMedium, Default: "bool:true",
	}})
}

// TierNote ends the catalog text of a switch that is off by default and that autonomous turns on.
const TierNote = " Always in effect while assistant.orchestration_policy is autonomous, which turns it on together with it whatever is stored; a tier change never rewrites the stored value, and under guided the stored value applies. get shows the effective value, its source and the stored value; set changes the stored value"

// promptSlimDefaultOnTierNote is TierNote for one that is on by default.
const promptSlimDefaultOnTierNote = " Always in effect while assistant.orchestration_policy is autonomous, whatever is stored; a tier change never rewrites the stored value, and under guided unset defaults to true while an explicit false turns it off. get shows the effective value, its source and the stored value; set changes the stored value"
