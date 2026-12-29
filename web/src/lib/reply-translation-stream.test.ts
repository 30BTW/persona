// @vitest-environment jsdom
// The reply translation client against a scripted hub (docs/protocol/protocol.md, the /api/v1/translate/message
// `stream` row): the events it takes, the replies it puts together, polling, stopping, busy models and failures.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const request = vi.hoisted(() => vi.fn());
vi.mock("./api", async (original) => ({ ...await original<typeof import("./api")>(), api: request }));

import { initI18n } from "../i18n";
import { ApiError, setToken } from "./api";
import {
  bilingualText, copiedText, installSlots, layoutMatches, replyTranslationEntry, resetReplyTranslationsForTests, translatedText,
  type ReplyTranslationEntry, type TranslationBlock,
} from "./reply-translation-stream";

const reply = "# Install\n\nRun `npm i` first.\n\n> quoted line\n> next line\n\n| A | B |\n|---|---|\n| one | two |\n\n```sh\nmake\n```\n";
const blocks: TranslationBlock[] = [
  { id: "1", kind: "heading", prefix: "# ", source: "Install" },
  { id: "2", kind: "paragraph", prefix: "\n\n", source: "Run `npm i` first." },
  { id: "3", kind: "quote", prefix: "\n\n> ", source: "quoted line\n> next line", cont: "> " },
  { id: "4", kind: "cell", prefix: "\n\n| ", source: "A" },
  { id: "5", kind: "cell", prefix: " | ", source: "B" },
  { id: "6", kind: "cell", prefix: " |\n|---|---|\n| ", source: "one" },
  { id: "7", kind: "cell", prefix: " | ", source: "two" },
];
const suffix = " |\n\n```sh\nmake\n```\n";
const start = { type: "start", target: "zh-Hans", blocks, suffix };

/** A hub that answers the start with `first` events and each poll with the next batch; it records what was sent. */
function hub(first: unknown[], ...polls: (unknown[] | Error)[]) {
  const sent: Record<string, unknown>[] = [];
  let next = first.length;
  request.mockImplementation(async (_path: string, init: { json: Record<string, unknown>; signal?: AbortSignal }) => {
    sent.push(init.json);
    if (init.json.cancel) return { id: init.json.id, events: [], next };
    if (init.json.stream) return { id: "t1", events: first, next };
    const batch = polls.shift();
    if (batch instanceof Error) throw batch;
    if (!batch) return new Promise(() => {}); // held: nothing more
    next += batch.length;
    return { id: "t1", events: batch, next };
  });
  return sent;
}

const tick = () => new Promise((done) => setTimeout(done, 0));
async function until(entry: ReplyTranslationEntry, phase: string) {
  await vi.waitFor(() => expect(entry.phase).toBe(phase));
}

beforeEach(async () => {
  await initI18n("en");
  resetReplyTranslationsForTests();
  setToken(`stream-${Math.random()}`);
  request.mockReset();
});
afterEach(() => vi.useRealTimers());

describe("events", () => {
  it("takes the layout, the pieces and the ends, polling with the cursor until done", async () => {
    const sent = hub([start, { type: "end", id: "4", text: "甲" }],
      [{ type: "delta", id: "1", text: "安" }, { type: "delta", id: "1", text: "装" }],
      [{ type: "end", id: "1", text: "安装" }, { type: "delta", id: "2", text: "先运行" }],
      [{ type: "end", id: "2", text: "先运行 `npm i`。" }, { type: "end", id: "3", text: "引用的行\n下一行" }, { type: "end", id: "5", kept: true },
        { type: "end", id: "6", text: "一 | 壹" }, { type: "end", id: "7", text: "二" }, { type: "done" }]);
    const entry = replyTranslationEntry(reply, "zh-Hans", "assistant");
    entry.show();
    await until(entry, "done");
    expect(sent.map((s) => s.after ?? s.stream)).toEqual([true, 2, 4, 6]);
    expect(layoutMatches(entry)).toBe(true);
    expect(translatedText(entry)).toBe("# 安装\n\n先运行 `npm i`。\n\n> 引用的行\n> 下一行\n\n| 甲 | B |\n|---|---|\n| 一 | 壹 | 二 |\n\n```sh\nmake\n```\n");
  });

  it("grows Translation only in order: the blocks up to the one still coming, what came of it included", async () => {
    hub([start, { type: "end", id: "3", text: "引用" }], [{ type: "end", id: "1", text: "安装" }, { type: "delta", id: "2", text: "先" }]);
    const entry = replyTranslationEntry(reply, "zh-Hans", "assistant");
    entry.show();
    await vi.waitFor(() => expect(entry.texts.get("2")).toBe("先"));
    expect(translatedText(entry)).toBe("# 安装\n\n先");
    expect(entry.running).toBe(true);
  });

  it("puts a placeholder after every block for Bilingual, a space before it so a web address keeps its end", () => {
    hub([start]);
    const entry = replyTranslationEntry(reply, "zh-Hans", "assistant");
    entry.blocks = blocks;
    entry.suffix = suffix;
    const text = bilingualText(entry);
    expect(text.replace(/(\d+)/g, "[$1]")).toBe(
      "# Install [1]\n\nRun `npm i` first. [2]\n\n> quoted line\n> next line [3]\n\n| A [4] | B [5] |\n|---|---|\n| one [6] | two [7] |\n\n```sh\nmake\n```\n");
  });

  it("copies what shows: Bilingual's original with each translation after its block, Translation only's reply", async () => {
    hub([start, { type: "end", id: "1", text: "安装" }, { type: "end", id: "3", text: "引用\n下一行" }, { type: "end", id: "4", text: "甲" }, { type: "done" }]);
    const entry = replyTranslationEntry(reply, "zh-Hans", "assistant");
    entry.show();
    await until(entry, "done");
    entry.setMode("bilingual");
    expect(copiedText(entry)).toBe("# Install\n安装\n\nRun `npm i` first.\n\n> quoted line\n> next line\n> 引用\n> 下一行\n\n| A<br>甲 | B |\n|---|---|\n| one | two |\n\n```sh\nmake\n```\n");
    entry.setMode("translation");
    expect(copiedText(entry)).toBe(translatedText(entry));
    expect(entry.copied()).toBe(translatedText(entry));
  });

  it("shows an older manager's whole translation", async () => {
    request.mockResolvedValue({ text: "整段译文" });
    const entry = replyTranslationEntry("Whole reply", "zh-Hans", "assistant");
    entry.show();
    await until(entry, "done");
    expect([entry.whole, translatedText(entry), copiedText(entry), entry.blocks]).toEqual(["整段译文", "整段译文", "整段译文", null]);
  });

  it("asks the model nothing for a reply already in the language: no blocks, done", async () => {
    hub([{ type: "start", target: "zh-Hans", blocks: [], suffix: "全是中文。" }, { type: "done" }]);
    const entry = replyTranslationEntry("全是中文。", "zh-Hans", "assistant");
    entry.show();
    await until(entry, "done");
    expect([entry.blocks, layoutMatches(entry), translatedText(entry)]).toEqual([[], true, "全是中文。"]);
  });
});

describe("stopping", () => {
  it("cancels on the hub and stops asking when hidden; shown again, it starts over from what the hub kept", async () => {
    const sent = hub([start], [{ type: "end", id: "1", text: "安装" }, { type: "delta", id: "2", text: "半" }]);
    const entry = replyTranslationEntry(reply, "zh-Hans", "assistant");
    entry.show();
    await vi.waitFor(() => expect(entry.texts.get("2")).toBe("半"));
    const signal = (request.mock.calls.at(-1)![1] as { signal: AbortSignal }).signal;
    entry.hide();
    expect(signal.aborted).toBe(true);
    expect(sent.at(-1)).toEqual({ id: "t1", cancel: true });
    expect([entry.phase, entry.texts.get("1"), entry.texts.has("2")]).toEqual(["stopped", "安装", false]);
    entry.show();
    expect(sent.at(-1)).toMatchObject({ stream: true });
  });

  it("stops when its last view goes, a tick later, but not when a view comes back at once", async () => {
    const sent = hub([start]);
    const entry = replyTranslationEntry(reply, "zh-Hans", "assistant");
    entry.show();
    await vi.waitFor(() => expect(entry.phase).toBe("streaming"));
    let detach = entry.attach();
    detach();
    detach = entry.attach(); // React's development check draws it again at once
    await tick();
    expect(entry.running).toBe(true);
    detach();
    detach();
    await tick();
    expect(entry.phase).toBe("stopped");
    expect(sent.filter((s) => s.cancel)).toEqual([{ id: "t1", cancel: true }]);
  });

  it("cancels a translation whose start came back after it was stopped", async () => {
    let answer!: (v: unknown) => void;
    const sent: unknown[] = [];
    request.mockImplementation(async (_p: string, init: { json: unknown }) => {
      sent.push(init.json);
      return (init.json as { stream?: boolean }).stream ? new Promise((done) => { answer = done; }) : {};
    });
    const entry = replyTranslationEntry(reply, "zh-Hans", "assistant");
    entry.show();
    entry.hide();
    answer({ id: "late", events: [start], next: 1 });
    await vi.waitFor(() => expect(sent.at(-1)).toEqual({ id: "late", cancel: true }));
    expect(entry.blocks).toBeNull();
  });

  it("tells the hub with keepalive when the page goes away", async () => {
    hub([start]);
    const entry = replyTranslationEntry(reply, "zh-Hans", "assistant");
    entry.show();
    await vi.waitFor(() => expect(entry.phase).toBe("streaming"));
    window.dispatchEvent(new Event("pagehide"));
    expect(request.mock.calls.at(-1)).toEqual(["/translate/message", expect.objectContaining({ json: { id: "t1", cancel: true }, keepalive: true })]);
  });

  it("drops what it has when the signed-in owner changes", async () => {
    hub([start]);
    const entry = replyTranslationEntry(reply, "zh-Hans", "assistant");
    entry.show();
    await vi.waitFor(() => expect(entry.phase).toBe("streaming"));
    setToken("someone-else");
    expect(entry.phase).toBe("stopped");
    expect(replyTranslationEntry(reply, "zh-Hans", "assistant")).not.toBe(entry);
  });
});

describe("failures", () => {
  const busy = (seconds: number) => new ApiError(429, "The model is busy.", { code: "model_busy", error: "The model is busy." }, true, undefined, "/translate/message", seconds);

  it("waits out a busy model once, its words shown meanwhile, then asks again", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    let calls = 0;
    request.mockImplementation(async (_p: string, init: { json: { stream?: boolean } }) => {
      if (init.json.stream && ++calls === 1) throw busy(2);
      return init.json.stream ? { id: "t1", events: [start, { type: "done" }], next: 2 } : {};
    });
    const entry = replyTranslationEntry(reply, "zh-Hans", "assistant");
    entry.show();
    await vi.advanceTimersByTimeAsync(0);
    expect([entry.notice, entry.phase]).toEqual(["The model is busy.", "starting"]);
    await vi.advanceTimersByTimeAsync(1999);
    expect(calls).toBe(1);
    await vi.advanceTimersByTimeAsync(1);
    await until(entry, "done");
    expect([calls, entry.notice, entry.error]).toEqual([2, undefined, undefined]);
  });

  it("fails on a second busy answer, and at once on a pause longer than a minute", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    hub([start], [{ type: "error", code: "model_busy", error: "Busy.", retry_after: 1 }]);
    const entry = replyTranslationEntry(reply, "zh-Hans", "assistant");
    entry.show();
    await vi.advanceTimersByTimeAsync(0);
    expect(entry.notice).toBe("Busy.");
    request.mockImplementation(async () => ({ id: "t2", events: [start, { type: "error", code: "model_busy", error: "Still busy.", retry_after: 1 }], next: 2 }));
    await vi.advanceTimersByTimeAsync(1000);
    await until(entry, "failed");
    expect(entry.error).toBe("Still busy.");
    request.mockRejectedValue(busy(120));
    const long = replyTranslationEntry("Another reply", "zh-Hans", "assistant");
    long.show();
    await until(long, "failed");
    expect(long.error).toBe("The model is busy.");
  });

  it("says translation is switched off when asked for one, and quietly shows the original for one drawn again", async () => {
    const off = () => new ApiError(409, "Translation is switched off.", { code: "model_switched_off", error: "Translation is switched off." }, true, undefined, "/translate/message");
    request.mockRejectedValue(off());
    const asked = replyTranslationEntry(reply, "zh-Hans", "assistant");
    asked.show();
    await until(asked, "failed");
    expect(asked.error).toBe("Translation is switched off.");
    const restored = replyTranslationEntry("Left showing before", "zh-Hans", "assistant");
    restored.show("bilingual");
    await until(restored, "stopped");
    expect([restored.shown, restored.error]).toEqual([false, undefined]);
    expect(request).toHaveBeenCalledTimes(2); // neither is asked again
  });

  it("keeps the blocks that ended when the translation fails, drops a block cut short, and says why", async () => {
    hub([start], [{ type: "end", id: "1", text: "安装" }, { type: "delta", id: "2", text: "半句" }, { type: "error", code: "internal", error: "The model went away." }]);
    const entry = replyTranslationEntry(reply, "zh-Hans", "assistant");
    entry.show();
    await until(entry, "failed");
    expect([entry.error, entry.texts.get("1"), entry.texts.has("2"), entry.visible]).toEqual(["The model went away.", "安装", false, true]);
    expect(translatedText(entry)).toBe(`# 安装\n\nRun \`npm i\` first.\n\n> quoted line\n> next line\n\n| A | B |\n|---|---|\n| one | two${suffix}`);
  });

  it("is not visible when it failed before anything came", async () => {
    request.mockRejectedValue(new Error("Offline"));
    const entry = replyTranslationEntry(reply, "zh-Hans", "assistant");
    entry.show();
    await until(entry, "failed");
    expect([entry.visible, entry.hasText]).toEqual([false, false]);
  });

  it("starts over when the hub let the translation go", async () => {
    let starts = 0;
    request.mockImplementation(async (_p: string, init: { json: { stream?: boolean } }) => {
      if (init.json.stream) return ++starts === 1 ? { id: "gone", events: [start], next: 1 } : { id: "t2", events: [start, { type: "done" }], next: 2 };
      throw new ApiError(404, "gone", { code: "translation_gone", error: "gone" }, true, undefined, "/translate/message");
    });
    const entry = replyTranslationEntry(reply, "zh-Hans", "assistant");
    entry.show();
    await until(entry, "done");
    expect(starts).toBe(2);
  });

  it("asks again after a dropped connection, up to three times", async () => {
    const dropped = () => new TypeError("Failed to fetch");
    hub([start], dropped(), dropped(), dropped(), [{ type: "done" }]);
    const ok = replyTranslationEntry(reply, "zh-Hans", "assistant");
    ok.show();
    await vi.waitFor(() => expect(ok.phase).toBe("done"), { timeout: 5000 });
    hub([start], dropped(), dropped(), dropped(), dropped());
    const failed = replyTranslationEntry("Another reply", "zh-Hans", "assistant");
    failed.show();
    await vi.waitFor(() => expect(failed.phase).toBe("failed"), { timeout: 5000 });
  });

  it("exits running state and drops partial text when the hub cancels the translation", async () => {
    hub([start], [{ type: "delta", id: "1", text: "半" }, { type: "error", code: "cancelled" }]);
    const entry = replyTranslationEntry(reply, "zh-Hans", "assistant");
    entry.show();
    await until(entry, "stopped");
    expect(entry.running).toBe(false);
    expect(entry.texts.has("1")).toBe(false);

    // Calling show() again can restart after hub-initiated cancellation.
    hub([start, { type: "end", id: "1", text: "安装" }, { type: "done" }]);
    entry.show();
    await until(entry, "done");
    expect(entry.texts.get("1")).toBe("安装");
  });

  it("caps translation_gone restarts instead of looping forever", async () => {
    let starts = 0;
    request.mockImplementation(async (_p: string, init: { json: { stream?: boolean } }) => {
      if (init.json.stream) {
        if (++starts > 5) throw new Error("unbounded translation_gone retry loop");
        return { id: `gone-${starts}`, events: [start], next: 1 };
      }
      throw new ApiError(404, "gone", { code: "translation_gone", error: "gone" }, true, undefined, "/translate/message");
    });
    const entry = replyTranslationEntry(reply, "zh-Hans", "assistant");
    entry.show();
    await until(entry, "failed");
    expect(starts).toBe(2);
    expect(entry.error).toContain("gone");
  });

  it("cancels a pending detach stop timer when stopped and restarted before the tick fires", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    hub([start]);
    const entry = replyTranslationEntry(reply, "zh-Hans", "assistant");
    entry.show();
    await vi.advanceTimersByTimeAsync(0);
    expect(entry.phase).toBe("streaming");

    const detach = entry.attach();
    detach(); // schedules deferred stop timer for this run
    entry.hide();
    expect(entry.phase).toBe("stopped");

    hub([start]);
    entry.show();
    await vi.advanceTimersByTimeAsync(0);
    expect(entry.running).toBe(true);
    expect(entry.phase).toBe("streaming");
  });

  it("invalidates cached bilingual override, unplaced flag, and stale block IDs when a restarted run changes layout", async () => {
    installSlots({ rehype: [], components: () => ({}) });
    const text = "Hello world";
    const start1 = {
      type: "start",
      target: "zh-Hans",
      blocks: [{ id: "old1", kind: "paragraph", prefix: "", source: text }],
      suffix: "",
    };
    const start2 = {
      type: "start",
      target: "zh-Hans",
      blocks: [{ id: "new1", kind: "paragraph", prefix: "", source: text }],
      suffix: "",
    };
    hub([start1, { type: "end", id: "old1", text: "旧" }], [{ type: "error", code: "internal", error: "boom" }]);
    const entry = replyTranslationEntry(text, "zh-Hans", "assistant");
    entry.show();
    await until(entry, "failed");
    expect(entry.override?.text).toContain("old1");
    entry.notPlaced();
    expect(entry.inPlace).toBe(true);

    hub([start2, { type: "end", id: "new1", text: "新" }, { type: "done" }]);
    entry.show();
    await until(entry, "done");
    expect(entry.inPlace).toBe(false);
    expect(entry.override?.text).toContain("new1");
    expect(entry.override?.text).not.toContain("old1");
    expect(entry.texts.has("old1")).toBe(false);
    expect(entry.ended.has("old1")).toBe(false);
  });
});

describe("restart partial cleanup", () => {
  interface Deferred<T> {
    promise: Promise<T>;
    resolve: (value: T) => void;
    reject: (reason?: unknown) => void;
  }

  function deferred<T>(): Deferred<T> {
    let resolve!: (value: T) => void;
    let reject!: (reason?: unknown) => void;
    const promise = new Promise<T>((res, rej) => {
      resolve = res;
      reject = rej;
    });
    return { promise, resolve, reject };
  }

  const restartReply = "# Install\n\nRun build first.\n\nKeep verbatim.\n\nFinish check.\n";
  const restartBlocks: TranslationBlock[] = [
    { id: "1", kind: "heading", prefix: "# ", source: "Install" },
    { id: "2", kind: "paragraph", prefix: "\n\n", source: "Run build first." },
    { id: "3", kind: "paragraph", prefix: "\n\n", source: "Keep verbatim." },
    { id: "4", kind: "paragraph", prefix: "\n\n", source: "Finish check." },
  ];
  const restartSuffix = "\n";
  const restartStart = { type: "start", target: "en", blocks: restartBlocks, suffix: restartSuffix };
  const goneError = () =>
    new ApiError(404, "translation gone", { code: "translation_gone", error: "translation gone" }, true, undefined, "/translate/message");

  it("drops unfinished partial text before restarting on translation_gone while preserving ended and kept blocks", async () => {
    const sent: Record<string, unknown>[] = [];
    const round1Poll = deferred<unknown>();
    const round2Start = deferred<unknown>();
    const round2DeltaPoll = deferred<unknown>();
    const round2EndPoll = deferred<unknown>();
    let starts = 0;

    request.mockImplementation(async (_path: string, init: { json: Record<string, unknown> }) => {
      sent.push(init.json);
      if (init.json.cancel) return { id: init.json.id, events: [], next: 0 };
      if (init.json.stream) {
        if (++starts === 1) {
          return {
            id: "gone-1",
            events: [
              restartStart,
              { type: "end", id: "1", text: "Setup" },
              { type: "end", id: "3", kept: true },
              { type: "delta", id: "2", text: "First " },
            ],
            next: 4,
          };
        }
        return round2Start.promise;
      }
      if (init.json.id === "gone-1") return round1Poll.promise;
      if (init.json.id === "fresh-2" && init.json.after === 1) return round2DeltaPoll.promise;
      if (init.json.id === "fresh-2" && init.json.after === 2) return round2EndPoll.promise;
      return new Promise(() => {});
    });

    const entry = replyTranslationEntry(restartReply, "en", "assistant");
    entry.show();

    await vi.waitFor(() => expect(sent).toHaveLength(2));
    expect(sent[1]).toEqual({ id: "gone-1", after: 4 });
    expect(entry.texts.get("1")).toBe("Setup");
    expect(entry.ended.has("1")).toBe(true);
    expect(entry.ended.has("3")).toBe(true);
    expect(entry.kept.has("3")).toBe(true);
    expect(entry.texts.has("3")).toBe(false);
    expect(entry.texts.get("2")).toBe("First ");

    round1Poll.reject(goneError());
    await vi.waitFor(() => expect(starts).toBe(2));

    // Partial text from the discarded stream is cleared before the restarted stream emits anything,
    // while already ended and kept blocks remain intact.
    expect(entry.texts.has("2")).toBe(false);
    expect(entry.texts.get("1")).toBe("Setup");
    expect(entry.ended.has("1")).toBe(true);
    expect(entry.ended.has("3")).toBe(true);
    expect(entry.kept.has("3")).toBe(true);
    expect(entry.texts.has("3")).toBe(false);

    round2Start.resolve({ id: "fresh-2", events: [restartStart], next: 1 });
    await vi.waitFor(() => expect(sent.at(-1)).toEqual({ id: "fresh-2", after: 1 }));

    round2DeltaPoll.resolve({ id: "fresh-2", events: [{ type: "delta", id: "2", text: "First run" }], next: 2 });
    await vi.waitFor(() => expect(sent.at(-1)).toEqual({ id: "fresh-2", after: 2 }));

    // Held before round 2 sends `end`: the first delta must be clean without any stale prefix,
    // ended and kept blocks must stay preserved, and translatedText/copiedText must match.
    expect(entry.phase).toBe("streaming");
    expect(entry.running).toBe(true);
    expect(entry.texts.get("2")).toBe("First run");
    expect(entry.texts.get("1")).toBe("Setup");
    expect(entry.ended.has("1")).toBe(true);
    expect(entry.ended.has("3")).toBe(true);
    expect(entry.kept.has("3")).toBe(true);
    expect(entry.texts.has("3")).toBe(false);
    expect(translatedText(entry)).toBe("# Setup\n\nFirst run");

    const requestsBeforeModeSwitch = sent.length;
    entry.setMode("translation");
    expect(copiedText(entry)).toBe("# Setup\n\nFirst run");
    expect(entry.copied()).toBe(translatedText(entry));

    entry.setMode("bilingual");
    expect(copiedText(entry)).toBe("# Install\nSetup\n\nRun build first.\n\nKeep verbatim.\n\nFinish check.\n");
    expect(entry.copied()).toBe(copiedText(entry));
    expect(sent).toHaveLength(requestsBeforeModeSwitch);

    round2EndPoll.resolve({
      id: "fresh-2",
      events: [
        { type: "end", id: "2", text: "First run build." },
        { type: "end", id: "4", text: "Done check." },
        { type: "done" },
      ],
      next: 5,
    });
    await until(entry, "done");

    expect(translatedText(entry)).toBe("# Setup\n\nFirst run build.\n\nKeep verbatim.\n\nDone check.\n");
    entry.setMode("translation");
    expect(copiedText(entry)).toBe(translatedText(entry));
    expect(entry.copied()).toBe(translatedText(entry));
    entry.setMode("bilingual");
    expect(copiedText(entry)).toBe(
      "# Install\nSetup\n\nRun build first.\nFirst run build.\n\nKeep verbatim.\n\nFinish check.\nDone check.\n",
    );
    expect(sent).toEqual([
      { text: restartReply, target: "en", stream: true },
      { id: "gone-1", after: 4 },
      { text: restartReply, target: "en", stream: true },
      { id: "fresh-2", after: 1 },
      { id: "fresh-2", after: 2 },
    ]);
  });

  it("preserves partial text and resumes with the same task id and cursor on transient network failure", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    const sent: Record<string, unknown>[] = [];
    const endPoll = deferred<unknown>();
    let polls = 0;

    request.mockImplementation(async (_path: string, init: { json: Record<string, unknown> }) => {
      sent.push(init.json);
      if (init.json.cancel) return { id: init.json.id, events: [], next: 0 };
      if (init.json.stream) {
        return {
          id: "net-1",
          events: [
            restartStart,
            { type: "end", id: "1", text: "Setup" },
            { type: "delta", id: "2", text: "First " },
          ],
          next: 3,
        };
      }
      polls++;
      if (polls === 1) throw new TypeError("Failed to fetch");
      if (polls === 2) return { id: "net-1", events: [{ type: "delta", id: "2", text: "run" }], next: 4 };
      return endPoll.promise;
    });

    const entry = replyTranslationEntry(restartReply, "en", "assistant");
    entry.show();

    await vi.advanceTimersByTimeAsync(0);
    expect(sent).toEqual([
      { text: restartReply, target: "en", stream: true },
      { id: "net-1", after: 3 },
    ]);
    // During backoff after a transient network error, unfinished partial text stays intact.
    expect(entry.texts.get("2")).toBe("First ");
    expect(entry.phase).toBe("streaming");

    await vi.advanceTimersByTimeAsync(299);
    expect(polls).toBe(1);
    await vi.advanceTimersByTimeAsync(1);

    expect(sent).toEqual([
      { text: restartReply, target: "en", stream: true },
      { id: "net-1", after: 3 },
      { id: "net-1", after: 3 },
      { id: "net-1", after: 4 },
    ]);
    expect(entry.texts.get("2")).toBe("First run");
    expect(translatedText(entry)).toBe("# Setup\n\nFirst run");
    entry.setMode("translation");
    expect(copiedText(entry)).toBe("# Setup\n\nFirst run");

    endPoll.resolve({
      id: "net-1",
      events: [
        { type: "end", id: "2", text: "First run build." },
        { type: "end", id: "3", kept: true },
        { type: "end", id: "4", text: "Done check." },
        { type: "done" },
      ],
      next: 8,
    });
    await vi.advanceTimersByTimeAsync(0);
    await until(entry, "done");
    expect(sent.filter((s) => s.stream)).toHaveLength(1);
    expect(translatedText(entry)).toBe("# Setup\n\nFirst run build.\n\nKeep verbatim.\n\nDone check.\n");
  });

  it("fails on a second translation_gone without exceeding the restart cap and drops round-2 partial text", async () => {
    const sent: Record<string, unknown>[] = [];
    const round2Poll = deferred<unknown>();
    let starts = 0;

    request.mockImplementation(async (_path: string, init: { json: Record<string, unknown> }) => {
      sent.push(init.json);
      if (init.json.cancel) return { id: init.json.id, events: [], next: 0 };
      if (init.json.stream) {
        if (++starts > 5) throw new Error("unbounded translation_gone restart");
        if (starts === 1) {
          return {
            id: "gone-1",
            events: [
              restartStart,
              { type: "end", id: "1", text: "Setup" },
              { type: "end", id: "3", kept: true },
              { type: "delta", id: "2", text: "Old " },
            ],
            next: 4,
          };
        }
        return {
          id: `gone-${starts}`,
          events: [restartStart, { type: "delta", id: "2", text: "Retry " }],
          next: 2,
        };
      }
      if (init.json.id === "gone-1") throw goneError();
      if (init.json.id === "gone-2") return round2Poll.promise;
      throw goneError();
    });

    const entry = replyTranslationEntry(restartReply, "en", "assistant");
    entry.show();

    await vi.waitFor(() => expect(sent.at(-1)).toEqual({ id: "gone-2", after: 2 }));
    expect(starts).toBe(2);
    expect(entry.texts.get("2")).toBe("Retry ");
    expect(translatedText(entry)).toBe("# Setup\n\nRetry ");

    round2Poll.reject(goneError());
    await until(entry, "failed");

    expect(starts).toBe(2);
    expect(entry.error).toContain("translation gone");
    expect(entry.texts.has("2")).toBe(false);
    expect(entry.texts.get("1")).toBe("Setup");
    expect(entry.ended.has("1")).toBe(true);
    expect(entry.kept.has("3")).toBe(true);
    expect(entry.texts.has("3")).toBe(false);
    expect(translatedText(entry)).toBe("# Setup\n\nRun build first.\n\nKeep verbatim.\n\nFinish check.\n");
  });

  it("ignores a stale translation_gone after manual stop and restart without dropping the active run's partial text", async () => {
    const sent: Record<string, unknown>[] = [];
    const stalePoll = deferred<unknown>();
    const activePoll = deferred<unknown>();
    let starts = 0;

    request.mockImplementation(async (_path: string, init: { json: Record<string, unknown> }) => {
      sent.push(init.json);
      if (init.json.cancel) return { id: init.json.id, events: [], next: 0 };
      if (init.json.stream) {
        if (++starts === 1) {
          return {
            id: "stale-1",
            events: [restartStart, { type: "end", id: "1", text: "Setup" }, { type: "delta", id: "2", text: "Old " }],
            next: 3,
          };
        }
        return {
          id: "active-2",
          events: [restartStart, { type: "delta", id: "2", text: "Active " }],
          next: 2,
        };
      }
      if (init.json.id === "stale-1") return stalePoll.promise;
      return activePoll.promise;
    });

    const entry = replyTranslationEntry(restartReply, "en", "assistant");
    entry.show();
    await vi.waitFor(() => expect(sent.at(-1)).toEqual({ id: "stale-1", after: 3 }));

    entry.hide();
    expect(entry.phase).toBe("stopped");
    expect(entry.texts.has("2")).toBe(false);
    expect(sent.at(-1)).toEqual({ id: "stale-1", cancel: true });

    entry.show();
    await vi.waitFor(() => expect(sent.at(-1)).toEqual({ id: "active-2", after: 2 }));
    expect(entry.texts.get("2")).toBe("Active ");

    stalePoll.reject(goneError());
    await tick();

    expect(starts).toBe(2);
    expect(entry.phase).toBe("streaming");
    expect(entry.texts.get("2")).toBe("Active ");
    expect(entry.texts.get("1")).toBe("Setup");
    expect(translatedText(entry)).toBe("# Setup\n\nActive ");
  });

  it("does not restart when the signed-in owner changes before translation_gone arrives", async () => {
    const sent: Record<string, unknown>[] = [];
    const poll1 = deferred<unknown>();

    request.mockImplementation(async (_path: string, init: { json: Record<string, unknown> }) => {
      sent.push(init.json);
      if (init.json.cancel) return { id: init.json.id, events: [], next: 0 };
      if (init.json.stream) {
        return {
          id: "owner-1",
          events: [restartStart, { type: "end", id: "1", text: "Setup" }, { type: "delta", id: "2", text: "Old " }],
          next: 3,
        };
      }
      return poll1.promise;
    });

    const entry = replyTranslationEntry(restartReply, "en", "assistant");
    entry.show();
    await vi.waitFor(() => expect(sent.at(-1)).toEqual({ id: "owner-1", after: 3 }));

    setToken("switched-owner");
    expect(entry.phase).toBe("stopped");
    expect(entry.texts.has("2")).toBe(false);

    poll1.reject(goneError());
    await tick();

    expect(sent.filter((s) => s.stream)).toHaveLength(1);
    expect(entry.phase).toBe("stopped");
    expect(entry.texts.get("1")).toBe("Setup");
    expect(entry.texts.has("2")).toBe(false);
    expect(replyTranslationEntry(restartReply, "en", "assistant")).not.toBe(entry);
  });

  it("holds partial-text, resume, restart, mode-switch, and copy invariants across seeded state-machine runs", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });

    function mulberry32(seed: number) {
      let state = seed >>> 0;
      return () => {
        state = (state + 0x6d2b79f5) >>> 0;
        let t = Math.imul(state ^ (state >>> 15), 1 | state);
        t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
        return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
      };
    }

    function expectedTranslated(
      ended: Set<string>,
      kept: Set<string>,
      texts: Map<string, string>,
      running: boolean,
    ): string {
      let out = "";
      for (const b of restartBlocks) {
        const value = texts.get(b.id);
        if (ended.has(b.id)) {
          out += b.prefix + (kept.has(b.id) || !value ? b.source : value);
          continue;
        }
        if (!running) {
          out += b.prefix + b.source;
          continue;
        }
        if (value) out += b.prefix + value;
        return out;
      }
      return out + restartSuffix;
    }

    function expectedBilingualCopy(ended: Set<string>, kept: Set<string>, texts: Map<string, string>): string {
      let out = "";
      for (const b of restartBlocks) {
        out += b.prefix + b.source;
        const value = ended.has(b.id) && !kept.has(b.id) ? texts.get(b.id) : undefined;
        if (value) out += `\n${value}`;
      }
      return out + restartSuffix;
    }

    const rand = mulberry32(0x5eed1234);

    for (let runIdx = 0; runIdx < 16; runIdx++) {
      resetReplyTranslationsForTests();
      setToken(`seeded-${runIdx}`);

      const oracleEnded = new Set<string>();
      const oracleKept = new Set<string>();
      const oracleTexts = new Map<string, string>();
      const dropOraclePartial = () => {
        for (const id of [...oracleTexts.keys()]) {
          if (!oracleEnded.has(id)) oracleTexts.delete(id);
        }
      };

      const sent: Record<string, unknown>[] = [];
      let activeTaskId = "";
      let activeCursor = 0;
      let taskSeq = 0;
      let pendingPoll: Deferred<unknown> | null = null;
      let pollReq: Record<string, unknown> | null = null;
      let goneInCycle = 0;

      request.mockImplementation(async (_path: string, init: { json: Record<string, unknown> }) => {
        sent.push(init.json);
        if (init.json.cancel) return { id: init.json.id, events: [], next: activeCursor };
        if (init.json.stream) {
          taskSeq++;
          activeTaskId = `s${runIdx}-t${taskSeq}`;
          activeCursor = 1;
          return { id: activeTaskId, events: [restartStart], next: 1 };
        }
        pollReq = init.json;
        pendingPoll = deferred<unknown>();
        return pendingPoll.promise;
      });

      const flush = async () => {
        for (let i = 0; i < 12; i++) await Promise.resolve();
      };

      const entry = replyTranslationEntry(restartReply, "en", "assistant");
      entry.show();
      await flush();

      const assertInvariants = (label: string) => {
        for (const b of restartBlocks) {
          expect(entry.ended.has(b.id), `${label}: ended ${b.id}`).toBe(oracleEnded.has(b.id));
          expect(entry.kept.has(b.id), `${label}: kept ${b.id}`).toBe(oracleKept.has(b.id));
          expect(entry.texts.get(b.id), `${label}: text ${b.id}`).toBe(oracleTexts.get(b.id));
        }
        const wantTranslated = expectedTranslated(oracleEnded, oracleKept, oracleTexts, entry.running);
        expect(translatedText(entry), `${label}: translatedText`).toBe(wantTranslated);

        const reqCount = sent.length;
        const prevMode = entry.mode;
        entry.setMode("translation");
        expect(copiedText(entry), `${label}: translation copy`).toBe(wantTranslated);
        expect(entry.copied(), `${label}: entry.copied translation`).toBe(wantTranslated);
        entry.setMode("bilingual");
        const wantBilingual = expectedBilingualCopy(oracleEnded, oracleKept, oracleTexts);
        expect(copiedText(entry), `${label}: bilingual copy`).toBe(wantBilingual);
        expect(entry.copied(), `${label}: entry.copied bilingual`).toBe(wantBilingual);
        entry.setMode(prevMode);
        expect(sent, `${label}: mode switch sends no requests`).toHaveLength(reqCount);
      };

      assertInvariants(`run${runIdx}-init`);
      let consecutiveNetFailures = 0;

      for (let step = 0; step < 12; step++) {
        const remaining = restartBlocks.filter((b) => !oracleEnded.has(b.id));
        if (!remaining.length) break;
        const roll = rand();
        const tag = `run${runIdx}-step${step}`;

        if (roll < 0.34) {
          // Emit a delta for an un-ended block and verify accumulation.
          const target = remaining[Math.floor(rand() * remaining.length)];
          const chunk = `r${taskSeq}s${step}_`;
          const poll = pendingPoll!;
          expect(poll, `${tag}: pending poll before delta`).not.toBeNull();
          pendingPoll = null;
          expect(pollReq).toEqual({ id: activeTaskId, after: activeCursor });
          activeCursor += 1;
          consecutiveNetFailures = 0;
          oracleTexts.set(target.id, (oracleTexts.get(target.id) ?? "") + chunk);
          poll.resolve({ id: activeTaskId, events: [{ type: "delta", id: target.id, text: chunk }], next: activeCursor });
          await flush();
          assertInvariants(`${tag}-delta`);
        } else if (roll < 0.56) {
          // End an un-ended block (either translated or kept verbatim).
          const target = remaining[Math.floor(rand() * remaining.length)];
          const isKept = rand() < 0.35;
          const finalText = `final_${runIdx}_${target.id}`;
          const poll = pendingPoll!;
          expect(poll, `${tag}: pending poll before end`).not.toBeNull();
          pendingPoll = null;
          expect(pollReq).toEqual({ id: activeTaskId, after: activeCursor });
          activeCursor += 1;
          consecutiveNetFailures = 0;
          oracleEnded.add(target.id);
          if (isKept) {
            oracleKept.add(target.id);
            oracleTexts.delete(target.id);
          } else {
            oracleKept.delete(target.id);
            oracleTexts.set(target.id, finalText);
          }
          poll.resolve({
            id: activeTaskId,
            events: [isKept ? { type: "end", id: target.id, kept: true } : { type: "end", id: target.id, text: finalText }],
            next: activeCursor,
          });
          await flush();
          assertInvariants(`${tag}-end`);
        } else if (roll < 0.72 && consecutiveNetFailures < 3) {
          // Transient network failure: must keep partial text and resume with exact same task id and cursor.
          const beforeTaskId = activeTaskId;
          const beforeCursor = activeCursor;
          const startsBefore = sent.filter((s) => s.stream).length;
          const poll = pendingPoll!;
          expect(poll, `${tag}: pending poll before net drop`).not.toBeNull();
          pendingPoll = null;
          consecutiveNetFailures += 1;
          poll.reject(new TypeError("Failed to fetch"));
          await flush();
          assertInvariants(`${tag}-net-backoff`);
          await vi.advanceTimersByTimeAsync(300 * consecutiveNetFailures);
          await flush();
          expect(sent.filter((s) => s.stream)).toHaveLength(startsBefore);
          expect(pollReq).toEqual({ id: beforeTaskId, after: beforeCursor });
          assertInvariants(`${tag}-net-resumed`);
        } else if (roll < 0.88) {
          // 404 translation_gone: first one restarts cleanly without stale partials; second one fails cleanly.
          const prevTaskId = activeTaskId;
          const startsBefore = sent.filter((s) => s.stream).length;
          const poll = pendingPoll!;
          expect(poll, `${tag}: pending poll before translation_gone`).not.toBeNull();
          pendingPoll = null;
          consecutiveNetFailures = 0;
          dropOraclePartial();
          poll.reject(goneError());
          await flush();
          if (goneInCycle === 0) {
            goneInCycle = 1;
            expect(sent.filter((s) => s.stream)).toHaveLength(startsBefore + 1);
            expect(activeTaskId).not.toBe(prevTaskId);
            expect(entry.phase).toBe("streaming");
            expect(pollReq).toEqual({ id: activeTaskId, after: 1 });
            assertInvariants(`${tag}-gone-restarted`);
          } else {
            expect(sent.filter((s) => s.stream)).toHaveLength(startsBefore);
            expect(entry.phase).toBe("failed");
            assertInvariants(`${tag}-gone-capped`);
            // Explicit show() resets the restart cycle cleanly.
            goneInCycle = 0;
            entry.show();
            await flush();
            expect(entry.phase).toBe("streaming");
            assertInvariants(`${tag}-gone-reshow`);
          }
        } else {
          // Manual hide then show: cancels hub task, drops partial text, preserves ended and kept blocks.
          const prevTaskId = activeTaskId;
          pendingPoll = null;
          consecutiveNetFailures = 0;
          dropOraclePartial();
          entry.hide();
          expect(entry.phase).toBe("stopped");
          expect(sent.at(-1)).toEqual({ id: prevTaskId, cancel: true });
          assertInvariants(`${tag}-hidden`);
          goneInCycle = 0;
          entry.show();
          await flush();
          expect(entry.phase).toBe("streaming");
          assertInvariants(`${tag}-reshown`);
        }
      }

      // Finish remaining blocks and verify done state.
      const finalEvents: Record<string, unknown>[] = [];
      for (const b of restartBlocks) {
        if (!oracleEnded.has(b.id)) {
          const text = `done_${runIdx}_${b.id}`;
          oracleEnded.add(b.id);
          oracleKept.delete(b.id);
          oracleTexts.set(b.id, text);
          finalEvents.push({ type: "end", id: b.id, text });
        }
      }
      finalEvents.push({ type: "done" });
      const finalPoll = pendingPoll!;
      expect(finalPoll, `run${runIdx}: final pending poll`).not.toBeNull();
      pendingPoll = null;
      activeCursor += finalEvents.length;
      finalPoll.resolve({ id: activeTaskId, events: finalEvents, next: activeCursor });
      await flush();
      expect(entry.phase).toBe("done");
      assertInvariants(`run${runIdx}-done`);
    }
  });
});
