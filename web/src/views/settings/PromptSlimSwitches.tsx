import { t } from "../../i18n";
import { Pill, Row, Switch } from "./SettingsParts";

/** The three prompt-slimming switches the hub keeps as their own settings (assistant.prompt_runtime_slim,
 *  assistant.prompt_context_dedup, assistant.prompt_worker_slim), and the schedule switches beside them
 *  (assistant.schedule_conclusion_relay, #30415; assistant.schedule_launcher_fallback, #30414). Prompt switches are
 *  independent of orchestration_policy and stay editable in every tier; schedule switches are still turned on by
 *  Autonomous. */
export const PROMPT_SLIM_FIELDS = [
  "prompt_runtime_slim", "prompt_context_dedup", "prompt_worker_slim", "schedule_conclusion_relay", "schedule_launcher_fallback",
] as const;
export type PromptSlimField = (typeof PROMPT_SLIM_FIELDS)[number];
export type PromptSlimInfo = Partial<Record<PromptSlimField, boolean>> & { orchestration_policy?: string };

const AUTONOMOUS_LOCKED_FIELDS = new Set<PromptSlimField>([
  "schedule_conclusion_relay",
  "schedule_launcher_fallback",
]);

/** Whether field is locked on under Autonomous (schedule switches only; prompt switches stay independent). */
export function isPromptSlimLocked(info: PromptSlimInfo | null | undefined, field: PromptSlimField): boolean {
  return info?.orchestration_policy === "autonomous" && info[field] === true && AUTONOMOUS_LOCKED_FIELDS.has(field);
}

const ANCHORS: Record<PromptSlimField, string> = {
  prompt_runtime_slim: "prompt-runtime-slim",
  prompt_context_dedup: "prompt-context-dedup",
  prompt_worker_slim: "prompt-worker-slim",
  schedule_conclusion_relay: "schedule-conclusion-relay",
  schedule_launcher_fallback: "schedule-launcher-fallback",
};

/** The switches the hub reported in a reply, so a tier change can take the effective values it now applies. */
export function promptSlimOf(info: PromptSlimInfo | null | undefined): Partial<Record<PromptSlimField, boolean>> {
  const out: Partial<Record<PromptSlimField, boolean>> = {};
  for (const field of PROMPT_SLIM_FIELDS) {
    const value = info?.[field];
    if (typeof value === "boolean") out[field] = value;
  }
  return out;
}

/** True when the hub reports at least one of the switches (an older hub leaves them out, and they stay hidden). */
export function hasPromptSlim(info: PromptSlimInfo | null | undefined): boolean {
  return PROMPT_SLIM_FIELDS.some((field) => typeof info?.[field] === "boolean");
}

/**
 * The switches under the orchestration tier, shared by Settings v2 AutomationPage and legacy AssistantSettings.
 * Prompt-slimming switches (`prompt_runtime_slim`, `prompt_context_dedup`, `prompt_worker_slim`) are independent of
 * orchestration_policy and remain editable under every tier. Schedule switches (`schedule_conclusion_relay`,
 * `schedule_launcher_fallback`) remain read-only while on under Autonomous, labelled "On with Full autonomy".
 */
export function PromptSlimRows({
  info,
  disabled,
  busyField,
  onChange,
}: {
  info: PromptSlimInfo;
  disabled?: boolean;
  busyField?: string | null;
  onChange: (field: PromptSlimField, on: boolean) => void;
}) {
  return (
    <>
      {PROMPT_SLIM_FIELDS.map((field) => {
        const value = info[field];
        if (typeof value !== "boolean") return null;
        const locked = isPromptSlimLocked(info, field);
        const label = t(`settings-assistantsettings.${field}`);
        const hint = t(`settings-assistantsettings.${field}_hint`);
        const lockedNote = t("settings-assistantsettings.prompt_slim_with_autonomous");
        // On a narrow screen the pill would squeeze the label, so the note leads the hint there instead.
        return (
          <Row
            key={field}
            anchor={ANCHORS[field]}
            label={label}
            hint={locked ? <><span className="sm:hidden" data-prompt-slim-note="">{lockedNote} · </span>{hint}</> : hint}
            wrapHint
          >
            <div className="flex items-center gap-2" data-prompt-slim={field} data-locked={locked ? "autonomous" : undefined}>
              {locked && <Pill size="sm" className="max-sm:hidden">{lockedNote}</Pill>}
              <Switch
                on={value}
                disabled={locked || disabled || busyField === field}
                title={locked ? lockedNote : undefined}
                onChange={(on) => {
                  if (!locked) onChange(field, on);
                }}
                label={label}
              />
            </div>
          </Row>
        );
      })}
    </>
  );
}
