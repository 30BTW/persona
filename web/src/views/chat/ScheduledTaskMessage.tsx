import { useRpgRoleIcons } from "../../ui/RpgRoleIcon";
import { useLayoutEffect, useMemo, useRef, useState } from "react";
import { isRelayContext, sourceLabel } from "../../lib/message-source";
import { parseUserText } from "../../lib/turns";
import { cx } from "../../ui/atoms";
import { DisclosureButton } from "../../ui/Disclosure";
import { Icon } from "../../ui/icons";
import { useChatContext } from "./chat-context";
import { ContextGroup } from "./ContextGroup";
import { useExpanded } from "./expanded";
import { useFullText } from "./FullText";
import { useReveal } from "./search-reveal";
import { FADE, type SourceProps } from "./SourceMessage";

/** A Codex-style automation input: two lines that cannot scroll, with the rest behind a disclosure. */
export default function ScheduledTaskMessage({ msg, mid, sid }: SourceProps) {
  const rpgIcons = useRpgRoleIcons();
  const { scope } = useChatContext();
  const [open, setOpen] = useExpanded(`${scope}source:${msg.id}`);
  const item = msg.rawInput?.find((part) => part.id === msg.id);
  const full = useFullText(item, mid, sid);
  // Its words are read as every other bubble reads them: a script's send to a terminal leads with its message-source
  // block, which is the label above and never text, and a context it quotes is a chip (#26843).
  const parsed = useMemo(() => (item ? parseUserText(full.text) : undefined), [item, full.text]);
  const text = parsed ? parsed.text : msg.text;
  const contexts = (parsed ? parsed.contexts : msg.contexts).filter((context) => context.kind !== "message-source" && !isRelayContext(context));
  const preview = useRef<HTMLDivElement>(null);
  const [overflow, setOverflow] = useState<boolean>();
  useLayoutEffect(() => {
    const el = preview.current;
    if (!el || open) return;
    const measure = () => {
      if (el.clientHeight > 0) setOverflow(el.scrollHeight > el.clientHeight + 1);
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    observer.observe(el);
    return () => observer.disconnect();
  }, [text, open]);
  const long = open || !!full.more || (overflow ?? (text.length > 90 || text.split("\n").length > 2));
  useReveal(scope, [msg.id], () => {
    if (open) return;
    setOpen(true);
    return () => setOpen(false);
  });
  return (
    <div className="ml-auto flex w-fit max-w-[min(100%,488px)] min-w-0 flex-col items-end gap-1.5" data-message-source="scheduled_task" data-items={msg.id}>
      <span className={cx("flex max-w-full items-center text-right text-[length:var(--chat-secondary)] text-ink-3", rpgIcons ? "gap-1.5" : "gap-1")}>
        {rpgIcons ? <rpgIcons.RpgRoleIcon role="courier" size={26} decorative /> : <Icon name="clock" size={13} className="shrink-0" />}
        {sourceLabel(msg.source!)}
      </span>
      {contexts.length > 0 && <ContextGroup contexts={contexts} />}
      <div className="min-w-0 rounded-card bg-neutral-bubble px-4 py-2.5 text-ink" data-disclosure-anchor>
        <div ref={preview} className={cx("text-[length:var(--chat-body)] leading-[1.6] whitespace-pre-wrap [overflow-wrap:anywhere]", !open && "line-clamp-2 overflow-clip", !open && long && FADE)} data-scheduled-body data-source-folded={!open && long || undefined}>{text}</div>
        {open && full.more}
        {long && <DisclosureButton kind="full" open={open} onToggle={() => setOpen((value) => !value)} className="mt-1.5" />}
      </div>
    </div>
  );
}
