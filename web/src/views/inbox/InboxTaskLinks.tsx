import { useState, type MouseEvent as ReactMouseEvent } from "react";
import { t } from "../../i18n";
import { deleteExternalBinding } from "../../features/external-sources/api";
import { unlinkInboxItemFromTask } from "../../features/tasks/api";
import { errorText } from "../../lib/api";
import { useKnownDefault } from "../../lib/manager-choice";
import { href, onLinkClick, type Route } from "../../lib/router";
import { useStore } from "../../lib/store";
import { refreshInboxItem, type InboxItem, type InboxLinkedTask, type InboxTodoForward } from "../../lib/inbox";
import { hasInboxWorkProjection, inboxWorkRoute, useInboxWorkScope, type InboxWorkKind, type InboxWorkScope } from "../../lib/inbox-work";
import { explicitTodoItemType, type Todo } from "../../lib/todos";
import { Button, cx, Pill, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";

export function todoForwardLabel(status: InboxTodoForward["status"]): string {
  switch (status) {
    case "queued":
      return t("inbox-inboxdetail.forward_queued");
    case "resumed":
      return t("inbox-inboxdetail.forward_resumed");
    case "fallback":
      return t("inbox-inboxdetail.forward_fallback");
    case "failed":
      return t("inbox-inboxdetail.forward_failed");
    default:
      return t("inbox-inboxdetail.forward_forwarded");
  }
}

function todoForwardReason(reason: string): string {
  switch (reason) {
    case "parked":
      return t("inbox-inboxdetail.forward_reason_parked");
    case "no bound agent on to-do":
      return t("inbox-inboxdetail.forward_reason_unlinked");
    case "no_live_agent":
    case "no usable bound agent":
      return t("inbox-inboxdetail.forward_reason_unavailable");
    case "stopped":
    case "the bound Agent is stopped":
      return t("inbox-inboxdetail.forward_reason_stopped");
    case "offline":
      return t("inbox-inboxdetail.forward_reason_offline");
    default:
      return reason;
  }
}

export type InboxRouteClick = (event: ReactMouseEvent, route: Route) => void;

export interface InboxTaskLinksProps {
  item: InboxItem;
  /** Explicit to-dos let a controlled panel own the data without reading the default store. */
  todos?: Todo[];
  /** Explicit manager identity for a controlled panel without the default manager-choice store. */
  defaultManager?: string;
  /** Builds a link address without using the default router. */
  resolveHref?: (route: Route) => string;
  /** Receives link activation while preserving the original event for modifier-key handling. */
  onRouteClick?: InboxRouteClick;
  scope?: InboxWorkScope;
}

interface InboxTaskLinksViewProps extends InboxTaskLinksProps {
  todos: Todo[];
  defaultManager: string;
  resolveHref: (route: Route) => string;
  onRouteClick: InboxRouteClick;
}

function isControlled(props: InboxTaskLinksProps): props is Required<Pick<InboxTaskLinksProps, "todos" | "defaultManager" | "resolveHref" | "onRouteClick">> & InboxTaskLinksProps {
  return props.todos !== undefined && props.defaultManager !== undefined && Boolean(props.resolveHref) && Boolean(props.onRouteClick);
}

/** The business task and its current workers, separate from the Inbox's draft-processing chat. */
export function InboxTaskLinks(props: InboxTaskLinksProps) {
  if (isControlled(props)) {
    return <InboxTaskLinksView {...props} />;
  }
  return <DefaultInboxTaskLinks {...props} />;
}

function DefaultInboxTaskLinks(props: InboxTaskLinksProps) {
  const knownDefault = useKnownDefault();
  const itemScope = useInboxWorkScope()(props.item.manager);
  const scope = props.scope ?? itemScope;
  const projected = scope.tasksKernel && hasInboxWorkProjection(props.item, scope);
  const storedTodos = useStore((s) => projected ? undefined : s.todos);
  return (
    <InboxTaskLinksView
      {...props}
      defaultManager={props.defaultManager ?? knownDefault}
      todos={props.todos ?? storedTodos ?? []}
      scope={scope}
      resolveHref={props.resolveHref ?? href}
      onRouteClick={props.onRouteClick ?? onLinkClick}
    />
  );
}

interface WorkLink {
  id: string;
  kind: InboxWorkKind;
  title: string;
  todo?: Todo;
  task?: InboxLinkedTask;
}

function legacyLinks(item: InboxItem, todos: Todo[], defaultManager: string, tasksKernel?: boolean): WorkLink[] {
  const id = item.agent?.todo_id;
  const fwd = item.todo_forward;
  const linked = todos.filter((x) => (x.manager ?? defaultManager) === (item.manager ?? defaultManager) && (x.inbox_item === item.id || x.id === id || (fwd && x.id === fwd.todo_id)));
  const tasks: { id: string; todo?: Todo }[] = linked.map((todo) => ({ id: todo.id, todo }));
  if (id && !tasks.some((x) => x.id === id)) tasks.push({ id });
  if (fwd?.todo_id && !tasks.some((x) => x.id === fwd.todo_id)) tasks.push({ id: fwd.todo_id });
  return tasks.map(({ id: taskID, todo }) => ({
    id: taskID,
    kind: tasksKernel && explicitTodoItemType(todo?.item_type) === "personal" ? "personal" : "task",
    title: todo?.title || (fwd?.todo_id === taskID ? fwd.todo_title : undefined) || taskID,
    todo,
  }));
}

function InboxTaskLinksView({ item, todos, defaultManager, resolveHref, onRouteClick, scope }: InboxTaskLinksViewProps) {
  const [unlinking, setUnlinking] = useState<string>();
  const fwd = item.todo_forward;
  const links: WorkLink[] = scope?.tasksKernel && hasInboxWorkProjection(item, scope) ? [
    ...(item.linked_tasks ?? []).map((task): WorkLink => ({ id: task.id, kind: "task", title: task.title, task })),
    ...(item.linked_personal_todos ?? []).map((todo): WorkLink => ({ id: todo.id, kind: "personal", title: todo.title })),
  ] : legacyLinks(item, todos, defaultManager, scope?.tasksKernel);
  if (!links.length && !fwd) return null;
  const unlink = async (task: InboxLinkedTask) => {
    const manager = scope?.manager ?? defaultManager;
    setUnlinking(task.id);
    try {
      if (task.via === "entity" && task.binding_id) await deleteExternalBinding(manager, task.binding_id);
      await unlinkInboxItemFromTask(task.id, item.id, manager);
    } catch (e) {
      toast(t("inbox-inboxdetail.unlink_task_failed", { error: errorText(e) }), "error");
    }
    try {
      await refreshInboxItem({ ...item, manager });
    } catch (e) {
      toast(t("inbox-inboxdetail.refresh_links_failed", { error: errorText(e) }), "error");
    } finally {
      setUnlinking(undefined);
    }
  };
  const layout = "flex min-w-0 max-w-full items-center gap-1.5 rounded-control text-xs";
  const link = cx(layout, "text-accent hover:underline focus-visible:outline-2 focus-visible:outline-accent");
  const reason = fwd?.reason && todoForwardReason(fwd.reason);
  return (
    <div className="mt-3 flex flex-col items-start gap-1.5" data-inbox-task-links>
      {fwd && (
        <div className="flex min-w-0 max-w-full flex-wrap items-center gap-1.5 text-xs" data-inbox-todo-forward={fwd.status}>
          <span className={cx("shrink-0 rounded-chip bg-field px-1.5 py-0.5 text-submeta font-medium", fwd.status === "failed" ? "text-red" : "text-ink-2")}>
            {todoForwardLabel(fwd.status)}
          </span>
          {reason && <span className="min-w-0 break-words text-ink-3" title={reason}>{reason}</span>}
        </div>
      )}
      {links.map(({ id, kind, title, todo, task }) => {
        const current = todo?.lineage?.filter((x) => x.current);
        // A current lineage supersedes previous workers, even while the next Agent is starting.
        const agents = current?.length ? current.flatMap((x) => x.machine && x.session_id ? [{
          machine: x.machine, session: x.session_id,
          title: todo?.agents?.find((a) => a.session_id === x.session_id && a.machine_id === x.machine)?.title || x.agent || x.session_id,
        }] : []) : (todo?.agents ?? []).filter((x) => !x.released_at && !x.start_error).map((x) => ({ machine: x.machine_id, session: x.session_id, title: x.title || x.session_id }));
        const route = inboxWorkRoute(id, scope, kind);
        const label = t(kind === "personal" ? "inbox-inboxdetail.linked_personal_todo" : scope?.tasksKernel ? "inbox-inboxdetail.linked_task" : "inbox-inboxdetail.legacy_linked_task");
        const content = <>
            <Icon name="todo" size={13} /><span className="shrink-0">{label}</span>
            <span className="truncate">{title}</span>
        </>;
        const unlinkLabel = task?.via === "entity" && task.binding_id ? t("inbox-inboxdetail.stop_following") :
          task?.via === "link" ? t("inbox-inboxdetail.unlink_task") : undefined;
        return <div key={`${kind}:${id}`} className="contents">
          <div className="flex min-w-0 max-w-full flex-wrap items-center gap-1.5">
            {route
              ? <a href={resolveHref(route)} onClick={(e) => onRouteClick(e, route)} className={link}>{content}</a>
              : <span className={cx(layout, "text-ink-2")}>{content}</span>}
            {task?.following && <Pill>{t("inbox-inboxdetail.following_task")}</Pill>}
            {task && unlinkLabel && scope?.tasksInbox && (
              <Button size="sm" tone="quiet" busy={unlinking === task.id} disabled={unlinking !== undefined} onClick={() => void unlink(task)}>
                {unlinkLabel}
              </Button>
            )}
          </div>
          {agents.map((agent) => {
            const route: Route = { name: "session", mid: agent.machine, sid: agent.session };
            return <a key={`${agent.machine}/${agent.session}`} href={resolveHref(route)} onClick={(e) => onRouteClick(e, route)} className={link}>
              <Icon name="agent" size={13} /><span className="shrink-0">{t("inbox-inboxdetail.linked_agent")}</span>
              <span className="truncate">{agent.title}</span>
            </a>;
          })}
        </div>;
      })}
    </div>
  );
}
