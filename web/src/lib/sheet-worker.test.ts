import { describe, expect, it, vi } from "vitest";
import { DocumentPreviewLimit } from "./document-preview-limits";
import { workerSheets, type SheetReply } from "./sheet-worker";

type FakeWorker = {
  onmessage: ((e: MessageEvent<SheetReply<unknown>>) => void) | null;
  onerror: ((e: ErrorEvent) => void) | null;
  onmessageerror: ((e: MessageEvent) => void) | null;
  postMessage: ReturnType<typeof vi.fn>;
  terminate: ReturnType<typeof vi.fn>;
};

function makeWorker(): FakeWorker {
  return {
    onmessage: null,
    onerror: null,
    onmessageerror: null,
    postMessage: vi.fn(),
    terminate: vi.fn(),
  };
}

describe("workerSheets", () => {
  it("resolves parsed sheets and cleans up worker and abort listener", async () => {
    const w = makeWorker();
    const ac = new AbortController();
    const removeSpy = vi.spyOn(ac.signal, "removeEventListener");

    const promise = workerSheets<{ name: string }>(w as unknown as Worker, { name: "a.csv", text: "a,b\n1,2" }, ac.signal);
    expect(w.postMessage).toHaveBeenCalledWith({ name: "a.csv", text: "a,b\n1,2" }, []);
    w.onmessage?.({ data: { sheets: [{ name: "Sheet1" }] } } as MessageEvent<SheetReply<{ name: string }>>);

    await expect(promise).resolves.toEqual([{ name: "Sheet1" }]);
    expect(w.terminate).toHaveBeenCalledTimes(1);
    expect(removeSpy).toHaveBeenCalledTimes(1);
    expect(w.onmessage).toBeNull();
    expect(w.onerror).toBeNull();
    expect(w.onmessageerror).toBeNull();
  });

  it("terminates worker and removes abort listener when postMessage throws synchronously", async () => {
    const w = makeWorker();
    w.postMessage.mockImplementation(() => {
      throw new DOMException("detached buffer", "DataCloneError");
    });
    const ac = new AbortController();
    const removeSpy = vi.spyOn(ac.signal, "removeEventListener");

    await expect(
      workerSheets(w as unknown as Worker, { bytes: new ArrayBuffer(8) }, ac.signal),
    ).rejects.toThrow("detached buffer");

    expect(w.terminate).toHaveBeenCalledTimes(1);
    expect(removeSpy).toHaveBeenCalledTimes(1);
    expect(w.onmessage).toBeNull();
    expect(w.onerror).toBeNull();
    expect(w.onmessageerror).toBeNull();
  });

  it("rejects and cleans up on worker messageerror", async () => {
    const w = makeWorker();
    const ac = new AbortController();
    const removeSpy = vi.spyOn(ac.signal, "removeEventListener");

    const promise = workerSheets(w as unknown as Worker, { name: "a.csv", text: "a" }, ac.signal);
    expect(typeof w.onmessageerror).toBe("function");
    w.onmessageerror?.({} as MessageEvent);

    await expect(promise).rejects.toThrow();
    expect(w.terminate).toHaveBeenCalledTimes(1);
    expect(removeSpy).toHaveBeenCalledTimes(1);
  });

  it("rejects cleanly instead of hanging when worker posts a malformed non-object reply", async () => {
    const w = makeWorker();
    const ac = new AbortController();

    const promise = workerSheets(w as unknown as Worker, { name: "a.csv", text: "a" }, ac.signal);
    w.onmessage?.({ data: null } as unknown as MessageEvent<SheetReply<unknown>>);

    await expect(promise).rejects.toThrow();
    expect(w.terminate).toHaveBeenCalledTimes(1);
  });

  it("rejects with DocumentPreviewLimit and ignores duplicate abort/message events after settlement", async () => {
    const w = makeWorker();
    const ac = new AbortController();

    const promise = workerSheets(w as unknown as Worker, { name: "big.csv", text: "x" }, ac.signal);
    const savedOnMessage = w.onmessage;
    w.onmessage?.({ data: { limited: true } } as MessageEvent<SheetReply<unknown>>);
    await expect(promise).rejects.toBeInstanceOf(DocumentPreviewLimit);

    ac.abort();
    savedOnMessage?.({ data: { sheets: [] } } as MessageEvent<SheetReply<unknown>>);
    expect(w.terminate).toHaveBeenCalledTimes(1);
  });
});
