// @vitest-environment jsdom
// A picture whose URL could not be signed is a picture that did not load (#39424): a document card's thumbnail becomes
// the file's glyph, a reply's picture a file card, a reply's web picture the failed tile whose click retries. A web
// picture inside a line of text, through the hub, ends as the gate's retry button, never the browser's broken icon.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setToken } from "../lib/api";
import { getState } from "../lib/store";
import { REMOTE_IMAGES_FEATURE } from "../lib/reply-images";
import { resetSignedURLCache } from "../lib/url-sign";
import { mockUrlSignResponse } from "../test/url-sign-fixture";
import { DocumentCards, ReplyFiles } from "../views/chat/FileCards";
import { Markdown } from "./Markdown";
import { forgetMarkdown } from "./markdown-cache";
import { loadReplyImages } from "./reply-images-lazy";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
(globalThis as { ResizeObserver?: unknown }).ResizeObserver ??= class {
  observe() {}
  unobserve() {}
  disconnect() {}
};

let host: HTMLDivElement;
let root: Root;
/** The status every sign answers with (200 signs). */
let signStatus = 200;
/** What a picture's own URL answers (the picture loaders' probe). */
let fileStatus = 404;
let signs = 0;

const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};
/** Until `ready` holds (a lazy chunk resolves at its own pace), at most about 3 s. */
const until = async (ready: () => boolean) => {
  for (let i = 0; i < 300 && !ready(); i++) await act(async () => { await new Promise((r) => setTimeout(r, 10)); });
};

beforeEach(async () => {
  resetSignedURLCache();
  setToken("tok-test");
  signStatus = 200;
  fileStatus = 404;
  signs = 0;
  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
    if (url.endsWith("/api/v1/auth/url-sign")) {
      signs++;
      if (signStatus !== 200) return new Response(JSON.stringify({ error: "unavailable" }), { status: signStatus, headers: { "Content-Type": "application/json" } });
      return new Response(JSON.stringify(mockUrlSignResponse(init)), { status: 200, headers: { "Content-Type": "application/json" } });
    }
    return new Response("", { status: fileStatus });
  });
  forgetMarkdown();
  await loadReplyImages();
  await import("./ReplyImages");
  await import("./ExternalImageGate");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  Object.assign(getState(), { features: [] });
  resetSignedURLCache();
  vi.unstubAllGlobals();
});

describe("a sign that failed counts as a picture that did not load", () => {
  it("turns a document card's thumbnail into the file's glyph", async () => {
    signStatus = 503;
    await act(async () => root.render(<DocumentCards files={[{ kind: "file", path: "/w/notes.docx", name: "notes.docx" }]} mid="m1" cwd="/w" />));
    await flush();
    expect(host.querySelector('[data-testid="document-card"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="document-card"] img')).toBeNull();
  });

  it("turns a reply's picture into a file card", async () => {
    signStatus = 503;
    await act(async () => root.render(<ReplyFiles text="" mid="m1" cwd="/w" files={[{ kind: "image", path: "/w/shot.png", name: "shot.png" }]} />));
    await flush();
    expect(host.querySelector("[data-reply-files] img")).toBeNull();
    expect(host.textContent).toContain("shot.png");
  });

  it("turns a reply's web picture into the failed tile, and its click tries again", async () => {
    Object.assign(getState(), { features: [REMOTE_IMAGES_FEATURE] });
    signStatus = 503;
    await act(async () => root.render(<Markdown text={"Here:\n\n![room](https://img.example.com/c.jpg)"} lineBreaks />));
    await until(() => host.querySelector("[data-reply-picture]") !== null);
    await flush();
    const tile = host.querySelector<HTMLElement>("[data-reply-picture]")!;
    expect(tile.getAttribute("data-reply-picture")).toBe("failed");

    signStatus = 200;
    const before = signs;
    await act(async () => tile.click());
    await flush();
    expect(signs).toBeGreaterThan(before);
    expect(host.querySelector("[data-reply-picture] img")?.getAttribute("src")).toMatch(/^\/api\/v1\/remote-image\?url=.*&sig=v1\.test$/);
  });
});

describe("a web picture inside a line of text, through the hub", () => {
  const line = "an icon ![icon](https://img.example.com/i.png) in a line";
  beforeEach(() => Object.assign(getState(), { features: [REMOTE_IMAGES_FEATURE] }));

  it("ends as the gate's retry button, not the browser's broken icon, when it does not load", async () => {
    fileStatus = 404;
    await act(async () => root.render(<Markdown text={line} lineBreaks />));
    await flush();
    for (let i = 0; i < 4; i++) {
      const img = [...host.querySelectorAll<HTMLImageElement>("img")].find((el) => el.getAttribute("src"));
      if (!img) break;
      act(() => { img.dispatchEvent(new Event("error")); });
      await flush();
    }
    expect([...host.querySelectorAll("img")].filter((el) => el.getAttribute("src"))).toEqual([]);
    const retry = host.querySelector<HTMLButtonElement>('[data-external-image="retry"]');
    expect(retry).not.toBeNull();

    await act(async () => retry!.click());
    await flush();
    expect(host.querySelector('img[alt="icon"]')?.getAttribute("src")).toMatch(/^\/api\/v1\/remote-image\?url=.*&sig=v1\.test$/);
  });

  it("ends as the retry button when the hub refuses to sign it", async () => {
    signStatus = 403;
    await act(async () => root.render(<Markdown text={line} lineBreaks />));
    await flush();
    expect(host.querySelector('[data-external-image="retry"]')).not.toBeNull();
  });
});
