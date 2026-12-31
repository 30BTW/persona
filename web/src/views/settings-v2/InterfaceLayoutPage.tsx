// Settings v2 › Interface Layout Workbench (#28869 Phase 10-5 / 12-2 / 12-3 / 12-6).
// Thin lazy-loaded composition shell backed by layout-workbench controller hooks, modular views,
// scene-lazy preview canvas, unified canvas drag context, single-edit undo toast, and modular stylesheets.
import { Suspense, useCallback, useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { lazyPage } from "../../lib/lazy-page";
import { useTheme } from "../theme";
import { requiredFormFactorForTarget, resolveInterfaceLayoutAnchor } from "./interface-layout-search";
import { ControlFloatBar } from "./layout-workbench/ControlFloatBar";
import type { LayoutTransferMode } from "./layout-workbench/LayoutTransferDialog";
import { RegionQuickPopover } from "./layout-workbench/RegionQuickPopover";
import { UndoToast } from "./layout-workbench/UndoToast";
import { useStageScale } from "./layout-workbench/useStageScale";
import { useWorkbenchController } from "./layout-workbench/useWorkbenchController";
import type { InterfaceLayoutPageProps } from "./layout-workbench/useWorkbenchNavigation";
import { HistoryRestoreContext } from "./layout-workbench/useWorkbenchRestore";
import { WorkbenchFeed } from "./layout-workbench/WorkbenchFeed";
import { WorkbenchInspector } from "./layout-workbench/WorkbenchInspector";
import { WorkbenchStage } from "./layout-workbench/WorkbenchStage";
import { WorkbenchToolbar } from "./layout-workbench/WorkbenchToolbar";
import "./interface-layout.css";

const ServerRegionAdoptionDialog = lazyPage(() =>
  import("./layout-workbench/ServerPlanDialogs").then((m) => m.ServerRegionAdoptionDialog),
);

const ServerOverallAdoptionDialog = lazyPage(() =>
  import("./layout-workbench/ServerPlanDialogs").then((m) => m.ServerOverallAdoptionDialog),
);

const TemplateDiffDialog = lazyPage(() =>
  import("./layout-workbench/TemplateDiffDialog").then((m) => m.TemplateDiffDialog),
);
const LayoutTransferDialog = lazyPage(() =>
  import("./layout-workbench/LayoutTransferDialog").then((m) => m.LayoutTransferDialog),
);

const TimelineWorkbenchScene = lazyPage(() =>
  import("./layout-workbench/BackgroundScene").then((m) => m.TimelineWorkbenchScene),
);

const BackgroundTakeoverDialog = lazyPage(() =>
  import("./layout-workbench/BackgroundTakeoverDialog").then((m) => m.TimelineTakeoverDialog),
);

export type { InterfaceLayoutPageProps } from "./layout-workbench/useWorkbenchNavigation";

export function InterfaceLayoutPage({ onNavigate, targetAnchor }: InterfaceLayoutPageProps) {
  const controller = useWorkbenchController({ onNavigate });
  const [transferMode, setTransferMode] = useState<LayoutTransferMode | null>(null);
  const [templateDiffOpen, setTemplateDiffOpen] = useState(false);
  const { navigation, layout, sidebar, restore, status, undo, adoption, overallAdoption, timelineTakeover, edits } = controller;
  const {
    formFactor,
    scene,
    fullscreen,
    inspectorOpen,
    showHidden,
    activeRegionId,
    focusedItemId,
    setFloatBar,
    setRegionPopover,
    workbenchRef,
    locateTarget,
    handleSelectZone,
    handleSelectItem,
  } = navigation;
  const { snapshot, assistantName, regionsById, shownRegionsById, previewPinnedSavedPrompts } = layout;
  const { navArrangement } = sidebar;
  const { canWritePlacements } = status;

  const lastLocatedRef = useRef<{ anchor: string; snapshotLoaded: boolean } | null>(null);
  useEffect(() => {
    if (!targetAnchor) {
      lastLocatedRef.current = null;
      return;
    }
    const snapshotLoaded = Boolean(snapshot);
    if (
      lastLocatedRef.current?.anchor === targetAnchor &&
      (lastLocatedRef.current.snapshotLoaded || !snapshotLoaded)
    ) {
      return;
    }
    const resolved = resolveInterfaceLayoutAnchor(targetAnchor, regionsById);
    if (!resolved) return;

    if (resolved.itemId) {
      const requiredFormFactor = requiredFormFactorForTarget(resolved.regionId, resolved.itemId);
      if (requiredFormFactor && requiredFormFactor !== formFactor) {
        // Switch form factor first and wait for the next projection where the item resolves
        // so hidden controls get showHidden=true and ControlFloatBar opens cleanly.
        locateTarget({ regionId: resolved.regionId, itemId: resolved.itemId });
        return;
      }
      const matchedEntry = regionsById
        .get(resolved.regionId)
        ?.items.find((entry) => entry.item.id === resolved.itemId);
      if (!matchedEntry) {
        lastLocatedRef.current = { anchor: targetAnchor, snapshotLoaded };
        return;
      }
      lastLocatedRef.current = { anchor: targetAnchor, snapshotLoaded };
      locateTarget({
        regionId: resolved.regionId,
        itemId: resolved.itemId,
        isHidden: matchedEntry.visibility === "hidden",
      });
      return;
    }

    lastLocatedRef.current = { anchor: targetAnchor, snapshotLoaded };
    locateTarget({ regionId: resolved.regionId });
  }, [formFactor, locateTarget, regionsById, snapshot, targetAnchor]);

  const liveTheme = useTheme();
  const previewDark =
    liveTheme === "dark" ||
    (liveTheme === "system" &&
      typeof document !== "undefined" &&
      document.documentElement.classList.contains("dark"));

  const handleCanvasInteractStart = useCallback(() => {
    setFloatBar(null);
    setRegionPopover(null);
  }, [setFloatBar, setRegionPopover]);

  const {
    stageViewportRef,
    baseW,
    baseH,
    effectiveScale,
    pan,
    scaledW,
    scaledH,
    zoomPercent,
    isViewModified,
    stepZoom,
    zoomByFactor,
    setPan,
    applyPinchTransform,
    resetView,
  } = useStageScale({
    formFactor,
    fullscreen,
    inspectorOpen,
    scene,
    onInteractStart: handleCanvasInteractStart,
  });

  const { setScene } = navigation;
  const handleStageSelectItem = useCallback(
    (regionId: string, itemId: string, anchor: HTMLElement | null) => {
      if (regionId === "core/message.process-blocks" && itemId === "core/message.background-activity") {
        setFloatBar(null);
        setRegionPopover(null);
        setScene("timeline");
        return;
      }
      handleSelectItem(regionId, itemId, anchor);
    },
    [handleSelectItem, setFloatBar, setRegionPopover, setScene],
  );

  const topbarEl = (
    <WorkbenchToolbar
      controller={controller}
      previewDark={previewDark}
      effectiveScale={effectiveScale}
      zoomPercent={zoomPercent}
      isViewModified={isViewModified}
      onStepZoom={stepZoom}
      onResetView={resetView}
      onOpenTransfer={setTransferMode}
      onOpenTemplateDiff={() => setTemplateDiffOpen(true)}
    />
  );

  const stageEl = (
    <WorkbenchStage
      stageViewportRef={stageViewportRef}
      previewDark={previewDark}
      baseW={baseW}
      baseH={baseH}
      effectiveScale={effectiveScale}
      pan={pan}
      scaledW={scaledW}
      scaledH={scaledH}
      zoomPercent={zoomPercent}
      assistantName={assistantName}
      formFactor={formFactor}
      scene={scene}
      regionsById={shownRegionsById}
      navArrangement={navArrangement}
      activeRegionId={activeRegionId}
      focusedItemId={focusedItemId}
      showHidden={showHidden}
      pinnedSavedPrompts={previewPinnedSavedPrompts}
      canWritePlacements={canWritePlacements}
      onComposerDrop={edits.handleCanvasComposerDrop}
      onComposerStepOrder={edits.handleComposerStepOrder}
      onComposerSwitchSlot={edits.handleComposerSwitchSlot}
      onPanChange={setPan}
      onZoomByFactor={zoomByFactor}
      onPinchTransform={applyPinchTransform}
      onInteractStart={handleCanvasInteractStart}
      onSelectZone={handleSelectZone}
      onSelectItem={handleStageSelectItem}
    />
  );

  const workbenchContent = (
    <HistoryRestoreContext.Provider value={restore.historyContext}>
      <div
        ref={workbenchRef}
        className="uil-root"
        data-interface-layout-page=""
        data-uil-fullscreen={fullscreen ? "true" : undefined}
        data-testid="interface-layout-page"
      >
        {fullscreen ? (
          <div className="uil-fs-shell">
            {topbarEl}
            {scene === "timeline" ? (
              <div className="uil-fs-body">
                <Suspense fallback={null}>
                  <TimelineWorkbenchScene
                    controller={controller}
                    previewDark={previewDark}
                    fullscreen
                    inspectorOpen={inspectorOpen}
                  />
                </Suspense>
              </div>
            ) : (
              <div className="uil-fs-body">
                <div className="uil-fs-stage-col">{stageEl}</div>
                {inspectorOpen && (
                  <aside className="uil-fs-inspector-col">
                    <WorkbenchInspector controller={controller} />
                  </aside>
                )}
              </div>
            )}
          </div>
        ) : (
          <>
            <div className="uil-workbench">
              {topbarEl}
              {scene === "timeline" ? (
                <Suspense fallback={null}>
                  <TimelineWorkbenchScene controller={controller} previewDark={previewDark} />
                </Suspense>
              ) : (
                stageEl
              )}
            </div>
            {scene !== "timeline" && <WorkbenchFeed controller={controller} />}
          </>
        )}
      </div>
    </HistoryRestoreContext.Provider>
  );

  const overlays = (
    <>
      <ControlFloatBar controller={controller} effectiveScale={effectiveScale} />
      <RegionQuickPopover controller={controller} effectiveScale={effectiveScale} />
      <UndoToast
        item={undo.pending}
        undoing={undo.undoing}
        onUndo={() => void undo.execute()}
        onDismiss={undo.dismiss}
      />
      {adoption.activeServerPlan && adoption.activeResolved && typeof document !== "undefined" &&
        createPortal(
          <Suspense fallback={null}>
            <ServerRegionAdoptionDialog
              serverPlan={adoption.activeServerPlan}
              resolved={adoption.activeResolved}
              canWrite={canWritePlacements}
              busy={status.busy}
              conflictNotice={adoption.conflictNotice}
              onConfirmServerPlan={(plan, selectedKeys) => void adoption.confirmServerPlan(plan, selectedKeys)}
              onCancel={adoption.closePreview}
              onDismiss={overallAdoption.dismiss}
            />
          </Suspense>,
          document.body,
        )}
      {overallAdoption.open && typeof document !== "undefined" &&
        createPortal(
          <Suspense fallback={null}>
            <ServerOverallAdoptionDialog
              serverPlan={overallAdoption.serverPlan}
              loading={overallAdoption.loading}
              loadError={overallAdoption.loadError}
              regionsById={regionsById}
              canWrite={canWritePlacements}
              busy={status.busy}
              conflictNotice={overallAdoption.conflictNotice}
              onConfirmServerPlan={(plan, selectedKeys) => void overallAdoption.confirmServerPlan(plan, selectedKeys)}
              onRetryLoad={overallAdoption.retryLoad}
              onCancel={overallAdoption.closePreview}
            />
          </Suspense>,
          document.body,
        )}
      {timelineTakeover.pending && layout.snapshot && typeof document !== "undefined" &&
        createPortal(
          <Suspense fallback={null}>
            <BackgroundTakeoverDialog
              snapshot={layout.snapshot}
              scope={timelineTakeover.pending.scope}
              pendingOps={timelineTakeover.pending.followUpOps}
              canWrite={canWritePlacements}
              busy={status.busy}
              conflictNotice={timelineTakeover.conflictNotice}
              onConfirm={(keepInactive) => void timelineTakeover.confirm(keepInactive)}
              onCancel={timelineTakeover.cancel}
            />
          </Suspense>,
          document.body,
        )}
      {templateDiffOpen && controller.template.available && typeof document !== "undefined" &&
        createPortal(
          <Suspense fallback={null}>
            <TemplateDiffDialog scope={navigation.effectiveScope} onClose={() => setTemplateDiffOpen(false)} />
          </Suspense>,
          document.body,
        )}
      {transferMode && typeof document !== "undefined" &&
        createPortal(
          <Suspense fallback={null}>
            <LayoutTransferDialog
              mode={transferMode}
              controller={controller}
              onClose={() => setTransferMode(null)}
            />
          </Suspense>,
          document.body,
        )}
    </>
  );

  if (fullscreen && typeof document !== "undefined") {
    return (
      <>
        {createPortal(workbenchContent, document.body)}
        {overlays}
      </>
    );
  }
  return (
    <>
      {workbenchContent}
      {overlays}
    </>
  );
}
