// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { openMeetingAudio } from "./recorder-audio";

class FakeTrack extends EventTarget {
  readyState: "live" | "ended" = "live";
  stop = vi.fn(() => {
    this.readyState = "ended";
  });
  listenerCounts = new Map<string, number>();

  override addEventListener(type: string, listener: EventListenerOrEventListenerObject | null, options?: boolean | AddEventListenerOptions): void {
    super.addEventListener(type, listener, options);
    this.listenerCounts.set(type, (this.listenerCounts.get(type) ?? 0) + 1);
  }

  override removeEventListener(type: string, listener: EventListenerOrEventListenerObject | null, options?: boolean | EventListenerOptions): void {
    super.removeEventListener(type, listener, options);
    this.listenerCounts.set(type, Math.max(0, (this.listenerCounts.get(type) ?? 0) - 1));
  }

  endExternally(): void {
    this.readyState = "ended";
    this.dispatchEvent(new Event("ended"));
  }
}

class FakeMediaStream {
  private readonly audioTracks: FakeTrack[];
  private readonly videoTracks: FakeTrack[];

  constructor(tracks: FakeTrack[] = [], kind: "audio" | "video" | "mixed" = "mixed") {
    if (kind === "audio") {
      this.audioTracks = tracks;
      this.videoTracks = [];
    } else if (kind === "video") {
      this.audioTracks = [];
      this.videoTracks = tracks;
    } else {
      this.audioTracks = tracks;
      this.videoTracks = [];
    }
  }

  static from(opts: { audio?: FakeTrack[]; video?: FakeTrack[] }): FakeMediaStream {
    const s = new FakeMediaStream();
    s.audioTracks.push(...(opts.audio ?? []));
    s.videoTracks.push(...(opts.video ?? []));
    return s;
  }

  getAudioTracks(): FakeTrack[] {
    return [...this.audioTracks];
  }

  getVideoTracks(): FakeTrack[] {
    return [...this.videoTracks];
  }

  getTracks(): FakeTrack[] {
    return [...this.audioTracks, ...this.videoTracks];
  }
}

interface FakeAudioNode {
  connect: ReturnType<typeof vi.fn>;
  disconnect: ReturnType<typeof vi.fn>;
}

interface FakeContextRecord {
  ctx: FakeAudioContext;
  mix: FakeAudioNode;
  sources: FakeAudioNode[];
  addModule: ReturnType<typeof vi.fn>;
  resume: ReturnType<typeof vi.fn>;
  close: ReturnType<typeof vi.fn>;
}

class FakeAudioContext {
  sampleRate = 16_000;
  destination = {};
  audioWorklet: { addModule: ReturnType<typeof vi.fn> };
  mix: FakeAudioNode;
  sources: FakeAudioNode[] = [];
  resume: ReturnType<typeof vi.fn>;
  close: ReturnType<typeof vi.fn>;

  constructor(
    hooks: {
      addModule?: () => Promise<void>;
      resume?: () => Promise<void>;
    } = {},
  ) {
    this.mix = {
      connect: vi.fn((dest: unknown) => dest),
      disconnect: vi.fn(),
    };
    this.audioWorklet = {
      addModule: vi.fn(hooks.addModule ?? (async () => {})),
    };
    this.resume = vi.fn(hooks.resume ?? (async () => {}));
    this.close = vi.fn(async () => {});
  }

  createGain(): FakeAudioNode {
    return this.mix;
  }

  createMediaStreamSource(): FakeAudioNode {
    const src: FakeAudioNode = {
      connect: vi.fn((dest: unknown) => dest),
      disconnect: vi.fn(),
    };
    this.sources.push(src);
    return src;
  }
}

class FakeWorkletNode {
  port: {
    onmessage: ((e: { data: Float32Array }) => void) | null;
    close: ReturnType<typeof vi.fn>;
  };
  connect = vi.fn((dest: unknown) => dest);
  disconnect = vi.fn();

  constructor() {
    this.port = {
      onmessage: null,
      close: vi.fn(),
    };
  }
}

async function flushMicrotasks(): Promise<void> {
  for (let i = 0; i < 6; i += 1) await Promise.resolve();
}

describe("openMeetingAudio lifecycle", () => {
  const origMediaDevices = Object.getOwnPropertyDescriptor(navigator, "mediaDevices");
  const origMediaStream = globalThis.MediaStream;
  const origAudioContext = globalThis.AudioContext;
  const origAudioWorkletNode = globalThis.AudioWorkletNode;
  const origCreateImageBitmap = globalThis.createImageBitmap;
  const origImageCapture = (globalThis as Record<string, unknown>).ImageCapture;
  const origCreateObjectURL = URL.createObjectURL;
  const origRevokeObjectURL = URL.revokeObjectURL;

  let contexts: FakeContextRecord[] = [];
  let worklets: FakeWorkletNode[] = [];
  let nextAddModule: (() => Promise<void>) | undefined;
  let nextResume: (() => Promise<void>) | undefined;
  let createImageBitmapSpy: ReturnType<typeof vi.fn>;

  beforeEach(() => {
    contexts = [];
    worklets = [];
    nextAddModule = undefined;
    nextResume = undefined;

    (globalThis as Record<string, unknown>).MediaStream = FakeMediaStream;
    (globalThis as Record<string, unknown>).AudioContext = function MockAudioContext() {
      const addModule = nextAddModule;
      const resume = nextResume;
      nextAddModule = undefined;
      nextResume = undefined;
      const ctx = new FakeAudioContext({ addModule, resume });
      contexts.push({
        ctx,
        mix: ctx.mix,
        sources: ctx.sources,
        addModule: ctx.audioWorklet.addModule,
        resume: ctx.resume,
        close: ctx.close,
      });
      return ctx;
    };
    (globalThis as Record<string, unknown>).AudioWorkletNode = function MockAudioWorkletNode() {
      const node = new FakeWorkletNode();
      worklets.push(node);
      return node;
    };
    createImageBitmapSpy = vi.fn(async () => ({ width: 100, height: 80, close: vi.fn() }) as unknown as ImageBitmap);
    (globalThis as Record<string, unknown>).createImageBitmap = createImageBitmapSpy;
    delete (globalThis as Record<string, unknown>).ImageCapture;
    URL.createObjectURL = vi.fn(() => "blob:worklet");
    URL.revokeObjectURL = vi.fn();
  });

  afterEach(() => {
    vi.restoreAllMocks();
    if (origMediaDevices) Object.defineProperty(navigator, "mediaDevices", origMediaDevices);
    else delete (navigator as unknown as Record<string, unknown>).mediaDevices;
    (globalThis as Record<string, unknown>).MediaStream = origMediaStream;
    (globalThis as Record<string, unknown>).AudioContext = origAudioContext;
    (globalThis as Record<string, unknown>).AudioWorkletNode = origAudioWorkletNode;
    (globalThis as Record<string, unknown>).createImageBitmap = origCreateImageBitmap;
    if (origImageCapture !== undefined) (globalThis as Record<string, unknown>).ImageCapture = origImageCapture;
    else delete (globalThis as Record<string, unknown>).ImageCapture;
    URL.createObjectURL = origCreateObjectURL;
    URL.revokeObjectURL = origRevokeObjectURL;
  });

  function installMediaDevices(opts: {
    getDisplayMedia?: () => Promise<FakeMediaStream>;
    getUserMedia?: () => Promise<FakeMediaStream>;
  }) {
    Object.defineProperty(navigator, "mediaDevices", {
      configurable: true,
      value: {
        getDisplayMedia: vi.fn(opts.getDisplayMedia ?? (async () => FakeMediaStream.from({}))),
        getUserMedia: vi.fn(opts.getUserMedia ?? (async () => FakeMediaStream.from({ audio: [new FakeTrack()] }))),
      },
    });
  }

  it("tears down worklet port, audio nodes, context, track listener, and ignores post-close frames", async () => {
    const micTrack = new FakeTrack();
    const sharedAudio = new FakeTrack();
    const picture = new FakeTrack();
    installMediaDevices({
      getDisplayMedia: async () => FakeMediaStream.from({ audio: [sharedAudio], video: [picture] }),
      getUserMedia: async () => FakeMediaStream.from({ audio: [micTrack] }),
    });

    const audio = await openMeetingAudio("tab");
    const frames = vi.fn();
    await audio.start(frames);

    expect(contexts).toHaveLength(1);
    expect(worklets).toHaveLength(1);
    const savedOnMessage = worklets[0].port.onmessage;
    expect(savedOnMessage).toBeTypeOf("function");

    savedOnMessage!({ data: new Float32Array([0.25, -0.25]) });
    expect(frames).toHaveBeenCalledTimes(1);

    audio.close();
    audio.close();

    expect(worklets[0].port.onmessage).toBeNull();
    expect(worklets[0].port.close).toHaveBeenCalledTimes(1);
    expect(worklets[0].disconnect).toHaveBeenCalledTimes(1);
    expect(contexts[0].mix.disconnect).toHaveBeenCalledTimes(1);
    expect(contexts[0].sources).toHaveLength(2);
    expect(contexts[0].sources[0].disconnect).toHaveBeenCalledTimes(1);
    expect(contexts[0].sources[1].disconnect).toHaveBeenCalledTimes(1);
    expect(contexts[0].close).toHaveBeenCalledTimes(1);
    expect(picture.listenerCounts.get("ended")).toBe(0);

    // Even if a queued message runs the previously captured handler after close(), no frame is delivered.
    savedOnMessage!({ data: new Float32Array([0.5, -0.5]) });
    expect(frames).toHaveBeenCalledTimes(1);
  });

  it("closes leaked AudioContext when start() fails and ignores duplicate start() calls", async () => {
    installMediaDevices({
      getUserMedia: async () => FakeMediaStream.from({ audio: [new FakeTrack()] }),
    });
    const audio = await openMeetingAudio("mic");

    nextAddModule = async () => {
      throw new Error("worklet_load_failed");
    };
    await expect(audio.start(vi.fn())).rejects.toThrow("worklet_load_failed");
    expect(contexts).toHaveLength(1);
    expect(contexts[0].close).toHaveBeenCalledTimes(1);
    expect(contexts[0].mix.disconnect).toHaveBeenCalledTimes(1);

    // Retry succeeds and a second start() call does not leak another AudioContext.
    await audio.start(vi.fn());
    await audio.start(vi.fn());
    expect(contexts).toHaveLength(2);
    expect(worklets).toHaveLength(1);
    audio.close();
    expect(contexts[1].close).toHaveBeenCalledTimes(1);
  });

  it("handles close() while ctx.resume() is pending without rejecting start()", async () => {
    installMediaDevices({
      getUserMedia: async () => FakeMediaStream.from({ audio: [new FakeTrack()] }),
    });
    const audio = await openMeetingAudio("mic");

    let rejectResume!: (err: Error) => void;
    nextResume = () =>
      new Promise<void>((_resolve, reject) => {
        rejectResume = reject;
      });

    const starting = audio.start(vi.fn());
    await flushMicrotasks();
    expect(worklets).toHaveLength(1);

    audio.close();
    rejectResume(new DOMException("The AudioContext is closed", "InvalidStateError"));

    await expect(starting).resolves.toBeUndefined();
    expect(worklets[0].port.onmessage).toBeNull();
    expect(worklets[0].port.close).toHaveBeenCalledTimes(1);
    expect(contexts[0].close).toHaveBeenCalledTimes(1);
  });

  it("resolves grab() to null and removes listeners when close() or share end occurs while waiting for loadeddata", async () => {
    const makeVideoMock = () => {
      const target = new EventTarget();
      const listenerCounts = new Map<string, number>();
      let srcObject: unknown = null;
      const pause = vi.fn();
      const play = vi.fn(async () => {});
      const el = {
        muted: false,
        playsInline: false,
        readyState: 0,
        get srcObject() {
          return srcObject;
        },
        set srcObject(v: unknown) {
          srcObject = v;
        },
        play,
        pause,
        addEventListener(type: string, listener: EventListenerOrEventListenerObject | null, options?: boolean | AddEventListenerOptions) {
          target.addEventListener(type, listener, options);
          listenerCounts.set(type, (listenerCounts.get(type) ?? 0) + 1);
        },
        removeEventListener(type: string, listener: EventListenerOrEventListenerObject | null, options?: boolean | EventListenerOptions) {
          target.removeEventListener(type, listener, options);
          listenerCounts.set(type, Math.max(0, (listenerCounts.get(type) ?? 0) - 1));
        },
        dispatchEvent(ev: Event) {
          return target.dispatchEvent(ev);
        },
        listenerCounts,
      };
      return el;
    };

    const createdVideos: ReturnType<typeof makeVideoMock>[] = [];
    const origCreateElement = document.createElement.bind(document);
    vi.spyOn(document, "createElement").mockImplementation(((tag: string) => {
      if (tag === "video") {
        const v = makeVideoMock();
        createdVideos.push(v);
        return v as unknown as HTMLVideoElement;
      }
      return origCreateElement(tag);
    }) as typeof document.createElement);

    // Case A: close() while grab() is waiting for loadeddata.
    const pictureA = new FakeTrack();
    installMediaDevices({
      getDisplayMedia: async () => FakeMediaStream.from({ video: [pictureA] }),
      getUserMedia: async () => FakeMediaStream.from({ audio: [new FakeTrack()] }),
    });
    const audioA = await openMeetingAudio("screen");
    let settledA = false;
    let resultA: ImageBitmap | null | undefined;
    void audioA.grab!().then((v) => {
      settledA = true;
      resultA = v;
    });
    await flushMicrotasks();
    expect(createdVideos).toHaveLength(1);
    expect(settledA).toBe(false);

    audioA.close();
    await flushMicrotasks();
    expect(settledA).toBe(true);
    expect(resultA).toBeNull();
    expect(createdVideos[0].pause).toHaveBeenCalledTimes(1);
    expect(createdVideos[0].srcObject).toBeNull();
    expect(createdVideos[0].listenerCounts.get("loadeddata")).toBe(0);
    expect(createImageBitmapSpy).not.toHaveBeenCalled();

    // Case B: shared video track ends while grab() is waiting for loadeddata.
    const pictureB = new FakeTrack();
    installMediaDevices({
      getDisplayMedia: async () => FakeMediaStream.from({ video: [pictureB] }),
      getUserMedia: async () => FakeMediaStream.from({ audio: [new FakeTrack()] }),
    });
    const audioB = await openMeetingAudio("screen");
    let settledB = false;
    let resultB: ImageBitmap | null | undefined;
    void audioB.grab!().then((v) => {
      settledB = true;
      resultB = v;
    });
    await flushMicrotasks();
    expect(createdVideos).toHaveLength(2);
    expect(settledB).toBe(false);

    pictureB.endExternally();
    await flushMicrotasks();
    expect(settledB).toBe(true);
    expect(resultB).toBeNull();
    expect(createdVideos[1].pause).toHaveBeenCalledTimes(1);
    expect(createdVideos[1].srcObject).toBeNull();
    expect(createdVideos[1].listenerCounts.get("loadeddata")).toBe(0);
    expect(createImageBitmapSpy).not.toHaveBeenCalled();
  });

  it("closes stale ImageCapture bitmap and does not fall back to <video> after close()", async () => {
    const picture = new FakeTrack();
    installMediaDevices({
      getDisplayMedia: async () => FakeMediaStream.from({ video: [picture] }),
      getUserMedia: async () => FakeMediaStream.from({ audio: [new FakeTrack()] }),
    });

    const createElementSpy = vi.spyOn(document, "createElement");
    const staleBitmap = { width: 100, height: 80, close: vi.fn() } as unknown as ImageBitmap;
    let resolveGrab!: (b: ImageBitmap) => void;
    let rejectGrab!: (err: Error) => void;
    let mode: "resolve" | "reject" = "resolve";
    (globalThis as Record<string, unknown>).ImageCapture = class MockImageCapture {
      grabFrame() {
        return new Promise<ImageBitmap>((resolve, reject) => {
          if (mode === "resolve") resolveGrab = resolve;
          else rejectGrab = reject;
        });
      }
    };

    const audio = await openMeetingAudio("tab");
    const pending = audio.grab!();
    audio.close();
    resolveGrab(staleBitmap);

    await expect(pending).resolves.toBeNull();
    expect(staleBitmap.close).toHaveBeenCalledTimes(1);

    // If ImageCapture rejects after close(), grab() returns null without creating a <video> fallback.
    mode = "reject";
    const picture2 = new FakeTrack();
    installMediaDevices({
      getDisplayMedia: async () => FakeMediaStream.from({ video: [picture2] }),
      getUserMedia: async () => FakeMediaStream.from({ audio: [new FakeTrack()] }),
    });
    const audio2 = await openMeetingAudio("tab");
    const pending2 = audio2.grab!();
    audio2.close();
    rejectGrab(new Error("aborted"));

    await expect(pending2).resolves.toBeNull();
    expect(createElementSpy).not.toHaveBeenCalledWith("video");
  });

  it("captures a frame normally through the <video> fallback once loadeddata fires", async () => {
    const target = new EventTarget();
    const active = new Map<string, Set<EventListenerOrEventListenerObject>>();
    const el = {
      muted: false,
      playsInline: false,
      readyState: 0,
      srcObject: null as unknown,
      play: vi.fn(async () => {}),
      pause: vi.fn(),
      addEventListener(type: string, listener: EventListenerOrEventListenerObject | null, options?: boolean | AddEventListenerOptions) {
        if (!listener) return;
        const once = typeof options === "object" && Boolean(options?.once);
        const set = active.get(type) ?? new Set();
        active.set(type, set);
        set.add(listener);
        if (once) {
          target.addEventListener(type, (ev) => {
            set.delete(listener);
            if (typeof listener === "function") listener(ev);
            else listener.handleEvent(ev);
          }, { once: true });
        } else {
          target.addEventListener(type, listener, options);
        }
      },
      removeEventListener(type: string, listener: EventListenerOrEventListenerObject | null, options?: boolean | EventListenerOptions) {
        if (listener) active.get(type)?.delete(listener);
        target.removeEventListener(type, listener, options);
      },
      dispatchEvent(ev: Event) {
        return target.dispatchEvent(ev);
      },
    };
    const origCreateElement = document.createElement.bind(document);
    vi.spyOn(document, "createElement").mockImplementation(((tag: string) => {
      if (tag === "video") return el as unknown as HTMLVideoElement;
      return origCreateElement(tag);
    }) as typeof document.createElement);

    const picture = new FakeTrack();
    installMediaDevices({
      getDisplayMedia: async () => FakeMediaStream.from({ video: [picture] }),
      getUserMedia: async () => FakeMediaStream.from({ audio: [new FakeTrack()] }),
    });

    const audio = await openMeetingAudio("screen");
    const pending = audio.grab!();
    await flushMicrotasks();
    el.readyState = 2;
    el.dispatchEvent(new Event("loadeddata"));

    const bitmap = await pending;
    expect(bitmap).not.toBeNull();
    expect(createImageBitmapSpy).toHaveBeenCalledTimes(1);
    expect(active.get("loadeddata")?.size ?? 0).toBe(0);
    expect(active.get("error")?.size ?? 0).toBe(0);
    expect(active.get("emptied")?.size ?? 0).toBe(0);
    audio.close();
  });

  it("notifies onShareEnded immediately if the shared track ended before registration", async () => {
    const picture = new FakeTrack();
    const sharedAudio = new FakeTrack();
    let resolveMic!: (stream: FakeMediaStream) => void;
    installMediaDevices({
      getDisplayMedia: async () => FakeMediaStream.from({ audio: [sharedAudio], video: [picture] }),
      getUserMedia: () =>
        new Promise<FakeMediaStream>((resolve) => {
          resolveMic = resolve;
        }),
    });

    const opening = openMeetingAudio("tab");
    await flushMicrotasks();

    // User stops sharing from the browser bar while the mic permission prompt is still open.
    picture.endExternally();
    sharedAudio.endExternally();
    resolveMic(FakeMediaStream.from({ audio: [new FakeTrack()] }));

    const audio = await opening;
    expect(audio.shared).toBe(false);

    const onEnded = vi.fn();
    audio.onShareEnded(onEnded);
    expect(onEnded).toHaveBeenCalledTimes(1);
    audio.close();
  });
});
