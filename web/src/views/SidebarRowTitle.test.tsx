// An agent row with a tab's name or a pane's code keeps room for its title: the code follows the title and gives way
// first, and a tab with several panes (endRoom) leaves its source mark to its pane rows.
import { describe, expect, it, vi } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import type { Session } from "../lib/types";

// the sidebar's modules read the colour scheme and this browser's settings when they load
vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  const kept = new Map<string, string>();
  g.localStorage = { getItem: (k: string) => kept.get(k) ?? null, setItem: (k: string, v: string) => void kept.set(k, v), removeItem: (k: string) => void kept.delete(k) };
});

const { SessionRow } = await import("./Sidebar");

// a herdr pane: its source is "Terminal"
const s: Session = { machine_id: "mac", session_id: "s1", title: "整理发布说明", cwd: "/code", status: "idle", state: "idle", pane_id: "p1" };
const props = { s, k: "s:mac/s1", reg: () => () => {}, hover: () => {}, active: false, to: { name: "session", mid: "mac", sid: "s1" } as const, go: () => () => {} };
const titleOf = (html: string) => html.match(/<span class="([^"]*)">整理发布说明<\/span>/)?.[1] ?? "";

describe("a pinned direction row's title beside long metadata", () => {
  it("keeps a nonzero minimum while launcher, counts, and time metadata truncate first", () => {
    const html = renderToStaticMarkup(<SessionRow {...props} hint="Antigravity · Needs you 12 · 123 minutes ago" hintFull showState={false} keepTrailing onMenu={() => {}} />);
    expect(titleOf(html)).toContain("min-w-(--row-title-min)");
    const metadata = html.match(/<span class="([^"]*)">Antigravity · Needs you 12 · 123 minutes ago<\/span>/)?.[1] ?? "";
    expect(metadata).toContain("min-w-0");
    expect(metadata).toContain("shrink-[20]");
    expect(metadata).toContain("truncate");
    expect(metadata).not.toContain("shrink-0");
  });
  it("keeps the same named minimum when there is no trailing metadata, so no time or count can ever zero it", () => {
    const html = renderToStaticMarkup(<SessionRow {...props} hintFull showState={false} keepTrailing onMenu={() => {}} />);
    // (the title used to fall back to min-w-0 here, and a switched-machine capsule beside it crushed it to a blank row)
    expect(titleOf(html)).toContain("min-w-(--row-title-min)");
    expect(titleOf(html)).not.toContain("min-w-0");
  });
  it("keeps the same minimum on the title column when a draft adds a second line", () => {
    localStorage.setItem("draft:mac/s1", "unfinished");
    try {
      const html = renderToStaticMarkup(<SessionRow {...props} hint="Antigravity · Needs you 12 · 123 minutes ago" hintFull showState={false} keepTrailing onMenu={() => {}} />);
      expect(html).toContain('data-draft=""');
      // the column holds the title's line (the title, then any code after it) and the draft's line under it
      const column = html.match(/<span class="([^"]*)"><span class="flex min-w-0 items-baseline[^"]*"><span class="[^"]*truncate text-\[13px\][^"]*">整理发布说明<\/span><\/span><span data-row-line="true" data-draft=""/)?.[1] ?? "";
      expect(column).toContain("min-w-(--row-title-min)");
      expect(column).not.toContain("min-w-0");
    } finally {
      localStorage.removeItem("draft:mac/s1");
    }
  });
});

describe("an agent row's title with a prefix after it", () => {
  it("keeps its named minimum width on the title, and the code after it keeps up to 40% of the line", () => {
    const html = renderToStaticMarkup(<SessionRow {...props} prefix="release" prefixClass="min-w-0 truncate" />);
    // the title and the code after it share one line whose minimum is the title's room
    const line = html.match(/<span class="([^"]*)"><span class="[^"]*">整理发布说明<\/span><span class="[^"]*" style="[^"]*">release<\/span><\/span>/)?.[1] ?? "";
    expect(line).toContain("min-w-(--row-title-min)");
    expect(line).not.toContain("min-w-0");
    // the code comes after the title (the title is what a row is read by); a long title no longer squeezes it to
    // nothing: it does not shrink, and past 40% of the line it truncates (2026-12-02)
    expect(html.indexOf("整理发布说明")).toBeLessThan(html.indexOf(">release<"));
    const code = html.match(/<span class="([^"]*)" style="max-width:40%">release<\/span>/)?.[1] ?? "";
    expect(code).toContain("shrink-0");
    expect(code).not.toContain("shrink-[20]");
    expect(code).toContain("truncate");
    expect(titleOf(html)).toContain("truncate");
  });

  it("without a prefix it keeps the same named minimum as with one", () => {
    const html = renderToStaticMarkup(<SessionRow {...props} />);
    // the title always keeps room for a few characters (ROW_TITLE_MIN); a bare row is not the exception that collapsed
    expect(titleOf(html)).toContain("min-w-(--row-title-min)");
    expect(titleOf(html)).not.toContain("min-w-0");
  });

  it("draws no 终端 mark for a terminal pane, and a tab with several panes leaves a desktop mark to its pane rows", () => {
    // most rows are terminals: the row's end says when it last moved instead of a terminal mark on every row
    expect(renderToStaticMarkup(<SessionRow {...props} prefix="release" />)).not.toContain("data-source=");
    const desktop = { ...s, pane_id: undefined, space_kind: "codex_app", source_kind: "codex_history" };
    expect(renderToStaticMarkup(<SessionRow {...props} s={desktop} prefix="release" />)).toContain('data-source="desktop"');
    expect(renderToStaticMarkup(<SessionRow {...props} s={desktop} prefix="release" endRoom />)).not.toContain("data-source=");
  });
});
