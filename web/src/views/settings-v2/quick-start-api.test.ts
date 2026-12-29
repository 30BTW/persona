// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError, setToken } from "../../lib/api";
import { resetManagerChoice } from "../../lib/manager-choice";
import {
  applyOnboardPresetConditional, captureSetupScope, parseConditionalCapability, parseConditionalConflicts,
  parseConditionalRequest, parseConditionalResponse, probeOnboardPresetConditionalApply, SetupProtocolError,
  type OnboardPresetConditionalRequest,
} from "./quick-start-api";

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

beforeEach(() => {
  localStorage.clear();
  resetManagerChoice();
  setToken("s1", "s1");
});

afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  setToken("");
  localStorage.clear();
});

describe("conditional apply capability parsing", () => {
  it("accepts only a 200 JSON object with strictly version 2", () => {
    expect(parseConditionalCapability({ version: 2 })).toBe(true);
    expect(parseConditionalCapability({ version: 1 })).toBe(false);
    expect(parseConditionalCapability({ version: 3 })).toBe(false);
    expect(parseConditionalCapability({ version: "2" })).toBe(false);
    expect(parseConditionalCapability({ version: 2, extra: true })).toBe(false);
    expect(parseConditionalCapability({})).toBe(false);
    expect(parseConditionalCapability(null)).toBe(false);
    expect(parseConditionalCapability([2])).toBe(false);
  });

  it("probes the endpoint and reports version 1, version 2 and failures distinctly without falling back", async () => {
    const paths: string[] = [];
    let reply: () => Promise<Response> = async () => json({ version: 2 });
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input), "http://localhost");
      paths.push(`${url.pathname}${url.search}`);
      return reply();
    }));
    const scope = captureSetupScope("assistant-a");

    expect(await probeOnboardPresetConditionalApply(scope)).toEqual({ kind: "supported" });
    reply = async () => json({ version: 1 });
    expect(await probeOnboardPresetConditionalApply(scope)).toEqual({ kind: "version1" });
    reply = async () => json({ version: 2, extra: true });
    expect(await probeOnboardPresetConditionalApply(scope)).toEqual({ kind: "unsupported" });
    reply = async () => json({ version: 2 }, 201);
    expect(await probeOnboardPresetConditionalApply(scope)).toEqual({ kind: "unsupported" });
    reply = async () => json({ version: 2 }, 202);
    expect(await probeOnboardPresetConditionalApply(scope)).toEqual({ kind: "unsupported" });
    reply = async () => json({ version: 1 }, 201);
    expect(await probeOnboardPresetConditionalApply(scope)).toEqual({ kind: "unsupported" });
    reply = async () => json({ error: "missing" }, 404);
    expect(await probeOnboardPresetConditionalApply(scope)).toEqual({ kind: "unsupported" });
    reply = async () => json({ error: "forbidden" }, 403);
    expect(await probeOnboardPresetConditionalApply(scope)).toEqual({ kind: "unsupported" });
    reply = async () => json({ error: "busy" }, 503);
    expect(await probeOnboardPresetConditionalApply(scope)).toEqual({ kind: "unsupported" });
    reply = async () => Promise.reject(new TypeError("network down"));
    expect(await probeOnboardPresetConditionalApply(scope)).toEqual({ kind: "unsupported" });
    expect(paths.every((p) => p === "/api/v1/assistant/onboard-presets/conditional-apply")).toBe(true);

    const abort = new AbortController();
    abort.abort();
    reply = async () => Promise.reject(new DOMException("aborted", "AbortError"));
    await expect(probeOnboardPresetConditionalApply(scope, abort.signal)).rejects.toMatchObject({ name: "AbortError" });
  });
  it("rejects 201 and 202 capability responses even with version 2", async () => {
    let status = 201;
    vi.stubGlobal("fetch", vi.fn(async () => json({ version: 2 }, status)));
    const scope = captureSetupScope("assistant-a");
    expect(await probeOnboardPresetConditionalApply(scope)).toEqual({ kind: "unsupported" });
    status = 202;
    expect(await probeOnboardPresetConditionalApply(scope)).toEqual({ kind: "unsupported" });
  });
});

describe("conditional apply request and response parsing", () => {
  const unset = { kind: "unset" } as const;
  const on = { kind: "boolean", boolean: true } as const;
  const off = { kind: "boolean" } as const;

  it("parses the exact changes shape with unset, boolean and text values", () => {
    const parsed = parseConditionalRequest({
      changes: [
        { key: "assistant.readonly_mode", before: unset, after: { kind: "text", text: "sandbox" } },
        { key: "assistant.autopull_idle_directions", before: on, after: off },
      ],
    });
    expect(parsed).toEqual({
      changes: [
        { key: "assistant.readonly_mode", before: { kind: "unset" }, after: { kind: "text", text: "sandbox" } },
        { key: "assistant.autopull_idle_directions", before: { kind: "boolean", boolean: true }, after: { kind: "boolean" } },
      ],
    });
    expect(parseConditionalRequest({ changes: [] })).toEqual({ changes: [] });
  });

  it("rejects malformed or unknown conditional values and members", () => {
    for (const body of [
      null,
      {},
      { changes: null },
      { changes: [null] },
      { changes: [{ key: "modules", before: unset, after: on }] },
      { changes: [{ key: "assistant.autopull_idle_directions", before: unset, after: on }, { key: "assistant.autopull_idle_directions", before: unset, after: on }] },
      { changes: [{ key: "assistant.autopull_idle_directions", before: unset }] },
      { changes: [{ key: "assistant.autopull_idle_directions", before: null, after: on }] },
      { changes: [{ key: "assistant.autopull_idle_directions", before: true, after: on }] },
      { changes: [{ key: "assistant.autopull_idle_directions", before: unset, after: { kind: "text", text: "off" } }] },
      { changes: [{ key: "assistant.readonly_mode", before: unset, after: { kind: "text", text: "unknown" } }] },
      { changes: [{ key: "assistant.autopull_idle_directions", before: unset, after: { kind: "future" } }] },
      { changes: [{ key: "assistant.autopull_idle_directions", before: unset, after: { kind: "unset", boolean: false } }] },
      { changes: [{ key: "assistant.readonly_mode", before: unset, after: { kind: "text", text: "sandbox", boolean: false } }] },
      { changes: [{ key: "assistant.autopull_idle_directions", before: unset, after: { kind: "boolean", text: "" } }] },
      { changes: [{ key: "assistant.autopull_idle_directions", before: unset, after: { kind: "boolean", boolean: null } }] },
      { changes: [{ key: "assistant.autopull_idle_directions", before: unset, after: { kind: "boolean", value: true } }] },
      { changes: [{ key: "assistant.autopull_idle_directions", before: unset, after: on, extra: 1 }] },
      { changes: [], extra: 1 },
    ]) {
      expect(parseConditionalRequest(body), JSON.stringify(body)).toBeNull();
    }
  });

  it("rejects cross-type zero-value members in conditional values", () => {
    const cases = [
      { key: "assistant.readonly_mode", value: { kind: "text", text: "sandbox", boolean: false } },
      { key: "assistant.autopull_idle_directions", value: { kind: "boolean", text: "" } },
    ];
    for (const { key, value } of cases) {
      expect(parseConditionalRequest({ changes: [{ key, before: unset, after: value }] }), JSON.stringify(value)).toBeNull();
      expect(parseConditionalConflicts([{ key, expected: unset, actual: value }]), JSON.stringify(value)).toBeNull();
      expect(parseConditionalResponse({
        applied: true,
        undo: { changes: [{ key, before: unset, after: value }] },
      }), JSON.stringify(value)).toBeNull();
    }
  });

  it("parses a conditional apply response and enforces applied/undo consistency", () => {
    const undo = { changes: [{ key: "assistant.autopull_idle_directions", before: on, after: off }] };
    expect(parseConditionalResponse({ applied: true, undo })).toEqual({ applied: true, undo });
    expect(parseConditionalResponse({ applied: false, undo: { changes: [] } })).toEqual({ applied: false, undo: { changes: [] } });
    for (const body of [
      null,
      { applied: true },
      { applied: true, undo: { changes: [] } },
      { applied: false, undo: { changes: undo.changes } },
      { applied: true, undo, extra: 1 },
      { applied: "true", undo },
      { applied: true, undo: null },
    ]) {
      expect(parseConditionalResponse(body), JSON.stringify(body)).toBeNull();
    }
  });

  it("parses settings_conflict details with expected and actual values", () => {
    const conflicts = [
      { key: "assistant.readonly_mode", expected: { kind: "text", text: "prompt" }, actual: { kind: "unset" } },
      { key: "assistant.autopull_idle_directions", expected: on, actual: off },
    ];
    expect(parseConditionalConflicts(conflicts)).toEqual(conflicts);
    for (const bad of [
      null,
      [],
      [{ key: "modules", expected: unset, actual: unset }],
      [{ key: "assistant.readonly_mode", expected: { kind: "text", text: "sandbox" }, actual: unset }, { key: "assistant.readonly_mode", expected: unset, actual: unset }],
      [{ key: "assistant.readonly_mode", expected: { kind: "text", text: "unknown" }, actual: unset }],
      [{ key: "assistant.readonly_mode", expected: unset }],
      [{ key: "assistant.readonly_mode", expected: unset, actual: unset, extra: true }],
    ]) {
      expect(parseConditionalConflicts(bad), JSON.stringify(bad)).toBeNull();
    }
  });
});

describe("conditional apply transport", () => {
  const request: OnboardPresetConditionalRequest = {
    changes: [
      { key: "assistant.readonly_mode", before: { kind: "unset" }, after: { kind: "text", text: "sandbox" } },
      { key: "assistant.autopull_idle_directions", before: { kind: "boolean", boolean: true }, after: { kind: "boolean" } },
    ],
  };

  it("posts changes to conditional-apply only and returns the exact undo payload", async () => {
    const calls: { path: string; method: string; body: unknown; manager: string | null }[] = [];
    const undo = { changes: [{ key: "assistant.readonly_mode", before: { kind: "text", text: "sandbox" }, after: { kind: "unset" } }] };
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), "http://localhost");
      calls.push({
        path: url.pathname,
        method: (init?.method ?? "GET").toUpperCase(),
        body: typeof init?.body === "string" ? JSON.parse(init.body) : undefined,
        manager: new Headers(init?.headers).get("X-Persona-Manager"),
      });
      return json({ applied: true, undo });
    }));
    const scope = captureSetupScope("assistant-a");
    const result = await applyOnboardPresetConditional(scope, request);
    expect(result).toEqual({ status: "applied", response: { applied: true, undo } });
    expect(calls).toHaveLength(1);
    expect(calls[0].path).toBe("/api/v1/assistant/onboard-presets/conditional-apply");
    expect(calls[0].method).toBe("POST");
    expect(calls[0].body).toEqual(request);
    expect(JSON.stringify(calls[0].body)).not.toContain("preset");
    expect(JSON.stringify(calls[0].body)).not.toContain("expected_revision");
  });

  it("returns parsed conflicts on 409 settings_conflict and never treats it as success", async () => {
    const conflicts = [{ key: "assistant.readonly_mode", expected: { kind: "text", text: "prompt" }, actual: { kind: "unset" } }];
    vi.stubGlobal("fetch", vi.fn(async () => json({
      code: "settings_conflict", error: "Settings changed", conflicts,
    }, 409)));
    const result = await applyOnboardPresetConditional(captureSetupScope("assistant-a"), request);
    expect(result).toEqual({ status: "conflict", conflicts });
  });

  it("fails closed on malformed 409 conflicts and surfaces 400/403/503 errors", async () => {
    const scope = captureSetupScope("assistant-a");
    vi.stubGlobal("fetch", vi.fn(async () => json({ code: "settings_conflict", error: "Settings changed", conflicts: [] }, 409)));
    await expect(applyOnboardPresetConditional(scope, request)).rejects.toBeInstanceOf(SetupProtocolError);

    for (const status of [400, 403, 503]) {
      vi.stubGlobal("fetch", vi.fn(async () => json({ error: `status ${status}` }, status)));
      const err = await applyOnboardPresetConditional(scope, request).catch((e) => e);
      expect(err).toBeInstanceOf(ApiError);
      expect((err as ApiError).status).toBe(status);
    }
  });

  it("rejects 201/202 success responses instead of treating conditional apply as applied", async () => {
    const scope = captureSetupScope("assistant-a");
    for (const status of [201, 202]) {
      vi.stubGlobal("fetch", vi.fn(async () => json({
        applied: true,
        undo: { changes: [{ key: "assistant.autopull_idle_directions", before: { kind: "boolean", boolean: true }, after: { kind: "boolean" } }] },
      }, status)));
      await expect(applyOnboardPresetConditional(scope, request), `status ${status}`).rejects.toBeInstanceOf(SetupProtocolError);
    }
  });

  it("rejects malformed success bodies instead of accepting a partial undo handle", async () => {
    const scope = captureSetupScope("assistant-a");
    for (const body of [
      { applied: true, undo: { changes: [] } },
      { applied: true, undo: null },
      { applied: true },
      { applied: false },
    ]) {
      vi.stubGlobal("fetch", vi.fn(async () => json(body)));
      await expect(applyOnboardPresetConditional(scope, request)).rejects.toBeInstanceOf(SetupProtocolError);
    }
  });
});
