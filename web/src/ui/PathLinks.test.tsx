import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const api = vi.fn();
vi.mock("../lib/api", () => ({
  api: (...a: unknown[]) => api(...a),
  enc: encodeURIComponent, onCredentialChange: () => () => {}, credentialOwner: () => "test-owner",
  getToken: () => "tok", isTemporaryViewSession: () => false,
  fileDownloadURL: (mid: string, path: string) => `/dl/${mid}?path=${encodeURIComponent(path)}`,
  ApiError: class extends Error {},
}));

import { askPaths, pathStat, resetPathPresence } from "../lib/path-presence";
import { Markdown } from "./Markdown";
import { getPanel, closePanel } from "../lib/panel";
import { openPathRef, PathText, textPaths, writtenText } from "./PathLinks";

// lib/path-presence.ts batches what is shown together for WAIT (60 ms) before it asks; the fake timers run that out at
// once, then the faked api's answer only needs the microtasks after it.
const PRESENCE_WAIT_MS = 60;
const settle = async () => {
  await vi.advanceTimersByTimeAsync(PRESENCE_WAIT_MS);
  for (let i = 0; i < 4; i++) await Promise.resolve();
};

// The machine has these (relative paths in /repo).
const there: Record<string, string> = {
  "/tmp/persona-tasks/1664-lark-test.md": "file",
  "src/a.ts": "file",
  "~/notes/": "dir",
  "/home/me/report/": "dir",
  "/home/me/report/报表_2026H2.xlsx": "file",
  "~/ドキュメント/メモ.txt": "file",
  "/tmp/report": "file",
  "/tmp/report.": "file",
  "~/notes/result..": "file",
  "/tmp/missing": "file",
  "/checkout/a/src/index.ts": "file",
  "/checkout/b/src/index.ts": "file",
  "~/项目/项目笔记.md": "file",
  "/tmp/other/项目笔记.md": "file",
  "/tmp/My Notes/meeting notes.md": "file",
  "/tmp/secret/a.ts": "denied",
  "/tmp/other/a.ts": "file",
  "/tmp/output/result.log": "file",
  [String.raw`C:\Work Tree\source\index.ts`]: "file",
};

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  resetPathPresence();
  api.mockReset();
  api.mockImplementation(async (url: string) => {
    const q = new URL(url, "http://x").searchParams;
    return { stats: q.get("paths")!.split("\n").map((p) => ({ path: p, kind: there[p] ?? "missing", size: 10 })) };
  });
});
afterEach(() => {
  resetPathPresence();
  vi.useRealTimers();
});

describe("path presence", () => {
  it("asks once per machine and directory for the paths shown together, and remembers", async () => {
    askPaths("mac", "/repo", ["src/a.ts", "/nope/x.md"]);
    askPaths("mac", "/repo", ["src/a.ts", "~/notes/"]);
    await settle();
    expect(api).toHaveBeenCalledTimes(1);
    expect(api.mock.calls[0][0]).toBe(`/machines/mac/stat?paths=${encodeURIComponent("src/a.ts\n/nope/x.md\n~/notes/")}&cwd=%2Frepo`);
    expect(pathStat("mac", "/repo", "src/a.ts")?.kind).toBe("file");
    expect(pathStat("mac", "/repo", "/nope/x.md")?.kind).toBe("missing");
    askPaths("mac", "/repo", ["src/a.ts"]);
    await settle();
    expect(api).toHaveBeenCalledTimes(1);
  });

  it("knows nothing when the machine does not answer (plain text, asked again later)", async () => {
    api.mockRejectedValue(new Error("offline"));
    askPaths("mac", "", ["/tmp/a/b.md"]);
    await settle();
    expect(pathStat("mac", "", "/tmp/a/b.md")).toBeUndefined();
  });
});

describe("links in messages", () => {
  it("shortens only verified files, using the minimum parents within this message", async () => {
    const text = "See /checkout/a/src/index.ts:98-105, /checkout/b/src/index.ts#L40, /checkout/a/src/index.ts:7, src/a.ts:12:3 and /tmp/secret/a.ts. Error: /missing/index.ts.";
    askPaths("mac", "/repo", textPaths(text));
    await settle();
    for (const html of [
      renderToStaticMarkup(<PathText text={text} mid="mac" cwd="/repo" />),
      renderToStaticMarkup(<Markdown text={text} mid="mac" cwd="/repo" />),
    ]) {
      expect(html).toContain('title="/checkout/a/src/index.ts:98-105"');
      expect(html).toContain('aria-label="/checkout/a/src/index.ts:98-105"');
      expect(html).toContain("href=\"/dl/mac?path=%2Fcheckout%2Fa%2Fsrc%2Findex.ts\"");
      expect(html).toContain(">a/src/index.ts:98-105</a>");
      expect(html).toContain(">b/src/index.ts#L40</a>");
      expect(html).toContain(">a/src/index.ts:7</a>");
      expect(html).toContain(">a.ts:12:3</a>");
      expect(html).toContain(">/tmp/secret/a.ts</a>");
      expect(html).toContain("Error: /missing/index.ts.");
    }
    expect(renderToStaticMarkup(<PathText text="See /checkout/a/src/index.ts:7" mid="mac" cwd="/repo" />)).toContain(">index.ts:7</a>");
    const split = renderToStaticMarkup(<PathText mid="mac" cwd="/repo" text={[
      "/checkout/a/src/index.ts", <button key="attachment">Attachment</button>, "/checkout/b/src/index.ts",
    ]} />);
    expect(split).toContain(">a/src/index.ts</a><button>Attachment</button><a ");
    expect(split).toContain(">b/src/index.ts</a>");
  });

  it("disambiguates actual Markdown links across prose and table cells, not hidden code or explicit links", async () => {
    const text = "See `~/项目/项目笔记.md` and /checkout/b/src/index.ts.\n\n" +
      "| File | Notes |\n| --- | --- |\n| `/tmp/other/项目笔记.md#L17` | `/tmp/My Notes/meeting notes.md:22` |\n\n" +
      "[Unchanged /checkout/a/src/index.ts](https://example.com/docs)\n\n`cat /checkout/a/src/index.ts`\n\n```\n/checkout/a/src/index.ts\n```";
    askPaths("mac", "/repo", [...textPaths(text), "/checkout/a/src/index.ts"]);
    await settle();
    const html = renderToStaticMarkup(<Markdown text={text} mid="mac" cwd="/repo" />);
    expect(html).toContain("<table>");
    expect(html).toMatch(/<code[^>]*>项目\/项目笔记\.md<\/code><\/a>/);
    expect(html).toMatch(/<code[^>]*>other\/项目笔记\.md#L17<\/code><\/a>/);
    expect(html).toMatch(/<code[^>]*>meeting notes\.md:22<\/code><\/a>/);
    expect(html).toContain('aria-label="/tmp/My Notes/meeting notes.md:22"');
    expect(html).toContain(">index.ts</a>");
    expect(html).toContain(">Unchanged /checkout/a/src/index.ts</a>");
    expect(html).toContain(">cat /checkout/a/src/index.ts</code>");
    expect(html).toContain("<pre><code>/checkout/a/src/index.ts\n</code></pre>");
  });

  it("keeps verified command-option values intact and out of the filename comparison", async () => {
    const text = "See src/a.ts. Options: --file=/tmp/other/a.ts --output /tmp/output/result.log";
    askPaths("mac", "/repo", textPaths(text));
    await settle();
    for (const html of [
      renderToStaticMarkup(<PathText text={text} mid="mac" cwd="/repo" />),
      renderToStaticMarkup(<Markdown text={text} mid="mac" cwd="/repo" />),
    ]) {
      expect(html).toContain(">a.ts</a>");
      expect(html).toContain("--file=<a ");
      expect(html).toContain(">/tmp/other/a.ts</a> --output <a ");
      expect(html).toContain(">/tmp/output/result.log</a>");
    }
  });

  it("preserves the original Windows path and line on a verified code-span link", async () => {
    const path = String.raw`C:\Work Tree\source\index.ts`;
    const text = "Open `" + path + "#L12-L20`";
    askPaths("win", "", textPaths(text));
    await settle();
    for (const html of [renderToStaticMarkup(<PathText text={text} mid="win" />), renderToStaticMarkup(<Markdown text={text} mid="win" />)]) {
      expect(html).toContain(`title="${path}#L12-L20"`);
      expect(html).toContain(`aria-label="${path}#L12-L20"`);
      expect(html).toMatch(/>index\.ts#L12-L20(?:<\/code>)?<\/a>/);
    }
  });
  it("links exact code filenames with final dots in Markdown and plain message text", async () => {
    const text = "See `/tmp/report.:12` and `~/notes/result..`";
    askPaths("mac", "/repo", textPaths(text));
    await settle();
    expect(textPaths(text)).toEqual(["/tmp/report.", "~/notes/result.."]);
    const html = renderToStaticMarkup(<Markdown text={text} mid="mac" cwd="/repo" />);
    expect(html).toContain('href="/dl/mac?path=%2Ftmp%2Freport."');
    expect(html).toContain("<code>report.:12</code></a>");
    expect(html).toContain("<code>result..</code></a>");
    const plain = renderToStaticMarkup(<PathText text={text} mid="mac" cwd="/repo" />);
    expect(plain).toContain(">report.:12</a>");
    expect(plain).toContain(">result..</a>");
  });

  it("does not link a shortened filename when the exact code path is missing", async () => {
    const text = "See `/tmp/missing.`";
    askPaths("mac", "/repo", textPaths(text));
    await settle();
    expect(textPaths(text)).toEqual(["/tmp/missing."]);
    expect(renderToStaticMarkup(<PathText text={text} mid="mac" cwd="/repo" />)).not.toContain("<a ");
    expect(renderToStaticMarkup(<Markdown text={text} mid="mac" cwd="/repo" />)).not.toContain("<a ");
  });

  it("keeps genuine inner-path fallbacks in a multi-path code span", async () => {
    const text = "`src/a.ts 和 ~/notes/`";
    askPaths("mac", "/repo", textPaths(text));
    await settle();
    const html = renderToStaticMarkup(<PathText text={text} mid="mac" cwd="/repo" />);
    expect(html).toContain(">a.ts</a>");
    expect(html).toContain(">~/notes/</a>");
    expect(html.match(/<a /g)).toHaveLength(2);
  });

  it("links in a user's message only the paths that are there", async () => {
    const text = "读 /tmp/persona-tasks/1664-lark-test.md 并完整执行这个任务，别动 /tmp/other/x.md";
    askPaths("mac", "/repo", ["/tmp/persona-tasks/1664-lark-test.md", "/tmp/other/x.md"]);
    await settle();
    const html = renderToStaticMarkup(<PathText text={text} mid="mac" cwd="/repo" />);
    expect(html).toContain('class="path-link"');
    expect(html).toContain(">1664-lark-test.md</a>");
    expect(html).toContain("别动 /tmp/other/x.md");
    expect(html.match(/<a /g)).toHaveLength(1);
  });

  it("is plain text until the machine answers, and without a machine", () => {
    expect(renderToStaticMarkup(<PathText text="读 /tmp/a/b.md" mid="mac" />)).toBe("读 /tmp/a/b.md");
    expect(renderToStaticMarkup(<PathText text="读 /tmp/a/b.md" />)).toBe("读 /tmp/a/b.md");
  });

  it("links an answer's paths in text and code spans, with the line, and leaves code blocks alone", async () => {
    const md = "改了 `src/a.ts:12`，见 src/a.ts:40 和 ~/notes/。\n\n```\ncat src/a.ts\n```\n\n[链接](https://example.com/src/a.ts)";
    askPaths("mac", "/repo", ["src/a.ts", "~/notes/"]);
    await settle();
    const html = renderToStaticMarkup(<Markdown text={md} mid="mac" cwd="/repo" />);
    expect(html).toMatch(/<a href="\/dl\/mac\?path=%2Frepo%2Fsrc%2Fa.ts" title="src\/a.ts:12"[^>]*><code>a.ts:12<\/code><\/a>/);
    expect(html).toMatch(/<a [^>]*title="src\/a.ts:40"[^>]*>a.ts:40<\/a>/);
    expect(html).toMatch(/<a [^>]*>~\/notes\/<\/a>/);
    expect(html).toContain("<pre><code>cat src/a.ts\n</code></pre>");
    expect(html.match(/<a /g)).toHaveLength(4); // the three paths and the link
    // without a machine (a file's own Markdown), nothing is asked or linked
    expect(renderToStaticMarkup(<Markdown text="见 src/a.ts:40" />)).not.toContain("<a ");
  });

  it("links a path whose names are not ASCII whole, and leaves the words glued to it out", async () => {
    const md = "已保存到 /home/me/report/报表_2026H2.xlsx，摘要在 ~/ドキュメント/メモ.txtにあります。";
    askPaths("mac", "/repo", textPaths(md));
    await settle();
    const html = renderToStaticMarkup(<Markdown text={md} mid="mac" cwd="/repo" />);
    expect(html).toMatch(/<a [^>]*>报表_2026H2.xlsx<\/a>，/);
    expect(html).toMatch(/<a [^>]*>メモ.txt<\/a>にあります。/);
    expect(html.match(/<a /g)).toHaveLength(2);
    const bubble = renderToStaticMarkup(<PathText text={md} mid="mac" cwd="/repo" />);
    expect(bubble).toContain(">报表_2026H2.xlsx</a>，");
    expect(bubble.match(/<a /g)).toHaveLength(2);
  });

  it("while streaming, leaves out the word still being written", () => {
    expect(textPaths(writtenText("写到 /tmp/persona-tasks/1664-lark-test.md 了，再看 /tmp/jar"))).toEqual(["/tmp/persona-tasks/1664-lark-test.md"]);
    expect(writtenText("/tmp/jar")).toBe("");
    expect(writtenText("a /tmp/x/y.md\n")).toBe("a /tmp/x/y.md");
  });

  it("opens a path in the file panel at its line; a modified click is the browser's", () => {
    const click = (over: Partial<React.MouseEvent> = {}) => ({ button: 0, defaultPrevented: false, preventDefault: vi.fn(), ...over }) as unknown as React.MouseEvent;
    closePanel();
    openPathRef(click({ metaKey: true }), "mac", "/repo", "src/a.ts", 12);
    expect(getPanel()).toBeNull();
    const e = click();
    openPathRef(e, "mac", "/repo", "src/a.ts", 12);
    expect(e.preventDefault).toHaveBeenCalled();
    expect(getPanel()).toEqual({ kind: "file", mid: "mac", path: "/repo/src/a.ts", cwd: "/repo", line: 12 });
    openPathRef(click(), "mac", "/repo", "~/notes/");
    expect(getPanel()).toMatchObject({ path: "~/notes", line: undefined });
    closePanel();
  });
});
