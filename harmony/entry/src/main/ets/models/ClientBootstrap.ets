/**
 * Staged parallel cold-start bootstrap coordinator and timing telemetry (#23046).
 *
 * Phase 1 opens the RDB store once sequentially; Phase 2 fans out all independent
 * local reads and native plugin initialization in a single `Promise.allSettled` batch
 * with exact fallback defaults if any individual task rejects.
 */

export interface ColdStartMetrics {
  readonly openMs: number;
  readonly parallelStageMs: number;
  readonly profileSelectMs: number;
  readonly totalMs: number;
  readonly failedTasks: string[];
}

export interface ColdStartDependencies {
  openStore: () => Promise<void>;
  readQuestionCardHeight: () => Promise<string>;
  readPreferences: () => Promise<string>;
  initializeNotifications: () => Promise<void>;
  readProfiles: () => Promise<string>;
  restoreCleanup: () => Promise<void>;
  openArchiveStore?: () => Promise<void>;
  warmBackgroundCaches?: () => void;
  nowMs?: () => number;
}

export interface ColdStartPhaseResult {
  readonly questionCardHeight: string;
  readonly preferencesRaw: string;
  readonly profilesRaw: string;
  readonly openMs: number;
  readonly parallelStageMs: number;
  readonly failedTasks: string[];
}

export function emptyColdStartMetrics(): ColdStartMetrics {
  return {
    openMs: 0,
    parallelStageMs: 0,
    profileSelectMs: 0,
    totalMs: 0,
    failedTasks: []
  };
}

export function finalizeColdStartMetrics(
  openMs: number,
  parallelStageMs: number,
  profileSelectMs: number,
  totalMs: number,
  failedTasks: string[]
): ColdStartMetrics {
  return {
    openMs: Math.max(0, Math.round(openMs)),
    parallelStageMs: Math.max(0, Math.round(parallelStageMs)),
    profileSelectMs: Math.max(0, Math.round(profileSelectMs)),
    totalMs: Math.max(0, Math.round(totalMs)),
    failedTasks: failedTasks.slice()
  };
}

export function formatColdStartMetricsSummary(metrics: ColdStartMetrics): string {
  const base = `${metrics.openMs}ms + ${metrics.parallelStageMs}ms + ${metrics.profileSelectMs}ms = ${metrics.totalMs}ms`;
  return metrics.failedTasks.length > 0 ? `${base} (${metrics.failedTasks.join(',')})` : base;
}

function settledString(result: PromiseSettledResult<string>, taskName: string, failedTasks: string[]): string {
  if (result.status === 'fulfilled') {
    return typeof result.value === 'string' ? result.value : '';
  }
  failedTasks.push(taskName);
  return '';
}

function recordVoidOutcome(result: PromiseSettledResult<void>, taskName: string, failedTasks: string[]): void {
  if (result.status === 'rejected') {
    failedTasks.push(taskName);
  }
}

export async function executeColdStartStages(deps: ColdStartDependencies): Promise<ColdStartPhaseResult> {
  const now = deps.nowMs || ((): number => Date.now());
  const openStart = now();
  await deps.openStore();
  const openMs = Math.max(0, Math.round(now() - openStart));

  if (deps.warmBackgroundCaches) {
    try {
      deps.warmBackgroundCaches();
    } catch (_) {}
  }

  const parallelStart = now();
  const settled = await Promise.allSettled([
    deps.readQuestionCardHeight(),
    deps.readPreferences(),
    deps.initializeNotifications(),
    deps.readProfiles(),
    deps.restoreCleanup(),
    deps.openArchiveStore ? deps.openArchiveStore() : Promise.resolve()
  ]);
  const parallelStageMs = Math.max(0, Math.round(now() - parallelStart));

  const failedTasks: string[] = [];
  const questionCardHeight = settledString(settled[0] as PromiseSettledResult<string>, 'questionCardHeight', failedTasks);
  const preferencesRaw = settledString(settled[1] as PromiseSettledResult<string>, 'preferences', failedTasks);
  recordVoidOutcome(settled[2] as PromiseSettledResult<void>, 'notifications', failedTasks);
  const profilesRaw = settledString(settled[3] as PromiseSettledResult<string>, 'profiles', failedTasks);
  recordVoidOutcome(settled[4] as PromiseSettledResult<void>, 'restoreCleanup', failedTasks);
  recordVoidOutcome(settled[5] as PromiseSettledResult<void>, 'archiveStore', failedTasks);

  return {
    questionCardHeight,
    preferencesRaw,
    profilesRaw,
    openMs,
    parallelStageMs,
    failedTasks
  };
}
