// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../../i18n";
import { setToken } from "../../../lib/api";
import type { LiveCall } from "../../../lib/live-calls-wire";
import type { Session } from "../../../lib/types";
import { requestVoiceCall } from "../../../lib/voice-request";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../../../test/mbt-engine";
import type { VoiceProbe } from "../support";

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (v: T) => void;
  reject: (err: unknown) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (v: T) => void;
  let reject!: (err: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

const state = vi.hoisted(() => ({
  probe: {
    extensions: [{ id: "voice-a", name: "Voice A", kind: "voice", status: "running" }],
    info: { kind: "info", info: { protocol: 2, features: ["target", "runs", "call"], setup: [] } },
  } as VoiceProbe,
  hello: { public_url: "https://owner-a.example" } as { public_url?: string },
  awayCalls: [] as LiveCall[],
  endedElsewhere: [] as string[],
  replaceConfirm: null as null | (() => void),
}));

vi.mock("../support", async (orig) => ({
  ...(await orig<typeof import("../support")>()),
  useVoiceProbe: () => state.probe,
  helloAddresses: () => state.hello,
}));

vi.mock("../elsewhere", () => ({
  callsElsewhere: () => state.awayCalls,
  deviceLabel: (c: LiveCall) => c.device.name ?? "phone",
  endCallElsewhere: async (c: LiveCall) => {
    state.endedElsewhere.push(c.id);
  },
}));

vi.mock("./VoiceCall", () => ({
  VoiceBar: () => null,
  VoiceTail: () => null,
  VoiceEnded: () => null,
  VoiceUnavailableDialog: ({ open, why, onClose }: { open: boolean; why: { https: string | null } | null; onClose: () => void }) =>
    open ? (
      <div role="dialog" data-testid="mock-unavailable-dialog">
        <span>{why?.https ?? "no-https"}</span>
        <button type="button" onClick={onClose}>close</button>
      </div>
    ) : null,
  VoiceReplaceDialog: ({ open, other, onConfirm, onClose }: { open: boolean; other: string; onConfirm: () => void; onClose: () => void }) => {
    if (open) state.replaceConfirm = onConfirm;
    return open ? (
      <div role="dialog" data-testid="mock-replace-dialog">
        <span>{other}</span>
        <button type="button" data-testid="mock-replace-confirm" onClick={onConfirm}>confirm</button>
        <button type="button" onClick={onClose}>cancel</button>
      </div>
    ) : null;
  },
}));

import { voiceCalls } from "../calls";
import { useVoiceEntry, type VoiceOffer } from "./VoiceParts";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const flush = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

let host: HTMLDivElement;
let root: Root;
let offered: VoiceOffer | undefined;
let tokSeq = 0;

function switchOwner(label: string) {
  setToken(`vp-${label}-${++tokSeq}`);
}

function Entry({ session }: { session: Session }) {
  const entry = useVoiceEntry({
    mid: session.machine_id,
    sid: session.session_id,
    owner: "chat-page",
    session,
    items: () => [],
    label: session.title ?? "Persona",
  });
  offered = entry.offer;
  return <>{entry.dialog}</>;
}

const makeSession = (sid = "sess-1", title = "Persona"): Session =>
  ({ machine_id: "m1", session_id: sid, assistant: true, title }) as Session;

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  vi.stubGlobal("isSecureContext", true);
  vi.stubGlobal("AudioWorkletNode", function AudioWorkletNode() {});
  Object.defineProperty(navigator, "mediaDevices", { configurable: true, value: { getUserMedia: async () => ({}) } });
  state.probe = {
    extensions: [{ id: "voice-a", name: "Voice A", kind: "voice", status: "running" }],
    info: { kind: "info", info: { protocol: 2, features: ["target", "runs", "call"], setup: [] } },
  };
  state.hello = { public_url: "https://owner-a.example" };
  state.awayCalls = [];
  state.endedElsewhere = [];
  state.replaceConfirm = null;
  offered = undefined;
  switchOwner("owner-a");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  localStorage.clear();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("VoiceParts useVoiceEntry credential and scope fencing", () => {
  it("closes ReplaceDialog and UnavailableDialog on credential or conversation switch so stale start/hangup closures never execute", async () => {
    const startSpy = vi.spyOn(voiceCalls, "start").mockResolvedValue(null);
    state.awayCalls = [
      { id: "away-a", device: { id: "dev-a", name: "Owner A Phone" }, ending: false } as unknown as LiveCall,
    ];

    const sessionA = makeSession("sess-1", "Chat A");
    await act(async () => root.render(<Entry session={sessionA} />));
    await flush();
    expect(offered?.mode).toBe("start");

    // Clicking call while Owner A has a call elsewhere opens ReplaceDialog capturing away-a and voice-a.
    await act(async () => offered!.onClick());
    await flush();
    expect(host.querySelector('[data-testid="mock-replace-dialog"]')?.textContent).toContain("Owner A Phone");
    const staleOwnerConfirm = state.replaceConfirm;
    expect(staleOwnerConfirm).toBeTypeOf("function");

    // Switch credentials to Owner B: ReplaceDialog must close immediately so Owner A's hangup/start closure cannot fire.
    await act(async () => switchOwner("owner-b"));
    await flush();
    await act(async () => staleOwnerConfirm!());
    await flush();
    expect(host.querySelector('[data-testid="mock-replace-dialog"]')).toBeNull();
    expect(state.endedElsewhere).toEqual([]);
    expect(startSpy).not.toHaveBeenCalled();

    // Open ReplaceDialog again under Owner B, then switch conversation sid: dialog must also close.
    await act(async () => offered!.onClick());
    await flush();
    expect(host.querySelector('[data-testid="mock-replace-dialog"]')).not.toBeNull();
    await act(async () => root.render(<Entry session={makeSession("sess-2", "Chat B")} />));
    await flush();
    expect(host.querySelector('[data-testid="mock-replace-dialog"]')).toBeNull();

    // Open UnavailableDialog under insecure context for Owner B (showing owner-a.example), then switch to Owner C:
    // dialog carrying Owner B's hub URL must close immediately.
    vi.stubGlobal("isSecureContext", false);
    state.probe = { ...state.probe };
    await act(async () => root.render(<Entry session={makeSession("sess-2", "Chat B")} />));
    await flush();
    expect(offered?.mode).toBe("explain");
    await act(async () => offered!.onClick());
    await flush();
    expect(host.querySelector('[data-testid="mock-unavailable-dialog"]')?.textContent).toContain("owner-a.example");

    await act(async () => switchOwner("owner-c"));
    await flush();
    expect(host.querySelector('[data-testid="mock-unavailable-dialog"]')).toBeNull();
  });

  it("falls back and tears down an outbound voice call immediately if credentials switch while starting or connecting", async () => {
    const startGate = deferred<unknown>();
    vi.spyOn(voiceCalls, "start").mockImplementation(() => startGate.promise as ReturnType<typeof voiceCalls.start>);

    const session = makeSession("sess-out", "Outbound");
    await act(async () => root.render(<Entry session={session} />));
    await flush();

    // Case 1: credential switches while voiceCalls.start() promise is still pending.
    const outcomes1: string[] = [];
    await act(async () => {
      requestVoiceCall("m1", "sess-out", undefined, {
        callID: "call-1",
        fallbackAfterMs: 10_000,
        onOutcome: (o) => outcomes1.push(o),
      });
    });

    const ended1: unknown[] = [];
    const fakeCall1 = {
      over: false,
      getSnapshot: () => ({ phase: { kind: "live" } }),
      subscribe: () => () => {},
      end: (reason: unknown) => {
        fakeCall1.over = true;
        ended1.push(reason);
      },
    };

    await act(async () => switchOwner("owner-b"));
    await act(async () => startGate.resolve(fakeCall1));
    await flush();
    expect(outcomes1).toEqual(["fallback"]);
    expect(ended1).toHaveLength(1);

    // Case 2: credential switches after voiceCalls.start() resolved while call is still connecting.
    const subs = new Set<() => void>();
    const ended2: unknown[] = [];
    const phase = { kind: "connecting" };
    const fakeCall2 = {
      over: false,
      getSnapshot: () => ({ phase }),
      subscribe: (fn: () => void) => {
        subs.add(fn);
        return () => subs.delete(fn);
      },
      end: (reason: unknown) => {
        fakeCall2.over = true;
        ended2.push(reason);
      },
    };
    vi.spyOn(voiceCalls, "start").mockResolvedValueOnce(fakeCall2 as never);

    const outcomes2: string[] = [];
    await act(async () => {
      requestVoiceCall("m1", "sess-out", undefined, {
        callID: "call-2",
        fallbackAfterMs: 10_000,
        onOutcome: (o) => outcomes2.push(o),
      });
    });
    await flush();
    expect(outcomes2).toEqual([]);

    // Credential switch during connecting must immediately settle fallback, unsubscribe, and end the call.
    await act(async () => switchOwner("owner-c"));
    await flush();
    expect(outcomes2).toEqual(["fallback"]);
    expect(ended2).toHaveLength(1);
    expect(subs.size).toBe(0);
  });

  it("MBT: preserves dialog and outbound call fencing across bounded seeded owner/session interleavings", async () => {
    type Action =
      | { kind: "switchOwner" }
      | { kind: "switchSession" }
      | { kind: "openReplace" }
      | { kind: "confirmReplace" }
      | { kind: "requestOutbound" }
      | { kind: "resolveStart"; id: number; live: boolean };

    interface PendingOutbound {
      id: number;
      owner: string;
      d: Deferred<unknown>;
      outcomes: string[];
      endedCount: number;
    }

    const cov = {
      switchOwnerWhileReplaceOpen: 0,
      switchSessionWhileReplaceOpen: 0,
      confirmReplaceFresh: 0,
      staleReplaceConfirm: 0,
      switchOwnerWhileOutboundPending: 0,
      staleOutboundFallback: 0,
      freshOutboundReady: 0,
    };
    const liveLabel = vi.spyOn(voiceCalls, "liveLabel", "get");

    const runSeed = async (seed: number, steps: number) => {
      liveLabel.mockReturnValue(seed % 2 === 1 ? "Other chat" : null);
      let ownerIdx = 1;
      let sidIdx = 1;
      let nextId = 1;
      let activeOwner = `mbt-s${seed}-o${ownerIdx}`;
      let activeSid = `s${sidIdx}`;
      const pending = new Map<number, PendingOutbound>();
      let staleReadyCount = 0;
      let replaceScope: { owner: string; sid: string; confirm: () => void } | null = null;
      let confirmStarts: Array<{ owner: string; expectedOwner: string; sid: string; expectedSid: string }> = [];

      const confirmStaleReplace = async (wasOpen: boolean) => {
        if (!wasOpen || !replaceScope) return;
        const confirm = replaceScope.confirm;
        await act(async () => confirm());
        await flush();
        cov.staleReplaceConfirm += 1;
      };

      vi.spyOn(voiceCalls, "start").mockImplementation((args) => {
        if (args.callID) {
          const entry = [...pending.values()].find((p) => `call-${p.id}` === args.callID);
          if (entry) return entry.d.promise as ReturnType<typeof voiceCalls.start>;
        }
        confirmStarts.push({ owner: activeOwner, expectedOwner: replaceScope?.owner ?? "", sid: activeSid, expectedSid: replaceScope?.sid ?? "" });
        return Promise.resolve(null);
      });

      interface ModelState {
        owner: string;
        sid: string;
        replaceOpen: boolean;
        pendingIds: number[];
      }

      const model: AsyncMbtModel<
        ModelState,
        Action,
        { replaceOpen: boolean; crossScopeConfirm: boolean; staleReadyCount: number }
      > = {
        name: "voice-parts-credential-fencing",
        async initial() {
          pending.clear();
          staleReadyCount = 0;
          replaceScope = null;
          confirmStarts = [];
          state.replaceConfirm = null;
          state.endedElsewhere = [];
          ownerIdx = 1;
          sidIdx = 1;
          activeOwner = `mbt-s${seed}-o${ownerIdx}`;
          activeSid = `s${sidIdx}`;
          state.awayCalls = [{ id: activeOwner, device: { id: "dev", name: `Phone ${activeOwner}` }, ending: false } as unknown as LiveCall];
          await act(async () => root.unmount());
          root = createRoot(host);
          switchOwner(activeOwner);
          await act(async () => root.render(<Entry session={makeSession(activeSid, `Chat ${activeSid}`)} />));
          await flush();
          return { owner: activeOwner, sid: activeSid, replaceOpen: false, pendingIds: [] };
        },
        actions(s: ModelState, rng: Prng): readonly Action[] {
          const list: Action[] = [{ kind: "switchOwner" }, { kind: "switchSession" }, { kind: "requestOutbound" }];
          if (!s.replaceOpen) list.push({ kind: "openReplace" });
          if (s.replaceOpen) list.push({ kind: "confirmReplace" });
          if (s.pendingIds.length > 0) {
            list.push({ kind: "resolveStart", id: rng.pick(s.pendingIds), live: rng.bool(0.7) });
          }
          return list;
        },
        async step(s: ModelState, action: Action) {
          const next: ModelState = { ...s, pendingIds: [...s.pendingIds] };
          switch (action.kind) {
            case "switchOwner": {
              if (s.replaceOpen) cov.switchOwnerWhileReplaceOpen += 1;
              if (s.pendingIds.some((id) => pending.get(id)?.owner === s.owner)) cov.switchOwnerWhileOutboundPending += 1;
              ownerIdx += 1;
              activeOwner = `mbt-s${seed}-o${ownerIdx}`;
              state.awayCalls = [{ id: activeOwner, device: { id: "dev", name: `Phone ${activeOwner}` }, ending: false } as unknown as LiveCall];
              await act(async () => switchOwner(activeOwner));
              await flush();
              await confirmStaleReplace(s.replaceOpen);
              next.owner = activeOwner;
              next.replaceOpen = false;
              break;
            }
            case "switchSession": {
              if (s.replaceOpen) cov.switchSessionWhileReplaceOpen += 1;
              sidIdx += 1;
              activeSid = `s${sidIdx}`;
              await act(async () => root.render(<Entry session={makeSession(activeSid, `Chat ${activeSid}`)} />));
              await flush();
              next.sid = activeSid;
              next.replaceOpen = false;
              break;
            }
            case "openReplace": {
              await act(async () => offered?.onClick());
              await flush();
              const confirm = state.replaceConfirm;
              expect(confirm).toBeTypeOf("function");
              replaceScope = { owner: activeOwner, sid: activeSid, confirm: confirm! };
              next.replaceOpen = true;
              break;
            }
            case "confirmReplace": {
              const btn = host.querySelector<HTMLButtonElement>('[data-testid="mock-replace-confirm"]')!;
              await act(async () => btn.click());
              await flush();
              next.replaceOpen = false;
              cov.confirmReplaceFresh += 1;
              break;
            }
            case "requestOutbound": {
              const id = nextId++;
              const entry: PendingOutbound = { id, owner: activeOwner, d: deferred<unknown>(), outcomes: [], endedCount: 0 };
              pending.set(id, entry);
              next.pendingIds.push(id);
              await act(async () => {
                requestVoiceCall("m1", activeSid, undefined, {
                  callID: `call-${id}`,
                  fallbackAfterMs: 60_000,
                  onOutcome: (o) => {
                    entry.outcomes.push(o);
                    if (entry.owner !== activeOwner && o === "ready") staleReadyCount += 1;
                  },
                });
              });
              await flush();
              break;
            }
            case "resolveStart": {
              const entry = pending.get(action.id)!;
              next.pendingIds = next.pendingIds.filter((x) => x !== action.id);
              const fakeCall = {
                over: false,
                getSnapshot: () => ({ phase: { kind: action.live ? "live" : "ended" } }),
                subscribe: () => () => {},
                end: () => {
                  fakeCall.over = true;
                  entry.endedCount += 1;
                },
              };
              await act(async () => entry.d.resolve(fakeCall));
              await flush();
              if (entry.owner !== activeOwner) {
                cov.staleOutboundFallback += 1;
              } else if (action.live && entry.outcomes[0] === "ready") {
                cov.freshOutboundReady += 1;
              }
              break;
            }
          }

          const crossScopeConfirm = confirmStarts.some((c) => c.owner !== c.expectedOwner || c.sid !== c.expectedSid);
          return {
            state: next,
            observed: {
              replaceOpen: host.querySelector('[data-testid="mock-replace-dialog"]') !== null,
              crossScopeConfirm,
              staleReadyCount,
            },
          };
        },
        invariants({ stateAfter, observed }) {
          const errs: string[] = [];
          if (observed.replaceOpen !== stateAfter.replaceOpen) {
            errs.push(`replaceOpen=${String(observed.replaceOpen)} expected=${String(stateAfter.replaceOpen)}`);
          }
          if (observed.crossScopeConfirm) errs.push("stale ReplaceDialog start executed under a changed owner or session");
          if (observed.staleReadyCount > 0) errs.push("stale outbound call reported ready after owner switch");
          return errs;
        },
      };

      const res = await runMbtAsync(model, seed, { steps });
      expect(res.ok, res.violation ? JSON.stringify(res.violation) : undefined).toBe(true);
    };

    for (let seed = 1; seed <= 30; seed++) {
      await runSeed(seed, 25);
    }

    expect(cov.switchOwnerWhileReplaceOpen).toBeGreaterThan(0);
    expect(cov.switchSessionWhileReplaceOpen).toBeGreaterThan(0);
    expect(cov.confirmReplaceFresh).toBeGreaterThan(0);
    expect(cov.staleReplaceConfirm).toBeGreaterThan(0);
    expect(cov.switchOwnerWhileOutboundPending).toBeGreaterThan(0);
    expect(cov.staleOutboundFallback).toBeGreaterThan(0);
    expect(cov.freshOutboundReady).toBeGreaterThan(0);
  });
});
