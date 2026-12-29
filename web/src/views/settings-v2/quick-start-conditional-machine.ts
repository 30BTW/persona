// Pure state machine for Quick Start conditional preset apply and precise undo.
// The production policy is the single security gate: only GET .../conditional-apply -> 200 {"version":2}
// unlocks writes, conflicts are never treated as success, and the server undo payload is sent back unchanged
// and consumed after one successful undo. Tests inject policy mutants to prove the oracle catches each bypass.
import type {
  OnboardPresetConditionalRequest, OnboardPresetConditionalResponse, OnboardPresetConditionalValue,
  OnboardPresetConflict, OnboardPresetId, OnboardPresetPreview, OnboardPresetValue,
} from "./quick-start-api";

export type ConditionalCapability = "unknown" | "supported" | "unsupported";
export type MutationScope = "apply" | "undo";
export type MutationFailureKind = "conflict" | "forbidden" | "unsupported" | "unavailable" | "error" | "protocol";

export interface MutationFailure {
  kind: MutationFailureKind;
  conflicts?: OnboardPresetConflict[];
  message?: string;
}

export type MutationFailureDecision =
  | { kind: "conflict"; conflicts: OnboardPresetConflict[] }
  | { kind: "forbidden" }
  | { kind: "unsupported" }
  | { kind: "unavailable" }
  | { kind: "protocol" }
  | { kind: "error"; message?: string }
  | { kind: "success" }
  | { kind: "legacy_apply" };

export interface ConditionalPolicy {
  readonly acceptProbeVersion: (version: number | null) => boolean;
  readonly classifyMutationFailure: (scope: MutationScope, failure: MutationFailure) => MutationFailureDecision;
  readonly enforceSingleFlight: boolean;
  readonly consumeUndoOnSuccess: boolean;
}

export const PRODUCTION_CONDITIONAL_POLICY: ConditionalPolicy = {
  acceptProbeVersion: (version) => version === 2,
  classifyMutationFailure: (_scope, failure) => {
    if (failure.kind === "conflict") {
      return failure.conflicts && failure.conflicts.length > 0
        ? { kind: "conflict", conflicts: failure.conflicts }
        : { kind: "protocol" };
    }
    switch (failure.kind) {
      case "forbidden": return { kind: "forbidden" };
      case "unsupported": return { kind: "unsupported" };
      case "unavailable": return { kind: "unavailable" };
      case "protocol": return { kind: "protocol" };
      default: return { kind: "error", ...(failure.message ? { message: failure.message } : {}) };
    }
  },
  enforceSingleFlight: true,
  consumeUndoOnSuccess: true,
};

export interface PreviewFailure {
  kind: "forbidden" | "unsupported" | "unavailable" | "protocol" | "error";
  message?: string;
  unsupportedRoute?: boolean;
}

export interface AppliedFeedback {
  presetId: OnboardPresetId;
  applied: boolean;
  undo: OnboardPresetConditionalRequest | null;
}

export interface ConflictState {
  scope: MutationScope;
  items: OnboardPresetConflict[];
}

export interface FailureState {
  kind: MutationFailureKind;
  message?: string;
}

export interface ConditionalState {
  generation: number;
  mounted: boolean;
  capability: ConditionalCapability;
  probing: boolean;
  refreshing: boolean;
  selectedPreset: OnboardPresetId | null;
  preview: OnboardPresetPreview | null;
  previewToken: number;
  previewLoading: boolean;
  previewError: PreviewFailure | null;
  previewUnsupportedRoute: boolean;
  applying: boolean;
  mutationScope: MutationScope | null;
  pendingPresetId: OnboardPresetId | null;
  applyFailure: FailureState | null;
  conflicts: ConflictState | null;
  applyReadOnly: boolean;
  applyUnsupported: boolean;
  applied: AppliedFeedback | null;
}

export type ConditionalAction =
  | { type: "mount" }
  | { type: "unmount" }
  | { type: "offline" }
  | { type: "closePreview" }
  | { type: "probeStart"; gen: number }
  | { type: "probeV1"; gen: number }
  | { type: "probeV2"; gen: number }
  | { type: "probeFail"; gen: number }
  | { type: "refreshStart"; gen: number }
  | { type: "refreshDone"; gen: number }
  | { type: "preview"; gen: number; presetId: OnboardPresetId }
  | { type: "previewSuccess"; gen: number; token: number; preview: OnboardPresetPreview }
  | { type: "previewFail"; gen: number; token: number; failure: PreviewFailure }
  | { type: "apply"; gen: number }
  | { type: "applySuccess"; gen: number; response: OnboardPresetConditionalResponse }
  | { type: "applyConflict409"; gen: number; conflicts: OnboardPresetConflict[] }
  | { type: "applyError"; gen: number; failure: MutationFailure }
  | { type: "undo"; gen: number }
  | { type: "undoSuccess"; gen: number; response: OnboardPresetConditionalResponse }
  | { type: "undoConflict409"; gen: number; conflicts: OnboardPresetConflict[] }
  | { type: "undoError"; gen: number; failure: MutationFailure }
  | { type: "reload"; gen: number };

export type ConditionalEffect =
  | { type: "probe"; generation: number }
  | { type: "refresh"; generation: number }
  | { type: "preview"; generation: number; token: number; presetId: OnboardPresetId }
  | { type: "apply"; generation: number; presetId: OnboardPresetId; request: OnboardPresetConditionalRequest }
  | { type: "undo"; generation: number; presetId: OnboardPresetId; request: OnboardPresetConditionalRequest }
  | { type: "reload"; generation: number; token: number; presetId: OnboardPresetId | null }
  // Mutation-test sentinel only: the production policy never returns this decision.
  | { type: "legacyApply"; generation: number; scope: MutationScope };

export interface ConditionalTransition {
  state: ConditionalState;
  effects: ConditionalEffect[];
}

export function initialConditionalState(generation = 0, mounted = false): ConditionalState {
  return {
    generation,
    mounted,
    capability: "unknown",
    probing: false,
    refreshing: false,
    selectedPreset: null,
    preview: null,
    previewToken: 0,
    previewLoading: false,
    previewError: null,
    previewUnsupportedRoute: false,
    applying: false,
    mutationScope: null,
    pendingPresetId: null,
    applyFailure: null,
    conflicts: null,
    applyReadOnly: false,
    applyUnsupported: false,
    applied: null,
  };
}

function encodeConditionalValue(
  value: OnboardPresetValue | OnboardPresetConditionalValue | undefined,
): OnboardPresetConditionalValue | null {
  if (!value) return { kind: "unset" };
  if (value.kind === "unset") return { kind: "unset" };
  if (value.kind === "text") return typeof value.text === "string" && value.text.length > 0 ? { kind: "text", text: value.text } : null;
  if (value.kind === "boolean") return value.boolean === true ? { kind: "boolean", boolean: true } : { kind: "boolean" };
  return null;
}

// Exact wire payload for POST /assistant/onboard-presets/conditional-apply: only changes with before/after.
export function buildConditionalApplyRequest(preview: OnboardPresetPreview): OnboardPresetConditionalRequest | null {
  if (preview.changes.length === 0) return null;
  const changes: OnboardPresetConditionalRequest["changes"] = [];
  const seen = new Set<string>();
  for (const diff of preview.changes) {
    if (seen.has(diff.key)) return null;
    seen.add(diff.key);
    const before = encodeConditionalValue(diff.before);
    const after = encodeConditionalValue(diff.after);
    if (!before || !after || after.kind === "unset") return null;
    changes.push({ key: diff.key, before, after });
  }
  return { changes };
}

function mutationFailureState(
  state: ConditionalState,
  scope: MutationScope,
  failure: MutationFailure,
  effects: ConditionalEffect[],
  policy: ConditionalPolicy,
): ConditionalState {
  const decision = policy.classifyMutationFailure(scope, failure);
  const base: ConditionalState = { ...state, applying: false, mutationScope: null, pendingPresetId: null };
  switch (decision.kind) {
    case "legacy_apply":
      effects.push({ type: "legacyApply", generation: state.generation, scope });
      return {
        ...base,
        applyFailure: { kind: "error", ...(failure.message ? { message: failure.message } : {}) },
        conflicts: null,
      };
    case "conflict":
      return { ...base, conflicts: { scope, items: decision.conflicts }, applyFailure: { kind: "conflict" } };
    case "success": {
      if (scope === "apply") {
        const presetId = state.pendingPresetId ?? state.selectedPreset ?? state.applied?.presetId;
        return {
          ...base,
          applyFailure: null,
          conflicts: null,
          selectedPreset: null,
          preview: null,
          previewLoading: false,
          previewError: null,
          previewUnsupportedRoute: false,
          previewToken: state.previewToken + 1,
          ...(presetId ? { applied: { presetId, applied: true, undo: null } } : {}),
        };
      }
      return {
        ...base,
        applyFailure: null,
        conflicts: null,
        ...(policy.consumeUndoOnSuccess ? { applied: null } : {}),
      };
    }
    case "forbidden":
      return { ...base, applyReadOnly: true, applyFailure: { kind: "forbidden" }, conflicts: null };
    case "unsupported":
      return { ...base, applyUnsupported: true, applyFailure: { kind: "unsupported" }, conflicts: null };
    case "unavailable":
    case "protocol":
      return { ...base, applyFailure: { kind: decision.kind }, conflicts: null };
    case "error":
      return {
        ...base,
        applyFailure: { kind: "error", ...(decision.message ? { message: decision.message } : {}) },
        conflicts: null,
      };
  }
}

export function reduceConditional(
  state: ConditionalState,
  action: ConditionalAction,
  policy: ConditionalPolicy = PRODUCTION_CONDITIONAL_POLICY,
): ConditionalTransition {
  const unchanged: ConditionalTransition = { state, effects: [] };

  if (action.type === "mount") {
    return { state: initialConditionalState(state.generation + 1, true), effects: [] };
  }
  if (action.type === "unmount") {
    return { state: initialConditionalState(state.generation + 1, false), effects: [] };
  }
  if (!state.mounted) return unchanged;

  if (action.type === "offline") {
    return {
      state: {
        ...state,
        generation: state.generation + 1,
        probing: false,
        refreshing: false,
        previewToken: state.previewToken + 1,
        selectedPreset: null,
        preview: null,
        previewLoading: false,
        previewError: null,
        previewUnsupportedRoute: false,
        applying: false,
        mutationScope: null,
        pendingPresetId: null,
        applyFailure: null,
        conflicts: null,
        applied: null,
      },
      effects: [],
    };
  }
  if (action.type === "closePreview") {
    if (state.applying) return unchanged;
    return {
      state: {
        ...state,
        selectedPreset: null,
        preview: null,
        previewLoading: false,
        previewError: null,
        previewUnsupportedRoute: false,
        applyFailure: null,
        conflicts: null,
        previewToken: state.previewToken + 1,
      },
      effects: [],
    };
  }
  if (action.gen !== state.generation) return unchanged;

  const effects: ConditionalEffect[] = [];
  switch (action.type) {
    case "probeStart": {
      if (state.probing) return unchanged;
      effects.push({ type: "probe", generation: state.generation });
      return { state: { ...state, probing: true }, effects };
    }
    case "probeV1":
    case "probeV2":
    case "probeFail": {
      const version = action.type === "probeV1" ? 1 : action.type === "probeV2" ? 2 : null;
      return {
        state: {
          ...state,
          probing: false,
          capability: policy.acceptProbeVersion(version) ? "supported" : "unsupported",
        },
        effects: [],
      };
    }
    case "refreshStart": {
      if (state.refreshing) return unchanged;
      effects.push({ type: "refresh", generation: state.generation });
      return { state: { ...state, refreshing: true }, effects };
    }
    case "refreshDone": {
      return { state: { ...state, refreshing: false }, effects: [] };
    }
    case "preview": {
      if (state.applying) return unchanged;
      const token = state.previewToken + 1;
      effects.push({ type: "preview", generation: state.generation, token, presetId: action.presetId });
      return {
        state: {
          ...state,
          selectedPreset: action.presetId,
          preview: null,
          previewLoading: true,
          previewToken: token,
          previewError: null,
          previewUnsupportedRoute: false,
          applyFailure: null,
          conflicts: null,
        },
        effects,
      };
    }
    case "previewSuccess": {
      if (action.token !== state.previewToken || !state.previewLoading || state.applying ||
        state.selectedPreset !== action.preview.preset.id) return unchanged;
      return {
        state: {
          ...state,
          preview: action.preview,
          previewLoading: false,
          previewError: null,
          previewUnsupportedRoute: false,
        },
        effects: [],
      };
    }
    case "previewFail": {
      if (action.token !== state.previewToken || !state.previewLoading || state.applying) return unchanged;
      return {
        state: {
          ...state,
          previewLoading: false,
          previewError: action.failure,
          previewUnsupportedRoute: action.failure.unsupportedRoute === true,
          applyReadOnly: state.applyReadOnly || action.failure.kind === "forbidden",
        },
        effects: [],
      };
    }
    case "apply": {
      const request = state.preview ? buildConditionalApplyRequest(state.preview) : null;
      const canApply = state.capability === "supported" && (!policy.enforceSingleFlight || !state.applying) && !state.previewLoading &&
        state.selectedPreset !== null && state.preview !== null &&
        state.preview.preset.id === state.selectedPreset && request !== null && state.conflicts === null &&
        !state.applyReadOnly && !state.applyUnsupported &&
        state.preview.can_apply !== false && state.preview.conditional_apply !== false;
      if (!canApply || !request || !state.selectedPreset) return unchanged;
      effects.push({ type: "apply", generation: state.generation, presetId: state.selectedPreset, request });
      return {
        state: {
          ...state,
          applying: true,
          mutationScope: "apply",
          pendingPresetId: state.selectedPreset,
          previewToken: state.previewToken + 1,
          previewLoading: false,
          applyFailure: null,
          conflicts: null,
        },
        effects,
      };
    }
    case "applySuccess": {
      if (!(state.applying && state.mutationScope === "apply")) return unchanged;
      const presetId = state.pendingPresetId ?? state.selectedPreset ?? state.applied?.presetId;
      const base: ConditionalState = {
        ...state,
        applying: false,
        mutationScope: null,
        pendingPresetId: null,
        applyFailure: null,
        conflicts: null,
      };
      if (action.response.applied) {
        return {
          state: {
            ...base,
            selectedPreset: null,
            preview: null,
            previewLoading: false,
            previewError: null,
            previewUnsupportedRoute: false,
            previewToken: state.previewToken + 1,
            ...(presetId ? {
              applied: {
                presetId,
                applied: true,
                undo: action.response.undo.changes.length > 0 ? action.response.undo : null,
              },
            } : { applied: null }),
          },
          effects: [],
        };
      }
      return {
        state: {
          ...base,
          ...(presetId ? { applied: { presetId, applied: false, undo: null } } : { applied: null }),
        },
        effects: [],
      };
    }
    case "applyConflict409":
      if (!(state.applying && state.mutationScope === "apply")) return unchanged;
      return {
        state: mutationFailureState(state, "apply", { kind: "conflict", conflicts: action.conflicts }, effects, policy),
        effects,
      };
    case "applyError":
      if (!(state.applying && state.mutationScope === "apply")) return unchanged;
      return { state: mutationFailureState(state, "apply", action.failure, effects, policy), effects };
    case "undo": {
      const canUndo = state.capability === "supported" && (!policy.enforceSingleFlight || !state.applying) && state.applied !== null &&
        state.applied.applied && state.applied.undo !== null && state.applied.undo.changes.length > 0 &&
        state.conflicts === null && !state.applyReadOnly && !state.applyUnsupported;
      if (!canUndo || !state.applied?.undo) return unchanged;
      effects.push({
        type: "undo",
        generation: state.generation,
        presetId: state.applied.presetId,
        request: state.applied.undo,
      });
      return {
        state: {
          ...state,
          applying: true,
          mutationScope: "undo",
          pendingPresetId: state.applied.presetId,
          selectedPreset: null,
          preview: null,
          previewLoading: false,
          previewError: null,
          previewUnsupportedRoute: false,
          previewToken: state.previewToken + 1,
          applyFailure: null,
          conflicts: null,
        },
        effects,
      };
    }
    case "undoSuccess": {
      if (!(state.applying && state.mutationScope === "undo")) return unchanged;
      return {
        state: {
          ...state,
          applying: false,
          mutationScope: null,
          pendingPresetId: null,
          applyFailure: null,
          conflicts: null,
          applied: policy.consumeUndoOnSuccess ? null : state.applied,
        },
        effects: [],
      };
    }
    case "undoConflict409":
      if (!(state.applying && state.mutationScope === "undo")) return unchanged;
      return {
        state: mutationFailureState(state, "undo", { kind: "conflict", conflicts: action.conflicts }, effects, policy),
        effects,
      };
    case "undoError":
      if (!(state.applying && state.mutationScope === "undo")) return unchanged;
      return { state: mutationFailureState(state, "undo", action.failure, effects, policy), effects };
    case "reload": {
      if (state.conflicts === null || state.applying || state.refreshing) return unchanged;
      const token = state.previewToken + 1;
      if (state.conflicts.scope === "apply" && state.selectedPreset !== null) {
        effects.push({ type: "reload", generation: state.generation, token, presetId: state.selectedPreset });
        return {
          state: {
            ...state,
            preview: null,
            previewLoading: true,
            previewToken: token,
            previewError: null,
            previewUnsupportedRoute: false,
            conflicts: null,
            applyFailure: null,
          },
          effects,
        };
      }
      effects.push({ type: "reload", generation: state.generation, token, presetId: null });
      return {
        state: {
          ...state,
          conflicts: null,
          applyFailure: null,
          applied: null,
          selectedPreset: null,
          preview: null,
          previewLoading: false,
          previewError: null,
          previewUnsupportedRoute: false,
          previewToken: token,
        },
        effects,
      };
    }
    default:
      return unchanged;
  }
}

export class ConditionalMachine {
  private state: ConditionalState;
  private readonly listeners = new Set<() => void>();

  constructor(private readonly policy: ConditionalPolicy = PRODUCTION_CONDITIONAL_POLICY) {
    this.state = initialConditionalState();
  }

  getState = (): ConditionalState => this.state;

  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    return () => { this.listeners.delete(listener); };
  };

  dispatch(action: ConditionalAction): ConditionalEffect[] {
    const result = reduceConditional(this.state, action, this.policy);
    if (result.state !== this.state) {
      this.state = result.state;
      this.listeners.forEach((listener) => listener());
    }
    return result.effects;
  }
}
