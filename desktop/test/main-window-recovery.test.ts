import assert from "node:assert/strict";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { Worker } from "node:worker_threads";
import {
  DEFAULT_MAX_FALLBACK_REBUILDS,
  MainWindowRecoveryController,
  RECOVERY_FALLBACK_PARTITION,
  RECOVERY_RELOAD_URL,
  allowFallbackSessionRequest,
  buildRecoveryFallbackHTML,
  computeRecoveryBackoffMs,
  encodeRecoveryFallbackDataURL,
  isFallbackReloadURL,
  isRecoverableChildProcessGone,
  isRecoverableProcessGoneReason,
  recoveryFallbackCopy,
  sanitizeRecoveryURL,
  type HealthProbeOutcome,
  type RecoveryAttemptRequest,
  type RecoveryTrigger,
} from "../src/main-window-recovery.js";
import { parsePairingLink } from "../src/pairing.js";
import { hubPartition } from "../src/sessions.js";
import { loadStrings } from "../src/strings.js";
import { openDesktop } from "../src/tray-menu.js";
import { inHub, parseHubAddress } from "../src/urls.js";
import { seeded } from "./seeded.js";

const localesDir = join(import.meta.dirname, "..", "..", "src", "locales");

interface FakeTimerEntry {
  readonly id: number;
  readonly fireAt: number;
  readonly fn: () => void;
}

class FakeClock {
  nowMs = 1_000;
  private nextId = 1;
  readonly timers = new Map<number, FakeTimerEntry>();

  now = (): number => this.nowMs;

  setTimer = (fn: () => void, ms: number): ReturnType<typeof setTimeout> => {
    const id = this.nextId++;
    this.timers.set(id, { id, fireAt: this.nowMs + Math.max(0, ms), fn });
    return id as unknown as ReturnType<typeof setTimeout>;
  };

  clearTimer = (handle: ReturnType<typeof setTimeout>): void => {
    this.timers.delete(handle as unknown as number);
  };

  nextFireAt(): number | undefined {
    let earliest: number | undefined;
    for (const entry of this.timers.values()) {
      if (earliest === undefined || entry.fireAt < earliest) earliest = entry.fireAt;
    }
    return earliest;
  }

  advanceBy(ms: number): number {
    return this.advanceTo(this.nowMs + ms);
  }

  advanceTo(targetMs: number): number {
    let fired = 0;
    while (true) {
      let earliest: FakeTimerEntry | undefined;
      for (const entry of this.timers.values()) {
        if (entry.fireAt <= targetMs && (!earliest || entry.fireAt < earliest.fireAt || (entry.fireAt === earliest.fireAt && entry.id < earliest.id))) {
          earliest = entry;
        }
      }
      if (!earliest) break;
      this.timers.delete(earliest.id);
      this.nowMs = earliest.fireAt;
      fired++;
      earliest.fn();
    }
    if (targetMs > this.nowMs) this.nowMs = targetMs;
    return fired;
  }

  fireNext(): boolean {
    let earliest: FakeTimerEntry | undefined;
    for (const entry of this.timers.values()) {
      if (!earliest || entry.fireAt < earliest.fireAt || (entry.fireAt === earliest.fireAt && entry.id < earliest.id)) {
        earliest = entry;
      }
    }
    if (!earliest) return false;
    this.timers.delete(earliest.id);
    this.nowMs = Math.max(this.nowMs, earliest.fireAt);
    earliest.fn();
    return true;
  }
}

async function flushMicrotasks(turns = 8): Promise<void> {
  for (let i = 0; i < turns; i++) await Promise.resolve();
}

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => { resolve = res; reject = rej; });
  return { promise, resolve, reject };
}

// ---------------------------------------------------------------------------
// 1. Pure predicates, backoff, fallback HTML security & trilingual copy
// ---------------------------------------------------------------------------

test("process-gone predicates recover abnormal renderer/GPU exits and ignore clean-exit and non-GPU child processes", () => {
  for (const reason of ["crashed", "oom", "killed", "abnormal-exit", "launch-failed", "integrity-failure", "memory-eviction", undefined] as const) {
    assert.equal(isRecoverableProcessGoneReason(reason), true, String(reason));
    assert.equal(isRecoverableChildProcessGone("GPU", reason), true, `GPU:${String(reason)}`);
  }
  assert.equal(isRecoverableProcessGoneReason("clean-exit"), false);
  assert.equal(isRecoverableChildProcessGone("GPU", "clean-exit"), false);
  for (const type of ["Utility", "Zygote", "Sandbox helper", "Pepper Plugin", "Unknown", undefined] as const) {
    assert.equal(isRecoverableChildProcessGone(type, "crashed"), false, String(type));
  }

  assert.equal(computeRecoveryBackoffMs(0, 500, 8_000), 500);
  assert.equal(computeRecoveryBackoffMs(1, 500, 8_000), 1_000);
  assert.equal(computeRecoveryBackoffMs(2, 500, 8_000), 2_000);
  assert.equal(computeRecoveryBackoffMs(5, 500, 8_000), 8_000);
  assert.equal(computeRecoveryBackoffMs(50, 500, 8_000), 8_000);
});

test("recovery fallback page is offline, zero-script, XSS-escaped, light/dark-aware, and enforces strict request/URL boundaries", async () => {
  const html = buildRecoveryFallbackHTML({
    title: 'Crash <script>alert("x")</script>',
    body: "Body & 'quotes'",
    reload: "Reload >",
  }, 'zh-Hans"><script>');
  assert.match(html, /<html lang="en">/, "malformed locale falls back safely to en");
  assert.match(html, /Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'; form-action https:\/\/reload\.persona\.invalid; base-uri 'none'"/);
  assert.match(html, /color-scheme:light dark/);
  assert.match(html, /@media\(prefers-color-scheme:dark\)/);
  assert.ok(!html.includes("<script>"), "fallback HTML must never contain unescaped script tags");
  assert.ok(html.includes("&lt;script&gt;alert(&quot;x&quot;)&lt;/script&gt;"));
  assert.ok(html.includes("Body &amp; &#39;quotes&#39;"));
  assert.ok(html.includes(`<form action="${RECOVERY_RELOAD_URL}" method="GET">`));

  const dataURL = encodeRecoveryFallbackDataURL(recoveryFallbackCopy({}), "en");
  assert.ok(dataURL.startsWith("data:text/html;charset=utf-8,"));
  assert.equal(allowFallbackSessionRequest("about:blank", dataURL), true);
  assert.equal(allowFallbackSessionRequest(dataURL, dataURL), true);
  assert.equal(allowFallbackSessionRequest(`${dataURL}x`, dataURL), false);
  assert.equal(allowFallbackSessionRequest(RECOVERY_RELOAD_URL, dataURL), false, "network reload URL is blocked at webRequest layer too");
  assert.equal(allowFallbackSessionRequest("https://hub.example/", dataURL), false);
  assert.equal(allowFallbackSessionRequest("file:///etc/passwd", dataURL), false);

  assert.equal(isFallbackReloadURL("https://reload.persona.invalid/"), true);
  assert.equal(isFallbackReloadURL("https://reload.persona.invalid/?"), true);
  assert.equal(isFallbackReloadURL("https://reload.persona.invalid/other"), false);
  assert.equal(isFallbackReloadURL("https://user:pw@reload.persona.invalid/"), false);
  assert.equal(isFallbackReloadURL("http://reload.persona.invalid/"), false);
  assert.equal(isFallbackReloadURL("https://evil.example/"), false);
  assert.equal(isFallbackReloadURL("not a url"), false);

  const hub = parseHubAddress("https://hub.example/persona/");
  assert.equal(
    sanitizeRecoveryURL("https://hub.example/persona/s/box/chat?view=chat&next_token=1#section", hub.url.href, url => inHub(hub, url)),
    "https://hub.example/persona/s/box/chat?view=chat&next_token=1#section",
  );
  const pairingHref = parsePairingLink("persona://pair?url=https%3A%2F%2Fhub.example%2Fpersona%2F&token=pair-secret", { allowLoopbackHTTP: false })?.initialURL;
  assert.ok(pairingHref?.endsWith("#token=pair-secret"), "a pairing link signs in through the fragment");
  for (const sensitive of [
    pairingHref!,
    "https://hub.example/persona/?token=pair-secret",
    "https://hub.example/persona/s/box?view=chat&TOKEN=upper-secret",
    "https://hub.example/persona/?%74oken=encoded-secret",
    "https://hub.example/persona/?token",
    "https://hub.example/persona/#token=secret",
    "https://hub.example/persona/#foo=1&TOKEN=upper-hash-secret",
    "https://hub.example/persona/#/s/box?token=hash-route-secret",
    "https://hub.example/persona/#%74oken=encoded-hash-secret",
  ]) {
    assert.equal(
      sanitizeRecoveryURL(sensitive, hub.url.href, url => inHub(hub, url)),
      hub.url.href,
      `one-time sign-in token URL must never be replayed during crash recovery: ${sensitive}`,
    );
  }
  assert.equal(
    sanitizeRecoveryURL("https://evil.example/persona/", hub.url.href, url => inHub(hub, url)),
    hub.url.href,
  );
  assert.equal(sanitizeRecoveryURL("", hub.url.href, url => inHub(hub, url)), hub.url.href);

  const jargon = /\b(?:render-process-gone|child-process-gone|GPU|Chromium|Electron|personad|WebContents)\b/i;
  for (const locale of ["en", "zh-Hans", "ja"] as const) {
    const strings = await loadStrings(localesDir, locale);
    const copy = recoveryFallbackCopy(strings);
    for (const key of ["window_recovery_title", "window_recovery_body", "window_recovery_reload"] as const) {
      assert.ok(strings[key]?.trim(), `${locale} missing ${key}`);
      assert.doesNotMatch(strings[key]!, jargon, `${locale}.${key} must stay plain-language`);
    }
    assert.equal(copy.title, strings.window_recovery_title);
    assert.equal(copy.body, strings.window_recovery_body);
    assert.equal(copy.reload, strings.window_recovery_reload);
  }
});

// ---------------------------------------------------------------------------
// 2. Targeted unit tests for all 3 recovery paths and openDesktop()
// ---------------------------------------------------------------------------

test("render-process-gone uses bounded exponential backoff, resets after cooldown, and shows in-window Reload fallback on retry exhaustion", async () => {
  const clock = new FakeClock();
  let usable = true;
  let recoveryOutcome = false;
  const attempts: RecoveryAttemptRequest[] = [];
  const fallbacks: Array<{ trigger: RecoveryTrigger; shouldFocus: boolean }> = [];
  let clearedFallbacks = 0;

  const ctrl = new MainWindowRecoveryController({
    hasWindow: () => true,
    isWindowUsable: () => usable,
    isWindowVisible: () => true,
    performRecovery: async req => {
      attempts.push(req);
      if (recoveryOutcome) usable = true;
      return recoveryOutcome;
    },
    showFallback: (trigger, shouldFocus) => { fallbacks.push({ trigger, shouldFocus }); },
    clearFallback: () => { clearedFallbacks++; },
    now: clock.now,
    setTimer: clock.setTimer,
    clearTimer: clock.clearTimer,
    maxAutoRetries: 3,
    backoffBaseMs: 500,
    backoffMaxMs: 4_000,
    cooldownMs: 30_000,
  });

  // clean-exit must never trigger recovery.
  ctrl.onRenderProcessGone("clean-exit");
  assert.equal(ctrl.phase, "healthy");
  assert.equal(clock.timers.size, 0);

  // Crash burst: 3 failing attempts with 500ms -> 1000ms -> 2000ms backoff, then fallback.
  usable = false;
  ctrl.onRenderProcessGone("crashed");
  assert.equal(ctrl.phase, "backing_off");
  assert.equal(clock.nextFireAt(), 1_500);

  clock.advanceBy(500);
  await flushMicrotasks();
  assert.equal(attempts.length, 1);
  assert.equal(ctrl.phase, "backing_off");
  assert.equal(clock.nextFireAt(), 2_500);

  clock.advanceBy(1_000);
  await flushMicrotasks();
  assert.equal(attempts.length, 2);
  assert.equal(ctrl.phase, "backing_off");
  assert.equal(clock.nextFireAt(), 4_500);

  clock.advanceBy(2_000);
  await flushMicrotasks();
  assert.equal(attempts.length, 3);
  assert.equal(ctrl.phase, "fallback");
  assert.equal(fallbacks.length, 1);
  assert.equal(clock.timers.size, 0, "fallback must stop scheduling automatic retries");

  // Extra crashes while in fallback must not restart auto loops.
  ctrl.onRenderProcessGone("oom");
  ctrl.onChildProcessGone("GPU", "crashed");
  assert.equal(ctrl.phase, "fallback");
  assert.equal(clock.timers.size, 0);
  assert.equal(attempts.length, 3);

  // User clicks Reload on fallback page -> resets budget and succeeds.
  recoveryOutcome = true;
  ctrl.onManualReload();
  await flushMicrotasks();
  assert.equal(attempts.length, 4);
  assert.equal(attempts[3]?.userInitiated, true);
  assert.equal(attempts[3]?.attempt, 1);
  assert.equal(ctrl.phase, "healthy");
  assert.equal(clearedFallbacks, 1);

  // Crash within cooldownMs keeps attempt count (attempt 2, 1000ms backoff) to stop rapid post-load crash loops.
  clock.advanceBy(5_000);
  usable = false;
  ctrl.onRenderProcessGone("crashed");
  assert.equal(ctrl.phase, "backing_off");
  assert.equal(clock.nextFireAt(), clock.nowMs + 1_000);

  // Recover and stay healthy past cooldownMs -> attempts resets to 0 (next crash starts at 500ms).
  clock.advanceBy(1_000);
  await flushMicrotasks();
  assert.equal(ctrl.phase, "healthy");
  assert.equal(ctrl.attempts, 2);
  clock.advanceBy(30_000);
  assert.equal(ctrl.attempts, 0, "surviving cooldown resets backoff counter");

  usable = false;
  ctrl.onChildProcessGone("GPU", "crashed");
  assert.equal(ctrl.phase, "backing_off");
  assert.equal(clock.nextFireAt(), clock.nowMs + 500, "fresh burst after cooldown starts at base backoff");
});

test("openDesktop checks window health before showing and recovers crashed or unusable views instead of showing blank white", async () => {
  const calls: string[] = [];
  const deadWindow = {
    isDestroyed: () => false,
    isMinimized: () => false,
    restore: () => { calls.push("restore"); },
    show: () => { calls.push("show"); },
    focus: () => { calls.push("focus"); },
    usable: () => false,
  };
  openDesktop(deadWindow, async () => { calls.push("recover"); }, async () => { calls.push("setup"); });
  assert.deepEqual(calls, ["recover"], "openDesktop must not show/focus a crashed window where usable() is false");

  calls.length = 0;
  const healthyFlagFalse = {
    isDestroyed: () => false,
    show: () => { calls.push("show"); },
    focus: () => { calls.push("focus"); },
  };
  openDesktop(healthyFlagFalse, async () => { calls.push("recover"); }, async () => { calls.push("setup"); }, () => false);
  assert.deepEqual(calls, ["recover"], "openDesktop must trigger recovery when healthy() returns false");

  calls.length = 0;
  const minimizedHealthy = {
    isDestroyed: () => false,
    isMinimized: () => true,
    restore: () => { calls.push("restore"); },
    show: () => { calls.push("show"); },
    focus: () => { calls.push("focus"); },
    usable: () => true,
  };
  openDesktop(minimizedHealthy, async () => { calls.push("recover"); }, async () => { calls.push("setup"); }, () => true);
  assert.deepEqual(calls, ["restore", "show", "focus"], "healthy minimized window restores, shows, and focuses without reloading");
});

test("powerMonitor wake and unresponsive boundaries preserve healthy pages and drafts while recovering wedged or crashed views", async () => {
  const clock = new FakeClock();
  let usable = true;
  let visible = true;
  let repaints = 0;
  let probes = 0;
  let nextProbe: ReturnType<typeof deferred<HealthProbeOutcome>> | undefined;
  let recoveries = 0;

  const ctrl = new MainWindowRecoveryController({
    hasWindow: () => true,
    isWindowUsable: () => usable,
    isWindowVisible: () => visible,
    repaint: () => { repaints++; },
    probeHealth: () => {
      probes++;
      nextProbe = deferred<HealthProbeOutcome>();
      return nextProbe.promise;
    },
    performRecovery: async () => {
      recoveries++;
      usable = true;
      return true;
    },
    showFallback: () => {},
    now: clock.now,
    setTimer: clock.setTimer,
    clearTimer: clock.clearTimer,
    probeTimeoutMs: 5_000,
    unresponsiveGraceMs: 15_000,
    backoffBaseMs: 500,
  });

  // 1. Healthy visible wake: repaints + probes once; healthy response causes ZERO reload (draft preserved).
  ctrl.onPowerWake("resume");
  ctrl.onPowerWake("unlock-screen"); // coalesced while probe is in flight
  assert.equal(repaints, 2);
  assert.equal(probes, 1, "overlapping resume + unlock-screen coalesce to one read-only probe");
  nextProbe!.resolve("healthy");
  await flushMicrotasks();
  assert.equal(recoveries, 0, "healthy wake must never reload the page");
  assert.equal(ctrl.phase, "healthy");

  // 2. Healthy hidden wake (in tray): defers probe until window is shown (avoids background-throttling false positives).
  visible = false;
  ctrl.onPowerWake("resume");
  assert.equal(probes, 1, "hidden wake must not run a probe while hidden in tray");
  assert.equal(ctrl.pendingVisibilityProbe, true);
  assert.equal(recoveries, 0);

  visible = true;
  ctrl.onWindowShown();
  assert.equal(probes, 2, "showing the window runs the deferred wake probe");
  assert.equal(ctrl.pendingVisibilityProbe, false);
  // Simulate frozen/zombie renderer: probe times out after 5s -> triggers bounded recovery.
  clock.advanceBy(5_000);
  await flushMicrotasks();
  assert.equal(ctrl.phase, "backing_off");
  clock.advanceBy(500);
  await flushMicrotasks();
  assert.equal(recoveries, 1, "timed-out wake probe must recover the frozen renderer");
  assert.equal(ctrl.phase, "healthy");

  // 3. Transient unresponsive -> responsive within grace window: ZERO reload!
  ctrl.onUnresponsive();
  assert.equal(ctrl.hasPendingUnresponsiveTimer, true);
  clock.advanceBy(10_000);
  ctrl.onResponsive();
  assert.equal(ctrl.hasPendingUnresponsiveTimer, false);
  clock.advanceBy(10_000);
  await flushMicrotasks();
  assert.equal(recoveries, 1, "transient unresponsive that recovers before grace expiry must not reload");

  // 4. Sustained unresponsive past grace window -> triggers bounded recovery.
  ctrl.onUnresponsive();
  clock.advanceBy(15_000);
  await flushMicrotasks();
  assert.equal(ctrl.phase, "backing_off");
  clock.advanceBy(1_000);
  await flushMicrotasks();
  assert.equal(recoveries, 2, "sustained unresponsive must recover via bounded pipeline");
  assert.equal(ctrl.phase, "healthy");
});

test("recovery controller fires onRecoveryHealthy only after healthy, guards late did-finish-load, and bounds fallback view crashes", async () => {
  const clock = new FakeClock();
  let usable = false;
  let recoveryOutcome = true;
  let showFallbackCalls = 0;
  let unavailableCalls = 0;
  const clearArgs: Array<boolean | undefined> = [];
  const healthyHookPhases: string[] = [];
  let pendingLink: string | undefined = "persona://open/s/auto";
  const deliveredLinks: string[] = [];

  const ctrl = new MainWindowRecoveryController({
    hasWindow: () => true,
    isWindowUsable: () => usable,
    isWindowVisible: () => true,
    performRecovery: async () => {
      if (recoveryOutcome) usable = true;
      return recoveryOutcome;
    },
    onRecoveryHealthy: () => {
      healthyHookPhases.push(ctrl.phase);
      if (pendingLink && ctrl.phase === "healthy") {
        deliveredLinks.push(pendingLink);
        pendingLink = undefined;
      }
    },
    showFallback: () => { showFallbackCalls++; },
    clearFallback: restoreForeground => { clearArgs.push(restoreForeground); },
    onFallbackUnavailable: () => { unavailableCalls++; },
    now: clock.now,
    setTimer: clock.setTimer,
    clearTimer: clock.clearTimer,
    maxAutoRetries: 1,
    maxFallbackRebuilds: DEFAULT_MAX_FALLBACK_REBUILDS,
    backoffBaseMs: 500,
  });

  // 1. Auto recovery (focusAfter = false) fires onRecoveryHealthy AFTER phase becomes "healthy".
  ctrl.onRenderProcessGone("crashed");
  clock.advanceBy(500);
  await flushMicrotasks();
  assert.deepEqual(healthyHookPhases, ["healthy"]);
  assert.deepEqual(deliveredLinks, ["persona://open/s/auto"]);

  // 2. Manual recovery (focusAfter = true) also fires onRecoveryHealthy AFTER phase becomes "healthy".
  usable = false;
  pendingLink = "persona://open/s/manual";
  ctrl.onUserActivate();
  await flushMicrotasks();
  assert.deepEqual(healthyHookPhases, ["healthy", "healthy"]);
  assert.deepEqual(deliveredLinks, ["persona://open/s/auto", "persona://open/s/manual"]);

  // 3. Enter fallback, verify crashed late did-finish-load is ignored, and fallback crash rebuilds once then escalates.
  usable = false;
  recoveryOutcome = false;
  ctrl.onRenderProcessGone("oom");
  await flushMicrotasks();
  assert.equal(ctrl.phase, "fallback");
  assert.equal(showFallbackCalls, 1);

  const clearsBeforeLateLoad = clearArgs.length;
  ctrl.onLoadSucceeded();
  assert.equal(ctrl.phase, "fallback", "unusable view must not clear fallback via late did-finish-load");
  assert.equal(clearArgs.length, clearsBeforeLateLoad);

  ctrl.onFallbackRenderProcessGone();
  assert.equal(ctrl.phase, "fallback");
  assert.equal(ctrl.fallbackRebuilds, 1);
  assert.equal(showFallbackCalls, 2, "first fallback crash performs one bounded rebuild");
  assert.equal(unavailableCalls, 0);

  ctrl.onFallbackRenderProcessGone();
  ctrl.onFallbackRenderProcessGone();
  assert.equal(showFallbackCalls, 2, "subsequent fallback crashes must not loop");
  assert.equal(unavailableCalls, 1, "exhausting fallback rebuilds escalates once");

  // 4. Genuine late did-finish-load on a usable view clears fallback with restoreForeground = true.
  usable = true;
  pendingLink = "persona://open/s/late";
  ctrl.onLoadSucceeded();
  assert.equal(ctrl.phase, "healthy");
  assert.equal(ctrl.fallbackRebuilds, 0);
  assert.equal(clearArgs.at(-1), true);
  assert.equal(deliveredLinks.at(-1), "persona://open/s/late");
});

// ---------------------------------------------------------------------------
// 3. Bounded deterministic seeded FSM interleaving model test (REVIEW.md:56-61)
// ---------------------------------------------------------------------------

test("bounded seeded recovery FSM model: 300 seeds x 60 interleaved steps preserve all invariants with non-vacuity branch coverage", async () => {
  const MAX_AUTO_RETRIES = 3;
  const MAX_FALLBACK_REBUILDS = DEFAULT_MAX_FALLBACK_REBUILDS;
  const coverage = {
    abnormalRenderGone: 0,
    cleanExitIgnored: 0,
    gpuChildGone: 0,
    nonGpuChildIgnored: 0,
    backoffFired: 0,
    recoverySucceeded: 0,
    recoveryFailed: 0,
    recoveryHealthyDelivered: 0,
    crashDuringRecovery: 0,
    staleRecoverySettled: 0,
    enteredFallback: 0,
    fallbackRebuilt: 0,
    fallbackEscalated: 0,
    lateLoadRestoredForeground: 0,
    unusableLoadIgnored: 0,
    manualReloadFromFallback: 0,
    activateUnhealthy: 0,
    activateHealthy: 0,
    activateCoalescedInFlight: 0,
    wakeUnusable: 0,
    windowShownUnusable: 0,
    wakeHealthyNoReload: 0,
    wakeHiddenDeferred: 0,
    wakeProbeUnhealthy: 0,
    wakeProbeTimedOut: 0,
    unresponsiveRecovered: 0,
    unresponsiveEscalated: 0,
    cooldownReset: 0,
    hubReset: 0,
    quittingBlocked: 0,
  };

  for (let seed = 1; seed <= 300; seed++) {
    const next = seeded(seed + 50_075);
    const clock = new FakeClock();
    let hasWindow = true;
    let usable = true;
    let visible = true;
    let loading = false;
    let quitting = false;
    let foregroundVisible = true;
    let pendingDeepLink: string | undefined;
    let hubGen = 1;
    let activeRecoveriesInGen = 0;
    let recoveryStarts = 0;
    let recoveryStartsAfterQuit = 0;
    let fallbacksAfterQuit = 0;
    let unavailableAfterQuit = 0;
    let probesAfterQuit = 0;
    let showAndFocusCount = 0;
    let burstAutoAttempts = 0;
    const violations: string[] = [];

    interface PendingRecoveryEntry {
      readonly gen: number;
      readonly req: RecoveryAttemptRequest;
      readonly gate: ReturnType<typeof deferred<boolean>>;
      settled: boolean;
    }
    interface PendingProbeEntry {
      readonly gen: number;
      readonly gate: ReturnType<typeof deferred<HealthProbeOutcome>>;
      settled: boolean;
    }
    const pendingRecoveries: PendingRecoveryEntry[] = [];
    const pendingProbes: PendingProbeEntry[] = [];

    const ctrl = new MainWindowRecoveryController({
      hasWindow: () => hasWindow,
      isWindowUsable: () => usable,
      isWindowVisible: () => visible,
      isWindowLoading: () => loading,
      showAndFocus: () => { showAndFocusCount++; },
      onRecoveryHealthy: () => {
        if (ctrl.phase !== "healthy") violations.push(`onRecoveryHealthy invoked in phase=${ctrl.phase}`);
        if (pendingDeepLink) {
          pendingDeepLink = undefined;
          coverage.recoveryHealthyDelivered++;
        }
      },
      repaint: () => {},
      probeHealth: () => {
        if (quitting) probesAfterQuit++;
        const gate = deferred<HealthProbeOutcome>();
        pendingProbes.push({ gen: hubGen, gate, settled: false });
        return gate.promise;
      },
      performRecovery: req => {
        if (quitting) recoveryStartsAfterQuit++;
        recoveryStarts++;
        const myGen = hubGen;
        activeRecoveriesInGen++;
        if (activeRecoveriesInGen > 1) {
          violations.push(`re-entrant concurrent recovery in gen=${myGen} (active=${activeRecoveriesInGen})`);
        }
        if (req.userInitiated) burstAutoAttempts = 1;
        else burstAutoAttempts++;
        if (burstAutoAttempts > MAX_AUTO_RETRIES) {
          violations.push(`auto retries exceeded cap (${burstAutoAttempts} > ${MAX_AUTO_RETRIES})`);
        }
        const gate = deferred<boolean>();
        pendingRecoveries.push({ gen: myGen, req, gate, settled: false });
        return gate.promise.finally(() => {
          if (myGen === hubGen) activeRecoveriesInGen--;
        });
      },
      showFallback: () => {
        if (quitting) fallbacksAfterQuit++;
        foregroundVisible = false;
        coverage.enteredFallback++;
      },
      clearFallback: restoreForeground => {
        if (restoreForeground !== false && usable && !quitting) foregroundVisible = true;
      },
      onFallbackUnavailable: () => {
        if (quitting) unavailableAfterQuit++;
        coverage.fallbackEscalated++;
      },
      now: clock.now,
      setTimer: clock.setTimer,
      clearTimer: clock.clearTimer,
      maxAutoRetries: MAX_AUTO_RETRIES,
      maxFallbackRebuilds: MAX_FALLBACK_REBUILDS,
      backoffBaseMs: 500,
      backoffMaxMs: 4_000,
      cooldownMs: 30_000,
      probeTimeoutMs: 5_000,
      unresponsiveGraceMs: 15_000,
    });

    const assertInvariants = (stepLabel: string) => {
      assert.deepEqual(violations, [], `seed=${seed} ${stepLabel}: invariant violations`);
      assert.ok(activeRecoveriesInGen <= 1, `seed=${seed} ${stepLabel}: concurrent recoveries (${activeRecoveriesInGen})`);
      assert.equal(ctrl.inFlight, ctrl.phase === "recovering", `seed=${seed} ${stepLabel}: inFlight drifted from phase`);
      assert.ok(ctrl.attempts >= 0 && ctrl.attempts <= MAX_AUTO_RETRIES, `seed=${seed} ${stepLabel}: attempts out of bounds (${ctrl.attempts})`);
      assert.ok(ctrl.fallbackRebuilds >= 0 && ctrl.fallbackRebuilds <= MAX_FALLBACK_REBUILDS, `seed=${seed} ${stepLabel}: fallbackRebuilds out of bounds (${ctrl.fallbackRebuilds})`);
      if (ctrl.phase === "healthy" && usable && !quitting) {
        assert.equal(foregroundVisible, true, `seed=${seed} ${stepLabel}: healthy usable view left hidden after fallback`);
      }
      if (quitting) {
        assert.equal(ctrl.phase, "quitting", `seed=${seed} ${stepLabel}: exited quitting phase`);
        assert.equal(clock.timers.size, 0, `seed=${seed} ${stepLabel}: leaked timers after quit`);
        assert.equal(recoveryStartsAfterQuit, 0, `seed=${seed} ${stepLabel}: started recovery after quit`);
        assert.equal(fallbacksAfterQuit, 0, `seed=${seed} ${stepLabel}: showed fallback after quit`);
        assert.equal(unavailableAfterQuit, 0, `seed=${seed} ${stepLabel}: escalated fallback after quit`);
        assert.equal(probesAfterQuit, 0, `seed=${seed} ${stepLabel}: started probe after quit`);
      }
    };

    for (let step = 0; step < 60; step++) {
      const action = next(17);
      const label = `step=${step} action=${action}`;

      if (quitting) {
        // Post-quit fuzzing: verify every event is strictly ignored once quitting.
        coverage.quittingBlocked++;
        switch (action % 7) {
          case 0: ctrl.onRenderProcessGone("crashed"); break;
          case 1: ctrl.onChildProcessGone("GPU", "crashed"); break;
          case 2: ctrl.onUserActivate(); break;
          case 3: ctrl.onManualReload(); break;
          case 4: ctrl.onPowerWake("resume"); break;
          case 5: ctrl.onUnresponsive(); break;
          case 6: ctrl.onFallbackRenderProcessGone(); break;
        }
        assertInvariants(label);
        continue;
      }

      switch (action) {
        case 0: {
          // Abnormal render-process-gone (main view, or mounted fallback view while in fallback)
          const reasons = ["crashed", "oom", "killed", "abnormal-exit"] as const;
          if (ctrl.phase === "fallback" && next(2) === 0) {
            const beforeRebuilds = ctrl.fallbackRebuilds;
            ctrl.onFallbackRenderProcessGone();
            if (ctrl.fallbackRebuilds > beforeRebuilds) coverage.fallbackRebuilt++;
            break;
          }
          usable = false;
          if (ctrl.phase === "recovering") coverage.crashDuringRecovery++;
          coverage.abnormalRenderGone++;
          ctrl.onRenderProcessGone(reasons[next(reasons.length)]);
          break;
        }
        case 1: {
          // clean-exit must be a complete no-op
          const beforePhase = ctrl.phase;
          const beforeStarts = recoveryStarts;
          const beforeTimers = clock.timers.size;
          coverage.cleanExitIgnored++;
          ctrl.onRenderProcessGone("clean-exit");
          assert.equal(ctrl.phase, beforePhase, `seed=${seed} ${label}: clean-exit changed phase`);
          assert.equal(recoveryStarts, beforeStarts, `seed=${seed} ${label}: clean-exit started recovery`);
          assert.equal(clock.timers.size, beforeTimers, `seed=${seed} ${label}: clean-exit armed a timer`);
          break;
        }
        case 2: {
          // child-process-gone: GPU abnormal vs GPU clean-exit / Utility
          const variant = next(3);
          if (variant === 0) {
            if (ctrl.phase === "recovering") coverage.crashDuringRecovery++;
            coverage.gpuChildGone++;
            ctrl.onChildProcessGone("GPU", "crashed");
          } else {
            const beforePhase = ctrl.phase;
            const beforeStarts = recoveryStarts;
            coverage.nonGpuChildIgnored++;
            ctrl.onChildProcessGone(variant === 1 ? "GPU" : "Utility", variant === 1 ? "clean-exit" : "crashed");
            assert.equal(ctrl.phase, beforePhase, `seed=${seed} ${label}: ignored child-process-gone changed phase`);
            assert.equal(recoveryStarts, beforeStarts, `seed=${seed} ${label}: ignored child-process-gone started recovery`);
          }
          break;
        }
        case 3:
        case 4: {
          // Advance earliest timer (backoff / cooldown / probe timeout / unresponsive grace)
          const prevPhase = ctrl.phase;
          const wasProbing = ctrl.probing;
          const wasUnresponsive = ctrl.hasPendingUnresponsiveTimer;
          const prevAttempts = ctrl.attempts;
          if (clock.fireNext()) {
            await flushMicrotasks();
            const nextPhase = ctrl.phase;
            if (prevPhase === "backing_off" && nextPhase === "recovering") coverage.backoffFired++;
            if (wasProbing && !ctrl.probing && nextPhase !== "healthy") coverage.wakeProbeTimedOut++;
            if (wasUnresponsive && !ctrl.hasPendingUnresponsiveTimer && nextPhase !== "healthy") coverage.unresponsiveEscalated++;
            if (prevAttempts > 0 && ctrl.attempts === 0 && nextPhase === "healthy") {
              coverage.cooldownReset++;
              burstAutoAttempts = 0;
            }
          }
          break;
        }
        case 5:
        case 6: {
          // Settle any pending recovery (including stale pre-hub-reset recoveries!)
          const open = pendingRecoveries.filter(p => !p.settled);
          if (open.length > 0) {
            const picked = open[next(open.length)]!;
            picked.settled = true;
            const isStale = picked.gen !== hubGen;
            const beforePhase = ctrl.phase;
            const beforeAttempts = ctrl.attempts;
            const ok = next(2) === 0;
            if (!isStale) usable = ok;
            picked.gate.resolve(ok);
            await flushMicrotasks();
            if (isStale) {
              coverage.staleRecoverySettled++;
              assert.equal(ctrl.phase, beforePhase, `seed=${seed} ${label}: stale recovery clobbered phase`);
              assert.equal(ctrl.attempts, beforeAttempts, `seed=${seed} ${label}: stale recovery clobbered attempts`);
            } else if (ok && ctrl.phase === "healthy") {
              coverage.recoverySucceeded++;
            } else {
              coverage.recoveryFailed++;
            }
          }
          break;
        }
        case 7: {
          // did-finish-load (onLoadSucceeded): usable recovers foreground; unusable must be ignored.
          const beforePhase = ctrl.phase;
          if (ctrl.phase !== "recovering" && !usable && next(2) === 0) {
            ctrl.onLoadSucceeded();
            coverage.unusableLoadIgnored++;
            assert.equal(ctrl.phase, beforePhase, `seed=${seed} ${label}: unusable onLoadSucceeded changed phase`);
          } else if (ctrl.phase !== "recovering") {
            const wasFallback = ctrl.phase === "fallback";
            usable = true;
            ctrl.onLoadSucceeded();
            assert.equal(ctrl.phase, "healthy", `seed=${seed} ${label}: onLoadSucceeded must return to healthy`);
            assert.equal(ctrl.hasPendingBackoff, false, `seed=${seed} ${label}: onLoadSucceeded must clear backoff`);
            assert.equal(ctrl.hasPendingUnresponsiveTimer, false, `seed=${seed} ${label}: onLoadSucceeded must clear unresponsive timer`);
            assert.equal(ctrl.isFallbackActive, false, `seed=${seed} ${label}: onLoadSucceeded must clear fallback`);
            assert.equal(ctrl.pendingVisibilityProbe, false, `seed=${seed} ${label}: onLoadSucceeded must clear deferred probe`);
            if (wasFallback) {
              coverage.lateLoadRestoredForeground++;
              assert.equal(foregroundVisible, true, `seed=${seed} ${label}: late onLoadSucceeded must restore foreground visibility`);
            }
          } else {
            ctrl.onLoadSucceeded();
          }
          break;
        }
        case 8: {
          // Manual Reload button click
          if (ctrl.phase === "fallback") coverage.manualReloadFromFallback++;
          if (ctrl.phase === "recovering") coverage.activateCoalescedInFlight++;
          const beforePhase = ctrl.phase;
          ctrl.onManualReload();
          await flushMicrotasks();
          if (beforePhase === "fallback") {
            assert.equal(ctrl.phase, "recovering", `seed=${seed} ${label}: manual reload from fallback must enter recovering`);
          }
          break;
        }
        case 9: {
          // Tray openDesktop / second-instance / deep-link activation
          const beforeFocus = showAndFocusCount;
          const beforeStarts = recoveryStarts;
          const wasHealthyUsable = ctrl.phase === "healthy" && hasWindow && usable;
          const wasRecovering = ctrl.phase === "recovering";
          if (!wasHealthyUsable && next(2) === 0) pendingDeepLink = "persona://open/s/queued";
          ctrl.onUserActivate();
          await flushMicrotasks();
          if (wasHealthyUsable) {
            coverage.activateHealthy++;
            assert.equal(showAndFocusCount, beforeFocus + 1, `seed=${seed} ${label}: healthy activate must show & focus`);
            assert.equal(recoveryStarts, beforeStarts, `seed=${seed} ${label}: healthy activate must not reload`);
          } else if (wasRecovering) {
            coverage.activateCoalescedInFlight++;
            assert.equal(recoveryStarts, beforeStarts, `seed=${seed} ${label}: activate during recovering must coalesce`);
          } else {
            coverage.activateUnhealthy++;
            assert.equal(ctrl.phase, "recovering", `seed=${seed} ${label}: activating unhealthy window must start recovery`);
            assert.equal(showAndFocusCount, beforeFocus, `seed=${seed} ${label}: activating unhealthy window must not blindly show dead window`);
          }
          break;
        }
        case 10: {
          // powerMonitor resume / unlock-screen
          const kind = next(2) === 0 ? "resume" : "unlock-screen";
          const beforeStarts = recoveryStarts;
          const wasHealthyUsable = ctrl.phase === "healthy" && hasWindow && usable;
          const wasHidden = !visible;
          const wasHealthyUnusable = ctrl.phase === "healthy" && hasWindow && !usable;
          ctrl.onPowerWake(kind);
          if (wasHealthyUnusable) coverage.wakeUnusable++;
          if (wasHealthyUsable && wasHidden) coverage.wakeHiddenDeferred++;
          if (wasHealthyUsable) {
            assert.equal(recoveryStarts, beforeStarts, `seed=${seed} ${label}: healthy wake must never reload synchronously`);
          }
          break;
        }
        case 11: {
          // Settle any pending health probe
          const open = pendingProbes.filter(p => !p.settled);
          if (open.length > 0) {
            const picked = open[next(open.length)]!;
            picked.settled = true;
            const beforeStarts = recoveryStarts;
            const outcomePick = next(3);
            if (outcomePick === 0) {
              picked.gate.resolve("healthy");
              await flushMicrotasks();
              coverage.wakeHealthyNoReload++;
              assert.equal(recoveryStarts, beforeStarts, `seed=${seed} ${label}: healthy probe must never reload`);
            } else if (outcomePick === 1) {
              picked.gate.resolve("unhealthy");
              await flushMicrotasks();
              coverage.wakeProbeUnhealthy++;
            } else {
              picked.gate.reject(new Error("renderer IPC disconnected"));
              await flushMicrotasks();
              coverage.wakeProbeUnhealthy++;
            }
          }
          break;
        }
        case 12: {
          // unresponsive / responsive
          if (next(2) === 0) {
            loading = false;
            ctrl.onUnresponsive();
          } else {
            const hadTimer = ctrl.hasPendingUnresponsiveTimer;
            ctrl.onResponsive();
            if (hadTimer && !ctrl.hasPendingUnresponsiveTimer) coverage.unresponsiveRecovered++;
          }
          break;
        }
        case 13: {
          // Toggle visibility or hub reset
          if (next(3) === 0) {
            coverage.hubReset++;
            hubGen++;
            activeRecoveriesInGen = 0;
            usable = true;
            foregroundVisible = true;
            burstAutoAttempts = 0;
            ctrl.resetForHubChange();
            assert.equal(ctrl.phase, "healthy");
            assert.equal(ctrl.attempts, 0);
          } else {
            visible = !visible;
            if (visible) {
              const wasHealthyUnusable = ctrl.phase === "healthy" && hasWindow && !usable;
              ctrl.onWindowShown();
              if (wasHealthyUnusable) coverage.windowShownUnusable++;
            }
          }
          break;
        }
        case 14: {
          // Silent renderer death (e.g. webContents.isCrashed() during suspend before an event arrives)
          usable = false;
          break;
        }
        case 15: {
          // Occasional app quit (~1.25% per step so seeds explore long interleavings and quit paths)
          if (next(5) === 0) {
            quitting = true;
            ctrl.markQuitting();
            for (const entry of pendingRecoveries) {
              if (!entry.settled) { entry.settled = true; entry.gate.resolve(false); }
            }
            for (const entry of pendingProbes) {
              if (!entry.settled) { entry.settled = true; entry.gate.resolve("unhealthy"); }
            }
            await flushMicrotasks();
          }
          break;
        }
        case 16: {
          // Isolated fallback view renderer crash: bounded rebuild in fallback, then escalate; no-op outside fallback.
          const beforePhase = ctrl.phase;
          const hits = beforePhase === "fallback" && next(2) === 0 ? 2 : 1;
          for (let i = 0; i < hits; i++) {
            const beforeRebuilds = ctrl.fallbackRebuilds;
            ctrl.onFallbackRenderProcessGone();
            if (beforePhase === "fallback" && ctrl.fallbackRebuilds > beforeRebuilds) {
              coverage.fallbackRebuilt++;
            }
          }
          if (beforePhase !== "fallback") {
            assert.equal(ctrl.phase, beforePhase, `seed=${seed} ${label}: fallback crash outside fallback changed phase`);
          }
          break;
        }
      }

      assertInvariants(label);
    }

    // Quiescent cleanup: markQuitting must leave zero armed timers.
    quitting = true;
    ctrl.markQuitting();
    for (const entry of pendingRecoveries) {
      if (!entry.settled) { entry.settled = true; entry.gate.resolve(false); }
    }
    for (const entry of pendingProbes) {
      if (!entry.settled) { entry.settled = true; entry.gate.resolve("healthy"); }
    }
    await flushMicrotasks();
    assertInvariants("final-quit");
  }

  // Non-vacuity coverage assertions (REVIEW.md:56-61): every critical state-machine branch must be hit.
  for (const [branch, hits] of Object.entries(coverage)) {
    assert.ok(hits > 0, `non-vacuity violation: expected branch ${branch} > 0, got ${JSON.stringify(coverage)}`);
  }
});

// ---------------------------------------------------------------------------
// 4. Real main.ts integration tests (Worker harness running dist-test/src/main.js)
// ---------------------------------------------------------------------------

interface RecoveryMainResult {
  readonly loadCounts: Record<string, number>;
  readonly liveHubViews: ReadonlyArray<{ readonly url: string; readonly partition: string | undefined; readonly visible: boolean; readonly boundsCalls: number }>;
  readonly fallbackViewsCount: number;
  readonly fallbackLiveCount: number;
  readonly fallbackWebPrefs?: Record<string, unknown>;
  readonly fallbackBlockedExternal?: boolean;
  readonly setupWindowsTotalCount: number;
  readonly setupWindowsLiveCount: number;
  readonly sentNotifications: ReadonlyArray<string>;
  readonly hostVisible: boolean;
  readonly themeListeners: number;
  readonly invalidateCalls: number;
  readonly executeJsCalls: number;
  readonly quitCalls: number;
  readonly focusCalls: number;
}

const MAIN_RECOVERY_HARNESS = `
import { EventEmitter } from "node:events";
import { registerHooks } from "node:module";
import { join } from "node:path";
import { parentPort, workerData } from "node:worker_threads";

const { userData, localesDir, mainUrl, scenario } = workerData;
const HUB_A = "https://hub-a.example.test/";
const HUB_B = "https://hub-b.example.test/";

const state = {
  startupErrors: [],
  hosts: [],
  views: [],
  setupWindows: [],
  trays: [],
  sessions: new Map(),
  loadCounts: new Map(),
  loadBehavior: new Map(),
  nextContentsId: 1,
  invalidateCalls: 0,
  executeJsCalls: 0,
  executeJsMode: "healthy",
  quitCalls: 0,
  focusCalls: 0,
  sentNotifications: [],
  fallbackBeforeRequest: null,
  fallbackWebPrefs: undefined,
};

async function waitFor(predicate, label, timeoutMs = 8000) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    if (state.startupErrors.length) throw new Error("Startup error: " + state.startupErrors.join(" | "));
    const value = predicate();
    if (value) return value;
    await new Promise(resolve => setTimeout(resolve, 15));
  }
  throw new Error("Timed out waiting for: " + label);
}

function makeSession(partition) {
  const key = partition || "__default__";
  if (state.sessions.has(key)) return state.sessions.get(key);
  const ses = {
    partition: key,
    webRequest: {
      onBeforeRequest(listener) {
        if (key === "${RECOVERY_FALLBACK_PARTITION}") state.fallbackBeforeRequest = listener;
      },
      onErrorOccurred() {},
    },
    setCertificateVerifyProc() {},
    setPermissionRequestHandler() {},
    setPermissionCheckHandler() {},
    setDisplayMediaRequestHandler() {},
    async closeAllConnections() {},
  };
  state.sessions.set(key, ses);
  return ses;
}

class FakeWebContents extends EventEmitter {
  constructor(partition) {
    super();
    this.id = state.nextContentsId++;
    this.partition = partition;
    this.session = makeSession(partition);
    this._url = "";
    this._destroyed = false;
    this._loading = false;
    this._crashed = false;
    this._zoom = 1;
    this._bgThrottling = true;
    const self = this;
    this.mainFrame = { detached: false, parent: null, get url() { return self._url; } };
    const ipc = new EventEmitter();
    ipc._handlers = new Map();
    ipc.handle = (channel, fn) => ipc._handlers.set(channel, fn);
    ipc.removeHandler = channel => ipc._handlers.delete(channel);
    this.ipc = ipc;
  }
  isDestroyed() { return this._destroyed; }
  isLoadingMainFrame() { return this._loading; }
  isCrashed() { return this._crashed; }
  getURL() { return this._url; }
  setWindowOpenHandler() {}
  setZoomFactor(factor) { this._zoom = factor; }
  getZoomFactor() { return this._zoom; }
  getBackgroundThrottling() { return this._bgThrottling; }
  setBackgroundThrottling(value) { this._bgThrottling = Boolean(value); }
  invalidate() { state.invalidateCalls++; }
  async executeJavaScript() {
    state.executeJsCalls++;
    if (state.executeJsMode === "reject") throw new Error("renderer disconnected");
    if (state.executeJsMode === "false") return false;
    return true;
  }
  send(channel, ...args) {
    if (channel === "desktop:notification-open") state.sentNotifications.push(String(args[0]));
  }
  focus() { state.focusCalls++; }
  openDevTools() {}
  async loadURL(url) {
    const key = url.startsWith("data:text/html") ? "data:fallback" : url;
    const count = (state.loadCounts.get(key) ?? 0) + 1;
    state.loadCounts.set(key, count);
    this._loading = true;
    try {
      const handler = state.loadBehavior.get(key);
      if (typeof handler === "function") await handler(count, this);
      if (this._destroyed) throw new Error("ERR_ABORTED");
      this._url = url;
      this._crashed = false;
      this.emit("did-finish-load");
    } finally {
      this._loading = false;
    }
  }
  close() {
    if (this._destroyed) return;
    this._destroyed = true;
    this.emit("destroyed");
  }
}

class FakeBaseWindow extends EventEmitter {
  constructor() {
    super();
    this._destroyed = false;
    this._visible = false;
    this._minimized = false;
    this._maximized = false;
    this._fullScreen = false;
    this._focused = false;
    this._bounds = { x: 0, y: 0, width: 1200, height: 800 };
    this._children = new Set();
    this.contentView = {
      addChildView: view => this._children.add(view),
      removeChildView: view => this._children.delete(view),
    };
    state.hosts.push(this);
  }
  static getAllWindows() { return state.hosts.filter(h => !h._destroyed); }
  isDestroyed() { return this._destroyed; }
  isVisible() { return !this._destroyed && this._visible; }
  isMinimized() { return this._minimized; }
  isMaximized() { return this._maximized; }
  isFullScreen() { return this._fullScreen; }
  isFocused() { return this._focused; }
  show() { if (!this._destroyed) { this._visible = true; this.emit("show"); } }
  showInactive() { if (!this._destroyed) this._visible = true; }
  hide() { this._visible = false; }
  focus() { if (!this._destroyed) { this._focused = true; state.focusCalls++; } }
  restore() { this._minimized = false; }
  maximize() { this._maximized = true; this.emit("maximize"); }
  getContentSize() { return [this._bounds.width, this._bounds.height]; }
  getBounds() { return { ...this._bounds }; }
  getNormalBounds() { return { ...this._bounds }; }
  setBackgroundColor() {}
  setVibrancy() {}
  setOverlayIcon() {}
  flashFrame() {}
  close() {
    if (this._destroyed) return;
    const event = { defaultPrevented: false, preventDefault() { this.defaultPrevented = true; } };
    this.emit("close", event);
    if (!event.defaultPrevented) this.destroy();
  }
  destroy() {
    if (this._destroyed) return;
    this._destroyed = true;
    this._visible = false;
    this.emit("closed");
  }
}

class FakeWebContentsView {
  constructor(opts = {}) {
    this.partition = opts.webPreferences?.partition;
    this.webPrefs = opts.webPreferences;
    if (this.partition === "${RECOVERY_FALLBACK_PARTITION}") {
      state.fallbackWebPrefs = opts.webPreferences;
    }
    this.webContents = new FakeWebContents(this.partition);
    this._visible = true;
    this._boundsCalls = 0;
    state.views.push(this);
  }
  setBackgroundColor() {}
  setVisible(value) { this._visible = Boolean(value); }
  getVisible() { return this._visible; }
  setBounds() { this._boundsCalls++; }
}

class FakeBrowserWindow extends EventEmitter {
  constructor(opts = {}) {
    super();
    this._destroyed = false;
    this._visible = Boolean(opts.show);
    this.webContents = new FakeWebContents(opts.webPreferences?.partition);
    state.setupWindows.push(this);
  }
  isDestroyed() { return this._destroyed; }
  isVisible() { return !this._destroyed && this._visible; }
  isMinimized() { return false; }
  isFocused() { return false; }
  setMenu() {}
  show() { if (!this._destroyed) this._visible = true; }
  focus() {}
  restore() {}
  async loadURL(url) { this.webContents._url = url; this.emit("ready-to-show"); }
  close() { this.destroy(); }
  destroy() {
    if (this._destroyed) return;
    this._destroyed = true;
    this._visible = false;
    this.webContents.close();
    this.emit("closed");
  }
}

const app = new EventEmitter();
app.name = "Persona";
app.isPackaged = false;
app.requestSingleInstanceLock = () => true;
app.getPath = name => name === "userData" ? userData : join(userData, name);
app.getAppPath = () => userData;
app.getLocale = () => "en-US";
app.getVersion = () => "0.1.0";
app.isDefaultProtocolClient = () => true;
app.setAsDefaultProtocolClient = () => true;
app.setAboutPanelOptions = () => {};
app.setBadgeCount = () => true;
app.whenReady = () => Promise.resolve();
app.quit = () => {
  state.quitCalls++;
  const event = { defaultPrevented: false, preventDefault() { this.defaultPrevented = true; } };
  app.emit("before-quit", event);
  if (!event.defaultPrevented) {
    for (const w of state.setupWindows) if (!w.isDestroyed()) w.destroy();
    for (const h of state.hosts) if (!h.isDestroyed()) h.destroy();
  }
};
app.dock = { setBadge() {}, bounce() { return 1; }, cancelBounce() {} };

const nativeTheme = new EventEmitter();
nativeTheme.shouldUseDarkColors = false;
nativeTheme.themeSource = "system";

const powerMonitor = Object.assign(new EventEmitter(), { getSystemIdleTime: () => 0 });

const electronStub = {
  app,
  autoUpdater: new EventEmitter(),
  BaseWindow: FakeBaseWindow,
  BrowserWindow: FakeBrowserWindow,
  WebContentsView: FakeWebContentsView,
  ipcMain: { handle() {}, removeHandler() {}, on() {}, removeListener() {} },
  Menu: { buildFromTemplate: t => t, setApplicationMenu() {}, getApplicationMenu: () => null },
  Tray: class FakeTray extends EventEmitter {
    constructor() { super(); state.trays.push(this); }
    isDestroyed() { return false; }
    setToolTip() {}
    setContextMenu() {}
  },
  nativeTheme,
  nativeImage: { createFromPath: () => ({ isEmpty: () => true, resize: () => ({}) }), createFromBuffer: () => ({}) },
  net: { isOnline: () => true, fetch: async () => new Response("") },
  protocol: { registerSchemesAsPrivileged() {}, handle() {} },
  screen: { getAllDisplays: () => [{ workArea: { x: 0, y: 0, width: 1440, height: 900 } }], getPrimaryDisplay: () => ({ id: 1 }) },
  safeStorage: { isEncryptionAvailable: () => true, getSelectedStorageBackend: () => "keychain", encryptString: text => Buffer.from(text, "utf8").map(byte => byte ^ 0x5a), decryptString: sealed => Buffer.from(sealed.map(byte => byte ^ 0x5a)).toString("utf8") },
  shell: { openExternal: async () => {} },
  powerMonitor,
  powerSaveBlocker: { start: () => 1, stop() {}, isStarted: () => false },
  Notification: Object.assign(class FakeNotification extends EventEmitter { show() {} close() {} }, { isSupported: () => true }),
  dialog: { showMessageBoxSync: () => 1, showErrorBox(t, c) { state.startupErrors.push(t + ": " + c); } },
  desktopCapturer: { getSources: async () => [] },
  clipboard: { writeText() {} },
  crashReporter: { start() {} },
  session: { fromPartition: makeSession },
  webContents: { getAllWebContents: () => [] },
};

globalThis.__ELECTRON_STUB__ = electronStub;
globalThis.__LOCALES_DIR__ = localesDir;

registerHooks({
  resolve(specifier, context, nextResolve) {
    if (specifier === "electron") return { url: "stub:electron", shortCircuit: true };
    if (specifier === "electron-updater") return { url: "stub:electron-updater", shortCircuit: true };
    return nextResolve(specifier, context);
  },
  load(url, context, nextLoad) {
    if (url === "stub:electron") {
      const names = Object.keys(electronStub);
      const body = names.map(n => "export const " + n + " = globalThis.__ELECTRON_STUB__." + n + ";").join("\\n") + "\\nexport default globalThis.__ELECTRON_STUB__;";
      return { format: "module", source: body, shortCircuit: true };
    }
    if (url === "stub:electron-updater") {
      return { format: "module", source: "import { EventEmitter } from 'node:events'; export default { autoUpdater: new EventEmitter() };", shortCircuit: true };
    }
    if (url.endsWith("/dist-test/src/strings.js")) {
      const body = [
        'import { join } from "node:path";',
        'import { readFile } from "node:fs/promises";',
        'export function desktopLocale() { return "en"; }',
        'export async function loadStrings(_dir, _locale) {',
        '  return JSON.parse(await readFile(join(globalThis.__LOCALES_DIR__, "en.json"), "utf8"));',
        '}',
      ].join("\\n");
      return { format: "module", source: body, shortCircuit: true };
    }
    return nextLoad(url, context);
  },
});

const hubViewsLive = () => state.views.filter(v => v.partition !== "${RECOVERY_FALLBACK_PARTITION}" && !v.webContents.isDestroyed());
const fallbackViewsAll = () => state.views.filter(v => v.partition === "${RECOVERY_FALLBACK_PARTITION}");
const fallbackViewsLive = () => fallbackViewsAll().filter(v => !v.webContents.isDestroyed());

let fallbackBlockedExternal;

await import(mainUrl);
const initialView = await waitFor(() => hubViewsLive().find(v => v.webContents.getURL() === HUB_A && v.getVisible()), "initial hub A load");
await waitFor(() => state.trays.length === 1, "tray installed");

if (scenario === "render-process-gone-and-clean-exit") {
  // clean-exit must not trigger any rebuild.
  initialView.webContents.emit("render-process-gone", {}, { reason: "clean-exit", exitCode: 0 });
  await new Promise(resolve => setTimeout(resolve, 700));
  if ((state.loadCounts.get(HUB_A) ?? 0) !== 1) throw new Error("clean-exit unexpectedly triggered reload");

  // Abnormal crash triggers automatic rebuild with preserved partition.
  initialView.webContents._crashed = true;
  initialView.webContents.emit("render-process-gone", {}, { reason: "crashed", exitCode: 1 });
  await waitFor(() => (state.loadCounts.get(HUB_A) ?? 0) === 2 && hubViewsLive().length === 1 && hubViewsLive()[0] !== initialView, "auto rebuild after crash");
} else if (scenario === "fallback-and-manual-reload") {
  let failLoads = true;
  state.loadBehavior.set(HUB_A, async () => {
    if (failLoads) throw new Error("ERR_CONNECTION_REFUSED");
  });
  initialView.webContents._crashed = true;
  initialView.webContents.emit("render-process-gone", {}, { reason: "oom", exitCode: 137 });
  const fb = await waitFor(() => fallbackViewsLive()[0], "fallback view mounted after max auto retries", 7000);
  await waitFor(() => fb.webContents.getURL().startsWith("data:text/html"), "fallback document loaded");

  // Verify webRequest policy blocks arbitrary external network URLs on the fallback partition.
  if (typeof state.fallbackBeforeRequest === "function") {
    state.fallbackBeforeRequest({ url: "https://evil.example/exfil" }, res => { fallbackBlockedExternal = res.cancel === true; });
  }

  // Click Reload on fallback page -> will-navigate intercepts and rebuilds Hub A cleanly.
  failLoads = false;
  let prevented = false;
  fb.webContents.emit("will-navigate", { preventDefault() { prevented = true; } }, "${RECOVERY_RELOAD_URL}?");
  if (!prevented) throw new Error("fallback will-navigate did not preventDefault");
  await waitFor(() => fallbackViewsLive().length === 0 && hubViewsLive().length === 1 && hubViewsLive()[0] !== initialView && hubViewsLive()[0].getVisible(), "recovered from manual Reload click");
  // Intentional teardown firing a trailing render-process-gone must never rebuild fallback or open setup.
  fb.webContents.emit("render-process-gone", {}, { reason: "clean-exit", exitCode: 0 });
} else if (scenario === "deep-link-delivered-after-recovery-healthy") {
  initialView.webContents._crashed = true;
  initialView.webContents.emit("render-process-gone", {}, { reason: "crashed", exitCode: 1 });
  app.emit("open-url", { preventDefault() {} }, "persona://open/s/box/chat");
  const recovered = await waitFor(() => hubViewsLive().find(v => v !== initialView && v.getVisible()), "recovered view for deep link");
  recovered.webContents.ipc.emit("desktop:notification-listening", { sender: recovered.webContents, senderFrame: recovered.webContents.mainFrame });
  await waitFor(() => state.sentNotifications.includes("/s/box/chat"), "queued deep link delivered after healthy");
  await new Promise(resolve => setTimeout(resolve, 200));
} else if (scenario === "background-hub-clean-exit-evicted") {
  const switchToB = await initialView.webContents.ipc._handlers.get("desktop:switch-hub")(
    { sender: initialView.webContents, senderFrame: initialView.webContents.mainFrame },
    HUB_B,
  );
  if (!switchToB?.ok) throw new Error("switch to hub B failed: " + JSON.stringify(switchToB));
  const hubBView = await waitFor(() => hubViewsLive().find(v => v.webContents.getURL() === HUB_B && v.getVisible()), "hub B active");
  initialView.webContents.emit("render-process-gone", {}, { reason: "clean-exit", exitCode: 0 });
  if (!initialView.webContents.isDestroyed()) throw new Error("background hub A clean-exit was not evicted/disposed");
  if ((state.loadCounts.get(HUB_B) ?? 0) !== 1) throw new Error("background clean-exit unexpectedly reloaded foreground hub B");
  const switchBackA = await hubBView.webContents.ipc._handlers.get("desktop:switch-hub")(
    { sender: hubBView.webContents, senderFrame: hubBView.webContents.mainFrame },
    HUB_A,
  );
  if (!switchBackA?.ok) throw new Error("switch back to hub A failed: " + JSON.stringify(switchBackA));
  await waitFor(() => hubViewsLive().find(v => v.webContents.getURL() === HUB_A && v !== initialView && v.getVisible()), "fresh hub A rebuilt after background clean-exit");
} else if (scenario === "pairing-query-token-not-replayed-on-recovery") {
  initialView.webContents._url = HUB_A + "?token=one-time-pair-secret";
  initialView.webContents._crashed = true;
  initialView.webContents.emit("render-process-gone", {}, { reason: "crashed", exitCode: 1 });
  await waitFor(() => (state.loadCounts.get(HUB_A) ?? 0) === 2 && hubViewsLive().length === 1 && hubViewsLive()[0] !== initialView, "recovered to sanitized hub root");
} else if (scenario === "late-did-finish-load-restores-foreground-visibility") {
  state.loadBehavior.set(HUB_A, async () => { throw new Error("ERR_CONNECTION_REFUSED"); });
  initialView.webContents._crashed = true;
  initialView.webContents.emit("render-process-gone", {}, { reason: "oom", exitCode: 137 });
  await waitFor(() => fallbackViewsLive().length === 1, "fallback mounted before late load", 7000);
  if (initialView.getVisible()) throw new Error("foreground view should be hidden while fallback is mounted");

  // Crashed view emitting a spurious did-finish-load must be ignored.
  initialView.webContents.emit("did-finish-load");
  if (fallbackViewsLive().length !== 1 || initialView.getVisible()) {
    throw new Error("crashed view did-finish-load unexpectedly cleared fallback");
  }

  // Genuine late did-finish-load on a live view clears fallback and restores visibility + layout.
  const boundsBefore = initialView._boundsCalls;
  initialView.webContents._crashed = false;
  initialView.webContents.emit("did-finish-load");
  await waitFor(() => fallbackViewsLive().length === 0 && initialView.getVisible() && initialView._boundsCalls > boundsBefore, "late did-finish-load restored foreground view");
} else if (scenario === "fallback-view-crash-bounded-rebuild-and-escalation") {
  state.loadBehavior.set(HUB_A, async () => { throw new Error("ERR_CONNECTION_REFUSED"); });
  initialView.webContents._crashed = true;
  initialView.webContents.emit("render-process-gone", {}, { reason: "crashed", exitCode: 1 });
  const fb1 = await waitFor(() => fallbackViewsLive()[0], "first fallback view mounted", 7000);

  // First fallback crash triggers bounded rebuild.
  fb1.webContents.emit("render-process-gone", {}, { reason: "crashed", exitCode: 1 });
  const fb2 = await waitFor(() => fallbackViewsLive().find(v => v !== fb1), "rebuilt fallback view mounted");
  if (state.setupWindows.length !== 0) throw new Error("setup should not open while bounded fallback rebuild succeeds");

  // Second fallback crash hits cap -> stops looping, hides blank host, opens setup recovery entry.
  fb2.webContents.emit("render-process-gone", {}, { reason: "oom", exitCode: 137 });
  await waitFor(() => fallbackViewsLive().length === 0 && state.setupWindows.some(w => !w.isDestroyed() && w.isVisible()), "escalated to setup after fallback rebuild cap");
} else if (scenario === "tray-and-second-instance-after-close-to-tray") {
  // Close to tray hides host; crash while hidden; tray click must recover immediately and show new view.
  const host = state.hosts[0];
  host.close();
  if (host.isVisible()) throw new Error("closeToTray did not hide host");
  let failLoads = true;
  state.loadBehavior.set(HUB_A, async () => { if (failLoads) throw new Error("ERR_FAILED"); });
  initialView.webContents._crashed = true;
  initialView.webContents.emit("render-process-gone", {}, { reason: "crashed", exitCode: 1 });
  // Trigger Tray open while backing off and hidden -> resets and recovers immediately once hub is reachable.
  failLoads = false;
  state.trays[0].emit("click");
  await waitFor(() => hubViewsLive().length === 1 && hubViewsLive()[0] !== initialView && host.isVisible(), "tray click recovered crashed hidden window");

  // Now crash the new view and trigger second-instance -> must recover instead of showing dead white view.
  const secondView = hubViewsLive()[0];
  secondView.webContents._crashed = true;
  secondView.webContents.emit("render-process-gone", {}, { reason: "killed", exitCode: 9 });
  app.emit("second-instance", {}, ["persona"]);
  await waitFor(() => hubViewsLive().length === 1 && hubViewsLive()[0] !== secondView && host.isVisible(), "second-instance recovered crashed window");
} else if (scenario === "gpu-child-process-gone") {
  // Utility process crash must be ignored.
  app.emit("child-process-gone", {}, { type: "Utility", reason: "crashed", exitCode: 1 });
  app.emit("child-process-gone", {}, { type: "GPU", reason: "clean-exit", exitCode: 0 });
  await new Promise(resolve => setTimeout(resolve, 700));
  if ((state.loadCounts.get(HUB_A) ?? 0) !== 1) throw new Error("non-GPU or clean-exit child process unexpectedly reloaded");

  // GPU crash must rebuild main view.
  app.emit("child-process-gone", {}, { type: "GPU", reason: "crashed", exitCode: 1 });
  await waitFor(() => (state.loadCounts.get(HUB_A) ?? 0) === 2 && hubViewsLive().length === 1 && hubViewsLive()[0] !== initialView, "GPU crash recovered main view");
} else if (scenario === "power-wake-healthy-vs-unhealthy") {
  // Healthy page on resume + unlock-screen: repaints + probes read-only, ZERO reloads (preserves user draft!).
  state.executeJsMode = "healthy";
  powerMonitor.emit("resume");
  await waitFor(() => state.executeJsCalls === 1, "read-only wake probe executed");
  await new Promise(resolve => setTimeout(resolve, 700));
  if ((state.loadCounts.get(HUB_A) ?? 0) !== 1) throw new Error("healthy wake unexpectedly reloaded page");

  // Unhealthy renderer on unlock-screen (probe rejects) -> triggers bounded rebuild.
  state.executeJsMode = "reject";
  powerMonitor.emit("unlock-screen");
  await waitFor(() => (state.loadCounts.get(HUB_A) ?? 0) === 2 && hubViewsLive().length === 1 && hubViewsLive()[0] !== initialView, "failed wake probe recovered main view");
} else if (scenario === "quitting-cancels-recovery") {
  initialView.webContents._crashed = true;
  initialView.webContents.emit("render-process-gone", {}, { reason: "crashed", exitCode: 1 });
  app.quit();
  await new Promise(resolve => setTimeout(resolve, 700));
}

parentPort.postMessage({
  loadCounts: Object.fromEntries(state.loadCounts),
  liveHubViews: hubViewsLive().map(v => ({ url: v.webContents.getURL(), partition: v.partition, visible: v.getVisible(), boundsCalls: v._boundsCalls })),
  fallbackViewsCount: fallbackViewsAll().length,
  fallbackLiveCount: fallbackViewsLive().length,
  fallbackWebPrefs: state.fallbackWebPrefs,
  fallbackBlockedExternal,
  setupWindowsTotalCount: state.setupWindows.length,
  setupWindowsLiveCount: state.setupWindows.filter(w => !w.isDestroyed() && w.isVisible()).length,
  sentNotifications: state.sentNotifications,
  hostVisible: state.hosts.some(h => h.isVisible()),
  themeListeners: nativeTheme.listenerCount("updated"),
  invalidateCalls: state.invalidateCalls,
  executeJsCalls: state.executeJsCalls,
  quitCalls: state.quitCalls,
  focusCalls: state.focusCalls,
});
`;

async function runRecoveryMainScenario(scenario: string): Promise<RecoveryMainResult> {
  const dir = await mkdtemp(join(tmpdir(), "persona-main-blank-recovery-"));
  try {
    await writeFile(join(dir, "desktop-state.json"), JSON.stringify({ hub: "https://hub-a.example.test/" }), "utf8");
    const mainUrl = new URL("../src/main.js", import.meta.url).href;
    const worker = new Worker(MAIN_RECOVERY_HARNESS, {
      eval: true,
      workerData: { userData: dir, localesDir, mainUrl, scenario },
    });
    return await new Promise<RecoveryMainResult>((resolve, reject) => {
      const timer = setTimeout(() => {
        void worker.terminate();
        reject(new Error(`Recovery main scenario timed out: ${scenario}`));
      }, 15_000);
      worker.once("message", msg => {
        clearTimeout(timer);
        void worker.terminate();
        resolve(msg as RecoveryMainResult);
      });
      worker.once("error", err => {
        clearTimeout(timer);
        reject(err);
      });
    });
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
}

test("real main.ts: render-process-gone auto-rebuilds with preserved partition while clean-exit does not", async () => {
  const hubA = "https://hub-a.example.test/";
  const expectedPartition = hubPartition(parseHubAddress(hubA));
  const res = await runRecoveryMainScenario("render-process-gone-and-clean-exit");
  assert.equal(res.loadCounts[hubA], 2);
  assert.equal(res.liveHubViews.length, 1);
  assert.equal(res.liveHubViews[0]?.url, hubA);
  assert.equal(res.liveHubViews[0]?.partition, expectedPartition);
  assert.equal(res.liveHubViews[0]?.visible, true);
  assert.equal(res.fallbackLiveCount, 0);
  assert.equal(res.themeListeners, 1, "rebuilding crashed view must not leak nativeTheme listeners");
});

test("real main.ts: retry exhaustion mounts isolated fallback view and manual Reload recovers cleanly", async () => {
  const hubA = "https://hub-a.example.test/";
  const res = await runRecoveryMainScenario("fallback-and-manual-reload");
  assert.equal(res.fallbackViewsCount, 1, "exhausted auto retries must mount the in-window fallback view");
  assert.equal(res.fallbackLiveCount, 0, "successful manual Reload must dispose the fallback view");
  assert.equal(res.fallbackWebPrefs?.partition, RECOVERY_FALLBACK_PARTITION);
  assert.equal(res.fallbackWebPrefs?.javascript, false);
  assert.equal(res.fallbackWebPrefs?.nodeIntegration, false);
  assert.equal(res.fallbackWebPrefs?.contextIsolation, true);
  assert.equal(res.fallbackWebPrefs?.sandbox, true);
  assert.equal("preload" in (res.fallbackWebPrefs ?? {}), false, "fallback view must never attach a preload script");
  assert.equal(res.fallbackBlockedExternal, true, "fallback session webRequest must cancel external requests");
  assert.equal(res.liveHubViews.length, 1);
  assert.equal(res.liveHubViews[0]?.url, hubA);
  assert.equal(res.liveHubViews[0]?.visible, true);
  assert.equal(res.themeListeners, 1, "disposing fallback view must clean up its nativeTheme listener");
});

test("real main.ts: tray openDesktop and second-instance recover crashed hidden/visible windows instead of resurrecting blank white", async () => {
  const hubA = "https://hub-a.example.test/";
  const res = await runRecoveryMainScenario("tray-and-second-instance-after-close-to-tray");
  assert.equal(res.loadCounts[hubA], 3, "initial + tray recovery + second-instance recovery");
  assert.equal(res.liveHubViews.length, 1);
  assert.equal(res.liveHubViews[0]?.url, hubA);
  assert.equal(res.liveHubViews[0]?.visible, true);
  assert.equal(res.hostVisible, true);
  assert.equal(res.themeListeners, 1);
});

test("real main.ts: GPU child-process-gone recovers main view while Utility and clean-exit are ignored", async () => {
  const hubA = "https://hub-a.example.test/";
  const res = await runRecoveryMainScenario("gpu-child-process-gone");
  assert.equal(res.loadCounts[hubA], 2);
  assert.equal(res.liveHubViews.length, 1);
  assert.equal(res.liveHubViews[0]?.visible, true);
  assert.equal(res.themeListeners, 1);
});

test("real main.ts: powerMonitor resume/unlock-screen repaints without reloading healthy pages and recovers failed probes", async () => {
  const hubA = "https://hub-a.example.test/";
  const res = await runRecoveryMainScenario("power-wake-healthy-vs-unhealthy");
  assert.ok(res.invalidateCalls >= 2, "wake must trigger safe compositor repaint");
  assert.equal(res.executeJsCalls, 2, "both healthy and unhealthy wakes ran the read-only probe");
  assert.equal(res.loadCounts[hubA], 2, "only the unhealthy wake probe triggered a rebuild");
  assert.equal(res.liveHubViews.length, 1);
  assert.equal(res.liveHubViews[0]?.visible, true);
  assert.equal(res.themeListeners, 1);
});

test("real main.ts: before-quit cancels pending recovery and never reloads after quit", async () => {
  const hubA = "https://hub-a.example.test/";
  const res = await runRecoveryMainScenario("quitting-cancels-recovery");
  assert.equal(res.quitCalls, 1);
  assert.equal(res.loadCounts[hubA], 1, "quitting must cancel pending recovery backoff without reloading");
  assert.equal(res.liveHubViews.length, 0);
  assert.equal(res.fallbackLiveCount, 0);
  assert.equal(res.themeListeners, 0);
});

test("real main.ts: queued pendingDeepLink is delivered after recovery enters healthy without re-queueing", async () => {
  const hubA = "https://hub-a.example.test/";
  const res = await runRecoveryMainScenario("deep-link-delivered-after-recovery-healthy");
  assert.equal(res.loadCounts[hubA], 2, "must not re-trigger a second recovery while flushing queued deep link");
  assert.deepEqual(res.sentNotifications, ["/s/box/chat"]);
  assert.equal(res.liveHubViews.length, 1);
  assert.equal(res.liveHubViews[0]?.visible, true);
  assert.equal(res.themeListeners, 1);
});

test("real main.ts: background Hub view clean-exit still evicts and disposes so switching back rebuilds cleanly", async () => {
  const hubA = "https://hub-a.example.test/";
  const hubB = "https://hub-b.example.test/";
  const res = await runRecoveryMainScenario("background-hub-clean-exit-evicted");
  assert.equal(res.loadCounts[hubA], 2, "switching back after background clean-exit must create a fresh Hub A view");
  assert.equal(res.loadCounts[hubB], 1, "background clean-exit must not reload foreground Hub B");
  assert.equal(res.liveHubViews.find(v => v.url === hubA)?.visible, true);
  assert.equal(res.themeListeners, 2);
});

test("real main.ts: crash recovery sanitizes ?token= pairing URLs back to Hub root", async () => {
  const hubA = "https://hub-a.example.test/";
  const res = await runRecoveryMainScenario("pairing-query-token-not-replayed-on-recovery");
  assert.equal(res.loadCounts[hubA], 2);
  assert.equal(res.loadCounts[`${hubA}?token=one-time-pair-secret`], undefined);
  assert.equal(res.liveHubViews.length, 1);
  assert.equal(res.liveHubViews[0]?.url, hubA);
  assert.equal(res.liveHubViews[0]?.visible, true);
});

test("real main.ts: late did-finish-load ignores crashed views and restores foreground visibility when live", async () => {
  const res = await runRecoveryMainScenario("late-did-finish-load-restores-foreground-visibility");
  assert.equal(res.fallbackViewsCount, 1);
  assert.equal(res.fallbackLiveCount, 0);
  assert.equal(res.liveHubViews.length, 1);
  assert.equal(res.liveHubViews[0]?.visible, true);
  assert.ok((res.liveHubViews[0]?.boundsCalls ?? 0) >= 2);
  assert.equal(res.themeListeners, 1);
});

test("real main.ts: fallback view render-process-gone rebuilds within bound then escalates to setup without blank host", async () => {
  const res = await runRecoveryMainScenario("fallback-view-crash-bounded-rebuild-and-escalation");
  assert.equal(res.fallbackViewsCount, 2, "initial fallback plus one bounded rebuild");
  assert.equal(res.fallbackLiveCount, 0);
  assert.equal(res.hostVisible, false, "empty buttonless host window must be hidden after fallback exhaustion");
  assert.equal(res.setupWindowsLiveCount, 1, "setup recovery entry must open when fallback cannot stay alive");
  assert.equal(res.themeListeners, 1, "disposed fallback views must not leak nativeTheme listeners");
});
