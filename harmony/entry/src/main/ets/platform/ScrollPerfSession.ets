import { FrameCallback, UIContext } from '@kit.ArkUI';
import {
  sanitizePerfListTag,
  sanitizePerfSpaceTag,
  ScrollFrameTrace,
  SwitchCommitTracker
} from '../core/PerfTrace';
import type { PerfListTag, PerfSpaceTag } from '../core/PerfTrace';
import { HarmonyPerfMonitor, harmonyPerfMonitor } from './HarmonyPerfMonitor';

/**
 * Safety-net window timeout for active scroll sessions in case ArkUI drops `onScrollStop`.
 * Normal drags detach immediately in `onScrollStop()`, `dispose()`, or `onBackground()`,
 * while long continuous scrolls extend the safety window via `onScrollActivity()`.
 */
export const SCROLL_WINDOW_SAFETY_TIMEOUT_MS: number = 15000;

const SECTION_PERF_SPACES: readonly string[] = [
  'persona', 'agents', 'inbox', 'settings', 'projects', 'todo', 'knowledge',
  'other', 'other', 'other', 'recordings', 'other', 'overview', 'resources'
];

/** Map `ClientModel.section` + transient inbox/settings overlays to an allowlisted `PerfSpaceTag`. */
export function perfSpaceForSection(
  section: number,
  inboxHistory: boolean = false,
  phoneSettingsShown: boolean = false
): PerfSpaceTag {
  if (phoneSettingsShown) return 'settings';
  if (section === 2 && inboxHistory) return 'notifications';
  if (section >= 0 && section < SECTION_PERF_SPACES.length) {
    return sanitizePerfSpaceTag(SECTION_PERF_SPACES[section]);
  }
  return 'other';
}

class SwitchCommitFrameCallback extends FrameCallback {
  private readonly action: () => void;
  constructor(action: () => void) {
    super();
    this.action = action;
  }
  onIdle(_timeLeft: number): void {
    try {
      this.action();
    } catch (err) {
      console.warn('perf:switch_frame_callback_failed', err instanceof Error ? err.name : 'error');
    }
  }
}

/**
 * Coordinates one-shot post-render space-switch commit timing for `Index.ets`.
 * Uses a monotonic sequence fence so rapid switches supersede earlier pending callbacks
 * and `dispose()` cancels any pending frame callback or fallback timer cleanly.
 */
export class SpaceSwitchPerfSession {
  private readonly monitor: HarmonyPerfMonitor;
  private readonly tracker: SwitchCommitTracker = new SwitchCommitTracker();
  private pendingSeq: number = 0;
  private fallbackTimer: number = -1;
  private disposed: boolean = false;

  constructor(monitor: HarmonyPerfMonitor = harmonyPerfMonitor) {
    this.monitor = monitor;
  }

  private clearFallbackTimer(): void {
    if (this.fallbackTimer !== -1) {
      clearTimeout(this.fallbackTimer);
      this.fallbackTimer = -1;
    }
  }

  beginSwitch(fromSpace: string, toSpace: string, uiContext?: UIContext): number {
    if (this.disposed) return 0;
    const fromTag = sanitizePerfSpaceTag(fromSpace);
    const toTag = sanitizePerfSpaceTag(toSpace);
    if (fromTag === toTag) return 0;
    this.clearFallbackTimer();
    const seq = ++this.pendingSeq;
    const startEpoch = this.monitor.foregroundEpoch();
    const startMs = this.monitor.currentTimeMs();
    const token = this.tracker.beginSwitch(fromTag, toTag, startMs);
    if (token <= 0) return 0;

    const commit = (): void => {
      if (this.disposed || seq !== this.pendingSeq) return;
      this.clearFallbackTimer();
      // Discard switches interrupted by backgrounding or monitor disposal so background
      // wall/suspension time is never reported as space-switch `commit_ms`.
      if (this.monitor.foregroundEpoch() !== startEpoch) {
        this.tracker.cancel();
        return;
      }
      const elapsedMs = this.tracker.commitSwitchElapsedMs(token, this.monitor.currentTimeMs());
      if (elapsedMs !== undefined) {
        this.monitor.recordSpaceSwitchCommit(fromTag, toTag, elapsedMs);
      }
    };

    let posted = false;
    if (uiContext) {
      try {
        uiContext.postFrameCallback(new SwitchCommitFrameCallback(commit));
        posted = true;
      } catch (err) {
        console.warn('perf:switch_post_frame_failed', err instanceof Error ? err.name : 'error');
      }
    }
    if (!posted) {
      this.fallbackTimer = setTimeout((): void => {
        this.fallbackTimer = -1;
        commit();
      }, 0) as number;
    }
    return seq;
  }

  hasPendingSwitch(): boolean {
    return !this.disposed && this.fallbackTimer !== -1;
  }

  dispose(): void {
    this.disposed = true;
    this.pendingSeq++;
    this.clearFallbackTimer();
    this.tracker.cancel();
  }
}

/**
 * Reusable scroll performance session for virtualized `List` surfaces.
 * Wraps `HarmonyPerfMonitor.beginWindow()` / `endWindow()` and feeds live DisplaySync
 * frame timestamps into `ScrollFrameTrace`, emitting a single `PersonaPerf scroll` line
 * on `onScrollStop()` only when `frames > 0`. `dispose()` guarantees zero dangling handles.
 */
export class ScrollPerfSession {
  private readonly listTag: PerfListTag;
  private readonly monitor: HarmonyPerfMonitor;
  private readonly trace: ScrollFrameTrace = new ScrollFrameTrace();
  private windowToken: number = 0;
  private activeTimeoutMs: number = SCROLL_WINDOW_SAFETY_TIMEOUT_MS;
  private unsubscribeFrames?: () => void;
  private active: boolean = false;
  private disposed: boolean = false;

  constructor(listTag: string, monitor: HarmonyPerfMonitor = harmonyPerfMonitor) {
    this.listTag = sanitizePerfListTag(listTag);
    this.monitor = monitor;
  }

  onScrollStart(idleTimeoutMs: number = SCROLL_WINDOW_SAFETY_TIMEOUT_MS): void {
    if (this.disposed) return;
    this.activeTimeoutMs = idleTimeoutMs;
    if (this.active) {
      this.monitor.touchWindow(idleTimeoutMs, this.windowToken);
      return;
    }
    this.active = true;
    this.trace.begin(this.listTag);
    this.unsubscribeFrames = this.monitor.subscribeFrameTimestamps(
      (timestampNs: number): void => {
        if (this.active && !this.disposed) {
          this.trace.recordFrameTimestampNs(timestampNs);
        }
      },
      (): void => {
        this.trace.resetBaseline();
      }
    );
    this.windowToken = this.monitor.beginWindow(idleTimeoutMs);
  }

  /** Extend the scroll safety window during long continuous scrolls so metrics are never truncated. */
  onScrollActivity(): void {
    if (this.disposed || !this.active) return;
    if (this.windowToken <= 0) {
      this.windowToken = this.monitor.beginWindow(this.activeTimeoutMs);
    } else {
      this.monitor.touchWindow(this.activeTimeoutMs, this.windowToken);
    }
  }

  onScrollStop(): string | undefined {
    if (!this.active) return undefined;
    this.active = false;
    const stop = this.unsubscribeFrames;
    this.unsubscribeFrames = undefined;
    stop?.();
    const token = this.windowToken;
    this.windowToken = 0;
    if (token > 0) {
      this.monitor.endWindow(token);
    }
    const report = this.trace.finish();
    if (!report || report.frames <= 0) return undefined;
    return this.monitor.recordScrollPerfReport(report);
  }

  isActive(): boolean {
    return this.active;
  }

  dispose(): void {
    this.disposed = true;
    this.active = false;
    const stop = this.unsubscribeFrames;
    this.unsubscribeFrames = undefined;
    stop?.();
    const token = this.windowToken;
    this.windowToken = 0;
    if (token > 0) {
      this.monitor.endWindow(token);
    }
    this.trace.cancel();
  }
}
