// Main-window crash, GPU-loss, sleep/wake, and tray-reopen recovery state machine (#50075).
// Pure TypeScript with zero Electron imports so every transition, timer, probe, and fallback boundary
// can be verified deterministically under unit and bounded seeded model tests.

export const RECOVERY_FALLBACK_PARTITION = "persona-window-recovery" as const;
export const RECOVERY_RELOAD_ORIGIN = "https://reload.persona.invalid" as const;
export const RECOVERY_RELOAD_URL = `${RECOVERY_RELOAD_ORIGIN}/` as const;

export const DEFAULT_MAX_AUTO_RETRIES = 3;
export const DEFAULT_BACKOFF_BASE_MS = 500;
export const DEFAULT_BACKOFF_MAX_MS = 8_000;
export const DEFAULT_COOLDOWN_MS = 30_000;
export const DEFAULT_PROBE_TIMEOUT_MS = 5_000;
export const DEFAULT_UNRESPONSIVE_GRACE_MS = 15_000;
export const DEFAULT_MAX_FALLBACK_REBUILDS = 1;

export type RecoveryPhase = "healthy" | "backing_off" | "recovering" | "fallback" | "quitting";

export type RecoveryTrigger =
  | "render_process_gone"
  | "gpu_process_gone"
  | "unresponsive"
  | "wake_unusable"
  | "wake_probe_failed"
  | "activate"
  | "manual_reload"
  | "window_shown_unusable";

export type HealthProbeOutcome = "healthy" | "unhealthy" | "skip";

export interface RecoveryFallbackCopy {
  readonly title: string;
  readonly body: string;
  readonly reload: string;
}

export interface RecoveryAttemptRequest {
  readonly trigger: RecoveryTrigger;
  readonly attempt: number;
  readonly userInitiated: boolean;
}

export interface MainWindowRecoveryDeps {
  readonly hasWindow: () => boolean;
  readonly isWindowUsable: () => boolean;
  readonly isWindowVisible: () => boolean;
  readonly isWindowLoading?: () => boolean;
  readonly isRecoveryBlocked?: () => boolean;
  readonly showAndFocus?: () => void;
  readonly onRecoveryHealthy?: () => void;
  readonly repaint?: () => void;
  readonly probeHealth?: () => Promise<HealthProbeOutcome>;
  readonly performRecovery: (request: RecoveryAttemptRequest) => Promise<boolean>;
  readonly showFallback: (trigger: RecoveryTrigger, shouldFocus: boolean) => void | Promise<void>;
  readonly clearFallback?: (restoreForeground?: boolean) => void;
  readonly onFallbackUnavailable?: (trigger: RecoveryTrigger) => void | Promise<void>;
  readonly now?: () => number;
  readonly setTimer?: (fn: () => void, ms: number) => ReturnType<typeof setTimeout>;
  readonly clearTimer?: (handle: ReturnType<typeof setTimeout>) => void;
  readonly maxAutoRetries?: number;
  readonly maxFallbackRebuilds?: number;
  readonly backoffBaseMs?: number;
  readonly backoffMaxMs?: number;
  readonly cooldownMs?: number;
  readonly probeTimeoutMs?: number;
  readonly unresponsiveGraceMs?: number;
}

/** True when a renderer or child-process exit reason represents an abnormal termination that requires recovery. */
export function isRecoverableProcessGoneReason(reason: string | undefined): boolean {
  return reason !== "clean-exit";
}

/** True when an Electron `child-process-gone` event represents an abnormal GPU process exit. */
export function isRecoverableChildProcessGone(type: string | undefined, reason: string | undefined): boolean {
  return type === "GPU" && isRecoverableProcessGoneReason(reason);
}

/** Bounded exponential backoff delay before starting retry attempt index `failedAttempts` (0-based). */
export function computeRecoveryBackoffMs(
  failedAttempts: number,
  baseMs = DEFAULT_BACKOFF_BASE_MS,
  maxMs = DEFAULT_BACKOFF_MAX_MS,
): number {
  const safeBase = Number.isFinite(baseMs) && baseMs >= 0 ? baseMs : DEFAULT_BACKOFF_BASE_MS;
  const safeMax = Number.isFinite(maxMs) && maxMs >= safeBase ? maxMs : Math.max(safeBase, DEFAULT_BACKOFF_MAX_MS);
  const exponent = Math.max(0, Math.min(20, Math.floor(failedAttempts)));
  return Math.min(safeMax, safeBase * (2 ** exponent));
}

/** True when a navigation URL from the isolated recovery fallback page targets the manual Reload action. */
export function isFallbackReloadURL(rawURL: string): boolean {
  let parsed: URL;
  try {
    parsed = new URL(rawURL);
  } catch {
    return false;
  }
  return (
    parsed.origin === RECOVERY_RELOAD_ORIGIN &&
    parsed.pathname === "/" &&
    !parsed.username &&
    !parsed.password &&
    !parsed.hash
  );
}

/**
 * Defense-in-depth `webRequest.onBeforeRequest` policy for the non-persistent recovery fallback partition.
 * Allows only `about:blank` setup and the exact host-generated `data:text/html` fallback document.
 */
export function allowFallbackSessionRequest(rawURL: string, authorizedDataURL: string | undefined): boolean {
  const trimmed = rawURL.trim();
  if (trimmed.toLowerCase() === "about:blank") return true;
  return authorizedDataURL !== undefined && trimmed === authorizedDataURL;
}

/**
 * Preserve the last in-hub route across view rebuilds without replaying sensitive sign-in tokens.
 * Returns `fallbackHref` whenever `currentURL` is empty, malformed, outside the Hub, or carries a
 * `token` query parameter (`?token=`) or `#token=` fragment.
 */
export function sanitizeRecoveryURL(
  currentURL: string | undefined,
  fallbackHref: string,
  isAllowedInHub: (url: string) => boolean,
): string {
  if (!currentURL || !isAllowedInHub(currentURL)) return fallbackHref;
  try {
    const parsed = new URL(currentURL);
    for (const key of parsed.searchParams.keys()) {
      if (key.toLowerCase() === "token") return fallbackHref;
    }
    if (/(?:^|[#&?])token=/i.test(parsed.hash)) return fallbackHref;
    for (const key of new URLSearchParams(parsed.hash.replace(/^#/, "")).keys()) {
      if (key.toLowerCase() === "token") return fallbackHref;
    }
    return parsed.href;
  } catch {
    return fallbackHref;
  }
}

export function recoveryFallbackCopy(strings: Readonly<Record<string, string>> | undefined): RecoveryFallbackCopy {
  const read = (key: string, fallback: string): string => {
    const value = strings?.[key];
    return typeof value === "string" && value.trim().length > 0 ? value.trim() : fallback;
  };
  return {
    title: read("window_recovery_title", "Persona stopped responding"),
    body: read(
      "window_recovery_body",
      "The window closed unexpectedly and couldn’t recover automatically. Reload to pick up where you left off.",
    ),
    reload: read("window_recovery_reload", "Reload"),
  };
}

function escapeHTML(raw: string): string {
  return raw
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#39;");
}

function sanitizeLocaleAttr(locale: string): string {
  return /^[A-Za-z0-9-]{2,16}$/.test(locale) ? locale : "en";
}

/**
 * Build a strictly offline, zero-script, zero-preload, light/dark-aware recovery document.
 * Reload is submitted via a plain HTML GET form intercepted by `will-navigate` before any network access.
 */
export function buildRecoveryFallbackHTML(copy: RecoveryFallbackCopy, locale = "en"): string {
  const lang = sanitizeLocaleAttr(locale);
  const title = escapeHTML(copy.title);
  const body = escapeHTML(copy.body);
  const reload = escapeHTML(copy.reload);
  const csp = [
    "default-src 'none'",
    "style-src 'unsafe-inline'",
    `form-action ${RECOVERY_RELOAD_ORIGIN}`,
    "base-uri 'none'",
  ].join("; ");

  return [
    "<!doctype html>",
    `<html lang="${lang}">`,
    "<head>",
    '<meta charset="utf-8">',
    `<meta http-equiv="Content-Security-Policy" content="${csp}">`,
    `<title>${title}</title>`,
    "<style>",
    ":root{color-scheme:light dark;--bg:#f1f1f4;--card:#ffffff;--ink:#111113;--ink2:#505059;--line:#e4e4e9;--accent:#0285ff;--accent-hover:#0171dc;--focus:rgba(2,133,255,0.28);--shadow:0 0 0 1px rgba(0,0,0,0.05),0 6px 20px rgba(0,0,0,0.06)}",
    "@media(prefers-color-scheme:dark){:root{--bg:#0b0b0c;--card:#161618;--ink:#f5f5f7;--ink2:#a3a3ab;--line:#26262b;--accent:#3d9aff;--accent-hover:#58a9ff;--focus:rgba(61,154,255,0.34);--shadow:0 0 0 1px rgba(255,255,255,0.06),0 10px 28px rgba(0,0,0,0.38)}}",
    "*{box-sizing:border-box}",
    'html,body{margin:0;height:100%;background:var(--bg);color:var(--ink);font:14px/1.5 -apple-system,BlinkMacSystemFont,"SF Pro Text","PingFang SC","Segoe UI",system-ui,sans-serif}',
    "body{display:grid;place-items:center;padding:24px}",
    "main{width:min(420px,100%);background:var(--card);border-radius:14px;padding:28px 26px;box-shadow:var(--shadow);text-align:center}",
    "h1{margin:0 0 10px;font-size:18px;line-height:1.3;font-weight:600;letter-spacing:-0.01em}",
    "p{margin:0 0 22px;color:var(--ink2);font-size:14px;line-height:1.55}",
    "form{margin:0}",
    "button{appearance:none;border:0;border-radius:9px;background:var(--accent);color:#ffffff;font:inherit;font-weight:600;padding:10px 20px;min-height:40px;cursor:pointer;transition:background-color .15s ease}",
    "button:hover{background:var(--accent-hover)}",
    "button:focus-visible{outline:3px solid var(--focus);outline-offset:2px}",
    "</style>",
    "</head>",
    "<body>",
    "<main role=\"alert\">",
    `<h1>${title}</h1>`,
    `<p>${body}</p>`,
    `<form action="${RECOVERY_RELOAD_URL}" method="GET">`,
    `<button type="submit">${reload}</button>`,
    "</form>",
    "</main>",
    "</body>",
    "</html>",
  ].join("");
}

export function encodeRecoveryFallbackDataURL(copy: RecoveryFallbackCopy, locale = "en"): string {
  return `data:text/html;charset=utf-8,${encodeURIComponent(buildRecoveryFallbackHTML(copy, locale))}`;
}

/**
 * Coordinates single-flight, bounded-backoff recovery for the foreground Hub view across:
 * 1. `render-process-gone` (excluding `clean-exit` and `quitting`) and GPU `child-process-gone`;
 * 2. Tray open (`openDesktop`), `second-instance`, and window-show checks when the view is unusable;
 * 3. `powerMonitor` `resume` / `unlock-screen` wake checks and sustained `unresponsive` events
 *    without blindly reloading healthy pages or losing user drafts.
 */
export class MainWindowRecoveryController {
  readonly maxAutoRetries: number;
  readonly maxFallbackRebuilds: number;
  readonly backoffBaseMs: number;
  readonly backoffMaxMs: number;
  readonly cooldownMs: number;
  readonly probeTimeoutMs: number;
  readonly unresponsiveGraceMs: number;

  readonly #now: () => number;
  readonly #setTimer: (fn: () => void, ms: number) => ReturnType<typeof setTimeout>;
  readonly #clearTimer: (handle: ReturnType<typeof setTimeout>) => void;

  #phase: RecoveryPhase = "healthy";
  #attempts = 0;
  #inFlight = false;
  #recoverySeq = 0;
  #crashedDuringRecovery = false;
  #focusPending = false;
  #healthySince: number | undefined;
  #pendingVisibilityProbe = false;
  #probing = false;
  #probeSeq = 0;
  #fallbackTrigger: RecoveryTrigger | undefined;
  #fallbackRebuilds = 0;
  #fallbackUnavailableNotified = false;

  #backoffTimer: ReturnType<typeof setTimeout> | undefined;
  #cooldownTimer: ReturnType<typeof setTimeout> | undefined;
  #unresponsiveTimer: ReturnType<typeof setTimeout> | undefined;
  #probeTimer: ReturnType<typeof setTimeout> | undefined;

  constructor(private readonly deps: MainWindowRecoveryDeps) {
    this.maxAutoRetries = Math.max(1, Math.floor(deps.maxAutoRetries ?? DEFAULT_MAX_AUTO_RETRIES));
    this.maxFallbackRebuilds = Math.max(0, Math.floor(deps.maxFallbackRebuilds ?? DEFAULT_MAX_FALLBACK_REBUILDS));
    this.backoffBaseMs = Math.max(0, Math.floor(deps.backoffBaseMs ?? DEFAULT_BACKOFF_BASE_MS));
    this.backoffMaxMs = Math.max(this.backoffBaseMs, Math.floor(deps.backoffMaxMs ?? DEFAULT_BACKOFF_MAX_MS));
    this.cooldownMs = Math.max(0, Math.floor(deps.cooldownMs ?? DEFAULT_COOLDOWN_MS));
    this.probeTimeoutMs = Math.max(1, Math.floor(deps.probeTimeoutMs ?? DEFAULT_PROBE_TIMEOUT_MS));
    this.unresponsiveGraceMs = Math.max(1, Math.floor(deps.unresponsiveGraceMs ?? DEFAULT_UNRESPONSIVE_GRACE_MS));
    this.#now = deps.now ?? (() => Date.now());
    this.#setTimer = deps.setTimer ?? ((fn, ms) => setTimeout(fn, ms));
    this.#clearTimer = deps.clearTimer ?? (handle => clearTimeout(handle));
  }

  get phase(): RecoveryPhase { return this.#phase; }
  get attempts(): number { return this.#attempts; }
  get inFlight(): boolean { return this.#inFlight; }
  get probing(): boolean { return this.#probing; }
  get pendingVisibilityProbe(): boolean { return this.#pendingVisibilityProbe; }
  get hasPendingBackoff(): boolean { return this.#backoffTimer !== undefined; }
  get hasPendingUnresponsiveTimer(): boolean { return this.#unresponsiveTimer !== undefined; }
  get isFallbackActive(): boolean { return this.#phase === "fallback"; }
  get fallbackRebuilds(): number { return this.#fallbackRebuilds; }

  /** Main-window renderer exited. `clean-exit` and quitting states never trigger recovery. */
  onRenderProcessGone(reason: string | undefined): void {
    if (this.#phase === "quitting" || !isRecoverableProcessGoneReason(reason)) return;
    this.#handleProcessFailure("render_process_gone");
  }

  /** Child process exited. Only abnormal GPU process exits trigger foreground recovery. */
  onChildProcessGone(type: string | undefined, reason: string | undefined): void {
    if (this.#phase === "quitting" || !isRecoverableChildProcessGone(type, reason)) return;
    if (!this.deps.hasWindow()) return;
    this.#handleProcessFailure("gpu_process_gone");
  }

  /**
   * Main window reported `unresponsive`. Wait `unresponsiveGraceMs` before recovering so brief pauses
   * (heavy work or post-sleep thaw) that emit `responsive` never reload or lose user drafts.
   */
  onUnresponsive(): void {
    if (this.#phase !== "healthy" || !this.deps.hasWindow() || this.#unresponsiveTimer !== undefined) return;
    if (this.deps.isWindowLoading?.()) return;
    this.#unresponsiveTimer = this.#setTimer(() => {
      this.#unresponsiveTimer = undefined;
      if (this.#phase !== "healthy" || !this.deps.hasWindow()) return;
      if (this.deps.isWindowLoading?.() || this.deps.isRecoveryBlocked?.()) return;
      this.#scheduleAutoRecovery("unresponsive");
    }, this.unresponsiveGraceMs);
  }

  /** Main window resumed responding within the grace window: cancel pending recovery, keep page untouched. */
  onResponsive(): void {
    this.#clearUnresponsiveTimer();
  }

  /**
   * System woke from suspend or unlocked screen.
   * - If the main window is already unusable/crashed: start bounded recovery immediately.
   * - If it appears alive: perform a zero-cost repaint, and probe read-only liveness only while visible
   *   (hidden/minimized windows defer the probe until shown so background throttling cannot cause false reloads).
   */
  onPowerWake(_kind: "resume" | "unlock-screen"): void {
    if (this.#phase === "quitting" || !this.deps.hasWindow()) return;
    if (this.#phase !== "healthy") return;

    if (!this.deps.isWindowUsable()) {
      this.#scheduleAutoRecovery("wake_unusable");
      return;
    }

    this.#safeRepaint();
    if (!this.deps.isWindowVisible()) {
      this.#pendingVisibilityProbe = true;
      return;
    }
    this.#startHealthProbe();
  }

  /**
   * Host window became visible (e.g., macOS Dock activate or unhide).
   * Never triggers a reload from `fallback` (the fallback page itself is meant to be shown);
   * recovers if a seemingly healthy view is actually unusable, or runs a deferred post-sleep probe.
   */
  onWindowShown(): void {
    if (this.#phase !== "healthy" || !this.deps.hasWindow()) return;
    if (!this.deps.isWindowUsable()) {
      this.#scheduleAutoRecovery("window_shown_unusable");
      return;
    }
    if (this.#pendingVisibilityProbe) {
      this.#pendingVisibilityProbe = false;
      this.#safeRepaint();
      this.#startHealthProbe();
    }
  }

  /**
   * Explicit user activation from tray (`openDesktop`) or `second-instance`.
   * - Healthy & usable: show/focus immediately without reloading (only running a deferred wake probe if needed).
   * - Unhealthy, backing off, or in fallback: reset retry budget and immediately start single-flight recovery.
   * - Already recovering: coalesce without spawning a concurrent reload.
   */
  onUserActivate(): void {
    if (this.#phase === "quitting") return;
    if (this.#phase === "recovering") {
      this.#focusPending = true;
      return;
    }
    if (this.#phase === "healthy" && this.deps.hasWindow() && this.deps.isWindowUsable()) {
      this.deps.showAndFocus?.();
      if (this.#pendingVisibilityProbe) {
        this.#pendingVisibilityProbe = false;
        this.#safeRepaint();
        this.#startHealthProbe();
      }
      return;
    }
    this.#startManualRecovery("activate");
  }

  /** User clicked Reload on the in-window recovery fallback page. */
  onManualReload(): void {
    if (this.#phase === "quitting") return;
    if (this.#phase === "recovering") {
      this.#focusPending = true;
      return;
    }
    this.#startManualRecovery("manual_reload");
  }

  /**
   * The isolated recovery fallback view's renderer exited unexpectedly while mounted.
   * Performs bounded rebuilds while still in `fallback`; once exhausted, escalates to
   * `onFallbackUnavailable` so the user is never stranded with an empty buttonless host window.
   */
  onFallbackRenderProcessGone(): void {
    if (this.#phase !== "fallback" || !this.deps.hasWindow()) return;
    if (this.deps.isRecoveryBlocked?.()) return;
    const trigger = this.#fallbackTrigger ?? "render_process_gone";
    if (this.#fallbackRebuilds < this.maxFallbackRebuilds) {
      this.#fallbackRebuilds++;
      this.#safeShowFallback(trigger, false);
      return;
    }
    if (this.#fallbackUnavailableNotified) return;
    this.#fallbackUnavailableNotified = true;
    this.#safeOnFallbackUnavailable(trigger);
  }

  /** Foreground Hub view finished loading cleanly (`did-finish-load`). */
  onLoadSucceeded(): void {
    if (this.#phase === "quitting") return;
    if (this.#phase === "recovering") {
      // Wait for the in-flight recovery promise to settle so single-flight ownership stays atomic.
      return;
    }
    if (!this.deps.hasWindow() || !this.deps.isWindowUsable()) return;
    this.#clearUnresponsiveTimer();
    this.#pendingVisibilityProbe = false;
    this.#cancelProbe();
    const wasFallback = this.#phase === "fallback";
    const wasUnhealthyPhase = wasFallback || this.#phase === "backing_off";
    this.#clearBackoffTimer();
    this.#resetFallbackState();
    this.#phase = "healthy";
    if (wasFallback) this.#safeClearFallback(true);
    this.#markHealthyNow();
    if (wasUnhealthyPhase) this.#safeOnRecoveryHealthy();
  }

  /** Called when an external blocker (such as an active multi-hub switch) ends without replacing the Hub. */
  onRecoveryUnblocked(): void {
    if (this.#phase !== "healthy" || !this.deps.hasWindow()) return;
    if (!this.deps.isWindowUsable()) {
      this.#scheduleAutoRecovery("window_shown_unusable");
    }
  }

  /** Called when switching to a different Hub or replacing the main window from Settings. */
  resetForHubChange(): void {
    if (this.#phase === "quitting") return;
    this.#recoverySeq++;
    this.#inFlight = false;
    this.#crashedDuringRecovery = false;
    this.#focusPending = false;
    this.#attempts = 0;
    this.#healthySince = undefined;
    this.#pendingVisibilityProbe = false;
    this.#resetFallbackState();
    this.#clearAllTimers();
    this.#cancelProbe();
    const wasFallback = this.#phase === "fallback";
    this.#phase = "healthy";
    if (wasFallback) this.#safeClearFallback(false);
  }

  /** Terminal quit transition: cancels all timers and prevents any further reloads, probes, or fallbacks. */
  markQuitting(): void {
    if (this.#phase === "quitting") return;
    this.#phase = "quitting";
    this.#recoverySeq++;
    this.#inFlight = false;
    this.#crashedDuringRecovery = false;
    this.#focusPending = false;
    this.#pendingVisibilityProbe = false;
    this.#resetFallbackState();
    this.#clearAllTimers();
    this.#cancelProbe();
  }

  #handleProcessFailure(trigger: "render_process_gone" | "gpu_process_gone"): void {
    this.#clearUnresponsiveTimer();
    this.#pendingVisibilityProbe = false;
    this.#cancelProbe();
    if (this.#phase === "recovering") {
      // Never start a concurrent reload; mark the active attempt tainted so settlement retries or enters fallback.
      this.#crashedDuringRecovery = true;
      return;
    }
    this.#scheduleAutoRecovery(trigger);
  }

  #scheduleAutoRecovery(trigger: RecoveryTrigger): void {
    if (this.#phase === "quitting") return;
    if (this.#phase === "recovering" || this.#phase === "backing_off" || this.#phase === "fallback") return;

    this.#maybeResetAttemptsAfterCooldown();
    this.#clearUnresponsiveTimer();
    this.#clearCooldownTimer();
    this.#cancelProbe();

    if (this.#attempts >= this.maxAutoRetries) {
      this.#enterFallback(trigger);
      return;
    }

    const delay = computeRecoveryBackoffMs(this.#attempts, this.backoffBaseMs, this.backoffMaxMs);
    this.#phase = "backing_off";
    this.#backoffTimer = this.#setTimer(() => {
      this.#backoffTimer = undefined;
      if (this.#phase !== "backing_off") return;
      void this.#runRecovery(trigger, false);
    }, delay);
  }

  #startManualRecovery(trigger: "activate" | "manual_reload"): void {
    if (this.deps.isRecoveryBlocked?.()) return;
    this.#clearBackoffTimer();
    this.#clearCooldownTimer();
    this.#clearUnresponsiveTimer();
    this.#pendingVisibilityProbe = false;
    this.#cancelProbe();
    this.#resetFallbackState();
    this.#attempts = 0;
    this.#healthySince = undefined;
    this.#focusPending = true;
    void this.#runRecovery(trigger, true);
  }

  async #runRecovery(trigger: RecoveryTrigger, userInitiated: boolean): Promise<void> {
    if (this.#phase === "quitting" || this.#inFlight) return;
    if (this.deps.isRecoveryBlocked?.()) {
      this.#phase = "healthy";
      this.#focusPending = false;
      return;
    }
    if (!userInitiated && !this.deps.hasWindow()) {
      this.#phase = "healthy";
      this.#focusPending = false;
      return;
    }

    const seq = ++this.#recoverySeq;
    const attempt = this.#attempts + 1;
    this.#attempts = attempt;
    this.#phase = "recovering";
    this.#inFlight = true;
    this.#crashedDuringRecovery = false;
    const shouldFocus = userInitiated || this.#focusPending;
    this.#focusPending = shouldFocus;

    let succeeded = false;
    try {
      succeeded = await this.deps.performRecovery({ trigger, attempt, userInitiated });
    } catch {
      succeeded = false;
    }

    if (this.phase === "quitting" || this.#recoverySeq !== seq) return;
    this.#inFlight = false;

    const cleanSuccess = succeeded && !this.#crashedDuringRecovery && this.deps.isWindowUsable();
    this.#crashedDuringRecovery = false;

    if (cleanSuccess) {
      const focusAfter = this.#focusPending;
      this.#focusPending = false;
      this.#resetFallbackState();
      this.#phase = "healthy";
      this.#pendingVisibilityProbe = false;
      this.#clearUnresponsiveTimer();
      this.#safeClearFallback(true);
      this.#markHealthyNow();
      if (focusAfter) this.deps.showAndFocus?.();
      this.#safeOnRecoveryHealthy();
      return;
    }

    if (this.#attempts >= this.maxAutoRetries) {
      this.#enterFallback(trigger);
      return;
    }

    const delay = computeRecoveryBackoffMs(this.#attempts, this.backoffBaseMs, this.backoffMaxMs);
    this.#phase = "backing_off";
    this.#backoffTimer = this.#setTimer(() => {
      this.#backoffTimer = undefined;
      if (this.#phase !== "backing_off") return;
      void this.#runRecovery(trigger, false);
    }, delay);
  }

  #enterFallback(trigger: RecoveryTrigger): void {
    if (this.#phase === "quitting") return;
    this.#clearBackoffTimer();
    this.#clearCooldownTimer();
    this.#clearUnresponsiveTimer();
    this.#cancelProbe();
    this.#pendingVisibilityProbe = false;
    const shouldFocus = this.#focusPending;
    this.#phase = "fallback";
    this.#focusPending = false;
    this.#fallbackTrigger = trigger;
    this.#fallbackRebuilds = 0;
    this.#fallbackUnavailableNotified = false;
    this.#safeShowFallback(trigger, shouldFocus);
  }

  #startHealthProbe(): void {
    if (this.#phase !== "healthy" || this.#probing || !this.deps.probeHealth) return;
    if (this.deps.isWindowLoading?.() || this.deps.isRecoveryBlocked?.()) return;

    const seq = ++this.#probeSeq;
    this.#probing = true;
    this.#probeTimer = this.#setTimer(() => {
      this.#probeTimer = undefined;
      if (!this.#probing || this.#probeSeq !== seq) return;
      this.#probing = false;
      this.#probeSeq++;
      if (this.#phase === "healthy" && this.deps.hasWindow()) {
        this.#scheduleAutoRecovery("wake_probe_failed");
      }
    }, this.probeTimeoutMs);

    let probingPromise: Promise<HealthProbeOutcome>;
    try {
      probingPromise = this.deps.probeHealth();
    } catch {
      probingPromise = Promise.resolve("unhealthy");
    }

    void probingPromise.then(
      outcome => {
        if (!this.#probing || this.#probeSeq !== seq) return;
        this.#clearProbeTimer();
        this.#probing = false;
        if (this.#phase !== "healthy" || !this.deps.hasWindow()) return;
        if (outcome === "unhealthy") {
          this.#scheduleAutoRecovery("wake_probe_failed");
        }
      },
      () => {
        if (!this.#probing || this.#probeSeq !== seq) return;
        this.#clearProbeTimer();
        this.#probing = false;
        if (this.#phase === "healthy" && this.deps.hasWindow()) {
          this.#scheduleAutoRecovery("wake_probe_failed");
        }
      },
    );
  }

  #markHealthyNow(): void {
    this.#clearCooldownTimer();
    if (this.cooldownMs === 0) {
      this.#attempts = 0;
      this.#healthySince = undefined;
      return;
    }
    this.#healthySince = this.#now();
    if (this.#attempts === 0) return;
    this.#cooldownTimer = this.#setTimer(() => {
      this.#cooldownTimer = undefined;
      if (this.#phase === "healthy") {
        this.#attempts = 0;
        this.#healthySince = undefined;
      }
    }, this.cooldownMs);
  }

  #maybeResetAttemptsAfterCooldown(): void {
    if (this.#attempts === 0) return;
    if (this.cooldownMs === 0) {
      this.#attempts = 0;
      this.#healthySince = undefined;
      return;
    }
    if (this.#healthySince !== undefined && this.#now() - this.#healthySince >= this.cooldownMs) {
      this.#attempts = 0;
      this.#healthySince = undefined;
    }
  }

  #cancelProbe(): void {
    this.#probeSeq++;
    this.#probing = false;
    this.#clearProbeTimer();
  }

  #resetFallbackState(): void {
    this.#fallbackTrigger = undefined;
    this.#fallbackRebuilds = 0;
    this.#fallbackUnavailableNotified = false;
  }

  #safeShowFallback(trigger: RecoveryTrigger, shouldFocus: boolean): void {
    try {
      void Promise.resolve(this.deps.showFallback(trigger, shouldFocus)).catch(() => {});
    } catch {
      // Fallback presentation is best-effort and must never throw synchronously out of state transitions.
    }
  }

  #safeOnFallbackUnavailable(trigger: RecoveryTrigger): void {
    try {
      void Promise.resolve(this.deps.onFallbackUnavailable?.(trigger)).catch(() => {});
    } catch {
      // Escalation is best-effort and must never throw synchronously out of state transitions.
    }
  }

  #safeOnRecoveryHealthy(): void {
    try { this.deps.onRecoveryHealthy?.(); } catch { /* Best-effort post-recovery hook. */ }
  }

  #safeRepaint(): void {
    try { this.deps.repaint?.(); } catch { /* Best-effort compositor repaint. */ }
  }

  #safeClearFallback(restoreForeground = true): void {
    try { this.deps.clearFallback?.(restoreForeground); } catch { /* Best-effort fallback teardown. */ }
  }

  #clearBackoffTimer(): void {
    if (this.#backoffTimer === undefined) return;
    this.#clearTimer(this.#backoffTimer);
    this.#backoffTimer = undefined;
  }

  #clearCooldownTimer(): void {
    if (this.#cooldownTimer === undefined) return;
    this.#clearTimer(this.#cooldownTimer);
    this.#cooldownTimer = undefined;
  }

  #clearUnresponsiveTimer(): void {
    if (this.#unresponsiveTimer === undefined) return;
    this.#clearTimer(this.#unresponsiveTimer);
    this.#unresponsiveTimer = undefined;
  }

  #clearProbeTimer(): void {
    if (this.#probeTimer === undefined) return;
    this.#clearTimer(this.#probeTimer);
    this.#probeTimer = undefined;
  }

  #clearAllTimers(): void {
    this.#clearBackoffTimer();
    this.#clearCooldownTimer();
    this.#clearUnresponsiveTimer();
    this.#clearProbeTimer();
  }
}
