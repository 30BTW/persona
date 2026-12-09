import { DisclosureHeader } from "../../ui/DisclosureSection";
import { t } from "../../i18n";

export function CollaborationHeader({
  name, running, failed, open, onToggle, meta, status, controls,
}: {
  name: string;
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
      className="flex min-h-8 w-full min-w-0 items-center gap-2 rounded-control border border-line bg-surface px-2.5 py-1 text-[length:var(--chat-secondary)] whitespace-nowrap text-ink-2 hover:border-line-strong hover:bg-hover focus-visible:ring-2 focus-visible:ring-accent enabled:active:bg-hover-2 aria-expanded:border-line-strong aria-expanded:bg-inset aria-expanded:hover:bg-hover pointer-coarse:min-h-11">
      <span className="max-w-1/2 min-w-0 shrink-0 truncate rounded-full bg-accent-tint px-1.5 py-0.5 font-medium text-accent-ink">@{name.replace(/^@/, "")}</span>
      <span aria-hidden className="text-ink-3">{" · "}</span>
      <span className={failed ? "min-w-0 truncate text-red" : "min-w-0 truncate"}>{status ?? t(failed ? "chat-lines.background_failed" : running ? "chat-lines.background_running" : "chat-lines.background_done")}</span>
      {meta && <span className="ms-auto min-w-0 flex-1 truncate text-end text-label text-ink-3 max-sm:hidden">{meta}</span>}
    </DisclosureHeader>
  );
}
