// Batch archive and close logic for multi-selected Agent rows in Web Agents lists.
// Reuses the single-item archive and close rules (lib/agent-archives.ts, lib/format.ts) without
// bypassing safety protections: busy agents are skipped (checking closeBusy explicitly in addition
// to closeOffer), force=1 / terminal_token / worktree cleanup are never invoked in batch mode,
// and every item is re-validated against the latest session state right before execution.
import { t } from "../i18n";
import {
  AGENT_ARCHIVES_FEATURE,
  archiveBusy,
  archiveErrorText,
  archiveOffers,
  archiveSession,
  archivedNow,
  closeBusy,
  closeBusyReason,
  closeOffer,
  isUntouchedStart,
  noteArchived,
  type CloseBusyReason,
  type CloseResult,
} from "./agent-archives";
import { api, ApiError, errorText, sessionPath } from "./api";
import { stripBase } from "./base";
import { activityOf, sessionTitle } from "./format";
import { navigate, parse, showsSession } from "./router";
import { runtimeAgents } from "./runtime-list";
import { dropSession, getSession, getState, refresh } from "./store";
import type { Session } from "./types";
import { agentSelectionDomKey, agentSelectionKey, isSelectableAgentSession } from "./agent-selection-key";

export { agentSelectionDomKey, agentSelectionKey, isSelectableAgentSession };

export type BatchActionKind = "archive" | "close";
export type BatchCloseMode = "archive" | "close";

export type BatchSkipReasonCode =
  | "readonly"
  | "unsupported"
  | "missing"
  | "protected"
  | "already_archived"
  | "busy_waiting"
  | "busy_working"
  | "busy_loop"
  | "busy_server"
  | "busy"
  | "offline"
  | "unavailable"
  | "terminal_occupied"
  | "state_changed";

export interface BatchTargetAssessment {
  key: string;
  session: Session;
  eligible: boolean;
  /** For close actions, freezes the planned close mode ("archive" = archive?close=1, "close" = POST .../close). */
  mode?: BatchCloseMode;
  reasonCode?: BatchSkipReasonCode;
  reason?: string;
}

export interface BatchClosePlanItem {
  key: string;
  session: Session;
  mode: BatchCloseMode;
}

export interface BatchSkippedItem {
  key: string;
  session: Session;
  reasonCode: BatchSkipReasonCode;
  reason: string;
}

export interface BatchClosePlan {
  total: number;
  runnable: BatchClosePlanItem[];
  skipped: BatchSkippedItem[];
}

export interface BatchArchivePlan {
  total: number;
  runnable: Session[];
  skipped: BatchSkippedItem[];
}

export type BatchOutcomeStatus = "succeeded" | "partial" | "skipped" | "failed";

export interface BatchItemOutcome {
  key: string;
  session: Session;
  title: string;
  status: BatchOutcomeStatus;
  mode?: BatchCloseMode;
  reasonCode?: BatchSkipReasonCode;
  reason?: string;
  /** Retryable items are strictly failed items that did not complete archive/close. */
  retryable: boolean;
}

export interface BatchExecutionSummary {
  action: BatchActionKind;
  outcomes: BatchItemOutcome[];
  succeeded: BatchItemOutcome[];
  partial: BatchItemOutcome[];
  skipped: BatchItemOutcome[];
  failed: BatchItemOutcome[];
}

export interface BatchActionDeps {
  getLatestSession: (mid: string, sid: string) => Session | undefined;
  getFeatures: () => readonly string[];
  isReadOnly: () => boolean;
  isArchivedNow: (mid: string, sid: string) => boolean;
  isMachineOnline?: (mid: string) => boolean | undefined;
  /** Calls POST .../archive (or archive?close=1). Never passes force=1. */
  archiveSession: (s: Session, close: boolean) => Promise<{ ok?: boolean; close?: CloseResult }>;
  /** Calls POST .../close without terminal_token. */
  closeSession: (s: Session) => Promise<unknown>;
  dropSession: (s: Session) => void;
  noteArchived: (s: Session, archived: boolean) => void;
  refresh: () => Promise<unknown>;
  onPlainClosed?: (s: Session) => void;
  concurrency?: number;
}

const DEFAULT_CONCURRENCY = 3;

function closeBusySkip(reason: CloseBusyReason | undefined): { code: BatchSkipReasonCode; text: string } {
  switch (reason) {
    case "waiting":
      return { code: "busy_waiting", text: t("agentmenus.batch_skip_busy_waiting") };
    case "loop":
      return { code: "busy_loop", text: t("agentmenus.batch_skip_busy_loop") };
    case "server":
      return { code: "busy_server", text: t("agentmenus.batch_skip_busy_server") };
    case "working":
    default:
      return { code: "busy_working", text: t("agentmenus.batch_skip_busy_working") };
  }
}

function skipAssessment(session: Session, reasonCode: BatchSkipReasonCode, reason: string): BatchTargetAssessment {
  return {
    key: agentSelectionKey(session),
    session,
    eligible: false,
    reasonCode,
    reason,
  };
}

/** Deduplicate sessions by (machine_id, session_id), preserving first-seen order. */
export function dedupeAgentSessions(sessions: readonly Session[]): Session[] {
  const seen = new Set<string>();
  return sessions.filter((s) => {
    if (!s?.machine_id || !s?.session_id) return false;
    const key = agentSelectionKey(s);
    if (seen.has(key)) return false;
    seen.add(key);
    return true;
  });
}

/** Validate a single selected row for batch archive against the latest known state. */
export function assessBatchArchiveTarget(snapshot: Session, deps: Pick<BatchActionDeps, "getLatestSession" | "getFeatures" | "isReadOnly" | "isArchivedNow">): BatchTargetAssessment {
  if (deps.isReadOnly()) {
    return skipAssessment(snapshot, "readonly", t("agentmenus.batch_skip_readonly"));
  }
  const features = deps.getFeatures();
  if (!features.includes(AGENT_ARCHIVES_FEATURE)) {
    return skipAssessment(snapshot, "unsupported", t("agentmenus.batch_skip_archive_unsupported"));
  }
  const latest = deps.getLatestSession(snapshot.machine_id, snapshot.session_id);
  if (!latest || latest.deleted) {
    if (!latest?.deleted && deps.isArchivedNow(snapshot.machine_id, snapshot.session_id)) {
      return skipAssessment(snapshot, "already_archived", t("agentmenus.batch_skip_already_archived"));
    }
    return skipAssessment(latest ?? snapshot, "missing", t("agentmenus.batch_skip_missing"));
  }
  if (latest.assistant) {
    return skipAssessment(latest, "protected", t("agentmenus.batch_skip_protected"));
  }
  if (latest.archived || deps.isArchivedNow(latest.machine_id, latest.session_id)) {
    return skipAssessment(latest, "already_archived", t("agentmenus.batch_skip_already_archived"));
  }
  const offer = archiveOffers(latest, features).archive;
  if (archiveBusy(latest) || offer === "busy") {
    return skipAssessment(latest, "busy", t("agentmenus.batch_skip_archive_busy"));
  }
  if (offer !== "ok") {
    return skipAssessment(latest, "unavailable", t("agentmenus.batch_skip_archive_unavailable"));
  }
  return {
    key: agentSelectionKey(latest),
    session: latest,
    eligible: true,
    mode: "archive",
  };
}

/** Validate a single selected row for batch close against the latest known state.
 *  Explicitly checks closeBusy(latest) in addition to closeOffer(latest, features) because
 *  closeOffer falls back to plain "close" for busy agents that offer a single-item close anyway. */
export function assessBatchCloseTarget(
  snapshot: Session,
  deps: Pick<BatchActionDeps, "getLatestSession" | "getFeatures" | "isReadOnly" | "isArchivedNow" | "isMachineOnline">,
): BatchTargetAssessment {
  if (deps.isReadOnly()) {
    return skipAssessment(snapshot, "readonly", t("agentmenus.batch_skip_readonly"));
  }
  const latest = deps.getLatestSession(snapshot.machine_id, snapshot.session_id);
  if (!latest || latest.deleted) {
    if (!latest?.deleted && deps.isArchivedNow(snapshot.machine_id, snapshot.session_id)) {
      return skipAssessment(snapshot, "already_archived", t("agentmenus.batch_skip_already_archived"));
    }
    return skipAssessment(latest ?? snapshot, "missing", t("agentmenus.batch_skip_missing"));
  }
  if (latest.assistant) {
    return skipAssessment(latest, "protected", t("agentmenus.batch_skip_protected"));
  }
  if (latest.archived || deps.isArchivedNow(latest.machine_id, latest.session_id)) {
    return skipAssessment(latest, "already_archived", t("agentmenus.batch_skip_already_archived"));
  }
  if (isUntouchedStart(latest)) {
    return skipAssessment(latest, "unavailable", t("agentmenus.batch_skip_close_unavailable"));
  }
  if (activityOf(latest) === "offline" || latest.status === "offline" || deps.isMachineOnline?.(latest.machine_id) === false) {
    return skipAssessment(latest, "offline", t("agentmenus.batch_skip_offline"));
  }
  // Batch mode must never force-close busy agents even if closeOffer returns plain "close".
  if (closeBusy(latest)) {
    const busy = closeBusySkip(closeBusyReason(latest));
    return skipAssessment(latest, busy.code, busy.text);
  }
  const features = deps.getFeatures();
  const offer = closeOffer(latest, features);
  if (offer === "busy") {
    const busy = closeBusySkip(closeBusyReason(latest));
    return skipAssessment(latest, busy.code, busy.text);
  }
  if (offer === "no") {
    return skipAssessment(latest, "unavailable", t("agentmenus.batch_skip_close_unavailable"));
  }
  return {
    key: agentSelectionKey(latest),
    session: latest,
    eligible: true,
    mode: offer,
  };
}

/** Build a batch archive pre-check plan for the selected sessions. */
export function planBatchArchive(
  sessions: readonly Session[],
  deps: Pick<BatchActionDeps, "getLatestSession" | "getFeatures" | "isReadOnly" | "isArchivedNow">,
): BatchArchivePlan {
  const unique = dedupeAgentSessions(sessions);
  const runnable: Session[] = [];
  const skipped: BatchSkippedItem[] = [];
  for (const s of unique) {
    const check = assessBatchArchiveTarget(s, deps);
    if (check.eligible) {
      runnable.push(check.session);
    } else {
      skipped.push({
        key: check.key,
        session: check.session,
        reasonCode: check.reasonCode ?? "unavailable",
        reason: check.reason ?? t("agentmenus.batch_skip_archive_unavailable"),
      });
    }
  }
  return { total: unique.length, runnable, skipped };
}

/** Build a batch close pre-check plan for the confirmation dialog, freezing each runnable item's mode. */
export function planBatchClose(
  sessions: readonly Session[],
  deps: Pick<BatchActionDeps, "getLatestSession" | "getFeatures" | "isReadOnly" | "isArchivedNow" | "isMachineOnline">,
): BatchClosePlan {
  const unique = dedupeAgentSessions(sessions);
  const runnable: BatchClosePlanItem[] = [];
  const skipped: BatchSkippedItem[] = [];
  for (const s of unique) {
    const check = assessBatchCloseTarget(s, deps);
    if (check.eligible && check.mode) {
      runnable.push({ key: check.key, session: check.session, mode: check.mode });
    } else {
      skipped.push({
        key: check.key,
        session: check.session,
        reasonCode: check.reasonCode ?? "unavailable",
        reason: check.reason ?? t("agentmenus.batch_skip_close_unavailable"),
      });
    }
  }
  return { total: unique.length, runnable, skipped };
}

async function runLimited<T, R>(items: readonly T[], concurrency: number, worker: (item: T) => Promise<R>): Promise<R[]> {
  if (items.length === 0) return [];
  const limit = Math.max(1, Math.min(concurrency, items.length));
  const results = new Array<R>(items.length);
  let cursor = 0;
  const runWorker = async () => {
    while (true) {
      const idx = cursor++;
      if (idx >= items.length) return;
      results[idx] = await worker(items[idx]!);
    }
  };
  await Promise.all(Array.from({ length: limit }, runWorker));
  return results;
}

function summarize(action: BatchActionKind, outcomes: BatchItemOutcome[]): BatchExecutionSummary {
  return {
    action,
    outcomes,
    succeeded: outcomes.filter((o) => o.status === "succeeded"),
    partial: outcomes.filter((o) => o.status === "partial"),
    skipped: outcomes.filter((o) => o.status === "skipped"),
    failed: outcomes.filter((o) => o.status === "failed"),
  };
}

function outcomeOf(
  session: Session,
  status: BatchOutcomeStatus,
  extra: Partial<Pick<BatchItemOutcome, "mode" | "reasonCode" | "reason" | "retryable">> = {},
): BatchItemOutcome {
  return {
    key: agentSelectionKey(session),
    session,
    title: sessionTitle(session),
    status,
    retryable: status === "failed",
    ...extra,
  };
}

function isTerminalOccupiedError(e: unknown): boolean {
  return e instanceof ApiError && e.code === "agent_busy" && typeof e.body.close_token === "string" && e.body.close_token.length > 0;
}

/** Execute batch archive with bounded concurrency and per-item latest-state re-validation. */
export async function executeBatchArchive(
  sessions: readonly Session[],
  deps: BatchActionDeps,
): Promise<BatchExecutionSummary> {
  const unique = dedupeAgentSessions(sessions);
  const concurrency = deps.concurrency ?? DEFAULT_CONCURRENCY;
  let mutated = false;

  const outcomes = await runLimited(unique, concurrency, async (snapshot): Promise<BatchItemOutcome> => {
    const check = assessBatchArchiveTarget(snapshot, deps);
    if (!check.eligible) {
      return outcomeOf(check.session, "skipped", {
        reasonCode: check.reasonCode,
        reason: check.reason,
        retryable: false,
      });
    }
    const target = check.session;
    try {
      await deps.archiveSession(target, false);
      mutated = true;
      deps.dropSession(target);
      deps.noteArchived(target, true);
      return outcomeOf(target, "succeeded", { mode: "archive", retryable: false });
    } catch (e) {
      if (e instanceof ApiError && e.status === 409) {
        return outcomeOf(target, "skipped", {
          reasonCode: "busy",
          reason: t("agentmenus.batch_skip_archive_busy"),
          retryable: false,
        });
      }
      return outcomeOf(target, "failed", {
        mode: "archive",
        reason: archiveErrorText(e, false),
        retryable: true,
      });
    }
  });

  if (mutated) {
    await deps.refresh().catch(() => {});
  }
  return summarize("archive", outcomes);
}

/** Execute a confirmed batch close plan.
 *  Re-validates every item against the latest state before sending a request; skips any item whose
 *  eligibility or close mode changed after confirmation, never sends force=1 or terminal_token,
 *  and reports partial outcomes (archived but close unconfirmed or failed) honestly. */
export async function executeBatchClose(
  plan: BatchClosePlan,
  deps: BatchActionDeps,
): Promise<BatchExecutionSummary> {
  const concurrency = deps.concurrency ?? DEFAULT_CONCURRENCY;
  let mutated = false;

  const preSkipped: BatchItemOutcome[] = plan.skipped.map((item) =>
    outcomeOf(item.session, "skipped", {
      reasonCode: item.reasonCode,
      reason: item.reason,
      retryable: false,
    }),
  );

  const executed = await runLimited(plan.runnable, concurrency, async (planned): Promise<BatchItemOutcome> => {
    const check = assessBatchCloseTarget(planned.session, deps);
    if (!check.eligible || !check.mode) {
      return outcomeOf(check.session, "skipped", {
        reasonCode: check.reasonCode,
        reason: check.reason,
        retryable: false,
      });
    }
    if (check.mode !== planned.mode) {
      return outcomeOf(check.session, "skipped", {
        reasonCode: "state_changed",
        reason: t("agentmenus.batch_skip_mode_changed"),
        retryable: false,
      });
    }

    const target = check.session;
    if (planned.mode === "archive") {
      try {
        const res = await deps.archiveSession(target, true);
        mutated = true;
        deps.dropSession(target);
        deps.noteArchived(target, true);
        const close = res?.close;
        if (!close) {
          return outcomeOf(target, "partial", {
            mode: "archive",
            reason: t("agentmenus.batch_partial_close_unknown"),
            retryable: false,
          });
        }
        if (close.closed || close.outcome === "not_running") {
          return outcomeOf(target, "succeeded", { mode: "archive", retryable: false });
        }
        return outcomeOf(target, "partial", {
          mode: "archive",
          reason: t("agentmenus.batch_partial_still_open", {
            reason: close.reason || close.detail || close.outcome,
          }),
          retryable: false,
        });
      } catch (e) {
        if (e instanceof ApiError && e.status === 409) {
          return outcomeOf(target, "skipped", {
            reasonCode: "busy",
            reason: t("agentmenus.batch_skip_busy_working"),
            retryable: false,
          });
        }
        return outcomeOf(target, "failed", {
          mode: "archive",
          reason: archiveErrorText(e, true),
          retryable: true,
        });
      }
    }

    // Plain close (`POST .../close`), never passing terminal_token and never cleaning worktrees.
    try {
      await deps.closeSession(target);
      mutated = true;
      deps.onPlainClosed?.(target);
      return outcomeOf(target, "succeeded", { mode: "close", retryable: false });
    } catch (e) {
      if (isTerminalOccupiedError(e)) {
        return outcomeOf(target, "skipped", {
          reasonCode: "terminal_occupied",
          reason: t("agentmenus.batch_skip_terminal_occupied"),
          retryable: false,
        });
      }
      if (e instanceof ApiError && (e.status === 409 || e.code === "agent_busy")) {
        return outcomeOf(target, "skipped", {
          reasonCode: "busy",
          reason: t("agentmenus.batch_skip_busy_working"),
          retryable: false,
        });
      }
      return outcomeOf(target, "failed", {
        mode: "close",
        reason: t("close-agent.close_failed", { error: errorText(e) }),
        retryable: true,
      });
    }
  });

  if (mutated) {
    await deps.refresh().catch(() => {});
  }
  return summarize("close", [...executed, ...preSkipped]);
}

/** Merge a retry run's summary into the prior batch summary, keeping already-succeeded/partial items intact. */
export function mergeBatchRetrySummary(
  previous: BatchExecutionSummary,
  retrySummary: BatchExecutionSummary,
): BatchExecutionSummary {
  const retryByKey = new Map(retrySummary.outcomes.map((o) => [o.key, o]));
  const merged = previous.outcomes.map((item) => retryByKey.get(item.key) ?? item);
  return summarize(previous.action, merged);
}

function pickFresherSession(a: Session | undefined, b: Session | undefined): Session | undefined {
  if (a?.deleted) return a;
  if (b?.deleted) return b;
  if (!a) return b;
  if (!b) return a;
  if ((b.rev ?? 0) !== (a.rev ?? 0)) return (b.rev ?? 0) > (a.rev ?? 0) ? b : a;
  const at = a.updated_at ?? "";
  const bt = b.updated_at ?? "";
  if (bt && at && bt !== at) return bt > at ? b : a;
  return a;
}

/** Production batch dependencies bound to the app store and paged runtime list. */
export function createAppBatchDeps(extraLookup?: (mid: string, sid: string) => Session | undefined): BatchActionDeps {
  return {
    getLatestSession: (mid, sid) => {
      const fromStore = getSession(mid, sid);
      // getSession returns a deleted tombstone first when a session was removed locally; preserve it.
      if (fromStore?.deleted) return fromStore;
      const fromPaged = runtimeAgents.getSnapshot().rows.find((row) => row.machine_id === mid && row.session_id === sid);
      const fromExtra = extraLookup?.(mid, sid);
      return pickFresherSession(pickFresherSession(fromStore, fromPaged), fromExtra);
    },
    getFeatures: () => getState().features,
    isReadOnly: () => getState().readOnlySession,
    isArchivedNow: archivedNow,
    isMachineOnline: (mid) => {
      const machine = getState().machines.find((m) => m.id === mid);
      return machine ? machine.online !== false : undefined;
    },
    archiveSession: (s, close) => archiveSession(s, close, false),
    closeSession: (s) => api(`${sessionPath(s.machine_id, s.session_id)}/close`, { method: "POST" }),
    dropSession: (s) => dropSession(s.machine_id, s.session_id),
    noteArchived,
    refresh: () => refresh(),
    onPlainClosed: (s) => {
      if (typeof location !== "undefined" && showsSession(parse(stripBase(location.pathname), location.search), s.machine_id, s.session_id)) {
        navigate({ name: "home" });
      }
    },
    concurrency: DEFAULT_CONCURRENCY,
  };
}
