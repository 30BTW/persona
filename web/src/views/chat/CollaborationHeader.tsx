import { DisclosureHeader } from "../../ui/DisclosureSection";
import { cx } from "../../ui/atoms";
import { t } from "../../i18n";

export function CollaborationHeader({
  name, kind, quiet = false, running, failed, open, onToggle, meta, status, controls,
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
}) {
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
