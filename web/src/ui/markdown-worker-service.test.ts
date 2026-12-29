// The Markdown worker's protocol handler without a Worker: compiles finished blocks (GFM, CJK emphasis, KaTeX, path
// links), runs the priority/budgeted highlight queue, delivers large results in chunks, and honors cancellation.
import { describe, expect, it, vi } from "vitest";
import hljs from "highlight.js/lib/core";
import { common, createLowlight } from "lowlight";
import { highlightText, highlightTree, type HighlightToken, type Lowlight } from "../lib/markdown-highlight";
import { coreGrammars, createCoreLowlight } from "../lib/markdown-lowlight-core";
import { extraGrammars } from "../lib/markdown-lowlight-extra";
import type { MarkdownCompileRequest } from "./markdown-compile";
import type { MarkdownWorkerReply, MarkdownWorkerRequest } from "./markdown-worker-protocol";
import { createMarkdownWorkerService, EXTENDED_HIGHLIGHT_LANGUAGES } from "./markdown-worker-service";
import type { RenderNode, RenderRoot } from "./markdown-ir";

const request = (source: string, extra: Partial<MarkdownCompileRequest> = {}): MarkdownCompileRequest => ({
  source,
  lineBreaks: false,
  sharePreview: false,
  katex: true,
  highlight: false,
  images: "",
  agentEmbeds: false,
  linkable: [],
  shorten: [],
  ...extra,
});

function textOf(node: RenderNode | RenderRoot | RenderNode[]): string {
  if (Array.isArray(node)) return node.map(textOf).join("");
  if (node.type === "text" || node.type === "raw") return node.value;
  if (node.type === "element" || node.type === "root") return textOf(node.children);
  return "";
}

function nodes(root: RenderRoot): RenderNode[] {
  const out: RenderNode[] = [];
  const walk = (node: RenderNode) => {
    out.push(node);
    if (node.type === "element" || node.type === "root") node.children.forEach(walk);
  };
  root.children.forEach(walk);
  return out;
}

function fakeLowlight(children: (text: string) => unknown[]): Lowlight {
  return { highlight: (_lang: string, text: string) => ({ type: "root", children: children(text) }) } as unknown as Lowlight;
}

describe("the Markdown worker service", () => {
  it("compiles GFM, CJK emphasis, KaTeX and path links off the main thread", async () => {
    const replies: MarkdownWorkerReply[] = [];
    const service = createMarkdownWorkerService((reply) => replies.push(reply));
    service.handle({
      kind: "compile",
      id: 1,
      request: request("## 标题\n\n| 名称 | 值 |\n| --- | --- |\n| a | **1** |\n\n这是**「重要」**的事。\n\n路径 src/a.ts:12 与 `src/a.ts`。\n\n$$\n\\ce{H2O}\n$$", {
        linkable: ["src/a.ts"],
        shorten: ["src/a.ts"],
      }),
    });
    await service.whenIdle();
    const reply = replies[0];
    expect(reply.kind).toBe("compile-result");
    if (reply.kind !== "compile-result") return;
    expect(reply.result.paths).toContain("src/a.ts");
    expect(reply.result.hasMath).toBe(true);
    const all = nodes(reply.result.tree);
    expect(all.some((n) => n.type === "element" && n.tagName === "h2" && textOf(n) === "标题")).toBe(true);
    expect(all.some((n) => n.type === "element" && n.tagName === "table")).toBe(true);
    const strongs = all.filter((n): n is Extract<RenderNode, { type: "element" }> => n.type === "element" && n.tagName === "strong");
    expect(strongs.map(textOf)).toContain("「重要」");
    expect(all.some((n) => {
      if (n.type !== "element" || n.tagName !== "span") return false;
      const cls = n.properties.className;
      return (Array.isArray(cls) ? cls : [cls]).some((name) => String(name ?? "").split(" ").includes("katex"));
    })).toBe(true);
    expect(textOf(reply.result.tree)).toContain("H");
    const links = all.filter((n): n is Extract<RenderNode, { type: "element" }> => n.type === "element" && n.tagName === "a");
    expect(links.some((link) => link.properties.href === "src/a.ts" && link.properties.dataLine === 12)).toBe(true);
    expect(links.some((link) => String(link.properties.dataLine ?? "") === "12" && textOf(link) !== "")).toBe(true);
  });

  it("runs the reply-images rehype plugin from the worker request", async () => {
    const replies: MarkdownWorkerReply[] = [];
    const service = createMarkdownWorkerService((reply) => replies.push(reply));
    service.handle({
      kind: "compile",
      id: 1,
      request: request("![one](https://example.com/one.png)\n\n![two](https://example.com/two.png)", { images: "web" }),
    });
    await service.whenIdle();
    const reply = replies[0];
    expect(reply.kind).toBe("compile-result");
    if (reply.kind !== "compile-result") return;
    expect(nodes(reply.result.tree).some((n) => n.type === "element" && n.tagName === "reply-images")).toBe(true);
  });

  it("drops a queued compile that was cancelled and reports only the live one", async () => {
    const replies: MarkdownWorkerReply[] = [];
    const service = createMarkdownWorkerService((reply) => replies.push(reply));
    service.handle({ kind: "compile", id: 1, request: request("**first**") });
    service.handle({ kind: "compile", id: 2, request: request("**second**") });
    service.handle({ kind: "cancel", id: 2 });
    await service.whenIdle();
    expect(replies.map((reply) => reply.id)).toEqual([1]);
    expect(replies[0].kind).toBe("compile-result");
  });

  it("reports warmup completion", async () => {
    const replies: MarkdownWorkerReply[] = [];
    const service = createMarkdownWorkerService((reply) => replies.push(reply), {
      loadLowlight: async () => fakeLowlight((text) => [{ type: "text", value: text }]),
    });
    service.handle({ kind: "warmup", id: 7 });
    await service.whenIdle();
    expect(replies).toEqual([{ kind: "warmup-done", id: 7 }]);
  });

  it("highlights visible work before near work and offscreen work, and updates priority", async () => {
    const replies: MarkdownWorkerReply[] = [];
    const scheduled: (() => void)[] = [];
    const service = createMarkdownWorkerService((reply) => replies.push(reply), {
      loadLowlight: async () => fakeLowlight((text) => [{ type: "text", value: text }]),
      scheduleTask: (run) => scheduled.push(run),
    });
    const highlight = (id: number, priority: "visible" | "near" | "offscreen") =>
      service.handle({ kind: "highlight", id, className: "language-js", text: `const v${id} = 1`, priority } satisfies MarkdownWorkerRequest);
    highlight(1, "offscreen");
    highlight(2, "near");
    highlight(3, "near");
    service.handle({ kind: "priority", id: 3, priority: "visible" });
    expect(scheduled).toHaveLength(1);
    scheduled[0]();
    await service.whenIdle();
    const order = replies.flatMap((reply) => (reply.kind === "highlight-result" ? [reply.id] : []));
    expect(order).toEqual([3, 2, 1]);
  });

  it("cancels queued work and stops delivering chunks after a cancel", async () => {
    const replies: MarkdownWorkerReply[] = [];
    const service = createMarkdownWorkerService((reply) => replies.push(reply), {
      loadLowlight: async () => fakeLowlight((text) => [{ type: "element", tagName: "span", properties: { className: ["hljs-keyword"] }, children: [{ type: "text", value: text }] }]),
      chunkChars: 12,
    });
    const text = "const value = 1;\n".repeat(40);
    service.handle({ kind: "highlight", id: 1, className: "language-js", text, priority: "visible" });
    // let the first chunk go out, then scroll away
    await new Promise((resolve) => {
      const timer = setInterval(() => {
        if (replies.some((reply) => reply.kind === "highlight-chunk")) {
          clearInterval(timer);
          resolve(undefined);
        }
      }, 0);
    });
    service.handle({ kind: "cancel", id: 1 });
    await service.whenIdle();
    const chunks = replies.filter((reply) => reply.kind === "highlight-chunk");
    expect(chunks.length).toBeGreaterThan(0);
    expect(chunks.length).toBeLessThan(chunks[0].kind === "highlight-chunk" ? chunks[0].total : 0);
    expect(replies.some((reply) => reply.kind === "highlight-result")).toBe(false);
  });

  it("delivers a result larger than 60 KB in chunks without a size cliff", async () => {
    const replies: MarkdownWorkerReply[] = [];
    const service = createMarkdownWorkerService((reply) => replies.push(reply));
    const text = "const value = 1;\n".repeat(4000); // 76,000 characters, over the old 60,000-byte cliff
    service.handle({ kind: "highlight", id: 1, className: "language-js", text, priority: "visible" });
    await service.whenIdle();
    const chunks = replies.filter((reply): reply is Extract<MarkdownWorkerReply, { kind: "highlight-chunk" }> => reply.kind === "highlight-chunk");
    expect(chunks.length).toBeGreaterThan(1);
    expect(replies.some((reply) => reply.kind === "highlight-result")).toBe(false);
    const tokens = chunks.flatMap((chunk) => chunk.tokens);
    expect(highlightText(tokens)).toBe(text);
    const flat: HighlightToken[] = tokens;
    expect(JSON.stringify(flat)).toContain("hljs-keyword");
  }, 20_000);

  it("answers a highlight for a language it has no grammar for without tokens", async () => {
    const replies: MarkdownWorkerReply[] = [];
    const service = createMarkdownWorkerService((reply) => replies.push(reply));
    service.handle({ kind: "highlight", id: 1, className: "language-nosuchlang", text: "x", priority: "visible" });
    await service.whenIdle();
    expect(replies).toEqual([{ kind: "highlight-result", id: 1, result: { className: "hljs language-nosuchlang" } }]);
  }, 20_000);

  it("loads extended highlight grammars strictly on demand and retries after a transient failure", async () => {
    const replies: MarkdownWorkerReply[] = [];
    let failOnce = true;
    const loadCore = vi.fn(async () => createCoreLowlight());
    const loadExtra = vi.fn(async () => {
      if (failOnce) {
        failOnce = false;
        throw new Error("chunk fetch failed");
      }
      return extraGrammars;
    });
    const service = createMarkdownWorkerService((reply) => replies.push(reply), {
      loadLowlight: loadCore,
      loadExtraGrammars: loadExtra,
    });

    // Warmup, core language, and unknown language never fetch the extended grammars chunk.
    service.handle({ kind: "warmup", id: 1 });
    service.handle({ kind: "highlight", id: 2, className: "language-ts", text: "const x: number = 1;", priority: "visible" });
    service.handle({ kind: "highlight", id: 3, className: "language-nosuchlang", text: "plain", priority: "visible" });
    await service.whenIdle();
    expect(loadCore).toHaveBeenCalledTimes(1);
    expect(loadExtra).toHaveBeenCalledTimes(0);

    // First extended-language request triggers lazy load; transient error surfaces and does not poison retries.
    service.handle({ kind: "highlight", id: 4, className: "language-rs", text: "fn main() {}", priority: "visible" });
    await service.whenIdle();
    expect(loadExtra).toHaveBeenCalledTimes(1);
    expect(replies.find((r) => r.id === 4)?.kind).toBe("highlight-error");

    // Retry succeeds and registers extended grammars once for subsequent extended-language blocks.
    service.handle({ kind: "highlight", id: 5, className: "language-rs", text: "fn main() {}", priority: "visible" });
    service.handle({ kind: "highlight", id: 6, className: "language-cpp", text: "int main() { return 0; }", priority: "visible" });
    await service.whenIdle();
    expect(loadExtra).toHaveBeenCalledTimes(2);
    const rsReply = replies.find((r) => r.id === 5);
    const cppReply = replies.find((r) => r.id === 6);
    expect(rsReply?.kind).toBe("highlight-result");
    expect(cppReply?.kind).toBe("highlight-result");
    if (rsReply?.kind === "highlight-result" && cppReply?.kind === "highlight-result") {
      expect(JSON.stringify(rsReply.result)).toContain("hljs-keyword");
      expect(JSON.stringify(cppReply.result)).toContain("hljs-keyword");
    }
  });

  it("preserves exact grammar and output parity with lowlight's full common set", () => {
    const coreNames = Object.keys(coreGrammars);
    const extraNames = Object.keys(extraGrammars);
    // Core and extra sets are disjoint and partition lowlight's `common` set completely.
    expect(coreNames.filter((name) => name in extraGrammars)).toEqual([]);
    expect([...coreNames, ...extraNames].sort()).toEqual(Object.keys(common).sort());

    // Every extended canonical name and highlight.js alias is listed in EXTENDED_HIGHLIGHT_LANGUAGES.
    const extraOnly = createLowlight(extraGrammars);
    for (const [name, fn] of Object.entries(extraGrammars)) {
      expect(EXTENDED_HIGHLIGHT_LANGUAGES.has(name.toLowerCase()), `missing canonical ${name}`).toBe(true);
      hljs.registerLanguage(name, fn);
      const aliases = hljs.getLanguage(name)?.aliases ?? [];
      for (const alias of aliases) {
        expect(EXTENDED_HIGHLIGHT_LANGUAGES.has(alias.toLowerCase()), `missing alias ${alias} for ${name}`).toBe(true);
      }
      expect(extraOnly.registered(name)).toBe(true);
    }

    // Core + registered extra matches createLowlight(common) identically on core and extended code blocks.
    const fullCommon = createLowlight(common);
    const tiered = createCoreLowlight();
    tiered.register(extraGrammars);
    const samples: [string, string][] = [
      ["language-typescript", "export const sum = (a: number, b: number) => a + b;"],
      ["language-python", "def greet(name: str) -> str:\n    return f'hi {name}'"],
      ["language-rust", "pub fn fib(n: u32) -> u32 { if n < 2 { n } else { fib(n - 1) + fib(n - 2) } }"],
      ["language-swift", "struct User { let id: Int; func name() -> String { \"a\" } }"],
      ["language-cpp", "#include <vector>\nint main() { std::vector<int> v{1, 2}; return v.size(); }"],
    ];
    for (const [cls, code] of samples) {
      expect(highlightTree(tiered, cls, code)).toEqual(highlightTree(fullCommon, cls, code));
    }
  });
});
