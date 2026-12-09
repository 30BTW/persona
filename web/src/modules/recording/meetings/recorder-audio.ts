// What a meeting recorded in this browser hears (docs/web/web.md "Meetings"): this computer's microphone, and with a
// shared browser tab or screen that one's sound too, mixed into one 16 kHz mono PCM16 stream, the meeting audio
// socket's format (docs/assistant/meeting-minutes.md "Audio from the phone"). The share is asked for first, inside the
// click that starts the meeting (a browser lets a page ask only then); the microphone after it.
import { computeRmsLevel, downsampleToPcm16 } from "../../../views/chat/dictation-hub";

/** Where the meeting's sound comes from: the microphone only (a meeting in the room), a browser tab with the microphone
 *  (a meeting in a web page), or the whole screen with the microphone (a meeting app; its sound where the browser
 *  shares it). */
export type MeetingSource = "mic" | "tab" | "screen";

export interface MeetingAudio {
  /** The shared tab's or screen's sound is in the mix (false: the browser shared no sound, or the microphone only). */
  readonly shared: boolean;
  /** Starts handing `frame` the sound as 16 kHz PCM16, with its level (0–1). */
  start(frame: (pcm: Int16Array, level: number) => void): Promise<void>;
  /** While paused nothing is handed on. */
  pause(on: boolean): void;
  /** The share was stopped from the browser's own bar (the microphone goes on). */
  onShareEnded(l: () => void): void;
  /** One frame of the shared tab or screen as it shows now (a meeting photo); null without a picture shared. */
  grab?(): Promise<ImageBitmap | null>;
  close(): void;
}

const WORKLET = `class PersonaMeeting extends AudioWorkletProcessor { process(inputs) { if (inputs[0]?.[0]) this.port.postMessage(inputs[0][0]); return true; } } registerProcessor('persona-meeting', PersonaMeeting)`;

/** Opens what source records. Call it inside the click: it asks for the share before anything is awaited. */
export async function openMeetingAudio(source: MeetingSource): Promise<MeetingAudio> {
  const sharing =
    source === "mic"
      ? null
      : navigator.mediaDevices.getDisplayMedia({ video: true, audio: true, ...(source === "tab" ? { preferCurrentTab: false, selfBrowserSurface: "exclude" } : {}) } as DisplayMediaStreamOptions);
  const display = sharing ? await sharing : null;
  let mic: MediaStream;
  try {
    mic = await navigator.mediaDevices.getUserMedia({ audio: { echoCancellation: true, noiseSuppression: true, autoGainControl: true } });
  } catch (e) {
    display?.getTracks().forEach((t) => t.stop());
    throw e;
  }
  const sharedTrack = display?.getAudioTracks()[0] ?? null;
  let context: AudioContext | null = null;
  let workletNode: AudioWorkletNode | null = null;
  let mixNode: GainNode | null = null;
  let sourceNodes: MediaStreamAudioSourceNode[] = [];
  let started = false;
  let paused = false;
  let closed = false;
  const ended: (() => void)[] = [];
  const picture = display?.getVideoTracks()[0] ?? null;
  let shareEnded = Boolean(picture && picture.readyState === "ended");
  let video: HTMLVideoElement | null = null;
  const pendingGrabs = new Set<() => void>();

  const cancelGrabs = () => {
    const cbs = Array.from(pendingGrabs);
    pendingGrabs.clear();
    for (const cb of cbs) cb();
  };

  const clearVideo = () => {
    if (!video) return;
    const v = video;
    video = null;
    try {
      v.pause();
    } catch {
      // ignore if media element cannot pause
    }
    v.srcObject = null;
  };

  const teardownAudio = () => {
    const node = workletNode;
    workletNode = null;
    if (node) {
      node.port.onmessage = null;
      try {
        node.port.close();
      } catch {
        // port may already be closed
      }
      try {
        node.disconnect();
      } catch {
        // node may already be disconnected
      }
    }
    const mix = mixNode;
    mixNode = null;
    if (mix) {
      try {
        mix.disconnect();
      } catch {
        // node may already be disconnected
      }
    }
    const sources = sourceNodes;
    sourceNodes = [];
    for (const src of sources) {
      try {
        src.disconnect();
      } catch {
        // node may already be disconnected
      }
    }
    const ctx = context;
    context = null;
    if (ctx) void ctx.close().catch(() => {});
  };

  const canGrab = () => !closed && !shareEnded && Boolean(picture) && picture!.readyState === "live";

  const onPictureEnded = () => {
    if (shareEnded || closed) return;
    shareEnded = true;
    clearVideo();
    cancelGrabs();
    const ls = ended.splice(0);
    for (const l of ls) {
      if (closed) break;
      l();
    }
  };
  if (picture && !shareEnded) picture.addEventListener("ended", onPictureEnded);

  const close = () => {
    if (closed) return;
    closed = true;
    picture?.removeEventListener("ended", onPictureEnded);
    ended.length = 0;
    clearVideo();
    cancelGrabs();
    teardownAudio();
    mic.getTracks().forEach((t) => t.stop());
    display?.getTracks().forEach((t) => t.stop());
  };
  return {
    shared: Boolean(sharedTrack && sharedTrack.readyState !== "ended"),
    onShareEnded: (l) => {
      if (closed) return;
      if (shareEnded) {
        l();
        return;
      }
      ended.push(l);
    },
    pause: (on) => void (paused = on),
    close,
    grab: async () => {
      if (!canGrab()) return null;
      const track = picture!;
      const Capture = (globalThis as unknown as { ImageCapture?: new (t: MediaStreamTrack) => { grabFrame(): Promise<ImageBitmap> } }).ImageCapture;
      if (Capture) {
        try {
          const frame = await new Capture(track).grabFrame();
          if (!canGrab()) {
            frame.close?.();
            return null;
          }
          return frame;
        } catch {
          if (!canGrab()) return null;
          // a frame from a video element below
        }
      }
      if (!video) {
        const el = document.createElement("video");
        el.muted = true;
        el.playsInline = true;
        el.srcObject = new MediaStream([track]);
        video = el;
      }
      const v = video;
      try {
        await v.play();
      } catch {
        return null;
      }
      if (!canGrab() || video !== v) return null;
      if (v.readyState < 2) {
        const ready = await new Promise<boolean>((resolve) => {
          let settled = false;
          const finish = (ok: boolean) => {
            if (settled) return;
            settled = true;
            pendingGrabs.delete(cancel);
            v.removeEventListener("loadeddata", onReady);
            v.removeEventListener("error", onAbort);
            v.removeEventListener("emptied", onAbort);
            resolve(ok);
          };
          const onReady = () => finish(true);
          const onAbort = () => finish(false);
          const cancel = () => finish(false);
          pendingGrabs.add(cancel);
          v.addEventListener("loadeddata", onReady);
          v.addEventListener("error", onAbort);
          v.addEventListener("emptied", onAbort);
        });
        if (!ready || !canGrab() || video !== v) return null;
      }
      try {
        const frame = await createImageBitmap(v);
        if (!canGrab() || video !== v) {
          frame.close?.();
          return null;
        }
        return frame;
      } catch {
        return null;
      }
    },
    start: async (frame) => {
      if (closed || started) return;
      started = true;
      try {
        const ctx = new AudioContext();
        context = ctx;
        const mix = ctx.createGain();
        mixNode = mix;
        const micSource = ctx.createMediaStreamSource(mic);
        sourceNodes.push(micSource);
        micSource.connect(mix);
        if (sharedTrack && sharedTrack.readyState !== "ended") {
          const sharedSource = ctx.createMediaStreamSource(new MediaStream([sharedTrack]));
          sourceNodes.push(sharedSource);
          sharedSource.connect(mix);
        }
        const url = URL.createObjectURL(new Blob([WORKLET], { type: "text/javascript" }));
        try {
          await ctx.audioWorklet.addModule(url);
        } finally {
          URL.revokeObjectURL(url);
        }
        if (closed) {
          teardownAudio();
          return;
        }
        const node = new AudioWorkletNode(ctx, "persona-meeting");
        workletNode = node;
        node.port.onmessage = (e) => {
          if (closed || paused) return;
          const data = e.data as Float32Array;
          frame(downsampleToPcm16(data, ctx.sampleRate), computeRmsLevel(data));
        };
        // the worklet writes nothing to its output: the meeting is never played back through the speaker
        mix.connect(node).connect(ctx.destination);
        await ctx.resume();
        if (closed) teardownAudio();
      } catch (e) {
        teardownAudio();
        started = false;
        if (closed) return;
        throw e;
      }
    },
  };
}
