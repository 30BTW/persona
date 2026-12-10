import { lazy, Suspense, useId, useMemo } from "react";
import { isRelayContext, sourceLabel } from "../../lib/message-source";
import { parseUserText } from "../../lib/turns";
import type { UserMessage } from "../../lib/turns";
import { getState } from "../../lib/store";
import { navigate } from "../../lib/router";
import { conversationPage } from "../../lib/conversation-page";
import { t } from "../../i18n";
import { cx } from "../../ui/atoms";
import { CollaborationHeader, roleActivityBinding } from "./CollaborationHeader";
import { parseSupervisionPrompt, supervisionTriggerLabel } from "./supervision-prompt";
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
import { hasSystemEventSummary } from "./system-event-summary";

export type SourceProps = {
  msg: UserMessage;
  mid: string;
  sid: string;
  roleActivity?: { live: boolean; failed: boolean; launcher?: string; model?: string };
};

/** A folded text's last line fading (the class LinkPanel's fold already ships, so it costs the first screen nothing). */
export const FADE = "[mask-image:linear-gradient(to_bottom,black_70%,transparent)]";

// Keep the scheduled-task disclosure and system-event summary card off the startup path.
const ScheduledTaskMessage = lazy(() => import("./ScheduledTaskMessage"));
const SystemEventSummaryText = lazy(() => import("./SystemEventSummaryCard"));
const SupervisionInput = lazy(() => import("./SupervisionInput"));

/** Opens the conversation a relayed message came from (#23779). The lookup happens on press, not on every store
 *  change: first a session row with that id on any computer (the page names its machine), then the assistant's own
 *  main conversation when the id is it, and finally the plain Persona page of that id (the page asks the hub for the
 *  exact row, as conversationPage documents). */
export function openSourceConversation(conversationId: string): void {
  if (!conversationId) return;
  const state = getState();
  const row = [...Object.values(state.sessions).flat(), ...state.sessionSummaries].find((s) => s.session_id === conversationId);
  if (row) {
    // The row is the authoritative location of the source conversation; name its computer so the page opens the
    // exact row even in a single-manager roster (conversationPage otherwise drops the machine for the plain route).
    navigate(conversationPage(conversationId, row.machine_id || undefined, row.manager, undefined, Boolean(row.machine_id)));
    return;
  }
  if (state.assistant?.main === conversationId) {
    navigate({ name: "persona", sid: conversationId });
    return;
  }
  navigate({ name: "persona", sid: conversationId });
}

/** Relayed words and automatic inputs are sources in one chat, never participants or user bubbles. */
export function SourceMessage(props: SourceProps) {
  if (props.msg.source?.kind === "scheduled_task") {
    return <Suspense fallback={<div className="h-24" aria-hidden="true" />}><ScheduledTaskMessage {...props} /></Suspense>;
  }
  if (props.msg.source?.kind === "supervision" && props.roleActivity) {
    return <SupervisionRoleActivity {...props} activity={props.roleActivity} />;
  }
  return <RelayedSourceMessage {...props} />;
}

function SupervisionRoleActivity({ msg, mid, sid, activity }: SourceProps & { activity: NonNullable<SourceProps["roleActivity"]> }) {
  const { scope } = useChatContext();
  const detail = useId();
  const [open, setOpen] = useExpanded(`${scope}source:${msg.id}`);
  const input = msg.injected?.detail || msg.rawInput?.find((item) => item.kind === "text")?.text || msg.text;
  const tasks = useMemo(() => parseSupervisionPrompt(input), [input]);
  const task = tasks?.[0];
  const name = t("chat-messages.source_supervision");
  const title = tasks && tasks.length > 1 ? t("chat-supervision.activity_tasks", { count: tasks.length })
    : task ? (task.signal === "review" ? t("chat-supervision.activity_review", { title: task.title })
      : t("chat-supervision.activity_task", { title: task.title, signal: supervisionTriggerLabel(task) }))
    : t("chat-supervision.activity_title");
  const conversation = msg.source?.conversation_id;
  const contexts = msg.contexts.filter((context) => context.kind !== "message-source" && !isRelayContext(context));
  const ids = [msg.id, ...msg.images.map((item) => item.id)];
  useReveal(scope, ids, () => {
    if (open) return;
    setOpen(true);
    return () => setOpen(false);
  });
  return <section className="min-w-0 overflow-hidden rounded-card bg-surface shadow-card" data-role-activity-card data-message-source="supervision" data-items={ids.join(" ")}>
    <CollaborationHeader kind="role" roleActivity name={name} title={title} running={activity.live} failed={activity.failed}
      binding={roleActivityBinding(activity.launcher, activity.model)} open={open} controls={detail} onToggle={() => setOpen((value) => !value)} />
    <div id={detail} hidden={!open} className="flex min-w-0 flex-col gap-2 border-t border-line px-3.5 py-2.5">
      {open && <>
        <Suspense fallback={null}>
          {tasks || msg.rawInput?.length ? <SupervisionInput embedded items={msg.rawInput ?? []} mid={mid} sid={sid}
            tasks={msg.rawInput?.some((item) => item.full_size) ? undefined : tasks} />
            : <MarkdownOnDemand text={keepLineBreaks(input || msg.injected?.line || "")} mid={mid} small />}
        </Suspense>
        {conversation && <button type="button" className="self-start text-label text-accent-ink hover:underline"
          onClick={() => openSourceConversation(conversation)}>{t("chat-messages.open_source_conversation", { name })}</button>}
        {contexts.length > 0 && <ContextGroup contexts={contexts} align="start" />}
        {msg.images.length > 0 && <div className="flex flex-wrap gap-1.5">{msg.images.map((image) => <Thumb key={image.id} item={image} mid={mid} sid={sid} />)}</div>}
        {msg.photos && <AttachedPhotos paths={msg.photos} mid={mid} sid={sid} />}
        {msg.files && <LazyFileCards files={msg.files} mid={mid} />}
      </>}
    </div>
  </section>;
}

function RelayedSourceMessage({ msg, mid, sid }: SourceProps) {
  const { scope } = useChatContext();
  const [open, setOpen] = useExpanded(`${scope}source:${msg.id}`);
  const full = useFullText(msg.injected ? undefined : msg.rawInput?.find((item) => item.kind === "text" && item.full_size), mid, sid);
  // a scheduled task's prompt stays out of the main conversation while background rounds fold (promptHidden)
  const text = msg.injected ? (msg.promptHidden ? "" : msg.injected.detail) || msg.injected.line : full.text ? parseUserText(full.text).text : msg.text;
  const hasSummary = hasSystemEventSummary(text);
  // folded, the words are clamped to three whole lines (line-clamp counts them across the Markdown's paragraphs; a
  // height cut halved one, #23466); past them (measured, or by their length before a layout) the shared fold's "Show
  // full text" goes under them and the last line fades (DESIGN_SYSTEM 3.10.1). Both classes already ship (first screen).
  const clamp = useClamped<HTMLDivElement>(open || hasSummary, "y", text);
  const long = !hasSummary && (clamp.cut || text.length > 180 || text.split("\n").length > 3);
  useReveal(scope, [msg.id], () => {
    if (open) return;
    setOpen(true);
    return () => setOpen(false);
  });
  const label = sourceLabel(msg.source!);
  const role = msg.source!.kind === "supervision";
  const header = role ? `@${label}` : label;
  const headerClass = cx("chat-source-label", role && "text-accent-ink");
  const contexts = (full.text ? parseUserText(full.text).contexts : msg.contexts).filter((context) => context.kind !== "message-source" && !isRelayContext(context));
  const promoted = msg.promotedRelay === true;
  const collapsed = promoted && !open;
  return (
    <div className="chat-source" data-message-source={msg.source!.kind} data-source-conversation={msg.source!.conversation_id} data-items={[msg.id, ...msg.images.map((item) => item.id)].join(" ")}>
      {(!msg.continuedSource || promoted) && (
        msg.source!.conversation_id ? (
          <button
            type="button"
            data-source-conversation-open={msg.source!.conversation_id}
            className={cx(headerClass, "chat-source-label-button")}
            title={t("chat-messages.open_source_conversation", { name: label })}
            aria-label={t("chat-messages.open_source_conversation", { name: label })}
            onClick={() => openSourceConversation(msg.source!.conversation_id!)}
          >
            {header}
          </button>
        ) : (
          <span className={headerClass} title={label}>{header}</span>
        )
      )}
      {!collapsed && <div ref={clamp.ref} className={cx("chat-source-body", !open && !hasSummary && "line-clamp-3", !open && !hasSummary && clamp.cut && FADE)} data-source-folded={long && !open || undefined}>
        {hasSummary ? (
          <Suspense fallback={<div className="h-16" aria-hidden="true" />}>
            <SystemEventSummaryText text={text} mid={mid} />
          </Suspense>
        ) : (
          <MarkdownOnDemand text={keepLineBreaks(text)} mid={mid} small />
        )}
      </div>}
      {(long || promoted) && <DisclosureButton kind="full" open={open} onToggle={() => setOpen((value) => !value)} />}
      {!collapsed && <>
        {contexts.length > 0 && <ContextGroup contexts={contexts} align="start" />}
        {msg.images.length > 0 && <div className="flex flex-wrap gap-1.5">{msg.images.map((image) => <Thumb key={image.id} item={image} mid={mid} sid={sid} />)}</div>}
        {msg.photos && <AttachedPhotos paths={msg.photos} mid={mid} sid={sid} />}
        {msg.files && <LazyFileCards files={msg.files} mid={mid} />}
        {!msg.injected && full.more}
      </>}
    </div>
  );
}
