// Cancellation and dictation stop-lifecycle regression tests for browserVoice() (call-voice.ts).
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const dictation = vi.hoisted(() => ({
  instances: [] as Array<{
    cb: { ready: () => void; text: (t: string) => void; level: (n: number) => void; error: (e: string) => void; done: () => void };
    start: ReturnType<typeof vi.fn>;
    stop: ReturnType<typeof vi.fn>;
    cancel: ReturnType<typeof vi.fn>;
  }>,
}));

vi.mock("../../views/chat/dictation-hub", () => ({
  HubDictationSession: class {
    start = vi.fn(async () => {});
    stop = vi.fn();
    cancel = vi.fn();
    constructor(readonly cb: (typeof dictation.instances)[number]["cb"]) {
      dictation.instances.push(this);
    }
  },
}));

import { browserVoice } from "./call-voice";

beforeEach(() => {
  vi.useFakeTimers();
  dictation.instances = [];
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("browserVoice cancellation and dictation finalization", () => {
  it("settles say() immediately on cut() without speechSynthesis and clears its fallback timer", async () => {
    vi.stubGlobal("speechSynthesis", undefined);
    const v = browserVoice({ language: "en", muted: () => false });
    let resolved = false;
    const p = v.say("A sentence long enough to hold the fallback timer for several seconds.").then(() => {
      resolved = true;
    });
    await Promise.resolve();
    expect(resolved).toBe(false);
    v.cut();
    await Promise.resolve();
    await Promise.resolve();
    expect(resolved).toBe(true);
    await p;
    expect(vi.getTimerCount()).toBe(0);
  });

  it("settles say() immediately on cut() even when speechSynthesis.cancel() emits no end/error event", async () => {
    const cancel = vi.fn();
    const speak = vi.fn();
    vi.stubGlobal("SpeechSynthesisUtterance", class {
      lang = "";
      voice: unknown = null;
      onend: (() => void) | null = null;
      onerror: (() => void) | null = null;
      constructor(readonly text: string) {}
    });
    vi.stubGlobal("speechSynthesis", {
      getVoices: () => [],
      speak,
      cancel,
    });
    const v = browserVoice({ language: "en", muted: () => false });
    let resolved = false;
    const p = v.say("First sentence. Second sentence.").then(() => {
      resolved = true;
    });
    await Promise.resolve();
    expect(speak).toHaveBeenCalledTimes(1);
    expect(resolved).toBe(false);
    v.cut();
    await Promise.resolve();
    await Promise.resolve();
    expect(cancel).toHaveBeenCalledTimes(1);
    expect(resolved).toBe(true);
    await p;
  });

  it("cancels a muted hear() pause immediately on cut() and clears its timer", async () => {
    vi.stubGlobal("speechSynthesis", undefined);
    const v = browserVoice({ language: "en", muted: () => true });
    let settled: string | null | undefined;
    const p = v.hear(6000).then((res) => {
      settled = res;
    });
    await Promise.resolve();
    expect(settled).toBeUndefined();
    v.cut();
    await Promise.resolve();
    expect(settled).toBeNull();
    await p;
    expect(vi.getTimerCount()).toBe(0);
  });

  it("calls session.stop() only once while waiting for dictation done after speech pauses", async () => {
    vi.stubGlobal("speechSynthesis", undefined);
    const v = browserVoice({ language: "en", muted: () => false });
    const p = v.hear(3000);
    expect(dictation.instances).toHaveLength(1);
    const session = dictation.instances[0]!;
    session.cb.ready();
    session.cb.text("when does the beta ship");

    // Advance past SPOKEN_MS (1300ms) and across several 200ms watch intervals before done arrives.
    vi.advanceTimersByTime(2400);
    expect(session.stop).toHaveBeenCalledTimes(1);

    session.cb.done();
    expect(await p).toBe("when does the beta ship");
    expect(vi.getTimerCount()).toBe(0);
  });
});
