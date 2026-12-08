import "virtual:public-review-palette";
import "../src/ui/share-tokens.css";
import "./style.css";
import en from "../src/i18n/locales/en/public-review.json";
import zh from "../src/i18n/locales/zh-Hans/public-review.json";
import ja from "../src/i18n/locales/ja/public-review.json";
import { resolveInviteToken } from "./api";
import {
  applyQuoteHighlights,
  extractSelectionQuote,
  renderReviewMarkdown,
  type RenderedSection,
  type SelectionQuote,
} from "./markdown";
import { ReviewViewerController, threadsForSection, type ReviewViewerState } from "./viewer";

const primary = navigator.language.split("-")[0];
const lang = primary === "zh" ? "zh-Hans" : primary === "ja" ? "ja" : "en";
const strings = lang === "zh-Hans" ? zh : lang === "ja" ? ja : en;
type Key = `public-review.${keyof typeof en}`;
const t = (key: Key, vars?: Record<string, string | number>) => {
  let out = strings[key.slice("public-review.".length) as keyof typeof en];
  if (vars) {
    for (const [k, v] of Object.entries(vars)) {
      out = out.replace(`{${k}}`, String(v));
    }
  }
  return out;
};

document.documentElement.lang = lang;
const scheme = matchMedia("(prefers-color-scheme: dark)");
const applyScheme = () => document.documentElement.classList.toggle("dark", scheme.matches);
applyScheme();
scheme.addEventListener("change", applyScheme);

function el<K extends keyof HTMLElementTagNameMap>(tag: K, className?: string, text?: string): HTMLElementTagNameMap[K] {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (text !== undefined) node.textContent = text;
  return node;
}

const root = document.querySelector<HTMLElement>("#viewer");
const match = /^\/r\/([A-Za-z0-9_-]{22,128})$/.exec(location.pathname);
const token = match?.[1] ?? "";
if (token) {
  resolveInviteToken(token);
}

let cachedReviewId = "";
let cachedSections: RenderedSection[] = [];
let activeDocEl: HTMLElement | null = null;
let pendingSelection: SelectionQuote | null = null;

const controller = new ReviewViewerController(token, render);

const selectionBar = el("div", "review-selection-bar");
selectionBar.hidden = true;
const selectionBtn = el("button", "review-btn review-btn-primary", t("public-review.comment_selection"));
selectionBtn.type = "button";
selectionBtn.addEventListener("mousedown", (e) => {
  e.preventDefault();
});
selectionBtn.addEventListener("click", () => {
  if (!pendingSelection) return;
  const picked = pendingSelection;
  pendingSelection = null;
  selectionBar.hidden = true;
  window.getSelection()?.removeAllRanges();
  controller.setQuoteSelection(picked);
});
selectionBar.append(selectionBtn);
if (document.body) {
  document.body.append(selectionBar);
}

function hideSelectionBar() {
  pendingSelection = null;
  selectionBar.hidden = true;
}

function positionSelectionBar(range: Range) {
  selectionBar.hidden = false;
  const rect = typeof range.getBoundingClientRect === "function" ? range.getBoundingClientRect() : null;
  if (rect && (rect.width > 0 || rect.height > 0)) {
    const approxWidth = 180;
    const left = Math.max(12, Math.min(window.innerWidth - approxWidth - 12, rect.left + rect.width / 2 - approxWidth / 2));
    const top = rect.top > 56 ? rect.top - 44 : Math.min(window.innerHeight - 48, rect.bottom + 8);
    selectionBar.style.left = `${left}px`;
    selectionBar.style.top = `${top}px`;
    selectionBar.classList.remove("review-selection-bar-fallback");
  } else {
    selectionBar.style.left = "";
    selectionBar.style.top = "";
    selectionBar.classList.add("review-selection-bar-fallback");
  }
}

function syncSelectionBar() {
  if (!activeDocEl || controller.state.phase !== "ready" || controller.state.review?.locked) {
    hideSelectionBar();
    return;
  }
  const sel = window.getSelection();
  const quote = extractSelectionQuote(activeDocEl, sel);
  if (!quote || !sel || sel.rangeCount === 0) {
    hideSelectionBar();
    return;
  }
  pendingSelection = quote;
  positionSelectionBar(sel.getRangeAt(0));
}

document.addEventListener("selectionchange", () => {
  const sel = window.getSelection();
  if (!sel || sel.isCollapsed) {
    hideSelectionBar();
  }
});

function formatDate(iso: string): string {
  const d = new Date(iso);
  if (!Number.isFinite(d.getTime())) return iso;
  return new Intl.DateTimeFormat(lang, { dateStyle: "medium", timeStyle: "short" }).format(d);
}

function render(state: ReviewViewerState) {
  if (!root) return;
  const masthead = el("header", "review-masthead");
  masthead.append(el("div", "review-eyebrow", t("public-review.eyebrow")));

  if (state.phase === "ready" && state.review) {
    const rev = state.review;
    document.title = `${rev.title} · Persona`;
    masthead.append(el("h1", "review-title", rev.title), el("p", "review-intro", t("public-review.intro")));

    const metaRow = el("div", "review-meta-row");
    const meta = el("div", "review-meta");
    meta.append(el("span", "review-badge", t("public-review.frozen")));
    if (rev.locked) {
      meta.append(el("span", "review-badge review-badge-locked", t("public-review.locked_badge")));
    }
    meta.append(
      el("span", undefined, rev.expires_at ? t("public-review.expires", { date: formatDate(rev.expires_at) }) : t("public-review.no_expiry")),
    );

    const reviewerBar = el("div", "review-reviewer-bar");
    if (state.viewer.invited_as) {
      reviewerBar.append(
        el("span", "review-badge review-badge-invite", t("public-review.invited_as", { label: state.viewer.invited_as })),
      );
    }
    if (state.viewer.has_name) {
      reviewerBar.append(el("span", undefined, t("public-review.reviewer_label", { name: state.viewer.display_name })));
      const editBtn = el("button", "review-btn review-btn-quiet", t("public-review.edit_name"));
      editBtn.type = "button";
      editBtn.addEventListener("click", () => controller.openNicknameModal());
      reviewerBar.append(editBtn);
    } else {
      const setBtn = el("button", "review-btn", t("public-review.reviewer_unset"));
      setBtn.type = "button";
      setBtn.addEventListener("click", () => controller.openNicknameModal());
      reviewerBar.append(setBtn);
    }

    metaRow.append(meta, reviewerBar);
    masthead.append(metaRow);

    if (cachedReviewId !== rev.id) {
      cachedReviewId = rev.id;
      cachedSections = renderReviewMarkdown(rev.markdown, {
        token,
        assets: rev.assets ?? [],
        blockedImageText: (alt) => t("public-review.external_image_blocked", { alt: alt || t("public-review.external_image_unnamed") }),
      });
    }

    const activeSec = state.activeSection ? cachedSections.find((s) => s.sectionKey === state.activeSection) : undefined;
    const layout = el("div", `review-layout${activeSec ? " review-layout-open" : ""}`);
    const docCol = el("article", "review-doc");
    activeDocEl = docCol;
    if (rev.locked) {
      hideSelectionBar();
      docCol.append(el("div", "review-locked-banner", t("public-review.locked_banner")));
    } else {
      docCol.addEventListener("mouseup", syncSelectionBar);
      docCol.addEventListener("keyup", syncSelectionBar);
    }

    const counts = new Map<string, number>();
    const quotesBySection = new Map<string, ReviewViewerState["comments"]>();
    for (const c of state.comments) {
      counts.set(c.section_key, (counts.get(c.section_key) ?? 0) + 1);
      if (c.quote_text) {
        const list = quotesBySection.get(c.section_key) ?? [];
        list.push(c);
        quotesBySection.set(c.section_key, list);
      }
    }

    for (const sec of cachedSections) {
      const count = counts.get(sec.sectionKey) ?? 0;
      const isActive = state.activeSection === sec.sectionKey;
      const indentCls = sec.indentLevel ? ` review-block-indent-${Math.min(2, sec.indentLevel)}` : "";
      const row = el("div", `review-block${indentCls}${isActive ? " review-block-active" : ""}`);
      row.dataset.sectionKey = sec.sectionKey;

      const bodyWrap = el("div", "review-block-body");
      if (sec.element.tagName === "TABLE") {
        const tableWrap = el("div", "review-table-wrap");
        tableWrap.append(sec.element);
        bodyWrap.append(tableWrap);
      } else {
        bodyWrap.append(sec.element);
      }
      const sectionQuotes = quotesBySection.get(sec.sectionKey) ?? [];
      applyQuoteHighlights(
        bodyWrap,
        sectionQuotes.map((c) => ({
          commentId: c.id,
          quoteText: c.quote_text!,
          quoteStart: c.quote_start,
          quoteEnd: c.quote_end,
          active: state.activeHighlightCommentId === c.id,
        })),
        (commentId) => controller.selectQuoteComment(sec.sectionKey, commentId),
      );

      const anchorBtn = el("button", `review-anchor-btn${count > 0 ? " review-anchor-btn-has" : ""}`);
      anchorBtn.type = "button";
      anchorBtn.textContent = count > 0 ? String(count) : t("public-review.comment_anchor");
      anchorBtn.setAttribute("aria-label", `${t("public-review.comments_heading")}: ${sec.label}`);
      anchorBtn.addEventListener("click", () => {
        const opening = state.activeSection !== sec.sectionKey;
        controller.selectSection(sec.sectionKey);
        if (opening && typeof matchMedia === "function" && matchMedia("(max-width: 58rem)").matches) {
          queueMicrotask(() => {
            const panel = root.querySelector<HTMLElement>(".review-drawer");
            if (panel && typeof panel.scrollIntoView === "function") {
              panel.scrollIntoView({ block: "nearest", behavior: "smooth" });
            }
          });
        }
      });

      row.append(bodyWrap, anchorBtn);
      docCol.append(row);
    }

    const drawer = renderDrawer(state);
    layout.append(docCol, drawer);
    const nodes: HTMLElement[] = [masthead, layout, el("footer", "review-footer", t("public-review.footer_note"))];
    if (state.nicknamePrompt.open) nodes.push(renderNicknameModal(state));
    root.replaceChildren(...nodes);

    if (state.activeHighlightCommentId) {
      const targetCard = Array.from(root.querySelectorAll<HTMLElement>(".review-comment"))
        .find((node) => node.dataset.commentId === state.activeHighlightCommentId);
      if (targetCard && typeof targetCard.scrollIntoView === "function") {
        targetCard.scrollIntoView({ block: "nearest", behavior: "smooth" });
      }
    }
    return;
  }

  activeDocEl = null;
  hideSelectionBar();
  document.title = `${t("public-review.title")} · Persona`;
  masthead.append(el("h1", "review-title", t("public-review.title")));

  const box = el("section", "review-state review-drawer");
  if (state.phase === "passcode") {
    box.append(el("h2", "review-drawer-title", t("public-review.passcode_title")));
    box.append(el("p", "review-hint", t("public-review.passcode_help")));
    const form = el("form", "review-form");
    const input = el("input", "review-input");
    input.type = "password";
    input.placeholder = t("public-review.passcode_placeholder");
    input.autocomplete = "off";
    const submit = el("button", "review-btn review-btn-primary", t("public-review.unlock"));
    submit.type = "submit";
    submit.disabled = state.busy;
    form.addEventListener("submit", (e) => {
      e.preventDefault();
      void controller.unlock(input.value);
    });
    if (state.errorCode === "invalid_passcode" || state.errorCode === "rate_limited") {
      form.append(el("p", "review-error", t(`public-review.${state.errorCode}`)));
    }
    form.append(input, submit);
    box.append(form);
  } else {
    box.setAttribute("role", "status");
    const phaseKey = state.phase === "expired" || state.phase === "revoked" || state.phase === "error" || state.phase === "loading"
      ? state.phase
      : "unavailable";
    box.append(el("h2", "review-drawer-title", t(`public-review.${phaseKey}`)));
    if (phaseKey !== "loading") {
      box.append(el("p", "review-hint", t(`public-review.${phaseKey}_help`)));
    }
    if (phaseKey === "error") {
      const retry = el("button", "review-btn", t("public-review.retry"));
      retry.type = "button";
      retry.disabled = state.busy;
      retry.addEventListener("click", () => void controller.load());
      box.append(retry);
    }
  }

  root.replaceChildren(masthead, box, el("footer", "review-footer", t("public-review.footer_note")));
}

function renderDrawer(state: ReviewViewerState): HTMLElement {
  const activeKey = state.activeSection;
  const activeSec = cachedSections.find((s) => s.sectionKey === activeKey);
  if (!activeKey || !activeSec) {
    const bar = el("aside", "review-drawer review-drawer-idle");
    const summary = el("div", "review-drawer-idle-row");
    summary.append(
      el("span", "review-drawer-idle-title", t("public-review.comments_heading")),
      el("span", "review-badge", t("public-review.comments_count", { count: state.comments.length })),
      el("span", "review-hint", t("public-review.select_section_hint")),
    );
    bar.append(summary);
    return bar;
  }

  const aside = el("aside", "review-drawer");
  const head = el("div", "review-drawer-head");
  head.append(el("h2", "review-drawer-title", t("public-review.comments_heading")));
  const close = el("button", "review-btn review-btn-quiet", t("public-review.close_panel"));
  close.type = "button";
  close.addEventListener("click", () => controller.selectSection(null));
  head.append(close);
  aside.append(head);

  aside.append(el("p", "review-hint review-drawer-section-label", activeSec.label));

  const threads = threadsForSection(state.comments, activeKey);
  const list = el("div", "review-thread-list");
  if (!threads.length) {
    list.append(el("p", "review-hint", t("public-review.no_comments_section")));
  }
  for (const thread of threads) {
    list.append(renderCommentCard(thread.comment, false, state));
    for (const reply of thread.replies) {
      list.append(renderCommentCard(reply, true, state));
    }
    if (state.replyToId === thread.comment.id && !state.review?.locked) {
      list.append(renderCommentForm(activeKey, thread.comment.id, thread.comment.author_name, state));
    }
  }
  aside.append(list);

  if (!state.review?.locked) {
    aside.append(renderCommentForm(activeKey, null, null, state));
  }
  return aside;
}

function renderCommentCard(c: ReviewViewerState["comments"][number], isReply: boolean, state: ReviewViewerState): HTMLElement {
  const isHighlighted = state.activeHighlightCommentId === c.id;
  const card = el(
    "div",
    `review-comment${isReply ? " review-comment-reply" : ""}${isHighlighted ? " review-comment-highlighted" : ""}`,
  );
  card.dataset.commentId = c.id;
  const head = el("div", "review-comment-head");
  const authorWrap = el("span", "review-comment-author-wrap");
  authorWrap.append(el("span", "review-comment-author", c.author_name));
  if (c.author_role === "owner") {
    authorWrap.append(el("span", "review-badge review-badge-owner", t("public-review.owner_badge")));
  }
  if (c.invite_label) {
    authorWrap.append(el("span", "review-badge review-badge-invite", c.invite_label));
  }
  if (!isReply && c.resolution_status && c.resolution_status !== "open") {
    const resKey = `public-review.resolution_${c.resolution_status}` as Key;
    authorWrap.append(el("span", `review-badge review-badge-res-${c.resolution_status}`, t(resKey)));
  }
  if (c.is_mine) {
    authorWrap.append(el("span", "review-comment-mine", `(${t("public-review.mine")})`));
  }
  head.append(authorWrap, el("span", "review-comment-time", formatDate(c.created_at)));
  card.append(head);

  if (c.quote_text) {
    const quoteEl = el("blockquote", "review-comment-quote", c.quote_text);
    quoteEl.addEventListener("click", () => controller.selectQuoteComment(c.section_key, c.id));
    card.append(quoteEl);
  }

  card.append(el("div", "review-comment-body", c.body));
  if (!isReply && c.resolution_note) {
    card.append(el("div", "review-resolution-note", c.resolution_note));
  }
  if (!isReply && !state.review?.locked) {
    const actions = el("div", "review-comment-actions");
    const replyBtn = el("button", "review-btn review-btn-quiet", t("public-review.reply"));
    replyBtn.type = "button";
    replyBtn.addEventListener("click", () => controller.setReplyTo(state.replyToId === c.id ? null : c.id));
    actions.append(replyBtn);
    card.append(actions);
  }
  return card;
}

function renderCommentForm(
  sectionKey: string,
  parentId: string | null,
  replyAuthor: string | null,
  state: ReviewViewerState,
): HTMLElement {
  const form = el("form", "review-form");
  if (replyAuthor) {
    form.append(el("div", "review-hint", t("public-review.replying_to", { name: replyAuthor })));
  }
  if (!parentId && state.selectedQuote?.sectionKey === sectionKey) {
    const chip = el("div", "review-quote-chip");
    const chipHead = el("div", "review-quote-chip-head");
    chipHead.append(el("span", "review-quote-chip-label", t("public-review.selected_quote_label")));
    const removeBtn = el("button", "review-btn review-btn-quiet review-quote-chip-remove", t("public-review.remove_quote"));
    removeBtn.type = "button";
    removeBtn.addEventListener("click", () => controller.clearQuoteSelection());
    chipHead.append(removeBtn);
    chip.append(chipHead, el("blockquote", "review-quote-chip-text", state.selectedQuote.text));
    form.append(chip);
  }
  const textarea = el("textarea", "review-textarea");
  textarea.placeholder = t(parentId ? "public-review.reply_placeholder" : "public-review.comment_placeholder");
  textarea.maxLength = 4000;
  textarea.value = parentId ? state.draftReplyBody : state.draftCommentBody;
  textarea.addEventListener("input", () => {
    controller.setDraftBody(parentId, textarea.value);
  });
  const row = el("div", "review-meta");
  const btn = el("button", "review-btn review-btn-primary", t(parentId ? "public-review.submit" : "public-review.add_comment"));
  btn.type = "submit";
  btn.disabled = state.busy;
  row.append(btn);
  if (parentId) {
    const cancel = el("button", "review-btn review-btn-quiet", t("public-review.cancel"));
    cancel.type = "button";
    cancel.addEventListener("click", () => {
      controller.setReplyTo(null);
    });
    row.append(cancel);
  }
  form.addEventListener("submit", (e) => {
    e.preventDefault();
    void controller.submitComment(sectionKey, textarea.value, parentId).then((ok) => {
      if (ok) textarea.value = "";
    });
  });
  form.append(textarea, row);
  return form;
}

function renderNicknameModal(state: ReviewViewerState): HTMLElement {
  const backdrop = el("div", "review-modal-backdrop");
  const modal = el("div", "review-modal");
  modal.setAttribute("role", "dialog");
  modal.setAttribute("aria-modal", "true");
  modal.append(el("h2", undefined, t("public-review.nickname_title")), el("p", "review-hint", t("public-review.nickname_help")));
  const form = el("form", "review-form");
  const input = el("input", "review-input");
  input.type = "text";
  input.maxLength = 40;
  input.value = state.viewer.display_name;
  input.placeholder = t("public-review.nickname_placeholder");
  const row = el("div", "review-meta");
  const save = el("button", "review-btn review-btn-primary", t("public-review.save_name"));
  save.type = "submit";
  save.disabled = state.busy;
  const cancel = el("button", "review-btn", t("public-review.cancel"));
  cancel.type = "button";
  cancel.addEventListener("click", () => controller.closeNicknameModal());
  form.addEventListener("submit", (e) => {
    e.preventDefault();
    void controller.saveNickname(input.value);
  });
  row.append(save, cancel);
  form.append(input, row);
  modal.append(form);
  backdrop.append(modal);
  queueMicrotask(() => input.focus());
  return backdrop;
}

if (root) {
  if (token) {
    render(controller.state);
    void controller.load();
  } else {
    render({ ...controller.state, phase: "unavailable" });
  }
}
