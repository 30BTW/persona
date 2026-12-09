import { ClaudeAPIWarning, useClaudeAPIWarning } from "./ClaudeAPIWarning";
import { Suspense, useEffect, useId, useMemo, useRef, useState } from "react";
import { api, ApiError, enc, errorText, invalidateInFlightGets } from "../../lib/api";
import { extRoot } from "../../lib/extension-api";
import {
  providerAgent, providerName, modelPurpose, runtimeLabel, usageTokens,
  type ModelBinding, type ModelConfigurationBody, type ModelDraft, type ModelProvider, type ModelPurpose, type ModelPurposeBody, type PurposeModelHealth,
} from "../../lib/model-config";
import {
  agentsOverride, catalogLists, chooseProvider, claudeCodeOnly, clearPurposeOverride, configDirChoices, configDirLabel, draftFor, effectiveOverviewItems, effortOffered, executionForm, followedCategory, followTargetInfo, hasChildOverride, isModelRunLauncher, modelConfiguration, overridden, modelPatch,
  ownRecord, parentCategory, parseJumpTarget, providersFor, purposeDescription, purposeGroups, purposeLaunch, resetPatch, resolvedEffortFallback, resolvedModelDisplay, resolvedProviderDisplay, resolvedPurposeRowSummary, restorePurposeOverride, runtimeChoices, saveModelPurpose, supportsField, withPurposeAfter,
  withUsesAfterCategories,
} from "../../lib/model-config-execution";
import { CODEX_EFFORT_IDS, effortTitle } from "../../lib/session-actions";
import { ASSISTANT_MODEL_PICK_FEATURE, mainChatAgentMismatch } from "../../lib/assistant-models";
import { SUPERVISE_PURPOSE } from "../../lib/background-supervisor";
import { MODEL_ROLES_FEATURE } from "../../lib/model-profiles";
import { modelProviderOptionLabels } from "../../lib/model-provider-labels";
import type { AssistantLaunchers } from "../../lib/session-models";
import { launcherBindingState } from "../../lib/launcher-model-binding";
import { ALL_EFFORTS } from "../../lib/launcher-models";
import { useStore } from "../../lib/store";
import { formatTokens } from "../../lib/tokens";
import { FAILURE_TONE_CLASS, failureRateText, failureTone, hidesUnverified, liveHealth, suggestsLowerEffort } from "../../lib/model-purpose-health";
import { onDemand } from "../../lib/on-demand";
import { formatNumber, t } from "../../i18n";
import { Button, Dialog, IconButton, Loading, toast } from "../../ui/atoms";
import { Segmented } from "../assistant/parts";
import { DisclosureBody, DisclosureHeader, DisclosureSection } from "../../ui/DisclosureSection";
import { Icon } from "../../ui/icons";
import { LauncherEffortSelect } from "../../ui/LauncherEffortSelect";
import { Group, Pill, Row } from "./SettingsParts";
import { MANAGER_HEADER, sameManager } from "../../lib/manager-choice";
import { ConfigurationManager } from "./ConfigurationManager";
import { ApiModelSelect, ModelIdValidation } from "./ApiModelSelect";
import { DirectAPIEditor, DirectEffortSelect, directEffortState } from "./DirectAPIEditor";
import { ModelPicker, useDiscoveredApiModels, useLauncherModels } from "./ModelBindingPickers";
import { ModelProfiles } from "./ModelProfiles";
import { CollaborationRoles } from "./CollaborationRoles";
import { OrchestratorPickers } from "./OrchestratorPickers";
import { isOrchestratorModelId, resolveOrchestratorRoleDefaults, roleDisplayName, validateRoleModelInput } from "../../lib/orchestrator-models";
import { candidateDraft, candidateProblem, candidateProviders, candidateUpdate, type CandidateDraft } from "../../lib/model-candidates";
import { typedModelProblem } from "../../lib/model-id-input";
import { ExtensionCandidates } from "./ExtensionCandidates";
import { SafetyApprovalsSettings } from "./SafetyApprovalsSettings";

const UNVERIFIED_STATUS = "未验证"; // i18n-ignore: stable wire sentinel, not user-facing text.

function agentsOverrideStatus(binding: ModelBinding): string {
  return overridden(binding)
    ? t("settings-modelconfiguration.separately_configured")
    : t("settings-modelconfiguration.follow_agents");
}

/** A use set apart from its category (#7980): **Separately configured** with anything of its own, else **Follows <the
 *  category>**, the words the background supervisor's row has, with the category's name from the catalog. */
function categoryStatus(binding: ModelBinding, category: ModelPurpose): string {
  return overridden(binding)
    ? t("settings-modelconfiguration.separately_configured")
    : t("settings-modelconfiguration.follows", { name: category.name });
}

function jumpActionLabel(target?: string): string {
  const parsed = parseJumpTarget(target);
  if (!parsed) return "";
  if (parsed.kind === "purpose") return t("settings-modelconfiguration.jump_purpose");
  if (parsed.kind === "providers") return t("settings-modelconfiguration.jump_providers");
  const names: Record<string, string> = { codex: "Codex", claude: "Claude Code", agy: "Antigravity", omp: "omp" };
  return t("settings-modelconfiguration.jump_agent", { agent: names[parsed.tab] ?? parsed.tab });
}

const twinNotice = onDemand(() => import("../inbox/InboxTwinNotice"));

export function ModelConfiguration({ open, onOpen, onProviders, onJump }: { open: string | null; onOpen: (id: string | null) => void; onProviders: () => void; onJump?: (target: string) => void }) {
  return <ConfigurationManager>{(manager) => <ModelConfigurationForManager manager={manager} open={open} onOpen={onOpen} onProviders={onProviders} onJump={onJump} />}</ConfigurationManager>;
}

function ModelConfigurationForManager({ manager, open, onOpen, onProviders, onJump }: { manager: string; open: string | null; onOpen: (id: string | null) => void; onProviders: () => void; onJump?: (target: string) => void }) {
  const [data, setData] = useState<ModelConfigurationBody | null>(null);
  const [error, setError] = useState("");
  const [query, setQuery] = useState("");
  const [advancedOpen, setAdvancedOpen] = useState(false);
  const [resettingId, setResettingId] = useState<string | null>(null);
  const resettingRef = useRef(false);
  const [activeProfileName, setActiveProfileName] = useState<string | undefined>(undefined);
  const [rolesRefresh, setRolesRefresh] = useState(0);
  const [supportsRoleDispatch, setSupportsRoleDispatch] = useState(true);
  const rolesEnabled = useStore(({ features, assistant }) => features.includes(MODEL_ROLES_FEATURE)
    && assistant?.collaboration_roles === true && sameManager(assistant.manager, manager));
  const rolesOwnDispatch = rolesEnabled && supportsRoleDispatch;
  // Each load's number: only the latest one's answer is shown, so an older GET still on its way (the first one, a
  // Refresh) cannot put back what a save's reload has just replaced.
  const loads = useRef(0);
  const load = async (fresh = false) => {
    const at = ++loads.current;
    if (fresh) invalidateInFlightGets("/model-config");
    try {
      // the background supervisor's purpose is listed right after Main chat (#5082). A hub since #5806 has it in the
      // catalog; one before that answers it by its own id only, so only then is it asked for. There, only a hub that
      // says it has none (404) lists none: any other failure is the page's error, with its retry, not a missing row
      const absent = (e: unknown) => { if (e instanceof ApiError && e.status === 404) return undefined; throw e; };
      const catalog = await modelConfiguration(manager);
      const supervise = catalogLists(catalog, SUPERVISE_PURPOSE) ? undefined : await modelPurpose(SUPERVISE_PURPOSE, manager).catch(absent);
      if (at !== loads.current) return;
      // each use set apart from a category right after it (#7980): the In-meeting conversation after the supervisor,
      // Meeting minutes after Information processing
      setData(withPurposeAfter(withUsesAfterCategories(withPurposeAfter(catalog, SUPERVISE_PURPOSE, "assistant", supervise?.purpose)), "assistant.main", "assistant"));
      setError("");
    } catch (e) {
      if (at !== loads.current) return;
      setError(e instanceof ApiError && e.status === 404 ? t("settings-modelconfiguration.unsupported") : errorText(e));
    }
  };
  useEffect(() => { void load(); }, []);
  const reload = () => {
    setRolesRefresh((value) => value + 1);
    return load(true);
  };
  const groups = useMemo(() => purposeGroups(data?.purposes ?? [], query, data?.providers), [data, query]);
  const overview = useMemo(
    () => (data ? effectiveOverviewItems(data.purposes, data.providers, effortTitle).filter((entry) => !rolesOwnDispatch || entry.slot !== "coding") : []),
    [data, rolesOwnDispatch],
  );
  const primaryPurposeIds = useMemo(() => new Set(overview.flatMap((entry) => entry.purpose ? [entry.purpose.id] : [])), [overview]);
  const advancedGroups = groups;
  const advancedPurposes = advancedGroups.flatMap(([, purposes]) => purposes);
  const configuredCount = advancedPurposes.filter((p) => overridden(p.override)).length;
  useEffect(() => {
    if (data && open && !primaryPurposeIds.has(open)) setAdvancedOpen(true);
  }, [data, open, primaryPurposeIds]);
  const followMeta = (purpose: ModelPurpose) => {
    const info = data ? followTargetInfo(purpose, data.purposes, data.providers, activeProfileName, effortTitle) : null;
    const label = !info
      ? t("settings-modelconfiguration.follow_default")
      : info.profileName
        ? t("settings-modelconfiguration.follow_target_with_scheme", { target: info.targetName, scheme: info.profileName })
        : t("settings-modelconfiguration.follow_target", { target: info.targetName });
    const title = info?.targetSummary ? t("settings-modelconfiguration.follow_target_preview", { summary: info.targetSummary }) : undefined;
    return { info, label, title };
  };
  const resetPinnedPurpose = async (purpose: ModelPurpose) => {
    if (resettingRef.current) return;
    resettingRef.current = true;
    setResettingId(purpose.id);
    const previousOverride = { ...purpose.override };
    const { info } = followMeta(purpose);
    let undone = false;
    try {
      await clearPurposeOverride(purpose, manager);
      await reload();
      resettingRef.current = false;
      setResettingId(null);
      toast(
        info
          ? t("settings-modelconfiguration.pinned_reset_done_target", { name: purpose.name, target: info.targetName })
          : t("settings-modelconfiguration.pinned_reset_done", { name: purpose.name }),
        "ok",
        {
          label: t("settings-modelconfiguration.undo"),
          run: () => {
            if (undone || resettingRef.current) return;
            undone = true;
            resettingRef.current = true;
            setResettingId(purpose.id);
            void restorePurposeOverride(purpose, previousOverride, manager)
              .then(reload)
              .catch((e) => {
                undone = false;
                toast(errorText(e), "error");
              })
              .finally(() => {
                resettingRef.current = false;
                setResettingId(null);
              });
          },
        },
      );
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      resettingRef.current = false;
      setResettingId(null);
    }
  };
  const sourceName = (id?: string) => data?.purposes.find((p) => p.id === id)?.name ?? id;
  const categoryOf = (p: ModelPurpose) => data ? followedCategory(p, data.purposes) : undefined;

  return (
    <>
      <h2 className="mb-3 px-1 text-[15px] font-semibold text-ink">{t("settings-nav.tab_model_config")}</h2>
      {data && (
        <div data-testid="model-effective-overview" className="mb-4 rounded-card bg-surface px-3.5 py-3 shadow-card">
          <h3 className="mb-2 text-label font-semibold text-ink">{t("settings-modelconfiguration.overview_title")}</h3>
          <div className="divide-y divide-line">
            {overview.map((entry) => {
              const purpose = entry.purpose;
              const pinnedPurpose = entry.pinned ? purpose : undefined;
              const resetMeta = pinnedPurpose ? followMeta(pinnedPurpose) : null;
              const body = <>
                <div className="flex flex-wrap items-center gap-1.5 text-label font-medium text-ink">
                  <span className="whitespace-nowrap">{t(`settings-modelconfiguration.overview_${entry.slot}`)}</span>
                  {pinnedPurpose && (
                    <span className="rounded-control bg-inset px-1.5 py-0.5 text-submeta font-medium text-accent-ink">
                      {t("settings-modelconfiguration.pinned_badge")}
                    </span>
                  )}
                </div>
                <div className="truncate text-submeta text-ink-3">
                  {t(`settings-modelconfiguration.overview_${entry.slot}_hint`)}
                </div>
                <div className="truncate text-submeta text-ink-2">
                  {entry.resolvedText || t("settings-modelconfiguration.not_configured")}
                </div>
                {entry.originLabel && <div className="truncate text-submeta text-ink-3">{entry.originLabel}</div>}
              </>;
              return (
                <div key={entry.slot} data-testid={`overview-slot-${entry.slot}`} className="flex items-center justify-between gap-2 py-1 first:pt-0 last:pb-0">
                  {purpose ? (
                    <button type="button" data-primary-purpose={purpose.id} onClick={() => onOpen(purpose.id)}
                      className="min-w-0 flex-1 rounded-control px-2 py-2 text-left transition-colors hover:bg-hover focus-visible:outline-accent pointer-coarse:min-h-11">
                      {body}
                    </button>
                  ) : <div className="min-w-0 flex-1 px-2 py-2">{body}</div>}
                  {pinnedPurpose && (
                    <Button
                      tone="quiet"
                      size="sm"
                      testId={`reset-pinned-${pinnedPurpose.id}`}
                      title={resetMeta?.title}
                      busy={resettingId === pinnedPurpose.id}
                      disabled={Boolean(resettingId)}
                      onClick={() => void resetPinnedPurpose(pinnedPurpose)}
                    >
                      {resetMeta?.label}
                    </Button>
                  )}
                </div>
              );
            })}
          </div>
        </div>
      )}
      {data && rolesEnabled && <CollaborationRoles manager={manager} providers={data.providers} refresh={rolesRefresh}
        onDispatchSupport={setSupportsRoleDispatch} onChanged={() => void load(true)} />}
      <ModelProfiles
        manager={manager}
        providers={data?.providers}
        purposes={data?.purposes}
        rolesSupported={rolesEnabled}
        onActiveProfileChange={(profile) => setActiveProfileName(profile?.name || profile?.id)}
        onChanged={() => void reload()}
        onJump={onJump}
      />
      <div className="mb-4 flex items-center gap-2">
        <label className="flex h-9 min-w-0 flex-1 items-center gap-2 rounded-control bg-surface px-3 shadow-btn focus-within:shadow-[inset_0_0_0_1px_var(--accent)]">
          <Icon name="search" size={13} stroke={2} className="text-ink-3" />
          <input value={query} onChange={(e) => { if (e.target.value && !query) setAdvancedOpen(true); setQuery(e.target.value); }} placeholder={t("settings-modelconfiguration.search_placeholder")} aria-label={t("settings-modelconfiguration.search_label")}
            className="min-w-0 flex-1 bg-transparent text-[13px] text-ink outline-none placeholder:text-ink-3" />
          {query && <IconButton icon="x" label={t("settings-modelconfiguration.clear")} size={22} iconSize={12} onClick={() => setQuery("")} />}
        </label>
        <IconButton icon="retry" label={t("settings-modelconfiguration.refresh")} onClick={() => void reload()} />
      </div>
      <p className="mb-5 px-1 text-[12px] leading-relaxed text-ink-3">{t("settings-modelconfiguration.intro")}</p>
      {!data && !error && <Loading />}
      {error && <p role="alert" className="mb-4 text-[13px] text-red">{error}</p>}
      {data && ((query && advancedGroups.length === 0) || (!query && data.purposes.length === 0)) && (
        <p className="py-10 text-center text-[13px] text-ink-3">{query ? t("settings-modelconfiguration.no_match", { query }) : t("settings-modelconfiguration.no_purposes")}</p>
      )}
      {advancedGroups.length > 0 && (
        // a search opens the overrides as it starts (the input above), so what it finds shows; they close as asked
        <div data-testid="model-config-advanced-overrides" className="mb-5 rounded-card bg-surface px-3.5 py-2.5 shadow-card">
          <DisclosureHeader open={advancedOpen} onToggle={() => setAdvancedOpen(!advancedOpen)}
            className="flex w-full min-w-0 select-none items-center gap-2 text-label font-medium text-ink-2 pointer-coarse:min-h-11">
            <span className="min-w-0 flex-1">{t("settings-modelconfiguration.advanced_overrides")}</span>
            <span data-testid="advanced-configured-count" className="shrink-0 text-submeta font-normal text-ink-3">
              {configuredCount > 0
                ? t("settings-modelconfiguration.advanced_configured", { count: configuredCount })
                : t("settings-modelconfiguration.advanced_not_configured")}
            </span>
          </DisclosureHeader>
          <DisclosureBody open={advancedOpen}>
          <p className="mb-3 text-submeta leading-relaxed text-ink-3">{t("settings-modelconfiguration.advanced_overrides_hint")}</p>
          <div>
            {advancedGroups.map(([group, purposes]) => (
              <Group key={group} title={group} toc={advancedOpen} footer={purposes.some((p) => p.id === "assistant") ? t("settings-modelconfiguration.schedule_default") : undefined}>
                {purposes.map((p) => (
                  <PurposeRow
                    key={p.id}
                    purpose={p}
                    providers={data?.providers ?? []}
                    sourceName={sourceName}
                    category={categoryOf(p)}
                    onOpen={() => onOpen(p.id)}
                    resetting={resettingId === p.id}
                    followLabel={followMeta(p).label}
                    followTitle={followMeta(p).title}
                    descriptionOverride={rolesOwnDispatch && p.id === "agent.new" ? t("settings-modelconfiguration.manual_agent_description") : undefined}
                    onResetPinned={hasChildOverride(p) ? (target) => void resetPinnedPurpose(target) : undefined}
                  />
                ))}
              </Group>
            ))}
          </div>
          </DisclosureBody>
        </div>
      )}
      <SafetyApprovalsSettings manager={manager} />
      <DisclosureSection testId="model-config-advanced" className="mt-4 rounded-card bg-surface px-3.5 py-2.5 shadow-card" bodyClassName="pt-2.5"
        headerClassName="flex w-full min-w-0 select-none items-center gap-2 text-label font-medium text-ink-2" header={t("settings-modelconfiguration.advanced_section")}>
        <Button tone="quiet" onClick={onProviders}>{t("settings-modelconfiguration.manage_providers")}</Button>
      </DisclosureSection>
      <PurposeEditor manager={manager} key={open} id={open} sourceName={sourceName} catalog={data?.purposes} onOpen={onOpen} onProviders={onProviders} onJump={onJump} onClose={() => onOpen(null)} onSaved={() => void reload()} />
    </>
  );
}

/** A sibling help button keeps the editing row a single, unnested button.
 * Details expand inside the card so they stay reachable on narrow screens and at larger text sizes. */
function PurposeRow({ purpose: p, providers, sourceName, category, onOpen, onResetPinned, resetting, followLabel, followTitle, descriptionOverride }: { purpose: ModelPurpose; providers: ModelProvider[]; sourceName: (id?: string) => string | undefined; category?: ModelPurpose; onOpen: () => void; onResetPinned?: (purpose: ModelPurpose) => void; resetting?: boolean; followLabel?: string; followTitle?: string; descriptionOverride?: string }) {
  const machines = useStore((s) => s.machines);
  const form = executionForm(p, providers, machines);
  // "unverified" says nothing on a purpose that calls a model API directly or whose calls went through (#20353)
  const status = p.status === UNVERIFIED_STATUS && hidesUnverified(p, providers.find((v) => v.id === p.effective.provider)) ? "" : p.status;
  const incompatibleStatus = Boolean(p.provider_incompatible && status && status !== UNVERIFIED_STATUS);
  // the live circuit (#20353): a tripped one's status is the hub's, toned; failures in a closed one are said apart
  const circuit = p.circuit;
  const live = liveHealth(circuit);
  const statusTone = incompatibleStatus || circuit?.state === "open" ? "text-red" : circuit?.state === "half_open" ? "text-orange" : undefined;
  const [help, setHelp] = useState(false);
  const [pinned, setPinned] = useState(false);
  const row = useRef<HTMLDivElement>(null);
  const helpID = useId();
  useEffect(() => {
    if (!help) return;
    const close = (event: PointerEvent) => {
      if (!row.current?.contains(event.target as Node)) { setHelp(false); setPinned(false); }
    };
    document.addEventListener("pointerdown", close);
    return () => document.removeEventListener("pointerdown", close);
  }, [help]);
  const inheritance = agentsOverride(p) ? (overridden(p.override) ? agentsOverrideStatus(p.override) : t("settings-modelconfiguration.lark_headless_inheritance"))
    : p.id === "lark.agent" && p.parent === "assistant" ? (overridden(p.override)
      ? t("settings-modelconfiguration.separately_configured")
      : t("settings-modelconfiguration.follows_conversation_defaults"))
    : category ? categoryStatus(p.override, category)
    : p.inherited_from ? t("settings-modelconfiguration.follows", { name: sourceName(p.inherited_from) ?? "" })
    : !p.status ? t("settings-modelconfiguration.custom") : "";
  const description = descriptionOverride ?? purposeDescription(p);
  // the last 7 days' calls and tokens (#10498): which tokens, and the rest, in the line's tooltip and the help below
  const usage = p.usage?.calls ? p.usage : undefined;
  const usageDetail = usage ? t("settings-modelconfiguration.usage_detail", {
    input: formatTokens(usage.input_tokens), output: formatTokens(usage.output_tokens), cache_write: formatTokens(usage.cache_creation_input_tokens),
    cache_read: formatTokens(usage.cache_read_input_tokens), failures: formatNumber(usage.failures),
  }) : "";
  const isPinnedChild = hasChildOverride(p);
  return <div ref={row} data-model-purpose={p.id} onMouseLeave={() => { if (!pinned) setHelp(false); }}
    onKeyDown={(event) => { if (event.key === "Escape") { setHelp(false); setPinned(false); event.stopPropagation(); } }}>
    <div className="flex items-center pr-1">
      <div className="min-w-0 flex-1">
        <Row label={p.id === "agent.new" ? t("newagent.title") : p.name} onClick={onOpen} wrapHint hint={<>
          {/* what the purpose is for, right under its name (#5806); the model and how it runs follow */}
          {description && <div data-testid="purpose-description" className="mb-1 whitespace-normal">{description}</div>}
          <div className="truncate">{resolvedPurposeRowSummary(p, providers, effortTitle)}</div>
          <div className="mt-1 flex flex-wrap items-center gap-1.5">
            <Pill wrap>{form.label} · {form.backend}</Pill>
            {isPinnedChild && <span data-testid="purpose-pinned-badge" className="font-medium text-accent-ink">{t("settings-modelconfiguration.pinned_badge")}</span>}
            {inheritance && <span className="whitespace-normal">{inheritance}</span>}
            {p.effective_resolved?.origin_label && p.effective_resolved.origin_label !== p.inherited_from && (
              <span data-testid="purpose-origin" className="whitespace-normal">{p.effective_resolved.origin_label}</span>
            )}
            {status && <span className={incompatibleStatus ? "whitespace-normal text-red" : statusTone}>{status}</span>}
            {live === "failing" && circuit && <span data-testid="purpose-recent-health" className={FAILURE_TONE_CLASS[failureTone(circuit.window_failures, circuit.window_calls)]}>
              {t("settings-modelconfiguration.recent_failures", { failures: formatNumber(circuit.window_failures), calls: formatNumber(circuit.window_calls) })}
            </span>}
          </div>
          {p.effective_resolved?.warning && (
            <div data-testid="purpose-warning" className="mt-1 whitespace-normal text-red">{p.effective_resolved.warning}</div>
          )}
          {usage && <div data-testid="purpose-usage" className="mt-1 truncate" title={usageDetail}>
            {t("settings-modelconfiguration.usage", { count: usage.calls, calls: formatNumber(usage.calls), tokens: formatTokens(usageTokens(usage)) })}
            {/* failed calls on the line itself, not only in its tooltip: a purpose whose every call fails otherwise reads as busy.
                Their rate sets the tone (#20353), unless the live window is clean: then they are past. */}
            {usage.failures > 0 && <span data-testid="purpose-usage-failures" className={live === "clean" ? undefined : FAILURE_TONE_CLASS[failureTone(usage.failures, usage.calls)]}>
              {" · "}{t("settings-modelconfiguration.usage_failure_rate", { rate: failureRateText(usage.failures, usage.calls), failures: formatNumber(usage.failures) })}
              {live === "clean" && circuit && <span data-testid="purpose-usage-recent-clean">
                {" · "}{t("settings-modelconfiguration.usage_recent_clean", { count: circuit.window_calls, calls: formatNumber(circuit.window_calls) })}
              </span>}
            </span>}
          </div>}
        </>} />
      </div>
      {isPinnedChild && onResetPinned && (
        <Button tone="quiet" size="sm" testId={`purpose-reset-pinned-${p.id}`} title={followTitle} busy={resetting} disabled={resetting} onClick={() => onResetPinned(p)}>
          {followLabel ?? t("settings-modelconfiguration.follow_scheme")}
        </Button>
      )}
      <button type="button" className="flex size-11 shrink-0 items-center justify-center rounded-control text-ink-3 hover:bg-hover focus-visible:outline-accent"
        aria-label={t("settings-modelconfiguration.execution_help", { name: p.name })} aria-expanded={help} aria-controls={helpID}
        onMouseEnter={() => setHelp(true)} onFocus={() => setHelp(true)}
        onBlur={(event) => { if (!pinned && !row.current?.contains(event.relatedTarget as Node)) setHelp(false); }}
        onClick={() => { setPinned(!pinned); setHelp(!pinned); }}>
        <span aria-hidden className="flex size-5 items-center justify-center rounded-full bg-inset text-[12px] shadow-hairline">?</span>
      </button>
    </div>
    {help && <div id={helpID} role="region" aria-label={t("settings-modelconfiguration.execution_help", { name: p.name })}
      className="border-t border-line bg-inset px-4 py-3 text-[12px] leading-relaxed text-ink-2">
      <p>{t(`settings-modelconfiguration.execution_${purposeLaunch(p) || p.kind}`)}</p>
      <p className="mt-2 font-medium">{t("settings-modelconfiguration.execution_current", { backend: form.backend, provider: providerName(p.effective?.provider, providers) ?? t("settings-modelconfiguration.not_configured") })}</p>
      {p.kind === "launcher" && <p className="mt-2 text-ink-3">{t("settings-modelconfiguration.execution_unverified")}</p>}
      {usage && <p className="mt-2">{usageDetail}</p>}
      <LastFailure circuit={circuit} effort={p.effective_resolved?.effort || p.effective?.effort} className="mt-2" />
    </div>}
  </div>;
}

/** A purpose's last failed call (#20353): what it ran into, as the hub tells it, the hub's one-line reason, and a lower
 *  effort when the highest one ran out of time or output. Nothing without a failure since the hub started. */
function LastFailure({ circuit, effort, className }: { circuit?: PurposeModelHealth; effort?: string; className?: string }) {
  const reason = circuit?.last_failure?.trim();
  if (!reason) return null;
  const kind = circuit?.last_failure_kind;
  return <div data-testid="purpose-last-failure" className={`text-[12px] leading-relaxed text-ink-2 ${className ?? ""}`}>
    <p className="font-medium">{t("settings-modelconfiguration.last_failure")}</p>
    {kind && <p data-testid="purpose-last-failure-kind">{t(`settings-modelconfiguration.failure_${kind}`)}</p>}
    <p className="break-all font-mono text-ink-3">{reason}</p>
    {suggestsLowerEffort(kind, effort) && <p data-testid="purpose-last-failure-hint" className="mt-1">{t("settings-modelconfiguration.failure_effort_hint")}</p>}
  </div>;
}

const inputClass = "h-9 w-full rounded-control bg-field px-3 text-[13px] text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)] disabled:opacity-60";

function PurposeApiModelSelect({ manager, provider, ...props }: {
  manager: string; provider: ModelProvider; value: string; emptyLabel: string; placeholder?: string;
  disabled: boolean; onChange: (model: string) => void;
}) {
  const { models, listing, error, reload } = useDiscoveredApiModels(provider, manager);
  return <ApiModelSelect {...props} models={models} listing={listing} error={error} onReload={reload}
    hint={t("settings-modelconfiguration.api_model_hint")} />;
}

function PurposeEditor({ manager, id, sourceName, catalog, onOpen, onProviders, onJump, onClose, onSaved }: {
  manager: string; id: string | null; sourceName: (id?: string) => string | undefined;
  /** The page's catalog, when it loaded: the category a use follows, its name and its binding. */
  catalog?: ModelPurpose[]; onOpen: (id: string | null) => void; onProviders: () => void; onJump?: (target: string) => void; onClose: () => void; onSaved: () => void;
}) {
  const alive = useRef(true);
  const loads = useRef(0);
  useEffect(() => { alive.current = true; return () => { alive.current = false; }; }, []);
  const [data, setData] = useState<ModelPurposeBody | null>(null);
  const [linkedParent, setLinkedParent] = useState<ModelPurpose>();
  const [draft, setDraft] = useState<ModelDraft>({ provider: "", model: "", effort: "", runtime: "" });
  const [candidateEdits, setCandidateEdits] = useState<CandidateDraft>();
  const [error, setError] = useState("");
  const [conflict, setConflict] = useState(false);
  const [busy, setBusy] = useState(false);
  const [models, setModels] = useState<{ id: string; name?: string }[]>([]);
  const [modelsError, setModelsError] = useState("");
  const [picking, setPicking] = useState(false);
  const [query, setQuery] = useState("");
  const search = useRef<HTMLInputElement>(null);
  const machines = useStore((s) => s.machines);
  const mainSession = useStore((s) => {
    const a = s.assistant;
    if (!a?.main) return undefined;
    return (s.sessions[a.machine_id] ?? []).find((row) => row.session_id === a.main)
      ?? a.conversations.find((row) => row.machine_id === a.machine_id && row.session_id === a.main);
  });
  const kept = useStore((s) => s.features.includes(ASSISTANT_MODEL_PICK_FEATURE));
  const load = async (fresh = false) => {
    if (!id) return;
    const at = ++loads.current;
    if (fresh) invalidateInFlightGets("/model-config/purposes");
    try {
      const r = await modelPurpose(id, manager);
      if (!alive.current || at !== loads.current) return;
      // A direct link can outlive the catalog request. A saved model override hides the parent model that clearing it
      // will inherit, so load that parent before offering model-specific efforts; failure keeps the retry visible.
      const parent = !catalog && r.purpose.override.model && r.purpose.parent
        ? (await modelPurpose(r.purpose.parent, manager)).purpose : undefined;
      if (!alive.current || at !== loads.current) return;
      setLinkedParent(parent);
      setData(r);
      setDraft(draftFor(r.purpose));
      setCandidateEdits(candidateDraft(r.purpose));
      setError("");
      setConflict(false);
    } catch (e) {
      if (!alive.current || at !== loads.current) return;
      setError(errorText(e));
    }
  };
  useEffect(() => { void load(); }, [id]);
  useEffect(() => {
    if (!id?.startsWith("plugin.")) return;
    const controller = new AbortController();
    api<{ models: { id: string; name?: string }[] }>(`${extRoot()}/${enc(id.slice("plugin.".length))}/models`, { signal: controller.signal, headers: { [MANAGER_HEADER]: manager } })
      .then((r) => setModels(r.models ?? []))
      .catch((e) => { if (!controller.signal.aborted) setModelsError(errorText(e)); });
    return () => controller.abort();
  }, [id]);

  const p = data?.purpose;
  const Notice = twinNotice.useModule(p?.id === "inbox.agent")?.InboxTwinNotice;
  const candidates = p ? providersFor(p, data.providers) : [];
  const providerLabels = modelProviderOptionLabels(candidates);
  const directCandidates = p && candidateEdits ? candidateProviders(p, data.providers) : [];
  const candidateChange = p?.candidates && candidateEdits && candidateUpdate(p.candidates, candidateEdits);
  const candidateError = p?.candidates && candidateEdits ? candidateProblem(p.candidates, candidateEdits, directCandidates) : "";
  // The draft names no provider of its own: once saved it runs on what it follows. While nothing is overridden that is
  // what is in effect; with an override, the binding of the category a use with a record of its own follows (from the
  // page's catalog), as the reset makes it (#7980). Without that, what is in effect, as before.
  const parent = (p && catalog ? parentCategory(p, catalog) : undefined)
    ?? (linkedParent?.id === p?.parent ? linkedParent : undefined);
  const following = !!p && overridden(p.override) && !!parent;
  const runsOn = draft.provider || (following ? parent?.effective?.provider : p?.effective?.provider);
  const chosen = data?.providers.find((v) => v.id === runsOn);
  const apiRisk = useClaudeAPIWarning(p?.kind === "api" ? { purpose: p.id, binding: { provider: runsOn, model: draft.model || chosen?.model || p.effective.model } } : null, manager);
  const followsAgents = !!p && agentsOverride(p);
  // a use set apart from its category (#7980): follows it by name, and goes back to it
  const category = p && !followsAgents && catalog ? followedCategory(p, catalog) : undefined;
  const follow = followsAgents ? t("settings-modelconfiguration.follow_agents")
    : p?.id === "lark.agent" && p.parent === "assistant" ? t("settings-modelconfiguration.follow_conversation_defaults")
    : category ? t("settings-modelconfiguration.follow_category", { name: category.name }) : "";
  const onlyClaudeID = useId();
  const writable = p && (["provider", "model", "effort"] as const).some((field) => supportsField(p, field));
  // The Direct API editor (model discovery, efforts by model, draft test: #6887) is for a direct API category's own
  // binding. A use with a record of its own under a category (ownRecord: Meeting minutes, an extension's purpose) keeps
  // the shared editor, whose empty draft follows that category's binding and whose effort goes by effortOffered (#7980).
  const directAPI = !!p && p.kind === "api" && !ownRecord(p) && chosen?.kind === "api" && writable;
  const effectiveProvider = data?.providers.find((v) => v.id === p?.effective?.provider);
  // by the provider the draft runs on, not only by the fields the hub sent for the one in effect
  const effortAllowed = !!p && effortOffered(p, chosen, effectiveProvider, followsAgents,
    !!data?.providers.some((provider) => provider.chat_effort === true));
  const isHeadlessOverride = Boolean(p && (p.id === "inbox.agent" || p.id === "lark.agent"));
  const sameEffective = Boolean(runsOn && runsOn === p?.effective?.provider);
  const clearingOverride = Boolean(
    p
    && overridden(p.override)
    && !draft.provider
    && !draft.model.trim()
    && !draft.effort,
  );
  // A current hub flags genuinely incompatible providers with `provider_incompatible` (including unlisted runtimes
  // like Paseo on inbox.agent, without misclassifying offline/outdated compatible runtimes on lark.agent). Keep the
  // listed-provider fallback for inbox.agent on older hubs and when previewing an inherited parent provider.
  const listedUnavailable = Boolean(runsOn && chosen && p?.provider_ids && !p.provider_ids.includes(runsOn));
  const unavailableHeadlessProvider = Boolean(
    p
    && isHeadlessOverride
    && (sameEffective
      ? (p.provider_incompatible || (p.id === "inbox.agent" && listedUnavailable))
      : listedUnavailable),
  );
  const incompatibleProviderStatus = !unavailableHeadlessProvider
    ? ""
    : sameEffective && p?.provider_incompatible && p.status && p.status !== UNVERIFIED_STATUS
      ? p.status
      : !sameEffective
        ? t("settings-modelconfiguration.inherited_provider_incompatible", {
          provider: providerName(runsOn, data?.providers) ?? runsOn ?? "",
        })
        : "";
  const blockIncompatibleSave = unavailableHeadlessProvider && !clearingOverride;
  const editableModel = !!p && !directAPI && !unavailableHeadlessProvider && supportsField(p, "model");
  const apiModelProvider = p?.kind !== "plugin" && chosen?.kind === "api" ? chosen : undefined;
  const listProvider = editableModel && p.kind !== "plugin" && chosen?.kind === "launcher" ? chosen.id : "";
  const { list: launcherList, reload: reloadList, hasPicker: picker } = useLauncherModels(listProvider, {
    manager,
    machine: p?.machine_id,
    onProviderChange: () => { setPicking(false); setQuery(""); },
  });
  // Left empty, the model is inherited while the provider is too (what runs now when nothing here is set; with an
  // override, the category's); with a provider picked here it is that provider's default (the list's "Default").
  // An own record that names its parent's provider still inherits an empty model or effort from that parent. Another
  // provider starts from its own default. Use the current draft, not the saved override being cleared.
  const sameParentProvider = !draft.provider || draft.provider === parent?.effective?.provider;
  const sameEffectiveProvider = !draft.provider || draft.provider === p?.effective?.provider;
  const inheritsModelFromParent = Boolean((parent || p?.inherited_from || followsAgents || category) && sameParentProvider);
  const modelDefaultLabel = t(
    inheritsModelFromParent
      ? "settings-modelconfiguration.follow_inherited_default"
      : "settings-modelconfiguration.follow_launcher_default",
  );
  const inheritedModel = following
    ? sameParentProvider ? parent?.effective?.model : undefined
    : sameEffectiveProvider && !p?.override?.model ? p?.effective?.model : undefined;
  const changeModel = (model: string) => {
    const nextIsOrch = isOrchestratorModelId(model || (!draft.provider ? inheritedModel : ""));
    setDraft((d) => ({ ...d, model, ...(nextIsOrch ? { effort: "" } : { orchestrator: undefined }) }));
  };
  const effortModel = draft.model.trim() || inheritedModel || chosen?.model || p?.effective?.model || "";
  const inheritedEffort = following
    ? sameParentProvider ? parent?.effective?.effort : undefined
    : sameEffectiveProvider && !p?.override.effort ? p?.effective?.effort : undefined;
  const inherited: ModelBinding = { model: inheritedModel || (listProvider ? chosen?.model : undefined), effort: inheritedEffort };
  const apiEffort = !directAPI && chosen?.kind === "api" && (chosen.api === "chat" || chosen.api === "responses")
    ? directEffortState(chosen, [], effortModel) : undefined;
  const effectiveAgent = providerAgent(effectiveProvider, p?.effective?.provider);
  const chosenAgent = (launcherList.provider === listProvider && launcherList.list?.agent) || providerAgent(chosen, runsOn);
  const codexRunLauncher = p?.kind === "api" && isModelRunLauncher(chosen) && chosenAgent === "codex";
  const allowed = codexRunLauncher ? ["off", ...CODEX_EFFORT_IDS]
    : chosenAgent === "traex" ? CODEX_EFFORT_IDS
    : p?.kind === "api" ? ["off", ...ALL_EFFORTS] : ALL_EFFORTS;
  const launcherBinding = launcherBindingState(launcherList.list, draft, inherited, { allowed });
  const targetOrchModel = (launcherBinding.model || effortModel || "").trim();
  const isOrchestratorModel =
    !directAPI &&
    !unavailableHeadlessProvider &&
    p?.kind !== "plugin" &&
    (isOrchestratorModelId(targetOrchModel) || Boolean(launcherList.list?.models?.find((m) => m.id === targetOrchModel)?.orchestrator));
  const inheritedOrch = following
    ? (sameParentProvider ? parent?.effective?.orchestrator : undefined)
    : (sameEffectiveProvider && !p?.override?.model ? p?.effective_resolved?.orchestrator : undefined);
  const orchDefaults = isOrchestratorModel
    ? resolveOrchestratorRoleDefaults({
        models: launcherList.list?.models ?? [],
        selectedModel: targetOrchModel,
        inherited: inheritedOrch,
        localDefault: sameEffectiveProvider || Boolean(draft.provider) ? launcherList.list?.local_default : undefined,
      })
    : undefined;
  const orchProblem =
    isOrchestratorModel
      ? [draft.orchestrator?.planner, draft.orchestrator?.executor].some(
          (val) => val && validateRoleModelInput(val, launcherList.list?.models ?? []).problem !== undefined,
        )
      : false;
  const mainDefaultProvider = draft.provider || p?.effective?.provider;
  const mainInfo: AssistantLaunchers = {
    launchers: (data?.providers ?? []).map((v) => ({ name: v.id, display_name: v.name, agent: providerAgent(v) })),
    def: mainDefaultProvider ? { provider: mainDefaultProvider } : undefined,
    unavailable: [],
  };
  const mainMismatch = p?.id === "assistant"
    ? mainChatAgentMismatch({ session: mainSession, isMain: true, kept, config: mainDefaultProvider }, mainInfo)
    : undefined;
  const mainLauncherName = (launcher: string) => {
    const all = data?.providers ?? [];
    // A session names its launcher; Model configuration prefixes launcher providers. Prefer an exact managed-provider id.
    return (all.find((v) => v.id === launcher) ?? all.find((v) => v.id === `launcher.${launcher}`))?.name ?? launcher;
  };
  const configuredMainName = mainMismatch ? mainLauncherName(mainMismatch.configuredLauncher) : "";
  const actualMainName = mainMismatch ? mainLauncherName(mainMismatch.actualLauncher) : "";
  const runtimes = p ? runtimeChoices(p, chosenAgent) : [];
  const configDirs = p ? configDirChoices(p, chosenAgent) : [];
  const previewForm = p ? executionForm({ ...p, effective: { ...p.effective, provider: runsOn, runtime: draft.runtime || p.effective?.runtime } }, data?.providers, machines) : undefined;
  const listMachine = machines.find((m) => m.id === launcherList.machine)?.name ?? launcherList.machine;
  const modelProblem = p && supportsField(p, "model") ? typedModelProblem(draft.model) : "";
  const canSave = !!(writable || candidateChange) && !blockIncompatibleSave && !conflict && !(candidateChange && candidateError) && !modelProblem && !orchProblem;
  // The binding reset saves immediately. Keep a pending candidate draft until Save or Cancel.
  const canReset = writable && !conflict && !candidateChange;
  const save = async (restore = false) => {
    if (!p || busy || !(restore ? canReset : canSave)) return;
    setBusy(true);
    setError("");
    try {
      // one patch: the reset's, keeping the runtime and the profile (a use with a record of its own clears all three
      // whatever this page grouped it under),
      // else the draft's fields, effort with them where the provider it runs on takes one
      const savedDraft = { ...draft, ...launcherBinding.legacy };
      const patch = restore || (clearingOverride && ownRecord(p))
        ? resetPatch(p, draft.runtime, draft.config_dir)
        : modelPatch(p, savedDraft, effortAllowed);
      // Editing only the candidate order must not rewrite an independently inherited binding.
      const bindingUnchanged = !restore && candidateChange &&
        JSON.stringify(modelPatch(p, draft, effortAllowed)) === JSON.stringify(modelPatch(p, draftFor(p), effortAllowed));
      const changes = !restore && candidateChange ? { ...(bindingUnchanged ? { revision: p.revision } : patch), candidates: candidateChange } : patch;
      const r = await saveModelPurpose(p, changes, manager);
      if (!alive.current) return;
      setData(r);
      setDraft(draftFor(r.purpose));
      toast(restore ? t("settings-modelconfiguration.restored") : t("settings-modelconfiguration.saved"), "ok");
      onSaved();
      onClose();
    } catch (e) {
      const changed = e instanceof ApiError && e.status === 409;
      setConflict(changed);
      setError(changed ? t("settings-modelconfiguration.conflict") : errorText(e));
    } finally {
      setBusy(false);
    }
  };

  const reset = <Button tone="quiet" disabled={busy || !canReset} onClick={() => void save(true)}>{follow || t("settings-modelconfiguration.restore")}</Button>;
  const actions = <>
    <Button tone="quiet" disabled={busy} onClick={onClose}>{t("common.cancel")}</Button>
    <Button tone="primary" busy={busy} disabled={!canSave} onClick={() => void save()}>{t("common.save")}</Button>
  </>;
  const resolved = p?.effective_resolved;
  const localDefault = launcherList.list?.local_default;
  const sameResolvedProvider = !!p && (!draft.provider || draft.provider === p.effective?.provider);
  const resolvedDefaultEffort = resolvedEffortFallback(
    inheritedEffort,
    sameResolvedProvider ? resolved : undefined,
    localDefault,
  );
  const canOpenTarget = (target?: string) => {
    const parsed = parseJumpTarget(target);
    if (!parsed) return false;
    return parsed.kind === "purpose" || parsed.kind === "providers" || !!onJump;
  };
  const triggerTarget = (target?: string) => {
    const parsed = parseJumpTarget(target);
    if (!parsed) return;
    if (parsed.kind === "purpose") { onOpen(parsed.id); return; }
    if (parsed.kind === "providers") { onClose(); onProviders(); return; }
    if (target && onJump) { onClose(); onJump(target); }
  };
  const draftModelTyped = !!draft.model.trim();
  const activeWarning = (!draftModelTyped && localDefault?.warning)
    || (sameResolvedProvider && !(draftModelTyped && resolved?.ignored_model) && resolved?.warning)
    || "";
  const activeWarningTarget = (!draftModelTyped && localDefault?.warning && localDefault.settings_target ? `agent:${localDefault.settings_target}` : "")
    || (sameResolvedProvider ? (resolved?.warning_target || resolved?.jump_target) : "")
    || (localDefault?.settings_target ? `agent:${localDefault.settings_target}` : "");

  return (
    <Dialog open={id !== null} onClose={() => { if (!busy) onClose(); }} width={480} title={p?.name ?? t("settings-modelconfiguration.dialog_title")}
      footer={category
        // "Follow Information processing" (#7980) is longer than "Inherit": where the three do not fit on one line (a
        // phone, Large text) the reset takes a line of its own above Cancel and Save, its words whole (labels never wrap)
        ? <div data-editor-footer className="flex min-w-0 flex-1 flex-wrap items-center gap-2">{reset}<div className="ml-auto flex gap-2">{actions}</div></div>
        : <>{reset}<span className="flex-1" />{actions}</>}
    >
      {!p && !error && <Loading />}
      {p && <div className="flex flex-col gap-4">
        {followsAgents && <p className="text-[12px] text-ink-3">{agentsOverrideStatus(p.override)}</p>}
        {category && <p className="text-label text-ink-3">{categoryStatus(p.override, category)}</p>}
        {p.id === "inbox.agent" && Notice && <Notice manager={manager} />}
        {p.candidates && candidateEdits && <ExtensionCandidates setting={p.candidates} draft={candidateEdits} providers={directCandidates}
          busy={busy} problem={candidateError} onChange={setCandidateEdits} />}
        <Group title={t("settings-modelconfiguration.effective")} footer={p.inherited_from ? t("settings-modelconfiguration.inherited_from", { name: sourceName(p.inherited_from) ?? "" }) : t("settings-modelconfiguration.effective_footer")}>
          <Row label={t("settings-modelconfiguration.provider")} mono><span className="max-w-[220px] truncate">{resolvedProviderDisplay(resolved, data?.providers) || (providerName(p.effective?.provider, data?.providers) ?? t("settings-modelconfiguration.not_configured"))}</span></Row>
          <Row label={t("settings-modelconfiguration.model")} mono><span data-testid="effective-resolved-model" className="max-w-[220px] truncate">{resolvedModelDisplay(resolved) || p.effective?.model || t("settings-modelconfiguration.provider_default")}</span></Row>
          {resolved?.orchestrator?.planner && (
            <Row label={t("settings-modelconfiguration.orchestrator_planner")} mono>
              <span data-testid="effective-resolved-planner" className="max-w-[220px] truncate">
                {roleDisplayName(launcherList.list?.models ?? [], resolved.orchestrator.planner)}
              </span>
            </Row>
          )}
          {resolved?.orchestrator?.executor && (
            <Row label={t("settings-modelconfiguration.orchestrator_executor")} mono>
              <span data-testid="effective-resolved-executor" className="max-w-[220px] truncate">
                {roleDisplayName(launcherList.list?.models ?? [], resolved.orchestrator.executor)}
              </span>
            </Row>
          )}
          {!isOrchestratorModelId(resolved?.model ?? p.effective?.model) && (resolved?.effort || p.effective?.effort) && (
            <Row label={t("settings-modelconfiguration.effort")}><span data-testid="effective-resolved-effort">{effortTitle((resolved?.effort || p.effective?.effort) ?? "")}</span></Row>
          )}
          {resolved?.origin_label && (
            <Row label={t("settings-modelconfiguration.origin")} wrapHint>
              <div className="flex flex-wrap items-center justify-end gap-2">
                <span data-testid="effective-resolved-origin" className="text-right text-ink-2">{resolved.origin_label}</span>
                {canOpenTarget(resolved.jump_target) && (
                  <button type="button" data-testid="purpose-origin-jump" onClick={() => triggerTarget(resolved.jump_target)}
                    className="shrink-0 whitespace-nowrap font-medium text-accent-ink hover:underline">
                    {jumpActionLabel(resolved.jump_target)}
                  </button>
                )}
              </div>
            </Row>
          )}
          {runtimes.length > 0 && <Row label={t("settings-modelconfiguration.runtime")}><span>{runtimeLabel(p.effective?.runtime, effectiveAgent)}</span></Row>}
          {configDirChoices(p, effectiveAgent).length > 0 && <Row label={t("settings-modelconfiguration.config_dir")}><span>{configDirLabel(p.effective?.config_dir)}</span></Row>}
          {p.status && !(p.status === UNVERIFIED_STATUS && (directAPI || hidesUnverified(p, effectiveProvider))) && <Row label={t("settings-modelconfiguration.status")} stackOnNarrow={Boolean(p.provider_incompatible)}><span className={p.provider_incompatible ? "min-w-0 max-w-[220px]" : undefined}><Pill wrap={Boolean(p.provider_incompatible)} tone={p.provider_incompatible || p.circuit?.state === "open" ? "red" : p.circuit?.state === "half_open" ? "orange" : undefined}>{p.status}</Pill></span></Row>}
        </Group>
        <LastFailure circuit={p.circuit} effort={resolved?.effort || p.effective?.effort} className="rounded-control bg-inset px-3 py-2.5" />
        {activeWarning && (
          <div role="alert" data-testid="purpose-local-warning" className="flex flex-col gap-2 rounded-control bg-inset px-3 py-2.5 text-label">
            <div className="font-medium text-red">{t("settings-modelconfiguration.local_config_warning_title")}</div>
            <p className="leading-relaxed text-ink-2">{activeWarning}</p>
            {canOpenTarget(activeWarningTarget) && (
              <div>
                <Button tone="secondary" size="sm" testId="purpose-warning-jump" onClick={() => triggerTarget(activeWarningTarget)}>
                  <span className="whitespace-nowrap">{jumpActionLabel(activeWarningTarget)}</span>
                </Button>
              </div>
            )}
          </div>
        )}
        {supportsField(p, "provider") && <div>
          <label className="block">
            <span className="mb-1 block text-[12px] font-medium text-ink-2">{t("settings-modelconfiguration.model_provider")}</span>
            <select className={`model-provider-select ${inputClass}`} value={draft.provider} disabled={busy} onChange={(e) => setDraft((d) => chooseProvider(d, e.target.value))} aria-describedby={claudeCodeOnly(p) ? onlyClaudeID : undefined}>
              <option value="">{follow || t("settings-modelconfiguration.follow_default")}</option>
              {draft.provider && !candidates.some((v) => v.id === draft.provider) && <option value={draft.provider} disabled={unavailableHeadlessProvider}>{draft.provider.startsWith("legacy.") ? t("settings-modelconfiguration.not_configured") : t("settings-modelconfiguration.provider_unavailable", { id: providerName(draft.provider, data?.providers) ?? draft.provider })}</option>}
              {candidates.map((v) => <option key={v.id} value={v.id}>{providerLabels.get(v.id)}</option>)}
            </select>
          </label>
          {incompatibleProviderStatus && <p role="alert" data-incompatible-provider-status className="mt-1.5 rounded-control bg-inset px-3 py-2 text-xs leading-relaxed text-red">{incompatibleProviderStatus}</p>}
          {/* the In-meeting conversation: why only these providers are offered (#7980) */}
          {claudeCodeOnly(p) && <span id={onlyClaudeID} data-testid="claude-code-only" className="mt-1 block text-submeta text-ink-3">{t("settings-modelconfiguration.claude_code_only")}</span>}
        </div>}
        {previewForm && <div data-execution-preview><Pill wrap>{previewForm.label} · {previewForm.backend}</Pill></div>}
        <ClaudeAPIWarning warning={apiRisk.ready ? apiRisk.warning : (runsOn === p.effective.provider ? p.api_warning : "")} />
        {apiRisk.loaded && directAPI && <DirectAPIEditor key={`${manager}:${chosen.id}:${draft.provider}`} manager={manager} purpose={p} provider={chosen} draft={draft}
          disabled={busy} effortAllowed={effortAllowed} onChange={(patch) => setDraft((value) => ({ ...value, ...patch }))} />}
        {apiRisk.loaded && editableModel && apiModelProvider && <PurposeApiModelSelect key={apiModelProvider.id} manager={manager} provider={apiModelProvider}
          value={draft.model} disabled={busy} emptyLabel={inheritsModelFromParent ? modelDefaultLabel : t("settings-modelconfiguration.provider_default")}
          placeholder={inheritedModel || apiModelProvider.model} onChange={changeModel} />}
        {editableModel && !apiModelProvider && <div className="block">
          <span className="mb-1 block text-[12px] font-medium text-ink-2">{t("settings-modelconfiguration.specific_model")}</span>
          {p.kind === "plugin" ? <select aria-label={t("settings-modelconfiguration.specific_model")} className={inputClass} value={draft.model} disabled={busy || (!!modelsError && models.length === 0)} onChange={(e) => setDraft((d) => ({ ...d, model: e.target.value }))}>
            <option value="">{t("settings-modelconfiguration.follow_extension_default")}</option>
            {draft.model && !models.some((m) => m.id === draft.model) && <option value={draft.model}>{t("settings-modelconfiguration.model_current", { id: draft.model })}</option>}
            {models.map((m) => <option key={m.id} value={m.id}>{m.name || m.id}</option>)}
          </select> : picker ? <div inert={busy}><Suspense fallback={<Loading />}><ModelPicker
            models={launcherList}
            model={launcherBinding.model}
            followed={!draft.provider && resolved?.model ? { ...inherited, model: inherited.model || resolved.model, effort: inherited.effort || resolved.effort } : inherited}
            defaultLabel={modelDefaultLabel}
            ariaLabel={t("settings-modelconfiguration.specific_model")}
            open={picking}
            onToggle={() => setPicking((o) => !o)}
            query={query}
            onQuery={setQuery}
            search={search}
            onPick={(id) => {
              const patch = launcherBinding.pickModel(id);
              const nextModel = patch.model ?? "";
              const nextIsOrch = isOrchestratorModelId(nextModel || (!draft.provider ? inheritedModel : ""));
              setDraft((d) => ({
                ...d,
                ...patch,
                ...(nextIsOrch ? { effort: "" } : { orchestrator: undefined }),
              }));
              setPicking(false);
              setQuery("");
            }}
            onReload={reloadList}
            custom
            failedNote={t("settings-modelconfiguration.list_failed")}
          /></Suspense></div> : <>
            <input aria-label={t("settings-modelconfiguration.specific_model")} className={`${inputClass} font-mono`} value={draft.model} disabled={busy}
              placeholder={(!draft.provider && resolvedModelDisplay(resolved)) || (following && inherited.model) || chosen?.model || p.effective?.model || modelDefaultLabel}
              spellCheck={false} autoComplete="off" onChange={(e) => changeModel(e.target.value)} />
            <ModelIdValidation value={draft.model} disabled={busy} onFix={changeModel} />
          </>}
          <span className="mt-1 block text-[11px] text-ink-3">
            {!picker ? t("settings-modelconfiguration.field_hint")
              : listMachine ? (inheritsModelFromParent ? t("settings-modelconfiguration.picker_hint_inherit_machine", { machine: listMachine }) : t("settings-modelconfiguration.picker_hint_provider_machine", { machine: listMachine }))
              : inheritsModelFromParent ? t("settings-modelconfiguration.picker_hint_inherit") : t("settings-modelconfiguration.picker_hint_provider")}
          </span>
          {modelsError && <span role="alert" className="mt-1 block text-[11px] text-red">{t("settings-modelconfiguration.extension_list_error", { error: modelsError })}</span>}
          {launcherList.status === "error" && (
            <span role="alert" className="mt-1 flex items-center gap-2 text-[11px] text-ink-3">
              <span className="min-w-0 truncate" title={launcherList.error}>{t("settings-modelconfiguration.list_error", { error: launcherList.error ?? "" })}</span>
              <button type="button" onClick={reloadList} className="shrink-0 font-medium whitespace-nowrap text-accent-ink hover:underline">{t("settings-modelconfiguration.retry")}</button>
            </span>
          )}
        </div>}
        {isOrchestratorModel && supportsField(p, "model") && (
          <OrchestratorPickers
            models={launcherList.list?.models ?? []}
            value={draft.orchestrator}
            defaults={orchDefaults}
            disabled={busy}
            onChange={(orchestrator) => setDraft((d) => ({ ...d, orchestrator }))}
          />
        )}
        {!directAPI && !unavailableHeadlessProvider && effortAllowed && !isOrchestratorModel && (apiEffort && (chosen?.api === "chat" || apiEffort.known) ? <DirectEffortSelect state={apiEffort} value={draft.effort} inherited={resolvedDefaultEffort} disabled={busy}
          onChange={(effort) => setDraft((d) => ({ ...d, effort }))} /> : <LauncherEffortSelect
          {...launcherBinding} defaultEffort={launcherBinding.defaultEffort || resolvedDefaultEffort} className={inputClass} disabled={busy || launcherList.status === "loading"}
          onChange={(effort) => setDraft((d) => ({ ...d, ...launcherBinding.pickEffort(effort) }))} />)}
        {runtimes.length > 0 && <div className="block">
          <span className="mb-1 block text-[12px] font-medium text-ink-2">{t("settings-modelconfiguration.runtime")}</span>
          <Segmented label={t("settings-modelconfiguration.runtime")} value={chosenAgent === "claude" ? draft.runtime : "cli"} options={runtimes.map((r) => ({ v: r.id, label: r.label }))}
            onChange={(runtime) => { if (!busy && chosenAgent === "claude") setDraft((d) => ({ ...d, runtime })); }} />
          {chosenAgent === "claude" && <span className="mt-1 block text-[11px] text-ink-3">{t("settings-modelconfiguration.runtime_hint")}</span>}
        </div>}
        {mainMismatch && <p data-main-chat-agent-setting className="rounded-control bg-inset px-3 py-2 text-xs leading-relaxed text-ink-2">
          {t("settings-modelconfiguration.main_other_kind", { configured: configuredMainName, actual: actualMainName })}
        </p>}
        {configDirs.length > 0 && <div className="block">
          <span className="mb-1 block text-label font-medium text-ink-2">{t("settings-modelconfiguration.config_dir")}</span>
          <Segmented label={t("settings-modelconfiguration.config_dir")} value={draft.config_dir ?? "private"} options={configDirs.map((c) => ({ v: c.id, label: c.label }))}
            onChange={(config_dir) => { if (!busy) setDraft((d) => ({ ...d, config_dir })); }} />
          <span className="mt-1 block text-submeta text-ink-3">{t("settings-modelconfiguration.config_dir_hint")}</span>
        </div>}
        <p className="text-[11.5px] leading-relaxed text-ink-3">{p.kind === "plugin" ? t("settings-modelconfiguration.save_note_plugin") : t("settings-modelconfiguration.save_note")}</p>
      </div>}
      {error && <p role="alert" className="mt-3 text-[12px] text-red">{error}</p>}
      {(conflict || (!p && error)) && <Button tone="secondary" disabled={busy} onClick={() => void load(true)}>{conflict ? t("settings-modelconfiguration.reload_discard") : t("settings-modelconfiguration.retry")}</Button>}
    </Dialog>
  );
}
