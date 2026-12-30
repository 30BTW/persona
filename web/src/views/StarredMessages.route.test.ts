// @vitest-environment jsdom
// A starred message of a stored Health conversation: while the module is off its Open original goes to the read-only
// archive at that message (starRoute), never to the writer chat; with the module on the address is unchanged.
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { connectModuleHub, resetModulesForTest } from "../core/module-host";
import { forgetModuleSwitches } from "../core/module-switch";
import type { Star } from "../lib/starred-rows";
import { getState, reset } from "../lib/store";
import type { Session } from "../lib/types";
import { starRoute, starSessionRow } from "./StarredMessages";

const star: Star = {
  id: "star-1",
  machine_id: "mac",
  session_id: "health-c1",
  item_id: "item-1",
  conversation: "assistant",
  role: "assistant",
  title: "Sleep review",
  speaker: "Persona",
  text: "Usually wakes at 07:00.",
  starred_at: "2026-11-21T03:04:00Z",
};
const row: Session = { machine_id: "mac", session_id: "health-c1", title: "Sleep review", cwd: "", status: "idle", state: "idle", assistant: true, space: "health" };

const advertiseHealth = (on: boolean) => {
  Object.assign(getState(), { conn: "online", loaded: true, features: on ? ["modules", "module.health"] : ["modules"] });
  connectModuleHub(() => getState(), () => () => {});
};

beforeEach(() => {
  localStorage.clear();
  forgetModuleSwitches();
  reset();
  resetModulesForTest();
  advertiseHealth(true);
});

afterEach(() => {
  reset();
  resetModulesForTest();
  forgetModuleSwitches();
});

describe("starRoute and the Health archive", () => {
  it("carries the original time for a former input address and keeps stable links unchanged", () => {
    const input: Star = { ...star, role: "user", conversation: "agent", item_id: "8#0", written_at: "2026-12-10T01:00:00Z" };
    expect(starRoute(input)).toMatchObject({ at: expect.stringMatching(/^input-at:\d+:[a-f0-9]{64}:8#0$/) });
    expect(starRoute({ ...input, item_id: "orca-msg-YW5zd2Vy#0" })).toMatchObject({ at: "orca-msg-YW5zd2Vy#0" });
  });

  it("opens the read-only track at the message while Health is off", () => {
    advertiseHealth(false);
    expect(starRoute(star, row)).toEqual({ name: "track", slug: "health", sid: "health-c1", at: "item-1" });
  });

  it("keeps the conversation's own address while Health is on", () => {
    expect(starRoute(star, row)).toEqual({ name: "persona", sid: "health-c1", at: "item-1" });
  });

  it("ignores a stale browser switch that once turned Health off while the hub serves it", () => {
    localStorage.setItem("persona.modules.off", JSON.stringify(["health"]));
    forgetModuleSwitches();
    expect(starRoute(star, row)).toEqual({ name: "persona", sid: "health-c1", at: "item-1" });
  });

  it("keeps a positional star's source fingerprint on the archive address", () => {
    advertiseHealth(false);
    // a real 32-hex fingerprint, the form land-message's readStarTarget accepts
    const fingerprint = "0123456789abcdef0123456789abcdef";
    const positional: Star = { ...star, item_id: "line3#0", source_fingerprint: fingerprint };
    expect(starRoute(positional, row)).toEqual({ name: "track", slug: "health", sid: "health-c1", at: `star:${fingerprint}:line3#0` });
  });

  it("leaves an agent session's star and an unknown row alone with Health off", () => {
    advertiseHealth(false);
    expect(starRoute(star)).toEqual({ name: "persona", sid: "health-c1", at: "item-1" });
    const agent: Star = { ...star, conversation: "agent" };
    expect(starRoute(agent)).toEqual({ name: "session", mid: "mac", sid: "health-c1", at: "item-1", view: "chat" });
  });
});

describe("starSessionRow: which row a star resolves to", () => {
  it("finds the machine's complete row first, then the paged hub's summary row, while Health is off", () => {
    advertiseHealth(false);
    expect(starSessionRow({ sessions: { mac: [row] }, sessionSummaries: [] }, star)).toBe(row);
    // a paged hub's health conversation has only a summary row: enough to choose the read-only archive
    expect(starSessionRow({ sessions: {}, sessionSummaries: [row] }, star)).toBe(row);
    expect(starSessionRow({ sessions: {}, sessionSummaries: [] }, star)).toBeUndefined();
  });

  it("scans no list while Health is on", () => {
    expect(starSessionRow({ sessions: { mac: [row] }, sessionSummaries: [row] }, star)).toBeUndefined();
  });
});

it("only guards routes to segmented positions with a same-segment proof", () => {
  const item_id = "segment:AbC:line3#0";
  const digest = "a".repeat(32);
  const source_fingerprint = "segment:AbC:" + digest;
  expect(starRoute({ ...star, item_id, source_fingerprint })).toMatchObject({ at: `star:${source_fingerprint}:${item_id}` });
  expect(starRoute({ ...star, item_id, source_fingerprint: "segment:AbC:" + digest.toUpperCase() }))
    .toMatchObject({ at: `star:${source_fingerprint}:${item_id}` });
  for (const bad of [undefined, digest, "segment:abc:" + digest]) {
    const route = starRoute({ ...star, item_id, source_fingerprint: bad });
    expect(route.name === "persona" && route.at).toBeUndefined();
  }
  expect(starRoute({ ...star, item_id: "segment:AbC:msg-1" })).toMatchObject({ at: "segment:AbC:msg-1" });
});
