import { useEffect, useState, type ReactNode } from "react";
import { t } from "../../../i18n";
import { safeWebURL } from "../../../lib/format";
import { waitSummary } from "../../../lib/state-labels";
import { openMergePRs, triage } from "../../../lib/todo-triage";
import type { TodoActiveBlocker } from "../../../lib/todo-board-wire";
import type { MergeTrainTodoBadge, SessionLookup, Todo } from "../../../lib/todos";
import { primaryWaitBlocker } from "../../tasks/primary-wait";
import { Button, cx, Spinner } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { TaskWaitInfo } from "../../../views/assistant/TaskWaitInfo";
import { formatRowRepoGate, repoGatePRLabel, repoGateReasonLabel, repoGateTone, type RepoGateTone } from "../../tasks/repo-gate";

import { mergeTrainBadgeText } from "../merge-train-labels";
import { activeBlockerLink, RAW_TODO_ID_RE } from "./blocker-links";

function safeHttpUrl(raw?: string): string | undefined {
  return safeWebURL(raw);
}

function activeBlockerKindLabel(kind: string): string {
  switch (kind) {
    case "external_pr":
      return t("todos.active_blocker_kind_external_pr");
    case "todo_done":
      return t("todos.active_blocker_kind_todo_done");
    case "todo_stage":
      return t("todos.active_blocker_kind_todo_stage");
    case "merge_train":
      return t("todos.active_blocker_kind_merge_train");
    case "write_conflict":
      return t("todos.active_blocker_kind_write_conflict");
    case "owner_decision":
      return t("todos.active_blocker_kind_owner_decision");
    default:
      return kind.trim() || t("todos.active_blocker_kind_other");
  }
}

/** Compact inline form to add an external PR blocker edge under todos_v2 (#16199). */
export function TodoAddPRBlockerForm({
  value,
  error,
  busy,
  onChange,
  onSubmit,
  onCancel,
}: {
  value: string;
  error: string | null;
  busy: boolean;
  onChange: (next: string) => void;
  onSubmit: () => void;
  onCancel: () => void;
}) {
  return (
    <form
      noValidate
      data-testid="todo-add-pr-blocker-form"
      onSubmit={(e) => {
        e.preventDefault();
        onSubmit();
      }}
      className="mt-2 rounded-control border border-line bg-inset/70 p-2.5 text-meta"
    >
      <div className="flex flex-wrap items-center gap-1.5">
        <input
          type="url"
          value={value}
          disabled={busy}
          autoFocus
          data-testid="todo-add-pr-blocker-input"
          aria-label={t("todos.active_blocker_pr_input_aria")}
          placeholder={t("todos.active_blocker_pr_placeholder")}
          onChange={(e) => onChange(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "Escape" && !busy && !e.nativeEvent.isComposing && e.nativeEvent.keyCode !== 229) {
              e.preventDefault();
              onCancel();
            }
          }}
          className="h-7 min-w-0 flex-1 rounded-control border border-line bg-surface px-2 text-meta text-ink outline-none placeholder:text-ink-3 focus:border-accent disabled:opacity-50"
        />
        <Button
          type="submit"
          tone="primary"
          size="sm"
          busy={busy}
          disabled={busy}
          testId="todo-add-pr-blocker-submit"
          className="h-7 shrink-0 px-2.5 text-label whitespace-nowrap"
        >
          {t("todos.active_blocker_pr_submit")}
        </Button>
        <Button
          type="button"
          tone="quiet"
          size="sm"
          disabled={busy}
          testId="todo-add-pr-blocker-cancel"
          onClick={onCancel}
          className="h-7 shrink-0 px-2 text-label whitespace-nowrap"
        >
          {t("todos.active_blocker_pr_cancel")}
        </Button>
      </div>
      {error && (
        <p data-testid="todo-add-pr-blocker-error" role="alert" className="mt-1.5 text-submeta text-red">
          {error}
        </p>
      )}
    </form>
  );
}

function parseInternalTodoBlockerId(
  blocker: TodoActiveBlocker,
  allTodosById?: ReadonlyMap<string, Todo>,
): string | null {
  const ref = blocker.target_ref.trim();
  if (!ref) return null;
  if (blocker.kind === "todo_stage" && ref.includes(":")) {
    const head = ref.split(":")[0]!.trim();
    if (head && (allTodosById?.has(head) || RAW_TODO_ID_RE.test(head))) return head;
  }
  if (
    blocker.kind === "todo_done" ||
    blocker.kind === "todo_stage" ||
    allTodosById?.has(ref) ||
    RAW_TODO_ID_RE.test(ref)
  ) {
    return ref;
  }
  return null;
}

function resolveInternalTodoBlocker(
  blocker: TodoActiveBlocker,
  allTodosById?: ReadonlyMap<string, Todo>,
  fallbackTodoTitle?: string,
): { todoId: string; title: string; navigable: boolean } | null {
  const todoId = parseInternalTodoBlockerId(blocker, allTodosById);
  if (!todoId) return null;
  const localTodo = allTodosById?.get(todoId);
  const title =
    blocker.target_title?.trim() ||
    localTodo?.title?.trim() ||
    fallbackTodoTitle?.trim() ||
    t("todos.active_blocker_linked_todo");
  const navigable = Boolean(localTodo) || blocker.kind === "todo_done" || blocker.kind === "todo_stage";
  return { todoId, title, navigable };
}

/** Compact strip of active persistent blocker edges projected by the server under todos_v2 (#16135, #16138, #16199). */
function TodoActiveBlockersStrip({
  blockers,
  allTodosById,
  onOpenTodo,
  waitTarget,
  canAddPR = false,
  addingPROpen = false,
  onToggleAddPR,
  cancellingId = null,
  onCancelBlocker,
  embedded = false,
}: {
  blockers: readonly TodoActiveBlocker[];
  allTodosById?: ReadonlyMap<string, Todo>;
  onOpenTodo?: (id: string) => void;
  waitTarget?: { blocker: TodoActiveBlocker; title: string };
  canAddPR?: boolean;
  addingPROpen?: boolean;
  onToggleAddPR?: () => void;
  cancellingId?: string | null;
  onCancelBlocker?: (blockerId: string) => void;
  embedded?: boolean;
}) {
  return (
    <section
      data-testid="todo-active-blockers"
      aria-label={t("todos.active_blockers_region")}
      className={
        embedded
          ? "text-meta text-ink-2"
          : "mt-3 rounded-control border border-orange/30 bg-orange-tint/40 px-3 py-2 text-meta text-ink-2"
      }
    >
      <div className="mb-1.5 flex items-center justify-between gap-2 text-label font-semibold text-orange">
        <span className="inline-flex min-w-0 items-center gap-1.5">
          <Icon name="alertCircle" size={12} stroke={2} className="shrink-0" />
          <span className="truncate">{t("todos.active_blockers_title", { count: blockers.length })}</span>
        </span>
        {canAddPR && onToggleAddPR && (
          <Button
            tone="quiet"
            size="sm"
            icon="plus"
            expanded={addingPROpen}
            testId="todo-add-pr-blocker-btn"
            onClick={onToggleAddPR}
            className="h-6 shrink-0 border border-line bg-surface px-2 text-label whitespace-nowrap text-ink-2 hover:bg-hover"
          >
            {t("todos.active_blocker_add_pr")}
          </Button>
        )}
      </div>
      <ul className="flex flex-col gap-1">
        {blockers.map((blocker) => {
          const link = activeBlockerLink(blocker.target_ref);
          const internalTodo = link ? null : resolveInternalTodoBlocker(blocker, allTodosById, waitTarget?.blocker === blocker ? waitTarget.title : undefined);
          const displayTarget = link?.label ?? internalTodo?.title ?? blocker.target_ref;
          const attempts = typeof blocker.attempts === "number" && blocker.attempts > 0 ? blocker.attempts : 0;
          const cancelling = cancellingId === blocker.id;
          return (
            <li
              key={blocker.id}
              data-testid="todo-active-blocker-item"
              data-blocker-kind={blocker.kind}
              className="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-xs"
            >
              <span
                data-testid="todo-active-blocker-kind"
                className="shrink-0 rounded-chip bg-surface px-1.5 py-0.5 text-submeta font-medium text-ink-2 shadow-hairline"
              >
                {activeBlockerKindLabel(blocker.kind)}
              </span>
              {link ? (
                <a
                  href={link.url}
                  target="_blank"
                  rel="noreferrer noopener"
                  data-testid="todo-active-blocker-link"
                  className="inline-flex min-w-0 items-center gap-1 truncate font-medium text-accent-ink hover:underline"
                >
                  <span className="truncate">{link.label}</span>
                  <Icon name="external" size={11} stroke={2} className="shrink-0" />
                </a>
              ) : internalTodo && internalTodo.navigable && onOpenTodo ? (
                <button
                  type="button"
                  data-testid="todo-active-blocker-todo-link"
                  data-blocker-todo-id={internalTodo.todoId}
                  onClick={() => onOpenTodo(internalTodo.todoId)}
                  className="touch-hit inline-flex min-w-0 items-center gap-1 truncate font-medium text-accent-ink hover:underline focus-visible:outline-2 focus-visible:outline-accent"
                >
                  <span className="truncate">{internalTodo.title}</span>
                  <Icon name="chevronRight" size={11} stroke={2.2} className="shrink-0" />
                </button>
              ) : (
                <span data-testid="todo-active-blocker-target" className="min-w-0 truncate text-ink">
                  {displayTarget}
                </span>
              )}
              {attempts > 0 && (
                <span
                  data-testid="todo-active-blocker-attempts"
                  className="shrink-0 rounded-chip bg-surface px-1.5 py-0.5 text-submeta text-ink-3 tabular-nums shadow-hairline"
                >
                  {t("todos.active_blocker_attempts", { count: attempts })}
                </span>
              )}
              {onCancelBlocker && (
                <button
                  type="button"
                  data-testid={`todo-cancel-blocker-${blocker.id}`}
                  disabled={cancelling}
                  aria-label={t("todos.active_blocker_cancel_aria", { target: displayTarget })}
                  title={t("todos.active_blocker_cancel")}
                  onClick={() => onCancelBlocker(blocker.id)}
                  className="touch-hit ml-auto inline-flex h-5 w-5 shrink-0 items-center justify-center rounded-chip text-ink-3 transition-colors hover:bg-hover hover:text-ink focus-visible:outline-2 focus-visible:outline-accent disabled:opacity-50"
                >
                  {cancelling ? <Spinner size={11} /> : <Icon name="x" size={12} stroke={2} />}
                </button>
              )}
            </li>
          );
        })}
      </ul>
    </section>
  );
}

/**
 * Unified progressive focus banner under todos_v2 (#17696): merges active wait state, active blockers,
 * target repo gate, and merge-train status into one grounded card instead of stacking up to four banners.
 */
export function TodoDetailFocusBanner({
  todo,
  lookup,
  allTodosById,
  onOpenTodo,
  mergeTrainBadge,
  canAddPR,
  addingPROpen,
  onToggleAddPR,
  prBlockerForm,
  cancellingBlockerId,
  onCancelBlocker,
}: {
  todo: Todo;
  lookup?: SessionLookup;
  allTodosById?: ReadonlyMap<string, Todo>;
  onOpenTodo?: (id: string) => void;
  mergeTrainBadge?: MergeTrainTodoBadge;
  canAddPR: boolean;
  addingPROpen: boolean;
  onToggleAddPR: () => void;
  prBlockerForm?: ReactNode;
  cancellingBlockerId: string | null;
  onCancelBlocker: (blockerId: string) => void;
}) {
  const [expanded, setExpanded] = useState(false);

  useEffect(() => {
    setExpanded(false);
  }, [todo.id]);

  const blockers = todo.active_blockers;
  const repoGate = todo.repo_gate;
  const primary = todo.primary_wait;
  const wait = primary ?? todo.wait;
  const legacyParkedMerges = !wait && !repoGate &&
    (todo.view ? todo.view.section === "waiting" : triage(todo, lookup, Date.now()).section === "parked")
    ? openMergePRs(todo, Date.now())
    : [];
  const waitBlocker = primary && blockers ? primaryWaitBlocker(primary, blockers) : undefined;
  const waitMergedIntoBlockers = waitBlocker && wait &&
    !(wait.contact || wait.reason || wait.wake_condition || wait.wake_at || wait.until || wait.step || wait.pr_blockers?.length || wait.watch);
  const waitTarget = primary?.target_kind === "todo" && waitBlocker && primary.waiting_on && !RAW_TODO_ID_RE.test(primary.waiting_on)
    ? { blocker: waitBlocker, title: primary.waiting_on }
    : undefined;

  type FocusEntry = {
    key: "repo_gate" | "mergetrain" | "blockers" | "wait";
    priority: number;
    chip: string;
    render: () => ReactNode;
  };

  const entries: FocusEntry[] = [];

  if (repoGate) {
    const tone = repoGateTone(repoGate.state);
    const isBlocked = tone === "red";
    const toneText: Record<RepoGateTone, string> = {
      green: "text-green",
      red: "text-red",
      orange: "text-orange",
      muted: "text-ink-3",
    };
    const headline =
      repoGate.state === "reference_only"
        ? t("todos.repo_gate_detail_reference_only", { count: repoGate.reference_count })
        : repoGate.state === "ready"
          ? t("todos.repo_gate_detail_ready", { ready: repoGate.ready_count, total: repoGate.target_count })
          : repoGate.blocking_repo?.trim()
            ? t("todos.repo_gate_detail_blocked", {
                ready: repoGate.ready_count,
                total: repoGate.target_count,
                repo: repoGate.blocking_repo.trim(),
              })
            : t("todos.repo_gate_detail_pending", { ready: repoGate.ready_count, total: repoGate.target_count });
    const reasonText = repoGateReasonLabel(repoGate);
    const blockingPR = safeWebURL(repoGate.blocking_pr);
    entries.push({
      key: "repo_gate",
      priority: isBlocked ? 0 : 5,
      chip: formatRowRepoGate(repoGate),
      render: () => (
        <div
          data-testid="todo-detail-repo-gate"
          data-gate-state={repoGate.state}
          className="flex flex-wrap items-center justify-between gap-2 text-submeta"
        >
          <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-0.5">
            <span className={cx("inline-flex items-center gap-1.5 font-medium", toneText[tone])}>
              <Icon name={tone === "green" ? "check" : "alertCircle"} size={13} className="shrink-0" />
              <span className="tabular-nums">{headline}</span>
            </span>
            {repoGate.state !== "reference_only" && repoGate.state !== "ready" && reasonText && (
              <span data-testid="todo-detail-repo-gate-reason" className="text-ink-2">
                · {reasonText}
              </span>
            )}
            {repoGate.state !== "reference_only" && repoGate.reference_count > 0 && (
              <span data-testid="todo-detail-repo-gate-refs" className="text-ink-3 tabular-nums">
                · {t("todos.repo_gate_detail_refs_note", { count: repoGate.reference_count })}
              </span>
            )}
          </div>
          {blockingPR && (
            <a
              href={blockingPR}
              target="_blank"
              rel="noreferrer noopener"
              data-testid="todo-detail-repo-gate-pr"
              className="touch-hit inline-flex shrink-0 items-center gap-1 font-medium whitespace-nowrap text-accent-ink hover:underline"
            >
              <span>{repoGatePRLabel(blockingPR)}</span>
              <Icon name="external" size={11} />
            </a>
          )}
        </div>
      ),
    });
  }

  if (mergeTrainBadge) {
    const aheadUrl = safeHttpUrl(mergeTrainBadge.ahead_pr_url);
    const badgeText = mergeTrainBadgeText(mergeTrainBadge);
    entries.push({
      key: "mergetrain",
      priority: mergeTrainBadge.state === "escalated" ? 1 : 4,
      chip: `${t("todos.mergetrain_detail_title")} · ${badgeText}`,
      render: () => (
        <div
          data-testid="todo-detail-mergetrain"
          data-mergetrain-state={mergeTrainBadge.state}
          data-mergetrain-position={mergeTrainBadge.position}
          className="flex flex-wrap items-center justify-between gap-2 text-submeta text-ink-2"
        >
          <span className="inline-flex min-w-0 flex-wrap items-center gap-1.5">
            <span className="font-medium text-ink">{t("todos.mergetrain_detail_title")}</span>
            <span
              className={cx(
                "rounded-chip px-1.5 py-0.5 text-xs font-medium whitespace-nowrap tabular-nums",
                mergeTrainBadge.state === "escalated" ? "bg-field text-attention shadow-hairline" : "bg-surface text-ink shadow-hairline",
              )}
            >
              {badgeText}
            </span>
            {mergeTrainBadge.repo_key && (
              <span className="truncate text-ink-3">{mergeTrainBadge.repo_key}</span>
            )}
          </span>
          {aheadUrl && (
            <a
              href={aheadUrl}
              target="_blank"
              rel="noreferrer noopener"
              data-testid="todo-detail-mergetrain-ahead"
              className="inline-flex shrink-0 items-center gap-1 font-medium whitespace-nowrap text-accent-ink hover:underline"
            >
              <span>{t("todos.mergetrain_ahead_pr")}</span>
              <Icon name="external" size={11} stroke={2} className="shrink-0" />
            </a>
          )}
        </div>
      ),
    });
  }

  if (blockers?.length) {
    entries.push({
      key: "blockers",
      priority: 2,
      chip: t("todos.active_blockers_title", { count: blockers.length }),
      render: () => (
        <TodoActiveBlockersStrip
          embedded
          blockers={blockers}
          allTodosById={allTodosById}
          onOpenTodo={onOpenTodo}
          waitTarget={waitTarget}
          canAddPR={canAddPR}
          addingPROpen={addingPROpen}
          onToggleAddPR={onToggleAddPR}
          cancellingId={cancellingBlockerId}
          onCancelBlocker={onCancelBlocker}
        />
      ),
    });
  }

  if (wait && !waitMergedIntoBlockers) {
    entries.push({
      key: "wait",
      priority: 3,
      chip: waitSummary(wait),
      render: () => (
        <div className="select-text">
          <TaskWaitInfo todo={{ ...todo, wait }} expanded />
        </div>
      ),
    });
  } else if (legacyParkedMerges.length > 0) {
    entries.push({
      key: "wait",
      priority: 3,
      chip: t("todos.status_pr_waiting_merge"),
      render: () => (
        <div className="select-text">
          <TaskWaitInfo todo={todo} merges={legacyParkedMerges} expanded />
        </div>
      ),
    });
  }

  if (entries.length === 0) return null;

  entries.sort((a, b) => a.priority - b.priority);
  // Keep active_blockers always visible alongside a red repo_gate so clickable blockers and cancel controls are never hidden (#18345).
  const visibleEntries: FocusEntry[] = [entries[0]!];
  const secondary: FocusEntry[] = [];
  for (const entry of entries.slice(1)) {
    if (entry.key === "blockers") {
      visibleEntries.push(entry);
    } else {
      secondary.push(entry);
    }
  }
  const hasVisibleBlockers = visibleEntries.some((e) => e.key === "blockers");

  return (
    <section
      data-testid="todo-detail-focus-banner"
      data-focus-count={entries.length}
      aria-label={t("todos.detail_focus_region")}
      className="mt-3 rounded-control border border-line bg-inset px-3 py-2.5 text-meta text-ink-2"
    >
      <div className="flex flex-col gap-2">
        {visibleEntries.map((entry, index) => (
          <div key={entry.key} className={index > 0 ? "border-t border-line/70 pt-2" : undefined}>
            {entry.render()}
          </div>
        ))}
      </div>
      {(secondary.length > 0 || (canAddPR && !hasVisibleBlockers)) && (
        <>
          <div className="mt-2 flex flex-wrap items-center gap-1.5 border-t border-line/70 pt-2">
            {secondary.map((item) => (
              <button
                key={item.key}
                type="button"
                data-testid={`todo-detail-focus-chip-${item.key}`}
                aria-expanded={expanded}
                title={item.chip}
                onClick={() => setExpanded((v) => !v)}
                className="touch-hit min-w-0 max-w-md truncate rounded-chip bg-surface px-1.5 py-0.5 text-submeta text-ink-2 shadow-hairline transition-colors hover:bg-hover hover:text-ink focus-visible:outline-2 focus-visible:outline-accent"
              >
                {item.chip}
              </button>
            ))}
            <div className="ml-auto flex shrink-0 items-center gap-1.5">
              {canAddPR && !hasVisibleBlockers && (
                <Button
                  tone="quiet"
                  size="sm"
                  icon="plus"
                  expanded={addingPROpen}
                  testId="todo-add-pr-blocker-btn"
                  onClick={onToggleAddPR}
                  className="h-6 shrink-0 border border-line bg-surface px-2 text-label whitespace-nowrap text-ink-2 hover:bg-hover"
                >
                  {t("todos.active_blocker_add_pr")}
                </Button>
              )}
              {secondary.length > 0 && (
                <button
                  type="button"
                  data-testid="todo-detail-focus-more"
                  aria-expanded={expanded}
                  onClick={() => setExpanded((v) => !v)}
                  className="touch-hit inline-flex h-6 shrink-0 items-center gap-1 rounded-chip px-1.5 text-submeta font-medium whitespace-nowrap text-accent-ink hover:bg-hover focus-visible:outline-2 focus-visible:outline-accent"
                >
                  <span>
                    {expanded
                      ? t("todos.detail_focus_less")
                      : t("todos.detail_focus_more", { count: secondary.length })}
                  </span>
                  <Icon
                    name="chevron"
                    size={10}
                    stroke={2.2}
                    className={cx("shrink-0 transition-transform", expanded ? "" : "-rotate-90")}
                  />
                </button>
              )}
            </div>
          </div>
          {expanded && secondary.length > 0 && (
            <div data-testid="todo-detail-focus-extra" className="mt-2 flex flex-col gap-2 border-t border-line/70 pt-2">
              {secondary.map((item) => (
                <div key={item.key}>{item.render()}</div>
              ))}
            </div>
          )}
        </>
      )}
      {addingPROpen && prBlockerForm}
    </section>
  );
}
