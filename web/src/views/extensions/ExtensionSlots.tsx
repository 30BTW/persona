// The extensions' places among the web's own pages (docs/extensions/extensions.md "UI slots"): a nav_page's full page (/extension/<id>/<ui>,
// its entry is on the sidebar), rendered by ExtensionUI; the list comes from
// lib/extension-slots.ts. The cards on "Overview" and the sections on a machine's page are ExtensionPlaces.tsx, which
// loads with those pages.
import { Suspense } from "react";
import { uiIcon, type UIIcon, type UITone } from "../../lib/extension-ui-slots";
import { navigate, type Route } from "../../lib/router";
import { extensionConversationPlacement } from "../../lib/extension-conversation-placement";
import { toggleExtensionPanel } from "../../lib/panel";
import { t } from "../../i18n";
import { Button, IconButton, Loading } from "../../ui/atoms";
import type { IconName } from "../../ui/icons";
import { lazyPage } from "../../lib/lazy-page";
import { ROW_ICON } from "./icon-map";
import { NavPageIcon } from "./NavPageIcon";

export { NavPageIcon, type NavPageIconProps } from "./NavPageIcon";

// The extension page is its own chunk (#1794): App.tsx reaches this file for the sidebar's and the nav page's icons and
// titles, and the first screen draws no extension UI. A page, a card and a section (ExtensionPlaces.tsx) each wait under
// their own Suspense (the page keeps its top bar) with the Loading that ExtensionUI shows while it asks for its view. Not
// a `page`: the side panel (ExtensionSidePanel.tsx) draws it beside the conversation.
export const ExtensionUI = lazyPage(() => import("../settings/ExtensionView").then((m) => m.ExtensionUI));
const ExtensionPageViewport = lazyPage(() => Promise.all([
  import("./ExtensionPageViewport"), ExtensionUI.preload(),
]).then(([m]) => m.ExtensionPageViewport), { routes: ["extension"], page: false });

/** A nav_page's icon from the fixed vocabulary, as one of the web's icons: the glyph a row draws for the name (#16281),
 *  and `map`; unknown: the extension's. */
const NAV_ICON: Record<UIIcon, IconName> = { ...ROW_ICON, map: "map" };
export const navIcon = (icon?: string): IconName => NAV_ICON[uiIcon(icon)];

/** A badge's tone as the sidebar's badge colors. */
export const BADGE_TONE: Record<UITone, "red" | "orange" | "green" | "neutral"> = { danger: "red", caution: "orange", positive: "green", neutral: "neutral" };

/** Where an extension's full page opens. */
export const pageRoute = (extension: string, ui: string, state?: string): Route => ({ name: "extension", extension, ui, ...(state ? { state } : {}) });

/** The extension's name where it is written beside a place's title (a page's top bar, an Overview card's and a
 *  machine section's heading): nothing when it only says the title again ("Example Example", #3115, #10940), compared
 *  without case and the spaces around it. */
export function nameBesideTitle(name: string | undefined, title: string): string | undefined {
  return name && name.trim().toLowerCase() !== title.trim().toLowerCase() ? name : undefined;
}

/** An extension's full page, with the navigation controls in their registered host. */
export function ExtensionNavPage({ extension, ui, state, onToggleSidebar }: { extension: string; ui: string; state?: string; onToggleSidebar: () => void }) {
  const backToMain = (label: string) => (
    <Button tone="secondary" icon="home" onClick={() => navigate({ name: "persona" })}>{label}</Button>
  );
  return (
    <Suspense fallback={<Loading />}>
      <ExtensionPageViewport extension={extension} ui={ui} state={state} backToMain={backToMain}
        renderView={(key, props) => (
          <Suspense fallback={<Loading />}>
            <ExtensionUI key={key} {...props} />
          </Suspense>
        )}
      >
        {(header, content) => {
          const {
            active, slotManager, place, isSubpage, goBack, owned, pages, name, title, discussionOpen, handleClose,
            sidePanel, panelOpen, setN, keptByPersona, closeLabel, openLabel, redrawLabel,
          } = header;
          const discussionPlacement = header.discussionPlacement;
          const conversationBindingReady = header.conversationBindingReady;
          const showDiscussionClose = discussionPlacement === "pinned" && conversationBindingReady && discussionOpen;
          const heading = <h1 className="min-w-0 truncate text-[14px] font-semibold text-ink">{title}</h1>;
          return (
            <div className="flex h-full flex-col">
              <header className="flex h-14 shrink-0 items-center gap-2 border-b border-line px-3 sm:px-4">
                <IconButton icon="sidebar" label={t("app.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />
                {isSubpage && <IconButton icon="arrowLeft" label={t("sidepanel.back")} onClick={goBack} />}
                <span className="flex size-7 shrink-0 items-center justify-center rounded-[8px] bg-field text-ink-2">
                  <NavPageIcon
                    icon={navIcon(place?.icon ?? (pages ? "chart" : undefined))}
                    navIconUrl={place?.nav_icon_url}
                    manager={active || undefined}
                    size={14}
                    templateSize={15}
                  />
                </span>
                {owned ? (
                  <div className="min-w-0">
                    {heading}
                    <p className="truncate text-label text-ink-3" data-ownership-line>{keptByPersona}</p>
                  </div>
                ) : (
                  heading
                )}
                {name && <span className="hidden min-w-0 truncate text-label text-ink-3 sm:inline">{name}</span>}
                <span className="flex-1" />
                {showDiscussionClose && (
                  <IconButton
                    data-ui-placement={extensionConversationPlacement.id}
                    icon="chat"
                    label={closeLabel}
                    pressed
                    onClick={handleClose}
                  />
                )}
                {sidePanel && (
                  <IconButton
                    icon="sidebar"
                    label={panelOpen ? closeLabel : openLabel}
                    pressed={panelOpen}
                    onClick={() => toggleExtensionPanel(extension, sidePanel.id, slotManager)}
                  />
                )}
                <IconButton icon="retry" label={redrawLabel} onClick={() => setN((x) => x + 1)} />
              </header>
              {content}
            </div>
          );
        }}
      </ExtensionPageViewport>
    </Suspense>
  );
}
