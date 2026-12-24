// Lazy-loaded batch selection bar, confirmation dialog, and outcome summary for Web Agents lists.
// Respects core/agents.row-menu personalization (showArchive / showClose), skips folded/hidden rows,
// prevents duplicate submissions, and supports retrying failed items without repeating succeeded ones.
import { useCallback, useEffect, useMemo, useRef, useState, type RefObject } from "react";
import { t } from "../../i18n";
import { AGENT_ARCHIVES_FEATURE } from "../../lib/agent-archives";
import {
  agentSelectionDomKey,
  agentSelectionKey,
  createAppBatchDeps,
  executeBatchArchive,
  executeBatchClose,
  mergeBatchRetrySummary,
  planBatchClose,
  type BatchActionDeps,
  type BatchActionKind,
  type BatchClosePlan,
  type BatchExecutionSummary,
  type BatchItemOutcome,
} from "../../lib/agent-batch-actions";
import { sessionTitle } from "../../lib/format";
import { machineWithHub } from "../../lib/mesh";
import type { AgentSelectionController } from "../../lib/agent-selection";
import { useStore } from "../../lib/store";
import type { Machine, Session } from "../../lib/types";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { PHONE, useMedia } from "../../lib/viewport";
import { Button, cx, Dialog, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { AGENT_ROW_SELECT, projectAgentRowMenu } from "./agent-row-menu-placements";

export interface AgentSelectionBarProps {
  selection: AgentSelectionController;
  /** Container wrapping the Agents list so folded ([inert]) selected rows can be pruned before acting. */
  containerRef?: RefObject<HTMLElement | null>;
  /** Compact variant for narrow sidebars vs full width for /agents directory. */
  compact?: boolean;
  /** Optional controlled batch dependencies for tests. */
  deps?: BatchActionDeps;
}

/** Collect composite DOM keys of rows currently hidden inside a folded section (`[inert]`). */
function findFoldedSelectionDomKeys(container: HTMLElement | null | undefined): Set<string> {
  const hidden = new Set<string>();
  if (!container) return hidden;
  const rows = container.querySelectorAll<HTMLElement>("[data-agent-select-key]");
  for (const row of rows) {
    if (row.closest("[inert]")) {
      const domKey = row.getAttribute("data-agent-select-key");
      if (domKey) hidden.add(domKey);
    }
  }
  return hidden;
}

function BatchActionSlot({
  kind,
  compact,
  runningKind,
  disabled,
  title,
  trigger,
}: {
  kind: BatchActionKind;
  compact: boolean;
  runningKind: BatchActionKind | null;
  disabled: boolean;
  title?: string;
  trigger: (kind: BatchActionKind) => void;
}) {
  const publicPlacements = usePublicUIPlacements();
  const formFactor = useMedia(PHONE) ? "compact" : "regular";
  const rowMenuPlacements = useMemo(
    () => projectAgentRowMenu(publicPlacements, formFactor),
    [publicPlacements, formFactor],
  );
  const isArchive = kind === "archive";
  return rowMenuPlacements.showSelect ? (
    /* projected core/agents.row-select batch action button */
    <Button
      tone={isArchive ? "secondary" : "danger"}
      size="sm"
      icon={isArchive ? "archive" : "x"}
      testId={isArchive ? "agent-batch-archive" : "agent-batch-close"}
      data-ui-placement={AGENT_ROW_SELECT}
      busy={runningKind === kind}
      disabled={disabled}
      title={title}
      onClick={() => trigger(kind)}
      className={cx("whitespace-nowrap", compact && "min-w-0 flex-1 justify-center")}
    >
      {isArchive ? t("agentmenus.batch_archive") : t("agentmenus.batch_close")}
    </Button>
  ) : null;
}

export function AgentSelectionBar({ selection, containerRef, compact = false, deps: controlledDeps }: AgentSelectionBarProps) {
  const features = useStore((s) => s.features);
  const machines = useStore((s) => s.machines);
  const readOnly = useStore((s) => s.readOnlySession);
  const publicPlacements = usePublicUIPlacements();
  const formFactor = useMedia(PHONE) ? "compact" : "regular";
  const rowMenuPlacements = useMemo(
    () => projectAgentRowMenu(publicPlacements, formFactor),
    [publicPlacements, formFactor],
  );

  const [runningKind, setRunningKind] = useState<BatchActionKind | null>(null);
  const [closePlan, setClosePlan] = useState<BatchClosePlan | null>(null);
  const [result, setResult] = useState<BatchExecutionSummary | null>(null);
  const submittingRef = useRef(false);

  const deps = useMemo(
    () => controlledDeps ?? createAppBatchDeps(selection.lookupSession),
    [controlledDeps, selection.lookupSession],
  );

  // Real scope change (filter, grouping, search): always clear both stale confirmation and prior batch result.
  const prevScopeVersion = useRef(selection.scopeVersion);
  useEffect(() => {
    if (prevScopeVersion.current === selection.scopeVersion) return;
    prevScopeVersion.current = selection.scopeVersion;
    setClosePlan(null);
    setResult(null);
  }, [selection.scopeVersion]);

  // Ordinary hidden-row prune (e.g. Show less / Earlier fold within the same scope):
  // invalidate stale close confirmation, but preserve prior failure feedback (Retry stays scoped to visible rows).
  const prevHiddenVersion = useRef(selection.hiddenVersion);
  useEffect(() => {
    if (prevHiddenVersion.current === selection.hiddenVersion) return;
    prevHiddenVersion.current = selection.hiddenVersion;
    setClosePlan(null);
  }, [selection.hiddenVersion]);

  const lastPrunedSeqRef = useRef(0);
  const prunedNotice = useMemo(() => {
    if (!selection.prunedEvent) return null;
    return t(
      selection.prunedEvent.kind === "scope"
        ? "agentmenus.batch_cleared_on_scope_change"
        : "agentmenus.batch_pruned_hidden",
      { count: selection.prunedEvent.count },
    );
  }, [selection.prunedEvent]);

  useEffect(() => {
    const ev = selection.prunedEvent;
    if (!ev || ev.seq === lastPrunedSeqRef.current || !prunedNotice) return;
    lastPrunedSeqRef.current = ev.seq;
    toast(prunedNotice, "info");
  }, [selection.prunedEvent, prunedNotice]);

  // Clear dialogs when selection mode exits and no result needs review.
  useEffect(() => {
    if (!selection.active) {
      setClosePlan(null);
    }
  }, [selection.active]);

  const filterActiveVisibleTargets = useCallback((items: readonly Session[]): Session[] => {
    // Intersect with currently selected sessions, logical visible set (when reported), and unfolded DOM rows.
    const currentSelected = selection.selected;
    const stillSelected = items.filter((s) => currentSelected.has(agentSelectionKey(s)));
    const foldedDomKeys = findFoldedSelectionDomKeys(containerRef?.current);
    const hiddenKeys: string[] = [];
    const kept: Session[] = [];
    for (const s of stillSelected) {
      const logicallyHidden = selection.isVisible ? !selection.isVisible(s) : false;
      const foldedHidden = foldedDomKeys.has(agentSelectionDomKey(s));
      if (logicallyHidden || foldedHidden) {
        hiddenKeys.push(agentSelectionKey(s));
      } else {
        kept.push(s);
      }
    }
    if (hiddenKeys.length > 0) {
      selection.removeKeys(hiddenKeys);
      toast(t("agentmenus.batch_pruned_hidden", { count: hiddenKeys.length }), "info");
    }
    return kept;
  }, [containerRef, selection]);

  const applySummary = useCallback((summary: BatchExecutionSummary, isRetry: boolean) => {
    const doneKeys = [...summary.succeeded, ...summary.partial].map((item) => item.key);
    if (doneKeys.length > 0) selection.removeKeys(doneKeys);

    const merged = isRetry && result ? mergeBatchRetrySummary(result, summary) : summary;
    const hasIssues = merged.partial.length > 0 || merged.skipped.length > 0 || merged.failed.length > 0;

    if (!hasIssues && merged.succeeded.length > 0) {
      setResult(null);
      selection.exit();
      toast(
        t(
          merged.action === "archive"
            ? "agentmenus.batch_result_succeeded_toast_archive"
            : "agentmenus.batch_result_succeeded_toast_close",
          { count: merged.succeeded.length },
        ),
        "ok",
      );
      return;
    }

    setResult(merged);
  }, [result, selection]);

  const runBatchArchive = useCallback(async (targets: readonly Session[], isRetry = false) => {
    if (submittingRef.current) return;
    const visibleTargets = filterActiveVisibleTargets(targets);
    if (visibleTargets.length === 0) return;

    submittingRef.current = true;
    setRunningKind("archive");
    selection.setBusy(true);
    let summary: BatchExecutionSummary | null = null;
    try {
      summary = await executeBatchArchive(visibleTargets, deps);
    } finally {
      submittingRef.current = false;
      setRunningKind(null);
      selection.setBusy(false);
    }
    if (summary) applySummary(summary, isRetry);
  }, [filterActiveVisibleTargets, selection, deps, applySummary]);

  const openCloseConfirm = useCallback(() => {
    if (submittingRef.current || selection.count === 0) return;
    const visibleTargets = filterActiveVisibleTargets([...selection.selected.values()]);
    if (visibleTargets.length === 0) return;
    const plan = planBatchClose(visibleTargets, deps);
    setClosePlan(plan);
  }, [selection.count, selection.selected, filterActiveVisibleTargets, deps]);

  const confirmBatchClose = useCallback(async (plan: BatchClosePlan, isRetry = false) => {
    if (submittingRef.current) return;
    const visibleRunnableSessions = filterActiveVisibleTargets(plan.runnable.map((r) => r.session));
    const allowedKeys = new Set(visibleRunnableSessions.map(agentSelectionKey));
    const filteredPlan: BatchClosePlan = {
      ...plan,
      runnable: plan.runnable.filter((r) => allowedKeys.has(r.key)),
    };
    if (filteredPlan.runnable.length === 0 && filteredPlan.skipped.length === 0) {
      setClosePlan(null);
      return;
    }

    submittingRef.current = true;
    setRunningKind("close");
    selection.setBusy(true);
    let summary: BatchExecutionSummary | null = null;
    try {
      summary = await executeBatchClose(filteredPlan, deps);
    } finally {
      submittingRef.current = false;
      setRunningKind(null);
      selection.setBusy(false);
    }
    setClosePlan(null);
    if (summary) applySummary(summary, isRetry);
  }, [filterActiveVisibleTargets, selection, deps, applySummary]);

  const retryFailed = useCallback(async () => {
    if (!result || submittingRef.current) return;
    const retryable = result.failed.filter((item) => item.retryable);
    if (retryable.length === 0) return;
    const visibleRetrySessions = filterActiveVisibleTargets(retryable.map((item) => item.session));
    const allowedKeys = new Set(visibleRetrySessions.map(agentSelectionKey));
    const allowedRetryable = retryable.filter((item) => allowedKeys.has(item.key));
    if (allowedRetryable.length === 0) {
      setResult(null);
      return;
    }

    if (result.action === "archive") {
      await runBatchArchive(allowedRetryable.map((item) => item.session), true);
      return;
    }

    // Preserve each item's originally confirmed close mode so retry never broadens plain close into
    // archive+close (or vice versa); executeBatchClose re-checks latest state and skips mode changes.
    const retryPlan: BatchClosePlan = {
      total: allowedRetryable.length,
      runnable: allowedRetryable
        .filter((item): item is BatchItemOutcome & { mode: "archive" | "close" } => item.mode === "archive" || item.mode === "close")
        .map((item) => ({ key: item.key, session: item.session, mode: item.mode })),
      skipped: [],
    };
    await confirmBatchClose(retryPlan, true);
  }, [result, filterActiveVisibleTargets, runBatchArchive, confirmBatchClose]);

  const handleCancel = useCallback(() => {
    selection.exit();
  }, [selection]);

  const executeKind = useCallback((kind: BatchActionKind) => {
    if (kind === "archive") void runBatchArchive([...selection.selected.values()]);
    else openCloseConfirm();
  }, [runBatchArchive, selection.selected, openCloseConfirm]);

  const showSelect = rowMenuPlacements.showSelect;
  const showArchive = rowMenuPlacements.showArchive;
  const showClose = rowMenuPlacements.showClose;
  const archiveSupported = features.includes(AGENT_ARCHIVES_FEATURE);
  const busy = runningKind !== null || selection.busy;
  const noCount = selection.count === 0;
  const bothHidden = !showArchive && !showClose;

  // Exit selection mode if the active viewport/form-factor hides core/agents.row-select
  // (e.g. enabled for web:regular, hidden for web:compact when resizing below PHONE),
  // so rows never remain stuck intercepting clicks without a visible toolbar or Cancel button.
  useEffect(() => {
    if (!showSelect && selection.active && !busy) {
      setClosePlan(null);
      selection.exit();
    }
  }, [showSelect, selection, busy]);

  const visibleRetryableCount = useMemo(() => {
    if (!result) return 0;
    return result.failed.filter(
      (item) =>
        item.retryable
        && selection.selected.has(item.key)
        && (!selection.isVisible || selection.isVisible(item.session)),
    ).length;
  }, [result, selection]);

  const visibleKinds: readonly { kind: BatchActionKind }[] = [
    ...(showArchive ? [{ kind: "archive" as const }] : []),
    ...(showClose ? [{ kind: "close" as const }] : []),
  ];

  if (!selection.active && !result && !closePlan) return null;

  return (
    <>
      {selection.active && showSelect && (
        <div
          role="region"
          aria-label={t("agentmenus.batch_selection_toolbar")}
          data-testid="agent-selection-bar"
          className={cx(
            "sticky top-0 z-30 rounded-card border border-line bg-surface shadow-hairline",
            compact ? "mx-1 mb-1.5 flex flex-col gap-1.5 px-2 py-1.5" : "mb-3 flex flex-wrap items-center justify-between gap-2 px-3 py-2",
          )}
        >
          <div className={cx("flex min-w-0 items-center justify-between gap-2", !compact && "flex-1")}>
            <span
              role="status"
              aria-live="polite"
              data-testid="agent-selection-count"
              className="shrink-0 whitespace-nowrap text-label font-medium text-ink tabular-nums"
            >
              {runningKind === "archive"
                ? t("agentmenus.batch_running_archive")
                : runningKind === "close"
                  ? t("agentmenus.batch_running_close")
                  : t("agentmenus.batch_selected_count", { count: selection.count })}
            </span>
            {compact && (
              <Button
                tone="quiet"
                size="sm"
                testId="agent-batch-cancel"
                disabled={busy}
                onClick={handleCancel}
                className="shrink-0 whitespace-nowrap"
              >
                {t("agentmenus.batch_cancel")}
              </Button>
            )}
          </div>

          <div className={cx("flex items-center gap-1.5", compact ? "w-full" : "shrink-0 flex-wrap")}>
            {visibleKinds.map((entry) => (
              <BatchActionSlot
                key={entry.kind}
                kind={entry.kind}
                compact={compact}
                runningKind={runningKind}
                disabled={entry.kind === "archive" ? (busy || noCount || readOnly || !archiveSupported) : (busy || noCount || readOnly)}
                title={readOnly ? t("agentmenus.batch_skip_readonly") : entry.kind === "archive" && !archiveSupported ? t("agentmenus.batch_skip_archive_unsupported") : undefined}
                trigger={executeKind}
              />
            ))}
            {!compact && (
              <Button
                tone="quiet"
                size="sm"
                testId="agent-batch-cancel"
                disabled={busy}
                onClick={handleCancel}
                className="shrink-0 whitespace-nowrap"
              >
                {t("agentmenus.batch_cancel")}
              </Button>
            )}
          </div>

          {bothHidden && (
            <p className="w-full text-submeta text-ink-3" data-testid="agent-selection-no-actions">
              {t("agentmenus.batch_no_actions_available")}
            </p>
          )}
          {prunedNotice && (
            <p className="w-full text-submeta text-ink-3" data-testid="agent-selection-pruned-note">
              {prunedNotice}
            </p>
          )}
        </div>
      )}

      {closePlan && (
        <BatchCloseConfirmDialog
          plan={closePlan}
          busy={busy}
          machines={machines}
          onCancel={() => { if (!busy) setClosePlan(null); }}
          onConfirm={() => void confirmBatchClose(closePlan)}
        />
      )}

      {result && (
        <BatchResultDialog
          summary={result}
          retryableCount={visibleRetryableCount}
          busy={busy}
          machines={machines}
          onRetry={() => void retryFailed()}
          onClose={() => {
            if (busy) return;
            setResult(null);
            if (selection.count === 0) selection.exit();
          }}
        />
      )}
    </>
  );
}

function BatchCloseConfirmDialog({
  plan,
  busy,
  machines,
  onCancel,
  onConfirm,
}: {
  plan: BatchClosePlan;
  busy: boolean;
  machines: Machine[];
  onCancel: () => void;
  onConfirm: () => void;
}) {
  const hasArchiveMode = plan.runnable.some((item) => item.mode === "archive");
  const hasPlainMode = plan.runnable.some((item) => item.mode === "close");
  const title = plan.runnable.length === 0
    ? t("agentmenus.batch_close_none_title")
    : plan.runnable.length === 1
      ? t("agentmenus.batch_close_confirm_title_single")
      : t("agentmenus.batch_close_confirm_title", { count: plan.runnable.length });

  return (
    <Dialog
      open
      onClose={onCancel}
      title={title}
      footer={
        <>
          <Button tone="quiet" testId="batch-close-cancel" disabled={busy} onClick={onCancel}>
            {t("common.cancel")}
          </Button>
          {plan.runnable.length > 0 && (
            <Button tone="danger" testId="batch-close-confirm" busy={busy} disabled={busy} onClick={onConfirm}>
              {t("agentmenus.batch_close_confirm_button", { count: plan.runnable.length })}
            </Button>
          )}
        </>
      }
    >
      <div className="space-y-3" data-testid="batch-close-dialog-body">
        <p className="text-meta leading-relaxed text-ink">
          {plan.skipped.length > 0
            ? t("agentmenus.batch_close_summary_with_skipped", {
                total: plan.total,
                runnable: plan.runnable.length,
                skipped: plan.skipped.length,
              })
            : t("agentmenus.batch_close_summary", {
                total: plan.total,
                runnable: plan.runnable.length,
              })}
        </p>

        <div className="space-y-1 text-submeta leading-relaxed text-ink-2">
          {hasArchiveMode && <p>{t("agentmenus.batch_close_impact_archive")}</p>}
          {hasPlainMode && <p>{t("agentmenus.batch_close_impact_plain")}</p>}
          {plan.skipped.length > 0 && <p>{t("agentmenus.batch_close_impact_protected")}</p>}
        </div>

        {plan.runnable.length > 0 && (
          <div className="space-y-1.5">
            <div className="text-label font-medium text-ink-2">
              {t("agentmenus.batch_close_list_runnable", { count: plan.runnable.length })}
            </div>
            <ul className="max-h-48 space-y-1 overflow-y-auto rounded-control border border-line bg-inset p-2">
              {plan.runnable.map((item) => (
                <li key={item.key} className="flex items-center justify-between gap-2 text-label">
                  <span className="min-w-0 flex-1 truncate text-ink">
                    {sessionTitle(item.session)}
                    <span className="ml-1.5 text-submeta text-ink-3">
                      {machineWithHub(item.session.machine_id, machines)}
                    </span>
                  </span>
                  <span className="shrink-0 whitespace-nowrap rounded-full bg-field px-1.5 py-0.5 text-submeta text-ink-2">
                    {item.mode === "archive"
                      ? t("agentmenus.batch_close_mode_archive")
                      : t("agentmenus.batch_close_mode_plain")}
                  </span>
                </li>
              ))}
            </ul>
          </div>
        )}

        {plan.skipped.length > 0 && (
          <div className="space-y-1.5">
            <div className="text-label font-medium text-ink-2">
              {t("agentmenus.batch_close_list_skipped", { count: plan.skipped.length })}
            </div>
            <ul className="max-h-48 space-y-1.5 overflow-y-auto rounded-control border border-line bg-inset p-2">
              {plan.skipped.map((item) => (
                <li key={item.key} className="text-label">
                  <div className="flex items-center gap-1.5 text-ink-2">
                    <Icon name="warning" size={12} stroke={2} className="shrink-0 text-orange" />
                    <span className="min-w-0 flex-1 truncate font-medium">{sessionTitle(item.session)}</span>
                  </div>
                  <p className="mt-0.5 pl-4 text-submeta text-ink-3">{item.reason}</p>
                </li>
              ))}
            </ul>
          </div>
        )}
      </div>
    </Dialog>
  );
}

function BatchResultDialog({
  summary,
  retryableCount,
  busy,
  machines,
  onRetry,
  onClose,
}: {
  summary: BatchExecutionSummary;
  retryableCount: number;
  busy: boolean;
  machines: Machine[];
  onRetry: () => void;
  onClose: () => void;
}) {
  const title = summary.action === "archive"
    ? t("agentmenus.batch_result_title_archive")
    : t("agentmenus.batch_result_title_close");

  const renderGroup = (heading: string, items: readonly BatchItemOutcome[], tone: "ok" | "warn" | "muted" | "error") => {
    if (items.length === 0) return null;
    const toneClass = tone === "ok"
      ? "text-green"
      : tone === "error"
        ? "text-red"
        : tone === "warn"
          ? "text-orange"
          : "text-ink-3";
    return (
      <div className="space-y-1">
        <div className={cx("text-label font-medium", toneClass)}>{heading}</div>
        <ul className="max-h-48 space-y-1 overflow-y-auto rounded-control border border-line bg-inset p-2">
          {items.map((item) => (
            <li key={item.key} className="text-label">
              <div className="flex items-center justify-between gap-2">
                <span className="min-w-0 flex-1 truncate text-ink">{item.title}</span>
                <span className="shrink-0 text-submeta text-ink-3">
                  {machineWithHub(item.session.machine_id, machines)}
                </span>
              </div>
              {item.reason && <p className="mt-0.5 text-submeta text-ink-3">{item.reason}</p>}
            </li>
          ))}
        </ul>
      </div>
    );
  };

  return (
    <Dialog
      open
      onClose={onClose}
      title={title}
      footer={
        <>
          {retryableCount > 0 && (
            <Button tone="secondary" icon="retry" testId="batch-result-retry" busy={busy} disabled={busy} onClick={onRetry}>
              {t("agentmenus.batch_retry_failed", { count: retryableCount })}
            </Button>
          )}
          <Button tone="primary" testId="batch-result-done" disabled={busy} onClick={onClose}>
            {t("agentmenus.batch_done")}
          </Button>
        </>
      }
    >
      <div className="space-y-3" data-testid="batch-result-dialog-body">
        <p className="text-meta text-ink-2 tabular-nums">
          {t("agentmenus.batch_result_counts", {
            succeeded: summary.succeeded.length,
            partial: summary.partial.length,
            skipped: summary.skipped.length,
            failed: summary.failed.length,
          })}
        </p>
        {renderGroup(t("agentmenus.batch_result_section_failed", { count: summary.failed.length }), summary.failed, "error")}
        {renderGroup(t("agentmenus.batch_result_section_partial", { count: summary.partial.length }), summary.partial, "warn")}
        {renderGroup(t("agentmenus.batch_result_section_skipped", { count: summary.skipped.length }), summary.skipped, "muted")}
        {renderGroup(t("agentmenus.batch_result_section_succeeded", { count: summary.succeeded.length }), summary.succeeded, "ok")}
      </div>
    </Dialog>
  );
}
