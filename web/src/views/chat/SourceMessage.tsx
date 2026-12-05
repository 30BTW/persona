import { lazy, Suspense } from "react";
import { isRelayContext, sourceLabel } from "../../lib/message-source";
import { parseUserText } from "../../lib/turns";
import type { UserMessage } from "../../lib/turns";
import { cx } from "../../ui/atoms";
import { DisclosureButton } from "../../ui/Disclosure";
import { MarkdownOnDemand } from "../../ui/MarkdownOnDemand";
import { useClamped } from "../../ui/use-clamped";
import { useChatContext } from "./chat-context";
import { useExpanded } from "./expanded";
import { useFullText } from "./FullText";
import { keepLineBreaks } from "./Messages";
import { useReveal } from "./search-reveal";
import { AttachedPhotos } from "./LazyPhotos";
import { LazyFileCards } from "./LazyFileCards";
import { Thumb } from "./Steps";
import { ContextGroup } from "./ContextGroup";

export type SourceProps = { msg: UserMessage; mid: string; sid: string };

/** A folded text's last line fading (the class LinkPanel's fold already ships, so it costs the first screen nothing). */
export const FADE = "[mask-image:linear-gradient(to_bottom,black_70%,transparent)]";

// Keep the scheduled-task disclosure off the startup path for chats without one.
const ScheduledTaskMessage = lazy(() => import("./ScheduledTaskMessage"));

/** Relayed words and automatic inputs are sources in one chat, never participants or user bubbles. */
export function SourceMessage(props: SourceProps) {
  if (props.msg.source?.kind === "scheduled_task") {
    return <Suspense fallback={<div className="h-24" aria-hidden="true" />}><ScheduledTaskMessage {...props} /></Suspense>;
  }
  return <RelayedSourceMessage {...props} />;
}

function RelayedSourceMessage({ msg, mid, sid }: SourceProps) {
  const { scope } = useChatContext();
  const [open, setOpen] = useExpanded(`${scope}source:${msg.id}`);
  const full = useFullText(msg.injected ? undefined : msg.rawInput?.find((item) => item.kind === "text" && item.full_size), mid, sid);
  // a scheduled task's prompt stays out of the main conversation while background rounds fold (promptHidden)
  const text = msg.injected ? (msg.promptHidden ? "" : msg.injected.detail) || msg.injected.line : full.text ? parseUserText(full.text).text : msg.text;
  // folded, the words are clamped to three whole lines (line-clamp counts them across the Markdown's paragraphs; a
  // height cut halved one, #23466); past them (measured, or by their length before a layout) the shared fold's "Show
  // full text" goes under them and the last line fades (DESIGN_SYSTEM 3.10.1). Both classes already ship (first screen).
  const clamp = useClamped<HTMLDivElement>(open, "y", text);
  const long = clamp.cut || text.length > 180 || text.split("\n").length > 3;
  useReveal(scope, [msg.id], () => {
    if (open) return;
    setOpen(true);
    return () => setOpen(false);
  });
  const label = sourceLabel(msg.source!);
  const contexts = (full.text ? parseUserText(full.text).contexts : msg.contexts).filter((context) => context.kind !== "message-source" && !isRelayContext(context));
  const promoted = msg.promotedRelay === true;
  const collapsed = promoted && !open;
  return (
    <div className="chat-source" data-message-source={msg.source!.kind} data-source-conversation={msg.source!.conversation_id} data-items={[msg.id, ...msg.images.map((item) => item.id)].join(" ")}>
      {(!msg.continuedSource || promoted) && <span className="chat-source-label" title={label}>@{label}</span>}
      {!collapsed && <div ref={clamp.ref} className={cx("chat-source-body", !open && "line-clamp-3", !open && clamp.cut && FADE)} data-source-folded={long && !open || undefined}>
        <MarkdownOnDemand text={keepLineBreaks(text)} mid={mid} small />
      </div>}
      {(long || promoted) && <DisclosureButton kind="full" open={open} onToggle={() => setOpen((value) => !value)} />}
      {!collapsed && <>
        {contexts.length > 0 && <ContextGroup contexts={contexts} />}
        {msg.images.length > 0 && <div className="flex flex-wrap gap-1.5">{msg.images.map((image) => <Thumb key={image.id} item={image} mid={mid} sid={sid} />)}</div>}
        {msg.photos && <AttachedPhotos paths={msg.photos} mid={mid} sid={sid} />}
        {msg.files && <LazyFileCards files={msg.files} mid={mid} />}
        {!msg.injected && full.more}
      </>}
    </div>
  );
}
