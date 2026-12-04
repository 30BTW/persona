// Settings as one long page (the owner, 2026-12-02, after a reference console's settings): every category of the
// sidebar's groups in its order, one section each (its icon, name and what it holds, then its page's content as it
// was), the sidebar's categories a table of contents that follows the scroll, and on a wide screen the setting under
// the pointer or the focus explained on the right. A section's content mounts as it comes within reach of the view
// (each reads what it shows from the hub then, not all at once), and stays. Item pages (a channel, an extension, an
// integration's page) and the phone keep Settings' own pages (Settings.tsx decides).
import { useEffect, useImperativeHandle, useLayoutEffect, useRef, useState, type ReactNode, type Ref, type RefObject } from "react";
import { t } from "../../i18n";
import { Icon } from "../../ui/icons";
import { peekReturn } from "../../lib/router";
import { scrollBehavior } from "../../ui/stream/motion";
import { tabInfo, type Tab } from "./nav";
import { HintsInPanel } from "./SettingsParts";
import { ChaptersWatched, TOC_MIN_CHAPTERS } from "./SettingsToc";
import { setSpied, useSpiedSection, type SpiedChapter } from "./spied-section";

/** A group of the sidebar (the current assistant's, this device's, the hub's, Labs) and its categories, in order. */
export type OverviewGroup = { key: string; title: ReactNode; tabs: Tab[] };
export type OverviewApi = {
  /** Brings a category's section to the top (mounting it first), then runs `then` once it is there (a search result's
   *  row to light up in it). */
  go: (k: Tab, then?: () => void) => void;
  /** Brings a chapter of the section being read to the top (the sidebar lists them under its category). */
  chapter: (id: string) => void;
};

/** Where a section counts as the one being read: this far below the scroller's top. */
const READING_LINE = 96;
/** A section mounts this far before it scrolls into view. */
const MOUNT_AHEAD = "1200px 0px";
/** The content column and the explanation beside it need this much of the scroller (a laptop's 1440 has it). */
const WIDE_FROM = 900;
const PANEL_WIDTH = 272;

type Detail = { section: Tab; group?: string; footer?: string; label?: string; hint?: string };

/** A section's chapters, and the one at the reading line (the first while none has reached it). */
function chaptersOf(section: HTMLElement | undefined, line: number): { chapters: SpiedChapter[]; chapter: string | null } {
  const els = section ? [...section.querySelectorAll<HTMLElement>("[data-settings-chapter]")] : [];
  if (els.length < TOC_MIN_CHAPTERS) return { chapters: [], chapter: null };
  let chapter = els[0].dataset.settingsChapter ?? null;
  for (const el of els) if (el.getBoundingClientRect().top <= line) chapter = el.dataset.settingsChapter ?? chapter;
  return { chapters: els.map((el) => ({ id: el.dataset.settingsChapter ?? "", title: el.dataset.settingsChapterTitle ?? "" })), chapter };
}

const text = (el: Element | null | undefined) => (el?.textContent ?? "").replace(/\s+/g, " ").trim() || undefined;

/** What the panel says for the element under the pointer or the focus: its row, its group, its section. */
function detailOf(el: Element): Detail | null {
  const section = el.closest<HTMLElement>("[data-settings-section]");
  if (!section) return null;
  const group = el.closest("[data-group]");
  const row = el.closest("[data-row]");
  return {
    section: section.dataset.settingsSection as Tab,
    group: text(group?.querySelector(":scope > div > [data-group-title]")),
    footer: text(group?.querySelector(":scope > [data-group-footer]")),
    label: text(row?.querySelector("[data-row-label]")),
    hint: text(row?.querySelector("[data-row-hint]")),
  };
}

type JumpState = { el: HTMLElement; cap: number; settled: boolean; scrollTop: number; scrollHeight: number };

function sectionOffset(el: HTMLElement, box: HTMLElement): number {
  return el.getBoundingClientRect().top - box.getBoundingClientRect().top - (parseFloat(getComputedStyle(el).scrollMarginTop) || 0);
}

function sectionAligned(off: number, box: HTMLElement): boolean {
  const atEnd = box.scrollTop + box.clientHeight >= box.scrollHeight - 2;
  return Math.abs(off) <= 2 || (off > 0 && atEnd);
}

export function SettingsOverview({ api, scrollerRef, groups, target, activeAnchor, render, onSpy }: {
  api: Ref<OverviewApi>;
  scrollerRef: RefObject<HTMLDivElement | null>;
  groups: OverviewGroup[];
  /** The category the address names: its section is mounted and brought to the top when the page opens. */
  target: Tab;
  /** Active search or #hash anchor from Settings: releases any section-top jump settle so the anchor keeps its spot. */
  activeAnchor?: string | null;
  render: (k: Tab) => ReactNode;
  /** The section being read changed (the scroll, or a jump). */
  onSpy: (k: Tab) => void;
}) {
  const order = groups.flatMap((g) => g.tabs);
  const [mounted, setMounted] = useState<ReadonlySet<Tab>>(() => new Set([target]));
  const sections = useRef(new Map<Tab, HTMLElement>());
  const spied = useRef<Tab>(target);
  const hold = useRef({ until: 0, cap: 0 });
  const content = useRef<HTMLDivElement>(null);
  const line = () => (scrollerRef.current?.getBoundingClientRect().top ?? 0) + READING_LINE;
  // the scroller names the section being read, as it named the page it showed (an attribute: no new draw of Settings)
  const name = (k: Tab) => scrollerRef.current?.setAttribute("aria-label", tabInfo(k).label);
  const publish = (k: Tab) => setSpied({ section: k, ...chaptersOf(sections.current.get(k), line()) });
  const spy = useRef<(k: Tab) => void>(() => {});
  spy.current = (k: Tab) => {
    publish(k);
    name(k);
    onSpy(k);
  };
  useEffect(() => {
    name(spied.current);
    return () => setSpied(null);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);
  const [wide, setWide] = useState(false);
  const panel = useRef<PanelApi>(null);
  const after = useRef<{ k: Tab; then?: () => void } | null>(null);

  const mount = (k: Tab) => setMounted((m) => (m.has(k) ? m : new Set([...m, k])));
  // A jump's place: the sections it passes are drawn as it goes and grow, which moves the place down. Once the scroll
  // rests (and again as the content grows) it is put back at the top, until the reader scrolls, an anchor takes over,
  // or a few seconds pass.
  const jump = useRef<JumpState | null>(null);
  const restTimer = useRef(0);
  const lastScroll = useRef(0);
  const releaseJump = () => {
    hold.current = { until: 0, cap: 0 };
    jump.current = null;
    clearTimeout(restTimer.current);
    restTimer.current = 0;
  };
  const settleJump = () => {
    const j = jump.current;
    const box = scrollerRef.current;
    if (!j || !box) return;
    if (performance.now() > j.cap || !j.el.isConnected) {
      jump.current = null;
      return;
    }
    const off = sectionOffset(j.el, box);
    if (!sectionAligned(off, box)) j.el.scrollIntoView?.({ block: "start" });
    j.settled = true;
    j.scrollTop = box.scrollTop;
    j.scrollHeight = box.scrollHeight;
  };
  const jumpTo = (el: HTMLElement, smooth: boolean, settle = true) => {
    const now = performance.now();
    // the sidebar names the section asked for while the scroll runs; a short last section never reaches the line
    hold.current = { until: now + 400, cap: now + 3000 };
    clearTimeout(restTimer.current);
    restTimer.current = 0;
    // Every scripted smooth scroll goes through scrollBehavior() so reduced-motion users get "auto"
    // (the scroll-motion guard owns the only smooth literal; #21450).
    const behavior = smooth ? scrollBehavior() : "auto";
    el.scrollIntoView?.({ block: "start", behavior });
    const box = scrollerRef.current;
    if (!settle || !box) {
      jump.current = null;
      return;
    }
    const settled = behavior === "auto" || sectionAligned(sectionOffset(el, box), box);
    jump.current = { el, cap: now + 3000, settled, scrollTop: box.scrollTop, scrollHeight: box.scrollHeight };
  };
  const reached = (k: Tab, smooth: boolean, settle = true) => {
    const el = sections.current.get(k);
    if (!el) return;
    spied.current = k;
    spy.current(k);
    jumpTo(el, smooth, settle);
  };
  useImperativeHandle(api, () => ({
    chapter(id) {
      const el = [...(sections.current.get(spied.current)?.querySelectorAll<HTMLElement>("[data-settings-chapter]") ?? [])].find((c) => c.dataset.settingsChapter === id);
      if (!el) return;
      setSpied({ chapter: id });
      jumpTo(el, true);
    },
    go(k, then) {
      after.current = { k, then };
      if (mounted.has(k)) {
        reached(k, !then, !then);
        after.current = null;
        then?.();
      } else mount(k);
    },
  }));
  // a section asked for before it was mounted: there once its content is
  useLayoutEffect(() => {
    const next = after.current;
    if (!next || !mounted.has(next.k)) return;
    after.current = null;
    reached(next.k, !next.then, !next.then);
    next.then?.();
  });
  // An active search or #hash anchor owns scrolling inside its section: yield any pending section-top settle.
  useLayoutEffect(() => {
    if (!activeAnchor) return;
    releaseJump();
  }, [activeAnchor]);
  // the page opens on the category its address names
  useLayoutEffect(() => {
    publish(target);
    name(target);
    // the first section is the top (the scroller may still be where an item's page left it); Back / Forward lands where
    // the reader was instead (Settings' scroll memory, after this), so nothing holds the section's top then
    const box = scrollerRef.current;
    if (target !== order[0]) reached(target, false, !peekReturn() && !activeAnchor);
    else if (box?.scrollTop) box.scrollTop = 0;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);
  // and goes to another one an address names later (not the one the scroll itself named)
  const seenTarget = useRef(target);
  useLayoutEffect(() => {
    if (seenTarget.current === target) return;
    seenTarget.current = target;
    // (not a section the scroll named, nor one already on its way)
    if (target === spied.current || after.current?.k === target) return;
    after.current = { k: target };
    if (mounted.has(target)) {
      after.current = null;
      reached(target, true);
    } else mount(target);
  });
  // sections mount as they come within reach (where nothing watches, as in tests, the ones asked for alone)
  useEffect(() => {
    const root = scrollerRef.current;
    if (typeof IntersectionObserver === "undefined") return;
    const io = new IntersectionObserver((entries) => {
      for (const e of entries) if (e.isIntersecting) mount((e.target as HTMLElement).dataset.settingsSection as Tab);
    }, { root, rootMargin: MOUNT_AHEAD });
    for (const el of sections.current.values()) io.observe(el);
    return () => io.disconnect();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [order.join(",")]);
  // the section being read: the last whose top is above the reading line (the last one at the very end)
  useEffect(() => {
    const box = scrollerRef.current;
    if (!box) return;
    let frame = 0;
    const measure = () => {
      frame = 0;
      const now = performance.now();
      if (now < hold.current.until && now < hold.current.cap) return;
      // A host without layout (jsdom tests, or a detached/hidden scroller) has
      // clientHeight 0 and all section rects at 0: the end-of-scroll rule
      // (scrollTop + 0 >= scrollHeight - 2) is then always true and the spy
      // would name the last section (labs) and rewrite the deep-link URL.
      // Explicit navigation still names its section through reached()/publish.
      if (box.clientHeight === 0) return;
      const at = line();
      let k = order[0];
      for (const key of order) {
        const el = sections.current.get(key);
        if (el && el.getBoundingClientRect().top <= at) k = key;
      }
      if (box.scrollTop + box.clientHeight >= box.scrollHeight - 2) k = order[order.length - 1];
      if (k && k !== spied.current) {
        spied.current = k;
        spy.current(k);
      } else publish(spied.current);
    };
    let settle = 0;
    const onScroll = () => {
      const now = performance.now();
      lastScroll.current = now;
      const j = jump.current;
      if (j) {
        if (j.settled) {
          const off = sectionOffset(j.el, box);
          if (box.scrollHeight === j.scrollHeight) {
            // Once settled, a scroll away at unchanged height comes from outside this jump (scrollbar drag, find,
            // focus or a scripted scrollIntoView): release instead of pulling back to the section top.
            if (Math.abs(box.scrollTop - j.scrollTop) > 2 && !sectionAligned(off, box)) {
              releaseJump();
            } else {
              j.scrollTop = box.scrollTop;
            }
          } else {
            j.scrollHeight = box.scrollHeight;
            j.scrollTop = box.scrollTop;
            clearTimeout(restTimer.current);
            restTimer.current = window.setTimeout(settleJump, 160);
          }
        } else {
          clearTimeout(restTimer.current);
          restTimer.current = window.setTimeout(settleJump, 160);
        }
      }
      // a jump's own scroll keeps its hold a little longer, and the section is read again once it ends
      if (now < hold.current.until) {
        hold.current.until = Math.min(hold.current.cap, now + 200);
        clearTimeout(settle);
        settle = window.setTimeout(() => (frame ||= requestAnimationFrame(measure)), hold.current.until - now + 30);
      }
      if (!frame) frame = requestAnimationFrame(measure);
    };
    // the reader's own scroll (a wheel, a finger, a key, the scroll bar) ends a jump's hold at once
    const release = () => releaseJump();
    const grown = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(() => {
      if (jump.current && performance.now() - lastScroll.current > 160) settleJump();
    });
    if (content.current) grown?.observe(content.current);
    box.addEventListener("scroll", onScroll, { passive: true });
    for (const e of ["wheel", "touchstart", "keydown", "pointerdown"] as const) box.addEventListener(e, release, { passive: true });
    return () => {
      box.removeEventListener("scroll", onScroll);
      for (const e of ["wheel", "touchstart", "keydown", "pointerdown"] as const) box.removeEventListener(e, release);
      cancelAnimationFrame(frame);
      clearTimeout(settle);
      clearTimeout(restTimer.current);
      restTimer.current = 0;
      grown?.disconnect();
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [order.join(",")]);
  // the explanation beside the content, where there is room for both (after the commit: the scroller's ref is the
  // parent's, set after this component's layout effects)
  useEffect(() => {
    const box = scrollerRef.current;
    if (!box) return;
    const measure = () => setWide(box.clientWidth >= WIDE_FROM);
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(measure);
    ro.observe(box);
    return () => ro.disconnect();
  }, [scrollerRef]);

  const point = (el: EventTarget | null) => {
    if (el instanceof Element) panel.current?.point(el);
  };

  return (
    <div className="mx-auto flex justify-center gap-6 px-5 py-6 sm:px-8">
      <div ref={content} className="min-w-0 flex-1" style={{ maxWidth: 760 }} onPointerOver={(e) => point(e.target)} onFocus={(e) => point(e.target)}>
        <HintsInPanel.Provider value={wide}>
          {/* a section's chapters arrive with its content (a page that reads the hub first): listed once drawn */}
          <ChaptersWatched onChange={() => publish(spied.current)}>
            {groups.map((g) => (
              <div key={g.key} data-settings-overview-group={g.key}>
                <div className="mt-2 px-1 text-label font-medium text-ink-3">{g.title}</div>
                {g.tabs.map((k) => {
                  const i = tabInfo(k);
                  return (
                    <section
                      key={k}
                      ref={(el) => {
                        if (el) sections.current.set(k, el);
                        else sections.current.delete(k);
                      }}
                      data-settings-section={k}
                      aria-label={i.label}
                      // its top a little above its title: a jump leaves the group title before it out of view
                      className="pt-4 pb-6"
                    >
                      <div className="mb-3 flex items-center gap-2.5 px-1">
                        <span className="flex size-7 shrink-0 items-center justify-center rounded-control bg-inset text-ink-2 shadow-hairline"><Icon name={i.icon} size={15} /></span>
                        <div className="min-w-0">
                          <h2 className="text-card-title font-semibold text-ink">{i.label}</h2>
                          {i.hint && <p className="truncate text-submeta text-ink-3">{i.hint}</p>}
                        </div>
                      </div>
                      {mounted.has(k) ? render(k) : <div aria-hidden className="rounded-card bg-surface shadow-card" style={{ minHeight: 320 }} />}
                    </section>
                  );
                })}
              </div>
            ))}
          </ChaptersWatched>
        </HintsInPanel.Provider>
      </div>
      {wide && <DetailPanel api={panel} first={target} />}
    </div>
  );
}

type PanelApi = { point: (el: Element) => void };

/** The explanation beside the content: the row under the pointer or the focus, else the section being read. A component
 *  of its own, so a hover draws it alone and not every section of the page. */
function DetailPanel({ api, first }: { api: Ref<PanelApi>; first: Tab }) {
  const section = useSpiedSection() ?? first;
  const [detail, setDetail] = useState<Detail | null>(null);
  useImperativeHandle(api, () => ({
    point(el) {
      const next = detailOf(el);
      if (next) setDetail((d) => (d && d.section === next.section && d.group === next.group && d.label === next.label && d.hint === next.hint ? d : next));
    },
  }), []);
  // a row of another section than the one being read (left behind by the scroll) gives way to the section
  const shown: Detail = detail?.section === section ? detail : { section };
  const info = tabInfo(shown.section);
  return (
    // what the rows already say in full to a screen reader, at a glance for the eye: hidden from the former
    <aside data-settings-detail aria-hidden className="sticky top-6 shrink-0 self-start" style={{ width: PANEL_WIDTH }}>
      <div className="rounded-card bg-surface p-4 shadow-card">
        <div className="flex items-center gap-1.5 text-label text-ink-3">
          <Icon name={info.icon} size={12} className="shrink-0" />
          <span className="min-w-0 truncate">{[info.label, shown.group].filter(Boolean).join(" · ")}</span>
        </div>
        <h3 className="mt-1.5 text-card-title font-semibold text-ink">{shown.label ?? shown.group ?? info.label}</h3>
        {shown.hint ? <p className="mt-2 text-meta leading-relaxed text-ink-2">{shown.hint}</p>
          : !shown.label && <p className="mt-2 text-meta leading-relaxed text-ink-2">{info.hint}</p>}
        {shown.footer && <p className="mt-3 text-submeta leading-relaxed text-ink-3">{shown.footer}</p>}
        {!shown.label && <p className="mt-3 text-submeta leading-relaxed text-ink-3">{t("settings-toc.detail_empty")}</p>}
      </div>
    </aside>
  );
}
