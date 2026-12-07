import "virtual:public-share-palette";
import "../src/ui/share-tokens.css";
import "./style.css";
import { disconnectHighlighter } from "./highlight";
import { createTranslator, resolveLanguage } from "./i18n";
import { arrowUpIcon } from "./icons";
import { element, footerView, headerView, messageAnchorId, messageView, stateView } from "./render";
import type { PublicSharePage } from "./types";
import { Viewer, type ViewerState } from "./viewer";

const INITIAL_RENDER_BATCH = 24;
const RENDER_BATCH_SIZE = 24;
const TOP_BUTTON_SCROLL_THRESHOLD = 420;

const browserLanguages = navigator.languages?.length ? navigator.languages : [navigator.language];
const lang = resolveLanguage(browserLanguages);
const t = createTranslator(lang);
document.documentElement.lang = lang;

const scheme = matchMedia("(prefers-color-scheme: dark)");
const applyScheme = () => document.documentElement.classList.toggle("dark", scheme.matches);
applyScheme();
scheme.addEventListener("change", applyScheme);

document.title = `${t("public-share.title")} — ${t("public-share.brand")}`;

const root = document.querySelector<HTMLElement>("#viewer")!;
const openedWork = new Set<string>();

let lastPage: PublicSharePage | null | undefined;
let lastPhase = "";
let messagesHost: HTMLElement | null = null;
let sentinel: HTMLElement | null = null;
let moreButton: HTMLButtonElement | null = null;
let loadObserver: IntersectionObserver | null = null;
let currentMessages: PublicSharePage["messages"] = [];
let renderedCount = 0;

// Floating back-to-top control (hidden until reader scrolls past the first screen).
const backToTop = element("button", undefined, "share-top-btn");
backToTop.type = "button";
backToTop.setAttribute("aria-label", t("public-share.back_to_top"));
backToTop.title = t("public-share.back_to_top");
backToTop.append(arrowUpIcon());
backToTop.addEventListener("click", () => {
  const reduced = matchMedia("(prefers-reduced-motion: reduce)").matches;
  window.scrollTo({ top: 0, behavior: reduced ? "auto" : "smooth" });
});
document.body.append(backToTop);

function updateBackToTop(): void {
  backToTop.classList.toggle("is-visible", window.scrollY > TOP_BUTTON_SCROLL_THRESHOLD);
}
window.addEventListener("scroll", updateBackToTop, { passive: true });
updateBackToTop();

function teardownProgressiveObserver(): void {
  loadObserver?.disconnect();
  loadObserver = null;
}

function appendMessageBatch(targetCount: number): void {
  if (!messagesHost) return;
  const end = Math.min(currentMessages.length, targetCount);
  if (end <= renderedCount) return;

  const frag = document.createDocumentFragment();
  for (let i = renderedCount; i < end; i++) {
    const msg = currentMessages[i];
    frag.append(
      messageView(msg, t, {
        open: openedWork.has(msg.message_id),
        onToggleWork: (isOpen) => {
          if (isOpen) openedWork.add(msg.message_id);
          else openedWork.delete(msg.message_id);
        },
      }),
    );
  }
  if (sentinel && sentinel.parentElement === messagesHost) {
    messagesHost.insertBefore(frag, sentinel);
  } else {
    messagesHost.append(frag);
  }
  renderedCount = end;

  if (renderedCount >= currentMessages.length) {
    sentinel?.remove();
    teardownProgressiveObserver();
  }
}

function ensureProgressiveSentinel(): void {
  if (!messagesHost || renderedCount >= currentMessages.length) {
    sentinel?.remove();
    teardownProgressiveObserver();
    return;
  }
  if (!sentinel) {
    sentinel = element("div", undefined, "share-sentinel");
    sentinel.setAttribute("aria-hidden", "true");
  }
  if (sentinel.parentElement !== messagesHost) {
    messagesHost.append(sentinel);
  }
  if (typeof IntersectionObserver === "undefined") {
    appendMessageBatch(currentMessages.length);
    return;
  }
  if (!loadObserver) {
    loadObserver = new IntersectionObserver(
      (entries) => {
        if (entries.some((entry) => entry.isIntersecting)) {
          appendMessageBatch(renderedCount + RENDER_BATCH_SIZE);
        }
      },
      { rootMargin: "1200px 0px" },
    );
    loadObserver.observe(sentinel);
  }
}

function revealHashTarget(scroll = true): void {
  const hash = location.hash.slice(1);
  if (!hash || !currentMessages.length) return;
  const index = currentMessages.findIndex((m) => messageAnchorId(m.message_id) === hash);
  if (index < 0) return;
  if (index >= renderedCount) {
    appendMessageBatch(index + 4);
    ensureProgressiveSentinel();
  }
  if (scroll) {
    const target = document.getElementById(hash);
    if (target) {
      target.scrollIntoView({ behavior: "auto", block: "start" });
      target.classList.add("is-targeted");
      setTimeout(() => target.classList.remove("is-targeted"), 1800);
    }
  }
}
window.addEventListener("hashchange", () => revealHashTarget(true));

function syncMoreButton(page: PublicSharePage, busy: boolean): void {
  if (!messagesHost) return;
  if (page.next_cursor) {
    if (!moreButton) {
      moreButton = element("button", t("public-share.more"), "share-button share-more-btn");
      moreButton.type = "button";
      moreButton.addEventListener("click", () => viewer.more());
    }
    moreButton.disabled = busy;
    if (moreButton.parentElement !== messagesHost.parentElement) {
      messagesHost.after(moreButton);
    }
  } else {
    moreButton?.remove();
    moreButton = null;
  }
}

function render(state: ViewerState): void {
  // Busy-only updates keep existing DOM and open disclosures untouched.
  if (state.page === lastPage && state.phase === lastPhase) {
    if (moreButton) moreButton.disabled = state.busy;
    root.querySelectorAll<HTMLButtonElement>(".share-state button").forEach((b) => {
      b.disabled = state.busy;
    });
    return;
  }

  // Incremental append when Load more extends the same revision/content_version.
  if (
    state.phase === "ready" &&
    lastPhase === "ready" &&
    state.page &&
    lastPage &&
    state.page.revision === lastPage.revision &&
    state.page.content_version === lastPage.content_version &&
    state.page.messages.length >= lastPage.messages.length &&
    messagesHost
  ) {
    lastPage = state.page;
    currentMessages = state.page.messages;
    const prevHeader = root.querySelector(".share-header");
    if (prevHeader) prevHeader.replaceWith(headerView(state.page, lang, t));
    if (renderedCount < currentMessages.length) {
      appendMessageBatch(Math.max(renderedCount + RENDER_BATCH_SIZE, INITIAL_RENDER_BATCH));
      ensureProgressiveSentinel();
    }
    syncMoreButton(state.page, state.busy);
    return;
  }

  const sameVersion =
    state.phase === "ready" &&
    lastPhase === "ready" &&
    state.page &&
    lastPage &&
    state.page.revision === lastPage.revision &&
    state.page.content_version === lastPage.content_version;
  if (!sameVersion) {
    openedWork.clear();
  }

  lastPage = state.page;
  lastPhase = state.phase;
  teardownProgressiveObserver();
  disconnectHighlighter();
  sentinel = null;
  moreButton = null;
  messagesHost = null;
  currentMessages = [];
  renderedCount = 0;

  if (state.page && state.phase === "ready") {
    const title = state.page.title?.trim() || t("public-share.title");
    document.title = `${title} — ${t("public-share.brand")}`;

    const header = headerView(state.page, lang, t);
    const content = element("section", undefined, "share-thread");
    content.setAttribute("aria-label", title);
    content.classList.toggle("is-long", state.page.messages.length > 40);
    messagesHost = content;
    currentMessages = state.page.messages;

    const nodes: HTMLElement[] = [header, content];
    if (!currentMessages.length) {
      content.append(element("p", t("public-share.empty"), "share-empty"));
    } else {
      const hash = location.hash.slice(1);
      const hashIdx = hash ? currentMessages.findIndex((m) => messageAnchorId(m.message_id) === hash) : -1;
      const initialTarget = hashIdx >= 0 ? Math.max(INITIAL_RENDER_BATCH, hashIdx + 4) : INITIAL_RENDER_BATCH;
      appendMessageBatch(initialTarget);
      ensureProgressiveSentinel();
    }

    const footer = footerView(state.page, lang, t);
    nodes.push(footer);
    root.replaceChildren(...nodes);
    syncMoreButton(state.page, state.busy);
    revealHashTarget(true);
    updateBackToTop();
    return;
  }

  document.title = `${t("public-share.title")} — ${t("public-share.brand")}`;
  const phase = state.phase === "unavailable" ? "unavailable" : state.phase === "error" ? "error" : "loading";
  const box = stateView(phase, t, state.busy, phase === "error" ? () => viewer.retry() : undefined);
  const footer = footerView(null, lang, t);
  root.replaceChildren(box, footer);
  updateBackToTop();
}

const match = /^\/share\/([A-Za-z0-9_-]{64})$/.exec(location.pathname);
const viewer = new Viewer(match?.[1] ?? "", render);
if (match) {
  render(viewer.state);
  viewer.visibility(document.hidden);
  viewer.start();
} else {
  render({ phase: "unavailable", page: null, busy: false });
}

document.addEventListener("visibilitychange", () => viewer.visibility(document.hidden));
window.addEventListener("pagehide", () => viewer.visibility(true));
window.addEventListener("pageshow", () => viewer.visibility(document.hidden));
