/**
 * Pure TypeScript structured performance trace formatters and trackers for HarmonyOS
 * `PersonaPerf` hilog telemetry.
 *
 * Strictly zero `@kit.*`, `@ohos.*`, ArkUI, or sync file I/O imports so Node tests can
 * import directly and assert exact regex parity with `run_perf_bench.py`.
 *
 * Privacy guarantee: ONLY numeric durations/counts and allowlisted static route/list
 * enum tags are ever formatted — never user titles, session IDs, URLs, or tokens.
 */

export const PERSONA_PERF_TAG: string = 'PersonaPerf';
export const DEFAULT_SCROLL_JANK_THRESHOLD_MS: number = 16.67;
export const DEFAULT_SCROLL_FROZEN_THRESHOLD_MS: number = 700;
export const MAX_SCROLL_FRAME_SAMPLES: number = 2000;

export type PerfSpaceTag =
  | 'persona'
  | 'agents'
  | 'inbox'
  | 'todo'
  | 'knowledge'
  | 'recordings'
  | 'overview'
  | 'resources'
  | 'settings'
  | 'projects'
  | 'notifications'
  | 'chat'
  | 'welcome'
  | 'other';

export type PerfListTag =
  | 'agents'
  | 'agents_rail'
  | 'transcript'
  | 'inbox'
  | 'todos'
  | 'knowledge'
  | 'recordings'
  | 'meeting_transcript'
  | 'notifications'
  | 'chats'
  | 'overview'
  | 'resources'
  | 'other';

const KNOWN_SPACE_TAGS: ReadonlySet<string> = new Set<string>([
  'persona',
  'agents',
  'inbox',
  'todo',
  'knowledge',
  'recordings',
  'overview',
  'resources',
  'settings',
  'projects',
  'notifications',
  'chat',
  'welcome',
  'other'
]);

const KNOWN_LIST_TAGS: ReadonlySet<string> = new Set<string>([
  'agents',
  'agents_rail',
  'transcript',
  'inbox',
  'todos',
  'knowledge',
  'recordings',
  'meeting_transcript',
  'notifications',
  'chats',
  'overview',
  'resources',
  'other'
]);

export interface ColdTtiRecord {
  readonly createToWindowMs: number;
  readonly windowToPaintMs: number;
  readonly paintToInteractiveMs: number;
  readonly ttiMs: number;
}

export interface SwitchCommitRecord {
  readonly from: PerfSpaceTag;
  readonly to: PerfSpaceTag;
  readonly commitMs: number;
}

export interface ScrollPerfReport {
  readonly list: PerfListTag;
  readonly frames: number;
  readonly fps: number;
  readonly meanMs: number;
  readonly p95Ms: number;
  readonly p99Ms: number;
  readonly jank: number;
  readonly frozen: number;
  readonly hitchRatio: number;
}

function clampNonNegativeFinite(value: number): number {
  if (!Number.isFinite(value) || value < 0) return 0;
  return value;
}

function formatMetricNumber(value: number, decimals: number): string {
  const safe = Math.min(1e12, clampNonNegativeFinite(value));
  if (decimals <= 0) return String(Math.round(safe));
  const fixed = safe.toFixed(decimals);
  return fixed.indexOf('.') >= 0 ? fixed.replace(/\.?0+$/, '') : fixed;
}

export function sanitizePerfSpaceTag(raw: string): PerfSpaceTag {
  const normalized = raw.trim().toLowerCase();
  if (KNOWN_SPACE_TAGS.has(normalized)) {
    return normalized as PerfSpaceTag;
  }
  return 'other';
}

export function sanitizePerfListTag(raw: string): PerfListTag {
  const normalized = raw.trim().toLowerCase();
  if (KNOWN_LIST_TAGS.has(normalized)) {
    return normalized as PerfListTag;
  }
  return 'other';
}

/**
 * Formats exact `run_perf_bench.py:_COLD_TTI_RE` line:
 * `PersonaPerf coldTti create_to_window=<ms> window_to_paint=<ms> paint_to_interactive=<ms> tti=<ms>`
 */
export function formatColdTtiTrace(record: ColdTtiRecord): string {
  return PERSONA_PERF_TAG + ' coldTti' +
    ' create_to_window=' + formatMetricNumber(record.createToWindowMs, 1) +
    ' window_to_paint=' + formatMetricNumber(record.windowToPaintMs, 1) +
    ' paint_to_interactive=' + formatMetricNumber(record.paintToInteractiveMs, 1) +
    ' tti=' + formatMetricNumber(record.ttiMs, 1);
}

/**
 * Formats exact `run_perf_bench.py:_SWITCH_COMMIT_RE` line:
 * `PersonaPerf switch from=<space> to=<space> commit_ms=<ms>`
 */
export function formatSwitchCommitTrace(record: SwitchCommitRecord): string {
  return PERSONA_PERF_TAG + ' switch' +
    ' from=' + sanitizePerfSpaceTag(record.from) +
    ' to=' + sanitizePerfSpaceTag(record.to) +
    ' commit_ms=' + formatMetricNumber(record.commitMs, 1);
}

/**
 * Formats exact `run_perf_bench.py:_SCROLL_PERF_RE` line:
 * `PersonaPerf scroll list=<name> frames=<n> fps=<f> mean_ms=<m> p95_ms=<p95> p99_ms=<p99> jank=<j> frozen=<fz> hitch_ratio=<hr>`
 */
export function formatScrollPerfTrace(report: ScrollPerfReport): string {
  const frames = Math.max(0, Math.floor(clampNonNegativeFinite(report.frames)));
  const jank = Math.min(frames, Math.max(0, Math.floor(clampNonNegativeFinite(report.jank))));
  const frozen = Math.min(jank, Math.max(0, Math.floor(clampNonNegativeFinite(report.frozen))));
  const hitchRatio = Math.min(1, clampNonNegativeFinite(report.hitchRatio));
  return PERSONA_PERF_TAG + ' scroll' +
    ' list=' + sanitizePerfListTag(report.list) +
    ' frames=' + String(frames) +
    ' fps=' + formatMetricNumber(report.fps, 1) +
    ' mean_ms=' + formatMetricNumber(report.meanMs, 2) +
    ' p95_ms=' + formatMetricNumber(report.p95Ms, 2) +
    ' p99_ms=' + formatMetricNumber(report.p99Ms, 2) +
    ' jank=' + String(jank) +
    ' frozen=' + String(frozen) +
    ' hitch_ratio=' + formatMetricNumber(hitchRatio, 4);
}

/**
 * One-shot cold-start TTI tracker with monotonic non-negative clamping.
 * Missing/invalid timestamps or background interruption before interactive cancel
 * emission so abandoned launches never report bogus cold TTI values.
 */
export class ColdStartTrace {
  private createdMs?: number;
  private windowMs?: number;
  private paintedMs?: number;
  private interactiveMs?: number;
  private lastMs: number = 0;
  private interrupted: boolean = false;
  private emitted: boolean = false;
  private record?: ColdTtiRecord;

  private advance(nowMs: number | undefined): number | undefined {
    if (this.interrupted || this.emitted) return undefined;
    if (nowMs === undefined || !Number.isFinite(nowMs) || nowMs < 0) {
      this.interrupted = true;
      return undefined;
    }
    this.lastMs = this.createdMs === undefined ? nowMs : Math.max(this.lastMs, nowMs);
    return this.lastMs;
  }

  markAbilityCreate(nowMs: number | undefined): void {
    if (this.createdMs !== undefined || this.interrupted || this.emitted) return;
    this.createdMs = this.advance(nowMs);
  }

  markWindowStageCreate(nowMs: number | undefined): void {
    if (this.createdMs === undefined || this.windowMs !== undefined || this.interrupted || this.emitted) return;
    this.windowMs = this.advance(nowMs);
  }

  markFirstPaint(nowMs: number | undefined): void {
    if (this.windowMs === undefined || this.paintedMs !== undefined || this.interrupted || this.emitted) return;
    this.paintedMs = this.advance(nowMs);
  }

  markInteractive(nowMs: number | undefined): string | undefined {
    if (this.createdMs === undefined || this.windowMs === undefined || this.paintedMs === undefined) {
      return undefined;
    }
    if (this.emitted || this.interrupted) return undefined;
    const interactive = this.advance(nowMs);
    if (interactive === undefined) return undefined;
    this.interactiveMs = interactive;
    this.emitted = true;
    const createToWindowMs = Math.max(0, this.windowMs - this.createdMs);
    const windowToPaintMs = Math.max(0, this.paintedMs - this.windowMs);
    const paintToInteractiveMs = Math.max(0, this.interactiveMs - this.paintedMs);
    const ttiMs = Math.max(0, this.interactiveMs - this.createdMs);
    this.record = {
      createToWindowMs,
      windowToPaintMs,
      paintToInteractiveMs,
      ttiMs
    };
    return formatColdTtiTrace(this.record);
  }

  markInterrupted(): void {
    if (!this.emitted) {
      this.interrupted = true;
    }
  }

  isEmitted(): boolean {
    return this.emitted;
  }

  isInterrupted(): boolean {
    return this.interrupted;
  }

  snapshot(): ColdTtiRecord | undefined {
    return this.record;
  }
}

/**
 * One-shot per-transition space/tab switch commit timer.
 * Superseding an in-flight switch invalidates the older token cleanly.
 */
export class SwitchCommitTracker {
  private tokenSeq: number = 0;
  private activeToken: number = 0;
  private fromTag: PerfSpaceTag = 'other';
  private toTag: PerfSpaceTag = 'other';
  private startMs: number = 0;

  beginSwitch(fromRaw: string, toRaw: string, nowMs: number | undefined): number {
    if (nowMs === undefined || !Number.isFinite(nowMs) || nowMs < 0) {
      this.activeToken = 0;
      return 0;
    }
    const token = ++this.tokenSeq;
    this.activeToken = token;
    this.fromTag = sanitizePerfSpaceTag(fromRaw);
    this.toTag = sanitizePerfSpaceTag(toRaw);
    this.startMs = nowMs;
    return token;
  }

  commitSwitchElapsedMs(token: number, nowMs: number | undefined): number | undefined {
    if (token <= 0 || token !== this.activeToken) return undefined;
    this.activeToken = 0;
    if (nowMs === undefined || !Number.isFinite(nowMs) || nowMs < 0) return undefined;
    return Math.max(0, nowMs - this.startMs);
  }

  commitSwitch(token: number, nowMs: number | undefined): string | undefined {
    const commitMs = this.commitSwitchElapsedMs(token, nowMs);
    if (commitMs === undefined) return undefined;
    return formatSwitchCommitTrace({
      from: this.fromTag,
      to: this.toTag,
      commitMs: commitMs
    });
  }

  cancel(): void {
    this.activeToken = 0;
  }
}

/**
 * Scroll frame-interval accumulator computing exact mean, p95, p99, jank (>16.67ms),
 * frozen (>700ms), and hitch_ratio over a bounded sample buffer.
 */
export class ScrollFrameTrace {
  private readonly jankThresholdMs: number;
  private readonly frozenThresholdMs: number;
  private readonly maxSamples: number;
  private listTag: PerfListTag = 'other';
  private active: boolean = false;
  private lastTimestampNs?: number;
  private durations: number[] = [];

  constructor(
    jankThresholdMs: number = DEFAULT_SCROLL_JANK_THRESHOLD_MS,
    frozenThresholdMs: number = DEFAULT_SCROLL_FROZEN_THRESHOLD_MS,
    maxSamples: number = MAX_SCROLL_FRAME_SAMPLES
  ) {
    this.jankThresholdMs = Number.isFinite(jankThresholdMs) && jankThresholdMs > 0
      ? jankThresholdMs : DEFAULT_SCROLL_JANK_THRESHOLD_MS;
    this.frozenThresholdMs = Number.isFinite(frozenThresholdMs) && frozenThresholdMs >= this.jankThresholdMs
      ? frozenThresholdMs : Math.max(this.jankThresholdMs, DEFAULT_SCROLL_FROZEN_THRESHOLD_MS);
    this.maxSamples = Number.isFinite(maxSamples) && maxSamples >= 1
      ? Math.floor(maxSamples) : MAX_SCROLL_FRAME_SAMPLES;
  }

  begin(listRaw: string): void {
    this.listTag = sanitizePerfListTag(listRaw);
    this.active = true;
    this.lastTimestampNs = undefined;
    this.durations = [];
  }

  isActive(): boolean {
    return this.active;
  }

  /** Clear the previous frame timestamp baseline after a background/idle gap without losing accumulated frames. */
  resetBaseline(): void {
    this.lastTimestampNs = undefined;
  }

  recordFrameTimestampNs(timestampNs: number): void {
    if (!this.active || !Number.isFinite(timestampNs) || timestampNs < 0) return;
    if (this.lastTimestampNs !== undefined) {
      if (timestampNs <= this.lastTimestampNs) return;
      this.recordFrameDurationMs((timestampNs - this.lastTimestampNs) / 1e6);
    }
    this.lastTimestampNs = timestampNs;
  }

  recordFrameDurationMs(durationMs: number): void {
    if (!this.active || !Number.isFinite(durationMs) || durationMs <= 0) return;
    if (this.durations.length >= this.maxSamples) return;
    this.durations.push(durationMs);
  }

  finish(): ScrollPerfReport | undefined {
    this.active = false;
    this.lastTimestampNs = undefined;
    const n = this.durations.length;
    if (n === 0) return undefined;
    let totalMs = 0;
    let jank = 0;
    let frozen = 0;
    let hitchMs = 0;
    for (let i = 0; i < n; i++) {
      const ms = this.durations[i];
      totalMs += ms;
      if (ms > this.jankThresholdMs) {
        jank++;
        hitchMs += ms - this.jankThresholdMs;
      }
      if (ms > this.frozenThresholdMs) {
        frozen++;
      }
    }
    const sorted = this.durations.slice().sort((a: number, b: number): number => a - b);
    this.durations = [];
    const p95Index = Math.max(0, Math.min(n - 1, Math.ceil(n * 0.95) - 1));
    const p99Index = Math.max(0, Math.min(n - 1, Math.ceil(n * 0.99) - 1));
    return {
      list: this.listTag,
      frames: n,
      fps: totalMs > 0 ? (1000 * n) / totalMs : 0,
      meanMs: totalMs / n,
      p95Ms: sorted[p95Index],
      p99Ms: sorted[p99Index],
      jank: jank,
      frozen: frozen,
      hitchRatio: totalMs > 0 ? Math.min(1, hitchMs / totalMs) : 0
    };
  }

  finishTrace(): string | undefined {
    const report = this.finish();
    return report ? formatScrollPerfTrace(report) : undefined;
  }

  cancel(): void {
    this.active = false;
    this.lastTimestampNs = undefined;
    this.durations = [];
  }
}
