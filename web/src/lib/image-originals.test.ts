// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setPairedToken } from "./api";
import { applyCompleteSessions, applyMachine, reset } from "./store";

const dummyRow = { machine_id: "mac-1", session_id: "s-init", title: "Init", cwd: "/tmp", status: "idle", state: "idle" } as never;

const uploadMock = vi.fn();
vi.mock("./file-ops", () => ({
  UPLOAD_ATTACHMENT_FEATURE: "upload_attachment",
  uploadAttachment: (...args: unknown[]) => uploadMock(...args),
}));

const {
  awaitOriginalPath,
  cancelOriginalUpload,
  canUploadOriginal,
  readyOriginalPath,
  resetOriginalUploadsForTests,
  startOriginalUpload,
  uploadOriginalOnce,
} = await import("./image-originals");

describe("image-originals", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    uploadMock.mockReset();
    reset();
    resetOriginalUploadsForTests();
    setPairedToken("tok-1");
    applyCompleteSessions([dummyRow], [], {
      features: ["upload_attachment"],
      machines: [{ id: "mac-1", name: "Mac", online: true, os: "darwin", arch: "arm64" } as never],
    });
  });

  afterEach(() => {
    resetOriginalUploadsForTests();
    reset();
    setPairedToken("");
    vi.useRealTimers();
  });

  it("checks machine online status, size bounds, and upload_attachment feature before uploading", () => {
    expect(canUploadOriginal("mac-1", 1024)).toBe(true);
    expect(canUploadOriginal(undefined, 1024)).toBe(false);
    expect(canUploadOriginal("mac-1", 0)).toBe(false);

    applyMachine({ id: "mac-1", name: "Mac", online: false, os: "darwin", arch: "arm64" } as never);
    expect(canUploadOriginal("mac-1", 1024)).toBe(false);

    applyCompleteSessions([dummyRow], [], {
      features: ["other_feature"],
      machines: [{ id: "mac-1", name: "Mac", online: true, os: "darwin", arch: "arm64" } as never],
    });
    expect(canUploadOriginal("mac-1", 1024)).toBe(false);
    expect(canUploadOriginal("mac-1", 1024, "health")).toBe(true);
  });

  it("uploads once in the background, deduplicates concurrent awaits, and clears on cancel", async () => {
    let finish!: (v: { path: string; name: string; size: number }) => void;
    uploadMock.mockImplementationOnce(
      () => new Promise((resolve) => { finish = resolve; }),
    );
    const file = new File([new Uint8Array(64)], "retina.png", { type: "image/png" });
    const p1 = startOriginalUpload("att-1", "mac-1", file, "retina.png");
    const p2 = awaitOriginalPath("att-1", "mac-1", { blob: file, name: "retina.png" });
    expect(uploadMock).toHaveBeenCalledTimes(1);
    expect(uploadMock).toHaveBeenCalledWith("mac-1", file, expect.objectContaining({ name: "retina.png", dest: "attachment" }));

    finish({ path: "/home/demo/.persona/uploads/2026-12-27/retina.png", name: "retina.png", size: 64 });
    expect(await p1).toBe("/home/demo/.persona/uploads/2026-12-27/retina.png");
    expect(await p2).toBe("/home/demo/.persona/uploads/2026-12-27/retina.png");
    expect(readyOriginalPath("att-1", "mac-1")).toBe("/home/demo/.persona/uploads/2026-12-27/retina.png");

    cancelOriginalUpload("att-1");
    expect(readyOriginalPath("att-1", "mac-1")).toBeUndefined();
  });

  it("returns undefined cleanly on upload failure or timeout without blocking send", async () => {
    uploadMock.mockRejectedValueOnce(new Error("machine unreachable"));
    const file = new File([new Uint8Array(16)], "broken.png", { type: "image/png" });
    expect(await startOriginalUpload("att-err", "mac-1", file, "broken.png")).toBeUndefined();

    uploadMock.mockImplementationOnce(() => new Promise(() => {}));
    const slow = awaitOriginalPath("att-slow", "mac-1", { blob: file, name: "slow.png", timeoutMs: 250 });
    await vi.advanceTimersByTimeAsync(250);
    expect(await slow).toBeUndefined();
  });

  it("aborts in-flight uploads when cancelled or when credentials change", async () => {
    let seenSignal: AbortSignal | undefined;
    uploadMock.mockImplementationOnce((_mid: string, _file: File, opts: { signal?: AbortSignal }) => {
      seenSignal = opts.signal;
      return new Promise(() => {});
    });
    const file = new File([new Uint8Array(16)], "pic.png", { type: "image/png" });
    void startOriginalUpload("att-abort", "mac-1", file, "pic.png");
    expect(seenSignal?.aborted).toBe(false);
    cancelOriginalUpload("att-abort");
    expect(seenSignal?.aborted).toBe(true);

    uploadMock.mockImplementationOnce((_mid: string, _file: File, opts: { signal?: AbortSignal }) => {
      seenSignal = opts.signal;
      return new Promise(() => {});
    });
    void startOriginalUpload("att-cred", "mac-1", file, "pic.png");
    expect(seenSignal?.aborted).toBe(false);
    setPairedToken("tok-2");
    expect(seenSignal?.aborted).toBe(true);
  });

  it("supports one-shot upload for new-agent delivery and aborts when its signal fires", async () => {
    uploadMock.mockResolvedValueOnce({ path: "/home/demo/.persona/uploads/2026-12-27/once.png", name: "once.png", size: 8 });
    const blob = new Blob([new Uint8Array(8)], { type: "image/png" });
    expect(await uploadOriginalOnce("mac-1", blob, "once.png")).toBe("/home/demo/.persona/uploads/2026-12-27/once.png");

    let seenSignal: AbortSignal | undefined;
    uploadMock.mockImplementationOnce((_mid: string, _file: File, opts: { signal?: AbortSignal }) => {
      seenSignal = opts.signal;
      return new Promise(() => {});
    });
    const controller = new AbortController();
    const pending = uploadOriginalOnce("mac-1", blob, "cancel-me.png", { signal: controller.signal });
    expect(seenSignal?.aborted).toBe(false);
    controller.abort();
    expect(await pending).toBeUndefined();
    expect(seenSignal?.aborted).toBe(true);
  });
});
