import { afterEach, describe, expect, it, vi } from "vitest";
import {
  AGENT_CLI_CATALOG,
  agentCLIDisplayName,
  classifyAgentCLIUnavailable,
  isInstallableAgentCLI,
  switchMainChatToInstalledCLI,
} from "./agent-cli-install";
import { ApiError } from "./api";

const json = (v: unknown, status = 200) =>
  new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("agent-cli-install catalog and helpers", () => {
  it("lists claude, codex, opencode, and pi as installable", () => {
    expect(AGENT_CLI_CATALOG.map((x) => x.id)).toEqual(["claude", "codex", "opencode", "pi"]);
    expect(isInstallableAgentCLI("claude")).toBe(true);
    expect(isInstallableAgentCLI("codex")).toBe(true);
    expect(isInstallableAgentCLI("opencode")).toBe(true);
    expect(isInstallableAgentCLI("pi")).toBe(true);
    expect(isInstallableAgentCLI("agy")).toBe(false);
    expect(agentCLIDisplayName("claude")).toBe("Claude Code");
    expect(agentCLIDisplayName("opencode")).toBe("OpenCode");
  });

  it("classifies unavailable hub/node errors accurately", () => {
    expect(classifyAgentCLIUnavailable(new ApiError(403, "forbidden", {}))).toBe("forbidden");
    expect(classifyAgentCLIUnavailable(new ApiError(404, "not found", { code: "not_found" }))).toBe("old_hub");
    expect(classifyAgentCLIUnavailable(new ApiError(409, "outdated", { code: "node_outdated" }))).toBe("old_node");
    expect(classifyAgentCLIUnavailable(new ApiError(500, "unknown method machine.agent_cli.install", {}))).toBe("old_node");
    expect(classifyAgentCLIUnavailable(new Error("network"))).toBeNull();
  });

  it("switches Main chat to newly installed codex or opencode when still on default claude", async () => {
    const patches: unknown[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        const method = init?.method ?? "GET";
        if (url === "/api/v1/machines/m1/launchers?purpose=assistant&refresh=1") {
          return Promise.resolve(json({ launchers: [{ name: "opencode", agent: "opencode" }] }));
        }
        if (url === "/api/v1/model-config/purposes/assistant" && method === "GET") {
          return Promise.resolve(
            json({
              purpose: {
                id: "assistant",
                revision: 5,
                override: {},
                effective: { provider: "launcher.claude" },
                provider_ids: ["launcher.claude", "launcher.opencode"],
              },
            }),
          );
        }
        if (url === "/api/v1/model-config/purposes/assistant" && method === "PATCH") {
          patches.push(JSON.parse(String(init?.body ?? "{}")));
          return Promise.resolve(json({ purpose: { id: "assistant", revision: 6 } }));
        }
        return Promise.resolve(json({ error: "not found" }, 404));
      }),
    );

    expect(await switchMainChatToInstalledCLI("m1", "claude")).toBe(false);
    expect(await switchMainChatToInstalledCLI("m1", "pi")).toBe(false);
    expect(await switchMainChatToInstalledCLI("m1", "opencode")).toBe(true);
    expect(patches).toEqual([{ revision: 5, provider: "launcher.opencode" }]);
  });

  it("does not overwrite a user's existing custom Main chat launcher", async () => {
    const patches: unknown[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        const method = init?.method ?? "GET";
        if (url === "/api/v1/machines/m1/launchers?purpose=assistant&refresh=1") {
          return Promise.resolve(json({ launchers: [] }));
        }
        if (url === "/api/v1/model-config/purposes/assistant" && method === "GET") {
          return Promise.resolve(
            json({
              purpose: {
                id: "assistant",
                revision: 7,
                override: { provider: "launcher.team-gw" },
                effective: { provider: "launcher.team-gw" },
                provider_ids: ["launcher.team-gw", "launcher.codex"],
              },
            }),
          );
        }
        if (method === "PATCH") {
          patches.push(init?.body);
        }
        return Promise.resolve(json({}));
      }),
    );

    expect(await switchMainChatToInstalledCLI("m1", "codex")).toBe(false);
    expect(patches).toEqual([]);
  });
});
