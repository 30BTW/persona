import { useCallback, useEffect, useMemo } from "react";
import { hubHasExt } from "../../../lib/extension-api";
import { onAuthChange } from "../../../lib/extension-auth";
import { watchOperations } from "../../../lib/extension-operations";
import { EXTENSIONS_CHANGED } from "../../../lib/extension-prompts";
import { sameManager } from "../../../lib/manager-choice";
import { isResumed } from "../../../lib/reconnect";
import { ownedAssistant } from "../../../lib/scoped-assistant-api";
import { isIntegrationDetailRoute, type IntegrationsRoute } from "../../../lib/settings-href";
import { onHubEvent, useStore } from "../../../lib/store";
import { useInboxSourcesShown, useSubscriptionsShown } from "../../../lib/subscriptions";
import { isIntegrationRowSelected, resolveIntegrationTarget, resolveSourceItem, type IntegrationItem } from "./catalog";
import { legacyDetailModel, legacyDetailModuleOff, legacyDetailTarget, readLegacySettingsAccess, useLegacyCatalogAdapter } from "./compat/legacy-catalog-adapter";
import { projectedDetailModel, projectedIntegrationTarget } from "./projectedDetail";
import { integrationResourceKey } from "./model";
import { projectedCatalogItem, projectedResource, projectionSourceErrors } from "./projectedCatalog";
import {
  useIntegrationCatalogProjection, useIntegrationDetailProjection, useIntegrationProjectionMode, useIntegrationRead, useProjectedMarkets,
} from "./useIntegrationProjection";
import { useScopedAssistant } from "./useScopedAssistant";

const EMPTY: IntegrationItem[] = [];

/** Negotiates one reader per assistant and exposes a common catalog and detail to Settings. */
export function useIntegrationData(route: IntegrationsRoute, manager: string, split: boolean, crossAssistant: boolean) {
  const { view } = route;
  const sourceState = view.kind === "source" ? view.state : undefined;
  const showDetail = isIntegrationDetailRoute(view);
  const mode = useIntegrationProjectionMode(manager);
  const legacy = mode.mode === "legacy";
  const projected = mode.mode === "projection";
  const projectCatalog = projected && (view.kind === "list" || split || view.kind === "source" || view.kind === "builtin");
  const projectDetail = projected && showDetail;
  const hasExtensions = useStore((s) => hubHasExt(s.features, "manager"));
  const hasSubscriptions = useSubscriptionsShown();
  const hasInboxSources = useInboxSourcesShown();

  const { client } = useScopedAssistant(ownedAssistant(manager), "integrations", "catalog");
  const legacyCatalog = useLegacyCatalogAdapter(legacy, client);
  const legacyAccess = useIntegrationRead(manager, "legacy-integration-access", "", legacy && showDetail ? readLegacySettingsAccess : undefined);
  const catalog = useIntegrationCatalogProjection(manager, projectCatalog);
  const markets = useProjectedMarkets(manager, projectCatalog && hasExtensions && !crossAssistant);
  const resource = projectedResource(view, catalog.value?.items);
  const detail = useIntegrationDetailProjection(manager, projectDetail && (!sourceState || catalog.value) ? resource : null);

  const refreshCatalog = catalog.refresh;
  const refreshMarkets = markets.refresh;
  const refreshDetail = detail.refresh;
  const refreshLegacy = legacyCatalog.refresh;
  const refreshAccess = legacyAccess.refresh;
  const refreshLegacySubscriptions = legacyCatalog.refreshSubscriptions;
  const reloadDetail = useCallback(() => {
    if (projectDetail) refreshDetail();
    if (projectCatalog) refreshCatalog();
    if (legacy && showDetail) refreshAccess();
  }, [legacy, showDetail, projectDetail, projectCatalog, refreshDetail, refreshCatalog, refreshAccess]);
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
      timer = setTimeout(() => projectCatalog ? refreshCatalog() : void refreshLegacySubscriptions(), 1000);
    });
    return () => {
      clearTimeout(timer);
      off();
    };
  }, [hasSubscriptions, hasInboxSources, legacy, projectCatalog, refreshCatalog, refreshLegacySubscriptions]);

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
    if ((projectCatalog || projectDetail) && from === manager) reloadDetail();
  }), [projectCatalog, projectDetail, manager, reloadDetail]);
  useEffect(() => onHubEvent("hello", (m) => !isResumed(m) && reloadCatalog()), [reloadCatalog]);

  const rows = useMemo(() => catalog.value?.items.filter((item) => item.availability.state !== "module_off").map(projectedCatalogItem)
    ?? EMPTY, [catalog.value]);
  const items = legacy ? legacyCatalog.items : rows;
  const legacyTarget = legacy && showDetail && resolveIntegrationTarget(route, items, manager);
  const local = legacyTarget ? legacyDetailTarget(legacyTarget, manager) : undefined;
  const fullAccess = !legacyAccess.error && legacyAccess.value === true;
  const loadModel = useMemo(() => detail.value && projectedDetailModel(detail.value, reloadDetail, detail.loading),
    [detail.value, reloadDetail, detail.loading]);
  const model = loadModel ?? (local && {
    ...legacyDetailModel(local.ref, fullAccess, reloadDetail, legacyAccess.loading),
    moduleOff: legacyDetailModuleOff(local.target, legacyCatalog.hasMail, legacyCatalog.larkModule),
  });
  const target = loadModel ? projectedIntegrationTarget(loadModel, view.kind === "channel" ? view.id : undefined)
    : local?.target;
  const ready = legacy || projected && (!resource || Boolean(loadModel));
  const sourceItem = legacy ? resolveSourceItem(route, items, manager)
    : loadModel?.ref.kind === resource?.kind && loadModel?.ref.id === resource?.id ? loadModel?.item : undefined;
  const source = sourceState && ready ? {
    state: sourceState,
    item: sourceItem || null,
    key: integrationResourceKey(manager, loadModel?.ref.kind === "subscription" ? "subscription" : "push_source",
      resource?.id ?? sourceItem?.id ?? sourceState),
    // Connector and extension source settings are addressed directly on the domain UI.
    editable: loadModel
      ? Boolean(resource && loadModel.canEdit("inbox_and_sync", resource.kind, resource.id))
      : projected || fullAccess,
    model: loadModel,
  } : null;
  const selected = (item: IntegrationItem) => {
    if (item.ref && loadModel) {
      return item.ref.manager === loadModel.ref.manager && item.ref.kind === loadModel.ref.kind && item.ref.id === loadModel.ref.id;
    }
    if (item.ref && "id" in view) return view.kind === item.view.kind && view.id === item.id;
    return isIntegrationRowSelected(route, item, manager);
  };

  const errors = legacy ? legacyCatalog.errors : projectionSourceErrors(catalog.value?.availability ?? []);
  const loaded = legacy ? legacyCatalog.loaded : !!catalog.value;
  return {
    items, selected, counts: catalog.value?.counts, hasInboxSources,
    hasFeishuBot: loaded ? items.some((it) => it.kind === "builtin" && it.id === "feishu-bot" && sameManager(it.manager, manager))
      : legacyCatalog.larkModule,
    loaded, canShowEmpty: loaded && (legacy || !errors.length),
    loading: legacy ? legacyCatalog.loading : catalog.loading || mode.mode === "pending",
    markets: legacy ? legacyCatalog.markets : markets.value,
    errors,
    error: mode.mode === "error" ? mode.error : catalog.error,
    /** `error` is the hub's or the network's text, not the page's own sentence: a list folds it (#24539). */
    errorRaw: mode.mode === "error" ? mode.raw : catalog.errorRaw,
    refresh: mode.mode === "error" ? mode.retry : reloadCatalog,
    detail: {
      ready, model, target: target && { ...target, manager }, source,
      error: mode.mode === "error" ? mode.error : detail.error ?? (sourceState && !catalog.value ? catalog.error : undefined),
      refresh: mode.mode === "error" ? mode.retry : reloadDetail,
    },
  };
}
