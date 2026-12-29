// @vitest-environment jsdom
import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { credentialOwner, setToken } from "../../lib/api";
import { newPaste, type PasteDraft, type PasteResult, type PasteState } from "../../lib/provider-paste";
import { getState } from "../../lib/store";
import { createPrng } from "../../test/mbt-engine";
import { ProviderPaste } from "./ProviderPaste";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface Flight {
  id: number;
  text: string;
  owner: string;
  aborted: boolean;
  settled: boolean;
  resolve: (r: Response) => void;
  reject: (e: unknown) => void;
}

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

const makeDraft = (label: string, matchName?: string): PasteDraft => ({
  label,
  provider: {
    kind: "launcher",
    agent: "claude",
    api: "messages",
    name: label,
    base_url: `https://${label}.example.com`,
    auth: "bearer",
    api_key: "sk-test",
    model: "m1",
    models: [{ id: "m1" }],
  },
  ...(matchName ? { matches: [{ name: matchName, display_name: matchName, same_key: true }] } : {}),
});

const makeResult = (label: string, matchName?: string): PasteResult => ({
  format: "shell",
  drafts: [makeDraft(label, matchName)],
  notes: [],
});

let host: HTMLDivElement;
let root: Root;
let flights: Flight[];
let nextId = 0;

function installFetch(abortRejectsOdd = false) {
  flights = [];
  nextId = 0;
  vi.stubGlobal("fetch", vi.fn((_input: RequestInfo | URL, init?: RequestInit) => {
    const body = typeof init?.body === "string" ? (JSON.parse(init.body) as { text?: string }) : {};
    return new Promise<Response>((resolve, reject) => {
      const entry: Flight = {
        id: ++nextId,
        text: body.text ?? "",
        owner: credentialOwner(),
        aborted: false,
        settled: false,
        resolve: (r) => { entry.settled = true; resolve(r); },
        reject: (e) => { entry.settled = true; reject(e); },
      };
      init?.signal?.addEventListener("abort", () => {
        entry.aborted = true;
        if (abortRejectsOdd && entry.id % 2 === 1 && !entry.settled) {
          entry.reject(new DOMException("aborted", "AbortError"));
        }
      }, { once: true });
      flights.push(entry);
    });
  }));
}

const flush = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => { await Promise.resolve(); });
  }
};

function pasteIntoBox(value: string) {
  const box = host.querySelector<HTMLTextAreaElement>("textarea")!;
  act(() => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box, value);
    box.dispatchEvent(new InputEvent("input", { bubbles: true, inputType: "insertFromPaste" }));
  });
}

beforeAll(() => initI18n("en"));
afterAll(() => initI18n("zh-Hans"));

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  setToken("pp-owner-a");
  Object.assign(getState(), { features: ["launcher_import_parse", "launcher_import_link"] });
  installFetch(false);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  setToken("");
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("ProviderPaste lifecycle and credential-owner fencing", () => {
  it("aborts in-flight parse and suppresses parent setPaste after unmount", async () => {
    let latestPaste: PasteState = newPaste();
    let postUnmountCalls = 0;
    let mounted = true;

    function Host({ show }: { show: boolean }) {
      const [paste, setPasteRaw] = useState<PasteState>(() => newPaste());
      latestPaste = paste;
      const setPaste: React.Dispatch<React.SetStateAction<PasteState>> = (updater) => {
        if (!mounted) postUnmountCalls++;
        setPasteRaw(updater);
      };
      return show ? <ProviderPaste paste={paste} setPaste={setPaste} /> : null;
    }

    await act(async () => root.render(<Host show />));
    pasteIntoBox("export ANTHROPIC_BASE_URL=https://a.example.com");
    await flush();
    expect(flights).toHaveLength(1);
    const flight = flights[0]!;

    // Unmount ProviderPaste while parent stays mounted and parse is still in flight.
    mounted = false;
    await act(async () => root.render(<Host show={false} />));
    expect(flight.aborted).toBe(true);

    // Late resolution must NOT call parent setPaste or populate paste.result.
    await act(async () => {
      flight.resolve(json(makeResult("stale-after-unmount")));
    });
    await flush();
    expect(postUnmountCalls).toBe(0);
    expect(latestPaste.result).toBeNull();
  });

  it("invalidates prior hub matches, aborts in-flight parse, and re-parses on credential owner switch", async () => {
    function Host() {
      const [paste, setPaste] = useState<PasteState>(() => newPaste());
      return <ProviderPaste paste={paste} setPaste={setPaste} />;
    }

    await act(async () => root.render(<Host />));
    pasteIntoBox("export ANTHROPIC_BASE_URL=https://gw.example.com");
    await flush();
    expect(flights).toHaveLength(1);
    await act(async () => {
      flights[0]!.resolve(json(makeResult("gw", "HubA-Stored-Gateway")));
    });
    await flush();
    expect(host.textContent).toContain("HubA-Stored-Gateway");

    // Switch hubs: Hub A's stored-provider match must clear immediately and re-parse on Hub B.
    await act(async () => setToken("pp-owner-b"));
    await flush();
    expect(host.textContent).not.toContain("HubA-Stored-Gateway");
    await act(async () => { await vi.advanceTimersByTimeAsync(700); });
    expect(flights).toHaveLength(2);
    expect(flights[1]!.owner).toBe(credentialOwner());

    await act(async () => {
      flights[1]!.resolve(json(makeResult("gw", "HubB-Stored-Gateway")));
    });
    await flush();
    expect(host.textContent).toContain("HubB-Stored-Gateway");
    expect(host.textContent).not.toContain("HubA-Stored-Gateway");
  });

  it("deduplicates rapid Retry clicks and aborts superseded retries", async () => {
    function Host() {
      const [paste, setPaste] = useState<PasteState>(() => newPaste());
      return <ProviderPaste paste={paste} setPaste={setPaste} />;
    }

    await act(async () => root.render(<Host />));
    pasteIntoBox("export ANTHROPIC_BASE_URL=https://gw.example.com");
    await flush();
    expect(flights).toHaveLength(1);
    await act(async () => {
      flights[0]!.resolve(json({ error: "temporary failure" }, 500));
    });
    await flush();

    const retryBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes("Try again") || b.textContent?.includes("Retry"))!;
    expect(retryBtn).toBeTruthy();
    await act(async () => {
      retryBtn.click();
      retryBtn.click();
    });
    expect(flights).toHaveLength(2);
  });

  it("seeded MBT: fences parses and stored-provider matches across pastes, retries, owner switches, and unmount", async () => {
    installFetch(true);
    const texts = [
      "export ANTHROPIC_BASE_URL=https://one.example.com",
      "export ANTHROPIC_BASE_URL=https://two.example.com",
      "export ANTHROPIC_BASE_URL=https://three.example.com",
    ];

    const stats = {
      pastes: 0,
      ownerSwitches: 0,
      unmounts: 0,
      retries: 0,
      currentResolved: 0,
      currentRejected: 0,
      staleSettled: 0,
      abortedFlights: 0,
      postUnmountUpdates: 0,
    };

    for (const seed of [29, 59, 89, 137]) {
      const rng = createPrng(seed);
      flights = [];
      nextId = 0;
      const ownerTag = new Map<string, string>();
      let ownerIdx = 0;
      let childMounted = true;
      let curPaste: PasteState = newPaste();

      function Parent({ show }: { show: boolean }) {
        const [paste, setPasteRaw] = useState<PasteState>(() => curPaste);
        curPaste = paste;
        const setPaste: React.Dispatch<React.SetStateAction<PasteState>> = (updater) => {
          if (!childMounted) stats.postUnmountUpdates++;
          setPasteRaw(updater);
        };
        return show ? <ProviderPaste paste={paste} setPaste={setPaste} /> : null;
      }

      const switchOwner = async () => {
        ownerIdx++;
        const tag = `o${seed}_${ownerIdx}`;
        await act(async () => setToken(`mbt-pp-${tag}`));
        ownerTag.set(credentialOwner(), tag);
      };

      const renderParent = async () => {
        await act(async () => root.render(<Parent show={childMounted} />));
      };

      await switchOwner();
      await renderParent();

      for (let step = 0; step < 65; step++) {
        const curOwner = credentialOwner();
        const curTag = ownerTag.get(curOwner)!;
        const pending = flights.filter((f) => !f.settled);

        if (childMounted) {
          const text = host.textContent ?? "";
          // Invariant: any rendered stored-provider match MUST belong to the active credential owner.
          const m = text.match(/MATCH\[(o\d+_\d+)\]/);
          if (m) expect(m[1]).toBe(curTag);
        }

        const roll = rng.int(100);
        const retryBtn = childMounted
          ? [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes("Try again") || b.textContent?.includes("Retry"))
          : undefined;
        if (retryBtn && roll < 30) {
          const before = flights.length;
          await act(async () => {
            retryBtn.click();
            retryBtn.click();
          });
          expect(flights.length - before).toBeLessThanOrEqual(1);
          if (flights.length - before === 1) stats.retries++;
        } else if (childMounted && roll < 24) {
          pasteIntoBox(rng.pick(texts));
          stats.pastes++;
          await flush();
        } else if (roll < 38) {
          await switchOwner();
          stats.ownerSwitches++;
          await flush();
        } else if (roll < 48) {
          childMounted = !childMounted;
          if (!childMounted) stats.unmounts++;
          await renderParent();
        } else if (roll < 62) {
          await act(async () => { await vi.advanceTimersByTimeAsync(700); });
          await flush();
        } else if (pending.length > 0) {
          const live = pending.filter((f) => !f.aborted && f.owner === curOwner && f.text === curPaste.text);
          const flight = live.length > 0 && rng.bool(0.65) ? rng.pick(live) : rng.pick(pending);
          const fTag = ownerTag.get(flight.owner) ?? "unk";
          const sameScope = childMounted && !flight.aborted && flight.owner === curOwner && flight.text === curPaste.text;

          if (rng.bool(0.6)) {
            await act(async () => {
              flight.resolve(json(makeResult(`p-${flight.id}`, `MATCH[${fTag}]`)));
            });
            await flush();
            if (sameScope) stats.currentResolved++;
            else stats.staleSettled++;
          } else {
            await act(async () => {
              flight.resolve(json({ error: `parse-err-${flight.id}` }, 500));
            });
            await flush();
            if (sameScope) stats.currentRejected++;
            else stats.staleSettled++;
          }
        }
      }

      stats.abortedFlights += flights.filter((f) => f.aborted).length;
      for (const f of flights.filter((x) => !x.settled)) {
        await act(async () => f.resolve(json(makeResult("drain"))));
      }
      await flush();
    }

    expect(stats.postUnmountUpdates).toBe(0);
    expect(stats.pastes).toBeGreaterThan(5);
    expect(stats.ownerSwitches).toBeGreaterThan(5);
    expect(stats.unmounts).toBeGreaterThan(2);
    expect(stats.currentResolved).toBeGreaterThan(3);
    expect(stats.currentRejected).toBeGreaterThan(1);
    expect(stats.staleSettled).toBeGreaterThan(2);
    expect(stats.abortedFlights).toBeGreaterThan(3);
  });
});
