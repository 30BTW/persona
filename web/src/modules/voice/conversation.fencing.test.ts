// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { setToken } from "../../lib/api";
import { createPrng } from "../../test/mbt-engine";
import {
  READY_TIMEOUT,
  RETRY_DELAYS,
  VoiceConversation,
  type ModelPick,
  type VoiceAudio,
  type VoiceAudioEvent,
  type VoiceDeps,
  type VoiceSocket,
} from "./conversation";
import { DEFAULT_INPUT_RATE, DEFAULT_OUTPUT_RATE } from "./wire";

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

class FakeSocket implements VoiceSocket {
  binaryType = "blob";
  readyState = 0;
  onopen: ((ev: unknown) => void) | null = null;
  onmessage: ((ev: { data: unknown }) => void) | null = null;
  onclose: ((ev: { code: number }) => void) | null = null;
  sent: Array<string | ArrayBuffer> = [];
  closed = false;
  constructor(readonly url: string) {}
  send(data: string | ArrayBuffer) {
    this.sent.push(data);
  }
  close() {
    this.closed = true;
    this.readyState = 3;
  }
  open() {
    this.readyState = 1;
    this.onopen?.({});
  }
  frame(o: Record<string, unknown>) {
    this.onmessage?.({ data: JSON.stringify(o) });
  }
  drop() {
    this.closed = true;
    this.readyState = 3;
    this.onclose?.({ code: 1006 });
  }
}

class FakeAudio implements VoiceAudio {
  started = false;
  stopped = false;
  muted = false;
  rate = 0;
  cues: string[] = [];
  cancelsEcho: boolean | undefined = true;
  constructor(readonly outputRate: number) {}
  async start(o: {
    inputRate: number;
    muted: boolean;
    onFrame: (f: Int16Array, rate: number, rms?: number) => void;
    onEvent: (e: VoiceAudioEvent) => void;
  }) {
    this.started = true;
    this.rate = o.inputRate;
    this.muted = o.muted;
  }
  setInputRate(rate: number) {
    this.rate = rate;
  }
  setMuted(on: boolean) {
    this.muted = on;
  }
  play() {}
  clear() {}
  cue(c: string) {
    this.cues.push(c);
  }
  levels() {
    return { input: 0, output: 0 };
  }
  stop() {
    this.stopped = true;
  }
}

class Clock {
  now = 1_000_000;
  private timers: Array<{ at: number; fn: () => void; id: number }> = [];
  private next = 1;
  set = (fn: () => void, ms: number) => {
    const id = this.next++;
    this.timers.push({ at: this.now + ms, fn, id });
    return id;
  };
  clear = (id: unknown) => {
    this.timers = this.timers.filter((t) => t.id !== id);
  };
  get pending(): number {
    return this.timers.length;
  }
  advance(ms: number) {
    const until = this.now + ms;
    for (;;) {
      this.timers.sort((a, b) => a.at - b.at);
      const t = this.timers[0];
      if (!t || t.at > until) break;
      this.timers.shift();
      this.now = t.at;
      t.fn();
    }
    this.now = until;
  }
}

const flushMicrotasks = async () => {
  for (let i = 0; i < 8; i += 1) await Promise.resolve();
};

function makeDeps(overrides: Partial<VoiceDeps> = {}) {
  const audios: FakeAudio[] = [];
  const sockets: FakeSocket[] = [];
  const clock = new Clock();
  const deps: VoiceDeps = {
    socketURL: () => "wss://hub.example/voice/ws",
    openSocket: (url) => {
      const s = new FakeSocket(url);
      sockets.push(s);
      return s;
    },
    audio: (outputRate) => {
      const a = new FakeAudio(outputRate);
      audios.push(a);
      return a;
    },
    probe: async () => null,
    resolveModel: async () => ({ ok: true, model: "voice-model" }),
    voice: () => "alloy",
    session: () => undefined,
    now: () => clock.now,
    setTimer: clock.set,
    clearTimer: clock.clear,
    ...overrides,
  };
  return { deps, audios, sockets, clock };
}

describe("VoiceConversation lifecycle and fencing", () => {
  beforeEach(() => {
    setToken("owner-a");
  });

  afterEach(() => {
    setToken("");
  });

  it("ends cleanly and stops the opened microphone if resolveModel rejects during begin()", async () => {
    const { deps, audios, clock } = makeDeps({
      resolveModel: async () => {
        throw new Error("model registry unavailable");
      },
    });
    const call = new VoiceConversation({ mid: "m1", sid: "s1", extensionID: "voice-ext", deps });

    await expect(call.begin()).resolves.toBeUndefined();

    expect(audios).toHaveLength(1);
    expect(audios[0]!.started).toBe(true);
    expect(audios[0]!.stopped).toBe(true);
    expect(clock.pending).toBe(0);
    expect(call.getSnapshot().phase).toEqual({
      kind: "ended",
      end: { kind: "modelUnavailable", why: "model registry unavailable" },
    });
  });

  it("stops prior audio, socket, and timers when begin() is called while already active", async () => {
    const { deps, audios, sockets, clock } = makeDeps();
    const call = new VoiceConversation({ mid: "m1", sid: "s1", extensionID: "voice-ext", deps });

    await call.begin();
    expect(audios).toHaveLength(1);
    expect(sockets).toHaveLength(1);
    sockets[0]!.open();
    sockets[0]!.frame({ type: "ready", protocol: 2, inputRate: 16000, outputRate: 24000, features: [] });
    expect(audios[0]!.stopped).toBe(false);
    expect(sockets[0]!.closed).toBe(false);

    // Re-entering begin() without end() must clean up prior audio and socket instead of leaking them.
    await call.begin();
    expect(audios).toHaveLength(2);
    expect(audios[0]!.stopped).toBe(true);
    expect(sockets[0]!.closed).toBe(true);
    expect(audios[1]!.stopped).toBe(false);

    call.end({ kind: "user" });
    expect(audios[1]!.stopped).toBe(true);
    expect(clock.pending).toBe(0);
  });

  it("handles synchronous openSocket throws and ignores duplicate onclose events without double-counting attempts", async () => {
    // 1) openSocket throws synchronously -> transitions cleanly through dropped() instead of hanging/leaking
    let openCalls = 0;
    const { deps: deps1, audios: audios1, sockets: sockets1, clock: clock1 } = makeDeps({
      openSocket: (url) => {
        openCalls += 1;
        if (openCalls === 1) throw new Error("SecurityError: blocked websocket");
        const s = new FakeSocket(url);
        sockets1.push(s);
        return s;
      },
    });
    const call1 = new VoiceConversation({ mid: "m1", sid: "s1", extensionID: "voice-ext", deps: deps1 });
    await expect(call1.begin()).resolves.toBeUndefined();
    await flushMicrotasks();

    expect(call1.getSnapshot().phase).toEqual({ kind: "reconnecting", attempt: 1 });
    // Retry fires on schedule and succeeds.
    clock1.advance(RETRY_DELAYS[0]!);
    expect(sockets1).toHaveLength(1);
    call1.end({ kind: "user" });
    expect(audios1[0]!.stopped).toBe(true);
    expect(clock1.pending).toBe(0);

    // 2) Duplicate onclose on the same socket must NOT burn two reconnect attempts
    const { deps: deps2, sockets: sockets2, clock: clock2 } = makeDeps();
    const call2 = new VoiceConversation({ mid: "m1", sid: "s2", extensionID: "voice-ext", deps: deps2 });
    await call2.begin();
    const firstSock = sockets2[0]!;
    firstSock.open();
    // Simulate a faulty socket firing onclose twice.
    firstSock.drop();
    firstSock.drop();
    await flushMicrotasks();

    expect(call2.getSnapshot().phase).toEqual({ kind: "reconnecting", attempt: 1 });
    call2.end({ kind: "user" });
    expect(clock2.pending).toBe(0);
  });

  it("recovers when probe() rejects and avoids cue/timer leaks if a subscriber ends the call on reconnecting", async () => {
    // 1) probe() rejects -> falls back to null and schedules reconnect instead of hanging
    const { deps: deps1, clock: clock1, sockets: sockets1 } = makeDeps({
      probe: async () => {
        throw new Error("probe network error");
      },
    });
    const call1 = new VoiceConversation({ mid: "m1", sid: "s1", extensionID: "voice-ext", deps: deps1 });
    await call1.begin();
    sockets1[0]!.drop();
    await flushMicrotasks();
    expect(call1.getSnapshot().phase).toEqual({ kind: "reconnecting", attempt: 1 });
    call1.end({ kind: "user" });
    expect(clock1.pending).toBe(0);

    // 2) Subscriber calls end() synchronously when phase transitions to reconnecting
    const { deps: deps2, audios: audios2, sockets: sockets2, clock: clock2 } = makeDeps();
    const call2 = new VoiceConversation({ mid: "m1", sid: "s2", extensionID: "voice-ext", deps: deps2 });
    call2.subscribe(() => {
      if (call2.getSnapshot().phase.kind === "reconnecting") {
        call2.end({ kind: "user" });
      }
    });
    await call2.begin();
    sockets2[0]!.open();
    sockets2[0]!.drop();
    await flushMicrotasks();

    expect(call2.over).toBe(true);
    expect(audios2[0]!.stopped).toBe(true);
    expect(audios2[0]!.cues).not.toContain("reconnecting");
    expect(clock2.pending).toBe(0);
  });

  it("clears cached extension audio formats when credentials change", async () => {
    const firstRun = makeDeps();
    const callA = new VoiceConversation({ mid: "m1", sid: "s1", extensionID: "voice-ext", manager: "mgr-1", deps: firstRun.deps });
    await callA.begin();
    firstRun.sockets[0]!.open();
    firstRun.sockets[0]!.frame({ type: "ready", protocol: 2, inputRate: 48_000, outputRate: 48_000, features: [] });
    callA.end({ kind: "user" });

    // Switch credentials to another account; cached audio rates from owner-a must NOT leak to owner-b.
    setToken("owner-b");
    const secondRun = makeDeps();
    const callB = new VoiceConversation({ mid: "m1", sid: "s1", extensionID: "voice-ext", manager: "mgr-1", deps: secondRun.deps });
    await callB.begin();

    expect(secondRun.audios[0]!.outputRate).toBe(DEFAULT_OUTPUT_RATE);
    expect(secondRun.audios[0]!.rate).toBe(DEFAULT_INPUT_RATE);
    callB.end({ kind: "user" });
  });

  it("bounded seeded MBT: preserves zero leaked audio/sockets/timers across interleaved faults, re-entrancy, and restarts", async () => {
    const stats = {
      resolveModelRejects: 0,
      openSocketThrows: 0,
      probeRejects: 0,
      duplicateDrops: 0,
      reentrantEnds: 0,
      restarts: 0,
      readyReached: 0,
    };

    for (const seed of [13, 37, 73]) {
      const prng = createPrng(seed);
      const audios: FakeAudio[] = [];
      const sockets: FakeSocket[] = [];
      const clock = new Clock();
      const pending: {
        resolve: Deferred<ModelPick> | null;
        probe: Deferred<number | null> | null;
      } = { resolve: null, probe: null };
      let nextOpenThrows = false;
      let reentrantEndOnReconnect = false;
      let voiceCounter = 0;

      const deps: VoiceDeps = {
        socketURL: () => "wss://hub.example/voice/ws",
        openSocket: (url) => {
          if (nextOpenThrows) {
            nextOpenThrows = false;
            stats.openSocketThrows += 1;
            throw new Error("socket open failed");
          }
          const s = new FakeSocket(url);
          sockets.push(s);
          return s;
        },
        audio: (outputRate) => {
          const a = new FakeAudio(outputRate);
          audios.push(a);
          return a;
        },
        probe: () => {
          const d = deferred<number | null>();
          pending.probe = d;
          return d.promise;
        },
        resolveModel: () => {
          const d = deferred<ModelPick>();
          pending.resolve = d;
          return d.promise;
        },
        voice: () => "alloy",
        session: () => undefined,
        now: () => clock.now,
        setTimer: clock.set,
        clearTimer: clock.clear,
      };

      const call = new VoiceConversation({ mid: "m1", sid: "s1", extensionID: "voice-mbt", deps });
      call.subscribe(() => {
        if (reentrantEndOnReconnect && call.getSnapshot().phase.kind === "reconnecting") {
          reentrantEndOnReconnect = false;
          stats.reentrantEnds += 1;
          call.end({ kind: "user" });
        }
      });

      const checkInvariants = () => {
        const liveAudios = audios.filter((a) => !a.stopped);
        const liveSockets = sockets.filter((s) => !s.closed);
        expect(liveAudios.length).toBeLessThanOrEqual(1);
        expect(liveSockets.length).toBeLessThanOrEqual(1);
        if (call.over) {
          expect(liveAudios).toHaveLength(0);
          expect(liveSockets).toHaveLength(0);
          expect(clock.pending).toBe(0);
        }
      };

      void call.begin();
      await flushMicrotasks();
      checkInvariants();

      for (let step = 0; step < 120; step += 1) {
        const roll = prng.int(100);
        if (pending.resolve && roll < 30) {
          const d = pending.resolve;
          pending.resolve = null;
          if (prng.int(3) === 0) {
            stats.resolveModelRejects += 1;
            d.reject(new Error("boom"));
          } else {
            nextOpenThrows = prng.int(4) === 0;
            d.resolve({ ok: true, model: "voice-mbt" });
          }
          await flushMicrotasks();
        } else if (pending.probe && roll < 52) {
          const d = pending.probe;
          pending.probe = null;
          const mode = prng.int(4);
          if (mode === 0) {
            stats.probeRejects += 1;
            d.reject(new Error("probe failed"));
          } else if (mode === 1) {
            d.resolve(401);
          } else {
            reentrantEndOnReconnect = prng.int(3) === 0;
            d.resolve(null);
          }
          await flushMicrotasks();
        } else if (call.over && roll < 75) {
          stats.restarts += 1;
          nextOpenThrows = prng.int(5) === 0;
          void call.restart();
          await flushMicrotasks();
        } else {
          const activeSock = sockets.find((s) => !s.closed);
          if (activeSock && roll < 80) {
            const sockRoll = prng.int(4);
            if (sockRoll === 0 && activeSock.readyState === 0) {
              activeSock.open();
            } else if (sockRoll === 1 && activeSock.readyState === 1) {
              activeSock.frame({ type: "ready", protocol: 2, inputRate: 16_000, outputRate: 24_000, features: [] });
              if (call.getSnapshot().phase.kind === "live") stats.readyReached += 1;
            } else {
              reentrantEndOnReconnect = prng.int(3) === 0;
              activeSock.drop();
              if (prng.int(2) === 0) {
                stats.duplicateDrops += 1;
                activeSock.drop();
              }
            }
            await flushMicrotasks();
          } else if (roll < 88) {
            nextOpenThrows = prng.int(5) === 0;
            call.changeVoice(`v-${++voiceCounter}`);
            await flushMicrotasks();
          } else if (roll < 95) {
            clock.advance(prng.int(2) === 0 ? RETRY_DELAYS[0]! : READY_TIMEOUT);
            await flushMicrotasks();
          } else {
            call.end({ kind: "user" });
            await flushMicrotasks();
          }
        }
        checkInvariants();
      }

      call.end({ kind: "user" });
      await flushMicrotasks();
      checkInvariants();
    }

    // Anti-vacuity assertions
    expect(stats.resolveModelRejects).toBeGreaterThan(0);
    expect(stats.openSocketThrows).toBeGreaterThan(0);
    expect(stats.probeRejects).toBeGreaterThan(0);
    expect(stats.duplicateDrops).toBeGreaterThan(0);
    expect(stats.reentrantEnds).toBeGreaterThan(0);
    expect(stats.restarts).toBeGreaterThan(0);
    expect(stats.readyReached).toBeGreaterThan(0);
  });
});
