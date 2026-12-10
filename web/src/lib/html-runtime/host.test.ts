// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { runCard, type RunningCard, type RuntimeState } from "./host";
import { BODY_ID, type FromWorker, type ToWorker } from "./protocol";
import { FRAME_SANDBOX } from "./sanitize";

interface FakeBitmap {
  readonly width: number;
  readonly height: number;
  close: ReturnType<typeof vi.fn>;
}

function makeBitmap(width = 64, height = 48): FakeBitmap {
  return { width, height, close: vi.fn() };
}

class FakeWorker {
  onmessage: ((e: MessageEvent<FromWorker>) => void) | null = null;
  onerror: ((e: Event) => void) | null = null;
  readonly posted: { msg: ToWorker; transfer: Transferable[] }[] = [];
  terminated = false;

  postMessage(msg: ToWorker, transfer: Transferable[] = []) {
    this.posted.push({ msg, transfer });
  }

  terminate() {
    this.terminated = true;
  }

  emit(data: FromWorker) {
    this.onmessage?.({ data } as MessageEvent<FromWorker>);
  }
}

function canvasInsertOps(id: number, width = "64", height = "48"): string {
  return JSON.stringify([["t", BODY_ID, 0, [id, "canvas", [["width", width], ["height", height]], [], ""]]]);
}

function divInsertOps(id: number): string {
  return JSON.stringify([["t", BODY_ID, 0, [id, "div", [], [], ""]]]);
}

function removeOps(id: number): string {
  return JSON.stringify([["r", id]]);
}

function extractNonce(srcdoc: string): string {
  const m = srcdoc.match(/script-src 'nonce-([A-Za-z0-9_-]+)'/);
  if (!m) throw new Error(`missing nonce in frame srcdoc: ${srcdoc}`);
  return m[1];
}

async function flushMicrotasks(): Promise<void> {
  for (let i = 0; i < 6; i++) await Promise.resolve();
}

describe("runCard canvas bitmap buffering", () => {
  const activeCards: RunningCard[] = [];
  const activeFrames: HTMLIFrameElement[] = [];

  beforeEach(() => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue({
        ok: true,
        clone: () => ({}),
        arrayBuffer: async () => new ArrayBuffer(0),
      }),
    );
    const fakeModule = {} as WebAssembly.Module;
    if ("compileStreaming" in WebAssembly) {
      vi.spyOn(WebAssembly, "compileStreaming").mockResolvedValue(fakeModule);
    }
    vi.spyOn(WebAssembly, "compile").mockResolvedValue(fakeModule);
  });

  afterEach(() => {
    while (activeCards.length) activeCards.pop()?.stop();
    while (activeFrames.length) activeFrames.pop()?.remove();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  async function startCard() {
    const frame = document.createElement("iframe");
    frame.setAttribute("sandbox", FRAME_SANDBOX);
    document.body.appendChild(frame);
    activeFrames.push(frame);

    const contentWindow = frame.contentWindow;
    if (!contentWindow) throw new Error("jsdom iframe missing contentWindow");
    const sentToFrame: { msg: Record<string, unknown>; targetOrigin: string; transfer: Transferable[] | undefined }[] = [];
    const postSpy = vi
      .spyOn(contentWindow, "postMessage")
      .mockImplementation((msg: unknown, targetOrigin?: string | WindowPostMessageOptions, transfer?: Transferable[]) => {
        sentToFrame.push({
          msg: msg as Record<string, unknown>,
          targetOrigin: typeof targetOrigin === "string" ? targetOrigin : "",
          transfer,
        });
      });

    const worker = new FakeWorker();
    const states: RuntimeState[] = [];
    const card = runCard({
      frame,
      html: "<canvas></canvas>",
      info: { width: 320, height: 240, dpr: 1, lang: "en", dark: false },
      onBridge: async () => false,
      onState: (s) => states.push(s),
      worker: () => worker as unknown as Worker,
    });
    activeCards.push(card);

    await flushMicrotasks();
    expect(worker.posted.some((p) => p.msg.type === "start")).toBe(true);
    const nonce = extractNonce(frame.srcdoc);

    const markFrameReady = () => {
      window.dispatchEvent(new MessageEvent("message", { source: contentWindow, data: { n: nonce, ready: true } }));
    };

    return { frame, contentWindow, sentToFrame, postSpy, worker, states, card, nonce, markFrameReady };
  }

  it("buffers a canvas bitmap that arrives before iframe ready and transfers it after queued ops", async () => {
    const { worker, sentToFrame, markFrameReady } = await startCard();
    const bitmap = makeBitmap();

    worker.emit({ type: "ops", ops: canvasInsertOps(10) });
    worker.emit({ type: "bitmap", id: 10, bitmap: bitmap as unknown as ImageBitmap });

    expect(sentToFrame).toHaveLength(0);
    expect(bitmap.close).not.toHaveBeenCalled();

    markFrameReady();

    expect(sentToFrame).toHaveLength(2);
    expect(sentToFrame[0].msg.ops).toBeDefined();
    expect(sentToFrame[1].msg.bm).toBe(10);
    expect(sentToFrame[1].msg.b).toBe(bitmap);
    expect(sentToFrame[1].transfer).toEqual([bitmap]);
    expect(bitmap.close).not.toHaveBeenCalled();
  });

  it("replaces an earlier buffered bitmap for the same canvas id and closes the superseded one", async () => {
    const { worker, sentToFrame, markFrameReady } = await startCard();
    const first = makeBitmap();
    const second = makeBitmap();

    worker.emit({ type: "ops", ops: canvasInsertOps(11) });
    worker.emit({ type: "bitmap", id: 11, bitmap: first as unknown as ImageBitmap });
    worker.emit({ type: "bitmap", id: 11, bitmap: second as unknown as ImageBitmap });

    expect(first.close).toHaveBeenCalledTimes(1);
    expect(second.close).not.toHaveBeenCalled();

    markFrameReady();

    const bitmapMsgs = sentToFrame.filter((m) => "bm" in m.msg);
    expect(bitmapMsgs).toHaveLength(1);
    expect(bitmapMsgs[0].msg.bm).toBe(11);
    expect(bitmapMsgs[0].msg.b).toBe(second);
    expect(bitmapMsgs[0].transfer).toEqual([second]);
    expect(second.close).not.toHaveBeenCalled();
  });

  it("closes a buffered bitmap if its canvas node is removed before iframe ready", async () => {
    const { worker, sentToFrame, markFrameReady } = await startCard();
    const bitmap = makeBitmap();

    worker.emit({ type: "ops", ops: canvasInsertOps(12) });
    worker.emit({ type: "bitmap", id: 12, bitmap: bitmap as unknown as ImageBitmap });
    expect(bitmap.close).not.toHaveBeenCalled();

    worker.emit({ type: "ops", ops: removeOps(12) });
    expect(bitmap.close).toHaveBeenCalledTimes(1);

    markFrameReady();

    expect(sentToFrame.filter((m) => "bm" in m.msg)).toHaveLength(0);
    expect(bitmap.close).toHaveBeenCalledTimes(1);
  });

  it("closes buffered bitmaps when the card stops before iframe ready", async () => {
    const { worker, card, sentToFrame, markFrameReady } = await startCard();
    const bitmap = makeBitmap();

    worker.emit({ type: "ops", ops: canvasInsertOps(13) });
    worker.emit({ type: "bitmap", id: 13, bitmap: bitmap as unknown as ImageBitmap });
    expect(bitmap.close).not.toHaveBeenCalled();

    card.stop();
    expect(bitmap.close).toHaveBeenCalledTimes(1);

    markFrameReady();
    expect(sentToFrame).toHaveLength(0);
  });

  it("immediately closes bitmaps targeting non-canvas nodes or arriving after stop", async () => {
    const { worker, card, sentToFrame, markFrameReady } = await startCard();
    const divBitmap = makeBitmap();
    const lateBitmap = makeBitmap();

    worker.emit({ type: "ops", ops: divInsertOps(14) });
    worker.emit({ type: "bitmap", id: 14, bitmap: divBitmap as unknown as ImageBitmap });
    expect(divBitmap.close).toHaveBeenCalledTimes(1);

    markFrameReady();
    expect(sentToFrame.filter((m) => "bm" in m.msg)).toHaveLength(0);

    worker.emit({ type: "ops", ops: canvasInsertOps(15) });
    card.stop();
    worker.emit({ type: "bitmap", id: 15, bitmap: lateBitmap as unknown as ImageBitmap });
    expect(lateBitmap.close).toHaveBeenCalledTimes(1);
  });

  it("closes a bitmap instead of leaking when the iframe is detached or postMessage fails", async () => {
    const { frame, worker, sentToFrame, postSpy, markFrameReady } = await startCard();
    const detachedBitmap = makeBitmap();
    const failedTransferBitmap = makeBitmap();

    worker.emit({ type: "ops", ops: canvasInsertOps(16) });
    markFrameReady();
    sentToFrame.length = 0;

    postSpy.mockImplementationOnce(() => {
      throw new Error("transfer failed");
    });
    worker.emit({ type: "bitmap", id: 16, bitmap: failedTransferBitmap as unknown as ImageBitmap });
    expect(failedTransferBitmap.close).toHaveBeenCalledTimes(1);

    Object.defineProperty(frame, "contentWindow", { configurable: true, get: () => null });
    worker.emit({ type: "bitmap", id: 16, bitmap: detachedBitmap as unknown as ImageBitmap });
    expect(detachedBitmap.close).toHaveBeenCalledTimes(1);
    expect(sentToFrame).toHaveLength(0);
  });
});
