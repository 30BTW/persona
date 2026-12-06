// @vitest-environment jsdom
// A connector's outward write (a GitHub comment) on its approval card (#24195): the hub's sentence a few lines of it,
// never a box scrolling inside the card. Marked `format: "markdown"` it is drawn as the comment will read, strictly (a
// link shows its host, a picture is not loaded); unmarked, it stays the literal text it is.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import type { Interaction } from "../../lib/types";
import { forgetMarkdown } from "../../ui/markdown-cache";
import { PermissionCard } from "./PermissionCard";

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {},
    addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const SUMMARY = [
  "在 GitHub 上评论 example-org/example-repo#12「Rows show a picture」：", // i18n-ignore: the hub's own words
  "",
  "Decision: a row shows the picture of the **latest actor other than you**. See [the notes](https://docs.example/rows).",
  "",
  "![chart](https://tracker.example/chart.png)",
].join("\n");
const comment: Interaction = {
  id: "ix_comment", machine_id: "hub", session_id: "main", kind: "permission", tool_name: "github_comment",
  summary: SUMMARY, outward_write: true, decision_class: "outward",
  tool_input: { repo: "example-org/example-repo", number: 12, body: "Decision: …" },
};

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  forgetMarkdown();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

const draw = async (ix: Interaction) => {
  await act(async () => root.render(<PermissionCard ix={ix} />));
  await act(async () => { await vi.dynamicImportSettled(); });
};

describe("an outward write's text on its approval card (#24195)", () => {
  it("is drawn as the comment will read when the hub says it is Markdown, hiding nothing that goes out", async () => {
    await draw({ ...comment, format: "markdown" });
    const text = host.querySelector<HTMLElement>("[data-approval-context]")!;
    expect(text.querySelector("strong")?.textContent).toBe("latest actor other than you");
    expect(text.textContent).not.toContain("**");
    expect(text.querySelector("[data-outward-host]")?.textContent).toBe(" (docs.example)");
    expect(text.querySelector("img")).toBeNull();
    expect(text.querySelector("[data-outward-image]")).not.toBeNull();
  });

  it("stays its literal text without the mark, in no box that scrolls inside the card", async () => {
    await draw(comment);
    const text = host.querySelector<HTMLElement>("[data-approval-context]")!;
    expect(text.textContent).toContain("**latest actor other than you**");
    expect(host.querySelector("pre")).toBeNull();
    for (const el of host.querySelectorAll<HTMLElement>("[data-card] *, [data-approval-context], [data-approval-context] *")) {
      expect(el.className).not.toMatch(/overflow-(y-)?auto|overflow-scroll/);
    }
  });
});
