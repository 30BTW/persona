// @vitest-environment jsdom
// The OverviewDigest section wiring: the server payload renders localized reason labels, kind badges, duration,
// cluster cards and the lazy-chart slot; the axis switch refetches with the new axis; the empty payload shows the
// quiet state. The network client and the lazy chart chunk are mocked so this stays a fast wiring test.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { OverviewDigest } from "./OverviewDigest";
import type { OverviewDigest as DigestData } from "./digest-types";

const fetchMock = vi.hoisted(() => vi.fn());

vi.mock("./digest-client", () => ({
  fetchOverviewDigest: (...args: unknown[]) => fetchMock(...args),
}));

vi.mock("./DigestCharts", () => ({
  DigestClusterCharts: () => <div data-testid="digest-charts" />,
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const fixture: DigestData = {
  axis: "category",
  top_n: [
    {
      id: "todo_ask_1",
      kind: "ask",
      title: "Approve the digest rollout",
      score: 124,
      waiting_seconds: 86_400,
      reasons: [
        { code: "owner_decision_waiting_age", params: { age_days: 1 } },
        { code: "p0_card" },
      ],
      deep_link: { todo_id: "todo_ask_1" },
    },
  ],
  clusters: [
    {
      key: "cat_eng",
      label: "Engineering",
      total: 2,
      open: 1,
      needs_you: 1,
      buckets: { needs_you: 1, done: 1 },
      age_buckets: { d1_7: 2 },
    },
    { key: "ungrouped", total: 1, open: 1 },
  ],
  totals: { waiting_on_owner: 1, top_n: 1, clusters: 2 },
};

let host: HTMLDivElement;
let root: Root;

const flush = () => act(async () => {
  await new Promise((resolve) => setTimeout(resolve, 0));
});

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  fetchMock.mockReset();
  fetchMock.mockResolvedValue(fixture);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("OverviewDigest", () => {
  it("renders the ranked item, localized reasons and cluster cards, and switches axis", async () => {
    act(() => root.render(<OverviewDigest />));
    await flush();

    expect(fetchMock).toHaveBeenCalledWith("category", 10);
    expect(host.textContent).toContain("Approve the digest rollout");
    // The Vitest setup loads the zh-Hans client catalog.
    expect(host.textContent).toContain("等你决策");
    expect(host.textContent).toContain("P0 卡片");
    expect(host.textContent).toContain("决策卡");
    expect(host.textContent).toContain("1 天");
    expect(host.textContent).toContain("Engineering");
    expect(host.textContent).toContain("1 活跃");
    expect(host.textContent).toContain("2 项");
    expect(host.querySelector('[data-testid="digest-charts"]')).not.toBeNull();
    expect(host.querySelector('a[data-digest-item="todo_ask_1"]')?.getAttribute("href")).toBe("/todos?id=todo_ask_1");

    const directionButton = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes("方向"));
    expect(directionButton).toBeDefined();
    await act(async () => {
      directionButton!.click();
      await new Promise((resolve) => setTimeout(resolve, 0));
    });
    expect(fetchMock).toHaveBeenLastCalledWith("direction", 10);
  });

  it("shows the quiet empty state when nothing is ranked or clustered", async () => {
    fetchMock.mockResolvedValue({ top_n: [], clusters: [] } satisfies DigestData);
    act(() => root.render(<OverviewDigest />));
    await flush();
    expect(host.textContent).toContain("当前没有需要你处理的硬信号");
    expect(host.querySelector('[data-testid="digest-charts"]')).toBeNull();
  });

  it("shows the error state with a retry action", async () => {
    fetchMock.mockRejectedValue(new Error("network"));
    act(() => root.render(<OverviewDigest />));
    await flush();
    expect(host.textContent).toContain("总览摘要加载失败");
    const retry = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes("重试"));
    expect(retry).toBeDefined();
    fetchMock.mockResolvedValue(fixture);
    await act(async () => {
      retry!.click();
      await new Promise((resolve) => setTimeout(resolve, 0));
    });
    expect(host.textContent).toContain("Approve the digest rollout");
  });
});
