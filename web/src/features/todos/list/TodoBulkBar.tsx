// The bar at the foot of the list while selecting (2026-12-01): how many are picked, or how far a batch is, or how many
// failed with Retry; Complete (the one filled button), Due date ⌄, Delete (asks first) and Done to stop selecting.
import { useEffect, useRef, useState } from "react";
import { formatDate, t } from "../../../i18n";
import { parseDayKey } from "../../../lib/todo-calendar";
import type { Todo } from "../../../lib/todos";
import { Button, cx, Dialog, Menu, useMenu } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import type { MenuAt, MenuItem } from "../../../ui/menu-model";
import { dueChoices } from "../../../views/todo-row-menu";
import { TodoDueDialog } from "../dialogs/TodoActionDialogs";
import { useBulkState } from "./bulk-store";
import type { TodoBulk } from "./useTodoBulk";

const BTN = "touch-hit inline-flex h-7 shrink-0 items-center gap-1 rounded-control px-2.5 text-label font-medium whitespace-nowrap transition-colors focus-visible:outline-2 focus-visible:outline-accent disabled:opacity-45";
const RESULT_ACTION = "touch-hit shrink-0 rounded-control font-medium whitespace-nowrap text-accent-ink hover:underline focus-visible:outline-2 focus-visible:outline-accent [@media(pointer:coarse)]:min-h-11";
const QUIET = "text-ink-2 enabled:hover:bg-hover enabled:hover:text-ink";

/** Pick a date…: the row menu's day picker, starting today; each to-do then keeps its own time (`duePatch`). */
const PICK_FROM = { id: "", title: "", due_at: null, due_date: null } as unknown as Todo;

export function TodoBulkBar({ bulk }: { bulk: TodoBulk }) {
  const s = useBulkState(bulk.store);
  const dueMenu = useMenu();
  const dueButton = useRef<HTMLButtonElement>(null);
  const [confirming, setConfirming] = useState(false);
  const [picking, setPicking] = useState(false);
  const [showReasons, setShowReasons] = useState(false);
  // a right click on a row while selecting (the owner, 2026-12-03): the row is picked, and the bar's actions open there
  const [rowAt, setRowAt] = useState<MenuAt | null>(null);
  useEffect(() => {
    bulk.store.openMenu = setRowAt;
    return () => { bulk.store.openMenu = null; };
  }, [bulk.store]);
  if (!s.on) return null;
  const count = s.selected.size;
  const busy = s.progress !== null;
  const none = busy || count === 0;
  const undoCount = s.undo.reduce((n, entry) => n + entry.count, 0);
  const failedCount = s.failed.size;
  const outcome = undoCount > 0 || failedCount > 0;
  const due = dueChoices(Date.now());
  const weekday = (ms: number) => formatDate(ms, { weekday: "short" });
  const dueItems: MenuItem[] = [
    { key: "due-today", label: t("todos-menu.due_today"), hint: weekday(due.today), onSelect: () => bulk.changeDue(due.today) },
    { key: "due-tomorrow", label: t("todos-menu.due_tomorrow"), hint: weekday(due.tomorrow), onSelect: () => bulk.changeDue(due.tomorrow) },
    { key: "due-next-week", label: t("todos-menu.due_next_week"), hint: weekday(due.nextWeek), onSelect: () => bulk.changeDue(due.nextWeek) },
    { key: "due-pick", label: t("todos-menu.due_pick"), onSelect: () => setPicking(true) },
    { key: "due-none", label: t("todos-menu.due_none"), divider: true, onSelect: () => bulk.changeDue(null) },
  ];

  return (
    <div
      role="region"
      aria-label={t("todos.bulk_bar")}
      data-testid="todos-bulk-bar"
      data-busy={busy || undefined}
      className={cx("flex shrink-0 flex-wrap items-center gap-1 border-t border-line bg-surface px-2.5 py-2", outcome && "justify-end")}
    >
      <div role="status" data-testid="todos-bulk-status" className={cx("flex min-w-0 items-center gap-x-3 gap-y-1 pl-1 text-label text-ink-2 tabular-nums", outcome ? "w-full flex-wrap" : "flex-1")}>
        {undoCount > 0 && (
          <span className="inline-flex items-center gap-1">
            {t("todos.bulk_completed", { count: undoCount })}
            <span aria-hidden className="text-ink-3">·</span>
            <button type="button" data-testid="todos-bulk-undo" className={RESULT_ACTION} onClick={() => {
              const entries = bulk.store.get().undo;
              bulk.store.set({ undo: [] });
              for (const entry of entries) entry.run();
            }}>
              {t("lib-agents.undo")}
            </button>
          </span>
        )}
        {busy ? (
          <span className="truncate">{t("todos.bulk_progress", { done: s.progress!.done, total: s.progress!.total })}</span>
        ) : failedCount > 0 ? (
          <span className="inline-flex flex-wrap items-center gap-1">
            <span className="font-medium text-red">{t("todos.bulk_failed", { count: failedCount })}</span>
            <span aria-hidden className="text-ink-3">·</span>
            <button type="button" data-testid="todos-bulk-reasons" aria-haspopup="dialog" onClick={() => setShowReasons(true)} className={RESULT_ACTION}>
              {t("todos.bulk_reasons")}
            </button>
            {[...s.failed.values()].some((failure) => failure.retryable) && (
              <button type="button" data-testid="todos-bulk-retry" onClick={bulk.retry} className={RESULT_ACTION}>
                {t("todos.retry")}
              </button>
            )}
          </span>
        ) : (count > 0 || !undoCount) && (
          <span className="truncate">{t("todos.bulk_selected", { count })}</span>
        )}
      </div>
      <button type="button" data-testid="todos-bulk-complete" disabled={none} onClick={bulk.complete} className={cx(BTN, "bg-accent-ink text-surface enabled:hover:brightness-105")}>
        {t("todos.bulk_complete")}
      </button>
      <button
        type="button"
        ref={dueButton}
        data-testid="todos-bulk-due"
        aria-haspopup="menu"
        aria-expanded={Boolean(dueMenu.anchor)}
        disabled={none}
        onClick={() => (dueMenu.anchor ? dueMenu.close() : dueMenu.openAt(dueButton.current))}
        className={cx(BTN, QUIET, dueMenu.anchor && "bg-hover text-ink")}
      >
        {t("todos.bulk_due")}
        <Icon name="chevron" size={10} stroke={2.4} className="shrink-0 opacity-60" />
      </button>
      <button type="button" data-testid="todos-bulk-delete" disabled={none} onClick={() => setConfirming(true)} className={cx(BTN, "text-red enabled:hover:bg-hover")}>
        {t("todos.delete")}
      </button>
      <button type="button" data-testid="todos-bulk-exit" disabled={busy} onClick={bulk.exit} className={cx(BTN, QUIET)}>
        {t("todos.bulk_exit")}
      </button>
      {dueMenu.anchor && <Menu anchor={dueMenu.anchor} onClose={dueMenu.close} side="top" align="right" width={200} items={dueItems} />}
      {rowAt && !none && (
        <Menu anchor={rowAt.anchor ?? null} point={rowAt.point} onClose={() => setRowAt(null)} width={220} items={[
          { key: "complete", label: t("todos.bulk_complete"), icon: "check", onSelect: bulk.complete },
          { key: "due", label: t("todos.bulk_due"), icon: "calendar", onSelect: () => {}, children: dueItems },
          { key: "delete", label: t("todos.delete"), icon: "trash", danger: true, onSelect: () => setConfirming(true) },
          { key: "exit", label: t("todos.bulk_exit"), divider: true, onSelect: bulk.exit },
        ]} />
      )}
      {picking && (
        <TodoDueDialog
          todo={PICK_FROM}
          onClose={() => setPicking(false)}
          onSave={async (patch) => {
            const day = parseDayKey(patch.due_date);
            if (day === undefined) return false;
            bulk.changeDue(day);
            return true;
          }}
        />
      )}
      <Dialog open={showReasons && failedCount > 0} onClose={() => setShowReasons(false)} title={t("todos.bulk_failed", { count: failedCount })}>
        <ul className="flex flex-col gap-2 text-meta text-ink-2">
          {[...s.failed].map(([id, failure]) => (
            <li key={id} className="wrap-break-word"><strong>{failure.title}</strong><br />{failure.reason}</li>
          ))}
        </ul>
      </Dialog>
      <Dialog open={confirming} onClose={() => setConfirming(false)} title={t("todos.bulk_delete_title", { count })}>
        <div className="py-2 text-meta text-ink-2">{t("todos.bulk_delete_body", { count })}</div>
        <div className="mt-4 flex justify-end gap-2">
          <Button tone="secondary" onClick={() => setConfirming(false)}>
            {t("common.cancel")}
          </Button>
          <Button
            tone="danger"
            testId="todos-bulk-delete-confirm"
            onClick={() => {
              setConfirming(false);
              bulk.remove();
            }}
          >
            {t("todos.delete")}
          </Button>
        </div>
      </Dialog>
    </div>
  );
}
