// Lightweight ModelPill projection for the extension custom Web bundle Risk & Authorization Card (#24146).
// Kept separate from `web-bundle-review-panel.ts` (and `lib/model-panel.ts`) so FIRST_SCREEN_BUDGET stays untouched
// and the full ModelPanel chunk loads only on hover/focus/click.
import { agentId, isMarked } from "./agent-kind";
import {
  defaultReviewOption,
  reviewOptionLauncher,
  type WebBundleReviewModel,
  type WebBundleReviewOption,
  type WebBundleReviewerSelection,
} from "./extension-web-bundle";
import {
  defaultModel,
  effortOfModel,
  effortVariantBase,
  LAUNCHER_DEFAULT_MODEL_ID,
  modelName,
  withoutEffortQualifier,
  type LauncherModels,
} from "./launcher-models";
import { isOrchestratorModelId, isOrchestratorModelRow } from "./orchestrator-models";
import {
  currentModelRow,
  defaultRunsName,
  modelLabel,
  pillModel,
  type ModelList,
  type PillView,
} from "./session-models";
import { effortTitle } from "./session-actions";

const AGY_VARIANT_EFFORTS = ["low", "medium", "high", "xhigh", "max"] as const;

/** Splits an Antigravity effort-variant ID such as `gemini-4-neon-high` into `{ base, effort }`. */
export function splitAgyVariantId(id: string): { base: string; effort: string } | undefined {
  const lower = id.trim().toLowerCase();
  for (const effort of AGY_VARIANT_EFFORTS) {
    const suffix = `-${effort}`;
    if (lower.endsWith(suffix) && id.length > suffix.length) {
      return { base: id.slice(0, -suffix.length), effort };
    }
  }
  return undefined;
}

/** Resolves the engine icon/kind for a review option from server metadata, live catalog, or provider ID. */
export function reviewOptionEngine(
  option: Pick<WebBundleReviewOption, "provider" | "agent" | "direct">,
  liveList?: LauncherModels | null,
): string {
  if (option.agent?.trim()) return agentId(option.agent);
  if (liveList?.agent?.trim()) return agentId(liveList.agent);
  const bare = option.provider.startsWith("launcher.")
    ? option.provider.slice("launcher.".length).trim().toLowerCase()
    : option.provider.trim().toLowerCase();
  if (bare === "anthropic") return "claude";
  if (bare === "openai") return "codex";
  const mapped = agentId(bare);
  if (bare && isMarked(mapped)) return mapped;
  return option.direct ? "api" : "claude";
}

function pillLauncherLabel(label: string, model?: string): string | undefined {
  const trimmed = label.trim();
  if (!trimmed) return undefined;
  if (!model) return trimmed;
  const normLabel = trimmed.toLowerCase();
  const normModel = model.trim().toLowerCase();
  if (normLabel === normModel) return undefined;
  const suffix = ` · ${normModel}`;
  if (normLabel.endsWith(suffix)) {
    return trimmed.slice(0, trimmed.length - suffix.length).trim() || undefined;
  }
  return trimmed;
}

function reviewModelDisplay(
  model: WebBundleReviewModel | undefined,
  activeId: string | undefined,
  agent: string,
  direct: boolean,
): { model?: string; effort?: string } {
  if (model) {
    const variantEffort = !direct && agent === "agy"
      ? (effortVariantBase(model.id, model.default_effort) ? model.default_effort : splitAgyVariantId(model.id)?.effort)
      : undefined;
    const base = variantEffort ? effortVariantBase(model.id, variantEffort) : undefined;
    if (base && variantEffort) {
      const rawName = model.name?.trim() || model.id;
      return {
        model: rawName === model.id ? modelLabel(base) : withoutEffortQualifier(rawName),
        effort: variantEffort,
      };
    }
    return {
      model: modelName({ id: model.id, name: model.name }),
      ...(model.no_effort ? {} : model.default_effort ? { effort: model.default_effort } : {}),
    };
  }
  if (!activeId) return {};
  if (!direct && agent === "agy") {
    const split = splitAgyVariantId(activeId);
    if (split) return { model: modelLabel(split.base), effort: split.effort };
  }
  return { model: modelLabel(activeId) };
}

export type ReviewModelListLookup = (machineId: string, launcher: string) => ModelList;

/** Projects the active reviewer selection into `ModelPill`'s `PillView` (matching Persona main chat). */
export function webBundleReviewPill(
  options: readonly WebBundleReviewOption[] | undefined,
  selection: WebBundleReviewerSelection | undefined,
  listOf: ReviewModelListLookup,
): PillView | null {
  if (!options?.length) return null;
  const option = (selection ? options.find((opt) => opt.provider === selection.provider) : undefined)
    ?? defaultReviewOption(options);
  if (!option) return null;

  const launcher = reviewOptionLauncher(option);
  const entry: ModelList = launcher && option.machine_id ? listOf(option.machine_id, launcher) : {};
  const engine = reviewOptionEngine(option, entry.list);

  const liveModels = (entry.list?.models ?? []).filter(
    (m) => !(!option.direct && engine === "agy" && isOrchestratorModelRow(m)),
  );
  const optionModels = (option.models ?? []).filter(
    (m) => !(!option.direct && engine === "agy" && isOrchestratorModelId(m.id)),
  );

  const explicitModel = selection && selection.provider === option.provider ? selection.model : undefined;
  const explicitEffort = selection && selection.provider === option.provider ? selection.effort : undefined;
  const activeModelId = explicitModel || option.model || optionModels.find((m) => m.default)?.id;

  let displayModel: string | undefined;
  let displayEffort: string | undefined;

  if (liveModels.length > 0) {
    const row = currentModelRow(liveModels, activeModelId);
    const runs = !activeModelId && row?.id === LAUNCHER_DEFAULT_MODEL_ID && defaultRunsName(entry.list, option.model);
    if (runs) {
      displayModel = runs;
    } else {
      const projected = pillModel(row, activeModelId);
      displayModel = projected.model;
      displayEffort = projected.effort;
    }
    const encodedBySuffix = Boolean(effortOfModel(row, activeModelId))
      || Boolean(!option.direct && engine === "agy" && row && effortVariantBase(row.id, row.default_effort));
    if (explicitEffort && !encodedBySuffix) {
      displayEffort = explicitEffort;
    } else if (!explicitEffort && !displayEffort && (!explicitModel || explicitModel === option.model) && option.effort && !encodedBySuffix) {
      displayEffort = option.effort;
    } else if (!displayEffort && row?.default_effort && !encodedBySuffix) {
      displayEffort = row.default_effort;
    }
  } else {
    const matched = activeModelId
      ? optionModels.find((m) => m.id.toLowerCase() === activeModelId.toLowerCase())
      : optionModels.find((m) => m.default);
    const projected = reviewModelDisplay(matched, activeModelId, engine, Boolean(option.direct));
    displayModel = projected.model;
    displayEffort = projected.effort;
    const isAgyVariant = Boolean(!option.direct && engine === "agy" && activeModelId && splitAgyVariantId(activeModelId));
    if (explicitEffort && !isAgyVariant && !matched?.no_effort) {
      displayEffort = explicitEffort;
    } else if (!explicitEffort && (!explicitModel || explicitModel === option.model) && option.effort && !isAgyVariant && !matched?.no_effort) {
      displayEffort = option.effort;
    }
  }

  // When a live catalog reports a concrete default model and nothing explicit was set, keep the pill descriptive.
  if (!displayModel && liveModels.length > 0) {
    const def = defaultModel(liveModels);
    if (def && def.id !== LAUNCHER_DEFAULT_MODEL_ID) displayModel = modelName(def);
  }

  const launcherName = pillLauncherLabel(option.label, displayModel);
  const loading = Boolean(launcher && entry.loading && entry.list === undefined);
  const failed = Boolean(launcher && entry.error && entry.list === undefined && optionModels.length === 0 && !activeModelId);

  return {
    engine,
    provider: option.label,
    ...(launcherName ? { launcherName } : {}),
    ...(displayModel ? { model: displayModel } : {}),
    ...(displayEffort ? { effort: displayEffort } : {}),
    loading,
    failed,
  };
}

/** Concise one-line description of a review option (e.g. `"Codex · GPT-5.4 · Medium"`), used by Follow default. */
export function webBundleReviewSummary(
  option: WebBundleReviewOption | undefined,
  listOf: ReviewModelListLookup,
): string {
  if (!option) return "";
  const pill = webBundleReviewPill([option], undefined, listOf);
  if (!pill) return option.label;
  return [
    pill.launcherName ?? (pill.model ? undefined : pill.provider),
    pill.model,
    pill.effort ? effortTitle(pill.effort) : undefined,
  ].filter(Boolean).join(" · ");
}
