// "Edit" on an open plan card (iOS PlanEditSheet): the task comes first; engineering choices stay under Advanced options.
import { useEffect, useRef, useState } from "react";
import { type PlanTask, type PlanTaskEdit, type TaskPlan } from "../../lib/feed";
import { PLAN_PERMISSIONS, planEditsChanged, planEditsOf, planEditsToSend } from "../../lib/plan-edits";
import { getState, hubHas, useStore } from "../../lib/store";
import { machineStartBlocked, planOffersUltracode, ULTRACODE_FEATURE } from "../../lib/ultracode";
import { Button, Dialog } from "../../ui/atoms";
import { DisclosureSection } from "../../ui/DisclosureSection";
import { askConfirm } from "../../ui/confirm";
import { UltracodeStartRow } from "../chat/UltracodeControls";
import { t } from "../../i18n";
import { TaskWorkspaceEditor } from "./TaskWorkspace";

const FIELD = "w-full rounded-control border border-line bg-canvas px-3 py-1.5 text-[13.5px] text-ink outline-none focus:border-accent";
const LABEL = "mb-1 block text-[12px] font-medium text-ink-2";

export function permissionLabel(mode: string): string {
  return mode === "acceptEdits"
    ? t("assistant-tasks.perm_accept_edits")
    : mode === "plan"
      ? t("assistant-tasks.perm_plan")
      : mode === "auto"
        ? t("assistant-tasks.perm_auto")
        : mode === "bypassPermissions"
          ? t("assistant-tasks.perm_bypass")
          : t("assistant-tasks.perm_default");
}

/** The hub keeps the plan's model when the field is sent empty (applyPlanEdit): say so rather than "use the default". */
export function modelPlaceholder(planned?: string, tier?: string): string {
  const m = planned?.trim();
  if (m) return t("assistant-taskeditor.plan_edit_model_placeholder_kept", { model: m });
  return tier ? t("assistant-taskeditor.plan_edit_model_placeholder_tier", { tier }) : t("assistant-taskeditor.plan_edit_model_placeholder");
}

/** `ultracode`: each task's choice on the card, where "Edit" starts from: kept while its computer can't (the switch is
 *  drawn off, and what Start sends turns it off there), so moving the task to one that can turns it back on.
 *  Keep the submit-only normalization here, off the first screen, and compare against the unedited plan. */
export function PlanEditDialog({ plan, original, coveredIndices, ultracode, onClose, onStart }: { plan: TaskPlan; original: TaskPlan; coveredIndices?: ReadonlySet<number>; ultracode?: readonly boolean[]; onClose: () => void; onStart: (edits: Partial<PlanTask>[]) => void }) {
  const machines = useStore((s) => s.machines);
  const features = useStore((s) => s.features);
  const ultracodeOffered = hubHas(features, ULTRACODE_FEATURE);
  const [before] = useState<PlanTaskEdit[]>(() => planEditsOf(plan, ultracode));
  const [tasks, setTasks] = useState<PlanTaskEdit[]>(before);
  const isCoveredRow = (i: number) => Boolean(original.tasks[i]?.skipped || coveredIndices?.has(i));
  const firstPrompt = useRef<HTMLTextAreaElement>(null);
  useEffect(() => firstPrompt.current?.focus({ preventScroll: true }), []);
  const set = (i: number, patch: Partial<PlanTaskEdit>) => setTasks((list) => list.map((x, j) => (j === i ? { ...x, ...patch } : x)));
  const close = () => {
    if (!planEditsChanged(before, tasks)) return onClose();
    void askConfirm({ title: t("assistant-taskeditor.plan_edit_discard"), message: t("assistant-taskeditor.plan_edit_discard_body"), confirmLabel: t("assistant-taskeditor.plan_edit_discard_action"), destructive: true }).then((ok) => ok && onClose());
  };
  const ready = tasks.every((x, i) => isCoveredRow(i) || (x.title.trim() && x.cwd.trim() && x.prompt.trim()));
  const firstEditableIndex = tasks.findIndex((_, i) => !isCoveredRow(i));
  return (
    <Dialog
      open
      onClose={close}
      title={t("assistant-tasks.plan_edit")}
      width={520}
      footer={
        <>
          <Button onClick={close}>{t("common.cancel")}</Button>
          <Button tone="accent" disabled={!ready} onClick={() => onStart(planEditsToSend(original, tasks, (machine) => Boolean(machineStartBlocked(getState(), machine))))}>
            {t("assistant-tasks.plan_start")}
          </Button>
        </>
      }
    >
      <div className="flex flex-col gap-5" data-testid="plan-edit">
        {tasks.map((task, i) => {
          if (isCoveredRow(i)) {
            const origTask = original.tasks[i];
            return (
              <div key={i} className="flex items-center justify-between gap-2 rounded-control bg-inset px-3 py-2 text-meta text-ink-2">
                <span className="truncate font-medium line-through decoration-ink-3/50">{task.title}</span>
                <span className="shrink-0 whitespace-nowrap rounded-full bg-field px-2 py-0.5 text-submeta">
                  {origTask?.covered_by ? t("assistant-tasks.plan_covered_running") : t("assistant-tasks.plan_overlap_skipped_label")}
                </span>
              </div>
            );
          }
          const id = `plan-${plan.id}-${i}`;
          const known = machines.some((m) => m.id === task.machine);
          const advancedSummary = [
            task.cwd.trim(),
            task.model?.trim() || "",
            task.permission && task.permission !== "default" ? permissionLabel(task.permission) : "",
            task.workspace ? t("assistant-tasks.workspace") : "",
          ].filter(Boolean).join(" · ");
          return (
            <fieldset key={i} className="flex min-w-0 flex-col gap-3">
              <legend className="mb-2 text-[12px] font-semibold text-ink-3">{tasks.length > 1 ? t("assistant-taskeditor.plan_edit_task_n", { n: i + 1 }) : t("assistant-taskeditor.plan_edit_task")}</legend>
              <div>
                <label htmlFor={`${id}-prompt`} className={LABEL}>{t("assistant-taskeditor.plan_edit_prompt")}</label>
                <textarea ref={i === firstEditableIndex ? firstPrompt : undefined} autoFocus={i === firstEditableIndex} id={`${id}-prompt`} rows={4} value={task.prompt} placeholder={t("assistant-taskeditor.plan_edit_prompt")} onChange={(e) => set(i, { prompt: e.target.value })} className={`${FIELD} resize-y leading-relaxed`} />
              </div>
              <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                <div>
                  <label htmlFor={`${id}-title`} className={LABEL}>{t("assistant-taskeditor.plan_edit_title")}</label>
                  <input id={`${id}-title`} value={task.title} onChange={(e) => set(i, { title: e.target.value })} className={FIELD} />
                </div>
                <div>
                  <label htmlFor={`${id}-machine`} className={LABEL}>{t("assistant-taskeditor.plan_edit_machine")}</label>
                  <select id={`${id}-machine`} value={task.machine} onChange={(e) => set(i, { machine: e.target.value })} className={FIELD}>
                    {machines.map((m) => (
                      <option key={m.id} value={m.id}>
                        {m.name}
                      </option>
                    ))}
                    {!known && <option value={task.machine}>{task.machine}</option>}
                  </select>
                </div>
              </div>
              <DisclosureSection testId={`plan-edit-advanced-${i}`} className="w-full min-w-0 rounded-card bg-inset shadow-hairline" bodyId={`${id}-advanced`} bodyClassName="border-t border-line bg-inset"
                headerClassName="flex w-full min-w-0 items-center gap-3 px-4 py-2.5 pointer-coarse:min-h-11" chevron="end" chevronClassName="text-ink-3" header={<>
                  <span className="min-w-0 flex-1">
                    <span className="block truncate text-meta text-ink">{t("assistant-taskeditor.plan_edit_advanced_options")}</span>
                    <span className="mt-0.5 block truncate text-submeta text-ink-3">{advancedSummary || t("assistant-taskeditor.plan_edit_advanced_summary")}</span>
                  </span>
                  {advancedSummary && <span className="shrink-0 text-submeta text-ink-3">{t("assistant-taskeditor.plan_edit_advanced_configured")}</span>}
                </>}>
                <div className="flex flex-col gap-3 p-3">
                  <div>
                    <label htmlFor={`${id}-cwd`} className={LABEL}>{t("assistant-taskeditor.plan_edit_cwd")}</label>
                    <input id={`${id}-cwd`} value={task.cwd} spellCheck={false} autoCapitalize="off" autoCorrect="off" onChange={(e) => set(i, { cwd: e.target.value })} className={`${FIELD} font-mono text-[12.5px]`} />
                  </div>
                  <TaskWorkspaceEditor plan={{ ...plan, tasks: plan.tasks.map((t, j) => ({ ...t, ...tasks[j], workspace_resolved: undefined })) }} index={i}
                    onChange={(workspace) => set(i, { workspace })} />
                  <div>
                    <label htmlFor={`${id}-model`} className={LABEL}>{t("assistant-taskeditor.plan_edit_model")}</label>
                    <input id={`${id}-model`} value={task.model ?? ""} spellCheck={false} autoCapitalize="off" autoCorrect="off" placeholder={modelPlaceholder(plan.tasks[i]?.model, plan.tasks[i]?.tier)} onChange={(e) => set(i, { model: e.target.value })} className={FIELD} />
                  </div>
                  <div>
                    <label htmlFor={`${id}-permission`} className={LABEL}>{t("assistant-taskeditor.plan_edit_permission")}</label>
                    <select id={`${id}-permission`} value={task.permission} onChange={(e) => set(i, { permission: e.target.value })} className={FIELD}>
                      {PLAN_PERMISSIONS.map((p) => (
                        <option key={p} value={p}>
                          {permissionLabel(p)}
                        </option>
                      ))}
                    </select>
                  </div>
                  {ultracodeOffered && planOffersUltracode(plan.tasks[i]!) && (
                    <div data-testid="plan-edit-ultracode">
                      <UltracodeStartRow on={task.ultracode} blocked={machineStartBlocked({ features, machines }, task.machine)} onChange={(on) => set(i, { ultracode: on })} />
                    </div>
                  )}
                </div>
              </DisclosureSection>
            </fieldset>
          );
        })}
      </div>
    </Dialog>
  );
}
