// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((media: string) => ({ matches: false, media, addEventListener() {}, removeEventListener() {} })) as typeof window.matchMedia;
});

vi.mock("../../ui/atoms", async (original) => ({ ...(await original<typeof import("../../ui/atoms")>()), toast: vi.fn() }));

import { setCsrf, setTransport } from "../api";
import type { AdminMachine } from "../types";
import { Machines } from "./Machines";

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (reason?: unknown) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

const jsonResponse = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });

const setInputValue = async (el: HTMLInputElement | HTMLTextAreaElement, value: string) => {
  const proto = el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
  const setter = Object.getOwnPropertyDescriptor(proto, "value")!.set!;
  await act(async () => {
    setter.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
    el.dispatchEvent(new Event("change", { bubbles: true }));
  });
};

const findButton = (label: string, container: ParentNode = document.body) =>
  [...container.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes(label));

const findExactButton = (label: string, container: ParentNode = document.body) =>
  [...container.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === label);

const findInputByLabel = (label: string, container: ParentNode = document.body) => {
  const lbl = [...container.querySelectorAll<HTMLLabelElement>("label")].find((l) => l.textContent?.trim() === label);
  expect(lbl).toBeDefined();
  return document.getElementById(lbl!.htmlFor) as HTMLInputElement | HTMLTextAreaElement;
};

const VALID_LINK = "persona://connector?addr=192.0.2.30:18663&fp=abcdef0123456789&code=123456";

const sampleMachine = (id: string, extra: Partial<AdminMachine> = {}): AdminMachine => ({
  id,
  name: id,
  kind: "link",
  online: true,
  state: "active",
  ...extra,
});

beforeEach(() => {
  vi.useFakeTimers();
  setCsrf("tok");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  setTransport((path, init) => fetch(path, init));
  setCsrf("");
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("admin Machines dialogs and row mutations", () => {
  it("does not wipe newly typed AddLink fields when reopened within 200ms of closing", async () => {
    setTransport(async (path) => {
      if (path === "/api/v1/admin/machines") return jsonResponse({ machines: [], tls: true, restart: { required: false, reasons: [] } });
      return jsonResponse({});
    });

    act(() => root.render(<Machines />));
    await flush();

    // Open AddLink, type an id, cancel.
    await act(async () => findButton(t("admin-pages-machines.way_link"), host)!.click());
    await flush();
    await setInputValue(findInputByLabel("id"), "old-laptop");
    await act(async () => findExactButton(t("common.cancel"))!.click());
    await flush();

    // Reopen within 200ms and type a new id.
    await act(async () => { vi.advanceTimersByTime(50); });
    await act(async () => findButton(t("admin-pages-machines.way_link"), host)!.click());
    await flush();
    await setInputValue(findInputByLabel("id"), "new-laptop");

    // Passing the original 200ms close timeout must NOT wipe the reopened dialog's input.
    await act(async () => { vi.advanceTimersByTime(250); });
    await flush();
    expect(findInputByLabel("id").value).toBe("new-laptop");
  });

  it("blocks duplicate AddLink submissions and fences stale AddLink responses across close and reopen", async () => {
    const addGate = deferred<Response>();
    let postCount = 0;

    setTransport(async (path, init) => {
      if (path === "/api/v1/admin/machines" && init.method === "POST") {
        postCount++;
        return addGate.promise;
      }
      if (path === "/api/v1/admin/machines") return jsonResponse({ machines: [], tls: true, restart: { required: false, reasons: [] } });
      return jsonResponse({});
    });

    act(() => root.render(<Machines />));
    await flush();

    await act(async () => findButton(t("admin-pages-machines.way_link"), host)!.click());
    await flush();
    await setInputValue(findInputByLabel("id"), "box-a");

    const submitBtn = findExactButton(t("admin-pages-machines.add_and_pair"))!;
    await act(async () => {
      submitBtn.click();
      submitBtn.click();
    });
    expect(postCount).toBe(1);

    // Close dialog while POST is still in flight, wait past reset timer, then reopen fresh.
    await act(async () => findExactButton(t("common.cancel"))!.click());
    await act(async () => { vi.advanceTimersByTime(300); });
    await flush();
    await act(async () => findButton(t("admin-pages-machines.way_link"), host)!.click());
    await flush();

    // Rejecting the stale POST must NOT inject an error into the reopened AddLink dialog.
    addGate.resolve(jsonResponse({ error: "stale add failed" }, 500));
    await flush();
    expect(document.body.querySelector('[role="alert"]')).toBeNull();
  });

  it("preserves AddService input across quick reopen and blocks duplicate service submissions", async () => {
    const addGate = deferred<Response>();
    let postCount = 0;

    setTransport(async (path, init) => {
      if (path === "/api/v1/admin/machines" && init.method === "POST") {
        postCount++;
        return addGate.promise;
      }
      if (path === "/api/v1/admin/machines") return jsonResponse({ machines: [], tls: true, restart: { required: false, reasons: [] } });
      return jsonResponse({});
    });

    act(() => root.render(<Machines />));
    await flush();

    await act(async () => findButton(t("admin-pages-machines.way_service"), host)!.click());
    await flush();
    await setInputValue(findInputByLabel("id"), "svc-old");
    await act(async () => findExactButton(t("common.cancel"))!.click());
    await flush();

    await act(async () => { vi.advanceTimersByTime(50); });
    await act(async () => findButton(t("admin-pages-machines.way_service"), host)!.click());
    await flush();
    await setInputValue(findInputByLabel(t("admin-pages-machines.pair_link")), VALID_LINK);
    await setInputValue(findInputByLabel("id"), "svc-new");

    await act(async () => { vi.advanceTimersByTime(250); });
    await flush();
    expect(findInputByLabel("id").value).toBe("svc-new");

    const submitBtn = findExactButton(t("admin-pages-machines.pair_and_add"))!;
    await act(async () => {
      submitBtn.click();
      submitBtn.click();
    });
    expect(postCount).toBe(1);

    addGate.resolve(jsonResponse({ machine: sampleMachine("svc-new", { kind: "service" }) }));
    await flush();
  });

  it("blocks duplicate RenameForm PUTs and MachineRow reconnect POSTs on rapid double-click", async () => {
    const renameGate = deferred<Response>();
    const reconnectGate = deferred<Response>();
    let putCount = 0;
    let reconnectCount = 0;

    setTransport(async (path, init) => {
      if (path === "/api/v1/admin/machines") {
        return jsonResponse({ machines: [sampleMachine("box")], tls: true, restart: { required: false, reasons: [] } });
      }
      if (path === "/api/v1/admin/machines/box" && init.method === "PUT") {
        putCount++;
        return renameGate.promise;
      }
      if (path === "/api/v1/admin/machines/box/reconnect" && init.method === "POST") {
        reconnectCount++;
        return reconnectGate.promise;
      }
      return jsonResponse({});
    });

    act(() => root.render(<Machines />));
    await flush();

    // Double-click Reconnect
    const reconnectBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("admin-pages-machines.reconnect")}"]`)!;
    expect(reconnectBtn).not.toBeNull();
    await act(async () => {
      reconnectBtn.click();
      reconnectBtn.click();
    });
    expect(reconnectCount).toBe(1);
    reconnectGate.resolve(jsonResponse({}));
    await flush();

    // Open RenameForm and double-click Save
    const renameBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("admin-pages-machines.rename")}"]`)!;
    await act(async () => renameBtn.click());
    await flush();
    const saveBtn = findExactButton(t("common.save"), host)!;
    await act(async () => {
      saveBtn.click();
      saveBtn.click();
    });
    expect(putCount).toBe(1);
    renameGate.resolve(jsonResponse({ name: "box" }));
    await flush();
  });
});
