// Settings › Labs "Workflow progress by phase" (#30401): the live Before / After miniature beside the switch
// (docs/design/PRINCIPLES.md, "Visual and layout switches"). Both sides draw one sample run of three phases in the
// design system's tokens and the run bar's own part colors, with no image asset; the side the switch selects is ringed
// and marked current. Nothing moves, so reduced motion needs nothing of its own.
import { t } from "../../i18n";
import { cx } from "../../ui/atoms";
import { PART } from "../chat/WorkflowCard";

const surface = "mt-2 rounded-control border border-line bg-inset p-2.5 text-submeta leading-snug text-ink-2";
type Part = keyof typeof PART;
// a sample run: Scan 5 done and 1 failed of 6, Verify 1 done, 4 running and 1 failed of 6, Report not started
const STRIP: Part[] = ["done", "done", "done", "failed", "done", "done", "done", "running", "running", "running", "failed", "running"];
const PHASES: { key: string; parts: [Part, number][]; count: string }[] = [
  { key: "workflow_preview_phase_1", parts: [["done", 5 / 6], ["failed", 1 / 6]], count: "5/6" },
  { key: "workflow_preview_phase_2", parts: [["done", 1 / 6], ["running", 4 / 6], ["failed", 1 / 6]], count: "1/6+" },
  { key: "workflow_preview_phase_3", parts: [], count: "" },
];

function Bar({ parts, run }: { parts: [Part, number][]; run?: boolean }) {
  return (
    <span className={cx("flex min-w-0 flex-1 overflow-hidden rounded-full bg-field", run ? "h-1.5" : "h-1")}>
      {parts.map(([p, size], i) => <span key={i} className={PART[p]} style={{ width: `${size * 100}%` }} />)}
    </span>
  );
}

function Side({ label, current, children }: { label: string; current: boolean; children: React.ReactNode }) {
  return (
    <div
      data-preview-side={current ? "current" : undefined}
      aria-current={current ? "true" : undefined}
      className={cx("flex min-w-0 flex-col gap-1.5 rounded-control bg-surface p-2", current ? "ring-1 ring-accent" : "border border-line")}
    >
      <span className={cx("text-submeta font-medium", current ? "text-accent-ink" : "text-ink-3")}>{label}</span>
      <div aria-hidden className="flex min-w-0 flex-col gap-1 text-submeta leading-tight tabular-nums">{children}</div>
    </div>
  );
}

export function WorkflowBarsPreview({ on }: { on: boolean }) {
  const name = t("settings-labs.workflow_preview_phase_2");
  return (
    <div className={surface} data-settings-preview="workflow-bars" data-preview-value={on ? "on" : "off"}>
      <p className="mb-1.5 font-medium">{t("settings-labs.preview")}</p>
      <p className="sr-only">{t(on ? "settings-labs.workflow_preview_on" : "settings-labs.workflow_preview_off")}</p>
      <div className="grid grid-cols-2 gap-2">
        <Side label={t("settings-labs.workflow_preview_before")} current={!on}>
          <span className="truncate text-ink-3">{t("chat-subagentcard.workflow_progress_line", { phase: name, done: 8, total: 12 })}</span>
          <span className="flex flex-wrap gap-0.5">{STRIP.map((p, i) => <span key={i} className={cx("size-1.5 rounded-xs", PART[p])} />)}</span>
        </Side>
        <Side label={t("settings-labs.workflow_preview_after")} current={on}>
          {PHASES.map((ph) => (
            <span key={ph.key} className="flex min-w-0 items-center gap-1.5">
              <span className="w-14 shrink-0 truncate text-ink-3">{t(`settings-labs.${ph.key}`)}</span>
              <Bar parts={ph.parts} />
              <span className="w-7 shrink-0 text-right text-ink-3">{ph.count}</span>
            </span>
          ))}
          <span className="flex min-w-0 items-center gap-1.5 font-medium">
            <span className="w-14 shrink-0 truncate text-ink-2">{t("lib-workflows.all_agents")}</span>
            <Bar run parts={[["done", 6 / 12], ["running", 4 / 12], ["failed", 2 / 12]]} />
            <span className="w-7 shrink-0 text-right text-ink-2">6/12+</span>
          </span>
        </Side>
      </div>
    </div>
  );
}
