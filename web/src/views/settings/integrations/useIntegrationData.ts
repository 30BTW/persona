import { useCallback, useEffect, useMemo } from "react";
import type { IntegrationCategoryMeta } from "../../../lib/capabilities-catalog-wire";
import { hubHasExt } from "../../../lib/extension-api";
import { onAuthChange } from "../../../lib/extension-auth";
import { watchOperations } from "../../../lib/extension-operations";
import { EXTENSIONS_CHANGED } from "../../../lib/extension-prompts";
import { supportsIntegrationsProjection } from "../../../lib/integrations-projection";
import { INTEGRATION_KINDS, type IntegrationKind } from "../../../lib/integrations-projection-wire";
import { sameManager } from "../../../lib/manager-choice";
import { useRoster } from "../../../lib/managers";
import { isResumed } from "../../../lib/reconnect";
import { ownedAssistant } from "../../../lib/scoped-assistant-api";
import { isIntegrationDetailRoute, type IntegrationsRoute } from "../../../lib/settings-href";
import { onHubEvent, useStore } from "../../../lib/store";
import { useInboxSourcesShown, useSubscriptionsShown } from "../../../lib/subscriptions";
import { isIntegrationRowSelected, resolveIntegrationTarget, resolveSourceItem, type IntegrationItem } from "./catalog";
import { legacyDetailModel, legacyDetailModuleOff, legacyDetailTarget, readLegacySettingsAccess, useLegacyCatalogAdapter } from "./compat/legacy-catalog-adapter";
import { capabilityDetailModel, projectedDetailModel, projectedIntegrationTarget } from "./projectedDetail";
import { integrationResourceKey } from "./model";
import {
  capabilityCatalogItem, capabilityResource, projectedCatalogItem, projectedResource, projectionSourceErrors,
} from "./projectedCatalog";
import {
  useCapabilitiesCatalogProjection, useCapabilityDetailProjection, useIntegrationCatalogProjection,
  useIntegrationDetailProjection, useIntegrationProjectionMode, useIntegrationRead, useProjectedMarkets,
} from "./useIntegrationProjection";
import { useScopedAssistant } from "./useScopedAssistant";

const EMPTY: IntegrationItem[] = [];
const EMPTY_CATEGORIES: readonly IntegrationCategoryMeta[] = [];

/** Negotiates one reader per assistant (`capabilities_catalog_v1` -> `integrations_projection_v1` -> legacy) and exposes a common catalog and detail to Settings. */
export function useIntegrationData(route: IntegrationsRoute, manager: string, split: boolean, crossAssistant: boolean) {
  const { view } = route;
  const sourceState = view.kind === "source" ? view.state : undefined;
  const showDetail = isIntegrationDetailRoute(view);
  const roster = useRoster();
  const mode = useIntegrationProjectionMode(manager);
  const legacy = mode.mode === "legacy";
  const capabilities = mode.mode === "capabilities";
  const projected = mode.mode === "projection";
  const hasV1Projection = supportsIntegrationsProjection(roster, manager);
  const needsCatalog = view.kind === "list" || split || view.kind === "source" || view.kind === "builtin" || view.kind === "builtin_module";
  const projectCapabilitiesCatalog = capabilities && needsCatalog;
  const projectV1Catalog = projected && needsCatalog;
  const projectCatalog = projectCapabilitiesCatalog || projectV1Catalog;
  const hasExtensions = useStore((s) => hubHasExt(s.features, "manager"));
  const hasSubscriptions = useSubscriptionsShown();
  const hasInboxSources = useInboxSourcesShown();

  const { client } = useScopedAssistant(ownedAssistant(manager), "integrations", "catalog");
  const legacyCatalog = useLegacyCatalogAdapter(legacy, client);
  const legacyAccess = useIntegrationRead(manager, "legacy-integration-access", "", legacy && showDetail ? readLegacySettingsAccess : undefined);
  const capCatalog = useCapabilitiesCatalogProjection(manager, projectCapabilitiesCatalog);
  const v1Catalog = useIntegrationCatalogProjection(manager, projectV1Catalog);
  const markets = useProjectedMarkets(manager, projectCatalog && hasExtensions && !crossAssistant);

  const capResource = capabilities ? capabilityResource(view, capCatalog.value?.items) : null;
  const v1Resource = projected ? projectedResource(view, v1Catalog.value?.items)
    : capabilities && capResource && INTEGRATION_KINDS.includes(capResource.kind as IntegrationKind)
      ? { kind: capResource.kind as IntegrationKind, id: capResource.id }
      : null;
  const useCapabilityDetail = capabilities && showDetail && Boolean(capResource) && (!v1Resource || !hasV1Projection);
  const useV1Detail = showDetail && Boolean(v1Resource) && (projected || (capabilities && hasV1Projection && !useCapabilityDetail));

  const catalogReadyForSource = capabilities ? Boolean(capCatalog.value) : Boolean(v1Catalog.value);
  const capDetail = useCapabilityDetailProjection(manager, useCapabilityDetail && (!sourceState || catalogReadyForSource) ? capResource : null);
  const v1Detail = useIntegrationDetailProjection(manager, useV1Detail && (!sourceState || catalogReadyForSource) ? v1Resource : null);

  const refreshCapCatalog = capCatalog.refresh;
  const refreshV1Catalog = v1Catalog.refresh;
  const refreshMarkets = markets.refresh;
  const refreshCapDetail = capDetail.refresh;
  const refreshV1Detail = v1Detail.refresh;
  const refreshLegacy = legacyCatalog.refresh;
  const refreshAccess = legacyAccess.refresh;
  const refreshLegacySubscriptions = legacyCatalog.refreshSubscriptions;
  const reloadDetail = useCallback(() => {
    if (useCapabilityDetail) refreshCapDetail();
    if (useV1Detail) refreshV1Detail();
    if (projectCapabilitiesCatalog) refreshCapCatalog();
    if (projectV1Catalog) refreshV1Catalog();
    if (legacy && showDetail) refreshAccess();
  }, [
    legacy, showDetail, useCapabilityDetail, useV1Detail, projectCapabilitiesCatalog, projectV1Catalog,
    refreshCapDetail, refreshV1Detail, refreshCapCatalog, refreshV1Catalog, refreshAccess,
  ]);
  const reloadCatalog = useCallback(() => {
    reloadDetail();
    if (legacy) void refreshLegacy();
    if (projectCatalog) refreshMarkets();
  }, [legacy, projectCatalog, refreshMarkets, refreshLegacy, reloadDetail]);

  useEffect(() => {
    if (!(legacy || projectCatalog) || !(hasSubscriptions || hasInboxSources)) return;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const off = onHubEvent("subscription", () => {
      clearTimeout(timer);
      timer = setTimeout(() => {
        if (projectCapabilitiesCatalog) refreshCapCatalog();
        else if (projectV1Catalog) refreshV1Catalog();
        else void refreshLegacySubscriptions();
      }, 1000);
    });
    return () => {
      clearTimeout(timer);
      off();
    };
  }, [
    hasSubscriptions, hasInboxSources, legacy, projectCatalog, projectCapabilitiesCatalog, projectV1Catalog,
    refreshCapCatalog, refreshV1Catalog, refreshLegacySubscriptions,
  ]);

  // Coalesce operation notices that describe the same install, upgrade or uninstall.
  useEffect(() => {
    let active = true;
    let queued = false;
    const again = () => {
      if (queued) return;
      queued = true;
      queueMicrotask(() => {
        queued = false;
        if (active) reloadCatalog();
      });
    };
    window.addEventListener(EXTENSIONS_CHANGED, again);
    const stop = watchOperations(() => {});
    return () => {
      active = false;
      window.removeEventListener(EXTENSIONS_CHANGED, again);
      stop();
    };
  }, [reloadCatalog]);

  useEffect(() => onAuthChange((_id, _auth, from) => {
    if ((projectCatalog || useCapabilityDetail || useV1Detail) && from === manager) reloadDetail();
  }), [projectCatalog, useCapabilityDetail, useV1Detail, manager, reloadDetail]);
  useEffect(() => onHubEvent("hello", (m) => !isResumed(m) && reloadCatalog()), [reloadCatalog]);

  // Pure capabilities catalog preserves switched-off built-in modules (`module_off`) so users can discover and open them.
  const capabilityRows = useMemo(() => capCatalog.value?.items.map(capabilityCatalogItem) ?? EMPTY, [capCatalog.value]);
  const v1Rows = useMemo(() => v1Catalog.value?.items.filter((item) => item.availability.state !== "module_off").map(projectedCatalogItem)
    ?? EMPTY, [v1Catalog.value]);
  const items = legacy ? legacyCatalog.items : capabilities ? capabilityRows : v1Rows;
  const categories = capabilities ? (capCatalog.value?.categories ?? EMPTY_CATEGORIES) : EMPTY_CATEGORIES;

  const legacyTarget = legacy && showDetail && resolveIntegrationTarget(route, items, manager);
  const local = legacyTarget ? legacyDetailTarget(legacyTarget, manager) : undefined;
  const fullAccess = !legacyAccess.error && legacyAccess.value === true;
  const loadModel = useMemo(() => {
    if (useCapabilityDetail && capDetail.value) {
      return capabilityDetailModel(capDetail.value, reloadDetail, capDetail.loading);
    }
    if (useV1Detail && v1Detail.value) {
      return projectedDetailModel(v1Detail.value, reloadDetail, v1Detail.loading);
    }
    return undefined;
  }, [useCapabilityDetail, capDetail.value, capDetail.loading, useV1Detail, v1Detail.value, v1Detail.loading, reloadDetail]);
  const model = loadModel ?? (local && {
    ...legacyDetailModel(local.ref, fullAccess, reloadDetail, legacyAccess.loading),
    moduleOff: legacyDetailModuleOff(local.target, legacyCatalog.hasMail, legacyCatalog.larkModule),
  });
  const target = loadModel ? projectedIntegrationTarget(loadModel, view.kind === "channel" ? view.id : undefined)
    : local?.target;
  const activeResource = useCapabilityDetail ? capResource : v1Resource;
  const ready = legacy || (capabilities || projected) && (!activeResource || Boolean(loadModel));
  const sourceItem = legacy ? resolveSourceItem(route, items, manager)
    : loadModel?.ref.kind === activeResource?.kind && loadModel?.ref.id === activeResource?.id ? loadModel?.item : undefined;
  const source = sourceState && ready ? {
    state: sourceState,
    item: sourceItem || null,
    key: integrationResourceKey(manager, loadModel?.ref.kind === "subscription" ? "subscription" : "push_source",
      activeResource?.id ?? sourceItem?.id ?? sourceState),
    // Connector and extension source settings are addressed directly on the domain UI.
    editable: loadModel
      ? Boolean(activeResource && loadModel.canEdit("inbox_and_sync", activeResource.kind as IntegrationKind, activeResource.id))
      : capabilities || projected || fullAccess,
    model: loadModel,
  } : null;
  const selected = (item: IntegrationItem) => {
    if (item.ref && loadModel) {
      return item.ref.manager === loadModel.ref.manager && item.ref.kind === loadModel.ref.kind && item.ref.id === loadModel.ref.id;
    }
    if (item.ref && "id" in view) return view.kind === item.view.kind && view.id === item.id;
    return isIntegrationRowSelected(route, item, manager);
  };

  const errors = legacy ? legacyCatalog.errors : projected ? projectionSourceErrors(v1Catalog.value?.availability ?? []) : [];
  const loaded = legacy ? legacyCatalog.loaded : capabilities ? Boolean(capCatalog.value) : Boolean(v1Catalog.value);
  const activeCatalogError = capabilities ? capCatalog.error : v1Catalog.error;
  const activeCatalogErrorRaw = capabilities ? capCatalog.errorRaw : v1Catalog.errorRaw;
  const activeCatalogLoading = capabilities ? capCatalog.loading : v1Catalog.loading;
  const activeDetailError = useCapabilityDetail ? capDetail.error : v1Detail.error;
  return {
    items, selected, counts: projected ? v1Catalog.value?.counts : undefined,
    categories, supportsCategories: capabilities, catalogMode: mode.mode, hasInboxSources,
    hasFeishuBot: loaded
      ? items.some((it) => it.kind === "builtin" && it.id === "feishu-bot" && it.availabilityState !== "module_off" && sameManager(it.manager, manager))
      : legacyCatalog.larkModule,
    loaded, canShowEmpty: loaded && (legacy || capabilities || !errors.length),
    loading: legacy ? legacyCatalog.loading : activeCatalogLoading || mode.mode === "pending",
    markets: legacy ? legacyCatalog.markets : markets.value,
    errors,
    error: mode.mode === "error" ? mode.error : activeCatalogError,
    /** `error` is the hub's or the network's text, not the page's own sentence: a list folds it (#24539). */
    errorRaw: mode.mode === "error" ? mode.raw : activeCatalogErrorRaw,
    refresh: mode.mode === "error" ? mode.retry : reloadCatalog,
    detail: {
      ready, model, target: target && { ...target, manager }, source,
      error: mode.mode === "error" ? mode.error : activeDetailError ?? (sourceState && !catalogReadyForSource ? activeCatalogError : undefined),
      refresh: mode.mode === "error" ? mode.retry : reloadDetail,
    },
  };
}
