package permissions

import (
	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

// What persona_settings says about this package's settings, and their defaults.
func init() {
	describe.Setting("title_permission_tier", modapi.Setting{Key: PermissionTierKey, Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.Default, "assistant-settings_tool.title_permission_tier"),
		About: "Persona's single four-tier global permission setting across Agents and Assistant. default (Ask per request) " +
			"asks before editing files or running commands and confirms Assistant actions. acceptEdits (Auto accept edits) " +
			"automatically allows file edits while still confirming commands (falling back safely to default on engines without acceptEdits) " +
			"and keeps guided Assistant confirmations. auto (Auto) lets Agents auto-approve safe operations " +
			"(falling back safely to default on engines without auto) and lets Assistant auto-approve low-risk internal reversible " +
			"settings while keeping outward, irreversible, and credential confirmations. bypassPermissions (Full access) " +
			"runs Agent file edits and commands without confirmation and enables autonomous Assistant orchestration while " +
			"preserving all hard boundaries (passwords, login/2FA forms, physical locks, read-only tasks, guest/inbox/taint " +
			"isolation, and anti-self-escalation). Escalating to bypassPermissions always requires explicit owner confirmation",
		Value: "default, acceptEdits, auto, or bypassPermissions (legacy values plan, guided, model_led normalize to default; autonomous normalizes to bypassPermissions)",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskHigh, Default: "choice:default",
	}})
	describe.Setting("title_readonly_mode", modapi.Setting{Key: "assistant.readonly_mode", Meta: &modapi.SettingMeta{
		Title: "Read-only task protection",
		About: "sandbox (the default) keeps current runtime protection: Codex uses a read-only sandbox, while Claude uses " +
			"bypassPermissions and a first-message read-only instruction. prompt keeps the instruction without forcing plan " +
			"mode or a read-only sandbox; normal launcher permissions still apply. Instructions are not a security boundary. " +
			"Applies to new task starts and retries, not running agents. Switch back to sandbox to restore the default",
		Value: "sandbox or prompt",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskHigh, Default: "choice:sandbox",
	}})
	describe.Setting("title_orchestration_policy", modapi.Setting{Key: OrchestrationPolicyKey, Meta: &modapi.SettingMeta{
		Title: "Task orchestration policy",
		About: "two tiers. guided (Default) keeps step-by-step workflow instructions and strict ceremony checks. autonomous " +
			"(full autonomy, opt-in) keeps all safety, physical password/login/2FA, privacy-space, ownership, delivery-gate, " +
			"and anti-runaway guardrails while replacing tactical workflow scripts with concise principles, softening non-safety " +
			"ceremony refusals into advisories, and surfacing unstarted backlog after task closeout; the owner can enable it " +
			"via a persona_settings confirmation card (single or batch) or in App/Web Settings, and it can never be enabled " +
			"cardlessly or self-escalated automatically. Switching back to guided takes effect anytime. autonomous also keeps " +
			"assistant.prompt_runtime_slim, assistant.prompt_context_dedup (both on by default when unset) and " +
			"assistant.prompt_worker_slim (off by default when unset) on whatever they store, without rewriting them; under " +
			"guided each applies its default when unset or its stored value when set. autonomous also gives the main " +
			"conversation the direct prompt unless assistant.prompt_direct is stored false. The retired balanced tier " +
			"model_led is accepted on write and saved as guided",
		Value: "guided or autonomous (enabling autonomous always requires an explicit owner confirmation card, never cardless)",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskHigh, Default: "choice:guided",
	}})
}
