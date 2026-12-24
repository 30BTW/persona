// @vitest-environment jsdom
import { act, useEffect, useState as ReactUseState, useSyncExternalStore } from "react";
import { AgentSelectionScope } from "./AgentSelectionScope";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  globalThis.IntersectionObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof IntersectionObserver;
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
});
import { AGENT_ARCHIVE_CLOSE_FEATURE, AGENT_ARCHIVES_FEATURE } from "../../lib/agent-archives";
import {
  FOCUSED_PREVIEW_LIMIT,
  type AgentsHighlights,
  type HighlightsItem,
} from "../../lib/agent-highlights";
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
import { HighlightsList } from "./HighlightsList";
import { SidebarRowsProvider } from "../sidebar-rows-surface";
import { NavRow } from "../shell/navigation/SidebarRows";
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
const mockViewport = vi.hoisted(() => {
  let phone = false;
  const listeners = new Set<() => void>();
  return {
    getPhone: () => phone,
    setPhone(next: boolean) {
      phone = next;
      for (const fn of listeners) fn();
    },
    subscribe(fn: () => void) {
      listeners.add(fn);
      return () => { listeners.delete(fn); };
    },
  };
});
const mockHighlights = vi.hoisted(() => ({ current: null as AgentsHighlights | null }));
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

vi.mock("../../lib/viewport", async (load) => {
  const real = await load<typeof import("../../lib/viewport")>();
  return {
    ...real,
    useMedia: (query: string) =>
      useSyncExternalStore(
        mockViewport.subscribe,
        () => (query === real.PHONE ? mockViewport.getPhone() : false),
        () => false,
      ),
  };
});

vi.mock("../../lib/agent-highlights", async (load) => {
  const real = await load<typeof import("../../lib/agent-highlights")>();
  return {
    ...real,
    cachedAgentsHighlights: () => mockHighlights.current,
    fetchAgentsHighlights: async () => mockHighlights.current ?? { mode: "highlights", fallback_reason: "", groups: [], generated_at: "2026-12-24T00:00:00Z" },
  };
});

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
  mockViewport.setPhone(false);
  mockHighlights.current = null;
  mockStoreState.features = [AGENT_ARCHIVES_FEATURE, AGENT_ARCHIVE_CLOSE_FEATURE];
  mockStoreState.readOnlySession = false;
  mockStoreState.sessions = {};
  mockStoreState.sessionSummaries = [];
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

  it("prunes HighlightsList trailing selections when Show less collapses unmounted rows across archive, close confirmation, and retry", async () => {
    const total = FOCUSED_PREVIEW_LIMIT + 2;
    const sessions: Session[] = Array.from({ length: total }, (_, idx) =>
      makeSession({
        machine_id: "mac-1",
        session_id: `hl-${idx + 1}`,
        title: `Highlight ${idx + 1}`,
        agent: "codex",
        started_by_persona: false,
      }),
    );
    const first = sessions[0]!;
    const last = sessions[total - 1]!;
    const items: HighlightsItem[] = sessions.map((s, idx) => ({
      machine_id: s.machine_id,
      session_id: s.session_id,
      score: 100 - idx,
      reason_code: "recent",
      reason_arg: "",
      pinned: false,
      summary: s,
    }));
    mockHighlights.current = {
      mode: "highlights",
      fallback_reason: "",
      generated_at: "2026-12-24T00:00:00Z",
      groups: [
        {
          id: "focused",
          kind: "focused",
          title: "Focused",
          default_folded: false,
          items,
        },
      ],
    };
    mockStoreState.sessions = { "mac-1": sessions };

    const store = new Map(sessions.map((s) => [agentSelectionKey(s), s]));
    const archiveCalls: string[] = [];
    const closeCalls: string[] = [];
    let failLastClose = false;
    const deps: BatchActionDeps = {
      getLatestSession: (mid, sid) => store.get(`${mid}\u0000${sid}`),
      getFeatures: () => [AGENT_ARCHIVES_FEATURE, AGENT_ARCHIVE_CLOSE_FEATURE],
      isReadOnly: () => false,
      isArchivedNow: () => false,
      isMachineOnline: () => true,
      archiveSession: async (s) => {
        archiveCalls.push(s.session_id);
        return { ok: true };
      },
      closeSession: async (s) => {
        closeCalls.push(s.session_id);
        if (failLastClose && s.session_id === last.session_id) {
          throw new Error("transient failure");
        }
        return { ok: true };
      },
      dropSession: () => {},
      noteArchived: () => {},
      refresh: async () => {},
      concurrency: 2,
    };

    const groupsRef = { current: null as HTMLDivElement | null };
    let enterRef!: (s: Session) => void;
    const go = () => (e: React.MouseEvent) => e.preventDefault();

    function Harness() {
      const sel = useAgentSelectionState({ scopeKey: "highlights" });
      enterRef = sel.enter;
      return (
        <SidebarRowsProvider value={{ NavRow, SessionRow }}>
          <AgentSelectionContext.Provider value={sel}>
            <div ref={(el) => { groupsRef.current = el; }}>
              <AgentSelectionBar selection={sel} containerRef={groupsRef} deps={deps} compact />
              <HighlightsList
                groupsRef={groupsRef}
                reg={() => () => {}}
                hover={() => {}}
                activeKey=""
                go={go}
                query=""
                hubUnreachable={false}
                onViewAll={() => {}}
                onUnsupported={() => {}}
              />
            </div>
          </AgentSelectionContext.Provider>
        </SidebarRowsProvider>
      );
    }

    act(() => root.render(<Harness />));
    await flush();

    // Initially capped to FOCUSED_PREVIEW_LIMIT rows; trailing row is not mounted.
    expect(host.querySelector(`[href*="/${last.session_id}"]`)).toBeNull();

    // Expand focused preview -> select first row and trailing row -> both selected.
    const showMoreBtn = host.querySelector<HTMLButtonElement>("[data-highlights-expand] button")!;
    expect(showMoreBtn).not.toBeNull();
    act(() => showMoreBtn.click());
    await flush();

    act(() => enterRef(first));
    const lastRow = host.querySelector<HTMLElement>(`[data-agent-select-key="mac-1/${last.session_id}"]`)!;
    expect(lastRow).not.toBeNull();
    act(() => lastRow.click());
    expect(host.querySelector('[data-testid="agent-selection-count"]')?.textContent).toBe("2 selected");

    // Click Show less -> trailing row unmounts AND is pruned from selection immediately.
    const showLessBtn = host.querySelector<HTMLButtonElement>("[data-highlights-expand] button")!;
    act(() => showLessBtn.click());
    await flush();
    expect(host.querySelector(`[data-agent-select-key="mac-1/${last.session_id}"]`)).toBeNull();
    expect(host.querySelector('[data-testid="agent-selection-count"]')?.textContent).toBe("1 selected");

    // Batch Archive acts ONLY on the still-visible first row, never on the collapsed trailing row.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="agent-batch-archive"]')!.click();
    });
    await flush();
    expect(archiveCalls).toEqual([first.session_id]);

    // Re-expand, select first + last, open Close confirm -> collapse Show less -> confirm dialog clears and never closes last.
    act(() => host.querySelector<HTMLButtonElement>("[data-highlights-expand] button")!.click());
    await flush();
    act(() => enterRef(first));
    act(() => host.querySelector<HTMLElement>(`[data-agent-select-key="mac-1/${last.session_id}"]`)!.click());
    expect(host.querySelector('[data-testid="agent-selection-count"]')?.textContent).toBe("2 selected");
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="agent-batch-close"]')!.click());
    expect(document.body.querySelector('[data-testid="batch-close-dialog-body"]')?.textContent).toContain(last.title);

    // Collapsing Show less while confirm dialog is open invalidates the stale confirmation and prunes last.
    act(() => host.querySelector<HTMLButtonElement>("[data-highlights-expand] button")!.click());
    await flush();
    expect(document.body.querySelector('[data-testid="batch-close-dialog-body"]')).toBeNull();
    expect(host.querySelector('[data-testid="agent-selection-count"]')?.textContent).toBe("1 selected");
    expect(closeCalls).toEqual([]);

    // Re-expand, select first + last, close with last failing -> collapse Show less -> Retry MUST send 0 requests.
    failLastClose = true;
    act(() => host.querySelector<HTMLButtonElement>("[data-highlights-expand] button")!.click());
    await flush();
    act(() => host.querySelector<HTMLElement>(`[data-agent-select-key="mac-1/${last.session_id}"]`)!.click());
    expect(host.querySelector('[data-testid="agent-selection-count"]')?.textContent).toBe("2 selected");
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="agent-batch-close"]')!.click());
    await act(async () => {
      document.body.querySelector<HTMLButtonElement>('[data-testid="batch-close-confirm"]')!.click();
    });
    await flush();
    expect(closeCalls).toEqual([first.session_id, last.session_id]);
    expect(document.body.querySelector('[data-testid="batch-result-retry"]')).not.toBeNull();

    // Collapse Show less so the failed trailing row unmounts, then click Retry -> 0 new requests.
    act(() => host.querySelector<HTMLButtonElement>("[data-highlights-expand] button")!.click());
    await flush();
    const retryBtn = document.body.querySelector<HTMLButtonElement>('[data-testid="batch-result-retry"]');
    if (retryBtn) {
      await act(async () => { retryBtn.click(); });
      await flush();
    }
    expect(closeCalls).toEqual([first.session_id, last.session_id]);
  });

  it("keeps virtualized off-viewport selections intact while pruning rows truncated by Earlier fold", async () => {
    const recent = makeSession({ session_id: "v-recent", title: "Recent Row" });
    const virtualOffscreen = makeSession({ session_id: "v-offscreen", title: "Offscreen Virtualized Row" });
    const earlierRow = makeSession({ session_id: "v-earlier", title: "Earlier Row" });

    const store = new Map([
      [agentSelectionKey(recent), recent],
      [agentSelectionKey(virtualOffscreen), virtualOffscreen],
      [agentSelectionKey(earlierRow), earlierRow],
    ]);
    const archiveCalls: string[] = [];
    const deps: BatchActionDeps = {
      getLatestSession: (mid, sid) => store.get(`${mid}\u0000${sid}`),
      getFeatures: () => [AGENT_ARCHIVES_FEATURE, AGENT_ARCHIVE_CLOSE_FEATURE],
      isReadOnly: () => false,
      isArchivedNow: () => false,
      isMachineOnline: () => true,
      archiveSession: async (s) => {
        archiveCalls.push(s.session_id);
        return { ok: true };
      },
      closeSession: async () => ({ ok: true }),
      dropSession: () => {},
      noteArchived: () => {},
      refresh: async () => {},
    };

    let enterRef!: (s: Session) => void;
    let toggleRef!: (s: Session) => void;
    let setEarlierFoldedRef!: (folded: boolean) => void;
    const containerRef = { current: null as HTMLDivElement | null };

    function VirtualizedHarness() {
      const [earlierFolded, setEarlierFolded] = ReactUseState(false);
      setEarlierFoldedRef = setEarlierFolded;
      const sel = useAgentSelectionState({ scopeKey: "flat" });
      enterRef = sel.enter;
      toggleRef = sel.toggle;
      const logicalVisible = earlierFolded ? [recent, virtualOffscreen] : [recent, virtualOffscreen, earlierRow];
      const setVisible = sel.setVisibleSessions;
      useEffect(() => {
        if (sel.active) setVisible?.(logicalVisible);
        else setVisible?.(null);
      }, [sel.active, setVisible, earlierFolded]);

      return (
        <div ref={(el) => { containerRef.current = el; }}>
          <AgentSelectionBar selection={sel} containerRef={containerRef} deps={deps} compact />
          {/* Only `recent` is mounted in DOM; `virtualOffscreen` is scrolled out of the virtualizer window. */}
          <div data-agent-select-key="mac-1/v-recent" />
        </div>
      );
    }

    act(() => root.render(<VirtualizedHarness />));
    act(() => enterRef(recent));
    act(() => toggleRef(virtualOffscreen));
    act(() => toggleRef(earlierRow));
    await flush();
    expect(host.querySelector('[data-testid="agent-selection-count"]')?.textContent).toBe("3 selected");

    // Folding Earlier prunes `earlierRow` while preserving unmounted virtualized `virtualOffscreen`.
    act(() => setEarlierFoldedRef(true));
    await flush();
    expect(host.querySelector('[data-testid="agent-selection-count"]')?.textContent).toBe("2 selected");

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="agent-batch-archive"]')!.click();
    });
    await flush();
    expect(archiveCalls).toEqual(["v-recent", "v-offscreen"]);
  });

  it("exits multi-select and restores row navigation when resizing from regular to compact hides core/agents.row-select", async () => {
    // Enabled in web:regular, default hidden in web:compact.
    const a1 = makeSession({ session_id: "vp-1", title: "Responsive Agent" });
    const navSpy = vi.fn();
    const go = () => (e: React.MouseEvent) => {
      e.preventDefault();
      navSpy();
    };

    let enterRef!: (s: Session) => void;
    let activeRef = false;
    function Harness() {
      const sel = useAgentSelectionState({ visibleSessions: [a1] });
      enterRef = sel.enter;
      activeRef = sel.active;
      return (
        <AgentSelectionContext.Provider value={sel}>
          <AgentSelectionBar selection={sel} compact />
          <SessionRow s={a1} k="s:mac-1/vp-1" reg={() => () => {}} hover={() => {}} active={false} to={{ name: "session", mid: "mac-1", sid: "vp-1" }} go={go} onMenu={() => {}} />
        </AgentSelectionContext.Provider>
      );
    }

    act(() => root.render(<Harness />));
    act(() => enterRef(a1));
    await flush();
    expect(activeRef).toBe(true);
    expect(host.querySelector('[data-testid="agent-selection-bar"]')).not.toBeNull();

    // While in wide (regular) viewport, clicking row toggles selection instead of navigating.
    act(() => host.querySelector<HTMLElement>('[data-agent-select-key="mac-1/vp-1"]')!.click());
    expect(navSpy).not.toHaveBeenCalled();

    // Switch viewport below PHONE breakpoint -> formFactor becomes "compact" -> showSelect becomes false.
    act(() => mockViewport.setPhone(true));
    await flush();

    // Selection MUST exit automatically so rows are never stuck without a Cancel toolbar.
    expect(activeRef).toBe(false);
    expect(host.querySelector('[data-testid="agent-selection-bar"]')).toBeNull();
    expect(host.querySelector('[data-agent-select-key="mac-1/vp-1"]')).toBeNull();

    // Normal single-item navigation works again immediately.
    const link = host.querySelector<HTMLAnchorElement>('a[href*="/mac-1/vp-1"]')!;
    expect(link).not.toBeNull();
    act(() => link.click());
    expect(navSpy).toHaveBeenCalledTimes(1);
  });

  it("uses design-system rounded-chip radius token (no arbitrary rounded-[4px]) on selection checkboxes", async () => {
    const a1 = makeSession({ session_id: "tok-1", title: "Token Row" });
    const a2 = makeSession({ session_id: "tok-2", title: "Chat Style Row" });
    const go = () => (e: React.MouseEvent) => e.preventDefault();
    let enterFn!: (s: Session) => void;

    function Harness() {
      return (
        <AgentSelectionScope visibleSessions={[a1, a2]}>
          {(sel, bar) => {
            enterFn = sel.enter;
            return (
              <>
                {bar}
                <SessionRow s={a1} k="s:mac-1/tok-1" reg={() => () => {}} hover={() => {}} active={false} to={{ name: "session", mid: "mac-1", sid: "tok-1" }} go={go} onMenu={() => {}} />
                <AgentChatListRow s={a2} k="s:mac-1/tok-2" reg={() => () => {}} hover={() => {}} active={false} to={{ name: "session", mid: "mac-1", sid: "tok-2" }} go={go} pinned={false} mutes={{ sessions: [], spaces: [] }} filters={DEFAULT_DIMENSION_FILTERS} ctx={{ machines: [], pins: { sessions: [], spaces: [] }, interactions: [], now: Date.now() }} onMenu={() => {}} />
              </>
            );
          }}
        </AgentSelectionScope>
      );
    }

    act(() => root.render(<Harness />));
    await act(async () => {
      await import("./AgentSelectionRuntime");
      enterFn(a1);
    });
    await vi.waitFor(() => {
      expect(host.querySelectorAll("[data-agent-select-checkbox]").length).toBe(2);
    });
    for (const box of host.querySelectorAll<HTMLElement>("[data-agent-select-checkbox]")) {
      expect(box.className).toContain("rounded-chip");
      expect(box.className).not.toContain("rounded-[4px]");
    }
  });

  it("clears stale batch result and Retry when switching filter scope even when visibleSessions prunes selected rows", async () => {
    const s1 = makeSession({ session_id: "sc-1", title: "Idle Failed" });
    const s2 = makeSession({ session_id: "sc-2", title: "Idle OK" });
    const s3 = makeSession({ session_id: "sc-3", title: "Working Row", status: "working", state: "working" });
    const store = new Map([
      [agentSelectionKey(s1), s1],
      [agentSelectionKey(s2), s2],
      [agentSelectionKey(s3), s3],
    ]);
    const deps: BatchActionDeps = {
      getLatestSession: (mid, sid) => store.get(`${mid}\u0000${sid}`),
      getFeatures: () => [AGENT_ARCHIVES_FEATURE, AGENT_ARCHIVE_CLOSE_FEATURE],
      isReadOnly: () => false,
      isArchivedNow: () => false,
      isMachineOnline: () => true,
      archiveSession: async (s) => {
        if (s.session_id === "sc-1") throw new Error("network error");
        return { ok: true };
      },
      closeSession: async () => ({ ok: true }),
      dropSession: () => {},
      noteArchived: () => {},
      refresh: async () => {},
    };

    let enterRef!: (s: Session) => void;
    let toggleRef!: (s: Session) => void;
    let setFilterRef!: (f: "all" | "working") => void;

    function Harness() {
      const [filter, setFilter] = ReactUseState<"all" | "working">("all");
      setFilterRef = setFilter;
      const visible = filter === "all" ? [s1, s2, s3] : [s3];
      const sel = useAgentSelectionState({ visibleSessions: visible, scopeKey: filter });
      enterRef = sel.enter;
      toggleRef = sel.toggle;
      return <AgentSelectionBar selection={sel} deps={deps} />;
    }

    act(() => root.render(<Harness />));
    act(() => enterRef(s1));
    act(() => toggleRef(s2));
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="agent-batch-archive"]')!.click();
    });
    await flush();
    expect(document.body.querySelector('[data-testid="batch-result-dialog-body"]')).not.toBeNull();
    expect(document.body.querySelector('[data-testid="batch-result-retry"]')).not.toBeNull();

    // Switch filter scope ("all" -> "working"): visibleSessions drops s1 AND scopeKey changes.
    // Must clear stale BatchResultDialog & Retry instead of misclassifying as ordinary hidden-row prune.
    act(() => setFilterRef("working"));
    await flush();
    expect(document.body.querySelector('[data-testid="batch-result-dialog-body"]')).toBeNull();
    expect(document.body.querySelector('[data-testid="batch-result-retry"]')).toBeNull();
  });

  it("clears stale batch result when switching scope after an earlier ordinary collapse, while keeping failure feedback and scoping Retry on ordinary collapse alone", async () => {
    const s1 = makeSession({ session_id: "fc-1", title: "Visible Failed" });
    const s2 = makeSession({ session_id: "fc-2", title: "Collapsible Failed" });
    const store = new Map([
      [agentSelectionKey(s1), s1],
      [agentSelectionKey(s2), s2],
    ]);
    const archiveCalls: string[] = [];
    let failVisible = true;
    const deps: BatchActionDeps = {
      getLatestSession: (mid, sid) => store.get(`${mid}\u0000${sid}`),
      getFeatures: () => [AGENT_ARCHIVES_FEATURE, AGENT_ARCHIVE_CLOSE_FEATURE],
      isReadOnly: () => false,
      isArchivedNow: () => false,
      isMachineOnline: () => true,
      archiveSession: async (s) => {
        archiveCalls.push(s.session_id);
        if (s.session_id === "fc-2" || failVisible) throw new Error("transient failure");
        return { ok: true };
      },
      closeSession: async () => ({ ok: true }),
      dropSession: () => {},
      noteArchived: () => {},
      refresh: async () => {},
    };

    let enterRef!: (s: Session) => void;
    let toggleRef!: (s: Session) => void;
    let setCollapsedRef!: (c: boolean) => void;
    let setScopeRef!: (k: string) => void;

    function Harness() {
      const [collapsed, setCollapsed] = ReactUseState(false);
      const [scope, setScope] = ReactUseState("all");
      setCollapsedRef = setCollapsed;
      setScopeRef = setScope;
      const visible = collapsed ? [s1] : [s1, s2];
      const sel = useAgentSelectionState({ visibleSessions: visible, scopeKey: scope });
      enterRef = sel.enter;
      toggleRef = sel.toggle;
      return <AgentSelectionBar selection={sel} deps={deps} />;
    }

    act(() => root.render(<Harness />));
    act(() => enterRef(s1));
    act(() => toggleRef(s2));
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="agent-batch-archive"]')!.click();
    });
    await flush();
    expect(archiveCalls).toEqual(["fc-1", "fc-2"]);
    expect(document.body.querySelector('[data-testid="batch-result-dialog-body"]')).not.toBeNull();
    expect(document.body.querySelector('[data-testid="batch-result-retry"]')?.textContent).toContain("2");

    // 1) Ordinary collapse (scopeKey unchanged): failure feedback MUST stay visible,
    //    and Retry MUST only target the still-visible failed item (fc-1), never the collapsed fc-2.
    act(() => setCollapsedRef(true));
    await flush();
    expect(document.body.querySelector('[data-testid="batch-result-dialog-body"]')).not.toBeNull();
    expect(document.body.querySelector('[data-testid="batch-result-retry"]')?.textContent).toContain("1");

    failVisible = false;
    await act(async () => {
      document.body.querySelector<HTMLButtonElement>('[data-testid="batch-result-retry"]')!.click();
    });
    await flush();
    expect(archiveCalls).toEqual(["fc-1", "fc-2", "fc-1"]);
    // fc-1 succeeded, collapsed fc-2 remains in historical failure feedback, Retry button hides (0 visible failed items).
    expect(document.body.querySelector('[data-testid="batch-result-dialog-body"]')).not.toBeNull();
    expect(document.body.querySelector('[data-testid="batch-result-retry"]')).toBeNull();

    // 2) Now switch scopeKey AFTER the earlier ordinary collapse -> stale result MUST clear immediately.
    act(() => setScopeRef("idle"));
    await flush();
    expect(document.body.querySelector('[data-testid="batch-result-dialog-body"]')).toBeNull();
  });

  it("clears stale batch result and confirmation when scope changes while an async batch operation is in-flight", async () => {
    const s1 = makeSession({ session_id: "bf-1", title: "In-flight Failed" });
    const s2 = makeSession({ session_id: "bf-2", title: "Other Scope Row" });
    const store = new Map([
      [agentSelectionKey(s1), s1],
      [agentSelectionKey(s2), s2],
    ]);
    const gate = deferred<{ ok: boolean }>();
    const deps: BatchActionDeps = {
      getLatestSession: (mid, sid) => store.get(`${mid}\u0000${sid}`),
      getFeatures: () => [AGENT_ARCHIVES_FEATURE, AGENT_ARCHIVE_CLOSE_FEATURE],
      isReadOnly: () => false,
      isArchivedNow: () => false,
      isMachineOnline: () => true,
      archiveSession: async () => gate.promise,
      closeSession: async () => ({ ok: true }),
      dropSession: () => {},
      noteArchived: () => {},
      refresh: async () => {},
    };

    let enterRef!: (s: Session) => void;
    let setScopeRef!: (k: "all" | "other") => void;

    function Harness() {
      const [scope, setScope] = ReactUseState<"all" | "other">("all");
      setScopeRef = setScope;
      const visible = scope === "all" ? [s1] : [s2];
      const sel = useAgentSelectionState({ visibleSessions: visible, scopeKey: scope });
      enterRef = sel.enter;
      return <AgentSelectionBar selection={sel} deps={deps} />;
    }

    act(() => root.render(<Harness />));
    act(() => enterRef(s1));

    // Start async batch archive (busy === true).
    act(() => {
      host.querySelector<HTMLButtonElement>('[data-testid="agent-batch-archive"]')!.click();
    });
    // Switch scope while request is still in-flight.
    act(() => setScopeRef("other"));

    // Request finishes with failure after scope already changed -> stale result must NOT linger in the new scope.
    await act(async () => {
      gate.reject(new Error("boom"));
      await gate.promise.catch(() => {});
    });
    await flush();
    expect(document.body.querySelector('[data-testid="batch-result-dialog-body"]')).toBeNull();
    expect(document.body.querySelector('[data-testid="batch-result-retry"]')).toBeNull();
  });
});
