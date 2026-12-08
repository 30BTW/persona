// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import type { ForwardChat, ForwardPick } from "../../lib/forward";
import type { ShareImageSelectionSource, ShareImageSource } from "../../lib/share-image";
import type { Item, Session } from "../../lib/types";
import { disposeShareImageHost, ExportImage, keep, WIDTH_PRESETS } from "./ExportImage";
import { openShareImage, openShareMessage, openShareSelection } from "./share-image";

const toBlobMock = vi.hoisted(() => vi.fn());
const getFontEmbedCSSMock = vi.hoisted(() => vi.fn());

vi.mock("html-to-image", () => ({
  toBlob: (...args: unknown[]) => toBlobMock(...args),
  getFontEmbedCSS: (...args: unknown[]) => getFontEmbedCSSMock(...args),
}));

vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
let blobSeq = 0;

function mockLayout(el: HTMLElement) {
  Object.defineProperty(el, "offsetHeight", { configurable: true, get: () => 80 });
}

async function flushExport(ready: () => boolean = () => Boolean(document.querySelector("[data-export-page='1']"))) {
  const until = Date.now() + 2000;
  while (Date.now() < until) {
    await act(async () => {
      await new Promise((r) => setTimeout(r, 20));
    });
    if (ready()) return;
  }
}

const session = {
  machine_id: "m1",
  session_id: "s1",
  cwd: "/Users/example/secret-project",
  space_name: "SecretSpace",
} as Session;

const items: Item[] = [
  { id: "u#1", seq: 1, role: "user", kind: "text", text: "How do I configure retries?", ts: "2026-12-08T09:00:00Z" },
  {
    id: "r#2",
    seq: 2,
    role: "assistant",
    kind: "text",
    text: "Use exponential backoff:\n\n```ts\nconst retries = 3;\n```",
    ts: "2026-12-08T09:01:00Z",
  },
];

const chat: ForwardChat = {
  mid: "m1",
  sid: "s1",
  assistant: true,
  title: "Retry strategy",
  items,
  session,
  machine: "Secret-MacBook-Pro",
};

const userPick: ForwardPick = { itemId: "u#1", text: items[0].text!, isUser: true, ts: items[0].ts };
const replyPick: ForwardPick = { itemId: "r#2", text: items[1].text!, isUser: false, ts: items[1].ts };

const defaultSource: ShareImageSource = {
  kind: "messages",
  chat,
  without: [replyPick],
  with: [userPick, replyPick],
};

beforeEach(async () => {
  await initI18n("en");
  blobSeq = 0;
  document.documentElement.classList.remove("dark");
  toBlobMock.mockReset().mockImplementation(async () => new Blob([`png-${++blobSeq}`], { type: "image/png" }));
  getFontEmbedCSSMock.mockReset().mockResolvedValue("");
  vi.spyOn(URL, "createObjectURL").mockImplementation(() => `blob:test-${++blobSeq}`);
  vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
  vi.spyOn(HTMLElement.prototype, "offsetHeight", "get").mockReturnValue(96);
  vi.spyOn(HTMLImageElement.prototype, "complete", "get").mockReturnValue(true);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => {
    root.unmount();
    disposeShareImageHost();
  });
  host.remove();
  document.documentElement.classList.remove("dark");
  vi.restoreAllMocks();
  await initI18n("zh-Hans");
});

describe("ExportImage upgraded share-image dialog (#26108)", () => {
  it("renders brand footer with theme-matched Persona icon + github.com/nwverse/persona, framed card, and 390px default width", async () => {
    act(() => root.render(<ExportImage source={defaultSource} onClose={() => {}} />));
    await flushExport();

    const pageNode = document.querySelector<HTMLElement>("[data-export-page-node='1']");
    expect(pageNode).not.toBeNull();
    expect(pageNode?.dataset.exportWidth).toBe(String(WIDTH_PRESETS.narrow));
    expect(pageNode?.dataset.exportFramed).toBe("true");
    expect(pageNode?.dataset.exportTheme).toBe("light");
    expect(pageNode?.querySelector("[data-export-card]")?.getAttribute("data-export-card")).toBe("framed");

    const footer = pageNode?.querySelector("[data-export-brand-footer]");
    expect(footer?.textContent).toContain("Persona");
    expect(footer?.textContent).toContain("github.com/nwverse/persona");
    const icon = footer?.querySelector<HTMLImageElement>("[data-export-brand-icon]");
    expect(icon?.dataset.exportBrandIcon).toBe("light");
    expect(icon?.getAttribute("src")).toContain("app-icon-128.png");

    // Privacy guardrails: machine name and project path never leak into the exported sheet.
    expect(pageNode?.textContent).not.toContain("Secret-MacBook-Pro");
    expect(pageNode?.textContent).not.toContain("secret-project");
    expect(pageNode?.textContent).not.toContain("SecretSpace");

    expect(document.querySelector("[data-export-page='1']")).not.toBeNull();
  });

  it("switches theme bidirectionally (light page -> dark export, dark page -> light export) and updates icon + data-terminal-scheme", async () => {
    // 1. Light browser -> force Dark export
    act(() => root.render(<ExportImage source={defaultSource} onClose={() => {}} />));
    await flushExport();

    const darkBtn = [...document.querySelectorAll<HTMLButtonElement>('[role="radio"]')].find((b) => b.textContent === "Dark")!;
    act(() => darkBtn.click());
    await flushExport(() => document.querySelector<HTMLElement>("[data-export-page-node='1']")?.dataset.exportTheme === "dark" && Boolean(document.querySelector("[data-export-page='1']")));

    const darkNode = document.querySelector<HTMLElement>("[data-export-page-node='1']")!;
    expect(darkNode.dataset.exportTheme).toBe("dark");
    expect(darkNode.getAttribute("data-terminal-scheme")).toBe("dark");
    expect(darkNode.classList.contains("dark")).toBe(true);
    expect(darkNode.querySelector<HTMLImageElement>("[data-export-brand-icon]")?.getAttribute("src")).toContain("app-icon-dark-128.png");

    // 2. Dark browser -> force Light export
    act(() => {
      document.documentElement.classList.add("dark");
    });
    const lightBtn = [...document.querySelectorAll<HTMLButtonElement>('[role="radio"]')].find((b) => b.textContent === "Light")!;
    act(() => lightBtn.click());
    await flushExport(() => document.querySelector<HTMLElement>("[data-export-page-node='1']")?.dataset.exportTheme === "light" && Boolean(document.querySelector("[data-export-page='1']")));

    const lightNode = document.querySelector<HTMLElement>("[data-export-page-node='1']")!;
    expect(lightNode.dataset.exportTheme).toBe("light");
    expect(lightNode.getAttribute("data-terminal-scheme")).toBe("light");
    expect(lightNode.classList.contains("dark")).toBe(false);
    expect(lightNode.querySelector<HTMLImageElement>("[data-export-brand-icon]")?.getAttribute("src")).toContain("app-icon-128.png");
  });

  it("switches width preset (390px -> 640px), toggles card frame and brand footer, and syncs Include questions", async () => {
    const onIncludeChange = vi.fn();
    act(() => root.render(<ExportImage source={{ ...defaultSource, initialInclude: true, onIncludeChange }} onClose={() => {}} />));
    await flushExport();

    // Switch to Wide (640px)
    const wideBtn = [...document.querySelectorAll<HTMLButtonElement>('[role="radio"]')].find((b) => b.textContent === "Wide")!;
    act(() => wideBtn.click());
    await flushExport(() => document.querySelector<HTMLElement>("[data-export-page-node='1']")?.dataset.exportWidth === String(WIDTH_PRESETS.wide) && Boolean(document.querySelector("[data-export-page='1']")));
    expect(document.querySelector<HTMLElement>("[data-export-page-node='1']")?.dataset.exportWidth).toBe(String(WIDTH_PRESETS.wide));

    // Toggle Card frame off -> plain mode
    const frameSwitch = document.querySelector<HTMLButtonElement>('button[role="switch"][aria-label="Card frame"]')!;
    act(() => frameSwitch.click());
    await flushExport(() => document.querySelector<HTMLElement>("[data-export-page-node='1']")?.dataset.exportFramed === "false" && Boolean(document.querySelector("[data-export-page='1']")));
    const plainNode = document.querySelector<HTMLElement>("[data-export-page-node='1']")!;
    expect(plainNode.dataset.exportFramed).toBe("false");
    expect(plainNode.querySelector("[data-export-card]")?.getAttribute("data-export-card")).toBe("plain");

    // Toggle Show brand footer off -> footer disappears
    const footerSwitch = document.querySelector<HTMLButtonElement>('button[role="switch"][aria-label="Show brand footer"]')!;
    act(() => footerSwitch.click());
    await flushExport(() => !document.querySelector("[data-export-brand-footer]") && Boolean(document.querySelector("[data-export-page='1']")));
    expect(document.querySelector("[data-export-brand-footer]")).toBeNull();

    // Toggle Include questions -> syncs via callback
    const includeSwitch = document.querySelector<HTMLButtonElement>('button[role="switch"][aria-label="Include questions"]')!;
    act(() => includeSwitch.click());
    expect(onIncludeChange).toHaveBeenCalledWith(false);
  });

  it("filters code Copy buttons, table copy controls, floating HTML bars, and Mermaid toolbars via keep()", () => {
    const wrapper = document.createElement("div");
    wrapper.innerHTML = `
      <div data-code-bar><span>ts</span><button type="button">Copy</button></div>
      <div data-mermaid><svg></svg><button type="button">Zoom</button></div>
      <div data-table-copy><button type="button">Copy table</button></div>
      <div data-html-card-actions><span>Bar</span></div>
      <p>Kept text</p>
    `;
    mockLayout(wrapper);
    expect(keep(wrapper.querySelector("[data-code-bar] span")!)).toBe(true);
    expect(keep(wrapper.querySelector("[data-code-bar] button")!)).toBe(false);
    expect(keep(wrapper.querySelector("[data-mermaid] button")!)).toBe(false);
    expect(keep(wrapper.querySelector("[data-table-copy] button")!)).toBe(false);
    expect(keep(wrapper.querySelector("[data-html-card-actions]")!)).toBe(false);
    expect(keep(wrapper.querySelector("p")!)).toBe(true);
  });
});

describe("unified lazy share-image entry (views/chat/share-image.ts)", () => {
  it("mounts a single reusable host across repeated openShareImage / openShareMessage calls", async () => {
    await act(async () => {
      await openShareMessage(chat, replyPick);
    });
    await flushExport();

    expect(document.querySelectorAll("[data-share-image-host]")).toHaveLength(1);
    // Assistant reply includes its question, so Include questions switch is offered
    expect(document.querySelector('button[role="switch"][aria-label="Include questions"]')).not.toBeNull();

    // Opening again for a user message reuses the same singleton host and hides Include questions
    await act(async () => {
      await openShareMessage(chat, userPick);
    });
    await flushExport();

    expect(document.querySelectorAll("[data-share-image-host]")).toHaveLength(1);
    expect(document.querySelector('button[role="switch"][aria-label="Include questions"]')).toBeNull();

    // Direct openShareImage works with the same singleton host
    await act(async () => {
      await openShareImage(defaultSource);
    });
    await flushExport();
    expect(document.querySelectorAll("[data-share-image-host]")).toHaveLength(1);
    expect(document.querySelector('button[role="switch"][aria-label="Include questions"]')).not.toBeNull();
  });

  it("supports kind: 'selection' with Complete edge paragraphs, Include questions, user bubbles, and privacy guardrails", async () => {
    const selectionSource: ShareImageSelectionSource = {
      kind: "selection",
      chat,
      role: "assistant",
      speaker: "Persona",
      ts: Date.parse("2026-12-08T09:01:00Z"),
      question: userPick,
      snapshot: {
        html: '<ol start="3"><li><span class="share-ellipsis" aria-hidden="true">…</span>use exponential backoff</li><li>cap max delay<span class="share-ellipsis" aria-hidden="true">…</span></li></ol>',
        expandedHtml: '<ol start="3"><li>Always use exponential backoff</li><li>Always cap max delay cleanly</li></ol>',
        hasPartialEdges: true,
        plainText: "use exponential backoff\ncap max delay",
      },
    };

    act(() => root.render(<ExportImage source={selectionSource} onClose={() => {}} />));
    await flushExport();

    const pageNode = () => document.querySelector<HTMLElement>("[data-export-page-node='1']");
    expect(pageNode()?.querySelector("[data-export-selection='assistant']")).not.toBeNull();
    expect(pageNode()?.querySelector("ol")?.getAttribute("start")).toBe("3");
    expect(pageNode()?.querySelectorAll(".share-ellipsis")).toHaveLength(2);
    // Selection defaults to excerpt-only; question is hidden until Include questions is toggled on.
    expect(pageNode()?.textContent).not.toContain("How do I configure retries?");
    // Privacy guardrails remain enforced on selection exports.
    expect(pageNode()?.textContent).not.toContain("Secret-MacBook-Pro");
    expect(pageNode()?.textContent).not.toContain("secret-project");
    expect(pageNode()?.textContent).not.toContain("SecretSpace");

    // Toggle "Complete edge paragraphs" -> switches to expandedHtml without ellipses while preserving <ol start="3">
    const expandSwitch = document.querySelector<HTMLButtonElement>('button[role="switch"][aria-label="Complete edge paragraphs"]')!;
    expect(expandSwitch).not.toBeNull();
    act(() => expandSwitch.click());
    await flushExport(() => Boolean(pageNode()) && pageNode()!.querySelectorAll(".share-ellipsis").length === 0 && Boolean(document.querySelector("[data-export-page='1']")));
    expect(pageNode()?.querySelector("ol")?.getAttribute("start")).toBe("3");
    expect(pageNode()?.textContent).toContain("Always use exponential backoff");
    expect(pageNode()?.textContent).toContain("Always cap max delay cleanly");

    // Toggle "Include questions" -> prepends the user question bubble above the selection
    const includeSwitch = document.querySelector<HTMLButtonElement>('button[role="switch"][aria-label="Include questions"]')!;
    expect(includeSwitch).not.toBeNull();
    act(() => includeSwitch.click());
    await flushExport(() => pageNode()?.textContent?.includes("How do I configure retries?") === true && Boolean(document.querySelector("[data-export-page='1']")));
    expect(pageNode()?.textContent).toContain("How do I configure retries?");

    // User-role selection without partial edges hides both Complete edge paragraphs and Include questions
    act(() => root.render(null));
    await act(async () => {
      await openShareSelection(chat, {
        role: "user",
        itemId: "u#1",
        snapshot: {
          html: "<p>configure retries</p>",
          hasPartialEdges: false,
          plainText: "configure retries",
        },
      });
    });
    await flushExport(() => Boolean(document.querySelector("[data-export-selection='user']")) && Boolean(document.querySelector("[data-export-page='1']")));
    expect(document.querySelector("[data-export-selection='user']")?.textContent).toContain("configure retries");
    expect(document.querySelector('button[role="switch"][aria-label="Complete edge paragraphs"]')).toBeNull();
    expect(document.querySelector('button[role="switch"][aria-label="Include questions"]')).toBeNull();
  });
});
