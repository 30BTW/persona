// Persona selection button & comment popover content script.
// Isolated inside Shadow DOM so host page styles never affect Persona UI and vice versa.

(() => {
  if (globalThis.__personaSelectionExtLoaded) return;
  globalThis.__personaSelectionExtLoaded = true;

  const HOST_ID = "persona-selection-ext-host";
  const BUTTON_WIDTH = 128;
  const BUTTON_HEIGHT = 34;
  const POPOVER_WIDTH = 344;
  const POPOVER_EST_HEIGHT = 276;
  const VIEWPORT_MARGIN = 12;

  // Built-in English fallback so the Shadow DOM never renders raw i18n keys when
  // chrome.i18n is unavailable or the extension context was invalidated by a reload
  // while the page stayed open (the Mac/Dia "popoverTitle / popoverCancel" report).
  const I18N_FALLBACK_EN = {
    selectionButtonLabel: "Ask Persona",
    popoverTitle: "Send to Persona",
    popoverClose: "Close",
    popoverPlaceholder: "Write a comment or question…",
    popoverHintShortcut: "Ctrl/⌘ + Enter to send",
    popoverCancel: "Cancel",
    popoverSend: "Send",
    popoverSending: "Sending…",
    popoverRetry: "Retry",
    popoverSentToast: "Sent to Persona",
    toastSiteDisabled: "Persona is off on this site",
    popoverDisableSite: "Turn off Persona on this site",
    errorSendFailed: "Couldn't send: $1",
    errorContextInvalidated: "Persona extension was updated — refresh this page, then try again.",
  };

  function msg(key, substitutions) {
    try {
      const value = chrome.i18n.getMessage(key, substitutions);
      if (value) return value;
    } catch {
      // chrome.i18n unavailable / extension context invalidated: use English copy below.
    }
    const fallback = I18N_FALLBACK_EN[key] ?? key;
    if (substitutions !== undefined && substitutions !== null) {
      const values = Array.isArray(substitutions) ? substitutions : [substitutions];
      return fallback.replace(/\$1/g, String(values[0] ?? ""));
    }
    return fallback;
  }

  // After an extension reload an old tab's messaging context is dead; recovery is
  // to refresh that page. Detected without throwing via chrome.runtime.id.
  function contextInvalidated() {
    try {
      return !chrome.runtime || !chrome.runtime.id;
    } catch {
      return true;
    }
  }

  function clampPosition(rect, panelWidth, panelHeight, gap = 8) {
    const vw = window.innerWidth || 1024;
    const vh = window.innerHeight || 768;
    const safeLeft = Number.isFinite(rect?.left) ? rect.left : VIEWPORT_MARGIN;
    const safeTop = Number.isFinite(rect?.top) ? rect.top : VIEWPORT_MARGIN;
    const safeBottom = Number.isFinite(rect?.bottom) ? rect.bottom : safeTop;
    const safeWidth = Number.isFinite(rect?.width) ? rect.width : 0;

    let left = safeLeft + safeWidth / 2 - panelWidth / 2;
    const maxLeft = Math.max(VIEWPORT_MARGIN, vw - panelWidth - VIEWPORT_MARGIN);
    left = Math.min(Math.max(left, VIEWPORT_MARGIN), maxLeft);

    let top = safeBottom + gap;
    if (top + panelHeight + VIEWPORT_MARGIN > vh) {
      const above = safeTop - panelHeight - gap;
      top = above >= VIEWPORT_MARGIN ? above : Math.max(VIEWPORT_MARGIN, vh - panelHeight - VIEWPORT_MARGIN);
    }
    return { left: Math.round(left), top: Math.round(top) };
  }

  function selectionPreview(raw, maxChars = 240) {
    const normalized = String(raw || "").replace(/\s+/g, " ").trim();
    const chars = [...normalized];
    return chars.length <= maxChars ? normalized : `${chars.slice(0, maxChars).join("")}…`;
  }

  function isEditableTarget(node) {
    if (!node) return false;
    const el = node.nodeType === Node.ELEMENT_NODE ? node : node.parentElement;
    if (!el || typeof el.closest !== "function") return false;
    return Boolean(el.closest('input, textarea, select, [contenteditable=""], [contenteditable="true"], [contenteditable="plaintext-only"]'));
  }

  function makeAttemptId() {
    if (globalThis.crypto && typeof globalThis.crypto.randomUUID === "function") {
      return `bext-${globalThis.crypto.randomUUID()}`;
    }
    return `bext-${Date.now()}-${Math.random().toString(16).slice(2, 10)}`;
  }

  const STYLE_TEXT = `
    :host {
      all: initial;
      --p-bg: #ffffff;
      --p-surface-2: #f5f5f7;
      --p-ink: #111827;
      --p-ink-2: #52525b;
      --p-line: rgba(17, 24, 39, 0.12);
      --p-line-strong: rgba(17, 24, 39, 0.24);
      --p-accent: #18181b;
      --p-accent-ink: #ffffff;
      --p-accent-hover: #27272a;
      --p-quote-bar: #3b82f6;
      --p-danger-bg: #fef2f2;
      --p-danger-ink: #b91c1c;
      --p-danger-line: rgba(185, 28, 28, 0.22);
      --p-ok-bg: #18181b;
      --p-ok-ink: #ffffff;
      --p-ok-dot: #22c55e;
      --p-shadow: 0 10px 30px rgba(0, 0, 0, 0.14), 0 2px 8px rgba(0, 0, 0, 0.08);
      --p-shadow-sm: 0 4px 14px rgba(0, 0, 0, 0.14), 0 1px 3px rgba(0, 0, 0, 0.08);
      font-family: -apple-system, BlinkMacSystemFont, "SF Pro Text", "Segoe UI", system-ui, sans-serif;
      font-size: 13px;
      line-height: 1.45;
      color: var(--p-ink);
    }

    @media (prefers-color-scheme: dark) {
      :host {
        --p-bg: #1c1c1e;
        --p-surface-2: #2c2c2e;
        --p-ink: #f4f4f5;
        --p-ink-2: #a1a1aa;
        --p-line: rgba(255, 255, 255, 0.13);
        --p-line-strong: rgba(255, 255, 255, 0.28);
        --p-accent: #f4f4f5;
        --p-accent-ink: #111827;
        --p-accent-hover: #e4e4e7;
        --p-quote-bar: #60a5fa;
        --p-danger-bg: rgba(239, 68, 68, 0.16);
        --p-danger-ink: #fca5a5;
        --p-danger-line: rgba(248, 113, 113, 0.34);
        --p-ok-bg: #27272a;
        --p-ok-ink: #f4f4f5;
        --p-ok-dot: #4ade80;
        --p-shadow: 0 14px 36px rgba(0, 0, 0, 0.52), 0 2px 8px rgba(0, 0, 0, 0.36);
        --p-shadow-sm: 0 6px 18px rgba(0, 0, 0, 0.45), 0 1px 4px rgba(0, 0, 0, 0.3);
      }
    }

    *, *::before, *::after {
      box-sizing: border-box;
    }

    .floating-btn {
      position: fixed;
      z-index: 2147483647;
      display: inline-flex;
      align-items: center;
      gap: 6px;
      height: 34px;
      padding: 0 12px 0 10px;
      border-radius: 999px;
      border: 1px solid var(--p-line);
      background: var(--p-bg);
      color: var(--p-ink);
      font: 500 13px/1 -apple-system, BlinkMacSystemFont, "SF Pro Text", "Segoe UI", system-ui, sans-serif;
      white-space: nowrap;
      cursor: pointer;
      box-shadow: var(--p-shadow-sm);
      transition: transform 0.12s ease, background 0.12s ease;
    }

    .floating-btn:hover {
      background: var(--p-surface-2);
      transform: translateY(-1px);
    }

    .floating-btn:focus-visible {
      outline: 2px solid var(--p-quote-bar);
      outline-offset: 2px;
    }

    .floating-btn[hidden], .popover[hidden], .toast[hidden], .error-box[hidden] {
      display: none !important;
    }

    .popover {
      position: fixed;
      z-index: 2147483647;
      width: min(344px, calc(100vw - 24px));
      border-radius: 14px;
      border: 1px solid var(--p-line);
      background: var(--p-bg);
      color: var(--p-ink);
      box-shadow: var(--p-shadow);
      overflow: hidden;
    }

    .popover-header {
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 8px;
      padding: 10px 12px 8px;
      border-bottom: 1px solid var(--p-line);
    }

    .brand {
      display: inline-flex;
      align-items: center;
      gap: 7px;
      font-weight: 600;
      font-size: 13px;
      color: var(--p-ink);
      min-width: 0;
    }

    .header-actions {
      display: inline-flex;
      align-items: center;
      gap: 2px;
      flex-shrink: 0;
    }

    .site-disable-btn {
      display: inline-flex;
      align-items: center;
      justify-content: center;
      min-width: 26px;
      height: 26px;
      padding: 0 6px;
      border: 0;
      border-radius: 8px;
      background: transparent;
      color: var(--p-ink-2);
      cursor: pointer;
      font-size: 14px;
      line-height: 1;
    }

    .pick-element-btn:hover {
      background: var(--p-surface-2);
      color: var(--p-accent, #2563eb);
    }

    .site-disable-btn:hover:not(:disabled) {
      background: var(--p-surface-2);
      color: var(--p-danger-ink);
    }

    .site-disable-btn:disabled {
      opacity: 0.5;
      cursor: default;
    }

    .close-btn {
      display: inline-flex;
      align-items: center;
      justify-content: center;
      width: 26px;
      height: 26px;
      border: 0;
      border-radius: 8px;
      background: transparent;
      color: var(--p-ink-2);
      cursor: pointer;
      font-size: 16px;
      line-height: 1;
      flex-shrink: 0;
    }

    .close-btn:hover {
      background: var(--p-surface-2);
      color: var(--p-ink);
    }

    .popover-body {
      padding: 10px 12px 12px;
      display: flex;
      flex-direction: column;
      gap: 10px;
    }

    .quote-box {
      padding: 8px 10px;
      border-radius: 10px;
      background: var(--p-surface-2);
      border-left: 3px solid var(--p-quote-bar);
      display: flex;
      flex-direction: column;
      gap: 3px;
    }

    .quote-title {
      font-size: 11px;
      font-weight: 600;
      color: var(--p-ink-2);
      white-space: nowrap;
      overflow: hidden;
      text-overflow: ellipsis;
    }

    .quote-text {
      font-size: 12.5px;
      color: var(--p-ink);
      display: -webkit-box;
      -webkit-line-clamp: 3;
      -webkit-box-orient: vertical;
      overflow: hidden;
      word-break: break-word;
    }

    .comment-input {
      width: 100%;
      min-height: 68px;
      max-height: 160px;
      resize: vertical;
      padding: 9px 10px;
      border-radius: 10px;
      border: 1px solid var(--p-line);
      background: var(--p-bg);
      color: var(--p-ink);
      font: 400 13px/1.45 -apple-system, BlinkMacSystemFont, "SF Pro Text", "Segoe UI", system-ui, sans-serif;
      outline: none;
    }

    .comment-input:focus {
      border-color: var(--p-line-strong);
      box-shadow: 0 0 0 2px rgba(59, 130, 246, 0.22);
    }

    .comment-input::placeholder {
      color: var(--p-ink-2);
    }

    .error-box {
      padding: 8px 10px;
      border-radius: 9px;
      background: var(--p-danger-bg);
      border: 1px solid var(--p-danger-line);
      color: var(--p-danger-ink);
      font-size: 12px;
      line-height: 1.4;
      word-break: break-word;
    }

    .popover-footer {
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 8px;
    }

    .shortcut-hint {
      font-size: 11px;
      color: var(--p-ink-2);
      white-space: nowrap;
      overflow: hidden;
      text-overflow: ellipsis;
    }

    .actions {
      display: inline-flex;
      align-items: center;
      gap: 6px;
      flex-shrink: 0;
    }

    .btn {
      height: 30px;
      padding: 0 12px;
      border-radius: 8px;
      font: 500 12.5px/1 -apple-system, BlinkMacSystemFont, "SF Pro Text", "Segoe UI", system-ui, sans-serif;
      white-space: nowrap;
      cursor: pointer;
      border: 1px solid transparent;
      transition: background 0.12s ease, opacity 0.12s ease;
    }

    .btn:disabled {
      opacity: 0.55;
      cursor: default;
    }

    .btn-secondary {
      background: transparent;
      border-color: var(--p-line);
      color: var(--p-ink);
    }

    .btn-secondary:hover:not(:disabled) {
      background: var(--p-surface-2);
    }

    .btn-primary {
      background: var(--p-accent);
      color: var(--p-accent-ink);
    }

    .btn-primary:hover:not(:disabled) {
      background: var(--p-accent-hover);
    }

    .toast {
      position: fixed;
      right: 18px;
      bottom: 18px;
      z-index: 2147483647;
      display: inline-flex;
      align-items: center;
      gap: 8px;
      padding: 9px 14px;
      border-radius: 999px;
      background: var(--p-ok-bg);
      color: var(--p-ok-ink);
      font: 500 13px/1 -apple-system, BlinkMacSystemFont, "SF Pro Text", "Segoe UI", system-ui, sans-serif;
      box-shadow: var(--p-shadow-sm);
      white-space: nowrap;
    }

    .toast-dot {
      width: 8px;
      height: 8px;
      border-radius: 50%;
      background: var(--p-ok-dot);
      flex-shrink: 0;
    }

    .mark {
      width: 15px;
      height: 15px;
      flex-shrink: 0;
    }
  `;

  const MARK_SVG = `<svg class="mark" viewBox="0 0 24 24" fill="none" aria-hidden="true"><circle cx="12" cy="12" r="10" fill="currentColor" opacity="0.12"/><path d="M8.5 16.5V7.5h4.3c2.1 0 3.5 1.2 3.5 3.1 0 1.9-1.4 3.1-3.5 3.1h-2.3v2.8H8.5Zm2-4.6h2.1c1 0 1.7-.5 1.7-1.3s-.7-1.3-1.7-1.3h-2.1v2.6Z" fill="currentColor"/></svg>`;

  let showSelectionButton = true;
  let annotateEnabled = true;
  let inPageHotkeys = true;
  let settingsReady = false;
  let urlRulesMode = "blacklist";
  let urlRulesText = "";
  let connectedHubUrl = "";
  let hostEl = null;
  let shadow = null;
  let floatingBtn = null;
  let popoverEl = null;
  let quoteTitleEl = null;
  let quoteTextEl = null;
  let commentInput = null;
  let errorBox = null;
  let cancelBtn = null;
  let sendBtn = null;
  let toastEl = null;
  let toastLabelEl = null;

  let currentSelection = "";
  let currentRect = null;
  let currentPageTitle = "";
  let currentPageUrl = "";
  let currentAttemptId = "";
  let preserveOpId = false;
  let sending = false;
  let selectionTimer = null;
  let toastTimer = null;

  function ensureUI() {
    if (hostEl && document.documentElement.contains(hostEl)) return;
    hostEl = document.createElement("div");
    hostEl.id = HOST_ID;
    shadow = hostEl.attachShadow({ mode: "open" });

    const style = document.createElement("style");
    style.textContent = STYLE_TEXT;
    shadow.appendChild(style);

    floatingBtn = document.createElement("button");
    floatingBtn.type = "button";
    floatingBtn.className = "floating-btn";
    floatingBtn.hidden = true;
    floatingBtn.setAttribute("data-persona-role", "selection-button");
    floatingBtn.innerHTML = `${MARK_SVG}<span></span>`;
    floatingBtn.querySelector("span").textContent = msg("selectionButtonLabel");
    floatingBtn.addEventListener("mousedown", (e) => {
      e.preventDefault();
      e.stopPropagation();
    });
    floatingBtn.addEventListener("click", (e) => {
      e.preventDefault();
      e.stopPropagation();
      openPopover({
        selectionText: currentSelection,
        rect: currentRect,
        pageTitle: document.title || "",
        pageUrl: location.href,
      });
    });

    popoverEl = document.createElement("div");
    popoverEl.className = "popover";
    popoverEl.hidden = true;
    popoverEl.setAttribute("role", "dialog");
    popoverEl.setAttribute("aria-label", msg("popoverTitle"));
    popoverEl.setAttribute("data-persona-role", "comment-popover");
    popoverEl.innerHTML = `
      <div class="popover-header">
        <div class="brand">${MARK_SVG}<span class="popover-title-text"></span></div>
        <div class="header-actions">
          <button type="button" class="pick-element-btn" title="" aria-label="">⌖</button>
          <button type="button" class="site-disable-btn" title="" aria-label="">⊘</button>
          <button type="button" class="close-btn" aria-label="">×</button>
        </div>
      </div>
      <div class="popover-body">
        <div class="quote-box">
          <div class="quote-title"></div>
          <div class="quote-text"></div>
        </div>
        <textarea class="comment-input" rows="3"></textarea>
        <div class="error-box" role="alert" hidden></div>
        <div class="popover-footer">
          <span class="shortcut-hint"></span>
          <div class="actions">
            <button type="button" class="btn btn-secondary cancel-btn"></button>
            <button type="button" class="btn btn-primary send-btn"></button>
          </div>
        </div>
      </div>
    `;

    popoverEl.querySelector(".popover-title-text").textContent = msg("popoverTitle");
    const closeBtn = popoverEl.querySelector(".close-btn");
    closeBtn.setAttribute("aria-label", msg("popoverClose"));
    const disableSiteBtn = popoverEl.querySelector(".site-disable-btn");
    disableSiteBtn.setAttribute("aria-label", msg("popoverDisableSite"));
    disableSiteBtn.title = msg("popoverDisableSite");
    const pickElementBtn = popoverEl.querySelector(".pick-element-btn");
    pickElementBtn.setAttribute("aria-label", msg("popoverPickElement", "Pick an element"));
    pickElementBtn.title = msg("popoverPickElement", "Pick an element");
    quoteTitleEl = popoverEl.querySelector(".quote-title");
    quoteTextEl = popoverEl.querySelector(".quote-text");
    commentInput = popoverEl.querySelector(".comment-input");
    commentInput.placeholder = msg("popoverPlaceholder");
    errorBox = popoverEl.querySelector(".error-box");
    popoverEl.querySelector(".shortcut-hint").textContent = msg("popoverHintShortcut");
    cancelBtn = popoverEl.querySelector(".cancel-btn");
    cancelBtn.textContent = msg("popoverCancel");
    sendBtn = popoverEl.querySelector(".send-btn");
    sendBtn.textContent = msg("popoverSend");

    closeBtn.addEventListener("click", () => {
      if (!sending) closePopover();
    });
    disableSiteBtn.addEventListener("click", () => {
      void disableCurrentSite(disableSiteBtn);
    });
    popoverEl.querySelector(".pick-element-btn").addEventListener("click", (e) => {
      e.preventDefault();
      e.stopPropagation();
      closePopover();
      startAnnotationFromPage();
    });
    cancelBtn.addEventListener("click", () => {
      if (!sending) closePopover();
    });
    sendBtn.addEventListener("click", () => {
      void submitComment();
    });
    commentInput.addEventListener("keydown", (e) => {
      if (e.key === "Escape" && !sending) {
        e.preventDefault();
        closePopover();
        return;
      }
      if ((e.metaKey || e.ctrlKey) && e.key === "Enter") {
        e.preventDefault();
        void submitComment();
      }
    });
    popoverEl.addEventListener("mousedown", (e) => {
      e.stopPropagation();
    });

    toastEl = document.createElement("div");
    toastEl.className = "toast";
    toastEl.hidden = true;
    toastEl.setAttribute("role", "status");
    toastEl.setAttribute("aria-live", "polite");
    toastEl.setAttribute("data-persona-role", "sent-toast");
    toastEl.innerHTML = `<span class="toast-dot"></span><span class="toast-label"></span>`;
    toastLabelEl = toastEl.querySelector(".toast-label");

    shadow.appendChild(floatingBtn);
    shadow.appendChild(popoverEl);
    shadow.appendChild(toastEl);
    (document.documentElement || document.body).appendChild(hostEl);
  }

  function hideFloatingButton() {
    if (floatingBtn) floatingBtn.hidden = true;
  }

  function closePopover() {
    if (popoverEl) popoverEl.hidden = true;
    if (errorBox) {
      errorBox.hidden = true;
      errorBox.textContent = "";
    }
    sending = false;
    preserveOpId = false;
    currentAttemptId = "";
    if (sendBtn) {
      sendBtn.disabled = false;
      sendBtn.textContent = msg("popoverSend");
    }
    if (cancelBtn) cancelBtn.disabled = false;
    if (commentInput) commentInput.disabled = false;
  }

  function showToast(text) {
    ensureUI();
    toastLabelEl.textContent = text;
    toastEl.hidden = false;
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => {
      if (toastEl) toastEl.hidden = true;
    }, 2800);
  }

  function getActiveSelectionSnapshot() {
    const sel = window.getSelection();
    if (!sel || sel.isCollapsed || sel.rangeCount === 0) return null;
    const text = sel.toString().trim();
    if (!text) return null;
    if (isEditableTarget(sel.anchorNode) || isEditableTarget(sel.focusNode)) return null;
    const range = sel.getRangeAt(0);
    const rect = range.getBoundingClientRect();
    if (!rect || (rect.width === 0 && rect.height === 0)) return null;
    return { text, rect };
  }

  function openPopover({ selectionText, rect, pageTitle, pageUrl }) {
    ensureUI();
    hideFloatingButton();
    const cleanText = String(selectionText || "").trim();
    if (!cleanText) return;

    currentSelection = cleanText;
    currentPageTitle = String(pageTitle || document.title || "").trim();
    currentPageUrl = String(pageUrl || location.href || "").trim();
    currentAttemptId = "";
    preserveOpId = false;
    sending = false;

    quoteTitleEl.textContent = currentPageTitle || currentPageUrl;
    quoteTextEl.textContent = selectionPreview(cleanText);
    commentInput.value = "";
    commentInput.disabled = false;
    errorBox.hidden = true;
    errorBox.textContent = "";
    sendBtn.disabled = false;
    sendBtn.textContent = msg("popoverSend");
    cancelBtn.disabled = false;

    const anchorRect = rect || {
      left: Math.round((window.innerWidth || 1024) / 2),
      top: 80,
      bottom: 80,
      width: 0,
      height: 0,
    };
    const pos = clampPosition(anchorRect, POPOVER_WIDTH, POPOVER_EST_HEIGHT, 10);
    popoverEl.style.left = `${pos.left}px`;
    popoverEl.style.top = `${pos.top}px`;
    popoverEl.hidden = false;

    requestAnimationFrame(() => {
      commentInput.focus();
    });
  }

  async function disableCurrentSite(btn) {
    const pageUrl = currentPageUrl || location.href;
    if (btn) btn.disabled = true;
    try {
      const res = await new Promise((resolve) => {
        chrome.runtime.sendMessage({ type: "persona.disableOnSite", url: pageUrl }, (r) => {
          if (chrome.runtime.lastError) resolve({ ok: false });
          else resolve(r || { ok: false });
        });
      });
      if (res?.ok) {
        // storage.onChanged updates urlRulesText/mode; hide immediately and close.
        try {
          const host = new URL(pageUrl).hostname;
          if (host) {
            urlRulesText = res.rulesText || urlRulesText;
            urlRulesMode = "blacklist";
          }
        } catch { /* keep prior text */ }
        closePopover();
        hideFloatingButton();
        showToast(msg("toastSiteDisabled"));
      } else if (btn) {
        btn.disabled = false;
      }
    } catch {
      if (btn) btn.disabled = false;
    }
  }

  async function submitComment() {
    if (sending) return;
    sending = true;
    errorBox.hidden = true;
    errorBox.textContent = "";
    sendBtn.disabled = true;
    sendBtn.textContent = msg("popoverSending");
    cancelBtn.disabled = true;
    commentInput.disabled = true;

    const attemptId = preserveOpId && currentAttemptId ? currentAttemptId : makeAttemptId();
    currentAttemptId = attemptId;

    try {
      const response = await new Promise((resolve) => {
        chrome.runtime.sendMessage(
          {
            type: "persona.sendComment",
            selection: currentSelection,
            comment: commentInput.value,
            title: currentPageTitle,
            url: currentPageUrl,
            clientMsgId: attemptId,
          },
          (res) => {
            if (chrome.runtime.lastError) {
              const message = chrome.runtime.lastError.message || "";
              const invalidated = contextInvalidated() ||
                /context invalidated|extension context|receiving end does not exist/i.test(message);
              resolve({
                ok: false,
                preserveOpId: !invalidated,
                error: invalidated ? msg("errorContextInvalidated") : msg("errorSendFailed", [message || "Extension unavailable"]),
              });
              return;
            }
            resolve(res || { ok: false, preserveOpId: true, error: msg("errorSendFailed", ["No response"]) });
          },
        );
      });

      if (response.ok) {
        closePopover();
        showToast(msg("popoverSentToast"));
        return;
      }

      // Failure: keep the popover open with the user's draft intact so nothing is lost.
      sending = false;
      preserveOpId = Boolean(response.preserveOpId);
      errorBox.textContent = response.error || msg("errorSendFailed", ["Unknown error"]);
      errorBox.hidden = false;
      sendBtn.disabled = false;
      sendBtn.textContent = msg("popoverRetry");
      cancelBtn.disabled = false;
      commentInput.disabled = false;
      commentInput.focus();
    } catch (err) {
      sending = false;
      const invalidated = contextInvalidated() ||
        /context invalidated|extension context/i.test(err?.message || "");
      preserveOpId = !invalidated;
      errorBox.textContent = invalidated
        ? msg("errorContextInvalidated")
        : msg("errorSendFailed", [err?.message || "Unexpected error"]);
      errorBox.hidden = false;
      sendBtn.disabled = false;
      sendBtn.textContent = msg("popoverRetry");
      cancelBtn.disabled = false;
      commentInput.disabled = false;
    }
  }

  // Detects a first-party Persona Web page independently of the configured hub
  // origin (the same hub can be opened via 127.0.0.1, a LAN IP or a domain while
  // the stored hubUrl is another). Signals mirror web/index.html + App.tsx.
  function detectPersonaPageSignals() {
    let personaMeta = false;
    let appShell = false;
    try {
      document.querySelectorAll('meta[name="apple-mobile-web-app-title"]').forEach((m) => {
        if ((m.getAttribute("content") || "").trim() === "Persona") personaMeta = true;
      });
      // Static index.html marker: <title>Persona</title> together with its manifest link.
      if (!personaMeta && (document.title || "").trim() === "Persona" &&
          document.querySelector('link[rel="manifest"][href*="manifest.webmanifest"]')) {
        personaMeta = true;
      }
      appShell = Boolean(document.querySelector("[data-app-shell]"));
    } catch {
      // DOM unavailable mid-teardown: treat as no signal.
    }
    return { personaMeta, appShell };
  }

  function urlAllowedOnPage(pageUrl = location.href) {
    const rules = globalThis.PersonaUrlRules;
    if (!rules || typeof rules.resolveSelectionGate !== "function") {
      // No rules engine (packaging problem): never fail open before settings are known.
      return settingsReady;
    }
    const signals = detectPersonaPageSignals();
    return rules.resolveSelectionGate({
      ready: settingsReady,
      url: pageUrl,
      mode: urlRulesMode,
      rules: urlRulesText,
      hubUrl: connectedHubUrl,
      personaMeta: signals.personaMeta,
      appShell: signals.appShell,
    });
  }

  function scheduleSelectionCheck() {
    clearTimeout(selectionTimer);
    selectionTimer = setTimeout(() => {
      if (!showSelectionButton || !urlAllowedOnPage()) {
        hideFloatingButton();
        return;
      }
      if (popoverEl && !popoverEl.hidden) return;
      const snap = getActiveSelectionSnapshot();
      if (!snap) {
        hideFloatingButton();
        return;
      }
      ensureUI();
      currentSelection = snap.text;
      currentRect = snap.rect;
      const pos = clampPosition(snap.rect, BUTTON_WIDTH, BUTTON_HEIGHT, 8);
      floatingBtn.style.left = `${pos.left}px`;
      floatingBtn.style.top = `${pos.top}px`;
      floatingBtn.hidden = false;
    }, 60);
  }

  document.addEventListener("mouseup", (e) => {
    if (hostEl && e.composedPath().includes(hostEl)) return;
    scheduleSelectionCheck();
  });

  document.addEventListener("keyup", (e) => {
    if (hostEl && e.composedPath().includes(hostEl)) return;
    if (e.key === "Escape") {
      hideFloatingButton();
      if (popoverEl && !popoverEl.hidden && !sending) closePopover();
      return;
    }
    scheduleSelectionCheck();
  });

  document.addEventListener("mousedown", (e) => {
    if (hostEl && e.composedPath().includes(hostEl)) return;
    hideFloatingButton();
    if (popoverEl && !popoverEl.hidden && !sending) {
      closePopover();
    }
  });

  window.addEventListener("scroll", () => {
    hideFloatingButton();
  }, { passive: true });

  // annotation-mode.js dispatches this after a successful send through background.
  window.addEventListener("persona:annotation-sent", () => {
    showToast(msg("popoverSentToast"));
  });

  chrome.runtime.onMessage.addListener((message, _sender, sendResponse) => {
    if (!message || typeof message.type !== "string") return false;

    if (message.type === "persona.enabledChanged") {
      if (typeof message.enabled === "boolean") {
        showSelectionButton = message.enabled;
        settingsReady = true;
        if (!showSelectionButton || !urlAllowedOnPage()) hideFloatingButton();
      }
      sendResponse({ ok: true });
      return false;
    }

    if (message.type === "persona.startAnnotation") {
      // The picker has its own switch and obeys URL rules: a blacklisted site
      // (including the hub origin/markers) starts nothing. It is independent of
      // the text-selection floating-button switch.
      const gate = annotationGateState();
      if (!gate.allowed) {
        sendResponse({ ok: false, blocked: true, reason: gate.reason, annotateEnabled });
        return false;
      }
      if (typeof globalThis.__personaStartAnnotation === "function") {
        globalThis.__personaStartAnnotation();
        sendResponse({ ok: true });
      } else {
        sendResponse({ ok: false, reason: "unavailable" });
      }
      return false;
    }

    if (message.type === "persona.startAnnotationFromPopup") {
      sendResponse(requestStartAnnotation());
      return false;
    }

    if (message.type !== "persona.openPopover") return false;
    const snap = getActiveSelectionSnapshot();
    const text = (message.selectionText && String(message.selectionText).trim()) || snap?.text || "";
    if (!text) {
      sendResponse({ ok: false });
      return false;
    }
    openPopover({
      selectionText: text,
      rect: snap?.rect || null,
      pageTitle: message.pageTitle || document.title || "",
      pageUrl: message.pageUrl || location.href,
    });
    sendResponse({ ok: true });
    return false;
  });

  function applySettings(res) {
    if (!res || typeof res !== "object") return;
    if (typeof res.showSelectionButton === "boolean") {
      showSelectionButton = res.showSelectionButton;
    }
    if (typeof res.annotateEnabled === "boolean") {
      annotateEnabled = res.annotateEnabled;
    }
    if (typeof res.inPageHotkeys === "boolean") {
      inPageHotkeys = res.inPageHotkeys;
    }
    if (res.urlRulesMode === "blacklist" || res.urlRulesMode === "whitelist") {
      urlRulesMode = res.urlRulesMode;
    }
    if (typeof res.urlRules === "string") {
      urlRulesText = res.urlRules;
    }
    if (typeof res.hubUrl === "string") {
      connectedHubUrl = res.hubUrl;
    }
  }

  // Shared gate for every annotation entry point (command, popup button, popover button).
  // The picker is gated only by its own switch and URL rules — NOT by the
  // text-selection floating-button switch (a genuinely separate control).
  function annotationGateState() {
    const gate = globalThis.PersonaAnnotationLogic?.annotationGate;
    const urlAllowed = urlAllowedOnPage();
    if (typeof gate === "function") return gate({ annotateEnabled, urlAllowed });
    if (annotateEnabled === false) return { allowed: false, reason: "disabled" };
    if (!urlAllowed) return { allowed: false, reason: "url-blocked" };
    return { allowed: true, reason: null };
  }

  function annotationAllowedOnPage() {
    return annotationGateState().allowed;
  }

  // Structured result so the popup can show an actionable error instead of
  // closing and leaving the user with nothing (notably a stale content script
  // after the extension was reloaded, where sendMessage hits lastError).
  function requestStartAnnotation() {
    const gate = annotationGateState();
    if (!gate.allowed) {
      showToast(gate.reason === "url-blocked"
        ? msg("annotationBlockedSiteToast", "Persona is turned off for this site")
        : msg("annotationDisabledToast", "Element picker is turned off — enable it in the Persona popup"));
      return { ok: false, blocked: true, reason: gate.reason };
    }
    if (typeof globalThis.__personaStartAnnotation === "function") {
      globalThis.__personaStartAnnotation();
      return { ok: true };
    }
    // Content script present but the annotator failed to install (packaging error).
    showToast(msg("annotationUnavailableToast", "Could not start the element picker — reload this page and try again"));
    return { ok: false, reason: "unavailable" };
  }

  function startAnnotationFromPage() {
    return requestStartAnnotation().ok;
  }

  // Effective chords for the in-page fallback: the real chrome.commands binding
  // when one exists (so rebinding is followed), else platform defaults. Note the
  // annotate default is Mod+Shift+E because Mod+Shift+A is reserved by Chromium
  // for tab search and never reaches the page.
  let hotkeyBindings = null;
  function refreshCommandBindings() {
    try {
      chrome.runtime?.sendMessage?.({ type: "persona.getCommandBindings" }, (res) => {
        if (chrome.runtime?.lastError || !res?.ok || !Array.isArray(res.commands)) return;
        const H = globalThis.PersonaHotkeys;
        if (!H) return;
        const mac = H.isMacPlatform();
        const fallback = H.defaultBindings(mac);
        const byName = Object.fromEntries(res.commands.map((c) => [c.name, c.shortcut]));
        hotkeyBindings = {
          annotate: H.parseShortcut(byName["annotate-page"]) || fallback.annotate,
          toggle: H.parseShortcut(byName["toggle-persona"]) || fallback.toggle,
        };
      });
    } catch { /* extension context gone */ }
  }

  // In-page chord fallback: chrome.commands may be unbound or undelivered in some
  // Chromium shells (Dia). background de-duplicates the toggle if both paths fire;
  // startAnnotation's `active` guard makes annotation idempotent.
  function onInPageHotkey(e) {
    if (!inPageHotkeys) return;
    const action = globalThis.PersonaHotkeys?.resolveHotkeyAction?.(e, {
      enabled: true,
      bindings: hotkeyBindings || undefined,
    });
    if (!action) return;
    e.preventDefault();
    e.stopPropagation();
    if (action === "annotate") {
      startAnnotationFromPage();
    } else if (action === "toggle") {
      // Flip the same stored flag the popup switch and chrome.commands use.
      try {
        chrome.runtime.sendMessage({ type: "persona.toggleEnabled" }, (res) => {
          if (chrome.runtime.lastError || !res?.ok) return;
          showSelectionButton = Boolean(res.enabled);
          if (!showSelectionButton) hideFloatingButton();
        });
      } catch { /* context unavailable */ }
    }
  }

  // The first settings read is the gate that stops the button flashing under an
  // implicit empty-blacklist default. Mark ready exactly once we have either the
  // background reply or a direct storage read; a totally unavailable extension
  // context falls back to safe defaults rather than hiding forever.
  function markSettingsReady() {
    settingsReady = true;
    if (!showSelectionButton || !urlAllowedOnPage()) hideFloatingButton();
  }

  function readSettingsFromStorage() {
    try {
      chrome.storage?.local?.get?.(
        ["persona.showSelectionButton", "persona.annotateEnabled", "persona.inPageHotkeys", "persona.urlRulesMode", "persona.urlRulesList", "persona.hubUrl"],
        (raw) => {
          if (chrome.runtime?.lastError) {
            markSettingsReady();
            return;
          }
          applySettings({
            showSelectionButton: raw?.["persona.showSelectionButton"],
            annotateEnabled: raw?.["persona.annotateEnabled"],
            inPageHotkeys: raw?.["persona.inPageHotkeys"],
            urlRulesMode: raw?.["persona.urlRulesMode"],
            urlRules: raw?.["persona.urlRulesList"],
            hubUrl: raw?.["persona.hubUrl"],
          });
          markSettingsReady();
        },
      );
    } catch {
      markSettingsReady();
    }
  }

  // Page-level chord fallback (works even when the shell never binds commands).
  // Capture phase so it runs before page handlers; resolveHotkeyAction ignores
  // editable targets and the annotation overlay handles its own keys separately.
  document.addEventListener("keydown", onInPageHotkey, true);
  refreshCommandBindings();

  try {
    chrome.runtime.sendMessage({ type: "persona.getSettings" }, (res) => {
      if (chrome.runtime.lastError || !res) {
        readSettingsFromStorage();
        return;
      }
      applySettings(res);
      markSettingsReady();
    });
    chrome.storage?.onChanged?.addListener((changes, areaName) => {
      if (areaName !== "local") return;
      if (changes["persona.showSelectionButton"]) {
        showSelectionButton = changes["persona.showSelectionButton"].newValue !== false;
        if (!showSelectionButton) hideFloatingButton();
      }
      if (changes["persona.annotateEnabled"]) {
        annotateEnabled = changes["persona.annotateEnabled"].newValue !== false;
        if (!annotateEnabled && typeof globalThis.__personaStopAnnotation === "function") {
          globalThis.__personaStopAnnotation();
        }
      }
      if (changes["persona.inPageHotkeys"]) {
        inPageHotkeys = changes["persona.inPageHotkeys"].newValue !== false;
      }
      if (changes["persona.urlRulesMode"]) {
        urlRulesMode = changes["persona.urlRulesMode"].newValue === "whitelist" ? "whitelist" : "blacklist";
        if (settingsReady && !urlAllowedOnPage()) hideFloatingButton();
      }
      if (changes["persona.urlRulesList"]) {
        urlRulesText = typeof changes["persona.urlRulesList"].newValue === "string"
          ? changes["persona.urlRulesList"].newValue
          : "";
        if (settingsReady && !urlAllowedOnPage()) hideFloatingButton();
      }
      if (changes["persona.hubUrl"]) {
        connectedHubUrl = typeof changes["persona.hubUrl"].newValue === "string"
          ? changes["persona.hubUrl"].newValue
          : "";
        if (settingsReady && !urlAllowedOnPage()) hideFloatingButton();
      }
    });
  } catch {
    // Extension APIs unavailable (restricted context): safe defaults, no stored rules.
    settingsReady = true;
  }
})();
