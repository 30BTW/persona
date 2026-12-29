// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const hub = vi.hoisted(() => ({
  calls: [] as string[],
  respond: null as ((path: string, init?: { signal?: AbortSignal }) => Promise<unknown>) | null,
}));

vi.mock("../../lib/api", async (orig) => {
  const real = await orig<typeof import("../../lib/api")>();
  return {
    ...real,
    api: (path: string, init?: { signal?: AbortSignal }) => {
      hub.calls.push(path);
      if (hub.respond) return hub.respond(path, init);
      return Promise.reject(new Error(`unmocked path ${path}`));
    },
  };
});

const storeFake = vi.hoisted(() => ({
  features: [] as string[],
}));

vi.mock("../../lib/store", async (orig) => {
  const real = await orig<typeof import("../../lib/store")>();
  return {
    ...real,
    useStore: <T,>(select: (s: typeof storeFake) => T): T => select(storeFake),
  };
});

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.IS_REACT_ACT_ENVIRONMENT = true;
});

import { ApiError } from "../../lib/api";
import { Knowledge } from "./MorningSystem";

describe("MorningSystem Knowledge", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    hub.calls = [];
    hub.respond = null;
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    await act(async () => {
      root.unmount();
    });
    host.remove();
  });

  it("uses /kb/recent with a single request and renders total count + top 3 items", async () => {
    const now = new Date().toISOString();
    hub.respond = (path) => {
      if (path.startsWith("/kb/recent?")) {
        return Promise.resolve({
          count: 5,
          items: [
            { kind: "projects", id: "p1", name: "Alpha", updated: now },
            { kind: "docs", id: "d1", name: "Runbook", updated: now },
            { kind: "chats", id: "c1", name: "Ops", updated: now },
          ],
        });
      }
      return Promise.reject(new Error(`unexpected call ${path}`));
    };

    await act(async () => {
      root.render(<Knowledge />);
    });
    await act(async () => {
      await Promise.resolve();
    });

    expect(hub.calls).toHaveLength(1);
    expect(hub.calls[0]).toMatch(/^\/kb\/recent\?/);
    expect(host.textContent).toContain("5");
    expect(host.textContent).toContain("Alpha");
    expect(host.textContent).toContain("Runbook");
    expect(host.textContent).toContain("Ops");
  });

  it("falls back to per-kind /kb/{kind} requests when /kb/recent returns 404", async () => {
    const now = new Date().toISOString();
    hub.respond = (path) => {
      if (path.startsWith("/kb/recent?")) {
        return Promise.reject(new ApiError(404, "unknown kind", { error: "unknown kind" }));
      }
      if (path === "/kb/projects") {
        return Promise.resolve({ items: [{ kind: "projects", id: "p1", name: "Legacy Project", updated: now }] });
      }
      if (path.startsWith("/kb/")) {
        return Promise.resolve({ items: [] });
      }
      return Promise.reject(new Error(`unexpected call ${path}`));
    };

    await act(async () => {
      root.render(<Knowledge />);
    });
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });

    expect(hub.calls[0]).toMatch(/^\/kb\/recent\?/);
    expect(hub.calls.some((p) => p === "/kb/projects")).toBe(true);
    expect(host.textContent).toContain("Legacy Project");
  });
});
