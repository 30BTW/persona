// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../../i18n";
import { setToken } from "../../../lib/api";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../../../test/mbt-engine";
import type { VoiceConversation, VoiceSnapshot } from "../conversation";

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

interface PendingVoiceList {
  id: number;
  extensionID: string;
  owner: string;
  d: Deferred<{ voices: { id: string; name?: string }[]; default?: string }>;
}

const harness = vi.hoisted(() => {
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
  return {
    nextId: 1,
    ownerLabel: "owner-a",
    pendingLists: [] as PendingVoiceList[],
    chosen: [] as Array<{ extensionID: string; voice: string | undefined; owner: string }>,
    menuItems: null as null | Array<{ key: string; children?: () => Promise<Array<{ key: string; label: string; onSelect: () => void }>> }>,
  };
});

vi.mock("../support", async (orig) => ({
  ...(await orig<typeof import("../support")>()),
  listVoices: vi.fn((extensionID: string) => {
    const d = deferred<{ voices: { id: string; name?: string }[]; default?: string }>();
    harness.pendingLists.push({ id: harness.nextId++, extensionID, owner: harness.ownerLabel, d });
    return d.promise;
  }),
  chooseVoice: vi.fn((extensionID: string, voice: string | undefined) => {
    harness.chosen.push({ extensionID, voice, owner: harness.ownerLabel });
  }),
}));

vi.mock("./VoiceAvatarStage", () => ({
  VoiceAvatarStage: () => null,
}));

vi.mock("./avatar-view", () => ({
  useAvatarView: () => ({ available: false, mode: "voice", narrow: false, place: "row", needsRoom: false, posterURL: null }),
  stageHosts: () => ({ side: null, cover: null }),
}));

vi.mock("../../../ui/atoms", async (orig) => {
  const real = await orig<typeof import("../../../ui/atoms")>();
  return {
    ...real,
    Menu: (props: { items: typeof harness.menuItems; onClose: () => void }) => {
      harness.menuItems = props.items;
      return <div data-testid="mock-voice-menu">menu</div>;
    },
  };
});

import { VoiceBar } from "./VoiceBar";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const flush = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function setInputValue(el: HTMLInputElement, value: string) {
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

interface MockCall {
  call: VoiceConversation;
  said: string[];
  changedVoices: string[];
  cues: string[];
  markOver: () => void;
}

function makeCall(extensionID: string, captionText = "Hello"): MockCall {
  const said: string[] = [];
  const changedVoices: string[] = [];
  const cues: string[] = [];
  let over = false;
  const listeners = new Set<() => void>();
  const snap: VoiceSnapshot = {
    phase: { kind: "live", state: "listening" },
    link: "live",
    muted: false,
    runs: [],
    tools: [],
    captions: [{ id: "c1", role: "assistant", text: captionText, final: true }],
    askingID: null,
    notice: null,
    dismissed: new Set(),
    resendable: new Set(),
    mustTapToInterrupt: false,
    model: "rt/m1",
    voice: "warm",
    avatarNegotiated: false,
    avatarEnabled: false,
    avatarState: "off",
    avatarShowing: false,
    avatarMode: "voice",
    avatarVideoSize: null,
    avatarFrameSize: null,
    avatarPosterState: "none",
    avatarPoster: null,
    avatarPosterBackdrop: null,
    avatarBackdrop: null,
  } as unknown as VoiceSnapshot;

  const call = {
    extensionID,
    manager: "mgr-1",
    get over() {
      return over;
    },
    getSnapshot: () => snap,
    subscribe: (fn: () => void) => {
      listeners.add(fn);
      return () => listeners.delete(fn);
    },
    levels: () => ({ input: 0, output: 0 }),
    setMuted: () => {},
    interruptSpeech: () => {},
    say: (text: string) => {
      said.push(text);
    },
    changeVoice: (v: string) => {
      changedVoices.push(v);
    },
    cue: (c: string) => {
      cues.push(c);
    },
    resend: async () => {},
    dismiss: () => {},
    setAvatarMode: () => {},
  } as unknown as VoiceConversation;

  return {
    call,
    said,
    changedVoices,
    cues,
    markOver: () => {
      over = true;
    },
  };
}

let host: HTMLDivElement;
let root: Root;
let tokSeq = 0;

function switchOwner(label: string) {
  harness.ownerLabel = label;
  setToken(`vb-${label}-${++tokSeq}`);
}

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  harness.nextId = 1;
  harness.pendingLists = [];
  harness.chosen = [];
  harness.menuItems = null;
  switchOwner("owner-a");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  localStorage.clear();
  vi.clearAllMocks();
});

describe("VoiceBar credential and call fencing", () => {
  it("closes TypeLine, clears unsent draft text, and closes CaptionsDialog when call or credentials switch", async () => {
    const callA = makeCall("voice-a", "Owner A private caption");
    const callB = makeCall("voice-b", "Owner B caption");

    await act(async () => {
      root.render(
        <VoiceBar call={callA.call} session={undefined} cards={[]} label="Claude" persona="Persona" onStopAgent={() => {}} />,
      );
    });
    await flush();

    // Open More menu and trigger Type a line.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="voice-more"]')!.click());
    await flush();
    const typeEntry = harness.menuItems!.find((m) => m.key === "type") as unknown as { onSelect: () => void };
    await act(async () => typeEntry.onSelect());
    await flush();

    const inputA = document.querySelector<HTMLInputElement>('[data-testid="voice-type-input"]')!;
    expect(inputA).not.toBeNull();
    await act(async () => setInputValue(inputA, "Owner A confidential typed line"));
    expect(inputA.value).toBe("Owner A confidential typed line");

    // Switch to a different call: TypeLine must close and clear its unsent draft!
    await act(async () => {
      root.render(
        <VoiceBar call={callB.call} session={undefined} cards={[]} label="Claude" persona="Persona" onStopAgent={() => {}} />,
      );
    });
    await flush();
    expect(document.querySelector('[data-testid="voice-type-input"]')).toBeNull();

    // Reopening TypeLine on Call B must have an empty input, NEVER Call A's unsent text.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="voice-more"]')!.click());
    await flush();
    const typeEntryB = harness.menuItems!.find((m) => m.key === "type") as unknown as { onSelect: () => void };
    await act(async () => typeEntryB.onSelect());
    await flush();
    const inputB = document.querySelector<HTMLInputElement>('[data-testid="voice-type-input"]')!;
    expect(inputB.value).toBe("");

    // Type under Call B and switch credentials: dialog must close and menu must close.
    await act(async () => setInputValue(inputB, "Owner A draft on B"));
    await act(async () => switchOwner("owner-b"));
    await flush();
    expect(document.querySelector('[data-testid="voice-type-input"]')).toBeNull();
    expect(host.querySelector('[data-testid="mock-voice-menu"]')).toBeNull();
  });

  it("drops stale listVoices submenu results and blocks stale voice selection after credential switch or call end", async () => {
    const callA = makeCall("voice-a");
    await act(async () => {
      root.render(
        <VoiceBar call={callA.call} session={undefined} cards={[]} label="Claude" persona="Persona" onStopAgent={() => {}} />,
      );
    });
    await flush();

    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="voice-more"]')!.click());
    await flush();
    const voiceEntry = harness.menuItems!.find((m) => m.key === "voice")!;
    const itemsPromise = voiceEntry.children!();
    const reqA = harness.pendingLists[0]!;
    expect(reqA).toBeDefined();

    // Switch credentials while listVoices is in flight: resolving reqA must yield empty items.
    await act(async () => switchOwner("owner-b"));
    await flush();
    reqA.d.resolve({ voices: [{ id: "stale-voice", name: "Stale Voice" }], default: "stale-voice" });
    const resolvedAfterSwitch = await itemsPromise;
    expect(resolvedAfterSwitch).toEqual([]);

    // Now load voices under Owner B, then switch credentials BEFORE clicking an already-rendered voice item.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="voice-more"]')!.click());
    await flush();
    const voiceEntryB = harness.menuItems!.find((m) => m.key === "voice")!;
    const itemsPromiseB = voiceEntryB.children!();
    const reqB = harness.pendingLists[1]!;
    reqB.d.resolve({ voices: [{ id: "warm-b", name: "Warm B" }], default: "warm-b" });
    const itemsB = await itemsPromiseB;
    expect(itemsB).toHaveLength(1);

    await act(async () => switchOwner("owner-c"));
    await flush();
    itemsB[0]!.onSelect();
    expect(harness.chosen).toEqual([]);
    expect(callA.changedVoices).toEqual([]);
  });

  it("MBT: preserves TypeLine draft isolation and voice submenu fencing across bounded seeded interleavings", async () => {
    type Action =
      | { kind: "switchOwner" }
      | { kind: "switchCall" }
      | { kind: "openAndType" }
      | { kind: "loadVoices" }
      | { kind: "settleVoices"; id: number };

    interface PendingSubmenu {
      id: number;
      owner: string;
      callRef: MockCall;
      promise: Promise<Array<{ key: string; label: string; onSelect: () => void }>>;
    }

    const cov = {
      switchOwnerWhileTyping: 0,
      switchCallWhileTyping: 0,
      staleSubmenuDropped: 0,
      staleSubmenuSelectBlocked: 0,
      freshVoiceSelected: 0,
    };

    const runSeed = async (seed: number, steps: number) => {
      let ownerIdx = 1;
      let callIdx = 1;
      let activeOwner = `mbt-s${seed}-o${ownerIdx}`;
      let activeCall = makeCall(`ext-${callIdx}`);
      const pending = new Map<number, PendingSubmenu>();
      const resolvedStale: Array<{ owner: string; callRef: MockCall; onSelect: () => void }> = [];

      interface ModelState {
        owner: string;
        callId: number;
        typingOpen: boolean;
        pendingIds: number[];
      }

      const model: AsyncMbtModel<
        ModelState,
        Action,
        { typingOpen: boolean; typedValue: string | null; crossOwnerVoiceCount: number }
      > = {
        name: "voice-bar-credential-fencing",
        async initial() {
          harness.pendingLists = [];
          harness.chosen = [];
          harness.menuItems = null;
          pending.clear();
          resolvedStale.length = 0;
          ownerIdx = 1;
          callIdx = 1;
          activeOwner = `mbt-s${seed}-o${ownerIdx}`;
          activeCall = makeCall(`ext-${callIdx}`);
          await act(async () => root.unmount());
          root = createRoot(host);
          switchOwner(activeOwner);
          await act(async () => {
            root.render(
              <VoiceBar call={activeCall.call} session={undefined} cards={[]} label="Claude" persona="Persona" onStopAgent={() => {}} />,
            );
          });
          await flush();
          return { owner: activeOwner, callId: callIdx, typingOpen: false, pendingIds: [] };
        },
        actions(s: ModelState, rng: Prng): readonly Action[] {
          const list: Action[] = [{ kind: "switchOwner" }, { kind: "switchCall" }, { kind: "loadVoices" }];
          if (!s.typingOpen) list.push({ kind: "openAndType" });
          if (s.pendingIds.length > 0) list.push({ kind: "settleVoices", id: rng.pick(s.pendingIds) });
          return list;
        },
        async step(s: ModelState, action: Action) {
          const next: ModelState = { ...s, pendingIds: [...s.pendingIds] };
          switch (action.kind) {
            case "switchOwner": {
              if (s.typingOpen) cov.switchOwnerWhileTyping += 1;
              ownerIdx += 1;
              activeOwner = `mbt-s${seed}-o${ownerIdx}`;
              await act(async () => switchOwner(activeOwner));
              await flush();
              // Attempt clicking any stale resolved submenu items from previous owners.
              for (const stale of resolvedStale) {
                if (stale.owner !== activeOwner) {
                  stale.onSelect();
                  cov.staleSubmenuSelectBlocked += 1;
                }
              }
              next.owner = activeOwner;
              next.typingOpen = false;
              break;
            }
            case "switchCall": {
              if (s.typingOpen) cov.switchCallWhileTyping += 1;
              activeCall.markOver();
              callIdx += 1;
              activeCall = makeCall(`ext-${callIdx}`);
              await act(async () => {
                root.render(
                  <VoiceBar call={activeCall.call} session={undefined} cards={[]} label="Claude" persona="Persona" onStopAgent={() => {}} />,
                );
              });
              await flush();
              next.callId = callIdx;
              next.typingOpen = false;
              break;
            }
            case "openAndType": {
              await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="voice-more"]')!.click());
              await flush();
              const typeEntry = harness.menuItems!.find((m) => m.key === "type") as unknown as { onSelect: () => void };
              await act(async () => typeEntry.onSelect());
              await flush();
              const input = document.querySelector<HTMLInputElement>('[data-testid="voice-type-input"]')!;
              await act(async () => setInputValue(input, `draft:${s.owner}:${s.callId}`));
              next.typingOpen = true;
              break;
            }
            case "loadVoices": {
              await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="voice-more"]')!.click());
              await flush();
              const voiceEntry = harness.menuItems!.find((m) => m.key === "voice")!;
              const beforeLen = harness.pendingLists.length;
              const p = voiceEntry.children!();
              if (harness.pendingLists.length > beforeLen) {
                const req = harness.pendingLists[harness.pendingLists.length - 1]!;
                pending.set(req.id, { id: req.id, owner: activeOwner, callRef: activeCall, promise: p });
                next.pendingIds.push(req.id);
              }
              break;
            }
            case "settleVoices": {
              const entry = pending.get(action.id)!;
              pending.delete(action.id);
              next.pendingIds = next.pendingIds.filter((x) => x !== action.id);
              const req = harness.pendingLists.find((r) => r.id === action.id)!;
              const voiceId = `v-${entry.owner}`;
              req.d.resolve({ voices: [{ id: voiceId, name: voiceId }], default: voiceId });
              const items = await entry.promise;
              const isFresh = entry.owner === activeOwner && entry.callRef === activeCall && !entry.callRef.call.over;
              if (!isFresh) {
                if (items.length === 0) cov.staleSubmenuDropped += 1;
              } else if (items.length === 1) {
                resolvedStale.push({ owner: entry.owner, callRef: entry.callRef, onSelect: items[0]!.onSelect });
                items[0]!.onSelect();
                cov.freshVoiceSelected += 1;
              }
              break;
            }
          }

          const input = document.querySelector<HTMLInputElement>('[data-testid="voice-type-input"]');
          const crossOwnerVoiceCount = harness.chosen.filter((c) => c.voice !== `v-${c.owner}`).length;
          return {
            state: next,
            observed: {
              typingOpen: input !== null,
              typedValue: input?.value ?? null,
              crossOwnerVoiceCount,
            },
          };
        },
        invariants({ stateAfter, observed }) {
          const errs: string[] = [];
          if (observed.typingOpen !== stateAfter.typingOpen) {
            errs.push(`typingOpen=${String(observed.typingOpen)} expected=${String(stateAfter.typingOpen)}`);
          }
          if (observed.typingOpen && observed.typedValue !== `draft:${stateAfter.owner}:${stateAfter.callId}`) {
            errs.push(`typedValue=${String(observed.typedValue)} leaked from another owner/call`);
          }
          if (observed.crossOwnerVoiceCount > 0) {
            errs.push(`cross-owner voice selection wrote ${observed.crossOwnerVoiceCount} stale voice(s)`);
          }
          return errs;
        },
      };

      const res = await runMbtAsync(model, seed, { steps });
      expect(res.ok, res.violation ? JSON.stringify(res.violation) : undefined).toBe(true);
    };

    for (let seed = 1; seed <= 30; seed++) {
      await runSeed(seed, 25);
    }

    expect(cov.switchOwnerWhileTyping).toBeGreaterThan(0);
    expect(cov.switchCallWhileTyping).toBeGreaterThan(0);
    expect(cov.staleSubmenuDropped).toBeGreaterThan(0);
    expect(cov.staleSubmenuSelectBlocked).toBeGreaterThan(0);
    expect(cov.freshVoiceSelected).toBeGreaterThan(0);
  });
});
