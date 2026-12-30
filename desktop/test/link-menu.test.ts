import assert from "node:assert/strict";
import { EventEmitter } from "node:events";
import { join } from "node:path";
import test from "node:test";
import type { BaseWindow, BrowserWindow, ContextMenuParams, MenuItemConstructorOptions } from "electron";
import { EntryPreferences } from "../src/entry-preferences.js";
import { installFileMenu } from "../src/file-menu.js";
import { copyableLinkURL, installLinkMenu, linkMenuTarget } from "../src/link-menu.js";
import { LINK } from "../src/shell-actions.js";
import { loadStrings } from "../src/strings.js";
import { parseHubAddress } from "../src/urls.js";

const hub = parseHubAddress("https://hub.example/base");
const pageURL = hub.url.href + "s/example";
const LOCALES = join(import.meta.dirname, "..", "..", "src", "locales");
const turn = () => new Promise<void>(resolve => setImmediate(resolve));

test("copyableLinkURL allows only safe schemes and rejects credentials, control chars, and unsafe protocols", () => {
  for (const [input, expected] of [
    ["https://example.com/docs?q=1#top", "https://example.com/docs?q=1#top"],
    ["http://localhost:8080/path", "http://localhost:8080/path"],
    ["mailto:me@example.com?subject=Hello", "mailto:me@example.com?subject=Hello"],
    ["mailto:?subject=Share", "mailto:?subject=Share"],
    ["tel:+1-555-0100", "tel:+1-555-0100"],
    ["persona://open/s/mac/chat?at=1", "persona://open/s/mac/chat?at=1"],
    ["  https://example.com/trimmed  ", "https://example.com/trimmed"],
  ] as const) {
    assert.equal(copyableLinkURL(input), expected, input);
  }

  for (const rejected of [
    "",
    "   ",
    "not a url",
    "javascript:alert(1)",
    "JAVASCRIPT:void(0)",
    "vbscript:msgbox(1)",
    "data:text/html,<script>alert(1)</script>",
    "blob:https://hub.example/1234",
    "file:///etc/passwd",
    "about:blank",
    "chrome://settings",
    "persona-setup://app/",
    "persona-island://app/",
    "jarvis://open/s/mac/chat",
    "persona:opaque",
    "https://user:pass@example.com/",
    "https://user@example.com/",
    "https://@example.com/",
    "persona://user:pass@open/chat",
    "mailto://user:pass@example.com",
    "tel://+15550100",
    "mailto:",
    "tel:",
    "https://example.com:0/",
    "https://example.com/\nfoo",
    "https://example.com/\rfoo",
    "https://example.com/\tfoo",
    "https://example.com/\0foo",
    "https://example.com/\x7ffoo",
    "https://example.com/\u0085foo",
    "https://example.com/" + "a".repeat(70_000),
  ]) {
    assert.equal(copyableLinkURL(rejected), undefined, rejected);
  }
});

test("linkMenuTarget ignores video media targets and never reads srcURL", () => {
  assert.equal(
    linkMenuTarget({ mediaType: "none", linkURL: "https://example.com/guide" }),
    "https://example.com/guide",
  );
  assert.equal(
    linkMenuTarget({ mediaType: "video", linkURL: "https://example.com/guide" }),
    undefined,
  );
  assert.equal(
    linkMenuTarget({
      mediaType: "video",
      linkURL: "",
      srcURL: hub.url.href + "api/v1/machines/mac/file/download?path=%2Ftmp%2Fclip.mp4&sig=secret",
    } as ContextMenuParams),
    undefined,
  );
});

function createLinkFixture() {
  let currentHub: ReturnType<typeof parseHubAddress> | undefined = hub;
  let currentURL = pageURL;
  let windowDestroyed = false;
  let nativeDestroyed = false;
  let contentsDestroyed = false;
  const frame: { detached?: boolean } = {};
  const contents = Object.assign(new EventEmitter(), {
    mainFrame: frame,
    getURL: () => currentURL,
    isDestroyed: () => contentsDestroyed,
  });
  const window = { webContents: contents, isDestroyed: () => windowDestroyed } as unknown as BrowserWindow;
  const nativeWindow = { isDestroyed: () => nativeDestroyed } as unknown as BaseWindow;
  const copied: string[] = [];
  const popups: Array<{ items: MenuItemConstructorOptions[]; opts: { window?: unknown; x?: number; y?: number } }> = [];
  const native = {
    Menu: {
      buildFromTemplate: (items: MenuItemConstructorOptions[]) => ({
        popup: (opts: { window?: unknown; x?: number; y?: number }) => {
          popups.push({ items, opts });
        },
      }),
    },
    clipboard: {
      writeText: (text: string) => { copied.push(text); },
    },
  };
  const showLinkMenu = installLinkMenu(
    window,
    () => currentHub,
    { [LINK.copy]: "Copy Link" },
    native as unknown as Parameters<typeof installLinkMenu>[3],
    nativeWindow,
  );
  return {
    contents,
    window,
    nativeWindow,
    frame,
    copied,
    popups,
    showLinkMenu,
    setHub: (next: ReturnType<typeof parseHubAddress> | undefined) => { currentHub = next; },
    setURL: (next: string) => { currentURL = next; },
    destroyWindow: () => { windowDestroyed = true; },
    destroyNativeWindow: () => { nativeDestroyed = true; },
    destroyContents: () => { contentsDestroyed = true; },
    emitContext(params: Partial<ContextMenuParams>) {
      let defaultPrevented = false;
      const event = {
        get defaultPrevented() { return defaultPrevented; },
        preventDefault() { defaultPrevented = true; },
      };
      contents.emit("context-menu", event, {
        pageURL: currentURL,
        frame,
        mediaType: "none",
        linkURL: "",
        srcURL: "",
        x: 24,
        y: 36,
        ...params,
      });
      return defaultPrevented;
    },
  };
}

test("right-clicking a safe hyperlink opens native Copy Link on nativeWindow and copies only on click", () => {
  const f = createLinkFixture();
  const prevented = f.emitContext({ linkURL: "https://example.com/a?b=1" });
  assert.equal(prevented, true);
  assert.equal(f.popups.length, 1);
  assert.equal(f.popups[0]!.opts.window, f.nativeWindow);
  assert.equal(f.popups[0]!.opts.x, 24);
  assert.equal(f.popups[0]!.opts.y, 36);
  assert.deepEqual(f.popups[0]!.items.map(i => i.label), ["Copy Link"]);
  assert.deepEqual(f.copied, []);

  Reflect.apply(f.popups[0]!.items[0]!.click!, undefined, []);
  assert.deepEqual(f.copied, ["https://example.com/a?b=1"]);

  // Non-link and unsafe-link right-clicks leave the event alone.
  assert.equal(f.emitContext({ linkURL: "" }), false);
  assert.equal(f.emitContext({ linkURL: "javascript:alert(1)" }), false);
  assert.equal(f.popups.length, 1);
});

test("frame, origin, hub, and stale-window guards block opening and stale click dispatch", () => {
  const f = createLinkFixture();
  const url = "https://example.com/docs";
  assert.equal(f.emitContext({ linkURL: url, frame: {} as ContextMenuParams["frame"] }), false);
  assert.equal(f.emitContext({ linkURL: url, pageURL: "https://other.example/base/s/example" }), false);
  assert.equal(f.emitContext({ linkURL: url, pageURL: hub.url.href + "different" }), false);

  f.frame.detached = true;
  assert.equal(f.emitContext({ linkURL: url }), false);
  f.frame.detached = false;

  // Stale click after URL navigation must not copy.
  assert.equal(f.emitContext({ linkURL: url }), true);
  const firstClick = f.popups[0]!.items[0]!.click!;
  f.setURL(hub.url.href + "s/other");
  Reflect.apply(firstClick, undefined, []);
  assert.deepEqual(f.copied, []);

  // Stale click after a newer context menu event must not copy.
  assert.equal(f.emitContext({ linkURL: "https://example.com/first" }), true);
  const supersededClick = f.popups[1]!.items[0]!.click!;
  assert.equal(f.emitContext({ linkURL: "" }), false);
  Reflect.apply(supersededClick, undefined, []);
  assert.deepEqual(f.copied, []);

  // Stale click after hub switch or destroyed nativeWindow must not copy.
  assert.equal(f.emitContext({ linkURL: "https://example.com/second" }), true);
  const hubStaleClick = f.popups[2]!.items[0]!.click!;
  f.setHub(undefined);
  Reflect.apply(hubStaleClick, undefined, []);
  assert.deepEqual(f.copied, []);

  f.setHub(hub);
  assert.equal(f.emitContext({ linkURL: "https://example.com/third" }), true);
  const destroyedClick = f.popups[3]!.items[0]!.click!;
  f.destroyNativeWindow();
  Reflect.apply(destroyedClick, undefined, []);
  assert.deepEqual(f.copied, []);
});

test("Mac file-menu cooperation avoids duplicate popups, falls back for remote non-video files, and never copies signed videos", async () => {
  const entries = new EntryPreferences("darwin", { update: async () => {} }, { fileMenu: true });
  const frame: { detached?: boolean } = {};
  const contents = Object.assign(new EventEmitter(), {
    mainFrame: frame,
    getURL: () => pageURL,
    isDestroyed: () => false,
  });
  const window = { webContents: contents, isDestroyed: () => false } as unknown as BrowserWindow;
  const nativeWindow = { isDestroyed: () => false } as unknown as BaseWindow;
  let local = true;
  const copied: string[] = [];
  const poppedLabels: string[][] = [];
  let lastItems: MenuItemConstructorOptions[] = [];
  const trackingMenuAPI = {
    buildFromTemplate: (items: MenuItemConstructorOptions[]) => ({
      popup: () => {
        lastItems = items;
        poppedLabels.push(items.filter(i => i.click).map(i => String(i.label)));
      },
    }),
  };
  const strings = {
    file_play_browser: "Browser",
    file_play_default: "Player",
    file_show_finder: "Finder",
    file_open_failed: "Failed",
    [LINK.copy]: "Copy Link",
  };

  let showLinkMenu: ((params: ContextMenuParams) => boolean) | undefined;
  installFileMenu(
    window,
    () => hub,
    strings,
    {
      Menu: trackingMenuAPI,
      shell: { openPath: async () => "", openExternal: async () => {}, showItemInFolder: () => {} },
      dialog: { showMessageBox: () => {} },
    } as unknown as Parameters<typeof installFileMenu>[3],
    entries,
    async () => local,
    nativeWindow,
    params => { showLinkMenu?.(params); },
  );
  showLinkMenu = installLinkMenu(
    window,
    () => hub,
    strings,
    { Menu: trackingMenuAPI, clipboard: { writeText: (t: string) => { copied.push(t); } } } as unknown as Parameters<typeof installLinkMenu>[3],
    nativeWindow,
  );

  const emit = async (source: Partial<ContextMenuParams>) => {
    let defaultPrevented = false;
    const event = {
      get defaultPrevented() { return defaultPrevented; },
      preventDefault() { defaultPrevented = true; },
    };
    contents.emit("context-menu", event, {
      pageURL,
      frame,
      mediaType: "none",
      linkURL: "",
      srcURL: "",
      x: 10,
      y: 20,
      ...source,
    });
    await turn();
    return defaultPrevented;
  };

  const localTextFile = hub.url.href + "file?machine=mac&path=%2Ftmp%2Fnotes.txt";
  const remoteMkvVideo = hub.url.href + "api/v1/machines/mac/file/download?path=%2Ftmp%2Fclip.mkv&sig=secret";

  // 1. Local file link: file menu appears once; no duplicate Copy Link popup.
  assert.equal(await emit({ linkURL: localTextFile }), true);
  assert.deepEqual(poppedLabels, [["Finder"]]);

  // 2. Remote non-video file link: no file actions apply, so it falls back to Copy Link.
  local = false;
  assert.equal(await emit({ linkURL: localTextFile }), true);
  assert.deepEqual(poppedLabels, [["Finder"], ["Copy Link"]]);
  Reflect.apply(lastItems[0]!.click!, undefined, []);
  assert.deepEqual(copied, [localTextFile]);

  // 3. Remote non-browser-playable signed <video>: never copies signed srcURL and opens no menu.
  assert.equal(await emit({ mediaType: "video", srcURL: remoteMkvVideo, linkURL: "" }), true);
  assert.deepEqual(poppedLabels, [["Finder"], ["Copy Link"]]);
  assert.deepEqual(copied, [localTextFile]);

  // 4. Ordinary external link while fileMenu is enabled: Copy Link opens immediately.
  assert.equal(await emit({ linkURL: "https://example.com/ordinary" }), true);
  assert.deepEqual(poppedLabels, [["Finder"], ["Copy Link"], ["Copy Link"]]);

  // 5. With fileMenu disabled, file link gets Copy Link directly.
  await entries.setShortcut("fileMenu", false);
  local = true;
  assert.equal(await emit({ linkURL: localTextFile }), true);
  assert.deepEqual(poppedLabels.at(-1), ["Copy Link"]);
});

test("Copy Link label is localized in en, zh-Hans, and ja", async () => {
  const en = await loadStrings(LOCALES, "en");
  const zh = await loadStrings(LOCALES, "zh-Hans");
  const ja = await loadStrings(LOCALES, "ja");
  assert.equal(en[LINK.copy], "Copy Link");
  assert.equal(zh[LINK.copy], "复制链接");
  assert.equal(ja[LINK.copy], "リンクをコピー");
});
