// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import {
  connectModuleHub,
  MODULES_FEATURE,
  moduleOn,
  moduleState,
  registerModule,
  resetModulesForTest,
} from "../../core/module-host";
import { setModuleSwitchedOff } from "../../core/module-switch-write";
import { rememberHubModules } from "../../core/module-hub-storage";
import { parse } from "../../lib/router";
import { getState, reset, subscribe } from "../../lib/store";
import { buildSidebarPages } from "../../views/SidebarParts";
import { externalReview, externalReviewFeature } from "./module";

beforeEach(() => {
  localStorage.clear();
  connectModuleHub(getState, subscribe);
  resetModulesForTest();
  registerModule(externalReview);
});

afterEach(() => {
  reset();
  localStorage.clear();
});

describe("the external-review module", () => {
  it("is strictly opt-in (defaultOff) across connection states, older hubs, and stale caches", () => {
    expect(externalReview.defaultOff).toBe(true);
    expect(externalReview.feature).toBe("module.external-review");

    // Pre-handshake / connecting: off even if remembered cache had it
    rememberHubModules([MODULES_FEATURE, externalReviewFeature]);
    Object.assign(getState(), { conn: "connecting", loaded: false, features: [] });
    expect(moduleState(externalReview)).toBe("off");
    expect(moduleOn("external-review")).toBe(false);

    // Offline / disconnected with stale features: off
    Object.assign(getState(), { conn: "offline", loaded: true, features: [MODULES_FEATURE, externalReviewFeature] });
    expect(moduleState(externalReview)).toBe("off");

    // Reconnecting / switching with stale features: off
    Object.assign(getState(), { conn: "reconnecting", loaded: true, features: [MODULES_FEATURE, externalReviewFeature] });
    expect(moduleState(externalReview)).toBe("off");

    // Older hub without "modules" marker: off (strict opt-in)
    Object.assign(getState(), { conn: "online", loaded: true, features: [] });
    expect(moduleState(externalReview)).toBe("off");
    Object.assign(getState(), { conn: "online", loaded: true, features: [externalReviewFeature] });
    expect(moduleState(externalReview)).toBe("off");

    // Live hub publishing "modules" without module.external-review: off
    Object.assign(getState(), { conn: "online", loaded: true, features: [MODULES_FEATURE, "module.mail", "module.weekly-review"] });
    expect(moduleState(externalReview)).toBe("off");

    // Live online hub announcing BOTH "modules" and "module.external-review": on
    Object.assign(getState(), { conn: "online", loaded: true, features: [MODULES_FEATURE, externalReviewFeature] });
    expect(moduleState(externalReview)).toBe("on");
    expect(moduleOn("external-review")).toBe(true);

    // Browser local hide switch turns it back off
    setModuleSwitchedOff("external-review", true);
    expect(moduleState(externalReview)).toBe("off");
    setModuleSwitchedOff("external-review", false);
    expect(moduleState(externalReview)).toBe("on");
  });

  it("gates direct /review-center and legacy /reviews routes and sidebar entry", () => {
    // Off by default
    Object.assign(getState(), { conn: "online", loaded: true, features: [MODULES_FEATURE] });
    expect(parse("/review-center").name).toBe("not-found");
    expect(parse("/review-center/snap_1").name).toBe("not-found");
    expect(parse("/reviews").name).toBe("not-found");
    expect(parse("/reviews/snap_1").name).toBe("not-found");
    const offPages = buildSidebarPages({
      modules: [], extensionPages: [], colored: false, split: false, todosSupported: true,
      messagesHome: false, stars: null, board: false, artifactsEnabled: true, externalReviewEnabled: false,
    });
    expect(offPages.some((p) => p.k === "review-center")).toBe(false);
    // web-publishing ("published") stays unaffected
    expect(offPages.some((p) => p.k === "published")).toBe(true);

    // Enabled when live hub announces both flags
    Object.assign(getState(), { conn: "online", loaded: true, features: [MODULES_FEATURE, externalReviewFeature] });
    expect(parse("/review-center")).toEqual({ name: "review-center" });
    expect(parse("/review-center/snap_1")).toEqual({ name: "review-center", id: "snap_1" });
    expect(parse("/reviews")).toEqual({ name: "review-center" });
    expect(parse("/reviews/snap_1")).toEqual({ name: "review-center", id: "snap_1" });
    const onPages = buildSidebarPages({
      modules: [], extensionPages: [], colored: false, split: false, todosSupported: true,
      messagesHome: false, stars: null, board: false, artifactsEnabled: false, externalReviewEnabled: true,
    });
    expect(onPages.some((p) => p.k === "review-center")).toBe(true);
  });
});
