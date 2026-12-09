// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setLinkPrefetcher } from "../lib/links";
import { LinkManager } from "../lib/manager-choice";
import { closePanel, getPanel } from "../lib/panel";
import { updateTodoCache } from "../lib/store";
import type { Todo } from "../lib/todos";
import { Markdown } from "./Markdown";

const api = vi.hoisted(() => vi.fn());
vi.mock("../lib/api", async (original) => ({
  ...(await original<typeof import("../lib/api")>()),
  api: (...args: unknown[]) => api(...args),
}));

const id = "todo_release";
const taskPath = `/todos/${id}`;
const taskURL = location.origin + taskPath;
const docURL = "https://example.feishu.cn/docx/Example";

function todo(title: string, manager?: string): Todo {
  return { id, title, manager, created_at: "", updated_at: "" };
}

describe("inline Markdown links", () => {
  let root: Root;
  let host: HTMLDivElement;

  beforeEach(() => {
    vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
    api.mockClear();
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    closePanel();
    setLinkPrefetcher(() => {});
    updateTodoCache(() => ({ todos: [] }));
    vi.unstubAllGlobals();
  });

  async function draw(text: string, opts: { manager?: string; outward?: boolean; sharePreview?: boolean } = {}) {
    await act(async () => root.render(
      <LinkManager.Provider value={opts.manager}>
        <Markdown text={text} outward={opts.outward} sharePreview={opts.sharePreview} />
      </LinkManager.Provider>,
    ));
    return [...host.querySelectorAll<HTMLAnchorElement>("a")];
  }

  it("keeps each object glyph with the first grapheme, including a formatted label", async () => {
    const links = await draw([
      `[Review the release](${taskURL})`,
      `[**👩🏽‍💻 Agent chat**](${location.origin}/s/computer/session)`,
      `[Planning chat](${location.origin}/persona/planning)`,
      `[Release notes](${docURL})`,
      "[Web page](https://example.com/todos/todo_release)",
    ].join(" "));
    expect(links.map((link) => link.textContent))
      .toEqual(["Review the release", "👩🏽‍💻 Agent chat", "Planning chat", "Release notes", "Web page"]);
    for (const link of links.slice(0, 4)) {
      expect(link.querySelector(".path-link-start > svg[aria-hidden='true']")).not.toBeNull();
    }
    expect(links[1].querySelector("strong > .path-link-start")?.textContent).toBe("👩🏽‍💻");
    expect(links[4].querySelector("svg")).toBeNull();
  });

  it("scopes the hover and focus fills to direct and word-flow link code", async () => {
    const links = await draw("[`file.go:123`](./file.go#L123) [`other.go:8`](./other.go#L8)");
    const codes = links.map((link) => link.querySelector("code")!);
    const wrapper = document.createElement("span");
    wrapper.setAttribute("data-wf-key", "example");
    codes[1].replaceWith(wrapper);
    wrapper.append(codes[1]);

    const stylesheet = document.createElement("style");
    stylesheet.textContent = readFileSync(resolve(import.meta.dirname, "markdown-links.css"), "utf8");
    document.head.append(stylesheet);
    try {
      const rules = [...stylesheet.sheet!.cssRules].filter((rule): rule is CSSStyleRule => rule instanceof CSSStyleRule);
      const rest = rules.find((rule) => rule.style.getPropertyValue("background-color") === "var(--hover)")!;
      const active = rules.find((rule) => rule.style.getPropertyValue("background-color") === "var(--hover-2)")!;
      const activeSelector = active.selectorText;
      expect(activeSelector).toContain(":hover");
      expect(activeSelector).toContain(":focus-visible");
      // Use attributes for interaction states that jsdom does not simulate.
      const selector = activeSelector.replaceAll(":hover", "[data-hover]").replaceAll(":focus-visible", "[data-focus]");
      for (const [i, link] of links.entries()) {
        expect(codes[i].matches(rest.selectorText)).toBe(true);
        expect(codes[i].matches(selector)).toBe(false);
        for (const state of ["data-hover", "data-focus"]) {
          link.setAttribute(state, "");
          expect(codes[i].matches(selector)).toBe(true);
          expect(codes[1 - i].matches(selector)).toBe(false);
          link.removeAttribute(state);
        }
      }
    } finally {
      stylesheet.remove();
    }
  });

  it("uses the cached title for bare IDs and URLs and follows cache changes without a read", async () => {
    const links = await draw(`[${id}](${taskURL}) [${taskPath}](${taskURL}) ${taskURL}`);
    expect(links.map((link) => link.textContent)).toEqual([id, taskPath, taskURL]);
    act(() => updateTodoCache(() => ({ todos: [todo("Review the release")] })));
    for (const link of links) {
      expect(link.textContent).toBe("Review the release");
      expect(link.title).toBe(id);
      expect(link.href).toBe(taskURL);
    }
    act(() => updateTodoCache(() => ({ todos: [todo(" ")] })));
    expect(links.map((link) => link.textContent)).toEqual([id, taskPath, taskURL]);
    expect(api).not.toHaveBeenCalled();
  });

  it("uses the link's manager before the chat's and preserves written and code labels", async () => {
    updateTodoCache(() => ({ todos: [todo("Other title", "other"), todo("Chat title", "chat")] }));
    const links = await draw([
      `[${id}](${taskURL})`,
      `[${id}](${taskURL}?manager=other)`,
      `[${id}](${taskURL}?manager=missing)`,
      `[Written label](${taskURL})`,
      `[\`${id}\`](${taskURL})`,
    ].join(" "), { manager: "chat" });
    expect(links.map((link) => link.textContent)).toEqual(["Chat title", "Other title", id, "Written label", id]);
    const code = links[4].querySelector(":scope > code");
    expect(code?.textContent).toBe(id);
    expect(code?.hasAttribute("data-copy-code")).toBe(false);
    const [unscoped] = await draw(`[${id}](${taskURL})`);
    expect(unscoped.textContent).toBe("Other title");
    expect(api).not.toHaveBeenCalled();
  });

  it("keeps document prefetch, modified clicks, and the reader's title and manager", async () => {
    const prefetch = vi.fn();
    setLinkPrefetcher(prefetch);
    const [link] = await draw(`[Release notes](${docURL})`, { manager: "editor" });
    act(() => link.dispatchEvent(new MouseEvent("pointerover", { bubbles: true })));
    expect(prefetch).toHaveBeenCalledExactlyOnceWith(docURL, "editor");
    act(() => expect(link.dispatchEvent(new MouseEvent("click", { ctrlKey: true, bubbles: true, cancelable: true }))).toBe(true));
    expect(getPanel()).toBeNull();
    act(() => link.click());
    expect(getPanel()).toMatchObject({ kind: "link", url: docURL, title: "Release notes", manager: "editor" });
  });

  it("keeps the written destination in outward and share preview Markdown", async () => {
    updateTodoCache(() => ({ todos: [todo("Private title")] }));
    const text = `[${id}](${taskURL}) [App](persona://task/${id})`;
    const [outward] = await draw(text, { outward: true });
    expect(outward.textContent).toBe(id);
    expect(outward.title).toBe(taskURL);
    expect(host.querySelector("[data-outward-host]")).not.toBeNull();
    const links = await draw(text, { sharePreview: true });
    expect(links).toHaveLength(1);
    expect(links[0].textContent).toBe(id);
    expect(links[0].href).toBe(taskURL);
    expect(links[0].querySelector("svg")).toBeNull();
    expect(renderToStaticMarkup(<Markdown text={text} sharePreview />)).not.toContain("Private title");
    expect(api).not.toHaveBeenCalled();
  });
});
