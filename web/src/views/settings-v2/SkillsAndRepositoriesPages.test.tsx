// @vitest-environment jsdom
// Settings v2 dedicated RepositoriesPage & multi-CLI SkillsPage (#24153):
// - RepositoriesPage: preserves lazyPage boundary, renders @repository intro and expanded catalog.
// - SkillsPage: 3-card IA with 1:1 right-rail TOC, dynamic per-CLI launcher switcher calling
//   GET /api/v1/assistant/skills?machine_id=...&launcher=..., source grouping + inline detail preview,
//   error recovery, Persona shared skills (SkillsGroup), and Saved Prompts.
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { act, Suspense } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

import { initI18n } from "../../i18n";
import { loadPages } from "../../lib/lazy-page";
import { MANAGER_HEADER, setRosterDefault } from "../../lib/manager-choice";
import { resetSavedPrompts } from "../../lib/saved-prompts";
import { writeSettingsFocusMode } from "../../lib/settings/focus-mode";
import { writeSettingsScrollMode } from "../../lib/settings/scroll-mode";
import { getState, reset } from "../../lib/store";
import { SettingsV2Shell } from "./SettingsV2Shell";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let appShell: HTMLDivElement;
let root: Root;

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

const flush = async (times = 12) => {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function installMockObservers(scrollerWidth = 1052) {
  class FakeResizeObserver {
    private cb: ResizeObserverCallback;
    constructor(cb: ResizeObserverCallback) {
      this.cb = cb;
    }
    observe(target: Element) {
      Object.defineProperty(target, "clientWidth", { configurable: true, value: scrollerWidth });
      this.cb([{ contentRect: { width: scrollerWidth } } as ResizeObserverEntry], {} as ResizeObserver);
    }
    unobserve() {}
    disconnect() {}
  }

  class FakeIntersectionObserver {
    observe() {}
    unobserve() {}
    disconnect() {}
  }

  vi.stubGlobal("ResizeObserver", FakeResizeObserver);
  vi.stubGlobal("IntersectionObserver", FakeIntersectionObserver);
}

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function installHubFetch(opts?: {
  failCodex?: boolean;
  legacy404?: boolean;
  enumVisibility?: boolean;
  onAssistant?: (count: number, manager: string | null) => Promise<Response> | Response | undefined;
  onLaunchers?: (count: number, machineId: string) => Promise<Response> | Response | undefined;
  onSkills?: (launcher: string | null, machineId: string | null) => Promise<Response> | Response | undefined;
  onUsage?: (window: string | null, scene: string | null) => Promise<Response> | Response | undefined;
  onPinningPut?: (body: Record<string, unknown>) => Promise<Response> | Response | undefined;
  onVisibilityPut?: (body: Record<string, unknown>) => Promise<Response> | Response | undefined;
  onMcpPut?: (body: Record<string, unknown>) => Promise<Response> | Response | undefined;
  onCliCapabilities?: (launcher: string | null, machineId: string | null) => Promise<Response> | Response | undefined;
}) {
  const requests: { method: string; path: string; manager: string | null; body?: Record<string, unknown> }[] = [];
  let assistantCalls = 0;
  let launcherCalls = 0;

  let mcpServers = [
    {
      name: "figma-mcp",
      source: "custom",
      transport: "stdio",
      command: "npx",
      enabled: true,
      pin_mode: "default",
      env_keys: ["FIGMA_TOKEN", "LEGACY_KEY"],
      has_secrets: true,
    },
    {
      name: "ext-search",
      source: "extension",
      extension_id: "search-pack",
      transport: "stdio",
      command: "search-mcp",
      enabled: true,
      pin_mode: "default",
      env_keys: [],
      has_secrets: false,
    },
  ];

  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), "http://localhost");
      const method = (init?.method ?? "GET").toUpperCase();
      const manager = new Headers(init?.headers).get(MANAGER_HEADER);
      const parsedBody =
        typeof init?.body === "string" && init.body.trim().startsWith("{")
          ? (JSON.parse(init.body) as Record<string, unknown>)
          : undefined;
      requests.push({ method, path: url.pathname + url.search, manager, body: parsedBody });

      if (url.pathname.endsWith("/assistant/capabilities/usage")) {
        if (opts?.legacy404) return json({ error: "not found" }, 404);
        const custom = await opts?.onUsage?.(url.searchParams.get("window"), url.searchParams.get("scene"));
        if (custom) return custom;
        const sc = url.searchParams.get("scene") || "all";
        return json({
          window: url.searchParams.get("window") || "7d",
          start_day: "2026-12-04",
          end_day: "2026-12-10",
          scene: sc,
          loading_scene: sc === "all" ? "main" : sc,
          eager_context_bytes: 12288,
          recommended_budget_bytes: 16384,
          totals: {
            calls_total: 42,
            calls_direct: 30,
            calls_folded: 12,
            calls_error: 2,
            fold_rate: 12 / 42,
            error_rate: 2 / 42,
            avg_duration_ms: 185,
          },
          items: [
            {
              name: "inbox_list",
              kind: "tool",
              source: "persona",
              calls_total: 20,
              calls_direct: 20,
              calls_folded: 0,
              calls_error: 0,
              fold_rate: 0,
              error_rate: 0,
              avg_duration_ms: 110,
              last_used_at: "2026-12-10T10:00:00Z",
              schema_bytes: 2048,
              effective_state: "eager",
              default_state: "eager",
              pin_override: "default",
              sensitive_locked: false,
              recommendation: "none",
              description: "List inbox threads for the assistant.",
              ...(opts?.enumVisibility ? { visibility: "allowed" } : { visibility_disabled: false }),
            },
            {
              name: "calendar_search",
              kind: "tool",
              source: "extension",
              calls_total: 14,
              calls_direct: 2,
              calls_folded: 12,
              calls_error: 1,
              fold_rate: 12 / 14,
              error_rate: 1 / 14,
              avg_duration_ms: 260,
              last_used_at: "2026-12-10T09:30:00Z",
              schema_bytes: 1536,
              effective_state: "folded",
              default_state: "folded",
              pin_override: "default",
              sensitive_locked: false,
              recommendation: "pin",
              description: "Search upcoming calendar events.",
              ...(opts?.enumVisibility ? { visibility: "allowed" } : { visibility_disabled: false }),
            },
            {
              name: "mail_delete_all",
              kind: "tool",
              source: "persona",
              calls_total: 1,
              calls_direct: 0,
              calls_folded: 1,
              calls_error: 0,
              fold_rate: 1,
              error_rate: 0,
              avg_duration_ms: 90,
              schema_bytes: 1024,
              effective_state: "folded",
              default_state: "folded",
              pin_override: "default",
              sensitive_locked: true,
              recommendation: "none",
              description: "High-sensitivity destructive mail action.",
              ...(opts?.enumVisibility ? { visibility: "allowed" } : { visibility_disabled: false }),
            },
            {
              name: "space_only_tool",
              kind: "tool",
              source: "persona",
              calls_total: 0,
              calls_direct: 0,
              calls_folded: 0,
              calls_error: 0,
              fold_rate: 0,
              error_rate: 0,
              avg_duration_ms: 0,
              schema_bytes: 512,
              effective_state: "excluded",
              default_state: "excluded",
              pin_override: "default",
              sensitive_locked: false,
              recommendation: "none",
              ...(opts?.enumVisibility ? { visibility: "allowed" } : { visibility_disabled: false }),
            },
            {
              name: "manual_pinned_tool",
              kind: "tool",
              source: "persona",
              calls_total: 7,
              calls_direct: 7,
              calls_folded: 0,
              calls_error: 0,
              fold_rate: 0,
              error_rate: 0,
              avg_duration_ms: 80,
              schema_bytes: 768,
              effective_state: "eager",
              default_state: "folded",
              pin_override: "pinned",
              sensitive_locked: false,
              recommendation: "none",
              description: "Manually pinned tool that defaults to on demand.",
              ...(opts?.enumVisibility ? { visibility: "allowed" } : { visibility_disabled: false }),
            },
            {
              name: "figma-mcp",
              kind: "mcp_server",
              source: "external_mcp",
              calls_total: 9,
              calls_direct: 9,
              calls_folded: 0,
              calls_error: 0,
              fold_rate: 0,
              error_rate: 0,
              avg_duration_ms: 320,
              schema_bytes: 0,
              effective_state: "excluded",
              default_state: "excluded",
              pin_override: "default",
              sensitive_locked: false,
              recommendation: "none",
            },
            {
              name: "persona-builtin",
              kind: "skill",
              source: "skill",
              calls_total: 6,
              calls_direct: 6,
              calls_folded: 0,
              calls_error: 0,
              fold_rate: 0,
              error_rate: 0,
              avg_duration_ms: 0,
              schema_bytes: 0,
              effective_state: "excluded",
              default_state: "excluded",
              pin_override: "default",
              sensitive_locked: false,
              recommendation: "none",
            },
            {
              name: "Bash",
              kind: "cli_tool",
              source: "cli",
              calls_total: 18,
              calls_direct: 18,
              calls_folded: 0,
              calls_error: 0,
              fold_rate: 0,
              error_rate: 0,
              avg_duration_ms: 0,
              schema_bytes: 0,
              effective_state: "excluded",
              default_state: "excluded",
              pin_override: "default",
              sensitive_locked: false,
              recommendation: "none",
            },
          ],
        });
      }
      if (url.pathname.endsWith("/assistant/capabilities/pinning")) {
        if (opts?.legacy404) return json({ error: "not found" }, 404);
        if (method === "PUT") {
          const custom = await opts?.onPinningPut?.(parsedBody ?? {});
          if (custom) return custom;
          if (parsedBody?.reset_all) return json({ overrides: [] });
          return json({
            overrides: [{ kind: "tool", name: "manual_pinned_tool", scene: "*", mode: "pinned" }],
          });
        }
        return json({
          overrides: [{ kind: "tool", name: "manual_pinned_tool", scene: "*", mode: "pinned" }],
        });
      }
      if (url.pathname.endsWith("/assistant/tool-visibility")) {
        if (method === "PUT") {
          const custom = await opts?.onVisibilityPut?.(parsedBody ?? {});
          if (custom) return custom;
          return json(parsedBody ?? { tool_visibility: {} });
        }
        return json({ tool_visibility: { roles: {} } });
      }
      if (url.pathname.endsWith("/assistant/capabilities/mcp-servers")) {
        if (opts?.legacy404) return json({ error: "not found" }, 404);
        if (method === "PUT") {
          const custom = await opts?.onMcpPut?.(parsedBody ?? {});
          if (custom) return custom;
          if (parsedBody?.delete) {
            mcpServers = mcpServers.filter((s) => s.name !== parsedBody.name);
          } else {
            mcpServers = mcpServers.map((s) =>
              s.name === parsedBody?.name
                ? {
                    ...s,
                    enabled:
                      parsedBody.enabled === "enabled"
                        ? true
                        : parsedBody.enabled === "disabled"
                          ? false
                          : s.enabled,
                    pin_mode: (parsedBody.pin_mode as string | undefined) || s.pin_mode,
                  }
                : s,
            );
          }
          return json({ mcp_servers: mcpServers, extensions_available: true });
        }
        return json({ mcp_servers: mcpServers, extensions_available: true });
      }
      if (url.pathname.endsWith("/assistant/cli-capabilities")) {
        if (opts?.legacy404) return json({ error: "not found" }, 404);
        const launcher = url.searchParams.get("launcher");
        const machineId = url.searchParams.get("machine_id");
        const custom = await opts?.onCliCapabilities?.(launcher, machineId);
        if (custom) return custom;
        return json({
          launcher: launcher || "agy",
          engine: launcher || "agy",
          status: launcher === "codex" ? "partial" : "ready",
          status_text: launcher === "codex" ? "Some local config files could not be parsed." : undefined,
          tools: [
            { name: "Bash", category: "execution", description: "Run shell commands." },
            { name: "Read", category: "files", description: "Read local files." },
          ],
          mcp_servers: [
            {
              name: "local-postgres",
              transport: "stdio",
              command: "postgres-mcp",
              source_path: "~/.claude.json",
              env_keys: ["PG_URL"],
              enabled: true,
            },
          ],
          config_files: [
            { path: "~/.claude.json", status: "read" },
            { path: ".mcp.json", status: "missing" },
          ],
          pinned_skill_summaries: {
            bytes: 3072,
            limit_bytes: 8192,
            item_limit_bytes: 2048,
            items: [{ name: "persona-builtin", bytes: 2048, status: "truncated" }],
          },
        });
      }

      if (url.pathname.endsWith("/assistant")) {
        assistantCalls++;
        const custom = await opts?.onAssistant?.(assistantCalls, manager);
        if (custom) return custom;
        return json({
          manager: manager ?? "assistant",
          machine_id: "mac-studio",
          launcher: "agy",
          cwd: "/workspace/persona",
        });
      }
      const launcherMatch = url.pathname.match(/\/machines\/([^/]+)\/launchers/);
      if (launcherMatch) {
        launcherCalls++;
        const custom = await opts?.onLaunchers?.(launcherCalls, decodeURIComponent(launcherMatch[1]));
        if (custom) return custom;
        return json({
          default: { provider: "launcher.agy" },
          launchers: [
            { name: "agy", agent: "agy", assistant: true, display_name: "Antigravity" },
            { name: "claude", agent: "claude", source: "builtin" },
            { name: "codex", agent: "codex", source: "builtin" },
          ],
        });
      }
      if (url.pathname.endsWith("/assistant/skills")) {
        const launcher = url.searchParams.get("launcher");
        const machineId = url.searchParams.get("machine_id");
        const custom = await opts?.onSkills?.(launcher, machineId);
        if (custom) return custom;
        if (launcher === "agy") {
          return json({
            catalog_version: 1,
            complete: false,
            skills: [
              { id: "s1", name: "frontend-motion", description: "UI and motion polish on web/iOS/Android.", source: "project · ." },
              { id: "s2", name: "daily-brief", description: "Prepare daily briefing notes.", source: "user" },
              { id: "s3", name: "antigravity-guide", description: "Built-in Antigravity CLI reference.", source: "builtin" },
            ],
          });
        }
        if (launcher === "claude") {
          return json({
            catalog_version: 1,
            complete: false,
            skills: [
              { id: "c1", name: "review-pr", description: "Review pull requests thoroughly.", source: "user" },
            ],
          });
        }
        if (launcher === "codex") {
          if (opts?.failCodex) {
            return json({ error: "codex runtime offline" }, 503);
          }
          return json({
            catalog_version: 1,
            complete: true,
            skills: [
              { id: "x1", name: "codex-refactor", description: "Structured refactor workflow.", source: "user · ~/.codex/skills" },
            ],
          });
        }
        return json({ catalog_version: 1, complete: true, skills: [] });
      }
      if (url.pathname.endsWith("/skills")) {
        return json({
          machine: "Mac Studio",
          skills: [
            { name: "persona-builtin", description: "Persona shared builtin skill", source: "builtin" },
          ],
        });
      }
      if (url.pathname.endsWith("/saved-prompts") || url.pathname.endsWith("/assistant/saved-prompts")) {
        return json({
          prompts: [
            { id: "p1", name: "review", text: "Review this change for edge cases." },
          ],
        });
      }
      if (url.pathname.endsWith("/assistant/repositories")) {
        return json({
          manager: manager ?? "assistant",
          catalog_revision: 1,
          supports_repository_references: true,
          repositories: [
            {
              id: "repo_1",
              provider: "github",
              instance_url: "https://github.com",
              path: "nwverse/persona",
              canonical_url: "https://github.com/nwverse/persona",
              name: "Persona",
              aliases: ["core"],
              verification_status: "verified",
              verified_at: "2026-12-01T09:00:00Z",
            },
          ],
        });
      }
      if (url.pathname.endsWith("/assistant/repositories/providers")) {
        return json({
          manager: manager ?? "assistant",
          providers: [{ id: "github", name: "GitHub", builtin: true, hosts: ["github.com"], state: "available" }],
        });
      }
      if (url.pathname.endsWith("/assistant/repositories/mirrors/defaults")) {
        return json({
          manager: manager ?? "assistant",
          policy: { mode: "auto_sync", sync_interval_minutes: 30 },
        });
      }
      if (url.pathname.endsWith("/assistant/repositories/mirrors")) {
        return json({
          manager: manager ?? "assistant",
          mirrors: [],
        });
      }
      return json({});
    }),
  );

  return { requests };
}

beforeAll(async () => {
  await loadPages();
});

beforeEach(async () => {
  localStorage.clear();
  writeSettingsScrollMode(false);
  writeSettingsFocusMode(false);
  resetSavedPrompts();
  reset();
  setRosterDefault("assistant");
  Object.assign(getState(), {
    loaded: true,
    machines: [{ id: "mac-studio", name: "Mac Studio", online: true }],
    assistant: { manager: "assistant", machine_id: "mac-studio", settings_v2: true },
  });
  await initI18n("en");
  installMockObservers(1052);

  appShell = document.createElement("div");
  appShell.setAttribute("data-app-shell", "");
  host = document.createElement("div");
  appShell.append(host);
  document.body.append(appShell);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  appShell.remove();
  reset();
  resetSavedPrompts();
  localStorage.clear();
  writeSettingsScrollMode(false);
  writeSettingsFocusMode(false);
  history.replaceState(null, "", "/settings");
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

describe("Settings v2 RepositoriesPage", () => {
  it("keeps Repositories behind a lazyPage boundary", () => {
    const source = readFileSync(join(__dirname, "RepositoriesPage.tsx"), "utf8");
    expect(source).toContain('lazyPage(() => import("../settings/Repositories").then((m) => m.Repositories))');
    expect(source).not.toMatch(/^import\s+(?!type\b)[^;]*from\s+["']\.\.\/settings\/Repositories["']/m);
  });

  it("renders intro guidance and expanded repository catalog under Capabilities › Repositories", async () => {
    installHubFetch();
    history.replaceState(null, "", "/settings?tab=repositories");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await act(async () => vi.dynamicImportSettled());
    await flush();

    expect(host.querySelector("[data-settings-page-title]")?.textContent).toBe("Repositories");
    expect(host.querySelector("[data-sv2-repositories-page]")).not.toBeNull();
    expect(host.querySelector('[data-settings-group="repositories-intro"]')?.textContent).toContain("@repository");
    expect(host.querySelector('[data-settings-group="repository-mirror-defaults"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="repositories"]')).not.toBeNull();
    expect(host.querySelector('[data-repository="repo_1"]')).not.toBeNull();
    expect(host.querySelector('[data-repo-mirrors-toggle="repo_1"]')).not.toBeNull();
  });
});

describe("Settings v2 SkillsPage", () => {
  it("renders 5 attention-ordered cards with 1:1 TOC, switches CLI engines against /assistant/skills, and expands skill details", async () => {
    const { requests } = installHubFetch();
    history.replaceState(null, "", "/settings?tab=skills");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    expect(host.querySelector("[data-settings-page-title]")?.textContent).toBe("Skills & Tools");
    expect(host.querySelector("[data-sv2-skills-page]")).not.toBeNull();

    // 5 attention-ordered cards with 1:1 right-rail TOC
    const rail = host.querySelector('[data-settings-toc="rail"]');
    expect(rail).not.toBeNull();
    const tocItems = [...rail!.querySelectorAll("button")].map((b) => b.textContent);
    expect(tocItems).toEqual([
      "Context Budget",
      "Tools & MCP",
      "Persona Shared Skills",
      "Saved Prompts",
      "Active CLI Capabilities",
    ]);

    // DOM section order matches attention priority (budget -> tools/mcp -> shared skills -> saved prompts -> cli)
    const anchors = [...host.querySelectorAll<HTMLElement>("[data-settings-group]")].map(
      (el) => el.dataset.settingsGroup,
    );
    expect(anchors).toEqual(["context-budget", "tools-mcp", "skills", "saved-prompts", "cli-skills"]);

    // Default launcher (agy) selected and fetched via /assistant/skills?machine_id=mac-studio&launcher=agy
    const tabs = [...host.querySelectorAll<HTMLButtonElement>("[data-testid^=\"skills-cli-tab-\"]")];
    expect(tabs.map((b) => b.dataset.tab)).toEqual(["agy", "claude", "codex"]);
    expect(tabs[0].getAttribute("aria-selected")).toBe("true");
    expect(requests).toContainEqual(
      expect.objectContaining({
        method: "GET",
        path: "/api/v1/assistant/skills?machine_id=mac-studio&launcher=agy",
        manager: "assistant",
      }),
    );

    // Grouped by source: workspace, user, builtin
    expect(host.querySelector('[data-skills-source-group="workspace"]')).not.toBeNull();
    expect(host.querySelector('[data-skills-source-group="user"]')).not.toBeNull();
    expect(host.querySelector('[data-skills-source-group="builtin"]')).not.toBeNull();

    // Clicking a skill toggles read-only detail panel with description, source, engine, and path/location
    const skillBtn = host.querySelector<HTMLButtonElement>('[data-cli-skill="frontend-motion"]')!;
    expect(skillBtn.getAttribute("aria-expanded")).toBe("false");
    await act(async () => skillBtn.click());
    await flush();

    expect(skillBtn.getAttribute("aria-expanded")).toBe("true");
    const detail = host.querySelector('[data-cli-skill-detail="frontend-motion"]');
    expect(detail).not.toBeNull();
    expect(detail?.textContent).toContain("UI and motion polish on web/iOS/Android.");
    expect(detail?.textContent).toContain("project · .");
    expect(detail?.textContent).toContain("/workspace/persona");
    expect(detail?.textContent).toContain("@frontend-motion");

    // Switching to Codex queries /assistant/skills?machine_id=mac-studio&launcher=codex
    const codexTab = host.querySelector<HTMLButtonElement>('[data-testid="skills-cli-tab-codex"]')!;
    await act(async () => codexTab.click());
    await flush();

    expect(codexTab.getAttribute("aria-selected")).toBe("true");
    expect(requests).toContainEqual(
      expect.objectContaining({
        method: "GET",
        path: "/api/v1/assistant/skills?machine_id=mac-studio&launcher=codex",
        manager: "assistant",
      }),
    );
    expect(host.querySelector('[data-cli-skill="codex-refactor"]')).not.toBeNull();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-cli-skill="codex-refactor"]')!.click());
    await flush();
    expect(host.querySelector('[data-cli-skill-detail="codex-refactor"]')?.textContent).toContain("~/.codex/skills");

    // ArrowLeft keyboard navigation switches Codex -> Claude Code
    await act(async () => {
      codexTab.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowLeft", bubbles: true }));
    });
    await flush();
    expect(host.querySelector('[data-testid="skills-cli-tab-claude"]')?.getAttribute("aria-selected")).toBe("true");
    expect(host.querySelector('[data-cli-skill="review-pr"]')).not.toBeNull();

    // Card 2 (Persona Shared Skills) & Card 3 (Saved Prompts) render cleanly
    expect(host.querySelector('[data-settings-group="skills"]')?.textContent).toContain("persona-builtin");
    expect(host.querySelector('[data-settings-group="saved-prompts"]')?.textContent).toContain("/review");
  });

  it("shows recoverable retry state when a CLI engine fails to return its skill catalog", async () => {
    installHubFetch({ failCodex: true });
    history.replaceState(null, "", "/settings?tab=skills");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="skills-cli-tab-codex"]')!.click());
    await flush();

    const panel = host.querySelector('[data-skills-cli-panel="codex"]')!;
    expect(panel.textContent).toContain("codex runtime offline");
    expect(panel.querySelector('[data-cli-subpanel="skills"] button')?.textContent).toContain("Try again");
  });

  it("clears stale skill count and partial footer from the previous engine while switching tabs", async () => {
    const codexFetch = deferred<Response>();
    installHubFetch({
      onSkills: (launcher) => (launcher === "codex" ? codexFetch.promise : undefined),
    });
    history.replaceState(null, "", "/settings?tab=skills");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    const group = host.querySelector('[data-settings-group="cli-skills"]')!;
    expect(group.textContent).toContain("3");
    expect(group.textContent).toContain("Showing local skill directories discovered by this CLI");

    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="skills-cli-tab-codex"]')!.click());
    await flush();

    expect(group.querySelector('[role="status"]')).not.toBeNull();
    expect(group.textContent).not.toContain("Showing local skill directories discovered by this CLI");
    const heading = group.querySelector("h2, [data-settings-group-title]") ?? group;
    expect(heading.textContent).not.toMatch(/\b3\b/);

    codexFetch.resolve(
      json({
        catalog_version: 1,
        complete: true,
        skills: [{ id: "x1", name: "codex-refactor", description: "Structured refactor workflow.", source: "user" }],
      }),
    );
    await flush();

    expect(host.querySelector('[data-cli-skill="codex-refactor"]')).not.toBeNull();
  });

  it("shows loading instead of an empty-skills flash while machine launchers are still loading", async () => {
    const launchersFetch = deferred<Response>();
    installHubFetch({
      onLaunchers: () => launchersFetch.promise,
    });
    history.replaceState(null, "", "/settings?tab=skills");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    const group = host.querySelector('[data-settings-group="cli-skills"]')!;
    expect(group.querySelector('[role="status"]')).not.toBeNull();
    expect(group.textContent).not.toContain("No local skills discovered");

    launchersFetch.resolve(
      json({
        default: { provider: "launcher.agy" },
        launchers: [{ name: "agy", agent: "agy", assistant: true, display_name: "Antigravity" }],
      }),
    );
    await flush();

    expect(host.querySelector('[data-cli-skill="frontend-motion"]')).not.toBeNull();
  });

  it("does not show a fallback Claude tab bar on /assistant error and renders loading while retrying", async () => {
    const retryFetch = deferred<Response>();
    installHubFetch({
      onAssistant: (count) => {
        if (count === 1) return json({ error: "assistant unavailable" }, 503);
        return retryFetch.promise;
      },
    });
    history.replaceState(null, "", "/settings?tab=skills");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    const group = host.querySelector('[data-settings-group="cli-skills"]')!;
    expect(group.textContent).toContain("assistant unavailable");
    expect(group.querySelectorAll('[data-testid^="skills-cli-tab-"]')).toHaveLength(0);

    const retryBtn = [...group.querySelectorAll("button")].find((b) => b.textContent?.includes("Try again"))!;
    await act(async () => retryBtn.click());
    await flush();

    expect(group.querySelector('[role="status"]')).not.toBeNull();
    expect(group.textContent).not.toContain("No computer is assigned");

    retryFetch.resolve(
      json({
        manager: "assistant",
        machine_id: "mac-studio",
        launcher: "agy",
        cwd: "/workspace/persona",
      }),
    );
    await flush();

    expect(host.querySelector('[data-cli-skill="frontend-motion"]')).not.toBeNull();
  });

  it("reloads assistant info when retrying an offline machine", async () => {
    Object.assign(getState(), {
      loaded: true,
      machines: [
        { id: "mac-studio", name: "Mac Studio", online: false },
        { id: "mac-mini", name: "Mac Mini", online: true },
      ],
    });
    const { requests } = installHubFetch({
      onAssistant: (count, manager) =>
        json({
          manager: manager ?? "assistant",
          machine_id: count === 1 ? "mac-studio" : "mac-mini",
          launcher: "agy",
          cwd: "/workspace/persona",
        }),
    });
    history.replaceState(null, "", "/settings?tab=skills");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    const group = host.querySelector('[data-settings-group="cli-skills"]')!;
    expect(group.textContent).toContain("Mac Studio is offline");

    const retryBtn = [...group.querySelectorAll("button")].find((b) => b.textContent?.includes("Try again"))!;
    await act(async () => retryBtn.click());
    await flush();

    expect(requests.filter((r) => r.path.endsWith("/assistant"))).toHaveLength(2);
    expect(requests).toContainEqual(
      expect.objectContaining({
        method: "GET",
        path: "/api/v1/assistant/skills?machine_id=mac-mini&launcher=agy",
      }),
    );
    expect(host.querySelector('[data-cli-skill="frontend-motion"]')).not.toBeNull();
  });

  it("rediscovers launchers when clicking Refresh after a transient launcher-list failure", async () => {
    installHubFetch({
      onLaunchers: (count) => {
        if (count === 1) return json({ error: "launcher discovery timed out" }, 503);
        return undefined;
      },
    });
    history.replaceState(null, "", "/settings?tab=skills");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    const group = host.querySelector('[data-settings-group="cli-skills"]')!;
    expect([...group.querySelectorAll<HTMLButtonElement>('[data-testid^="skills-cli-tab-"]')].map((b) => b.dataset.tab)).toEqual(["agy"]);

    const refreshBtn = [...group.querySelectorAll("button")].find((b) => b.textContent?.includes("Refresh"))!;
    await act(async () => refreshBtn.click());
    await flush();

    expect([...group.querySelectorAll<HTMLButtonElement>('[data-testid^="skills-cli-tab-"]')].map((b) => b.dataset.tab)).toEqual([
      "agy",
      "claude",
      "codex",
    ]);
  });

  it.each([false, true])("distinguishes loading policy and preserves visibility controls (enum=%s)", async (enumVisibility) => {
    const { requests } = installHubFetch({ enumVisibility });
    history.replaceState(null, "", "/settings?tab=skills");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    // Default states are clearly distinguished
    expect(host.querySelector('[data-cap-state-badge="inbox_list"]')?.textContent).toBe("Default · Always loaded");
    expect(host.querySelector('[data-cap-state-badge="calendar_search"]')?.textContent).toBe("Default · On demand");
    expect(host.querySelector('[data-cap-state-badge="space_only_tool"]')?.textContent).toBe("Default · Scene excluded");

    // Manual override keeps system default reference visible
    expect(host.querySelector('[data-cap-state-badge="manual_pinned_tool"]')?.textContent).toBe("Manual · Always loaded");
    expect(host.querySelector('[data-cap-default-ref="manual_pinned_tool"]')?.textContent).toContain("On demand");

    // S2 sensitive_locked tool disables the Always button and displays lock explanation
    const sensitivePinBtn = host.querySelector<HTMLButtonElement>('[data-cap-pin-opt="mail_delete_all:pinned"]')!;
    expect(sensitivePinBtn.disabled).toBe(true);
    expect(host.querySelector('[data-cap-sensitive-note="mail_delete_all"]')?.textContent).toContain(
      "High-sensitivity tool",
    );

    // Expanding a tool shows description & last used metadata
    const expandBtn = host.querySelector<HTMLButtonElement>('[data-cap-tool-expand="calendar_search"]')!;
    await act(async () => expandBtn.click());
    await flush();
    expect(host.querySelector('[data-cap-tool-detail="calendar_search"]')?.textContent).toContain(
      "Search upcoming calendar events.",
    );

    // Clicking Always on calendar_search sends PUT /assistant/capabilities/pinning
    const pinCalendarBtn = host.querySelector<HTMLButtonElement>('[data-cap-pin-opt="calendar_search:pinned"]')!;
    await act(async () => pinCalendarBtn.click());
    await flush();
    expect(requests).toContainEqual(
      expect.objectContaining({
        method: "PUT",
        path: "/api/v1/assistant/capabilities/pinning",
        body: { kind: "tool", name: "calendar_search", mode: "pinned" },
      }),
    );

    // Switching scene to "space" and toggling inbox_list updates role "ordinary" via /assistant/tool-visibility
    const sceneSelect = host.querySelector<HTMLSelectElement>("[data-cap-scene-select]")!;
    await act(async () => {
      sceneSelect.value = "space";
      sceneSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(requests).toContainEqual(
      expect.objectContaining({
        method: "GET",
        path: "/api/v1/assistant/capabilities/usage?window=7d&scene=space",
      }),
    );

    const inboxRow = host.querySelector('[data-cap-tool-row="inbox_list"]')!;
    const visSwitch = inboxRow.querySelector<HTMLButtonElement>('button[role="switch"]')!;
    await act(async () => visSwitch.click());
    await flush();
    expect(requests).toContainEqual(
      expect.objectContaining({
        method: "PUT",
        path: "/api/v1/assistant/tool-visibility",
        body: { tool_visibility: { roles: { ordinary: { denylist: ["inbox_list"] } } } },
      }),
    );

    // Reset defaults requires inline confirmation and sends { reset_all: true }
    const resetTrigger = host.querySelector<HTMLButtonElement>('[data-testid="cap-reset-defaults"]')!;
    await act(async () => resetTrigger.click());
    await flush();
    const confirmBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent === "Reset all",
    )!;
    await act(async () => confirmBtn.click());
    await flush();
    expect(requests).toContainEqual(
      expect.objectContaining({
        method: "PUT",
        path: "/api/v1/assistant/capabilities/pinning",
        body: { reset_all: true },
      }),
    );
  });

  it.each([
    { visibility: "disabled", visibility_disabled: false },
    { visibility_disabled: true },
  ])("filters and renders disabled tools across hub versions: %j", async (visibility) => {
    installHubFetch({ onUsage: () => json({
      window: "7d", scene: "main", loading_scene: "main", totals: {},
      items: [
        { name: "blocked_tool", kind: "tool", source: "builtin", default_state: "folded",
          effective_state: "excluded", pin_override: "default", recommendation: "none", ...visibility },
        { name: "allowed_tool", kind: "tool", source: "builtin", default_state: "eager",
          effective_state: "eager", pin_override: "default", recommendation: "none", visibility: "allowed" },
      ],
    }) });
    history.replaceState(null, "", "/settings?tab=skills");
    await act(async () => {
      root.render(<Suspense fallback={null}><SettingsV2Shell onToggleSidebar={() => {}} /></Suspense>);
    });
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-cap-filter="disabled"]')!.click());
    await flush();
    expect(host.textContent).toContain("blocked_tool");
    expect(host.textContent).not.toContain("allowed_tool");
    const row = host.querySelector<HTMLElement>('[data-cap-tool-row="blocked_tool"]')!;
    expect(row.getAttribute("data-disabled")).toBe("true");
    await act(async () => row.querySelector<HTMLButtonElement>('[data-cap-tool-expand="blocked_tool"]')!.click());
    await flush();
    expect(row.querySelector('[role="switch"]')?.getAttribute("aria-checked")).toBe("false");
  });

  it("manages external MCP with closed enabled/disabled enum, null secret deletion, and extension pin-only updates", async () => {
    const { requests } = installHubFetch();
    history.replaceState(null, "", "/settings?tab=skills");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    // Switch to External MCP tab
    const mcpTab = host.querySelector<HTMLButtonElement>('[data-testid="cap-tab-mcp"]')!;
    await act(async () => mcpTab.click());
    await flush();

    expect(host.querySelector('[data-cap-mcp-row="figma-mcp"]')).not.toBeNull();
    expect(host.querySelector('[data-mcp-has-secrets="figma-mcp"]')?.textContent).toContain("Secrets saved");
    expect(host.querySelector('[data-cap-mcp-row="ext-search"]')).not.toBeNull();

    // Custom MCP enable/disable switch sends closed string enum "disabled" (never boolean)
    const figmaRow = host.querySelector('[data-cap-mcp-row="figma-mcp"]')!;
    const figmaSwitch = figmaRow.querySelector<HTMLButtonElement>('button[role="switch"]')!;
    await act(async () => figmaSwitch.click());
    await flush();
    expect(requests).toContainEqual(
      expect.objectContaining({
        method: "PUT",
        path: "/api/v1/assistant/capabilities/mcp-servers",
        body: { name: "figma-mcp", source: "custom", enabled: "disabled" },
      }),
    );

    // Extension MCP only exposes pin mode (no switch/edit/delete) and carries extension_id
    const extRow = host.querySelector('[data-cap-mcp-row="ext-search"]')!;
    expect(extRow.querySelector('button[role="switch"]')).toBeNull();
    const extPinBtn = extRow.querySelector<HTMLButtonElement>('[data-cap-pin-opt="ext-search:folded"]')!;
    await act(async () => extPinBtn.click());
    await flush();
    expect(requests).toContainEqual(
      expect.objectContaining({
        method: "PUT",
        path: "/api/v1/assistant/capabilities/mcp-servers",
        body: { name: "ext-search", source: "extension", extension_id: "search-pack", pin_mode: "folded" },
      }),
    );

    // Edit custom MCP: delete one existing env key -> sends null for that key without echoing other secret
    const editBtn = host.querySelector<HTMLButtonElement>('[data-testid="cap-mcp-edit-figma-mcp"]')!;
    await act(async () => editBtn.click());
    await flush();
    const removeKeyBtn = document.body.querySelector<HTMLButtonElement>('[data-testid="cap-mcp-env-remove-LEGACY_KEY"]')!;
    await act(async () => removeKeyBtn.click());
    const saveBtn = document.body.querySelector<HTMLButtonElement>('[data-testid="cap-mcp-dialog-save"]')!;
    await act(async () => saveBtn.click());
    await flush();
    expect(requests).toContainEqual(
      expect.objectContaining({
        method: "PUT",
        path: "/api/v1/assistant/capabilities/mcp-servers",
        body: expect.objectContaining({
          name: "figma-mcp",
          source: "custom",
          env: { LEGACY_KEY: null },
        }),
      }),
    );
  });

  it("renders shared skill pinned summaries and CLI 3 sub-views (Skills / Built-in Tools / Local MCP) with search", async () => {
    installHubFetch();
    history.replaceState(null, "", "/settings?tab=skills");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    // Persona Shared Skills shows pinned skill summaries budget + truncated badge
    expect(host.querySelector("[data-pinned-skill-bytes]")?.textContent).toContain("3.0 KB");
    expect(host.querySelector("[data-pinned-skill-bytes]")?.textContent).toContain("8.0 KB");
    expect(host.querySelector('[data-shared-skill-summary-status="persona-builtin"]')?.textContent).toBe("Truncated");
    expect(host.querySelector('[data-shared-skill-state="persona-builtin"]')?.textContent).toBe("Default · On demand");

    // CLI Built-in Tools sub-view shows tool description and cli_tool call count
    const cliToolsTab = host.querySelector<HTMLButtonElement>('[data-testid="cli-subtab-tools"]')!;
    await act(async () => cliToolsTab.click());
    await flush();
    expect(host.querySelector('[data-cli-builtin-tool="Bash"]')?.textContent).toContain("Run shell commands.");
    expect(host.querySelector('[data-cli-tool-calls="Bash"]')?.textContent).toContain("18");

    // CLI Local MCP sub-view shows read-only local MCP server and redacted config files
    const cliMcpTab = host.querySelector<HTMLButtonElement>('[data-testid="cli-subtab-mcp"]')!;
    await act(async () => cliMcpTab.click());
    await flush();
    expect(host.querySelector('[data-cli-local-mcp="local-postgres"]')?.textContent).toContain("postgres-mcp");
    expect(host.querySelector('[data-cli-config-file="~/.claude.json"]')?.textContent).toContain("Read");
    expect(host.querySelector('[data-cli-config-file=".mcp.json"]')?.textContent).toContain("Missing");
  });

  it("gracefully degrades on older hubs returning 404 for new capability endpoints without blocking shared skills or CLI skills", async () => {
    installHubFetch({ legacy404: true });
    history.replaceState(null, "", "/settings?tab=skills");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    expect(host.querySelector('[data-settings-group="context-budget"]')?.textContent).toContain(
      "does not support capability usage analytics",
    );
    // Shared skills, Saved prompts, and CLI skills still work seamlessly
    expect(host.querySelector('[data-settings-group="skills"]')?.textContent).toContain("persona-builtin");
    expect(host.querySelector('[data-settings-group="saved-prompts"]')?.textContent).toContain("/review");
    expect(host.querySelector('[data-cli-skill="frontend-motion"]')).not.toBeNull();
  });
});
