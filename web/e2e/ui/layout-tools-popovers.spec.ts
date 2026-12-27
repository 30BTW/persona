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

function createMockPlacementsHub() {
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
      web_template: { mode, has_custom: hasCustom },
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
      await expect(popover).toBeVisible();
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

      const restoreBtn = popover.locator("[data-history-restore]").first();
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
});
