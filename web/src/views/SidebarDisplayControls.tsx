// The outer display-options button beside the Web sidebar's Persona chats (#27527).
// Lightweight at rest: its checklist popover and copy load lazily on intent via SidebarDisplayMenus. Which pages the
// sidebar and More show is chosen in Settings › Appearance (settings/SidebarNavVisibility.tsx), not from a button here.
import { memo, Suspense, useState } from "react";
import { t } from "../i18n";
import { lazyPage } from "../lib/lazy-page";
import { isDefaultRowDisplay, useSidebarRowDisplay } from "../lib/sidebar-display";
import { cx } from "../ui/atoms";
import { Icon } from "../ui/icons";

const LazyRowDisplayMenu = lazyPage(() => import("./SidebarDisplayMenus").then((m) => m.SidebarRowDisplayMenu));

const preloadRowMenu = () => void LazyRowDisplayMenu.preload().catch(() => {});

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
