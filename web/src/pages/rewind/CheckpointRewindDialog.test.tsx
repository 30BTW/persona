// @vitest-environment jsdom
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { ApiError } from "../../lib/api";
import type { CheckpointPreview } from "../../lib/rewind";
import CheckpointRewindDialog from "./CheckpointRewindDialog";

const mocks = vi.hoisted(() => ({
  loadCheckpointPreview: vi.fn(),
}));

vi.mock("../../lib/rewind-checkpoints", async (original) => ({
  ...(await original<typeof import("../../lib/rewind-checkpoints")>()),
  loadCheckpointPreview: mocks.loadCheckpointPreview,
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("zh-Hans");
  vi.clearAllMocks();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
});

const settle = () => act(async () => {
  for (let i = 0; i < 6; i++) await new Promise((r) => setTimeout(r, 0));
});

async function show(node: ReactNode) {
  act(() => root.render(node));
  await settle();
}

const samplePreview = (overrides: Partial<CheckpointPreview> = {}): CheckpointPreview => ({
  turn: 2,
  ref: "refs/persona/checkpoints/s1/2",
  hash: "abc123",
  restore_count: 2,
  remove_count: 1,
  restore_files: ["src/app.ts", "src/util.ts"],
  remove_files: ["tmp/new.log"],
  limit: 50,
  truncated: false,
  ...overrides,
});

describe("CheckpointRewindDialog", () => {
  it("shows restored/removed files, safety backup notice, collapse toggle, and confirms rewind", async () => {
    mocks.loadCheckpointPreview.mockResolvedValue(samplePreview());
    const onConfirm = vi.fn(async () => {});
    const onClose = vi.fn();

    await show(
      <CheckpointRewindDialog
        open
        mid="m1"
        sid="s1"
        turn={2}
        changed={2}
        promptPreview="Revert the retry change"
        onConfirm={onConfirm}
        onClose={onClose}
      />,
    );

    expect(mocks.loadCheckpointPreview).toHaveBeenCalledWith("m1", "s1", 2, expect.any(AbortSignal));
    expect(document.querySelector("[data-checkpoint-rewind-safety]")?.textContent).toContain(t("rewind.checkpoint_preview_safety_note"));
    expect(document.querySelector("[data-checkpoint-restore-list]")?.textContent).toContain("src/app.ts");
    expect(document.querySelector("[data-checkpoint-remove-list]")?.textContent).toContain("tmp/new.log");

    // Collapsible file list
    const toggle = document.querySelector<HTMLButtonElement>("[data-checkpoint-preview-toggle]")!;
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    act(() => toggle.click());
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(document.querySelector("[data-checkpoint-preview-files]")).toBeNull();
    act(() => toggle.click());
    expect(document.querySelector("[data-checkpoint-preview-files]")).not.toBeNull();

    // Confirm triggers rewind and closes on success
    const confirmBtn = document.querySelector<HTMLButtonElement>('[data-testid="checkpoint-rewind-confirm"]')!;
    await act(async () => { confirmBtn.click(); });
    await settle();
    expect(onConfirm).toHaveBeenCalledTimes(1);
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("shows truncation notice when the backend truncates path samples", async () => {
    mocks.loadCheckpointPreview.mockResolvedValue(samplePreview({
      restore_count: 65,
      remove_count: 0,
      remove_files: [],
      limit: 50,
      truncated: true,
    }));

    await show(
      <CheckpointRewindDialog
        open
        mid="m1"
        sid="s1"
        turn={2}
        changed={65}
        promptPreview="Large edit"
        onConfirm={async () => {}}
        onClose={() => {}}
      />,
    );

    expect(document.querySelector("[data-checkpoint-preview-truncated]")?.textContent).toContain(
      t("rewind.checkpoint_preview_truncated", { limit: 50 }),
    );
  });

  it("gracefully falls back to turn/file count summary on older hubs or nodes", async () => {
    mocks.loadCheckpointPreview.mockResolvedValue(null);
    const onConfirm = vi.fn(async () => {});

    await show(
      <CheckpointRewindDialog
        open
        mid="m1"
        sid="s1"
        turn={3}
        changed={4}
        promptPreview="Fallback check"
        onConfirm={onConfirm}
        onClose={() => {}}
      />,
    );

    const fallback = document.querySelector("[data-checkpoint-preview-fallback]")?.textContent ?? "";
    expect(fallback).toContain(t("rewind.checkpoint_detail", { turn: 3, files: 4 }));
    const confirmBtn = document.querySelector<HTMLButtonElement>('[data-testid="checkpoint-rewind-confirm"]')!;
    expect(confirmBtn.disabled).toBe(false);
    await act(async () => { confirmBtn.click(); });
    await settle();
    expect(onConfirm).toHaveBeenCalledTimes(1);
  });

  it("shows retryable error when preview fails, while keeping confirm available", async () => {
    mocks.loadCheckpointPreview
      .mockRejectedValueOnce(new ApiError(502, "node timeout", {}))
      .mockResolvedValueOnce(samplePreview({ restore_count: 0, remove_count: 0, restore_files: [], remove_files: [] }));

    await show(
      <CheckpointRewindDialog
        open
        mid="m1"
        sid="s1"
        turn={2}
        changed={1}
        promptPreview="Retry preview"
        onConfirm={async () => {}}
        onClose={() => {}}
      />,
    );

    expect(document.querySelector("[data-checkpoint-preview-error]")?.textContent).toContain("node timeout");
    const retryBtn = document.querySelector<HTMLButtonElement>("[data-checkpoint-preview-error] button")!;
    act(() => retryBtn.click());
    await settle();
    expect(document.querySelector("[data-checkpoint-preview-empty]")?.textContent).toContain(
      t("rewind.checkpoint_preview_no_diff", { turn: 2 }),
    );
  });
});
