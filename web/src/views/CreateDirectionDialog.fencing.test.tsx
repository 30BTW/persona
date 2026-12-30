// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../i18n";
import { credentialOwner, setToken } from "../lib/api";
import type { Direction } from "../lib/direction-tree";
import { createPrng } from "../test/mbt-engine";
import type { Session } from "../lib/types";
import { CreateDirectionDialog, type CreateDirectionDialogDeps } from "./CreateDirectionDialog";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (err: unknown) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (err: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

const dir = (id: string, name: string): Direction => ({
  id,
  name,
  counts: { working: 0, needs_you: 0, stuck: 0, review: 0 },
  running: false,
  tasks: [],
});

const makeSession = (id: string, manager?: string): Session => ({
  machine_id: "m1",
  session_id: id,
  title: "",
  cwd: "/work",
  status: "idle",
  state: "idle",
  assistant: true,
  ...(manager ? { manager } : {}),
});

function setNativeValue(el: HTMLInputElement | HTMLTextAreaElement, value: string) {
  const proto = el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
  const setter = Object.getOwnPropertyDescriptor(proto, "value")?.set;
  setter?.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

const flush = async (ticks = 6) => {
  for (let i = 0; i < ticks; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

describe("CreateDirectionDialog concurrency, credential-owner, and cleanup fencing", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(async () => {
    await initI18n("en");
    setToken("tok-hub-a", "id-a");
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    act(() => root.unmount());
    host.remove();
    document.body.innerHTML = "";
    vi.restoreAllMocks();
    await initI18n("zh-Hans");
  });

  const nameInput = () => document.querySelector<HTMLInputElement>("[data-create-direction-name]")!;
  const promptInput = () => document.querySelector<HTMLTextAreaElement>("[data-create-direction-prompt]")!;
  const submitButton = () => document.querySelector<HTMLButtonElement>("[data-create-direction-submit]");
  const retryButton = () => document.querySelector<HTMLButtonElement>("[data-create-direction-retry]");
  const cleanupEndButton = (id: string) =>
    document.querySelector<HTMLButtonElement>(`[data-direction-cleanup-end="${id}"]`);
  const cleanupConfirmButton = (id: string) =>
    document.querySelector<HTMLButtonElement>(`[data-direction-cleanup-confirm="${id}"]`);

  it("fences noteConversation, upsertSession, noteSent, makeDirection, and draft state across credentialOwner switches", async () => {
    const startGate = deferred<{ session: Session }>();
    const deps: CreateDirectionDialogDeps = {
      startConversation: vi.fn(() => startGate.promise),
      makeDirection: vi.fn().mockResolvedValue({}),
      noteConversation: vi.fn(),
      upsertSession: vi.fn(),
      noteSent: vi.fn(),
      refresh: vi.fn().mockResolvedValue(undefined),
      navigate: vi.fn(),
      notify: vi.fn(),
    };
    const onClose = vi.fn();

    await act(async () => {
      root.render(
        <CreateDirectionDialog
          open
          onClose={onClose}
          directions={[]}
          directionLimit={10}
          pinnedIds={[]}
          manager="ops"
          deps={deps}
        />,
      );
    });
    await flush();

    act(() => {
      setNativeValue(nameInput(), "Hub A Plan");
      setNativeValue(promptInput(), "Hub A secret prompt");
    });
    await act(async () => {
      submitButton()!.click();
    });
    expect(deps.startConversation).toHaveBeenCalledTimes(1);

    // Switch credential owner while startConversation is in flight.
    await act(async () => {
      setToken("tok-hub-b", "id-b");
    });
    await flush();

    // Draft and busy state must reset immediately on hub switch.
    expect(nameInput().value).toBe("");
    expect(promptInput().value).toBe("");

    // Late resolution of Hub A startConversation MUST NOT write into Hub B stores, call /make, or navigate.
    await act(async () => {
      startGate.resolve({ session: makeSession("hub-a-sess", "ops") });
    });
    await flush();

    expect(deps.noteConversation).not.toHaveBeenCalled();
    expect(deps.upsertSession).not.toHaveBeenCalled();
    expect(deps.noteSent).not.toHaveBeenCalled();
    expect(deps.makeDirection).not.toHaveBeenCalled();
    expect(deps.refresh).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();
    expect(deps.navigate).not.toHaveBeenCalled();
  });

  it("prevents cross-manager store pollution while preserving same-owner/same-manager recording after local unmount", async () => {
    const crossMgrGate = deferred<{ session: Session }>();
    const unmountGate = deferred<{ session: Session }>();
    let callIdx = 0;
    const deps: CreateDirectionDialogDeps = {
      startConversation: vi.fn(() => {
        callIdx += 1;
        return callIdx === 1 ? crossMgrGate.promise : unmountGate.promise;
      }),
      makeDirection: vi.fn().mockResolvedValue({}),
      noteConversation: vi.fn(),
      upsertSession: vi.fn(),
      noteSent: vi.fn(),
      refresh: vi.fn().mockResolvedValue(undefined),
      navigate: vi.fn(),
      notify: vi.fn(),
    };
    const onClose = vi.fn();

    // 1. Cross-manager switch ("alpha" -> "beta") MUST NOT call noteConversation/upsertSession/noteSent.
    await act(async () => {
      root.render(
        <CreateDirectionDialog
          open
          onClose={onClose}
          directions={[]}
          directionLimit={10}
          pinnedIds={[]}
          manager="alpha"
          deps={deps}
        />,
      );
    });
    await flush();
    act(() => {
      setNativeValue(nameInput(), "Alpha Dir");
      setNativeValue(promptInput(), "Alpha prompt");
    });
    await act(async () => {
      submitButton()!.click();
    });
    await act(async () => {
      root.render(
        <CreateDirectionDialog
          open
          onClose={onClose}
          directions={[]}
          directionLimit={10}
          pinnedIds={[]}
          manager="beta"
          deps={deps}
        />,
      );
    });
    await act(async () => {
      crossMgrGate.resolve({ session: makeSession("sess-alpha") });
    });
    await flush();

    expect(deps.noteConversation).not.toHaveBeenCalled();
    expect(deps.upsertSession).not.toHaveBeenCalled();
    expect(deps.noteSent).not.toHaveBeenCalled();
    expect(deps.makeDirection).not.toHaveBeenCalled();

    // 2. Local unmount on the SAME hub and manager preserves session recording while dropping UI navigation/close.
    act(() => {
      setNativeValue(nameInput(), "Beta Dir");
      setNativeValue(promptInput(), "Beta prompt");
    });
    await act(async () => {
      submitButton()!.click();
    });
    act(() => root.unmount());
    await act(async () => {
      unmountGate.resolve({ session: makeSession("sess-beta") });
    });
    await flush();

    expect(deps.noteConversation).toHaveBeenCalledWith("sess-beta", "beta");
    expect(deps.upsertSession).toHaveBeenCalledWith({ ...makeSession("sess-beta"), manager: "beta" });
    expect(deps.noteSent).toHaveBeenCalledWith("m1", "sess-beta", { text: "Beta prompt" });
    expect(deps.makeDirection).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();
    expect(deps.navigate).not.toHaveBeenCalled();

    root = createRoot(host);
  });

  it("synchronously single-flights cleanup confirm clicks and prevents stale cleanup finally from clearing a newer epoch's busy state", async () => {
    const endEpoch1 = deferred<unknown>();
    const endEpoch2 = deferred<unknown>();
    const endCalls: Array<{ id: string; manager?: string }> = [];
    const deps: CreateDirectionDialogDeps = {
      endDirection: vi.fn((id: string, headers?: HeadersInit) => {
        const mgr = new Headers(headers).get("X-Persona-Manager") ?? undefined;
        endCalls.push({ id, manager: mgr });
        return endCalls.length === 1 ? endEpoch1.promise : endEpoch2.promise;
      }),
      refresh: vi.fn().mockResolvedValue(undefined),
      notify: vi.fn(),
    };

    const dirsA = [dir("a1", "Alpha 1"), dir("a2", "Alpha 2")];
    const dirsB = [dir("b1", "Beta 1"), dir("b2", "Beta 2")];

    await act(async () => {
      root.render(
        <CreateDirectionDialog
          open
          onClose={vi.fn()}
          directions={dirsA}
          directionLimit={2}
          pinnedIds={[]}
          manager="alpha"
          deps={deps}
        />,
      );
    });
    await flush();

    // Open confirm for a1, then double-click confirm in the same tick -> MUST send only 1 endDirection.
    act(() => {
      cleanupEndButton("a1")!.click();
    });
    await act(async () => {
      cleanupConfirmButton("a1")!.click();
      cleanupConfirmButton("a1")!.click();
    });
    expect(endCalls).toEqual([{ id: "a1", manager: "alpha" }]);

    // Switch to manager "beta" (Epoch 2) and start ending b1.
    await act(async () => {
      root.render(
        <CreateDirectionDialog
          open
          onClose={vi.fn()}
          directions={dirsB}
          directionLimit={2}
          pinnedIds={[]}
          manager="beta"
          deps={deps}
        />,
      );
    });
    await flush();
    act(() => {
      cleanupEndButton("b1")!.click();
    });
    await act(async () => {
      cleanupConfirmButton("b1")!.click();
    });
    expect(endCalls).toHaveLength(2);
    expect(cleanupConfirmButton("b1")!.disabled).toBe(true);

    // Epoch 1's endDirection resolves late -> MUST NOT clear Epoch 2's busy lock, toast, or refresh!
    await act(async () => {
      endEpoch1.resolve({});
    });
    await flush();

    expect(cleanupConfirmButton("b1")!.disabled).toBe(true);
    expect(deps.notify).not.toHaveBeenCalled();
    expect(deps.refresh).not.toHaveBeenCalled();

    // A duplicate click while b1 is still ending must remain blocked.
    await act(async () => {
      cleanupConfirmButton("b1")!.click();
    });
    expect(endCalls).toHaveLength(2);

    // Finish Epoch 2's cleanup cleanly.
    await act(async () => {
      endEpoch2.resolve({});
    });
    await flush();
    expect(deps.notify).toHaveBeenCalledWith(t("conversation-menu.leader_ended", { title: "Beta 1" }), "ok");
    expect(deps.refresh).toHaveBeenCalledTimes(1);
  });

  it("enforces single-flight create/cleanup and zero cross-owner/cross-manager leaks under seeded random interleavings", { timeout: 20_000 }, async () => {
    const SEEDS = 16;
    const STEPS = 85;

    let currentStartsSettled = 0;
    let staleStartsSettled = 0;
    let currentMakesSettled = 0;
    let staleMakesSettled = 0;
    let currentEndsSettled = 0;
    let staleEndsSettled = 0;
    let blockedDuplicates = 0;
    let ownerSwitches = 0;
    let managerSwitches = 0;

    for (let seed = 1; seed <= SEEDS; seed++) {
      const prng = createPrng(seed * 9001);
      let open = true;
      let manager: "alpha" | "beta" = "alpha";
      let hub: "H1" | "H2" = "H1";
      let limit = seed % 2 === 0 ? 5 : 2;
      setToken(`tok-${seed}-H1`, `id-${seed}-0`);

      interface StartFlight {
        id: number;
        owner: string;
        manager: string;
        epoch: number;
        gate: Deferred<{ session: Session }>;
        settled: boolean;
      }
      interface MakeFlight {
        id: number;
        owner: string;
        manager: string;
        epoch: number;
        sessionId: string;
        gate: Deferred<unknown>;
        settled: boolean;
      }
      interface EndFlight {
        id: number;
        owner: string;
        manager: string;
        epoch: number;
        dirId: string;
        gate: Deferred<unknown>;
        settled: boolean;
      }

      let modelEpoch = 0;
      let nextId = 0;
      const starts: StartFlight[] = [];
      const makes: MakeFlight[] = [];
      const ends: EndFlight[] = [];

      const onClose = vi.fn();
      const navigate = vi.fn();
      const notify = vi.fn();
      const noteConversation = vi.fn();
      const upsertSession = vi.fn();
      const noteSent = vi.fn();
      const refresh = vi.fn().mockResolvedValue(undefined);

      const deps: CreateDirectionDialogDeps = {
        startConversation: vi.fn((_body, headers) => {
          const mgr = new Headers(headers).get("X-Persona-Manager") ?? "";
          const active = [
            ...starts.filter((f) => !f.settled && f.epoch === modelEpoch),
            ...makes.filter((f) => !f.settled && f.epoch === modelEpoch),
            ...ends.filter((f) => !f.settled && f.epoch === modelEpoch),
          ];
          expect(active.length).toBe(0);
          const gate = deferred<{ session: Session }>();
          starts.push({ id: ++nextId, owner: credentialOwner(), manager: mgr, epoch: modelEpoch, gate, settled: false });
          return gate.promise;
        }),
        makeDirection: vi.fn((sessionId, _body, headers) => {
          const mgr = new Headers(headers).get("X-Persona-Manager") ?? "";
          expect(credentialOwner()).toBe(credentialOwner());
          expect(mgr).toBe(manager);
          const gate = deferred<unknown>();
          makes.push({ id: ++nextId, owner: credentialOwner(), manager: mgr, epoch: modelEpoch, sessionId, gate, settled: false });
          return gate.promise;
        }),
        endDirection: vi.fn((dirId, headers) => {
          const mgr = new Headers(headers).get("X-Persona-Manager") ?? "";
          const active = [
            ...starts.filter((f) => !f.settled && f.epoch === modelEpoch),
            ...makes.filter((f) => !f.settled && f.epoch === modelEpoch),
            ...ends.filter((f) => !f.settled && f.epoch === modelEpoch),
          ];
          expect(active.length).toBe(0);
          const gate = deferred<unknown>();
          ends.push({ id: ++nextId, owner: credentialOwner(), manager: mgr, epoch: modelEpoch, dirId, gate, settled: false });
          return gate.promise;
        }),
        noteConversation,
        upsertSession,
        noteSent,
        refresh,
        navigate,
        notify,
      };

      const dirsFor = (mgr: string) => [dir(`${mgr}-d1`, `${mgr} 1`), dir(`${mgr}-d2`, `${mgr} 2`)];

      const renderCurrent = async () => {
        await act(async () => {
          root.render(
            <CreateDirectionDialog
              open={open}
              onClose={onClose}
              directions={dirsFor(manager)}
              directionLimit={limit}
              pinnedIds={[]}
              manager={manager}
              deps={deps}
            />,
          );
        });
      };

      await renderCurrent();

      for (let step = 0; step < STEPS; step++) {
        const curOwner = credentialOwner();
        const isCurrentFlight = (f: { epoch: number; owner: string; manager: string }) =>
          open && f.epoch === modelEpoch && f.owner === curOwner && f.manager === manager;
        const isSameScope = (f: { owner: string; manager: string }) =>
          f.owner === curOwner && f.manager === manager;

        const pendingStarts = starts.filter((f) => !f.settled);
        const pendingMakes = makes.filter((f) => !f.settled);
        const pendingEnds = ends.filter((f) => !f.settled);

        const settleStart = async () => {
          const stale = pendingStarts.filter((f) => !isCurrentFlight(f));
          const live = pendingStarts.filter((f) => isCurrentFlight(f));
          const f = stale.length > 0 && (live.length === 0 || prng.next() < 0.45) ? prng.pick(stale) : prng.pick(live);
          const wasCurrent = isCurrentFlight(f);
          const wasSameScope = isSameScope(f);
          f.settled = true;

          const beforeNote = noteConversation.mock.calls.length;
          const beforeMakes = makes.length;
          await act(async () => {
            if (prng.next() < 0.8) f.gate.resolve({ session: makeSession(`s-${f.id}`, f.manager) });
            else f.gate.reject(new Error(`start-err-${f.id}`));
          });
          await flush(4);

          if (wasCurrent) {
            currentStartsSettled += 1;
          } else {
            staleStartsSettled += 1;
            expect(makes.length - beforeMakes).toBe(0);
            if (!wasSameScope) {
              expect(noteConversation.mock.calls.length - beforeNote).toBe(0);
            }
          }
        };

        const settleMake = async () => {
          const stale = pendingMakes.filter((f) => !isCurrentFlight(f));
          const live = pendingMakes.filter((f) => isCurrentFlight(f));
          const f = stale.length > 0 && (live.length === 0 || prng.next() < 0.45) ? prng.pick(stale) : prng.pick(live);
          const wasCurrent = isCurrentFlight(f);
          const wasSameScope = isSameScope(f);
          f.settled = true;

          const beforeClose = onClose.mock.calls.length;
          const beforeNav = navigate.mock.calls.length;
          const beforeRefresh = refresh.mock.calls.length;
          await act(async () => {
            if (prng.next() < 0.6) f.gate.resolve({ id: f.sessionId });
            else f.gate.reject(new Error(`make-err-${f.id}`));
          });
          await flush(4);

          if (wasCurrent) {
            currentMakesSettled += 1;
          } else {
            staleMakesSettled += 1;
            expect(onClose.mock.calls.length - beforeClose).toBe(0);
            expect(navigate.mock.calls.length - beforeNav).toBe(0);
            if (!wasSameScope) {
              expect(refresh.mock.calls.length - beforeRefresh).toBe(0);
            }
          }
        };

        const settleEnd = async () => {
          const stale = pendingEnds.filter((f) => !isCurrentFlight(f));
          const live = pendingEnds.filter((f) => isCurrentFlight(f));
          const f = stale.length > 0 && (live.length === 0 || prng.next() < 0.45) ? prng.pick(stale) : prng.pick(live);
          const wasCurrent = isCurrentFlight(f);
          const wasSameScope = isSameScope(f);
          f.settled = true;

          const beforeNotify = notify.mock.calls.length;
          const beforeRefresh = refresh.mock.calls.length;
          await act(async () => {
            if (prng.next() < 0.75) f.gate.resolve({});
            else f.gate.reject(new Error(`end-err-${f.id}`));
          });
          await flush(4);

          if (wasCurrent) {
            currentEndsSettled += 1;
          } else {
            staleEndsSettled += 1;
            expect(notify.mock.calls.length - beforeNotify).toBe(0);
            if (!wasSameScope) {
              expect(refresh.mock.calls.length - beforeRefresh).toBe(0);
            }
          }
        };

        const trySubmit = async () => {
          if (limit === 2) {
            limit = 5;
            await renderCurrent();
          }
          const input = document.querySelector<HTMLInputElement>("[data-create-direction-name]");
          if (input && !input.disabled && !input.value) {
            act(() => setNativeValue(input, `Dir ${step}`));
          }
          const btn = retryButton() ?? submitButton();
          if (btn && !btn.disabled) {
            const beforeOps = starts.length + makes.length;
            const burst = prng.next() < 0.65 ? 2 : 1;
            await act(async () => {
              for (let k = 0; k < burst; k++) btn.click();
            });
            expect(starts.length + makes.length - beforeOps).toBe(1);
            if (burst === 2) blockedDuplicates += 1;
          }
        };

        const tryCleanup = async () => {
          if (limit !== 2) {
            limit = 2;
            await renderCurrent();
          }
          const confirmBtn = document.querySelector<HTMLButtonElement>("[data-direction-cleanup-confirm]");
          const endBtn = document.querySelector<HTMLButtonElement>("[data-direction-cleanup-end]");
          if (confirmBtn && !confirmBtn.disabled) {
            const beforeEnds = ends.length;
            const burst = prng.next() < 0.65 ? 2 : 1;
            await act(async () => {
              for (let k = 0; k < burst; k++) confirmBtn.click();
            });
            expect(ends.length - beforeEnds).toBe(1);
            if (burst === 2) blockedDuplicates += 1;
          } else if (endBtn && !endBtn.disabled) {
            act(() => endBtn.click());
            const cBtn = document.querySelector<HTMLButtonElement>("[data-direction-cleanup-confirm]");
            if (cBtn && !cBtn.disabled) {
              const beforeEnds = ends.length;
              const burst = prng.next() < 0.65 ? 2 : 1;
              await act(async () => {
                for (let k = 0; k < burst; k++) cBtn.click();
              });
              expect(ends.length - beforeEnds).toBe(1);
              if (burst === 2) blockedDuplicates += 1;
            }
          }
        };

        const switchOwner = async () => {
          hub = hub === "H1" ? "H2" : "H1";
          ownerSwitches += 1;
          modelEpoch += 1;
          await act(async () => {
            setToken(`tok-${seed}-${hub}-${step}`, `id-${seed}-${step}`);
          });
          await flush(2);
        };

        const switchManager = async () => {
          manager = manager === "alpha" ? "beta" : "alpha";
          managerSwitches += 1;
          modelEpoch += 1;
          await renderCurrent();
          await flush(2);
        };

        const toggleOpen = async () => {
          open = !open;
          if (open) modelEpoch += 1;
          await renderCurrent();
          await flush(2);
        };

        const actions: Array<() => Promise<void>> = [];
        if (pendingStarts.length > 0) actions.push(settleStart, settleStart);
        if (pendingMakes.length > 0) actions.push(settleMake, settleMake);
        if (pendingEnds.length > 0) actions.push(settleEnd, settleEnd);
        if (open) actions.push(trySubmit, tryCleanup);
        actions.push(switchOwner, switchManager, toggleOpen);
        await prng.pick(actions)();
      }

      act(() => root.unmount());
      // Switch hub after unmount and settle remaining flights -> zero cross-owner leaks.
      setToken(`tok-${seed}-after-unmount`, `id-${seed}-end`);
      const beforeEndClose = onClose.mock.calls.length;
      const beforeEndNav = navigate.mock.calls.length;
      const beforeEndNote = noteConversation.mock.calls.length;
      for (const f of starts) {
        if (!f.settled) {
          f.settled = true;
          f.gate.resolve({ session: makeSession(`late-${f.id}`, f.manager) });
        }
      }
      for (const f of makes) {
        if (!f.settled) {
          f.settled = true;
          f.gate.resolve({});
        }
      }
      for (const f of ends) {
        if (!f.settled) {
          f.settled = true;
          f.gate.resolve({});
        }
      }
      await flush(3);
      expect(onClose.mock.calls.length).toBe(beforeEndClose);
      expect(navigate.mock.calls.length).toBe(beforeEndNav);
      expect(noteConversation.mock.calls.length).toBe(beforeEndNote);

      root = createRoot(host);
    }

    expect(currentStartsSettled).toBeGreaterThanOrEqual(15);
    expect(staleStartsSettled).toBeGreaterThanOrEqual(8);
    expect(currentMakesSettled).toBeGreaterThanOrEqual(8);
    expect(staleMakesSettled).toBeGreaterThanOrEqual(4);
    expect(currentEndsSettled).toBeGreaterThanOrEqual(10);
    expect(staleEndsSettled).toBeGreaterThanOrEqual(5);
    expect(blockedDuplicates).toBeGreaterThanOrEqual(15);
    expect(ownerSwitches).toBeGreaterThanOrEqual(15);
    expect(managerSwitches).toBeGreaterThanOrEqual(15);
  });
});
