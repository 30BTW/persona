// Settings v2 › Interface Layout Workbench (#28869 Phase 2-a2).
// Official production workbench backed directly by ui-placements-client.ts, ui-placements-edits.ts,
// ui-placements-projection.ts, ui-placements-registry.ts, and sidebar-pages.ts (zero fake writes,
// zero double writes, zero preview side effects).
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { createPortal } from "react-dom";
import { enabledNavItems, useModuleStates } from "../../core/module-host";
import { t } from "../../i18n";
import { useShownManager } from "../../lib/manager-choice";
import { currentRoster, managerOf, onRoster } from "../../lib/managers";
import { parse } from "../../lib/router";
import { useSavedPromptRowSnapshot } from "../../lib/saved-prompt-rows";
import type { SettingsV2Route } from "../../lib/settings/compat-routes";
import {
  addPageGroup,
  arrangeSections,
  chosen,
  movePage,
  removePageGroup,
  renamePageGroup,
  resetSidebarPrefs,
  useSidebarPrefs,
} from "../../lib/sidebar-pages";
import {
  patchPrivateUIPlacements,
  patchPublicUIPlacements,
  usePrivateUIPlacements,
  usePrivateUIPlacementsReadOnly,
  usePublicUIPlacements,
  usePublicUIPlacementsReadOnly,
  type PrivatePlacementPatchResult,
  type PublicPlacementPatchResult,
} from "../../lib/ui-placements-client";
import type { UIPlacementEdit } from "../../lib/ui-placements-edits";
import type { UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import {
  uIPlacementID,
  uIPlacementRegionID,
  type UIPlacementScope,
  type UIPlacementVisibility,
} from "../../lib/ui-placements-wire";
import { toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { scrollBehavior } from "../../ui/stream/motion";
import { arrangePageList, MORE_GROUP, movePageIn } from "../SidebarPageList";
import type { NavPage } from "../SidebarParts";
import { COMPOSER_SAVED_PROMPTS_REGION } from "../chat/composer-saved-prompt-placements";
import { setTheme, useTheme } from "../theme";
import {
  DESKTOP_BASE_H,
  DESKTOP_BASE_W,
  InterfaceLayoutPreview,
  navPagePlacementId,
  parseNavPagePlacementId,
  PHONE_BASE_H,
  PHONE_BASE_W,
} from "./InterfaceLayoutPreview";
import {
  getWorkbenchItem,
  getWorkbenchRegion,
  SIDEBAR_PAGE_MANAGEMENT,
  WORKBENCH_DOMAINS,
  WORKBENCH_REGIONS,
  type WorkbenchManagementLink,
  type WorkbenchPlatform,
  type WorkbenchRegionDef,
  type WorkbenchScene,
  type WorkbenchVariantDef,
} from "./interface-layout-catalog";
import {
  buildAdoptEntryOps,
  buildCopyScopeBatch,
  buildReorderOps,
  buildResetRegionOps,
  buildSetVariantOp,
  COPY_TARGET_OPTIONS,
  hasRecommendedPrivateSavedPrompts,
  resolveEffectiveScope,
  resolvePrivateSavedPromptsRegion,
  resolveWorkbenchRegion,
  type ResolvedSavedPromptPlacement,
  type ResolvedWorkbenchItem,
  type ResolvedWorkbenchRegion,
  type TargetScopeMode,
} from "./interface-layout-model";
import "./interface-layout.css";

export interface InterfaceLayoutPageProps {
  onNavigate?: (
    route: SettingsV2Route,
    opts?: { returnToLayout?: { sourceLabel: string } },
  ) => void;
}

interface FloatBarState {
  regionId: string;
  itemId: string;
  anchor: HTMLElement;
}

interface FloatBarCoords {
  left: number;
  top: number;
}

type FeedFilter = "all" | "navigation" | "chat" | "workspace" | "modified" | "hidden";

const EMBEDDED_DESKTOP_MAX_SCALE = 0.64;
const EMBEDDED_PHONE_MAX_HEIGHT = 430;
const FULLSCREEN_MAX_SCALE = 0.88;
const MIN_SCALE = 0.34;
const MAX_SCALE = 1.0;
const ZOOM_STEP = 0.06;

function visibilityModesFor(region: WorkbenchRegionDef): readonly UIPlacementVisibility[] {
  if (region.containerKind === "ordered_with_more") return ["pinned", "more", "hidden"];
  return ["pinned", "hidden"];
}

function visibilityLabelFor(region: WorkbenchRegionDef, mode: UIPlacementVisibility): string {
  if (region.id === "core/navigation.mobile-tab-bar") {
    return t(mode === "pinned" ? "settings-ui-layout.vis_tab_pinned" : "settings-ui-layout.vis_tab_hidden");
  }
  return t(`settings-ui-layout.vis_${mode}`);
}

function formatClients(clients: readonly WorkbenchPlatform[]): string {
  return clients.map((c) => t(`settings-ui-layout.platform_${c}`)).join(" · ");
}

function scopeLabelFor(scope: UIPlacementScope): string {
  switch (scope) {
    case "web:regular":
      return t("settings-ui-layout.scope_web_regular");
    case "web:compact":
      return t("settings-ui-layout.scope_web_compact");
    case "regular":
      return t("settings-ui-layout.scope_all_regular");
    case "compact":
      return t("settings-ui-layout.scope_all_compact");
    case "global":
      return t("settings-ui-layout.scope_global");
    default:
      return scope;
  }
}

/** Pure, side-effect-free sidebar page catalog (reads only already-loaded module definitions and i18n, zero fetches). */
function usePureSidebarPages(): NavPage[] {
  const moduleStates = useModuleStates();
  return useMemo(() => {
    void moduleStates;
    const builtins: NavPage[] = [
      { k: "home", to: { name: "home" }, icon: "grid", label: t("sidebar.nav_home") },
      { k: "inbox", to: { name: "inbox" }, icon: "inbox", label: t("sidebar.nav_inbox") },
      { k: "todos", to: { name: "todos" }, icon: "todo", label: t("sidebar.nav_todos") },
      { k: "routines", to: { name: "routines" }, icon: "clock", label: t("sidebar.nav_routines") },
      { k: "kb", to: { name: "kb" }, icon: "book", label: t("sidebar.nav_kb") },
      { k: "machines", to: { name: "machines" }, icon: "machine", label: t("sidebar.nav_machines") },
      { k: "review-center", to: { name: "review-center" }, icon: "read", label: t("review-sharing.nav_title") },
      { k: "settings", to: { name: "settings" }, icon: "gear", label: t("sidebar.nav_settings") },
    ];
    const moduleEntries: NavPage[] = enabledNavItems().map((m) => ({
      k: m.key,
      to: parse(m.path),
      icon: m.icon,
      label: m.label(),
    }));
    const seen = new Set(builtins.map((p) => p.k));
    const merged = [...builtins];
    for (const mod of moduleEntries) {
      if (seen.has(mod.k)) continue;
      seen.add(mod.k);
      // Place enabled module pages right before Settings, matching SidebarParts.
      merged.splice(merged.length - 1, 0, mod);
    }
    return merged;
  }, [moduleStates]);
}

function VariantThumb({ kind }: { kind: WorkbenchVariantDef["thumb"] }) {
  return (
    <span className="uil-style-thumb" data-thumb={kind} aria-hidden="true">
      {kind === "rail" ? (
        <>
          <span className="uil-th-rail" />
          <span className="uil-th-body" />
        </>
      ) : kind === "pill" ? (
        <span className="uil-th-pill" />
      ) : kind === "compact" ? (
        <>
          <span className="uil-th-bar uil-th-bar-slim" />
          <span className="uil-th-lines">
            <span className="uil-th-line" />
            <span className="uil-th-line uil-th-line-short" />
          </span>
        </>
      ) : kind === "enhanced" ? (
        <>
          <span className="uil-th-bar uil-th-bar-accent" />
          <span className="uil-th-lines">
            <span className="uil-th-line" />
            <span className="uil-th-line uil-th-line-short" />
          </span>
        </>
      ) : (
        <>
          <span className="uil-th-bar" />
          <span className="uil-th-lines">
            <span className="uil-th-line" />
            <span className="uil-th-line uil-th-line-short" />
          </span>
        </>
      )}
    </span>
  );
}

export function InterfaceLayoutPage({ onNavigate }: InterfaceLayoutPageProps) {
  const snapshot = usePublicUIPlacements();
  const readOnlyReason = usePublicUIPlacementsReadOnly();
  const privateSnapshot = usePrivateUIPlacements();
  const privateReadOnlyReason = usePrivateUIPlacementsReadOnly();
  const sidebarPrefs = useSidebarPrefs();
  const roster = useSyncExternalStore(onRoster, currentRoster);
  const shownManagerId = useShownManager();
  const assistantName = managerOf(roster, shownManagerId)?.name || "Persona";
  const liveTheme = useTheme();
  const previewDark =
    liveTheme === "dark" ||
    (liveTheme === "system" &&
      typeof document !== "undefined" &&
      document.documentElement.classList.contains("dark"));

  const [formFactor, setFormFactor] = useState<UIPlacementFormFactor>(() =>
    typeof window !== "undefined" && window.innerWidth > 0 && window.innerWidth < 768 ? "compact" : "regular",
  );
  const [scopeMode, setScopeMode] = useState<TargetScopeMode>("client");
  const [scene, setScene] = useState<WorkbenchScene>("chat");
  const [fullscreen, setFullscreen] = useState(false);
  const [inspectorOpen, setInspectorOpen] = useState(true);
  const [deckTab, setDeckTab] = useState<"current" | "all">("current");
  const [deckFilter, setDeckFilter] = useState<"all" | "hidden">("all");
  const [feedFilter, setFeedFilter] = useState<FeedFilter>("all");
  const [showHidden, setShowHidden] = useState(false);
  const [locateOpen, setLocateOpen] = useState(false);
  const [scopeMenuOpen, setScopeMenuOpen] = useState(false);
  const [copyMenuOpen, setCopyMenuOpen] = useState(false);
  const [openInfoRegionId, setOpenInfoRegionId] = useState<string | null>(null);
  const [activeRegionId, setActiveRegionId] = useState<string>("core/conversation.header");
  const [focusedItemId, setFocusedItemId] = useState<string | null>(null);
  const [floatBar, setFloatBar] = useState<FloatBarState | null>(null);
  const [floatCoords, setFloatCoords] = useState<FloatBarCoords | null>(null);
  const [customScale, setCustomScale] = useState<number | null>(null);
  const [stageBox, setStageBox] = useState<{ width: number; height: number }>({ width: 1080, height: 760 });
  const [saving, setSaving] = useState(false);
  const [conflictNotice, setConflictNotice] = useState<string | null>(null);
  const [privateSaving, setPrivateSaving] = useState(false);
  const [privateConflictNotice, setPrivateConflictNotice] = useState<string | null>(null);

  // Drag-and-drop state
  const [dragId, setDragId] = useState<string | null>(null);
  const [dropTarget, setDropTarget] = useState<{ id: string; pos: "before" | "after" } | null>(null);
  const [dropGroupId, setDropGroupId] = useState<string | null>(null);

  // Sidebar navigation group create & rename state
  const [creatingGroup, setCreatingGroup] = useState(false);
  const [newGroupName, setNewGroupName] = useState("");
  const [renamingGroupId, setRenamingGroupId] = useState<string | null>(null);
  const [renameGroupValue, setRenameGroupValue] = useState("");

  const workbenchRef = useRef<HTMLDivElement>(null);
  const stageViewportRef = useRef<HTMLDivElement>(null);
  const locateRef = useRef<HTMLDivElement>(null);
  const scopeRef = useRef<HTMLDivElement>(null);
  const copyRef = useRef<HTMLDivElement>(null);
  const floatBarRef = useRef<HTMLDivElement>(null);
  const feedCardRefs = useRef<Map<string, HTMLElement | null>>(new Map());

  const effectiveScope = useMemo(
    () => resolveEffectiveScope(formFactor, scopeMode),
    [formFactor, scopeMode],
  );
  const explicitPatchScope = scopeMode === "client" ? undefined : scopeMode;

  const canWritePlacements = !readOnlyReason && Boolean(snapshot) && !saving;
  const canWritePrivate =
    !privateReadOnlyReason &&
    Boolean(privateSnapshot) &&
    privateSnapshot?.layout.owner.manager_id === shownManagerId &&
    !privateSaving;

  useEffect(() => {
    setPrivateConflictNotice(null);
  }, [shownManagerId]);

  const hasPrivateRecommendations = useMemo(
    () => hasRecommendedPrivateSavedPrompts(privateSnapshot, effectiveScope, shownManagerId),
    [privateSnapshot, effectiveScope, shownManagerId],
  );
  const savedPromptCatalog = useSavedPromptRowSnapshot(hasPrivateRecommendations);
  const privateResolved = useMemo(
    () => resolvePrivateSavedPromptsRegion(privateSnapshot, effectiveScope, savedPromptCatalog, shownManagerId),
    [privateSnapshot, effectiveScope, savedPromptCatalog, shownManagerId],
  );
  const previewPinnedSavedPrompts = useMemo(
    () =>
      privateResolved.items
        .filter((entry) => entry.visibility === "pinned")
        .map((entry) => ({ id: entry.id, name: entry.name || entry.promptId })),
    [privateResolved.items],
  );
  const savedPromptsManagementLink = useMemo<WorkbenchManagementLink>(
    () => ({
      labelKey: "settings-ui-layout.item_saved_prompts",
      targetNameKey: "settings-ui-layout.item_saved_prompts",
      route: { category: "skills", anchor: "saved-prompts" },
      assistantScoped: true,
    }),
    [],
  );

  // Real sidebar-pages.ts arrangement (zero network fetches, zero double write).
  const purePages = usePureSidebarPages();
  const navArrangement = useMemo(() => {
    const { sections, more, keys } = arrangeSections(purePages, sidebarPrefs);
    return arrangePageList(sections, more, keys);
  }, [purePages, sidebarPrefs]);

  const navGroupOptions = useMemo(
    () => [
      { id: "", label: t("settings-ui-layout.nav_group_top"), custom: false },
      ...navArrangement.groups.map((g) => ({
        id: g.id,
        label: g.title || g.id,
        custom: g.id.startsWith("u:"),
      })),
      { id: MORE_GROUP, label: t("settings-ui-layout.nav_group_more"), custom: false },
    ],
    [navArrangement.groups],
  );

  const navPageGroupOf = useCallback(
    (pageKey: string): string => {
      if (navArrangement.more.some((p) => p.k === pageKey)) return MORE_GROUP;
      const grp = navArrangement.groups.find((g) => g.pages.some((p) => p.k === pageKey));
      return grp ? grp.id : "";
    },
    [navArrangement],
  );

  const sidebarNavModified = useMemo(() => chosen(sidebarPrefs), [sidebarPrefs]);

  // Project all 13 workbench regions against canonical PublicPlacements (or bundled defaults).
  const resolvedRegions = useMemo<ResolvedWorkbenchRegion[]>(
    () =>
      WORKBENCH_REGIONS.map((region) => {
        const res = resolveWorkbenchRegion(region, snapshot, effectiveScope, formFactor);
        if (region.id === "core/navigation.sidebar-pages") {
          return { ...res, modified: sidebarNavModified };
        }
        return res;
      }),
    [effectiveScope, formFactor, sidebarNavModified, snapshot],
  );

  const regionsById = useMemo(
    () => new Map<string, ResolvedWorkbenchRegion>(resolvedRegions.map((r) => [r.region.id, r])),
    [resolvedRegions],
  );

  const activeResolved = useMemo(
    () => regionsById.get(activeRegionId) ?? resolvedRegions[0]!,
    [activeRegionId, regionsById, resolvedRegions],
  );
  const activeRegion = activeResolved.region;

  // Submit real atomic PATCH operations via ui-placements-client.ts (never fakes a write).
  const runPlacementPatch = useCallback(
    async (
      operations: readonly UIPlacementEdit[],
      opts?: { scope?: "global" | UIPlacementFormFactor | UIPlacementScope; successToast?: string },
    ): Promise<PublicPlacementPatchResult | null> => {
      if (!operations.length) return null;
      if (!snapshot || readOnlyReason) {
        toast(
          t(
            readOnlyReason === "owner_unavailable"
              ? "settings-ui-layout.readonly_offline_short"
              : "settings-ui-layout.readonly_unsupported_short",
          ),
          "info",
        );
        return null;
      }
      setSaving(true);
      setConflictNotice(null);
      try {
        const result = await patchPublicUIPlacements({
          base: snapshot,
          formFactor,
          scope: opts?.scope !== undefined ? opts.scope : explicitPatchScope,
          operations,
        });
        if (result.status === "saved") {
          if (opts?.successToast) toast(opts.successToast, "ok");
        } else if (result.status === "conflict") {
          const msg = t("settings-ui-layout.conflict_refreshed");
          setConflictNotice(msg);
          toast(msg, "info");
        } else if (result.status === "read_only") {
          toast(
            t(
              result.reason === "owner_unavailable"
                ? "settings-ui-layout.readonly_offline_short"
                : "settings-ui-layout.readonly_unsupported_short",
            ),
            "info",
          );
        }
        return result;
      } finally {
        setSaving(false);
      }
    },
    [explicitPatchScope, formFactor, readOnlyReason, snapshot],
  );

  // Submit real atomic PATCH operations for the active assistant's private placements (isolated from public layout).
  const runPrivatePlacementPatch = useCallback(
    async (
      operations: readonly UIPlacementEdit[],
      opts?: { successToast?: string },
    ): Promise<PrivatePlacementPatchResult | null> => {
      if (!operations.length) return null;
      if (!privateSnapshot || privateReadOnlyReason || privateSnapshot.layout.owner.manager_id !== shownManagerId) {
        toast(
          t(
            privateReadOnlyReason === "owner_unavailable"
              ? "settings-ui-layout.private_readonly_offline_short"
              : "settings-ui-layout.readonly_unsupported_short",
            { assistant: assistantName },
          ),
          "info",
        );
        return null;
      }
      setPrivateSaving(true);
      setPrivateConflictNotice(null);
      try {
        const result = await patchPrivateUIPlacements({
          base: privateSnapshot,
          formFactor,
          scope: explicitPatchScope,
          operations,
        });
        if (result.status === "saved") {
          if (opts?.successToast) toast(opts.successToast, "ok");
        } else if (result.status === "conflict") {
          const msg = t("settings-ui-layout.private_conflict_refreshed", { assistant: assistantName });
          setPrivateConflictNotice(msg);
          toast(msg, "info");
        } else if (result.status === "read_only") {
          toast(
            t(
              result.reason === "owner_unavailable"
                ? "settings-ui-layout.private_readonly_offline_short"
                : "settings-ui-layout.readonly_unsupported_short",
              { assistant: assistantName },
            ),
            "info",
          );
        }
        return result;
      } finally {
        setPrivateSaving(false);
      }
    },
    [assistantName, explicitPatchScope, formFactor, privateReadOnlyReason, privateSnapshot, shownManagerId],
  );

  // Proportional scaling (same geometry math accepted in v3.5).
  const baseW = formFactor === "regular" ? DESKTOP_BASE_W : PHONE_BASE_W;
  const baseH = formFactor === "regular" ? DESKTOP_BASE_H : PHONE_BASE_H;

  useEffect(() => {
    const el = stageViewportRef.current;
    if (!el) return;
    const measure = () => {
      const w = el.clientWidth;
      const h = el.clientHeight;
      if (w > 0) {
        setStageBox((prev) => (prev.width === w && prev.height === h ? prev : { width: w, height: h }));
      }
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(measure);
    ro.observe(el);
    return () => ro.disconnect();
  }, [fullscreen, inspectorOpen, formFactor]);

  useEffect(() => {
    setCustomScale(null);
  }, [fullscreen, formFactor]);

  const autoScale = useMemo(() => {
    const availW = Math.max(280, stageBox.width - (fullscreen ? 40 : 32));
    if (fullscreen) {
      const availH = Math.max(280, stageBox.height - 32);
      return Math.max(MIN_SCALE, Math.min(availW / baseW, availH / baseH, FULLSCREEN_MAX_SCALE));
    }
    if (formFactor === "regular") {
      return Math.max(MIN_SCALE, Math.min(availW / baseW, EMBEDDED_DESKTOP_MAX_SCALE));
    }
    return Math.max(MIN_SCALE, Math.min(availW / baseW, EMBEDDED_PHONE_MAX_HEIGHT / baseH));
  }, [baseH, baseW, formFactor, fullscreen, stageBox.height, stageBox.width]);

  const effectiveScale = useMemo(() => {
    const raw = customScale ?? autoScale;
    return Math.max(MIN_SCALE, Math.min(MAX_SCALE, Math.round(raw * 100) / 100));
  }, [autoScale, customScale]);

  const scaledW = Math.round(baseW * effectiveScale);
  const scaledH = Math.round(baseH * effectiveScale);
  const zoomPercent = Math.round(effectiveScale * 100);

  // Close menus / float bar on outside click or Escape; Esc also exits fullscreen workbench.
  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key !== "Escape") return;
      if (floatBar) {
        e.preventDefault();
        setFloatBar(null);
        return;
      }
      if (locateOpen) {
        e.preventDefault();
        setLocateOpen(false);
        return;
      }
      if (scopeMenuOpen) {
        e.preventDefault();
        setScopeMenuOpen(false);
        return;
      }
      if (copyMenuOpen) {
        e.preventDefault();
        setCopyMenuOpen(false);
        return;
      }
      if (openInfoRegionId) {
        e.preventDefault();
        setOpenInfoRegionId(null);
        return;
      }
      if (fullscreen) {
        e.preventDefault();
        setFullscreen(false);
      }
    };
    const onPointerDown = (e: PointerEvent) => {
      const target = e.target as Node | null;
      if (locateOpen && locateRef.current && target && !locateRef.current.contains(target)) {
        setLocateOpen(false);
      }
      if (scopeMenuOpen && scopeRef.current && target && !scopeRef.current.contains(target)) {
        setScopeMenuOpen(false);
      }
      if (copyMenuOpen && copyRef.current && target && !copyRef.current.contains(target)) {
        setCopyMenuOpen(false);
      }
      if (openInfoRegionId && target instanceof Element && !target.closest(".uil-info-wrap")) {
        setOpenInfoRegionId(null);
      }
      if (floatBar && floatBarRef.current && target && !floatBarRef.current.contains(target)) {
        const el = target instanceof Element ? target : null;
        if (!el?.closest("[data-uil-slot]")) {
          setFloatBar(null);
        }
      }
    };
    window.addEventListener("keydown", onKeyDown);
    window.addEventListener("pointerdown", onPointerDown);
    return () => {
      window.removeEventListener("keydown", onKeyDown);
      window.removeEventListener("pointerdown", onPointerDown);
    };
  }, [copyMenuOpen, floatBar, fullscreen, locateOpen, openInfoRegionId, scopeMenuOpen]);

  // Lock body scroll while fullscreen workbench is open.
  useEffect(() => {
    if (!fullscreen) return;
    const prev = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    return () => {
      document.body.style.overflow = prev;
    };
  }, [fullscreen]);

  const syncCanvasToRegion = useCallback((regionId: string) => {
    if (regionId === COMPOSER_SAVED_PROMPTS_REGION) {
      setActiveRegionId(regionId);
      setDeckTab("current");
      setLocateOpen(false);
      setOpenInfoRegionId(null);
      setScene("chat");
      return;
    }
    const region = getWorkbenchRegion(regionId);
    if (!region) return;
    setActiveRegionId(region.id);
    setDeckTab("current");
    setLocateOpen(false);
    setOpenInfoRegionId(null);
    if (region.id === "core/navigation.mobile-tab-bar") {
      setFormFactor("compact");
      setScene("chat");
    } else if (region.id.startsWith("core/navigation.sidebar")) {
      setFormFactor("regular");
      setScene("chat");
    } else {
      setScene(region.scene);
    }
  }, []);

  const focusRegion = useCallback(
    (regionId: string, opts?: { scrollFeed?: boolean; scrollCanvas?: boolean }) => {
      syncCanvasToRegion(regionId);
      setFocusedItemId(null);
      setFloatBar(null);
      if (!fullscreen && opts?.scrollCanvas) {
        requestAnimationFrame(() => {
          workbenchRef.current?.scrollIntoView?.({ block: "start", behavior: scrollBehavior() });
        });
      } else if (!fullscreen && opts?.scrollFeed) {
        requestAnimationFrame(() => {
          feedCardRefs.current.get(regionId)?.scrollIntoView?.({ block: "nearest", behavior: scrollBehavior() });
        });
      }
    },
    [fullscreen, syncCanvasToRegion],
  );

  const handleSelectZone = useCallback(
    (regionId: string) => {
      setActiveRegionId(regionId);
      setFocusedItemId(null);
      setFloatBar(null);
      setDeckTab("current");
      setOpenInfoRegionId(null);
      if (!fullscreen) {
        requestAnimationFrame(() => {
          feedCardRefs.current.get(regionId)?.scrollIntoView?.({ block: "nearest", behavior: scrollBehavior() });
        });
      }
    },
    [fullscreen],
  );

  const handleSelectItem = useCallback(
    (regionId: string, itemId: string, anchor: HTMLElement | null) => {
      setActiveRegionId(regionId);
      setFocusedItemId(itemId);
      setDeckTab("current");
      setOpenInfoRegionId(null);
      if (anchor) {
        setFloatBar({ regionId, itemId, anchor });
      } else {
        setFloatBar(null);
      }
      if (fullscreen) {
        requestAnimationFrame(() => {
          const rows = workbenchRef.current?.querySelectorAll<HTMLElement>("[data-deck-row]");
          if (!rows) return;
          for (const row of rows) {
            if (row.getAttribute("data-deck-row") === itemId) {
              row.scrollIntoView?.({ block: "nearest", behavior: scrollBehavior() });
              break;
            }
          }
        });
      }
    },
    [fullscreen],
  );

  const jumpToManagement = useCallback(
    (link: WorkbenchManagementLink, sourceLabel: string) => {
      setFloatBar(null);
      setFullscreen(false);
      onNavigate?.(link.route, { returnToLayout: { sourceLabel } });
    },
    [onNavigate],
  );

  const formatLinkTitle = useCallback(
    (link: WorkbenchManagementLink): string => {
      if (link.assistantScoped && link.targetNameKey) {
        return t("settings-ui-layout.link_manage_assistant_item", {
          assistant: assistantName,
          item: t(link.targetNameKey),
        });
      }
      return t(link.labelKey);
    },
    [assistantName],
  );

  const formatLinkText = useCallback(
    (link: WorkbenchManagementLink, compact: boolean): string => {
      if (link.assistantScoped && link.targetNameKey && !compact) {
        return t("settings-ui-layout.link_manage_assistant_item", {
          assistant: assistantName,
          item: t(link.targetNameKey),
        });
      }
      return t(link.labelKey);
    },
    [assistantName],
  );

  // ── Real Edit Handlers ─────────────────────────────────
  const handleVisibilityChange = useCallback(
    (region: WorkbenchRegionDef, entry: ResolvedWorkbenchItem, visibility: UIPlacementVisibility) => {
      if (entry.source === "protected" || entry.source === "bundled" || !snapshot) return;
      const region_id = uIPlacementRegionID(region.id);
      const id = uIPlacementID(entry.item.id);
      if (entry.source === "adoptable") {
        void runPlacementPatch(buildAdoptEntryOps(snapshot, region_id, id, visibility));
        return;
      }
      void runPlacementPatch([{ op: "set_visibility", target: { region_id, id }, visibility }]);
    },
    [runPlacementPatch, snapshot],
  );

  const handleReorder = useCallback(
    (resolved: ResolvedWorkbenchRegion, itemId: string, direction: -1 | 1) => {
      const liveIds = resolved.liveEntryIds;
      const idx = liveIds.indexOf(uIPlacementID(itemId));
      const nextIdx = idx + direction;
      if (idx < 0 || nextIdx < 0 || nextIdx >= liveIds.length) return;
      const ops = buildReorderOps(
        uIPlacementRegionID(resolved.region.id),
        liveIds,
        liveIds[idx]!,
        liveIds[nextIdx]!,
        direction > 0 ? "after" : "before",
      );
      if (ops.length) void runPlacementPatch(ops);
    },
    [runPlacementPatch],
  );

  const handleMoveItem = useCallback(
    (resolved: ResolvedWorkbenchRegion, fromId: string, toId: string, pos: "before" | "after") => {
      const ops = buildReorderOps(
        uIPlacementRegionID(resolved.region.id),
        resolved.liveEntryIds,
        uIPlacementID(fromId),
        uIPlacementID(toId),
        pos,
      );
      if (ops.length) void runPlacementPatch(ops);
    },
    [runPlacementPatch],
  );

  const handleLimitChange = useCallback(
    (region: WorkbenchRegionDef, limit: number) => {
      void runPlacementPatch([{ op: "set_limit", target: { region_id: uIPlacementRegionID(region.id) }, limit }]);
    },
    [runPlacementPatch],
  );

  const handleVariantChange = useCallback(
    (region: WorkbenchRegionDef, variantId: string) => {
      void runPlacementPatch([buildSetVariantOp(uIPlacementRegionID(region.id), variantId)]);
    },
    [runPlacementPatch],
  );

  const handleResetRegion = useCallback(
    (resolved: ResolvedWorkbenchRegion) => {
      const { region } = resolved;
      if (region.id === "core/navigation.sidebar-pages") {
        resetSidebarPrefs();
        toast(t("settings-ui-layout.reset_slot_done", { area: t(region.titleKey) }), "ok");
        return;
      }
      if (!snapshot) return;
      const recognized = new Set(region.items.filter((i) => !i.hostProtected).map((i) => i.id as string));
      const ops = buildResetRegionOps(uIPlacementRegionID(region.id), snapshot, effectiveScope, recognized);
      if (!ops.length) return;
      void runPlacementPatch(ops, {
        successToast: t("settings-ui-layout.reset_slot_done", { area: t(region.titleKey) }),
      });
    },
    [effectiveScope, runPlacementPatch, snapshot],
  );

  const handleCopyToScope = useCallback(
    (targetScope: UIPlacementScope) => {
      setCopyMenuOpen(false);
      if (!snapshot) return;
      const batch = buildCopyScopeBatch(snapshot, resolvedRegions, effectiveScope, targetScope);
      if (!batch.operations.length) {
        toast(t("settings-ui-layout.copy_scope_noop", { target: scopeLabelFor(targetScope) }), "info");
        return;
      }
      void runPlacementPatch(batch.operations, {
        scope: batch.scope,
        successToast: t("settings-ui-layout.copy_scope_done", { target: scopeLabelFor(targetScope) }),
      });
    },
    [effectiveScope, resolvedRegions, runPlacementPatch, snapshot],
  );

  const handlePrivateVisibilityChange = useCallback(
    (entry: ResolvedSavedPromptPlacement, visibility: UIPlacementVisibility) => {
      if (!privateSnapshot) return;
      if (entry.source === "adoptable") {
        void runPrivatePlacementPatch(
          buildAdoptEntryOps(privateSnapshot, COMPOSER_SAVED_PROMPTS_REGION, entry.id, visibility),
        );
        return;
      }
      void runPrivatePlacementPatch([
        { op: "set_visibility", target: { region_id: COMPOSER_SAVED_PROMPTS_REGION, id: entry.id }, visibility },
      ]);
    },
    [privateSnapshot, runPrivatePlacementPatch],
  );

  const handlePrivateReorder = useCallback(
    (itemId: string, direction: -1 | 1) => {
      const liveIds = privateResolved.liveEntryIds;
      const idx = liveIds.indexOf(uIPlacementID(itemId));
      const nextIdx = idx + direction;
      if (idx < 0 || nextIdx < 0 || nextIdx >= liveIds.length) return;
      const ops = buildReorderOps(
        COMPOSER_SAVED_PROMPTS_REGION,
        liveIds,
        liveIds[idx]!,
        liveIds[nextIdx]!,
        direction > 0 ? "after" : "before",
      );
      if (ops.length) void runPrivatePlacementPatch(ops);
    },
    [privateResolved.liveEntryIds, runPrivatePlacementPatch],
  );

  const handlePrivateMoveItem = useCallback(
    (fromId: string, toId: string, pos: "before" | "after") => {
      const ops = buildReorderOps(
        COMPOSER_SAVED_PROMPTS_REGION,
        privateResolved.liveEntryIds,
        uIPlacementID(fromId),
        uIPlacementID(toId),
        pos,
      );
      if (ops.length) void runPrivatePlacementPatch(ops);
    },
    [privateResolved.liveEntryIds, runPrivatePlacementPatch],
  );

  const handleResetPrivateSavedPrompts = useCallback(() => {
    if (!privateSnapshot) return;
    const recognized = new Set(privateResolved.items.map((item) => item.id as string));
    const ops = buildResetRegionOps(COMPOSER_SAVED_PROMPTS_REGION, privateSnapshot, effectiveScope, recognized);
    if (!ops.length) return;
    void runPrivatePlacementPatch(ops, {
      successToast: t("settings-ui-layout.reset_slot_done", {
        area: t("settings-ui-layout.slot_composer_saved_prompts"),
      }),
    });
  }, [effectiveScope, privateResolved.items, privateSnapshot, runPrivatePlacementPatch]);

  // Sidebar grouped_nav real edit handlers (100% delegated to sidebar-pages.ts).
  const handleMoveNavPageToGroup = useCallback(
    (pageKey: string, targetGroupId: string) => {
      movePageIn(navArrangement, pageKey, { to: targetGroupId });
    },
    [navArrangement],
  );

  const handleCreateNavGroup = useCallback(() => {
    const trimmed = newGroupName.trim();
    if (!trimmed) return;
    addPageGroup(navArrangement.ids, trimmed);
    setNewGroupName("");
    setCreatingGroup(false);
  }, [navArrangement.ids, newGroupName]);

  const handleCommitRenameGroup = useCallback(
    (groupId: string) => {
      renamePageGroup(navArrangement.ids, groupId, renameGroupValue);
      setRenamingGroupId(null);
      setRenameGroupValue("");
    },
    [navArrangement.ids, renameGroupValue],
  );

  const handleDeleteNavGroup = useCallback((groupId: string) => {
    removePageGroup(groupId);
  }, []);

  // Aggregate counts for topbar & feed filters.
  const privateHiddenCount = useMemo(
    () => privateResolved.items.filter((entry) => entry.visibility === "hidden").length,
    [privateResolved.items],
  );

  const totalHiddenCount = useMemo(
    () =>
      resolvedRegions.reduce(
        (sum, res) => sum + res.items.filter((entry) => entry.visibility === "hidden").length,
        0,
      ) + privateHiddenCount,
    [privateHiddenCount, resolvedRegions],
  );

  const modifiedRegionCount = useMemo(
    () => resolvedRegions.filter((res) => res.modified).length + (privateResolved.modified ? 1 : 0),
    [privateResolved.modified, resolvedRegions],
  );

  // Anchor the Notion-style 36px floating micro-bar to the clicked control's viewport rect.
  useLayoutEffect(() => {
    if (!floatBar) {
      setFloatCoords(null);
      return;
    }
    const compute = () => {
      const { anchor } = floatBar;
      if (!anchor.isConnected) {
        setFloatBar(null);
        return;
      }
      const rect = anchor.getBoundingClientRect();
      const vw = typeof window !== "undefined" ? window.innerWidth : 1280;
      const vh = typeof window !== "undefined" ? window.innerHeight : 800;
      const barBox = floatBarRef.current?.getBoundingClientRect();
      const barW = Math.round(barBox?.width || 240);
      const barH = Math.round(barBox?.height || 36);
      const margin = 12;
      const gap = 8;

      const centeredLeft = Math.round(rect.left + rect.width / 2 - barW / 2);
      const left = Math.max(margin, Math.min(centeredLeft, vw - barW - margin));
      const belowTop = Math.round(rect.bottom + gap);
      const fitsBelow = belowTop + barH <= vh - margin;
      const aboveTop = Math.round(rect.top - barH - gap);
      const top = fitsBelow
        ? Math.max(margin, belowTop)
        : aboveTop >= margin
          ? aboveTop
          : Math.max(margin, Math.min(belowTop, vh - barH - margin));

      setFloatCoords((prev) => (prev && prev.left === left && prev.top === top ? prev : { left, top }));
    };

    compute();
    window.addEventListener("resize", compute);
    window.addEventListener("scroll", compute, { capture: true, passive: true });
    return () => {
      window.removeEventListener("resize", compute);
      window.removeEventListener("scroll", compute, true);
    };
  }, [floatBar, effectiveScale, fullscreen, inspectorOpen]);

  const formatLimitTextFor = (region: WorkbenchRegionDef, opt: number) =>
    opt === 0
      ? t(
          region.id === "core/navigation.sidebar-conversations"
            ? "settings-ui-layout.limit_all_items"
            : "settings-ui-layout.limit_unlimited",
        )
      : t("settings-ui-layout.limit_unit", { count: opt });

  // ── Status Banner (Legacy Hub / Carrier Offline / Conflict) ──
  const statusBannerEl =
    readOnlyReason === "unsupported" ? (
      <div className="uil-status-banner" role="status" data-testid="uil-readonly-banner" data-reason="unsupported">
        <Icon name="info" size={14} className="shrink-0 text-ink-2" />
        <span>{t("settings-ui-layout.readonly_unsupported")}</span>
      </div>
    ) : readOnlyReason === "owner_unavailable" ? (
      <div className="uil-status-banner" role="status" data-testid="uil-readonly-banner" data-reason="owner_unavailable">
        <Icon name="warning" size={14} className="shrink-0 text-orange" />
        <span>{t("settings-ui-layout.readonly_offline")}</span>
      </div>
    ) : conflictNotice ? (
      <div className="uil-status-banner" role="status" data-testid="uil-conflict-banner">
        <Icon name="info" size={14} className="shrink-0 text-accent-ink" />
        <span>{conflictNotice}</span>
        <button
          type="button"
          className="uil-subtle-btn ml-auto"
          onClick={() => setConflictNotice(null)}
        >
          {t("settings-ui-layout.popover_close")}
        </button>
      </div>
    ) : null;

  // ── Topbar (Region Picker + Scene + Form Factor + Option A Scope + Copy Scope + Zoom + X-Ray + Theme + Fullscreen) ──
  const copyTargets = COPY_TARGET_OPTIONS.filter((opt) => opt.scope !== effectiveScope);
  const topbarEl = (
    <div className="uil-workbench-topbar" data-testid="uil-workbench-topbar">
      <div className="uil-topbar-left">
        {/* Active Region Picker */}
        <div className="uil-locate-wrap" ref={locateRef}>
          <button
            type="button"
            className="uil-region-trigger"
            data-testid="uil-locate-trigger"
            aria-expanded={locateOpen}
            aria-haspopup="listbox"
            onClick={() => setLocateOpen((v) => !v)}
          >
            <Icon name={activeRegion.icon} size={13} stroke={1.9} />
            <span>{t(activeRegion.titleKey)}</span>
            <span className="uil-region-trigger-count">{WORKBENCH_REGIONS.length}</span>
            <Icon name="chevron" size={11} stroke={2} />
          </button>
          {locateOpen && (
            <div className="uil-locate-menu" role="listbox" aria-label={t("settings-ui-layout.locate_area")}>
              {WORKBENCH_DOMAINS.map((domain) => {
                const domainRegions = WORKBENCH_REGIONS.filter((r) => r.domain === domain.id);
                if (!domainRegions.length) return null;
                return (
                  <div key={domain.id} className="uil-locate-group">
                    <div className="uil-locate-group-label">{t(domain.titleKey)}</div>
                    {domainRegions.map((region) => {
                      const isCurrent = region.id === activeRegion.id;
                      return (
                        <button
                          key={region.id}
                          type="button"
                          role="option"
                          aria-selected={isCurrent}
                          data-active={isCurrent ? "true" : undefined}
                          data-locate-slot={region.id}
                          className="uil-locate-item"
                          onClick={() => focusRegion(region.id, { scrollFeed: true })}
                        >
                          <Icon name={region.icon} size={13} stroke={1.8} />
                          <span className="uil-locate-item-label">{t(region.titleKey)}</span>
                          {isCurrent && <Icon name="check" size={12} stroke={2.2} />}
                        </button>
                      );
                    })}
                  </div>
                );
              })}
            </div>
          )}
        </div>

        <span className="uil-divider" aria-hidden="true" />

        {/* Scene switcher */}
        <div className="uil-scene-tabs" role="group" aria-label={t("settings-ui-layout.scene_group_aria")}>
          {(["chat", "files", "inbox"] as const).map((sc) => (
            <button
              key={sc}
              type="button"
              className="uil-scene-tab"
              data-scene-btn={sc}
              aria-pressed={scene === sc}
              onClick={() => setScene(sc)}
            >
              {t(`settings-ui-layout.scene_${sc}`)}
            </button>
          ))}
        </div>

        <span className="uil-divider" aria-hidden="true" />

        {/* Form-factor perspective switch */}
        <div className="uil-seg" role="group" aria-label={t("settings-ui-layout.form_factor_aria")}>
          <button
            type="button"
            className="uil-seg-btn"
            data-form-btn="regular"
            aria-pressed={formFactor === "regular"}
            onClick={() => setFormFactor("regular")}
          >
            <Icon name="monitor" size={12} />
            <span>{t("settings-ui-layout.form_desktop")}</span>
          </button>
          <button
            type="button"
            className="uil-seg-btn"
            data-form-btn="compact"
            aria-pressed={formFactor === "compact"}
            onClick={() => setFormFactor("compact")}
          >
            <Icon name="phone" size={12} />
            <span>{t("settings-ui-layout.form_phone")}</span>
          </button>
        </div>

        <span className="uil-divider" aria-hidden="true" />

        {/* Option A Active Scope Selector */}
        <div className="uil-locate-wrap" ref={scopeRef}>
          <button
            type="button"
            className="uil-scope-trigger"
            data-testid="uil-scope-trigger"
            data-active-scope={effectiveScope}
            aria-expanded={scopeMenuOpen}
            aria-haspopup="listbox"
            title={t("settings-ui-layout.scope_hint")}
            onClick={() => setScopeMenuOpen((v) => !v)}
          >
            <Icon name="layers" size={12} />
            <span>{scopeLabelFor(effectiveScope)}</span>
            <Icon name="chevron" size={10} stroke={2} />
          </button>
          {scopeMenuOpen && (
            <div className="uil-locate-menu uil-scope-menu" role="listbox" aria-label={t("settings-ui-layout.scope_menu_aria")}>
              <div className="uil-locate-group-label">{t("settings-ui-layout.scope_menu_title")}</div>
              {(
                [
                  { mode: "client" as const, label: scopeLabelFor(resolveEffectiveScope(formFactor, "client")), sub: t("settings-ui-layout.scope_client_sub") },
                  { mode: "regular" as const, label: t("settings-ui-layout.scope_all_regular"), sub: t("settings-ui-layout.scope_regular_sub") },
                  { mode: "compact" as const, label: t("settings-ui-layout.scope_all_compact"), sub: t("settings-ui-layout.scope_compact_sub") },
                  { mode: "global" as const, label: t("settings-ui-layout.scope_global"), sub: t("settings-ui-layout.scope_global_sub") },
                ]
              ).map((opt) => {
                const selected = scopeMode === opt.mode;
                return (
                  <button
                    key={opt.mode}
                    type="button"
                    role="option"
                    aria-selected={selected}
                    data-scope-option={opt.mode}
                    data-active={selected ? "true" : undefined}
                    className="uil-locate-item uil-scope-item"
                    onClick={() => {
                      setScopeMode(opt.mode);
                      setScopeMenuOpen(false);
                    }}
                  >
                    <span className="uil-scope-item-copy">
                      <span className="uil-locate-item-label">{opt.label}</span>
                      <span className="uil-scope-item-sub">{opt.sub}</span>
                    </span>
                    {selected && <Icon name="check" size={12} stroke={2.2} />}
                  </button>
                );
              })}
            </div>
          )}
        </div>

        {/* Copy to other device scope action */}
        <div className="uil-locate-wrap" ref={copyRef}>
          <button
            type="button"
            className="uil-subtle-btn uil-copy-scope-btn"
            data-testid="uil-copy-scope-trigger"
            disabled={!canWritePlacements}
            aria-expanded={copyMenuOpen}
            aria-haspopup="menu"
            title={t("settings-ui-layout.copy_scope_title")}
            onClick={() => setCopyMenuOpen((v) => !v)}
          >
            <Icon name="copy" size={12} />
            <span>{t("settings-ui-layout.copy_scope_short")}</span>
          </button>
          {copyMenuOpen && (
            <div className="uil-locate-menu uil-scope-menu" role="menu" aria-label={t("settings-ui-layout.copy_scope_title")}>
              <div className="uil-locate-group-label">
                {t("settings-ui-layout.copy_scope_from", { source: scopeLabelFor(effectiveScope) })}
              </div>
              {copyTargets.map((opt) => (
                <button
                  key={opt.scope}
                  type="button"
                  role="menuitem"
                  data-copy-target={opt.scope}
                  className="uil-locate-item"
                  onClick={() => handleCopyToScope(opt.scope)}
                >
                  <span className="uil-locate-item-label">{t(opt.labelKey)}</span>
                </button>
              ))}
            </div>
          )}
        </div>
      </div>

      <div className="uil-topbar-right">
        {/* Proportional Zoom Micro-Control */}
        <div className="uil-zoom-pill" data-testid="uil-zoom-control">
          <button
            type="button"
            className="uil-zoom-btn"
            data-testid="uil-zoom-out"
            aria-label={t("settings-ui-layout.zoom_out")}
            title={t("settings-ui-layout.zoom_out")}
            disabled={effectiveScale <= MIN_SCALE + 0.005}
            onClick={() => setCustomScale(Math.max(MIN_SCALE, Math.round((effectiveScale - ZOOM_STEP) * 100) / 100))}
          >
            <Icon name="minus" size={11} stroke={2.2} />
          </button>
          <button
            type="button"
            className="uil-zoom-readout"
            data-testid="uil-zoom-reset"
            title={t("settings-ui-layout.zoom_fit")}
            onClick={() => setCustomScale(null)}
          >
            {zoomPercent}%
          </button>
          <button
            type="button"
            className="uil-zoom-btn"
            data-testid="uil-zoom-in"
            aria-label={t("settings-ui-layout.zoom_in")}
            title={t("settings-ui-layout.zoom_in")}
            disabled={effectiveScale >= MAX_SCALE - 0.005}
            onClick={() => setCustomScale(Math.min(MAX_SCALE, Math.round((effectiveScale + ZOOM_STEP) * 100) / 100))}
          >
            <Icon name="plus" size={11} stroke={2.2} />
          </button>
        </div>

        {/* Show hidden X-Ray toggle */}
        <button
          type="button"
          className="uil-xray-btn"
          data-testid="uil-show-hidden-toggle"
          aria-pressed={showHidden}
          onClick={() => setShowHidden((v) => !v)}
        >
          <Icon name="eye" size={13} />
          <span>{t("settings-ui-layout.show_hidden_toggle", { count: totalHiddenCount })}</span>
        </button>

        {/* Live theme toggle */}
        <button
          type="button"
          className="uil-icon-btn"
          data-testid="uil-theme-toggle"
          aria-label={t(previewDark ? "settings-ui-layout.theme_preview_dark" : "settings-ui-layout.theme_preview_light")}
          title={t(previewDark ? "settings-ui-layout.theme_preview_dark" : "settings-ui-layout.theme_preview_light")}
          onClick={() => setTheme(previewDark ? "light" : "dark")}
        >
          <Icon name={previewDark ? "sun" : "moon"} size={14} />
        </button>

        {/* Fullscreen right inspector collapse/expand toggle */}
        {fullscreen && (
          <button
            type="button"
            className="uil-icon-btn"
            data-testid="uil-inspector-toggle"
            data-active={inspectorOpen ? "true" : undefined}
            aria-pressed={inspectorOpen}
            aria-label={t("settings-ui-layout.inspector_toggle")}
            title={t("settings-ui-layout.inspector_toggle")}
            onClick={() => setInspectorOpen((v) => !v)}
          >
            <Icon name="sidebar" size={14} />
          </button>
        )}

        {/* Fullscreen workbench toggle */}
        <button
          type="button"
          className="uil-fullscreen-btn"
          data-testid="uil-fullscreen-toggle"
          data-active={fullscreen ? "true" : undefined}
          onClick={() => setFullscreen((f) => !f)}
        >
          <Icon name={fullscreen ? "x" : "expand"} size={13} />
          <span>{t(fullscreen ? "settings-ui-layout.fullscreen_exit" : "settings-ui-layout.fullscreen_enter")}</span>
        </button>
      </div>
    </div>
  );

  // ── Proportionally Scaled 1:1 Real Pure Preview Stage ──
  const stageEl = (
    <div
      ref={stageViewportRef}
      className={previewDark ? "uil-stage-viewport dark" : "uil-stage-viewport"}
      data-theme={previewDark ? "dark" : "light"}
      data-testid="uil-canvas"
      data-zoom={String(zoomPercent)}
    >
      <div
        className="uil-scale-box"
        data-testid="uil-scale-box"
        style={{ width: scaledW, height: scaledH }}
      >
        <div
          className="uil-scale-inner"
          style={{
            width: baseW,
            height: baseH,
            transform: `scale(${effectiveScale})`,
          }}
        >
          <InterfaceLayoutPreview
            assistantName={assistantName}
            formFactor={formFactor}
            scene={scene}
            regionsById={regionsById}
            navArrangement={navArrangement}
            activeRegionId={activeRegionId}
            focusedItemId={focusedItemId}
            showHidden={showHidden}
            pinnedSavedPrompts={previewPinnedSavedPrompts}
            onSelectZone={handleSelectZone}
            onSelectItem={handleSelectItem}
          />
        </div>
      </div>
    </div>
  );

  // ── Shared Linear 40px Region Body (used in BOTH Full-Site Feed & Fullscreen 340px Inspector) ──
  const renderRegionBody = (resolved: ResolvedWorkbenchRegion, opts: { compact: boolean; onlyHidden?: boolean }) => {
    const { region, items, limit, variant, offeredVariants, hubBacked, liveEntryIds } = resolved;
    const { compact, onlyHidden = false } = opts;

    const limitOptions = region.limitConfig?.options ?? [];
    const limitIdx = limit !== undefined ? limitOptions.indexOf(limit) : -1;
    const limitEditable = canWritePlacements && hubBacked && Boolean(region.limitConfig);

    const stepLimit = (delta: -1 | 1) => {
      if (!limitEditable || limitIdx < 0) return;
      const nextIdx = limitIdx + delta;
      if (nextIdx < 0 || nextIdx >= limitOptions.length) return;
      syncCanvasToRegion(region.id);
      handleLimitChange(region, limitOptions[nextIdx]!);
    };

    const hiddenCount = items.filter((e) => e.visibility === "hidden").length;
    const showOnlyHidden = onlyHidden || (compact && deckFilter === "hidden");
    const visibleItems = showOnlyHidden ? items.filter((e) => e.visibility === "hidden") : items;
    const modes = visibilityModesFor(region);

    const renderActionRow = (entry: ResolvedWorkbenchItem) => {
      const { item, visibility, source } = entry;
      const isFocused = focusedItemId === item.id;
      const isLive = source === "live";
      const isAdoptable = source === "adoptable";
      const isDraggable = isLive && canWritePlacements && liveEntryIds.length > 1;
      const isDragging = dragId === item.id;
      const dropPos = dropTarget?.id === item.id ? dropTarget.pos : undefined;
      const canEditRow = canWritePlacements && (isLive || isAdoptable);

      return (
        <div
          key={item.id}
          role="listitem"
          draggable={isDraggable}
          className="uil-linear-row"
          data-deck-row={item.id}
          data-entry-source={source}
          data-focused={isFocused ? "true" : undefined}
          data-dragging={isDragging ? "true" : undefined}
          data-drop-pos={dropPos}
          onDragStart={(e) => {
            if (!isDraggable) return;
            setDragId(item.id);
            e.dataTransfer.effectAllowed = "move";
            e.dataTransfer.setData("text/plain", item.id);
          }}
          onDragOver={(e) => {
            if (!isDraggable || !dragId || dragId === item.id) return;
            e.preventDefault();
            e.dataTransfer.dropEffect = "move";
            const rect = e.currentTarget.getBoundingClientRect();
            const pos: "before" | "after" = e.clientY < rect.top + rect.height / 2 ? "before" : "after";
            setDropTarget((prev) => (prev && prev.id === item.id && prev.pos === pos ? prev : { id: item.id, pos }));
          }}
          onDrop={(e) => {
            if (!isDraggable) return;
            e.preventDefault();
            const sourceId = dragId || e.dataTransfer.getData("text/plain");
            if (sourceId && sourceId !== item.id) {
              syncCanvasToRegion(region.id);
              handleMoveItem(resolved, sourceId, item.id, dropPos ?? "before");
            }
            setDragId(null);
            setDropTarget(null);
          }}
          onDragEnd={() => {
            setDragId(null);
            setDropTarget(null);
          }}
        >
          {/* Column 1: Drag handle + Icon + Concise Name */}
          <div className="uil-linear-main" title={t(item.descKey)}>
            <button
              type="button"
              className="uil-drag-handle"
              disabled={!isDraggable}
              aria-label={t("settings-ui-layout.drag_reorder_hint")}
              title={t("settings-ui-layout.drag_reorder_hint")}
              onKeyDown={(e) => {
                if (!isDraggable) return;
                if (e.key === "ArrowUp") {
                  e.preventDefault();
                  syncCanvasToRegion(region.id);
                  handleReorder(resolved, item.id, -1);
                } else if (e.key === "ArrowDown") {
                  e.preventDefault();
                  syncCanvasToRegion(region.id);
                  handleReorder(resolved, item.id, 1);
                }
              }}
            >
              <Icon name="grip" size={12} />
            </button>
            <span className="uil-linear-icon">
              <Icon name={item.icon} size={14} stroke={1.85} />
            </span>
            <span className="uil-linear-name">{t(item.titleKey)}</span>
            {isAdoptable && (
              <span
                className="uil-new-dot"
                data-default-hidden-badge={item.id}
                title={t("settings-ui-layout.default_hidden_hint")}
              >
                {t("settings-ui-layout.new_badge")}
              </span>
            )}
            {!compact && <span className="uil-linear-sub">{t(item.descKey)}</span>}
          </div>

          {/* Column 2: Honest container-archetype placement switch (or host-protected lock) */}
          <div className="uil-linear-state">
            {source === "protected" ? (
              <span
                className="uil-lock-pill"
                title={t(item.protectedReasonKey ?? "settings-ui-layout.protected_float_hint")}
              >
                <Icon name="lock" size={11} />
                <span>{t("settings-ui-layout.protected_short")}</span>
              </span>
            ) : (
              <div
                className="uil-seg uil-seg-compact"
                data-disabled={!canEditRow ? "true" : undefined}
                role="group"
                aria-label={t(item.titleKey)}
              >
                {modes.map((mode) => (
                  <button
                    key={mode}
                    type="button"
                    className="uil-seg-btn"
                    disabled={!canEditRow}
                    data-vis-btn={`${item.id}:${mode}`}
                    aria-pressed={visibility === mode}
                    onClick={() => {
                      syncCanvasToRegion(region.id);
                      handleVisibilityChange(region, entry, mode);
                    }}
                  >
                    {visibilityLabelFor(region, mode)}
                  </button>
                ))}
              </div>
            )}
          </div>

          {/* Column 3: Fixed-width named settings/capability management jump column (zero pseudo switches) */}
          <div className="uil-setting-col">
            {item.management && (
              <button
                type="button"
                className="uil-setting-link"
                data-jump-setting={item.management.route.category}
                title={formatLinkTitle(item.management)}
                onClick={() => jumpToManagement(item.management!, t(item.titleKey))}
              >
                <span>{formatLinkText(item.management, compact)}</span>
                <Icon name="arrowUpRight" size={11} stroke={2} />
              </button>
            )}
          </div>
        </div>
      );
    };

    return (
      <>
        {/* Compact 1-row visual style thumbnails */}
        {!onlyHidden && region.variants.length > 1 && (
          <div
            className="uil-inspector-block"
            data-testid={compact ? "uil-variants-section" : `uil-variants-${region.id}`}
          >
            <div className="uil-block-label">{t("settings-ui-layout.style_section")}</div>
            <div className="uil-style-strip">
              {region.variants.map((v) => {
                const selected = variant === v.id;
                const variantSelectable =
                  canWritePlacements && (v.id === "default" ? offeredVariants.length > 0 : offeredVariants.includes(v.id));
                return (
                  <button
                    key={v.id}
                    type="button"
                    className="uil-style-chip"
                    disabled={!variantSelectable && !selected}
                    data-variant-card={v.id}
                    data-slot-variant={`${region.id}:${v.id}`}
                    data-selected={selected ? "true" : undefined}
                    title={t(v.descKey)}
                    onClick={() => {
                      if (!variantSelectable) return;
                      syncCanvasToRegion(region.id);
                      handleVariantChange(region, v.id);
                    }}
                  >
                    <VariantThumb kind={v.thumb} />
                    <span className="uil-style-chip-label">{t(v.titleKey)}</span>
                  </button>
                );
              })}
            </div>
          </div>
        )}

        {/* Compact single-row display limit stepper */}
        {!onlyHidden && region.limitConfig && limit !== undefined && (
          <div className="uil-limit-row" data-testid={compact ? "uil-limit-control" : `uil-limit-${region.id}`}>
            <span className="uil-limit-row-label">{t(region.limitConfig.labelKey)}</span>
            <div className="uil-stepper" role="group" aria-label={t(region.limitConfig.labelKey)}>
              <button
                type="button"
                className="uil-step-btn"
                data-limit-step="dec"
                data-slot-limit-step={`${region.id}:dec`}
                aria-label={t("settings-ui-layout.limit_dec")}
                disabled={!limitEditable || limitIdx <= 0}
                onClick={() => stepLimit(-1)}
              >
                <Icon name="minus" size={11} stroke={2.2} />
              </button>
              <span className="uil-step-val" data-limit-value={String(limit)}>
                {formatLimitTextFor(region, limit)}
              </span>
              <button
                type="button"
                className="uil-step-btn"
                data-limit-step="inc"
                data-slot-limit-step={`${region.id}:inc`}
                aria-label={t("settings-ui-layout.limit_inc")}
                disabled={!limitEditable || limitIdx < 0 || limitIdx >= limitOptions.length - 1}
                onClick={() => stepLimit(1)}
              >
                <Icon name="plus" size={11} stroke={2.2} />
              </button>
            </div>
          </div>
        )}

        {/* Archetype 1: Grouped Navigation (`core/navigation.sidebar-pages`) — real sidebar-pages.ts delegation */}
        {region.containerKind === "grouped_nav" ? (
          !onlyHidden && (
            <div className="uil-list-section" data-testid="uil-placements-section">
              {creatingGroup && (
                <form
                  className="uil-new-group-bar"
                  data-testid="uil-new-group-form"
                  onSubmit={(e) => {
                    e.preventDefault();
                    syncCanvasToRegion(region.id);
                    handleCreateNavGroup();
                  }}
                >
                  <input
                    type="text"
                    className="uil-new-group-input"
                    data-testid="uil-new-group-input"
                    autoFocus
                    value={newGroupName}
                    placeholder={t("settings-ui-layout.nav_new_group_placeholder")}
                    onChange={(e) => setNewGroupName(e.target.value)}
                    onKeyDown={(e) => {
                      if (e.key === "Escape") {
                        e.stopPropagation();
                        setCreatingGroup(false);
                        setNewGroupName("");
                      }
                    }}
                  />
                  <button
                    type="submit"
                    className="uil-new-group-submit"
                    data-testid="uil-new-group-submit"
                    disabled={!newGroupName.trim()}
                  >
                    {t("settings-ui-layout.nav_group_create")}
                  </button>
                  <button
                    type="button"
                    className="uil-subtle-btn"
                    onClick={() => {
                      setCreatingGroup(false);
                      setNewGroupName("");
                    }}
                  >
                    {t("settings-ui-layout.nav_group_cancel")}
                  </button>
                </form>
              )}

              <div className="uil-list-head">
                <span className="uil-block-label">{t("settings-ui-layout.deck_placements_title")}</span>
                <button
                  type="button"
                  className="uil-subtle-btn uil-new-group-trigger"
                  data-testid="uil-new-group-btn"
                  onClick={() => {
                    syncCanvasToRegion(region.id);
                    setCreatingGroup((v) => !v);
                  }}
                >
                  <Icon name="plus" size={11} stroke={2.2} />
                  <span>{t("settings-ui-layout.nav_new_group")}</span>
                </button>
              </div>

              <div className="uil-nav-groups" data-testid="uil-nav-groups">
                {[
                  { id: "", label: t("settings-ui-layout.nav_group_top"), custom: false, pages: navArrangement.top },
                  ...navArrangement.groups.map((g) => ({
                    id: g.id,
                    label: g.title || g.id,
                    custom: g.id.startsWith("u:"),
                    pages: g.pages,
                  })),
                  { id: MORE_GROUP, label: t("settings-ui-layout.nav_group_more"), custom: false, pages: navArrangement.more },
                ].map((group) => (
                  <div
                    key={group.id || "__top__"}
                    className="uil-nav-group-sec"
                    data-nav-group-section={group.id || "top"}
                    data-group-drop={dropGroupId === group.id ? "true" : undefined}
                    onDragOver={(e) => {
                      if (!dragId) return;
                      e.preventDefault();
                      e.dataTransfer.dropEffect = "move";
                      if (dropGroupId !== group.id) setDropGroupId(group.id);
                    }}
                    onDragLeave={(e) => {
                      if (e.currentTarget.contains(e.relatedTarget as Node | null)) return;
                      if (dropGroupId === group.id) setDropGroupId(null);
                    }}
                    onDrop={(e) => {
                      e.preventDefault();
                      const sourceKey = dragId || e.dataTransfer.getData("text/plain");
                      if (sourceKey && !dropTarget) {
                        syncCanvasToRegion(region.id);
                        movePageIn(navArrangement, sourceKey, { to: group.id, first: true });
                      }
                      setDragId(null);
                      setDropTarget(null);
                      setDropGroupId(null);
                    }}
                  >
                    <div className="uil-nav-group-head">
                      {renamingGroupId === group.id ? (
                        <form
                          className="flex flex-1 items-center gap-1.5"
                          onSubmit={(e) => {
                            e.preventDefault();
                            handleCommitRenameGroup(group.id);
                          }}
                        >
                          <input
                            type="text"
                            className="uil-new-group-input h-5"
                            autoFocus
                            value={renameGroupValue}
                            onChange={(e) => setRenameGroupValue(e.target.value)}
                            onKeyDown={(e) => {
                              if (e.key === "Escape") {
                                e.stopPropagation();
                                setRenamingGroupId(null);
                              }
                            }}
                          />
                          <button type="submit" className="uil-subtle-btn">
                            {t("settings-ui-layout.nav_group_save")}
                          </button>
                        </form>
                      ) : (
                        <>
                          <span className="uil-nav-group-name">{group.label}</span>
                          <span className="uil-nav-group-count">{group.pages.length}</span>
                          {group.custom && (
                            <div className="ml-auto flex items-center gap-0.5">
                              <button
                                type="button"
                                className="uil-nav-group-action"
                                data-rename-group={group.id}
                                aria-label={t("settings-ui-layout.nav_group_rename")}
                                title={t("settings-ui-layout.nav_group_rename")}
                                onClick={() => {
                                  setRenamingGroupId(group.id);
                                  setRenameGroupValue(group.label);
                                }}
                              >
                                <Icon name="pencil" size={11} />
                              </button>
                              <button
                                type="button"
                                className="uil-nav-group-del"
                                data-delete-group={group.id}
                                aria-label={t("settings-ui-layout.nav_group_delete")}
                                title={t("settings-ui-layout.nav_group_delete")}
                                onClick={() => {
                                  syncCanvasToRegion(region.id);
                                  handleDeleteNavGroup(group.id);
                                }}
                              >
                                <Icon name="trash" size={12} />
                              </button>
                            </div>
                          )}
                        </>
                      )}
                    </div>

                    {group.pages.length === 0 ? (
                      <div className="uil-nav-group-empty">{t("settings-ui-layout.nav_group_empty")}</div>
                    ) : (
                      <div className="uil-linear-list" role="list">
                        {group.pages.map((page) => {
                          const itemId = navPagePlacementId(page.k);
                          const management = SIDEBAR_PAGE_MANAGEMENT[page.k];
                          const isFocused = focusedItemId === itemId;
                          const isDragging = dragId === page.k;
                          const dropPos = dropTarget?.id === page.k ? dropTarget.pos : undefined;
                          const currentGroup = navPageGroupOf(page.k);

                          return (
                            <div
                              key={page.k}
                              role="listitem"
                              draggable
                              className="uil-linear-row uil-linear-nav-row"
                              data-deck-row={itemId}
                              data-nav-page-key={page.k}
                              data-focused={isFocused ? "true" : undefined}
                              data-dragging={isDragging ? "true" : undefined}
                              data-drop-pos={dropPos}
                              onDragStart={(e) => {
                                setDragId(page.k);
                                e.dataTransfer.effectAllowed = "move";
                                e.dataTransfer.setData("text/plain", page.k);
                              }}
                              onDragOver={(e) => {
                                if (!dragId || dragId === page.k) return;
                                e.preventDefault();
                                e.stopPropagation();
                                e.dataTransfer.dropEffect = "move";
                                const rect = e.currentTarget.getBoundingClientRect();
                                const pos: "before" | "after" = e.clientY < rect.top + rect.height / 2 ? "before" : "after";
                                setDropTarget((prev) => (prev && prev.id === page.k && prev.pos === pos ? prev : { id: page.k, pos }));
                                if (dropGroupId !== group.id) setDropGroupId(group.id);
                              }}
                              onDrop={(e) => {
                                e.preventDefault();
                                e.stopPropagation();
                                const sourceKey = dragId || e.dataTransfer.getData("text/plain");
                                if (sourceKey && sourceKey !== page.k) {
                                  syncCanvasToRegion(region.id);
                                  movePageIn(navArrangement, sourceKey, {
                                    near: page.k,
                                    after: dropPos === "after",
                                  });
                                }
                                setDragId(null);
                                setDropTarget(null);
                                setDropGroupId(null);
                              }}
                              onDragEnd={() => {
                                setDragId(null);
                                setDropTarget(null);
                                setDropGroupId(null);
                              }}
                            >
                              <div className="uil-linear-main" title={page.label}>
                                <button
                                  type="button"
                                  className="uil-drag-handle"
                                  aria-label={t("settings-ui-layout.drag_reorder_hint")}
                                  title={t("settings-ui-layout.drag_reorder_hint")}
                                  onKeyDown={(e) => {
                                    if (e.key === "ArrowUp") {
                                      e.preventDefault();
                                      syncCanvasToRegion(region.id);
                                      movePage(navArrangement.keys, page.k, -1);
                                    } else if (e.key === "ArrowDown") {
                                      e.preventDefault();
                                      syncCanvasToRegion(region.id);
                                      movePage(navArrangement.keys, page.k, 1);
                                    }
                                  }}
                                >
                                  <Icon name="grip" size={12} />
                                </button>
                                <span className="uil-linear-icon">
                                  <Icon name={page.icon} size={14} stroke={1.85} />
                                </span>
                                <span className="uil-linear-name">{page.label}</span>
                              </div>

                              <div className="uil-linear-state">
                                <select
                                  className="uil-group-select"
                                  data-group-select={page.k}
                                  aria-label={`${page.label} · ${t("settings-ui-layout.nav_move_group_aria")}`}
                                  value={currentGroup}
                                  onChange={(e) => {
                                    syncCanvasToRegion(region.id);
                                    handleMoveNavPageToGroup(page.k, e.target.value);
                                  }}
                                >
                                  {navGroupOptions.map((opt) => (
                                    <option key={opt.id || "__top__"} value={opt.id}>
                                      {opt.label}
                                    </option>
                                  ))}
                                </select>
                              </div>

                              <div className="uil-setting-col">
                                {management && (
                                  <button
                                    type="button"
                                    className="uil-setting-link"
                                    data-jump-setting={management.route.category}
                                    title={formatLinkTitle(management)}
                                    onClick={() => jumpToManagement(management, page.label)}
                                  >
                                    <span>{formatLinkText(management, compact)}</span>
                                    <Icon name="arrowUpRight" size={11} stroke={2} />
                                  </button>
                                )}
                              </div>
                            </div>
                          );
                        })}
                      </div>
                    )}
                  </div>
                ))}
              </div>
            </div>
          )
        ) : (
          items.length > 0 && (
            <div
              className="uil-list-section"
              data-testid={compact ? "uil-placements-section" : `uil-placements-${region.id}`}
            >
              {compact && (
                <div className="uil-list-head">
                  <span className="uil-block-label">{t("settings-ui-layout.deck_placements_title")}</span>
                  <div className="uil-filter-tabs" role="group" aria-label={t("settings-ui-layout.deck_placements_title")}>
                    <button
                      type="button"
                      className="uil-filter-tab"
                      data-deck-filter="all"
                      aria-pressed={deckFilter === "all"}
                      onClick={() => setDeckFilter("all")}
                    >
                      {t("settings-ui-layout.filter_all")}
                    </button>
                    <button
                      type="button"
                      className="uil-filter-tab"
                      data-deck-filter="hidden"
                      aria-pressed={deckFilter === "hidden"}
                      onClick={() => setDeckFilter("hidden")}
                    >
                      {t("settings-ui-layout.filter_hidden", { count: hiddenCount })}
                    </button>
                  </div>
                </div>
              )}

              {visibleItems.length === 0 ? (
                <p className="uil-empty-note">{t("settings-ui-layout.filter_empty")}</p>
              ) : (() => {
                const hasOverflowSections =
                  !showOnlyHidden &&
                  region.containerKind === "ordered_with_more" &&
                  visibleItems.some((e) => e.visibility === "more" || e.item.defaultVisibility === "more");

                if (!hasOverflowSections) {
                  return (
                    <div className="uil-linear-list" role="list">
                      {visibleItems.map(renderActionRow)}
                    </div>
                  );
                }

                const pinnedList: ResolvedWorkbenchItem[] = [];
                const moreList: ResolvedWorkbenchItem[] = [];
                const hiddenList: ResolvedWorkbenchItem[] = [];
                for (const entry of visibleItems) {
                  if (entry.visibility === "pinned") pinnedList.push(entry);
                  else if (entry.visibility === "more") moreList.push(entry);
                  else hiddenList.push(entry);
                }
                const sections = [
                  { key: "pinned", label: t("settings-ui-layout.section_exposed"), items: pinnedList },
                  { key: "more", label: t("settings-ui-layout.section_in_more"), items: moreList },
                  { key: "hidden", label: t("settings-ui-layout.section_hidden"), items: hiddenList },
                ].filter((sec) => sec.items.length > 0);

                return (
                  <div className="uil-nav-groups" data-testid="uil-action-sections">
                    {sections.map((sec) => (
                      <div key={sec.key} className="uil-nav-group-sec" data-action-section={sec.key}>
                        <div className="uil-nav-group-head">
                          <span className="uil-nav-group-name">{sec.label}</span>
                          <span className="uil-nav-group-count">{sec.items.length}</span>
                        </div>
                        <div className="uil-linear-list" role="list">
                          {sec.items.map(renderActionRow)}
                        </div>
                      </div>
                    ))}
                  </div>
                );
              })()}
            </div>
          )
        )}
      </>
    );
  };

  // ── Assistant-Private Saved Prompts Body (shared between Feed card & Fullscreen Inspector) ──
  const renderPrivateSavedPromptsBody = (opts: { compact: boolean; onlyHidden?: boolean }) => {
    const { compact, onlyHidden = false } = opts;
    const showOnlyHidden = onlyHidden || (compact && deckFilter === "hidden");
    const visibleItems = showOnlyHidden
      ? privateResolved.items.filter((entry) => entry.visibility === "hidden")
      : privateResolved.items;
    const modes: readonly UIPlacementVisibility[] = ["pinned", "more", "hidden"];

    const renderPromptRow = (entry: ResolvedSavedPromptPlacement) => {
      const isLive = entry.source === "live";
      const isDraggable = isLive && canWritePrivate && privateResolved.liveEntryIds.length > 1;
      const isDragging = dragId === entry.id;
      const dropPos = dropTarget?.id === entry.id ? dropTarget.pos : undefined;
      const displayLabel = entry.name ? `/${entry.name}` : t("settings-ui-layout.private_loading_prompt");

      return (
        <div
          key={entry.id}
          role="listitem"
          draggable={isDraggable}
          className="uil-linear-row"
          data-deck-row={entry.id}
          data-private-prompt-row={entry.promptId}
          data-entry-source={entry.source}
          data-dragging={isDragging ? "true" : undefined}
          data-drop-pos={dropPos}
          onDragStart={(e) => {
            if (!isDraggable) return;
            setDragId(entry.id);
            e.dataTransfer.effectAllowed = "move";
            e.dataTransfer.setData("text/plain", entry.id);
          }}
          onDragOver={(e) => {
            if (!isDraggable || !dragId || dragId === entry.id) return;
            e.preventDefault();
            e.dataTransfer.dropEffect = "move";
            const rect = e.currentTarget.getBoundingClientRect();
            const pos: "before" | "after" = e.clientY < rect.top + rect.height / 2 ? "before" : "after";
            setDropTarget((prev) => (prev && prev.id === entry.id && prev.pos === pos ? prev : { id: entry.id, pos }));
          }}
          onDrop={(e) => {
            if (!isDraggable) return;
            e.preventDefault();
            const sourceId = dragId || e.dataTransfer.getData("text/plain");
            if (sourceId && sourceId !== entry.id) {
              handlePrivateMoveItem(sourceId, entry.id, dropPos ?? "before");
            }
            setDragId(null);
            setDropTarget(null);
          }}
          onDragEnd={() => {
            setDragId(null);
            setDropTarget(null);
          }}
        >
          <div className="uil-linear-main" title={entry.text || displayLabel}>
            <button
              type="button"
              className="uil-drag-handle"
              disabled={!isDraggable}
              aria-label={t("settings-ui-layout.drag_reorder_hint")}
              title={t("settings-ui-layout.drag_reorder_hint")}
              onKeyDown={(e) => {
                if (!isDraggable) return;
                if (e.key === "ArrowUp") {
                  e.preventDefault();
                  handlePrivateReorder(entry.id, -1);
                } else if (e.key === "ArrowDown") {
                  e.preventDefault();
                  handlePrivateReorder(entry.id, 1);
                }
              }}
            >
              <Icon name="grip" size={12} />
            </button>
            <span className="uil-linear-icon">
              <Icon name="spark" size={14} stroke={1.85} />
            </span>
            <span className="uil-linear-name">{displayLabel}</span>
            {!compact && entry.text && <span className="uil-linear-sub">{entry.text}</span>}
          </div>

          <div className="uil-linear-state">
            <div
              className="uil-seg uil-seg-compact"
              data-disabled={!canWritePrivate ? "true" : undefined}
              role="group"
              aria-label={displayLabel}
            >
              {modes.map((mode) => (
                <button
                  key={mode}
                  type="button"
                  className="uil-seg-btn"
                  disabled={!canWritePrivate}
                  data-vis-btn={`${entry.id}:${mode}`}
                  aria-pressed={entry.visibility === mode}
                  onClick={() => handlePrivateVisibilityChange(entry, mode)}
                >
                  {t(`settings-ui-layout.vis_${mode}`)}
                </button>
              ))}
            </div>
          </div>
        </div>
      );
    };

    const pinnedList: ResolvedSavedPromptPlacement[] = [];
    const moreList: ResolvedSavedPromptPlacement[] = [];
    const hiddenList: ResolvedSavedPromptPlacement[] = [];
    for (const entry of visibleItems) {
      if (entry.visibility === "pinned") pinnedList.push(entry);
      else if (entry.visibility === "more") moreList.push(entry);
      else hiddenList.push(entry);
    }
    const sections = [
      { key: "pinned", label: t("settings-ui-layout.section_exposed"), items: pinnedList },
      { key: "more", label: t("settings-ui-layout.section_in_more"), items: moreList },
      { key: "hidden", label: t("settings-ui-layout.section_hidden"), items: hiddenList },
    ].filter((sec) => sec.items.length > 0);

    return (
      <>
        <p className="uil-private-desc">
          {t("settings-ui-layout.private_saved_prompts_desc", { assistant: assistantName })}
        </p>

        {privateReadOnlyReason === "unsupported" && (
          <div className="uil-private-banner" role="status" data-testid="uil-private-readonly-banner" data-reason="unsupported">
            <Icon name="info" size={13} className="shrink-0 text-ink-2" />
            <span>{t("settings-ui-layout.private_readonly_unsupported", { assistant: assistantName })}</span>
          </div>
        )}
        {privateReadOnlyReason === "owner_unavailable" && (
          <div className="uil-private-banner" role="status" data-testid="uil-private-readonly-banner" data-reason="owner_unavailable">
            <Icon name="warning" size={13} className="shrink-0 text-orange" />
            <span>{t("settings-ui-layout.private_readonly_offline", { assistant: assistantName })}</span>
          </div>
        )}
        {privateConflictNotice && (
          <div className="uil-private-banner" role="status" data-testid="uil-private-conflict-banner">
            <Icon name="info" size={13} className="shrink-0 text-accent-ink" />
            <span>{privateConflictNotice}</span>
            <button
              type="button"
              className="uil-subtle-btn ml-auto"
              onClick={() => setPrivateConflictNotice(null)}
            >
              {t("settings-ui-layout.popover_close")}
            </button>
          </div>
        )}

        <div className="uil-list-section" data-testid="uil-private-saved-prompts-list">
          {visibleItems.length === 0 ? (
            <div className="uil-private-empty" data-testid="uil-private-saved-prompts-empty">
              <span>
                {showOnlyHidden
                  ? t("settings-ui-layout.filter_empty")
                  : t("settings-ui-layout.private_empty", { assistant: assistantName })}
              </span>
              {!showOnlyHidden && (
                <button
                  type="button"
                  className="uil-setting-link"
                  data-jump-setting="skills"
                  onClick={() =>
                    jumpToManagement(savedPromptsManagementLink, t("settings-ui-layout.slot_composer_saved_prompts"))
                  }
                >
                  <span>{formatLinkText(savedPromptsManagementLink, false)}</span>
                  <Icon name="arrowUpRight" size={11} stroke={2} />
                </button>
              )}
            </div>
          ) : (
            <div className="uil-nav-groups" data-testid="uil-private-action-sections">
              {sections.map((sec) => (
                <div key={sec.key} className="uil-nav-group-sec" data-action-section={sec.key}>
                  <div className="uil-nav-group-head">
                    <span className="uil-nav-group-name">{sec.label}</span>
                    <span className="uil-nav-group-count">{sec.items.length}</span>
                  </div>
                  <div className="uil-linear-list" role="list">
                    {sec.items.map(renderPromptRow)}
                  </div>
                </div>
              ))}
            </div>
          )}
        </div>
      </>
    );
  };

  // ── Fullscreen Right 340px Inspector ───────────────────
  const isPrivateActive = activeRegionId === COMPOSER_SAVED_PROMPTS_REGION;
  const activePlatformHint = isPrivateActive
    ? t("settings-ui-layout.slot_composer_saved_prompts_hint", { assistant: assistantName })
    : t("settings-ui-layout.platforms_hint", {
        platforms: formatClients(activeRegion.clients),
      });
  const canResetActive = isPrivateActive
    ? canWritePrivate && privateResolved.modified
    : activeRegion.id === "core/navigation.sidebar-pages"
      ? sidebarNavModified
      : canWritePlacements && activeResolved.modified;

  const inspectorEl = (
    <section
      className="uil-inspector uil-inspector-side"
      data-testid="uil-control-deck"
      aria-label={t(isPrivateActive ? "settings-ui-layout.slot_composer_saved_prompts" : activeRegion.titleKey)}
    >
      <div className="uil-inspector-head" data-private-head={isPrivateActive ? "true" : undefined}>
        <div className="uil-inspector-title-wrap">
          <Icon name={isPrivateActive ? "spark" : activeRegion.icon} size={15} stroke={1.9} />
          <h2 className="uil-inspector-title">
            {t(isPrivateActive ? "settings-ui-layout.slot_composer_saved_prompts" : activeRegion.titleKey)}
          </h2>
          {isPrivateActive && (
            <span className="uil-private-badge" data-testid="uil-private-owner-badge">
              {t("settings-ui-layout.private_owner_badge", { assistant: assistantName })}
            </span>
          )}
          <div className="uil-info-wrap">
            <button
              type="button"
              className="uil-info-btn"
              data-testid="uil-platform-info"
              aria-label={activePlatformHint}
              title={activePlatformHint}
              aria-expanded={openInfoRegionId === activeRegionId}
              onClick={() => setOpenInfoRegionId((cur) => (cur === activeRegionId ? null : activeRegionId))}
            >
              <Icon name="info" size={13} />
            </button>
            {openInfoRegionId === activeRegionId && (
              <div className="uil-info-pop" role="tooltip">
                {activePlatformHint}
              </div>
            )}
          </div>
        </div>

        <div className="uil-inspector-head-actions">
          <button
            type="button"
            className="uil-subtle-btn"
            onClick={() => setDeckTab((tab) => (tab === "all" ? "current" : "all"))}
          >
            {t(deckTab === "all" ? "settings-ui-layout.deck_back_area" : "settings-ui-layout.deck_all_areas")}
          </button>
          <button
            type="button"
            className="uil-subtle-btn"
            data-testid="uil-reset-slot"
            disabled={!canResetActive}
            onClick={() => (isPrivateActive ? handleResetPrivateSavedPrompts() : handleResetRegion(activeResolved))}
          >
            {t("settings-ui-layout.reset_slot")}
          </button>
        </div>
      </div>

      <div className="uil-inspector-body">
        {deckTab === "current" ? (
          isPrivateActive ? (
            renderPrivateSavedPromptsBody({ compact: true })
          ) : (
            renderRegionBody(activeResolved, { compact: true })
          )
        ) : (
          <div className="uil-all-list" data-testid="uil-all-regions-grid">
            {WORKBENCH_REGIONS.map((region) => (
              <button
                key={region.id}
                type="button"
                className="uil-all-row"
                data-active={region.id === activeRegionId ? "true" : undefined}
                onClick={() => focusRegion(region.id)}
              >
                <Icon name={region.icon} size={14} />
                <span className="uil-all-row-name">{t(region.titleKey)}</span>
                <span className="uil-all-row-desc">{t(region.descKey)}</span>
                {region.id === activeRegionId && <Icon name="check" size={13} />}
              </button>
            ))}
            <button
              type="button"
              className="uil-all-row"
              data-active={isPrivateActive ? "true" : undefined}
              onClick={() => focusRegion(COMPOSER_SAVED_PROMPTS_REGION)}
            >
              <Icon name="spark" size={14} />
              <span className="uil-all-row-name">{t("settings-ui-layout.slot_composer_saved_prompts")}</span>
              <span className="uil-all-row-desc">
                {t("settings-ui-layout.private_owner_badge", { assistant: assistantName })}
              </span>
              {isPrivateActive && <Icon name="check" size={13} />}
            </button>
          </div>
        )}
      </div>
    </section>
  );

  // ── Non-Fullscreen Full-Site UI Components Vertical Feed ──
  const feedDomains = useMemo(() => {
    return WORKBENCH_DOMAINS.filter(
      (domain) =>
        feedFilter === "all" ||
        feedFilter === "modified" ||
        feedFilter === "hidden" ||
        feedFilter === domain.id,
    )
      .map((domain) => {
        const domainRegions = resolvedRegions.filter((res) => {
          if (res.region.domain !== domain.id) return false;
          if (feedFilter === "modified") return res.modified;
          if (feedFilter === "hidden") return res.items.some((e) => e.visibility === "hidden");
          return true;
        });
        return { domain, regions: domainRegions };
      })
      .filter((g) => g.regions.length > 0);
  }, [feedFilter, resolvedRegions]);

  const showPrivateSavedPromptsInFeed =
    feedFilter === "all" ||
    feedFilter === "chat" ||
    (feedFilter === "modified" && privateResolved.modified) ||
    (feedFilter === "hidden" && privateHiddenCount > 0);

  const privateSavedPromptsHint = t("settings-ui-layout.slot_composer_saved_prompts_hint", {
    assistant: assistantName,
  });

  const feedEl = (
    <div className="uil-feed" data-testid="uil-feed">
      <div
        className="uil-feed-bar"
        data-testid="uil-feed-filters"
        role="group"
        aria-label={t("settings-ui-layout.feed_aria")}
      >
        <button
          type="button"
          className="uil-feed-pill"
          data-feed-filter="all"
          aria-pressed={feedFilter === "all"}
          onClick={() => setFeedFilter("all")}
        >
          {t("settings-ui-layout.feed_all", { count: WORKBENCH_REGIONS.length + 1 })}
        </button>
        {WORKBENCH_DOMAINS.map((domain) => (
          <button
            key={domain.id}
            type="button"
            className="uil-feed-pill"
            data-feed-filter={domain.id}
            aria-pressed={feedFilter === domain.id}
            onClick={() => setFeedFilter(domain.id)}
          >
            {t(domain.titleKey)}
          </button>
        ))}
        <button
          type="button"
          className="uil-feed-pill"
          data-feed-filter="modified"
          aria-pressed={feedFilter === "modified"}
          onClick={() => setFeedFilter("modified")}
        >
          {t("settings-ui-layout.feed_modified", { count: modifiedRegionCount })}
        </button>
        <button
          type="button"
          className="uil-feed-pill"
          data-feed-filter="hidden"
          aria-pressed={feedFilter === "hidden"}
          onClick={() => setFeedFilter("hidden")}
        >
          {t("settings-ui-layout.feed_hidden", { count: totalHiddenCount })}
        </button>
      </div>

      {feedDomains.length === 0 && !showPrivateSavedPromptsInFeed ? (
        <div className="uil-feed-empty">
          <p className="uil-empty-note">
            {t(feedFilter === "modified" ? "settings-ui-layout.feed_empty_modified" : "settings-ui-layout.filter_empty")}
          </p>
        </div>
      ) : (
        <>
        {feedDomains.map(({ domain, regions }) => (
          <div key={domain.id} className="uil-feed-domain" data-feed-domain={domain.id}>
            <div className="uil-feed-domain-head">
              <span className="uil-feed-domain-title">{t(domain.titleKey)}</span>
              <span className="uil-feed-domain-count">{regions.length}</span>
            </div>

            <div className="uil-feed-cards">
              {regions.map((resolved) => {
                const { region, modified } = resolved;
                const regionPlatformHint = t("settings-ui-layout.platforms_hint", {
                  platforms: formatClients(region.clients),
                });
                const isActiveCard = region.id === activeRegionId;
                const canResetCard =
                  region.id === "core/navigation.sidebar-pages"
                    ? sidebarNavModified
                    : canWritePlacements && modified;

                return (
                  <section
                    key={region.id}
                    ref={(el) => {
                      feedCardRefs.current.set(region.id, el);
                    }}
                    className="uil-feed-card"
                    data-feed-slot={region.id}
                    data-active={isActiveCard ? "true" : undefined}
                    aria-label={t(region.titleKey)}
                  >
                    <div className="uil-inspector-head">
                      <div className="uil-inspector-title-wrap">
                        <Icon name={region.icon} size={15} stroke={1.9} />
                        <h3 className="uil-inspector-title">{t(region.titleKey)}</h3>
                        {modified && (
                          <span className="uil-modified-dot" title={t("settings-ui-layout.feed_modified_badge")} />
                        )}
                        <div className="uil-info-wrap">
                          <button
                            type="button"
                            className="uil-info-btn"
                            data-testid={isActiveCard ? "uil-platform-info" : undefined}
                            data-slot-info={region.id}
                            aria-label={regionPlatformHint}
                            title={regionPlatformHint}
                            aria-expanded={openInfoRegionId === region.id}
                            onClick={() => setOpenInfoRegionId((cur) => (cur === region.id ? null : region.id))}
                          >
                            <Icon name="info" size={13} />
                          </button>
                          {openInfoRegionId === region.id && (
                            <div className="uil-info-pop" role="tooltip">
                              {regionPlatformHint}
                            </div>
                          )}
                        </div>
                      </div>

                      <div className="uil-inspector-head-actions">
                        <button
                          type="button"
                          className="uil-subtle-btn uil-locate-canvas-btn"
                          data-feed-locate={region.id}
                          onClick={() => focusRegion(region.id, { scrollCanvas: true })}
                        >
                          <Icon name="locate" size={12} stroke={1.9} />
                          <span>{t("settings-ui-layout.feed_locate_canvas")}</span>
                        </button>
                        <button
                          type="button"
                          className="uil-subtle-btn"
                          data-feed-reset={region.id}
                          disabled={!canResetCard}
                          onClick={() => handleResetRegion(resolved)}
                        >
                          {t("settings-ui-layout.reset_slot")}
                        </button>
                      </div>
                    </div>

                    <div className="uil-inspector-body">
                      {renderRegionBody(resolved, { compact: false, onlyHidden: feedFilter === "hidden" })}
                    </div>
                  </section>
                );
              })}
            </div>
          </div>
        ))}

        {showPrivateSavedPromptsInFeed && (
          <div
            className="uil-feed-domain"
            data-feed-domain="assistant-private"
            data-testid="uil-private-saved-prompts-section"
          >
            <div className="uil-feed-domain-head">
              <span className="uil-feed-domain-title">
                {t("settings-ui-layout.private_domain_title", { assistant: assistantName })}
              </span>
              <span className="uil-feed-domain-count">1</span>
            </div>

            <div className="uil-feed-cards">
              <section
                ref={(el) => {
                  feedCardRefs.current.set(COMPOSER_SAVED_PROMPTS_REGION, el);
                }}
                className="uil-feed-card"
                data-feed-slot={COMPOSER_SAVED_PROMPTS_REGION}
                data-owner-kind="assistant_private"
                data-owner-manager={shownManagerId}
                data-active={isPrivateActive ? "true" : undefined}
                aria-label={t("settings-ui-layout.slot_composer_saved_prompts")}
              >
                <div className="uil-inspector-head" data-private-head="true">
                  <div className="uil-inspector-title-wrap">
                    <Icon name="spark" size={15} stroke={1.9} />
                    <h3 className="uil-inspector-title">{t("settings-ui-layout.slot_composer_saved_prompts")}</h3>
                    <span className="uil-private-badge" data-testid="uil-private-owner-badge">
                      <Icon name="lock" size={10} />
                      <span>{t("settings-ui-layout.private_owner_badge", { assistant: assistantName })}</span>
                    </span>
                    {privateResolved.modified && (
                      <span className="uil-modified-dot" title={t("settings-ui-layout.feed_modified_badge")} />
                    )}
                    <div className="uil-info-wrap">
                      <button
                        type="button"
                        className="uil-info-btn"
                        data-slot-info={COMPOSER_SAVED_PROMPTS_REGION}
                        aria-label={privateSavedPromptsHint}
                        title={privateSavedPromptsHint}
                        aria-expanded={openInfoRegionId === COMPOSER_SAVED_PROMPTS_REGION}
                        onClick={() =>
                          setOpenInfoRegionId((cur) =>
                            cur === COMPOSER_SAVED_PROMPTS_REGION ? null : COMPOSER_SAVED_PROMPTS_REGION,
                          )
                        }
                      >
                        <Icon name="info" size={13} />
                      </button>
                      {openInfoRegionId === COMPOSER_SAVED_PROMPTS_REGION && (
                        <div className="uil-info-pop" role="tooltip">
                          {privateSavedPromptsHint}
                        </div>
                      )}
                    </div>
                  </div>

                  <div className="uil-inspector-head-actions">
                    <button
                      type="button"
                      className="uil-setting-link"
                      data-testid="uil-manage-saved-prompts"
                      data-jump-setting="skills"
                      title={formatLinkTitle(savedPromptsManagementLink)}
                      onClick={() =>
                        jumpToManagement(
                          savedPromptsManagementLink,
                          t("settings-ui-layout.slot_composer_saved_prompts"),
                        )
                      }
                    >
                      <span>{formatLinkText(savedPromptsManagementLink, false)}</span>
                      <Icon name="arrowUpRight" size={11} stroke={2} />
                    </button>
                    <button
                      type="button"
                      className="uil-subtle-btn"
                      data-testid="uil-private-reset"
                      data-feed-reset={COMPOSER_SAVED_PROMPTS_REGION}
                      disabled={!canWritePrivate || !privateResolved.modified}
                      onClick={handleResetPrivateSavedPrompts}
                    >
                      {t("settings-ui-layout.reset_slot")}
                    </button>
                  </div>
                </div>

                <div className="uil-inspector-body">
                  {renderPrivateSavedPromptsBody({ compact: false, onlyHidden: feedFilter === "hidden" })}
                </div>
              </section>
            </div>
          </div>
        )}
        </>
      )}
    </div>
  );

  const workbenchContent = (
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
          {statusBannerEl}
          <div className="uil-fs-body">
            <div className="uil-fs-stage-col">{stageEl}</div>
            {inspectorOpen && <aside className="uil-fs-inspector-col">{inspectorEl}</aside>}
          </div>
        </div>
      ) : (
        <>
          {statusBannerEl}
          <div className="uil-workbench">
            {topbarEl}
            {stageEl}
          </div>
          {feedEl}
        </>
      )}
    </div>
  );

  // ── Notion-style 36px Independent Portal Floating Micro-Bar ──
  const floatNavKey = floatBar ? parseNavPagePlacementId(floatBar.itemId) : null;
  const floatNavPage = useMemo(
    () => (floatNavKey ? purePages.find((p) => p.k === floatNavKey) : undefined),
    [floatNavKey, purePages],
  );
  const floatCatalogItem = floatBar ? getWorkbenchItem(floatBar.itemId) : undefined;
  const floatResolvedRegion = floatBar ? regionsById.get(floatBar.regionId) : undefined;
  const floatResolvedItem = floatResolvedRegion?.items.find((e) => e.item.id === floatBar?.itemId);
  const floatLabel = floatNavPage?.label ?? (floatCatalogItem ? t(floatCatalogItem.item.titleKey) : "");
  const floatManagement = floatNavKey
    ? SIDEBAR_PAGE_MANAGEMENT[floatNavKey]
    : floatCatalogItem?.item.management;

  const floatBarPortal =
    floatBar && (floatResolvedItem || floatNavPage) && typeof document !== "undefined"
      ? createPortal(
          <div
            ref={floatBarRef}
            className="uil-float-bar"
            data-uil-float-bar="true"
            role="dialog"
            aria-label={floatLabel}
            data-testid="uil-quick-popover"
            style={
              floatCoords
                ? { left: floatCoords.left, top: floatCoords.top }
                : { left: 12, top: 12, visibility: "hidden" }
            }
          >
            {floatNavKey ? (
              <select
                className="uil-float-group-select"
                data-testid="uil-float-group-select"
                aria-label={t("settings-ui-layout.nav_move_group_aria")}
                value={navPageGroupOf(floatNavKey)}
                onChange={(e) => handleMoveNavPageToGroup(floatNavKey, e.target.value)}
              >
                {navGroupOptions.map((opt) => (
                  <option key={opt.id || "__top__"} value={opt.id}>
                    {opt.label}
                  </option>
                ))}
              </select>
            ) : floatResolvedItem?.source === "protected" ? (
              <span
                className="uil-float-protected"
                title={t(floatResolvedItem.item.protectedReasonKey ?? "settings-ui-layout.protected_float_hint")}
              >
                <Icon name="lock" size={12} />
                <span>{t("settings-ui-layout.protected_float_hint")}</span>
              </span>
            ) : floatResolvedItem && floatResolvedRegion ? (
              <div
                className="uil-float-seg"
                role="group"
                aria-label={t("settings-ui-layout.inspector_placement")}
              >
                {visibilityModesFor(floatResolvedRegion.region).map((mode) => {
                  const enabled =
                    canWritePlacements &&
                    (floatResolvedItem.source === "live" || floatResolvedItem.source === "adoptable");
                  return (
                    <button
                      key={mode}
                      type="button"
                      className="uil-float-seg-btn"
                      disabled={!enabled}
                      data-popover-vis={mode}
                      aria-pressed={floatResolvedItem.visibility === mode}
                      onClick={() =>
                        handleVisibilityChange(floatResolvedRegion.region, floatResolvedItem, mode)
                      }
                    >
                      {visibilityLabelFor(floatResolvedRegion.region, mode)}
                    </button>
                  );
                })}
              </div>
            ) : null}

            {floatManagement && (
              <>
                <span className="uil-float-div" aria-hidden="true" />
                <button
                  type="button"
                  className="uil-float-jump"
                  data-testid="uil-popover-jump"
                  title={formatLinkTitle(floatManagement)}
                  onClick={() => jumpToManagement(floatManagement, floatLabel)}
                >
                  <span>{formatLinkText(floatManagement, false)}</span>
                  <Icon name="arrowUpRight" size={11} stroke={2} />
                </button>
              </>
            )}

            <span className="uil-float-div" aria-hidden="true" />
            <button
              type="button"
              className="uil-float-close"
              aria-label={t("settings-ui-layout.popover_close")}
              onClick={() => setFloatBar(null)}
            >
              <Icon name="x" size={12} stroke={2.1} />
            </button>
          </div>,
          document.body,
        )
      : null;

  if (fullscreen && typeof document !== "undefined") {
    return (
      <>
        {createPortal(workbenchContent, document.body)}
        {floatBarPortal}
      </>
    );
  }
  return (
    <>
      {workbenchContent}
      {floatBarPortal}
    </>
  );
}
