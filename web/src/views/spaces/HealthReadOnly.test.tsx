// @vitest-environment jsdom
// Health with no module registered (the core-only case): its stored conversations, reports and memory stay readable
// in the default panel, with no writer. Registering a minimal enabled descriptor also checks the other switch state.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const hub = vi.hoisted(() => ({
  calls: [] as { path: string; method: string; json?: unknown }[],
  composer: 0,
  chatSid: undefined as string | undefined,
  chatReadOnly: undefined as boolean | undefined,
  chatAt: undefined as string | undefined,
  tracksSupported: true,
  // the hub's built-in track as it really stores it: no title or icon of its own
  bareTrack: false,
  conversations: [{ machine_id: "mac", session_id: "c1", title: "Sleep review", space: "health", updated_at: "2026-11-20T08:00:00Z" }] as { machine_id: string; session_id: string; title: string; space: string; updated_at?: string }[],
}));

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});

vi.mock("../../lib/api", async (orig) => {
  const real = await orig<typeof import("../../lib/api")>();
  const track = {
    slug: "health", kind: "health", title: "Health", icon: "heart", description: "Your health history", default_categories: ["health"], template: "health", builtin: true, archived: false, revision: 1,
    config: { schema: 1, template: "health", context: "track", default_categories: ["health"], tag_focus: [], rhythms: [], attention: { push_cap: "P0", deep_default: "quick", enter_mode: "none" }, supervision: "none", usage: [], assembly: "track", capture_target: true, channels: [], sidebar: { group: "spaces" } },
  };
  return {
    ...real,
    api: (path: string, init?: { method?: string; json?: unknown }) => {
      const method = init?.method ?? "GET";
      hub.calls.push({ path, method, json: init?.json });
      if (path === "/assistant/tracks") return Promise.resolve(hub.tracksSupported ? { tracks: [hub.bareTrack ? { ...track, title: "", icon: "" } : track] } : {});
      if (path === "/assistant?space=health") return Promise.resolve({ machine_id: "mac", conversations: hub.conversations });
      if (path === "/assistant/conversations?space=health" && method === "POST") {
        return Promise.resolve({ session: { machine_id: "mac", session_id: "c-health-new", title: "Sleep review", space: "health" } });
      }
      if (/^\/assistant\/conversations\/[^/]+\/categories$/.test(path)) {
        return Promise.resolve({ categories: ["health"], floor: ["health"], removed: [] });
      }
      if (path === "/machines/mac/health/reports") return Promise.resolve({ reports: [{ name: "annual", title: "Annual checkup", path: "/reports/annual.pdf", record_path: "/reports/annual.md", size: 1200, modified_at: "2026-11-20T08:00:00Z" }] });
      if (path === "/assistant/memory?space=health") return Promise.resolve({ files: [{ name: "MEMORY.md", content: "- [Sleep pattern](sleep.md) — nightly routine" }, { name: "sleep.md", content: "---\ndescription: nightly routine\n---\nUsually wakes at 07:00." }] });
      if (path.startsWith("/machines/mac/file?path=")) return Promise.resolve({ text: "The stored report summary." });
      if (path === "/assistant/tracks/health/space-md") return Promise.resolve({ content: "# Health", digest: "d1", state: "" });
      return Promise.resolve({});
    },
  };
});
vi.mock("../shell/chat/ChatView", () => ({ ChatView: ({ sid, readOnly, headerActions, landAt }: { sid?: string; readOnly?: boolean; headerActions?: React.ReactNode; landAt?: string }) => {
  hub.chatSid = sid;
  hub.chatReadOnly = readOnly;
  hub.chatAt = landAt;
  return <><div data-testid="writable-chat" data-sid={sid} data-readonly={readOnly}>Active chat</div>{headerActions}</>;
} }));
vi.mock("../chat/ReadOnlyChatView", () => ({ ReadOnlyChatView: ({ headerActions, landAt }: { headerActions?: React.ReactNode; landAt?: string }) => {
  hub.chatReadOnly = true;
  hub.chatAt = landAt;
  return <><div data-testid="archive-chat" data-readonly>Stored transcript</div>{headerActions}</>;
} }));
vi.mock("../shell/chat/Composer", () => ({ Composer: ({ onSend }: { onSend?: (out: { text: string; images: unknown[] }) => Promise<boolean> }) => {
  hub.composer++;
  return (
    <form
      data-testid="composer"
      onSubmit={(e) => {
        e.preventDefault();
        const text = String(new FormData(e.currentTarget).get("text") ?? "");
        void onSend?.({ text, images: [] });
      }}
    >
      <textarea name="text" data-testid="composer-input" />
      <button type="submit" data-testid="composer-send">Send</button>
    </form>
  );
} }));

import { connectModuleHub, resetModulesForTest } from "../../core/module-host";
import { forgetModuleSwitches } from "../../core/module-switch";
import { healthReadOnly, healthReadOnlyRoute } from "../../lib/health-archive";
import { routeAt, useRoute } from "../../lib/router";
import { getState, reset } from "../../lib/store";
import { resetTracksForTest } from "../../lib/tracks";
import { HealthArchiveLink } from "./HealthArchiveLink";
import { Space } from "./Space";
import { t } from "../../i18n";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const hubSubs = new Set<() => void>();
const flush = async () => {
  for (let i = 0; i < 10; i++) await act(async () => { await Promise.resolve(); });
};
const button = (text: string) => [...document.querySelectorAll("button")].find((b) => b.textContent?.includes(text))!;

function setHubHealth(on: boolean) {
  act(() => {
    Object.assign(getState(), {
      conn: "online",
      loaded: true,
      features: on ? ["modules", "module.health"] : ["modules"],
    });
    hubSubs.forEach((l) => l());
  });
}

beforeEach(() => {
  hub.calls.length = 0;
  hub.composer = 0;
  hub.chatSid = undefined;
  hub.chatReadOnly = undefined;
  hub.chatAt = undefined;
  hub.tracksSupported = true;
  hub.bareTrack = false;
  hub.conversations = [{ machine_id: "mac", session_id: "c1", title: "Sleep review", space: "health", updated_at: "2026-11-20T08:00:00Z" }];
  reset();
  resetModulesForTest();
  resetTracksForTest();
  localStorage.clear();
  forgetModuleSwitches();
  hubSubs.clear();
  connectModuleHub(() => getState(), (l) => {
    hubSubs.add(l);
    return () => { hubSubs.delete(l); };
  });
  Object.assign(getState(), { conn: "online", loaded: true, features: ["modules"] });
  history.replaceState(null, "", "/");
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  resetModulesForTest();
  resetTracksForTest();
});

describe("Health's default-panel archive", () => {
  it("reads an old conversation list, report and memory without any write entry or request, even without the tracks API", async () => {
    hub.tracksSupported = false;
    act(() => root.render(<Space slug="health" fresh onToggleSidebar={() => {}} />));
    await flush();
    expect(host.querySelector("h1")?.textContent).toBe(t("sidebar.nav_health"));
    expect(host.querySelector('[data-testid="health-readonly-note"]')?.textContent).toBe(t("spaces.health_read_only"));
    expect(host.textContent).toContain("Sleep review");
    expect(host.textContent).toContain("Annual checkup");
    expect(host.textContent).toContain("Sleep pattern");
    expect(hub.composer).toBe(0);
    expect(host.textContent).not.toContain(t("spaces.new_chat"));
    expect(host.textContent).not.toContain(t("spaces.md_edit"));
    // A built-in space has no SPACE.md, so asking for one would always 404 (server/internal/assistant/track_space.go):
    // the archive draws no card and makes no request (the 404 a core-only hub logged before, #16243).
    expect(host.querySelector('[data-testid="space-md"]')).toBeNull();
    expect(hub.calls.some((c) => c.path === "/assistant/tracks/health/space-md")).toBe(false);

    await act(async () => button("Annual checkup").click());
    await flush();
    expect(document.body.textContent).toContain("The stored report summary.");
    expect([...document.querySelectorAll("a")].some((a) => a.textContent?.includes(t("spaces.report_open")))).toBe(true);
    expect(document.body.textContent).not.toContain("Delete for good");
    await act(async () => button(t("spaces.close")).click());
    await act(async () => button("Sleep pattern").click());
    await flush();
    expect(document.body.textContent).toContain("Usually wakes at 07:00.");
    expect(hub.calls.filter((c) => c.method !== "GET")).toEqual([]);
  });

  it("names the hub's built-in track Health, not its slug, when the hub stores it without a title", async () => {
    hub.bareTrack = true;
    act(() => root.render(<Space slug="health" fresh onToggleSidebar={() => {}} />));
    await flush();
    expect(host.querySelector("h1")?.textContent).toBe(t("sidebar.nav_health"));
    expect(host.querySelector("h2")?.textContent).toBe(t("sidebar.nav_health"));
  });

  it("opens a stored conversation in read-only mode and keeps history navigation but not New or category writes", async () => {
    act(() => root.render(<Space slug="health" sid="c1" at="item-1" onToggleSidebar={() => {}} />));
    await flush();
    expect(hub.chatReadOnly).toBe(true);
    expect(hub.chatAt).toBe("item-1");
    expect(host.querySelector('[data-testid="archive-chat"]')?.textContent).toBe("Stored transcript");
    expect(host.querySelector(`button[aria-label="${t("spaces.history")}"]`)).not.toBeNull();
    expect(host.querySelector(`button[aria-label="${t("spaces.new_chat")}"]`)).toBeNull();
    expect(hub.calls.filter((c) => c.method !== "GET")).toEqual([]);
  });

  it("shows the All chats entry as view-only while module.health is off and both aliases keep ?at=", async () => {
    expect(healthReadOnlyRoute(["health", "c1"])).toEqual({ name: "track", slug: "health", sid: "c1" });
    expect(healthReadOnlyRoute(["tracks", "health"])).toEqual({ name: "track", slug: "health", fresh: true });

    await act(async () => root.render(<HealthArchiveLink />));
    await flush();
    const entry = host.querySelector('[data-testid="health-archive-entry"]');
    expect(entry?.querySelector("a")?.getAttribute("href")).toBe("/tracks/health/new");
    expect(entry?.textContent).toContain(t("chat-chatview.view_only"));
    expect(entry?.querySelector("a")?.getAttribute("title")).toBe(t("spaces.health_read_only"));
  });

  it("switches the entry and space to writable live when module.health arrives and back when it leaves", async () => {
    await act(async () => root.render(<><HealthArchiveLink /><Space slug="health" fresh onToggleSidebar={() => {}} /></>));
    await flush();
    expect(host.querySelector('[data-testid="health-archive-entry"]')?.textContent).toContain(t("chat-chatview.view_only"));
    expect(host.querySelector('[data-testid="composer"]')).toBeNull();

    setHubHealth(true);
    await flush();
    const entry = host.querySelector('[data-testid="health-archive-entry"]');
    expect(entry).not.toBeNull();
    expect(entry?.textContent).not.toContain(t("chat-chatview.view_only"));
    expect(entry?.querySelector("a")?.getAttribute("title")).toBeNull();
    expect(host.querySelector('[data-testid="composer"]')).not.toBeNull();
    expect(healthReadOnly("health")).toBe(false);
    expect(healthReadOnlyRoute(["health"])).toBeNull();
    expect(routeAt("/health")).toEqual({ name: "track", slug: "health", fresh: true });
    expect(routeAt("/health/new")).toEqual({ name: "track", slug: "health", fresh: true });
    expect(routeAt("/health/c1?at=item-1")).toEqual({ name: "track", slug: "health", sid: "c1", at: "item-1" });
    expect(routeAt("/tracks/health/c1?at=item-1")).toEqual({ name: "track", slug: "health", sid: "c1", at: "item-1" });
    expect(routeAt("/tracks/health")).toEqual({ name: "track", slug: "health", fresh: true });

    setHubHealth(false);
    await flush();
    expect(host.querySelector('[data-testid="health-archive-entry"]')?.textContent).toContain(t("chat-chatview.view_only"));
    expect(host.querySelector('[data-testid="composer"]')).toBeNull();
    expect(healthReadOnly("health")).toBe(true);
  });

  it("shows the writable entry with no history once module.health is on", async () => {
    hub.conversations = [];
    setHubHealth(true);
    await act(async () => root.render(<HealthArchiveLink />));
    await flush();
    const entry = host.querySelector('[data-testid="health-archive-entry"]');
    expect(entry).not.toBeNull();
    expect(entry?.textContent).not.toContain(t("chat-chatview.view_only"));
    expect(entry?.querySelector("a")?.getAttribute("href")).toBe("/tracks/health/new");
  });

  it("stays writable with a stale browser switch listing health while the hub serves module.health", async () => {
    localStorage.setItem("persona.modules.off", JSON.stringify(["health"]));
    forgetModuleSwitches();
    setHubHealth(true);
    expect(healthReadOnly("health")).toBe(false);
    await act(async () => root.render(<HealthArchiveLink />));
    await flush();
    expect(host.querySelector('[data-testid="health-archive-entry"]')?.textContent).not.toContain(t("chat-chatview.view_only"));
  });

  it("from /health/new with module.health advertised, shows the composer, sends the first message in the health space, and enters the conversation", async () => {
    function RoutedHealthSpace() {
      const route = useRoute();
      if (route.name !== "track") return <div data-testid="other-route">{route.name}</div>;
      return <Space key={`${route.slug}/${route.sid ?? "home"}`} slug={route.slug} sid={route.sid} fresh={route.fresh} at={route.at} onToggleSidebar={() => {}} />;
    }

    const state = getState();
    const prev = { conn: state.conn, loaded: state.loaded, features: state.features };
    Object.assign(state, { conn: "online", loaded: true, features: ["modules", "module.health"] });
    connectModuleHub(() => getState(), () => () => {});
    try {
      history.replaceState(null, "", "/health/new");
      act(() => root.render(<RoutedHealthSpace />));
      await flush();

      expect(host.querySelector('[data-testid="health-readonly-note"]')).toBeNull();
      const input = host.querySelector<HTMLTextAreaElement>('[data-testid="composer-input"]');
      const send = host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]');
      expect(input).not.toBeNull();
      expect(send).not.toBeNull();

      input!.value = "How did I sleep this week?";
      await act(async () => { send!.click(); });
      await flush();

      const post = hub.calls.find((c) => c.method === "POST" && c.path === "/assistant/conversations?space=health");
      expect(post?.json).toMatchObject({ prompt: "How did I sleep this week?", space: "health" });
      expect(location.pathname).toBe("/tracks/health/c-health-new");
      expect(host.querySelector('[data-testid="writable-chat"]')?.getAttribute("data-sid")).toBe("c-health-new");
      expect(hub.chatSid).toBe("c-health-new");
      expect(hub.chatReadOnly).toBeUndefined();
    } finally {
      Object.assign(state, prev);
    }
  });
});
