import { useRpgRoleIcons } from "../../ui/RpgRoleIcon";
import { lazy, Suspense, useId, useMemo } from "react";
import { inboxForwardFallback, isRelayContext, sourceLabel } from "../../lib/message-source";
import { parseUserText } from "../../lib/turns";
import type { UserMessage } from "../../lib/turns";
import { getState } from "../../lib/store";
import { navigate } from "../../lib/router";
import { conversationPage } from "../../lib/conversation-page";
import { clock } from "../../lib/format";
import { useCollaborationRole } from "../../lib/use-collaboration-role";
import { t } from "../../i18n";
import { cx } from "../../ui/atoms";
import { CollaborationHeader, ROLE_ACTIVITY_SURFACE, roleActivityBinding } from "./CollaborationHeader";
import { readSupervisionPrompt, supervisionFallbackText, supervisionTriggerLabel } from "./supervision-prompt";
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

/** The words of a supervision input without a reader for it, without the markup written for the model. */
function supervisionWords(text: string): string {
  const { title, body } = supervisionFallbackText(text);
  return [title, body].filter(Boolean).join("\n\n");
}

function SupervisionRoleActivity({ msg, mid, sid, activity }: SourceProps & { activity: NonNullable<SourceProps["roleActivity"]> }) {
  const { scope, manager } = useChatContext();
  const detail = useId();
  const [open, setOpen] = useExpanded(`${scope}source:${msg.id}`);
  const input = msg.injected?.detail || msg.rawInput?.find((item) => item.kind === "text")?.text || msg.text;
  const prompt = useMemo(() => readSupervisionPrompt(input), [input]);
  const task = prompt?.tasks[0];
  const rpgIcons = useRpgRoleIcons();
  const builtInName = t("chat-messages.source_supervision");
  const role = useCollaborationRole(true, { handle: "supervise", builtInName, engine: activity.launcher }, manager);
  // A stored digest may list only its first tasks: the title counts them all.
  const title = prompt && prompt.count > 1 ? t("chat-supervision.activity_tasks", { count: prompt.count })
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
  return <section className={cx("min-w-0 overflow-hidden", ROLE_ACTIVITY_SURFACE)} data-role-activity-card data-message-source="supervision" data-items={ids.join(" ")}>
    <CollaborationHeader leading={rpgIcons && <rpgIcons.RpgRoleIcon role="watcher-eye" size={26} decorative />} kind="role" roleActivity name={role.name} title={title} running={activity.live} failed={activity.failed}
      binding={roleActivityBinding(role.engine, activity.model)} meta={clock(msg.ts)} open={open} controls={detail} onToggle={() => setOpen((value) => !value)} />
    <div id={detail} hidden={!open} className="flex min-w-0 flex-col gap-2 border-t border-line px-3.5 py-2.5">
      {open && <>
        <Suspense fallback={null}>
          {prompt || msg.rawInput?.length ? <SupervisionInput embedded items={msg.rawInput ?? []} mid={mid} sid={sid}
            prompt={msg.rawInput?.some((item) => item.full_size) ? undefined : prompt} />
            : <MarkdownOnDemand text={keepLineBreaks(supervisionWords(input || msg.injected?.line || ""))} mid={mid} small />}
        </Suspense>
        {conversation && <button type="button" className="self-start text-label text-accent-ink hover:underline"
          onClick={() => openSourceConversation(conversation)}>{t("chat-messages.open_source_conversation", { name: role.name ?? builtInName })}</button>}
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
  const source = msg.source!;
  const promoted = msg.promotedRelay === true;
  const collapsed = promoted && !open;
  const detail = useId();
  const cut = !msg.injected || promoted ? msg.rawInput?.find((item) => item.kind === "text" && item.full_size) : undefined;
  const full = useFullText(cut, mid, sid);
  const original = full.text || (promoted && msg.injected && !msg.injected.detail ? msg.rawInput?.[0]?.text : undefined);
  const parsed = !collapsed && original ? parseUserText(original) : undefined;
  // A folded scheduled prompt stays hidden in its trace. Promoted sources disclose their original on request.
  const prompt = msg.promptHidden && !promoted ? undefined : msg.injected?.detail;
  const text = collapsed ? "" : parsed?.text ?? (prompt || (msg.injected?.line ?? msg.text));
  const hasSummary = !promoted && hasSystemEventSummary(text);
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
  const label = sourceLabel(promoted && !source.title && msg.injected?.title ? { ...source, title: msg.injected.title } : source);
  const role = source.kind === "supervision";
  const rpgIcons = useRpgRoleIcons();
  const fallback = promoted && source.kind === "notice" && inboxForwardFallback(msg.text);
  const header = role ? `@${label}` : fallback ? `${t("assistant-tasks.inbox_forward_status_fallback")} · ${label}` : label;
  const headerClass = cx("chat-source-label", role && "text-accent-ink", promoted && "min-w-0");
  const contexts = (parsed?.contexts ?? msg.contexts).filter((context) => context.kind !== "message-source" && !isRelayContext(context));
  const caption = role && rpgIcons ? <span className="inline-flex items-center gap-1.5"><rpgIcons.RpgRoleIcon role="watcher-eye" size={26} decorative />{header}</span> : header;
  const sourceHeader = (!msg.continuedSource || promoted) && (source.conversation_id ? (
    <button
      type="button"
      data-source-conversation-open={source.conversation_id}
      className={cx(headerClass, "chat-source-label-button")}
      title={t("chat-messages.open_source_conversation", { name: label })}
      aria-label={t("chat-messages.open_source_conversation", { name: label })}
      onClick={() => openSourceConversation(source.conversation_id!)}
    >
      {caption}
    </button>
  ) : <span className={headerClass} title={header}>{caption}</span>);
  const toggle = (long || promoted) && <DisclosureButton kind="full" open={open}
    className={promoted ? "ml-auto shrink-0 whitespace-nowrap" : undefined} controls={promoted ? detail : undefined}
    onToggle={() => {
      if (!open && promoted && cut) void full.getText().catch(() => {});
      setOpen((value) => !value);
    }} />;
  return (
    <div className={cx("chat-source", promoted && "py-1.5")} data-message-source={source.kind} data-source-conversation={source.conversation_id} data-items={[msg.id, ...msg.images.map((item) => item.id)].join(" ")}>
      {promoted ? <div className="flex w-full min-w-0 items-center gap-2">{sourceHeader}{toggle}</div> : sourceHeader}
      {collapsed && <div id={detail} hidden />}
      {!collapsed && <div id={promoted ? detail : undefined} ref={clamp.ref} className={cx("chat-source-body", !open && !hasSummary && "line-clamp-3", !open && !hasSummary && clamp.cut && FADE)} data-source-folded={long && !open || undefined}>
        {hasSummary ? (
          <Suspense fallback={<div className="h-16" aria-hidden="true" />}>
            <SystemEventSummaryText text={text} mid={mid} />
          </Suspense>
        ) : (
          <MarkdownOnDemand text={keepLineBreaks(text)} mid={mid} small />
        )}
      </div>}
      {!promoted && toggle}
      {!collapsed && <>
        {contexts.length > 0 && <ContextGroup contexts={contexts} align="start" />}
        {msg.images.length > 0 && <div className="flex flex-wrap gap-1.5">{msg.images.map((image) => <Thumb key={image.id} item={image} mid={mid} sid={sid} />)}</div>}
        {msg.photos && <AttachedPhotos paths={msg.photos} mid={mid} sid={sid} />}
        {msg.files && <LazyFileCards files={msg.files} mid={mid} />}
        {full.more}
      </>}
    </div>
  );
}
