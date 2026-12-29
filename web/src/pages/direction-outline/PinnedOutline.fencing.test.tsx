// @vitest-environment jsdom
// Credential-fencing regression tests for outline-pin.ts and PinnedOutline.tsx.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { credentialOwner, setPairedToken, setToken } from "../../lib/api";
import { parseOutlineAnswer, type OutlineAnswer, type OutlineClient, type OutlineQuery } from "../../lib/overview-outline";
import { runMbtAsync, type AsyncMbtModel } from "../../test/mbt-engine";

const navigateMock = vi.hoisted(() => vi.fn());
const storeState = vi.hoisted(() => ({ current: { assistant: { main: "main-1", leaders: ["dir-1", "dir-2"] } } as Record<string, unknown> }));
vi.mock("../../lib/router", async (original) => ({
  ...(await original<typeof import("../../lib/router")>()),
  navigate: navigateMock,
}));
vi.mock("../../lib/store", () => ({
  useStore: (pick: (s: unknown) => unknown) => pick(storeState.current),
}));

import { PinnedOutline } from "./PinnedOutline";
import { outlineChanged, outlinePin, resetOutlinePinForTest, setOutlineOpen } from "./outline-pin";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
let host: HTMLDivElement;

beforeAll(async () => {
  await initI18n("en");
});

beforeEach(() => {
  localStorage.clear();
  setToken("owner-a");
  resetOutlinePinForTest();
  navigateMock.mockReset();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  localStorage.clear();
});

const render = async (node: React.ReactNode) => act(async () => { root.render(node); });
const bar = () => host.querySelector('[data-pinned-outline="closed"]');
const panel = () => host.querySelector('[data-pinned-outline="open"]');

function answerOf(tag: string, count: number): OutlineAnswer {
  const nodes = Array.from({ length: count }, (_, i) => ({
    id: `${tag}-n${i}`,
    direction_id: "dir-1",
    kind: "question",
    source_kind: "chat",
    title: `${tag} item ${i}`,
    status: "concluded",
    revision: 1,
    read: false,
    source_conversation_id: "dir-1",
    source_message_anchor: `segment:${tag}:${i}`,
  }));
  return parseOutlineAnswer({
    group_by: "day",
    view: "all",
    today: "2026-12-25",
    sections: count ? [{ key: "today", nodes: [{ id: `${tag}-g`, kind: "group", title: `${tag} group`, children: nodes }] }] : [],
    counts: { all: count, unread: count, read: 0, active_blocked: 0, cleared: 0 },
  });
}

function setTokenCrossTab(token: string) {
  localStorage.setItem("persona.token", token);
  window.dispatchEvent(new StorageEvent("storage", { key: "persona.token", newValue: token, storageArea: localStorage }));
}

describe("PinnedOutline and outline-pin credential fencing", () => {
  it("resets outline pins, refresh counters, persisted choices, and auto-open latch across in-tab and cross-tab credential switches", async () => {
    const itemsByOwner = new Map<string, { tag: string; count: number }>();
    const queries: Array<{ owner: string; q: OutlineQuery }> = [];
    const client = {
      list: vi.fn(async (q: OutlineQuery) => {
        const owner = credentialOwner();
        queries.push({ owner, q });
        const spec = itemsByOwner.get(owner) ?? { tag: "default", count: 0 };
        return answerOf(spec.tag, spec.count);
      }),
      prompt: vi.fn(),
    } as unknown as OutlineClient;

    const ownerA = credentialOwner();
    itemsByOwner.set(ownerA, { tag: "OwnerA", count: 2 });

    await render(<PinnedOutline conversation="main-1" main onOpen={() => {}} client={client} />);
    expect(panel()).not.toBeNull();
    expect(panel()?.textContent).toContain("OwnerA item 0");

    // Owner A explicitly closes the pinned outline and bumps refresh counter.
    await act(async () => {
      (host.querySelector('[aria-label="Close outline"]') as HTMLElement).click();
    });
    expect(outlinePin("main-1")).toBe("closed");
    expect(localStorage.getItem("persona.outline.pin.main-1")).toBe("closed");
    await act(async () => {
      outlineChanged("main-1");
    });

    // Switch in-tab to Owner B (who has 2 items): Owner A's "closed" pin must NOT suppress Owner B's auto-open!
    await act(async () => {
      setToken("owner-b");
      itemsByOwner.set(credentialOwner(), { tag: "OwnerB", count: 2 });
    });
    expect(outlinePin("main-1")).toBe("auto");
    expect(localStorage.getItem("persona.outline.pin.main-1")).toBeNull();
    expect(panel()).not.toBeNull();
    expect(panel()?.textContent).toContain("OwnerB item 0");
    expect(panel()?.textContent).not.toContain("OwnerA");

    // Switch cross-tab to Owner C (who has 0 items): Owner B's latched hasItems=true must NOT keep panel open!
    await act(async () => {
      localStorage.setItem("persona.token", "owner-c");
      window.dispatchEvent(new StorageEvent("storage", { key: "persona.token", newValue: "owner-c", storageArea: localStorage }));
      itemsByOwner.set(credentialOwner(), { tag: "OwnerC", count: 0 });
    });
    expect(outlinePin("main-1")).toBe("auto");
    expect(panel()).toBeNull();
    expect(bar()).not.toBeNull();

    // Owner C explicitly opens the panel, then re-pairs the SAME token (new credential epoch): choice must reset.
    await act(async () => {
      (host.querySelector("[data-open-outline]") as HTMLElement).click();
    });
    expect(outlinePin("main-1")).toBe("open");
    await act(async () => {
      setPairedToken("owner-c");
    });
    expect(outlinePin("main-1")).toBe("auto");
    expect(panel()).toBeNull();
    expect(bar()).not.toBeNull();
  });

  it("ignores stale list settlements from a previous owner and drops stale open/close clicks after an unrendered token flip", async () => {
    const pending: Array<{ owner: string; resolve: (a: OutlineAnswer) => void }> = [];
    const client = {
      list: vi.fn(
        () =>
          new Promise<OutlineAnswer>((resolve) => {
            pending.push({ owner: credentialOwner(), resolve });
          }),
      ),
      prompt: vi.fn(),
    } as unknown as OutlineClient;

    await render(<PinnedOutline conversation="dir-1" main={false} onOpen={() => {}} client={client} />);
    expect(pending).toHaveLength(1);
    const readA = pending.shift()!;

    // Switch to Owner B before Owner A's list resolves.
    await act(async () => {
      setToken("owner-b");
    });
    expect(pending).toHaveLength(1);
    const readB = pending.shift()!;

    // Owner A's slow list resolves with 3 items: must NOT latch Owner B's panel open!
    await act(async () => {
      readA.resolve(answerOf("SecretOwnerA", 3));
    });
    expect(panel()).toBeNull();
    expect(host.textContent).not.toContain("SecretOwnerA");

    // Owner B's list resolves empty -> stays slim closed bar.
    await act(async () => {
      readB.resolve(answerOf("OwnerB", 0));
    });
    expect(panel()).toBeNull();
    expect(bar()).not.toBeNull();

    // Another tab overwrites persona.token BEFORE the storage event arrives, and a stale click fires on Owner B's button.
    const openBtn = host.querySelector("[data-open-outline]") as HTMLElement;
    expect(openBtn).not.toBeNull();
    localStorage.setItem("persona.token", "owner-c");
    await act(async () => {
      openBtn.click();
    });
    // Must not persist Owner B's stale click as "open" for Owner C.
    expect(outlinePin("dir-1")).toBe("auto");
    expect(localStorage.getItem("persona.outline.pin.dir-1")).toBeNull();

    // Reconcile the storage event cleanly.
    await act(async () => {
      window.dispatchEvent(new StorageEvent("storage", { key: "persona.token", newValue: "owner-c", storageArea: localStorage }));
    });
    expect(panel()).toBeNull();
    // Drain any pending Owner C reads.
    while (pending.length > 0) {
      const p = pending.shift()!;
      await act(async () => p.resolve(answerOf("OwnerC", 0)));
    }
  });

  it("preserves pin isolation and auto-open invariants across 30 seeded interleavings", async () => {
    const tokens = ["mbt-a", "mbt-b", "mbt-c"] as const;
    const conversations = ["dir-1", "dir-2"] as const;
    const coverage = {
      resolveCurrentEmpty: 0,
      resolveCurrentNonEmpty: 0,
      resolveStaleOwner: 0,
      clickOpen: 0,
      clickClose: 0,
      outlineChangedBump: 0,
      switchInTab: 0,
      switchCrossTab: 0,
      switchConversation: 0,
      staleClickDropped: 0,
    };

    interface PendingRead {
      id: number;
      owner: string;
      conversation: string;
      resolve: (a: OutlineAnswer) => void;
    }

    type Action =
      | { type: "resolve-read"; index: number; count: 0 | 2 }
      | { type: "click-open" }
      | { type: "click-close" }
      | { type: "outline-changed" }
      | { type: "switch-in-tab"; token: string; paired: boolean }
      | { type: "switch-cross-tab"; token: string }
      | { type: "switch-conversation"; conv: string }
      | { type: "stale-click"; nextToken: string };

    interface ModelState {
      token: string;
      owner: string;
      conv: string;
      pins: Record<string, "auto" | "open" | "closed">;
      hasItems: boolean | null;
      latestReadId: number | null;
    }

    interface Observed {
      panelOpen: boolean;
      expectedOpen: boolean;
      pinNow: string;
      expectedPin: string;
      leakedOtherOwnerText: boolean;
    }

    let pendingReads: PendingRead[] = [];
    let readCounter = 0;
    let lastStartedReadId: number | null = null;
    const client = {
      list: vi.fn((q: OutlineQuery) => {
        const owner = credentialOwner();
        const conv = q.direction || "dir-1";
        const id = ++readCounter;
        lastStartedReadId = id;
        return new Promise<OutlineAnswer>((resolve) => {
          pendingReads.push({ id, owner, conversation: conv, resolve });
        });
      }),
      prompt: vi.fn(),
    } as unknown as OutlineClient;

    const model: AsyncMbtModel<ModelState, Action, Observed> = {
      name: "PinnedOutline-credential-fencing",
      async initial() {
        act(() => root.unmount());
        host.remove();
        localStorage.clear();
        setToken(tokens[0]);
        resetOutlinePinForTest();
        pendingReads = [];
        readCounter = 0;
        lastStartedReadId = null;
        host = document.createElement("div");
        document.body.append(host);
        root = createRoot(host);
        await render(<PinnedOutline conversation={conversations[0]} main={false} onOpen={() => {}} client={client} />);
        return {
          token: tokens[0],
          owner: credentialOwner(),
          conv: conversations[0],
          pins: {},
          hasItems: null,
          latestReadId: lastStartedReadId,
        };
      },
      actions(s, rng) {
        const list: Action[] = [];
        const others = tokens.filter((tk) => tk !== s.token);
        const pin = s.pins[s.conv] ?? "auto";
        const isOpen = pin === "open" || (pin === "auto" && s.hasItems === true);

        if (pendingReads.length > 0) {
          list.push(
            { type: "resolve-read", index: rng.int(pendingReads.length), count: rng.pick([0, 2] as const) },
            { type: "resolve-read", index: rng.int(pendingReads.length), count: rng.pick([0, 2] as const) },
          );
        }
        if (!isOpen) {
          list.push({ type: "click-open" });
          list.push({ type: "stale-click", nextToken: rng.pick(others) });
        } else {
          list.push({ type: "click-close" });
        }
        list.push({ type: "outline-changed" });
        list.push({ type: "switch-in-tab", token: rng.pick(others), paired: rng.bool(0.35) });
        list.push({ type: "switch-cross-tab", token: rng.pick(others) });
        list.push({ type: "switch-conversation", conv: s.conv === conversations[0] ? conversations[1] : conversations[0] });
        return list;
      },
      async step(prev, action) {
        const next: ModelState = { ...prev, pins: { ...prev.pins } };

        if (action.type === "resolve-read") {
          const entry = pendingReads.splice(action.index, 1)[0];
          if (entry) {
            const isCurrent =
              entry.id === next.latestReadId && entry.owner === next.owner && entry.conversation === next.conv;
            const pin = next.pins[next.conv] ?? "auto";
            if (!isCurrent) {
              if (entry.owner !== next.owner) coverage.resolveStaleOwner++;
            } else if (action.count === 0) {
              coverage.resolveCurrentEmpty++;
            } else {
              coverage.resolveCurrentNonEmpty++;
            }
            await act(async () => {
              entry.resolve(answerOf(`Tag-${entry.owner}`, action.count));
            });
            if (isCurrent && pin === "auto" && next.hasItems === null) {
              next.hasItems = action.count > 0;
            }
          }
        } else if (action.type === "click-open") {
          const btn = host.querySelector("[data-open-outline]") as HTMLElement | null;
          if (btn) {
            coverage.clickOpen++;
            lastStartedReadId = null;
            await act(async () => {
              btn.click();
            });
            next.pins[next.conv] = "open";
            if (lastStartedReadId !== null) next.latestReadId = lastStartedReadId;
          }
        } else if (action.type === "click-close") {
          const btn = host.querySelector('[aria-label="Close outline"]') as HTMLElement | null;
          if (btn) {
            coverage.clickClose++;
            await act(async () => {
              btn.click();
            });
            next.pins[next.conv] = "closed";
            next.latestReadId = null;
          }
        } else if (action.type === "outline-changed") {
          coverage.outlineChangedBump++;
          lastStartedReadId = null;
          await act(async () => {
            outlineChanged(next.conv);
          });
          if (lastStartedReadId !== null) next.latestReadId = lastStartedReadId;
        } else if (action.type === "switch-in-tab") {
          coverage.switchInTab++;
          lastStartedReadId = null;
          await act(async () => {
            if (action.paired) setPairedToken(action.token);
            else setToken(action.token);
          });
          next.token = action.token;
          next.owner = credentialOwner();
          next.pins = {};
          next.hasItems = null;
          next.latestReadId = lastStartedReadId;
        } else if (action.type === "switch-cross-tab") {
          coverage.switchCrossTab++;
          lastStartedReadId = null;
          await act(async () => {
            setTokenCrossTab(action.token);
          });
          next.token = action.token;
          next.owner = credentialOwner();
          next.pins = {};
          next.hasItems = null;
          next.latestReadId = lastStartedReadId;
        } else if (action.type === "switch-conversation") {
          coverage.switchConversation++;
          next.conv = action.conv;
          next.hasItems = null;
          lastStartedReadId = null;
          await render(<PinnedOutline conversation={next.conv} main={false} onOpen={() => {}} client={client} />);
          next.latestReadId = lastStartedReadId;
        } else if (action.type === "stale-click") {
          const btn = host.querySelector("[data-open-outline]") as HTMLElement | null;
          if (btn) {
            coverage.staleClickDropped++;
            localStorage.setItem("persona.token", action.nextToken);
            lastStartedReadId = null;
            await act(async () => {
              btn.click();
            });
            await act(async () => {
              window.dispatchEvent(
                new StorageEvent("storage", {
                  key: "persona.token",
                  newValue: action.nextToken,
                  storageArea: localStorage,
                }),
              );
            });
            next.token = action.nextToken;
            next.owner = credentialOwner();
            next.pins = {};
            next.hasItems = null;
            next.latestReadId = lastStartedReadId;
          }
        }

        const expectedPin = next.pins[next.conv] ?? "auto";
        const expectedOpen = expectedPin === "open" || (expectedPin === "auto" && next.hasItems === true);
        const text = panel()?.textContent ?? "";
        const tagMatches = [...text.matchAll(/Tag-(credential-\d+)/g)].map((m) => m[1]);
        const leakedOtherOwnerText = tagMatches.some((ownerTag) => ownerTag !== next.owner);
        const observed: Observed = {
          panelOpen: panel() !== null,
          expectedOpen,
          pinNow: outlinePin(next.conv),
          expectedPin,
          leakedOtherOwnerText,
        };
        return { state: next, observed };
      },
      invariants({ observed }) {
        const errors: string[] = [];
        if (observed.panelOpen !== observed.expectedOpen) {
          errors.push(`panelOpen=${observed.panelOpen} expected=${observed.expectedOpen}`);
        }
        if (observed.pinNow !== observed.expectedPin) {
          errors.push(`pinNow=${observed.pinNow} expected=${observed.expectedPin}`);
        }
        if (observed.leakedOtherOwnerText) {
          errors.push("panel displayed outline items from a previous credential owner");
        }
        return errors;
      },
    };

    for (let seed = 1; seed <= 30; seed++) {
      const res = await runMbtAsync(model, seed, { steps: 25 });
      expect(res.ok, res.violation ? `seed ${seed}: ${res.violation.message}` : undefined).toBe(true);
    }

    // Also verify imperative setOutlineOpen does not leak across owners.
    act(() => root.unmount());
    setToken("owner-x");
    setOutlineOpen("dir-1", false);
    expect(outlinePin("dir-1")).toBe("closed");
    setToken("owner-y");
    expect(outlinePin("dir-1")).toBe("auto");

    // Anti-vacuity coverage assertions.
    expect(coverage.resolveCurrentEmpty).toBeGreaterThan(0);
    expect(coverage.resolveCurrentNonEmpty).toBeGreaterThan(0);
    expect(coverage.resolveStaleOwner).toBeGreaterThan(0);
    expect(coverage.clickOpen).toBeGreaterThan(0);
    expect(coverage.clickClose).toBeGreaterThan(0);
    expect(coverage.outlineChangedBump).toBeGreaterThan(0);
    expect(coverage.switchInTab).toBeGreaterThan(0);
    expect(coverage.switchCrossTab).toBeGreaterThan(0);
    expect(coverage.switchConversation).toBeGreaterThan(0);
    expect(coverage.staleClickDropped).toBeGreaterThan(0);
  });
});
