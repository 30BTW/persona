// @vitest-environment jsdom
// Inbox folders (docs/assistant/inbox.md "Folders"): the folder bar's crumbs and subfolders, "Move to folder…" sending the
// path (or handing the item back to AI), and the folder settings.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { InboxItem } from "../../lib/inbox";
import { loadFolderSettings, resetFolderSettings } from "../../lib/inbox-folders";

vi.mock("../../ui/atoms", async (original) => ({ ...(await original<typeof import("../../ui/atoms")>()), toast: vi.fn() }));
import { FolderBar, FolderDialogHost, FolderSettingsDialog, MoveFolderDialog, openFolderDialog } from "./InboxFolders";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const item = (id: string, folder?: string, over: Partial<InboxItem> = {}): InboxItem => ({
  id, source: "mail", kind: "mail", account: "a", account_name: "me@example.com", title: `示例 ${id}`, preview: "", count: 1, tier: "fyi", folder, ...over,
});
const items = [item("mail:1", "work/alerts/ci"), item("mail:2", "work/alerts/engine"), item("mail:3", "projects/foo"), item("mail:4")];

let host: HTMLDivElement;
let root: Root;
let fetcher: ReturnType<typeof vi.fn>;
const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};
const button = (text: string) => [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === text);
const call = (method: string, url: string) => fetcher.mock.calls.find(([u, init]) => u === url && (init?.method ?? "GET") === method);

beforeEach(() => {
  resetFolderSettings();
  fetcher = vi.fn().mockImplementation(async (url: string, init?: { method?: string; body?: string }) => {
    let body: unknown = {};
    if (url.startsWith("/api/v1/inbox?")) body = { items };
    else if (url === "/api/v1/inbox/folders") body = init?.method === "PUT" ? { enabled: true, rules: "规则", folders: [] } : { enabled: false, rules: "", folders: [] };
    else if (url.endsWith("/folder")) body = { ...items[3], ...JSON.parse(init?.body ?? "{}"), folder_by: "user" };
    return { ok: true, status: 200, text: async () => JSON.stringify(body) };
  });
  vi.stubGlobal("fetch", fetcher);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

describe("收件箱文件夹", () => {
  it("shows the top folders and the unfiled, then the crumbs down to the one picked", () => {
    const onPick = vi.fn();
    act(() => root.render(<FolderBar items={items} folder="" onPick={onPick} />));
    expect(button("projects1")).toBeTruthy();
    expect(button("work2")).toBeTruthy();
    act(() => button("未归档1")!.click());
    expect(onPick).toHaveBeenLastCalledWith("/");
    act(() => button("work2")!.click());
    expect(onPick).toHaveBeenLastCalledWith("work");

    act(() => root.render(<FolderBar items={items} folder="work/alerts" onPick={onPick} />));
    const crumbs = [...document.querySelectorAll("ol button")].map((b) => b.textContent);
    expect(crumbs).toEqual(["全部文件夹", "work", "alerts"]);
    expect(document.querySelector('ol button[aria-current="page"]')?.textContent).toBe("alerts");
    expect(button("ci1")).toBeTruthy();
    expect(button("未归档1")).toBeUndefined(); // only at the top
    act(() => button("work")!.click());
    expect(onPick).toHaveBeenLastCalledWith("work");
  });

  it("moves an item to the folder typed, normalized, or hands it back to AI", async () => {
    const onClose = vi.fn();
    act(() => root.render(<MoveFolderDialog item={items[3]} onClose={onClose} />));
    await flush();
    const input = document.querySelector<HTMLInputElement>("input")!;
    const setValue = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    act(() => {
      setValue.call(input, " work // alerts ");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    // the folders in use that match are offered
    expect(button("work/alerts/ci")).toBeTruthy();
    act(() => button("移动")!.click());
    await flush();
    const put = call("PUT", "/api/v1/inbox/mail:4/folder");
    expect(JSON.parse(put![1].body)).toEqual({ folder: "work/alerts" });
    expect(onClose).toHaveBeenCalled();

    act(() => root.render(<MoveFolderDialog key="2" item={{ ...items[0], folder_by: "model" }} onClose={onClose} />));
    await flush();
    act(() => button("交给 AI")!.click());
    await flush();
    expect(JSON.parse(call("PUT", "/api/v1/inbox/mail:1/folder")![1].body)).toEqual({ folder: null });
  });

  it("turns automatic folders on with the user's rules", async () => {
    const onClose = vi.fn();
    act(() => root.render(<FolderSettingsDialog onClose={onClose} />));
    await flush();
    const sw = document.querySelector<HTMLButtonElement>('[role="switch"]')!;
    expect(sw.getAttribute("aria-checked")).toBe("false");
    act(() => sw.click());
    const area = document.querySelector<HTMLTextAreaElement>("textarea")!;
    const setValue = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
    act(() => {
      setValue.call(area, "规则");
      area.dispatchEvent(new Event("input", { bubbles: true }));
    });
    act(() => button("保存")!.click());
    await flush();
    expect(JSON.parse(call("PUT", "/api/v1/inbox/folders")![1].body)).toEqual({ enabled: true, rules: "规则" });
    expect(onClose).toHaveBeenCalled();
  });

  it("deduplicates rapid Move clicks and does not close a replacement FolderDialogHost dialog when an earlier move settles", async () => {
    let resolveMove!: () => void;
    let putCount = 0;
    fetcher.mockImplementation(async (url: string, init?: { method?: string; body?: string }) => {
      if (url.startsWith("/api/v1/inbox?")) return { ok: true, status: 200, text: async () => JSON.stringify({ items }) };
      if (url.endsWith("/folder") && init?.method === "PUT") {
        putCount += 1;
        await new Promise<void>((r) => { resolveMove = r; });
        return { ok: true, status: 200, text: async () => JSON.stringify({ ...items[3], ...JSON.parse(init.body ?? "{}"), folder_by: "user" }) };
      }
      return { ok: true, status: 200, text: async () => JSON.stringify({}) };
    });

    act(() => root.render(<FolderDialogHost />));
    try {
      act(() => openFolderDialog(items[3]));
      await flush();
      const input = document.querySelector<HTMLInputElement>("input")!;
      const setValue = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      act(() => {
        setValue.call(input, "work/new");
        input.dispatchEvent(new Event("input", { bubbles: true }));
      });
      const moveBtn = button("移动")!;
      act(() => {
        moveBtn.click();
        moveBtn.click();
      });
      expect(putCount).toBe(1);

      // Cancel the first move dialog while PUT is in flight, then open for another item.
      act(() => button("取消")!.click());
      expect(document.querySelector('[role="dialog"]')).toBeNull();
      act(() => openFolderDialog(items[0]));
      await flush();
      expect(document.querySelector('[role="dialog"]')).not.toBeNull();

      // When the first move settles, it must not close the second item's dialog.
      await act(async () => { resolveMove(); });
      await flush();
      expect(document.querySelector('[role="dialog"]')).not.toBeNull();
    } finally {
      const cancel = button("取消");
      if (cancel) act(() => cancel.click());
    }
  });

  it("deduplicates rapid Save clicks and ignores late onClose after FolderSettingsDialog unmounts", async () => {
    let resolveSave!: () => void;
    let putCount = 0;
    fetcher.mockImplementation(async (url: string, init?: { method?: string }) => {
      if (url === "/api/v1/inbox/folders" && init?.method === "PUT") {
        putCount += 1;
        await new Promise<void>((r) => { resolveSave = r; });
        return { ok: true, status: 200, text: async () => JSON.stringify({ enabled: true, rules: "规则" }) };
      }
      if (url === "/api/v1/inbox/folders") {
        return { ok: true, status: 200, text: async () => JSON.stringify({ enabled: false, rules: "" }) };
      }
      return { ok: true, status: 200, text: async () => JSON.stringify({}) };
    });

    const onClose = vi.fn();
    act(() => root.render(<FolderSettingsDialog onClose={onClose} />));
    await flush();
    const saveBtn = button("保存")!;
    act(() => {
      saveBtn.click();
      saveBtn.click();
    });
    expect(putCount).toBe(1);

    // Unmount while save is still in flight; late settlement must not call onClose.
    act(() => root.unmount());
    root = createRoot(host);
    await act(async () => { resolveSave(); });
    await flush();
    expect(onClose).not.toHaveBeenCalled();
  });

  it("preserves unsaved FolderSettingsDialog edits when settings reload in the background", async () => {
    const onClose = vi.fn();
    act(() => root.render(<FolderSettingsDialog onClose={onClose} />));
    await flush();
    const area = document.querySelector<HTMLTextAreaElement>("textarea")!;
    const setValue = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
    act(() => {
      setValue.call(area, "my unsaved draft rules");
      area.dispatchEvent(new Event("input", { bubbles: true }));
    });
    expect(area.value).toBe("my unsaved draft rules");

    // Background refresh emits a fresh settings snapshot.
    await act(async () => { await loadFolderSettings(true); });
    await flush();
    expect(document.querySelector<HTMLTextAreaElement>("textarea")!.value).toBe("my unsaved draft rules");
  });
});
