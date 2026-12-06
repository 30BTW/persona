// Single-screen Decision Queue panel strictly gated behind `todos_v2 === true` (#15757, #18345).
// Lets the owner resolve multiple pending decisions in one batch via POST /api/v1/todos/decisions/batch:
// - Mode A: pick an explicit option per item (never pre-selected or auto-picked).
// - Mode B: check one or more items and type a shared reply that submits directly with the batch.
// Binds drafts, two-step confirmation, and results to each item's displayed ask round (`expected_ask_id` / `expected_asked_at`).
import { useEffect, useMemo, useState } from "react";
import { t } from "../../../i18n";
import { errorText } from "../../../lib/api";
import { safeWebURL } from "../../../lib/format";
import type { TodoDecisionBatchItem, TodoDecisionBatchResponse, TodoDecisionBatchResult } from "../../../lib/todos";
import type {
  TodoAskID, TodoDecisionAsk, TodoDecisionCauseKind, TodoDecisionGroup, TodoDecisionGroupsResponse, TodoPendingDecision,
} from "../../../lib/todo-board-wire";
import { Button, cx, Dialog } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { EvidenceLinks } from "../../../views/assistant/EvidenceLink";

import { fetchTodoDecisionGroups, submitTodoDecisionsBatch } from "./decision-queue-api";

export type DecisionDraftChoice =
  | { kind: "option"; value: string }
  | { kind: "reply"; value: string };

export type DecisionQueueItem = TodoPendingDecision & { title: string; directionLabel?: string };
type RoundAnswer = TodoDecisionBatchItem & {
  todo_id: TodoPendingDecision["todo_id"];
  expected_ask_id: TodoAskID;
  expected_asked_at: string;
};

function decisionRoundKey(todoId: string, askedAt: string, askId: string): string {
  return JSON.stringify([todoId, askedAt, askId]);
}

function decisionKey(item: TodoPendingDecision): string {
  return decisionRoundKey(item.todo_id, item.asked_at, item.ask_id);
}

function isTwoStepDecision(ask: TodoDecisionAsk): boolean {
  return ask.why_owner === "irreversible" || ask.why_owner === "visible_to_others";
}

/** Build the ordered batch payload from explicit per-item choices and checked items covered by the shared reply. */
function buildDecisionBatchItems(
  items: readonly DecisionQueueItem[],
  choices: ReadonlyMap<string, DecisionDraftChoice>,
  checkedRounds: ReadonlySet<string>,
  sharedReply: string,
  settledRounds: ReadonlySet<string>,
): RoundAnswer[] {
  const trimmedShared = sharedReply.trim();
  const payload: RoundAnswer[] = [];
  for (const td of items) {
    const key = decisionKey(td);
    if (settledRounds.has(key)) continue;
    const target = {
      todo_id: td.todo_id,
      expected_asked_at: td.asked_at,
      expected_ask_id: td.ask_id,
    };
    const explicit = choices.get(key);
    if (explicit) {
      if (explicit.kind === "option" && explicit.value.trim()) {
        payload.push({ ...target, option: explicit.value.trim() });
      } else if (explicit.kind === "reply" && explicit.value.trim()) {
        payload.push({ ...target, reply: explicit.value.trim() });
      }
      continue;
    }
    if (checkedRounds.has(key) && trimmedShared) {
      payload.push({ ...target, reply: trimmedShared });
    }
  }
  return payload;
}

export interface DecisionQueuePanelProps {
  open: boolean;
  items: readonly DecisionQueueItem[];
  onClose: () => void;
  onOpenTodo?: (todoId: string) => void;
  onRefresh?: () => void | Promise<void>;
  onSubmitBatch?: (items: readonly TodoDecisionBatchItem[]) => Promise<TodoDecisionBatchResponse>;
  onFetchGroups?: (signal?: AbortSignal) => Promise<TodoDecisionGroupsResponse>;
}

interface ClusteredDecisionGroup {
  key: string;
  cause_kind: TodoDecisionCauseKind;
  label: string;
  url?: string;
  todos: DecisionQueueItem[];
}

function safeExternalUrl(raw?: string): string | undefined {
  return safeWebURL(raw);
}

function causeKindLabel(kind: string): string | null {
  switch (kind) {
    case "shared_blocker":
      return t("todos.decision_queue_cause_shared_blocker");
    case "shared_pr":
      return t("todos.decision_queue_cause_same_pr");
    default:
      return null;
  }
}

export function DecisionQueuePanel({
  open,
  items,
  onClose,
  onOpenTodo,
  onRefresh,
  onSubmitBatch = submitTodoDecisionsBatch,
  onFetchGroups = fetchTodoDecisionGroups,
}: DecisionQueuePanelProps) {
  // Choices, checkboxes, and results belong to the displayed ask round (asked_at + ask_id).
  const [choices, setChoices] = useState<Map<string, DecisionDraftChoice>>(() => new Map());
  const [checkedRounds, setCheckedRounds] = useState<Set<string>>(() => new Set());
  const [sharedReply, setSharedReply] = useState("");
  const [armedBatchKey, setArmedBatchKey] = useState<string | null>(null);
  const [submitting, setSubmitting] = useState(false);
  const [refreshing, setRefreshing] = useState(false);
  const [requestError, setRequestError] = useState<string | null>(null);
  const [resultsByRound, setResultsByRound] = useState<Map<string, TodoDecisionBatchResult>>(() => new Map());
  const [lastSummary, setLastSummary] = useState<{ succeeded: number; failed: number } | null>(null);
  const [serverGroups, setServerGroups] = useState<TodoDecisionGroup[] | null>(null);

  // Reset transient state and fetch server-computed same-cause groups when the dialog opens fresh.
  useEffect(() => {
    if (!open) return;
    setChoices(new Map());
    setCheckedRounds(new Set());
    setSharedReply("");
    setArmedBatchKey(null);
    setRequestError(null);
    setResultsByRound(new Map());
    setLastSummary(null);
    setServerGroups(null);

    const ac = new AbortController();
    void onFetchGroups(ac.signal)
      .then((res) => {
        if (ac.signal.aborted) return;
        setServerGroups(res.groups);
      })
      .catch(() => {
        if (!ac.signal.aborted) setServerGroups(null);
      });
    return () => ac.abort();
  }, [open, onFetchGroups]);

  const settledRounds = useMemo(() => {
    const out = new Set<string>();
    for (const [id, res] of resultsByRound) {
      if (res.ok) out.add(id);
    }
    return out;
  }, [resultsByRound]);

  const activeItems = useMemo(
    () => items.filter((td) => !settledRounds.has(decisionKey(td))),
    [items, settledRounds],
  );

  const batchPayload = useMemo(
    () => buildDecisionBatchItems(items, choices, checkedRounds, sharedReply, settledRounds),
    [items, choices, checkedRounds, sharedReply, settledRounds],
  );

  const twoStepReadyIds = useMemo(() => {
    const byId = new Map(items.map((td) => [td.todo_id, td]));
    const ids = new Set<string>();
    for (const entry of batchPayload) {
      const td = byId.get(entry.todo_id);
      if (td && isTwoStepDecision(td.ask)) {
        ids.add(entry.todo_id);
      }
    }
    return ids;
  }, [items, batchPayload]);

  const currentBatchFingerprint = useMemo(() => JSON.stringify(batchPayload), [batchPayload]);
  const confirmArmed = twoStepReadyIds.size > 0 && armedBatchKey === currentBatchFingerprint;

  const allActiveChecked =
    activeItems.length > 0 && activeItems.every((td) => checkedRounds.has(decisionKey(td)));

  const clearItemError = (key: string) => {
    setResultsByRound((prev) => {
      const existing = prev.get(key);
      if (!existing || existing.ok) return prev;
      const next = new Map(prev);
      next.delete(key);
      return next;
    });
  };

  const toggleOption = (key: string, optionLabel: string) => {
    setRequestError(null);
    setArmedBatchKey(null);
    setChoices((prev) => {
      const next = new Map(prev);
      const current = next.get(key);
      if (current?.kind === "option" && current.value === optionLabel) {
        next.delete(key);
      } else {
        next.set(key, { kind: "option", value: optionLabel });
      }
      return next;
    });
    // Selecting an explicit option moves this round out of Mode B shared-reply selection.
    setCheckedRounds((prev) => {
      if (!prev.has(key)) return prev;
      const next = new Set(prev);
      next.delete(key);
      return next;
    });
    clearItemError(key);
  };

  const toggleChecked = (key: string) => {
    setRequestError(null);
    setArmedBatchKey(null);
    let added = false;
    setCheckedRounds((prev) => {
      const next = new Set(prev);
      if (next.has(key)) {
        next.delete(key);
      } else {
        next.add(key);
        added = true;
      }
      return next;
    });
    if (added) {
      setChoices((prev) => {
        if (!prev.has(key)) return prev;
        const next = new Map(prev);
        next.delete(key);
        return next;
      });
    }
    clearItemError(key);
  };

  const selectAllActive = () => {
    setArmedBatchKey(null);
    setCheckedRounds(new Set(activeItems.map(decisionKey)));
  };

  const clearChecked = () => {
    setArmedBatchKey(null);
    setCheckedRounds(new Set());
  };

  const toggleGroupChecked = (groupTodos: readonly DecisionQueueItem[]) => {
    const activeGroupRounds = groupTodos.map(decisionKey).filter((key) => !settledRounds.has(key));
    if (activeGroupRounds.length === 0) return;
    setArmedBatchKey(null);
    setCheckedRounds((prev) => {
      const next = new Set(prev);
      const allSelected = activeGroupRounds.every((id) => next.has(id));
      for (const id of activeGroupRounds) {
        if (allSelected) next.delete(id);
        else next.add(id);
      }
      return next;
    });
  };

  const clusteredGroups = useMemo<ClusteredDecisionGroup[] | null>(() => {
    if (!serverGroups || serverGroups.length === 0 || items.length === 0) return null;
    const byId = new Map(items.map((td) => [td.todo_id, td]));
    const assigned = new Set<string>();
    const out: ClusteredDecisionGroup[] = [];
    for (const g of serverGroups) {
      const todos: DecisionQueueItem[] = [];
      for (const id of g.todo_ids) {
        if (assigned.has(id)) continue;
        const td = byId.get(id);
        if (td) {
          assigned.add(id);
          todos.push(td);
        }
      }
      if (todos.length > 0) {
        out.push({
          key: g.key,
          cause_kind: g.cause_kind,
          label: g.label?.trim() || t("todos.decision_queue_group_other"),
          url: safeExternalUrl(g.url),
          todos,
        });
      }
    }
    if (out.length === 0) return null;
    const remaining = items.filter((td) => !assigned.has(td.todo_id));
    if (remaining.length > 0) {
      out.push({
        key: "standalone:unlisted",
        cause_kind: "singleton",
        label: t("todos.decision_queue_group_other"),
        todos: remaining,
      });
    }
    return out;
  }, [serverGroups, items]);

  const handleManualRefresh = async () => {
    if (!onRefresh || refreshing || submitting) return;
    setRefreshing(true);
    setArmedBatchKey(null);
    try {
      await Promise.resolve(onRefresh());
    } catch (e) {
      setRequestError(errorText(e));
    } finally {
      setRefreshing(false);
    }
  };

  const handleSubmit = async () => {
    if (submitting || batchPayload.length === 0) return;
    // Two-step guard for irreversible or externally visible decisions: first press arms confirmation, second submits.
    if (twoStepReadyIds.size > 0 && !confirmArmed) {
      setArmedBatchKey(currentBatchFingerprint);
      return;
    }
    setArmedBatchKey(null);
    setSubmitting(true);
    setRequestError(null);
    try {
      const res = await onSubmitBatch(batchPayload);
      const nextResults = new Map(resultsByRound);
      const submittedRounds = new Map<string, string>(
        batchPayload.map((item) => [
          item.todo_id,
          decisionRoundKey(item.todo_id, item.expected_asked_at, item.expected_ask_id),
        ]),
      );
      const succeededRounds = new Set<string>();
      for (const r of res.results) {
        const key = submittedRounds.get(r.todo_id);
        if (!key) continue;
        nextResults.set(key, r);
        if (r.ok) succeededRounds.add(key);
      }
      setResultsByRound(nextResults);
      setLastSummary({ succeeded: res.succeeded, failed: res.failed });

      // Clear staged choices and checkboxes for succeeded items; keep failed items intact for retry/edit.
      if (succeededRounds.size > 0) {
        setChoices((prev) => {
          const next = new Map(prev);
          for (const id of succeededRounds) next.delete(id);
          return next;
        });
        setCheckedRounds((prev) => {
          const next = new Set(prev);
          for (const id of succeededRounds) next.delete(id);
          return next;
        });
        if (res.failed === 0) {
          setSharedReply("");
        }
        if (onRefresh) {
          await Promise.resolve(onRefresh()).catch(() => {});
        }
      }
    } catch (e) {
      setRequestError(errorText(e));
    } finally {
      setSubmitting(false);
    }
  };

  const totalCount = activeItems.length;
  const readyCount = batchPayload.length;
  const checkedActiveCount = activeItems.filter((td) => {
    const key = decisionKey(td);
    return !choices.has(key) && checkedRounds.has(key);
  }).length;

  return (
    <Dialog
      open={open}
      onClose={() => {
        if (!submitting) onClose();
      }}
      title={t("todos.decision_queue_title")}
      width={640}
      footer={
        <div className="flex w-full flex-wrap items-center justify-between gap-2">
          <span
            data-testid="decision-queue-ready-count"
            className="text-submeta font-medium text-ink-2 tabular-nums"
          >
            {t("todos.decision_queue_ready_count", { ready: readyCount, total: totalCount })}
          </span>
          <div className="flex items-center gap-2">
            {confirmArmed && (
              <Button
                tone="quiet"
                disabled={submitting}
                onClick={() => setArmedBatchKey(null)}
                testId="decision-queue-disarm"
              >
                {t("common.cancel")}
              </Button>
            )}
            <Button tone="quiet" disabled={submitting} onClick={onClose}>
              {t("ui-atoms.close")}
            </Button>
            <Button
              tone={confirmArmed ? "accent" : "primary"}
              busy={submitting}
              disabled={submitting || readyCount === 0}
              onClick={() => void handleSubmit()}
              testId="decision-queue-submit"
              aria-pressed={confirmArmed || undefined}
              className="whitespace-nowrap"
            >
              {confirmArmed
                ? t("todos.decision_queue_confirm_submit", { count: readyCount })
                : t("todos.decision_queue_submit", { count: readyCount })}
            </Button>
          </div>
        </div>
      }
    >
      <div data-testid="decision-queue-panel" data-confirm-armed={confirmArmed ? "true" : undefined} className="space-y-3">
        {/* Subtitle + multi-select controls */}
        <div className="flex flex-wrap items-center justify-between gap-2">
          <p className="text-submeta leading-snug text-ink-3">
            {t("todos.decision_queue_hint")}
          </p>
          {activeItems.length > 0 && (
            <div className="flex items-center gap-2 text-submeta">
              <button
                type="button"
                data-testid="decision-queue-select-all"
                disabled={submitting || allActiveChecked}
                onClick={selectAllActive}
                className="touch-hit rounded-sm px-1 font-medium whitespace-nowrap text-accent-ink transition-colors enabled:hover:underline disabled:opacity-40 focus-visible:outline-2 focus-visible:outline-accent"
              >
                {t("todos.reorganize_select_all")}
              </button>
              <button
                type="button"
                data-testid="decision-queue-clear-selection"
                disabled={submitting || checkedActiveCount === 0}
                onClick={clearChecked}
                className="touch-hit rounded-sm px-1 font-medium whitespace-nowrap text-ink-3 transition-colors enabled:hover:text-ink disabled:opacity-40 focus-visible:outline-2 focus-visible:outline-accent"
              >
                {t("todos.reorganize_clear_selection")}
              </button>
            </div>
          )}
        </div>

        {/* Two-step confirmation banner when armed for irreversible / externally visible decisions */}
        {confirmArmed && (
          <div
            role="status"
            data-testid="decision-queue-confirm-banner"
            className="flex items-start gap-2 rounded-control border border-attention/40 bg-field px-3 py-2 text-submeta text-ink shadow-hairline"
          >
            <Icon name="shieldAlert" size={14} stroke={2.1} className="mt-0.5 shrink-0 text-attention" />
            <span className="min-w-0 flex-1 leading-snug [overflow-wrap:anywhere]">
              {t("todos.decision_queue_confirm_banner", { count: twoStepReadyIds.size })}
            </span>
          </div>
        )}

        {/* Batch feedback banner */}
        {requestError && (
          <p
            role="alert"
            data-testid="decision-queue-error"
            className="rounded-control border border-red/30 bg-inset px-3 py-2 text-submeta text-red"
          >
            {requestError}
          </p>
        )}
        {!requestError && lastSummary && (
          <p
            role="status"
            data-testid="decision-queue-summary"
            className={cx(
              "rounded-control border px-3 py-2 text-submeta",
              lastSummary.failed > 0
                ? "border-attention/40 bg-field text-attention shadow-hairline"
                : "border-green/30 bg-inset text-green",
            )}
          >
            {lastSummary.failed > 0
              ? t("todos.decision_queue_partial", {
                  succeeded: lastSummary.succeeded,
                  failed: lastSummary.failed,
                })
              : t("todos.decision_queue_all_ok", { succeeded: lastSummary.succeeded })}
          </p>
        )}

        {/* Decision items list (clustered by server same-cause groups when available, else flat fallback) */}
        {items.length === 0 ? (
          <p data-testid="decision-queue-empty" className="py-6 text-center text-meta text-ink-3">
            {t("todos.decision_queue_empty")}
          </p>
        ) : (
          <div className="max-h-96 space-y-2.5 overflow-y-auto pr-0.5">
            {(() => {
              const renderItem = (td: DecisionQueueItem) => {
                const { ask } = td;
                const key = decisionKey(td);
                const result = resultsByRound.get(key);
                const settled = Boolean(result?.ok);
                const choice = choices.get(key);
                const checked = checkedRounds.has(key);
                const options = ask.options ?? [];
                const optionConsequences = options.filter(
                  (opt) => opt.leads_to,
                );
                const questionText = ask.question?.trim() || ask.verdict;
                const recommendLabel = ask.recommend?.trim() || "";
                const twoStep = isTwoStepDecision(ask);
                const itemArmed = confirmArmed && twoStepReadyIds.has(td.todo_id);
                const willUseSharedReply =
                  !settled && !choice && checked && sharedReply.trim().length > 0;
                const isStaleConflict = Boolean(result && !result.ok && result.status === 409);

                return (
                  <div
                    key={key}
                    data-testid="decision-queue-item"
                    data-todo-id={td.todo_id}
                    data-settled={settled ? "true" : undefined}
                    data-two-step={twoStep ? ask.why_owner : undefined}
                    data-confirm-armed={itemArmed ? "true" : undefined}
                    className={cx(
                      "rounded-control border p-3 transition-colors",
                      settled
                        ? "border-green/30 bg-inset"
                        : isStaleConflict
                          ? "border-attention/50 bg-field shadow-hairline"
                          : result && !result.ok
                            ? "border-red/40 bg-surface"
                            : itemArmed
                              ? "border-attention/60 bg-field ring-1 ring-attention/40"
                              : choice || willUseSharedReply
                                ? "border-accent/50 bg-accent-tint"
                                : "border-line bg-surface",
                    )}
                  >
                    <div className="flex items-start gap-2.5">
                      <input
                        type="checkbox"
                        data-testid="decision-queue-check"
                        data-todo-id={td.todo_id}
                        aria-label={t("todos.decision_queue_select_item", { title: td.title })}
                        checked={checked}
                        disabled={submitting || settled}
                        onChange={() => toggleChecked(key)}
                        className="mt-0.5 size-4 shrink-0 cursor-pointer accent-accent disabled:opacity-40"
                      />
                      <div className="min-w-0 flex-1">
                        <div className="flex flex-wrap items-center justify-between gap-2">
                          <div className="flex min-w-0 flex-1 items-center gap-1.5">
                            {onOpenTodo ? (
                              <button
                                type="button"
                                data-testid="decision-queue-open-todo"
                                data-todo-id={td.todo_id}
                                disabled={submitting}
                                onClick={() => onOpenTodo(td.todo_id)}
                                title={t("assistant-brief.open_row", { title: td.title })}
                                aria-label={t("assistant-brief.open_row", { title: td.title })}
                                className={cx(
                                  "touch-hit group inline-flex min-w-0 max-w-full items-center gap-1 rounded-sm text-left text-meta font-semibold transition-colors hover:text-accent-ink hover:underline focus-visible:outline-2 focus-visible:outline-accent disabled:opacity-50",
                                  settled ? "text-ink-2" : "text-ink",
                                )}
                              >
                                <span className="truncate">{td.title}</span>
                                <Icon
                                  name="chevronRight"
                                  size={12}
                                  stroke={2}
                                  className="shrink-0 text-ink-3 transition-colors group-hover:text-accent-ink"
                                />
                              </button>
                            ) : (
                              <span
                                className={cx(
                                  "min-w-0 truncate text-meta font-semibold",
                                  settled ? "text-ink-2" : "text-ink",
                                )}
                              >
                                {td.title}
                              </span>
                            )}
                            {td.directionLabel && (
                              <span
                                data-testid="decision-queue-direction"
                                title={td.directionLabel}
                                className="max-w-[10rem] shrink-0 truncate rounded-chip border border-line px-1.5 py-0.5 text-xs font-medium text-ink-2"
                              >
                                {td.directionLabel}
                              </span>
                            )}
                            {twoStep && !settled && (
                              <span
                                data-testid="decision-queue-caution-badge"
                                data-why-owner={ask.why_owner}
                                className="inline-flex shrink-0 items-center gap-1 rounded-chip bg-field px-1.5 py-0.5 text-xs font-medium whitespace-nowrap text-attention shadow-hairline"
                              >
                                <Icon name="shieldAlert" size={11} stroke={2.1} className="shrink-0" />
                                {ask.why_owner === "irreversible"
                                  ? t("todos.decision_queue_irreversible")
                                  : t("todos.decision_queue_visible_to_others")}
                              </span>
                            )}
                          </div>
                          {settled && (
                            <span
                              data-testid="decision-queue-item-ok"
                              className="inline-flex shrink-0 items-center gap-1 text-submeta font-medium whitespace-nowrap text-green"
                            >
                              <Icon name="check" size={12} stroke={2.4} />
                              {t("todos.decision_queue_item_submitted")}
                            </span>
                          )}
                        </div>

                        {questionText && (
                          <p className="mt-1 text-submeta leading-snug text-ink-2 [overflow-wrap:anywhere]">
                            {questionText}
                          </p>
                        )}

                        {/* Mode A: explicit option buttons (never pre-selected) */}
                        {!settled && options.length > 0 && (
                          <div className="mt-2 flex flex-wrap items-center gap-1.5" role="group" aria-label={td.title}>
                            {options.map((opt) => {
                              const selected =
                                choice?.kind === "option" && choice.value === opt.label;
                              const isRecommended =
                                Boolean(recommendLabel) && opt.label === recommendLabel;
                              return (
                                <button
                                  key={opt.label}
                                  type="button"
                                  data-testid="decision-queue-option"
                                  data-todo-id={td.todo_id}
                                  data-option={opt.label}
                                  aria-pressed={selected}
                                  disabled={submitting}
                                  onClick={() => toggleOption(key, opt.label)}
                                  className={cx(
                                    "touch-hit inline-flex max-w-full items-center gap-1.5 rounded-control border px-2.5 py-1 text-submeta font-medium whitespace-nowrap transition-colors focus-visible:outline-2 focus-visible:outline-accent disabled:opacity-50",
                                    selected
                                      ? "border-accent-ink bg-accent-ink text-surface"
                                      : "border-line bg-inset text-ink hover:border-line-strong hover:bg-hover",
                                  )}
                                >
                                  <span className="truncate">{opt.label}</span>
                                  {isRecommended && (
                                    <span
                                      data-testid="decision-queue-recommended-badge"
                                      className={cx(
                                        "rounded-chip px-1 text-xs font-normal whitespace-nowrap",
                                        selected
                                          ? "bg-surface text-accent-ink"
                                          : "bg-field text-attention shadow-hairline",
                                      )}
                                    >
                                      {t("todos.decision_queue_recommended")}
                                    </span>
                                  )}
                                </button>
                              );
                            })}
                          </div>
                        )}

                        {/* Visible option consequences (leads_to) directly under the options */}
                        {!settled && optionConsequences.length > 0 && (
                          <ul
                            data-testid="decision-queue-leads"
                            className="mt-1.5 flex min-w-0 flex-col gap-0.5 text-submeta text-ink-2"
                          >
                            {optionConsequences.map((opt) => (
                              <li key={opt.label} className="[overflow-wrap:anywhere]">
                                <span className="font-medium text-ink">{opt.label}</span>
                                {t("assistant-decisionrow.leads_to", { leads: opt.leads_to })}
                              </li>
                            ))}
                          </ul>
                        )}

                        {/* Clickable evidence link (PR / Issue / safe URL) directly under the options */}
                        {(ask.link || ask.links?.length) ? (
                          <div data-testid="decision-queue-evidence" className="mt-1.5">
                            <EvidenceLinks ask={ask} todoId={td.todo_id} />
                          </div>
                        ) : null}

                        {/* Recommendation hint when there are no structured option buttons */}
                        {!settled && options.length === 0 && recommendLabel && (
                          <p className="mt-1.5 text-submeta text-ink-3">
                            {t("assistant-brief.recommend", { option: recommendLabel })}
                          </p>
                        )}

                        {/* Pending shared reply preview when checked + shared reply typed (Mode B) */}
                        {willUseSharedReply && (
                          <div
                            data-testid="decision-queue-item-shared-preview"
                            className="mt-2 flex items-center justify-between gap-2 rounded-control border border-accent/30 bg-inset px-2.5 py-1 text-submeta text-accent-ink"
                          >
                            <span className="min-w-0 truncate">
                              {t("todos.decision_queue_shared_preview", { reply: sharedReply.trim() })}
                            </span>
                            <button
                              type="button"
                              aria-label={t("todos.decision_queue_clear_choice")}
                              disabled={submitting}
                              onClick={() => toggleChecked(key)}
                              className="touch-hit shrink-0 text-ink-3 hover:text-ink"
                            >
                              <Icon name="x" size={12} />
                            </button>
                          </div>
                        )}

                        {/* Per-item server error / stale round conflict feedback */}
                        {isStaleConflict && result ? (
                          <div
                            role="alert"
                            data-testid="decision-queue-item-error"
                            data-conflict="stale"
                            className="mt-1.5 flex flex-wrap items-center justify-between gap-2 rounded-control border border-attention/40 bg-field px-2.5 py-1.5 text-submeta shadow-hairline"
                          >
                            <span className="min-w-0 flex-1 text-ink [overflow-wrap:anywhere]">
                              <span className="font-medium text-attention">
                                {t("todos.decision_queue_stale_conflict")}
                              </span>
                              {result.error ? `${t("assistant-decisionrow.separator")}${result.error}` : ""}
                            </span>
                            {onRefresh && (
                              <Button
                                tone="secondary"
                                size="sm"
                                disabled={submitting || refreshing}
                                busy={refreshing}
                                testId="decision-queue-refresh-stale"
                                onClick={() => void handleManualRefresh()}
                              >
                                {t("todos.decision_queue_refresh")}
                              </Button>
                            )}
                          </div>
                        ) : result && !result.ok ? (
                          <p
                            role="alert"
                            data-testid="decision-queue-item-error"
                            className="mt-1.5 text-submeta text-red"
                          >
                            {result.error || t("todos.decision_queue_item_failed")}
                          </p>
                        ) : null}
                      </div>
                    </div>
                  </div>
                );
              };

              if (!clusteredGroups) {
                return items.map(renderItem);
              }

              return clusteredGroups.map((group) => {
                const activeGroupTodos = group.todos.filter((td) => !settledRounds.has(decisionKey(td)));
                const allGroupChecked =
                  activeGroupTodos.length > 0 && activeGroupTodos.every((td) => checkedRounds.has(decisionKey(td)));
                const kindTag = causeKindLabel(group.cause_kind);
                return (
                  <section
                    key={group.key}
                    data-testid="decision-queue-group"
                    data-group-key={group.key}
                    data-cause-kind={group.cause_kind}
                    className="space-y-1.5 rounded-control border border-line/80 bg-inset/40 p-2"
                  >
                    <div className="flex flex-wrap items-center justify-between gap-2 px-1 py-0.5">
                      <div className="flex min-w-0 flex-1 items-center gap-1.5">
                        <input
                          type="checkbox"
                          data-testid="decision-queue-group-select"
                          data-group-key={group.key}
                          aria-label={t("todos.decision_queue_select_group", { label: group.label })}
                          checked={allGroupChecked}
                          disabled={submitting || activeGroupTodos.length === 0}
                          onChange={() => toggleGroupChecked(group.todos)}
                          className="size-3.5 shrink-0 cursor-pointer accent-accent disabled:opacity-40"
                        />
                        {kindTag && (
                          <span className="shrink-0 rounded-chip bg-surface px-1.5 py-0.5 text-submeta font-medium whitespace-nowrap text-ink-3 shadow-hairline">
                            {kindTag}
                          </span>
                        )}
                        {group.url ? (
                          <a
                            href={group.url}
                            target="_blank"
                            rel="noreferrer noopener"
                            data-testid="decision-queue-group-link"
                            className="inline-flex min-w-0 items-center gap-1 truncate text-submeta font-semibold text-accent-ink hover:underline"
                          >
                            <span className="truncate">{group.label}</span>
                            <Icon name="external" size={11} stroke={2} className="shrink-0" />
                          </a>
                        ) : (
                          <span className="min-w-0 truncate text-submeta font-semibold text-ink-2">
                            {group.label}
                          </span>
                        )}
                      </div>
                      <span
                        data-testid="decision-queue-group-count"
                        className="shrink-0 rounded-chip bg-surface px-1.5 py-0.5 text-submeta font-medium text-ink-3 tabular-nums shadow-hairline"
                      >
                        {group.todos.length}
                      </span>
                    </div>
                    <div className="space-y-1.5">{group.todos.map(renderItem)}</div>
                  </section>
                );
              });
            })()}
          </div>
        )}

        {/* Mode B: direct shared custom reply composer for checked items */}
        {activeItems.length > 0 && (
          <div className="rounded-control border border-line bg-inset p-2.5">
            <label
              htmlFor="decision-queue-shared-reply"
              className="block text-submeta font-medium text-ink-2"
            >
              {t("todos.decision_queue_shared_label", { count: checkedActiveCount })}
            </label>
            <div className="mt-1.5 flex items-center gap-2">
              <input
                id="decision-queue-shared-reply"
                data-testid="decision-queue-shared-reply"
                type="text"
                value={sharedReply}
                disabled={submitting}
                placeholder={t("todos.decision_queue_shared_placeholder")}
                onChange={(e) => {
                  setSharedReply(e.target.value);
                  setArmedBatchKey(null);
                }}
                onKeyDown={(e) => {
                  if (e.nativeEvent.isComposing) return;
                  if (e.key === "Enter" && checkedActiveCount > 0 && sharedReply.trim()) {
                    e.preventDefault();
                    void handleSubmit();
                  }
                }}
                className="h-8 min-w-0 flex-1 rounded-control border border-line bg-surface px-2.5 text-meta text-ink placeholder:text-ink-3 focus-visible:outline-2 focus-visible:outline-accent disabled:opacity-50"
              />
              {sharedReply.length > 0 && (
                <button
                  type="button"
                  data-testid="decision-queue-clear-shared"
                  aria-label={t("todos.decision_queue_clear_choice")}
                  disabled={submitting}
                  onClick={() => {
                    setSharedReply("");
                    setArmedBatchKey(null);
                  }}
                  className="touch-hit inline-flex size-8 shrink-0 items-center justify-center rounded-control text-ink-3 transition-colors hover:bg-hover hover:text-ink focus-visible:outline-2 focus-visible:outline-accent disabled:opacity-40"
                >
                  <Icon name="x" size={14} />
                </button>
              )}
            </div>
          </div>
        )}
      </div>
    </Dialog>
  );
}
