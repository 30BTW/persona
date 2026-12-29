import { expect, test } from "./fixtures/mock-hub";

// A conversation group's colored bar is never covered, and its rows stay in line with the rows outside it (#39536).
const AT = "2026-12-04T08:00:00Z";
const chat = (id: string, title: string, tags: string[] = []) => ({
  machine_id: "demo", session_id: id, title, tags, cwd: "", status: "idle", state: "idle", assistant: true, origin: "user", updated_at: AT, seen_at: AT,
});
const PROFILE = {
  machine_id: "demo", manager: "assistant", main: "main-chat", tasks: [], memory: [],
  conversation_groups_conditional: true, conversation_groups: [{ tag: "Travel", color: "blue" }],
  conversations: [
    chat("main-chat", "Main chat"), chat("kyoto", "Kyoto plans", ["Travel"]), chat("osaka", "Where to stay", ["Travel"]),
    chat("nara", "One day in Nara", ["Travel"]), chat("recipes", "Dinner recipes"),
  ],
};

for (const derived of [false, true]) {
  test(`the open chat's fill, hover and focus leave the group's bar whole (three-column sidebar: ${derived})`, async ({ openApp }) => {
    const page = await openApp({
      path: "/persona/osaka",
      storage: { "persona.labs.sidebar_derived_nav": derived ? "1" : "0" },
      apiOverride: (path) => (path === "/assistant" ? PROFILE : undefined),
    });
    const group = page.locator('[data-tag-group="Travel"]');
    await expect(group.locator('a[href^="/persona/osaka"]')).toHaveAttribute("aria-current", "page");
    const measured = () => page.evaluate(() => {
      const row = (id: string) => document.querySelector<HTMLElement>(`[data-sidebar-root] a[href^="/persona/${id}"]`)!;
      const title = (id: string) => {
        const words = document.createTreeWalker(row(id), NodeFilter.SHOW_TEXT);
        for (let n = words.nextNode(); n; n = words.nextNode()) if (n.textContent!.trim().length > 1) { const r = document.createRange(); r.selectNodeContents(n); return r.getBoundingClientRect().left; }
        return NaN;
      };
      const box = (e: Element) => { const { left, right, top, bottom } = e.getBoundingClientRect(); return { left, right, top, bottom }; };
      return {
        bar: box(document.querySelector("[data-tag-group-bar]")!),
        rows: ["kyoto", "osaka", "nara"].map((id) => box(row(id))),
        titles: ["kyoto", "osaka", "nara", "recipes"].map(title),
        outside: box(row("recipes")),
      };
    });
    const { bar, rows, titles, outside } = await measured();
    for (const r of rows) expect(r.left).toBeGreaterThanOrEqual(bar.right + 3);
    expect(bar.top).toBeLessThan(rows[0]!.top + 4);
    expect(bar.bottom).toBeGreaterThan(rows[2]!.bottom - 4);
    // the fill moves, the words do not
    for (const x of titles) expect(x).toBeCloseTo(titles[3]!, 1);
    expect(rows[0]!.right).toBeCloseTo(outside.right, 1);

    // a focus ring is drawn inside the row, clear of the bar and of the fold's clipping edge
    await page.locator('[data-sidebar-root] a[href^="/persona/kyoto"]').focus();
    await page.keyboard.press("Shift+Tab");
    await page.keyboard.press("Tab");
    const ring = await page.evaluate(() => { const s = getComputedStyle(document.activeElement!); return { style: s.outlineStyle, offset: Number.parseFloat(s.outlineOffset), width: Number.parseFloat(s.outlineWidth) }; });
    expect(ring.style).toBe("solid");
    expect(ring.offset + ring.width).toBeLessThanOrEqual(0);
  });
}

// Grouped leader chats with directionTree.directions children align status marks and titles with sibling rows (#45710).
const LAYOUT_OWNER = { kind: "hub_public", hub_scope: "demo-hub", manager_id: "assistant" };
const ORTHOGONAL_PROFILE = {
  machine_id: "demo",
  manager: "assistant",
  main: "main-chat",
  tasks: [],
  memory: [],
  leaders: ["lead-with-tasks", "lead-empty"],
  conversation_pins_orthogonal: true,
  conversation_groups_conditional: true,
  conversation_groups: [{ tag: "persona", color: "blue" }],
  conversations: [
    chat("main-chat", "Main chat"),
    chat("lead-with-tasks", "Prototype direction", ["persona"]),
    chat("lead-empty", "Quiet leader", ["persona"]),
    chat("plain-member", "New conversation", ["persona"]),
    chat("outside", "Dinner recipes"),
  ],
};
const ORTHOGONAL_TREE = {
  directions: [
    {
      id: "lead-with-tasks",
      name: "Prototype direction",
      running: true,
      counts: { working: 1, needs_you: 0, stuck: 0, review: 0 },
      tasks: [
        {
          id: "t-proto",
          title: "Build prototype",
          state: "working",
          agents: [{ machine_id: "demo", session_id: "worker-1", title: "Prototype worker", state: "working", agent: "codex" }],
        },
      ],
    },
    {
      id: "lead-empty",
      name: "Quiet leader",
      running: false,
      counts: { working: 0, needs_you: 0, stuck: 0, review: 0 },
      tasks: [],
    },
  ],
};
const layoutForIndent = (anchor: "disclosure" | "dot", rowUnits: number) => {
  const entries = [
    { id: "core/navigation.conversation-pinned-section", visibility: "pinned", binding: { hosts: ["web"] } },
    { id: "core/navigation.conversation-tag-groups", visibility: "pinned", binding: { hosts: ["web"] } },
    { id: "core/navigation.conversation-waiting-section", visibility: "pinned", binding: { hosts: ["web"] } },
    { id: "core/navigation.conversation-recent-section", visibility: "pinned", binding: { hosts: ["web"] } },
    { id: "core/navigation.conversation-direction-todos", visibility: "pinned", binding: { hosts: ["web"] } },
    { id: "core/navigation.conversation-view-all", visibility: "pinned", binding: { hosts: ["web"] } },
  ];
  const baseBucket = {
    scope: "global",
    region_id: "core/navigation.sidebar-conversations",
    limit: 5,
    entries,
  };
  const overrideBucket = {
    scope: "web:regular",
    region_id: "core/navigation.sidebar-conversations",
    indent: { heading_units: 0, row_units: rowUnits, anchor },
  };
  const choices = [
    {
      scope: "web:regular",
      region_id: "core/navigation.sidebar-conversations",
      min_heading_units: 0,
      max_heading_units: 4,
      default_heading_units: 0,
      min_row_units: 0,
      max_row_units: 8,
      default_row_units: 0,
      anchors: ["disclosure", "dot"],
      default_anchor: "disclosure",
    },
  ];
  return {
    layout: { owner: LAYOUT_OWNER, revision: "1", baseline: [baseBucket], overrides: [overrideBucket] },
    recommendation: { digest: "d", baseline: [baseBucket], indent_choices: choices },
  };
};

for (const derived of [false, true]) {
  for (const [anchor, rowUnits] of [["disclosure", 0], ["dot", 0], ["dot", 4]] as const) {
    test(`grouped leader with sub-Agent aligns dots and titles with siblings (three-column: ${derived}, anchor: ${anchor}, rowUnits: ${rowUnits})`, async ({ openApp }) => {
      const page = await openApp({
        path: "/persona/plain-member",
        features: ["ui_placements_v1", "direction_sessions"],
        hello: { ui_placements_owner: LAYOUT_OWNER },
        storage: {
          "persona.labs.sidebar_derived_nav": derived ? "1" : "0",
          ...(derived ? { "persona.sidebarPrimaryTab": "chats" } : {}),
        },
        apiOverride: (path) => {
          if (path === "/assistant") return ORTHOGONAL_PROFILE;
          if (path === "/assistant/directions/tree") return ORTHOGONAL_TREE;
          if (path === "/navigation/placements") return layoutForIndent(anchor, rowUnits);
          return undefined;
        },
      });
      const group = page.locator('[data-tag-group="persona"]');
      await expect(group.locator('[data-direction="lead-with-tasks"] button[aria-expanded]')).toBeVisible();
      await expect(group.locator('a[href^="/persona/plain-member"]')).toHaveAttribute("aria-current", "page");
      await expect(page.locator(`[data-sidebar-root] [data-conv-indent="${anchor}"]`).first()).toBeVisible();

      const measured = await page.evaluate(() => {
        const box = (e: Element) => {
          const { left, right, top, bottom } = e.getBoundingClientRect();
          return { left, right, top, bottom };
        };
        const rowLink = (id: string) => document.querySelector<HTMLElement>(`[data-sidebar-root] a[href^="/persona/${id}"]`)!;
        const rowContainer = (id: string) => rowLink(id).closest<HTMLElement>('[data-row-key]')!;
        const dotLeft = (id: string) => {
          const slot = rowLink(id).querySelector<HTMLElement>(":scope > span");
          return slot ? slot.getBoundingClientRect().left : NaN;
        };
        const titleLeft = (id: string) => {
          const words = document.createTreeWalker(rowLink(id), NodeFilter.SHOW_TEXT);
          for (let n = words.nextNode(); n; n = words.nextNode()) {
            if (n.textContent!.trim().length > 1) {
              const r = document.createRange();
              r.selectNodeContents(n);
              return r.getBoundingClientRect().left;
            }
          }
          return NaN;
        };
        const ids = ["lead-with-tasks", "lead-empty", "plain-member"] as const;
        return {
          bar: box(document.querySelector('[data-tag-group="persona"] [data-tag-group-bar]')!),
          rows: ids.map((id) => box(rowContainer(id))),
          dots: ids.map(dotLeft),
          titles: ids.map(titleLeft),
          outsideDot: dotLeft("outside"),
          outsideTitle: titleLeft("outside"),
          outsideRow: box(rowContainer("outside")),
        };
      });

      // All three rows in the group (expandable leader, non-expandable leader, plain member) share exact dot and title left X.
      for (const x of measured.dots) expect(x).toBeCloseTo(measured.dots[0]!, 1);
      for (const x of measured.titles) expect(x).toBeCloseTo(measured.titles[0]!, 1);
      // In dot anchor mode, group rows also align their dot and title columns with ungrouped rows outside the group.
      if (anchor === "dot") {
        expect(measured.dots[0]!).toBeCloseTo(measured.outsideDot, 1);
        expect(measured.titles[0]!).toBeCloseTo(measured.outsideTitle, 1);
      }
      // Every row highlight container stays clear to the right of the colored group bar and matches right edges.
      for (const r of measured.rows) {
        expect(r.left).toBeGreaterThanOrEqual(measured.bar.right + 3);
        expect(r.right).toBeCloseTo(measured.outsideRow.right, 1);
      }
      expect(measured.bar.top).toBeLessThan(measured.rows[0]!.top + 4);
      expect(measured.bar.bottom).toBeGreaterThan(measured.rows[2]!.bottom - 4);
    });
  }
}
