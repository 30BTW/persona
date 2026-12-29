// @vitest-environment jsdom
// Credential-fencing regression tests for useFirstMessageDraft.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { credentialOwner, setPairedToken, setToken } from "../../lib/api";
import { MAX_STORED_DRAFTS, storeDraft } from "../../lib/drafts";
import type { ContextRef } from "../../lib/links";
import type { NewAgentPreset } from "../../lib/new-agent";
import { dismissSignInRequired, preserveForSignInReload } from "../../lib/sign-in-preservation";
import { runMbtAsync, type AsyncMbtModel } from "../../test/mbt-engine";
import { useFirstMessageDraft } from "./useFirstMessageDraft";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const DRAFT_KEY = "draft:new-agent";
const OWNER_KEY = "persona.newAgentDraftOwner";
const FORWARD_PRESET: NewAgentPreset = { forwards: [{ kind: "forward" } as ContextRef] };

function setTokenCrossTab(token: string) {
  localStorage.setItem("persona.token", token);
  window.dispatchEvent(new StorageEvent("storage", { key: "persona.token", newValue: token, storageArea: localStorage }));
}

let host: HTMLDivElement;
let root: Root;
let latest!: ReturnType<typeof useFirstMessageDraft>;
let frames: string[];

function Harness({ preset }: { preset?: NewAgentPreset | null }) {
  latest = useFirstMessageDraft(preset);
  frames.push(latest.prompt);
  return null;
}

beforeEach(() => {
  localStorage.clear();
  setToken("owner-a");
  frames = [];
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  dismissSignInRequired();
  vi.restoreAllMocks();
  localStorage.clear();
});

describe("useFirstMessageDraft credential fencing", () => {
  it("clears mounted prompt, aside draft, and persisted draft across in-tab and cross-tab credential switches and isolates fresh mounts", () => {
    act(() => root.render(<Harness preset={null} />));
    act(() => latest.type("Owner A secret prompt"));
    expect(latest.prompt).toBe("Owner A secret prompt");
    expect(localStorage.getItem(DRAFT_KEY)).toBe("Owner A secret prompt");

    // Open a forward under Owner A so Owner A's secret moves into `aside.current`.
    act(() => latest.open(FORWARD_PRESET));
    act(() => latest.type("Owner A forward note"));
    expect(localStorage.getItem(DRAFT_KEY)).toBe("Owner A secret prompt\n\nOwner A forward note");

    // In-tab switch to Owner B must clear prompt on the very next frame, clear `aside`, and purge Owner A's stored draft.
    frames = [];
    act(() => setToken("owner-b"));
    expect(frames).not.toContain("Owner A forward note");
    expect(frames).not.toContain("Owner A secret prompt");
    expect(latest.prompt).toBe("");
    expect(localStorage.getItem(DRAFT_KEY)).toBeNull();

    // Opening a normal page under Owner B must NOT resurrect Owner A's `aside` draft.
    act(() => latest.open(null));
    expect(latest.prompt).toBe("");
    expect(localStorage.getItem(DRAFT_KEY)).toBeNull();

    // Owner B types a draft, then cross-tab storage event switches to Owner C.
    act(() => latest.type("Owner B confidential draft"));
    expect(localStorage.getItem(DRAFT_KEY)).toBe("Owner B confidential draft");
    act(() => setTokenCrossTab("owner-c"));
    expect(latest.prompt).toBe("");
    expect(localStorage.getItem(DRAFT_KEY)).toBeNull();

    // Owner C types a draft, then unmounts; credentials switch to Owner D while unmounted (and on re-pair of same token).
    act(() => latest.type("Owner C unmounted draft"));
    expect(localStorage.getItem(DRAFT_KEY)).toBe("Owner C unmounted draft");
    act(() => root.unmount());

    // Re-pair same token (new epoch) while unmounted: fresh mount must NOT read Owner C's draft!
    setPairedToken("owner-c");
    root = createRoot(host);
    frames = [];
    act(() => root.render(<Harness preset={null} />));
    expect(frames).not.toContain("Owner C unmounted draft");
    expect(latest.prompt).toBe("");
    expect(localStorage.getItem(DRAFT_KEY)).toBeNull();
  });

  it("drops late clearSent and stale type/open calls after credential switches and unrendered cross-tab token flips", () => {
    act(() => root.render(<Harness preset={null} />));
    act(() => latest.type("Owner A aside secret"));
    act(() => latest.open(FORWARD_PRESET));
    act(() => latest.type("Owner A sending forward"));
    const sentRevA = latest.revision.current;

    // Switch to Owner B while Owner A's send is still in flight; Owner B types their own draft.
    act(() => setToken("owner-b"));
    act(() => latest.type("Owner B active draft"));
    expect(localStorage.getItem(DRAFT_KEY)).toBe("Owner B active draft");

    // Owner A's late send settles and calls clearSent(sentRevA): must NOT overwrite Owner B's draft or restore Owner A's aside!
    act(() => latest.clearSent(sentRevA));
    expect(latest.prompt).toBe("Owner B active draft");
    expect(localStorage.getItem(DRAFT_KEY)).toBe("Owner B active draft");

    // Simulate another tab overwriting persona.token BEFORE the storage event reaches this tab.
    const sentRevB = latest.revision.current;
    const staleClear = latest.clearSent;
    const staleType = latest.type;
    const staleOpen = latest.open;
    localStorage.setItem("persona.token", "owner-c");
    act(() => {
      staleType("Stale Owner B keystroke");
      staleOpen(FORWARD_PRESET);
      staleClear(sentRevB);
    });
    // Must not stamp Owner B's text under Owner C's credentials; reconciling storage clears everything cleanly.
    expect(localStorage.getItem(DRAFT_KEY)).not.toBe("Stale Owner B keystroke");
    act(() => {
      window.dispatchEvent(
        new StorageEvent("storage", { key: "persona.token", newValue: "owner-c", storageArea: localStorage }),
      );
    });
    expect(latest.prompt).toBe("");
    expect(localStorage.getItem(DRAFT_KEY)).toBeNull();
  });

  it("fails closed when draft:new-agent has no owner marker across unmounted account switches and forwards", () => {
    // Pre-upgrade or marker-stripped draft written under Account A while the New Agent page stays unmounted.
    localStorage.setItem(DRAFT_KEY, "Account A legacy secret");
    expect(localStorage.getItem(OWNER_KEY)).toBeNull();

    // Account A signs out and Account B signs in before New Agent mounts.
    setToken("");
    setToken("owner-b");
    frames = [];
    act(() => root.render(<Harness preset={null} />));

    // Must fail closed on every frame, never display or re-stamp Account A's draft under Account B, and purge it.
    expect(frames).not.toContain("Account A legacy secret");
    expect(latest.prompt).toBe("");
    expect(localStorage.getItem(DRAFT_KEY)).toBeNull();
    expect(localStorage.getItem(OWNER_KEY)).toBeNull();

    // Same fail-closed behavior when mounting directly into a forward preset over an unowned draft.
    act(() => root.unmount());
    localStorage.setItem(DRAFT_KEY, "Unowned forward leak");
    root = createRoot(host);
    frames = [];
    act(() => root.render(<Harness preset={FORWARD_PRESET} />));
    expect(frames).not.toContain("Unowned forward leak");
    expect(latest.prompt).toBe("");
    act(() => latest.open(null));
    expect(latest.prompt).toBe("");
    expect(localStorage.getItem(DRAFT_KEY)).toBeNull();
  });

  it("keeps owner metadata outside draft: storage so eviction and sign-in preservation ignore it, and rolls back partial quota writes", () => {
    act(() => root.render(<Harness preset={null} />));

    // Whitespace-only prompt must NOT make sign-in preservation report unsent work via the owner marker.
    act(() => latest.type("   "));
    expect(localStorage.getItem(DRAFT_KEY)).toBe("   ");
    expect(localStorage.getItem(OWNER_KEY)).toBeTruthy();
    expect(localStorage.getItem("draft:new-agent.owner")).toBeNull();
    expect(preserveForSignInReload()).toBe(true);

    // Non-whitespace prompt reports unsent work as expected, and filling up to MAX_STORED_DRAFTS total
    // conversations must NOT count the owner marker as a separate draft or evict it independently.
    act(() => latest.type("Keep me across eviction"));
    expect(preserveForSignInReload()).toBe(false);
    dismissSignInRequired();

    for (let i = 0; i < MAX_STORED_DRAFTS - 1; i++) {
      storeDraft(`m/conv-${i}`, `other draft ${i}`);
    }
    expect(localStorage.getItem(DRAFT_KEY)).toBe("Keep me across eviction");
    expect(localStorage.getItem(OWNER_KEY)).toBeTruthy();

    // Remounting under the same owner restores the draft intact.
    act(() => root.unmount());
    root = createRoot(host);
    act(() => root.render(<Harness preset={null} />));
    expect(latest.prompt).toBe("Keep me across eviction");

    // If stamping OWNER_KEY throws QuotaExceededError after writing KEY, rollback removes KEY so no unowned draft remains.
    act(() => latest.type(""));
    expect(localStorage.getItem(DRAFT_KEY)).toBeNull();
    const realSetItem = Storage.prototype.setItem;
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, k: string, v: string) {
      if (k === OWNER_KEY) throw new DOMException("quota", "QuotaExceededError");
      return realSetItem.call(this, k, v);
    });
    act(() => latest.type("Quota-interrupted draft"));
    expect(localStorage.getItem(DRAFT_KEY)).toBeNull();
    expect(localStorage.getItem(OWNER_KEY)).toBeNull();
  });

  it("isolates drafts, aside storage, and in-flight clearSent revisions across 30 seeded interleavings", async () => {
    const tokens = ["mbt-a", "mbt-b", "mbt-c"] as const;
    const coverage = {
      type: 0,
      openForward: 0,
      openNormal: 0,
      clearCurrent: 0,
      clearStaleOwner: 0,
      clearStaleRev: 0,
      switchInTab: 0,
      switchCrossTab: 0,
      staleBeforeStorage: 0,
      remount: 0,
    };

    interface PendingSend {
      owner: string;
      rev: number;
      clear: (sent: number) => void;
    }

    type Action =
      | { type: "type"; seq: number }
      | { type: "open-forward" }
      | { type: "open-normal" }
      | { type: "start-send" }
      | { type: "complete-send"; index: number }
      | { type: "switch-in-tab"; token: string; paired: boolean }
      | { type: "switch-cross-tab"; token: string }
      | { type: "stale-before-storage"; nextToken: string }
      | { type: "remount" };

    interface ModelState {
      token: string;
      owner: string;
      prompt: string;
      aside: string | null;
      seq: number;
      pendingSends: PendingSend[];
    }

    interface Observed {
      prompt: string;
      stored: string;
      leakedPrompt: boolean;
      leakedStorage: boolean;
    }

    const combinedOf = (aside: string | null, prompt: string) =>
      aside?.trim() ? [aside.trimEnd(), prompt].filter((s) => s.trim()).join("\n\n") : prompt;

    const hasForeignOwnerTag = (text: string, activeOwner: string) => {
      const tags = [...text.matchAll(/OwnerTag-(credential-\d+)/g)].map((m) => m[1]);
      return tags.some((tag) => tag !== activeOwner);
    };

    const model: AsyncMbtModel<ModelState, Action, Observed> = {
      name: "useFirstMessageDraft-credential-fencing",
      async initial() {
        act(() => root.unmount());
        host.remove();
        localStorage.clear();
        setToken(tokens[0]);
        frames = [];
        host = document.createElement("div");
        document.body.appendChild(host);
        root = createRoot(host);
        act(() => root.render(<Harness preset={null} />));
        return {
          token: tokens[0],
          owner: credentialOwner(),
          prompt: "",
          aside: null,
          seq: 0,
          pendingSends: [],
        };
      },
      actions(s, rng) {
        const list: Action[] = [];
        const others = tokens.filter((tk) => tk !== s.token);
        list.push({ type: "type", seq: s.seq + 1 });
        list.push({ type: "open-forward" });
        if (s.aside !== null) list.push({ type: "open-normal" });
        if (s.prompt) list.push({ type: "start-send" });
        if (s.pendingSends.length > 0) {
          list.push(
            { type: "complete-send", index: rng.int(s.pendingSends.length) },
            { type: "complete-send", index: rng.int(s.pendingSends.length) },
          );
        }
        list.push({ type: "switch-in-tab", token: rng.pick(others), paired: rng.bool(0.35) });
        list.push({ type: "switch-cross-tab", token: rng.pick(others) });
        list.push({ type: "stale-before-storage", nextToken: rng.pick(others) });
        list.push({ type: "remount" });
        return list;
      },
      async step(prev, action) {
        const next: ModelState = { ...prev, pendingSends: [...prev.pendingSends] };

        if (action.type === "type") {
          coverage.type++;
          next.seq = action.seq;
          const text = `OwnerTag-${next.owner}-msg-${action.seq}`;
          act(() => latest.type(text));
          next.prompt = text;
        } else if (action.type === "open-forward") {
          coverage.openForward++;
          const stored = combinedOf(next.aside, next.prompt);
          act(() => latest.open(FORWARD_PRESET));
          next.aside = stored;
          next.prompt = "";
        } else if (action.type === "open-normal") {
          coverage.openNormal++;
          const stored = combinedOf(next.aside, next.prompt);
          act(() => latest.open(null));
          next.aside = null;
          next.prompt = stored;
        } else if (action.type === "start-send") {
          next.pendingSends.push({ owner: next.owner, rev: latest.revision.current, clear: latest.clearSent });
        } else if (action.type === "complete-send") {
          const entry = next.pendingSends.splice(action.index, 1)[0];
          if (entry) {
            const isCurrentOwner = entry.owner === next.owner;
            const isCurrentRev = isCurrentOwner && entry.rev === latest.revision.current;
            if (!isCurrentOwner) coverage.clearStaleOwner++;
            else if (!isCurrentRev) coverage.clearStaleRev++;
            else coverage.clearCurrent++;
            act(() => entry.clear(entry.rev));
            if (isCurrentRev) {
              next.prompt = "";
            }
          }
        } else if (action.type === "switch-in-tab") {
          coverage.switchInTab++;
          act(() => {
            if (action.paired) setPairedToken(action.token);
            else setToken(action.token);
          });
          next.token = action.token;
          next.owner = credentialOwner();
          next.prompt = "";
          next.aside = null;
        } else if (action.type === "switch-cross-tab") {
          coverage.switchCrossTab++;
          act(() => setTokenCrossTab(action.token));
          next.token = action.token;
          next.owner = credentialOwner();
          next.prompt = "";
          next.aside = null;
        } else if (action.type === "stale-before-storage") {
          coverage.staleBeforeStorage++;
          const staleType = latest.type;
          const staleClear = latest.clearSent;
          const staleRev = latest.revision.current;
          localStorage.setItem("persona.token", action.nextToken);
          act(() => {
            staleType(`OwnerTag-${next.owner}-stale`);
            staleClear(staleRev);
          });
          act(() => {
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
          next.prompt = "";
          next.aside = null;
        } else if (action.type === "remount") {
          coverage.remount++;
          const persisted = combinedOf(next.aside, next.prompt);
          act(() => root.unmount());
          root = createRoot(host);
          act(() => root.render(<Harness preset={null} />));
          next.aside = null;
          next.prompt = persisted;
          next.pendingSends = [];
        }

        const stored = localStorage.getItem(DRAFT_KEY) ?? "";
        const observed: Observed = {
          prompt: latest.prompt,
          stored,
          leakedPrompt: hasForeignOwnerTag(latest.prompt, next.owner),
          leakedStorage: hasForeignOwnerTag(stored, next.owner),
        };
        return { state: next, observed };
      },
      invariants({ stateAfter, observed }) {
        const errors: string[] = [];
        if (observed.leakedPrompt) {
          errors.push(`prompt leaked foreign owner text: ${JSON.stringify(observed.prompt)}`);
        }
        if (observed.leakedStorage) {
          errors.push(`localStorage leaked foreign owner text: ${JSON.stringify(observed.stored)}`);
        }
        if (observed.prompt !== stateAfter.prompt) {
          errors.push(`prompt=${JSON.stringify(observed.prompt)} expected=${JSON.stringify(stateAfter.prompt)}`);
        }
        const expectedStored = combinedOf(stateAfter.aside, stateAfter.prompt);
        if (observed.stored !== expectedStored) {
          errors.push(`stored=${JSON.stringify(observed.stored)} expected=${JSON.stringify(expectedStored)}`);
        }
        return errors;
      },
    };

    for (let seed = 1; seed <= 30; seed++) {
      const res = await runMbtAsync(model, seed, { steps: 25 });
      expect(res.ok, res.violation ? `seed ${seed}: ${res.violation.message}` : undefined).toBe(true);
    }

    // Anti-vacuity coverage assertions.
    expect(coverage.type).toBeGreaterThan(0);
    expect(coverage.openForward).toBeGreaterThan(0);
    expect(coverage.openNormal).toBeGreaterThan(0);
    expect(coverage.clearCurrent).toBeGreaterThan(0);
    expect(coverage.clearStaleOwner).toBeGreaterThan(0);
    expect(coverage.clearStaleRev).toBeGreaterThan(0);
    expect(coverage.switchInTab).toBeGreaterThan(0);
    expect(coverage.switchCrossTab).toBeGreaterThan(0);
    expect(coverage.staleBeforeStorage).toBeGreaterThan(0);
    expect(coverage.remount).toBeGreaterThan(0);
  });
});
