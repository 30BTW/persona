export type FirstScreenPhase = "lazy_route" | "ws_not_open" | "ws_open_no_hello" | "initial_data_pending";

export const FIRST_SCREEN_STALL_MS = 15_000;

export interface FirstScreenReadiness {
  routeReady: boolean;
  socketOpen: boolean;
  helloReceived: boolean;
  criticalDataReady: boolean;
}

/** Returns the visible blocker in priority order, or null once the first screen is ready. */
export function firstScreenPhase(readiness: FirstScreenReadiness): FirstScreenPhase | null {
  if (!readiness.routeReady) return "lazy_route";
  if (!readiness.socketOpen) return "ws_not_open";
  if (!readiness.helloReceived) return "ws_open_no_hello";
  if (!readiness.criticalDataReady) return "initial_data_pending";
  return null;
}

export interface FirstScreenWatchdogOptions {
  navigationId: string;
  thresholdMs?: number;
  visible?: boolean;
  now?: () => number;
  onStall?: (phase: FirstScreenPhase, navigationId: string) => void;
}

function randomPageID(): string {
  try {
    const bytes = new Uint8Array(6);
    globalThis.crypto.getRandomValues(bytes);
    return Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join("");
  } catch {
    return Math.random().toString(16).slice(2, 14).padEnd(12, "0");
  }
}

let pageLoadID = "";

/** Combines one random per-page-load prefix with a fresh random token for each SPA navigation. */
export function newAnonymousNavigationID(): string {
  if (!pageLoadID) pageLoadID = randomPageID();
  return `${pageLoadID}-${randomPageID()}`;
}

/** Timer engine loaded asynchronously so it stays out of the first-screen byte budget. */
export class FirstScreenWatchdog {
  private navigationId: string;
  private readonly thresholdMs: number;
  private readonly now: () => number;
  private readonly onStall?: (phase: FirstScreenPhase, navigationId: string) => void;
  private phase: FirstScreenPhase | null = null;
  private visible: boolean;
  private elapsedMs = 0;
  private segmentStartedAt: number | null = null;
  private timer: ReturnType<typeof setTimeout> | null = null;
  private settled = false;
  private reported = false;
  private stalledPhase: FirstScreenPhase | null = null;

  constructor(options: FirstScreenWatchdogOptions) {
    this.navigationId = options.navigationId;
    this.thresholdMs = options.thresholdMs ?? FIRST_SCREEN_STALL_MS;
    this.now = options.now ?? (() => Date.now());
    this.onStall = options.onStall;
    this.visible = options.visible ?? true;
  }

  get isStalled(): boolean {
    return this.stalledPhase !== null;
  }

  get stalledAtPhase(): FirstScreenPhase | null {
    return this.stalledPhase;
  }

  /** Starts a new loading episode when the router navigation changes. */
  setNavigation(navigationId: string): void {
    if (navigationId === this.navigationId) return;
    this.clearTimer();
    this.navigationId = navigationId;
    this.phase = null;
    this.elapsedMs = 0;
    this.segmentStartedAt = null;
    this.settled = false;
    this.reported = false;
    this.stalledPhase = null;
  }

  setVisible(visible: boolean): void {
    if (this.visible === visible) return;
    this.visible = visible;
    if (!visible) this.pauseSegment();
    else this.startSegment();
  }

  /** Called whenever one of the four readiness inputs changes. */
  update(readiness: FirstScreenReadiness): void {
    if (this.settled) return;
    const next = firstScreenPhase(readiness);
    if (next === null) {
      this.settled = true;
      this.phase = null;
      this.stalledPhase = null;
      this.pauseSegment();
      return;
    }
    this.phase = next;
    if (!this.reported && this.visible) this.startSegment();
  }

  dispose(): void {
    this.pauseSegment();
  }

  private startSegment(): void {
    if (!this.visible || this.phase === null || this.settled || this.reported) return;
    if (this.segmentStartedAt === null) this.segmentStartedAt = this.now();
    this.armTimer();
  }

  private pauseSegment(): void {
    if (this.segmentStartedAt !== null) {
      this.elapsedMs += Math.max(0, this.now() - this.segmentStartedAt);
      this.segmentStartedAt = null;
    }
    this.clearTimer();
  }

  private armTimer(): void {
    if (this.timer !== null || this.segmentStartedAt === null || this.reported) return;
    const remaining = Math.max(0, this.thresholdMs - this.elapsedMs);
    this.timer = setTimeout(() => {
      this.timer = null;
      this.fireStall();
    }, remaining);
  }

  private fireStall(): void {
    if (this.segmentStartedAt !== null) {
      this.elapsedMs += Math.max(0, this.now() - this.segmentStartedAt);
      this.segmentStartedAt = null;
    }
    if (!this.visible || this.phase === null || this.settled || this.reported) return;
    if (this.elapsedMs < this.thresholdMs) {
      this.startSegment();
      return;
    }
    this.reported = true;
    this.stalledPhase = this.phase;
    this.onStall?.(this.phase, this.navigationId);
  }

  private clearTimer(): void {
    if (this.timer !== null) {
      clearTimeout(this.timer);
      this.timer = null;
    }
  }
}
