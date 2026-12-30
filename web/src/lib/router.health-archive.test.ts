// @vitest-environment jsdom
// Health routing reads the hub's module.health flag (lib/health-archive.ts): the permanent read-only archive route
// while the hub does not serve Health, and the writable space route while it does. Both /health/... and its
// /tracks/health/... alias keep a message link's ?at= in either mode.
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import "../modules";
import { connectModuleHub, resetModulesForTest } from "../core/module-host";
import { getState, reset, subscribe } from "../lib/store";
import { parse, routePath } from "./router";

const HEALTH_FEATURES = ["modules", "module.health"];

function setHealth(on: boolean) {
  Object.assign(getState(), {
    conn: "online",
    loaded: true,
    features: on ? HEALTH_FEATURES : ["modules"],
  });
}

beforeEach(() => {
  reset();
  resetModulesForTest();
  connectModuleHub(getState, subscribe);
});

afterEach(() => {
  reset();
  resetModulesForTest();
});

describe("Health routing without module.health", () => {
  beforeEach(() => setHealth(false));

  it("routes both address aliases to the permanent read-only archive and keeps ?at=", () => {
    const r = parse("/tracks/health/c1", "?at=u1%230");
    expect(r).toEqual({ name: "track", slug: "health", sid: "c1", at: "u1#0" });
    expect(routePath(r)).toBe("/tracks/health/c1?at=u1%230");
    // the old /health alias is the same archive address
    expect(parse("/health/c1", "?at=u1%230")).toEqual(r);
    // the archive home takes no message target
    expect(parse("/tracks/health", "")).toEqual({ name: "track", slug: "health", fresh: true });
    expect(parse("/health", "")).toEqual({ name: "track", slug: "health", fresh: true });
  });
});

describe("Health routing with module.health", () => {
  beforeEach(() => setHealth(true));

  it("keeps ?at= on a writable conversation under both aliases, with one route builder", () => {
    const track = parse("/tracks/health/c1", "?at=u1%230");
    expect(track).toEqual({ name: "track", slug: "health", sid: "c1", at: "u1#0" });
    expect(routePath(track)).toBe("/tracks/health/c1?at=u1%230");
    expect(parse("/health/c1", "?at=u1%230")).toEqual(track);
    expect(routePath(parse("/health/c1", "?at=u1%230"))).toBe("/tracks/health/c1?at=u1%230");
  });

  it("opens the writable space home for /tracks/health, /tracks/health/new and /health", () => {
    expect(parse("/tracks/health", "")).toEqual({ name: "track", slug: "health", fresh: true });
    expect(parse("/tracks/health/new", "?at=ignored")).toEqual({ name: "track", slug: "health", fresh: true });
    expect(parse("/health", "")).toEqual({ name: "track", slug: "health", fresh: true });
    expect(parse("/health/new", "")).toEqual({ name: "track", slug: "health", fresh: true });
  });
});
