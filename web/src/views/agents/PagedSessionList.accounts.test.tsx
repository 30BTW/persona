// @vitest-environment jsdom
// The personal list by account (#16248): the hub groups personal Agents by account id; each heading and each choice of
// the account picker names the account as /agents lists it, after its provider's mark, with the id as the tooltip.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { api, setToken } from "../../lib/api";
import type { AgentSourceStatus } from "../../lib/agents";
import { loadPages } from "../../lib/lazy-page";
import { SessionList, type ListCounts } from "../../lib/session-list";
import { resetSignedURLCache } from "../../lib/url-sign";
import { mockUrlSignResponse } from "../../test/url-sign-fixture";
import { PagedSessionList } from "./PagedSessionList";
import { useAccountGroups } from "./account-groups";

vi.mock("../../lib/api", async (original) => ({ ...await original<typeof import("../../lib/api")>(), api: vi.fn() }));
vi.mock("../../lib/store", () => ({
  onHubEvent: () => () => {},
  // the grouped list reads the computers' online state (GroupedSessions, #13522): none here
  useStore: (select: (state: { machines: [] }) => unknown) => select({ machines: [] }),
  // since #29317 the list's imports load ui-placements-client, which subscribes to these when it loads; no test sends one
  onUIPlacementMessage: () => () => {},
  onAppSocket: () => () => {},
  // lib/outbox.ts empties every outbox when the credential changes (#32670)
  getState: () => ({ outbox: {} }),
  setOutbox: () => {},
}));
const agents = vi.hoisted(() => ({
  sources: null as AgentSourceStatus[] | null,
  sessions: [] as { id: string; accountId: string; provider: string; kind?: string; hasAvatar?: boolean; avatarVersion?: string }[],
}));
vi.mock("../../lib/agents", async (original) => ({
  ...await original<typeof import("../../lib/agents")>(),
  useAgentList: () => ({ sessions: agents.sessions, loaded: true, error: "", sources: agents.sources }),
}));
vi.mock("@tanstack/react-virtual", () => ({
  useVirtualizer: ({ count, getItemKey }: { count: number; getItemKey: (i: number) => string }) => ({
    getVirtualItems: () => Array.from({ length: count }, (_, index) => ({ index, key: getItemKey(index), start: index * 32 })),
    getTotalSize: () => count * 32,
    measureElement: () => {},
  }),
}));
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;

type Row = { id: string; accountId: string; provider: string };
const ROWS: Row[] = [
  { id: "s1", accountId: "acct-grok", provider: "grok_bot" }, { id: "s2", accountId: "acct-dots", provider: "dots" },
  { id: "s3", accountId: "acct-muse", provider: "muse2api" }, { id: "s4", accountId: "acct-gone", provider: "groq" },
  { id: "s5", accountId: "acct-blank", provider: "claude_duet" },
];
const SOURCES: AgentSourceStatus[] = [
  { source: "bridge-a", enabled: true, accounts: [{ accountId: "acct-grok", provider: "grok_bot", displayName: "Grok Bot" }, { accountId: "acct-dots", provider: "dots", displayName: "Dots · Example User" }] },
  { source: "bridge-b", enabled: true, accounts: [{ accountId: "acct-muse", provider: "muse2api", displayName: "Muse" }, { accountId: "acct-blank", provider: "claude_duet", displayName: "  " }] },
];
const identity = (r: Row) => r.id;
const compare = (a: Row, b: Row) => a.id.localeCompare(b.id);
const params = (path: string) => new URL(path, "https://example.com").searchParams;
const tally = (key: (r: Row) => string): Record<string, number> => Object.fromEntries(ROWS.map((r) => [key(r), ROWS.filter((x) => key(x) === key(r)).length]));

let host: HTMLDivElement;
let root: Root;
let list: SessionList<Row>;

beforeAll(() => loadPages(), 60_000);
beforeEach(() => {
  localStorage.clear();
  resetSignedURLCache();
  setToken("tok-test");
  agents.sources = SOURCES;
  agents.sessions = ROWS;
  vi.mocked(api).mockReset().mockImplementation((path, init) => {
    if (path === "/auth/url-sign") return Promise.resolve(mockUrlSignResponse(init)) as ReturnType<typeof api>;
    const q = params(path as string);
    const rows = ROWS.filter((r) => !q.get("group") || q.get("group") === r.accountId);
    const counts: ListCounts = { total: rows.length, revision: "r", group: tally((r) => r.accountId), state: {}, machine: {}, project: {} };
    return Promise.resolve(q.has("counts") ? counts : { sessions: rows, remove: [], has_more: false, total: rows.length, revision: "r" }) as ReturnType<typeof api>;
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  list = new SessionList<Row>("/agents/sessions", identity, compare);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetSignedURLCache();
});

function Personal() {
  const accounts = useAccountGroups();
  return <PagedSessionList root={list} path="/agents/sessions" identity={identity} compare={compare} event="agents" personal
    label={accounts.label} accountMark={accounts.accountMark} providerOptions={accounts.providerOptions} renderRow={(r) => <span data-row={r.id}>{r.id}</span>} />;
}
async function byAccount() {
  await list.load();
  await act(async () => root.render(<Personal />));
  const tab = [...host.querySelectorAll<HTMLButtonElement>(`[aria-label="${t("paged-agents.group_by")}"] [role="radio"]`)].find((b) => b.textContent === t("paged-agents.account"))!;
  await act(async () => tab.click());
  await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
}
const sections = () => [...host.querySelectorAll<HTMLElement>("[data-session-group]")];
const heading = (section: HTMLElement) => section.querySelector<HTMLButtonElement>("button[aria-expanded]")!;
/** A heading's name (the text that carries the id as its tooltip) and the mark drawn before it. */
const named = (section: HTMLElement) => {
  const name = heading(section).querySelector<HTMLElement>("[title]")!;
  return { key: section.dataset.sessionGroup, name: name.textContent, tip: name.title, mark: heading(section).querySelector<HTMLElement>("[data-agent-mark]")?.dataset.agentMark };
};

describe("the personal list by account", () => {
  it("names each account and draws its provider's mark; the id is only the tooltip", async () => {
    await byAccount();
    const groups = sections().map(named).sort((a, b) => a.key!.localeCompare(b.key!));
    expect(groups).toEqual([
      { key: "acct-blank", name: "Claude Duet", tip: "acct-blank", mark: "claude" }, // a blank displayName: the provider's label
      { key: "acct-dots", name: "Dots · Example User", tip: "acct-dots", mark: "letter" }, // Dots is not ChatGPT's Blossom
      { key: "acct-gone", name: "Groq", tip: "acct-gone", mark: "letter" }, // not in /agents: its sessions' provider
      { key: "acct-grok", name: "Grok Bot", tip: "acct-grok", mark: "letter" }, // Grok Bot is not xAI's Grok
      { key: "acct-muse", name: "Muse", tip: "acct-muse", mark: "letter" },
    ]);
    for (const s of sections()) expect(heading(s).textContent).not.toContain(s.dataset.sessionGroup!);
  });

  it("names the accounts in the picker too, each with its mark", async () => {
    await byAccount();
    const pill = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("paged-agents.group_filter")}"]`)!;
    await act(async () => pill.click());
    const items = [...document.querySelectorAll<HTMLElement>("[role=menuitemradio]")].map((el) => el.textContent ?? "");
    expect(items.some((x) => x.includes("Dots · Example User"))).toBe(true);
    expect(items.some((x) => x.includes("Grok Bot"))).toBe(true);
    expect(items.every((x) => !/acct-/.test(x))).toBe(true);
  });

  it("falls back to the id only for an account nothing knows", async () => {
    agents.sources = [];
    agents.sessions = [];
    await byAccount();
    const groups = sections().map((s) => heading(s).textContent);
    expect(groups.some((x) => x?.includes("acct-grok"))).toBe(true);
    expect(sections().every((s) => !heading(s).querySelector("[data-agent-mark]"))).toBe(true);
  });

  it("offers the providers with sessions by display name and filters by their id", async () => {
    await byAccount();
    const pill = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("paged-agents.provider")}"]`)!;
    expect(pill.textContent).toContain(t("paged-agents.all_providers"));

    await act(async () => pill.click());
    const choices = [...document.querySelectorAll<HTMLElement>("[role=menuitemradio]")];
    expect(choices.map((x) => x.textContent)).toEqual(expect.arrayContaining([
      t("paged-agents.all_providers"), "Claude Duet", "Grok Bot", "Muse", "Groq",
    ]));
    expect(choices.every((x) => !/grok_bot|muse2api|claude_duet/.test(x.textContent ?? ""))).toBe(true);

    const grok = choices.find((x) => x.textContent?.includes("Grok Bot"))!;
    await act(async () => grok.click());
    expect(pill.textContent).toContain("Grok Bot");
    expect(vi.mocked(api).mock.calls.some(([path]) => params(path as string).get("provider") === "grok_bot")).toBe(true);
  });

  it("draws hub-proxied account and session avatars in headings and falls back to the letter mark on image error", async () => {
    agents.sources = [
      { source: "pac", enabled: true, accounts: [{ accountId: "acct-grok", provider: "grok_bot", displayName: "Grok Bot · example", hasAvatar: true, avatarVersion: "abc123" }] },
      { source: "pac", enabled: true, accounts: [{ accountId: "acct-dots", provider: "dots", displayName: "Dots · Example User" }] },
    ];
    agents.sessions = [
      { id: "s1", accountId: "acct-grok", provider: "grok_bot" },
      { id: "s2", accountId: "acct-dots", provider: "dots", kind: "main", hasAvatar: true, avatarVersion: "dot999" },
    ];
    await byAccount();
    const grokSec = sections().find((s) => s.dataset.sessionGroup === "acct-grok")!;
    const grokImg = heading(grokSec).querySelector<HTMLImageElement>("img")!;
    expect(grokImg.getAttribute("src")).toContain("/api/v1/agents/accounts/pac/acct-grok/avatar?v=abc123");

    const dotsSec = sections().find((s) => s.dataset.sessionGroup === "acct-dots")!;
    const dotsImg = heading(dotsSec).querySelector<HTMLImageElement>("img")!;
    expect(dotsImg.getAttribute("src")).toContain("/api/v1/agents/sessions/s2/avatar?v=dot999");

    // On image error, falls back cleanly to the letter mark (never xAI's Grok mark)
    await act(async () => { grokImg.dispatchEvent(new Event("error")); });
    expect(heading(grokSec).querySelector("img")).toBeNull();
    expect(heading(grokSec).querySelector<HTMLElement>("[data-agent-mark]")?.dataset.agentMark).toBe("letter");
  });
});

describe("the personal list by account reports visible rows when filtered (#42034)", () => {
  type BotRow = Row & { state: "unread" | "idle"; title: string };
  const BOT_ROWS: BotRow[] = [
    { id: "bot_research:endpoint", accountId: "acct-research", provider: "bot", state: "idle", title: "Research bot" },
    { id: "bot_travel:endpoint", accountId: "acct-travel", provider: "bot", state: "unread", title: "Travel desk" },
    { id: "bot_release:endpoint", accountId: "acct-release", provider: "bot", state: "idle", title: "Release bot" },
  ];
  const tallyOf = (rows: readonly BotRow[], key: (r: BotRow) => string): Record<string, number> => {
    const out: Record<string, number> = {};
    for (const r of rows) out[key(r)] = (out[key(r)] ?? 0) + 1;
    return out;
  };
  const matchRows = (q: URLSearchParams) => BOT_ROWS.filter((r) => {
    const group = q.get("group");
    if (group && r.accountId !== group) return false;
    const state = q.get("state");
    if (state && r.state !== state) return false;
    const provider = q.get("provider");
    if (provider && r.provider !== provider) return false;
    const term = q.get("q")?.toLowerCase();
    if (term && !`${r.title} ${r.id}`.toLowerCase().includes(term)) return false;
    return true;
  });
  const wait = async (ms = 20) => {
    for (let i = 0; i < 4; i++) await act(async () => { await new Promise((r) => setTimeout(r, ms)); });
  };

  async function mountGroupedBots(onVisibleRows: (ids: ReadonlySet<string> | null) => void) {
    agents.sources = [
      {
        source: "bots",
        enabled: true,
        accounts: [
          { accountId: "acct-research", provider: "bot", displayName: "Research" },
          { accountId: "acct-travel", provider: "bot", displayName: "Travel" },
          { accountId: "acct-release", provider: "bot", displayName: "Release" },
        ],
      },
    ];
    agents.sessions = BOT_ROWS;
    vi.mocked(api).mockReset().mockImplementation((path) => {
      const q = params(path as string);
      const rows = matchRows(q);
      const counts: ListCounts = {
        total: rows.length,
        revision: "r",
        group: tallyOf(rows, (r) => r.accountId),
        state: tallyOf(rows, (r) => r.state),
        machine: {},
        project: {},
      };
      return Promise.resolve(q.has("counts") ? counts : { sessions: rows, remove: [], has_more: false, total: rows.length, revision: "r" }) as ReturnType<typeof api>;
    });
    const botList = new SessionList<BotRow>("/agents/sessions", (r) => r.id, (a, b) => a.id.localeCompare(b.id));
    await botList.load();
    function PersonalBots() {
      const accounts = useAccountGroups();
      return <PagedSessionList root={botList} path="/agents/sessions" identity={(r) => r.id} compare={(a, b) => a.id.localeCompare(b.id)}
        event="agents" personal label={accounts.label} accountMark={accounts.accountMark} providerOptions={accounts.providerOptions}
        onVisibleRows={onVisibleRows} renderRow={(r) => <span data-row={r.id}>{r.title}</span>} />;
    }
    await act(async () => root.render(<PersonalBots />));
    const accountTab = [...host.querySelectorAll<HTMLButtonElement>(`[aria-label="${t("paged-agents.group_by")}"] [role="radio"]`)].find((b) => b.textContent === t("paged-agents.account"))!;
    await act(async () => accountTab.click());
    await wait();
  }

  it("reports the ids drawn by open account sections under search, fold/unfold, no match, and reset", async () => {
    const reported: (ReadonlySet<string> | null)[] = [];
    const latest = () => reported[reported.length - 1];
    await mountGroupedBots((ids) => reported.push(ids));
    expect(latest()).toBeNull();

    const searchInput = host.querySelector<HTMLInputElement>(`input[aria-label="${t("paged-agents.search")}"]`)!;
    const setSearch = async (value: string) => {
      await act(async () => {
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(searchInput, value);
        searchInput.dispatchEvent(new Event("input", { bubbles: true }));
      });
      await wait(90);
    };

    // Searching while browsed by account (no account picked) reports the drawn section rows, never an empty set.
    await setSearch("research");
    expect([...host.querySelectorAll<HTMLElement>("[data-row]")].map((el) => el.dataset.row)).toEqual(["bot_research:endpoint"]);
    expect(latest()).toEqual(new Set(["bot_research:endpoint"]));

    // Folding that section hides its row and removes its id; unfolding restores it.
    const researchSection = sections().find((s) => s.dataset.sessionGroup === "acct-research")!;
    await act(async () => heading(researchSection).click());
    await wait();
    expect(latest()).toEqual(new Set());
    await act(async () => heading(researchSection).click());
    await wait();
    expect(latest()).toEqual(new Set(["bot_research:endpoint"]));

    // A query with no matching accounts reports an empty set.
    await setSearch("zzz-no-match");
    expect(latest()).toEqual(new Set());

    // Clearing the search returns to unfiltered (null).
    await setSearch("");
    expect(latest()).toBeNull();
  });

  it("reports the ids drawn by open account sections under a state filter and clears back to null on All", async () => {
    const reported: (ReadonlySet<string> | null)[] = [];
    const latest = () => reported[reported.length - 1];
    await mountGroupedBots((ids) => reported.push(ids));
    expect(latest()).toBeNull();

    const stateChip = (prefix: string) =>
      [...host.querySelectorAll<HTMLButtonElement>(`[aria-label="${t("sidebar.quick_filters")}"] [role="radio"]`)]
        .find((b) => (b.getAttribute("aria-label") ?? "").startsWith(prefix))!;

    // Choosing Unread keeps Travel desk drawn under its account section and reports its id.
    await act(async () => stateChip(t("lib-state-labels.unread")).click());
    await wait();
    expect([...host.querySelectorAll<HTMLElement>("[data-row]")].map((el) => el.dataset.row)).toEqual(["bot_travel:endpoint"]);
    expect(latest()).toEqual(new Set(["bot_travel:endpoint"]));

    // Switching to Idle reports both drawn idle bots across their open account sections.
    await act(async () => stateChip(t("lib-state-labels.idle")).click());
    await wait();
    expect(new Set([...host.querySelectorAll<HTMLElement>("[data-row]")].map((el) => el.dataset.row)))
      .toEqual(new Set(["bot_research:endpoint", "bot_release:endpoint"]));
    expect(latest()).toEqual(new Set(["bot_research:endpoint", "bot_release:endpoint"]));

    // Returning to All reports null (unfiltered).
    await act(async () => stateChip(t("paged-agents.all")).click());
    await wait();
    expect(latest()).toBeNull();
  });
});
