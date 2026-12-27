// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { setPairedToken } from "../../lib/api";
import { clearConversationDeletions } from "../../lib/conversation-deleted";
import { resetOriginalUploadsForTests } from "../../lib/image-originals";
import { loadPages } from "../../lib/lazy-page";
import { applyCompleteSessions, reset } from "../../lib/store";
import { Composer, type Outgoing } from "../shell/chat/Composer";

const dummyRow = { machine_id: "mac", session_id: "s1", title: "Chat", cwd: "/work", status: "idle", state: "idle" } as never;

const fitMock = vi.fn();
vi.mock("../../lib/image-scale", () => ({
  fitPicture: (...args: unknown[]) => fitMock(...args),
}));

const uploadMock = vi.fn();
vi.mock("../../lib/file-ops", () => ({
  UPLOAD_ATTACHMENT_FEATURE: "upload_attachment",
  uploadAttachment: (...args: unknown[]) => uploadMock(...args),
}));

vi.mock("./DictationWave", () => ({ DictationWave: () => null }));
vi.mock("../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../ui/atoms")>()), toast: vi.fn() }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

beforeAll(async () => {
  await loadPages();
});

beforeEach(() => {
  fitMock.mockReset();
  uploadMock.mockReset();
  resetOriginalUploadsForTests();
  reset();
  setPairedToken("tok-composer");
  applyCompleteSessions([dummyRow], [], {
    features: ["upload_attachment"],
    machines: [{ id: "mac", name: "Mac", online: true, os: "darwin", arch: "arm64" } as never],
  });
  URL.createObjectURL = vi.fn(() => "blob:composer-orig");
  URL.revokeObjectURL = vi.fn();
  localStorage.clear();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  resetOriginalUploadsForTests();
  reset();
  setPairedToken("");
  clearConversationDeletions();
  host.remove();
});

async function pickFile(file: File) {
  const input = host.querySelector<HTMLInputElement>('input[type="file"]')!;
  Object.defineProperty(input, "files", { value: [file], configurable: true });
  await act(async () => {
    input.dispatchEvent(new Event("change", { bubbles: true }));
    await new Promise((r) => setTimeout(r, 20));
  });
  await act(async () => {
    await new Promise((r) => setTimeout(r, 20));
  });
}

describe("Composer original image preservation", () => {
  it("uploads the unmodified original for a compressed image and attaches original_path on send", async () => {
    fitMock.mockResolvedValueOnce({ mime: "image/jpeg", data: btoa("compressed") });
    uploadMock.mockResolvedValueOnce({ path: "/home/demo/.persona/uploads/2026-12-27/retina.png", name: "retina.png", size: 4096 });
    const sent: Outgoing[] = [];
    await act(async () => root.render(
      <Composer draftKey="mac/s1" machineId="mac" placeholder="" onSend={async (out) => { sent.push(out); return true; }} />,
    ));

    const file = new File([new Uint8Array(4096)], "retina.png", { type: "image/png" });
    await pickFile(file);
    expect(uploadMock).toHaveBeenCalledTimes(1);
    expect(uploadMock).toHaveBeenCalledWith("mac", file, expect.objectContaining({ dest: "attachment", name: "retina.png" }));

    const sendBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-composer.send")}"]`)!;
    await act(async () => {
      sendBtn.click();
      await new Promise((r) => setTimeout(r, 20));
    });
    expect(sent).toHaveLength(1);
    expect(sent[0].images).toEqual([{
      mime: "image/jpeg",
      data: btoa("compressed"),
      original_path: "/home/demo/.persona/uploads/2026-12-27/retina.png",
    }]);
  });

  it("skips duplicate original upload for a small unmodified image (originalPreserved: true)", async () => {
    fitMock.mockResolvedValueOnce({ mime: "image/png", data: btoa("small"), originalPreserved: true });
    const sent: Outgoing[] = [];
    await act(async () => root.render(
      <Composer draftKey="mac/s2" machineId="mac" placeholder="" onSend={async (out) => { sent.push(out); return true; }} />,
    ));

    const file = new File([new Uint8Array(128)], "tiny.png", { type: "image/png" });
    await pickFile(file);
    expect(uploadMock).not.toHaveBeenCalled();

    const sendBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-composer.send")}"]`)!;
    await act(async () => {
      sendBtn.click();
      await new Promise((r) => setTimeout(r, 20));
    });
    expect(sent).toHaveLength(1);
    expect(sent[0].images).toEqual([{ mime: "image/png", data: btoa("small") }]);
  });
});
