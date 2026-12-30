import { beforeEach, describe, expect, it, vi } from "vitest";

const apiMock = vi.hoisted(() => vi.fn());
const onHubEventMock = vi.hoisted(() => vi.fn());
const toastMock = vi.hoisted(() => vi.fn());
const notifyConflictMock = vi.hoisted(() => vi.fn());
const notifySaveFailedMock = vi.hoisted(() => vi.fn());
const credentialHandlers = vi.hoisted(() => new Set<() => void>());
const onCredentialChangeMock = vi.hoisted(() =>
  vi.fn((handler: () => void) => {
    credentialHandlers.add(handler);
    return () => credentialHandlers.delete(handler);
  }),
);

vi.mock("./api", () => ({
  api: apiMock,
  onCredentialChange: onCredentialChangeMock,
  ApiError: class ApiError extends Error {
    status: number;
    code: string | undefined;
    body: Record<string, unknown>;
    constructor(status: number, message: string, body: Record<string, unknown> = {}) {
      super(message);
      this.status = status;
      this.body = body;
      this.code = typeof body.code === "string" ? body.code : undefined;
    }
  },
}));
vi.mock("./store", () => ({ onHubEvent: onHubEventMock }));
vi.mock("../ui/atoms", () => ({ toast: toastMock }));
vi.mock("./link-routing-execution", () => ({
  notifyRoutingConfigConflict: notifyConflictMock,
  notifyRoutingConfigSaveFailed: notifySaveFailedMock,
}));

import {
  getLinkRoutingConfig,
  loadLinkRoutingConfig,
  rememberLinkRoutingRule,
  resetLinkRoutingStoreForTest,
  saveLinkRoutingConfig,
} from "./link-routing-store";
import type { LinkRoutingConfig } from "./link-routing-wire";
import { linkRoutingRuleID } from "./link-routing-wire";
import { machineID } from "./ids-wire";

const initial: LinkRoutingConfig = {
  version: 1,
  revision: 3,
  default_action: "open_local",
  rules: [],
};

function configResponse(input: { revision: number; default_action: string; rules: LinkRoutingConfig["rules"] }): LinkRoutingConfig {
  // The hub assigns ids to rules that arrived without one; existing ids are echoed.
  const rules = input.rules.map((rule, index) =>
    rule.id ? rule : { ...rule, id: linkRoutingRuleID(`rule_srv_${index}`) },
  ) as LinkRoutingConfig["rules"];
  return { version: 1, revision: input.revision + 1, default_action: input.default_action as LinkRoutingConfig["default_action"], rules };
}

describe("link routing config store", () => {
  beforeEach(() => {
    resetLinkRoutingStoreForTest();
    apiMock.mockReset();
    onHubEventMock.mockReset();
    toastMock.mockReset();
    notifyConflictMock.mockReset();
    notifySaveFailedMock.mockReset();
    onCredentialChangeMock.mockClear();
    credentialHandlers.clear();
    apiMock.mockImplementation(async (path: string, init?: { method?: string; json?: unknown }) => {
      if (path === "/link-routing/config" && (!init || init.method === "GET")) return initial;
      if (path === "/link-routing/config" && init?.method === "PUT") {
        return configResponse(init.json as Parameters<typeof configResponse>[0]);
      }
      throw new Error(`unexpected ${path} ${init?.method ?? "GET"}`);
    });
  });

  it("loads and caches config and subscribes to change events", async () => {
    const first = await loadLinkRoutingConfig();
    const second = await loadLinkRoutingConfig();
    expect(first).toBe(initial);
    expect(second).toBe(initial);
    expect(apiMock).toHaveBeenCalledTimes(1);
    expect(onHubEventMock).toHaveBeenCalledWith("link_routing.changed", expect.any(Function));

    const listener = onHubEventMock.mock.calls.find(([name]) => name === "link_routing.changed")?.[1] as () => void;
    listener();
    await vi.waitFor(() => expect(apiMock).toHaveBeenCalledTimes(2));
  });

  it("appends a generated rule and persists it with the current revision", async () => {
    const result = await rememberLinkRoutingRule({
      action: "open_machine",
      targetMachineId: "m2",
      hostPattern: "^example\\.com$",
    });
    expect(result.saved).toBe(true);
    expect(result.id).toMatch(/^rule_[A-Za-z0-9_]+$/);
    const putCall = apiMock.mock.calls.find(([, init]) => init?.method === "PUT");
    const putBody = putCall?.[1].json;
    expect(putBody).toMatchObject({
      revision: 3,
      default_action: "open_local",
      rules: [{ action: "open_machine", target_machine_id: "m2", host_pattern: "^example\\.com$" }],
    });
    expect(putBody.rules[0]).not.toHaveProperty("id");
    expect(getLinkRoutingConfig()?.revision).toBe(4);
    // The server owns rule ids and assigns one even though the PUT omitted the temporary id.
    expect(result.id).toBe("rule_srv_0");
  });

  it("replaces the existing same-scope rule instead of appending a duplicate", async () => {
    const seeded: LinkRoutingConfig = {
      version: 1,
      revision: 3,
      default_action: "ask",
      rules: [{
        id: linkRoutingRuleID("rule_old"),
        action: "ask",
        priority: 0,
        source_machine_id: machineID("m1"),
        host_pattern: "^example\\.com$",
      }],
    };
    apiMock.mockImplementation(async (path: string, init?: { method?: string; json?: unknown }) => {
      if (path === "/link-routing/config" && !init) return seeded;
      if (path === "/link-routing/config" && init?.method === "PUT") {
        return configResponse(init.json as Parameters<typeof configResponse>[0]);
      }
      throw new Error(`unexpected ${path}`);
    });
    await loadLinkRoutingConfig(true);

    const result = await rememberLinkRoutingRule({
      action: "open_machine",
      targetMachineId: "m2",
      sourceMachineId: "m1",
      hostPattern: "^example\\.com$",
    });

    const putBody = apiMock.mock.calls.find(([, init]) => init?.method === "PUT")?.[1].json as {
      rules: Array<Record<string, unknown>>;
    };
    expect(putBody.rules).toHaveLength(1);
    expect(putBody.rules[0]).toMatchObject({
      action: "open_machine",
      source_machine_id: "m1",
      host_pattern: "^example\\.com$",
      target_machine_id: "m2",
    });
    expect(putBody.rules[0]).not.toHaveProperty("id");
    expect(result.saved).toBe(true);
    expect(result.id).toBe("rule_srv_0");
  });

  it("keeps an unrelated persisted rule id and maps the new rule to its hub id", async () => {
    const seeded: LinkRoutingConfig = {
      version: 1,
      revision: 3,
      default_action: "open_local",
      rules: [{
        id: linkRoutingRuleID("rule_kept"),
        action: "open_machine",
        target_machine_id: machineID("m9"),
      }],
    };
    apiMock.mockImplementation(async (path: string, init?: { method?: string; json?: unknown }) => {
      if (path === "/link-routing/config" && !init) return seeded;
      if (path === "/link-routing/config" && init?.method === "PUT") {
        return configResponse(init.json as Parameters<typeof configResponse>[0]);
      }
      throw new Error(`unexpected ${path}`);
    });
    await loadLinkRoutingConfig(true);

    const result = await rememberLinkRoutingRule({
      action: "ask",
      sourceMachineId: "m1",
      sessionId: "s1",
      hostPattern: "^docs\\.example\\.com$",
    });

    const putBody = apiMock.mock.calls.find(([, init]) => init?.method === "PUT")?.[1].json as {
      rules: Array<{ id?: string }>;
    };
    expect(putBody.rules).toHaveLength(2);
    expect(putBody.rules[0].id).toBe("rule_kept");
    expect(putBody.rules[1]).not.toHaveProperty("id");
    expect(result.id).toBe("rule_srv_1");
  });

  it("discards an in-flight GET after a credential change and starts a fresh read", async () => {
    let resolveOld!: (config: LinkRoutingConfig) => void;
    let resolveNew!: (config: LinkRoutingConfig) => void;
    const oldRead = new Promise<LinkRoutingConfig>((resolve) => {
      resolveOld = resolve;
    });
    const newRead = new Promise<LinkRoutingConfig>((resolve) => {
      resolveNew = resolve;
    });
    apiMock.mockImplementationOnce(() => oldRead).mockImplementationOnce(() => newRead);

    void loadLinkRoutingConfig(true);
    await vi.waitFor(() => expect(apiMock).toHaveBeenCalledTimes(1));

    const onCredential = onCredentialChangeMock.mock.calls.at(-1)?.[0] as () => void;
    onCredential();
    await vi.waitFor(() => expect(apiMock).toHaveBeenCalledTimes(2));

    // The old credential's response must not publish or satisfy the replacement load.
    resolveOld({ ...initial, revision: 1 });
    await Promise.resolve();
    expect(getLinkRoutingConfig()).toBeNull();

    resolveNew({ ...initial, revision: 7 });
    await vi.waitFor(() => expect(getLinkRoutingConfig()?.revision).toBe(7));
  });

  it("refetches and surfaces a toast on a stale revision 409", async () => {
    const { ApiError } = await import("./api");
    apiMock.mockImplementation(async (path: string, init?: { method?: string }) => {
      if (init?.method === "PUT") throw new ApiError(409, "stale", { code: "revision_conflict" });
      if (path === "/link-routing/config") return { ...initial, revision: 9 };
      throw new Error(path);
    });
    await expect(saveLinkRoutingConfig({
      revision: 3,
      default_action: "ask",
      rules: [],
    })).rejects.toBeInstanceOf(ApiError);
    await vi.waitFor(() => expect(notifyConflictMock).toHaveBeenCalledTimes(1));
    await vi.waitFor(() => expect(getLinkRoutingConfig()?.revision).toBe(9));
  });
});
