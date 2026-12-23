// @vitest-environment jsdom
// Regression coverage for the PR #39778 Direction OKR review findings.
// Every response is mocked locally; no test touches the network.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../../i18n";
import enTaskWorkspace from "../locales/en/task-workspace.json";
import type {
  OkrAttributionEntry,
  OkrBoard,
  OkrControls,
  OkrCycleHistory,
  OkrGuidanceStatus,
  OkrHistoryPage,
  OkrMetricBoard,
  OkrMetricSpec,
  OkrProposal,
  OkrSeriesState,
  OkrWindowName,
  OkrWindowSummary,
} from "../api";
import { DirectionOkrSection } from "./DirectionOkrSection";
import {
  buildTrendPoints,
  deriveThreeAxisStatus,
  filterTrendWindow,
  resolveOkrWindowValues,
} from "./okr-model";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const NOW_MS = Date.parse("2026-12-24T12:00:00Z");
const NOW_ISO = new Date(NOW_MS).toISOString();
const OLD_ISO = new Date(NOW_MS - 8 * 60 * 60 * 1000).toISOString();

const CONTROLS: OkrControls = {
  ui_visible: true,
  target_accepted: true,
  collection_authorized: true,
  alerts_subscribed: false,
};

function json(body: unknown, status = 200) {
  return Promise.resolve(
    new Response(JSON.stringify(body), {
      status,
      headers: { "Content-Type": "application/json" },
    }),
  );
}

function deferred<T>() {
  let resolve!: (value: T | PromiseLike<T>) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

const flush = async () => {
  for (let i = 0; i < 10; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function setInputValue(el: HTMLInputElement, value: string) {
  const desc = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!;
  desc.set!.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
  el.dispatchEvent(new Event("change", { bubbles: true }));
}

function makeMetric(id = "m1", title = "Cold start"): OkrMetricSpec {
  return {
    id,
    direction_id: "dir1",
    title,
    unit: "ms",
    direction: "lower_is_better",
    baseline: 1000,
    target: 700,
    definition_version: "v1",
  };
}

function makeWindow(
  window: OkrWindowName,
  delta: number,
  overrides: Partial<OkrWindowSummary> = {},
): OkrWindowSummary {
  return {
    window,
    available: true,
    has_timestamps: true,
    delta,
    verified_self: delta,
    verified_external: 0,
    unverified: 0,
    event_count: 1,
    ...overrides,
  };
}

function defaultWindows(): OkrWindowSummary[] {
  return [
    makeWindow("24h", -10),
    makeWindow("7d", -30),
    makeWindow("30d", -100),
    makeWindow("all", -100),
  ];
}

function makeSeries(
  seriesId = "s1",
  metricId = "m1",
  overrides: Partial<OkrSeriesState> = {},
): OkrSeriesState {
  return {
    series: {
      id: seriesId,
      metric_id: metricId,
      env_fingerprint: "test-linux",
      role: "primary",
      baseline_observation_id: "obs0",
    },
    baseline: 1000,
    current: 900,
    net_change: -100,
    verified_self: -80,
    verified_external: -20,
    unverified: 0,
    progress_ratio: 0.33,
    change_rate: -0.1,
    measurement_trust: "trusted",
    target_status: "not_achieved",
    budget_status: "not_configured",
    change_significance: "no_change",
    attribution_status: "mixed",
    baseline_observation_id: "obs0",
    current_observation_id: "obs2",
    noise: { state: "no_change", exceeds_band: false, consecutive_windows: 0, required_windows: 0 },
    recent_entries: [
      makeEntry("e1", "obs0", "obs1", -40, "recent-1"),
      makeEntry("e2", "obs1", "obs2", -60, "recent-2"),
    ],
    last_measured_at: NOW_ISO,
    freshness_state: "fresh",
    collection_state: "active",
    has_timestamps: true,
    windows: defaultWindows(),
    updated_at: NOW_ISO,
    ...overrides,
  };
}

function makeEntry(
  id: string,
  fromObs: string,
  toObs: string,
  delta: number,
  ref: string,
): OkrAttributionEntry {
  return {
    id,
    from_obs_id: fromObs,
    to_obs_id: toObs,
    delta,
    state: "verified_self",
    source_refs: [ref],
  };
}

function makeMetricBoard(metric: OkrMetricSpec, series: OkrSeriesState): OkrMetricBoard {
  return {
    metric,
    primary_series_id: series.series.id,
    series: [series],
  };
}

function makeBoard(overrides: Partial<OkrBoard> = {}): OkrBoard {
  const metric = makeMetric();
  const series = makeSeries();
  return {
    direction_id: "dir1",
    tenure_id: "tenure1",
    controls: CONTROLS,
    controls_revision: 1,
    cycle: {
      cycle: {
        id: "cycle1",
        direction_id: "dir1",
        tenure_id: "tenure1",
        title: "Cycle One",
        phase: "tracking",
        period_start: "2026-12-01T00:00:00Z",
        period_end: "2026-12-31T00:00:00Z",
        status: "active",
        revision: 1,
      },
      metrics: [metric],
      revision: 1,
      updated_at: NOW_ISO,
    },
    metrics: [makeMetricBoard(metric, series)],
    recent_changes: [],
    ...overrides,
  };
}

function makeGuidance(board: OkrBoard, overrides: Partial<OkrGuidanceStatus> = {}): OkrGuidanceStatus {
  return {
    direction_id: board.direction_id,
    tenure_id: board.tenure_id,
    state: "tracking",
    revision: 1,
    muted: false,
    can_propose: true,
    can_decide: false,
    readiness: {
      ready: true,
      delivery_evidence: true,
      baseline_evidence: true,
      missing: [],
      checked_at: NOW_ISO,
    },
    review: {
      cycle_id: board.cycle?.cycle.id,
      ready: false,
      achieved: false,
      metrics: [],
      checked_at: NOW_ISO,
    },
    summary: { ...board, generated_at: NOW_ISO },
    ...overrides,
  };
}

function historyPage(board: OkrBoard, overrides: Partial<OkrHistoryPage> = {}): OkrHistoryPage {
  return {
    direction_id: board.direction_id,
    tenure_id: board.tenure_id,
    cycles: [],
    entries: [],
    evidence: [],
    ...overrides,
  };
}

function makeProposal(): OkrProposal {
  return {
    id: "prop1",
    kind: "calibration",
    status: "proposed",
    revision: 2,
    evidence_fingerprint: "fp1",
    evidence_summary: "The target can be tightened.",
    expires_at: new Date(NOW_MS + 7 * 86_400_000).toISOString(),
    created_at: NOW_ISO,
    updated_at: NOW_ISO,
    draft: {
      id: "draft1",
      direction_id: "dir1",
      tenure_id: "tenure1",
      title: "Updated target",
      phase: "tracking",
      period_start: NOW_ISO,
      period_end: NOW_ISO,
      status: "draft",
      metrics: [makeMetric()],
    },
  };
}

type FetchHandler = (url: URL, init?: RequestInit) => Response | Promise<Response>;

function mockFetch(handler: FetchHandler) {
  return vi.spyOn(globalThis, "fetch").mockImplementation((input, init) => {
    const url = new URL(String(input), "http://persona.test");
    return Promise.resolve(handler(url, init));
  });
}

describe("DirectionOkrSection review regressions", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeAll(async () => {
    await initI18n("en", {
      en: async () => ({
        default: Object.fromEntries(
          Object.entries(enTaskWorkspace).map(([key, value]) => [`task-workspace.${key}`, value]),
        ),
        fallbacks: {},
      }),
    });
  });

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    await act(async () => {
      root.unmount();
    });
    host.remove();
    vi.restoreAllMocks();
  });

  async function render(
    props: Partial<React.ComponentProps<typeof DirectionOkrSection>> = {},
  ) {
    await act(async () => {
      root.render(
        <DirectionOkrSection
          directionId="dir1"
          owner="owner1"
          canWrite
          refreshTick={0}
          {...props}
        />,
      );
    });
    await flush();
  }

  it("1: identity switch clears old data and ignores late board, guidance and history responses", async () => {
    const boardA = makeBoard({ direction_id: "dirA" });
    boardA.cycle!.cycle.title = "Direction A old cycle";
    const boardB = makeBoard({ direction_id: "dirB" });
    boardB.cycle!.cycle.title = "Direction B current cycle";

    const lateBoard = deferred<Response>();
    const lateGuidance = deferred<Response>();
    const lateHistory = deferred<Response>();
    let boardACalls = 0;
    let guidanceACalls = 0;

    mockFetch((url) => {
      const path = url.pathname;
      if (path.includes("/okr/directions/dirA/history")) return lateHistory.promise;
      if (path.includes("/okr/directions/dirA/guidance")) {
        guidanceACalls += 1;
        return guidanceACalls === 1 ? json(makeGuidance(boardA)) : lateGuidance.promise;
      }
      if (path.includes("/okr/directions/dirA")) {
        boardACalls += 1;
        return boardACalls === 1 ? json(boardA) : lateBoard.promise;
      }
      if (path.includes("/okr/directions/dirB/guidance")) return json(makeGuidance(boardB));
      if (path.includes("/okr/directions/dirB")) return json(boardB);
      return json({}, 404);
    });

    await render({ directionId: "dirA" });
    expect(host.textContent).toContain("Direction A old cycle");

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-toggle-changes"]')!.click();
    });
    await flush();

    // Trigger an A refresh whose board/guidance responses arrive after the identity switch.
    await render({ directionId: "dirA", refreshTick: 1 });
    expect(boardACalls).toBe(2);

    await render({ directionId: "dirB", refreshTick: 1 });
    expect(host.textContent).not.toContain("Direction A old cycle");

    const lateProposal = makeProposal();
    lateProposal.evidence_summary = "Late proposal from direction A";
    lateBoard.resolve(json(boardA));
    lateGuidance.resolve(
      json(makeGuidance(boardA, { proposal: lateProposal, state: "proposed", can_decide: true })),
    );
    lateHistory.resolve(
      json(
        historyPage(boardA, {
          entries: [makeEntry("late-a-entry", "obs0", "obs1", -5, "LATE-A-ENTRY")],
        }),
      ),
    );
    await flush();

    expect(host.textContent).toContain("Direction B current cycle");
    expect(host.textContent).not.toContain("Direction A old cycle");
    expect(host.textContent).not.toContain("LATE-A-ENTRY");
    expect(host.textContent).not.toContain("Late proposal from direction A");
    expect(host.querySelector('[data-testid="tw-okr-proposal-card"]')).toBeNull();
  });

  it("2: history uses cycle_id plus the selected series_id and never mixes series or direction-wide changes", async () => {
    const metric1 = makeMetric("m1", "Metric One");
    const metric2 = makeMetric("m2", "Metric Two");
    const series1 = makeSeries("s1", "m1", { recent_entries: [] });
    const series2 = makeSeries("s2", "m2", { recent_entries: [] });
    const board = makeBoard({
      metrics: [makeMetricBoard(metric1, series1), makeMetricBoard(metric2, series2)],
      recent_changes: [makeEntry("direction-wide", "obs0", "obs9", -999, "DIRECTION-WIDE-ENTRY")],
    });

    const firstHistory = deferred<Response>();
    const requests: Array<{ cycleId: string | null; seriesId: string | null }> = [];

    mockFetch((url) => {
      if (url.pathname.includes("/history")) {
        const cycleId = url.searchParams.get("cycle_id");
        const seriesId = url.searchParams.get("series_id");
        requests.push({ cycleId, seriesId });
        if (seriesId === "s1") return firstHistory.promise;
        return json(
          historyPage(board, {
            entries: [makeEntry("s2-entry", "obs0", "obs1", -7, "S2-SERIES-ENTRY")],
          }),
        );
      }
      if (url.pathname.includes("/guidance")) return json(makeGuidance(board));
      return json(board);
    });

    await render();
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-toggle-changes"]')!.click();
    });
    await flush();

    expect(requests).toContainEqual({ cycleId: "cycle1", seriesId: "s1" });
    // board.recent_changes mixes series and must not be used for an active series with no entries.
    expect(host.querySelector('[data-testid="tw-okr-changes-list"]')?.textContent).not.toContain(
      "DIRECTION-WIDE-ENTRY",
    );

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-kr-tab-m2"]')!.click();
    });
    await flush();

    expect(requests).toContainEqual({ cycleId: "cycle1", seriesId: "s2" });
    expect(host.querySelector('[data-testid="tw-okr-changes-list"]')?.textContent).not.toContain(
      "DIRECTION-WIDE-ENTRY",
    );

    // The first series response lands after the KR switch; it must be discarded.
    firstHistory.resolve(
      json(
        historyPage(board, {
          entries: [makeEntry("s1-late", "obs0", "obs1", -3, "S1-LATE-ENTRY")],
          evidence: [
            { id: "s1-evidence", kind: "milestone", title: "S1-LATE-EVIDENCE", occurred_at: NOW_ISO },
          ],
        }),
      ),
    );
    await flush();

    const listText = host.querySelector('[data-testid="tw-okr-changes-list"]')?.textContent ?? "";
    expect(listText).toContain("S2-SERIES-ENTRY");
    expect(listText).not.toContain("S1-LATE-ENTRY");
    expect(listText).not.toContain("DIRECTION-WIDE-ENTRY");
  });

  it("switches KR panels with the keyboard and skips disabled time windows in both directions", async () => {
    const series = makeSeries("s2", "m2", {
      windows: [
        makeWindow("24h", -10),
        makeWindow("7d", 0, { available: false }),
        makeWindow("30d", -100),
        makeWindow("all", -100),
      ],
    });
    const board = makeBoard({
      metrics: [
        { metric: makeMetric(), series: [] },
        makeMetricBoard(makeMetric("m2", "Render time"), series),
      ],
    });
    mockFetch((url) => json(url.pathname.includes("/guidance") ? makeGuidance(board) : board));

    await render();

    const strip = host.querySelector('[data-testid="tw-okr-kr-strip"][data-tabs]')!;
    const tabList = strip.querySelector('[role="tablist"]')!;
    const [first, second] = tabList.querySelectorAll<HTMLButtonElement>('[role="tab"]');
    const activePanel = () => host.querySelector<HTMLElement>('[role="tabpanel"]')!;
    const pressArrow = (key: "ArrowLeft" | "ArrowRight") => act(() => {
      document.activeElement!.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true }));
    });

    expect(tabList.getAttribute("aria-label")).toBe(enTaskWorkspace.okr_kr_list_label);
    expect(first.getAttribute("aria-selected")).toBe("true");
    expect(first.getAttribute("aria-controls")).toBe(activePanel().id);
    expect(activePanel().getAttribute("aria-labelledby")).toBe(first.id);
    const all = activePanel().querySelector<HTMLButtonElement>('[role="radio"][data-testid="tw-okr-window-all"]')!;
    expect(all.getAttribute("aria-checked")).toBe("true");
    expect(all.tabIndex).toBe(0);

    all.focus();
    pressArrow("ArrowRight");
    expect(all.getAttribute("aria-checked")).toBe("true");
    expect(document.activeElement).toBe(all);

    first.focus();
    pressArrow("ArrowRight");

    expect(document.activeElement).toBe(second);
    expect(first.getAttribute("aria-selected")).toBe("false");
    expect(second.getAttribute("aria-selected")).toBe("true");
    expect(second.getAttribute("aria-controls")).toBe(activePanel().id);
    expect(activePanel().getAttribute("aria-labelledby")).toBe(second.id);
    expect(activePanel().querySelector('[data-testid="tw-okr-metric-m2"]')).not.toBeNull();

    const group = activePanel().querySelector('[role="radiogroup"]')!;
    expect(group.getAttribute("aria-label")).toBe(enTaskWorkspace.okr_window_label);
    expect(group.querySelectorAll('[role="radio"]')).toHaveLength(4);
    const radio = (win: OkrWindowName) =>
      group.querySelector<HTMLButtonElement>(`[role="radio"][data-testid="tw-okr-window-${win}"]`)!;
    expect(radio("7d").disabled).toBe(true);
    expect(radio("7d").tabIndex).toBe(-1);
    expect(radio("30d").getAttribute("aria-checked")).toBe("true");

    radio("30d").focus();
    pressArrow("ArrowLeft");
    expect(document.activeElement).toBe(radio("24h"));
    expect(radio("24h").getAttribute("aria-checked")).toBe("true");
    expect(radio("30d").getAttribute("aria-checked")).toBe("false");

    pressArrow("ArrowRight");
    expect(document.activeElement).toBe(radio("30d"));
    expect(radio("30d").getAttribute("aria-checked")).toBe("true");
    expect(radio("24h").getAttribute("aria-checked")).toBe("false");
  });

  it("3: archived cycles come from a separate request without cycle_id and are not derived from detail cycles", async () => {
    const board = makeBoard();
    const activeSnapshot = board.cycle!;
    const historySnapshot: OkrCycleHistory = {
      cycle: activeSnapshot.cycle,
      metrics: activeSnapshot.metrics,
      revision: activeSnapshot.revision,
      updated_at: activeSnapshot.updated_at,
    };
    const activeHistory: OkrCycleHistory = {
      ...historySnapshot,
      cycle: { ...activeSnapshot.cycle, title: "ACTIVE-CYCLE-SHOULD-NOT-BE-PAST" },
    };
    const detailOnly: OkrCycleHistory = {
      ...historySnapshot,
      cycle: { ...activeSnapshot.cycle, id: "c_detail", title: "DETAIL-ONLY-PAST-CYCLE" },
    };
    const archived: OkrCycleHistory = {
      ...historySnapshot,
      cycle: {
        ...activeSnapshot.cycle,
        id: "c_old",
        title: "ARCHIVED-FROM-SEPARATE-REQUEST",
        status: "archived",
      },
    };
    const historyUrls: URL[] = [];

    mockFetch((url) => {
      if (url.pathname.includes("/history")) {
        historyUrls.push(url);
        if (url.searchParams.has("cycle_id")) {
          return json(historyPage(board, { cycles: [activeHistory, detailOnly] }));
        }
        return json(historyPage(board, { cycles: [activeHistory, archived] }));
      }
      if (url.pathname.includes("/guidance")) return json(makeGuidance(board));
      return json(board);
    });

    await render();
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-toggle-milestones"]')!.click();
    });
    await flush();

    const detailUrl = historyUrls.find((url) => url.searchParams.has("cycle_id"));
    const archiveUrl = historyUrls.find((url) => !url.searchParams.has("cycle_id"));
    expect(detailUrl?.searchParams.get("series_id")).toBe("s1");
    expect(detailUrl?.searchParams.get("cycle_id")).toBe("cycle1");
    expect(archiveUrl).toBeDefined();
    expect(archiveUrl?.searchParams.has("series_id")).toBe(false);
    expect(archiveUrl?.searchParams.get("limit")).toBe("50");

    const milestonesText = host.querySelector('[data-testid="tw-okr-milestones-list"]')?.textContent ?? "";
    expect(milestonesText).toContain("ARCHIVED-FROM-SEPARATE-REQUEST");
    expect(milestonesText).not.toContain("DETAIL-ONLY-PAST-CYCLE");
    expect(milestonesText).not.toContain("ACTIVE-CYCLE-SHOULD-NOT-BE-PAST");
  });

  it("4: freshness, collection and lastMeasuredAt use server measurement fields, never updated_at", () => {
    const metric = makeMetric();
    const series = makeSeries();
    series.series.expected_cadence = 60 * 60 * 1_000_000_000;

    const fresh = deriveThreeAxisStatus(
      metric,
      {
        ...series,
        updated_at: NOW_ISO,
        last_measured_at: OLD_ISO,
        freshness_state: "fresh",
        collection_state: "active",
      },
      CONTROLS,
      NOW_MS,
    );
    expect(fresh.freshness).toBe("fresh");
    expect(fresh.collection).toBe("active");
    expect(fresh.lastMeasuredAt).toBe(OLD_ISO);
    expect(fresh.staleAgeMs).toBeUndefined();

    const stale = deriveThreeAxisStatus(
      metric,
      {
        ...series,
        // A new record update cannot make the underlying measurement fresh.
        updated_at: NOW_ISO,
        last_measured_at: OLD_ISO,
        freshness_state: "stale",
        collection_state: "offline",
      },
      CONTROLS,
      NOW_MS,
    );
    expect(stale.freshness).toBe("stale");
    expect(stale.collection).toBe("offline");
    expect(stale.lastMeasuredAt).toBe(OLD_ISO);
    expect(stale.staleAgeMs).toBeGreaterThan(7 * 60 * 60 * 1000);

    const legacy = deriveThreeAxisStatus(
      metric,
      {
        ...series,
        updated_at: new Date(NOW_MS - 100 * 60 * 60 * 1000).toISOString(),
        last_measured_at: undefined,
        freshness_state: undefined,
        collection_state: undefined,
      },
      CONTROLS,
      NOW_MS,
    );
    expect(legacy.freshness).toBe("stale");
    expect(legacy.collection).toBe("offline");
    expect(legacy.lastMeasuredAt).toBeUndefined();
    expect(legacy.staleAgeMs).toBeGreaterThan(2 * 60 * 60 * 1000);

    const freshnessFieldDisablesLegacyAge = deriveThreeAxisStatus(
      metric,
      {
        ...series,
        updated_at: new Date(NOW_MS - 100 * 60 * 60 * 1000).toISOString(),
        last_measured_at: undefined,
        freshness_state: "fresh",
        collection_state: "active",
      },
      CONTROLS,
      NOW_MS,
    );
    expect(freshnessFieldDisablesLegacyAge.freshness).toBe("fresh");
    expect(freshnessFieldDisablesLegacyAge.collection).toBe("active");
    expect(freshnessFieldDisablesLegacyAge.staleAgeMs).toBeUndefined();

    const measurementFieldDisablesLegacyAge = deriveThreeAxisStatus(
      metric,
      {
        ...series,
        updated_at: new Date(NOW_MS - 100 * 60 * 60 * 1000).toISOString(),
        last_measured_at: NOW_ISO,
        freshness_state: undefined,
        collection_state: undefined,
      },
      CONTROLS,
      NOW_MS,
    );
    expect(measurementFieldDisablesLegacyAge.freshness).toBe("fresh");
    expect(measurementFieldDisablesLegacyAge.collection).toBe("active");
    expect(measurementFieldDisablesLegacyAge.lastMeasuredAt).toBe(NOW_ISO);
    expect(measurementFieldDisablesLegacyAge.staleAgeMs).toBeUndefined();
  });

  it("5: selected window delta and attribution sums come from full-ledger server windows", async () => {
    const windows = [
      makeWindow("24h", -1),
      makeWindow("7d", -2),
      makeWindow("30d", -123, {
        verified_self: -100,
        verified_external: -20,
        unverified: -3,
        event_count: 9,
      }),
      makeWindow("all", -500, {
        verified_self: -400,
        verified_external: -80,
        unverified: -20,
        event_count: 40,
      }),
    ];
    const series = makeSeries("s1", "m1", {
      windows,
      recent_entries: [
        makeEntry("subset-1", "obs0", "obs1", -10, "SUBSET-1"),
        makeEntry("subset-2", "obs1", "obs2", -20, "SUBSET-2"),
      ],
    });
    const board = makeBoard({ metrics: [makeMetricBoard(makeMetric(), series)] });

    mockFetch((url) => {
      if (url.pathname.includes("/guidance")) return json(makeGuidance(board));
      return json(board);
    });

    await render();

    expect(host.querySelector('[role="tablist"]')).toBeNull();
    expect(host.querySelector('[role="tabpanel"]')).toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-window-delta"]')?.textContent).toContain("123");
    expect(host.querySelector('[data-testid="tw-okr-attr-self"]')?.textContent).toContain("100");
    expect(host.querySelector('[data-testid="tw-okr-attr-external"]')?.textContent).toContain("20");
    expect(host.querySelector('[data-testid="tw-okr-attr-unverified"]')?.textContent).toContain("3");
    expect(host.querySelector('[data-testid="tw-okr-attr-net"]')?.textContent).toContain("123");
    expect(host.querySelector('[data-testid="tw-okr-window-event-count"]')?.textContent).toContain("9");

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-window-all"]')!.click();
    });
    await flush();

    expect(host.querySelector('[data-testid="tw-okr-window-delta"]')?.textContent).toContain("500");
    expect(host.querySelector('[data-testid="tw-okr-attr-self"]')?.textContent).toContain("400");
    expect(host.querySelector('[data-testid="tw-okr-attr-external"]')?.textContent).toContain("80");
    expect(host.querySelector('[data-testid="tw-okr-attr-unverified"]')?.textContent).toContain("20");
    expect(host.querySelector('[data-testid="tw-okr-window-event-count"]')?.textContent).toContain("40");
  });

  it("6: timed windows without timestamps are disabled and never show event-count tail deltas", async () => {
    const timedUnavailable = (window: OkrWindowName): OkrWindowSummary =>
      makeWindow(window, 999, { available: false, has_timestamps: false });
    const series = makeSeries("s1", "m1", {
      has_timestamps: false,
      windows: [
        timedUnavailable("24h"),
        timedUnavailable("7d"),
        timedUnavailable("30d"),
        makeWindow("all", -500, {
          has_timestamps: false,
          verified_self: -450,
          verified_external: -50,
          event_count: 12,
        }),
      ],
      recent_entries: [
        makeEntry("tail-1", "obs0", "obs1", -100, "TAIL-1"),
        makeEntry("tail-2", "obs1", "obs2", -200, "TAIL-2"),
        makeEntry("tail-3", "obs2", "obs3", -300, "TAIL-3"),
      ],
    });
    const board = makeBoard({ metrics: [makeMetricBoard(makeMetric(), series)] });

    mockFetch((url) => {
      if (url.pathname.includes("/guidance")) return json(makeGuidance(board));
      return json(board);
    });

    await render();

    for (const win of ["24h", "7d", "30d"]) {
      const button = host.querySelector<HTMLButtonElement>(`[data-testid="tw-okr-window-${win}"]`)!;
      expect(button.disabled).toBe(true);
      expect(button.getAttribute("data-available")).toBe("false");
      expect(button.getAttribute("aria-label")).toContain("Unavailable without measurement times");
    }
    expect(
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-window-all"]')!.disabled,
    ).toBe(false);
    expect(host.querySelector('[data-testid="tw-okr-window-unavailable-note"]')).not.toBeNull();

    const deltaText = host.querySelector('[data-testid="tw-okr-window-delta"]')?.textContent ?? "";
    expect(deltaText).toContain("500");
    expect(deltaText).not.toContain("600");
    expect(deltaText).not.toContain("999");

    expect(resolveOkrWindowValues(series, "24h")).toMatchObject({
      available: false,
      delta: null,
      verifiedSelf: null,
    });
    const filtered = filterTrendWindow(buildTrendPoints(series), "24h", NOW_MS);
    expect(filtered.summary).toMatchObject({
      delta: 0,
      eventCount: 0,
      hasTimestamps: false,
    });
    // All available points can still be charted; only the fabricated timed delta is withheld.
    expect(filtered.points.length).toBeGreaterThan(1);
  });

  it("7: failed adjust keeps the draft for retry, and success clears and closes it", async () => {
    const board = makeBoard({ cycle: undefined, metrics: [] });
    const proposal = makeProposal();
    let decideCalls = 0;

    mockFetch((url, init) => {
      if (url.pathname.includes("/proposals/prop1/decide") && init?.method === "POST") {
        decideCalls += 1;
        if (decideCalls === 1) {
          return json({ code: "internal_error", message: "temporary failure" }, 500);
        }
        return json({
          direction_id: board.direction_id,
          tenure_id: board.tenure_id,
          proposal_id: proposal.id,
          decision: "adjust",
          state: "tracking",
          guidance_revision: 3,
        });
      }
      if (url.pathname.includes("/guidance")) {
        return json(
          makeGuidance(board, {
            state: "proposed",
            can_decide: true,
            proposal,
          }),
        );
      }
      return json(board);
    });

    await render();
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-decide-adjust"]')!.click();
    });

    const draft = "Keep the target at 28,000 LOC";
    const input = host.querySelector<HTMLInputElement>('[data-testid="tw-okr-adjust-input"]')!;
    await act(async () => {
      setInputValue(input, draft);
    });
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-adjust-submit"]')!.click();
    });
    await flush();

    expect(decideCalls).toBe(1);
    expect(host.querySelector('[data-testid="tw-okr-adjust-form"]')).not.toBeNull();
    expect(
      host.querySelector<HTMLInputElement>('[data-testid="tw-okr-adjust-input"]')?.value,
    ).toBe(draft);
    expect(
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-adjust-submit"]')?.disabled,
    ).toBe(false);

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-adjust-submit"]')!.click();
    });
    await flush();

    expect(decideCalls).toBe(2);
    expect(host.querySelector('[data-testid="tw-okr-adjust-form"]')).toBeNull();

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-decide-adjust"]')!.click();
    });
    const reopened = host.querySelector<HTMLInputElement>('[data-testid="tw-okr-adjust-input"]');
    expect(reopened?.value).toBe("");
  });
});
