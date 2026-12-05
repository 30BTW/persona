// The sidebar's pages as a list in groups, as Lark arranges its own (the owner's choice, 2026-12-01: P-D1..P-D4): the
// everyday pages on top (Overview, Inbox, To-dos), the user's own groups and the extensions' under their titles, and
// every other page under More, folded. A page's right-click (⋯ on touch) moves it to another group, a new one, More or
// the top; a group's renames or deletes it. The arrangement is the hub's navigation `pages` (lib/sidebar-pages.ts), so
// every device shows the same.
import { memo, useRef, useState } from "react";
import { t } from "../i18n";
import { clearPageGroup, removePageGroup, setPageGroup, setPageShown, type PageSection } from "../lib/sidebar-pages";
import { useFolded } from "../lib/use-folded";
import { Collapse, Menu, sidebarFoldMotion, type MenuItem } from "../ui/atoms";
import { contextMenuProps } from "../ui/context-menu";
import { Icon } from "../ui/icons";
import type { MenuAt } from "../ui/menu-model";
import { lazyDialog } from "./LazyOverlay";
import { pageLabel, type GoFn, type NavPage, type RegFn } from "./SidebarParts";
import { NavRow } from "./SidebarRows";

const PageGroupNameDialog = lazyDialog(() => import("./PageGroupNameDialog").then((m) => m.PageGroupNameDialog));

export const MORE_GROUP = "more";

export type PageArrangement = { top: NavPage[]; groups: PageSection<NavPage>[]; more: NavPage[]; ids: string[] };

/** The list as drawn: `top` (the Pages group from `arrangeSections`), the other groups in their order (a user's own
 *  even while empty, so a page can be moved into it), then More (every page not in the list, in the user's order).
 *  `ids`: every group's id in order, for the group operations. */
export function arrangePageList(sections: PageSection<NavPage>[], more: NavPage[]): PageArrangement {
  return {
    top: sections.find((g) => !g.id)?.pages ?? [],
    groups: sections.filter((g) => g.id && (g.pages.length > 0 || g.id.startsWith("u:"))),
    more,
    ids: sections.map((g) => g.id),
  };
}

/** Whether a group of the list is open: More starts folded, the others open; each kept with the sidebar's folds. */
export function usePageGroupOpen(id: string, holds = false): [boolean, () => void] {
  const [folded, toggle] = useFolded(`pages:${id}`, id === MORE_GROUP, { all: false, holds });
  return [!folded, toggle];
}

/** Whether a group is open as the open sidebar left it (read where a hook per group cannot be: the rail), More folded
 *  until opened. */
export function pageGroupOpen(id: string): boolean {
  let stored: string | null = null;
  try { stored = localStorage.getItem(`fold:pages:${id}`); } catch { /* storage off: the default */ }
  return stored === null ? id !== MORE_GROUP : stored !== "1";
}

/** The rail's runs of icons, a line between them (P-D4): the top, then each open group; a folded group's pages and More
 *  (folded) wait behind the rail's More. */
export function railPageRuns(list: PageArrangement): { runs: NavPage[][]; tucked: NavPage[] } {
  const runs: NavPage[][] = [list.top];
  const tucked: NavPage[] = [];
  for (const g of list.groups) {
    if (pageGroupOpen(g.id)) runs.push(g.pages);
    else tucked.push(...g.pages);
  }
  if (pageGroupOpen(MORE_GROUP)) runs.push(list.more);
  else tucked.push(...list.more);
  return { runs: runs.filter((r) => r.length > 0), tucked };
}

type Naming = { mode: "new"; page?: string } | { mode: "rename"; id: string; title: string };
type OpenMenu = { at: MenuAt; items: MenuItem[]; header?: string };

// Every sessions push re-renders the sidebar: memoized (its props are stable: the list is memoized on the pages and
// the arrangement), and each row keeps one menu function for its life, so a push renders no page row again (NavRow's
// sameProps) and a badge renders only its own row.
export const SidebarPageList = memo(function SidebarPageList({ list, reg, hover, activeKey, go, notice }: { list: PageArrangement; reg: RegFn; hover: (k: string | null) => void; activeKey: string; go: GoFn; /** The hub's notice (an update, a problem), under the list and outside every fold: Settings, where it would sit, is in the assistant's menu. */ notice?: React.ReactNode }) {
  const [menu, setMenu] = useState<OpenMenu | null>(null);
  const [naming, setNaming] = useState<Naming | null>(null);
  const latest = useRef(list);
  latest.current = list;
  const groupOf = (k: string) => {
    const now = latest.current;
    return now.more.some((p) => p.k === k) ? MORE_GROUP : now.groups.find((g) => g.pages.some((p) => p.k === k))?.id ?? "";
  };
  const moveTo = (k: string, id: string) => {
    // leave any group too, so the page returns to Pages if switched back on later
    if (id === MORE_GROUP) return void (clearPageGroup(k), setPageShown(k, false));
    setPageShown(k, true);
    setPageGroup(k, id);
  };
  const openPageMenu = (k: string, at: MenuAt) => {
    const now = latest.current;
    const p = [...now.top, ...now.groups.flatMap((g) => g.pages), ...now.more].find((x) => x.k === k);
    if (!p) return;
    const here = groupOf(k);
    const to = (id: string, label: string): MenuItem => ({ key: `to:${id}`, label, checked: here === id, onSelect: () => moveTo(k, id) });
    setMenu({
      at,
      header: p.label,
      items: [{
        key: "move",
        label: t("sidebar.move_page_to_group"),
        icon: "arrowRight",
        onSelect: () => {},
        children: [
          { key: "new", label: t("sidebar.new_page_group"), icon: "plus", onSelect: () => setNaming({ mode: "new", page: k }) },
          ...now.groups.map((g) => to(g.id, g.title ?? g.id)),
          to(MORE_GROUP, t("sidebar.more_pages")),
          to("", t("sidebar.pages_top")),
        ],
      }],
    });
  };
  const menus = useRef(new Map<string, (at: MenuAt) => void>());
  const pageMenu = (k: string) => {
    let open = menus.current.get(k);
    if (!open) {
      open = (at: MenuAt) => openPageMenu(k, at);
      menus.current.set(k, open);
    }
    return open;
  };
  const groupMenu = (g: PageSection<NavPage>) => (at: MenuAt) => setMenu({
    at,
    header: g.title,
    items: [
      { key: "rename", label: t("sidebar.rename_page_group"), icon: "pencil", onSelect: () => setNaming({ mode: "rename", id: g.id, title: g.title ?? "" }) },
      { key: "delete", label: t("sidebar.delete_group"), icon: "trash", danger: true, onSelect: () => removePageGroup(g.id) },
    ],
  });
  const row = (p: NavPage) => <NavRow key={p.k} {...p} reg={reg} hover={hover} active={activeKey === p.k} go={go} onMenu={pageMenu(p.k)} menuLabel={t("sidebar.page_actions", { name: p.label })} />;
  return (
    <div data-page-list className="mb-1 flex flex-col gap-px">
      {list.top.map(row)}
      {list.groups.map((g) => (
        <PageFold key={g.id} id={g.id} title={g.title ?? g.id} pages={g.pages} activeKey={activeKey} onMenu={groupMenu(g)}>{g.pages.map(row)}</PageFold>
      ))}
      {list.more.length > 0 && <PageFold id={MORE_GROUP} title={t("sidebar.more_pages")} pages={list.more} activeKey={activeKey}>{list.more.map(row)}</PageFold>}
      {notice}
      {menu && <Menu anchor={menu.at.anchor ?? null} point={menu.at.point} onClose={() => setMenu(null)} width={208} header={menu.header} headerAsWritten items={menu.items} />}
      {naming && (
        <PageGroupNameDialog
          open
          onClose={() => setNaming(null)}
          ids={list.ids}
          initial={naming.mode === "rename" ? naming.title : ""}
          rename={naming.mode === "rename" ? naming.id : undefined}
          page={naming.mode === "new" ? naming.page : undefined}
        />
      )}
    </div>
  );
});

/** A group's heading (chevron, title, the counts it hides while folded) and its pages, a step in as in Lark. */
function PageFold({ id, title, pages, activeKey, onMenu, children }: { id: string; title: string; pages: NavPage[]; activeKey: string; onMenu?: (at: MenuAt) => void; children: React.ReactNode }) {
  const [open, toggle] = usePageGroupOpen(id, pages.some((p) => p.k === activeKey));
  const waiting = open ? 0 : pages.reduce((n, p) => n + (typeof p.badge === "number" ? p.badge : 0), 0);
  const waitingLabel = pages.filter((p) => typeof p.badge === "number").map(pageLabel).join(t("sidebar.list_separator"));
  return (
    // the pages fold as every sidebar group does (Section: Collapse sidebarFold, the chevron on the same timing); the
    // 1 px between rows lives inside the fold, so a folded group leaves no gap under its heading
    <div data-page-group={id} className="flex flex-col">
      <button
        type="button"
        aria-expanded={open}
        onClick={toggle}
        {...(onMenu ? contextMenuProps((at) => onMenu(at)) : {})}
        className="flex min-w-0 items-center gap-2 rounded-[7px] px-2 sidebar-row text-left text-meta text-ink-2 hover:bg-hover hover:text-ink [@media(pointer:coarse)]:min-h-11"
      >
        <span aria-hidden className="flex size-4 shrink-0 items-center justify-center text-ink-3">
          <Icon name="chevron" size={11} stroke={2.2} className="transition-transform" style={{ ...sidebarFoldMotion(open), transform: open ? "none" : "rotate(-90deg)" }} />
        </span>
        <span className="min-w-0 flex-1 truncate font-medium">{title}</span>
        {waiting > 0 && <span title={waitingLabel} className="shrink-0 text-label font-semibold text-status-needs-ink tabular-nums"><span aria-hidden>{waiting}</span><span className="sr-only">{waitingLabel}</span></span>}
      </button>
      <Collapse open={open} sidebarFold>
        <div className="flex flex-col gap-px pt-px pl-3" inert={!open || undefined}>{children}</div>
      </Collapse>
    </div>
  );
}
