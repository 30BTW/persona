import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import type { AgentLaunch } from "./new-agent";

const fitPictureMock = vi.fn();
const uploadOriginalOnceMock = vi.fn();

vi.mock("./store", () => {
  const state = { launches: {} as Record<string, AgentLaunch> };
  return {
    getState: () => state,
    putLaunch: (launch: AgentLaunch) => { state.launches[launch.id] = launch; },
    dropLaunch: (id: string) => { delete state.launches[id]; },
    upsertSession: vi.fn(),
    isOpen: () => true,
    onHubEvent: () => () => {},
  };
});
vi.mock("./router", () => ({ href: (r: { mid: string; sid: string }) => `/s/${r.mid}/${r.sid}`, navigate: vi.fn() }));
vi.mock("./image-scale", () => ({ fitPicture: (...args: unknown[]) => fitPictureMock(...args) }));
vi.mock("./image-originals", () => ({ uploadOriginalOnce: (...args: unknown[]) => uploadOriginalOnceMock(...args) }));

import { launchAgent } from "./new-agent";
import { getState } from "./store";
import { pickAttachment } from "./attachments";

const session = { machine_id: "desktop", session_id: "remote-id", title: "Sample", cwd: "/workspace/project", status: "idle" };
const baseInput = { machineId: "desktop", cwd: "/workspace/project", launcher: "", text: "Inspect these images", attachments: [] };

function response(body: unknown, status = 200) {
  return { ok: status < 400, status, text: async () => JSON.stringify(body) };
}

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

async function flushDelivery() {
  await vi.advanceTimersByTimeAsync(0);
  await vi.dynamicImportSettled();
  await Promise.resolve();
  await Promise.resolve();
}

beforeAll(async () => {
  await import("./image-scale");
  await import("./image-originals");
});

beforeEach(() => {
  vi.useFakeTimers();
  vi.stubGlobal("localStorage", { getItem: () => "test" });
  vi.stubGlobal("location", { pathname: "/other" });
  vi.stubGlobal("URL", Object.assign(class extends URL {}, { createObjectURL: vi.fn(() => "blob:preview"), revokeObjectURL: vi.fn() }));
  getState().launches = {};
  fitPictureMock.mockReset();
  uploadOriginalOnceMock.mockReset();
  vi.clearAllMocks();
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("new-agent delivery concurrent original uploads", () => {
  it("starts all compressed original uploads concurrently and preserves final image order", async () => {
    const first = pickAttachment(new File([new Uint8Array([1, 2, 3])], "first.png", { type: "image/png" }));
    const second = pickAttachment(new File([new Uint8Array([4, 5, 6])], "second.png", { type: "image/png" }));
    const third = pickAttachment(new File([new Uint8Array([7, 8, 9])], "third.png", { type: "image/png" }));

    fitPictureMock
      .mockResolvedValueOnce({ mime: "image/jpeg", data: "FIRST_MODEL" })
      .mockResolvedValueOnce({ mime: "image/jpeg", data: "SECOND_MODEL" })
      .mockResolvedValueOnce({ mime: "image/jpeg", data: "THIRD_MODEL" });

    const d1 = deferred<string | undefined>();
    const d2 = deferred<string | undefined>();
    const d3 = deferred<string | undefined>();
    const started: string[] = [];
    uploadOriginalOnceMock
      .mockImplementationOnce((_mid: string, _file: Blob, name: string) => { started.push(name); return d1.promise; })
      .mockImplementationOnce((_mid: string, _file: Blob, name: string) => { started.push(name); return d2.promise; })
      .mockImplementationOnce((_mid: string, _file: Blob, name: string) => { started.push(name); return d3.promise; });

    const fetcher = vi.fn()
      .mockResolvedValueOnce(response({ session }))
      .mockResolvedValueOnce(response({ ok: true }));
    vi.stubGlobal("fetch", fetcher);

    const id = launchAgent({ ...baseInput, attachments: [first, second, third] });
    await flushDelivery();

    // All three uploads must be in flight concurrently before any resolves, and messages must not have been sent yet.
    expect(started).toEqual(["first.png", "second.png", "third.png"]);
    expect(uploadOriginalOnceMock).toHaveBeenCalledTimes(3);
    expect(uploadOriginalOnceMock).toHaveBeenNthCalledWith(
      1,
      "desktop",
      first.file,
      "first.png",
      expect.objectContaining({ signal: expect.any(AbortSignal) }),
    );
    expect(fetcher).toHaveBeenCalledTimes(1);
    expect(getState().launches[id].phase).toBe("uploading");

    // Resolve out of order (third, first, second) to verify original_path stays bound to each image's original slot.
    d3.resolve("/uploads/2026-12-28/third.png");
    await flushDelivery();
    expect(fetcher).toHaveBeenCalledTimes(1);

    d1.resolve("/uploads/2026-12-28/first.png");
    await flushDelivery();
    expect(fetcher).toHaveBeenCalledTimes(1);

    d2.resolve("/uploads/2026-12-28/second.png");
    await flushDelivery();

    expect(getState().launches[id].phase).toBe("ready");
    expect(fetcher).toHaveBeenCalledTimes(2);
    expect(fetcher.mock.calls[1][0]).toBe("/api/v1/sessions/desktop/remote-id/messages");
    expect(JSON.parse(fetcher.mock.calls[1][1].body).images).toEqual([
      { mime: "image/jpeg", data: "FIRST_MODEL", original_path: "/uploads/2026-12-28/first.png" },
      { mime: "image/jpeg", data: "SECOND_MODEL", original_path: "/uploads/2026-12-28/second.png" },
      { mime: "image/jpeg", data: "THIRD_MODEL", original_path: "/uploads/2026-12-28/third.png" },
    ]);
  });

  it("falls back to the model image on single-upload failure or timeout while skipping preserved originals", async () => {
    const failed = pickAttachment(new File([new Uint8Array([1])], "failed.png", { type: "image/png" }));
    const preserved = pickAttachment(new File([new Uint8Array([2])], "small.png", { type: "image/png" }));
    const timedOut = pickAttachment(new File([new Uint8Array([3])], "slow.png", { type: "image/png" }));
    const succeeded = pickAttachment(new File([new Uint8Array([4])], "ok.png", { type: "image/png" }));

    fitPictureMock
      .mockResolvedValueOnce({ mime: "image/jpeg", data: "FAILED_MODEL" })
      .mockResolvedValueOnce({ mime: "image/png", data: "SMALL_MODEL", originalPreserved: true })
      .mockResolvedValueOnce({ mime: "image/jpeg", data: "SLOW_MODEL" })
      .mockResolvedValueOnce({ mime: "image/jpeg", data: "OK_MODEL" });

    const dFailed = deferred<string | undefined>();
    const dTimedOut = deferred<string | undefined>();
    const dSucceeded = deferred<string | undefined>();
    uploadOriginalOnceMock
      .mockReturnValueOnce(dFailed.promise)
      .mockReturnValueOnce(dTimedOut.promise)
      .mockReturnValueOnce(dSucceeded.promise);

    const fetcher = vi.fn()
      .mockResolvedValueOnce(response({ session }))
      .mockResolvedValueOnce(response({ ok: true }));
    vi.stubGlobal("fetch", fetcher);

    const id = launchAgent({ ...baseInput, attachments: [failed, preserved, timedOut, succeeded] });
    await flushDelivery();

    // Only the three non-preserved images trigger original uploads, all concurrently.
    expect(uploadOriginalOnceMock.mock.calls.map((c) => c[2])).toEqual(["failed.png", "slow.png", "ok.png"]);

    dFailed.reject(new Error("upload rejected"));
    dTimedOut.resolve(undefined);
    dSucceeded.resolve("/uploads/2026-12-28/ok.png");
    await flushDelivery();

    expect(getState().launches[id].phase).toBe("ready");
    expect(fetcher).toHaveBeenCalledTimes(2);
    expect(JSON.parse(fetcher.mock.calls[1][1].body).images).toEqual([
      { mime: "image/jpeg", data: "FAILED_MODEL" },
      { mime: "image/png", data: "SMALL_MODEL" },
      { mime: "image/jpeg", data: "SLOW_MODEL" },
      { mime: "image/jpeg", data: "OK_MODEL", original_path: "/uploads/2026-12-28/ok.png" },
    ]);
  });

  it("aborts in-flight original uploads if a subsequent file attachment upload fails", async () => {
    const img = pickAttachment(new File([new Uint8Array([1, 2])], "large.png", { type: "image/png" }));
    const doc = pickAttachment(new File(["notes"], "notes.txt", { type: "text/plain" }));

    fitPictureMock.mockResolvedValueOnce({ mime: "image/jpeg", data: "LARGE_MODEL" });
    let seenSignal: AbortSignal | undefined;
    uploadOriginalOnceMock.mockImplementationOnce((_mid: string, _file: Blob, _name: string, opts?: { signal?: AbortSignal }) => {
      seenSignal = opts?.signal;
      return new Promise(() => {});
    });

    const fetcher = vi.fn()
      .mockResolvedValueOnce(response({ session }))
      .mockResolvedValueOnce(response({ error: "disk full" }, 500));
    vi.stubGlobal("fetch", fetcher);

    const id = launchAgent({ ...baseInput, attachments: [img, doc] });
    await flushDelivery();

    expect(uploadOriginalOnceMock).toHaveBeenCalledTimes(1);
    expect(seenSignal?.aborted).toBe(true);
    expect(getState().launches[id].phase).toBe("failed");
  });
});
