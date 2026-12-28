// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { PanelPrice } from "./model-panel";

type CatalogResp = { models?: { id: string; price?: PanelPrice }[] };
const hub = vi.hoisted(() => ({
  calls: [] as string[][],
  handler: (_ids: string[]): Promise<CatalogResp> => Promise.resolve({ models: [] }),
}));

vi.mock("./api", async (orig) => {
  const real = await orig<typeof import("./api")>();
  return {
    ...real,
    api: <T,>(_path: string, init?: { json?: { ids?: string[] } }) => {
      const ids = init?.json?.ids ?? [];
      hub.calls.push(ids);
      return hub.handler(ids) as Promise<T>;
    },
  };
});

const { setPairedToken } = await import("./api");
const { forgetPrices, onPricesReconnect, usePrices } = await import("./turn-cost");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

describe("usePrices re-fetch after credential switch and reconnect", () => {
  beforeEach(() => {
    hub.calls = [];
    setPairedToken("owner-a");
    forgetPrices();
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    await act(async () => root.unmount());
    host.remove();
    forgetPrices();
  });

  it("re-fetches prices for mounted consumers after credential switch or hub reconnect", async () => {
    let phase = "owner-a";
    hub.handler = async () => {
      if (phase === "owner-a") return { models: [{ id: "m1", price: { input: 3, output: 6 } }] };
      if (phase === "offline") throw new Error("offline");
      return { models: [{ id: "m1", price: { input: 9, output: 18 } }] };
    };

    const observed: { ready: boolean; input: number | null }[] = [];
    const IDS = ["m1"];
    function Probe() {
      const res = usePrices(IDS);
      observed.push({ ready: res.ready, input: res.price("m1")?.input ?? null });
      return null;
    }

    await act(async () => root.render(<Probe />));
    await flush();
    expect(observed.at(-1)).toEqual({ ready: true, input: 3 });

    // Switch credentials to an offline hub -> fails, then reconnect recovers -> mounted hook must re-fetch both times.
    phase = "offline";
    await act(async () => { setPairedToken("owner-b"); });
    await flush();
    expect(observed.at(-1)).toEqual({ ready: true, input: null });

    phase = "owner-b-online";
    await act(async () => { onPricesReconnect(); });
    await flush();
    expect(observed.at(-1)).toEqual({ ready: true, input: 9 });
    expect(hub.calls).toEqual([["m1"], ["m1"], ["m1"]]);
  });
});
