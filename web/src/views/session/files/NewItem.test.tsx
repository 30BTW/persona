// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../../i18n";
import { makeFolder, writeTextFile } from "../../../lib/file-ops";
import { NewItemDialog } from "./NewItem";

vi.mock("../../../lib/file-ops", async (orig) => ({
  ...(await orig<typeof import("../../../lib/file-ops")>()),
  makeFolder: vi.fn(),
  writeTextFile: vi.fn(),
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const button = (label: string) =>
  [...document.querySelectorAll("button")].find((el) => el.textContent?.trim() === label) as HTMLButtonElement | undefined;

beforeEach(() => {
  vi.resetAllMocks();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
});

describe("NewItemDialog", () => {
  it("prevents rapid double-submit via Enter or button clicks from creating duplicate files", async () => {
    let resolveWrite!: () => void;
    vi.mocked(writeTextFile).mockImplementation(() => new Promise((r) => { resolveWrite = () => r({ revision: "r1" } as never); }));
    const onClose = vi.fn();
    const onMade = vi.fn();

    await act(async () => {
      root.render(
        <NewItemDialog mid="m1" cwd="/work" dir="/work/src" folderName="src" kind="text" onClose={onClose} onMade={onMade} />,
      );
    });

    const form = document.querySelector("form")!;
    const createBtn = button(t("files-new.create"))!;
    await act(async () => {
      form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
      createBtn.click();
    });
    expect(writeTextFile).toHaveBeenCalledTimes(1);

    await act(async () => { resolveWrite(); });
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(onMade).toHaveBeenCalledTimes(1);
  });

  it("suppresses onClose and onMade when creation settles after unmount", async () => {
    let resolveFolder!: () => void;
    vi.mocked(makeFolder).mockImplementation(() => new Promise((r) => { resolveFolder = () => r(undefined as never); }));
    const onClose = vi.fn();
    const onMade = vi.fn();

    await act(async () => {
      root.render(
        <NewItemDialog mid="m1" cwd="/work" dir="/work/src" folderName="src" kind="folder" onClose={onClose} onMade={onMade} />,
      );
    });

    await act(async () => { button(t("files-new.create"))!.click(); });
    act(() => root.unmount());
    await act(async () => { resolveFolder(); });

    expect(onClose).not.toHaveBeenCalled();
    expect(onMade).not.toHaveBeenCalled();
  });

  it("fences stale completion and errors when target directory or machine changes mid-flight", async () => {
    let resolveFirst!: () => void;
    let rejectFirst!: (err: Error) => void;
    vi.mocked(makeFolder)
      .mockImplementationOnce(() => new Promise((r) => { resolveFirst = () => r(undefined as never); }))
      .mockImplementationOnce(() => new Promise((_r, rej) => { rejectFirst = rej; }));
    const onClose = vi.fn();
    const onMade = vi.fn();

    await act(async () => {
      root.render(
        <NewItemDialog mid="m1" cwd="/work" dir="/work/a" folderName="a" kind="folder" onClose={onClose} onMade={onMade} />,
      );
    });
    await act(async () => { button(t("files-new.create"))!.click(); });

    // Target switches to machine m2 / dir /work/b while m1's creation is still pending.
    await act(async () => {
      root.render(
        <NewItemDialog mid="m2" cwd="/work" dir="/work/b" folderName="b" kind="folder" onClose={onClose} onMade={onMade} />,
      );
    });
    await act(async () => { resolveFirst(); });
    expect(onClose).not.toHaveBeenCalled();
    expect(onMade).not.toHaveBeenCalled();

    // User submits in m2, then target switches again before m2 fails: stale error must not appear.
    await act(async () => { button(t("files-new.create"))!.click(); });
    expect(makeFolder).toHaveBeenCalledTimes(2);
    await act(async () => {
      root.render(
        <NewItemDialog mid="m3" cwd="/work" dir="/work/c" folderName="c" kind="folder" onClose={onClose} onMade={onMade} />,
      );
    });
    await act(async () => { rejectFirst(new Error("permission denied")); });
    expect(document.querySelector('[role="alert"]')).toBeNull();
  });
});
