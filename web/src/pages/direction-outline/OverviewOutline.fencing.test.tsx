// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { DOUBLE_PRESS_MS } from "../../lib/click-intent";
import { chooseManager, MANAGER_HEADER, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { OUTLINE_PATH } from "../../lib/overview-outline";
import { runMbtAsync, type AsyncMbtModel } from "../../test/mbt-engine";

const storeState = vi.hoisted(() => ({
  assistant: { manager: "m1" as string | undefined, main: "main-m1" } as { manager?: string; main?: string } | null,
}));
const apiMock = vi.hoisted(() => vi.fn());
const pageMock = vi.hoisted(() => vi.fn((sid: string, _mid?: string, manager?: string, at?: string) => ({ name: "persona", sid, manager, at })));
const navigateMock = vi.hoisted(() => vi.fn());

vi.mock("../../lib/api", async (original) => ({ ...await original<typeof import("../../lib/api")>(), api: apiMock }));
vi.mock("../../lib/conversation-page", async (original) => ({ ...await original<typeof import("../../lib/conversation-page")>(), conversationPage: pageMock }));
vi.mock("../../lib/router", async (original) => ({ ...await original<typeof import("../../lib/router")>(), navigate: navigateMock }));
vi.mock("../../lib/store", () => ({ useStore: (pick: (s: typeof storeState) => unknown) => pick(storeState) }));

import OverviewOutline, { DirectionDetailOutline } from "./OverviewOutline";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function mainRowOutline(manager: string | undefined) {
  const who = manager ?? "default";
  return {
    group_by: "direction",
    view: "all",
    sections: [
      {
        key: "",
        label: "Main conversation",
        nodes: [
          {
            id: `main-row-${who}`,
            direction_id: "",
            kind: "question",
            title: `Main row of ${who}`,
            source_conversation_id: "",
            source_message_anchor: "segment:1",
          },
        ],
      },
    ],
    counts: { all: 1 },
  };
}

let host: HTMLDivElement;
let root: Root;

beforeAll(async () => {
  await initI18n("en");
});

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  resetManagerChoice();
  localStorage.clear();
  storeState.assistant = { manager: "m1", main: "main-m1" };
  apiMock.mockReset();
  apiMock.mockImplementation(async (path: string, init?: { headers?: Record<string, string> }) =>
    (path === OUTLINE_PATH ? mainRowOutline(init?.headers?.[MANAGER_HEADER]) : { changed: 1 }));
  pageMock.mockClear();
  navigateMock.mockReset();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetManagerChoice();
  vi.useRealTimers();
});

const render = async (node: React.ReactNode) => act(async () => { root.render(node); });
const clickMainRow = async (id: string) => {
  const btn = host.querySelector<HTMLElement>(`[data-outline-node="${id}"] [data-outline-open]`);
  if (!btn) return;
  await act(async () => { btn.click(); });
  await act(async () => { vi.advanceTimersByTime(DOUBLE_PRESS_MS); });
};

describe("OverviewOutline and DirectionDetailOutline manager-scoped main conversation fencing", () => {
  it("never routes a ?manager=m2 DirectionDetailOutline main-conversation row to manager m1's main conversation", async () => {
    setRosterDefault("m1");
    storeState.assistant = { manager: "m1", main: "main-m1" };
    await render(<DirectionDetailOutline direction="d1" manager="m2" />);
    await clickMainRow("main-row-m2");
    expect(pageMock).not.toHaveBeenCalled();
    expect(navigateMock).not.toHaveBeenCalled();

    // Once store assistant matches m2, opening the main row routes to m2's own main conversation.
    storeState.assistant = { manager: "m2", main: "main-m2" };
    await render(<DirectionDetailOutline direction="d1" manager="m2" />);
    await clickMainRow("main-row-m2");
    expect(pageMock).toHaveBeenCalledWith("main-m2", undefined, "m2", "segment:1");
  });

  it("never routes OverviewOutline main-conversation rows or headers to a stale manager's main id after switching managers", async () => {
    setRosterDefault("m1");
    storeState.assistant = { manager: "m1", main: "main-m1" };
    await render(<OverviewOutline />);

    // User switches to m2 while store.assistant still holds m1's snapshot.
    await act(async () => { chooseManager("m2"); });
    await clickMainRow("main-row-m2");
    expect(pageMock).not.toHaveBeenCalled();

    const headerBtn = host.querySelector<HTMLButtonElement>("[data-outline-direction-open]");
    if (headerBtn) {
      await act(async () => { headerBtn.click(); });
      expect(pageMock).not.toHaveBeenCalled();
    }

    // Once m2's assistant snapshot arrives, opening succeeds with m2's main id.
    storeState.assistant = { manager: "m2", main: "main-m2" };
    await render(<OverviewOutline />);
    await clickMainRow("main-row-m2");
    expect(pageMock).toHaveBeenCalledWith("main-m2", undefined, "m2", "segment:1");
  });

  it("never leaks cross-manager main conversation ids across bounded seeded MBT manager/store interleavings", async () => {
    type Action =
      | { kind: "choose"; manager: "m1" | "m2" | "m3" }
      | { kind: "set_store"; manager: "m1" | "m2" | "m3" | null }
      | { kind: "set_detail_prop"; manager: "m1" | "m2" | "m3" | undefined }
      | { kind: "click_main_row" };

    interface State {
      chosen: "m1" | "m2" | "m3";
      storeManager: "m1" | "m2" | "m3" | null;
      detailManager: "m1" | "m2" | "m3" | undefined;
    }

    const model: AsyncMbtModel<State, Action, { calls: Array<[string, string | undefined]> }> = {
      name: "overview-outline-main-manager-fence",
      initial: async () => {
        resetManagerChoice();
        setRosterDefault("m1");
        storeState.assistant = { manager: "m1", main: "main-m1" };
        pageMock.mockClear();
        navigateMock.mockReset();
        await render(<DirectionDetailOutline direction="d1" manager={undefined} />);
        return { chosen: "m1", storeManager: "m1", detailManager: undefined };
      },
      actions: (_state, rng) => [
        { kind: "choose", manager: rng.pick(["m1", "m2", "m3"] as const) },
        { kind: "set_store", manager: rng.pick(["m1", "m2", "m3", null] as const) },
        { kind: "set_detail_prop", manager: rng.pick(["m1", "m2", "m3", undefined] as const) },
        { kind: "click_main_row" },
      ],
      step: async (state, action) => {
        pageMock.mockClear();
        const next = { ...state };
        if (action.kind === "choose") {
          next.chosen = action.manager;
          await act(async () => { chooseManager(action.manager); });
        } else if (action.kind === "set_store") {
          next.storeManager = action.manager;
          storeState.assistant = action.manager ? { manager: action.manager, main: `main-${action.manager}` } : null;
          await render(<DirectionDetailOutline direction="d1" manager={next.detailManager} />);
        } else if (action.kind === "set_detail_prop") {
          next.detailManager = action.manager;
          await render(<DirectionDetailOutline direction="d1" manager={next.detailManager} />);
        } else if (action.kind === "click_main_row") {
          const owner = next.detailManager ?? next.chosen;
          await clickMainRow(`main-row-${owner}`);
        }
        const calls = pageMock.mock.calls.map(([sid, , mgr]) => [String(sid), mgr as string | undefined] as [string, string | undefined]);
        return { state: next, observed: { calls } };
      },
      invariants: ({ stateAfter, action, observed }) => {
        const errors: string[] = [];
        const owner = stateAfter.detailManager ?? stateAfter.chosen;
        for (const [sid, mgr] of observed.calls) {
          if (sid !== `main-${owner}` || mgr !== owner) {
            errors.push(`cross-manager main leak: routed sid=${sid} under manager=${String(mgr)} (expected main-${owner} / ${owner})`);
          }
        }
        if (action.kind === "click_main_row") {
          const expectedMatch = stateAfter.storeManager === owner;
          if (expectedMatch && observed.calls.length !== 1) {
            errors.push(`expected navigation when store matches owner=${owner}`);
          }
          if (!expectedMatch && observed.calls.length !== 0) {
            errors.push(`unexpected navigation when storeManager=${String(stateAfter.storeManager)} !== owner=${owner}`);
          }
        }
        return errors;
      },
    };

    for (const seed of [13, 27, 41, 59, 73, 89]) {
      const result = await runMbtAsync(model, seed, { steps: 20 });
      expect(result.ok, result.violation?.invariant).toBe(true);
    }
  });
});
