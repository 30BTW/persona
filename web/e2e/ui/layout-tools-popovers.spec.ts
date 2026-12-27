import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { expect, test } from "./fixtures/mock-hub";
import { expectInsideViewport } from "./fixtures/assertions";

const OWNER = { kind: "hub_public", hub_scope: "hub-demo", manager_id: "m-owner" } as const;
const HEADER = "core/conversation.header";
const TASKS = "core/conversation.tasks";
const FILES = "core/conversation.files";
const FEATURES = [
  "ui_placements_v1",
  "ui_placements_entry_presentation_v1",
  "ui_placements_resolved_v1",
  "ui_placements_templates_v1",
];

type Vis = "pinned" | "more" | "hidden";
type ScopeKey = "web:regular" | "web:compact";

const BASELINE: Record<string, Vis> = { [TASKS]: "pinned", [FILES]: "pinned" };
const COMPACT_TEMPLATE: Record<string, Vis> = { [TASKS]: "pinned", [FILES]: "more" };

function createMockPlacementsHub({ templates = true }: { templates?: boolean } = {}) {
  let revision = 1;
  let mode: "standard" | "compact" | "custom" = "standard";
  const overrides: Record<ScopeKey, Record<string, Vis>> = {
    "web:regular": {},
    "web:compact": {},
  };
  const patches: Array<{ revision: string; operations: Array<Record<string, unknown>> }> = [];

  const valuesFor = (scope: ScopeKey): Record<string, Vis> => {
    const base = mode === "compact" ? COMPACT_TEMPLATE : BASELINE;
    return { ...base, ...overrides[scope] };
  };

  const bucketFor = (scope: ScopeKey, values: Record<string, Vis>, source: "default" | "override" = "default") => ({
    scope,
    region_id: HEADER,
    count_rule: "overflow",
    entries: Object.entries(values).map(([id, visibility]) => ({
      id,
      visibility,
      source: overrides[scope][id] ? "override" : source,
    })),
  });

  const wireEntries = (values: Record<string, Vis>) =>
    Object.entries(values).map(([id, visibility]) => ({
      id,
      visibility,
      binding: { hosts: ["web"] },
    }));

  const overrideBuckets = () =>
    (["web:regular", "web:compact"] as const)
      .filter((scope) => Object.keys(overrides[scope]).length > 0)
      .map((scope) => ({
        scope,
        region_id: HEADER,
        entries: Object.entries(overrides[scope]).map(([id, visibility]) => ({ id, visibility })),
      }));

  const view = () => {
    const regularVals = valuesFor("web:regular");
    const compactVals = valuesFor("web:compact");
    const hasCustom =
      Object.keys(overrides["web:regular"]).length > 0 || Object.keys(overrides["web:compact"]).length > 0;
    return {
      layout: {
        owner: OWNER,
        revision: `r${revision}`,
        baseline: [{ scope: "global", region_id: HEADER, entries: wireEntries(BASELINE) }],
        overrides: overrideBuckets(),
      },
      recommendation: {
        digest: "d1",
        baseline: [{ scope: "global", region_id: HEADER, entries: wireEntries(BASELINE) }],
      },
      effective: [
        { scope: "web:regular", region_id: HEADER, entries: wireEntries(regularVals) },
        { scope: "web:compact", region_id: HEADER, entries: wireEntries(compactVals) },
      ],
      resolved: [bucketFor("web:regular", regularVals), bucketFor("web:compact", compactVals)],
      ...(templates ? { web_template: { mode, has_custom: hasCustom } } : {}),
    };
  };

  const api = (req: { path: string; method: string; body: unknown; search: string }) => {
    if (req.path !== "/navigation/placements") return undefined;
    if (req.method === "GET") {
      const base = view();
      if (new URLSearchParams(req.search).get("templates") === "layouts") {
        return {
          body: {
            ...base,
            web_template: {
              ...base.web_template,
              standard: [
                bucketFor("web:regular", BASELINE, "default"),
                bucketFor("web:compact", BASELINE, "default"),
              ],
              compact: [
                bucketFor("web:regular", COMPACT_TEMPLATE, "override"),
                bucketFor("web:compact", COMPACT_TEMPLATE, "override"),
              ],
            },
          },
        };
      }
      return { body: base };
    }
    if (req.method === "PATCH") {
      const patch = req.body as { revision: string; operations: Array<Record<string, unknown>> };
      patches.push(patch);
      for (const op of patch.operations) {
        if (op.op === "switch_template") {
          mode = op.template as "standard" | "compact" | "custom";
        } else if (op.op === "set_visibility") {
          const target = op.target as { scope?: string; id?: string };
          const scope = target.scope === "web:compact" ? "web:compact" : "web:regular";
          if (target.id) overrides[scope][target.id] = op.visibility as Vis;
          mode = "custom";
        } else if (op.op === "clear_override") {
          const target = op.target as { scope?: string; id?: string };
          const scope = target.scope === "web:compact" ? "web:compact" : "web:regular";
          if (target.id) delete overrides[scope][target.id];
        }
      }
      revision += 1;
      const next = view();
      return { body: { layout: next.layout } };
    }
    return undefined;
  };

  return { api, patches, overrides };
}

function maybeSaveShot(page: import("@playwright/test").Page, name: string) {
  const dir = process.env.LAYOUT_SHOTS_DIR;
  if (!dir) return Promise.resolve();
  mkdirSync(dir, { recursive: true });
  return page.screenshot({ path: join(dir, `${name}.png`) });
}

test.describe("Interface Layout tools menu popovers and dialogs", () => {
  test("Layout history popover stays inside viewport and Restore this version is clickable across 1440, 1920, and 390 px in light and dark themes", async ({
    openApp,
  }) => {
    test.setTimeout(90_000);
    const cases = [
      { label: "1440-light", theme: "light" as const, viewport: { width: 1440, height: 900 } },
      { label: "1440-dark", theme: "dark" as const, viewport: { width: 1440, height: 900 } },
      { label: "1920-light", theme: "light" as const, viewport: { width: 1920, height: 1080 } },
      { label: "1920-dark", theme: "dark" as const, viewport: { width: 1920, height: 1080 } },
      { label: "390-light", theme: "light" as const, viewport: { width: 390, height: 844 } },
      { label: "390-dark", theme: "dark" as const, viewport: { width: 390, height: 844 } },
    ];

    for (const c of cases) {
      const hub = createMockPlacementsHub();
      const page = await openApp({
        path: "/settings?tab=interface-layout",
        theme: c.theme,
        viewport: c.viewport,
        features: FEATURES,
        hello: { ui_placements_owner: OWNER },
        api: hub.api,
      });

      const toolsTrigger = page.getByTestId("uil-tools-trigger");
      await expect(toolsTrigger).toBeVisible();

      // Make one real edit so Layout history records a pre_edit baseline snapshot.
      const tasksMoreBtn = page.locator(
        `[data-feed-slot="${HEADER}"] [data-vis-btn="${TASKS}:more"], [data-feed-slot="${HEADER}"] [data-entry-vis-btn="${TASKS}:more"]`,
      ).first();
      await tasksMoreBtn.scrollIntoViewIfNeeded();
      await tasksMoreBtn.click();
      await expect(tasksMoreBtn).toHaveAttribute("aria-pressed", "true");

      // Scroll topbar back into view and open "…" › Layout history.
      await toolsTrigger.scrollIntoViewIfNeeded();
      await toolsTrigger.click();
      await page.getByTestId("uil-history-trigger").click();

      const popover = page.getByTestId("uil-history-popover");
      const restoreBtn = popover.locator("[data-history-restore]").first();
      await expect(popover).toBeVisible();
      await expect(popover.locator(".uil-history-list")).toBeVisible();
      await expect(restoreBtn).toBeVisible();
      await maybeSaveShot(page, `history-${c.label}`);

      const metrics = await popover.evaluate((el) => {
        const rect = el.getBoundingClientRect();
        const cs = getComputedStyle(el);
        const header = el.querySelector<HTMLElement>(".uil-pop-header")?.getBoundingClientRect() ?? null;
        const list = el.querySelector<HTMLElement>(".uil-history-list")?.getBoundingClientRect() ?? null;
        const btn = el.querySelector<HTMLElement>("[data-history-restore]");
        const btnRect = btn?.getBoundingClientRect() ?? null;
        const hitEl = btnRect
          ? document.elementFromPoint(btnRect.left + btnRect.width / 2, btnRect.top + btnRect.height / 2)
          : null;
        return {
          window: [window.innerWidth, window.innerHeight],
          popover: [Math.round(rect.left), Math.round(rect.top), Math.round(rect.right), Math.round(rect.bottom)],
          flexDirection: cs.flexDirection,
          headerBottom: header ? Math.round(header.bottom) : null,
          listTop: list ? Math.round(list.top) : null,
          button: btnRect
            ? [Math.round(btnRect.left), Math.round(btnRect.top), Math.round(btnRect.right), Math.round(btnRect.bottom)]
            : null,
          hitMatchesButton: Boolean(btn && hitEl && (hitEl === btn || btn.contains(hitEl))),
        };
      });
      if (process.env.LAYOUT_METRICS_LOG) {
        console.log(`METRICS ${c.label}:`, JSON.stringify(metrics));
      }

      await expectInsideViewport(popover);
      expect(metrics.flexDirection, `${c.label}: history popover must stack vertically`).toBe("column");
      expect(metrics.headerBottom, `${c.label}: header must sit above history list`).not.toBeNull();
      expect(metrics.listTop, `${c.label}: history list must sit below header`).not.toBeNull();
      expect(metrics.listTop!).toBeGreaterThanOrEqual(metrics.headerBottom! - 2);

      await expectInsideViewport(restoreBtn);
      expect(metrics.hitMatchesButton, `${c.label}: Restore button center must be unobstructed and hit-testable`).toBe(true);

      const patchCountBefore = hub.patches.length;
      await restoreBtn.click();
      await expect.poll(() => hub.patches.length).toBeGreaterThan(patchCountBefore);

      const tasksPinnedBtn = page.locator(
        `[data-feed-slot="${HEADER}"] [data-vis-btn="${TASKS}:pinned"], [data-feed-slot="${HEADER}"] [data-entry-vis-btn="${TASKS}:pinned"]`,
      ).first();
      await expect(tasksPinnedBtn).toHaveAttribute("aria-pressed", "true");
    }
  });

  test("Sibling popovers and dialogs opened from the tools menu stay inside viewport and keep reassurance styles", async ({
    openApp,
  }) => {
    test.setTimeout(60_000);
    const viewports = [
      { label: "1440-light", theme: "light" as const, viewport: { width: 1440, height: 900 } },
      { label: "390-dark", theme: "dark" as const, viewport: { width: 390, height: 844 } },
    ];

    for (const v of viewports) {
      const hub = createMockPlacementsHub();
      const page = await openApp({
        path: "/settings?tab=interface-layout",
        theme: v.theme,
        viewport: v.viewport,
        features: FEATURES,
        hello: { ui_placements_owner: OWNER },
        api: hub.api,
      });

      const toolsTrigger = page.getByTestId("uil-tools-trigger");
      await expect(toolsTrigger).toBeVisible();

      // Make one edit so Copy to… has a syncable diff and displays the reassurance banner.
      const tasksMoreBtn = page.locator(
        `[data-feed-slot="${HEADER}"] [data-vis-btn="${TASKS}:more"], [data-feed-slot="${HEADER}"] [data-entry-vis-btn="${TASKS}:more"]`,
      ).first();
      await tasksMoreBtn.scrollIntoViewIfNeeded();
      await tasksMoreBtn.click();
      await expect(tasksMoreBtn).toHaveAttribute("aria-pressed", "true");

      // 1. Tools menu itself
      await toolsTrigger.scrollIntoViewIfNeeded();
      await toolsTrigger.click();
      const toolsMenu = page.getByTestId("uil-tools-menu");
      await expectInsideViewport(toolsMenu);

      // 2. Differences between Standard and Compact dialog
      await page.getByTestId("uil-template-diff-trigger").click();
      const templateDiff = page.getByTestId("uil-template-diff");
      await expectInsideViewport(templateDiff);
      await expect(templateDiff.locator("tbody tr")).not.toHaveCount(0);
      await maybeSaveShot(page, `template-diff-${v.label}`);
      await page.keyboard.press("Escape");
      await expect(templateDiff).toBeHidden();

      // 3. Copy to… submenu and Copy diff confirmation dialog
      await toolsTrigger.click();
      await page.getByTestId("uil-copy-scope-trigger").click();
      const copyMenu = page.getByTestId("uil-copy-menu");
      await expectInsideViewport(copyMenu);
      await maybeSaveShot(page, `copy-menu-${v.label}`);

      await copyMenu.locator("[data-copy-target]").first().click();
      const copyDialog = page.getByTestId("uil-copy-diff-dialog");
      await expectInsideViewport(copyDialog);
      const copyReassurance = copyDialog.locator(".uil-restore-reassurance");
      await expect(copyReassurance).toBeVisible();
      const copyReassuranceStyle = await copyReassurance.evaluate((el) => {
        const cs = getComputedStyle(el);
        return { display: cs.display, paddingTop: parseFloat(cs.paddingTop), bg: cs.backgroundColor };
      });
      expect(copyReassuranceStyle.display).toBe("flex");
      expect(copyReassuranceStyle.paddingTop).toBeGreaterThan(0);
      expect(copyReassuranceStyle.bg).not.toBe("rgba(0, 0, 0, 0)");
      await maybeSaveShot(page, `copy-dialog-${v.label}`);
      await page.keyboard.press("Escape");
      await expect(copyDialog).toBeHidden();

      // 4. Export layout dialog
      await toolsTrigger.click();
      await page.getByTestId("uil-export-layout-trigger").click();
      const exportDialog = page.getByTestId("uil-export-dialog");
      await expectInsideViewport(exportDialog);
      await maybeSaveShot(page, `export-dialog-${v.label}`);
      await page.keyboard.press("Escape");
      await expect(exportDialog).toBeHidden();

      // 5. Import layout dialog + parsed preview reassurance style
      await toolsTrigger.click();
      await page.getByTestId("uil-import-layout-trigger").click();
      const importDialog = page.getByTestId("uil-import-dialog");
      await expectInsideViewport(importDialog);
      const sampleExport = JSON.stringify({
        schema: "persona.ui-layout.v1",
        version: 1,
        exported_at: "2026-12-28T00:00:00Z",
        source_scope: "web:regular",
        scopes: {
          "web:regular": {
            regions: [
              {
                region_id: HEADER,
                entries: [{ id: FILES, visibility: "hidden" }],
              },
            ],
          },
        },
      });
      await page.getByTestId("uil-import-textarea").fill(sampleExport);
      const importReassurance = page.getByTestId("uil-import-reassurance");
      await expect(importReassurance).toBeVisible();
      const importReassuranceStyle = await importReassurance.evaluate((el) => {
        const cs = getComputedStyle(el);
        return { display: cs.display, paddingTop: parseFloat(cs.paddingTop), bg: cs.backgroundColor };
      });
      expect(importReassuranceStyle.display).toBe("flex");
      expect(importReassuranceStyle.paddingTop).toBeGreaterThan(0);
      expect(importReassuranceStyle.bg).not.toBe("rgba(0, 0, 0, 0)");
      await maybeSaveShot(page, `import-dialog-${v.label}`);
      await page.keyboard.press("Escape");
      await expect(importDialog).toBeHidden();
    }
  });

  test("Timeline takeover confirmation dialog stays inside viewport and keeps preset group/row styles", async ({
    openApp,
  }) => {
    test.setTimeout(60_000);
    const tlCatalog = [
      { class_id: "supervision", hosts: ["web"], default_position: "inside" },
      { class_id: "conversation_relay", hosts: ["web"], default_position: "inside" },
      { class_id: "mode_change", hosts: ["web"], default_position: "outside" },
    ];
    const tlBaseline = {
      scope: "global",
      entries: tlCatalog.map((c) => ({ class_id: c.class_id, position: c.default_position })),
      initial_disclosure: "collapsed",
      grouping: "adjacent",
      style: "compact",
    };
    const processBucket = {
      scope: "web:regular",
      region_id: "core/message.process-blocks",
      entries: [
        { id: "core/message.background-activity", visibility: "hidden", binding: { hosts: ["web"] } },
        { id: "core/message.thinking-block", visibility: "pinned", binding: { hosts: ["web"] } },
        { id: "core/message.work-steps", visibility: "pinned", binding: { hosts: ["web"] } },
        { id: "core/message.answer-body", visibility: "pinned", binding: { hosts: ["web"] } },
      ],
    };

    const viewports = [
      { label: "1440-light", theme: "light" as const, viewport: { width: 1440, height: 900 } },
      { label: "390-dark", theme: "dark" as const, viewport: { width: 390, height: 844 } },
    ];

    for (const v of viewports) {
      const scope = v.viewport.width < 768 ? "web:compact" : "web:regular";
      const page = await openApp({
        path: "/settings?tab=interface-layout",
        theme: v.theme,
        viewport: v.viewport,
        features: [...FEATURES, "ui_placements_timeline_v2"],
        hello: { ui_placements_owner: OWNER },
        api: (req) => {
          if (req.path !== "/navigation/placements" || req.method !== "GET") return undefined;
          return {
            body: {
              layout: {
                owner: OWNER,
                revision: "r1",
                baseline: [processBucket],
                overrides: [],
                timeline: { adopted: false, baseline: [], overrides: [] },
              },
              recommendation: {
                digest: "d-tl-1",
                baseline: [processBucket],
                timeline: {
                  catalog: tlCatalog,
                  baseline: [tlBaseline],
                  disclosures: ["collapsed", "expanded"],
                  groupings: ["adjacent", "same_class", "single"],
                  styles: ["compact", "card"],
                },
              },
              effective: [{ ...processBucket, scope }],
              effective_timeline: [
                {
                  scope,
                  entries: tlCatalog.map((c) => ({ class_id: c.class_id, position: c.default_position })),
                  initial_disclosure: "collapsed",
                  grouping: "adjacent",
                  style: "compact",
                },
              ],
            },
          };
        },
      });

      await page.getByTestId("uil-scene-trigger").click();
      await page.locator('[data-scene-btn="timeline"]').click();
      const posBtn = page.locator('[data-tl-pos-btn="supervision:outside"]');
      await expect(posBtn).toBeVisible();
      await posBtn.click();

      const dialog = page.getByTestId("uil-timeline-takeover-dialog");
      await expectInsideViewport(dialog);
      await maybeSaveShot(page, `takeover-${v.label}`);

      const styles = await dialog.evaluate((el) => {
        const head = el.querySelector<HTMLElement>(".uil-preset-group-head");
        const title = el.querySelector<HTMLElement>(".uil-preset-group-title");
        const count = el.querySelector<HTMLElement>(".uil-preset-group-count");
        const row = el.querySelector<HTMLElement>(".uil-preset-row");
        return {
          headDisplay: head ? getComputedStyle(head).display : null,
          headJustify: head ? getComputedStyle(head).justifyContent : null,
          titleDisplay: title ? getComputedStyle(title).display : null,
          titleGap: title ? getComputedStyle(title).gap : null,
          countWeight: count ? getComputedStyle(count).fontWeight : null,
          countWhiteSpace: count ? getComputedStyle(count).whiteSpace : null,
          rowCursor: row ? getComputedStyle(row).cursor : null,
        };
      });
      expect(styles, `${v.label}: Timeline takeover dialog must keep restored preset group/row styles`).toEqual({
        headDisplay: "flex",
        headJustify: "space-between",
        titleDisplay: "flex",
        titleGap: "6px",
        countWeight: "500",
        countWhiteSpace: "nowrap",
        rowCursor: "default",
      });

      await page.keyboard.press("Escape");
      await expect(dialog).toBeHidden();
    }
  });

  test("Overall recommended layout update dialog stays inside viewport and keeps preset intro/group styles", async ({
    openApp,
  }) => {
    test.setTimeout(60_000);
    const viewports = [
      { label: "1440-light", theme: "light" as const, viewport: { width: 1440, height: 900 } },
      { label: "390-dark", theme: "dark" as const, viewport: { width: 390, height: 844 } },
    ];

    for (const v of viewports) {
      const scope = v.viewport.width < 768 ? "web:compact" : "web:regular";
      const hub = createMockPlacementsHub({ templates: false });
      const page = await openApp({
        path: "/settings?tab=interface-layout",
        theme: v.theme,
        viewport: v.viewport,
        // Omit ui_placements_templates_v1 (legacy hub) so the overall recommended update banner is shown on Web.
        features: ["ui_placements_v1", "ui_placements_entry_presentation_v1", "ui_placements_resolved_v1", "ui_placements_plan_v1"],
        hello: { ui_placements_owner: OWNER },
        api: (req) => {
          if (req.path === "/navigation/placements/plan" && req.method === "GET") {
            return {
              body: {
                owner: OWNER,
                revision: "r1",
                scope,
                source: { kind: "recommendation" },
                plan_digest: "plan-digest-e2e-1",
                changes: [
                  {
                    key: `${HEADER}:${FILES}:visibility`,
                    region_id: HEADER,
                    id: FILES,
                    leaf: "visibility",
                    write_scope: scope,
                    current: { visibility: "pinned" },
                    target: { visibility: "more" },
                    state: "update",
                  },
                ],
              },
            };
          }
          return hub.api(req);
        },
      });

      const trigger = page.getByTestId("uil-overall-adopt-trigger");
      await expect(trigger).toBeVisible();
      await trigger.click();

      const dialog = page.getByTestId("uil-overall-adopt-dialog");
      await expectInsideViewport(dialog);
      await expect(dialog.getByTestId("uil-overall-adopt-intro")).toBeVisible();
      await maybeSaveShot(page, `overall-adopt-${v.label}`);

      const styles = await dialog.evaluate((el) => {
        const intro = el.querySelector<HTMLElement>(".uil-preset-intro");
        const desc = el.querySelector<HTMLElement>(".uil-preset-intro-desc");
        const head = el.querySelector<HTMLElement>(".uil-preset-group-head");
        const title = el.querySelector<HTMLElement>(".uil-preset-group-title");
        const count = el.querySelector<HTMLElement>(".uil-preset-group-count");
        const introCs = intro ? getComputedStyle(intro) : null;
        const descCs = desc ? getComputedStyle(desc) : null;
        return {
          introDisplay: introCs?.display ?? null,
          introDirection: introCs?.flexDirection ?? null,
          introPaddingTop: introCs ? parseFloat(introCs.paddingTop) : 0,
          introBorderTopWidth: introCs ? parseFloat(introCs.borderTopWidth) : 0,
          introBgNonTransparent: Boolean(introCs && introCs.backgroundColor !== "rgba(0, 0, 0, 0)"),
          descFontSize: descCs ? parseFloat(descCs.fontSize) : 0,
          headDisplay: head ? getComputedStyle(head).display : null,
          headJustify: head ? getComputedStyle(head).justifyContent : null,
          titleDisplay: title ? getComputedStyle(title).display : null,
          titleGap: title ? getComputedStyle(title).gap : null,
          countWeight: count ? getComputedStyle(count).fontWeight : null,
          countWhiteSpace: count ? getComputedStyle(count).whiteSpace : null,
        };
      });
      expect(styles.descFontSize, `${v.label}: preset intro desc must use label font size`).toBeGreaterThan(0);
      expect(styles.descFontSize, `${v.label}: preset intro desc must use label font size`).toBeLessThanOrEqual(14);
      expect(styles, `${v.label}: Overall recommended update dialog must keep restored preset intro/group styles`).toMatchObject({
        introDisplay: "flex",
        introDirection: "column",
        introPaddingTop: 10,
        introBorderTopWidth: 1,
        introBgNonTransparent: true,
        headDisplay: "flex",
        headJustify: "space-between",
        titleDisplay: "flex",
        titleGap: "6px",
        countWeight: "500",
        countWhiteSpace: "nowrap",
      });

      await page.keyboard.press("Escape");
      await expect(dialog).toBeHidden();
    }
  });
});
