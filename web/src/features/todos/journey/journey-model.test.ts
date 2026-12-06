// @vitest-environment node
import { beforeAll, describe, expect, it } from "vitest";
import { initI18n } from "../../../i18n";
import en from "../../../i18n/locales/en/todo-journey.json";
import ja from "../../../i18n/locales/ja/todo-journey.json";
import zh from "../../../i18n/locales/zh-Hans/todo-journey.json";
import { journeyEventFixture as event, journeyFixture } from "./journey-fixtures";
import {
  isMinimalJourney, journeyActionText, journeyAgeText, journeyEventText, journeyEventView, journeyReasonText, journeyStageSteps, journeyTarget, journeyWaitDetail,
} from "./journey-model";

beforeAll(async () => { await initI18n("en"); });

describe("todo journey presentation model", () => {
  it("localizes every stable event code and carries typed values", () => {
    const codes = ["created", "reopened", "seen", "start_error", "cancelled", "completed", "queued", "queued_blocker", "queued_placement", "queued_workspace", "queued_request_gate", "blocker_added", "blocker_resolved", "blocker_cancelled", "recovery_checkpoint", "recovery_attempted", "review", "review_accepted", "review_rework", "parked", "needs_user", "decision_recorded", "pr_observed", "pr_merged", "pr_conflict", "lifecycle_observed", "run_started", "run_failed", "run_finished"];
    for (const code of codes) {
      const text = journeyEventText(event(code, { attempts: 2, question: "Scope?", choice: "All", lifecycle_state: "active", review_count: 2 }));
      expect(text, code).not.toBe(`todo-journey.event_${code}`);
      expect(text.length, code).toBeGreaterThan(0);
    }
    expect(journeyEventText(event("decision_recorded", { question: "Scope?", choice: "All" }))).toContain("Scope?");
    expect(journeyEventText(event("lifecycle_observed", { lifecycle_state: "active", review_count: 3 }))).toContain("3");
    expect(journeyEventText(event("future_code"))).toBe("Journey event");
  });

  it("maps links, sessions, action copy and age without choosing an action", () => {
    const session = journeyEventView(event("run_started", { machine_id: "m", session_id: "s" }));
    expect(session.session).toEqual({ machineID: "m", sessionID: "s" });
    expect(journeyReasonText("accepted_user_check")).toContain("verification");
    expect(journeyActionText("verify_work")).toBe("Verify work");
    expect(journeyActionText("review_wait")).toBe("Review wait");
    expect(journeyReasonText("supervision_parked")).toContain("Parked");
    expect(journeyReasonText("task_waiting")).toContain("Waiting");
    expect(journeyWaitDetail({ reason: "Provider result", wake_at: "2026-12-06T14:00:00Z" })).toContain("Provider result");
    expect(journeyWaitDetail({ reason: "Provider result", wake_at: "2026-12-06T14:00:00Z" })).toContain("Wake");
    expect(journeyTarget("wait")).toBe("todo-detail-focus-chip-wait");
    expect(journeyTarget("agents")).toBe("todo-current-agents");
    expect(journeyAgeText(0)).toBe("now");
    expect(journeyAgeText(120)).toBe("2 min");
    expect(journeyAgeText(7200)).toBe("2 h");
    expect(journeyAgeText(172800)).toBe("2 d");
  });

  it("uses the server stage and hides only the minimal personal case", () => {
    const steps = journeyStageSteps(journeyFixture().progress);
    expect(steps.map((step) => step.state)).toEqual(["done", "current", "ahead", "ahead", "ahead", "ahead"]);
    expect(isMinimalJourney(journeyFixture(), true)).toBe(true);
    expect(isMinimalJourney(journeyFixture(), false)).toBe(false);
    expect(isMinimalJourney(journeyFixture({ progress: { ...journeyFixture().progress, runs: { total: 1, active: 1, succeeded: 0, failed: 0 } } }), true)).toBe(false);
    expect(isMinimalJourney(journeyFixture({ next_action: { action: "review_wait", reason: "supervision_parked", target: "wait", age_seconds: 1 } }), true)).toBe(false);
    expect(isMinimalJourney(journeyFixture(), true, true)).toBe(false);
  });

  it("keeps all three catalogs aligned by key and placeholder", () => {
    const placeholders = (text: string) => [...text.matchAll(/\{(\w+)\}/g)].map((match) => match[1]).sort();
    expect(Object.keys(zh).sort()).toEqual(Object.keys(en).sort());
    expect(Object.keys(ja).sort()).toEqual(Object.keys(en).sort());
    for (const key of Object.keys(en) as (keyof typeof en)[]) {
      expect(placeholders(zh[key]), key).toEqual(placeholders(en[key]));
      expect(placeholders(ja[key]), key).toEqual(placeholders(en[key]));
    }
  });
});
