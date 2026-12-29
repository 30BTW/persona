// @vitest-environment jsdom
// The buttons each kind of link panel really draws, by name, count and order. A placement the header does not know must
// never turn into another button: Contents and Comments once came out as two more "Copy link" (#45619).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { placedEntries, placeEntries } from "../../test/placed-entries";
import { LinkPanel } from "./LinkPanel";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const REGION = "core/web-and-document-preview.toolbar";
const COPY = "core/web-and-document-preview.copy-link";
const OPEN = "core/web-and-document-preview.open-tab";

const DOC = "https://example.feishu.cn/docx/Toolbar1";
const MOMENT = "https://example.feishu.cn/client/moments/detail?postId=12345";
const PAGE = "https://example.com/guide";

/** A hub from before Contents, Comments and Reload had entries: its resolved answer names only the first two. */
function olderHub(limit?: number): PublicPlacements {
  const resolved = ["web:regular", "web:compact"].map((scope) => ({
    scope, region_id: REGION, count_rule: "overflow", ...(limit === undefined ? {} : { limit }),
    entries: [{ id: COPY, visibility: "more", source: "released" }, { id: OPEN, visibility: "pinned", source: "released" }],
  }));
  return { ...placedEntries({}), resolved } as unknown as PublicPlacements;
}

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  vi.stubGlobal("matchMedia", (media: string) => ({ matches: false, media, addEventListener() {}, removeEventListener() {} }));
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  localStorage.clear();
  vi.stubGlobal("fetch", vi.fn(async (url: string) => {
    let body: unknown = {};
    if (url.includes("/documents/read?")) body = { title: "Plan", markdown: "# Goals\n\nWhy.\n\n## Steps\n\nHow." };
    else if (url.includes("/documents/comments")) body = { threads: [] };
    else if (url.includes("/moments/posts/12345/comments")) body = { comments: [] };
    else if (url.includes("/moments/posts/12345")) body = { id: "12345", userName: "Sample", content: { text: "Post" } };
    return { ok: true, status: 200, text: async () => JSON.stringify(body), headers: new Headers() };
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  document.body.innerHTML = "";
  vi.unstubAllGlobals();
});

const names = (scope: ParentNode, selector: string) =>
  [...scope.querySelectorAll(selector)].map((el) => el.getAttribute("aria-label") ?? el.textContent ?? "");

async function draw(url: string, placements: PublicPlacements | undefined) {
  // The first render already has layout data, so the hook count stays the same when it goes away.
  placeEntries({}).mockReturnValue(placements);
  act(() => root.render(<LinkPanel url={url} title="Guide" onClose={() => {}} />));
  for (let i = 0; i < 10; i++) await act(async () => { await Promise.resolve(); });
  const header = names(host, "header button");
  const more = host.querySelector<HTMLButtonElement>(`header button[aria-label="${t("link-linkpanel.more")}"]`);
  if (more) act(() => more.click());
  return { header, menu: names(document, '[role="menuitem"]') };
}

const copy = t("link-linkpanel.copy_link");
const openTab = t("link-linkpanel.open_tab");
const more = t("link-linkpanel.more");
const reload = t("link-linkpanel.reload");
const close = t("sidepanel.close");
const panels = [
  { name: "document", url: DOC, own: [t("link-linkpanel.outline"), t("link-linkpanel.comments"), t("link-linkpanel.context_whole")], opens: true, reloads: [reload] },
  { name: "Moments post", url: MOMENT, own: [t("link-linkpanel.post_as_context")], opens: true, reloads: [reload] },
  // An ordinary page opens from the button in its body, not from its header.
  { name: "ordinary page", url: PAGE, own: [], opens: false, reloads: [] },
];

describe.each(panels)("the header of a $name", ({ url, own, opens, reloads }) => {
  const pinnedOpen = opens ? [openTab] : [];
  it.each([
    ["without layout data", () => undefined],
    ["on an older hub", () => olderHub()],
    ["with nothing placed", () => placedEntries({})],
  ])("draws each button once, %s", async (_, placements) => {
    expect(await draw(url, placements())).toEqual({ header: [...own, ...pinnedOpen, more, close], menu: [copy, ...reloads] });
  });

  it("draws each button once when another entry was moved", async () => {
    expect(await draw(url, placedEntries({ [OPEN]: "more" }))).toEqual({ header: [...own, more, close], menu: [copy, openTab, ...reloads] });
  });

  it("draws Copy link exactly once when it is pinned", async () => {
    expect(await draw(url, placedEntries({ [COPY]: "pinned" }))).toEqual({
      header: [...own, copy, ...pinnedOpen, ...(reloads.length ? [more] : []), close], menu: reloads,
    });
  });

  it("neither repeats nor loses a button past the limit", async () => {
    expect(await draw(url, olderHub(0))).toEqual({ header: [...own, more, close], menu: [openTab, copy, ...reloads] });
    act(() => root.render(null));
    expect(await draw(url, olderHub(1))).toEqual({ header: [...own, ...pinnedOpen, more, close], menu: [copy, ...reloads] });
  });
});
