// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { setPairedToken, setToken } from "../../lib/api";
import { writeAssistantSnapshot } from "../../lib/assistant-snapshot";
import { applyAssistantDictationConfig, getDictationConfig, trackDefaultAssistantRead } from "../../lib/dictation-config";
import { chooseManager, MANAGER_HEADER, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { getState, refreshAssistant, reset } from "../../lib/store";
import { editorText, type InlineDocument, type InlineSelection } from "../../lib/inline-mentions";
import { ComposerDictation, type DictationDraftBridge } from "./ComposerDictation";
import type { InlineMentionInputHandle } from "./InlineMentionInput";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const profile = {
  manager: "personal", machine_id: "hub", main: "main", conversations: [],
  dictation_transcription_mode: "hub", dictation_transcription_extension: "speech/live", dictation_transcription_ready: true,
} as const;
const ready = { mode: "hub", extension: "speech/live", ready: true, supported: true };
const empty = { mode: "auto", extension: "", ready: false, supported: false };
const device = { mode: "device", extension: "", ready: false, supported: true };
const draft = {
  key: "main", keyNow: { current: "main" }, docNow: { current: [] }, input: { current: null },
  canWrite: () => true, apply: () => {},
};
let root: Root;
let host: HTMLDivElement;
let extraEls: HTMLElement[] = [];
let reads: { header: string | null; reply: (value: unknown, status?: number) => void }[];
const headers = () => reads.map(read => read.header);
const flushWarmup = () => act(async () => { await vi.advanceTimersByTimeAsync(0); });

beforeEach(() => {
  vi.useFakeTimers();
  setPairedToken("test-pairing");
  reads = [];
  vi.stubGlobal("matchMedia", (query: string) => ({ matches: query === "(pointer: fine)" }));
  vi.stubGlobal("fetch", vi.fn((url: string, init?: RequestInit) => {
    if (!url.endsWith("/api/v1/assistant")) return Promise.reject(new Error(`Unexpected request: ${url}`));
    return new Promise<Response>(resolve => reads.push({
      header: new Headers(init?.headers).get(MANAGER_HEADER),
      reply: (value, status) => resolve(Response.json(value, { status })),
    }));
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  extraEls.forEach(el => el.remove());
  extraEls = [];
  resetManagerChoice();
  reset();
  setToken("");
  reads.forEach(read => read.reply(profile));
  await vi.advanceTimersByTimeAsync(0);
  localStorage.clear();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

function mountDictation() {
  act(() => root.render(<ComposerDictation className="" draft={draft} onActive={() => {}} />));
  return flushWarmup();
}

it.each(["before mounting", "after mounting"])("shares the default read that completes %s", async when => {
  const read = refreshAssistant();
  if (when === "before mounting") {
    reads[0].reply(profile);
    expect(await read).toBe(true);
  }

  await mountDictation();
  expect(headers()).toEqual([null]);
  if (when === "after mounting") {
    expect(getDictationConfig()).toEqual(empty);
    await act(async () => { reads[0].reply(profile); expect(await read).toBe(true); });
  }
  expect(getDictationConfig()).toEqual(ready);
  await act(async () => setRosterDefault(profile.manager));
  await flushWarmup();
  expect(headers()).toEqual([null]);
  expect(getDictationConfig()).toEqual(ready);
});

it("shares the in-flight read when the roster first names its default", async () => {
  const read = refreshAssistant();
  await mountDictation();
  expect(getState().assistant).toBeNull();

  await act(async () => setRosterDefault(profile.manager));
  await flushWarmup();
  expect(headers()).toEqual([null]);
  expect(getDictationConfig()).toEqual(empty);

  await act(async () => {
    reads[0].reply(profile);
    expect(await read).toBe(true);
  });
  await flushWarmup();
  expect(getState().assistant?.manager).toBe(profile.manager);
  expect(getDictationConfig()).toEqual(ready);
  expect(headers()).toEqual([null]);
});

it("waits for fresh dictation data when the composer mounts on a restored default page", async () => {
  setRosterDefault(profile.manager);
  writeAssistantSnapshot("", profile.manager, { ...profile, conversations: [] });

  await mountDictation();
  expect(headers()).toEqual([]);
  const read = refreshAssistant();
  expect(getState().assistant?.main).toBe(profile.main);
  expect(getDictationConfig()).toEqual(empty);
  await act(async () => {
    reads[0].reply({ ...profile, dictation_transcription_ready: false });
    await read;
  });
  expect(headers()).toEqual([null]);
  expect(getDictationConfig()).toEqual({ ...ready, ready: false });
});

it("reads the default without a manager header while another manager is selected", async () => {
  setRosterDefault(profile.manager);
  chooseManager("work");
  await mountDictation();
  expect(headers()).toEqual(["work", null]);

  await act(async () => { reads[1].reply(profile); });
  expect(getDictationConfig()).toEqual(ready);
  await act(async () => {
    reads[0].reply({ ...profile, manager: "work", main: "work-main", dictation_transcription_mode: "device" });
  });
  expect(getState().assistant?.main).toBe("work-main");
  expect(getDictationConfig()).toEqual(ready);
  expect(headers()).toEqual(["work", null]);
});

it("waits for a pending default read before falling back after a page switch", async () => {
  setRosterDefault(profile.manager);
  const read = refreshAssistant();
  await mountDictation();
  await act(async () => chooseManager("work"));
  await flushWarmup();
  expect(headers()).toEqual([null, "work"]);

  await act(async () => {
    reads[0].reply(profile);
    expect(await read).toBe(false);
  });
  expect(headers()).toEqual([null, "work", null]);
  expect(getDictationConfig()).toEqual(empty);
  await act(async () => { reads[2].reply(profile); });
  expect(getDictationConfig()).toEqual(ready);
});

it("clears the config on re-pairing and ignores the previous credential's response", async () => {
  setRosterDefault(profile.manager);
  const first = refreshAssistant();
  reads[0].reply(profile);
  await first;
  expect(getDictationConfig()).toEqual(ready);

  const old = refreshAssistant();
  await mountDictation();
  await act(async () => setPairedToken("test-pairing"));
  expect(getDictationConfig()).toEqual(empty);
  await act(async () => {
    reads[1].reply(profile);
    expect(await old).toBe(false);
  });
  expect(getDictationConfig()).toEqual(empty);
  expect(headers()).toEqual([null, null]);
});

it("waits for the replacement when a no-header answer names the wrong default", async () => {
  setRosterDefault(profile.manager);
  const read = refreshAssistant();
  await mountDictation();
  await act(async () => {
    reads[0].reply({ ...profile, manager: "previous-default", dictation_transcription_mode: "device" });
    expect(await read).toBe(false);
  });
  expect(headers()).toEqual([null, null]);
  expect(getDictationConfig()).toEqual(empty);
  await act(async () => { reads[1].reply(profile); });
  expect(getDictationConfig()).toEqual(ready);
  expect(headers()).toEqual([null, null]);
});

it.each(["before the read", "during the read", "after the failure"])("recovers from a failed default store read when the composer warms %s", async when => {
  setRosterDefault(profile.manager);
  if (when === "before the read") await mountDictation();
  const read = refreshAssistant();
  if (when === "during the read") await mountDictation();
  expect(headers()).toEqual([null]);

  await act(async () => {
    reads[0].reply({ error: "assistant unavailable" }, 404);
    await expect(read).rejects.toThrow("assistant unavailable");
  });
  if (when === "after the failure") await mountDictation();
  expect(headers()).toEqual([null, null]);
  expect(getDictationConfig()).toEqual(empty);

  await act(async () => { reads[1].reply(profile); });
  await flushWarmup();
  expect(getDictationConfig()).toEqual(ready);
  expect(headers()).toEqual([null, null]);
});

it("warms the new default after the roster changes on another manager's page", async () => {
  setRosterDefault("previous-default");
  chooseManager("work");
  await mountDictation();
  await act(async () => setRosterDefault(profile.manager));
  await flushWarmup();
  expect(headers()).toEqual(["work", null, null]);

  await act(async () => { reads[1].reply({ ...profile, manager: "previous-default" }); });
  expect(getDictationConfig()).toEqual(empty);
  await act(async () => { reads[2].reply(profile); });
  applyAssistantDictationConfig({ manager: "previous-default", dictation_transcription_mode: "device" });
  expect(getDictationConfig()).toEqual(ready);
});

it("keeps an applied settings change when an older store read answers", async () => {
  const read = refreshAssistant();
  applyAssistantDictationConfig({ dictation_transcription_mode: "device" });
  reads[0].reply(profile);
  expect(await read).toBe(true);
  expect(getDictationConfig()).toEqual(device);
});

it.each([
  { manager: profile.manager, applied: false, expected: ready },
  { manager: "previous-default", applied: false, expected: empty },
  { manager: profile.manager, applied: true, expected: device },
])("validates a store callback across a default change (manager: $manager, applied: $applied)", async ({ manager, applied, expected }) => {
  setRosterDefault("previous-default");
  // Drive the callback directly to cover a default change where the store keeps its original request.
  let reply!: (manager: string) => void;
  const read = trackDefaultAssistantRead(accept => new Promise<void>(resolve => {
    reply = manager => { accept({ ...profile, manager }); resolve(); };
  }));
  setRosterDefault(profile.manager);
  if (applied) applyAssistantDictationConfig({ manager: profile.manager, dictation_transcription_mode: "device" });
  reply(manager);
  await read;
  expect(getDictationConfig()).toEqual(expected);
});

class FakeSpeechRecognition {
  static instances: FakeSpeechRecognition[] = [];
  lang = "";
  continuous = false;
  interimResults = false;
  onstart: (() => void) | null = null;
  onend: (() => void) | null = null;
  onresult: ((event: { results: SpeechRecognitionResultList }) => void) | null = null;
  onerror: ((event: { error: string }) => void) | null = null;
  onspeechstart: (() => void) | null = null;
  onspeechend: (() => void) | null = null;
  constructor() { FakeSpeechRecognition.instances.push(this); }
  start() { this.onstart?.(); }
  stop() { this.onend?.(); }
  abort() {}
  emit(transcript: string, isFinal = false) {
    const results = transcript ? [{ isFinal, 0: { transcript } }] : [];
    this.onresult?.({ results: results as unknown as SpeechRecognitionResultList });
  }
}

async function startLiveDictation(initialDoc: InlineDocument, initialSelection?: InlineSelection) {
  FakeSpeechRecognition.instances = [];
  vi.stubGlobal("isSecureContext", true);
  vi.stubGlobal("SpeechRecognition", FakeSpeechRecognition);

  const inputEl = document.createElement("div");
  inputEl.tabIndex = 0;
  document.body.append(inputEl);
  extraEls.push(inputEl);

  let currentSelection: InlineSelection = initialSelection ?? [editorText(initialDoc).length, editorText(initialDoc).length];
  let writable = true;
  const applied: InlineDocument[] = [];
  const docNow = { current: initialDoc };
  const keyNow = { current: "main" };
  const inputHandle: InlineMentionInputHandle = {
    element: inputEl,
    focus: vi.fn(() => { inputEl.focus(); }),
    blur: vi.fn(() => { inputEl.blur(); }),
    selection: () => currentSelection,
    setSelectionRange: vi.fn((start: number, end: number) => { currentSelection = [start, end]; }),
    replaceRange: vi.fn(),
  };
  if (initialSelection) inputEl.focus();

  const liveDraft: DictationDraftBridge = {
    key: "main",
    keyNow,
    docNow,
    input: { current: inputHandle },
    canWrite: () => writable,
    apply: (next) => {
      docNow.current = next;
      applied.push(next);
    },
  };

  act(() => root.render(<ComposerDictation className="" draft={liveDraft} onActive={() => {}} />));
  const mic = host.querySelector<HTMLButtonElement>("button[data-dictation-control]");
  expect(mic).not.toBeNull();
  await act(async () => {
    mic!.click();
    await import("./DictationBar");
    await Promise.resolve();
  });
  await act(async () => {
    await vi.advanceTimersByTimeAsync(20);
  });

  const rec = FakeSpeechRecognition.instances.at(-1);
  expect(rec).toBeDefined();

  const emit = async (transcript: string, isFinal = false) => {
    await act(async () => {
      rec!.emit(transcript, isFinal);
      await vi.advanceTimersByTimeAsync(20);
    });
  };
  const stop = async () => {
    const buttons = host.querySelectorAll<HTMLButtonElement>("[data-dictation-strip] button");
    expect(buttons.length).toBe(2);
    await act(async () => {
      buttons[1].click();
      await vi.advanceTimersByTimeAsync(20);
    });
  };
  const cancel = async () => {
    const buttons = host.querySelectorAll<HTMLButtonElement>("[data-dictation-strip] button");
    expect(buttons.length).toBe(2);
    await act(async () => {
      buttons[0].click();
      await vi.advanceTimersByTimeAsync(20);
    });
  };

  return {
    docNow,
    keyNow,
    applied,
    inputHandle,
    getSelection: () => currentSelection,
    setWritable: (value: boolean) => { writable = value; },
    setExternalDoc: (next: InlineDocument) => { docNow.current = next; },
    emit,
    stop,
    cancel,
  };
}

it("preserves concurrently prepended draft content across streaming updates and completion", async () => {
  const ctx = await startLiveDictation(["hello"]);
  await ctx.emit("world", false);
  expect(ctx.docNow.current).toEqual(["hello world"]);

  // Simulate failed message recovery prepending text while dictation is active.
  ctx.setExternalDoc(["Recovered failed message\nhello world"]);

  await ctx.emit("world wide", false);
  expect(ctx.docNow.current).toEqual(["Recovered failed message\nhello world wide"]);

  await ctx.emit("world wide web", true);
  expect(ctx.docNow.current).toEqual(["Recovered failed message\nhello world wide web"]);

  await ctx.stop();
  expect(ctx.docNow.current).toEqual(["Recovered failed message\nhello world wide web"]);
  expect(ctx.getSelection()).toEqual([45, 45]);

  // Simultaneous prepend and append before next recognition update, plus prepend right before stop.
  const both = await startLiveDictation(["hello"]);
  await both.emit("world", false);
  both.setExternalDoc(["PRE\nhello world\nPOST"]);
  await both.emit("world wide", false);
  expect(both.docNow.current).toEqual(["PRE\nhello world wide\nPOST"]);
  both.setExternalDoc(["TOP\nPRE\nhello world wide\nPOST"]);
  await both.stop();
  expect(both.docNow.current).toEqual(["TOP\nPRE\nhello world wide\nPOST"]);
  expect(both.getSelection()).toEqual([24, 24]);
});

it("preserves concurrently appended draft content across streaming updates and completion", async () => {
  const ctx = await startLiveDictation(["hello"]);
  await ctx.emit("world", false);
  expect(ctx.docNow.current).toEqual(["hello world"]);

  // Simulate queued message recall or link text appended after the current draft.
  ctx.setExternalDoc(["hello world\nQueued follow-up"]);

  await ctx.emit("world wide", true);
  expect(ctx.docNow.current).toEqual(["hello world wide\nQueued follow-up"]);

  await ctx.stop();
  expect(ctx.docNow.current).toEqual(["hello world wide\nQueued follow-up"]);
  expect(ctx.getSelection()).toEqual([16, 16]);
});

it("removes only the dictated span on cancel while preserving prepended and appended concurrent edits", async () => {
  const prepend = await startLiveDictation(["hello"]);
  await prepend.emit("world", false);
  prepend.setExternalDoc(["Recovered\nhello world"]);
  await prepend.cancel();
  expect(prepend.docNow.current).toEqual(["Recovered\nhello"]);
  expect(prepend.getSelection()).toEqual([15, 15]);

  const append = await startLiveDictation(["hello"]);
  await append.emit("world", false);
  append.setExternalDoc(["hello world\nQueued"]);
  await append.cancel();
  expect(append.docNow.current).toEqual(["hello\nQueued"]);
  expect(append.getSelection()).toEqual([5, 5]);
});

it("preserves a concurrent draft arriving on an empty composer before the first recognition result", async () => {
  const ctx = await startLiveDictation([]);
  ctx.setExternalDoc(["Recovered failed draft"]);

  await ctx.emit("notes", false);
  expect(ctx.docNow.current).toEqual(["Recovered failed draft notes"]);

  await ctx.emit("notes ready", true);
  expect(ctx.docNow.current).toEqual(["Recovered failed draft notes ready"]);

  await ctx.cancel();
  expect(ctx.docNow.current).toEqual(["Recovered failed draft"]);
});

it("restores a mid-draft selection at its relocated offset after a concurrent prepend", async () => {
  const ctx = await startLiveDictation(["foo bar baz"], [4, 7]);
  await ctx.emit("qux", false);
  expect(ctx.docNow.current).toEqual(["foo qux baz"]);

  ctx.setExternalDoc(["PRE\nfoo qux baz"]);
  await ctx.emit("quux", false);
  expect(ctx.docNow.current).toEqual(["PRE\nfoo quux baz"]);

  await ctx.cancel();
  expect(ctx.docNow.current).toEqual(["PRE\nfoo bar baz"]);
  expect(ctx.getSelection()).toEqual([8, 11]);
});

it("handles empty interim transcript without overwriting concurrent prepended content", async () => {
  const ctx = await startLiveDictation(["hello"]);
  await ctx.emit("world", false);
  ctx.setExternalDoc(["PRE\nhello world"]);

  await ctx.emit("", false);
  expect(ctx.docNow.current).toEqual(["PRE\nhello"]);

  await ctx.emit("again", true);
  expect(ctx.docNow.current).toEqual(["PRE\nhello again"]);
});

it("does not resurrect the old draft when cleared externally before cancel or next update", async () => {
  const cancelCase = await startLiveDictation(["hello"]);
  await cancelCase.emit("world", false);
  cancelCase.setExternalDoc([]);
  const beforeCancelCount = cancelCase.applied.length;

  await cancelCase.cancel();
  expect(cancelCase.docNow.current).toEqual([]);
  expect(cancelCase.applied.length).toBe(beforeCancelCount);

  const continueCase = await startLiveDictation(["hello"]);
  await continueCase.emit("world", false);
  continueCase.setExternalDoc([]);

  await continueCase.emit("fresh", false);
  expect(continueCase.docNow.current).toEqual(["fresh"]);
  await continueCase.emit("fresh start", true);
  expect(continueCase.docNow.current).toEqual(["fresh start"]);
  await continueCase.cancel();
  expect(continueCase.docNow.current).toEqual([]);
});

it("degrades safely when an external edit overwrites the dictated span itself", async () => {
  const cancelRewrite = await startLiveDictation(["hello"]);
  await cancelRewrite.emit("world", false);
  cancelRewrite.setExternalDoc(["manual edit"]);
  await cancelRewrite.cancel();
  expect(cancelRewrite.docNow.current).toEqual(["manual edit"]);

  const continueRewrite = await startLiveDictation(["hello"]);
  await continueRewrite.emit("world", false);
  continueRewrite.setExternalDoc(["manual edit"]);
  await continueRewrite.emit("extra", false);
  expect(continueRewrite.docNow.current).toEqual(["manual edit extra"]);
  await continueRewrite.cancel();
  expect(continueRewrite.docNow.current).toEqual(["manual edit"]);

  // Single-letter dictated text must not match inside an unrelated external word on cancel.
  const shortWord = await startLiveDictation([]);
  await shortWord.emit("a", false);
  shortWord.setExternalDoc(["bar"]);
  await shortWord.cancel();
  expect(shortWord.docNow.current).toEqual(["bar"]);
});

it("keeps ordinary empty-draft, middle-caret, inline-mention, and unwritable-cancel behaviors intact", async () => {
  const emptyStart = await startLiveDictation([]);
  await emptyStart.emit("hel", false);
  expect(emptyStart.docNow.current).toEqual(["hel"]);
  await emptyStart.emit("hello world", true);
  await emptyStart.stop();
  expect(emptyStart.docNow.current).toEqual(["hello world"]);
  expect(emptyStart.getSelection()).toEqual([11, 11]);

  const middleCaret = await startLiveDictation(["foobar"], [3, 3]);
  await middleCaret.emit("baz", false);
  expect(middleCaret.docNow.current).toEqual(["foo baz bar"]);
  expect(middleCaret.getSelection()).toEqual([7, 7]);
  await middleCaret.cancel();
  expect(middleCaret.docNow.current).toEqual(["foobar"]);
  expect(middleCaret.getSelection()).toEqual([3, 3]);

  const refA = { id: "r1", kind: "file" as const, title: "a.ts", url: "file:///a.ts", text: "a.ts" };
  const refB = { id: "r2", kind: "file" as const, title: "b.ts", url: "file:///b.ts", text: "b.ts" };
  const mentionCtx = await startLiveDictation(["check ", refA, " now"]);
  await mentionCtx.emit("please", false);
  mentionCtx.setExternalDoc([refB, "\ncheck ", refA, " now please"]);
  await mentionCtx.emit("please today", false);
  expect(mentionCtx.docNow.current).toEqual([refB, "\ncheck ", refA, " now please today"]);
  await mentionCtx.cancel();
  expect(mentionCtx.docNow.current).toEqual([refB, "\ncheck ", refA, " now"]);

  const unwritable = await startLiveDictation(["hello"]);
  await unwritable.emit("world", false);
  unwritable.keyNow.current = "other-conversation";
  unwritable.setWritable(false);
  unwritable.setExternalDoc(["other draft"]);
  const writesBefore = unwritable.applied.length;
  await unwritable.cancel();
  expect(unwritable.applied.length).toBe(writesBefore);
  expect(unwritable.docNow.current).toEqual(["other draft"]);
});

it("treats duplicate whole-document append as ambiguous and preserves user-appended text on update and cancel", async () => {
  const cancelCtx = await startLiveDictation([]);
  await cancelCtx.emit("好的", false);
  expect(cancelCtx.docNow.current).toEqual(["好的"]);
  cancelCtx.setExternalDoc(["好的\n好的"]);

  const writesBeforeCancel = cancelCtx.applied.length;
  await cancelCtx.cancel();
  expect(cancelCtx.docNow.current).toEqual(["好的\n好的"]);
  expect(cancelCtx.applied.length).toBe(writesBeforeCancel);

  const continueCtx = await startLiveDictation([]);
  await continueCtx.emit("好的", false);
  continueCtx.setExternalDoc(["好的\n好的"]);

  await continueCtx.emit("好的谢谢", false);
  expect(continueCtx.docNow.current).toEqual(["好的\n好的好的谢谢"]);
  await continueCtx.emit("好的谢谢大家", true);
  expect(continueCtx.docNow.current).toEqual(["好的\n好的好的谢谢大家"]);

  await continueCtx.cancel();
  expect(continueCtx.docNow.current).toEqual(["好的\n好的"]);
});

it("protects non-ASCII single-character boundaries when external text rewrites the dictated word", async () => {
  const rewritePrefix = await startLiveDictation([]);
  await rewritePrefix.emit("的", false);
  expect(rewritePrefix.docNow.current).toEqual(["的"]);
  rewritePrefix.setExternalDoc(["好的"]);

  const writesBefore = rewritePrefix.applied.length;
  await rewritePrefix.cancel();
  expect(rewritePrefix.docNow.current).toEqual(["好的"]);
  expect(rewritePrefix.applied.length).toBe(writesBefore);

  const rewriteSuffix = await startLiveDictation([]);
  await rewriteSuffix.emit("的", false);
  rewriteSuffix.setExternalDoc(["的吧"]);
  await rewriteSuffix.cancel();
  expect(rewriteSuffix.docNow.current).toEqual(["的吧"]);

  // Clean non-letter separator (newline) still relocates CJK dictation accurately.
  const cleanPrepend = await startLiveDictation([]);
  await cleanPrepend.emit("的", false);
  cleanPrepend.setExternalDoc(["失败消息\n的"]);
  await cleanPrepend.cancel();
  expect(cleanPrepend.docNow.current).toEqual(["失败消息\n"]);
});

it("blocks dictation writes and focus after switching conversations or unmounting even while canWrite stays true", async () => {
  const switched = await startLiveDictation(["hello"]);
  await switched.emit("world", false);
  expect(switched.docNow.current).toEqual(["hello world"]);

  // Conversation key changed while canWrite() still reports true: late updates/cancel must not touch the other draft.
  switched.keyNow.current = "other-conversation";
  switched.setExternalDoc(["other draft"]);
  const writesBeforeSwitch = switched.applied.length;
  vi.mocked(switched.inputHandle.focus).mockClear();
  vi.mocked(switched.inputHandle.setSelectionRange).mockClear();

  await switched.emit("world wide", false);
  expect(switched.applied.length).toBe(writesBeforeSwitch);
  expect(switched.docNow.current).toEqual(["other draft"]);

  await switched.cancel();
  expect(switched.applied.length).toBe(writesBeforeSwitch);
  expect(switched.docNow.current).toEqual(["other draft"]);
  expect(switched.inputHandle.focus).not.toHaveBeenCalled();
  expect(switched.inputHandle.setSelectionRange).not.toHaveBeenCalled();

  // Unmounting on conversation switch while canWrite() remains true disposes the recognizer and blocks late callbacks.
  const unmounted = await startLiveDictation(["alpha"]);
  await unmounted.emit("beta", false);
  const rec = FakeSpeechRecognition.instances.at(-1)!;
  unmounted.keyNow.current = "next-conversation";
  unmounted.setExternalDoc(["next draft"]);
  const writesBeforeUnmount = unmounted.applied.length;
  vi.mocked(unmounted.inputHandle.focus).mockClear();
  vi.mocked(unmounted.inputHandle.setSelectionRange).mockClear();

  act(() => root.render(null));
  await act(async () => {
    rec.emit("late transcript", true);
    rec.onend?.();
    await vi.advanceTimersByTimeAsync(50);
  });
  expect(unmounted.applied.length).toBe(writesBeforeUnmount);
  expect(unmounted.docNow.current).toEqual(["next draft"]);
  expect(unmounted.inputHandle.focus).not.toHaveBeenCalled();
  expect(unmounted.inputHandle.setSelectionRange).not.toHaveBeenCalled();
});

it("rejects ambiguous suffix and prefix matches when concurrent edits duplicate an empty-draft dictation", async () => {
  const suffixCancel = await startLiveDictation([]);
  await suffixCancel.emit("hello", false);
  expect(suffixCancel.docNow.current).toEqual(["hello"]);
  suffixCancel.setExternalDoc(["prefix\nhello\nhello"]);
  const suffixWritesBeforeCancel = suffixCancel.applied.length;

  await suffixCancel.cancel();
  expect(suffixCancel.docNow.current).toEqual(["prefix\nhello\nhello"]);
  expect(suffixCancel.applied.length).toBe(suffixWritesBeforeCancel);

  const suffixContinue = await startLiveDictation([]);
  await suffixContinue.emit("hello", false);
  suffixContinue.setExternalDoc(["prefix\nhello\nhello"]);
  await suffixContinue.emit("hello world", false);
  expect(suffixContinue.docNow.current).toEqual(["prefix\nhello\nhello hello world"]);
  await suffixContinue.cancel();
  expect(suffixContinue.docNow.current).toEqual(["prefix\nhello\nhello"]);

  const prefixCancel = await startLiveDictation([]);
  await prefixCancel.emit("hello", false);
  prefixCancel.setExternalDoc(["hello\nhello\nsuffix"]);
  const prefixWritesBeforeCancel = prefixCancel.applied.length;

  await prefixCancel.cancel();
  expect(prefixCancel.docNow.current).toEqual(["hello\nhello\nsuffix"]);
  expect(prefixCancel.applied.length).toBe(prefixWritesBeforeCancel);

  const prefixContinue = await startLiveDictation([]);
  await prefixContinue.emit("hello", false);
  prefixContinue.setExternalDoc(["hello\nhello\nsuffix"]);
  await prefixContinue.emit("hello world", false);
  expect(prefixContinue.docNow.current).toEqual(["hello\nhello\nsuffix hello world"]);
  await prefixContinue.cancel();
  expect(prefixContinue.docNow.current).toEqual(["hello\nhello\nsuffix"]);
});

it("rejects ambiguous multiple matches with non-empty surrounding context and partial fallbacks", async () => {
  const beforeSuffixDup = await startLiveDictation(["A "]);
  await beforeSuffixDup.emit("hello", false);
  expect(beforeSuffixDup.docNow.current).toEqual(["A hello"]);
  beforeSuffixDup.setExternalDoc(["prefix\nA hello\nA hello"]);
  const beforeSuffixWrites = beforeSuffixDup.applied.length;
  await beforeSuffixDup.cancel();
  expect(beforeSuffixDup.docNow.current).toEqual(["prefix\nA hello\nA hello"]);
  expect(beforeSuffixDup.applied.length).toBe(beforeSuffixWrites);

  const beforePrefixDup = await startLiveDictation(["A "]);
  await beforePrefixDup.emit("hello", false);
  beforePrefixDup.setExternalDoc(["A hello\nA hello\nsuffix"]);
  const beforePrefixWrites = beforePrefixDup.applied.length;
  await beforePrefixDup.cancel();
  expect(beforePrefixDup.docNow.current).toEqual(["A hello\nA hello\nsuffix"]);
  expect(beforePrefixDup.applied.length).toBe(beforePrefixWrites);

  const afterSuffixDup = await startLiveDictation([" B"], [0, 0]);
  await afterSuffixDup.emit("hello", false);
  expect(afterSuffixDup.docNow.current).toEqual(["hello B"]);
  afterSuffixDup.setExternalDoc(["prefix\nhello B\nhello B"]);
  const afterSuffixWrites = afterSuffixDup.applied.length;
  await afterSuffixDup.cancel();
  expect(afterSuffixDup.docNow.current).toEqual(["prefix\nhello B\nhello B"]);
  expect(afterSuffixDup.applied.length).toBe(afterSuffixWrites);

  const afterPrefixDup = await startLiveDictation([" B"], [0, 0]);
  await afterPrefixDup.emit("hello", false);
  afterPrefixDup.setExternalDoc(["hello B\nhello B\nsuffix"]);
  const afterPrefixWrites = afterPrefixDup.applied.length;
  await afterPrefixDup.cancel();
  expect(afterPrefixDup.docNow.current).toEqual(["hello B\nhello B\nsuffix"]);
  expect(afterPrefixDup.applied.length).toBe(afterPrefixWrites);

  const fallbackSuffixDup = await startLiveDictation(["A "]);
  await fallbackSuffixDup.emit("hello", false);
  fallbackSuffixDup.setExternalDoc(["B hello\nhello"]);
  const fallbackSuffixWrites = fallbackSuffixDup.applied.length;
  await fallbackSuffixDup.cancel();
  expect(fallbackSuffixDup.docNow.current).toEqual(["B hello\nhello"]);
  expect(fallbackSuffixDup.applied.length).toBe(fallbackSuffixWrites);

  const fallbackSuffixDirtyEnd = await startLiveDictation(["A "]);
  await fallbackSuffixDirtyEnd.emit("hello", false);
  fallbackSuffixDirtyEnd.setExternalDoc(["hello\nBhello"]);
  const fallbackDirtyWrites = fallbackSuffixDirtyEnd.applied.length;
  await fallbackSuffixDirtyEnd.cancel();
  expect(fallbackSuffixDirtyEnd.docNow.current).toEqual(["hello\nBhello"]);
  expect(fallbackSuffixDirtyEnd.applied.length).toBe(fallbackDirtyWrites);

  const fallbackPrefixDup = await startLiveDictation([" B"], [0, 0]);
  await fallbackPrefixDup.emit("hello", false);
  fallbackPrefixDup.setExternalDoc(["hello\nhello C"]);
  const fallbackPrefixWrites = fallbackPrefixDup.applied.length;
  await fallbackPrefixDup.cancel();
  expect(fallbackPrefixDup.docNow.current).toEqual(["hello\nhello C"]);
  expect(fallbackPrefixDup.applied.length).toBe(fallbackPrefixWrites);
});

it("keeps unique clean prepend, append, and partial-context relocations working", async () => {
  const singlePrepend = await startLiveDictation([]);
  await singlePrepend.emit("hello", false);
  singlePrepend.setExternalDoc(["failed\nhello"]);
  await singlePrepend.cancel();
  expect(singlePrepend.docNow.current).toEqual(["failed\n"]);

  const singleAppend = await startLiveDictation([]);
  await singleAppend.emit("hello", false);
  singleAppend.setExternalDoc(["hello\nqueued"]);
  await singleAppend.cancel();
  expect(singleAppend.docNow.current).toEqual(["\nqueued"]);

  const nonCleanPlusUnique = await startLiveDictation([]);
  await nonCleanPlusUnique.emit("a", false);
  nonCleanPlusUnique.setExternalDoc(["apple\na"]);
  await nonCleanPlusUnique.cancel();
  expect(nonCleanPlusUnique.docNow.current).toEqual(["apple\n"]);
  expect(nonCleanPlusUnique.getSelection()).toEqual([6, 6]);

  const internalDirtyPlusUnique = await startLiveDictation([]);
  await internalDirtyPlusUnique.emit("a", false);
  internalDirtyPlusUnique.setExternalDoc(["banana\na"]);
  await internalDirtyPlusUnique.cancel();
  expect(internalDirtyPlusUnique.docNow.current).toEqual(["banana\n"]);

  const uniqueSuffixFallback = await startLiveDictation(["A "]);
  await uniqueSuffixFallback.emit("hello", false);
  uniqueSuffixFallback.setExternalDoc(["B hello"]);
  await uniqueSuffixFallback.cancel();
  expect(uniqueSuffixFallback.docNow.current).toEqual(["B "]);
});

it("preserves clean whole-document relocation when the opposite anchor has a dirty word boundary", async () => {
  // Prepending a word starting with the dictated character leaves only the trailing match cleanly bounded.
  const dirtyPrefixContinue = await startLiveDictation([]);
  await dirtyPrefixContinue.emit("a", false);
  dirtyPrefixContinue.setExternalDoc(["apple\na"]);
  await dirtyPrefixContinue.emit("a lot", false);
  expect(dirtyPrefixContinue.docNow.current).toEqual(["apple\na lot"]);
  await dirtyPrefixContinue.cancel();
  expect(dirtyPrefixContinue.docNow.current).toEqual(["apple\n"]);

  // Symmetric: appending a word starting with the dictated character leaves only the leading match cleanly bounded.
  const dirtySuffixCancel = await startLiveDictation([]);
  await dirtySuffixCancel.emit("a", false);
  dirtySuffixCancel.setExternalDoc(["a\napple"]);
  await dirtySuffixCancel.cancel();
  expect(dirtySuffixCancel.docNow.current).toEqual(["\napple"]);
  expect(dirtySuffixCancel.getSelection()).toEqual([0, 0]);

  const dirtySuffixContinue = await startLiveDictation([]);
  await dirtySuffixContinue.emit("a", false);
  dirtySuffixContinue.setExternalDoc(["a\napple"]);
  await dirtySuffixContinue.emit("a lot", false);
  expect(dirtySuffixContinue.docNow.current).toEqual(["a lot\napple"]);
  await dirtySuffixContinue.cancel();
  expect(dirtySuffixContinue.docNow.current).toEqual(["\napple"]);

  // Multi-word document with non-empty prefix context and a dirty-right leading anchor.
  const contextDirtyPrefix = await startLiveDictation(["A "]);
  await contextDirtyPrefix.emit("hello", false);
  contextDirtyPrefix.setExternalDoc(["A hellox\nA hello"]);
  await contextDirtyPrefix.emit("hello world", false);
  expect(contextDirtyPrefix.docNow.current).toEqual(["A hellox\nA hello world"]);
  await contextDirtyPrefix.cancel();
  expect(contextDirtyPrefix.docNow.current).toEqual(["A hellox\nA "]);
  expect(contextDirtyPrefix.getSelection()).toEqual([11, 11]);

  // Symmetric multi-word document with non-empty suffix context and a dirty-left trailing anchor.
  const contextDirtySuffix = await startLiveDictation([" A"], [0, 0]);
  await contextDirtySuffix.emit("hello", false);
  contextDirtySuffix.setExternalDoc(["hello A\nxhello A"]);
  await contextDirtySuffix.cancel();
  expect(contextDirtySuffix.docNow.current).toEqual([" A\nxhello A"]);

  // Single-side glued edit still relocates via the relaxed whole-document match when not dual-anchored.
  const gluedPrefixEdit = await startLiveDictation(["foo "]);
  await gluedPrefixEdit.emit("hello", false);
  gluedPrefixEdit.setExternalDoc(["barfoo hello"]);
  await gluedPrefixEdit.cancel();
  expect(gluedPrefixEdit.docNow.current).toEqual(["barfoo "]);

  const gluedMidDocEdit = await startLiveDictation(["foo bar baz"], [4, 7]);
  await gluedMidDocEdit.emit("qux", false);
  gluedMidDocEdit.setExternalDoc(["xfoo qux baz\ntail"]);
  await gluedMidDocEdit.cancel();
  expect(gluedMidDocEdit.docNow.current).toEqual(["xfoo bar baz\ntail"]);

  const gluedSuffixEdit = await startLiveDictation([" foo"], [0, 0]);
  await gluedSuffixEdit.emit("hello", false);
  gluedSuffixEdit.setExternalDoc(["hello foobar"]);
  await gluedSuffixEdit.cancel();
  expect(gluedSuffixEdit.docNow.current).toEqual([" foobar"]);

  const gluedMidDocRightEdit = await startLiveDictation(["foo bar baz"], [4, 7]);
  await gluedMidDocRightEdit.emit("qux", false);
  gluedMidDocRightEdit.setExternalDoc(["head\nfoo qux bazx"]);
  await gluedMidDocRightEdit.cancel();
  expect(gluedMidDocRightEdit.docNow.current).toEqual(["head\nfoo bar bazx"]);
});

it("rejects mixed glued-and-clean whole-document duplicates before strict boundary matching", async () => {
  // Glued left-context copy plus a strictly clean copy must be treated as ambiguous.
  const gluedLeftCancel = await startLiveDictation(["A "]);
  await gluedLeftCancel.emit("hello", false);
  expect(gluedLeftCancel.docNow.current).toEqual(["A hello"]);
  gluedLeftCancel.setExternalDoc(["xA hello\nA hello"]);
  const gluedLeftWrites = gluedLeftCancel.applied.length;
  await gluedLeftCancel.cancel();
  expect(gluedLeftCancel.docNow.current).toEqual(["xA hello\nA hello"]);
  expect(gluedLeftCancel.applied.length).toBe(gluedLeftWrites);
  expect(gluedLeftCancel.getSelection()).toEqual([16, 16]);

  const gluedLeftContinue = await startLiveDictation(["A "]);
  await gluedLeftContinue.emit("hello", false);
  gluedLeftContinue.setExternalDoc(["xA hello\nA hello"]);
  await gluedLeftContinue.emit("hello world", false);
  expect(gluedLeftContinue.docNow.current).toEqual(["xA hello\nA hello hello world"]);
  await gluedLeftContinue.cancel();
  expect(gluedLeftContinue.docNow.current).toEqual(["xA hello\nA hello"]);

  // Reverse order: clean leading copy plus glued trailing copy.
  const gluedLeftReverse = await startLiveDictation(["A "]);
  await gluedLeftReverse.emit("hello", false);
  gluedLeftReverse.setExternalDoc(["A hello\nxA hello"]);
  const gluedLeftReverseWrites = gluedLeftReverse.applied.length;
  await gluedLeftReverse.cancel();
  expect(gluedLeftReverse.docNow.current).toEqual(["A hello\nxA hello"]);
  expect(gluedLeftReverse.applied.length).toBe(gluedLeftReverseWrites);
  expect(gluedLeftReverse.getSelection()).toEqual([16, 16]);

  // Symmetric right-context case: clean leading copy plus glued-right trailing copy.
  const gluedRightCancel = await startLiveDictation([" A"], [0, 0]);
  await gluedRightCancel.emit("hello", false);
  expect(gluedRightCancel.docNow.current).toEqual(["hello A"]);
  gluedRightCancel.setExternalDoc(["hello A\nhello Ax"]);
  const gluedRightWrites = gluedRightCancel.applied.length;
  await gluedRightCancel.cancel();
  expect(gluedRightCancel.docNow.current).toEqual(["hello A\nhello Ax"]);
  expect(gluedRightCancel.applied.length).toBe(gluedRightWrites);
  expect(gluedRightCancel.getSelection()).toEqual([16, 16]);

  const gluedRightContinue = await startLiveDictation([" A"], [0, 0]);
  await gluedRightContinue.emit("hello", false);
  gluedRightContinue.setExternalDoc(["hello A\nhello Ax"]);
  await gluedRightContinue.emit("hello world", false);
  expect(gluedRightContinue.docNow.current).toEqual(["hello A\nhello Ax hello world"]);
  await gluedRightContinue.cancel();
  expect(gluedRightContinue.docNow.current).toEqual(["hello A\nhello Ax"]);

  // Reverse order for right-context: glued-right leading copy plus clean trailing copy.
  const gluedRightReverse = await startLiveDictation([" A"], [0, 0]);
  await gluedRightReverse.emit("hello", false);
  gluedRightReverse.setExternalDoc(["hello Ax\nhello A"]);
  const gluedRightReverseWrites = gluedRightReverse.applied.length;
  await gluedRightReverse.cancel();
  expect(gluedRightReverse.docNow.current).toEqual(["hello Ax\nhello A"]);
  expect(gluedRightReverse.applied.length).toBe(gluedRightReverseWrites);
  expect(gluedRightReverse.getSelection()).toEqual([16, 16]);

  // Mid-document context with both before and after non-empty: glued copy plus clean copy.
  for (const externalText of [
    "xfoo qux baz\nfoo qux baz",
    "foo qux baz\nfoo qux bazx",
    "xfoo qux bazx\nfoo qux baz",
  ]) {
    const midDoc = await startLiveDictation(["foo bar baz"], [4, 7]);
    await midDoc.emit("qux", false);
    expect(midDoc.docNow.current).toEqual(["foo qux baz"]);
    midDoc.setExternalDoc([externalText]);
    const writesBefore = midDoc.applied.length;
    await midDoc.cancel();
    expect(midDoc.docNow.current).toEqual([externalText]);
    expect(midDoc.applied.length).toBe(writesBefore);
  }
});

it("rejects clean-duplicated and dual-dirty-anchored whole documents as ambiguous", async () => {
  // Both copies are cleanly bounded on both sides.
  const cleanDupCancel = await startLiveDictation(["A "]);
  await cleanDupCancel.emit("hello", false);
  cleanDupCancel.setExternalDoc(["A hello A hello"]);
  const cleanDupWrites = cleanDupCancel.applied.length;
  await cleanDupCancel.cancel();
  expect(cleanDupCancel.docNow.current).toEqual(["A hello A hello"]);
  expect(cleanDupCancel.applied.length).toBe(cleanDupWrites);
  expect(cleanDupCancel.getSelection()).toEqual([15, 15]);

  // Single-word document whose start and end both match the dictated letter with dirty inner boundaries.
  const dualDirtyWord = await startLiveDictation([]);
  await dualDirtyWord.emit("a", false);
  dualDirtyWord.setExternalDoc(["appla"]);
  const dualDirtyWrites = dualDirtyWord.applied.length;
  await dualDirtyWord.cancel();
  expect(dualDirtyWord.docNow.current).toEqual(["appla"]);
  expect(dualDirtyWord.applied.length).toBe(dualDirtyWrites);
  expect(dualDirtyWord.getSelection()).toEqual([5, 5]);
});

it("preserves dual-anchor duplicated whole document on cancel and continue when the first copy has a dirty word boundary", async () => {
  const cancelCtx = await startLiveDictation(["A "]);
  await cancelCtx.emit("hello", false);
  expect(cancelCtx.docNow.current).toEqual(["A hello"]);
  cancelCtx.setExternalDoc(["A helloA hello"]);
  const writesBeforeCancel = cancelCtx.applied.length;

  await cancelCtx.cancel();
  expect(cancelCtx.docNow.current).toEqual(["A helloA hello"]);
  expect(cancelCtx.applied.length).toBe(writesBeforeCancel);
  expect(cancelCtx.getSelection()).toEqual([14, 14]);

  const continueCtx = await startLiveDictation(["A "]);
  await continueCtx.emit("hello", false);
  continueCtx.setExternalDoc(["A helloA hello"]);
  await continueCtx.emit("hello world", false);
  expect(continueCtx.docNow.current).toEqual(["A helloA hello hello world"]);
  await continueCtx.emit("hello world wide", true);
  expect(continueCtx.docNow.current).toEqual(["A helloA hello hello world wide"]);
  await continueCtx.cancel();
  expect(continueCtx.docNow.current).toEqual(["A helloA hello"]);
});

it("preserves symmetrically duplicated whole document when the trailing copy has a dirty word boundary", async () => {
  const cancelCtx = await startLiveDictation([" A"], [0, 0]);
  await cancelCtx.emit("hello", false);
  expect(cancelCtx.docNow.current).toEqual(["hello A"]);
  cancelCtx.setExternalDoc(["hello Ahello A"]);
  const writesBeforeCancel = cancelCtx.applied.length;

  await cancelCtx.cancel();
  expect(cancelCtx.docNow.current).toEqual(["hello Ahello A"]);
  expect(cancelCtx.applied.length).toBe(writesBeforeCancel);
  expect(cancelCtx.getSelection()).toEqual([14, 14]);

  const continueCtx = await startLiveDictation([" A"], [0, 0]);
  await continueCtx.emit("hello", false);
  continueCtx.setExternalDoc(["hello Ahello A"]);
  await continueCtx.emit("hello world", false);
  expect(continueCtx.docNow.current).toEqual(["hello Ahello A hello world"]);
  await continueCtx.cancel();
  expect(continueCtx.docNow.current).toEqual(["hello Ahello A"]);
});

it("rejects dual-anchor prefixToEnd and suffixFromStart fallback matches when one side has a dirty word boundary", async () => {
  const dirtyPrefixCancel = await startLiveDictation(["foo bar baz"], [4, 7]);
  await dirtyPrefixCancel.emit("qux", false);
  expect(dirtyPrefixCancel.docNow.current).toEqual(["foo qux baz"]);
  dirtyPrefixCancel.setExternalDoc(["foo quxX qux baz"]);
  const dirtyPrefixWrites = dirtyPrefixCancel.applied.length;

  await dirtyPrefixCancel.cancel();
  expect(dirtyPrefixCancel.docNow.current).toEqual(["foo quxX qux baz"]);
  expect(dirtyPrefixCancel.applied.length).toBe(dirtyPrefixWrites);

  const dirtyPrefixContinue = await startLiveDictation(["foo bar baz"], [4, 7]);
  await dirtyPrefixContinue.emit("qux", false);
  dirtyPrefixContinue.setExternalDoc(["foo quxX qux baz"]);
  await dirtyPrefixContinue.emit("quux", false);
  expect(dirtyPrefixContinue.docNow.current).toEqual(["foo quxX qux baz quux"]);
  await dirtyPrefixContinue.cancel();
  expect(dirtyPrefixContinue.docNow.current).toEqual(["foo quxX qux baz"]);

  const dirtySuffixCancel = await startLiveDictation(["foo bar baz"], [4, 7]);
  await dirtySuffixCancel.emit("qux", false);
  dirtySuffixCancel.setExternalDoc(["foo qux Xqux baz"]);
  const dirtySuffixWrites = dirtySuffixCancel.applied.length;

  await dirtySuffixCancel.cancel();
  expect(dirtySuffixCancel.docNow.current).toEqual(["foo qux Xqux baz"]);
  expect(dirtySuffixCancel.applied.length).toBe(dirtySuffixWrites);

  // Asymmetric one-sided context fallback: prefixToEnd matches with a dirty right boundary while suffixFromStart is clean.
  const asymmetricPrefixDirty = await startLiveDictation(["A "]);
  await asymmetricPrefixDirty.emit("hello", false);
  asymmetricPrefixDirty.setExternalDoc(["A hellox\nhello"]);
  const asymmetricPrefixWrites = asymmetricPrefixDirty.applied.length;
  await asymmetricPrefixDirty.cancel();
  expect(asymmetricPrefixDirty.docNow.current).toEqual(["A hellox\nhello"]);
  expect(asymmetricPrefixDirty.applied.length).toBe(asymmetricPrefixWrites);

  const asymmetricSuffixDirty = await startLiveDictation([" A"], [0, 0]);
  await asymmetricSuffixDirty.emit("hello", false);
  asymmetricSuffixDirty.setExternalDoc(["hello\nxhello A"]);
  const asymmetricSuffixWrites = asymmetricSuffixDirty.applied.length;
  await asymmetricSuffixDirty.cancel();
  expect(asymmetricSuffixDirty.docNow.current).toEqual(["hello\nxhello A"]);
  expect(asymmetricSuffixDirty.applied.length).toBe(asymmetricSuffixWrites);

  // Single-anchor prefixToEnd and suffixFromStart fallback relocations keep working.
  const uniquePrefixFallback = await startLiveDictation(["foo bar baz"], [4, 7]);
  await uniquePrefixFallback.emit("qux", false);
  uniquePrefixFallback.setExternalDoc(["foo qux tail"]);
  await uniquePrefixFallback.cancel();
  expect(uniquePrefixFallback.docNow.current).toEqual(["foo bar tail"]);

  const uniqueSuffixFallback = await startLiveDictation(["foo bar baz"], [4, 7]);
  await uniqueSuffixFallback.emit("qux", false);
  uniqueSuffixFallback.setExternalDoc(["head qux baz"]);
  await uniqueSuffixFallback.cancel();
  expect(uniqueSuffixFallback.docNow.current).toEqual(["head bar baz"]);
});
