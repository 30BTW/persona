// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { resetReadiness, type Readiness, type ReadinessStep } from "../../lib/readiness";
import { getState, reset } from "../../lib/store";
import { ReadinessCard } from "./ReadinessCards";
import { HelpDialog } from "./ReadinessHelp";
import type { ReadinessGate } from "./Readiness";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const json = (v: unknown, status = 200) =>
  new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });

const claudeMissingStep: ReadinessStep = {
  id: "claude",
  state: "problem",
  code: "claude_missing",
  machine: "m1",
  launcher: "claude",
  title: "Claude Code isn't installed",
  detail: "No Agent CLI is installed on Dev Mac yet. Install Claude Code, Codex, or another supported CLI on this computer first.",
  action: { id: "install_claude" },
};

const setupReadiness: Readiness = {
  version: 1,
  mode: "setup",
  ready: false,
  next: "claude",
  machine: { id: "m1", name: "Dev Mac" },
  launcher: "claude",
  steps: [
    { id: "computer", state: "ok", machine: "m1" },
    claudeMissingStep,
    { id: "model", state: "unknown" },
    { id: "first_message", state: "unknown" },
  ],
  dismissed: false,
  checked_at: "2026-12-29T08:00:00Z",
};

function makeGate(help = vi.fn()): ReadinessGate {
  return {
    readiness: setupReadiness,
    step: claudeMissingStep,
    nudged: 0,
    help,
    confirm: vi.fn(),
    probing: false,
    probeError: "",
    dialog: null,
  };
}

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

beforeEach(async () => {
  await initI18n("en");
  Object.assign(getState(), { features: ["assistant_readiness"] });
  resetReadiness(setupReadiness);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  vi.useRealTimers();
  act(() => root.unmount());
  host.remove();
  reset();
  resetReadiness();
  vi.unstubAllGlobals();
});

describe("ReadinessCard and HelpDialog one-click Agent CLI install", () => {
  it("triggers one-click Claude Code install from ReadinessCard without exposing raw English step strings, polls status, and refreshes readiness", async () => {
    vi.useFakeTimers();
    const calls: string[] = [];
    let pollCount = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        calls.push(`${init?.method ?? "GET"} ${url}`);
        if (url === "/api/v1/machines/m1/agent-clis/claude/install") {
          return Promise.resolve(json({ cli: "claude", state: "installing", step: "downloading installer" }));
        }
        if (url.startsWith("/api/v1/machines/m1/agent-clis/install")) {
          pollCount++;
          return Promise.resolve(
            json({
              supported: ["claude", "codex", "opencode", "pi"],
              clis: [{ cli: "claude", state: "installed", version: "2.1.500", path: "/home/dev/.local/bin/claude" }],
            }),
          );
        }
        if (url === "/api/v1/assistant/readiness") {
          return Promise.resolve(
            json({
              ...setupReadiness,
              mode: "full",
              ready: true,
              next: null,
              steps: setupReadiness.steps.map((s) => ({ id: s.id, state: "ok" })),
            }),
          );
        }
        return Promise.resolve(json({ error: "not found" }, 404));
      }),
    );

    act(() => root.render(<ReadinessCard gate={makeGate()} />));
    const installBtn = host.querySelector<HTMLButtonElement>('[data-testid="readiness-auto-install-claude"]');
    expect(installBtn?.textContent).toContain("Auto-install");
    // Offers mainstream alternatives (Codex, OpenCode) directly and never renders Connect a model on claude_missing.
    expect(host.querySelector('[data-testid="readiness-auto-install-codex"]')).toBeTruthy();
    expect(host.querySelector('[data-testid="readiness-auto-install-opencode"]')).toBeTruthy();
    expect(host.textContent).not.toContain("Connect a model");

    await act(async () => {
      installBtn!.click();
    });
    await flush();
    expect(installBtn?.textContent).toContain("Installing Claude Code");
    expect(host.textContent).not.toContain("downloading installer");
    expect(host.textContent).not.toContain("installing claude");

    await act(async () => {
      await vi.advanceTimersByTimeAsync(2_100);
    });
    await flush();

    expect(pollCount).toBe(1);
    expect(host.querySelector('[data-testid="readiness-claude-installed"]')?.textContent).toContain("v2.1.500");
    expect(calls).toContain("POST /api/v1/machines/m1/agent-clis/claude/install");
    expect(calls).toContain("GET /api/v1/assistant/readiness");
  });

  it("installs Codex from ReadinessCard, switches Main chat away from uninstalled claude, and refreshes readiness", async () => {
    const calls: { method: string; url: string; body?: unknown }[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        const method = init?.method ?? "GET";
        const body = typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
        calls.push({ method, url, body });
        if (url === "/api/v1/machines/m1/agent-clis/codex/install") {
          return Promise.resolve(json({ cli: "codex", state: "installed", version: "0.120.0", path: "/home/dev/.local/bin/codex" }));
        }
        if (url === "/api/v1/machines/m1/launchers?purpose=assistant&refresh=1") {
          return Promise.resolve(json({ launchers: [{ name: "codex", agent: "codex" }] }));
        }
        if (url === "/api/v1/model-config/purposes/assistant" && method === "GET") {
          return Promise.resolve(
            json({
              purpose: {
                id: "assistant",
                revision: 2,
                override: {},
                effective: { provider: "launcher.claude" },
                provider_ids: ["launcher.claude", "launcher.codex"],
              },
            }),
          );
        }
        if (url === "/api/v1/model-config/purposes/assistant" && method === "PATCH") {
          return Promise.resolve(json({ purpose: { id: "assistant", revision: 3, effective: { provider: "launcher.codex" } } }));
        }
        if (url === "/api/v1/assistant/readiness") {
          return Promise.resolve(json({ ...setupReadiness, mode: "full", ready: true, next: null, launcher: "codex", steps: setupReadiness.steps.map((s) => ({ id: s.id, state: "ok" })) }));
        }
        return Promise.resolve(json({ error: "not found" }, 404));
      }),
    );

    act(() => root.render(<ReadinessCard gate={makeGate()} />));
    const codexBtn = host.querySelector<HTMLButtonElement>('[data-testid="readiness-auto-install-codex"]');
    expect(codexBtn).toBeTruthy();

    await act(async () => {
      codexBtn!.click();
    });
    await flush();

    expect(calls.some((c) => c.method === "POST" && c.url === "/api/v1/machines/m1/agent-clis/codex/install")).toBe(true);
    expect(calls.some((c) => c.method === "PATCH" && c.url === "/api/v1/model-config/purposes/assistant" && (c.body as { provider?: string })?.provider === "launcher.codex")).toBe(true);
    expect(calls.some((c) => c.method === "GET" && c.url === "/api/v1/assistant/readiness")).toBe(true);
    expect(host.querySelector('[data-testid="readiness-claude-installed"]')?.textContent).toContain("Codex");
  });

  it("falls back to manual help dialog when older node returns node_outdated", async () => {
    const help = vi.fn();
    vi.stubGlobal(
      "fetch",
      vi.fn(() => Promise.resolve(json({ error: "outdated", code: "node_outdated" }, 409))),
    );

    act(() => root.render(<ReadinessCard gate={makeGate(help)} />));
    const installBtn = host.querySelector<HTMLButtonElement>('[data-testid="readiness-auto-install-claude"]');
    await act(async () => {
      installBtn!.click();
    });
    await flush();

    expect(help).toHaveBeenCalledWith("install_claude");
  });

  it("shows multi-CLI selector, hides Use an API key on install_claude, keeps it on login_claude, and reveals manual command on failure", async () => {
    await initI18n("zh-Hans");
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const url = String(input);
        if (url === "/api/v1/machines/m1/agent-clis/opencode/install") {
          return Promise.resolve(json({ cli: "opencode", state: "installing", step: "installing opencode" }));
        }
        return Promise.resolve(json({ cli: "claude", state: "failed", error: "network unreachable" }));
      }),
    );
    act(() =>
      root.render(
        <HelpDialog
          topic="install_claude"
          machine="Dev Mac"
          machineId="m1"
          step={claudeMissingStep}
          onClose={() => {}}
          onAction={() => {}}
        />,
      ),
    );
    // No misleading "Use an API key" button in install_claude dialog footer.
    expect(document.body.textContent).not.toContain("改用 API Key");
    expect(document.body.querySelector('[data-testid="help-cli-option-claude"]')).toBeTruthy();
    expect(document.body.querySelector('[data-testid="help-cli-option-codex"]')).toBeTruthy();
    expect(document.body.querySelector('[data-testid="help-cli-option-opencode"]')).toBeTruthy();
    expect(document.body.querySelector('[data-testid="help-cli-option-pi"]')).toBeTruthy();

    const btn = document.body.querySelector<HTMLButtonElement>('[data-testid="help-auto-install-claude"]');
    expect(btn?.textContent).toContain("一键安装");
    expect(document.body.textContent).not.toContain("https://claude.ai/install.sh");

    await act(async () => {
      btn!.click();
    });
    await flush();

    expect(document.body.textContent).toContain("network unreachable");
    // Failure automatically reveals the manual command fallback.
    expect(document.body.textContent).toContain("curl -fsSL https://claude.ai/install.sh | bash");

    // Switching to OpenCode updates the manual command and never leaks raw English step text while installing.
    const opencodeOpt = document.body.querySelector<HTMLElement>('[data-testid="help-cli-option-opencode"]')!;
    await act(async () => {
      opencodeOpt.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true, button: 0 }));
    });
    expect(document.body.textContent).toContain("https://opencode.ai/install");
    const ocBtn = document.body.querySelector<HTMLButtonElement>('[data-testid="help-auto-install-opencode"]');
    await act(async () => {
      ocBtn!.click();
    });
    await flush();
    expect(ocBtn?.textContent).toContain("正在安装 OpenCode");
    expect(document.body.textContent).not.toContain("installing opencode");
    expect(document.body.textContent).not.toContain("starting");

    // login_claude dialog (CLI already installed, just signed out) keeps "Use an API key".
    act(() =>
      root.render(
        <HelpDialog
          topic="login_claude"
          machine="Dev Mac"
          machineId="m1"
          step={claudeMissingStep}
          onClose={() => {}}
          onAction={() => {}}
        />,
      ),
    );
    expect(document.body.textContent).toContain("改用 API Key");
  });
});
