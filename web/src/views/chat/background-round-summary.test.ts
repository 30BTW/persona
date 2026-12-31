import { describe, expect, it } from "vitest";
import type { ChatLine, Segment, Step } from "../../lib/turns";
import type { Item } from "../../lib/types";
import { isRoutineSupervisionRound, summarizeBackgroundRound, supervisionRoundTaskTitle } from "./background-round-summary";

const item = (kind: Item["kind"], extra: Partial<Item>): Item => ({ id: kind, seq: 1, kind, role: "assistant", ...extra });
const segment = (extra: Partial<Segment> = {}): ChatLine => ({
  kind: "segment", id: "segment", live: false, seg: { id: "segment", steps: [], tools: 0, thoughts: 0, replies: 0, folds: [], ...extra },
});
const round = (lines: ChatLine[], extra: Partial<Extract<ChatLine, { kind: "supervision" }>> = {}): ChatLine => ({
  kind: "supervision", id: "round", live: false, lines, ...extra,
});
const tool = (name: string, args: Record<string, unknown>, result?: Partial<Item>): Step => ({
  kind: "tool", id: name, use: item("tool_use", { tool_name: name, tool_input: args }),
  result: result && item("tool_result", result), images: [],
});
const words = (text: string) => ({ kind: "text", text });

describe("summarizeBackgroundRound", () => {
  it("uses the latest nonempty structured finish across segments and prefers its receipt to its arguments", () => {
    const finish = tool("mcp__persona__supervision_finish", { summary: "Model's argument" }, {
      text: 'Completed At: 2026-12-01T09:20:00Z\n{"summary":"**Merged** [PR #42](https://example.com/pull/42)"}',
    });
    const review = tool("task_review", { verdict: "accepted", task_title: "Release" }, { text: "Recorded" });
    expect(summarizeBackgroundRound(round([
      segment({ steps: [tool("supervision_finish", { summary: "Old result" }), finish] }),
      segment({ steps: [tool("supervision_finish", { summary: " " }), review], answer: item("text", { text: "Assistant prose" }) }),
    ]))).toEqual(words("Merged PR #42"));
  });

  it("uses a finish argument when a historical tool receipt is absent", () => {
    const steps = [tool("mcp_persona_supervision_finish", { summary: "Earlier release checked" })];
    expect(summarizeBackgroundRound(round([segment({ steps })]))).toEqual(words("Earlier release checked"));
  });

  it("uses the decoded arguments for a wrapped finish and accepted review", () => {
    const finish = tool("persona_call", { name: "supervision_finish", arguments: { summary: "Release checked." } });
    expect(summarizeBackgroundRound(round([segment({ steps: [finish] })]))).toEqual(words("Release checked."));
    const review = tool("mcp_persona_persona_tool_call", { name: "task_review", arguments: { verdict: "accepted", task_title: "Release" } }, { text: "Recorded" });
    expect(summarizeBackgroundRound(round([segment({ steps: [review] })]))).toEqual({ kind: "review", verdict: "accepted", title: "Release" });
  });

  it("uses a successful review verdict and the matching title from the canonical supervision input", () => {
    // i18n-ignore: canonical supervision prompt wire fixture
    const prompt = [
      "📋 督办：你派出去的任务有 2 个要你处理", "（这是 Persona 的督办消息，不是用户发的。）",
      '<persona-supervision level="triage" />',
      "1. 任务「Release draft」（todo_other，signal=review）：Check this later.",
      "2. 任务「Publish release」（todo_release，signal=review）：Review checks.",
    ].join("\n");
    const user: Segment["user"] = {
      id: "input", text: prompt, images: [], contexts: [], rawInput: [item("text", { role: "user", text: prompt })],
      injected: { kind: "system", state: "supervise", line: "Review 2 tasks" },
    };
    const review = tool("task_review", { verdict: "rework", todo_id: "todo_release" }, { text: "Rework round 1 has started." });
    expect(summarizeBackgroundRound(round([segment({ user, steps: [review] })])))
      .toEqual({ kind: "review", verdict: "rework", title: "Publish release" });
  });

  it("excludes failed tools, unfinished reviews and tools named by unrelated MCP servers", () => {
    const steps = [
      tool("supervision_finish", { summary: "Failed finish" }, { is_error: true }),
      tool("mcp__something_else__supervision_finish", { summary: "Unrelated tool" }, { text: '{"summary":"Unrelated tool"}' }),
      tool("task_review", { verdict: "accepted", task_title: "Unconfirmed" }),
    ];
    expect(summarizeBackgroundRound(round([segment({ steps })]))).toBeUndefined();
  });

  it("uses a readable injected line or title before answer prose, but skips a repetition of the source", () => {
    const source = { kind: "patrol", title: "Release desk" };
    const user = { id: "input", text: "Internal prompt", images: [], contexts: [] };
    const answer = item("text", { text: "The release is ready." });
    const build = (line: string, title?: string) => round([segment({
      user: { ...user, injected: { kind: "task_notice", line, title, detail: "Internal task details" } }, answer,
    })], { source });
    expect(summarizeBackgroundRound(build("🔔 Release desk published the update."))).toEqual(words("Release desk published the update."));
    expect(summarizeBackgroundRound(build(" ", "Release published"))).toEqual(words("Release published"));
    expect(summarizeBackgroundRound(build("⏰ Release desk", "Release desk"))).toEqual(words("The release is ready."));
  });

  it("uses only the latest final answer, flattening Markdown and removing context bodies", () => {
    const text = '<persona-context kind="context">Hidden prompt</persona-context>\n## **Release ready**\n- [PR #42](https://example.com/pull/42) merged.\n<persona-context kind="context">Another hidden block</persona-context>';
    const lines = [segment({ answer: item("text", { text: "Prior answer" }) }), segment({ answer: item("text", { text }) })];
    expect(summarizeBackgroundRound(round(lines, { source: { kind: "notice", title: "Persona" } })))
      .toEqual(words("Release ready PR #42 merged."));
  });

  it("clips previews at word or grapheme boundaries", () => {
    const preview = (text: string) => summarizeBackgroundRound(round([segment({ answer: item("text", { text }) })]));
    expect(preview("release ".repeat(20))).toEqual(words(`${"release ".repeat(11)}release…`));
    const emoji = "👩🏽‍💻";
    expect(preview(emoji.repeat(120))).toEqual(words(`${emoji.repeat(95)}…`));
  });

  it("uses the specific source as a last clue and leaves genuinely empty or live rows to localized states", () => {
    expect(summarizeBackgroundRound(round([], { source: { kind: "conversation", title: "Release desk" } }))).toEqual(words("Release desk"));
    expect(summarizeBackgroundRound(round([], { source: { kind: "notice", title: "@Persona" } }))).toBeUndefined();
    expect(summarizeBackgroundRound(round([], { source: { kind: "supervision", title: "Supervision" } }))).toBeUndefined();
    const child = segment({ answer: item("text", { text: "Do not show an in-flight reply" }) });
    expect(summarizeBackgroundRound(round([child], { live: true }))).toBeUndefined();
    expect(summarizeBackgroundRound(child)).toBeUndefined();
  });

  it("extracts the audit summary from atomic silent interaction_answer without altering plain interaction_answer", () => {
    const atomic = tool(
      "mcp__persona__interaction_answer",
      { interaction_id: "ix1", allow: true, reason: "Fallback reason", finish_silent: true },
      { text: '{"result":"Allowed.","visibility":"silent","summary":"Approved read-only git status."}' },
    );
    expect(summarizeBackgroundRound(round([segment({ steps: [atomic] })]))).toEqual(words("Approved read-only git status."));

    const atomicFallback = tool(
      "interaction_answer",
      { interaction_id: "ix1", allow: true, reason: "Fallback reason", finish_silent: true },
    );
    expect(summarizeBackgroundRound(round([segment({ steps: [atomicFallback] })]))).toEqual(words("Fallback reason"));

    const plain = tool(
      "interaction_answer",
      { interaction_id: "ix1", allow: true, reason: "Ordinary answer reason" },
      { text: "Allowed; delivered." },
    );
    expect(summarizeBackgroundRound(round([segment({ steps: [plain] })]))).toBeUndefined();
  });

  it("extracts a task title from the supervision prompt or injected title and ignores generic labels", () => {
    // i18n-ignore: canonical supervision prompt wire fixture
    const prompt = [
      "📋 督办：你派出去的任务有 1 个要你处理",
      "（这是 Persona 的督办消息，不是用户发的。）",
      '<persona-supervision level="triage" />',
      "1. 任务「Ship release notes」（todo_ship，signal=estimate_due）：Still running.",
    ].join("\n");
    const user: Segment["user"] = {
      id: "input", text: prompt, images: [], contexts: [], rawInput: [item("text", { role: "user", text: prompt })],
      injected: { kind: "system", state: "supervise", line: "Supervision" },
    };
    expect(supervisionRoundTaskTitle(round([segment({ user })]))).toBe("Ship release notes");
    expect(supervisionRoundTaskTitle(round([], { source: { kind: "supervision", title: "Supervision" } }))).toBeUndefined();
  });

  it("classifies routine non-blocking supervision checks separately from review, blocking, error, and live rounds", () => {
    const routineFinish = tool("supervision_finish", { visibility: "silent", summary: "All tasks running" }, { text: '{"visibility":"silent"}' });
    expect(isRoutineSupervisionRound(round([segment({ steps: [routineFinish] })], { source: { kind: "supervision" } }))).toBe(true);
    expect(isRoutineSupervisionRound(round([segment({ steps: [routineFinish] })], { live: true, source: { kind: "supervision" } }))).toBe(false);
    expect(isRoutineSupervisionRound(round([segment({ cut: true, steps: [routineFinish] })], { source: { kind: "supervision" } }))).toBe(false);
    expect(isRoutineSupervisionRound(round([segment({ steps: [tool("Read", {}, { is_error: true })] })], { source: { kind: "supervision" } }))).toBe(false);
    expect(isRoutineSupervisionRound(round([segment({ steps: [tool("task_review", { verdict: "accepted", task_title: "Release" }, { text: '{"ok":true}' })] })], { source: { kind: "supervision" } }))).toBe(false);
    expect(isRoutineSupervisionRound(round([segment({ steps: [tool("ask_user", { questions: [] }, { text: '{"ok":true}' })] })], { source: { kind: "supervision" } }))).toBe(false);
    expect(isRoutineSupervisionRound(round([segment({ steps: [tool("urgent_call", { title: "Disk full" }, { text: '{"ok":true}' }), routineFinish] })], { source: { kind: "supervision" } }))).toBe(false);
    expect(isRoutineSupervisionRound(round([segment({ steps: [tool("persona_tool_call", { name: "urgent_call", arguments: { title: "Build alert" } }, { text: '{"ok":true}' }), routineFinish] })], { source: { kind: "supervision" } }))).toBe(false);
    expect(isRoutineSupervisionRound(round([segment({ steps: [tool("notify_user", { message: "Needs attention" }, { text: '{"ok":true}' }), routineFinish] })], { source: { kind: "supervision" } }))).toBe(false);
    expect(isRoutineSupervisionRound(round([segment({ steps: [tool("supervision_finish", { visibility: "user", summary: "Escalated" }, { text: '{"visibility":"user"}' })] })], { source: { kind: "supervision" } }))).toBe(false);
    expect(isRoutineSupervisionRound(round([segment({ steps: [tool("Read", { path: "a" })] })], { source: { kind: "supervision" } }))).toBe(false);
    expect(isRoutineSupervisionRound(round([segment({ answer: item("text", { text: "Refused", model_refusal: { subtype: "safety" } }), steps: [routineFinish] })], { source: { kind: "supervision" } }))).toBe(false);
    expect(isRoutineSupervisionRound(round([segment({ steps: [routineFinish] })], { source: { kind: "conversation", title: "Side chat" } }))).toBe(false);
  });
});
