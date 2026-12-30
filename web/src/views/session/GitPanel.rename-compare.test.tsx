// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { GitCommit, GitFile, GitStatus } from "../../lib/files";
import { t } from "../../i18n";

vi.mock("../../lib/use-fs-live", () => ({ useFsLive: () => {} }));
vi.mock("../../lib/compare", async (original) => ({
  ...(await original<typeof import("../../lib/compare")>()),
  pdfUnits: vi.fn(async () => []),
}));

import { GitPanel } from "./GitPanel";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

type RecordedRequest = {
  url: URL;
  raw: string;
};

let requests: RecordedRequest[];
let blobHandler: (path: string | null, rev: string | null) => Response;
let statusResponse: GitStatus;
let showResponse: { commit: GitCommit; files: GitFile[]; diff: string; truncated: boolean };
let host: HTMLDivElement;
let root: Root;

const commit = (hash: string, subject = hash): GitCommit => ({
  hash,
  short: hash.slice(0, 7),
  subject,
  author: "Author",
});

const baseStatus = (files: GitFile[], commits: GitCommit[] = [commit("abc1234000000", "Rename asset")]): GitStatus => ({
  is_repo: true,
  root: "/projects/demo",
  branch: "main",
  head: commits[0],
  files,
  commits,
});

const flush = async () => {
  for (let i = 0; i < 8; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

const blobRequests = () =>
  requests
    .filter((r) => r.url.pathname.endsWith("/git/blob"))
    .map((r) => ({ path: r.url.searchParams.get("path"), rev: r.url.searchParams.get("rev") }));

const buttonByText = (text: string) =>
  [...host.querySelectorAll("button")].find(
    (b) => b.textContent?.trim() === text || b.getAttribute("aria-label") === text,
  );

beforeEach(() => {
  requests = [];
  blobHandler = (path, rev) =>
    Response.json({ path: `/cache/${rev?.replace("^", "-parent") ?? "unknown"}/${path ?? ""}`, missing: false });
  statusResponse = baseStatus([]);
  showResponse = {
    commit: commit("abc1234000000", "Rename asset"),
    files: [],
    diff: "",
    truncated: false,
  };
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const raw = String(input);
      const url = new URL(raw, "http://local.invalid");
      requests.push({ url, raw });
      if (url.pathname.endsWith("/git/status")) return Response.json(statusResponse);
      if (url.pathname.endsWith("/git/show")) return Response.json(showResponse);
      if (url.pathname.endsWith("/git/blob")) {
        return blobHandler(url.searchParams.get("path"), url.searchParams.get("rev"));
      }
      if (url.pathname.includes("/files/download")) {
        return new Response(new Uint8Array([1, 2, 3]), { status: 200 });
      }
      return Response.json({});
    }),
  );
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

async function mountPanel() {
  act(() => root.render(<GitPanel mid="computer" sid="session" cwd="/projects/demo" onClose={() => {}} />));
  await flush();
}

describe("GitPanel rename version compare (#4436)", () => {
  it("resolves HEAD using orig_path and INDEX using path for a staged renamed image", async () => {
    statusResponse = baseStatus([
      { path: "assets/new.png", orig_path: "assets/old.png", index: "R", worktree: ".", added: 0, deleted: 0, binary: true },
    ]);
    await mountPanel();

    act(() => host.querySelector<HTMLButtonElement>('button[title="assets/new.png"]')!.click());
    await flush();

    expect(blobRequests()).toEqual([
      { path: "assets/old.png", rev: "HEAD" },
      { path: "assets/new.png", rev: "INDEX" },
    ]);
    expect(host.textContent).not.toContain(t("session-files-compareview.not_in_version"));
  });

  it("resolves HEAD using orig_path and INDEX using path for a staged renamed document", async () => {
    statusResponse = baseStatus([
      { path: "docs/new.pdf", orig_path: "docs/old.pdf", index: "R", worktree: ".", added: 0, deleted: 0, binary: true },
    ]);
    await mountPanel();

    act(() => host.querySelector<HTMLButtonElement>('button[title="docs/new.pdf"]')!.click());
    await flush();

    expect(blobRequests()).toEqual([
      { path: "docs/old.pdf", rev: "HEAD" },
      { path: "docs/new.pdf", rev: "INDEX" },
    ]);
  });

  it("resolves parent commit using orig_path in CommitView for a renamed image", async () => {
    const hash = "abc1234000000";
    showResponse = {
      commit: commit(hash, "Rename a.png to b.png"),
      files: [
        { path: "assets/b.png", orig_path: "assets/a.png", index: "R", worktree: ".", added: 0, deleted: 0, binary: true },
      ],
      diff: "",
      truncated: false,
    };
    statusResponse = baseStatus([], [showResponse.commit]);
    await mountPanel();

    act(() => [...host.querySelectorAll("button")].find((b) => b.textContent?.includes("Rename a.png to b.png"))!.click());
    await flush();

    act(() => host.querySelector<HTMLButtonElement>('button[title="assets/b.png"]')!.click());
    await flush();

    expect(blobRequests()).toEqual([
      { path: "assets/a.png", rev: `${hash}^` },
      { path: "assets/b.png", rev: hash },
    ]);
  });

  it("uses new path for INDEX->WORKTREE and orig_path only for staged HEAD->INDEX on rename + unstaged edit", async () => {
    statusResponse = baseStatus([
      { path: "assets/new.png", orig_path: "assets/old.png", index: "R", worktree: "M", added: 0, deleted: 0, binary: true },
    ]);
    await mountPanel();

    act(() => host.querySelector<HTMLButtonElement>('button[title="assets/new.png"]')!.click());
    await flush();

    // Default scope when both staged and unstaged changes exist is unstaged (INDEX -> WORKTREE).
    expect(blobRequests()).toEqual([{ path: "assets/new.png", rev: "INDEX" }]);

    // Toggle to staged (HEAD -> INDEX): HEAD must read orig_path while INDEX reads new path.
    requests = [];
    act(() => buttonByText(t("session-gitpanel.staged"))!.click());
    await flush();
    expect(blobRequests()).toEqual([
      { path: "assets/old.png", rev: "HEAD" },
      { path: "assets/new.png", rev: "INDEX" },
    ]);

    // Toggle back to unstaged (INDEX -> WORKTREE): INDEX must keep reading new path.
    requests = [];
    act(() => buttonByText(t("session-gitpanel.unstaged"))!.click());
    await flush();
    expect(blobRequests()).toEqual([{ path: "assets/new.png", rev: "INDEX" }]);
  });

  it("falls back to path when orig_path is absent or empty", async () => {
    statusResponse = baseStatus([
      { path: "assets/renamed-no-orig.png", index: "R", worktree: ".", added: 0, deleted: 0, binary: true },
      { path: "assets/renamed-empty-orig.png", orig_path: "", index: "R", worktree: ".", added: 0, deleted: 0, binary: true },
    ]);
    await mountPanel();

    act(() => host.querySelector<HTMLButtonElement>('button[title="assets/renamed-no-orig.png"]')!.click());
    await flush();
    expect(blobRequests()).toEqual([
      { path: "assets/renamed-no-orig.png", rev: "HEAD" },
      { path: "assets/renamed-no-orig.png", rev: "INDEX" },
    ]);

    act(() => buttonByText(t("session-files-parts.back"))!.click());
    await flush();
    requests = [];

    act(() => host.querySelector<HTMLButtonElement>('button[title="assets/renamed-empty-orig.png"]')!.click());
    await flush();
    expect(blobRequests()).toEqual([
      { path: "assets/renamed-empty-orig.png", rev: "HEAD" },
      { path: "assets/renamed-empty-orig.png", rev: "INDEX" },
    ]);
  });

  it("surfaces an error UI and never fakes a missing version when reading orig_path is denied", async () => {
    statusResponse = baseStatus([
      { path: "assets/new.png", orig_path: "assets/old.png", index: "R", worktree: ".", added: 0, deleted: 0, binary: true },
    ]);
    blobHandler = (path, rev) => {
      if (rev === "HEAD" && path === "assets/old.png") {
        return new Response(JSON.stringify({ error: "permission denied" }), {
          status: 403,
          headers: { "Content-Type": "application/json" },
        });
      }
      return Response.json({ path: `/cache/${path ?? ""}`, missing: false });
    };
    await mountPanel();

    act(() => host.querySelector<HTMLButtonElement>('button[title="assets/new.png"]')!.click());
    await flush();

    expect(blobRequests()).toEqual([
      { path: "assets/old.png", rev: "HEAD" },
      { path: "assets/new.png", rev: "INDEX" },
    ]);
    expect(host.textContent).toContain(t("session-files-compareview.versions_failed"));
    expect(host.textContent).toContain("permission denied");
    expect(host.textContent).not.toContain(t("session-files-compareview.not_in_version"));
  });

  it("keeps ordinary non-rename comparisons using path for both sides", async () => {
    statusResponse = baseStatus([
      { path: "assets/logo.png", index: "M", worktree: ".", added: 0, deleted: 0, binary: true },
    ]);
    await mountPanel();

    act(() => host.querySelector<HTMLButtonElement>('button[title="assets/logo.png"]')!.click());
    await flush();

    expect(blobRequests()).toEqual([
      { path: "assets/logo.png", rev: "HEAD" },
      { path: "assets/logo.png", rev: "INDEX" },
    ]);
  });
});
