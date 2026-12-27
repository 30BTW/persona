// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { setToken } from "../../lib/api";
import { applyCompleteSessions, applyMachine, reset } from "../../lib/store";

const dummyRow = { machine_id: "m1", session_id: "s1", title: "Chat", cwd: "/work", status: "idle", state: "idle" } as never;
import { resetSignedURLCache } from "../../lib/url-sign";
import type { Item } from "../../lib/types";
import { mockUrlSignFetch } from "../../test/url-sign-fixture";
import { Toasts } from "../../ui/atoms";
import { ChatActionsContext } from "./chat-actions";
import { buildChatViewerImages, ChatImageViewer, ImageViewer } from "./ImageViewer";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const pngBytes = Uint8Array.from(atob("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jB0cAAAAASUVORK5CYII="), (c) => c.charCodeAt(0));
const pngB64 = btoa(String.fromCharCode(...pngBytes));

describe("ImageViewer original image preference and fallback", () => {
  let host: HTMLDivElement;
  let root: Root;
  let fetchMock: ReturnType<typeof vi.fn<typeof fetch>>;
  let saves: { name: string; href: string }[];
  const createURL = vi.fn(() => "blob:download-test");
  const revokeURL = vi.fn();
  const originalCreateURL = URL.createObjectURL;
  const originalRevokeURL = URL.revokeObjectURL;
  const flush = async () => { for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); }); };

  beforeEach(() => {
    vi.stubGlobal("matchMedia", (media: string) => ({
      matches: media.includes("prefers-reduced-motion"),
      media,
      onchange: null,
      addEventListener() {},
      removeEventListener() {},
      addListener() {},
      removeListener() {},
      dispatchEvent: () => false,
    }));
    vi.stubGlobal("ResizeObserver", class { observe() {} disconnect() {} });
    saves = [];
    createURL.mockClear();
    revokeURL.mockClear();
    URL.createObjectURL = createURL;
    URL.revokeObjectURL = revokeURL;
    resetSignedURLCache();
    reset();
    setToken("synthetic-token");
    applyCompleteSessions([dummyRow], [], {
      features: ["upload_attachment", "url_sign"],
      machines: [{ id: "m1", name: "Mac", online: true, os: "darwin", arch: "arm64" } as never],
    });
    fetchMock = vi.fn<typeof fetch>();
    vi.stubGlobal("fetch", mockUrlSignFetch(fetchMock));
    vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (this: HTMLAnchorElement) {
      saves.push({ name: this.download, href: this.getAttribute("href") ?? "" });
    });
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    await act(async () => root.unmount());
    host.remove();
    URL.createObjectURL = originalCreateURL;
    URL.revokeObjectURL = originalRevokeURL;
    resetSignedURLCache();
    reset();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it("prefers the preserved original URL in ChatImageViewer and falls back seamlessly on 404/error without loops", async () => {
    const item: Item = {
      id: "u1#0",
      seq: 1,
      role: "user",
      kind: "image",
      image: {
        mime: "image/jpeg",
        data: pngB64,
        original_path: "/home/demo/.persona/uploads/2026-12-27/retina.png",
      },
    };
    await act(async () => root.render(
      <ChatActionsContext.Provider value={{ draftKey: "m1/s1", canCompose: false, speaker: "Agent", title: "Chat", images: () => [item] }}>
        <Toasts />
        <ChatImageViewer item={item} mid="m1" sid="s1" onClose={() => {}} />
      </ChatActionsContext.Provider>,
    ));
    await flush();

    const img = () => document.querySelector<HTMLImageElement>('[role="dialog"] img')!;
    expect(img().getAttribute("src")).toContain("/api/v1/machines/m1/file/download?path=%2Fhome%2Fdemo%2F.persona%2Fuploads%2F2026-12-27%2Fretina.png");
    expect(img().getAttribute("src")).toContain("inline=1");
    expect(img().getAttribute("src")).toContain("sig=v1.test");

    // Simulate deleted/missing original (HTTP 404 on <img>): immediately falls back to transcript inline image.
    await act(async () => img().dispatchEvent(new Event("error")));
    await flush();
    expect(img().getAttribute("src")).toBe(`data:image/jpeg;base64,${pngB64}`);

    // Clicking Open in new tab after fallback opens the fallback blob rather than the failed original URL.
    const openSpy = vi.spyOn(window, "open").mockReturnValue(null);
    fetchMock.mockResolvedValueOnce(new Response(pngBytes, { status: 200, headers: { "Content-Type": "image/jpeg" } }));
    const openBtn = document.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-imageviewer.open_in_new_tab")}"]`)!;
    await act(async () => openBtn.click());
    await flush();
    expect(openSpy).toHaveBeenCalledExactlyOnceWith("blob:download-test", "_blank", "noopener,noreferrer");
  });

  it("skips original file fetch immediately when the source machine is offline", async () => {
    applyMachine({ id: "m1", name: "Mac", online: false, os: "darwin", arch: "arm64" } as never);
    const item: Item = {
      id: "u2#0",
      seq: 1,
      role: "user",
      kind: "image",
      image: {
        mime: "image/jpeg",
        data: pngB64,
        original_path: "/home/demo/.persona/uploads/2026-12-27/retina.png",
      },
    };
    await act(async () => root.render(
      <ChatImageViewer item={item} mid="m1" sid="s1" onClose={() => {}} />,
    ));
    await flush();
    expect(document.querySelector<HTMLImageElement>('[role="dialog"] img')?.getAttribute("src")).toBe(`data:image/jpeg;base64,${pngB64}`);
  });

  it("falls back to fallbackSrc when URL signing fails (e.g. 403 forbidden)", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response('{"error":"forbidden"}', { status: 403 })));
    await act(async () => root.render(
      <ImageViewer
        images={[{
          id: "orig-403",
          src: "/api/v1/machines/m1/file/download?path=%2Fuploads%2Fsecret.png&inline=1",
          fallbackSrc: `data:image/jpeg;base64,${pngB64}`,
          name: "secret.png",
        }]}
        start={0}
        onClose={() => {}}
      />,
    ));
    await flush();
    expect(document.querySelector<HTMLImageElement>('[role="dialog"] img')?.getAttribute("src")).toBe(`data:image/jpeg;base64,${pngB64}`);
  });

  it("downloads and copies from fallbackSrc when the original returns 404, using a matching extension", async () => {
    const primary = "/api/v1/machines/m1/file/download?path=%2Fuploads%2Ffull.png&inline=1";
    const fallback = "/api/v1/sessions/m1/s1/items/u1/image";
    await act(async () => root.render(
      <>
        <Toasts />
        <ImageViewer
          images={[{ id: "dl-fb", src: primary, fallbackSrc: fallback, name: "full.png" }]}
          start={0}
          onClose={() => {}}
        />
      </>,
    ));
    await flush();
    const downloadBtn = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === t("chat-imageviewer.download"))!;
    fetchMock
      .mockResolvedValueOnce(new Response("not found", { status: 404 }))
      .mockResolvedValueOnce(new Response(pngBytes, { status: 200, headers: { "Content-Type": "image/jpeg" } }));
    await act(async () => downloadBtn.click());
    await flush();
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(fetchMock.mock.calls[0][0]).toBe(primary);
    expect(fetchMock.mock.calls[1][0]).toBe(fallback);
    expect(saves).toEqual([{ name: "image-1.jpg", href: "blob:download-test" }]);
  });

  it("groups slices of one long image into a single original viewer entry and expands back to slices on error", async () => {
    const orig = "/home/demo/.persona/uploads/2026-12-27/long.png";
    const slices: Item[] = [
      { id: "u9#0", seq: 1, role: "user", kind: "image", image: { mime: "image/jpeg", data: pngB64, original_path: orig } },
      { id: "u9#1", seq: 1, role: "user", kind: "image", image: { mime: "image/jpeg", data: pngB64, original_path: orig } },
      { id: "u9#2", seq: 1, role: "user", kind: "image", image: { mime: "image/jpeg", data: pngB64, original_path: orig } },
    ];
    const built = buildChatViewerImages(slices, "u9#1", "m1", "s1");
    expect(built.images).toHaveLength(1);
    expect(built.index).toBe(0);
    expect(built.images[0].fallbackGroup?.images).toHaveLength(3);
    expect(built.images[0].fallbackGroup?.preferredIndex).toBe(1);

    await act(async () => root.render(
      <ChatActionsContext.Provider value={{ draftKey: "m1/s1", canCompose: false, speaker: "Agent", title: "Chat", images: () => slices }}>
        <ChatImageViewer item={slices[1]} mid="m1" sid="s1" onClose={() => {}} />
      </ChatActionsContext.Provider>,
    ));
    await flush();
    const img = () => document.querySelector<HTMLImageElement>('[role="dialog"] img')!;
    expect(img().getAttribute("src")).toContain("long.png");
    // Only 1 entry while original is active (no counter pill).
    expect(document.querySelector('[role="dialog"]')?.textContent).not.toContain("2 / 3");

    // When original fails to load, the viewer expands to all 3 slices positioned at slice 2 ("2 / 3").
    await act(async () => img().dispatchEvent(new Event("error")));
    await flush();
    expect(document.querySelector('[role="dialog"]')?.textContent).toContain("2 / 3");
    expect(img().getAttribute("src")).toBe(`data:image/jpeg;base64,${pngB64}`);
  });
});
