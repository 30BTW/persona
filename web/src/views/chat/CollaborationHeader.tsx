import { DisclosureHeader } from "../../ui/DisclosureSection";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { StatusMark } from "../../ui/StatusMark";
import { collaborationAgentName, markId } from "../../lib/agent-kind";
import { replyModelName } from "../../lib/model-change";
import { t } from "../../i18n";

export function CollaborationHeader({
  name, kind, quiet = false, running, failed, open, onToggle, meta, status, controls, roleActivity, title, binding,
}: {
  name: string;
  kind: "role" | "source";
  /** A transcript round uses the quiet disclosure row, at home inside a larger fold or on its own. */
  quiet?: boolean;
  running: boolean;
  failed?: boolean;
  open: boolean;
  onToggle: () => void;
  meta?: string;
  status?: string;
  controls?: string;
  roleActivity?: boolean;
  title?: string;
  binding?: { label: string; model?: string };
}) {
  if (kind === "role" && roleActivity) {
    const state = running ? "working" : failed ? "error" : "done";
    const stateLabel = t(`chat-supervision.activity_${state}`);
    const role = `@${name.replace(/^@+/, "")}`;
    const label = [role, binding?.label].filter(Boolean).join(" · ");
    const chip = <span data-role-activity-binding title={[label, binding?.model].filter(Boolean).join(" · ")}
      className="max-w-full min-w-0 truncate rounded-chip bg-field px-1.5 font-medium text-ink-2">{label}</span>;
    return (
      <button type="button" aria-expanded={open} aria-controls={controls} onClick={onToggle}
        data-testid={title ? "role-activity-card-toggle" : undefined}
        className={cx("flex min-h-11 w-full min-w-0 items-center gap-2.5 px-3.5 py-2 text-left text-label text-ink-2 hover:bg-hover focus-visible:outline-accent",
          title ? "bg-transparent focus-visible:-outline-offset-2" : "rounded-control")}>
        <span className="flex size-5 shrink-0 items-center justify-center"><StatusMark state={state} size="sm" label={false} /></span>
        {title ? <span className="flex min-w-0 flex-1 flex-col items-start gap-0.5">
          <span title={title} className="w-full min-w-0 truncate text-meta leading-5 font-medium text-ink">{title}</span>
          {chip}
        </span> : chip}
        <span title={status || stateLabel} className={cx("min-w-0 truncate text-ink-3", title ? "shrink-0" : "flex-1", state === "error" && "text-red")}>{status || stateLabel}</span>
        <span className="flex size-5 shrink-0 items-center justify-center"><Icon name="chevron" size={14} stroke={2.2} className={cx("text-ink-3", open && "rotate-180")} /></span>
      </button>
    );
  }
  return (
    <DisclosureHeader open={open} onToggle={onToggle} controls={controls} chevronSize={14}
      chevronClassName="text-ink-3"
      className={cx(
        "flex min-h-8 w-full min-w-0 items-center gap-2 rounded-control px-2.5 py-1 text-[length:var(--chat-secondary)] whitespace-nowrap text-ink-2 hover:bg-hover focus-visible:ring-2 focus-visible:ring-accent enabled:active:bg-hover-2 pointer-coarse:min-h-11",
        !quiet && "border border-line bg-surface hover:border-line-strong aria-expanded:border-line-strong aria-expanded:bg-inset aria-expanded:hover:bg-hover",
      )}>
      <span title={name} className={cx("max-w-1/2 min-w-0 shrink-0 truncate rounded-full px-1.5 py-0.5 font-medium",
        kind === "role" ? "bg-accent-tint text-accent-ink" : "bg-inset text-ink-2")}>{kind === "role" ? `@${name.replace(/^@+/, "")}` : name}</span>
      <span aria-hidden className="text-ink-3">{" · "}</span>
      <span title={status} className={cx("min-w-0 truncate", failed && "text-red")}>{status ?? t(failed ? "chat-lines.background_failed" : running ? "chat-lines.background_running" : "chat-lines.background_done")}</span>
      {meta && <span className="ms-auto min-w-0 flex-1 truncate text-end text-label text-ink-3 max-sm:hidden">{meta}</span>}
    </DisclosureHeader>
  );
}

/** Name the recorded engine where available, or use the recorded reply model by itself. */
export function roleActivityBinding(launcher?: string, model?: string) {
  const modelName = model ? replyModelName(model) : undefined;
  if (!launcher?.trim()) return modelName ? { label: modelName } : undefined;
  const label = markId(launcher) === "agy" ? t("chat-supervision.engine_agy") : collaborationAgentName(launcher);
  return { label, model: modelName };
}
