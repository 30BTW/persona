// @vitest-environment jsdom
import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../../i18n";
import type { IntegrationCategoryID, IntegrationCategoryMeta } from "../../../lib/capabilities-catalog-wire";
import type {
  IntegrationConfigStatusFilter,
  IntegrationListLayout,
  IntegrationSourceFilter,
} from "./catalog";
import { CapabilityControlsBar, ConfigStatusSelect } from "./CategoryFilterBar";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const catId = (id: string) => id as IntegrationCategoryID;

const SAMPLE_CATEGORIES: IntegrationCategoryMeta[] = [
  { id: catId("channels"), label: "Channels & Messaging", order: 0, count: 4, icon: "channels" },
  { id: catId("data"), label: "Services & Data", order: 1, count: 8, icon: "archive" },
  { id: catId("apps"), label: "Apps & Workspaces", order: 2, count: 6, icon: "byApp" },
  { id: catId("empty_cat"), label: "Empty Category", order: 3, count: 0, icon: "lightMode" },
  { id: catId("models_engines"), label: "Models & Engines", order: 4, count: 3, icon: "model" },
];

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("zh-Hans");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

async function openAndPick(trigger: HTMLButtonElement, label: string) {
  await act(async () => trigger.click());
  const menu = document.querySelector<HTMLElement>('[role="menu"]');
  expect(menu).not.toBeNull();
  const option = [...menu!.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]')].find((b) =>
    b.textContent?.includes(label),
  );
  expect(option, `option "${label}"`).toBeDefined();
  await act(async () => option!.click());
}

describe("CapabilityControlsBar", () => {
  it("renders three compact dropdowns (source, category, status), search field, and layout switch without pill rows or native selects", async () => {
    function Harness({ attention = 0, hasRed = false }: { attention?: number; hasRed?: boolean }) {
      const [source, setSource] = useState<IntegrationSourceFilter>("all");
      const [category, setCategory] = useState<IntegrationCategoryID | null>(null);
      const [status, setStatus] = useState<IntegrationConfigStatusFilter>("all");
      const [search, setSearch] = useState("");
      const [layout, setLayout] = useState<IntegrationListLayout>("flat");
      return (
        <CapabilityControlsBar
          categories={SAMPLE_CATEGORIES}
          sourceFilter={source}
          onSourceFilter={setSource}
          sourceCounts={{ all: 35, installed: 12, builtin: 23, attention }}
          hasRedAttention={hasRed}
          selectedCategory={category}
          onSelectCategory={setCategory}
          configStatus={status}
          onConfigStatus={setStatus}
          statusCounts={{ all: 35, configured: 20, unconfigured: 15 }}
          searchQuery={search}
          onSearchChange={setSearch}
          listLayout={layout}
          onListLayout={setLayout}
          loaded
        />
      );
    }

    await act(async () => root.render(<Harness />));

    // Zero native <select> elements and zero legacy quick-category/source pills or clear button.
    expect(host.querySelector("select")).toBeNull();
    expect(host.querySelector("[data-integration-category]")).toBeNull();
    expect(host.querySelector("[data-integration-source-filter]")).toBeNull();
    expect(host.querySelector("[data-integrations-clear-category]")).toBeNull();
    expect(host.querySelector("[data-integrations-hide-unconfigured]")).toBeNull();

    const sourceBtn = host.querySelector<HTMLButtonElement>('[data-testid="integrations-source-select"]')!;
    const categoryBtn = host.querySelector<HTMLButtonElement>('[data-testid="integrations-category-select"]')!;
    const statusBtn = host.querySelector<HTMLButtonElement>('[data-testid="integrations-status-select"]')!;
    expect(sourceBtn).not.toBeNull();
    expect(categoryBtn).not.toBeNull();
    expect(statusBtn).not.toBeNull();

    // Default trigger labels and counts.
    expect(sourceBtn.textContent).toContain(t("settings-integrations.source_all"));
    expect(sourceBtn.textContent).toContain("35");
    expect(categoryBtn.textContent).toContain(t("settings-integrations.categories_all"));
    expect(categoryBtn.textContent).toContain("35");
    expect(statusBtn.textContent).toContain(t("settings-integrations.status_filter_all"));
    expect(statusBtn.textContent).toContain("35");

    // Source dropdown hides Needs attention when count is 0.
    await act(async () => sourceBtn.click());
    const sourceMenuItems = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]')];
    expect(sourceMenuItems).toHaveLength(3);
    expect(sourceMenuItems.map((el) => el.textContent)).not.toContainEqual(
      expect.stringContaining(t("settings-integrations.filter_attention")),
    );
    await act(async () => sourceMenuItems[1]!.click());
    expect(sourceBtn.dataset.value).toBe("installed");
    expect(sourceBtn.textContent).toContain(t("settings-integrations.source_installed"));
    expect(sourceBtn.textContent).toContain("12");

    // Category dropdown hides zero-count categories and shows chosen category name + count on trigger.
    await act(async () => categoryBtn.click());
    const catMenu = document.querySelector<HTMLElement>('[role="menu"]')!;
    expect(catMenu.textContent).not.toContain("Empty Category");
    const dataOpt = [...catMenu.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]')].find((b) =>
      b.textContent?.includes("Services & Data"),
    )!;
    await act(async () => dataOpt.click());
    expect(categoryBtn.dataset.value).toBe("data");
    expect(categoryBtn.textContent).toContain("Services & Data");
    expect(categoryBtn.textContent).toContain("8");

    // Re-selecting All categories resets category back to default.
    await openAndPick(categoryBtn, t("settings-integrations.categories_all"));
    expect(categoryBtn.dataset.value).toBe("__all__");

    // Status dropdown cycles through configured and unconfigured.
    await openAndPick(statusBtn, t("settings-integrations.status_filter_configured"));
    expect(statusBtn.dataset.value).toBe("configured");
    expect(statusBtn.textContent).toContain("20");
    await openAndPick(statusBtn, t("settings-integrations.status_filter_unconfigured"));
    expect(statusBtn.dataset.value).toBe("unconfigured");
    expect(statusBtn.textContent).toContain("15");
  });

  it("includes Needs attention in the source dropdown when attention count > 0 or when active", async () => {
    const onSource = vi.fn();
    await act(async () =>
      root.render(
        <CapabilityControlsBar
          categories={SAMPLE_CATEGORIES}
          sourceFilter="all"
          onSourceFilter={onSource}
          sourceCounts={{ all: 10, installed: 3, builtin: 7, attention: 2 }}
          hasRedAttention
          selectedCategory={null}
          onSelectCategory={() => {}}
          configStatus="all"
          onConfigStatus={() => {}}
          statusCounts={{ all: 10, configured: 8, unconfigured: 2 }}
          searchQuery=""
          onSearchChange={() => {}}
          listLayout="flat"
          onListLayout={() => {}}
          loaded
        />,
      ),
    );

    const sourceBtn = host.querySelector<HTMLButtonElement>("[data-integrations-source-select]")!;
    await openAndPick(sourceBtn, t("settings-integrations.filter_attention"));
    expect(onSource).toHaveBeenCalledWith("attention");
  });

  it("keeps category dropdown usable via keyboard and hides counts while unloaded", async () => {
    const onStatus = vi.fn();
    await act(async () =>
      root.render(
        <ConfigStatusSelect
          configStatus="all"
          onConfigStatus={onStatus}
          statusCounts={{ all: 0, configured: 0, unconfigured: 0 }}
          loaded={false}
        />,
      ),
    );

    const trigger = host.querySelector<HTMLButtonElement>("[data-integrations-status-select]")!;
    expect(trigger.textContent).toBe(t("settings-integrations.status_filter_all"));
    await act(async () => {
      trigger.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true, cancelable: true }));
    });
    expect(trigger.getAttribute("aria-expanded")).toBe("true");
    expect(document.querySelector('[role="menu"]')).not.toBeNull();
    await act(async () => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    });
    expect(trigger.getAttribute("aria-expanded")).toBe("false");
  });
});
