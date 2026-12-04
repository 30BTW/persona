// Lazy-loaded "Link to existing task" dialog for Inbox items (#22810 P4-20d).
// Clearly separates static message snapshots from continuous external-entity follow-up,
// applies server-provided `default_bind` smart defaults, and explains the tiered delivery route.
import { useEffect, useMemo, useState } from "react";
import { bindInboxEntityToTask, linkInboxItemsToTask, listTasks } from "../../features/tasks/api";
import { parseCoreTaskPhase, type TaskSummary } from "../../features/tasks/types";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import type { InboxExternalEntity, InboxItem } from "../../lib/inbox";
import { useInboxWorkScope } from "../../lib/inbox-work";
import { Button, cx, Dialog, Loading, Pill, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import {
  defaultEntityFor,
  entityKindIcon,
  entityRouteHintKey,
  hasOpenInboxItems,
  refreshAfterInboxTaskAction,
  undoInboxTaskFilingAction,
} from "./inbox-task-link";

type LinkMode = "static" | "entity";

function taskPhaseLabel(phase: string): string {
  const parsed = parseCoreTaskPhase(phase);
  return typeof parsed === "string" ? t(`tasks-core.phase_${parsed}`) : t("tasks-core.phase_unknown");
}

function taskPhaseDotClass(phase: string): string {
  const parsed = parseCoreTaskPhase(phase);
  if (parsed === "needs_you") return "bg-attention";
  if (parsed === "working" || parsed === "waiting") return "bg-orange";
  if (parsed === "pending_review") return "bg-ai";
  if (parsed === "done") return "bg-green";
  return "bg-ink-3";
}

function entityKey(entity: InboxExternalEntity): string {
  return JSON.stringify([
    entity.ref.provider,
    entity.ref.channel ?? "",
    entity.ref.container?.kind ?? "",
    entity.ref.container?.id ?? "",
    entity.ref.item?.kind ?? "",
    entity.ref.item?.id ?? "",
  ]);
}

export function InboxLinkTaskDialog({
  open,
  items,
  onDone,
  onClose,
}: {
  open: boolean;
  items: InboxItem[];
  onDone?: () => void;
  onClose: () => void;
}) {
  const primary = items.length === 1 ? items[0] : undefined;
  const entities = useMemo(() => primary?.external_entities ?? [], [primary]);
  const defaultEntity = useMemo(() => defaultEntityFor(primary), [primary]);
  const hasEntities = items.length === 1 && entities.length > 0;
  const scope = useInboxWorkScope()(items[0]?.manager);
  const manager = scope.manager;
  const openItemsExist = hasOpenInboxItems(items);

  const [query, setQuery] = useState("");
  const [tasks, setTasks] = useState<TaskSummary[]>([]);
  const [loading, setLoading] = useState(false);
  const [loadError, setLoadError] = useState("");
  const [selectedTaskId, setSelectedTaskId] = useState<string>("");
  const [mode, setMode] = useState<LinkMode>(() => (defaultEntity?.default_bind ? "entity" : "static"));
  const [selectedEntityKey, setSelectedEntityKey] = useState<string>(() => (defaultEntity ? entityKey(defaultEntity) : ""));
  const [markDone, setMarkDone] = useState<boolean>(openItemsExist);
  const [forwardOnce, setForwardOnce] = useState<boolean>(false);
  const [busy, setBusy] = useState(false);
  const [submitError, setSubmitError] = useState("");

  const selectionSignature = items.map((it) => `${it.manager ?? ""}:${it.id}`).join("|");

  // Reset form defaults whenever opened for a new selection.
  useEffect(() => {
    if (!open) return;
    const def = defaultEntityFor(items.length === 1 ? items[0] : undefined);
    setQuery("");
    setSelectedTaskId("");
    setMode(items.length === 1 && def?.default_bind ? "entity" : "static");
    setSelectedEntityKey(def ? entityKey(def) : "");
    setMarkDone(hasOpenInboxItems(items));
    setForwardOnce(false);
    setSubmitError("");
    setBusy(false);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, selectionSignature]);

  // Fetch active tasks for the owning manager when opened.
  useEffect(() => {
    if (!open || !items.length) return;
    const ac = new AbortController();
    setLoading(true);
    setLoadError("");
    void listTasks({ manager, filter: "active", limit: 100, signal: ac.signal })
      .then((res) => {
        if (ac.signal.aborted) return;
        if (!res.notModified) setTasks(res.data.tasks);
      })
      .catch((e) => {
        if (ac.signal.aborted) return;
        setLoadError(errorText(e));
      })
      .finally(() => {
        if (!ac.signal.aborted) setLoading(false);
      });
    return () => ac.abort();
  }, [open, manager, items.length]);

  const linkedMap = useMemo(() => {
    const map = new Map<string, { following: boolean }>();
    for (const it of items) {
      for (const link of it.linked_tasks ?? []) {
        const prev = map.get(link.id);
        map.set(link.id, { following: Boolean(prev?.following || link.following) });
      }
    }
    return map;
  }, [items]);

  const filteredTasks = useMemo(() => {
    const q = query.trim().toLowerCase();
    if (!q) return tasks;
    return tasks.filter(
      (task) => task.title.toLowerCase().includes(q) || task.id.toLowerCase().includes(q),
    );
  }, [tasks, query]);

  const activeEntity = useMemo(
    () => entities.find((e) => entityKey(e) === selectedEntityKey) ?? defaultEntity,
    [entities, selectedEntityKey, defaultEntity],
  );

  const effectiveMode: LinkMode = hasEntities ? mode : "static";
  const canSubmit = !busy && Boolean(selectedTaskId) && (effectiveMode === "static" || Boolean(activeEntity));

  const submit = async () => {
    if (!canSubmit || !items.length) return;
    setBusy(true);
    setSubmitError("");
    const selections = items.map((it) => ({ id: it.id, ...(it.version ? { version: it.version } : {}) }));
    const chosenTask = tasks.find((row) => row.id === selectedTaskId);
    const taskTitle = chosenTask?.title || selectedTaskId;
    try {
      if (effectiveMode === "entity" && activeEntity) {
        await bindInboxEntityToTask(
          selectedTaskId,
          { external_ref: activeEntity.ref },
          manager,
        );
        const linkReply = await linkInboxItemsToTask(
          selectedTaskId,
          { items: selections, mark_done: openItemsExist ? markDone : false, forward_once: false },
          manager,
        );
        await refreshAfterInboxTaskAction(items, openItemsExist && markDone);
        const undo = linkReply.undo;
        toast(
          t("inbox-task-link.followed_toast", { title: taskTitle }),
          "ok",
          undo?.items?.length
            ? { label: t("lib-inbox-actions.undo"), run: () => void undoInboxTaskFilingAction(selectedTaskId, undo, manager, items) }
            : undefined,
        );
      } else {
        const reply = await linkInboxItemsToTask(
          selectedTaskId,
          {
            items: selections,
            mark_done: openItemsExist ? markDone : false,
            forward_once: forwardOnce,
          },
          manager,
        );
        await refreshAfterInboxTaskAction(items, openItemsExist && markDone);
        const undo = reply.undo;
        toast(
          t("inbox-task-link.linked_toast", { count: items.length, title: taskTitle }),
          "ok",
          undo?.items?.length
            ? { label: t("lib-inbox-actions.undo"), run: () => void undoInboxTaskFilingAction(selectedTaskId, undo, manager, items) }
            : undefined,
        );
      }
      onDone?.();
      onClose();
    } catch (e) {
      setSubmitError(errorText(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog
      open={open}
      onClose={() => { if (!busy) onClose(); }}
      title={t("inbox-task-link.link_title")}
      width={500}
      footer={
        <>
          <Button tone="quiet" disabled={busy} onClick={onClose}>{t("common.cancel")}</Button>
          <Button
            tone="primary"
            icon="link"
            busy={busy}
            disabled={!canSubmit}
            testId="inbox-link-task-submit"
            onClick={() => void submit()}
          >
            {effectiveMode === "entity" ? t("inbox-task-link.submit_follow") : t("inbox-task-link.submit_link")}
          </Button>
        </>
      }
    >
      <div className="flex flex-col gap-3.5" data-testid="inbox-link-task-dialog">
        {items.length > 1 && (
          <div
            className="flex items-center gap-2 rounded-control border border-line bg-inset px-3 py-2 text-label text-ink-2"
            data-testid="inbox-link-batch-notice"
          >
            <Icon name="inbox" size={14} className="shrink-0 text-ink-3" />
            <span>{t("inbox-task-link.batch_static_notice", { count: items.length })}</span>
          </div>
        )}

        {/* Search & active tasks candidate list */}
        <div className="flex flex-col gap-2">
          <div className="flex h-8 items-center gap-2 rounded-control bg-field px-3 shadow-inset-field focus-within:shadow-[inset_0_0_0_1px_var(--accent)]">
            <Icon name="search" size={14} className="shrink-0 text-ink-3" />
            <input
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              placeholder={t("inbox-task-link.search_placeholder")}
              aria-label={t("inbox-task-link.search_placeholder")}
              autoComplete="off"
              data-testid="inbox-link-task-search"
              className="min-w-0 flex-1 bg-transparent text-meta text-ink outline-none placeholder:text-ink-3"
            />
          </div>

          <div
            role="radiogroup"
            aria-label={t("inbox-task-link.task_list_label")}
            data-testid="inbox-link-task-list"
            className="max-h-52 divide-y divide-line overflow-y-auto rounded-card border border-line bg-surface"
          >
            {loading ? (
              <div className="flex items-center justify-center py-6"><Loading /></div>
            ) : loadError ? (
              <p className="px-3 py-4 text-center text-label text-red" role="alert">{loadError}</p>
            ) : filteredTasks.length === 0 ? (
              <p className="px-3 py-5 text-center text-label text-ink-3">
                {query.trim() ? t("inbox-task-link.no_matching_tasks") : t("inbox-task-link.no_active_tasks")}
              </p>
            ) : (
              filteredTasks.map((task) => {
                const picked = selectedTaskId === task.id;
                const linked = linkedMap.get(task.id);
                return (
                  <button
                    key={task.id}
                    type="button"
                    role="radio"
                    aria-checked={picked}
                    disabled={busy}
                    data-testid="inbox-link-task-option"
                    data-task-id={task.id}
                    onClick={() => setSelectedTaskId(task.id)}
                    className={cx(
                      "flex w-full items-center gap-2.5 px-3 py-2 text-left transition-colors",
                      picked ? "bg-accent-tint" : "hover:bg-hover",
                    )}
                  >
                    <span
                      aria-hidden="true"
                      className={cx(
                        "size-3.5 shrink-0 rounded-full",
                        picked
                          ? "bg-accent shadow-[inset_0_0_0_3px_var(--accent-tint)]"
                          : "shadow-[inset_0_0_0_1.5px_var(--line-strong)]",
                      )}
                    />
                    <span className="min-w-0 flex-1">
                      <span className="block truncate text-meta font-medium text-ink">{task.title}</span>
                      <span className="mt-0.5 flex items-center gap-1.5 text-submeta text-ink-3">
                        <span className={cx("size-1.5 shrink-0 rounded-full", taskPhaseDotClass(task.phase))} />
                        <span>{taskPhaseLabel(task.phase)}</span>
                      </span>
                    </span>
                    {linked && (
                      <Pill>
                        {linked.following ? t("inbox-inboxdetail.following_task") : t("inbox-task-link.already_linked")}
                      </Pill>
                    )}
                  </button>
                );
              })
            )}
          </div>
        </div>

        {/* Static snapshot vs Continuous entity follow-up (single item with external_entities) */}
        {hasEntities && (
          <div className="flex flex-col gap-2" data-testid="inbox-link-mode-section">
            <span className="text-label font-medium text-ink-2">{t("inbox-task-link.mode_heading")}</span>
            <div role="radiogroup" aria-label={t("inbox-task-link.mode_heading")} className="grid grid-cols-1 gap-2 sm:grid-cols-2">
              <button
                type="button"
                role="radio"
                aria-checked={effectiveMode === "static"}
                data-testid="inbox-link-mode-static"
                onClick={() => setMode("static")}
                className={cx(
                  "flex flex-col gap-1 rounded-control border p-2.5 text-left transition-colors",
                  effectiveMode === "static"
                    ? "border-accent bg-accent-tint/60"
                    : "border-line bg-surface hover:bg-hover",
                )}
              >
                <span className="flex items-center gap-1.5 text-meta font-medium text-ink">
                  <Icon name="inbox" size={13} className="shrink-0 text-ink-2" />
                  <span>{t("inbox-task-link.mode_static_title")}</span>
                </span>
                <span className="text-submeta leading-snug text-ink-3">{t("inbox-task-link.mode_static_desc")}</span>
              </button>

              <button
                type="button"
                role="radio"
                aria-checked={effectiveMode === "entity"}
                data-testid="inbox-link-mode-entity"
                onClick={() => {
                  setMode("entity");
                  setForwardOnce(false);
                }}
                className={cx(
                  "flex flex-col gap-1 rounded-control border p-2.5 text-left transition-colors",
                  effectiveMode === "entity"
                    ? "border-accent bg-accent-tint/60"
                    : "border-line bg-surface hover:bg-hover",
                )}
              >
                <span className="flex items-center gap-1.5 text-meta font-medium text-ink">
                  <Icon name="loop" size={13} className="shrink-0 text-accent-ink" />
                  <span>{t("inbox-task-link.mode_entity_title")}</span>
                </span>
                <span className="text-submeta leading-snug text-ink-3">{t("inbox-task-link.mode_entity_desc")}</span>
              </button>
            </div>

            {effectiveMode === "entity" && activeEntity && (
              <div className="flex flex-col gap-2 rounded-control border border-line bg-inset p-2.5" data-testid="inbox-link-entity-panel">
                {entities.length > 1 ? (
                  <div className="flex flex-col gap-1" role="radiogroup" aria-label={t("inbox-task-link.entity_select_label")}>
                    {entities.map((entity) => {
                      const k = entityKey(entity);
                      const on = k === entityKey(activeEntity);
                      return (
                        <button
                          key={k}
                          type="button"
                          role="radio"
                          aria-checked={on}
                          data-testid="inbox-link-entity-choice"
                          onClick={() => setSelectedEntityKey(k)}
                          className={cx(
                            "flex items-center gap-2 rounded-control px-2 py-1.5 text-left text-label transition-colors",
                            on ? "bg-surface font-medium text-ink shadow-hairline" : "text-ink-2 hover:bg-hover",
                          )}
                        >
                          <Icon name={entityKindIcon(entity.kind)} size={13} className="shrink-0 text-ink-3" />
                          <span className="min-w-0 flex-1 truncate">{entity.label}</span>
                          <span className="shrink-0 rounded-chip bg-field px-1.5 py-0.5 text-submeta text-ink-3">{entity.kind}</span>
                        </button>
                      );
                    })}
                  </div>
                ) : (
                  <div className="flex items-center gap-2 text-label font-medium text-ink">
                    <Icon name={entityKindIcon(activeEntity.kind)} size={14} className="shrink-0 text-accent-ink" />
                    <span className="min-w-0 flex-1 truncate">{activeEntity.label}</span>
                  </div>
                )}

                <p
                  className="flex items-start gap-1.5 text-submeta leading-relaxed text-ink-2"
                  data-testid="inbox-link-route-hint"
                  data-delivery-route={activeEntity.delivery_route}
                >
                  <Icon
                    name={activeEntity.delivery_route === "agent_if_live" ? "bolt" : "shield"}
                    size={13}
                    className="mt-0.5 shrink-0 text-accent-ink"
                  />
                  <span>{t(entityRouteHintKey(activeEntity.delivery_route))}</span>
                </p>
              </div>
            )}
          </div>
        )}

        {/* Bottom toggles */}
        <div className="flex flex-col gap-2 border-t border-line pt-3">
          {openItemsExist && (
            <label className="flex cursor-pointer items-center gap-2 text-label text-ink">
              <input
                type="checkbox"
                checked={markDone}
                disabled={busy}
                data-testid="inbox-link-mark-done"
                onChange={(e) => setMarkDone(e.target.checked)}
                className="size-3.5 accent-[var(--accent)]"
              />
              <span>{t("inbox-task-link.mark_done_label")}</span>
            </label>
          )}
          {effectiveMode === "static" && (
            <label className="flex cursor-pointer items-center gap-2 text-label text-ink-2">
              <input
                type="checkbox"
                checked={forwardOnce}
                disabled={busy}
                data-testid="inbox-link-forward-once"
                onChange={(e) => setForwardOnce(e.target.checked)}
                className="size-3.5 accent-[var(--accent)]"
              />
              <span>{t("inbox-task-link.forward_once_label")}</span>
            </label>
          )}
        </div>

        {submitError && (
          <p className="text-label text-red" role="alert" data-testid="inbox-link-error">{submitError}</p>
        )}
      </div>
    </Dialog>
  );
}
