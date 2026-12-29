// An Agent's checklist as rows, with nothing to press: an opened In progress row (RowSteps.tsx, #24551) and task detail's
// Steps section (#49376) draw the same ones.
import { t } from "../../i18n";
import type { StoppedState } from "../../lib/assistant-overview";
import { stateName } from "../../lib/state-labels";
import type { PlanStep } from "../../lib/types";
import { cx, Pill } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { StatusMark } from "../../ui/StatusMark";

/** The mark of a step whose Agent stopped before it was done (interrupted or failed): a red ×, never a turning arc. */
export function StoppedMark() {
  return <Icon name="x" size={13} stroke={2.4} className="text-red" />;
}

function planStepStatusLabel(status: PlanStep["status"]): string {
  switch (status) {
    case "done":
      return t("assistant-tasks.overview_plan_status_done");
    case "in_progress":
      return t("assistant-tasks.overview_plan_status_in_progress");
    case "pending":
      return t("assistant-tasks.overview_plan_status_pending");
    case "skipped":
      return t("assistant-tasks.overview_plan_status_skipped");
    case "failed":
      return t("assistant-tasks.overview_plan_status_failed");
  }
}

/** `stopped`: the row's own Agent was interrupted or failed, so the step it was on no longer moves: a red ×, not a turning arc. */
function PlanStepRow({ step, index, stopped, wrap }: { step: PlanStep; index: number; stopped?: StoppedState; wrap?: boolean }) {
  const halted = step.status === "in_progress" && stopped;
  const statusLabel = halted ? stateName(stopped) : planStepStatusLabel(step.status);
  const badge = (step.status === "skipped" || step.status === "failed" || halted) && (
    <Pill data-overview-plan-step-badge={halted ? stopped : step.status} tone={step.status === "failed" || halted ? "red" : undefined}>{statusLabel}</Pill>
  );
  return (
    <div data-overview-plan-step={index} data-overview-plan-step-status={halted ? stopped : step.status} className={cx("flex min-w-0 gap-2 py-1", wrap ? "items-start" : "items-center")}>
      <span className={cx("flex w-4 shrink-0 justify-center", wrap && "h-[1lh] items-center text-xs")}>
        {step.status === "done" ? (
          <Icon name="check" size={13} className="text-green" />
        ) : halted || step.status === "failed" ? (
          <StoppedMark />
        ) : step.status === "in_progress" ? (
          <StatusMark state="working" size="sm" label={false} />
        ) : step.status === "skipped" ? (
          <Icon name="minus" size={13} className="text-ink-3" />
        ) : (
          <StatusMark state="idle" size="sm" label={false} />
        )}
      </span>
      <span className="sr-only">{statusLabel}</span>
      <span
        className={cx(
          "min-w-0 flex-1 text-xs", wrap ? "[overflow-wrap:anywhere]" : "truncate",
          step.status === "done"
            ? "text-ink-2 line-through"
            : halted
              ? "text-ink"
            : step.status === "in_progress"
              ? "font-medium text-ink"
              : step.status === "failed"
                ? "font-medium text-red"
                : step.status === "skipped"
                  ? "text-ink-3 line-through"
                  : "text-ink-2",
        )}
        title={wrap ? undefined : step.text}
      >
        {step.text}
      </span>
      {wrap && badge ? <span className="flex h-[1lh] shrink-0 items-center text-xs">{badge}</span> : badge}
    </div>
  );
}

/** `wrap`: a long step takes as many lines as it needs, with its mark and badge on the first, where a touch screen has no
 *  other way to read it whole. Without it, a step is one cut line. */
export function PlanStepRows({ steps, stopped, wrap }: { steps: readonly PlanStep[]; stopped?: StoppedState; wrap?: boolean }) {
  return <>{steps.map((step, index) => <PlanStepRow key={`${index}:${step.text}`} step={step} index={index} stopped={stopped} wrap={wrap} />)}</>;
}
