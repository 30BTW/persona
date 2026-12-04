// The Inbox's History tab (`/inbox?view=history`, #22964; formerly the Notifications page at `/notifications`), lazy:
// what Persona told you (notify_user alerts, scheduled-task pushes and runs, with the hub's handled / unhandled state)
// and the cards and to-do decisions you already answered, newest first (lib/notifications-timeline.ts). Requests still
// waiting are Needs you's and not drawn here; nothing is counted. Unhandled / Handled / All and the kind chips filter it,
// All first; `focus` lands on one record.
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { formatDate, t } from "../../i18n";
import { api, ApiError, credentialOwner, enc, errorText, getToken, subscribeCredentialOwner } from "../../lib/api";
import { useScopedAgentSessions, useScopedInteractions, useScopedMachines, useScopedTodos } from "../../lib/current-assistant";
import { useCachedDirectionNames } from "../../lib/direction-names";
import { ago } from "../../lib/format";
import { chosenManager, onManagerChoice, shownManager, stampedHeaders } from "../../lib/manager-choice";
import {
  buildUnifiedNotifications,
  filterUnifiedNotifications,
  notificationHeldReasonKey,
  runsToFallbackNotifications,
  type AssistantNotification,
  type InteractionHistoryRecord,
  type UnifiedNotificationFilter,
  type UnifiedNotificationItem,
  type UnifiedNotificationLink,
  type UnifiedNotificationTypeFilter,
} from "../../lib/notifications-timeline";
import { isResumed } from "../../lib/reconnect";
import { href, onLinkClick } from "../../lib/router";
import type { Run } from "../../lib/routines";
import { onHubEvent, useStore } from "../../lib/store";
import { userCards } from "../../lib/supervisor-held";
import { Button, cx, Loading, toast, useNow } from "../../ui/atoms";
import { Icon, type IconName } from "../../ui/icons";
import { StatusMark } from "../../ui/StatusMark";

let notificationsScope = 0;
const currentNotificationsScope = () => notificationsScope;
function subscribeNotificationsScope(listener: () => void) {
  const changed = () => {
    notificationsScope++;
    listener();
  };
  const stop = [onManagerChoice(changed), subscribeCredentialOwner(changed)];
  return () => {
    stop.forEach((off) => off());
  };
}

function linkLabel(link: UnifiedNotificationLink): string {
  switch (link.kind) {
    case "conversation":
      return t("notifications.open_conversation");
    case "session":
      return t("notifications.open_session");
    case "todo":
      return t("notifications.open_todo");
    case "request":
      return t("notifications.open_request");
  }
}

function itemTitle(item: UnifiedNotificationItem): string {
  if (item.title) return item.title;
  switch (item.kind) {
    case "interaction":
      return t("notifications.untitled_interaction");
    case "routine_push":
      return t("notifications.untitled_routine");
    default:
      return t("notifications.untitled_notification");
  }
}

function itemTypeBadge(item: UnifiedNotificationItem): { label: string; icon: IconName } {
  switch (item.kind) {
    case "notify_user":
      return { label: t("notifications.type_notify_user"), icon: "bell" };
    case "needs_user":
      return { label: t("notifications.type_needs_user"), icon: "todo" };
    case "interaction":
      return {
        label: item.interactionKind === "question" ? t("notifications.badge_question") : t("notifications.badge_permission"),
        icon: "chat",
      };
    case "routine_push":
      return { label: t("notifications.type_routine_push"), icon: "clock" };
  }
}

// Where a card was answered (answered_via, #22663): which device, extension or chat channel.
function itemAnsweredViaText(item: UnifiedNotificationItem): string | undefined {
  const via = item.answeredVia;
  switch (via?.kind) {
    case "device":
      return via.device?.trim() ? t("notifications.answered_on_device", { device: via.device.trim() }) : t("notifications.answered_on_unnamed_device");
    case "extension":
      return t("notifications.answered_by_extension", { extension: via.extension?.trim() || "?" });
    case "channel": {
      const channel = via.channel === "lark" || via.channel === "feishu" ? t("notifications.channel_lark") : via.channel?.trim() || "?";
      return t("notifications.answered_in_channel", { channel });
    }
    case "token":
      return t("notifications.answered_without_device");
    default:
      return undefined;
  }
}

function itemOutcomeText(item: UnifiedNotificationItem): string | undefined {
  switch (item.outcomeKind) {
    case "answered":
      return item.outcomeText ? t("notifications.outcome_answered", { answer: item.outcomeText }) : t("notifications.outcome_resolved");
    case "answered_by_assistant":
      return item.outcomeText ? t("notifications.outcome_answered_by_assistant", { answer: item.outcomeText }) : t("notifications.outcome_resolved");
    case "allowed":
      return t("notifications.outcome_allowed");
    case "declined":
      return t("notifications.outcome_declined");
    case "resolved":
      return t("notifications.outcome_resolved");
    case "expired":
      return t("notifications.outcome_expired");
    case "cancelled":
      return t("notifications.outcome_cancelled");
    case "dismissed":
      return t("notifications.outcome_dismissed");
    case "accepted":
      return t("notifications.outcome_accepted");
    case "done":
      return t("notifications.outcome_done");
    case "rework":
      return t("notifications.outcome_rework");
    case "ongoing":
      return t("notifications.outcome_ongoing");
    default:
      return undefined;
  }
}

function routineSummaryFallback(item: UnifiedNotificationItem): string | undefined {
  if (item.summary) return item.summary;
  if (item.kind !== "routine_push") return undefined;
  if (item.runStatus === "ok") return t("notifications.routine_run_ok");
  if (item.runStatus === "failed") return t("notifications.routine_run_failed");
  if (item.runStatus === "skipped") return t("notifications.routine_run_skipped");
  return undefined;
}

function NotificationRow({
  item,
  nowMs,
  busy,
  focused,
  onToggleAck,
}: {
  item: UnifiedNotificationItem;
  nowMs: number;
  busy: boolean;
  /** The record a link named (`focus`): scrolled to and outlined. */
  focused: boolean;
  onToggleAck: (id: string, handled: boolean) => void;
}) {
  const badge = itemTypeBadge(item);
  const title = itemTitle(item);
  const summary = routineSummaryFallback(item);
  const heldReasonKey = notificationHeldReasonKey(item.held, item.heldReason);
  const outcome = item.status === "handled" ? itemOutcomeText(item) : undefined;
  const answeredVia = item.status === "handled" ? itemAnsweredViaText(item) : undefined;
  const parsedAt = item.at ? Date.parse(item.at) : NaN;
  const timeText = Number.isNaN(parsedAt) ? "" : ago(item.at, nowMs);
  const fullTime = Number.isNaN(parsedAt) ? "" : formatDate(new Date(parsedAt), { dateStyle: "medium", timeStyle: "short" });
  const isUnhandled = item.status === "unhandled";

  return (
    <article
      data-notification-row={item.id}
      data-notification-kind={item.kind}
      data-notification-status={item.status}
      data-notification-focused={focused || undefined}
      tabIndex={focused ? -1 : undefined}
      className={cx(
        "flex min-w-0 flex-col gap-2 rounded-card bg-surface px-3.5 py-3 shadow-card outline-none transition-colors duration-150 hover:bg-hover/40",
        focused && "ring-2 ring-accent",
      )}
    >
      <div className="flex min-w-0 items-start gap-2.5">
        <span className="mt-1 flex w-4 shrink-0 justify-center">
          <StatusMark state={isUnhandled ? "needs_you" : "idle"} finished={!isUnhandled} />
        </span>
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-1.5">
            <span className="inline-flex h-5 shrink-0 items-center gap-1 rounded-full bg-field px-2 text-submeta font-medium text-ink-2">
              <Icon name={badge.icon} size={11} stroke={2.2} className="shrink-0 text-ink-3" />
              {badge.label}
            </span>
            {item.sourceLabel && (
              <span data-notification-source className="max-w-[240px] truncate rounded-full border border-line px-2 text-submeta font-medium text-ink-2" title={item.sourceLabel}>
                {item.sourceLabel}
              </span>
            )}
            {item.held && (
              <span className="inline-flex h-5 shrink-0 items-center rounded-full bg-field px-1.5 text-submeta font-medium text-ink-3">
                {t("notifications.badge_held")}
              </span>
            )}
            {heldReasonKey && (
              <span data-notification-held-reason className="min-w-0 break-words text-submeta text-ink-3">
                {t(`notifications.${heldReasonKey}`)}
              </span>
            )}
            {item.runStatus === "failed" && (
              <span className="inline-flex h-5 shrink-0 items-center rounded-full bg-danger-wash px-1.5 text-submeta font-medium text-red">
                {t("notifications.badge_failed")}
              </span>
            )}
            {item.runStatus === "skipped" && (
              <span className="inline-flex h-5 shrink-0 items-center rounded-full bg-field px-1.5 text-submeta font-medium text-ink-3">
                {t("notifications.badge_skipped")}
              </span>
            )}
            <span className={cx("ml-auto shrink-0 text-submeta font-medium", isUnhandled ? "text-attention" : "text-green")}>
              {isUnhandled ? t("notifications.status_unhandled") : t("notifications.status_handled")}
            </span>
            {timeText && (
              <time dateTime={item.at} title={fullTime} className="shrink-0 text-submeta tabular-nums text-ink-3">
                {timeText}
              </time>
            )}
          </div>

          <h2 className="mt-1 break-words text-meta font-medium text-ink">{title}</h2>
          {summary && <p className="mt-0.5 line-clamp-3 break-words text-label text-ink-2">{summary}</p>}
          {outcome && (
            // The outcome and where it was answered share a line; a decline is not a success, so it is not green.
            <p data-notification-outcome className="mt-1 text-submeta">
              <span className={`font-medium ${item.outcomeKind === "declined" ? "text-ink-2" : "text-green"}`}>{outcome}</span>
              {answeredVia && (
                <>
                  <span className="text-ink-2" aria-hidden="true">
                    {" · "}
                  </span>
                  <span data-notification-answered-via className="text-ink-2">
                    {answeredVia}
                  </span>
                </>
              )}
            </p>
          )}
        </div>
      </div>

      {(item.primaryLink || item.secondaryLink || (item.ackId && item.canAck)) && (
        <div className="flex flex-wrap items-center gap-2 pl-6.5">
          {item.primaryLink && (
            <a
              data-notification-primary-link
              href={href(item.primaryLink.route)}
              onClick={(e) => onLinkClick(e, item.primaryLink!.route)}
              className="inline-flex h-7 items-center gap-1 rounded-control bg-field px-2.5 text-label font-medium text-ink transition-colors hover:bg-hover"
            >
              <span>{linkLabel(item.primaryLink)}</span>
              <Icon name="arrowRight" size={12} stroke={2.2} className="shrink-0 text-ink-3" />
            </a>
          )}
          {item.secondaryLink && (
            <a
              data-notification-secondary-link
              href={href(item.secondaryLink.route)}
              onClick={(e) => onLinkClick(e, item.secondaryLink!.route)}
              className="inline-flex h-7 items-center gap-1 rounded-control border border-line px-2.5 text-label font-medium text-ink-2 transition-colors hover:bg-hover hover:text-ink"
            >
              <span>{linkLabel(item.secondaryLink)}</span>
              <Icon name="arrowRight" size={12} stroke={2.2} className="shrink-0 text-ink-3" />
            </a>
          )}
          {item.ackId && item.canAck && (
            <Button
              size="sm"
              tone={isUnhandled ? "secondary" : "quiet"}
              busy={busy}
              disabled={busy}
              onClick={() => onToggleAck(item.ackId!, isUnhandled)}
            >
              {isUnhandled ? t("notifications.mark_handled") : t("notifications.mark_unhandled")}
            </Button>
          )}
        </div>
      )}
    </article>
  );
}

/** The record `focus` names: a timeline id (`ntf:…`, `ix:…`, `todo:…`) or a notification record's own id (a link from the
 *  hub, `/notifications/<id>`). */
export function focusedItem(items: readonly UnifiedNotificationItem[], focus: string | undefined): UnifiedNotificationItem | undefined {
  if (!focus) return undefined;
  return items.find((item) => item.id === focus) ?? items.find((item) => item.id === `ntf:${focus}`);
}

/** `reload`: bumped by the Inbox header's refresh. `focus`: a record to land on (see focusedItem). */
export function InboxHistory({ focus, reload = 0 }: { focus?: string; reload?: number }) {
  const scope = useSyncExternalStore(subscribeNotificationsScope, currentNotificationsScope, currentNotificationsScope);
  return <HistoryPanel key={scope} scope={scope} focus={focus} reload={reload} />;
}

function HistoryPanel({ scope, focus, reload }: { scope: number; focus?: string; reload: number }) {
  const [origin] = useState(() => ({
    manager: shownManager(),
    chosen: chosenManager(),
    token: getToken(),
    owner: credentialOwner(),
  }));
  const alive = useRef(false);
  useLayoutEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
    };
  }, []);
  const current = useCallback(
    () => alive.current && scope === currentNotificationsScope() && shownManager() === origin.manager && credentialOwner() === origin.owner,
    [origin, scope],
  );
  const readOptions = useMemo(
    () => ({
      token: origin.token,
      tokenOwner: origin.owner,
      headers: stampedHeaders(origin.chosen ?? undefined),
      isAuthContextCurrent: current,
    }),
    [current, origin],
  );

  const pendingInteractions = userCards(useScopedInteractions());
  const todos = useScopedTodos();
  const machines = useScopedMachines();
  const agentSessions = useScopedAgentSessions();
  const assistant = useStore((s) => s.assistant);
  const directionNames = useCachedDirectionNames();
  const nowMs = useNow(30_000);

  const [notifications, setNotifications] = useState<AssistantNotification[]>([]);
  const [interactionHistory, setInteractionHistory] = useState<InteractionHistoryRecord[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [fallbackMode, setFallbackMode] = useState(false);
  const [statusFilter, setStatusFilter] = useState<UnifiedNotificationFilter>("all");
  const [typeFilter, setTypeFilter] = useState<UnifiedNotificationTypeFilter>("all");
  const [busyIds, setBusyIds] = useState<Record<string, boolean>>({});
  const seq = useRef(0);

  const load = useCallback(async () => {
    if (!current()) return;
    const mine = ++seq.current;
    setLoading(true);

    const fetchNotifications = async (): Promise<{ list: AssistantNotification[]; fallback: boolean }> => {
      try {
        const res = await api<{ notifications?: AssistantNotification[] }>("/assistant/notifications?limit=150", readOptions);
        return { list: res.notifications ?? [], fallback: false };
      } catch (err) {
        if (err instanceof ApiError && (err.status === 404 || err.status === 405)) {
          const runs = await api<{ runs?: Run[] }>("/assistant/runs", readOptions);
          return { list: runsToFallbackNotifications(runs.runs ?? []), fallback: true };
        }
        throw err;
      }
    };

    const fetchHistory = async (): Promise<InteractionHistoryRecord[]> => {
      const res = await api<{ interactions?: InteractionHistoryRecord[] }>("/interactions/history?limit=100", readOptions);
      return res.interactions ?? [];
    };

    const [notifRes, histRes] = await Promise.allSettled([fetchNotifications(), fetchHistory()]);
    if (mine !== seq.current || !current()) return;

    const errors: string[] = [];
    if (notifRes.status === "fulfilled") {
      setNotifications(notifRes.value.list);
      setFallbackMode(notifRes.value.fallback);
    } else {
      errors.push(errorText(notifRes.reason));
    }
    if (histRes.status === "fulfilled") {
      setInteractionHistory(histRes.value);
    } else {
      errors.push(errorText(histRes.reason));
    }
    setError(errors.length > 0 ? errors[0] : "");
    setLoading(false);
  }, [current, readOptions]);

  // the Inbox header's refresh (the first load is the effect below)
  useEffect(() => {
    if (reload) void load();
  }, [reload, load]);

  useEffect(() => {
    void load();
    let timer: number | undefined;
    const scheduleReload = () => {
      clearTimeout(timer);
      timer = window.setTimeout(() => void load(), 250);
    };
    const offs = [
      onHubEvent("assistant_notifications", scheduleReload),
      onHubEvent("assistant_schedule", scheduleReload),
      onHubEvent("interaction_resolved", scheduleReload),
      onHubEvent("hello", (msg) => !isResumed(msg) && scheduleReload()),
    ];
    return () => {
      offs.forEach((off) => off());
      clearTimeout(timer);
    };
  }, [load]);

  const toggleAck = useCallback(
    async (id: string, handled: boolean) => {
      if (!current() || fallbackMode) return;
      const previous = notifications.find((n) => n.id === id);
      if (!previous) return;
      const nextState = handled ? "handled" : "unhandled";
      const optimisticAck = handled ? { state: nextState, at: new Date().toISOString() } : { state: nextState };
      setBusyIds((prev) => ({ ...prev, [id]: true }));
      setNotifications((list) => list.map((item) => (item.id === id ? { ...item, ack: optimisticAck } : item)));
      try {
        const res = await api<{ notification?: AssistantNotification }>(`/assistant/notifications/${enc(id)}/ack`, {
          ...readOptions,
          method: "POST",
          json: { state: nextState },
        });
        if (!current()) return;
        if (res.notification) {
          const updated = res.notification;
          setNotifications((list) => list.map((item) => (item.id === id ? updated : item)));
        }
      } catch (err) {
        if (!current()) return;
        setNotifications((list) => list.map((item) => (item.id === id ? previous : item)));
        toast(t("notifications.ack_failed", { error: errorText(err) }), "error");
      } finally {
        if (current()) {
          setBusyIds((prev) => {
            const next = { ...prev };
            delete next[id];
            return next;
          });
        }
      }
    },
    [current, fallbackMode, notifications, readOptions],
  );

  const items = useMemo(
    () =>
      buildUnifiedNotifications({
        notifications,
        pendingInteractions,
        interactionHistory,
        todos,
        conversations: assistant?.conversations,
        agentSessions,
        machines,
        directionNames,
        assistantMachineId: assistant?.machine_id,
        assistantMainId: assistant?.main,
        manager: origin.chosen ?? undefined,
        ackSupported: !fallbackMode,
      }),
    [
      notifications,
      pendingInteractions,
      interactionHistory,
      todos,
      assistant?.conversations,
      assistant?.machine_id,
      assistant?.main,
      agentSessions,
      machines,
      directionNames,
      origin.chosen,
      fallbackMode,
    ],
  );

  // A link naming a record lands on it once it is loaded: the filters open up to show it, the list scrolls to it and it
  // is outlined. Once per record named, so a reload or a filter changed afterwards leaves the reader where they are.
  const target = focusedItem(items, focus);
  const landed = useRef<string | undefined>(undefined);
  const list = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    if (!target || landed.current === target.id) return;
    const row = [...(list.current?.querySelectorAll<HTMLElement>("[data-notification-row]") ?? [])].find((el) => el.dataset.notificationRow === target.id);
    if (!row) {
      // filtered out: show everything, and land on it when it is drawn
      setStatusFilter("all");
      setTypeFilter("all");
      return;
    }
    landed.current = target.id;
    row.scrollIntoView?.({ block: "center" });
    row.focus({ preventScroll: true });
  });

  const visibleItems = useMemo(
    () => filterUnifiedNotifications(items, statusFilter, typeFilter),
    [items, statusFilter, typeFilter],
  );

  // No counts on these filters (#22964): a count of what needs you comes from the hub, not from this list.
  const statusTabs: { id: UnifiedNotificationFilter; label: string }[] = [
    { id: "unhandled", label: t("notifications.filter_unhandled") },
    { id: "handled", label: t("notifications.filter_handled") },
    { id: "all", label: t("notifications.filter_all") },
  ];

  const typeTabs: { id: UnifiedNotificationTypeFilter; label: string }[] = [
    { id: "all", label: t("notifications.type_all") },
    { id: "notify_user", label: t("notifications.type_notify_user") },
    { id: "needs_user", label: t("notifications.type_needs_user") },
    { id: "interaction", label: t("notifications.type_interaction") },
    { id: "routine_push", label: t("notifications.type_routine_push") },
  ];

  const emptyCopy =
    statusFilter === "unhandled"
      ? { title: t("notifications.empty_unhandled_title"), body: t("notifications.empty_unhandled_body") }
      : statusFilter === "handled"
        ? { title: t("notifications.empty_handled_title"), body: t("notifications.empty_handled_body") }
        : { title: t("notifications.empty_all_title"), body: t("notifications.empty_all_body") };

  return (
    <div className="min-h-0 flex-1 overflow-y-auto" data-inbox-history>
        <div className="mx-auto flex max-w-4xl flex-col gap-4 px-4 py-5 sm:px-8">
          <p className="text-label text-ink-3">{t("notifications.subtitle")}</p>

          <div className="flex flex-wrap items-center justify-between gap-3">
            <div role="group" aria-label={t("notifications.filters")} className="inline-flex items-center gap-1 rounded-control bg-field p-1">
              {statusTabs.map((tab) => (
                <button
                  key={tab.id}
                  type="button"
                  data-filter-status={tab.id}
                  aria-pressed={statusFilter === tab.id}
                  onClick={() => setStatusFilter(tab.id)}
                  className={cx(
                    "inline-flex h-7 items-center gap-1.5 rounded-[7px] px-2.5 text-label font-medium transition-colors",
                    statusFilter === tab.id ? "bg-surface text-ink shadow-card" : "text-ink-2 hover:text-ink",
                  )}
                >
                  <span>{tab.label}</span>
                </button>
              ))}
            </div>

            <div className="flex flex-wrap items-center gap-1.5">
              {typeTabs.map((tab) => (
                <button
                  key={tab.id}
                  type="button"
                  data-filter-type={tab.id}
                  aria-pressed={typeFilter === tab.id}
                  onClick={() => setTypeFilter(tab.id)}
                  className={cx(
                    "inline-flex h-7 items-center gap-1 rounded-full border px-2.5 text-submeta font-medium transition-colors",
                    typeFilter === tab.id
                      ? "border-accent/40 bg-field text-ink"
                      : "border-line text-ink-3 hover:border-line-strong hover:text-ink-2",
                  )}
                >
                  <span>{tab.label}</span>
                </button>
              ))}
            </div>
          </div>

          {fallbackMode && (
            <div role="status" className="rounded-control border border-line bg-field px-3 py-2 text-label text-ink-2">
              {t("notifications.fallback_notice")}
            </div>
          )}

          {error && (
            <div role="alert" className="flex items-center justify-between gap-3 rounded-control bg-danger-wash px-3.5 py-2.5 text-label text-red">
              <span className="min-w-0 break-words">{t("notifications.load_failed", { error })}</span>
              <Button size="sm" tone="secondary" onClick={() => void load()}>
                {t("notifications.refresh")}
              </Button>
            </div>
          )}

          {loading && items.length === 0 ? (
            <div className="flex justify-center py-12">
              <Loading label={t("notifications.loading")} />
            </div>
          ) : visibleItems.length === 0 ? (
            <div data-notifications-empty className="rounded-card bg-surface px-6 py-10 text-center shadow-card">
              <p className="text-meta font-medium text-ink">{emptyCopy.title}</p>
              <p className="mt-1 text-label text-ink-3">{emptyCopy.body}</p>
            </div>
          ) : (
            <div ref={list} className="flex flex-col gap-2" data-notifications-list>
              {visibleItems.map((item) => (
                <NotificationRow
                  key={item.id}
                  item={item}
                  nowMs={nowMs}
                  busy={Boolean(item.ackId && busyIds[item.ackId])}
                  focused={item.id === target?.id}
                  onToggleAck={(id, handled) => void toggleAck(id, handled)}
                />
              ))}
            </div>
          )}
        </div>
    </div>
  );
}

export default InboxHistory;
