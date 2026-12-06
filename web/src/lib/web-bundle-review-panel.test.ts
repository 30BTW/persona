// Unit tests for Web bundle review ModelPill & ModelPanel projection and strict wire mapping (#24146).
import { beforeAll, describe, expect, it, vi } from "vitest";
import { initI18n } from "../i18n";
import type { WebBundleReviewOption } from "./extension-web-bundle";
import type { ModelList } from "./session-models";
import {
  webBundleReviewerFromConfig,
  webBundleReviewerWithEffort,
  webBundleReviewPanel,
} from "./web-bundle-review-panel";
import { webBundleReviewPill } from "./web-bundle-review-pill";

beforeAll(async () => {
  await initI18n("en");
});

const OPTIONS: WebBundleReviewOption[] = [
  {
    provider: "launcher.codex",
    model: "gpt-5.4",
    effort: "medium",
    label: "Codex",
    default: true,
    agent: "codex",
    machine_id: "mac-mini-1",
    models: [
      { id: "gpt-5.4", name: "GPT-5.4", efforts: ["low", "medium", "high"], default_effort: "medium", default: true },
    ],
  },
  {
    provider: "launcher.agy",
    model: "gemini-4-neon-high",
    label: "Antigravity",
    agent: "agy",
    machine_id: "mac-mini-1",
    models: [
      { id: "gemini-4-neon-low", name: "Gemini 4 Neon (Low)", no_effort: true },
      { id: "gemini-4-neon-high", name: "Gemini 4 Neon (High)", no_effort: true, default: true },
      { id: "gemini-orchestrator", name: "Gemini Orchestrator", no_effort: true },
    ],
  },
  {
    provider: "launcher.openai-direct",
    model: "gpt-5",
    label: "OpenAI Direct",
    agent: "codex",
    direct: true,
    models: [
      { id: "gpt-5", name: "GPT-5", efforts: ["none", "low", "high"], default_effort: "low", default: true },
      { id: "gpt-5-mini", name: "GPT-5 Mini", no_effort: true },
    ],
  },
];

describe("web-bundle-review-panel & pill projection", () => {
  it("projects local launchers from live modelList, filters agy Orchestrator models, and never calls listOf for direct APIs", () => {
    const listOf = vi.fn((machineId: string, launcher: string): ModelList => {
      if (machineId === "mac-mini-1" && launcher === "codex") {
        return {
          list: {
            agent: "codex",
            models: [
              { id: "gpt-5.4", name: "GPT-5.4", default: true, efforts: ["minimal", "low", "medium", "high", "ultra"], default_effort: "medium" },
              { id: "gpt-5.3-codex", name: "GPT-5.3 Codex", efforts: ["low", "medium", "high"], default_effort: "high" },
            ],
          },
        };
      }
      if (machineId === "mac-mini-1" && launcher === "agy") {
        return {
          list: {
            agent: "agy",
            models: [
              { id: "gemini-4-neon-low", name: "Gemini 4 Neon (Low)", default_effort: "low" },
              { id: "gemini-4-neon-medium", name: "Gemini 4 Neon (Medium)", default_effort: "medium" },
              { id: "gemini-4-neon-high", name: "Gemini 4 Neon (High)", default_effort: "high", default: true },
              { id: "gemini-orchestrator", name: "Gemini Orchestrator", orchestrator: { default_planner: "gemini-4-neon-high" } },
              { id: "gemini-pro-orchestrator-high", name: "Gemini Pro Orchestrator (High)" },
            ],
          },
        };
      }
      return {};
    });

    const panel = webBundleReviewPanel(OPTIONS, undefined, listOf);
    expect(panel.providers.map((p) => p.id)).toEqual([
      "launcher.codex",
      "launcher.agy",
      "launcher.openai-direct",
    ]);
    // Direct API option never invokes live machine model list lookup
    expect(listOf).toHaveBeenCalledWith("mac-mini-1", "codex");
    expect(listOf).toHaveBeenCalledWith("mac-mini-1", "agy");
    expect(listOf).not.toHaveBeenCalledWith(expect.anything(), "openai-direct");

    // Codex provider enriched from live list
    expect(panel.providers[0].models?.map((m) => m.id)).toEqual(["gpt-5.4", "gpt-5.3-codex"]);
    expect(panel.providers[0].models?.[0].efforts).toEqual(["minimal", "low", "medium", "high", "ultra"]);

    // AGY provider excludes Orchestrator models
    expect(panel.providers[1].models?.map((m) => m.id)).toEqual([
      "gemini-4-neon-low",
      "gemini-4-neon-medium",
      "gemini-4-neon-high",
    ]);

    // Direct API keeps exact server-provided models & efforts (including `none` and `no_effort`)
    expect(panel.providers[2].direct).toBe(true);
    expect(panel.providers[2].models).toEqual([
      { id: "gpt-5", name: "GPT-5", efforts: ["none", "low", "high"], defaultEffort: "low", currentDefault: true },
      { id: "gpt-5-mini", name: "GPT-5 Mini", efforts: [] },
    ]);

    expect(panel.state.current).toEqual({
      provider: "launcher.codex",
      model: "gpt-5.4",
      effort: "medium",
    });
    expect(panel.follow).toEqual({
      active: true,
      label: "Follow default",
      detail: "Codex · GPT-5.4 · Medium",
    });

    const pill = webBundleReviewPill(OPTIONS, { provider: "launcher.codex", model: "gpt-5.4", effort: "ultra" }, listOf);
    expect(pill).toMatchObject({
      engine: "codex",
      launcherName: "Codex",
      model: "GPT-5.4",
      effort: "ultra",
      loading: false,
      failed: false,
    });
  });

  it("falls back to option.models when live fetch is loading or failed, and still folds agy effort variants", () => {
    const listOf = (_mid: string, launcher: string): ModelList =>
      launcher === "codex"
        ? { loading: true }
        : { error: "Node offline" };

    const panel = webBundleReviewPanel(OPTIONS, { provider: "launcher.agy", model: "gemini-4-neon-low" }, listOf);
    expect(panel.providers[0].loading).toBe(true);
    expect(panel.providers[0].models?.map((m) => m.id)).toEqual(["gpt-5.4"]);

    expect(panel.providers[1].error).toBe("Node offline");
    // Orchestrator filtered out even in fallback option.models, and sibling agy variants carry inferred defaultEffort
    expect(panel.providers[1].models).toEqual([
      { id: "gemini-4-neon-low", name: "Gemini 4 Neon (Low)", efforts: [], defaultEffort: "low" },
      { id: "gemini-4-neon-high", name: "Gemini 4 Neon (High)", efforts: [], defaultEffort: "high", currentDefault: true },
    ]);
    // Current state for agy variant model omits effort (effort is encoded in model ID)
    expect(panel.state.current).toEqual({
      provider: "launcher.agy",
      model: "gemini-4-neon-low",
    });
    expect(panel.follow?.active).toBe(false);

    // Pill formats agy effort-variant cleanly as `Antigravity · Gemini 4 Neon · Low`
    const agyPill = webBundleReviewPill(OPTIONS, { provider: "launcher.agy", model: "gemini-4-neon-low" }, listOf);
    expect(agyPill).toMatchObject({
      engine: "agy",
      launcherName: "Antigravity",
      model: "Gemini 4 Neon",
      effort: "low",
    });
  });

  it("maps ModelPanel picks and effort patches to strict server-valid selections across all engines", () => {
    const emptyListOf = (): ModelList => ({});

    // Codex explicit pick
    expect(
      webBundleReviewerFromConfig({ provider: "launcher.codex", model: "gpt-5.4", effort: "high" }, OPTIONS, emptyListOf),
    ).toEqual({ provider: "launcher.codex", model: "gpt-5.4", effort: "high" });

    // Antigravity variant pick never sends a duplicate `effort` field and blocks Orchestrator IDs
    expect(
      webBundleReviewerFromConfig({ provider: "launcher.agy", model: "gemini-4-neon-high", effort: "high" }, OPTIONS, emptyListOf),
    ).toEqual({ provider: "launcher.agy", model: "gemini-4-neon-high" });
    expect(
      webBundleReviewerFromConfig({ provider: "launcher.agy", model: "gemini-orchestrator" }, OPTIONS, emptyListOf),
    ).toBeNull();

    // Direct API pick accepts `none` and `off` efforts
    expect(
      webBundleReviewerFromConfig({ provider: "launcher.openai-direct", model: "gpt-5", effort: "none" }, OPTIONS, emptyListOf),
    ).toEqual({ provider: "launcher.openai-direct", model: "gpt-5", effort: "none" });
    // Direct API model with no effort omits effort
    expect(
      webBundleReviewerFromConfig({ provider: "launcher.openai-direct", model: "gpt-5-mini" }, OPTIONS, emptyListOf),
    ).toEqual({ provider: "launcher.openai-direct", model: "gpt-5-mini" });

    // Synthetic `default` model omits `model` so Hub uses provider default
    expect(
      webBundleReviewerFromConfig({ provider: "launcher.codex", model: "default" }, OPTIONS, emptyListOf),
    ).toEqual({ provider: "launcher.codex" });

    // Live effort edit on current model
    expect(
      webBundleReviewerWithEffort({ provider: "launcher.codex", model: "gpt-5.4", effort: "medium" }, "ultra", OPTIONS, emptyListOf),
    ).toEqual({ provider: "launcher.codex", model: "gpt-5.4", effort: "ultra" });
    // Clearing effort removes it cleanly
    expect(
      webBundleReviewerWithEffort({ provider: "launcher.codex", model: "gpt-5.4", effort: "high" }, "", OPTIONS, emptyListOf),
    ).toEqual({ provider: "launcher.codex", model: "gpt-5.4" });
    // Invalid effort for engine rejected
    expect(
      webBundleReviewerWithEffort({ provider: "launcher.codex", model: "gpt-5.4" }, "bypassPermissions", OPTIONS, emptyListOf),
    ).toBeNull();
  });
});
