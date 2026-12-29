// @vitest-environment jsdom
// Per-computer file transfer switch (#49515, docs/protocol/file-transfer.md):
// defaults off, shows the receive folder (`inbox`) when on, fetches authoritative settings via GET,
// toggles via PUT {"enabled": bool} with in-flight disable + store sync, rolls back with error on failure,
// degrades gracefully on older managers / missing routes / offline / read-only devices, and fences stale scopes.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { setPairedToken, setToken } from "../../lib/api";
import type { Machine } from "../../lib/types";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  const kept = new Map<string, string>();
  g.localStorage = {
    getItem: (k: string) => kept.get(k) ?? null,
    setItem: (k: string, v: string) => void kept.set(k, v),
    removeItem: (k: string) => void kept.delete(k),
  };
});

const helloListeners = new Set<() => void>();
const mocks = vi.hoisted(() => ({
  applyMachine: vi.fn(),
  toast: vi.fn(),
  machines: [] as Machine[],
}));

vi.mock("../../lib/store", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../lib/store")>();
  return {
    ...real,
    applyMachine: (...args: unknown[]) => mocks.applyMachine(...args),
    onHello: (fn: () => void) => {
      helloListeners.add(fn);
      return () => { helloListeners.delete(fn); };
    },
    useStore: <T,>(select: (s: ReturnType<typeof real.getState>) => T) =>
      select({ ...real.getState(), loaded: true, machines: mocks.machines }),
  };
});

vi.mock("../../ui/atoms", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../ui/atoms")>();
  return {
    ...real,
    toast: (...args: unknown[]) => mocks.toast(...args),
  };
});

import { FileTransferSection } from "./FileTransferSection";
import { MachineDetail } from "./MachineDetail";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const json = (v: unknown, status = 200) =>
  new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
};
const card = () => host.querySelector<HTMLElement>('[data-testid="file-transfer-switch"]');
const toggle = () => host.querySelector<HTMLButtonElement>('button[data-testid="file-transfer-toggle"][role="switch"]');
const inboxEl = () => host.querySelector<HTMLElement>('[data-testid="file-transfer-inbox"]');
const errorEl = () => host.querySelector<HTMLElement>('[data-testid="file-transfer-error"]');

function makeMachine(overrides: Partial<Machine> = {}): Machine {
  return { id: "mac", name: "Studio Mac", online: true, ...overrides };
}

beforeEach(async () => {
  await initI18n("en");
  helloListeners.clear();
  mocks.applyMachine.mockReset();
  mocks.toast.mockReset();
  mocks.machines = [];
  setToken("ft-owner-a");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

describe("FileTransferSection", () => {
  it("defaults off from machine.file_transfer without showing receive folder and reconciles via GET", async () => {
    let resolveGet!: (r: Response) => void;
    const fetchMock = vi.fn(() => new Promise<Response>((r) => { resolveGet = r; }));
    vi.stubGlobal("fetch", fetchMock);

    // Omitted `enabled` inside file_transfer object is treated as off.
    act(() => root.render(<FileTransferSection machine={makeMachine({ file_transfer: {} })} />));
    expect(toggle()?.getAttribute("aria-checked")).toBe("false");
    expect(inboxEl()).toBeNull();
    expect(host.textContent).toContain(t("machines-filetransfer.hint_off"));
    expect(fetchMock).toHaveBeenCalledWith(
      "/api/v1/machines/mac/file-transfer/settings",
      expect.objectContaining({ signal: expect.any(AbortSignal) }),
    );

    // Authoritative GET reports it is actually enabled with a custom receive folder.
    resolveGet(json({ enabled: true, inbox: "~/Inbox" }));
    await flush();

    expect(toggle()?.getAttribute("aria-checked")).toBe("true");
    expect(inboxEl()?.textContent).toBe("~/Inbox");
    expect(mocks.applyMachine).toHaveBeenCalledWith({
      id: "mac",
      file_transfer: { enabled: true, inbox: "~/Inbox" },
    });
  });

  it("shows receive folder immediately when machine.file_transfer is already enabled", async () => {
    vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(json({ enabled: true, inbox: "~/Downloads/Persona" }))));

    act(() => root.render(
      <FileTransferSection machine={makeMachine({ file_transfer: { enabled: true, inbox: "~/Downloads/Persona" } })} />,
    ));
    expect(toggle()?.getAttribute("aria-checked")).toBe("true");
    expect(inboxEl()?.textContent).toBe("~/Downloads/Persona");

    await flush();
    expect(toggle()?.getAttribute("aria-checked")).toBe("true");
    expect(inboxEl()?.textContent).toBe("~/Downloads/Persona");
    // Unchanged authoritative state does not trigger redundant applyMachine writes.
    expect(mocks.applyMachine).not.toHaveBeenCalled();
  });

  it("disables during PUT, prevents double-clicks, updates state + inbox + store on success, and hides inbox when turned off", async () => {
    const requests: { method: string; url: string; body?: unknown }[] = [];
    let resolvePut!: (r: Response) => void;
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const method = init?.method ?? "GET";
      const url = String(input);
      const body = init?.body ? JSON.parse(String(init.body)) : undefined;
      requests.push({ method, url, body });
      if (method === "GET") return Promise.resolve(json({ enabled: false }));
      return new Promise<Response>((r) => { resolvePut = r; });
    }));

    act(() => root.render(<FileTransferSection machine={makeMachine({ file_transfer: { enabled: false } })} />));
    await flush();
    expect(toggle()?.getAttribute("aria-checked")).toBe("false");
    expect(inboxEl()).toBeNull();

    // Click to enable: switch disables immediately and ignores a second click while in flight.
    act(() => toggle()!.click());
    expect(toggle()?.disabled).toBe(true);
    expect(toggle()?.getAttribute("aria-checked")).toBe("true");
    act(() => toggle()!.click());
    expect(requests.filter((r) => r.method === "PUT")).toHaveLength(1);
    expect(requests[1]).toEqual({
      method: "PUT",
      url: "/api/v1/machines/mac/file-transfer/settings",
      body: { enabled: true },
    });

    resolvePut(json({ enabled: true, inbox: "~/Downloads/Persona" }));
    await flush();

    expect(toggle()?.disabled).toBe(false);
    expect(toggle()?.getAttribute("aria-checked")).toBe("true");
    expect(inboxEl()?.textContent).toBe("~/Downloads/Persona");
    expect(mocks.applyMachine).toHaveBeenLastCalledWith({
      id: "mac",
      file_transfer: { enabled: true, inbox: "~/Downloads/Persona" },
    });

    // Click again to turn off: sends {"enabled": false} and hides receive folder.
    act(() => toggle()!.click());
    expect(requests[2]).toEqual({
      method: "PUT",
      url: "/api/v1/machines/mac/file-transfer/settings",
      body: { enabled: false },
    });
    resolvePut(json({ enabled: false }));
    await flush();

    expect(toggle()?.getAttribute("aria-checked")).toBe("false");
    expect(inboxEl()).toBeNull();
    expect(mocks.applyMachine).toHaveBeenLastCalledWith({
      id: "mac",
      file_transfer: { enabled: false },
    });
  });

  it("rolls back state, restores receive folder, and reports error when PUT fails", async () => {
    vi.stubGlobal("fetch", vi.fn((_input: RequestInfo | URL, init?: RequestInit) => {
      if (init?.method === "PUT") return Promise.resolve(json({ error: "manager offline" }, 503));
      return Promise.resolve(json({ enabled: true, inbox: "~/Downloads/Persona" }));
    }));

    act(() => root.render(
      <FileTransferSection machine={makeMachine({ file_transfer: { enabled: true, inbox: "~/Downloads/Persona" } })} />,
    ));
    await flush();
    expect(toggle()?.getAttribute("aria-checked")).toBe("true");
    expect(inboxEl()?.textContent).toBe("~/Downloads/Persona");

    act(() => toggle()!.click());
    await flush();

    expect(toggle()?.disabled).toBe(false);
    expect(toggle()?.getAttribute("aria-checked")).toBe("true");
    expect(inboxEl()?.textContent).toBe("~/Downloads/Persona");
    expect(errorEl()?.textContent).toContain("manager offline");
    expect(mocks.toast).toHaveBeenCalledWith(expect.stringContaining("manager offline"), "error");
    expect(mocks.applyMachine).not.toHaveBeenCalled();
  });

  it("disables the switch and shows a read-only explanation when PUT answers 403 read_only", async () => {
    vi.stubGlobal("fetch", vi.fn((_input: RequestInfo | URL, init?: RequestInit) => {
      if (init?.method === "PUT") {
        return Promise.resolve(json({ code: "read_only", error: "Only a signed-in device can change this." }, 403));
      }
      return Promise.resolve(json({ enabled: false }));
    }));

    act(() => root.render(<FileTransferSection machine={makeMachine({ file_transfer: { enabled: false } })} />));
    await flush();

    act(() => toggle()!.click());
    await flush();

    expect(toggle()?.getAttribute("aria-checked")).toBe("false");
    expect(toggle()?.disabled).toBe(true);
    expect(host.textContent).toContain(t("machines-filetransfer.read_only"));
    expect(mocks.toast).toHaveBeenCalledWith(expect.stringContaining("Only a signed-in device can change this."), "error");
  });

  it("still renders and toggles when machine.file_transfer is omitted on a modern manager", async () => {
    vi.stubGlobal("fetch", vi.fn((_input: RequestInfo | URL, init?: RequestInit) => {
      if (init?.method === "PUT") return Promise.resolve(json({ enabled: true, inbox: "~/Downloads/Persona" }));
      return Promise.resolve(json({ enabled: false }));
    }));

    act(() => root.render(<FileTransferSection machine={makeMachine({ online: false })} />));
    expect(card()).toBeNull();

    await flush();
    expect(toggle()?.getAttribute("aria-checked")).toBe("false");
    expect(toggle()?.disabled).toBe(false); // offline computer's switch is still stored on manager

    act(() => toggle()!.click());
    await flush();
    expect(toggle()?.getAttribute("aria-checked")).toBe("true");
    expect(inboxEl()?.textContent).toBe("~/Downloads/Persona");
  });

  it("degrades gracefully without crashing on older managers (404/405 or empty body without file_transfer)", async () => {
    vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(json({ error: "not found" }, 404))));

    act(() => root.render(<FileTransferSection machine={makeMachine()} />));
    await flush();
    expect(card()).toBeNull();
    expect(mocks.toast).not.toHaveBeenCalled();

    // Also hides cleanly if an older stub answers 200 {} without a boolean `enabled` field.
    vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(json({}))));
    act(() => root.render(<FileTransferSection machine={makeMachine({ id: "legacy" })} />));
    await flush();
    expect(card()).toBeNull();
  });

  it("shows a retryable load error when file_transfer is absent and GET fails transiently", async () => {
    let attempt = 0;
    vi.stubGlobal("fetch", vi.fn(() => {
      attempt += 1;
      if (attempt === 1) return Promise.resolve(json({ error: "assistant offline" }, 503));
      return Promise.resolve(json({ enabled: false }));
    }));

    act(() => root.render(<FileTransferSection machine={makeMachine()} />));
    await flush();
    expect(host.querySelector('[role="alert"]')?.textContent).toContain("assistant offline");

    const retryBtn = host.querySelector<HTMLButtonElement>('[role="alert"] button')!;
    act(() => retryBtn.click());
    await flush();

    expect(toggle()?.getAttribute("aria-checked")).toBe("false");
    expect(host.querySelector('[role="alert"]')).toBeNull();
  });

  it("aborts in-flight GET and ignores stale PUT responses across machine or credential switches", async () => {
    const signals: AbortSignal[] = [];
    let resolvePutA!: (r: Response) => void;
    let resolveGetB!: (r: Response) => void;
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (init?.signal) signals.push(init.signal);
      if (url.includes("/mac/") && init?.method === "PUT") {
        return new Promise<Response>((r) => { resolvePutA = r; });
      }
      if (url.includes("/mac/")) {
        return Promise.resolve(json({ enabled: false }));
      }
      return new Promise<Response>((r) => { resolveGetB = r; });
    }));

    act(() => root.render(<FileTransferSection machine={makeMachine({ id: "mac", file_transfer: { enabled: false } })} />));
    await flush();

    // Start PUT on mac under owner A, then switch credential owner and machine.
    act(() => toggle()!.click());
    await act(async () => setPairedToken("ft-owner-b"));
    act(() => root.render(<FileTransferSection machine={makeMachine({ id: "linux", file_transfer: { enabled: false } })} />));

    // Late error from owner A's PUT must not affect linux or trigger a toast.
    resolvePutA(json({ error: "stale owner error" }, 500));
    await flush();
    expect(mocks.toast).not.toHaveBeenCalled();
    expect(errorEl()).toBeNull();

    // Switch away again before linux's GET completes: its AbortSignal must be aborted.
    const linuxSignal = signals[signals.length - 1];
    expect(linuxSignal?.aborted).toBe(false);
    act(() => root.unmount());
    expect(linuxSignal?.aborted).toBe(true);

    resolveGetB(json({ enabled: true, inbox: "~/Downloads/Persona" }));
    await flush();
    expect(mocks.applyMachine).not.toHaveBeenCalled();
  });

  it("renders inside MachineDetail management configuration and updates via PUT", async () => {
    mocks.machines = [makeMachine({ id: "mac", file_transfer: { enabled: false } })];
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url === "/api/v1/machines/mac/file-transfer/settings") {
        if (init?.method === "PUT") {
          const body = JSON.parse(String(init.body)) as { enabled: boolean };
          return Promise.resolve(json(body.enabled ? { enabled: true, inbox: "~/Downloads/Persona" } : { enabled: false }));
        }
        return Promise.resolve(json({ enabled: false }));
      }
      return Promise.resolve(json({ error: "not found" }, 404));
    }));

    act(() => root.render(<MachineDetail mid="mac" subview="management" onToggleSidebar={() => {}} />));
    await flush();

    expect(toggle()?.getAttribute("aria-checked")).toBe("false");
    expect(inboxEl()).toBeNull();

    act(() => toggle()!.click());
    await flush();

    expect(toggle()?.getAttribute("aria-checked")).toBe("true");
    expect(inboxEl()?.textContent).toBe("~/Downloads/Persona");
  });

  it("follows external machine.file_transfer updates when idle", async () => {
    vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(json({ enabled: false }))));

    act(() => root.render(<FileTransferSection machine={makeMachine({ file_transfer: { enabled: false } })} />));
    await flush();
    expect(toggle()?.getAttribute("aria-checked")).toBe("false");
    expect(inboxEl()).toBeNull();

    // Another device enables file transfer and the hub pushes the new machine snapshot.
    act(() => root.render(
      <FileTransferSection machine={makeMachine({ file_transfer: { enabled: true, inbox: "~/Shared" } })} />,
    ));
    expect(toggle()?.getAttribute("aria-checked")).toBe("true");
    expect(inboxEl()?.textContent).toBe("~/Shared");

    // Another device turns it back off.
    act(() => root.render(<FileTransferSection machine={makeMachine({ file_transfer: { enabled: false } })} />));
    expect(toggle()?.getAttribute("aria-checked")).toBe("false");
    expect(inboxEl()).toBeNull();
  });
});
