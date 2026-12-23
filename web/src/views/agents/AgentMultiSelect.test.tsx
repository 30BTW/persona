// @vitest-environment jsdom
import { act, useEffect, useState as ReactUseState } from "react";
import { AgentSelectionScope } from "./AgentSelectionScope";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
import { AGENT_ARCHIVE_CLOSE_FEATURE, AGENT_ARCHIVES_FEATURE } from "../../lib/agent-archives";
import {
  agentSelectionKey,
  type BatchActionDeps,
} from "../../lib/agent-batch-actions";
import { AgentSelectionContext, useAgentSelectionState } from "../../lib/agent-selection";
import type { Session } from "../../lib/types";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import {
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRevision,
  uIPlacementScope,
  type UIPlacementBucket,
  type UIPlacementEntry,
} from "../../lib/ui-placements-wire";
import { groupAgentMenu } from "../agent-menu-layout";
import { agentRowMenuItems } from "../AgentRowMenu";
import { SessionRow } from "../shell/navigation/SidebarRows";
import { AgentChatListRow } from "./AgentChatListControls";
import { AgentSelectionBar } from "./AgentSelectionBar";
import {
  AGENT_ROW_ARCHIVE,
  AGENT_ROW_CLOSE,
  AGENT_ROW_MENU_DEFAULTS,
  AGENT_ROW_MENU_ENTRY_IDS,
  AGENT_ROW_MENU_REGION,
  AGENT_ROW_SELECT,
} from "./agent-row-menu-placements";
import { DEFAULT_DIMENSION_FILTERS } from "../../lib/agent-chatlist-filter";

const mockPlacements = vi.hoisted(() => ({ current: undefined as PublicPlacements | undefined }));
const mockStoreState = vi.hoisted(() => ({
  features: [] as string[],
  machines: [{ id: "mac-1", name: "Studio", online: true }, { id: "mac-2", name: "Mini", online: true }],
  readOnlySession: false,
  interactions: [] as unknown[],
  answered: {} as Record<string, unknown>,
  seen: {} as Record<string, unknown>,
  launches: {} as Record<string, unknown>,
  mutes: { sessions: [], spaces: [] },
  pins: { sessions: [], spaces: [] },
  todos: [] as unknown[],
  sessions: {} as Record<string, Session[]>,
  sessionSummaries: [] as Session[],
  assistant: undefined as unknown,
}));

vi.mock("../../lib/ui-placements-client", async (load) => {
  const real = await load<typeof import("../../lib/ui-placements-client")>();
  return {
    ...real,
    usePublicUIPlacements: () => mockPlacements.current,
  };
});

vi.mock("../../lib/store", async (load) => {
  const real = await load<typeof import("../../lib/store")>();
  return {
    ...real,
    useStore: (sel: (s: typeof mockStoreState) => unknown) => sel(mockStoreState),
    getState: () => mockStoreState,
    rememberSessionRow: vi.fn(),
  };
});

function makePlacementSnapshot(overrides: UIPlacementBucket[] = []): PublicPlacements {
  const entries: UIPlacementEntry[] = AGENT_ROW_MENU_ENTRY_IDS.map((id) => ({
    id: uIPlacementID(id),
    visibility: AGENT_ROW_MENU_DEFAULTS[id],
    binding: { hosts: ["web"] },
  }));
  const baseline: UIPlacementBucket[] = [{ region_id: AGENT_ROW_MENU_REGION, scope: uIPlacementScope("global"), entries }];
  return {
    layout: {
      owner: { kind: "hub_public", hub_scope: "hub-test", manager_id: uIPlacementManagerID("m1") },
      revision: uIPlacementRevision("rev-1"),
      baseline,
      overrides,
    },
    recommendation: { digest: "d1", baseline },
  };
}

function makeSession(overrides: Partial<Session> = {}): Session {
  return {
    machine_id: "mac-1",
    session_id: "s1",
    title: "Agent Alpha",
    cwd: "/repo/alpha",
    status: "idle",
    state: "idle",
    agent: "claude",
    pane_id: "w1:p1",
    capabilities: { close: true, rename: true, interrupt: true },
    ...overrides,
  } as Session;
}

function deferred<T>() {
  let resolve!: (v: T) => void;
  let reject!: (e: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

async function flush() {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
  });
}

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  mockStoreState.features = [AGENT_ARCHIVES_FEATURE, AGENT_ARCHIVE_CLOSE_FEATURE];
  mockStoreState.readOnlySession = false;
  mockPlacements.current = makePlacementSnapshot([
    {
      region_id: AGENT_ROW_MENU_REGION,
      scope: uIPlacementScope("web:regular"),
      entries: [{ id: uIPlacementID(AGENT_ROW_SELECT), visibility: "more" }],
    },
  ]);
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.clearAllMocks();
});

describe("core/agents.row-select menu placement & top-level reachability", () => {
  it("stays hidden by default (and on older Hubs), appears at top level when enabled, and excludes Persona chats", () => {
    const agent = makeSession();
    const personaChat = makeSession({ session_id: "c1", assistant: true });
    const baseOpts = {
      pinned: false,
      muted: false,
      features: [AGENT_ARCHIVES_FEATURE, AGENT_ARCHIVE_CLOSE_FEATURE],
      onRename: vi.fn(),
      onDelete: vi.fn(),
      onSelectRow: vi.fn(),
    };

    // Older Hub (no placements) and default recommendation: Select stays hidden.
    expect(agentRowMenuItems(agent, baseOpts).some((i) => i.key === "select")).toBe(false);
    expect(agentRowMenuItems(agent, { ...baseOpts, placements: makePlacementSnapshot() }).some((i) => i.key === "select")).toBe(false);

    // Enabled via layout override: Select is present AND stays at top level after groupAgentMenu.
    const enabled = mockPlacements.current!;
    const rawItems = agentRowMenuItems(agent, { ...baseOpts, placements: enabled, formFactor: "regular" });
    expect(rawItems.some((i) => i.key === "select")).toBe(true);
    const grouped = groupAgentMenu(rawItems, []);
    expect(grouped.some((i) => i.key === "select")).toBe(true);
    const selectItem = grouped.find((i) => i.key === "select")!;
    selectItem.onSelect();
    expect(baseOpts.onSelectRow).toHaveBeenCalledWith(agent);

    // Persona assistant chat never offers Select even when enabled.
    expect(agentRowMenuItems(personaChat, { ...baseOpts, placements: enabled, formFactor: "regular" }).some((i) => i.key === "select")).toBe(false);
  });
});

describe("multi-select UI interaction, async completion, retry, folding, and personalization", () => {
  it("toggles across SessionRow and AgentChatListRow without navigating, ignores Persona chats, and exits cleanly on Escape or all-succeeded async archive", async () => {
    const a1 = makeSession({ machine_id: "mac-1", session_id: "shared", title: "Alpha" });
    const a2 = makeSession({ machine_id: "mac-2", session_id: "shared", title: "Beta" });
    const chat = makeSession({ machine_id: "mac-1", session_id: "p1", title: "Persona Chat", assistant: true });

    const navSpy = vi.fn();
    const go = () => (e: React.MouseEvent) => {
      e.preventDefault();
      navSpy();
    };
    const gate = deferred<{ ok: boolean }>();
    const archiveCalls: string[] = [];
    const store = new Map<string, Session>([
      [agentSelectionKey(a1), a1],
      [agentSelectionKey(a2), a2],
    ]);
    const deps: BatchActionDeps = {
      getLatestSession: (mid, sid) => store.get(`${mid}\u0000${sid}`),
      getFeatures: () => [AGENT_ARCHIVES_FEATURE, AGENT_ARCHIVE_CLOSE_FEATURE],
      isReadOnly: () => false,
      isArchivedNow: () => false,
      isMachineOnline: () => true,
      archiveSession: async (s) => {
        archiveCalls.push(`${s.machine_id}/${s.session_id}`);
        return gate.promise;
      },
      closeSession: async () => ({}),
      dropSession: () => {},
      noteArchived: () => {},
      refresh: async () => {},
      concurrency: 2,
    };

    let enterRef!: (s: Session) => void;
    function Harness() {
      const sel = useAgentSelectionState({ visibleSessions: [a1, a2] });
      enterRef = sel.enter;
      return (
        <AgentSelectionContext.Provider value={sel}>
          <AgentSelectionBar selection={sel} deps={deps} />
          <SessionRow s={a1} k="s:mac-1/shared" reg={() => () => {}} hover={() => {}} active={false} to={{ name: "session", mid: "mac-1", sid: "shared" }} go={go} onMenu={() => {}} />
          <AgentChatListRow s={a2} k="s:mac-2/shared" reg={() => () => {}} hover={() => {}} active={false} to={{ name: "session", mid: "mac-2", sid: "shared" }} go={go} pinned={false} mutes={{ sessions: [], spaces: [] }} filters={DEFAULT_DIMENSION_FILTERS} ctx={{ machines: [], pins: { sessions: [], spaces: [] }, interactions: [], now: Date.now() }} onMenu={() => {}} />
          <SessionRow s={chat} k="j:p1" reg={() => () => {}} hover={() => {}} active={false} to={{ name: "persona", sid: "p1" }} go={go} showState={false} onMenu={() => {}} />
        </AgentSelectionContext.Provider>
      );
    }

    act(() => root.render(<Harness />));
    expect(host.querySelector('[data-testid="agent-selection-bar"]')).toBeNull();

    // Enter selection pre-selecting Alpha.
    act(() => enterRef(a1));
    expect(host.querySelector('[data-testid="agent-selection-count"]')?.textContent).toBe("1 selected");

    // Click Beta (AgentChatListRow) -> selects it without navigating (composite key avoids same session_id collision).
    const betaRow = host.querySelector<HTMLElement>('[data-agent-select-key="mac-2/shared"]')!;
    expect(betaRow).not.toBeNull();
    act(() => betaRow.click());
    expect(navSpy).not.toHaveBeenCalled();
    expect(host.querySelector('[data-testid="agent-selection-count"]')?.textContent).toBe("2 selected");

    // Persona chat row has NO checkbox and still behaves normally.
    expect(host.querySelector('[data-agent-select-key="mac-1/p1"]')).toBeNull();

    // Keyboard Space on Beta toggles it off, Enter toggles it back on.
    act(() => {
      betaRow.dispatchEvent(new KeyboardEvent("keydown", { key: " ", bubbles: true, cancelable: true }));
    });
    expect(host.querySelector('[data-testid="agent-selection-count"]')?.textContent).toBe("1 selected");
    act(() => {
      betaRow.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
    });
    expect(host.querySelector('[data-testid="agent-selection-count"]')?.textContent).toBe("2 selected");

    // Click Archive twice rapidly while async request is in-flight -> duplicate submit is prevented.
    const archiveBtn = host.querySelector<HTMLButtonElement>('[data-testid="agent-batch-archive"]')!;
    act(() => archiveBtn.click());
    act(() => archiveBtn.click());
    expect(archiveCalls).toEqual(["mac-1/shared", "mac-2/shared"]);

    // Resolve async archive -> MUST auto-exit selection mode (no leftover "0 selected" bar) and restore single-item navigation!
    await act(async () => {
      gate.resolve({ ok: true });
      await gate.promise;
    });
    await flush();

    expect(host.querySelector('[data-testid="agent-selection-bar"]')).toBeNull();
    const alphaLink = host.querySelector<HTMLAnchorElement>('a[href*="/mac-1/shared"]');
    expect(alphaLink).not.toBeNull();
    act(() => alphaLink!.click());
    expect(navSpy).toHaveBeenCalledTimes(1);

    // Re-enter and press Escape -> exits cleanly.
    act(() => enterRef(a1));
    expect(host.querySelector('[data-testid="agent-selection-bar"]')).not.toBeNull();
    act(() => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    });
    expect(host.querySelector('[data-testid="agent-selection-bar"]')).toBeNull();
  });

  it("respects hidden row-archive and row-close personalization in the batch toolbar", () => {
    mockPlacements.current = makePlacementSnapshot([
      {
        region_id: AGENT_ROW_MENU_REGION,
        scope: uIPlacementScope("web:regular"),
        entries: [
          { id: uIPlacementID(AGENT_ROW_SELECT), visibility: "more" },
          { id: uIPlacementID(AGENT_ROW_ARCHIVE), visibility: "hidden" },
          { id: uIPlacementID(AGENT_ROW_CLOSE), visibility: "hidden" },
        ],
      },
    ]);
    const a1 = makeSession();
    let enterRef!: (s: Session) => void;
    function Harness() {
      const sel = useAgentSelectionState({ visibleSessions: [a1] });
      enterRef = sel.enter;
      return <AgentSelectionBar selection={sel} />;
    }
    act(() => root.render(<Harness />));
    act(() => enterRef(a1));
    expect(host.querySelector('[data-testid="agent-batch-archive"]')).toBeNull();
    expect(host.querySelector('[data-testid="agent-batch-close"]')).toBeNull();
    expect(host.querySelector('[data-testid="agent-selection-no-actions"]')).not.toBeNull();
  });

  it("preserves original confirmed close mode on retry (never escalates plain close to archive+close) and excludes folded/filtered rows", async () => {
    const plainOk = makeSession({ session_id: "plain-ok", title: "Plain OK", agent: "codex", started_by_persona: false });
    const plainFail = makeSession({ session_id: "plain-fail", title: "Plain Fail", agent: "codex", started_by_persona: false });
    const foldedRow = makeSession({ session_id: "folded-1", title: "Folded One" });

    const store = new Map<string, Session>([
      [agentSelectionKey(plainOk), plainOk],
      [agentSelectionKey(plainFail), plainFail],
      [agentSelectionKey(foldedRow), foldedRow],
    ]);
    const archiveSpy = vi.fn(async () => ({ ok: true, close: { closed: true, outcome: "closed" } }));
    const closeSpy = vi.fn(async (s: Session) => {
      if (s.session_id === "plain-fail") throw new Error("temporary timeout");
      return { ok: true };
    });

    const deps: BatchActionDeps = {
      getLatestSession: (mid, sid) => store.get(`${mid}\u0000${sid}`),
      getFeatures: () => [AGENT_ARCHIVES_FEATURE, AGENT_ARCHIVE_CLOSE_FEATURE],
      isReadOnly: () => false,
      isArchivedNow: () => false,
      isMachineOnline: () => true,
      archiveSession: archiveSpy,
      closeSession: closeSpy,
      dropSession: () => {},
      noteArchived: () => {},
      refresh: async () => {},
      concurrency: 2,
    };

    let enterRef!: (s: Session) => void;
    let toggleRef!: (s: Session) => void;
    const containerRef = { current: null as HTMLDivElement | null };

    function Harness() {
      const sel = useAgentSelectionState({ visibleSessions: [plainOk, plainFail, foldedRow] });
      enterRef = sel.enter;
      toggleRef = sel.toggle;
      return (
        <div ref={(el) => { containerRef.current = el; }}>
          <AgentSelectionBar selection={sel} containerRef={containerRef} deps={deps} />
          <div data-agent-select-key="mac-1/plain-ok" />
          <div data-agent-select-key="mac-1/plain-fail" />
          <div inert>
            <div data-agent-select-key="mac-1/folded-1" />
          </div>
        </div>
      );
    }

    act(() => root.render(<Harness />));
    act(() => enterRef(plainOk));
    act(() => toggleRef(plainFail));
    act(() => toggleRef(foldedRow));

    // Open close confirmation -> folded row is pruned and NOT included in confirmation or requests!
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="agent-batch-close"]')!.click());
    const dialogBody = document.body.querySelector('[data-testid="batch-close-dialog-body"]');
    expect(dialogBody).not.toBeNull();
    expect(dialogBody!.textContent).toContain("Plain OK");
    expect(dialogBody!.textContent).toContain("Plain Fail");
    expect(dialogBody!.textContent).not.toContain("Folded One");

    // Confirm close -> plainOk succeeds, plainFail fails.
    await act(async () => {
      document.body.querySelector<HTMLButtonElement>('[data-testid="batch-close-confirm"]')!.click();
    });
    await flush();

    expect(closeSpy).toHaveBeenCalledTimes(2);
    expect(archiveSpy).not.toHaveBeenCalled();
    expect(document.body.querySelector('[data-testid="batch-result-retry"]')).not.toBeNull();

    // Now mutate plainFail so archiveOffers().close would become "ok" (would switch mode from "close" -> "archive").
    store.set(agentSelectionKey(plainFail), { ...plainFail, started_by_persona: true });

    // Click Retry -> MUST NOT repeat plainOk AND MUST NOT escalate plainFail to archive+close!
    await act(async () => {
      document.body.querySelector<HTMLButtonElement>('[data-testid="batch-result-retry"]')!.click();
    });
    await flush();

    expect(archiveSpy).not.toHaveBeenCalled();
    expect(closeSpy).toHaveBeenCalledTimes(2);
    const resultText = document.body.querySelector('[data-testid="batch-result-dialog-body"]')?.textContent ?? "";
    expect(resultText).toContain("State or close mode changed after confirmation");
  });

  it("prunes selection when scope changes even if scope changed while busy", async () => {
    const a1 = makeSession({ session_id: "a1" });
    let setBusyRef!: (b: boolean) => void;
    let enterRef!: (s: Session) => void;
    let setScopeRef!: (k: string) => void;
    let countRef = 0;

    function Harness({ scope }: { scope: string }) {
      const sel = useAgentSelectionState({ scopeKey: scope });
      setBusyRef = sel.setBusy;
      enterRef = sel.enter;
      countRef = sel.count;
      return <div data-count={sel.count} />;
    }

    function Wrapper() {
      const [scope, setScope] = ReactUseState("all");
      setScopeRef = setScope;
      return <Harness scope={scope} />;
    }

    act(() => root.render(<Wrapper />));
    act(() => enterRef(a1));
    expect(countRef).toBe(1);

    // Change scope while busy -> should NOT drop the pending cleanup; once !busy, selection clears.
    act(() => setBusyRef(true));
    act(() => setScopeRef("working"));
    expect(countRef).toBe(1);
    act(() => setBusyRef(false));
    await flush();
    expect(countRef).toBe(0);
  });

  it("cancels batch close confirmation without sending requests and preserves selection for further editing", async () => {
    const a1 = makeSession({ session_id: "c1", title: "Cancel Test" });
    const store = new Map([[agentSelectionKey(a1), a1]]);
    const archiveSpy = vi.fn(async () => ({ ok: true, close: { closed: true, outcome: "closed" } }));
    const closeSpy = vi.fn(async () => ({ ok: true }));
    const deps: BatchActionDeps = {
      getLatestSession: (mid, sid) => store.get(`${mid}\u0000${sid}`),
      getFeatures: () => [AGENT_ARCHIVES_FEATURE, AGENT_ARCHIVE_CLOSE_FEATURE],
      isReadOnly: () => false,
      isArchivedNow: () => false,
      isMachineOnline: () => true,
      archiveSession: archiveSpy,
      closeSession: closeSpy,
      dropSession: () => {},
      noteArchived: () => {},
      refresh: async () => {},
    };
    let enterRef!: (s: Session) => void;
    function Harness() {
      const sel = useAgentSelectionState({ visibleSessions: [a1] });
      enterRef = sel.enter;
      return <AgentSelectionBar selection={sel} deps={deps} />;
    }
    act(() => root.render(<Harness />));
    act(() => enterRef(a1));
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="agent-batch-close"]')!.click());
    expect(document.body.querySelector('[data-testid="batch-close-dialog-body"]')).not.toBeNull();
    act(() => document.body.querySelector<HTMLButtonElement>('[data-testid="batch-close-cancel"]')!.click());
    await flush();
    expect(archiveSpy).not.toHaveBeenCalled();
    expect(closeSpy).not.toHaveBeenCalled();
    expect(document.body.querySelector('[data-testid="batch-close-dialog-body"]')).toBeNull();
    // Selection stays active so user can adjust selection or cancel.
    expect(host.querySelector('[data-testid="agent-selection-count"]')?.textContent).toBe("1 selected");
  });

  it("never remounts the Agents list subtree when AgentSelectionScope transitions from idle to active on first Select", async () => {
    const a1 = makeSession({ session_id: "scroll-row", title: "Loaded After Scroll" });
    let mountCount = 0;
    let enterFn!: (s: Session) => void;

    function TrackedList() {
      useEffect(() => {
        mountCount++;
      }, []);
      return <div data-testid="tracked-list">List body</div>;
    }

    function Harness() {
      return (
        <AgentSelectionScope visibleSessions={[a1]}>
          {(sel, bar) => {
            enterFn = sel.enter;
            return (
              <>
                {bar}
                <TrackedList />
              </>
            );
          }}
        </AgentSelectionScope>
      );
    }

    act(() => root.render(<Harness />));
    expect(mountCount).toBe(1);

    await act(async () => {
      await import("./AgentSelectionRuntime");
      enterFn(a1);
    });
    await vi.waitFor(() => {
      expect(host.querySelector('[data-testid="agent-selection-bar"]')).not.toBeNull();
    });

    // First lazy load of AgentSelectionRuntime must NOT remount TrackedList (scroll & pagination preserved).
    expect(mountCount).toBe(1);
    expect(host.querySelector('[data-testid="agent-selection-count"]')?.textContent).toBe("1 selected");
  });
});
