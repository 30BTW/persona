// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { createPrng } from "../../test/mbt-engine";

interface DeferredApi {
  path: string;
  method: string;
  json?: unknown;
  ownerAtStart: string;
  signal?: AbortSignal;
  aborted: boolean;
  resolve: (v: unknown) => void;
  reject: (err: unknown) => void;
}

const harness = vi.hoisted(() => ({
  currentOwner: "owner-a",
  ownerListeners: new Set<() => void>(),
  credListeners: new Set<(owner: string) => void>(),
  prefsGen: 1,
  prefsGenListeners: new Set<() => void>(),
  apiCalls: [] as DeferredApi[],
  ignorePushAbort: false,
  systemPermission: "default" as "default" | "granted" | "denied",
  systemNotifyCalls: [] as { on: boolean; resolve: (p: "granted" | "denied" | "default") => void; reject: (e: unknown) => void }[],
  turnOnPushCalls: 0,
  turnOffPushCalls: 0,
  pushGradingCalls: [] as { on: boolean; ownerAtCall: string }[],
  lastPushProps: null as { active: boolean; state: { loaded: boolean; owner?: string; status?: { subscribed: boolean; service?: string }; hubMissing?: boolean; error?: string } } | null,
  toasts: [] as { text: string; tone?: string }[],
}));

const switchOwner = (nextOwner: string) => {
  harness.currentOwner = nextOwner;
  harness.prefsGen += 1;
  harness.ownerListeners.forEach((fn) => fn());
  harness.credListeners.forEach((fn) => fn(nextOwner));
  harness.prefsGenListeners.forEach((fn) => fn());
};

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  credentialOwner: () => harness.currentOwner,
  subscribeCredentialOwner: (listener: () => void) => {
    harness.ownerListeners.add(listener);
    return () => harness.ownerListeners.delete(listener);
  },
  onCredentialChange: (listener: (owner: string) => void) => {
    harness.credListeners.add(listener);
    return () => harness.credListeners.delete(listener);
  },
  api: <T,>(path: string, opts?: { method?: string; json?: unknown; signal?: AbortSignal }) =>
    new Promise<T>((resolve, reject) => {
      const req: DeferredApi = {
        path,
        method: opts?.method ?? "GET",
        json: opts?.json,
        ownerAtStart: harness.currentOwner,
        signal: opts?.signal,
        aborted: Boolean(opts?.signal?.aborted),
        resolve: (v) => resolve(v as T),
        reject,
      };
      opts?.signal?.addEventListener("abort", () => {
        req.aborted = true;
        if (!harness.ignorePushAbort || !path.startsWith("/push/web/")) {
          reject(new DOMException("Aborted", "AbortError"));
        }
      });
      harness.apiCalls.push(req);
    }),
}));

vi.mock("../../lib/notify", async (orig) => {
  const actual = await orig<typeof import("../../lib/notify")>();
  const { useSyncExternalStore } = await import("react");
  return {
    ...actual,
    loadNotifyPrefs: () => Promise.resolve(),
    saveNotifyPrefs: () => Promise.resolve(),
    notifyPrefsGeneration: () => harness.prefsGen,
    useNotifyPrefsGeneration: () =>
      useSyncExternalStore(
        (fn) => {
          harness.prefsGenListeners.add(fn);
          return () => harness.prefsGenListeners.delete(fn);
        },
        () => harness.prefsGen,
        () => harness.prefsGen,
      ),
    useNotifyPrefs: () => ({ input: true, done: "long" as const, long_turn_seconds: 30, quiet: { enabled: false, start: "23:00", end: "07:00" } }),
    useSystemNotify: () => ({ on: false, always: false, permission: harness.systemPermission }),
    setSystemNotify: (on: boolean) =>
      new Promise<"granted" | "denied" | "default">((resolve, reject) => {
        harness.systemNotifyCalls.push({ on, resolve, reject });
      }),
    setSystemNotifyAlways: vi.fn(),
  };
});

vi.mock("../../lib/web-push", async (orig) => ({
  ...(await orig<typeof import("../../lib/web-push")>()),
  webPushSupport: () => "ok",
  webPushFlag: () => false,
  turnOnWebPush: vi.fn(async () => {
    harness.turnOnPushCalls += 1;
  }),
  turnOffWebPush: vi.fn(async () => {
    harness.turnOffPushCalls += 1;
  }),
}));

vi.mock("../../lib/store", async (orig) => ({
  ...(await orig<typeof import("../../lib/store")>()),
  setPushGrading: (on: boolean) => {
    harness.pushGradingCalls.push({ on, ownerAtCall: harness.currentOwner });
  },
}));

vi.mock("../settings/ReadGroup", () => ({ ReadGroup: () => null }));
vi.mock("../settings/AttentionDecaySettings", () => ({ AttentionDecaySettings: () => null }));
vi.mock("../settings/ExtensionAlertSettings", () => ({ ExtensionAlertSettings: () => null }));
vi.mock("../settings/WebPushSettings", () => ({
  WebPushSettings: (props: { active: boolean; state: { loaded: boolean; owner?: string; status?: { subscribed: boolean; service?: string }; hubMissing?: boolean; error?: string } }) => {
    harness.lastPushProps = props;
    return null;
  },
}));
vi.mock("../assistant/HeldPushes", () => ({ HeldPushesDialog: () => null }));
vi.mock("./NotificationsMessagesCard", () => ({ NotificationsMessagesCard: () => null }));

vi.mock("../../ui/atoms", async (orig) => ({
  ...(await orig<typeof import("../../ui/atoms")>()),
  toast: (text: string, tone?: string) => {
    harness.toasts.push({ text, tone });
  },
}));

const { NotificationsPage } = await import("./NotificationsPage");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
    await Promise.resolve();
  });
};

const switchByLabel = (label: string) =>
  host.querySelector<HTMLButtonElement>(`button[role="switch"][aria-label="${label}"]`);

beforeEach(async () => {
  await initI18n("en");
  harness.ignorePushAbort = false;
  harness.systemPermission = "default";
  harness.lastPushProps = null;
  harness.apiCalls.length = 0;
  harness.systemNotifyCalls.length = 0;
  harness.turnOnPushCalls = 0;
  harness.turnOffPushCalls = 0;
  harness.pushGradingCalls.length = 0;
  harness.toasts.length = 0;
  switchOwner(`owner-a-${Date.now()}-${Math.random()}`);
  harness.currentOwner = "owner-a";
  harness.prefsGen = 1;
  harness.credListeners.forEach((fn) => fn("owner-a"));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("NotificationsPage concurrency and credential/generation fencing", () => {
  it("blocks duplicate synchronous toggleSystem calls and skips turnOnWebPush after unmount or generation switch", async () => {
    act(() => root.render(<NotificationsPage />));
    await flush();

    const sysSwitch = switchByLabel(t("settings-notifications.system"))!;
    act(() => {
      sysSwitch.click();
      sysSwitch.click();
    });
    expect(harness.systemNotifyCalls).toHaveLength(1);

    // Switch account/generation while permission prompt is pending -> resolving "granted" must NOT subscribe Web Push.
    await act(async () => switchOwner("owner-b"));
    await flush();
    harness.systemNotifyCalls.shift()!.resolve("granted");
    await flush();
    expect(harness.turnOnPushCalls).toBe(0);

    // Repeat with unmount while permission prompt is pending -> must NOT subscribe Web Push or toast.
    const sysSwitch2 = switchByLabel(t("settings-notifications.system"))!;
    act(() => sysSwitch2.click());
    expect(harness.systemNotifyCalls).toHaveLength(1);
    act(() => root.unmount());
    harness.systemNotifyCalls.shift()!.resolve("granted");
    await flush();
    expect(harness.turnOnPushCalls).toBe(0);
    expect(harness.toasts).toHaveLength(0);
  });

  it("serializes LowDistractionRows and UrgentCallRingRow writes and reloads UrgentCallRingRow on credential change", async () => {
    act(() => root.render(<NotificationsPage />));
    await flush();

    // Resolve initial GET /push/grading and GET /assistant/urgent-call.
    const gradingGet = harness.apiCalls.find((c) => c.path === "/push/grading" && c.method === "GET")!;
    const urgentGet = harness.apiCalls.find((c) => c.path === "/assistant/urgent-call" && c.method === "GET")!;
    gradingGet.resolve({ enabled: false });
    urgentGet.resolve({ can_write: true, settings: { ring_computers: false } });
    await flush();

    // Rapid double-click on Low-distraction switch must send only ONE PUT /push/grading.
    const ldSwitch = switchByLabel(t("settings-notifications.low_distraction"))!;
    act(() => {
      ldSwitch.click();
      ldSwitch.click();
    });
    const gradingPuts = harness.apiCalls.filter((c) => c.path === "/push/grading" && c.method === "PUT");
    expect(gradingPuts).toHaveLength(1);
    gradingPuts[0]!.resolve({ enabled: true });
    await flush();

    // Rapid double-click on Urgent-call switch must send only ONE PUT /assistant/urgent-call.
    const urgentSwitch = switchByLabel(t("settings-notifications.urgent_computers"))!;
    act(() => {
      urgentSwitch.click();
      urgentSwitch.click();
    });
    const urgentPuts = harness.apiCalls.filter((c) => c.path === "/assistant/urgent-call" && c.method === "PUT");
    expect(urgentPuts).toHaveLength(1);

    // Switching credential owner must abort Owner A's urgent-call PUT, clear stale urgent state, and fetch for Owner B.
    const urgentGetsBefore = harness.apiCalls.filter((c) => c.path === "/assistant/urgent-call" && c.method === "GET").length;
    await act(async () => switchOwner("owner-b"));
    await flush();
    expect(urgentPuts[0]!.aborted).toBe(true);
    const urgentGetsAfter = harness.apiCalls.filter((c) => c.path === "/assistant/urgent-call" && c.method === "GET").length;
    expect(urgentGetsAfter).toBe(urgentGetsBefore + 1);
    expect(switchByLabel(t("settings-notifications.urgent_computers"))).toBeNull();
  });

  it("fences generation-triggered Web Push status loads across double credential switches without stale overwrite or reconciliation", async () => {
    harness.ignorePushAbort = true;
    harness.systemPermission = "granted";
    act(() => root.render(<NotificationsPage />));
    await flush();

    const pushGets = () => harness.apiCalls.filter((c) => c.path.startsWith("/push/web/") && c.method === "GET");
    expect(pushGets()).toHaveLength(1);
    const getA = pushGets()[0]!;
    expect(getA.ownerAtStart).toBe("owner-a");

    // Credential switches twice while earlier /push/web/:device reads are still in flight.
    await act(async () => switchOwner("owner-b"));
    await flush();
    expect(getA.aborted).toBe(true);
    expect(pushGets()).toHaveLength(2);
    const getB = pushGets()[1]!;
    expect(getB.ownerAtStart).toBe("owner-b");

    await act(async () => switchOwner("owner-c"));
    await flush();
    expect(getB.aborted).toBe(true);
    expect(pushGets()).toHaveLength(3);
    const getC = pushGets()[2]!;
    expect(getC.ownerAtStart).toBe("owner-c");
    expect(harness.lastPushProps?.state.loaded).toBe(false);

    // Owner C resolves as unsubscribed; no auto-reconciliation should fire.
    getC.resolve({ subscribed: false });
    await flush();
    expect(harness.lastPushProps?.state).toMatchObject({
      loaded: true,
      owner: "owner-c",
      status: { subscribed: false },
      error: undefined,
    });
    expect(harness.systemNotifyCalls).toHaveLength(0);
    expect(harness.turnOnPushCalls).toBe(0);

    // Slower Owner A subscription and Owner B error settle afterwards; neither may overwrite Owner C or reconcile.
    getA.resolve({ subscribed: true, service: "FCM" });
    getB.reject(new Error("owner-b webpush failed"));
    await flush();
    expect(harness.lastPushProps?.state).toMatchObject({
      loaded: true,
      owner: "owner-c",
      status: { subscribed: false },
      error: undefined,
    });
    expect(harness.systemNotifyCalls).toHaveLength(0);
    expect(harness.turnOnPushCalls).toBe(0);
  });

  it("satisfies single-flight and credential isolation invariants across bounded interleavings (16 seeds)", async () => {
    harness.ignorePushAbort = true;
    const hits = {
      dupSystemBlocked: 0,
      dupGradingBlocked: 0,
      dupUrgentBlocked: 0,
      crossOwnerPushBlocked: 0,
      crossOwnerGradingDropped: 0,
      crossOwnerWebPushDropped: 0,
      ownerSwitch: 0,
      unmountDrop: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 6733);
      harness.apiCalls.length = 0;
      harness.systemNotifyCalls.length = 0;
      harness.turnOnPushCalls = 0;
      harness.pushGradingCalls.length = 0;
      harness.toasts.length = 0;
      switchOwner(`seed-${seed}-reset`);
      harness.currentOwner = "owner-a";
      harness.prefsGen = 1;
      harness.credListeners.forEach((fn) => fn("owner-a"));

      let mounted = true;
      let scopeGen = 0;
      const callGen = new WeakMap<object, { gen: number; owner: string }>();
      const tag = () => {
        for (const c of harness.apiCalls) if (!callGen.has(c)) callGen.set(c, { gen: scopeGen, owner: harness.currentOwner });
        for (const s of harness.systemNotifyCalls) if (!callGen.has(s)) callGen.set(s, { gen: scopeGen, owner: harness.currentOwner });
      };

      const renderCur = () => {
        act(() => root.render(<NotificationsPage />));
      };

      renderCur();
      await flush();
      tag();

      for (let step = 0; step < 36; step++) {
        const roll = rng.int(100);
        if (!mounted) {
          if (harness.systemNotifyCalls.length > 0 && rng.bool(0.5)) {
            const [op] = harness.systemNotifyCalls.splice(0, 1);
            const pushBefore = harness.turnOnPushCalls;
            const toastsBefore = harness.toasts.length;
            op!.resolve("granted");
            await flush();
            expect(harness.turnOnPushCalls).toBe(pushBefore);
            expect(harness.toasts.length).toBe(toastsBefore);
            hits.unmountDrop += 1;
          } else {
            host = document.createElement("div");
            document.body.append(host);
            root = createRoot(host);
            mounted = true;
            scopeGen += 1;
            renderCur();
            await flush();
            tag();
          }
          continue;
        }

        if (roll < 15) {
          const nextOwner = harness.currentOwner === "owner-a" ? "owner-b" : "owner-a";
          scopeGen += 1;
          hits.ownerSwitch += 1;
          await act(async () => switchOwner(nextOwner));
          await flush();
          tag();
        } else if (roll < 22) {
          act(() => root.unmount());
          host.remove();
          mounted = false;
          scopeGen += 1;
        } else if (roll < 36) {
          const sw = switchByLabel(t("settings-notifications.system"));
          if (sw && !sw.disabled) {
            const before = harness.systemNotifyCalls.length;
            act(() => {
              sw.click();
              sw.click();
            });
            expect(harness.systemNotifyCalls.length - before).toBeLessThanOrEqual(1);
            if (harness.systemNotifyCalls.length - before === 1) hits.dupSystemBlocked += 1;
            await flush();
            tag();
          }
        } else if (roll < 50) {
          const sw = switchByLabel(t("settings-notifications.low_distraction"));
          if (sw && !sw.disabled) {
            const before = harness.apiCalls.filter((c) => c.path === "/push/grading" && c.method === "PUT").length;
            act(() => {
              sw.click();
              sw.click();
            });
            const added = harness.apiCalls.filter((c) => c.path === "/push/grading" && c.method === "PUT").length - before;
            expect(added).toBeLessThanOrEqual(1);
            if (added === 1) hits.dupGradingBlocked += 1;
            await flush();
            tag();
          }
        } else if (roll < 64) {
          const sw = switchByLabel(t("settings-notifications.urgent_computers"));
          if (sw && !sw.disabled) {
            const before = harness.apiCalls.filter((c) => c.path === "/assistant/urgent-call" && c.method === "PUT").length;
            act(() => {
              sw.click();
              sw.click();
            });
            const added = harness.apiCalls.filter((c) => c.path === "/assistant/urgent-call" && c.method === "PUT").length - before;
            expect(added).toBeLessThanOrEqual(1);
            if (added === 1) hits.dupUrgentBlocked += 1;
            await flush();
            tag();
          }
        } else if (harness.systemNotifyCalls.length > 0 && rng.bool(0.4)) {
          const [op] = harness.systemNotifyCalls.splice(rng.int(harness.systemNotifyCalls.length), 1);
          const meta = callGen.get(op!)!;
          const isCur = meta.gen === scopeGen && meta.owner === harness.currentOwner;
          const pushBefore = harness.turnOnPushCalls;
          op!.resolve("granted");
          await flush();
          if (!isCur) {
            expect(harness.turnOnPushCalls).toBe(pushBefore);
            hits.crossOwnerPushBlocked += 1;
          }
        } else if (harness.apiCalls.length > 0) {
          const liveIdx = harness.apiCalls.findIndex((c) => !c.aborted);
          const stalePushIdx = harness.apiCalls.findIndex((c) => c.aborted && c.path.startsWith("/push/web/"));
          const idx =
            stalePushIdx >= 0 && rng.bool(0.45)
              ? stalePushIdx
              : liveIdx >= 0 && rng.bool(0.75)
                ? liveIdx
                : rng.int(harness.apiCalls.length);
          const [req] = harness.apiCalls.splice(idx, 1);
          const isWebPushGet = req!.path.startsWith("/push/web/") && req!.method === "GET";
          if (req!.aborted && !isWebPushGet) continue;
          const meta = callGen.get(req!)!;
          const isCur = meta.gen === scopeGen && meta.owner === harness.currentOwner;
          const gradingBefore = harness.pushGradingCalls.length;
          const toastsBefore = harness.toasts.length;
          const pushStateBefore = harness.lastPushProps?.state;
          const fail = (req!.method === "PUT" || isWebPushGet) && rng.bool(0.35);

          if (fail) {
            req!.reject(new Error("save failed"));
          } else if (isWebPushGet) {
            req!.resolve({ subscribed: true, service: `svc-g${meta.gen}-${req!.ownerAtStart}` });
          } else if (req!.path === "/push/grading") {
            req!.resolve({ enabled: req!.method === "PUT" ? Boolean((req!.json as { enabled?: boolean })?.enabled) : false });
          } else if (req!.path === "/assistant/urgent-call") {
            req!.resolve({ can_write: true, settings: { ring_computers: req!.method === "PUT" ? Boolean((req!.json as { ring_computers?: boolean })?.ring_computers) : false } });
          } else {
            req!.resolve({});
          }
          await flush();
          tag();

          if (!isCur && isWebPushGet) {
            expect(harness.lastPushProps?.state.status?.service).not.toBe(`svc-g${meta.gen}-${req!.ownerAtStart}`);
            if (mounted && pushStateBefore?.owner === harness.currentOwner) {
              expect(harness.lastPushProps?.state).toEqual(pushStateBefore);
            }
            hits.crossOwnerWebPushDropped += 1;
          }
          if (!isCur && req!.path === "/push/grading" && req!.method === "PUT") {
            expect(harness.toasts.length).toBe(toastsBefore);
            expect(harness.pushGradingCalls.length).toBe(gradingBefore);
            hits.crossOwnerGradingDropped += 1;
          }
        }
      }

      if (mounted) {
        act(() => root.unmount());
        host.remove();
      }
      host = document.createElement("div");
      document.body.append(host);
      root = createRoot(host);
    }

    expect(hits.dupSystemBlocked).toBeGreaterThanOrEqual(6);
    expect(hits.dupGradingBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.dupUrgentBlocked).toBeGreaterThanOrEqual(3);
    expect(hits.crossOwnerPushBlocked).toBeGreaterThanOrEqual(2);
    expect(hits.crossOwnerWebPushDropped).toBeGreaterThanOrEqual(2);
    expect(hits.ownerSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.unmountDrop).toBeGreaterThanOrEqual(1);
  });
});
