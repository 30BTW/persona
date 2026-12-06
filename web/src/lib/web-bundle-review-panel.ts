// Pure projection & wire mapping between `WebBundleReviewOption[]` and Persona's shared `ModelPanel` (#24146).
// Imported only by the lazy `WebBundleReviewModelPanel` chunk so FIRST_SCREEN_BUDGET stays untouched.
import { t } from "../i18n";
import {
  defaultReviewOption,
  isDefaultReviewerSelection,
  reviewOptionLauncher,
  serializeReviewerSelection,
  type WebBundleReviewModel,
  type WebBundleReviewOption,
  type WebBundleReviewerSelection,
} from "./extension-web-bundle";
import {
  ALL_EFFORTS,
  defaultModel,
  effortOfModel,
  effortVariantBase,
  LAUNCHER_DEFAULT_MODEL_ID,
  modelName,
  type AgentModel,
  type LauncherModels,
} from "./launcher-models";
import { localizeModelDescription } from "./model-copy";
import { validModelId } from "./model-id";
import {
  cleanSetup,
  followDefaultRow,
  type PanelConfig,
  type PanelModel,
  type PanelProvider,
  type PanelState,
} from "./model-panel";
import { isOrchestratorModelId, isOrchestratorModelRow } from "./orchestrator-models";
import { quotaReset } from "./quota";
import { currentModelRow, defaultRunsName, modelLabel, type ModelList } from "./session-models";
import {
  reviewOptionEngine,
  splitAgyVariantId,
  webBundleReviewSummary,
  type ReviewModelListLookup,
} from "./web-bundle-review-pill";

const LOCAL_DEFAULT_EFFORTS = new Set(["low", "medium", "high", "xhigh", "max"]);
const CODEX_RUN_EFFORTS = new Set(["minimal", "low", "medium", "high", "xhigh", "max", "ultra"]);
const API_RUN_EFFORTS = new Set(["off", "none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra"]);

/** Matches `proto.ValidModelRunEffort` (local launchers) and `webbundlereview.validAPIEffort` (direct APIs). */
export function validReviewEffort(agent: string, direct: boolean, effort: string): boolean {
  if (!effort) return false;
  if (direct) return API_RUN_EFFORTS.has(effort);
  if (agent === "codex" || agent === "traex") return CODEX_RUN_EFFORTS.has(effort);
  return LOCAL_DEFAULT_EFFORTS.has(effort);
}

function filterEfforts(efforts: readonly string[] | undefined, agent: string, direct: boolean): string[] {
  if (!efforts?.length) return [];
  const seen = new Set<string>();
  const out: string[] = [];
  for (const effort of efforts) {
    if (validReviewEffort(agent, direct, effort) && !seen.has(effort)) {
      seen.add(effort);
      out.push(effort);
    }
  }
  return out;
}

function mapLiveModel(
  m: AgentModel,
  option: WebBundleReviewOption,
  agent: string,
  liveList: LauncherModels,
): PanelModel {
  const isAgyVariant = agent === "agy" && Boolean(effortVariantBase(m.id, m.default_effort));
  const rawEfforts = m.efforts ?? (m.custom && agent === "claude" ? ALL_EFFORTS : []);
  const efforts = filterEfforts(rawEfforts, agent, false);
  const baseRow: PanelModel = {
    id: m.id,
    name: modelName(m),
    efforts,
  };
  if (m.description) baseRow.description = localizeModelDescription(m.description);
  if (m.resolved) baseRow.resolved = m.resolved;
  if (m.aliases?.length) baseRow.aliases = m.aliases;
  if (m.default_effort && (isAgyVariant || efforts.includes(m.default_effort) || (efforts.length === 0 && validReviewEffort(agent, false, m.default_effort)))) {
    baseRow.defaultEffort = m.default_effort;
  }
  if (m.custom) baseRow.custom = true;
  if (m.edge_tier) baseRow.edgeTier = m.edge_tier;
  const isCurrentDefault = option.model
    ? m.id.toLowerCase() === option.model.toLowerCase()
    : Boolean(m.default && !m.custom);
  if (isCurrentDefault) baseRow.currentDefault = true;

  const row = m.id === LAUNCHER_DEFAULT_MODEL_ID
    ? followDefaultRow(baseRow, defaultRunsName(liveList, option.model), { own: Boolean(m.default && !option.model), setting: Boolean(option.model) })
    : baseRow;

  const limits = liveList.unavailable_models;
  if (limits && Object.prototype.hasOwnProperty.call(limits, m.id)) {
    const reset = limits[m.id];
    row.unavailable = [
      t("ui-modelpanel.quota_exhausted"),
      reset && t("ui-modelpanel.quota_reset_estimate", { reset: quotaReset(reset) }),
    ].filter(Boolean).join(" · ");
  }
  return row;
}

function mapOptionModels(
  option: WebBundleReviewOption,
  agent: string,
): PanelModel[] {
  const direct = Boolean(option.direct);
  const rawModels: WebBundleReviewModel[] = (option.models ?? []).filter(
    (m) => validModelId(m.id) && !(!direct && agent === "agy" && isOrchestratorModelId(m.id)),
  );

  // For Antigravity fallback lists where server `no_effort: true` cleared `default_effort`,
  // detect multi-level variant groups (e.g. `gemini-4-neon-low` + `gemini-4-neon-high`) so `ModelPanel` folds them.
  const agyBaseCounts = new Map<string, number>();
  if (!direct && agent === "agy") {
    for (const m of rawModels) {
      const split = splitAgyVariantId(m.id);
      if (split) {
        const key = split.base.toLowerCase();
        agyBaseCounts.set(key, (agyBaseCounts.get(key) ?? 0) + 1);
      }
    }
  }

  const mapped: PanelModel[] = rawModels.map((m) => {
    const split = !direct && agent === "agy" ? splitAgyVariantId(m.id) : undefined;
    const groupedAgyVariant = Boolean(split && (agyBaseCounts.get(split.base.toLowerCase()) ?? 0) >= 2);
    const efforts = m.no_effort ? [] : filterEfforts(m.efforts, agent, direct);
    const explicitDefault = !m.no_effort && m.default_effort && validReviewEffort(agent, direct, m.default_effort)
      ? m.default_effort
      : undefined;
    const defaultEffort = explicitDefault ?? (groupedAgyVariant ? split?.effort : undefined);
    const row: PanelModel = {
      id: m.id,
      name: modelName({ id: m.id, name: m.name }),
      efforts,
    };
    if (defaultEffort) row.defaultEffort = defaultEffort;
    if (m.default || (option.model && m.id.toLowerCase() === option.model.toLowerCase())) {
      row.currentDefault = true;
    }
    return row;
  });

  if (mapped.length > 0) return mapped;

  if (option.model && validModelId(option.model) && !(!direct && agent === "agy" && isOrchestratorModelId(option.model))) {
    const validEffort = option.effort && validReviewEffort(agent, direct, option.effort) ? option.effort : undefined;
    return [{
      id: option.model,
      name: modelLabel(option.model),
      efforts: validEffort ? [validEffort] : [],
      ...(validEffort ? { defaultEffort: validEffort } : {}),
      currentDefault: true,
    }];
  }

  return [{
    id: LAUNCHER_DEFAULT_MODEL_ID,
    name: t("lib-new-agent-panel.follow_launcher"),
    efforts: [],
    providerDefault: true,
  }];
}

function isAgyVariantPanelModel(agent: string, direct: boolean, model: PanelModel | undefined): boolean {
  return Boolean(!direct && agent === "agy" && model && effortVariantBase(model.id, model.defaultEffort));
}

export interface WebBundleReviewPanelData {
  providers: PanelProvider[];
  state: PanelState;
  follow?: {
    active: boolean;
    label: string;
    detail?: string;
  };
}

/**
 * Builds the `ModelPanel` providers, state, and "Follow default" row strictly from Hub-offered `review_options`.
 * Local launchers (`machine_id` present and `!direct`) enrich their models from live `modelList(..., "assistant")`
 * and fall back to `option.models` while loading or if live fetch fails/returns empty.
 */
export function webBundleReviewPanel(
  options: readonly WebBundleReviewOption[],
  selection: WebBundleReviewerSelection | undefined,
  listOf: ReviewModelListLookup,
): WebBundleReviewPanelData {
  const providers: PanelProvider[] = options.map((option) => {
    const launcher = reviewOptionLauncher(option);
    const entry: ModelList = launcher && option.machine_id ? listOf(option.machine_id, launcher) : {};
    const engine = reviewOptionEngine(option, entry.list);

    const liveList = entry.list;
    let liveModels = (liveList?.models ?? []).filter(
      (m) => validModelId(m.id) && !(!option.direct && engine === "agy" && isOrchestratorModelRow(m)),
    );
    if (liveList?.locked) {
      const def = defaultModel(liveModels);
      liveModels = def ? [def] : [];
    }

    const fallbackModels = mapOptionModels(option, engine);
    const hasLive = Boolean(launcher && liveList && liveModels.length > 0);
    const models: PanelModel[] | null = hasLive
      ? liveModels.map((m) => mapLiveModel(m, option, engine, liveList!))
      : launcher && entry.loading && liveList === undefined && !option.models?.length && !option.model
        ? null
        : fallbackModels;

    const defaultRuns = hasLive
      ? defaultRunsName(liveList, option.model)
      : (option.models?.find((m) => m.default)?.name || (option.model ? modelLabel(option.model) : undefined));

    const provider: PanelProvider = {
      id: option.provider,
      name: option.label,
      engine,
      models,
      isDefault: Boolean(option.default),
      ...(option.direct ? { direct: true } : {}),
      ...(defaultRuns ? { defaultModel: defaultRuns } : {}),
    };
    if (launcher && entry.loading) provider.loading = true;
    if (launcher && entry.error) provider.error = entry.error;
    if (liveList?.locked) provider.locked = liveList.locked;
    return provider;
  });

  const activeOption = (selection ? options.find((opt) => opt.provider === selection.provider) : undefined)
    ?? defaultReviewOption(options);
  const activeProvider = activeOption ? providers.find((p) => p.id === activeOption.provider) : undefined;

  let current: PanelConfig | null = null;
  if (activeOption && activeProvider) {
    const launcher = reviewOptionLauncher(activeOption);
    const entry: ModelList = launcher && activeOption.machine_id ? listOf(activeOption.machine_id, launcher) : {};
    const liveModels = (entry.list?.models ?? []).filter(
      (m) => validModelId(m.id) && !(!activeOption.direct && activeProvider.engine === "agy" && isOrchestratorModelRow(m)),
    );

    const chosenModel = selection && selection.provider === activeOption.provider ? selection.model : undefined;
    const chosenEffort = selection && selection.provider === activeOption.provider ? selection.effort : undefined;
    const wantedModel = chosenModel || activeOption.model;

    const liveRow = liveModels.length > 0 ? currentModelRow(liveModels, wantedModel) : undefined;
    const panelModels = activeProvider.models ?? [];
    const matchedPanelModel = (liveRow && panelModels.find((m) => m.id === liveRow.id))
      ?? (wantedModel ? panelModels.find((m) => m.id.toLowerCase() === wantedModel.toLowerCase()) : undefined)
      ?? panelModels.find((m) => m.currentDefault)
      ?? panelModels.find((m) => m.providerDefault)
      ?? panelModels[0];

    const resolvedModelId = matchedPanelModel?.id ?? wantedModel ?? LAUNCHER_DEFAULT_MODEL_ID;
    const agyVariant = isAgyVariantPanelModel(activeProvider.engine, Boolean(activeOption.direct), matchedPanelModel);
    const rawEffort = agyVariant
      ? undefined
      : (effortOfModel(liveRow, wantedModel)
        ?? chosenEffort
        ?? (!chosenModel || chosenModel === activeOption.model ? activeOption.effort : undefined));
    const resolvedEffort = rawEffort && matchedPanelModel?.efforts.includes(rawEffort) ? rawEffort : undefined;

    current = cleanSetup({
      provider: activeOption.provider,
      model: resolvedModelId,
      ...(resolvedEffort ? { effort: resolvedEffort } : {}),
    });
  }

  const defOption = defaultReviewOption(options);
  const follow = defOption
    ? {
        active: isDefaultReviewerSelection(options, selection),
        label: t("chat-modelpill.follow_default"),
        detail: webBundleReviewSummary(defOption, listOf) || defOption.label,
      }
    : undefined;

  return {
    providers,
    state: {
      current,
      recommended: [],
      starting: true,
    },
    follow,
  };
}

/** Converts a `ModelPanel` `onPick` config into a strict `WebBundleReviewerSelection` accepted by the Hub. */
export function webBundleReviewerFromConfig(
  config: PanelConfig,
  options: readonly WebBundleReviewOption[],
  listOf: ReviewModelListLookup,
): WebBundleReviewerSelection | null {
  const option = options.find((opt) => opt.provider === config.provider);
  if (!option) return null;

  const launcher = reviewOptionLauncher(option);
  const entry = launcher && option.machine_id ? listOf(option.machine_id, launcher) : {};
  const agent = reviewOptionEngine(option, entry.list);
  const direct = Boolean(option.direct);

  let model: string | undefined;
  if (config.model && config.model !== LAUNCHER_DEFAULT_MODEL_ID) {
    if (!validModelId(config.model)) return null;
    if (!direct && agent === "agy" && isOrchestratorModelId(config.model)) return null;
    model = config.model;
  }

  let effort: string | undefined;
  if (config.effort && validReviewEffort(agent, direct, config.effort)) {
    // Antigravity effort-variant models encode their effort in the model ID; never send a duplicate effort field.
    const agyVariant = Boolean(!direct && agent === "agy" && model && (
      effortVariantBase(model, config.effort) || splitAgyVariantId(model)
    ));
    if (!agyVariant) effort = config.effort;
  }

  return serializeReviewerSelection({
    provider: option.provider,
    ...(model ? { model } : {}),
    ...(effort ? { effort } : {}),
  }) ?? null;
}

/** Applies a live reasoning-effort edit on the currently selected reviewer (keeps panel open in 3-column mode). */
export function webBundleReviewerWithEffort(
  current: WebBundleReviewerSelection | undefined,
  effort: string,
  options: readonly WebBundleReviewOption[],
  listOf: ReviewModelListLookup,
): WebBundleReviewerSelection | null {
  if (!current) return null;
  const option = options.find((opt) => opt.provider === current.provider);
  if (!option) return null;

  const launcher = reviewOptionLauncher(option);
  const entry = launcher && option.machine_id ? listOf(option.machine_id, launcher) : {};
  const agent = reviewOptionEngine(option, entry.list);
  const direct = Boolean(option.direct);

  if (!effort) {
    return serializeReviewerSelection({
      provider: current.provider,
      ...(current.model ? { model: current.model } : {}),
    }) ?? null;
  }
  if (!validReviewEffort(agent, direct, effort)) return null;
  if (!direct && agent === "agy" && current.model && splitAgyVariantId(current.model)) {
    return null;
  }

  return serializeReviewerSelection({
    provider: current.provider,
    ...(current.model ? { model: current.model } : {}),
    effort,
  }) ?? null;
}
