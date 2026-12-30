// @vitest-environment jsdom
// End-to-end tests for annual-review manager routing (X-Persona-Manager on real api() calls) and idempotent retry
// operation reuse through real startConversation() without mocking api or assistant-start.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { StartRetry } from "./assistant-start";

const hub = vi.hoisted(() => ({ features: [] as string[] }));
const nav = vi.hoisted(() => ({ navigate: vi.fn() }));

vi.mock("./store", async (orig) => {
  const real = await orig<typeof import("./store")>();
  return {
    ...real,
    getState: () => ({
      ...real.getState(),
      features: hub.features,
      assistant: { machine_id: "m-main", main: "main-sid", conversations: [] },
    }),
    isOpen: () => true,
    onHubEvent: () => () => {},
    refreshAssistant: vi.fn().mockResolvedValue(undefined),
    upsertSession: vi.fn(),
  };
});

vi.mock("./router", () => ({
  navigate: (...args: unknown[]) => nav.navigate(...args),
}));

import {
  fetchAnnualReview,
  markAnnualReviewSeen,
  resetAnnualLetterRetryForTest,
  startAnnualLetterConversation,
} from "./annual-review";
import { setToken } from "./api";
import { START_OPS_FEATURE } from "./assistant-start";
import { chooseManager, MANAGER_HEADER, resetManagerChoice } from "./manager-choice";
import { OP_HEADER } from "./ops";

function jsonResponse(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "content-type": "application/json" },
  });
}

beforeEach(() => {
  vi.useFakeTimers();
  localStorage.clear();
  setToken("tok");
  resetManagerChoice();
  resetAnnualLetterRetryForTest();
  nav.navigate.mockReset();
  hub.features = [];
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  localStorage.clear();
  resetManagerChoice();
  resetAnnualLetterRetryForTest();
});

describe("annual-review manager routing", () => {
  it("routes GET /usage/annual-review and PUT /usage/annual-review/seen to the selected non-default manager", async () => {
    const calls: Array<{ url: string; method: string; manager: string | null }> = [];
    const fetchMock = vi.fn().mockImplementation(async (rawUrl: string, init?: RequestInit) => {
      const url = String(rawUrl);
      const method = (init?.method ?? "GET").toUpperCase();
      const manager = new Headers(init?.headers).get(MANAGER_HEADER);
      if (url.startsWith("/api/v1/usage/annual-review")) {
        calls.push({ url, method, manager });
        if (url === "/api/v1/usage/annual-review/seen") {
          return jsonResponse({ seen_year: 2026 });
        }
        return jsonResponse({ year: 2026, total_tokens: 1200, in_window: true });
      }
      return jsonResponse({});
    });
    vi.stubGlobal("fetch", fetchMock);

    chooseManager("m-work");
    const review = await fetchAnnualReview(2026);
    expect(review?.year).toBe(2026);
    expect(await markAnnualReviewSeen(2026)).toBe(2026);

    // Switching back to the default assistant omits the manager header
    chooseManager("assistant");
    const defaultReview = await fetchAnnualReview(2026);
    expect(defaultReview?.year).toBe(2026);
    expect(await markAnnualReviewSeen(2026)).toBe(2026);

    expect(calls).toEqual([
      { url: "/api/v1/usage/annual-review?year=2026", method: "GET", manager: "m-work" },
      { url: "/api/v1/usage/annual-review/seen", method: "PUT", manager: "m-work" },
      { url: "/api/v1/usage/annual-review?year=2026", method: "GET", manager: null },
      { url: "/api/v1/usage/annual-review/seen", method: "PUT", manager: null },
    ]);
  });
});

describe("annual-review letter start retry", () => {
  it("reuses the same opId when retrying after an uncertain start outcome", async () => {
    hub.features = [START_OPS_FEATURE];
    const startOps: string[] = [];
    const startManagers: Array<string | null> = [];
    let startAttempt = 0;

    const fetchMock = vi.fn().mockImplementation(async (rawUrl: string, init?: RequestInit) => {
      const url = String(rawUrl);
      const headers = new Headers(init?.headers);
      if (url === "/api/v1/assistant") {
        return jsonResponse({});
      }
      if (url === "/api/v1/usage/annual-review/seen") {
        return jsonResponse({ seen_year: 2026 });
      }
      if (url.startsWith("/api/v1/assistant/conversations?")) {
        startAttempt += 1;
        const opId = headers.get(OP_HEADER) ?? "";
        startOps.push(opId);
        startManagers.push(headers.get(MANAGER_HEADER));
        return jsonResponse({ operation_id: opId, state: "queued" }, 202);
      }
      if (url.startsWith("/api/v1/assistant/turns/")) {
        const opId = url.slice("/api/v1/assistant/turns/".length);
        if (startAttempt === 1) {
          return jsonResponse({ operation_id: opId, state: "unknown" });
        }
        return jsonResponse({
          operation_id: opId,
          state: "done",
          session: { machine_id: "m-main", session_id: "letter-2026", manager: "m-work" },
        });
      }
      throw new Error(`unexpected fetch: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    chooseManager("m-work");
    const retry: StartRetry = { current: null };
    const first = startAnnualLetterConversation("Write my 2026 letter.", { year: 2026 }, retry);
    const firstRejected = expect(first).rejects.toMatchObject({ code: "assistant_in_doubt" });
    await vi.dynamicImportSettled();
    await vi.advanceTimersByTimeAsync(700);
    await firstRejected;

    expect(retry.current?.id).toBe(startOps[0]);

    const second = startAnnualLetterConversation("Write my 2026 letter.", { year: 2026 }, retry);
    await vi.dynamicImportSettled();
    await vi.advanceTimersByTimeAsync(700);
    const session = await second;

    expect(session.session_id).toBe("letter-2026");
    expect(startOps).toHaveLength(2);
    expect(startOps[0]).not.toBe("");
    expect(startOps[1]).toBe(startOps[0]);
    expect(startManagers).toEqual(["m-work", "m-work"]);
    expect(retry.current).toBeNull();
  });

  it("allocates a fresh opId if the prompt changes before retrying", async () => {
    hub.features = [START_OPS_FEATURE];
    const startOps: string[] = [];
    let startAttempt = 0;

    const fetchMock = vi.fn().mockImplementation(async (rawUrl: string, init?: RequestInit) => {
      const url = String(rawUrl);
      const headers = new Headers(init?.headers);
      if (url === "/api/v1/assistant") {
        return jsonResponse({});
      }
      if (url === "/api/v1/usage/annual-review/seen") {
        return jsonResponse({ seen_year: 2026 });
      }
      if (url.startsWith("/api/v1/assistant/conversations?")) {
        startAttempt += 1;
        const opId = headers.get(OP_HEADER) ?? "";
        startOps.push(opId);
        return jsonResponse({ operation_id: opId, state: "queued" }, 202);
      }
      if (url.startsWith("/api/v1/assistant/turns/")) {
        const opId = url.slice("/api/v1/assistant/turns/".length);
        if (startAttempt === 1) {
          return jsonResponse({ operation_id: opId, state: "unknown" });
        }
        return jsonResponse({
          operation_id: opId,
          state: "done",
          session: { machine_id: "m-main", session_id: "letter-edited-2026" },
        });
      }
      throw new Error(`unexpected fetch: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const retry: StartRetry = { current: null };
    const first = startAnnualLetterConversation("First prompt", { year: 2026 }, retry);
    const firstRejected = expect(first).rejects.toMatchObject({ code: "assistant_in_doubt" });
    await vi.dynamicImportSettled();
    await vi.advanceTimersByTimeAsync(700);
    await firstRejected;

    const second = startAnnualLetterConversation("Edited prompt", { year: 2026 }, retry);
    await vi.dynamicImportSettled();
    await vi.advanceTimersByTimeAsync(700);
    await expect(second).resolves.toMatchObject({ session_id: "letter-edited-2026" });

    expect(startOps).toHaveLength(2);
    expect(startOps[1]).not.toBe(startOps[0]);
  });
});
