// Outer display-options trigger buttons for the Web sidebar (#27527).
// Lightweight at rest: checklist popovers and their copy load lazily on intent via SidebarDisplayMenus.
import { memo, Suspense, useState } from "react";
import { t } from "../i18n";
import { lazyPage } from "../lib/lazy-page";
import { isDefaultRowDisplay, useHiddenNavPages, useSidebarRowDisplay } from "../lib/sidebar-display";
import { cx } from "../ui/atoms";
import { Icon } from "../ui/icons";

const LazyRowDisplayMenu = lazyPage(() => import("./SidebarDisplayMenus").then((m) => m.SidebarRowDisplayMenu));
const LazyNavDisplayMenu = lazyPage(() => import("./SidebarDisplayMenus").then((m) => m.SidebarNavDisplayMenu));

const preloadRowMenu = () => void LazyRowDisplayMenu.preload().catch(() => {});
const preloadNavMenu = () => void LazyNavDisplayMenu.preload().catch(() => {});

const TRIGGER_BASE =
  "touch-hit relative z-10 flex shrink-0 items-center justify-center transition-[background-color,color,transform] duration-150 active:scale-[0.94]";

/** Outer trigger button in the Persona chats header for toggling per-row metadata on pinned & conversation rows. */
export const SidebarRowDisplayButton = memo(function SidebarRowDisplayButton({ className }: { className?: string }) {
  const [anchor, setAnchor] = useState<HTMLElement | null>(null);
  const prefs = useSidebarRowDisplay();
  const customized = !isDefaultRowDisplay(prefs);
  const open = anchor !== null;
  const label = t("sidebar.row_display_options");

  return (
    <>
      <button
        type="button"
        data-sidebar-row-display-btn=""
        data-customized={customized ? "true" : undefined}
        aria-label={label}
        aria-haspopup="menu"
        aria-expanded={open}
        title={label}
        onPointerEnter={preloadRowMenu}
        onFocus={preloadRowMenu}
        onClick={(e) => {
          e.stopPropagation();
          const el = e.currentTarget;
          setAnchor((cur) => (cur ? null : el));
        }}
        className={cx(
          TRIGGER_BASE,
          "size-6 rounded-chip [@media(pointer:coarse)]:size-11",
          open ? "bg-hover text-ink" : customized ? "text-ink hover:bg-hover" : "text-ink-3 hover:bg-hover hover:text-ink",
          className,
        )}
      >
        <span className="relative inline-flex items-center justify-center">
          <Icon name="sliders" size={13} stroke={1.9} />
          {customized && <span aria-hidden className="absolute -top-1 -right-1 size-1.5 rounded-full bg-accent" />}
        </span>
      </button>
      {anchor && (
        <Suspense fallback={null}>
          <LazyRowDisplayMenu anchor={anchor} onClose={() => setAnchor(null)} />
        </Suspense>
      )}
    </>
  );
});

/** Persistent outer trigger button for toggling primary navigation & More entries (including extension nav_page items). */
export const SidebarNavDisplayButton = memo(function SidebarNavDisplayButton({
  rail = false,
  className,
}: {
  rail?: boolean;
  className?: string;
}) {
  const [anchor, setAnchor] = useState<HTMLElement | null>(null);
  const hidden = useHiddenNavPages();
  const customized = hidden.size > 0;
  const open = anchor !== null;
  const label = t("sidebar.nav_display_options");

  return (
    <>
      <button
        type="button"
        data-sidebar-nav-display-btn=""
        data-customized={customized ? "true" : undefined}
        aria-label={label}
        aria-haspopup="menu"
        aria-expanded={open}
        title={label}
        onPointerEnter={preloadNavMenu}
        onFocus={preloadNavMenu}
        onClick={(e) => {
          e.stopPropagation();
          const el = e.currentTarget;
          setAnchor((cur) => (cur ? null : el));
        }}
        className={cx(
          TRIGGER_BASE,
          rail ? "size-9 rounded-[9px]" : "size-6 rounded-chip [@media(pointer:coarse)]:size-11",
          open ? "bg-hover text-ink" : customized ? "text-ink hover:bg-hover" : "text-ink-3 hover:bg-hover hover:text-ink",
          className,
        )}
      >
        <span className="relative inline-flex items-center justify-center">
          <Icon name="sliders" size={rail ? 15 : 13} stroke={1.9} />
          {customized && <span aria-hidden className="absolute -top-1 -right-1 size-1.5 rounded-full bg-accent" />}
        </span>
      </button>
      {anchor && (
        <Suspense fallback={null}>
          <LazyNavDisplayMenu anchor={anchor} onClose={() => setAnchor(null)} align={rail ? "left" : "right"} />
        </Suspense>
      )}
    </>
  );
});
