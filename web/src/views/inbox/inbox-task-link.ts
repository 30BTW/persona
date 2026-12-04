// Pure helpers and side-effect routines for Inbox-to-Task dialogs (#22810 P4-20d).
// Imported only inside lazy-loaded dialog chunks so FIRST_SCREEN_BUDGET is untouched.

import { readExternalDirections } from "../../features/external-sources/api";
import { undoTaskInboxFiling } from "../../features/tasks/api";
import type { TaskInboxUndo } from "../../features/tasks/types";
import { t } from "../../i18n";
import { api, errorText } from "../../lib/api";
import { isDone, refreshInboxItem, reloadInbox, type InboxExternalEntity, type InboxItem } from "../../lib/inbox";
import { itemHeaders } from "../../lib/manager-choice";
import { toast } from "../../ui/atoms";
import type { IconName } from "../../ui/icons";

export interface DirectionChoice {
  id: string;
  label: string;
}

/** Picks the default bindable entity: first with `default_bind === true`, else the first entity. */
export function defaultEntityFor(item: InboxItem | undefined): InboxExternalEntity | undefined {
  const list = item?.external_entities;
  if (!list?.length) return undefined;
  return list.find((e) => e.default_bind) ?? list[0];
}

/** Icon representing an external entity's kind in the link / create dialogs. */
export function entityKindIcon(kind: string): IconName {
  const k = kind.trim().toLowerCase();
  if (k === "pull_request" || k === "pr") return "pullRequest";
  if (k === "merge_request" || k === "mr") return "merge";
  if (k === "issue") return "target";
  if (k === "chat" || k === "group" || k === "topic" || k === "thread" || k === "lark_chat" || k === "lark_thread") return "chat";
  if (k === "mail" || k === "email" || k === "mailbox" || k === "mail_thread") return "mail";
  if (k === "doc" || k === "document" || k === "lark_doc") return "file";
  if (k === "repository" || k === "repo") return "git";
  return "link";
}

/** i18n key for the tiered routing and three-gate transparency hint. */
export function entityRouteHintKey(route: InboxExternalEntity["delivery_route"]): string {
  return route === "agent_if_live"
    ? "inbox-task-link.route_agent_if_live"
    : "inbox-task-link.route_supervisor_first";
}

/** Default notes/summary prefill when creating a Task from one or more Inbox items. */
export function prefillNotesFromInbox(items: readonly InboxItem[]): string {
  if (!items.length) return "";
  if (items.length === 1) {
    const it = items[0]!;
    return (it.summary?.trim() || it.preview?.trim() || "").trim();
  }
  const blocks: string[] = [];
  for (const it of items) {
    const detail = it.summary?.trim() || it.preview?.trim() || "";
    const title = it.title.trim();
    const text = title && detail && detail !== title ? `${title}\n${detail}` : detail || title;
    if (text) {
      blocks.push(text.split(/\r?\n/).map((line) => `> ${line}`).join("\n"));
    }
  }
  return blocks.join("\n\n");
}

/** Whether at least one selected item is still open (not yet marked done). */
export function hasOpenInboxItems(items: readonly InboxItem[]): boolean {
  return items.some((it) => !isDone(it));
}

/** Refreshes affected Inbox items (and reloads the Inbox list when filing changed done status or affected a batch). */
export async function refreshAfterInboxTaskAction(items: readonly InboxItem[], markDone: boolean): Promise<void> {
  const results = await Promise.allSettled(items.map((it) => refreshInboxItem(it)));
  if (markDone || items.length > 1 || results.some((r) => r.status === "rejected")) {
    void reloadInbox();
  }
}

/** Undoes the Inbox done-filing performed alongside linking or creating a task. */
export async function undoInboxTaskFilingAction(
  taskId: string,
  undo: TaskInboxUndo,
  manager: string | undefined,
  items: readonly InboxItem[],
): Promise<void> {
  try {
    await undoTaskInboxFiling(taskId, undo, manager);
    await refreshAfterInboxTaskAction(items, true);
    toast(t("inbox-task-link.undo_done"), "ok");
  } catch (e) {
    toast(t("inbox-task-link.undo_failed", { error: errorText(e) }), "error");
    void reloadInbox();
  }
}

/** Reads active directions for optional placement when `task-workspace` is enabled. */
export async function fetchWorkspaceDirections(manager?: string, signal?: AbortSignal): Promise<DirectionChoice[]> {
  try {
    const res = await api<{ directions?: { id: string; name?: string; title?: string; ended_at?: string }[] }>(
      "/modules/task-workspace/directions",
      { headers: itemHeaders(manager), signal },
    );
    if (Array.isArray(res?.directions)) {
      return res.directions
        .filter((d) => d.id && !d.ended_at)
        .map((d) => ({ id: d.id, label: (d.name || d.title || d.id).trim() }));
    }
  } catch {
    if (signal?.aborted) return [];
  }
  if (!manager) return [];
  try {
    const leaders = await readExternalDirections(manager, signal);
    return leaders
      .filter((d) => d.id && !d.ended)
      .map((d) => ({ id: d.id, label: (d.name || d.title || d.id).trim() }));
  } catch {
    return [];
  }
}
