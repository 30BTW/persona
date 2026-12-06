import type { TodoJourney, TodoJourneyTarget } from "./journey-client";
import { journeyActionText, journeyActionTone, journeyAgeText, journeyReasonText, journeyStageSteps, journeyTarget, journeyWaitDetail } from "./journey-model";
import { t } from "../../../i18n";
import { Button, cx } from "../../../ui/atoms";
import { scrollBehavior } from "../../../ui/stream/motion";

const TONE_TEXT = {
  accent: "text-accent-ink",
  green: "text-green",
  orange: "text-orange",
  red: "text-red",
  muted: "text-ink-3",
} as const;

const TONE_BADGE = {
  accent: "bg-accent-tint text-accent-ink",
  green: "bg-green-tint text-green",
  orange: "bg-orange-tint text-orange",
  red: "bg-red-tint text-red",
  muted: "bg-field text-ink-3",
} as const;

export function focusJourneyTarget(target: TodoJourneyTarget): boolean {
  const primary = journeyTarget(target);
  const ids = target === "decision" ? [primary, "todo-decisions"] : target === "wait" ? [primary, "todo-detail-focus-banner"] : [primary];
  for (const id of ids) {
    if (!id) continue;
    const element = document.querySelector<HTMLElement>(`[data-testid="${id}"]`);
    if (!element) continue;
    element.scrollIntoView({ block: "center", behavior: scrollBehavior() });
    const focusable = element.matches("button, input, textarea, select, a[href], [tabindex]")
      ? element
      : element.querySelector<HTMLElement>("button:not([disabled]), input, textarea, select, a[href], [tabindex]");
    (focusable ?? element).focus({ preventScroll: true });
    return true;
  }
  return false;
}

/** Compact deterministic action strip. It focuses existing controls and never creates a second writeback form. */
export function TodoJourneySummary({ journey, onFocus = focusJourneyTarget }: { journey: TodoJourney; onFocus?: (target: TodoJourneyTarget) => boolean }) {
  const action = journey.next_action;
  const tone = journeyActionTone(action.action);
  const steps = journeyStageSteps(journey.progress);
  const label = journeyActionText(action.action);
  const reason = journeyReasonText(action.reason);
  const waitDetail = journeyWaitDetail(action.wait);
  return (
    <section
      data-testid="todo-journey-summary"
      data-action={action.action}
      data-reason={action.reason}
      aria-label={t("todo-journey.summary_aria")}
      className="mt-3 flex min-w-0 flex-wrap items-center gap-x-2.5 gap-y-1.5 rounded-control border border-line/70 bg-canvas px-2.5 py-2"
    >
      <ol aria-label={t("todo-journey.stage_aria")} className="flex shrink-0 items-center gap-0.5">
        {steps.map((step) => (
          <li
            key={step.stage}
            data-stage={step.stage}
            data-state={step.state}
            title={t(`todos.stage_${step.stage}`)}
            className={cx("h-1.5 w-3.5 rounded-full", step.state === "done" ? "bg-green" : step.state === "current" ? "bg-accent" : "bg-line-strong")}
          />
        ))}
      </ol>
      <p className={cx("min-w-0 flex-1 truncate text-label", TONE_TEXT[tone])} title={[reason, waitDetail].filter(Boolean).join(" · ")}>
        {reason}
        {waitDetail && <span data-testid="todo-journey-wait-detail"> · {waitDetail}</span>}
      </p>
      <span data-testid="todo-journey-age" className={cx("shrink-0 rounded-chip px-1.5 py-0.5 text-submeta tabular-nums", TONE_BADGE[tone])}>
        {journeyAgeText(action.age_seconds)}
      </span>
      {action.target && action.action !== "closed" && (
        <Button
          tone="quiet"
          size="sm"
          testId="todo-journey-action"
          className="h-6 shrink-0 px-2 text-submeta whitespace-nowrap"
          onClick={() => onFocus(action.target)}
        >
          {label}
        </Button>
      )}
    </section>
  );
}
