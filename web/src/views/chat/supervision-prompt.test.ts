// @vitest-environment node
import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { parseSupervisionPrompt } from "./supervision-prompt";

function golden(name: string) {
  return readFileSync(new URL(`../../../../server/internal/assistant/testdata/prompts/${name}.golden`, import.meta.url), "utf8");
}

describe("supervision prompt", () => {
  it.each(["en", "zh-Hans", "ja"])("reads the real %s estimate with a language-neutral task frame", (lang) => {
    expect(parseSupervisionPrompt(golden("estimate_due." + lang))).toEqual([expect.objectContaining({
      id: "todo_example", title: "Example task", signal: "estimate_due", estimatedMinutes: 30,
      sections: [],
    })]);
  });

  it("reads every task in a mixed digest and keeps each report, question and piece of evidence with its task", () => {
    const rows = parseSupervisionPrompt(golden("supervise.digest"))!;
    expect(rows).toHaveLength(12);
    expect(rows[0]).toMatchObject({ signal: "needs_you", sections: [{ kind: "question", text: "- 用哪个分支？（选项：main / dev）" }] });
    expect(rows[1]).toMatchObject({ signal: "report", machine: "box", session: "e5f6a7b8", sections: [
      { kind: "report", text: "要不要先停写？\n停写约 2 分钟" },
      { kind: "evidence", text: "- https://github.com/o/r/pull/902" },
    ] });
    expect(rows[2].sections.at(-1)).toEqual({ kind: "latest", text: "A 先灰度，B 直接全量。选哪个？" });
  });

  it("keeps the contents of multiple held cards and omits their model-facing routing metadata", () => {
    const rows = parseSupervisionPrompt(golden("supervise.ask"))!;
    expect(rows[0].sections).toEqual([
      { kind: "question", text: "- 用哪个分支？（选项：main / feat/x）" },
      { kind: "question", text: "允许运行 Bash：git push" },
      { kind: "latest", text: "改好了，要推到远端" },
    ]);
  });

  it("skips quoted requests and returned files while preserving report line breaks and evidence", () => {
    const base = golden("estimate_due.en").split("   最初的要求")[0];
    const raw = [
      '<persona-context kind="message-source" title="">',
      '{"kind":"supervision","relay_id":"relay-example"}',
      "</persona-context>",
      base.trimEnd(),
      "   最初的要求（2026-12-01 用户原话）：> Comment 1 > Selected text: > > First line > > Second line（只引了开头，全文见 todo_get）",
      "   它说：",
      "   > Before",
      "   > After",
      "",
      "   **Checked**",
      "   它给的证据：",
      "   - https://example.com/checks",
      "   它交回的文件（已经放到你这台电脑上，直接读；不要让它贴内容）：",
      "   - preview.png：/tmp/fictional-preview.png",
      "   Agent 最后说的：",
      "   Ready to review",
    ].join("\r\n");
    const multiline = raw.replace("> Comment 1 > Selected text: > > First line > > Second line", "> Comment 1\r\n   > Selected text:\r\n   > > First line\r\n   > > Second line");
    for (const prompt of [raw, multiline]) {
      expect(parseSupervisionPrompt(prompt)?.[0].sections).toEqual([
        { kind: "report", text: "> Before\n> After\n\n**Checked**" },
        { kind: "evidence", text: "- https://example.com/checks" },
        { kind: "latest", text: "Ready to review" },
      ]);
    }
  });

  it("uses safe web links and preserves the usable metadata when a link is unsafe", () => {
    const base = golden("estimate_due.zh-Hans").split("1. 任务")[0];
    const raw = base + "1. 任务「Example」（todo_demo，signal=idle+report，链接 https://example.com/todos/todo_demo，来源对话：「Release planning」（dir-42），链接 https://me:secret@example.com/persona/dir-42）：；在 Demo box session_id=beefbeef";
    const parse = (s: string) => parseSupervisionPrompt(s)?.[0];
    expect(parse(raw)).toMatchObject({
      id: "todo_demo", url: "https://example.com/todos/todo_demo", signal: "idle", session: "beefbeef", machine: "Demo box",
      origin: { id: "dir-42", title: "Release planning", url: undefined },
    });
    expect(parse(raw.replace("https://example.com/todos/todo_demo", "javascript:alert(1)"))?.url).toBeUndefined();
    expect(parse(raw.replace("https://example.com/todos/todo_demo", "//example.com/todos/todo_demo"))?.url).toBeUndefined();
  });

  it("returns the PR evidence for a merge without the acceptance instructions", () => {
    const base = golden("estimate_due.en").split("1. 任务")[0];
    const raw = base + "1. 任务「Example」（todo_demo，signal=pr_merged）：（Delivery PR https://github.com/example/repo/pull/42 has merged. Verify done_when independently: call task_review(accepted)）";
    expect(parseSupervisionPrompt(raw)?.[0].sections).toEqual([
      { kind: "evidence", text: "- https://github.com/example/repo/pull/42" },
    ]);
  });

  it("falls back for ordinary injected messages, user lookalikes and incomplete task batches", () => {
    const prompt = golden("estimate_due.en");
    const unrelated = '<persona-context kind="message-source" title="">\n{"kind":"conversation"}\n</persona-context>\n';
    const user = unrelated.replace('"kind":"conversation"', '"author":"user"');
    expect(parseSupervisionPrompt(unrelated + prompt)).toBeUndefined();
    expect(parseSupervisionPrompt(user + prompt)).toBeUndefined();
    expect(parseSupervisionPrompt("An ordinary task message\n<persona-supervision level=\"triage\" />")).toBeUndefined();
    expect(parseSupervisionPrompt(prompt.replace("有 1 个", "有 2 个"))).toBeUndefined();
    expect(parseSupervisionPrompt(prompt.replace("1. 任务", "2. 任务"))).toBeUndefined();
  });
});
