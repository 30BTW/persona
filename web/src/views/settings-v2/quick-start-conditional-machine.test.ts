// @vitest-environment node
import { isDeepStrictEqual } from "node:util";
import { describe, expect, it } from "vitest";
import type {
  OnboardPresetConditionalRequest, OnboardPresetConditionalResponse, OnboardPresetConditionalValue,
  OnboardPresetConflict, OnboardPresetDiff, OnboardPresetId, OnboardPresetPreview,
} from "./quick-start-api";
import {
  buildConditionalApplyRequest, ConditionalMachine, initialConditionalState, PRODUCTION_CONDITIONAL_POLICY,
  reduceConditional, type ConditionalAction, type ConditionalEffect, type ConditionalPolicy, type ConditionalState,
  type MutationFailure,
} from "./quick-start-conditional-machine";

const PREVIEWS: Record<OnboardPresetId, OnboardPresetPreview> = {
  daily: {
    preset: {
      id: "daily",
      settings: [
        { key: "assistant.task_workspace_preference", value: { kind: "text", text: "prefer-existing" } },
        { key: "assistant.autopull_idle_directions", value: { kind: "boolean" } },
      ],
    },
    changes: [
      { key: "assistant.task_workspace_preference", before: { kind: "text", text: "prefer-new" }, after: { kind: "text", text: "prefer-existing" } },
      { key: "assistant.autopull_idle_directions", before: { kind: "boolean", boolean: true }, after: { kind: "boolean" } },
    ],
  },
  development: {
    preset: { id: "development", settings: [{ key: "assistant.task_workspace_preference", value: { kind: "text", text: "prefer-new" } }] },
    changes: [{ key: "assistant.task_workspace_preference", after: { kind: "text", text: "prefer-new" } }],
  },
  multi_machine: {
    preset: { id: "multi_machine", settings: [{ key: "assistant.auto_supervision_mode", value: { kind: "text", text: "all" } }] },
    changes: [{ key: "assistant.auto_supervision_mode", before: { kind: "text", text: "outcomes" }, after: { kind: "text", text: "all" } }],
  },
  read_only: {
    preset: {
      id: "read_only",
      settings: [
        { key: "assistant.readonly_mode", value: { kind: "text", text: "sandbox" } },
        { key: "assistant.autopull_idle_directions", value: { kind: "boolean" } },
      ],
    },
    changes: [
      { key: "assistant.readonly_mode", before: { kind: "text", text: "prompt" }, after: { kind: "text", text: "sandbox" } },
      { key: "assistant.autopull_idle_directions", after: { kind: "boolean" } },
    ],
  },
};

const PRESET_IDS: OnboardPresetId[] = ["daily", "development", "multi_machine", "read_only"];
const DIFF_POOL: OnboardPresetDiff[] = [
  { key: "assistant.readonly_mode", before: { kind: "text", text: "prompt" }, after: { kind: "text", text: "sandbox" } },
  { key: "assistant.readonly_mode", after: { kind: "text", text: "sandbox" } },
  { key: "assistant.task_workspace_preference", before: { kind: "text", text: "prefer-existing" }, after: { kind: "text", text: "prefer-new" } },
  { key: "assistant.task_workspace_preference", after: { kind: "text", text: "prefer-new" } },
  { key: "assistant.auto_supervision_mode", before: { kind: "text", text: "all" }, after: { kind: "text", text: "off" } },
  { key: "assistant.autopull_idle_directions", before: { kind: "boolean", boolean: true }, after: { kind: "boolean" } },
  { key: "assistant.autopull_idle_directions", after: { kind: "boolean" } },
];

const UNDO_REQUEST: OnboardPresetConditionalRequest = {
  changes: [
    { key: "assistant.readonly_mode", before: { kind: "text", text: "sandbox" }, after: { kind: "text", text: "prompt" } },
    { key: "assistant.autopull_idle_directions", before: { kind: "boolean" }, after: { kind: "unset" } },
  ],
};

const APPLIED_RESPONSE: OnboardPresetConditionalResponse = { applied: true, undo: UNDO_REQUEST };
const UNCHANGED_RESPONSE: OnboardPresetConditionalResponse = { applied: false, undo: { changes: [] } };

const CONFLICTS: OnboardPresetConflict[] = [
  { key: "assistant.readonly_mode", expected: { kind: "text", text: "prompt" }, actual: { kind: "text", text: "sandbox" } },
  { key: "assistant.autopull_idle_directions", expected: { kind: "unset" }, actual: { kind: "boolean", boolean: true } },
];

function mountedMachine(policy?: ConditionalPolicy): ConditionalMachine {
  const machine = new ConditionalMachine(policy);
  machine.dispatch({ type: "mount" });
  return machine;
}

function withPreview(machine: ConditionalMachine, presetId: OnboardPresetId = "read_only"): void {
  const gen = machine.getState().generation;
  const effects = machine.dispatch({ type: "preview", gen, presetId });
  const preview = effects.find((e) => e.type === "preview");
  if (!preview || preview.type !== "preview") throw new Error("missing preview effect");
  machine.dispatch({ type: "previewSuccess", gen, token: preview.token, preview: PREVIEWS[presetId] });
}

function supported(machine: ConditionalMachine): void {
  const gen = machine.getState().generation;
  machine.dispatch({ type: "probeStart", gen });
  machine.dispatch({ type: "probeV2", gen });
}

function readyToApply(machine: ConditionalMachine, presetId: OnboardPresetId = "read_only"): void {
  supported(machine);
  withPreview(machine, presetId);
}

function effectsOfType<T extends ConditionalEffect["type"]>(effects: ConditionalEffect[], type: T): Extract<ConditionalEffect, { type: T }>[] {
  return effects.filter((e): e is Extract<ConditionalEffect, { type: T }> => e.type === type);
}

describe("buildConditionalApplyRequest", () => {
  it("encodes before unset, text and boolean exactly like the server wire contract", () => {
    expect(buildConditionalApplyRequest(PREVIEWS.read_only)).toEqual({
      changes: [
        { key: "assistant.readonly_mode", before: { kind: "text", text: "prompt" }, after: { kind: "text", text: "sandbox" } },
        { key: "assistant.autopull_idle_directions", before: { kind: "unset" }, after: { kind: "boolean" } },
      ],
    });
    expect(buildConditionalApplyRequest(PREVIEWS.daily)).toEqual({
      changes: [
        { key: "assistant.task_workspace_preference", before: { kind: "text", text: "prefer-new" }, after: { kind: "text", text: "prefer-existing" } },
        { key: "assistant.autopull_idle_directions", before: { kind: "boolean", boolean: true }, after: { kind: "boolean" } },
      ],
    });
    expect(buildConditionalApplyRequest(PREVIEWS.development)).toEqual({
      changes: [{ key: "assistant.task_workspace_preference", before: { kind: "unset" }, after: { kind: "text", text: "prefer-new" } }],
    });
  });

  it("returns null for empty changes or invalid values", () => {
    expect(buildConditionalApplyRequest({ preset: PREVIEWS.daily.preset, changes: [] })).toBeNull();
    expect(buildConditionalApplyRequest({
      preset: PREVIEWS.daily.preset,
      changes: [{ key: "assistant.readonly_mode", after: { kind: "unset" } as unknown as OnboardPresetDiff["after"] }],
    })).toBeNull();
    expect(buildConditionalApplyRequest({
      preset: PREVIEWS.daily.preset,
      changes: [{ key: "assistant.readonly_mode", after: { kind: "text", text: "" } }],
    })).toBeNull();
  });
});

describe("ConditionalMachine production policy", () => {
  it("unlocks only for version 2 and keeps version 1, failures and stale generations locked", () => {
    const machine = mountedMachine();
    expect(machine.getState().capability).toBe("unknown");
    const gen = machine.getState().generation;

    let effects = machine.dispatch({ type: "probeStart", gen });
    expect(effects).toEqual([{ type: "probe", generation: gen }]);
    expect(machine.getState().probing).toBe(true);
    expect(machine.dispatch({ type: "probeStart", gen })).toEqual([]);
    machine.dispatch({ type: "probeV1", gen });
    expect(machine.getState().capability).toBe("unsupported");
    expect(machine.getState().probing).toBe(false);

    machine.dispatch({ type: "probeStart", gen });
    machine.dispatch({ type: "probeFail", gen });
    expect(machine.getState().capability).toBe("unsupported");

    machine.dispatch({ type: "probeStart", gen });
    machine.dispatch({ type: "probeV2", gen: gen - 1 });
    expect(machine.getState().capability).toBe("unsupported");
    expect(machine.getState().probing).toBe(true);

    machine.dispatch({ type: "probeV2", gen });
    expect(machine.getState().capability).toBe("supported");
    expect(machine.getState().probing).toBe(false);

    // A later version 1 probe locks the capability again.
    machine.dispatch({ type: "probeStart", gen });
    machine.dispatch({ type: "probeV1", gen });
    expect(machine.getState().capability).toBe("unsupported");
    effects = machine.dispatch({ type: "preview", gen, presetId: "read_only" });
    expect(effectsOfType(effects, "preview")).toHaveLength(1);
    const previewEffect = effectsOfType(effects, "preview")[0];
    machine.dispatch({ type: "previewSuccess", gen, token: previewEffect.token, preview: PREVIEWS.read_only });
    expect(machine.dispatch({ type: "apply", gen })).toEqual([]);
    expect(machine.getState().applying).toBe(false);
  });

  it("gates apply on preview, capability and single-flight and emits the exact before/after request", () => {
    const machine = mountedMachine();
    const gen = machine.getState().generation;
    withPreview(machine);
    expect(machine.dispatch({ type: "apply", gen })).toEqual([]);

    machine.dispatch({ type: "probeStart", gen });
    machine.dispatch({ type: "probeV2", gen });
    const effects = machine.dispatch({ type: "apply", gen });
    const applyEffect = effectsOfType(effects, "apply")[0];
    expect(applyEffect).toEqual({
      type: "apply",
      generation: gen,
      presetId: "read_only",
      request: {
        changes: [
          { key: "assistant.readonly_mode", before: { kind: "text", text: "prompt" }, after: { kind: "text", text: "sandbox" } },
          { key: "assistant.autopull_idle_directions", before: { kind: "unset" }, after: { kind: "boolean" } },
        ],
      },
    });
    expect(machine.getState().applying).toBe(true);
    expect(machine.getState().mutationScope).toBe("apply");
    expect(machine.dispatch({ type: "apply", gen })).toEqual([]);
    expect(machine.dispatch({ type: "undo", gen })).toEqual([]);
    expect(machine.dispatch({ type: "preview", gen, presetId: "daily" })).toEqual([]);
  });

  it("stores the server undo payload verbatim, consumes it on undo success and prevents replay", () => {
    const machine = mountedMachine();
    readyToApply(machine);
    const gen = machine.getState().generation;
    machine.dispatch({ type: "apply", gen });
    machine.dispatch({ type: "applySuccess", gen, response: APPLIED_RESPONSE });
    expect(machine.getState().applying).toBe(false);
    expect(machine.getState().preview).toBeNull();
    expect(machine.getState().selectedPreset).toBeNull();
    expect(machine.getState().applied).toEqual({ presetId: "read_only", applied: true, undo: UNDO_REQUEST });

    const undoEffects = machine.dispatch({ type: "undo", gen });
    const undoEffect = effectsOfType(undoEffects, "undo")[0];
    expect(undoEffect).toEqual({ type: "undo", generation: gen, presetId: "read_only", request: UNDO_REQUEST });
    expect(machine.dispatch({ type: "undo", gen })).toEqual([]);
    machine.dispatch({ type: "undoSuccess", gen, response: APPLIED_RESPONSE });
    expect(machine.getState().applied).toBeNull();
    expect(machine.getState().applying).toBe(false);
    expect(machine.dispatch({ type: "undo", gen })).toEqual([]);
  });

  it("keeps a no-op apply preview open and offers no undo handle", () => {
    const machine = mountedMachine();
    readyToApply(machine);
    const gen = machine.getState().generation;
    machine.dispatch({ type: "apply", gen });
    machine.dispatch({ type: "applySuccess", gen, response: UNCHANGED_RESPONSE });
    expect(machine.getState().applied).toEqual({ presetId: "read_only", applied: false, undo: null });
    expect(machine.getState().preview).toEqual(PREVIEWS.read_only);
    expect(machine.getState().selectedPreset).toBe("read_only");
    expect(machine.dispatch({ type: "undo", gen })).toEqual([]);
  });

  it("records 409 conflicts without success and requires reload before applying again", () => {
    const machine = mountedMachine();
    readyToApply(machine);
    const gen = machine.getState().generation;
    machine.dispatch({ type: "apply", gen });
    machine.dispatch({ type: "applyConflict409", gen, conflicts: CONFLICTS });
    expect(machine.getState().applied).toBeNull();
    expect(machine.getState().applying).toBe(false);
    expect(machine.getState().conflicts).toEqual({ scope: "apply", items: CONFLICTS });
    expect(machine.getState().applyFailure).toEqual({ kind: "conflict" });
    expect(machine.getState().preview).toEqual(PREVIEWS.read_only);
    expect(machine.dispatch({ type: "apply", gen })).toEqual([]);

    const reloadEffects = machine.dispatch({ type: "reload", gen });
    const reload = effectsOfType(reloadEffects, "reload")[0];
    expect(reload).toEqual({ type: "reload", generation: gen, token: machine.getState().previewToken, presetId: "read_only" });
    expect(machine.getState().conflicts).toBeNull();
    expect(machine.getState().preview).toBeNull();
    expect(machine.getState().previewLoading).toBe(true);
    machine.dispatch({ type: "previewSuccess", gen, token: reload.token, preview: PREVIEWS.daily });
    expect(machine.getState().preview).toBeNull();
    machine.dispatch({ type: "previewSuccess", gen, token: reload.token, preview: PREVIEWS.read_only });
    expect(machine.getState().preview).toEqual(PREVIEWS.read_only);
    expect(effectsOfType(machine.dispatch({ type: "apply", gen }), "apply")).toHaveLength(1);
  });

  it("records undo drift conflicts without overwriting and consumes the stale handle on reload", () => {
    const machine = mountedMachine();
    readyToApply(machine);
    const gen = machine.getState().generation;
    machine.dispatch({ type: "apply", gen });
    machine.dispatch({ type: "applySuccess", gen, response: APPLIED_RESPONSE });
    machine.dispatch({ type: "undo", gen });
    machine.dispatch({ type: "undoConflict409", gen, conflicts: CONFLICTS });
    expect(machine.getState().applied).toEqual({ presetId: "read_only", applied: true, undo: UNDO_REQUEST });
    expect(machine.getState().conflicts).toEqual({ scope: "undo", items: CONFLICTS });
    expect(machine.getState().applying).toBe(false);
    expect(machine.dispatch({ type: "undo", gen })).toEqual([]);

    const reloadEffects = machine.dispatch({ type: "reload", gen });
    expect(effectsOfType(reloadEffects, "reload")[0]).toEqual({
      type: "reload", generation: gen, token: machine.getState().previewToken, presetId: null,
    });
    expect(machine.getState().applied).toBeNull();
    expect(machine.getState().conflicts).toBeNull();
    expect(machine.dispatch({ type: "undo", gen })).toEqual([]);
  });

  it("maps apply and undo failures without any legacy apply fallback", () => {
    for (const failure of [
      { kind: "forbidden" }, { kind: "unsupported" }, { kind: "unavailable" },
      { kind: "error", message: "write failed" }, { kind: "protocol" },
    ] as MutationFailure[]) {
      const machine = mountedMachine();
      readyToApply(machine);
      const gen = machine.getState().generation;
      machine.dispatch({ type: "apply", gen });
      const effects = machine.dispatch({ type: "applyError", gen, failure });
      expect(effects.filter((e) => e.type === "legacyApply")).toEqual([]);
      const state = machine.getState();
      expect(state.applying).toBe(false);
      expect(state.conflicts).toBeNull();
      expect(state.applyFailure?.kind).toBe(failure.kind);
      if (failure.kind === "forbidden") expect(state.applyReadOnly).toBe(true);
      if (failure.kind === "unsupported") expect(state.applyUnsupported).toBe(true);
    }

    const undoMachine = mountedMachine();
    readyToApply(undoMachine);
    const gen = undoMachine.getState().generation;
    undoMachine.dispatch({ type: "apply", gen });
    undoMachine.dispatch({ type: "applySuccess", gen, response: APPLIED_RESPONSE });
    undoMachine.dispatch({ type: "undo", gen });
    const undoEffects = undoMachine.dispatch({ type: "undoError", gen, failure: { kind: "error", message: "undo failed" } });
    expect(undoEffects).toEqual([]);
    expect(undoMachine.getState().applied).toEqual({ presetId: "read_only", applied: true, undo: UNDO_REQUEST });
    expect(undoMachine.getState().applyFailure).toEqual({ kind: "error", message: "undo failed" });
  });

  it("clears dirty preview/apply/conflict state on preset switch, close, reload and offline", () => {
    const machine = mountedMachine();
    readyToApply(machine);
    const gen = machine.getState().generation;
    machine.dispatch({ type: "apply", gen });
    machine.dispatch({ type: "applyConflict409", gen, conflicts: CONFLICTS });
    expect(machine.getState().conflicts).not.toBeNull();

    const effects = machine.dispatch({ type: "preview", gen, presetId: "daily" });
    expect(effectsOfType(effects, "preview")).toHaveLength(1);
    expect(machine.getState().conflicts).toBeNull();
    expect(machine.getState().applyFailure).toBeNull();
    expect(machine.getState().preview).toBeNull();
    const token = machine.getState().previewToken;
    machine.dispatch({ type: "previewSuccess", gen, token: token - 1, preview: PREVIEWS.read_only });
    expect(machine.getState().preview).toBeNull();
    machine.dispatch({ type: "previewSuccess", gen, token, preview: PREVIEWS.daily });
    expect(machine.getState().preview).toEqual(PREVIEWS.daily);

    machine.dispatch({ type: "closePreview" });
    expect(machine.getState().selectedPreset).toBeNull();
    expect(machine.getState().preview).toBeNull();

    // Offline preserves capability but fences every in-flight response and clears transient state.
    readyToApply(machine);
    const offlineGen = machine.getState().generation;
    machine.dispatch({ type: "apply", gen: offlineGen });
    machine.dispatch({ type: "offline" });
    const state = machine.getState();
    expect(state.capability).toBe("supported");
    expect(state.applying).toBe(false);
    expect(state.preview).toBeNull();
    expect(state.applied).toBeNull();
    expect(state.conflicts).toBeNull();
    expect(state.generation).toBe(offlineGen + 1);
    expect(machine.dispatch({ type: "applySuccess", gen: offlineGen, response: APPLIED_RESPONSE })).toEqual([]);
    expect(machine.getState().applied).toBeNull();
  });

  it("makes refresh and probe single-flight and ignores stale responses after unmount/remount", () => {
    const machine = mountedMachine();
    const gen = machine.getState().generation;
    const refresh = machine.dispatch({ type: "refreshStart", gen });
    expect(effectsOfType(refresh, "refresh")).toHaveLength(1);
    expect(machine.getState().refreshing).toBe(true);
    expect(machine.dispatch({ type: "refreshStart", gen })).toEqual([]);
    machine.dispatch({ type: "refreshDone", gen });
    expect(machine.getState().refreshing).toBe(false);

    machine.dispatch({ type: "unmount" });
    const unmounted = machine.getState();
    expect(unmounted.mounted).toBe(false);
    expect(machine.dispatch({ type: "probeV2", gen })).toEqual([]);
    expect(machine.dispatch({ type: "preview", gen, presetId: "daily" })).toEqual([]);
    expect(machine.getState()).toEqual(unmounted);

    machine.dispatch({ type: "mount" });
    const remounted = machine.getState();
    expect(remounted.mounted).toBe(true);
    expect(remounted.generation).toBe(unmounted.generation + 1);
    expect(remounted.capability).toBe("unknown");
    expect(machine.dispatch({ type: "probeV2", gen: remounted.generation })).toEqual([]);
    machine.dispatch({ type: "probeStart", gen: remounted.generation });
    machine.dispatch({ type: "probeV2", gen: remounted.generation });
    expect(machine.getState().capability).toBe("supported");
  });
});

describe("conditional state machine policy", () => {
  it("production policy accepts only version 2 and never turns conflicts or failures into success or legacy writes", () => {
    expect(PRODUCTION_CONDITIONAL_POLICY.acceptProbeVersion(2)).toBe(true);
    expect(PRODUCTION_CONDITIONAL_POLICY.acceptProbeVersion(1)).toBe(false);
    expect(PRODUCTION_CONDITIONAL_POLICY.acceptProbeVersion(null)).toBe(false);
    expect(PRODUCTION_CONDITIONAL_POLICY.enforceSingleFlight).toBe(true);
    expect(PRODUCTION_CONDITIONAL_POLICY.consumeUndoOnSuccess).toBe(true);
    expect(PRODUCTION_CONDITIONAL_POLICY.classifyMutationFailure("apply", { kind: "conflict", conflicts: CONFLICTS }))
      .toEqual({ kind: "conflict", conflicts: CONFLICTS });
    expect(PRODUCTION_CONDITIONAL_POLICY.classifyMutationFailure("apply", { kind: "conflict", conflicts: [] }))
      .toEqual({ kind: "protocol" });
    expect(PRODUCTION_CONDITIONAL_POLICY.classifyMutationFailure("undo", { kind: "error", message: "x" }))
      .toEqual({ kind: "error", message: "x" });
    for (const failure of [
      { kind: "conflict", conflicts: CONFLICTS }, { kind: "error", message: "x" }, { kind: "forbidden" },
    ] as MutationFailure[]) {
      const decision = PRODUCTION_CONDITIONAL_POLICY.classifyMutationFailure("apply", failure);
      expect(decision.kind).not.toBe("legacy_apply");
      expect(decision.kind).not.toBe("success");
    }
  });

  it("keeps the initial state inert until mounted", () => {
    const initial = initialConditionalState();
    expect(initial.mounted).toBe(false);
    expect(initial.capability).toBe("unknown");
    const { state, effects } = reduceConditional(initial, { type: "probeV2", gen: 0 });
    expect(state).toBe(initial);
    expect(effects).toEqual([]);
  });
});

// ---------------------------------------------------------------------------
// Independent specification oracle and bounded seeded property test
// ---------------------------------------------------------------------------

function oracleEncodeValue(value: unknown): OnboardPresetConditionalValue | null {
  if (value === undefined || value === null) return { kind: "unset" };
  const v = value as { kind?: string; text?: string; boolean?: boolean };
  if (v.kind === "unset") return { kind: "unset" };
  if (v.kind === "text") return typeof v.text === "string" && v.text ? { kind: "text", text: v.text } : null;
  if (v.kind === "boolean") return v.boolean === true ? { kind: "boolean", boolean: true } : { kind: "boolean" };
  return null;
}

function oracleBuildRequest(preview: OnboardPresetPreview): OnboardPresetConditionalRequest | null {
  if (!preview.changes.length) return null;
  const changes: OnboardPresetConditionalRequest["changes"] = [];
  for (const diff of preview.changes) {
    const before = oracleEncodeValue(diff.before);
    const after = oracleEncodeValue(diff.after);
    if (!before || !after || after.kind === "unset") return null;
    changes.push({ key: diff.key, before, after });
  }
  return { changes };
}

function oracleDecision(failure: MutationFailure): string {
  if (failure.kind === "conflict") return failure.conflicts && failure.conflicts.length > 0 ? "conflict" : "protocol";
  if (failure.kind === "forbidden" || failure.kind === "unsupported" || failure.kind === "unavailable" || failure.kind === "protocol") {
    return failure.kind;
  }
  return "error";
}

function oracleCheck(prev: ConditionalState, action: ConditionalAction, next: ConditionalState, effects: ConditionalEffect[]): string[] {
  const v: string[] = [];
  const same = (label: string, got: unknown, want: unknown) => {
    if (!isDeepStrictEqual(got, want)) v.push(`${label}: got ${JSON.stringify(got)} want ${JSON.stringify(want)}`);
  };
  const unchanged = (label = "ignored") => {
    if (!isDeepStrictEqual(next, prev)) v.push(`${label}: state changed (${JSON.stringify(next)})`);
    if (effects.length !== 0) v.push(`${label}: emitted ${JSON.stringify(effects)}`);
  };
  const expectEffect = (want: ConditionalEffect) => same("effects", effects, [want]);

  if (action.type === "mount") {
    same("mount.mounted", next.mounted, true);
    same("mount.generation", next.generation, prev.generation + 1);
    same("mount.capability", next.capability, "unknown");
    same("mount.transient", [next.probing, next.refreshing, next.applying, next.selectedPreset, next.preview, next.applied, next.conflicts, next.applyFailure], [false, false, false, null, null, null, null, null]);
    same("mount.effects", effects, []);
    return v;
  }
  if (action.type === "unmount") {
    same("unmount.mounted", next.mounted, false);
    same("unmount.generation", next.generation, prev.generation + 1);
    same("unmount.effects", effects, []);
    return v;
  }
  if (!prev.mounted) {
    unchanged("unmounted");
    return v;
  }
  if ("gen" in action && action.gen !== prev.generation) {
    unchanged("stale generation");
    return v;
  }
  if (effects.some((e) => e.type === "legacyApply")) v.push("forbidden legacy apply effect emitted");
  if (effects.length > 1) v.push(`multiple effects emitted: ${JSON.stringify(effects)}`);
  for (const e of effects) if ("generation" in e && e.generation !== prev.generation) v.push(`effect generation mismatch: ${JSON.stringify(e)}`);

  const gen = prev.generation;
  switch (action.type) {
    case "probeStart": {
      if (prev.probing) return [...v, ...(isDeepStrictEqual(next, prev) && effects.length === 0 ? [] : ["probeStart while probing not ignored"])];
      expectEffect({ type: "probe", generation: gen });
      same("probeStart.probing", next.probing, true);
      same("probeStart.capability", next.capability, prev.capability);
      break;
    }
    case "probeV1":
    case "probeV2":
    case "probeFail": {
      same("probe.probing", next.probing, false);
      same("probe.capability", next.capability, action.type === "probeV2" ? "supported" : "unsupported");
      same("probe.effects", effects, []);
      break;
    }
    case "refreshStart": {
      if (prev.refreshing) return [...v, ...(isDeepStrictEqual(next, prev) && effects.length === 0 ? [] : ["refreshStart while refreshing not ignored"])];
      expectEffect({ type: "refresh", generation: gen });
      same("refreshStart.refreshing", next.refreshing, true);
      break;
    }
    case "refreshDone": {
      same("refreshDone.refreshing", next.refreshing, false);
      same("refreshDone.effects", effects, []);
      break;
    }
    case "preview": {
      if (prev.applying) return [...v, ...(isDeepStrictEqual(next, prev) && effects.length === 0 ? [] : ["preview while applying not ignored"])];
      const token = prev.previewToken + 1;
      expectEffect({ type: "preview", generation: gen, token, presetId: action.presetId });
      same("preview.selectedPreset", next.selectedPreset, action.presetId);
      same("preview.preview", next.preview, null);
      same("preview.previewLoading", next.previewLoading, true);
      same("preview.previewToken", next.previewToken, token);
      same("preview.previewError", next.previewError, null);
      same("preview.previewUnsupportedRoute", next.previewUnsupportedRoute, false);
      same("preview.applyFailure", next.applyFailure, null);
      same("preview.conflicts", next.conflicts, null);
      same("preview.applied", next.applied, prev.applied);
      break;
    }
    case "previewSuccess": {
      const accept = action.token === prev.previewToken && prev.previewLoading && !prev.applying && prev.selectedPreset === action.preview.preset.id;
      if (!accept) { unchanged("stale previewSuccess"); break; }
      same("previewSuccess.preview", next.preview, action.preview);
      same("previewSuccess.previewLoading", next.previewLoading, false);
      same("previewSuccess.previewError", next.previewError, null);
      same("previewSuccess.previewUnsupportedRoute", next.previewUnsupportedRoute, false);
      same("previewSuccess.effects", effects, []);
      break;
    }
    case "previewFail": {
      const accept = action.token === prev.previewToken && prev.previewLoading && !prev.applying;
      if (!accept) { unchanged("stale previewFail"); break; }
      same("previewFail.previewLoading", next.previewLoading, false);
      same("previewFail.previewError", next.previewError, action.failure);
      same("previewFail.previewUnsupportedRoute", next.previewUnsupportedRoute, action.failure.unsupportedRoute === true);
      same("previewFail.applyReadOnly", next.applyReadOnly, prev.applyReadOnly || action.failure.kind === "forbidden");
      same("previewFail.effects", effects, []);
      break;
    }
    case "closePreview": {
      if (prev.applying) { unchanged("closePreview while applying"); break; }
      same("closePreview.selectedPreset", next.selectedPreset, null);
      same("closePreview.preview", next.preview, null);
      same("closePreview.previewLoading", next.previewLoading, false);
      same("closePreview.previewError", next.previewError, null);
      same("closePreview.previewUnsupportedRoute", next.previewUnsupportedRoute, false);
      same("closePreview.applyFailure", next.applyFailure, null);
      same("closePreview.conflicts", next.conflicts, null);
      same("closePreview.previewToken", next.previewToken, prev.previewToken + 1);
      same("closePreview.applied", next.applied, prev.applied);
      same("closePreview.effects", effects, []);
      break;
    }
    case "apply": {
      const expected = prev.preview ? oracleBuildRequest(prev.preview) : null;
      const canApply = prev.capability === "supported" && !prev.applying && !prev.previewLoading && prev.selectedPreset !== null &&
        prev.preview !== null && prev.preview.preset.id === prev.selectedPreset && expected !== null && prev.conflicts === null &&
        !prev.applyReadOnly && !prev.applyUnsupported && prev.preview.can_apply !== false && prev.preview.conditional_apply !== false;
      if (!canApply) { unchanged("apply not allowed"); break; }
      expectEffect({ type: "apply", generation: gen, presetId: prev.selectedPreset!, request: expected! });
      same("apply.applying", next.applying, true);
      same("apply.mutationScope", next.mutationScope, "apply");
      same("apply.pendingPresetId", next.pendingPresetId, prev.selectedPreset);
      same("apply.previewToken", next.previewToken, prev.previewToken + 1);
      same("apply.previewLoading", next.previewLoading, false);
      same("apply.applyFailure", next.applyFailure, null);
      same("apply.conflicts", next.conflicts, null);
      same("apply.preview kept", next.preview, prev.preview);
      same("apply.selectedPreset kept", next.selectedPreset, prev.selectedPreset);
      break;
    }
    case "applySuccess": {
      if (!(prev.applying && prev.mutationScope === "apply")) { unchanged("stale applySuccess"); break; }
      same("applySuccess.applying", next.applying, false);
      same("applySuccess.mutationScope", next.mutationScope, null);
      same("applySuccess.applyFailure", next.applyFailure, null);
      same("applySuccess.conflicts", next.conflicts, null);
      same("applySuccess.effects", effects, []);
      const presetId = prev.pendingPresetId ?? prev.selectedPreset ?? prev.applied?.presetId;
      if (action.response.applied) {
        same("applySuccess.applied", next.applied, { presetId, applied: true, undo: action.response.undo.changes.length > 0 ? action.response.undo : null });
        same("applySuccess.closed", [next.selectedPreset, next.preview, next.previewLoading, next.previewError, next.previewUnsupportedRoute], [null, null, false, null, false]);
        same("applySuccess.previewToken", next.previewToken, prev.previewToken + 1);
      } else {
        same("applySuccess.applied unchanged", next.applied, { presetId, applied: false, undo: null });
        same("applySuccess.preview kept", next.preview, prev.preview);
        same("applySuccess.selectedPreset kept", next.selectedPreset, prev.selectedPreset);
      }
      break;
    }
    case "applyConflict409":
    case "applyError": {
      if (!(prev.applying && prev.mutationScope === "apply")) { unchanged("stale apply failure"); break; }
      const failure: MutationFailure = action.type === "applyConflict409"
        ? { kind: "conflict", conflicts: action.conflicts }
        : action.failure;
      const decision = oracleDecision(failure);
      same("applyFailure.applying", next.applying, false);
      same("applyFailure.mutationScope", next.mutationScope, null);
      same("applyFailure.effects", effects, []);
      if (decision === "conflict") {
        same("applyFailure.conflicts", next.conflicts, { scope: "apply", items: failure.conflicts });
        same("applyFailure.kind", next.applyFailure, { kind: "conflict" });
        same("applyFailure.preview kept", next.preview, prev.preview);
        same("applyFailure.applied unchanged", next.applied, prev.applied);
      } else {
        same("applyFailure.conflicts null", next.conflicts, null);
        same("applyFailure.kind", next.applyFailure?.kind, decision);
        same("applyFailure.applyReadOnly", next.applyReadOnly, prev.applyReadOnly || decision === "forbidden");
        same("applyFailure.applyUnsupported", next.applyUnsupported, prev.applyUnsupported || decision === "unsupported");
        same("applyFailure.applied unchanged", next.applied, prev.applied);
      }
      break;
    }
    case "undo": {
      const canUndo = prev.capability === "supported" && !prev.applying && prev.applied !== null && prev.applied.applied &&
        prev.applied.undo !== null && prev.applied.undo.changes.length > 0 && prev.conflicts === null && !prev.applyReadOnly && !prev.applyUnsupported;
      if (!canUndo) { unchanged("undo not allowed"); break; }
      expectEffect({ type: "undo", generation: gen, presetId: prev.applied!.presetId, request: prev.applied!.undo! });
      same("undo.applying", next.applying, true);
      same("undo.mutationScope", next.mutationScope, "undo");
      same("undo.pendingPresetId", next.pendingPresetId, prev.applied!.presetId);
      same("undo.cleared preview", [next.selectedPreset, next.preview, next.previewLoading, next.previewError, next.previewUnsupportedRoute], [null, null, false, null, false]);
      same("undo.previewToken", next.previewToken, prev.previewToken + 1);
      same("undo.applied kept", next.applied, prev.applied);
      break;
    }
    case "undoSuccess": {
      if (!(prev.applying && prev.mutationScope === "undo")) { unchanged("stale undoSuccess"); break; }
      same("undoSuccess.applying", next.applying, false);
      same("undoSuccess.mutationScope", next.mutationScope, null);
      same("undoSuccess.applied consumed", next.applied, null);
      same("undoSuccess.conflicts", next.conflicts, null);
      same("undoSuccess.applyFailure", next.applyFailure, null);
      same("undoSuccess.effects", effects, []);
      break;
    }
    case "undoConflict409":
    case "undoError": {
      if (!(prev.applying && prev.mutationScope === "undo")) { unchanged("stale undo failure"); break; }
      const failure: MutationFailure = action.type === "undoConflict409"
        ? { kind: "conflict", conflicts: action.conflicts }
        : action.failure;
      const decision = oracleDecision(failure);
      same("undoFailure.applying", next.applying, false);
      same("undoFailure.mutationScope", next.mutationScope, null);
      same("undoFailure.applied kept", next.applied, prev.applied);
      same("undoFailure.effects", effects, []);
      if (decision === "conflict") {
        same("undoFailure.conflicts", next.conflicts, { scope: "undo", items: failure.conflicts });
        same("undoFailure.kind", next.applyFailure, { kind: "conflict" });
      } else {
        same("undoFailure.conflicts null", next.conflicts, null);
        same("undoFailure.kind", next.applyFailure?.kind, decision);
        same("undoFailure.applyReadOnly", next.applyReadOnly, prev.applyReadOnly || decision === "forbidden");
        same("undoFailure.applyUnsupported", next.applyUnsupported, prev.applyUnsupported || decision === "unsupported");
      }
      break;
    }
    case "reload": {
      if (prev.conflicts === null || prev.applying || prev.refreshing) { unchanged("reload not allowed"); break; }
      const token = prev.previewToken + 1;
      if (prev.conflicts.scope === "apply" && prev.selectedPreset !== null) {
        expectEffect({ type: "reload", generation: gen, token, presetId: prev.selectedPreset });
        same("reload.selectedPreset kept", next.selectedPreset, prev.selectedPreset);
        same("reload.preview", next.preview, null);
        same("reload.previewLoading", next.previewLoading, true);
        same("reload.previewToken", next.previewToken, token);
        same("reload.previewError", next.previewError, null);
        same("reload.previewUnsupportedRoute", next.previewUnsupportedRoute, false);
        same("reload.conflicts", next.conflicts, null);
        same("reload.applyFailure", next.applyFailure, null);
        same("reload.applied unchanged", next.applied, prev.applied);
      } else {
        expectEffect({ type: "reload", generation: gen, token, presetId: null });
        same("reload.cleared", [next.conflicts, next.applyFailure, next.applied, next.selectedPreset, next.preview, next.previewLoading, next.previewError, next.previewUnsupportedRoute], [null, null, null, null, null, false, null, false]);
        same("reload.previewToken", next.previewToken, token);
      }
      same("reload.effects count", effects.length, 1);
      break;
    }
    case "offline": {
      same("offline.generation", next.generation, prev.generation + 1);
      same("offline.mounted", next.mounted, prev.mounted);
      same("offline.capability", next.capability, prev.capability);
      same("offline.cleared", [next.probing, next.refreshing, next.previewLoading, next.applying, next.mutationScope, next.pendingPresetId, next.selectedPreset, next.preview, next.previewError, next.previewUnsupportedRoute, next.applyFailure, next.conflicts, next.applied], [false, false, false, false, null, null, null, null, null, false, null, null, null]);
      same("offline.sticky", [next.applyReadOnly, next.applyUnsupported], [prev.applyReadOnly, prev.applyUnsupported]);
      same("offline.previewToken", next.previewToken, prev.previewToken + 1);
      same("offline.effects", effects, []);
      break;
    }
    default: {
      v.push(`unknown action ${(action as { type?: string }).type}`);
    }
  }

  // Global invariants every reachable production state must satisfy.
  if (next.applying !== (next.mutationScope !== null)) v.push("invariant: applying/mutationScope mismatch");
  if (next.conflicts !== null && next.conflicts.items.length === 0) v.push("invariant: empty conflict details");
  if (next.conflicts !== null && next.applyFailure?.kind !== "conflict") v.push("invariant: conflicts without conflict failure");
  if (next.applied !== null && next.applied.undo !== null && (!next.applied.applied || next.applied.undo.changes.length === 0)) {
    v.push("invariant: invalid undo handle");
  }
  if (next.preview !== null && next.selectedPreset !== next.preview.preset.id) v.push("invariant: preview preset mismatch");
  if (next.previewToken < prev.previewToken) v.push("invariant: preview token regressed");
  if (next.generation < prev.generation) v.push("invariant: generation regressed");
  if (next.capability !== "supported" && effects.some((e) => e.type === "apply" || e.type === "undo")) {
    v.push("invariant: mutation effect without version 2 capability");
  }
  return v;
}

function mulberry32(seed: number): () => number {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = a;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

function pick<T>(rand: () => number, items: readonly T[]): T {
  return items[Math.floor(rand() * items.length) % items.length];
}

function randomPreview(rand: () => number, presetId?: OnboardPresetId): OnboardPresetPreview {
  const id = presetId ?? pick(rand, PRESET_IDS);
  const count = 1 + Math.floor(rand() * 2);
  const changes: OnboardPresetDiff[] = [];
  for (let i = 0; i < count; i++) {
    const diff = pick(rand, DIFF_POOL);
    if (!changes.some((c) => c.key === diff.key)) changes.push(diff);
  }
  if (changes.length === 0) changes.push(DIFF_POOL[0]);
  return {
    preset: { id, settings: changes.map((c) => ({ key: c.key, value: c.after })) },
    changes,
  };
}

function randomConflicts(rand: () => number): OnboardPresetConflict[] {
  const count = 1 + Math.floor(rand() * 2);
  const out: OnboardPresetConflict[] = [];
  for (let i = 0; i < count; i++) {
    const key = pick(rand, [
      "assistant.readonly_mode", "assistant.task_workspace_preference",
      "assistant.auto_supervision_mode", "assistant.autopull_idle_directions",
    ] as const);
    const values = key === "assistant.autopull_idle_directions"
      ? [{ kind: "boolean", boolean: true }, { kind: "boolean" }, { kind: "unset" }]
      : key === "assistant.readonly_mode"
        ? [{ kind: "text", text: "prompt" }, { kind: "text", text: "sandbox" }, { kind: "unset" }]
        : key === "assistant.task_workspace_preference"
          ? [{ kind: "text", text: "prefer-existing" }, { kind: "text", text: "prefer-new" }, { kind: "unset" }]
          : [{ kind: "text", text: "all" }, { kind: "text", text: "outcomes" }, { kind: "text", text: "off" }, { kind: "unset" }];
    out.push({
      key,
      expected: pick(rand, values) as OnboardPresetConflict["expected"],
      actual: pick(rand, values) as OnboardPresetConflict["actual"],
    });
  }
  return out;
}

function randomResponse(rand: () => number): OnboardPresetConditionalResponse {
  if (rand() < 0.75) {
    return {
      applied: true,
      undo: {
        changes: [{
          key: "assistant.readonly_mode",
          before: { kind: "text", text: "sandbox" },
          after: rand() < 0.5 ? { kind: "unset" } : { kind: "text", text: "prompt" },
        }],
      },
    };
  }
  return { applied: false, undo: { changes: [] } };
}

function randomFailure(rand: () => number): MutationFailure {
  const kind = pick(rand, ["forbidden", "unsupported", "unavailable", "error", "protocol"] as const);
  return kind === "error" ? { kind, message: "write failed" } : { kind };
}

function generateAction(rand: () => number, state: ConditionalState): ConditionalAction {
  const gen = state.generation;
  const maybeGen = () => (rand() < 0.15 ? gen - 1 : gen);

  // Keep mount/unmount/offline alive in every seed, and remount promptly when unmounted.
  if (!state.mounted) return rand() < 0.7 ? { type: "mount" } : { type: "unmount" };
  const lifecycle = rand();
  if (lifecycle < 0.04) return { type: "unmount" };
  if (lifecycle < 0.06) return { type: "offline" };
  if (lifecycle < 0.09) return { type: "mount" };
  if (lifecycle < 0.11) return { type: "closePreview" };

  // Guided transitions drive the machine through its meaningful states; random actions probe stale fences.
  if (rand() < 0.65) {
    if (state.applying && rand() < 0.12) {
      return rand() < 0.5 ? { type: "apply", gen: maybeGen() } : { type: "undo", gen: maybeGen() };
    }
    if (state.applying && state.mutationScope === "apply") {
      const roll = rand();
      if (roll < 0.45) return { type: "applySuccess", gen: maybeGen(), response: randomResponse(rand) };
      if (roll < 0.75) return { type: "applyConflict409", gen: maybeGen(), conflicts: randomConflicts(rand) };
      return { type: "applyError", gen: maybeGen(), failure: randomFailure(rand) };
    }
    if (state.applying && state.mutationScope === "undo") {
      const roll = rand();
      if (roll < 0.5) return { type: "undoSuccess", gen: maybeGen(), response: randomResponse(rand) };
      if (roll < 0.8) return { type: "undoConflict409", gen: maybeGen(), conflicts: randomConflicts(rand) };
      return { type: "undoError", gen: maybeGen(), failure: randomFailure(rand) };
    }
    if (state.conflicts !== null) return { type: "reload", gen: maybeGen() };
    if (state.previewLoading && state.selectedPreset !== null) {
      return rand() < 0.8
        ? { type: "previewSuccess", gen: maybeGen(), token: state.previewToken, preview: randomPreview(rand, state.selectedPreset) }
        : { type: "previewFail", gen: maybeGen(), token: state.previewToken, failure: { kind: "error", message: "preview failed" } };
    }
    if (state.applied?.applied && state.applied.undo && !state.applying) return { type: "undo", gen: maybeGen() };
    if (state.capability !== "supported") {
      return rand() < 0.35
        ? { type: "probeStart", gen: maybeGen() }
        : rand() < 0.6
          ? { type: "probeV2", gen: maybeGen() }
          : rand() < 0.8
            ? { type: "probeV1", gen: maybeGen() }
            : { type: "probeFail", gen: maybeGen() };
    }
    if (state.probing) return { type: "probeV2", gen: maybeGen() };
    if (state.refreshing) return { type: "refreshDone", gen: maybeGen() };
    if (state.preview && state.selectedPreset === state.preview.preset.id && !state.applying) {
      return rand() < 0.75 ? { type: "apply", gen: maybeGen() } : { type: "preview", gen: maybeGen(), presetId: pick(rand, PRESET_IDS) };
    }
    return rand() < 0.7
      ? { type: "preview", gen: maybeGen(), presetId: pick(rand, PRESET_IDS) }
      : { type: "refreshStart", gen: maybeGen() };
  }

  const actions: ConditionalAction[] = [
    { type: "probeStart", gen: maybeGen() },
    { type: "probeV1", gen: maybeGen() },
    { type: "probeV2", gen: maybeGen() },
    { type: "probeFail", gen: maybeGen() },
    { type: "refreshStart", gen: maybeGen() },
    { type: "refreshDone", gen: maybeGen() },
    { type: "preview", gen: maybeGen(), presetId: pick(rand, PRESET_IDS) },
    { type: "previewSuccess", gen: maybeGen(), token: state.previewToken, preview: randomPreview(rand, state.selectedPreset ?? undefined) },
    { type: "previewFail", gen: maybeGen(), token: state.previewToken, failure: { kind: "error", message: "preview failed" } },
    { type: "apply", gen: maybeGen() },
    { type: "applySuccess", gen: maybeGen(), response: randomResponse(rand) },
    { type: "applyConflict409", gen: maybeGen(), conflicts: randomConflicts(rand) },
    { type: "applyError", gen: maybeGen(), failure: randomFailure(rand) },
    { type: "undo", gen: maybeGen() },
    { type: "undoSuccess", gen: maybeGen(), response: randomResponse(rand) },
    { type: "undoConflict409", gen: maybeGen(), conflicts: randomConflicts(rand) },
    { type: "undoError", gen: maybeGen(), failure: randomFailure(rand) },
    { type: "reload", gen: maybeGen() },
  ];
  return pick(rand, actions);
}

interface PropertyRun {
  generated: number;
  effective: number;
  effectiveByType: Record<string, number>;
  generatedByType: Record<string, number>;
  remounts: number;
  effectiveAfterRemount: number;
  violations: string[];
}

function runProperty(policy: ConditionalPolicy, seeds: number, steps: number): PropertyRun {
  const run: PropertyRun = {
    generated: 0, effective: 0, effectiveByType: {}, generatedByType: {}, remounts: 0, effectiveAfterRemount: 0, violations: [],
  };
  for (let seed = 1; seed <= seeds; seed++) {
    const rand = mulberry32(0x9e3779b9 ^ (seed * 0x85ebca6b));
    let state = initialConditionalState();
    let awaitingRemountTransition = false;
    for (let step = 0; step < steps; step++) {
      const action = generateAction(rand, state);
      const prev = state;
      const { state: next, effects } = reduceConditional(state, action, policy);
      run.generated += 1;
      run.generatedByType[action.type] = (run.generatedByType[action.type] ?? 0) + 1;
      const effective = !isDeepStrictEqual(prev, next) || effects.length > 0;
      if (effective) {
        run.effective += 1;
        run.effectiveByType[action.type] = (run.effectiveByType[action.type] ?? 0) + 1;
        if (awaitingRemountTransition && action.type !== "mount" && next.mounted) {
          run.effectiveAfterRemount += 1;
          awaitingRemountTransition = false;
        }
      }
      if (action.type === "mount" && !prev.mounted && next.mounted) {
        run.remounts += 1;
        awaitingRemountTransition = true;
      }
      const problems = oracleCheck(prev, action, next, effects);
      for (const problem of problems) {
        if (run.violations.length < 20) run.violations.push(`seed=${seed} step=${step} action=${JSON.stringify(action)}: ${problem}`);
      }
      state = next;
    }
  }
  return run;
}

describe("conditional state machine bounded seeded property test", () => {
  const SEEDS = 12;
  const STEPS = 320;

  it("validates mount/unmount/remount, probe, preview, apply, undo, conflict, error and reload transitions against an independent oracle", () => {
    const result = runProperty(PRODUCTION_CONDITIONAL_POLICY, SEEDS, STEPS);
    expect(result.violations).toEqual([]);
    // Generated actions and effective transitions are counted separately: the oracle must see real work, not no-ops.
    expect(result.generated).toBe(SEEDS * STEPS);
    expect(result.effective).toBeGreaterThan(result.generated * 0.35);
    expect(result.effective).toBeLessThanOrEqual(result.generated);
    for (const type of [
      "mount", "unmount", "probeStart", "probeV1", "probeV2", "probeFail", "refreshStart", "refreshDone",
      "preview", "previewSuccess", "previewFail", "apply", "applySuccess", "applyConflict409", "applyError",
      "undo", "undoSuccess", "undoConflict409", "undoError", "reload", "offline", "closePreview",
    ]) {
      expect(result.generatedByType[type] ?? 0, `generated ${type}`).toBeGreaterThan(0);
      expect(result.effectiveByType[type] ?? 0, `effective ${type}`).toBeGreaterThan(0);
    }
    expect(result.remounts).toBeGreaterThan(0);
    expect(result.effectiveAfterRemount).toBeGreaterThan(0);
  });

  it("rejects version 1 unlock, legacy apply fallback, missing single-flight, unconsumed undo handles and ignored or successful 409 conflicts", () => {
    const production = PRODUCTION_CONDITIONAL_POLICY;
    const mutants: [string, ConditionalPolicy][] = [
      ["version-1-unlocks", {
        ...production,
        acceptProbeVersion: (version) => version === 1 || version === 2,
      }],
      ["conflict-or-error-falls-back-to-legacy-apply", {
        ...production,
        classifyMutationFailure: (scope, failure) =>
          failure.kind === "conflict" || failure.kind === "error" || failure.kind === "unavailable"
            ? { kind: "legacy_apply" }
            : production.classifyMutationFailure(scope, failure),
      }],
      ["single-flight-removed", {
        ...production,
        enforceSingleFlight: false,
      }],
      ["undo-handle-not-consumed", {
        ...production,
        consumeUndoOnSuccess: false,
      }],
      ["conflict-details-ignored", {
        ...production,
        classifyMutationFailure: (scope, failure) =>
          failure.kind === "conflict" ? { kind: "conflict", conflicts: [] } : production.classifyMutationFailure(scope, failure),
      }],
      ["conflict-treated-as-success", {
        ...production,
        classifyMutationFailure: (scope, failure) =>
          failure.kind === "conflict" ? { kind: "success" } : production.classifyMutationFailure(scope, failure),
      }],
    ];

    const control = runProperty(production, SEEDS, STEPS);
    expect(control.violations).toEqual([]);

    for (const [name, mutant] of mutants) {
      const result = runProperty(mutant, SEEDS, STEPS);
      expect(result.violations.length, `mutant ${name} was not caught by the oracle`).toBeGreaterThan(0);
    }
  });

  it("catches each production mutant on its focused scenario", () => {
    const production = PRODUCTION_CONDITIONAL_POLICY;

    // 1. version === 1 must never unlock.
    const v1Machine = mountedMachine({ ...production, acceptProbeVersion: (v) => v === 1 || v === 2 });
    v1Machine.dispatch({ type: "probeStart", gen: v1Machine.getState().generation });
    v1Machine.dispatch({ type: "probeV1", gen: v1Machine.getState().generation });
    expect(v1Machine.getState().capability).toBe("supported");
    expect(oracleCheck(initialConditionalState(), { type: "mount" }, initialConditionalState(1, true), [])).toEqual([]);
    const v1Violations = runProperty({ ...production, acceptProbeVersion: (v) => v === 1 || v === 2 }, 1, 120);
    expect(v1Violations.violations.some((m) => m.includes("probe.capability"))).toBe(true);

    // 2. 409 and failures must not call legacy /apply.
    const legacyMachine = mountedMachine({
      ...production,
      classifyMutationFailure: () => ({ kind: "legacy_apply" }),
    });
    readyToApply(legacyMachine);
    const legacyGen = legacyMachine.getState().generation;
    legacyMachine.dispatch({ type: "apply", gen: legacyGen });
    const legacyEffects = legacyMachine.dispatch({ type: "applyConflict409", gen: legacyGen, conflicts: CONFLICTS });
    expect(legacyEffects.some((e) => e.type === "legacyApply")).toBe(true);
    const legacyViolations = runProperty({ ...production, classifyMutationFailure: () => ({ kind: "legacy_apply" }) }, 1, 120);
    expect(legacyViolations.violations.some((m) => m.includes("legacy apply"))).toBe(true);

    // 3. Removing single-flight allows concurrent apply/undo effects.
    const noLock = mountedMachine({ ...production, enforceSingleFlight: false });
    readyToApply(noLock);
    const lockGen = noLock.getState().generation;
    noLock.dispatch({ type: "apply", gen: lockGen });
    const second = noLock.dispatch({ type: "apply", gen: lockGen });
    expect(effectsOfType(second, "apply")).toHaveLength(1);
    const lockViolations = runProperty({ ...production, enforceSingleFlight: false }, 4, 240);
    expect(lockViolations.violations.length).toBeGreaterThan(0);

    // 4. Undo success must consume the handle so a second undo cannot replay it.
    const replay = mountedMachine({ ...production, consumeUndoOnSuccess: false });
    readyToApply(replay);
    const replayGen = replay.getState().generation;
    replay.dispatch({ type: "apply", gen: replayGen });
    replay.dispatch({ type: "applySuccess", gen: replayGen, response: APPLIED_RESPONSE });
    replay.dispatch({ type: "undo", gen: replayGen });
    replay.dispatch({ type: "undoSuccess", gen: replayGen, response: APPLIED_RESPONSE });
    expect(replay.getState().applied).not.toBeNull();
    expect(effectsOfType(replay.dispatch({ type: "undo", gen: replayGen }), "undo")).toHaveLength(1);
    const replayViolations = runProperty({ ...production, consumeUndoOnSuccess: false }, 1, 120);
    expect(replayViolations.violations.some((m) => m.includes("undoSuccess.applied consumed"))).toBe(true);

    // 5a. Ignoring conflict details leaves an empty or missing expected-vs-actual list.
    const ignoreDetails = runProperty({
      ...production,
      classifyMutationFailure: (scope, failure) =>
        failure.kind === "conflict" ? { kind: "conflict", conflicts: [] } : production.classifyMutationFailure(scope, failure),
    }, 1, 160);
    expect(ignoreDetails.violations.length).toBeGreaterThan(0);

    // 5b. Treating 409 as success marks a conflict as applied.
    const treatSuccess = runProperty({
      ...production,
      classifyMutationFailure: (scope, failure) =>
        failure.kind === "conflict" ? { kind: "success" } : production.classifyMutationFailure(scope, failure),
    }, 1, 160);
    expect(treatSuccess.violations.length).toBeGreaterThan(0);
  });
});
