import { useCallback, useEffect, useRef, useState, useSyncExternalStore, type ComponentProps, type ReactNode } from "react";
import { t } from "../../i18n";
import { credentialOwner, subscribeCredentialOwner } from "../../lib/api";
import { useDiscussionPlacement } from "../../lib/extension-conversation-placement";
import { useExtensionPlaceLookup, useExtensionSlot } from "../../lib/extension-slots";
import type { UIPush } from "../../lib/extension-ui";
import { PAGES_INDEX, PAGES_UI } from "../../lib/extension-ui-slots";
import { useChosenManager, useKnownDefault } from "../../lib/manager-choice";
import { closePanel, isExtensionPanel, usePanel } from "../../lib/panel";
import { navigate, routeAt, stripExtensionState } from "../../lib/router";
import { cx } from "../../ui/atoms";
import { Empty } from "../../ui/Empty";
import { type ExtensionUI, nameBesideTitle, pageRoute } from "./ExtensionSlots";

type PageTarget = { extension: string; ui: string; state?: string };

function useExtensionPage({ extension, ui, state: routeState }: PageTarget) {
  const picked = useChosenManager();
  const knownDefault = useKnownDefault();
  const slotManager = picked ?? undefined;
  const findPlace = useExtensionPlaceLookup(slotManager);
  const navPages = useExtensionSlot("nav_page", slotManager);
  // the extension's side panel page (side_panel): this page offers to open it beside whatever page comes next
  const sidePanel = useExtensionSlot("side_panel", slotManager).find((p) => p.extension === extension && p.id !== ui);
  const panel = usePanel();
  const discussionOpen = panel?.kind === "extension-conversation" && panel.conversation.origin.extension === extension;
  function handleClose() {
    if (discussionOpen) closePanel();
  }
  const discussionPlacement = useDiscussionPlacement();
  const panelOpen = !!sidePanel && isExtensionPanel(panel, extension, sidePanel.id);
  const place = findPlace(extension, ui);
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, () => "offline");
  const [n, setN] = useState(0);
  const active = picked ?? knownDefault;
  // Discovering the initial default on load keeps the mounted page (preserving typed input);
  // switching assistants or moving to a different default unmounts the prior installation cleanly.
  const settled = useRef(active);
  if (!settled.current && active) settled.current = active;
  const switchKey = active === settled.current ? "" : active;
  // a page a card or a section pushed opens here with the state it was pushed with (?state=);
  // switching assistants drops stale state from the previous installation immediately.
  const routeKey = `${extension}\0${ui}`;
  const rawState = routeState !== undefined ? (routeState || undefined) : (new URLSearchParams(location.search).get("state") ?? undefined);
  const stateOwner = useRef({ routeKey, switchKey, dropped: false });
  if (stateOwner.current.routeKey !== routeKey) stateOwner.current = { routeKey, switchKey, dropped: false };
  else if (stateOwner.current.switchKey !== switchKey) stateOwner.current = { routeKey, switchKey, dropped: Boolean(rawState) };
  else if (!rawState && stateOwner.current.dropped) stateOwner.current.dropped = false;
  const dropped = stateOwner.current.dropped;
  const state = dropped ? undefined : rawState;
  useEffect(() => {
    if (!dropped) return;
    const next = stripExtensionState();
    if (next !== null) navigate(next, true);
  }, [dropped, switchKey]);
  // Dashboards (#15017): a page is titled by its own view (the hub writes the page's title there), since only a pinned
  // page is listed; then its place's, then the product's name, never its id. Every page but the index says under its
  // title that Persona keeps it, in the app's words at every width: the page's own words cannot pass for the app's.
  const pages = extension === PAGES_UI;
  const owned = pages && ui !== PAGES_INDEX;
  const isNavPage = place?.placement === "nav_page" || (pages && ui === PAGES_INDEX) || navPages.some((p) => p.extension === extension && p.id === ui);
  const discussion = !extension.startsWith("-") && discussionPlacement === "pinned";
  const conversationBindingReady = discussion && isNavPage;
  const fallbackUi = place?.fallback_ui && place.fallback_ui !== ui ? place.fallback_ui : undefined;
  const parentUi = fallbackUi ?? navPages.find((p) => p.extension === extension && p.id !== ui)?.id;
  const isSubpage = !isNavPage && (place?.placement === "extension_page" || place?.placement === "plugin_page" || Boolean(parentUi));
  const goBack = useCallback(() => {
    const previous = (history.state as { extensionBack?: unknown } | null)?.extensionBack;
    if (typeof previous === "string" && previous.startsWith("/") && !previous.startsWith("//") && routeAt(previous) && history.length > 1) {
      history.back();
      return;
    }
    navigate(parentUi ? pageRoute(extension, parentUi) : { name: "persona" });
  }, [extension, parentUi]);
  // the title its view gave, for the page and assistant it was given for (this page stays mounted from one page to the next)
  const at = `${switchKey}\0${extension}/${ui}`;
  const [drawn, setDrawn] = useState<{ at: string; title?: string }>();
  const onTitle = useCallback((title?: string) => setDrawn({ at, title }), [at]);
  const viewTitle = pages && drawn?.at === at ? drawn.title : undefined;
  const title = viewTitle || place?.title || (pages ? t("extensions-extensionslots.dashboards") : ui);
  // the extension's name after the title, unless it only says the title again (a Dashboards page says who keeps it instead)
  const name = owned ? undefined : nameBesideTitle(place?.extension_name, title);
  return {
    at, findPlace, owner, switchKey, state, onTitle,
    access: { navPage: isNavPage, discussion: discussion && (!place || isNavPage),
      installation: findPlace.installation, rediscovering: findPlace.rediscovering, redraw: n },
    header: {
      active, slotManager, place, isSubpage, goBack, owned, pages, name, title,
      discussionPlacement, conversationBindingReady, discussionOpen, handleClose, sidePanel, panelOpen, setN,
      keptByPersona: t("extensions-extensionslots.kept_by_persona"),
      closeLabel: t("extensions-extensionslots.side_panel_close"),
      openLabel: t("extensions-extensionslots.side_panel_open"),
      redrawLabel: t("extensions-extensionslots.redraw"),
    },
  };
}

export function ExtensionPageViewport({ backToMain, children, renderView, ...target }: PageTarget & {
  backToMain: (label: string) => ReactNode;
  renderView: (key: string, props: ComponentProps<typeof ExtensionUI>) => ReactNode;
  children: (header: ReturnType<typeof useExtensionPage>["header"], content: ReactNode) => ReactNode;
}) {
  const { extension, ui } = target;
  const { at: page, header, findPlace, owner, switchKey, state, onTitle, access } = useExtensionPage(target);
  const { slotManager, active, conversationBindingReady, title, place, pages } = header;
  // Code, review and canvas views can ask for the wider column.
  const [wideAt, setWideAt] = useState<{ page: string; wide: boolean }>();
  const onWide = useCallback((next: boolean) => setWideAt({ page, wide: next }), [page]);
  const wide = wideAt?.page === page && wideAt.wide;
  // An authorized Web bundle can fill the space below the header.
  const [fullViewportAt, setFullViewportAt] = useState<{ page: string; active: boolean }>();
  const onFullViewport = useCallback((active: boolean) => {
    setFullViewportAt((prev) => {
      if (!active && prev && prev.page !== page) return prev;
      return prev?.page === page && prev.active === active ? prev : { page, active };
    });
  }, [page]);
  const fullViewport = fullViewportAt?.page === page && fullViewportAt.active;
  // Custom bundles and links to a dashboard can use the full page route.
  const openPage = useCallback(function followPush(push: UIPush) {
    if (!push.ui || push.ui === ui) return false;
    const bundle = Boolean(findPlace(extension, push.ui)?.web_bundle);
    if (push.presentation === "sheet" && !bundle) return false;
    if (extension === PAGES_UI ? push.state : !bundle) return false;
    navigate(pageRoute(extension, push.ui, push.state));
    return true;
  }, [extension, ui, findPlace]);
  const missingView = (
    <div role="status">
      <Empty
        icon="extension"
        title={t("extensions-extensionslots.page_unavailable")}
        action={backToMain(t("extensions-extensionslots.back_to_main"))}
      />
    </div>
  );
  const content = (
    <div
      data-extension-page-viewport={fullViewport ? "full" : undefined}
      className={cx("min-h-0 flex-1", fullViewport ? "flex flex-col overflow-hidden" : "overflow-y-auto")}
    >
      <div
        data-extension-page-container
        data-extension-page-layout={fullViewport ? "full-viewport" : wide ? "wide" : "reading"}
        className={cx(
          "flex flex-col",
          fullViewport
            ? "min-h-0 w-full flex-1"
            : cx("mx-auto px-4 py-6 sm:px-8", wide ? "max-w-[1680px]" : "max-w-[880px]"),
        )}
      >
        {renderView(JSON.stringify([extension, ui, owner, switchKey]), {
          manager: slotManager, setupOwner: active, conversationBindingReady, workspace: access,
          extension, ui, title, bare: true, state, webBundlePlace: place, missingView,
          onWide, onFullViewport, remember: true, openPage, onTitle: pages ? onTitle : undefined,
        })}
      </div>
    </div>
  );
  return children(header, content);
}
